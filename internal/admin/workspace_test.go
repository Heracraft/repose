package admin_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	apiws "github.com/heracraft/repose/internal/api/workspaceupdate"
	wsmanifest "github.com/heracraft/repose/internal/workspaceupdate"
)

func TestWorkspacePublishAndStatus(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	hA := sha256.Sum256([]byte("amd64-v2"))
	hR := sha256.Sum256([]byte("arm64-v2"))
	var m wsmanifest.Manifest
	m.Version = "2026.12.11.2"
	m.Arches.AMD64 = wsmanifest.Asset{URL: "https://example.com/amd64", SHA256: hex.EncodeToString(hA[:])}
	m.Arches.ARM64 = wsmanifest.Asset{URL: "https://example.com/arm64", SHA256: hex.EncodeToString(hR[:])}
	signed, err := wsmanifest.Sign(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	goodRaw, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	bad := signed
	bad.Version = "2026.12.11.99" // tampered after signing
	badRaw, _ := json.Marshal(bad)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.json":
			_, _ = w.Write(goodRaw)
		case "/bad.json":
			_, _ = w.Write(badRaw)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e := &admin.Env{
		KV:                 h.KV,
		Actor:              "admin:test",
		WorkspacePubKeyPEM: pubPEM,
		HTTPClient:         srv.Client(),
	}
	e.SetPool(h.Pool)

	// Status before publish.
	out, err := run(t, e, "workspace", "status")
	if err != nil || !strings.Contains(out, "workspace rollout: none") {
		t.Fatalf("status before publish: %q (%v)", out, err)
	}

	// Tampered manifest must be rejected before storing.
	if out, err := run(t, e, "workspace", "publish", "--manifest-url", srv.URL+"/bad.json"); err == nil {
		t.Fatalf("expected bad signature rejection, got %q", out)
	}
	if r, err := apiws.Load(h.Ctx, h.Pool); err != nil || r != nil {
		t.Fatalf("tampered manifest should not have been stored: %+v (%v)", r, err)
	}

	// Publish valid manifest with flags.
	out, err = run(t, e, "workspace", "publish",
		"--manifest-url", srv.URL+"/good.json",
		"--percent", "50",
		"--security",
		"--allow-downgrade",
	)
	if err != nil {
		t.Fatalf("publish failed: %q (%v)", out, err)
	}
	if !strings.Contains(out, "2026.12.11.2") || !strings.Contains(out, "50%") || !strings.Contains(out, "security") || !strings.Contains(out, "allow-downgrade") {
		t.Fatalf("unexpected publish output: %q", out)
	}

	// Status reflects stored rollout and workspace_swap host count.
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set features = $1 where id = $2", []string{apiws.FeatureWorkspaceSwap}, h.HostID); err != nil {
		t.Fatal(err)
	}
	out, err = run(t, e, "workspace", "status")
	if err != nil || !strings.Contains(out, "2026.12.11.2") || !strings.Contains(out, "1/1 ready hosts support workspace_swap") {
		t.Fatalf("status after publish: %q (%v)", out, err)
	}

	var audited int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from audit_log where action = 'workspace_publish'").Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("expected 1 audit_log row, got %d (%v)", audited, err)
	}
}
