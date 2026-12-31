package layer_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/heracraft/repose/internal/layer"
)

func testKeys(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return priv, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func TestAgentPackBuildSignVerifyAndDomainSeparation(t *testing.T) {
	priv, pubPEM := testKeys(t)
	_, otherPubPEM := testKeys(t)

	root := t.TempDir()
	bin := filepath.Join(root, "claude")
	if err := os.WriteFile(bin, []byte("fake-claude-binary-v2.1.358"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lib", "helper.js"), []byte("console.log('ok')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("lib/helper.js", filepath.Join(root, "helper-link")); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	rel, err := layer.BuildAgentRelease(root, outDir, layer.AgentManifest{
		Agent:      "claude",
		Version:    "2.1.358",
		Arch:       "amd64",
		Entrypoint: "claude",
		Selfcheck:  []string{"--version"},
	}, priv)
	if err != nil {
		t.Fatalf("BuildAgentRelease: %v", err)
	}
	if len(rel.Manifest.Files) != 3 {
		t.Fatalf("expected 3 files, got %d", len(rel.Manifest.Files))
	}

	// OpenAgentRelease verifies signature and blobs.
	opened, err := layer.OpenAgentRelease(outDir, []string{pubPEM})
	if err != nil {
		t.Fatalf("OpenAgentRelease: %v", err)
	}
	if opened.Manifest.Agent != "claude" || opened.Manifest.Version != "2.1.358" {
		t.Fatalf("unexpected manifest: %+v", opened.Manifest)
	}

	// Wrong key must fail with ErrSignature.
	if _, err := layer.OpenAgentRelease(outDir, []string{otherPubPEM}); !errors.Is(err, layer.ErrSignature) {
		t.Fatalf("wrong key err = %v, want ErrSignature", err)
	}

	// Stream pack and unpack.
	var pack bytes.Buffer
	if err := rel.WritePack(&pack, nil); err != nil {
		t.Fatalf("WritePack: %v", err)
	}

	// Domain separation: an agent pack must NEVER open as a core layer pack.
	if _, err := layer.OpenPack(bytes.NewReader(pack.Bytes()), []string{pubPEM}); err == nil {
		t.Fatal("agent pack opened as core layer pack; domain separation broken")
	}

	// Domain separation: a core layer pack must NEVER open as an agent pack.
	coreRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(coreRoot, "usr/local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coreRoot, "usr/local/bin/repose-layer"), []byte("core"), 0o755); err != nil {
		t.Fatal(err)
	}
	coreRel, err := layer.Build(coreRoot, t.TempDir(), layer.Spec{Paths: []string{"/usr/local/bin/*"}}, layer.Manifest{Version: "2026.12.29.1", Arch: "amd64"}, priv)
	if err != nil {
		t.Fatal(err)
	}
	var corePack bytes.Buffer
	if err := coreRel.WritePack(&corePack, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := layer.OpenAgentPack(bytes.NewReader(corePack.Bytes()), []string{pubPEM}); err == nil {
		t.Fatal("core layer pack opened as agent pack; domain separation broken")
	}

	// Round-trip streaming blobs and verify delta skip with `have`.
	p, err := layer.OpenAgentPack(bytes.NewReader(pack.Bytes()), []string{pubPEM})
	if err != nil {
		t.Fatalf("OpenAgentPack: %v", err)
	}
	have := map[string]bool{}
	for {
		var buf bytes.Buffer
		sha, err := p.Next(func(string) (io.Writer, error) { return &buf, nil })
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		have[sha] = true
	}
	p.Close()
	if len(have) != 2 {
		t.Fatalf("expected 2 unique blobs, got %d", len(have))
	}

	// Delta pack when receiver already has all blobs must carry 0 blobs.
	var delta bytes.Buffer
	if err := rel.WritePack(&delta, have); err != nil {
		t.Fatal(err)
	}
	if delta.Len() >= pack.Len() {
		t.Fatalf("delta pack (%d B) should be smaller than full pack (%d B)", delta.Len(), pack.Len())
	}
	dp, err := layer.OpenAgentPack(bytes.NewReader(delta.Bytes()), []string{pubPEM})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dp.Next(func(string) (io.Writer, error) { return io.Discard, nil })
	dp.Close()
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected 0 blobs in delta pack, got err=%v", err)
	}
}

func TestAgentPackRejectsSymlinkEscapeAndBadNames(t *testing.T) {
	priv, _ := testKeys(t)

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "claude"), []byte("ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../etc/passwd", filepath.Join(root, "evil-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := layer.BuildAgentRelease(root, t.TempDir(), layer.AgentManifest{
		Agent:      "claude",
		Version:    "2.1.358",
		Arch:       "amd64",
		Entrypoint: "claude",
	}, priv); err == nil {
		t.Fatal("expected symlink escape ../../etc/passwd to be rejected")
	}

	if layer.ValidAgentName("not-an-agent") {
		t.Fatal("unknown agent name accepted")
	}
	if !layer.ValidAgentName("claude") || !layer.ValidAgentName("codex") || !layer.ValidAgentName("pi") {
		t.Fatal("canonical agent names rejected")
	}
	if layer.ValidAgentVersion("../evil") || layer.ValidAgentVersion("base-1.0.0") || !layer.ValidAgentVersion("2.1.358") || !layer.ValidAgentVersion("0.180.0-alpha.1") {
		t.Fatal("agent version validation unexpected")
	}
}
