package updater

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/layer"
)

const (
	ctlLimit    = 20 * time.Second
	stopLimit   = 15 * time.Second
	healthLimit = 3 * time.Second
	// handoverLimit is longer than the two processes take to give up.
	handoverLimit = 80 * time.Second
)

func (u *Updater) enabled(unit string) bool {
	d, err := filepath.Glob(u.at("/etc/systemd/system/*/" + unit))
	return err == nil && slices.ContainsFunc(d, func(p string) bool {
		k := filepath.Base(filepath.Dir(p))
		return strings.HasSuffix(k, ".wants") || strings.HasSuffix(k, ".requires")
	})
}

// disable removes a unit's enablement and stops it. It removes the links
// itself: systemctl refuses once the unit's file is gone.
func (u *Updater) disable(unit string) {
	d, _ := filepath.Glob(u.at("/etc/systemd/system/*/" + unit))
	for _, p := range d {
		if k := filepath.Base(filepath.Dir(p)); strings.HasSuffix(k, ".wants") || strings.HasSuffix(k, ".requires") {
			_ = os.Remove(p)
		}
	}
	if err := u.Sys.Ctl(ctlLimit, "stop", unit); err != nil {
		u.say("stop_failed", "unit", unit, "err", err)
	}
}

// unknownVersion is what a process runs that is no version's program: one
// that was started by hand, or that became another program.
const unknownVersion = "unknown"

// runs is the version a unit's process was started from: a release, the
// base's name for the base's own program, "" when there is no process.
func (u *Updater) runs(n layer.Unit, pid int) string {
	if pid <= 0 {
		return ""
	}
	exe, err := os.Readlink(filepath.Join(u.Proc, strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	if _, rest, ok := strings.Cut(exe, "/.layer/versions/"); ok {
		v, _, _ := strings.Cut(rest, "/")
		return v
	}
	if p := strings.TrimSuffix(exe, " (deleted)"); p == n.Exe || p == u.lowerPath(n.Exe) {
		bv, _ := u.baseVersion()
		return bv
	}
	return unknownVersion
}

// differs reports whether a unit has to act to go from version a to b.
func (u *Updater) differs(n layer.Unit, a string, b *view) bool {
	if a == b.version {
		return false
	}
	from, err := u.view(a)
	if err != nil {
		return true // a version that is gone: what runs is not known, so it is replaced
	}
	for _, p := range append([]string{n.Exe}, n.Watch...) {
		x, y := from.files[p], b.files[p]
		if !x.Same(y.File) {
			return true
		}
	}
	return false
}

// broken lists the units release w would act on that do not work now, for a
// reason that is not the release's: a drop-in of the user's, a setting sshd
// refuses, a Workspace that hangs on something in the machine.
func (u *Updater) broken(w *view) []string {
	var o []string
	st, err := u.Sys.Show(daemonSocket, daemonUnit)
	if n, ok := w.units[daemonUnit]; ok && err == nil {
		works := st[daemonSocket].Active == "active"
		pid := st[daemonUnit].PID
		if s, err := u.load(); works && (pid != 0 || err == nil && u.differs(n, s.Good, w)) {
			// One that does not run is started: the release will start its own.
			u.startedDaemon = pid == 0
			_, err := u.health()
			works = err == nil
		}
		if !works {
			o = append(o, daemonUnit)
		}
	}
	for _, n := range w.units {
		if len(n.Check) > 0 && u.Sys.Selfcheck(10*time.Second, n.Check...) != nil {
			o = append(o, n.Name)
		}
	}
	if len(o) > 0 {
		u.say("broken_before", "units", o)
	}
	return o
}

// settle makes the units match version w, whose files are in place. It returns
// the units it started, for the watch, and whether the Workspace daemon still
// has to be replaced and says it is busy. A unit that fails ends a release, but
// not a step of the way back, and not a release that found it broken.
func (u *Updater) settle(w *view, s *State, changed []string, back bool) (watch []string, held bool, err error) {
	failed := func(unit string, err error) error {
		if err == nil || !back && !slices.Contains(s.Broken, unit) {
			return err
		}
		u.say("unit_failed", "unit", unit, "err", err)
		return nil
	}
	if back && !u.started || slices.ContainsFunc(changed, func(p string) bool { return strings.Contains(p, "/systemd/") }) {
		if err := u.Sys.Ctl(ctlLimit, "daemon-reload"); err != nil {
			if err := failed("", err); err != nil {
				return nil, false, err
			}
		}
	}
	names := make([]string, 0, len(w.units))
	for n := range w.units {
		names = append(names, n)
	}
	slices.Sort(names)
	// A unit the target's files do not have is stopped, whoever enabled it.
	for _, n := range names {
		if e, ok := w.files["/etc/systemd/system/"+n]; ok && e.absent() {
			u.disable(n)
			delete(w.units, n)
		}
	}
	st, err := u.Sys.Show(names...)
	if err != nil {
		return nil, false, err
	}
	for _, name := range names {
		n, ok := w.units[name]
		if !ok {
			continue
		}
		if n.Enable && slices.Contains(changed, "/etc/systemd/system/"+name) && u.isNew(name) {
			if err := failed(name, u.arrive(name)); err != nil {
				return watch, held, err
			}
			continue
		}
		now := st[name]
		switch n.How {
		case layer.HowReload:
			if err := failed(name, u.reload(n, now, slices.ContainsFunc(n.Watch, func(p string) bool { return slices.Contains(changed, p) }))); err != nil {
				return watch, held, err
			}
		case layer.HowRestart, layer.HowHandover:
			if name != guestdUnit && now.Active != "active" && now.Active != "failed" {
				continue // stopped by its user, or not started yet
			}
			// On the way back it is replaced even when its program is the
			// same: a file it reads may be what hung it.
			if (!back || u.started) && now.Active == "active" && now.PID > 0 && !u.differs(n, u.runs(n, now.PID), w) {
				continue
			}
			if back && now.PID == u.kept && now.Active == "active" && !u.differs(n, u.runs(n, now.PID), w) {
				continue // it never left, and has its callers' open calls
			}
			// Never on the way back: what goes back may be what hangs.
			over := false
			if n.How == layer.HowHandover && !back {
				if over, err = u.handOver(n, now.PID, w); err != nil {
					if err := failed(name, err); err != nil {
						return watch, held, err
					}
					continue
				}
			}
			if !over {
				if err := failed(name, u.restart(name)); err != nil {
					return watch, held, err
				}
			}
			watch = append(watch, name)
		case layer.HowDaemon:
			got, h, err := u.daemon(n, w, s, back, false)
			if err := failed(name, err); err != nil {
				return watch, held, err
			}
			if got {
				watch = append(watch, name)
			}
			held = held || h
		}
	}
	return watch, held, nil
}

// handOver has a unit's process pass its work to version w's, and reports
// whether that runs now. A process from before handovers cannot, and is
// restarted. One that can and still runs afterwards has tried version w's
// program and found that it does not run: a restart onto that would leave the
// machine with none.
func (u *Updater) handOver(n layer.Unit, pid int, w *view) (bool, error) {
	if !u.Sys.CanHandOver() {
		u.say("no_handover", "unit", n.Name)
		return false, nil
	}
	reload := u.Sys.Ctl(handoverLimit, "reload", n.Name)
	st, err := u.Sys.Show(n.Name)
	if err != nil {
		return false, nil
	}
	s := st[n.Name]
	if reload != nil && s.PID == pid && s.Active == "active" {
		u.say("handover_refused", "unit", n.Name)
		u.kept = pid
		return false, fmt.Errorf("%s: the new program does not run: %w", n.Name, reload)
	}
	return reload == nil && s.PID > 0 && s.PID != pid && !u.differs(n, u.runs(n, s.PID), w), nil
}

// reload makes a unit read its changed files. One that is enabled and dead is
// started, whatever changed: a release may have ended it, and a reload of a
// dead unit does nothing.
func (u *Updater) reload(n layer.Unit, s UnitState, changed bool) error {
	dead := s.Active != "active" && s.Active != "reloading" && u.enabled(n.Name)
	if !dead && (!changed || s.Active != "active") {
		return nil
	}
	if len(n.Check) > 0 {
		if err := u.Sys.Selfcheck(10*time.Second, n.Check...); err != nil {
			return err
		}
	}
	if dead {
		u.say("started_dead_unit", "unit", n.Name)
		return u.restart(n.Name)
	}
	return u.Sys.Ctl(ctlLimit, "reload", n.Name)
}

// arrive enables a unit the machine has not had, and starts it when a target
// that wants it runs now, as systemd would have. One that only a shutdown wants
// waits for the shutdown.
func (u *Updater) arrive(unit string) error {
	if err := u.Sys.Ctl(ctlLimit, "enable", unit); err != nil {
		return err
	}
	links, _ := filepath.Glob(u.at("/etc/systemd/system/*.*/" + unit)) // X.target.wants, X.target.requires
	var by []string
	for _, l := range links {
		d := filepath.Base(filepath.Dir(l))
		by = append(by, strings.TrimSuffix(d, filepath.Ext(d)))
	}
	st, err := u.Sys.Show(by...)
	if err != nil {
		return err
	}
	for _, t := range st {
		if t.Active == "active" {
			return u.Sys.Ctl(ctlLimit, "start", unit)
		}
	}
	return nil
}

// isNew: no version before this release had the unit, so nobody can have
// disabled it. What a user disabled stays disabled.
func (u *Updater) isNew(unit string) bool {
	s, err := u.load()
	if err != nil {
		return false
	}
	w, err := u.view(s.Good)
	return err == nil && w.files["/etc/systemd/system/"+unit].absent()
}

// restart replaces a unit's process whatever state it is in. A process
// that does not stop is killed: a hung release must not hold its own end.
func (u *Updater) restart(name string) error {
	_ = u.Sys.Ctl(ctlLimit, "reset-failed", name) // fails when there is nothing to reset
	err := u.Sys.Ctl(stopLimit, "restart", name)
	if err == nil {
		return nil
	}
	u.say("restart_again", "unit", name, "err", err)
	_ = u.Sys.Ctl(ctlLimit, "kill", "-s", "KILL", name)
	_ = u.Sys.Ctl(ctlLimit, "reset-failed", name)
	return u.Sys.Ctl(ctlLimit, "restart", name)
}

// daemon replaces the Workspace daemon with version w's when nothing is
// lost by it, and reports whether there is one to watch or it still has to. On
// the way back, and where Workspace did not work before, nobody waits for it.
func (u *Updater) daemon(n layer.Unit, w *view, s *State, back, force bool) (replaced, held bool, err error) {
	judged := !back && !slices.Contains(s.Broken, n.Name)
	st, err := u.Sys.Show(n.Name)
	if err != nil {
		return false, false, err
	}
	pid := st[n.Name].PID
	runs := u.runs(n, pid)
	ends := !w.holder && len(u.Sys.AgentPIDs()) > 0
	if pid == 0 && !ends {
		// Not running: its socket starts it from the files in place. A step
		// before may have left the socket stopped or failed. One that was
		// closed before the release stays closed.
		if slices.Contains(s.Broken, n.Name) {
			return false, false, nil
		}
		_ = u.Sys.Ctl(ctlLimit, "reset-failed", daemonUnit, daemonSocket)
		if err := u.Sys.Ctl(ctlLimit, "start", daemonSocket); err != nil {
			return false, false, err
		}
		if !judged || !u.differs(n, s.Good, w) {
			return false, false, nil
		}
		// A new daemon is started once, or a broken one would count as
		// good on every machine where nobody has Workspace open.
		u.startedDaemon = true
		return true, false, u.waitHealth(w)
	}
	if !ends && !u.differs(n, runs, w) {
		if !back {
			return false, false, nil
		}
		if _, err := u.Sys.Health(healthLimit); err == nil {
			return false, false, nil
		}
	}
	if !force {
		if why := u.busy(ends); why != "" {
			u.say("daemon_waits", "why", why)
			return false, true, nil
		}
	}
	if ends {
		err = u.endAgents()
	} else {
		err = u.replaceDaemon(pid)
	}
	if err != nil || !judged {
		return false, errors.Is(err, errBusy), ignore(err, errBusy)
	}
	return true, false, u.waitHealth(w)
}

func ignore(err, what error) error {
	if errors.Is(err, what) {
		return nil
	}
	return err
}

// busy says why a restart of the daemon would lose work now, "" when it
// would not. A daemon that does not answer three times over is hung, and
// there is nothing in it to wait for.
func (u *Updater) busy(ends bool) string {
	h, err := u.health()
	switch {
	case err != nil:
		return ""
	case h.Handover && !ends:
		return h.BlockedBy
	case h.Working():
		return fmt.Sprintf("turns=%d terminals=%d browsers=%d logins=%d", h.ActiveTurns, h.PTYSessions, h.BrowserSessions, h.AgentLogins)
	}
	return ""
}

// health asks the daemon three times over.
func (u *Updater) health() (h Health, err error) {
	for i := range 3 {
		if h, err = u.Sys.Health(healthLimit); err == nil {
			break
		}
		if i < 2 {
			time.Sleep(4 * u.Tick)
		}
	}
	return h, err
}

var errBusy = errors.New("the daemon took work meanwhile")

// replaceDaemon ends the running daemon. One that takes the drain signal
// decides itself whether it is idle, so a turn that starts between our
// question and the restart is not cut (DECISIONS I-2096).
func (u *Updater) replaceDaemon(pid int) error {
	h, err := u.Sys.Health(healthLimit)
	if err == nil && !h.Handover && h.DrainSignal && pid > 0 {
		if err := u.Sys.Signal(pid, syscall.SIGUSR1); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		for range 60 {
			time.Sleep(u.Tick)
			st, err := u.Sys.Show(daemonUnit)
			if err == nil && st[daemonUnit].PID != pid {
				return nil
			}
		}
		if h, err := u.Sys.Health(healthLimit); err == nil && !h.Draining && h.Working() {
			return errBusy
		}
	}
	return u.restart(daemonUnit)
}

// waitHealth asks the daemon until it answers from version w.
func (u *Updater) waitHealth(w *view) error {
	var err error
	for i := range 6 {
		if i > 0 {
			time.Sleep(4 * u.Tick)
		}
		if _, err = u.Sys.Health(healthLimit); err != nil {
			continue
		}
		var st map[string]UnitState
		if st, err = u.Sys.Show(daemonUnit); err != nil {
			continue
		}
		if n, ok := w.units[daemonUnit]; ok {
			if v := u.runs(n, st[daemonUnit].PID); u.differs(n, v, w) {
				err = fmt.Errorf("the daemon runs from %s", v)
				continue
			}
		}
		return nil
	}
	return fmt.Errorf("workspace: %w", err)
}

// endAgents takes a machine back past the holder: version w's daemon would
// start a second agent on a session whose first one works on unseen. The
// order is what keeps that from happening. The socket closes first, so no
// request starts a daemon; the daemon stops next, since one that runs
// answers the death of an agent by starting it again; then the agents go,
// and only when none is left does the socket open.
func (u *Updater) endAgents() error {
	if err := u.Sys.Ctl(ctlLimit, "stop", daemonSocket, daemonUnit); err != nil {
		u.say("stop_failed", "unit", daemonUnit, "err", err)
		_ = u.Sys.Ctl(ctlLimit, "kill", "-s", "KILL", daemonUnit)
		_ = u.Sys.Ctl(ctlLimit, "stop", daemonSocket, daemonUnit)
	}
	for _, pid := range u.Sys.StrayPIDs() {
		_ = u.Sys.Signal(pid, syscall.SIGKILL)
	}
	n := len(u.Sys.AgentPIDs())
	if err := u.Sys.StopAgents(stopLimit); err != nil {
		u.say("stop_failed", "unit", agentsSlice, "err", err)
	}
	left := u.Sys.AgentPIDs()
	for range 40 {
		if len(left) == 0 {
			break
		}
		for _, pid := range left {
			_ = u.Sys.Signal(pid, syscall.SIGKILL)
		}
		time.Sleep(u.Tick)
		left = u.Sys.AgentPIDs()
	}
	u.say("agents_ended", "processes", n, "left", len(left))
	if len(left) == 0 {
		// Version w's daemon goes on with the threads and reads none of this. A
		// later holder's daemon must not find it and take it for new.
		for _, p := range []string{"hold", "aside", "starting", "notices", "carried.json", "allowed.json", "modes.json", "reading.json", "crash.txt", "crash.txt.last"} {
			_ = os.RemoveAll(filepath.Join(u.at(daemonRunDir), p))
		}
	}
	_ = u.Sys.Ctl(ctlLimit, "reset-failed", daemonUnit)
	if err := u.Sys.Ctl(ctlLimit, "start", daemonSocket); err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("%d agent processes do not end", len(left))
	}
	return nil
}
