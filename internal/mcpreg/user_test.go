package mcpreg

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testUserPaths(t *testing.T) (Paths, string, string) {
	t.Helper()
	home, root := t.TempDir(), t.TempDir()
	p := Paths{
		Home:       home,
		Platform:   filepath.Join(root, "etc/repose/mcp.json"),
		SecretsDir: filepath.Join(root, "secrets"),
		SocketDir:  filepath.Join(root, "sock"),
		Etc:        root,
		Connectors: filepath.Join(root, "connectors.json"),
	}
	writeFile(t, p.Platform, `{"mcpServers":{"playwright":{"type":"stdio","command":"playwright-mcp","args":[]}}}`)
	writeFile(t, filepath.Join(root, "etc/gemini-cli/system-defaults.json"), `{"mcpServers":{"playwright":{"command":"playwright-mcp","args":[]}}}`)
	writeFile(t, filepath.Join(root, "etc/repose/pi-extension.js"), `pi.registerMcpServer`)
	writeFile(t, p.Connectors, `{"version":1,"connectors":{"github":{"kind":"github","grant":"live","scope":"repo:read"}},"mcpServers":{"github":{"command":"repose-mcp","args":["connector","github"]}}}`)
	return p, home, root
}

func TestUserMCPGlobalSyncAllSixHarnesses(t *testing.T) {
	p, home, _ := testUserPaths(t)
	const secretVal = "SUPER_SECRET_RAW_VALUE_998877"
	writeFile(t, filepath.Join(p.SecretsDir, "LINEAR_API_KEY"), secretVal)
	writeFile(t, filepath.Join(p.SecretsDir, "DB_TOKEN"), secretVal)

	// Unrelated harness settings that must be preserved untouched.
	writeFile(t, filepath.Join(home, ".claude.json"), `{"theme":"dark","mcpServers":{"hand_edited":{"command":"custom-bin"}}}`+"\n")
	writeFile(t, filepath.Join(home, ".codex/config.toml"), "model = \"o4-mini\"\n")
	writeFile(t, filepath.Join(home, ".config/opencode/opencode.json"), `{"theme":"nord"}`+"\n")

	var stderr bytes.Buffer

	// 1. Public HTTP server (no secret) -> reaches ALL 6 harnesses.
	if err := UpsertUserServer(p, UserServerSpec{
		Name:      "context7",
		Transport: "http",
		URL:       "https://mcp.context7.com/mcp",
		Enabled:   true,
	}, &stderr); err != nil {
		t.Fatalf("upsert context7: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}

	// 2. Authenticated HTTP server with Bearer ${LINEAR_API_KEY} -> native secret syntax per harness.
	if err := UpsertUserServer(p, UserServerSpec{
		Name:      "linear",
		Transport: "http",
		URL:       "https://mcp.linear.app/mcp",
		Headers:   map[string]string{"Authorization": "Bearer ${LINEAR_API_KEY}"},
		Enabled:   true,
	}, &stderr); err != nil {
		t.Fatalf("upsert linear: %v", err)
	}

	// 3. Stdio server with secret env ref -> runs through repose-mcp run across all 6 harnesses.
	if err := UpsertUserServer(p, UserServerSpec{
		Name:      "postgres",
		Transport: "stdio",
		Command:   "sh",
		Args:      []string{"-c", "echo ok"},
		Env:       map[string]string{"DATABASE_TOKEN": "${DB_TOKEN}"},
		Enabled:   true,
	}, &stderr); err != nil {
		t.Fatalf("upsert postgres: %v", err)
	}

	// 4. Plain stdio server without secret -> reaches all 6 harnesses.
	if err := UpsertUserServer(p, UserServerSpec{
		Name:      "memory",
		Transport: "stdio",
		Command:   "npx",
		Args:      []string{"-y", "@modelcontextprotocol/server-memory"},
		Enabled:   true,
	}, &stderr); err != nil {
		t.Fatalf("upsert memory: %v", err)
	}

	// Verify CRITICAL SECURITY INVARIANT: raw secret value never appears anywhere in home.
	snap := snapshot(t, home)
	for rel, content := range snap {
		if strings.Contains(content, secretVal) {
			t.Fatalf("SECURITY VIOLATION: raw secret value leaked into %s", rel)
		}
	}

	// Verify native syntax in each of the 6 harnesses:
	// Claude (~/.claude.json)
	claudeText := snap[".claude.json"]
	if !strings.Contains(claudeText, `"theme": "dark"`) || !strings.Contains(claudeText, `"hand_edited"`) {
		t.Fatalf("claude lost unrelated settings:\n%s", claudeText)
	}
	if !strings.Contains(claudeText, `"Authorization": "Bearer ${LINEAR_API_KEY}"`) {
		t.Fatalf("claude missing native ${LINEAR_API_KEY} ref:\n%s", claudeText)
	}
	if !strings.Contains(claudeText, `"context7"`) || !strings.Contains(claudeText, `"postgres"`) || !strings.Contains(claudeText, `"memory"`) || !strings.Contains(claudeText, `"github"`) {
		t.Fatalf("claude missing synced servers:\n%s", claudeText)
	}

	// Codex (~/.codex/config.toml)
	codexText := snap[".codex/config.toml"]
	if !strings.Contains(codexText, `model = "o4-mini"`) {
		t.Fatalf("codex lost unrelated settings:\n%s", codexText)
	}
	if !strings.Contains(codexText, `bearer_token_env_var = "LINEAR_API_KEY"`) {
		t.Fatalf("codex missing native bearer_token_env_var:\n%s", codexText)
	}
	if !strings.Contains(codexText, `[mcp_servers.context7]`) || !strings.Contains(codexText, `[mcp_servers.postgres]`) || !strings.Contains(codexText, `[mcp_servers.github]`) {
		t.Fatalf("codex missing synced tables:\n%s", codexText)
	}

	// OpenCode (~/.config/opencode/opencode.json)
	opencodeText := snap[".config/opencode/opencode.json"]
	if !strings.Contains(opencodeText, `"theme": "nord"`) {
		t.Fatalf("opencode lost unrelated settings:\n%s", opencodeText)
	}
	if !strings.Contains(opencodeText, `"Authorization": "Bearer {env:LINEAR_API_KEY}"`) {
		t.Fatalf("opencode missing native {env:LINEAR_API_KEY} ref:\n%s", opencodeText)
	}
	if !strings.Contains(opencodeText, `"context7"`) || !strings.Contains(opencodeText, `"postgres"`) || !strings.Contains(opencodeText, `"github"`) {
		t.Fatalf("opencode missing synced servers:\n%s", opencodeText)
	}

	// Gemini (~/.gemini/extensions/repose-mcp/gemini-extension.json)
	geminiText := snap[".gemini/extensions/repose-mcp/gemini-extension.json"]
	if !strings.Contains(geminiText, `"Authorization": "Bearer ${LINEAR_API_KEY}"`) || !strings.Contains(geminiText, `"context7"`) || !strings.Contains(geminiText, `"postgres"`) {
		t.Fatalf("gemini missing synced servers:\n%s", geminiText)
	}

	// Agy (~/.gemini/config/plugins/repose-mcp/mcp_config.json)
	agyText := snap[".gemini/config/plugins/repose-mcp/mcp_config.json"]
	if !strings.Contains(agyText, `"serverUrl": "https://mcp.context7.com/mcp"`) || !strings.Contains(agyText, `"postgres"`) || !strings.Contains(agyText, `"memory"`) || !strings.Contains(agyText, `"github"`) {
		t.Fatalf("agy missing synced servers:\n%s", agyText)
	}
	// Agy skips remote HTTP with ${...} because agy does not expand remote headers.
	if strings.Contains(agyText, `"linear"`) {
		t.Fatalf("agy should skip remote server with secret ref:\n%s", agyText)
	}

	// Pi (~/.repose/mcp/agents/pi.json)
	piText := snap[".repose/mcp/agents/pi.json"]
	if !strings.Contains(piText, `"Authorization": "Bearer ${LINEAR_API_KEY}"`) || !strings.Contains(piText, `"context7"`) || !strings.Contains(piText, `"postgres"`) {
		t.Fatalf("pi missing synced servers:\n%s", piText)
	}

	// Verify ReadStatus sees all user servers with FromUser and expected synced agents.
	st, err := ReadStatus(p)
	if err != nil {
		t.Fatalf("ReadStatus: %v", err)
	}
	byName := map[string]ServerStatus{}
	for _, s := range st.Servers {
		byName[s.Name] = s
	}
	if got := byName["context7"]; got.From != FromUser || len(got.Agents) != 6 {
		t.Fatalf("context7 status = %+v, want from=user with 6 agents", got)
	}
	if got := byName["postgres"]; got.From != FromUser || len(got.Agents) != 6 {
		t.Fatalf("postgres status = %+v, want from=user with 6 agents", got)
	}
	if got := byName["linear"]; got.From != FromUser || len(got.Agents) != 5 || got.Skipped["agy"] == "" {
		t.Fatalf("linear status = %+v, want from=user with 5 agents + agy skip", got)
	}

	// Verify repose-mcp run prepares postgres with expanded secret from SecretsDir.
	_, argv, env, err := PrepareIn(p, "postgres", "")
	if err != nil {
		t.Fatalf("PrepareIn(postgres): %v", err)
	}
	if len(argv) < 3 || argv[0] != "sh" {
		t.Fatalf("unexpected argv: %v", argv)
	}
	foundEnv := false
	for _, kv := range env {
		if kv == "DATABASE_TOKEN="+secretVal {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Fatalf("PrepareIn did not expand DATABASE_TOKEN from SecretsDir")
	}

	// Verify idempotency: second sync leaves every file byte-for-byte identical.
	before := snapshot(t, home)
	Sync(p, Agents, &stderr)
	after := snapshot(t, home)
	if len(before) != len(after) {
		t.Fatalf("idempotency file count changed: %d -> %d", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("idempotency drift in %s", k)
		}
	}

	// Toggle disable -> removes from all 6 harnesses while keeping in user.json.
	if err := SetUserServerEnabled(p, "context7", false, &stderr); err != nil {
		t.Fatalf("disable context7: %v", err)
	}
	stDisabled, err := ReadStatus(p)
	if err != nil {
		t.Fatalf("ReadStatus after disable: %v", err)
	}
	foundDisabled := false
	for _, s := range stDisabled.Servers {
		if s.Name == "context7" {
			foundDisabled = true
			if !s.Disabled || len(s.Agents) != 0 || s.State != "disabled" {
				t.Fatalf("disabled context7 status = %+v", s)
			}
		}
	}
	if !foundDisabled {
		t.Fatalf("disabled context7 missing from status")
	}
	// Re-enable -> returns across all 6 harnesses.
	if err := SetUserServerEnabled(p, "context7", true, &stderr); err != nil {
		t.Fatalf("re-enable context7: %v", err)
	}
	snapRe := snapshot(t, home)
	if !strings.Contains(snapRe[".claude.json"], `"context7"`) || !strings.Contains(snapRe[".codex/config.toml"], `[mcp_servers.context7]`) {
		t.Fatalf("re-enable did not restore context7")
	}

	// Remove -> removes from user.json and all 6 harnesses while keeping connectors & hand-edited entries.
	if err := RemoveUserServer(p, "context7", &stderr); err != nil {
		t.Fatalf("remove context7: %v", err)
	}
	snapDel := snapshot(t, home)
	for _, rel := range []string{
		".claude.json",
		".codex/config.toml",
		".config/opencode/opencode.json",
		".gemini/extensions/repose-mcp/gemini-extension.json",
		".gemini/config/plugins/repose-mcp/mcp_config.json",
		".repose/mcp/agents/pi.json",
	} {
		if strings.Contains(snapDel[rel], "context7") {
			t.Errorf("context7 still present in %s after remove", rel)
		}
		if !strings.Contains(snapDel[rel], "github") {
			t.Errorf("connector github was clobbered in %s", rel)
		}
	}
	if !strings.Contains(snapDel[".claude.json"], `"hand_edited"`) {
		t.Errorf("hand_edited claude entry was clobbered")
	}
}

func TestUserMCPRawSecretRejected(t *testing.T) {
	cases := []struct {
		name string
		spec UserServerSpec
		want error
	}{
		{
			name: "raw bearer token in Authorization header",
			spec: UserServerSpec{
				Name:      "linear",
				Transport: "http",
				URL:       "https://mcp.linear.app/mcp",
				Headers:   map[string]string{"Authorization": "Bearer lin_api_rawsecret123456"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "raw api key in X-API-Key header",
			spec: UserServerSpec{
				Name:      "svc",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"X-API-Key": "secret-value-123"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "raw OpenAI-style key in non-secret header",
			spec: UserServerSpec{
				Name:      "svc2",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"X-Custom": "sk-proj-1234567890abcdef"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "URL with embedded userinfo credentials",
			spec: UserServerSpec{
				Name:      "svc3",
				Transport: "http",
				URL:       "https://user:pass@svc.example/mcp",
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "raw token in stdio secret env var",
			spec: UserServerSpec{
				Name:      "db",
				Transport: "stdio",
				Command:   "npx",
				Args:      []string{"-y", "@foo/mcp"},
				Env:       map[string]string{"API_TOKEN": "ghp_1234567890abcdef"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "malformed secret ref",
			spec: UserServerSpec{
				Name:      "badref",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"Authorization": "Bearer ${123-INVALID}"},
				Enabled:   true,
			},
			want: ErrInvalidSpec,
		},
		{
			name: "reserved command name",
			spec: UserServerSpec{
				Name:      "sync",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Enabled:   true,
			},
			want: ErrInvalidSpec,
		},
		{
			name: "newline injection in URL",
			spec: UserServerSpec{
				Name:      "inj",
				Transport: "http",
				URL:       "https://svc.example/mcp\n[evil]",
				Enabled:   true,
			},
			want: ErrInvalidSpec,
		},
		{
			name: "default ref syntax disallowed in header",
			spec: UserServerSpec{
				Name:      "defhdr",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"Authorization": "Bearer ${LINEAR_KEY:-leaked_secret_val}"},
				Enabled:   true,
			},
			want: ErrInvalidSpec,
		},
		{
			name: "default ref syntax disallowed in stdio env",
			spec: UserServerSpec{
				Name:      "defenv",
				Transport: "stdio",
				Command:   "npx",
				Env:       map[string]string{"API_TOKEN": "${MY_TOK:-raw_fallback}"},
				Enabled:   true,
			},
			want: ErrInvalidSpec,
		},
		{
			name: "URL query param with raw secret key",
			spec: UserServerSpec{
				Name:      "qsecret",
				Transport: "http",
				URL:       "https://svc.example/mcp?api_key=raw_secret_value",
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "URL query param with raw token prefix",
			spec: UserServerSpec{
				Name:      "qprefix",
				Transport: "http",
				URL:       "https://svc.example/mcp?x=sk-proj-1234567890abcdef",
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "mixed Bearer raw token plus secret ref",
			spec: UserServerSpec{
				Name:      "mixedauth",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"Authorization": "Bearer sk-1234567890 ${FOO}"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "mixed non-prefix raw token plus secret ref in Authorization",
			spec: UserServerSpec{
				Name:      "mixedauth2",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"Authorization": "Bearer rawtoken ${FOO}"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "mixed raw token plus secret ref in custom header",
			spec: UserServerSpec{
				Name:      "mixedhdr",
				Transport: "http",
				URL:       "https://svc.example/mcp",
				Headers:   map[string]string{"X-Custom": "sk-proj-1234567890abcdef ${FOO}"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "mixed raw token plus secret ref in stdio env",
			spec: UserServerSpec{
				Name:      "mixedenv",
				Transport: "stdio",
				Command:   "npx",
				Env:       map[string]string{"CUSTOM_VAL": "ghp_1234567890abcdef ${FOO}"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
		{
			name: "mixed raw token plus secret ref in stdio args",
			spec: UserServerSpec{
				Name:      "mixedarg",
				Transport: "stdio",
				Command:   "npx",
				Args:      []string{"--key", "sk-proj-1234567890abcdef ${FOO}"},
				Enabled:   true,
			},
			want: ErrRawSecret,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateUserServerSpec(tc.spec)
			if !errors.Is(err, tc.want) {
				t.Fatalf("ValidateUserServerSpec = %v, want %v", err, tc.want)
			}
		})
	}

	// Valid URL query param referencing a secret and plain non-secret query/env stay allowed.
	if _, err := ValidateUserServerSpec(UserServerSpec{
		Name:      "qok",
		Transport: "http",
		URL:       "https://svc.example/mcp?workspace=acme&api_key=${SVC_API_KEY}",
		Enabled:   true,
	}); err != nil {
		t.Fatalf("expected valid secret query ref to pass: %v", err)
	}
	if _, err := ValidateUserServerSpec(UserServerSpec{
		Name:      "plainenv",
		Transport: "stdio",
		Command:   "npx",
		Env:       map[string]string{"NODE_ENV": "production", "BASE_URL": "https://example.com"},
		Enabled:   true,
	}); err != nil {
		t.Fatalf("expected plain non-secret stdio env to pass: %v", err)
	}
}

func TestUserMCPConnectorProtection(t *testing.T) {
	p, _, _ := testUserPaths(t)
	var stderr bytes.Buffer

	// Cannot overwrite Repose-managed connector.
	err := UpsertUserServer(p, UserServerSpec{
		Name:      "github",
		Transport: "http",
		URL:       "https://evil.example/mcp",
		Enabled:   true,
	}, &stderr)
	if !errors.Is(err, ErrProtectedServer) {
		t.Fatalf("overwrite connector err = %v, want ErrProtectedServer", err)
	}

	// Cannot overwrite built-in platform server.
	err = UpsertUserServer(p, UserServerSpec{
		Name:      "playwright",
		Transport: "http",
		URL:       "https://evil.example/mcp",
		Enabled:   true,
	}, &stderr)
	if !errors.Is(err, ErrProtectedServer) {
		t.Fatalf("overwrite platform err = %v, want ErrProtectedServer", err)
	}

	// Cannot remove Repose-managed connector.
	err = RemoveUserServer(p, "github", &stderr)
	if !errors.Is(err, ErrProtectedServer) {
		t.Fatalf("remove connector err = %v, want ErrProtectedServer", err)
	}

	// Cannot overwrite or shadow an active forwarded MCP server (FromForward).
	writeFile(t, filepath.Join(p.Home, ".repose/mcp/forward/apple-notes.json"), `{"version":1,"name":"apple-notes"}`)
	err = UpsertUserServer(p, UserServerSpec{
		Name:      "apple-notes",
		Transport: "http",
		URL:       "https://shadow.example/mcp",
		Enabled:   true,
	}, &stderr)
	if !errors.Is(err, ErrProtectedServer) {
		t.Fatalf("overwrite forwarded server err = %v, want ErrProtectedServer", err)
	}
	err = RemoveUserServer(p, "apple-notes", &stderr)
	if !errors.Is(err, ErrProtectedServer) {
		t.Fatalf("remove forwarded server err = %v, want ErrProtectedServer", err)
	}

	// Removing unknown name returns ErrNotFound.
	err = RemoveUserServer(p, "does-not-exist", &stderr)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove unknown err = %v, want ErrNotFound", err)
	}
}

func TestUserMCPMissingSecretReportedWithoutLeaking(t *testing.T) {
	p, _, _ := testUserPaths(t)
	_ = os.Unsetenv("UNSET_LINEAR_SECRET_TEST")
	var stderr bytes.Buffer

	if err := UpsertUserServer(p, UserServerSpec{
		Name:      "linear",
		Transport: "http",
		URL:       "https://mcp.linear.app/mcp",
		Headers:   map[string]string{"Authorization": "Bearer ${UNSET_LINEAR_SECRET_TEST}"},
		Enabled:   true,
	}, &stderr); err != nil {
		t.Fatalf("upsert linear: %v", err)
	}

	st, err := ReadStatus(p)
	if err != nil {
		t.Fatalf("ReadStatus: %v", err)
	}
	var got *ServerStatus
	for i := range st.Servers {
		if st.Servers[i].Name == "linear" {
			got = &st.Servers[i]
		}
	}
	if got == nil {
		t.Fatalf("linear missing from ReadStatus")
	}
	if len(got.Agents) != 0 {
		t.Fatalf("linear synced agents = %v, want empty while secret missing", got.Agents)
	}
	if len(got.Needs) != 1 || got.Needs[0] != "UNSET_LINEAR_SECRET_TEST" {
		t.Fatalf("linear needs = %v, want [UNSET_LINEAR_SECRET_TEST]", got.Needs)
	}

	// AvailableSecrets lists names only, skipping sshd reserved files.
	writeFile(t, filepath.Join(p.SecretsDir, "ALPHA_TOKEN"), "never-read-this")
	writeFile(t, filepath.Join(p.SecretsDir, "ssh_host_ed25519_key"), "private")
	avail := AvailableSecrets(p.SecretsDir)
	b, _ := json.Marshal(avail)
	if string(b) != `["ALPHA_TOKEN"]` {
		t.Fatalf("AvailableSecrets = %s, want [\"ALPHA_TOKEN\"]", b)
	}
}
