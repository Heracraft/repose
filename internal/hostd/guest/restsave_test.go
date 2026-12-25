package guest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// saveCH is a hypervisor whose vm.snapshot writes what repose-vm writes.
type saveCH struct{ parkCH }

func (c saveCH) Snapshot(ctx context.Context, sock, dir string) error {
	if err := c.Fake.Snapshot(ctx, sock, dir); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "repose-vm.json"), []byte("{}"), 0o600)
}

// On a host that rests by save (a Mac, DECISIONS I-1666), an idle pause
// saves the paused VM and ends its hypervisor; reconcile and the monitor
// read it as resting, and the wake restores it from the save, resumes
// it, and removes the save.
func TestRestBySaveEndsTheHypervisorAndTheWakeRestores(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.create(gid1)
	fh.pauseOK(gid1)
	if fh.unitActive(gid1) {
		t.Fatal("hypervisor still running after a rest by save")
	}
	if g := fh.guest(gid1); g.Resting == nil || g.State != StateRunning {
		t.Fatalf("state %s resting %v", g.State, g.Resting)
	}
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g := fh.guest(gid1); g.State != StateRunning || g.Resting == nil {
		t.Fatalf("reconcile settled a guest resting as a save: %s %v", g.State, g.Resting)
	}
	res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
	if w := res.GetWake(); w == nil || !w.WasResting {
		t.Fatalf("wake %+v", res)
	}
	if !fh.unitActive(gid1) {
		t.Fatal("not running after the wake")
	}
	if argv := strings.Join(fh.unitArgv(gid1), " "); !strings.Contains(argv, "--restore source_url=file://"+fh.m.restDir(gid1)) {
		t.Fatalf("woken with %q, want a restore of the rest save", argv)
	}
	if _, err := os.Stat(fh.m.restDir(gid1)); !os.IsNotExist(err) {
		t.Fatal("rest save left after the wake")
	}
	if g := fh.guest(gid1); g.Resting != nil {
		t.Fatal("still marked resting")
	}
}

// Without RestBySave (every host but a Mac) a rest is a pause: the
// hypervisor keeps running.
func TestRestWithoutSaveOnlyPauses(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.create(gid1)
	fh.pauseOK(gid1)
	if !fh.unitActive(gid1) || strings.Contains(fh.chCalls(), "snapshot ") {
		t.Fatal("a plain rest saved or stopped the VM")
	}
}

// DECISIONS I-1682: at the lock a Mac restores every guest resting as a
// save, its vCPUs still stopped, so it rests by pause through the lock
// (VZ cannot read a save once the screen has been locked a few seconds);
// the first wake after that is a resume, and the login file is bound
// again then. A minute into the unlock SaveRests gives the memory back
// again.
func TestLockRestoresRestSavesAndUnlockSavesThemAgain(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.create(gid1)
	fh.pauseOK(gid1)
	if fh.unitActive(gid1) {
		t.Fatal("not saved")
	}
	before := len(fh.chCalls())
	if n := fh.m.UnsaveRests(context.Background()); n != 1 {
		t.Fatalf("UnsaveRests %d, want 1", n)
	}
	g := fh.guest(gid1)
	if !fh.unitActive(gid1) || g.Resting == nil || fh.m.restSaved(g) {
		t.Fatalf("after the lock: active %v resting %v saved %v", fh.unitActive(gid1), g.Resting, fh.m.restSaved(g))
	}
	if strings.Contains(fh.chCalls()[before:], "resume ") {
		t.Fatal("resumed at the lock; it must stay paused")
	}
	if n := fh.m.SaveRests(context.Background()); n != 1 || fh.unitActive(gid1) || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatalf("SaveRests %d active %v", n, fh.unitActive(gid1))
	}
	fh.m.UnsaveRests(context.Background())
	res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
	if w := res.GetWake(); w == nil || !w.WasResting {
		t.Fatalf("wake %+v", res)
	}
	if _, due := fh.m.rebindDue.Load(gid1); due {
		t.Fatal("the login file was not bound again at the wake after a restore at the lock")
	}
}

// What a guest's memory waits for is said on its sample: "unlock" while
// it rests as a save and the session is locked, "login" with nobody
// logged in, nothing while unlocked or on a host without sessions.
func TestSampleSaysWhatARestSaveWaitsFor(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.create(gid1)
	fh.pauseOK(gid1)
	waits := func() string {
		for _, gs := range fh.m.CollectSamples(context.Background()).Guests {
			if gs.GuestId == gid1 {
				return gs.WaitsFor
			}
		}
		return "?"
	}
	if w := waits(); w != "" {
		t.Fatalf("no session reader: %q", w)
	}
	state := SessionLocked
	fh.m.d.SessionState = func(context.Context) string { return state }
	fh.m.d.Park.CanRestore = func(context.Context) bool { return state == SessionUnlocked }
	for st, want := range map[string]string{SessionLocked: WaitsForUnlock, SessionNone: WaitsForLogin, SessionUnlocked: ""} {
		state = st
		if w := waits(); w != want {
			t.Fatalf("session %s: waits_for %q, want %q", st, w, want)
		}
	}
}

// A Mac's rest save has no age limit (the owner's ruling, DECISIONS
// I-1870): however old, it survives the Mac loop's periodic work, locked
// or not, and the wake restores the machine from it; a destroy removes it.
func TestRestSaveHasNoAgeLimit(t *testing.T) {
	for _, canRestore := range []bool{true, false} {
		fh := newParkHarness(t, nil)
		fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
		fh.m.d.RestBySave = func(context.Context, string) bool { return true }
		fh.m.d.Park.CanRestore = func(context.Context) bool { return canRestore }
		fh.create(gid1)
		fh.pauseOK(gid1)
		old := fh.m.d.Now().Add(-25 * time.Hour)
		if err := os.Chtimes(filepath.Join(fh.m.restDir(gid1), "repose-vm.json"), old, old); err != nil {
			t.Fatal(err)
		}
		g := fh.guest(gid1)
		g.Resting.Since = old
		if err := fh.st.PutGuest(g); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if err := fh.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		fh.m.SaveRests(ctx)
		if _, err := fh.m.RestoreHeld(ctx); err != nil {
			t.Fatal(err)
		}
		if g := fh.guest(gid1); g.State != StateRunning || !fh.m.restSaved(g) {
			t.Fatalf("canRestore %v: a 25-hour-old save was not kept: state %s reason %q", canRestore, g.State, g.Reason)
		}
		if !canRestore {
			fh.mustOK(cmd(&hostdv1.DestroyGuest{GuestId: gid1}))
			if _, err := os.Stat(fh.m.restDir(gid1)); !os.IsNotExist(err) {
				t.Fatal("the destroy left the rest save on disk")
			}
			continue
		}
		res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"}))
		if !res.GetWake().GetWasResting() || !fh.unitActive(gid1) {
			t.Fatalf("wake %+v", res)
		}
		if argv := strings.Join(fh.unitArgv(gid1), " "); !strings.Contains(argv, "--restore source_url=file://"+fh.m.restDir(gid1)) {
			t.Fatalf("woken with %q, want a restore of the old save", argv)
		}
	}
}

// DECISIONS I-1682, the two-step rest: an idle machine rests by pause
// first (its wake a resume, under a second) and is saved, giving its
// memory back, only after RestSaveAfter, or at once when macOS is short.
func TestRestPausesFirstAndSavesLater(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.m.d.RestSaveAfter = 30 * time.Minute
	tight := false
	fh.m.d.MemoryTight = func() bool { return tight }
	fh.create(gid1)
	fh.pauseOK(gid1)
	if !fh.unitActive(gid1) || fh.m.restSaved(fh.guest(gid1)) {
		t.Fatal("saved at the pause; the first step is a pause")
	}
	if n := fh.m.SaveRests(context.Background()); n != 0 {
		t.Fatalf("saved %d before RestSaveAfter", n)
	}
	g := fh.guest(gid1)
	g.Resting.Since = fh.m.d.Now().Add(-31 * time.Minute)
	if err := fh.st.PutGuest(g); err != nil {
		t.Fatal(err)
	}
	if n := fh.m.SaveRests(context.Background()); n != 1 || fh.unitActive(gid1) || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatalf("after RestSaveAfter: saved %d, active %v", n, fh.unitActive(gid1))
	}
	if res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "ssh"})); !res.GetWake().GetWasResting() {
		t.Fatalf("wake %+v", res)
	}
	// Short of memory, the pause saves at once.
	tight = true
	fh.pauseOK(gid1)
	if fh.unitActive(gid1) || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatal("not saved at the pause with macOS short of memory")
	}
}

// DECISIONS I-1712: at the lock a machine resting as a save is read back
// only while it fits in the memory commit with room for a new machine
// left; a restore takes its whole configured size (three machines that
// held 10.0 GB before their rest held 20.5 GB after the lock's restore,
// and three new machines were refused, review-mac 12:22Z). A machine at
// rest as a save holds no commit, and a wake of one the locked Mac
// cannot read answers at once with what it waits for.
func TestLockRestoresOnlyWhatFits(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.cfg.CommitMemMiB = 20480
	fh.m.cfg.CommitMemMiB = 20480
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	for _, id := range []string{gid1, gid2, gidC3} {
		fh.create(id)
	}
	for _, id := range []string{gid1, gid2, gidC3} {
		fh.pauseOK(id)
		if !fh.m.restSaved(fh.guest(id)) {
			t.Fatalf("%s not saved", id)
		}
	}
	if n := fh.m.committedMiB(""); n != 0 {
		t.Fatalf("machines resting as saves hold %d MiB of the commit, want 0", n)
	}
	if n := fh.m.UnsaveRests(context.Background()); n != 2 {
		t.Fatalf("restored %d at the lock, want 2 (4096 and one 8192, leaving 8192 for a new machine)", n)
	}
	if fh.m.restSaved(fh.guest(gidC3)) {
		t.Fatal("the smallest machine was left saved")
	}
	var left string
	for _, id := range []string{gid1, gid2} {
		if fh.m.restSaved(fh.guest(id)) {
			left = id
		}
	}
	if left == "" {
		t.Fatal("every machine was restored; no room is left for a new one")
	}
	fh.create(gidC4)
	if got := fh.guest(gidC4).MemMiB; got != 8192 {
		t.Fatalf("a new machine after the lock got %d MiB, want 8192", got)
	}
	// Locked: the one still saved answers its wake at once.
	fh.m.d.Park.CanRestore = func(context.Context) bool { return false }
	fh.m.d.SessionState = func(context.Context) string { return SessionLocked }
	res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: left, Reason: "connect"}))
	if w := res.GetWake(); w.GetWaitsFor() != WaitsForUnlock || fh.unitActive(left) {
		t.Fatalf("locked wake: %+v, active %v", w, fh.unitActive(left))
	}
}

// A machine resting as a save holds none of the Mac's memory, so its
// sample carries no memory in use; paused, it repeats its last figure
// (review-dash P2 #4).
func TestRestSaveSampleHoldsNoMemory(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.m.d.RestSaveAfter = 30 * time.Minute
	fh.m.d.MemoryTight = func() bool { return false }
	fh.create(gid1)
	fh.m.curMu.Lock()
	f := fh.m.lastGuest[gid1]
	f.memUsed, f.signals = 355<<20, &hostdv1.GuestSignals{}
	fh.m.lastGuest[gid1] = f
	fh.m.curMu.Unlock()
	fh.pauseOK(gid1)
	mem := func() uint64 {
		for _, gs := range fh.m.CollectSamples(context.Background()).Guests {
			if gs.GuestId == gid1 {
				return gs.GuestMemUsedBytes
			}
		}
		return 1
	}
	if m := mem(); m != 355<<20 {
		t.Fatalf("paused: %d, want the last figure", m)
	}
	g := fh.guest(gid1)
	g.Resting.Since = fh.m.d.Now().Add(-31 * time.Minute)
	if err := fh.st.PutGuest(g); err != nil {
		t.Fatal(err)
	}
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("saved %d", n)
	}
	if m := mem(); m != 0 {
		t.Fatalf("saved: %d, want 0", m)
	}
}

// DECISIONS I-1726: on a Mac whose commit is full of machines resting by
// pause, a start saves them and gets their memory rather than being
// refused (a fourth machine was refused while 13.6 GB sat paused,
// review-mac-2 2026-11-27, because the early save waited for a macOS
// free figure that never fell).
func TestStartSavesRestingMachinesForRoom(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.cfg.CommitMemMiB = 16384
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.m.d.RestSaveAfter = time.Hour
	fh.create(gid1)
	fh.create(gid2)
	fh.pauseOK(gid1)
	fh.pauseOK(gid2)
	if fh.m.restSaved(fh.guest(gid1)) || fh.m.restSaved(fh.guest(gid2)) {
		t.Fatal("saved at the pause; this test needs them paused")
	}
	fh.create(gidC3)
	if g := fh.guest(gidC3); g.State != StateRunning || g.MemMiB < MinCommitMiB {
		t.Fatalf("third start: %s %d MiB", g.State, g.MemMiB)
	}
	if !fh.m.restSaved(fh.guest(gid1)) && !fh.m.restSaved(fh.guest(gid2)) {
		t.Fatal("no resting machine was saved to make room")
	}
}

// A save the unlocked Mac does not take (its VM ends during the read) is
// kept, tried again at each wake and named to the owner; the owner's stop
// removes it (I-2733).
func TestRestSaveThatCannotBeRestoredIsKept(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.m.d.CH = saveCH{parkCH{Fake: fh.chc, h: fh.harness}}
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.m.d.Park.CanRestore = func(context.Context) bool { return true }
	fh.create(gid1)
	fh.pauseOK(gid1)
	if !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatal("not saved")
	}
	prev := fh.sd.OnRun
	fh.sd.OnRun = func(unit string, argv []string) error {
		if prev != nil {
			if err := prev(unit, argv); err != nil {
				return err
			}
		}
		if strings.Contains(strings.Join(argv, " "), "--restore") {
			go func() {
				for i := 0; i < 200; i++ {
					if a, _ := fh.sd.IsActive(context.Background(), unit); a {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				fh.sd.Exit(unit, 1)
			}()
		}
		return nil
	}
	fh.chc.Fail = map[string]error{"info": errors.New("connection refused")}
	if r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); r.GetOk() {
		t.Fatal("wake answered ok for a save that cannot be restored")
	}
	if g := fh.guest(gid1); g.State != StateRunning || !fh.m.restSaved(g) || fh.unwokenTold(gid1) != 1 {
		t.Fatalf("state %s %q, told %d times", g.State, g.Reason, fh.unwokenTold(gid1))
	}
	fh.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1, TimeoutS: 1}))
	if fh.m.restSaved(fh.guest(gid1)) {
		t.Fatal("the save outlived its owner's stop")
	}
}
