package machost

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedBundleBin(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range BundleFiles {
		if err := os.WriteFile(filepath.Join(root, "bin", f), []byte("bin-"+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBundleOptionalGPULibs(t *testing.T) {
	src := t.TempDir()
	seedBundleBin(t, src)
	if err := os.MkdirAll(filepath.Join(src, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range BundleOptionalLibs {
		if err := os.WriteFile(filepath.Join(src, "lib", f), []byte("lib-"+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var buf1, buf2 bytes.Buffer
	if err := WriteBundle(&buf1, src, "2027.01.01"); err != nil {
		t.Fatalf("WriteBundle #1: %v", err)
	}
	if err := WriteBundle(&buf2, src, "2027.01.01"); err != nil {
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
	if ver != "2027.01.01" {
		t.Fatalf("version = %q, want 2027.01.01", ver)
	}
	if len(BundleOptionalLibs) < 5 {
		t.Fatalf("BundleOptionalLibs has %d entries; want core GPU libs plus companions including libc++.1.dylib", len(BundleOptionalLibs))
	}
	foundLibcxx := false
	for _, f := range BundleOptionalLibs {
		if f == "libc++.1.dylib" {
			foundLibcxx = true
		}
		got, err := os.ReadFile(filepath.Join(dst, "lib", f))
		if err != nil {
			t.Fatalf("missing extracted lib/%s: %v", f, err)
		}
		if string(got) != "lib-"+f {
			t.Fatalf("lib/%s = %q", f, got)
		}
	}
	if !foundLibcxx {
		t.Fatal("BundleOptionalLibs missing libc++.1.dylib")
	}
}

func TestBundleCoreGPULibsWithoutCompanionsStayValid(t *testing.T) {
	src := t.TempDir()
	seedBundleBin(t, src)
	if err := os.MkdirAll(filepath.Join(src, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	core := []string{"libgfxstream_backend.dylib", "libvulkan_kosmickrisp.dylib"}
	for _, f := range core {
		if err := os.WriteFile(filepath.Join(src, "lib", f), []byte("core-"+f), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var buf bytes.Buffer
	if err := WriteBundle(&buf, src, "2027.01.01"); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "extracted")
	if _, err := ExtractBundle(bytes.NewReader(buf.Bytes()), dst); err != nil {
		t.Fatalf("ExtractBundle: %v", err)
	}
	for _, f := range core {
		got, err := os.ReadFile(filepath.Join(dst, "lib", f))
		if err != nil {
			t.Fatalf("missing extracted lib/%s: %v", f, err)
		}
		if string(got) != "core-"+f {
			t.Fatalf("lib/%s = %q", f, got)
		}
	}
	for _, opt := range []string{"librepose-gfxseq.dylib", "libSPIRV-Tools.dylib", "libc++.1.dylib"} {
		if _, err := os.Stat(filepath.Join(dst, "lib", opt)); !os.IsNotExist(err) {
			t.Fatalf("expected optional %s absent, got err=%v", opt, err)
		}
	}
}

func TestWriteBundlePacksOnlyBundleOptionalLibs(t *testing.T) {
	src := t.TempDir()
	seedBundleBin(t, src)
	if err := os.MkdirAll(filepath.Join(src, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "lib", "libgfxstream_backend.dylib"), []byte("core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "lib", "libstray-unlisted.dylib"), []byte("stray"), 0o755); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := WriteBundle(&buf, src, "2027.01.02"); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "extracted")
	if _, err := ExtractBundle(bytes.NewReader(buf.Bytes()), dst); err != nil {
		t.Fatalf("ExtractBundle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "lib", "libgfxstream_backend.dylib")); err != nil {
		t.Fatalf("expected listed lib present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "lib", "libstray-unlisted.dylib")); !os.IsNotExist(err) {
		t.Fatalf("expected unlisted lib omitted by WriteBundle, got err=%v", err)
	}
}

func makeRawBundle(t *testing.T, extra func(writeReg func(name, body string), tw *tar.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	writeReg := func(name, body string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range BundleFiles {
		writeReg("bin/"+f, "bin")
	}
	extra(writeReg, tw)
	writeReg("VERSION", "2027.01.02\n")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractBundleAcceptsFutureSafeDylib(t *testing.T) {
	const futureName = "libfuture-foo+1.2_bar.dylib"
	raw := makeRawBundle(t, func(writeReg func(name, body string), _ *tar.Writer) {
		writeReg("lib/"+futureName, "future-dylib-bytes")
	})

	dst := filepath.Join(t.TempDir(), "extracted")
	ver, err := ExtractBundle(bytes.NewReader(raw), dst)
	if err != nil {
		t.Fatalf("ExtractBundle: %v", err)
	}
	if ver != "2027.01.02" {
		t.Fatalf("version = %q, want 2027.01.02", ver)
	}
	p := filepath.Join(dst, "lib", futureName)
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	if string(got) != "future-dylib-bytes" {
		t.Fatalf("body = %q, want future-dylib-bytes", got)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %o, want 755", st.Mode().Perm())
	}
}

func TestExtractBundleRejectsUnsafeAndDuplicateLibs(t *testing.T) {
	unsafeEntries := []string{
		"lib/../evil.dylib",
		"lib/sub/foo.dylib",
		"lib/.hidden.dylib",
		"lib/foo.sh",
		"lib/foo.dylib.bak",
		"lib/space name.dylib",
		"lib/.dylib",
		"lib/foo..bar.dylib",
	}
	for _, entry := range unsafeEntries {
		t.Run(entry, func(t *testing.T) {
			raw := makeRawBundle(t, func(writeReg func(name, body string), _ *tar.Writer) {
				writeReg(entry, "bad")
			})
			dst := filepath.Join(t.TempDir(), "extracted")
			_, err := ExtractBundle(bytes.NewReader(raw), dst)
			if err == nil || !strings.Contains(err.Error(), "unexpected entry "+entry) {
				t.Fatalf("ExtractBundle(%s) error = %v, want unexpected entry %s", entry, err, entry)
			}
			if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
				t.Fatalf("dest %s left behind after error: %v", dst, statErr)
			}
		})
	}

	t.Run("duplicate lib/foo.dylib", func(t *testing.T) {
		raw := makeRawBundle(t, func(writeReg func(name, body string), _ *tar.Writer) {
			writeReg("lib/foo.dylib", "first")
			writeReg("lib/foo.dylib", "second")
		})
		dst := filepath.Join(t.TempDir(), "extracted")
		_, err := ExtractBundle(bytes.NewReader(raw), dst)
		if err == nil || !strings.Contains(err.Error(), "lib/foo.dylib twice") {
			t.Fatalf("ExtractBundle(duplicate) error = %v, want lib/foo.dylib twice", err)
		}
		if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
			t.Fatalf("dest %s left behind after duplicate error: %v", dst, statErr)
		}
	})

	t.Run("symlink under lib/", func(t *testing.T) {
		raw := makeRawBundle(t, func(_ func(name, body string), tw *tar.Writer) {
			if err := tw.WriteHeader(&tar.Header{
				Name: "lib/link.dylib", Linkname: "/usr/lib/libc++.1.dylib", Typeflag: tar.TypeSymlink,
			}); err != nil {
				t.Fatal(err)
			}
		})
		dst := filepath.Join(t.TempDir(), "extracted")
		_, err := ExtractBundle(bytes.NewReader(raw), dst)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("ExtractBundle(symlink) error = %v, want not a regular file", err)
		}
		if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
			t.Fatalf("dest %s left behind after symlink error: %v", dst, statErr)
		}
	})
}
