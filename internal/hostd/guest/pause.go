package guest

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/hostd/vsockrpc"
)

// The idle pause (DECISIONS I-818). A machine nobody is using has its
// vCPUs stopped and its memory left resident on the host: every process,
// socket and open file survives, the hypervisor, virtiofsd, tap and vsock
// stay up, and the guest comes back in milliseconds. Nothing is written
// anywhere, so a paused guest's secrets stay where they were and there is
// no fourth home for one (CLAUDE.md, "Secrets have three homes").
//
// The api decides which machine may rest and hostd executes (S1 of
// docs/workstreams/18-idle-pause.md): two of the rule's terms live only in
// Postgres. hostd keeps the safeties only it can see -- a command in
// flight for the guest, the host going down, a user timer about to fire --
// and it wakes a guest itself before anything that needs guestd.
//
// `resting` is a marker on a guest whose state stays `running` (S2). A
// new state string would stop billing counting the minute, break the
// ten-value enum of docs/interfaces/README.md and the label set of
// repose_host_guests, and be dropped by the api's Hello reconcile.

// FeaturePause is the Hello feature that says this hostd takes PauseGuest
// and WakeGuest.
const FeaturePause = "pause"

// PauseHold is how close the next user timer inside the guest may be
// before a pause is refused. A machine whose cron is about to run is a
// machine in use; waking for it is the armed wake below, and 15 minutes
// is the same quiet window the api's rule reads.
var PauseHold = 15 * time.Minute

// TimerWakeLead is how far ahead of a user timer's elapse hostd wakes the
// guest, so the guest is running, its clock set and systemd's own timers
// recalculated before the moment arrives.
var TimerWakeLead = time.Minute

// PrepareTimeout bounds each of the pause's two Execs in the guest (the
// write-back and the timer read), as the park's write-back is bounded
// (park.go).
var PrepareTimeout = 10 * time.Second

// Balloon drain settle parameters before vm.pause (DECISIONS I-2353):
// after drop_caches + compact_memory, Linux's mm/page_reporting.c waits
// PAGE_REPORTING_DELAY (2 * HZ = 2 s) before its first batch and then
// reports ~384 MiB pageblock batches every ~2 s. BalloonSettleMin and
// BalloonSettleStable exceed that 2 s cadence (2.5 s) so an already-lean
// guest finishes in 2.5 s while a cache-heavy guest drains multi-GB page
// caches out of host memfd before vm.pause freezes the vCPUs.
var (
	BalloonSettleMax      = 18 * time.Second
	BalloonSettleMin      = 2500 * time.Millisecond
	BalloonSettlePoll     = 250 * time.Millisecond
	BalloonSettleStable   = 2500 * time.Millisecond
	BalloonSettleFallback = 2500 * time.Millisecond
	BalloonDropEpsilon    = uint64(4 << 20) // 4 MiB
)

// WakeResumeWait is how long vm.resume is retried until vm.info says the
// VM runs, and WakeGuestdWait how long guestd then has to answer. Both
// are inside the gateway's 10 s dial budget together.
var (
	WakeResumeWait = 5 * time.Second
	WakeGuestdWait = 5 * time.Second
	wakeResumePoll = 50 * time.Millisecond
	// maxWakeResumePoll caps the backoff resumeVM grows from
	// wakeResumePoll, so a resume that takes its whole budget costs a
	// handful of vm.info calls rather than a hundred (I-920).
	maxWakeResumePoll = 800 * time.Millisecond
)

// why_not words of PauseResult. A refusal is not a failure: the api reads
// the word and tries again at its next tick.
const (
	whyNotRunning      = "not_running"
	whyAlreadyResting  = "already_resting"
	whyCommandInFlight = "command_in_flight"
	whyHostStopping    = "host_stopping"
	// whyImageArriving is a guest whose base image is still on its way to
	// the host (DECISIONS I-2678).
	whyImageArriving = "image_arriving"
	// whyParked is the host-restart park (I-652), not the idle pause: a
	// guest with a park record is mid-park or waiting for an unpark. The
	// word a USER reads for an idle pause is "frozen" (I-826); these are
	// hostd's own log and metric words, and `already_resting` is the one
	// that means "this feature has it".
	whyParked           = "parked"
	whyTimerDue         = "timer_due"
	whyGuestUnreachable = "guest_unreachable"
	// whyInUse: a session or a tmux client appeared between the api's
	// newest sample and this pause.
	whyInUse = "in_use"
)

// Pause reasons hostd raises itself.
const (
	PauseReasonIdle     = "idle"
	PauseReasonOperator = "operator"
	PauseReasonAbuseCPU = "abuse_cpu"
	WakeReasonKeepAwake = "keep_awake"
	WakeReasonTimer     = "timer"
	WakeReasonCommand   = "command"
	// The api's words (internal/api/resting): a session through the
	// gateway, an op's wake phase, an answer carried to a waiting agent.
	WakeReasonConnect = "connect"
	WakeReasonOp      = "op"
	WakeReasonAnswer  = "answer"
)

// pauseReason bounds a caller's reason to the label enum of
// repose_host_guest_pause_total: a reason string from the api must not
// grow the series without bound.
func pauseReason(reason string) string {
	switch reason {
	case PauseReasonIdle, PauseReasonOperator, PauseReasonAbuseCPU, WakeReasonKeepAwake, WakeReasonTimer, WakeReasonCommand,
		// internal/api/resting's own words for a wake. They are most of
		// the wakes there are, so collapsing them into `other` would
		// leave the label saying nothing (metrics.PauseReasons).
		WakeReasonConnect, WakeReasonOp, WakeReasonAnswer:
		return reason
	}
	return "other"
}

// restingMark is the guest's marker, from the Manager's own map rather
// than bbolt: the sampler, the monitor and every session caller read it,
// and bbolt is the record, not the hot path. It is loaded at Reconcile and
// written only by setResting and setState. restMu, not mu: the monitor
// goroutine calls this, and Close holds mu while it waits for that
// goroutine (manager.go).
func (m *Manager) restingMark(id string) *state.Resting {
	m.restMu.Lock()
	defer m.restMu.Unlock()
	return m.restingNow[id]
}

// Resting reports whether the guest's vCPUs are stopped (the operator
// view and the sampler).
func (m *Manager) Resting(id string) bool { return m.restingMark(id) != nil }

// setResting writes the marker and tells the api. It is deliberately not
// setState: the guest's state does not change, and a state change would
// move repose_host_guests, emit a guest_state event the api routes
// through its state-change path, and cancel the project's open questions.
func (m *Manager) setResting(g *state.Guest, r *state.Resting, reason string) error {
	g.Resting = r
	if err := m.d.State.PutGuest(g); err != nil {
		return err
	}
	m.writeGuestJSON(g)
	m.noteResting(g.GuestID, r)
	at := m.d.Now()
	tier := ""
	if r != nil {
		at = r.Since
		tier = m.restTier(g)
	}
	m.log(g).Info("guest resting changed", "event", "guest_resting", "resting", r != nil, "reason", reason)
	m.emitEvent(&hostdv1.Event_GuestResting{GuestResting: &hostdv1.GuestResting{
		GuestId: g.GuestID, Resting: r != nil, At: at.Unix(), Reason: reason, RestingTier: tier,
	}})
	return nil
}

// noteResting keeps the in-memory map and the resting gauge in step with
// bbolt. A nil mark also disarms the guest's timer wake.
func (m *Manager) noteResting(id string, r *state.Resting) {
	m.restMu.Lock()
	delete(m.freezeHolds, id) // a new rest, or none: the last one's hold is gone
	if r == nil {
		delete(m.restingNow, id)
		if t := m.timerWakes[id]; t != nil {
			t.Stop()
			delete(m.timerWakes, id)
		}
	} else {
		m.restingNow[id] = r
	}
	n := len(m.restingNow)
	m.restMu.Unlock()
	if m.d.Metrics != nil {
		m.d.Metrics.GuestsResting.Set(float64(n))
	}
}

// wakeLock serialises the wakes of one guest: the command, hostd's own
// wake before a session caller, and the armed timer wake may all arrive
// at once, and only one may drive vm.resume.
func (m *Manager) wakeLock(id string) *sync.Mutex {
	l, _ := m.wakeLocks.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

// --- pause ------------------------------------------------------------

// pause answers a PauseGuest. Every refusal is `ok` with paused=false and
// a lower_snake why_not; only a guest hostd cannot act on at all is an
// error.
func (m *Manager) pause(ctx context.Context, commandID string, c *hostdv1.PauseGuest) (*hostdv1.PauseResult, *Error) {
	reason := c.Reason
	if reason == "" {
		reason = PauseReasonIdle
	}
	g, gerr := m.getGuest(c.GuestId)
	if gerr != nil {
		m.countPause(reason, "failed")
		return nil, gerr
	}
	refuse := func(why string) (*hostdv1.PauseResult, *Error) {
		m.countPause(reason, "refused")
		m.log(g).Info("pause refused", "event", "guest_resting", "reason", reason, "why_not", why)
		return &hostdv1.PauseResult{Paused: false, WhyNot: why}, nil
	}
	switch {
	case m.Stopping(ctx):
		return refuse(whyHostStopping)
	case g.State != StateRunning:
		return refuse(whyNotRunning)
	case g.Resting != nil:
		return refuse(whyAlreadyResting)
	case m.commandInFlight(g.GuestID, commandID) || reason == PauseReasonIdle && m.layerOnTrial(g.GuestID):
		return refuse(whyCommandInFlight)
	case m.onArriving(g.GuestID):
		return refuse(whyImageArriving)
	case reason == PauseReasonIdle && m.hasLocalSessions(g.GuestID):
		return refuse(whyCommandInFlight)
	}
	// A guest with a park record is mid-park or waiting for an unpark;
	// its hypervisor is paused or gone and the park owns it (S7).
	if m.fcfg().RecordDir != "" {
		if r, _ := m.records().Get(g.GuestID); r != nil {
			return refuse(whyParked)
		}
	}
	sess, serr := m.session(g.GuestID)
	if serr != nil {
		return refuse(whyGuestUnreachable)
	}
	// Every refusal comes before anything is done TO the guest. The api
	// asks once a minute, so a guest that is refused every time -- one
	// with a timer due inside the hold, which is a guest with a timer
	// every few minutes -- would otherwise have its page cache dropped
	// once a minute for ever (the write-back below is what drops it).
	// An unattended CPU abuse freeze skips the user timer, so a guest cannot
	// defeat the miner guard by scheduling a short one (DECISIONS I-2362). An
	// unpaid trial's timers count as anyone's (I-2648).
	var next time.Time
	if reason != PauseReasonAbuseCPU {
		next = m.nextUserTimer(ctx, g, sess)
		if !next.IsZero() && next.Sub(m.d.Now()) < PauseHold {
			return refuse(whyTimerDue)
		}
	}
	// Nothing opened a session since the api read its samples. The api's
	// newest sample can be a minute old and its own terms are the
	// authority on what is idle, but a pause that lands on a session
	// opened in that minute freezes a user mid-keystroke, and the
	// gateway's relay then kills their session on its keepalive rather
	// than waking anything. A fresh read costs one vsock round trip.
	if sr, err := sess.Sample(ctx); err == nil && sr != nil {
		if sg := sr.GetSignals(); sg.GetSshSessions() > 0 || sg.GetTmuxClients() > 0 {
			return refuse(whyInUse)
		}
	}
	// The write-back the park already does before it pauses
	// (park.go): every dirty page reaches the volume while the guest
	// still runs, and a guest with the balloon also drops its page cache
	// and compacts fragmented free pages into pageblock-order runs so
	// virtio-balloon free-page reporting punches those pages out of host
	// memfd before vm.pause freezes the vCPUs (DECISIONS I-2353).
	// A Mac's guest writes zeros over that memory instead (wipe.go).
	if m.writeBackForRest(ctx, commandID, g, sess, "pause") {
		// Several seconds may have passed while the memory went back; re-check
		// stopping, in-flight commands and active user sessions before pausing
		// so a user who connected during the settle is never frozen mid-keystroke.
		switch {
		case m.Stopping(ctx):
			return refuse(whyHostStopping)
		case m.commandInFlight(g.GuestID, commandID) || reason == PauseReasonIdle && m.layerOnTrial(g.GuestID):
			return refuse(whyCommandInFlight)
		}
		if sr, serr := sess.Sample(ctx); serr == nil && sr != nil {
			if sg := sr.GetSignals(); sg.GetSshSessions() > 0 || sg.GetTmuxClients() > 0 {
				return refuse(whyInUse)
			}
		}
	}
	sock := ch.APISocket(m.guestDir(g.GuestID))
	// The record goes down BEFORE the pause, the way the park writes
	// its own record before it pauses (park.go) and for the same
	// reason: a hostd that dies between the two leaves a guest whose
	// vCPUs are stopped, and the recoverable direction is a mark with no
	// pause, not a pause with no mark. Reconcile reads vm.info for a
	// marked guest and clears a mark the hypervisor contradicts, so a
	// write that lands and a pause that then fails costs one skipped
	// guest-side sample; the other order costs a guest nothing would
	// ever wake and a `repose start` that cold-boots it (I-824).
	at := m.d.Now()
	mark := &state.Resting{Since: at, Reason: pauseReason(reason), NextTimer: next, StayPaused: c.StayPaused, FreezeAfterS: c.FreezeAfterS}
	if err := m.setResting(g, mark, reason); err != nil {
		m.countPause(reason, "failed")
		m.log(g).Error("resting mark not written; guest keeps running", "event", "guest_resting", "err", err.Error())
		return nil, errf(CodeInternal, "state write: %v", err)
	}
	if err := m.restPause(ctx, g, sock); err != nil {
		// The mark is down and the guest runs. Take it off; a mark the
		// hypervisor contradicts is cleared at the next reconcile too,
		// but until then the sampler would skip this guest's own
		// signals, and a wake would be sent for a guest that never
		// paused.
		if cerr := m.setResting(g, nil, "pause_failed"); cerr != nil {
			// Now the record says resting and the guest is not, and
			// nothing here can fix it. Reconcile corrects it at hostd's
			// next start; until then this guest's samples carry the
			// signals it had, so the operator is told rather than left
			// to read a stale sample as the truth.
			m.Warn("guest_resting_stale", "guest "+g.GuestID+": marked resting but the hypervisor never paused")
			m.log(g).Error("resting mark not cleared after a failed pause", "event", "guest_resting", "err", cerr.Error())
		}
		m.countPause(reason, "failed")
		m.log(g).Error("pause failed; guest keeps running", "event", "guest_resting", "err", err.Error())
		return nil, errf(CodeInternal, "cloud-hypervisor vm.pause: %v", err)
	}
	m.armTimerWake(g)
	m.countPause(reason, "paused")
	return &hostdv1.PauseResult{Paused: true, At: at.Unix()}, nil
}

// writeBackForRest has a guest write its dirty pages to its volume before
// its vCPUs stop, and give back the memory it does not use where the host
// has a way to: free page reporting, or the wipe. A failure is logged and
// stops nothing: the rest is worth having without it, since nothing is
// written to disk and the guest keeps running. It reports whether memory
// was given back, which takes long enough for the guest to be in use
// again.
func (m *Manager) writeBackForRest(ctx context.Context, commandID string, g *state.Guest, sess vsockclient.Session, step string) bool {
	if m.cfg.WipeFreed {
		m.wipe(ctx, g, sess, step, 0, 3, wipeLeaveRestMiB, wipeMinMiB)
		return true
	}
	hasBalloon := m.argsHaveBalloon(g.GuestID)
	var before uint64
	var haveBefore bool
	script := "sync"
	if hasBalloon {
		before, haveBefore = m.readMemoryCurrent(ctx, g)
		script = "sync; echo 3 > /proc/sys/vm/drop_caches; [ -w /proc/sys/vm/compact_memory ] && echo 1 > /proc/sys/vm/compact_memory || true"
	}
	dctx, cancel := context.WithTimeout(ctx, PrepareTimeout)
	defer cancel()
	r, err := sess.Exec(dctx, []string{"/bin/sh", "-c", script}, uint32(PrepareTimeout/time.Second), "")
	if err != nil || r.GetExitCode() != 0 {
		m.log(g).Warn("guest cache write-back failed before the "+step, "event", "guest_resting")
		return false
	}
	if !hasBalloon || m.cfg.Park.Settle < 0 {
		return false
	}
	m.settleBalloon(ctx, g, commandID, before, haveBefore)
	return true
}

func (m *Manager) countPause(reason, result string) {
	if m.d.Metrics != nil {
		m.d.Metrics.GuestPause.WithLabelValues(pauseReason(reason), result).Inc()
	}
}

func (m *Manager) readMemoryCurrent(ctx context.Context, g *state.Guest) (uint64, bool) {
	props, err := m.d.Systemd.Show(ctx, GuestUnit(g.GuestID), "MemoryCurrent")
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(props["MemoryCurrent"], 10, 64)
	if err != nil || n == 0 {
		return 0, false
	}
	return n, true
}

// settleBalloon waits after drop_caches + compact_memory for virtio-balloon
// free-page reporting to punch freed pages out of the host memfd before
// vm.pause stops the guest's vCPUs (DECISIONS I-2353).
func (m *Manager) settleBalloon(ctx context.Context, g *state.Guest, commandID string, before uint64, haveBefore bool) {
	maxWait := BalloonSettleMax
	if maxWait <= 0 {
		return
	}
	t0 := m.d.Now()
	if !haveBefore {
		wait := min(BalloonSettleFallback, maxWait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
		return
	}
	poll := BalloonSettlePoll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	lowest := before
	lastDrop := t0
	deadline := t0.Add(maxWait)
	for {
		now := m.d.Now()
		if !now.Before(deadline) {
			break
		}
		wait := min(poll, deadline.Sub(now))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
		if m.Stopping(ctx) || m.commandInFlight(g.GuestID, commandID) {
			break
		}
		now = m.d.Now()
		if cur, ok := m.readMemoryCurrent(ctx, g); ok {
			if cur+BalloonDropEpsilon < lowest {
				lowest = cur
				lastDrop = now
			}
		}
		if now.Sub(t0) >= BalloonSettleMin && now.Sub(lastDrop) >= BalloonSettleStable {
			break
		}
	}
	var freed uint64
	if before > lowest {
		freed = before - lowest
	}
	m.log(g).Info("guest balloon settled before pause", "event", "guest_resting",
		"before_bytes", before, "after_bytes", lowest, "freed_bytes", freed,
		"settle_ms", m.d.Now().Sub(t0).Milliseconds())
}

// commandInFlight reports whether any command other than exceptID is in
// flight for the guest -- admitted by the api and either running or
// queued on the guest's worker. A machine the api has work for is not a
// machine to pause, and a pause that queued behind that work would pause
// a guest the api expects to be running.
func (m *Manager) commandInFlight(guestID, exceptID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.replaying[guestID] > 0 {
		return true
	}
	for id := range m.inflight {
		if id != exceptID && m.inflightTarget[id] == guestID {
			return true
		}
	}
	return false
}

// nextUserTimer is the soonest wall-clock elapse of a systemd timer in the
// guest, zero when there is none or the guest did not say. Both managers
// are read -- the system one and `dev`'s, which is where a user's own
// timer lives -- with `systemctl show`. Despite the property's name it
// prints a date, not microseconds (systemd 255, both bases), so the script
// asks for it in UTC and in C's words (I-2648).
//
// A timer that came with a package (man-db, fstrim: a unit file under
// packageUnits) is housekeeping and wakes nothing. It runs once the machine is
// awake for another reason. Counting them would wake every resting machine
// twice a day, all at about the same hour.
//
// Only the realtime elapse is read. A monotonic timer (OnBootSec,
// OnUnitActiveSec) counts the guest's own uptime, which stops with its
// vCPUs: it keeps its remaining time across a rest and nothing is missed.
func (m *Manager) nextUserTimer(ctx context.Context, g *state.Guest, sess vsockclient.Session) time.Time {
	const script = `export TZ=UTC LC_ALL=C; systemctl show '*.timer' --property=NextElapseUSecRealtime,FragmentPath 2>/dev/null; ` +
		`echo; systemctl --user -M dev@ show '*.timer' --property=NextElapseUSecRealtime,FragmentPath 2>/dev/null`
	tctx, cancel := context.WithTimeout(ctx, PrepareTimeout)
	defer cancel()
	r, err := sess.Exec(tctx, []string{"/bin/sh", "-c", script}, uint32(PrepareTimeout/time.Second), "")
	if err != nil {
		// Unknown is not "none": a guest that cannot say keeps its
		// pause, since the armed wake is a courtesy and the user's own
		// first keystroke wakes it anyway.
		m.log(g).Warn("next timer elapse not read before the pause", "event", "guest_resting")
		return time.Time{}
	}
	return soonestElapse(r.GetStdout(), m.d.Now())
}

const packageUnits = "/usr/lib/systemd/"

// soonestElapse reads the soonest NextElapseUSecRealtime of a `systemctl
// show` output, one block of properties a unit. The value is a UTC date.
// Anything else, empty and a time that passed included, means that unit has no
// next realtime elapse.
func soonestElapse(out []byte, now time.Time) time.Time {
	var soonest time.Time
	for unit := range strings.SplitSeq(string(out), "\n\n") {
		var at time.Time
		packaged := false
		for line := range strings.Lines(unit) {
			name, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch name {
			case "FragmentPath":
				packaged = strings.HasPrefix(v, packageUnits)
			case "NextElapseUSecRealtime":
				at, _ = time.Parse("Mon 2006-01-02 15:04:05 MST", v)
			}
		}
		if !packaged && at.After(now) && (soonest.IsZero() || at.Before(soonest)) {
			soonest = at
		}
	}
	return soonest
}

// armTimerWake wakes the guest TimerWakeLead before the user timer the
// pause read, so a machine whose cron fires during a rest runs it. The
// api's rule pauses nothing with a timer inside PauseHold, so this only
// ever fires for a timer further out than that.
func (m *Manager) armTimerWake(g *state.Guest) {
	if g.Resting == nil || g.Resting.NextTimer.IsZero() {
		return
	}
	in := g.Resting.NextTimer.Sub(m.d.Now()) - TimerWakeLead
	if in < 0 {
		in = 0
	}
	id := g.GuestID
	m.restMu.Lock()
	if old := m.timerWakes[id]; old != nil {
		old.Stop()
	}
	m.timerWakes[id] = time.AfterFunc(in, func() {
		// On the guest's own worker, taking no op slot: a wake is
		// milliseconds and must not queue behind the host's work.
		m.enqueue(id, job{noSlot: true, internal: func(ctx context.Context) {
			if _, err := m.wakeByID(ctx, id, WakeReasonTimer); err != nil {
				m.d.Log.Warn("timer wake failed", "event", "guest_resting", "guest_id", id, "code", err.Code)
			}
		}})
	})
	m.restMu.Unlock()
	m.log(g).Info("timer wake armed", "event", "guest_resting", "in_s", int64(in.Seconds()))
}

// --- wake -------------------------------------------------------------

// wake answers a WakeGuest. It is idempotent: a guest with no resting
// mark is `ok` with was_resting false, whatever its state, since there is
// nothing to resume.
func (m *Manager) wake(ctx context.Context, c *hostdv1.WakeGuest) (*hostdv1.WakeResult, *Error) {
	reason := c.Reason
	if reason == "" {
		reason = WakeReasonCommand
	}
	return m.wakeByID(ctx, c.GuestId, reason)
}

func (m *Manager) wakeByID(ctx context.Context, id, reason string) (*hostdv1.WakeResult, *Error) {
	if id == "" {
		return nil, errf(CodeInvalidArgument, "guest_id required")
	}
	l := m.wakeLock(id)
	l.Lock()
	defer l.Unlock()
	// Read the record under the lock: a wake that waited behind another
	// one must see what that one left.
	g, gerr := m.getGuest(id)
	if gerr != nil {
		return nil, gerr
	}
	if g.Resting == nil {
		return &hostdv1.WakeResult{WasResting: false}, nil
	}
	if g.State != StateRunning {
		// A guest whose state moved is not resting; the mark is stale.
		if err := m.setResting(g, nil, reason); err != nil {
			m.log(g).Warn("stale resting mark not cleared", "event", "guest_resting", "err", err.Error())
		}
		m.countWakeFailed("state")
		return nil, errf(CodeInvalidArgument, "guest is %s; wake needs running", g.State)
	}
	start := m.d.Now()
	sock := ch.APISocket(m.guestDir(id))
	if st, _ := m.saveState(id); st == restSnapshotting {
		// A freeze hostd was cut off from and could not finish: finished
		// now, since its VM must not run on as it is (I-652).
		rec, _ := m.restRecords().Get(id)
		done := rec != nil && m.resnapshotRest(ctx, g, rec, sock)
		if !done {
			done, _, _ = m.freezeRestWith(ctx, g, sock, true)
		}
		if !done {
			if ctx.Err() != nil || m.Stopping(ctx) {
				return nil, interrupted("wake")
			}
			m.countWakeFailed("unfinished_save")
			m.tellUnwoken(id, "its freeze was cut short and did not finish")
			return nil, errf(CodeGuestUnresponsive, "%v", errSnapshotted)
		}
	} else if st == saveRead || st == saveResumed {
		// A woken save left unsettled by a transient error at Reconcile: if
		// its hypervisor is gone and the save still fits, take it back to
		// complete so the wake below thaws it cleanly. Otherwise keep it
		// awaiting guestd's answer and rebind.
		m.undoWake(ctx, g)
		if !m.restSaved(g) {
			m.awaitAnswer(id)
			m.rebindDue.Store(id, true)
		}
	}
	fromSave := m.restSaved(g)
	if w := m.waitsFor(ctx, g); fromSave && w != "" {
		// A save the locked Mac cannot read (DECISIONS I-1712): the wake
		// is answered at once with what it waits for, not tried and
		// timed out, and it is done at the unlock.
		m.wakeAtUnlock.Store(id, true)
		m.log(g).Info("wake held: the Mac cannot read the rest save now", "event", "guest_resting", "reason", reason, "waits_for", w)
		return &hostdv1.WakeResult{WasResting: true, WaitsFor: w}, nil
	}
	// A rest by save ended the hypervisor, and with it every guestd
	// connection it carried: the session from before the save can only
	// fail, so the wake waits for the one the restored guest dials. Taken
	// before the restore, which is when a new one can appear (ENG-277: a
	// write to the old one broke on "broken pipe" 3 in 1000 runs).
	var stale vsockclient.Session
	if fromSave {
		stale, _ = m.session(id)
	}
	err := m.restResume(ctx, g, sock)
	for try := 1; err != nil && fromSave && m.restSaved(g) && try < thawTries && m.passing(ctx, err) && m.d.Now().Sub(start) < thawTryFor; try++ {
		m.log(g).Warn("thaw failed; trying again", "event", "guest_resting", "err", err.Error())
		select {
		case <-time.After(thawPause):
		case <-ctx.Done():
			return nil, interrupted("wake")
		}
		err = m.restResume(ctx, g, sock)
	}
	if err != nil {
		if ctx.Err() != nil {
			// hostd is being stopped; the api sends WakeGuest to the next one.
			return nil, interrupted("wake")
		}
		if errors.Is(err, ErrRestSaveLost) {
			// The frozen machine's save is gone for good (DECISIONS
			// I-1818): it is stopped, said why, and its next start boots
			// it, rather than left resting on a save no wake can read.
			m.countWakeFailed("save_lost")
			m.loseRest(ctx, g)
			m.Warn("guest_wake_failed", "guest "+id+": its saved memory could not be read back")
			return nil, errf(CodeGuestUnresponsive, "%s", ReasonRestSaveLost)
		}
		if fromSave && m.restSaved(g) {
			// Host RAM full during thaw: save stays intact and the caller
			// gets a retryable insufficient_capacity answer (DECISIONS I-2582).
			if errors.Is(err, ErrThawHostBusy) {
				m.countWakeFailed("no_room")
				m.log(g).Warn("thaw refused: host has no free RAM", "event", "guest_resting", "phase", "thaw", "reason", "host_busy")
				return nil, errf(CodeInsufficientCapacity, "%v", ErrThawHostBusy)
			}
			// The thaw failed and the save is kept for the next wake
			// (restfreeze.go): said as the thaw it was, not a resume.
			m.countWakeFailed("thaw")
			m.log(g).Error("wake failed", "event", "guest_resting", "phase", "thaw", "err", err.Error())
			for _, e := range []error{ErrLockedRestore, ErrNoRoomToRestore} { // it waits for somebody, who reads why
				if errors.Is(err, e) {
					return nil, errf(CodeGuestUnresponsive, "%v", e)
				}
			}
			m.tellUnwoken(id, "the frozen machine did not thaw")
			for _, e := range []error{errNoKey, errNewerSave} {
				if errors.Is(err, e) {
					return nil, errf(CodeGuestUnresponsive, "%v", e)
				}
			}
			return nil, errf(CodeGuestUnresponsive, "%s", MsgSaveNotRead)
		}
		m.countWakeFailed("resume")
		m.Warn("guest_wake_failed", "guest "+id+": the hypervisor did not resume")
		m.log(g).Error("wake failed", "event", "guest_resting", "phase", "resume", "err", err.Error())
		return nil, errf(CodeGuestUnresponsive, "cloud-hypervisor vm.resume: %v", err)
	}
	// The clock step, and the desktop's stamps with it, through the Exec
	// that already exists rather than a new guestd request (S5).
	//
	// The step corrects nothing on this path and is kept as a safety net:
	// measured on host-stg-01 (2026-10-21, CH 53), a plain vm.pause does
	// not stop the clock the guest reads -- it stops the vCPUs, not the
	// TSC -- so across a 120 s and a 2,101 s pause the guest's
	// CLOCK_REALTIME stayed inside a host bracket and its uptime advanced
	// by the full wall time. I-233's 10 s of lag is a snapshot and
	// restore, where the clock comes back with the image; that is the
	// park's path, not this one.
	// From here the vCPUs are running, so the guest is not resting
	// whatever guestd does. The mark goes now rather than at the end:
	// left behind, it makes the sampler repeat the pre-pause signals for
	// a running guest for ever and the api call a working machine frozen.
	// A guestd that does not answer is a failed wake and is reported as
	// one, but it is not a resting guest.
	if err := m.setResting(g, nil, reason); err != nil {
		m.log(g).Warn("resting mark not cleared after the resume", "event", "guest_resting", "err", err.Error())
	}
	// The monitor dials nothing while the mark stands (I-1228); now it may.
	// Ensure one is running in case Reconcile skipped this guest due to a
	// transient IsActive error on an unsettled woken save.
	m.ensureMonitor(g)
	m.pokeMonitor(id)
	sess, serr := m.awaitSession(ctx, id, WakeGuestdWait, stale)
	if serr != nil {
		if ctx.Err() != nil {
			return nil, interrupted("wake")
		}
		m.countWakeFailed("guestd")
		m.Warn("guest_wake_failed", "guest "+id+": no answer from the guest after the resume")
		m.log(g).Error("wake failed", "event", "guest_resting", "phase", "guestd")
		return nil, serr
	}
	perr := m.settleGuestd(ctx, g, sess)
	if connectionGone(sess, perr) {
		// The session ended under the wake: guestd replaced it with a
		// newer connection (one that waited out the rest in the
		// hypervisor's backlog, DECISIONS I-1228) or restarted. guestd is
		// answering; this connection is what is gone. The next session
		// gets one more try before the wake is called failed.
		m.log(g).Info("guestd session ended during the wake; trying the next", "event", "guest_resting")
		if next, nerr := m.awaitSession(ctx, id, WakeGuestdWait, sess); nerr == nil {
			perr = m.settleGuestd(ctx, g, next)
		}
	}
	if perr != nil {
		if ctx.Err() != nil {
			return nil, interrupted("wake")
		}
		m.countWakeFailed("guestd")
		m.Warn("guest_wake_failed", "guest "+id+": no answer from the guest after the resume")
		m.log(g).Error("wake failed", "event", "guest_resting", "phase", "guestd", "err", perr.Error())
		return nil, errf(CodeGuestUnresponsive, "guestd did not answer after the resume: %v", perr)
	}
	if _, due := m.rebindDue.LoadAndDelete(id); fromSave || due {
		if cur, err := m.session(id); err == nil {
			m.nudge(g, cur, nudgeThaw)
		}
		// Restored from a save, here or at a lock (UnsaveRests). Runs
		// asynchronously off the wake critical path (DECISIONS I-2353); on
		// Linux DirectAuthShare is false so no goroutine is spawned.
		if m.d.DirectAuthShare && m.argsHaveAuthShare(id) {
			if cur, err := m.session(id); err == nil {
				gcopy := *g
				m.bgWG.Add(1)
				go func() {
					defer m.bgWG.Done()
					rctx, rcancel := context.WithTimeout(m.ctx, 30*time.Second)
					defer rcancel()
					m.rebindAuthShare(rctx, &gcopy, cur)
				}()
			}
		}
	}
	took := m.d.Now().Sub(start)
	if m.d.Metrics != nil {
		m.d.Metrics.GuestWakeSeconds.Observe(took.Seconds())
	}
	m.log(g).Info("guest woken", "event", "guest_resting", "reason", reason, "wake_ms", took.Milliseconds())
	m.guestAnswered(id)
	m.enqueueWorkspaceReconcile(id)
	return &hostdv1.WakeResult{WasResting: true, WakeMs: uint32(took.Milliseconds())}, nil
}

// A thaw that failed for a passing reason is tried again at once, while
// the one who asked still waits.
const (
	thawTries  = 3
	thawTryFor = 15 * time.Second
	thawPause  = 500 * time.Millisecond
)

// MsgSaveNotRead is a wake whose save was not read. The save is kept.
const MsgSaveNotRead = "repose could not read its saved memory, and keeps it. Each wake tries again, and `repose restart` starts the machine without it"

// passing reports whether a thaw's error may be gone at the next try. One
// that names what it waits for is not.
func (m *Manager) passing(ctx context.Context, err error) bool {
	for _, e := range []error{ErrRestSaveLost, errSaveMismatch, errNoKey, errNewerSave, ErrThawHostBusy, ErrLockedRestore, ErrNoRoomToRestore} {
		if errors.Is(err, e) {
			return false
		}
	}
	return ctx.Err() == nil && !m.Stopping(ctx)
}

// settleGuestd is the wake's guest side on one session: synchronously steps
// the guest's wall clock (and refreshes the desktop's idle stamps) and
// confirms guestd answers. On guestd >= I-2353, PingClock performs both the
// clock step and the liveness check in one in-process vsock round trip with
// zero process spawns; older guestd ignores clock_unix_ns and returns
// ClockSet=false, falling back to Exec date + touch/chown.
func (m *Manager) settleGuestd(ctx context.Context, g *state.Guest, sess vsockclient.Session) error {
	pctx, pcancel := context.WithTimeout(ctx, WakeGuestdWait)
	p, perr := sess.PingClock(pctx, m.d.Now().UnixNano())
	pcancel()
	if perr != nil {
		return perr
	}
	if p != nil {
		if mon := m.monitorOf(g.GuestID); mon != nil {
			mon.setPing(p)
		}
		if p.GetClockSet() {
			return nil
		}
	}
	sec := strconv.FormatFloat(float64(m.d.Now().UnixNano())/1e9, 'f', 6, 64)
	cctx, ccancel := context.WithTimeout(ctx, PrepareTimeout)
	// Fallback for guestd predating Ping.clock_unix_ns (DECISIONS I-822):
	// steps CLOCK_REALTIME and refreshes /run/repose/desktop idle stamps.
	script := "date -u -s @" + sec + "; rc=$?; " +
		`d=/run/repose/desktop; if [ -d "$d" ]; then touch "$d/last-client" "$d/last-cdp" && chown dev:dev "$d/last-client" "$d/last-cdp"; fi; exit $rc`
	r, err := sess.Exec(cctx, []string{"/bin/sh", "-c", script}, 10, "")
	ccancel()
	if connectionGone(sess, err) {
		return err // the session, not the clock: the caller tries the next one
	}
	if err != nil || r.GetExitCode() != 0 {
		m.log(g).Warn("guest clock not set after the wake", "event", "guest_resting")
	}
	return nil
}

// connectionGone says whether a call's error means the session's
// connection is gone: Done is closed, or the error is the client's own
// word for a connection that ended (EOF, a closed socket). Both are read
// because the two are not one event: the client answers a waiting call
// when its read fails and closes Done around the same time, and a check
// on Done alone ran between the two on CI and read a dead session as
// live, so the wake failed where it should have tried the next session
// (DECISIONS I-1264). A timeout or a guestd error on a live connection is
// neither.
func connectionGone(s vsockclient.Session, err error) bool {
	if err == nil {
		return false
	}
	select {
	case <-s.Done():
		return true
	default:
	}
	// A write to a connection whose peer has gone fails with EPIPE or
	// ECONNRESET before the read loop has seen its EOF and closed Done.
	return errors.Is(err, io.EOF) || errors.Is(err, vsockrpc.ErrClosed) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

func (m *Manager) countWakeFailed(reason string) {
	if m.d.Metrics != nil {
		m.d.Metrics.GuestWakeFailed.WithLabelValues(reason).Inc()
	}
}

// resumeVM resumes the hypervisor and confirms it against vm.info, the
// shape resumeAfterFailedSnapshot uses: vm.resume of a VM that already
// runs is refused by Cloud Hypervisor, so what counts is the state, not
// the call's answer.
// It sends vm.resume once and then polls vm.info alone, backing off
// from wakeResumePoll. It used to re-send both every 50 ms, which is up
// to a hundred turns and two hundred API calls against a socket that
// accepts ten connections at once (I-920): the loop meant to recover a
// slow wake was the thing most likely to make the guest unreachable for
// good. Re-sending the resume bought nothing anyway -- as the comment
// above says, what counts is the state, not the call's answer.
func (m *Manager) resumeVM(ctx context.Context, g *state.Guest, sock string) error {
	deadline := m.d.Now().Add(WakeResumeWait)
	rctx, cancel := context.WithTimeout(ctx, WakeResumeWait)
	defer cancel()
	if err := m.lettingGo(g.GuestID); err != nil {
		return err
	}
	last := m.d.CH.Resume(rctx, sock)
	wait := wakeResumePoll
	for {
		info, ierr := m.d.CH.Info(rctx, sock)
		if ierr == nil && ch.VMState(info) == ch.StateRunning {
			return nil
		}
		if ierr != nil {
			last = ierr
			// A full API connection cap is the one answer no amount of
			// asking again can improve, and every ask holds another
			// slot. Stop at once and say so (I-920).
			if isConnCapFull(ierr) {
				return errf(CodeGuestUnresponsive, "the hypervisor's API is out of connections: %v", ierr)
			}
			// If the hypervisor died during resume, return at once rather
			// than polling a dead socket for WakeResumeWait.
			if a, aerr := m.d.Systemd.IsActive(rctx, GuestUnit(g.GuestID)); aerr == nil && !a {
				return errf(CodeGuestUnresponsive, "the hypervisor ended during resume: %v", ierr)
			}
		}
		if !m.d.Now().Before(deadline) {
			if last == nil {
				last = errf(CodeGuestUnresponsive, "the hypervisor did not report Running")
			}
			return last
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if wait < maxWakeResumePoll {
			wait *= 2
		}
	}
}

// isConnCapFull is Cloud Hypervisor answering that its API has all the
// connections it accepts. The body is the only place it is said, which
// is why I-912 had to put it into the error in the first place.
func isConnCapFull(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Too many open connections")
}

// wakeIfResting brings a resting guest back before hostd uses it. Every
// caller that needs guestd goes through it: a paused guest keeps its vsock
// session open, so the call would not fail, it would wait out its own
// timeout (30 s, and ten minutes for a Switch).
//
// The caller's own record is cleared too: the wake wrote bbolt from its
// own copy, and a caller that writes its stale one afterwards would put
// the mark back on a guest that runs.
func (m *Manager) wakeIfResting(ctx context.Context, g *state.Guest, reason string) *Error {
	if g.Resting == nil && m.restingMark(g.GuestID) == nil {
		return nil
	}
	if _, err := m.wakeByID(ctx, g.GuestID, reason); err != nil {
		return err
	}
	g.Resting = nil
	return nil
}

// sessionAwake is session() for a caller that needs the guest to answer:
// a resting guest is woken first. The sampler is the one caller that must
// not wake a guest and keeps session().
func (m *Manager) sessionAwake(ctx context.Context, g *state.Guest) (vsockclient.Session, *Error) {
	if err := m.wakeIfResting(ctx, g, WakeReasonCommand); err != nil {
		return nil, err
	}
	return m.session(g.GuestID)
}

// --- operator -------------------------------------------------------

// PauseGuest and WakeGuest are the control socket's `hostd pause|wake`.
// Both run on the guest's own worker, so they serialise with the api's
// commands for that guest exactly as the commands do, and the wake takes
// no op slot.
func (m *Manager) PauseGuest(ctx context.Context, id, reason string) (*hostdv1.PauseResult, error) {
	type out struct {
		res *hostdv1.PauseResult
		err *Error
	}
	done := make(chan out, 1)
	m.enqueue(id, job{internal: func(jctx context.Context) {
		res, err := m.pause(jctx, "", &hostdv1.PauseGuest{GuestId: id, Reason: reason})
		done <- out{res, err}
	}})
	select {
	case o := <-done:
		if o.err != nil {
			return nil, o.err
		}
		return o.res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) WakeGuest(ctx context.Context, id, reason string) (*hostdv1.WakeResult, error) {
	type out struct {
		res *hostdv1.WakeResult
		err *Error
	}
	done := make(chan out, 1)
	m.enqueue(id, job{noSlot: true, internal: func(jctx context.Context) {
		res, err := m.wakeByID(jctx, id, reason)
		done <- out{res, err}
	}})
	select {
	case o := <-done:
		if o.err != nil {
			return nil, o.err
		}
		return o.res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
