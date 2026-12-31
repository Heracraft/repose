package updater

import (
	"embed"
	"encoding/json"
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

// The updater's own units. They are in the program and not in a release: a
// release would take them away on the way back to a version, or to a base,
// that does not list them, and with them the port and the judge that walks
// the way back.
//
//go:embed units
var unitFiles embed.FS

// The units that are enabled; the others are started by these.
var ownEnabled = []string{"repose-layer-start.service", "repose-layer.socket", "repose-layer-judge.service"}

// OwnUnits is this program's units by name.
func OwnUnits() map[string]string {
	o := map[string]string{}
	d, _ := unitFiles.ReadDir("units")
	for _, e := range d {
		b, _ := unitFiles.ReadFile("units/" + e.Name())
		o[e.Name()] = string(b)
	}
	return o
}

const unitDir = "/etc/systemd/system/"

// bootPath is the updater that proved itself last: the one that judges the
// next release, answers after a way back and runs first at a start.
func (u *Updater) bootPath() string { return filepath.Join(u.RW, "boot") }

func (u *Updater) unitsOf(bin string) (map[string]string, error) {
	if bin == u.bootPath() {
		if self, err := os.Executable(); err == nil {
			a, e1 := os.Stat(self)
			b, e2 := os.Stat(bin)
			if e1 == nil && e2 == nil && os.SameFile(a, b) {
				return OwnUnits(), nil // no program is started on the way back
			}
		}
	}
	out, err := command(10*time.Second, bin, "units")
	if err != nil {
		return nil, err
	}
	o := map[string]string{}
	if err := json.Unmarshal([]byte(out), &o); err != nil {
		return nil, err
	}
	for n := range o {
		if !strings.HasPrefix(n, layer.OwnPrefix) || strings.Contains(n, "/") {
			return nil, fmt.Errorf("unit %q is not the updater's", n)
		}
	}
	return o, nil
}

// ownChanges lists the unit files that differ for the updater at bin.
func (u *Updater) ownChanges(bin string) []string {
	if _, err := os.Stat(bin); err != nil {
		return nil
	}
	us, err := u.unitsOf(bin)
	if err != nil {
		return nil // portTo fails on the same error, and the release goes back
	}
	var o []string
	for n, text := range us {
		if b, err := os.ReadFile(u.at(unitDir + n)); err != nil || string(b) != text {
			o = append(o, unitDir+n)
		}
	}
	slices.Sort(o)
	return o
}

// portTo makes the updater at bin the one that answers the host. A release
// without an updater leaves the port as it is.
func (u *Updater) portTo(bin string) error {
	if _, err := os.Stat(bin); err != nil {
		return ignore(err, os.ErrNotExist)
	}
	us, err := u.unitsOf(bin)
	if err != nil {
		return err
	}
	port := filepath.Join(u.RW, "port")
	if l, err := os.Readlink(port); err != nil || l != bin {
		_ = os.Remove(port + ".new")
		if err := errors.Join(os.Symlink(bin, port+".new"), os.Rename(port+".new", port)); err != nil {
			return err
		}
	}
	cs := u.ownChanges(bin)
	if len(cs) == 0 {
		return nil
	}
	for _, p := range cs {
		if err := writeAtomic(u.at(p), []byte(us[filepath.Base(p)]), 0o644); err != nil {
			return err
		}
	}
	if err := u.Sys.Ctl(ctlLimit, "daemon-reload"); err != nil {
		return err
	}
	for n, text := range us { // one that a newer updater brings
		if strings.Contains(text, "[Install]") && !u.enabled(n) {
			if err := u.Sys.Ctl(ctlLimit, "enable", n); err != nil {
				return err
			}
		}
	}
	if slices.Contains(cs, unitDir+"repose-layer.socket") {
		return u.Sys.Ctl(ctlLimit, "restart", "repose-layer.socket")
	}
	return nil
}

// adopt makes a proven release's updater the one that judges. It is a hard
// link: it needs no room, and no version's removal takes it away.
func (u *Updater) adopt(v string) error {
	from := filepath.Join(u.vdir(v), "/usr/local/bin/repose-layer")
	a, err := os.Stat(from)
	if err != nil {
		return ignore(err, os.ErrNotExist)
	}
	if b, err := os.Stat(u.bootPath()); err != nil || !os.SameFile(a, b) {
		next := u.bootPath() + ".new"
		_ = os.Remove(next)
		if err := errors.Join(os.Link(from, next), os.Rename(next, u.bootPath()), syncDir(u.RW)); err != nil {
			return err
		}
	}
	return u.portTo(u.bootPath())
}

// ---- what is still in use ----------------------------------------------

// noteFlip records which version was in place from when, in clock ticks
// since the start of the machine, the unit of a process's start time.
func (u *Updater) noteFlip(v string) {
	f, err := os.OpenFile(u.run("flips"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(f, "%d %s\n", u.ticks(), v)
	_ = f.Close()
}

func (u *Updater) ticks() int64 {
	b, err := os.ReadFile(filepath.Join(u.Proc, "uptime"))
	if err != nil {
		return 0
	}
	s, _, _ := strings.Cut(string(b), " ")
	f, _ := strconv.ParseFloat(s, 64)
	return int64(f * 100)
}

// inUse lists the versions a live process may still read from. A program
// run by an interpreter shows only its script's path, /usr/local/bin/x,
// and loads more files later: it counts for the version that was in place
// when it started.
func (u *Updater) inUse() map[string]bool {
	o := map[string]bool{}
	type flip struct {
		at int64
		v  string
	}
	var flips []flip
	b, _ := os.ReadFile(u.run("flips"))
	for l := range strings.Lines(string(b)) {
		at, v, ok := strings.Cut(strings.TrimSpace(l), " ")
		if n, err := strconv.ParseInt(at, 10, 64); ok && err == nil {
			flips = append(flips, flip{n, v})
		}
	}
	managed := map[string]bool{}
	for _, v := range u.versions() {
		if m, err := u.manifest(v); err == nil {
			for _, f := range m.Files {
				managed[f.Path] = true
			}
		}
	}
	mark := func(s string) {
		for {
			_, rest, ok := strings.Cut(s, "/.layer/versions/")
			if !ok {
				return
			}
			v, _, _ := strings.Cut(rest, "/")
			o[v] = true
			s = rest
		}
	}
	dirs, _ := filepath.Glob(filepath.Join(u.Proc, "[0-9]*"))
	for _, d := range dirs {
		for _, l := range []string{"exe", "cwd"} {
			if t, err := os.Readlink(filepath.Join(d, l)); err == nil {
				mark(t)
			}
		}
		fds, _ := os.ReadDir(filepath.Join(d, "fd"))
		for _, f := range fds {
			if t, err := os.Readlink(filepath.Join(d, "fd", f.Name())); err == nil {
				mark(t)
			}
		}
		if m, err := os.ReadFile(filepath.Join(d, "maps")); err == nil {
			mark(string(m))
		}
		cmd, err := os.ReadFile(filepath.Join(d, "cmdline"))
		if err != nil {
			continue
		}
		mark(string(cmd))
		for a := range strings.SplitSeq(string(cmd), "\x00") {
			if !managed[a] && !strings.HasPrefix(a, u.Store+"/current/") {
				continue
			}
			st, err := os.ReadFile(filepath.Join(d, "stat"))
			if err != nil {
				break
			}
			// The name in brackets may hold spaces; the start time is the
			// 20th field after it.
			f := strings.Fields(string(st[strings.LastIndexByte(string(st), ')')+1:]))
			if len(f) < 20 {
				break
			}
			started, _ := strconv.ParseInt(f[19], 10, 64)
			for i, x := range flips {
				// The switch and a start in the same tenth of a second
				// count for both versions.
				if x.at <= started+10 && (i+1 == len(flips) || flips[i+1].at >= started-10) {
					o[x.v] = true
				}
			}
			break
		}
	}
	return o
}

// collect removes versions nothing uses, contents without a version, and
// packs a cut call left.
func (u *Updater) collect(s *State) {
	keep := u.inUse()
	bv, _ := u.baseVersion()
	for _, v := range []string{u.current(), s.Good, s.Previous, s.To, bv} {
		keep[v] = true
	}
	gone := 0
	for _, v := range u.versions() {
		if !keep[v] {
			if err := os.RemoveAll(u.vdir(v)); err != nil {
				u.say("collect", "version", v, "err", err)
			}
			gone++
		}
	}
	u.tidyAgents()
	for _, b := range u.blobs() {
		st, err := os.Lstat(u.blob(b))
		if err != nil {
			continue
		}
		if x, ok := st.Sys().(*syscall.Stat_t); ok && x.Nlink == 1 {
			_ = os.Remove(u.blob(b))
		}
	}
	in, _ := filepath.Glob(filepath.Join(u.RW, "inbox-*"))
	var j job
	readJSON(u.jobPath(), &j)
	for _, p := range in {
		if p == j.Pack {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			_ = os.Remove(p)
		}
		_ = f.Close()
	}
	if gone > 0 {
		u.say("collected", "versions", gone, "kept", len(u.versions()))
	}
}
