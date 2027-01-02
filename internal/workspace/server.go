package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/mcpreg"
)

// Config holds server configuration for cmd/repose-workspace or embedded tests.
type Config struct {
	Addr              string
	PreviewAddr       string
	PreviewOrigin     string
	SocketPath        string
	RelayBridgeSocket string
	RepoRoot          string
	HomeDir           string
	UIDir             string
	AttachmentDir     string
	PrefsPath         string
	TriggersPath      string
	ScriptsPath       string
	ThreadsDir        string
	// SecretsDir is the directory of named secret files scrubbed from tool
	// outputs and persisted threads (such as /run/repose/secrets in hosted mode).
	// Empty uses pattern-only scrubbing so tests never read the host VM's secrets.
	SecretsDir string
	// WakeSocket is the socket that starts this daemon when something connects.
	// A timer connects to it when a held thread goes on. Empty sets no timer.
	WakeSocket string
	// HoldBin is repose-hold, and HoldDir where its journals are. With both,
	// agents outlive this daemon. Empty for a daemon beside the machine's own.
	HoldBin string
	HoldDir string
	// AgentLoginTmuxSocket names the private tmux server for agent logins
	// (tmux -L). cmd/repose-workspace resolves it with
	// ResolveAgentLoginTmuxSocket; empty means a name derived from the
	// server's listener or, with none, from its mode, home and project root.
	AgentLoginTmuxSocket string
	// TerminalTmuxSocket names the tmux server of the Terminal panel (tmux -L).
	// Empty is the user's own server. IsolatedTerminalTmuxSocket names one for a
	// daemon beside the machine's own.
	TerminalTmuxSocket string
	// RepoRootPinned says RepoRoot came from a flag. An unpinned root that is
	// the home directory is asked for again later: guestd clones a new
	// machine's repository after the daemon may have started (I-1968).
	RepoRootPinned bool
	// NoGuestdRelay keeps the daemon off guestd's hooks socket: it registers no
	// Workspace threads with the agent relay and reads no relay view. A dev
	// daemon beside the production one sets it (--isolate-dir), since guestd
	// holds one Workspace registration per machine.
	NoGuestdRelay bool
	// GoalCommand is how an agent on this machine runs `repose-workspace goal`
	// against this daemon, as the lead's brief prints it. Empty means
	// "repose-workspace goal".
	GoalCommand string
	Demo        bool
	Mode        string // "local" | "hosted"
	Version     string
	Logger      *slog.Logger
	Voice       VoiceConfig
}

// Server serves the unified workspace REST, SSE, and WebSocket API.
type Server struct {
	cfg         Config
	homeDir     string
	httpPort    int
	previewPort int
	log         *slog.Logger

	broker      *EventBroker
	fleet       *FleetManager
	gov         *GovernanceManager
	scanner     *TranscriptScanner
	models      *ModelDiscovery
	runner      *ThreadRunner
	checkpoints *checkpointManager
	preview     *PreviewServer
	attachments *AttachmentStore
	capturer    *ScreenshotCapturer
	notifier    *WorkspaceNotifier
	idle        *IdleTracker
	attention   *attentionBook
	agentLogins *agentLoginManager
	voice       *voiceService

	gitCache      *Coalescer
	filesCache    *Coalescer
	portsCache    *Coalescer
	commandsCache *slashCommandsCache

	term        *termTmux
	termMu      sync.Mutex
	scripts     *scriptStore
	scriptRunMu sync.Mutex

	portsWatchMu   sync.Mutex
	lastPortsFP    string
	lastTermsFP    string
	portsTriggerCh chan struct{}

	// Browser CDP/VNC loopback ports (overridable in tests).
	cdpPort          int
	vncPort          int
	desktopStartFn   func(context.Context) (string, error)
	browserRunningFn func(context.Context) bool
	asideExecFn      func(context.Context, asideRunSpec) (asideExecResult, error)
	asideTimeout     time.Duration
	asideSem         chan struct{}
	// Suggest done (PR #188): tests swap the model call; one check at a time.
	suggestDoneExecFn  func(context.Context, asideRunSpec) (asideExecResult, error)
	suggestDoneTimeout time.Duration
	suggestDoneSem     chan struct{}
	browserMu          sync.Mutex
	activeBrowserTab   string

	mcpPathsOverride *mcpreg.Paths
	demoMCPMu        sync.Mutex
	demoMCPs         map[string]map[string]mcpreg.UserServerSpec

	// Agent relay socket & bounded in-memory send history (overridable in tests).
	hooksSocketPath   string
	relayBridge       *relayBridge
	relayDeliverFn    func(ctx context.Context, peer RelayPeerAgent, text string) (string, error)
	tmuxInspectFn     func(ctx context.Context, target string) (tmuxPaneInfo, error)
	relayHistoryMu    sync.Mutex
	relayHistory      map[string][]RelayMessage
	relayHistoryOrder []string

	// checkoutFn asks the machine for its project checkout (repose-checkout).
	checkoutFn      func(context.Context) string
	lastCheckoutAsk atomic.Int64 // UnixNano of the last ask

	uploads         atomic.Int32
	asides          atomic.Int32
	shells          atomic.Int32
	ptySessions     atomic.Int64
	browserSessions atomic.Int64
	draining        atomic.Bool

	mux *http.ServeMux
}

func NewServer(cfg Config) *Server {
	if cfg.HomeDir == "" {
		cfg.HomeDir, _ = os.UserHomeDir()
	}
	if cfg.RepoRoot == "" {
		cfg.RepoRoot = DetectLocalRepo("")
	}
	if cfg.Mode == "" {
		cfg.Mode = "local"
	}
	if cfg.PreviewAddr == "" && cfg.Mode != "hosted" {
		cfg.PreviewAddr = "127.0.0.1:4174"
	}
	if cfg.PreviewOrigin == "" && cfg.PreviewAddr != "" {
		cfg.PreviewOrigin = "http://" + cfg.PreviewAddr
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	broker := NewEventBroker()
	fleet := NewFleetManager(cfg.HomeDir, cfg.RepoRoot, cfg.Demo, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), cfg.Demo, broker)
	gov.ConfigureTriggersPersistence(cfg.TriggersPath)
	models := NewModelDiscovery(cfg.HomeDir)
	redactor := NewWorkspaceRedactor(cfg.SecretsDir)
	scanner := NewTranscriptScanner(cfg.HomeDir)
	scanner.SetModelDiscovery(models)
	scanner.SetRedactor(redactor)
	runner := NewThreadRunner(fleet, gov, scanner, broker, cfg.Demo)
	runner.SetRedactor(redactor)
	runner.log, runner.goalCommand = log, cfg.GoalCommand
	runner.takeHeldState(newHeldAgents(cfg.HoldBin, cfg.HoldDir, cfg.Version, log))
	runner.workspaceSocket, runner.workspaceAddr = strings.TrimSpace(cfg.SocketPath), strings.TrimSpace(cfg.Addr)
	if cfg.ThreadsDir != "" {
		runner.ConfigurePersistence(cfg.ThreadsDir)
	}
	attachments := NewAttachmentStore(cfg.AttachmentDir)
	attachments.SetReferencedIDsFunc(runner.ReferencedAttachmentIDs)
	capturer := NewScreenshotCapturer()
	notifier := NewWorkspaceNotifier(cfg.PrefsPath)

	s := &Server{
		cfg:             cfg,
		homeDir:         cfg.HomeDir,
		httpPort:        portFromAddr(cfg.Addr),
		previewPort:     portFromAddr(cfg.PreviewAddr),
		log:             log,
		broker:          broker,
		fleet:           fleet,
		gov:             gov,
		scanner:         scanner,
		models:          models,
		runner:          runner,
		checkpoints:     runner.checkpoints,
		attachments:     attachments,
		capturer:        capturer,
		notifier:        notifier,
		idle:            NewIdleTracker(),
		attention:       newAttentionBook(),
		voice:           newVoiceService(cfg.Voice),
		gitCache:        NewCoalescer(2 * time.Second),
		filesCache:      NewCoalescer(10 * time.Second),
		portsCache:      NewCoalescer(1 * time.Second),
		commandsCache:   newSlashCommandsCache(),
		portsTriggerCh:  make(chan struct{}, 1),
		term:            &termTmux{socket: strings.TrimSpace(cfg.TerminalTmuxSocket)},
		scripts:         &scriptStore{path: strings.TrimSpace(cfg.ScriptsPath)},
		asideSem:        make(chan struct{}, maxConcurrentAsideRequests),
		suggestDoneSem:  make(chan struct{}, maxConcurrentSuggestDoneRequests),
		cdpPort:         defaultCDPPort,
		vncPort:         defaultVNCPort,
		hooksSocketPath: defaultHooksSocketPath,
		relayHistory:    make(map[string][]RelayMessage),
		mux:             http.NewServeMux(),
	}
	// Demo servers and secondary/isolated daemons must never register threads
	// with guestd's real agent relay (DECISIONS I-2736).
	if cfg.NoGuestdRelay || cfg.Demo {
		s.hooksSocketPath = ""
	}
	if !testing.Testing() {
		// A test on a repose machine would adopt that machine's own checkout
		// as its project root. Tests that cover adoption set checkoutFn.
		s.checkoutFn = detectCheckout
	}
	s.preview = NewPreviewServer(cfg.PreviewOrigin, s.isExcludedPort)
	s.capturer.isExcludedPortFn = s.isExcludedPort
	s.gov.SetChannelsConfiguredFn(s.notifyChannelsConfigured)
	s.gov.SetPendingToolApprovalsFn(s.runner.PendingToolApprovals)
	for _, m := range s.fleet.List(nil, nil, nil) {
		if s.notifier.NotifyWhenAway(m.Slug) {
			s.gov.SetNotifyWhenAwayQuiet(m.Slug, true)
		}
	}
	s.runner.SetNotifyHooks(
		func(machine, threadID, _ string, dur time.Duration) {
			// A turn that ends inside a goal is not news: the goal has its own.
			if s.runner.inOpenGoal(machine, threadID) {
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _ = s.notifier.NotifyTurnDone(ctx, machine, threadID, dur)
			}()
		},
		func(machine, threadID, kind, _ string) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _ = s.notifier.NotifyApprovalNeeded(ctx, machine, threadID, kind)
			}()
		},
	)
	// A turn that ends leaves its review bench on the desk: the files its reply
	// links and the files it changed. The person's screen does not move.
	s.runner.SetTurnEndedHook(func(machine, threadID string, turn Turn) {
		go s.stageTurnFiles(machine, threadID, turn)
	})
	s.runner.SetTurnFailedHook(func(machine, threadID string) {
		if s.runner.inOpenGoal(machine, threadID) {
			return // the lead hears of it, and a goal that stands still is one alert
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = s.notifier.NotifyTurnFailed(ctx, machine, threadID)
		}()
	})
	s.runner.onGoalNews = func(machine, lead, news string) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = s.notifier.NotifyGoal(ctx, machine, lead, news == "finished")
		}()
	}
	s.runner.waitAtLimit = func(machine string) bool { return s.notifier.GetPreferences(machine).WaitAtLimit }
	s.runner.usageReserve = func(machine string) int { return s.notifier.GetPreferences(machine).UsageReserve }
	s.runner.prefsLookup = func(machine string) MachinePreferences { return s.notifier.GetPreferences(machine) }
	s.runner.onTurnLimited = func(machine string, hold UsageHold) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = s.notifier.NotifyUsageLimit(ctx, machine, hold)
		}()
	}
	if waker := newHoldWaker(cfg.HomeDir, cfg.WakeSocket); waker != nil {
		s.runner.wakeHolds = func(ctx context.Context, next time.Time) {
			if err := waker.wakeAt(ctx, next); err != nil {
				log.Warn("no timer for the held threads", "event", "hold_wake_failed", "err", err)
			}
		}
	}
	s.runner.SetCommandActivityHook(s.TriggerPortsScan)
	s.relayBridge = newRelayBridge(s, defaultWorkspaceRelaySocket(cfg))
	s.runner.SetRelayBridge(s.relayBridge)
	s.agentLogins = newAgentLoginManager(agentLoginConfig{
		log:        log,
		broker:     broker,
		machine:    fleet.LocalSlug(),
		home:       cfg.HomeDir,
		tmuxSocket: agentLoginTmuxSocketFor(cfg),
	})
	s.agentLogins.onLoggedIn = s.afterAgentLogin
	s.runner.agentLoggedOut = func(agent AgentKind) bool { return s.agentLogins.cachedLoginState(agent) == loginNotLoggedIn }
	s.runner.SetAgentLoginHook(s.noteAgentTurnLogin)
	s.models.SetOnUpdated(func(_ []AgentOption) {
		broker.Publish(WorkspaceEvent{Type: "agents.updated", Machine: fleet.LocalSlug()})
	})
	s.registerRoutes()
	return s
}

// agentLoginTmuxSocketFor names the server's private tmux server. A caller
// that knows which daemon it is passes Config.AgentLoginTmuxSocket
// (cmd/repose-workspace resolves it from its flags and its listener). For
// any other caller the name is derived from the server's listener, or, for a
// server embedded in another program with no listener of its own, from its
// mode, home directory and project root: the same at every start, and never
// "repose-agent-login", which only the daemon on the machine's own socket
// may hold.
func agentLoginTmuxSocketFor(cfg Config) string {
	if name := strings.TrimSpace(cfg.AgentLoginTmuxSocket); name != "" {
		return name
	}
	identity := AgentLoginListenerIdentity(cfg.SocketPath, cfg.Addr, "")
	if identity == "" {
		identity = "embedded:" + cfg.Mode + ":" + filepath.Clean(cfg.HomeDir) + ":" + filepath.Clean(cfg.RepoRoot)
	}
	name, _ := ResolveAgentLoginTmuxSocket(AgentLoginSocketSource{Listener: identity})
	return name
}

// repoRootPath returns the project root. It can change once: see
// adoptCheckout.
func (s *Server) repoRootPath() string {
	return s.fleet.LocalRepo()
}

// checkoutAskEvery spaces out the asks a busy thread list would make.
const checkoutAskEvery = 5 * time.Second

// adoptCheckout re-detects the project root while it is still the home
// directory. The daemon is socket-activated, so it can start before guestd
// has cloned a new machine's repository (guestd waits 15 seconds and retries
// for up to 3 minutes); without this, threads would run in $HOME until the
// daemon exits. It asks repose-checkout at thread creation (at most every 5
// seconds) and on POST /refresh, and adopts a checkout that has appeared. A
// root that is a real checkout, or one pinned by --repo, never changes.
func (s *Server) adoptCheckout(ctx context.Context, force bool) bool {
	if s.cfg.RepoRootPinned || s.checkoutFn == nil || s.homeDir == "" {
		return false
	}
	cur := s.repoRootPath()
	if filepath.Clean(cur) != filepath.Clean(s.homeDir) {
		return false
	}
	now := time.Now().UnixNano()
	last := s.lastCheckoutAsk.Load()
	if !force && now-last < int64(checkoutAskEvery) {
		return false
	}
	if !s.lastCheckoutAsk.CompareAndSwap(last, now) {
		return false
	}
	found := s.checkoutFn(ctx)
	if found == "" || filepath.Clean(found) == filepath.Clean(s.homeDir) {
		return false
	}
	if !s.fleet.AdoptLocalRepo(cur, found) {
		return false
	}
	s.gitCache.Forget("")
	s.filesCache.Forget("")
	s.commandsCache.Forget()
	if s.runner != nil && s.runner.worktreesCache != nil {
		s.runner.worktreesCache.Forget("")
	}
	// The path is a tenant's: the log line says only that it happened.
	s.log.Info("project root adopted", "event", "project_root_adopted")
	s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: s.fleet.LocalSlug()})
	return true
}

func (s *Server) PreviewHandler() http.Handler {
	return s.idle.Wrap(s.preview)
}

func (s *Server) Handler() http.Handler {
	return s.idle.Wrap(s.logMiddleware(s.gzipMiddleware(s.mux)))
}

func (s *Server) Close() {
	s.agentLogins.Close()
	if s.relayBridge != nil {
		s.relayBridge.Close()
	}
	s.runner.Close()
	s.broker.Close()
}

// SetDraining marks whether the server is draining for a zero-restart hot-swap.
func (s *Server) SetDraining(v bool) {
	if s == nil {
		return
	}
	s.draining.Store(v)
}

// IsDraining reports whether the server has started draining for a hot-swap.
func (s *Server) IsDraining() bool {
	if s == nil {
		return false
	}
	return s.draining.Load()
}

// PTYSessions returns the count of active PTY WebSocket sessions.
func (s *Server) PTYSessions() int64 {
	if s == nil {
		return 0
	}
	return s.ptySessions.Load()
}

// BrowserSessions returns the count of active browser VNC WebSocket sessions.
func (s *Server) BrowserSessions() int64 {
	if s == nil {
		return 0
	}
	return s.browserSessions.Load()
}

// ActiveInteractiveSessions returns the total count of active PTY and browser
// WebSocket sessions.
func (s *Server) ActiveInteractiveSessions() int64 {
	return s.PTYSessions() + s.BrowserSessions()
}

// ActiveTurnCount returns the number of active agent turns.
func (s *Server) ActiveTurnCount() int {
	if s == nil || s.runner == nil {
		return 0
	}
	return s.runner.ActiveTurnCount()
}

// NotifyRestarting publishes a daemon.restarting event to connected SSE clients
// and closes the broker so idle SSE streams return immediately.
func (s *Server) NotifyRestarting() {
	if s == nil || s.broker == nil {
		return
	}
	s.broker.Publish(WorkspaceEvent{Type: "daemon.restarting"})
	s.broker.Close()
}

// TriggerPortsScan requests an immediate non-blocking port rescan when at least
// one SSE client is connected.
func (s *Server) TriggerPortsScan() {
	if s == nil || s.portsTriggerCh == nil {
		return
	}
	select {
	case s.portsTriggerCh <- struct{}{}:
	default:
	}
}

func (s *Server) publishIfPortsChanged(ports []ListeningPort) bool {
	if s == nil || s.broker == nil || s.broker.ClientCount() == 0 {
		return false
	}
	norm := normalizePorts(ports)
	fp := portsFingerprint(norm)

	s.portsWatchMu.Lock()
	changed := fp != s.lastPortsFP
	s.lastPortsFP = fp
	s.portsWatchMu.Unlock()

	if changed {
		s.broker.Publish(WorkspaceEvent{
			Type:    "ports.updated",
			Machine: s.fleet.LocalSlug(),
			Payload: map[string]any{"ports": norm},
		})
	}
	return changed
}

func (s *Server) pollAndPublishPorts(ctx context.Context) {
	if s == nil || s.broker == nil || s.broker.ClientCount() == 0 {
		return
	}
	panes := s.listPanes(ctx)
	ports := normalizePorts(s.scanPortsOf(ctx, panes))
	if s.publishIfPortsChanged(ports) {
		s.portsCache.Forget(s.fleet.LocalSlug())
	}
	s.publishIfTerminalsChanged(terminalWindows(windowsOfPanes(panes)))
}

func (s *Server) publishIfTerminalsChanged(list []TerminalWindow) {
	fp := terminalsFingerprint(list)
	s.portsWatchMu.Lock()
	changed := fp != s.lastTermsFP
	s.lastTermsFP = fp
	s.portsWatchMu.Unlock()
	if changed {
		s.broker.Publish(WorkspaceEvent{
			Type:    "terminals.updated",
			Machine: s.fleet.LocalSlug(),
			Payload: map[string]any{"windows": normalizeTerminals(list)},
		})
	}
}

func (s *Server) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	// Schedule a prompt scan shortly after subscribing so a client that connects
	// right as a server starts or after zero-client idle catches up immediately.
	go func() {
		select {
		case <-time.After(120 * time.Millisecond):
			s.TriggerPortsScan()
		case <-r.Context().Done():
		}
	}()
	s.broker.ServeHTTP(w, r)
}

// StartWatchers runs lightweight background watchers for TTL expiry and local
// state changes, emitting SSE events only when state actually changes.
func (s *Server) StartWatchers(ctx context.Context) {
	// Pre-warm live CLI model discovery asynchronously so the first /agents
	// request returns from cache in <1ms. Beside agents that run on, six CLIs
	// at once take the processor and the memory that they need: the list the
	// last daemon saved does until a page asks.
	go func() {
		if !s.runner.held.hasAgents() || !s.models.saved() {
			s.models.Warm(ctx)
		}
	}()
	if s.runner.store != nil {
		go func() {
			// Once a page that woke the daemon has what it came for.
			if sleepCtx(ctx, lightFilesDelay) {
				s.runner.makeLightFiles(ctx, s.runner.store)
			}
		}()
		go func() {
			if err := endOldOpenCodeTurns(ctx, s.homeDir, s.runner.store.openCodeSessionIDs()); err != nil {
				// sqlite3's exit status or why it did not start; what it
				// printed is not in err.
				s.log.Warn("old opencode turns not ended", "event", "opencode_old_turns_fail", "err", err)
			}
		}()
	}
	if s.relayBridge != nil {
		s.relayBridge.Start(ctx)
	}
	s.runner.openOutside(ctx)
	go s.runner.ResumeQueuesAfterRestart(ctx)
	go s.runner.watchHolds(ctx)
	go s.runner.startTool.find()
	go func() {
		// The relay's first sync gives the lead its tools back.
		select {
		case <-ctx.Done():
		case <-time.After(goalRestartDelay):
			s.runner.continueCutGoals(ctx)
		}
	}()

	go func() {
		sweepAttachments := func() {
			var refs map[string]struct{}
			if s.runner != nil {
				refs = s.runner.ReferencedAttachmentIDs()
			}
			_, _ = s.attachments.Sweep(refs, attachmentSweepAge, maxAttachmentDirBytes)
		}

		// Run bounded retention GC on startup and hourly thereafter.
		sweepAttachments()

		grantTick := time.NewTicker(5 * time.Second)
		portsTick := time.NewTicker(1500 * time.Millisecond)
		gitTick := time.NewTicker(4 * time.Second)
		attachSweepTick := time.NewTicker(1 * time.Hour)
		defer grantTick.Stop()
		defer portsTick.Stop()
		defer gitTick.Stop()
		defer attachSweepTick.Stop()

		lastGitFP := ""

		for {
			select {
			case <-ctx.Done():
				return
			case <-attachSweepTick.C:
				sweepAttachments()
				ReapOrphanViews(s.term.socket, time.Minute)
			case now := <-grantTick.C:
				s.gov.ExpireGrants(now.UTC())
			case <-s.portsTriggerCh:
				if s.broker.ClientCount() == 0 {
					continue
				}
				// Brief coalesce window so back-to-back shell tool completions run one scan.
				select {
				case <-time.After(150 * time.Millisecond):
				case <-ctx.Done():
					return
				}
				// Drain any extra trigger queued during the coalesce window.
				select {
				case <-s.portsTriggerCh:
				default:
				}
				s.pollAndPublishPorts(ctx)
			case <-portsTick.C:
				s.pollAndPublishPorts(ctx)
			case <-gitTick.C:
				if s.broker.ClientCount() == 0 {
					continue
				}
				fp := quickGitFingerprint(ctx, s.repoRootPath())
				if lastGitFP != "" && fp != lastGitFP {
					s.gitCache.Forget(s.fleet.LocalSlug())
					s.broker.Publish(WorkspaceEvent{
						Type:    "git.updated",
						Machine: s.fleet.LocalSlug(),
					})
				}
				lastGitFP = fp
			}
		}
	}()
}

// ListenUnixSocket creates a mode-0600 Unix domain socket listener.
func ListenUnixSocket(socketPath string) (net.Listener, error) {
	if socketPath == "" {
		return nil, errors.New("socket path required")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(socketPath); err == nil {
		if st.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(socketPath)
		} else {
			return nil, fmt.Errorf("socket path %s exists and is not a socket", socketPath)
		}
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, err
	}
	return ln, nil
}

func (s *Server) registerRoutes() {
	// Health, SSE & Fleet
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("POST /api/v1/internal/agent-reloaded", s.handleInternalAgentReloaded)
	s.mux.HandleFunc("GET /api/v1/events/stream", s.handleEventsStream)
	s.mux.HandleFunc("GET /api/v1/fleet", s.handleFleet)
	s.mux.HandleFunc("POST /api/v1/refresh", s.handleRefresh)
	s.mux.HandleFunc("POST /api/v1/machines", s.handleCreateMachine)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/lifecycle", s.handleLifecycle)

	// Threads & Composer
	s.mux.HandleFunc("GET /api/v1/threads", s.handleListThreads)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/search", s.handleSearchThreads)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/digests", s.handleThreadDigests)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/find", s.handleFindThreads)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/batch", s.handleBatchThreads)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/suggest-done", s.handleSuggestDoneThreads)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads", s.handleCreateThread)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}", s.handleGetThread)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}/turns", s.handleGetThreadTurns)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}/steps", s.handleGetThreadSteps)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}/find", s.handleFindThreadSteps)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/fork", s.handleForkThread)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/messages", s.handleSendMessage)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/turns/{idx}/rerun", s.handleRerunTurn)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/continue", s.handleContinueThread)
	s.registerGoalRoutes()
	s.mux.HandleFunc("GET /api/v1/machines/{m}/usage", s.handleUsage)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/usage/refresh", s.handleUsage)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}/checkpoints", s.handleListCheckpoints)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}/checkpoints/{ordinal}/diff", s.handleCheckpointDiff)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/rewind", s.handleRewindThread)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/threads/{id}/queue/{qid}", s.handleDeleteQueued)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/cancel", s.handleCancelTurn)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/compact", s.handleCompactThread)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/shell", s.handleRunThreadShell)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/aside", s.handleThreadAside)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/aside", s.handleMachineAside)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/regenerate-title", s.handleRegenerateThreadTitle)
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/threads/{id}", s.handleUpdateThread)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/settle-subagents", s.handleSettleSubagents)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/threads/{id}", s.handleDeleteThread)
	s.mux.HandleFunc("PUT /api/v1/machines/{m}/attention", s.handleAttention)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/threads/{id}/desk", s.handleGetDesk)
	s.mux.HandleFunc("PUT /api/v1/machines/{m}/threads/{id}/desk", s.handlePutDesk)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/threads/{id}/desk/items", s.handleAddDeskItem)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/threads/{id}/desk/items", s.handleRemoveDeskItems)
	s.mux.HandleFunc("PUT /api/v1/machines/{m}/threads/{id}/handoff", s.handlePutHandoff)

	// Attachments
	s.mux.HandleFunc("POST /api/v1/machines/{m}/attachments", s.handleUploadAttachment)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/attachments/{id}", s.handleGetAttachment)

	// Agents, Commands & Files
	s.mux.HandleFunc("GET /api/v1/machines/{m}/agents", s.handleAgents)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/agents/relay", s.handleAgentRelay)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/agents/relay/send", s.handleAgentRelaySend)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/commands", s.handleCommands)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/files", s.handleSearchFiles)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/fs", s.handleFS)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/fs/raw", s.handleFSRaw)

	// Git & Diffs
	s.mux.HandleFunc("GET /api/v1/machines/{m}/git", s.handleGitState)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/git/diff", s.handleGitDiff)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/git/stage", s.handleGitStage)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/git/commit", s.handleGitCommit)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/git/branches", s.handleGitBranches)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/git/worktrees", s.handleCreateWorktree)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/git/checkout", s.handleCheckoutBranch)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/git/ship", s.handleGitShip)

	// Ports, Preview & Browser
	s.mux.HandleFunc("GET /api/v1/machines/{m}/ports", s.handlePorts)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/ports/{port}/stop", s.handleStopPort)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/preview/mint", s.handlePreviewMint)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/preview/screenshot", s.handlePreviewScreenshot)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/browser/status", s.handleBrowserStatus)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/browser/tabs", s.handleBrowserTabs)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/browser/tabs", s.handleBrowserTabsMutate)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/browser/screenshot", s.handleBrowserScreenshot)

	// Terminals
	s.mux.HandleFunc("GET /api/v1/machines/{m}/terminals", s.handleListTerminals)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/terminals", s.handleCreateTerminal)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/terminals/{wid}", s.handleDeleteTerminal)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/scripts", s.handleListScripts)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/scripts", s.handleSaveScript)
	s.mux.HandleFunc("PUT /api/v1/machines/{m}/scripts/{sid}", s.handleSaveScript)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/scripts/{sid}", s.handleDeleteScript)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/scripts/{sid}/run", s.handleRunScript)

	// Governance, Approvals, Grants, MCPs, Triggers, Preferences & Snapshots
	s.mux.HandleFunc("GET /api/v1/machines/{m}/governance", s.handleGovernance)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/mcps", s.handleListMCPs)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/mcps", s.handleUpsertMCP)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/mcps/{name}", s.handleDeleteMCP)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/approvals/{aid}", s.handleDecideApproval)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/grants", s.handleGrantConnector)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/grants/{gid}", s.handleRevokeGrant)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/triggers", s.handleCreateTrigger)
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/triggers/{tid}", s.handleUpdateTrigger)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/triggers/{tid}", s.handleDeleteTrigger)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/triggers/{tid}/fire", s.handleFireTrigger)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/triggers/{tid}/run", s.handleFireTrigger)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/preferences", s.handleGetPreferences)
	s.mux.HandleFunc("PATCH /api/v1/machines/{m}/preferences", s.handleUpdatePreferences)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/snapshots", s.handleCreateSnapshot)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/snapshots/{sid}/restore", s.handleRestoreSnapshot)
	s.mux.HandleFunc("DELETE /api/v1/machines/{m}/snapshots/{sid}", s.handleDeleteSnapshot)

	// Agent logins
	s.registerAgentLoginRoutes()

	// Local / Host GPU Voice Dictation (prototype)
	s.mux.HandleFunc("GET /api/v1/voice/status", s.handleVoiceStatus)
	s.mux.HandleFunc("POST /api/v1/voice/warm", s.handleVoiceWarm)
	s.mux.HandleFunc("POST /api/v1/voice/transcribe", s.handleVoiceTranscribe)
	s.mux.HandleFunc("GET /api/v1/machines/{m}/voice/status", s.handleVoiceStatus)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/voice/warm", s.handleVoiceWarm)
	s.mux.HandleFunc("POST /api/v1/machines/{m}/voice/transcribe", s.handleVoiceTranscribe)

	// WebSockets
	s.mux.HandleFunc("GET /ws/v1/pty", s.HandlePTYWS)
	s.mux.HandleFunc("GET /ws/v1/browser", s.HandleBrowserWS)

	// Optional static UI bundle (--ui-dir)
	if s.cfg.UIDir != "" {
		s.mux.Handle("/", spaHandler(s.cfg.UIDir))
	}
}

// ---------- HTTP Handlers ----------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !s.IsDraining() && s.relayBridge != nil {
		s.relayBridge.TriggerRepairIfUnhealthy()
		if r.URL.Query().Get("relay_sync") != "" {
			// guestd met an agent of a thread it does not know (I-2736).
			s.relayBridge.TriggerSync()
		}
	}
	previewOrigin := ""
	if s.cfg.PreviewOrigin != "" {
		previewOrigin = s.preview.Origin()
	}
	ver := s.cfg.Version
	if ver == "" {
		ver = "dev"
	}
	activeTurns := 0
	agyActive := false
	if s.runner != nil {
		activeTurns = s.runner.ActiveTurnCount()
		agyActive = s.runner.AgyACPActive()
	}
	sseClients := 0
	if s.broker != nil {
		sseClients = s.broker.ClientCount()
	}
	liveLogins := s.agentLogins.LiveAttempts()
	blocked, wait := s.handoverBlocked()
	writeJSON(w, http.StatusOK, HealthResponse{
		Handover:            s.runner != nil && s.runner.held != nil,
		HandoverBlockedBy:   blocked,
		HandoverWaitS:       wait,
		Features:            daemonFeatures,
		OK:                  true,
		Mode:                s.cfg.Mode,
		Version:             ver,
		LocalMachine:        s.fleet.LocalSlug(),
		PreviewOrigin:       previewOrigin,
		ActiveTurns:         activeTurns,
		AgyACPActive:        agyActive,
		SSEClients:          sseClients,
		PTYSessions:         s.ptySessions.Load() + int64(liveLogins),
		AgentLogins:         liveLogins,
		BrowserSessions:     s.browserSessions.Load(),
		Draining:            s.draining.Load(),
		SupportsDrainSignal: true,
	})
}

func (s *Server) buildFleetResponse(ctx context.Context, localPorts []ListeningPort, threads []ThreadSummary) FleetResponse {
	portCounts := map[string]int{s.fleet.LocalSlug(): len(localPorts)}
	approvalCounts := s.gov.PendingApprovalCounts()
	pendingApprovals := s.gov.AllPendingApprovals()
	toolApprovals := s.runner.PendingToolApprovals("")

	activeByMachine := make(map[string]int)
	activeCount := 0

	// Deduplicate needs_you count across all machines using pending approvals (governance + runner tool_exec) + BucketNeedsYou threads.
	seenApprovals := make(map[string]bool, len(pendingApprovals)+len(toolApprovals))
	threadsWithApproval := make(map[string]bool, len(pendingApprovals)+len(toolApprovals))
	for _, a := range pendingApprovals {
		seenApprovals[a.Machine+"\x00"+a.ID] = true
		if a.ThreadID != "" {
			threadsWithApproval[a.Machine+"\x00"+a.ThreadID] = true
		}
	}
	for _, a := range toolApprovals {
		ak := a.Machine + "\x00" + a.ID
		if !seenApprovals[ak] {
			seenApprovals[ak] = true
			approvalCounts[a.Machine]++
		}
		if a.ThreadID != "" {
			threadsWithApproval[a.Machine+"\x00"+a.ThreadID] = true
		}
	}
	seenNeedsYouThreads := make(map[string]bool)
	for _, t := range threads {
		if t.Settled {
			continue
		}
		switch t.Bucket {
		case BucketNeedsYou:
			tk := t.Machine + "\x00" + t.ID
			if !threadsWithApproval[tk] {
				seenNeedsYouThreads[tk] = true
			}
		case BucketActive:
			activeCount++
			activeByMachine[t.Machine]++
		}
	}
	needsYou := len(seenApprovals) + len(seenNeedsYouThreads)

	machines := s.fleet.List(portCounts, approvalCounts, activeByMachine)
	for i := range machines {
		machines[i].NotifyWhenAway = s.notifier.NotifyWhenAway(machines[i].Slug)
	}
	return normalizeFleet(FleetResponse{
		Machines:      machines,
		NeedsYouCount: needsYou,
		ActiveCount:   activeCount,
	})
}

func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	localPorts := s.ListPorts(r.Context(), s.fleet.LocalSlug())
	threads := s.runner.ListThreads(r.Context(), "", "")
	writeJSON(w, http.StatusOK, s.buildFleetResponse(r.Context(), localPorts, threads))
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.adoptCheckout(ctx, true)
	s.gitCache.Forget("")
	s.filesCache.Forget("")
	s.portsCache.Forget("")
	s.commandsCache.Forget()
	s.scanner.Invalidate()
	s.models.Invalidate()
	s.gov.RefreshLocal(ctx)

	localSlug := s.fleet.LocalSlug()
	localPorts := normalizePorts(s.ListPorts(ctx, localSlug))
	threads := normalizeThreadSummaries(s.runner.ListThreads(ctx, "", ""))
	fleetResp := s.buildFleetResponse(ctx, localPorts, threads)

	s.broker.Publish(WorkspaceEvent{
		Type:    "fleet.updated",
		Payload: fleetResp,
	})
	s.broker.Publish(WorkspaceEvent{
		Type:    "ports.updated",
		Machine: localSlug,
		Payload: map[string]any{"ports": localPorts},
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"machines": fleetResp.Machines,
		"threads":  threads,
	})
}

func (s *Server) handleCreateMachine(w http.ResponseWriter, r *http.Request) {
	var req CreateMachineRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	machine, err := s.fleet.CreateMachine(req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errMachineExists) {
			status = http.StatusConflict
		}
		writeJSONError(w, status, err.Error())
		return
	}
	s.gov.EnsureMachine(machine.Slug)
	writeJSON(w, http.StatusCreated, map[string]any{"machine": machine})
}

func (s *Server) handleLifecycle(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req LifecycleRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	machine, err := s.fleet.RunLifecycle(m, req.Action, req.KeepAwake)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"machine": machine})
}

func (s *Server) handleListThreads(w http.ResponseWriter, r *http.Request) {
	machineFilter := r.URL.Query().Get("machine")
	statusFilter := r.URL.Query().Get("status")
	threads := s.runner.ListThreads(r.Context(), machineFilter, statusFilter)
	writeJSON(w, http.StatusOK, map[string]any{"threads": normalizeThreadSummaries(threads)})
}

func parseSearchBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Server) handleSearchThreads(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	q := r.URL.Query()
	limit := 0
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
			limit = n
		}
	}
	opts := ThreadSearchOptions{
		Scope:         NormalizeSearchScope(q.Get("scope")),
		CaseSensitive: parseSearchBool(q.Get("case")),
		WholeWord:     parseSearchBool(q.Get("word")),
		Regex:         parseSearchBool(q.Get("regex")),
		Limit:         limit,
		NoSnippets:    strings.TrimSpace(q.Get("snippets")) == "0",
	}
	res, err := s.runner.SearchThreads(r.Context(), m, q.Get("q"), opts)
	if err != nil {
		if errors.Is(err, ErrInvalidSearchQuery) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, context.Canceled) {
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "thread search failed")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleThreadDigests(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	digests, err := s.runner.ListThreadDigests(r.Context(), m)
	if err != nil {
		return // the client is gone
	}
	writeJSON(w, http.StatusOK, ThreadDigestsResponse{Digests: digests})
}

func (s *Server) handleFindThreads(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req FindThreadsRequest
	if err := decodeJSON(w, r, &req, maxFindRequestBytes); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		writeJSONError(w, http.StatusBadRequest, "say which thread to find")
		return
	}
	res, err := s.runner.FindThreads(r.Context(), m, req)
	if err != nil {
		return // the client is gone
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req CreateThreadRequest
	if err := decodeJSON(w, r, &req, 256<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if s.fleet.IsLocal(m) {
		// A new machine's repository may have been cloned since the daemon
		// started: the first thread after it works in the checkout.
		s.adoptCheckout(r.Context(), false)
	}
	if len(req.Attachments) > 0 {
		hydrated, err := s.hydrateAttachments(m, req.Attachments)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		req.Attachments = hydrated
	}
	s.applyMachineDefaultModel(r.Context(), m, &req.Agent, &req.Model, &req.Effort)
	thread, err := s.runner.CreateThread(r.Context(), m, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.keepWord(m, thread.ID)
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

// applyMachineDefaultModel fills omitted agent/model/effort fields from saved
// machine preferences (including per-agent AgentDefaults) validated against
// the live model catalog so switching agents never drops a harness's chosen
// default or pins a removed model (DECISIONS I-2813).
func (s *Server) applyMachineDefaultModel(ctx context.Context, machine string, agent *AgentKind, model *string, effort *EffortLevel) {
	if s == nil || s.notifier == nil || agent == nil || model == nil || effort == nil {
		return
	}
	prefs := s.notifier.GetPreferences(machine)
	if *agent == "" && prefs.DefaultAgent != "" {
		*agent = prefs.DefaultAgent
	}
	targetAgent := *agent
	if targetAgent == "" {
		targetAgent = AgentClaude
	}
	if strings.TrimSpace(*model) != "" {
		if *effort == "" {
			if prefModel, prefEff, ok := prefs.DefaultForAgent(targetAgent); ok && prefEff != "" && prefModel == strings.TrimSpace(*model) {
				*effort = prefEff
			}
		}
		return
	}
	var snap []AgentOption
	if s.models != nil {
		snap = s.models.AgentsForResolve(ctx, targetAgent)
	}
	if prefModel, prefEff, ok := resolveEffectiveDefaultForAgent(snap, prefs, targetAgent, *effort); ok && prefModel != "" {
		*model = prefModel
		if *effort == "" && prefEff != "" {
			*effort = prefEff
		}
	}
}

func (s *Server) handleGetThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if r.URL.Query().Get("view") == "light" {
		s.writeLightThread(w, r, m, id)
		return
	}
	thread, err := s.runner.GetThread(r.Context(), m, id)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": thread})
}

func (s *Server) handleForkThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req ForkThreadRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	thread, err := s.runner.ForkThread(r.Context(), m, id, req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errThreadNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

// keepWord puts what a request changed on disk before its answer goes out, so a
// daemon that dies a moment later has lost nothing that the person was told is
// done. The agent does not wait for it.
func (s *Server) keepWord(machine, threadID string) {
	switch {
	case !s.Holding():
	case threadID == "":
		s.runner.FlushPersistence()
	default:
		s.runner.flushThread(machine, threadID)
	}
}

func (s *Server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req SendMessageRequest
	if err := decodeJSON(w, r, &req, 256<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	req.PeerOrigin = nil // Never accept peer provenance from HTTP/browser callers (I-2340).
	if len(req.Attachments) > 0 {
		hydrated, err := s.hydrateAttachments(m, req.Attachments)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		req.Attachments = hydrated
	}
	if r.URL.Query().Get("view") == "delta" {
		compact, err := s.runner.SendMessageCompact(r.Context(), m, id, req)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.keepWord(m, id)
		writeJSON(w, http.StatusOK, compact)
		return
	}
	thread, err := s.runner.SendMessage(r.Context(), m, id, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.keepWord(m, id)
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

func (s *Server) handleRerunTurn(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	idx, err := strconv.Atoi(r.PathValue("idx"))
	if err != nil || idx < 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid turn index")
		return
	}
	var req RerunTurnRequest
	if err := decodeJSON(w, r, &req, 256<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if len(req.Attachments) > 0 {
		hydrated, err := s.hydrateAttachments(m, req.Attachments)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		req.Attachments = hydrated
	}
	detail, err := s.runner.RerunTurn(r.Context(), m, id, idx, req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errThreadNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(*detail)})
}

const maxAttachmentsPerMessage = 8

// hydrateAttachments resolves every client-supplied AttachmentRef strictly through
// the server-side AttachmentStore so client-supplied filesystem paths are never trusted.
func (s *Server) hydrateAttachments(machine string, refs []AttachmentRef) ([]AttachmentRef, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if len(refs) > maxAttachmentsPerMessage {
		return nil, fmt.Errorf("attach up to %d files per message", maxAttachmentsPerMessage)
	}
	out := make([]AttachmentRef, 0, len(refs))
	for _, ref := range refs {
		id := strings.TrimSpace(ref.ID)
		if id == "" {
			return nil, errors.New("attachment id is required")
		}
		verified, err := s.attachments.Resolve(machine, id)
		if err != nil {
			return nil, errors.New("attachment not found or expired")
		}
		out = append(out, verified)
	}
	return out, nil
}

func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	s.uploads.Add(1)
	defer s.uploads.Add(-1)
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}

	// Enforce 50 MiB file cap plus small multipart framing headroom.
	r.Body = http.MaxBytesReader(w, r.Body, maxAttachmentBytes+(2<<20))

	mr, err := r.MultipartReader()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "attachment_too_large", ErrAttachmentTooLarge.Error())
			return
		}
		writeJSONError(w, http.StatusBadRequest, "multipart/form-data required")
		return
	}

	for {
		part, perr := mr.NextPart()
		if errors.Is(perr, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "file field is required")
			return
		}
		if perr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(perr, &maxErr) {
				writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "attachment_too_large", ErrAttachmentTooLarge.Error())
				return
			}
			writeJSONError(w, http.StatusBadRequest, "invalid multipart upload")
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}

		// Inspect raw Content-Disposition filename before mime/multipart strips path segments.
		rawName := rawMultipartFilename(part.Header.Get("Content-Disposition"), part.FileName())
		stored, serr := s.attachments.Save(m, rawName, part)
		_ = part.Close()
		if serr != nil {
			var maxErr *http.MaxBytesError
			switch {
			case errors.As(serr, &maxErr) || errors.Is(serr, ErrAttachmentTooLarge):
				writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "attachment_too_large", ErrAttachmentTooLarge.Error())
			case errors.Is(serr, ErrAttachmentStorageFull):
				writeJSONErrorWithCode(w, http.StatusInsufficientStorage, "attachment_storage_full", ErrAttachmentStorageFull.Error())
			case errors.Is(serr, ErrAttachmentBlocked):
				msg := strings.TrimPrefix(serr.Error(), ErrAttachmentBlocked.Error()+": ")
				writeJSONErrorWithCode(w, http.StatusBadRequest, "attachment_blocked", msg)
			default:
				writeJSONError(w, http.StatusInternalServerError, "could not store attachment")
			}
			return
		}

		writeJSON(w, http.StatusCreated, map[string]any{
			"attachment": normalizeAttachmentRef(stored.ToAttachmentRef()),
		})
		return
	}
}

func (s *Server) handleGetAttachment(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if err := s.attachments.ServeAttachment(w, r, m, id); err != nil {
		writeJSONError(w, http.StatusNotFound, "attachment not found")
	}
}

func rawMultipartFilename(contentDisposition, fallback string) string {
	if contentDisposition != "" {
		if _, params, err := mime.ParseMediaType(contentDisposition); err == nil {
			if raw, ok := params["filename"]; ok && raw != "" {
				return raw
			}
		}
	}
	return fallback
}

func (s *Server) handleDeleteQueued(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	qid := r.PathValue("qid")
	if !isSafeSlug(m) || !isSafeThreadID(id) || qid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid queue target")
		return
	}
	if r.URL.Query().Get("view") == "delta" {
		compact, err := s.runner.DeleteQueuedCompact(r.Context(), m, id, qid)
		if err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, compact)
		return
	}
	thread, err := s.runner.DeleteQueued(r.Context(), m, id, qid)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

func (s *Server) handleCancelTurn(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	leads := s.runner.leadRunning(m, id)
	if r.URL.Query().Get("view") == "delta" {
		compact, err := s.runner.CancelTurnCompact(r.Context(), m, id)
		if err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		if leads {
			s.runner.StopGoalLead(m, id)
			s.keepWord(m, "") // its workers stop too
		} else {
			s.keepWord(m, id)
		}
		writeJSON(w, http.StatusOK, compact)
		return
	}
	thread, err := s.runner.CancelTurn(r.Context(), m, id)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if leads {
		s.runner.StopGoalLead(m, id)
		s.keepWord(m, "")
	} else {
		s.keepWord(m, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

func (s *Server) handleCompactThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req CompactThreadRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req, 8192); err != nil {
			writeDecodeJSONError(w, err)
			return
		}
	}
	if r.URL.Query().Get("view") == "delta" {
		compact, err := s.runner.CompactThreadCompact(r.Context(), m, id, req.Instructions)
		if err != nil {
			writeCompactError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, compact)
		return
	}
	thread, err := s.runner.CompactThread(r.Context(), m, id, req.Instructions)
	if err != nil {
		writeCompactError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

func writeCompactError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errThreadNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errCompactUnsupported):
		writeJSONErrorWithCode(w, http.StatusConflict, "compact_unsupported", err.Error())
	case errors.Is(err, errRewindInProgress):
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		writeJSONError(w, http.StatusBadRequest, err.Error())
	}
}

func (s *Server) handleRunThreadShell(w http.ResponseWriter, r *http.Request) {
	s.shells.Add(1)
	defer s.shells.Add(-1)
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req RunShellRequest
	if err := decodeJSON(w, r, &req, 16384); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if r.URL.Query().Get("view") == "delta" {
		compact, err := s.runner.RunThreadShellCompact(r.Context(), m, id, req.Command)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errThreadNotFound) {
				status = http.StatusNotFound
			} else if errors.Is(err, errShellRunning) {
				status = http.StatusConflict
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, compact)
		return
	}
	thread, err := s.runner.RunThreadShell(r.Context(), m, id, req.Command)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errThreadNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, errShellRunning) {
			status = http.StatusConflict
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": normalizeThreadDetail(thread)})
}

func (s *Server) handleRegenerateThreadTitle(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	sum, err := s.runner.RegenerateThreadTitle(r.Context(), m, id)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, errThreadNotFound):
			status = http.StatusNotFound
		case errors.Is(err, errThreadNoMessages):
			status = http.StatusBadRequest
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			status = http.StatusGatewayTimeout
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": sum})
}

func (s *Server) handleUpdateThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req UpdateThreadRequest
	if err := decodeJSON(w, r, &req, 8192); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	sum, err := s.runner.UpdateThread(r.Context(), m, id, req)
	if err != nil {
		switch {
		case errors.Is(err, errInvalidTitle), errors.Is(err, errInvalidPosition), errors.Is(err, errUnknownWorktree):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errWorktreeLocked):
			writeJSONErrorWithCode(w, http.StatusConflict, "worktree_locked", err.Error())
		case errors.Is(err, errNotHeld), errors.Is(err, errNoReset):
			writeJSONErrorWithCode(w, http.StatusConflict, "not_held", err.Error())
		case errors.Is(err, errPersistFailed):
			writeJSONErrorWithCode(w, http.StatusInsufficientStorage, "storage_full", err.Error())
		default:
			writeJSONError(w, http.StatusNotFound, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": sum})
}

func (s *Server) handleSettleSubagents(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	var req SettleSubagentsRequest
	if err := decodeJSON(w, r, &req, 8192); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.runner.SettleSubagents(r.Context(), m, id, req)
	if err != nil {
		switch {
		case errors.Is(err, errSubagentBadRequest):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errSubagentWorking):
			writeJSONErrorWithCode(w, http.StatusConflict, "subagent_working", err.Error())
		case errors.Is(err, errSubagentNotFound):
			writeJSONError(w, http.StatusNotFound, err.Error())
		default:
			writeJSONError(w, http.StatusNotFound, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if err := s.runner.DeleteThread(r.Context(), m, id); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleBatchThreads(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) {
		writeJSONError(w, http.StatusBadRequest, "invalid machine slug")
		return
	}
	var req BatchThreadsRequest
	if err := decodeJSON(w, r, &req, 32768); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.runner.BatchThreads(r.Context(), m, req)
	if err != nil {
		switch {
		case errors.Is(err, errInvalidBatchAction), errors.Is(err, errInvalidBatchSize):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSONError(w, http.StatusNotFound, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": normalizeAgents(s.models.DiscoverSWR(r.Context()))})
}

func (s *Server) handleCommands(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	workDir := s.repoRootPath()
	if wt := strings.TrimSpace(r.URL.Query().Get("worktree")); wt != "" {
		worktrees := s.runner.discoverWorktreesCached(r.Context(), s.repoRootPath())
		workDir = ResolveWorktreeByNameOrPath(wt, worktrees, s.repoRootPath())
	}
	agent := parseOptionalAgentKind(r.URL.Query().Get("agent"))
	var liveACP *agyACPManager
	switch agent {
	case AgentAgy:
		liveACP = s.runner.agyACP
	case AgentGemini:
		liveACP = s.runner.geminiACP
	case AgentOpenCode:
		liveACP = s.runner.opencodeACP
	}
	cmds := s.commandsCache.DiscoverForAgent(agent, workDir, s.homeDir, liveACP)
	writeJSON(w, http.StatusOK, map[string]any{"commands": nonNilSlice(cmds)})
}

func (s *Server) handleSearchFiles(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	wt := r.URL.Query().Get("worktree")
	q := r.URL.Query().Get("q")
	files := s.SearchFiles(r.Context(), m, wt, q)
	writeJSON(w, http.StatusOK, map[string]any{"files": nonNilSlice(files)})
}

func (s *Server) handleGitState(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	wt := r.URL.Query().Get("worktree")
	state := s.GetGitState(r.Context(), m, wt)
	writeJSON(w, http.StatusOK, normalizeGit(state))
}

func (s *Server) handleGitDiff(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	wt := r.URL.Query().Get("worktree")
	relPath := r.URL.Query().Get("path")
	staged := r.URL.Query().Get("staged") == "true" || r.URL.Query().Get("staged") == "1"
	diff, err := s.GetGitDiff(r.Context(), m, wt, relPath, staged)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, diff)
}

func (s *Server) handleGitStage(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req GitStageRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if err := s.StageGitFiles(r.Context(), m, req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGitCommit(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req GitCommitRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.CommitGit(r.Context(), m, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListCheckpoints(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	res, err := s.ListThreadCheckpoints(r.Context(), m, id)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errThreadNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCheckpointDiff(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	ord, err := strconv.Atoi(r.PathValue("ordinal"))
	if err != nil || ord < 1 {
		writeJSONError(w, http.StatusBadRequest, "invalid checkpoint ordinal")
		return
	}
	fromOrd := -1
	if rawFrom := strings.TrimSpace(r.URL.Query().Get("from")); rawFrom != "" {
		v, pErr := strconv.Atoi(rawFrom)
		if pErr != nil || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid from ordinal")
			return
		}
		fromOrd = v
	}
	res, err := s.GetCheckpointDiff(r.Context(), m, id, ord, fromOrd)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errThreadNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRewindThread(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	id := r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req RewindThreadRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.RewindThread(r.Context(), m, id, req)
	if err != nil {
		switch {
		case errors.Is(err, errThreadNotFound):
			writeJSONError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errTurnRunningForRewind):
			writeJSONErrorWithCode(w, http.StatusConflict, "turn_running", err.Error())
		case errors.Is(err, errRewindInProgress):
			writeJSONErrorWithCode(w, http.StatusConflict, "rewind_in_progress", err.Error())
		case errors.Is(err, errCheckpointMissing):
			writeJSONErrorWithCode(w, http.StatusConflict, "checkpoint_missing", err.Error())
		default:
			writeJSONError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGitBranches(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	wt := r.URL.Query().Get("worktree")
	res := s.GetGitBranches(r.Context(), m, wt)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateWorktree(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req CreateWorktreeRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.CreateGitWorktree(r.Context(), m, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleCheckoutBranch(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req CheckoutBranchRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.CheckoutGitBranch(r.Context(), m, req)
	if err != nil {
		if errors.Is(err, errTurnRunningOnWT) {
			writeJSONErrorWithCode(w, http.StatusConflict, "turn_running", err.Error())
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGitShip(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req GitShipRequest
	if err := decodeJSON(w, r, &req, 128<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.ShipGit(r.Context(), m, req)
	if err != nil {
		switch {
		case errors.Is(err, errDefaultBranchGuard):
			writeJSONErrorWithCode(w, http.StatusConflict, "default_branch_guard", err.Error())
		case errors.Is(err, errTurnRunningOnWT):
			writeJSONErrorWithCode(w, http.StatusConflict, "turn_running", err.Error())
		default:
			writeJSONError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePorts(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	fresh := r.URL.Query().Get("fresh")
	var ports []ListeningPort
	if fresh == "1" || strings.EqualFold(fresh, "true") {
		ports = s.ListPortsFresh(r.Context(), m)
	} else {
		ports = s.ListPorts(r.Context(), m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ports": normalizePorts(ports)})
}

func (s *Server) handleStopPort(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusBadRequest, "stopping ports is only supported on the local machine")
		return
	}
	port, err := strconv.Atoi(strings.TrimSpace(r.PathValue("port")))
	if err != nil || port < 1024 || port > 65535 {
		writeJSONError(w, http.StatusBadRequest, "invalid port")
		return
	}
	if err := s.StopPort(r.Context(), port); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "port": port})
}

// ReapIdleForShutdown evacuates listening dev servers and reaps idle agent
// processes that are not FD-tethered to an Open thread's server.
func (s *Server) ReapIdleForShutdown(ctx context.Context) {
	if s == nil || s.runner == nil {
		return
	}
	s.runner.ReapIdleForShutdown(ctx)
}

// HasTetheredAgents reports whether any held agent process is currently
// FD-tethered to a live listening dev server of an Open thread.
func (s *Server) HasTetheredAgents(ctx context.Context) bool {
	if s == nil || s.runner == nil {
		return false
	}
	return s.runner.HasTetheredAgents(ctx)
}

func (s *Server) handlePreviewMint(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusBadRequest, "Live preview is available on connected live machines")
		return
	}
	var req PreviewMintRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.preview.Mint(m, req.Port)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePreviewScreenshot(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusServiceUnavailable, "Preview capture is available on connected live machines")
		return
	}
	var req ScreenshotCaptureRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}

	port := req.Port
	if port == 0 {
		ports := s.ListPorts(r.Context(), m)
		for _, p := range ports {
			if p.HTTPOK {
				port = p.Port
				break
			}
		}
		if port == 0 && len(ports) > 0 {
			port = ports[0].Port
		}
	}
	if port == 0 {
		writeJSONError(w, http.StatusBadRequest, "preview port is required")
		return
	}

	width, height := req.Width, req.Height
	if width <= 0 || height <= 0 {
		switch strings.ToLower(strings.TrimSpace(req.Viewport)) {
		case "desktop":
			width, height = 1440, 900
		case "mobile":
			width, height = 390, 844
		default:
			width, height = defaultCaptureWidth, defaultCaptureHeight
		}
	}

	pngBytes, title, pageURL, err := s.capturer.CapturePreviewScreenshotSized(r.Context(), port, width, height)
	if err != nil {
		switch {
		case errors.Is(err, ErrCapturePortRefused):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, ErrAttachmentTooLarge):
			writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
		default:
			writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		}
		return
	}

	name := fmt.Sprintf("capture-preview-%d-%s.png", port, time.Now().UTC().Format("20060102-150405"))
	stored, err := s.attachments.SavePNGBytes(m, name, pngBytes)
	if err != nil {
		if errors.Is(err, ErrAttachmentStorageFull) {
			writeJSONErrorWithCode(w, http.StatusInsufficientStorage, "attachment_storage_full", ErrAttachmentStorageFull.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not store screenshot")
		return
	}

	writeJSON(w, http.StatusOK, ScreenshotCaptureResponse{
		Attachment: normalizeAttachmentRef(stored.ToAttachmentRef()),
		URL:        pageURL,
		Title:      title,
	})
}

func (s *Server) handleBrowserScreenshot(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusServiceUnavailable, "Machine browser is available on connected live machines")
		return
	}
	var req ScreenshotCaptureRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeDecodeJSONError(w, err)
			return
		}
	}

	port := s.cdpPort
	if port <= 0 {
		port = defaultCDPPort
	}
	cdpBaseURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	s.browserMu.Lock()
	preferredTab := s.activeBrowserTab
	s.browserMu.Unlock()

	pngBytes, title, pageURL, err := s.capturer.CaptureBrowserTabScreenshot(r.Context(), cdpBaseURL, preferredTab)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "browser screenshot unavailable")
		return
	}

	name := fmt.Sprintf("capture-browser-%s.png", time.Now().UTC().Format("20060102-150405"))
	stored, err := s.attachments.SavePNGBytes(m, name, pngBytes)
	if err != nil {
		if errors.Is(err, ErrAttachmentStorageFull) {
			writeJSONErrorWithCode(w, http.StatusInsufficientStorage, "attachment_storage_full", ErrAttachmentStorageFull.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not store screenshot")
		return
	}

	writeJSON(w, http.StatusOK, ScreenshotCaptureResponse{
		Attachment: normalizeAttachmentRef(stored.ToAttachmentRef()),
		URL:        pageURL,
		Title:      title,
	})
}

func (s *Server) handleBrowserStatus(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	writeJSON(w, http.StatusOK, s.GetBrowserStatus(r.Context(), m))
}

func (s *Server) handleBrowserTabs(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	writeJSON(w, http.StatusOK, normalizeBrowserTabs(s.GetBrowserTabs(r.Context(), m)))
}

func (s *Server) handleBrowserTabsMutate(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req BrowserTabActionRequest
	if err := decodeJSON(w, r, &req, 8192); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	tabs, err := s.MutateBrowserTabs(r.Context(), m, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tabs": normalizeBrowserTabSlice(tabs)})
}

func (s *Server) handleListTerminals(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	wins := s.ListTerminals(r.Context(), m)
	writeJSON(w, http.StatusOK, map[string]any{"windows": normalizeTerminals(wins)})
}

func (s *Server) handleCreateTerminal(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req CreateTerminalRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeDecodeJSONError(w, err)
			return
		}
	}
	win, err := s.CreateTerminal(r.Context(), m, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": win})
}

func (s *Server) handleDeleteTerminal(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	wid := r.PathValue("wid")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if err := s.DeleteTerminal(r.Context(), m, wid); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// scriptsMachine reads the machine of a scripts route, or answers for it.
func (s *Server) scriptsMachine(w http.ResponseWriter, r *http.Request) (string, bool) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return "", false
	}
	return m, true
}

func writeScriptError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, errScriptNotFound) {
		status = http.StatusNotFound
	}
	writeJSONError(w, status, err.Error())
}

func (s *Server) handleListScripts(w http.ResponseWriter, r *http.Request) {
	m, ok := s.scriptsMachine(w, r)
	if !ok {
		return
	}
	res, err := s.ListScripts(r.Context(), m, r.URL.Query().Get("worktree"))
	if err != nil {
		writeScriptError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleSaveScript adds a script (POST) or replaces the one in the path (PUT).
func (s *Server) handleSaveScript(w http.ResponseWriter, r *http.Request) {
	m, ok := s.scriptsMachine(w, r)
	if !ok {
		return
	}
	var req SaveScriptRequest
	if err := decodeJSON(w, r, &req, 16<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusBadRequest, "scripts are saved on this project's own machine")
		return
	}
	// The path says which script, never the body: a POST adds one.
	req.ID = r.PathValue("sid")
	_, repo, err := s.scriptRoot(r.Context(), req.Worktree)
	if err != nil {
		writeScriptError(w, err)
		return
	}
	saved, err := s.scripts.save(repo, req.WorkspaceScript)
	if err != nil {
		writeScriptError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": saved})
}

func (s *Server) handleDeleteScript(w http.ResponseWriter, r *http.Request) {
	m, ok := s.scriptsMachine(w, r)
	if !ok {
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONError(w, http.StatusBadRequest, "scripts are saved on this project's own machine")
		return
	}
	_, repo, err := s.scriptRoot(r.Context(), r.URL.Query().Get("worktree"))
	if err == nil {
		err = s.scripts.remove(repo, r.PathValue("sid"))
	}
	if err != nil {
		writeScriptError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRunScript(w http.ResponseWriter, r *http.Request) {
	m, ok := s.scriptsMachine(w, r)
	if !ok {
		return
	}
	var req RunScriptRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil && !errors.Is(err, io.EOF) {
		writeDecodeJSONError(w, err)
		return
	}
	res, err := s.RunScript(r.Context(), m, r.PathValue("sid"), req)
	if err != nil {
		writeScriptError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGovernance(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	gov := s.gov.Get(m)
	gov.NotifyWhenAway = s.notifier.NotifyWhenAway(m)
	gov.NotifyChannelsConfigured = s.notifyChannelsConfigured()

	// Merge active mid-turn tool_exec approvals from runner so Machine > Access stays consistent.
	toolApprovals := s.runner.PendingToolApprovals(m)
	if len(toolApprovals) > 0 {
		seen := make(map[string]bool, len(gov.PendingApprovals)+len(toolApprovals))
		for _, a := range gov.PendingApprovals {
			seen[a.ID] = true
		}
		for _, a := range toolApprovals {
			if !seen[a.ID] {
				seen[a.ID] = true
				gov.PendingApprovals = append(gov.PendingApprovals, a)
			}
		}
	}
	writeJSON(w, http.StatusOK, normalizeGovernance(gov))
}

func (s *Server) handleDecideApproval(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	aid := r.PathValue("aid")
	if !isSafeSlug(m) || aid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid approval target")
		return
	}
	var req ApprovalDecisionRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	if s.runner.HasPendingToolApproval(m, aid) {
		dec := strings.ToLower(strings.TrimSpace(req.Decision))
		if dec == "grant" && len(req.Answers) == 0 {
			if req.AllowSession || strings.EqualFold(strings.TrimSpace(req.ApprovalScope), "session") {
				dec = "allow_session"
			} else {
				dec = "allow_once"
			}
		}
		res, err := s.runner.ResolveMidTurnApproval(m, aid, dec, req.Answers)
		if err != nil {
			if errors.Is(err, ErrApprovalAlreadyResolved) {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, normalizeApprovalDecision(res))
		return
	}
	if prev, wasResolved := s.runner.RecentlyResolvedToolApproval(m, aid); wasResolved {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    ErrApprovalAlreadyResolved.Error(),
			"approval": prev,
		})
		return
	}
	if req.Kind == "questionnaire" || len(req.Answers) > 0 {
		// Only an agent's own question carries these, and no agent waits on this
		// one: its turn was stopped, or Workspace restarted under it.
		writeJSON(w, http.StatusConflict, map[string]any{"error": questionGoneText, "code": "question_gone"})
		return
	}
	res, err := s.gov.DecideApproval(m, aid, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, normalizeApprovalDecision(res))
}

func (s *Server) handleGrantConnector(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req GrantConnectorRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	grant, err := s.gov.GrantConnector(m, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grant": normalizeConnectorGrant(grant)})
}

func (s *Server) handleRevokeGrant(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	gid := r.PathValue("gid")
	if !isSafeSlug(m) || gid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid grant target")
		return
	}
	if err := s.gov.RevokeGrant(m, gid); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCreateTrigger(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Mode == "hosted" && !s.cfg.Demo {
		writeJSONError(w, http.StatusGone, "triggers are managed by the control plane; use /v1/projects/{id}/triggers")
		return
	}
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req CreateTriggerRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	trg, err := s.gov.CreateTrigger(m, req.Name, req.Spec, string(req.Agent), req.Prompt)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if (req.Enabled != nil && !*req.Enabled) || strings.TrimSpace(req.Model) != "" {
		patch := UpdateTriggerRequest{Enabled: req.Enabled}
		if model := strings.TrimSpace(req.Model); model != "" {
			patch.Model = &model
		}
		if updated, uerr := s.gov.UpdateTriggerFields(m, trg.ID, patch); uerr == nil {
			trg = updated
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"trigger": trg})
}

func (s *Server) handleUpdateTrigger(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Mode == "hosted" && !s.cfg.Demo {
		writeJSONError(w, http.StatusGone, "triggers are managed by the control plane; use /v1/projects/{id}/triggers")
		return
	}
	m := r.PathValue("m")
	tid := r.PathValue("tid")
	if !isSafeSlug(m) || tid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid trigger target")
		return
	}
	if !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req UpdateTriggerRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	trg, err := s.gov.UpdateTriggerFields(m, tid, req)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "unknown machine") {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trigger": trg})
}

func (s *Server) handleDeleteTrigger(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Mode == "hosted" && !s.cfg.Demo {
		writeJSONError(w, http.StatusGone, "triggers are managed by the control plane; use /v1/projects/{id}/triggers")
		return
	}
	m := r.PathValue("m")
	tid := r.PathValue("tid")
	if !isSafeSlug(m) || tid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid trigger target")
		return
	}
	if !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if err := s.gov.DeleteTrigger(m, tid); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleFireTrigger(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	tid := r.PathValue("tid")
	if !isSafeSlug(m) || tid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid trigger target")
		return
	}
	var req FireTriggerRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeDecodeJSONError(w, err)
			return
		}
	}
	res, err := s.runner.FireTrigger(r.Context(), m, tid, req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) notifyChannelsConfigured() bool {
	if s.notifier != nil {
		configured, overridden := s.notifier.channelsConfiguredWithOverride()
		if overridden {
			return configured
		}
		if configured {
			return true
		}
	}
	return s.cfg.Demo
}

func (s *Server) handleGetPreferences(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	prefs := s.notifier.GetPreferences(m)
	prefs.NotifyChannelsConfigured = s.notifyChannelsConfigured()
	writeJSON(w, http.StatusOK, prefs)
}

func (s *Server) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req MachinePreferencesPatch
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		writeDecodeJSONError(w, err)
		return
	}

	updated, err := s.notifier.UpdatePreferences(m, req)
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid ") {
			writeJSONError(w, http.StatusBadRequest, err.Error())
		} else {
			writeJSONError(w, http.StatusInternalServerError, "could not save preferences")
		}
		return
	}
	updated.NotifyChannelsConfigured = s.notifyChannelsConfigured()
	if req.WaitAtLimit != nil && *req.WaitAtLimit {
		s.runner.endUnaskedWaits(m)
	}
	if req.UsageReserve != nil {
		s.runner.settleGoalHolds(r.Context(), m)
	}

	if req.NotifyWhenAway != nil {
		if _, err := s.gov.SetPreferences(m, updated); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.broker != nil {
			s.broker.Publish(WorkspaceEvent{
				Type:    "fleet.updated",
				Machine: m,
			})
		}
	}

	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req CreateSnapshotRequest
	if err := decodeJSON(w, r, &req, 4096); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeDecodeJSONError(w, err)
			return
		}
	}
	snap, err := s.gov.CreateSnapshot(m, req.Label)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshot": snap})
}

func (s *Server) handleRestoreSnapshot(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	sid := r.PathValue("sid")
	if !isSafeSlug(m) || sid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid snapshot target")
		return
	}
	snap, err := s.gov.RestoreSnapshot(m, sid)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	machine, err := s.fleet.RunLifecycle(m, "wake", nil)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"machine":           machine,
		"restored_snapshot": snap,
	})
}

func (s *Server) handleDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	sid := r.PathValue("sid")
	if !isSafeSlug(m) || sid == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid snapshot target")
		return
	}
	if err := s.gov.DeleteSnapshot(m, sid); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- Middleware & Utilities ----------

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := r.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijack unsupported")
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// logMiddleware logs strictly method, route pattern, status, and duration —
// never query strings, file paths, prompts, secrets, tokens, or request bodies.
func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		_, pattern := s.mux.Handler(r)
		next.ServeHTTP(rec, r)
		if pattern == "" {
			pattern = "unmatched"
		}
		s.log.Info("http",
			"event", "request",
			"method", r.Method,
			"route", pattern,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func spaHandler(uiDir string) http.Handler {
	fs := http.FileServer(http.Dir(uiDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := filepath.Clean(r.URL.Path)
		target := filepath.Join(uiDir, clean)
		if st, err := os.Stat(target); err == nil && !st.IsDir() {
			fs.ServeHTTP(w, r)
			return
		}
		index := filepath.Join(uiDir, "index.html")
		if _, err := os.Stat(index); err == nil {
			http.ServeFile(w, r, index)
			return
		}
		http.NotFound(w, r)
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if r.Body == nil {
		return nil
	}
	if maxBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	// Reject trailing JSON values or garbage, and ensure chunked trailing bytes
	// past maxBytes surface *http.MaxBytesError.
	var extra struct{}
	if err := dec.Decode(&extra); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return errors.New("trailing json data")
}

func writeDecodeJSONError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large")
		return
	}
	writeJSONError(w, http.StatusBadRequest, "invalid json")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSONErrorWithCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

func portFromAddr(addr string) int {
	if addr == "" {
		return 0
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	p, _ := strconv.Atoi(portStr)
	return p
}

func portsFingerprint(ports []ListeningPort) string {
	var b strings.Builder
	for _, p := range ports {
		fmt.Fprintf(&b, "%d:%d:%v:%s:%s:%s,", p.Port, p.PID, p.HTTPOK, p.Host, p.Title, p.TerminalID)
	}
	return b.String()
}

func quickGitFingerprint(ctx context.Context, repoRoot string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := runGit(ctx, repoRoot, "status", "--porcelain=v1", "-b")
	if err != nil {
		return ""
	}
	return out
}
