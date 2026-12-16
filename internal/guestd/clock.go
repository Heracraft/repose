package guestd

import (
	"os"
	"path/filepath"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// touchDesktopStamps updates the mtime of /run/repose/desktop/{last-client,last-cdp}
// to now (matching settleGuestd's pre-I-2353 touch+chown) without forking a shell.
// Absent desktop directory is normal for a guest without a desktop and is a no-op.
func (s *Server) touchDesktopStamps(now time.Time) {
	dir := filepath.Join(s.paths.RunDir(), "desktop")
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return
	}
	uid, gid := sysdep.DevIdentity()
	for _, name := range []string{"last-client", "last-cdp"} {
		p := filepath.Join(dir, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			continue
		}
		_ = f.Close()
		_ = os.Chtimes(p, now, now)
		_ = os.Chown(p, uid, gid)
	}
}
