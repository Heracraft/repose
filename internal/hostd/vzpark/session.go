package vzpark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/shell"
)

// Session is the login session of one user as the window server
// publishes it (IORegistry IOConsoleUsers).
type Session struct {
	LoggedIn  bool
	OnConsole bool
	Locked    bool
	// LockID is when macOS says it locked the screen, as it says it, so
	// two readings of one lock are the same; "" where it says nothing.
	LockID string
	// ReadsLocked and SavesLocked are a Mac on which hostd's own trial VM
	// was saved and restored with the screen locked (DECISIONS I-2700):
	// what hostd then does behind the lock.
	ReadsLocked, SavesLocked bool
}

// Unlocked is the state in which hostd saves a VM: on macOS 15 the Secure
// Enclave key VZ makes for a save is usable only while the user's session
// is unlocked (DECISIONS I-1662).
func (s Session) Unlocked() bool {
	return s.LoggedIn && s.OnConsole && (!s.Locked || s.SavesLocked)
}

// CanRestore is the state in which VZ can read a save file: unlocked
// (restores failed "permission denied" n=5 while locked, I-1662), or
// locked on a Mac whose trial read one.
func (s Session) CanRestore() bool {
	return s.Unlocked() || (s.LoggedIn && s.OnConsole && s.ReadsLocked)
}

// CanSave is whether VZ can save a running VM now, and the park's fixed
// reason when it cannot. With nobody logged in a save ends the VM in
// every launchd domain: the system domain with UserName, the user's
// background domain and, from ssh, no domain at all ("The virtual
// machine stopped unexpectedly", lab Mac 2026-12-06 20:15Z, DECISIONS
// I-2000). A system-domain job ends the same way even while the user is
// logged in (20:13Z), so a VM started with nobody logged in never saves.
// A save while the screen is locked fails and can end the VM (I-1682).
func (s Session) CanSave(systemDomain bool) (bool, string) {
	switch {
	case !s.LoggedIn:
		return false, guest.SkipNoLogin
	case !s.Unlocked():
		return false, guest.SkipLocked
	case systemDomain:
		return false, SkipStartedWithNoLogin
	}
	return true, ""
}

// SkipStartedWithNoLogin is the park's reason for a VM started in the
// system domain, with nobody logged in (I-1664).
const SkipStartedWithNoLogin = "started with nobody logged in"

// ReadSession reads uid's session from `ioreg -n Root -d1 -a`, through
// plutil's JSON. No session for uid is LoggedIn false.
func ReadSession(ctx context.Context, r shell.Runner, uid int) (Session, error) {
	res, err := r.Run(ctx, "/bin/sh", "-c", SessionCommand)
	if err != nil {
		return Session{}, err
	}
	return ParseSession(res.Stdout, uid)
}

// SessionCommand prints IOConsoleUsers as JSON; any user can run it.
const SessionCommand = "/usr/sbin/ioreg -n Root -d1 -a | /usr/bin/plutil -extract IOConsoleUsers json -o - -"

// ParseSession reads uid's session from SessionCommand's output. At the
// login window the list holds only the window server's own entry, so
// uid has none and is not logged in.
func ParseSession(b []byte, uid int) (Session, error) {
	var users []map[string]any
	if err := json.Unmarshal(b, &users); err != nil {
		return Session{}, err
	}
	for _, u := range users {
		id, _ := u["kCGSSessionUserIDKey"].(float64)
		if int(id) != uid {
			continue
		}
		done, _ := u["kCGSessionLoginDoneKey"].(bool)
		on, _ := u["kCGSSessionOnConsoleKey"].(bool)
		locked, _ := u["CGSSessionScreenIsLocked"].(bool)
		s := Session{LoggedIn: done, OnConsole: on, Locked: locked}
		if at, ok := u["CGSSessionScreenLockedTime"]; ok {
			s.LockID = fmt.Sprint(at)
		}
		return s, nil
	}
	return Session{}, nil
}

// ScreenLockOff reads `sysadminctl -screenLock status` (run as the user):
// true only when it says the screen lock is off. A Mac whose screen can
// lock cannot restore a save while locked (I-1662), so a machine rested as
// a save there could be out of reach until someone unlocks the Mac.
func ScreenLockOff(out []byte) bool {
	return bytes.Contains(out, []byte("screenLock is off"))
}

// ReadScreenLockOff asks sysadminctl as user uid/name, in that user's
// session; an answer it cannot read is "the lock may be on".
func ReadScreenLockOff(ctx context.Context, r shell.Runner, uid int, name string) bool {
	res, err := r.Run(ctx, "/bin/launchctl", "asuser", strconv.Itoa(uid), "/usr/bin/sudo", "-n", "-u", name, "/usr/sbin/sysadminctl", "-screenLock", "status")
	if err != nil {
		return false
	}
	return ScreenLockOff(res.Stdout) || ScreenLockOff(res.Stderr)
}
