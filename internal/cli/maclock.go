package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

// A Mac's automatic lock (DECISIONS I-1738, amending I-1726). VZ cannot
// save or restore a machine's memory while the session is locked, and
// macOS locks a Mac nobody sits at by itself, so `repose host add` asks
// once, after the install, whether to turn that automatic lock off. Yes
// sets "Require password after screen saver begins or display is turned
// off" to Never with `sysadminctl -screenLock off`, which asks for the
// Mac's password itself; a failure opens that setting instead. A lock
// by hand (Ctrl-Cmd-Q) and the password at startup are left as they are.
//
// Every read and change of the setting goes through the three vars
// below, so a test on a box that is not a Mac drives each answer.

// macLock is what the Mac's automatic lock is now.
type macLock int

const (
	macLockUnknown macLock = iota // sysadminctl did not say; asked anyway
	macLockOn                     // locks by itself after the screen saver or display sleep
	macLockOff                    // never locks by itself
	macLockManaged                // a profile sets it; not the user's to change here
)

// macLockQuestion is the question, word for word as I-1738 rules it.
const macLockQuestion = "While this Mac is locked, resting machines can't give their memory back.\nTurn off the automatic lock? You can still lock it yourself. [y/N] "

// macLockNotice is what a Mac with nobody to ask reads instead (no
// terminal): the same fact and where the setting is. Nothing changes.
const macLockNotice = "While this Mac is locked, resting machines can't give their memory back. System Settings > Lock Screen turns the automatic lock off."

// macLockedLine is `repose host ls`'s line for a Mac logged in with its
// screen locked (I-1726).
const macLockedLine = "locked: resting machines keep their memory until you unlock it."

// macLockSettingsURL opens System Settings at Lock Screen.
const macLockSettingsURL = "x-apple.systempreferences:com.apple.Lock-Screen-Settings.extension"

// macScreenLockState reads the automatic lock; tests replace it.
var macScreenLockState = func(user string) macLock {
	// A profile that sets the screen saver's password puts its payload
	// here, for the Mac or for this user; either way the setting is the
	// profile's.
	for _, p := range []string{
		"/Library/Managed Preferences/com.apple.screensaver.plist",
		filepath.Join("/Library/Managed Preferences", user, "com.apple.screensaver.plist"),
	} {
		if _, err := os.Stat(macFS(p)); err == nil {
			return macLockManaged
		}
	}
	// sysadminctl writes its answer to stderr ("screenLock delay is
	// immediate", "screenLock is off").
	out, err := exec.Command("/usr/sbin/sysadminctl", "-screenLock", "status").CombinedOutput()
	if err != nil {
		return macLockUnknown
	}
	return parseScreenLockStatus(string(out))
}

// parseScreenLockStatus reads `sysadminctl -screenLock status`.
func parseScreenLockStatus(out string) macLock {
	s := strings.ToLower(out)
	switch {
	case strings.Contains(s, "screenlock is off"), strings.Contains(s, "screenlock delay is off"):
		return macLockOff
	case strings.Contains(s, "screenlock delay is"):
		return macLockOn
	}
	return macLockUnknown
}

// macTurnLockOff sets the automatic lock to Never. `-password -` makes
// sysadminctl ask for the Mac's password on the terminal, so it reaches
// no argument list; tests replace it.
var macTurnLockOff = func() error {
	cmd := exec.Command("/usr/sbin/sysadminctl", "-screenLock", "off", "-password", "-")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	// sysadminctl has exited 0 on a refusal before; read the setting
	// back rather than trust the exit.
	out, err := exec.Command("/usr/sbin/sysadminctl", "-screenLock", "status").CombinedOutput()
	if err != nil || parseScreenLockStatus(string(out)) != macLockOff {
		// Not read back as off, for whatever reason: the user is told
		// it is still on and shown the setting.
		return errors.New("the setting did not read back as off")
	}
	return nil
}

// macOpenLockSettings opens Lock Screen in System Settings; tests
// replace it.
var macOpenLockSettings = func() error {
	return exec.Command("/usr/bin/open", macLockSettingsURL).Run()
}

// macCanAsk is whether there is somebody at a terminal to ask; tests
// replace it.
var macCanAsk = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// macAsk asks prompt and reads the answer; tests replace it.
var macAsk = func(ctx context.Context, prompt string) (bool, error) {
	return askYesNoFrom(ctx, os.Stdin, os.Stderr, prompt, false)
}

// macAskLock is the question at the end of the install. It never fails
// the add: the host has joined by then, and the lock is a setting the
// user can change at any time.
func macAskLock(ctx context.Context, e *Env, user string) {
	switch macScreenLockState(user) {
	case macLockOff, macLockManaged:
		// Nothing to turn off, or not the user's to turn off here.
		return
	}
	if e.JSON || !macCanAsk() {
		_, _ = fmt.Fprintln(e.ErrOut, macLockNotice)
		return
	}
	yes, err := macAsk(ctx, macLockQuestion)
	if err != nil || !yes {
		return
	}
	if err := macTurnLockOff(); err != nil {
		if oerr := macOpenLockSettings(); oerr != nil {
			_, _ = fmt.Fprintln(e.ErrOut, "The automatic lock is still on. To turn it off, set \"Require password after screen saver begins or display is turned off\" to Never in System Settings > Lock Screen.")
			return
		}
		_, _ = fmt.Fprintln(e.ErrOut, "The automatic lock is still on. In Lock Screen, now open, set \"Require password after screen saver begins or display is turned off\" to Never.")
		return
	}
	_, _ = fmt.Fprintln(e.ErrOut, "This Mac no longer locks by itself.")
}
