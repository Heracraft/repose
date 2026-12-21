// Package preview serves the HTTPS preview proxy on the edge's :443
// (docs/workstreams/06-gateway-edge.md §5.8, DECISIONS I-2087).
//
// Option A1 isolates guest app previews on preview.repose.run/p/<token>/
// using stateless HMAC-SHA256 tokens (internal/previewtoken) verified offline
// at the edge and dialled to 127.0.0.1:<port> over the gateway's pooled SSH
// connection to the guest. The legacy wildcard-hostname parser and stub
// handler remain intact for non-preview hostnames.
package preview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/previewtoken"
)

// ErrNotImplemented is returned by the legacy wildcard-host Authenticate stub.
var ErrNotImplemented = errors.New("previews are not enabled yet")

const (
	// DefaultFrameAncestors is the CSP frame-ancestors policy when none is configured.
	DefaultFrameAncestors = "https://repose.run"
	// CookieName stores the active preview token for root-relative subresources
	// and WebSocket upgrades (e.g. Vite HMR) loaded from an embedded preview.
	CookieName = "repose_preview_token"

	// DefaultIdleTimeout closes idle preview WebSockets after this duration.
	DefaultIdleTimeout = 10 * time.Minute
	// DefaultMaxWSLifetime is the hard cap on any preview WebSocket session.
	DefaultMaxWSLifetime = 4 * time.Hour
	// DefaultMaxBytes caps bytes transferred by a single preview request or WebSocket.
	DefaultMaxBytes int64 = 256 << 20

	maxRequestBodyBytes   int64 = 64 << 20
	dialTimeout                 = 10 * time.Second
	wsHandshakeTimeout          = 15 * time.Second
	responseHeaderTimeout       = 30 * time.Second
)

// Target is a parsed legacy preview host: the guest port and the label that
// names the project. The label is not split into a slug and a handle: both
// may contain dashes, so `3000-todo-app-hera-craft` has more than one
// reading and a split would let one user's project answer for another's
// preview (I-438).
type Target struct {
	Port  int
	Label string
}

// hostRe matches `<port>-<label>.repose.run`: the port is 1-5
// digits, the label one [a-z0-9-] run that starts and ends with a letter
// or digit.
var hostRe = regexp.MustCompile(`^([0-9]{1,5})-([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)\.repose\.run$`)

// Route parses a legacy preview hostname into its port and label. Port 0 and
// ports above 65535 are rejected.
func Route(host string) (Target, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i] // strip any :port the client sent
	}
	m := hostRe.FindStringSubmatch(host)
	if m == nil {
		return Target{}, fmt.Errorf("preview host %q is not <port>-<name>.repose.run", host)
	}
	port, err := strconv.Atoi(m[1])
	if err != nil || port < 1 || port > 65535 {
		return Target{}, fmt.Errorf("preview host %q: port out of range", host)
	}
	return Target{Port: port, Label: m[2]}, nil
}

// Authenticate is the legacy wildcard-host stub.
func Authenticate(r *http.Request) (userID string, err error) {
	return "", ErrNotImplemented
}

// disabledPage is what the stub serves on every path but /healthz.
const disabledPage = `<!doctype html>
<title>repose previews</title>
<h1>Previews are not enabled yet</h1>
<p>Per-project preview URLs are on the roadmap. Use <code>repose open &lt;port&gt;</code>
to reach a dev server over SSH in the meantime.</p>
`

// Handler is the stub's HTTP handler: /healthz for the load path and a
// static page everywhere else.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := Route(r.Host); err == nil {
			if _, aerr := Authenticate(r); errors.Is(aerr, ErrNotImplemented) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(disabledPage))
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(disabledPage))
	})
	return mux
}

// GuestDialer opens a TCP stream to 127.0.0.1:<port> inside a guest over the
// gateway's pooled SSH connection (implemented by *gateway.Gateway).
type GuestDialer interface {
	DialGuestPort(ctx context.Context, projectID, login, guestIP string, port int) (net.Conn, error)
}

// DedicatedGuestDialer is optionally implemented by a GuestDialer (such as
// *gateway.Gateway) to open a dedicated, uncached SSH connection for
// long-lived preview WebSockets so pooled-connection sweeps cannot cut an
// active HMR session.
type DedicatedGuestDialer interface {
	DialGuestPortDedicated(ctx context.Context, projectID, login, guestIP string, port int) (net.Conn, error)
}

// ProxyConfig configures the Option A1 edge preview proxy.
type ProxyConfig struct {
	Signer         *previewtoken.Signer // nil = fail-closed (503 disabled page)
	Dial           GuestDialer
	FrameAncestors string // default "https://repose.run"
	Log            *slog.Logger
	Clock          func() time.Time
	IdleTimeout    time.Duration // optional; defaults to DefaultIdleTimeout
	MaxWSLifetime  time.Duration // optional; defaults to DefaultMaxWSLifetime
	MaxBytes       int64         // optional; defaults to DefaultMaxBytes
}

// Proxy verifies signed preview tokens offline and proxies HTTP/1.1 and
// WebSocket traffic to the target guest loopback port (DECISIONS I-2087).
type Proxy struct {
	signer         *previewtoken.Signer
	dial           GuestDialer
	frameAncestors string
	log            *slog.Logger
	clock          func() time.Time
	idleTimeout    time.Duration
	maxWSLifetime  time.Duration
	maxBytes       int64
}

// NewProxy constructs an Option A1 isolated preview proxy.
func NewProxy(cfg ProxyConfig) *Proxy {
	fa := strings.TrimSpace(cfg.FrameAncestors)
	if fa == "" {
		fa = DefaultFrameAncestors
	}
	log := cfg.Log
	if log == nil {
		log = obs.Nop(obs.ComponentGateway)
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	idle := cfg.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	maxWSLifetime := cfg.MaxWSLifetime
	if maxWSLifetime <= 0 {
		maxWSLifetime = DefaultMaxWSLifetime
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	return &Proxy{
		signer:         cfg.Signer,
		dial:           cfg.Dial,
		frameAncestors: fa,
		log:            log,
		clock:          clock,
		idleTimeout:    idle,
		maxWSLifetime:  maxWSLifetime,
		maxBytes:       maxBytes,
	}
}

func (p *Proxy) now() time.Time {
	return p.clock().UTC()
}

const (
	unconfiguredPage = `<!doctype html>
<title>repose previews</title>
<h1>Previews are unavailable</h1>
<p>Preview signing is not configured on this edge.</p>
`
	expiredPage = `<!doctype html>
<title>Preview link expired</title>
<h1>Preview link expired</h1>
<p>Open the preview from Workspace to issue a new link.</p>
`
)

func (p *Proxy) setSecurityHeaders(h http.Header) {
	h.Del("X-Frame-Options")
	h.Del("Content-Security-Policy")
	h.Del("Content-Security-Policy-Report-Only")
	h.Set("Content-Security-Policy", "frame-ancestors "+p.frameAncestors)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
}

func (p *Proxy) writeErrorPage(w http.ResponseWriter, status int, body string) {
	p.setSecurityHeaders(w.Header())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// ServeHTTP handles requests directed to PREVIEW_HOST.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if p.signer == nil || p.dial == nil {
		p.writeErrorPage(w, http.StatusServiceUnavailable, unconfiguredPage)
		return
	}

	start := p.now()
	tok, subpath, fromPathPrefix, needsSlashRedirect := extractTokenAndPath(r)
	if tok == "" {
		p.writeErrorPage(w, http.StatusUnauthorized, expiredPage)
		return
	}

	claims, err := p.signer.Verify(tok, start)
	if err != nil {
		p.log.Info("preview token rejected", "event", "preview_auth_fail", "status", http.StatusUnauthorized)
		p.writeErrorPage(w, http.StatusUnauthorized, expiredPage)
		return
	}

	if needsSlashRedirect {
		p.setSecurityHeaders(w.Header())
		w.Header().Set("Cache-Control", "no-store")
		target := "/p/" + tok + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}

	if isWebSocketUpgrade(r) {
		p.proxyWebSocket(w, r, claims, subpath, start)
		return
	}

	p.proxyHTTP(w, r, claims, tok, subpath, fromPathPrefix, start)
}

// extractTokenAndPath resolves the preview token and upstream subpath.
//
// Paths under /p/<token>/... carry the token directly. Non-/p/ paths (such as
// root-relative assets, /@vite/client, and HMR WebSockets) extract the token
// from the Referer header's /p/<token>/... prefix first, then fall back to the
// repose_preview_token cookie.
func extractTokenAndPath(r *http.Request) (token, subpath string, fromPathPrefix, needsSlashRedirect bool) {
	path := r.URL.Path
	if strings.HasPrefix(path, "/p/") {
		rest := path[len("/p/"):]
		tok, tail, hasSlash := strings.Cut(rest, "/")
		if tok == "" {
			return "", "", true, false
		}
		if !hasSlash {
			return tok, "/", true, true
		}
		return tok, "/" + tail, true, false
	}

	if path == "" {
		path = "/"
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		if refTok := tokenFromReferer(ref); refTok != "" {
			return refTok, path, false, false
		}
	}
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		return c.Value, path, false, false
	}
	return "", path, false, false
}

func tokenFromReferer(ref string) string {
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/p/") {
		return ""
	}
	tok, _, _ := strings.Cut(u.Path[len("/p/"):], "/")
	return tok
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
}

func isReposeCookie(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == strings.ToLower(CookieName) ||
		strings.HasPrefix(lower, "repose_") ||
		strings.HasPrefix(lower, "__host-repose") ||
		strings.HasPrefix(lower, "__secure-repose")
}

// sanitizeSetCookies drops any guest Set-Cookie naming a repose cookie and
// strips Domain from all remaining cookies so guest apps on preview.repose.run
// can only set host-only cookies and never toss cookies onto parent domains.
func sanitizeSetCookies(h http.Header) {
	raw := h.Values("Set-Cookie")
	if len(raw) == 0 {
		return
	}
	cookies := (&http.Response{Header: http.Header{"Set-Cookie": raw}}).Cookies()
	h.Del("Set-Cookie")
	for _, c := range cookies {
		if c.Name == "" || isReposeCookie(c.Name) {
			continue
		}
		c.Domain = ""
		if v := c.String(); v != "" {
			h.Add("Set-Cookie", v)
		}
	}
}

func sanitizeHeaderValue(v string) string {
	v = strings.TrimSpace(v)
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return v
}

// rewritePreviewLocation rewrites guest root-relative and loopback redirects
// back under /p/<tok>, while guarding against protocol-relative redirects
// (//evil.com or /\evil.com) and preserving valid guest /p/... routes.
func rewritePreviewLocation(loc, tok string, port int) string {
	trimmed := strings.TrimSpace(loc)
	if trimmed == "" {
		return loc
	}
	prefix := "/p/" + tok
	if trimmed == prefix || strings.HasPrefix(trimmed, prefix+"/") || strings.HasPrefix(trimmed, prefix+"?") {
		return loc
	}
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, `/\`) {
		return loc
	}
	if strings.HasPrefix(trimmed, "/") {
		return prefix + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return loc
	}
	host := strings.ToLower(u.Hostname())
	if (host != "127.0.0.1" && host != "localhost" && host != "::1") || u.Port() != strconv.Itoa(port) {
		return loc
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if strings.HasPrefix(p, "//") || strings.HasPrefix(p, `/\`) {
		return loc
	}
	out := prefix + p
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.Fragment
	}
	return out
}

func sanitizeRequestHeaders(h http.Header, targetHost string) {
	h.Del("Referer")
	h.Del("Host")
	if h.Get("Origin") != "" {
		h.Set("Origin", "http://"+targetHost)
	}
	stripReposeCookies(h)
}

func stripReposeCookies(h http.Header) {
	rawCookies := h.Values("Cookie")
	if len(rawCookies) == 0 {
		return
	}
	req := &http.Request{Header: http.Header{"Cookie": rawCookies}}
	cookies := req.Cookies()
	h.Del("Cookie")
	var kept []string
	for _, c := range cookies {
		if isReposeCookie(c.Name) {
			continue
		}
		kept = append(kept, c.Name+"="+c.Value)
	}
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

func (p *Proxy) proxyHTTP(w http.ResponseWriter, r *http.Request, claims previewtoken.Claims, tok, subpath string, fromPathPrefix bool, start time.Time) {
	if r.ContentLength > maxRequestBodyBytes {
		p.writeErrorPage(w, http.StatusRequestEntityTooLarge, "<!doctype html>\n<title>Request too large</title>\n<h1>Request too large</h1>\n<p>Request body exceeds the 64 MiB preview limit.</p>\n")
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	}

	targetHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(claims.Port))
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return p.dial.DialGuestPort(dctx, claims.ProjectID, claims.Login, claims.GuestIP, claims.Port)
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}

	var statusCode int
	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = targetHost
			pr.Out.URL.Path = subpath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = r.URL.RawQuery
			pr.Out.Host = targetHost
			sanitizeRequestHeaders(pr.Out.Header, targetHost)
		},
		ModifyResponse: func(resp *http.Response) error {
			statusCode = resp.StatusCode
			p.setSecurityHeaders(resp.Header)
			sanitizeSetCookies(resp.Header)

			if fromPathPrefix && (subpath == "/" || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html")) {
				maxAge := int(claims.Exp - p.now().Unix())
				if maxAge < 1 {
					maxAge = 1
				}
				cookie := &http.Cookie{
					Name:     CookieName,
					Value:    tok,
					Path:     "/",
					MaxAge:   maxAge,
					HttpOnly: true,
					Secure:   true,
					SameSite: http.SameSiteLaxMode,
				}
				resp.Header.Add("Set-Cookie", cookie.String())
			}

			if loc := resp.Header.Get("Location"); loc != "" {
				resp.Header.Set("Location", rewritePreviewLocation(loc, tok, claims.Port))
			}

			if p.maxBytes > 0 && resp.Body != nil {
				resp.Body = &limitedReadCloser{rc: resp.Body, left: p.maxBytes}
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			var maxErr *http.MaxBytesError
			if errors.As(proxyErr, &maxErr) {
				statusCode = http.StatusRequestEntityTooLarge
				p.writeErrorPage(rw, http.StatusRequestEntityTooLarge, "<!doctype html>\n<title>Request too large</title>\n<h1>Request too large</h1>\n<p>Request body exceeds the 64 MiB preview limit.</p>\n")
				return
			}
			if req.Context().Err() != nil {
				return
			}
			statusCode = http.StatusBadGateway
			body := fmt.Sprintf("<!doctype html>\n<title>Preview server not listening</title>\n<h1>Preview server not listening</h1>\n<p>Nothing answered on port %d in this machine.</p>\n", claims.Port)
			p.writeErrorPage(rw, http.StatusBadGateway, body)
		},
	}

	rp.ServeHTTP(w, r)
	p.log.Debug("preview request",
		"event", "preview_http",
		"project_id", claims.ProjectID,
		"port", claims.Port,
		"status", statusCode,
		"duration_ms", p.now().Sub(start).Milliseconds(),
	)
}

func (p *Proxy) proxyWebSocket(w http.ResponseWriter, r *http.Request, claims previewtoken.Claims, subpath string, start time.Time) {
	maxLifetime := p.maxWSLifetime
	if claims.Exp > 0 {
		untilExp := time.Unix(claims.Exp, 0).Sub(p.now())
		if untilExp <= 0 {
			p.writeErrorPage(w, http.StatusUnauthorized, expiredPage)
			return
		}
		if maxLifetime <= 0 || untilExp < maxLifetime {
			maxLifetime = untilExp
		}
	}

	dctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	var (
		guestConn net.Conn
		err       error
	)
	if dd, ok := p.dial.(DedicatedGuestDialer); ok {
		guestConn, err = dd.DialGuestPortDedicated(dctx, claims.ProjectID, claims.Login, claims.GuestIP, claims.Port)
	} else {
		guestConn, err = p.dial.DialGuestPort(dctx, claims.ProjectID, claims.Login, claims.GuestIP, claims.Port)
	}
	cancel()
	if err != nil {
		p.log.Info("preview websocket dial failed",
			"event", "preview_ws_dial_fail",
			"project_id", claims.ProjectID,
			"port", claims.Port,
			"status", http.StatusBadGateway,
			"duration_ms", p.now().Sub(start).Milliseconds(),
		)
		body := fmt.Sprintf("<!doctype html>\n<title>Preview server not listening</title>\n<h1>Preview server not listening</h1>\n<p>Nothing answered on port %d in this machine.</p>\n", claims.Port)
		p.writeErrorPage(w, http.StatusBadGateway, body)
		return
	}
	defer func() { _ = guestConn.Close() }()

	targetHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(claims.Port))
	upReq := r.Clone(context.Background())
	upReq.Proto = "HTTP/1.1"
	upReq.ProtoMajor = 1
	upReq.ProtoMinor = 1
	upReq.Host = targetHost
	upReq.RequestURI = ""
	upReq.URL = &url.URL{
		Path:     subpath,
		RawQuery: r.URL.RawQuery,
	}
	sanitizeRequestHeaders(upReq.Header, targetHost)

	// Enforce a bounded handshake timeout via timer because SSH direct-tcpip
	// channels do not implement SetDeadline.
	var handshakeMu sync.Mutex
	handshakeDone := false
	handshakeTimer := time.AfterFunc(wsHandshakeTimeout, func() {
		handshakeMu.Lock()
		defer handshakeMu.Unlock()
		if !handshakeDone {
			_ = guestConn.Close()
		}
	})
	stopHandshakeTimer := func() {
		handshakeTimer.Stop()
		handshakeMu.Lock()
		handshakeDone = true
		handshakeMu.Unlock()
	}

	if err := upReq.Write(guestConn); err != nil {
		stopHandshakeTimer()
		body := fmt.Sprintf("<!doctype html>\n<title>Preview server not listening</title>\n<h1>Preview server not listening</h1>\n<p>Nothing answered on port %d in this machine.</p>\n", claims.Port)
		p.writeErrorPage(w, http.StatusBadGateway, body)
		return
	}

	guestBr := bufio.NewReader(guestConn)
	resp, err := http.ReadResponse(guestBr, upReq)
	stopHandshakeTimer()
	if err != nil {
		body := fmt.Sprintf("<!doctype html>\n<title>Preview error</title>\n<h1>WebSocket upgrade failed</h1>\n<p>Port %d did not complete the WebSocket upgrade.</p>\n", claims.Port)
		p.writeErrorPage(w, http.StatusBadGateway, body)
		return
	}
	accept := sanitizeHeaderValue(resp.Header.Get("Sec-WebSocket-Accept"))
	if resp.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Upgrade")), "websocket") || accept == "" {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		body := fmt.Sprintf("<!doctype html>\n<title>Preview error</title>\n<h1>WebSocket upgrade failed</h1>\n<p>Port %d refused the WebSocket upgrade.</p>\n", claims.Port)
		p.writeErrorPage(w, http.StatusBadGateway, body)
		return
	}
	sanitizeSetCookies(resp.Header)

	rc := http.NewResponseController(w)
	// Clear sideServer's HTTP read/write deadlines before hijacking so
	// long-lived HMR WebSockets do not get cut after 60s/90s.
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})

	clientConn, clientBuf, err := rc.Hijack()
	if err != nil {
		p.writeErrorPage(w, http.StatusInternalServerError, "<!doctype html>\n<title>Preview error</title>\n<h1>WebSocket upgrade failed</h1>\n")
		return
	}
	defer func() { _ = clientConn.Close() }()
	_ = clientConn.SetDeadline(time.Time{})

	var hdr strings.Builder
	hdr.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	hdr.WriteString("Upgrade: websocket\r\n")
	hdr.WriteString("Connection: Upgrade\r\n")
	hdr.WriteString("Sec-WebSocket-Accept: " + accept + "\r\n")
	if proto := sanitizeHeaderValue(resp.Header.Get("Sec-WebSocket-Protocol")); proto != "" {
		hdr.WriteString("Sec-WebSocket-Protocol: " + proto + "\r\n")
	}
	if ext := sanitizeHeaderValue(resp.Header.Get("Sec-WebSocket-Extensions")); ext != "" {
		hdr.WriteString("Sec-WebSocket-Extensions: " + ext + "\r\n")
	}
	for _, sc := range resp.Header.Values("Set-Cookie") {
		if cleanSC := sanitizeHeaderValue(sc); cleanSC != "" {
			hdr.WriteString("Set-Cookie: " + cleanSC + "\r\n")
		}
	}
	hdr.WriteString("\r\n")
	if _, err := io.WriteString(clientConn, hdr.String()); err != nil {
		return
	}

	if n := clientBuf.Reader.Buffered(); n > 0 {
		if _, err := io.CopyN(guestConn, clientBuf.Reader, int64(n)); err != nil {
			return
		}
	}

	pipeWithLimits(r.Context(), clientConn, &bufferedConn{Conn: guestConn, r: guestBr}, p.idleTimeout, p.maxBytes, maxLifetime)

	p.log.Debug("preview websocket closed",
		"event", "preview_ws_close",
		"project_id", claims.ProjectID,
		"port", claims.Port,
		"duration_ms", p.now().Sub(start).Milliseconds(),
	)
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func pipeWithLimits(ctx context.Context, a, b net.Conn, idleTimeout time.Duration, maxBytes int64, maxLifetime time.Duration) {
	done := make(chan struct{})
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}
	var lastActive atomic.Int64
	lastActive.Store(time.Now().UnixNano())
	var totalBytes atomic.Int64

	go func() {
		var idleTicker *time.Ticker
		var idleCh <-chan time.Time
		if idleTimeout > 0 {
			check := idleTimeout / 4
			if check > 30*time.Second {
				check = 30 * time.Second
			}
			if check < 10*time.Millisecond {
				check = 10 * time.Millisecond
			}
			idleTicker = time.NewTicker(check)
			defer idleTicker.Stop()
			idleCh = idleTicker.C
		}
		var lifeTimer *time.Timer
		var lifeCh <-chan time.Time
		if maxLifetime > 0 {
			lifeTimer = time.NewTimer(maxLifetime)
			defer lifeTimer.Stop()
			lifeCh = lifeTimer.C
		}
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				closeBoth()
				return
			case <-lifeCh:
				closeBoth()
				return
			case <-idleCh:
				if time.Since(time.Unix(0, lastActive.Load())) >= idleTimeout {
					closeBoth()
					return
				}
			}
		}
	}()

	copyDir := func(dst, src net.Conn) {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				lastActive.Store(time.Now().UnixNano())
				if maxBytes > 0 && totalBytes.Add(int64(n)) > maxBytes {
					closeBoth()
					return
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					closeBoth()
					return
				}
				lastActive.Store(time.Now().UnixNano())
			}
			if rerr != nil {
				closeBoth()
				return
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		copyDir(b, a)
	}()
	go func() {
		defer wg.Done()
		copyDir(a, b)
	}()
	wg.Wait()
	close(done)
}

type limitedReadCloser struct {
	rc   io.ReadCloser
	left int64
}

func (l *limitedReadCloser) Read(p []byte) (int, error) {
	if l.left <= 0 {
		var probe [1]byte
		n, err := l.rc.Read(probe[:])
		if n > 0 {
			return 0, errors.New("preview response exceeds size limit")
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.rc.Read(p)
	l.left -= int64(n)
	return n, err
}

func (l *limitedReadCloser) Close() error {
	return l.rc.Close()
}
