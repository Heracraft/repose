package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/previewtoken"
)

type stubGuestDialer struct {
	target string
}

func (s stubGuestDialer) DialGuestPort(ctx context.Context, _, _, _ string, _ int) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", s.target)
}

func TestPublicHandlerIsolatesWebhookPreviewAndStubHosts(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "guest-preview-ok:"+r.URL.Path)
	}))
	defer upstream.Close()

	keyBytes := bytes.Repeat([]byte{0xab}, 32)
	keyHex := hex.EncodeToString(keyBytes)
	signer, err := previewtoken.NewSigner(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := signer.Sign(previewtoken.Claims{
		ProjectID: "0193f0c8-2c5a-7000-8000-000000001234",
		Login:     "demo.alice",
		GuestIP:   "10.64.5.10",
		Port:      3000,
	}, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	webhookCalled := 0
	wh := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		webhookCalled++
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "webhook-ok")
	})
	ph := newPreviewHandler(log, stubGuestDialer{target: upstream.Listener.Addr().String()}, "preview.repose.run", keyHex, "", "https://repose.run")
	h := publicHandler("hooks.repose.run", wh, "preview.repose.run", ph)

	// 1. Webhook host routes strictly to webhook handler.
	req := httptest.NewRequest("POST", "/wh/123", nil)
	req.Host = "HOOKS.REPOSE.RUN:443"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || rec.Body.String() != "webhook-ok" || webhookCalled != 1 {
		t.Fatalf("webhook host = %d %q called=%d", rec.Code, rec.Body.String(), webhookCalled)
	}

	// 2. Preview host routes strictly to preview proxy.
	req = httptest.NewRequest("GET", "/p/"+tok+"/hello", nil)
	req.Host = "Preview.Repose.Run:443"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "guest-preview-ok:/hello" {
		t.Fatalf("preview host = %d %q", rec.Code, rec.Body.String())
	}
	if webhookCalled != 1 {
		t.Fatalf("preview request touched webhook handler")
	}

	// 3. Unknown host falls back to legacy stub (503 "not enabled yet"), never webhook or preview.
	req = httptest.NewRequest("GET", "/p/"+tok+"/", nil)
	req.Host = "other.repose.run"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "not enabled yet") {
		t.Fatalf("unknown host = %d %q", rec.Code, rec.Body.String())
	}
}

func TestLoadPreviewSignerEnvFileMissingAndInvalid(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))

	// 1. Missing key file -> nil signer (fail-closed 503), no startup crash.
	missing := filepath.Join(t.TempDir(), "preview.key")
	ph := newPreviewHandler(log, stubGuestDialer{}, "preview.repose.run", "", missing, "")
	rec := httptest.NewRecorder()
	ph.ServeHTTP(rec, httptest.NewRequest("GET", "/p/anything/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing key file status = %d, want 503", rec.Code)
	}

	// 2. Valid key file (with trailing newline) loads cleanly.
	keyBytes := bytes.Repeat([]byte{0xcd}, 32)
	keyHex := hex.EncodeToString(keyBytes)
	keyFile := filepath.Join(t.TempDir(), "preview.key")
	if err := os.WriteFile(keyFile, []byte(keyHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	signer := loadPreviewSigner(log, "", keyFile)
	if signer == nil {
		t.Fatal("expected valid signer from key file")
	}
	tok, _, err := signer.Sign(previewtoken.Claims{
		ProjectID: "0193f0c8-2c5a-7000-8000-000000001234",
		Login:     "demo.alice",
		GuestIP:   "10.64.1.2",
		Port:      5173,
	}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signer.Verify(tok, time.Now()); err != nil {
		t.Fatalf("verify from file-loaded signer: %v", err)
	}

	// 3. Invalid key returns nil and never logs the raw secret value.
	badSecret := "too-short-secret-value-must-not-be-logged"
	if got := loadPreviewSigner(log, badSecret, ""); got != nil {
		t.Fatal("expected nil signer for weak key")
	}
	if strings.Contains(logs.String(), badSecret) || strings.Contains(logs.String(), keyHex) {
		t.Fatalf("logs leaked secret material: %s", logs.String())
	}
}

func TestWebhookManagerAndTLSIncludePreviewHost(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cacheDir := filepath.Join(t.TempDir(), "acme")

	hosts := nonEmptyHosts("hooks.repose.run", "preview.repose.run")
	mgr := webhookManager(log, hosts, cacheDir)
	if mgr == nil {
		t.Fatal("expected autocert.Manager")
	}
	if err := mgr.HostPolicy(context.Background(), "hooks.repose.run"); err != nil {
		t.Fatalf("HostPolicy(hooks.repose.run) rejected: %v", err)
	}
	if err := mgr.HostPolicy(context.Background(), "preview.repose.run"); err != nil {
		t.Fatalf("HostPolicy(preview.repose.run) rejected: %v", err)
	}
	if err := mgr.HostPolicy(context.Background(), "evil.example.com"); err == nil {
		t.Fatal("HostPolicy accepted unknown host")
	}

	// webhookTLS rejects unknown SNI without touching autocert when no static cert exists.
	tlsCfg := webhookTLS(log, hosts, mgr, "", "")
	if tlsCfg == nil {
		t.Fatal("expected tls.Config")
	}
	wantProtos := map[string]bool{"acme-tls/1": true, "h2": true, "http/1.1": true}
	for _, p := range tlsCfg.NextProtos {
		delete(wantProtos, p)
	}
	if len(wantProtos) != 0 {
		t.Fatalf("tlsCfg.NextProtos = %v, missing %v", tlsCfg.NextProtos, wantProtos)
	}
	if _, err := tlsCfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "evil.example.com"}); err == nil || !strings.Contains(err.Error(), "no certificate") {
		t.Fatalf("unknown SNI err = %v, want no certificate error", err)
	}
}
