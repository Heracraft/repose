package httpapi_test

import (
	"testing"
)

func TestGetGitHubReposRouteAndTokenPolicy(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-gh-repos", "ghrepos")

	// Unconnected account gets 200 with connected=false and empty repositories.
	r := e.do(t, tok, "GET", "/connectors/github/repos?page=1&per_page=25", nil)
	if r.status != 200 {
		t.Fatalf("GET /connectors/github/repos: %d %s", r.status, r.raw)
	}
	if r.body["connected"] != false {
		t.Fatalf("connected = %v, want false", r.body["connected"])
	}
	repos, ok := r.body["repositories"].([]any)
	if !ok || len(repos) != 0 {
		t.Fatalf("repositories = %#v, want empty array", r.body["repositories"])
	}

	// Login-only route: API token must be refused with 403 token_never.
	cr := e.do(t, tok, "POST", "/me/tokens", map[string]any{"name": "ci-read", "scopes": []string{"read"}})
	if cr.status != 201 {
		t.Fatalf("create token: %d %s", cr.status, cr.raw)
	}
	apiTok := cr.body["token"].(string)
	tr := e.do(t, apiTok, "GET", "/connectors/github/repos", nil)
	if tr.status != 403 || detailOf(t, tr)["reason"] != "token_never" {
		t.Fatalf("API token on /connectors/github/repos = %d %s, want 403 token_never", tr.status, tr.raw)
	}
}
