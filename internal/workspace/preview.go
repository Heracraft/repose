package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	previewTokenTTL    = 60 * time.Minute
	previewCookieName  = "repose_preview_token"
	previewRefreshPath = "/_repose_preview_refresh"
	maxPreviewTokens   = 256
)

type previewToken struct {
	Token     string
	Machine   string
	Port      int
	ExpiresAt time.Time
}

// PreviewServer runs on a separate origin (e.g. 127.0.0.1:4174) so guest app
// JavaScript never shares cookies, localStorage, or API access with the
// workspace UI origin.
type PreviewServer struct {
	origin       string
	isExcludedFn func(port int) bool

	mu     sync.RWMutex
	tokens map[string]*previewToken

	transport *http.Transport
}

func dialLoopbackWithFallback(ctx context.Context, dialer *net.Dialer, addr string) (net.Conn, error) {
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err == nil {
		return conn, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	host, port, splitErr := net.SplitHostPort(addr)
	if splitErr != nil || host != "127.0.0.1" {
		return nil, err
	}
	conn6, err6 := dialer.DialContext(ctx, "tcp", net.JoinHostPort("::1", port))
	if err6 == nil {
		return conn6, nil
	}
	return nil, err
}

func NewPreviewServer(origin string, isExcludedFn func(port int) bool) *PreviewServer {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		origin = "http://127.0.0.1:4174"
	}
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &PreviewServer{
		origin:       origin,
		isExcludedFn: isExcludedFn,
		tokens:       make(map[string]*previewToken),
		transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialLoopbackWithFallback(ctx, dialer, addr)
			},
			MaxIdleConns:          64,
			IdleConnTimeout:       60 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			TLSClientConfig: &tls.Config{
				// Loopback-only connection to a local self-signed dev server (DECISIONS I-2750).
				InsecureSkipVerify: true, //nolint:gosec
			},
		},
	}
}

func (p *PreviewServer) Origin() string {
	return p.origin
}

// Mint creates a short-lived cryptographically random token for (machine, port),
// sweeping expired tokens on every call.
func (p *PreviewServer) Mint(machine string, port int) (PreviewMintResponse, error) {
	if !isSafeSlug(machine) {
		return PreviewMintResponse{}, errors.New("invalid machine slug")
	}
	if port < 1024 || port > 65535 {
		return PreviewMintResponse{}, errors.New("preview port must be between 1024 and 65535")
	}
	if excludedPlatformPorts[port] || (p.isExcludedFn != nil && p.isExcludedFn(port)) {
		return PreviewMintResponse{}, fmt.Errorf("port %d is reserved by the platform", port)
	}

	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return PreviewMintResponse{}, err
	}
	tok := hex.EncodeToString(raw[:])
	now := time.Now().UTC()
	exp := now.Add(previewTokenTTL)

	p.mu.Lock()
	for k, v := range p.tokens {
		if now.After(v.ExpiresAt) {
			delete(p.tokens, k)
		}
	}
	// Cap map size against burst minting.
	if len(p.tokens) >= maxPreviewTokens {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range p.tokens {
			if oldestKey == "" || v.ExpiresAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.ExpiresAt
			}
		}
		if oldestKey != "" {
			delete(p.tokens, oldestKey)
		}
	}
	p.tokens[tok] = &previewToken{
		Token:     tok,
		Machine:   machine,
		Port:      port,
		ExpiresAt: exp,
	}
	p.mu.Unlock()

	return PreviewMintResponse{
		URL:       fmt.Sprintf("%s/p/%s/", p.origin, tok),
		Token:     tok,
		ExpiresAt: exp.Format(time.RFC3339),
	}, nil
}

func (p *PreviewServer) lookup(tok string) (*previewToken, bool) {
	if tok == "" {
		return nil, false
	}
	now := time.Now().UTC()
	p.mu.RLock()
	entry, ok := p.tokens[tok]
	p.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if now.After(entry.ExpiresAt) {
		p.mu.Lock()
		delete(p.tokens, tok)
		p.mu.Unlock()
		return nil, false
	}
	return entry, true
}

// ServeHTTP handles both /p/<token>/... requests and root-relative asset/HMR
// requests scoped via Referer /p/<token>/ or isolated preview cookie.
func (p *PreviewServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var tok string
	var subPath string
	fromPrefix := false

	if strings.HasPrefix(r.URL.Path, "/p/") {
		rest := strings.TrimPrefix(r.URL.Path, "/p/")
		parts := strings.SplitN(rest, "/", 2)
		tok = parts[0]
		if len(parts) == 1 {
			if _, ok := p.lookup(tok); !ok {
				http.Error(w, "preview token expired or unknown", http.StatusNotFound)
				return
			}
			target := "/p/" + tok + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			return
		}
		subPath = "/" + parts[1]
		fromPrefix = true
	} else {
		// Resolve root-relative assets & HMR websockets per-preview using Referer first
		// (prevents multi-preview collision), then fallback to preview-origin cookie.
		tok = extractTokenFromReferer(r.Referer())
		if tok == "" {
			if c, err := r.Cookie(previewCookieName); err == nil {
				tok = c.Value
			}
		}
		subPath = r.URL.Path
		if subPath == "" {
			subPath = "/"
		}
	}

	entry, ok := p.lookup(tok)
	if !ok {
		// Allow an expired Referer token to continue seamlessly when the
		// isolated preview cookie carries a fresh valid token.
		if !fromPrefix {
			if c, err := r.Cookie(previewCookieName); err == nil && c.Value != "" {
				if cookieEntry, cok := p.lookup(c.Value); cok {
					entry = cookieEntry
					ok = true
				}
			}
		}
		if !ok {
			http.Error(w, "preview token expired or unknown", http.StatusNotFound)
			return
		}
	}

	if fromPrefix && subPath == previewRefreshPath {
		w.Header().Set("Cache-Control", "no-store")
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if u, err := url.Parse(origin); err == nil && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1") {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Add("Vary", "Origin")
			}
		}
		http.SetCookie(w, &http.Cookie{
			Name:     previewCookieName,
			Value:    entry.Token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		p.proxyWebSocket(w, r, entry.Port, subPath)
		return
	}

	targetURL := &url.URL{
		Scheme: "http",
		Host:   fmt.Sprintf("127.0.0.1:%d", entry.Port),
	}

	proxy := &httputil.ReverseProxy{
		Transport:     &localHTTPSFallbackTransport{base: p.transport},
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetURL)
			pr.Out.URL.Path = subPath
			pr.Out.URL.RawPath = ""
			pr.Out.Host = fmt.Sprintf("127.0.0.1:%d", entry.Port)
			stripWorkspaceCookies(pr.Out)
			if pr.Out.Header.Get("Origin") != "" {
				pr.Out.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", entry.Port))
			}
		},
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		resp.Header.Del("X-Frame-Options")
		resp.Header.Del("Content-Security-Policy")
		resp.Header.Del("Content-Security-Policy-Report-Only")

		if fromPrefix {
			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			if strings.Contains(ct, "text/html") || subPath == "/" {
				resp.Header.Add("Set-Cookie", (&http.Cookie{
					Name:     previewCookieName,
					Value:    entry.Token,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
				}).String())
			}
		}
		// Keep root-relative and loopback redirects scoped inside /p/<token>/.
		if loc := resp.Header.Get("Location"); loc != "" {
			resp.Header.Set("Location", rewriteLocalPreviewLocation(loc, entry.Token, entry.Port))
		}
		return nil
	}

	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, _ error) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		rw.Header().Set("Cache-Control", "no-store")
		rw.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(rw, `<!doctype html><html><head><meta charset="utf-8"><style>
body{font-family:Inter,system-ui,sans-serif;margin:0;padding:2rem;background:#fafafa;color:#18181b}
@media(prefers-color-scheme:dark){body{background:#09090b;color:#f4f4f5}p{color:#a1a1aa!important}}
h3{font-weight:500;font-size:.95rem;margin:0 0 .35rem}
p{color:#52525b;font-size:.825rem;margin:0}
</style></head><body>
<h3>Port %d is not responding</h3>
<p>Nothing answered on 127.0.0.1:%d on %s.</p>
</body></html>`, entry.Port, entry.Port, html.EscapeString(entry.Machine))
	}

	proxy.ServeHTTP(w, r)
}

func (p *PreviewServer) proxyWebSocket(w http.ResponseWriter, r *http.Request, port int, subPath string) {
	upstreamAddr := fmt.Sprintf("127.0.0.1:%d", port)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	upstream, err := dialLoopbackWithFallback(r.Context(), dialer, upstreamAddr)
	if err != nil {
		http.Error(w, "upstream port unreachable", http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, clientBRW, err := hj.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = clientConn.Close() }()

	// Build cleaned upgrade request to upstream.
	outReq := r.Clone(r.Context())
	outReq.URL.Path = subPath
	outReq.URL.RawPath = ""
	outReq.RequestURI = ""
	outReq.Host = upstreamAddr
	stripWorkspaceCookies(outReq)
	outReq.Header.Set("Origin", "http://"+upstreamAddr)

	if err := outReq.Write(upstream); err != nil {
		return
	}

	// Copy any buffered bytes already read on clientBRW, then pipe bidirectionally.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if clientBRW != nil && clientBRW.Reader.Buffered() > 0 {
			n := clientBRW.Reader.Buffered()
			_, _ = io.CopyN(upstream, clientBRW.Reader, int64(n))
		}
		_, _ = io.Copy(upstream, clientConn)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		upReader := bufio.NewReader(upstream)
		_, _ = io.Copy(clientConn, upReader)
		if tc, ok := clientConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func rewriteLocalPreviewLocation(loc, tok string, port int) string {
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
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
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

func extractTokenFromReferer(ref string) string {
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/p/") {
		return ""
	}
	rest := strings.TrimPrefix(u.Path, "/p/")
	tok, _, _ := strings.Cut(rest, "/")
	return tok
}

func stripWorkspaceCookies(req *http.Request) {
	cookies := req.Cookies()
	if len(cookies) == 0 {
		return
	}
	req.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name == previewCookieName || strings.HasPrefix(c.Name, "repose_") || strings.HasPrefix(c.Name, "__Host-repose") {
			continue
		}
		req.AddCookie(c)
	}
}

type localHTTPSFallbackTransport struct {
	base *http.Transport
}

func (t *localHTTPSFallbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	if req.URL.Scheme != "http" || !replayable {
		return resp, err
	}
	shouldRetry := false
	if err != nil {
		msg := strings.ToLower(err.Error())
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(msg, "malformed http") {
			shouldRetry = true
		}
	} else if resp.StatusCode == http.StatusBadRequest && resp.Body != nil {
		peek, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if isPlainHTTPToHTTPSHint(peek) {
			_ = resp.Body.Close()
			shouldRetry = true
		} else {
			resp.Body = struct {
				io.Reader
				io.Closer
			}{
				Reader: io.MultiReader(bytes.NewReader(peek), resp.Body),
				Closer: resp.Body,
			}
		}
	}
	if !shouldRetry {
		return resp, err
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "https"
	if req.GetBody != nil {
		body, berr := req.GetBody()
		if berr != nil {
			return resp, err
		}
		clone.Body = body
	}
	resp2, err2 := t.base.RoundTrip(clone)
	if err2 == nil {
		return resp2, nil
	}
	if err == nil {
		return nil, err2
	}
	return resp, err
}
