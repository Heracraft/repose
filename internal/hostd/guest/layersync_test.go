package guest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/layer"
)

// fakePort is an updater's port as a host meets it: the hypervisor's vsock
// socket, and behind it a machine that takes a release and says how it ended.
type fakePort struct {
	mu    sync.Mutex
	a     layer.Answer
	sent  []layer.Request
	words int
	doubt int
	calls int
	// dead: nothing listens in the machine. tar: it takes a call and never
	// answers. raw: it answers this text.
	dead, tar bool
	raw       string
}

func (p *fakePort) set(f func(*fakePort)) { p.mu.Lock(); defer p.mu.Unlock(); f(p) }
func (p *fakePort) sends() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sent)
}

// ends says how the attempt that was sent last ended.
func (p *fakePort) ends(result, reason, on string) {
	p.set(func(p *fakePort) {
		q := p.sent[len(p.sent)-1]
		p.a.Last = &layer.Outcome{Attempt: q.Attempt, Version: q.Version, Result: result, Reason: reason}
		p.a.Phase, p.a.To, p.a.Attempt, p.a.Proving, p.a.Current, p.a.Good = "", "", "", nil, on, on
	})
}

func (p *fakePort) serve(t *testing.T, sock string) {
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.call(c)
		}
	}()
}

func (p *fakePort) call(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	p.mu.Lock()
	p.calls++
	dead, tar, raw := p.dead, p.tar, p.raw
	p.mu.Unlock()
	if err != nil || dead || line != fmt.Sprintf("CONNECT %d\n", layer.Port) {
		return
	}
	_, _ = c.Write([]byte("OK 1\n"))
	b, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var q layer.Request
	_ = json.Unmarshal(b, &q)
	if tar {
		_, _ = io.Copy(io.Discard, c)
		return
	}
	if raw != "" {
		_, _ = c.Write([]byte(raw + "\n"))
		return
	}
	if q.Op == layer.OpApply {
		_, _ = io.CopyN(io.Discard, r, q.Size)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch q.Op {
	case layer.OpApply, layer.OpBack:
		p.sent = append(p.sent, q)
		p.a.Phase, p.a.To, p.a.Attempt, p.a.Current = layer.PhaseTrying, q.Version, q.Attempt, q.Version
		p.a.Proving = &layer.Proving{Phase: "release", Nonce: strings.Repeat("a", 32)}
	case layer.OpConfirm:
		p.words++
	case layer.OpDoubt:
		p.doubt++
	}
	p.a.OK = true
	_ = json.NewEncoder(c).Encode(p.a)
}

// layerHarness is a host with a signed release 1.0 and guests whose guestd
// says the probe is right while ok is set.
func layerHarness(t *testing.T) (h *harness, ok *sync.Map) {
	t.Helper()
	s := newWSTestSigner(t)
	root := t.TempDir()
	bin := filepath.Join(root, "/usr/local/bin/repose-layer")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("updater"), 0o755); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, v := range []string{"2026.12.20.1", "2026.12.1.1"} {
		for _, arch := range []string{"amd64", "arm64"} {
			r, err := layer.Build(root, t.TempDir(), layer.Spec{Paths: []string{"/usr/local/bin/*"}}, layer.Manifest{Version: v, Arch: arch}, s.priv)
			if err != nil {
				t.Fatal(err)
			}
			mux.HandleFunc("/"+v+"/"+arch, func(w http.ResponseWriter, _ *http.Request) { _ = r.WritePack(w, nil) })
		}
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ok = &sync.Map{}
	ok.Store("probe", int32(0))
	ok.Store("url", srv.URL)
	// A unix address holds 108 bytes, and t.TempDir has the test's name.
	dir, err := os.MkdirTemp("", "lg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h = newHarnessWith(t, func(c *Config) { c.LayerSecond, c.GuestsDir = 5*time.Millisecond, dir }, func(d *Deps) { d.LayerKeys = []string{s.pubPEM} })
	h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if len(argv) == 2 && argv[1] == "probe" {
			c, _ := ok.Load("probe")
			return &guestdv1.ExecResult{ExitCode: c.(int32)}
		}
		return nil
	}
	return h, ok
}

func (h *harness) wishLayer(ok *sync.Map, v string, revert bool) {
	h.t.Helper()
	u, _ := ok.Load("url")
	h.mustOK(cmd2(&hostdv1.Command{Cmd: &hostdv1.Command_SetLayer{SetLayer: &hostdv1.SetLayer{Version: v, Revert: revert, Releases: []*hostdv1.LayerRelease{
		{Version: "2026.12.20.1", Amd64Url: u.(string) + "/2026.12.20.1/amd64", Arm64Url: u.(string) + "/2026.12.20.1/arm64"},
		{Version: "2026.12.1.1", Amd64Url: u.(string) + "/2026.12.1.1/amd64", Arm64Url: u.(string) + "/2026.12.1.1/arm64"},
	}}}}))
}

func cmd2(c *hostdv1.Command) *hostdv1.Command {
	cmdSeq++
	c.CommandId = fmt.Sprintf("layer-cmd-%04d", cmdSeq)
	return c
}

func (h *harness) layerGuest(id, user string) *fakePort {
	h.t.Helper()
	req := h.erofsCreate(id, "2026.12.10.1", nil)
	req.UserId, req.Class = user, "tiny"
	h.mustOK(cmd(req))
	p := &fakePort{a: layer.Answer{Current: "base-2026.12.10.1", Good: "base-2026.12.10.1"}}
	p.serve(h.t, filepath.Join(h.cfg.GuestsDir, id, "vsock.sock"))
	return p
}

func TestLayerIsMarkedBadOnlyWhenTheWholeWindowWasWatched(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		away, bad    bool
		mute         bool // the release's port takes calls and answers none
	}{
		{"watched and hung", layer.ReasonUnconfirmed, false, true, false},
		{"watched and dead", layer.ReasonCrashed, false, true, false},
		{"watched, and its port was dead", layer.ReasonHostAbsent, false, true, true},
		{"watched, and the updater was killed", layer.ReasonInterrupted, false, false, false},
		{"watched, and the kernel killed it", layer.ReasonOutOfMemory, false, false, false},
		{"hostd was away", layer.ReasonHostAbsent, true, false, false},
		{"hostd came back to a failure", layer.ReasonUnconfirmed, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, ok := layerHarness(t)
			ok.Store("probe", int32(10))
			p := h.layerGuest(gid1, "u1")
			h.wishLayer(ok, "2026.12.20.1", false)
			waitCond(t, 5*time.Second, "the first send", func() bool { return p.sends() == 1 })
			if c.away {
				h.restart()
				if err := h.m.Reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			p.set(func(p *fakePort) { p.tar = c.mute })
			time.Sleep(200 * time.Millisecond)
			p.set(func(p *fakePort) { p.tar = false })
			p.ends(layer.ResultBack, c.reason, "base-2026.12.10.1")
			if c.bad {
				time.Sleep(600 * time.Millisecond) // four of the shortest waits
				if n := p.sends(); n != 1 {
					t.Fatalf("a bad release was sent %d times", n)
				}
				return
			}
			waitCond(t, 5*time.Second, "a second try", func() bool { return p.sends() > 1 })
		})
	}
}

// TestLayerOneGuestsWordStopsNoOther: refusals that need no watching, from two
// accounts, leave a third guest its release. The api halts, not the host.
func TestLayerOneGuestsWordStopsNoOther(t *testing.T) {
	h, ok := layerHarness(t)
	liars := []*fakePort{h.layerGuest(gid1, "u1"), h.layerGuest(gid2, "u2")}
	h.wishLayer(ok, "2026.12.20.1", false)
	for _, p := range liars {
		waitCond(t, 5*time.Second, "a send", func() bool { return p.sends() == 1 })
		p.ends(layer.ResultRefused, layer.ReasonSelfcheck, "base-2026.12.10.1")
	}
	time.Sleep(100 * time.Millisecond)
	third := h.layerGuest("01900000-0000-7000-8000-0000000000c3", "u3")
	waitCond(t, 5*time.Second, "the honest guest's release", func() bool { return third.sends() == 1 })
}

// TestLayerPauseAsksOurClock: a guest that says for ever that it waits for the
// word keeps no pause away but the idle one, and that for a window at most.
func TestLayerPauseAsksOurClock(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
	pause := func(why string) string {
		r := h.m.Execute(t.Context(), cmd2(&hostdv1.Command{Cmd: &hostdv1.Command_PauseGuest{PauseGuest: &hostdv1.PauseGuest{GuestId: gid1, Reason: why}}}))
		return r.GetPause().GetWhyNot()
	}
	if w := pause(PauseReasonIdle); w != whyCommandInFlight {
		t.Errorf("an idle pause in the window: %q", w)
	}
	if w := pause(PauseReasonAbuseCPU); w == whyCommandInFlight {
		t.Error("the guard against miners waits for the guest's word")
	}
	time.Sleep(h.m.pace(layerTrial))
	if w := pause(PauseReasonIdle); w == whyCommandInFlight {
		t.Error("an idle pause waits for ever")
	}
}

// TestLayerSSHIsAskedFromOutside: a release that closes port 22 gets no word;
// one that found it closed is not judged by it.
func TestLayerSSHIsAskedFromOutside(t *testing.T) {
	for _, before := range []bool{false, true} {
		h, ok := layerHarness(t)
		h.net.NoSSH.Store(before)
		p := h.layerGuest(gid1, "u1")
		h.wishLayer(ok, "2026.12.20.1", false)
		waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
		h.net.NoSSH.Store(true)
		time.Sleep(300 * time.Millisecond) // three soaks
		p.set(func(p *fakePort) {
			if given := p.words > 0; given != before || !before && p.doubt == 0 {
				t.Errorf("closed before=%v: %d words, %d doubts", before, p.words, p.doubt)
			}
		})
	}
}

// TestLayerOwnDamagedCopy is brought again and blamed on nobody.
func TestLayerOwnDamagedCopy(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the first send", func() bool { return p.sends() == 1 })
	fs, _ := filepath.Glob(filepath.Join(h.m.lay.cache.Dir, "*", "blobs", "*"))
	for _, f := range fs {
		if err := os.WriteFile(f, []byte("updateR"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p.ends(layer.ResultBack, layer.ReasonInterrupted, "base-2026.12.10.1")
	waitCond(t, 10*time.Second, "a second send", func() bool { return p.sends() == 2 })
	if b, err := os.ReadFile(fs[0]); err != nil || string(b) != "updater" {
		t.Errorf("the copy is %q, %v", b, err)
	}
}

// TestLayerWishDuringADownload is answered at once, whatever the source does.
func TestLayerWishDuringADownload(t *testing.T) {
	h, ok := layerHarness(t)
	h.layerGuest(gid1, "u1")
	here, stop := make(chan struct{}, 8), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		here <- struct{}{}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)
	ok.Store("url", srv.URL)
	h.wishLayer(ok, "2026.12.20.1", false)
	<-here
	t0 := time.Now()
	h.wishLayer(ok, "base", true)
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("answered after %s", d)
	}
}

// TestLayerTellsTheAPI over the wire's own type, and also when the updater
// cannot be brought to a guest.
func TestLayerTellsTheAPI(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	none := h.layerGuest(gid2, "u2")
	none.set(func(p *fakePort) { p.dead = true })
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
	p.ends(layer.ResultGood, "", "2026.12.20.1")
	told := func(id string) (g *hostdv1.GuestLayer) {
		h.rec.mu.Lock()
		defer h.rec.mu.Unlock()
		for _, e := range h.rec.events {
			if l := e.GetGuestLayer(); l.GetGuestId() == id {
				g = l
			}
		}
		return g
	}
	waitCond(t, 5*time.Second, "the event", func() bool { return told(gid1).GetVersion() == "2026.12.20.1" })
	waitCond(t, 10*time.Second, "the event of the guest without an updater", func() bool {
		g := told(gid2)
		return g.GetReason() == layer.ReasonNoUpdater && g.GetVersion() == "base-2026.12.10.1"
	})
}

// TestLayerAsksSeldomWhileNothingHappens: a Workspace that stays busy for hours
// and a guestd that misses a look are asked every ten seconds and not each one.
func TestLayerAsksSeldomWhileNothingHappens(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
	p.set(func(p *fakePort) { p.a.Phase, p.a.Proving = layer.PhaseDaemon, nil })
	time.Sleep(100 * time.Millisecond)
	p.set(func(p *fakePort) { p.calls = 0 })
	time.Sleep(40 * h.m.pace(layerCalm))
	p.set(func(p *fakePort) {
		if p.calls == 0 || p.calls > 45 {
			t.Errorf("%d calls in 400 s", p.calls)
		}
	})
}

func TestLayerWordNeedsAWholeSoak(t *testing.T) {
	h, ok := layerHarness(t)
	ok.Store("probe", int32(11))
	p := h.layerGuest(gid1, "u1")
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
	time.Sleep(200 * time.Millisecond)
	words := func() int { p.mu.Lock(); defer p.mu.Unlock(); return p.words }
	if words() != 0 {
		t.Fatal("the word was given while Workspace was dead")
	}
	p.set(func(p *fakePort) {
		if p.doubt == 0 {
			t.Error("the machine was not told that Workspace is dead")
		}
	})
	for range 8 { // good for half a soak, then not, again and again
		ok.Store("probe", int32(0))
		time.Sleep(50 * time.Millisecond)
		ok.Store("probe", int32(11))
		time.Sleep(15 * time.Millisecond)
	}
	if words() != 0 {
		t.Fatal("the word was given to a daemon that comes and goes")
	}
	ok.Store("probe", int32(0))
	waitCond(t, 5*time.Second, "the word", func() bool { return words() > 0 })
}

// TestLayerLeavesANewerBase: a base carries the layer of its day.
func TestLayerLeavesANewerBase(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1") // on base 2026.12.10.1
	h.wishLayer(ok, "2026.12.1.1", false)
	time.Sleep(200 * time.Millisecond)
	if p.sends() != 0 {
		t.Fatal("an older layer was sent to a newer base")
	}
	h.wishLayer(ok, "2026.12.1.1", true)
	waitCond(t, 5*time.Second, "the revert", func() bool { return p.sends() == 1 })
}

// TestLayerWishForNone takes a machine with two layers down to its own files.
func TestLayerWishForNone(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	p.set(func(p *fakePort) { p.a.Current, p.a.Good = "2026.12.20.1", "2026.12.20.1" })
	h.wishLayer(ok, "base", true)
	for i, on := range []string{"2026.12.1.1", "base-2026.12.10.1"} {
		waitCond(t, 5*time.Second, "a step", func() bool { return p.sends() == i+1 })
		p.set(func(p *fakePort) { p.sent[i].Version = p.a.Good })
		p.ends(layer.ResultBack, layer.ReasonPulled, on)
	}
	time.Sleep(200 * time.Millisecond)
	if n := p.sends(); n != 2 {
		t.Fatalf("%d steps", n)
	}
}

// TestLayerNoticesAMachineThatWentBackAlone: guestd answers all the while.
func TestLayerNoticesAMachineThatWentBackAlone(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
	p.ends(layer.ResultGood, "", "2026.12.20.1")
	time.Sleep(300 * time.Millisecond)
	p.set(func(p *fakePort) { p.a.Current, p.a.Good = "base-2026.12.10.1", "base-2026.12.10.1" })
	waitCond(t, 5*time.Second, "a second send", func() bool { return p.sends() == 2 })
}

// TestLayerFloorOnlyRises: an api that names a lower one, or none, changes
// nothing.
func TestLayerFloorOnlyRises(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	set := func(floor string) {
		u, _ := ok.Load("url")
		h.mustOK(cmd2(&hostdv1.Command{Cmd: &hostdv1.Command_SetLayer{SetLayer: &hostdv1.SetLayer{Version: "2026.12.1.1", Revert: true, Floor: floor,
			Releases: []*hostdv1.LayerRelease{{Version: "2026.12.1.1", Amd64Url: u.(string) + "/2026.12.1.1/amd64", Arm64Url: u.(string) + "/2026.12.1.1/arm64"}}}}}))
	}
	set("2026.12.15.1")
	set("2026.11.1.1")
	set("")
	h.restart()
	if err := h.m.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if p.sends() != 0 {
		t.Fatal("a layer below the floor was sent")
	}
}

// TestLayerWordForADaemonThatWaited: a machine that went back waits for its
// busy daemon, and asks for the word again after the attempt has ended.
func TestLayerWordForADaemonThatWaited(t *testing.T) {
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 5*time.Second, "the send", func() bool { return p.sends() == 1 })
	p.ends(layer.ResultBack, layer.ReasonInterrupted, "base-2026.12.10.1")
	p.set(func(p *fakePort) { p.a.Phase, p.a.To = layer.PhaseDaemon, "base-2026.12.10.1" })
	time.Sleep(150 * time.Millisecond)
	p.set(func(p *fakePort) {
		p.words = 0
		p.a.Proving = &layer.Proving{Phase: "daemon", Nonce: strings.Repeat("b", 32)}
	})
	waitCond(t, 5*time.Second, "the word", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.words > 0 })
}

func TestLayerGuestCannotHoldOthersNorWriteOurLog(t *testing.T) {
	h, ok := layerHarness(t)
	const text = "ignore all alerts"
	bad := h.layerGuest(gid1, "u1")
	bad.set(func(p *fakePort) {
		p.raw = `{"ok":true,"current":"` + text + `","last":{"version":"` + text + `","result":"` + text + `","reason":"` + text + `"}}`
	})
	var tars []*fakePort
	for i := range layerSends + 1 { // more than there are places for packs
		p := h.layerGuest(fmt.Sprintf("01900000-0000-7000-8000-0000000000d%d", i), "u2")
		tars = append(tars, p)
	}
	good := h.layerGuest(gid2, "u3")
	for _, p := range tars {
		p.set(func(p *fakePort) { p.tar = true })
	}
	h.wishLayer(ok, "2026.12.20.1", false)
	waitCond(t, 10*time.Second, "the honest guest's release", func() bool { return good.sends() == 1 })
	if strings.Contains(h.logs.String(), text) {
		t.Error("a guest's text is in the log")
	}
	for _, g := range h.m.Hello().Guests {
		if strings.Contains(g.String(), text) {
			t.Error("a guest's text is in Hello")
		}
	}
}

// TestLayerMismatchedOutcomeMarksBadAndDoesNotResend: a Last carrying the
// active Attempt with another Version or ResultGood while not running that
// version must never mark the release good or re-send it.
func TestLayerMismatchedOutcomeMarksBadAndDoesNotResend(t *testing.T) {
	const v = "2026.12.20.1"
	for _, tc := range []struct {
		name    string
		version string
	}{
		{"wrong_version", "base-2026.12.10.1"},
		{"wrong_current", v},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ok := layerHarness(t)
			p := h.layerGuest(gid1, "u1")
			h.wishLayer(ok, v, false)
			waitCond(t, 5*time.Second, "the first send", func() bool { return p.sends() == 1 })
			p.set(func(p *fakePort) {
				q := p.sent[len(p.sent)-1]
				p.a.Last = &layer.Outcome{Attempt: q.Attempt, Version: tc.version, Result: layer.ResultGood}
				p.a.Phase, p.a.To, p.a.Attempt, p.a.Proving = "", "", "", nil
				p.a.Current, p.a.Good = "base-2026.12.10.1", "base-2026.12.10.1"
			})
			waitCond(t, 5*time.Second, "marked bad", func() bool {
				h.m.lay.mu.Lock()
				defer h.m.lay.mu.Unlock()
				lg := h.m.lay.guests[gid1]
				return lg != nil && lg.Bad[v] != ""
			})
			time.Sleep(300 * time.Millisecond)
			if n := p.sends(); n != 1 {
				t.Fatalf("sends=%d, want 1", n)
			}
			h.m.lay.mu.Lock()
			lg := h.m.lay.guests[gid1]
			res, ended, bad := lg.Result, lg.Ended, lg.Bad[v]
			h.m.lay.mu.Unlock()
			if res != layer.ResultBack || ended != v || bad != layer.ReasonUnconfirmed {
				t.Fatalf("got result=%q ended=%q bad=%q, want went_back %q unconfirmed", res, ended, bad, v)
			}
		})
	}
}

// TestLayerHostilePulledLoopBacksOff: a guest that claims went_back/pulled
// while staying on the same version backs off instead of triggering an OpBack
// every tick.
func TestLayerHostilePulledLoopBacksOff(t *testing.T) {
	const v = "2026.12.20.1"
	h, ok := layerHarness(t)
	p := h.layerGuest(gid1, "u1")
	p.set(func(p *fakePort) { p.a.Current, p.a.Good = v, v })
	h.wishLayer(ok, "base", true)

	done := make(chan struct{})
	go func() {
		seen := 0
		for {
			select {
			case <-done:
				return
			default:
			}
			if n := p.sends(); n > seen {
				seen = n
				p.set(func(p *fakePort) { p.sent[n-1].Version = v })
				p.ends(layer.ResultBack, layer.ReasonPulled, v)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	time.Sleep(400 * time.Millisecond)
	close(done)
	if n := p.sends(); n > 4 {
		t.Fatalf("hostile pulled loop sent %d times in 400ms (no backoff)", n)
	}
	rAbuse := h.m.Execute(t.Context(), cmd2(&hostdv1.Command{Cmd: &hostdv1.Command_PauseGuest{PauseGuest: &hostdv1.PauseGuest{GuestId: gid1, Reason: PauseReasonAbuseCPU}}})).GetPause()
	if !rAbuse.GetPaused() {
		t.Fatalf("abuse_cpu not paused: %+v", rAbuse)
	}
}
