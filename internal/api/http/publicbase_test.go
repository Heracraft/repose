package httpapi_test

import (
	"strings"
	"testing"
)

// GET /public/base names the newest Ubuntu base for the asker's arch, with no
// token, in the digests a host checks (DECISIONS I-2676).
func TestTheNewestBaseIsPublic(t *testing.T) {
	e := newEnv(t)
	if r := e.do(t, "", "GET", "/public/base?arch=arm64", nil); r.status != 404 {
		t.Fatalf("none published: %d %s", r.status, r.raw)
	}
	if r := e.do(t, "", "GET", "/public/base?arch=sparc", nil); r.status != 400 {
		t.Fatalf("another arch: %d %s", r.status, r.raw)
	}
	// amd64, not asked for yet, so not kept as missing.
	d := func(c string) string { return strings.Repeat(c, 64) }
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into base_versions (version, nix_rev, format, released_at, image_amd64_url, image_amd64_sha256,
		kernel_amd64_url, kernel_amd64_sha256, initramfs_amd64_url, initramfs_amd64_sha256, kernel_version, manifest_url)
		values ('2026.12.22.1', '', 'erofs', now(), 'https://x.test/r', $1, 'https://x.test/k', $2, 'https://x.test/i', $3, '6.8', 'https://x.test/m')`,
		d("a"), d("b"), d("c")); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, "", "GET", "/public/base?arch=x86_64", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for k, want := range map[string]string{"version": "2026.12.22.1", "url": "https://x.test/r", "sha256": d("a"), "kernel_sha256": d("b"), "initramfs_sha256": d("c")} {
		if r.body[k] != want {
			t.Errorf("%s is %v, want %s", k, r.body[k], want)
		}
	}
}
