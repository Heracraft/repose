package layer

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
	"strings"
	"testing"
)

func testKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func testRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, c := range files {
		at := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestEitherKeySignsAndNoOther(t *testing.T) {
	a, pubA := testKey(t)
	b, pubB := testKey(t)
	c, _ := testKey(t)
	root := testRoot(t, map[string]string{"/usr/local/bin/x": "x"})
	for name, k := range map[string]*ecdsa.PrivateKey{"first": a, "second": b, "stranger": c} {
		r, err := Build(root, t.TempDir(), Spec{Paths: []string{"/usr/local/bin/x"}}, Manifest{Version: "1", Arch: "amd64"}, k)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Verify(r.Raw, r.Sig, []string{pubA, pubB})
		if name == "stranger" && !errors.Is(err, ErrSignature) || name != "stranger" && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		changed := bytes.Replace(r.Raw, []byte(`"1"`), []byte(`"2"`), 1)
		if _, err := Verify(changed, r.Sig, []string{pubA, pubB}); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: a changed manifest passes: %v", name, err)
		}
	}
}

func TestTheSameRootGivesTheSameLayer(t *testing.T) {
	k, _ := testKey(t)
	files := map[string]string{"/usr/local/bin/x": "x", "/etc/a/b": "b", "/etc/a/c": "c"}
	s := Spec{Paths: []string{"/etc/a", "/usr/local/bin/*"}}
	r1, err1 := Build(testRoot(t, files), t.TempDir(), s, Manifest{Version: "1", Arch: "amd64"}, k)
	r2, err2 := Build(testRoot(t, files), t.TempDir(), s, Manifest{Version: "1", Arch: "amd64"}, k)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r1.Raw, r2.Raw) {
		t.Fatal("two builds of one root differ")
	}
}

func TestALinkOutOfTheLayerIsRefused(t *testing.T) {
	k, _ := testKey(t)
	root := testRoot(t, map[string]string{"/usr/local/bin/x": "x"})
	if err := os.Symlink("/opt/of-this-base", filepath.Join(root, "/usr/local/bin/y")); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(root, t.TempDir(), Spec{Paths: []string{"/usr/local/bin/*"}}, Manifest{Version: "1", Arch: "amd64"}, k); err == nil {
		t.Fatal("built")
	}
}

func TestManifestPaths(t *testing.T) {
	sha := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	for _, p := range []string{"/usr/local/../../etc/shadow", "/home/dev/.bashrc", "etc/x", "/etc/systemd/system/repose-layer.socket", "/etc/x\ny"} {
		m := Manifest{Format: 1, Version: "1", Arch: "amd64", Files: []File{{Path: p, SHA: sha}}}
		if m.Check() == nil {
			t.Errorf("%q passes", p)
		}
	}
}

func TestAPackWithAForeignOrDamagedBlobIsRefused(t *testing.T) {
	k, pub := testKey(t)
	root := testRoot(t, map[string]string{"/usr/local/bin/x": "right"})
	r, err := Build(root, t.TempDir(), Spec{Paths: []string{"/usr/local/bin/x"}}, Manifest{Version: "1", Arch: "amd64"}, k)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := WritePack(&b, r.Raw, r.Sig, r.Manifest, nil, func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte("wrong"))), nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := OpenPack(&b, []string{pub})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.Next(func(string) (io.Writer, error) { return io.Discard, nil }); !errors.Is(err, ErrPack) {
		t.Fatalf("a damaged blob: %v", err)
	}
}

func TestAUnitNobodyWouldEnableIsRefused(t *testing.T) {
	k, _ := testKey(t)
	root := testRoot(t, map[string]string{"/etc/systemd/system/repose-new.timer": "[Timer]\nOnBootSec=1\n[Install]\nWantedBy=timers.target\n"})
	s := Spec{Paths: []string{"/etc/systemd/system/repose*"}}
	m := Manifest{Version: "1", Arch: "amd64"}
	if _, err := Build(root, t.TempDir(), s, m, k); err == nil {
		t.Fatal("built")
	}
	s.Units = []Unit{{Name: "repose-new.timer", How: HowNone, Enable: true}}
	if _, err := Build(root, t.TempDir(), s, m, k); err != nil {
		t.Fatal(err)
	}
}

// TestAFileNobodyListed ends the build: new machines would have it and running
// ones not.
func TestAFileNobodyListed(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"/usr/local/bin/x", "/etc/a.d/repose.conf"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(root+p), 0o755), os.WriteFile(root+p, []byte("x"), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := Spec{Paths: []string{"/usr/local/bin/*"}}
	if _, err := Build(root, t.TempDir(), s, Manifest{Version: "1", Arch: "amd64"}, k); err == nil || !strings.Contains(err.Error(), "/etc/a.d/repose.conf") {
		t.Fatal(err)
	}
	s.BaseOnly = map[string]string{"/etc/*.d/repose.conf": "a reason"}
	if _, err := Build(root, t.TempDir(), s, Manifest{Version: "1", Arch: "amd64"}, k); err != nil {
		t.Fatal(err)
	}
}

// TestTheTwoReleaseKeys: this build trusts the release key and the owner's
// spare, and nothing a third key signed.
func TestTheTwoReleaseKeys(t *testing.T) {
	if err := ReleaseReady(); err != nil {
		t.Fatal(err)
	}
	keys := TrustedKeys()
	if len(keys) != 2 {
		t.Fatalf("%d trusted keys", len(keys))
	}
	a, err := parsePub(keys[0])
	if err != nil {
		t.Fatal(err)
	}
	b, err := parsePub(keys[1])
	if err != nil {
		t.Fatal(err)
	}
	if a.Equal(b) {
		t.Error("both release keys are the same")
	}
	root := t.TempDir()
	if err := errors.Join(os.MkdirAll(root+"/usr/local/bin", 0o755), os.WriteFile(root+"/usr/local/bin/x", []byte("x"), 0o755)); err != nil {
		t.Fatal(err)
	}
	third, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Build(root, t.TempDir(), Spec{Paths: []string{"/usr/local/bin/*"}}, Manifest{Version: "1", Arch: "amd64"}, third)
	if err != nil {
		t.Fatal(err)
	}
	var pack bytes.Buffer
	if err := r.WritePack(&pack, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPack(&pack, keys); !errors.Is(err, ErrSignature) {
		t.Errorf("a pack signed with a third key: %v", err)
	}
}
