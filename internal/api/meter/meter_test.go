package meter_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/heracraft/repose/internal/abuse"
	"github.com/heracraft/repose/internal/api/meter"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	"google.golang.org/protobuf/proto"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

// testHost is the host every seeded project is placed on; samples count
// only from the host a project is on.
var testHost = uuid.MustParse("01920000-0000-7000-8000-0000000000aa")

func seed(t *testing.T, pool *db.Pool, class string, created time.Time) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	uid, pid, gid := store.NewID(), store.NewID(), store.NewID()
	// The billing period is anchored at signup (09-billing.md §5.1), so the
	// anchor is set explicitly and the period is the 720 hours from it.
	if _, err := pool.Exec(ctx, "insert into users (id, handle, created_at, billing_anchor) values ($1, $2, $3, $3)", uid, "u"+uid.String()[24:], created); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, state) values ($1, $2, 'ready') on conflict do nothing", testHost, "meter-test-host"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes, guest_id, created_at, host_id) values ($1, $2, 'todo', $3, $4, 'running', $5, $6, $7, $8)", pid, uid, "s"+pid.String()[24:], class, int64(40)<<30, gid, created, testHost); err != nil {
		t.Fatal(err)
	}
	return pid, gid
}

// One large guest running 10 hours of a day with 40 GB and 3 GB egress:
// 36000 running seconds, 3 GB of egress, and no cents anywhere (plan-v1,
// DECISIONS I-289: the plan is charged by Polar, not the hour).
func TestIngestAndSyntheticDayRollup(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	m := metrics.NewNop()
	day := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	pid, gid := seed(t, pool, "large", day.Add(-time.Hour))
	ing := meter.New(pool, m, log)
	ing.SetNow(func() time.Time { return day })
	hostID := testHost
	egressPerMinute := int64(3<<30) / 600 // 3 GB spread over the 600 running minutes
	for minute := 0; minute < 24*60; minute++ {
		ts := day.Add(time.Duration(minute) * time.Minute)
		running := minute >= 8*60 && minute < 18*60
		state, tx := "stopped", int64(0)
		if running {
			state, tx = "running", egressPerMinute
		}
		ing.OnSamples(ctx, hostID, &hostdv1.Samples{Ts: ts.Unix(), Guests: []*hostdv1.GuestSample{{
			GuestId: gid.String(), State: state, Class: "large", DiskAllocBytes: 40 << 30, DiskUsedBytes: 6 << 30, NetTxBytesDelta: uint64(tx),
			Signals: &hostdv1.GuestSignals{SshSessions: 1, TmuxClients: 1, GuestdOk: true, Agents: []*hostdv1.AgentProc{{Agent: "claude", TmuxWindow: "claude", State: "working"}}},
			Procs:   []*hostdv1.ProcSample{{Comm: "claude", CpuNsDelta: 1e9, RssBytes: 1 << 30}, {Comm: "node", CpuNsDelta: 2e8, RssBytes: 1 << 20}},
		}}})
	}
	var samples, procs int
	_ = pool.QueryRow(ctx, "select count(*) from meter_samples where project_id = $1", pid).Scan(&samples)
	_ = pool.QueryRow(ctx, "select count(*) from proc_samples where project_id = $1", pid).Scan(&procs)
	if samples != 1440 || procs != 2880 {
		t.Fatalf("samples=%d procs=%d", samples, procs)
	}
	// A re-sent message is harmless.
	ing.OnSamples(ctx, hostID, &hostdv1.Samples{Ts: day.Unix(), Guests: []*hostdv1.GuestSample{{GuestId: gid.String(), State: "stopped", Class: "large"}}})
	_ = pool.QueryRow(ctx, "select count(*) from meter_samples where project_id = $1", pid).Scan(&samples)
	if samples != 1440 {
		t.Fatalf("duplicate sample inserted: %d", samples)
	}
	latest, ok, err := meter.LatestSample(ctx, pool, pid)
	if err != nil || !ok {
		t.Fatalf("latest: %v %v", ok, err)
	}
	_ = latest
	r := billing.NewRollup(pool, m, log)
	r.Now = func() time.Time { return day.Add(25 * time.Hour) }
	var rows []billing.Row
	for h := 0; h < 24; h++ {
		out, err := r.Hour(ctx, day.Add(time.Duration(h)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, out...)
	}
	if len(rows) != 24 {
		t.Fatalf("rows %d", len(rows))
	}
	var running, guestCents, storageCents, egressCents, cost, egress int64
	if err := pool.QueryRow(ctx, "select sum(running_seconds), sum(guest_cents), sum(storage_cents), sum(egress_cents), sum(cost_cents), sum(egress_bytes) from usage_hours where project_id = $1", pid).Scan(&running, &guestCents, &storageCents, &egressCents, &cost, &egress); err != nil {
		t.Fatal(err)
	}
	if running != 10*3600 {
		t.Fatalf("running seconds %d", running)
	}
	if guestCents != 0 || storageCents != 0 || egressCents != 0 || cost != 0 {
		t.Fatalf("plan-v1 rows carry no price: guest=%d storage=%d egress=%d cost=%d", guestCents, storageCents, egressCents, cost)
	}
	if egress < 3<<30-1000 || egress > 3<<30 {
		t.Fatalf("egress bytes %d", egress)
	}
	// Re-running an hour changes nothing.
	if _, err := r.Hour(ctx, day.Add(9*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var running2 int64
	_ = pool.QueryRow(ctx, "select sum(running_seconds) from usage_hours where project_id = $1", pid).Scan(&running2)
	if running2 != running {
		t.Fatalf("rollup not idempotent: %d then %d", running, running2)
	}
	// A running project with no samples for an hour is a gap with zeros.
	pid2, _ := seed(t, pool, "small", day)
	out, err := r.Hour(ctx, day.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range out {
		if row.ProjectID == pid2 {
			found = true
			if !row.Gap || row.RunningSeconds != 0 || row.GuestCents != 0 {
				t.Fatalf("gap row %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("project without samples missing from the rollup")
	}
	// Due rolls up everything up to the previous full hour.
	pool2 := testdb.Open(t)
	ing2 := meter.New(pool2, m, log)
	_, gid2 := seed(t, pool2, "xl", day)
	ing2.OnSamples(ctx, hostID, &hostdv1.Samples{Ts: day.Add(30 * time.Minute).Unix(), Guests: []*hostdv1.GuestSample{{GuestId: gid2.String(), State: "running", Class: "xl"}}})
	r2 := billing.NewRollup(pool2, m, log)
	r2.Now = func() time.Time { return day.Add(3*time.Hour + 5*time.Minute) }
	n, err := r2.Due(ctx)
	if err != nil || n != 3 {
		t.Fatalf("due rolled %d hours: %v", n, err)
	}
	if n, _ := r2.Due(ctx); n != 0 {
		t.Fatalf("second due rolled %d", n)
	}
}

// TestOneGuestsSampleCannotSinkTheHostsBatch: guest-written names Postgres
// would refuse are stored cleaned; a row that still fails costs only its
// own guest; a guest of a project on another host is not stored at all.
func TestOneGuestsSampleCannotSinkTheHostsBatch(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	m := metrics.NewNop()
	ing := meter.New(pool, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pidA, gidA := seed(t, pool, "large", now.Add(-time.Hour))
	pidB, gidB := seed(t, pool, "large", now.Add(-time.Hour))
	pidC, gidC := seed(t, pool, "large", now.Add(-time.Hour))
	pidD, gidD := seed(t, pool, "large", now.Add(-time.Hour))
	if _, err := pool.Exec(ctx, "update projects set host_id = null where id = $1", pidD); err != nil {
		t.Fatal(err)
	}
	ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: now.Unix(), Guests: []*hostdv1.GuestSample{
		{GuestId: gidA.String(), State: "running", Class: "large", NetTxBytesDelta: 100,
			Signals: &hostdv1.GuestSignals{GuestdOk: true, Agents: []*hostdv1.AgentProc{{Agent: "cl\x00aude", TmuxWindow: "w\x00", State: "idle"}}},
			Procs:   []*hostdv1.ProcSample{{Comm: "xm\x00rig", CpuNsDelta: 1}}},
		// A field no cleaning covers fails this guest's insert only.
		{GuestId: gidB.String(), State: "running", Class: "lar\x00ge", NetTxBytesDelta: 200},
		{GuestId: gidC.String(), State: "running", Class: "large", NetTxBytesDelta: 300},
		{GuestId: gidD.String(), State: "running", Class: "large", NetTxBytesDelta: 400},
	}})
	tx := func(pid uuid.UUID) int64 {
		var n int64 = -1
		_ = pool.QueryRow(ctx, "select net_tx from meter_samples where project_id = $1", pid).Scan(&n)
		return n
	}
	if tx(pidA) != 100 || tx(pidC) != 300 {
		t.Fatalf("clean guests lost their rows: A %d, C %d", tx(pidA), tx(pidC))
	}
	if tx(pidB) != -1 || tx(pidD) != -1 {
		t.Fatalf("rows that should not be stored: B %d, D %d", tx(pidB), tx(pidD))
	}
	var comm string
	_ = pool.QueryRow(ctx, "select comm from proc_samples where project_id = $1", pidA).Scan(&comm)
	if comm != "xmrig" {
		t.Fatalf("comm %q", comm)
	}
	if got := testutil.ToFloat64(m.SamplesFailed.WithLabelValues("insert")); got != 1 {
		t.Fatalf("insert failures %v", got)
	}
	if got := testutil.ToFloat64(m.HostReportsRefused.WithLabelValues("foreign_guest")); got != 1 {
		t.Fatalf("foreign guests %v", got)
	}
}

// The two CPU pressure counters (DECISIONS I-493): the guest's is stored
// with the guest fields and clamped, the host's with the host fields.
func TestIngestStoresCPUPressure(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pidA, gidA := seed(t, pool, "large", now.Add(-time.Hour))
	pidB, gidB := seed(t, pool, "large", now.Add(-time.Hour))
	ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: now.Unix(), Guests: []*hostdv1.GuestSample{
		{GuestId: gidA.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true},
			CpuPressureUsDelta: 12_000_000, HostCpuWaitUsDelta: 3_000_000, GuestMemUsedBytes: 2 << 30},
		{GuestId: gidB.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true},
			CpuPressureUsDelta: 1 << 63, HostCpuWaitUsDelta: 1 << 63},
	}})
	read := func(pid uuid.UUID) (p, w int64) {
		if err := pool.QueryRow(ctx, "select cpu_pressure_us, host_cpu_wait_us from meter_samples where project_id = $1", pid).Scan(&p, &w); err != nil {
			t.Fatal(err)
		}
		return
	}
	if p, w := read(pidA); p != 12_000_000 || w != 3_000_000 {
		t.Fatalf("A: pressure %d wait %d", p, w)
	}
	var mem int64
	if err := pool.QueryRow(ctx, "select mem_used from meter_samples where project_id = $1", pidA).Scan(&mem); err != nil || mem != 2<<30 {
		t.Fatalf("A: mem_used %d %v", mem, err)
	}
	if p, w := read(pidB); p != 3_600_000_000 || w != 3_600_000_000 {
		t.Fatalf("B: values past the bound were not clamped: pressure %d wait %d", p, w)
	}
}

// The guest's root filesystem (DECISIONS I-567) is stored beside the
// volume's allocated figure and read back by LatestSample; a size past the
// volume is dropped, and the allocated figure is kept either way.
func TestIngestStoresRootFilesystem(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pidA, gidA := seed(t, pool, "large", now.Add(-time.Hour))
	pidB, gidB := seed(t, pool, "large", now.Add(-time.Hour))
	ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: now.Unix(), Guests: []*hostdv1.GuestSample{
		{GuestId: gidA.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true},
			DiskAllocBytes: 40 << 30, DiskUsedBytes: 39 << 30, RootUsedBytes: 33 << 30, RootSizeBytes: 39 << 30},
		{GuestId: gidB.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true},
			DiskAllocBytes: 40 << 30, DiskUsedBytes: 5 << 30, RootUsedBytes: 1 << 30, RootSizeBytes: 1 << 50},
	}})
	a, ok, err := meter.LatestSample(ctx, pool, pidA)
	if err != nil || !ok {
		t.Fatalf("latest A: %v %v", ok, err)
	}
	if a.RootUsed != 33<<30 || a.RootSize != 39<<30 || a.DiskUsed != 39<<30 {
		t.Fatalf("A: root %d of %d, disk_used %d", a.RootUsed, a.RootSize, a.DiskUsed)
	}
	b, ok, err := meter.LatestSample(ctx, pool, pidB)
	if err != nil || !ok {
		t.Fatalf("latest B: %v %v", ok, err)
	}
	if b.RootUsed != 0 || b.RootSize != 0 || b.DiskUsed != 5<<30 {
		t.Fatalf("B: a size past the volume was kept: root %d of %d, disk_used %d", b.RootUsed, b.RootSize, b.DiskUsed)
	}
}

// Each sample's thin volume figure becomes the project's disk_held_bytes,
// what the plan's disk counts (DECISIONS I-585): a stopped guest's too,
// never from an older sample, and never a figure that cannot be true.
func TestIngestRecordsDiskHeld(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pid, gid := seed(t, pool, "large", now.Add(-time.Hour))
	heldOf := func() (*int64, *time.Time) {
		t.Helper()
		var b *int64
		var at *time.Time
		if err := pool.QueryRow(ctx, "select disk_held_bytes, disk_held_at from projects where id = $1", pid).Scan(&b, &at); err != nil {
			t.Fatal(err)
		}
		return b, at
	}
	send := func(ts time.Time, used, size uint64) {
		ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: ts.Unix(), Guests: []*hostdv1.GuestSample{
			{GuestId: gid.String(), State: "stopped", Class: "large", DiskAllocBytes: size, DiskUsedBytes: used},
		}})
	}
	send(now, 7<<30, 40<<30)
	if b, at := heldOf(); b == nil || *b != 7<<30 || at == nil || !at.Equal(now) {
		t.Fatalf("stopped guest's sample: %v %v", b, at)
	}
	// An older sample, a sample with no figure, and one past the volume
	// leave it.
	send(now.Add(-time.Minute), 9<<30, 40<<30)
	send(now.Add(time.Minute), 0, 40<<30)
	send(now.Add(2*time.Minute), 41<<30, 40<<30)
	if b, _ := heldOf(); *b != 7<<30 {
		t.Fatalf("held %d after samples that must not count", *b)
	}
	send(now.Add(3*time.Minute), 2<<30, 40<<30)
	if b, _ := heldOf(); *b != 2<<30 {
		t.Fatalf("a trim's lower figure was not taken: %d", *b)
	}
}

// Egress bills the host's count of what a guest sent the internet when
// the sample has one, and the tap's figure from a hostd that sends none
// (DECISIONS I-1063). net_tx keeps the tap's figure either way.
func TestRollupBillsNetEgressAndFallsBackToNetTx(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	m := metrics.NewNop()
	day := time.Date(2026, 9, 11, 0, 0, 0, 0, time.UTC)
	pid, gid := seed(t, pool, "large", day.Add(-time.Hour))
	ing := meter.New(pool, m, log)
	ing.SetNow(func() time.Time { return day })
	for minute := 0; minute < 120; minute++ {
		g := &hostdv1.GuestSample{GuestId: gid.String(), State: "running", Class: "large", DiskAllocBytes: 40 << 30, NetTxBytesDelta: 1000,
			Signals: &hostdv1.GuestSignals{GuestdOk: true}}
		if minute < 60 {
			// The first hour from a new hostd: most of what went through
			// the tap was a terminal's output to the edge.
			g.NetEgressBytesDelta = proto.Uint64(10)
		}
		ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: day.Add(time.Duration(minute) * time.Minute).Unix(), Guests: []*hostdv1.GuestSample{g}})
	}
	var tx, withEgress int64
	_ = pool.QueryRow(ctx, "select sum(net_tx), count(net_egress) from meter_samples where project_id = $1", pid).Scan(&tx, &withEgress)
	if tx != 120*1000 || withEgress != 60 {
		t.Fatalf("net_tx %d, samples with net_egress %d", tx, withEgress)
	}
	r := billing.NewRollup(pool, m, log)
	r.Now = func() time.Time { return day.Add(3 * time.Hour) }
	for h := 0; h < 2; h++ {
		if _, err := r.Hour(ctx, day.Add(time.Duration(h)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := pool.Query(ctx, "select egress_bytes from usage_hours where project_id = $1 order by hour", pid)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for rows.Next() {
		var b int64
		_ = rows.Scan(&b)
		got = append(got, b)
	}
	rows.Close()
	if len(got) != 2 || got[0] != 60*10 || got[1] != 60*1000 {
		t.Fatalf("egress by hour %v, want [600 60000]", got)
	}
}

// A machine parked on a Mac waiting for its user's login (DECISIONS
// I-1672) is stored from a host an account owns, and never from a fleet
// host, whatever its sample carries.
func TestIngestKeepsParkedWaitingOnlyFromAnOwnedHost(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pidFleet, gidFleet := seed(t, pool, "large", now.Add(-time.Hour))
	owned := store.NewID()
	var owner uuid.UUID
	if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", pidFleet).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, state, owner_account_id) values ($1, 'meter-owned-mac', 'ready', $2)", owned, owner); err != nil {
		t.Fatal(err)
	}
	pidMac, gidMac := store.NewID(), store.NewID()
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes, guest_id, created_at, host_id) values ($1, $2, 'mac', $3, 'large', 'running', $4, $5, $6, $7)", pidMac, owner, "m"+pidMac.String()[24:], int64(40)<<30, gidMac, now.Add(-time.Hour), owned); err != nil {
		t.Fatal(err)
	}
	parkedAt := now.Add(-20 * time.Minute)
	sample := func(host uuid.UUID, gid uuid.UUID) {
		ing.OnSamples(ctx, host, &hostdv1.Samples{Ts: now.Unix(), Guests: []*hostdv1.GuestSample{
			{GuestId: gid.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{}, ParkedWaitingSince: parkedAt.Unix(),
				WaitsFor: "unlock", Vm: &hostdv1.VmSize{Vcpus: 2, MemMib: 4096, FullVcpus: 5, FullMemMib: 8192}, NamesFailed: proto.Bool(true)},
		}})
	}
	sample(testHost, gidFleet)
	sample(owned, gidMac)
	l, ok, err := meter.LatestSample(ctx, pool, pidMac)
	if err != nil || !ok || l.ParkedWaitingSince == nil || !l.ParkedWaitingSince.Equal(parkedAt) || l.WaitsFor != "unlock" {
		t.Fatalf("owned host: %+v %v %v", l, ok, err)
	}
	l, ok, err = meter.LatestSample(ctx, pool, pidFleet)
	if err != nil || !ok || l.ParkedWaitingSince != nil || l.WaitsFor != "" {
		t.Fatalf("a fleet host's sample kept parked_waiting_since or waits_for: %+v %v %v", l, ok, err)
	}
	// The size the VM got (I-1680), kept only from a host an account owns.
	for pid, want := range map[uuid.UUID]bool{pidMac: true, pidFleet: false} {
		p, err := store.GetProject(ctx, pool, pid)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.VMSize != nil && p.VMSize.SizedDown() && p.VMSize.MemMiB == 4096; got != want {
			t.Fatalf("project %s vm_size %+v, want kept %v", pid, p.VMSize, want)
		}
		if p.NamesFailed != want { // likewise (I-2680)
			t.Fatalf("project %s names_failed %v, want %v", pid, p.NamesFailed, want)
		}
	}
	// It goes with the running machine.
	if err := store.SetProjectState(ctx, pool, pidMac, "stopped"); err != nil {
		t.Fatal(err)
	}
	if p, err := store.GetProject(ctx, pool, pidMac); err != nil || p.NamesFailed {
		t.Fatalf("a stopped machine kept names_failed: %v", err)
	}
}

// TestAgentsKeepTheirIDAndOldGuestsGetOne (I-1676): a windowless agent is
// stored with its id and no window; a window agent from a guestd that
// sends no id reads back with "tmux:<window>" as both id and terminal.
func TestAgentsKeepTheirIDAndOldGuestsGetOne(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pid, gid := seed(t, pool, "large", now.Add(-time.Hour))
	ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: now.Unix(), Guests: []*hostdv1.GuestSample{{
		GuestId: gid.String(), State: "running", Class: "large",
		Signals: &hostdv1.GuestSignals{GuestdOk: true, Agents: []*hostdv1.AgentProc{
			{Agent: "claude", TmuxWindow: "claude", State: "idle"},
			{Agent: "claude", State: "working", AgentId: "a3e81b07c4d29f560", StartedUnix: 1764500041, Inbox: true},
		}},
	}}})
	latest, ok, err := meter.LatestSample(ctx, pool, pid)
	if err != nil || !ok || len(latest.Agents) != 2 {
		t.Fatalf("latest = %+v %v %v", latest, ok, err)
	}
	old, windowless := latest.Agents[0], latest.Agents[1]
	if old["agent_id"] != "tmux:claude" || old["terminal"] != "tmux:claude" || old["window"] != "claude" {
		t.Fatalf("old guest's agent = %v", old)
	}
	if windowless["agent_id"] != "a3e81b07c4d29f560" || windowless["window"] != "" || windowless["terminal"] != "" || windowless["state"] != "working" {
		t.Fatalf("windowless agent = %v", windowless)
	}
	// When it started and whether its inbox is held (I-1784); a window's
	// agent has neither.
	if windowless["started_at"] != "2025-11-30T10:54:01Z" || windowless["inbox"] != "true" {
		t.Fatalf("windowless agent's start and inbox = %q %q, want 2025-11-30T10:54:01Z true", windowless["started_at"], windowless["inbox"])
	}
	if old["started_at"] != "" || old["inbox"] != "" {
		t.Fatalf("window agent carries a start or an inbox: %v", old)
	}
	// The rest rule's agent term counts it (idle.UsedSQL reads this list).
	var working bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from meter_samples, jsonb_array_elements(agents) a
		where project_id = $1 and a->>'window' = '' and a->>'state' not in ('idle', 'needs_input'))`, pid).Scan(&working); err != nil || !working {
		t.Fatalf("a working windowless agent is not in the stored list: %v %v", working, err)
	}
}

func TestAgentRowDerivesOnlyForAWindow(t *testing.T) {
	if got := meter.AgentRow(map[string]string{"agent": "claude", "window": "claude-2"}); got["agent_id"] != "tmux:claude-2" || got["terminal"] != "tmux:claude-2" {
		t.Fatalf("derived = %v", got)
	}
	if got := meter.AgentRow(map[string]string{"agent": "claude", "window": "", "agent_id": "a0000000000000001"}); got["agent_id"] != "a0000000000000001" || got["terminal"] != "" {
		t.Fatalf("windowless = %v", got)
	}
}

// resting_tier (DECISIONS I-1818) is kept on a resting minute, only as
// one of the two words hostd sends, and never on a minute that is not
// resting.
func TestIngestKeepsTheRestingTier(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	pid, gid := seed(t, pool, "large", now.Add(-time.Hour))
	for i, c := range []struct {
		resting bool
		tier    string
		want    string
	}{
		{true, "frozen", "frozen"},
		{true, "paused", "paused"},
		{true, "melted", ""},
		{false, "frozen", ""},
		{true, "", ""},
	} {
		ts := now.Add(time.Duration(i) * time.Minute)
		ing.SetNow(func() time.Time { return ts })
		ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: ts.Unix(), Guests: []*hostdv1.GuestSample{
			{GuestId: gid.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true}, Resting: c.resting, RestingTier: c.tier},
		}})
		l, ok, err := meter.LatestSample(ctx, pool, pid)
		if err != nil || !ok || !l.TS.Equal(ts) || l.RestingTier != c.want {
			t.Fatalf("resting %v tier %q: kept %q (%+v %v %v), want %q", c.resting, c.tier, l.RestingTier, l, ok, err, c.want)
		}
	}
}

// The tier reaches the projects row (DECISIONS I-1934), which the plan's
// memory reads: only during a rest, only from a sample of this rest, and
// never from a sample older than a thaw's claim.
func TestIngestSetsTheTierOnTheProject(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	pid, gid := seed(t, pool, "large", now.Add(-time.Hour))
	send := func(ts time.Time, tier string) {
		t.Helper()
		ing.SetNow(func() time.Time { return ts })
		ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: ts.Unix(), Guests: []*hostdv1.GuestSample{
			{GuestId: gid.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true}, Resting: true, RestingTier: tier},
		}})
	}
	row := func() (string, *time.Time) {
		t.Helper()
		var tier *string
		var at *time.Time
		if err := pool.QueryRow(ctx, "select resting_tier, resting_tier_at from projects where id = $1", pid).Scan(&tier, &at); err != nil {
			t.Fatal(err)
		}
		if tier == nil {
			return "", at
		}
		return *tier, at
	}
	// Not resting on the row: the sample sets nothing.
	send(now, "frozen")
	if tier, _ := row(); tier != "" {
		t.Fatalf("a machine the api does not see resting got tier %q", tier)
	}
	if _, err := pool.Exec(ctx, "update projects set resting_since = $2 where id = $1", pid, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	// A sample from before this rest began sets nothing either.
	send(now.Add(10*time.Second), "frozen")
	if tier, _ := row(); tier != "" {
		t.Fatalf("a sample from before the rest set %q", tier)
	}
	send(now.Add(time.Minute), "paused")
	if tier, _ := row(); tier != "paused" {
		t.Fatalf("tier %q, want paused", tier)
	}
	send(now.Add(2*time.Minute), "frozen")
	if tier, at := row(); tier != "frozen" || at == nil || !at.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("tier %q at %v, want frozen at the sample", tier, at)
	}
	// A thaw claims at 3m; the 2m30 sample that arrives late leaves it.
	if _, err := pool.Exec(ctx, "update projects set resting_tier = null, resting_tier_at = $2 where id = $1", pid, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	send(now.Add(150*time.Second), "frozen")
	if tier, _ := row(); tier != "" {
		t.Fatalf("a late sample undid the thaw: %q", tier)
	}
	// A subsequent rest whose row still holds resting_tier="frozen" with an
	// older resting_tier_at (< resting_since) must advance resting_tier_at on
	// the new rest's frozen sample so FrozenSQL evaluates true (I-2098).
	rest2 := now.Add(10 * time.Minute)
	if _, err := pool.Exec(ctx, "update projects set resting_since = $2, resting_tier = 'frozen', resting_tier_at = $3 where id = $1", pid, rest2, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	send(rest2.Add(time.Minute), "frozen")
	if tier, at := row(); tier != "frozen" || at == nil || !at.Equal(rest2.Add(time.Minute)) {
		t.Fatalf("second rest same tier: tier=%q at=%v, want frozen at %v", tier, at, rest2.Add(time.Minute))
	}
}

// guestd sends its top 50 by CPU, the watched names, then more by CPU for
// the abuse check (DECISIONS I-1826). Only the top and the watched names,
// the operator's included, are stored.
func TestIngestStoresTheTopAndTheWatchedOnly(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	op, err := abuse.Parse("watch:scanthing")
	if err != nil {
		t.Fatal(err)
	}
	ing.Watched = abuse.Default.With(op).Watched
	now := time.Now().UTC().Truncate(time.Second)
	ing.SetNow(func() time.Time { return now })
	pid, gid := seed(t, pool, "large", now.Add(-time.Hour))
	var procs []*hostdv1.ProcSample
	for i := 0; i < 50; i++ {
		procs = append(procs, &hostdv1.ProcSample{Comm: fmt.Sprintf("top%02d", i), CpuNsDelta: uint64(1000 - i)})
	}
	procs = append(procs, &hostdv1.ProcSample{Comm: "xmrig"})
	for i := 0; i < 70; i++ {
		procs = append(procs, &hostdv1.ProcSample{Comm: fmt.Sprintf("fill%02d", i)})
	}
	procs = append(procs, &hostdv1.ProcSample{Comm: "scanthing"})
	ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: now.Unix(), Guests: []*hostdv1.GuestSample{
		{GuestId: gid.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true}, Procs: procs},
	}})
	var n, fill, watched int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where comm like 'fill%'),
		count(*) filter (where comm in ('xmrig', 'scanthing')) from proc_samples where project_id = $1`, pid).Scan(&n, &fill, &watched); err != nil {
		t.Fatal(err)
	}
	if n != 52 || fill != 0 || watched != 2 {
		t.Fatalf("stored %d rows, %d fill, %d watched; want 52, 0, 2", n, fill, watched)
	}
	// Rows kept only for the list are marked, so the user's samples
	// leave them out (cr-sec P2-1).
	var marked int
	if err := pool.QueryRow(ctx, `select count(*) from proc_samples where project_id = $1 and watched`, pid).Scan(&marked); err != nil || marked != 2 {
		t.Fatalf("%d rows marked watched (%v), want 2", marked, err)
	}
}

// ENG-402 (DECISIONS I-2022): freeze_held, why a machine resting paused
// past the freeze line is not frozen, is kept on a paused resting minute
// as one of the words hostd sends; never on a frozen or waking minute.
func TestIngestKeepsWhyARestIsNotFrozen(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := meter.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	pid, gid := seed(t, pool, "large", now.Add(-time.Hour))
	for i, c := range []struct {
		resting    bool
		tier, held string
		want       string
	}{
		{true, "paused", "webhook", "webhook"},
		{true, "paused", "no_key", "no_key"},
		{true, "paused", "failed", "failed"},
		{true, "paused", "because", ""},
		{true, "frozen", "no_room", ""},
		{false, "", "too_large", ""},
		{true, "paused", "", ""},
	} {
		ts := now.Add(time.Duration(i) * time.Minute)
		ing.SetNow(func() time.Time { return ts })
		ing.OnSamples(ctx, testHost, &hostdv1.Samples{Ts: ts.Unix(), Guests: []*hostdv1.GuestSample{
			{GuestId: gid.String(), State: "running", Class: "large", Signals: &hostdv1.GuestSignals{GuestdOk: true}, Resting: c.resting, RestingTier: c.tier, FreezeHeld: c.held},
		}})
		l, ok, err := meter.LatestSample(ctx, pool, pid)
		if err != nil || !ok || !l.TS.Equal(ts) || l.FreezeHeld != c.want {
			t.Fatalf("resting %v tier %q held %q: kept %q (%v %v), want %q", c.resting, c.tier, c.held, l.FreezeHeld, ok, err, c.want)
		}
	}
}
