package ops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
)

// refuseThaw is a plan with no memory left: every thaw is refused, as
// billing.Gate.Thaw refuses one with the start's sentence.
type refuseThaw struct{ asked int }

type planFull struct{}

func (planFull) Error() string { return "payment_required: full" }
func (planFull) PaymentRequired() string {
	return "Your Solo plan runs 8 GB at once and api is using it. Stop it, or upgrade at https://repose.run/billing."
}

func (r *refuseThaw) Thaw(context.Context, uuid.UUID) error { r.asked++; return planFull{} }

// A frozen machine's wake passes the plan's memory gate (DECISIONS
// I-1934): an op that needs the machine awake fails with the gate's
// sentence and never sends the wake; a stop or a destroy is never
// refused for it, since it frees the memory.
func TestAWakeRefusedForPlanMemory(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	gate := &refuseThaw{}
	h.Engine.SetThawer(gate)
	u := h.NewUser("ada-thaw")
	p := h.CreateRunning(u, "thaw-app")
	pid := p.ID

	rest(t, h, pid)
	n := len(h.Fake.Commands())
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindApply, ProjectID: &pid, Phases: ops.PlanApply()}))
	if op.State != "error" || op.Error["code"] != ops.CodePaymentRequired || op.Error["message"] != (planFull{}).PaymentRequired() {
		t.Fatalf("apply on a frozen machine, plan full: state %s error %+v", op.State, op.Error)
	}
	if got := wakeKinds(commandsSince(h, n)); got != "" {
		t.Fatalf("commands %q sent past a refused thaw", got)
	}
	if p := h.Project(pid); p.State != "running" || p.RestingSince == nil {
		t.Fatalf("after the refusal: state %s resting_since %v, want it as it was", p.State, p.RestingSince)
	}

	// The engine's own wake (a user route in the http process): the
	// refusal comes back as the gate gave it, before any op.
	if _, err := h.Engine.Wake(h.Ctx, pid, "cli"); !errors.As(err, new(planFull)) {
		t.Fatalf("Engine.Wake: %v, want the gate's refusal", err)
	}

	// A stop is not asked: it wakes, stops, and frees the memory.
	asked := gate.asked
	n = len(h.Fake.Commands())
	op = h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindStop, ProjectID: &pid, Params: map[string]any{"snapshot": false}, Phases: ops.PlanStop()}))
	if op.State != "done" {
		t.Fatalf("stop: state %s error %+v", op.State, op.Error)
	}
	if got := wakeKinds(commandsSince(h, n)); got != "WakeGuest,StopGuest" {
		t.Fatalf("stop commands %s", got)
	}
	if gate.asked != asked {
		t.Fatal("a stop asked the plan's memory gate")
	}
}
