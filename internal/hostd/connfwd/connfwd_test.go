package connfwd

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/connproxy"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/obs"
)

const (
	hostID = "0193a000-0000-7000-8000-00000000000a"
	gidA   = "0193c000-0000-7000-8000-00000000000a"
	gidB   = "0193c000-0000-7000-8000-00000000000b"
	connID = "0193d000-0000-7000-8000-000000000001"
)

// guestDial connects to a guest's socket as Cloud Hypervisor does for a
// guest's connect to CID 2 port 5300, and sends one HTTP/1.1 request on
// it, as guestd does.
func guestDial(t *testing.T, dir string, req *http.Request) *http.Response {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(dir, SocketName))
	if err != nil {
		t.Fatalf("dial %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := req.Write(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// shortDir is a guest directory short enough for a unix socket path.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "cf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// pkiPair is the api's CA, a proxy server certificate and a host client
// certificate from it.
func pkiPair(t *testing.T) (*pki.CA, tls.Certificate, tls.Certificate) {
	t.Helper()
	ca, err := pki.Generate("repose test ca")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := ca.ServerTLS("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	cli, err := ca.ClientTLS(hostID)
	if err != nil {
		t.Fatal(err)
	}
	return ca, srv, cli
}

// TestTwoGuestsTaggedBySocket: a request on each guest's socket reaches
// the proxy over mutual TLS with that guest's id in Repose-Source, and a
// Repose-Source the guest wrote is replaced, not kept beside it.
func TestTwoGuestsTaggedBySocket(t *testing.T) {
	ca, srvCert, cliCert := pkiPair(t)
	var mu sync.Mutex
	var seen []string
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("cn=%s proto=%s source=%v sealed=%s path=%s", r.TLS.PeerCertificates[0].Subject.CommonName, r.Proto,
			r.Header.Values(connectors.HeaderSource), r.Header.Get(connectors.HeaderSealed), r.URL.Path))
		mu.Unlock()
		_, _ = io.WriteString(w, "ok "+r.Header.Get(connectors.HeaderSource))
	}))
	proxy.TLS = connproxy.TLSConfig(srvCert, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	defer proxy.Close()
	logs := &strings.Builder{}
	var lmu sync.Mutex
	f, err := New(Config{ProxyURL: proxy.URL, RootCAs: ca.Pool(), ClientCert: func() (*tls.Certificate, error) { return &cliCert, nil },
		SocketGID: -1, Log: obs.NewTestLogger(t, obs.ComponentHostd, writerFunc(func(p []byte) (int, error) { lmu.Lock(); defer lmu.Unlock(); return logs.Write(p) }))})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dirA, dirB := shortDir(t), shortDir(t)
	if err := f.Start(gidA, dirA); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(gidB, dirB); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dirA, SocketName))
	t.Logf("socket %s mode %v", SocketName, fi.Mode())
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode %v", fi.Mode())
	}
	for _, g := range []struct{ id, dir string }{{gidA, dirA}, {gidB, dirB}} {
		req, _ := http.NewRequest("POST", "http://guest/r/"+connID+"/mcp", strings.NewReader(`{"jsonrpc":"2.0"}`))
		req.Header.Set(connectors.HeaderSealed, "blob-"+g.id[len(g.id)-1:])
		// The guest lies about who it is.
		req.Header.Set(connectors.HeaderSource, "guest="+gidB)
		resp := guestDial(t, g.dir, req)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(b) != "ok guest="+g.id {
			t.Fatalf("guest %s: %d %s", g.id, resp.StatusCode, b)
		}
	}
	mu.Lock()
	for _, s := range seen {
		t.Log("proxy saw: " + s)
	}
	if len(seen) != 2 || !strings.Contains(seen[0], "source=[guest="+gidA+"]") || !strings.Contains(seen[1], "source=[guest="+gidB+"]") || !strings.Contains(seen[0], "HTTP/2.0") {
		t.Fatalf("proxy saw %v", seen)
	}
	mu.Unlock()
	f.Stop(gidA)
	if _, err := os.Lstat(filepath.Join(dirA, SocketName)); !os.IsNotExist(err) {
		t.Fatalf("socket left after Stop: %v", err)
	}
	lmu.Lock()
	defer lmu.Unlock()
	if strings.Contains(logs.String(), "/mcp") || strings.Contains(logs.String(), "blob-") {
		t.Fatalf("the log carries a path or a sealed value: %s", logs.String())
	}
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

// TestProxyDownAnswersPlainly: with no proxy, the guest reads
// proxy_unreachable at once; a stale socket from an earlier hostd is
// replaced; a non-connector path is refused here.
func TestProxyDownAnswersPlainly(t *testing.T) {
	_, _, cliCert := pkiPair(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens there now
	f, _ := New(Config{ProxyURL: "https://" + addr, ClientCert: func() (*tls.Certificate, error) { return &cliCert, nil }, SocketGID: -1})
	defer f.Close()
	dir := shortDir(t)
	// A stale file where the socket goes, as a crashed hostd leaves it.
	_ = os.WriteFile(filepath.Join(dir, SocketName), []byte("stale"), 0o600)
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "http://guest/r/"+connID+"/x", nil)
	resp := guestDial(t, dir, req)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 502 || !strings.Contains(string(b), connectors.ErrProxyUnreachable) {
		t.Fatalf("down proxy: %d %s", resp.StatusCode, b)
	}
	t.Logf("proxy down -> %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	req, _ = http.NewRequest("GET", "http://guest/etc/passwd", nil)
	resp = guestDial(t, dir, req)
	if resp.StatusCode != 404 {
		t.Fatalf("non-connector path: %d", resp.StatusCode)
	}
}

// memWrap is Key Vault's connector-wrap key in memory.
type memWrap struct{ key *rsa.PrivateKey }

func (w *memWrap) Refresh(context.Context) error { return nil }
func (w *memWrap) Wrap(seed []byte) ([]byte, string, error) {
	b, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &w.key.PublicKey, seed, nil)
	return b, "v1", err
}
func (w *memWrap) Unwrap(_ context.Context, b []byte, _ string) ([]byte, error) {
	return rsa.DecryptOAEP(sha256.New(), rand.Reader, w.key, b, nil)
}

type memStore struct{ rows []cpc.KeyRow }

func (s *memStore) Keys(context.Context) ([]cpc.KeyRow, error) { return s.rows, nil }
func (s *memStore) PostKey(_ context.Context, r cpc.KeyRow) error {
	s.rows = append(s.rows, r)
	return nil
}

// TestSSEStreamsThroughHostdAndProxy: an MCP tools/call whose reply is a
// server-sent event stream, written in three events 300 ms apart, reaches
// the guest event by event through hostd's forwarder and the real proxy
// over mutual TLS: each event arrives when it was written, not at the end.
func TestSSEStreamsThroughHostdAndProxy(t *testing.T) {
	ca, srvCert, cliCert := pkiPair(t)
	const gap = 300 * time.Millisecond
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer coolify-token" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := 1; i <= 3; i++ {
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":%d}}\n\n", i)
			fl.Flush()
			time.Sleep(gap)
		}
	}))
	defer upstream.Close()
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	ring, _, err := connproxy.LoadRing(context.Background(), &memStore{}, &memWrap{key: k}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	lists := connproxy.NewLists(nil)
	leaf, _ := x509.ParseCertificate(cliCert.Certificate[0])
	lists.Set(cpc.State{Placements: []cpc.Placement{{GuestID: gidA, HostID: hostID}}, Hosts: []cpc.HostCert{{HostID: hostID, CertSerials: []string{leaf.SerialNumber.String()}}}})
	srv := &connproxy.Server{Ring: ring, Lists: lists, Upstream: upstream.Client().Transport}
	proxy := httptest.NewUnstartedServer(srv)
	proxy.TLS = connproxy.TLSConfig(srvCert, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	defer proxy.Close()
	d, err := ring.MakeChild(cpc.Binding{AccountID: "a", ProjectID: "p", GuestID: gidA, ConnectorID: connID, GrantID: "g"}, 0, upstream.URL,
		connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "coolify-token"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, _ := New(Config{ProxyURL: proxy.URL, RootCAs: ca.Pool(), ClientCert: func() (*tls.Certificate, error) { return &cliCert, nil }, SocketGID: -1})
	defer f.Close()
	dir := shortDir(t)
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", "http://guest/r/"+connID+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/call"}`))
	req.Header.Set(connectors.HeaderSealed, string(d.Child))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+connectors.Placeholder)
	start := time.Now()
	resp := guestDial(t, dir, req)
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d %s", resp.StatusCode, b)
	}
	br := bufio.NewReader(resp.Body)
	var at []time.Duration
	for len(at) < 3 {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("after %d events: %v", len(at), err)
		}
		if strings.HasPrefix(line, "data:") {
			at = append(at, time.Since(start))
			t.Logf("event %d at %4d ms: %s", len(at), time.Since(start).Milliseconds(), strings.TrimSpace(line))
		}
	}
	// Buffered, all three would arrive together after ~900 ms.
	if at[0] > gap || at[1]-at[0] < gap/2 || at[2]-at[1] < gap/2 {
		t.Fatalf("events were held: %v", at)
	}
}

// TestHopLatency measures what hostd's forward adds on this box: a small
// request from a guest's socket through hostd to a proxy stand-in over
// mutual TLS (one HTTP/2 connection, reused), 200 times. Logged, not
// asserted: this box is not a host (CLAUDE.md), so it is an order of
// magnitude for proposal §22.1's "vsock hop", not a host figure.
func TestHopLatency(t *testing.T) {
	ca, srvCert, cliCert := pkiPair(t)
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }))
	proxy.TLS = connproxy.TLSConfig(srvCert, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	defer proxy.Close()
	f, _ := New(Config{ProxyURL: proxy.URL, RootCAs: ca.Pool(), ClientCert: func() (*tls.Certificate, error) { return &cliCert, nil }, SocketGID: -1})
	defer f.Close()
	dir := shortDir(t)
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	var d []time.Duration
	for i := 0; i < 201; i++ {
		req, _ := http.NewRequest("POST", "http://guest/r/"+connID+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		start := time.Now()
		resp := guestDial(t, dir, req)
		_, _ = io.ReadAll(resp.Body)
		if i > 0 { // the first pays the TLS handshake
			d = append(d, time.Since(start))
		}
	}
	slices.Sort(d)
	t.Logf("guest socket -> hostd -> proxy stand-in, warm, n=%d: p50 %v p90 %v max %v", len(d), d[len(d)/2], d[len(d)*9/10], d[len(d)-1])
}

// TestConnectionsPerGuestCapped (critic P2-3): a guest that opens more
// than MaxConns connections and leaves them half-written gets the ones
// past the cap closed at once.
func TestConnectionsPerGuestCapped(t *testing.T) {
	f, err := New(Config{ProxyURL: "https://127.0.0.1:1", SocketGID: -1, Transport: okRT{}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir := shortDir(t)
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	closed := 0
	for i := 0; i < MaxConns+20; i++ {
		c, err := net.Dial("unix", filepath.Join(dir, SocketName))
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		_, _ = c.Write([]byte("GET /r/x/y HTTP/1.1\r\n")) // half a request, never finished
	}
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		var ne net.Error
		if err != nil && (!errors.As(err, &ne) || !ne.Timeout()) {
			closed++ // EOF, or a reset: the half-written request was never read
		}
	}
	t.Logf("%d half-written connections, %d closed at once (cap %d)", len(conns), closed, MaxConns)
	if closed != 20 {
		t.Fatalf("closed %d, want 20", closed)
	}
}
