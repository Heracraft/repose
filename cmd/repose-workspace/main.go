package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/workspace"
)

var version = "dev" // set by -ldflags at release

func main() {
	if len(os.Args) > 1 && os.Args[1] == "goal" {
		os.Exit(runGoal(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "subagent" {
		os.Exit(runSubagent(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "desk" {
		os.Exit(runDesk(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "here" {
		os.Exit(runHere(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "handoff" {
		os.Exit(runHandoff(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "codex-hook" {
		os.Exit(workspace.RunCodexHook(os.Args[2:], os.Stdin, os.Stdout))
	}
	var (
		addr              = flag.String("addr", "127.0.0.1:4173", "HTTP listen address (empty to disable TCP)")
		previewAddr       = flag.String("preview-addr", "127.0.0.1:4174", "Origin-isolated preview server listen address (empty to disable)")
		previewOrigin     = flag.String("preview-origin", "", "Public origin for preview URLs (defaults to http://<preview-addr>)")
		socketPath        = flag.String("socket", "", "Optional Unix domain socket path (mode 0600)")
		relayBridgeSocket = flag.String("relay-bridge-socket", "", "Optional Unix domain socket path for guestd relay callbacks (defaults to /run/repose/workspace/relay.sock in hosted mode)")
		socketFD          = flag.Bool("socket-fd", false, "Adopt systemd socket-activated listener from fd 3 (LISTEN_FDS)")
		idleTimeout       = flag.Duration("idle-timeout", -time.Second, "Graceful idle shutdown timeout (default 30m in hosted mode, 0 in local mode)")
		repoPath          = flag.String("repo", "", "Repository path (auto-detected via repose-checkout or cwd)")
		uiDir             = flag.String("ui-dir", "", "Optional static UI directory to serve")
		threadsDir        = flag.String("threads-dir", "", "Optional directory for persisted workspace threads (defaults to ~/.repose/workspace-threads)")
		isolateDir        = flag.String("isolate-dir", "", "Run beside this machine's own daemon: keep threads, attachments, preferences and triggers under this directory, send nothing to guestd, and open terminals on a tmux server of its own")
		loginSocket       = flag.String("agent-login-tmux-socket", "", "Name of the private tmux server for agent logins (tmux -L; defaults to repose-agent-login, or to a name derived from --isolate-dir)")
		demo              = flag.Bool("demo", true, "Enable multi-machine demo fleet overlay alongside real local machine data")
		mode              = flag.String("mode", "local", "Workspace mode reported by /api/v1/health (local or hosted)")
		voiceHexURL       = flag.String("voice-hex-url", os.Getenv("REPOSE_VOICE_HEX_URL"), "Optional Hex local API base URL for host GPU speech-to-text (env: REPOSE_VOICE_HEX_URL)")
		voiceHexToken     = flag.String("voice-hex-token", os.Getenv("REPOSE_VOICE_HEX_TOKEN"), "Optional bearer token for Hex local API (env: REPOSE_VOICE_HEX_TOKEN)")
		voiceHexDiscovery = flag.String("voice-hex-discovery", os.Getenv("REPOSE_VOICE_HEX_DISCOVERY"), "Optional path to Hex local-api.json discovery file (env: REPOSE_VOICE_HEX_DISCOVERY)")
		voiceModel        = flag.String("voice-model", os.Getenv("REPOSE_VOICE_MODEL"), "Hex speech model id (default parakeet_unified_en; env: REPOSE_VOICE_MODEL)")
		voiceLanguage     = flag.String("voice-language", os.Getenv("REPOSE_VOICE_LANGUAGE"), "Hex speech language code (default en; env: REPOSE_VOICE_LANGUAGE)")
		voiceHostLabel    = flag.String("voice-host-label", os.Getenv("REPOSE_VOICE_HOST_LABEL"), "Short label for the backing GPU host (env: REPOSE_VOICE_HOST_LABEL)")
		showVersion       = flag.Bool("version", false, "Print version and exit")
		selfcheck         = flag.Bool("selfcheck", false, "Validate flags and server initialization without binding sockets or mutating disk")
	)
	flag.Parse()
	// A word this program does not know must not start a daemon: an agent that
	// tried `repose-workspace ls` got a second one, with demo threads (I-2736).
	if flag.NArg() > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "repose-workspace: unknown command %q. Run repose-workspace goal --help, repose-workspace here --help, repose-workspace desk --help or repose-workspace subagent --help\n", flag.Arg(0))
		os.Exit(2)
	}

	if *showVersion {
		fmt.Printf("repose-workspace %s\n", version)
		os.Exit(0)
	}

	explicit := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	modeVal := strings.ToLower(strings.TrimSpace(*mode))
	if modeVal == "" {
		modeVal = "local"
	}
	if modeVal != "local" && modeVal != "hosted" {
		logger.Error("invalid mode", "event", "flag_invalid", "mode", modeVal)
		os.Exit(1)
	}

	if modeVal == "hosted" {
		if !explicit["demo"] {
			*demo = false
		}
		if !explicit["preview-addr"] {
			*previewAddr = ""
		}
	}

	if *addr == "" && *previewAddr == "" && *socketPath == "" && !*socketFD {
		logger.Error("no listener configured", "event", "flag_invalid")
		os.Exit(1)
	}

	// The daemon runs kill-server on its agent-login tmux socket at start and
	// at stop. A name given by flag that is the default server's, or the
	// production daemon's for a daemon run beside it, is refused before
	// anything starts.
	if explicit["agent-login-tmux-socket"] {
		if _, err := workspace.ResolveAgentLoginTmuxSocket(workspace.AgentLoginSocketSource{
			Flag: *loginSocket, FlagSet: true, IsolateDir: *isolateDir,
		}); err != nil {
			logger.Error("invalid --agent-login-tmux-socket", "event", "flag_invalid", "err", err)
			os.Exit(1)
		}
	}

	if *selfcheck {
		_ = workspace.ResolveIdleTimeout(modeVal, *idleTimeout)
		srv := workspace.NewServer(workspace.Config{
			Addr:          *addr,
			PreviewAddr:   *previewAddr,
			PreviewOrigin: *previewOrigin,
			SocketPath:    *socketPath,
			RepoRoot:      workspace.DetectLocalRepo(*repoPath),
			UIDir:         *uiDir,
			Demo:          *demo,
			Mode:          modeVal,
			Version:       version,
			Logger:        logger,
		})
		if srv == nil || srv.Handler() == nil {
			logger.Error("selfcheck failed: nil handler", "event", "selfcheck_fail")
			os.Exit(1)
		}
		srv.Close()
		fmt.Printf("repose-workspace %s ok\n", version)
		os.Exit(0)
	}

	// Two daemons on the same threads write over each other and fire each
	// trigger twice.
	if !*socketFD && strings.TrimSpace(*isolateDir) == "" && machineDaemonHere() {
		_, _ = fmt.Fprintln(os.Stderr, "repose-workspace: Workspace already runs on this machine. To start another one beside it, pass --isolate-dir DIR.")
		os.Exit(1)
	}

	// Adopt systemd socket activation first so invalid LISTEN_FDS/LISTEN_PID
	// fails fast before starting watchers or binding other listeners.
	var fdListener net.Listener
	if *socketFD {
		var err error
		fdListener, err = workspace.ListenSystemdSocket()
		if err != nil {
			logger.Error("socket activation failed", "event", "listen_fail", "listener", "socket-fd", "err", err)
			os.Exit(1)
		}
	}

	resolvedIdle := workspace.ResolveIdleTimeout(modeVal, *idleTimeout)

	// A daemon started with --isolate-dir runs beside the machine's own one. It
	// shares none of its files, and its terminals are on a tmux server of its
	// own (IsolatedTerminalTmuxSocket).
	isolated := strings.TrimSpace(*isolateDir)
	if isolated != "" {
		abs, err := filepath.Abs(isolated)
		if err != nil {
			logger.Error("invalid --isolate-dir", "event", "flag_invalid")
			os.Exit(1)
		}
		isolated = abs
		if err := os.MkdirAll(isolated, 0o700); err != nil {
			logger.Error("cannot create --isolate-dir", "event", "isolate_dir_fail")
			os.Exit(1)
		}
	}

	// Reap any orphaned linked tmux view sessions left by a previous crash. A
	// daemon with --isolate-dir has a tmux server of its own to look at.
	terminalSocket := workspace.IsolatedTerminalTmuxSocket(isolated)
	if reaped := workspace.ReapOrphanViews(terminalSocket, 15*time.Second); reaped > 0 {
		logger.Info("reaped orphan tmux views", "event", "views_reaped", "count", reaped)
	}

	resolvedRepo := workspace.DetectLocalRepo(*repoPath)
	resolvedThreadsDir := strings.TrimSpace(*threadsDir)
	prefsPath := workspace.DefaultWorkspacePrefsPath()
	scriptsPath := workspace.DefaultWorkspaceScriptsPath()
	attachmentDir := ""
	if isolated != "" {
		if resolvedThreadsDir == "" {
			resolvedThreadsDir = filepath.Join(isolated, "threads")
		}
		prefsPath = filepath.Join(isolated, "workspace-prefs.json")
		scriptsPath = filepath.Join(isolated, "workspace-scripts.json")
		attachmentDir = filepath.Join(isolated, "attachments")
	}
	if resolvedThreadsDir == "" {
		resolvedThreadsDir = workspace.DefaultWorkspaceThreadsDir()
	}
	resolvedRelayBridgeSocket := resolveRelayBridgeSocket(*relayBridgeSocket, fdListener)
	// Only the daemon on the machine's own socket takes the name
	// "repose-agent-login". Any other daemon gets a name of its own, so its
	// kill-server at start cannot end the production daemon's live logins.
	loginSource := agentLoginSocketSource(
		*loginSocket, explicit["agent-login-tmux-socket"], isolated, *socketFD, fdListener, *socketPath, *addr, *previewAddr)
	loginTmuxSocket, err := workspace.ResolveAgentLoginTmuxSocket(loginSource)
	if err != nil {
		logger.Error("invalid --agent-login-tmux-socket", "event", "flag_invalid", "err", err)
		os.Exit(1)
	}
	// Only the machine's own daemon has a socket that systemd starts it from.
	wakeSocket := ""
	if modeVal == "hosted" && isolated == "" && fdListener != nil && fdListener.Addr().Network() == "unix" {
		wakeSocket = fdListener.Addr().String()
	}
	if wakeSocket != "" {
		if left, err := workspace.EndLeftAgents(filepath.Join(filepath.Dir(wakeSocket), "agents")); err != nil {
			logger.Error("cannot write down the agents", "event", "left_agents_fail", "err", err)
		} else if left > 0 {
			logger.Info("ended agents of the last daemon", "event", "left_agents_ended", "count", left)
		}
	}
	holdBin, holdDir := "", ""
	if wakeSocket != "" {
		holdBin, holdDir = holderBeside(), filepath.Join(filepath.Dir(wakeSocket), "hold")
	}
	secretsDir := ""
	if isolated != "" {
		secretsDir = filepath.Join(isolated, "secrets")
	} else if modeVal == "hosted" || loginSource.MachineSocket {
		secretsDir = workspace.DefaultGuestSecretsDir
	}
	srv := workspace.NewServer(workspace.Config{
		Addr:              *addr,
		PreviewAddr:       *previewAddr,
		PreviewOrigin:     *previewOrigin,
		SocketPath:        *socketPath,
		RelayBridgeSocket: resolvedRelayBridgeSocket,
		RepoRoot:          resolvedRepo,
		UIDir:             *uiDir,
		AttachmentDir:     attachmentDir,
		PrefsPath:         prefsPath,
		ScriptsPath:       scriptsPath,
		ThreadsDir:        resolvedThreadsDir,
		SecretsDir:        secretsDir,
		Demo:              *demo,
		Mode:              modeVal,
		Version:           version,
		Logger:            logger,

		RepoRootPinned:       strings.TrimSpace(*repoPath) != "",
		AgentLoginTmuxSocket: loginTmuxSocket,
		TerminalTmuxSocket:   terminalSocket,
		NoGuestdRelay:        isolated != "" || (!loginSource.MachineSocket && machineSocketHere()),
		WakeSocket:           wakeSocket,
		HoldBin:              holdBin,
		HoldDir:              holdDir,
		Voice: workspace.VoiceConfig{
			HexURL:           *voiceHexURL,
			HexToken:         *voiceHexToken,
			HexDiscoveryFile: *voiceHexDiscovery,
			Model:            *voiceModel,
			Language:         *voiceLanguage,
			HostLabel:        *voiceHostLabel,
		},
		GoalCommand:          goalCommandFor(loginSource.MachineSocket, goalSocketPath(fdListener, *socketPath), *addr),
	})

	// No login attempt survives a restart: end the panes a previous daemon
	// left on the private tmux server. Login state comes back from the CLIs'
	// status commands.
	srv.ReconcileAgentLogins()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	usr1Ch := make(chan os.Signal, 2)
	signal.Notify(usr1Ch, syscall.SIGUSR1)
	defer signal.Stop(usr1Ch)

	srv.TakeOver()
	srv.StartWatchers(ctx)

	var idleShutdown atomic.Bool
	if resolvedIdle > 0 {
		srv.StartIdleWatch(ctx, func() {
			idleShutdown.Store(true)
			cancel()
		}, resolvedIdle)
	}

	var servers []*http.Server
	errCh := make(chan error, 4)

	// 1. Origin-isolated preview listener (disabled when --preview-addr is empty)
	if *previewAddr != "" {
		pln, err := net.Listen("tcp", *previewAddr)
		if err != nil {
			logger.Error("preview listen failed", "event", "listen_fail", "listener", "preview", "err", err)
			os.Exit(1)
		}
		ps := &http.Server{
			Handler:           srv.PreviewHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, ps)
		logger.Info("preview server listening", "event", "listening", "listener", "preview", "addr", *previewAddr)
		go func() {
			if err := ps.Serve(pln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("preview server: %w", err)
			}
		}()
	}

	// 2. Primary TCP HTTP listener (disabled when --addr is empty)
	if *addr != "" {
		ln, err := net.Listen("tcp", *addr)
		if err != nil {
			logger.Error("http listen failed", "event", "listen_fail", "listener", "http", "err", err)
			os.Exit(1)
		}
		hs := &http.Server{
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, hs)
		logger.Info("workspace server listening", "event", "listening", "listener", "http", "addr", *addr, "mode", modeVal, "demo", *demo, "version", version)
		go func() {
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("http server: %w", err)
			}
		}()
	}

	// 3. Optional Unix domain socket listener (mode 0600)
	if *socketPath != "" {
		uln, err := workspace.ListenUnixSocket(*socketPath)
		if err != nil {
			logger.Error("unix socket listen failed", "event", "listen_fail", "listener", "unix", "err", err)
			os.Exit(1)
		}
		us := &http.Server{
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, us)
		logger.Info("workspace unix socket listening", "event", "listening", "listener", "unix", "mode", modeVal, "demo", *demo)
		go func() {
			if err := us.Serve(uln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("unix server: %w", err)
			}
		}()
		defer func() { _ = os.Remove(*socketPath) }()
	}

	// 4. Optional systemd socket-activated listener (fd 3)
	if fdListener != nil {
		fds := &http.Server{
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, fds)
		logger.Info("workspace socket-activated listener ready",
			"event", "listening",
			"listener", "socket-fd",
			"mode", modeVal,
			"demo", *demo,
			"idle_timeout_s", int(resolvedIdle.Seconds()),
			"version", version,
		)
		go func() {
			if err := fds.Serve(fdListener); err != nil && !errors.Is(err, http.ErrServerClosed) && (!srv.IsDraining() || !errors.Is(err, net.ErrClosed)) {
				errCh <- fmt.Errorf("socket-fd server: %w", err)
			}
		}()
	}

	exitCode := 0
	drainShutdown := false
	for {
		select {
		case <-usr1Ch:
			if srv.HasBusyWork() {
				logger.Info("drain_refused_busy",
					"event", "drain_refused_busy",
					"active_turns", srv.ActiveTurnCount(),
					"agent_logins", srv.LiveAgentLogins(),
					"pty_sessions", srv.PTYSessions(),
					"browser_sessions", srv.BrowserSessions(),
				)
				continue
			}
			logger.Info("draining workspace server for hot-swap", "event", "drain", "version", version)
			srv.SetDraining(true)
			drainShutdown = true
			if fdListener != nil {
				_ = fdListener.Close()
			}
			srv.NotifyRestarting()
			cancel()
		case <-ctx.Done():
			if idleShutdown.Load() {
				logger.Info("workspace server idle timeout reached", "event", "idle_shutdown", "idle_timeout_s", int(resolvedIdle.Seconds()))
			} else {
				logger.Info("shutting down workspace server", "event", "shutdown")
			}
		case err := <-errCh:
			logger.Error("server error", "event", "serve_fail", "err", err)
			exitCode = 1
		}
		break
	}

	// On idle shutdown, evacuate all dev servers to repose-services.slice and
	// reap idle agent CLIs that are not FD-tethered to an Open thread's server.
	// If any held agent still owns a PTY/socketpair tether to a live server,
	// leave via Leave() so the daemon exits cleanly while the tethered holder
	// keeps the server alive until the thread is marked Done (DECISIONS I-2755).
	if idleShutdown.Load() {
		srv.ReapIdleForShutdown(context.Background())
	}
	// The next daemon goes on with the agents. Only a daemon that leaves because
	// nothing goes on takes its warm ones with it.
	if srv.Holding() && (!idleShutdown.Load() || srv.HasTetheredAgents(context.Background())) {
		turns := srv.Leave(6 * time.Second)
		srv.NotifyRestarting()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), time.Second)
		defer shutCancel()
		for _, hs := range servers {
			_ = hs.Shutdown(shutCtx)
		}
		logger.Info("agents work on", "event", "held_leave", "turns", turns, "version", version)
		if exitCode != 0 {
			os.Exit(exitCode)
		}
		return
	}
	shutTimeout := 5 * time.Second
	if drainShutdown {
		// Give in-flight read-only HTTP calls (such as cold /agents model
		// discovery taking 3-6s) room to finish cleanly with 200 OK while
		// staying strictly below guestd's 10s drain_timeout_s.
		shutTimeout = 8 * time.Second
	}
	// Close long-lived SSE streams BEFORE hs.Shutdown so SIGTERM/SIGINT/idle
	// exits promptly instead of stalling for the full 5s shutdown deadline.
	if !drainShutdown {
		srv.NotifyRestarting()
	}
	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutTimeout)
	defer shutCancel()
	for _, hs := range servers {
		_ = hs.Shutdown(shutCtx)
	}
	srv.Close()
	workspace.ReapOrphanViews(terminalSocket, 0)
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

// holderBeside is the repose-hold of this daemon's own version, "" when there is
// none.
func holderBeside() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	bin := filepath.Join(filepath.Dir(self), "repose-hold")
	if _, err := os.Stat(bin); err != nil {
		return ""
	}
	return bin
}

// machineSocketHere reports whether this is a repose machine: systemd holds the
// socket of the machine's own daemon.
func machineSocketHere() bool {
	fi, err := os.Lstat(workspace.MachineWorkspaceSocketPath)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

// machineDaemonHere reports whether the machine's own daemon keeps its threads
// in this process's home directory. A test with a HOME of its own shares
// nothing with it.
func machineDaemonHere() bool {
	return machineSocketHere() && homeIsAccounts(os.Getenv("HOME"), "/etc/passwd", os.Getuid())
}

// homeIsAccounts reports whether home is the home directory passwd gives uid.
func homeIsAccounts(home, passwd string, uid int) bool {
	if strings.TrimSpace(home) == "" {
		return false
	}
	b, err := os.ReadFile(passwd)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Split(line, ":"); len(f) >= 6 && f[2] == strconv.Itoa(uid) {
			return filepath.Clean(home) == filepath.Clean(f[5])
		}
	}
	return false
}

// resolveRelayBridgeSocket returns the explicit --relay-bridge-socket flag if
// set, or derives relay.sock beside an adopted Unix --socket-fd listener so
// socket-activated test/custom instances never touch /run/repose/workspace/relay.sock.
func resolveRelayBridgeSocket(flagVal string, fdListener net.Listener) string {
	if s := strings.TrimSpace(flagVal); s != "" {
		return s
	}
	if fdListener != nil {
		if ul, ok := fdListener.(*net.UnixListener); ok && ul.Addr() != nil {
			if addr := strings.TrimSpace(ul.Addr().String()); filepath.IsAbs(addr) {
				return filepath.Join(filepath.Dir(addr), "relay.sock")
			}
		}
	}
	return ""
}

// agentLoginSocketSource reads the daemon's flags and its adopted listener
// into what names its agent-login tmux server. The daemon serves the
// machine's own socket when the listener systemd handed it, or --socket,
// is that path; a socket-activated daemon whose listener has no path is
// taken for it too, since systemd activates no other.
func agentLoginSocketSource(flagValue string, flagSet bool, isolateDir string, socketFD bool, fdListener net.Listener, socketPath, addr, previewAddr string) workspace.AgentLoginSocketSource {
	fdPath := ""
	if fdListener != nil && fdListener.Addr() != nil && fdListener.Addr().Network() == "unix" {
		if p := strings.TrimSpace(fdListener.Addr().String()); filepath.IsAbs(p) {
			fdPath = p
		}
	}
	unixPath := fdPath
	if unixPath == "" {
		unixPath = strings.TrimSpace(socketPath)
	}
	return workspace.AgentLoginSocketSource{
		Flag:          flagValue,
		FlagSet:       flagSet,
		IsolateDir:    isolateDir,
		MachineSocket: workspace.IsMachineWorkspaceSocket(unixPath) || (socketFD && fdPath == ""),
		Listener:      workspace.AgentLoginListenerIdentity(unixPath, addr, previewAddr),
	}
}

// goalSocketPath is the Unix socket an agent on this machine can reach the
// daemon on, or "" when it has none.
func goalSocketPath(fdListener net.Listener, socketPath string) string {
	if fdListener != nil && fdListener.Addr() != nil && fdListener.Addr().Network() == "unix" {
		if p := strings.TrimSpace(fdListener.Addr().String()); filepath.IsAbs(p) {
			return p
		}
	}
	return strings.TrimSpace(socketPath)
}
