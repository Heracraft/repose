package workspaceupdate_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	apiws "github.com/heracraft/repose/internal/api/workspaceupdate"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostrollout"
	wsmanifest "github.com/heracraft/repose/internal/workspaceupdate"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type fakeSender struct {
	mu   sync.Mutex
	sent []sentCmd
}

type sentCmd struct {
	hostID uuid.UUID
	cmd    *hostdv1.Command
}

func (s *fakeSender) Send(_ context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentCmd{hostID: hostID, cmd: cmd})
	return nil
}

func (s *fakeSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func (s *fakeSender) all() []sentCmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentCmd(nil), s.sent...)
}

func testSigner(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	return priv, pubPEM
}

func testManifestWithKey(t *testing.T, priv *ecdsa.PrivateKey, version string) []byte {
	t.Helper()
	h1 := sha256.Sum256([]byte("amd64-" + version))
	h2 := sha256.Sum256([]byte("arm64-" + version))
	var m wsmanifest.Manifest
	m.Version = version
	m.Arches.AMD64 = wsmanifest.Asset{URL: "https://example.com/amd64", SHA256: hex.EncodeToString(h1[:])}
	m.Arches.ARM64 = wsmanifest.Asset{URL: "https://example.com/arm64", SHA256: hex.EncodeToString(h2[:])}
	signed, err := wsmanifest.Sign(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSaveLoadAndDeliveryOnHelloAndNotify(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	priv, pubPEM := testSigner(t)
	raw := testManifestWithKey(t, priv, "2026.12.11.2")

	// Mark host as advertising workspace_swap.
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set features = $1 where id = $2", []string{apiws.FeatureWorkspaceSwap}, h.HostID); err != nil {
		t.Fatal(err)
	}

	// Reject bad signature before storing.
	if _, err := apiws.Save(h.Ctx, h.Pool, apiws.Rollout{
		ManifestJSON: json.RawMessage(`{"version":"2026.12.11.2","signature":"bad"}`),
		Percent:      100,
	}, pubPEM); err == nil {
		t.Fatal("expected Save to reject invalid signature")
	}

	// Save valid rollout.
	saved, err := apiws.Save(h.Ctx, h.Pool, apiws.Rollout{
		ManifestJSON: raw,
		Percent:      100,
		Security:     true,
	}, pubPEM)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.Version != "2026.12.11.2" {
		t.Fatalf("saved version %q", saved.Version)
	}

	loaded, err := apiws.Load(h.Ctx, h.Pool)
	if err != nil || loaded == nil || loaded.Version != "2026.12.11.2" || !loaded.Security {
		t.Fatalf("Load: %+v (%v)", loaded, err)
	}

	snd := &fakeSender{}
	svc := &apiws.Service{
		Pool:      h.Pool,
		Send:      snd,
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval:  50 * time.Millisecond,
		PubKeyPEM: pubPEM,
	}

	// Host without feature must NOT receive SetWorkspaceBinary on Hello.
	svc.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{"erofs"}})
	if snd.count() != 0 {
		t.Fatalf("expected 0 sends without feature, got %d", snd.count())
	}

	// Host WITH workspace_swap receives SetWorkspaceBinary on Hello.
	svc.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{"erofs", apiws.FeatureWorkspaceSwap}})
	if snd.count() != 1 {
		t.Fatalf("expected 1 send on Hello, got %d", snd.count())
	}
	got := snd.all()[0]
	if got.hostID != h.HostID || !got.cmd.GetSetWorkspaceBinary().GetSecurity() {
		t.Fatalf("unexpected sent cmd: %+v", got)
	}

	// Failure result clears delivered cache so next Run tick retries.
	if !svc.OnResult(h.Ctx, h.HostID, &hostdv1.Result{
		CommandId: got.cmd.CommandId,
		Ok:        false,
		Error:     &hostdv1.Error{Code: "internal", Message: "fetch failed"},
	}) {
		t.Fatal("OnResult should claim workspace-swap- command")
	}

	ctx, cancel := context.WithCancel(h.Ctx)
	defer cancel()
	go svc.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && snd.count() < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	if snd.count() < 2 {
		t.Fatalf("expected retry delivery after failure, got %d sends", snd.count())
	}

	// Publishing a new version notifies Run loop immediately.
	rawV3 := testManifestWithKey(t, priv, "2026.12.11.3")
	if _, err := apiws.Save(h.Ctx, h.Pool, apiws.Rollout{
		ManifestJSON:   rawV3,
		Percent:        100,
		AllowDowngrade: true,
	}, pubPEM); err != nil {
		t.Fatalf("Save v3: %v", err)
	}

	before := snd.count()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && snd.count() <= before {
		time.Sleep(20 * time.Millisecond)
	}
	if snd.count() <= before {
		t.Fatal("expected publish NOTIFY to push new rollout")
	}
	last := snd.all()[snd.count()-1]
	if !last.cmd.GetSetWorkspaceBinary().GetAllowDowngrade() {
		t.Fatal("expected allow_downgrade=true on v3 command")
	}
}

func TestEligibleBucketing(t *testing.T) {
	id := uuid.MustParse("0192f0a1-1111-7000-8000-000000000001")
	b := hostrollout.Bucket(id.String())

	if apiws.Eligible(id, false, 0) || apiws.Eligible(id, true, 0) {
		t.Fatal("percent=0 must match no host")
	}
	if !apiws.Eligible(id, false, 100) || !apiws.Eligible(id, true, 100) {
		t.Fatal("percent=100 must match all hosts")
	}
	// Cloud hosts canary first for percent > 0.
	if !apiws.Eligible(id, false, 1) {
		t.Fatal("cloud host should match percent=1")
	}
	// Owned hosts follow deterministic bucket.
	if b > 0 && apiws.Eligible(id, true, b) {
		t.Fatalf("owned host in bucket %d should not match percent=%d", b, b)
	}
	if !apiws.Eligible(id, true, b+1) {
		t.Fatalf("owned host in bucket %d should match percent=%d", b, b+1)
	}
}
