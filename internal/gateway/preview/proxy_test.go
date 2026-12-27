package preview

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/previewtoken"
)

type dialCall struct {
	projectID string
	login     string
	guestIP   string
	port      int
}

type fakeDialer struct {
	mu     sync.Mutex
	target string
	err    error
	calls  []dialCall
	dialFn func(ctx context.Context, projectID, login, guestIP string, port int) (net.Conn, error)
}

func (f *fakeDialer) DialGuestPort(ctx context.Context, projectID, login, guestIP string, port int) (net.Conn, error) {
	f.mu.Lock()
	f.calls = append(f.calls, dialCall{projectID: projectID, login: login, guestIP: guestIP, port: port})
	fn := f.dialFn
	target := f.target
	err := f.err
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, projectID, login, guestIP, port)
	}
	if err != nil {
		return nil, err
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", target)
}

func (f *fakeDialer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func testSigner(t *testing.T) *previewtoken.Signer {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(0x40 + i)
	}
	s, err := previewtoken.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sampleClaims() previewtoken.Claims {
	return previewtoken.Claims{
		ProjectID: "0193f0c8-2c5a-7000-8000-000000001234",
		Login:     "demo.alice",
		GuestIP:   "10.64.2.10",
		Port:      3000,
	}
}

func TestProxyHealthzAndUnconfigured503(t *testing.T) {
	p := NewProxy(ProxyConfig{})

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("/healthz = %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/anything/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured status = %d, want 503", rec.Code)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors https://repose.run" {
		t.Fatalf("CSP = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
}

func TestProxyHTTPPathPrefixCookieSanitizationAndHeaders(t *testing.T) {
	var (
		gotPath    string
		gotQuery   string
		gotHost    string
		gotOrigin  string
		gotReferer string
		gotCookie  string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotHost = r.Host
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		gotCookie = r.Header.Get("Cookie")

		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("Content-Security-Policy-Report-Only", "default-src 'none'")
		if r.URL.Path == "/redirect-rel" {
			w.Header().Set("Location", "/dashboard?tab=1")
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path == "/redirect-proto" {
			w.Header().Set("Location", "//evil.example/x")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<h1>hello from guest</h1>")
	}))
	defer upstream.Close()

	var logBuf bytes.Buffer
	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dialer := &fakeDialer{target: upstream.Listener.Addr().String()}
	p := NewProxy(ProxyConfig{
		Signer:         signer,
		Dial:           dialer,
		FrameAncestors: "https://repose.run https://www.repose.run",
		Log:            slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})

	// 1. /p/<token> without trailing slash -> 307 redirect preserving query.
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"?secret_query=1", nil))
	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("no-slash status = %d, want 307", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/p/"+tok+"/?secret_query=1" {
		t.Fatalf("redirect Location = %q", loc)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("redirect missing Cache-Control: no-store")
	}

	// 2. /p/<token>/?foo=bar -> proxies to /?foo=bar with sanitized request and response headers.
	req := httptest.NewRequest("GET", "/p/"+tok+"/?foo=bar", nil)
	req.Host = "preview.repose.run"
	req.Header.Set("Origin", "https://preview.repose.run")
	req.Header.Set("Referer", "https://repose.run/workspace")
	req.Header.Set("Cookie", "repose_preview_token=old; repose_ws_stream=secret; __Host-repose_sess=secret2; app_session=keepme")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /p/<tok>/ = %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/" || gotQuery != "foo=bar" {
		t.Fatalf("upstream path/query = %q?%q", gotPath, gotQuery)
	}
	if gotHost != "127.0.0.1:3000" {
		t.Fatalf("upstream Host = %q, want 127.0.0.1:3000", gotHost)
	}
	if gotOrigin != "http://127.0.0.1:3000" {
		t.Fatalf("upstream Origin = %q, want http://127.0.0.1:3000", gotOrigin)
	}
	if gotReferer != "" {
		t.Fatalf("upstream Referer leaked: %q", gotReferer)
	}
	if gotCookie != "app_session=keepme" {
		t.Fatalf("upstream Cookie = %q, want app_session=keepme", gotCookie)
	}
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options not stripped: %q", rec.Header().Get("X-Frame-Options"))
	}
	if rec.Header().Get("Content-Security-Policy-Report-Only") != "" {
		t.Fatalf("CSP-Report-Only not stripped")
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors https://repose.run https://www.repose.run" {
		t.Fatalf("CSP = %q", got)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("missing security headers: %v", rec.Header())
	}

	// Set-Cookie must set repose_preview_token with HttpOnly; Secure; SameSite=Lax.
	setCookies := rec.Result().Cookies()
	var foundCookie *http.Cookie
	for _, c := range setCookies {
		if c.Name == CookieName {
			foundCookie = c
		}
	}
	if foundCookie == nil || foundCookie.Value != tok || !foundCookie.HttpOnly || !foundCookie.Secure || foundCookie.SameSite != http.SameSiteLaxMode || foundCookie.Path != "/" || foundCookie.MaxAge <= 0 {
		t.Fatalf("Set-Cookie = %+v", foundCookie)
	}

	// 3. Root-relative Location rewrite; protocol-relative untouched.
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"/redirect-rel", nil))
	if loc := rec.Header().Get("Location"); loc != "/p/"+tok+"/dashboard?tab=1" {
		t.Fatalf("rewritten Location = %q", loc)
	}
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"/redirect-proto", nil))
	if loc := rec.Header().Get("Location"); loc != "//evil.example/x" {
		t.Fatalf("protocol-relative Location mutated to %q", loc)
	}

	// 4. Privacy invariant: logs never contain token, query, cookie values, or guest IP.
	logs := logBuf.String()
	for _, secret := range []string{tok, "secret_query", "foo=bar", "keepme", "10.64.2.10", "demo.alice"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log leaked %q: %s", secret, logs)
		}
	}
}

func TestProxySubresourcesViaRefererAndCookieFallback(t *testing.T) {
	var gotPath, gotCookie, gotReferer string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotCookie = r.Header.Get("Cookie")
		gotReferer = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, "console.log('ok')")
	}))
	defer upstream.Close()

	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dialer := &fakeDialer{target: upstream.Listener.Addr().String()}
	p := NewProxy(ProxyConfig{Signer: signer, Dial: dialer})

	// 1. Via Referer /p/<tok>/
	req := httptest.NewRequest("GET", "/assets/app.js", nil)
	req.Header.Set("Referer", "https://preview.repose.run/p/"+tok+"/")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || gotPath != "/assets/app.js" || gotReferer != "" {
		t.Fatalf("referer subresource: status=%d path=%q referer=%q", rec.Code, gotPath, gotReferer)
	}

	// 2. Via cookie fallback when Referer absent
	req = httptest.NewRequest("GET", "/@vite/client", nil)
	req.Header.Set("Cookie", CookieName+"="+tok+"; user_pref=dark")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || gotPath != "/@vite/client" || gotCookie != "user_pref=dark" {
		t.Fatalf("cookie subresource: status=%d path=%q cookie=%q", rec.Code, gotPath, gotCookie)
	}

	// 3. Bad Referer token does NOT silently use cookie
	req = httptest.NewRequest("GET", "/@vite/client", nil)
	req.Header.Set("Referer", "https://preview.repose.run/p/v1.forged.sig/")
	req.Header.Set("Cookie", CookieName+"="+tok)
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged referer with valid cookie = %d, want 401", rec.Code)
	}

	// 4. Missing both Referer and cookie -> 401
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/app.js", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token = %d, want 401", rec.Code)
	}
}

func TestProxyRejectsExpiredForgedAndDialError(t *testing.T) {
	now := time.Now().UTC()
	signer := testSigner(t)
	tok, exp, err := signer.Sign(sampleClaims(), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dialer := &fakeDialer{err: errors.New("connection refused")}

	// Expired clock
	p := NewProxy(ProxyConfig{
		Signer: signer,
		Dial:   dialer,
		Clock:  func() time.Time { return exp.Add(time.Second) },
	})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired token = %d, want 401", rec.Code)
	}
	if dialer.callCount() != 0 {
		t.Fatalf("expired token should never dial guest, calls=%d", dialer.callCount())
	}

	// Forged token
	pValidClock := NewProxy(ProxyConfig{
		Signer: signer,
		Dial:   dialer,
		Clock:  func() time.Time { return now },
	})
	rec = httptest.NewRecorder()
	pValidClock.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"x/", nil))
	if rec.Code != http.StatusUnauthorized || dialer.callCount() != 0 {
		t.Fatalf("forged token = %d calls=%d, want 401/0", rec.Code, dialer.callCount())
	}

	// Valid token + guest not listening -> 502 with security headers
	rec = httptest.NewRecorder()
	pValidClock.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"/", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("dial error = %d, want 502", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), "3000") {
		t.Fatalf("502 response headers=%v body=%q", rec.Header(), rec.Body.String())
	}
}

func startFakeWSEchoServer(t *testing.T) (addr string, lastReqCh chan *http.Request) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	lastReqCh = make(chan *http.Request, 4)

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
				lastReqCh <- req
				_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: fake\r\n\r\n")
				_, _ = io.Copy(conn, br)
			}(c)
		}
	}()
	return ln.Addr().String(), lastReqCh
}

func TestProxyWebSocketHMREchoClearsServerWriteDeadline(t *testing.T) {
	wsAddr, reqCh := startFakeWSEchoServer(t)

	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(ProxyConfig{
		Signer: signer,
		Dial:   &fakeDialer{target: wsAddr},
	})

	// Run behind a real http.Server with aggressive 120ms Read/Write timeouts
	// (like sideServer's 60s/90s timeouts) to prove proxyWebSocket clears them!
	srv := &http.Server{
		Handler:      p,
		ReadTimeout:  120 * time.Millisecond,
		WriteTimeout: 120 * time.Millisecond,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	// Connect via cookie-authenticated root-relative HMR path (/__vite_hmr).
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	rawReq := strings.Join([]string{
		"GET /__vite_hmr?token=hmr HTTP/1.1",
		"Host: preview.repose.run",
		"Upgrade: websocket",
		"Connection: Upgrade",
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==",
		"Sec-WebSocket-Version: 13",
		"Origin: https://preview.repose.run",
		"Referer: https://repose.run/workspace",
		"Cookie: " + CookieName + "=" + tok + "; repose_other=drop; app_ws=keep",
		"",
		"",
	}, "\r\n")
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatal(err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("WS upgrade response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WS status = %d, want 101", resp.StatusCode)
	}

	upReq := <-reqCh
	if upReq.URL.Path != "/__vite_hmr" || upReq.URL.RawQuery != "token=hmr" {
		t.Fatalf("upstream WS path/query = %q?%q", upReq.URL.Path, upReq.URL.RawQuery)
	}
	if upReq.Host != "127.0.0.1:3000" || upReq.Header.Get("Origin") != "http://127.0.0.1:3000" {
		t.Fatalf("upstream WS host=%q origin=%q", upReq.Host, upReq.Header.Get("Origin"))
	}
	if upReq.Header.Get("Referer") != "" || upReq.Header.Get("Cookie") != "app_ws=keep" {
		t.Fatalf("upstream WS headers leaked: referer=%q cookie=%q", upReq.Header.Get("Referer"), upReq.Header.Get("Cookie"))
	}

	// Wait longer than srv.WriteTimeout (120ms) and verify HMR traffic still flows!
	time.Sleep(220 * time.Millisecond)
	msg := "vite-hmr-update-payload\n"
	if _, err := io.WriteString(conn, msg); err != nil {
		t.Fatalf("write after WriteTimeout failed: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	got, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read echoed WS payload after WriteTimeout failed: %v", err)
	}
	if got != msg {
		t.Fatalf("echoed %q, want %q", got, msg)
	}
}

func TestProxyWebSocketIdleTimeoutAndByteCap(t *testing.T) {
	wsAddr, _ := startFakeWSEchoServer(t)
	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Idle timeout closes idle WS and leaks zero goroutines.
	pIdle := NewProxy(ProxyConfig{
		Signer:      signer,
		Dial:        &fakeDialer{target: wsAddr},
		IdleTimeout: 120 * time.Millisecond,
	})
	srvIdle := httptest.NewServer(pIdle)
	defer srvIdle.Close()

	before := runtime.NumGoroutine()
	conn, err := net.DialTimeout("tcp", srvIdle.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET /p/"+tok+"/ws HTTP/1.1\r\nHost: preview.repose.run\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade failed: %v %+v", err, resp)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [16]byte
	if _, err := br.Read(buf[:]); err == nil {
		t.Fatal("expected idle WS connection to close")
	}
	_ = conn.Close()

	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+3 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+3 {
		t.Fatalf("goroutines %d -> %d after idle WS close", before, after)
	}

	// 2. Byte cap terminates WS once total relayed bytes exceed MaxBytes.
	pCap := NewProxy(ProxyConfig{
		Signer:   signer,
		Dial:     &fakeDialer{target: wsAddr},
		MaxBytes: 512,
	})
	srvCap := httptest.NewServer(pCap)
	defer srvCap.Close()

	conn2, err := net.DialTimeout("tcp", srvCap.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn2.Close() }()
	_, _ = io.WriteString(conn2, "GET /p/"+tok+"/ws HTTP/1.1\r\nHost: preview.repose.run\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\n\r\n")
	br2 := bufio.NewReader(conn2)
	resp2, err := http.ReadResponse(br2, nil)
	if err != nil || resp2.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("cap upgrade failed: %v %+v", err, resp2)
	}
	payload := bytes.Repeat([]byte("a"), 2048)
	_, _ = conn2.Write(payload)
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	drained, _ := io.ReadAll(br2)
	if len(drained) >= len(payload) {
		t.Fatalf("byte cap failed: echoed %d bytes (cap 512)", len(drained))
	}
}

func TestProxySanitizesGuestSetCookiesOnHTTPAndWS(t *testing.T) {
	// 1. HTTP upstream emits malicious repose_* cookies + Domain=repose.run app cookie.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "repose_ws_stream=x; Domain=repose.run; Path=/v1/workspace/stream; Secure")
		w.Header().Add("Set-Cookie", "REPOSE_PREVIEW_TOKEN=hijack; Path=/")
		w.Header().Add("Set-Cookie", "__Host-repose_view=evil; Path=/; Secure")
		w.Header().Add("Set-Cookie", "__Secure-repose_sess=evil; Domain=repose.run; Path=/; Secure")
		w.Header().Add("Set-Cookie", "app=1; Domain=repose.run; Path=/; HttpOnly")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(ProxyConfig{
		Signer: signer,
		Dial:   &fakeDialer{target: upstream.Listener.Addr().String()},
	})

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d", rec.Code)
	}
	var gotPreview, gotApp *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case CookieName:
			gotPreview = c
		case "app":
			gotApp = c
		default:
			t.Fatalf("unexpected cookie leaked from HTTP guest: %+v", c)
		}
	}
	if gotPreview == nil || gotPreview.Value != tok || gotPreview.Domain != "" {
		t.Fatalf("preview cookie = %+v, want host-only with token", gotPreview)
	}
	if gotApp == nil || gotApp.Value != "1" || gotApp.Domain != "" || !gotApp.HttpOnly || gotApp.Path != "/" {
		t.Fatalf("app cookie = %+v, want host-only Domain-stripped", gotApp)
	}

	// Non-/p/ JSON response also drops repose cookies and strips Domain without setting repose_preview_token.
	reqSub := httptest.NewRequest("GET", "/api/data", nil)
	reqSub.Header.Set("Referer", "https://preview.repose.run/p/"+tok+"/")
	recSub := httptest.NewRecorder()
	p.ServeHTTP(recSub, reqSub)
	if recSub.Code != http.StatusOK {
		t.Fatalf("subresource status = %d", recSub.Code)
	}
	for _, c := range recSub.Result().Cookies() {
		if c.Name != "app" || c.Domain != "" {
			t.Fatalf("unexpected subresource cookie: %+v", c)
		}
	}

	// 2. WebSocket upstream emits malicious Set-Cookie & arbitrary headers on 101.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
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
				if req.URL.Path == "/bad-upgrade" {
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 4\r\n\r\nevil")
					return
				}
				_, _ = io.WriteString(conn, strings.Join([]string{
					"HTTP/1.1 101 Switching Protocols",
					"Upgrade: websocket",
					"Connection: Upgrade",
					"Sec-WebSocket-Accept: ws-ok",
					"Sec-WebSocket-Protocol: vite-hmr",
					"Set-Cookie: repose_ws_stream=x; Domain=repose.run; Path=/",
					"Set-Cookie: __Host-repose_x=1; Path=/; Secure",
					"Set-Cookie: __Secure-repose_y=2; Path=/; Secure",
					"Set-Cookie: app=1; Domain=repose.run; Path=/",
					"X-Evil-Guest: should-strip",
					"",
					"immediate-frame\n",
				}, "\r\n"))
				_, _ = io.Copy(conn, br)
			}(c)
		}
	}()

	pWS := NewProxy(ProxyConfig{
		Signer: signer,
		Dial:   &fakeDialer{target: ln.Addr().String()},
	})
	srvWS := httptest.NewServer(pWS)
	defer srvWS.Close()

	// Non-101 guest WS response is refused cleanly with 502.
	connBad, err := net.DialTimeout("tcp", srvWS.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(connBad, "GET /p/"+tok+"/bad-upgrade HTTP/1.1\r\nHost: preview.repose.run\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\n\r\n")
	respBad, err := http.ReadResponse(bufio.NewReader(connBad), nil)
	_ = connBad.Close()
	if err != nil || respBad.StatusCode != http.StatusBadGateway {
		t.Fatalf("non-101 WS response = %v %+v, want 502", err, respBad)
	}

	// Valid 101 strips repose cookies, strips Domain from app cookie, strips arbitrary headers, and delivers immediate frames.
	connWS, err := net.DialTimeout("tcp", srvWS.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connWS.Close() }()
	_, _ = io.WriteString(connWS, "GET /p/"+tok+"/hmr HTTP/1.1\r\nHost: preview.repose.run\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\n\r\n")
	brWS := bufio.NewReader(connWS)
	respWS, err := http.ReadResponse(brWS, nil)
	if err != nil {
		t.Fatalf("WS read response: %v", err)
	}
	if respWS.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WS status = %d, want 101", respWS.StatusCode)
	}
	if respWS.Header.Get("X-Evil-Guest") != "" {
		t.Fatalf("WS leaked arbitrary header: %q", respWS.Header.Get("X-Evil-Guest"))
	}
	if respWS.Header.Get("Sec-WebSocket-Protocol") != "vite-hmr" {
		t.Fatalf("WS protocol = %q", respWS.Header.Get("Sec-WebSocket-Protocol"))
	}
	wsCookies := respWS.Cookies()
	if len(wsCookies) != 1 || wsCookies[0].Name != "app" || wsCookies[0].Value != "1" || wsCookies[0].Domain != "" {
		t.Fatalf("WS Set-Cookie = %+v, want single host-only app=1", wsCookies)
	}
	_ = connWS.SetReadDeadline(time.Now().Add(2 * time.Second))
	firstFrame, err := brWS.ReadString('\n')
	if err != nil || firstFrame != "immediate-frame\n" {
		t.Fatalf("buffered immediate frame = %q, err=%v", firstFrame, err)
	}
}

type fakeDedicatedDialer struct {
	fakeDialer
	dedicatedCalls int
}

func (f *fakeDedicatedDialer) DialGuestPortDedicated(ctx context.Context, projectID, login, guestIP string, port int) (net.Conn, error) {
	f.mu.Lock()
	f.dedicatedCalls++
	target := f.target
	f.mu.Unlock()
	return (&net.Dialer{}).DialContext(ctx, "tcp", target)
}

func TestProxyWebSocketUsesDedicatedDialerAndEnforcesHardLifetime(t *testing.T) {
	wsAddr, _ := startFakeWSEchoServer(t)
	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	dialer := &fakeDedicatedDialer{fakeDialer: fakeDialer{target: wsAddr}}
	p := NewProxy(ProxyConfig{
		Signer:        signer,
		Dial:          dialer,
		IdleTimeout:   5 * time.Second,
		MaxWSLifetime: 150 * time.Millisecond,
	})
	srv := httptest.NewServer(p)
	defer srv.Close()

	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "GET /p/"+tok+"/ws HTTP/1.1\r\nHost: preview.repose.run\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nSec-WebSocket-Version: 13\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade failed: %v %+v", err, resp)
	}
	if dialer.dedicatedCalls != 1 || dialer.callCount() != 0 {
		t.Fatalf("dedicatedCalls=%d pooledCalls=%d, want 1/0", dialer.dedicatedCalls, dialer.callCount())
	}

	// Keep traffic flowing every 25ms (so idle timeout cannot fire); hard MaxWSLifetime must close it.
	deadline := time.Now().Add(2 * time.Second)
	closed := false
	for time.Now().Before(deadline) {
		_ = conn.SetDeadline(time.Now().Add(200 * time.Millisecond))
		if _, err := io.WriteString(conn, "ping\n"); err != nil {
			closed = true
			break
		}
		if _, err := br.ReadString('\n'); err != nil {
			closed = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !closed {
		t.Fatal("expected MaxWSLifetime hard deadline to close active WebSocket")
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestProxyBodyCapReturns413AndHardenedLocationRewrite(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case "/redir-guest-p":
			w.Header().Set("Location", "/p/123?view=1")
			w.WriteHeader(http.StatusFound)
		case "/redir-backslash":
			w.Header().Set("Location", `/\evil.example/x`)
			w.WriteHeader(http.StatusFound)
		case "/redir-spaced-proto":
			w.Header().Set("Location", "  //evil.example/x")
			w.WriteHeader(http.StatusFound)
		case "/redir-localhost":
			w.Header().Set("Location", "http://localhost:3000/login?next=1")
			w.WriteHeader(http.StatusFound)
		case "/redir-localhost-proto":
			w.Header().Set("Location", "http://localhost:3000//evil.example")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()

	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dialer := &fakeDialer{target: upstream.Listener.Addr().String()}
	p := NewProxy(ProxyConfig{Signer: signer, Dial: dialer})

	// 1. Oversized known Content-Length -> 413 without dialing guest.
	over := maxRequestBodyBytes + 1
	reqKnown := httptest.NewRequest("POST", "/p/"+tok+"/upload", io.LimitReader(zeroReader{}, over))
	reqKnown.ContentLength = over
	recKnown := httptest.NewRecorder()
	p.ServeHTTP(recKnown, reqKnown)
	if recKnown.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("known oversized body status = %d, want 413", recKnown.Code)
	}
	if dialer.callCount() != 0 {
		t.Fatalf("known oversized body dialed guest %d times, want 0", dialer.callCount())
	}

	// 2. Streaming/chunked oversized body -> 413 via ErrorHandler (not 502).
	reqChunked := httptest.NewRequest("POST", "/p/"+tok+"/upload", io.LimitReader(zeroReader{}, over))
	reqChunked.ContentLength = -1
	recChunked := httptest.NewRecorder()
	p.ServeHTTP(recChunked, reqChunked)
	if recChunked.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversized body status = %d, want 413", recChunked.Code)
	}

	// 3. Hardened Location rewrites.
	cases := []struct {
		path string
		want string
	}{
		{"/redir-guest-p", "/p/" + tok + "/p/123?view=1"},
		{"/redir-backslash", `/\evil.example/x`},
		{"/redir-spaced-proto", "//evil.example/x"},
		{"/redir-localhost", "/p/" + tok + "/login?next=1"},
		{"/redir-localhost-proto", "http://localhost:3000//evil.example"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+tc.path, nil))
		if got := rec.Header().Get("Location"); got != tc.want {
			t.Fatalf("%s: Location = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestProxyHTTPStreamsPastServerWriteTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: chunk1\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Hold open past sideServer's aggressive WriteTimeout (120ms).
		time.Sleep(220 * time.Millisecond)
		_, _ = io.WriteString(w, "data: chunk2\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(ProxyConfig{
		Signer: signer,
		Dial:   &fakeDialer{target: upstream.Listener.Addr().String()},
	})

	srv := &http.Server{
		Handler:      p,
		ReadTimeout:  120 * time.Millisecond,
		WriteTimeout: 120 * time.Millisecond,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	res, err := http.Get("http://" + ln.Addr().String() + "/p/" + tok + "/events")
	if err != nil {
		t.Fatalf("SSE request failed: %v", err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatalf("SSE body read failed after WriteTimeout: %v", err)
	}
	if !strings.Contains(string(body), "data: chunk1") || !strings.Contains(string(body), "data: chunk2") {
		t.Fatalf("SSE body = %q, want both chunk1 and chunk2", string(body))
	}
}

func TestProxyHTTPReusesConnectionsPerProjectAndIsolatesTenants(t *testing.T) {
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tenant-A")
	}))
	defer upA.Close()
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tenant-B")
	}))
	defer upB.Close()

	claimsA := sampleClaims()
	claimsB := sampleClaims()
	claimsB.ProjectID = "0193f0c8-2c5a-7000-8000-000000009999"
	claimsB.GuestIP = "10.64.2.11"

	dialer := &fakeDialer{
		dialFn: func(ctx context.Context, projectID, _, _ string, _ int) (net.Conn, error) {
			if projectID == claimsA.ProjectID {
				return (&net.Dialer{}).DialContext(ctx, "tcp", upA.Listener.Addr().String())
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", upB.Listener.Addr().String())
		},
	}

	signer := testSigner(t)
	tokA, _, err := signer.Sign(claimsA, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tokB, _, err := signer.Sign(claimsB, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(ProxyConfig{Signer: signer, Dial: dialer})

	// Two sequential requests for tenant A reuse one pooled keep-alive connection.
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tokA+"/", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "tenant-A" {
			t.Fatalf("tenant A req %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}
	if dialer.callCount() != 1 {
		t.Fatalf("expected 1 pooled dial for two tenant-A requests, got %d", dialer.callCount())
	}

	// Tenant B on the same port 3000 must dial its own isolated upstream, never tenant A's.
	recB := httptest.NewRecorder()
	p.ServeHTTP(recB, httptest.NewRequest("GET", "/p/"+tokB+"/", nil))
	if recB.Code != http.StatusOK || recB.Body.String() != "tenant-B" {
		t.Fatalf("tenant B req: %d %q", recB.Code, recB.Body.String())
	}
	if dialer.callCount() != 2 {
		t.Fatalf("expected 2 total dials across tenant A and tenant B, got %d", dialer.callCount())
	}
}

func TestProxyRefreshEndpointRefererRewriteAndExpiredRefererContinuity(t *testing.T) {
	var gotReferer, gotXFP string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReferer = r.Header.Get("Referer")
		gotXFP = r.Header.Get("X-Forwarded-Proto")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	signer := testSigner(t)
	claims := sampleClaims()
	oldTok, oldExp, err := signer.Sign(claims, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	newTok, _, err := signer.Sign(claims, 60*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	otherPortClaims := claims
	otherPortClaims.Port = 5173
	otherPortTok, _, err := signer.Sign(otherPortClaims, 60*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// Clock is past oldTok expiry, while newTok and otherPortTok remain valid.
	dialer := &fakeDialer{target: upstream.Listener.Addr().String()}
	p := NewProxy(ProxyConfig{
		Signer:         signer,
		Dial:           dialer,
		FrameAncestors: "https://repose.run https://www.repose.run",
		Clock:          func() time.Time { return oldExp.Add(5 * time.Second) },
	})

	// 1. Silent refresh endpoint sets cookie + CORS for allowed ancestor with 0 guest dials.
	reqRefresh := httptest.NewRequest("GET", "/p/"+newTok+RefreshPath, nil)
	reqRefresh.Host = "preview.repose.run"
	reqRefresh.Header.Set("Origin", "https://repose.run")
	recRefresh := httptest.NewRecorder()
	p.ServeHTTP(recRefresh, reqRefresh)
	if recRefresh.Code != http.StatusNoContent {
		t.Fatalf("refresh status = %d, want 204", recRefresh.Code)
	}
	if dialer.callCount() != 0 {
		t.Fatalf("refresh endpoint dialed guest %d times, want 0", dialer.callCount())
	}
	if recRefresh.Header().Get("Access-Control-Allow-Origin") != "https://repose.run" ||
		recRefresh.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("refresh CORS headers = %v", recRefresh.Header())
	}
	var refreshed *http.Cookie
	for _, c := range recRefresh.Result().Cookies() {
		if c.Name == CookieName {
			refreshed = c
		}
	}
	if refreshed == nil || refreshed.Value != newTok || !refreshed.HttpOnly || !refreshed.Secure {
		t.Fatalf("refresh Set-Cookie = %+v", refreshed)
	}

	// 2. Expired Referer token + valid refreshed cookie for same (ProjectID, Port) succeeds,
	// rewrites same-origin Referer without leaking token, and sets X-Forwarded-Proto: https.
	reqSub := httptest.NewRequest("POST", "/api/save", nil)
	reqSub.Host = "preview.repose.run"
	reqSub.Header.Set("Referer", "https://preview.repose.run/p/"+oldTok+"/settings?tab=1")
	reqSub.Header.Set("Cookie", CookieName+"="+newTok)
	recSub := httptest.NewRecorder()
	p.ServeHTTP(recSub, reqSub)
	if recSub.Code != http.StatusOK {
		t.Fatalf("expired Referer + matching cookie status = %d, want 200", recSub.Code)
	}
	if gotReferer != "http://127.0.0.1:3000/settings?tab=1" {
		t.Fatalf("rewritten same-origin Referer = %q, want http://127.0.0.1:3000/settings?tab=1", gotReferer)
	}
	if strings.Contains(gotReferer, oldTok) || strings.Contains(gotReferer, newTok) {
		t.Fatalf("Referer leaked token: %q", gotReferer)
	}
	if gotXFP != "https" {
		t.Fatalf("X-Forwarded-Proto = %q, want https", gotXFP)
	}

	// 3. Expired Referer token + valid cookie for a DIFFERENT port must still be rejected 401.
	reqMismatch := httptest.NewRequest("GET", "/api/save", nil)
	reqMismatch.Host = "preview.repose.run"
	reqMismatch.Header.Set("Referer", "https://preview.repose.run/p/"+oldTok+"/settings")
	reqMismatch.Header.Set("Cookie", CookieName+"="+otherPortTok)
	recMismatch := httptest.NewRecorder()
	p.ServeHTTP(recMismatch, reqMismatch)
	if recMismatch.Code != http.StatusUnauthorized {
		t.Fatalf("expired Referer + different-port cookie status = %d, want 401", recMismatch.Code)
	}
}

func TestProxyUpstreamHTTPSFallbackAndRecoveryToHTTP(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redir" {
			w.Header().Set("Location", "https://localhost:3000/app")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<h1>https-guest-ok</h1>")
	}))
	defer tlsSrv.Close()

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<h1>plain-http-guest-ok</h1>")
	}))
	defer httpSrv.Close()

	var mu sync.Mutex
	curTarget := tlsSrv.Listener.Addr().String()
	dialer := &fakeDialer{
		dialFn: func(ctx context.Context, _, _, _ string, _ int) (net.Conn, error) {
			mu.Lock()
			target := curTarget
			mu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, "tcp", target)
		},
	}

	signer := testSigner(t)
	tok, _, err := signer.Sign(sampleClaims(), 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p := NewProxy(ProxyConfig{Signer: signer, Dial: dialer})

	// 1. Plain HTTP hits self-signed HTTPS dev server -> falls back to HTTPS and caches it.
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/p/"+tok+"/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https-guest-ok") {
		t.Fatalf("HTTPS fallback status=%d body=%q", rec.Code, rec.Body.String())
	}
	if !p.isTargetHTTPS(sampleClaims()) {
		t.Fatal("expected target to be cached as HTTPS after fallback")
	}

	// 2. https://localhost:<port> Location header is rewritten under /p/<tok>.
	recRedir := httptest.NewRecorder()
	p.ServeHTTP(recRedir, httptest.NewRequest("GET", "/p/"+tok+"/redir", nil))
	if loc := recRedir.Header().Get("Location"); loc != "/p/"+tok+"/app" {
		t.Fatalf("HTTPS loopback redirect Location = %q, want /p/%s/app", loc, tok)
	}

	// 3. When user stops the HTTPS server and starts a plain HTTP server on the same port,
	// cached HTTPS recovers cleanly to HTTP.
	tlsSrv.Close()
	mu.Lock()
	curTarget = httpSrv.Listener.Addr().String()
	mu.Unlock()

	recHTTP := httptest.NewRecorder()
	p.ServeHTTP(recHTTP, httptest.NewRequest("GET", "/p/"+tok+"/", nil))
	if recHTTP.Code != http.StatusOK || !strings.Contains(recHTTP.Body.String(), "plain-http-guest-ok") {
		t.Fatalf("HTTP recovery status=%d body=%q", recHTTP.Code, recHTTP.Body.String())
	}
	if p.isTargetHTTPS(sampleClaims()) {
		t.Fatal("expected HTTPS cache entry cleared after recovering to plain HTTP")
	}
}
