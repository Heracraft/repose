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
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/mcpreg"
)

// The fake local server: this test binary, run with REPOSE_FAKE_MCP=1,
// speaks MCP on stdio with one tool, "search". A call with
// {"fail": true} answers botocore's credential error as an isError.
// With REPOSE_FAKE_STS naming a file that says "denied", it acts as
// mcp-proxy-for-aws 1.8.0 when STS refuses the role (ENG-334): at start
// it logs the refusal and answers initialize with a bare error; at a call
// it logs it and answers nothing again.
func init() {
	if os.Getenv("REPOSE_FAKE_MCP") != "1" {
		return
	}
	denied := func() bool {
		b, _ := os.ReadFile(os.Getenv("REPOSE_FAKE_STS"))
		return strings.TrimSpace(string(b)) == "denied"
	}
	const stsLog = "botocore.exceptions.ClientError: An error occurred (AccessDenied) when calling the AssumeRoleWithWebIdentity operation: Not authorized to perform sts:AssumeRoleWithWebIdentity"
	wedged := false
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		if wedged {
			continue
		}
		if denied() && (m.Method == "initialize" || m.Method == "tools/call") {
			fmt.Fprintln(os.Stderr, "WARNING | botocore.credentials | Refreshing temporary credentials failed during mandatory refresh period.")
			fmt.Fprintln(os.Stderr, stsLog)
			if m.Method == "tools/call" {
				wedged = true
				continue
			}
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32602, "message": "Invalid request parameters", "data": ""}})
			fmt.Println(string(b))
			continue
		}
		var res any
		switch m.Method {
		case "initialize":
			res = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake-local", "version": "1"}}
		case "tools/list":
			res = map[string]any{"tools": []any{map[string]any{"name": "search", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			if say, ok := m.Params.Arguments["say"].(string); ok {
				res = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": say}}}
			} else if m.Params.Arguments["fail"] == true {
				res = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "botocore.exceptions.NoCredentialsError: Unable to locate credentials"}}}
			} else if m.Params.Arguments["tool_error"] == true {
				res = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "dashboard Fleet not found"}}}
			} else {
				res = map[string]any{"content": []any{map[string]any{"type": "text", "text": "found Fleet; GRAFANA_URL=" + os.Getenv("GRAFANA_URL") + " ROLE=" + os.Getenv("AWS_ROLE_ARN")}}}
			}
		default:
			res = map[string]any{}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": res})
		fmt.Println(string(b))
	}
	os.Exit(0)
}

// connAgent is an agent's end of the shim's stdio.
type connAgent struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	done  chan int
}

func startConnShim(t *testing.T, p mcpreg.Paths, file, base, name string) *connAgent {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	a := &connAgent{t: t, in: inW, lines: make(chan string, 64), done: make(chan int, 1)}
	go func() {
		a.done <- serveConnector(p, file, base, name, inR, outW, io.Discard)
		_ = outW.Close()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			a.lines <- sc.Text()
		}
		close(a.lines)
	}()
	t.Cleanup(func() { _ = inW.Close(); <-a.done })
	return a
}

func (a *connAgent) send(s string) {
	a.t.Helper()
	a.t.Logf(">> %s", s)
	if _, err := io.WriteString(a.in, s+"\n"); err != nil {
		a.t.Fatal(err)
	}
}

// next is the next line from the shim, within 5 s.
func (a *connAgent) next() string {
	a.t.Helper()
	select {
	case l := <-a.lines:
		a.t.Logf("<< %s", trunc(l))
		return l
	case <-time.After(10 * time.Second):
		a.t.Fatal("the shim said nothing for 10 s")
	}
	return ""
}

func trunc(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

func connFile(t *testing.T, dir string, entries map[string]connectors.GuestEntry) {
	t.Helper()
	gf := connectors.GuestFile{Version: 1, MCPServers: map[string]map[string]any{}, Connectors: entries}
	for n := range entries {
		gf.MCPServers[n] = connectors.ShimServer(n)
	}
	b, _ := json.Marshal(gf)
	tmp := filepath.Join(dir, ".mcp.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "mcp.json")); err != nil {
		t.Fatal(err)
	}
}

func fastConn(t *testing.T) {
	old := connPoll.get()
	connPoll.set(20 * time.Millisecond)
	t.Cleanup(func() { connPoll.set(old) })
}

const initLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`

// TestConnectorShimRemote (F2): with no grant, initialize and tools/list
// answer from the delivery's cache and tools/call answers no_grant with
// nothing sent; a grant arriving mid-session lets the next call through to
// guestd's /NAME/mcp with no restart; guestd's own refusal reads as its
// text; a grant that ends answers grant_ended.
func TestConnectorShimRemote(t *testing.T) {
	fastConn(t)
	p := testPaths(t)
	dir := t.TempDir()
	var hits atomic.Int64
	var mu sync.Mutex
	broken := false
	guestd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/coolify/mcp" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		b := broken
		mu.Unlock()
		if b {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"error":"connector_broken","message":"`+connectors.Message("connector_broken", "coolify", "")+`"}`)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if len(m.ID) == 0 {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-1")
		var res string
		switch m.Method {
		case "initialize":
			res = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"coolify","version":"4"}}`
		case "tools/call":
			if r.Header.Get("Mcp-Session-Id") != "sess-1" {
				w.WriteHeader(400)
				return
			}
			// A streamed answer, as Streamable HTTP allows.
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"deployed\"}]}}\n\n", m.ID)
			return
		default:
			res = `{}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, res)
	}))
	t.Cleanup(guestd.Close)
	cache := &connectors.MCPCache{ProtocolVersion: "2025-06-18", Initialize: json.RawMessage(`{"capabilities":{"tools":{}},"serverInfo":{"name":"coolify","version":"4"}}`),
		Tools: []json.RawMessage{tool("deploy"), tool("list_applications")}}
	entry := connectors.GuestEntry{ID: "c1", Kind: "coolify", Transport: "relay", UpstreamMCP: "https://dash.example.com/mcp", Grant: "none", State: "ok", Cache: cache}
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": entry})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), guestd.URL, "coolify")

	a.send(initLine)
	if l := a.next(); !strings.Contains(l, `"name":"coolify"`) || !strings.Contains(l, `"listChanged":true`) {
		t.Fatalf("initialize: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"deploy"`) || !strings.Contains(l, `"list_applications"`) {
		t.Fatalf("tools/list: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	l := a.next()
	if !strings.Contains(l, `"isError":true`) || !strings.Contains(l, `repose-ask --grant coolify`) {
		t.Fatalf("no grant: %s", l)
	}
	if hits.Load() != 0 {
		t.Fatalf("guestd saw %d requests before a grant", hits.Load())
	}

	// The grant arrives while the agent runs.
	entry.Grant, entry.GrantExpires = "live", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": entry})
	time.Sleep(100 * time.Millisecond)
	a.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, `"deployed"`) || !strings.Contains(l, `"id":4`) {
		t.Fatalf("with a grant: %s", l)
	}

	// guestd refuses (the proxy saw the provider's 401): its text.
	mu.Lock()
	broken = true
	mu.Unlock()
	a.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, `"isError":true`) || !strings.Contains(l, "stopped working") || strings.Contains(l, "WWW-Authenticate") {
		t.Fatalf("broken: %s", l)
	}

	// The grant ends.
	entry.Grant, entry.GrantExpires = "none", ""
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": entry})
	time.Sleep(100 * time.Millisecond)
	a.send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "ended. Ask again") {
		t.Fatalf("after the grant: %s", l)
	}
}

// TestConnectorShimLocal (F2, F12): a local connector's server starts when
// its grant arrives, its tools reach the agent with
// notifications/tools/list_changed and are cached, the delivery's env and
// the definition's reach it, and its credential error reads as the §8.3
// text while a tool's own error passes.
func TestConnectorShimLocal(t *testing.T) {
	fastConn(t)
	p := testPaths(t)
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOSE_FAKE_MCP", "1")
	old := localFor
	localFor = func(k connectors.Kind) *connectors.Local {
		return &connectors.Local{Command: exe, Args: []string{"-test.run=^$"},
			Env: []connectors.EnvVar{{Name: "GRAFANA_URL", Value: "http://127.0.0.1:9228/{name}"}}}
	}
	t.Cleanup(func() { localFor = old })
	entry := connectors.GuestEntry{ID: "g1", Kind: "grafana", Transport: "local", Grant: "none", State: "ok"}
	connFile(t, dir, map[string]connectors.GuestEntry{"grafana": entry})
	if err := os.MkdirAll(filepath.Join(dir, "grafana"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "grafana", "env.json"), []byte(`{"AWS_ROLE_ARN":"arn:x"}`), 0o444); err != nil {
		t.Fatal(err)
	}
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", "grafana")
	a.send(initLine)
	if l := a.next(); !strings.Contains(l, `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize before any run: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"tools":[]`) {
		t.Fatalf("tools/list before any run: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "no grant for the grafana connector") {
		t.Fatalf("no grant: %s", l)
	}

	entry.Grant = "live"
	connFile(t, dir, map[string]connectors.GuestEntry{"grafana": entry})
	if l := a.next(); !strings.Contains(l, "notifications/tools/list_changed") {
		t.Fatalf("after the grant: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"search"`) {
		t.Fatalf("live tools/list: %s", l)
	}
	if f, ok, err := mcpreg.LoadForwardFile(p.ConnectorCacheFile("grafana")); !ok || err != nil || len(f.Tools) != 1 {
		t.Fatalf("cache file: %v %v %v", f, ok, err)
	}
	a.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"search","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "GRAFANA_URL=http://127.0.0.1:9228/grafana") || !strings.Contains(l, "ROLE=arn:x") {
		t.Fatalf("call: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"search","arguments":{"fail":true}}}`)
	if l := a.next(); strings.Contains(l, "botocore") || !strings.Contains(l, "stopped working") {
		t.Fatalf("credential error passed: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","arguments":{"tool_error":true}}}`)
	if l := a.next(); !strings.Contains(l, "dashboard Fleet not found") {
		t.Fatalf("a tool's own error was replaced: %s", l)
	}

	// The grant ends: the server stops and calls answer grant_ended.
	entry.Grant = "none"
	connFile(t, dir, map[string]connectors.GuestEntry{"grafana": entry})
	time.Sleep(150 * time.Millisecond)
	a.send(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"search","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "ended. Ask again") {
		t.Fatalf("after the grant: %s", l)
	}
	// The next run's cache: tools/list answers the cached tool.
	a.send(`{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"search"`) {
		t.Fatalf("cached tools/list: %s", l)
	}
}

// TestConnectorShimNotOnThisHost: a relayed connector on a host without
// the forward answers that text.
func TestConnectorShimNotOnThisHost(t *testing.T) {
	p := testPaths(t)
	dir := t.TempDir()
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": {ID: "c1", Kind: "coolify", Transport: "relay", Grant: "none", State: "not_on_this_host"}})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", "coolify")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "does not work on machines on this host yet") {
		t.Fatalf("%s", l)
	}
}

// TestConnectorShimPlainRefusals: the proxy's `forbidden` (the credential
// works, that request is refused) and a code the shim does not know read
// as plain lines, never a raw body.
func TestConnectorShimPlainRefusals(t *testing.T) {
	fastConn(t)
	p := testPaths(t)
	dir := t.TempDir()
	var answer atomic.Value
	answer.Store(`{"error":"forbidden","message":"path refused by rule 7"}`)
	guestd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if m.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{}}}`, m.ID)
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(403)
		_, _ = io.WriteString(w, answer.Load().(string))
	}))
	t.Cleanup(guestd.Close)
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": {ID: "c1", Kind: "coolify", Transport: "relay", Grant: "live",
		GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), State: "ok"}})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), guestd.URL, "coolify")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "The coolify connector refused this request: it is not allowed") || strings.Contains(l, "rule 7") {
		t.Fatalf("forbidden: %s", l)
	}
	answer.Store(`{"error":"something_new","message":"{\"raw\": \"<html>\"}"}`)
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "The coolify connector could not do this. Try again in a minute.") || strings.Contains(l, "html") {
		t.Fatalf("unknown code: %s", l)
	}
}

// TestConnectorShimLocalListsToolsBeforeAnyGrant (critic P1-1): a local
// connector that never ran here lists the tools shipped for its pin, and a
// call answers no_grant with the command to ask.
func TestConnectorShimLocalListsToolsBeforeAnyGrant(t *testing.T) {
	for _, kind := range []string{"grafana", "aws"} {
		p := testPaths(t)
		dir := t.TempDir()
		connFile(t, dir, map[string]connectors.GuestEntry{kind: {ID: "x", Kind: connectors.Kind(kind), Transport: "local", Grant: "none", State: "ok"}})
		a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", kind)
		a.send(initLine)
		a.next()
		a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
		var tl struct {
			Result struct {
				Tools []json.RawMessage `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(a.next()), &tl); err != nil || len(tl.Result.Tools) == 0 {
			t.Fatalf("%s: no tools before a grant (%v)", kind, err)
		}
		t.Logf("%s: %d tools before any grant", kind, len(tl.Result.Tools))
		a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"x","arguments":{}}}`)
		if l := a.next(); !strings.Contains(l, "repose-ask --grant "+kind) {
			t.Fatalf("%s: %s", kind, l)
		}
	}
}

// TestConnectorShimLocalFailuresReadPlainly (rv-agent P1-1): what an agent
// behind a local server reads for each failure. AWS: the texts
// mcp-proxy-for-aws 1.8.0 returned against a fake STS and endpoint
// (/mnt/nixstore/sharing/cn-guest/f18/aws-slow.txt, aws-errors.txt).
// Grafana: mcp-grafana prints a Go struct and drops guestd's answer, so
// the code guestd recorded for the connector (last-failure) is the text.
func TestConnectorShimLocalFailuresReadPlainly(t *testing.T) {
	fastConn(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOSE_FAKE_MCP", "1")
	old := localFor
	localFor = func(k connectors.Kind) *connectors.Local {
		return &connectors.Local{Command: exe, Args: []string{"-test.run=^$"}}
	}
	t.Cleanup(func() { localFor = old })
	run := func(kind string, cases []struct{ say, record, want string }) {
		p := testPaths(t)
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, kind), 0o755)
		_ = os.WriteFile(filepath.Join(dir, kind, "token"), []byte("jwt"), 0o400)
		connFile(t, dir, map[string]connectors.GuestEntry{kind: {ID: "x", Kind: connectors.Kind(kind), Transport: "local", Grant: "live",
			GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), State: "ok"}})
		a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", kind)
		a.send(initLine)
		a.next()
		a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		for i, c := range cases {
			lf := filepath.Join(dir, kind, "last-failure")
			_ = os.Remove(lf)
			if c.record != "" {
				// guestd records it while the server's request is in flight.
				_ = os.WriteFile(lf, []byte(fmt.Sprintf(`{"code":%q,"at":%d}`, c.record, time.Now().Add(50*time.Millisecond).UnixMilli())), 0o644)
			}
			args, _ := json.Marshal(map[string]any{"say": c.say})
			a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"x","arguments":%s}}`, 100+i, args))
			var l string
			for l = a.next(); !strings.Contains(l, fmt.Sprintf(`"id":%d`, 100+i)); l = a.next() {
			}
			t.Logf("%s, server said: %q\n    agent reads: %s", kind, c.say, l)
			if !strings.Contains(l, c.want) || (c.want != c.say && strings.Contains(l, c.say)) {
				t.Errorf("%s: %q read as %s, want %q", kind, c.say, l, c.want)
			}
		}
	}
	run("aws", []struct{ say, record, want string }{
		{"Tool call 'aws___list_regions' failed: Error calling tool 'aws___list_regions': Server error '500 Internal Server Error' for url 'https://aws-mcp.us-east-1.api.aws/mcp'", "", "AWS answered with an error"},
		{"Tool call 'aws___list_regions' failed due to expired or invalid AWS credentials. Please refresh your credentials and retry.", "", "AWS refused this request"},
		{"Tool call 'aws___list_regions' failed: An error occurred (ExpiredTokenException) when calling the AssumeRoleWithWebIdentity operation: Token is expired. Please retry.", "", "being set up"},
		{"Tool call 'aws___list_regions' failed: An error occurred (AccessDenied) when calling the AssumeRoleWithWebIdentity operation: Not authorized to perform sts:AssumeRoleWithWebIdentity. Please retry.", "", (&cshim{name: "aws"}).text(errAWSTrust)},
		{"Tool call 'aws___list_regions' failed: Error calling tool 'aws___list_regions': Server disconnected without sending a response.. Please retry.", "", "did not answer"},
		{"The region mars-1 does not exist.", "", "The region mars-1 does not exist."},
	})
	run("grafana", []struct{ say, record, want string }{
		{"search dashboards for &{GrafanaHTTPAPI:0xc000123} : [GET /search] search (status 502): {}", "proxy_unreachable", "The connector proxy did not answer."},
		{"invalid character '<' looking for beginning of value", "upstream_error", "answered with an error"},
		{"[GET /search] search (status 403): {}", "forbidden", "refused this request"},
		{"[GET /search] search (status 502): {}", "connector_broken", "token stopped working"},
		{"dashboard Fleet not found", "", "dashboard Fleet not found"},
	})
}

// TestConnectorShimEntryArrivesLater (rv-agent P2-1, P3-1, P3-4, P3-5): a
// shim started before its connector is in the file lists its tools once
// the entry arrives and sends list_changed, again when a push carries a
// new cache; a call to a connector the project no longer has says so; a
// grant written a moment ago is used without waiting for the poll.
func TestConnectorShimEntryArrivesLater(t *testing.T) {
	old := connPoll.get()
	connPoll.set(200 * time.Millisecond)
	t.Cleanup(func() { connPoll.set(old) })
	p := testPaths(t)
	dir := t.TempDir()
	connFile(t, dir, map[string]connectors.GuestEntry{})
	var hits atomic.Int64
	guestd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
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
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","content":[{"type":"text","text":"done"}]}}`, m.ID)
	}))
	t.Cleanup(guestd.Close)
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), guestd.URL, "coolify")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "This project can no longer use the coolify connector.") {
		t.Fatalf("absent: %s", l)
	}
	cache := func(names ...string) *connectors.MCPCache {
		c := &connectors.MCPCache{ProtocolVersion: "2025-06-18"}
		for _, n := range names {
			c.Tools = append(c.Tools, tool(n))
		}
		return c
	}
	e := connectors.GuestEntry{ID: "c1", Kind: "coolify", Transport: "relay", Grant: "none", State: "ok", Cache: cache("deploy")}
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": e})
	if l := a.next(); !strings.Contains(l, "notifications/tools/list_changed") {
		t.Fatalf("entry arrived: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"deploy"`) {
		t.Fatalf("tools/list: %s", l)
	}
	e.Cache = cache("deploy", "restart")
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": e})
	if l := a.next(); !strings.Contains(l, "notifications/tools/list_changed") {
		t.Fatalf("new cache: %s", l)
	}
	// A grant written now and a call at once: no wait for the poll.
	e.Grant, e.GrantExpires = "live", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	connFile(t, dir, map[string]connectors.GuestEntry{"coolify": e})
	a.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, `"done"`) {
		t.Fatalf("a call right after the grant: %s", l)
	}
}

// TestConnectorShimAWSRoleRefused (ENG-334): STS refusing the grant's
// role, at a credential refresh or at start, answers the trust policy's
// text at once instead of hanging; the call after the trust is fixed
// works, with no restart of the agent.
func TestConnectorShimAWSRoleRefused(t *testing.T) {
	fastConn(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sts := filepath.Join(dir, "sts")
	setSTS := func(v string) {
		if err := os.WriteFile(sts, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setSTS("ok")
	t.Setenv("REPOSE_FAKE_MCP", "1")
	t.Setenv("REPOSE_FAKE_STS", sts)
	old := localFor
	localFor = func(k connectors.Kind) *connectors.Local {
		return &connectors.Local{Command: exe, Args: []string{"-test.run=^$"}}
	}
	t.Cleanup(func() { localFor = old })
	p := testPaths(t)
	_ = os.MkdirAll(filepath.Join(dir, "aws"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "aws", "token"), []byte("jwt"), 0o400)
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {ID: "x", Kind: "aws", Transport: "local", Grant: "live", Scope: "viewer",
		GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), State: "ok"}})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", "aws")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	viewer := &cshim{name: "aws"}
	viewer.entrySnap.Store(connectors.GuestEntry{Kind: connectors.KindAWS, Scope: "viewer"})
	want := viewer.text(errAWSTrust)
	call := func(id int) (string, time.Duration) {
		t0 := time.Now()
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search","arguments":{}}}`, id))
		for {
			l := a.next()
			if strings.Contains(l, fmt.Sprintf(`"id":%d`, id)) {
				return l, time.Since(t0)
			}
		}
	}
	if l, _ := call(10); !strings.Contains(l, "found Fleet") {
		t.Fatalf("first call: %s", l)
	}
	// The role's trust is broken: the server's refresh is refused.
	setSTS("denied")
	l, took := call(11)
	if !strings.Contains(l, `"isError":true`) || !strings.Contains(l, want) || took > 3*time.Second {
		t.Fatalf("refused refresh, after %s: %s", took, l)
	}
	// Still broken: the next call starts the server again and reads the
	// same text, not "did not answer".
	l, took = call(12)
	if !strings.Contains(l, want) || took > 3*time.Second {
		t.Fatalf("refused start, after %s: %s", took, l)
	}
	// The owner fixes the trust policy: the next call works.
	setSTS("ok")
	if l, _ := call(13); !strings.Contains(l, "found Fleet") {
		t.Fatalf("after the trust was fixed: %s", l)
	}
}

// TestConnectorShimAWSRelayed (DECISIONS I-1936): an AWS connector uses
// TransportRelay with no credentials file on disk, and lists tools from
// the shipped cache before any grant.
func TestConnectorShimAWSRelayed(t *testing.T) {
	p := testPaths(t)
	dir := t.TempDir()
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {ID: "x", Kind: "aws", Transport: "relay", Grant: "none", State: "ok"}})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", "aws")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	l := a.next()
	if !strings.Contains(l, `"tools":[{`) {
		t.Fatalf("expected shipped AWS tools before grant: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	l = a.next()
	if !strings.Contains(l, `"isError":true`) || !strings.Contains(l, "This machine has no grant for the aws connector.") {
		t.Fatalf("expected no_grant before grant: %s", l)
	}
}

// TestConnectorShimAWSBroken (ENG-334): the api marks an AWS connector
// broken when STS refuses a grant's role; the agent reads at once that
// AWS refused that role, in a federated connector's words, never a token
// to replace.
func TestConnectorShimAWSBroken(t *testing.T) {
	p := testPaths(t)
	dir := t.TempDir()
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {ID: "x", Kind: "aws", Transport: "local", Grant: "pending", Scope: "s3:read:logs-bucket",
		GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), State: "broken"}})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), "http://127.0.0.1:1", "aws")
	a.send(initLine)
	a.next()
	start := time.Now()
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{}}}`)
	l := a.next()
	want := connectors.BrokenMessage(connectors.KindAWS, "aws", "s3:read:logs-bucket")
	if !strings.Contains(l, `"isError":true`) || !strings.Contains(l, want) || time.Since(start) > 3*time.Second {
		t.Fatalf("after %s: %s", time.Since(start), l)
	}
	if want == connectors.Message(connectors.ErrConnectorBroken, "aws", "") || !strings.Contains(want, "viewer") {
		t.Fatalf("a broken AWS connector reads as a token kind's, or names no role: %q", want)
	}
	if connectors.BrokenMessage(connectors.KindCoolify, "coolify", "") != connectors.Message(connectors.ErrConnectorBroken, "coolify", "") {
		t.Fatal("a token kind's broken text changed")
	}
}

// TestConnectorShimDataDrivenUnknownKind verifies that the stdio MCP shim
// serves a brand-new unknown connector kind end-to-end using only delivered
// GuestEntry metadata, transitions cleanly from no_grant -> live -> grant_ended
// with mid-session scope updates, and formats federated broken messages using
// delivered Title and NarrowReadBase (DECISIONS I-2097).
func TestConnectorShimDataDrivenUnknownKind(t *testing.T) {
	if connectors.Lookup("linear") != nil || connectors.Lookup("vault") != nil {
		t.Fatal("test assumes linear and vault are not built-in kinds")
	}
	fastConn(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/linear/mcp" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-linear-1")
		switch req["method"] {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "linear-mcp", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"tools": []map[string]any{{"name": "list_issues", "description": "List Linear issues", "inputSchema": map[string]any{"type": "object"}}},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "ENG-42: data-driven connectors"}},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer up.Close()

	p := testPaths(t)
	dir := t.TempDir()
	relayed := true
	hasMCP := true
	mkLinear := func(grant, scope string, extra ...connectors.ProductSpec) connectors.GuestEntry {
		prods := []connectors.ProductSpec{
			{Name: "issues", Access: []string{"read", "edit"}, Resource: "team", ResourcePattern: `^[a-z0-9-]+$`, ResourceNeeded: true, Fold: true},
		}
		prods = append(prods, extra...)
		return connectors.GuestEntry{
			ID:           "linear-id-1",
			Kind:         "linear",
			Transport:    connectors.TransportRelay,
			UpstreamMCP:  "https://mcp.linear.app/mcp",
			Grant:        grant,
			GrantExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			Scope:        scope,
			State:        connectors.StateOK,
			Title:        "Linear",
			Method:       connectors.MethodMint,
			Relayed:      &relayed,
			HasMCP:       &hasMCP,
			Scopes:       []string{"viewer", "editor"},
			Products:     prods,
			Cache: &connectors.MCPCache{
				ProtocolVersion: "2025-06-18",
				Tools:           []json.RawMessage{json.RawMessage(`{"name":"list_issues","description":"List Linear issues","inputSchema":{"type":"object"}}`)},
			},
		}
	}

	// 1. Before grant: tools/list answers from cache; tools/call returns no_grant with delivered scope hint.
	connFile(t, dir, map[string]connectors.GuestEntry{"linear": mkLinear(connectors.GrantNone, "")})
	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), up.URL, "linear")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"list_issues"`) {
		t.Fatalf("tools/list before grant: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_issues","arguments":{}}}`)
	l := a.next()
	if !strings.Contains(l, `"isError":true`) || !strings.Contains(l, `issues:<read|edit>:<team>`) || !strings.Contains(l, `presets: viewer, editor`) {
		t.Fatalf("no_grant before grant: %s", l)
	}

	// 2. Grant arrives mid-session: tools/call reaches mock upstream MCP server with zero restart.
	connFile(t, dir, map[string]connectors.GuestEntry{"linear": mkLinear(connectors.GrantLive, "issues:read:eng")})
	deadline := time.Now().Add(5 * time.Second)
	var gotCall string
	for id := 10; time.Now().Before(deadline); id++ {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"list_issues","arguments":{}}}`, id))
		for {
			line := a.next()
			if strings.Contains(line, fmt.Sprintf(`"id":%d`, id)) {
				gotCall = line
				break
			}
		}
		if strings.Contains(gotCall, "ENG-42: data-driven connectors") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(gotCall, "ENG-42: data-driven connectors") {
		t.Fatalf("live tools/call for unknown kind failed: %s", gotCall)
	}

	// 3. Grant ends + new narrow product "cycles" delivered mid-session: grant_ended names cycles!
	connFile(t, dir, map[string]connectors.GuestEntry{"linear": mkLinear(connectors.GrantNone, "", connectors.ProductSpec{Name: "cycles"})})
	var gotEnded string
	deadline = time.Now().Add(5 * time.Second)
	for id := 40; time.Now().Before(deadline); id++ {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"list_issues","arguments":{}}}`, id))
		for {
			line := a.next()
			if strings.Contains(line, fmt.Sprintf(`"id":%d`, id)) {
				gotEnded = line
				break
			}
		}
		if strings.Contains(gotEnded, "cycles:<read|edit>") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(gotEnded, "The grant for the linear connector ended.") || !strings.Contains(gotEnded, "cycles:<read|edit>") {
		t.Fatalf("grant_ended after live scope update: %s", gotEnded)
	}

	// 4. Unknown federated kind in broken state uses delivered Title + NarrowReadBase.
	dir2 := t.TempDir()
	connFile(t, dir2, map[string]connectors.GuestEntry{"vault": {
		ID:             "vault-id-1",
		Kind:           "vault",
		Transport:      connectors.TransportRelay,
		Grant:          connectors.GrantPending,
		Scope:          "secrets:read:app",
		GrantExpires:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		State:          connectors.StateBroken,
		Title:          "HashiCorp Vault",
		Method:         connectors.MethodFederate,
		Relayed:        &relayed,
		Scopes:         []string{"viewer", "editor"},
		Products:       []connectors.ProductSpec{{Name: "secrets", Resource: "mount", ResourcePattern: `^[a-z0-9-]+$`, ResourceNeeded: true}},
		NarrowReadBase: "viewer",
		NarrowEditBase: "editor",
	}})
	a2 := startConnShim(t, p, filepath.Join(dir2, "mcp.json"), "http://127.0.0.1:1", "vault")
	a2.send(initLine)
	a2.next()
	a2.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{}}}`)
	l2 := a2.next()
	if !strings.Contains(l2, "HashiCorp Vault refused the vault connector's viewer role.") {
		t.Fatalf("unknown federated broken message: %s", l2)
	}
}

// TestConnectorShimResetsSessionOnGrantScopeChange (DECISIONS I-2337):
// when a live grant is widened, narrowed, or replaced (scope or expiry
// changes in mcp.json via atomic rename, even within the same tick and with
// identical file size), the shim drops the old Mcp-Session-Id and opens a
// fresh session immediately on the next call — even before connPoll fires.
// Also verifies HTTP 400 retry rules: retries once on an upstream session-ID
// error, and NEVER retries on a proxy guestError bad_request or a plain
// non-session 400 parameter error.
func TestConnectorShimResetsSessionOnGrantScopeChange(t *testing.T) {
	var mu sync.Mutex
	sessSeq := 0
	var activeSess string
	nextMode := ""
	callCount := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req["method"] {
		case "initialize":
			sessSeq++
			activeSess = fmt.Sprintf("aws-sess-%d", sessSeq)
			w.Header().Set("Mcp-Session-Id", activeSess)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "aws-mcp", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			idKey := fmt.Sprint(req["id"])
			callCount[idKey]++
			gotSid := r.Header.Get("Mcp-Session-Id")
			mode := nextMode
			nextMode = ""
			switch mode {
			case "session-400":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32000,"message":"Bad Request: Invalid Mcp-Session-Id"}}`))
				return
			case "guest-bad-request":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad_request","message":"Not a connector request."}`))
				return
			case "plain-400":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid argument"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "sid=" + gotSid}},
				},
			})
		}
	}))
	defer up.Close()

	p := testPaths(t)
	dir := t.TempDir()
	exp1 := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {
		ID: "aws-1", Kind: connectors.KindAWS, Transport: connectors.TransportRelay,
		Grant: connectors.GrantLive, Scope: "viewer", GrantExpires: exp1, State: connectors.StateOK,
	}})

	// Slow connPoll to prove fromAgent's reloadIfChanged catches the change immediately.
	oldPoll := connPoll.get()
	connPoll.set(10 * time.Second)
	t.Cleanup(func() { connPoll.set(oldPoll) })

	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), up.URL, "aws")
	a.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// Call 1 under viewer -> opens aws-sess-1.
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, "sid=aws-sess-1") {
		t.Fatalf("call 1 = %s, want sid=aws-sess-1", got)
	}

	// Upgrade grant viewer -> editor (same length, same timestamp, NO sleep) via atomic rename.
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {
		ID: "aws-1", Kind: connectors.KindAWS, Transport: connectors.TransportRelay,
		Grant: connectors.GrantLive, Scope: "editor", GrantExpires: exp1, State: connectors.StateOK,
	}})

	// Call 2 immediately after upgrade -> os.SameFile catches new inode and opens aws-sess-2.
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, "sid=aws-sess-2") {
		t.Fatalf("call 2 after scope change = %s, want sid=aws-sess-2", got)
	}

	// Call 3: upstream returns 400 naming invalid Mcp-Session-Id -> shim renews once and succeeds on aws-sess-3.
	mu.Lock()
	nextMode = "session-400"
	mu.Unlock()
	a.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, "sid=aws-sess-3") {
		t.Fatalf("call 3 after session-error 400 = %s, want sid=aws-sess-3", got)
	}

	// Call 4: proxy returns guestError bad_request 400 -> MUST NOT retry (count == 1).
	mu.Lock()
	nextMode = "guest-bad-request"
	mu.Unlock()
	a.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, "Not a connector request.") {
		t.Fatalf("call 4 guest bad_request = %s", got)
	}
	mu.Lock()
	c5 := callCount["5"]
	mu.Unlock()
	if c5 != 1 {
		t.Fatalf("guest bad_request retried: callCount[5]=%d, want 1", c5)
	}

	// Call 5: upstream returns non-session plain 400 -> MUST NOT retry (count == 1).
	mu.Lock()
	nextMode = "plain-400"
	mu.Unlock()
	a.send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, `"isError":true`) {
		t.Fatalf("call 5 plain 400 = %s, want tool error", got)
	}
	mu.Lock()
	c6, seqAfter := callCount["6"], sessSeq
	mu.Unlock()
	if c6 != 1 || seqAfter != 3 {
		t.Fatalf("plain 400 should not retry or renew: callCount[6]=%d sessSeq=%d", c6, seqAfter)
	}
}

// TestConnectorShimConcurrentRenewRace verifies that multiple concurrent calls
// hitting HTTP 404 on the same expired Mcp-Session-Id trigger only ONE renewal
// initialize handshake and never wipe h.id while another caller uses it.
func TestConnectorShimConcurrentRenewRace(t *testing.T) {
	var mu sync.Mutex
	sessSeq := 0
	expired := map[string]bool{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req["method"] {
		case "initialize":
			// Slight delay during initialize so concurrent callers contend on renewMu.
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			sessSeq++
			sid := fmt.Sprintf("sess-%d", sessSeq)
			w.Header().Set("Mcp-Session-Id", sid)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "aws-mcp", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			sid := r.Header.Get("Mcp-Session-Id")
			if expired[sid] {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"unknown session"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "sid=" + sid}},
				},
			})
		}
	}))
	defer up.Close()

	p := testPaths(t)
	dir := t.TempDir()
	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {
		ID: "aws-1", Kind: connectors.KindAWS, Transport: connectors.TransportRelay,
		Grant: connectors.GrantLive, Scope: "viewer", GrantExpires: exp, State: connectors.StateOK,
	}})

	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), up.URL, "aws")
	a.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// Open sess-1.
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, "sid=sess-1") {
		t.Fatalf("initial call = %s, want sid=sess-1", got)
	}

	// Expire sess-1 on the server and fire 4 concurrent calls.
	mu.Lock()
	expired["sess-1"] = true
	mu.Unlock()
	for id := 10; id < 14; id++ {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`, id))
	}
	for i := 0; i < 4; i++ {
		got := a.next()
		if !strings.Contains(got, "sid=sess-2") {
			t.Fatalf("concurrent call %d = %s, want sid=sess-2", i, got)
		}
	}
	mu.Lock()
	inits := sessSeq
	mu.Unlock()
	if inits != 2 {
		t.Fatalf("expected exactly 2 initialize handshakes (1 initial + 1 shared renewal), got %d", inits)
	}
}

// TestConnectorShimGrantSwitchWithInFlightCall verifies that when a grant
// changes while an earlier call is in flight on sess-1:
//   - the new call immediately opens and completes on sess-2,
//   - the in-flight call on sess-1 still completes cleanly without being
//     failed by sess-2 or leaked, and
//   - sess-1 is closed (HTTP DELETE) as soon as its last in-flight call ends.
func TestConnectorShimGrantSwitchWithInFlightCall(t *testing.T) {
	var mu sync.Mutex
	sessSeq := 0
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	deleted := make(chan string, 4)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted <- r.Header.Get("Mcp-Session-Id")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req["method"] {
		case "initialize":
			mu.Lock()
			sessSeq++
			sid := fmt.Sprintf("sess-%d", sessSeq)
			mu.Unlock()
			w.Header().Set("Mcp-Session-Id", sid)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "aws-mcp", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			sid := r.Header.Get("Mcp-Session-Id")
			params, _ := req["params"].(map[string]any)
			args, _ := params["arguments"].(map[string]any)
			if args["slow"] == true {
				close(slowStarted)
				<-releaseSlow
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "sid=" + sid}},
				},
			})
		}
	}))
	defer up.Close()

	p := testPaths(t)
	dir := t.TempDir()
	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {
		ID: "aws-1", Kind: connectors.KindAWS, Transport: connectors.TransportRelay,
		Grant: connectors.GrantLive, Scope: "viewer", GrantExpires: exp, State: connectors.StateOK,
	}})

	oldPoll := connPoll.get()
	connPoll.set(10 * time.Second)
	t.Cleanup(func() { connPoll.set(oldPoll) })

	a := startConnShim(t, p, filepath.Join(dir, "mcp.json"), up.URL, "aws")
	a.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// Start slow call 2 on sess-1 and wait until server is handling it.
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_aws","arguments":{"slow":true}}}`)
	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("slow call did not reach server")
	}

	// Switch grant while call 2 is in flight, then send fast call 3.
	connFile(t, dir, map[string]connectors.GuestEntry{"aws": {
		ID: "aws-1", Kind: connectors.KindAWS, Transport: connectors.TransportRelay,
		Grant: connectors.GrantLive, Scope: "editor", GrantExpires: exp, State: connectors.StateOK,
	}})
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"call_aws","arguments":{}}}`)
	if got := a.next(); !strings.Contains(got, `"id":3`) || !strings.Contains(got, "sid=sess-2") {
		t.Fatalf("call 3 after mid-flight grant switch = %s, want id=3 sid=sess-2", got)
	}

	// Release slow call 2 -> completes on sess-1, and sess-1 closes via HTTP DELETE.
	close(releaseSlow)
	if got := a.next(); !strings.Contains(got, `"id":2`) || !strings.Contains(got, "sid=sess-1") {
		t.Fatalf("in-flight call 2 = %s, want id=2 sid=sess-1", got)
	}
	select {
	case sid := <-deleted:
		if sid != "sess-1" {
			t.Fatalf("deleted session = %q, want sess-1", sid)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("draining sess-1 was not closed after its in-flight call finished")
	}
}
