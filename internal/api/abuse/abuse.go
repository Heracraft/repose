// Package abuse is the api's automatic response to a cryptocurrency miner
// in a guest (DECISIONS I-239) and the abuse gauges the alert rules read.
//
// A guest whose process sample names a miner (internal/abuse, the shipped
// list plus the operator's ABUSE_LIST; the name only) is stopped through the normal stop op with a snapshot, so
// nothing is lost; the stop is recorded in abuse_events, the project's
// last_error says why in plain words, the user gets an abuse_stopped
// notification and the operator gets the MinerStopped alert. The user is
// never suspended from here: that is `repose-admin users suspend`, a
// human's decision. The third stop within 24 hours puts the project on
// hold: starting it is refused until `repose-admin abuse clear`.
package abuse

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	miners "github.com/heracraft/repose/internal/abuse"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// KindMiner is abuse_events.kind and the stops counter's kind label.
const KindMiner = "miner"

// KindTrialCPU is abuse_events.kind and the stops counter's kind label for
// sustained unattended CPU on unpaid cardless cloud trials (DECISIONS I-2362).
const KindTrialCPU = "trial_cpu"

// DefaultTrialCPUPct and DefaultTrialCPUWindow are the default unattended
// high-CPU thresholds for unpaid cardless cloud trials (DECISIONS I-2362).
const (
	DefaultTrialCPUPct    = 90
	DefaultTrialCPUWindow = 30 * time.Minute
)

// PauseSender sends a PauseGuest command to a host; *hostmgr.Server satisfies it.
type PauseSender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// PauseWaiter sends a PauseGuest command and awaits the host's PauseResult so
// refusals (command_in_flight, guest_unreachable, in_use) fall back cleanly to
// snapshot-stop; *resting.Service satisfies it (DECISIONS I-2362).
type PauseWaiter interface {
	PauseNow(ctx context.Context, projectID, hostID, guestID uuid.UUID, reason string, freezeAfterS uint32) (paused bool, whyNot string, err error)
}

// EventKind is the platform event (and notification) a stop sends.
const EventKind = "abuse_stopped"

// ErrorCode prefixes projects.last_error for an abuse stop, in the
// "code: message" form every last_error has (I-159).
const ErrorCode = "abuse_stopped"

// Strikes stops within StrikeWindow put a project on hold.
const (
	Strikes      = 3
	StrikeWindow = 24 * time.Hour
)

// TermsURL is where the messages point; app sets it from DASHBOARD_URL.
var TermsURL = "https://repose.run/terms"

// Stopper enqueues the stop op; *ops.Engine satisfies it.
type Stopper interface {
	Enqueue(ctx context.Context, q store.Querier, n ops.NewOp, allowQueue bool) (uuid.UUID, error)
	Kick()
}

// EventSink records the user-facing event; events.Ingest.Platform
// satisfies it.
type EventSink interface {
	Platform(ctx context.Context, projectID uuid.UUID, kind, summary string) error
}

// Guard watches samples for miners and refreshes the abuse gauges.
type Guard struct {
	pool   *db.Pool
	stop   Stopper
	events EventSink
	m      *metrics.M
	log    *slog.Logger
	Now    func() time.Time
	// List is the miners a guest is stopped for: the shipped default
	// plus the operator's ABUSE_LIST (DECISIONS I-1826).
	List *miners.List
	// PauseSync sends PauseGuest{Reason: "abuse_cpu", FreezeAfterS: 1} and
	// awaits PauseResult so host refusals fall back to snapshot-stop
	// (DECISIONS I-2362). Preferred over Pause when set.
	PauseSync PauseWaiter
	// Pause sends PauseGuest asynchronously (used in unit tests when PauseSync
	// is nil). When both are nil or unsupported on the host, the guard falls
	// back to snapshot-stop.
	Pause PauseSender
	// TrialCPUPct and TrialCPUWindow configure the unpaid cloud trial
	// unattended sustained-CPU guard (defaults 90% and 30m).
	TrialCPUPct    int
	TrialCPUWindow time.Duration
}

// New builds a guard.
func New(pool *db.Pool, stop Stopper, events EventSink, m *metrics.M, log *slog.Logger) *Guard {
	return &Guard{pool: pool, stop: stop, events: events, m: m, log: log, Now: time.Now, List: miners.Default}
}

// StoppedMessage is the reason shown on `repose status` and the dashboard
// after a stop, and the notification's text.
func StoppedMessage(process string) string {
	return fmt.Sprintf("stopped: a cryptocurrency miner (%s) was running; mining is not allowed on repose, see the terms at %s", process, TermsURL)
}

// OnSamples stops every running guest whose sample names a miner. It runs
// after meter ingest on the host stream; a failure is logged and retried
// by the next sample a minute later, so a miner that survives one error
// does not survive the next.
func (g *Guard) OnSamples(ctx context.Context, hostID uuid.UUID, s *hostdv1.Samples) {
	ts := time.Unix(s.Ts, 0).UTC()
	if s.Ts == 0 {
		ts = g.Now().UTC()
	}
	for _, gs := range s.Guests {
		if gs.State != "running" {
			continue
		}
		process := ""
		for _, p := range gs.Procs {
			if name, ok := g.List.MinerName(p.Comm); ok {
				process = name
				break
			}
		}
		if process == "" {
			continue
		}
		if err := g.stopForMiner(ctx, hostID, gs.GuestId, process, ts); err != nil && ctx.Err() == nil {
			g.log.Error("abuse stop failed", "event", "abuse_stop_fail", "host_id", hostID.String(), "guest_id", gs.GuestId, "kind", KindMiner, "err", err.Error())
		}
	}
}

// stopForMiner is idempotent: a project that is not running, whose sample
// predates its current start (a resent sample from before the last stop),
// or that already has an op in flight (this stop, still running) is left
// alone, so one miner is one stop however many samples name it.
func (g *Guard) stopForMiner(ctx context.Context, hostID uuid.UUID, guestID, process string, sampleTS time.Time) error {
	gid, err := uuid.Parse(guestID)
	if err != nil {
		return nil
	}
	// Only the host a project is placed on can have it stopped (I-447).
	p, err := store.GetProjectOnHost(ctx, g.pool, gid, hostID)
	if err != nil {
		if db.IsNoRows(err) || errors.Is(err, store.ErrOtherHost) {
			return nil
		}
		return err
	}
	// Sample times are whole seconds.
	if p.StartedAt != nil && sampleTS.Before(p.StartedAt.Truncate(time.Second)) {
		return nil
	}
	var (
		opID   uuid.UUID
		strike int
		hold   bool
		acted  bool
	)
	err = db.InTx(ctx, g.pool, func(tx db.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, "select state from projects where id = $1 for update", p.ID).Scan(&state); err != nil {
			return err
		}
		if state != "running" && state != "starting" {
			return nil
		}
		id, err := g.stop.Enqueue(ctx, tx, ops.NewOp{
			Kind: ops.KindStop, ProjectID: &p.ID, Phases: ops.PlanStop(),
			Params: map[string]any{"snapshot": true, "reason": "abuse"},
		}, false)
		if errors.Is(err, ops.ErrOpInProgress) {
			return nil
		}
		if err != nil {
			return err
		}
		var before int
		if err := tx.QueryRow(ctx, `select count(*) from abuse_events where project_id = $1 and kind = $2 and cleared_at is null and ts > $3`,
			p.ID, KindMiner, g.Now().Add(-StrikeWindow)).Scan(&before); err != nil {
			return err
		}
		strike = before + 1
		hold = strike >= Strikes
		if _, err := tx.Exec(ctx, `insert into abuse_events (id, project_id, user_id, ts, kind, detail, op_id, hold) values ($1, $2, $3, $4, $5, $6, $7, $8)`,
			store.NewID(), p.ID, p.UserID, g.Now(), KindMiner, map[string]any{"process": process}, id, hold); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "update projects set last_error = $2 where id = $1", p.ID, ErrorCode+": "+StoppedMessage(process)); err != nil {
			return err
		}
		opID, acted = id, true
		return nil
	})
	if err != nil || !acted {
		return err
	}
	g.stop.Kick()
	g.m.AbuseStopsTotal.WithLabelValues(KindMiner).Inc()
	g.log.Warn("guest stopped: a miner was running", "event", "abuse_stop", "project_id", p.ID.String(), "user_id", p.UserID.String(),
		"op_id", opID.String(), "kind", KindMiner, "process", process, "count", strike, "hold", hold)
	summary := StoppedMessage(process)
	if hold {
		summary += fmt.Sprintf(". This is the %d%s stop in 24 hours, so %s cannot be started again until we have reviewed it", strike, ordinal(strike), p.Slug)
	}
	if g.events != nil {
		if err := g.events.Platform(ctx, p.ID, EventKind, summary); err != nil {
			return fmt.Errorf("abuse_stopped event: %w", err)
		}
	}
	return nil
}

func ordinal(n int) string {
	switch {
	case n%100 >= 11 && n%100 <= 13:
		return "th"
	case n%10 == 1:
		return "st"
	case n%10 == 2:
		return "nd"
	case n%10 == 3:
		return "rd"
	}
	return "th"
}

// Hold is a project that may not start: the newest held stop.
type Hold struct {
	Kind    string
	Process string
	At      time.Time
}

// StartHold reports whether projectID is on hold (an uncleared held stop).
func StartHold(ctx context.Context, q store.Querier, projectID uuid.UUID) (*Hold, error) {
	var h Hold
	err := q.QueryRow(ctx, `select kind, coalesce(detail->>'process', ''), ts from abuse_events
		where project_id = $1 and hold and cleared_at is null order by ts desc limit 1`, projectID).Scan(&h.Kind, &h.Process, &h.At)
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// HoldMessage is the refusal a start of a held project gets.
func HoldMessage(slug string, h *Hold) string {
	if h != nil && h.Kind == KindTrialCPU {
		return fmt.Sprintf("%s is on hold: it hit the free trial unattended CPU limit %d times within 24 hours (%s). It cannot be started until we review it; reply to the notification or write to the contact address on the site",
			slug, Strikes, TermsURL)
	}
	return fmt.Sprintf("%s is on hold: it was stopped %d times within 24 hours because a cryptocurrency miner (%s) was running, and mining is not allowed on repose (%s). It cannot be started until we review it; reply to the notification or write to the contact address on the site",
		slug, Strikes, h.Process, TermsURL)
}

// TrialCPUFrozenMessage explains an unpaid cloud trial unattended CPU freeze/stop.
func TrialCPUFrozenMessage(action string, pct int, window time.Duration) string {
	mins := max(1, int(window/time.Minute))
	verb := "frozen"
	if action == "stop" {
		verb = "stopped"
	}
	return fmt.Sprintf("%s: sustained unattended CPU above %d%% for %d minutes on a free cloud trial with no SSH or Workspace session; reconnect to continue, or see %s",
		verb, pct, mins, TermsURL)
}

// trialBusyUnattendedSQL finds running, non-resting fleet projects owned by
// active unpaid cardless cloud trial users that sustained high CPU over the
// window with zero SSH, tmux, gateway, or Workspace sessions (DECISIONS I-2362).
var trialBusyUnattendedSQL = `select p.id, p.user_id, p.slug, p.host_id, p.guest_id,
	coalesce('pause' = any(h.features), false) as host_pauses,
	round(100.0 * sum(m.cpu_ns)::float8 / (count(*) * 60e9 * max(` + scheduler.ClassMilliVCPUSQL("m.class") + `) / 1000.0))::integer as cpu_pct
from projects p
join hosts h on h.id = p.host_id
join meter_samples m on m.project_id = p.id
where p.state = 'running' and p.destroyed_at is null and p.resting_since is null
  and p.host_id is not null and p.guest_id is not null
  and h.owner_account_id is null
  and m.ts > $1 and m.ts <= $2 and m.state = 'running' and not m.resting
  and (p.workspace_active_at is null or p.workspace_active_at <= $1)
  and exists (
	select 1 from user_passes up join users u on u.id = up.user_id
	where up.user_id = p.user_id and up.kind = 'cloud_trial'
	  and up.closed_at is null and up.ends_at > $2
	  and u.billing_status <> 'exempt' and u.deleted_at is null
	  and not exists (select 1 from subscriptions s where s.user_id = up.user_id and s.status in ('trialing','active','past_due'))
  )
  and not exists (select 1 from ops o where o.project_id = p.id and o.state in ('pending','running'))
  and not exists (select 1 from gateway_sessions gs where gs.project_id = p.id and gs.opened_at > $2 - interval '24 hours')
  and not exists (select 1 from abuse_events ae where ae.project_id = p.id and ae.kind = 'trial_cpu' and ae.ts > $1)
group by p.id, p.user_id, p.slug, p.host_id, p.guest_id, h.features
having min(m.ts) <= $3 and count(*) >= $4
   and sum(m.cpu_ns)::float8 / (count(*) * 60e9 * max(` + scheduler.ClassMilliVCPUSQL("m.class") + `) / 1000.0) >= $5
   and max(m.ssh_sessions) = 0 and max(m.tmux_clients) = 0
   and bool_and(m.guestd_ok)`

// CheckTrialCPU inspects unpaid cardless cloud trial fleet machines for
// sustained unattended CPU abuse (>90% CPU for 30m, or throttled >=70% CPU for
// 60m, with zero SSH or Workspace sessions) and auto-freezes (strikes 1-2) or
// stops + holds (strike 3+) while emitting operator alerts and user
// notifications (DECISIONS I-2362).
func (g *Guard) CheckTrialCPU(ctx context.Context) (int, error) {
	now := g.Now().UTC()
	pct := g.TrialCPUPct
	if pct <= 0 || pct > 100 {
		pct = DefaultTrialCPUPct
	}
	win := g.TrialCPUWindow
	if win <= 0 {
		win = DefaultTrialCPUWindow
	}
	type rule struct {
		pct int
		win time.Duration
	}
	rules := []rule{{pct: pct, win: win}}
	if slowPct := max(pct-20, 60); slowPct < pct {
		rules = append(rules, rule{pct: slowPct, win: 2 * win})
	}
	seen := map[uuid.UUID]bool{}
	acted := 0
	for _, rl := range rules {
		minSamples := max(3, int(rl.win.Minutes()*0.8))
		slack := max(time.Minute, rl.win/6)
		oldestCutoff := now.Add(-rl.win + slack)
		rows, err := g.pool.Query(ctx, trialBusyUnattendedSQL, now.Add(-rl.win), now, oldestCutoff, minSamples, float64(rl.pct)/100.0)
		if err != nil {
			return acted, fmt.Errorf("trial busy unattended: %w", err)
		}
		type cand struct {
			projectID  uuid.UUID
			userID     uuid.UUID
			slug       string
			hostID     uuid.UUID
			guestID    uuid.UUID
			hostPauses bool
			cpuPct     int
		}
		var cands []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.projectID, &c.userID, &c.slug, &c.hostID, &c.guestID, &c.hostPauses, &c.cpuPct); err != nil {
				rows.Close()
				return acted, err
			}
			cands = append(cands, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return acted, err
		}
		for _, c := range cands {
			if seen[c.projectID] {
				continue
			}
			seen[c.projectID] = true
			did, err := g.actTrialCPU(ctx, c.projectID, c.userID, c.slug, c.hostID, c.guestID, c.hostPauses, c.cpuPct, rl.pct, rl.win, now)
			if err != nil && ctx.Err() == nil {
				g.log.Error("trial cpu guard failed", "event", "abuse_stop_fail", "project_id", c.projectID.String(), "kind", KindTrialCPU, "err", err.Error())
				continue
			}
			if did {
				acted++
			}
		}
	}
	return acted, nil
}

func (g *Guard) actTrialCPU(ctx context.Context, projectID, userID uuid.UUID, slug string, hostID, guestID uuid.UUID, hostPauses bool, observedPct, thresholdPct int, win time.Duration, now time.Time) (bool, error) {
	var (
		strike  int
		hold    bool
		action  string
		didAct  bool
		stopOps bool
	)
	canPause := hostPauses && (g.PauseSync != nil || g.Pause != nil)
	err := db.InTx(ctx, g.pool, func(tx db.Tx) error {
		var state string
		var restingSince *time.Time
		if err := tx.QueryRow(ctx, "select state, resting_since from projects where id = $1 for update", projectID).Scan(&state, &restingSince); err != nil {
			return err
		}
		if state != "running" || restingSince != nil {
			return nil
		}
		var recent bool
		if err := tx.QueryRow(ctx, "select exists (select 1 from abuse_events where project_id = $1 and kind = $2 and ts > $3)", projectID, KindTrialCPU, now.Add(-win)).Scan(&recent); err != nil {
			return err
		}
		if recent {
			return nil
		}
		var before int
		if err := tx.QueryRow(ctx, `select count(*) from abuse_events where project_id = $1 and kind = $2 and cleared_at is null and ts > $3`,
			projectID, KindTrialCPU, now.Add(-StrikeWindow)).Scan(&before); err != nil {
			return err
		}
		strike = before + 1
		hold = strike >= Strikes
		var opID *uuid.UUID
		if !hold && canPause {
			action = "freeze"
		} else {
			action = "stop"
			id, err := g.stop.Enqueue(ctx, tx, ops.NewOp{
				Kind: ops.KindStop, ProjectID: &projectID, Phases: ops.PlanStop(),
				Params: map[string]any{"snapshot": true, "reason": "abuse"},
			}, false)
			if errors.Is(err, ops.ErrOpInProgress) {
				return nil
			}
			if err != nil {
				return err
			}
			opID = &id
			stopOps = true
		}
		msg := TrialCPUFrozenMessage(action, thresholdPct, win)
		if _, err := tx.Exec(ctx, `insert into abuse_events (id, project_id, user_id, ts, kind, detail, op_id, hold) values ($1, $2, $3, $4, $5, $6, $7, $8)`,
			store.NewID(), projectID, userID, now, KindTrialCPU, map[string]any{
				"cpu_pct": observedPct, "threshold_pct": thresholdPct, "window_m": int(win / time.Minute), "action": action,
			}, opID, hold); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "update projects set last_error = $2 where id = $1", projectID, ErrorCode+": "+msg); err != nil {
			return err
		}
		didAct = true
		return nil
	})
	if err != nil || !didAct {
		return false, err
	}
	if action == "freeze" {
		paused := false
		if g.PauseSync != nil {
			ok, whyNot, perr := g.PauseSync.PauseNow(ctx, projectID, hostID, guestID, "abuse_cpu", 1)
			paused = perr == nil && ok
			if !paused {
				g.log.Warn("trial cpu freeze refused; falling back to snapshot-stop", "event", "abuse_stop",
					"project_id", projectID.String(), "why_not", whyNot)
			}
		} else if g.Pause != nil {
			cmd := &hostdv1.Command{
				CommandId: store.NewID().String(),
				Cmd: &hostdv1.Command_PauseGuest{
					PauseGuest: &hostdv1.PauseGuest{
						GuestId:      guestID.String(),
						Reason:       "abuse_cpu",
						StayPaused:   false,
						FreezeAfterS: 1,
					},
				},
			}
			paused = g.Pause.Send(ctx, hostID, cmd) == nil
		}
		if !paused {
			// Fallback to snapshot-stop if pause could not be delivered or was refused.
			if _, enqErr := g.stop.Enqueue(ctx, g.pool, ops.NewOp{
				Kind: ops.KindStop, ProjectID: &projectID, Phases: ops.PlanStop(),
				Params: map[string]any{"snapshot": true, "reason": "abuse"},
			}, false); enqErr == nil {
				stopOps = true
				action = "stop"
				msg := TrialCPUFrozenMessage(action, thresholdPct, win)
				_, _ = g.pool.Exec(ctx, "update projects set last_error = $2 where id = $1", projectID, ErrorCode+": "+msg)
			}
		}
	}
	if stopOps {
		g.stop.Kick()
	}
	if g.m != nil {
		g.m.AbuseStopsTotal.WithLabelValues(KindTrialCPU).Inc()
	}
	g.log.Warn("free trial guest guarded for sustained unattended CPU", "event", "abuse_stop",
		"project_id", projectID.String(), "user_id", userID.String(),
		"kind", KindTrialCPU, "action", action, "cpu_pct", observedPct, "count", strike, "hold", hold)
	summary := TrialCPUFrozenMessage(action, thresholdPct, win)
	if hold {
		summary += fmt.Sprintf(". This is the %d%s alert in 24 hours, so %s cannot be started again until we have reviewed it", strike, ordinal(strike), slug)
	}
	if g.events != nil {
		if err := g.events.Platform(ctx, projectID, EventKind, summary); err != nil {
			return true, fmt.Errorf("abuse_stopped event: %w", err)
		}
	}
	return true, nil
}

// Clear lifts every uncleared stop of a project (the hold and the strikes
// toward the next one) and returns how many it cleared.
func Clear(ctx context.Context, q store.Querier, projectID uuid.UUID, actor string) (int64, error) {
	tag, err := q.Exec(ctx, "update abuse_events set cleared_at = now(), cleared_by = $2 where project_id = $1 and cleared_at is null", projectID, actor)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// busyUnattendedSQL counts projects that for the last six hours ran every
// vCPU at 90 percent or more with no SSH session, no tmux client and no
// agent in any sample, and guestd answering in all of them (a sample with
// guestd down says nothing about who is attached). An agent running for
// hours unattended is the product, so a present agent excludes a project.
// cpu_ns is the guest unit's CPU per sample, about 60 s apart.
var busyUnattendedSQL = `select count(*) from (
	select project_id from meter_samples
	where ts > $1 and state = 'running'
	group by project_id
	having min(ts) < $2 and count(*) >= $3
	   and sum(cpu_ns)::float8 / (count(*) * 60e9 * max(` + scheduler.ClassMilliVCPUSQL("class") + `) / 1000.0) >= 0.9
	   and max(ssh_sessions) = 0 and max(tmux_clients) = 0
	   and max(jsonb_array_length(coalesce(agents, '[]'::jsonb))) = 0
	   and bool_and(guestd_ok)
) s`

// BusyUnattendedWindow is how long a guest must be busy with nobody there.
const BusyUnattendedWindow = 6 * time.Hour

// egressHighSQL counts projects over a terabyte of egress in 24 hours, the
// input of EgressHigh.
const egressHighSQL = `select count(*) from (
	select project_id from meter_samples where ts > $1 group by project_id having sum(net_tx) > 1e12
) s`

// Refresh recomputes the gauges the abuse alerts read. Every replica may
// run it; the queries only read and the alerts take the max.
func (g *Guard) Refresh(ctx context.Context) error {
	now := g.Now()
	var busy int
	// 300 samples of the 360 a six-hour window holds: the guest ran the
	// whole window, with room for a missed minute or a hostd restart.
	if err := g.pool.QueryRow(ctx, busyUnattendedSQL, now.Add(-BusyUnattendedWindow), now.Add(-BusyUnattendedWindow+10*time.Minute), 300).Scan(&busy); err != nil {
		return fmt.Errorf("busy unattended: %w", err)
	}
	g.m.AbuseBusyUnattendedProjects.Set(float64(busy))
	var egress int
	if err := g.pool.QueryRow(ctx, egressHighSQL, now.Add(-24*time.Hour)).Scan(&egress); err != nil {
		return fmt.Errorf("egress high: %w", err)
	}
	g.m.EgressAlertProjects.Set(float64(egress))
	var held int
	if err := g.pool.QueryRow(ctx, "select count(distinct project_id) from abuse_events where hold and cleared_at is null").Scan(&held); err != nil {
		return fmt.Errorf("held: %w", err)
	}
	g.m.AbuseHeldProjects.Set(float64(held))
	return nil
}
