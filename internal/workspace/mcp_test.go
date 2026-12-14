package workspace

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/mcpreg"
)

func newTestMCPServer(t *testing.T) (*Server, string, mcpreg.Paths) {
	t.Helper()
	home := t.TempDir()
	root := t.TempDir()
	repo := t.TempDir()

	paths := mcpreg.Paths{
		Home:       home,
		Platform:   filepath.Join(root, "etc/repose/mcp.json"),
		SecretsDir: filepath.Join(root, "secrets"),
		SocketDir:  filepath.Join(root, "sock"),
		Etc:        root,
		Connectors: filepath.Join(root, "connectors.json"),
	}
	mustWrite := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(paths.Platform, `{"mcpServers":{"playwright":{"type":"stdio","command":"playwright-mcp","args":[]}}}`)
	mustWrite(filepath.Join(root, "etc/gemini-cli/system-defaults.json"), `{"mcpServers":{"playwright":{"command":"playwright-mcp","args":[]}}}`)
	mustWrite(filepath.Join(root, "etc/repose/pi-extension.js"), `pi.registerMcpServer`)
	mustWrite(paths.Connectors, `{"version":1,"connectors":{"github":{"kind":"github","grant":"live","scope":"repo:read"}},"mcpServers":{"github":{"command":"repose-mcp","args":["connector","github"]}}}`)
	mustWrite(filepath.Join(paths.SecretsDir, "LINEAR_API_KEY"), "TOP_SECRET_RAW_TOKEN_VALUE_12345")
	mustWrite(filepath.Join(paths.SecretsDir, "DB_TOKEN"), "TOP_SECRET_DB_VALUE_67890")

	var syncErr bytes.Buffer
	mcpreg.Sync(paths, mcpreg.Agents, &syncErr)
	if syncErr.Len() > 0 {
		t.Fatalf("initial sync stderr: %s", syncErr.String())
	}

	srv := NewServer(Config{
		HomeDir:  home,
		RepoRoot: repo,
		Demo:     false,
		Mode:     "local",
	})
	srv.mcpPathsOverride = &paths
	t.Cleanup(srv.Close)
	return srv, srv.fleet.LocalSlug(), paths
}

func TestMCPRoutesLifecycleAndSecurity(t *testing.T) {
	srv, slug, paths := newTestMCPServer(t)

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Unknown machine -> 404
	if rec := doJSON(http.MethodGet, "/api/v1/machines/does-not-exist/mcps", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET unknown machine = %d, want 404", rec.Code)
	}

	// 2. Initial GET lists connectors + platform + available_secrets without leaking values.
	rec := doJSON(http.MethodGet, "/api/v1/machines/"+slug+"/mcps", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET mcps = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "TOP_SECRET_") {
		t.Fatalf("SECURITY VIOLATION: raw secret value leaked in GET response: %s", rec.Body.String())
	}
	var list MCPListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.AvailableSecrets) != 2 || list.AvailableSecrets[0] != "DB_TOKEN" || list.AvailableSecrets[1] != "LINEAR_API_KEY" {
		t.Fatalf("available_secrets = %v", list.AvailableSecrets)
	}
	foundGitHub := false
	for _, item := range list.Servers {
		if item.Name == "github" && item.Source == "connector" && item.Managed && !item.Editable {
			foundGitHub = true
		}
	}
	if !foundGitHub {
		t.Fatalf("expected managed connector github in %+v", list.Servers)
	}

	// 3. POST rejects raw secrets with 400 raw_secret_rejected.
	rec = doJSON(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", map[string]any{
		"name":      "badlinear",
		"transport": "http",
		"url":       "https://mcp.linear.app/mcp",
		"headers":   map[string]string{"Authorization": "Bearer raw-leaked-token"},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "raw_secret_rejected") {
		t.Fatalf("POST raw secret = %d %s, want 400 raw_secret_rejected", rec.Code, rec.Body.String())
	}

	// 4. POST refuses overwriting Repose-managed connector with 409.
	rec = doJSON(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", map[string]any{
		"name":      "github",
		"transport": "http",
		"url":       "https://evil.example/mcp",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST overwrite connector = %d %s, want 409", rec.Code, rec.Body.String())
	}

	// 5. POST valid remote HTTP server with Bearer ${LINEAR_API_KEY} -> syncs immediately.
	rec = doJSON(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", map[string]any{
		"name":      "linear",
		"transport": "http",
		"url":       "https://mcp.linear.app/mcp",
		"headers":   map[string]string{"Authorization": "Bearer ${LINEAR_API_KEY}"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST linear = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "TOP_SECRET_") {
		t.Fatalf("SECURITY VIOLATION: raw secret value leaked in POST response")
	}
	var mut MCPMutationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &mut); err != nil {
		t.Fatal(err)
	}
	if !mut.OK || mut.Server == nil || mut.Server.Name != "linear" || mut.Server.Source != "user" || !mut.Server.Editable || mut.Server.Status != "ready" {
		t.Fatalf("unexpected POST linear response: %+v", mut)
	}
	if len(mut.Server.Agents) != 5 {
		t.Fatalf("linear synced agents = %v, want 5 (agy skips remote secrets)", mut.Server.Agents)
	}

	// Verify Codex TOML and OpenCode JSON received native secret refs.
	codexRaw, err := os.ReadFile(filepath.Join(paths.Home, ".codex/config.toml"))
	if err != nil || !strings.Contains(string(codexRaw), `bearer_token_env_var = "LINEAR_API_KEY"`) {
		t.Fatalf("codex config missing bearer_token_env_var: %v\n%s", err, codexRaw)
	}
	opencodeRaw, err := os.ReadFile(filepath.Join(paths.Home, ".config/opencode/opencode.json"))
	if err != nil || !strings.Contains(string(opencodeRaw), `"Bearer {env:LINEAR_API_KEY}"`) {
		t.Fatalf("opencode config missing {env:LINEAR_API_KEY}: %v\n%s", err, opencodeRaw)
	}

	// 6. POST valid stdio server -> syncs across all 6 harnesses.
	rec = doJSON(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", map[string]any{
		"name":      "postgres",
		"transport": "stdio",
		"command":   "sh",
		"args":      []string{"-c", "echo ok"},
		"env":       map[string]string{"DB_TOKEN": "${DB_TOKEN}"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST postgres = %d: %s", rec.Code, rec.Body.String())
	}
	var mutStdio MCPMutationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &mutStdio); err != nil {
		t.Fatal(err)
	}
	if mutStdio.Server == nil || len(mutStdio.Server.Agents) != 6 {
		t.Fatalf("postgres synced agents = %+v, want 6", mutStdio.Server)
	}

	// 7. POST disable (enabled: false) removes from harnesses and marks disabled.
	rec = doJSON(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", map[string]any{
		"name":      "postgres",
		"transport": "stdio",
		"command":   "sh",
		"args":      []string{"-c", "echo ok"},
		"env":       map[string]string{"DB_TOKEN": "${DB_TOKEN}"},
		"enabled":   false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST disable postgres = %d: %s", rec.Code, rec.Body.String())
	}
	var mutDis MCPMutationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &mutDis); err != nil {
		t.Fatal(err)
	}
	if mutDis.Server == nil || mutDis.Server.Enabled || mutDis.Server.Status != "disabled" || len(mutDis.Server.Agents) != 0 {
		t.Fatalf("disabled postgres = %+v", mutDis.Server)
	}

	// 8. DELETE refuses removing Repose-managed connector with 403.
	rec = doJSON(http.MethodDelete, "/api/v1/machines/"+slug+"/mcps/github", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE connector github = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 9. DELETE unknown server returns 404.
	rec = doJSON(http.MethodDelete, "/api/v1/machines/"+slug+"/mcps/missing-srv", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE unknown = %d %s, want 404", rec.Code, rec.Body.String())
	}

	// 10. DELETE user server removes it across all harnesses while keeping github connector.
	rec = doJSON(http.MethodDelete, "/api/v1/machines/"+slug+"/mcps/linear", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE linear = %d: %s", rec.Code, rec.Body.String())
	}
	codexAfter, _ := os.ReadFile(filepath.Join(paths.Home, ".codex/config.toml"))
	if strings.Contains(string(codexAfter), "linear") {
		t.Fatalf("linear remained in codex config after delete:\n%s", codexAfter)
	}
	if !strings.Contains(string(codexAfter), "github") {
		t.Fatalf("connector github was lost from codex config:\n%s", codexAfter)
	}
}

func TestMCPRoutesDecodeErrorsMultiCheckoutAndForwardCollision(t *testing.T) {
	srv, slug, paths := newTestMCPServer(t)

	// 1. Malformed JSON returns 400 (never 200 OK with empty body).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", strings.NewReader("{bad json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid json") {
		t.Fatalf("POST malformed JSON = %d %q, want 400 invalid json", rec.Code, rec.Body.String())
	}

	// 2. Oversized >32 KiB body returns 413 payload_too_large.
	huge := `{"name":"big","transport":"stdio","command":"sh","args":["` + strings.Repeat("a", 34<<10) + `"]}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", strings.NewReader(huge))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "payload_too_large") {
		t.Fatalf("POST oversized body = %d %q, want 413 payload_too_large", rec.Code, rec.Body.String())
	}

	// 3. Active forwarded MCP cannot be shadowed via POST (409) or deleted (403).
	fwdFile := filepath.Join(paths.Home, ".repose/mcp/forward/apple-notes.json")
	if err := os.MkdirAll(filepath.Dir(fwdFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fwdFile, []byte(`{"version":1,"name":"apple-notes"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+slug+"/mcps", strings.NewReader(`{"name":"apple-notes","transport":"http","url":"https://example.com/mcp"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "protected_server") {
		t.Fatalf("POST colliding with forward = %d %q, want 409 protected_server", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/machines/"+slug+"/mcps/apple-notes", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE colliding with forward = %d %q, want 403", rec.Code, rec.Body.String())
	}

	// 4. Multi-checkout `.mcp.json` entries sharing a server name return distinct checkout paths.
	appA := filepath.Join(paths.Home, "app-a")
	appB := filepath.Join(paths.Home, "app-b")
	for _, dir := range []string{appA, appB} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(`{"mcpServers":{"shared-db":{"command":"sqlite-mcp"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(paths.Home, ".repose/checkout"), []byte("app-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.Home, ".repose/checkouts"), []byte("app-b\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+slug+"/mcps", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET multi-checkout mcps = %d %q", rec.Code, rec.Body.String())
	}
	var list MCPListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	checkouts := []string{}
	for _, item := range list.Servers {
		if item.Name == "shared-db" && item.Source == "project" {
			checkouts = append(checkouts, item.Checkout)
		}
	}
	if len(checkouts) != 2 || checkouts[0] == "" || checkouts[1] == "" || checkouts[0] == checkouts[1] {
		t.Fatalf("expected 2 distinct checkout paths for shared-db, got %v", checkouts)
	}
}
