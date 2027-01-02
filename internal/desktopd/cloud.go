package desktopd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/cli"
)

const (
	cloudMeTimeout               = 6 * time.Second
	cloudMetadataTimeout         = 10 * time.Second
	cloudTicketTimeout           = 8 * time.Second
	cloudTokenTimeout            = 8 * time.Second
	cloudSSHConnectTimeout       = 20 * time.Second
	cloudMeCacheTTL              = 30 * time.Second
	cloudMeErrRetryAfter         = 5 * time.Second
	cloudAuthReloadThrottle      = 2 * time.Second
	cloudFleetCoalesceTTL        = 1500 * time.Millisecond
	cloudProjectCacheTTL         = 20 * time.Second
	cloudNotRunningFastTTL       = 5 * time.Second
	cloudAutoFwdBackoffBase      = 5 * time.Second
	cloudAutoFwdBackoffMax       = 60 * time.Second
	cloudAutoFwdMaxRetries       = 5
	// cloudSSHRateLimitCooldown pauses background SSH auto-connect and
	// workspace SSH tunnel warmup across all machines after any SSH attempt
	// receives a gateway pre-auth ban/rate-limit refusal (DECISIONS I-2775).
	cloudSSHRateLimitCooldown    = 60 * time.Second
	cloudWSReadHeaderTimeout     = 12 * time.Second
	cloudWSWriteHeaderTimeout    = 45 * time.Second
	cloudSSEHeaderTimeout        = 15 * time.Second
	// Guest workspace SSE emits keepalives every 15s; 45s without any bytes
	// indicates a silent half-open tunnel or proxy stall so desktopd closes
	// the stream and lets EventSource reconnect and reconcile immediately.
	cloudSSEIdleReadTimeout      = 45 * time.Second
	cloudWorkspaceStateTimeout   = 10 * time.Second
	workspaceStateMaxBodyBytes   = 128 << 10
	workspaceThreadsMaxBodyBytes = 64 << 10
	guestWorkspaceSocketPath     = "/run/repose/workspace/workspace.sock"
	wsHealthProbeTimeout         = 2 * time.Second
	wsMasterCheckCacheTTL        = 5 * time.Second
	wsTunnelReapInterval         = 60 * time.Second
	wsTunnelIdleTTL              = 10 * time.Minute
	wsTunnelIdleTTLNoAutoForward = 45 * time.Second
)

var (
	errWorkspaceSSHDisabled = errors.New("workspace ssh unix forwarding unavailable")
	errWorkspaceSSHBackoff  = errors.New("workspace ssh tunnel in backoff cooldown")
)

type dialTrackKey struct{}

// wsSSHTunnel holds a lazy per-machine Unix-socket forward to the guest's
// /run/repose/workspace/workspace.sock riding the shared SSH ControlMaster.
type wsSSHTunnel struct {
	slug       string
	sockPath   string
	remoteSock string
	target     cli.SSHTarget
	masterPID  int
	gen        uint64
	readTr     *http.Transport
	writeTr    *http.Transport
	sseTr      *http.Transport
	lastUsed   atomic.Int64
	activeSSE  atomic.Int64
	activePTY  atomic.Int64
	closed     atomic.Bool
	sseCtx     context.Context
	sseCancel  context.CancelFunc
}

func newWSSSHTunnel(slug, sockPath, remoteSock string, target cli.SSHTarget, masterPID int, gen uint64) *wsSSHTunnel {
	dialUnix := func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", sockPath)
		if err == nil {
			if flag, ok := ctx.Value(dialTrackKey{}).(*atomic.Bool); ok && flag != nil {
				flag.Store(true)
			}
		}
		return conn, err
	}
	sseCtx, sseCancel := context.WithCancel(context.Background())
	tun := &wsSSHTunnel{
		slug:       slug,
		sockPath:   sockPath,
		remoteSock: remoteSock,
		target:     target,
		masterPID:  masterPID,
		gen:        gen,
		sseCtx:     sseCtx,
		sseCancel:  sseCancel,
		readTr: &http.Transport{
			DialContext:           dialUnix,
			MaxIdleConns:          6,
			MaxIdleConnsPerHost:   6,
			IdleConnTimeout:       45 * time.Second,
			ResponseHeaderTimeout: cloudWSReadHeaderTimeout,
		},
		writeTr: &http.Transport{
			DialContext:           dialUnix,
			MaxIdleConns:          6,
			MaxIdleConnsPerHost:   6,
			IdleConnTimeout:       45 * time.Second,
			ResponseHeaderTimeout: cloudWSWriteHeaderTimeout,
		},
		sseTr: &http.Transport{
			DialContext:           dialUnix,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: cloudSSEHeaderTimeout,
		},
	}
	tun.touch()
	return tun
}

func (t *wsSSHTunnel) touch() {
	t.lastUsed.Store(time.Now().UnixNano())
}

// desktopForwarder abstracts *cli.DesktopForwarder for deterministic testing.
type desktopForwarder interface {
	Start(ctx context.Context)
	Stop()
	SetReverse(held []cli.DesktopReverseHeld)
}

type cloudMachineRuntime struct {
	slug              string
	target            cli.SSHTarget
	lastMasterCheck   time.Time
	autoEnabled       bool
	forwarder         desktopForwarder
	reverser          *cli.DesktopReverseManager
	bridge            *cli.DesktopBridgeSession
	bridgeStarting    bool
	bridgeStartGen    uint64
	bridgeStartCancel context.CancelFunc
	bridgePending     *BridgeStatus
	bridgeStopDone    <-chan struct{}
	browserActive     bool
	browserMode       string // "ssh_vnc" | "gateway_ticket"
	vncPassword       string // never logged or serialized
	viewers           atomic.Int64

	// Lazy SSH-native Workspace tunnel and bounded failure backoff.
	wsTunnel    *wsSSHTunnel
	wsNextTry   time.Time
	wsFailures  int
	wsTunnelGen uint64

	// Background auto-forward connect deduplication and bounded backoff.
	autoConnecting bool
	autoCancel     context.CancelFunc
	autoNextTry    time.Time
	autoFailures   int

	// Idle SSH release tracking (DECISIONS I-3045): when a running machine has
	// no active forwards, reverses, bridge, browser viewer, PTY, working agents,
	// or interactive Workspace traffic for wsTunnelIdleTTL, Desktop releases its
	// DesktopForwarder, wsTunnel, and SSH ControlMaster so gateway_sessions
	// closes and the VM can rest.
	lastActiveAt  time.Time
	idleSuspended bool
}

type sshEnsureFlight struct {
	done chan struct{}
	rt   *cloudMachineRuntime
	err  error
}

type wsTunnelFlight struct {
	done chan struct{}
	tun  *wsSSHTunnel
	err  error
}

type projectFetchFlight struct {
	done chan struct{}
	ps   []cli.Project
	err  error
}

type questionFetchFlight struct {
	done chan struct{}
	qs   []cli.Question
	err  error
}

type cloudBackend struct {
	version string
	hub     *EventHub

	envMu          sync.RWMutex
	env            *cli.Env
	authSource     string
	oidcStateToken cli.TokenSource

	// cacheMu is a leaf lock protecting control-plane metadata caches so
	// /health, /tunnels, /bridge, and /workspace/* never stall on redundant
	// upstream calls or block behind runtime mutexes.
	cacheMu            sync.RWMutex
	cachedMe           *DesktopUser
	meFetchedAt        time.Time
	meLastErrAt        time.Time
	meInvalid          bool
	meRefreshing       bool
	lastAuthReloadAt   time.Time
	cachedProjects     []cli.Project
	projectsBySlug     map[string]cli.Project
	projectsByID       map[string]cli.Project
	projectsFetchedAt  time.Time
	cachedQuestions    []cli.Question
	questionsFetchedAt time.Time

	// flightMu is a leaf lock coalescing concurrent metadata, SSH, and tunnel flights.
	flightMu       sync.Mutex
	projectFlight  *projectFetchFlight
	questionFlight *questionFetchFlight
	sshFlights     map[string]*sshEnsureFlight
	wsFlights      map[string]*wsTunnelFlight

	// mu protects per-machine runtime handles and tunnel caches; it is NEVER
	// held across network, SSH, subprocess, or EventHub calls.
	mu                sync.RWMutex
	runtimes          map[string]*cloudMachineRuntime // keyed by slug
	autoDisabled      map[string]bool                 // explicit user opt-outs (default is ON)
	forwards          map[string][]ForwardTunnel      // slug -> cached forward entries
	reverses          map[string][]ReverseTunnel      // slug -> cached reverse entries
	pids              map[string]int                  // slug -> ControlMaster PID
	sshRateLimitUntil time.Time                       // shared gateway ban cooldown across all machines (I-2775)

	// bgSSHGate bounds concurrent SSH ControlMaster handshakes across multiple
	// running machines (while internal/cli/cert.go's sshConfigMu serializes
	// ~/.ssh/repose writes) so one slow machine never starves healthy ones.
	bgSSHGate chan struct{}

	// Per-process 0700 Unix socket directory for SSH workspace & VNC mux forwards.
	wsSockDir string
	wsSockSeq atomic.Uint64

	// Machines made through the control relay (control.go).
	controlMade controlLedger

	// Local bbolt + trigram thread archive for offline/stopped/resting search (I-2766).
	archive *threadArchive

	// Shared keep-alive transports with bounded timeouts for cloud proxy fallback & SSE.
	wsReadTransport  *http.Transport
	wsWriteTransport *http.Transport
	sseTransport     *http.Transport

	// Hooks overridable in tests; default to production internal/cli functions.
	ensureSSHFn         func(ctx context.Context, env *cli.Env, p *cli.Project) (cli.SSHTarget, error)
	sshMasterPIDFn      func(ctx context.Context, t cli.SSHTarget) int
	checkSSHMasterFn    func(ctx context.Context, t cli.SSHTarget, timeout time.Duration) (int, bool)
	closeSSHMasterFn    func(ctx context.Context, env *cli.Env, slug string)
	forwardUnixSockFn   func(ctx context.Context, t cli.SSHTarget, localSock, remoteSock string) error
	cancelUnixSockFn    func(ctx context.Context, t cli.SSHTarget, localSock, remoteSock string) error
	startGuestDesktopFn func(ctx context.Context, t cli.SSHTarget) (string, error)
	stopGuestDesktopFn  func(ctx context.Context, t cli.SSHTarget) error
	dialGuestVNCMuxFn   func(ctx context.Context, t cli.SSHTarget, sockDir string) (net.Conn, func(), error)
	newForwarderFn      func(target cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder
	autoFwdBackoffMin    time.Duration
	sshRateLimitCooldown time.Duration
	wsBackoffDurations   []time.Duration
	wsReapInterval       time.Duration
	wsIdleTTL           time.Duration
	wsIdleTTLNoAutoFwd  time.Duration
	sseIdleReadTimeout  time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	bgWG   sync.WaitGroup
}

func newCloudTransport(respHeaderTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: respHeaderTimeout,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		ForceAttemptHTTP2:     true,
	}
}

func newCloudBackend(version, apiURL, archivePath string, log *slog.Logger, hub *EventHub) (*cloudBackend, error) {
	env, source, err := cli.LoadDesktopEnv(apiURL)
	if err != nil {
		return nil, fmt.Errorf("load repose config: %w", err)
	}
	cli.SweepStaleSockDirs("rp")
	sockDir, _ := cli.PrivateSockDir("rp")
	archive, archErr := openThreadArchive(archivePath, archiveConfig{}, log)
	if archErr != nil && log != nil {
		log.Warn("local thread archive disabled", "event", "archive_open_failed", "err", archErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cb := &cloudBackend{
		version:             version,
		hub:                 hub,
		env:                 env,
		authSource:          source,
		archive:             archive,
		projectsBySlug:      make(map[string]cli.Project),
		projectsByID:        make(map[string]cli.Project),
		sshFlights:          make(map[string]*sshEnsureFlight),
		wsFlights:           make(map[string]*wsTunnelFlight),
		runtimes:            make(map[string]*cloudMachineRuntime),
		autoDisabled:        make(map[string]bool),
		forwards:            make(map[string][]ForwardTunnel),
		reverses:            make(map[string][]ReverseTunnel),
		pids:                make(map[string]int),
		bgSSHGate:           make(chan struct{}, 4),
		wsSockDir:           sockDir,
		wsReadTransport:     newCloudTransport(cloudWSReadHeaderTimeout),
		wsWriteTransport:    newCloudTransport(cloudWSWriteHeaderTimeout),
		sseTransport:        newCloudTransport(cloudSSEHeaderTimeout),
		ensureSSHFn:         cli.EnsureSSH,
		sshMasterPIDFn:      cli.SSHMasterPID,
		checkSSHMasterFn:    cli.CheckSSHMasterAlive,
		closeSSHMasterFn:    cli.CloseSSHMaster,
		forwardUnixSockFn:   cli.ForwardLocalUnixSocket,
		cancelUnixSockFn:    cli.CancelLocalUnixSocket,
		startGuestDesktopFn: cli.StartGuestDesktop,
		stopGuestDesktopFn:  cli.StopGuestDesktop,
		dialGuestVNCMuxFn:   cli.DialGuestVNCMux,
		newForwarderFn: func(target cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
			return cli.NewDesktopForwarder(target, slug, onChange)
		},
		autoFwdBackoffMin:  cloudAutoFwdBackoffBase,
		wsBackoffDurations: []time.Duration{1 * time.Minute, 5 * time.Minute, 15 * time.Minute},
		wsReapInterval:     wsTunnelReapInterval,
		wsIdleTTL:          wsTunnelIdleTTL,
		wsIdleTTLNoAutoFwd: wsTunnelIdleTTLNoAutoForward,
		ctx:                ctx,
		cancel:             cancel,
	}

	// Background OIDC refresh, idle workspace tunnel reaper, and async warmup
	// NEVER block NewServer/Start/--print-endpoint.
	cb.bgWG.Add(2)
	go func() {
		defer cb.bgWG.Done()
		cli.KeepTokenFresh(ctx, env)
	}()
	go func() {
		defer cb.bgWG.Done()
		cb.runWorkspaceTunnelReaper()
	}()
	cb.bgWG.Add(1)
	go func() {
		defer cb.bgWG.Done()
		cb.runAgentPingWatcher()
	}()
	if source != "none" {
		cb.warmStartupAsync()
	}
	return cb, nil
}

func (c *cloudBackend) Mode() string { return "cloud" }

func (c *cloudBackend) getEnv() (*cli.Env, string) {
	c.envMu.RLock()
	defer c.envMu.RUnlock()
	return c.env, c.authSource
}

func (c *cloudBackend) setEnv(next *cli.Env, src string) {
	c.envMu.Lock()
	c.env = next
	c.authSource = src
	c.oidcStateToken = nil
	c.envMu.Unlock()
}

func (c *cloudBackend) getWorkspaceStateOIDCTokens(env *cli.Env) cli.TokenSource {
	c.envMu.RLock()
	cached := c.oidcStateToken
	c.envMu.RUnlock()
	if cached != nil {
		return cached
	}
	ts := cli.LoadDesktopOIDCTokenSource(env)
	if ts == nil {
		return nil
	}
	c.envMu.Lock()
	if c.oidcStateToken == nil && c.env == env {
		c.oidcStateToken = ts
	} else if c.oidcStateToken != nil {
		ts = c.oidcStateToken
	}
	c.envMu.Unlock()
	return ts
}

type runtimeTeardown struct {
	slug      string
	target    cli.SSHTarget
	bridge    *cli.DesktopBridgeSession
	reverser  *cli.DesktopReverseManager
	forwarder desktopForwarder
	wsTunnel  *wsSSHTunnel
}

func detachRuntimeLocked(rt *cloudMachineRuntime) runtimeTeardown {
	if rt == nil {
		return runtimeTeardown{}
	}
	if rt.autoCancel != nil {
		rt.autoCancel()
		rt.autoCancel = nil
	}
	rt.autoConnecting = false
	if rt.bridgeStartCancel != nil {
		rt.bridgeStartCancel()
		rt.bridgeStartCancel = nil
	}
	rt.bridgeStarting = false
	rt.bridgeStartGen++
	rt.bridgePending = nil
	td := runtimeTeardown{
		slug:      rt.slug,
		target:    rt.target,
		bridge:    rt.bridge,
		reverser:  rt.reverser,
		forwarder: rt.forwarder,
		wsTunnel:  rt.wsTunnel,
	}
	rt.bridge = nil
	rt.reverser = nil
	rt.forwarder = nil
	rt.wsTunnel = nil
	rt.vncPassword = ""
	rt.browserActive = false
	rt.target = cli.SSHTarget{}
	return td
}

func (c *cloudBackend) Close() {
	c.cancel()
	c.teardownAllRuntimes()
	c.wsReadTransport.CloseIdleConnections()
	c.wsWriteTransport.CloseIdleConnections()
	c.sseTransport.CloseIdleConnections()
	c.bgWG.Wait()
	if c.archive != nil {
		c.archive.Close()
	}
	if c.wsSockDir != "" {
		_ = os.RemoveAll(c.wsSockDir)
	}
}

func (c *cloudBackend) teardownAllRuntimes() {
	c.mu.Lock()
	tds := make([]runtimeTeardown, 0, len(c.runtimes))
	for _, rt := range c.runtimes {
		tds = append(tds, detachRuntimeLocked(rt))
	}
	c.runtimes = make(map[string]*cloudMachineRuntime)
	c.forwards = make(map[string][]ForwardTunnel)
	c.reverses = make(map[string][]ReverseTunnel)
	c.pids = make(map[string]int)
	c.mu.Unlock()

	env, _ := c.getEnv()
	for _, td := range tds {
		c.stopRuntimeTeardown(env, td)
	}
}

func (c *cloudBackend) teardownMachineRuntime(slug string) {
	c.mu.Lock()
	rt := c.runtimes[slug]
	var td runtimeTeardown
	if rt != nil {
		td = detachRuntimeLocked(rt)
	}
	delete(c.runtimes, slug)
	delete(c.forwards, slug)
	delete(c.reverses, slug)
	delete(c.pids, slug)
	c.mu.Unlock()

	if rt == nil {
		return
	}
	env, _ := c.getEnv()
	c.stopRuntimeTeardown(env, td)
}

func (c *cloudBackend) stopRuntimeTeardown(env *cli.Env, td runtimeTeardown) {
	if td.bridge != nil {
		td.bridge.Stop()
	}
	if td.reverser != nil {
		td.reverser.Close()
	}
	if td.forwarder != nil {
		td.forwarder.Stop()
	}
	if td.wsTunnel != nil {
		c.closeWSTunnel(td.wsTunnel)
	}
	if env != nil && td.target.Valid() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c.closeSSHMasterFn(ctx, env, td.slug)
		cancel()
	}
}

func (c *cloudBackend) closeWSTunnel(tun *wsSSHTunnel) {
	if tun == nil || !tun.closed.CompareAndSwap(false, true) {
		return
	}
	if tun.sseCancel != nil {
		tun.sseCancel()
	}
	if tun.readTr != nil {
		tun.readTr.CloseIdleConnections()
	}
	if tun.writeTr != nil {
		tun.writeTr.CloseIdleConnections()
	}
	if tun.sseTr != nil {
		tun.sseTr.CloseIdleConnections()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.cancelUnixSockFn(ctx, tun.target, tun.sockPath, tun.remoteSock)
	if tun.sockPath != "" {
		if fi, err := os.Lstat(tun.sockPath); err == nil && fi.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(tun.sockPath)
		}
	}
}

func (c *cloudBackend) closeWSTunnelAsync(tun *wsSSHTunnel) {
	if tun == nil {
		return
	}
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		c.closeWSTunnel(tun)
	}()
}

func (c *cloudBackend) runWorkspaceTunnelReaper() {
	interval := c.wsReapInterval
	if interval <= 0 {
		interval = wsTunnelReapInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case now := <-ticker.C:
			c.reapIdleWorkspaceTunnels(now)
		}
	}
}

func stopForwarderQuiet(fwd desktopForwarder) {
	if fwd == nil {
		return
	}
	if q, ok := fwd.(interface{ StopQuiet() }); ok {
		q.StopQuiet()
		return
	}
	fwd.Stop()
}

func projectWorkingAgents(p *cli.Project) int {
	if p == nil || p.Signals == nil {
		return 0
	}
	n := 0
	for _, a := range p.Signals.Agents {
		if a.State != "idle" && a.State != "needs_input" {
			n++
		}
	}
	return n
}

func (c *cloudBackend) workingSlugsSnapshot() map[string]bool {
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	if len(c.cachedProjects) == 0 {
		return nil
	}
	out := make(map[string]bool, len(c.cachedProjects))
	for i := range c.cachedProjects {
		p := &c.cachedProjects[i]
		if p.State == "running" && p.Resting == nil && projectWorkingAgents(p) > 0 {
			out[p.Slug] = true
		}
	}
	return out
}

func (c *cloudBackend) noteMachineActivity(slug string) {
	if slug == "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	rt := c.runtimes[slug]
	if rt != nil {
		rt.lastActiveAt = now
		rt.idleSuspended = false
	}
	c.mu.Unlock()
}

func (c *cloudBackend) isMachineIdleSuspended(slug string) bool {
	if slug == "" {
		return false
	}
	c.mu.RLock()
	rt := c.runtimes[slug]
	suspended := rt != nil && rt.idleSuspended
	c.mu.RUnlock()
	return suspended
}

func (c *cloudBackend) reapIdleWorkspaceTunnels(now time.Time) {
	idleTTL := c.wsIdleTTL
	if idleTTL <= 0 {
		idleTTL = wsTunnelIdleTTL
	}
	noAutoTTL := c.wsIdleTTLNoAutoFwd
	if noAutoTTL <= 0 {
		noAutoTTL = wsTunnelIdleTTLNoAutoForward
	}

	workingSlugs := c.workingSlugsSnapshot()

	var (
		toClose         []*wsSSHTunnel
		toCancel        []context.CancelFunc
		toStopFwdsQuiet []desktopForwarder
		toCloseMasters  []string
		changed         bool
	)
	c.mu.Lock()
	for slug, rt := range c.runtimes {
		if tun := rt.wsTunnel; tun != nil {
			if tun.activePTY.Load() == 0 {
				ttl := idleTTL
				if tun.activeSSE.Load() == 0 && (!rt.autoEnabled || c.autoDisabled[slug]) {
					ttl = noAutoTTL
				}
				last := time.Unix(0, tun.lastUsed.Load())
				if now.Sub(last) >= ttl {
					rt.wsTunnel = nil
					toClose = append(toClose, tun)
				}
			}
		}

		// Release idle SSH ControlMaster + DesktopForwarder when the machine
		// has no active tunnels, bridge, browser viewer, wsTunnel, working
		// agents, or recent interactive activity for idleTTL (DECISIONS I-3045).
		if rt.wsTunnel == nil &&
			len(c.forwards[slug]) == 0 &&
			len(c.reverses[slug]) == 0 &&
			rt.bridge == nil && !rt.bridgeStarting &&
			!rt.browserActive && rt.viewers.Load() == 0 &&
			!workingSlugs[slug] &&
			!rt.lastActiveAt.IsZero() && now.Sub(rt.lastActiveAt) >= idleTTL &&
			(rt.forwarder != nil || rt.autoCancel != nil || rt.target.Valid() || c.pids[slug] > 0) {
			rt.idleSuspended = true
			if rt.autoCancel != nil {
				toCancel = append(toCancel, rt.autoCancel)
				rt.autoCancel = nil
				rt.autoConnecting = false
			}
			if rt.forwarder != nil {
				toStopFwdsQuiet = append(toStopFwdsQuiet, rt.forwarder)
				rt.forwarder = nil
				changed = true
			}
			if rt.target.Valid() || c.pids[slug] > 0 {
				rt.target = cli.SSHTarget{}
				rt.lastMasterCheck = time.Time{}
				delete(c.pids, slug)
				toCloseMasters = append(toCloseMasters, slug)
				changed = true
			}
		}
	}
	var tunnels TunnelsResponse
	if changed {
		tunnels = c.tunnelsSnapshotLocked("")
	}
	c.mu.Unlock()

	for _, cancel := range toCancel {
		cancel()
	}
	for _, tun := range toClose {
		c.closeWSTunnel(tun)
	}
	for _, fwd := range toStopFwdsQuiet {
		stopForwarderQuiet(fwd)
	}
	if len(toCloseMasters) > 0 {
		env, _ := c.getEnv()
		if env != nil {
			for _, slug := range toCloseMasters {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				c.closeSSHMasterFn(ctx, env, slug)
				cancel()
			}
		}
	}
	if changed {
		c.hub.Publish("tunnel_updated", "", tunnels)
	}
}

func (c *cloudBackend) getOrCreateRuntimeLocked(slug string) *cloudMachineRuntime {
	rt, ok := c.runtimes[slug]
	if !ok {
		rt = &cloudMachineRuntime{
			slug:         slug,
			autoEnabled:  !c.autoDisabled[slug],
			lastActiveAt: time.Now(),
		}
		c.runtimes[slug] = rt
	}
	return rt
}

// ---------- Non-Blocking Auth / Metadata Cache & Singleflight ----------

func (c *cloudBackend) warmStartupAsync() {
	c.refreshMeAsync()
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		if c.ctx.Err() != nil {
			return
		}
		warmCtx, cancel := context.WithTimeout(c.ctx, cloudMetadataTimeout)
		defer cancel()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = c.fetchProjects(warmCtx, false)
		}()
		go func() {
			defer wg.Done()
			_, _ = c.fetchQuestions(warmCtx, false)
		}()
		wg.Wait()
	}()
}

func (c *cloudBackend) refreshMeAsync() {
	if c.ctx.Err() != nil {
		return
	}
	c.cacheMu.Lock()
	if c.meRefreshing {
		c.cacheMu.Unlock()
		return
	}
	c.meRefreshing = true
	c.cacheMu.Unlock()

	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		defer func() {
			c.cacheMu.Lock()
			c.meRefreshing = false
			c.cacheMu.Unlock()
		}()

		env, src := c.getEnv()
		if src == "none" || env == nil || env.Client == nil {
			return
		}
		meCtx, cancel := context.WithTimeout(c.ctx, cloudMeTimeout)
		defer cancel()
		me, err := env.Client.GetMe(meCtx)
		now := time.Now()

		c.cacheMu.Lock()
		prevUserID := ""
		if c.cachedMe != nil {
			prevUserID = c.cachedMe.ID
		}
		accountSwitched := false
		authLost := false
		if err == nil {
			nextMe := mapCLIMe(me)
			if prevUserID != "" && nextMe != nil && nextMe.ID != prevUserID {
				accountSwitched = true
			}
			c.cachedMe = nextMe
			c.meFetchedAt = now
			c.meLastErrAt = time.Time{}
			c.meInvalid = false
		} else if isAuthLossErr(err) {
			c.cachedMe = nil
			c.meFetchedAt = now
			c.meLastErrAt = time.Time{}
			c.meInvalid = true
			authLost = true
		} else {
			c.meLastErrAt = now
		}
		c.cacheMu.Unlock()
		if authLost {
			c.handleExternalAuthLoss()
		} else if accountSwitched {
			c.teardownAllRuntimes()
			c.cacheMu.Lock()
			c.cachedProjects = nil
			c.projectsBySlug = make(map[string]cli.Project)
			c.projectsByID = make(map[string]cli.Project)
			c.projectsFetchedAt = time.Time{}
			c.cachedQuestions = nil
			c.questionsFetchedAt = time.Time{}
			c.cacheMu.Unlock()
			c.mu.RLock()
			tunnels := c.tunnelsSnapshotLocked("")
			c.mu.RUnlock()
			c.hub.Publish("tunnel_updated", "", tunnels)
			c.hub.Publish("fleet_updated", "", FleetResponse{Machines: []DesktopMachine{}})
		}
	}()
}

func (c *cloudBackend) invalidateMetadataCache() {
	c.cacheMu.Lock()
	c.projectsFetchedAt = time.Time{}
	c.questionsFetchedAt = time.Time{}
	c.cacheMu.Unlock()
}

func (c *cloudBackend) clearAllCaches() {
	c.cacheMu.Lock()
	c.cachedMe = nil
	c.meFetchedAt = time.Time{}
	c.meLastErrAt = time.Time{}
	c.meInvalid = false
	c.cachedProjects = nil
	c.projectsBySlug = make(map[string]cli.Project)
	c.projectsByID = make(map[string]cli.Project)
	c.projectsFetchedAt = time.Time{}
	c.cachedQuestions = nil
	c.questionsFetchedAt = time.Time{}
	c.cacheMu.Unlock()
}

func (c *cloudBackend) updateProjectsCache(ps []cli.Project) {
	copied := append([]cli.Project(nil), ps...)
	bySlug := make(map[string]cli.Project, len(copied))
	byID := make(map[string]cli.Project, len(copied))
	for _, p := range copied {
		bySlug[strings.ToLower(p.Slug)] = p
		byID[p.ID] = p
	}
	c.cacheMu.Lock()
	c.cachedProjects = copied
	c.projectsBySlug = bySlug
	c.projectsByID = byID
	c.projectsFetchedAt = time.Now()
	c.meInvalid = false
	c.cacheMu.Unlock()
}

func (c *cloudBackend) updateQuestionsCache(qs []cli.Question) {
	copied := append([]cli.Question(nil), qs...)
	c.cacheMu.Lock()
	c.cachedQuestions = copied
	c.questionsFetchedAt = time.Now()
	c.cacheMu.Unlock()
}

func (c *cloudBackend) fetchProjects(ctx context.Context, force bool) ([]cli.Project, error) {
	if !force {
		c.cacheMu.RLock()
		if !c.projectsFetchedAt.IsZero() && time.Since(c.projectsFetchedAt) < cloudFleetCoalesceTTL {
			out := append([]cli.Project(nil), c.cachedProjects...)
			c.cacheMu.RUnlock()
			return out, nil
		}
		c.cacheMu.RUnlock()
	}

	c.flightMu.Lock()
	if !force && c.projectFlight != nil {
		f := c.projectFlight
		c.flightMu.Unlock()
		select {
		case <-f.done:
			if f.err != nil {
				return nil, f.err
			}
			return append([]cli.Project(nil), f.ps...), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	f := &projectFetchFlight{done: make(chan struct{})}
	c.projectFlight = f
	c.flightMu.Unlock()

	// Run the shared flight under c.ctx with a bounded timeout so cancelling one
	// caller never aborts the fetch for coalesced peers, while Shutdown cancels immediately.
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		env, _ := c.getEnv()
		reqCtx, cancel := context.WithTimeout(c.ctx, cloudMetadataTimeout)
		defer cancel()

		ps, err := env.Client.ListProjects(reqCtx)
		if err == nil {
			c.updateProjectsCache(ps)
			c.reconcileAutoForward(ps)
		} else if isAuthLossErr(err) {
			c.cacheMu.Lock()
			c.meInvalid = true
			c.cachedMe = nil
			c.cacheMu.Unlock()
			c.handleExternalAuthLoss()
		}

		f.ps = ps
		f.err = err
		c.flightMu.Lock()
		if c.projectFlight == f {
			c.projectFlight = nil
		}
		c.flightMu.Unlock()
		close(f.done)
	}()

	select {
	case <-f.done:
		if f.err != nil {
			return nil, f.err
		}
		return append([]cli.Project(nil), f.ps...), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cloudBackend) fetchQuestions(ctx context.Context, force bool) ([]cli.Question, error) {
	if !force {
		c.cacheMu.RLock()
		if !c.questionsFetchedAt.IsZero() && time.Since(c.questionsFetchedAt) < cloudFleetCoalesceTTL {
			out := append([]cli.Question(nil), c.cachedQuestions...)
			c.cacheMu.RUnlock()
			return out, nil
		}
		c.cacheMu.RUnlock()
	}

	c.flightMu.Lock()
	if !force && c.questionFlight != nil {
		f := c.questionFlight
		c.flightMu.Unlock()
		select {
		case <-f.done:
			if f.err != nil {
				return nil, f.err
			}
			return append([]cli.Question(nil), f.qs...), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	f := &questionFetchFlight{done: make(chan struct{})}
	c.questionFlight = f
	c.flightMu.Unlock()

	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		env, _ := c.getEnv()
		reqCtx, cancel := context.WithTimeout(c.ctx, cloudMetadataTimeout)
		defer cancel()

		qs, err := env.Client.ListQuestions(reqCtx)
		if err == nil {
			c.updateQuestionsCache(qs)
		}

		f.qs = qs
		f.err = err
		c.flightMu.Lock()
		if c.questionFlight == f {
			c.questionFlight = nil
		}
		c.flightMu.Unlock()
		close(f.done)
	}()

	select {
	case <-f.done:
		if f.err != nil {
			return nil, f.err
		}
		return append([]cli.Question(nil), f.qs...), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cloudBackend) lookupCachedProject(idOrSlug string) (cli.Project, bool, bool) {
	key := strings.ToLower(idOrSlug)
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	if c.projectsFetchedAt.IsZero() {
		return cli.Project{}, false, false
	}
	age := time.Since(c.projectsFetchedAt)
	if age > cloudProjectCacheTTL {
		return cli.Project{}, false, false
	}
	if p, ok := c.projectsByID[idOrSlug]; ok {
		return p, true, age < cloudNotRunningFastTTL
	}
	if p, ok := c.projectsBySlug[key]; ok {
		return p, true, age < cloudNotRunningFastTTL
	}
	return cli.Project{}, false, false
}

func (c *cloudBackend) lookupCachedSlug(idOrSlug string) string {
	key := strings.ToLower(idOrSlug)
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	if p, ok := c.projectsByID[idOrSlug]; ok {
		return p.Slug
	}
	if p, ok := c.projectsBySlug[key]; ok {
		return p.Slug
	}
	return idOrSlug
}

func (c *cloudBackend) resolveProject(ctx context.Context, idOrSlug string) (*cli.Project, error) {
	p, _, err := c.resolveProjectCached(ctx, idOrSlug)
	return p, err
}

func (c *cloudBackend) resolveProjectCached(ctx context.Context, idOrSlug string) (*cli.Project, bool, error) {
	if p, ok, fresh := c.lookupCachedProject(idOrSlug); ok {
		cp := p
		return &cp, fresh, nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, cloudMetadataTimeout)
	defer cancel()
	ps, err := c.fetchProjects(fetchCtx, false)
	if err != nil {
		return nil, false, mapCLIError(err)
	}
	for i := range ps {
		if ps[i].ID == idOrSlug || strings.EqualFold(ps[i].Slug, idOrSlug) {
			cp := ps[i]
			return &cp, true, nil
		}
	}
	return nil, false, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Machine %q not found.", idOrSlug), map[string]any{"machine": idOrSlug})
}

// ---------- Health & Auth ----------

func (c *cloudBackend) Health(_ context.Context) HealthResponse {
	env, src := c.getEnv()
	if src == "none" {
		shouldReload := false
		c.cacheMu.Lock()
		if time.Since(c.lastAuthReloadAt) >= cloudAuthReloadThrottle {
			c.lastAuthReloadAt = time.Now()
			shouldReload = true
		}
		c.cacheMu.Unlock()
		if shouldReload {
			nextEnv, nextSrc := cli.ReloadDesktopAuth(env)
			if nextSrc != "none" {
				c.setEnv(nextEnv, nextSrc)
				env, src = nextEnv, nextSrc
				c.cacheMu.Lock()
				c.meInvalid = false
				c.cacheMu.Unlock()
				c.bgWG.Add(1)
				go func() {
					defer c.bgWG.Done()
					cli.KeepTokenFresh(c.ctx, nextEnv)
				}()
				c.warmStartupAsync()
			}
		}
	}

	resp := HealthResponse{
		OK:         true,
		Version:    c.version,
		Mode:       "cloud",
		AuthSource: src,
		APIURL:     env.Cfg.APIURL,
	}

	c.mu.RLock()
	for _, fwds := range c.forwards {
		resp.ActiveTunnels += len(fwds)
	}
	for _, revs := range c.reverses {
		resp.ActiveTunnels += len(revs)
	}
	for _, rt := range c.runtimes {
		if rt.bridge != nil && rt.bridge.Status().Active {
			resp.ActiveBridges++
		}
	}
	c.mu.RUnlock()

	if src == "none" {
		return resp
	}

	needRefresh := false
	c.cacheMu.RLock()
	resp.Authenticated = !c.meInvalid
	if c.cachedMe != nil {
		u := *c.cachedMe
		resp.User = &u
	}
	resp.TotalMachines = len(c.cachedProjects)
	for i := range c.cachedProjects {
		if c.cachedProjects[i].State == "running" {
			resp.ActiveMachines++
		}
	}
	for i := range c.cachedQuestions {
		if c.cachedQuestions[i].State == "pending" {
			resp.PendingAsks++
		}
	}
	if !c.meRefreshing {
		stale := c.meFetchedAt.IsZero() || time.Since(c.meFetchedAt) > cloudMeCacheTTL
		errCooldown := c.meLastErrAt.IsZero() || time.Since(c.meLastErrAt) > cloudMeErrRetryAfter
		needRefresh = stale && errCooldown
	}
	c.cacheMu.RUnlock()

	if needRefresh {
		c.refreshMeAsync()
	}
	return resp
}

func (c *cloudBackend) Login(ctx context.Context, req LoginRequest) (int, LoginResponse, error) {
	env, _ := c.getEnv()
	method := strings.ToLower(strings.TrimSpace(req.Method))
	if method == "" {
		method = "pkce"
	}
	openBrowser := true
	if req.OpenBrowser != nil {
		openBrowser = *req.OpenBrowser
	}

	switch method {
	case "pkce":
		nextEnv, me, authURL, err := cli.DesktopLoginPKCE(ctx, env, openBrowser)
		if err != nil {
			return 0, LoginResponse{}, mapCLIError(err)
		}
		c.cacheMu.RLock()
		prevUserID := ""
		if c.cachedMe != nil {
			prevUserID = c.cachedMe.ID
		}
		c.cacheMu.RUnlock()
		if prevUserID != "" && me != nil && prevUserID != me.ID {
			c.teardownAllRuntimes()
		}
		c.setEnv(nextEnv, cli.AuthSourceOf(nextEnv))
		c.mu.Lock()
		c.sshRateLimitUntil = time.Time{}
		c.mu.Unlock()
		c.cacheMu.Lock()
		c.cachedMe = mapCLIMe(me)
		c.meFetchedAt = time.Now()
		c.meLastErrAt = time.Time{}
		c.meInvalid = false
		c.projectsFetchedAt = time.Time{}
		c.questionsFetchedAt = time.Time{}
		c.cacheMu.Unlock()

		c.bgWG.Add(1)
		go func() {
			defer c.bgWG.Done()
			cli.KeepTokenFresh(c.ctx, nextEnv)
		}()
		if fleet, ferr := c.fleetWithForce(ctx, true); ferr == nil {
			c.hub.Publish("fleet_updated", "", fleet)
		}
		return http.StatusOK, LoginResponse{
			Status:  "authenticated",
			AuthURL: authURL,
			User:    mapCLIMe(me),
		}, nil

	case "device_code":
		info, resCh, err := cli.DesktopLoginDeviceStart(c.ctx, env, openBrowser)
		if err != nil {
			return 0, LoginResponse{}, mapCLIError(err)
		}
		c.bgWG.Add(1)
		go func() {
			defer c.bgWG.Done()
			select {
			case <-c.ctx.Done():
				return
			case res := <-resCh:
				if res.Err == nil && res.Env != nil {
					c.cacheMu.RLock()
					prevUserID := ""
					if c.cachedMe != nil {
						prevUserID = c.cachedMe.ID
					}
					c.cacheMu.RUnlock()
					if prevUserID != "" && res.Me != nil && prevUserID != res.Me.ID {
						c.teardownAllRuntimes()
					}
					c.setEnv(res.Env, cli.AuthSourceOf(res.Env))
					c.mu.Lock()
					c.sshRateLimitUntil = time.Time{}
					c.mu.Unlock()
					c.cacheMu.Lock()
					c.cachedMe = mapCLIMe(res.Me)
					c.meFetchedAt = time.Now()
					c.meLastErrAt = time.Time{}
					c.meInvalid = false
					c.projectsFetchedAt = time.Time{}
					c.questionsFetchedAt = time.Time{}
					c.cacheMu.Unlock()

					c.bgWG.Add(1)
					go func() {
						defer c.bgWG.Done()
						cli.KeepTokenFresh(c.ctx, res.Env)
					}()
					if fleet, ferr := c.fleetWithForce(c.ctx, true); ferr == nil {
						c.hub.Publish("fleet_updated", "", fleet)
					}
				}
			}
		}()
		return http.StatusAccepted, LoginResponse{
			Status:                  "pending",
			UserCode:                info.UserCode,
			VerificationURI:         info.VerificationURI,
			VerificationURIComplete: info.VerificationURIComplete,
			ExpiresIn:               info.ExpiresIn,
		}, nil

	default:
		return 0, LoginResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", fmt.Sprintf("Unsupported login method %q.", req.Method), nil)
	}
}

func (c *cloudBackend) Logout(ctx context.Context) error {
	c.teardownAllRuntimes()
	c.mu.Lock()
	c.autoDisabled = make(map[string]bool)
	c.mu.Unlock()
	c.clearAllCaches()
	if c.archive != nil {
		_ = c.archive.Clear()
	}

	env, _ := c.getEnv()
	logoutCtx, cancel := context.WithTimeout(ctx, cloudMetadataTimeout)
	defer cancel()
	nextEnv, err := cli.DesktopLogout(logoutCtx, env)
	if nextEnv != nil {
		c.setEnv(nextEnv, "none")
	} else {
		c.setEnv(env, "none")
	}
	c.hub.Publish("fleet_updated", "", FleetResponse{Machines: []DesktopMachine{}})
	if err != nil {
		return mapCLIError(err)
	}
	return nil
}

// ---------- Fleet & Lifecycle ----------

func (c *cloudBackend) Fleet(ctx context.Context) (FleetResponse, error) {
	return c.fleetWithForce(ctx, false)
}

func (c *cloudBackend) fleetWithForce(ctx context.Context, force bool) (FleetResponse, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, cloudMetadataTimeout)
	defer cancel()

	var (
		ps   []cli.Project
		perr error
		qs   []cli.Question
		qerr error
		wg   sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		ps, perr = c.fetchProjects(fetchCtx, force)
	}()
	go func() {
		defer wg.Done()
		qs, qerr = c.fetchQuestions(fetchCtx, force)
	}()
	wg.Wait()

	if perr != nil {
		return FleetResponse{}, mapCLIError(perr)
	}

	asksByMachine := map[string]int{}
	totalAsks := 0
	if qerr == nil {
		for _, q := range qs {
			if q.State == "pending" {
				asksByMachine[q.Project]++
				totalAsks++
			}
		}
	}

	c.mu.RLock()
	machines := make([]DesktopMachine, 0, len(ps))
	activeCount := 0
	needsYou := 0
	for i := range ps {
		dm := c.enrichProjectLocked(&ps[i], asksByMachine[ps[i].Slug])
		machines = append(machines, dm)
		if dm.State == "running" {
			activeCount++
		}
		needsYou += dm.PendingAsks
	}
	c.mu.RUnlock()

	if c.archive != nil && len(machines) > 0 {
		validSlugs := make(map[string]struct{}, len(machines))
		for _, m := range machines {
			if m.State != "destroyed" && m.Slug != "" {
				validSlugs[m.Slug] = struct{}{}
			}
		}
		if len(validSlugs) > 0 {
			c.archive.EnqueuePruneMachines(validSlugs)
		}
	}

	return FleetResponse{
		Machines:      machines,
		NeedsYouCount: needsYou,
		ActiveCount:   activeCount,
		PendingAsks:   totalAsks,
	}, nil
}

func (c *cloudBackend) enrichProjectLocked(p *cli.Project, pendingAsks int) DesktopMachine {
	size := p.Class
	if p.Sized != nil && !*p.Sized {
		size = "owned"
	}
	if size == "" {
		size = "small"
	}
	memMB, _ := sizeDefaults(size)
	if p.VM != nil && p.VM.MemBytes > 0 {
		memMB = int(p.VM.MemBytes / (1024 * 1024))
	}
	memUsedMB := int(p.MemUsedBytes / (1024 * 1024))
	diskGB := int(p.VolumeBytes / (1024 * 1024 * 1024))
	if diskGB == 0 && p.RootSizeBytes > 0 {
		diskGB = int(p.RootSizeBytes / (1024 * 1024 * 1024))
	}
	diskUsedGB := float64(p.RootUsedBytes) / (1024 * 1024 * 1024)

	var resting *MachineResting
	if p.Resting != nil {
		tier := p.Resting.Tier
		if tier == "" {
			tier = "paused"
		}
		resting = &MachineResting{
			Since: p.Resting.Since.UTC().Format(time.RFC3339),
			Tier:  tier,
		}
	}
	var startedAt *string
	if p.StartedAt != nil {
		s := p.StartedAt.UTC().Format(time.RFC3339)
		startedAt = &s
	}
	repo := p.RemoteURL
	if p.CloneRepository != nil && *p.CloneRepository != "" {
		repo = *p.CloneRepository
	}

	rt := c.runtimes[p.Slug]
	// Auto-forward is ON by default for every running machine unless explicitly disabled.
	autoFwd := p.State == "running" && !c.autoDisabled[p.Slug]
	bridgeActive := rt != nil && rt.bridge != nil && rt.bridge.Status().Active
	browserActive := rt != nil && rt.browserActive
	fwds := len(c.forwards[p.Slug])
	revs := len(c.reverses[p.Slug])
	sshConnected := p.State == "running" && (c.pids[p.Slug] > 0 || (rt != nil && rt.target.Valid()))
	var wsTransport, browserTransport string
	if p.State == "running" {
		if rt != nil && rt.wsTunnel != nil && !rt.wsTunnel.closed.Load() {
			wsTransport = "ssh"
		} else {
			wsTransport = "cloud_proxy"
		}
		switch {
		case rt != nil && rt.browserMode == "ssh_vnc":
			browserTransport = "ssh_vnc"
		case rt != nil && rt.browserMode == "gateway_ticket":
			browserTransport = "gateway_ws"
		case sshConnected:
			browserTransport = "ssh_vnc"
		default:
			browserTransport = "gateway_ws"
		}
	}

	return DesktopMachine{
		ID:                 p.ID,
		Slug:               p.Slug,
		Name:               p.Name,
		State:              p.State,
		Resting:            resting,
		Size:               size,
		HostName:           p.HostName,
		Placement:          p.Placement,
		IsLocal:            false,
		MemoryMB:           memMB,
		MemoryUsedMB:       memUsedMB,
		DiskGB:             diskGB,
		DiskUsedGB:         diskUsedGB,
		KeepAwake:          p.KeepAwake,
		NotifyWhenAway:     false,
		DefaultRepo:        repo,
		GuestRuntime:       p.GuestRuntime,
		BaseVersion:        p.BaseVersion,
		PendingBaseVersion: p.PendingBaseVersion,
		HostUnreachable:    p.HostUnreachable,
		LastError:          p.LastError,
		ActivePorts:        fwds,
		ActiveTunnels:      fwds + revs,
		AutoForwardEnabled: autoFwd,
		BridgeActive:       bridgeActive,
		BrowserActive:      browserActive,
		PendingApprovals:   pendingAsks,
		PendingAsks:        pendingAsks,
		ActiveThreads:      projectWorkingAgents(p),
		WorkspaceTransport: wsTransport,
		BrowserTransport:   browserTransport,
		SSHConnected:       sshConnected,
		CreatedAt:          p.CreatedAt.UTC().Format(time.RFC3339),
		StartedAt:          startedAt,
	}
}

func (c *cloudBackend) CreateMachine(ctx context.Context, req CreateMachineRequest) (MachineActionResponse, error) {
	env, _ := c.getEnv()
	size := req.Size
	if size == "" {
		size = env.Cfg.DefaultSize
	}
	if size == "" {
		size = "small"
	}
	p, err := env.Client.CreateProject(ctx, cli.CreateProjectRequest{
		Name:      strings.TrimSpace(req.Name),
		RemoteURL: strings.TrimSpace(req.Repo),
		Class:     size,
		Clone:     req.Clone,
		Placement: req.Placement,
		Host:      req.Host,
	})
	if err != nil {
		return MachineActionResponse{}, mapCLIError(err)
	}
	c.invalidateMetadataCache()
	c.mu.RLock()
	dm := c.enrichProjectLocked(p, 0)
	c.mu.RUnlock()
	if fleet, ferr := c.fleetWithForce(ctx, true); ferr == nil {
		c.hub.Publish("fleet_updated", p.Slug, fleet)
	}
	return MachineActionResponse{Machine: dm, OpID: p.OpID}, nil
}

func (c *cloudBackend) MachineAction(ctx context.Context, id, action string, req MachineActionRequest) (MachineActionResponse, error) {
	env, _ := c.getEnv()
	p, err := c.resolveProject(ctx, id)
	if err != nil {
		return MachineActionResponse{}, err
	}
	wait := true
	if req.Wait != nil {
		wait = *req.Wait
	}
	snapshot := true
	if req.Snapshot != nil {
		snapshot = *req.Snapshot
	}

	var opID string
	switch action {
	case "start":
		c.noteMachineActivity(p.Slug)
		res, err := env.Client.StartProject(ctx, p.ID)
		if err != nil {
			return MachineActionResponse{}, mapCLIError(err)
		}
		opID = res.OpID
		if wait && opID != "" {
			if _, err := cli.WaitOp(ctx, env.Client, p.ID, opID); err != nil {
				return MachineActionResponse{}, mapCLIError(err)
			}
		}
	case "stop":
		if c.archive != nil {
			_ = c.archive.Flush(ctx)
		}
		c.teardownMachineRuntime(p.Slug)
		opID, err = env.Client.StopProject(ctx, p.ID, snapshot)
		if err != nil {
			return MachineActionResponse{}, mapCLIError(err)
		}
		if wait && opID != "" {
			if _, err := cli.WaitOp(ctx, env.Client, p.ID, opID); err != nil {
				return MachineActionResponse{}, mapCLIError(err)
			}
		}
	case "wake":
		c.noteMachineActivity(p.Slug)
		if err := env.Client.WakeProject(ctx, p.ID); err != nil {
			return MachineActionResponse{}, mapCLIError(err)
		}
	case "restart":
		c.noteMachineActivity(p.Slug)
		c.teardownMachineRuntime(p.Slug)
		if p.State == "running" {
			stopOp, err := env.Client.StopProject(ctx, p.ID, false)
			if err != nil {
				return MachineActionResponse{}, mapCLIError(err)
			}
			if stopOp != "" {
				if _, err := cli.WaitOp(ctx, env.Client, p.ID, stopOp); err != nil {
					return MachineActionResponse{}, mapCLIError(err)
				}
			}
		}
		res, err := env.Client.StartProject(ctx, p.ID)
		if err != nil {
			return MachineActionResponse{}, mapCLIError(err)
		}
		opID = res.OpID
		if wait && opID != "" {
			if _, err := cli.WaitOp(ctx, env.Client, p.ID, opID); err != nil {
				return MachineActionResponse{}, mapCLIError(err)
			}
		}
	case "freeze":
		if c.archive != nil {
			_ = c.archive.Flush(ctx)
		}
		c.teardownMachineRuntime(p.Slug)
		res, err := env.Client.FreezeProject(ctx, p.ID)
		if err != nil {
			return MachineActionResponse{}, mapCLIError(err)
		}
		if res != nil {
			opID = res.OpID
		}
		if wait && opID != "" {
			if _, err := cli.WaitOp(ctx, env.Client, p.ID, opID); err != nil {
				return MachineActionResponse{}, mapCLIError(err)
			}
		}
	case "pause":
		return MachineActionResponse{}, newHTTPError(http.StatusConflict, "conflict", "Machines pause automatically when idle.", nil)
	case "size":
		if opID, err = c.changeMachineSize(ctx, env, p.ID, req.Size); err != nil {
			c.invalidateMetadataCache()
			return MachineActionResponse{}, err
		}
	default:
		return MachineActionResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", fmt.Sprintf("Unknown lifecycle action %q.", action), nil)
	}

	c.invalidateMetadataCache()
	updated, err := env.Client.GetProject(ctx, p.ID)
	if err != nil {
		updated = p
	}
	c.mu.RLock()
	dm := c.enrichProjectLocked(updated, 0)
	c.mu.RUnlock()
	if fleet, ferr := c.fleetWithForce(ctx, true); ferr == nil {
		c.hub.Publish("fleet_updated", updated.Slug, fleet)
	}
	return MachineActionResponse{Machine: dm, OpID: opID}, nil
}

// sizeChangeTimeout bounds a size change: a stop, the change and a start.
const sizeChangeTimeout = 10 * time.Minute

// changeMachineSize is `repose resize --size` (DECISIONS I-260). The api takes
// a new size only while the machine is stopped, so a running one is stopped,
// changed and started again, without the snapshot a size change does not need
// (I-595). A stopped one takes the size and stays stopped. It returns the
// start's op id, "" when nothing had to start.
func (c *cloudBackend) changeMachineSize(ctx context.Context, env *cli.Env, id, size string) (string, error) {
	if memMB, _ := sizeDefaults(size); memMB == 0 {
		return "", newHTTPError(http.StatusBadRequest, "invalid_argument", "Size must be tiny, small, large, or xl.", nil)
	}
	// Read now and not from the fleet's cache: the state decides what follows.
	p, err := env.Client.GetProject(ctx, id)
	if err != nil {
		return "", mapCLIError(err)
	}
	if p.Sized != nil && !*p.Sized {
		return "", newHTTPError(http.StatusConflict, "conflict", fmt.Sprintf("%s runs on a host of your own, so it has no size to change.", p.Slug), nil)
	}
	if p.Class == size {
		return "", nil
	}
	change := cli.PatchProjectRequest{Class: &size}
	switch p.State {
	case "stopped":
		_, err := env.Client.PatchProject(ctx, p.ID, change)
		return "", mapCLIError(err)
	case "running":
	default:
		return "", newHTTPError(http.StatusConflict, "conflict", fmt.Sprintf("%s is %s. Its size can be changed once it is running or stopped.", p.Slug, p.State), nil)
	}

	c.noteMachineActivity(p.Slug)
	if c.archive != nil {
		_ = c.archive.Flush(ctx)
	}
	c.teardownMachineRuntime(p.Slug)

	// From here on the request may go (its window closed, or it stopped
	// waiting) and the change still finishes: cut off after the stop, it would
	// leave the machine off.
	ctx, cancel := context.WithTimeout(c.ctx, sizeChangeTimeout)
	defer cancel()
	stopOp, err := env.Client.StopProject(ctx, p.ID, false)
	if err == nil && stopOp != "" {
		_, err = cli.WaitOp(ctx, env.Client, p.ID, stopOp)
	}
	if err != nil {
		return "", leadError(fmt.Sprintf("%s did not finish stopping, so it is still %s.", p.Slug, p.Class), err)
	}
	// Changed or refused, the machine was running and starts again.
	_, changeErr := env.Client.PatchProject(ctx, p.ID, change)
	var startOp string
	res, err := env.Client.StartProject(ctx, p.ID)
	if err == nil && res.OpID != "" {
		startOp = res.OpID
		_, err = cli.WaitOp(ctx, env.Client, p.ID, startOp)
	}
	switch {
	case changeErr != nil && err != nil:
		return "", leadError(fmt.Sprintf("%s is still %s, and it did not start again.", p.Slug, p.Class), changeErr)
	case changeErr != nil:
		return "", mapCLIError(changeErr)
	case err != nil:
		return "", leadError(fmt.Sprintf("%s is %s now, but it did not finish starting.", p.Slug, size), err)
	}
	return startOp, nil
}

// leadError is err as the daemon answers it, with lead in front of its message.
func leadError(lead string, err error) error {
	var he *httpError
	if !errors.As(mapCLIError(err), &he) {
		return err
	}
	out := *he
	out.Message = lead + " " + out.Message
	return &out
}

// ---------- Port Tunnels & Default-On Background Auto-Forward ----------

func (c *cloudBackend) autoForwardBackoff(failures int) time.Duration {
	base := c.autoFwdBackoffMin
	if base <= 0 {
		base = cloudAutoFwdBackoffBase
	}
	if failures <= 1 {
		return base
	}
	d := base
	for i := 1; i < failures && d < cloudAutoFwdBackoffMax; i++ {
		d *= 2
	}
	if d > cloudAutoFwdBackoffMax {
		d = cloudAutoFwdBackoffMax
	}
	return d
}

func (c *cloudBackend) recordSSHRateLimit() {
	cd := c.sshRateLimitCooldown
	if cd <= 0 {
		cd = cloudSSHRateLimitCooldown
	}
	var toCancel []context.CancelFunc
	c.mu.Lock()
	c.sshRateLimitUntil = time.Now().Add(cd)
	for _, rt := range c.runtimes {
		if rt.autoCancel != nil {
			toCancel = append(toCancel, rt.autoCancel)
			rt.autoCancel = nil
			rt.autoConnecting = false
		}
	}
	c.mu.Unlock()
	for _, cancel := range toCancel {
		cancel()
	}
}

func (c *cloudBackend) inSSHRateLimitCooldown() bool {
	c.mu.RLock()
	until := c.sshRateLimitUntil
	c.mu.RUnlock()
	return !until.IsZero() && time.Now().Before(until)
}

func isAuthLossErr(err error) bool {
	if cli.IsNotLoggedIn(err) {
		return true
	}
	if ae, ok := cli.IsAPIError(err); ok && ae.Status == http.StatusUnauthorized {
		return true
	}
	return false
}

// handleExternalAuthLoss tears down active SSH runtimes/forwarders when API
// calls discover that credentials were revoked or removed externally (e.g.
// `repose logout` in a terminal), preventing background forwarders from
// hammering the gateway without a certificate (DECISIONS I-2775).
func (c *cloudBackend) handleExternalAuthLoss() {
	c.teardownAllRuntimes()
	c.mu.RLock()
	tunnels := c.tunnelsSnapshotLocked("")
	c.mu.RUnlock()
	c.hub.Publish("tunnel_updated", "", tunnels)
}

// recheckAuthAfterSSHAuthLoss re-reads stored credentials when an SSH tunnel
// hits a certificate/auth refusal; if credentials were removed on disk (e.g.
// `repose logout` in a terminal), it transitions desktopd to logged-out and
// tears down all runtimes immediately. If credentials were replaced by another
// account (`repose logout && repose login`), it reloads them and triggers a
// `/me` refresh so the previous account's runtimes tear down immediately
// (DECISIONS I-2775).
func (c *cloudBackend) recheckAuthAfterSSHAuthLoss() {
	env, src := c.getEnv()
	if src == "env_token" || env == nil {
		return
	}
	nextEnv, nextSrc := cli.ReloadDesktopAuth(env)
	if nextSrc == "none" {
		c.setEnv(nextEnv, "none")
		c.clearAllCaches()
		c.handleExternalAuthLoss()
		return
	}
	c.setEnv(nextEnv, nextSrc)
	c.refreshMeAsync()
}

func (c *cloudBackend) handleForwarderFatal(slug string, fwd desktopForwarder, err error) {
	c.mu.Lock()
	if rt := c.runtimes[slug]; rt != nil {
		if rt.forwarder == fwd {
			rt.forwarder = nil
		}
		rt.target = cli.SSHTarget{}
		rt.lastMasterCheck = time.Time{}
		rt.autoFailures++
		rt.autoNextTry = time.Now().Add(c.autoForwardBackoff(rt.autoFailures))
	}
	c.forwards[slug] = nil
	delete(c.pids, slug)
	tunnels := c.tunnelsSnapshotLocked("")
	c.mu.Unlock()
	c.hub.Publish("tunnel_updated", slug, tunnels)

	if cli.IsGatewayRateLimited(err) {
		c.recordSSHRateLimit()
		return
	}
	if cli.IsSSHAuthError(err) || isAuthLossErr(err) {
		c.bgWG.Add(1)
		go func() {
			defer c.bgWG.Done()
			c.recheckAuthAfterSSHAuthLoss()
		}()
	}
}

func (c *cloudBackend) newForwarderForSlug(target cli.SSHTarget, slug string) desktopForwarder {
	fwd := c.newForwarderFn(target, slug, func(entries []cli.DesktopForwardEntry, masterPID int) {
		fwds := make([]ForwardTunnel, 0, len(entries))
		for _, e := range entries {
			fwds = append(fwds, ForwardTunnel{
				ID:         fmt.Sprintf("%s:out:%d", slug, e.GuestPort),
				Machine:    slug,
				Direction:  "guest_to_laptop",
				GuestPort:  e.GuestPort,
				GuestHost:  e.GuestHost,
				LaptopPort: e.LocalPort,
				Remapped:   e.Remapped,
				Process:    e.Process,
				URL:        e.URL,
				Status:     e.Status,
				Error:      e.Error,
			})
		}
		var staleTun *wsSSHTunnel
		c.mu.Lock()
		// Ignore late shutdown callbacks if auto-forward was disabled or runtime was torn down.
		rt := c.runtimes[slug]
		if rt == nil || !rt.autoEnabled {
			c.forwards[slug] = nil
		} else {
			c.forwards[slug] = fwds
		}
		if masterPID > 0 {
			c.pids[slug] = masterPID
			if rt != nil && rt.wsTunnel != nil && rt.wsTunnel.masterPID != 0 && rt.wsTunnel.masterPID != masterPID {
				staleTun = rt.wsTunnel
				rt.wsTunnel = nil
				rt.wsFailures = 0
				rt.wsNextTry = time.Time{}
			}
		}
		tunnels := c.tunnelsSnapshotLocked("")
		c.mu.Unlock()
		if staleTun != nil {
			c.closeWSTunnelAsync(staleTun)
		}
		c.hub.Publish("tunnel_updated", slug, tunnels)
	})
	if setter, ok := fwd.(interface{ SetOnFatal(func(error)) }); ok {
		setter.SetOnFatal(func(err error) {
			c.handleForwarderFatal(slug, fwd, err)
		})
	}
	return fwd
}

type pendingAutoConnect struct {
	ctx     context.Context
	project cli.Project
}

// reconcileAutoForward ensures every awake running machine has background
// auto-forwarding active by default unless explicitly opted out, and stops
// forwarders for stopped, resting, or deleted machines. Never blocks on SSH.
func (c *cloudBackend) reconcileAutoForward(projects []cli.Project) {
	if c.ctx.Err() != nil {
		return
	}
	present := make(map[string]struct{}, len(projects))
	var (
		toConnect       []pendingAutoConnect
		toStart         []desktopForwarder
		toStopFwds      []desktopForwarder
		toStopFwdsQuiet []desktopForwarder
		toCloseWSTuns   []*wsSSHTunnel
		toCloseMasters  []string
		toCancel        []context.CancelFunc
		toTeardown      []runtimeTeardown
		changed         bool
	)
	now := time.Now()

	c.mu.Lock()
	rateLimited := !c.sshRateLimitUntil.IsZero() && now.Before(c.sshRateLimitUntil)
	for i := range projects {
		p := projects[i]
		slug := p.Slug
		present[slug] = struct{}{}
		disabled := c.autoDisabled[slug]
		awakeRunning := p.State == "running" && p.Resting == nil

		if awakeRunning && !disabled {
			rt := c.getOrCreateRuntimeLocked(slug)
			if !rt.autoEnabled {
				rt.autoEnabled = true
				changed = true
			}
			if projectWorkingAgents(&p) > 0 {
				rt.idleSuspended = false
				rt.lastActiveAt = now
			}
			if !rt.idleSuspended && !rateLimited && rt.forwarder == nil && !rt.autoConnecting && !now.Before(rt.autoNextTry) {
				if rt.target.Valid() {
					fwd := c.newForwarderForSlug(rt.target, slug)
					if rt.reverser != nil {
						fwd.SetReverse(rt.reverser.List())
					}
					rt.forwarder = fwd
					toStart = append(toStart, fwd)
				} else {
					connCtx, connCancel := context.WithCancel(c.ctx)
					rt.autoConnecting = true
					rt.autoCancel = connCancel
					toConnect = append(toConnect, pendingAutoConnect{ctx: connCtx, project: p})
				}
			}
			continue
		}

		if p.State == "running" && p.Resting != nil {
			// Running but resting (paused/frozen): reflect user preference on
			// auto_forward_enabled, quietly stop SSH polling (without issuing
			// guest SSH commands), tear down any workspace SSH tunnel, and close
			// the ControlMaster so gateway_sessions closes and the resting guest
			// stays undisturbed (DECISIONS I-3045).
			rt := c.getOrCreateRuntimeLocked(slug)
			rt.idleSuspended = false
			want := !disabled
			if rt.autoEnabled != want {
				rt.autoEnabled = want
				changed = true
			}
			if rt.autoCancel != nil {
				toCancel = append(toCancel, rt.autoCancel)
				rt.autoCancel = nil
				rt.autoConnecting = false
			}
			if rt.forwarder != nil {
				toStopFwdsQuiet = append(toStopFwdsQuiet, rt.forwarder)
				rt.forwarder = nil
				changed = true
			}
			if rt.wsTunnel != nil {
				toCloseWSTuns = append(toCloseWSTuns, rt.wsTunnel)
				rt.wsTunnel = nil
			}
			if rt.target.Valid() || c.pids[slug] > 0 {
				rt.target = cli.SSHTarget{}
				rt.lastMasterCheck = time.Time{}
				delete(c.pids, slug)
				toCloseMasters = append(toCloseMasters, slug)
				changed = true
			}
			if len(c.forwards[slug]) > 0 {
				c.forwards[slug] = nil
				changed = true
			}
			continue
		}

		// Stopped/non-running OR explicitly disabled: stop any active forwarder.
		if rt := c.runtimes[slug]; rt != nil {
			if rt.autoEnabled {
				rt.autoEnabled = false
				changed = true
			}
			if rt.autoCancel != nil {
				toCancel = append(toCancel, rt.autoCancel)
				rt.autoCancel = nil
				rt.autoConnecting = false
			}
			if rt.forwarder != nil {
				toStopFwds = append(toStopFwds, rt.forwarder)
				rt.forwarder = nil
				changed = true
			}
			if len(c.forwards[slug]) > 0 {
				c.forwards[slug] = nil
				changed = true
			}
			if p.State != "running" {
				if rt.wsTunnel != nil {
					toCloseWSTuns = append(toCloseWSTuns, rt.wsTunnel)
					rt.wsTunnel = nil
				}
				rt.target = cli.SSHTarget{}
				rt.lastMasterCheck = time.Time{}
				rt.vncPassword = ""
				rt.browserActive = false
				rt.wsFailures = 0
				rt.wsNextTry = time.Time{}
				rt.autoFailures = 0
				rt.autoNextTry = time.Time{}
				delete(c.pids, slug)
			}
		}
	}

	// Clean up runtimes for machines that no longer exist in the account.
	for slug, rt := range c.runtimes {
		if _, ok := present[slug]; ok {
			continue
		}
		td := detachRuntimeLocked(rt)
		delete(c.runtimes, slug)
		delete(c.forwards, slug)
		delete(c.reverses, slug)
		delete(c.pids, slug)
		toTeardown = append(toTeardown, td)
		changed = true
	}

	var tunnels TunnelsResponse
	if changed {
		tunnels = c.tunnelsSnapshotLocked("")
	}
	c.mu.Unlock()

	for _, cancel := range toCancel {
		cancel()
	}
	for _, fwd := range toStart {
		fwd.Start(c.ctx)
	}
	if len(toStopFwds) > 0 || len(toStopFwdsQuiet) > 0 || len(toCloseWSTuns) > 0 || len(toCloseMasters) > 0 || len(toTeardown) > 0 {
		env, _ := c.getEnv()
		c.bgWG.Add(1)
		go func() {
			defer c.bgWG.Done()
			for _, fwd := range toStopFwds {
				fwd.Stop()
			}
			for _, fwd := range toStopFwdsQuiet {
				stopForwarderQuiet(fwd)
			}
			for _, tun := range toCloseWSTuns {
				c.closeWSTunnel(tun)
			}
			if env != nil {
				for _, slug := range toCloseMasters {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					c.closeSSHMasterFn(ctx, env, slug)
					cancel()
				}
			}
			for _, td := range toTeardown {
				c.stopRuntimeTeardown(env, td)
			}
		}()
	}
	for _, item := range toConnect {
		c.bgWG.Add(1)
		go func(conn pendingAutoConnect) {
			defer c.bgWG.Done()
			c.connectAndStartAutoForward(conn.ctx, conn.project)
		}(item)
	}
	if changed {
		c.hub.Publish("tunnel_updated", "", tunnels)
	}
}

func (c *cloudBackend) connectAndStartAutoForward(connCtx context.Context, p cli.Project) {
	slug := p.Slug

	if connCtx.Err() != nil {
		c.clearAutoConnecting(slug)
		return
	}

	sshCtx, cancel := context.WithTimeout(connCtx, cloudSSHConnectTimeout)
	rtEnsured, err := c.ensureSSHForProject(sshCtx, &p)
	cancel()

	if err != nil {
		if connCtx.Err() != nil {
			c.clearAutoConnecting(slug)
			return
		}
		stopRetry := cli.IsGatewayRateLimited(err) || isAuthLossErr(err) || cli.IsSSHAuthError(err) || cli.IsPermanentSSHRefusal(err)
		if cli.IsGatewayRateLimited(err) {
			c.recordSSHRateLimit()
		} else if isAuthLossErr(err) || cli.IsSSHAuthError(err) {
			c.bgWG.Add(1)
			go func() {
				defer c.bgWG.Done()
				c.recheckAuthAfterSSHAuthLoss()
			}()
		}
		var retryAfter time.Duration
		shouldRetry := false
		c.mu.Lock()
		if rt := c.runtimes[slug]; rt != nil {
			rt.autoConnecting = false
			rt.autoCancel = nil
			rt.autoFailures++
			retryAfter = c.autoForwardBackoff(rt.autoFailures)
			rt.autoNextTry = time.Now().Add(retryAfter)
			if !stopRetry && rt.autoFailures <= cloudAutoFwdMaxRetries && rt.autoEnabled && !c.autoDisabled[slug] {
				shouldRetry = true
			}
		}
		c.mu.Unlock()

		if shouldRetry {
			c.bgWG.Add(1)
			go func() {
				defer c.bgWG.Done()
				timer := time.NewTimer(retryAfter)
				defer timer.Stop()
				select {
				case <-c.ctx.Done():
					return
				case <-timer.C:
				}
				if c.inSSHRateLimitCooldown() {
					return
				}
				// Re-check that the machine is still known running & awake and enabled.
				if cur, ok, _ := c.lookupCachedProject(slug); ok {
					if cur.State != "running" || cur.Resting != nil {
						return
					}
					p = cur
				}
				c.mu.Lock()
				rt := c.runtimes[slug]
				if rt == nil || !rt.autoEnabled || c.autoDisabled[slug] || rt.forwarder != nil || rt.autoConnecting {
					c.mu.Unlock()
					return
				}
				retryCtx, retryCancel := context.WithCancel(c.ctx)
				rt.autoConnecting = true
				rt.autoCancel = retryCancel
				c.mu.Unlock()

				c.connectAndStartAutoForward(retryCtx, p)
			}()
		}
		return
	}

	var (
		fwd     desktopForwarder
		tunnels TunnelsResponse
		publish bool
	)
	c.mu.Lock()
	rt := c.runtimes[slug]
	if rt == nil {
		rt = rtEnsured
	}
	if rt != nil {
		rt.autoConnecting = false
		rt.autoCancel = nil
		rt.autoFailures = 0
		rt.autoNextTry = time.Time{}
		target := rt.target
		if connCtx.Err() == nil && rt.autoEnabled && !c.autoDisabled[slug] && rt.forwarder == nil {
			fwd = c.newForwarderForSlug(target, slug)
			if rt.reverser != nil {
				fwd.SetReverse(rt.reverser.List())
			}
			rt.forwarder = fwd
			tunnels = c.tunnelsSnapshotLocked("")
			publish = true
		}
	}
	c.mu.Unlock()

	if fwd != nil {
		fwd.Start(c.ctx)
	}
	if publish {
		c.hub.Publish("tunnel_updated", slug, tunnels)
	}
}

func (c *cloudBackend) clearAutoConnecting(slug string) {
	c.mu.Lock()
	if rt := c.runtimes[slug]; rt != nil {
		rt.autoConnecting = false
		rt.autoCancel = nil
	}
	c.mu.Unlock()
}

func (c *cloudBackend) tunnelsSnapshotLocked(machineFilter string) TunnelsResponse {
	res := TunnelsResponse{
		Machines: make(map[string]MachineTunnelState),
		Forwards: []ForwardTunnel{},
		Reverses: []ReverseTunnel{},
	}
	for slug, rt := range c.runtimes {
		if machineFilter != "" && !strings.EqualFold(slug, machineFilter) {
			continue
		}
		pid := c.pids[slug]
		res.Machines[slug] = MachineTunnelState{
			AutoForwardEnabled: rt.autoEnabled,
			SSHConnected:       pid > 0 || rt.target.Valid(),
			MasterPID:          pid,
		}
		res.Forwards = append(res.Forwards, c.forwards[slug]...)
		res.Reverses = append(res.Reverses, c.reverses[slug]...)
	}
	return res
}

func (c *cloudBackend) Tunnels(_ context.Context, machineFilter string) (TunnelsResponse, error) {
	// Strictly in-memory (< 1 ms): never blocks on API or SSH.
	c.cacheMu.RLock()
	runningSlugs := make([]string, 0, len(c.cachedProjects))
	for i := range c.cachedProjects {
		if c.cachedProjects[i].State == "running" {
			runningSlugs = append(runningSlugs, c.cachedProjects[i].Slug)
		}
	}
	c.cacheMu.RUnlock()

	c.mu.RLock()
	res := c.tunnelsSnapshotLocked(machineFilter)
	for _, slug := range runningSlugs {
		if machineFilter != "" && !strings.EqualFold(slug, machineFilter) {
			continue
		}
		if _, exists := res.Machines[slug]; !exists {
			res.Machines[slug] = MachineTunnelState{
				AutoForwardEnabled: !c.autoDisabled[slug],
				SSHConnected:       false,
				MasterPID:          0,
			}
		}
	}
	c.mu.RUnlock()
	return res, nil
}

func (c *cloudBackend) ensureSSHForProject(ctx context.Context, p *cli.Project) (*cloudMachineRuntime, error) {
	if p.State != "running" {
		return nil, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", p.Slug, p.State), map[string]any{"machine": p.Slug, "state": p.State})
	}
	slug := p.Slug

	// Fast path: reuse an existing valid target when the ControlMaster is warm.
	c.mu.RLock()
	rt := c.runtimes[slug]
	var existingTarget cli.SSHTarget
	var lastCheck time.Time
	pid := c.pids[slug]
	if rt != nil {
		existingTarget = rt.target
		lastCheck = rt.lastMasterCheck
	}
	c.mu.RUnlock()

	if rt != nil && existingTarget.Valid() {
		if pid > 0 && !lastCheck.IsZero() && time.Since(lastCheck) < wsMasterCheckCacheTTL {
			return rt, nil
		}
		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		livePID, alive := c.checkSSHMasterFn(checkCtx, existingTarget, 3*time.Second)
		cancel()
		if alive {
			c.mu.Lock()
			if cur := c.runtimes[slug]; cur != nil {
				cur.lastMasterCheck = time.Now()
				if livePID > 0 {
					c.pids[slug] = livePID
				}
				rt = cur
			}
			c.mu.Unlock()
			return rt, nil
		}
	}

	// Singleflight per slug so concurrent Workspace/Browser/Reverse callers
	// coalesce onto one serialized SSH cert + ControlMaster setup.
	c.flightMu.Lock()
	if f := c.sshFlights[slug]; f != nil {
		c.flightMu.Unlock()
		select {
		case <-f.done:
			return f.rt, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &sshEnsureFlight{done: make(chan struct{})}
	c.sshFlights[slug] = f
	c.flightMu.Unlock()

	pCopy := *p
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		defer func() {
			c.flightMu.Lock()
			if c.sshFlights[slug] == f {
				delete(c.sshFlights, slug)
			}
			c.flightMu.Unlock()
			close(f.done)
		}()

		flightCtx, flightCancel := context.WithTimeout(c.ctx, cloudSSHConnectTimeout)
		defer flightCancel()

		select {
		case c.bgSSHGate <- struct{}{}:
			defer func() { <-c.bgSSHGate }()
		case <-flightCtx.Done():
			f.err = flightCtx.Err()
			return
		}

		// Re-check after acquiring the gate in case auto-forward just connected.
		c.mu.RLock()
		curRT := c.runtimes[slug]
		var curTarget cli.SSHTarget
		curPID := c.pids[slug]
		if curRT != nil {
			curTarget = curRT.target
		}
		c.mu.RUnlock()
		if curRT != nil && curTarget.Valid() && curPID > 0 {
			checkCtx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
			livePID, alive := c.checkSSHMasterFn(checkCtx, curTarget, 3*time.Second)
			cancel()
			if alive {
				c.mu.Lock()
				if cur := c.runtimes[slug]; cur != nil {
					cur.lastMasterCheck = time.Now()
					if livePID > 0 {
						c.pids[slug] = livePID
					}
					f.rt = cur
				}
				c.mu.Unlock()
				if f.rt != nil {
					return
				}
			}
		}

		env, _ := c.getEnv()
		sshCtx, cancel := context.WithTimeout(c.ctx, cloudSSHConnectTimeout)
		defer cancel()
		target, err := c.ensureSSHFn(sshCtx, env, &pCopy)
		if err != nil {
			if cli.IsGatewayRateLimited(err) {
				c.recordSSHRateLimit()
			} else if isAuthLossErr(err) || cli.IsSSHAuthError(err) {
				c.bgWG.Add(1)
				go func() {
					defer c.bgWG.Done()
					c.recheckAuthAfterSSHAuthLoss()
				}()
			}
			f.err = mapCLIError(err)
			return
		}
		masterPID := c.sshMasterPIDFn(sshCtx, target)

		var staleTun *wsSSHTunnel
		c.mu.Lock()
		rtNext := c.getOrCreateRuntimeLocked(slug)
		rtNext.target = target
		rtNext.lastMasterCheck = time.Now()
		if masterPID > 0 {
			c.pids[slug] = masterPID
			if rtNext.wsTunnel != nil && rtNext.wsTunnel.masterPID != 0 && rtNext.wsTunnel.masterPID != masterPID {
				staleTun = rtNext.wsTunnel
				rtNext.wsTunnel = nil
			}
		}
		c.mu.Unlock()
		if staleTun != nil {
			c.closeWSTunnelAsync(staleTun)
		}
		f.rt = rtNext
	}()

	select {
	case <-f.done:
		return f.rt, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cloudBackend) SetAutoForward(ctx context.Context, id string, enabled bool) (AutoForwardResponse, error) {
	p, err := c.resolveProject(ctx, id)
	if err != nil {
		return AutoForwardResponse{}, err
	}
	slug := p.Slug

	if !enabled {
		c.mu.Lock()
		c.autoDisabled[slug] = true
		rt := c.runtimes[slug]
		var (
			fwd      desktopForwarder
			cancelFn context.CancelFunc
		)
		if rt != nil {
			rt.autoEnabled = false
			rt.autoFailures = 0
			rt.autoNextTry = time.Time{}
			cancelFn = rt.autoCancel
			rt.autoCancel = nil
			rt.autoConnecting = false
			fwd = rt.forwarder
			rt.forwarder = nil
		}
		c.forwards[slug] = nil
		tunnels := c.tunnelsSnapshotLocked("")
		c.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		if fwd != nil {
			fwd.Stop()
		}
		c.hub.Publish("tunnel_updated", slug, tunnels)
		return AutoForwardResponse{Machine: slug, AutoForwardEnabled: false, Forwards: []ForwardTunnel{}}, nil
	}

	if p.State != "running" {
		return AutoForwardResponse{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", p.Slug, p.State), map[string]any{"machine": p.Slug, "state": p.State})
	}

	var (
		fwd      desktopForwarder
		connCtx  context.Context
		needConn bool
		fwds     []ForwardTunnel
		tunnels  TunnelsResponse
	)
	c.mu.Lock()
	delete(c.autoDisabled, slug)
	rt := c.getOrCreateRuntimeLocked(slug)
	rt.autoEnabled = true
	rt.idleSuspended = false
	rt.lastActiveAt = time.Now()
	rt.autoFailures = 0
	rt.autoNextTry = time.Time{}
	if rt.forwarder == nil {
		if rt.target.Valid() {
			fwd = c.newForwarderForSlug(rt.target, slug)
			if rt.reverser != nil {
				fwd.SetReverse(rt.reverser.List())
			}
			rt.forwarder = fwd
		} else if !rt.autoConnecting && p.Resting == nil {
			var connCancel context.CancelFunc
			connCtx, connCancel = context.WithCancel(c.ctx)
			rt.autoConnecting = true
			rt.autoCancel = connCancel
			needConn = true
		}
	}
	fwds = append([]ForwardTunnel{}, c.forwards[slug]...)
	tunnels = c.tunnelsSnapshotLocked("")
	c.mu.Unlock()

	if fwd != nil {
		fwd.Start(c.ctx)
	} else if needConn {
		pCopy := *p
		c.bgWG.Add(1)
		go func() {
			defer c.bgWG.Done()
			c.connectAndStartAutoForward(connCtx, pCopy)
		}()
	}
	c.hub.Publish("tunnel_updated", slug, tunnels)
	return AutoForwardResponse{Machine: slug, AutoForwardEnabled: true, Forwards: fwds}, nil
}

func (c *cloudBackend) AddReverse(ctx context.Context, id string, req AddReverseRequest) (AddReverseResponse, error) {
	machinePort := req.MachinePort
	if machinePort == 0 {
		machinePort = req.LaptopPort
	}
	if code, msg := cli.ValidateReversePort(machinePort, req.LaptopPort); code != "" {
		status := http.StatusBadRequest
		if code == "port_denied" {
			status = http.StatusForbidden
		}
		return AddReverseResponse{}, newHTTPError(status, code, msg, map[string]any{"laptop_port": req.LaptopPort, "machine_port": machinePort})
	}
	p, err := c.resolveProject(ctx, id)
	if err != nil {
		return AddReverseResponse{}, err
	}
	rt, err := c.ensureSSHForProject(ctx, p)
	if err != nil {
		return AddReverseResponse{}, err
	}
	slug := p.Slug
	c.noteMachineActivity(slug)

	c.mu.Lock()
	if rt.reverser == nil {
		rawFwd, _ := rt.forwarder.(*cli.DesktopForwarder)
		rt.reverser = cli.NewDesktopReverseManager(rt.target, rawFwd, func(held []cli.DesktopReverseHeld) {
			revs := make([]ReverseTunnel, 0, len(held))
			for _, h := range held {
				revs = append(revs, ReverseTunnel{
					ID:          fmt.Sprintf("%s:in:%d", slug, h.MachinePort),
					Machine:     slug,
					Direction:   "laptop_to_guest",
					MachinePort: h.MachinePort,
					LaptopPort:  h.LaptopPort,
					Process:     h.Process,
					Status:      h.Status,
					Error:       h.Error,
				})
			}
			c.mu.Lock()
			c.reverses[slug] = revs
			tunnels := c.tunnelsSnapshotLocked("")
			c.mu.Unlock()
			c.hub.Publish("tunnel_updated", slug, tunnels)
		})
	}
	rm := rt.reverser
	c.mu.Unlock()

	held, code, err := rm.Add(ctx, req.LaptopPort, machinePort)
	if err != nil {
		status := http.StatusBadRequest
		switch code {
		case "port_denied":
			status = http.StatusForbidden
		case "port_busy", "conflict":
			status = http.StatusConflict
		}
		return AddReverseResponse{}, newHTTPError(status, code, err.Error(), nil)
	}
	return AddReverseResponse{
		Reverse: ReverseTunnel{
			ID:          fmt.Sprintf("%s:in:%d", slug, held.MachinePort),
			Machine:     slug,
			Direction:   "laptop_to_guest",
			MachinePort: held.MachinePort,
			LaptopPort:  held.LaptopPort,
			Process:     held.Process,
			Status:      held.Status,
			Error:       held.Error,
		},
	}, nil
}

func (c *cloudBackend) DeleteReverse(ctx context.Context, id string, port int) (DeleteReverseResponse, error) {
	p, err := c.resolveProject(ctx, id)
	if err != nil {
		return DeleteReverseResponse{}, err
	}
	slug := p.Slug
	c.mu.RLock()
	rt := c.runtimes[slug]
	var rm *cli.DesktopReverseManager
	if rt != nil {
		rm = rt.reverser
	}
	c.mu.RUnlock()

	if rm == nil || !rm.Remove(port) {
		return DeleteReverseResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Reverse port %d not found on %s.", port, slug), nil)
	}
	return DeleteReverseResponse{OK: true, Machine: slug, MachinePort: port}, nil
}

// ---------- Laptop Chrome Bridge ----------

func (c *cloudBackend) BridgeStatus(_ context.Context, id string) (BridgeStatus, error) {
	// Bridge sessions are strictly daemon-local; never block on upstream API calls.
	slug := c.lookupCachedSlug(id)
	c.mu.RLock()
	rt := c.runtimes[slug]
	var sess *cli.DesktopBridgeSession
	var pending *BridgeStatus
	if rt != nil {
		sess = rt.bridge
		if rt.bridgePending != nil {
			cp := *rt.bridgePending
			cp.Allow = append([]string{}, rt.bridgePending.Allow...)
			cp.RecentNavs = append([]BridgeNavEntry{}, rt.bridgePending.RecentNavs...)
			pending = &cp
		}
	}
	c.mu.RUnlock()

	if sess != nil {
		return mapBridgeStatus(sess.Status()), nil
	}
	if pending != nil {
		return *pending, nil
	}
	return BridgeStatus{Machine: slug, State: "inactive", Allow: []string{}, RecentNavs: []BridgeNavEntry{}}, nil
}

func (c *cloudBackend) BridgeStart(ctx context.Context, id string, req BridgeStartRequest) (BridgeStatus, error) {
	normAllow, err := cli.ValidateBridgeAllow(req.Allow)
	if err != nil {
		return BridgeStatus{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
	}
	if err := cli.ValidateBridgeCDPURL(req.CDP); err != nil {
		return BridgeStatus{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
	}

	slug := c.lookupCachedSlug(id)
	c.noteMachineActivity(slug)
	allowCopy := []string{}
	if len(normAllow) > 0 {
		allowCopy = append([]string(nil), normAllow...)
	}

	c.mu.Lock()
	rt := c.getOrCreateRuntimeLocked(slug)
	if rt.bridgeStarting {
		c.mu.Unlock()
		return BridgeStatus{}, newHTTPError(http.StatusConflict, "bridge_held", fmt.Sprintf("Another bridge to %s is already starting.", slug), nil)
	}
	if rt.bridge != nil {
		st := rt.bridge.Status()
		if st.Active && req.UpdateAllow {
			sess := rt.bridge
			c.mu.Unlock()
			updated, uerr := sess.UpdateAllow(ctx, allowCopy)
			if uerr != nil {
				return BridgeStatus{}, newHTTPError(http.StatusBadGateway, "bridge_update_failed", uerr.Error(), nil)
			}
			mapped := mapBridgeStatus(updated)
			c.hub.Publish("bridge_updated", slug, BridgeEvent{Status: mapped})
			return mapped, nil
		}
		if st.Active || st.State == "starting" || st.State == "waiting_chrome_approval" {
			c.mu.Unlock()
			return BridgeStatus{}, newHTTPError(http.StatusConflict, "bridge_held", fmt.Sprintf("Another bridge to %s is already active.", slug), nil)
		}
	}

	prevStopDone := rt.bridgeStopDone

	// Fast-path check: reuse an already-warm SSH target without blocking on resolveProject / ssh -O check.
	var warmTarget cli.SSHTarget
	if rt.target.Valid() && c.pids[slug] > 0 && !rt.lastMasterCheck.IsZero() && time.Since(rt.lastMasterCheck) < wsMasterCheckCacheTTL {
		warmTarget = rt.target
	}

	startCtx, startCancel := context.WithCancel(c.ctx)
	rt.bridgeStartGen++
	gen := rt.bridgeStartGen
	rt.bridgeStarting = true
	rt.bridgeStartCancel = startCancel
	rt.bridge = nil
	startingStatus := BridgeStatus{
		Machine:    slug,
		Active:     false,
		State:      "starting",
		Allow:      allowCopy,
		RecentNavs: []BridgeNavEntry{},
	}
	pendingCopy := startingStatus
	pendingCopy.Allow = append([]string{}, allowCopy...)
	rt.bridgePending = &pendingCopy
	c.mu.Unlock()

	c.hub.Publish("bridge_updated", slug, BridgeEvent{Status: startingStatus})

	// Launch project/SSH resolution and bridge startup asynchronously so the HTTP
	// toggle returns { state: "starting" } immediately (< 20ms).
	reqCopy := req
	reqCopy.Allow = append([]string(nil), allowCopy...)
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		defer startCancel()

		publishStartErr := func(startErr error) {
			if startCtx.Err() != nil {
				c.mu.Lock()
				if cur := c.runtimes[slug]; cur != nil && cur.bridgeStartGen == gen {
					cur.bridgeStarting = false
					cur.bridgeStartCancel = nil
					cur.bridgePending = nil
				}
				c.mu.Unlock()
				return
			}
			errMsg := ""
			if startErr != nil {
				errMsg = startErr.Error()
			}
			errStatus := BridgeStatus{
				Machine:    slug,
				Active:     false,
				State:      "error",
				Allow:      append([]string{}, allowCopy...),
				Error:      errMsg,
				RecentNavs: []BridgeNavEntry{},
			}
			c.mu.Lock()
			if cur := c.runtimes[slug]; cur != nil && cur.bridgeStartGen == gen {
				cur.bridgeStarting = false
				cur.bridgeStartCancel = nil
				errCopy := errStatus
				cur.bridgePending = &errCopy
			}
			c.mu.Unlock()
			c.hub.Publish("bridge_updated", slug, BridgeEvent{Status: errStatus})
		}

		// If an asynchronous BridgeStop teardown is still releasing port 9226,
		// wait briefly so the new holdBridge never collides with the outgoing one.
		if prevStopDone != nil {
			select {
			case <-prevStopDone:
			case <-startCtx.Done():
				publishStartErr(startCtx.Err())
				return
			case <-time.After(3 * time.Second):
			}
		}

		target := warmTarget
		targetSlug := slug
		if !target.Valid() {
			p, perr := c.resolveProject(startCtx, id)
			if perr != nil {
				publishStartErr(perr)
				return
			}
			targetSlug = p.Slug
			ensuredRT, serr := c.ensureSSHForProject(startCtx, p)
			if serr != nil {
				publishStartErr(serr)
				return
			}
			c.mu.RLock()
			target = ensuredRT.target
			c.mu.RUnlock()
		}

		if startCtx.Err() != nil {
			publishStartErr(startCtx.Err())
			return
		}

		env, _ := c.getEnv()
		noBrowser := reqCopy.OpenInspect != nil && !*reqCopy.OpenInspect
		sess, berr := cli.StartDesktopBridge(startCtx, env, targetSlug, target, cli.BridgeOptions{
			Allow:       reqCopy.Allow,
			CDP:         reqCopy.CDP,
			UserDataDir: reqCopy.UserDataDir,
			NoBrowser:   noBrowser,
		}, func(st cli.DesktopBridgeStatus, nav *cli.DesktopBridgeNav) {
			// Guard against stale async teardown callbacks from a stopped or
			// superseded session overwriting a newer BridgeStart's SSE state.
			c.mu.RLock()
			cur := c.runtimes[slug]
			stale := cur == nil || cur.bridgeStartGen != gen
			c.mu.RUnlock()
			if stale {
				return
			}
			mapped := mapBridgeStatus(st)
			var navEntry *BridgeNavEntry
			if nav != nil {
				navEntry = &BridgeNavEntry{
					Timestamp: nav.Timestamp.UTC().Format(time.RFC3339),
					Place:     nav.Place,
					Blocked:   nav.Blocked,
				}
				if nav.Blocked {
					c.hub.Publish("notification", targetSlug, DesktopNotification{
						ID: newID(), Kind: "bridge_blocked",
						Title: targetSlug + " · Chrome Bridge", Body: "Blocked navigation to " + nav.Place,
						Machine: targetSlug, Urgency: "normal", CreatedAt: nowRFC3339(),
					})
				}
			}
			c.hub.Publish("bridge_updated", targetSlug, BridgeEvent{Status: mapped, Nav: navEntry})
		})
		if berr != nil {
			publishStartErr(berr)
			return
		}

		c.mu.Lock()
		cur := c.runtimes[slug]
		if cur == nil || cur.bridgeStartGen != gen || startCtx.Err() != nil {
			c.mu.Unlock()
			sess.Stop()
			return
		}
		cur.bridgeStarting = false
		cur.bridgeStartCancel = nil
		cur.bridgePending = nil
		cur.bridge = sess
		if targetSlug != slug {
			targetRT := c.getOrCreateRuntimeLocked(targetSlug)
			targetRT.bridge = sess
		}
		curStatus := mapBridgeStatus(sess.Status())
		c.mu.Unlock()
		c.hub.Publish("bridge_updated", targetSlug, BridgeEvent{Status: curStatus})
	}()

	return startingStatus, nil
}

func (c *cloudBackend) BridgeStop(_ context.Context, id string) (BridgeStatus, error) {
	slug := c.lookupCachedSlug(id)
	c.mu.Lock()
	rt := c.runtimes[slug]
	var sess *cli.DesktopBridgeSession
	var cancelStart context.CancelFunc
	hadPending := false
	var allowCopy []string
	if rt != nil {
		cancelStart = rt.bridgeStartCancel
		rt.bridgeStartCancel = nil
		hadPending = rt.bridgeStarting || rt.bridgePending != nil
		rt.bridgeStarting = false
		rt.bridgeStartGen++
		if rt.bridgePending != nil {
			allowCopy = append([]string{}, rt.bridgePending.Allow...)
		}
		rt.bridgePending = nil
		sess = rt.bridge
		rt.bridge = nil
		if sess != nil {
			allowCopy = append([]string{}, sess.Status().Allow...)
			rt.bridgeStopDone = sess.Done()
		}
	}
	c.mu.Unlock()

	if cancelStart != nil {
		cancelStart()
	}
	if allowCopy == nil {
		allowCopy = []string{}
	}
	inactive := BridgeStatus{Machine: slug, State: "inactive", Allow: allowCopy, RecentNavs: []BridgeNavEntry{}}
	if sess == nil {
		if hadPending {
			c.hub.Publish("bridge_updated", slug, BridgeEvent{Status: inactive})
		}
		return inactive, nil
	}
	// Cancel immediately (closes local front listener and hold stdin in <1ms)
	// and finish remote SSH teardown asynchronously so the desktop toggle never
	// stalls waiting on network round-trips.
	sess.Cancel()
	c.hub.Publish("bridge_updated", slug, BridgeEvent{Status: inactive})
	c.bgWG.Add(1)
	go func(s *cli.DesktopBridgeSession) {
		defer c.bgWG.Done()
		<-s.Done()
	}(sess)
	return inactive, nil
}

// ---------- Machine Browser / Desktop Viewer ----------

func (c *cloudBackend) BrowserStart(ctx context.Context, id string) (BrowserStatus, error) {
	env, _ := c.getEnv()
	p, err := c.resolveProject(ctx, id)
	if err != nil {
		return BrowserStatus{}, err
	}
	if p.State != "running" {
		return BrowserStatus{}, newHTTPError(http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", p.Slug, p.State), map[string]any{"machine": p.Slug, "state": p.State})
	}
	c.noteMachineActivity(p.Slug)

	// Prefer SSH VNC path; fall back to control-plane gateway view ticket.
	transport := "ssh_vnc"
	var pw string
	rt, sshErr := c.ensureSSHForProject(ctx, p)
	if sshErr == nil {
		c.mu.RLock()
		target := rt.target
		c.mu.RUnlock()
		pw, sshErr = c.startGuestDesktopFn(ctx, target)
	}
	if sshErr != nil {
		ticketCtx, cancel := context.WithTimeout(ctx, cloudTicketTimeout)
		_, merr := cli.MintBrowserView(ticketCtx, env.Client, p.ID)
		cancel()
		if merr != nil {
			return BrowserStatus{}, mapCLIError(merr)
		}
		transport = "gateway_ticket"
	}

	c.mu.Lock()
	rt = c.getOrCreateRuntimeLocked(p.Slug)
	rt.browserActive = true
	rt.browserMode = transport
	rt.vncPassword = pw
	viewers := int(rt.viewers.Load())
	c.mu.Unlock()

	status := BrowserStatus{
		Machine:       p.Slug,
		Active:        true,
		Transport:     transport,
		RFBWSPath:     "/desktop/v1/machines/" + p.Slug + "/browser/rfb",
		Width:         demoRFBWidth,
		Height:        demoRFBHeight,
		IdleTimeoutS:  1800,
		ActiveViewers: viewers,
	}
	c.hub.Publish("browser_updated", p.Slug, status)
	return status, nil
}

func (c *cloudBackend) BrowserStop(ctx context.Context, id string) (BrowserStatus, error) {
	p, err := c.resolveProject(ctx, id)
	if err != nil {
		return BrowserStatus{}, err
	}
	c.mu.Lock()
	rt := c.runtimes[p.Slug]
	var target cli.SSHTarget
	if rt != nil {
		rt.browserActive = false
		rt.vncPassword = ""
		target = rt.target
	}
	c.mu.Unlock()

	if p.State == "running" && target.Valid() {
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = c.stopGuestDesktopFn(stopCtx, target)
		cancel()
	}
	status := BrowserStatus{
		Machine:      p.Slug,
		Active:       false,
		Transport:    "ssh_vnc",
		RFBWSPath:    "/desktop/v1/machines/" + p.Slug + "/browser/rfb",
		Width:        demoRFBWidth,
		Height:       demoRFBHeight,
		IdleTimeoutS: 1800,
	}
	c.hub.Publish("browser_updated", p.Slug, status)
	return status, nil
}

func (c *cloudBackend) BrowserRFB(w http.ResponseWriter, r *http.Request, id string) {
	if err := validateWSUpgrade(r); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return
	}

	// Warm fast-path: if we already have a cached SSH target and VNC password
	// for this running machine, dial Xvnc directly over the warm ControlMaster
	// without stalling on a control-plane resolveProject HTTP round-trip.
	cachedSlug := c.lookupCachedSlug(id)
	c.mu.RLock()
	warmRT := c.runtimes[cachedSlug]
	var warmTarget cli.SSHTarget
	warmPW := ""
	if warmRT != nil && warmRT.browserMode == "ssh_vnc" && warmRT.target.Valid() && warmRT.vncPassword != "" && c.pids[cachedSlug] > 0 {
		warmTarget = warmRT.target
		warmPW = warmRT.vncPassword
	}
	c.mu.RUnlock()
	if warmTarget.Valid() && warmPW != "" {
		if conn, stopTunnel, dialErr := c.dialGuestVNCMuxFn(r.Context(), warmTarget, c.wsSockDir); dialErr == nil {
			served := tryPipeSSHVNCStream(w, r, conn, warmPW, func(delta int) {
				warmRT.viewers.Add(int64(delta))
			})
			if stopTunnel != nil {
				stopTunnel()
			}
			if served {
				return
			}
		}
		// Stale boot password, stopped Xvnc (e.g. Chromium closed, I-2770), or dead mux:
		// clear cached password and fall through to full resolveProject + desktop start below.
		c.mu.Lock()
		if cur := c.runtimes[cachedSlug]; cur != nil && cur.vncPassword == warmPW {
			cur.vncPassword = ""
		}
		c.mu.Unlock()
	}

	env, _ := c.getEnv()
	p, err := c.resolveProject(r.Context(), id)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	if p.State != "running" {
		writeError(w, http.StatusConflict, "not_running", fmt.Sprintf("Machine %s is %s.", p.Slug, p.State), map[string]any{"machine": p.Slug, "state": p.State})
		return
	}

	c.mu.RLock()
	rt := c.runtimes[p.Slug]
	mode := ""
	pw := ""
	var target cli.SSHTarget
	if rt != nil {
		mode = rt.browserMode
		pw = rt.vncPassword
		target = rt.target
	}
	c.mu.RUnlock()

	// Lazy SSH bootstrap so /workspace/ws/v1/browser and direct /browser/rfb
	// work SSH-native without requiring an explicit BrowserStart call first.
	if pw == "" || mode != "ssh_vnc" || !target.Valid() {
		if rtEnsured, sshErr := c.ensureSSHForProject(r.Context(), p); sshErr == nil && rtEnsured != nil {
			c.mu.RLock()
			ensuredTarget := rtEnsured.target
			c.mu.RUnlock()
			if ensuredTarget.Valid() {
				if newPW, deskErr := c.startGuestDesktopFn(r.Context(), ensuredTarget); deskErr == nil && newPW != "" {
					c.mu.Lock()
					rtCur := c.getOrCreateRuntimeLocked(p.Slug)
					rtCur.browserActive = true
					rtCur.browserMode = "ssh_vnc"
					rtCur.vncPassword = newPW
					rt = rtCur
					c.mu.Unlock()
					mode = "ssh_vnc"
					pw = newPW
					target = ensuredTarget
				}
			}
		}
	}

	if mode == "ssh_vnc" && target.Valid() && pw != "" {
		for attempt := 0; attempt < 2; attempt++ {
			conn, stopTunnel, dialErr := c.dialGuestVNCMuxFn(r.Context(), target, c.wsSockDir)
			if dialErr != nil {
				break
			}
			served := tryPipeSSHVNCStream(w, r, conn, pw, func(delta int) {
				if rt != nil {
					rt.viewers.Add(int64(delta))
				}
			})
			if stopTunnel != nil {
				stopTunnel()
			}
			if served {
				return
			}
			// VNC auth or EOF failed BEFORE upgrading the client WebSocket:
			// refresh a potentially stale boot password once, then fall back.
			if attempt == 0 && r.Context().Err() == nil {
				c.mu.Lock()
				if cur := c.runtimes[p.Slug]; cur != nil {
					cur.vncPassword = ""
				}
				c.mu.Unlock()
				if freshPW, deskErr := c.startGuestDesktopFn(r.Context(), target); deskErr == nil && freshPW != "" {
					c.mu.Lock()
					if cur := c.runtimes[p.Slug]; cur != nil {
						cur.vncPassword = freshPW
					}
					c.mu.Unlock()
					pw = freshPW
					continue
				}
			}
			break
		}
	}

	// Gateway view-ticket fallback stream.
	c.mu.Lock()
	if cur := c.runtimes[p.Slug]; cur != nil {
		cur.browserMode = "gateway_ticket"
		rt = cur
	}
	c.mu.Unlock()

	ticketCtx, cancel := context.WithTimeout(r.Context(), cloudTicketTimeout)
	ticket, err := cli.MintBrowserView(ticketCtx, env.Client, p.ID)
	cancel()
	if err != nil {
		writeHTTPError(w, mapCLIError(err))
		return
	}
	wsURL, err := apiWSURL(env.Cfg.APIURL, ticket.StreamPath, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Invalid API URL.", nil)
		return
	}
	hdr := cookieHeader(ticket.Cookies)
	proxyWebSocket(w, r, wsURL, hdr, "binary", func(delta int) {
		if rt != nil {
			rt.viewers.Add(int64(delta))
		}
	})
}

func (c *cloudBackend) OpenEditor(ctx context.Context, id string, req OpenEditorRequest) (OpenEditorResponse, error) {
	env, _ := c.getEnv()
	res, err := cli.DesktopOpenEditor(ctx, env, id, req.Editor, req.Checkout)
	if err != nil {
		switch {
		case errors.Is(err, cli.ErrUnknownEditor):
			return OpenEditorResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		case errors.Is(err, cli.ErrEditorNotFound):
			return OpenEditorResponse{}, newHTTPError(http.StatusNotFound, "editor_not_found", err.Error(), nil)
		default:
			return OpenEditorResponse{}, mapCLIError(err)
		}
	}
	return OpenEditorResponse{
		OK:       res.OK,
		Machine:  res.Machine,
		Editor:   res.Editor,
		Label:    res.Label,
		Host:     res.Host,
		Dir:      res.Dir,
		Launched: res.Launched,
		Link:     res.Link,
	}, nil
}

// ---------- Pending Asks ----------

func (c *cloudBackend) Asks(ctx context.Context, machineFilter, stateFilter string) (AsksResponse, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, cloudMetadataTimeout)
	defer cancel()

	var qs []cli.Question
	var err error
	if machineFilter != "" {
		p, _, perr := c.resolveProjectCached(fetchCtx, machineFilter)
		if perr != nil {
			return AsksResponse{}, perr
		}
		// Reuse fresh account-wide questions snapshot when available to avoid a redundant round trip.
		c.cacheMu.RLock()
		freshQs := !c.questionsFetchedAt.IsZero() && time.Since(c.questionsFetchedAt) < cloudFleetCoalesceTTL
		var cached []cli.Question
		if freshQs {
			cached = append([]cli.Question(nil), c.cachedQuestions...)
		}
		c.cacheMu.RUnlock()

		if freshQs {
			for i := range cached {
				if cached[i].ProjectID == p.ID || strings.EqualFold(cached[i].Project, p.Slug) {
					qs = append(qs, cached[i])
				}
			}
		} else {
			env, _ := c.getEnv()
			qs, err = env.Client.ListProjectQuestions(fetchCtx, p.ID)
		}
	} else {
		qs, err = c.fetchQuestions(fetchCtx, false)
	}
	if err != nil {
		return AsksResponse{}, mapCLIError(err)
	}
	if stateFilter == "" {
		stateFilter = "pending"
	}
	out := make([]DesktopAsk, 0, len(qs))
	for i := range qs {
		if stateFilter != "all" && qs[i].State != stateFilter {
			continue
		}
		out = append(out, mapCLIQuestion(&qs[i]))
	}
	return AsksResponse{Asks: out}, nil
}

func (c *cloudBackend) ReplyAsk(ctx context.Context, askID string, req AskReplyRequest) (AskReplyResponse, error) {
	env, _ := c.getEnv()
	fetchCtx, cancel := context.WithTimeout(ctx, cloudMetadataTimeout)
	defer cancel()

	qs, err := c.fetchQuestions(fetchCtx, false)
	if err != nil {
		return AskReplyResponse{}, mapCLIError(err)
	}
	var target *cli.Question
	for i := range qs {
		if qs[i].ID == askID {
			target = &qs[i]
			break
		}
	}
	if target == nil {
		// Force a fresh fetch once in case the ask arrived after our cache snapshot.
		qs, err = c.fetchQuestions(fetchCtx, true)
		if err != nil {
			return AskReplyResponse{}, mapCLIError(err)
		}
		for i := range qs {
			if qs[i].ID == askID {
				target = &qs[i]
				break
			}
		}
	}
	if target == nil {
		return AskReplyResponse{}, newHTTPError(http.StatusNotFound, "not_found", fmt.Sprintf("Ask %q not found.", askID), nil)
	}

	if target.Grant != nil && req.Decision == "grant" && target.Grant.Confirm {
		return AskReplyResponse{}, newHTTPError(http.StatusForbidden, "forbidden", "This connector grant requires web confirmation.", map[string]any{
			"confirm_url": cli.QuestionsDashboardURL(),
		})
	}

	var updated *cli.Question
	switch req.Decision {
	case "dismiss":
		updated, err = env.Client.CancelQuestion(ctx, target.ProjectID, target.ID)
	case "grant":
		updated, err = env.Client.AnswerQuestion(ctx, target.ProjectID, target.ID, "Grant")
	case "deny":
		updated, err = env.Client.AnswerQuestion(ctx, target.ProjectID, target.ID, "Deny")
	case "answer":
		if target.Secret != "" {
			if strings.TrimSpace(req.SecretValueB64) == "" {
				return AskReplyResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", "secret_value_b64 is required.", nil)
			}
			updated, err = cli.AnswerSecretQuestionB64(ctx, env.Client, target.ProjectID, target.ID, req.SecretValueB64)
		} else {
			updated, err = env.Client.AnswerQuestion(ctx, target.ProjectID, target.ID, req.Answer)
		}
	default:
		return AskReplyResponse{}, newHTTPError(http.StatusBadRequest, "invalid_argument", fmt.Sprintf("Unsupported decision %q.", req.Decision), nil)
	}
	if err != nil {
		return AskReplyResponse{}, mapCLIError(err)
	}

	c.cacheMu.Lock()
	c.questionsFetchedAt = time.Time{}
	c.cacheMu.Unlock()

	ask := mapCLIQuestion(updated)
	if asksSnap, aerr := c.Asks(ctx, "", "pending"); aerr == nil {
		c.hub.Publish("ask_updated", ask.Machine, asksSnap)
	}
	return AskReplyResponse{Ask: ask, OK: true}, nil
}

// ---------- Workspace Proxy ----------

func writeCloudMachineNotRunning(w http.ResponseWriter, p *cli.Project) {
	var restingTier any
	if p.Resting != nil {
		tier := p.Resting.Tier
		if tier == "" {
			tier = "paused"
		}
		restingTier = tier
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":        fmt.Sprintf("%s is not running", p.Slug),
		"code":         "machine_not_running",
		"state":        p.State,
		"resting_tier": restingTier,
	})
}

func (c *cloudBackend) GetWorkspaceState(w http.ResponseWriter, r *http.Request) {
	c.proxyWorkspaceState(w, r, http.MethodGet, nil)
}

func (c *cloudBackend) PutWorkspaceState(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceStateMaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusBadRequest, "invalid", "workspace state exceeds 128 KB", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid", "could not read workspace state body", nil)
		return
	}
	c.proxyWorkspaceState(w, r, http.MethodPut, rawBody)
}

func (c *cloudBackend) proxyWorkspaceState(w http.ResponseWriter, r *http.Request, method string, body []byte) {
	c.proxyWorkspaceSync(w, r, method, "/me/workspace-state", body)
}

// ListWorkspaceThreads and PutWorkspaceThreads proxy the Workspace thread
// index (DECISIONS I-2609) to the control-plane API with the login the
// workspace state uses: both routes refuse an API token.
func (c *cloudBackend) ListWorkspaceThreads(w http.ResponseWriter, r *http.Request) {
	c.proxyWorkspaceSync(w, r, http.MethodGet, "/me/workspace-threads", nil)
}

func (c *cloudBackend) PutWorkspaceThreads(w http.ResponseWriter, r *http.Request, id string) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceThreadsMaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusBadRequest, "invalid", "thread index exceeds 64 KB", nil)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid", "could not read thread index body", nil)
		return
	}
	c.proxyWorkspaceSync(w, r, http.MethodPut, "/projects/"+url.PathEscape(id)+"/workspace-threads", rawBody)
}

// proxyWorkspaceSync forwards one login-only Workspace sync request (the
// account's UI state or a project's thread index) to apiPath on the
// control-plane API.
func (c *cloudBackend) proxyWorkspaceSync(w http.ResponseWriter, r *http.Request, method, apiPath string, body []byte) {
	env, src := c.getEnv()
	if src == "none" || env == nil || env.Client == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "Not logged in.", nil)
		return
	}
	targetURL := strings.TrimSuffix(env.Cfg.APIURL, "/") + apiPath
	if _, err := url.Parse(targetURL); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Invalid API URL.", nil)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), cloudWorkspaceStateTimeout)
	defer cancel()

	client := &http.Client{Transport: c.wsReadTransport}
	inm := strings.TrimSpace(r.Header.Get("If-None-Match"))
	reqCT := strings.TrimSpace(r.Header.Get("Content-Type"))
	if method == http.MethodPut && reqCT == "" {
		reqCT = "application/json"
	}

	// /v1/me/workspace-state requires an OIDC login (API tokens / REPOSE_TOKEN get 403).
	// When REPOSE_TOKEN is exported alongside saved OIDC credentials, prefer the OIDC
	// token source so desktop sidebar/group sync never silently fails with 403.
	var activeTokenSource cli.TokenSource
	usingOIDCOverride := false
	triedOIDCFallback := false
	if src == "env_token" {
		if oidcTS := c.getWorkspaceStateOIDCTokens(env); oidcTS != nil {
			activeTokenSource = oidcTS
			usingOIDCOverride = true
			triedOIDCFallback = true
		}
	}

	getToken := func(forceRefresh bool) (string, error) {
		if activeTokenSource != nil {
			return cli.TokenSourceAccessToken(ctx, activeTokenSource, forceRefresh)
		}
		return cli.ClientAccessToken(ctx, env.Client, forceRefresh)
	}

	var (
		prevTok       string
		lastStatus    int
		lastHdr       http.Header
		lastBody      []byte
		hasLastResp   bool
		tried401Retry bool
	)

	for attempt := 0; attempt < 3; attempt++ {
		forceRefresh := attempt > 0 && lastStatus == http.StatusUnauthorized
		tok, err := getToken(forceRefresh)
		if err != nil {
			if usingOIDCOverride {
				// Fall back to the primary client token if saved OIDC credentials became unusable.
				usingOIDCOverride = false
				activeTokenSource = nil
				tok, err = cli.ClientAccessToken(ctx, env.Client, false)
			}
			if err != nil {
				if hasLastResp {
					writeWorkspaceStateProxyResp(w, lastStatus, lastHdr, lastBody)
					return
				}
				writeHTTPError(w, mapCLIError(err))
				return
			}
		}
		if attempt > 0 && tok == prevTok {
			if hasLastResp {
				writeWorkspaceStateProxyResp(w, lastStatus, lastHdr, lastBody)
			} else {
				writeError(w, http.StatusUnauthorized, "unauthenticated", "Authentication failed.", nil)
			}
			return
		}
		prevTok = tok

		var bodyReader io.Reader
		if len(body) > 0 {
			bodyReader = bytes.NewReader(body)
		}
		upReq, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "Could not build workspace state request.", nil)
			return
		}
		upReq.Header.Set("Authorization", "Bearer "+tok)
		upReq.Header.Set("Accept", "application/json")
		if method == http.MethodGet && inm != "" {
			upReq.Header.Set("If-None-Match", inm)
		}
		if method == http.MethodPut {
			upReq.Header.Set("Content-Type", reqCT)
		}

		resp, err := client.Do(upReq)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			var netErr net.Error
			if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
				writeError(w, http.StatusGatewayTimeout, "timeout", "Workspace state request timed out.", nil)
				return
			}
			writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not reach control-plane API.", nil)
			return
		}
		respBody, rerr := io.ReadAll(io.LimitReader(resp.Body, workspaceStateMaxBodyBytes*2))
		_ = resp.Body.Close()
		if rerr != nil && resp.StatusCode != http.StatusNotModified {
			writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not read workspace state response.", nil)
			return
		}

		lastStatus = resp.StatusCode
		lastHdr = resp.Header.Clone()
		lastBody = respBody
		hasLastResp = true

		if resp.StatusCode == http.StatusForbidden && !usingOIDCOverride && !triedOIDCFallback {
			triedOIDCFallback = true
			if oidcTS := c.getWorkspaceStateOIDCTokens(env); oidcTS != nil {
				activeTokenSource = oidcTS
				usingOIDCOverride = true
				continue
			}
		}

		if resp.StatusCode == http.StatusUnauthorized && !tried401Retry {
			tried401Retry = true
			continue
		}

		writeWorkspaceStateProxyResp(w, resp.StatusCode, resp.Header, respBody)
		return
	}
	if hasLastResp {
		writeWorkspaceStateProxyResp(w, lastStatus, lastHdr, lastBody)
	}
}

func writeWorkspaceStateProxyResp(w http.ResponseWriter, status int, hdr http.Header, body []byte) {
	cc := hdr.Get("Cache-Control")
	if cc == "" {
		cc = "no-store"
	}
	w.Header().Set("Cache-Control", cc)
	if etag := hdr.Get("ETag"); etag != "" {
		w.Header().Set("ETag", etag)
	}
	if status == http.StatusNotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	ct := hdr.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(status)
	if len(body) > 0 {
		_, _ = w.Write(body)
	}
}

func (c *cloudBackend) wsBackoffFor(failures int) time.Duration {
	steps := c.wsBackoffDurations
	if len(steps) == 0 {
		steps = []time.Duration{1 * time.Minute, 5 * time.Minute, 15 * time.Minute}
	}
	if failures <= 1 {
		return steps[0]
	}
	idx := failures - 1
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	return steps[idx]
}

// isStreamlocalUnsupportedErr detects immediate EOF/reset/rejection errors
// indicating the gateway or guest does not yet support direct-streamlocal Unix
// socket forwarding so we jump straight to the max backoff tier (15m).
func isStreamlocalUnsupportedErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "eof") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "administratively prohibited") ||
		strings.Contains(msg, "open failed") ||
		strings.Contains(msg, "forwarding failed")
}

func (c *cloudBackend) recordWSTunnelFailure(slug string, jumpToMax bool) {
	c.mu.Lock()
	rt := c.getOrCreateRuntimeLocked(slug)
	if jumpToMax {
		maxTier := len(c.wsBackoffDurations)
		if maxTier == 0 {
			maxTier = 3
		}
		if rt.wsFailures < maxTier {
			rt.wsFailures = maxTier
		}
	} else {
		rt.wsFailures++
	}
	rt.wsNextTry = time.Now().Add(c.wsBackoffFor(rt.wsFailures))
	c.mu.Unlock()
}

func (c *cloudBackend) invalidateWorkspaceTunnel(slug string, tun *wsSSHTunnel) {
	if tun == nil {
		return
	}
	c.mu.Lock()
	if rt := c.runtimes[slug]; rt != nil && rt.wsTunnel == tun {
		rt.wsTunnel = nil
	}
	c.mu.Unlock()
	c.closeWSTunnelAsync(tun)
}

func (c *cloudBackend) allocateWorkspaceSockPath() string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	seq := c.wsSockSeq.Add(1)
	return filepath.Join(c.wsSockDir, fmt.Sprintf("w-%s-%d.sock", hex.EncodeToString(rnd[:]), seq))
}

// tryGetWarmWorkspaceTunnel performs a strictly 0ms in-memory check and returns
// the SSH-native Unix workspace tunnel only when already established and open.
// Callers pass touch=false for passive background polls so idle tunnels can
// still reap cleanly (DECISIONS I-3045).
func (c *cloudBackend) tryGetWarmWorkspaceTunnel(p *cli.Project) *wsSSHTunnel {
	return c.tryGetWarmWorkspaceTunnelOpt(p, true)
}

func (c *cloudBackend) tryGetWarmWorkspaceTunnelOpt(p *cli.Project, touch bool) *wsSSHTunnel {
	if c.wsSockDir == "" || p == nil || p.State != "running" || p.Resting != nil {
		return nil
	}
	c.mu.RLock()
	rt := c.runtimes[p.Slug]
	if rt != nil {
		if tun := rt.wsTunnel; tun != nil && !tun.closed.Load() {
			if touch {
				tun.touch()
			}
			c.mu.RUnlock()
			return tun
		}
	}
	c.mu.RUnlock()
	return nil
}

// warmWorkspaceTunnelAsync kicks off a singleflight background SSH workspace
// tunnel setup if the machine is not in backoff and no flight is already active.
// Never blocks the caller.
func (c *cloudBackend) warmWorkspaceTunnelAsync(p *cli.Project) {
	_, _ = c.startOrJoinWorkspaceTunnelFlight(p)
}

func (c *cloudBackend) startOrJoinWorkspaceTunnelFlight(p *cli.Project) (*wsTunnelFlight, error) {
	if c.wsSockDir == "" || p == nil || p.State != "running" || p.Resting != nil {
		return nil, errWorkspaceSSHDisabled
	}
	slug := p.Slug

	c.mu.RLock()
	rt := c.runtimes[slug]
	if rt != nil {
		if tun := rt.wsTunnel; tun != nil && !tun.closed.Load() {
			tun.touch()
			c.mu.RUnlock()
			return nil, nil
		}
		if !rt.wsNextTry.IsZero() && time.Now().Before(rt.wsNextTry) {
			c.mu.RUnlock()
			return nil, errWorkspaceSSHBackoff
		}
	}
	if !c.sshRateLimitUntil.IsZero() && time.Now().Before(c.sshRateLimitUntil) {
		c.mu.RUnlock()
		return nil, errWorkspaceSSHBackoff
	}
	c.mu.RUnlock()

	// Per-slug singleflight coalescing concurrent tunnel setup + health probe.
	c.flightMu.Lock()
	if f := c.wsFlights[slug]; f != nil {
		c.flightMu.Unlock()
		return f, nil
	}
	f := &wsTunnelFlight{done: make(chan struct{})}
	c.wsFlights[slug] = f
	c.flightMu.Unlock()

	pCopy := *p
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		defer func() {
			c.flightMu.Lock()
			if c.wsFlights[slug] == f {
				delete(c.wsFlights, slug)
			}
			c.flightMu.Unlock()
			close(f.done)
		}()

		setupCtx, cancel := context.WithTimeout(c.ctx, cloudSSHConnectTimeout)
		defer cancel()

		rtEnsured, err := c.ensureSSHForProject(setupCtx, &pCopy)
		if err != nil {
			if c.ctx.Err() == nil {
				c.recordWSTunnelFailure(slug, false)
			}
			f.err = err
			return
		}

		c.mu.Lock()
		curRT := c.runtimes[slug]
		if curRT == nil {
			curRT = rtEnsured
		}
		target := curRT.target
		masterPID := c.pids[slug]
		curRT.wsTunnelGen++
		gen := curRT.wsTunnelGen
		c.mu.Unlock()

		if !target.Valid() {
			c.recordWSTunnelFailure(slug, false)
			f.err = errWorkspaceSSHDisabled
			return
		}

		sockPath := c.allocateWorkspaceSockPath()
		if err := c.forwardUnixSockFn(setupCtx, target, sockPath, guestWorkspaceSocketPath); err != nil {
			if c.ctx.Err() == nil {
				c.recordWSTunnelFailure(slug, isStreamlocalUnsupportedErr(err))
			}
			f.err = err
			return
		}

		tun := newWSSSHTunnel(slug, sockPath, guestWorkspaceSocketPath, target, masterPID, gen)

		// Probe guest repose-workspace health over the forwarded Unix socket
		// (2s timeout) so older guests or gateways without direct-streamlocal
		// fall back cleanly to api.repose.run.
		probeCtx, probeCancel := context.WithTimeout(setupCtx, wsHealthProbeTimeout)
		probeReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://localhost/api/v1/health", nil)
		var probeResp *http.Response
		if err == nil {
			probeClient := &http.Client{Transport: tun.readTr}
			probeResp, err = probeClient.Do(probeReq)
		}
		probeCancel()
		if probeResp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(probeResp.Body, 4<<10))
			_ = probeResp.Body.Close()
		}
		if err != nil || probeResp == nil || probeResp.StatusCode != http.StatusOK {
			c.closeWSTunnel(tun)
			if c.ctx.Err() == nil {
				c.recordWSTunnelFailure(slug, isStreamlocalUnsupportedErr(err))
			}
			if err == nil {
				err = fmt.Errorf("workspace ssh health probe returned status %d", probeResp.StatusCode)
			}
			f.err = err
			return
		}

		// Install tunnel only if runtime is still active and ControlMaster PID
		// did not rotate while the probe ran.
		var discarded *wsSSHTunnel
		c.mu.Lock()
		rtLive := c.runtimes[slug]
		livePID := c.pids[slug]
		if rtLive == nil || !rtLive.target.Valid() || (masterPID > 0 && livePID > 0 && livePID != masterPID) {
			discarded = tun
		} else {
			if rtLive.wsTunnel != nil {
				discarded = rtLive.wsTunnel
			}
			rtLive.wsTunnel = tun
			rtLive.wsFailures = 0
			rtLive.wsNextTry = time.Time{}
			tun.touch()
		}
		c.mu.Unlock()

		if discarded == tun {
			c.closeWSTunnel(tun)
			f.err = errors.New("workspace ssh tunnel invalidated during setup")
			return
		}
		if discarded != nil {
			c.closeWSTunnelAsync(discarded)
		}
		f.tun = tun
	}()

	return f, nil
}

func (c *cloudBackend) acquireWorkspaceTunnel(ctx context.Context, p *cli.Project) (*wsSSHTunnel, error) {
	if tun := c.tryGetWarmWorkspaceTunnel(p); tun != nil {
		return tun, nil
	}
	f, err := c.startOrJoinWorkspaceTunnelFlight(p)
	if err != nil {
		return nil, err
	}
	if f == nil {
		if tun := c.tryGetWarmWorkspaceTunnel(p); tun != nil {
			return tun, nil
		}
		return nil, errWorkspaceSSHDisabled
	}

	select {
	case <-f.done:
		if f.tun != nil {
			f.tun.touch()
		}
		return f.tun, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func sanitizeSSHWorkspaceInboundHeaders(h http.Header) {
	// Strip any headers named in Connection before deleting Connection itself.
	for _, v := range h.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if name := strings.TrimSpace(tok); name != "" {
				h.Del(name)
			}
		}
	}
	for _, k := range hopByHopHeaders {
		h.Del(k)
	}
	h.Del("Authorization")
	h.Del("Cookie")
}

func (c *cloudBackend) tryProxySSHWorkspaceHTTP(w http.ResponseWriter, r *http.Request, slug string, tun *wsSSHTunnel, targetPath, targetQuery string) bool {
	if !isPassiveWorkspacePoll(r.Method, targetPath) {
		tun.touch()
	}
	tr := tun.writeTr
	isIdempotent := r.Method == http.MethodGet || r.Method == http.MethodHead
	if isIdempotent {
		tr = tun.readTr
	}

	var dialSucceeded atomic.Bool
	var fallbackNeeded atomic.Bool

	reqCtx := context.WithValue(r.Context(), dialTrackKey{}, &dialSucceeded)
	reqCtx = httptrace.WithClientTrace(reqCtx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Reused {
				dialSucceeded.Store(true)
			}
		},
	})

	proxy := &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "localhost"
			pr.Out.Host = "localhost"
			pr.Out.URL.Path = targetPath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = targetQuery
			sanitizeSSHWorkspaceInboundHeaders(pr.Out.Header)
		},
		ModifyResponse: sanitizeWorkspaceProxyResponse,
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, _ error) {
			if req.Context().Err() != nil {
				return
			}
			c.invalidateWorkspaceTunnel(slug, tun)
			if !dialSucceeded.Load() || isIdempotent {
				fallbackNeeded.Store(true)
				return
			}
			// Never replay a mutating request after the guest socket was dialed.
			writeError(rw, http.StatusBadGateway, "workspace_unavailable", "Workspace connection lost during request.", nil)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(reqCtx))
	return !fallbackNeeded.Load()
}

func (c *cloudBackend) effectiveSSEIdleReadTimeout() time.Duration {
	if c.sseIdleReadTimeout > 0 {
		return c.sseIdleReadTimeout
	}
	return cloudSSEIdleReadTimeout
}

func (c *cloudBackend) tryProxySSHWorkspaceSSE(w http.ResponseWriter, r *http.Request, slug string, tun *wsSSHTunnel, targetPath, targetQuery string) bool {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return false
	}
	streamURL := "http://localhost" + targetPath
	if targetQuery != "" {
		streamURL += "?" + targetQuery
	}
	sseReqCtx, cancelSSEReq := context.WithCancel(r.Context())
	defer cancelSSEReq()
	if tun.sseCtx != nil {
		stopAfter := context.AfterFunc(tun.sseCtx, cancelSSEReq)
		defer stopAfter()
	}
	req, err := http.NewRequestWithContext(sseReqCtx, http.MethodGet, streamURL, nil)
	if err != nil {
		return false
	}
	req.Host = "localhost"
	req.Header.Set("Accept", "text/event-stream")
	if lastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}

	tun.activeSSE.Add(1)
	defer tun.activeSSE.Add(-1)
	tun.touch()

	sseClient := &http.Client{Transport: tun.sseTr, Timeout: 0}
	resp, err := sseClient.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return true
		}
		c.invalidateWorkspaceTunnel(slug, tun)
		return false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		c.invalidateWorkspaceTunnel(slug, tun)
		return false
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	idleTimeout := c.effectiveSSEIdleReadTimeout()
	var idleTimedOut atomic.Bool
	idleTimer := time.AfterFunc(idleTimeout, func() {
		idleTimedOut.Store(true)
		_ = resp.Body.Close()
	})
	defer idleTimer.Stop()

	buf := make([]byte, 8<<10)
	atLineStart := true
	inComment := false
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			idleTimer.Reset(idleTimeout)
			if sseChunkHasEvent(buf[:n], &atLineStart, &inComment) {
				tun.touch()
				c.noteMachineActivity(slug)
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return true
			}
			flusher.Flush()
		}
		if rerr != nil {
			if idleTimedOut.Load() || (!errors.Is(rerr, io.EOF) && r.Context().Err() == nil) {
				c.invalidateWorkspaceTunnel(slug, tun)
			}
			return true
		}
	}
}

// sseChunkHasEvent scans an SSE byte chunk without buffering and returns true
// if it contains any byte on a non-empty, non-comment line (anything not
// starting with ':'). `: keepalive\n\n` comments return false (DECISIONS I-3045).
func sseChunkHasEvent(chunk []byte, atLineStart, inComment *bool) bool {
	sawEvent := false
	for _, b := range chunk {
		if b == '\n' {
			*atLineStart = true
			*inComment = false
			continue
		}
		if b == '\r' {
			continue
		}
		if *atLineStart {
			*atLineStart = false
			if b == ':' {
				*inComment = true
				continue
			}
			*inComment = false
			sawEvent = true
			continue
		}
		if !*inComment {
			sawEvent = true
		}
	}
	return sawEvent
}

// isPassiveWorkspacePoll reports whether a Workspace HTTP request is a
// background list/health poll that must not warm a new SSH ControlMaster or
// reset idle SSH release timers (DECISIONS I-3045).
func isPassiveWorkspacePoll(method, targetPath string) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	p := strings.TrimPrefix(targetPath, "/api/v1/")
	if rest, ok := strings.CutPrefix(p, "machines/"); ok {
		if _, afterMachine, ok2 := strings.Cut(rest, "/"); ok2 {
			p = afterMachine
		}
	}
	switch p {
	case "health", "fleet", "threads", "threads/digests", "browser/status", "voice/status", "usage":
		return true
	default:
		return false
	}
}

func (c *cloudBackend) ProxyWorkspace(w http.ResponseWriter, r *http.Request, id, rest string) {
	env, _ := c.getEnv()
	p, cacheFresh, err := c.resolveProjectCached(r.Context(), id)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	kind, targetPath, targetQuery := rewriteWorkspacePath(p.Slug, rest, r.URL.RawQuery)

	if kind == "browser" {
		c.BrowserRFB(w, r, p.Slug)
		return
	}

	// Fast-fail locally when a freshly fetched fleet snapshot already confirms
	// the machine is stopped or resting, avoiding doomed upstream proxy round trips.
	if cacheFresh && (p.State != "running" || p.Resting != nil) {
		writeCloudMachineNotRunning(w, p)
		return
	}
	// Never warm a new SSH ControlMaster from a stale project cache, because a
	// machine that just paused would be auto-woken by dialing gateway:22 (I-3045).
	canWarmSSH := cacheFresh && p.State == "running" && p.Resting == nil

	switch kind {
	case "sse":
		if tun := c.tryGetWarmWorkspaceTunnel(p); tun != nil {
			if c.tryProxySSHWorkspaceSSE(w, r, p.Slug, tun, targetPath, targetQuery) {
				return
			}
		} else if canWarmSSH && !c.isMachineIdleSuspended(p.Slug) {
			c.warmWorkspaceTunnelAsync(p)
		}
		ticketCtx, cancel := context.WithTimeout(r.Context(), cloudTicketTimeout)
		ticket, err := cli.MintWorkspaceStreamTicket(ticketCtx, env.Client, p.ID)
		cancel()
		if err != nil {
			writeHTTPError(w, mapCLIError(err))
			return
		}
		streamURL, err := apiHTTPURL(env.Cfg.APIURL, ticket.EventsPath, targetQuery)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "Invalid API URL.", nil)
			return
		}
		c.proxyCloudSSE(w, r, streamURL, cloudStreamOrigin(env.Cfg.APIURL), ticket.Cookies)
		return

	case "pty":
		if err := validateWSUpgrade(r); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
			return
		}
		c.noteMachineActivity(p.Slug)
		if tun := c.tryGetWarmWorkspaceTunnel(p); tun != nil {
			reqURI := targetPath
			if targetQuery != "" {
				reqURI += "?" + targetQuery
			}
			if tryProxyWebSocket(w, r, func(dctx context.Context) (net.Conn, *bufio.Reader, error) {
				return dialUnixWS(dctx, tun.sockPath, reqURI, "")
			}, func(delta int) {
				tun.activePTY.Add(int64(delta))
				tun.touch()
				c.noteMachineActivity(p.Slug)
			}) {
				return
			}
			if r.Context().Err() != nil {
				return
			}
			c.invalidateWorkspaceTunnel(p.Slug, tun)
		} else if canWarmSSH {
			c.warmWorkspaceTunnelAsync(p)
		}
		ticketCtx, cancel := context.WithTimeout(r.Context(), cloudTicketTimeout)
		ticket, err := cli.MintWorkspaceStreamTicket(ticketCtx, env.Client, p.ID)
		cancel()
		if err != nil {
			writeHTTPError(w, mapCLIError(err))
			return
		}
		wsURL, err := apiWSURL(env.Cfg.APIURL, ticket.PTYPath, targetQuery)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "Invalid API URL.", nil)
			return
		}
		hdr := cookieHeader(ticket.Cookies)
		if origin := cloudStreamOrigin(env.Cfg.APIURL); origin != "" {
			hdr.Set("Origin", origin)
		}
		proxyWebSocket(w, r, wsURL, hdr, "", nil)
		return
	}

	// Passive local archive capture for GET /threads/{id}, GET /threads, DELETE /threads/{id}.
	outW := w
	var archiveTap *archiveTapResponseWriter
	capKind, capTID := classifyArchiveRequest(r, targetPath, targetQuery)
	if c.archive != nil && capKind != passiveCaptureNone {
		archiveTap = &archiveTapResponseWriter{ResponseWriter: w}
		outW = archiveTap
		defer func() {
			if capKind == passiveCaptureLightThread {
				c.archive.ingestLight(p.Slug, capTID, archiveTap, func(w http.ResponseWriter, r *http.Request) { c.ProxyWorkspace(w, r, id, rest) })
				return
			}
			c.archive.ingestCapturedResponse(p.Slug, capKind, capTID, archiveTap)
		}()
	}

	// HTTP Workspace REST: use SSH-native Unix-socket fast-path ONLY if already
	// warm; if cold, warm asynchronously only when the fleet cache is fresh and
	// the machine is awake (not idle-suspended on a passive poll) so stale
	// caches never dial gateway:22 or auto-wake a freshly-paused VM (I-3045).
	passivePoll := isPassiveWorkspacePoll(r.Method, targetPath)
	if !passivePoll {
		c.noteMachineActivity(p.Slug)
	}
	if tun := c.tryGetWarmWorkspaceTunnelOpt(p, !passivePoll); tun != nil {
		if c.tryProxySSHWorkspaceHTTP(outW, r, p.Slug, tun, targetPath, targetQuery) {
			return
		}
	} else if canWarmSSH && (!passivePoll || !c.isMachineIdleSuspended(p.Slug)) {
		c.warmWorkspaceTunnelAsync(p)
	}

	// Fallback: Standard HTTP API proxy to <api_url>/projects/<project_id>/workspace/<path_after_/api/v1/>
	tokCtx, cancel := context.WithTimeout(r.Context(), cloudTokenTimeout)
	tok, err := cli.ClientAccessToken(tokCtx, env.Client, false)
	cancel()
	if err != nil {
		writeHTTPError(w, mapCLIError(err))
		return
	}
	wsRel := strings.TrimPrefix(targetPath, "/api/v1/")
	wsRel = strings.TrimPrefix(wsRel, "/")
	baseURL, err := url.Parse(strings.TrimSuffix(env.Cfg.APIURL, "/"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Invalid API URL.", nil)
		return
	}

	tr := c.wsWriteTransport
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		tr = c.wsReadTransport
	}

	proxy := &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = baseURL.Scheme
			pr.Out.URL.Host = baseURL.Host
			pr.Out.Host = baseURL.Host
			pr.Out.URL.Path = strings.TrimSuffix(baseURL.Path, "/") + "/projects/" + url.PathEscape(p.ID) + "/workspace/" + wsRel
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = targetQuery
			pr.Out.Header.Set("Authorization", "Bearer "+tok)
			pr.Out.Header.Del("Origin")
		},
		ModifyResponse: sanitizeWorkspaceProxyResponse,
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			if req.Context().Err() != nil {
				return
			}
			var netErr net.Error
			if errors.Is(proxyErr, context.DeadlineExceeded) || (errors.As(proxyErr, &netErr) && netErr.Timeout()) {
				writeError(rw, http.StatusGatewayTimeout, "workspace_timeout", "Workspace request timed out.", nil)
				return
			}
			writeError(rw, http.StatusBadGateway, "upstream_unreachable", "Could not reach control-plane workspace proxy.", nil)
		},
	}
	proxy.ServeHTTP(outW, r)
}

func (c *cloudBackend) proxyCloudSSE(w http.ResponseWriter, r *http.Request, streamURL, origin string, cookies []*http.Cookie) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "Streaming unsupported.", nil)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, streamURL, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Could not build upstream SSE request.", nil)
		return
	}
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	req.Header.Set("Accept", "text/event-stream")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if lastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}

	sseClient := &http.Client{Transport: c.sseTransport, Timeout: 0}
	resp, err := sseClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not connect to workspace event stream.", nil)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 64<<10))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	idleTimeout := c.effectiveSSEIdleReadTimeout()
	idleTimer := time.AfterFunc(idleTimeout, func() {
		_ = resp.Body.Close()
	})
	defer idleTimer.Stop()

	buf := make([]byte, 8<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			idleTimer.Reset(idleTimeout)
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			flusher.Flush()
		}
		if rerr != nil {
			return
		}
	}
}

// ---------- Cloud Mapping Helpers ----------

func mapCLIMe(me *cli.Me) *DesktopUser {
	if me == nil {
		return nil
	}
	plan := ""
	if me.Billing.Plan != nil {
		plan = *me.Billing.Plan
	}
	return &DesktopUser{
		ID:            me.ID,
		Handle:        me.Handle,
		Email:         me.Email,
		GitHubLogin:   me.GitHubLogin,
		Plan:          plan,
		BillingStatus: me.Billing.Status,
		Limits: DesktopLimits{
			Projects: me.Limits.Projects,
			XL:       me.Limits.XL,
			MemoryGB: me.Limits.MemoryGB,
			DiskGB:   me.Limits.DiskGB,
			EgressGB: me.Limits.EgressGB,
			Hosts:    me.Limits.Hosts,
		},
	}
}

func mapCLIQuestion(q *cli.Question) DesktopAsk {
	kind := "question"
	if q.Grant != nil {
		kind = "connector_grant"
	} else if q.Secret != "" {
		kind = "secret"
	}
	opts := q.Options
	if opts == nil {
		opts = []string{}
	}
	var link *AskLink
	if q.Link != nil && q.Link.URL != "" {
		link = &AskLink{URL: q.Link.URL, Label: q.Link.Label}
	}
	var grant *AskGrant
	if q.Grant != nil {
		var liveUntil *string
		if q.Grant.LiveUntil != nil {
			s := q.Grant.LiveUntil.UTC().Format(time.RFC3339)
			liveUntil = &s
		}
		grant = &AskGrant{
			ConnectorID:      q.Grant.ConnectorID,
			Connector:        q.Grant.Connector,
			Kind:             q.Grant.Kind,
			Scope:            q.Grant.Scope,
			ScopeDescription: q.Grant.ScopeDescription,
			DurationS:        q.Grant.DurationS,
			Repeat:           q.Grant.Repeat,
			Confirm:          q.Grant.Confirm,
			RecentGrants:     q.Grant.RecentGrants,
			LiveScope:        q.Grant.LiveScope,
			LiveUntil:        liveUntil,
		}
	}
	return DesktopAsk{
		ID:        q.ID,
		Machine:   q.Project,
		ProjectID: q.ProjectID,
		Kind:      kind,
		Agent:     q.Agent,
		Window:    q.Window,
		Text:      q.Text,
		Options:   opts,
		State:     q.State,
		Secret:    q.Secret,
		Link:      link,
		Grant:     grant,
		CreatedAt: q.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt: q.ExpiresAt.UTC().Format(time.RFC3339),
	}
}

func mapBridgeStatus(st cli.DesktopBridgeStatus) BridgeStatus {
	var started *string
	if st.StartedAt != nil {
		s := st.StartedAt.UTC().Format(time.RFC3339)
		started = &s
	}
	navs := make([]BridgeNavEntry, 0, len(st.RecentNavs))
	for _, n := range st.RecentNavs {
		navs = append(navs, BridgeNavEntry{
			Timestamp: n.Timestamp.UTC().Format(time.RFC3339),
			Place:     n.Place,
			Blocked:   n.Blocked,
		})
	}
	allow := st.Allow
	if allow == nil {
		allow = []string{}
	}
	return BridgeStatus{
		Machine:       st.Machine,
		Active:        st.Active,
		State:         st.State,
		Browser:       st.Browser,
		SwitchMode:    st.SwitchMode,
		Allow:         allow,
		AgentAttached: st.AgentAttached,
		StartedAt:     started,
		Error:         st.Error,
		RecentNavs:    navs,
	}
}

func mapCLIError(err error) error {
	if err == nil {
		return nil
	}
	var he *httpError
	if errors.As(err, &he) {
		return he
	}
	if cli.IsGatewayRateLimited(err) {
		out := newHTTPError(http.StatusTooManyRequests, "rate_limited", err.Error(), nil)
		out.cause = err
		return out
	}
	if cli.IsNotLoggedIn(err) {
		out := newHTTPError(http.StatusUnauthorized, "unauthenticated", "Not logged in.", nil)
		out.cause = err
		return out
	}
	if cli.IsUnreachable(err) {
		out := newHTTPError(http.StatusBadGateway, "upstream_unreachable", "Could not reach Repose API.", nil)
		out.cause = err
		return out
	}
	if ae, ok := cli.IsAPIError(err); ok {
		status := ae.Status
		if status < 400 {
			status = http.StatusBadGateway
		}
		code := ae.Code
		if code == "" {
			code = "internal"
		}
		out := newHTTPError(status, code, ae.Message, ae.Detail)
		out.cause = err
		return out
	}
	out := newHTTPError(http.StatusInternalServerError, "internal", err.Error(), nil)
	out.cause = err
	return out
}

func apiHTTPURL(apiURL, streamPath, rawQuery string) (string, error) {
	u, err := url.Parse(apiURL)
	if err != nil {
		return "", err
	}
	res := u.Scheme + "://" + u.Host + "/" + strings.TrimPrefix(streamPath, "/")
	if rawQuery != "" {
		res += "?" + rawQuery
	}
	return res, nil
}

func apiWSURL(apiURL, streamPath, rawQuery string) (string, error) {
	u, err := url.Parse(apiURL)
	if err != nil {
		return "", err
	}
	scheme := "ws"
	if u.Scheme == "https" {
		scheme = "wss"
	}
	res := scheme + "://" + u.Host + "/" + strings.TrimPrefix(streamPath, "/")
	if rawQuery != "" {
		res += "?" + rawQuery
	}
	return res, nil
}

// cloudStreamOrigin derives the Origin header expected by api.repose.run's
// authenticateWorkspaceStream check (DashboardOrigins) from the configured API
// base URL (e.g. https://api.repose.run/v1 -> https://repose.run).
func cloudStreamOrigin(apiBase string) string {
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "https://repose.run"
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "wss":
		scheme = "https"
	case "ws":
		scheme = "http"
	}
	hostname := strings.ToLower(u.Hostname())
	if rest, ok := strings.CutPrefix(hostname, "api."); ok && rest != "" {
		hostname = rest
	}
	host := hostname
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	return scheme + "://" + host
}

func cookieHeader(cookies []*http.Cookie) http.Header {
	hdr := make(http.Header)
	parts := make([]string, 0, len(cookies))
	for _, ck := range cookies {
		parts = append(parts, ck.Name+"="+ck.Value)
	}
	if len(parts) > 0 {
		hdr.Set("Cookie", strings.Join(parts, "; "))
	}
	return hdr
}
