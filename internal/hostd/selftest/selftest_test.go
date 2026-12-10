package selftest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type fi struct{ mode fs.FileMode }

func (f fi) Name() string       { return "" }
func (f fi) Size() int64        { return 0 }
func (f fi) Mode() fs.FileMode  { return f.mode }
func (f fi) ModTime() time.Time { return time.Time{} }
func (f fi) IsDir() bool        { return false }
func (f fi) Sys() any           { return nil }

func TestLinuxNeedsKVMAndEveryProgram(t *testing.T) {
	missing := "wg"
	cs := Run(Env{GOOS: "linux",
		LookPath: func(p string) (string, error) {
			if p == missing {
				return "", errors.New("not found")
			}
			return "/usr/bin/" + p, nil
		},
		Stat: func(string) (fs.FileInfo, error) { return fi{fs.ModeDevice | fs.ModeCharDevice}, nil },
	})
	f := Failed(cs)
	if len(f) != 1 || f[0].Name != "wg" {
		t.Fatalf("failed checks %v, want only wg", f)
	}
	cs = Run(Env{GOOS: "linux",
		LookPath: func(p string) (string, error) { return p, nil },
		Stat:     func(string) (fs.FileInfo, error) { return fi{0o644}, nil },
	})
	if f := Failed(cs); len(f) != 1 || f[0].Name != "/dev/kvm" {
		t.Fatalf("a /dev/kvm that is a plain file passed: %v", f)
	}
}

func TestMacNeedsItsBundle(t *testing.T) {
	dir := t.TempDir()
	for _, p := range macBundle {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if f := Failed(Run(Env{GOOS: "darwin", ExeDir: dir})); len(f) != 0 {
		t.Fatalf("a full bundle failed: %v", f)
	}
	if err := os.Remove(filepath.Join(dir, "repose-vm")); err != nil {
		t.Fatal(err)
	}
	if f := Failed(Run(Env{GOOS: "darwin", ExeDir: dir})); len(f) != 1 || f[0].Name != "repose-vm" {
		t.Fatalf("a bundle without repose-vm: %v", f)
	}
}
