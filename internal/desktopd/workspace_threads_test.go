package desktopd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func desktopReq(t *testing.T, method, url, token, body string) (*http.Response, []byte) {
	t.Helper()
	var br io.Reader
	if body != "" {
		br = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, br)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, raw
}

// The thread index (I-2609) in cloud mode goes to the control-plane API with
// the login's bearer: the read to /me/workspace-threads, the save to the
// project's own route with the body as it was sent, and the API's refusal
// comes back as it is.
func TestCloudWorkspaceThreadsProxy(t *testing.T) {
	var (
		mu      sync.Mutex
		gotPath []string
		gotBody string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.URL.Path, "workspace-threads") {
			_, _ = w.Write([]byte(`{"projects":[],"questions":[]}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-cloud-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"bad token"}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = append(gotPath, r.Method+" "+r.URL.Path)
		gotBody = string(raw)
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me/workspace-threads":
			_, _ = w.Write([]byte(`{"projects":[{"project_id":"p1","slug":"box","updated_at":"2026-12-20T10:00:00Z","threads":[]}]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/projects/box/workspace-threads":
			_, _ = w.Write([]byte(`{"project_id":"p1","slug":"box","updated_at":"2026-12-20T10:00:00Z","threads":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"project not found"}}`))
		}
	}))
	defer ts.Close()

	_, _, info, base := startCloudTestServer(t, ts.URL+"/v1")

	resp, raw := desktopReq(t, http.MethodGet, base+"/desktop/v1/workspace-threads", info.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"slug":"box"`) {
		t.Fatalf("list: %d %s", resp.StatusCode, raw)
	}
	body := `{"threads":[{"id":"thr-1","title":"One","agent":"claude","updated_at":"2026-12-20T10:00:00Z"}]}`
	resp, raw = desktopReq(t, http.MethodPut, base+"/desktop/v1/machines/box/workspace-threads", info.Token, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", resp.StatusCode, raw)
	}
	mu.Lock()
	sent, paths := gotBody, strings.Join(gotPath, ", ")
	mu.Unlock()
	if sent != body {
		t.Fatalf("save body changed on the way: %s", sent)
	}
	if paths != "GET /v1/me/workspace-threads, PUT /v1/projects/box/workspace-threads" {
		t.Fatalf("upstream calls: %s", paths)
	}
	resp, raw = desktopReq(t, http.MethodPut, base+"/desktop/v1/machines/gone/workspace-threads", info.Token, body)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), `"code":"not_found"`) {
		t.Fatalf("unknown machine: %d %s", resp.StatusCode, raw)
	}
}

// The demo backend keeps a saved index per machine and lists it back; the
// same list again keeps its time.
func TestDemoWorkspaceThreads(t *testing.T) {
	_, info, base := startDemoServer(t)

	resp, raw := desktopReq(t, http.MethodGet, base+"/desktop/v1/workspace-threads", info.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"projects":[]`) {
		t.Fatalf("empty list: %d %s", resp.StatusCode, raw)
	}
	body := `{"threads":[{"id":"thr-1","title":"One","agent":"claude","updated_at":"2026-12-20T10:00:00Z"}]}`
	resp, raw = desktopReq(t, http.MethodPut, base+"/desktop/v1/machines/demo-box/workspace-threads", info.Token, body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"slug":"demo-box"`) {
		t.Fatalf("save: %d %s", resp.StatusCode, raw)
	}
	resp, raw = desktopReq(t, http.MethodGet, base+"/desktop/v1/workspace-threads", info.Token, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"id":"thr-1"`) {
		t.Fatalf("list after save: %d %s", resp.StatusCode, raw)
	}
	resp, raw = desktopReq(t, http.MethodPut, base+"/desktop/v1/machines/demo-box/workspace-threads", info.Token, `{}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing threads: %d %s", resp.StatusCode, raw)
	}
}
