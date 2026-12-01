package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// A TLS side listener whose certificate is not there is never opened, so
// the port refuses instead of holding clients (I-479); an inherited socket
// for it is closed with the other unused ones.
func TestTLSListenerWithoutCertificateStaysClosed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	missing := filepath.Join(t.TempDir(), "wildcard.crt")
	ls := &listenerSet{inherited: map[string]net.Listener{}}
	if got, ok := tlsListener(ls, log, lnPreview, addr, missing, missing); ok || got != nil {
		t.Fatal("opened a listener with no certificate")
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Fatalf("%s accepts a connection", addr)
	}

	inherited, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	iaddr := inherited.Addr().String()
	ls = &listenerSet{inherited: map[string]net.Listener{lnPreview: inherited}}
	if _, ok := tlsListener(ls, log, lnPreview, iaddr, missing, missing); ok {
		t.Fatal("served an inherited socket with no certificate")
	}
	ls.closeUnused()
	if c, err := net.DialTimeout("tcp", iaddr, time.Second); err == nil {
		_ = c.Close()
		t.Fatalf("inherited %s still accepts", iaddr)
	}
}

// lb-sec F2 (ENG-284): the metrics, hook-ingest and public :443 servers
// put a deadline on every connection. Before, only the header had one: a
// connection held idle after a request, or a body sent slowly, stayed open
// for ever.
func TestSideServersCloseIdleConnections(t *testing.T) {
	srv := sideServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }), nil)
	if srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 || srv.ReadHeaderTimeout == 0 {
		t.Fatalf("timeouts: read %v write %v idle %v header %v", srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout, srv.ReadHeaderTimeout)
	}
	if srv.WriteTimeout <= 30*time.Second {
		t.Fatalf("write timeout %v is inside the webhook's 30 s wait for the app", srv.WriteTimeout)
	}
	srv.IdleTimeout = 200 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte("GET /healthz HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	if _, err := c.Read(buf); err != nil {
		t.Fatalf("response: %v", err)
	}
	// Idle now: the server closes it well before the read deadline.
	for {
		if _, err := c.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("an idle keep-alive connection was still open after 3 s")
			}
			return // EOF: closed by the server
		}
	}
}
