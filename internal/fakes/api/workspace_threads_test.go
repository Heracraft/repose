package api

import (
	"net/http"
	"testing"
	"time"
)

// The Workspace thread index (I-2609) as the api keeps it: nothing before a
// save, a save by slug read back by the account, the same list keeping its
// time, no API token, and nothing left once the project is destroyed.
func TestFakeWorkspaceThreadIndex(t *testing.T) {
	clock := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	f := New(Options{Now: func() time.Time { return clock }})
	defer f.Close()
	p := mkProject(t, f, tok, "indexed", "")
	type view struct {
		Projects []struct {
			ProjectID string           `json:"project_id"`
			Slug      string           `json:"slug"`
			UpdatedAt string           `json:"updated_at"`
			Threads   []map[string]any `json:"threads"`
		} `json:"projects"`
	}
	list := func() view {
		t.Helper()
		var v view
		r := call(t, f, "GET", "/v1/me/workspace-threads", tok, nil)
		want(t, r, 200)
		r.json(t, &v)
		return v
	}
	if v := list(); len(v.Projects) != 0 {
		t.Fatalf("before a save: %+v", v)
	}
	threads := []map[string]any{{"id": "thr-1", "title": "One", "agent": "claude", "pinned": false, "settled": false, "updated_at": "2026-12-20T10:00:00Z"}}
	wantErr(t, call(t, f, "PUT", "/v1/projects/"+p.ID+"/workspace-threads", tok, map[string]any{}), 400, "invalid")
	wantErr(t, call(t, f, "PUT", "/v1/projects/nope/workspace-threads", tok, map[string]any{"threads": threads}), 404, "not_found")
	want(t, call(t, f, "PUT", "/v1/projects/"+p.Slug+"/workspace-threads", tok, map[string]any{"threads": threads}), 200)
	v := list()
	if len(v.Projects) != 1 || v.Projects[0].ProjectID != p.ID || v.Projects[0].Slug != p.Slug || len(v.Projects[0].Threads) != 1 || v.Projects[0].Threads[0]["title"] != "One" {
		t.Fatalf("after a save: %+v", v)
	}
	savedAt := v.Projects[0].UpdatedAt
	clock = clock.Add(time.Minute)
	want(t, call(t, f, "PUT", "/v1/projects/"+p.ID+"/workspace-threads", tok, map[string]any{"threads": threads}), 200)
	if again := list(); again.Projects[0].UpdatedAt != savedAt {
		t.Fatalf("the same list moved its time: %s -> %s", savedAt, again.Projects[0].UpdatedAt)
	}

	r := call(t, f, "POST", "/v1/me/tokens", tok, map[string]any{"name": "ci", "scopes": []string{"read", "projects"}})
	want(t, r, http.StatusCreated)
	var created struct {
		Token string `json:"token"`
	}
	r.json(t, &created)
	wantErr(t, call(t, f, "GET", "/v1/me/workspace-threads", created.Token, nil), http.StatusForbidden, "forbidden")
	wantErr(t, call(t, f, "PUT", "/v1/projects/"+p.ID+"/workspace-threads", created.Token, map[string]any{"threads": threads}), http.StatusForbidden, "forbidden")

	opID(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, nil))
	wantErr(t, call(t, f, "PUT", "/v1/projects/"+p.ID+"/workspace-threads", tok, map[string]any{"threads": threads}), http.StatusConflict, "conflict")
	if v := list(); len(v.Projects) != 1 {
		t.Fatalf("after stop: %+v", v)
	}
	opID(t, call(t, f, "DELETE", "/v1/projects/"+p.ID, tok, nil))
	if v := list(); len(v.Projects) != 0 {
		t.Fatalf("after destroy: %+v", v)
	}
}
