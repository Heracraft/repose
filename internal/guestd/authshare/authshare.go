// Package authshare keeps the Claude login share bound (DECISIONS I-278,
// I-1780). The guest binds the share's one file over
// ~/.claude/.credentials.json. A bind pins the file it was made from, so
// when anything replaces the share's file by rename (a writer without the
// bind; seen on a Mac, ENG-260), the bind keeps serving the old, deleted
// file until the machine restarts. Every Interval the keeper compares the
// two with stat, and when the bind no longer is the share's file it runs
// the guest's own rebind. It never opens either file.
package authshare

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// Interval is how often the keeper looks: two stats.
const Interval = 15 * time.Second

// RetryAfter is how long a failed rebind waits before the next try.
const RetryAfter = 10 * time.Minute

// Script is the Ubuntu base's unit script that makes the bind; a guest
// without it (the NixOS base) is left alone.
const Script = "/usr/local/libexec/repose/repose-claude-auth"

// Rebind drops every bind whose source is a file inside the claude-auth
// share (findmnt shows it as claude-auth[/<file>]) and makes it afresh
// with the guest's own script, as hostd does after a restore on a Mac
// (internal/hostd/guest rebindAuthScript, I-1666).
const Rebind = `findmnt -rn -t virtiofs -o TARGET,SOURCE | awk '$2 ~ /^claude-auth\[\// {print $1}' | while read -r t; do umount -l "$t"; done; exec ` + Script

// Keeper watches one guest's login bind.
type Keeper struct {
	Paths sysdep.Paths
	Run   sysdep.Runner
	Log   *slog.Logger
	Now   func() time.Time

	failedAt time.Time
}

func (k *Keeper) share() string {
	return filepath.Join(k.Paths.RunDir(), "claude-auth", ".credentials.json")
}
func (k *Keeper) target() string {
	return filepath.Join(k.Paths.Home(), ".claude", ".credentials.json")
}

// Stale reports whether the bind over ~/.claude/.credentials.json is on the
// share's filesystem but is no longer the share's file: another inode, or
// one that has been deleted. No share, no bind (the file is the guest's
// own, on another filesystem) or either file missing is not stale.
func (k *Keeper) Stale() bool {
	var s, t syscall.Stat_t
	if syscall.Stat(k.share(), &s) != nil || syscall.Stat(k.target(), &t) != nil {
		return false
	}
	if s.Dev != t.Dev {
		return false
	}
	return s.Ino != t.Ino || t.Nlink == 0
}

// Check binds the file again when it is stale, and reports whether it did.
func (k *Keeper) Check(ctx context.Context) bool {
	now := k.now()
	if !k.failedAt.IsZero() && now.Sub(k.failedAt) < RetryAfter {
		return false
	}
	if _, err := os.Stat(filepath.Join(k.Paths.Root, Script)); err != nil || !k.Stale() {
		return false
	}
	res, err := k.Run.Run(ctx, sysdep.RunSpec{Argv: []string{"/bin/sh", "-c", Rebind}, Env: sysdep.DevEnv(k.Paths, "root"), MaxOutput: 4 << 10})
	if err != nil || res.ExitCode != 0 {
		k.failedAt = now
		k.Log.Warn("login file could not be bound again", "event", "auth_share", "error_code", sysdep.CodeOf(err))
		return false
	}
	k.failedAt = time.Time{}
	k.Log.Info("login file bound again: the share's file was replaced", "event", "auth_share")
	return true
}

// Loop checks every Interval until ctx ends.
func (k *Keeper) Loop(ctx context.Context) {
	t := time.NewTicker(Interval)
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
