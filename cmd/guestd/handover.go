package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/guestd"
	"github.com/heracraft/repose/internal/handover"
)

// `systemctl reload guestd` runs `guestd handover` from the guestd on disk,
// which asks the one that runs to start it on the same sockets (DECISIONS
// I-2709). The old process keeps the connector calls that are open until each
// ends. Everything else is the new one's from the moment it serves.

const (
	controlSocket = handover.GuestdSocket
	// drainMax ends a call that never ends, such as a stream somebody forgot.
	drainMax = 15 * time.Minute
)

func handoverMain() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	pid, err := handover.Ask(controlSocket, exe)
	if err != nil {
		return err
	}
	fmt.Printf("guestd is process %d now\n", pid)
	return nil
}

func runWithHandover(ctx context.Context, srv *guestd.Server, log *slog.Logger) error {
	run, end := context.WithCancel(ctx)
	defer end()
	ended := make(chan struct{})
	var runErr error
	go func() { runErr = srv.Run(run); close(ended) }()
	var handing atomic.Bool // this one ends its work for the next guestd

	left := make(chan struct{}) // closed when the work is the next guestd's
	lost := make(chan error, 1) // it was given up, and nobody took it
	var after *handover.Successor
	ctl, err := handover.ListenControl(controlSocket)
	if err != nil {
		log.Warn("no handover: an update restarts guestd", "event", "handover", "result", "no_socket")
	} else {
		defer ctl.Close()
		go ctl.Serve(func(exe string) (int, error) {
			socks, err := srv.Sockets()
			if err != nil {
				return 0, err
			}
			next, err := handover.Start(exe, os.Args[1:], socks)
			if err != nil {
				log.Warn("the next guestd does not run; this one serves on", "event", "handover", "result", "refused")
				return 0, err
			}
			handing.Store(true)
			srv.Leave()
			end()
			<-ended
			if err := next.Go(); err != nil {
				// This one has stopped. systemd starts guestd again, from the disk.
				next.Kill()
				lost <- err
				return 0, err
			}
			if err := errors.Join(handover.Notify("MAINPID="+strconv.Itoa(next.PID())), handover.Barrier(5*time.Second)); err != nil {
				log.Warn("could not tell systemd of the next guestd", "event", "handover", "result", "notify_failed")
			}
			after = next
			close(left)
			return next.PID(), nil
		})
	}

	<-ended
	if !handing.Load() {
		return runErr
	}
	select {
	case err := <-lost:
		return fmt.Errorf("the next guestd did not serve: %w", err)
	case <-left:
	}
	began := time.Now()
	drain, stop := context.WithTimeout(ctx, drainMax)
	defer stop()
	drained := make(chan struct{})
	defer close(drained)
	go func() {
		select {
		case <-after.Gone(controlSocket):
			// Nobody serves. This process ends, calls and all, and systemd starts
			// guestd again: it cannot see that the next one is gone while this one,
			// its parent, lives.
			stop()
		case <-drained:
		}
	}()
	err = srv.Drain(drain)
	log.Info("handed over", "event", "handover", "result", "drained", "cut", err != nil, "ms", time.Since(began).Milliseconds())
	return nil
}
