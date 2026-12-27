package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/heracraft/repose/internal/gateway"
	"github.com/heracraft/repose/internal/gateway/preview"
	"github.com/heracraft/repose/internal/gateway/webhook"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
	"github.com/heracraft/repose/internal/previewtoken"
)

// The public :443 carries webhook deliveries (WEBHOOK_HOST, DECISIONS I-1110),
// isolated app previews (PREVIEW_HOST, DECISIONS I-2087), and the legacy
// preview stub for any other hostname. Both WEBHOOK_HOST and PREVIEW_HOST
// obtain Let's Encrypt certificates over TLS-ALPN-01 on this same listener.

// webhookTLS is the TLS configuration for :443: autocert for the configured
// ACME hostnames, and the optional static key pair for anything else. Either
// half may be absent; nil means neither is available and the listener stays
// closed.
func webhookTLS(log *slog.Logger, hosts []string, mgr *autocert.Manager, certFile, keyFile string) *tls.Config {
	var previewCert *tls.Certificate
	if certFile != "" && keyFile != "" {
		if c, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
			previewCert = &c
		} else {
			log.Warn("preview certificate does not load", "event", "listen", "listener", lnPreview, "err", err.Error())
		}
	}
	if mgr == nil && previewCert == nil {
		return nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if mgr != nil {
		// acme-tls/1 issues certificates on this listener without a DNS
		// token or a second port; h2 multiplexes preview subresources on :443
		// while http/1.1 stays available for WebSocket upgrades (DECISIONS I-2750).
		cfg.NextProtos = []string{acme.ALPNProto, "h2", "http/1.1"}
	}
	cfg.GetCertificate = func(hi *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if mgr != nil && (serverNameIn(hi.ServerName, hosts) || isALPNChallenge(hi)) {
			return mgr.GetCertificate(hi)
		}
		if previewCert != nil {
			return previewCert, nil
		}
		return nil, errors.New("no certificate for " + hi.ServerName)
	}
	return cfg
}

func serverNameIs(got, want string) bool {
	return want != "" && strings.EqualFold(strings.TrimSuffix(got, "."), want)
}

func serverNameIn(got string, hosts []string) bool {
	for _, h := range hosts {
		if serverNameIs(got, h) {
			return true
		}
	}
	return false
}

func isALPNChallenge(hi *tls.ClientHelloInfo) bool {
	for _, p := range hi.SupportedProtos {
		if p == acme.ALPNProto {
			return true
		}
	}
	return false
}

// publicHandler routes :443 by the Host header: webhookHost to webhooks,
// previewHost to the isolated preview proxy, and every other name to the
// preview stub.
func publicHandler(webhookHost string, wh http.Handler, previewHost string, ph http.Handler) http.Handler {
	stub := preview.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.Host
		if i := strings.IndexByte(name, ':'); i >= 0 {
			name = name[:i]
		}
		if wh != nil && serverNameIs(name, webhookHost) {
			wh.ServeHTTP(w, r)
			return
		}
		if ph != nil && serverNameIs(name, previewHost) {
			ph.ServeHTTP(w, r)
			return
		}
		stub.ServeHTTP(w, r)
	})
}

func nonEmptyHosts(candidates ...string) []string {
	var out []string
	for _, h := range candidates {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		dup := false
		for _, existing := range out {
			if strings.EqualFold(existing, h) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, h)
		}
	}
	return out
}

// webhookManager is the autocert manager for the public ACME hostnames
// (WEBHOOK_HOST and PREVIEW_HOST), or nil when none are set or no cache
// directory is configured.
func webhookManager(log *slog.Logger, hosts []string, cacheDir string) *autocert.Manager {
	allowed := nonEmptyHosts(hosts...)
	if len(allowed) == 0 {
		return nil
	}
	if cacheDir == "" {
		log.Warn("public ACME hostname set without a certificate cache", "event", "listen", "listener", lnPreview)
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		log.Error("webhook certificate cache unusable", "event", "route_fail", "reason", "acme_cache", "err", err.Error())
		return nil
	}
	m := &autocert.Manager{
		Cache:      autocert.DirCache(cacheDir),
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(allowed...),
		Email:      os.Getenv("WEBHOOK_ACME_EMAIL"),
	}
	if dir := os.Getenv("WEBHOOK_ACME_DIRECTORY"); dir != "" {
		m.Client = &acme.Client{DirectoryURL: dir}
	}
	return m
}

// newWebhookHandler builds the webhook path, or nil when WEBHOOK_HOST is
// unset. It primes the route table before the listener accepts, so the
// first delivery after a restart is not a 404.
func newWebhookHandler(ctx context.Context, log *slog.Logger, m *obsmetrics.GatewayMetrics, api *gateway.Client, gw *gateway.Gateway, host string) *webhook.Handler {
	if host == "" {
		return nil
	}
	h := webhook.New(webhook.Config{API: api, Dial: gw, Log: log, Metric: m, Host: host})
	if err := h.Prime(ctx); err != nil {
		log.Warn("webhook route table not primed", "event", "webhook_table_fail", "err", err.Error())
	}
	return h
}

// loadPreviewSigner parses the shared HMAC-SHA256 key from PREVIEW_SIGNING_KEY
// or PREVIEW_SIGNING_KEY_FILE. Missing or unreadable configuration returns nil
// so previews fail closed with 503 without preventing the gateway from starting.
func loadPreviewSigner(log *slog.Logger, rawKey, keyFile string) *previewtoken.Signer {
	raw := strings.TrimSpace(rawKey)
	if raw == "" && strings.TrimSpace(keyFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(keyFile))
		if err != nil {
			if os.IsNotExist(err) {
				log.Info("preview signing key file absent; previews disabled", "event", "listen", "listener", lnPreview)
			} else {
				log.Warn("preview signing key file unreadable; previews disabled", "event", "listen", "listener", lnPreview)
			}
			return nil
		}
		raw = strings.TrimSpace(string(b))
	}
	if raw == "" {
		return nil
	}
	key, err := previewtoken.ParseKey(raw)
	if err != nil {
		log.Warn("preview signing key invalid; previews disabled", "event", "listen", "listener", lnPreview)
		return nil
	}
	signer, err := previewtoken.NewSigner(key)
	if err != nil {
		log.Warn("preview signer unavailable; previews disabled", "event", "listen", "listener", lnPreview)
		return nil
	}
	return signer
}

// newPreviewHandler builds the Option A1 isolated preview proxy for
// PREVIEW_HOST, or nil when PREVIEW_HOST is unset.
func newPreviewHandler(log *slog.Logger, dial preview.GuestDialer, host, rawKey, keyFile, frameAncestors string) http.Handler {
	if strings.TrimSpace(host) == "" {
		return nil
	}
	signer := loadPreviewSigner(log, rawKey, keyFile)
	return preview.NewProxy(preview.ProxyConfig{
		Signer:         signer,
		Dial:           dial,
		FrameAncestors: frameAncestors,
		Log:            log,
	})
}

// publicListener opens :443 without asking for a certificate file: the
// public names' certificates come from the handshake itself (I-479 as
// amended). It is still closed when no name can be served, so a port open
// with nothing behind it never holds a client.
func publicListener(ls *listenerSet, log *slog.Logger, addr string) (net.Listener, bool) {
	ln, err := ls.listen(lnPreview, addr)
	if err != nil {
		log.Error("listener stopped", "event", "route_fail", "reason", lnPreview, "err", err.Error())
		return nil, false
	}
	return ln, true
}
