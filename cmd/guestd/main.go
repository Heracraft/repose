// Command guestd is the repose in-guest daemon. It serves the protocol of
// docs/interfaces/vsock-guestd.md on vsock port 5000 and the agent hook socket
// at /run/repose/hooks.sock, and it has no network listener.
//
// Workstream: docs/workstreams/04-guestd.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/heracraft/repose/internal/guestd"
	"github.com/heracraft/repose/internal/guestd/authshare"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/handover"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/vsockrpc"
)

var version = "dev" // set by -ldflags at release

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "guestd:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			fmt.Println("guestd", version, "protocol", guestd.ProtocolVersion)
			return nil
		case "call":
			return runCall(os.Args[2:])
		case "auth-rebind":
			// hostd's rebind of the Claude login file after a restore on
			// a Mac (DECISIONS I-1666, I-1780): the same swap the keeper
			// makes, a fresh bind beneath the old one, never a moment
			// with the login path unmounted.
			if err := authshare.Swap(sysdep.Paths{}); errors.Is(err, authshare.ErrUnreadable) || errors.Is(err, authshare.ErrNoLoginPath) {
				fmt.Fprintln(os.Stderr, "guestd:", err)
				os.Exit(3) // hostd's script binds the old way
			} else if err != nil {
				return err
			}
			return nil
		case "handover":
			return handoverMain()
		case sample.InboxSubcommand:
			os.Exit(runClaudeInbox(os.Stdin))
		}
	}

	fs := flag.NewFlagSet("guestd", flag.ContinueOnError)
	var (
		devSocket = fs.String("dev-socket", "", "serve the protocol on this unix socket instead of vsock")
		root      = fs.String("root", "", "prefix every path with this directory (tests and development)")
		port      = fs.Uint("vsock-port", uint(vsockrpc.Port), "vsock port to listen on")
		hookSock  = fs.String("hook-socket", "", "override the agent hook socket path")
		logLevel  = fs.String("log-level", "info", "debug, info, warn or error")
	)
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	// A word guestd does not know must not start a second one: it would take the
	// running one's hook socket away (DECISIONS I-2736).
	if fs.NArg() > 0 {
		return fmt.Errorf("unknown command %q", fs.Arg(0))
	}

	// guestd must not compete with the agent for the guest's two to eight
	// vCPUs; one thread is more than it needs (docs/workstreams/04-guestd.md).
	if _, set := os.LookupEnv("GOMAXPROCS"); !set {
		runtime.GOMAXPROCS(1)
	}

	level, err := obs.ParseLevel(*logLevel)
	if err != nil {
		return err
	}
	// Logs go to stderr, the journal in a guest, and to the console its unit
	// names, which hostd captures.
	log := obs.NewLogger(obs.LogOptions{Component: obs.ComponentGuestd, Level: level, Writer: guestd.ConsoleTee(os.Stderr, os.Getenv("REPOSE_GUESTD_CONSOLE"))})

	in, err := handover.FromParent()
	if err != nil {
		return err
	}
	cfg := guestd.Config{
		Root:       *root,
		DevSocket:  *devSocket,
		VsockPort:  uint32(*port),
		HookSocket: *hookSock,
		Log:        log,
	}
	if in != nil {
		// The guestd before this one stops its work first. New reads what it
		// leaves, so it comes after.
		if err := in.Await(); err != nil {
			return err
		}
		cfg.Inherited, cfg.Serving = in.Listeners, in.Serving
	}
	srv, err := guestd.New(cfg)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *devSocket != "" {
		return srv.Run(ctx)
	}
	return runWithHandover(ctx, srv, log)
}
