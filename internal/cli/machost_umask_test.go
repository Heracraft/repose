//go:build !desktopd && unix

package cli

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/heracraft/repose/internal/machost"
)

// TestMacHostAddSetsModesUnderStrictUmask: running `repose host add` in a
// shell with umask 077 must still produce 0755 versions/, bundle dirs,
// log dir, and repose-vm so non-root VMs can start, while keeping state/
// and secrets 0700/0600 (DECISIONS I-2735).
func TestMacHostAddSetsModesUnderStrictUmask(t *testing.T) {
	e, errOut, m := newD2Mac(t)
	// Put the fake filesystem root directly under /tmp (world-traversable) so
	// UnreachableExecutable is not blocked by a 0700 TMPDIR (e.g. ops/dev/full-suite).
	pubRoot, err := os.MkdirTemp("/tmp", "repose-umask-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pubRoot) })
	if err := os.Chmod(pubRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	m.root = pubRoot
	// Pre-create system parent dirs (/Library/Application Support, /Library/Logs, /etc)
	// with standard macOS 0755 modes before tightening umask to 077.
	for _, d := range []string{
		filepath.Dir(macHostPaths.Root),
		filepath.Dir(machost.LogDir),
		machost.LaunchDaemonsDir,
		filepath.Dir(machost.NewsyslogConf),
	} {
		full := m.mapped(d)
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatal(err)
		}
		for cur := full; cur != m.root && cur != filepath.Dir(cur); cur = filepath.Dir(cur) {
			if err := os.Chmod(cur, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	oldMask := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(oldMask) })

	if _, err := addOnD2Mac(t, e); err != nil {
		t.Fatalf("host add under umask 077: %v\n%s", err, errOut)
	}

	p := macHostPaths
	ver := p.Version(d2TestVersion)
	checks := []struct {
		path string
		want os.FileMode
	}{
		{p.Root, 0o755},
		{p.Versions(), 0o755},
		{ver, 0o755},
		{filepath.Join(ver, "bin"), 0o755},
		{filepath.Join(ver, "bin", "repose-vm"), 0o755},
		{filepath.Join(ver, "VERSION"), 0o644},
		{machost.LogDir, 0o755},
		{filepath.Dir(machost.NewsyslogConf), 0o755},
		{p.State(), 0o700},
		{p.JoinToken(), 0o600},
		{p.HubJSON(), 0o600},
		{p.Record(), 0o644},
	}
	for _, c := range checks {
		st, err := os.Stat(m.mapped(c.path))
		if err != nil {
			t.Fatalf("stat %s: %v", c.path, err)
		}
		if st.Mode().Perm() != c.want {
			t.Errorf("%s mode = %04o, want %04o", c.path, st.Mode().Perm(), c.want)
		}
	}

	// Another non-root uid (the Mac user running VMs under root hostd)
	// must be able to traverse current -> versions/<v>/bin/repose-vm.
	mp := machost.Paths{Root: m.mapped(p.Root)}
	if blocked := machost.UnreachableExecutable(mp.Bin("repose-vm"), os.Getuid()+4242, os.Getgid()+4242); blocked != "" {
		t.Fatalf("repose-vm unreachable to Mac user under umask 077: blocked at %s", blocked)
	}
}
