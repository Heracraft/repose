//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// DECISIONS I-1738 (ENG-279): after the install, `repose host add` on a
// Mac asks once whether to turn the automatic lock off, says why, and
// changes the setting only on a yes. No Mac here: the session and the
// setting are read and changed through macNobodyLoggedIn,
// macScreenLockState and macTurnLockOff, which each case answers.

type lockMac struct {
	noLogin   bool
	state     macLock
	terminal  bool
	answer    bool
	offErr    error
	asked     []string
	turnedOff int
}

func (l *lockMac) install(t *testing.T) {
	t.Helper()
	oldNoLogin, oldState, oldOff, oldCan, oldAsk := macNobodyLoggedIn, macScreenLockState, macTurnLockOff, macCanAsk, macAsk
	t.Cleanup(func() {
		macNobodyLoggedIn, macScreenLockState, macTurnLockOff, macCanAsk, macAsk = oldNoLogin, oldState, oldOff, oldCan, oldAsk
	})
	macNobodyLoggedIn = func(context.Context) bool { return l.noLogin }
	macScreenLockState = func(string) macLock { return l.state }
	macTurnLockOff = func() error { l.turnedOff++; return l.offErr }
	macCanAsk = func() bool { return l.terminal }
	macAsk = func(_ context.Context, prompt string) (bool, error) {
		l.asked = append(l.asked, prompt)
		return l.answer, nil
	}
}

func TestMacHostAddAsksToTurnTheAutomaticLockOff(t *testing.T) {
	const question = "While this Mac is locked, resting machines can't give their memory back.\nTurn off the automatic lock? You can still lock it yourself. [y/N] "
	for _, tc := range []struct {
		name          string
		lock          lockMac
		asks          bool
		offs          int
		says, saysNot string
	}{
		{name: "yes", lock: lockMac{state: macLockOn, terminal: true, answer: true}, asks: true, offs: 1, says: "This Mac no longer locks by itself.\nNew projects run on mac-mini.\n"},
		{name: "yes, status unknown", lock: lockMac{state: macLockUnknown, terminal: true, answer: true}, asks: true, offs: 1, says: "This Mac no longer locks by itself.\n"},
		// A refusal (a Mac whose user has no password, review-mac
		// 2026-12-06) names the command, which works over ssh.
		{name: "yes, sysadminctl refuses", lock: lockMac{state: macLockOn, terminal: true, answer: true, offErr: errors.New("exit status 1")}, asks: true, offs: 1, says: macLockStillOn + "\n"},
		// Nobody logged in at the Mac (I-2002): there is no session to
		// lock, so no question and no sysadminctl, and one line on what
		// the machines cannot do.
		{name: "nobody logged in", lock: lockMac{noLogin: true, state: macLockOn, terminal: true, answer: true}, says: macNoLoginNotice + "\nNew projects run on mac-mini.\n"},
		{name: "no", lock: lockMac{state: macLockOn, terminal: true, answer: false}, asks: true, says: "joined your account in", saysNot: "lock"},
		{name: "no terminal", lock: lockMac{state: macLockOn}, says: macLockNotice + "\nNew projects run on mac-mini.\n"},
		{name: "a profile sets it", lock: lockMac{state: macLockManaged, terminal: true, answer: true}, saysNot: "lock"},
		{name: "already off", lock: lockMac{state: macLockOff, terminal: true, answer: true}, saysNot: "lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, errOut, _ := newD2Mac(t)
			l := tc.lock
			l.install(t)
			if _, err := addOnD2Mac(t, e); err != nil {
				t.Fatalf("host add: %v\n%s", err, errOut)
			}
			if tc.asks != (len(l.asked) == 1) || len(l.asked) > 1 {
				t.Fatalf("asked %q, want asked once: %v", l.asked, tc.asks)
			}
			if tc.asks && l.asked[0] != question {
				t.Fatalf("asked %q, want %q", l.asked[0], question)
			}
			if l.turnedOff != tc.offs {
				t.Fatalf("sysadminctl %d times, want %d", l.turnedOff, tc.offs)
			}
			said := errOut.String()
			if tc.says != "" && !strings.Contains(said, tc.says) {
				t.Fatalf("stderr does not say %q:\n%s", tc.says, said)
			}
			// Whatever the answer, the add ends with where new projects go.
			if !strings.HasSuffix(said, "New projects run on mac-mini.\n") {
				t.Fatalf("host add does not end with the placement line:\n%s", said)
			}
			if tc.saysNot != "" {
				after := said[strings.Index(said, "joined your account in"):]
				if strings.Contains(strings.ToLower(after), tc.saysNot) {
					t.Fatalf("after the join, stderr mentions %q:\n%s", tc.saysNot, after)
				}
			}
		})
	}
}

func TestParseScreenLockStatus(t *testing.T) {
	for out, want := range map[string]macLock{
		"2026-11-29 19:40:01.123 sysadminctl[812:4410] screenLock is off\n":                macLockOff,
		"2026-11-29 19:40:01.123 sysadminctl[812:4410] screenLock delay is immediate\n":    macLockOn,
		"2026-11-29 19:40:01.123 sysadminctl[812:4410] screenLock delay is 300 seconds\n":  macLockOn,
		"2026-11-29 19:40:01.123 sysadminctl[812:4410] Unrecognized option: -screenLock\n": macLockUnknown,
		"": macLockUnknown,
	} {
		if got := parseScreenLockStatus(out); got != want {
			t.Errorf("parseScreenLockStatus(%q) = %v, want %v", out, got, want)
		}
	}
}

// sysadminctl writes its log with NSLog ("### MKBDeviceSetGracePeriod
// error -8" reached a customer, review-mac 2026-12-06). The filter drops
// those lines and passes everything else, a password prompt with no
// newline at once.
func TestNSLogFilterDropsTheToolsLog(t *testing.T) {
	var out strings.Builder
	f := &nslogFilter{w: &out}
	_, _ = f.Write([]byte("Enter password for ec2-user :"))
	if out.String() != "Enter password for ec2-user :" {
		t.Fatalf("the prompt waited for a newline: %q", out.String())
	}
	_, _ = f.Write([]byte("\n2026-12-06 12:59:07.013 sysadminctl[8656:182554] ### MKBDeviceSetGracePeriod error -8\n2026 was a year\n"))
	_, _ = f.Write([]byte("2026-12-06 12:59:07.0"))
	_, _ = f.Write([]byte("14 sysadminctl[8656:182554] screenLock delay is immediate\nplain\n"))
	if want := "Enter password for ec2-user :\n2026 was a year\nplain\n"; out.String() != want {
		t.Fatalf("filtered %q, want %q", out.String(), want)
	}
}
