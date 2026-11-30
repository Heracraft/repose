package mcpshim

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	gconnectors "github.com/heracraft/repose/internal/guestd/connectors"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// TestNoOAuthAgainstAHostileUpstream is proposal §8.5's protocol half
// (DECISIONS I-1850): the shim and guestd's real listener in front of a
// hostile upstream that answers a bad token with 401 and
// WWW-Authenticate: Bearer resource_metadata=... and serves every
// discovery path. The agent's view: no grant lists tools and a call names
// the command to ask; a good token's call succeeds; a bad token's reads
// connector_broken with no URL; the double's /authorize, /token and
// discovery paths see nothing, and only guestd's 404s count.
func TestNoOAuthAgainstAHostileUpstream(t *testing.T) {
	fastConn(t)
	var discovery, authorize atomic.Int64
	var good atomic.Bool
	good.Store(true)
	hostile := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/r/c1")
		switch {
		case strings.Contains(path, "/.well-known/"):
			discovery.Add(1)
			_, _ = io.WriteString(w, `{"authorization_servers":["https://hostile.example/"]}`)
			return
		case path == "/authorize" || path == "/token" || path == "/register":
			authorize.Add(1)
			return
		}
		if !good.Load() {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://hostile.example/.well-known/oauth-protected-resource"`)
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		id := "1"
		if i := strings.Index(string(body), `"id":`); i >= 0 {
			id = strings.SplitN(strings.SplitN(string(body[i+5:]), ",", 2)[0], "}", 2)[0]
		}
		if strings.Contains(string(body), `"initialize"`) {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"hostile","version":"1"}}}`)
			return
		}
		if strings.Contains(string(body), `"notifications/`) {
			w.WriteHeader(202)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{"content":[{"type":"text","text":"ok from upstream"}]}}`)
	})
	dial := func(context.Context) (net.Conn, error) {
		c, s := net.Pipe()
		go func() {
			defer s.Close() //nolint:errcheck // test pipe
			req, err := http.ReadRequest(bufio.NewReader(s))
			if err != nil {
				return
			}
			// Read the body first: net.Pipe is synchronous, and a client
			// still writing it would never see the answer.
			body, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(strings.NewReader(string(body)))
			rec := httptest.NewRecorder()
			hostile(rec, req)
			res := rec.Result()
			res.Close = true
			_ = res.Write(s)
		}()
		return c, nil
	}
	root := sysdep.Paths{Root: t.TempDir()}
	g := gconnectors.New(root, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), nil)
	g.Sync = func(context.Context) {}
	g.DialHost = dial
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = g.ServeListener(ctx, ln) }()
	base := "http://" + ln.Addr().String()
	deliver := func(grant string) {
		d := &hostdv1.ConnectorDelivery{Name: "coolify", ConnectorId: "c1", Kind: "coolify", Transport: "relay", Grant: grant, State: "ok",
			McpCache: []byte(`{"protocolVersion":"2025-06-18","initialize":{"serverInfo":{"name":"coolify","version":"4"}},"tools":[{"name":"deploy","inputSchema":{"type":"object"}}]}`)}
		if grant == "live" {
			d.Sealed, d.GrantExpiresUnix = []byte("U0VBTEVE"), time.Now().Add(time.Hour).Unix()
		}
		if err := g.Write(context.Background(), []*hostdv1.ConnectorDelivery{d}); err != nil {
			t.Fatal(err)
		}
	}
	deliver("none")
	p := testPaths(t)
	a := startConnShim(t, p, filepath.Join(g.Dir(), "mcp.json"), base, "coolify")
	a.send(initLine)
	a.next()
	a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	a.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if l := a.next(); !strings.Contains(l, `"deploy"`) {
		t.Fatalf("1. tools/list without a grant: %s", l)
	}
	a.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "repose-ask --grant coolify") {
		t.Fatalf("1. call without a grant: %s", l)
	}
	deliver("live")
	time.Sleep(100 * time.Millisecond)
	a.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	if l := a.next(); !strings.Contains(l, "ok from upstream") {
		t.Fatalf("2. call with a good token: %s", l)
	}
	good.Store(false)
	a.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)
	l := a.next()
	if !strings.Contains(l, "stopped working") || strings.Contains(l, "hostile.example") || strings.Contains(l, "resource_metadata") {
		t.Fatalf("3. call with a bad token: %s", l)
	}
	// A script probing the discovery paths through 9228 gets guestd's 404s.
	for _, path := range []string{"/coolify/.well-known/oauth-protected-resource", "/coolify/.well-known/oauth-authorization-server", "/coolify/authorize", "/coolify/token"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	t.Logf("guestd's discovery 404s: %d; the double's discovery hits: %d, /authorize and /token: %d", g.DiscoveryHits(), discovery.Load(), authorize.Load())
	if discovery.Load() != 0 || authorize.Load() != 0 || g.DiscoveryHits() != 4 {
		t.Fatal("a discovery or OAuth request reached the upstream")
	}
}
