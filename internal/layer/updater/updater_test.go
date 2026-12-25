package updater

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/layer"
)

// killed is what the fake machine panics with to end the updater at a
// step, as SIGKILL does: no code of the updater runs after it.
type killed struct{}

// machine is a fake System over real files. guestd and the daemon "run" the
// version that was in place when they were started.
type machine struct {
	u      *Updater
	pids   map[string]int
	next   int
	steps  int
	killAt int
	// good says whether the host is content with a version.
	good   func(v string) bool
	absent bool
	agents []int
	turns  int
	log    []string
	// fails are calls that fail for a reason in the machine; hung is a
	// Workspace that no version's daemon answers for.
	fails map[string]bool
	hung  bool
	// targets are the ones that run.
	targets map[string]bool
	// takes says that guestd hands its work on when it is reloaded.
	takes bool
	// dud says that no guestd it would hand to runs.
	dud bool
}

func (m *machine) step(s string) {
	m.log = append(m.log, s)
	if m.steps++; m.steps == m.killAt {
		panic(killed{})
	}
}

func (m *machine) start(unit, bin string) {
	m.next++
	m.pids[unit] = m.next
	exe, err := filepath.EvalSymlinks(m.u.at(bin))
	if err != nil {
		exe = "/gone"
	}
	d := filepath.Join(m.u.Proc, fmt.Sprint(m.next))
	_ = os.MkdirAll(d, 0o755)
	// The kernel shows a program's path from the machine's /, and versions
	// under the store.
	if r, err := filepath.Rel(m.u.RW, exe); err == nil && !strings.HasPrefix(r, "..") {
		exe = "/x/.layer/" + r
	} else if strings.HasPrefix(exe, m.u.Lower) {
		exe = m.u.lowerPath(bin)
	} else {
		exe = bin
	}
	_ = os.Symlink(exe, filepath.Join(d, "exe"))
}

func (m *machine) Ctl(_ time.Duration, a ...string) error {
	m.step(strings.Join(a, " "))
	if m.fails[strings.Join(a, " ")] {
		return errors.New("failed")
	}
	switch {
	case a[0] == "restart" && a[1] == guestdUnit:
		m.start(guestdUnit, "/usr/local/bin/guestd")
	case a[0] == "restart" && a[1] == daemonUnit:
		m.start(daemonUnit, "/usr/local/bin/repose-workspace")
	case a[0] == "reload" && a[1] == guestdUnit:
		if !m.takes {
			return errors.New("nobody to take over from")
		}
		if m.dud {
			return errors.New("the new process did not say runs")
		}
		m.start(guestdUnit, "/usr/local/bin/guestd")
	case a[0] == "stop" && len(a) > 2:
		m.pids[daemonUnit] = 0
	}
	return nil
}

func (m *machine) Show(names ...string) (map[string]UnitState, error) {
	o := map[string]UnitState{}
	for _, n := range names {
		s := UnitState{Active: "inactive", Result: "success", PID: m.pids[n]}
		if s.PID != 0 || m.targets[n] || n == daemonSocket && !m.fails["start "+daemonSocket] {
			s.Active = "active"
		}
		o[n] = s
	}
	// The host looks whenever the updater does.
	var p layer.Proving
	if !m.absent && readJSON(m.u.run("proving"), &p) {
		word := layer.OpDoubt
		if m.good(m.u.current()) {
			word = layer.OpConfirm
		}
		_ = writeAtomic(m.u.run(word), []byte(p.Nonce), 0o600)
	}
	return o, nil
}

func (m *machine) Health(time.Duration) (Health, error) {
	if m.pids[daemonUnit] == 0 {
		m.start(daemonUnit, "/usr/local/bin/repose-workspace")
	}
	if m.hung {
		return Health{}, errors.New("no answer")
	}
	return Health{OK: true, ActiveTurns: m.turns}, nil
}
func (m *machine) AgentPIDs() []int { return m.agents }
func (m *machine) StrayPIDs() []int { return nil }
func (m *machine) StopAgents(time.Duration) error {
	m.step("stop agents")
	if m.pids[daemonUnit] != 0 {
		return errors.New("the daemon runs and starts them again")
	}
	m.agents = nil
	return nil
}
func (m *machine) CanHandOver() bool                        { return m.takes }
func (m *machine) Signal(int, syscall.Signal) error         { return nil }
func (m *machine) Selfcheck(time.Duration, ...string) error { return nil }

type lab struct {
	t   *testing.T
	dir string
	key *ecdsa.PrivateKey
	pub string
	m   *machine
}

func newLab(t *testing.T) *lab {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	l := &lab{t: t, dir: t.TempDir(), key: k, pub: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}
	base := map[string]string{
		"/etc/repose/base-version": "2026.1.1", "/usr/local/bin/guestd": "guestd base", "/usr/local/bin/repose-workspace": "ws base",
		"/usr/local/bin/gh": "gh base", "/etc/tmux.conf": "tmux base", "/etc/systemd/system/guestd.service": "unit base",
	}
	for p, c := range base {
		l.write("lower"+p, c)
		l.write("root"+p, c)
	}
	l.m = &machine{pids: map[string]int{}, good: func(string) bool { return true }}
	u := l.updater()
	for _, d := range []string{u.RW + "/versions", u.RW + "/blobs", u.Run, u.Proc} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bv, _ := u.baseVersion()
	err = errors.Join(os.MkdirAll(u.vdir(bv), 0o755),
		writeJSON(filepath.Join(u.vdir(bv), "manifest.json"), layer.Manifest{Format: 1, Version: bv, Arch: "amd64"}),
		u.makeSlots(State{Good: bv}), u.flip(bv), os.WriteFile(u.run("started"), nil, 0o644))
	if err != nil {
		t.Fatal(err)
	}
	l.m.start(guestdUnit, "/usr/local/bin/guestd")
	return l
}

func (l *lab) write(p, c string) {
	at := filepath.Join(l.dir, p)
	if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte(c), 0o755)); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) read(p string) string {
	b, err := os.ReadFile(filepath.Join(l.dir, "root", p))
	if err != nil {
		return "-"
	}
	return string(b)
}

// updater is a new process on the same machine.
func (l *lab) updater() *Updater {
	d := func(s string) string { return filepath.Join(l.dir, s) }
	u := &Updater{Root: d("root"), RW: d("rw"), Store: d("rw"), Lower: d("lower"), Run: d("run"), Proc: d("proc"),
		Keys: []string{l.pub}, Arch: "amd64", Now: time.Now, Tick: time.Microsecond, Free: func() int64 { return 1 << 40 }}
	u.Sys = l.m
	l.m.u = u
	return u
}

func (l *lab) pack(v string, holder bool, files map[string]string) []byte {
	root := l.t.TempDir()
	s := layer.Spec{Holder: holder, Keep: []string{"/etc/tmux.conf"}, Units: []layer.Unit{
		{Name: guestdUnit, How: layer.HowHandover, Exe: "/usr/local/bin/guestd", Watch: []string{"/etc/systemd/system/guestd.service"}},
		{Name: daemonUnit, How: layer.HowDaemon, Exe: "/usr/local/bin/repose-workspace"}}}
	for p, c := range files {
		s.Paths = append(s.Paths, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(root+p), 0o755), os.WriteFile(root+p, []byte(c), 0o755)); err != nil {
			l.t.Fatal(err)
		}
	}
	r, err := layer.Build(root, l.t.TempDir(), s, layer.Manifest{Version: v, Arch: "amd64"}, l.key)
	if err != nil {
		l.t.Fatal(err)
	}
	var b bytes.Buffer
	if err := r.WritePack(&b, nil); err != nil {
		l.t.Fatal(err)
	}
	return b.Bytes()
}

func release(v string) map[string]string {
	return map[string]string{
		"/usr/local/bin/guestd": "guestd " + v, "/usr/local/bin/repose-workspace": "ws " + v, "/usr/local/bin/only-" + v: v,
		"/etc/tmux.conf": "tmux " + v, "/etc/systemd/system/guestd.service": "unit " + v, "/etc/repose/only-" + v: v,
	}
}

func (l *lab) send(u *Updater, v string, pack []byte) {
	p := filepath.Join(u.RW, "inbox-"+v)
	if err := errors.Join(os.WriteFile(p, pack, 0o600), writeJSON(u.jobPath(), job{Op: layer.OpApply, Attempt: "a-" + v, Version: v, Pack: p})); err != nil {
		l.t.Fatal(err)
	}
}

// judge runs a judge to its end or to the step the machine is killed at.
func (l *lab) judge() (dead bool) {
	u := l.updater()
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(killed); !ok {
				panic(r)
			}
			_ = u.lock.Close()
			dead = true
		}
	}()
	if err := u.Judge(); err != nil {
		l.t.Fatal(err)
	}
	_ = u.lock.Close()
	return false
}

// boot starts the machine: the start step, the daemons from the files in
// place. The judge is the caller's.
func (l *lab) boot() {
	u := l.updater()
	if err := errors.Join(os.RemoveAll(u.Run), os.RemoveAll(u.Proc), os.MkdirAll(u.Run, 0o755), os.MkdirAll(u.Proc, 0o755)); err != nil {
		l.t.Fatal(err)
	}
	l.m.pids = map[string]int{}
	if err := u.Start(); err != nil {
		l.t.Fatal(err)
	}
	_ = u.lock.Close()
	l.m.start(guestdUnit, "/usr/local/bin/guestd")
	l.m.log = nil
}

// whole checks that the machine is all of version v and nothing else.
func (l *lab) whole(v string) {
	l.t.Helper()
	u := l.m.u
	w, err := u.view(v)
	if err != nil {
		l.t.Fatal(err)
	}
	if cs := u.changes(w); len(cs) > 0 {
		l.t.Errorf("on %s, %s is not in place", v, cs[0].want.Path)
	}
	if c := u.current(); c != v {
		l.t.Errorf("on %s, want %s", c, v)
	}
	if n, ok := w.units[guestdUnit]; ok { // before the first layer nothing is known of it
		if r := u.runs(n, l.m.pids[guestdUnit]); u.differs(n, r, w) {
			l.t.Errorf("guestd runs from %s, want %s", r, v)
		}
	}
	s, err := u.load()
	if err != nil || s.Phase != layer.PhaseSettled || s.Good != v {
		l.t.Errorf("record %+v, %v", s, err)
	}
}

func TestAReleaseGoesInAndABadOneOut(t *testing.T) {
	l := newLab(t)
	base := "base-2026.1.1"
	l.m.good = func(v string) bool { return v != "1" && v != "3" }
	l.send(l.m.u, "1", l.pack("1", false, release("1")))
	l.judge()
	l.whole(base) // the first layer is bad: only the machine's own files are below it
	l.m.good = func(v string) bool { return v != "3" }
	l.send(l.m.u, "2", l.pack("2", false, release("2")))
	l.judge()
	l.whole("2")
	l.send(l.m.u, "3", l.pack("3", false, release("3")))
	l.judge()
	l.whole("2")
	if l.read("/etc/repose/only-3") != "-" || l.read("/usr/local/bin/only-3") != "-" {
		t.Error("files of the bad release are still there")
	}
}

// TestKilledAtEveryStep ends the updater at each call it makes of the
// machine, on the way in and on the way back, and starts it again.
func TestKilledAtEveryStep(t *testing.T) {
	for _, bad := range []bool{false, true} {
		for at := 1; ; at++ {
			l := newLab(t)
			l.send(l.m.u, "1", l.pack("1", false, release("1")))
			l.judge()
			l.whole("1")
			l.m.good = func(v string) bool { return !bad || v != "2" }
			l.m.steps, l.m.killAt = 0, at
			l.send(l.m.u, "2", l.pack("2", false, release("2")))
			dead := l.judge()
			l.m.killAt = 0
			if dead {
				l.judge()
			}
			want := "2"
			if dead || bad {
				want = "1"
			}
			if s, _ := l.m.u.load(); dead && !bad && s.Good == "2" {
				want = "2" // it was killed after the word
			}
			l.whole(want)
			if t.Failed() {
				t.Fatalf("bad=%v, killed at step %d: %v", bad, at, l.m.log)
			}
			if !dead {
				break
			}
		}
	}
}

// TestTheMachineKilledAtEveryStep is the same with the machine. The host sets
// a starting machine up through guestd, so guestd must not end under it when
// it already runs the version the machine went back to.
func TestTheMachineKilledAtEveryStep(t *testing.T) {
	for at := 1; ; at++ {
		l := newLab(t)
		l.send(l.m.u, "1", l.pack("1", false, release("1")))
		l.judge()
		l.m.steps, l.m.killAt = 0, at
		l.send(l.m.u, "2", l.pack("2", false, release("2")))
		dead := l.judge()
		l.m.killAt = 0
		l.boot()
		l.judge()
		want := "1"
		if s, _ := l.m.u.load(); s.Good == "2" {
			want = "2"
		}
		l.whole(want)
		for _, c := range l.m.log {
			if c == "restart "+guestdUnit {
				t.Errorf("guestd is restarted under the host's set-up")
			}
		}
		if t.Failed() {
			t.Fatalf("killed at step %d: %v", at, l.m.log)
		}
		if !dead {
			return
		}
	}
}

// TestStartsThatKeepFailing: a machine that ends before its judge has looked,
// again and again, goes down one version after the other to its own files.
func TestStartsThatKeepFailing(t *testing.T) {
	l := newLab(t)
	for _, v := range []string{"1", "2"} {
		l.send(l.m.u, v, l.pack(v, false, release(v)))
		l.judge()
	}
	var on []string
	for range 12 {
		l.boot()
		if v := l.m.u.current(); len(on) == 0 || on[len(on)-1] != v {
			on = append(on, v)
		}
	}
	if got := strings.Join(on, " "); got != "2 1 base-2026.1.1" {
		t.Errorf("it started on %s", got)
	}
	l.judge()
	l.whole("base-2026.1.1")
}

func TestAgentsEndBetweenTheDaemons(t *testing.T) {
	l := newLab(t)
	l.send(l.m.u, "1", l.pack("1", false, release("1")))
	l.judge()
	l.send(l.m.u, "2", l.pack("2", true, release("2")))
	l.judge()
	l.whole("2")
	l.m.agents = []int{4000}
	journal := l.m.u.at(daemonRunDir + "/hold/claude-1/j.1")
	if os.MkdirAll(filepath.Dir(journal), 0o700) != nil || os.WriteFile(journal, []byte("x"), 0o600) != nil {
		t.Fatal("no journal")
	}
	notice := l.m.u.at(daemonRunDir + "/notices/turn-1.json")
	if os.MkdirAll(filepath.Dir(notice), 0o700) != nil || os.WriteFile(notice, []byte("{}"), 0o600) != nil {
		t.Fatal("no notice")
	}
	allowed := l.m.u.at(daemonRunDir + "/allowed.json")
	modes := l.m.u.at(daemonRunDir + "/modes.json")
	if os.WriteFile(allowed, []byte("{}"), 0o600) != nil || os.WriteFile(modes, []byte("{}"), 0o600) != nil {
		t.Fatal("no allowed/modes")
	}
	if err := writeJSON(l.m.u.jobPath(), job{Op: layer.OpBack, Attempt: "b", Reason: layer.ReasonPulled}); err != nil {
		t.Fatal(err)
	}
	l.judge() // the fake refuses to stop agents while a daemon runs
	l.whole("1")
	if len(l.m.agents) != 0 {
		t.Error("agents are left")
	}
	if _, err := os.Stat(journal); err == nil {
		t.Error("a journal is left, for a later daemon to read again")
	}
	if _, err := os.Stat(notice); err == nil {
		t.Error("a pending notice is left after rollback")
	}
	if _, err := os.Stat(allowed); err == nil {
		t.Error("allowed.json is left after rollback")
	}
	if _, err := os.Stat(modes); err == nil {
		t.Error("modes.json is left after rollback")
	}
}

func TestAHostThatIsAwayIsNotAVerdict(t *testing.T) {
	l := newLab(t)
	l.m.absent = true
	l.send(l.m.u, "1", l.pack("1", false, release("1")))
	l.judge()
	l.whole("base-2026.1.1")
	if s, _ := l.m.u.load(); s.Last == nil || s.Last.Reason != layer.ReasonHostAbsent {
		t.Errorf("last %+v", s.Last)
	}
}

func TestAUsersFiles(t *testing.T) {
	l := newLab(t)
	l.write("root/etc/tmux.conf", "mine")
	big := strings.Repeat("my gh", 1<<20)
	l.write("root/usr/local/bin/gh", big)
	l.write("root/usr/local/bin/az", "")
	az := filepath.Join(l.dir, "root/usr/local/bin/az")
	if err := errors.Join(os.Remove(az), os.Symlink("/opt/az", az)); err != nil {
		t.Fatal(err)
	}
	files := release("1")
	files["/usr/local/bin/gh"], files["/usr/local/bin/az"] = "gh 1", "az 1"
	l.send(l.m.u, "1", l.pack("1", false, files))
	l.judge()
	if l.read("/etc/tmux.conf") != "mine" {
		t.Error("an edit that wins was replaced")
	}
	if l.read("/usr/local/bin/gh") != "gh 1" {
		t.Error("our own program was not put in place")
	}
	saved, _ := filepath.Glob(filepath.Join(l.m.u.RW, "edits/*_gh"))
	link, _ := filepath.Glob(filepath.Join(l.m.u.RW, "edits/*_az"))
	if len(saved) != 1 || len(link) != 1 || shaFile(saved[0]) != shaFile(filepath.Join(l.m.u.vdir("base-2026.1.1"), "/usr/local/bin/gh")) {
		t.Error("what the user had there is not kept", saved, link)
	}
	if err := writeJSON(l.m.u.jobPath(), job{Op: layer.OpBack, Attempt: "b", Reason: layer.ReasonPulled}); err != nil {
		t.Fatal(err)
	}
	l.judge()
	if l.read("/usr/local/bin/gh") != big || l.read("/etc/tmux.conf") != "mine" {
		t.Error("the machine is not as it was before the first layer")
	}
}

func TestStateSurvivesATornWrite(t *testing.T) {
	l := newLab(t)
	u := l.m.u
	s, err := u.load()
	if err != nil {
		t.Fatal(err)
	}
	s.Good = "7"
	if err := u.save(&s); err != nil {
		t.Fatal(err)
	}
	newest := u.slots()[s.N%2]
	b, err := os.ReadFile(newest)
	if err != nil {
		t.Fatal(err)
	}
	whole := len(bytes.TrimRight(b, "\x00"))
	for _, cut := range []int{0, 1, 9, whole / 2, whole - 1} {
		torn := append(append([]byte{}, b[:cut]...), bytes.Repeat([]byte{0}, slotSize-cut)...)
		if err := os.WriteFile(newest, torn, 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := u.load(); err != nil || got.N != s.N-1 {
			t.Errorf("cut at %d: %+v, %v", cut, got, err)
		}
	}
}

func TestUnpackRefuses(t *testing.T) {
	l := newLab(t)
	good := l.pack("1", false, release("1"))
	other := newLab(t)
	for name, c := range map[string]struct {
		pack []byte
		set  func(*Updater)
		want string
	}{
		"another key":   {other.pack("1", false, release("1")), nil, layer.ReasonSignature},
		"not a pack":    {[]byte("hello"), nil, layer.ReasonPack},
		"cut":           {good[:len(good)-40], nil, layer.ReasonPack},
		"other machine": {good, func(u *Updater) { u.Arch = "arm64" }, layer.ReasonArch},
		"full":          {good, func(u *Updater) { u.Free = func() int64 { return 1 << 20 } }, layer.ReasonNoSpace},
	} {
		u := l.updater()
		if c.set != nil {
			c.set(u)
		}
		if _, err := u.unpack(bytes.NewReader(c.pack)); word(err, "none") != c.want {
			t.Errorf("%s: %v", name, err)
		}
		if len(u.releases()) != 0 {
			t.Errorf("%s left a version", name)
		}
	}
	// The contents were asked for, and collected before the pack came.
	var b bytes.Buffer
	p, err := layer.OpenPack(bytes.NewReader(good), []string{l.pub})
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range p.Manifest.Files {
		have[f.SHA] = true
	}
	if err := layer.WritePack(&b, p.Raw, p.Sig, p.Manifest, have, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.updater().unpack(&b); word(err, "none") != layer.ReasonMissingBlobs {
		t.Errorf("missing blobs: %v", err)
	}
}

func TestAScriptsVersionIsKeptWhileItsInterpreterRuns(t *testing.T) {
	l := newLab(t)
	files := release("1")
	files["/usr/local/bin/tool.js"] = "js 1"
	l.send(l.m.u, "1", l.pack("1", false, files))
	l.judge()
	for _, pid := range l.m.pids { // guestd and the daemon would pin it too
		if err := os.RemoveAll(filepath.Join(l.m.u.Proc, fmt.Sprint(pid))); err != nil {
			t.Fatal(err)
		}
	}
	if in := l.updater().inUse(); len(in) != 0 {
		t.Fatalf("in use by nobody: %v", in)
	}
	proc := func(pid, cmd string, ticks int) {
		l.write("proc/"+pid+"/cmdline", cmd)
		l.write("proc/"+pid+"/stat", pid+" (node (x) y) S"+strings.Repeat(" 0", 18)+" "+fmt.Sprint(ticks)+" 0")
	}
	if err := os.WriteFile(l.m.u.run("flips"), []byte("0 base-2026.1.1\n1000 1\n5000 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proc("9001", "node\x00/usr/local/bin/tool.js\x00", 3000)
	proc("9002", "node\x00/home/dev/app.js\x00", 3000)
	if in := l.updater().inUse(); !in["1"] || in["2"] {
		t.Errorf("in use: %v", in)
	}
	proc("9001", "node\x00/usr/local/bin/tool.js\x00", 9000)
	if in := l.updater().inUse(); in["1"] || !in["2"] {
		t.Errorf("in use after it was started again: %v", in)
	}
}

// TestNothingBelowTheMachinesOwnFiles: a machine with no layer that is sent
// back, or is slow at a start, must not walk for ever.
func TestNothingBelowTheMachinesOwnFiles(t *testing.T) {
	l := newLab(t)
	if err := writeJSON(l.m.u.jobPath(), job{Op: layer.OpBack, Attempt: "b", Reason: layer.ReasonSilent}); err != nil {
		t.Fatal(err)
	}
	l.judge()
	l.whole("base-2026.1.1")
	l.m.good = func(string) bool { return false }
	if err := os.Remove(l.m.u.run("started")); err != nil {
		t.Fatal(err)
	}
	l.judge()
	l.whole("base-2026.1.1")
}

// guestdRestarts counts what a host that sets a machine up must not see.
func (m *machine) guestdRestarts() (n int) {
	for _, c := range m.log {
		if c == "restart "+guestdUnit {
			n++
		}
	}
	return n
}

// TestAWorkspaceThatIsBrokenAnyway: the user's own change keeps the socket from
// starting, or something in the machine hangs every daemon. A release that
// finds it so goes in; one that meets it half way goes back one step and ends.
func TestAWorkspaceThatIsBrokenAnyway(t *testing.T) {
	for name, breakIt := range map[string]func(*machine){
		"socket": func(m *machine) { m.pids[daemonUnit], m.fails = 0, map[string]bool{"start " + daemonSocket: true} },
		"hung":   func(m *machine) { m.hung = true },
	} {
		for _, before := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, before=%v", name, before), func(t *testing.T) {
				l := newLab(t)
				for _, v := range []string{"1", "2"} {
					l.send(l.m.u, v, l.pack(v, false, release(v)))
					l.judge()
				}
				want := "2"
				if before {
					breakIt(l.m)
					want = "3"
				} else {
					l.m.good = func(v string) bool {
						if v == "3" {
							breakIt(l.m)
						}
						return v != "3"
					}
				}
				l.m.log = nil
				l.send(l.m.u, "3", l.pack("3", false, release("3")))
				l.judge()
				l.whole(want)
				if n := l.m.guestdRestarts(); before && n != 1 || !before && n != 2 {
					t.Errorf("guestd was restarted %d times", n)
				}
				l.boot()
				l.judge()
				l.whole(want)
				if n := l.m.guestdRestarts(); n != 0 {
					t.Errorf("guestd was restarted %d times at a start", n)
				}
			})
		}
	}
}

func TestAPulledReleaseIsNoStepBack(t *testing.T) {
	l := newLab(t)
	for _, v := range []string{"1", "2", "3", "1"} {
		l.send(l.m.u, v, l.pack(v, false, release(v)))
		l.judge()
	}
	l.m.good = func(v string) bool { return v != "1" }
	u := l.updater()
	s, _ := u.load()
	u.back(&s, "1", layer.ReasonAtStart)
	l.whole("base-2026.1.1")
}

// TestAUnitThatArrives starts when a target that wants it runs, and not when
// only a shutdown wants it.
func TestAUnitThatArrives(t *testing.T) {
	l := newLab(t)
	l.m.targets = map[string]bool{"timers.target": true}
	for unit, by := range map[string]string{"a.timer": "timers.target", "b.service": "shutdown.target"} {
		l.write("root/etc/systemd/system/"+by+".wants/"+unit, "")
		if err := l.m.u.arrive(unit); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(l.m.log, ", "); strings.Contains(got, "start b.service") || !strings.Contains(got, "start a.timer") {
		t.Error(got)
	}
}

// TestTheWayBackOnAFullDisk: nothing can be written until the ballast is gone;
// and, when another program takes that too, not until much later. The machine
// runs from the good version meanwhile and does not settle.
func TestTheWayBackOnAFullDisk(t *testing.T) {
	for _, eaten := range []bool{false, true} {
		t.Run(fmt.Sprintf("eaten=%v", eaten), func(t *testing.T) {
			l := newLab(t)
			l.send(l.m.u, "1", l.pack("1", false, release("1")))
			l.judge()
			defer func() { openFile = os.OpenFile }()
			tries, on := 0, ""
			l.m.good = func(v string) bool {
				if v == "2" {
					openFile = func(p string, how int, mode os.FileMode) (*os.File, error) {
						full := !strings.HasPrefix(p, l.m.u.Run)
						if eaten {
							if on != "" { // it runs already, and still nothing can be written
								tries++
							}
							full = full && tries < 5
						} else if _, err := os.Stat(l.m.u.ballast()); err != nil {
							full = false
						}
						if full {
							return nil, syscall.ENOSPC
						}
						return os.OpenFile(p, how, mode)
					}
				} else if eaten && on == "" {
					s, _ := l.m.u.load()
					on = s.Phase + " " + v
				}
				return v != "2"
			}
			l.m.log = nil
			l.send(l.m.u, "2", l.pack("2", false, release("2")))
			l.judge()
			l.whole("1")
			if eaten && on != "back 1" {
				t.Errorf("while the disk was full: %q", on)
			}
			if n := l.m.guestdRestarts(); eaten && n != 3 || !eaten && n != 2 { // in, back, and once its files are whole
				t.Errorf("guestd was restarted %d times", n)
			}
		})
	}
}

// TestSomethingInTheWay: a directory of the user's at a path of ours keeps a
// release out, and never a way back from its end.
func TestSomethingInTheWay(t *testing.T) {
	l := newLab(t)
	l.send(l.m.u, "1", l.pack("1", false, release("1")))
	l.judge()
	at := filepath.Join(l.dir, "root/etc/repose/only-1")
	l.m.good = func(v string) bool {
		if v == "2" { // while the release is on trial
			_ = os.MkdirAll(at, 0o755)
		}
		return v != "2"
	}
	l.send(l.m.u, "2", l.pack("2", false, release("2")))
	l.judge()
	if s, _ := l.m.u.load(); s.Good != "1" || s.Phase != layer.PhaseSettled || l.read("/usr/local/bin/guestd") != "guestd 1" {
		t.Fatalf("%+v", s)
	}
	files := release("3")
	files["/etc/repose/only-1"] = "3"
	l.send(l.m.u, "3", l.pack("3", false, files))
	l.judge()
	if s, _ := l.m.u.load(); s.Good != "1" || s.Last.Result != layer.ResultRefused || layer.ReleaseAtFault(s.Last.Reason) {
		t.Fatalf("%+v %+v", s, s.Last)
	}
}

// TestUserFileKeptWhenNoSpaceToSaveEdit: a user's own file at a layer path is
// never deleted without a copy in edits/, neither when a new release arrives
// without room to copy it aside nor during a rollback under ENOSPC.
func TestUserFileKeptWhenNoSpaceToSaveEdit(t *testing.T) {
	t.Run("refused_before_trying", func(t *testing.T) {
		l := newLab(t)
		r1 := release("1.0")
		r1["/usr/local/bin/gh"] = "gh 1.0"
		l.send(l.updater(), "1.0", l.pack("1.0", false, r1))
		l.judge()
		l.whole("1.0")

		userBin := bytes.Repeat([]byte("USERGH"), 9_000_000) // ~54 MB
		ghPath := filepath.Join(l.dir, "root/usr/local/bin/gh")
		if err := os.Remove(ghPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ghPath, userBin, 0o755); err != nil {
			t.Fatal(err)
		}
		wantSum := sha256.Sum256(userBin)

		r2 := release("2.0")
		r2["/usr/local/bin/gh"] = "gh 2.0"
		u := l.updater()
		// Enough for unpack (margin 64 MiB + tiny blobs), not for saving 54 MiB user file.
		u.Free = func() int64 { return 80 << 20 }
		l.m.u = u
		l.send(u, "2.0", l.pack("2.0", false, r2))
		if err := u.Judge(); err != nil {
			t.Fatal(err)
		}
		_ = u.lock.Close()

		got, err := os.ReadFile(ghPath)
		if err != nil {
			t.Fatalf("user file gone: %v", err)
		}
		if sha256.Sum256(got) != wantSum {
			t.Fatalf("user file overwritten without a backup")
		}
		s, _ := u.load()
		if s.Good != "1.0" || s.Last == nil || s.Last.Result != layer.ResultRefused || s.Last.Reason != layer.ReasonNoSpace {
			t.Fatalf("state=%+v last=%+v, want refused no_space on 1.0", s, s.Last)
		}
	})

	t.Run("rollback_leaves_user_file_on_enospc", func(t *testing.T) {
		l := newLab(t)
		r1 := release("1.0")
		r1["/usr/local/bin/gh"] = "gh 1.0"
		l.send(l.updater(), "1.0", l.pack("1.0", false, r1))
		l.judge()
		l.whole("1.0")

		userBin := bytes.Repeat([]byte("USERBACK"), 600_000) // ~4.8 MB
		ghPath := filepath.Join(l.dir, "root/usr/local/bin/gh")
		wantSum := sha256.Sum256(userBin)

		r2 := release("2.0")
		r2["/usr/local/bin/gh"] = "gh 2.0"
		u := l.updater()
		var lowSpace atomic.Bool
		u.Free = func() int64 {
			if lowSpace.Load() {
				return 66 << 20 // < 64 MiB margin + 4.8 MiB user file
			}
			return 1 << 30
		}
		l.m.u = u
		// While 2.0 is on trial, user replaces /usr/local/bin/gh and fills disk; 2.0 fails.
		l.m.good = func(v string) bool {
			if v == "2.0" {
				_ = os.Remove(ghPath)
				_ = os.WriteFile(ghPath, userBin, 0o755)
				lowSpace.Store(true)
				return false
			}
			return true
		}
		l.send(u, "2.0", l.pack("2.0", false, r2))
		if err := u.Judge(); err != nil {
			t.Fatal(err)
		}
		_ = u.lock.Close()

		got, err := os.ReadFile(ghPath)
		if err != nil {
			t.Fatalf("user file gone after rollback: %v", err)
		}
		if sha256.Sum256(got) != wantSum {
			t.Fatalf("rollback deleted user file without saving an edit copy")
		}
		s, _ := u.load()
		if s.Good != "1.0" || s.Phase != layer.PhaseSettled || s.Last == nil || s.Last.Result != layer.ResultBack {
			t.Fatalf("state=%+v last=%+v", s, s.Last)
		}
	})
}

type atomicTurnsMachine struct {
	*machine
	turns atomic.Int32
}

func (m *atomicTurnsMachine) Health(d time.Duration) (Health, error) {
	h, err := m.machine.Health(d)
	h.ActiveTurns = int(m.turns.Load())
	return h, err
}

// TestBusyDaemonRollbackKeepsWentBackOutcome: rolling back a failing release
// while the Workspace daemon is busy must clear s.Attempt and keep s.Last as
// ResultBack after the daemon drains, never overwriting it with ResultGood.
func TestBusyDaemonRollbackKeepsWentBackOutcome(t *testing.T) {
	l := newLab(t)
	l.send(l.updater(), "1.0", l.pack("1.0", false, release("1.0")))
	l.judge()
	l.whole("1.0")

	sm := &atomicTurnsMachine{machine: l.m}
	l.m.start(daemonUnit, "/usr/local/bin/repose-workspace")
	l.m.good = func(v string) bool {
		if v == "2.0" {
			sm.turns.Store(1)
			return false
		}
		return true
	}

	u := l.updater()
	u.Sys = sm
	l.send(u, "2.0", l.pack("2.0", false, release("2.0")))

	done := make(chan error, 1)
	go func() { done <- u.Judge() }()

	sawDaemon := false
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if s, err := u.load(); err == nil && s.Phase == layer.PhaseDaemon {
			sawDaemon = true
			if s.Attempt != "" {
				t.Errorf("during PhaseDaemon after rollback: Attempt=%q, want empty", s.Attempt)
			}
			if s.Last == nil || s.Last.Attempt != "a-2.0" || s.Last.Version != "2.0" || s.Last.Result != layer.ResultBack {
				t.Errorf("during PhaseDaemon: Last=%+v, want went_back for a-2.0", s.Last)
			}
			sm.turns.Store(0)
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = u.lock.Close()
	if !sawDaemon {
		t.Fatal("never observed PhaseDaemon on rollback")
	}

	s, _ := u.load()
	if s.Phase != layer.PhaseSettled || s.Good != "1.0" || s.Attempt != "" {
		t.Fatalf("settled state=%+v", s)
	}
	if s.Last == nil || s.Last.Attempt != "a-2.0" || s.Last.Version != "2.0" || s.Last.Result != layer.ResultBack {
		t.Fatalf("after waitDaemon: Last=%+v, want went_back for 2.0 (a-2.0)", s.Last)
	}
}

// guestd hands over where it can. One that cannot is restarted, and so is one
// that a release goes back from: that may be the one that hangs.
func TestGuestdHandsOver(t *testing.T) {
	l := newLab(t)
	restarts := func() int {
		n := 0
		for _, s := range l.m.log {
			if s == "restart "+guestdUnit {
				n++
			}
		}
		return n
	}
	l.send(l.updater(), "2026.2.1", l.pack("2026.2.1", false, release("2026.2.1")))
	l.judge()
	if restarts() != 1 {
		t.Fatal("a guestd from before handovers has to be restarted", l.m.log)
	}
	l.m.takes = true
	l.send(l.updater(), "2026.2.2", l.pack("2026.2.2", false, release("2026.2.2")))
	l.judge()
	if restarts() != 1 || l.read("/usr/local/bin/guestd") != "guestd 2026.2.2" {
		t.Fatal("it was restarted", l.m.log)
	}
	l.m.good = func(v string) bool { return v != "2026.2.3" }
	l.send(l.updater(), "2026.2.3", l.pack("2026.2.3", false, release("2026.2.3")))
	l.judge()
	if restarts() != 2 || l.read("/usr/local/bin/guestd") != "guestd 2026.2.2" {
		t.Fatal("the way back trusted the guestd it goes back from", l.m.log)
	}
	// The next guestd does not run: the old one says so and serves on, and is not
	// restarted onto it, nor on the way back.
	l.m.good, l.m.dud = func(string) bool { return true }, true
	pid := l.m.pids[guestdUnit]
	l.send(l.updater(), "2026.2.4", l.pack("2026.2.4", false, release("2026.2.4")))
	l.judge()
	if restarts() != 2 || l.m.pids[guestdUnit] != pid || l.read("/usr/local/bin/guestd") != "guestd 2026.2.2" {
		t.Fatal("a guestd that served was replaced by one that does not run", l.m.log)
	}
	l.whole("2026.2.2")
}
