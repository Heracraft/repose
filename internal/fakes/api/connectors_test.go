package api

import (
	"strconv"
	"strings"
	"testing"

	cn "github.com/heracraft/repose/internal/connectors"
)

// The fake refuses what the api refuses, in the api's codes and statuses
// (memory "fakes must mirror refusals"; DECISIONS I-1834, I-1852, I-1862).
func TestFakeConnectorRefusalsMirrorTheAPI(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, err := f.CreateProject("cn-fake", "large")
	if err != nil {
		t.Fatal(err)
	}
	ok := call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://dash.example.com"}, "token": "t1"})
	want(t, ok, 201)
	if strings.Contains(string(ok.body), "t1\"") {
		t.Fatal("the token came back")
	}
	for _, c := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"reserved", map[string]any{"kind": "coolify", "name": "sync", "inputs": map[string]string{"url": "https://d.example.com"}, "token": "x"}, 400, "connector_name_reserved"},
		{"platform", map[string]any{"kind": "coolify", "name": "playwright", "inputs": map[string]string{"url": "https://d.example.com"}, "token": "x"}, 400, "connector_name_reserved"},
		{"exists", map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://d.example.com"}, "token": "x"}, 409, "connector_exists"},
		{"check", map[string]any{"kind": "coolify", "name": "c2", "inputs": map[string]string{"url": "https://d.example.com"}, "token": "bad-x"}, 422, "connector_check_failed"},
		{"private url", map[string]any{"kind": "coolify", "name": "c3", "inputs": map[string]string{"url": "https://10.0.0.1"}, "token": "x"}, 400, "invalid"},
	} {
		r := call(t, f, "POST", "/v1/me/connectors", tok, c.body)
		want(t, r, c.status)
		if got := r.errCode(t); got != c.code {
			t.Errorf("%s: %s, want %s", c.name, got, c.code)
		}
		t.Logf("%s: %d %s", c.name, r.status, c.code)
	}
	if r := call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://d.example.com"}, "token": "x"}); !strings.Contains(string(r.body), `"suggest":"coolify-2"`) {
		t.Fatalf("no suggestion: %s", r.body)
	}
	// A grant, then a first grant question answered by a link is refused.
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/connector-grants", tok, map[string]any{"connector": "coolify"}), 201)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/connector-grants", tok, map[string]any{"connector": "nope"}), 404)
	f.SetConnectorsEnabled(CannedUser.ID, false)
	r := call(t, f, "GET", "/v1/me/connectors", tok, nil)
	want(t, r, 403)
	if got := r.errCode(t); got != "connectors_not_enabled" {
		t.Fatalf("gate: %s", got)
	}
	f.SetConnectorsEnabled(CannedUser.ID, true)
	_, err = f.AddGrantQuestion(p.ID, "claude", "nope", "", 0, "x", 0)
	if err == nil {
		t.Fatal("a grant question for no connector")
	}
}

// TestFakeGrantAskSurvivesATerminalClose (I-2068): as guestd, the fake
// refuses to close a grant question as answered in the terminal, and the
// question stays pending.
func TestFakeGrantAskSurvivesATerminalClose(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, _ := f.CreateProject("cn-t", "large")
	want(t, call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "grafana", "inputs": map[string]string{"url": "https://g.example.com", "viewer_service_account_id": "1"}, "token": "t"}), 201)
	q, err := f.AddGrantQuestion(p.ID, "claude", "grafana", "", 0, "look at the alert", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CloseQuestion(q.ID, "cancelled", "terminal"); err == nil {
		t.Fatal("a terminal close of a grant question was taken")
	}
	if got := f.Questions()[0]; got.State != "pending" {
		t.Fatalf("grant question after a terminal close = %q, want pending", got.State)
	}
}

func TestFakeGrantOneTapUnlessConfirm(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, _ := f.CreateProject("cn-q", "large")
	want(t, call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "grafana", "inputs": map[string]string{"url": "https://g.example.com", "viewer_service_account_id": "1"}, "token": "t"}), 201)
	// As the api (I-1876): a first grant is one tap, Grant and Deny.
	q, err := f.AddGrantQuestion(p.ID, "claude", "grafana", "", 0, "look at the alert", 0)
	if err != nil || q.Grant == nil || q.Grant.Confirm || len(q.Options) != 2 {
		t.Fatalf("first: %+v %v", q, err)
	}
	f.mu.Lock()
	e := f.answer(f.questions[len(f.questions)-1], "Grant", "ntfy")
	f.mu.Unlock()
	if e != nil {
		t.Fatalf("a first grant by link: %v", e)
	}
	// A scope marked Confirm: Deny alone, Grant only on the dashboard.
	d := cn.Lookup("grafana")
	for i := range d.Scopes {
		d.Scopes[i].Confirm = true
	}
	defer func() {
		for i := range d.Scopes {
			d.Scopes[i].Confirm = false
		}
	}()
	q2, err := f.AddGrantQuestion(p.ID, "claude", "grafana", "", 0, "again", 0)
	if err != nil || q2.Grant == nil || !q2.Grant.Confirm || len(q2.Options) != 1 {
		t.Fatalf("confirm %+v", q2)
	}
	f.mu.Lock()
	e = f.answer(f.questions[len(f.questions)-1], "Grant", "ntfy")
	f.mu.Unlock()
	if e == nil || e.Code != "forbidden" {
		t.Fatalf("a confirm grant by link: %v", e)
	}
	r := call(t, f, "POST", "/v1/projects/"+p.ID+"/questions/"+q2.ID+"/answer", tok, map[string]any{"answer": "Grant"})
	want(t, r, 200)
	if !strings.Contains(string(r.body), `"answer":"granted"`) {
		t.Fatalf("%s", r.body)
	}
}

// Customer review rv-cli: the fake mirrors the api where it differed: a
// stop ends grants, a reply grants nothing on a broken connector, a second
// grant question closes duplicate and one after a Deny closes cancelled,
// and a second GCP connector on one provider never checks.
func TestFakeMirrorsTheAPIAfterReview(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, _ := f.CreateProject("cn-rv", "large")
	want(t, call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "coolify", "inputs": map[string]string{"url": "https://dash.example.com"}, "token": "t"}), 201)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/connector-grants", tok, map[string]any{"connector": "coolify"}), 201)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, nil), 202)
	f.SetState(p.ID, "running")
	var gs []FakeGrant
	call(t, f, "GET", "/v1/projects/"+p.ID+"/connector-grants", tok, nil).json(t, &gs)
	if len(gs) != 1 || gs[0].State != "ended" || gs[0].EndReason != "stopped" {
		t.Fatalf("after stop: %+v", gs)
	}
	q1, _ := f.AddGrantQuestion(p.ID, "claude", "coolify", "", 0, "x", 0)
	q2, _ := f.AddGrantQuestion(p.ID, "claude", "coolify", "", 0, "y", 0)
	if q1.State != "pending" || q2.State != "duplicate" {
		t.Fatalf("duplicate: %s %s", q1.State, q2.State)
	}
	f.SetConnectorBroken(CannedUser.ID, "coolify")
	r := call(t, f, "POST", "/v1/projects/"+p.ID+"/questions/"+q1.ID+"/answer", tok, map[string]any{"answer": "Grant"})
	if r.status != 409 || r.errCode(t) != "connector_broken" {
		t.Fatalf("grant on a broken connector: %d %s", r.status, r.body)
	}
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/questions/"+q1.ID+"/answer", tok, map[string]any{"answer": "Deny"}), 200)
	// A Deny closes its own question; the next ask reaches the owner
	// (I-2051), until the fifth counted ask in a minute.
	deny := func(q Question) {
		t.Helper()
		want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/questions/"+q.ID+"/answer", tok, map[string]any{"answer": "Deny"}), 200)
	}
	for i := 2; i <= 5; i++ {
		q, _ := f.AddGrantQuestion(p.ID, "claude", "coolify", "", 0, "again", 0)
		if q.State != "pending" {
			t.Fatalf("ask %d after a deny: %s", i, q.State)
		}
		deny(q)
	}
	q6, _ := f.AddGrantQuestion(p.ID, "claude", "coolify", "", 0, "z", 0)
	if wait, _ := strconv.Atoi(func() string {
		if q6.Answer == nil {
			return ""
		}
		return *q6.Answer
	}()); q6.State != "rate_limited" || wait < 1 || wait > 60 {
		t.Fatalf("sixth ask in a minute: %s %v", q6.State, q6.Answer)
	}
	var listed struct{ Questions []Question }
	call(t, f, "GET", "/v1/questions?state=all", tok, nil).json(t, &listed)
	if len(listed.Questions) < 5 {
		t.Fatalf("listed %d questions", len(listed.Questions))
	}
	for _, q := range listed.Questions {
		if q.ID == q6.ID {
			t.Fatal("a rate_limited ask is listed")
		}
	}
	prov := "projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose"
	want(t, call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "gcp", "inputs": map[string]string{"audience": prov}}), 201)
	want(t, call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "gcp", "name": "gcp-2", "inputs": map[string]string{"audience": prov}}), 201)
	f.CheckPasses(CannedUser.ID, "gcp-2")
	r = call(t, f, "POST", "/v1/me/connectors/gcp-2/check", tok, nil)
	if r.status != 422 || !strings.Contains(string(r.body), "provider_shared") {
		t.Fatalf("shared provider: %d %s", r.status, r.body)
	}
}
