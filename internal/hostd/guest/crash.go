package guest

import (
	"context"
	"io"
	"os"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/virtiofs"
)

// A running machine whose hypervisor ends by itself is booted again
// (DECISIONS I-1664 on a Mac, I-2683 everywhere): at once, up to
// restartBudget times in restartWindow, and from then on once every
// crashRetry, for as long as it takes. What was in its memory is gone, and
// its state says so. The owner hears of it once, when the quick tries are
// used up.
//
// A crashed machine holds its own worker and nothing else: its boots take
// no op slot, so commands for other machines never wait on one that
// cannot boot, and at most MaxOps such boots run at a time.
const (
	restartBudget = 3
	restartWindow = 10 * time.Minute
	// crashesADay is the same for one that dies more slowly: a machine that
	// ended every four minutes for a week was booted 2,520 times and its
	// owner heard nothing (review of PR 211).
	crashesADay = 10
	// rebootBudget is how often a user may reboot a machine from inside in
	// restartWindow before hostd takes it for one that cannot stay up.
	rebootBudget = 10
	crashRetry   = 10 * time.Minute
	// crashForget is how long a machine a later try brought back must run
	// before its next crash counts as a new one.
	crashForget = time.Hour
)

// The reasons of these states. crash_loop and crash_gave_up are words the
// api turns into sentences for the owner (grpc-hostd.md).
const (
	// ReasonRestartedAfterExit: the machine is booting again.
	ReasonRestartedAfterExit = "its process ended unexpectedly; it is starting again, and what was in its memory is lost"
	// ReasonRebootedInside: its user rebooted it from inside, which ends the
	// hypervisor as a crash does.
	ReasonRebootedInside = "restarted from inside"
	// ReasonCrashLoop: the quick tries are used up. Sent once.
	ReasonCrashLoop = "crash_loop"
	// ReasonCrashedAgain: a later try did not last.
	ReasonCrashedAgain = "crashed_again"
	// ReasonCrashGaveUp: hostd restarted since and holds no ssh identity
	// for the machine, so only a start of the user's, which carries one,
	// can bring it back.
	ReasonCrashGaveUp = "crash_gave_up"
)

func (m *Manager) unexpectedExit(ctx context.Context, id, reason string) {
	g, err := m.d.State.GetGuest(id)
	if err != nil || g.State != StateRunning {
		return
	}
	if m.Stopping(ctx) {
		// The host is shutting down and stopped the guest's units; the
		// guest was running and stays recorded so, closure and all, for
		// the next boot to find (DECISIONS I-650, I-645).
		m.log(g).Warn("guest stopped by the host shutdown", "event", "guest_interrupted")
		return
	}
	unit := GuestUnit(id)
	if reason == ReasonVirtiofsdExited {
		unit = virtiofs.Unit(id)
	}
	if m.staleOrUndoneExit(ctx, g, unit, reason != ReasonVirtiofsdExited) {
		return
	}
	m.log(g).Error("guest died", "event", "guest_state", "reason", reason)
	again, rebooted := m.bootsAgain(ctx, g)
	m.teardown(ctx, g)
	switch {
	case !again:
		_ = m.setState(g, StateError, reason) // the failure is already logged above; the state write is best effort here
	case !m.cachedHostKey(id):
		// Booted now it would trust nobody's ssh.
		g.Crashed = nil
		_ = m.setState(g, StateError, ReasonCrashGaveUp) // as above
	case g.Crashed != nil || !m.mayRestart(id, rebooted):
		m.crashLater(g)
	default:
		why := ReasonRestartedAfterExit
		if rebooted {
			why = ReasonRebootedInside
		}
		if err := m.bootCrashed(ctx, g, why, reason); err != nil && !err.interrupted {
			m.crashLater(g)
		}
	}
}

// staleOrUndoneExit settles a queued unit-exit notice under the guest's
// wake lock: it returns true when the guest is no longer running, when it
// already rests on a whole save (frozen), when the unit that supposedly
// exited is active again (a wake retry or boot superseded the notice), or
// when undoWake took the save back (I-2733). Whenever the guest stays
// running, its monitor is ensured alive.
func (m *Manager) staleOrUndoneExit(ctx context.Context, g *state.Guest, unit string, mayUndo bool) bool {
	l := m.wakeLock(g.GuestID)
	l.Lock()
	defer l.Unlock()
	cur, err := m.d.State.GetGuest(g.GuestID)
	if err != nil || cur.State != StateRunning {
		return true
	}
	*g = *cur
	if m.restSaved(g) {
		m.ensureMonitor(g)
		return true
	}
	if unit != "" {
		if a, aerr := m.d.Systemd.IsActive(ctx, unit); aerr == nil && a {
			m.ensureMonitor(g)
			return true
		}
	}
	if mayUndo && m.undoWake(ctx, g) {
		m.ensureMonitor(g)
		return true
	}
	return false
}

// ensureMonitor starts a guest's monitor when missing or already cancelled.
func (m *Manager) ensureMonitor(g *state.Guest) {
	if mon := m.monitorOf(g.GuestID); mon == nil || mon.ctx.Err() != nil {
		if mon != nil {
			m.removeMonitor(g.GuestID)
			mon.stop()
		}
		m.startMonitor(g)
	}
}

// bootsAgain reports whether a machine that ended by itself is booted
// again: not one the OOM killer took, whose boot would take the memory
// again, and not, on Linux, one that was shut down from inside. The
// console says which: the unit's own exit status cannot, since systemd has
// dropped the unit by the time hostd asks and answers 0 for it, a
// hypervisor that was killed included (lab, 2026-12-24). rebooted is one
// its user restarted from inside.
func (m *Manager) bootsAgain(ctx context.Context, g *state.Guest) (again, rebooted bool) {
	if !m.d.RestartOnExit {
		return false, false
	}
	if m.d.FileVolumes { // a Mac boots either again, as it has since I-1664
		return true, false
	}
	if m.oomExit(ctx, g) {
		return false, false
	}
	switch m.lastWords(ctx, g.GuestID) {
	case consolePowerDown, consoleReleased:
		return false, false
	case consoleRestart:
		return true, true
	}
	return true, false
}

const (
	// consolePowerDown is what a Linux guest's kernel prints when it powers
	// off, whichever way, and consoleBoot the first words of its next boot.
	// After a `poweroff -f` some twenty lines of failed disk writes follow
	// the former: the disk goes before the kernel does.
	consolePowerDown = "] reboot: Power down"
	consoleRestart   = "] reboot: Restarting system"
	consoleBoot      = "] Linux version "
	// consoleReleased is the last line hostd writes for a guest whose
	// console it had to let go of (PR 231). Its end cannot be told, and one
	// its user shut down must stay down.
	consoleReleased = "[repose: no console from here to the next start]"
	// lastWordsWait is how long the last words may take from the
	// hypervisor's end to the log: guestd's connection ends first and has
	// hostd look at once. A machine that crashed waits this long for its
	// boot.
	lastWordsWait = 2 * time.Second
	// lastWordsBytes is how much of the log's end is looked at.
	lastWordsBytes = 64 << 10
)

// lastWords is how a guest's console says its last boot ended:
// consolePowerDown, consoleRestart, consoleReleased when it cannot say, or
// "" for a guest that said nothing.
func (m *Manager) lastWords(ctx context.Context, id string) string {
	until := time.Now().Add(lastWordsWait)
	for {
		end := m.consoleEnd(id)
		if strings.HasSuffix(strings.TrimSpace(end), consoleReleased) {
			return consoleReleased
		}
		if i := strings.LastIndex(end, consoleBoot); i >= 0 {
			end = end[i:]
		}
		for _, w := range []string{consolePowerDown, consoleRestart} {
			if strings.Contains(end, w) {
				return w
			}
		}
		if ctx.Err() != nil || time.Now().After(until) {
			return ""
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// consoleEnd is the last lastWordsBytes of a guest's console log.
func (m *Manager) consoleEnd(id string) string {
	f, err := os.Open(m.consoleLog(id))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }() // read-only
	if fi, err := f.Stat(); err == nil && fi.Size() > lastWordsBytes {
		_, _ = f.Seek(-lastWordsBytes, io.SeekEnd) // the whole log says it too
	}
	b, _ := io.ReadAll(io.LimitReader(f, 2*lastWordsBytes)) // what was read is what there is
	return string(b)
}

// bootCrashed boots a crashed machine, holding one of the places crashed
// machines share. why is what its state says, reason how it ended.
func (m *Manager) bootCrashed(ctx context.Context, g *state.Guest, why, reason string) *Error {
	select {
	case m.crashBoots <- struct{}{}:
	case <-ctx.Done():
		return errf(CodeInternal, "%v", ctx.Err())
	}
	defer func() { <-m.crashBoots }()
	_ = m.setState(g, StateStarting, why) // boot writes the state from here
	if err := m.boot(ctx, g, stepRunner, opCrashBoot, bootOpts{}); err != nil {
		return err // boot set the error state and logged why
	}
	m.log(g).Warn("guest booted again after its hypervisor exited; its memory was lost", "event", "guest_start", "reason", reason)
	return nil
}

// opCrashBoot is boot's op for a crashed machine.
const opCrashBoot = "restart"

// crashBootCut ends a crashed machine's boot that hostd's own stop cut
// short. Nobody sends this boot again, as the api does a start's, and the
// stop is not the machine's failure. A machine that has its ssh identity
// is left running, for the next hostd to adopt (reconcileGuest) and to
// read its secrets back from. One that has none could be reached by
// nobody, and the next hostd has none to give it: it goes down, and its
// owner hears that it needs a start.
func (m *Manager) crashBootCut(g *state.Guest, identity bool) *Error {
	if identity || m.HostStopping(context.Background()) {
		m.log(g).Warn("boot of a crashed guest cut by hostd's stop; left to the next hostd", "event", "guest_interrupted")
		return interrupted("restart")
	}
	m.teardown(context.Background(), g)
	g.Crashed = nil
	_ = m.setState(g, StateError, ReasonCrashGaveUp) // logged inside
	return interrupted("restart")
}

// crashLater leaves a crashed machine in error until its next try.
func (m *Manager) crashLater(g *state.Guest) {
	if m.HostStopping(context.Background()) {
		return // boot left the record for the next hostd (I-650)
	}
	now := m.d.Now().UTC()
	reason := ReasonCrashedAgain
	if g.Crashed == nil {
		g.Crashed, reason = &state.Crashed{Since: now}, ReasonCrashLoop
	}
	g.Crashed.Next = now.Add(crashRetry)
	_ = m.setState(g, StateError, reason) // logged inside; the next sample tries whatever became of it
}

// retryCrashed runs with each round of samples: a crashed machine whose
// time has come is booted once more, on its own worker.
func (m *Manager) retryCrashed(gs []*state.Guest) {
	now := m.d.Now()
	for _, g := range gs {
		if g.Crashed == nil {
			continue
		}
		due := g.State == StateError && !now.Before(g.Crashed.Next)
		over := g.State == StateRunning && now.Sub(g.UpdatedAt) > crashForget
		if !due && !over {
			continue
		}
		id := g.GuestID
		if _, busy := m.crashQueued.LoadOrStore(id, true); busy {
			continue
		}
		m.enqueue(id, job{noSlot: true, internal: func(ctx context.Context) {
			defer m.crashQueued.Delete(id)
			m.retryCrash(ctx, id)
		}})
	}
}

func (m *Manager) retryCrash(ctx context.Context, id string) {
	g, err := m.d.State.GetGuest(id)
	if err != nil || g.Crashed == nil {
		return // started, stopped or destroyed by its owner meanwhile
	}
	switch {
	case g.State == StateRunning:
		g.Crashed = nil
		if err := m.d.State.PutGuest(g); err != nil {
			m.log(g).Warn("crash record not cleared", "event", "guest_state", "err", err.Error())
		}
		return
	case g.State != StateError || m.Stopping(ctx):
		return
	case !m.cachedHostKey(id):
		g.Crashed = nil
		_ = m.setState(g, StateError, ReasonCrashGaveUp) // logged inside
		return
	}
	// The room it had may be another machine's by now. Then it waits for
	// the next try, and says nothing new.
	if ok, _ := m.poolAvailable(ctx); !ok || m.memRoom(g.Class) != nil || !m.commitFits(g) {
		m.log(g).Info("crashed guest not booted: no room on the host now", "event", "guest_state")
		g.Crashed.Next = m.d.Now().UTC().Add(crashRetry)
		if err := m.d.State.PutGuest(g); err != nil {
			m.log(g).Warn("next try not recorded", "event", "guest_state", "err", err.Error())
		}
		return
	}
	if err := m.bootCrashed(ctx, g, ReasonRestartedAfterExit, "a later try"); err != nil && !err.interrupted {
		m.crashLater(g)
	}
}

// commitFits is commitRoom without its way to make room: a machine that
// keeps crashing does not get another one saved to disk.
func (m *Manager) commitFits(g *state.Guest) bool {
	if m.cfg.CommitMemMiB == 0 {
		return true
	}
	_, err := m.commitSize(g)
	return err == nil
}

// forgetCrashes is a start of the user's: the machine's crashes before it
// count no more.
func (m *Manager) forgetCrashes(g *state.Guest) {
	g.Crashed = nil
	m.mu.Lock()
	delete(m.restarts, g.GuestID)
	delete(m.restarts, g.GuestID+" reboot")
	m.mu.Unlock()
}

// mayRestart counts an end of id against its budgets. Reboots count apart.
func (m *Manager) mayRestart(id string, rebooted bool) bool {
	key, budget := id, restartBudget
	if rebooted {
		key, budget = id+" reboot", rebootBudget
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.restarts == nil {
		m.restarts = map[string][]time.Time{}
	}
	now, recent := m.d.Now(), 0
	kept := m.restarts[key][:0]
	for _, t := range m.restarts[key] {
		if now.Sub(t) < 24*time.Hour {
			kept = append(kept, t)
		}
		if now.Sub(t) < restartWindow {
			recent++
		}
	}
	if recent >= budget || (!rebooted && len(kept) >= crashesADay) {
		// The owner is told now; the next ones count anew.
		delete(m.restarts, key)
		return false
	}
	m.restarts[key] = append(kept, now)
	return true
}
