package httpapi_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/billing"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// fullPlanWaker is a wake the plan's memory gate refuses
// (billing.Gate.Thaw, DECISIONS I-1934).
type fullPlanWaker struct{}

var fullPlanRefusal = &billing.Refusal{Reason: billing.ReasonPlanLimit,
	Message: billing.PlanLimitMessage(billing.Solo, "large", []string{"api"}, "https://repose.run/billing"),
	Detail:  map[string]any{"reason": billing.ReasonPlanLimit, "plan": "solo", "projects": []string{"api"}}}

func (fullPlanWaker) Wake(context.Context, uuid.UUID, string) (*hostdv1.WakeResult, error) {
	return nil, fullPlanRefusal
}

// A frozen machine's wake refused for the plan's memory answers as a
// refused start does: 402 payment_required, detail.reason plan_limit and
// the gate's sentence, on the user's wake route and on the gateway's.
func TestAThawRefusedForPlanMemoryIsPaymentRequired(t *testing.T) {
	r := newRestingEnv(t, "thawfull")
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	r.e.h.Resting.Thaw = func(context.Context, uuid.UUID) error { return fullPlanRefusal }
	res := r.e.internalDo(t, "POST", "/internal/wake", map[string]any{"project_id": r.p.ID.String(), "reason": "connect"})
	errObj, _ := res.body["error"].(map[string]any)
	detail, _ := errObj["detail"].(map[string]any)
	if res.status != 402 || errObj["code"] != "payment_required" || errObj["message"] != fullPlanRefusal.Message || detail["reason"] != "plan_limit" {
		t.Fatalf("internal wake: %d %s", res.status, res.raw)
	}

	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		d.UserWake = fullPlanWaker{}
	})
	tok := e.signIn(t, "sub-thawcli", "thawcli")
	c := e.do(t, tok, "POST", "/projects", map[string]any{"name": "cold", "class": "small"})
	pid := c.body["id"].(string)
	if op := e.waitOp(t, c); op.State != "done" {
		t.Fatalf("create: %+v", op.Error)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set resting_since = now() where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	w := e.do(t, tok, "POST", "/projects/"+pid+"/wake", nil)
	errObj, _ = w.body["error"].(map[string]any)
	if w.status != 402 || errObj["code"] != "payment_required" || errObj["message"] != fullPlanRefusal.Message {
		t.Fatalf("user wake: %d %s", w.status, w.raw)
	}
}
