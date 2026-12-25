package admin_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/hostd/basedisk"
)

// A release that lists a block list gets it into the row, with nothing typed;
// one whose packs or image are not the ones the list names is refused (I-2678).
func TestBasePublishTakesTheBlockList(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("rootfs.erofs", make([]byte, 40*basedisk.Block))
	if _, err := basedisk.Publish(filepath.Join(dir, "rootfs.erofs"), dir, []basedisk.List{{Name: basedisk.Boot, Blocks: []int{3, 4}}}); err != nil {
		t.Fatal(err)
	}
	write("vmlinuz", []byte("kernel"))
	write("initramfs.img", []byte("initramfs"))
	write("manifest.json", []byte("{}"))
	digest := func(n string) string {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		return sum(string(b))
	}
	list := func(pack string) {
		var s strings.Builder
		for _, n := range []string{"rootfs.erofs", "vmlinuz", "initramfs.img", "rootfs.blocks"} {
			s.WriteString(digest(n) + "  amd64-" + n + "\n")
		}
		write("SHA256SUMS", []byte(s.String()+pack+"  amd64-hot-boot.zst\n"))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(dir, strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"), "amd64-")))
	}))
	defer srv.Close()
	h := apitest.New(t, apitest.Options{NoHost: true})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	u := srv.URL + "/amd64-"
	args := []string{"base", "publish", "--format", "erofs", "--version", "2026.12.24.1", "--changelog", "x", "--kernel-version", "6.8.0", "--manifest-url", u + "manifest.json",
		"--amd64-url", u + "rootfs.erofs", "--amd64-sha256", digest("rootfs.erofs"), "--amd64-kernel-url", u + "vmlinuz", "--amd64-kernel-sha256", digest("vmlinuz"),
		"--amd64-initramfs-url", u + "initramfs.img", "--amd64-initramfs-sha256", digest("initramfs.img")}
	list(strings.Repeat("0", 64))
	if out, err := run(t, e, args...); err == nil || !strings.Contains(err.Error(), "hot-boot.zst") {
		t.Fatalf("a pack the release does not have: %s %v", out, err)
	}
	list(digest("hot-boot.zst"))
	good, err := os.ReadFile(filepath.Join(dir, "rootfs.blocks"))
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(good)
	bad[len(bad)-33] ^= 1
	write("rootfs.blocks", bad)
	list(digest("hot-boot.zst"))
	if out, err := run(t, e, args...); err == nil || !strings.Contains(err.Error(), "block 38") {
		t.Fatalf("a hash that is not the image's: %s %v", out, err)
	}
	write("rootfs.blocks", good)
	list(digest("hot-boot.zst"))
	if out, err := run(t, e, args...); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	b, err := store.LatestErofsBase(h.Ctx, h.Pool, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := b.Files("amd64"); !ok || f.BlocksURL != u+"rootfs.blocks" || f.BlocksSHA256 != digest("rootfs.blocks") {
		t.Fatalf("%+v", f)
	}
}
