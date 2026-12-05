package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// DECISIONS I-1738 (ENG-279): after the install, `repose host add` on a
// Mac asks once whether to turn the automatic lock off, says why, and
// changes the setting only on a yes. No Mac here: the setting is read and
// changed through macScreenLockState, macTurnLockOff and
// macOpenLockSettings, which each case answers.

type lockMac struct {
	state     macLock
	terminal  bool
	answer    bool
	offErr    error
	openErr   error
	asked     []string
	turnedOff int
	opened    int
}

func (l *lockMac) install(t *testing.T) {
	t.Helper()
	oldState, oldOff, oldOpen, oldCan, oldAsk := macScreenLockState, macTurnLockOff, macOpenLockSettings, macCanAsk, macAsk
	t.Cleanup(func() {
		macScreenLockState, macTurnLockOff, macOpenLockSettings, macCanAsk, macAsk = oldState, oldOff, oldOpen, oldCan, oldAsk
	})
	macScreenLockState = func(string) macLock { return l.state }
	macTurnLockOff = func() error { l.turnedOff++; return l.offErr }
	macOpenLockSettings = func() error { l.opened++; return l.openErr }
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
		offs, opens   int
		says, saysNot string
	}{
		{name: "yes", lock: lockMac{state: macLockOn, terminal: true, answer: true}, asks: true, offs: 1, says: "This Mac no longer locks by itself.\nNew projects run on mac-mini.\n"},
		{name: "yes, status unknown", lock: lockMac{state: macLockUnknown, terminal: true, answer: true}, asks: true, offs: 1, says: "This Mac no longer locks by itself.\n"},
		{name: "yes, sysadminctl refuses", lock: lockMac{state: macLockOn, terminal: true, answer: true, offErr: errors.New("exit status 1")}, asks: true, offs: 1, opens: 1, says: "The automatic lock is still on. In Lock Screen, now open, set \"Require password after screen saver begins or display is turned off\" to Never.\n"},
		{name: "yes, nothing opens", lock: lockMac{state: macLockOn, terminal: true, answer: true, offErr: errors.New("exit status 1"), openErr: errors.New("open")}, asks: true, offs: 1, opens: 1, says: "System Settings > Lock Screen.\n"},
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
			if l.turnedOff != tc.offs || l.opened != tc.opens {
				t.Fatalf("sysadminctl %d times, Lock Screen opened %d times; want %d and %d", l.turnedOff, l.opened, tc.offs, tc.opens)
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
