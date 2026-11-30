// Package authshare keeps the Claude login share bound (DECISIONS I-278,
// I-1780). The guest binds the share's one file over
// ~/.claude/.credentials.json, which this package never opens (I-278:
// stat, lstat and mount calls only). A bind pins the file it was made from, so
// when anything replaces the share's file by rename (a writer without the
// bind; seen on a Mac, ENG-260, and not known on Linux), the bind keeps
// serving the old, deleted file until the machine restarts. Every Interval
// the keeper compares the two with stat, and when the bind no longer is
// the share's file it swaps in a fresh bind beneath the stale one before
// taking the stale one away, so the login path is never left unmounted.
// It never opens either file: open_tree returns a mount, not an open file.
package authshare

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// Interval is how often the keeper looks: two stats. guestd reads it
// when it builds the keeper (tests shorten it).
var Interval = 15 * time.Second

// RetryAfter is how long a failed rebind waits before the next try.
const RetryAfter = 10 * time.Minute

// Timeout bounds one look and one swap: a share that hangs (virtiofsd
// gone) must not wedge the keeper.
const Timeout = 20 * time.Second

// Script is the Ubuntu base's unit script that makes the bind at boot; a
// guest without it (the NixOS base) is left alone.
const Script = "/usr/local/libexec/repose/repose-claude-auth"

// lockFile serialises swaps: the keeper's and hostd's after a restore
// (`guestd auth-rebind`), so two never stack two binds.
const lockFile = "claude-auth-rebind.lock"

// moveMountBeneath is MOVE_MOUNT_BENEATH (Linux 6.5): the moved mount goes
// beneath the top mount at the target instead of over it.
const moveMountBeneath = 0x200

// ErrOldKernel is a kernel without MOVE_MOUNT_BENEATH. The swap is not
// done the old way (unmount, then bind): in that window Claude Code's
// rename lands on the guest volume, which misses the share and leaves a
// copy of the login in the machine's snapshots.
var ErrOldKernel = errors.New("the kernel cannot mount beneath (Linux 6.5)")

// ErrUnreadable is a login path the kernel cannot stat at all (ESTALE,
// EIO: the bind went bad across a VZ restore, I-1666). Nothing can be
// mounted beneath a path that does not resolve, so hostd's rebind falls
// back to the old unmount-then-bind for this case only; the file is not
// readable by Claude Code either, so the gap risks nothing more.
var ErrUnreadable = errors.New("the login path cannot be read")

// ErrNoLoginPath is a guest with no ~/.claude/.credentials.json at all
// (an lstat answer; the file is never opened).
var ErrNoLoginPath = errors.New("there is no login path")

// ErrStillStale is a swap that returned but left the bind stale.
var ErrStillStale = errors.New("the login file is still not the share's after the swap")

// Reasons a bind is stale, for the log line.
const (
	ReasonReplaced = "replaced" // the share's file is another inode now
	ReasonDeleted  = "deleted"  // the bound file has no links left
)

// Paths of the two files.
func sharePath(p sysdep.Paths) string {
	return filepath.Join(p.RunDir(), "claude-auth", ".credentials.json")
}
func targetPath(p sysdep.Paths) string {
	return filepath.Join(p.Home(), ".claude", ".credentials.json")
}

// Stale says why the bind over ~/.claude/.credentials.json (stat only,
// never opened) is on the share's filesystem but no longer the share's
// file, or "" when it is current, when there is no share, when the login
// file is the guest's own (another filesystem), or when either is missing
// or a symlink.
func Stale(p sysdep.Paths) string {
	var s, t, l syscall.Stat_t
	if syscall.Stat(sharePath(p), &s) != nil || syscall.Lstat(targetPath(p), &l) != nil ||
		l.Mode&syscall.S_IFMT != syscall.S_IFREG || syscall.Stat(targetPath(p), &t) != nil {
		return ""
	}
	return staleReason(s.Dev, s.Ino, t.Dev, t.Ino, uint64(t.Nlink))
}

// staleReason orders the checks: another inode first, since a rename
// over the share's file also leaves the bound one with no links (it is
// "replaced", what the log is meant to catch); "deleted" is the bound
// file unlinked while the share's path still names it.
func staleReason(sDev, sIno, tDev, tIno, tNlink uint64) string {
	switch {
	case sDev != tDev:
		return ""
	case sIno != tIno:
		return ReasonReplaced
	case tNlink == 0:
		return ReasonDeleted
	}
	return ""
}

// Swap binds the share's file at the login path again, beneath the bind
// there, then detaches the old one, under lockFile. A login path that is
// not a mount point (no bind at all) gets a plain bind. It re-checks after
// and returns ErrStillStale if the swap did not take.
func Swap(p sysdep.Paths) error {
	if !kernelBeneath(release()) {
		return ErrOldKernel
	}
	unlock, err := lock(p)
	if err != nil {
		return err
	}
	defer unlock()
	share, target := sharePath(p), targetPath(p)
	var l syscall.Stat_t
	if err := syscall.Lstat(target, &l); err != nil && !errors.Is(err, syscall.ENOENT) {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	} else if err != nil {
		// No login path at all: nothing is bound, so there is no gap to
		// avoid, and hostd's script makes the file and binds it the
		// boot's way (I-1666).
		return fmt.Errorf("%w: %w", ErrNoLoginPath, err)
	} else if l.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return fmt.Errorf("login path is not a file: %w", syscall.EINVAL)
	}
	var sh syscall.Stat_t
	if err := syscall.Stat(share, &sh); err != nil {
		return fmt.Errorf("no share: %w", err)
	}
	mounted, err := isMountPoint(target)
	if err != nil {
		return err
	}
	fd, err := unix.OpenTree(unix.AT_FDCWD, share, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return fmt.Errorf("open_tree: %w", err)
	}
	defer unix.Close(fd) //nolint:errcheck // a detached tree goes with its fd
	flags := unix.MOVE_MOUNT_F_EMPTY_PATH
	if mounted {
		flags |= moveMountBeneath
	}
	if err := unix.MoveMount(fd, "", unix.AT_FDCWD, target, flags); err != nil {
		// The kernel was checked above: an EINVAL here is this mount's
		// (a propagation case), retried after RetryAfter like any other.
		return fmt.Errorf("move_mount: %w", err)
	}
	if mounted {
		if err := unix.Unmount(target, unix.MNT_DETACH); err != nil {
			return fmt.Errorf("detach the old bind: %w", err)
		}
	}
	if Stale(p) != "" {
		return ErrStillStale
	}
	return nil
}

// release is the running kernel's release string (uname -r).
func release() string {
	var u unix.Utsname
	if unix.Uname(&u) != nil {
		return ""
	}
	return unix.ByteSliceToString(u.Release[:])
}

// kernelBeneath reports whether a kernel release has MOVE_MOUNT_BENEATH
// (Linux 6.5), read from its version and not guessed from an error: an
// EINVAL from move_mount has other causes. An unreadable release is taken
// as new enough, so the swap is tried and its error logged.
func kernelBeneath(rel string) bool {
	var major, minor int
	if _, err := fmt.Sscanf(rel, "%d.%d", &major, &minor); err != nil {
		return true
	}
	return major > 6 || (major == 6 && minor >= 5)
}

// isMountPoint reports whether path is the root of a mount: its device
// differs from its directory's, or the kernel says so through statx.
func isMountPoint(path string) (bool, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &st); err != nil {
		return false, err
	}
	if st.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 {
		return st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
	}
	var d unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, filepath.Dir(path), 0, unix.STATX_BASIC_STATS, &d); err != nil {
		return false, err
	}
	return st.Dev_major != d.Dev_major || st.Dev_minor != d.Dev_minor, nil
}

// lock takes lockFile in the run directory, waiting up to Timeout.
func lock(p sysdep.Paths) (func(), error) {
	f, err := os.OpenFile(filepath.Join(p.RunDir(), lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(Timeout)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("rebind lock: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Keeper watches one guest's login bind.
type Keeper struct {
	Paths sysdep.Paths
	Log   *slog.Logger
	Now   func() time.Time
	// Every is how often Loop looks; zero is Interval.
	Every time.Duration
	// Swap and Stale are the package's; tests replace them.
	Swap  func(sysdep.Paths) error
	Stale func(sysdep.Paths) string

	failedAt time.Time
	oldKern  bool
	busy     atomic.Bool
	// Checks counts the looks, for the test that guestd runs the keeper.
	Checks atomic.Int64
}

// Check swaps the bind when it is stale, and reports whether it did. One
// look at a time; a look that outlasts Timeout is left to finish alone.
func (k *Keeper) Check(ctx context.Context) bool {
	if !k.busy.CompareAndSwap(false, true) {
		return false
	}
	done := make(chan bool, 1)
	go func() {
		// Free before the answer: the caller's next Check must find the
		// keeper free once this one has returned.
		ok := k.check()
		k.busy.Store(false)
		done <- ok
	}()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	select {
	case ok := <-done:
		return ok
	case <-ctx.Done():
		k.Log.Warn("login file check did not finish", "event", "auth_share", "reason", "timeout")
		return false
	}
}

func (k *Keeper) check() bool {
	k.Checks.Add(1)
	now := k.now()
	if k.oldKern || (!k.failedAt.IsZero() && now.Sub(k.failedAt) < RetryAfter) {
		return false
	}
	if _, err := os.Stat(filepath.Join(k.Paths.Root, Script)); err != nil {
		return false
	}
	stale, swap := k.Stale, k.Swap
	if stale == nil {
		stale = Stale
	}
	if swap == nil {
		swap = Swap
	}
	reason := stale(k.Paths)
	if reason == "" {
		return false
	}
	// The reason names the case, so the writer that replaced the share's
	// file shows in the log when it ever happens on Linux (none is known).
	if err := swap(k.Paths); err != nil {
		if errors.Is(err, ErrOldKernel) {
			k.oldKern = true
			k.Log.Warn("login file is stale and this kernel cannot bind it again safely; the next restart binds it", "event", "auth_share", "reason", reason)
			return false
		}
		k.failedAt = now
		k.Log.Warn("login file could not be bound again", "event", "auth_share", "reason", reason, "error_code", errCode(err))
		return false
	}
	k.failedAt = time.Time{}
	k.Log.Info("login file bound again", "event", "auth_share", "reason", reason)
	return true
}

// errCode is the errno's name, or a fixed word: never a path.
func errCode(err error) string {
	var en syscall.Errno
	switch {
	case errors.As(err, &en):
		return unix.ErrnoName(en)
	case errors.Is(err, ErrStillStale):
		return "still_stale"
	}
	return "other"
}

// Loop checks every Interval until ctx ends.
func (k *Keeper) Loop(ctx context.Context) {
	every := k.Every
	if every <= 0 {
		every = Interval
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			k.Check(ctx)
		}
	}
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}
