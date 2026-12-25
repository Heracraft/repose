package basefetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedInfo(t *testing.T, dir string, uid int) string {
	t.Helper()
	state := t.TempDir()
	b, _ := json.Marshal(SeedInfo{Dir: dir, UID: uid})
	if err := os.WriteFile(filepath.Join(state, SeedFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return state
}

// What the CLI had is not asked for again, though its owner deletes it, and
// a stopped download loses none of the pieces that were on their way.
func TestHostdGoesOnFromASeed(t *testing.T) {
	s := newSource(t, 100<<20)
	s.delay = 5 * time.Millisecond
	seedDir := t.TempDir()
	stop := make(chan struct{})
	var got atomic.Int64
	var once sync.Once
	f := &Fetcher{Stop: stop, OnBytes: func(n int64) {
		if got.Add(n) > 40<<20 {
			once.Do(func() { close(stop) })
		}
	}}
	lay, err := f.Layout(context.Background(), s.srv.URL+"/f")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.File(context.Background(), lay, filepath.Join(seedDir, s.sum()), s.sum()); err != ErrStopped {
		t.Fatalf("got %v", err)
	}
	seed := OpenSeed(seedInfo(t, seedDir, os.Getuid()))
	if len(seed) != 1 {
		t.Fatalf("%d seed files", len(seed))
	}
	_ = os.RemoveAll(seedDir)
	dest := filepath.Join(t.TempDir(), "f")
	h := &Fetcher{Start: func(d string) *os.File { return seed[d] }}
	if err := fetch(context.Background(), h, s, dest); err != nil {
		t.Fatal(err)
	}
	same(t, s, dest)
	if n := s.sent.Load(); n > int64(len(s.body))+2 {
		t.Fatalf("%d bytes sent for a file of %d", n, len(s.body))
	}
}

// A seed is a user's file and hostd is root.
func TestASeedIsNotTrusted(t *testing.T) {
	s := newSource(t, 20<<20)
	dir := t.TempDir()
	bad := bytes.Clone(s.body)
	bad[3] ^= 1
	if err := os.WriteFile(filepath.Join(dir, s.sum()), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	seed := OpenSeed(seedInfo(t, dir, os.Getuid()))
	dest := filepath.Join(t.TempDir(), "f")
	once := func(d string) *os.File { f := seed[d]; delete(seed, d); return f }
	h := &Fetcher{Start: once}
	if err := fetch(context.Background(), h, s, dest); Reason(err) != "checksum" {
		t.Fatalf("a changed seed: %v", err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a changed seed got the file's name")
	}
	if err := fetch(context.Background(), h, s, dest); err != nil {
		t.Fatalf("the second try, without the seed: %v", err)
	}
	same(t, s, dest)

	if got := OpenSeed(seedInfo(t, dir, os.Getuid()+1)); len(got) != 0 {
		t.Fatal("a file of another user was opened")
	}
	links := t.TempDir()
	if err := os.Symlink("/etc/passwd", filepath.Join(links, s.sum())); err != nil {
		t.Fatal(err)
	}
	if got := OpenSeed(seedInfo(t, links, os.Getuid())); len(got) != 0 {
		t.Fatal("a link was followed")
	}
}

// What a machine reads first comes first: a seed that is cut short has the
// block list and the packs before any of the image (I-2678).
func TestSeedBeginsWithWhatAMachineReads(t *testing.T) {
	files := map[string][]byte{"amd64-vmlinuz": []byte("kernel"), "amd64-initramfs.img": []byte("initramfs"), "amd64-rootfs.erofs": bytes.Repeat([]byte("x"), 9<<20),
		"amd64-hot-boot.zst": []byte("boot pack"), "amd64-hot-claude.zst": []byte("claude pack")}
	dg := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	head, _ := json.Marshal(map[string]any{"size": 9 << 20, "packs": []map[string]any{
		{"name": "boot", "file": "hot-boot.zst", "sha256": dg(files["amd64-hot-boot.zst"])},
		{"name": "claude", "file": "hot-claude.zst", "sha256": dg(files["amd64-hot-claude.zst"])},
		{"name": "bad", "file": "../../etc", "sha256": dg(nil)}}})
	files["amd64-rootfs.blocks"] = append(head, "\nsums"...)
	stop := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[filepath.Base(r.URL.Path)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if filepath.Base(r.URL.Path) == "amd64-rootfs.erofs" && r.Header.Get("Range") != "bytes=0-0" {
			once.Do(func() { close(stop) })
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	}))
	defer srv.Close()
	u := srv.URL + "/amd64-"
	base := Base{URL: u + "rootfs.erofs", SHA256: dg(files["amd64-rootfs.erofs"]), KernelURL: u + "vmlinuz", KernelSHA256: dg(files["amd64-vmlinuz"]),
		InitramfsURL: u + "initramfs.img", InitramfsSHA256: dg(files["amd64-initramfs.img"]), BlocksURL: u + "rootfs.blocks", BlocksSHA256: dg(files["amd64-rootfs.blocks"])}
	dir := t.TempDir()
	if err := (&Fetcher{Stop: stop}).Seed(t.Context(), base, dir, nil); err != nil && err != ErrStopped {
		t.Fatal(err)
	}
	for _, n := range []string{"amd64-vmlinuz", "amd64-initramfs.img", "amd64-rootfs.blocks", "amd64-hot-boot.zst", "amd64-hot-claude.zst"} {
		if b, err := os.ReadFile(filepath.Join(dir, dg(files[n]))); err != nil || !bytes.Equal(b, files[n]) {
			t.Errorf("%s was not there before the image: %v", n, err)
		}
	}
	// A list that is gone costs the order and nothing else.
	delete(files, "amd64-rootfs.blocks")
	dir = t.TempDir()
	if err := (&Fetcher{Tries: 1}).Seed(t.Context(), base, dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, base.SHA256)); err != nil {
		t.Error(err)
	}
}
