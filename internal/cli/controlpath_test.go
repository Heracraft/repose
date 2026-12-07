package cli

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// I-2042: under a long home folder the first `repose run` made the
// machine and then failed: ssh could not bind ~/.ssh/repose/cm-%C (42
// characters of HOME on Linux, 50 on a Mac, review 2026-12-06). The
// ControlPath the CLI writes binds, as ssh binds it first (with its
// ".XXXXXXXXXXXXXXXX"), for short and long homes on both systems.
func TestControlPathBindsUnderALongHome(t *testing.T) {
	if os.Getenv("REPOSE_TEST_GOOS") != "" {
		t.Skip("sets REPOSE_TEST_GOOS itself")
	}
	short, err := os.MkdirTemp("/tmp", "r") // a private runtime dir, as /run/user/UID is
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(short) }()
	base, err := os.MkdirTemp("/tmp", "cp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(base) }()
	for _, sys := range []string{"linux", "darwin"} {
		for _, n := range []int{24, 42, 50, 90} {
			home := filepath.Join(base, strings.Repeat("h", n-len(base)-1))
			if len(home) != n {
				t.Fatalf("home %d long, want %d", len(home), n)
			}
			if err := os.MkdirAll(filepath.Join(home, ".ssh", "repose"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("REPOSE_TEST_GOOS", sys)
			t.Setenv("XDG_RUNTIME_DIR", short)
			t.Setenv("TMPDIR", short)
			sd := filepath.Join(home, ".ssh", "repose")
			p := Project{ID: "0b6f3c2e-1d2a-4c55-9a77-123456789abc", Slug: "e2e-c-age"}
			if _, err := writeSSHFiles(sd, certParams{Handle: "user-c7fh26yzrl93", Projects: []Project{p}}, defaultGateway, ""); err != nil {
				t.Fatal(err)
			}
			cp := controlPathIn(t, filepath.Join(sd, sshHostsName))
			if cp == "" {
				t.Fatalf("%s, home %d: no ControlPath", sys, n)
			}
			cp = strings.Replace(cp, "~", home, 1)
			// %C is 40 hex.
			cp = strings.Replace(cp, "%C", strings.Repeat("c", 40), 1)
			tmp := cp + ".XXXXXXXXXXXXXXXX"
			limit := 107
			if sys == "darwin" {
				limit = 103
			}
			if len(tmp) > limit {
				t.Errorf("%s, home %d: ssh binds %d characters, the limit is %d: %s", sys, n, len(tmp), limit, tmp)
				continue
			}
			l, err := net.Listen("unix", tmp)
			if err != nil {
				t.Errorf("%s, home %d: %v", sys, n, err)
				continue
			}
			_ = l.Close()
		}
	}
}

// controlPathIn is the first ControlPath in an ssh config file.
func controlPathIn(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ControlPath "); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// With no short private directory and a home too long for any socket,
// the config multiplexes nothing: slower, and it connects.
func TestControlPathOffWhenNothingFits(t *testing.T) {
	t.Setenv("REPOSE_TEST_GOOS", "darwin")
	t.Setenv("TMPDIR", "")
	if c := planControlPath("/Users/" + strings.Repeat("h", 120)); !c.off {
		t.Fatalf("plan %+v, want off", c)
	}
	t.Setenv("TMPDIR", "/tmp") // world-writable: never a socket directory
	if c := planControlPath("/Users/" + strings.Repeat("h", 120)); !c.off {
		t.Fatalf("plan with a shared TMPDIR %+v, want off", c)
	}
	if c := planControlPath("/Users/ab"); c != (controlPlan{}) {
		t.Fatalf("short home %+v, want cm-%%C in ~/.ssh/repose", c)
	}
}
