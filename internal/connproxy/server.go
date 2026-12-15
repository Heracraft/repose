package connproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/obs"
)

// EventSink is where the proxy tells the api what it saw.
type EventSink interface {
	Event(ctx context.Context, ev cpc.Event) error
}

// Server is the proxy's HTTP handler: the management routes for the
// api's certificate, the request path for a host's.
type Server struct {
	Ring  *Ring
	Lists *Lists
	// Upstream sends a request to a provider. Production is
	// notify.PublicClient's transport (upstream.go), which refuses every
	// address that is not on the public internet and follows no
	// redirect; tests put a transport that reaches their double.
	Upstream http.RoundTripper
	Events   EventSink
	// Egress sums each project's relayed bytes per minute for the api
	// (DECISIONS I-1864); nil counts nothing.
	Egress  *Egress
	Log     *slog.Logger
	Metrics *Metrics
	Now     func() time.Time
	// Caller names the client certificate's common name; nil reads it
	// from the verified TLS chain (production). A test of the routes
	// alone may set it.
	Caller func(r *http.Request) string
	// Serial names the client certificate's serial (decimal); nil reads it
	// from the verified chain. Tests set it with Caller.
	Serial func(r *http.Request) string

	auth   authTracker
	azRG   azureRGCache
	acrTok acrTokenCache
}

// MaxBody caps a relayed request's body and a management request's JSON
// (proposal §4.2): 10 MiB.
const MaxBody = 10 << 20

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return obs.Nop(obs.ComponentConnectorProxy)
}

// callerCN is the leaf common name of the verified client chain.
func callerCN(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return ""
	}
	return r.TLS.VerifiedChains[0][0].Subject.CommonName
}

// callerSerial is the verified leaf's serial, as the api's CA wrote it
// (x509 SerialNumber.String()).
func callerSerial(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 || r.TLS.VerifiedChains[0][0].SerialNumber == nil {
		return ""
	}
	return r.TLS.VerifiedChains[0][0].SerialNumber.String()
}

// ServeHTTP routes by caller (proposal §4.3, contract "Transport and
// callers"): connector-api reaches only /v1/..., a host (its id, a UUID)
// only /r/..., and anyone else nothing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cn := ""
	if s.Caller != nil {
		cn = s.Caller(r)
	} else {
		cn = callerCN(r)
	}
	switch {
	case cn == cpc.CNAPI && strings.HasPrefix(r.URL.Path, "/v1/"):
		s.manage(w, r)
	case cn != cpc.CNAPI && isHostID(cn) && strings.HasPrefix(r.URL.Path, cpc.RequestPathPrefix):
		s.relay(w, r, cn)
	default:
		s.Metrics.forbidden()
		s.log().Warn("caller refused", "event", "connector_proxy_request", "outcome", "forbidden", "caller_kind", callerKind(cn))
		writeError(w, http.StatusForbidden, "forbidden", "This caller may not use this route.")
	}
}

// isHostID: hostmgr names a host's certificate by the host's id, a UUID.
func isHostID(cn string) bool {
	u, err := uuid.Parse(cn)
	return err == nil && u.String() == cn
}

func callerKind(cn string) string {
	switch {
	case cn == "":
		return "none"
	case cn == cpc.CNAPI:
		return "api"
	case isHostID(cn):
		return "host"
	}
	return "other"
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(cpc.ErrorBody{Error: code, Message: msg}) // the caller may be gone; nothing to do
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v) // the caller may be gone; nothing to do
}

// TLSConfig is the proxy's listener configuration: its server
// certificate, and a client certificate verified against the api's CA,
// required. Which caller may do what is ServeHTTP's.
func TLSConfig(cert tls.Certificate, clientCAs *x509.CertPool) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"h2", "http/1.1"},
	}
}
