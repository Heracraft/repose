package authshare

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// fixture is a guest root with the share's file and the login path as one
// inode (a hard link stands in for the bind), and the base's script.
func fixture(t *testing.T) (sysdep.Paths, string, string) {
	t.Helper()
	p := sysdep.Paths{Root: t.TempDir()}
	share, target := sharePath(p), targetPath(p)
	for _, f := range []string{share, target, filepath.Join(p.Root, Script)} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.Root, Script), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(share, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(share, target); err != nil {
		t.Fatal(err)
	}
	return p, share, target
}

func replace(t *testing.T, share string) {
	t.Helper()
	tmp := share + ".new"
	if err := os.WriteFile(tmp, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, share); err != nil {
		t.Fatal(err)
	}
}

// TestStaleSaysWhy (ENG-260, I-1780): a current bind is not stale; a
// replaced share's file is "replaced"; no share, a symlinked login path,
// or a login file on another filesystem (the guest's own) is not stale.
// The deleted case (link count 0) needs a real bind and is measured in a
// container (I-1780).
func TestStaleSaysWhy(t *testing.T) {
	p, share, target := fixture(t)
	if got := Stale(p); got != "" {
		t.Fatalf("current bind = %q", got)
	}
	replace(t, share)
	if got := Stale(p); got != ReasonReplaced {
		t.Fatalf("after a rename in the share = %q, want %q", got, ReasonReplaced)
	}

	// A symlink at the login path is left alone (I-278).
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(share, target); err != nil {
		t.Fatal(err)
	}
	if got := Stale(p); got != "" {
		t.Fatalf("a symlinked login path = %q", got)
	}

	// The login file is the guest's own, on another filesystem than
	// the share: the share's directory moves to /dev/shm.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	shm, err := os.MkdirTemp("/dev/shm", "authshare-")
	if err != nil {
		t.Skip("no /dev/shm")
	}
	t.Cleanup(func() { _ = os.RemoveAll(shm) })
	if err := os.WriteFile(filepath.Join(shm, ".credentials.json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(share)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shm, dir); err != nil {
		t.Fatal(err)
	}
	if got := Stale(p); got != "" {
		t.Fatalf("a login file on another filesystem = %q", got)
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if got := Stale(p); got != "" {
		t.Fatalf("no share = %q", got)
	}
}

type logBuf struct{ bytes.Buffer }

func keeper(p sysdep.Paths, stale string, swap func(sysdep.Paths) error) (*Keeper, *logBuf, *time.Time) {
	buf := &logBuf{}
	now := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	k := &Keeper{Paths: p, Log: slog.New(slog.NewTextHandler(buf, nil)), Now: func() time.Time { return now },
		Stale: func(sysdep.Paths) string { return stale }, Swap: swap}
	return k, buf, &now
}

// TestKeeperSwapsOnceAndBacksOff: a stale bind is swapped and logged with
// its reason; a failed swap, a swap that leaves it still stale, waits
// RetryAfter; a kernel that cannot mount beneath stops the keeper, which
// never falls back to unmount-then-bind.
func TestKeeperSwapsOnceAndBacksOff(t *testing.T) {
	p, _, _ := fixture(t)
	ctx := context.Background()
	swaps := 0
	k, buf, _ := keeper(p, ReasonReplaced, func(sysdep.Paths) error { swaps++; return nil })
	if !k.Check(ctx) || swaps != 1 || !strings.Contains(buf.String(), "reason=replaced") {
		t.Fatalf("swaps = %d, log %q", swaps, buf.String())
	}

	k, buf, now := keeper(p, ReasonDeleted, func(sysdep.Paths) error { swaps++; return ErrStillStale })
	swaps = 0
	k.Check(ctx)
	k.Check(ctx)
	if swaps != 1 || !strings.Contains(buf.String(), "error_code=still_stale") || !strings.Contains(buf.String(), "reason=deleted") {
		t.Fatalf("after a still-stale swap: swaps = %d, log %q", swaps, buf.String())
	}
	*now = now.Add(RetryAfter + time.Second)
	k.Check(ctx)
	if swaps != 2 {
		t.Fatalf("after RetryAfter: swaps = %d, want 2", swaps)
	}

	k, buf, now = keeper(p, ReasonReplaced, func(sysdep.Paths) error { swaps++; return ErrOldKernel })
	swaps = 0
	k.Check(ctx)
	*now = now.Add(24 * time.Hour)
	k.Check(ctx)
	if swaps != 1 || !strings.Contains(buf.String(), "cannot bind it again safely") {
		t.Fatalf("an old kernel: swaps = %d, log %q", swaps, buf.String())
	}

	// No script (the NixOS base): nothing is looked at.
	if err := os.Remove(filepath.Join(p.Root, Script)); err != nil {
		t.Fatal(err)
	}
	k, _, _ = keeper(p, ReasonReplaced, func(sysdep.Paths) error { swaps++; return nil })
	swaps = 0
	if k.Check(ctx) || swaps != 0 {
		t.Fatalf("a base without the script swapped %d", swaps)
	}
}

// TestSwapRefusesASymlink: the login path must be a file; the swap never
// mounts over a symlink (and, unprivileged, never reaches a mount call).
func TestSwapRefusesASymlink(t *testing.T) {
	p, share, target := fixture(t)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(share, target); err != nil {
		t.Fatal(err)
	}
	if err := Swap(p); err == nil || errors.Is(err, ErrOldKernel) {
		t.Fatalf("swap over a symlink = %v", err)
	}
}
