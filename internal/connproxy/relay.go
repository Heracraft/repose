package connproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Request-path outcomes, the log's and the metrics' words (proposal §14,
// docs/ops/OBSERVABILITY.md). Never the path, query, headers or body.
const (
	OutcomeAllowed        = "allowed"
	OutcomeStale          = "stale"
	OutcomeBadSeal        = "bad_seal"
	OutcomeBadMAC         = "bad_mac"
	OutcomeRevoked        = "revoked"
	OutcomeExpired        = "expired"
	OutcomeWrongGuest     = "wrong_guest"
	OutcomeWrongConnector = "wrong_connector"
	OutcomeNoSeal         = "no_seal"
	OutcomeDiscovery      = "discovery"
	OutcomeUpstream401    = "upstream_401"
	OutcomeUpstreamError  = "upstream_error"
	OutcomeBadRequest     = "bad_request"
	OutcomeBadMethod      = "bad_method"
	OutcomeNotPlaced      = "not_placed"
	OutcomeHostRefused    = "host_refused"
	OutcomeRefusedByPath  = "upstream_401_path"
	OutcomeScopeDenied    = "scope_denied"
)

// HeaderConnector is the connector's name, which guestd may add so the
// error text names it as the agent knows it. It is used only in that
// text, never logged, and dropped with every other Repose-* header.
const HeaderConnector = "Repose-Connector"

// hopByHop are the headers that belong to one connection, never passed
// on (RFC 9110 §7.6.1), plus the ones the proxy owns.
var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Connection": true, "Te": true, "Trailer": true,
	"Transfer-Encoding": true, "Upgrade": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
}

// dropRequestHeader: what a guest sent that never reaches a provider
// (proposal §4.4 item 9): every Authorization (the placeholder
// repose-connector with it), Cookie, Proxy-* and Repose-* header, the
// hop-by-hop ones, and the forwarding headers that would name the guest.
func dropRequestHeader(h string) bool {
	switch {
	case hopByHop[h], h == "Authorization", h == "Cookie", h == "Host",
		h == "X-Http-Method-Override", h == "X-Http-Method", h == "X-Method-Override",
		h == "X-Original-Url", h == "X-Rewrite-Url", h == "X-Ms-Copy-Source-Authorization",
		strings.HasPrefix(h, "Proxy-"), strings.HasPrefix(h, "Repose-"), strings.HasPrefix(h, "X-Repose-"),
		h == "Forwarded", strings.HasPrefix(h, "X-Forwarded-"):
		return true
	}
	return false
}

// dropResponseHeader: what a provider sent that never reaches an agent:
// WWW-Authenticate (no OAuth reaches an agent, I-1850), Set-Cookie (the
// guest holds no session of the provider's), and the hop-by-hop ones.
func dropResponseHeader(h string) bool {
	return hopByHop[h] || h == "Www-Authenticate" || h == "Set-Cookie"
}

// relayed is one request's record for its log line and metrics.
type relayed struct {
	host, guest, connector, project, grant, sid string
	outcome                                     string
	status                                      int
	// toProvider is the request body sent upstream, fromProvider the
	// answer: bytes_out and bytes_in, as the egress event counts them.
	toProvider, fromProvider int64
	counted                  *countReader
	start                    time.Time
}

func (s *Server) finish(rl *relayed) {
	if rl.counted != nil {
		rl.toProvider = rl.counted.n.Load()
	}
	s.Metrics.relayed(rl.outcome, rl.fromProvider, rl.toProvider)
	if rl.project != "" && rl.outcome == OutcomeAllowed {
		s.Egress.Add(rl.project, rl.fromProvider, rl.toProvider, s.now())
	}
	s.log().Info("relayed request", "event", "connector_proxy_request", "outcome", rl.outcome, "status", rl.status,
		"host_id", rl.host, "guest_id", rl.guest, "connector_id", rl.connector, "project_id", rl.project,
		"grant_id", rl.grant, "sid", rl.sid, "bytes_in", rl.fromProvider, "bytes_out", rl.toProvider,
		"duration_ms", s.now().Sub(rl.start).Milliseconds())
}

// fail answers an agent-facing error for a failed check and records it.
func (s *Server) fail(w http.ResponseWriter, rl *relayed, outcome, code, name, host string) {
	rl.outcome = outcome
	rl.status = connectors.HTTPStatus(code)
	writeError(w, rl.status, code, agentMessage(code, name, host))
	s.finish(rl)
}

// agentMessage is connectors.Message, or a sentence that needs no name
// when guestd did not say which connector this is.
func agentMessage(code, name, host string) string {
	if name != "" && connectors.ValidName(name) {
		return connectors.Message(code, name, host)
	}
	switch code {
	case connectors.ErrNoGrant:
		return "This machine has no grant for this connector. Ask for one with repose-ask --grant."
	case connectors.ErrGrantEnded:
		return "The grant for this connector ended. Ask again with repose-ask --grant."
	case connectors.ErrGrantPending:
		return "The grant for this connector is being set up. Try again in a minute."
	case connectors.ErrConnectorBroken:
		return "This connector's token stopped working. The account owner can replace it at " + connectors.SettingsURL + "."
	}
	return connectors.Message(code, "this", host)
}

// relay is the request path (contract "The request path"): the checks in
// order, the first failure answered, then the request to the sealed
// origin with the credential added, streamed back.
func (s *Server) relay(w http.ResponseWriter, r *http.Request, hostID string) {
	rl := &relayed{host: hostID, start: s.now()}
	name := r.Header.Get(HeaderConnector)
	// /r/<connector id>/<path>
	switch r.Method {
	case http.MethodConnect, http.MethodTrace, "TRACK":
		// Refused before the seal is touched. CONNECT is a tunnel past
		// every check below (the Tokenizer refuses it too); TRACE and TRACK
		// make an upstream echo the request it got, the injected
		// credential with it (critic cr-cn-proxy P3-1).
		rl.outcome, rl.status = OutcomeBadMethod, http.StatusMethodNotAllowed
		writeError(w, rl.status, "bad_request", "This method is not relayed.")
		s.finish(rl)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, cpc.RequestPathPrefix)
	connID, sub, _ := strings.Cut(rest, "/")
	sub = "/" + sub
	if connID == "" {
		s.badRequest(w, rl)
		return
	}
	rl.connector = connID
	// The path is appended to the sealed base URL: a dot segment would
	// climb out of it (a Grafana under /grafana reaching the host's root).
	for _, seg := range strings.Split(sub, "/") {
		if seg == ".." || seg == "." {
			s.badRequest(w, rl)
			return
		}
	}
	// No OAuth reaches an agent (I-1850): the discovery paths answer 404
	// here, whatever the seal, so nothing is sent upstream.
	if connectors.OAuthPath(sub) {
		rl.outcome, rl.status = OutcomeDiscovery, http.StatusNotFound
		s.Metrics.discovery()
		writeError(w, http.StatusNotFound, "not_found", "Not found.")
		s.finish(rl)
		return
	}
	// 2. Freshness, failing closed.
	if s.Lists == nil || !s.Lists.Fresh() {
		s.fail(w, rl, OutcomeStale, connectors.ErrProxyUnreachable, name, "")
		return
	}
	// 1b. The host is neither lost nor retired, and this is its current
	// certificate or the one it replaced (critic P3-5, as hostmgr admits
	// a host's stream).
	serial := ""
	if s.Serial != nil {
		serial = s.Serial(r)
	} else {
		serial = callerSerial(r)
	}
	if !s.Lists.HostAdmitted(hostID, serial) {
		rl.outcome, rl.status = OutcomeHostRefused, http.StatusForbidden
		writeError(w, rl.status, "forbidden", "This host may not use the connector proxy.")
		s.finish(rl)
		return
	}
	// 3. hostd's attestation names a guest placed on this host.
	src := r.Header.Get(connectors.HeaderSource)
	guest, ok := strings.CutPrefix(src, "guest=")
	if !ok || guest == "" || strings.Contains(src, ",") {
		s.fail(w, rl, OutcomeWrongGuest, connectors.ErrNoGrant, name, "")
		return
	}
	rl.guest = guest
	if !s.Lists.Placed(guest, hostID) {
		// The api lists a guest once its project is running, and hostd
		// starts the agents a moment before that (critic P3-2): a guest
		// not placed yet is a grant being set up, not a missing one.
		s.fail(w, rl, OutcomeNotPlaced, connectors.ErrGrantPending, name, "")
		return
	}
	// 4, 5. The child opens with a key of ours and its MAC is ours.
	sealed := r.Header.Get(connectors.HeaderSealed)
	if sealed == "" {
		s.fail(w, rl, OutcomeNoSeal, connectors.ErrNoGrant, name, "")
		return
	}
	c, err := s.Ring.OpenChild([]byte(sealed))
	switch {
	case errors.Is(err, ErrBadMAC):
		s.fail(w, rl, OutcomeBadMAC, connectors.ErrNoGrant, name, "")
		return
	case err != nil:
		s.fail(w, rl, OutcomeBadSeal, connectors.ErrNoGrant, name, "")
		return
	}
	rl.project, rl.grant, rl.sid = c.ProjectID, c.GrantID, c.SID
	// 6. The binding.
	if c.GuestID != guest {
		s.fail(w, rl, OutcomeWrongGuest, connectors.ErrNoGrant, name, "")
		return
	}
	if c.ConnectorID != connID {
		s.fail(w, rl, OutcomeWrongConnector, connectors.ErrNoGrant, name, "")
		return
	}
	if c.Exp <= s.now().Unix() {
		s.fail(w, rl, OutcomeExpired, connectors.ErrGrantEnded, name, "")
		return
	}
	if s.Lists.Revoked(c.SID) {
		s.fail(w, rl, OutcomeRevoked, connectors.ErrGrantEnded, name, "")
		return
	}
	// 7. The upstream is the sealed base URL; the guest names only the
	// path appended to it. Cloudflare's MCP path goes to its MCP server's
	// own host, fixed in code (DECISIONS I-1886). An AWS SigV4 child
	// routes /mcp to aws-mcp.<region>.api.aws and CLI/SDK calls to the
	// validated AWS service host from Repose-AWS-Target (DECISIONS I-1936).
	// An Azure child enforces its sealed narrow scope before injecting the
	// Entra bearer token and forwarding to management.azure.com or an
	// allowlisted Azure data-plane host (DECISIONS I-2338, I-2344).
	escSub := rawSubPath(r, connID)
	var azureOrigin, azureBearer string
	var preBufferedBody []byte
	var hasPreBufferedBody bool
	if c.Azure != nil {
		azHost := strings.TrimSpace(r.Header.Get(connectors.HeaderAzureHost))
		if azHost != "" && !strings.EqualFold(strings.TrimSuffix(azHost, "."), "management.azure.com") {
			decision := connectors.CheckAzureDataPlaneRequest(c.Azure.Scope, azHost, r.Method, sub, escSub, r.URL.RawQuery)
			if !decision.Allowed {
				s.scopeDenied(w, rl, name, c.Azure.Scope, decision.Reason)
				return
			}
			dpTok := c.Azure.Tokens[decision.Target.AudienceKey]
			if dpTok == "" {
				s.scopeDenied(w, rl, name, c.Azure.Scope, "Grant does not hold a token for Azure "+decision.Target.Product+" data plane.")
				return
			}
			if len(decision.RequiredRGs) > 0 && !s.verifyAzureRG(r.Context(), c, decision.Target, decision.WorkspaceID, decision.RequiredRGs) {
				s.scopeDenied(w, rl, name, c.Azure.Scope, "Target Azure "+decision.Target.Product+" resource was not found in the granted resource group.")
				return
			}
			if ok, reason := s.checkAzureStorageCopySource(r.Context(), c, decision, r.Header); !ok {
				s.scopeDenied(w, rl, name, c.Azure.Scope, reason)
				return
			}
			if decision.Target.Product == "logs" && len(decision.RequiredRGs) > 0 && r.Method == http.MethodPost {
				var berr error
				if r.Body != nil {
					preBufferedBody, berr = io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
				}
				if berr != nil {
					var mbe *http.MaxBytesError
					if errors.As(berr, &mbe) {
						s.tooLarge(w, rl)
						return
					}
					s.fail(w, rl, OutcomeBadRequest, connectors.ErrNoGrant, name, "")
					return
				}
				if ok, reason := checkAzureLogsQueryBody(preBufferedBody); !ok {
					s.scopeDenied(w, rl, name, c.Azure.Scope, reason)
					return
				}
				hasPreBufferedBody = true
			}
			if decision.Target.Product == "acr" {
				s.relayAzureACR(w, r, rl, c, name, decision, sub, escSub)
				return
			}
			azureOrigin = "https://" + decision.Target.Host
			azureBearer = dpTok
		} else {
			if ok, reason := connectors.CheckAzureRequest(c.Azure.Scope, r.Method, sub, escSub, r.URL.RawQuery); !ok {
				s.scopeDenied(w, rl, name, c.Azure.Scope, reason)
				return
			}
			azureBearer = c.Azure.Token
		}
	}
	var host string
	var out *http.Request
	var counted *countReader
	// awsAPI is a call to an AWS service's own API, not the AWS MCP
	// Server: AWS refuses a bad or expired credential with a 403, so a
	// 401 there is the service's own answer (Amplify's
	// UnauthorizedException for an action the grant lacks), never the
	// connector's credential.
	awsAPI := c.SigV4 != nil && sub != "/mcp" && !strings.HasPrefix(sub, "/mcp/")
	if c.SigV4 != nil {
		var region, service string
		var ok bool
		if sub == "/mcp" || strings.HasPrefix(sub, "/mcp/") {
			service = "aws-mcp"
			host, region, ok = connectors.AWSUpstreamTarget(service, c.SigV4.Region, c.SigV4.Partition, sub)
		} else {
			reg, svc, found := strings.Cut(r.Header.Get(connectors.HeaderAWSTarget), "/")
			if found {
				service = svc
				host, region, ok = connectors.AWSUpstreamTarget(service, reg, c.SigV4.Partition, sub)
			}
		}
		if !ok {
			s.badRequest(w, rl)
			return
		}
		var body []byte
		if r.Body != nil && r.ContentLength != 0 {
			var berr error
			body, berr = io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
			if berr != nil {
				var mbe *http.MaxBytesError
				if errors.As(berr, &mbe) {
					s.tooLarge(w, rl)
					return
				}
				s.fail(w, rl, OutcomeBadRequest, connectors.ErrNoGrant, name, "")
				return
			}
		}
		rl.toProvider = int64(len(body))
		target := &url.URL{Scheme: "https", Host: host, Path: sub, RawPath: escSub, RawQuery: r.URL.RawQuery}
		var reqBody io.Reader
		if len(body) > 0 {
			reqBody = bytes.NewReader(body)
		}
		out, err = http.NewRequestWithContext(r.Context(), r.Method, target.String(), reqBody)
		if err != nil {
			s.fail(w, rl, OutcomeBadRequest, connectors.ErrNoGrant, name, "")
			return
		}
		out.ContentLength = int64(len(body))
		for k, vs := range r.Header {
			if dropRequestHeader(k) || dropSigV4Header(k) {
				continue
			}
			out.Header[k] = append([]string(nil), vs...)
		}
		signSigV4(out, body, c.SigV4, region, service, s.now())
	} else {
		origin := connectors.RelayOrigin(c.Upstream, sub)
		if azureOrigin != "" {
			origin = azureOrigin
		}
		maxBody := int64(MaxBody)
		if c.GitHub != nil {
			// A GitHub child reaches its MCP server (the sealed upstream)
			// and the GitHub hosts fixed in code, which the guest names in
			// Repose-GitHub-Host (DECISIONS I-1982). A git push to
			// github.com may carry a pack up to GitHub's own limit.
			if gh := r.Header.Get(connectors.HeaderGitHubHost); gh != "" {
				if !connectors.GitHubRelayHost(gh) {
					s.badRequest(w, rl)
					return
				}
				origin = "https://" + strings.ToLower(gh)
				if strings.EqualFold(gh, "github.com") {
					maxBody = connectors.GitHubMaxPushBody
				}
			}
		}
		u, _ := url.Parse(origin) // OpenChild checked it is an https base URL; RelayOrigin's and the GitHub hosts are
		host = u.Hostname()
		base := strings.TrimSuffix(u.Path, "/")
		escBase := strings.TrimSuffix(u.EscapedPath(), "/")
		target := &url.URL{Scheme: "https", Host: u.Host, Path: base + sub, RawPath: escBase + escSub, RawQuery: r.URL.RawQuery}
		var reqBody io.Reader
		if hasPreBufferedBody {
			rl.toProvider = int64(len(preBufferedBody))
			if len(preBufferedBody) > 0 {
				reqBody = bytes.NewReader(preBufferedBody)
			}
		} else if r.ContentLength != 0 {
			// A length of 0 with a body would go out as an unknown length,
			// chunked; a request with none is sent with none.
			counted = &countReader{r: http.MaxBytesReader(w, r.Body, maxBody)}
			reqBody = counted
		}
		out, err = http.NewRequestWithContext(r.Context(), r.Method, target.String(), reqBody)
		if err != nil {
			s.fail(w, rl, OutcomeBadRequest, connectors.ErrNoGrant, name, "")
			return
		}
		if hasPreBufferedBody {
			out.ContentLength = int64(len(preBufferedBody))
		} else if r.ContentLength > 0 {
			out.ContentLength = r.ContentLength
		}
		// 9. The guest's headers, less what the proxy owns, then the
		// credential.
		for k, vs := range r.Header {
			if dropRequestHeader(k) {
				continue
			}
			out.Header[k] = append([]string(nil), vs...)
		}
		if c.GitHub != nil {
			out.Header.Set("Authorization", connectors.GitHubAuthorization(host, c.GitHub.TokenFor(r.Header.Get(connectors.HeaderGitHubOwner))))
		} else if c.Azure != nil {
			out.Header.Set("Authorization", "Bearer "+azureBearer)
		} else {
			out.Header.Set(c.Inject.Header, injectValue(c.Inject))
		}
	}
	// 8. The dial: public addresses only, no redirect followed.
	resp, err := s.Upstream.RoundTrip(out)
	// Read again in finish: the body may still be going out.
	rl.counted = counted
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.tooLarge(w, rl)
			return
		}
		s.fail(w, rl, OutcomeUpstreamError, connectors.ErrUpstreamUnreachable, name, host)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	// 10. No provider 401 reaches an agent: it is the connector's token
	// that stopped working, which only the owner can fix.
	if resp.StatusCode == http.StatusUnauthorized && !awsAPI {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // drained for the connection's reuse; its content is the provider's
		if s.auth.recentOK(credKey(c), s.now()) {
			// The same credential worked moments ago: this 401 is the
			// path's own (Grafana's data source proxy passes a data
			// source's 401 through), not the connector's token (critic
			// P2-4). A 403, no WWW-Authenticate, nothing marked broken.
			rl.outcome, rl.status = OutcomeRefusedByPath, http.StatusForbidden
			writeError(w, rl.status, "forbidden", host+" refused this request.")
			s.finish(rl)
			return
		}
		if s.auth.mayReport(credKey(c), s.now()) {
			s.authFailed(c, guest)
		}
		// Not connector_broken: the api checks the connector's own
		// credential before it marks it broken, and a 401 on one path
		// (Cloudflare's /user/tokens/verify for an account token) or a
		// minted child's is not a dead connector. `repose connectors ls`
		// said ok while this said "stopped working" (review 2026-12-06,
		// I-2044). Once the api marks it broken, the machine's guestd
		// answers connector_broken itself.
		rl.outcome, rl.status = OutcomeUpstream401, http.StatusForbidden
		writeError(w, rl.status, "forbidden", host+" refused this request. repose checks the connector's token; if the token is dead, later calls say so.")
		s.finish(rl)
		return
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		s.auth.ok(credKey(c), s.now())
	}
	for k, vs := range resp.Header {
		if dropResponseHeader(k) {
			continue
		}
		w.Header()[k] = append([]string(nil), vs...)
	}
	w.WriteHeader(resp.StatusCode)
	rl.status = resp.StatusCode
	rl.outcome = OutcomeAllowed
	rl.fromProvider, _ = streamCopy(w, resp.Body) // a reset from either side ends the copy; the bytes so far are counted
	s.finish(rl)
}

// badRequest answers a request that is not a connector request's shape.
func (s *Server) badRequest(w http.ResponseWriter, rl *relayed) {
	rl.outcome, rl.status = OutcomeBadRequest, http.StatusBadRequest
	writeError(w, rl.status, "bad_request", "Not a connector request.")
	s.finish(rl)
}

// rawSubPath extracts the raw escaped subpath after /r/<connID>, preserving
// percent-encodings (such as %2e, %2f, %5c, %25) and duplicate slashes from
// r.RequestURI or r.URL.RawPath so narrow policy enforcement catches path
// smuggling before any normalization.
func rawSubPath(r *http.Request, connID string) string {
	prefix := cpc.RequestPathPrefix + connID
	if r.RequestURI != "" {
		raw := r.RequestURI
		if q := strings.IndexByte(raw, '?'); q >= 0 {
			raw = raw[:q]
		}
		if rest, ok := strings.CutPrefix(raw, prefix); ok {
			if rest == "" {
				return "/"
			}
			return rest
		}
	}
	if r.URL.RawPath != "" {
		if rest, ok := strings.CutPrefix(r.URL.RawPath, prefix); ok {
			if rest == "" {
				return "/"
			}
			return rest
		}
	}
	return "/" + strings.TrimPrefix(strings.TrimPrefix(r.URL.EscapedPath(), prefix), "/")
}

// scopeDenied answers an Azure-compatible 403 when a sealed narrow scope
// blocks a request before it reaches Azure Resource Manager. Logs record
// only outcome=scope_denied and ids, never the path or query.
func (s *Server) scopeDenied(w http.ResponseWriter, rl *relayed, name, scope, reason string) {
	rl.outcome, rl.status = OutcomeScopeDenied, http.StatusForbidden
	connLabel := "azure"
	if name != "" && connectors.ValidName(name) {
		connLabel = name
	}
	msg := "The " + connLabel + " grant"
	if scope != "" {
		msg += " (" + scope + ")"
	}
	msg += " does not allow this request."
	if reason != "" {
		msg += " " + reason
	}
	msg += " Ask for a wider scope: repose-ask --grant " + connLabel + ` --scope <scope> "<why>".`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Repose-Error", "scope_denied")
	w.WriteHeader(rl.status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"error": map[string]string{
			"code":    "ScopeDenied",
			"message": msg,
		},
	})
	s.finish(rl)
}

// tooLarge answers a request whose body exceeds MaxBody.
func (s *Server) tooLarge(w http.ResponseWriter, rl *relayed) {
	rl.outcome, rl.status = OutcomeBadRequest, http.StatusRequestEntityTooLarge
	writeError(w, rl.status, "request_too_large", "Request body exceeds the 10 MiB relay limit.")
	s.finish(rl)
}

// credKey names one credential: the grant a child serves. A minted kind
// gives each grant its own provider token, so one grant's success says
// nothing of another's (critic cr-cn-proxy P3-B); a relayed static token
// is one credential for every grant, which a per-grant key only makes
// more cautious. A re-derived child keeps its grant, and so its key.
func credKey(c connectors.Child) string {
	if c.GrantID != "" {
		return c.ConnectorID + "/" + c.GrantID
	}
	return c.ConnectorID
}

// authTracker remembers, per credential (credKey), when its credential last got a
// 2xx and when the proxy last told the api it failed.
type authTracker struct {
	mu       sync.Mutex
	lastOK   map[string]time.Time
	reported map[string]time.Time
}

// RecentOKWindow: a 401 within this long of a 2xx with the same
// connector's credential is the path's refusal, not the token's.
// ReportEvery: at most one auth_failed per credential (one grant) per this long.
const (
	RecentOKWindow = 2 * time.Minute
	ReportEvery    = time.Minute
)

func (a *authTracker) ok(id string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastOK == nil {
		a.lastOK = map[string]time.Time{}
	}
	a.lastOK[id] = now
}

func (a *authTracker) recentOK(id string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.lastOK[id]
	return ok && now.Sub(t) < RecentOKWindow
}

func (a *authTracker) mayReport(id string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reported == nil {
		a.reported = map[string]time.Time{}
	}
	if t, ok := a.reported[id]; ok && now.Sub(t) < ReportEvery {
		return false
	}
	a.reported[id] = now
	return true
}

// authFailed tells the api, in the background, that a connector's
// credential was refused: it marks the connector broken and tells the
// owner once (proposal §8.2 rule 3).
func (s *Server) authFailed(c connectors.Child, guest string) {
	if s.Events == nil {
		return
	}
	ev := cpc.Event{Kind: cpc.EventAuthFailed, ConnectorID: c.ConnectorID, GuestID: guest, SID: c.SID, At: s.now().Unix()}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
		defer cancel()
		if err := s.Events.Event(ctx, ev); err != nil {
			s.log().Warn("auth_failed not posted", "event", "connector_proxy_event", "outcome", "post_failed", "connector_id", ev.ConnectorID, "err", err.Error())
		}
	}()
}

// streamCopy copies an answer as it comes, flushing after every read, so
// a server-sent event stream (an MCP reply) is never held in a buffer.
func streamCopy(w http.ResponseWriter, r io.Reader) (int64, error) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	var n int64
	for {
		k, err := r.Read(buf)
		if k > 0 {
			wk, werr := w.Write(buf[:k])
			n += int64(wk)
			if werr != nil {
				return n, werr
			}
			_ = rc.Flush() // a writer that cannot flush still delivers at the end
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// countReader counts a request body as the transport reads it, which an
// HTTP/2 transport does on its own goroutine, possibly after RoundTrip
// returns: atomic, and read once the answer is done.
type countReader struct {
	r io.ReadCloser
	n atomic.Int64
}

func (c *countReader) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n.Add(int64(k))
	return k, err
}

func (c *countReader) Close() error { return c.r.Close() }
