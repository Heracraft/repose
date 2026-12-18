package api

import (
	"net/http"
	"testing"
)

// The synced Workspace state (I-2349) as the api keeps it: nothing before
// the first save, a revision per change, a stale base refused with the
// newest state, the same state saved once, and 304 for a known revision.
func TestFakeWorkspaceStateSync(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	type view struct {
		UserID    string         `json:"user_id"`
		Revision  int64          `json:"revision"`
		UpdatedAt *string        `json:"updated_at"`
		State     map[string]any `json:"state"`
	}
	var v view
	r := call(t, f, "GET", "/v1/me/workspace-state", tok, nil)
	want(t, r, 200)
	r.json(t, &v)
	if v.Revision != 0 || v.State != nil || v.UpdatedAt != nil || v.UserID == "" || r.header.Get("ETag") != `"ws-rev-0"` {
		t.Fatalf("before the first save: %s (ETag %q)", r.body, r.header.Get("ETag"))
	}

	put := func(base int64, state map[string]any) resp {
		t.Helper()
		return call(t, f, "PUT", "/v1/me/workspace-state", tok, map[string]any{"base_revision": base, "state": state})
	}
	wantErr(t, call(t, f, "PUT", "/v1/me/workspace-state", tok, map[string]any{"state": map[string]any{}}), 400, "invalid")
	wantErr(t, call(t, f, "PUT", "/v1/me/workspace-state", tok, map[string]any{"base_revision": 0}), 400, "invalid")

	r = put(0, map[string]any{"sort_mode": "updated_at"})
	want(t, r, 200)
	r.json(t, &v)
	if v.Revision != 1 || v.State["sort_mode"] != "updated_at" || v.UpdatedAt == nil {
		t.Fatalf("the first save: %s", r.body)
	}
	// The same state again changes nothing.
	r = put(1, map[string]any{"sort_mode": "updated_at"})
	want(t, r, 200)
	r.json(t, &v)
	if v.Revision != 1 {
		t.Fatalf("the same state saved twice is revision %d", v.Revision)
	}
	// A stale base is refused with the newest state.
	r = put(0, map[string]any{"sort_mode": "created_at"})
	wantErr(t, r, 409, "conflict")
	var env struct {
		Error struct {
			Detail view `json:"detail"`
		} `json:"error"`
	}
	r.json(t, &env)
	if env.Error.Detail.Revision != 1 || env.Error.Detail.State["sort_mode"] != "updated_at" {
		t.Fatalf("the conflict carries %s", r.body)
	}
	want(t, put(1, map[string]any{"sort_mode": "created_at"}), 200)

	req, _ := http.NewRequest("GET", f.URL()+"/v1/me/workspace-state", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("If-None-Match", `"ws-rev-2"`)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("a GET of a known revision: %d", res.StatusCode)
	}
}
