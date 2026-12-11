package workspaceupdate

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
)

func TestManifestSignVerifyAndArchMapping(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))

	m := Manifest{Version: "2026.12.11.2"}
	m.Arches.AMD64 = Asset{
		URL:    "https://github.com/Heracraft/repose/releases/download/workspace-2026.12.11.2/repose-workspace-linux-amd64",
		SHA256: strings.Repeat("a", 64),
	}
	m.Arches.ARM64 = Asset{
		URL:    "https://github.com/Heracraft/repose/releases/download/workspace-2026.12.11.2/repose-workspace-linux-arm64",
		SHA256: strings.Repeat("b", 64),
	}

	signed, err := Sign(m, priv)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	raw, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}

	got, err := ParseManifest(raw, pubPEM)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if got.Version != m.Version {
		t.Fatalf("version=%q want %q", got.Version, m.Version)
	}

	// Tampering any field must fail signature verification.
	tampered := signed
	tampered.Arches.ARM64.SHA256 = strings.Repeat("c", 64)
	tamperedRaw, _ := json.Marshal(tampered)
	if _, err := ParseManifest(tamperedRaw, pubPEM); err == nil {
		t.Fatal("expected tampered manifest to fail verification")
	}

	// Host arch resolution (Mac mini darwin/arm64 reports "aarch64" -> linux/arm64).
	arch, asset, err := got.AssetForHostArch("aarch64")
	if err != nil || arch != "arm64" || asset.SHA256 != m.Arches.ARM64.SHA256 {
		t.Fatalf("aarch64 resolution failed: arch=%q asset=%+v err=%v", arch, asset, err)
	}
	arch, asset, err = got.AssetForHostArch("x86_64")
	if err != nil || arch != "amd64" || asset.SHA256 != m.Arches.AMD64.SHA256 {
		t.Fatalf("x86_64 resolution failed: arch=%q asset=%+v err=%v", arch, asset, err)
	}
	if _, _, err := got.AssetForHostArch("riscv64"); err == nil {
		t.Fatal("expected unsupported arch error")
	}
}
