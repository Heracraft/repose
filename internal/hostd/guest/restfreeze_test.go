package guest

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// newFreezeHarness is a Linux host with the frozen tier on (DECISIONS
// I-1818): the idle pause, a freeze line of an hour, and saves on an
// encrypted volume under the park's key.
func newFreezeHarness(t *testing.T) *parkHarness {
	t.Helper()
	// The records sit where a host keeps them, beside the park's
	// (<state>/rest next to <state>/freeze), and host-02's measured write
	// rate (nix/hosts/host-02.nix) makes every class's save fit
	// maxFreezeSnapshot.
	state := t.TempDir() // one per harness: t.TempDir()s of one test share a parent
	fh := newParkHarness(t, func(c *ParkConfig) {
		c.RecordDir = filepath.Join(state, "freeze")
		c.RestRecordDir = filepath.Join(state, "rest")
		c.WriteRate = 400_000_000
	})
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.m.d.RestSaveAfter = time.Hour
	fh.m.d.RestEncrypted = true
	return fh
}

// pastFreezeLine moves a resting guest's rest back past the freeze line.
func (fh *parkHarness) pastFreezeLine(id string) {
	fh.t.Helper()
	g := fh.guest(id)
	g.Resting.Since = fh.m.d.Now().Add(-61 * time.Minute)
	if err := fh.st.PutGuest(g); err != nil {
		fh.t.Fatal(err)
	}
}

func (fh *parkHarness) restRecord(id string) *park.Record {
	fh.t.Helper()
	r, err := fh.m.restRecords().Get(id)
	if err != nil {
		fh.t.Fatal(err)
	}
	return r
}

func (fh *parkHarness) sampleOf(id string) *hostdv1.GuestSample {
	for _, gs := range fh.m.CollectSamples(context.Background()).Guests {
		if gs.GuestId == id {
			return gs
		}
	}
	fh.t.Fatalf("no sample for %s", id)
	return nil
}

func (fh *parkHarness) freezeCount(result string) float64 {
	return testutil.ToFloat64(fh.m.d.Metrics.GuestFreeze.WithLabelValues(result))
}

// The two tiers: an idle machine rests paused first (its hypervisor up,
// its memory held), and past the freeze line it is frozen: saved to an
// encrypted volume of its own, its key wrapped in the record, its
// hypervisor ended. The samples say which tier; reconcile keeps it
// frozen; the wake thaws it (unwraps the key, opens the volume, restores
// the VM) and removes the save.
func TestFreezePastTheLineThenThaw(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	if !fh.unitActive(gid1) || fh.m.restSaved(fh.guest(gid1)) {
		t.Fatal("frozen at the pause; the first tier is a pause")
	}
	if tier := fh.sampleOf(gid1).GetRestingTier(); tier != TierPaused {
		t.Fatalf("paused guest's tier %q", tier)
	}
	if n := fh.m.SaveRests(context.Background()); n != 0 {
		t.Fatalf("froze %d before the freeze line", n)
	}
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d past the freeze line, want 1", n)
	}
	if fh.unitActive(gid1) {
		t.Fatal("hypervisor still running after the freeze")
	}
	rec := fh.restRecord(gid1)
	if rec == nil || rec.State != park.StateComplete || len(rec.WrappedKey) == 0 || rec.KeyCheck == "" {
		t.Fatalf("rest record %+v", rec)
	}
	name := restImageName(gid1)
	if !fh.img.has(name) || fh.img.open[name] {
		t.Fatalf("save volume made %v, still open %v; want made and closed (its key out of the kernel)", fh.img.has(name), fh.img.open[name])
	}
	if tier := fh.sampleOf(gid1).GetRestingTier(); tier != TierFrozen {
		t.Fatalf("frozen guest's tier %q", tier)
	}
	if got := fh.freezeCount("frozen"); got != 1 {
		t.Fatalf("guest_freeze_total{frozen} %v", got)
	}
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g := fh.guest(gid1); g.State != StateRunning || g.Resting == nil || !fh.m.restSaved(g) {
		t.Fatalf("reconcile did not keep the frozen guest: %s %v", g.State, g.Resting)
	}
	before := fh.sealer.unwraps
	res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	if w := res.GetWake(); w == nil || !w.WasResting {
		t.Fatalf("wake %+v", res)
	}
	if fh.sealer.unwraps != before+1 {
		t.Fatalf("unwraps %d, want one at the thaw", fh.sealer.unwraps-before)
	}
	if !fh.unitActive(gid1) {
		t.Fatal("not running after the thaw")
	}
	if argv := strings.Join(fh.unitArgv(gid1), " "); !strings.Contains(argv, "--restore source_url=file://"+fh.m.restSnapDir(gid1)) {
		t.Fatalf("thawed with %q, want a restore of the rest save", argv)
	}
	if fh.img.has(name) || fh.restRecord(gid1) != nil {
		t.Fatal("rest save left after the thaw")
	}
	if g := fh.guest(gid1); g.Resting != nil || fh.sampleOf(gid1).GetRestingTier() != "" {
		t.Fatal("still resting after the thaw")
	}
}

// When the save would take the thin pool past its cap (PoolWarnPct), the
// machine is not frozen: it stays paused, its memory held.
func TestFreezeWithoutRoomStaysPaused(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.lvm.PoolFree = fh.lvm.PoolSize * 302 / 1000 // 69.8 % used: 2 GB of room under the cap
	if n := fh.m.SaveRests(context.Background()); n != 0 {
		t.Fatalf("froze %d with no room", n)
	}
	if !fh.unitActive(gid1) || fh.m.restSaved(fh.guest(gid1)) || fh.img.has(restImageName(gid1)) {
		t.Fatal("frozen, or a save volume made, with no room for it")
	}
	if got := fh.freezeCount("no_room"); got != 1 {
		t.Fatalf("guest_freeze_total{no_room} %v", got)
	}
	fh.lvm.PoolFree = fh.lvm.PoolSize
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d once there was room", n)
	}
}

// A snapshot that fails leaves the machine paused and nothing on disk.
func TestFreezeSnapshotFailureStaysPaused(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.chc.Fail = map[string]error{"snapshot": errors.New("disk full")}
	if n := fh.m.SaveRests(context.Background()); n != 0 {
		t.Fatalf("froze %d with a failing snapshot", n)
	}
	if !fh.unitActive(gid1) || fh.img.has(restImageName(gid1)) || fh.restRecord(gid1) != nil {
		t.Fatal("a failed freeze left the VM ended or a save behind")
	}
	if g := fh.guest(gid1); g.Resting == nil {
		t.Fatal("a failed freeze woke the machine")
	}
}

// A thaw whose key Key Vault does not give back now keeps the save: the
// wake fails and the next one, once the key comes back, thaws it.
func TestThawKeepsTheSaveWhenTheKeyIsNotUnwrapped(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	fh.sealer.unwrapErr = errors.New("key vault: 503")
	if r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); r.GetOk() {
		t.Fatal("wake answered ok with no key")
	}
	if g := fh.guest(gid1); g.State != StateRunning || !fh.m.restSaved(g) || !fh.img.has(restImageName(gid1)) {
		t.Fatalf("save not kept after a failed unwrap: %s saved %v", g.State, fh.m.restSaved(g))
	}
	fh.sealer.unwrapErr = nil
	if res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); !res.GetWake().GetWasResting() || !fh.unitActive(gid1) {
		t.Fatalf("second wake %+v", res)
	}
}

// A save hostd cannot read is kept and named to the owner, whose stop
// removes it (I-2733).
func TestThawOfAnUnreadableSaveKeepsIt(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	rec := fh.restRecord(gid1)
	rec.KeyCheck = "not-the-key"
	if err := fh.m.restRecords().Put(rec); err != nil {
		t.Fatal(err)
	}
	if r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); r.GetOk() {
		t.Fatal("wake answered ok for an unreadable save")
	}
	if g := fh.guest(gid1); g.State != StateRunning || !fh.m.restSaved(g) || !fh.img.has(restImageName(gid1)) {
		t.Fatalf("state %s reason %q resting %v", g.State, g.Reason, g.Resting)
	}
	if n := fh.unwokenTold(gid1); n != 1 {
		t.Fatalf("the owner was told %d times", n)
	}
	fh.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1, TimeoutS: 1}))
	if fh.img.has(restImageName(gid1)) || fh.restRecord(gid1) != nil {
		t.Fatal("the save outlived its owner's stop")
	}
}

// A frozen machine's destroy removes its save without thawing it.
func TestDestroyOfAFrozenMachineDoesNotThaw(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	before := fh.sealer.unwraps
	fh.mustOK(cmd(&hostdv1.DestroyGuest{GuestId: gid1}))
	if fh.sealer.unwraps != before {
		t.Fatal("the destroy thawed the machine")
	}
	if fh.img.has(restImageName(gid1)) || fh.restRecord(gid1) != nil {
		t.Fatal("the save outlived the destroy")
	}
}

// A frozen machine's stop thaws it and shuts it down cleanly; the save
// goes with the thaw.
func TestStopOfAFrozenMachineThawsThenStops(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	fh.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1, TimeoutS: 1}))
	if g := fh.guest(gid1); g.State != StateStopped || g.Resting != nil {
		t.Fatalf("state %s resting %v", g.State, g.Resting)
	}
	if fh.img.has(restImageName(gid1)) || fh.restRecord(gid1) != nil {
		t.Fatal("the save outlived the stop")
	}
}

// Reconcile after a hostd restart: a freeze that never finished (its
// record `writing`) is removed and the guest, its VM still up, rests
// paused; a save volume no record claims is removed; the park's own
// sweep at the next start leaves a frozen guest's volume alone.
func TestReconcileSettlesRestSaves(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.create(gid2)
	fh.pauseOK(gid1)
	fh.pauseOK(gid2)
	fh.pastFreezeLine(gid2)
	fh.m.SaveRests(context.Background()) // gid2 frozen; gid1 rests paused
	if err := fh.m.restRecords().Put(&park.Record{GuestID: gid1, State: park.StateWriting}); err != nil {
		t.Fatal(err)
	}
	if err := fh.lvm.CreateVolume(context.Background(), "frz-"+restImageName(gid2), 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := fh.lvm.CreateVolume(context.Background(), "frz-"+restImageName(gidC3), 1<<30); err != nil {
		t.Fatal(err)
	}
	fh.nextStart("boot-a")
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fh.restRecord(gid1) != nil {
		t.Fatal("an unfinished save's record survived reconcile")
	}
	if g := fh.guest(gid1); g.State != StateRunning || g.Resting == nil || !fh.unitActive(gid1) {
		t.Fatalf("paused guest after reconcile: %s %v active %v", g.State, g.Resting, fh.unitActive(gid1))
	}
	if g := fh.guest(gid2); !fh.m.restSaved(g) || g.State != StateRunning {
		t.Fatalf("frozen guest after reconcile: %s saved %v", g.State, fh.m.restSaved(g))
	}
	if !fh.img.has(restImageName(gid2)) {
		t.Fatal("the park's sweep or reconcile removed a frozen guest's save")
	}
	if !strings.Contains(strings.Join(fh.img.ops, "\n"), "remove "+restImageName(gidC3)) {
		t.Fatalf("an orphan save volume was not removed: %v", fh.img.ops)
	}
}

// A host restart parks running guests; a frozen one has no hypervisor
// and is left as it is, its save on disk, and still thaws after the
// host comes back.
func TestHostRestartKeepsAFrozenMachine(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	for _, r := range fh.m.ParkAll(context.Background(), ParkShutdown) {
		if r.GuestID == gid1 {
			t.Fatalf("the park took a frozen guest: %+v", r)
		}
	}
	fh.nextStart("boot-b")
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	g := fh.guest(gid1)
	if g.State != StateRunning || !fh.m.restSaved(g) || g.Interrupted != nil {
		t.Fatalf("after the restart: %s saved %v interrupted %v", g.State, fh.m.restSaved(g), g.Interrupted)
	}
	if res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); !res.GetWake().GetWasResting() || !fh.unitActive(gid1) {
		t.Fatalf("thaw after the restart: %+v", res)
	}
}

// Without RestEncrypted (an x86 host of the account's own: no key to wrap
// a save's key with) nothing is frozen.
func TestNoKeyNoFreeze(t *testing.T) {
	fh := newParkHarness(t, nil)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 0 || !fh.unitActive(gid1) {
		t.Fatalf("froze %d on a host with no freeze", n)
	}
	if tier := fh.m.restTier(fh.guest(gid1)); tier != TierPaused {
		t.Fatalf("tier %q", tier)
	}
}

// freezeOff is what freezeSetup leaves on a Linux host whose freeze is
// off (--freeze-after 0, the idle pause rolled back): saves are read,
// none are made. noKey also drops the park's key (Key Vault not reachable
// at the start).
func (fh *parkHarness) freezeOff(noKey bool) {
	fh.m.d.RestBySave = nil
	fh.m.d.RestSaveAfter = 0
	if noKey {
		fh.m.d.Park.Sealer = nil
	}
}

// cr-idle P1-1: a hostd that starts with the freeze off keeps every
// frozen machine frozen, its save on disk, and thaws it when asked; with
// no key on the host the wake fails plainly and the save is kept; and
// the switch only stops new freezes.
func TestFreezeOffAtRestartKeepsFrozen(t *testing.T) {
	for _, noKey := range []bool{false, true} {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.create(gid2)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		if n := fh.m.SaveRests(context.Background()); n != 1 {
			t.Fatalf("froze %d", n)
		}
		fh.freezeOff(noKey)
		fh.nextStart("boot-a")
		if err := fh.m.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		g := fh.guest(gid1)
		if g.State != StateRunning || !fh.m.restSaved(g) || !fh.img.has(restImageName(gid1)) {
			t.Fatalf("noKey %v: after a restart with the freeze off: %s (%q) saved %v", noKey, g.State, g.Reason, fh.m.restSaved(g))
		}
		if tier := fh.sampleOf(gid1).GetRestingTier(); tier != TierFrozen {
			t.Fatalf("noKey %v: tier %q", noKey, tier)
		}
		// No new freeze with the switch off.
		fh.pauseOK(gid2)
		fh.pastFreezeLine(gid2)
		if n := fh.m.SaveRests(context.Background()); n != 0 {
			t.Fatalf("noKey %v: froze %d with the freeze off", noKey, n)
		}
		r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		if noKey {
			if r.GetOk() || !strings.Contains(r.GetError().GetMessage(), "waits for its server's key") {
				t.Fatalf("wake with no key: %+v", r)
			}
			if !fh.m.restSaved(fh.guest(gid1)) {
				t.Fatal("the save went with a wake that had no key")
			}
			continue
		}
		if !r.GetOk() || !r.GetWake().GetWasResting() || !fh.unitActive(gid1) || fh.img.has(restImageName(gid1)) {
			t.Fatalf("thaw with the freeze off: %+v", r)
		}
	}
}

// heldOnceCH holds only the first snapshot asked of it, so a freeze's
// snapshot is in flight while a park's snapshots go through.
type heldOnceCH struct {
	parkCH
	in      chan string
	release chan struct{}
	once    *sync.Once
}

func (c heldOnceCH) Snapshot(ctx context.Context, sock, dir string) error {
	held := false
	c.once.Do(func() { held = true })
	if held {
		c.in <- sock
		<-c.release
	}
	return c.Fake.Snapshot(ctx, sock, dir)
}

// cr-idle P1-2 and pass 2 P2-A: a host restart that lands during a
// freeze parks every other running machine (the freeze holds no park lock
// through its snapshot), and returns only once the freeze has finished,
// so the shutdown after it never stops or resumes a VM mid-snapshot
// (I-652).
func TestParkDuringAFreezeParksTheOthers(t *testing.T) {
	state := t.TempDir()
	fh := newParkHarness(t, func(c *ParkConfig) {
		c.RecordDir = filepath.Join(state, "freeze")
		c.RestRecordDir = filepath.Join(state, "rest")
		c.WriteRate = 400_000_000
		c.Deadline = time.Minute
		c.StopGrace = 10 * time.Second
	})
	fh.m.d.RestBySave = func(context.Context, string) bool { return true }
	fh.m.d.RestSaveAfter = time.Hour
	fh.m.d.RestEncrypted = true
	fh.create(gid1)
	fh.create(gid2)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	hc := heldOnceCH{parkCH: fh.m.d.CH.(parkCH), in: make(chan string, 1), release: make(chan struct{}), once: &sync.Once{}}
	fh.m.d.CH = hc
	frozeDone := make(chan int, 1)
	go func() { frozeDone <- fh.m.SaveRests(context.Background()) }()
	<-hc.in // the freeze's snapshot is in flight
	type parkOut struct {
		res    []ParkResult
		frozen bool
	}
	parked := make(chan parkOut, 1)
	go func() {
		res := fh.m.ParkAll(context.Background(), ParkShutdown)
		parked <- parkOut{res, fh.m.restSaved(fh.guest(gid1))}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if r := fh.record(gid2); r != nil && r.State == park.StateComplete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the running machine was not parked while a freeze ran")
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-parked:
		t.Fatal("the park returned while a freeze was still writing")
	case <-time.After(300 * time.Millisecond):
	}
	close(hc.release)
	out := <-parked
	if n := <-frozeDone; n != 1 {
		t.Fatalf("the freeze did not finish: %d", n)
	}
	if !out.frozen {
		t.Fatal("the park returned before the freeze it waited for was complete")
	}
	for _, r := range out.res {
		if r.GuestID == gid1 {
			t.Fatalf("the park took the guest being frozen: %+v", r)
		}
	}
}

// cr-idle P2-1: the nightly snapshot takes a frozen machine's volume as
// it is: no key unwrapped, no thaw, the machine still frozen.
func TestSnapshotOfAFrozenMachineDoesNotThaw(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	before := fh.sealer.unwraps
	fh.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "scheduled"}))
	if fh.sealer.unwraps != before || fh.unitActive(gid1) || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatalf("the snapshot thawed the machine: unwraps %d active %v", fh.sealer.unwraps-before, fh.unitActive(gid1))
	}
}

// A save opens on the hypervisor that wrote it and on a newer one. An
// older one keeps the save until the host has the newer one again. A
// record that names no version is 53.0's, so filling the version in loses
// no machine that was frozen before (I-2695).
func TestThawByHypervisorVersion(t *testing.T) {
	for _, c := range []struct {
		wrote, now string
		opens      bool
	}{{"v53.0", "v53.0", true}, {"v53.0", "v54.1", true}, {"", "v53.0", true}, {"", "v55.0", true}, {"v54.0", "v53.0", false}, {"", "v52.0", false}} {
		fh := newFreezeHarness(t)
		fh.chc.Ver = "cloud-hypervisor " + c.wrote
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		if r := fh.restRecord(gid1); r.Hypervisor != strings.TrimPrefix(c.wrote, "v") || r.CHVersion != "" { // the old field would cost a rolled back hostd the save
			t.Fatalf("recorded %q and %q for %q", r.Hypervisor, r.CHVersion, c.wrote)
		}
		fh.chc.Ver = "cloud-hypervisor " + c.now
		r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		if r.GetOk() != c.opens {
			t.Fatalf("%q by %q: ok %v", c.wrote, c.now, r.GetOk())
		}
		if c.opens {
			continue
		}
		if !strings.Contains(r.GetError().GetMessage(), errNewerSave.Error()) || !fh.m.restSaved(fh.guest(gid1)) {
			t.Fatalf("%q by %q: %q, save kept %v", c.wrote, c.now, r.GetError().GetMessage(), fh.m.restSaved(fh.guest(gid1)))
		}
		fh.chc.Ver = "cloud-hypervisor v54.0"
		fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	}
}

// cr-idle P2-2: the thaw makes the park's checks. A guest volume that
// changed since the freeze is not given its old memory, which would break
// the disk. The save is kept: its owner decides.
func TestThawRefusesAStaleSave(t *testing.T) {
	for _, change := range []string{"volume"} {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		if fh.restRecord(gid1).Fingerprint == "" {
			t.Fatal("no volume fingerprint recorded at the freeze")
		}
		switch change {
		case "volume":
			fh.setFingerprint(gid1, "sb-2")
		}
		if r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); r.GetOk() {
			t.Fatalf("%s changed: the thaw went ahead", change)
		}
		if g := fh.guest(gid1); !fh.m.restSaved(g) || fh.unitActive(gid1) {
			t.Fatalf("%s changed: %s %q", change, g.State, g.Reason)
		}
	}
}

// No answer about a save's key loses the save (I-2733): a disabled or
// deleted key can be given back too. Where an operator can fix it the wake
// says that it waits for its server's key (cr-idle P2-6).
func TestThawKeepsTheSaveWhateverTheKeyError(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		gone bool
	}{
		{"404", &azcore.ResponseError{StatusCode: 404, ErrorCode: "KeyNotFound"}, true},
		{"403 disabled", &azcore.ResponseError{StatusCode: 403, ErrorCode: "Forbidden", RawResponse: &http.Response{StatusCode: 403, Status: "403 Operation unwrapKey is not allowed on a disabled key"}}, true},
		{"403 access", &azcore.ResponseError{StatusCode: 403, ErrorCode: "Forbidden"}, false},
		{"400", &azcore.ResponseError{StatusCode: 400, ErrorCode: "BadParameter"}, false},
		{"wrong key file", rsa.ErrDecryption, false},
	} {
		t.Run(c.name, func(t *testing.T) { thawWithKeyError(t, c.err, c.gone) })
	}
}

func thawWithKeyError(t *testing.T, keyErr error, gone bool) {
	c := struct {
		name string
		err  error
		gone bool
	}{t.Name(), keyErr, gone}
	{
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		fh.sealer.unwrapErr = c.err
		r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		if r.GetOk() {
			t.Fatalf("%s: wake answered ok", c.name)
		}
		g := fh.guest(gid1)
		if g.State != StateRunning || !fh.m.restSaved(g) || !fh.img.has(restImageName(gid1)) {
			t.Fatalf("%s: state %s %q, saved %v; want the save kept", c.name, g.State, g.Reason, fh.m.restSaved(g))
		}
		if msg := r.GetError().GetMessage(); !c.gone && !strings.Contains(msg, "waits for its server's key") {
			t.Fatalf("%s: message %q", c.name, msg)
		}
	}
}

// cr-idle P2-3: hostd gone during vm.snapshot. The VM was snapshotted and
// must not be resumed (I-652): at the next start the freeze is finished
// into the still-mounted volume, or, where that cannot be done, the
// machine rests paused and its wake saves it anew first.
func TestSettleFinishesAFreezeCutShort(t *testing.T) {
	for _, mounted := range []bool{true, false} {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		rec := &park.Record{GuestID: gid1, State: restSnapshotting, Class: fh.guest(gid1).Class,
			Closure: fh.guest(gid1).SystemClosure, VolumeBytes: fh.guest(gid1).VolumeBytes, Hypervisor: fh.chc.Ver,
			KeyID: "v1", WrappedKey: []byte{1}, KeyCheck: "x"}
		if err := fh.m.restRecords().Put(rec); err != nil {
			t.Fatal(err)
		}
		if mounted {
			if err := os.MkdirAll(fh.m.restSnapDir(gid1), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		before := strings.Count(fh.chCalls(), "resume ")
		if err := fh.m.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		if strings.Count(fh.chCalls(), "resume ") != before {
			t.Fatalf("mounted %v: a snapshotted VM was resumed", mounted)
		}
		g := fh.guest(gid1)
		if mounted && (!fh.m.restSaved(g) || fh.unitActive(gid1) || g.State != StateRunning) {
			t.Fatalf("finished freeze: state %s saved %v active %v", g.State, fh.m.restSaved(g), fh.unitActive(gid1))
		}
		if mounted {
			continue
		}
		if g.State != StateRunning || g.Resting == nil || !fh.unitActive(gid1) {
			t.Fatalf("unfinishable freeze: state %s %q", g.State, g.Reason)
		}
		fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		if argv := strings.Join(fh.unitArgv(gid1), " "); !strings.Contains(argv, "--restore") || fh.guest(gid1).Resting != nil {
			t.Fatalf("woken without its save: %s", argv)
		}
	}
}

// A freeze that wrote its complete record and died before ending the
// hypervisor: the next start ends it (never resumes it) and the guest
// rests frozen.
func TestSettleEndsAHypervisorThatOutlivedItsFreeze(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	rec := &park.Record{GuestID: gid1, State: park.StateComplete, KeyID: "v1"}
	if err := fh.m.restRecords().Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fh.unitActive(gid1) || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatalf("active %v saved %v", fh.unitActive(gid1), fh.m.restSaved(fh.guest(gid1)))
	}
}

// cr-idle P1-3: a machine paused with stay_paused (it has a webhook URL)
// is never frozen.
func TestStayPausedIsNeverFrozen(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	if r := fh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1, Reason: PauseReasonIdle, StayPaused: true})); !r.GetPause().GetPaused() {
		t.Fatalf("pause %+v", r)
	}
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 0 || !fh.unitActive(gid1) {
		t.Fatalf("froze %d a machine that stays paused", n)
	}
}

// A guest whose save would take over a minute to write at the park's
// rate stays paused (a wake during the freeze waits for it).
func TestFreezeTooLargeStaysPaused(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.m.cfg.Park.WriteRate = 1 << 20 // 1 MB/s: any class takes minutes
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 0 || fh.freezeCount("too_large") != 1 {
		t.Fatalf("froze %d; too_large %v", n, fh.freezeCount("too_large"))
	}
}

// cr-idle P3-2: a freeze sends no `stopping` sample: the machine stays
// running.
func TestFreezeSendsNoStoppingSample(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.net.Stats[fh.guest(gid1).Tap] = [2]uint64{4096, 8192} // traffic since the last tick
	fh.rec.mu.Lock()
	fh.rec.samples = nil
	fh.rec.mu.Unlock()
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d", n)
	}
	fh.rec.mu.Lock()
	defer fh.rec.mu.Unlock()
	for _, s := range fh.rec.samples {
		for _, gs := range s.Guests {
			if gs.GuestId == gid1 && gs.State == StateStopping {
				t.Fatalf("a freeze sent a stopping sample: %+v", gs)
			}
		}
	}
}

// A Linux frozen machine's save is kept until it wakes or is destroyed
// (DECISIONS I-1818), however old: a reconcile leaves a day-old one.
func TestReconcileKeepsADayOldLinuxFrozenSave(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	fh.m.SaveRests(context.Background())
	rec := fh.restRecord(gid1)
	rec.DoneAt = fh.m.d.Now().Add(-25 * time.Hour)
	if err := fh.m.restRecords().Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g := fh.guest(gid1); g.State != StateRunning || !fh.m.restSaved(g) {
		t.Fatalf("a day-old Linux save was expired: %s %q", g.State, g.Reason)
	}
}

// ENG-402 (DECISIONS I-2022): two machines stayed paused for eleven
// hours past the freeze line and nothing said why. A paused rest past the
// line now carries the reason in its sample (freeze_held), in the words
// the api shows; none before the line or once frozen; a failed freeze is
// tried again after FreezeRetry, not at every tick.
func TestPausedPastTheLineSaysWhyItIsNotFrozen(t *testing.T) {
	held := func(fh *parkHarness, id string) string { return fh.sampleOf(id).GetFreezeHeld() }

	t.Run("webhook", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		if r := fh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1, Reason: PauseReasonIdle, StayPaused: true})); !r.GetPause().GetPaused() {
			t.Fatalf("pause %+v", r)
		}
		if w := held(fh, gid1); w != "" {
			t.Fatalf("held %q before the freeze line", w)
		}
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		if w := held(fh, gid1); w != HeldWebhook {
			t.Fatalf("held %q, want %q", w, HeldWebhook)
		}
	})

	t.Run("no key", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.freezeOff(true)
		fh.m.d.FreezeLine = time.Hour
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		if w := held(fh, gid1); w != HeldNoKey {
			t.Fatalf("held %q, want %q", w, HeldNoKey)
		}
	})

	t.Run("too large", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.m.cfg.Park.WriteRate = 1 << 20
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		if w := held(fh, gid1); w != HeldTooLarge {
			t.Fatalf("held %q, want %q", w, HeldTooLarge)
		}
	})

	t.Run("no room, then room", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.lvm.PoolFree = fh.lvm.PoolSize * 302 / 1000
		fh.m.SaveRests(context.Background())
		if w := held(fh, gid1); w != HeldNoRoom {
			t.Fatalf("held %q, want %q", w, HeldNoRoom)
		}
		fh.lvm.PoolFree = fh.lvm.PoolSize
		if n := fh.m.SaveRests(context.Background()); n != 1 {
			t.Fatalf("froze %d once there was room", n)
		}
		if w := held(fh, gid1); w != "" {
			t.Fatalf("a frozen machine held %q", w)
		}
	})

	t.Run("failed, tried again later", func(t *testing.T) {
		fh := newFreezeHarness(t)
		now := time.Now()
		fh.m.d.Now = func() time.Time { return now }
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.chc.Fail = map[string]error{"snapshot": errors.New("disk full")}
		fh.m.SaveRests(context.Background())
		if w := held(fh, gid1); w != HeldFailed {
			t.Fatalf("held %q, want %q", w, HeldFailed)
		}
		fh.chc.Fail = nil
		if n := fh.m.SaveRests(context.Background()); n != 0 || fh.freezeCount("failed") != 1 {
			t.Fatalf("froze %d (failed %v) at the next tick, want the retry to wait", n, fh.freezeCount("failed"))
		}
		now = now.Add(FreezeRetry)
		if n := fh.m.SaveRests(context.Background()); n != 1 {
			t.Fatalf("froze %d after FreezeRetry, want 1", n)
		}
	})

	t.Run("a wake clears it", func(t *testing.T) {
		fh := newFreezeHarness(t)
		fh.m.cfg.Park.WriteRate = 1 << 20
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		fh.pauseOK(gid1)
		if w := held(fh, gid1); w != "" {
			t.Fatalf("a new rest held %q from the last one", w)
		}
	})
}

// TestFrozenGuestReconcileSkipsTapShapeRulesAndBurstCap reproduces ENG-456
// (DECISIONS I-2098): a frozen guest has no hypervisor, tap or cgroup, so
// hostd restart reconcile, BurstResetAll, SetBurst and CollectSamples must
// skip live-VM operations on it, emit no warnings, and advertise
// resting_tier="frozen" in GuestResting and Hello.
func TestFrozenGuestReconcileSkipsTapShapeRulesAndBurstCap(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d, want 1", n)
	}

	// Freezing emits GuestResting with resting_tier="frozen" immediately.
	fh.rec.mu.Lock()
	var sawFrozenEvent bool
	for _, ev := range fh.rec.events {
		if r := ev.GetGuestResting(); r != nil && r.GuestId == gid1 && r.Resting && r.RestingTier == TierFrozen {
			sawFrozenEvent = true
		}
	}
	fh.rec.mu.Unlock()
	if !sawFrozenEvent {
		t.Fatal("freeze did not emit GuestResting with resting_tier=frozen")
	}

	// Simulate the production host-03 state after hostd restarts: tap is gone
	// (Shape/AddGuestRules fail), cgroup is gone (SetCgroupCPUMax fails with
	// ENOENT), and nft egress counter is absent.
	g := fh.guest(gid1)
	fh.net.Ops = nil
	fh.net.FailOn["shape"] = errors.New(`tc: exit 1: Cannot find device "` + g.Tap + `"`)
	fh.net.FailOn["rules"] = errors.New(`bridge: exit 255: Cannot find device "` + g.Tap + `"`)
	delete(fh.net.Counters, gid1)

	fh.nextStart("boot-a")
	fh.m.cfg.Burst = true
	fh.m.burst = newBurstState()
	var cgroupCalls []string
	var cgroupMu sync.Mutex
	fh.m.d.SetCgroupCPUMax = func(cg string, milli uint64) error {
		cgroupMu.Lock()
		cgroupCalls = append(cgroupCalls, cg)
		cgroupMu.Unlock()
		return os.ErrNotExist
	}
	fh.m.d.CgroupCPUUsage = func(string) (uint64, error) { return 0, os.ErrNotExist }

	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	fh.m.BurstResetAll(context.Background())
	// SetBurst on a frozen guest persists BurstDenied without writing cpu.max.
	fh.mustOK(&hostdv1.Command{CommandId: "cmd-burst-frozen", Cmd: &hostdv1.Command_SetBurst{SetBurst: &hostdv1.SetBurst{GuestId: gid1, Allowed: false}}})
	if !fh.guest(gid1).BurstDenied {
		t.Fatal("SetBurst on frozen guest did not persist BurstDenied in bbolt")
	}

	// CollectSamples skips missing unit/tap/egress counter and reports frozen.
	samp := fh.sampleOf(gid1)
	if !samp.Resting || samp.RestingTier != TierFrozen {
		t.Fatalf("frozen sample: resting=%v tier=%q", samp.Resting, samp.RestingTier)
	}

	// Hello carries resting_at and resting_tier="frozen" immediately.
	var found *hostdv1.GuestStatus
	for _, gs := range fh.m.Hello().Guests {
		if gs.GuestId == gid1 {
			found = gs
		}
	}
	if found == nil || found.RestingAt == 0 || found.RestingTier != TierFrozen {
		t.Fatalf("Hello for frozen guest: %+v, want resting_at!=0 resting_tier=frozen", found)
	}

	// Assert zero shape/rules/cgroup calls and zero warnings.
	for _, op := range fh.net.Ops {
		if strings.HasPrefix(op, "shape+") || strings.HasPrefix(op, "rules+") {
			t.Fatalf("reconcile ran live network op %q on frozen guest", op)
		}
	}
	cgroupMu.Lock()
	gotCgroups := append([]string(nil), cgroupCalls...)
	cgroupMu.Unlock()
	if len(gotCgroups) != 0 {
		t.Fatalf("burst wrote cpu.max for frozen guest: %v", gotCgroups)
	}
	logs := fh.logs.String()
	for _, bad := range []string{"reconcile_shape", "reconcile_rules", "cpu.max not written", "guest has no egress counter"} {
		if strings.Contains(logs, bad) {
			t.Fatalf("unexpected warning %q in logs:\n%s", bad, logs)
		}
	}
	if !strings.Contains(logs, `"tier":"frozen"`) {
		t.Fatalf("reconcile did not log frozen resting tier:\n%s", logs)
	}

	// Thawing restores tap/rules/cgroup; the next BurstTickOnce enforces the
	// BurstDenied=true permission that arrived while frozen.
	delete(fh.net.FailOn, "shape")
	delete(fh.net.FailOn, "rules")
	var wroteMilli uint64
	fh.m.d.SetCgroupCPUMax = func(cg string, milli uint64) error {
		cgroupMu.Lock()
		wroteMilli = milli
		cgroupCalls = append(cgroupCalls, cg)
		cgroupMu.Unlock()
		return nil
	}
	fh.m.d.CgroupCPUUsage = func(string) (uint64, error) { return 1000, nil }
	fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	fh.m.BurstTickOnce(context.Background())
	wantBase := uint64(Classes[fh.guest(gid1).Class].MilliVCPUs)
	if wroteMilli != wantBase {
		t.Fatalf("after thaw, burst cap = %d, want base %d (from SetBurst received while frozen)", wroteMilli, wantBase)
	}
}

// I-2581: explicit FreezeGuest works on awake guests, bypasses StayPaused on
// paused guests, is idempotent on already-frozen guests, frees physical host
// RAM, refuses cleanly without disturbing awake guests on pre-flight failure,
// and resumes an awake guest if snapshot fails mid-way.
func TestExplicitFreezeCommand(t *testing.T) {
	fh := newFreezeHarness(t)
	if !slices.Contains(fh.m.Features(), FeatureFreeze) {
		t.Fatalf("Features() = %v, want %q", fh.m.Features(), FeatureFreeze)
	}
	freeEmpty := fh.m.FreeMemBytes()
	fh.create(gid1)
	freeOne := fh.m.FreeMemBytes()
	if freeOne >= freeEmpty {
		t.Fatalf("FreeMemBytes did not drop after create: empty=%d one=%d", freeEmpty, freeOne)
	}

	// Pause with StayPaused=true: explicit FreezeGuest must still freeze it.
	fh.pauseOK(gid1)
	g := fh.guest(gid1)
	g.Resting.StayPaused = true
	if err := fh.m.d.State.PutGuest(g); err != nil {
		t.Fatal(err)
	}
	res := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "swap"}))
	if !res.GetFreeze().GetFrozen() || res.GetFreeze().GetAlreadyFrozen() {
		t.Fatalf("first freeze result = %+v, want frozen=true already_frozen=false", res.GetFreeze())
	}
	if !fh.m.restSaved(fh.guest(gid1)) || fh.unitActive(gid1) {
		t.Fatalf("guest not frozen after FreezeGuest: saved=%v unitActive=%v", fh.m.restSaved(fh.guest(gid1)), fh.unitActive(gid1))
	}
	if got := fh.m.FreeMemBytes(); got != freeEmpty {
		t.Fatalf("FreeMemBytes after freeze = %d, want %d (full physical RAM reclaimed)", got, freeEmpty)
	}

	// Second FreezeGuest on an already-frozen guest is idempotent.
	res2 := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "swap"}))
	if !res2.GetFreeze().GetFrozen() || !res2.GetFreeze().GetAlreadyFrozen() {
		t.Fatalf("second freeze did not report already_frozen=true: %+v", res2.GetFreeze())
	}

	// Pre-flight failure (no sealer key): refuses cleanly and leaves awake guest running.
	fh.create(gid2)
	oldSealer := fh.m.d.Park.Sealer
	fh.m.d.Park.Sealer = nil
	ref := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid2, Reason: "swap"}))
	fh.m.d.Park.Sealer = oldSealer
	if ref.GetFreeze().GetFrozen() || ref.GetFreeze().GetWhyNot() != HeldNoKey {
		t.Fatalf("freeze without key: %+v, want frozen=false why_not=%s", ref.GetFreeze(), HeldNoKey)
	}
	if !fh.unitActive(gid2) || fh.guest(gid2).Resting != nil {
		t.Fatalf("awake guest was disturbed by pre-flight refusal: active=%v resting=%+v", fh.unitActive(gid2), fh.guest(gid2).Resting)
	}

	// Pre-snapshot failure (save volume create fails) mid-freeze on an awake
	// guest resumes it back to running cleanly without losing memory.
	fh.img.failOn["create"] = errors.New("simulated volume create failure")
	refSnap := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid2, Reason: "swap"}))
	delete(fh.img.failOn, "create")
	if refSnap.GetFreeze().GetFrozen() {
		t.Fatalf("freeze succeeded despite pre-snapshot volume failure: %+v", refSnap.GetFreeze())
	}
	if !fh.unitActive(gid2) || fh.guest(gid2).Resting != nil || fh.m.restSaved(fh.guest(gid2)) {
		t.Fatalf("awake guest not cleanly resumed after pre-snapshot failure: active=%v resting=%+v saved=%v",
			fh.unitActive(gid2), fh.guest(gid2).Resting, fh.m.restSaved(fh.guest(gid2)))
	}

	// Awake guest freezes cleanly when snapshot succeeds.
	resAwake := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid2, Reason: "swap"}))
	if !resAwake.GetFreeze().GetFrozen() || fh.unitActive(gid2) || !fh.m.restSaved(fh.guest(gid2)) {
		t.Fatalf("awake guest did not freeze cleanly: %+v active=%v saved=%v", resAwake.GetFreeze(), fh.unitActive(gid2), fh.m.restSaved(fh.guest(gid2)))
	}
}

// I-2582: StopGuest with discard_rest_save=true snapshots a frozen machine's
// already-synced disk volume and drops its frz-rst-* save without thawing it.
func TestStopFrozenWithDiscardRestSave(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "swap"}))
	if fh.unitActive(gid1) || !fh.img.has(restImageName(gid1)) {
		t.Fatalf("expected frozen guest with save on disk")
	}

	// Disable sealer key to prove stop+discard never attempts to unwrap/thaw.
	fh.m.d.Park.Sealer = nil
	res := fh.mustOK(cmd(&hostdv1.StopGuest{
		GuestId:         gid1,
		TimeoutS:        1,
		SnapshotFirst:   true,
		DiscardRestSave: true,
	}))
	if res.GetStop().GetBlobPath() == "" {
		t.Fatalf("expected blob_path on StopGuest with SnapshotFirst+DiscardRestSave, got %+v", res.GetStop())
	}
	if g := fh.guest(gid1); g.State != StateStopped || g.Resting != nil {
		t.Fatalf("after discard stop: state=%s resting=%+v", g.State, g.Resting)
	}
	if fh.img.has(restImageName(gid1)) || fh.restRecord(gid1) != nil {
		t.Fatalf("rest save survived DiscardRestSave stop")
	}
}

// I-2582: concurrent thaws on a host with room for 2 active large guests admit
// at most 2, refuse the rest with insufficient_capacity while keeping their
// saves intact, leak no thawing reservations, and allow a refused guest to thaw
// as soon as an active guest freezes.
func TestConcurrentThawAdmissionPreventsOvercommit(t *testing.T) {
	fh := newFreezeHarness(t)
	// 24 GiB total - 4 GiB reserve = 20 GiB usable -> 2 large (8.5 GiB each = 17 GiB) fit; 3rd (25.5 GiB) does not.
	fh.m.cfg.TotalMemBytes = 24 << 30
	fh.m.cfg.HostReserveBytes = 4 << 30
	fh.m.d.MemInfo = func() (uint64, uint64, error) { return 24 << 30, 20 << 30, nil }

	gids := []string{
		"11111111-1111-4111-8111-111111111101",
		"11111111-1111-4111-8111-111111111102",
		"11111111-1111-4111-8111-111111111103",
		"11111111-1111-4111-8111-111111111104",
		"11111111-1111-4111-8111-111111111105",
		"11111111-1111-4111-8111-111111111106",
	}
	for _, id := range gids {
		fh.create(id)
		fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: id, Reason: "swap"}))
	}
	if got := fh.m.FreeMemBytes(); got != 20<<30 {
		t.Fatalf("FreeMemBytes with 6 frozen guests = %d, want %d", got, uint64(20<<30))
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var succeeded, busy []string
	for _, id := range gids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			res := fh.run(&hostdv1.Command{
				CommandId: "wake-concurrent-" + id,
				Cmd:       &hostdv1.Command_WakeGuest{WakeGuest: &hostdv1.WakeGuest{GuestId: id, Reason: "connect"}},
			})
			mu.Lock()
			defer mu.Unlock()
			if res.GetOk() {
				succeeded = append(succeeded, id)
				return
			}
			if res.GetError().GetCode() == CodeInsufficientCapacity {
				busy = append(busy, id)
				return
			}
			t.Errorf("wake %s unexpected error: %+v", id, res.GetError())
		}(id)
	}
	wg.Wait()

	if len(succeeded) != 2 || len(busy) != 4 {
		t.Fatalf("concurrent thaws: succeeded=%d busy=%d, want 2 and 4", len(succeeded), len(busy))
	}
	for _, id := range busy {
		if !fh.m.restSaved(fh.guest(id)) || fh.unitActive(id) {
			t.Fatalf("refused guest %s lost its save or started unit", id)
		}
	}
	fh.m.admitMu.Lock()
	leaked := len(fh.m.thawing)
	fh.m.admitMu.Unlock()
	if leaked != 0 {
		t.Fatalf("leaked %d thawing reservations", leaked)
	}

	// Freezing one active guest frees room for a previously refused guest to thaw.
	fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: succeeded[0], Reason: "swap"}))
	fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: busy[0], Reason: "connect"}))
	if !fh.unitActive(busy[0]) || fh.m.restSaved(fh.guest(busy[0])) {
		t.Fatalf("guest %s did not thaw after neighbor froze", busy[0])
	}
}

// I-2582: when a host is tight on RAM during a thaw, admitThaw auto-freezes the
// oldest eligible paused neighbor (leaving StayPaused neighbors untouched) and
// completes the thaw cleanly.
func TestThawAutoFreezesEligiblePausedNeighbor(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.m.cfg.TotalMemBytes = 24 << 30
	fh.m.cfg.HostReserveBytes = 4 << 30
	fh.m.d.MemInfo = func() (uint64, uint64, error) { return 24 << 30, 20 << 30, nil }

	// Create and freeze gid1 first.
	fh.create(gid1)
	fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "swap"}))

	// Create gid2 (StayPaused, must NOT be evicted) and gidC3 (eligible paused).
	fh.create(gid2)
	fh.create(gidC3)
	fh.pauseOK(gid2)
	fh.pauseOK(gidC3)
	g2 := fh.guest(gid2)
	g2.Resting.StayPaused = true
	if err := fh.m.d.State.PutGuest(g2); err != nil {
		t.Fatal(err)
	}

	// Host now has 2 active paused large guests (17 GiB of 20 GiB usable).
	// Thawing gid1 needs 8.5 GiB -> must auto-freeze gidC3, keep gid2 paused, and thaw gid1.
	res := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	if !res.GetWake().GetWasResting() || !fh.unitActive(gid1) {
		t.Fatalf("gid1 did not thaw after evicting paused neighbor: %+v", res)
	}
	if !fh.m.restSaved(fh.guest(gidC3)) || fh.unitActive(gidC3) {
		t.Fatalf("eligible paused neighbor gidC3 was not auto-frozen")
	}
	if fh.m.restSaved(fh.guest(gid2)) || !fh.unitActive(gid2) {
		t.Fatalf("StayPaused neighbor gid2 was improperly evicted")
	}
}

// I-2582: SweepOrphanRestSaves removes stale frz-rst-* LVs with no matching
// rest record while leaving legitimate frozen guests' saves untouched.
func TestSweepOrphanRestSaves(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "swap"}))
	if err := fh.lvm.CreateVolume(context.Background(), "frz-"+restImageName(gid1), 1<<30); err != nil {
		t.Fatal(err)
	}
	orphan := "frz-" + restImageName(gidC3)
	if err := fh.lvm.CreateVolume(context.Background(), orphan, 1<<30); err != nil {
		t.Fatal(err)
	}

	removed := fh.m.SweepOrphanRestSaves(context.Background())
	if removed != 1 {
		t.Fatalf("SweepOrphanRestSaves removed %d, want 1", removed)
	}
	if !fh.img.has(restImageName(gid1)) {
		t.Fatalf("sweep removed legitimate frozen guest save")
	}
	if !strings.Contains(strings.Join(fh.img.ops, "\n"), "remove "+restImageName(gidC3)) {
		t.Fatalf("sweep did not remove orphan %s: %v", orphan, fh.img.ops)
	}
}

// I-2587: explicit FreezeGuest on an awake ballooned guest runs drop_caches +
// compact_memory + settleBalloon before checking maxFreezeSnapshot, so a
// cache-heavy guest that drains below the write budget succeeds instead of
// falsely refusing with too_large.
func TestExplicitFreezeDrainsBalloonBeforeSizeCheck(t *testing.T) {
	origMax, origMin, origPoll, origStable := BalloonSettleMax, BalloonSettleMin, BalloonSettlePoll, BalloonSettleStable
	BalloonSettleMax = 400 * time.Millisecond
	BalloonSettleMin = 20 * time.Millisecond
	BalloonSettlePoll = 10 * time.Millisecond
	BalloonSettleStable = 20 * time.Millisecond
	defer func() {
		BalloonSettleMax, BalloonSettleMin, BalloonSettlePoll, BalloonSettleStable = origMax, origMin, origPoll, origStable
	}()

	fh := newFreezeHarness(t)
	fh.m.cfg.FreePageReporting = true
	fh.m.cfg.Park.Settle = 0 // enable balloon settle
	// At 100 MB/s write rate, maxFreezeSnapshot (60s) allows up to 6 GB.
	fh.m.cfg.Park.WriteRate = 100_000_000
	ms := &memPollSystemd{
		Systemd: fh.sd,
		series: []uint64{
			10 << 30, // before drop_caches (would exceed 60s @ 100 MB/s!)
			5 << 30,  // poll 1: dropping
			2 << 30,  // poll 2: drained
			2 << 30,  // poll 3: stable
			2 << 30,  // poll 4: stable -> exits early
		},
	}
	fh.m.d.Systemd = ms
	var sawCompact bool
	var mu sync.Mutex
	fh.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if strings.Contains(strings.Join(argv, " "), "compact_memory") {
			mu.Lock()
			sawCompact = true
			mu.Unlock()
		}
		return &guestdv1.ExecResult{ExitCode: 0}
	}
	fh.create(gid1)

	res := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "user"}))
	if !res.GetFreeze().GetFrozen() {
		t.Fatalf("FreezeGuest failed after balloon drain: %+v", res.GetFreeze())
	}
	mu.Lock()
	gotCompact := sawCompact
	mu.Unlock()
	if !gotCompact {
		t.Fatalf("expected explicit FreezeGuest to run compact_memory before settling balloon")
	}
}

// I-2587: on a tight fleet host with room for only one large guest, a thaw
// (admitThaw) waits for an in-flight freeze on the same host to finish
// releasing RAM instead of failing with insufficient_capacity.
func TestTightHostThawWaitsForInFlightFreeze(t *testing.T) {
	fh := newFreezeHarness(t)
	// Usable RAM = 16 GiB - 4 GiB = 12 GiB -> fits only ONE large guest (8.5 GiB).
	fh.m.cfg.TotalMemBytes = 16 << 30
	fh.m.cfg.HostReserveBytes = 4 << 30
	fh.m.d.MemInfo = func() (uint64, uint64, error) { return 16 << 30, 12 << 30, nil }

	fh.create(gid1)
	fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "swap"}))
	fh.create(gid2) // gid2 now occupies the only 8.5 GiB slot

	// Pause gid2's snapshot briefly so gid2 sits in m.freezing while gid1 thaws.
	snapStarted := make(chan string, 1)
	snapRelease := make(chan struct{})
	baseCH := fh.m.d.CH.(parkCH)
	fh.m.d.CH = heldCH{parkCH: baseCH, in: snapStarted, release: snapRelease}

	freezeDone := make(chan *hostdv1.Result, 1)
	go func() {
		freezeDone <- fh.m.Execute(context.Background(), cmd(&hostdv1.FreezeGuest{GuestId: gid2, Reason: "swap"}))
	}()
	<-snapStarted

	// Launch concurrent thaw of gid1 while gid2 is mid-snapshot.
	thawDone := make(chan *hostdv1.Result, 1)
	go func() {
		thawDone <- fh.m.Execute(context.Background(), cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "cli"}))
	}()
	time.Sleep(60 * time.Millisecond)
	close(snapRelease)

	fRes := <-freezeDone
	if !fRes.Ok || !fRes.GetFreeze().GetFrozen() {
		t.Fatalf("gid2 freeze failed: %+v", fRes)
	}
	tRes := <-thawDone
	if !tRes.Ok || !tRes.GetWake().GetWasResting() {
		t.Fatalf("gid1 thaw failed instead of waiting for in-flight freeze: %+v", tRes)
	}
	if !fh.unitActive(gid1) || fh.unitActive(gid2) {
		t.Fatalf("post-swap units: gid1=%v gid2=%v, want true/false", fh.unitActive(gid1), fh.unitActive(gid2))
	}
}

// I-2679: a machine whose nudge hangs holds neither its own thaw nor
// another machine's.
func TestHungNudgeHoldsNoThaw(t *testing.T) {
	fh := newFreezeHarness(t)
	release := make(chan struct{})
	defer close(release)
	hung := make(chan struct{}, 2)
	fh.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if argv[0] == "python3" {
			hung <- struct{}{}
			<-release
		}
		return &guestdv1.ExecResult{}
	}
	for _, id := range []string{gid1, gid2} {
		fh.create(id)
		fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: id, Reason: "user"}))
	}
	for _, id := range []string{gid1, gid2} {
		done := make(chan *hostdv1.Result, 1)
		go func() {
			done <- fh.m.Execute(context.Background(), cmd(&hostdv1.WakeGuest{GuestId: id, Reason: "cli"}))
		}()
		select {
		case r := <-done:
			if !r.Ok {
				t.Fatalf("thaw of %s: %+v", id, r.Error)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the thaw of %s waits for a hung nudge", id)
		}
		<-hung
	}
}
