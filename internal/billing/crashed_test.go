package billing_test

import (
	"context"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// A machine that keeps crashing is down, and its host boots it again by
// itself: it keeps its place in the plan, and a billing stop takes it
// (I-2683). One its host has given up holds nothing.
func TestACrashedMachineThatComesBackCounts(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	a := seedAccount(t, pool, "solo", "active", "large", "running") // 8 GB, all of the plan
	host := store.NewID()
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, region, state) values ($1, 'h', 'r', 'ready')", host); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set host_id = $1 where id = $2", host, a.ProjectID); err != nil {
		t.Fatal(err)
	}
	p, err := store.GetProject(ctx, pool, a.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	ing := events.New(pool, metrics.NewNop(), quiet())
	f := newFakePolar()
	defer f.Close()
	g := newGate(pool, f)
	says := func(id, reason string, wantGB int) {
		t.Helper()
		if !ing.OnEvent(ctx, host, &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: p.GuestID.String(), State: "error", Reason: reason}}}) {
			t.Fatal("not acked")
		}
		if got := runningGB(t, pool, a); got != wantGB {
			t.Fatalf("%s: %d GB of the plan held, want %d", reason, got, wantGB)
		}
		if err := g.Check(ctx, user(t, pool, a), billing.Request{Class: "large"}); (err != nil) != (wantGB == 8) {
			t.Fatalf("%s: a second large: %v", reason, err)
		}
	}
	says("e1", events.CrashLoopReason, 8)
	says("e2", events.CrashGaveUpReason, 0)
	says("e3", events.CrashedAgainReason, 8)

	if _, err := pool.Exec(ctx, "update users set billing_status = 'past_due', past_due_since = now() - interval '4 days' where id = $1", a.UserID); err != nil {
		t.Fatal(err)
	}
	stop := &stopRecorder{}
	res, err := billing.NewDunning(pool, stop, nil, testConfig(f), metrics.NewNop(), quiet()).Run(ctx)
	if err != nil || len(res.Suspended) != 1 || len(res.Suspended[0].Projects) != 1 {
		t.Fatalf("a failed payment left the crashed machine to come back: %+v, %v", res.Suspended, err)
	}
}
