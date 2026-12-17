//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/hostd/control"
)

// hostdControlSock is where hostd on a Mac listens (design 2, DECISIONS
// I-1666, I-1684: `repose host add` puts it there and gives the socket to
// the Mac's user); a var so a test can point it elsewhere.
var hostdControlSock = func() string { return macFS(macHostPaths.ControlSock()) }

// onMac is whether this binary runs on macOS; a var for tests.
var onMac = func() bool { return runtime.GOOS == "darwin" }

// macRestart restarts the Mac as the Apple menu does; a var for tests.
var macRestart = func(ctx context.Context) error {
	return exec.CommandContext(ctx, "/usr/bin/osascript", "-e", `tell application "System Events" to restart`).Run()
}

// HostRestartCmd is `repose host restart` (proposal item 7b): park every
// machine through hostd, then restart the Mac. hostd restores the parked
// machines at the next login. A machine that could not be parked stops
// the restart (the parked ones are unparked) unless force.
func HostRestartCmd(ctx context.Context, e *Env, force bool) error {
	if !onMac() {
		return exitf(ExitUsage, "repose host restart runs on the Mac it restarts.")
	}
	sock := hostdControlSock()
	if _, err := os.Stat(sock); err != nil {
		return exitf(ExitGeneric, "No repose host that can park its machines runs on this Mac (%s is missing).", sock)
	}
	// Through the api when it answers, as the dashboard's Restart does, so
	// `repose ls`, `repose status` and the dashboard say the machines are
	// parked while the Mac restarts (I-1690's amendment); the control
	// socket alone left the api to call them broken (review pass 2, P2-1).
	if done, err := hostRestartViaAPI(ctx, e, force); done {
		return err
	}
	c := control.NewClient(sock)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	t0 := time.Now()
	res, err := c.Park(pctx, control.ParkOperatorReason)
	if err != nil {
		return exitf(ExitGeneric, "The machines were not parked: %v. Nothing restarted.", err)
	}
	// lost are the machines whose VM stopped during the save: their
	// memory is gone already. fresh are the ones a restart would start
	// fresh, which still hold theirs now (ENG-396).
	parked, lost, fresh, locked, noLogin := 0, []string{}, []string{}, 0, 0
	for _, r := range res {
		switch {
		case r.Outcome == "parked", r.Outcome == "skipped" && r.Reason == control.ParkSkippedParked:
			parked++
		case r.Outcome == "skipped" && r.Reason == control.ParkSkippedStopped:
		default:
			switch r.Reason {
			case control.ParkSkippedLocked:
				locked++
			case control.ParkSkippedNoLogin:
				noLogin++
			}
			name := r.Project
			if name == "" {
				name = r.GuestID
			}
			if r.Reason == control.ParkVMEnded {
				lost = append(lost, name)
			} else {
				fresh = append(fresh, name)
			}
		}
	}
	if noLogin > 0 && noLogin == len(fresh) && len(lost) == 0 && parked == 0 && !force {
		// With nobody logged in no save is possible (I-2000): there is
		// nothing to unlock, so the way on is a restart without memory.
		return exitf(ExitGeneric, "%s", macNoLoginRestartRefusal)
	}
	if locked > 0 && locked == len(fresh) && len(lost) == 0 && parked == 0 && !force {
		// Nothing was saved, so nothing needs to run again: a save on a
		// locked Mac fails and can end the machine (I-1682).
		return exitf(ExitGeneric, "This Mac's screen is locked, and a locked Mac cannot save a machine's memory. Nothing restarted; unlock it and run `repose host restart` again.")
	}
	if len(lost)+len(fresh) > 0 && !force {
		what := notSavedSentence(lost, fresh)
		back, err := c.Unpark(pctx)
		if err != nil {
			return exitf(ExitGeneric, "%sNothing restarted, and the saved machines did not run again: %v.", what, err)
		}
		restored := 0
		for _, r := range back {
			if r.OK {
				restored++
			}
		}
		if restored < parked {
			// A Mac restores a parked machine only in an unlocked session,
			// so with nobody logged in, only after someone logs in.
			when := "once this Mac's screen is unlocked"
			for _, r := range res {
				if r.Reason == "nobody is logged in at this Mac" { // guest.SkipNoLogin
					when = "once someone logs in at this Mac"
				}
			}
			return exitf(ExitGeneric, "%sNothing restarted; the saved machines run again %s. --force restarts anyway.", what, when)
		}
		return exitf(ExitGeneric, "%sNothing restarted; --force restarts anyway.", what)
	}
	if e.JSON {
		// Every machine's park, before the Mac goes down (review-cli).
		if len(res) == 0 {
			_, _ = fmt.Fprintln(e.Out, "[]")
		} else if err := writeJSONOut(e.Out, res); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(e.ErrOut, "Parked %d machines in %.1fs; restarting this Mac.\n", parked, time.Since(t0).Seconds())
	if w := startFreshLine(append(lost, fresh...)); w != "" {
		_, _ = fmt.Fprintln(e.ErrOut, w)
	}
	if err := macRestart(ctx); err != nil {
		return exitf(ExitGeneric, "The machines are parked, but the Mac did not restart: %v. Restart it from the Apple menu; they come back at your login.", err)
	}
	return nil
}

// hostRestartViaAPI restarts this Mac through the api's host_restart op,
// which has hostd park every machine and restart the Mac. done is false
// when the api cannot be used (no login, no network, an api from before
// I-1690, or a Mac the account does not list), and the caller restarts
// through the control socket instead.
func hostRestartViaAPI(ctx context.Context, e *Env, force bool) (done bool, err error) {
	rec := macRecord()
	if e == nil || e.Client == nil || rec == nil || rec.Host == "" {
		return false, nil
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return false, nil
	}
	var id string
	for _, h := range hosts {
		if h.Name == rec.Host && h.State != "retired" {
			id = h.ID
		}
	}
	if id == "" {
		return false, nil
	}
	t0 := time.Now()
	var started struct {
		OpID string `json:"op_id"`
	}
	if err := e.Client.post(ctx, "/hosts/"+url.PathEscape(id)+"/restart", map[string]any{"force": force}, &started); err != nil || started.OpID == "" {
		return false, nil
	}
	deadline := time.Now().Add(10 * time.Minute)
	for {
		var op Op
		if err := e.Client.get(ctx, "/hosts/"+url.PathEscape(id)+"/ops/"+url.PathEscape(started.OpID), &op); err != nil {
			return true, exitf(ExitGeneric, "The restart of %s was asked for, and its answer could not be read: %v.", rec.Host, err)
		}
		switch op.State {
		case "done":
			// --json printed nothing on this path, the one a signed-in
			// Mac takes (review 2026-12-06, I-2040): the api's park
			// result, before the Mac goes down.
			if e.JSON {
				if err := writeJSONOut(e.Out, op.Result); err != nil {
					return true, err
				}
			}
			parked := detailInt(op.Result["parked"])
			_, _ = fmt.Fprintf(e.ErrOut, "Parked %d machines in %.1fs; restarting this Mac.\n", parked, time.Since(t0).Seconds())
			// A forced restart goes on without the machines it could not
			// save; they start fresh, and the user reads which (ENG-396).
			if w := startFreshLine(detailStrings(op.Result["not_parked"])); w != "" {
				_, _ = fmt.Fprintln(e.ErrOut, w)
			}
			return true, nil
		case "error":
			if allReasons(op.Result["not_parked_reasons"], control.ParkSkippedNoLogin) {
				// The api's sentence is the dashboard's, which offers
				// Restart anyway; here the way on is --force.
				return true, exitf(ExitGeneric, "%s", macNoLoginRestartRefusal)
			}
			msg := strings.TrimSuffix(strings.TrimSpace(op.Error.Message), ".")
			if msg == "" {
				msg = "the machines were not parked"
			}
			return true, exitf(ExitGeneric, "%s.", capitalFirst(msg))
		}
		if time.Now().After(deadline) {
			return true, exitf(ExitGeneric, "%s has not answered the restart after 10 minutes. Nothing more is asked of it.", rec.Host)
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// notSavedSentence says, ahead of "Nothing restarted", which machines a
// restart could not save: the ones whose VM stopped during the save have
// lost their memory already, and the rest would start fresh. Said apart,
// because "could not be parked" for both told a user a machine whose VM
// had stopped was paused (review-mac 2026-12-06, ENG-396). It ends with a
// space, or is "" for none.
func notSavedSentence(lost, fresh []string) string {
	var b strings.Builder
	if len(lost) == 1 {
		fmt.Fprintf(&b, "You lost what %s held in memory: it stopped during the save, and it starts again fresh. ", lost[0])
	} else if len(lost) > 1 {
		fmt.Fprintf(&b, "You lost what %s held in memory: they stopped during the save, and they start again fresh. ", joinNames(lost))
	}
	if len(fresh) == 1 {
		fmt.Fprintf(&b, "A restart would start %s fresh, because repose could not save its memory. ", fresh[0])
	} else if len(fresh) > 1 {
		fmt.Fprintf(&b, "A restart would start %s fresh, because repose could not save their memory. ", joinNames(fresh))
	}
	return b.String()
}

// startFreshLine names the machines a forced restart goes on without, ""
// for none.
func startFreshLine(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0] + " starts fresh: repose did not save its memory."
	}
	return joinNames(names) + " start fresh: repose did not save their memory."
}

// macNoLoginRestartRefusal is `repose host restart` without --force on a
// Mac nobody is logged in to (DECISIONS I-2000).
const macNoLoginRestartRefusal = "You aren't logged in at this Mac's screen, so you can't keep its machines' memory through a restart. Nothing restarted. To restart anyway, run `repose host restart --force`; the machines start fresh."

// allReasons reports whether v, an op result's not_parked_reasons, is a
// non-empty list of only want.
func allReasons(v any, want string) bool {
	rs, ok := v.([]any)
	if !ok || len(rs) == 0 {
		return false
	}
	for _, r := range rs {
		if s, _ := r.(string); s != want {
			return false
		}
	}
	return true
}
