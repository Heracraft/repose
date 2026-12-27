package gateway

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/gateway/preview"
	"github.com/heracraft/repose/internal/gateway/webhook"
	"github.com/heracraft/repose/internal/previewtoken"
)

type trackedConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.onClose)
	return err
}

// TestPreviewWebSocketSurvivesWebhookCacheSweepAndClosesDedicatedSSH proves
// P0-3: preview WebSockets dial via DialGuestPortDedicated (never stored in
// webhookConnCache), so webhookConnCache.sweep() closes idle pooled HTTP SSH
// connections after 30s without interrupting active Vite/Next HMR WebSockets,
// and closing the WebSocket cleanly tears down its dedicated SSH client.
func TestPreviewWebSocketSurvivesWebhookCacheSweepAndClosesDedicatedSSH(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	var openSSH atomic.Int32
	origDial := h.gw.cfg.Dial
	h.gw.cfg.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		nc, err := origDial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		openSSH.Add(1)
		return &trackedConn{Conn: nc, onClose: func() { openSSH.Add(-1) }}, nil
	}

	// Start a loopback guest app handling both plain HTTP and WebSocket echo.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
					_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: dedicated-ok\r\n\r\n")
					_, _ = io.Copy(conn, br)
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 2\r\n\r\nok")
			}(c)
		}
	}()

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 10)
	}
	signer, err := previewtoken.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := signer.Sign(previewtoken.Claims{
		ProjectID: h.project.ID,
		Login:     h.login,
		GuestIP:   h.project.GuestIP,
		Port:      port,
	}, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	proxy := preview.NewProxy(preview.ProxyConfig{
		Signer: signer,
		Dial:   h.gw,
	})
	edgeSrv := httptest.NewServer(proxy)
	defer edgeSrv.Close()

	// 1. Plain HTTP preview request opens one pooled SSH connection in webhookConns.
	res, err := http.Get(edgeSrv.URL + "/p/" + tok + "/")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("HTTP preview status = %d", res.StatusCode)
	}
	if got := openSSH.Load(); got != 1 {
		t.Fatalf("open SSH conns after HTTP preview = %d, want 1", got)
	}

	// 2. Preview WebSocket opens a second, dedicated SSH connection.
	wsConn, err := net.DialTimeout("tcp", edgeSrv.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wsConn.Close() }()
	_, _ = io.WriteString(wsConn, "GET /p/"+tok+"/__vite_hmr HTTP/1.1\r\nHost: preview.repose.run\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	wsBr := bufio.NewReader(wsConn)
	wsResp, err := http.ReadResponse(wsBr, nil)
	if err != nil || wsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WS upgrade failed: err=%v resp=%+v", err, wsResp)
	}
	if got := openSSH.Load(); got != 2 {
		t.Fatalf("open SSH conns with active WS = %d, want 2 (1 pooled + 1 dedicated)", got)
	}

	// 3. Advance clock past webhook.IdleReuse (30s) and run webhookConns.sweep().
	h.offset.Add(int64(webhook.IdleReuse.Seconds()) + 5)
	h.gw.webhookConns.sweep()

	// Wait briefly for the pooled SSH connection to close while dedicated stays open.
	deadline := time.Now().Add(2 * time.Second)
	for openSSH.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := openSSH.Load(); got != 1 {
		t.Fatalf("open SSH conns after sweep = %d, want 1 (only dedicated WS)", got)
	}

	// Active preview WebSocket still echoes traffic cleanly after the sweep!
	_ = wsConn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(wsConn, "hmr-alive-after-sweep\n"); err != nil {
		t.Fatalf("WS write after sweep failed: %v", err)
	}
	line, err := wsBr.ReadString('\n')
	if err != nil || line != "hmr-alive-after-sweep\n" {
		t.Fatalf("WS echo after sweep = %q, err=%v", line, err)
	}

	// 4. Closing the WebSocket cleanly closes its dedicated SSH connection.
	_ = wsConn.Close()
	deadline = time.Now().Add(3 * time.Second)
	for openSSH.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := openSSH.Load(); got != 0 {
		t.Fatalf("open SSH conns after WS close = %d, want 0 (leaked dedicated SSH client)", got)
	}
}

// TestPreviewHTTPStreamSurvivesWebhookCacheSweepAndReleasesWhenDone proves
// DECISIONS I-2750: Gateway.PinProject protects a project's pooled SSH client
// from webhookConnCache.sweep() while an HTTP/SSE preview stream is active,
// and releases it to sweep cleanly once the stream finishes.
func TestPreviewHTTPStreamSurvivesWebhookCacheSweepAndReleasesWhenDone(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	var openSSH atomic.Int32
	origDial := h.gw.cfg.Dial
	h.gw.cfg.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		nc, err := origDial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		openSSH.Add(1)
		return &trackedConn{Conn: nc, onClose: func() { openSSH.Add(-1) }}, nil
	}

	releaseChunk2 := make(chan struct{})
	chunk1Sent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: first\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(chunk1Sent)
		<-releaseChunk2
		_, _ = io.WriteString(w, "data: second\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 20)
	}
	signer, err := previewtoken.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := signer.Sign(previewtoken.Claims{
		ProjectID: h.project.ID,
		Login:     h.login,
		GuestIP:   h.project.GuestIP,
		Port:      port,
	}, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	proxy := preview.NewProxy(preview.ProxyConfig{
		Signer: signer,
		Dial:   h.gw,
	})
	edgeSrv := httptest.NewServer(proxy)
	defer edgeSrv.Close()

	res, err := http.Get(edgeSrv.URL + "/p/" + tok + "/events")
	if err != nil {
		t.Fatal(err)
	}
	<-chunk1Sent
	if got := openSSH.Load(); got != 1 {
		t.Fatalf("open SSH conns during SSE = %d, want 1", got)
	}

	// Advance clock past webhook.IdleReuse (30s) and sweep while SSE is active.
	h.offset.Add(int64(webhook.IdleReuse.Seconds()) + 5)
	h.gw.webhookConns.sweep()
	if got := openSSH.Load(); got != 1 {
		t.Fatalf("open SSH conns after sweep during active SSE = %d, want 1", got)
	}

	// Finish stream and read remaining body.
	close(releaseChunk2)
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatalf("SSE read after sweep failed: %v", err)
	}
	if !strings.Contains(string(body), "data: first") || !strings.Contains(string(body), "data: second") {
		t.Fatalf("SSE body = %q, want both chunks", string(body))
	}

	// Once the request returns and idle window elapses, sweep closes the pooled SSH client.
	h.offset.Add(int64(webhook.IdleReuse.Seconds()) + 5)
	h.gw.webhookConns.sweep()
	deadline := time.Now().Add(2 * time.Second)
	for openSSH.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := openSSH.Load(); got != 0 {
		t.Fatalf("open SSH conns after idle post-SSE sweep = %d, want 0", got)
	}
}
