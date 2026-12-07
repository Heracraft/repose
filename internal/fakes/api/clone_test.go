package api

import (
	"net/http"
	"testing"
)

// TestCloneField: the fake takes and refuses `clone` as the api does
// (I-1968), so the CLI's tests meet the api's refusals.
func TestCloneField(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	for _, body := range []map[string]any{
		{"name": "c1", "class": "small", "clone": true},
		{"name": "c2", "class": "small", "clone": true, "remote_url": "gitlab.com/a/b"},
		{"name": "c3", "class": "small", "clone": true, "remote_url": "github.com/a/b", "start_agent": true},
	} {
		wantErr(t, call(t, f, "POST", "/v1/projects", tok, body), http.StatusBadRequest, "invalid")
	}
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "web", "class": "small", "clone": true, "remote_url": "github.com/acme/web"})
	want(t, r, http.StatusCreated)
	var got Project
	r.json(t, &got)
	if got.CloneRepository == nil || *got.CloneRepository != "acme/web" || got.Checkout == nil || *got.Checkout != "web" {
		t.Fatalf("created: clone_repository %v checkout %v", got.CloneRepository, got.Checkout)
	}
}
