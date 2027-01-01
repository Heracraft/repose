// Package hostports is guestd's half of opt-in Mac host-localhost port
// sharing over vsock port 5301 (DECISIONS I-2810).
//
// SetHostPorts reconciles loopback TCP listeners inside the guest and
// splices each accepted connection over vsock CID 2 port 5301 to hostd's
// hostportfwd listener. Pure transport, zero application logic.
package hostports

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/vsockrpc"
)

const (
	HostCID          uint32 = 2
	VsockPort        uint32 = 5301
	MaxPorts                = 16
	HandshakeTimeout        = 5 * time.Second
)

// Handler manages active guest loopback listeners forwarded over vsock 5301.
type Handler struct {
	log      *slog.Logger
	dialHost func(ctx context.Context) (net.Conn, error)
	listen   func(network, address string) (net.Listener, error)

	mu        sync.Mutex
	listeners map[uint32]*entry
}

type entry struct {
	hostPort uint32
	lns      []net.Listener
}

// New constructs a host-port forwarding handler.
func New(log *slog.Logger, dialHost func(ctx context.Context) (net.Conn, error)) *Handler {
	if log == nil {
		log = obs.Nop(obs.ComponentGuestd)
	}
	if dialHost == nil {
		dialHost = func(context.Context) (net.Conn, error) {
			return vsockrpc.Dial(HostCID, VsockPort)
		}
	}
	return &Handler{
		log:       log,
		dialHost:  dialHost,
		listen:    net.Listen,
		listeners: make(map[uint32]*entry),
	}
}

// Set replaces the active guest loopback listeners with ports.
// Ports already bound by another guest process are skipped without failing.
func (h *Handler) Set(ports []*guestdv1.HostPort) error {
	if len(ports) > MaxPorts {
		return fmt.Errorf("at most %d host ports are allowed", MaxPorts)
	}
	desired := make(map[uint32]uint32, len(ports))
	for _, p := range ports {
		gp, hp := p.GetGuestPort(), p.GetHostPort()
		if gp < 1024 || gp > 65535 || hp < 1024 || hp > 65535 {
			return fmt.Errorf("ports must be between 1024 and 65535")
		}
		if _, dup := desired[gp]; dup {
			return fmt.Errorf("duplicate guest port %d", gp)
		}
		desired[gp] = hp
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	// Remove listeners no longer requested or whose hostPort target changed.
	for gp, e := range h.listeners {
		if hp, ok := desired[gp]; !ok || hp != e.hostPort {
			for _, ln := range e.lns {
				_ = ln.Close()
			}
			delete(h.listeners, gp)
		}
	}

	// Bind newly requested ports.
	for gp, hp := range desired {
		if _, exists := h.listeners[gp]; exists {
			continue
		}
		var bound []net.Listener
		if ln4, err := h.listen("tcp4", fmt.Sprintf("127.0.0.1:%d", gp)); err == nil {
			bound = append(bound, ln4)
		} else {
			h.log.Warn("host port listener skipped (port in use)", "event", "host_ports", "guest_port", gp, "err", err.Error())
			continue
		}
		if ln6, err := h.listen("tcp6", fmt.Sprintf("[::1]:%d", gp)); err == nil {
			bound = append(bound, ln6)
		}
		h.listeners[gp] = &entry{hostPort: hp, lns: bound}
		for _, ln := range bound {
			go h.serve(ln, hp)
		}
	}
	return nil
}

// Close closes all active loopback listeners.
func (h *Handler) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for gp, e := range h.listeners {
		for _, ln := range e.lns {
			_ = ln.Close()
		}
		delete(h.listeners, gp)
	}
}

func (h *Handler) serve(ln net.Listener, hostPort uint32) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go h.relay(c, hostPort)
	}
}

func (h *Handler) relay(client net.Conn, hostPort uint32) {
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), HandshakeTimeout)
	up, err := h.dialHost(ctx)
	cancel()
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()

	_ = up.SetDeadline(time.Now().Add(HandshakeTimeout))
	if _, err := fmt.Fprintf(up, "CONNECT %d\n", hostPort); err != nil {
		return
	}
	br := bufio.NewReader(up)
	line, err := br.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "OK" {
		return
	}
	_ = up.SetDeadline(time.Time{})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(up, client)
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, br)
		if cw, ok := client.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}
