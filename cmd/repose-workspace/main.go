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
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/workspace"
)

var version = "dev" // set by -ldflags at release

func main() {
	var (
		addr          = flag.String("addr", "127.0.0.1:4173", "HTTP listen address (empty to disable TCP)")
		previewAddr   = flag.String("preview-addr", "127.0.0.1:4174", "Origin-isolated preview server listen address (empty to disable)")
		previewOrigin = flag.String("preview-origin", "", "Public origin for preview URLs (defaults to http://<preview-addr>)")
		socketPath        = flag.String("socket", "", "Optional Unix domain socket path (mode 0600)")
		relayBridgeSocket = flag.String("relay-bridge-socket", "", "Optional Unix domain socket path for guestd relay callbacks (defaults to /run/repose/workspace/relay.sock in hosted mode)")
		socketFD          = flag.Bool("socket-fd", false, "Adopt systemd socket-activated listener from fd 3 (LISTEN_FDS)")
		idleTimeout   = flag.Duration("idle-timeout", -time.Second, "Graceful idle shutdown timeout (default 30m in hosted mode, 0 in local mode)")
		repoPath      = flag.String("repo", "", "Repository path (auto-detected via repose-checkout or cwd)")
		uiDir         = flag.String("ui-dir", "", "Optional static UI directory to serve")
		threadsDir    = flag.String("threads-dir", "", "Optional directory for persisted workspace threads (defaults to ~/.repose/workspace-threads)")
		demo          = flag.Bool("demo", true, "Enable multi-machine demo fleet overlay alongside real local machine data")
		mode          = flag.String("mode", "local", "Workspace mode reported by /api/v1/health (local or hosted)")
		showVersion   = flag.Bool("version", false, "Print version and exit")
		selfcheck     = flag.Bool("selfcheck", false, "Validate flags and server initialization without binding sockets or mutating disk")
	)
	flag.Parse()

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
		logger.Error("invalid mode", "mode", modeVal)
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
		logger.Error("no listener configured")
		os.Exit(1)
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
			logger.Error("selfcheck failed: nil handler")
			os.Exit(1)
		}
		srv.Close()
		fmt.Printf("repose-workspace %s ok\n", version)
		os.Exit(0)
	}

	// Adopt systemd socket activation first so invalid LISTEN_FDS/LISTEN_PID
	// fails fast before starting watchers or binding other listeners.
	var fdListener net.Listener
	if *socketFD {
		var err error
		fdListener, err = workspace.ListenSystemdSocket()
		if err != nil {
			logger.Error("socket activation failed", "err", err)
			os.Exit(1)
		}
	}

	resolvedIdle := workspace.ResolveIdleTimeout(modeVal, *idleTimeout)

	// Reap any orphaned linked tmux view sessions left by a previous crash.
	if reaped := workspace.ReapOrphanViews(15 * time.Second); reaped > 0 {
		logger.Info("reaped orphan tmux views", "count", reaped)
	}

	resolvedRepo := workspace.DetectLocalRepo(*repoPath)
	resolvedThreadsDir := strings.TrimSpace(*threadsDir)
	if resolvedThreadsDir == "" {
		resolvedThreadsDir = workspace.DefaultWorkspaceThreadsDir()
	}
	resolvedRelayBridgeSocket := resolveRelayBridgeSocket(*relayBridgeSocket, fdListener)
	srv := workspace.NewServer(workspace.Config{
		Addr:              *addr,
		PreviewAddr:       *previewAddr,
		PreviewOrigin:     *previewOrigin,
		SocketPath:        *socketPath,
		RelayBridgeSocket: resolvedRelayBridgeSocket,
		RepoRoot:          resolvedRepo,
		UIDir:             *uiDir,
		PrefsPath:         workspace.DefaultWorkspacePrefsPath(),
		TriggersPath:      workspace.DefaultWorkspaceTriggersPath(),
		ThreadsDir:        resolvedThreadsDir,
		Demo:              *demo,
		Mode:              modeVal,
		Version:           version,
		Logger:            logger,
	})

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	usr1Ch := make(chan os.Signal, 2)
	signal.Notify(usr1Ch, syscall.SIGUSR1)
	defer signal.Stop(usr1Ch)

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
			logger.Error("preview listen failed", "err", err)
			os.Exit(1)
		}
		ps := &http.Server{
			Handler:           srv.PreviewHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, ps)
		logger.Info("preview server listening", "addr", *previewAddr)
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
			logger.Error("http listen failed", "err", err)
			os.Exit(1)
		}
		hs := &http.Server{
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, hs)
		logger.Info("workspace server listening", "addr", *addr, "mode", modeVal, "demo", *demo, "version", version)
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
			logger.Error("unix socket listen failed", "err", err)
			os.Exit(1)
		}
		us := &http.Server{
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, us)
		logger.Info("workspace unix socket listening", "mode", modeVal, "demo", *demo)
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
			"mode", modeVal,
			"demo", *demo,
			"idle_timeout_s", int(resolvedIdle.Seconds()),
			"version", version,
		)
		go func() {
			if err := fds.Serve(fdListener); err != nil && !errors.Is(err, http.ErrServerClosed) && !(srv.IsDraining() && errors.Is(err, net.ErrClosed)) {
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
					"active_turns", srv.ActiveTurnCount(),
					"pty_sessions", srv.PTYSessions(),
					"browser_sessions", srv.BrowserSessions(),
				)
				continue
			}
			logger.Info("draining workspace server for hot-swap", "version", version)
			srv.SetDraining(true)
			drainShutdown = true
			if fdListener != nil {
				_ = fdListener.Close()
			}
			srv.NotifyRestarting()
			cancel()
		case <-ctx.Done():
			if idleShutdown.Load() {
				logger.Info("workspace server idle timeout reached", "idle_timeout_s", int(resolvedIdle.Seconds()))
			} else {
				logger.Info("shutting down workspace server")
			}
		case err := <-errCh:
			logger.Error("server error", "err", err)
			exitCode = 1
		}
		break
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
	workspace.ReapOrphanViews(0)
	if exitCode != 0 {
		os.Exit(exitCode)
	}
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
