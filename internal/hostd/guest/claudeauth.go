package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/virtiofs"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// The Claude login share (DECISIONS I-278). A user signs in to Claude Code
// once, in any guest, through Anthropic's own flow; the file it writes is
// on a directory the host shares into every guest of that user, so every
// other project is signed in too. hostd creates the directory and serves
// it. It never opens, reads, copies or moves anything inside it.
//
//	UsersDir/                0711 root
//	  <user_id>/             0711 root
//	    last-guest           root; mtime is when a guest of this user last booted or was seen
//	    claude-auth/         0700 AuthUser, the only thing the guest sees; the
//	                         mount point of vg-guests/auth-<user_id>
//	    claude-auth.legacy/  a pre-I-464 share, until no guest of the user runs
//
// The share is its own small volume (DECISIONS I-464), not a directory on
// the host's root filesystem: a guest writes there freely, and on / a fill
// would reach the store, hostd's state and every other tenant's builds.
// The volume's size and inode count bound what one user can write.

// authLastGuest is the marker whose age decides the sweep.
const authLastGuest = "last-guest"

// authLegacy is where a share from before I-464, a plain directory on the
// root filesystem, is moved when the volume is first mounted. A guest
// started before the change still serves it until it stops; the sweep
// removes it once no guest of the user runs.
const authLegacy = "claude-auth.legacy"

// lockUser holds the user's login-share lock until the returned func runs.
func (m *Manager) lockUser(userID string) func() {
	v, _ := m.authLocks.LoadOrStore(userID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// AuthVolumeName is the login-share volume of a user.
func AuthVolumeName(userID string) string { return "auth-" + userID }

// userIDRe is what a user id may look like to become a path segment; the
// api sends a UUID, and anything else gets no share rather than a path.
var userIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func (m *Manager) authUserDir(userID string) string { return filepath.Join(m.cfg.UsersDir, userID) }

// hasAuthShare reports whether a guest gets the login share: it needs a
// user id that is safe as a path segment. Guests created before hostd
// recorded user ids have none and keep their own login.
func hasAuthShare(g *state.Guest) bool { return userIDRe.MatchString(g.UserID) }

// prepareAuthShare creates the user's share and the guest's socket
// directory and marks the user as having a guest here. Every step is
// idempotent; a directory that exists is re-owned and re-moded through
// ensureDir, which never follows a link: the socket directory is in the
// guest directory, where the hypervisor's user can create entries.
func (m *Manager) prepareAuthShare(ctx context.Context, g *state.Guest, dir string) (virtiofs.AuthConfig, error) {
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	auid, agid, err := lookup(m.cfg.AuthUser)
	if err != nil {
		return virtiofs.AuthConfig{}, fmt.Errorf("login share user %s: %w", m.cfg.AuthUser, err)
	}
	_, ggid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		return virtiofs.AuthConfig{}, fmt.Errorf("guest user %s: %w", m.cfg.GuestUser, err)
	}
	udir := m.authUserDir(g.UserID)
	share := filepath.Join(udir, "claude-auth")
	// Two guests of one user booting together would otherwise race on
	// lvcreate, mkfs and mount; each step below also accepts what an
	// earlier run left (an existing volume, filesystem or mount).
	defer m.lockUser(g.UserID)()
	if err := os.MkdirAll(filepath.Dir(m.cfg.UsersDir), 0o755); err != nil {
		return virtiofs.AuthConfig{}, err
	}
	for _, d := range []struct {
		path     string
		mode     os.FileMode
		uid, gid int
	}{
		{m.cfg.UsersDir, 0o711, -1, -1},
		{udir, 0o711, -1, -1},
		// The socket directory, like the store's: the virtiofsd creates
		// its socket there and the hypervisor (group) connects to it.
		{filepath.Dir(ch.AuthSocket(dir)), 0o750, auid, ggid},
	} {
		if err := ensureDir(d.path, d.mode, d.uid, d.gid); err != nil {
			return virtiofs.AuthConfig{}, err
		}
	}
	if err := m.mountAuthVolume(ctx, g.UserID, share); err != nil {
		return virtiofs.AuthConfig{}, err
	}
	// The volume's root, which is what the guest sees.
	if err := ensureDir(share, 0o700, auid, agid); err != nil {
		return virtiofs.AuthConfig{}, err
	}
	if err := touch(filepath.Join(udir, authLastGuest), m.d.Now()); err != nil {
		return virtiofs.AuthConfig{}, err
	}
	return virtiofs.AuthConfig{SharedDir: share, User: m.cfg.AuthUser, Group: m.cfg.AuthUser, UID: auid, GID: agid,
		Binary: m.cfg.VirtiofsBinary, SocketGroup: m.cfg.GuestUser}, nil
}

// mountAuthVolume creates the user's login-share volume if missing and
// mounts it at share. A share directory left from before I-464 is moved
// aside (renamed, never opened) so the mount does not hide it on the root
// filesystem; the user signs in once more on this host.
func (m *Manager) mountAuthVolume(ctx context.Context, userID, share string) error {
	if m.d.Mount == nil {
		return errors.New("no mounter")
	}
	if ok, err := m.d.Mount.IsMounted(share); err != nil || ok {
		return err
	}
	vol := AuthVolumeName(userID)
	if err := m.d.LVM.CreateVolume(ctx, vol, m.cfg.AuthVolumeBytes); err != nil {
		return err
	}
	if err := m.d.LVM.MkfsShare(ctx, vol); err != nil {
		return err
	}
	if entries, err := os.ReadDir(share); err == nil && len(entries) > 0 {
		legacy := filepath.Join(filepath.Dir(share), authLegacy)
		if _, err := os.Lstat(legacy); err == nil {
			// Moved aside once already; this is a second generation of
			// the same thing, written by a guest that predates both.
			if err := os.RemoveAll(share); err != nil {
				return err
			}
		} else if err := os.Rename(share, legacy); err != nil {
			return err
		}
	}
	if err := ensureDir(share, 0o700, -1, -1); err != nil {
		return err
	}
	if err := m.d.Mount.Mount(ctx, m.d.LVM.DevPath(vol), share); err != nil {
		return err
	}
	// mkfs leaves lost+found; the guest has no use for it.
	_ = os.Remove(filepath.Join(share, "lost+found"))
	return nil
}

// removeAuthShare unmounts and removes a user's volume, then the user's
// directory.
func (m *Manager) removeAuthShare(ctx context.Context, userID string) error {
	if m.d.Mount != nil {
		if err := m.d.Mount.Unmount(ctx, filepath.Join(m.authUserDir(userID), "claude-auth")); err != nil {
			return err
		}
	}
	if err := m.d.LVM.RemoveVolume(ctx, AuthVolumeName(userID)); err != nil {
		return err
	}
	return os.RemoveAll(m.authUserDir(userID))
}

// sweepUser removes the user's share under the user's lock, after checking
// again that the marker is old and no guest of the user exists: a guest
// that booted since the sweep listed the guests has stamped the marker.
func (m *Manager) sweepUser(ctx context.Context, userID, marker string, now time.Time) (bool, error) {
	defer m.lockUser(userID)()
	fi, err := os.Stat(marker)
	if err != nil || now.Sub(fi.ModTime()) <= m.cfg.AuthKeep {
		return false, nil
	}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return false, err
	}
	for _, g := range gs {
		if g.UserID == userID {
			return false, nil
		}
	}
	return true, m.removeAuthShare(ctx, userID)
}

// removeOrphanVolume removes a user's volume whose directory is gone,
// unless a guest of the user created it again meanwhile.
func (m *Manager) removeOrphanVolume(ctx context.Context, userID string) error {
	defer m.lockUser(userID)()
	if _, err := os.Lstat(m.authUserDir(userID)); err == nil {
		return nil
	}
	return m.removeAuthShare(ctx, userID)
}

// startAuthShare runs the guest's login-share virtiofsd and waits for its
// socket. The guest boots without the share when this fails: the user
// then signs in inside that guest as before, which is better than a guest
// that does not start.
func (m *Manager) startAuthShare(ctx context.Context, g *state.Guest, dir string) bool {
	if m.cfg.NoAuthShare || !hasAuthShare(g) {
		return false
	}
	if m.d.DirectAuthShare {
		if err := m.prepareDirectAuthShare(g, dir); err != nil {
			m.log(g).Warn("guest starts without the login share", "event", "auth_share", "err", err.Error())
			return false
		}
		return true
	}
	cfg, err := m.prepareAuthShare(ctx, g, dir)
	if err == nil {
		err = virtiofs.StartAuth(ctx, m.d.Systemd, cfg, g.GuestID, ch.AuthSocket(dir))
	}
	if err == nil {
		err = m.waitSocket(ctx, virtiofs.AuthUnit(g.GuestID), ch.AuthSocket(dir))
	}
	if err != nil {
		_ = virtiofs.StopAuth(ctx, m.d.Systemd, g.GuestID) // a half-started share is not attached
		m.log(g).Warn("guest starts without the login share", "event", "auth_share", "err", err.Error())
		return false
	}
	return true
}

// SweepAuthShares removes the login share of every user who has had no
// guest on this host for AuthKeep, and stamps the marker of every user
// who still has one. It runs at start and daily. A share with no marker
// (a hostd that died between mkdir and touch) starts its clock now.
func (m *Manager) SweepAuthShares(ctx context.Context) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		m.d.Log.Warn("login share sweep: list guests", "event", "auth_share_sweep", "err", err.Error())
		return
	}
	has, running := map[string]bool{}, map[string]bool{}
	for _, g := range gs {
		has[g.UserID] = true
		if g.State != StateStopped && g.State != StateError && g.State != StateDestroyed {
			running[g.UserID] = true
		}
	}
	entries, err := os.ReadDir(m.cfg.UsersDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.d.Log.Warn("login share sweep: read users dir", "event", "auth_share_sweep", "err", err.Error())
		}
		return
	}
	now := m.d.Now()
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !userIDRe.MatchString(id) {
			continue
		}
		marker := filepath.Join(m.authUserDir(id), authLastGuest)
		fi, err := os.Stat(marker)
		switch {
		case has[id] || errors.Is(err, fs.ErrNotExist):
			err = touch(marker, now)
		case err == nil && now.Sub(fi.ModTime()) > m.cfg.AuthKeep:
			var removed bool
			removed, err = m.sweepUser(ctx, id, marker, now)
			if removed {
				m.d.Log.Info("login share removed", "event", "auth_share_sweep", "user_id", id)
			}
		}
		if err != nil {
			m.d.Log.Warn("login share sweep", "event", "auth_share_sweep", "user_id", id, "err", err.Error())
		}
		// No guest of the user runs, so no virtiofsd serves the pre-I-464
		// directory any more.
		if legacy := filepath.Join(m.authUserDir(id), authLegacy); !running[id] {
			if err := os.RemoveAll(legacy); err != nil {
				m.d.Log.Warn("login share sweep: legacy share", "event", "auth_share_sweep", "user_id", id, "err", err.Error())
			}
		}
	}
	// A volume whose user directory is gone (a removal interrupted
	// between lvremove and rm) and who has no guest here.
	vols, err := m.d.LVM.ListVolumes(ctx)
	if err != nil {
		m.d.Log.Warn("login share sweep: list volumes", "event", "auth_share_sweep", "err", err.Error())
		return
	}
	for _, v := range vols {
		id, ok := strings.CutPrefix(v, "auth-")
		if !ok || has[id] {
			continue
		}
		if _, err := os.Lstat(m.authUserDir(id)); errors.Is(err, fs.ErrNotExist) {
			if err := m.removeOrphanVolume(ctx, id); err != nil {
				m.d.Log.Warn("login share sweep: orphan volume", "event", "auth_share_sweep", "volume", v, "err", err.Error())
			}
		}
	}
}

// touch creates path if missing and sets its mtime.
func touch(path string, t time.Time) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, t, t)
}

// AuthShareDirFile names, beside the share's socket path, the directory a
// hypervisor that shares directories itself attaches under AuthTag
// (repose-vm on a Mac, DECISIONS I-1666).
const AuthShareDirFile = "share-dir"

// prepareDirectAuthShare is the login share of a host whose hypervisor
// shares a directory itself (a Mac: a VZ shared directory, which gives
// every file the guest's own uid with its mode kept, so no uid mapping and
// no virtiofsd). The share is a plain directory: no volume bounds it, so
// on a Mac it is bounded by the user's own disk. hostd never opens what is
// inside it.
func (m *Manager) prepareDirectAuthShare(g *state.Guest, dir string) error {
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	auid, agid, err := lookup(m.cfg.AuthUser)
	if err != nil {
		return fmt.Errorf("login share user %s: %w", m.cfg.AuthUser, err)
	}
	_, ggid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		return fmt.Errorf("guest user %s: %w", m.cfg.GuestUser, err)
	}
	defer m.lockUser(g.UserID)()
	udir := m.authUserDir(g.UserID)
	share := filepath.Join(udir, "claude-auth")
	sock := filepath.Dir(ch.AuthSocket(dir))
	if err := os.MkdirAll(filepath.Dir(m.cfg.UsersDir), 0o755); err != nil {
		return err
	}
	for _, d := range []struct {
		path     string
		mode     os.FileMode
		uid, gid int
	}{
		{m.cfg.UsersDir, 0o711, -1, -1},
		{udir, 0o711, -1, -1},
		{share, 0o700, auid, agid},
		{sock, 0o750, auid, ggid},
	} {
		if err := ensureDir(d.path, d.mode, d.uid, d.gid); err != nil {
			return err
		}
	}
	if m.d.BoundAuthShare != nil {
		// The bound filesystem's own root is what the guest sees: it is
		// given to the user after the mount, as the volume's root is on
		// Linux.
		if err := m.d.BoundAuthShare(context.Background(), udir, share, m.cfg.AuthVolumeBytes); err != nil {
			return fmt.Errorf("login share bound: %w", err)
		}
		if err := ensureDir(share, 0o700, auid, agid); err != nil {
			return err
		}
	}
	if err := touch(filepath.Join(udir, authLastGuest), m.d.Now()); err != nil {
		return err
	}
	p := filepath.Join(sock, AuthShareDirFile)
	tmp := p + ".new"
	if err := os.WriteFile(tmp, []byte(share+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// rebindAuthScript binds the login file again inside the guest. A base
// with repose-auth-rebind (DECISIONS I-1780) swaps a fresh bind in beneath
// the old one and then detaches the old one, so the login path is never
// unmounted: in that gap Claude Code's rename would land on the guest
// volume, missing the share and leaving a copy of the login in the
// machine's snapshots. An older base, a login path that no longer
// resolves at all (exit 3: the bind went bad across a VZ restore, where
// nothing can go beneath it), and a guest with no login path yet (exit 3
// too: nothing is bound, so there is no gap), keep the old way: every bind whose
// source is a file inside the claude-auth share (findmnt shows it as
// claude-auth[/<file>]) is dropped with a lazy unmount, and the guest's
// own script makes its bind afresh. hostd never names or opens what is in
// the share (I-278).
const rebindAuthScript = `r=/usr/local/libexec/repose/repose-auth-rebind; if [ -x "$r" ]; then "$r"; rc=$?; [ "$rc" -eq 3 ] || exit "$rc"; fi; findmnt -rn -t virtiofs -o TARGET,SOURCE | awk '$2 ~ /^claude-auth\[\// {print $1}' | while read -r t; do umount -l "$t"; done; exec /usr/local/libexec/repose/repose-claude-auth`

// rebindAuthShare runs after a restore of a guest with the login share on
// a host whose hypervisor shares the directory itself (a Mac): there the
// guest's bind of the login file went stale across a VZ restore while the
// directory still worked (DECISIONS I-1666). Best
// effort: a failure leaves the share's directory as it was.
func (m *Manager) rebindAuthShare(ctx context.Context, g *state.Guest, sess vsockclient.Session) {
	if !m.d.DirectAuthShare || !m.argsHaveAuthShare(g.GuestID) || sess == nil {
		return
	}
	if r, err := sess.Exec(ctx, []string{"/bin/sh", "-c", rebindAuthScript}, 20, ""); err != nil || r.GetExitCode() != 0 {
		m.log(g).Warn("login file not bound again after the restore", "event", "auth_share")
	}
}
