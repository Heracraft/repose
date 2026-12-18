package httpapi_test

import (
	"net/http"
	"slices"
	"strings"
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

func TestCORSAllowsAndExposesWorkspaceFileHeaders(t *testing.T) {
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) {
		d.ViewOrigins = httpapi.DashboardOrigins("https://repose.run")
	})

	pre, _ := http.NewRequest(http.MethodOptions, e.api.URL+"/v1/projects/00000000-0000-0000-0000-000000000000/workspace/machines/demo/fs/raw", nil)
	pre.Header.Set("Origin", "https://repose.run")
	pre.Header.Set("Access-Control-Request-Method", "GET")
	pre.Header.Set("Access-Control-Request-Headers", "authorization, if-none-match, if-modified-since, range")

	res, err := http.DefaultClient.Do(pre)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", res.StatusCode)
	}

	allow := res.Header.Get("Access-Control-Allow-Headers")
	for _, h := range []string{"Authorization", "Content-Type", "If-None-Match", "If-Modified-Since", "Range"} {
		if !strings.Contains(allow, h) {
			t.Errorf("Access-Control-Allow-Headers = %q, missing %q", allow, h)
		}
	}
	expose := res.Header.Get("Access-Control-Expose-Headers")
	for _, h := range []string{"Repose-Event-Count", "X-Request-Id", "ETag", "Content-Disposition", "Accept-Ranges", "Content-Range"} {
		if !strings.Contains(expose, h) {
			t.Errorf("Access-Control-Expose-Headers = %q, missing %q", expose, h)
		}
	}
	if got := res.Header.Get("Access-Control-Max-Age"); got != "86400" {
		t.Errorf("Access-Control-Max-Age = %q, want 86400", got)
	}
}
