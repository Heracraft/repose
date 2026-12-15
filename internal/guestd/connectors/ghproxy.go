package connectors

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// ghProxyCAFile is the combined CA bundle (system CAs + guestd's ephemeral
// proxy CA) written under /run/repose/connectors/ only while a live GitHub
// grant spans multiple orgs/accounts (repo-tokens.json has 2+ distinct tokens).
// /usr/local/bin/gh checks this file to opt into the loopback CONNECT proxy
// without parsing any gh arguments. Private keys never touch disk.
const ghProxyCAFile = "github-proxy-ca.pem"

const ghProxyTargetHost = "api.github.com"

type ghProxyTLS struct {
	mu    sync.Mutex
	caPEM []byte
	leaf  tls.Certificate
	ready bool
}

func (p *ghProxyTLS) ensure(now time.Time) ([]byte, tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ready {
		return p.caPEM, p.leaf, nil
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	caSerial, err := randSerial()
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "repose-guest-github-proxy"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leafSerial, err := randSerial()
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: leafSerial,
		Subject:      pkix.Name{CommonName: ghProxyTargetHost},
		DNSNames:     connectors.GitHubRelayHosts(),
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	leaf := tls.Certificate{
		Certificate: [][]byte{leafDER, caDER},
		PrivateKey:  leafKey,
	}
	p.caPEM = caPEM
	p.leaf = leaf
	p.ready = true
	return caPEM, leaf, nil
}

func randSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

// GitHubProxyCAPath returns the path to the combined CA bundle written when a
// multi-org GitHub grant is active.
func (h *Handler) GitHubProxyCAPath() string {
	return filepath.Join(h.Dir(), ghProxyCAFile)
}

// multiOrgGitHubTokens returns the repo->token map for the active GitHub
// connector if and only if it holds 2 or more distinct non-empty tokens.
func (h *Handler) multiOrgGitHubTokens() map[string]string {
	h.mu.RLock()
	var ghNames []string
	for name, e := range h.set {
		if connectors.Kind(e.Kind) == connectors.KindGitHub && e.Grant == connectors.GrantLive {
			ghNames = append(ghNames, name)
		}
	}
	h.mu.RUnlock()
	sort.Strings(ghNames)
	for _, name := range ghNames {
		raw, err := os.ReadFile(filepath.Join(h.Dir(), name, connectors.GitHubRepoTokensFile))
		if err != nil {
			continue
		}
		var byRepo map[string]string
		if json.Unmarshal(raw, &byRepo) != nil || len(byRepo) == 0 {
			continue
		}
		uniq := map[string]bool{}
		for _, tok := range byRepo {
			if t := strings.TrimSpace(tok); t != "" {
				uniq[t] = true
			}
		}
		if len(uniq) >= 2 {
			return byRepo
		}
	}
	return nil
}

// syncGitHubProxyCA writes or removes github-proxy-ca.pem depending on whether
// a multi-org GitHub grant is active. Called from Write() and Restore().
func (h *Handler) syncGitHubProxyCA() {
	caPath := h.GitHubProxyCAPath()
	if !h.githubRelayPresent() && h.multiOrgGitHubTokens() == nil {
		_ = os.Remove(caPath)
		return
	}
	h.writeGitHubProxyCA()
}

// writeGitHubProxyCA writes github-proxy-ca.pem: the system's CAs and
// guestd's own.
func (h *Handler) writeGitHubProxyCA() {
	caPath := h.GitHubProxyCAPath()
	caPEM, _, err := h.ghProxy.ensure(h.now())
	if err != nil {
		h.log.Warn("github proxy CA generation failed", "event", "gh_proxy", "outcome", "ca_error")
		return
	}
	var buf bytes.Buffer
	for _, sysPath := range h.systemCAPaths() {
		if b, err := os.ReadFile(sysPath); err == nil && len(b) > 0 {
			buf.Write(b)
			if !bytes.HasSuffix(b, []byte("\n")) {
				buf.WriteByte('\n')
			}
			break
		}
	}
	buf.Write(caPEM)
	if err := sysdep.WriteFileAtomic(caPath, buf.Bytes(), 0o644, 0, 0); err != nil {
		h.log.Warn("github proxy CA write failed", "event", "gh_proxy", "outcome", "ca_write_error")
	}
}

func (h *Handler) systemCAPaths() []string {
	if h.ghSystemCA != "" {
		return []string{h.ghSystemCA}
	}
	return []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/ssl/cert.pem"}
}

func allowedConnectHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "github.com" ||
		strings.HasSuffix(h, ".github.com") ||
		strings.HasSuffix(h, ".githubusercontent.com") ||
		strings.HasSuffix(h, ".githubassets.com")
}

// serveConnect handles HTTP CONNECT on 127.0.0.1:9228 for gh multi-org routing.
// Only :443 to GitHub domains is permitted; api.github.com is terminated with
// guestd's ephemeral CA to swap Authorization per org, and all other GitHub
// hosts (github.com, objects.githubusercontent.com, etc.) tunnel untouched.
func (h *Handler) serveConnect(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "none" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	target := r.Host
	if target == "" {
		target = r.URL.Host
	}
	host, port, err := net.SplitHostPort(target)
	azureAllowed := connectors.ValidAzureProxyHost(host) && h.azureRelayPresent()
	if err != nil || port != "443" || (!allowedConnectHost(host) && !azureAllowed) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	var inner http.Handler
	var useAzureCA bool
	switch {
	case azureAllowed:
		inner = h.serveAzureRelay(strings.ToLower(host))
		useAzureCA = true
	case connectors.GitHubRelayHost(host) && h.githubRelayPresent():
		// A relayed GitHub grant (DECISIONS I-1982): every GitHub host
		// git and gh use with a credential is answered by guestd.
		inner = h.serveGitHubRelay(strings.ToLower(host))
	case strings.EqualFold(host, ghProxyTargetHost) && h.multiOrgGitHubTokens() != nil:
		inner = http.HandlerFunc(h.serveGitHubAPI)
	}
	if inner != nil {
		var leaf tls.Certificate
		var err error
		if useAzureCA {
			var caPEM []byte
			var rotated bool
			leaf, caPEM, rotated, err = h.azProxy.leafFor(strings.ToLower(host), h.now())
			if err == nil && rotated {
				h.writeAzureProxyCA(caPEM)
			}
		} else {
			_, leaf, err = h.ghProxy.ensure(h.now())
		}
		if err != nil {
			http.Error(w, "proxy unavailable", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			_ = conn.Close()
			return
		}
		clientConn := conn
		if rw != nil && rw.Reader.Buffered() > 0 {
			clientConn = &bufferedConn{Conn: conn, r: rw.Reader}
		}
		tlsConn := tls.Server(clientConn, &tls.Config{
			Certificates: []tls.Certificate{leaf},
			MinVersion:   tls.VersionTLS12,
		})
		ln := newOneConnListener(tlsConn)
		srv := &http.Server{
			Handler:           inner,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       30 * time.Second,
		}
		_ = srv.Serve(ln)
		_ = tlsConn.Close()
		return
	}

	// Non-MITM passthrough tunnel for github.com, objects.githubusercontent.com, etc.
	dial := h.ghPassthroughDial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	up, err := dial(r.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = conn.Close()
		_ = up.Close()
		return
	}
	var src io.Reader = conn
	if rw != nil && rw.Reader.Buffered() > 0 {
		src = rw.Reader
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, src)
		if tc, ok := up.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(conn, up)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
	<-done
	_ = up.Close()
	_ = conn.Close()
}

func (h *Handler) serveGitHubAPI(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	byRepo := h.multiOrgGitHubTokens()

	var bodyBytes []byte
	var overflowBody io.Reader
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/graphql") && len(byRepo) > 0 {
		const maxBody = 10 << 20
		if b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1)); err == nil {
			if len(b) > maxBody {
				overflowBody = io.MultiReader(bytes.NewReader(b), r.Body)
			} else {
				bodyBytes = b
			}
		}
	}

	routedTok := ""
	if len(byRepo) > 0 {
		routedTok = pickGitHubAPIToken(byRepo, r.URL.Path, bodyBytes)
	}

	upstreamOrigin := h.ghAPIUpstream
	if upstreamOrigin == "" {
		upstreamOrigin = "https://" + ghProxyTargetHost
	}
	target := upstreamOrigin + r.URL.RequestURI()

	var body io.Reader = r.Body
	if bodyBytes != nil {
		body = bytes.NewReader(bodyBytes)
	} else if overflowBody != nil {
		body = overflowBody
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if bodyBytes != nil {
		out.ContentLength = int64(len(bodyBytes))
	} else {
		out.ContentLength = r.ContentLength
	}
	copyProxyHeaders(out.Header, r.Header)
	if routedTok != "" {
		out.Header.Set("Authorization", "Bearer "+routedTok)
	}

	client := h.ghClient
	if client == nil {
		client = directClient
	}
	resp, err := client.Do(out)
	if err != nil {
		h.log.Warn("github proxy upstream error", "event", "gh_proxy", "routed", routedTok != "", "outcome", "upstream_error", "duration_ms", time.Since(start).Milliseconds())
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close() //nolint:errcheck

	copyProxyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	h.log.Info("github proxy request", "event", "gh_proxy", "routed", routedTok != "", "status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds())
}

var hopByHop = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Proxy-Connection":    true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func copyProxyHeaders(dst, src http.Header) {
	for k, vv := range src {
		if hopByHop[http.CanonicalHeaderKey(k)] {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

var (
	gqlRepoOwnerFirst = regexp.MustCompile(`repository\s*\(\s*owner\s*:\s*"([^"]+)"\s*,\s*name\s*:\s*"([^"]+)"`)
	gqlRepoNameFirst  = regexp.MustCompile(`repository\s*\(\s*name\s*:\s*"([^"]+)"\s*,\s*owner\s*:\s*"([^"]+)"`)
	gqlOrgLogin       = regexp.MustCompile(`(?:organization|repositoryOwner)\s*\(\s*login\s*:\s*"([^"]+)"`)
)

// pickGitHubAPIToken selects the scoped org token matching a GitHub REST path
// (/repos/<owner>/<repo>, /orgs/<owner>, /users/<owner>) or a GraphQL request
// body (variables or inline query literals).
func pickGitHubAPIToken(byRepo map[string]string, path string, graphqlBody []byte) string {
	owner, repo := githubAPIOwnerRepo(path, graphqlBody)
	return lookupRepoOrOwnerToken(byRepo, owner, repo)
}

// githubAPIOwnerRepo is the owner (and repository, when it names one) a
// GitHub REST path (/repos/<owner>/<repo>, /orgs/<owner>, /users/<owner>)
// or a GraphQL request body is about.
func githubAPIOwnerRepo(path string, graphqlBody []byte) (string, string) {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case len(segs) >= 3 && segs[0] == "repos":
		return segs[1], segs[2]
	case len(segs) >= 2 && (segs[0] == "orgs" || segs[0] == "users"):
		return segs[1], ""
	case len(graphqlBody) > 0 && strings.HasPrefix(path, "/graphql"):
		return extractGraphQLOwnerRepo(graphqlBody)
	}
	return "", ""
}

func extractGraphQLOwnerRepo(body []byte) (string, string) {
	var gql struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if json.Unmarshal(body, &gql) != nil {
		return "", ""
	}
	strVar := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := gql.Variables[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	owner := strVar("owner", "org", "organization", "login")
	repo := strVar("name", "repo")
	if strings.Contains(repo, "/") {
		o, r, _ := strings.Cut(repo, "/")
		if owner == "" {
			owner = o
		}
		repo = r
	} else if full := strVar("repository", "nameWithOwner"); strings.Contains(full, "/") {
		o, r, _ := strings.Cut(full, "/")
		if owner == "" {
			owner = o
		}
		if repo == "" {
			repo = r
		}
	}
	if owner != "" {
		return owner, repo
	}
	if m := gqlRepoOwnerFirst.FindStringSubmatch(gql.Query); len(m) == 3 {
		return m[1], m[2]
	}
	if m := gqlRepoNameFirst.FindStringSubmatch(gql.Query); len(m) == 3 {
		return m[2], m[1]
	}
	if m := gqlOrgLogin.FindStringSubmatch(gql.Query); len(m) == 2 {
		return m[1], ""
	}
	return "", ""
}

func lookupRepoOrOwnerToken(byRepo map[string]string, owner, repo string) string {
	owner = strings.TrimSpace(owner)
	repo = strings.TrimSpace(repo)
	if owner != "" && repo != "" {
		if t := strings.TrimSpace(byRepo[strings.ToLower(owner+"/"+repo)]); t != "" {
			return t
		}
	}
	if owner != "" {
		prefix := strings.ToLower(owner) + "/"
		keys := make([]string, 0, len(byRepo))
		for k := range byRepo {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			return strings.TrimSpace(byRepo[keys[0]])
		}
	}
	return ""
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

type notifyCloseConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *notifyCloseConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.onClose)
	return err
}

type oneConnListener struct {
	mu   sync.Mutex
	conn net.Conn
	done chan struct{}
}

func newOneConnListener(c net.Conn) *oneConnListener {
	l := &oneConnListener{done: make(chan struct{})}
	l.conn = &notifyCloseConn{Conn: c, onClose: func() { _ = l.Close() }}
	return l
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	c := l.conn
	l.conn = nil
	l.mu.Unlock()
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, errors.New("closed")
}

func (l *oneConnListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-l.done:
	default:
		close(l.done)
	}
	return nil
}

func (l *oneConnListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: connectors.GuestPort}
}
