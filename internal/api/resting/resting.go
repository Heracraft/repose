// Package resting decides which running machines rest and wakes one
// again (DECISIONS I-818, I-820).
//
// A machine that rests has its vCPUs stopped and its memory left resident
// on its host: every process, socket and open file survives, the state
// stays `running`, and a wake is a resume measured in milliseconds. The
// api decides, hostd executes, and either may wake (the brief's S1): two
// of the rule's terms live only in Postgres -- an op in flight (`ops`)
// and an open gateway session (`gateway_sessions`) -- and a third,
// keep_awake, is a column, so hostd cannot evaluate the rule from its own
// samples. hostd keeps the safeties only it can see and refuses a pause
// it must not take.
//
// A wake is deliberately not an op. The engine allows one open op per
// project and a wake is needed precisely when that op is open, so a wake
// modelled as its own op would wait for itself. It is sent straight to
// the host and its result awaited, the shape repose-ask's delivery
// already uses (internal/api/questions): hostmgr.Send plus an OnResult
// hook wired in app.go. Inside an op, the wake is a phase of the plan
// (ops.PhaseWake), which is not a second op either.
//
// Nothing here logs anything from inside a guest: ids, states, reasons
// and durations only.
package resting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/idle"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// The rule of the workstream's §3.
const (
	// Samples is how many one-minute samples in a row must be quiet. At
	// one sample a minute this is the quiet window.
	Samples = 15
	// Window bounds how far back those samples may reach: 15 samples
	// spread over an hour are a sampler that skipped, not a quiet
	// quarter of an hour. It carries slack for a few minutes the sampler
	// did not send, because with no slack at all one dropped minute puts
	// the 15th sample outside the window and the machine waits another
	// Window before it can rest -- and a minute goes missing for every
	// guest on a host whenever the api cannot write that minute's
	// partition, or whenever hostd's own 60 s tick slips (it samples
	// guests in series). Five minutes of slack tolerates four such
	// minutes in a quarter of an hour.
	Window = (Samples + 5) * time.Minute
	// CPUNsPerSample is the host-measured CPU a quiet minute may use,
	// 15 s: a quarter of a core (DECISIONS I-1230). It was 6 s, the
	// proposal's line for one `.claude-wrapped` at its prompt on a small
	// guest (about 2 s a minute). Host-side, a `large` with one idle
	// Claude and one container reads about 9 s and an `xl` with one idle
	// Claude 10 to 14 s, because the hypervisor's own exits (virtiofs
	// completions, timer interrupts, IPIs) count against the guest's
	// cgroup and scale with its vCPUs; at 6 s half of the fleet's idle
	// minutes stayed awake. 15 s rests those and still holds anything
	// above a quarter of a core -- a build, a test run, a transcode --
	// awake.
	CPUNsPerSample = 15_000_000_000
	// NetBytesPerSample is the network a quiet minute may move, in and
	// out together: 64 KiB covers keepalives and leaves a bot polling an
	// API out of the rest.
	NetBytesPerSample = 64 << 10
	// UpFor is how long a machine must have been running before it may
	// rest: without it a machine whose samples began before its start
	// could rest inside its first minutes.
	UpFor = Samples * time.Minute
	// SessionWindow is how long a gateway_sessions row counts as an open
	// session. It is sessionTracker.Count's own window (http/server.go):
	// one definition of "a session is open", so the rule and
	// signals.gateway_sessions cannot disagree. A gateway that died
	// without its closes therefore holds its projects awake until its
	// rows age out, which is bounded by this window.
	SessionWindow = 24 * time.Hour
	// Feature is the Hello feature name a host must carry before the api
	// sends it a pause or a wake. A hostd older than I-818 answers a
	// command it does not know `invalid_argument`, which would fail the
	// op the wake is a phase of.
	Feature = "pause"
	// TickInterval is how often the rule runs.
	TickInterval = time.Minute
	// TrialSamples is the tighter idle pause cadence for unpaid cardless cloud
	// trials (DECISIONS I-2362): 10 quiet one-minute samples instead of 15.
	TrialSamples = 10
	// TrialFreezeAfterDefault is the default total idle time before freezing
	// an unpaid cloud trial (20m total = 10m pause + 10m paused).
	TrialFreezeAfterDefault = 20 * time.Minute
	// WakeTimeout is the api's own deadline for a wake. A pause wakes in
	// milliseconds, but a Mac's rest by save is a restore that took 9 to
	// 31 s after builds (d2-lab, 2026-11-27 09:15Z), and at 8 s every
	// first ssh to such a machine failed: the user is waiting either way,
	// and a wake that finishes late is still the answer they wanted
	// (DECISIONS I-1696). It stays under the gateway's WakeTimeout, so a
	// wake the gateway asked for fails with this deadline's reason.
	WakeTimeout = 120 * time.Second
)

// Reasons a pause or a wake carries, for the host's log line and the
// metric label. lower_snake, never a sentence.
const (
	ReasonIdle      = "idle"
	ReasonConnect   = "connect"
	ReasonOp        = "op"
	ReasonAnswer    = "answer"
	ReasonKeepAwake = "keep_awake"
	// ReasonSay is a `repose say`: the agent has to be awake to be typed
	// into (DECISIONS I-1144).
	ReasonSay = "say"
	// ReasonView is a browser-view mint: the desktop cannot draw a frame
	// with its vCPUs stopped (DECISIONS I-1216). Only the mint route
	// reaches it, at most once per project per 10 minutes, and a
	// reconnect mints again rather than waking again.
	ReasonView = "view"
)

// Sender is hostmgr's Send.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// ErrNoHost is a wake for a project whose host is not connected.
var ErrNoHost = errors.New("resting: the project's host is not connected")

// ErrTimeout is a wake the host did not answer within WakeTimeout.
var ErrTimeout = errors.New("resting: the host did not answer the wake")

// ErrHostBusy is a thaw refused because the host currently has no free
// RAM (DECISIONS I-2582). The save stays intact and the caller may retry.
var ErrHostBusy = hostBusyError{}

type hostBusyError struct{}

func (hostBusyError) Error() string {
	return "the host is temporarily busy and cannot thaw this machine right now; try again shortly"
}
func (hostBusyError) HostBusy() bool { return true }

// Service runs the rule and serves wakes.
type Service struct {
	pool *db.Pool
	send Sender
	log  *slog.Logger
	// Now is the clock (tests).
	Now func() time.Time
	// Metrics, when set, counts a result the service refused because it
	// came from a host the command was not sent to (DECISIONS I-1368,
	// repose_api_host_reports_refused_total{reason="foreign_command"}).
	Metrics *metrics.M
	// TrialPauseAfter and TrialFreezeAfter configure the tighter idle
	// rest/freeze cadence for unpaid cardless cloud trials (DECISIONS I-2362).
	// Zero uses the defaults (10m pause, 20m total idle-to-freeze).
	TrialPauseAfter  time.Duration
	TrialFreezeAfter time.Duration

	mu sync.Mutex
	// waiting maps a wake's command_id to the channel its result lands
	// on; pauses maps a pause's command_id to the project it was for.
	waiting map[uuid.UUID]wakeWait
	pauses  map[uuid.UUID]pauseRec
	// flight shares one in-flight wake per project, so an editor opening
	// several connections at once is one wake.
	flight map[uuid.UUID]*wake
	// lastFail is the most recent failed wake per project, so a caller
	// that retries does not send another until WakeFailCooldown has
	// passed (I-914). flight covers wakes that overlap; this covers the
	// ones that follow each other, which is what a retrying ssh client
	// produces.
	lastFail map[uuid.UUID]failedWake
	// Thaw, when set, is the plan-memory gate a frozen machine's wake
	// passes (billing.Gate.Thaw, DECISIONS I-1934). Its refusal is
	// returned as it came, for the caller to say.
	Thaw func(ctx context.Context, projectID uuid.UUID) error
	// CountWake, when set, counts one wake by its reason and result
	// (`woken`, `awake`, `failed`). It lives here rather than at the one
	// HTTP route because the api asks for a wake from four places -- the
	// gateway's route, an op's wake phase, a question being delivered and
	// the keep_awake PATCH -- and the failures hostd never sees are
	// exactly the ones ApiWakeFailed exists for.
	CountWake func(reason, result string)
	// CountCandidates, when set, is given each tick's counts: the
	// machines paused and the machines the rule picked whose host does
	// not take pauses (DECISIONS I-844).
	CountCandidates func(paused, would int)

	// lastSent and lastWould are the previous tick's counts, so the log
	// line is written when the picture changes rather than every minute.
	lastSent, lastWould int

	// refusals is hostd's own why_not per project, so a verdict can say
	// that the rule said yes and the host turned the pause down
	// (DECISIONS I-1152); months and lastVerdict belong to the verdict
	// writer in verdict.go.
	refusals    map[uuid.UUID]refusal
	months      map[string]bool
	lastVerdict time.Time
	// runCtx is Run's context when Run is active; wakeShared uses it so a
	// single caller cancelling early (such as a webhook sender timing out)
	// does not abort a shared thaw for other callers (DECISIONS I-2352).
	runCtx context.Context
}

// refusal is the word hostd refused a pause with, and when.
type refusal struct {
	why string
	at  time.Time
}

type pauseRec struct {
	project uuid.UUID
	at      time.Time
	// host is the host the pause went to; a result from any other host is
	// not its answer (DECISIONS I-1368).
	host uuid.UUID
}

// wakeWait is one wake awaiting its result: the channel the result lands
// on and the host the command went to.
type wakeWait struct {
	ch   chan *hostdv1.Result
	host uuid.UUID
}

// wake is one shared wake: every caller waits on done and reads res/err.
type wake struct {
	done chan struct{}
	res  *hostdv1.WakeResult
	err  error
}

// New builds the service.
func New(pool *db.Pool, send Sender, log *slog.Logger) *Service {
	return &Service{pool: pool, send: send, log: log.With("component", "api"), Now: time.Now,
		waiting: map[uuid.UUID]wakeWait{}, pauses: map[uuid.UUID]pauseRec{}, flight: map[uuid.UUID]*wake{},
		lastFail: map[uuid.UUID]failedWake{}, refusals: map[uuid.UUID]refusal{}, months: map[string]bool{}}
}

// Run evaluates the rule every TickInterval on the one replica that holds
// the lock, until ctx ends. It is its own lock and its own tick: the
// hourly jobs' lock is gated on the first five minutes of the hour, which
// would run this rule twelve times a day.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.runCtx = ctx
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.runCtx = nil
		s.mu.Unlock()
	}()
	for ctx.Err() == nil {
		release, ok, err := db.TryLock(ctx, s.pool, db.LockResting)
		if err != nil {
			s.log.Error("resting lock", "event", "resting_lock_fail", "err", err.Error())
		}
		if ok {
			t := time.NewTicker(TickInterval)
			for {
				if n, err := s.Once(ctx); err != nil && ctx.Err() == nil {
					s.log.Error("resting pass", "event", "guest_resting_fail", "err", err.Error())
				} else if n > 0 {
					s.log.Info("machines asked to rest", "event", "guest_resting", "count", n)
				}
				select {
				case <-ctx.Done():
					t.Stop()
					release()
					return
				case <-t.C:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// Candidate is a project the rule says may rest.
type Candidate struct {
	ProjectID uuid.UUID
	HostID    uuid.UUID
	GuestID   uuid.UUID
	// HostPauses is whether this project's host named the `pause`
	// feature. False means the rule picked it and nothing will be sent:
	// it is counted, and that count is the only way to know what the rule
	// would do to a fleet before it does it (DECISIONS I-844).
	HostPauses bool
	// StayPaused is kept on the struct for compatibility with PauseGuest's
	// wire field; webhook machines now freeze to disk and wake on delivery
	// (DECISIONS I-2352), and unpaid cloud trials never set StayPaused
	// (I-2362), so Candidates always leaves it false.
	StayPaused bool
	// CloudTrial is whether this fleet machine belongs to an unpaid cardless
	// Cloud Solo trial, which gets the tighter pause/freeze cadence (I-2362).
	CloudTrial bool
}

// cloudTrialFleetSQL is true when a project runs on repose's fleet and its
// owner is currently on an active unpaid cardless Cloud Solo trial with no
// live paid subscription (DECISIONS I-2362). $1 is now.
const cloudTrialFleetSQL = `(h.owner_account_id is null and exists (
	select 1 from user_passes up join users u on u.id = up.user_id
	where up.user_id = p.user_id and up.kind = 'cloud_trial'
	  and up.closed_at is null and up.ends_at > $1
	  and u.billing_status <> 'exempt' and u.deleted_at is null
	  and not exists (select 1 from subscriptions s where s.user_id = up.user_id and s.status in ('trialing','active','past_due'))
))`

func (s *Service) trialPauseSamples() int {
	if s.TrialPauseAfter > 0 {
		n := int(s.TrialPauseAfter / time.Minute)
		if n < 1 {
			n = 1
		}
		return n
	}
	return TrialSamples
}

func (s *Service) trialFreezeAfterPause() time.Duration {
	pause := time.Duration(s.trialPauseSamples()) * time.Minute
	total := s.TrialFreezeAfter
	if total <= 0 {
		total = TrialFreezeAfterDefault
	}
	after := total - pause
	if after < time.Minute {
		after = time.Minute
	}
	return after
}

// quietSQL is one sample that counts toward a rest: nobody and no agent
// at work (idle.UsedSQL, the same text the unused notice reads), under
// the CPU and network thresholds, and not already resting.
const quietSQL = `(not ` + idle.UsedSQL + ` and cpu_ns < $5 and net_rx + net_tx < $6 and not resting)`

// candidatesSQL is the whole rule in one read: the row's own terms, the
// op, session and question terms that exist only here, and the last
// Samples (or TrialSamples for unpaid cloud trials) samples of each candidate.
const candidatesSQL = `with cand as (
	select p.id, p.host_id, p.guest_id, coalesce($3 = any(h.features), false) as pauses,
	       ` + cloudTrialFleetSQL + ` as cloud_trial
	  from projects p join hosts h on h.id = p.host_id
	 where p.state = 'running' and p.destroyed_at is null and not p.host_unreachable
	   and (not p.keep_awake or ` + cloudTrialFleetSQL + `) and p.resting_since is null and p.guest_id is not null
	   and p.started_at is not null and p.started_at <= case when ` + cloudTrialFleetSQL + ` then $11::timestamptz else $2::timestamptz end
	   and h.state = 'ready'
	   and not exists (select 1 from ops o where o.project_id = p.id and o.state in ('pending','running'))
	   and not exists (select 1 from gateway_sessions gs where gs.project_id = p.id and gs.opened_at > $4)
	   and not exists (select 1 from questions q where q.project_id = p.id and q.state = 'pending'
	                     and q.expires_at > $1)
	   and (p.workspace_active_at is null
	        or p.workspace_active_at <= case when ` + cloudTrialFleetSQL + ` then $11::timestamptz else $2::timestamptz end)
), last as (
	select c.id, m.ts, ` + quietSQL + ` as quiet,
	       row_number() over (partition by c.id order by m.ts desc) as rn
	  from cand c join meter_samples m on m.project_id = c.id and m.ts >= $7 and m.ts <= $1
)
select c.id, c.host_id, c.guest_id, c.pauses, c.cloud_trial
  from cand c join last l on l.id = c.id and l.rn <= case when c.cloud_trial then $12::bigint else $8::bigint end
 group by c.id, c.host_id, c.guest_id, c.pauses, c.cloud_trial
having count(*) = case when c.cloud_trial then $12::bigint else $8::bigint end
   and min(l.ts) >= case when c.cloud_trial then $13::timestamptz else $9::timestamptz end
   and max(l.ts) >= $10
   and count(*) filter (where l.quiet) = case when c.cloud_trial then $12::bigint else $8::bigint end`

// Candidates reads the rule for EVERY running project, and says of each
// whether its host takes pauses (DECISIONS I-844).
func (s *Service) Candidates(ctx context.Context, now time.Time) ([]Candidate, error) {
	trialSamples := s.trialPauseSamples()
	trialUpFor := time.Duration(trialSamples) * time.Minute
	trialWindow := time.Duration(trialSamples+4) * time.Minute
	lookback := max(2*Window, 2*trialWindow)
	rows, err := s.pool.Query(ctx, candidatesSQL,
		now, now.Add(-UpFor), Feature, now.Add(-SessionWindow),
		int64(CPUNsPerSample), int64(NetBytesPerSample),
		now.Add(-lookback), Samples, now.Add(-Window), now.Add(-idle.Fresh),
		now.Add(-trialUpFor), trialSamples, now.Add(-trialWindow))
	if err != nil {
		return nil, fmt.Errorf("read the rest rule: %w", err)
	}
	defer rows.Close()
	var out []Candidate
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.ProjectID, &c.HostID, &c.GuestID, &c.HostPauses, &c.CloudTrial); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Once sends one pause per project the rule passes and returns how many
// it sent. A pause is a request: hostd refuses one it must not take (a
// command in flight for that guest, a host going down, a user timer due)
// and says why, and the next tick asks again.
func (s *Service) Once(ctx context.Context) (int, error) {
	now := s.Now()
	s.prune(now)
	cs, err := s.Candidates(ctx, now)
	if err != nil {
		return 0, err
	}
	n, would := 0, 0
	for _, c := range cs {
		if !c.HostPauses {
			// The rule picked it and its host does not take pauses. This
			// is the dry run (DECISIONS I-844): counted, logged, and
			// nothing is sent. It is what the days before a release are
			// for -- the rule's own judgement on a real fleet, with no
			// machine touched.
			would++
			continue
		}
		if err := s.sendPause(ctx, c, now); err != nil {
			continue // not connected: the rule holds next minute and asks again
		}
		n++
	}
	s.report(n, would, len(cs))
	// The same tick writes down why every OTHER running machine was not
	// a candidate, once every VerdictEvery (DECISIONS I-1152). It runs
	// after the pauses, so a tick never delays one for a write.
	s.recordVerdicts(ctx, now)
	return n, nil
}

// report publishes what this tick found. The counters are per tick, so a
// counter of candidate-minutes integrates over days into the machine-hours
// a fleet would have rested, which is the figure the proposal's section 5
// estimated from three accounts and nothing has measured since
// (DECISIONS I-844).
func (s *Service) report(sent, would, total int) {
	if s.CountCandidates != nil {
		s.CountCandidates(sent, would)
	}
	// One line when the set changes, not one a minute: at a minute a tick
	// an unchanging fleet would write 1,440 identical lines a day.
	if sent == s.lastSent && would == s.lastWould {
		return
	}
	s.lastSent, s.lastWould = sent, would
	s.log.Info("the rest rule picked machines", "event", "resting_rule",
		"paused", sent, "would_rest", would, "candidates", total)
}

// sendPause sends one pause and remembers its command_id, so the result
// can be read against the project it was for.
func (s *Service) sendPause(ctx context.Context, c Candidate, now time.Time) error {
	cmdID := store.NewID()
	s.mu.Lock()
	s.pauses[cmdID] = pauseRec{project: c.ProjectID, at: now, host: c.HostID}
	s.mu.Unlock()
	pg := &hostdv1.PauseGuest{GuestId: c.GuestID.String(), Reason: ReasonIdle, StayPaused: c.StayPaused}
	if c.CloudTrial {
		pg.StayPaused = false
		pg.FreezeAfterS = uint32(s.trialFreezeAfterPause().Seconds())
	}
	cmd := &hostdv1.Command{CommandId: cmdID.String(), Cmd: &hostdv1.Command_PauseGuest{PauseGuest: pg}}
	if err := s.send.Send(ctx, c.HostID, cmd); err != nil {
		s.mu.Lock()
		delete(s.pauses, cmdID)
		s.mu.Unlock()
		return err
	}
	return nil
}

// PauseNow sends a PauseGuest command and waits for the host's PauseResult
// (up to WakeTimeout or ctx deadline), updating resting_since when accepted.
// Used by abuse.Guard.CheckTrialCPU so a host refusal triggers the
// snapshot-stop fallback rather than falsely marking the machine frozen
// (DECISIONS I-2362).
func (s *Service) PauseNow(ctx context.Context, projectID, hostID, guestID uuid.UUID, reason string, freezeAfterS uint32) (bool, string, error) {
	cmdID := store.NewID()
	ch := make(chan *hostdv1.Result, 1)
	s.mu.Lock()
	s.waiting[cmdID] = wakeWait{ch: ch, host: hostID}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, cmdID)
		s.mu.Unlock()
	}()
	cmd := &hostdv1.Command{
		CommandId: cmdID.String(),
		Cmd: &hostdv1.Command_PauseGuest{
			PauseGuest: &hostdv1.PauseGuest{
				GuestId:      guestID.String(),
				Reason:       reason,
				StayPaused:   false,
				FreezeAfterS: freezeAfterS,
			},
		},
	}
	if err := s.send.Send(ctx, hostID, cmd); err != nil {
		return false, "", err
	}
	waitCtx, cancel := context.WithTimeout(ctx, WakeTimeout)
	defer cancel()
	select {
	case r := <-ch:
		if !r.Ok {
			return false, r.GetError().GetCode(), nil
		}
		p := r.GetPause()
		if p == nil || !p.Paused {
			why := "unknown"
			if p != nil && p.WhyNot != "" {
				why = p.WhyNot
			}
			return false, why, nil
		}
		at := time.Unix(p.At, 0).UTC()
		if p.At == 0 {
			at = s.Now().UTC()
		}
		_, _ = s.pool.Exec(ctx, "update projects set resting_since = coalesce(resting_since, $2) where id = $1 and state = 'running'", projectID, at)
		return true, "", nil
	case <-waitCtx.Done():
		return false, "timeout", waitCtx.Err()
	}
}

// prune drops the records of pauses whose result never came, and the
// refusal words that are too old to explain a machine still being awake.
// Without the second the map keeps a row per project for ever, including
// projects that were destroyed.
func (s *Service) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pauses {
		if now.Sub(p.at) > 10*time.Minute {
			delete(s.pauses, id)
		}
	}
	for id, r := range s.refusals {
		if now.Sub(r.at) > WhyNotFor {
			delete(s.refusals, id)
		}
	}
}

// Wake resumes a project's guest and waits for the host's answer, under
// WakeTimeout or the caller's deadline, whichever is sooner. It is
// idempotent and safe to ask for on a machine that is already awake: the
// answer then says so (was_resting false) and costs one round trip, which
// is what makes the gateway's 5-second route cache harmless in both
// directions.
//
// reason is one of the Reason constants, for the host's log line.
func (s *Service) Wake(ctx context.Context, projectID uuid.UUID, reason string) (*hostdv1.WakeResult, error) {
	res, err := s.wakeShared(ctx, projectID, reason)
	if s.CountWake != nil {
		switch {
		case err != nil:
			s.CountWake(reason, "failed")
		case res.GetWasResting():
			s.CountWake(reason, "woken")
		default:
			s.CountWake(reason, "awake")
		}
	}
	return res, err
}

// WakeFailCooldown is how long a failed wake stands for the project
// before another is sent (DECISIONS I-914).
//
// A wake that fails is almost never fixed by sending the same command
// again a second later, and sending it again can be what keeps it
// broken: on 2026-10-29 a guest's Cloud Hypervisor had accepted its cap
// of API connections and reaped none, so every wake got `503 Too many
// open connections` -- and every retry took another slot at a cap that
// never drains. One `repose attach` fires an ssh connection every two
// seconds for a minute, and the gateway asks for a wake on each, so a
// single user command sent about thirty wakes into a guest that could
// not take them.
//
// It is deliberately shorter than the ssh wait a client gives up after,
// so a wake that fails once still gets several real attempts within one
// attach; it only stops them being back to back.
const WakeFailCooldown = 10 * time.Second

// failedWake is a wake that failed, and when.
type failedWake struct {
	at  time.Time
	err error
}

// wakeShared is Wake without the counting: one in-flight wake per
// project, and no new one while a recent failure still stands.
func (s *Service) wakeShared(ctx context.Context, projectID uuid.UUID, reason string) (*hostdv1.WakeResult, error) {
	s.mu.Lock()
	if w, ok := s.flight[projectID]; ok {
		s.mu.Unlock()
		select {
		case <-w.done:
			return w.res, w.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f, ok := s.lastFail[projectID]; ok {
		if s.Now().Sub(f.at) < WakeFailCooldown {
			s.mu.Unlock()
			return nil, f.err
		}
		delete(s.lastFail, projectID)
	}
	w := &wake{done: make(chan struct{})}
	s.flight[projectID] = w
	runCtx := s.runCtx
	s.mu.Unlock()
	finish := func(res *hostdv1.WakeResult, err error) {
		w.res, w.err = res, err
		close(w.done)
		s.mu.Lock()
		delete(s.flight, projectID)
		// A wake that reached the guest clears the mark; ErrNoHost does not
		// set one, since the host coming back is exactly the retry that
		// should go straight through.
		// Nor does a refusal of the plan's memory (I-1934): the user stops
		// another machine and tries again at once.
		var refused interface{ PaymentRequired() string }
		switch {
		case w.err == nil:
			delete(s.lastFail, projectID)
		case errors.As(w.err, &refused):
		case !errors.Is(w.err, ErrNoHost):
			s.lastFail[projectID] = failedWake{at: s.Now(), err: w.err}
		}
		s.mu.Unlock()
	}
	if runCtx != nil {
		go func() {
			wctx, cancel := context.WithTimeout(runCtx, WakeTimeout)
			defer cancel()
			res, err := s.wake(wctx, projectID, reason)
			finish(res, err)
		}()
		select {
		case <-w.done:
			return w.res, w.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	res, err := s.wake(ctx, projectID, reason)
	finish(res, err)
	return w.res, w.err
}

func (s *Service) wake(ctx context.Context, projectID uuid.UUID, reason string) (*hostdv1.WakeResult, error) {
	var hostID, guestID *uuid.UUID
	var state string
	var since *time.Time
	var pauses bool
	err := s.pool.QueryRow(ctx, `select p.host_id, p.guest_id, p.state, p.resting_since, coalesce($2 = any(h.features), false)
		from projects p left join hosts h on h.id = p.host_id where p.id = $1`, projectID, Feature).
		Scan(&hostID, &guestID, &state, &since, &pauses)
	if err != nil {
		return nil, err
	}
	// Nothing to wake: a machine that is not running, or has no guest.
	if state != "running" || hostID == nil || guestID == nil {
		return &hostdv1.WakeResult{}, nil
	}
	// The `pause` feature gates the PAUSE, never the wake. A host that
	// stops naming it -- `repose.host.pauseIdle` turned off, a hostd
	// rolled back, which is what the RUNBOOK tells an operator to do
	// about a wake that fails -- still has the guests it froze before,
	// and they stay paused until something resumes them. Refusing the
	// wake there would strand exactly the machines the operator is
	// trying to rescue. A guest we believe rests is therefore always
	// sent its WakeGuest; a hostd too old to know the command answers
	// `invalid_argument`, which is a failed wake and says so, rather
	// than a machine nobody can reach.
	if !pauses && since == nil {
		return &hostdv1.WakeResult{}, nil
	}
	var wasFrozen, freezing bool
	if since != nil {
		_ = s.pool.QueryRow(ctx, `select resting_tier = 'frozen' and resting_tier_at >= resting_since from projects where id = $1`, projectID).Scan(&wasFrozen)
	}
	_ = s.pool.QueryRow(ctx, `select exists (select 1 from ops where project_id = $1 and kind = 'freeze' and state in ('pending','running'))`, projectID).Scan(&freezing)
	if (since != nil || freezing) && s.Thaw != nil {
		if err := s.Thaw(ctx, projectID); err != nil {
			return nil, err
		}
	}
	// If an async freeze op is still writing this machine's snapshot, wait
	// for it to settle before sending WakeGuest, then re-run Gate.Thaw under
	// LockPlanMemory so no concurrent start can double-spend the freed slot
	// while we waited (DECISIONS I-2587).
	if freezing {
		fctx, fcancel := context.WithTimeout(ctx, WakeTimeout)
		for freezing {
			select {
			case <-fctx.Done():
				fcancel()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, ErrTimeout
			case <-time.After(200 * time.Millisecond):
			}
			if qerr := s.pool.QueryRow(fctx, `select exists (select 1 from ops where project_id = $1 and kind = 'freeze' and state in ('pending','running'))`, projectID).Scan(&freezing); qerr != nil {
				break
			}
		}
		fcancel()
		_ = s.pool.QueryRow(ctx, `select resting_since, coalesce(resting_tier = 'frozen' and resting_tier_at >= resting_since, false) from projects where id = $1`, projectID).Scan(&since, &wasFrozen)
		if (since != nil || wasFrozen) && s.Thaw != nil {
			if err := s.Thaw(ctx, projectID); err != nil {
				return nil, err
			}
		}
	}
	restoreFrozen := func() {
		if !wasFrozen {
			return
		}
		if _, rerr := s.pool.Exec(context.WithoutCancel(ctx), `update projects
			set resting_tier = 'frozen',
			    resting_tier_at = greatest(coalesce(resting_tier_at, now()), resting_since)
			where id = $1 and resting_since is not null and resting_tier is null`, projectID); rerr != nil {
			s.log.Warn("failed to restore resting_tier=frozen after unsuccessful wake", "event", "guest_wake_fail", "project_id", projectID.String(), "err", rerr.Error())
		}
	}
	cmdID := store.NewID()
	ch := make(chan *hostdv1.Result, 1)
	s.mu.Lock()
	s.waiting[cmdID] = wakeWait{ch: ch, host: *hostID}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, cmdID)
		s.mu.Unlock()
	}()
	cmd := &hostdv1.Command{CommandId: cmdID.String(), Cmd: &hostdv1.Command_WakeGuest{
		WakeGuest: &hostdv1.WakeGuest{GuestId: guestID.String(), Reason: reason}}}
	started := s.Now()
	if err := s.send.Send(ctx, *hostID, cmd); err != nil {
		restoreFrozen()
		s.log.Warn("wake not sent", "event", "guest_wake_fail", "project_id", projectID.String(), "reason", reason, "cause", "host_not_connected")
		return nil, ErrNoHost
	}
	wctx, cancel := context.WithTimeout(ctx, WakeTimeout)
	defer cancel()
	var res *hostdv1.Result
	select {
	case res = <-ch:
	case <-wctx.Done():
		s.log.Warn("wake not answered", "event", "guest_wake_fail", "project_id", projectID.String(), "reason", reason,
			"cause", "timeout", "waited_ms", s.Now().Sub(started).Milliseconds(), "was_resting", since != nil)
		return nil, ErrTimeout
	}
	if !res.Ok {
		code := res.GetError().GetCode()
		s.log.Warn("wake refused", "event", "guest_wake_fail", "project_id", projectID.String(), "reason", reason, "cause", code)
		if code == "insufficient_capacity" {
			// Host RAM was full during thaw; hostd kept the save intact
			// (DECISIONS I-2582). Immediately restore resting_tier='frozen'
			// so plan memory is not falsely pinned until the next sample.
			if _, rerr := s.pool.Exec(ctx, `update projects
				set resting_tier = 'frozen',
				    resting_tier_at = greatest(coalesce(resting_tier_at, now()), resting_since)
				where id = $1 and state = 'running' and resting_since is not null`, projectID); rerr != nil {
				s.log.Warn("frozen tier not restored after host_busy thaw", "event", "guest_wake_fail", "project_id", projectID.String(), "err", rerr.Error())
			}
			return nil, ErrHostBusy
		}
		return nil, fmt.Errorf("resting: wake refused: %s", code)
	}
	wr := res.GetWake()
	if wr == nil {
		wr = &hostdv1.WakeResult{} // a host that answered ok without the payload
	}
	if wr.GetWaitsFor() != "" {
		// Still resting, as a save its Mac cannot read now (DECISIONS
		// I-1712): nothing woke, so the marker stays and the caller says
		// what it waits for.
		s.log.Info("wake held", "event", "guest_wake", "project_id", projectID.String(), "reason", reason, "waits_for", wr.GetWaitsFor())
		return wr, nil
	}
	s.clear(ctx, projectID)
	if wr.WasResting {
		s.log.Info("machine woken", "event", "guest_wake", "project_id", projectID.String(), "reason", reason,
			"wake_ms", int(wr.WakeMs), "waited_ms", s.Now().Sub(started).Milliseconds())
	}
	return wr, nil
}

// OnResult takes the result of a pause or a wake this service sent and
// reports whether it was one. Wired in app.go before the questions and
// the ops engine, which ignore a command_id they do not know anyway.
func (s *Service) OnResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	cmdID, err := uuid.Parse(r.CommandId)
	if err != nil {
		return false
	}
	s.mu.Lock()
	w, waiting := s.waiting[cmdID]
	rec, paused := s.pauses[cmdID]
	// A result counts only from the host the command went to (DECISIONS
	// I-1368): a host the operator does not own could otherwise answer
	// another host's command and mark a stranger's machine resting, or
	// tell a dial a frozen machine is awake. The record stays for the
	// real host's answer.
	if (waiting && w.host != hostID) || (paused && rec.host != hostID) {
		s.mu.Unlock()
		s.foreign(hostID, r.CommandId)
		return true
	}
	if paused {
		delete(s.pauses, cmdID)
	}
	s.mu.Unlock()
	switch {
	case waiting:
		select {
		case w.ch <- r:
		default:
		}
		return true
	case paused:
		s.onPauseResult(ctx, hostID, rec, r)
		return true
	}
	return false
}

// foreign logs and counts a result from a host the command was not sent
// to; the ids are the whole line (DECISIONS I-1368).
func (s *Service) foreign(hostID uuid.UUID, commandID string) {
	if s.Metrics != nil {
		s.Metrics.HostReportsRefused.WithLabelValues("foreign_command").Inc()
	}
	s.log.Warn("result from a host the command was not sent to", "event", "foreign_command", "host_id", hostID.String(), "command_id", commandID)
}

// onPauseResult records what the host did with a pause. hostd raises
// GuestResting for a pause it took, which is what writes the row; this
// writes it too, idempotently, so the marker is right even if that event
// is lost, and logs a refusal with the host's own lower_snake word.
func (s *Service) onPauseResult(ctx context.Context, hostID uuid.UUID, rec pauseRec, r *hostdv1.Result) {
	if !r.Ok {
		s.log.Warn("pause failed", "event", "guest_resting_fail", "project_id", rec.project.String(),
			"host_id", hostID.String(), "code", r.GetError().GetCode())
		return
	}
	p := r.GetPause()
	if p == nil || !p.Paused {
		why := "unknown"
		if p != nil && p.WhyNot != "" {
			why = p.WhyNot
		}
		s.log.Info("pause refused by the host", "event", "guest_resting", "project_id", rec.project.String(), "why_not", why)
		s.noteRefusal(rec.project, why, s.Now())
		return
	}
	at := time.Unix(p.At, 0).UTC()
	if p.At == 0 {
		at = s.Now().UTC()
	}
	if err := s.mark(ctx, rec.project, at); err != nil {
		s.log.Error("resting marker not written", "event", "guest_resting_fail", "project_id", rec.project.String(), "err", err.Error())
	}
}

// mark writes the marker for a machine that is now resting. Idempotent:
// it never moves a marker already set, so a repeated event or a Hello
// reconcile does not make a rest look younger than it is.
func (s *Service) mark(ctx context.Context, projectID uuid.UUID, at time.Time) error {
	_, err := s.pool.Exec(ctx, "update projects set resting_since = $2 where id = $1 and state = 'running' and resting_since is null", projectID, at)
	return err
}

// clear takes the marker and tier off a machine that is awake.
func (s *Service) clear(ctx context.Context, projectID uuid.UUID) {
	if _, err := s.pool.Exec(ctx, "update projects set resting_since = null, resting_tier = null, resting_tier_at = null where id = $1 and (resting_since is not null or resting_tier is not null)", projectID); err != nil {
		s.log.Error("resting marker not cleared", "event", "guest_resting_fail", "project_id", projectID.String(), "err", err.Error())
	}
}

// inFlight reports whether a wake for projectID is currently running in this
// process, so a concurrent Hello or GuestResting does not overwrite a thaw's
// memory claim (billing.Gate.Thaw sets resting_tier = null, resting_tier_at = now()).
func (s *Service) inFlight(projectID uuid.UUID) bool {
	s.mu.Lock()
	_, ok := s.flight[projectID]
	s.mu.Unlock()
	return ok
}

// setTier records the resting tier ("paused" or "frozen") on projects so
// Hello and GuestResting reconcile frozen machines immediately without waiting
// for the next minute's sample (DECISIONS I-2098).
func (s *Service) setTier(ctx context.Context, projectID uuid.UUID, tier string, at time.Time) (bool, error) {
	if tier != "paused" && tier != "frozen" {
		return false, nil
	}
	if s.inFlight(projectID) {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `update projects set resting_tier = $2, resting_tier_at = $3
		where id = $1 and state = 'running' and resting_since is not null and resting_since <= $3
		  and (resting_tier_at is null or resting_tier_at <= $3)
		  and (resting_tier is distinct from $2 or resting_tier_at is null or resting_tier_at < resting_since)`,
		projectID, tier, at)
	return err == nil && tag.RowsAffected() == 1, err
}

// OnEvent takes hostd's GuestResting and writes the row. It raises no
// user event and no notification: a pause is invisible, and the marker in
// the state cell is the whole surface (the brief's S6, DECISIONS I-484,
// I-485). It is deliberately not routed through the event ingest's
// state-change path, which would cancel the project's open questions --
// the very questions an answer is supposed to wake the machine for -- and
// write two rows a user reads for every pause and wake.
func (s *Service) OnEvent(ctx context.Context, hostID uuid.UUID, e *hostdv1.GuestResting) {
	gid, err := uuid.Parse(e.GuestId)
	if err != nil {
		return
	}
	p, err := store.GetProjectOnHost(ctx, s.pool, gid, hostID)
	if err != nil {
		if !errors.Is(err, store.ErrOtherHost) {
			s.log.Warn("resting event for a guest the api does not know", "event", "guest_resting", "host_id", hostID.String(), "guest_id", e.GuestId)
		}
		return
	}
	if !e.Resting {
		s.clear(ctx, p.ID)
		s.log.Info("machine awake", "event", "guest_resting", "project_id", p.ID.String(), "resting", false, "reason", e.Reason)
		return
	}
	at := time.Unix(e.At, 0).UTC()
	if e.At == 0 {
		at = s.Now().UTC()
	}
	if err := s.mark(ctx, p.ID, at); err != nil {
		s.log.Error("resting marker not written", "event", "guest_resting_fail", "project_id", p.ID.String(), "err", err.Error())
		return
	}
	tier := e.GetRestingTier()
	if tier == "paused" || tier == "frozen" {
		tierAt := s.Now().UTC()
		if p.RestingSince != nil && tierAt.Before(*p.RestingSince) {
			tierAt = *p.RestingSince
		}
		if tierAt.Before(at) {
			tierAt = at
		}
		if _, err := s.setTier(ctx, p.ID, tier, tierAt); err != nil {
			s.log.Error("resting tier not written", "event", "guest_resting_fail", "project_id", p.ID.String(), "tier", tier, "err", err.Error())
		}
	}
	s.log.Info("machine resting", "event", "guest_resting", "project_id", p.ID.String(), "resting", true, "tier", tier, "reason", e.Reason)
}

// OnHello reconciles the marker and tier from the host's own view of its
// guests, so an api or hostd restart, a lost event, or a failed thaw does
// not leave a machine marked resting when it runs, running when it rests,
// or paused when hostd holds it frozen (DECISIONS I-818, I-2098).
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	for _, g := range h.Guests {
		gid, err := uuid.Parse(g.GuestId)
		if err != nil {
			continue
		}
		p, err := store.GetProjectOnHost(ctx, s.pool, gid, hostID)
		if err != nil {
			continue // not ours, or unknown: the engine's reconcile logs it
		}
		resting := g.RestingAt != 0
		if !resting {
			if p.RestingSince != nil || p.RestingTier != nil {
				s.log.Info("resting marker cleared from Hello", "event", "guest_resting", "project_id", p.ID.String(), "resting", false)
				s.clear(ctx, p.ID)
			}
			continue
		}
		since := time.Unix(g.RestingAt, 0).UTC()
		if p.RestingSince == nil {
			if err := s.mark(ctx, p.ID, since); err != nil {
				s.log.Error("resting marker not written", "event", "guest_resting_fail", "project_id", p.ID.String(), "err", err.Error())
				continue
			}
			s.log.Info("resting marker written from Hello", "event", "guest_resting", "project_id", p.ID.String(), "resting", true)
		} else {
			since = *p.RestingSince
		}
		if tier := g.GetRestingTier(); tier == "paused" || tier == "frozen" {
			tierAt := s.Now().UTC()
			if tierAt.Before(since) {
				tierAt = since
			}
			wrote, err := s.setTier(ctx, p.ID, tier, tierAt)
			if err != nil {
				s.log.Error("resting tier not written from Hello", "event", "guest_resting_fail", "project_id", p.ID.String(), "tier", tier, "err", err.Error())
			} else if wrote {
				s.log.Info("resting tier reconciled from Hello", "event", "guest_resting", "project_id", p.ID.String(), "tier", tier)
			}
		}
	}
}
