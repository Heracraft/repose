package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/waitlist"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/obs"
)

func errDetail(r resp, key string) string {
	e, _ := r.body["error"].(map[string]any)
	d, _ := e["detail"].(map[string]any)
	s, _ := d[key].(string)
	return s
}

func errMessage(r resp) string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["message"].(string)
	return s
}

// The compute gate at every call site (api.md's payment_required table):
// start, create, restore, snapshot restore, class change and volume
// growth; each refusal carries the reason and the whole sentence, and an
// exempt account passes everything (I-16).
func TestBillingGateBlocksCompute(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-gate", "gate-dev")
	e.subscribe(t, "sub-gate", "solo")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "gated", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	// Running large on Solo: a second machine is plan_limit, naming it.
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "second", "class": "small"})
	if r.status != 402 || errDetail(r, "reason") != "plan_limit" || errMessage(r) != "Your Solo plan runs 8 GB at once and gated is using it. Stop it, or upgrade at https://repose.run/billing." {
		t.Fatalf("plan_limit on create: %d %s", r.status, r.raw)
	}
	stop := e.do(t, tok, "POST", "/projects/"+pid+"/stop", map[string]any{"snapshot": true})
	if stop.status != 202 && stop.status != 200 {
		t.Fatalf("stop: %d %s", stop.status, stop.raw)
	}
	e.waitOp(t, stop)
	// Class change to xl on Solo: plan_limit (xl needs Plus).
	r = e.do(t, tok, "PATCH", "/projects/"+pid, map[string]any{"class": "xl"})
	if r.status != 402 || errDetail(r, "reason") != "plan_limit" || !strings.Contains(errMessage(r), "an xl machine needs 16 GB. Upgrade to Plus") {
		t.Fatalf("xl on solo: %d %s", r.status, r.raw)
	}
	// The plan's disk counts what the projects hold (I-585). One disk may
	// be at most the plan's whole 100 GB.
	r = e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(200) << 30})
	if r.status != 402 || errDetail(r, "reason") != "disk_limit" || !strings.Contains(errMessage(r), "Your Solo plan has 100 GB of disk, so one project's disk can be at most 100 GB.") {
		t.Fatalf("disk_limit on resize: %d %s", r.status, r.raw)
	}
	// Projects holding 99.5 GB: a new project's first gigabyte is refused.
	// disk_held_at ahead of the fake host's samples keeps them from
	// replacing the figure.
	setHeld := func(bytes int64) {
		t.Helper()
		if _, err := e.h.Pool.Exec(ctx, "update projects set disk_held_bytes = $2, disk_held_at = now() + interval '1 day' where id = $1", pid, bytes); err != nil {
			t.Fatal(err)
		}
	}
	setHeld(99<<30 + 1<<29)
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "fat", "class": "small"})
	if r.status != 402 || errDetail(r, "reason") != "disk_limit" || !strings.Contains(errMessage(r), "Your projects hold 99.5 GB and your Solo plan has 100 GB of disk; this needs about 1 GB more.") {
		t.Fatalf("disk_limit on create: %d %s", r.status, r.raw)
	}
	// Over the plan, growing a disk is refused too.
	setHeld(120 << 30)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/resize", map[string]any{"volume_bytes": int64(60) << 30})
	if r.status != 402 || errDetail(r, "reason") != "disk_limit" || !strings.Contains(errMessage(r), "Your projects hold 120 GB") {
		t.Fatalf("disk_limit on resize while over: %d %s", r.status, r.raw)
	}
	setHeld(5 << 30)
	// Egress past four times the allowance: egress_limit until period_end.
	var periodStart, periodEnd time.Time
	if err := e.h.Pool.QueryRow(ctx, "select period_start, period_end from subscriptions where id = 'sub_sub-gate'").Scan(&periodStart, &periodEnd); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, `insert into usage_hours (project_id, hour, class, running_seconds, gb_alloc, egress_bytes, cost_cents, period_start, period_end, price_version)
		values ($1, $2, 'large', 3600, 40, $3, 0, $2, $4, 'plan-v1')`, pid, periodStart, int64(4000)<<30, periodEnd); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if r.status != 402 || errDetail(r, "reason") != "egress_limit" || !strings.Contains(errMessage(r), "four times the Solo plan's 1000 GB allowance") {
		t.Fatalf("egress_limit: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(ctx, "delete from usage_hours where project_id = $1", pid); err != nil {
		t.Fatal(err)
	}
	// past_due, suspended, and no subscription at all.
	for _, c := range []struct {
		name, update, reason, message string
	}{
		{"past due", "billing_status = 'past_due'", "past_due", "Your last payment failed. Update your card at https://repose.run/billing to start machines again."},
		{"suspended", "billing_status = 'suspended', suspended_at = now(), suspended_reason = 'billing'", "suspended", "Your account is suspended. Pay at https://repose.run/billing to lift it, or email support."},
	} {
		if _, err := e.h.Pool.Exec(ctx, "update users set "+c.update+" where logto_sub = 'sub-gate'"); err != nil {
			t.Fatal(err)
		}
		r := e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
		if c.reason == "suspended" {
			// A suspended account gets 402 suspended everywhere but /me,
			// /billing and the portal (api.md, I-600).
			if r.status != http.StatusPaymentRequired || errDetail(r, "reason") != c.reason || errMessage(r) != c.message {
				t.Errorf("%s on start: %d %s", c.name, r.status, r.raw)
			}
			if r := e.do(t, tok, "GET", "/me", nil); r.status != 200 {
				t.Errorf("suspended GET /me: %d", r.status)
			}
			if r := e.do(t, tok, "GET", "/billing", nil); r.status != 503 || errCode(r) != "billing_disabled" {
				t.Errorf("suspended GET /billing reaches the route: %d %s", r.status, r.raw)
			}
			if r := e.do(t, tok, "POST", "/billing/portal", nil); r.status != 503 {
				t.Errorf("suspended POST /billing/portal reaches the route: %d %s", r.status, r.raw)
			}
			if r := e.do(t, tok, "GET", "/projects", nil); r.status != http.StatusPaymentRequired || errDetail(r, "reason") != "suspended" {
				t.Errorf("suspended GET /projects: %d", r.status)
			}
			continue
		}
		if r.status != http.StatusPaymentRequired || errCode(r) != "payment_required" || errDetail(r, "reason") != c.reason || errMessage(r) != c.message {
			t.Errorf("%s on start: %d %s", c.name, r.status, r.raw)
		}
	}
	if _, err := e.h.Pool.Exec(ctx, "update users set billing_status = 'active', suspended_at = null, suspended_reason = null where logto_sub = 'sub-gate'"); err != nil {
		t.Fatal(err)
	}
	e.subscribe(t, "sub-gate", "")
	for _, call := range []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", "/projects/" + pid + "/start", nil},
		{"POST", "/projects/restore", map[string]any{"slug": "gated"}},
		{"POST", "/projects/" + pid + "/resize", map[string]any{"volume_bytes": int64(60) << 30}},
	} {
		r := e.do(t, tok, call.method, call.path, call.body)
		if r.status != 402 || errDetail(r, "reason") != "subscription_required" {
			t.Errorf("%s %s without a plan: %d %s", call.method, call.path, r.status, r.raw)
		}
	}
	// An exempt account passes every check (DECISIONS I-16).
	if _, err := e.h.Pool.Exec(ctx, "update users set billing_status = 'exempt', xl_limit = 1 where logto_sub = 'sub-gate'"); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "PATCH", "/projects/"+pid, map[string]any{"class": "xl"}); r.status != 200 {
		t.Fatalf("exempt class change: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/start", nil); r.status != 202 && r.status != 200 {
		t.Fatalf("exempt start: %d %s", r.status, r.raw)
	}
	if !strings.Contains(e.logs.String(), obs.EventBillingGateRefused) {
		t.Error("refusals were not logged")
	}
}

// The project cap is the account's, the same on every plan, and counts
// stopped projects (I-569): a Solo account with 100 stopped projects is
// refused a create with 400 project_limit, an upgrade does not raise it,
// and a destroy frees a slot.
func TestProjectCap(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-count", "count-dev")
	e.subscribe(t, "sub-count", "solo")
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-count'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	// 1 MiB volumes keep the plan's disk out of it.
	for i := 0; i < billing.ProjectCap; i++ {
		if _, err := e.h.Pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes) values (gen_random_uuid(), $1, $2, $2, 'small', 'stopped', 1048576)", uid, fmt.Sprintf("p%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	want := fmt.Sprintf("you have %d of the %d projects an account can have, running or stopped; destroy one first", billing.ProjectCap, billing.ProjectCap)
	for _, plan := range []string{"solo", "pro"} {
		e.subscribe(t, "sub-count", plan)
		r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "one-more", "class": "small"})
		if r.status != 400 || errCode(r) != "invalid" || errDetail(r, "reason") != "project_limit" || r.body["error"].(map[string]any)["detail"].(map[string]any)["limit"] != float64(billing.ProjectCap) || errMessage(r) != want {
			t.Fatalf("one more on %s: %d %s", plan, r.status, r.raw)
		}
	}
	if _, err := e.h.Pool.Exec(ctx, "update projects set state = 'destroying' where user_id = $1 and slug = 'p0'", uid); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "one-more", "class": "small"}); r.status != 201 {
		t.Fatalf("after a destroy: %d %s", r.status, r.raw)
	}
}

// §8: with BILLING_ENFORCE=false nothing is blocked.
func TestBillingEnforceFalseLetsStartsThrough(t *testing.T) {
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		d.BillingEnforce = false
	})
	tok := e.signIn(t, "sub-noenf", "noenf-dev")
	e.subscribe(t, "sub-noenf", "")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "unblocked", "class": "xl"})
	if r.status != 201 {
		t.Fatalf("create with enforcement off and no plan: %d %s", r.status, r.raw)
	}
	e.waitOp(t, r)
}

// Without POLAR_ACCESS_TOKEN every /billing route is 503 billing_disabled and
// /me still answers.
func TestBillingDisabledRoutes(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-dis", "dis-dev")
	for _, call := range []struct{ method, path string }{
		{"GET", "/billing"}, {"POST", "/billing/checkout"}, {"POST", "/billing/plan"}, {"POST", "/billing/cancel"},
		{"POST", "/billing/resume"}, {"POST", "/billing/portal"}, {"GET", "/billing/invoices"},
	} {
		r := e.do(t, tok, call.method, call.path, map[string]any{"plan": "solo"})
		if r.status != 503 || errCode(r) != "billing_disabled" {
			t.Errorf("%s %s: %d %s", call.method, call.path, r.status, r.raw)
		}
	}
	if r := e.doRaw(t, "POST", "/billing/webhook", []byte("{}"), nil); r.status != 503 {
		t.Errorf("webhook: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "GET", "/me", nil); r.status != 200 || r.body["billing"].(map[string]any)["status"] != "active" {
		t.Errorf("/me: %d %s", r.status, r.raw)
	}
}

// The /billing routes against the fake Polar: the overview's shape,
// checkout (and its refusals), plan change, cancel, resume, portal and
// invoices, and the webhook route (no bearer; a bad signature is 400 with
// the type logged and nothing else; a duplicate is 200).
func TestBillingRoutes(t *testing.T) {
	f := newFakePolar(t)
	var svc *billing.Service
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		cfg := f.cfg
		p := billing.NewPolar(cfg, d.Log)
		seats := &billing.SubscriptionSeats{Pool: d.Pool, Total: 30}
		overage := billing.NewOverage(d.Pool, p, cfg, d.Engine, d.Metrics, d.Log)
		svc = billing.NewService(d.Pool, p, cfg, seats, overage, d.Log)
		d.Billing = svc
		d.Webhooks = billing.NewWebhooks(d.Pool, cfg, d.Metrics, d.Log)
		d.Webhooks.Stop = d.Engine
		d.Gate = billing.NewGate(d.Pool, cfg, d.Metrics, d.Log)
	})
	ctx := context.Background()
	tok := e.signIn(t, "sub-bill", "bill-dev")
	e.subscribe(t, "sub-bill", "")

	// Overview without a plan.
	r := e.do(t, tok, "GET", "/billing", nil)
	if r.status != 200 || r.body["subscription"] != nil {
		t.Fatalf("overview: %d %s", r.status, r.raw)
	}
	for _, k := range []string{"subscription", "usage", "plans", "seats", "waitlist"} {
		if _, ok := r.body[k]; !ok {
			t.Errorf("overview lacks %s", k)
		}
	}
	if _, ok := r.body["paddle"]; ok {
		t.Error("the overview still carries the paddle block")
	}
	// The disk is what the projects hold (I-585); disk_allocated_gb stays
	// one release with the same figure, rounded up to a GB.
	if u := r.body["usage"].(map[string]any); u["disk_held_gb"] != float64(0) || u["disk_allocated_gb"] != float64(0) {
		t.Fatalf("usage disk: %v", u)
	}
	plans := r.body["plans"].([]any)
	if len(plans) != 3 || plans[0].(map[string]any)["available"] != true || plans[0].(map[string]any)["price_cents"] != float64(2900) || plans[0].(map[string]any)["annual_price_cents"] != float64(27600) || plans[1].(map[string]any)["price_cents"] != float64(5500) || plans[2].(map[string]any)["price_cents"] != float64(10900) {
		t.Fatalf("plans: %v", plans)
	}
	// Checkout: unknown plan, then the hosted checkout's URL, with the
	// browser's address from the edge for the tax country.
	if r := e.do(t, tok, "POST", "/billing/checkout", map[string]any{"plan": "gold"}); r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("unknown plan: %d %s", r.status, r.raw)
	}
	cb, _ := json.Marshal(map[string]any{"plan": "solo"})
	r = e.doRaw(t, "POST", "/billing/checkout", cb, map[string]string{"Authorization": "Bearer " + tok, "X-Forwarded-For": "10.0.0.9, 198.51.100.7"})
	if r.status != 200 || !strings.HasPrefix(r.body["url"].(string), "https://sandbox.polar.sh/checkout/") || len(r.body) != 1 {
		t.Fatalf("checkout: %d %s", r.status, r.raw)
	}
	if b := f.body("POST /checkouts/"); b["customer_ip_address"] != "198.51.100.7" || b["products"].([]any)[0] != "prod_solo_test" {
		t.Fatalf("checkout body: %v", b)
	}
	// A private or spoofable-looking address is not passed on.
	r = e.doRaw(t, "POST", "/billing/checkout", cb, map[string]string{"Authorization": "Bearer " + tok, "X-Forwarded-For": "203.0.113.1, 10.1.2.3"})
	if _, has := f.body("POST /checkouts/")["customer_ip_address"]; r.status != 200 || has {
		t.Fatalf("private address passed on: %d %v", r.status, f.body("POST /checkouts/"))
	}
	// Polar refusing the checkout (a dead token, 2026-11-30) is a 502
	// payments_down with the buyer's sentence, counted for the
	// CheckoutFailing alert, and Polar's detail, which may carry the
	// buyer's email, stays out of the log (I-1928).
	f.mu.Lock()
	f.checkoutStatus = 401
	f.mu.Unlock()
	before := testutil.ToFloat64(e.h.Metrics.BillingCheckoutFailedTotal)
	r = e.do(t, tok, "POST", "/billing/checkout", map[string]any{"plan": "solo"})
	if r.status != 502 || errCode(r) != "payments_down" || r.body["error"].(map[string]any)["message"] == "" {
		t.Fatalf("polar refused: %d %s", r.status, r.raw)
	}
	if got := testutil.ToFloat64(e.h.Metrics.BillingCheckoutFailedTotal); got != before+1 {
		t.Fatalf("checkout failures counted %v, want %v", got, before+1)
	}
	if logs := e.logs.String(); !strings.Contains(logs, `"event":"billing_checkout_failed"`) || !strings.Contains(logs, `"polar_status":401`) || strings.Contains(logs, "bill-dev@example.com") {
		t.Fatalf("checkout failure log: %s", logs)
	}
	f.mu.Lock()
	f.checkoutStatus = 0
	f.mu.Unlock()
	// Plan change and cancel before a subscription: 409 no_subscription.
	if r := e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "plus"}); r.status != 409 || errDetail(r, "reason") != "no_subscription" {
		t.Fatalf("plan without subscription: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/billing/cancel", nil); r.status != 409 {
		t.Fatalf("cancel without subscription: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/billing/portal", nil); r.status != 409 || errDetail(r, "reason") != "no_subscription" {
		t.Fatalf("portal without subscription: %d %s", r.status, r.raw)
	}
	// The webhook brings the subscription: no bearer, signature is the auth.
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-bill'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	customer := "cus_bill_route"
	subID := f.addSubscription(uid, customer, "prod_solo_test", "trialing")
	evID, body := f.event("subscription.created", f.subData(subID, uid, customer, "prod_solo_test", "trialing"))
	r = e.doRaw(t, "POST", "/billing/webhook", body, f.sign(evID, body))
	if r.status != 200 || r.body["received"] != true {
		t.Fatalf("webhook: %d %s", r.status, r.raw)
	}
	r = e.doRaw(t, "POST", "/billing/webhook", body, f.sign(evID, body))
	if r.status != 200 || r.body["duplicate"] != true {
		t.Fatalf("duplicate: %d %s", r.status, r.raw)
	}
	// An event about a customer repose does not know (a sandbox test's,
	// or another product's) is recorded and acknowledged, so Polar neither
	// retries it nor disables the endpoint (I-678).
	alienID, alien := f.event("subscription.created", f.subData("sub_alien", "00000000-0000-7000-8000-00000000dead", "cus_alien", "prod_solo_test", "active"))
	r = e.doRaw(t, "POST", "/billing/webhook", alien, f.sign(alienID, alien))
	if r.status != 200 || r.body["ignored"] != true {
		t.Fatalf("foreign event: %d %s", r.status, r.raw)
	}
	var alienErr string
	if err := e.h.Pool.QueryRow(ctx, "select error from billing_events where id = $1", alienID).Scan(&alienErr); err != nil || !strings.Contains(alienErr, "cus_alien") {
		t.Fatalf("foreign event row: %q %v", alienErr, err)
	}
	r = e.doRaw(t, "POST", "/billing/webhook", body, map[string]string{"webhook-id": "msg_x", "webhook-timestamp": "1", "webhook-signature": "v1,AAAA"})
	if r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("bad signature: %d %s", r.status, r.raw)
	}
	if !strings.Contains(e.logs.String(), `"result":"bad_signature"`) {
		t.Error("the rejection was not logged")
	}
	if strings.Contains(e.logs.String(), customer) {
		t.Error("the webhook body reached the log")
	}
	// /me now says trial on solo; a second checkout is 409 subscribed.
	r = e.do(t, tok, "GET", "/me", nil)
	b := r.body["billing"].(map[string]any)
	if b["status"] != "trial" || b["plan"] != "solo" || b["trial_end"] == nil || b["has_card"] != true {
		t.Fatalf("/me after webhook: %s", r.raw)
	}
	if r := e.do(t, tok, "POST", "/billing/checkout", map[string]any{"plan": "plus"}); r.status != 409 || errDetail(r, "reason") != "subscribed" {
		t.Fatalf("second checkout: %d %s", r.status, r.raw)
	}
	// Overview with a plan.
	r = e.do(t, tok, "GET", "/billing", nil)
	sub := r.body["subscription"].(map[string]any)
	if sub["plan"] != "solo" || sub["status"] != "trialing" || sub["seats"] != float64(1) {
		t.Fatalf("overview subscription: %v", sub)
	}
	usage := r.body["usage"].(map[string]any)
	if usage["memory_gb"] != float64(8) || usage["egress_included_gb"] != float64(1000) || usage["project_limit"] != float64(billing.ProjectCap) {
		t.Fatalf("usage: %v", usage)
	}
	// Upgrade to plus, then cancel and resume, then the portal and invoices.
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "plus"})
	if r.status != 200 || r.body["plan"] != "plus" || r.body["scheduled_plan"] != nil {
		t.Fatalf("upgrade: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/billing/cancel", nil)
	if r.status != 200 || r.body["cancel_at"] == nil {
		t.Fatalf("cancel: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/billing/cancel", nil); r.status != 409 || errDetail(r, "reason") != "already_cancelled" {
		t.Fatalf("second cancel: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/billing/resume", nil)
	if r.status != 200 || r.body["plan"] != "plus" {
		t.Fatalf("resume: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/billing/resume", nil); r.status != 409 || errDetail(r, "reason") != "not_cancelled" {
		t.Fatalf("second resume: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/billing/portal", nil)
	if r.status != 200 || !strings.Contains(r.body["url"].(string), "/portal?customer_session_token=") {
		t.Fatalf("portal: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/billing/portal", map[string]any{"for": "payment_method"})
	if r.status != 200 || !strings.Contains(r.body["url"].(string), "/portal?customer_session_token=") {
		t.Fatalf("portal payment link: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", "/billing/portal", map[string]any{"for": "cancel"}); r.status != 400 {
		t.Fatalf("portal bad for: %d", r.status)
	}
	f.addOrder(uid, subID, "paid", 2900, 0)
	r = e.do(t, tok, "GET", "/billing/invoices", nil)
	if r.status != 200 || len(r.list) != 1 || r.list[0].(map[string]any)["amount_cents"] != float64(2900) {
		t.Fatalf("invoices: %d %s", r.status, r.raw)
	}
	// Deleting the account with no overage owed revokes the subscription
	// at once.
	r = e.do(t, tok, "DELETE", "/me", nil)
	if r.status != 202 {
		t.Fatalf("delete me: %d %s", r.status, r.raw)
	}
	var status string
	if err := e.h.Pool.QueryRow(ctx, "select status from subscriptions where id = $1", subID).Scan(&status); err != nil || status != "canceled" {
		t.Fatalf("subscription after delete: %s %v", status, err)
	}
	if f.count("DELETE /subscriptions/"+subID) != 1 {
		t.Fatal("account deletion revokes the subscription")
	}
	// A waitlisted checkout: 503 with the place and the sentence.
	full := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		p := billing.NewPolar(f.cfg, d.Log)
		d.Billing = billing.NewService(d.Pool, p, f.cfg, fullSeats{}, nil, d.Log)
	})
	tok2 := full.signIn(t, "sub-full", "full-dev")
	full.subscribe(t, "sub-full", "")
	r = full.do(t, tok2, "POST", "/billing/checkout", map[string]any{"plan": "solo"})
	if r.status != 503 || errCode(r) != "waitlisted" || errMessage(r) != "repose is full right now. You're number 3 on the waitlist; we'll email full-dev@example.com when there's a seat." {
		t.Fatalf("waitlisted: %d %s", r.status, r.raw)
	}
	d := r.body["error"].(map[string]any)["detail"].(map[string]any)
	if d["position"] != float64(3) || d["email"] != "full-dev@example.com" || d["joined_at"] == nil {
		t.Fatalf("waitlisted detail: %v", d)
	}
}

// fullSeats refuses every reservation with a place.
type fullSeats struct{}

func (fullSeats) Reserve(_ context.Context, _ string, _ int) (bool, *waitlist.Place, error) {
	return false, &waitlist.Place{Position: 3, JoinedAt: time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)}, nil
}
func (fullSeats) Fits(context.Context, string, int) (bool, error) { return false, nil }
func (fullSeats) Converted(context.Context, string) error         { return nil }
func (fullSeats) Count(context.Context) (waitlist.Count, error) {
	return waitlist.Count{Total: 30, Held: 30, Free: 0, Waiting: 3}, nil
}

// Project carries running_seconds_today and _month (and cost 0) since I-289.
func TestProjectCarriesRunningSeconds(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tok := e.signIn(t, "sub-hours", "hours-dev")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "clock", "class": "small"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	e.waitOp(t, r)
	now := time.Now().UTC().Truncate(time.Hour)
	if _, err := e.h.Pool.Exec(ctx, `insert into usage_hours (project_id, hour, class, running_seconds, gb_alloc, egress_bytes, cost_cents, period_start, period_end, price_version)
		values ($1, $2, 'small', 1800, 20, 0, 0, date_trunc('month', now()), date_trunc('month', now()) + interval '1 month', 'plan-v1')`, pid, now); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "GET", "/projects/"+pid, nil)
	if r.status != 200 || r.body["running_seconds_today"] != float64(1800) || r.body["running_seconds_month"] != float64(1800) || r.body["cost_today_cents"] != float64(0) {
		t.Fatalf("project: %s", r.raw)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.raw), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"running_seconds_today", "running_seconds_month", "cost_today_cents", "cost_month_cents"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("Project lacks %s", k)
		}
	}
}

func TestBillingAnnualAndLegacyHTTP(t *testing.T) {
	f := newFakePolar(t)
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		cfg := f.cfg
		p := billing.NewPolar(cfg, d.Log)
		seats := &billing.SubscriptionSeats{Pool: d.Pool, Total: 30}
		overage := billing.NewOverage(d.Pool, p, cfg, d.Engine, d.Metrics, d.Log)
		d.Billing = billing.NewService(d.Pool, p, cfg, seats, overage, d.Log)
		d.Webhooks = billing.NewWebhooks(d.Pool, cfg, d.Metrics, d.Log)
		d.Webhooks.Stop = d.Engine
		d.Gate = billing.NewGate(d.Pool, cfg, d.Metrics, d.Log)
	})
	ctx := context.Background()
	tok := e.signIn(t, "sub-ann", "ann-dev")
	e.subscribe(t, "sub-ann", "")

	// Invalid interval -> 400 invalid.
	if r := e.do(t, tok, "POST", "/billing/checkout", map[string]any{"plan": "solo", "interval": "week"}); r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("bad interval checkout: %d %s", r.status, r.raw)
	}
	// Annual checkout picks prod_plus_annual_test.
	r := e.do(t, tok, "POST", "/billing/checkout", map[string]any{"plan": "plus", "interval": "year"})
	if r.status != 200 || f.body("POST /checkouts/")["products"].([]any)[0] != "prod_plus_annual_test" {
		t.Fatalf("annual checkout: %d %s body=%v", r.status, r.raw, f.body("POST /checkouts/"))
	}

	// Deliver legacy $49 Solo subscription via webhook and verify GET /billing + GET /me.
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-ann'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	subID := f.addSubscription(uid, "cus_ann", "prod_solo_legacy_49", "active")
	sd := f.subData(subID, uid, "cus_ann", "prod_solo_legacy_49", "active")
	sd["amount"] = 4900
	sd["recurring_interval"] = "month"
	evID, body := f.event("subscription.active", sd)
	if r := e.doRaw(t, "POST", "/billing/webhook", body, f.sign(evID, body)); r.status != 200 {
		t.Fatalf("legacy webhook: %d %s", r.status, r.raw)
	}
	ov := e.do(t, tok, "GET", "/billing", nil)
	sub := ov.body["subscription"].(map[string]any)
	if sub["plan"] != "solo" || sub["billing_interval"] != "month" || sub["price_cents"] != float64(4900) || sub["next_charge_cents"] != float64(4900) {
		t.Fatalf("legacy GET /billing: %v", sub)
	}

	// Switch Solo/month -> Solo/year immediately via POST /billing/plan.
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "solo", "interval": "year"})
	if r.status != 200 || r.body["plan"] != "solo" || r.body["billing_interval"] != "year" || r.body["scheduled_plan"] != nil {
		t.Fatalf("switch to annual: %d %s", r.status, r.raw)
	}
	me := e.do(t, tok, "GET", "/me", nil)
	if me.body["billing"].(map[string]any)["billing_interval"] != "year" {
		t.Fatalf("GET /me billing_interval: %v", me.body["billing"])
	}

	// Upgrading tier while switching annual -> monthly is refused (I-2360).
	if r := e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "plus", "interval": "month"}); r.status != 409 || errDetail(r, "reason") != "annual_upgrade_interval" {
		t.Fatalf("annual->monthly tier upgrade should be refused: %d %s", r.status, r.raw)
	}

	// Switch Solo/year -> Solo/month schedules at renewal.
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "solo", "interval": "month"})
	if r.status != 200 || r.body["billing_interval"] != "year" || r.body["scheduled_plan"] != "solo" || r.body["scheduled_interval"] != "month" {
		t.Fatalf("schedule annual->monthly: %d %s", r.status, r.raw)
	}
}

// TestBillingSwitchOwnAndHosted verifies POST /billing/plan in both directions
// between Own hardware and hosted plans (DECISIONS I-2774).
func TestBillingSwitchOwnAndHosted(t *testing.T) {
	f := newFakePolar(t)
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		cfg := f.cfg
		cfg.ProductOwn = "prod_own_test"
		p := billing.NewPolar(cfg, d.Log)
		seats := &billing.SubscriptionSeats{Pool: d.Pool, Total: 30}
		overage := billing.NewOverage(d.Pool, p, cfg, d.Engine, d.Metrics, d.Log)
		d.Billing = billing.NewService(d.Pool, p, cfg, seats, overage, d.Log)
		d.Webhooks = billing.NewWebhooks(d.Pool, cfg, d.Metrics, d.Log)
		d.Webhooks.Stop = d.Engine
		d.Gate = billing.NewGate(d.Pool, cfg, d.Metrics, d.Log)
	})
	ctx := context.Background()
	tok := e.signIn(t, "sub-own-sw", "ownsw")
	e.subscribe(t, "sub-own-sw", "")
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-own-sw'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	subID := f.addSubscription(uid, "cus_own_sw", "prod_own_test", "active")
	sd := f.subData(subID, uid, "cus_own_sw", "prod_own_test", "active")
	sd["amount"] = 1000
	sd["recurring_interval"] = "month"
	evID, body := f.event("subscription.active", sd)
	if r := e.doRaw(t, "POST", "/billing/webhook", body, f.sign(evID, body)); r.status != 200 {
		t.Fatalf("own webhook: %d %s", r.status, r.raw)
	}

	// Upgrade Own -> Solo immediately.
	r := e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "solo"})
	if r.status != 200 || r.body["plan"] != "solo" || r.body["billing_interval"] != "month" || r.body["scheduled_plan"] != nil {
		t.Fatalf("own->solo: %d %s", r.status, r.raw)
	}
	// Schedule Solo -> Own at renewal.
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "own"})
	if r.status != 200 || r.body["plan"] != "solo" || r.body["scheduled_plan"] != "own" || r.body["scheduled_interval"] != "month" {
		t.Fatalf("solo->own: %d %s", r.status, r.raw)
	}
	// Undo scheduled Own downgrade by choosing Solo again.
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "solo"})
	if r.status != 200 || r.body["plan"] != "solo" || r.body["scheduled_plan"] != nil {
		t.Fatalf("undo solo->own: %d %s", r.status, r.raw)
	}
	// Switch Solo to annual, then schedule Solo Annual -> Own (omitted interval defaults to month).
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "solo", "interval": "year"})
	if r.status != 200 || r.body["billing_interval"] != "year" {
		t.Fatalf("solo->annual: %d %s", r.status, r.raw)
	}
	// Explicit annual Own hardware is still refused with 400.
	if r := e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "own", "interval": "year"}); r.status != 400 {
		t.Fatalf("own annual should be 400: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/billing/plan", map[string]any{"plan": "own"})
	if r.status != 200 || r.body["billing_interval"] != "year" || r.body["scheduled_plan"] != "own" || r.body["scheduled_interval"] != "month" {
		t.Fatalf("solo annual->own: %d %s", r.status, r.raw)
	}
}

// TestBillingWebhookHardening verifies that unverified payloads never expose
// attacker-controlled event.type into metrics or logs, unknown signed event
// types bucket into "unknown", and burst floods hit 429 per client IP.
func TestBillingWebhookHardening(t *testing.T) {
	f := newFakePolar(t)
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		cfg := f.cfg
		d.Webhooks = billing.NewWebhooks(d.Pool, cfg, d.Metrics, d.Log)
	})

	// 1. Invalid signature with attacker-controlled type: never logged or labeled.
	const attackerKind = "attacker_cardinality_bomb_99999"
	badBody := []byte(`{"type":"` + attackerKind + `","data":{"secret":"nope"}}`)
	beforeBad := testutil.ToFloat64(e.h.Metrics.BillingWebhookTotal.WithLabelValues("unknown", "bad_signature"))
	r := e.doRaw(t, "POST", "/billing/webhook", badBody, map[string]string{
		"X-Forwarded-For":   "198.51.100.10",
		"webhook-id":        "msg_bad_1",
		"webhook-timestamp": fmt.Sprintf("%d", time.Now().Unix()),
		"webhook-signature": "v1,AAAA",
	})
	if r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("bad sig: %d %s", r.status, r.raw)
	}
	if got := testutil.ToFloat64(e.h.Metrics.BillingWebhookTotal.WithLabelValues("unknown", "bad_signature")); got != beforeBad+1 {
		t.Fatalf("bad_signature counter on unknown = %v, want %v", got, beforeBad+1)
	}
	if strings.Contains(e.logs.String(), attackerKind) {
		t.Fatalf("unverified event.type leaked into logs: %s", e.logs.String())
	}

	// 2. Validly signed unknown event type buckets into "unknown" in metrics & logs.
	const unknownKind = "benefit.created"
	beforeUnknownOK := testutil.ToFloat64(e.h.Metrics.BillingWebhookTotal.WithLabelValues("unknown", "ok"))
	evID, evBody := f.event(unknownKind, map[string]any{"id": "ben_1"})
	hdrs := f.sign(evID, evBody)
	hdrs["X-Forwarded-For"] = "198.51.100.11"
	r = e.doRaw(t, "POST", "/billing/webhook", evBody, hdrs)
	if r.status != 200 || r.body["received"] != true {
		t.Fatalf("unknown signed event: %d %s", r.status, r.raw)
	}
	if got := testutil.ToFloat64(e.h.Metrics.BillingWebhookTotal.WithLabelValues("unknown", "ok")); got != beforeUnknownOK+1 {
		t.Fatalf("unknown ok counter = %v, want %v", got, beforeUnknownOK+1)
	}
	if strings.Contains(e.logs.String(), unknownKind) {
		t.Fatalf("unknown event type leaked into logs: %s", e.logs.String())
	}
	// Verify neither attackerKind nor unknownKind created a Prometheus series.
	reg := prometheus.NewRegistry()
	reg.MustRegister(e.h.Metrics.BillingWebhookTotal)
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, fam := range families {
		for _, m := range fam.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "kind" && (lp.GetValue() == attackerKind || lp.GetValue() == unknownKind) {
					t.Fatalf("unexpected Prometheus kind label %q", lp.GetValue())
				}
			}
		}
	}

	// 3. Burst flood from one client IP hits 429 cleanly while another IP passes.
	floodHdrs := map[string]string{
		"X-Forwarded-For":   "198.51.100.42",
		"webhook-id":        "msg_flood",
		"webhook-timestamp": fmt.Sprintf("%d", time.Now().Unix()),
		"webhook-signature": "v1,AAAA",
	}
	for i := 0; i < httpapi.BillingWebhookRate; i++ {
		if r := e.doRaw(t, "POST", "/billing/webhook", badBody, floodHdrs); r.status != 400 {
			t.Fatalf("request %d before cap: got %d, want 400", i+1, r.status)
		}
	}
	r = e.doRaw(t, "POST", "/billing/webhook", badBody, floodHdrs)
	if r.status != http.StatusTooManyRequests || errCode(r) != "rate_limited" {
		t.Fatalf("request over cap: got %d %s, want 429 rate_limited", r.status, r.raw)
	}
	otherIPHdrs := map[string]string{
		"X-Forwarded-For":   "198.51.100.43",
		"webhook-id":        "msg_other_ip",
		"webhook-timestamp": fmt.Sprintf("%d", time.Now().Unix()),
		"webhook-signature": "v1,AAAA",
	}
	if r := e.doRaw(t, "POST", "/billing/webhook", badBody, otherIPHdrs); r.status != 400 {
		t.Fatalf("different IP should not be rate limited: got %d %s", r.status, r.raw)
	}
}

// TestBillingPolarErrorsNeverLogBuyerEmail verifies that Polar 4xx/5xx error
// details echoing the buyer's email never reach API logs across portal, plan,
// cancel, resume, and invoice routes.
func TestBillingPolarErrorsNeverLogBuyerEmail(t *testing.T) {
	f := newFakePolar(t)
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		cfg := f.cfg
		p := billing.NewPolar(cfg, d.Log)
		p.Tries = 1
		seats := &billing.SubscriptionSeats{Pool: d.Pool, Total: 30}
		overage := billing.NewOverage(d.Pool, p, cfg, d.Engine, d.Metrics, d.Log)
		d.Billing = billing.NewService(d.Pool, p, cfg, seats, overage, d.Log)
		d.Webhooks = billing.NewWebhooks(d.Pool, cfg, d.Metrics, d.Log)
		d.Gate = billing.NewGate(d.Pool, cfg, d.Metrics, d.Log)
	})
	ctx := context.Background()
	tok := e.signIn(t, "sub-pii", "pii-dev")
	e.subscribe(t, "sub-pii", "")
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-pii'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	subID := f.addSubscription(uid, "cus_pii", "prod_solo_test", "active")
	evID, body := f.event("subscription.active", f.subData(subID, uid, "cus_pii", "prod_solo_test", "active"))
	if r := e.doRaw(t, "POST", "/billing/webhook", body, f.sign(evID, body)); r.status != 200 {
		t.Fatalf("seed webhook: %d %s", r.status, r.raw)
	}

	const leakedEmail = "pii-dev@example.com"
	f.mu.Lock()
	f.failAllStatus = 400
	f.failDetail = "Polar refused request for buyer " + leakedEmail
	f.mu.Unlock()

	for _, call := range []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", "/billing/plan", map[string]any{"plan": "plus"}},
		{"POST", "/billing/cancel", nil},
		{"POST", "/billing/portal", nil},
		{"GET", "/billing/invoices", nil},
	} {
		r := e.do(t, tok, call.method, call.path, call.body)
		if r.status != 500 {
			t.Fatalf("%s %s: got %d %s, want 500", call.method, call.path, r.status, r.raw)
		}
	}
	// Mark cancel_at so /billing/resume reaches Polar too.
	if _, err := e.h.Pool.Exec(ctx, "update subscriptions set cancel_at = now() + interval '1 day' where id = $1", subID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/billing/resume", nil); r.status != 500 {
		t.Fatalf("POST /billing/resume: got %d %s, want 500", r.status, r.raw)
	}
	if logs := e.logs.String(); strings.Contains(logs, leakedEmail) {
		t.Fatalf("billing logs leaked buyer email from PolarError.Detail: %s", logs)
	}
}
