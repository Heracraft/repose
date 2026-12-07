package httpapi_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/triggerrun"
)

// A delivery the edge held for a starting machine was answered 202, so
// its sender never retries it. When the edge could not deliver it after
// all (the receiver never answered, the machine never ran), the run is
// failed and notifies, where an ordinary refusal is a quiet skip the
// sender retries past (day-2 review of I-2014).
func TestAHeldDeliveryThatNeverRanIsAFailedRun(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-held", "held")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = $1", "sub-held").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, "held-one")
	for _, name := range []string{"held", "plain"} {
		if r := e.do(t, tok, "POST", "/projects/"+p.ID.String()+"/triggers", map[string]any{
			"name": name, "kind": "route", "route": name, "prompt_path": "p.md",
		}); r.status != 201 {
			t.Fatalf("add %s: %d %s", name, r.status, r.raw)
		}
	}
	route := func(name string) string {
		var id string
		if err := e.h.Pool.QueryRow(e.h.Ctx, `select route_id::text from triggers where project_id = $1 and name = $2`,
			p.ID, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	at := time.Now().UTC()
	if r := e.internalDo(t, "POST", "/internal/webhook-deliveries?held=1", map[string]any{"deliveries": []map[string]any{
		{"route_id": route("held"), "at": at, "status": 502, "outcome": "no_listener", "duration_ms": 1},
	}}); r.status != 204 {
		t.Fatalf("held batch: %d %s", r.status, r.raw)
	}
	if r := e.internalDo(t, "POST", "/internal/webhook-deliveries", map[string]any{"deliveries": []map[string]any{
		{"route_id": route("plain"), "at": at, "status": 502, "outcome": "no_listener", "duration_ms": 1},
	}}); r.status != 204 {
		t.Fatalf("plain batch: %d %s", r.status, r.raw)
	}
	state := func(name string) (string, string) {
		var st, reason string
		if err := e.h.Pool.QueryRow(e.h.Ctx, `select state, coalesce(reason, '') from trigger_runs
			where project_id = $1 and trigger_name = $2`, p.ID, name).Scan(&st, &reason); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return st, reason
	}
	if st, reason := state("held"); st != triggerrun.StateFailed || reason != triggerrun.ReasonError {
		t.Errorf("the held delivery's run is %s/%s, want failed/error", st, reason)
	}
	if st, _ := state("plain"); st != triggerrun.StateSkipped {
		t.Errorf("a refused delivery's run is %s, want skipped", st)
	}
}
