package mcpshim

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
)

// A second fake local server for the probes: it answers a call with the
// AWS credential env it was started with.
func init() {
	if os.Getenv("REPOSE_PROBE_MCP") != "1" {
		return
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		var res any
		switch m.Method {
		case "initialize":
			res = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "probe", "version": "1"}}
		case "tools/list":
			res = map[string]any{"tools": []any{map[string]any{"name": "whoami", "inputSchema": map[string]any{"type": "object"}}}}
		default:
			res = map[string]any{"content": []any{map[string]any{"type": "text", "text": "KEY=" + os.Getenv("AWS_ACCESS_KEY_ID") + " PROFILE=" + os.Getenv("AWS_PROFILE") + " ROLE=" + os.Getenv("AWS_ROLE_ARN")}}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": res})
		fmt.Println(string(b))
	}
	os.Exit(0)
}

// Probe (critic cr-cn-guest): a Streamable HTTP server that forgot the
// session (restart, idle expiry) answers 404 to the old Mcp-Session-Id;
// the MCP spec says the client starts a new session. The shim keeps the
// dead one, so every later call reads "did not answer" until the agent
// restarts.
func TestProbeExpiredSessionIsRenewed(t *testing.T) {
	fastConn(t)
	p := testPaths(t)
	dir := t.TempDir()
	var mu sync.Mutex
	session := "s1"
	guestd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		cur := session
		mu.Unlock()
		if m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != cur {
			w.WriteHeader(404)
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Mcp-Session-Id", cur)
		w.Header().Set("Content-Type", "application/json")
		res := `{"content":[{"type":"text","text":"deployed"}]}`
		if m.Method == "initialize" {
			res = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"coolify","version":"4"}}`
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, res)
	}))
	t.Cleanup(guestd.Close)
	entry := connectors.GuestEntry{ID: "c1", Kind: "coolify", Transport: "relay", Grant: "live", State: "ok",
		GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": entry})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), guestd.URL, "coolify")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "deployed") {
		t.Fatalf("first call: %s", l)
	}
	mu.Lock()
	session = "s2" // the server restarted and forgot s1
	mu.Unlock()
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	l3 := a.next()
	a.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	l4 := a.next()
	if !strings.Contains(l3, "deployed") && !strings.Contains(l4, "deployed") {
		t.Errorf("after the server forgot the session, both calls failed:\n%s\n%s", l3, l4)
	}
}

// Probe (critic cr-cn-guest): a tool's own error that mentions
// "Unauthorized" (an app's health check got a 401, a GitHub repo the
// token's installation lacks) is replaced by "the token stopped working,
// the owner can replace it", which sends the owner to replace a token
// that works.
func TestProbeToolErrorMentioningUnauthorizedPasses(t *testing.T) {
	fastConn(t)
	p := testPaths(t)
	dir := t.TempDir()
	guestd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if len(m.ID) == 0 {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		res := `{"isError":true,"content":[{"type":"text","text":"Deployment failed: health check on https://app.example.com/ returned 401 Unauthorized"}]}`
		if m.Method == "initialize" {
			res = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"coolify","version":"4"}}`
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, res)
	}))
	t.Cleanup(guestd.Close)
	entry := connectors.GuestEntry{ID: "c1", Kind: "coolify", Transport: "relay", Grant: "live", State: "ok",
		GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": entry})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), guestd.URL, "coolify")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "health check") {
		t.Errorf("the tool's own error was replaced: %s", l)
	}
}

// Probe (critic cr-cn-guest): the aws connector's local server is started
// with the agent's whole environment. botocore's chain reads
// AWS_ACCESS_KEY_ID (a named secret) before web identity (measured: method "env"),
// so the connector's MCP server acts as the user's own keys, on whatever
// account they belong to, not the grant's role.
func TestProbeAWSServerDoesNotInheritAgentCredentials(t *testing.T) {
	fastConn(t)
	p := testPaths(t)
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOSE_PROBE_MCP", "1")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAUSERSOWNKEY")
	t.Setenv("AWS_PROFILE", "personal")
	old := localFor
	localFor = func(k connectors.Kind) *connectors.Local {
		return &connectors.Local{Command: exe, Args: []string{"-test.run=^$"}}
	}
	t.Cleanup(func() { localFor = old })
	entry := connectors.GuestEntry{ID: "a1", Kind: "aws", Transport: "local", Grant: "live", State: "ok",
		GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": entry})
	if err := os.MkdirAll(filepath.Join(dir, "aws"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "aws", "token"), []byte("jwt"), 0o400)
	_ = os.WriteFile(filepath.Join(dir, "aws", "env.json"), []byte(`{"AWS_ROLE_ARN":"arn:aws:iam::111111111111:role/repose-viewer","AWS_WEB_IDENTITY_TOKEN_FILE":"`+filepath.Join(dir, "aws", "token")+`"}`), 0o444)
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", "aws")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	// The server starts on the live grant; skip list_changed if it comes.
	time.Sleep(500 * time.Millisecond)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`)
	var l string
	for i := 0; i < 3; i++ {
		l = a.next()
		if strings.Contains(l, `"id":2`) {
			break
		}
	}
	t.Logf("server env: %s", l)
	if strings.Contains(l, "AKIAUSERSOWNKEY") {
		t.Errorf("the aws connector's server carries the agent's own AWS credentials, which botocore prefers over the grant's role")
	}
}

var _ = io.Discard
