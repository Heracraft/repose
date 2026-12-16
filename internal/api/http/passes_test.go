package httpapi_test

import (
	"testing"
	"time"

	"github.com/heracraft/repose/internal/billing"
)

func TestPublicPassPreviewAndRedeemWorkflow(t *testing.T) {
	e := newHTTPProcessEnv(t, &fakeRelay{})
	ctx := e.h.Ctx

	// Mint a single-use Plus pass with an operator note (must never leak publicly).
	p, err := billing.CreatePass(ctx, e.h.Pool, billing.CreatePassParams{
		Code:      "tim-plus-14",
		Plan:      "plus",
		Days:      14,
		MaxUses:   1,
		Note:      "PRIVATE OPERATOR NOTE",
		CreatedBy: "admin:founder",
	})
	if err != nil {
		t.Fatalf("CreatePass: %v", err)
	}

	// Unauthenticated preview returns plan figures and status, never operator note.
	r := e.do(t, "", "GET", "/public/passes/"+p.Code, nil)
	if r.status != 200 || r.body["status"] != "available" || r.body["plan"] != "plus" ||
		r.body["memory_gb"] != float64(16) || r.body["disk_gb"] != float64(250) || r.body["egress_gb"] != float64(2000) {
		t.Fatalf("public pass preview: %d %s", r.status, r.raw)
	}
	if _, leaked := r.body["note"]; leaked {
		t.Fatalf("public pass preview leaked operator note: %s", r.raw)
	}
	if _, leaked := r.body["uses_count"]; leaked {
		t.Fatalf("public pass preview leaked uses_count: %s", r.raw)
	}

	// Unknown code answers 200 with status not_found.
	r = e.do(t, "", "GET", "/public/passes/does-not-exist", nil)
	if r.status != 200 || r.body["status"] != "not_found" {
		t.Fatalf("unknown public pass: %d %s", r.status, r.raw)
	}

	// Fresh account with no plan signs in and redeems the pass.
	tok := e.signIn(t, "sub-pass-alice", "pass-alice")
	e.subscribe(t, "sub-pass-alice", "")

	// Before redeem: creating a hosted machine is refused with subscription_required.
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "before-pass", "class": "large"})
	if r.status != 402 || detailOf(t, r)["reason"] != "subscription_required" {
		t.Fatalf("create before pass: %d %s", r.status, r.raw)
	}

	// Redeem succeeds.
	r = e.do(t, tok, "POST", "/billing/passes/redeem", map[string]any{"code": p.Code})
	if r.status != 200 {
		t.Fatalf("redeem pass: %d %s", r.status, r.raw)
	}
	passObj, _ := r.body["pass"].(map[string]any)
	if passObj["plan"] != "plus" || passObj["active"] != true || passObj["seats"] != float64(2) {
		t.Fatalf("redeem response: %s", r.raw)
	}

	// /me now reports billing.pass and Plus limits (16 GB RAM, 250 GB disk, 2000 GB egress, xl=1).
	me := e.do(t, tok, "GET", "/me", nil)
	if me.status != 200 {
		t.Fatalf("GET /me: %d %s", me.status, me.raw)
	}
	lim, _ := me.body["limits"].(map[string]any)
	if lim["memory_gb"] != float64(16) || lim["disk_gb"] != float64(250) || lim["egress_gb"] != float64(2000) || lim["xl"] != float64(1) {
		t.Fatalf("/me limits under Plus pass: %v", lim)
	}

	// Hosted create with xl (16 GB) now succeeds!
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "pass-xl", "class": "xl"})
	if r.status != 201 {
		t.Fatalf("create xl under Plus pass: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}

	// Second machine (tiny, 2 GB -> 18 GB > 16 GB) is refused by the gate with plan_limit!
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "over-limit", "class": "tiny"})
	if r.status != 402 || detailOf(t, r)["reason"] != "plan_limit" {
		t.Fatalf("over-limit under Plus pass: %d %s", r.status, r.raw)
	}

	// Public preview now shows exhausted, and a second user cannot redeem it.
	r = e.do(t, "", "GET", "/public/passes/"+p.Code, nil)
	if r.status != 200 || r.body["status"] != "exhausted" {
		t.Fatalf("exhausted preview: %d %s", r.status, r.raw)
	}
	bobTok := e.signIn(t, "sub-pass-bob", "pass-bob")
	e.subscribe(t, "sub-pass-bob", "")
	r = e.do(t, bobTok, "POST", "/billing/passes/redeem", map[string]any{"code": p.Code})
	if r.status != 409 || detailOf(t, r)["reason"] != "exhausted" {
		t.Fatalf("bob redeem exhausted pass: %d %s", r.status, r.raw)
	}

	// Already subscribed user cannot redeem an available pass.
	p2, err := billing.CreatePass(ctx, e.h.Pool, billing.CreatePassParams{Plan: "pro", Days: 14, CreatedBy: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	paidTok := e.signIn(t, "sub-pass-paid", "pass-paid") // signIn subscribes to Plus
	r = e.do(t, paidTok, "POST", "/billing/passes/redeem", map[string]any{"code": p2.Code})
	if r.status != 409 || detailOf(t, r)["reason"] != "subscribed" {
		t.Fatalf("subscribed user redeem: %d %s", r.status, r.raw)
	}

	// Expired code cannot be redeemed.
	past := time.Now().Add(-time.Hour)
	pExp, err := billing.CreatePass(ctx, e.h.Pool, billing.CreatePassParams{Plan: "solo", Days: 7, ExpiresAt: &past, CreatedBy: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "", "GET", "/public/passes/"+pExp.Code, nil)
	if r.status != 200 || r.body["status"] != "expired" {
		t.Fatalf("expired preview: %d %s", r.status, r.raw)
	}
	r = e.do(t, bobTok, "POST", "/billing/passes/redeem", map[string]any{"code": pExp.Code})
	if r.status != 409 || detailOf(t, r)["reason"] != "expired" {
		t.Fatalf("expired redeem: %d %s", r.status, r.raw)
	}
}
