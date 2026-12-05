package triggers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/triggers"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/triggerrun"
)

// fullPlan is resting.Service.Wake answering a frozen machine whose plan
// has no memory left: billing.Gate.Thaw's refusal.
type fullPlan struct{}

func (fullPlan) Error() string { return "payment_required: full" }
func (fullPlan) PaymentRequired() string {
	return "Your Solo plan runs 8 GB at once and api is using it."
}

type refusingWaker struct{ n int }

func (w *refusingWaker) Wake(context.Context, uuid.UUID, string) (*hostdv1.WakeResult, error) {
	w.n++
	return nil, fullPlan{}
}

// A fire on a frozen machine whose plan's memory is in use fails, with the
// plan_limit reason and the failed run's one notification (DECISIONS
// I-1934), and never reaches the host, which would wake the machine
// itself to take it.
func TestAFireOnAFrozenMachineWithAFullPlanFails(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	h.Triggers.SetEvents(h.Events)
	u := h.NewUser("thawfire")
	p := h.CreateRunning(u, "box")
	if _, err := h.Pool.Exec(h.Ctx, "update projects set resting_since = now() where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Triggers.Put(h.Ctx, u.ID, p.ID, p.Class, triggers.Input{
		Name: "nightly", Kind: triggers.KindRoute, Route: "r", PromptPath: strp("a.md"),
	}); err != nil {
		t.Fatal(err)
	}
	run, err := h.Triggers.Fire(h.Ctx, p.ID, "nightly", triggers.FireOpts{Source: triggerrun.SourceHand})
	if err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	w := &refusingWaker{}
	clock := triggers.NewClock(h.Triggers, snd, h.Log)
	clock.Metrics = h.Metrics
	clock.Wake = w
	if err := clock.Once(h.Ctx); err != nil {
		t.Fatal(err)
	}
	if w.n != 1 || len(snd.sent) != 0 {
		t.Fatalf("wakes %d, commands sent %d; want one refused wake and nothing sent", w.n, len(snd.sent))
	}
	var state, reason string
	if err := h.Pool.QueryRow(h.Ctx, "select state, coalesce(reason, '') from trigger_runs where id = $1", run.ID).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != triggerrun.StateFailed || reason != triggerrun.ReasonPlanLimit {
		t.Fatalf("run %s (%s), want failed (plan_limit)", state, reason)
	}
	var failed int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from events where project_id = $1 and kind = 'trigger_failed'", p.ID).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != 1 {
		t.Fatalf("trigger_failed events %d, want 1", failed)
	}
}

// A webhook delivery the edge refused for the same reason fails the
// trigger's run for that hour: one row and one notification, however
// often the sender retries.
func TestAPlanLimitDeliveryFailsTheRunOncePerHour(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	h.Triggers.SetEvents(h.Events)
	u := h.NewUser("thawhook")
	p := h.CreateRunning(u, "box")
	tr, _, err := h.Triggers.Put(h.Ctx, u.ID, p.ID, p.Class, triggers.Input{
		Name: "gh", Kind: triggers.KindRoute, Route: "gh", PromptPath: strp("a.md"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if tr.RouteID == nil {
		t.Fatal("the trigger has no route")
	}
	at := time.Now()
	for i := 0; i < 3; i++ {
		if err := h.Triggers.SkipFromDelivery(h.Ctx, *tr.RouteID, "plan_limit", at); err != nil {
			t.Fatal(err)
		}
	}
	var state string
	var skips int
	if err := h.Pool.QueryRow(h.Ctx, "select state, skips from trigger_runs where trigger_id = $1 and reason = 'plan_limit'", tr.ID).Scan(&state, &skips); err != nil {
		t.Fatal(err)
	}
	if state != triggerrun.StateFailed || skips < 2 {
		t.Fatalf("row %s with %d folded, want failed with the retries folded", state, skips)
	}
	var failed int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from events where project_id = $1 and kind = 'trigger_failed'", p.ID).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != 1 {
		t.Fatalf("trigger_failed events %d, want 1", failed)
	}
}
