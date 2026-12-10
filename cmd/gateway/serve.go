package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/gateway"
	"github.com/heracraft/repose/internal/gateway/webhook"
	"github.com/heracraft/repose/internal/obs"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
)

// serve runs the SSH gateway and its side listeners until ctx is cancelled,
// or until it has handed over to a new gateway (DECISIONS I-471) and its
// last relay has ended.
func serve(ctx context.Context) error {
	log := obs.NewLogger(obs.LogOptions{Component: obs.ComponentGateway, Level: logLevel()})
	reg := obsmetrics.NewVersion(obs.ComponentGateway, version)
	m := obsmetrics.NewGatewayMetrics(reg)

	inherited, err := inheritedListeners()
	if err != nil {
		return err
	}
	ls := &listenerSet{inherited: inherited}
	defer ls.closeUnused()

	api, err := apiClient()
	if err != nil {
		return err
	}
	host, err := hostSigner()
	if err != nil {
		return err
	}
	gwKey, err := gatewaySigner()
	if err != nil {
		return err
	}

	gw, err := gateway.New(gateway.Config{
		API:        api,
		HostKey:    host,
		GatewayKey: gwKey,
		GuestPort:  22,
		Log:        log,
		Metrics:    m,
		Dial:       guestDial,
	})
	if err != nil {
		return err
	}
	// Fetch the CA and revocation list before accepting; if the api is down
	// the gateway still binds and refuses connections with the documented
	// message until a refresh succeeds (§6).
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if err := gw.Prime(pctx); err != nil {
		log.Warn("prime failed; starting with an empty cache", "event", "route_fail", "reason", "prime", "err", err.Error())
	}
	cancel()

	// The ssh socket is systemd's (gateway-ssh.socket, I-470) or the
	// previous gateway's; bound here only outside systemd.
	ln, err := ls.listen(lnSSH, env("GATEWAY_LISTEN", ":22"))
	if err != nil {
		return fmt.Errorf("gateway listen: %w", err)
	}
	log.Info("gateway listening", "event", "listen", "addr", ln.Addr().String())

	// accepting ends on SIGTERM or once a handover is done; relays end on
	// SIGTERM only, so after a handover they run until each ends.
	accepting, stopAccepting := context.WithCancel(ctx)
	defer stopAccepting()
	passOn := []namedListener{{lnSSH, ln}}

	var wg sync.WaitGroup
	run := func(name string, fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}

	relaysDone := make(chan struct{})
	refreshing, stopRefresh := context.WithCancel(ctx)
	defer stopRefresh()
	run("refresh", func() { gw.RefreshLoop(refreshing) })
	run("serve", func() {
		defer close(relaysDone)
		go func() {
			<-accepting.Done()
			_ = ln.Close()
		}()
		if err := gw.Serve(ctx, ln); err != nil {
			log.Error("gateway serve stopped", "event", "route_fail", "reason", "serve", "err", err.Error())
		}
	})

	// Metrics on the WireGuard address only (docs/ops/OBSERVABILITY.md).
	if addr := os.Getenv("METRICS_LISTEN"); addr != "" {
		if mln, err := metricsListener(ls, addr); err != nil {
			log.Error("listener disabled", "event", "route_fail", "reason", "metrics", "err", err.Error())
		} else {
			passOn = append(passOn, namedListener{lnMetrics, mln})
			run("metrics", func() { serveHTTP(accepting, log, "metrics", mln, metricsHandler(reg), "", "") })
		}
	}

	// Hook ingest on the WireGuard address :8443 with the edge's internal
	// certificate; guests reach it only over WireGuard (§5.7).
	if addr := os.Getenv("HOOK_LISTEN"); addr != "" {
		hi := gateway.NewHookIngest(api, log, m)
		if hln, ok := tlsListener(ls, log, lnHook, addr, os.Getenv("HOOK_TLS_CERT"), os.Getenv("HOOK_TLS_KEY")); ok {
			passOn = append(passOn, namedListener{lnHook, hln})
			run("hook-ingest", func() {
				serveHTTP(accepting, log, "hook-ingest", hln, hi.Handler(), os.Getenv("HOOK_TLS_CERT"), os.Getenv("HOOK_TLS_KEY"))
			})
		}
	}

	// The browser view's relay on the WireGuard address :6081
	// (DECISIONS I-1216). The api is the only caller, and its own client
	// certificate from the api's CA is what admits it: the nftables rule
	// that narrows the port to the control plane's /32 is a filter, not
	// the credential.
	if addr := os.Getenv("VIEW_LISTEN"); addr != "" {
		raw, tlsCfg, err := viewListener(ls, addr, os.Getenv("VIEW_TLS_CERT"), os.Getenv("VIEW_TLS_KEY"), os.Getenv("API_CA"))
		if err != nil {
			log.Error("listener disabled", "event", "route_fail", "reason", lnView, "err", err.Error())
		} else {
			passOn = append(passOn, namedListener{lnView, raw})
			vr := gateway.NewViewRelay(gw, log, m)
			run("view-relay", func() { serveView(accepting, log, vr, tls.NewListener(raw, tlsCfg)) })
		}
	}

	// The public :443: webhook deliveries on WEBHOOK_HOST (DECISIONS I-1110),
	// isolated app previews on PREVIEW_HOST (DECISIONS I-2087), and the
	// preview stub on every other name (§5.8, §5.9).
	webhookHost := strings.TrimSpace(os.Getenv("WEBHOOK_HOST"))
	previewHost := strings.TrimSpace(os.Getenv("PREVIEW_HOST"))
	acmeHosts := nonEmptyHosts(webhookHost, previewHost)
	acme := webhookManager(log, acmeHosts, os.Getenv("WEBHOOK_ACME_CACHE"))
	if acme == nil {
		webhookHost = ""
	}
	if tlsCfg := webhookTLS(log, acmeHosts, acme, os.Getenv("PREVIEW_TLS_CERT"), os.Getenv("PREVIEW_TLS_KEY")); tlsCfg != nil {
		if pln, ok := publicListener(ls, log, env("PREVIEW_LISTEN", ":443")); ok {
			passOn = append(passOn, namedListener{lnPreview, pln})
			wh := newWebhookHandler(ctx, log, m, api, gw, webhookHost)
			if wh != nil {
				run("webhooks", func() { wh.Run(refreshing) })
			}
			ph := newPreviewHandler(log, gw, previewHost, os.Getenv("PREVIEW_SIGNING_KEY"), os.Getenv("PREVIEW_SIGNING_KEY_FILE"), os.Getenv("PREVIEW_FRAME_ANCESTORS"))
			handler := publicHandler(webhookHost, handlerOrNil(wh), previewHost, ph)
			run("preview", func() { serveTLS(accepting, log, "preview", pln, handler, tlsCfg) })
		}
	} else {
		log.Warn("listener disabled: no certificate", "event", "listen", "listener", lnPreview)
	}
	ls.closeUnused()

	ctl, err := listenControl(env("GATEWAY_CONTROL", controlDefault), log, func() []namedListener { return passOn })
	if err != nil {
		// Without the control socket the gateway serves as before and a
		// reload fails, which says so; nothing here is worth not serving.
		log.Error("handover disabled", "event", "listen", "listener", "control", "err", err.Error())
	} else {
		run("control", func() { ctl.serve(accepting) })
	}

	// Serving on every socket: tell the gateway handing over, if any, and
	// systemd (Type=notify).
	signalReady()
	_ = sdNotify("READY=1")

	handedOver := make(chan struct{})
	if ctl != nil {
		handedOver = ctl.handedOver
	}
	select {
	case <-ctx.Done():
		log.Info("gateway shutting down", "event", "session_close", "reason", "signal")
	case <-handedOver:
		log.Info("gateway draining", "event", "handover", "result", "draining", "relays", gw.Open())
		stopAccepting()
		// systemd must have read MAINPID= before this process may end
		// (the barrier usually guarantees it already).
		time.Sleep(drainFloor)
		select {
		case <-relaysDone:
		case <-ctx.Done():
		}
		log.Info("gateway drained", "event", "handover", "result", "drained")
	}
	stopAccepting()
	<-relaysDone
	stopRefresh()
	wg.Wait()
	return nil
}

// guestDial replaces the dial to a guest in this package's process tests;
// nil is the WireGuard dial.
var guestDial func(ctx context.Context, network, addr string) (net.Conn, error)

// drainFloor is the least a gateway that handed over lives on.
const drainFloor = 2 * time.Second

// tlsListener is the listener for a TLS side server, or false (logged)
// when its certificate is not there yet: the relay runs before workstream
// 11 has placed the certs. The certificate is loaded before the port is
// opened: a port open with nothing serving it holds clients until they
// time out, where a closed one refuses them at once (I-479).
func tlsListener(ls *listenerSet, log *slog.Logger, name, addr, certFile, keyFile string) (net.Listener, bool) {
	if certFile == "" || keyFile == "" {
		log.Warn("listener disabled: no certificate", "event", "listen", "listener", name)
		return nil, false
	}
	if _, err := tls.LoadX509KeyPair(certFile, keyFile); err != nil {
		log.Warn("listener disabled: certificate does not load", "event", "listen", "listener", name, "err", err.Error())
		return nil, false
	}
	ln, err := ls.listen(name, addr)
	if err != nil {
		log.Error("listener stopped", "event", "route_fail", "reason", name, "err", err.Error())
		return nil, false
	}
	return ln, true
}

// viewListener binds the browser view's relay and returns the raw
// listener (which a handover passes on) with the TLS configuration to
// wrap it in: the edge's internal certificate, and a client certificate
// from the api's CA whose name is `api` and nothing else. That pinning is
// the mirror of the api's own /internal listener, which admits the
// gateway's certificate alone (I-431), and it is what makes a source
// address on wg0 a filter rather than a credential.
//
// Like the metrics listener, it refuses an address that binds every
// interface: this port is reachable over WireGuard only.
func viewListener(ls *listenerSet, addr, certFile, keyFile, caFile string) (net.Listener, *tls.Config, error) {
	if certFile == "" || keyFile == "" {
		return nil, nil, fmt.Errorf("VIEW_LISTEN is set without VIEW_TLS_CERT and VIEW_TLS_KEY")
	}
	if caFile == "" {
		return nil, nil, fmt.Errorf("VIEW_LISTEN needs API_CA: the api's client certificate is what authenticates the view leg")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, nil, fmt.Errorf("view address %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		return nil, nil, fmt.Errorf("view address %q binds every interface; bind the WireGuard address", addr)
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("view certificate: %w", err)
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, nil, fmt.Errorf("API_CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, nil, fmt.Errorf("API_CA: no certificate in %s", caFile)
	}
	cfg := pki.RequireClientName(&tls.Config{
		Certificates: []tls.Certificate{pair},
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS13,
	}, pki.APIClientName)
	ln, err := ls.listen(lnView, addr)
	if err != nil {
		return nil, nil, err
	}
	return ln, cfg, nil
}

// serveView runs the view relay until ctx ends.
func serveView(ctx context.Context, log *slog.Logger, vr *gateway.ViewRelay, ln net.Listener) {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	log.Info("listener up", "event", "listen", "listener", lnView, "addr", ln.Addr().String())
	// Serve only ever returns the accept error that ended it, which after
	// a shutdown is the listener this function closed.
	err := vr.Serve(ln)
	if ctx.Err() == nil {
		log.Error("listener stopped", "event", "route_fail", "reason", lnView, "err", err.Error())
	}
}

// metricsListener refuses an address that binds every interface, as
// obsmetrics.Serve does: docs/ops/OBSERVABILITY.md requires the WireGuard
// address.
func metricsListener(ls *listenerSet, addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("metrics address %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		return nil, fmt.Errorf("metrics address %q binds every interface; bind the WireGuard address (docs/ops/OBSERVABILITY.md)", addr)
	}
	return ls.listen(lnMetrics, addr)
}

func metricsHandler(reg *obsmetrics.Metrics) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", reg.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

// sideServer is the http.Server for the metrics, hook-ingest and public
// :443 listeners. None of them holds a long stream (the view relay has
// its own), so every connection has a deadline: without one, a guest on
// :8443 or anyone on :443 could open connections and hold them idle, or
// send a body slowly, for ever, each a descriptor and buffers in the
// process that also carries every SSH session (ENG-284). The write
// deadline is past the webhook's 30 s wait for the app.
func sideServer(h http.Handler, cfg *tls.Config) *http.Server {
	return &http.Server{
		Handler:           h,
		TLSConfig:         cfg,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// serveHTTP serves h on ln (over TLS when certFile is set) until ctx ends.
// Shutting down closes this process's descriptor only; after a handover
// the new gateway's copy keeps the socket.
func serveHTTP(ctx context.Context, log *slog.Logger, name string, ln net.Listener, h http.Handler, certFile, keyFile string) {
	srv := sideServer(h, &tls.Config{MinVersion: tls.VersionTLS12})
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("listener up", "event", "listen", "listener", name, "addr", ln.Addr().String())
	var err error
	if certFile != "" {
		err = srv.ServeTLS(ln, certFile, keyFile)
	} else {
		err = srv.Serve(ln)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		// ServeTLS returns before serving when the certificate fails, and
		// leaves the listener open; close it so the port refuses.
		_ = ln.Close()
		log.Error("listener stopped", "event", "route_fail", "reason", name, "err", err.Error())
	}
}

// handlerOrNil keeps a typed nil out of an interface: a nil
// *webhook.Handler in an http.Handler is not nil, and publicHandler
// reads nil as "no webhook name".
func handlerOrNil(h *webhook.Handler) http.Handler {
	if h == nil {
		return nil
	}
	return h
}

// serveTLS serves h on ln under cfg until ctx ends. It is serveHTTP with
// the certificate decided per handshake rather than read from a file.
func serveTLS(ctx context.Context, log *slog.Logger, name string, ln net.Listener, h http.Handler, cfg *tls.Config) {
	srv := sideServer(h, cfg)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("listener up", "event", "listen", "listener", name, "addr", ln.Addr().String())
	if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		_ = ln.Close()
		log.Error("listener stopped", "event", "route_fail", "reason", name, "err", err.Error())
	}
}

func logLevel() slog.Level {
	switch os.Getenv("LOG_LEVEL") {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
