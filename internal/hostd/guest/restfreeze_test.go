package guest

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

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

// cr-idle P2-2: the thaw makes the park's checks. A hypervisor that
// changed version since the freeze, or a guest volume that changed, loses
// the save and stops the machine rather than restoring old memory.
func TestThawRefusesAStaleSave(t *testing.T) {
	for _, change := range []string{"hypervisor", "volume"} {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		fh.m.SaveRests(context.Background())
		if fh.restRecord(gid1).Fingerprint == "" {
			t.Fatal("no volume fingerprint recorded at the freeze")
		}
		switch change {
		case "hypervisor":
			fh.chc.Ver = "cloud-hypervisor v54.0.0"
		case "volume":
			fh.setFingerprint(gid1, "sb-2")
		}
		if r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); r.GetOk() {
			t.Fatalf("%s changed: the thaw went ahead", change)
		}
		if g := fh.guest(gid1); g.State != StateStopped || g.Reason != ReasonRestSaveLost {
			t.Fatalf("%s changed: %s %q", change, g.State, g.Reason)
		}
	}
}

// cr-idle P2-6 and pass 2 P2-B: only a key Key Vault no longer has (404)
// or has disabled loses the save, at once, with the reason. A 403 or 400
// (often a missing access policy for the host's identity, which an
// operator can fix) and a wrong key file keep the save, and the wake
// says plainly that it waits for its server's key.
func TestThawKeepsOrLosesTheSaveByTheKeyError(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		lost bool
	}{
		{"404", &azcore.ResponseError{StatusCode: 404, ErrorCode: "KeyNotFound"}, true},
		{"403 disabled", &azcore.ResponseError{StatusCode: 403, ErrorCode: "Forbidden", RawResponse: &http.Response{StatusCode: 403, Status: "403 Operation unwrapKey is not allowed on a disabled key"}}, true},
		{"403 access", &azcore.ResponseError{StatusCode: 403, ErrorCode: "Forbidden"}, false},
		{"400", &azcore.ResponseError{StatusCode: 400, ErrorCode: "BadParameter"}, false},
		{"wrong key file", rsa.ErrDecryption, false},
	} {
		t.Run(c.name, func(t *testing.T) { thawWithKeyError(t, c.err, c.lost) })
	}
}

func thawWithKeyError(t *testing.T, keyErr error, lost bool) {
	c := struct {
		name string
		err  error
		lost bool
	}{t.Name(), keyErr, lost}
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
		if c.lost {
			if g.State != StateStopped || g.Reason != ReasonRestSaveLost || fh.img.has(restImageName(gid1)) {
				t.Fatalf("%s: state %s %q, volume left %v; want the save lost", c.name, g.State, g.Reason, fh.img.has(restImageName(gid1)))
			}
			return
		}
		if g.State != StateRunning || !fh.m.restSaved(g) || !fh.img.has(restImageName(gid1)) {
			t.Fatalf("%s: state %s %q, saved %v; want the save kept", c.name, g.State, g.Reason, fh.m.restSaved(g))
		}
		if msg := r.GetError().GetMessage(); !strings.Contains(msg, "waits for its server's key") {
			t.Fatalf("%s: message %q", c.name, msg)
		}
	}
}

// cr-idle P2-3: hostd gone during vm.snapshot. The VM was snapshotted and
// must not be resumed (I-652): at the next start the freeze is finished
// into the still-mounted volume, or, where that cannot be done, the
// machine stops.
func TestSettleFinishesAFreezeCutShort(t *testing.T) {
	for _, mounted := range []bool{true, false} {
		fh := newFreezeHarness(t)
		fh.create(gid1)
		fh.pauseOK(gid1)
		rec := &park.Record{GuestID: gid1, State: restSnapshotting, Class: fh.guest(gid1).Class,
			Closure: fh.guest(gid1).SystemClosure, VolumeBytes: fh.guest(gid1).VolumeBytes, CHVersion: fh.chc.Ver,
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
		if !mounted && (g.State != StateStopped || g.Reason != ReasonFreezeFailed) {
			t.Fatalf("unfinishable freeze: state %s %q", g.State, g.Reason)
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
