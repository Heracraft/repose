package machost

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestBundleOptionalGPULibs(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range BundleFiles {
		if err := os.WriteFile(filepath.Join(src, "bin", f), []byte("bin-"+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(src, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range BundleOptionalLibs {
		if err := os.WriteFile(filepath.Join(src, "lib", f), []byte("lib-"+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var buf1, buf2 bytes.Buffer
	if err := WriteBundle(&buf1, src, "2026.12.30"); err != nil {
		t.Fatalf("WriteBundle #1: %v", err)
	}
	if err := WriteBundle(&buf2, src, "2026.12.30"); err != nil {
		t.Fatalf("WriteBundle #2: %v", err)
	}
	if !bytes.Equal(buf1.Bytes(), buf2.Bytes()) {
		t.Fatalf("WriteBundle with GPU libs is not deterministic")
	}

	dst := filepath.Join(t.TempDir(), "extracted")
	ver, err := ExtractBundle(bytes.NewReader(buf1.Bytes()), dst)
	if err != nil {
		t.Fatalf("ExtractBundle: %v", err)
	}
	if ver != "2026.12.30" {
		t.Fatalf("version = %q, want 2026.12.30", ver)
	}
	for _, f := range BundleOptionalLibs {
		got, err := os.ReadFile(filepath.Join(dst, "lib", f))
		if err != nil {
			t.Fatalf("missing extracted lib/%s: %v", f, err)
		}
		if string(got) != "lib-"+f {
			t.Fatalf("lib/%s = %q", f, got)
		}
	}
}
