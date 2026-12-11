package workspaceimg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/workspaceupdate"
)

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func makeManifest(ver, amd64URL string, amd64Data []byte, arm64URL string, arm64Data []byte) workspaceupdate.Manifest {
	var m workspaceupdate.Manifest
	m.Version = ver
	m.Arches.AMD64 = workspaceupdate.Asset{URL: amd64URL, SHA256: shaHex(amd64Data)}
	m.Arches.ARM64 = workspaceupdate.Asset{URL: arm64URL, SHA256: shaHex(arm64Data)}
	return m
}

func TestEnsureArchResolutionMacMiniAndLinux(t *testing.T) {
	amd64Bin := []byte("\x7fELF-linux-amd64-binary-payload")
	arm64Bin := []byte("\x7fELF-linux-arm64-binary-payload")

	var requested []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/repose-workspace-linux-amd64":
			_, _ = w.Write(amd64Bin)
		case "/repose-workspace-linux-arm64":
			_, _ = w.Write(arm64Bin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifest := makeManifest("2026.12.11.1",
		srv.URL+"/repose-workspace-linux-amd64", amd64Bin,
		srv.URL+"/repose-workspace-linux-arm64", arm64Bin,
	)

	// Mac mini reports hostinfo.Arch() == "aarch64" -> MUST fetch linux/arm64.
	cArm := &Cache{Dir: t.TempDir()}
	p, sum, err := cArm.Ensure(context.Background(), manifest, "aarch64")
	if err != nil {
		t.Fatalf("Ensure(aarch64): %v", err)
	}
	if sum != shaHex(arm64Bin) {
		t.Fatalf("got sha %s want %s", sum, shaHex(arm64Bin))
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != string(arm64Bin) {
		t.Fatalf("cached file mismatch: %q (%v)", got, err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o111 != 0 {
		t.Fatalf("cached binary must not be executable on host: mode %o", st.Mode().Perm())
	}

	// Cloud / Own Linux x86_64 -> MUST fetch linux/amd64.
	cX86 := &Cache{Dir: t.TempDir()}
	p2, sum2, err := cX86.Ensure(context.Background(), manifest, "x86_64")
	if err != nil {
		t.Fatalf("Ensure(x86_64): %v", err)
	}
	if sum2 != shaHex(amd64Bin) {
		t.Fatalf("got sha %s want %s", sum2, shaHex(amd64Bin))
	}
	got2, err := os.ReadFile(p2)
	if err != nil || string(got2) != string(amd64Bin) {
		t.Fatalf("cached file mismatch: %q (%v)", got2, err)
	}

	// Unsupported arch rejected.
	if _, _, err := cX86.Ensure(context.Background(), manifest, "riscv64"); err == nil {
		t.Fatal("expected error for unsupported arch")
	}
}

func TestEnsureSingleFlight(t *testing.T) {
	bin := []byte("workspace-binary-single-flight-test")
	var hits atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-gate
		_, _ = w.Write(bin)
	}))
	defer srv.Close()

	manifest := makeManifest("2026.12.11.2", srv.URL+"/amd64", bin, srv.URL+"/arm64", bin)
	c := &Cache{Dir: t.TempDir()}

	const callers = 10
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	paths := make(chan string, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, sum, err := c.Ensure(context.Background(), manifest, "x86_64")
			if err != nil {
				errs <- err
				return
			}
			if sum != shaHex(bin) {
				errs <- fmt.Errorf("bad sha %s", sum)
				return
			}
			paths <- p
		}()
	}

	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	close(paths)

	for err := range errs {
		t.Fatalf("concurrent Ensure failed: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 HTTP fetch, got %d", got)
	}
	var first string
	for p := range paths {
		if first == "" {
			first = p
		} else if p != first {
			t.Fatalf("inconsistent paths %q vs %q", first, p)
		}
	}
}

func TestEnsureSHAMismatchRejected(t *testing.T) {
	goodBin := []byte("expected-binary-bytes")
	badBin := []byte("tampered-binary-bytes")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(badBin)
	}))
	defer srv.Close()

	manifest := makeManifest("2026.12.11.3", srv.URL+"/amd64", goodBin, srv.URL+"/arm64", goodBin)
	dir := t.TempDir()
	c := &Cache{Dir: dir}

	_, _, err := c.Ensure(context.Background(), manifest, "x86_64")
	if err == nil || !IsChecksum(err) {
		t.Fatalf("expected ChecksumError, got %v", err)
	}
	// Cache directory must contain no installed version directory and no leftover temp dirs.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty cache dir after checksum mismatch, got %d entries", len(entries))
	}
}

func TestEnsurePrunesToAtMostTwoVersions(t *testing.T) {
	payloads := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := payloads[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()

	dir := t.TempDir()
	c := &Cache{Dir: dir}

	versions := []string{"2026.12.11.1", "2026.12.11.2", "2026.12.11.3", "2026.12.11.4", "2026.12.11.5"}
	for _, v := range versions {
		b := []byte("binary-for-" + v)
		path := "/" + v
		payloads[path] = b
		m := makeManifest(v, srv.URL+path, b, srv.URL+path, b)
		if _, _, err := c.Ensure(context.Background(), m, "aarch64"); err != nil {
			t.Fatalf("Ensure(%s): %v", v, err)
		}
		// Ensure distinct mtimes even on coarse filesystems.
		time.Sleep(5 * time.Millisecond)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) > MaxKeepVersions {
		t.Fatalf("expected at most %d version dirs, got %d: %v", MaxKeepVersions, len(dirs), dirs)
	}
	// Must retain current (v5) and previous (v4).
	for _, want := range []string{"2026.12.11.4-arm64", "2026.12.11.5-arm64"} {
		if _, err := os.Stat(filepath.Join(dir, want, BinaryName)); err != nil {
			t.Fatalf("expected %s to be retained: %v (have %v)", want, err, dirs)
		}
	}
}

func TestEnsureStallWatchdog(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(unblock)

	manifest := makeManifest("2026.12.11.6", srv.URL+"/amd64", []byte("partial-rest"), srv.URL+"/arm64", []byte("partial-rest"))
	c := &Cache{
		Dir:         t.TempDir(),
		StallWindow: 100 * time.Millisecond,
		Tries:       1,
		RetryWait:   10 * time.Millisecond,
	}
	start := time.Now()
	_, _, err := c.Ensure(context.Background(), manifest, "x86_64")
	if err == nil {
		t.Fatal("expected stall error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("stall watchdog took too long: %s", time.Since(start))
	}
}
