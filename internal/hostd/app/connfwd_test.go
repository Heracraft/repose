package app

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/connproxy"
	"github.com/heracraft/repose/internal/hostd/connfwd"
	"github.com/heracraft/repose/internal/hostd/register"
)

// On a Mac the connector proxy is reached only through hostd's own
// WireGuard netstack (DECISIONS I-1670): macOS has no route to
// 10.255.255.1. The forward must dial the proxy the way every api
// connection is dialled, through Options.APIDial, or every relayed
// connector on a Mac answers 502 proxy_unreachable after the 5 s dial
// timeout (ENG-399, review-mac 2026-12-06: 8 calls, every one 5.00 s).
func TestConnectorForwardDialsThroughTheAPIDial(t *testing.T) {
	ca, err := pki.Generate("repose test ca")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := ca.ServerTLS("10.255.255.1")
	if err != nil {
		t.Fatal(err)
	}
	cli, err := ca.ClientTLS("0193a000-0000-7000-8000-00000000000a")
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "relayed")
	}))
	proxy.TLS = connproxy.TLSConfig(srv, ca.Pool())
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	defer proxy.Close()
	real := strings.TrimPrefix(proxy.URL, "https://")

	// The netstack: the only path to the hub's address. The kernel has
	// none, so a direct dial of 10.255.255.1:8446 is never tried here.
	var tunnelled atomic.Int32
	o := Options{
		ConnectorProxy: "10.255.255.1:8446",
		APIDial: func(ctx context.Context, addr string) (net.Conn, error) {
			if addr != "10.255.255.1:8446" {
				t.Errorf("tunnel asked for %s", addr)
			}
			tunnelled.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", real)
		},
	}
	d := &Daemon{id: &register.Identity{Cert: cli}}
	lookup := func(string) (int, int, error) { return os.Getuid(), -1, nil }
	f, err := d.connectorForward(o, "dev", ca.Pool(), lookup, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir, err := os.MkdirTemp("", "cf")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	const gid = "0193c000-0000-7000-8000-00000000000a"
	if err := f.Start(gid, dir); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", filepath.Join(dir, connfwd.SocketName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	req, _ := http.NewRequest("GET", "http://guest/r/0193d000-0000-7000-8000-000000000001/api/health", nil)
	if err := req.Write(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	t.Logf("guest read %d %s; tunnel dials %d", resp.StatusCode, strings.TrimSpace(string(b)), tunnelled.Load())
	if resp.StatusCode != 200 || string(b) != "relayed" || tunnelled.Load() == 0 {
		t.Fatalf("the forward did not reach the proxy through the tunnel: %d %s, tunnel dials %d", resp.StatusCode, b, tunnelled.Load())
	}
}
