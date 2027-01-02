package snapshots_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/snapshots"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

type sampleOpts struct {
	ts          time.Time
	cpuNs       int64
	diskUsed    int64
	sshSessions int
	tmuxClients int
	agents      []map[string]any
	resting     bool
}

func insertSample(t *testing.T, pool *db.Pool, pid uuid.UUID, o sampleOpts) {
	t.Helper()
	ctx := context.Background()
	if err := db.EnsurePartitions(ctx, pool, o.ts); err != nil {
		t.Fatal(err)
	}
	agentsJSON := []byte("[]")
	if len(o.agents) > 0 {
		var err error
		agentsJSON, err = json.Marshal(o.agents)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into meter_samples (ts, project_id, state, class, cpu_ns, disk_used, ssh_sessions, tmux_clients, agents, guestd_ok, resting)
		values ($1, $2, 'running', 'large', $3, $4, $5, $6, $7::jsonb, true, $8)`,
		o.ts, pid, o.cpuNs, o.diskUsed, o.sshSessions, o.tmuxClients, string(agentsJSON), o.resting,
	); err != nil {
		t.Fatal(err)
	}
}

func setStartedAt(t *testing.T, pool *db.Pool, pid uuid.UUID, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update projects set started_at = $2 where id = $1", pid, at); err != nil {
		t.Fatal(err)
	}
}

func setRestingSince(t *testing.T, pool *db.Pool, pid uuid.UUID, at *time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update projects set resting_since = $2 where id = $1", pid, at); err != nil {
		t.Fatal(err)
	}
}

func countScheduledSnapshotOps(t *testing.T, pool *db.Pool, pid uuid.UUID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from ops
		 where project_id = $1 and kind = 'snapshot' and params->>'reason' = 'scheduled'`, pid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func latestOpForProject(t *testing.T, pool *db.Pool, pid uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(context.Background(), `
		select id from ops where project_id = $1 and kind = 'snapshot' order by created_at desc limit 1`, pid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestSchedulerActiveProjectWith20AgentsFiresOnceAt4Hours verifies the
// one-clock-per-machine rule (DECISIONS I-3047): an active project running 20
// busy agents does not fire before 4h, fires exactly once at 4h (never per
// agent), and does not re-fire while the op is open or right after it finishes.
func TestSchedulerActiveProjectWith20AgentsFiresOnceAt4Hours(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("busy-agents")
	p := h.CreateRunning(u, "swarm-box")

	// Pause the background engine loop? No: we test Once before 4h, then at 4h.
	base := time.Now().UTC().Truncate(time.Second)
	started := base.Add(-4*time.Hour - 10*time.Minute)
	setStartedAt(t, h.Pool, p.ID, started)

	twentyAgents := make([]map[string]any, 20)
	for i := range twentyAgents {
		twentyAgents[i] = map[string]any{"name": fmt.Sprintf("claude-%d", i), "state": "working"}
	}
	insertSample(t, h.Pool, p.ID, sampleOpts{
		ts:     started.Add(30 * time.Minute),
		agents: twentyAgents,
	})

	sched := snapshots.NewScheduler(h.Pool, h.Engine, h.Log)

	// Before 4 hours: 0 snapshots.
	sched.Now = func() time.Time { return started.Add(3*time.Hour + 50*time.Minute) }
	got, err := sched.Once(h.Ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("before 4h: enqueued=%v err=%v, want none", got, err)
	}

	// At 4h10m: exactly 1 scheduled snapshot op for the project (never 20).
	sched.Now = func() time.Time { return base }
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != p.ID {
		t.Fatalf("at 4h10m: enqueued=%v err=%v, want [%s]", got, err, p.ID)
	}
	if n := countScheduledSnapshotOps(t, h.Pool, p.ID); n != 1 {
		t.Fatalf("scheduled snapshot ops = %d, want 1", n)
	}

	// Wait for the scheduled snapshot op to complete and record a snapshot.
	opID := latestOpForProject(t, h.Pool, p.ID)
	op := h.WaitOp(opID)
	if op.State != "done" {
		t.Fatalf("scheduled snapshot op state=%s err=%+v", op.State, op.Error)
	}
	snaps, err := store.ListSnapshots(h.Ctx, h.Pool, p.ID)
	if err != nil || len(snaps) != 1 || snaps[0].Reason != "scheduled" {
		t.Fatalf("snapshots after scheduled op: %+v err=%v", snaps, err)
	}

	// 15 minutes later (even with new activity): still skipped until 4h pass.
	insertSample(t, h.Pool, p.ID, sampleOpts{
		ts:     time.Now().UTC().Add(5 * time.Minute),
		agents: twentyAgents,
	})
	sched.Now = func() time.Time { return time.Now().UTC().Add(15 * time.Minute) }
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("15m after snapshot: enqueued=%v err=%v, want none", got, err)
	}
}

// TestSchedulerQuietFlushWindowAndGuards verifies the quiet-flush rule:
//   - Active for 90m then resting 5m (<10m): skipped.
//   - Active for 90m then resting 15m (>=10m, age >=1h): fires once.
//   - Active for 30m then resting 15m (age 45m <1h): skipped until age >=1h.
func TestSchedulerQuietFlushWindowAndGuards(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("quiet-flush")
	pLong := h.CreateRunning(u, "work-90m")
	pShort := h.CreateRunning(u, "work-30m")

	now := time.Now().UTC().Truncate(time.Second)

	// pLong: started 105m ago, active 20m ago, resting since 15m ago.
	longStart := now.Add(-105 * time.Minute)
	longRest := now.Add(-15 * time.Minute)
	setStartedAt(t, h.Pool, pLong.ID, longStart)
	setRestingSince(t, h.Pool, pLong.ID, &longRest)
	insertSample(t, h.Pool, pLong.ID, sampleOpts{
		ts:          now.Add(-20 * time.Minute),
		sshSessions: 1,
	})

	// pShort: started 45m ago, active 20m ago, resting since 15m ago (age < 1h).
	shortStart := now.Add(-45 * time.Minute)
	shortRest := now.Add(-15 * time.Minute)
	setStartedAt(t, h.Pool, pShort.ID, shortStart)
	setRestingSince(t, h.Pool, pShort.ID, &shortRest)
	insertSample(t, h.Pool, pShort.ID, sampleOpts{
		ts:          now.Add(-20 * time.Minute),
		sshSessions: 1,
	})

	sched := snapshots.NewScheduler(h.Pool, h.Engine, h.Log)

	// At longRest + 5m (<10m resting): neither fires.
	sched.Now = func() time.Time { return longRest.Add(5 * time.Minute) }
	got, err := sched.Once(h.Ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("at 5m resting: enqueued=%v err=%v, want none", got, err)
	}

	// At now (15m resting): pLong fires (age 105m >= 1h), pShort skips (age 45m < 1h).
	sched.Now = func() time.Time { return now }
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != pLong.ID {
		t.Fatalf("at 15m resting: enqueued=%v err=%v, want [%s]", got, err, pLong.ID)
	}
	if op := h.WaitOp(latestOpForProject(t, h.Pool, pLong.ID)); op.State != "done" {
		t.Fatalf("pLong quiet flush failed: %+v", op.Error)
	}

	// Advance 20m: pShort now has age 65m >= 1h and resting 35m >= 10m -> fires once;
	// pLong has snapshot taken after longRest -> resting continuously since before baseline -> skipped.
	sched.Now = func() time.Time { return now.Add(20 * time.Minute) }
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != pShort.ID {
		t.Fatalf("after 1h gap for pShort: enqueued=%v err=%v, want [%s]", got, err, pShort.ID)
	}
	if op := h.WaitOp(latestOpForProject(t, h.Pool, pShort.ID)); op.State != "done" {
		t.Fatalf("pShort quiet flush failed: %+v", op.Error)
	}
}

// TestSchedulerSkipsIdleAndContinuouslyRestingProjects verifies that idle
// projects and projects resting continuously since before their baseline take
// zero scheduled snapshots, while CPU spikes or >=4 MiB disk changes count as
// activity.
func TestSchedulerSkipsIdleAndContinuouslyRestingProjects(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("idle-check")

	pIdle := h.CreateRunning(u, "idle-box")
	pRest := h.CreateRunning(u, "resting-box")
	pDisk := h.CreateRunning(u, "disk-box")
	pCPU := h.CreateRunning(u, "cpu-box")

	now := time.Now().UTC().Truncate(time.Second)
	sixHoursAgo := now.Add(-6 * time.Hour)

	// pIdle: running 6h with only quiet samples (idle agent, low CPU, flat disk).
	setStartedAt(t, h.Pool, pIdle.ID, sixHoursAgo)
	insertSample(t, h.Pool, pIdle.ID, sampleOpts{
		ts:       now.Add(-3 * time.Hour),
		cpuNs:    1_000_000_000,
		diskUsed: 100 << 20,
		agents:   []map[string]any{{"name": "claude", "state": "idle"}},
	})
	insertSample(t, h.Pool, pIdle.ID, sampleOpts{
		ts:       now.Add(-1 * time.Hour),
		cpuNs:    2_000_000_000,
		diskUsed: (100 << 20) + (1 << 20), // < 4 MiB delta
		agents:   []map[string]any{{"name": "claude", "state": "needs_input"}},
	})

	// pRest: resting since 5h ago, snapshot taken 4h30m ago -> resting_since <= baseline.
	setStartedAt(t, h.Pool, pRest.ID, sixHoursAgo)
	restAt := now.Add(-5 * time.Hour)
	setRestingSince(t, h.Pool, pRest.ID, &restAt)
	if _, err := h.Pool.Exec(h.Ctx, `
		insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at)
		values ($1, $2, $3, $4, 1024, 'scheduled', $5)`,
		store.NewID(), pRest.ID, pRest.HostID, u.ID.String()+"/"+pRest.ID.String()+"/r.img.zst", now.Add(-4*time.Hour-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Even if a sample exists after baseline, continuously resting since before baseline skips.
	insertSample(t, h.Pool, pRest.ID, sampleOpts{
		ts:      now.Add(-2 * time.Hour),
		cpuNs:   0,
		resting: true,
	})

	// pDisk: no SSH/tmux/agents, low CPU, but disk_used grew by 6 MiB (>= 4 MiB).
	setStartedAt(t, h.Pool, pDisk.ID, sixHoursAgo)
	insertSample(t, h.Pool, pDisk.ID, sampleOpts{
		ts:       now.Add(-5 * time.Hour),
		diskUsed: 100 << 20,
	})
	insertSample(t, h.Pool, pDisk.ID, sampleOpts{
		ts:       now.Add(-2 * time.Hour),
		diskUsed: 106 << 20,
	})

	// pCPU: no SSH/tmux/agents, flat disk, but cpu_ns > resting.CPUNsPerSample.
	setStartedAt(t, h.Pool, pCPU.ID, sixHoursAgo)
	insertSample(t, h.Pool, pCPU.ID, sampleOpts{
		ts:       now.Add(-2 * time.Hour),
		cpuNs:    resting.CPUNsPerSample + 1,
		diskUsed: 100 << 20,
	})

	sched := snapshots.NewScheduler(h.Pool, h.Engine, h.Log)
	sched.Now = func() time.Time { return now }

	// All four share one fleet host, so run two ticks (completing each op) to drain eligible ones.
	var fired []uuid.UUID
	for range 3 {
		got, err := sched.Once(h.Ctx)
		if err != nil {
			t.Fatalf("Once: %v", err)
		}
		for _, pid := range got {
			fired = append(fired, pid)
			if op := h.WaitOp(latestOpForProject(t, h.Pool, pid)); op.State != "done" {
				t.Fatalf("op for %s failed: %+v", pid, op.Error)
			}
		}
	}
	if len(fired) != 2 || !slices.Contains(fired, pDisk.ID) || !slices.Contains(fired, pCPU.ID) {
		t.Fatalf("fired = %v, want only pDisk (%s) and pCPU (%s)", fired, pDisk.ID, pCPU.ID)
	}
	if countScheduledSnapshotOps(t, h.Pool, pIdle.ID) != 0 {
		t.Fatal("idle project must not take a scheduled snapshot")
	}
	if countScheduledSnapshotOps(t, h.Pool, pRest.ID) != 0 {
		t.Fatal("continuously resting project must not take a scheduled snapshot")
	}
}

// TestSchedulerSkipsOwnedHost verifies local-only owned hosts are never touched
// by the active off-site scheduler (DECISIONS I-3047).
func TestSchedulerSkipsOwnedHost(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("own-host-user")
	p := h.CreateRunning(u, "mac-box")

	ownHostID := store.NewID()
	if _, err := h.Pool.Exec(h.Ctx, `
		insert into hosts (id, name, state, owner_account_id, mem_bytes, free_mem_bytes, last_heartbeat_at)
		values ($1, 'my-mac', 'ready', $2, 64::bigint<<30, 56::bigint<<30, now())`, ownHostID, u.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := h.Pool.Exec(h.Ctx, "update projects set host_id = $2, started_at = $3 where id = $1", p.ID, ownHostID, now.Add(-6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	insertSample(t, h.Pool, p.ID, sampleOpts{
		ts:          now.Add(-1 * time.Hour),
		sshSessions: 2,
		agents:      []map[string]any{{"name": "claude", "state": "working"}},
	})

	sched := snapshots.NewScheduler(h.Pool, h.Engine, h.Log)
	sched.Now = func() time.Time { return now }
	got, err := sched.Once(h.Ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("owned host project enqueued=%v err=%v, want none", got, err)
	}
}

// TestSchedulerStaggersOnePerHostPerTick verifies at most one scheduled
// snapshot is enqueued per host per tick and while another scheduled snapshot
// is in flight on that host.
func TestSchedulerStaggersOnePerHostPerTick(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("stagger")
	p1 := h.CreateRunning(u, "stagger-1")
	p2 := h.CreateRunning(u, "stagger-2")

	now := time.Now().UTC().Truncate(time.Second)
	setStartedAt(t, h.Pool, p1.ID, now.Add(-5*time.Hour))
	setStartedAt(t, h.Pool, p2.ID, now.Add(-4*time.Hour-10*time.Minute))
	insertSample(t, h.Pool, p1.ID, sampleOpts{ts: now.Add(-1 * time.Hour), sshSessions: 1})
	insertSample(t, h.Pool, p2.ID, sampleOpts{ts: now.Add(-1 * time.Hour), sshSessions: 1})

	// Use an undriven engine so the first scheduled op stays pending while we
	// verify the host-level stagger on a second Once call.
	staggerEngine := ops.New(h.Pool, h.HostMgr, h.CA, h.Secrets, h.Logs, h.Events, h.Metrics, h.Log, ops.Config{})
	sched := snapshots.NewScheduler(h.Pool, staggerEngine, h.Log)
	sched.Now = func() time.Time { return now }

	// Tick 1: only p1 (oldest baseline) is enqueued.
	got, err := sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != p1.ID {
		t.Fatalf("tick 1: enqueued=%v err=%v, want [%s]", got, err, p1.ID)
	}

	// Tick 2 while p1's scheduled snapshot op is still pending on the same host: 0 enqueued.
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("tick 2 while p1 in flight: enqueued=%v err=%v, want none", got, err)
	}

	// Let the live engine finish p1's op.
	h.Engine.Kick()
	if op := h.WaitOp(latestOpForProject(t, h.Pool, p1.ID)); op.State != "done" {
		t.Fatalf("p1 snapshot failed: %+v", op.Error)
	}

	// Tick 3: host is now clear, so p2 is enqueued.
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != p2.ID {
		t.Fatalf("tick 3 after p1 done: enqueued=%v err=%v, want [%s]", got, err, p2.ID)
	}
}

// TestSchedulerUnchangedCheckUpdatesBaselineAndPreventsRetrigger verifies that
// when hostd returns Unchanged=true on a scheduled snapshot, ops updates
// projects.last_snapshot_check_at without inserting a duplicate snapshot row,
// preventing the scheduler from re-checking every 15 minutes.
func TestSchedulerUnchangedCheckUpdatesBaselineAndPreventsRetrigger(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("unchanged-sched")
	p := h.CreateRunning(u, "unchanged-box")

	now := time.Now().UTC().Truncate(time.Second)
	setStartedAt(t, h.Pool, p.ID, now.Add(-5*time.Hour))
	insertSample(t, h.Pool, p.ID, sampleOpts{ts: now.Add(-2 * time.Hour), sshSessions: 1})

	h.Fake.SetSnapshotUnchanged(true)
	sched := snapshots.NewScheduler(h.Pool, h.Engine, h.Log)
	sched.Now = func() time.Time { return now }

	got, err := sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != p.ID {
		t.Fatalf("first tick: enqueued=%v err=%v, want [%s]", got, err, p.ID)
	}
	op := h.WaitOp(latestOpForProject(t, h.Pool, p.ID))
	if op.State != "done" {
		t.Fatalf("unchanged snapshot op failed: %+v", op.Error)
	}
	if unchanged, _ := op.Result["unchanged"].(bool); !unchanged {
		t.Fatalf("expected result.unchanged=true, got %+v", op.Result)
	}

	snaps, err := store.ListSnapshots(h.Ctx, h.Pool, p.ID)
	if err != nil || len(snaps) != 0 {
		t.Fatalf("unchanged check must not insert snapshot row: %+v %v", snaps, err)
	}
	proj := h.Project(p.ID)
	if proj.LastSnapshotCheckAt == nil {
		t.Fatal("projects.last_snapshot_check_at was not updated after unchanged snapshot")
	}

	// 15 minutes later (even with new activity): skipped because baseline moved to last_snapshot_check_at.
	checkAt := *proj.LastSnapshotCheckAt
	insertSample(t, h.Pool, p.ID, sampleOpts{ts: checkAt.Add(5 * time.Minute), sshSessions: 1})
	sched.Now = func() time.Time { return checkAt.Add(15 * time.Minute) }
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("15m after unchanged check: enqueued=%v err=%v, want none", got, err)
	}

	// 4h05m after last_snapshot_check_at with activity since checkAt: fires again.
	sched.Now = func() time.Time { return checkAt.Add(4*time.Hour + 5*time.Minute) }
	got, err = sched.Once(h.Ctx)
	if err != nil || len(got) != 1 || got[0] != p.ID {
		t.Fatalf("4h05m after unchanged check: enqueued=%v err=%v, want [%s]", got, err, p.ID)
	}
}
