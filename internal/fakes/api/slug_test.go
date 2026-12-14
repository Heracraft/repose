package api

import (
	"net/http"
	"testing"
)

func TestFakeProjectResolvesSlugOrUUID(t *testing.T) {
	f := New(Options{})
	defer f.Close()

	p := mkProject(t, f, tok, "demo-slug", "")
	got := getProject(t, f, tok, "demo-slug")
	if got.ID != p.ID || got.Slug != "demo-slug" {
		t.Fatalf("get by slug = %+v, want id %s", got, p.ID)
	}
	wantErr(t, call(t, f, "GET", "/v1/projects/missing-slug", tok, nil), http.StatusNotFound, "not_found")
}
