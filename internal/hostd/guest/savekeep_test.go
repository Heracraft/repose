package guest

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/lvm"
	hnet "github.com/heracraft/repose/internal/hostd/net"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/systemd"
)

// unwokenTold is how often the owner of id was told that it did not wake.
func (h *harness) unwokenTold(id string) (n int) {
	h.rec.mu.Lock()
	defer h.rec.mu.Unlock()
	for _, e := range h.rec.events {
		if w := e.GetHostWarning(); w.GetKind() == "guest_wake_failed" && w.GetGuestId() == id {
			n++
		}
	}
	return n
}

// trouble is what a host's commands run into, turned on by a test while
// the machine sleeps.
type trouble struct {
	// killed: commands end as hostd's own children do when it is stopped.
	stop func()
	at   atomic.Pointer[string] // the step that calls stop: "volume" or "read"
	// failLookups is how many lookups of the guest's volume fail.
	failLookups atomic.Int32
}

func (tr *trouble) is(step string) bool { s := tr.at.Load(); return s != nil && *s == step }

type troubleCH struct {
	ch.Client
	ch.Parker
	tr *trouble
}

// A hypervisor that reads a save answers nothing.
func (c troubleCH) Info(ctx context.Context, sock string) (json.RawMessage, error) {
	if c.tr.is("read") {
		time.AfterFunc(100*time.Millisecond, c.tr.stop)
		return nil, errors.New("not yet")
	}
	return c.Client.Info(ctx, sock)
}

type troubleSD struct{ systemd.Systemd }

func (s troubleSD) IsActive(ctx context.Context, u string) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return s.Systemd.IsActive(ctx, u)
}

type troubleLVM struct {
	lvm.LVM
	tr *trouble
}

func (l troubleLVM) VolumeExists(ctx context.Context, n string) (bool, error) {
	if l.tr.is("volume") {
		l.tr.stop()
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if n == VolumeName(gid1) && l.tr.failLookups.Add(-1) >= 0 {
		return false, errors.New("lvs: exit 5")
	}
	return l.LVM.VolumeExists(ctx, n)
}

func newFrozen(t *testing.T) (*parkHarness, *trouble) {
	t.Helper()
	fh, tr := newFreezeHarness(t), &trouble{}
	tr.set(fh)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatal("not frozen")
	}
	return fh, tr
}

func (tr *trouble) set(fh *parkHarness) {
	d := &fh.m.d
	d.CH, d.Systemd, d.LVM = troubleCH{d.CH, d.CH.(ch.Parker), tr}, troubleSD{d.Systemd}, troubleLVM{d.LVM, tr}
}

// restarted is hostd's next start on the same host boot.
func (fh *parkHarness) restarted() {
	fh.t.Helper()
	fh.nextStart("boot-a")
	if err := fh.m.Reconcile(context.Background()); err != nil {
		fh.t.Fatal(err)
	}
}

func (fh *parkHarness) isFrozen(when string) {
	fh.t.Helper()
	g := fh.guest(gid1)
	if g.State != StateRunning || !fh.m.restSaved(g) || !fh.img.has(restImageName(gid1)) || fh.unitActive(gid1) {
		fh.t.Fatalf("%s: %s %q, saved %v, hypervisor up %v", when, g.State, g.Reason, fh.m.restSaved(g), fh.unitActive(gid1))
	}
}

func (fh *parkHarness) wakesWhole(when string) {
	fh.t.Helper()
	fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	if g := fh.guest(gid1); g.Resting != nil || !fh.unitActive(gid1) {
		fh.t.Fatalf("%s: %s, resting %v", when, g.State, g.Resting)
	}
	waitFor(fh.t, func() bool { return !fh.img.has(restImageName(gid1)) && fh.restRecord(gid1) == nil })
}

// hostd is told to stop while a machine thaws, as each update does: the
// save stays, nobody is told, and the next hostd wakes the machine.
func TestHostdsStopInAThawKeepsTheSave(t *testing.T) {
	for _, at := range []string{"volume", "read"} {
		fh, tr := newFrozen(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		tr.stop = cancel
		tr.at.Store(&at)
		if _, err := fh.m.wakeByID(ctx, gid1, "connect"); err == nil || !err.interrupted {
			t.Fatalf("%s: %v", at, err)
		}
		tr.at.Store(nil)
		if n := fh.unwokenTold(gid1); n != 0 {
			t.Fatalf("%s: the owner was told of hostd's own stop", at)
		}
		fh.restarted()
		fh.isFrozen(at)
		fh.wakesWhole(at)
	}
}

// A command that fails once costs the one who waits half a second.
func TestAThawIsTriedAgainAtOnce(t *testing.T) {
	fh, tr := newFrozen(t)
	tr.failLookups.Store(1)
	fh.wakesWhole("after one failed lvs")
	if fh.unwokenTold(gid1) != 0 {
		t.Fatal("the owner was told")
	}
}

// The hypervisor ends after it read the save and before the machine
// answered. With nothing written to its disk the machine is frozen again;
// with something written its old memory would break the disk, and it is a
// crashed machine. Both also when hostd was away meanwhile.
func TestAHypervisorThatEndsBeforeTheAnswer(t *testing.T) {
	for _, c := range []struct {
		name          string
		resumed       bool
		wrote, hostds bool
		frozen        bool
	}{
		{"read", false, false, false, true},
		{"read, hostd away", false, false, true, true},
		{"running, nothing written", true, false, false, true},
		{"running, nothing written, hostd away", true, false, true, true},
		{"running, disk written", true, true, false, false},
		{"running, disk written, hostd away", true, true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fh, _ := newFrozen(t)
			var mark atomic.Value
			mark.Store("boot 7 1 8 0 0")
			dm := func(string) (string, error) { return mark.Load().(string), nil }
			fh.m.d.Park.DiskMark = dm
			ctx, g := context.Background(), fh.guest(gid1)
			if _, err := fh.m.restoreRest(ctx, g, ch.APISocket(fh.m.guestDir(gid1))); err != nil {
				t.Fatal(err)
			}
			if c.resumed {
				if err := fh.m.restResume(ctx, g, ch.APISocket(fh.m.guestDir(gid1))); err != nil {
					t.Fatal(err)
				}
				if err := fh.m.setResting(g, nil, "connect"); err != nil {
					t.Fatal(err)
				}
			}
			if fh.m.restSaved(fh.guest(gid1)) || !fh.img.has(restImageName(gid1)) {
				t.Fatal("the save is gone, or still counts as a frozen machine's, before the answer")
			}
			if c.wrote {
				mark.Store("boot 7 2 16 0 0")
			}
			fh.sd.Exit(GuestUnit(gid1), 0)
			if c.hostds {
				fh.nextStart("boot-a")
				fh.m.d.Park.DiskMark = dm
				if err := fh.m.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if c.frozen {
				waitFor(t, func() bool { return fh.m.restSaved(fh.guest(gid1)) })
				fh.isFrozen("after the hypervisor's end")
				fh.wakesWhole("then")
				return
			}
			waitFor(t, func() bool { return fh.restRecord(gid1) == nil && !fh.img.has(restImageName(gid1)) })
			if g := fh.guest(gid1); g.Resting != nil {
				t.Fatalf("a machine whose disk went on rests on its old memory: %s", g.State)
			}
		})
	}
}

// hostd ends between the resume and the answer. The next one keeps the
// save until the guest answers it, and a host restart's park does not take
// the guest for one that is being frozen.
func TestTheNextHostdWaitsForTheAnswer(t *testing.T) {
	fh, _ := newFrozen(t)
	ctx, g := context.Background(), fh.guest(gid1)
	if err := fh.m.restResume(ctx, g, ch.APISocket(fh.m.guestDir(gid1))); err != nil {
		t.Fatal(err)
	}
	fh.restarted()
	if r := fh.restRecord(gid1); r == nil || r.State != saveResumed || !fh.img.has(restImageName(gid1)) {
		t.Fatalf("the save went before an answer: %+v", r)
	}
	if fh.m.restSaveUnderway(gid1) {
		t.Fatal("a woken guest counts as one being frozen")
	}
	if g := fh.guest(gid1); g.Resting != nil || g.State != StateRunning {
		t.Fatalf("%s, resting %v", g.State, g.Resting)
	}
	waitFor(t, func() bool {
		fh.m.CollectSamples(ctx)
		return fh.restRecord(gid1) == nil && !fh.img.has(restImageName(gid1))
	})
}

// A Mac keeps the directory the machine was read from until it answers.
func TestVZSaveWaitsForTheAnswer(t *testing.T) {
	vh := newVZHarness(t)
	vh.m.d.RestBySave = func(context.Context, string) bool { return true }
	vh.create(gid1)
	vh.pauseOK(gid1)
	sock := vh.sock(gid1)
	if _, err := vh.m.restoreRest(context.Background(), vh.guest(gid1), sock); err != nil {
		t.Fatal(err)
	}
	if st, _ := vh.m.saveState(gid1); st != saveRead {
		t.Fatalf("the save is %q after the read", st)
	}
	// Its launcher ends, the vCPUs never ran, and hostd starts anew.
	vh.vz.Kill(sock)
	waitFor(t, func() bool { return !vh.unitActive(gid1) })
	vh.nextStart("boot-a")
	if err := vh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !vh.m.restSaved(vh.guest(gid1)) {
		t.Fatal("the save of a machine that never ran is lost")
	}
	vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
	if st, _ := vh.m.saveState(gid1); st != "" {
		t.Fatalf("the save is %q after the answer", st)
	}
}

// macOS refuses a save once, as it does when the screen locks in that
// moment: the next wake reads it.
func TestVZARefusedSaveIsReadLater(t *testing.T) {
	vh := newVZHarness(t)
	vh.m.d.RestBySave = func(context.Context, string) bool { return true }
	vh.m.d.Park.CanRestore = func(context.Context) bool { return true }
	vh.create(gid1)
	vh.pauseOK(gid1)
	run := vh.sd.OnRun
	vh.sd.OnRun = func(unit string, _ []string) error {
		time.AfterFunc(20*time.Millisecond, func() { vh.sd.Exit(unit, 3) })
		return nil
	}
	if r := vh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"})); r.Ok {
		t.Fatal("woken from a save macOS refused")
	}
	if g := vh.guest(gid1); !vh.m.restSaved(g) || g.State != StateRunning || vh.unwokenTold(gid1) != 1 {
		t.Fatalf("%s, saved %v, told %d times", g.State, vh.m.restSaved(g), vh.unwokenTold(gid1))
	}
	vh.sd.OnRun = run
	vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
}

// A launcher that ends after the machine ran and before it answered: the
// save is older than the disk and is not read again.
func TestVZARunMachineIsNotTakenBack(t *testing.T) {
	vh := newVZHarness(t)
	vh.m.d.RestBySave = func(context.Context, string) bool { return true }
	vh.create(gid1)
	vh.pauseOK(gid1)
	sock := vh.sock(gid1)
	if err := vh.m.restResume(context.Background(), vh.guest(gid1), sock); err != nil {
		t.Fatal(err)
	}
	vh.vz.Kill(sock)
	waitFor(t, func() bool { return !vh.unitActive(gid1) })
	vh.nextStart("boot-a")
	if err := vh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := vh.m.saveState(gid1); st != "" || vh.m.restSaved(vh.guest(gid1)) {
		t.Fatalf("a save older than its disk is kept to be read: %q", st)
	}
}

type wakeResumeHook struct {
	ch.Client
	ch.Parker
	sd       *systemd.Fake
	unit     string
	onResume func(ctx context.Context, sock string) error
	onInfo   func(ctx context.Context, sock string) (json.RawMessage, error)
}

func (r wakeResumeHook) Resume(ctx context.Context, sock string) error {
	if r.onResume != nil {
		return r.onResume(ctx, sock)
	}
	return r.Client.Resume(ctx, sock)
}

func (r wakeResumeHook) Info(ctx context.Context, sock string) (json.RawMessage, error) {
	if r.onInfo != nil {
		return r.onInfo(ctx, sock)
	}
	if r.sd != nil {
		if a, _ := r.sd.IsActive(ctx, r.unit); !a {
			return nil, errors.New("connect: connection refused")
		}
	}
	return r.Client.Info(ctx, sock)
}

type failOnceIsActive struct {
	systemd.Systemd
	failOnce atomic.Bool
}

func (s *failOnceIsActive) IsActive(ctx context.Context, unit string) (bool, error) {
	if s.failOnce.CompareAndSwap(true, false) {
		return false, errors.New("systemctl is-active: transient error")
	}
	return s.Systemd.IsActive(ctx, unit)
}

type detachTrackNet struct {
	hnet.Net
	mu    sync.Mutex
	ready map[string]bool
}

func newDetachTrackNet(base hnet.Net) *detachTrackNet {
	return &detachTrackNet{Net: base, ready: map[string]bool{}}
}

func (n *detachTrackNet) markReady(tap string) {
	n.mu.Lock()
	n.ready[tap] = true
	n.mu.Unlock()
}

func (n *detachTrackNet) isReady(tap string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ready[tap]
}

func (n *detachTrackNet) Detach(tap string) {
	n.mu.Lock()
	n.ready[tap] = false
	n.mu.Unlock()
}

type openHookImage struct {
	ParkImage
	onOpen func()
}

func (i openHookImage) Open(ctx context.Context, id string, key []byte, mountDir, fs string) error {
	if err := i.ParkImage.Open(ctx, id, key, mountDir, fs); err != nil {
		return err
	}
	if i.onOpen != nil {
		i.onOpen()
	}
	return nil
}

func waitCommandResult(t *testing.T, fh *parkHarness, cmdID string, timeout time.Duration) *hostdv1.Result {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		fh.rec.mu.Lock()
		for _, r := range fh.rec.results {
			if r.CommandId == cmdID {
				fh.rec.mu.Unlock()
				return r
			}
		}
		fh.rec.mu.Unlock()
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("command %s did not finish in %v", cmdID, timeout)
	return nil
}

// Monitor checkUnits must not race wakeByID during transient hypervisor exits
// in resumeVM, and a stale queued unexpectedExit must neither tear down a
// newly thawed VM nor cold-boot/error a frozen machine.
func TestMonitorDoesNotRaceWakeRetries(t *testing.T) {
	t.Run("transient_exit_recovers_on_retry", func(t *testing.T) {
		var exitOnce atomic.Bool
		exitOnce.Store(true)
		fh := newFreezeHarness(t)
		fh.m.d.RestartOnExit = true
		fh.m.d.Park.DiskMark = func(string) (string, error) { return "boot 7 1 8 0 0", nil }
		baseCH := fh.m.d.CH
		fh.m.d.CH = wakeResumeHook{
			Client: baseCH,
			Parker: baseCH.(ch.Parker),
			sd:     fh.sd,
			unit:   GuestUnit(gid1),
			onResume: func(ctx context.Context, sock string) error {
				if exitOnce.CompareAndSwap(true, false) {
					fh.sd.Exit(GuestUnit(gid1), 137)
					time.Sleep(120 * time.Millisecond)
					return errors.New("broken pipe")
				}
				return baseCH.Resume(ctx, sock)
			},
		}
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		if n := fh.m.SaveRests(context.Background()); n != 1 {
			t.Fatal("not frozen")
		}

		c := cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"})
		fh.m.Dispatch(c)
		res := waitCommandResult(t, fh, c.CommandId, 15*time.Second)

		// Also verify a stale queued unexpectedExit against the now-active VM is a no-op.
		fh.m.unexpectedExit(context.Background(), gid1, "hypervisor exited 137")

		g := fh.guest(gid1)
		if !res.Ok || g.State != StateRunning || g.Resting != nil || !fh.unitActive(gid1) || g.Reason == ReasonRestartedAfterExit || fh.m.monitorOf(gid1) == nil {
			t.Fatalf("wake broken by monitor race: ok=%v err=%q state=%s reason=%q resting=%v active=%v mon=%v",
				res.Ok, res.GetError().GetMessage(), g.State, g.Reason, g.Resting, fh.unitActive(gid1), fh.m.monitorOf(gid1) != nil)
		}
	})

	for _, restartOnExit := range []bool{false, true} {
		name := "all_retries_fail_restart_off"
		if restartOnExit {
			name = "all_retries_fail_restart_on"
		}
		t.Run(name, func(t *testing.T) {
			fh := newFreezeHarness(t)
			fh.m.d.RestartOnExit = restartOnExit
			fh.m.d.Park.DiskMark = func(string) (string, error) { return "boot 7 1 8 0 0", nil }
			baseCH := fh.m.d.CH
			fh.m.d.CH = wakeResumeHook{
				Client: baseCH,
				Parker: baseCH.(ch.Parker),
				sd:     fh.sd,
				unit:   GuestUnit(gid1),
				onResume: func(ctx context.Context, sock string) error {
					fh.sd.Exit(GuestUnit(gid1), 137)
					time.Sleep(100 * time.Millisecond)
					return errors.New("hypervisor died")
				},
			}
			fh.create(gid1)
			fh.pauseOK(gid1)
			fh.pastFreezeLine(gid1)
			if n := fh.m.SaveRests(context.Background()); n != 1 {
				t.Fatal("not frozen")
			}

			c := cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"})
			fh.m.Dispatch(c)
			res := waitCommandResult(t, fh, c.CommandId, 15*time.Second)
			if res.Ok {
				t.Fatal("expected WakeGuest to fail")
			}

			// A stale queued unexpectedExit / oomStopped must leave the frozen guest intact.
			fh.m.unexpectedExit(context.Background(), gid1, "hypervisor exited 137")
			fh.m.oomStopped(context.Background(), gid1)

			g := fh.guest(gid1)
			if g.State != StateRunning || !fh.m.restSaved(g) || fh.unitActive(gid1) || !fh.img.has(restImageName(gid1)) {
				t.Fatalf("frozen guest corrupted: state=%s reason=%q saved=%v active=%v img=%v",
					g.State, g.Reason, fh.m.restSaved(g), fh.unitActive(gid1), fh.img.has(restImageName(gid1)))
			}
		})
	}
}

// On a Mac, a launcher left active beside a complete rest/ save (hostd killed
// mid-restore or mid-freeze, or a timed-out restore) must be ended cleanly so
// launchd.Run starts a fresh restore rather than leaving the old process running
// with ch.sock unlinked.
func TestVZActiveHypervisorBesideCompleteSaveWakes(t *testing.T) {
	t.Run("after_reconcile", func(t *testing.T) {
		vh := newVZHarness(t)
		vh.m.cfg.Park.RestoreTimeout = 400 * time.Millisecond
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		baseCH := vh.m.d.CH
		vh.m.d.CH = wakeResumeHook{
			Client: baseCH,
			Parker: baseCH.(ch.Parker),
			onInfo: func(context.Context, string) (json.RawMessage, error) {
				cancel()
				return nil, errors.New("still restoring")
			},
		}
		if _, err := vh.m.restoreRest(ctx, vh.guest(gid1), vh.sock(gid1)); err == nil {
			t.Fatal("expected interrupted restoreRest to fail")
		}
		vh.m.d.CH = baseCH
		if !vh.unitActive(gid1) {
			t.Fatal("precondition: unit should stay active after hostd kill mid-restore")
		}
		if st, _ := vh.m.saveState(gid1); st != park.StateComplete {
			t.Fatalf("precondition: saveState=%q", st)
		}

		vh.nextStart("boot-a")
		vh.m.cfg.Park.RestoreTimeout = 400 * time.Millisecond
		if err := vh.m.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		if vh.unitActive(gid1) || !vh.m.restSaved(vh.guest(gid1)) {
			t.Fatalf("reconcile did not settle active Mac launcher beside complete save: active=%v saved=%v",
				vh.unitActive(gid1), vh.m.restSaved(vh.guest(gid1)))
		}
		for attempt := 1; attempt <= 2; attempt++ {
			vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		}
		if st, _ := vh.m.saveState(gid1); st != "" {
			t.Fatalf("saveState=%q after wake", st)
		}
	})

	t.Run("direct_wake_without_reconcile", func(t *testing.T) {
		vh := newVZHarness(t)
		vh.m.cfg.Park.RestoreTimeout = 400 * time.Millisecond
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		baseCH := vh.m.d.CH
		vh.m.d.CH = wakeResumeHook{
			Client: baseCH,
			Parker: baseCH.(ch.Parker),
			onInfo: func(context.Context, string) (json.RawMessage, error) {
				cancel()
				return nil, errors.New("still restoring")
			},
		}
		if _, err := vh.m.restoreRest(ctx, vh.guest(gid1), vh.sock(gid1)); err == nil {
			t.Fatal("expected interrupted restoreRest to fail")
		}
		vh.m.d.CH = baseCH
		if !vh.unitActive(gid1) {
			t.Fatal("precondition: unit should still be active")
		}
		vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		if st, _ := vh.m.saveState(gid1); st != "" {
			t.Fatalf("saveState=%q after direct wake", st)
		}
	})

	t.Run("after_restore_timeout", func(t *testing.T) {
		vh := newVZHarness(t)
		dnet := newDetachTrackNet(vh.m.d.Net)
		vh.m.d.Net = dnet
		vh.m.cfg.Park.RestoreTimeout = 150 * time.Millisecond
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)
		tap := vh.guest(gid1).Tap

		prevRun := vh.sd.OnRun
		vh.sd.OnRun = func(unit string, argv []string) error {
			if unit == GuestUnit(gid1) {
				dnet.markReady(tap)
			}
			return prevRun(unit, argv)
		}
		baseCH := vh.m.d.CH
		vh.m.d.CH = wakeResumeHook{
			Client: baseCH,
			Parker: baseCH.(ch.Parker),
			onInfo: func(context.Context, string) (json.RawMessage, error) {
				return nil, errors.New("still restoring")
			},
		}
		if _, err := vh.m.restoreRest(context.Background(), vh.guest(gid1), vh.sock(gid1)); err == nil {
			t.Fatal("expected RestoreTimeout error")
		}
		if vh.unitActive(gid1) || dnet.isReady(tap) {
			t.Fatalf("timed-out restoreRest leaked unit or net peer: active=%v ready=%v", vh.unitActive(gid1), dnet.isReady(tap))
		}
		vh.m.d.CH = baseCH
		vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
	})
}

// A WakeGuest cut short by a plain hostd restart (SetShuttingDown + ctx cancel)
// is not answered or stored in bbolt, so resending the same command_id after
// restart wakes cleanly, and restSnapshotting emits no guest_wake_failed.
func TestWakeInterruptedByHostdStopNotStored(t *testing.T) {
	t.Run("thaw_interrupted", func(t *testing.T) {
		fh, tr := newFrozen(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		step := "read"
		m1 := fh.m
		var stopOnce sync.Once
		tr.stop = func() {
			stopOnce.Do(func() {
				m1.SetShuttingDown()
				cancel()
			})
		}
		tr.at.Store(&step)

		c := cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})
		res := fh.m.Execute(ctx, c)
		tr.at.Store(nil)
		if res != nil {
			t.Fatalf("interrupted WakeGuest was stored: %+v", res)
		}

		fh.restarted()
		res2 := fh.m.Execute(context.Background(), c)
		if res2 == nil || !res2.Ok {
			t.Fatalf("resent WakeGuest after hostd restart failed: %+v", res2)
		}
	})

	t.Run("restSnapshotting_interrupted", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		rec := &park.Record{GuestID: gid1, State: restSnapshotting, Class: fh.guest(gid1).Class, Closure: fh.guest(gid1).SystemClosure, VolumeBytes: fh.guest(gid1).VolumeBytes}
		if err := fh.m.restRecords().Put(rec); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		fh.m.SetShuttingDown()
		cancel()

		c := cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})
		if res := fh.m.Execute(ctx, c); res != nil {
			t.Fatalf("interrupted restSnapshotting WakeGuest was stored: %+v", res)
		}
		if n := fh.unwokenTold(gid1); n != 0 {
			t.Fatalf("spurious guest_wake_failed emitted during hostd stop: %d", n)
		}
	})
}

// Reconcile closes leaked dm-crypt rest mappings and tears down leftover
// surroundings across all hostd-restart windows during thaw.
func TestReconcileClosesLeakedRestDmCrypt(t *testing.T) {
	t.Run("after_run_before_saveRead", func(t *testing.T) {
		fh, tr := newFrozen(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		step := "read"
		tr.stop = cancel
		tr.at.Store(&step)
		if _, err := fh.m.wakeByID(ctx, gid1, "connect"); err == nil || !err.interrupted {
			t.Fatalf("expected interrupted wake, got %v", err)
		}
		tr.at.Store(nil)
		fh.restarted()
		fh.img.mu.Lock()
		openAfter := fh.img.open[restImageName(gid1)]
		fh.img.mu.Unlock()
		if openAfter {
			t.Fatal("Reconcile left dm-crypt volume open after interrupted thaw")
		}
	})

	t.Run("after_open_before_run", func(t *testing.T) {
		fh, _ := newFrozen(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		origImg := fh.m.d.Park.Image
		fh.m.d.Park.Image = openHookImage{ParkImage: origImg, onOpen: func() {
			waitFor(t, func() bool {
				ok, _ := fh.net.TapExists(context.Background(), fh.guest(gid1).Tap)
				return ok
			})
			cancel()
		}}
		if _, err := fh.m.wakeByID(ctx, gid1, "connect"); err == nil || !err.interrupted {
			t.Fatalf("expected interrupted wake, got %v", err)
		}
		fh.m.d.Park.Image = origImg
		fh.restarted()
		fh.img.mu.Lock()
		openAfter := fh.img.open[restImageName(gid1)]
		fh.img.mu.Unlock()
		tapExists, _ := fh.net.TapExists(context.Background(), fh.guest(gid1).Tap)
		if openAfter || tapExists {
			t.Fatalf("Reconcile left open=%v tapExists=%v on inactive complete save", openAfter, tapExists)
		}
	})

	t.Run("after_saveRead_before_async_close", func(t *testing.T) {
		fh, _ := newFrozen(t)
		if _, err := fh.m.restoreRest(context.Background(), fh.guest(gid1), ch.APISocket(fh.m.guestDir(gid1))); err != nil {
			t.Fatal(err)
		}
		fh.m.waitDiscardRest(context.Background(), gid1)
		rec := fh.restRecord(gid1)
		key, err := fh.sealer.Unwrap(context.Background(), rec.WrappedKey, rec.KeyID)
		if err != nil {
			t.Fatal(err)
		}
		if err := fh.img.Open(context.Background(), restImageName(gid1), key, fh.m.restDir(gid1), rec.FS); err != nil {
			t.Fatal(err)
		}
		fh.restarted()
		fh.img.mu.Lock()
		openAfter := fh.img.open[restImageName(gid1)]
		fh.img.mu.Unlock()
		if openAfter {
			t.Fatal("settleWoken left dm-crypt volume open for active saveRead guest")
		}
	})
}

// A transient IsActive error in Reconcile must not drop a valid saveRead save
// or stop the guest, and a subsequent WakeGuest must recover and wake whole.
func TestTransientIsActiveErrorInReconcileKeepsSaveRead(t *testing.T) {
	t.Run("linux", func(t *testing.T) {
		fh, _ := newFrozen(t)
		if _, err := fh.m.restoreRest(context.Background(), fh.guest(gid1), ch.APISocket(fh.m.guestDir(gid1))); err != nil {
			t.Fatal(err)
		}
		fh.m.waitDiscardRest(context.Background(), gid1)
		fh.m.Close()
		fh.sd.Exit(GuestUnit(gid1), 137)
		waitFor(t, func() bool { return !fh.unitActive(gid1) })

		fh.nextStart("boot-a")
		flaky := &failOnceIsActive{Systemd: fh.m.d.Systemd}
		flaky.failOnce.Store(true)
		fh.m.d.Systemd = flaky
		if err := fh.m.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		g := fh.guest(gid1)
		if g.State != StateRunning || fh.restRecord(gid1) == nil || !fh.img.has(restImageName(gid1)) {
			t.Fatalf("transient IsActive error dropped saveRead: state=%s rec=%+v img=%v", g.State, fh.restRecord(gid1), fh.img.has(restImageName(gid1)))
		}
		// Even without a second Reconcile, WakeGuest settles saveRead -> complete and wakes whole.
		fh.wakesWhole("after transient IsActive error")
	})

	t.Run("mac", func(t *testing.T) {
		vh := newVZHarness(t)
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)
		if _, err := vh.m.restoreRest(context.Background(), vh.guest(gid1), vh.sock(gid1)); err != nil {
			t.Fatal(err)
		}
		// Stop the old hostd before the launcher exits so the monitor does not
		// roll saveRead back to complete before the next hostd reconciles.
		vh.m.Close()
		vh.vz.Kill(vh.sock(gid1))
		waitFor(t, func() bool { return !vh.unitActive(gid1) })

		vh.nextStart("boot-a")
		flaky := &failOnceIsActive{Systemd: vh.m.d.Systemd}
		flaky.failOnce.Store(true)
		vh.m.d.Systemd = flaky
		if err := vh.m.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		st, _ := vh.m.saveState(gid1)
		if g := vh.guest(gid1); g.State != StateRunning || (st != saveRead && st != park.StateComplete) {
			t.Fatalf("Mac transient IsActive error dropped saveRead: state=%s save=%q", g.State, st)
		}
		vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		if st, _ := vh.m.saveState(gid1); st != "" {
			t.Fatalf("saveState=%q after wake", st)
		}
	})

	t.Run("awake_saveResumed_keeps_monitor_and_drops_save_linux", func(t *testing.T) {
		fh, _ := newFrozen(t)
		ctx := context.Background()
		sock := ch.APISocket(fh.m.guestDir(gid1))
		if err := fh.m.restResume(ctx, fh.guest(gid1), sock); err != nil {
			t.Fatal(err)
		}
		if err := fh.m.setResting(fh.guest(gid1), nil, "connect"); err != nil {
			t.Fatal(err)
		}
		fh.m.waitDiscardRest(ctx, gid1)

		fh.nextStart("boot-a")
		flaky := &failOnceIsActive{Systemd: fh.m.d.Systemd}
		flaky.failOnce.Store(true)
		fh.m.d.Systemd = flaky
		if err := fh.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		if fh.m.monitorOf(gid1) == nil {
			t.Fatal("awake unsettled saveResumed guest has no monitor after Reconcile")
		}
		waitFor(t, func() bool {
			s := fh.sampleOf(gid1)
			return s.GetSignals().GetGuestdOk() && fh.restRecord(gid1) == nil && !fh.img.has(restImageName(gid1))
		})
	})

	t.Run("awake_saveResumed_keeps_monitor_and_drops_save_mac", func(t *testing.T) {
		vh := newVZHarness(t)
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)
		ctx := context.Background()
		if err := vh.m.restResume(ctx, vh.guest(gid1), vh.sock(gid1)); err != nil {
			t.Fatal(err)
		}
		if err := vh.m.setResting(vh.guest(gid1), nil, "ssh"); err != nil {
			t.Fatal(err)
		}

		vh.nextStart("boot-a")
		flaky := &failOnceIsActive{Systemd: vh.m.d.Systemd}
		flaky.failOnce.Store(true)
		vh.m.d.Systemd = flaky
		if err := vh.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		if vh.m.monitorOf(gid1) == nil {
			t.Fatal("Mac awake unsettled saveResumed guest has no monitor after Reconcile")
		}
		waitFor(t, func() bool {
			s := vh.sampleOf(gid1)
			st, _ := vh.m.saveState(gid1)
			return s.GetSignals().GetGuestdOk() && st == ""
		})
	})

	t.Run("paused_active_saveRead_drops_save_after_wake_linux", func(t *testing.T) {
		fh, _ := newFrozen(t)
		ctx := context.Background()
		sock := ch.APISocket(fh.m.guestDir(gid1))
		if _, err := fh.m.restoreRest(ctx, fh.guest(gid1), sock); err != nil {
			t.Fatal(err)
		}
		fh.m.waitDiscardRest(ctx, gid1)

		fh.nextStart("boot-a")
		flaky := &failOnceIsActive{Systemd: fh.m.d.Systemd}
		flaky.failOnce.Store(true)
		fh.m.d.Systemd = flaky
		if err := fh.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		waitFor(t, func() bool {
			fh.m.CollectSamples(ctx)
			return fh.restRecord(gid1) == nil && !fh.img.has(restImageName(gid1))
		})
	})

	t.Run("paused_active_saveRead_drops_save_after_wake_mac", func(t *testing.T) {
		vh := newVZHarness(t)
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)
		ctx := context.Background()
		if _, err := vh.m.restoreRest(ctx, vh.guest(gid1), vh.sock(gid1)); err != nil {
			t.Fatal(err)
		}

		vh.nextStart("boot-a")
		flaky := &failOnceIsActive{Systemd: vh.m.d.Systemd}
		flaky.failOnce.Store(true)
		vh.m.d.Systemd = flaky
		if err := vh.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		waitFor(t, func() bool {
			vh.m.CollectSamples(ctx)
			st, _ := vh.m.saveState(gid1)
			return st == ""
		})
	})

	t.Run("dead_saveResumed_with_disk_writes_recovers", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.m.d.RestartOnExit = true
		var mark atomic.Value
		mark.Store("boot 7 1 8 0 0")
		dm := func(string) (string, error) { return mark.Load().(string), nil }
		fh.m.d.Park.DiskMark = dm
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		if n := fh.m.SaveRests(context.Background()); n != 1 {
			t.Fatal("not frozen")
		}
		ctx := context.Background()
		sock := ch.APISocket(fh.m.guestDir(gid1))
		if err := fh.m.restResume(ctx, fh.guest(gid1), sock); err != nil {
			t.Fatal(err)
		}
		fh.m.waitDiscardRest(ctx, gid1)
		fh.m.Close()
		mark.Store("boot 7 2 16 0 0")
		fh.sd.Exit(GuestUnit(gid1), 137)
		waitFor(t, func() bool { return !fh.unitActive(gid1) })

		fh.nextStart("boot-a")
		fh.m.d.Park.DiskMark = dm
		fh.m.d.RestartOnExit = true
		baseCH := fh.m.d.CH
		fh.m.d.CH = wakeResumeHook{Client: baseCH, Parker: baseCH.(ch.Parker), sd: fh.sd, unit: GuestUnit(gid1)}
		flaky := &failOnceIsActive{Systemd: fh.m.d.Systemd}
		flaky.failOnce.Store(true)
		fh.m.d.Systemd = flaky
		if err := fh.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		_ = fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		// After a hostd restart with no cached SSH host key (I-2683), unexpectedExit
		// drops the stale saveResumed and moves the dead guest to StateError
		// (ReasonCrashGaveUp) rather than wedging it in StateRunning or booting
		// without an SSH identity.
		waitFor(t, func() bool {
			g := fh.guest(gid1)
			return fh.restRecord(gid1) == nil && !fh.img.has(restImageName(gid1)) && g.Resting == nil && g.State == StateError && g.Reason == ReasonCrashGaveUp
		})
	})
}

// Mac undoWake and failed restoreRest must Detach(g.Tap) so unet continues
// calling OnWake for incoming SSH connections.
func TestVZDetachNetOnUndoWakeAndFailedRestore(t *testing.T) {
	t.Run("undoWake", func(t *testing.T) {
		vh := newVZHarness(t)
		dnet := newDetachTrackNet(vh.m.d.Net)
		vh.m.d.Net = dnet
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)
		tap := vh.guest(gid1).Tap

		prevRun := vh.sd.OnRun
		vh.sd.OnRun = func(unit string, argv []string) error {
			if unit == GuestUnit(gid1) {
				dnet.markReady(tap)
			}
			return prevRun(unit, argv)
		}
		if _, err := vh.m.restoreRest(context.Background(), vh.guest(gid1), vh.sock(gid1)); err != nil {
			t.Fatal(err)
		}
		// Remove the monitor so we test undoWake directly without racing checkUnits.
		if mon := vh.m.removeMonitor(gid1); mon != nil {
			mon.stop()
		}
		vh.vz.Kill(vh.sock(gid1))
		waitFor(t, func() bool { return !vh.unitActive(gid1) })

		if !vh.m.undoWake(context.Background(), vh.guest(gid1)) {
			t.Fatal("expected undoWake to succeed in saveRead")
		}
		if dnet.isReady(tap) {
			t.Fatal("Mac undoWake left tap attached")
		}
	})

	t.Run("failed_restore", func(t *testing.T) {
		vh := newVZHarness(t)
		dnet := newDetachTrackNet(vh.m.d.Net)
		vh.m.d.Net = dnet
		vh.m.d.RestBySave = func(context.Context, string) bool { return true }
		vh.m.d.Park.CanRestore = func(context.Context) bool { return true }
		vh.create(gid1)
		vh.pauseOK(gid1)
		tap := vh.guest(gid1).Tap

		vh.sd.OnRun = func(unit string, _ []string) error {
			if unit == GuestUnit(gid1) {
				dnet.markReady(tap)
				time.AfterFunc(20*time.Millisecond, func() { vh.sd.Exit(unit, 3) })
			}
			return nil
		}
		if r := vh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"})); r.Ok {
			t.Fatal("expected wake to fail")
		}
		if dnet.isReady(tap) {
			t.Fatal("failed Mac restoreRest left tap attached")
		}
	})
}
