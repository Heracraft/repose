package httpapi_test

import (
	"testing"
)

// DECISIONS I-1968: POST /projects with clone makes a machine that clones
// its GitHub repository at its start. The repository is remote_url (or
// a temporary project's checkout_remote), the project records it and the
// checkout the clone makes, and the start carries it to the guest in
// project_json. A create without clone is the shape it was.
func TestCreateFromAGitHubRepository(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-clone", "cloner")

	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "web", "class": "small", "remote_url": "github.com/acme/web.site", "clone": true})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	if r.body["clone_repository"] != "acme/web.site" || r.body["checkout"] != "web.site" || r.body["remote_url"] != "github.com/acme/web.site" {
		t.Fatalf("created: clone_repository %v checkout %v remote_url %v", r.body["clone_repository"], r.body["checkout"], r.body["remote_url"])
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create: %+v", op.Error)
	}
	if pj := e.lastProjectJSON(t, pid); pj["clone"] != "acme/web.site" || pj["remote_url"] != "github.com/acme/web.site" {
		t.Fatalf("project_json: %v", pj)
	}

	// A temporary machine clones its checkout_remote.
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "tmpweb", "class": "small", "expires_in_s": 3600, "checkout_remote": "github.com/acme/api", "clone": true})
	if r.status != 201 || r.body["clone_repository"] != "acme/api" || r.body["remote_url"] != nil {
		t.Fatalf("temporary: %d %s", r.status, r.raw)
	}

	// Without clone nothing changes: no repository, no checkout.
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "plain", "class": "small", "remote_url": "github.com/acme/plain"})
	if r.status != 201 || r.body["clone_repository"] != nil || r.body["checkout"] != nil {
		t.Fatalf("plain: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("plain create: %+v", op.Error)
	}
	if pj := e.lastProjectJSON(t, r.body["id"].(string)); pj["clone"] != nil {
		t.Fatalf("plain project_json: %v", pj)
	}

	// An agent started with the create would open before the clone.
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "agent", "class": "small", "remote_url": "github.com/acme/agent", "clone": true, "start_agent": true})
	if r.status != 400 || detailOf(t, r)["reason"] != "start_agent" {
		t.Fatalf("start_agent beside clone: %d %s", r.status, r.raw)
	}

	// clone needs a GitHub repository.
	for _, body := range []map[string]any{
		{"name": "c1", "class": "small", "clone": true},
		{"name": "c2", "class": "small", "clone": true, "remote_url": "gitlab.com/acme/web"},
		{"name": "c3", "class": "small", "clone": true, "remote_url": "github.com/acme"},
		{"name": "c4", "class": "small", "clone": true, "remote_url": "github.com/acme/web/tree"},
		{"name": "c5", "class": "small", "clone": true, "remote_url": "github.com/ac me/web"},
	} {
		r := e.do(t, tok, "POST", "/projects", body)
		if r.status != 400 || errCode(r) != "invalid" || detailOf(t, r)["reason"] != "clone" {
			t.Fatalf("%v: %d %s", body, r.status, r.raw)
		}
	}
}
