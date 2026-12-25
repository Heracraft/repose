package guest

import (
	"context"
	"strings"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// readOnly is what a server of the account's own runs with until it makes
// saves itself: the park off, the key there.
func (fh *parkHarness) readOnly() {
	fh.freezeOff(false)
	fh.cfg.Park.Enabled = false
	fh.m.d.Park.ReadOnly = true
}

// A hostd that makes no saves finds the ones a newer hostd left when it is
// rolled back to (DECISIONS I-2721): it thaws the frozen machine and
// restores the parked one, and freezes and parks nothing.
func TestAReadOnlyHostBringsBackWhatANewerOneSaved(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.create(gid2)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d", n)
	}
	for _, r := range fh.m.ParkAll(context.Background(), ParkShutdown) {
		if r.GuestID == gid2 && r.Outcome != "parked" {
			t.Fatalf("park: %+v", r)
		}
	}
	fh.readOnly()
	fh.nextStart("boot-b")
	if res := fh.m.UnparkAll(context.Background()); !fh.unitActive(gid2) {
		t.Fatalf("the parked machine was not restored: %+v", res)
	}
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fh.m.canFreeze() {
		t.Fatal("it says it can freeze")
	}
	if r := fh.run(cmd(&hostdv1.FreezeGuest{GuestId: gid2, Reason: "user"})); r.GetOk() && r.GetFreeze().GetFrozen() {
		t.Fatalf("it froze: %+v", r)
	}
	if got := fh.m.ParkAll(context.Background(), ParkShutdown); len(got) != 0 {
		t.Fatalf("it parked: %+v", got)
	}
	if r := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); !r.GetWake().GetWasResting() || !fh.unitActive(gid1) {
		t.Fatalf("thaw: %+v", r)
	}
}

// A thaw on a server of the account's own needs the memory the machine had,
// and leaves the save alone when it is not there (DECISIONS I-2721).
func TestAThawOnAnOwnedHostNeedsTheMemoryTheMachineHad(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d", n)
	}
	rec := fh.restRecord(gid1)
	rec.MemoryBytes = 3 << 30
	if err := fh.m.restRecords().Put(rec); err != nil {
		t.Fatal(err)
	}
	fh.readOnly()
	fh.m.cfg.Owned, fh.m.cfg.HostReserveBytes = true, OwnedReserveBytes
	free := uint64(3 << 30)
	fh.m.d.MemInfo = func() (uint64, uint64, error) { return 16 << 30, free, nil }
	r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	if r.GetOk() || !strings.Contains(r.GetError().GetMessage(), "not enough free memory") || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatalf("a wake with 3 GB free for a machine that had 3 GB: %+v", r)
	}
	free = 4 << 30
	fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
}
