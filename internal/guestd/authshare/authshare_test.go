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

// TestStaleReasonNamesARename (cr-login pass 2, P3-1): a rename over the
// share's file leaves the bound file on another inode with no links; it
// is "replaced". "deleted" is the same inode with no links.
func TestStaleReasonNamesARename(t *testing.T) {
	for _, c := range []struct {
		sDev, sIno, tDev, tIno, nlink uint64
		want                          string
	}{
		{1, 10, 1, 9, 0, ReasonReplaced},
		{1, 10, 1, 9, 1, ReasonReplaced},
		{1, 10, 1, 10, 0, ReasonDeleted},
		{1, 10, 1, 10, 1, ""},
		{1, 10, 2, 9, 0, ""},
	} {
		if got := staleReason(c.sDev, c.sIno, c.tDev, c.tIno, c.nlink); got != c.want {
			t.Errorf("staleReason(%+v) = %q, want %q", c, got, c.want)
		}
	}
}

// TestKernelBeneathFromTheRelease (P3-3): mount-beneath is decided from
// the kernel's version, not from an EINVAL.
func TestKernelBeneathFromTheRelease(t *testing.T) {
	for rel, want := range map[string]bool{
		"6.8.0-49-generic": true, "6.18.57": true, "7.0.0-1014-azure": true, "6.5.0": true,
		"6.4.16": false, "5.15.0-1-generic": false, "": true, "x": true,
	} {
		if got := kernelBeneath(rel); got != want {
			t.Errorf("kernelBeneath(%q) = %v, want %v", rel, got, want)
		}
	}
}

// TestSwapWithNoLoginPathIsForTheBootScript (P3-2): no login path at all
// is ErrNoLoginPath, which `guestd auth-rebind` turns into exit 3 so
// hostd's script creates the file and binds it the boot's way.
func TestSwapWithNoLoginPathIsForTheBootScript(t *testing.T) {
	p, _, target := fixture(t)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := Swap(p); !errors.Is(err, ErrNoLoginPath) {
		t.Fatalf("swap with no login path = %v, want ErrNoLoginPath", err)
	}
}

// TestCheckIsFreeAgainWhenItReturns (ai-relay saw TestKeeperSwapsOnceAndBacksOff
// fail once under load, "swaps = 1, want 2"): when Check returns, the next
// Check must run. Before, the look's goroutine handed back its answer
// and only then marked the keeper free, so a Check right after could
// find it still busy and do nothing.
func TestCheckIsFreeAgainWhenItReturns(t *testing.T) {
	p, _, _ := fixture(t)
	swaps := 0
	k, _, _ := keeper(p, ReasonReplaced, func(sysdep.Paths) error { swaps++; return nil })
	const n = 5000
	for i := 0; i < n; i++ {
		k.Check(context.Background())
	}
	if swaps != n {
		t.Fatalf("%d back-to-back checks of a stale bind swapped %d times", n, swaps)
	}
}
