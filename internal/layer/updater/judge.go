package updater

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/machost"
)

const (
	defaultWindowS = 60
	maxWindowS     = 300
	// backWindowS is the wait on a step of the way back and at a start.
	// Two steps fit into the 60 s a host gives a start.
	backWindowS = 20
	// quietS is how old the host's last doubt may be when a window ends
	// without its word. An older one, or none, means that the host was away,
	// which says nothing about what runs.
	quietS   = 15
	jobTries = 3
)

// job is what the port hands to the judge, on the disk until the state
// record has taken it over.
type job struct {
	Op          string `json:"op"` // apply or back
	Attempt     string `json:"attempt"`
	Version     string `json:"version,omitempty"`
	Pack        string `json:"pack,omitempty"`
	Reason      string `json:"reason,omitempty"`
	WindowS     int    `json:"window_s,omitempty"`
	ForceAfterS int    `json:"force_after_s,omitempty"`
	Tries       int    `json:"tries,omitempty"`
}

func (u *Updater) jobPath() string        { return filepath.Join(u.RW, "job.json") }
func (u *Updater) run(name string) string { return filepath.Join(u.Run, name) }

func (u *Updater) takeLock(wait bool) bool {
	if u.lock != nil {
		return true
	}
	f, err := os.OpenFile(filepath.Join(u.RW, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		return false
	}
	u.lock = f
	return true
}

// Judge is the one process that changes the machine. It runs from the
// updater that proved itself last, ends when there is nothing to do, and is
// started again by systemd when it dies. What it finds on the disk says
// what it does.
func (u *Updater) Judge() error {
	if err := os.MkdirAll(u.Run, 0o755); err != nil {
		return err
	}
	if !u.takeLock(true) {
		return errors.New("no lock")
	}
	s, err := u.load()
	if err != nil {
		return err
	}
	starting := false
	if _, err := os.Stat(u.run("started")); err != nil {
		starting = true
		if err := os.WriteFile(u.run("started"), nil, 0o644); err != nil {
			return err
		}
	}
	u.started = starting
	switch s.Phase {
	case layer.PhaseTrying:
		var j job
		if readJSON(u.jobPath(), &j) && j.Attempt == s.Attempt {
			u.dropJob(j) // the record had taken it over
		}
		// A judge died in its watch, or the machine did and the start's
		// step has not run. Which half of the switch happened is not
		// known, so the machine goes back; the host sends it again.
		u.back(&s, s.To, layer.ReasonInterrupted)
	case layer.PhaseBack:
		// At a start the files were put in place before any daemon ran.
		u.walk(&s)
	case layer.PhaseSettled:
		if starting {
			u.atStart(&s)
		}
	}
	for {
		var j job
		if readJSON(u.jobPath(), &j) {
			u.do(&s, j)
		} else if s.Phase == layer.PhaseDaemon {
			u.waitDaemon(&s)
		} else {
			break
		}
	}
	u.tidy(&s)
	return nil
}

func (u *Updater) dropJob(j job) {
	_ = os.Remove(u.jobPath())
	if j.Pack != "" {
		_ = os.Remove(j.Pack)
	}
}

func (u *Updater) do(s *State, j job) {
	if j.Op == layer.OpBack {
		u.dropJob(j)
		s.Attempt, s.ForceAfterS = j.Attempt, j.ForceAfterS
		u.back(s, u.current(), layer.Reason(j.Reason))
		return
	}
	refused := func(err error) {
		u.dropJob(j)
		w := word(err, layer.ReasonInternal)
		u.say("refused", "attempt", j.Attempt, "version", j.Version, "why", err)
		u.result(s, layer.Outcome{Attempt: j.Attempt, Version: j.Version, Result: layer.ResultRefused, Reason: w})
	}
	// A pack that ends the judge each time it is opened must not do so for
	// ever.
	if j.Tries++; j.Tries > jobTries {
		refused(refuse(layer.ReasonInterrupted, "%d tries", jobTries))
		return
	}
	if err := writeJSON(u.jobPath(), j); err != nil {
		refused(err)
		return
	}
	m, err := u.openPack(j.Pack)
	if err != nil {
		refused(err)
		return
	}
	v := m.Version
	if v == s.Good && v == u.current() {
		u.dropJob(j)
		u.result(s, layer.Outcome{Attempt: j.Attempt, Version: v, Result: layer.ResultGood})
		return
	}
	w, err := u.ready(m)
	if err != nil {
		refused(err)
		return
	}
	was := *s
	s.Phase, s.To, s.Attempt, s.ForceAfterS = layer.PhaseTrying, v, j.Attempt, j.ForceAfterS
	s.Broken = u.broken(w)
	s.From, s.Reason, s.Failed = "", "", nil
	if err := u.save(s); err != nil {
		*s = was
		refused(err)
		return
	}
	u.dropJob(j)
	u.try(s, j.WindowS)
}

func (u *Updater) openPack(p string) (*layer.Manifest, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return u.unpack(f)
}

// ready does what can fail before anything on the machine moves: the release's
// own checks and the copy of the machine's own files.
func (u *Updater) ready(m *layer.Manifest) (*view, error) {
	for _, c := range [][]string{
		{"/usr/local/bin/repose-layer", "selfcheck"},
		{"/usr/local/bin/guestd", "version"},
		{"/usr/local/bin/repose-workspace", "--selfcheck", "--addr=", "--preview-addr=", "--socket=/run/repose/layer/selfcheck.sock"},
	} {
		p := u.vdir(m.Version) + c[0]
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := u.Sys.Selfcheck(10*time.Second, append([]string{p}, c[1:]...)...); err != nil {
			return nil, refuse(layer.ReasonSelfcheck, "%w", err)
		}
	}
	if err := u.capture(m); err != nil {
		return nil, err
	}
	w, err := u.view(m.Version)
	if err != nil {
		return nil, err
	}
	u.fillBallast()
	var edits int64
	for _, c := range u.changes(w) {
		st, err := os.Lstat(u.at(c.want.Path))
		if err != nil {
			continue
		}
		if t := st.Mode().Type(); t != 0 && t != os.ModeSymlink {
			return nil, fmt.Errorf("%s: %w", c.want.Path, errInTheWay)
		}
		if !u.ours(c.want.Path, st) && st.Mode().IsRegular() {
			edits += st.Size()
		}
	}
	if edits > 0 && u.Free() < edits+margin {
		return nil, refuse(layer.ReasonNoSpace, "need %d MB to keep user edits", (edits+margin)>>20)
	}
	return w, nil
}

// try puts release s.To in place and waits for the host's word.
func (u *Updater) try(s *State, windowS int) {
	t0 := u.Now()
	if windowS <= 0 || windowS > maxWindowS {
		windowS = defaultWindowS
	}
	w, err := u.view(s.To)
	if err != nil {
		u.back(s, s.To, layer.ReasonSwitchFailed)
		return
	}
	paths, err := u.place(w, false)
	var watch []string
	held := false
	if err == nil {
		err = u.portTo(filepath.Join(u.vdir(s.To), "/usr/local/bin/repose-layer"))
	}
	if err == nil {
		watch, held, err = u.settle(w, s, paths, false)
	}
	u.say("switched", "to", s.To, "attempt", s.Attempt, "paths", len(paths), "daemon_waits", held, "ms", u.Now().Sub(t0).Milliseconds(), "err", err)
	if err != nil {
		u.back(s, s.To, word(err, layer.ReasonSwitchFailed))
		return
	}
	if why := u.prove("release", watch, windowS); why != "" {
		u.back(s, s.To, why)
		return
	}
	if held {
		s.Phase = layer.PhaseDaemon
		if err := u.save(s); err != nil {
			u.say("state", "err", err)
		}
		return // the judge's loop waits
	}
	u.good(s)
}

func older(a, b string) bool { return machost.CompareVersions(a, b) < 0 }

// good makes the release on trial the one to go back to.
func (u *Updater) good(s *State) {
	if s.Good != s.To {
		s.Previous, s.Good = s.Good, s.To
		if older(s.Good, s.Previous) {
			s.Previous = "" // it was pulled: not a step to go back to
		}
	}
	o := layer.Outcome{Attempt: s.Attempt, Version: s.Good, Result: layer.ResultGood}
	s.Phase, s.To, s.Attempt, s.ForceAfterS, s.Starts = layer.PhaseSettled, "", "", 0, 0
	u.result(s, o)
	if u.startedDaemon {
		u.startedDaemon = false
		if h, err := u.Sys.Health(healthLimit); err == nil && !h.Working() {
			_ = u.Sys.Ctl(ctlLimit, "stop", daemonUnit)
		}
	}
	u.tidy(s)
}

func (u *Updater) result(s *State, o layer.Outcome) {
	s.Last = &o
	if err := u.save(s); err != nil {
		u.say("state", "err", err)
	}
	u.say("result", "attempt", o.Attempt, "version", o.Version, "result", o.Result, "reason", o.Reason, "on", u.current())
}

// back starts a way back from version from. On the machine's own files there
// is nothing to go back to: guestd is started anew, and that is all.
func (u *Updater) back(s *State, from, reason string) {
	if len(u.steps(&State{Good: s.Good, Previous: s.Previous, Failed: []string{from}})) == 0 {
		u.say("nothing_below", "on", from, "why", reason)
		if !u.started { // the host sets the machine up through it
			if err := u.restart(guestdUnit); err != nil {
				u.say("restart_failed", "unit", guestdUnit, "err", err)
			}
		}
		o := layer.Outcome{Attempt: s.Attempt, Version: from, Result: layer.ResultRefused, Reason: reason}
		s.Phase, s.To, s.Attempt, s.Starts = layer.PhaseSettled, "", "", 0
		u.result(s, o)
		return
	}
	if reason == layer.ReasonAtStart {
		u.started = false // it was looked at, and does not work
	}
	s.Phase, s.From, s.Reason, s.To = layer.PhaseBack, from, reason, ""
	s.Failed = []string{from}
	if err := u.save(s); err != nil {
		u.say("state", "err", err) // the walk needs no record; a killed one starts as interrupted
	}
	u.say("going_back", "from", from, "why", reason)
	u.walk(s)
}

// steps are the versions a way back can end on, nearest first: the last
// good one, the one before it, the machine as it was before any layer.
func (u *Updater) steps(s *State) []string {
	bv, _ := u.baseVersion()
	var o []string
	for _, v := range []string{s.Good, s.Previous, bv} {
		if v != "" && !slices.Contains(o, v) && !slices.Contains(s.Failed, v) {
			o = append(o, v)
		}
	}
	if len(o) == 0 && s.Phase == layer.PhaseBack {
		// All were tried and left. The machine's own files are what nothing
		// below can replace.
		o = append(o, bv)
	}
	return o
}

// walk goes down the steps until one holds. A step holds when its files are in
// place and guestd runs from them: nothing else of the machine can keep the
// walk from its end. On a disk with no room the step runs all the same, since
// the link that names its programs needs no block; the record stays until its
// plain files are there too, so a machine never settles on half a version.
func (u *Updater) walk(s *State) {
	// The port first: from here on the updater that proved itself answers.
	if err := u.withRoom(func() error { return u.portTo(u.bootPath()) }); err != nil {
		u.say("port", "err", err)
	}
	pause, runs := time.Second, "" // the step that runs without all its files
	for {
		steps := u.steps(s)
		for i, v := range steps {
			t0 := u.Now()
			w, paths, err := u.putBack(s, v)
			noRoom := word(err, "") == layer.ReasonNoSpace
			if noRoom && runs == v {
				break
			}
			var watch []string
			var held bool
			if err == nil || noRoom {
				watch, held, err = u.settle(w, s, paths, true)
			}
			u.say("step", "from", s.From, "to", v, "paths", len(paths), "no_room", noRoom, "daemon_waits", held, "ms", u.Now().Sub(t0).Milliseconds(), "err", err)
			if err != nil {
				continue
			}
			why := u.prove("back", watch, backWindowS)
			u.started = false
			if why != "" && why != layer.ReasonHostAbsent && i < len(steps)-1 {
				u.say("step_left", "on", v, "why", why)
				s.Failed = append(s.Failed, v)
				if err := u.save(s); err != nil {
					u.say("state", "err", err)
				}
				continue
			}
			if noRoom {
				runs = v
				break
			}
			u.wentBack(s, v, held)
			return
		}
		u.sleep(pause)
		pause = min(pause*2, time.Minute)
	}
}

func (u *Updater) sleep(d time.Duration) {
	for range max(1, int(d/(250*time.Millisecond))) {
		u.stopIfAsked("")
		time.Sleep(u.Tick)
	}
}

// stopIfAsked ends the judge between two steps. The record on the disk is
// enough for the next one. The exit is a failure on purpose: systemd starts
// the judge again unless the machine stops, so nobody can leave a release
// on trial without its judge.
func (u *Updater) stopIfAsked(phase string) {
	if !u.Stopping.Load() {
		return
	}
	if s, err := u.load(); err == nil && phase == "start" && s.Starts != 0 {
		s.Starts = 0 // a machine that is stopped in order had started
		_ = u.save(&s)
	}
	os.Exit(75)
}

// putBack puts version v's files in place, as many as there is room for.
func (u *Updater) putBack(s *State, v string) (*view, []string, error) {
	w, err := u.view(v)
	if err != nil {
		return nil, nil, err
	}
	s.To = v
	if err := u.save(s); err != nil {
		u.say("state", "err", err)
	}
	paths, err := u.place(w, true)
	return w, paths, err
}

func (u *Updater) wentBack(s *State, v string, held bool) {
	if v != s.Good {
		s.Good, s.Previous = v, ""
	}
	if s.Previous != "" && slices.Contains(s.Failed, s.Previous) {
		s.Previous = ""
	}
	o := layer.Outcome{Attempt: s.Attempt, Version: s.From, Result: layer.ResultBack, Reason: s.Reason}
	s.From, s.Reason, s.Failed, s.To, s.Phase, s.Attempt, s.Starts = "", "", nil, "", layer.PhaseSettled, "", 0
	if held {
		s.Phase, s.To = layer.PhaseDaemon, v
	} else {
		s.ForceAfterS = 0
	}
	u.result(s, o)
	u.tidy(s)
}

// waitDaemon waits for the moment the Workspace daemon can be replaced:
// on the way in, and on the way back when the daemon of the release that
// is left still answers and has work. A newer job ends the wait.
func (u *Updater) waitDaemon(s *State) {
	u.say("waiting_for_daemon", "to", s.To, "force_after_s", s.ForceAfterS)
	ticks := 0
	for {
		var j job
		if readJSON(u.jobPath(), &j) {
			return // a release whose daemon never ran is not a step to go back to
		}
		w, err := u.view(s.To)
		if err != nil {
			u.back(s, s.To, layer.ReasonSwitchFailed)
			return
		}
		st, err := u.Sys.Show(daemonUnit)
		n := w.units[daemonUnit]
		ends := !w.holder && len(u.Sys.AgentPIDs()) > 0
		done := err == nil && st[daemonUnit].PID == 0 && !ends
		force := s.ForceAfterS > 0 && ticks >= s.ForceAfterS*int(time.Second/(250*time.Millisecond))
		if done || force || u.busy(ends) == "" {
			replaced, held, err := u.daemon(n, w, s, s.Good == s.To, force)
			if held {
				u.sleep(time.Second)
				ticks += 4
				continue
			}
			why := ""
			if err != nil {
				u.say("daemon_failed", "to", s.To, "err", err)
				if !slices.Contains(s.Broken, daemonUnit) {
					why = layer.ReasonCrashed
				}
			} else if replaced {
				why = u.prove("daemon", []string{daemonUnit}, defaultWindowS)
			}
			if s.Good == s.To { // a way back's daemon finished; its rollback outcome already stands
				s.Phase, s.To, s.Attempt, s.ForceAfterS, s.Starts = layer.PhaseSettled, "", "", 0, 0
				if err := u.save(s); err != nil {
					u.say("state", "err", err)
				}
				u.tidy(s)
			} else if why == "" {
				u.good(s)
			} else {
				u.back(s, s.To, why)
			}
			return
		}
		// Somebody who is never idle keeps this wait for days.
		pause := time.Second
		if ticks > 60*4 {
			pause = 5 * time.Second
		}
		u.sleep(pause)
		ticks += int(pause / (250 * time.Millisecond))
	}
}

// atStart looks at a machine that has just started on a settled version. A
// release that was good while it ran can still hang from its next start on.
func (u *Updater) atStart(s *State) {
	why := u.prove("start", nil, backWindowS)
	if why == "" || why == layer.ReasonHostAbsent {
		if s.Starts != 0 {
			s.Starts = 0
			if err := u.save(s); err != nil {
				u.say("state", "err", err)
			}
		}
		return // an older host does not ask: nothing is changed for its silence
	}
	s.Attempt = ""
	u.back(s, u.current(), layer.ReasonAtStart)
}

// prove waits for the host's word about what runs now and returns "" when
// it comes, or the reason it did not.
func (u *Updater) prove(phase string, units []string, windowS int) string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return layer.ReasonInternal
	}
	p := layer.Proving{Phase: phase, Nonce: hex.EncodeToString(raw)}
	_ = os.Remove(u.run("confirm"))
	_ = os.Remove(u.run("doubt"))
	before, err := u.Sys.Show(units...)
	if err != nil {
		u.say("show", "err", err)
	}
	if err := writeJSON(u.run("proving"), p); err != nil {
		return layer.ReasonInternal
	}
	defer func() { _ = os.Remove(u.run("proving")) }()
	perS := int(time.Second / (250 * time.Millisecond))
	doubtAt, stamp := -1, time.Time{}
	for i := range windowS * perS {
		u.stopIfAsked(phase)
		time.Sleep(u.Tick)
		if st, err := os.Stat(u.run("doubt")); err == nil && !st.ModTime().Equal(stamp) {
			if b, err := os.ReadFile(u.run("doubt")); err == nil && string(b) == p.Nonce {
				doubtAt, stamp = i, st.ModTime()
			}
		}
		if b, err := os.ReadFile(u.run("confirm")); err == nil && strings.TrimSpace(string(b)) == p.Nonce {
			u.say("confirmed", "phase", phase, "after_s", float64(i+1)/float64(perS))
			return ""
		}
		if i%perS != 0 || len(units) == 0 {
			continue
		}
		now, err := u.Sys.Show(units...)
		if err != nil {
			continue
		}
		for _, n := range units {
			a, b := before[n], now[n]
			if b.Restarts > a.Restarts || b.Active == "failed" || b.Active == "inactive" && b.Result != "success" && b.Result != "" {
				u.say("unit_died", "unit", n, "result", b.Result, "after_s", i/perS)
				if b.Result == "oom-kill" {
					return layer.ReasonOutOfMemory
				}
				return layer.ReasonCrashed
			}
		}
	}
	if doubtAt < 0 || windowS*perS-doubtAt > quietS*perS {
		return layer.ReasonHostAbsent
	}
	return layer.ReasonUnconfirmed
}

// tidy brings a settled machine to the shape its record says. All of it can
// be done late or again.
func (u *Updater) tidy(s *State) {
	if s.Phase != layer.PhaseSettled {
		return
	}
	// The updater moves only with a release that proved itself, never back.
	if s.Last != nil && s.Last.Result == layer.ResultGood && s.Last.Version == s.Good {
		if err := u.adopt(s.Good); err != nil {
			u.say("adopt", "err", err)
		}
	}
	u.fillBallast()
	u.collect(s)
}
