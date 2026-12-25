package connectors

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"

	"github.com/heracraft/repose/internal/handover"
)

// A guestd that is replaced hands its listeners on and keeps the calls it has
// open until each ends (DECISIONS I-2709): an upload to S3 or a long MCP call
// does not end because repose has a new version.
type handed struct {
	mu        sync.Mutex
	from      map[string]net.Listener // by address, from the guestd before this one
	listeners map[string]*net.TCPListener
	servers   []*http.Server
	over      bool
	tunnels   sync.WaitGroup // CONNECT tunnels, which http.Server forgets
}

// socketName is a listener's name between two guestds.
func socketName(addr string) string { return "connectors " + addr }

// Inherit gives this handler the listeners of the guestd before it.
func (h *Handler) Inherit(all map[string]net.Listener) {
	h.handed.mu.Lock()
	defer h.handed.mu.Unlock()
	h.handed.from = make(map[string]net.Listener)
	for _, addr := range loopbacks {
		if ln := all[socketName(addr)]; ln != nil {
			h.handed.from[addr] = ln
		}
	}
}

func (h *Handler) inherited(addr string) net.Listener {
	h.handed.mu.Lock()
	defer h.handed.mu.Unlock()
	ln := h.handed.from[addr]
	delete(h.handed.from, addr) // should it fail, the next try makes its own
	return ln
}

func (h *Handler) serving(ln net.Listener, srv *http.Server) {
	h.handed.mu.Lock()
	defer h.handed.mu.Unlock()
	h.handed.servers = append(h.handed.servers, srv)
	if t, ok := ln.(*net.TCPListener); ok {
		if h.handed.listeners == nil {
			h.handed.listeners = make(map[string]*net.TCPListener)
		}
		if host, _, err := net.SplitHostPort(t.Addr().String()); err == nil {
			h.handed.listeners[host] = t
		}
	}
}

func (h *Handler) handedOver() bool {
	h.handed.mu.Lock()
	defer h.handed.mu.Unlock()
	return h.handed.over
}

// Sockets are the listeners for the next guestd.
func (h *Handler) Sockets() ([]handover.Socket, error) {
	h.handed.mu.Lock()
	defer h.handed.mu.Unlock()
	var out []handover.Socket
	for addr, ln := range h.handed.listeners {
		sock, err := handover.Pass(socketName(addr), ln)
		if err != nil {
			for _, s := range out {
				_ = s.File.Close()
			}
			return nil, err
		}
		out = append(out, sock)
	}
	return out, nil
}

// HandOver says that the listeners are the next guestd's: the end of this one's
// work does not end its open calls.
func (h *Handler) HandOver() {
	h.handed.mu.Lock()
	h.handed.over = true
	h.handed.mu.Unlock()
}

// Drain returns when the calls that are open have ended, or with ctx.
func (h *Handler) Drain(ctx context.Context) error {
	h.handed.mu.Lock()
	servers := h.handed.servers
	h.handed.mu.Unlock()
	errs := make([]error, 0, len(servers)+1)
	for _, srv := range servers {
		errs = append(errs, srv.Shutdown(ctx))
	}
	done := make(chan struct{})
	go func() { h.handed.tunnels.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		errs = append(errs, ctx.Err())
	}
	return errors.Join(errs...)
}
