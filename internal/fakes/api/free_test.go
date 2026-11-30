package api

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/billing"
)

// TestFakeFreePlanMirrorsTheApi: the Free plan (DECISIONS I-1814, I-1816)
// as the api answers it, word for word: one host, the second refused
// 402 host_limit; a machine on that host made and started, one on
// repose's servers refused subscription_required; and, over the limit
// after a plan ended, a start on a host past the first refused naming it.
// A fake that said yes where the api says no would turn a review of the
// Free plan into a phantom.
func TestFakeFreePlanMirrorsTheApi(t *testing.T) {
	if freeOwnHosts != billing.FreeOwnHosts {
		t.Fatalf("fake freeOwnHosts %d, api %d", freeOwnHosts, billing.FreeOwnHosts)
	}
	if OwnPlan.TrialDays != billing.Own.TrialDays {
		t.Fatalf("fake Own hardware trial %d, api %d", OwnPlan.TrialDays, billing.Own.TrialDays)
	}
	f := New(Options{})
	defer f.Close()
	f.SetBilling(BillingNone)
	msg := func(r resp) string {
		var body struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		r.json(t, &body)
		return body.Error.Message
	}

	// No host: a create is the fleet's, and the refusal names both ways.
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "first", "class": "small"})
	wantErr(t, r, 402, "payment_required")
	if m := msg(r); m != "Choose a cloud plan at https://repose.run/billing, or add a Linux box or Mac mini of your own for free." {
		t.Fatalf("no host: %q", m)
	}
	if !strings.Contains(string(call(t, f, "GET", "/v1/me", tok, nil).body), `"hosts":1`) {
		t.Fatal("/me limits.hosts is not 1 on Free")
	}
	if !strings.Contains(string(call(t, f, "GET", "/v1/billing", tok, nil).body), `"free_hosts":1`) {
		t.Fatal("GET /billing has no free_hosts 1")
	}

	box := f.AddOwnedHost("box")
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"})
	wantErr(t, r, 402, "payment_required")
	if d := detailOf(t, r); d["reason"] != "host_limit" || d["limit"] != float64(1) {
		t.Fatalf("second host: %v", d)
	}
	if m, want := msg(r), billing.FreeHostLimitMessage([]string{"box"}, "https://repose.run/billing"); m != want {
		t.Fatalf("second host: %q, want the api's %q", m, want)
	}

	var p Project
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "mine", "class": "small"})
	want(t, r, 201)
	r.json(t, &p)
	if p.HostID != box {
		t.Fatalf("placed on %q, want box", p.HostID)
	}
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "fleet", "class": "small", "placement": "hosted"})
	wantErr(t, r, 402, "payment_required")
	if d := detailOf(t, r); d["reason"] != "subscription_required" {
		t.Fatalf("hosted on Free: %v", d)
	}
	if m := msg(r); m != "Machines on repose's servers need a cloud plan. Choose one at https://repose.run/billing." {
		t.Fatalf("hosted on Free: %q", m)
	}

	// A plan ended with a second host: a machine there is refused.
	f.SetBilling(BillingActive)
	f.SetPlan("own")
	second := f.AddOwnedHost("box-2")
	f.SetOwnedHostState("box", "offline")
	var q Project
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "theirs", "class": "small"})
	want(t, r, 201)
	r.json(t, &q)
	if q.HostID != second {
		t.Fatalf("placed on %q, want box-2", q.HostID)
	}
	f.SetOwnedHostState("box", "ready")
	want(t, call(t, f, "POST", "/v1/projects/"+q.ID+"/stop", tok, map[string]any{"snapshot": false}), 202)
	f.SetBilling(BillingNone)
	r = call(t, f, "POST", "/v1/projects/"+q.ID+"/start", tok, nil)
	wantErr(t, r, 402, "payment_required")
	if d := detailOf(t, r); d["reason"] != "host_limit" {
		t.Fatalf("start past Free: %v", d)
	}
	if m := msg(r); m != "Free includes one host of your own, and box-2 is past it. Remove it, or choose a plan at https://repose.run/billing" {
		t.Fatalf("start past Free: %q", m)
	}
}
