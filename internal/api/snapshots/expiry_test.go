package snapshots_test

import (
	"context"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/blob"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

func project(t *testing.T, pool *db.Pool, destroyed bool) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	uid := store.NewID()
	pid := store.NewID()
	if _, err := pool.Exec(ctx, "insert into users (id, handle) values ($1, $2)", uid, "u"+uid.String()[24:]); err != nil {
		t.Fatal(err)
	}
	var d *time.Time
	st := "running"
	if destroyed {
		now := time.Now()
		d = &now
		st = "destroyed"
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes, destroyed_at) values ($1, $2, $3, $3, 'large', $4, 1, $5)", pid, uid, "p"+pid.String()[24:], st, d); err != nil {
		t.Fatal(err)
	}
	return pid
}

func snap(t *testing.T, pool *db.Pool, b *blob.Fake, pid uuid.UUID, age time.Duration, expires *time.Time) uuid.UUID {
	t.Helper()
	id := store.NewID()
	path := pid.String() + "/" + id.String() + ".img.zst"
	if _, err := pool.Exec(context.Background(), "insert into snapshots (id, project_id, blob_path, bytes, reason, taken_at, expires_at) values ($1, $2, $3, 1, 'scheduled', $4, $5)", id, pid, path, time.Now().Add(-age), expires); err != nil {
		t.Fatal(err)
	}
	b.Put(path, 1)
	return id
}

func TestExpiryRules(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	live := project(t, pool, false)
	old1 := snap(t, pool, b, live, 10*24*time.Hour, nil)
	old2 := snap(t, pool, b, live, 8*24*time.Hour, nil)
	fresh := snap(t, pool, b, live, 2*24*time.Hour, nil)
	// A long-stopped project keeps its only, old snapshot forever.
	lonely := project(t, pool, false)
	keep := snap(t, pool, b, lonely, 90*24*time.Hour, nil)
	// A destroyed project's snapshot goes at expires_at.
	gone := project(t, pool, true)
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(20 * 24 * time.Hour)
	expired := snap(t, pool, b, gone, 40*24*time.Hour, &past)
	notYet := snap(t, pool, b, gone, 40*24*time.Hour, &future)
	// A snapshot under a running restore is never touched.
	restoring := project(t, pool, false)
	held := snap(t, pool, b, restoring, 30*24*time.Hour, nil)
	_ = snap(t, pool, b, restoring, time.Hour, nil)
	opID := store.NewID()
	if _, err := pool.Exec(ctx, "insert into ops (id, project_id, kind, state, params) values ($1, $2, 'restore', 'running', '{}')", opID, restoring); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update snapshots set restoring_op_id = $2 where id = $1", held, opID); err != nil {
		t.Fatal(err)
	}
	deleted, err := e.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]bool{old1: true, old2: true, expired: true}
	if len(deleted) != len(want) {
		t.Fatalf("deleted %v", deleted)
	}
	for _, d := range deleted {
		if !want[d] {
			t.Fatalf("deleted %s which should stay", d)
		}
	}
	for _, id := range []uuid.UUID{fresh, keep, notYet, held} {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt != nil || !b.Exists(s.BlobPath) {
			t.Fatalf("snapshot %s should survive", id)
		}
	}
	for _, id := range []uuid.UUID{old1, old2, expired} {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt == nil || b.Exists(s.BlobPath) {
			t.Fatalf("snapshot %s should be gone", id)
		}
	}
	// Blob failure leaves the row undeleted for the next run.
	late := snap(t, pool, b, live, 9*24*time.Hour, nil)
	b.Fail = blob.ErrDown
	if _, err := e.Once(ctx); err == nil {
		t.Fatal("expected a blob error")
	}
	s, _ := store.GetSnapshot(ctx, pool, late)
	if s.DeletedAt != nil {
		t.Fatal("row marked deleted although the blob delete failed")
	}
	b.Fail = nil
	if d, err := e.Once(ctx); err != nil || len(d) != 1 || d[0] != late {
		t.Fatalf("retry: %v %v", d, err)
	}
	e.UpdateAgeGauge(ctx)
}

// One blob the store refuses (production 2026-09-21: 403 on the first
// delete) must not stop the sweep: the rest are deleted in the same run,
// the refused row stays for the next one, and the run reports the failure
// (I-130).
func TestExpiryContinuesPastOneFailedBlob(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	live := project(t, pool, false)
	stuck := snap(t, pool, b, live, 10*24*time.Hour, nil)
	old := snap(t, pool, b, live, 8*24*time.Hour, nil)
	_ = snap(t, pool, b, live, time.Hour, nil)
	s, _ := store.GetSnapshot(ctx, pool, stuck)
	b.FailPaths = map[string]error{s.BlobPath: blob.ErrDown}

	deleted, err := e.Once(ctx)
	if err == nil {
		t.Fatal("a refused blob must make the run report failure")
	}
	if len(deleted) != 1 || deleted[0] != old {
		t.Fatalf("the other expired snapshot should have gone in the same run: %v", deleted)
	}
	if s, _ := store.GetSnapshot(ctx, pool, stuck); s.DeletedAt != nil || !b.Exists(s.BlobPath) {
		t.Fatal("refused row marked deleted or blob gone")
	}
	if s, _ := store.GetSnapshot(ctx, pool, old); s.DeletedAt == nil || b.Exists(s.BlobPath) {
		t.Fatal("the deletable snapshot survived")
	}

	b.FailPaths = nil
	if d, err := e.Once(ctx); err != nil || len(d) != 1 || d[0] != stuck {
		t.Fatalf("retry: %v %v", d, err)
	}
}

// A fork's own snapshot (reason fork, I-703) goes at its expires_at even
// on a live project and even when it is the newest, and it never counts
// as the newest: the project's last other snapshot stays.
func TestForkSnapshotExpires(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	live := project(t, pool, false)
	last := snap(t, pool, b, live, 30*24*time.Hour, nil) // the project's only other snapshot, old
	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Hour)
	forkGone := snap(t, pool, b, live, 25*time.Hour, &past)
	forkKept := snap(t, pool, b, live, time.Hour, &future)
	if _, err := pool.Exec(ctx, "update snapshots set reason = 'fork' where id = any($1)", []uuid.UUID{forkGone, forkKept}); err != nil {
		t.Fatal(err)
	}
	deleted, err := e.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != forkGone {
		t.Fatalf("deleted %v, want only the expired fork snapshot %s", deleted, forkGone)
	}
	for _, id := range []uuid.UUID{last, forkKept} {
		if s, _ := store.GetSnapshot(ctx, pool, id); s.DeletedAt != nil {
			t.Fatalf("snapshot %s should survive", id)
		}
	}
}

// A live project on a local-only owned host keeps at most two snapshots
// (MaxPerProject = 2, I-2590, preserved by I-3047 so local host disks do not
// grow). Repeated stops or manual snapshots inside Retention retire behind the
// newest two, while a project at or below the cap loses none.
func TestLiveProjectKeepsAtMostTwoSnapshots(t *testing.T) {
	if snapshots.MaxPerProject != 2 {
		t.Fatalf("MaxPerProject = %d, want 2", snapshots.MaxPerProject)
	}
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	hd := &hostDeletes{away: map[uuid.UUID]bool{}, sent: map[uuid.UUID][]string{}}
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	e.Hosts = hd
	ownedProject := func() (uuid.UUID, uuid.UUID) {
		pid := project(t, pool, false)
		var owner uuid.UUID
		if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", pid).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		hid := store.NewID()
		if _, err := pool.Exec(ctx, "insert into hosts (id, name, state, owner_account_id) values ($1, $2, 'ready', $3)", hid, "own-"+hid.String()[24:], owner); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "update projects set host_id = $2 where id = $1", pid, hid); err != nil {
			t.Fatal(err)
		}
		return pid, hid
	}
	ownSnap := func(pid, hid uuid.UUID, age time.Duration) uuid.UUID {
		id := snap(t, pool, b, pid, age, nil)
		if _, err := pool.Exec(ctx, "update snapshots set host_id = $2 where id = $1", id, hid); err != nil {
			t.Fatal(err)
		}
		return id
	}
	busy, busyHost := ownedProject()
	// Twenty stops inside one day, oldest first by age.
	var ids []uuid.UUID
	for i := 20; i >= 1; i-- {
		ids = append(ids, ownSnap(busy, busyHost, time.Duration(i)*time.Hour))
	}
	// Three snapshots inside one day: one past the cap, so only the oldest goes.
	overByOne, overHost := ownedProject()
	var threeIDs []uuid.UUID
	for i := 3; i >= 1; i-- {
		threeIDs = append(threeIDs, ownSnap(overByOne, overHost, time.Duration(i)*time.Hour))
	}
	// A project at the cap (two snapshots) loses none of them.
	calm, calmHost := ownedProject()
	var calmIDs []uuid.UUID
	for i := snapshots.MaxPerProject; i >= 1; i-- {
		calmIDs = append(calmIDs, ownSnap(calm, calmHost, time.Duration(i)*time.Hour))
	}
	if _, err := e.Once(ctx); err != nil {
		t.Fatal(err)
	}
	// The newest two of the twenty survive; the eighteen behind them go.
	newest := ids[len(ids)-snapshots.MaxPerProject:]
	older := ids[:len(ids)-snapshots.MaxPerProject]
	for _, id := range newest {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt != nil {
			t.Fatalf("snapshot %s is within the newest %d and should survive", id, snapshots.MaxPerProject)
		}
	}
	for _, id := range older {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt == nil {
			t.Fatalf("snapshot %s is past the cap and should be gone", id)
		}
	}
	if len(hd.sent[busyHost]) != len(older) {
		t.Fatalf("sent %d host deletes for busyHost, want %d", len(hd.sent[busyHost]), len(older))
	}
	if s, _ := store.GetSnapshot(ctx, pool, threeIDs[0]); s.DeletedAt == nil {
		t.Fatalf("oldest of three snapshots %s should be gone", threeIDs[0])
	}
	for _, id := range threeIDs[1:] {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt != nil {
			t.Fatalf("snapshot %s is within the newest %d of three and should survive", id, snapshots.MaxPerProject)
		}
	}
	for _, id := range calmIDs {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt != nil {
			t.Fatalf("snapshot %s is within the cap of %d and should survive", id, snapshots.MaxPerProject)
		}
	}
	// The sweep is idempotent: a second run has nothing left to take.
	if d, err := e.Once(ctx); err != nil || len(d) != 0 {
		t.Fatalf("second run: %v %v", d, err)
	}
}

// TestTieredSevenDayRetentionOffSiteAndPackGC verifies DECISIONS I-3047
// (amending I-2590): an off-site fleet project keeps up to 6 snapshots within
// the last 24h (retiring the 7th+), keeps 1 newest snapshot per UTC calendar
// day across days 2..7 (retiring same-day duplicates), keeps its single newest
// snapshot past 7 days, and SweepPacks reaps unreferenced packs cleanly.
func TestTieredSevenDayRetentionOffSiteAndPackGC(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	now := time.Date(2027, 1, 10, 18, 0, 0, 0, time.UTC)
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	e.Now = func() time.Time { return now }

	snapAt := func(pid uuid.UUID, takenAt time.Time) uuid.UUID {
		t.Helper()
		id := store.NewID()
		path := pid.String() + "/" + id.String() + ".img.zst"
		if _, err := pool.Exec(ctx, "insert into snapshots (id, project_id, blob_path, bytes, reason, taken_at) values ($1, $2, $3, 1, 'scheduled', $4)", id, pid, path, takenAt); err != nil {
			t.Fatal(err)
		}
		b.Put(path, 1)
		return id
	}
	packAt := func(pid uuid.UUID, createdAt time.Time) (uuid.UUID, string) {
		t.Helper()
		id := store.NewID()
		path := pid.String() + "/packs/" + id.String() + ".pack"
		if _, err := pool.Exec(ctx, "insert into snapshot_packs (id, project_id, blob_path, bytes, sha256, created_at) values ($1, $2, $3, 65536, 'deadbeef', $4)", id, pid, path, createdAt); err != nil {
			t.Fatal(err)
		}
		b.Put(path, 65536)
		return id, path
	}

	fleet := project(t, pool, false)
	var wantKeep, wantRetire []uuid.UUID

	// Last 24h: 8 snapshots -> newest 6 survive, oldest 2 retire.
	recentHours := []int{22, 19, 16, 13, 10, 7, 4, 1}
	var recentIDs []uuid.UUID
	for _, hAgo := range recentHours {
		recentIDs = append(recentIDs, snapAt(fleet, now.Add(-time.Duration(hAgo)*time.Hour)))
	}
	wantRetire = append(wantRetire, recentIDs[0], recentIDs[1])
	wantKeep = append(wantKeep, recentIDs[2:]...)

	// Days 2..6 (UTC Jan 8, 7, 6, 5, 4): 3 snapshots each day -> only 21:00 UTC survives.
	for dayOffset := 2; dayOffset <= 6; dayOffset++ {
		day := time.Date(2027, 1, 10-dayOffset, 0, 0, 0, 0, time.UTC)
		s1 := snapAt(fleet, day.Add(3*time.Hour))
		s2 := snapAt(fleet, day.Add(11*time.Hour))
		s3 := snapAt(fleet, day.Add(21*time.Hour))
		wantRetire = append(wantRetire, s1, s2)
		wantKeep = append(wantKeep, s3)
	}

	// Older than 7 days (Jan 2): retires because newer snapshots exist.
	tooOld := snapAt(fleet, now.Add(-8*24*time.Hour))
	wantRetire = append(wantRetire, tooOld)

	// Pack GC: unreferenced pack on a retired snapshot goes; shared pack survives.
	retiredPack, retiredPackPath := packAt(fleet, now.Add(-20*time.Hour))
	sharedPack, sharedPackPath := packAt(fleet, now.Add(-20*time.Hour))
	linkPack(t, pool, recentIDs[0], retiredPack) // retired (7th/8th in 24h)
	linkPack(t, pool, recentIDs[0], sharedPack)  // retired
	linkPack(t, pool, recentIDs[7], sharedPack)  // kept (newest)

	// Separate fleet project with a single 30-day-old snapshot keeps it past 7d.
	quietFleet := project(t, pool, false)
	onlyOld := snapAt(quietFleet, now.Add(-30*24*time.Hour))
	wantKeep = append(wantKeep, onlyOld)

	deleted, err := e.Once(ctx)
	if err != nil {
		t.Fatalf("Once: %v", err)
	}
	if len(deleted) != len(wantRetire) {
		t.Fatalf("deleted %d snapshots (%v), want %d (%v)", len(deleted), deleted, len(wantRetire), wantRetire)
	}
	for _, id := range wantKeep {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt != nil || !b.Exists(s.BlobPath) {
			t.Fatalf("snapshot %s (taken %s) should survive", id, s.TakenAt)
		}
	}
	for _, id := range wantRetire {
		s, _ := store.GetSnapshot(ctx, pool, id)
		if s.DeletedAt == nil || b.Exists(s.BlobPath) {
			t.Fatalf("snapshot %s (taken %s) should be retired", id, s.TakenAt)
		}
	}
	if packDeletedAt(t, pool, retiredPack) == nil || b.Exists(retiredPackPath) {
		t.Fatal("pack referenced only by retired snapshot should have been swept")
	}
	if packDeletedAt(t, pool, sharedPack) != nil || !b.Exists(sharedPackPath) {
		t.Fatal("pack still referenced by surviving snapshot must not be swept")
	}
	// Idempotent second run.
	if d, err := e.Once(ctx); err != nil || len(d) != 0 {
		t.Fatalf("second run deleted %v (%v), want 0", d, err)
	}
}

// A fork's snapshot does not count toward MaxPerProject and is not retired
// by the cap: it expires on its own expires_at (I-703, I-900, I-2590).
func TestForkSnapshotDoesNotCountTowardCap(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	pid := project(t, pool, false)
	for i := snapshots.MaxPerProject; i >= 1; i-- {
		snap(t, pool, b, pid, time.Duration(i)*time.Hour, nil)
	}
	future := time.Now().Add(20 * 24 * time.Hour)
	forkSnap := snap(t, pool, b, pid, 30*time.Hour, &future)
	if _, err := pool.Exec(ctx, "update snapshots set reason = 'fork' where id = $1", forkSnap); err != nil {
		t.Fatal(err)
	}
	if d, err := e.Once(ctx); err != nil || len(d) != 0 {
		t.Fatalf("%d regular snapshots and a fork snapshot: deleted %v (%v)", snapshots.MaxPerProject, d, err)
	}
	s, _ := store.GetSnapshot(ctx, pool, forkSnap)
	if s.DeletedAt != nil || !b.Exists(s.BlobPath) {
		t.Fatal("the fork's snapshot was retired by the count cap")
	}
}

// TestSnapshotAgeCountsFromTheLaterOfSnapshotAndStart (I-1244): a project
// that sat stopped for days and started an hour ago is an hour stale,
// not days; a running project with no snapshot counts from its start;
// and the gauge is the worst case over running projects. Probe: with the
// old query (min of the newest snapshot alone) the first check reads
// about 4 days, and the second reads 0 because a project with no
// snapshot was not counted.
func TestSnapshotAgeCountsFromTheLaterOfSnapshotAndStart(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	m := metrics.New(prometheus.NewRegistry())
	e := snapshots.New(pool, b, m, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	restarted := project(t, pool, false)
	snap(t, pool, b, restarted, 4*24*time.Hour, nil) // the stop's snapshot, four days ago
	if _, err := pool.Exec(ctx, "update projects set started_at = now() - interval '1 hour' where id = $1", restarted); err != nil {
		t.Fatal(err)
	}
	e.UpdateAgeGauge(ctx)
	if got := testutil.ToFloat64(m.SnapshotAgeSeconds); got < 3500 || got > 3700 {
		t.Fatalf("age after a restart = %.0fs, want about an hour", got)
	}
	// Never snapshotted, running for two hours: the worst case now.
	fresh := project(t, pool, false)
	if _, err := pool.Exec(ctx, "update projects set started_at = now() - interval '2 hours' where id = $1", fresh); err != nil {
		t.Fatal(err)
	}
	e.UpdateAgeGauge(ctx)
	if got := testutil.ToFloat64(m.SnapshotAgeSeconds); got < 7100 || got > 7300 {
		t.Fatalf("age with an unsnapshotted project = %.0fs, want about two hours", got)
	}
	// A snapshot newer than the start counts from the snapshot.
	snap(t, pool, b, fresh, 10*time.Minute, nil)
	e.UpdateAgeGauge(ctx)
	if got := testutil.ToFloat64(m.SnapshotAgeSeconds); got < 3500 || got > 3700 {
		t.Fatalf("age once the fresh project is snapshotted = %.0fs, want the restarted project's hour", got)
	}
}

// hostDeletes records the deletes the expiry sends to hosts.
type hostDeletes struct {
	away map[uuid.UUID]bool
	sent map[uuid.UUID][]string
}

func (h *hostDeletes) DeleteOnHost(_ context.Context, host uuid.UUID, path string) error {
	if h.away[host] {
		return snapshots.ErrHostAway
	}
	h.sent[host] = append(h.sent[host], path)
	return nil
}

// An owned host's snapshot lives on that host's disk (I-1372), so its
// expiry is a DeleteSnapshot to that host, not a Blob delete (I-1636). A
// host that is away keeps the row for the next run without failing this
// one; a host that was removed took the file with it.
func TestOwnedHostSnapshotsExpireOnTheirHost(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	hd := &hostDeletes{away: map[uuid.UUID]bool{}, sent: map[uuid.UUID][]string{}}
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	e.Hosts = hd
	live := project(t, pool, false)
	var owner uuid.UUID
	if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", live).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	mac, away, fleet := store.NewID(), store.NewID(), store.NewID()
	for _, h := range []struct {
		id    uuid.UUID
		owner *uuid.UUID
	}{{mac, &owner}, {away, &owner}, {fleet, nil}} {
		if _, err := pool.Exec(ctx, "insert into hosts (id, name, state, owner_account_id) values ($1, $2, 'ready', $3)", h.id, "h"+h.id.String()[24:], h.owner); err != nil {
			t.Fatal(err)
		}
	}
	hd.away[away] = true
	onHost := func(age time.Duration, host uuid.UUID) uuid.UUID {
		id := snap(t, pool, b, live, age, nil)
		if _, err := pool.Exec(ctx, "update snapshots set host_id = $2 where id = $1", id, host); err != nil {
			t.Fatal(err)
		}
		return id
	}
	onMac := onHost(10*24*time.Hour, mac)
	onAway := onHost(9*24*time.Hour, away)
	onFleet := onHost(8*24*time.Hour, fleet)
	_ = onHost(time.Hour, mac) // the newest stays
	macPath, _ := store.GetSnapshot(ctx, pool, onMac)

	deleted, err := e.Once(ctx)
	if err != nil {
		t.Fatalf("a host that is away must not fail the run: %v", err)
	}
	if len(deleted) != 2 || !slices.Contains(deleted, onMac) || !slices.Contains(deleted, onFleet) {
		t.Fatalf("deleted %v, want the mac's and the fleet's", deleted)
	}
	if got := hd.sent[mac]; len(got) != 1 || got[0] != macPath.BlobPath {
		t.Fatalf("sent to the mac %v", got)
	}
	if !b.Exists(macPath.BlobPath) {
		t.Fatal("an owned host's snapshot was deleted through Blob")
	}
	if s, _ := store.GetSnapshot(ctx, pool, onFleet); b.Exists(s.BlobPath) {
		t.Fatal("the fleet's snapshot was not deleted through Blob")
	}
	if s, _ := store.GetSnapshot(ctx, pool, onAway); s.DeletedAt != nil || len(hd.sent[away]) != 0 {
		t.Fatal("the away host's row was marked deleted")
	}
	hd.away[away] = false
	if d, err := e.Once(ctx); err != nil || len(d) != 1 || d[0] != onAway {
		t.Fatalf("back: %v %v", d, err)
	}
}

// TestGoneWithHostRowsLeaveAfterAWeek is ENG-439: a snapshot that went
// with its removed host (I-1542) stayed in `ls --destroyed` and
// `snapshots list` up to 30 days, and for good as a live project's
// newest. It goes a Retention after its project's destroy (after it was
// taken, for a live project), and nothing is sent to Blob for it: its
// file was on the host's disk.
func TestGoneWithHostRowsLeaveAfterAWeek(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	gone := func(id uuid.UUID) {
		t.Helper()
		if _, err := pool.Exec(ctx, "update snapshots set gone_with_host = 'review-mac' where id = $1", id); err != nil {
			t.Fatal(err)
		}
	}
	destroyedAgo := func(pid uuid.UUID, d time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, "update projects set destroyed_at = $2 where id = $1", pid, time.Now().Add(-d)); err != nil {
			t.Fatal(err)
		}
	}
	in30 := time.Now().Add(30 * 24 * time.Hour)
	// Destroyed 8 days ago: its final snapshot had 30 days, and is gone.
	old := project(t, pool, true)
	destroyedAgo(old, 8*24*time.Hour)
	oldSnap := snap(t, pool, b, old, 9*24*time.Hour, &in30)
	gone(oldSnap)
	// Destroyed yesterday: listed, so the reader learns what happened.
	recent := project(t, pool, true)
	destroyedAgo(recent, 24*time.Hour)
	recentSnap := snap(t, pool, b, recent, 2*24*time.Hour, &in30)
	gone(recentSnap)
	// A live project's newest snapshot, taken 10 days ago, went with its
	// host: no newer one ever takes its place.
	live := project(t, pool, false)
	liveSnap := snap(t, pool, b, live, 10*24*time.Hour, nil)
	gone(liveSnap)
	// The blob paths of gone rows exist in the fake only to prove the
	// sweep never asks Blob about them.
	b.Fail = blob.ErrDown

	deleted, err := e.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 2 || !slices.Contains(deleted, oldSnap) || !slices.Contains(deleted, liveSnap) {
		t.Fatalf("deleted %v, want the week-old destroy's and the live project's", deleted)
	}
	if s, _ := store.GetSnapshot(ctx, pool, recentSnap); s.DeletedAt != nil {
		t.Fatal("the row of yesterday's destroy went")
	}
}

func insertPack(t *testing.T, pool *db.Pool, b *blob.Fake, pid uuid.UUID, age time.Duration) (uuid.UUID, string) {
	t.Helper()
	id := store.NewID()
	path := pid.String() + "/packs/" + id.String() + ".pack"
	if _, err := pool.Exec(context.Background(), "insert into snapshot_packs (id, project_id, blob_path, bytes, sha256, created_at) values ($1, $2, $3, 65536, 'deadbeef', $4)", id, pid, path, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
	b.Put(path, 65536)
	return id, path
}

func linkPack(t *testing.T, pool *db.Pool, snapID, packID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "insert into snapshot_pack_refs (snapshot_id, pack_id) values ($1, $2)", snapID, packID); err != nil {
		t.Fatal(err)
	}
}

func packDeletedAt(t *testing.T, pool *db.Pool, packID uuid.UUID) *time.Time {
	t.Helper()
	var d *time.Time
	if err := pool.QueryRow(context.Background(), "select deleted_at from snapshot_packs where id = $1", packID).Scan(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSweepPacksRefCountingRestoreProtectionAndOrphanGrace(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	b := blob.New()
	now := time.Now()
	e := snapshots.New(pool, b, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	e.Now = func() time.Time { return now }

	// 1. Shared pack referenced by snap1 (expired) and snap2 (live):
	//    When snap1 expires, sharedPack MUST survive; once snap2 also expires,
	//    sharedPack IS deleted.
	pShared := project(t, pool, false)
	snap1 := snap(t, pool, b, pShared, 10*24*time.Hour, nil) // expired
	snap2 := snap(t, pool, b, pShared, 2*24*time.Hour, nil)  // live (newest)
	sharedPack, sharedPath := insertPack(t, pool, b, pShared, 10*24*time.Hour)
	snap1OnlyPack, snap1OnlyPath := insertPack(t, pool, b, pShared, 10*24*time.Hour)
	linkPack(t, pool, snap1, sharedPack)
	linkPack(t, pool, snap2, sharedPack)
	linkPack(t, pool, snap1, snap1OnlyPack)

	// 2. Pack referenced ONLY by a snapshot with restoring_op_id IS NOT NULL:
	//    MUST NEVER be deleted even if the snapshot is expired (or even if
	//    deleted_at were somehow set while restoring_op_id is held).
	pRestore := project(t, pool, false)
	restoringSnap := snap(t, pool, b, pRestore, 30*24*time.Hour, nil)
	_ = snap(t, pool, b, pRestore, time.Hour, nil)
	restoreOpID := store.NewID()
	if _, err := pool.Exec(ctx, "insert into ops (id, project_id, kind, state, params) values ($1, $2, 'restore', 'running', '{}')", restoreOpID, pRestore); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update snapshots set restoring_op_id = $2 where id = $1", restoringSnap, restoreOpID); err != nil {
		t.Fatal(err)
	}
	restoringPack, restoringPath := insertPack(t, pool, b, pRestore, 30*24*time.Hour)
	linkPack(t, pool, restoringSnap, restoringPack)

	// Also verify protection if a snapshot row has deleted_at set AND restoring_op_id IS NOT NULL.
	restoringDeletedSnap := snap(t, pool, b, pRestore, 40*24*time.Hour, nil)
	if _, err := pool.Exec(ctx, "update snapshots set deleted_at = $2, restoring_op_id = $3 where id = $1", restoringDeletedSnap, now.Add(-24*time.Hour), restoreOpID); err != nil {
		t.Fatal(err)
	}
	restoringDeletedPack, restoringDeletedPath := insertPack(t, pool, b, pRestore, 40*24*time.Hour)
	linkPack(t, pool, restoringDeletedSnap, restoringDeletedPack)

	// 3. Orphan packs (no refs, e.g. aborted uploads):
	//    youngOrphan (1h old < 6h grace) MUST NOT be deleted.
	//    oldOrphan (7h old > 6h grace) MUST be deleted.
	pOrphan := project(t, pool, false)
	youngOrphan, youngOrphanPath := insertPack(t, pool, b, pOrphan, 1*time.Hour)
	oldOrphan, oldOrphanPath := insertPack(t, pool, b, pOrphan, 7*time.Hour)

	// Run Once (runs Sweep then SweepPacks).
	deletedSnaps, err := e.Once(ctx)
	if err != nil {
		t.Fatalf("Once #1: %v", err)
	}
	if len(deletedSnaps) != 1 || deletedSnaps[0] != snap1 {
		t.Fatalf("Once #1 deleted snaps = %v, want [%s]", deletedSnaps, snap1)
	}

	// snap1OnlyPack and oldOrphan must be deleted.
	if packDeletedAt(t, pool, snap1OnlyPack) == nil || b.Exists(snap1OnlyPath) {
		t.Fatal("snap1OnlyPack should have been deleted after snap1 expired")
	}
	if packDeletedAt(t, pool, oldOrphan) == nil || b.Exists(oldOrphanPath) {
		t.Fatal("oldOrphan (past grace) should have been deleted")
	}

	// sharedPack, restoringPack, restoringDeletedPack, youngOrphan must survive!
	for name, tc := range map[string]struct {
		id   uuid.UUID
		path string
	}{
		"sharedPack":           {sharedPack, sharedPath},
		"restoringPack":        {restoringPack, restoringPath},
		"restoringDeletedPack": {restoringDeletedPack, restoringDeletedPath},
		"youngOrphan":          {youngOrphan, youngOrphanPath},
	} {
		if packDeletedAt(t, pool, tc.id) != nil || !b.Exists(tc.path) {
			t.Fatalf("%s should survive Once #1", name)
		}
	}

	// Now advance clock past grace for youngOrphan AND expire snap2 (by adding newer snap3 and advancing past Retention).
	snap3 := snap(t, pool, b, pShared, 0, nil)
	_ = snap3
	now = now.Add(8 * 24 * time.Hour)
	// Also keep snap3 fresh relative to new now so snap2 expires.
	if _, err := pool.Exec(ctx, "update snapshots set taken_at = $2 where id = $1", snap3, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	deletedSnaps, err = e.Once(ctx)
	if err != nil {
		t.Fatalf("Once #2: %v", err)
	}
	if !slices.Contains(deletedSnaps, snap2) {
		t.Fatalf("Once #2 deleted snaps = %v, expected snap2 (%s)", deletedSnaps, snap2)
	}
	if packDeletedAt(t, pool, sharedPack) == nil || b.Exists(sharedPath) {
		t.Fatal("sharedPack should be deleted once snap2 also expired")
	}
	if packDeletedAt(t, pool, youngOrphan) == nil || b.Exists(youngOrphanPath) {
		t.Fatal("youngOrphan should be deleted once past grace")
	}
	// Restoring packs STILL protected!
	if packDeletedAt(t, pool, restoringPack) != nil || !b.Exists(restoringPath) {
		t.Fatal("restoringPack was deleted while restoring_op_id was set")
	}
	if packDeletedAt(t, pool, restoringDeletedPack) != nil || !b.Exists(restoringDeletedPath) {
		t.Fatal("restoringDeletedPack was deleted while restoring_op_id was set")
	}

	// Release restoring_op_id -> restoringDeletedPack can now be swept.
	if _, err := pool.Exec(ctx, "update snapshots set restoring_op_id = null where id = $1", restoringDeletedSnap); err != nil {
		t.Fatal(err)
	}
	deletedPacks, failed, err := e.SweepPacks(ctx)
	if err != nil || failed != 0 {
		t.Fatalf("SweepPacks after release: deleted=%v failed=%d err=%v", deletedPacks, failed, err)
	}
	if !slices.Contains(deletedPacks, restoringDeletedPack) || packDeletedAt(t, pool, restoringDeletedPack) == nil || b.Exists(restoringDeletedPath) {
		t.Fatalf("restoringDeletedPack should be deleted after releasing restoring_op_id: %v", deletedPacks)
	}
}
