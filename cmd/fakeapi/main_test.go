package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/heracraft/repose/internal/fakes/api"
)

func post(t *testing.T, url string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	res, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res
}

func apiCall(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rd)
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if out != nil {
		_ = json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

// The admin listener reaches the No-Nix states (council 2026-11-22,
// finding 8): POST /runtime makes a billed customer's new machines
// Ubuntu, and POST /pending-base sets a project's waiting base.
func TestAdminRuntimeAndPendingBase(t *testing.T) {
	f := api.New(api.Options{Billing: true})
	defer f.Close()
	admin, err := newAdminServer(f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	if res := post(t, admin.URL+"/runtime", map[string]string{"default": "ubuntu"}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("/runtime with a bad value: %d", res.StatusCode)
	}
	if res := post(t, admin.URL+"/runtime", map[string]string{"default": "erofs"}); res.StatusCode != http.StatusOK {
		t.Fatalf("/runtime: %d", res.StatusCode)
	}
	var p struct {
		ID                 string  `json:"id"`
		GuestRuntime       string  `json:"guest_runtime"`
		PendingBaseVersion *string `json:"pending_base_version"`
	}
	if code := apiCall(t, "POST", f.URL()+"/v1/projects", map[string]any{"name": "app", "class": "small"}, &p); code != http.StatusCreated || p.GuestRuntime != "erofs" {
		t.Fatalf("a billed create after /runtime erofs: %d %+v", code, p)
	}
	if res := post(t, admin.URL+"/pending-base", map[string]string{"project_id": p.ID, "version": "2026.11.29.1"}); res.StatusCode != http.StatusOK {
		t.Fatalf("/pending-base: %d", res.StatusCode)
	}
	apiCall(t, "GET", f.URL()+"/v1/projects/"+p.ID, nil, &p)
	if p.PendingBaseVersion == nil || *p.PendingBaseVersion != "2026.11.29.1" {
		t.Fatalf("pending after /pending-base: %+v", p.PendingBaseVersion)
	}
	if res := post(t, admin.URL+"/pending-base", map[string]string{"project_id": "nope", "version": "x"}); res.StatusCode != http.StatusNotFound {
		t.Fatalf("/pending-base on an unknown project: %d", res.StatusCode)
	}
}

// A seed script makes a run and then a duplicate of it (DECISIONS
// I-1898): POST /trigger-run answers the new run's id, and takes
// duplicate_of, replay_of and dedupe_key.
func TestAdminTriggerRunAnswersItsIDAndTakesTheLinks(t *testing.T) {
	f := api.New(api.Options{})
	defer f.Close()
	admin, err := newAdminServer(f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	var p struct {
		ID string `json:"id"`
	}
	if code := apiCall(t, "POST", f.URL()+"/v1/projects", map[string]any{"name": "seed", "class": "small"}, &p); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if code := apiCall(t, "POST", f.URL()+"/v1/projects/"+p.ID+"/triggers", map[string]any{"name": "triage", "kind": "route", "route": "triage"}, nil); code != http.StatusCreated {
		t.Fatalf("add trigger: %d", code)
	}
	add := func(body map[string]any) (int, string) {
		b, _ := json.Marshal(body)
		res, err := http.Post(admin.URL+"/trigger-run", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var out struct {
			RunID string `json:"run_id"`
		}
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out.RunID
	}
	code, first := add(map[string]any{"project_id": p.ID, "trigger": "triage", "state": "done", "source": "route", "payload_bytes": 2214})
	if code/100 != 2 || first == "" {
		t.Fatalf("/trigger-run: %d, run_id %q", code, first)
	}
	code, dup := add(map[string]any{"project_id": p.ID, "trigger": "triage", "state": "skipped", "reason": "duplicate",
		"source": "route", "dedupe_key": "evt-1", "duplicate_of": first})
	if code/100 != 2 || dup == "" || dup == first {
		t.Fatalf("/trigger-run duplicate: %d, run_id %q", code, dup)
	}
	code, replay := add(map[string]any{"project_id": p.ID, "trigger": "triage", "state": "done", "source": "hand", "replay_of": first})
	if code/100 != 2 || replay == "" {
		t.Fatalf("/trigger-run replay: %d", code)
	}
	var runs []api.FakeTriggerRun
	if code := apiCall(t, "GET", f.URL()+"/v1/projects/"+p.ID+"/trigger-runs", nil, &runs); code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	seen := 0
	for _, r := range runs {
		switch r.RunID {
		case dup:
			seen++
			if r.DuplicateOf != first || r.DedupeKey != "evt-1" {
				t.Errorf("the duplicate is %+v", r)
			}
		case replay:
			seen++
			if r.ReplayOf != first {
				t.Errorf("the replay is %+v", r)
			}
		}
	}
	if seen != 2 {
		t.Errorf("found %d of the two seeded links in %+v", seen, runs)
	}
	if code, _ := add(map[string]any{"project_id": p.ID, "trigger": "nope", "state": "done"}); code != http.StatusNotFound {
		t.Errorf("a run for a trigger that does not exist: %d, want 404", code)
	}
}

// The local dashboard's "connect GitHub" never leaves localhost: install-url
// points at the admin listener's page, which sends the browser back to the
// dashboard's setup URL; posting what came back opens a cloud trial that
// was refused for no_github.
func TestAdminGitHubInstallStaysLocal(t *testing.T) {
	f := api.New(api.Options{Billing: true})
	defer f.Close()
	admin, err := newAdminServer(f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	if res := post(t, admin.URL+"/billing", map[string]any{"mode": "none", "cloud_trial": map[string]any{"eligible": false, "reason": "no_github"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("/billing: %d", res.StatusCode)
	}

	req, _ := http.NewRequest("GET", f.URL()+"/v1/connectors/github/install-url?state=s1", nil)
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Origin", "http://localhost:5173")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		URL string `json:"url"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	_ = res.Body.Close()
	if out.URL != admin.URL+"/github/install?state=s1" {
		t.Fatalf("install-url = %q, want the admin listener's page", out.URL)
	}

	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err = noFollow.Get(out.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	back, err := res.Location()
	if res.StatusCode != http.StatusSeeOther || err != nil {
		t.Fatalf("the install page: %d %v", res.StatusCode, err)
	}
	q := back.Query()
	if back.Host != "localhost:5173" || back.Path != "/connectors/connect/github" || q.Get("state") != "s1" || q.Get("installation_id") == "" || q.Get("code") == "" {
		t.Fatalf("the install page sends the browser to %q", back)
	}
	if res, err := noFollow.Get(out.URL); err != nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("the install page a second time: %v %v", res, err)
	}

	if code := apiCall(t, "POST", f.URL()+"/v1/connectors/github/setup", map[string]any{"installation_id": q.Get("installation_id"), "code": q.Get("code")}, nil); code != http.StatusOK {
		t.Fatalf("setup: %d", code)
	}
	var b struct {
		CloudTrial struct {
			Eligible bool   `json:"eligible"`
			Reason   string `json:"reason"`
		} `json:"cloud_trial"`
	}
	apiCall(t, "GET", f.URL()+"/v1/billing", nil, &b)
	if !b.CloudTrial.Eligible || b.CloudTrial.Reason != "eligible" {
		t.Fatalf("cloud trial after connecting GitHub: %+v", b.CloudTrial)
	}
}
