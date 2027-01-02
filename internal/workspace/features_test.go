package workspace

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A word that the daemon says has its route: a page calls it on the word alone.
func TestEachFeatureHasItsRoute(t *testing.T) {
	s := NewServer(Config{HomeDir: t.TempDir(), RepoRoot: t.TempDir(), Mode: "hosted", NoGuestdRelay: true})
	defer s.Close()
	m := "/api/v1/machines/" + s.fleet.LocalSlug()
	routes := map[string][2]string{
		"agent_logins": {"GET", m + "/agent-logins"},
		"attention":    {"PUT", m + "/attention"},
		"batch":        {"POST", m + "/threads/batch"},
		"desk":         {"GET", m + "/threads/thr-1/desk"},
		"goals":        {"GET", m + "/goals"},
		"handoff":      {"PUT", m + "/threads/thr-1/handoff"},
		"scripts":      {"GET", m + "/scripts"},
		"stop_port":    {"POST", m + "/ports/3000/stop"},
		"usage":        {"GET", m + "/usage"},
	}
	if len(routes) != len(daemonFeatures) {
		t.Fatal("a feature has no route here")
	}
	for _, f := range daemonFeatures {
		req := httptest.NewRequest(routes[f][0], routes[f][1], nil)
		if _, pattern := s.mux.Handler(req); pattern == "" || routes[f][0] == "" {
			t.Errorf("%s: no route", f)
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
}
