package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestWorkspaceAndPreviewRoutes(t *testing.T) {
	f := New(Options{})
	defer f.Close()

	p := mkProject(t, f, tok, "ws-app", "")

	// Workspace proxy returns 503 workspace_unavailable on a running machine.
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		r := call(t, f, method, "/v1/projects/"+p.ID+"/workspace/threads", tok, nil)
		want(t, r, http.StatusServiceUnavailable)
		if !strings.Contains(string(r.body), `"code":"workspace_unavailable"`) {
			t.Fatalf("%s proxy body: %s", method, r.body)
		}
	}

	// Stream ticket mint sets both legacy repose_ws_stream and per-project cookie.
	r := call(t, f, "POST", "/v1/projects/"+p.ID+"/workspace/stream-ticket", tok, nil)
	want(t, r, http.StatusOK)
	var ticketResp struct {
		OK         bool   `json:"ok"`
		EventsPath string `json:"events_path"`
		PTYPath    string `json:"pty_path"`
		ExpiresAt  string `json:"expires_at"`
	}
	r.json(t, &ticketResp)
	if !ticketResp.OK || ticketResp.EventsPath != "/v1/workspace/stream/events" || ticketResp.PTYPath != "/v1/workspace/stream/pty" || ticketResp.ExpiresAt == "" {
		t.Fatalf("ticket response: %s", r.body)
	}
	cookies := r.header.Values("Set-Cookie")
	wantProjectCookie := "repose_ws_stream_" + strings.ReplaceAll(p.ID, "-", "") + "="
	foundLegacy, foundProject := false, false
	for _, sc := range cookies {
		for _, wantAttr := range []string{"Path=/v1/workspace/stream", "HttpOnly", "Secure", "SameSite=Strict"} {
			if !strings.Contains(sc, wantAttr) {
				t.Fatalf("Set-Cookie %q missing %q", sc, wantAttr)
			}
		}
		if strings.HasPrefix(sc, "repose_ws_stream=") {
			foundLegacy = true
		}
		if strings.HasPrefix(sc, wantProjectCookie) {
			foundProject = true
		}
	}
	if !foundLegacy || !foundProject {
		t.Fatalf("Set-Cookie headers %v missing legacy (%v) or per-project (%v)", cookies, foundLegacy, foundProject)
	}

	// Stream routes require cookie (no bearer auth) and upgrade header for PTY.
	wantErr(t, call(t, f, "GET", "/v1/workspace/stream/events", "", nil), http.StatusUnauthorized, "workspace_expired")
	wantErr(t, call(t, f, "GET", "/v1/workspace/stream/events?project_id="+p.ID, "", nil), http.StatusUnauthorized, "workspace_expired")
	wantErr(t, call(t, f, "GET", "/v1/workspace/stream/events?project_id=not-a-uuid", "", nil), http.StatusBadRequest, "invalid")
	wantErr(t, call(t, f, "GET", "/v1/workspace/stream/pty", "", nil), http.StatusBadRequest, "invalid")

	// Preview mint validates port range and excluded ports, then returns 503 preview_unconfigured.
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/preview/mint", tok, map[string]any{"port": 80}), http.StatusBadRequest, "invalid")
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/preview/mint", tok, map[string]any{"port": 6080}), http.StatusBadRequest, "invalid")
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/preview/mint", tok, map[string]any{"port": 3000}), http.StatusServiceUnavailable, "preview_unconfigured")

	// Stopped project answers 409 machine_not_running across workspace and preview routes.
	opID(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, nil))
	r = call(t, f, "GET", "/v1/projects/"+p.ID+"/workspace/threads", tok, nil)
	want(t, r, http.StatusConflict)
	if !strings.Contains(string(r.body), `"code":"machine_not_running"`) {
		t.Fatalf("stopped proxy: %s", r.body)
	}
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/workspace/stream-ticket", tok, nil)
	want(t, r, http.StatusConflict)
	r = call(t, f, "POST", "/v1/projects/"+p.ID+"/preview/mint", tok, map[string]any{"port": 3000})
	want(t, r, http.StatusConflict)

	// API tokens (rpt_) cannot reach workspace or preview routes.
	r = call(t, f, "POST", "/v1/me/tokens", tok, map[string]any{"name": "ci", "scopes": []string{"read", "projects"}})
	want(t, r, http.StatusCreated)
	var created struct {
		Token string `json:"token"`
	}
	r.json(t, &created)
	wantErr(t, call(t, f, "GET", "/v1/projects/"+p.ID+"/workspace/threads", created.Token, nil), http.StatusForbidden, "forbidden")
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/workspace/stream-ticket", created.Token, nil), http.StatusForbidden, "forbidden")
	wantErr(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/preview/mint", created.Token, map[string]any{"port": 3000}), http.StatusForbidden, "forbidden")
}

// The seeded thread list answers only where the api would let a guest
// answer (DECISIONS I-2615): every refusal the api gives stays in front
// of it, so a dashboard built against the fake sees the same no.
func TestWorkspaceThreadSeedKeepsTheRefusals(t *testing.T) {
	f := New(Options{})
	defer f.Close()

	p := mkProject(t, f, tok, "ws-threads", "")
	other := mkProject(t, f, tok, "ws-none", "")
	path := "/v1/projects/" + p.ID + "/workspace/threads"
	f.SetWorkspaceThreads(p.ID, []WorkspaceThread{
		{ID: "t1", Machine: p.Slug, Title: "one", Agent: "claude", Status: "working", UpdatedAt: "2026-12-21T10:00:00Z"},
		{ID: "t2", Machine: p.Slug, Title: "two", Agent: "agy", Status: "idle", Settled: true, UpdatedAt: "2026-12-21T09:00:00Z"},
	})

	r := call(t, f, "GET", path, tok, nil)
	want(t, r, http.StatusOK)
	var got struct {
		Threads []WorkspaceThread `json:"threads"`
	}
	r.json(t, &got)
	if len(got.Threads) != 2 || got.Threads[0].ID != "t1" || !got.Threads[1].Settled {
		t.Fatalf("seeded threads: %s", r.body)
	}

	// Only the list is seeded: a write to it, another path and another
	// project still meet a guest with no daemon.
	for _, c := range []struct{ method, path string }{
		{"POST", path},
		{"GET", "/v1/projects/" + p.ID + "/workspace/threads/t1"},
		{"GET", "/v1/projects/" + other.ID + "/workspace/threads"},
	} {
		r := call(t, f, c.method, c.path, tok, nil)
		want(t, r, http.StatusServiceUnavailable)
		if !strings.Contains(string(r.body), `"code":"workspace_unavailable"`) {
			t.Fatalf("%s %s: %s", c.method, c.path, r.body)
		}
	}

	// An API token is refused before the seed.
	r = call(t, f, "POST", "/v1/me/tokens", tok, map[string]any{"name": "ci", "scopes": []string{"read", "projects"}})
	want(t, r, http.StatusCreated)
	var created struct {
		Token string `json:"token"`
	}
	r.json(t, &created)
	wantErr(t, call(t, f, "GET", path, created.Token, nil), http.StatusForbidden, "forbidden")

	// A resting machine and a stopped one answer 409 with the seed in place.
	since := f.now()
	if err := f.SetResting(p.ID, &since); err != nil {
		t.Fatal(err)
	}
	r = call(t, f, "GET", path, tok, nil)
	want(t, r, http.StatusConflict)
	if !strings.Contains(string(r.body), `"code":"machine_not_running"`) {
		t.Fatalf("resting: %s", r.body)
	}
	if err := f.SetResting(p.ID, nil); err != nil {
		t.Fatal(err)
	}
	opID(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, nil))
	r = call(t, f, "GET", path, tok, nil)
	want(t, r, http.StatusConflict)

	// nil removes the seed.
	opID(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/start", tok, nil))
	f.SetWorkspaceThreads(p.ID, nil)
	want(t, call(t, f, "GET", path, tok, nil), http.StatusServiceUnavailable)
}
