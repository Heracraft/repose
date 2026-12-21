package desktopd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestControlRouteForIsAClosedList(t *testing.T) {
	const id = "0194e000-0000-7000-8000-000000000001"
	cases := []struct {
		method, rest string
		want         bool
	}{
		{http.MethodGet, "me", true},
		{http.MethodGet, "billing", true},
		{http.MethodGet, "projects", true},
		{http.MethodGet, "hosts", true},
		{http.MethodGet, "connectors/github/repos", true},
		{http.MethodPost, "projects", true},
		{http.MethodPost, "billing/cloud-trial", true},
		{http.MethodDelete, "projects/" + id, true},

		{http.MethodPatch, "me", false},
		{http.MethodGet, "me/workspace-state", false},
		{http.MethodGet, "projects/" + id, false},
		{http.MethodPost, "projects/" + id + "/stop", false},
		{http.MethodDelete, "projects", false},
		{http.MethodDelete, "projects/" + id + "/", false},
		{http.MethodDelete, "projects/../hosts/" + id, false},
		{http.MethodDelete, "hosts/" + id, false},
		{http.MethodPost, "hosts", false},
		{http.MethodGet, "secrets", false},
		{http.MethodGet, "tokens", false},
		{http.MethodPost, "billing/checkout", false},
		{http.MethodGet, "connectors", false},
		{http.MethodGet, "", false},
	}
	for _, tc := range cases {
		if _, got := controlRouteFor(tc.method, tc.rest); got != tc.want {
			t.Errorf("controlRouteFor(%s, %q) = %v, want %v", tc.method, tc.rest, got, tc.want)
		}
	}
}

func TestControlLedgerForgetsAfterTheWindow(t *testing.T) {
	var l controlLedger
	now := time.Now()
	l.note("a", now)
	if !l.has("a", now.Add(controlTakeBackWindow-time.Second)) {
		t.Fatal("a machine made inside the window is not held")
	}
	if l.has("a", now.Add(controlTakeBackWindow+time.Second)) {
		t.Fatal("a machine made before the window is still held")
	}
	if l.has("b", now) {
		t.Fatal("a machine never made is held")
	}
	for i := 0; i < controlTakeBackMax*2; i++ {
		l.note(string(rune('A'+i%26))+strings.Repeat("x", i), now)
	}
	if len(l.made) > controlTakeBackMax {
		t.Fatalf("ledger holds %d entries, cap is %d", len(l.made), controlTakeBackMax)
	}
}

// The relay sends a listed route to the api with the daemon's token, hands
// back the api's status and body unchanged, refuses an unlisted route without
// calling the api, and destroys only a machine it made.
func TestCloudControlRelay(t *testing.T) {
	const (
		madeID  = "0194e000-0000-7000-8000-0000000000aa"
		otherID = "0194e000-0000-7000-8000-0000000000bb"
	)
	var (
		mu   sync.Mutex
		seen []string
	)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer test-cloud-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"bad token"}}`))
			return
		}
		key := r.Method + " " + r.URL.RequestURI()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects":
			_, _ = w.Write([]byte(`[]`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"t","billing":{"status":"active","plan":"pro"}}`))
			return
		}
		mu.Lock()
		seen = append(seen, key)
		mu.Unlock()
		switch key {
		case "GET /v1/hosts":
			_, _ = w.Write([]byte(`[{"id":"h1","name":"mini","state":"ready"}]`))
		case "GET /v1/connectors/github/repos?q=pay&page=2":
			_, _ = w.Write([]byte(`{"connected":true,"repositories":[]}`))
		case "POST /v1/projects":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"agent_default":"codex"`) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"` + madeID + `","slug":"made","name":"made","state":"creating","class":"small"}`))
		case "POST /v1/billing/cloud-trial":
			w.Header().Set("X-Request-Id", "req-7")
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"code":"payment_required","message":"No trial.","detail":{"reason":"used"}}}`))
		case "DELETE /v1/projects/" + madeID:
			_, _ = w.Write([]byte(`{"op_id":"op1","state":"destroying"}`))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer api.Close()

	_, _, info, base := startCloudTestServer(t, api.URL+"/v1")

	do := func(method, path, body string) (int, string, http.Header) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, base+"/desktop/v1/control/"+path, rd)
		req.Header.Set("Authorization", "Bearer "+info.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw), resp.Header
	}

	if st, body, _ := do(http.MethodGet, "hosts", ""); st != http.StatusOK || !strings.Contains(body, `"name":"mini"`) {
		t.Fatalf("GET hosts = %d %s", st, body)
	}
	if st, body, _ := do(http.MethodGet, "connectors/github/repos?q=pay&page=2", ""); st != http.StatusOK || !strings.Contains(body, `"connected":true`) {
		t.Fatalf("GET repos = %d %s", st, body)
	}
	// A query string on a route that takes none stays behind.
	if st, _, _ := do(http.MethodGet, "hosts?x=1", ""); st != http.StatusOK {
		t.Fatalf("GET hosts?x=1 = %d", st)
	}

	// The api's refusal comes back as the api wrote it.
	st, body, hdr := do(http.MethodPost, "billing/cloud-trial", "")
	if st != http.StatusPaymentRequired || !strings.Contains(body, `"reason":"used"`) || hdr.Get("X-Request-Id") != "req-7" {
		t.Fatalf("POST cloud-trial = %d %s (request id %q)", st, body, hdr.Get("X-Request-Id"))
	}

	// Unlisted routes are refused here.
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, "secrets"},
		{http.MethodPost, "projects/" + otherID + "/stop"},
		{http.MethodPatch, "me"},
	} {
		if st, body, _ := do(p.method, p.path, ""); st != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
			t.Fatalf("%s %s = %d %s, want 404 not_found", p.method, p.path, st, body)
		}
	}

	// A machine the relay did not make is not destroyed.
	if st, body, _ := do(http.MethodDelete, "projects/"+otherID, ""); st != http.StatusForbidden {
		t.Fatalf("DELETE other = %d %s, want 403", st, body)
	}
	if st, body, _ := do(http.MethodDelete, "projects/"+madeID, ""); st != http.StatusForbidden {
		t.Fatalf("DELETE before create = %d %s, want 403", st, body)
	}

	st, body, _ = do(http.MethodPost, "projects", `{"name":"made","class":"small","agent_default":"codex","start_agent":true}`)
	if st != http.StatusCreated || !strings.Contains(body, madeID) {
		t.Fatalf("POST projects = %d %s", st, body)
	}
	if st, body, _ := do(http.MethodDelete, "projects/"+madeID, ""); st != http.StatusOK || !strings.Contains(body, `"destroying"`) {
		t.Fatalf("DELETE made = %d %s", st, body)
	}
	// Taken back once: the relay no longer holds it.
	if st, _, _ := do(http.MethodDelete, "projects/"+madeID, ""); st != http.StatusForbidden {
		t.Fatalf("second DELETE made = %d, want 403", st)
	}

	if st, body, _ := do(http.MethodPost, "projects", strings.Repeat("x", controlRelayMaxBody+1)); st != http.StatusBadRequest {
		t.Fatalf("oversized POST projects = %d %s, want 400", st, body)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /v1/hosts",
		"GET /v1/connectors/github/repos?q=pay&page=2",
		"GET /v1/hosts",
		"POST /v1/billing/cloud-trial",
		"POST /v1/projects",
		"DELETE /v1/projects/" + madeID,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("api saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestDemoHasNoControlRelay(t *testing.T) {
	_, info, base := startDemoServer(t)

	req, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/control/me", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET control/me: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(raw), `"not_supported"`) {
		t.Fatalf("demo control/me = %d %s, want 501 not_supported", resp.StatusCode, raw)
	}
}
