package connfwd

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type okRT struct{}

func (okRT) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Proto: "HTTP/2.0", ProtoMajor: 2, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
}

// TestProbeGuestHoldsUnboundedConnections (cr-cn-proxy): a guest opens
// many vsock connections to hostd's 5300 listener, sends one request on
// each and then keeps them idle. hostd keeps every one open, with no idle
// timeout and no per-guest connection cap: each costs hostd a goroutine,
// buffers and an fd, so one guest can grow hostd without bound. Before
// this slice a guest could open no connection to hostd at all.
// Expected: idle connections closed, or connections per guest capped.
func TestProbeGuestHoldsUnboundedConnections(t *testing.T) {
	f, err := New(Config{ProxyURL: "https://127.0.0.1:1", SocketGID: -1, Transport: okRT{}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir, _ := os.MkdirTemp("", "cfp")
	defer func() { _ = os.RemoveAll(dir) }()
	if err := f.Start(gidA, dir); err != nil {
		t.Fatal(err)
	}
	const n = 300
	var conns []net.Conn
	for i := 0; i < n; i++ {
		c, err := net.Dial("unix", filepath.Join(dir, SocketName))
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		conns = append(conns, c)
		req, _ := http.NewRequest("GET", "http://proxy/r/"+connID+"/mcp", nil)
		if err := req.Write(c); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	time.Sleep(15 * time.Second) // past ReadHeaderTimeout (10 s)
	open := 0
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			open++
		}
	}
	t.Logf("%d of %d idle guest connections still held by hostd after 15 s", open, n)
	if open > 32 {
		t.Fatalf("hostd holds %d idle connections from one guest (no idle timeout, no cap)", open)
	}
}
