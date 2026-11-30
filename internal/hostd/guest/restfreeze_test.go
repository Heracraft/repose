package guest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// newFreezeHarness is a Linux host with the frozen tier on (DECISIONS
// I-1818): the idle pause, a freeze line of an hour, and saves on an
// encrypted volume under the park's key.
func newFreezeHarness(t *testing.T) *parkHarness {
	t.Helper()
	recDir := t.TempDir()
	fh := newParkHarness(t, func(c *ParkConfig) { c.RestRecordDir = recDir })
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
	if argv := strings.Join(fh.unitArgv(gid1), " "); !strings.Contains(argv, "--restore source_url=file://"+fh.m.restDir(gid1)) {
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

// A save whose key does not match its record can never be read: the wake
// removes it and stops the machine, said why, so its next start boots it.
func TestThawOfAnUnreadableSaveStopsTheMachine(t *testing.T) {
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
	g := fh.guest(gid1)
	if g.State != StateStopped || g.Reason != ReasonRestSaveLost || g.Resting != nil {
		t.Fatalf("state %s reason %q resting %v", g.State, g.Reason, g.Resting)
	}
	if fh.img.has(restImageName(gid1)) || fh.restRecord(gid1) != nil {
		t.Fatal("the unreadable save was left behind")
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
