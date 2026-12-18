package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProfileReadsTheTokensAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" || r.Header.Get("Authorization") != "Bearer ghu_x" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		_, _ = w.Write([]byte(`{"login":"octo","id":583231,"type":"User","created_at":"2011-01-25T18:44:36Z","public_repos":8,"public_gists":2}`))
	}))
	defer srv.Close()
	a := &App{API: srv.URL, Web: srv.URL}

	p, err := a.Profile(context.Background(), "ghu_x")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2011, 1, 25, 18, 44, 36, 0, time.UTC)
	if p.ID != 583231 || p.Login != "octo" || !p.CreatedAt.Equal(want) || p.PublicRepos != 8 || p.PublicGists != 2 || !p.Personal() {
		t.Fatalf("profile = %+v", p)
	}
	if _, err := a.Profile(context.Background(), "wrong"); err == nil {
		t.Fatal("a refused token read a profile")
	}
	for _, q := range []*Profile{nil, {ID: 1, Type: "Organization"}, {ID: 1, Type: "Bot"}, {ID: 0, Type: "User"}} {
		if q.Personal() {
			t.Errorf("%+v counts as a person", q)
		}
	}
}
