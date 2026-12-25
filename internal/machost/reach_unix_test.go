//go:build unix

package machost

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestUnreachableExecutableCatchesSymlinkedVersionsAndBinary: on a Mac,
// hostd runs as root while VMs run repose-vm as the user through
// current/bin/repose-vm (current -> versions/<v>). Walking only the
// lexical path skips versions/; resolving symlinks catches a 0700
// versions/, version dir, bin/, or binary (DECISIONS I-2735).
func TestUnreachableExecutableCatchesSymlinkedVersionsAndBinary(t *testing.T) {
	// Put the test tree directly under /tmp (world-traversable) so
	// UnreachableExecutable is not blocked by a 0700 TMPDIR (e.g. ops/dev/full-suite).
	root, err := os.MkdirTemp("/tmp", "repose-reach-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	p := Paths{Root: filepath.Join(root, "repose")}
	ver := p.Version("2026.12.22.1")
	bin := filepath.Join(ver, "bin")
	launcher := filepath.Join(bin, "repose-vm")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{p.Root, p.Versions(), ver, bin} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(launcher, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("versions", "2026.12.22.1"), p.Current()); err != nil {
		t.Fatal(err)
	}

	otherUID, otherGID := os.Getuid()+4242, os.Getgid()+4242
	viaCurrent := p.Bin("repose-vm")
	if got := UnreachableExecutable(viaCurrent, otherUID, otherGID); got != "" {
		t.Fatalf("healthy tree reported blocked at %q", got)
	}
	// Each component along the symlink target and the binary itself must
	// be reported when locked to 0700.
	for _, target := range []string{p.Versions(), ver, bin, launcher} {
		if err := os.Chmod(target, 0o700); err != nil {
			t.Fatal(err)
		}
		got := UnreachableExecutable(viaCurrent, otherUID, otherGID)
		if got != target {
			t.Errorf("with %s at 0700: UnreachableExecutable = %q, want %q", target, got, target)
		}
		if err := os.Chmod(target, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Root always passes.
	if err := os.Chmod(p.Versions(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := UnreachableExecutable(viaCurrent, 0, 0); got != "" {
		t.Fatalf("root reported blocked at %q", got)
	}

	// Multi-hop symlink chain: a/link1 -> ../b/link2 -> ../c/repose-vm.
	// Locking intermediate directory b to 0700 must be reported even though
	// filepath.EvalSymlinks skips b when jumping straight to c/repose-vm.
	dirA := filepath.Join(root, "a")
	dirB := filepath.Join(root, "b")
	dirC := filepath.Join(root, "c")
	for _, d := range []string{dirA, dirB, dirC} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	finalBin := filepath.Join(dirC, "repose-vm")
	if err := os.WriteFile(finalBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(finalBin, 0o755); err != nil {
		t.Fatal(err)
	}
	link2 := filepath.Join(dirB, "link2")
	if err := os.Symlink(filepath.Join("..", "c", "repose-vm"), link2); err != nil {
		t.Fatal(err)
	}
	link1 := filepath.Join(dirA, "link1")
	if err := os.Symlink(filepath.Join("..", "b", "link2"), link1); err != nil {
		t.Fatal(err)
	}
	if got := UnreachableExecutable(link1, otherUID, otherGID); got != "" {
		t.Fatalf("healthy multi-hop chain reported blocked at %q", got)
	}
	if err := os.Chmod(dirB, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := UnreachableExecutable(link1, otherUID, otherGID); got != dirB {
		t.Fatalf("multi-hop chain with %s at 0700: got %q, want %q", dirB, got, dirB)
	}
}

// TestExtractBundleAndUpdaterSetModesUnderStrictUmask: a caller running
// under umask 077 still gets 0755 directories/binaries and 0644 VERSION,
// and an update repairs a previously 0700 versions/ directory (DECISIONS
// I-2735).
func TestExtractBundleAndUpdaterSetModesUnderStrictUmask(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range BundleFiles {
		if err := os.WriteFile(filepath.Join(src, "bin", n), []byte(n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	const ver = "2026.12.25.1"
	if err := WriteBundle(&buf, src, ver); err != nil {
		t.Fatal(err)
	}

	oldMask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldMask) })

	dest := filepath.Join(t.TempDir(), "unpacked")
	gotVer, err := ExtractBundle(bytes.NewReader(buf.Bytes()), dest)
	if err != nil || gotVer != ver {
		t.Fatalf("ExtractBundle = %q, %v", gotVer, err)
	}
	for _, p := range []struct {
		path string
		want os.FileMode
	}{
		{dest, 0o755},
		{filepath.Join(dest, "bin"), 0o755},
		{filepath.Join(dest, "bin", "repose-vm"), 0o755},
		{filepath.Join(dest, "VERSION"), 0o644},
	} {
		st, err := os.Stat(p.path)
		if err != nil {
			t.Fatalf("stat %s: %v", p.path, err)
		}
		if st.Mode().Perm() != p.want {
			t.Errorf("%s mode = %04o, want %04o", p.path, st.Mode().Perm(), p.want)
		}
	}

	// Updater repairs a 0700 root/versions directory and unpacks with 0755/0644.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	sum := sha256.Sum256(buf.Bytes())
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest":
			var m Manifest
			m.Version = ver
			m.Darwin.ARM64 = Asset{URL: srv.URL + "/bundle", SHA256: hex.EncodeToString(sum[:])}
			d := sha256.Sum256([]byte(m.SignedText()))
			sig, _ := ecdsa.SignASN1(rand.Reader, key, d[:])
			m.Signature = base64.StdEncoding.EncodeToString(sig)
			_ = json.NewEncoder(w).Encode(m)
		case "/bundle":
			_, _ = w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := Paths{Root: filepath.Join(t.TempDir(), "repose")}
	if err := os.MkdirAll(p.Versions(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.Versions(), 0o700); err != nil {
		t.Fatal(err)
	}
	u := &Updater{
		Paths:       p,
		ManifestURL: srv.URL + "/manifest",
		PubKeyPEM:   pubPEM,
		Exec: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "version" {
				return []byte("hostd " + ver + "\n"), nil
			}
			return nil, nil
		},
		Status: func(context.Context) (StatusAnswer, error) {
			return StatusAnswer{Version: ver, Connected: true}, nil
		},
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatalf("Updater.Run: %v", err)
	}
	for _, check := range []struct {
		path string
		want os.FileMode
	}{
		{p.Root, 0o755},
		{p.Versions(), 0o755},
		{p.Version(ver), 0o755},
		{filepath.Join(p.Version(ver), "bin"), 0o755},
		{filepath.Join(p.Version(ver), "bin", "repose-vm"), 0o755},
		{filepath.Join(p.Version(ver), "VERSION"), 0o644},
	} {
		st, err := os.Stat(check.path)
		if err != nil {
			t.Fatalf("stat %s: %v", check.path, err)
		}
		if st.Mode().Perm() != check.want {
			t.Errorf("after update %s mode = %04o, want %04o", check.path, st.Mode().Perm(), check.want)
		}
	}
}
