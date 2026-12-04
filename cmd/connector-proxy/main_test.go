package main

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/connproxy"
)

// TestWrongListenerIsANamedFatal (critic P1-1): pointed at a listener that
// demands another client name (the gateway's /internal), the proxy's key
// read fails on the handshake, which tlsRefusal names, so the start ends
// with the listener named instead of a crash loop.
func TestWrongListenerIsANamedFatal(t *testing.T) {
	ca, _ := pki.Generate("repose test ca")
	srvCert, _ := ca.ServerTLS("127.0.0.1")
	api := httptest.NewUnstartedServer(http.NotFoundHandler())
	api.TLS = pki.RequireClientName(&tls.Config{Certificates: []tls.Certificate{srvCert}, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS13}, pki.GatewayClientName)
	api.StartTLS()
	defer api.Close()
	cli, _ := ca.ClientTLS("connector-proxy")
	c := connproxy.NewAPIClient(api.URL, &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{cli}, RootCAs: ca.Pool(), MinVersion: tls.VersionTLS13}}})
	_, err := c.Keys(context.Background())
	if err == nil || !tlsRefusal(err) || isTransient(err) && !tlsRefusal(err) {
		t.Fatalf("err %v: tlsRefusal=%v", err, tlsRefusal(err))
	}
	t.Logf("wrong listener: %v -> tlsRefusal=true", err)
}
