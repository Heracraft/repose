// Command connector-proxy is the connector proxy on the control plane
// (DECISIONS I-1836): a container of its own on the control VM, port
// 8446 on the VNet and WireGuard addresses only, holding one key seed in
// memory. The package is internal/connproxy; the contract is
// docs/interfaces/connector-proxy.md; the Coolify resource is
// ops/coolify/connector-proxy.env.example.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/connproxy"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/obs"
)

var version = "dev"

// config is the proxy's environment (ops/coolify/connector-proxy.env.example).
type config struct {
	Listen        string // CONNECTOR_PROXY_LISTEN, :8446
	HealthListen  string // CONNECTOR_PROXY_HEALTH_LISTEN, 127.0.0.1:8447
	MetricsListen string // CONNECTOR_PROXY_METRICS_LISTEN, "" for none
	APIURL        string // CONNECTOR_PROXY_API_URL, https://10.200.3.4:8444
	APIServerName string // CONNECTOR_PROXY_API_SERVER_NAME
	CA            []byte // CONNECTOR_PROXY_CA (PEM): the api's CA, for both directions
	Cert, Key     []byte // CONNECTOR_PROXY_CERT, _KEY: the server certificate
	ClientCert    []byte // CONNECTOR_PROXY_CLIENT_CERT, _KEY: common name connector-proxy
	ClientKey     []byte
	VaultURL      string // CONNECTOR_PROXY_KEYVAULT_URL
	WrapKeyName   string // CONNECTOR_PROXY_WRAP_KEY, connector-wrap
	WrapKeyFile   string // CONNECTOR_PROXY_WRAP_KEY_FILE: an RSA PEM instead of Key Vault (staging, tests)
	RootKey       []string
	LogLevel      string
}

// value reads NAME, or the file NAME_FILE names.
func value(name string) ([]byte, error) {
	if f := os.Getenv(name + "_FILE"); f != "" {
		return os.ReadFile(f)
	}
	return []byte(os.Getenv(name)), nil
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func loadConfig() (config, error) {
	c := config{
		Listen:        env("CONNECTOR_PROXY_LISTEN", ":8446"),
		HealthListen:  env("CONNECTOR_PROXY_HEALTH_LISTEN", "127.0.0.1:8447"),
		MetricsListen: os.Getenv("CONNECTOR_PROXY_METRICS_LISTEN"),
		APIURL:        os.Getenv("CONNECTOR_PROXY_API_URL"),
		APIServerName: os.Getenv("CONNECTOR_PROXY_API_SERVER_NAME"),
		VaultURL:      os.Getenv("CONNECTOR_PROXY_KEYVAULT_URL"),
		WrapKeyName:   env("CONNECTOR_PROXY_WRAP_KEY", "connector-wrap"),
		WrapKeyFile:   os.Getenv("CONNECTOR_PROXY_WRAP_KEY_FILE"),
		RootKey:       strings.Split(os.Getenv("CONNECTOR_PROXY_ROOT_KEY"), ","),
		LogLevel:      env("LOG_LEVEL", "info"),
	}
	var err error
	for _, v := range []struct {
		name string
		dst  *[]byte
	}{{"CONNECTOR_PROXY_CA", &c.CA}, {"CONNECTOR_PROXY_CERT", &c.Cert}, {"CONNECTOR_PROXY_KEY", &c.Key},
		{"CONNECTOR_PROXY_CLIENT_CERT", &c.ClientCert}, {"CONNECTOR_PROXY_CLIENT_KEY", &c.ClientKey}} {
		if *v.dst, err = value(v.name); err != nil {
			return c, fmt.Errorf("%s: %w", v.name, err)
		}
		if len(*v.dst) == 0 {
			return c, fmt.Errorf("%s is required", v.name)
		}
	}
	if c.APIURL == "" {
		return c, errors.New("CONNECTOR_PROXY_API_URL is required")
	}
	if c.VaultURL == "" && c.WrapKeyFile == "" {
		return c, errors.New("CONNECTOR_PROXY_KEYVAULT_URL (or CONNECTOR_PROXY_WRAP_KEY_FILE) is required")
	}
	return c, nil
}

func main() {
	fs := flag.NewFlagSet("connector-proxy", flag.ExitOnError)
	healthcheck := fs.Bool("healthcheck", false, "probe this container's health listener and exit 0 when healthy (the image has no shell or curl)")
	_ = fs.Parse(os.Args[1:]) // ExitOnError: a bad flag exits before this returns
	if *healthcheck {
		os.Exit(probe())
	}
	harden()
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "connector-proxy:", err)
		os.Exit(2)
	}
	lv, lerr := obs.ParseLevel(cfg.LogLevel)
	log := obs.NewLogger(obs.LogOptions{Component: obs.ComponentConnectorProxy, Level: lv})
	if lerr != nil {
		log.Warn("unknown log level; using info", "event", "start", "reason", "bad_log_level")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx, cfg, log); err != nil {
		log.Error("connector proxy stopped", "event", "shutdown", "err", err.Error())
		os.Exit(1)
	}
}

// probe is the image's HEALTHCHECK.
func probe() int {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + env("CONNECTOR_PROXY_HEALTH_LISTEN", "127.0.0.1:8447") + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: status", resp.StatusCode)
		return 1
	}
	return 0
}

// keyRetry is the wait between tries to read the key rows from the api
// at start; the proxy serves nothing until it has a key.
const keyRetry = 5 * time.Second

func run(ctx context.Context, cfg config, log *slog.Logger) error {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cfg.CA) {
		return errors.New("CONNECTOR_PROXY_CA holds no certificate")
	}
	srvCert, err := tls.X509KeyPair(cfg.Cert, cfg.Key)
	if err != nil {
		return fmt.Errorf("server certificate: %w", err)
	}
	cliCert, err := tls.X509KeyPair(cfg.ClientCert, cfg.ClientKey)
	if err != nil {
		return fmt.Errorf("client certificate: %w", err)
	}
	api := connproxy.NewAPIClient(cfg.APIURL, &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{Certificates: []tls.Certificate{cliCert}, RootCAs: pool, ServerName: cfg.APIServerName, MinVersion: tls.VersionTLS13},
		ForceAttemptHTTP2: true, Proxy: nil, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
	}})
	var wrap connproxy.Wrapper
	if cfg.WrapKeyFile != "" {
		wrap = &park.FileKey{Path: cfg.WrapKeyFile}
		log.Warn("seed wrapped with a key file, not Key Vault", "event", "start", "part", "keys")
	} else {
		// The app registration's client secret is in AZURE_CLIENT_ID,
		// AZURE_TENANT_ID and AZURE_CLIENT_SECRET: the default credential
		// chain reads them first (the control VM has no managed identity).
		kv, err := park.NewKeyVault(cfg.VaultURL, cfg.WrapKeyName, "")
		if err != nil {
			return err
		}
		wrap = kv
	}

	lists := connproxy.NewLists(nil)
	metrics := connproxy.NewMetrics(func() float64 {
		if a := lists.Age(); a < 1<<62 {
			return a.Seconds()
		}
		return -1
	})
	go lists.Pull(ctx, api, log)

	var ring *connproxy.Ring
	for {
		r, res, err := connproxy.LoadRing(ctx, api, wrap, cfg.RootKey, nil)
		if err == nil {
			ring = r
			if res.Created {
				metrics.KeyEvent("created")
				// The fingerprint goes to stdout too: the conductor pins it
				// as CONNECTOR_PROXY_ROOT_KEY and restarts (§17 item 3).
				fmt.Printf("connector proxy key created; pin CONNECTOR_PROXY_ROOT_KEY=%s and restart\n", res.Fingerprint)
				log.Log(ctx, obs.LevelNotice, "first key created; pin its fingerprint", "event", "connector_proxy_key", "outcome", "created", "cert_fingerprint", res.Fingerprint)
			} else {
				for i := 0; i < res.Keys; i++ {
					metrics.KeyEvent("unwrapped")
				}
				log.Info("keys unwrapped", "event", "connector_proxy_key", "outcome", "unwrapped", "keys", res.Keys,
					"cert_fingerprint", res.Fingerprint)
			}
			break
		}
		if tlsRefusal(err) {
			// Retrying cannot fix a certificate: say which listener it is
			// (critic P1-1: pointed at the gateway's /internal on 8444, the
			// api refuses the proxy's certificate on every try).
			return fmt.Errorf("the api at %s and the proxy refused each other's certificate: CONNECTOR_PROXY_API_URL must be api-grpc's API_CONNECTOR_PROXY_LISTEN, and the proxy's client certificate must be named connector-proxy: %w", cfg.APIURL, err)
		}
		var apiErr *connproxy.APIError
		if errors.Is(err, connproxy.ErrNoPin) || (!errors.As(err, &apiErr) && !isTransient(err)) {
			return err
		}
		log.Warn("key rows not read; trying again", "event", "connector_proxy_key", "outcome", "retry", "err", err.Error())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(keyRetry):
		}
	}

	egress := connproxy.NewEgress(api, log)
	go egress.Run(ctx)
	srv := &connproxy.Server{Ring: ring, Lists: lists, Upstream: connproxy.PublicTransport(), Events: api, Egress: egress, Log: log, Metrics: metrics}
	hs := &http.Server{
		Addr: cfg.Listen, Handler: srv, TLSConfig: connproxy.TLSConfig(srvCert, pool),
		// Headers within 10 s; no write timeout, since a relayed MCP
		// stream lasts as long as the agent's session; an idle client
		// connection (hostd's pool) closes after 2 minutes.
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	health := http.NewServeMux()
	health.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	hsrv := &http.Server{Addr: cfg.HealthListen, Handler: health, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hsrv.ListenAndServe() }() // only the image's own healthcheck reads it; a failure shows there
	if cfg.MetricsListen != "" {
		mux := http.NewServeMux()
		mux.Handle("/metrics", metrics.Handler())
		msrv := &http.Server{Addr: cfg.MetricsListen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = msrv.ListenAndServe() }() // Prometheus's target going down is the alert
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServeTLS("", "") }()
	log.Info("connector proxy serving", "event", "start", "listen", cfg.Listen, "version", version)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = hsrv.Shutdown(sctx)
	return hs.Shutdown(sctx)
}

// tlsRefusal: a handshake that failed on a certificate, either side's.
func tlsRefusal(err error) bool {
	var alert tls.AlertError
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &alert) || errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &host) || errors.As(err, &invalid) {
		return true
	}
	m := err.Error()
	return strings.Contains(m, "tls: ") && (strings.Contains(m, "certificate") || strings.Contains(m, "bad record"))
}

// isTransient: the api is not up yet, or its answer was lost.
func isTransient(err error) bool {
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne) || strings.Contains(err.Error(), "connection refused") || strings.Contains(err.Error(), "no such host") ||
		strings.Contains(err.Error(), "EOF") || strings.Contains(err.Error(), "reset by peer")
}
