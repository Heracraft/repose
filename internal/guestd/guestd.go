// Package guestd is the daemon inside every repose guest. It serves the
// protocol of docs/interfaces/vsock-guestd.md on vsock port 5000 and has no
// network listener of any kind.
package guestd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/authshare"
	"github.com/heracraft/repose/internal/guestd/config"
	gconnectors "github.com/heracraft/repose/internal/guestd/connectors"
	"github.com/heracraft/repose/internal/guestd/exec"
	"github.com/heracraft/repose/internal/guestd/freeze"
	"github.com/heracraft/repose/internal/guestd/fs"
	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/hostports"
	"github.com/heracraft/repose/internal/guestd/project"
	"github.com/heracraft/repose/internal/guestd/questions"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/secrets"
	"github.com/heracraft/repose/internal/guestd/ssh"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/guestd/system"
	"github.com/heracraft/repose/internal/guestd/trigger"
	"github.com/heracraft/repose/internal/guestd/warn"
	gworkspace "github.com/heracraft/repose/internal/guestd/workspace"
	"github.com/heracraft/repose/internal/handover"
	"github.com/heracraft/repose/internal/msglink"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/vsockrpc"
)

// ProtocolVersion is what Ping reports. docs/workstreams/04-guestd.md §8:
// hostd refuses to send a request a guest's version does not know, so a new
// hostd with old guests degrades per request instead of failing outright.
const ProtocolVersion = "1"

// NotifyQueue is the depth of the notification buffer. Past it, notifications
// are dropped and counted rather than blocking the guest
// (docs/workstreams/04-guestd.md §5).
const NotifyQueue = 256

// DefaultDeadline bounds a request handler that does not set its own.
const DefaultDeadline = 30 * time.Second

// BootDeadline backstops RegisterPaths and SetupProject, which wait on
// the boot: the load of the closure's registration, and home-manager's
// first activation before the session unit starts. A busy host took both
// past DefaultDeadline and failed creates that would have finished
// (DECISIONS I-705).
//
// It is a backstop and no longer the deadline that decides a start. How
// long either phase takes is a property of the host's hardware, so the
// host sets the limit it will wait (hostd's --paths-timeout and
// --setup-timeout) and reports which phase ran out; this one only stops a
// handler living forever, and so sits well above any host's figure. While
// it was 3 minutes it was the limit that fired on hardware slower than
// Azure, and the guest's own error reached the user as a sentence that
// named no phase: on the Mac appliance every start after a stop failed in
// this pair, five for five, and the phase was unknowable (ENG-80,
// DECISIONS I-1408).
const BootDeadline = 20 * time.Minute

// ReadyPollInterval is how often the readiness check looks for sshd. It
// reads /proc/net/tcp and stops at the first hit, so a short step costs
// nothing and takes up to 0.4 s off every boot's Ready (DECISIONS I-161).
const ReadyPollInterval = 100 * time.Millisecond

// Config builds a Server. The zero value is a real guest; tests fill in Root,
// the dev socket and the fakes.
type Config struct {
	// Inherited are the listeners of the guestd before this one, by name, and
	// Serving is called when this one serves on all of them (internal/handover).
	Inherited map[string]net.Listener
	Serving   func()

	// Root prefixes every path, for tests. Empty on a real guest.
	Root string
	// DevSocket, when set, serves the protocol on that unix socket instead of
	// vsock: the --dev-socket mode for machines without vsock.
	DevSocket string
	// VsockPort defaults to 5000.
	VsockPort uint32
	// HookSocket overrides the hook socket path; empty uses the convention.
	HookSocket string
	// HerdrSocket overrides herdr's socket path (tests: sun_path is short);
	// empty uses /home/dev/.config/herdr/herdr.sock under Root. HerdrUID,
	// when above 0, is the peer uid that socket must have in place of
	// dev's.
	HerdrSocket string
	HerdrUID    int

	FreezeTimeout time.Duration
	SwitchTimeout time.Duration

	Log *slog.Logger

	// Dependencies. Nil means the real implementation.
	Runner  sysdep.Runner
	Freezer sysdep.Freezer
	Docker  sysdep.Docker
	Now     func() time.Time

	// Runtime overrides the runtime guestd detects from mountinfo
	// (sysdep.DetectRuntime). Empty detects, which is what a guest does.
	Runtime sysdep.Runtime

	// Menu overrides how ApplyMenu checks a service port and is ready
	// (tests). Nil is the real check of /proc/net/tcp.
	MenuPortWait config.PortWaiter

	// MenuKeepalive is how often a running ApplyMenu sends its empty
	// progress line (tests). Zero is config.KeepaliveInterval.
	MenuKeepalive time.Duration

	// ConnectorListener serves the connectors' HTTP path in place of
	// 127.0.0.1:9228 (tests). Nil binds 9228, except in --dev-socket
	// mode, where no listener is bound unless one is given.
	ConnectorListener net.Listener
	// ConnectorDial opens a connection to hostd's port 5300 in place of
	// the vsock dial (tests). Nil is vsock CID 2 port 5300.
	ConnectorDial func(ctx context.Context) (net.Conn, error)

	// SkipReadyProbe makes Ready fire immediately instead of waiting for
	// sshd. Tests set it; a guest never does.
	SkipReadyProbe bool

	// Workspace overrides the workspace hot-swap handler (tests). Nil builds
	// the default handler from Paths and Runner.
	Workspace *gworkspace.Swapper

	// StepClock overrides unix.ClockSettime for Ping.clock_unix_ns (tests).
	// Nil calls the kernel directly (DECISIONS I-2353).
	StepClock func(unixNs int64) error

	// VerifyWorkspaceCaller overrides /proc+cgroup caller verification on
	// /relay/workspace/* (tests). Nil runs the real verification.
	VerifyWorkspaceCaller func(pid int) bool
}

// Server is the daemon.
// FeatureQuestionSecret is the Ping feature of a hostd that relays a
// secret question's name (DECISIONS I-929).
const FeatureQuestionSecret = "question_secret"

// FeatureConnectors is the Ping feature of a hostd that relays
// AgentQuestion.grant_* and WriteConnectors (DECISIONS I-1852).
const FeatureConnectors = "connectors"

type Server struct {
	cfg   Config
	paths sysdep.Paths
	log   *slog.Logger
	now   func() time.Time
	// relaysSecret: the hostd that last pinged relays AgentQuestion.secret.
	relaysSecret atomic.Bool
	// relaysConnectors: the hostd that last pinged relays grant questions
	// and WriteConnectors.
	relaysConnectors atomic.Bool

	freeze  *freeze.Handler
	system  *system.Handler
	fs      *fs.Handler
	secrets *secrets.Handler
	// conns is the connectors' set and the 9228 listener (DECISIONS
	// I-1844, I-1860).
	conns *gconnectors.Handler
	// hostPorts manages opt-in guest loopback listeners forwarded to Mac
	// host localhost over vsock port 5301 (DECISIONS I-2810).
	hostPorts *hostports.Handler
	ssh     *ssh.Handler
	project *project.Handler
	sampler *sample.Handler
	watcher *sample.Watcher
	// authShare keeps the Claude login file bound to the share's file
	// (DECISIONS I-1780).
	authShare *authshare.Keeper
	exec      *exec.Handler
	warn      *warn.Checker
	hooks     *hooks.Server
	asks      *questions.Store
	// relay is the agent relay (DECISIONS I-1786).
	relay *relay.Relay
	// menu is ApplyMenu's, on an erofs guest (DECISIONS I-1460, I-1476).
	menu *config.Handler
	// triggers is the machine's half of a trigger (DECISIONS I-1248):
	// the set the api pushes, the receiver on 9227, the runs and their
	// supervisor.
	triggers *trigger.Runner
	// workspace stages, swaps, and rolls back /usr/local/bin/repose-workspace
	// on erofs guests without restarting the VM (DECISIONS I-2096).
	workspace *gworkspace.Swapper

	notify  chan *guestdv1.Envelope
	dropped atomic.Uint64

	started time.Time
	bootID  string

	mu    sync.Mutex
	conn  *vsockrpc.Conn
	ready bool
}

// New builds the server and its handlers.
func New(cfg Config) (*Server, error) {
	if cfg.Log == nil {
		cfg.Log = obs.Nop(obs.ComponentGuestd)
	}
	log := cfg.Log
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.VsockPort == 0 {
		cfg.VsockPort = vsockrpc.Port
	}
	paths := sysdep.Paths{Root: cfg.Root}
	rt := cfg.Runtime
	if rt == "" {
		rt = sysdep.DetectRuntime(paths)
	}
	paths.Erofs = rt == sysdep.RuntimeErofs

	runner := cfg.Runner
	if runner == nil {
		runner = sysdep.ExecRunner{}
	}
	freezer := cfg.Freezer
	if freezer == nil {
		freezer = sysdep.IoctlFreezer{}
	}
	docker := cfg.Docker
	if docker == nil {
		docker = sysdep.NewSocketDocker(paths.DockerSock(), 2*time.Second)
	}

	s := &Server{
		cfg:     cfg,
		paths:   paths,
		log:     log,
		now:     cfg.Now,
		notify:  make(chan *guestdv1.Envelope, NotifyQueue),
		started: cfg.Now(),
	}
	s.bootID = readBootID(paths)

	s.freeze = freeze.New(freezer, paths.RootMount(), cfg.FreezeTimeout, s.Warn, log)
	s.system = system.New(paths, runner, cfg.SwitchTimeout, log)
	s.fs = fs.New(paths, runner, 0, log)
	s.secrets = secrets.New(paths, runner, log)
	s.conns = gconnectors.New(paths, runner, log, cfg.Now)
	s.hostPorts = hostports.New(log, nil)
	s.conns.RefreshEnv = s.secrets.RefreshEnv
	s.conns.DialHost = cfg.ConnectorDial
	s.conns.AuthFailed = func(id string) {
		s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_ConnectorAuthFailed{ConnectorAuthFailed: &guestdv1.ConnectorAuthFailed{ConnectorId: id}}})
	}
	s.ssh = ssh.New(paths, runner, log)
	s.project = project.New(paths, runner, log)
	// A clone that failed for good tells the owner as an agent's
	// message does (DECISIONS I-1968): the machine's events and the
	// owner's channels.
	s.project.SetCloneNotify(func(summary string) { s.AgentEvent("", "", hooks.KindMessage, summary) })
	s.watcher = sample.NewWatcher(paths, runner, docker, s.project, s, log, cfg.Now)
	if cfg.HerdrSocket != "" {
		s.watcher.SetHerdrSocket(cfg.HerdrSocket, cfg.HerdrUID)
	}
	s.sampler = sample.NewHandler(paths, s.watcher, log, cfg.Now)
	s.exec = exec.New(paths, runner, log)
	s.authShare = &authshare.Keeper{Paths: paths, Log: log, Now: cfg.Now, Every: authshare.Interval}
	s.menu = config.New(paths, runner, cfg.MenuPortWait, log)
	if cfg.Workspace != nil {
		s.workspace = cfg.Workspace
	} else {
		s.workspace = gworkspace.New(gworkspace.Config{Paths: paths, Runner: runner, Log: log})
	}
	s.warn = warn.New(paths, s.Warn, log, cfg.Now)
	s.warn.OOM = s.WarnOOM

	hookPath := cfg.HookSocket
	if hookPath == "" {
		hookPath = paths.HooksSock()
	}
	_, devGID := sysdep.DevIdentity()
	s.hooks = hooks.NewServer(hookPath, devGID, nil, s.sampler.WindowOfPane, log)
	s.hooks.SetHookSink(s.onHook)
	s.hooks.SetHerdrResolver(s.watcher.ResolveHerdr)
	s.hooks.SetAgentSink(s.onAgentHook)
	s.hooks.SetAgentLookup(s.watcher.RegistryAgent)
	s.hooks.SetWindowProc(s.watcher.WindowAgentProc)
	s.hooks.SetSessionSink(s.watcher.RecordSession)
	s.hooks.SetProcRoot(paths.Proc())
	s.asks = questions.New(paths.QuestionsDir(), s.emitQuestion, log, cfg.Now)
	s.hooks.EnableAsk(s.asks, s.AgentEvent)
	s.hooks.SetSecretRelay(s.relaysSecret.Load)
	s.hooks.SetGrantRelay(s.relaysConnectors.Load)
	s.hooks.SetGrantCheck(s.conns.CheckGrantAsk)
	s.hooks.SetLinkSink(s.AgentEventLinked)
	// repose-presence reads the owner's presence off the same signals
	// the hold uses (DECISIONS I-689, I-1098).
	s.hooks.SetPresence(s.sampler.Attached)
	// The runner reads a window's agent state from the watcher and a
	// pending question from the asks store, which both already know.
	s.triggers = trigger.New(paths, runner, triggerAgents{w: s.watcher, q: s.asks},
		func() trigger.Project {
			return trigger.Project{Slug: s.project.Slug(), Checkout: s.project.Checkout(), Mux: s.project.Multiplexer()}
		},
		s.emitTriggerRun, log, cfg.Now)
	// And back the other way: `repose say` picks the machine's one agent
	// out of the windows the watcher reports, and the registry is what
	// says which of them hold a trigger's own run (DECISIONS I-1356).
	s.watcher.SetRunWindows(s.triggers.RunWindows)
	s.watcher.SetHeadlessRuns(s.triggers.HeadlessRuns)
	// A done run's agent loses its OOM protection (DECISIONS I-1941).
	s.watcher.SetDoneWindows(s.triggers.DoneWindows)
	// The agent relay delivers through say and the Workspace bridge, so it reads
	// the watcher, and its switch is project.json's (DECISIONS I-1786, I-2340).
	var wsMainPID func(context.Context) (int, error)
	if cfg.VerifyWorkspaceCaller == nil {
		wsMainPID = workspaceMainPID(paths, runner)
	}
	s.relay = relay.New(relay.Config{Source: s.watcher, ProcRoot: paths.Proc(),
		IDsFile: filepath.Join(paths.RunDir(), "relay-ids.json"), Enabled: s.project.RelayOn, Now: cfg.Now, Log: log,
		WorkspaceCgroupProcs:    paths.WorkspaceCgroupProcs(),
		AllowedWorkspaceSockDir: filepath.Dir(paths.WorkspaceSocket()),
		WorkspaceActivateSocket: paths.WorkspaceSocket(),
		VerifyWorkspaceCaller:   cfg.VerifyWorkspaceCaller,
		WorkspaceMainPID:        wsMainPID,
		Emit: func(agent, window, agentID, summary string) {
			if strings.HasPrefix(agentID, "ws:") {
				agentID = s.watcher.WireID(agentID)
			}
			s.agentEventOf(agent, window, agentID, sample.KindAgentPrompted, summary)
		}})
	s.watcher.SetWorkspaceSource(s.relay.WorkspaceSignals)
	s.watcher.SetSayObserver(s.relay)
	s.hooks.SetRelay(s.relay)
	// Interactive triggers spawn Workspace threads via the relay bridge (I-2771).
	s.triggers.SetWorkspace(triggerWorkspace{r: s.relay})
	s.relay.SetWorkspaceTriggerDoneSink(func(ev relay.WorkspaceTriggerDoneRequest) {
		s.triggers.OnWorkspaceTriggerDone(ev.RunID, ev.ThreadID, ev.State, ev.Reason, ev.Summary)
	})
	s.hooks.SetRelayObserver(func(pid int, window, kind, summary string) {
		s.relay.ObserveHook(pid, window, "", kind, summary)
	})
	return s, nil
}

// workspaceMainPID asks systemd for the machine's own Workspace daemon.
func workspaceMainPID(paths sysdep.Paths, runner sysdep.Runner) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		_, pid, err := gworkspace.ServiceState(ctx, paths, runner)
		return pid, err
	}
}

// Runtime is the runtime the server was built for.
func (s *Server) Runtime() sysdep.Runtime { return s.paths.Runtime() }

// HookSocketPath is where agents POST, after Run has created it.
func (s *Server) HookSocketPath() string { return s.hooks.Addr() }

// Run listens and serves until ctx is done. It returns the first error that
// stops it; a connection ending is not one.
func (s *Server) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := os.MkdirAll(s.paths.RunDir(), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", s.paths.RunDir(), err)
	}
	// Before serving, so hostd's first command finds the secrets loadable
	// (DECISIONS I-475). A failure is logged; WriteSecrets rewrites it all.
	if err := s.secrets.Restore(ctx); err != nil {
		s.log.Warn("could not rebuild the secrets refresh file", "event", "write_secrets", "error_code", sysdep.CodeOf(err))
	}
	// The connectors' set comes back off the tmpfs, so a guestd restart
	// answers on 9228 as before (proposal §4.6).
	s.conns.Restore()
	s.conns.Inherit(s.cfg.Inherited)
	s.triggers.Inherited = s.cfg.Inherited[trigger.SocketName]
	if ln := s.cfg.Inherited[hooks.SocketName]; ln != nil {
		s.hooks.Adopt(ln)
	} else if err := s.hooks.Listen(); err != nil {
		return err
	}
	go func() {
		if err := s.hooks.Serve(); err != nil {
			s.log.Error("the hook socket stopped serving", "event", "hook_bad_payload", "error", err.Error())
		}
	}()
	// What agents have sent each other and nobody has yet outlives this guestd,
	// a restart included. Saved after the hook socket has closed: until then a
	// message can come in or be fetched.
	defer s.relay.Save()
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		if err := s.hooks.Close(shutCtx); err != nil {
			s.log.Warn("could not close the hook socket", "event", "shutdown")
		}
	}()

	l, err := s.listen()
	if err != nil {
		return err
	}
	defer l.Close() //nolint:errcheck // the listener is torn down with the process
	if s.cfg.DevSocket != "" {
		s.log.Info("listening on the dev unix socket", "event", "ready", "transport", "unix", "runtime", string(s.paths.Runtime()))
	} else {
		s.log.Info(fmt.Sprintf("listening on vsock port %d", s.cfg.VsockPort),
			"event", "ready", "transport", "vsock", "port", s.cfg.VsockPort, "runtime", string(s.paths.Runtime()))
	}

	go s.watcher.Run(ctx)
	go s.asks.Run(ctx)
	go s.relay.Run(ctx)
	go s.authShare.Loop(ctx)
	// The trigger receiver and the runs' supervisor (DECISIONS I-1250,
	// I-1256). The set comes off the volume and the reconcile runs
	// first, so a delivery that lands a second after a guestd restart
	// still fires, and a run whose agent is still working through that
	// restart is not failed.
	s.triggers.Load()
	s.triggers.EnsureDirs()
	s.triggers.Reconcile(ctx)
	go func() {
		if err := s.triggers.Serve(ctx); err != nil {
			s.log.Error("the trigger receiver stopped serving", "event", "listen", "listener", "triggers")
		}
	}()
	go s.triggers.Supervise(ctx)
	if ln := s.cfg.ConnectorListener; ln != nil {
		go func() {
			if err := s.conns.ServeListener(ctx, ln); err != nil {
				s.log.Error("the connector listener stopped serving", "event", "listen", "listener", "connectors")
			}
		}()
	} else if s.cfg.DevSocket == "" {
		go func() {
			if err := s.conns.Serve(ctx); err != nil {
				s.log.Error("the connector listener stopped serving", "event", "listen", "listener", "connectors")
			}
		}()
	}
	go s.warn.Run(ctx)
	go s.readyProbe(ctx)
	// The roots of the shared store's paths (DECISIONS I-588) are brought
	// up to date by every registration; this covers a guestd that started
	// without one, such as the first run of a guestd an in-place switch
	// installed.
	// An erofs guest has no store to root (DECISIONS I-1474).
	if !s.paths.Erofs {
		go s.system.SyncViewRoots(ctx)
	} else {
		go s.workspace.Warm()
	}
	go func() {
		<-ctx.Done()
		_ = l.Close()
		s.mu.Lock()
		c := s.conn
		s.conn = nil
		s.mu.Unlock()
		if c != nil {
			_ = c.Close()
		}
		if err := s.freeze.Close(); err != nil {
			s.log.Error("could not thaw at shutdown", "event", "shutdown")
		}
	}()

	if s.cfg.Serving != nil {
		s.cfg.Serving()
	}
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept on %s: %w", s.transport(), err)
		}
		// One connection at a time: a new hostd replaces the old, which gets
		// EOF, so a hostd restart reconnects cleanly.
		s.serve(ctx, c)
	}
}

// Sockets are the listeners that the next guestd serves on. The control port is
// not among them: hostd dials again.
func (s *Server) Sockets() ([]handover.Socket, error) {
	out, err := s.conns.Sockets()
	if err != nil {
		return nil, err
	}
	for _, get := range []func() (handover.Socket, error){s.hooks.HandOver, s.triggers.Socket} {
		var sock handover.Socket
		if sock, err = get(); err != nil {
			break
		}
		if sock.File != nil {
			out = append(out, sock)
		}
	}
	if err != nil {
		for _, sock := range out {
			_ = sock.File.Close()
		}
		return nil, err
	}
	return out, nil
}

// Leave says that the sockets are the next guestd's. End Run after it, and then
// Drain.
func (s *Server) Leave() {
	s.hooks.Leave()
	s.conns.HandOver()
}

// Drain returns when the connector calls that are open have ended.
func (s *Server) Drain(ctx context.Context) error { return s.conns.Drain(ctx) }

func (s *Server) transport() string {
	if s.cfg.DevSocket != "" {
		return "unix"
	}
	return "vsock"
}

func (s *Server) listen() (net.Listener, error) {
	if s.cfg.DevSocket != "" {
		return vsockrpc.ListenUnix(s.cfg.DevSocket)
	}
	return vsockrpc.Listen(s.cfg.VsockPort)
}

// serve installs c as the current connection, replacing any earlier one, and
// starts its reader and notification writer.
func (s *Server) serve(ctx context.Context, c net.Conn) {
	conn := vsockrpc.NewConn(c)

	s.mu.Lock()
	old := s.conn
	s.conn = conn
	s.mu.Unlock()
	if old != nil {
		s.log.Info("replacing the previous hostd connection", "event", "ready")
		_ = old.Close()
	}

	connCtx, cancel := context.WithCancel(ctx)
	go s.writeNotifications(connCtx, conn)
	go func() {
		defer cancel()
		s.readRequests(connCtx, conn)
	}()

	// Ready is sent on every new connection, so a hostd that restarted learns
	// the guest is up without waiting for a boot.
	if s.isReady() {
		s.emitReady()
	}
	// Every question still waiting is announced again: the hostd that
	// carried the first announcement may have restarted before the api
	// acked it, and the api inserts by question_id (DECISIONS I-244).
	// So is every close made here in the last questions.Keep, which the
	// api applies only to a pending row (I-690).
	for _, q := range s.asks.Pending() {
		s.emitQuestion(q)
	}
}

// ServeConn serves one already-accepted connection. Tests use it; Run uses
// serve.
func (s *Server) ServeConn(ctx context.Context, c net.Conn) {
	s.serve(ctx, c)
	<-ctx.Done()
}

func (s *Server) readRequests(ctx context.Context, conn *vsockrpc.Conn) {
	for {
		env, err := conn.Recv()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				s.log.Warn("connection ended", "event", "ready", "reason", "read_error")
			}
			s.clearConn(conn)
			return
		}
		req := env.GetRequest()
		if req == nil {
			continue
		}
		go s.dispatch(ctx, conn, env.GetRequestId(), req)
	}
}

func (s *Server) clearConn(conn *vsockrpc.Conn) {
	s.mu.Lock()
	if s.conn == conn {
		s.conn = nil
	}
	s.mu.Unlock()
	_ = conn.Close()
}

// writeNotifications drains the queue onto conn.
func (s *Server) writeNotifications(ctx context.Context, conn *vsockrpc.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case env := <-s.notify:
			if err := conn.Send(env); err != nil {
				// Put it back if there is room; otherwise it is counted as a
				// drop like any other.
				select {
				case s.notify <- env:
				default:
					s.dropped.Add(1)
				}
				return
			}
		}
	}
}

// enqueue puts a notification on the queue, dropping and counting when full.
func (s *Server) enqueue(n *guestdv1.Notify) {
	env := &guestdv1.Envelope{Body: &guestdv1.Envelope_Notify{Notify: n}}
	select {
	case s.notify <- env:
	default:
		dropped := s.dropped.Add(1)
		if dropped == 1 || dropped%NotifyQueue == 0 {
			s.log.Warn("notification queue is full; notifications are being dropped",
				"event", "ready", "dropped", dropped)
		}
	}
}

// Dropped is how many notifications have been dropped for want of a hostd.
func (s *Server) Dropped() uint64 { return s.dropped.Load() }

// Warn queues a Warning notification. It never blocks.
func (s *Server) Warn(kind, detail string) {
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_Warning{
		Warning: &guestdv1.Warning{Kind: kind, Detail: detail},
	}})
}

// WarnOOM queues an `oom` Warning with the killed process, the kills in
// the last hour and whether the whole machine ran out (DECISIONS I-1943).
// detail is the process name, which is what an older hostd reads.
func (s *Server) WarnOOM(o warn.OOM) {
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_Warning{
		Warning: &guestdv1.Warning{Kind: warn.KindOOM, Detail: o.Process, Process: o.Process,
			Kills: uint32(min(max(o.Kills, 0), 1<<31)), WholeMachine: o.WholeMachine},
	}})
}

// AgentState queues an AgentState notification (the sample.Emitter interface).
func (s *Server) AgentState(agent, window, state string) {
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_AgentState{
		AgentState: &guestdv1.AgentState{Agent: agent, TmuxWindow: window, State: state},
	}})
}

// AgentStateOf is AgentState with the agent's id (the
// sample.AgentIDEmitter interface, DECISIONS I-1676).
func (s *Server) AgentStateOf(agent, window, agentID, state string) {
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_AgentState{
		AgentState: &guestdv1.AgentState{Agent: agent, TmuxWindow: window, State: state, AgentId: agentID},
	}})
}

// AgentEvent queues an AgentEvent notification (the sample.Emitter interface).
func (s *Server) AgentEvent(agent, window, kind, summary string) {
	s.agentEventOf(agent, window, "", kind, summary)
}

// AgentEventOf is AgentEvent with the agent's id (the
// sample.AgentEventIDEmitter interface): a say posted to a windowless
// Claude Code's inbox (DECISIONS I-1766).
func (s *Server) AgentEventOf(agent, window, agentID, kind, summary string) {
	s.agentEventOf(agent, window, agentID, kind, summary)
}

func (s *Server) agentEventOf(agent, window, agentID, kind, summary string) {
	s.triggers.OnAgentEvent(window, kind, summary, "", "")
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_AgentEvent{
		AgentEvent: &guestdv1.AgentEvent{Agent: agent, TmuxWindow: window, Kind: kind, Summary: summary, AgentId: agentID},
	}})
}

// AgentEventLinked is AgentEvent with the link a `repose-notify --link`
// attached (DECISIONS I-931).
func (s *Server) AgentEventLinked(agent, window, kind, summary string, link msglink.Link) {
	s.triggers.OnAgentEvent(window, kind, summary, link.URL, link.Label)
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_AgentEvent{
		AgentEvent: &guestdv1.AgentEvent{Agent: agent, TmuxWindow: window, Kind: kind, Summary: summary, LinkUrl: link.URL, LinkLabel: link.Label},
	}})
}

// emitQuestion queues a Question notification for an ask that opened, is
// re-announced, or was closed from this side.
func (s *Server) emitQuestion(q questions.Question) {
	state := q.State
	if state == questions.StateOpen {
		state = ""
		s.relay.ObserveQuestion(q.ID, q.Window, q.AgentProc, q.Text)
	}
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_Question{Question: &guestdv1.Question{
		QuestionId: q.ID, Agent: q.Agent, TmuxWindow: q.Window, Text: q.Text,
		Options: q.Options, TimeoutS: q.TimeoutS, State: state, Reason: q.Reason, Secret: q.Secret,
		LinkUrl: q.LinkURL, LinkLabel: q.LinkLabel, AgentId: s.watcher.WireID(q.AgentProc),
		GrantConnector: q.Grant, GrantScope: q.GrantScope, GrantDurationS: q.GrantDurationS,
	}}})
}

// Connectors is the connectors' handler (tests).
func (s *Server) Connectors() *gconnectors.Handler { return s.conns }

// Questions is the ask store (tests).
func (s *Server) Questions() *questions.Store { return s.asks }

// onHook is what the hook socket calls: relay to hostd and fold into the
// agent-state machine so the next Sample agrees with the notification. A
// hook with no window (outside tmux, or a herdr pane no agent is in,
// I-506) is relayed under the agent's name and changes no window's state:
// the tmux window named "claude" is not the Claude in a herdr pane.
//
// A prompt (I-690) or a resume never leaves the guest: it only marks the
// window working. A SessionStart only marks the window's agent at its
// prompt (I-1764).
func (s *Server) onHook(agent, window, kind, summary, sessionID string) bool {
	if kind == hooks.KindPrompt || kind == hooks.KindResume || kind == hooks.KindSessionStart || kind == hooks.KindSessionEnd {
		if window != "" {
			changed := s.watcher.RecordHookSession(window, kind, sessionID, s.now())
			if kind == hooks.KindPrompt || kind == hooks.KindResume {
				s.triggers.OnAgentEvent(window, kind, "", "", "")
			}
			return changed
		}
		return false
	}
	if window == "" {
		s.AgentEvent(agent, agent, kind, summary)
		return true
	}
	if !s.watcher.RecordHookSession(window, kind, sessionID, s.now()) {
		return false
	}
	s.AgentEvent(agent, window, kind, summary)
	return true
}

// onAgentHook is what the hook socket calls for an agent with no
// terminal (DECISIONS I-1676): the agent registry records it, and a
// completion, a needs_input or an error is relayed as before, under the
// agent's name, now with the agent's id. Workspace-owned processes are skipped
// because repose-workspace already reports thread state and turn transitions
// authoritatively (DECISIONS I-2584).
func (s *Server) onAgentHook(h hooks.AgentHook) {
	if s.relay != nil && s.relay.IsWorkspaceOwnedProc(h.Proc) {
		return
	}
	if !s.watcher.RecordAgentHook(sample.AgentHook{Agent: h.Agent, Kind: h.Kind, Proc: h.Proc, SessionID: h.SessionID, Inbox: h.Inbox,
		InWindow: h.InWindow}, s.now()) {
		return
	}
	s.relay.Observe("", h.Proc, h.Kind, h.Summary)
	switch h.Kind {
	case sample.KindCompleted, sample.KindNeedsInput, sample.KindError:
		s.agentEventOf(h.Agent, h.Agent, s.watcher.WireID(h.Proc), h.Kind, h.Summary)
	}
}

func (s *Server) emitReady() {
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_Ready{Ready: &guestdv1.Ready{BootId: s.bootID}}})
	s.log.Info("guest is ready", "event", "ready")
}

func (s *Server) isReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

// readyProbe waits until sshd is listening, then declares the guest ready. A
// Ready sent before sshd accepts connections would make the CLI try to attach
// to a guest that refuses it.
func (s *Server) readyProbe(ctx context.Context) {
	if s.cfg.SkipReadyProbe {
		s.markReady()
		return
	}
	t := time.NewTicker(ReadyPollInterval)
	defer t.Stop()
	for {
		if sshdListening(s.paths) {
			s.markReady()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) markReady() {
	s.mu.Lock()
	already := s.ready
	s.ready = true
	s.mu.Unlock()
	if !already {
		s.emitReady()
	}
}

// sshdListening looks for a listening socket on port 22 in /proc/net/tcp.
func sshdListening(p sysdep.Paths) bool {
	for _, name := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(p.Proc() + "/net/" + name)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				continue
			}
			// local_address is host:port in hex; state 0A is LISTEN.
			parts := strings.Split(fields[1], ":")
			if len(parts) != 2 || fields[3] != "0A" {
				continue
			}
			if port, err := strconv.ParseUint(parts[1], 16, 32); err == nil && port == 22 {
				return true
			}
		}
	}
	return false
}

func readBootID(p sysdep.Paths) string {
	b, err := os.ReadFile(p.BootID())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (s *Server) uptimeSeconds() uint64 {
	b, err := os.ReadFile(s.paths.Uptime())
	if err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if secs, err := strconv.ParseFloat(f[0], 64); err == nil {
				return uint64(secs)
			}
		}
	}
	return uint64(s.now().Sub(s.started).Seconds())
}

// emitTriggerRun sends a run's state up, as emitQuestion sends a
// question's (DECISIONS I-1256).
func (s *Server) emitTriggerRun(n *guestdv1.TriggerRun) {
	s.enqueue(&guestdv1.Notify{N: &guestdv1.Notify_TriggerRun{TriggerRun: n}})
}

// Triggers is the trigger runner (tests).
func (s *Server) Triggers() *trigger.Runner { return s.triggers }

// triggerAgents joins the two things a trigger's supervisor needs, each
// from the component that already knows it.
type triggerAgents struct {
	w *sample.Watcher
	q *questions.Store
}

func (a triggerAgents) WindowAgent(window string) (string, bool) { return a.w.WindowAgent(window) }
func (a triggerAgents) QuestionOpen(window string) bool          { return a.q.OpenInWindow(window) }

// CancelQuestions closes a run's open questions before its agent is
// stopped (DECISIONS I-1941): asker_gone, which is what the asker is
// about to be.
func (a triggerAgents) CancelQuestions(window string) {
	if window == "" {
		return
	}
	a.q.CloseWhere(func(q questions.Question) bool { return q.Window == window }, questions.ReasonAskerGone)
}

// triggerWorkspace adapts *relay.Relay to trigger.WorkspaceTriggers so
// interactive triggers spawn Workspace threads via the existing Unix bridge
// (DECISIONS I-2771).
type triggerWorkspace struct {
	r *relay.Relay
}

func (w triggerWorkspace) StartTrigger(ctx context.Context, req trigger.WorkspaceTriggerReq) (string, error) {
	resp, err := w.r.DispatchWorkspaceTrigger(ctx, relay.WorkspaceTriggerRequest{
		RunID:          req.RunID,
		TriggerName:    req.TriggerName,
		Kind:           req.Kind,
		Source:         req.Source,
		Agent:          req.Agent,
		Workdir:        req.Workdir,
		Prompt:         req.Prompt,
		PayloadPath:    req.PayloadPath,
		HeadersPath:    req.HeadersPath,
		PayloadPreview: req.PayloadPreview,
		ReplayOf:       req.ReplayOf,
		Env:            req.Env,
		TimeoutS:       req.TimeoutS,
	})
	if err != nil {
		if errors.Is(err, relay.ErrWorkspaceTriggerUnavailable) {
			return "", trigger.ErrWorkspaceUnavailable
		}
		return "", err
	}
	return resp.ThreadID, nil
}

func (w triggerWorkspace) CancelTrigger(ctx context.Context, runID, threadID string) error {
	return w.r.CancelWorkspaceTrigger(ctx, runID, threadID)
}

func (w triggerWorkspace) ThreadState(threadID string) (string, bool) {
	return w.r.WorkspaceThreadState(threadID)
}
