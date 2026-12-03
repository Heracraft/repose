package billing_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
)

// rest marks a running machine resting since an hour ago, with the tier
// its latest resting sample set (DECISIONS I-1934): "" leaves the tier
// unknown, as a hostd older than I-1818 does; stale sets it before the
// rest began, as a tier from an earlier rest.
func rest(t *testing.T, pool *db.Pool, id uuid.UUID, tier string, stale bool) {
	t.Helper()
	since := time.Now().Add(-time.Hour)
	tierAt := since.Add(time.Minute)
	if stale {
		tierAt = since.Add(-time.Minute)
	}
	var tierArg any
	if tier != "" {
		tierArg = tier
	}
	if _, err := pool.Exec(context.Background(), `update projects set state = 'running', resting_since = $2, resting_tier = $3, resting_tier_at = $4 where id = $1`,
		id, since, tierArg, tierAt); err != nil {
		t.Fatal(err)
	}
}

func runningGB(t *testing.T, pool *db.Pool, a account) int {
	t.Helper()
	_, gb, err := billing.RunningMemory(context.Background(), pool, a.UserID, uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	return gb
}

// A paused machine holds the plan's memory and a frozen one does not
// (the owner's ruling, I-1934); a tier the api cannot vouch for counts.
func TestFrozenMachinesHoldNoPlanMemory(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	a := seedAccount(t, pool, "solo", "active", "large", "running")

	for _, c := range []struct {
		name  string
		tier  string
		stale bool
		want  int
	}{
		{"paused", "paused", false, 8},
		{"unknown tier", "", false, 8},
		{"frozen in an earlier rest", "frozen", true, 8},
		{"frozen", "frozen", false, 0},
	} {
		rest(t, pool, a.ProjectID, c.tier, c.stale)
		if got := runningGB(t, pool, a); got != c.want {
			t.Errorf("%s: running %d GB, want %d", c.name, got, c.want)
		}
	}
	frozen, err := billing.FrozenMachines(ctx, pool, a.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(frozen) != 1 || frozen[0].ID != a.ProjectID {
		t.Fatalf("frozen machines %+v, want the one", frozen)
	}
	// GET /billing's usage says the same: 0 GB running, the machine
	// listed as frozen.
	u, err := billing.LoadUsage(ctx, pool, a.UserID, billing.Solo, a.Period)
	if err != nil {
		t.Fatal(err)
	}
	j := u.JSON()
	if j["running_gb"] != 0 || len(j["frozen"].([]string)) != 1 {
		t.Fatalf("usage %v", j)
	}
	// With the memory free, a start of another large fits.
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	if err := g.Check(ctx, user(t, pool, a), billing.Request{Class: "large"}); err != nil {
		t.Fatalf("a start beside a frozen machine: %v", err)
	}
}

// The thaw passes the start's memory gate: refused with the start's
// sentence when the plan is full, through when there is room, and a
// thaw that passes counts the machine at once.
func TestThawIsGatedOnPlanMemory(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	rest(t, pool, a.ProjectID, "frozen", false)
	other := addProject(t, pool, a, "api", "large", "running", 40<<30)

	err := g.Thaw(ctx, a.ProjectID)
	r := refusal(t, err)
	if r.Reason != billing.ReasonPlanLimit || r.Message != billing.PlanLimitMessage(billing.Solo, "large", []string{"api"}, "https://repose.run/billing") {
		t.Fatalf("refusal %+v", r)
	}
	if got := runningGB(t, pool, a); got != 8 {
		t.Fatalf("a refused thaw changed the count: %d GB", got)
	}

	// The other machine stops: the thaw passes and claims the memory.
	if _, err := pool.Exec(ctx, "update projects set state = 'stopped' where id = $1", other); err != nil {
		t.Fatal(err)
	}
	if err := g.Thaw(ctx, a.ProjectID); err != nil {
		t.Fatalf("thaw with room: %v", err)
	}
	if got := runningGB(t, pool, a); got != 8 {
		t.Fatalf("after the thaw %d GB running, want 8: it counts from the claim", got)
	}
	// A start of the other one is now refused for the thawed machine.
	r = refusal(t, g.Check(ctx, user(t, pool, a), billing.Request{Class: "large", Project: other}))
	if r.Reason != billing.ReasonPlanLimit {
		t.Fatalf("start after the thaw: %+v", r)
	}

	// A paused machine is not asked: it holds its memory already.
	b := seedAccount(t, pool, "solo", "active", "large", "running")
	rest(t, pool, b.ProjectID, "paused", false)
	addProject(t, pool, b, "web", "large", "running", 40<<30)
	if err := g.Thaw(ctx, b.ProjectID); err != nil {
		t.Fatalf("wake of a paused machine: %v", err)
	}
}

// A late sample that says frozen cannot undo a thaw's claim (the ingest's
// rule, mirrored here): it is older than the claim.
func TestALateSampleDoesNotUndoAThaw(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	rest(t, pool, a.ProjectID, "frozen", false)
	if err := g.Thaw(ctx, a.ProjectID); err != nil {
		t.Fatal(err)
	}
	late := time.Now().Add(-30 * time.Second)
	if _, err := pool.Exec(ctx, `update projects set resting_tier = 'frozen', resting_tier_at = $2
		where id = $1 and resting_since is not null and resting_since <= $2
		  and (resting_tier_at is null or resting_tier_at < $2)`, a.ProjectID, late); err != nil {
		t.Fatal(err)
	}
	if got := runningGB(t, pool, a); got != 8 {
		t.Fatalf("a sample from before the thaw undid it: %d GB", got)
	}
}

// Two thaws at once on a plan with room for one: exactly one passes.
func TestTwoThawsAtOnceOnlyOnePasses(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	rest(t, pool, a.ProjectID, "frozen", false)
	c := addProject(t, pool, a, "api", "large", "running", 40<<30)
	rest(t, pool, c, "frozen", false)

	for round := 0; round < 5; round++ {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, id := range []uuid.UUID{a.ProjectID, c} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = g.Thaw(ctx, id)
			}()
		}
		wg.Wait()
		passed, refused := 0, 0
		for _, err := range errs {
			var r *billing.Refusal
			switch {
			case err == nil:
				passed++
			case errors.As(err, &r):
				refused++
			default:
				t.Fatal(err)
			}
		}
		if passed != 1 || refused != 1 {
			t.Fatalf("round %d: %d passed, %d refused; want one each", round, passed, refused)
		}
		rest(t, pool, a.ProjectID, "frozen", false)
		rest(t, pool, c, "frozen", false)
	}
}

// An exempt account and a gate that does not enforce let every thaw
// through; the thaw still claims, so the count stays right.
func TestThawOfAnExemptAccount(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	rest(t, pool, a.ProjectID, "frozen", false)
	addProject(t, pool, a, "api", "large", "running", 40<<30)
	if _, err := pool.Exec(ctx, "update users set billing_status = 'exempt' where id = $1", a.UserID); err != nil {
		t.Fatal(err)
	}
	if err := g.Thaw(ctx, a.ProjectID); err != nil {
		t.Fatalf("exempt thaw: %v", err)
	}
	if got := runningGB(t, pool, a); got != 16 {
		t.Fatalf("%d GB running after the thaw, want 16", got)
	}
}

// A start counts from the moment it is queued (I-1934): a thaw that takes
// the lock after it sees the stopped machine with its start open, not a
// stopped machine holding nothing.
func TestAQueuedStartCountsBeforeItRuns(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	a := seedAccount(t, pool, "solo", "active", "large", "running")
	rest(t, pool, a.ProjectID, "frozen", false)
	other := addProject(t, pool, a, "api", "large", "stopped", 40<<30)
	if _, err := pool.Exec(ctx, "insert into ops (id, project_id, kind, state) values ($1, $2, 'start', 'pending')", uuid.New(), other); err != nil {
		t.Fatal(err)
	}
	if got := runningGB(t, pool, a); got != 8 {
		t.Fatalf("%d GB with a start queued, want 8", got)
	}
	if r := refusal(t, g.Thaw(ctx, a.ProjectID)); r.Reason != billing.ReasonPlanLimit {
		t.Fatalf("thaw beside a queued start: %+v", r)
	}
}
