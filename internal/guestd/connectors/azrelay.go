package connectors

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// Relayed Azure grants (DECISIONS I-2338, I-2344): no Entra token or
// federation token ever enters the guest. Instead:
//  1. Scripts and curl can call http://127.0.0.1:9228/<name>/<arm-path>
//     directly over plain HTTP; guestd relays to connproxy with the sealed
//     child.
//  2. @azure/mcp, az CLI (automatically via /usr/local/bin/az), and Azure SDKs
//     request a synthetic placeholder JWT from guestd's loopback MSI endpoint
//     (IDENTITY_ENDPOINT=http://127.0.0.1:9228/<name>/msi/token) and connect
//     to management.azure.com or an allowlisted data-plane host through
//     guestd's loopback CONNECT proxy (HTTPS_PROXY=http://127.0.0.1:9228,
//     SSL_CERT_FILE=/run/repose/connectors/azure-proxy-ca.pem). guestd
//     terminates TLS with a per-host leaf cert signed by the ephemeral CA,
//     strips the placeholder token, forwards the target host in
//     X-Repose-Azure-Host, and relays to connproxy, which enforces narrow
//     scopes + RG ownership and injects the real Entra or ACR bearer token.

const (
	azLeafCacheMax  = 64
	azCLIEnvFile    = "azure-cli.env"
	azCLIAskFile    = "azure-cli.ask"
	azConfigDirName = "az-config"
)

type azProxyTLS struct {
	mu       sync.Mutex
	caPEM    []byte
	caCert   *x509.Certificate
	caDER    []byte
	caKey    *ecdsa.PrivateKey
	leaves   map[string]tls.Certificate
	notAfter time.Time
	ready    bool
}

func (p *azProxyTLS) ensureCA(now time.Time) ([]byte, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ready && !now.After(p.notAfter.Add(-24*time.Hour)) {
		return p.caPEM, false, nil
	}
	notAfter := now.Add(365 * 24 * time.Hour)
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	caSerial, err := randSerial()
	if err != nil {
		return nil, false, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "repose-guest-azure-proxy"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, false, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, false, err
	}
	p.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	p.caCert = caCert
	p.caDER = caDER
	p.caKey = caKey
	p.leaves = map[string]tls.Certificate{}
	p.notAfter = notAfter
	p.ready = true
	return p.caPEM, true, nil
}

// ensure returns the current CA PEM and the management.azure.com leaf cert,
// rotating both when within 24h of expiry.
func (p *azProxyTLS) ensure(now time.Time) ([]byte, tls.Certificate, error) {
	leaf, caPEM, _, err := p.leafFor("management.azure.com", now)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	return caPEM, leaf, nil
}

// leafFor returns a cached per-host leaf TLS certificate signed by guestd's
// ephemeral Azure proxy CA for any allowlisted Azure host (DECISIONS I-2344),
// along with the current CA PEM and whether the CA rotated so callers can
// persist the new CA bundle to disk (B8).
func (p *azProxyTLS) leafFor(host string, now time.Time) (tls.Certificate, []byte, bool, error) {
	target, ok := connectors.ParseAzureHost(host)
	if !ok {
		return tls.Certificate{}, nil, false, errors.New("host not allowlisted")
	}
	caPEM, rotated, err := p.ensureCA(now)
	if err != nil {
		return tls.Certificate{}, nil, false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cert, hit := p.leaves[target.Host]; hit {
		return cert, caPEM, rotated, nil
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, rotated, err
	}
	leafSerial, err := randSerial()
	if err != nil {
		return tls.Certificate{}, nil, rotated, err
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: leafSerial,
		Subject:      pkix.Name{CommonName: target.Host},
		DNSNames:     []string{target.Host},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     p.notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, p.caCert, &leafKey.PublicKey, p.caKey)
	if err != nil {
		return tls.Certificate{}, nil, rotated, err
	}
	leaf := tls.Certificate{
		Certificate: [][]byte{leafDER, p.caDER},
		PrivateKey:  leafKey,
	}
	if len(p.leaves) >= azLeafCacheMax {
		p.leaves = map[string]tls.Certificate{}
	}
	p.leaves[target.Host] = leaf
	return leaf, caPEM, rotated, nil
}

// AzureProxyCAPath returns the path to the combined CA bundle written when a
// relayed Azure connector is present.
func (h *Handler) AzureProxyCAPath() string {
	return filepath.Join(h.Dir(), connectors.AzureProxyCAFile)
}

func azureRelayed(e *Entry) bool {
	return connectors.Kind(e.Kind) == connectors.KindAzure && e.relayed()
}

func (h *Handler) azureRelayPresent() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, e := range h.set {
		if azureRelayed(e) {
			return true
		}
	}
	return false
}

func (h *Handler) writeAzureProxyCA(caPEM []byte) {
	caPath := h.AzureProxyCAPath()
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
		h.log.Warn("azure proxy CA write failed", "event", "az_proxy", "outcome", "ca_write_error")
	}
}

// syncAzureProxyCA writes or removes azure-proxy-ca.pem and the zero-setup
// az CLI state files (azure-cli.env / azure-cli.ask) depending on whether any
// relayed Azure connector is in the set. Called from Write() and Restore().
func (h *Handler) syncAzureProxyCA() {
	caPath := h.AzureProxyCAPath()
	envPath := filepath.Join(h.Dir(), azCLIEnvFile)
	askPath := filepath.Join(h.Dir(), azCLIAskFile)
	if !h.azureRelayPresent() {
		_ = os.Remove(caPath)
		_ = os.Remove(envPath)
		_ = os.Remove(askPath)
		return
	}
	caPEM, _, err := h.azProxy.ensureCA(h.now())
	if err != nil {
		h.log.Warn("azure proxy CA generation failed", "event", "az_proxy", "outcome", "ca_error")
		return
	}
	h.writeAzureProxyCA(caPEM)
	h.syncAzureCLIState(caPath, envPath, askPath)
}

// syncAzureCLIState maintains azure-cli.env (when a relayed Azure grant is
// live) or azure-cli.ask (when a relayed Azure connector exists with no live
// grant) so /usr/local/bin/az works with zero manual proxy or login setup
// without exporting global HTTPS_PROXY into the user's shell (DECISIONS I-2344).
func (h *Handler) syncAzureCLIState(caPath, envPath, askPath string) {
	e, ok, refusal := h.pickAzureRelay("")
	if !ok {
		_ = os.Remove(envPath)
		if e.Name != "" {
			msg := connectors.MessageForEntry(e.guestEntry(), refusal, e.Name, "") + "\n"
			_ = sysdep.WriteFileAtomic(askPath, []byte(msg), 0o644, 0, 0)
		} else {
			_ = os.Remove(askPath)
		}
		return
	}
	_ = os.Remove(askPath)
	azCfgDir := filepath.Join(h.Dir(), e.Name, azConfigDirName)
	_ = os.MkdirAll(azCfgDir, 0o700)
	_ = os.Chown(azCfgDir, h.uid, h.gid)

	tid, clientID := h.readAzureEnvIDs(e.Name)
	sig := fmt.Sprintf("%s:%s:%s:%d", e.ID, clientID, e.Scope, e.GrantExpires)
	var b strings.Builder
	writeKV := func(k, v string) {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(shellSingleQuote(v))
		b.WriteByte('\n')
	}
	writeKV("REPOSE_AZ_CONNECTOR", e.Name)
	writeKV("REPOSE_AZ_GRANT_SIG", sig)
	writeKV("AZURE_CONFIG_DIR", azCfgDir)
	if clientID != "" {
		writeKV("AZURE_CLIENT_ID", clientID)
	}
	if tid != "" {
		writeKV("AZURE_TENANT_ID", tid)
	}
	port := connectors.GuestPort
	if h.azProxyPort > 0 {
		port = h.azProxyPort
	}
	writeKV("IDENTITY_ENDPOINT", fmt.Sprintf("http://127.0.0.1:%d/%s/msi/token", port, e.Name))
	writeKV("IDENTITY_HEADER", connectors.Placeholder)
	writeKV("HTTPS_PROXY", fmt.Sprintf("http://127.0.0.1:%d", port))
	writeKV("SSL_CERT_FILE", caPath)
	writeKV("REQUESTS_CA_BUNDLE", caPath)
	writeKV("NO_PROXY", "127.0.0.1,localhost,10.63.255.254")
	_ = sysdep.WriteFileAtomic(envPath, []byte(b.String()), 0o644, 0, 0)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (h *Handler) readAzureEnvIDs(name string) (tid, appid string) {
	if b, err := os.ReadFile(filepath.Join(h.Dir(), name, envFile)); err == nil {
		var env map[string]string
		if json.Unmarshal(b, &env) == nil {
			tid = env["AZURE_TENANT_ID"]
			appid = env["AZURE_CLIENT_ID"]
		}
	}
	return tid, appid
}

// serveAzureMSI answers App Service / Container Apps MSI token requests
// (GET /<name>/msi/token) with a non-secret placeholder JWT so @azure/mcp,
// az CLI, and Azure SDKs satisfy their local token-provider checks while the
// real Entra bearer tokens stay sealed outside the guest.
func (h *Handler) serveAzureMSI(w http.ResponseWriter, r *http.Request, e Entry) (string, int) {
	if r.Method != http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "method_not_allowed", "message": "GET required."})
		return "bad_method", http.StatusMethodNotAllowed
	}
	if r.Header.Get("X-IDENTITY-HEADER") != connectors.Placeholder && !strings.EqualFold(r.Header.Get("Metadata"), "true") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "forbidden", "message": "Missing MSI identity header."})
		return "msi_missing_header", http.StatusForbidden
	}
	if !e.HasSealed {
		h.recordFor(e.Name, connectors.ErrNoGrant)
		answer(w, e, connectors.ErrNoGrant, "")
		return connectors.ErrNoGrant, connectors.HTTPStatus(connectors.ErrNoGrant)
	}
	now := h.now().UTC()
	exp := now.Add(time.Hour).Unix()
	if e.GrantExpires > 0 && e.GrantExpires < exp {
		exp = e.GrantExpires
	}
	expiresIn := exp - now.Unix()
	if expiresIn < 60 {
		expiresIn = 60
		exp = now.Unix() + 60
	}
	resource := r.URL.Query().Get("resource")
	if resource == "" {
		if sc := r.URL.Query().Get("scope"); sc != "" {
			resource = strings.TrimSuffix(sc, "/.default")
		}
	}
	if resource == "" {
		resource = "https://management.azure.com/"
	}
	tid, appid := h.readAzureEnvIDs(e.Name)
	if tid == "" {
		tid = "00000000-0000-0000-0000-000000000000"
	}
	if appid == "" {
		appid = "00000000-0000-0000-0000-000000000000"
	}
	tok := makeAzurePlaceholderJWT(e.Name, resource, tid, appid, now.Unix(), exp)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"access_token": tok,
		"expires_on":   strconv.FormatInt(exp, 10),
		"expires_in":   strconv.FormatInt(expiresIn, 10),
		"resource":     resource,
		"token_type":   "Bearer",
	})
	return "azure_msi", http.StatusOK
}

// makeAzurePlaceholderJWT builds an unsigned, non-secret JWT carrying
// repose_connector=<name> so guestd's CONNECT proxy routes requests from
// multiple Azure connectors on the same machine to the right sealed child.
func makeAzurePlaceholderJWT(connName, aud, tid, appid string, iat, exp int64) string {
	hdr, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	pay, _ := json.Marshal(map[string]any{
		"aud":              aud,
		"iss":              "https://sts.windows.net/" + tid + "/",
		"tid":              tid,
		"appid":            appid,
		"oid":              appid,
		"iat":              iat,
		"nbf":              iat,
		"exp":              exp,
		"repose_connector": connName,
	})
	enc := base64.RawURLEncoding
	return enc.EncodeToString(hdr) + "." + enc.EncodeToString(pay) + "." + enc.EncodeToString([]byte(connectors.Placeholder))
}

// azureConnectorFromAuth reads the repose_connector claim from the caller's
// placeholder Bearer JWT before guestd strips Authorization.
func azureConnectorFromAuth(auth string) string {
	tok, ok := strings.CutPrefix(strings.TrimSpace(auth), "Bearer ")
	if !ok {
		return ""
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Connector string `json:"repose_connector"`
	}
	if json.Unmarshal(b, &claims) != nil || !connectors.ValidName(claims.Connector) {
		return ""
	}
	return claims.Connector
}

func (h *Handler) pickAzureRelay(hint string) (Entry, bool, string) {
	if hint != "" {
		if e, ok, _ := h.lookup(hint); ok && azureRelayed(&e) {
			if usable, code := h.usable(e); usable {
				return e, true, ""
			} else {
				return e, false, code
			}
		}
	}
	h.mu.RLock()
	var entries []Entry
	for _, e := range h.set {
		if azureRelayed(e) {
			entries = append(entries, *e)
		}
	}
	h.mu.RUnlock()
	// Prefer the env-default Azure connector, then sort by name.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].EnvDefault != entries[j].EnvDefault {
			return entries[i].EnvDefault
		}
		return entries[i].Name < entries[j].Name
	})
	refusal := connectors.ErrNoGrant
	var first Entry
	for i := range entries {
		if i == 0 {
			first = entries[i]
		}
		if usable, code := h.usable(entries[i]); usable {
			return entries[i], true, ""
		} else if i == 0 {
			refusal = code
		}
	}
	return first, false, refusal
}

// serveAzureRelay relays one HTTPS ARM or Azure data-plane request after
// guestd terminated TLS for host on its loopback CONNECT proxy.
func (h *Handler) serveAzureRelay(host string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		authHdr := r.Header.Get("Authorization")
		hint := azureConnectorFromAuth(authHdr)
		e, ok, refusal := h.pickAzureRelay(hint)
		if !ok {
			if e.Name != "" {
				h.recordFor(e.Name, refusal)
				h.azureRefuse(w, e, refusal, host)
			} else {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(connectors.HTTPStatus(refusal))
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": refusal, "message": connectors.Message(refusal, "azure", host)}})
			}
			h.log.Info("azure request", "event", "az_proxy", "outcome", refusal, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		rest := r.URL.EscapedPath()
		if rest == "" {
			rest = "/"
		}
		extra := http.Header{}
		if !strings.EqualFold(host, "management.azure.com") {
			extra.Set(connectors.HeaderAzureHost, host)
			if strings.HasSuffix(host, ".azurecr.io") && r.Method == http.MethodGet &&
				(rest == "/v2/" || rest == "/v2") && strings.TrimSpace(authHdr) == "" {
				extra.Set(connectors.HeaderAzureProbe, "1")
			}
		}
		resp, code := h.relayDo(r.Context(), e, r.Method, rest, r.URL.RawQuery, r.Header, r.Body, r.ContentLength, extra)
		if code != "" {
			h.recordFor(e.Name, code)
			h.azureRefuse(w, e, code, host)
			h.log.Info("azure request", "event", "az_proxy", "connector_id", e.ID, "outcome", code, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		defer resp.Body.Close() //nolint:errcheck // read to the end below
		// Pass through connproxy's synthetic ACR Bearer challenge on GET /v2/
		// without treating it as a broken connector.
		if resp.StatusCode == http.StatusUnauthorized && resp.Header.Get(connectors.HeaderACRChallenge) == "1" {
			for k, vs := range resp.Header {
				ck := http.CanonicalHeaderKey(k)
				if ck == connectors.HeaderACRChallenge || ck == "Connection" || ck == "Keep-Alive" || ck == "Transfer-Encoding" || ck == "Content-Length" {
					continue
				}
				for _, v := range vs {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.Copy(w, io.LimitReader(resp.Body, 64<<10))
			h.log.Info("azure request", "event", "az_proxy", "connector_id", e.ID, "outcome", "acr_challenge", "status", http.StatusUnauthorized, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		if resp.StatusCode == http.StatusUnauthorized {
			h.recordFor(e.Name, connectors.ErrConnectorBroken)
			h.azureRefuse(w, e, connectors.ErrConnectorBroken, host)
			h.log.Info("azure request", "event", "az_proxy", "connector_id", e.ID, "outcome", connectors.ErrConnectorBroken, "status", 502, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		if resp.StatusCode < 400 {
			h.record(e.Name, "", resp.StatusCode)
		}
		passResponse(w, resp, func(code string) { h.recordFor(e.Name, code) })
		h.log.Info("azure request", "event", "az_proxy", "connector_id", e.ID, "outcome", "relayed", "status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds())
	}
}

func (h *Handler) azureRefuse(w http.ResponseWriter, e Entry, code, host string) {
	status := connectors.HTTPStatus(code)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": connectors.MessageForEntry(e.guestEntry(), code, e.Name, host),
		},
	})
}
