package httpapi_test

import (
	"testing"
	"time"

	"github.com/heracraft/repose/internal/fakes/logto"
)

func TestCloudTrialAutoActivationGuardrailsAndIneligibleFallback(t *testing.T) {
	e := newHTTPProcessEnv(t, &fakeRelay{})
	ctx := e.h.Ctx
	oldCreated := time.Now().UTC().AddDate(0, 0, -200).Truncate(time.Second)
	newCreated := time.Now().UTC().AddDate(0, 0, -10).Truncate(time.Second)
	intPtr := func(v int) *int { return &v }

	// Ensure fleet has >=5 seats so 20% trial budget is >=1 seat.
	if _, err := e.h.Pool.Exec(ctx, `update hosts set mem_bytes = 68719476736, cores = 32 where owner_account_id is null`); err != nil {
		t.Fatal(err)
	}

	// 1. Brand-new eligible GitHub developer signs in (no subscription, no card).
	e.logto.AddUser("sub-ct-dev", logto.User{
		Email:             "ctdev@example.com",
		GithubLogin:       "ct-dev",
		GithubUserID:      440011,
		GithubCreatedAt:   &oldCreated,
		GithubPublicRepos: intPtr(3),
		GithubType:        "User",
	})
	devTok := e.logto.Token("sub-ct-dev")

	// GET /me reports eligible=true, clock NOT started yet (pass is nil).
	me := e.do(t, devTok, "GET", "/me", nil)
	if me.status != 200 {
		t.Fatalf("GET /me: %d %s", me.status, me.raw)
	}
	bill, _ := me.body["billing"].(map[string]any)
	ct, _ := bill["cloud_trial"].(map[string]any)
	if ct["eligible"] != true || ct["days"] != float64(7) || ct["disk_gb"] != float64(50) || ct["egress_gb"] != float64(25) {
		t.Fatalf("eligible /me cloud_trial = %v", ct)
	}
	if bill["pass"] != nil {
		t.Fatalf("clock started before first cloud create: pass=%v", bill["pass"])
	}

	// Failed create (xl exceeds Solo 8 GB / 50 GB trial) must NOT burn the trial!
	r := e.do(t, devTok, "POST", "/projects", map[string]any{"name": "too-big", "class": "xl"})
	if r.status != 402 {
		t.Fatalf("xl create on cardless trial: %d %s", r.status, r.raw)
	}
	me = e.do(t, devTok, "GET", "/me", nil)
	bill, _ = me.body["billing"].(map[string]any)
	if bill["pass"] != nil {
		t.Fatalf("failed xl create burned trial: pass=%v", bill["pass"])
	}

	// First valid cloud create (large: 8 GB RAM, 40 GB disk <= 50 GB) atomically activates trial and succeeds!
	r = e.do(t, devTok, "POST", "/projects", map[string]any{"name": "my-app", "class": "large"})
	if r.status != 201 {
		t.Fatalf("first cloud create: %d %s", r.status, r.raw)
	}
	projID, _ := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op failed: %+v", op.Error)
	}

	// /me now shows active cloud_trial pass and Solo/50GB/25GB limits.
	me = e.do(t, devTok, "GET", "/me", nil)
	bill, _ = me.body["billing"].(map[string]any)
	passObj, _ := bill["pass"].(map[string]any)
	if passObj == nil || passObj["kind"] != "cloud_trial" || passObj["active"] != true || passObj["disk_gb"] != float64(50) || passObj["egress_gb"] != float64(25) {
		t.Fatalf("active cloud_trial pass = %v", passObj)
	}
	lim, _ := me.body["limits"].(map[string]any)
	if lim["memory_gb"] != float64(8) || lim["disk_gb"] != float64(50) || lim["egress_gb"] != float64(25) || lim["xl"] != float64(0) {
		t.Fatalf("active cloud_trial limits = %v", lim)
	}

	// PATCH keep_awake=true is refused on hosted fleet machines including cloud trials (I-2354, I-2362).
	r = e.do(t, devTok, "PATCH", "/projects/"+projID, map[string]any{"keep_awake": true})
	if r.status != 400 && r.status != 402 && r.status != 403 {
		t.Fatalf("PATCH keep_awake on cloud trial: %d %s", r.status, r.raw)
	}

	// 2. Explicit activation endpoint: works for login token, refused for API token (tokenNever).
	e.logto.AddUser("sub-ct-explicit", logto.User{
		Email:             "explicit@example.com",
		GithubLogin:       "ct-explicit",
		GithubUserID:      440022,
		GithubCreatedAt:   &oldCreated,
		GithubPublicRepos: intPtr(2),
		GithubType:        "User",
	})
	expTok := e.logto.Token("sub-ct-explicit")
	if r := e.do(t, expTok, "GET", "/me", nil); r.status != 200 {
		t.Fatalf("explicit /me: %d %s", r.status, r.raw)
	}
	// Mint a personal API token and confirm POST /billing/cloud-trial refuses it.
	tokRes := e.do(t, expTok, "POST", "/me/tokens", map[string]any{"name": "ci", "scopes": []string{"projects"}})
	if tokRes.status != 201 {
		t.Fatalf("mint token: %d %s", tokRes.status, tokRes.raw)
	}
	pat, _ := tokRes.body["token"].(string)
	r = e.do(t, pat, "POST", "/billing/cloud-trial", nil)
	if r.status != 403 {
		t.Fatalf("PAT POST /billing/cloud-trial: %d %s, want 403", r.status, r.raw)
	}
	// Expand fleet so 2nd trial seat fits (need 10 seats -> 20% = 2 trial seats).
	if _, err := e.h.Pool.Exec(ctx, `update hosts set mem_bytes = 137438953472, cores = 64 where owner_account_id is null`); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, expTok, "POST", "/billing/cloud-trial", nil)
	if r.status != 200 {
		t.Fatalf("login POST /billing/cloud-trial: %d %s", r.status, r.raw)
	}

	// 3. Ineligible fresh GitHub developer (<90d old) falls back cleanly to card-backed Polar trial.
	e.logto.AddUser("sub-ct-fresh", logto.User{
		Email:             "fresh@example.com",
		GithubLogin:       "ct-fresh",
		GithubUserID:      440033,
		GithubCreatedAt:   &newCreated,
		GithubPublicRepos: intPtr(2),
		GithubType:        "User",
	})
	freshTok := e.logto.Token("sub-ct-fresh")
	me = e.do(t, freshTok, "GET", "/me", nil)
	if me.status != 200 {
		t.Fatalf("fresh /me: %d %s", me.status, me.raw)
	}
	bill, _ = me.body["billing"].(map[string]any)
	ct, _ = bill["cloud_trial"].(map[string]any)
	if ct["eligible"] != false || ct["reason"] != "github_too_new" || ct["card_available"] != true {
		t.Fatalf("fresh /me cloud_trial = %v", ct)
	}
	r = e.do(t, freshTok, "POST", "/projects", map[string]any{"name": "fresh-app", "class": "large"})
	if r.status != 402 || detailOf(t, r)["reason"] != "subscription_required" {
		t.Fatalf("fresh create: %d %s", r.status, r.raw)
	}
}
