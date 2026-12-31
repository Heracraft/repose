package updater

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/heracraft/repose/internal/layer"
)

// Install puts this updater into a machine that has none, or whose root
// was made anew from another base image. Nothing of the machine's own
// changes: the first release does that, with a way back to here.
func (u *Updater) Install() error {
	bv, ok := u.baseVersion()
	if !ok {
		return errors.New("this machine has no base image version")
	}
	for _, d := range []string{u.RW, u.Run, filepath.Join(u.RW, "versions"), filepath.Join(u.RW, "blobs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if !u.takeLock(false) {
		return errors.New("an updater is at work")
	}
	_, serr := u.load()
	_, uerr := os.Stat(u.at(unitDir + "repose-layer.socket"))
	if serr == nil && uerr == nil {
		// It is all here, and the host cannot reach it: somebody stopped the
		// port, or it failed.
		_ = u.Sys.Ctl(ctlLimit, "reset-failed", "repose-layer.socket")
		return errors.Join(u.portTo(u.bootPath()), u.Sys.Ctl(ctlLimit, append([]string{"enable"}, ownEnabled...)...), u.Sys.Ctl(ctlLimit, "start", "repose-layer.socket"))
	}
	// A root that was made anew has neither our units nor our links, and the
	// record on the volume is about the old one.
	l, _ := os.Readlink(u.at("/usr/local/bin/guestd"))
	fresh := serr != nil || !strings.HasPrefix(l, u.Store+"/")
	if free := u.Free(); free < margin {
		return refuse(layer.ReasonNoSpace, "have %d MB", free>>20)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := copyFile(self, u.bootPath(), 0o755); err != nil {
		return err
	}
	if fresh {
		if err := os.RemoveAll(u.vdir(bv)); err != nil {
			return err
		}
		if err := os.MkdirAll(u.vdir(bv), 0o755); err != nil {
			return err
		}
		m := layer.Manifest{Format: layer.Format, Version: bv, Arch: u.Arch}
		if err := writeJSON(filepath.Join(u.vdir(bv), "manifest.json"), m); err != nil {
			return err
		}
		_ = os.Remove(u.jobPath())
		if err := errors.Join(u.makeSlots(State{Good: bv}), u.flip(bv)); err != nil {
			return err
		}
	}
	u.fillBallast()
	u.protect()
	if err := u.portTo(u.bootPath()); err != nil {
		return err
	}
	// The start unit is not started: what it does is done above.
	if err := u.Sys.Ctl(ctlLimit, append([]string{"enable"}, ownEnabled...)...); err != nil {
		return err
	}
	if err := u.Sys.Ctl(ctlLimit, "start", "repose-layer.socket"); err != nil {
		return err
	}
	u.say("installed", "base", bv, "fresh", fresh)
	return nil
}

// protect mounts the store read-only where programs see it, so an editor
// that writes through one of our links cannot change a version.
func (u *Updater) protect() {
	b, err := os.ReadFile(filepath.Join(u.Proc, "self/mountinfo"))
	if err != nil || strings.Contains(string(b), " "+u.Store+" ro") {
		return
	}
	err = syscall.Mount(u.Store, u.Store, "", syscall.MS_BIND, "")
	if err == nil {
		err = syscall.Mount("", u.Store, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, "")
	}
	if err != nil {
		u.say("not_protected", "err", err)
	}
}

// Start runs before any daemon at each start of the machine. It puts whole
// files in place, whatever a crash left; the judge asks for the host's word
// later.
func (u *Updater) Start() error {
	s, err := u.load()
	if err != nil {
		return ignore(err, errNoState)
	}
	if !u.takeLock(false) {
		return nil // a judge is at work, so this is not a start
	}
	if err := os.MkdirAll(u.Run, 0o755); err != nil {
		return err
	}
	u.protect()
	want := s.Good
	switch s.Phase {
	case layer.PhaseTrying:
		s.Phase, s.From, s.Reason, s.Failed = layer.PhaseBack, s.To, layer.ReasonInterrupted, []string{s.To}
		s.Starts = 0
	case layer.PhaseDaemon:
		want = s.To
	}
	if s.Phase == layer.PhaseBack {
		want = u.steps(&s)[0]
	}
	if s.Starts++; s.Starts >= startsMax {
		// This many starts in a row ended before the judge could look, on a
		// way back as well as on a version that was good.
		below := State{Good: s.Good, Previous: s.Previous, Failed: append(slices.Clone(s.Failed), want)}
		if s.Phase != layer.PhaseBack {
			below.Failed = []string{want}
		}
		if steps := u.steps(&below); len(steps) > 0 {
			u.say("starts_failed", "on", want, "starts", s.Starts)
			if s.Phase != layer.PhaseBack {
				s.Phase, s.From, s.Reason, s.Attempt = layer.PhaseBack, want, layer.ReasonAtStart, ""
			}
			s.Failed, s.Starts, want = below.Failed, 0, steps[0]
		}
	}
	if s.Phase == layer.PhaseBack {
		s.To = want
	}
	if err := u.save(&s); err != nil {
		u.say("state", "err", err)
	}
	w, err := u.view(want)
	if err != nil {
		return err
	}
	paths, err := u.place(w, true)
	if err != nil {
		u.say("start_place", "err", err)
	}
	// Before the first process of ours: all that runs in this start began
	// with this version.
	if err := os.WriteFile(u.run("flips"), fmt.Appendf(nil, "0 %s\n", want), 0o644); err != nil {
		u.say("flips", "err", err)
	}
	if s.Phase == layer.PhaseBack {
		if err := u.withRoom(func() error { return u.portTo(u.bootPath()) }); err != nil {
			u.say("port", "err", err)
		}
	}
	u.PruneAgentsForBase()
	u.say("started", "on", want, "phase", s.Phase, "paths", len(paths))
	if slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "/systemd/") }) {
		return u.Sys.Ctl(ctlLimit, "daemon-reload")
	}
	return nil
}

// Probe's exit codes: which part of the version in place does not work.
const (
	ProbeGuestd    = 10
	ProbeWorkspace = 11
)

// Probe says whether what runs is what is in place. The host runs it through
// guestd, so an answer also says that guestd takes commands. Workspace is
// looked at while a release goes in, and only if it worked before: a step back
// and a start of the machine need guestd alone.
func (u *Updater) Probe() int {
	w, err := u.view(u.current())
	if err != nil {
		return ProbeGuestd
	}
	st, err := u.Sys.Show(guestdUnit, daemonUnit, daemonSocket)
	if err != nil {
		return ProbeGuestd
	}
	if n, ok := w.units[guestdUnit]; ok && u.differs(n, u.runs(n, st[guestdUnit].PID), w) {
		return ProbeGuestd
	}
	s, err := u.load()
	if err != nil {
		return ProbeGuestd
	}
	goesIn := s.Phase == layer.PhaseTrying || s.Phase == layer.PhaseDaemon && s.To != s.Good
	if goesIn && !slices.Contains(s.Broken, daemonUnit) {
		if st[daemonSocket].Active != "active" {
			return ProbeWorkspace
		}
		if st[daemonUnit].PID != 0 || st[daemonUnit].Active == "failed" {
			if _, err := u.Sys.Health(healthLimit); err != nil {
				return ProbeWorkspace
			}
		}
	}
	return 0
}

// Selfcheck is what a judge asks of the updater in a new release.
func (u *Updater) Selfcheck() error {
	if len(OwnUnits()) < len(ownEnabled) {
		return errors.New("units are missing")
	}
	if _, err := layer.Verify([]byte("{}"), "", u.Keys); !errors.Is(err, layer.ErrSignature) {
		return fmt.Errorf("keys: %w", err)
	}
	_, err := u.load()
	return err
}
