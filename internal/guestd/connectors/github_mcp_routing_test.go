package connectors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
)

func TestDirectGitHubMCPRoutesByOrgAndSession(t *testing.T) {
	var seenAuth, seenSess []string
	var initCount int
	var expireNext bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var rpc struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &rpc)
		auth := r.Header.Get("Authorization")
		sess := r.Header.Get("Mcp-Session-Id")
		if rpc.Method == "initialize" {
			initCount++
			if auth == "Bearer tok-heracraft" {
				w.Header().Set("Mcp-Session-Id", fmt.Sprintf("sess-heracraft-%d", initCount))
			} else {
				w.Header().Set("Mcp-Session-Id", "sess-teksafari")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
			return
		}
		if rpc.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if expireNext && auth == "Bearer tok-heracraft" {
			expireNext = false
			http.Error(w, "session expired", http.StatusNotFound)
			return
		}
		seenAuth = append(seenAuth, auth)
		seenSess = append(seenSess, sess)
		// Enforce session matches token, just like a stateful MCP server.
		if auth == "Bearer tok-heracraft" && sess != fmt.Sprintf("sess-heracraft-%d", initCount) {
			http.Error(w, "wrong session", http.StatusNotFound)
			return
		}
		if auth == "Bearer tok-teksafari" && sess != "sess-teksafari" {
			http.Error(w, "wrong session", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"ok":true}}`))
	}))
	defer upstream.Close()

	h, _ := newTestHandler(t)
	cdir := filepath.Join(h.Dir(), "github")
	if err := os.MkdirAll(cdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, connectors.TokenFile), []byte("tok-teksafari\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, connectors.GitHubRepoTokensFile), []byte(`{"teksafari/izma":"tok-teksafari","heracraft/repose-internal":"tok-heracraft"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	e := Entry{
		ID:           "c-gh",
		Name:         "github",
		Kind:         string(connectors.KindGitHub),
		DirectOrigin: upstream.URL,
		DirectHeader: "Authorization",
		DirectFormat: "Bearer %s",
	}

	call := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9228/github/mcp", bytes.NewReader([]byte(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Session-Id", "sess-teksafari")
		w := httptest.NewRecorder()
		h.direct(w, req, e, "/mcp")
		return w
	}

	// 1. Primary org call uses tok-teksafari + primary session.
	w1 := call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_file_contents","arguments":{"owner":"teKsafari","repo":"izma"}}}`)
	if w1.Code != http.StatusOK {
		t.Fatalf("primary org status = %d: %s", w1.Code, w1.Body.String())
	}
	// 2. Secondary org call lazily initializes sess-heracraft-1 and routes with tok-heracraft.
	w2 := call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_file_contents","arguments":{"owner":"Heracraft","repo":"repose-internal"}}}`)
	if w2.Code != http.StatusOK {
		t.Fatalf("secondary org status = %d: %s", w2.Code, w2.Body.String())
	}
	if w2.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("secondary response leaked Mcp-Session-Id: %q", w2.Header().Get("Mcp-Session-Id"))
	}
	// 3. Second call to Heracraft (org-only arg) reuses cached sess-heracraft-1 (no second init).
	w3 := call(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_org_repos","arguments":{"org":"Heracraft"}}}`)
	if w3.Code != http.StatusOK {
		t.Fatalf("org-only secondary status = %d: %s", w3.Code, w3.Body.String())
	}
	if initCount != 1 {
		t.Fatalf("initCount = %d, want 1 (cached secondary session)", initCount)
	}
	// 4. Expired secondary session triggers re-init and transparent retry.
	expireNext = true
	w4 := call(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_file_contents","arguments":{"repository":"Heracraft/repose-internal"}}}`)
	if w4.Code != http.StatusOK {
		t.Fatalf("re-init secondary status = %d: %s", w4.Code, w4.Body.String())
	}
	if initCount != 2 {
		t.Fatalf("initCount = %d, want 2 after expiry retry", initCount)
	}
	if len(seenAuth) != 4 || seenAuth[0] != "Bearer tok-teksafari" || seenAuth[1] != "Bearer tok-heracraft" || seenAuth[2] != "Bearer tok-heracraft" || seenAuth[3] != "Bearer tok-heracraft" {
		t.Fatalf("seenAuth = %v", seenAuth)
	}
	if seenSess[0] != "sess-teksafari" || seenSess[1] != "sess-heracraft-1" || seenSess[2] != "sess-heracraft-1" || seenSess[3] != "sess-heracraft-2" {
		t.Fatalf("seenSess = %v", seenSess)
	}
}
