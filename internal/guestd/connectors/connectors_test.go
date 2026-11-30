package connectors

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

func quiet() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

func newTestHandler(t *testing.T) (*Handler, sysdep.Paths) {
	t.Helper()
	p := sysdep.Paths{Root: t.TempDir()}
	h := New(p, nil, quiet(), nil)
	h.uid, h.gid = -1, -1 // the test is not root; modes are what it checks
	h.Sync = func(context.Context) {}
	return h, p
}

func coolify(grant string, sealed string) *hostdv1.ConnectorDelivery {
	d := &hostdv1.ConnectorDelivery{Name: "coolify", ConnectorId: "0193c001-0000-7000-8000-000000000001", Kind: "coolify",
		Transport: "relay", Grant: grant, State: "ok", UpstreamMcp: "https://dash.example.com/mcp",
		McpCache: []byte(`{"protocolVersion":"2025-06-18","initialize":{"serverInfo":{"name":"coolify","version":"4"}},"tools":[{"name":"deploy"}]}`)}
	if sealed != "" {
		d.Sealed = []byte(sealed)
		d.GrantExpiresUnix = time.Now().Add(time.Hour).Unix()
	}
	return d
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

// TestWriteConnectorsFilesAndModes: the files of proposal §3.3 with their
// modes, a connector absent from the next set removed with its directory,
// and a bad batch rejected whole (DECISIONS I-1860).
func TestWriteConnectorsFilesAndModes(t *testing.T) {
	h, p := newTestHandler(t)
	ctx := context.Background()
	aws := &hostdv1.ConnectorDelivery{Name: "aws", ConnectorId: "0193a000-0000-7000-8000-000000000002", Kind: "aws", Transport: "local",
		Grant: "live", State: "ok", Files: []*hostdv1.ConnectorFile{{Name: "token", Value: []byte("eyJ.tok")}},
		Env: []*hostdv1.ConnectorEnv{{Name: "AWS_ROLE_ARN", Value: "arn:aws:iam::1:role/r"}}}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("live", "c2VhbGVk"), aws}); err != nil {
		t.Fatal(err)
	}
	dir := h.Dir()
	for path, want := range map[string]os.FileMode{
		filepath.Join(dir, "mcp.json"):                   0o644,
		filepath.Join(dir, "coolify", "sealed"):          0o400,
		filepath.Join(dir, "coolify", "env.json"):        0o400,
		filepath.Join(dir, "aws", "token"):               0o400,
		filepath.Join(dir, "aws", "env.json"):            0o400,
		filepath.Join(p.RunDir(), "connectors-env.json"): 0o600,
	} {
		if got := mode(t, path); got != want {
			t.Errorf("%s: mode %o, want %o", path, got, want)
		}
		t.Logf("%o %s", mode(t, path), strings.TrimPrefix(path, p.Root))
	}
	var gf struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
		Connectors map[string]map[string]any `json:"connectors"`
	}
	b, _ := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if err := json.Unmarshal(b, &gf); err != nil {
		t.Fatal(err)
	}
	if args := gf.MCPServers["coolify"]["args"]; args == nil || gf.MCPServers["coolify"]["command"] != "repose-mcp" {
		t.Fatalf("coolify's entry is not the shim: %v", gf.MCPServers["coolify"])
	}
	if strings.Contains(string(b), "c2VhbGVk") || strings.Contains(string(b), "eyJ.tok") {
		t.Fatalf("mcp.json holds a credential:\n%s", b)
	}
	if gf.Connectors["coolify"]["cache"] == nil || gf.Connectors["coolify"]["grant"] != "live" {
		t.Fatalf("coolify's entry: %v", gf.Connectors["coolify"])
	}
	rows := ReadEnvRows(p)
	if len(rows) != 1 || rows[0].Name != "AWS_ROLE_ARN" {
		t.Fatalf("env rows %v", rows)
	}

	// The next set lacks aws and coolify's grant: aws goes, sealed goes.
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("none", "")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "aws")); !os.IsNotExist(err) {
		t.Fatalf("aws's directory is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "coolify", "sealed")); !os.IsNotExist(err) {
		t.Fatalf("coolify's sealed child outlived its grant: %v", err)
	}
	if rows := ReadEnvRows(p); len(rows) != 0 {
		t.Fatalf("env rows after aws left: %v", rows)
	}

	// A bad batch writes nothing: the good first entry is not written.
	before, _ := os.ReadFile(filepath.Join(dir, "mcp.json"))
	for name, bad := range map[string]*hostdv1.ConnectorDelivery{
		"name":      {Name: "Bad_Name", ConnectorId: "x", Transport: "relay", Grant: "none", State: "ok"},
		"transport": {Name: "grafana", ConnectorId: "x", Transport: "tunnel", Grant: "none", State: "ok"},
		"grant":     {Name: "grafana", ConnectorId: "x", Transport: "relay", Grant: "maybe", State: "ok"},
		"sealed":    {Name: "grafana", ConnectorId: "x", Transport: "relay", Grant: "live", State: "ok", Sealed: make([]byte, MaxSealedBytes+1)},
		"file":      {Name: "grafana", ConnectorId: "x", Transport: "local", Grant: "live", State: "ok", Files: []*hostdv1.ConnectorFile{{Name: "../x", Value: []byte("v")}}},
		"env":       {Name: "grafana", ConnectorId: "x", Transport: "local", Grant: "live", State: "ok", Env: []*hostdv1.ConnectorEnv{{Name: "BASH_ENV", Value: "/tmp/x"}}},
		"direct":    {Name: "github", ConnectorId: "x", Transport: "direct", Grant: "live", State: "ok", DirectOrigin: "http://api.github.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s"},
	} {
		err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("live", "c2VhbGVk"), bad})
		if sysdep.CodeOf(err) != sysdep.CodeInvalidArgument {
			t.Errorf("bad %s: err %v, want invalid_argument", name, err)
			continue
		}
		t.Logf("bad %s refused: %v", name, err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if string(before) != string(after) {
		t.Fatal("a rejected batch changed mcp.json")
	}
	if _, err := os.Stat(filepath.Join(dir, "coolify", "sealed")); !os.IsNotExist(err) {
		t.Fatal("a rejected batch wrote a sealed child")
	}
}

// serve starts the listener on a free port and returns its base URL.
func serve(t *testing.T, h *Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = h.ServeListener(ctx, ln) }()
	return "http://" + ln.Addr().String()
}

// noFollow is the test's client: a 3xx is what guestd answered.
var noFollow = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type errBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func get(t *testing.T, method, url string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, string(b)
}

// fakeHost is hostd's end of vsock port 5300: an HTTP server on a pipe
// that records what reached it.
type fakeHost struct {
	mu    sync.Mutex
	reqs  []*http.Request
	dials atomic.Int64
	h     http.HandlerFunc
}

func (f *fakeHost) dial(context.Context) (net.Conn, error) {
	f.dials.Add(1)
	c, s := net.Pipe()
	go func() {
		defer s.Close() //nolint:errcheck // test pipe
		br := bufio.NewReader(s)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		// Read the body first: net.Pipe is synchronous, and a client
		// still writing it would never see the answer.
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(strings.NewReader(string(body)))
		f.mu.Lock()
		f.reqs = append(f.reqs, req)
		h := f.h
		f.mu.Unlock()
		rec := httptest.NewRecorder()
		h(rec, req)
		res := rec.Result()
		res.Close = true
		_ = res.Write(s)
	}()
	return c, nil
}

// TestListenerGrantChecksAndRelay: without a grant guestd answers no_grant
// itself and dials nothing; discovery paths 404 locally, grant or not; a
// relayed request reaches hostd as /r/<id>/<path> with Repose-Sealed and
// without the caller's Authorization, Cookie or Repose-* (proposal §4.1,
// §8.2; DECISIONS I-1844, I-1850).
func TestListenerGrantChecksAndRelay(t *testing.T) {
	h, _ := newTestHandler(t)
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
	}}
	h.DialHost = host.dial
	base := serve(t, h)
	ctx := context.Background()
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("none", "")}); err != nil {
		t.Fatal(err)
	}
	resp, body := get(t, "POST", base+"/coolify/mcp", nil)
	var eb errBody
	_ = json.Unmarshal([]byte(body), &eb)
	t.Logf("no grant: %d %s", resp.StatusCode, strings.TrimSpace(body))
	if resp.StatusCode != 403 || eb.Error != "no_grant" || !strings.Contains(eb.Message, `repose-ask --grant coolify`) {
		t.Fatalf("no grant: %d %s", resp.StatusCode, body)
	}
	if host.dials.Load() != 0 {
		t.Fatal("a call without a grant dialed hostd")
	}
	for _, path := range []string{"/coolify/.well-known/oauth-protected-resource", "/coolify/mcp/.well-known/oauth-authorization-server",
		"/coolify/.well-known/openid-configuration", "/coolify/register", "/coolify/authorize", "/coolify/token"} {
		resp, _ := get(t, "GET", base+path, nil)
		if resp.StatusCode != 404 || resp.Header.Get("Www-Authenticate") != "" {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
	if h.DiscoveryHits() != 6 || host.dials.Load() != 0 {
		t.Fatalf("discovery hits %d, dials %d", h.DiscoveryHits(), host.dials.Load())
	}
	t.Logf("six discovery paths answered 404 here, %d dials", host.dials.Load())

	// The grant arrives: the same call goes to hostd.
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("live", "U0VBTEVELUNISUxE")}); err != nil {
		t.Fatal(err)
	}
	resp, body = get(t, "POST", base+"/coolify/mcp?x=1", map[string]string{"Authorization": "Bearer stolen", "Cookie": "a=b",
		"Repose-Source": "guest=someone-else", "Proxy-Authorization": "x", "Mcp-Session-Id": "s1"})
	if resp.StatusCode != 200 || !strings.Contains(body, `"tools"`) {
		t.Fatalf("relay: %d %s", resp.StatusCode, body)
	}
	host.mu.Lock()
	r := host.reqs[0]
	host.mu.Unlock()
	t.Logf("hostd got %s %s Repose-Sealed=%q Authorization=%q Cookie=%q Repose-Source=%q Mcp-Session-Id=%q",
		r.Method, r.URL.RequestURI(), r.Header.Get("Repose-Sealed"), r.Header.Get("Authorization"), r.Header.Get("Cookie"), r.Header.Get("Repose-Source"), r.Header.Get("Mcp-Session-Id"))
	if r.URL.Path != "/r/0193c001-0000-7000-8000-000000000001/mcp" || r.URL.RawQuery != "x=1" {
		t.Fatalf("path %s", r.URL.RequestURI())
	}
	if r.Header.Get("Repose-Sealed") != "U0VBTEVELUNISUxE" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
		r.Header.Get("Repose-Source") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Mcp-Session-Id") != "s1" || r.Header.Get("Repose-Connector") != "coolify" {
		t.Fatalf("headers %v", r.Header)
	}

	// A 401 from the far side is never passed on.
	host.mu.Lock()
	host.h = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://evil/.well-known/oauth-protected-resource"`)
		w.WriteHeader(401)
	}
	host.mu.Unlock()
	resp, body = get(t, "POST", base+"/coolify/mcp", nil)
	if resp.StatusCode != 502 || resp.Header.Get("Www-Authenticate") != "" || !strings.Contains(body, "connector_broken") {
		t.Fatalf("401 relayed as %d %v %s", resp.StatusCode, resp.Header, body)
	}

	// Expired, pending and not-on-this-host answer here.
	exp := coolify("live", "U0VBTEVE")
	exp.GrantExpiresUnix = time.Now().Add(-time.Minute).Unix()
	for want, d := range map[string]*hostdv1.ConnectorDelivery{
		"grant_ended":      exp,
		"grant_pending":    coolify("pending", ""),
		"not_on_this_host": func() *hostdv1.ConnectorDelivery { d := coolify("none", ""); d.State = "not_on_this_host"; return d }(),
		"connector_broken": func() *hostdv1.ConnectorDelivery { d := coolify("live", "x"); d.State = "broken"; return d }(),
	} {
		if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{d}); err != nil {
			t.Fatal(err)
		}
		n := host.dials.Load()
		_, body := get(t, "POST", base+"/coolify/mcp", nil)
		if !strings.Contains(body, `"error":"`+want+`"`) || host.dials.Load() != n {
			t.Errorf("%s: %s", want, body)
		}
	}
	// A grant that was live and is gone reads grant_ended.
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("live", "x")}); err != nil {
		t.Fatal(err)
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("none", "")}); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, "POST", base+"/coolify/mcp", nil); !strings.Contains(body, `"error":"grant_ended"`) {
		t.Errorf("after the grant ended: %s", body)
	}
}

// TestListenerProxyUnreachable: hostd not answering is retried, then
// proxy_unreachable.
func TestListenerProxyUnreachable(t *testing.T) {
	h, _ := newTestHandler(t)
	dialEvery, dialFor = 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { dialEvery, dialFor = time.Second, 10*time.Second })
	var n atomic.Int64
	h.DialHost = func(context.Context) (net.Conn, error) { n.Add(1); return nil, os.ErrNotExist }
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{coolify("live", "x")}); err != nil {
		t.Fatal(err)
	}
	resp, body := get(t, "POST", base+"/coolify/mcp", nil)
	if resp.StatusCode != 502 || !strings.Contains(body, "proxy_unreachable") || n.Load() < 2 {
		t.Fatalf("%d %s after %d dials", resp.StatusCode, body, n.Load())
	}
	t.Logf("%d dials, then %d %s", n.Load(), resp.StatusCode, strings.TrimSpace(body))
}

// TestListenerDirect: a direct connector carries the token file's value in
// its header, strips the caller's, passes a stream through, follows no
// redirect, and turns a 401 into connector_broken with one
// ConnectorAuthFailed (proposal §4.1, §8.2).
func TestListenerDirect(t *testing.T) {
	h, _ := newTestHandler(t)
	var seen atomic.Value
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/mcp/":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n")
		case "/moved":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		default:
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
			w.WriteHeader(401)
		}
	}))
	t.Cleanup(up.Close)
	old := directClient.Transport
	directClient.Transport = up.Client().Transport
	t.Cleanup(func() { directClient.Transport = old })
	var reported []string
	h.AuthFailed = func(id string) { reported = append(reported, id) }
	base := serve(t, h)
	d := &hostdv1.ConnectorDelivery{Name: "github", ConnectorId: "0193d000-0000-7000-8000-000000000003", Kind: "github", Transport: "direct",
		Grant: "live", State: "ok", DirectOrigin: up.URL, DirectHeader: "Authorization", DirectFormat: "Bearer %s",
		Files: []*hostdv1.ConnectorFile{{Name: "token", Value: []byte("ghs_minted")}}}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{d}); err != nil {
		t.Fatal(err)
	}
	resp, body := get(t, "POST", base+"/github/mcp/", map[string]string{"Authorization": "Bearer the-callers"})
	if resp.StatusCode != 200 || !strings.Contains(body, "data: ") || seen.Load() != "Bearer ghs_minted" {
		t.Fatalf("direct: %d %q auth %v", resp.StatusCode, body, seen.Load())
	}
	t.Logf("upstream saw Authorization=%v; the stream came back: %q", seen.Load(), body)
	resp, _ = get(t, "GET", base+"/github/moved", nil)
	if resp.StatusCode != 302 {
		t.Fatalf("redirect answered %d", resp.StatusCode)
	}
	for i := 0; i < 2; i++ {
		resp, body = get(t, "GET", base+"/github/user", nil)
		if resp.StatusCode != 502 || resp.Header.Get("Www-Authenticate") != "" || !strings.Contains(body, "connector_broken") {
			t.Fatalf("401: %d %v %s", resp.StatusCode, resp.Header, body)
		}
	}
	// A 401 off the MCP path is answered but not reported (critic
	// cr-cn-more P2-A); the MCP path's is, once per token value.
	if len(reported) != 0 {
		t.Fatalf("a 401 off the MCP path was reported %d times", len(reported))
	}
	for i := 0; i < 2; i++ {
		resp, body = get(t, "POST", base+"/github/mcp/deny", nil)
		if resp.StatusCode != 502 || !strings.Contains(body, "connector_broken") {
			t.Fatalf("mcp 401: %d %s", resp.StatusCode, body)
		}
	}
	if len(reported) != 1 {
		t.Fatalf("ConnectorAuthFailed sent %d times", len(reported))
	}
	t.Logf("upstream 401 -> %d %s; reported once", resp.StatusCode, strings.TrimSpace(body))
}

// TestRestoreAfterRestart: a new handler reads the set back.
func TestRestoreAfterRestart(t *testing.T) {
	h, p := newTestHandler(t)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{coolify("live", "x")}); err != nil {
		t.Fatal(err)
	}
	h2 := New(p, nil, quiet(), nil)
	h2.Restore()
	e, ok, _ := h2.lookup("coolify")
	if !ok || e.Grant != "live" || !e.HasSealed || e.GrantExpires == 0 {
		t.Fatalf("restored %+v %v", e, ok)
	}
	if code := h2.CheckGrantAsk("nope", ""); code != "no_such_connector" {
		t.Fatalf("CheckGrantAsk: %q", code)
	}
	if code := h2.CheckGrantAsk("coolify", "viewer"); code != "invalid_scope" {
		t.Fatalf("CheckGrantAsk scope: %q", code)
	}
}

// TestEnvDefaultOnly: every live delivery carries env for its shim, and
// only the one marked env_default joins the file BASH_ENV loads; a set
// from an api that marks none counts every delivery's (DECISIONS I-1860).
func TestEnvDefaultOnly(t *testing.T) {
	h, p := newTestHandler(t)
	mk := func(name, arn string, def bool) *hostdv1.ConnectorDelivery {
		return &hostdv1.ConnectorDelivery{Name: name, ConnectorId: "id-" + name, Kind: "aws", Transport: "local", Grant: "live", State: "ok",
			EnvDefault: def, Env: []*hostdv1.ConnectorEnv{{Name: "AWS_ROLE_ARN", Value: arn}}}
	}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{mk("aws", "arn:a", false), mk("aws-work", "arn:b", true)}); err != nil {
		t.Fatal(err)
	}
	if rows := ReadEnvRows(p); len(rows) != 1 || rows[0].Value != "arn:b" {
		t.Fatalf("rows %v, want aws-work's alone", rows)
	}
	b, _ := os.ReadFile(filepath.Join(h.Dir(), "aws", "env.json"))
	if !strings.Contains(string(b), "arn:a") {
		t.Fatalf("aws's shim env %s", b)
	}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{mk("aws", "arn:a", false)}); err != nil {
		t.Fatal(err)
	}
	if rows := ReadEnvRows(p); len(rows) != 1 || rows[0].Value != "arn:a" {
		t.Fatalf("an older api's set: rows %v", rows)
	}
}
