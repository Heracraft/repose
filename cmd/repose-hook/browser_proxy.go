package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/heracraft/repose/internal/browserproxy"
)

func isBrowserProxy(args []string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	if filepath.Base(args[0]) == "repose-browser-proxy" {
		return args[1:], true
	}
	if len(args) >= 2 && args[1] == "browser-proxy" {
		return args[2:], true
	}
	return nil, false
}

func runBrowserProxy(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("repose-browser-proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		exitIdle = fs.Duration("exit-idle-time", 0, "exit cleanly after this long with no active connections")
		listen   = fs.String("listen", "", "loopback address to listen on when not socket-activated")
	)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	upstream := "127.0.0.1:9225"
	if fs.NArg() > 1 {
		_, _ = fmt.Fprintln(stderr, "usage: repose-browser-proxy [--exit-idle-time DURATION] [--listen ADDR] [UPSTREAM]")
		return 2
	}
	if fs.NArg() == 1 {
		upstream = fs.Arg(0)
	}

	var (
		ln  net.Listener
		err error
	)
	if *listen != "" {
		ln, err = net.Listen("tcp", *listen)
	} else {
		ln, err = browserproxy.SystemdListener()
		if err == nil && ln == nil {
			ln, err = net.Listen("tcp", "127.0.0.1:9224")
		}
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "repose-browser-proxy:", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := browserproxy.New(upstream, *exitIdle)
	if err := srv.Serve(ctx, ln); err != nil {
		_, _ = fmt.Fprintln(stderr, "repose-browser-proxy:", err)
		return 1
	}
	return 0
}
