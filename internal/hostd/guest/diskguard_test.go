package guest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// setPoolUsed sets the fake pool to pct percent used of 100 GiB.
func (o *ownedHarness) setPoolUsed(pct uint64) {
	o.lvm.PoolSize = 100 << 30
	o.lvm.PoolFree = (100 - pct) << 30
}

// ENG-395, DECISIONS I-1992: on an owned host one machine filling the
// shared pool took every other machine's disk read-only. The disk guard
// stops the machine whose volume grew while the pool passed 90 percent,
// and only that one; a full pool that nobody is growing stops nobody.
func TestOwnedDiskGuardStopsTheWriter(t *testing.T) {
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	o.createClass(gid2, "large")
	ctx := context.Background()
	t0 := time.Unix(1_800_000_000, 0)
	at := func(d time.Duration) { o.clock.Store(t0.Add(d).UnixNano()); o.m.guardTick(ctx) }
	killed := func(id string) bool { return o.sd.HasOp("kill guest@" + id) }
	writer := o.lvm.Volumes[VolumeName(gid2)]

	// Under the watch mark nothing is read or stopped, however fast a
	// volume grows.
	o.setPoolUsed(50)
	at(0)
	writer.Used += 10 << 30
	at(2 * time.Second)
	// From 80 percent the guard records; at 91 the writer goes.
	o.setPoolUsed(82)
	at(4 * time.Second)
	writer.Used += 4 << 30
	o.setPoolUsed(86)
	at(6 * time.Second)
	if killed(gid1) || killed(gid2) {
		t.Fatal("a guest was stopped under the stop mark")
	}
	writer.Used += 5 << 30
	o.setPoolUsed(91)
	at(8 * time.Second)
	o.waitState(gid2, StateStopped)
	if g := o.guest(gid2); g.Reason != ReasonDiskFull || !killed(gid2) {
		t.Fatalf("writer: reason %q killed %v", g.Reason, killed(gid2))
	}
	if g := o.guest(gid1); g.State != StateRunning || killed(gid1) {
		t.Fatalf("bystander %s, killed %v", g.State, killed(gid1))
	}
	// The pool stays at 91 and nobody grows: nobody else stops.
	for s := 10; s < 60; s += 2 {
		at(time.Duration(s) * time.Second)
	}
	if killed(gid1) {
		t.Fatal("the guard stopped a machine that did not grow")
	}
	if v := o.lvm.Volumes[VolumeName(gid2)]; v == nil {
		t.Fatal("the stopped writer's disk is gone")
	}
}

// A host repose runs keeps I-586: nothing stops a running guest for the
// pool there.
func TestFleetHostHasNoDiskGuard(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	h.lvm.PoolSize, h.lvm.PoolFree = 100<<30, 100<<30
	ctx := context.Background()
	h.m.diskGuardTick(ctx)
	h.lvm.PoolFree = 1 << 30
	h.lvm.Volumes[VolumeName(gid1)].Used += 50 << 30
	h.m.owned.lastDiskLook = time.Time{}
	h.m.diskGuardTick(ctx)
	if h.sd.HasOp("kill guest@"+gid1) || h.guest(gid1).State != StateRunning {
		t.Fatal("the disk guard stopped a guest on a host repose runs")
	}
}

// A pool that ran out of space marks each guest that ran then, once, and
// tells the api; the next boot checks the disk with e2fsck -fp and the
// mark goes (ENG-444's "running e2fsck is recommended" with nothing
// done).
func TestOwnedFullPoolMarksAndChecksTheDisks(t *testing.T) {
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	ctx := context.Background()
	o.setPoolUsed(50)
	o.m.diskGuardTick(ctx)
	if o.guest(gid1).DiskFault {
		t.Fatal("a pool at half marked a guest")
	}
	o.lvm.PoolFree = 0
	o.m.owned.lastDiskLook = time.Time{}
	o.m.diskGuardTick(ctx)
	o.m.owned.lastDiskLook = time.Time{}
	o.m.diskGuardTick(ctx)
	if !o.guest(gid1).DiskFault {
		t.Fatal("a full pool did not mark the running guest")
	}
	if n := countOf(o.rec.warnings(), WarnDiskErrors); n != 1 {
		t.Fatalf("disk_errors sent %d times, want 1: %v", n, o.rec.warnings())
	}
	// An out_of_data pool marks a guest whatever its percent says.
	o.setPoolUsed(50)
	o.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	o.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if !slices.Contains(o.lvm.Fscked, VolumeName(gid1)) {
		t.Fatalf("the start did not check the disk: %v", o.lvm.Fscked)
	}
	if o.guest(gid1).DiskFault {
		t.Fatal("a clean check kept the mark")
	}
	o.lvm.PoolHealth = "out_of_data"
	o.m.owned.lastDiskLook = time.Time{}
	o.m.diskGuardTick(ctx)
	if !o.guest(gid1).DiskFault {
		t.Fatal("an out_of_data pool did not mark the running guest")
	}
	// e2fsck that leaves errors keeps the mark for the next start.
	o.lvm.PoolHealth = ""
	o.lvm.FsckExit = 4
	o.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	o.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if !o.guest(gid1).DiskFault {
		t.Fatal("a check that left errors cleared the mark")
	}
	// A start with no mark checks nothing.
	o.lvm.FsckExit = 0
	o.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	o.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	n := len(o.lvm.Fscked)
	o.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	o.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if len(o.lvm.Fscked) != n {
		t.Fatal("a start with no mark ran e2fsck")
	}
}

func countOf(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

// ENG-395: `repose resize e2e-x-b 1T` was accepted on a 95 GiB pool. On
// an owned host a disk grows to at most 90 percent of the pool; a host
// repose runs keeps its own bound (MaxVolumeBytes and the plan).
func TestOwnedResizeStopsAtThePool(t *testing.T) {
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	o.setPoolUsed(10)
	res := o.mustFail(cmd(&hostdv1.ResizeVolume{GuestId: gid1, NewBytes: 1 << 40}), CodeInsufficientCapacity)
	t.Log(res.Error.Message)
	if o.guest(gid1).VolumeBytes == 1<<40 {
		t.Fatal("the refused resize changed the volume")
	}
	o.mustOK(cmd(&hostdv1.ResizeVolume{GuestId: gid1, NewBytes: 90 << 30}))
	o.mustFail(cmd(&hostdv1.ResizeVolume{GuestId: gid1, NewBytes: 91 << 30}), CodeInsufficientCapacity)

	h := newHarness(t, nil)
	h.create(gid1)
	h.lvm.PoolSize, h.lvm.PoolFree = 100<<30, 90<<30
	h.mustOK(cmd(&hostdv1.ResizeVolume{GuestId: gid1, NewBytes: 1 << 40}))
}

// ENG-395: a destroy's final snapshot on a full pool failed with LVM's
// raw text, three times. A snapshot LVM refuses for the pool's space is
// insufficient_capacity naming the thin pool, which the api's destroy
// reads to go on without it; an owned host refuses one at 95 percent
// before writing into the pool its snapshots share.
func TestSnapshotOnAFullPoolIsCapacity(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1)
	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	h.lvm.FailOn["snapshot"] = errors.New("lvcreate: exit 5: Cannot create new thin volume, free space in thin pool vg-guests/thin reached threshold.")
	res := h.mustFail(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "stop"}), CodeInsufficientCapacity)
	if !strings.Contains(res.Error.Message, "thin pool") {
		t.Fatalf("message %q names no thin pool", res.Error.Message)
	}
	h.lvm.FailOn["snapshot"] = errors.New("lvcreate: exit 5: something else")
	h.mustFail(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "stop"}), CodeInternal)
	delete(h.lvm.FailOn, "snapshot")

	// On an owned host a running guest's snapshot is refused at 95
	// percent: its writes to shared blocks would allocate in the pool.
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	o.setPoolUsed(96)
	before := len(o.lvm.Volumes)
	res = o.mustFail(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual"}), CodeInsufficientCapacity)
	if !strings.Contains(res.Error.Message, "thin pool") || len(o.lvm.Volumes) != before {
		t.Fatalf("owned at 96%%, running: %q, volumes %d then %d", res.Error.Message, before, len(o.lvm.Volumes))
	}
	o.setPoolUsed(50)
	o.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "manual"}))
}

// The review's second pass (P1-3): a destroy's final snapshot is of a
// stopped volume, which costs the pool nothing until the volume is
// written, and a destroy removes it next. hostd takes it at 96 percent;
// only LVM's own refusal skips it.
func TestStoppedGuestSnapshotsOnAFullOwnedPool(t *testing.T) {
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	o.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	o.setPoolUsed(96)
	o.mustOK(cmd(&hostdv1.Snapshot{GuestId: gid1, Reason: "stop"}))
}

// The review's second pass (P1-1): a pool that sits past the mark and
// does not grow stops nobody, however much one machine's own volume moves
// (a machine rewriting what it deleted takes no new space). The guard
// stops only while the pool itself grows.
func TestStillPoolStopsNobody(t *testing.T) {
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	o.createClass(gid2, "large")
	ctx := context.Background()
	t0 := time.Unix(1_800_000_000, 0)
	at := func(d time.Duration) { o.clock.Store(t0.Add(d).UnixNano()); o.m.guardTick(ctx) }
	o.setPoolUsed(91)
	busy := o.lvm.Volumes[VolumeName(gid1)]
	for s := 0; s <= 40; s += 2 {
		busy.Used += 200 << 20
		at(time.Duration(s) * time.Second)
	}
	if o.sd.HasOp("kill guest@"+gid1) || o.sd.HasOp("kill guest@"+gid2) {
		t.Fatal("a pool that did not grow stopped a machine")
	}
}

// The review's second pass (P1-2): a machine whose writes land under a
// shared snapshot grows the pool and not its own volume. The guard names
// it by the bytes its cgroup wrote, and with no write counts it stops
// nobody rather than a bystander. Each look reads every volume in one
// lvs.
func TestPoolGrowthUnderSnapshotsGoesByWrites(t *testing.T) {
	o := newOwnedHarness(t)
	o.createClass(gid1, "large")
	o.createClass(gid2, "large")
	ctx := context.Background()
	t0 := time.Unix(1_800_000_000, 0)
	at := func(d time.Duration) { o.clock.Store(t0.Add(d).UnixNano()); o.m.guardTick(ctx) }
	killed := func(id string) bool { return o.sd.HasOp("kill guest@" + id) }

	// No write counts: the pool grows, no volume does, nobody stops.
	o.setPoolUsed(85)
	stats := o.lvm.StatsCalls
	at(0)
	o.setPoolUsed(92)
	at(2 * time.Second)
	if killed(gid1) || killed(gid2) {
		t.Fatal("growth nobody could be named for stopped a machine")
	}
	if o.lvm.StatsCalls != stats || o.lvm.UsageCalls < 2 {
		t.Fatalf("the guard read volumes with %d lvs per guest and %d for the group", o.lvm.StatsCalls-stats, o.lvm.UsageCalls)
	}

	written := map[string]uint64{gid1: 0, gid2: 0}
	o.m.d.CgroupIOWritten = func(cg string) (uint64, error) {
		for id, b := range written {
			if strings.Contains(cg, "guest@"+id) {
				return b, nil
			}
		}
		return 0, errors.New("no cgroup")
	}
	o.setPoolUsed(86)
	at(40 * time.Second)
	written[gid1] += 10 << 20
	written[gid2] += 6 << 30
	o.setPoolUsed(92)
	at(42 * time.Second)
	o.waitState(gid2, StateStopped)
	if g := o.guest(gid2); g.Reason != ReasonDiskFull {
		t.Fatalf("writer: reason %q", g.Reason)
	}
	if killed(gid1) {
		t.Fatal("the bystander was stopped")
	}
}

// The review's second pass: the e2fsck a start runs on a marked disk is
// bounded. One that runs out boots the machine with its mark kept, and
// the api hears disk_errors again, saying the check timed out, once the
// machine has run long enough for the start's own result to have landed.
func TestDiskCheckIsBounded(t *testing.T) {
	o := newOwnedHarnessWith(t, func(c *Config) { c.FsckTimeout = 50 * time.Millisecond })
	o.createClass(gid1, "large")
	ctx := context.Background()
	t0 := time.Unix(1_800_000_000, 0)
	o.clock.Store(t0.UnixNano())
	o.setPoolUsed(50)
	o.lvm.PoolHealth = "out_of_data"
	o.m.diskGuardTick(ctx)
	o.lvm.PoolHealth = ""
	o.lvm.FsckBlocks = true
	o.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	o.mustOK(cmd(&hostdv1.StartGuest{GuestId: gid1}))
	if g := o.guest(gid1); !g.DiskFault || g.State != StateRunning {
		t.Fatalf("after a check that ran out: fault %v, state %s", g.DiskFault, g.State)
	}
	before := countOf(o.rec.warnings(), WarnDiskErrors)
	o.clock.Store(t0.Add(OwnedDiskRetellAfter + 3*time.Second).UnixNano())
	o.m.diskGuardTick(ctx)
	if n := countOf(o.rec.warnings(), WarnDiskErrors); n != before+1 {
		t.Fatalf("disk_errors %d then %d, want one more", before, n)
	}
	o.clock.Store(t0.Add(OwnedDiskRetellAfter + 9*time.Second).UnixNano())
	o.m.diskGuardTick(ctx)
	if n := countOf(o.rec.warnings(), WarnDiskErrors); n != before+1 {
		t.Fatalf("the api was told %d times", n-before)
	}
}
