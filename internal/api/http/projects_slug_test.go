package httpapi_test

import (
	"testing"
)

// TestProjectRoutesResolveSlugOrUUID verifies ENG-432: opening /projects/<slug>
// resolves the caller's live project by slug (not "id is not a valid id"),
// hides another user's slug as 404, and answers 404 for unknown or malformed ids.
func TestProjectRoutesResolveSlugOrUUID(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-slug-a", "sluga")
	other := e.signIn(t, "sub-slug-b", "slugb")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update users set has_card = true where logto_sub = 'sub-slug-a'"); err != nil {
		t.Fatal(err)
	}

	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "my-app", "class": "small"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	pid := r.body["id"].(string)

	// GET by slug resolves to the exact project.
	bySlug := e.do(t, tok, "GET", "/projects/my-app", nil)
	if bySlug.status != 200 || bySlug.body["id"] != pid || bySlug.body["slug"] != "my-app" {
		t.Fatalf("GET by slug: %d %s (want id %s)", bySlug.status, bySlug.raw, pid)
	}

	// Sub-routes using userProject also resolve by slug.
	ev := e.do(t, tok, "GET", "/projects/my-app/events", nil)
	if ev.status != 200 {
		t.Fatalf("GET events by slug: %d %s", ev.status, ev.raw)
	}

	// Another user gets 404 not_found, not 400 invalid.
	foreign := e.do(t, other, "GET", "/projects/my-app", nil)
	if foreign.status != 404 {
		t.Fatalf("foreign GET by slug: %d %s, want 404", foreign.status, foreign.raw)
	}

	// Missing slug and malformed id answer 404, never "id is not a valid id".
	for _, bad := range []string{"no-such-project", "Not_A_Slug!!"} {
		res := e.do(t, tok, "GET", "/projects/"+bad, nil)
		if res.status != 404 {
			t.Fatalf("GET /projects/%s: %d %s, want 404", bad, res.status, res.raw)
		}
	}

	// Project-scoped API tokens require the project UUID: foreign (and own) slugs
	// answer 403 token_project while the project's own UUID answers 200.
	r2 := e.do(t, tok, "POST", "/projects", map[string]any{"name": "other-app", "class": "small"})
	if r2.status != 201 {
		t.Fatalf("create other-app: %d %s", r2.status, r2.raw)
	}
	if op := e.waitOp(t, r2); op.State != "done" {
		t.Fatalf("create other-app op: %+v", op.Error)
	}
	mt := e.do(t, tok, "POST", "/me/tokens", map[string]any{
		"name":       "my-app-only",
		"scopes":     []string{"read"},
		"project_id": pid,
	})
	if mt.status != 201 {
		t.Fatalf("create scoped token: %d %s", mt.status, mt.raw)
	}
	scopedTok := mt.body["token"].(string)
	if okRes := e.do(t, scopedTok, "GET", "/projects/"+pid, nil); okRes.status != 200 {
		t.Fatalf("scoped token GET own UUID: %d %s, want 200", okRes.status, okRes.raw)
	}
	for _, slugPath := range []string{"/projects/other-app", "/projects/my-app"} {
		forb := e.do(t, scopedTok, "GET", slugPath, nil)
		detail, _ := forb.body["error"].(map[string]any)["detail"].(map[string]any)
		if forb.status != 403 || detail["reason"] != "token_project" {
			t.Fatalf("scoped token GET %s: %d %s, want 403 token_project", slugPath, forb.status, forb.raw)
		}
	}

	// Live project wins over a destroyed project with the same slug.
	del := e.do(t, tok, "DELETE", "/projects/"+pid, nil)
	if del.status != 202 {
		t.Fatalf("destroy my-app: %d %s", del.status, del.raw)
	}
	if op := e.waitOp(t, del); op.State != "done" {
		t.Fatalf("destroy my-app op: %+v", op.Error)
	}
	recreated := e.do(t, tok, "POST", "/projects", map[string]any{"name": "my-app", "class": "small"})
	if recreated.status != 201 {
		t.Fatalf("recreate my-app: %d %s", recreated.status, recreated.raw)
	}
	if op := e.waitOp(t, recreated); op.State != "done" {
		t.Fatalf("recreate my-app op: %+v", op.Error)
	}
	newPID := recreated.body["id"].(string)
	if newPID == pid {
		t.Fatalf("expected new UUID after recreate, got same %s", pid)
	}
	liveBySlug := e.do(t, tok, "GET", "/projects/my-app", nil)
	if liveBySlug.status != 200 || liveBySlug.body["id"] != newPID {
		t.Fatalf("GET /projects/my-app after recreate: %d %s (want live id %s)", liveBySlug.status, liveBySlug.raw, newPID)
	}
}
