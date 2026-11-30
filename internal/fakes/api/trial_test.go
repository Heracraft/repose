package api

import (
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/billing"
)

// TestFakeOwnTrialMirrorsTheApi: the Own hardware trial (DECISIONS I-1814,
// I-1816) as the api answers it, word for word: the first host starts it;
// in it a machine on that host is made and one on repose's servers is
// refused; once it has ended a start there and a new host are refused
// with Own hardware's price. A fake that said yes where the api says no
// would turn a review of the trial into a phantom.
func TestFakeOwnTrialMirrorsTheApi(t *testing.T) {
	if ownTrialDays != billing.OwnTrialDays || OwnPlan.TrialDays != billing.Own.TrialDays || ownTrialHosts != billing.OwnTrialHosts {
		t.Fatalf("fake trial %d (Polar %d), api %d (Polar %d)", ownTrialDays, OwnPlan.TrialDays, billing.OwnTrialDays, billing.Own.TrialDays)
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
	if !strings.Contains(string(call(t, f, "GET", "/v1/me", tok, nil).body), `"own_trial":{"days":14,"ends_at":null}`) {
		t.Fatal("/me own_trial before a host")
	}
	want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "box-2"}), 201)
	if f.bill.ownTrialEnds != nil {
		t.Fatal("a host that has not joined started the trial")
	}
	box := f.AddOwnedHost("box")

	var p Project
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "mine", "class": "small"})
	want(t, r, 201)
	r.json(t, &p)
	if p.HostID != box {
		t.Fatalf("placed on %q, want box", p.HostID)
	}
	if f.bill.ownTrialEnds == nil || f.bill.ownTrialEnds.Sub(f.now()) != 14*24*time.Hour {
		t.Fatalf("the first machine on a joined host started a trial ending %v", f.bill.ownTrialEnds)
	}
	// The trial's three hosts: box-2, box and box-3; a fourth is refused
	// in the api's words.
	f.AddOwnedHost("box-3")
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "box-4"})
	wantErr(t, r, 402, "payment_required")
	if m, w := msg(r), billing.TrialHostLimitMessage([]string{"box-2", "box", "box-3"}, "https://repose.run/billing"); m != w {
		t.Fatalf("a fourth host: %q, want the api's %q", m, w)
	}
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "fleet", "class": "small", "placement": "hosted"})
	wantErr(t, r, 402, "payment_required")
	if d := detailOf(t, r); d["reason"] != "subscription_required" || msg(r) != "Choose a plan at https://repose.run/billing first." {
		t.Fatalf("hosted in the trial: %v %q", d, msg(r))
	}

	// The trial ends.
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, map[string]any{"snapshot": false}), 202)
	ended := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	if ended.After(f.now()) {
		ended = f.now().Add(-time.Hour)
	}
	f.mu.Lock()
	f.bill.ownTrialEnds = &ended
	f.mu.Unlock()
	u := &billing.OwnTrial{EndsAt: &ended}
	wantMsg := billing.OwnNeedsPlanMessage(*u, f.now(), "https://repose.run/billing")
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/start", tok, nil)
	wantErr(t, r, 402, "payment_required")
	if d := detailOf(t, r); d["reason"] != "subscription_required" || msg(r) != wantMsg {
		t.Fatalf("start after the trial: %v %q, want the api's %q", d, msg(r), wantMsg)
	}
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"})
	wantErr(t, r, 402, "payment_required")
	if d := detailOf(t, r); d["reason"] != "own_hardware_plan_required" {
		t.Fatalf("a host after the trial: %v", d)
	}
}
