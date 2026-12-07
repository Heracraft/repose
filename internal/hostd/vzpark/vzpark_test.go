package vzpark

import (
	"context"
	"testing"

	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/park"
)

// The record's key check must hold after a round trip: a sealer that gave
// back another key made every Mac unpark fail "image key does not match"
// (lab Mac, 2026-11-26 15:25Z).
func TestSealerRoundTripKeepsTheKeyCheck(t *testing.T) {
	k, err := park.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	w, id, err := Sealer{}.Wrap(k)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Sealer{}.Unwrap(context.Background(), w, id)
	if err != nil {
		t.Fatal(err)
	}
	if park.KeyCheck(got) != park.KeyCheck(k) {
		t.Fatal("unwrapped key fails the record's check")
	}
	if _, err := (Sealer{}).Unwrap(context.Background(), w, "kv-1"); err == nil {
		t.Fatal("a Key Vault record must not unwrap here")
	}
}

func TestParseSession(t *testing.T) {
	// The lab Mac's IOConsoleUsers, unlocked, then with the lock key set.
	unlocked := `[{"kCGSSessionOnConsoleKey":true,"kCGSessionLoginDoneKey":true,"kCGSSessionUserNameKey":"ec2-user","kCGSSessionUserIDKey":501}]`
	s, err := ParseSession([]byte(unlocked), 501)
	if err != nil || !s.Unlocked() {
		t.Fatalf("%+v %v", s, err)
	}
	locked := `[{"kCGSSessionOnConsoleKey":true,"kCGSessionLoginDoneKey":true,"CGSSessionScreenIsLocked":true,"kCGSSessionUserIDKey":501}]`
	if s, _ := ParseSession([]byte(locked), 501); s.Unlocked() || !s.Locked {
		t.Fatalf("locked read as %+v", s)
	}
	if s, _ := ParseSession([]byte(unlocked), 502); s.LoggedIn || s.Unlocked() {
		t.Fatalf("another user's session read as %+v", s)
	}
	if s, _ := ParseSession([]byte(`[]`), 501); s.Unlocked() {
		t.Fatal("no session read as unlocked")
	}
}

func TestScreenLockOff(t *testing.T) {
	// sysadminctl's own lines on the lab Mac (macOS 15.8.3), on stderr.
	if !ScreenLockOff([]byte("2026-11-26 17:09:14.297 sysadminctl[3858:19749] screenLock is off\n")) {
		t.Fatal("off read as on")
	}
	for _, s := range []string{"2026-11-26 sysadminctl[1:2] screenLock delay is 300 seconds\n", "screenLock is immediate\n", ""} {
		if ScreenLockOff([]byte(s)) {
			t.Fatalf("%q read as off", s)
		}
	}
}

// A Mac nobody is logged in to is not a locked one (ENG-400, DECISIONS
// I-2000): a park there says nobody is logged in, so the restart's answer
// is the restart without memory, never "unlock it", which a Mac with no
// screen cannot do.
func TestCanSaveTellsNoLoginFromLocked(t *testing.T) {
	for _, c := range []struct {
		name   string
		s      Session
		system bool
		ok     bool
		reason string
	}{
		{"nobody logged in (loginwindow)", Session{}, false, false, guest.SkipNoLogin},
		{"nobody logged in, system job", Session{}, true, false, guest.SkipNoLogin},
		{"logged in, screen locked", Session{LoggedIn: true, OnConsole: true, Locked: true}, false, false, guest.SkipLocked},
		{"logged in, not on console", Session{LoggedIn: true}, false, false, guest.SkipLocked},
		{"unlocked, started with nobody logged in", Session{LoggedIn: true, OnConsole: true}, true, false, SkipStartedWithNoLogin},
		{"unlocked, agent job", Session{LoggedIn: true, OnConsole: true}, false, true, ""},
	} {
		ok, reason := c.s.CanSave(c.system)
		if ok != c.ok || reason != c.reason {
			t.Errorf("%s: %v %q, want %v %q", c.name, ok, reason, c.ok, c.reason)
		}
	}
}

// What IOConsoleUsers holds at the login window, nobody logged in since
// the Mac booted (lab Mac, 2026-12-06 20:15:30Z, from a LaunchDaemon):
// one entry, the window server's, uid 88.
func TestParseSessionAtTheLoginWindow(t *testing.T) {
	const loginwindow = `[{"kCGSSessionOnConsoleKey":true,"kCGSSessionGroupIDKey":88,"kSCSecuritySessionID":100003,"kCGSessionLongUserNameKey":"Unknown User","kCGSSessionUserNameKey":"unknown","kCGSSessionUserIDKey":88,"kCGSSessionAuditIDKey":100003,"kCGSessionLoginDoneKey":false,"kCGSSessionIDKey":257,"CGSSessionUniqueSessionUUID":"476E3202-3AE1-422C-9662-E4928FA68065"}]`
	s, err := ParseSession([]byte(loginwindow), 501)
	if err != nil || s.LoggedIn {
		t.Fatalf("%+v %v", s, err)
	}
	if ok, reason := s.CanSave(false); ok || reason != guest.SkipNoLogin {
		t.Fatalf("%v %q", ok, reason)
	}
}
