//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/term"

	"github.com/heracraft/repose/internal/hostd/vzpark"
)

// A Mac's automatic lock (DECISIONS I-1738, amending I-1726). VZ cannot
// save or restore a machine's memory while the session is locked, and
// macOS locks a Mac nobody sits at by itself, so `repose host add` asks
// once, after the install, whether to turn that automatic lock off. Yes
// sets "Require password after screen saver begins or display is turned
// off" to Never with `sysadminctl -screenLock off`, which asks for the
// Mac's password itself. A lock by hand (Ctrl-Cmd-Q) and the password at
// startup are left as they are.
//
// With nobody logged in at the Mac (a Mac mini reached over ssh) there is
// no session to lock: the question is not asked, and one line says what
// a Mac with nobody logged in keeps and loses (DECISIONS I-2002). A
// failure names the command that turns the lock off later, since a Mac
// with no screen has no System Settings window to point at, and
// sysadminctl's own log lines never reach the user (review-mac,
// 2026-12-06: "### MKBDeviceSetGracePeriod error -8").
//
// Every read and change of the setting goes through the vars below, so a
// test on a box that is not a Mac drives each answer.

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
// terminal): the same fact and the command that changes the setting.
// Nothing changes.
const macLockNotice = "While this Mac is locked, resting machines can't give their memory back. " + macLockOffCommand + " turns the automatic lock off."

// macLockOffCommand turns the automatic lock off from a terminal on the
// Mac, over ssh too; sysadminctl asks for the user's password.
const macLockOffCommand = "`sysadminctl -screenLock off -password -`"

// macLockStillOn is what a failed turn-off reads.
const macLockStillOn = "The automatic lock is still on. To turn it off, run " + macLockOffCommand + " on this Mac, or set \"Require password after screen saver begins or display is turned off\" to Never in System Settings > Lock Screen."

// macNoLoginNotice is `repose host add`'s last word on a Mac nobody is
// logged in to (DECISIONS I-2002): the machines run, and what they cannot
// do until someone logs in.
const macNoLoginNotice = "You aren't logged in at this Mac's screen, so you can't save its machines' memory: idle machines keep holding theirs, and a restart loses it. https://repose.run/docs/own-hardware#when-nobody-is-logged-in"

// macLockedLine is `repose host ls`'s line for a Mac logged in with its
// screen locked (I-1726).
const macLockedLine = "locked: resting machines keep their memory until you unlock it."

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
// no argument list; its NSLog lines are dropped (nslogFilter). Tests
// replace it.
var macTurnLockOff = func() error {
	cmd := exec.Command("/usr/sbin/sysadminctl", "-screenLock", "off", "-password", "-")
	cmd.Stdin = os.Stdin
	cmd.Stdout = &nslogFilter{w: os.Stderr}
	cmd.Stderr = &nslogFilter{w: os.Stderr}
	if err := cmd.Run(); err != nil {
		return err
	}
	// sysadminctl has exited 0 on a refusal before; read the setting
	// back rather than trust the exit.
	out, err := exec.Command("/usr/sbin/sysadminctl", "-screenLock", "status").CombinedOutput()
	if err != nil || parseScreenLockStatus(string(out)) != macLockOff {
		// Not read back as off, for whatever reason: the user is told
		// it is still on and how to turn it off.
		return errors.New("the setting did not read back as off")
	}
	return nil
}

// nslogFilter passes a command's output through to w but for the lines
// macOS's NSLog writes ("2026-12-06 12:59:07.013 sysadminctl[8656:182554]
// ..."), which are the tool's log, not a word to the user. Anything else,
// a password prompt with no newline included, goes through at once.
type nslogFilter struct {
	w    io.Writer
	line []byte // the start of a line, held while it may be NSLog's
	pass bool   // the current line is not NSLog's: written as it comes
}

func (f *nslogFilter) Write(p []byte) (int, error) {
	for _, c := range p {
		if f.pass {
			if _, err := f.w.Write([]byte{c}); err != nil {
				return 0, err
			}
			f.pass = c != '\n'
			continue
		}
		if c == '\n' {
			if !nslogLine.Match(f.line) {
				if _, err := f.w.Write(append(f.line, c)); err != nil {
					return 0, err
				}
			}
			f.line = f.line[:0]
			continue
		}
		f.line = append(f.line, c)
		if nslogStart.Match(f.line) {
			// Still possibly NSLog's date and time: held to the line's end.
			continue
		}
		if _, err := f.w.Write(f.line); err != nil {
			return 0, err
		}
		f.line, f.pass = f.line[:0], true
	}
	return len(p), nil
}

var (
	// nslogStart is what a line NSLog writes can begin with: a prefix of
	// "YYYY-MM-DD", or that and a space and anything after it.
	nslogStart = regexp.MustCompile(`^(\d{0,4}|\d{4}-\d{0,2}|\d{4}-\d{2}-\d{0,2}|\d{4}-\d{2}-\d{2} .*)$`)
	// nslogLine is a whole NSLog line: date, time, process[pid:thread].
	nslogLine = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d+ [^\[\s]+\[\d+:[0-9a-fx]+\] `)
)

// macNobodyLoggedIn reports whether nobody is logged in at this Mac as
// the user running the CLI (IOConsoleUsers, as hostd reads it): then no
// machine can save its memory (DECISIONS I-2000). An answer it cannot
// read is false, which keeps the questions asked of a logged-in Mac.
// Tests replace it.
var macNobodyLoggedIn = func(context.Context) bool {
	out, err := macExec("/bin/sh", "-c", vzpark.SessionCommand)
	if err != nil {
		return false
	}
	s, err := vzpark.ParseSession(out, os.Getuid())
	return err == nil && !s.LoggedIn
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
	if macNobodyLoggedIn(ctx) {
		// No session, so nothing to lock or to turn off (I-2002).
		_, _ = fmt.Fprintln(e.ErrOut, macNoLoginNotice)
		return
	}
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
		_, _ = fmt.Fprintln(e.ErrOut, macLockStillOn)
		return
	}
	_, _ = fmt.Fprintln(e.ErrOut, "This Mac no longer locks by itself.")
}
