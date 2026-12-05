package httpapi_test

import (
	"net/http"
	"slices"
	"testing"

	httpapi "github.com/heracraft/repose/internal/api/http"
)

// DECISIONS I-1812 (ENG-310): the dashboard is served from DASHBOARD_URL and from its www
// twin, and the view's mint is a credentialed fetch. A browser refuses a
// credentialed answer that says `*`, the fetch throws, and the page shows
// "Cannot reach the API". So both origins get their own name back with
// Allow-Credentials, on the preflight and on the answer, and any other
// origin still gets the wildcard.

func TestDashboardOriginsAreTheURLAndItsWWWTwin(t *testing.T) {
	cases := map[string][]string{
		"https://repose.run":     {"https://repose.run", "https://www.repose.run"},
		"https://repose.run/":    {"https://repose.run", "https://www.repose.run"},
		"https://www.repose.run": {"https://www.repose.run", "https://repose.run"},
		"http://localhost:5173":  {"http://localhost:5173"},
		"http://127.0.0.1:4173":  {"http://127.0.0.1:4173"},
		"":                       nil,
		"not a url":              nil,
	}
	for in, want := range cases {
		if got := httpapi.DashboardOrigins(in); !slices.Equal(got, want) {
			t.Errorf("DashboardOrigins(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestMintCORSNamesEachDashboardOriginWithCredentials(t *testing.T) {
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		d.ViewRelay = &fakeRelay{}
		d.ViewOrigins = httpapi.DashboardOrigins("https://repose.run")
	})
	tok, pid := newViewProject(t, e, "sub-view-cors", "vcors")
	path := e.api.URL + "/v1/projects/" + pid + "/browser/view"

	check := func(t *testing.T, res *http.Response, origin string, credentialed bool) {
		t.Helper()
		acao := res.Header.Get("Access-Control-Allow-Origin")
		acac := res.Header.Get("Access-Control-Allow-Credentials")
		if credentialed && (acao != origin || acac != "true") {
			t.Fatalf("%s %d: ACAO %q ACAC %q, want %q and true", origin, res.StatusCode, acao, acac, origin)
		}
		if !credentialed && (acao != "*" || acac != "") {
			t.Fatalf("%s %d: ACAO %q ACAC %q, want * and none", origin, res.StatusCode, acao, acac)
		}
	}
	for origin, credentialed := range map[string]bool{
		"https://repose.run":     true,
		"https://www.repose.run": true,
		"https://evil.example":   false,
	} {
		// The preflight a browser sends first, because of the bearer header.
		pre, _ := http.NewRequest(http.MethodOptions, path, nil)
		pre.Header.Set("Origin", origin)
		pre.Header.Set("Access-Control-Request-Method", "POST")
		pre.Header.Set("Access-Control-Request-Headers", "authorization")
		res, err := http.DefaultClient.Do(pre)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		check(t, res, origin, credentialed)

		// The mint itself, credentialed as the dashboard sends it.
		req, _ := http.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s: mint %d", origin, res.StatusCode)
		}
		check(t, res, origin, credentialed)
	}
}
