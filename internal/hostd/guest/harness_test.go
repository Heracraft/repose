package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/ch"
	fakeguestd "github.com/heracraft/repose/internal/hostd/fakeguestd"
	"github.com/heracraft/repose/internal/hostd/gcroot"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/metrics"
	"github.com/heracraft/repose/internal/hostd/mount"
	hnet "github.com/heracraft/repose/internal/hostd/net"
	"github.com/heracraft/repose/internal/hostd/nixbuild"
	"github.com/heracraft/repose/internal/hostd/snapshot"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/storeview"
	"github.com/heracraft/repose/internal/hostd/systemd"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/obs"
)

type recorder struct {
	mu      sync.Mutex
	results []*hostdv1.Result
	events  []*hostdv1.Event
	samples []*hostdv1.Samples
	logs    []string
	logSeq  map[string][]string // command id -> "seq line"
}

func (r *recorder) Result(res *hostdv1.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results = append(r.results, res)
}
func (r *recorder) Event(ev *hostdv1.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}
func (r *recorder) GuestEvent(ev *hostdv1.Event) bool {
	r.Event(ev)
	return true
}
func (r *recorder) Samples(s *hostdv1.Samples) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, s)
}
func (r *recorder) BuildLog(commandID string, seq uint64, line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, line)
	if r.logSeq == nil {
		r.logSeq = map[string][]string{}
	}
	r.logSeq[commandID] = append(r.logSeq[commandID], fmt.Sprintf("%d %s", seq, line))
}
func (r *recorder) states(guestID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.events {
		if s := e.GetGuestStateChanged(); s != nil && s.GuestId == guestID {
			out = append(out, s.State)
		}
	}
	return out
}
func (r *recorder) warnings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.events {
		if w := e.GetHostWarning(); w != nil {
			out = append(out, w.Kind)
		}
	}
	return out
}

type harness struct {
	metrics *metrics.M
	t       *testing.T
	m       *Manager
	st      *state.DB
	lvm     *lvm.Fake
	mount   *mount.Fake
	view    *storeview.Fake
	net     *hnet.Fake
	sd      *systemd.Fake
	chc     *ch.Fake
	nix     *nixbuild.Fake
	blob    *snapshot.MemBlob
	stream  *snapshot.FakeStreamer
	rec     *recorder
	roots   gcroot.Roots
	closure string
	sockDir string
	mu      sync.Mutex
	guestds map[string]*fakeguestd.Server
	gopts   fakeguestd.Options
	cgWait  atomic.Uint64 // every guest unit's cpu.pressure some total
	noBoot  map[string]bool
	// badClosure makes a boot of that closure print the console text and
	// never answer, as a guest that fails in stage 1 does (I-590).
	badClosure map[string]string
	cfg        Config
	logs       lockedBuffer // every line the manager logged, JSON
	// images is the erofs base image cache; srcDir holds the bundles
	// baseImage publishes as file:// URLs. lastRoot and applied are
	// each erofs guest's last booted rootfs and last applied menu, so the
	// next boot's fake sees what its volume would hold.
	images   *baseimg.Cache
	srcDir   string
	lastRoot map[string]string
	applied  map[string][]byte
}

// lockedBuffer is a bytes.Buffer the manager's goroutines may write at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b = append(l.b, p...)
	return len(p), nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

const (
	gid1 = "0192f0a1-1111-7000-8000-000000000001"
	gid2 = "0192f0a2-2222-7000-8000-000000000002"
)

func fakeClosure(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	c := filepath.Join(dir, name)
	if err := os.MkdirAll(c, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "bzImage"), []byte("k"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "initrd.img"), []byte("i"), 0o644)
	_ = os.Symlink(filepath.Join(dir, "bzImage"), filepath.Join(c, "kernel"))
	_ = os.Symlink(filepath.Join(dir, "initrd.img"), filepath.Join(c, "initrd"))
	_ = os.WriteFile(filepath.Join(c, "init"), []byte("#!"), 0o755)
	_ = os.WriteFile(filepath.Join(c, "kernel-params"), []byte("loglevel=4\n"), 0o644)
	return c
}

func newHarness(t *testing.T, mut func(*Config)) *harness {
	t.Helper()
	return newHarnessWith(t, mut, nil)
}

// newHarnessWith is newHarness with the Deps open to a test: a host with
// the Nix machinery off sets Nix, View and Roots to their zero values
// (DECISIONS I-1484).
func newHarnessWith(t *testing.T, mut func(*Config), dmut func(*Deps)) *harness {
	t.Helper()
	h := &harness{t: t, guestds: map[string]*fakeguestd.Server{}, noBoot: map[string]bool{}, badClosure: map[string]string{}}
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	h.st = st
	h.lvm = lvm.NewFake()
	h.mount = mount.NewFake()
	h.view = storeview.NewFake()
	h.net = hnet.NewFake()
	h.sd = systemd.NewFake()
	h.chc = &ch.Fake{}
	h.closure = fakeClosure(t, "nixos-system-v1")
	h.nix = &nixbuild.Fake{Closure: h.closure, ClosureBytes: 1 << 30}
	h.blob = snapshot.NewMemBlob()
	h.stream = &snapshot.FakeStreamer{LVM: h.lvm}
	h.rec = &recorder{}
	h.roots = gcroot.Roots{Dir: filepath.Join(t.TempDir(), "gcroots")}
	// Not t.TempDir: its path holds the test's name, and a long name
	// took the guestd socket past the 108 bytes a unix address has.
	sockDir, err := os.MkdirTemp("", "gd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	h.sockDir = sockDir
	// A guest the idle pause may take is one nobody is using: hostd reads
	// a fresh sample before it pauses and refuses `in_use` on a session
	// that appeared since the api's own read (DECISIONS I-818), and the
	// fake's canned sample is a machine in use (one ssh session, one tmux
	// client, an agent working). Tests that want the busy sample set
	// h.gopts.Sample themselves before create.
	h.gopts = fakeguestd.Options{FreezeWatchdog: time.Second, Sample: idleSample()}
	// A guest@ unit starting means the guest boots: a fake guestd appears.
	h.sd.OnRun = func(unit string, argv []string) error {
		if !strings.HasPrefix(unit, "guest@") {
			return nil
		}
		id := strings.TrimPrefix(unit, "guest@")
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.noBoot[id] {
			return nil
		}
		joined := strings.Join(argv, " ")
		for closure, console := range h.badClosure {
			if strings.Contains(joined, closure+"/") {
				f, err := os.OpenFile(filepath.Join(h.cfg.GuestsDir, id, "console.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				_, _ = f.WriteString(console)
				return f.Close()
			}
		}
		opts := h.gopts
		// An erofs guest's fake is an erofs guestd (DECISIONS I-1460);
		// the menu it applied lives on its volume across boots, and a
		// boot on another base than the last finds the initramfs's
		// .base-upgraded marker (I-1482).
		if root := rootImage(argv); root == "" && slices.Contains(argv, "--restore") && h.lastRoot[id] != "" {
			// An unparked erofs guest: its devices come from the image.
			opts.Erofs = true
			opts.AppliedMenu = h.applied[id]
		} else if root != "" {
			opts.Erofs = true
			if prev := h.lastRoot[id]; prev != "" && prev != root {
				opts.BaseUpgraded = true
			}
			if h.lastRoot == nil {
				h.lastRoot = map[string]string{}
			}
			h.lastRoot[id] = root
			opts.AppliedMenu = h.applied[id]
		}
		if old := h.guestds[id]; old != nil {
			if opts.Erofs && h.lastRoot[id] != "" {
				opts.AppliedMenu = old.Applied()
			}
			_ = old.Close()
		}
		srv, err := fakeguestd.Listen(filepath.Join(h.sockDir, id+".sock"), opts)
		if err != nil {
			return err
		}
		h.guestds[id] = srv
		srv.OnShutdown(func() { h.sd.Exit(unit, 0) })
		return nil
	}
	h.sd.OnStop = func(unit string) {
		if !strings.HasPrefix(unit, "guest@") {
			return
		}
		id := strings.TrimPrefix(unit, "guest@")
		h.mu.Lock()
		defer h.mu.Unlock()
		if old := h.guestds[id]; old != nil {
			if h.applied == nil {
				h.applied = map[string][]byte{}
			}
			h.applied[id] = old.Applied()
			_ = old.Close()
			delete(h.guestds, id)
		}
	}
	cfg := Config{
		HostID: "host-1", GuestsDir: filepath.Join(t.TempDir(), "guests"), UsersDir: filepath.Join(t.TempDir(), "users"), GuestCIDR: "10.64.4.0/22",
		TotalMemBytes: 64 << 30, HostReserveBytes: 8 << 30, ReadyTimeout: 3 * time.Second,
		GuestdRetry: 30 * time.Millisecond, GuestdLostAfter: 300 * time.Millisecond, UnitPoll: 30 * time.Millisecond,
		// The hostd and virtiofsd accounts do not exist on a dev box; the
		// chowns then target the test's own ids, which is allowed unprivileged.
		Lookup: func(string) (int, int, error) { return os.Getuid(), os.Getgid(), nil },
	}
	if mut != nil {
		mut(&cfg)
	}
	h.cfg = cfg
	// The strict test logger: every line the manager writes during these
	// tests must name an event and carry no never-log field
	// (docs/workstreams/10-observability.md §5).
	logger := obs.NewTestLogger(t, obs.ComponentHostd, &h.logs)
	h.metrics = metrics.New()
	h.srcDir = t.TempDir()
	h.images = &baseimg.Cache{Dir: filepath.Join(t.TempDir(), "images"), Arch: "x86_64", Store: st, RetryWait: time.Millisecond}
	d := Deps{
		State: st, LVM: harnessLVM(h), Mount: h.mount, View: h.view, Net: h.net, Systemd: h.sd, CH: h.chc, Nix: h.nix, Roots: h.roots, Images: h.images, Blob: h.blob,
		Stream: h.stream, Emit: h.rec, Metrics: h.metrics, Log: logger,
		// The session's phase deadlines come from the same config the
		// manager reports them from, as app.go builds them, so a test
		// that shortens one actually cuts the call (DECISIONS I-1408).
		Guestd: vsockclient.UnixDialer{
			Path:     func(tg vsockclient.Target) string { return filepath.Join(h.sockDir, tg.GuestID+".sock") },
			Timeouts: vsockclient.Timeouts{Paths: cfg.PathsTimeout, Setup: cfg.SetupTimeout},
		},
		MemInfo: func() (uint64, uint64, error) { return 64 << 30, 40 << 30, nil },
		Load1:   func() float64 { return 0.5 },
		CgroupCPUPressure: func(cg string) (uint64, error) {
			if cg == "" {
				return 0, errors.New("no cgroup")
			}
			return h.cgWait.Load(), nil
		},
	}
	if dmut != nil {
		dmut(&d)
	}
	m, err := New(cfg, d)
	if err != nil {
		t.Fatal(err)
	}
	if h.images != nil {
		h.images.Refs = m.BaseRefs
	}
	m.Run()
	h.m = m
	t.Cleanup(func() {
		m.Close()
		h.mu.Lock()
		for _, s := range h.guestds {
			_ = s.Close()
		}
		h.mu.Unlock()
		_ = st.Close()
	})
	return h
}

// realLVM, set by the hostbench host check, gives the harness's Manager
// a real volume group in place of the fake.
var realLVM lvm.LVM

func harnessLVM(h *harness) lvm.LVM {
	if realLVM != nil {
		return realLVM
	}
	return h.lvm
}

func (h *harness) guestd(id string) *fakeguestd.Server {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.guestds[id]
}

var cmdSeq int

func cmd(c any) *hostdv1.Command {
	cmdSeq++
	out := &hostdv1.Command{CommandId: fmt.Sprintf("cmd-%04d", cmdSeq)}
	switch v := c.(type) {
	case *hostdv1.CreateGuest:
		out.Cmd = &hostdv1.Command_CreateGuest{CreateGuest: v}
	case *hostdv1.StartGuest:
		out.Cmd = &hostdv1.Command_StartGuest{StartGuest: v}
	case *hostdv1.StopGuest:
		out.Cmd = &hostdv1.Command_StopGuest{StopGuest: v}
	case *hostdv1.DestroyGuest:
		out.Cmd = &hostdv1.Command_DestroyGuest{DestroyGuest: v}
	case *hostdv1.ResizeVolume:
		out.Cmd = &hostdv1.Command_ResizeVolume{ResizeVolume: v}
	case *hostdv1.Build:
		out.Cmd = &hostdv1.Command_Build{Build: v}
	case *hostdv1.ApplyConfig:
		out.Cmd = &hostdv1.Command_ApplyConfig{ApplyConfig: v}
	case *hostdv1.Snapshot:
		out.Cmd = &hostdv1.Command_Snapshot{Snapshot: v}
	case *hostdv1.Restore:
		out.Cmd = &hostdv1.Command_Restore{Restore: v}
	case *hostdv1.UpdateSecrets:
		out.Cmd = &hostdv1.Command_UpdateSecrets{UpdateSecrets: v}
	case *hostdv1.SetPrincipals:
		out.Cmd = &hostdv1.Command_SetPrincipals{SetPrincipals: v}
	case *hostdv1.Exec:
		out.Cmd = &hostdv1.Command_Exec{Exec: v}
	case *hostdv1.Drain:
		out.Cmd = &hostdv1.Command_Drain{Drain: v}
	case *hostdv1.AnswerQuestion:
		out.Cmd = &hostdv1.Command_AnswerQuestion{AnswerQuestion: v}
	case *hostdv1.SayToAgent:
		out.Cmd = &hostdv1.Command_SayToAgent{SayToAgent: v}
	case *hostdv1.SetTriggers:
		out.Cmd = &hostdv1.Command_SetTriggers{SetTriggers: v}
	case *hostdv1.RunTrigger:
		out.Cmd = &hostdv1.Command_RunTrigger{RunTrigger: v}
	case *hostdv1.PauseGuest:
		out.Cmd = &hostdv1.Command_PauseGuest{PauseGuest: v}
	case *hostdv1.FreezeGuest:
		out.Cmd = &hostdv1.Command_FreezeGuest{FreezeGuest: v}
	case *hostdv1.WakeGuest:
		out.Cmd = &hostdv1.Command_WakeGuest{WakeGuest: v}
	case *hostdv1.DeleteSnapshot:
		out.Cmd = &hostdv1.Command_DeleteSnapshot{DeleteSnapshot: v}
	}
	return out
}

func createReq(id string) *hostdv1.CreateGuest {
	return &hostdv1.CreateGuest{
		ProjectId: "proj-" + id[:8], GuestId: id, Class: "large", VolumeBytes: 40 << 30, SystemClosure: "",
		Secrets: []*hostdv1.Secret{{Name: "API_KEY", Value: []byte("s3cret")}}, Env: map[string]string{"TZ": "Europe/Paris", "LANG": "C.UTF-8"},
		SshCaPub: "ssh-ed25519 AAAA ca", Principals: []string{"proj-" + id[:8]}, HostKey: []byte("hostkey"), HostCert: []byte("hostcert"),
		UserId: "user-1", ProjectSlug: "todo-app", RemoteUrl: "git@github.com:a/b.git",
	}
}

func (h *harness) run(c *hostdv1.Command) *hostdv1.Result {
	h.t.Helper()
	res := h.m.Execute(context.Background(), c)
	if res == nil {
		h.t.Fatalf("command %s ignored", c.CommandId)
	}
	return res
}

func (h *harness) mustOK(c *hostdv1.Command) *hostdv1.Result {
	h.t.Helper()
	res := h.run(c)
	if !res.Ok {
		h.t.Fatalf("%s failed: %s: %s", Kind(c), res.Error.Code, res.Error.Message)
	}
	return res
}

func (h *harness) mustFail(c *hostdv1.Command, code string) *hostdv1.Result {
	h.t.Helper()
	res := h.run(c)
	if res.Ok {
		h.t.Fatalf("%s succeeded, expected %s", Kind(c), code)
	}
	if res.Error.Code != code {
		h.t.Fatalf("%s: code %s (%s), expected %s", Kind(c), res.Error.Code, res.Error.Message, code)
	}
	return res
}

func (h *harness) create(id string) *hostdv1.Result {
	h.t.Helper()
	req := createReq(id)
	req.SystemClosure = h.closure
	return h.mustOK(cmd(req))
}

// restart models hostd coming back: a new Manager with a new registry
// over the same state, host and fakes. Reconcile is the caller's, since
// what it settles is often what the test is about.
func (h *harness) restart() {
	h.t.Helper()
	h.m.Close()
	d := h.m.d
	d.Metrics = metrics.New()
	h.metrics = d.Metrics
	m2, err := New(h.cfg, d)
	if err != nil {
		h.t.Fatal(err)
	}
	m2.Run()
	h.t.Cleanup(m2.Close)
	h.m = m2
}

func (h *harness) guest(id string) *state.Guest {
	h.t.Helper()
	g, err := h.st.GetGuest(id)
	if err != nil {
		h.t.Fatalf("guest %s: %v", id, err)
	}
	return g
}

func (h *harness) waitState(id, want string) {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if g, err := h.st.GetGuest(id); err == nil && g.State == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	g, _ := h.st.GetGuest(id)
	h.t.Fatalf("guest %s never reached %s (now %v)", id, want, g)
}

func clone(c *hostdv1.Command) *hostdv1.Command { return proto.Clone(c).(*hostdv1.Command) }

// idleSample is a guest nobody is using: no session, no tmux client, an
// agent sitting at its prompt. It is what the pause rule's own terms
// describe, so it is the harness default (DECISIONS I-818).
func idleSample() *guestdv1.SampleResult {
	return &guestdv1.SampleResult{
		Signals: &hostdv1.GuestSignals{GuestdOk: true,
			Agents: []*hostdv1.AgentProc{{Agent: "claude", TmuxWindow: "claude", State: "idle"}}},
	}
}

// rootImage is the rootfs.erofs path on a rendered argv, "" for a Nix
// guest's.
func rootImage(argv []string) string {
	for i, a := range argv {
		if a == "--disk" && i+1 < len(argv) && strings.HasSuffix(argv[i+1], ",id=vda") {
			return strings.TrimPrefix(strings.Split(argv[i+1], ",")[0], "path=")
		}
	}
	return ""
}

// baseImage publishes a bundle for version under the harness's source
// directory and returns its BaseImage with file:// URLs and digests, as
// the api would send it.
func (h *harness) baseImage(version string) *hostdv1.BaseImage {
	h.t.Helper()
	dir := filepath.Join(h.srcDir, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	bi := &hostdv1.BaseImage{Version: version, KernelVersion: "6.8.0-generic"}
	for _, f := range []struct {
		name     string
		url, sum *string
	}{{"vmlinuz", &bi.KernelUrl, &bi.KernelSha256}, {"initramfs.img", &bi.InitramfsUrl, &bi.InitramfsSha256}, {"rootfs.erofs", &bi.Url, &bi.Sha256}} {
		b := []byte(f.name + " of " + version)
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			h.t.Fatal(err)
		}
		s := sha256.Sum256(b)
		*f.url, *f.sum = "file://"+p, hex.EncodeToString(s[:])
	}
	return bi
}

// erofsCreate is createReq for an erofs guest on base version.
func (h *harness) erofsCreate(id, version string, menu *hostdv1.MenuSpec) *hostdv1.CreateGuest {
	req := createReq(id)
	req.BaseImage = h.baseImage(version)
	req.Menu = menu
	return req
}
