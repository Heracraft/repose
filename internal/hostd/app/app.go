// Package app wires hostd together: identity, state, the guest Manager,
// the api stream, the samples loop, certificate rotation, metrics, console
// capture and the operator control socket.
package app

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"github.com/google/uuid"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"golang.org/x/crypto/ssh"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hostd/basedisk"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/ch"
	"github.com/heracraft/repose/internal/hostd/console"
	"github.com/heracraft/repose/internal/hostd/control"
	"github.com/heracraft/repose/internal/hostd/cpureset"
	"github.com/heracraft/repose/internal/hostd/gcroot"
	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/hostfiles"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/localedge"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/metrics"
	"github.com/heracraft/repose/internal/hostd/mount"
	hnet "github.com/heracraft/repose/internal/hostd/net"
	"github.com/heracraft/repose/internal/hostd/nixbuild"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/register"
	"github.com/heracraft/repose/internal/hostd/shell"
	"github.com/heracraft/repose/internal/hostd/snapshot"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/storeview"
	"github.com/heracraft/repose/internal/hostd/stream"
	"github.com/heracraft/repose/internal/hostd/systemd"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/hostd/workspaceimg"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/obs/instrument"
)

// Options are the daemon's flags.
type Options struct {
	Version       string
	StateDir      string
	GuestsDir     string
	BuildsDir     string
	BaseDir       string
	BaseRepoURL   string
	BaseSSHKey    string
	BuildUser     string
	GCRootsDir    string
	APIAddr       string
	APIServerName string
	APICA         string
	// APIDial, when set, opens every api connection (register, rotate,
	// the Session): on macOS through hostd's WireGuard netstack
	// (unet.Edge.DialContext, DECISIONS I-1670). Nil on Linux, where
	// wg0 is the kernel's.
	APIDial   func(ctx context.Context, addr string) (net.Conn, error)
	TokenPath string
	// PublicAPI is the api over the ordinary internet (I-2676).
	PublicAPI   string
	MetricsAddr string
	ControlSock string
	GuestdUnix  bool
	SnapshotDir string
	// BlobAPI selects PresignSnapshot-backed snapshot uploads and downloads
	// over the host's mTLS gRPC connection (DECISIONS I-2592); wired by WS-B.
	BlobAPI       bool
	BlobURL       string
	BlobContainer string
	BlobIdentity  string
	// Provider, Region, and SKU override local DMI/SMBIOS and IMDSv2 host
	// fact detection (--provider/--region/--sku, HOSTD_PROVIDER/REGION/SKU;
	// DECISIONS I-2592); consumed by WS-D.
	Provider     string
	Region       string
	SKU          string
	StoreExport  string
	VirtiofsUser string
	GuestUser    string
	// ClaudeLoginShare off starts no login share at guest start (I-278).
	ClaudeLoginShare bool
	VG               string
	Pool             string
	MaxOps           int
	MaxBuilds        int
	FailAtStep       int
	NoWG             bool
	Substituters     string
	LogLevel         string
	// Park is the guest park across host restarts (park.go, I-652).
	Park ParkOptions
	// Mac is a Mac host's substrate (design 2); unused elsewhere.
	Mac MacOptions
	// ConnectorProxy is the connector proxy's host:port; set, hostd binds
	// each running guest's vsock port 5300 and forwards its connector
	// requests there, and names connector_forward in Hello (DECISIONS
	// I-1844). ConnectorProxyServerName is its TLS name when it differs.
	ConnectorProxy           string
	ConnectorProxyServerName string
	// PauseIdle lets this host rest an idle guest (DECISIONS I-818). It
	// is what puts `pause` in Hello.features, so an api asks this host
	// for no pause and no wake without it.
	PauseIdle bool
	// FreezeAfter is the freeze line (DECISIONS I-1818): a guest that has
	// rested by pause this long is frozen, its memory saved to an
	// encrypted volume and its RAM given back, where the park has a key
	// to wrap the save's key with. 0 keeps every rest a pause.
	FreezeAfter time.Duration
	// Burst boots guests at their class ceiling and runs the burst
	// controller, and is what puts `burst` in Hello.features (DECISIONS
	// I-1126, I-1798). BurstGate is accepted and unused since I-1798,
	// which shares the CPU by the guests' cgroup weights instead of a
	// gate; hostd logs it once when set.
	Burst     bool
	BurstGate float64
	// ReadyTimeout is how long a starting guest has to say Ready over
	// vsock before the start fails; 0 takes guest.Config's 60 s. A guest
	// on the Mac appliance said Ready at 70 s of its first boot under
	// nested virtualization (DECISIONS I-1376), so mac.nix sets it to
	// minutes there and the Azure hosts keep the default.
	ReadyTimeout time.Duration
	// PathsTimeout and SetupTimeout are how long the two phases after
	// Ready have: the registration of the closure's paths, and the
	// project's set-up. 0 takes guest.Config's 3 minutes each, which is
	// what guestd used to enforce. mac.nix sets both to minutes, since
	// the pair took 3 min 48 s there against 27 s on an Azure host
	// (ENG-80, DECISIONS I-1408).
	PathsTimeout time.Duration
	SetupTimeout time.Duration
	// ImagesDir is the erofs base image cache (DECISIONS I-1478): set,
	// this host boots erofs guests and names `erofs` in Hello.features;
	// empty, it boots none.
	ImagesDir string
	// NixMode "off" builds and boots no Nix guest: the Nix machinery is
	// not constructed and a Nix guest's command answers nix_unsupported
	// (DECISIONS I-1484). "on", the default, keeps it, unless no nix is
	// on PATH, which a host without Nix (an appliance) is.
	NixMode string
	// OwnedHost is a host its user owns: the Mac appliance and an x86
	// machine set up by ops/install-host-x86.sh write --owned-host into
	// hostd.env (DECISIONS I-1626). Its guests share the host's memory
	// and its vCPUs (I-1640) whatever class the api sends, free page reporting
	// is on, and guests.slice holds all but the owned reserve (I-1628).
	OwnedHost bool
	// LocalEdgePort is the TCP port bound on private LAN/VPN interfaces of
	// owned hosts for direct SSH (0 disables; DECISIONS I-3041).
	LocalEdgePort int
	// LocalEdgeOfflineGrace bounds how long localedge keeps accepting unexpired
	// certs while api is unreachable before failing closed (DECISIONS I-3041).
	LocalEdgeOfflineGrace time.Duration
	// UpdateStateDir is repose-hostd-update's state directory on an owned
	// host (DECISIONS I-2063, I-2066); "" is the platform's: the Linux
	// updater's /var/lib/repose/hostd-update, a Mac's <install>/update
	// beside the state directory. Unused on a host repose runs.
	UpdateStateDir string
	// OwnedVCPUs is how many vCPUs an owned host's guests boot with; 0
	// is the rule ownedVCPUs applies (I-2821). Never more than the host's.
	OwnedVCPUs uint
	// OwnedMaxVCPUs bounds the vCPUs running guests hold together; 0 is
	// no bound: free memory decides how many run (I-2821).
	OwnedMaxVCPUs uint
	// OwnedGuestTHP keeps 2 MiB pages for owned guests' RAM, the default
	// (I-1650); false boots it as 4 KiB shmem.
	OwnedGuestTHP bool
	// CPUReset is "auto", "on" or "off": whether hostd takes each CPU
	// offline and back after a guest's hypervisor exits. auto is on
	// under Apple's Virtualization framework, the Mac appliance, where a
	// powered-off guest leaves CPUs busy in macOS (DECISIONS I-1578).
	CPUReset string
}

// Wave 0 extension hooks so WS-B, WS-D, and WS-E wire their implementations
// from dedicated files without colliding on app.go (DECISIONS I-2592).
var (
	// newAPIBlob builds the PresignSnapshot-backed snapshot.Blob when
	// Options.BlobAPI is true (WS-B, internal/hostd/app/blob.go).
	newAPIBlob func(d *Daemon) (snapshot.Blob, error)
	// collectHostInfo gathers HostInfo for Register and Rotate (WS-D).
	collectHostInfo = func(ctx context.Context, _ Options, r shell.Runner, l lvm.LVM) *hostdv1.HostInfo {
		return hostinfo.Collect(ctx, r, l)
	}
	// enrichHello populates additive provider/region/sku/cpu_model fields on
	// Hello before it goes on the wire (WS-D).
	enrichHello func(h *hostdv1.Hello, o Options)
	// updateStateDirFunc resolves repose-hostd-update's state directory (WS-E).
	updateStateDirFunc = defaultUpdateStateDir
)

// CollectHostInfo returns the HostInfo reported on Register, Rotate, and
// `hostd info` (DECISIONS I-2592).
func CollectHostInfo(ctx context.Context, o Options, r shell.Runner, l lvm.LVM) *hostdv1.HostInfo {
	return collectHostInfo(ctx, o, r, l)
}

// nixLookPath finds nix; a var so a test runs without one.
var nixLookPath = func() error { _, err := exec.LookPath("nix"); return err }

// NixEnabled is whether a hostd with these options runs Nix guests, and
// why not when it does not.
func NixEnabled(o Options) (bool, string) {
	switch o.NixMode {
	case "", "on":
	case "off":
		return false, "nix_mode_off"
	default:
		return false, "nix_mode_unknown"
	}
	if err := nixLookPath(); err != nil {
		return false, "no_nix_binary"
	}
	return true, ""
}

// Logger builds hostd's logger from internal/obs, which puts ts, level,
// component and the redaction floor on every line
// (docs/workstreams/10-observability.md §5). level is a --log-level value;
// an unknown one falls back to info and says so on the first line.
func Logger(level string) *slog.Logger {
	lv, err := obs.ParseLevel(level)
	log := obs.NewLogger(obs.LogOptions{Component: obs.ComponentHostd, Level: lv})
	if err != nil {
		log.Warn("unknown log level; using info", "event", "start", "reason", "bad_log_level")
	}
	return log
}

// HostNetUnit renders the bridge, sshd and exporter addresses from
// host.json (workstream 01); hostd restarts it after registering.
const HostNetUnit = "repose-host-net.service"

// TokenError is returned by EnsureIdentity when the token is refused.
var TokenError = register.ErrTokenUsed

// registerRetry is the longest wait between registration attempts; a
// variable so the test of the loop does not take half a minute.
var registerRetry = 30 * time.Second

// registerFirstRetry and registerFirstTry start the registration's
// back-off: a host just added waits for the edge to peer its key (its
// WireGuard sync runs every 30 s), so the first tries are short and close
// together, doubling to registerRetry between tries and to 20 s, gRPC's
// own connect timeout, for one try. Before, every try waited out gRPC's
// 20 s and then 30 s more, and a Mac joined 43-84 s after `repose host
// add` (d2-install, 2026-11-27). The api sees at most one Register every
// 2 s, then fewer.
var (
	registerFirstRetry = 2 * time.Second
	registerFirstTry   = 3 * time.Second
	registerMaxTry     = 20 * time.Second
)

// registerBackoff is the try's deadline and the wait after it for try n
// (0 the first).
func registerBackoff(n int) (try, wait time.Duration) {
	try, wait = registerFirstTry, registerFirstRetry
	for i := 0; i < n && (try < registerMaxTry || wait < registerRetry); i++ {
		try, wait = min(try*2, registerMaxTry), min(wait*2, registerRetry)
	}
	return min(try, registerMaxTry), min(wait, registerRetry)
}

// EnsureIdentity loads the identity or registers with the join token,
// retrying every 30 s while the token is missing or the api unreachable.
// newMetrics builds the daemon's registry from the options. It is a
// function rather than a line inside Run so that something can test it:
// the line it replaces was `metrics.New()`, which hardcodes "dev", and
// `repose_build_info{component="hostd"}` therefore read version="dev" on
// every host while `hostd status` on the same binary at the same moment
// printed the real revision -- 4e98597 on host-02 on 2026-11-03. Both
// read o.Version; only one of them was given it.
//
// internal/obs/metrics already had TestBuildInfo and it passed throughout,
// because it tests that NewVersion labels what it is handed. Nothing
// tested that hostd hands it anything (DECISIONS I-1030).
func newMetrics(o Options) *metrics.M { return metrics.NewVersion(o.Version) }

func EnsureIdentity(ctx context.Context, o Options, log *slog.Logger, r shell.Runner, l lvm.LVM) (*register.Identity, error) {
	if id, err := register.Load(o.StateDir); err == nil {
		return id, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	roots, err := register.LoadRoots(o.APICA)
	if err != nil {
		return nil, err
	}
	cfg := register.Config{Dir: o.StateDir, TokenPath: o.TokenPath, APIAddr: o.APIAddr, ServerName: o.APIServerName, Roots: roots, Dial: o.APIDial}
	for n := 0; ; n++ {
		cfg.Info = collectHostInfo(ctx, o, r, l)
		try, wait := registerBackoff(n)
		tctx, cancel := context.WithTimeout(ctx, try)
		id, err := register.Register(tctx, cfg)
		cancel()
		switch {
		case err == nil:
			log.Info("registered", "event", "register", "host_id", id.Host.HostID)
			// host.json is the host's runtime network input; the renderer
			// that reads it must run again now (docs/interfaces/
			// host-conventions.md, DECISIONS I-18, I-40). When hostd
			// registers itself instead of repose-register.service, nothing
			// else would.
			// A Mac has no renderer: its edge reads host.json itself
			// (unet, I-1670), and systemctl is not there to warn about.
			if r != nil && runtime.GOOS == "linux" {
				if _, rerr := r.Run(ctx, "systemctl", "--no-block", "restart", HostNetUnit); rerr != nil {
					log.Warn("restart of the host network renderer failed", "event", "register", "unit", HostNetUnit, "err", rerr.Error())
				}
			}
			return id, nil
		case errors.Is(err, register.ErrTokenUsed):
			log.Error("register: join token already used", "event", "register")
			return nil, err
		case errors.Is(err, register.ErrNoToken):
			// The token may be gone because repose-register.service used it:
			// it writes the identity and exits, and nothing else tells a
			// hostd that started before the token arrived (DECISIONS I-76).
			if id, lerr := register.Load(o.StateDir); lerr == nil {
				log.Info("registered", "event", "register", "host_id", id.Host.HostID)
				return id, nil
			}
			log.Warn("waiting for join token", "event", "register")
		default:
			log.Warn("register failed; retrying", "event", "register", "err", err.Error(), "try", n+1, "retry_ms", wait.Milliseconds())
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// Daemon is the running hostd.
type Daemon struct {
	o       Options
	log     *slog.Logger
	st      *state.DB
	mgr     *guest.Manager
	strm    *stream.Stream
	metrics *metrics.M
	id      *register.Identity
	idMu    sync.Mutex
	start   time.Time
	dialer  *rotatingDialer
}

type rotatingDialer struct {
	mu    sync.Mutex
	inner stream.GRPCDialer
}

// lateHost lets the stream be built before the Manager.
type lateHost struct {
	m  *guest.Manager
	o  Options
	le *localedge.Server
}

func (l *lateHost) Hello() *hello {
	h := l.m.Hello()
	if enrichHello != nil {
		enrichHello(h, l.o)
	}
	if l.le != nil {
		// Reconcile interfaces immediately on reconnect (e.g. wake from sleep or
		// network switch) so Hello carries current LAN/VPN addresses without
		// waiting for the 60 s background ticker.
		l.le.ReconcileNow()
		h.Features = append(h.Features, guest.FeatureLocalEdge)
		h.LocalAddrs = l.le.LocalAddrs()
		h.LocalEdgeSshPub = l.le.HostSSHPubKey()
	}
	return h
}
func (l *lateHost) Heartbeat() *heartbeat {
	hb := l.m.Heartbeat()
	if l.le != nil {
		hb.LocalAddrs = l.le.LocalAddrs()
	}
	return hb
}
func (l *lateHost) Dispatch(c *command) { l.m.Dispatch(c) }

// wholeImageFile is there when the host's owner wants no machine to start on
// part of its image (DECISIONS I-2678).
const wholeImageFile = "/etc/repose/whole-image"

// Run starts everything and blocks until ctx ends. Guests keep running
// across a return; only hostd's goroutines stop.
func Run(ctx context.Context, o Options, log *slog.Logger) error {
	// Tracing is wired and off: with no OTEL_EXPORTER_OTLP_ENDPOINT there is
	// no exporter and no connection, and the spans the gRPC stream starts go
	// to the noop provider (docs/workstreams/10-observability.md §5).
	_, shutdownTracing, err := instrument.SetupTracing(ctx, instrument.TraceOptions{Component: obs.ComponentHostd, Version: o.Version, Insecure: true})
	if err != nil {
		return fmt.Errorf("set up tracing: %w", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(sctx); err != nil {
			log.Warn("tracer shutdown failed", "event", "shutdown", "err", err.Error())
		}
	}()
	if instrument.TracingEnabled() {
		log.Info("tracing enabled", "event", "start", "part", "tracing")
	}

	st, err := state.Open(filepath.Join(o.StateDir, "state.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }() // read-only at exit; a close error changes nothing
	r := shell.Exec{}
	consoles := &consoleSet{log: log, store: console.OpenStore(ctx, r, log)}
	defer consoles.stopAll() // for a start that fails below
	// An appliance or installer host set up before its host files existed
	// gets them here, before anything writes a snapshot (DECISIONS
	// I-1638). The state lock above makes this the only hostd doing it.
	// A changed hostd.env ends this start: systemd starts hostd again with
	// the new flags, and the guests, units of their own, keep running.
	plat := platformFor(o)
	if plat.prepare != nil {
		var perr error
		if o, perr = plat.prepare(ctx, o, log); perr != nil {
			return perr
		}
	}
	if !plat.noHostFiles {
		if res, err := (&hostfiles.Ensurer{Root: "/", R: r, Log: log}).Ensure(ctx); err != nil {
			log.Warn("host files not complete; the next start tries again", "event", "host_file", "err", err.Error())
		} else if res.Restart {
			log.Info("hostd.env changed; restarting with it", "event", "host_file", "written", len(res.Written))
			return nil
		}
	}
	var l lvm.LVM = &lvm.Real{VG: o.VG, Pool: o.Pool, R: r, Sandbox: true}
	if plat.volumes != nil {
		l = plat.volumes(r)
	}
	m := newMetrics(o)
	var images *baseimg.Cache
	parts := &basedisk.Host{Units: systemd.NewReal(r)}
	if plat.units != nil {
		parts.Units = plat.units(r)
	}
	if o.ImagesDir != "" {
		if err := os.MkdirAll(o.ImagesDir, 0o755); err != nil {
			return fmt.Errorf("images dir: %w", err)
		}
		images = &baseimg.Cache{Dir: o.ImagesDir, Arch: hostinfo.Arch(), Store: st, Metrics: m, Log: log, Life: ctx}
		// A customer's host has its first machine start before all of its
		// image is here. A host of ours serves many people and has a line that
		// brings the image in seconds, so there every machine waits for it.
		images.Parts, images.StateDir = parts, o.StateDir
		images.PartsOff = func() bool {
			_, err := os.Stat(wholeImageFile)
			return !o.OwnedHost || err == nil
		}
		images.Adopt()
		// Before the join, which takes half a minute and more.
		firstBase(ctx, o, images, log)
	}
	id, err := EnsureIdentity(ctx, o, log, r, l)
	if err != nil {
		return err
	}
	roots, err := register.LoadRoots(o.APICA)
	if err != nil {
		return err
	}
	total, _, _ := hostinfo.MemInfo() // an unreadable meminfo means no memory accounting; Defaults() copes with zero
	d := &Daemon{o: o, log: log, st: st, metrics: m, id: id, start: time.Now()}
	d.dialer = &rotatingDialer{inner: stream.GRPCDialer{Addr: o.APIAddr, TLS: id.TLSConfig(roots, o.APIServerName), NetDial: o.APIDial}}
	lh := &lateHost{o: o}
	var le *localedge.Server
	if o.OwnedHost && o.LocalEdgePort > 0 {
		var lerr error
		le, lerr = localedge.New(localedge.Options{
			HostID:       id.Host.HostID,
			StateDir:     o.StateDir,
			Port:         o.LocalEdgePort,
			OfflineGrace: o.LocalEdgeOfflineGrace,
			Log:          log,
			ReportSession: func(projectID string, certSerial uint64, sessionID string, opened bool) {
				d.strm.Event(&hostdv1.Event{
					EventId: uuid.NewString(),
					Ts:      time.Now().Unix(),
					Ev: &hostdv1.Event_LocalSession{
						LocalSession: &hostdv1.LocalSession{
							ProjectId:  projectID,
							CertSerial: certSerial,
							SessionId:  sessionID,
							Opened:     opened,
						},
					},
				})
			},
		})
		if lerr != nil {
			return fmt.Errorf("localedge: %w", lerr)
		}
		lh.le = le
	}
	scfg := stream.Config{}
	if le != nil {
		scfg.OnPermissionDenied = func() { le.Disable("host_revoked") }
		scfg.OnHeartbeatSent = le.TouchSync
	}
	if o.APIDial != nil {
		// A Mac dials through its own WireGuard, which the edge peers
		// within 30 s of the registration: until the first session the
		// tries stay 2 s apart (FirstMaxBackoff).
		scfg.FirstMaxBackoff = 2 * time.Second
	}
	d.strm = stream.New(scfg, streamDialer{d.dialer}, lh, m, log)

	var blob snapshot.Blob
	switch {
	case o.SnapshotDir != "":
		blob = &snapshot.FileBlob{Dir: o.SnapshotDir}
	case o.BlobAPI:
		if newAPIBlob == nil {
			return errors.New("hostd: --blob-api is not available in this build")
		}
		blob, err = newAPIBlob(d)
		if err != nil {
			return err
		}
	case o.BlobURL != "":
		blob, err = snapshot.NewAzureBlob(o.BlobURL, o.BlobContainer, o.BlobIdentity)
		if err != nil {
			return err
		}
	default:
		return errors.New("hostd: set --snapshot-dir, --blob-url, or --blob-api")
	}
	// The session's deadlines are the host's: a slower host gives the two
	// boot phases longer, and guestd only backstops them (DECISIONS
	// I-1408).
	vt := vsockclient.Timeouts{Paths: o.PathsTimeout, Setup: o.SetupTimeout}
	var dialer vsockclient.Dialer = vsockclient.CHDialer{Timeouts: vt}
	if o.GuestdUnix {
		dialer = vsockclient.UnixDialer{Timeouts: vt}
	}
	// The two guest runtimes (DECISIONS I-1458, I-1484). A host with
	// neither would name no runtime in Hello, which the api reads as
	// `nix`, and be sent guests it cannot boot: refused here.
	nixOn, why := NixEnabled(o)
	if o.NixMode != "" && o.NixMode != "on" && o.NixMode != "off" {
		return fmt.Errorf("hostd: --nix-mode %q must be on or off", o.NixMode)
	}
	if !nixOn && o.ImagesDir == "" {
		return errors.New("hostd: no guest runtime: Nix is off (" + why + ") and --images-dir is empty")
	}
	var nix nixbuild.Builder
	var view storeview.View
	var gcRoots gcroot.Roots
	if nixOn {
		nix = (&nixbuild.Real{R: r, BuildsDir: o.BuildsDir, BaseDir: o.BaseDir, BaseRepoURL: o.BaseRepoURL, BaseSSHKey: o.BaseSSHKey,
			Roots: gcroot.Roots{Dir: o.GCRootsDir}, UseScope: true, User: o.BuildUser, Timeout: "timeout", Substituters: o.Substituters}).Defaults()
		gcRoots = gcroot.Roots{Dir: o.GCRootsDir}
	} else {
		log.Info("nix guests off", "event", "start", "part", "nix", "reason", why)
	}
	m.SetHostInfo(nixOn, o.ImagesDir != "", o.Version)
	var workspaceCache *workspaceimg.Cache
	if o.ImagesDir != "" {
		workspaceCache = &workspaceimg.Cache{Dir: filepath.Join(o.ImagesDir, "workspace"), Log: log}
	}
	// An owned host's kernel under a hypervisor (a cloud server) runs
	// nested guests, which get fewer vCPUs than the host has (I-2821).
	nested := o.OwnedHost && hostinfo.UnderHypervisor()
	if o.OwnedHost && runtime.GOOS == "linux" {
		o.PauseIdle = true // no flag: an older hostd ends on one it does not know (I-2722)
	}
	cfg := guest.Config{
		HostID: id.Host.HostID, GuestsDir: o.GuestsDir, GuestCIDR: id.Host.GuestCIDR, TotalMemBytes: total,
		Version: o.Version, UpdateStateDir: updateStateDir(o),
		MaxOps: o.MaxOps, MaxBuilds: o.MaxBuilds, StoreExport: o.StoreExport, VirtiofsUser: o.VirtiofsUser,
		VirtiofsSocketWait: 10 * time.Second,
		GuestUser:          o.GuestUser,
		NoAuthShare:        !o.ClaudeLoginShare,
		FreePageReporting:  o.Park.FreePageReporting || o.OwnedHost,
		Owned:              o.OwnedHost,
		HostVCPUs:          ownedVCPUs(o.OwnedVCPUs, hostinfo.VCPUs(), hostinfo.PhysicalCores(), nested),
		OwnedMaxVCPUs:      uint32(o.OwnedMaxVCPUs),
		OwnedGuestNoTHP:    !o.OwnedGuestTHP,
		PauseIdle:          o.PauseIdle,
		Burst:              o.Burst,
		BurstGate:          o.BurstGate,
		Cores:              hostinfo.PhysicalCores(),
		ReadyTimeout:       o.ReadyTimeout,
		PathsTimeout:       o.PathsTimeout,
		SetupTimeout:       o.SetupTimeout,
	}
	var fcfg guest.ParkConfig
	var fdeps guest.ParkDeps
	if plat.park != nil {
		fcfg, fdeps = plat.park(o, log)
	} else {
		fcfg, fdeps = d.parkSetup(o, r, l, log)
	}
	cfg.Park = fcfg
	if os.Getenv("REPOSE_HOSTD_TESTING") == "1" {
		cfg.FailAtStep = o.FailAtStep
		// The hostd and virtiofsd accounts exist on hosts only; under the
		// fakes the guest directory is chowned to hostd's own ids.
		cfg.Lookup = func(string) (int, int, error) { return os.Getuid(), os.Getgid(), nil }
	}
	sdr := systemd.NewReal(r)
	resetOn, err := cpureset.Enabled(o.CPUReset, cpureset.SysRoot)
	if err != nil {
		return err
	}
	var resetter *cpureset.Resetter
	if resetOn {
		resetter = cpureset.New(cpureset.SysRoot, log)
	}
	if nixOn {
		view = &storeview.Real{SD: sdr}
	}
	deps := guest.Deps{
		State: st, LVM: l, Mount: &mount.Real{R: r}, View: view, Net: hnet.NewReal(r), Systemd: sdr, CH: &ch.HTTP{VersionFn: hypervisorVersion(r)}, Guestd: dialer, Nix: nix,
		Roots: gcRoots, Images: images, Arriving: parts, WorkspaceCache: workspaceCache, Blob: blob, Stream: &snapshot.Pipeline{R: r, Sandbox: true, ReplayJournal: true}, Emit: d.strm, Metrics: m, Log: log,
		MemInfo: hostinfo.MemInfo, Load1: hostinfo.Load1, CgroupCPUPressure: hostinfo.CgroupCPUPressure, CgroupIOWritten: hostinfo.CgroupIOWritten, StoreStat: hostinfo.StoreStat, ConsoleStart: consoles.start,
		CgroupCPUUsage: hostinfo.CgroupCPUUsage, SetCgroupCPUMax: hostinfo.SetCgroupCPUMax, CgroupCPUMax: hostinfo.CgroupCPUMax,
		SystemStopping: systemStopping(r),
		BootID:         hostinfo.BootID, BootTime: hostinfo.BootTime,
		Park:                fdeps,
		AfterHypervisorExit: resetter.Kick,
		GuestsSliceMemory:   hostinfo.GuestsSliceMemory,
		GuestMemory:         hostinfo.GuestMemory,
		SliceOOMKills:       hostinfo.SliceOOMKills,
		SetOOMScoreAdj:      hostinfo.SetOOMScoreAdj,
		PoolFile:            poolFile(poolEnv),
		HeartbeatKick:       d.strm.KickHeartbeat,
		RestartOnExit:       true,
	}
	freezing := freezeSetup(o, plat.park != nil, &cfg, &deps, log)
	if plat.adapt != nil {
		if err := plat.adapt(ctx, r, log, &cfg, &deps); err != nil {
			return err
		}
	}
	if err := wireSnapshotDeps(d, o, &deps); err != nil {
		return err
	}
	if o.ConnectorProxy != "" {
		fwd, err := d.connectorForward(o, cfg.GuestUser, roots, cfg.Lookup, log)
		if err != nil {
			return err
		}
		defer fwd.Close()
		deps.ConnFwd = fwd
	}
	names := hostNames(o)
	if names != nil {
		deps.HostDNS = names
	}
	if le != nil {
		cfg.LocalUserCAPub = le.LocalGuestCAPub()
		deps.SyncLocalEdge = le.ApplySync
		if dg, ok := deps.Net.(interface {
			DialGuestSSH(context.Context, string) (net.Conn, error)
		}); ok {
			le.SetDialGuest(dg.DialGuestSSH)
		}
	}
	mgr, err := guest.New(cfg, deps)
	if err != nil {
		return err
	}
	if le != nil {
		le.SetBackend(mgr)
	}
	lh.m = mgr
	d.mgr = mgr
	consoles.mgr = mgr
	if images != nil {
		images.SetRefs(mgr.BaseRefs)
	}
	ownKey, _ := fdeps.Sealer.(*park.HostKey)
	if ownKey != nil {
		// Load or seal the host's own key before Hello so a healthy TPM
		// server does not advertise freeze_state="no_key" on startup while
		// systemd-creds is still running (DECISIONS I-2722). Bounded so a
		// wedged TPM never blocks startup; hostKeyLoop keeps retrying and
		// pushes an immediate heartbeat once the key changes.
		kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
		if err := ownKey.Refresh(kctx); err != nil && ctx.Err() == nil {
			log.Warn("host key not ready at start; retrying in background", "event", "guest_park", "err", err.Error())
		} else if kind := ownKey.Kind(); kind != "" {
			log.Info("host key ready", "event", "guest_park", "kept_in", kind)
		}
		kcancel()
	} else {
		refreshKeyAtStart(ctx, fdeps.Sealer, log)
	}
	if o.OwnedHost && !plat.noSlice {
		ownedSlice(ctx, r, total, nested, log)
	}
	if err := mgr.Reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	go consoles.store.Detach() // what no guest's capture took
	// Deferred first, so it runs after Close: a guest exit the monitors
	// saw while the host shut down comes before it (DECISIONS I-645).
	defer mgr.RecordStop()
	mgr.Run()
	defer mgr.Close()

	var wg sync.WaitGroup
	run := func(name string, f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
		log.Info("started "+name, "event", "start", "part", name)
	}
	if le != nil {
		// Bind listeners before Hello goes out so initial local_addrs is populated.
		le.ReconcileListeners(ctx)
		run("local-edge", func() { le.Run(ctx) })
	}
	run("stream", func() { d.strm.Run(ctx) })
	run("samples", func() { d.samplesLoop(ctx) })
	run("rotation", func() { d.rotationLoop(ctx, roots) })
	run("prune", func() { d.pruneLoop(ctx) })
	if plat.loop != nil {
		run("platform", func() { plat.loop(ctx, mgr, log) })
	}
	if freezing {
		run("freeze", func() { freezeLoop(ctx, mgr, log) })
	}
	run("metrics", func() { d.serveMetrics(ctx) })
	if names != nil && runtime.GOOS == "linux" { // a Mac's own network hands the proxy its lookups
		run("dns", func() { serveNames(ctx, names, hnet.NewReal(r), mgr.Gateway(), log) })
	}
	if resetter != nil {
		run("cpu-reset", func() { resetter.Run(ctx) })
	}
	if ownKey != nil {
		run("host-key", func() { hostKeyLoop(ctx, ownKey, d.strm.KickHeartbeat, log) })
	} else if fdeps.Sealer != nil && fcfg.Enabled {
		run("park-key", func() { parkKeyLoop(ctx, fdeps.Sealer, log) })
	}
	if o.Burst {
		// Only on a host with the feature: without it nothing writes a
		// cpu.max and every guest stays on the base quota its unit
		// started with (DECISIONS I-1126).
		if o.BurstGate != 0 {
			log.Info("burst gate is no longer used; guests share the CPU by weight", "event", "burst", "burst_gate", o.BurstGate)
		}
		run("burst", func() { mgr.BurstLoop(ctx) })
	}
	if images != nil {
		run("base-image-gc", func() { d.imagesLoop(ctx) })
	}
	if se := scheduledEvents(o, mgr, log); se != nil {
		run("scheduled-events", func() { se.Run(ctx) })
	}
	run("control", func() {
		if err := control.Serve(ctx, o.ControlSock, d); err != nil {
			log.Error("control socket failed", "event", "control", "err", err.Error())
		}
	})
	<-ctx.Done()
	// From here a guest that exits or a boot that fails is not recorded
	// as failed: the host or hostd is going down (DECISIONS I-650).
	mgr.SetShuttingDown()
	wg.Wait()
	consoles.stopAll()
	return nil
}

func (d *Daemon) samplesLoop(ctx context.Context) {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	if d.mgr.RestartOn() {
		// On a Mac, one sample soon after the start, so machines restored
		// after a restart through repose stop reading parked (and their
		// held memory reads again) within seconds, not at the minute's
		// tick (review pass 2, P2-1, P2-2; I-1690 amendment).
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
			d.strm.Samples(d.mgr.CollectSamples(ctx))
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.strm.Samples(d.mgr.CollectSamples(ctx))
		}
	}
}

func (d *Daemon) rotationLoop(ctx context.Context, roots *x509.CertPool) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.idMu.Lock()
		cur := d.id
		d.idMu.Unlock()
		if !cur.ShouldRotate(time.Now()) {
			continue
		}
		cfg := register.Config{Dir: d.o.StateDir, APIAddr: d.o.APIAddr, ServerName: d.o.APIServerName, Roots: roots, Info: collectHostInfo(ctx, d.o, shell.Exec{}, nil), Dial: d.o.APIDial}
		next, err := register.Rotate(ctx, cfg, cur)
		if err != nil {
			d.log.Warn("certificate rotation failed", "event", "rotate", "err", err.Error())
			continue
		}
		d.idMu.Lock()
		d.id = next
		d.idMu.Unlock()
		// host.json's rendered fields (the Host CA sshd trusts, the Loki
		// Fluent Bit ships to, and edge WireGuard endpoint/pubkey from Rotate)
		// only reach /run/repose when the renderer runs again; a rotate is
		// the one time they change without a boot (I-95, I-139, I-2592).
		if runtime.GOOS == "linux" && (next.Host.HostCAPub != cur.Host.HostCAPub || next.Host.LokiURL != cur.Host.LokiURL || next.Host.WG.EdgeEndpoint != cur.Host.WG.EdgeEndpoint || next.Host.WG.EdgePubkey != cur.Host.WG.EdgePubkey) {
			if _, rerr := (shell.Exec{}).Run(ctx, "systemctl", "--no-block", "restart", HostNetUnit); rerr != nil {
				d.log.Warn("restart of the host network renderer failed", "event", "rotate", "unit", HostNetUnit, "err", rerr.Error())
			}
		}
		d.dialer.mu.Lock()
		d.dialer.inner = stream.GRPCDialer{Addr: d.o.APIAddr, TLS: next.TLSConfig(roots, d.o.APIServerName), NetDial: d.o.APIDial}
		d.dialer.mu.Unlock()
		d.log.Info("certificate rotated", "event", "rotate", "not_after", next.NotAfter.Format(time.RFC3339))
		d.strm.Reconnect()
	}
}

func (d *Daemon) pruneLoop(ctx context.Context) {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		if n, err := d.st.PruneCommands(time.Now().Add(-7 * 24 * time.Hour)); err == nil && n > 0 {
			d.log.Info("pruned command results", "event", "prune", "count", n)
		}
		d.mgr.SweepAuthShares(ctx) // login shares of users gone from this host (I-278)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// imagesLoop runs the base image cache's GC hourly (DECISIONS I-1478):
// a bundle is removed a day after its last guest went, so an hour's
// granularity is plenty, and the first run at start publishes the
// cache's gauges.
func (d *Daemon) imagesLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		d.mgr.GCImages(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *Daemon) serveMetrics(ctx context.Context) {
	addr := d.o.MetricsAddr
	if addr == "" {
		addr = "127.0.0.1:9101"
		if a := d.id.Host.WG.Address; a != "" {
			if ip, _, err := net.ParseCIDR(a); err == nil {
				addr = ip.String() + ":9101"
			}
		}
	}
	d.log.Info("metrics listening", "event", "metrics", "addr", addr)
	if meshListen != nil {
		// A Mac's WireGuard address lives in hostd's own netstack.
		if ln, err := meshListen(addr); err != nil {
			d.log.Error("metrics server failed", "event", "metrics", "err", err.Error())
			return
		} else if ln != nil {
			if err := d.metrics.ServeListener(ctx, ln); err != nil {
				d.log.Error("metrics server failed", "event", "metrics", "err", err.Error())
			}
			return
		}
	}
	if err := d.metrics.Serve(ctx, addr); err != nil {
		d.log.Error("metrics server failed", "event", "metrics", "err", err.Error())
	}
}

// meshListen, when set (the Mac, DECISIONS I-1670), opens a listener on
// an address of hostd's own WireGuard netstack; it returns nil for any
// other address, which Serve binds as on Linux.
var meshListen func(addr string) (net.Listener, error)

// --- control.Backend ----------------------------------------------------

func (d *Daemon) Status(ctx context.Context) (*control.StatusReply, error) {
	gs, err := d.mgr.Guests(ctx)
	if err != nil {
		return nil, err
	}
	by := map[string]int{}
	for _, g := range gs {
		by[g.State]++
	}
	return &control.StatusReply{
		HostID: d.id.Host.HostID, Version: d.o.Version, Connected: d.strm.Connected(), Draining: d.mgr.Draining(),
		Guests: by, FreeMem: d.mgr.ReportedFreeBytes(), PoolFree: d.mgr.PoolFreeBytes(), Pool: d.mgr.PoolStatusText(), Uptime: time.Since(d.start).Round(time.Second).String(),
	}, nil
}

func (d *Daemon) Guests(ctx context.Context) ([]guest.Status, error) { return d.mgr.Guests(ctx) }

func (d *Daemon) SnapshotAll(reason string) ([]string, error) { return d.mgr.SnapshotAll(reason) }

func (d *Daemon) Drain(on bool) error {
	if on {
		return d.st.SetDraining(true)
	}
	return d.mgr.Undrain()
}

func (d *Daemon) Reconcile(ctx context.Context, rebuild bool) ([]string, error) {
	if rebuild {
		return d.mgr.Rebuild(ctx)
	}
	return nil, d.mgr.Reconcile(ctx)
}

func (d *Daemon) ExportState(w io.Writer) error { return d.st.Export(w) }

// --- console capture --------------------------------------------------

type consoleSet struct {
	log   *slog.Logger
	store *console.Store
	mgr   *guest.Manager // set before the first start
	mu    sync.Mutex
	run   map[string]*capture
}

// capture is one guest's; done closes when it let go of the connection.
type capture struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (c *consoleSet) start(guestID, dir string) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run == nil {
		c.run = map[string]*capture{}
	}
	old := c.run[guestID]
	if old != nil {
		old.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cur := &capture{cancel: cancel, done: make(chan struct{})}
	c.run[guestID] = cur
	t := console.New(ch.ConsoleSocket(dir), filepath.Join(dir, "console.log"))
	t.ID, t.Store = guestID, c.store
	t.Conn = c.store.Take(guestID) // here, before Detach ends what nobody took
	if m := c.mgr; m != nil {
		t.Release = func(ctx context.Context) error { return m.ReleaseConsole(ctx, guestID) }
		t.Released = func(err error) {
			if err != nil {
				c.log.Error("guest waits on its console and was not released", "event", "console", "guest_id", guestID, "outcome", "blocked", "err", err.Error())
				m.ConsoleBlocked(guestID)
				return
			}
			c.log.Warn("guest waited on its console; released", "event", "console", "guest_id", guestID, "outcome", "released")
		}
	}
	go func() {
		defer close(cur.done)
		if old != nil {
			<-old.done // one connection a guest: the store knows it by the guest's id
		}
		if err := t.Run(ctx); err != nil {
			c.log.Warn("console capture ended", "event", "console", "guest_id", guestID, "err", err.Error())
		}
		c.mu.Lock()
		if c.run[guestID] == cur {
			delete(c.run, guestID)
		}
		c.mu.Unlock()
	}()
	return cancel
}

// stopAll ends every capture and waits until each let go of its
// connection: one cut with bytes unread leaves its machine waiting on its
// console (DECISIONS I-2713).
func (c *consoleSet) stopAll() {
	c.mu.Lock()
	var all []*capture
	for _, r := range c.run {
		r.cancel()
		all = append(all, r)
	}
	c.mu.Unlock()
	for _, r := range all {
		<-r.done
	}
}

// AuditLogin is the PAM hook's side of an operator login (DECISIONS
// I-140): the journald line, now with the certificate's key id and serial
// (or a plain key's fingerprint) taken from sshd's SSH_AUTH_INFO_0, and a
// report to the running daemon over the control socket so the api writes
// the audit_log row. Nothing here may block a login: the socket call has a
// short timeout and a daemon that is not running loses the row, not the
// session; the journal line is the record in that case.
func AuditLogin(log *slog.Logger, hostID, controlSock string) {
	user := os.Getenv("PAM_USER")
	kind := os.Getenv("PAM_TYPE")
	if kind == "" {
		kind = "unknown"
	}
	keyID, serial, fp := ParseAuthInfo(os.Getenv("SSH_AUTH_INFO_0"))
	log.Log(context.Background(), slog.Level(2), "operator login", "event", "operator_login", "host_id", hostID, "pam_type", kind, "user_present", user != "", "key_id", keyID, "cert_serial", serial, "key_fp", fp)
	if kind != "open_session" || controlSock == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rep := control.OperatorLoginReport{PAMType: kind, UserPresent: user != "", KeyID: keyID, Serial: serial, KeyFingerprint: fp}
	if err := control.NewClient(controlSock).OperatorLogin(ctx, rep); err != nil {
		log.Warn("operator login not handed to hostd; the journal line is the record", "event", "operator_login", "host_id", hostID, "err", err.Error())
	}
}

// ParseAuthInfo reads the identifiers out of sshd's SSH_AUTH_INFO_0 ("<method>
// <keytype> <base64>" per line): for a certificate its key id, serial and
// the fingerprint of the key inside it, for a plain key its fingerprint.
// The body never leaves this function.
func ParseAuthInfo(info string) (keyID string, serial uint64, fingerprint string) {
	for _, line := range strings.Split(info, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "publickey" {
			continue
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(fields[1] + " " + fields[2]))
		if err != nil {
			continue
		}
		if cert, ok := pub.(*ssh.Certificate); ok {
			return cert.KeyId, cert.Serial, ssh.FingerprintSHA256(cert.Key)
		}
		return "", 0, ssh.FingerprintSHA256(pub)
	}
	return "", 0, ""
}

// OperatorLogin is the control-socket side: the report becomes a host
// Event the api turns into an audit_log row (I-140).
func (d *Daemon) OperatorLogin(r control.OperatorLoginReport) error {
	ev := &hostdv1.Event{EventId: uuid.Must(uuid.NewV7()).String(), Ts: time.Now().Unix(),
		Ev: &hostdv1.Event_OperatorLogin{OperatorLogin: &hostdv1.OperatorLogin{PamType: r.PAMType, UserPresent: r.UserPresent, KeyId: r.KeyID, Serial: r.Serial, KeyFingerprint: r.KeyFingerprint}}}
	d.strm.Event(ev)
	return nil
}

// systemStopping asks systemd whether the host is shutting down. A
// guest@ unit stopped by a shutdown can exit before hostd's own SIGTERM
// arrives; this is how hostd tells that exit from a crash (I-650).
func systemStopping(r shell.Runner) func(ctx context.Context) bool {
	return func(ctx context.Context) bool {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		// is-system-running exits non-zero for every state but running;
		// the state is on stdout either way.
		res, _ := r.Run(cctx, "systemctl", "is-system-running")
		return strings.TrimSpace(string(res.Stdout)) == "stopping"
	}
}

// ownedSlice gives guests.slice every byte of an owned host's memory but
// the owned reserve (DECISIONS I-1628): together the guests may hold that
// much, and the appliance's own services keep the rest. It runs at every
// start, after repose-guests-slice.service set the fleet's eighth at
// boot, and before any guest starts. A failure is logged and the boot's
// figure stays, which only holds the guests to less.
func ownedSlice(ctx context.Context, r shell.Runner, total uint64, nested bool, log *slog.Logger) {
	if total <= guest.OwnedReserveBytes {
		log.Warn("guests.slice memory left as booted", "event", "start", "part", "owned", "reason", "total_unread")
		return
	}
	max := total - guest.OwnedReserveBytes
	// CPUWeight gives the appliance's own services the CPU they ask for
	// without throttling the guests; "CPUQuota=" clears a quota an
	// earlier hostd set (DECISIONS I-1640: a quota throttled the nested
	// guests in every period, and four busy ones hung).
	argv := []string{"systemctl", "set-property", "--runtime", hostinfo.GuestsSlice, fmt.Sprintf("MemoryMax=%d", max), fmt.Sprintf("CPUWeight=%d", guest.OwnedSliceCPUWeight), "CPUQuota="}
	// A nested host never swaps guest RAM (DECISIONS I-1656): on the M4
	// appliance a guest some of whose RAM went to zram spun both vCPUs and
	// never answered again. Bare metal keeps the kernel's default;
	// "infinity" clears a 0 left at runtime.
	if nested {
		argv = append(argv, "MemorySwapMax=0")
	} else {
		argv = append(argv, "MemorySwapMax=infinity")
	}
	if _, err := r.Run(ctx, argv...); err != nil {
		log.Warn("guests.slice memory left as booted", "event", "start", "part", "owned", "err", err.Error())
		return
	}
	log.Info("guests share the host", "event", "start", "part", "owned", "slice_max_bytes", max, "reserve_bytes", uint64(guest.OwnedReserveBytes), "vcpus", hostinfo.VCPUs())
}

// ownedVCPUs is the vCPU count an owned host's guests boot with: the
// --owned-vcpus figure when set; else every vCPU on bare metal (I-1626)
// and, under a hypervisor, one per physical core from two to four
// (I-2821). Never more than the host has.
func ownedVCPUs(flag uint, host, cores uint32, nested bool) uint32 {
	switch {
	case flag > 0:
		return min(uint32(flag), host)
	case nested:
		return min(max(cores, guest.OwnedNestedMinVCPUs), guest.OwnedNestedMaxVCPUs, host)
	}
	return host
}

// updateStateDir is where repose-hostd-update keeps its state (DECISIONS
// I-2063, I-2592).
func updateStateDir(o Options) string {
	return updateStateDirFunc(o)
}

func defaultUpdateStateDir(o Options) string {
	if !o.OwnedHost {
		return ""
	}
	if o.UpdateStateDir != "" {
		return o.UpdateStateDir
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(filepath.Dir(o.StateDir), "update")
	}
	return "/var/lib/repose/hostd-update"
}
