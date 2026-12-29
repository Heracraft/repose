package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/des"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

const (
	defaultCDPPort        = 9224
	defaultCDPBackendPort = 9225
	defaultVNCPort        = 5900
	rfbProtoVersion       = "RFB 003.008\n"
	rfbSecNone            = 1
	rfbSecVncAuth         = 2
)

// GetBrowserStatus passively reports whether the local machine's headed
// Chromium is currently running without triggering socket activation on
// port 9224 (DECISIONS I-2770).
func (s *Server) GetBrowserStatus(ctx context.Context, machine string) BrowserStatusResponse {
	if !s.fleet.IsLocal(machine) {
		return BrowserStatusResponse{
			Available:    false,
			Running:      false,
			BridgeActive: false,
			Reason:       "Machine browser is available on connected live machines",
		}
	}
	return BrowserStatusResponse{
		Available:    true,
		Running:      s.isBrowserRunning(ctx),
		BridgeActive: checkBrowserBridgeActive(ctx),
	}
}

func (s *Server) isBrowserRunning(ctx context.Context) bool {
	if s.browserRunningFn != nil {
		return s.browserRunningFn(ctx)
	}
	port := defaultCDPBackendPort
	if s.cdpPort > 0 {
		port = s.cdpPort
	}
	dialer := net.Dialer{Timeout: 200 * time.Millisecond}
	if conn, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		_ = conn.Close()
		return true
	}
	if s.cdpPort > 0 {
		return false
	}
	checkCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	out, _ := exec.CommandContext(checkCtx, "systemctl", "is-active", "repose-browser.service").Output()
	state := strings.TrimSpace(string(out))
	return state == "active" || state == "activating"
}

type cdpTarget struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Type  string `json:"type"`
}

// GetBrowserTabs inspects the local machine's shared Chromium via CDP (127.0.0.1:9224).
func (s *Server) GetBrowserTabs(ctx context.Context, machine string) BrowserTabsResponse {
	if !s.fleet.IsLocal(machine) {
		return BrowserTabsResponse{
			Available:    false,
			BridgeActive: false,
			Reason:       "Machine browser is available on connected live machines",
			Tabs:         []BrowserTab{},
		}
	}

	bridgeActive := checkBrowserBridgeActive(ctx)
	targets, ok := s.fetchCDPTargets(ctx)
	if !ok {
		return BrowserTabsResponse{
			Available:    false,
			BridgeActive: bridgeActive,
			Tabs:         []BrowserTab{},
		}
	}

	s.browserMu.Lock()
	activeID := s.activeBrowserTab
	s.browserMu.Unlock()

	tabs := make([]BrowserTab, 0, len(targets))
	foundActive := false
	for _, t := range targets {
		isActive := activeID != "" && t.ID == activeID
		if isActive {
			foundActive = true
		}
		tabs = append(tabs, BrowserTab{
			ID:     t.ID,
			Title:  fallbackStr(strings.TrimSpace(t.Title), t.URL),
			URL:    t.URL,
			Active: isActive,
		})
	}
	if !foundActive && len(tabs) > 0 {
		tabs[0].Active = true
	}

	return BrowserTabsResponse{
		Available:    true,
		BridgeActive: bridgeActive,
		Tabs:         tabs,
	}
}

// MutateBrowserTabs handles new, activate, and close actions against CDP.
func (s *Server) MutateBrowserTabs(ctx context.Context, machine string, req BrowserTabActionRequest) ([]BrowserTab, error) {
	if !s.fleet.IsLocal(machine) {
		return []BrowserTab{}, errors.New("shared browser is only available on the local machine")
	}

	port := s.cdpPort
	if port <= 0 {
		port = defaultCDPPort
	}
	client := &http.Client{Timeout: 4 * time.Second}

	switch req.Action {
	case "new":
		targetURL, err := normalizeBrowserTabURL(req.URL)
		if err != nil {
			return nil, err
		}
		if _, ok := s.fetchCDPTargets(ctx); !ok {
			_, _ = s.startLocalDesktop(ctx)
		}
		endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/new?%s", port, url.QueryEscape(targetURL))
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, fmt.Errorf("connect to CDP: %w", err)
		}
		if resp.StatusCode == http.StatusMethodNotAllowed {
			_ = resp.Body.Close()
			httpReq, _ = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			resp, err = client.Do(httpReq)
			if err != nil {
				return nil, err
			}
		}
		var created cdpTarget
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&created)
		_ = resp.Body.Close()

		if created.ID != "" {
			s.browserMu.Lock()
			s.activeBrowserTab = created.ID
			s.browserMu.Unlock()
			actReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/activate/%s", port, url.PathEscape(created.ID)), nil)
			if actResp, aerr := client.Do(actReq); aerr == nil {
				_ = actResp.Body.Close()
			}
		}

	case "activate":
		if req.TabID == "" {
			return nil, errors.New("tab_id required")
		}
		actReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/activate/%s", port, url.PathEscape(req.TabID)), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(actReq)
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()
		s.browserMu.Lock()
		s.activeBrowserTab = req.TabID
		s.browserMu.Unlock()

	case "close":
		if req.TabID == "" {
			return nil, errors.New("tab_id required")
		}
		closeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/close/%s", port, url.PathEscape(req.TabID)), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(closeReq)
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()

	default:
		return nil, fmt.Errorf("unsupported action %q", req.Action)
	}

	res := s.GetBrowserTabs(ctx, machine)
	return res.Tabs, nil
}

// normalizeBrowserTabURL validates and normalizes a URL for opening a new
// shared-browser tab. Empty input opens about:blank. Bare loopback addresses
// without a scheme (localhost:3000, 127.0.0.1:8080, [::1]:5173) default to
// http://, while userinfo tricks (localhost:3000@evil.com) and non-http/https
// schemes are rejected.
func normalizeBrowserTabURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "about:blank", nil
	}
	head := s
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		head = s[:idx]
	}
	prepended := false
	if !strings.Contains(head, "://") {
		lowerHead := strings.ToLower(head)
		var rest string
		matched := false
		switch {
		case strings.HasPrefix(lowerHead, "localhost"):
			rest = head[len("localhost"):]
			matched = true
		case strings.HasPrefix(lowerHead, "127.0.0.1"):
			rest = head[len("127.0.0.1"):]
			matched = true
		case strings.HasPrefix(lowerHead, "[::1]"):
			rest = head[len("[::1]"):]
			matched = true
		}
		if matched && (rest == "" || rest[0] == ':') {
			s = "http://" + s
			prepended = true
		}
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("only http and https URLs are allowed")
	}
	if prepended {
		host := strings.ToLower(u.Hostname())
		if u.User != nil || (host != "localhost" && host != "127.0.0.1" && host != "::1") {
			return "", errors.New("only http and https URLs are allowed")
		}
	}
	return u.String(), nil
}

// HandleBrowserWS upgrades /ws/v1/browser?machine= for @novnc/novnc, performs
// server-side VncAuth against 127.0.0.1:5900 so passwords never reach the
// browser, and pipes raw RFB binary frames bidirectionally.
func (s *Server) HandleBrowserWS(w http.ResponseWriter, r *http.Request) {
	machine := r.URL.Query().Get("machine")
	if machine == "" {
		machine = s.fleet.LocalSlug()
	}
	if !isSafeSlug(machine) || !s.fleet.IsLocal(machine) {
		http.Error(w, "Machine browser is available on connected live machines", http.StatusBadRequest)
		return
	}

	vncPort := s.vncPort
	if vncPort <= 0 {
		vncPort = defaultVNCPort
	}
	vncAddr := fmt.Sprintf("127.0.0.1:%d", vncPort)

	// Warm fast-path: if Chromium and Xvnc are already listening and the boot VNC
	// password file is readable, connect and authenticate directly without spawning
	// sudo + systemctl via `repose-guest-profile desktop start`.
	var guestConn net.Conn
	if s.desktopStartFn == nil && s.isBrowserRunning(r.Context()) {
		if rawPW, rerr := os.ReadFile("/run/repose/desktop/vnc-password"); rerr == nil {
			if cachedPW := strings.TrimSpace(string(rawPW)); cachedPW != "" && len(cachedPW) <= 64 {
				if c, derr := net.DialTimeout("tcp", vncAddr, 200*time.Millisecond); derr == nil {
					_ = c.SetDeadline(time.Now().Add(5 * time.Second))
					if aerr := rfbAuthenticate(c, cachedPW); aerr == nil {
						_ = c.SetDeadline(time.Time{})
						guestConn = c
					} else {
						_ = c.Close()
					}
				}
			}
		}
	}

	if guestConn == nil {
		pw, err := s.startLocalDesktop(r.Context())
		if err != nil {
			http.Error(w, "desktop unavailable", http.StatusBadGateway)
			return
		}
		c, err := net.DialTimeout("tcp", vncAddr, 5*time.Second)
		if err != nil {
			http.Error(w, "vnc backend unreachable", http.StatusBadGateway)
			return
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if err := rfbAuthenticate(c, pw); err != nil {
			_ = c.Close()
			http.Error(w, "vnc handshake failed", http.StatusBadGateway)
			return
		}
		_ = c.SetDeadline(time.Time{})
		guestConn = c
	}
	defer func() { _ = guestConn.Close() }()

	// Accept WebSocket echoing "binary" subprotocol when offered by @novnc/novnc.
	wsConn, brw, err := acceptWSBinary(w, r)
	if err != nil {
		return
	}
	s.browserSessions.Add(1)
	defer s.browserSessions.Add(-1)
	defer func() { _ = wsConn.Close() }()

	stream := newWSBinaryStream(wsConn, brw.Reader)

	_ = wsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := rfbOfferNone(stream); err != nil {
		return
	}
	_ = wsConn.SetDeadline(time.Time{})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(guestConn, stream)
		_ = guestConn.Close()
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 64<<10)
		for {
			n, rerr := guestConn.Read(buf)
			if n > 0 {
				if _, werr := stream.Write(buf[:n]); werr != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = stream.Close()
	}()
	wg.Wait()
}

func (s *Server) fetchCDPTargets(ctx context.Context) ([]cdpTarget, bool) {
	port := s.cdpPort
	if port <= 0 {
		port = defaultCDPPort
	}
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json", port), nil)
	if err != nil {
		return nil, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var raw []cdpTarget
	if json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&raw) != nil {
		return nil, false
	}
	pages := make([]cdpTarget, 0, len(raw))
	for _, t := range raw {
		if t.Type == "" || t.Type == "page" {
			pages = append(pages, t)
		}
	}
	return pages, true
}

func (s *Server) startLocalDesktop(ctx context.Context) (string, error) {
	if s.desktopStartFn != nil {
		return s.desktopStartFn(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "repose-guest-profile", "desktop", "start")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return "", errors.New("desktop start failed")
	}
	if !s.isBrowserRunning(ctx) {
		_ = exec.CommandContext(ctx, "sudo", "-n", "systemctl", "start", "repose-browser.service").Run()
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		pw := strings.TrimSpace(lines[i])
		if pw != "" && len(pw) <= 64 {
			return pw, nil
		}
	}
	return "", errors.New("desktop start returned no password")
}

var bridgeStatusCache struct {
	mu      sync.Mutex
	active  bool
	checked time.Time
}

func checkBrowserBridgeActive(ctx context.Context) bool {
	bridgeStatusCache.mu.Lock()
	if !bridgeStatusCache.checked.IsZero() && time.Since(bridgeStatusCache.checked) < time.Second {
		active := bridgeStatusCache.active
		bridgeStatusCache.mu.Unlock()
		return active
	}
	bridgeStatusCache.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	// Check the systemd socket directly (1 exec instead of 2 nested bash wrappers).
	active := false
	if err := exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "repose-browser-bridge.socket").Run(); err == nil {
		active = true
	} else if errors.Is(err, exec.ErrNotFound) {
		out, ferr := exec.CommandContext(ctx, "repose-guest-profile", "browser", "bridge", "status").Output()
		active = ferr == nil && strings.TrimSpace(strings.ToLower(string(out))) == "on"
	}

	bridgeStatusCache.mu.Lock()
	bridgeStatusCache.active = active
	bridgeStatusCache.checked = time.Now()
	bridgeStatusCache.mu.Unlock()
	return active
}

// acceptWSBinary accepts a WebSocket upgrade and negotiates the "binary"
// subprotocol when the client (@novnc/novnc) requests it.
func acceptWSBinary(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.ReadWriter, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, nil, errors.New("not a websocket upgrade")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, nil, errors.New("websocket version 13 only")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return nil, nil, errors.New("no Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response cannot be hijacked")
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	protoHeader := ""
	for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		if strings.EqualFold(strings.TrimSpace(p), "binary") {
			protoHeader = "Sec-WebSocket-Protocol: binary\r\n"
			break
		}
	}
	_, err = fmt.Fprintf(c,
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n%s\r\n",
		wsframe.AcceptKey(key), protoHeader)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return c, brw, nil
}

// wsBinaryStream adapts a hijacked WebSocket connection into an io.ReadWriteCloser
// carrying raw binary payloads over RFC 6455 binary frames.
type wsBinaryStream struct {
	conn    net.Conn
	br      *bufio.Reader
	pending []byte
	writeMu sync.Mutex
	closed  bool
}

func newWSBinaryStream(conn net.Conn, br *bufio.Reader) *wsBinaryStream {
	if br == nil {
		br = bufio.NewReaderSize(conn, 64<<10)
	}
	return &wsBinaryStream{conn: conn, br: br}
}

func (s *wsBinaryStream) Read(p []byte) (int, error) {
	for len(s.pending) == 0 {
		op, payload, err := wsframe.ReadMessagePayload(s.br, 4<<20, func(f wsframe.Frame) error {
			switch f.Op {
			case wsframe.OpPing:
				s.writeMu.Lock()
				defer s.writeMu.Unlock()
				return wsframe.WriteUnmasked(s.conn, wsframe.OpPong, f.Payload)
			case wsframe.OpClose:
				return io.EOF
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		if op == wsframe.OpBinary || op == wsframe.OpText {
			s.pending = payload
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *wsBinaryStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return 0, net.ErrClosed
	}
	if err := wsframe.WriteUnmasked(s.conn, wsframe.OpBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *wsBinaryStream) Close() error {
	s.writeMu.Lock()
	if !s.closed {
		s.closed = true
		_ = wsframe.WriteUnmasked(s.conn, wsframe.OpClose, wsCloseBody(1000, ""))
	}
	s.writeMu.Unlock()
	return s.conn.Close()
}

// ---------- RFB Handshake (mirrors internal/gateway/viewrfb.go) ----------

func rfbAuthenticate(guest io.ReadWriter, password string) error {
	var version [12]byte
	if _, err := io.ReadFull(guest, version[:]); err != nil {
		return fmt.Errorf("rfb read server version: %w", err)
	}
	if string(version[:8]) != "RFB 003." {
		return errors.New("rfb invalid server version")
	}
	if _, err := guest.Write([]byte(rfbProtoVersion)); err != nil {
		return err
	}
	var count [1]byte
	if _, err := io.ReadFull(guest, count[:]); err != nil {
		return fmt.Errorf("rfb read security count: %w", err)
	}
	if count[0] == 0 {
		return errors.New("rfb server refused connection")
	}
	types := make([]byte, count[0])
	if _, err := io.ReadFull(guest, types); err != nil {
		return fmt.Errorf("rfb read security types: %w", err)
	}
	hasNone, hasVncAuth := false, false
	for _, t := range types {
		if t == rfbSecNone {
			hasNone = true
		}
		if t == rfbSecVncAuth {
			hasVncAuth = true
		}
	}
	if hasVncAuth {
		if _, err := guest.Write([]byte{rfbSecVncAuth}); err != nil {
			return err
		}
		var challenge [16]byte
		if _, err := io.ReadFull(guest, challenge[:]); err != nil {
			return fmt.Errorf("rfb read challenge: %w", err)
		}
		resp, err := vncAuthDES(password, challenge[:])
		if err != nil {
			return err
		}
		if _, err := guest.Write(resp); err != nil {
			return err
		}
	} else if hasNone {
		if _, err := guest.Write([]byte{rfbSecNone}); err != nil {
			return err
		}
	} else {
		return errors.New("rfb server offered no supported auth")
	}
	var result [4]byte
	if _, err := io.ReadFull(guest, result[:]); err != nil {
		return fmt.Errorf("rfb read security result: %w", err)
	}
	if binary.BigEndian.Uint32(result[:]) != 0 {
		return errors.New("rfb authentication rejected")
	}
	return nil
}

func rfbOfferNone(client io.ReadWriter) error {
	if _, err := client.Write([]byte(rfbProtoVersion)); err != nil {
		return err
	}
	var version [12]byte
	if _, err := io.ReadFull(client, version[:]); err != nil {
		return fmt.Errorf("rfb read client version: %w", err)
	}
	if string(version[:8]) != "RFB 003." {
		return errors.New("rfb invalid client version")
	}
	if _, err := client.Write([]byte{1, rfbSecNone}); err != nil {
		return err
	}
	var chosen [1]byte
	if _, err := io.ReadFull(client, chosen[:]); err != nil {
		return fmt.Errorf("rfb read client security type: %w", err)
	}
	if chosen[0] != rfbSecNone {
		return errors.New("rfb client selected unsupported security type")
	}
	_, err := client.Write([]byte{0, 0, 0, 0})
	return err
}

func vncAuthDES(password string, challenge []byte) ([]byte, error) {
	if len(challenge) != 16 {
		return nil, errors.New("rfb invalid challenge length")
	}
	var key [8]byte
	copy(key[:], password)
	for i, b := range key {
		key[i] = reverseByteBits(b)
	}
	block, err := des.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 16)
	block.Encrypt(out[:8], challenge[:8])
	block.Encrypt(out[8:], challenge[8:])
	return out, nil
}

func reverseByteBits(b byte) byte {
	var out byte
	for i := 0; i < 8; i++ {
		out <<= 1
		out |= b & 1
		b >>= 1
	}
	return out
}
