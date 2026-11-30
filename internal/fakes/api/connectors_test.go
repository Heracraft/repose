package api

import (
	"strings"
	"testing"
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

func TestFakeFirstGrantOnlyOnTheDashboard(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, _ := f.CreateProject("cn-q", "large")
	want(t, call(t, f, "POST", "/v1/me/connectors", tok, map[string]any{"kind": "grafana", "inputs": map[string]string{"url": "https://g.example.com", "viewer_service_account_id": "1"}, "token": "t"}), 201)
	q, err := f.AddGrantQuestion(p.ID, "claude", "grafana", "", 0, "look at the alert", 0)
	if err != nil || q.Grant == nil || q.Grant.Repeat || len(q.Options) != 0 {
		t.Fatalf("first: %+v %v", q, err)
	}
	f.mu.Lock()
	e := f.answer(f.questions[len(f.questions)-1], "Grant", "ntfy")
	f.mu.Unlock()
	if e == nil || e.Code != "forbidden" {
		t.Fatalf("a first grant by link: %v", e)
	}
	r := call(t, f, "POST", "/v1/projects/"+p.ID+"/questions/"+q.ID+"/answer", tok, map[string]any{"answer": "Grant"})
	want(t, r, 200)
	if !strings.Contains(string(r.body), `"answer":"granted"`) {
		t.Fatalf("%s", r.body)
	}
	q2, _ := f.AddGrantQuestion(p.ID, "claude", "grafana", "", 0, "again", 0)
	if !q2.Grant.Repeat || len(q2.Options) != 2 {
		t.Fatalf("repeat %+v", q2)
	}
}
