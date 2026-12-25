package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/vsockrpc"
)

// HeaderConnector carries the connector's name on the relayed path
// (vsock-guestd.md "Guest-initiated vsock").
const HeaderConnector = "Repose-Connector"

// netConn is a connection to hostd.
type netConn = net.Conn

// HostCID is the host's vsock context id.
const HostCID = 2

// Dial retry (proposal §4.6): once a second for up to 10 s, then
// proxy_unreachable.
var (
	dialEvery = 1 * time.Second
	dialFor   = 10 * time.Second
)

// discoveryCounter counts the OAuth discovery requests guestd answered
// 404 (proposal §8.5 reads it through the log line).
type discoveryCounter struct{ n atomic.Int64 }

// DiscoveryHits is how many OAuth discovery requests guestd answered 404
// since it started.
func (h *Handler) DiscoveryHits() int64 { return h.discovery.n.Load() }

// listenRetry is how often a failed bind of 9228 is tried again.
var listenRetry = 5 * time.Second

var loopbacks = []string{"127.0.0.1", "::1"}

// Serve listens on 127.0.0.1:9228 and [::1]:9228 until ctx ends. A bind
// that fails (the port held for a moment, no IPv6 loopback yet) is tried
// again every listenRetry rather than given up until guestd restarts.
func (h *Handler) Serve(ctx context.Context) error {
	errs := make(chan error, 2)
	for _, addr := range loopbacks {
		go func(addr string) {
			warned := false
			for {
				ln, err := h.inherited(addr), error(nil)
				if ln == nil {
					ln, err = net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(connectors.GuestPort)))
				}
				if err == nil {
					errs <- h.ServeListener(ctx, ln)
					return
				}
				if !warned {
					h.log.Warn("connector listener not bound; trying again", "event", "listen", "listener", "connectors", "loopback", addr)
					warned = true
				}
				select {
				case <-ctx.Done():
					errs <- nil
					return
				case <-time.After(listenRetry):
				}
			}
		}(addr)
	}
	if err := <-errs; err != nil {
		return err
	}
	return <-errs
}

// fromABrowser reports whether a request comes from a web page rather
// than a program on the machine: a Host that is not a loopback name (DNS
// rebinding), an Origin that is not loopback, or a Sec-Fetch-Site other
// than same-origin or none. The agents drive a browser on this loopback,
// and a page must not spend a connector's credential (MCP's "validate
// Origin").
func fromABrowser(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return true
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return true
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil {
			return true
		}
		switch u.Hostname() {
		case "127.0.0.1", "localhost", "::1":
		default:
			return true
		}
	}
	return false
}

// ServeListener serves the HTTP path on ln (tests pass their own).
func (h *Handler) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	h.serving(ln, srv)
	go func() {
		<-ctx.Done()
		if !h.handedOver() { // else Drain ends it, once its calls are over
			_ = srv.Close()
		}
	}()
	h.log.Info("connector listener up", "event", "listen", "listener", "connectors")
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// answer writes the plain error of proposal §8.3 as {"error", "message"},
// naming the connector's accepted scopes on no_grant and grant_ended from
// delivered metadata (falling back to Lookup for older APIs; DECISIONS I-2088,
// I-2097).
func answer(w http.ResponseWriter, e Entry, code, host string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(connectors.HTTPStatus(code))
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": code, "message": connectors.MessageForEntry(e.guestEntry(), code, e.Name, host)})
}

// ServeHTTP is /<name>/<path>, plus HTTP CONNECT for the GitHub multi-org proxy.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		h.handed.tunnels.Add(1)
		defer h.handed.tunnels.Done()
		h.serveConnect(w, r)
		return
	}
	start := time.Now()
	rawPath := r.URL.EscapedPath()
	name, rest, _ := strings.Cut(strings.TrimPrefix(rawPath, "/"), "/")
	rest = "/" + rest
	if rawPath == "" || !connectors.ValidName(name) {
		http.NotFound(w, r)
		return
	}
	_, plainRest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	plainRest = "/" + plainRest
	if fromABrowser(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"forbidden","message":"Requests from a web page are refused here."}`+"\n")
		h.log.Info("connector request from a web page refused", "event", "connector_request", "outcome", "browser_refused")
		return
	}
	e, ok, ended := h.lookup(name)
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not_found", "message": "This machine has no connector named " + name + "."})
		return
	}
	// Discovery first: no agent or script starts OAuth against a
	// connector, grant or not (proposal §8.2 rule 2, DECISIONS I-1850).
	if connectors.OAuthPath(rest) || connectors.OAuthPath(plainRest) {
		h.discovery.n.Add(1)
		h.log.Info("oauth discovery refused", "event", "connector_request", "connector_id", e.ID, "outcome", "discovery_404")
		http.NotFound(w, r)
		return
	}
	outcome, status := h.route(w, r, e, ended, rest)
	if status > 0 && status < 400 {
		h.record(e.Name, "", status)
	}
	h.log.Info("connector request", "event", "connector_request", "connector_id", e.ID, "kind", e.Kind,
		"outcome", outcome, "status", status, "duration_ms", time.Since(start).Milliseconds())
}

// route answers the grant checks locally and sends the rest on.
func (h *Handler) route(w http.ResponseWriter, r *http.Request, e Entry, ended bool, rest string) (string, int) {
	refuse := func(code string) (string, int) {
		h.recordFor(e.Name, code)
		answer(w, e, code, "")
		return code, connectors.HTTPStatus(code)
	}
	switch {
	case e.State == connectors.StateNotOnThisHost && e.relayed():
		return refuse(connectors.ErrNotOnThisHost)
	case e.State == connectors.StateBroken:
		return refuse(connectors.ErrConnectorBroken)
	case e.Grant == connectors.GrantPending:
		return refuse(connectors.ErrGrantPending)
	case e.Grant != connectors.GrantLive && ended:
		return refuse(connectors.ErrGrantEnded)
	case e.Grant != connectors.GrantLive:
		return refuse(connectors.ErrNoGrant)
	case e.GrantExpires > 0 && h.now().Unix() >= e.GrantExpires:
		return refuse(connectors.ErrGrantEnded)
	}
	switch {
	case e.relayed():
		if connectors.Kind(e.Kind) == connectors.KindAzure && (rest == "/msi/token" || strings.HasPrefix(rest, "/msi/token/")) {
			return h.serveAzureMSI(w, r, e)
		}
		if !e.HasSealed {
			return refuse(connectors.ErrNoGrant)
		}
		return h.relay(w, r, e, rest)
	case e.Transport == string(connectors.TransportDirect):
		if e.DirectOrigin == "" {
			return refuse(connectors.ErrProxyUnreachable)
		}
		return h.direct(w, r, e, rest)
	}
	// A local server that talks to its provider itself (AWS) has no HTTP
	// path here.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "not_found", "message": "The " + e.Name + " connector has no HTTP path on this machine; use its MCP server."})
	return "no_http_path", http.StatusNotFound
}

// stripped reports whether a header from the caller is dropped before
// guestd adds its own (proposal §4.1).
func stripped(k string) bool {
	ck := http.CanonicalHeaderKey(k)
	for _, s := range connectors.StripHeaders {
		if strings.HasSuffix(s, "-") {
			if strings.HasPrefix(ck, s) {
				return true
			}
		} else if ck == s {
			return true
		}
	}
	switch ck {
	case "Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Host":
		return true
	}
	return false
}

// copyRequestHeaders copies what the caller sent minus the stripped
// headers.
func copyRequestHeaders(dst, src http.Header) {
	for k, vs := range src {
		if stripped(k) {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// passResponse writes resp to w: never a 401 and never WWW-Authenticate
// (proposal §8.2 rule 3), and a streamed body flushed as it comes, since
// MCP replies are server-sent events. It returns the failure it passed:
// the proxy's code from an {"error"} body, forbidden for another 403,
// upstream_error for a 5xx, "" for anything else.
func passResponse(w http.ResponseWriter, resp *http.Response, before func(code string)) string {
	code := ""
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.Header.Get("X-Repose-Error") == "scope_denied" {
			// Narrow scope denial carries an Azure-compatible message the agent
			// should read verbatim rather than being overwritten by a generic
			// last-failure rewrite in mcpshim.
			resp.Body = io.NopCloser(bytes.NewReader(b))
		} else {
			var e struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(b, &e) == nil && e.Error != "" && len(e.Error) <= 64 {
				code = e.Error
			}
			switch {
			case code != "":
			case resp.StatusCode == http.StatusForbidden:
				// Azure ARM returns {"error":{"code":"AuthorizationFailed",...}}
				// for RBAC denials; only stamp generic forbidden when there is
				// no structured provider error object.
				var obj struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if json.Unmarshal(b, &obj) != nil || obj.Error.Code == "" {
					code = ErrForbidden
				}
			case resp.StatusCode >= 500:
				code = ErrUpstreamError
			}
			resp.Body = io.NopCloser(bytes.NewReader(b))
		}
	}
	// Recorded before the answer leaves: the local server that reads it
	// returns to the shim at once, and the shim reads the record then.
	before(code)
	for k, vs := range resp.Header {
		ck := http.CanonicalHeaderKey(k)
		if ck == "Www-Authenticate" || ck == "Connection" || ck == "Keep-Alive" || ck == "Transfer-Encoding" || ck == "Content-Length" {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	fl, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return code
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if err != nil {
			return code
		}
	}
}

// Codes guestd records for a connector beside the agent-facing ones of
// internal/connectors: the proxy's refusal of a request whose credential
// works, and a provider that answered with a server error.
const (
	ErrForbidden     = "forbidden"
	ErrUpstreamError = "upstream_error"
)

// LastFailureFile is <name>/last-failure: the code of the connector's
// last failed request and when, {"code", "at"} (Unix ms), removed by the
// next request that works. The shim reads it to tell an agent behind a
// local server (mcp-grafana drops guestd's answer and prints a Go struct)
// what went wrong in plain words.
const LastFailureFile = "last-failure"

// LastFailure is that file.
type LastFailure struct {
	Code string `json:"code"`
	At   int64  `json:"at"`
}

// record keeps or clears the connector's last failure.
func (h *Handler) record(name, code string, status int) {
	p := filepath.Join(h.Dir(), name, LastFailureFile)
	if code == "" {
		if status > 0 && status < 400 {
			if _, err := os.Stat(p); err == nil {
				_ = os.Remove(p)
			}
		}
		return
	}
	b, _ := json.Marshal(LastFailure{Code: code, At: h.now().UnixMilli()})
	if err := sysdep.WriteFileAtomic(p, b, 0o644, 0, 0); err != nil {
		h.log.Warn("connector failure not recorded", "event", "connector_request", "error_code", sysdep.CodeOf(err))
	}
}

// recordFor keeps code as the connector's last failure, when it is one;
// called before the answer is written.
func (h *Handler) recordFor(name, code string) {
	if failureCodes[code] {
		h.record(name, code, 0)
	}
}

// failureCodes are the outcomes record keeps.
var failureCodes = map[string]bool{
	connectors.ErrNoGrant: true, connectors.ErrGrantPending: true, connectors.ErrConnectorBroken: true,
	connectors.ErrGrantEnded: true, connectors.ErrProxyUnreachable: true, connectors.ErrUpstreamUnreachable: true,
	connectors.ErrNotOnThisHost: true, ErrForbidden: true, ErrUpstreamError: true, "upstream_401": true,
}

// relay sends the request to hostd over vsock: path /r/<connector
// id>/<path>, the sealed child in Repose-Sealed, none of the caller's
// Authorization, Cookie, Proxy-* or Repose-* (vsock-guestd.md
// "Guest-initiated vsock"). A GitHub MCP call about an owner the child
// covers names that owner, so the proxy adds that owner's token
// (DECISIONS I-1982).
func (h *Handler) relay(w http.ResponseWriter, r *http.Request, e Entry, rest string) (string, int) {
	extra := http.Header{}
	if connectors.Kind(e.Kind) == connectors.KindAWS {
		// Extract only the SigV4 credential scope's region and service so
		// the proxy knows which AWS service endpoint to sign and dial,
		// while Authorization stays stripped (DECISIONS I-1936).
		if reg, svc, ok := connectors.ParseSigV4Target(r.Header.Get("Authorization")); ok {
			extra.Set(connectors.HeaderAWSTarget, reg+"/"+svc)
		}
	}
	var body io.Reader = r.Body
	n := r.ContentLength
	secondary := ""
	isMCP := rest == "/mcp" || strings.HasPrefix(rest, "/mcp/")
	if isMCP && r.Method == http.MethodPost && connectors.Kind(e.Kind) == connectors.KindGitHub {
		if owners := h.githubOwners(e.Name); len(owners) > 1 {
			const maxMCPBody = 10 << 20
			b, err := io.ReadAll(io.LimitReader(r.Body, maxMCPBody+1))
			if err == nil && len(b) <= maxMCPBody {
				body, n = bytes.NewReader(b), int64(len(b))
				if o, _ := githubMCPOwnerRepo(b); o != "" && containsFold(owners[1:], o) {
					secondary = strings.ToLower(o)
				}
			} else {
				body = io.MultiReader(bytes.NewReader(b), r.Body)
			}
		}
	}
	if secondary != "" {
		// GitHub binds an MCP session to the token that opened it: a call
		// for another owner runs in that owner's own session.
		extra.Set(connectors.HeaderGitHubOwner, secondary)
		r.Header.Del("Mcp-Session-Id")
		if sid := h.relayMCPSession(r.Context(), e, rest, secondary); sid != "" {
			extra.Set("Mcp-Session-Id", sid)
		}
	}
	resp, code := h.relayDo(r.Context(), e, r.Method, rest, r.URL.RawQuery, r.Header, body, n, extra)
	if code != "" {
		h.recordFor(e.Name, code)
		answer(w, e, code, "")
		return code, connectors.HTTPStatus(code)
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	if resp.StatusCode == http.StatusUnauthorized {
		// The proxy rewrites a provider 401 itself; this is the backstop.
		h.recordFor(e.Name, connectors.ErrConnectorBroken)
		answer(w, e, connectors.ErrConnectorBroken, "")
		return connectors.ErrConnectorBroken, 502
	}
	if secondary != "" {
		// Keep the MCP client bound to its primary session ID.
		resp.Header.Del("Mcp-Session-Id")
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
			h.dropMCPSession("relay:" + e.Name + "/" + secondary)
		}
	}
	if code := passResponse(w, resp, func(code string) { h.recordFor(e.Name, code) }); code != "" {
		return code, resp.StatusCode
	}
	return "relayed", resp.StatusCode
}

// relayDo is one relayed round trip for e: the request goes to hostd over
// vsock with the sealed child, the caller's headers less the stripped
// ones, and extra. A code is the agent-facing failure when the request
// never got an answer; the response's body is the caller's to close.
func (h *Handler) relayDo(ctx context.Context, e Entry, method, rest, rawQuery string, hdr http.Header, body io.Reader, n int64, extra http.Header) (*http.Response, string) {
	sealed, err := os.ReadFile(filepath.Join(h.Dir(), e.Name, connectors.SealedFile))
	if err != nil || len(sealed) == 0 {
		return nil, connectors.ErrNoGrant
	}
	target := "http://connector-proxy/r/" + url.PathEscape(e.ID) + rest
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	out, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, connectors.ErrProxyUnreachable
	}
	out.ContentLength = n
	if n == 0 {
		out.Body = http.NoBody
	}
	copyRequestHeaders(out.Header, hdr)
	for k, vs := range extra {
		out.Header[k] = vs
	}
	out.Header.Set(connectors.HeaderSealed, strings.TrimSpace(string(sealed)))
	// The connector's name, so the proxy's plain errors name it; the proxy
	// drops it before the upstream and never logs it.
	out.Header.Set(HeaderConnector, e.Name)
	tr := &http.Transport{
		DialContext:        func(ctx context.Context, _, _ string) (net.Conn, error) { return h.dialRetry(ctx) },
		DisableKeepAlives:  true, // one request per connection
		DisableCompression: true,
	}
	resp, err := tr.RoundTrip(out)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, connectors.ErrProxyUnreachable
	}
	return resp, ""
}

// relayMCPSession is the Mcp-Session-Id of owner's own session with
// GitHub's MCP server through the relay, opened once (initialize, then
// notifications/initialized) and cached with the direct path's sessions.
func (h *Handler) relayMCPSession(ctx context.Context, e Entry, rest, owner string) string {
	key := "relay:" + e.Name + "/" + owner
	h.mu.RLock()
	sid, ok := h.mcpSessions[key]
	h.mu.RUnlock()
	if ok {
		return sid
	}
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/json")
	hdr.Set("Accept", "application/json, text/event-stream")
	extra := http.Header{}
	extra.Set(connectors.HeaderGitHubOwner, owner)
	initBody := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"repose","version":"1"}}}`)
	resp, code := h.relayDo(ctx, e, http.MethodPost, rest, "", hdr, bytes.NewReader(initBody), int64(len(initBody)), extra)
	if code != "" {
		return ""
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return ""
	}
	sid = resp.Header.Get("Mcp-Session-Id")
	if sid != "" {
		extra.Set("Mcp-Session-Id", sid)
		notif := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		if nresp, code := h.relayDo(ctx, e, http.MethodPost, rest, "", hdr, bytes.NewReader(notif), int64(len(notif)), extra); code == "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(nresp.Body, 64<<10))
			_ = nresp.Body.Close()
		}
	}
	h.mu.Lock()
	if h.mcpSessions == nil || len(h.mcpSessions) >= 32 {
		h.mcpSessions = map[string]string{}
	}
	h.mcpSessions[key] = sid
	h.mu.Unlock()
	return sid
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// dialRetry dials hostd once a second for up to 10 s.
func (h *Handler) dialRetry(ctx context.Context) (net.Conn, error) {
	dial := h.DialHost
	if dial == nil {
		dial = func(context.Context) (net.Conn, error) { return vsockrpc.Dial(HostCID, connectors.VsockPort) }
	}
	deadline := time.Now().Add(dialFor)
	for {
		c, err := dial(ctx)
		if err == nil {
			return c, nil
		}
		if time.Now().Add(dialEvery).After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(dialEvery):
		}
	}
}

// directClient follows no redirect: a 3xx goes back as it came.
var directClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	},
}

// direct sends the request to the provider from the guest's own egress
// with the minted token from the connector's file (proposal §4.1, F17).
func (h *Handler) direct(w http.ResponseWriter, r *http.Request, e Entry, rest string) (string, int) {
	token, err := os.ReadFile(filepath.Join(h.Dir(), e.Name, connectors.TokenFile))
	tok := strings.TrimSpace(string(token))
	if err != nil || tok == "" {
		h.recordFor(e.Name, connectors.ErrGrantPending)
		answer(w, e, connectors.ErrGrantPending, "")
		return connectors.ErrGrantPending, 403
	}
	target := e.DirectOrigin + rest
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	var bodyBytes []byte
	var overflowBody io.Reader
	secondary := false
	isMCP := rest == "/mcp" || strings.HasPrefix(rest, "/mcp/")
	if isMCP && r.Method == http.MethodPost && connectors.Kind(e.Kind) == connectors.KindGitHub {
		if rawMap, err := os.ReadFile(filepath.Join(h.Dir(), e.Name, connectors.GitHubRepoTokensFile)); err == nil {
			var byRepo map[string]string
			if json.Unmarshal(rawMap, &byRepo) == nil && len(byRepo) > 0 {
				const maxMCPBody = 10 << 20
				if b, rerr := io.ReadAll(io.LimitReader(r.Body, maxMCPBody+1)); rerr == nil {
					if len(b) > maxMCPBody {
						overflowBody = io.MultiReader(bytes.NewReader(b), r.Body)
					} else {
						bodyBytes = b
						if routed := pickGitHubMCPToken(byRepo, bodyBytes); routed != "" && routed != tok {
							tok = routed
							secondary = true
						}
					}
				}
			}
		}
	}

	doRequest := func(sessID string) (*http.Response, error) {
		var body io.Reader = r.Body
		if bodyBytes != nil {
			body = bytes.NewReader(bodyBytes)
		} else if overflowBody != nil {
			body = overflowBody
		}
		out, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
		if err != nil {
			return nil, err
		}
		if bodyBytes != nil {
			out.ContentLength = int64(len(bodyBytes))
		} else {
			out.ContentLength = r.ContentLength
		}
		copyRequestHeaders(out.Header, r.Header)
		if secondary {
			if sessID != "" {
				out.Header.Set("Mcp-Session-Id", sessID)
			} else {
				out.Header.Del("Mcp-Session-Id")
			}
		}
		out.Header.Set(e.DirectHeader, fmt.Sprintf(e.DirectFormat, tok))
		return directClient.Do(out)
	}

	var sessID string
	if secondary {
		sessID = h.mcpSessionFor(r.Context(), target, e.DirectHeader, fmt.Sprintf(e.DirectFormat, tok), tok)
	}
	resp, err := doRequest(sessID)
	if err != nil {
		h.recordFor(e.Name, connectors.ErrUpstreamUnreachable)
		answer(w, e, connectors.ErrUpstreamUnreachable, hostOf(e.DirectOrigin))
		return connectors.ErrUpstreamUnreachable, 502
	}
	// If the cached secondary MCP session expired upstream, drop it, re-init,
	// and retry once so the caller sees no transient session error.
	if secondary && sessID != "" && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		h.dropMCPSession(tok)
		sessID = h.mcpSessionFor(r.Context(), target, e.DirectHeader, fmt.Sprintf(e.DirectFormat, tok), tok)
		resp, err = doRequest(sessID)
		if err != nil {
			h.recordFor(e.Name, connectors.ErrUpstreamUnreachable)
			answer(w, e, connectors.ErrUpstreamUnreachable, hostOf(e.DirectOrigin))
			return connectors.ErrUpstreamUnreachable, 502
		}
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		// Only the MCP path's 401 says the token is dead: a script's call
		// elsewhere may lack a permission the token never had, and each
		// report costs the api a check (critic cr-cn-more P2-A).
		if isMCP {
			h.reportAuthFailed(e.ID, tok)
		}
		h.recordFor(e.Name, connectors.ErrConnectorBroken)
		answer(w, e, connectors.ErrConnectorBroken, "")
		return "upstream_401", 502
	}
	if secondary {
		// Keep the MCP client bound to its primary session ID.
		resp.Header.Del("Mcp-Session-Id")
	}
	if code := passResponse(w, resp, func(code string) { h.recordFor(e.Name, code) }); code != "" {
		return code, resp.StatusCode
	}
	return "direct", resp.StatusCode
}

// pickGitHubMCPToken inspects a JSON-RPC tools/call body for owner/repo
// arguments and returns the matching scoped token from repo-tokens.json.
func pickGitHubMCPToken(byRepo map[string]string, body []byte) string {
	owner, repo := githubMCPOwnerRepo(body)
	return lookupRepoOrOwnerToken(byRepo, owner, repo)
}

// githubMCPOwnerRepo is the owner and repository a JSON-RPC tools/call
// body names in its arguments, or "".
func githubMCPOwnerRepo(body []byte) (string, string) {
	var rpc struct {
		Method string `json:"method"`
		Params struct {
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &rpc) != nil || rpc.Method != "tools/call" || len(rpc.Params.Arguments) == 0 {
		return "", ""
	}
	strArg := func(k string) string {
		v, _ := rpc.Params.Arguments[k].(string)
		return strings.TrimSpace(v)
	}
	owner, repo := strArg("owner"), strArg("repo")
	if owner == "" {
		owner = strArg("org")
	}
	if owner == "" && repo == "" {
		if full := strArg("repository"); strings.Contains(full, "/") {
			owner, repo, _ = strings.Cut(full, "/")
		}
	}
	return owner, repo
}

func tokenHashKey(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:8])
}

func (h *Handler) dropMCPSession(tok string) {
	key := tok
	if !strings.HasPrefix(tok, "relay:") {
		key = tokenHashKey(tok)
	}
	h.mu.Lock()
	delete(h.mcpSessions, key)
	h.mu.Unlock()
}

// mcpSessionFor returns a cached Mcp-Session-Id for a secondary GitHub org
// token, lazily running initialize + notifications/initialized once.
func (h *Handler) mcpSessionFor(ctx context.Context, target, header, authVal, tok string) string {
	key := tokenHashKey(tok)
	h.mu.RLock()
	sid, ok := h.mcpSessions[key]
	h.mu.RUnlock()
	if ok {
		return sid
	}
	initBody := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"repose","version":"1"}}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(initBody))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(header, authVal)
	resp, err := directClient.Do(req)
	if err != nil {
		return ""
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return ""
	}
	sid = resp.Header.Get("Mcp-Session-Id")
	if sid != "" {
		notif := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		if nr, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(notif)); err == nil {
			nr.Header.Set("Content-Type", "application/json")
			nr.Header.Set("Accept", "application/json, text/event-stream")
			nr.Header.Set(header, authVal)
			nr.Header.Set("Mcp-Session-Id", sid)
			if nresp, err := directClient.Do(nr); err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(nresp.Body, 64<<10))
				_ = nresp.Body.Close()
			}
		}
	}
	h.mu.Lock()
	if h.mcpSessions == nil || len(h.mcpSessions) >= 32 {
		h.mcpSessions = map[string]string{}
	}
	h.mcpSessions[key] = sid
	h.mu.Unlock()
	return sid
}

// reportAuthFailed tells the api once per token value.
func (h *Handler) reportAuthFailed(id, tok string) {
	sum := sha256.Sum256([]byte(tok))
	key := hex.EncodeToString(sum[:8])
	h.mu.Lock()
	seen := h.authReported[id] == key
	h.authReported[id] = key
	h.mu.Unlock()
	if !seen && h.AuthFailed != nil {
		h.AuthFailed(id)
	}
}

func hostOf(origin string) string {
	u, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
