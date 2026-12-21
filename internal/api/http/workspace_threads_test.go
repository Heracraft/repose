package httpapi_test

import (
	"fmt"
	"testing"
)

// TestWorkspaceThreadIndex covers DECISIONS I-2609 against real Postgres: an
// empty read, a save by slug and by id, the bounds a save applies, an
// identical save keeping its time, owner isolation, API-token refusal, and
// the index leaving with a destroyed project.
func TestWorkspaceThreadIndex(t *testing.T) {
	e := newEnv(t)
	tokA, pid := newViewProject(t, e, "sub-wsthr-a", "wsthra")
	tokB := e.signIn(t, "sub-wsthr-b", "wsthrb")

	projects := func(tok string) []any {
		t.Helper()
		r := e.do(t, tok, "GET", "/me/workspace-threads", nil)
		if r.status != 200 {
			t.Fatalf("list: %d %s", r.status, r.raw)
		}
		list, _ := r.body["projects"].([]any)
		return list
	}
	if got := projects(tokA); len(got) != 0 {
		t.Fatalf("fresh account lists %d indexes, want 0", len(got))
	}

	entry := func(id, title string) map[string]any {
		return map[string]any{
			"id": id, "title": title, "agent": "claude", "pinned": false, "settled": false,
			"updated_at": "2026-12-20T10:00:00Z", "created_at": "2026-12-19T09:00:00+01:00",
		}
	}
	body := map[string]any{"threads": []any{
		entry("thr-1", "  Fix   the\tsidebar  "),
		entry("thr-1", "duplicate id"),
		map[string]any{"id": "thr-no-time", "title": "x", "agent": "claude"},
		map[string]any{"id": "thr bad id", "title": "x", "agent": "claude", "updated_at": "2026-12-20T10:00:00Z"},
		map[string]any{"id": "thr-bad-agent", "title": "x", "agent": "Not An Agent", "updated_at": "2026-12-20T10:00:00Z"},
		map[string]any{"id": "thr-\x00nul", "title": "x", "agent": "claude", "updated_at": "2026-12-20T10:00:00Z"},
		entry("thr-2", "Sec\x00ond\x07"),
	}}
	r := e.do(t, tokA, "PUT", "/projects/watched/workspace-threads", body)
	if r.status != 200 {
		t.Fatalf("save by slug: %d %s", r.status, r.raw)
	}
	saved, _ := r.body["threads"].([]any)
	if len(saved) != 2 {
		t.Fatalf("saved %d threads, want the 2 that pass the bounds: %s", len(saved), r.raw)
	}
	first := saved[0].(map[string]any)
	if first["id"] != "thr-1" || first["title"] != "Fix the sidebar" || first["created_at"] != "2026-12-19T08:00:00Z" {
		t.Fatalf("first entry not normalized: %+v", first)
	}
	if r.body["slug"] != "watched" || r.body["project_id"] != pid {
		t.Fatalf("save names the wrong project: %s", r.raw)
	}
	if second := saved[1].(map[string]any); second["title"] != "Sec ond" {
		t.Fatalf("control characters in a title: %+v", second)
	}
	savedAt := r.body["updated_at"]

	// The same list saved by id is not news: its time stays.
	r = e.do(t, tokA, "PUT", "/projects/"+pid+"/workspace-threads", map[string]any{"threads": []any{
		entry("thr-1", "Fix the sidebar"), entry("thr-2", "Sec ond"),
	}})
	if r.status != 200 || r.body["updated_at"] != savedAt {
		t.Fatalf("identical save: %d updated_at %v, want %v", r.status, r.body["updated_at"], savedAt)
	}

	got := projects(tokA)
	if len(got) != 1 || got[0].(map[string]any)["slug"] != "watched" {
		t.Fatalf("list after save: %+v", got)
	}

	// A save keeps at most 50 threads.
	many := make([]any, 0, 60)
	for i := range 60 {
		many = append(many, entry(fmt.Sprintf("thr-many-%d", i), "t"))
	}
	r = e.do(t, tokA, "PUT", "/projects/"+pid+"/workspace-threads", map[string]any{"threads": many})
	if kept, _ := r.body["threads"].([]any); r.status != 200 || len(kept) != 50 {
		t.Fatalf("cap: %d, kept %d", r.status, len(kept))
	}

	if r := e.do(t, tokA, "PUT", "/projects/"+pid+"/workspace-threads", map[string]any{}); r.status != 400 || errCode(r) != "invalid" {
		t.Fatalf("missing threads: %d %s", r.status, r.raw)
	}

	// Another account neither reads nor writes it.
	if got := projects(tokB); len(got) != 0 {
		t.Fatalf("other account lists %d indexes", len(got))
	}
	if r := e.do(t, tokB, "PUT", "/projects/"+pid+"/workspace-threads", body); r.status != 404 {
		t.Fatalf("other account's save: %d %s", r.status, r.raw)
	}
	if r := e.do(t, "", "GET", "/me/workspace-threads", nil); r.status != 401 {
		t.Fatalf("no auth: %d", r.status)
	}

	// No API token opens Workspace.
	rt := e.do(t, tokA, "POST", "/me/tokens", map[string]any{"name": "wsthr-tok", "scopes": []string{"read", "projects"}})
	if rt.status != 201 {
		t.Fatalf("create api token: %d %s", rt.status, rt.raw)
	}
	apiTok := rt.body["token"].(string)
	if r := e.do(t, apiTok, "GET", "/me/workspace-threads", nil); r.status != 403 || errCode(r) != "forbidden" {
		t.Fatalf("list with rpt_ token: %d %s", r.status, r.raw)
	}
	if r := e.do(t, apiTok, "PUT", "/projects/"+pid+"/workspace-threads", body); r.status != 403 || errCode(r) != "forbidden" {
		t.Fatalf("save with rpt_ token: %d %s", r.status, r.raw)
	}

	// A machine that does not run has no live list to save; its index stays.
	rs := e.do(t, tokA, "POST", "/projects/"+pid+"/stop", nil)
	if op := e.waitOp(t, rs); op.State != "done" {
		t.Fatalf("stop: %d %s %+v", rs.status, rs.raw, op.Error)
	}
	if r := e.do(t, tokA, "PUT", "/projects/"+pid+"/workspace-threads", body); r.status != 409 || errCode(r) != "conflict" {
		t.Fatalf("save for a stopped machine: %d %s", r.status, r.raw)
	}
	if got := projects(tokA); len(got) != 1 {
		t.Fatalf("stopped project lost its index: %+v", got)
	}

	// The index goes with the project.
	rd := e.do(t, tokA, "DELETE", "/projects/"+pid, nil)
	if op := e.waitOp(t, rd); op.State != "done" {
		t.Fatalf("destroy: %d %s %+v", rd.status, rd.raw, op.Error)
	}
	if got := projects(tokA); len(got) != 0 {
		t.Fatalf("destroyed project still lists an index: %+v", got)
	}
	var rows int
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select count(*) from project_workspace_threads where project_id = $1", pid).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("destroy left %d index rows", rows)
	}
}
