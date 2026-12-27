// Package browserproxy sits on 127.0.0.1:9224 in a guest between agents'
// browser tools (Playwright MCP, chrome-devtools-mcp, Playwright/Puppeteer
// scripts) and the shared Chromium on 127.0.0.1:9225.
//
// Every browser-level CDP WebSocket (/devtools/browser/...) gets its own
// isolated view of tabs inside the single shared Chromium process:
//   - A sole connecting client adopts existing unowned tabs (the initial
//     about:blank, restored session tabs, or a page the human opened).
//   - Each concurrent client gets its own tab(s), sees only its own tabs
//     (and popups opened from them), and cannot inspect, navigate, or close
//     another client's tabs.
//   - All clients still share one Chromium process and its profile/logins,
//     staying within repose-browser.slice's memory budget.
//   - HTTP endpoints (/json, /json/list, /json/version, /json/new,
//     /json/activate, /json/close) and per-page WebSockets (/devtools/page/...)
//     pass through with webSocketDebuggerUrl rewritten to the proxy's Host so
//     Workspace's Browser tab bar and screenshot capture see every tab.
//   - Every client connection opens a matching upstream connection to
//     127.0.0.1:9225, preserving repose-desktop-idle-check's bytes_received
//     accounting and idle browser shutdown.
//
// Never log page titles, URLs, cookies, or CDP payloads (docs/ops/OBSERVABILITY.md).
package browserproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

const (
	// maxCDPMessageBytes matches the bridge's generous screenshot/DOM cap.
	maxCDPMessageBytes = 64 << 20
	// upstreamDialTimeout bounds dialing local Chromium on 127.0.0.1:9225.
	upstreamDialTimeout = 5 * time.Second
	// maxHTTPResponseBytes caps buffered JSON responses rewritten by the proxy.
	maxHTTPResponseBytes = 4 << 20
	// maxUnownedTabs bounds how many navigated tabs left behind by exited
	// clients stay open in Chromium before the oldest are closed.
	maxUnownedTabs = 8
)

// Server is the tab-isolating CDP reverse proxy.
type Server struct {
	upstream    string
	idleTimeout time.Duration
	hub         *Hub
	httpClient  *http.Client

	active atomic.Int64

	idleMu    sync.Mutex
	idleTimer *time.Timer
	ln        net.Listener
	closed    atomic.Bool
}

// New constructs a Server forwarding to upstream (e.g. "127.0.0.1:9225").
// If idleTimeout > 0, Serve returns nil once no connections are active for
// idleTimeout (matching systemd-socket-proxyd --exit-idle-time).
func New(upstream string, idleTimeout time.Duration) *Server {
	s := &Server{
		upstream:    upstream,
		idleTimeout: idleTimeout,
		hub:         newHub(upstream),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				DialContext:       (&net.Dialer{Timeout: upstreamDialTimeout}).DialContext,
				DisableKeepAlives: true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	return s
}

// SystemdListener returns the first socket-activated TCP listener passed by
// systemd (LISTEN_FDS >= 1 and matching LISTEN_PID), or (nil, nil) when not
// socket-activated.
func SystemdListener() (net.Listener, error) {
	if pidStr := os.Getenv("LISTEN_PID"); pidStr != "" {
		if pid, err := strconv.Atoi(pidStr); err != nil || pid != os.Getpid() {
			return nil, nil
		}
	}
	fdsStr := os.Getenv("LISTEN_FDS")
	if fdsStr == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(fdsStr)
	if err != nil || n < 1 {
		return nil, nil
	}
	// fd 3 is SD_LISTEN_FDS_START. Set CLOEXEC and wrap as net.Listener.
	syscall.CloseOnExec(3)
	f := os.NewFile(3, "systemd-socket")
	if f == nil {
		return nil, errors.New("systemd socket fd 3 unavailable")
	}
	ln, err := net.FileListener(f)
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("wrap systemd socket: %w", err)
	}
	return ln, nil
}

// Serve accepts connections on ln until ctx is canceled, Close is called, or
// the idle timer fires with zero active connections.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.idleMu.Lock()
	s.ln = ln
	s.idleMu.Unlock()

	if ctx != nil {
		go func() {
			<-ctx.Done()
			s.Close()
		}()
	}

	s.resetIdleTimer()
	defer s.stopIdleTimer()

	for {
		c, err := ln.Accept()
		if err != nil {
			if s.closed.Load() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		s.connStart()
		go func(conn net.Conn) {
			defer s.connDone()
			s.handleConn(conn)
		}(c)
	}
}

// Close stops accepting new connections and terminates idle timers.
func (s *Server) Close() {
	if !s.closed.Swap(true) {
		s.stopIdleTimer()
		s.idleMu.Lock()
		ln := s.ln
		s.idleMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
	}
}

func (s *Server) connStart() {
	s.active.Add(1)
	s.stopIdleTimer()
}

func (s *Server) connDone() {
	if s.active.Add(-1) == 0 {
		s.resetIdleTimer()
	}
}

func (s *Server) resetIdleTimer() {
	if s.idleTimeout <= 0 {
		return
	}
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	if s.closed.Load() || s.active.Load() > 0 {
		return
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = time.AfterFunc(s.idleTimeout, func() {
		if s.active.Load() == 0 {
			s.Close()
		}
	})
}

func (s *Server) stopIdleTimer() {
	s.idleMu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleMu.Unlock()
}

func (s *Server) handleConn(c net.Conn) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReaderSize(c, 64<<10)

	for {
		_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		_ = c.SetReadDeadline(time.Time{})

		if isWebSocketUpgrade(req) {
			s.handleWS(c, br, req)
			return
		}

		keepAlive := !req.Close && req.ProtoAtLeast(1, 1)
		if !s.handleHTTP(c, req) || !keepAlive {
			return
		}
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, tok := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
			return true
		}
	}
	return false
}

func (s *Server) handleHTTP(c net.Conn, req *http.Request) bool {
	defer func() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
	}()

	hostHeader := req.Host
	if hostHeader == "" {
		hostHeader = c.LocalAddr().String()
	}

	targetURL := "http://" + s.upstream + req.URL.RequestURI()
	outReq, err := http.NewRequest(req.Method, targetURL, req.Body)
	if err != nil {
		writeSimpleHTTP(c, http.StatusBadRequest, "bad request\n")
		return false
	}
	for k, vv := range req.Header {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range vv {
			outReq.Header.Add(k, v)
		}
	}
	// Always send upstream's loopback address as Host so Chromium's DNS
	// rebinding check accepts the request; rewriteDebuggerURLs below rewrites
	// webSocketDebuggerUrl back to the client's Host.
	outReq.Host = s.upstream

	resp, err := s.httpClient.Do(outReq)
	if err != nil {
		writeSimpleHTTP(c, http.StatusBadGateway, "browser unreachable\n")
		return false
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPResponseBytes))
	if err != nil {
		writeSimpleHTTP(c, http.StatusBadGateway, "upstream read failed\n")
		return false
	}

	if shouldRewriteJSON(req.URL.Path) {
		body = rewriteDebuggerURLs(body, hostHeader)
	}

	var hdr bytes.Buffer
	fmt.Fprintf(&hdr, "HTTP/1.1 %d %s\r\n", resp.StatusCode, http.StatusText(resp.StatusCode))
	for k, vv := range resp.Header {
		if isHopByHopHeader(k) || strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vv {
			fmt.Fprintf(&hdr, "%s: %s\r\n", k, v)
		}
	}
	fmt.Fprintf(&hdr, "Content-Length: %d\r\nConnection: close\r\n\r\n", len(body))
	if _, err := c.Write(hdr.Bytes()); err != nil {
		return false
	}
	if len(body) > 0 {
		if _, err := c.Write(body); err != nil {
			return false
		}
	}
	return false
}

func shouldRewriteJSON(path string) bool {
	p := strings.TrimSuffix(path, "/")
	return p == "/json" ||
		p == "/json/list" ||
		p == "/json/version" ||
		p == "/json/new"
}

// rewriteDebuggerURLs rewrites webSocketDebuggerUrl fields in Chromium's JSON
// endpoints so every client connects back through this proxy rather than
// bypassing it straight to 127.0.0.1:9225.
func rewriteDebuggerURLs(body []byte, host string) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return body
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return body
	}
	changed := false
	rewriteObj := func(m map[string]any) {
		raw, ok := m["webSocketDebuggerUrl"].(string)
		if !ok || raw == "" {
			return
		}
		u, err := url.Parse(raw)
		if err != nil || u.Path == "" {
			return
		}
		u.Host = host
		rewritten := u.String()
		if rewritten != raw {
			m["webSocketDebuggerUrl"] = rewritten
			changed = true
		}
	}
	switch v := parsed.(type) {
	case map[string]any:
		rewriteObj(v)
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				rewriteObj(m)
			}
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(parsed)
	if err != nil {
		return body
	}
	return out
}

func (s *Server) handleWS(clientConn net.Conn, clientBR *bufio.Reader, req *http.Request) {
	key := req.Header.Get("Sec-WebSocket-Key")
	if key == "" || req.Header.Get("Sec-WebSocket-Version") != "13" {
		writeSimpleHTTP(clientConn, http.StatusBadRequest, "invalid websocket upgrade\n")
		return
	}

	upstreamConn, upstreamBR, err := dialUpstreamWS(s.upstream, req.URL.RequestURI())
	if err != nil {
		writeSimpleHTTP(clientConn, http.StatusBadGateway, "upstream websocket failed\n")
		return
	}
	defer func() { _ = upstreamConn.Close() }()

	isBrowserWS := strings.HasPrefix(req.URL.Path, "/devtools/browser/") || req.URL.Path == "/devtools/browser"

	if !isBrowserWS {
		// Per-page WebSockets (/devtools/page/<id>, used by Workspace screenshot
		// capture and direct page tooling) pass straight through unfiltered.
		if err := writeWSUpgradeAccept(clientConn, key); err != nil {
			return
		}
		pipeRawWS(clientConn, clientBR, upstreamConn, upstreamBR)
		return
	}

	// Browser-level WebSocket: bootstrap isolated tab ownership before completing
	// the client handshake so the very first CDP command from the agent sees its
	// dedicated tab(s) cleanly.
	sess, err := s.hub.register(clientConn, upstreamConn, upstreamBR)
	if err != nil {
		writeSimpleHTTP(clientConn, http.StatusBadGateway, "browser session setup failed\n")
		return
	}
	defer s.hub.unregister(sess)

	if err := writeWSUpgradeAccept(clientConn, key); err != nil {
		return
	}
	sess.proxy(clientBR, upstreamBR)
}

func writeWSUpgradeAccept(c net.Conn, clientKey string) error {
	_, err := fmt.Fprintf(c,
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		wsframe.AcceptKey(clientKey))
	return err
}

func dialUpstreamWS(upstream, reqURI string) (net.Conn, *bufio.Reader, error) {
	c, err := net.DialTimeout("tcp", upstream, upstreamDialTimeout)
	if err != nil {
		return nil, nil, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce[:])
	_ = c.SetDeadline(time.Now().Add(upstreamDialTimeout))
	_, err = fmt.Fprintf(c,
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		reqURI, upstream, key)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	br := bufio.NewReaderSize(c, 64<<10)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = c.Close()
		return nil, nil, fmt.Errorf("upstream websocket status %d", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != wsframe.AcceptKey(key) {
		_ = c.Close()
		return nil, nil, errors.New("upstream websocket bad accept key")
	}
	_ = c.SetDeadline(time.Time{})
	return c, br, nil
}

func pipeRawWS(clientConn net.Conn, clientBR *bufio.Reader, upstreamConn net.Conn, upstreamBR *bufio.Reader) {
	toClient := &lockedWriter{w: clientConn}
	toUpstream := &lockedWriter{w: upstreamConn}
	done := make(chan struct{}, 2)

	go func() {
		defer func() { done <- struct{}{} }()
		for {
			op, payload, _, err := wsframe.ReadMessage(clientBR, maxCDPMessageBytes, func(f wsframe.Frame) error {
				return toUpstream.write(wsframe.Encode(f.Op, f.Payload, true))
			})
			if err != nil {
				return
			}
			if toUpstream.write(wsframe.Encode(op, payload, true)) != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			op, payload, raw, err := wsframe.ReadMessage(upstreamBR, maxCDPMessageBytes, func(f wsframe.Frame) error {
				if len(f.Raw) > 0 {
					return toClient.write(f.Raw)
				}
				return toClient.writeUnmasked(f.Op, f.Payload)
			})
			if err != nil {
				return
			}
			if len(raw) > 0 {
				if toClient.write(raw) != nil {
					return
				}
			} else if toClient.writeUnmasked(op, payload) != nil {
				return
			}
		}
	}()
	<-done
	_ = clientConn.Close()
	_ = upstreamConn.Close()
	<-done
}

func writeSimpleHTTP(c net.Conn, status int, msg string) {
	_, _ = fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(msg), msg)
}

func isHopByHopHeader(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailers", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (lw *lockedWriter) write(p []byte) error {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	_, err := lw.w.Write(p)
	return err
}

func (lw *lockedWriter) writeUnmasked(op byte, payload []byte) error {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return wsframe.WriteUnmasked(lw.w, op, payload)
}
