// Command repose-desktopd runs the local authenticated HTTP + SSE + WebSocket
// sidecar daemon for the Repose Native Desktop App.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/desktopd"
)

var version = "0.1.0-dev"

func configureRuntime() {
	if os.Getenv("GOMAXPROCS") == "" && runtime.NumCPU() > 4 {
		runtime.GOMAXPROCS(4)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(48 << 20)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
}

func main() {
	configureRuntime()
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("repose-desktopd", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		mode          string
		socketPath    string
		listenAddr    string
		addrAlias     string
		workspaceURL   string
		localDir       string
		apiURL         string
		allowedOrigins string
		printEndpoint  bool
		parentPID      int
		parentStdin    bool
		showVersion    bool
	)

	fs.StringVar(&mode, "mode", "auto", `operating mode: "auto", "cloud", "local", or "demo"`)
	fs.StringVar(&socketPath, "socket", desktopd.DefaultSocketPath(), `Unix domain socket path ("" disables Unix socket)`)
	fs.StringVar(&listenAddr, "listen", "", `loopback TCP listen address (default "127.0.0.1:0")`)
	fs.StringVar(&addrAlias, "addr", "", `alias for --listen`)
	fs.StringVar(&workspaceURL, "workspace-url", "", `upstream repose-workspace base URL (local mode)`)
	fs.StringVar(&localDir, "local-dir", "", `local repository directory for embedded workspace server (local mode)`)
	fs.StringVar(&apiURL, "api-url", "", `control-plane API base URL override`)
	fs.StringVar(&allowedOrigins, "allowed-origin", "", `comma-separated extra loopback dev renderer origins allowed for CORS`)
	fs.BoolVar(&printEndpoint, "print-endpoint", false, `write one JSON discovery line to stdout once listeners are bound`)
	fs.IntVar(&parentPID, "parent-pid", 0, `exit cleanly if parent PID disappears`)
	fs.BoolVar(&parentStdin, "parent-stdin", false, `exit cleanly when stdin pipe closes (zero-wakeup parent lifecycle tracking)`)
	fs.BoolVar(&showVersion, "version", false, `print version and exit`)

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if showVersion {
		_, _ = fmt.Fprintf(os.Stdout, "repose-desktopd %s\n", version)
		return 0
	}

	effectiveListen := listenAddr
	if effectiveListen == "" {
		effectiveListen = addrAlias
	}
	if effectiveListen == "" {
		effectiveListen = "127.0.0.1:0"
	}

	rawOrigins := allowedOrigins
	if rawOrigins == "" {
		rawOrigins = os.Getenv("REPOSE_DESKTOPD_ALLOWED_ORIGINS")
	}
	var parsedOrigins []string
	for _, part := range strings.Split(rawOrigins, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parsedOrigins = append(parsedOrigins, trimmed)
		}
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	srv, err := desktopd.NewServer(desktopd.Config{
		Mode:           mode,
		SocketPath:     socketPath,
		ListenAddr:     effectiveListen,
		WorkspaceURL:   workspaceURL,
		LocalDir:       localDir,
		APIURL:         apiURL,
		AllowedOrigins: parsedOrigins,
		Version:        version,
		Logger:         logger,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "repose-desktopd: %v\n", err)
		return 1
	}

	info, err := srv.Start()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "repose-desktopd: %v\n", err)
		return 1
	}

	if printEndpoint {
		if err := desktopd.WriteEndpointLine(os.Stdout, info); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "repose-desktopd: write endpoint: %v\n", err)
			_ = srv.Shutdown(context.Background())
			return 1
		}
		_ = os.Stdout.Sync()
	}

	logger.Info("repose-desktopd ready", "event", "ready", "mode", info.Mode, "addr", info.Addr, "pid", info.PID)

	// Reclaim transient startup allocations back to the OS once initial boot settles.
	go func() {
		time.Sleep(1500 * time.Millisecond)
		runtime.GC()
		debug.FreeOSMemory()
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	parentGone := make(chan struct{})
	if parentStdin {
		go watchParentStdin(parentGone)
	} else if parentPID > 0 {
		go watchParentPID(parentPID, parentGone)
	}

	select {
	case sig := <-sigCh:
		logger.Info("repose-desktopd shutting down", "event", "shutdown", "signal", sig.String())
	case <-parentGone:
		logger.Info("repose-desktopd parent exited, shutting down", "event", "parent_exited", "parent_pid", parentPID)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown error", "event", "shutdown_fail", "err", err.Error())
		return 1
	}
	return 0
}

// watchParentStdin blocks in the kernel until the parent closes its stdin pipe
// (or dies, even via SIGKILL), giving instant teardown with zero timer wakeups.
func watchParentStdin(gone chan<- struct{}) {
	_, _ = io.Copy(io.Discard, os.Stdin)
	close(gone)
}

func watchParentPID(pid int, gone chan<- struct{}) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for range tick.C {
		// On Unix, kill(pid, 0) fails with ESRCH when the process is gone.
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			close(gone)
			return
		}
	}
}
