package workspace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	systemdListenFDsStart  = 3
	defaultHostedIdleLimit = 30 * time.Minute
	maxIdleCheckInterval   = 30 * time.Second
	minIdleCheckInterval   = 10 * time.Millisecond
)

var (
	// ErrNoSocketActivation is returned when --socket-fd is requested without LISTEN_FDS.
	ErrNoSocketActivation = errors.New("systemd socket activation: LISTEN_FDS is not set")
	// ErrInvalidSocketActivation is returned when LISTEN_FDS or LISTEN_PID is invalid.
	ErrInvalidSocketActivation = errors.New("systemd socket activation: invalid LISTEN_FDS or LISTEN_PID")
)

// ResolveIdleTimeout returns the effective idle shutdown timeout for the given
// mode and CLI flag value. A negative flagVal acts as an "unset" sentinel,
// defaulting to 30m in hosted mode and 0 (disabled) in local mode.
func ResolveIdleTimeout(mode string, flagVal time.Duration) time.Duration {
	if flagVal >= 0 {
		return flagVal
	}
	if strings.EqualFold(strings.TrimSpace(mode), "hosted") {
		return defaultHostedIdleLimit
	}
	return 0
}

// ListenSystemdSocket adopts the first systemd socket-activated file descriptor
// (fd 3) when LISTEN_FDS >= 1 and LISTEN_PID is either empty or matches this
// process. It marks fd 3 close-on-exec, closes the raw fd after net.FileListener
// duplicates it, and clears LISTEN_FDS and LISTEN_PID from the environment so
// child processes never inherit socket activation state.
func ListenSystemdSocket() (net.Listener, error) {
	return listenSystemdSocket(systemdListenFDsStart, os.Getpid())
}

func listenSystemdSocket(fd int, pid int) (net.Listener, error) {
	rawFDs := strings.TrimSpace(os.Getenv("LISTEN_FDS"))
	if rawFDs == "" {
		return nil, ErrNoSocketActivation
	}
	nFDs, err := strconv.Atoi(rawFDs)
	if err != nil || nFDs < 1 {
		return nil, fmt.Errorf("%w: LISTEN_FDS=%q", ErrInvalidSocketActivation, rawFDs)
	}

	rawPID := strings.TrimSpace(os.Getenv("LISTEN_PID"))
	if rawPID != "" {
		listenPID, perr := strconv.Atoi(rawPID)
		if perr != nil || listenPID != pid {
			return nil, fmt.Errorf("%w: LISTEN_PID=%q does not match pid %d", ErrInvalidSocketActivation, rawPID, pid)
		}
	}

	_ = os.Unsetenv("LISTEN_FDS")
	_ = os.Unsetenv("LISTEN_PID")

	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "systemd-socket")
	if f == nil {
		return nil, fmt.Errorf("%w: invalid fd %d", ErrInvalidSocketActivation, fd)
	}
	defer func() { _ = f.Close() }()

	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("systemd socket activation: adopt fd %d: %w", fd, err)
	}
	return ln, nil
}

// IdleTracker tracks active HTTP/SSE/WebSocket requests and the last observed
// activity timestamp so a socket-activated daemon can exit cleanly when idle.
type IdleTracker struct {
	inFlight   atomic.Int64
	lastActive atomic.Int64 // UnixNano
}

// NewIdleTracker constructs an IdleTracker initialized to the current time.
func NewIdleTracker() *IdleTracker {
	t := &IdleTracker{}
	t.Touch()
	return t
}

// Touch records activity at the current instant.
func (t *IdleTracker) Touch() {
	if t == nil {
		return
	}
	t.lastActive.Store(time.Now().UnixNano())
}

// BeginRequest increments the in-flight request counter and updates lastActive.
func (t *IdleTracker) BeginRequest() {
	if t == nil {
		return
	}
	t.inFlight.Add(1)
	t.Touch()
}

// EndRequest updates lastActive and decrements the in-flight request counter.
func (t *IdleTracker) EndRequest() {
	if t == nil {
		return
	}
	t.Touch()
	t.inFlight.Add(-1)
}

// InFlight returns the number of currently active HTTP/SSE/WebSocket requests.
func (t *IdleTracker) InFlight() int64 {
	if t == nil {
		return 0
	}
	return t.inFlight.Load()
}

// IdleFor returns the elapsed duration since the last recorded activity.
func (t *IdleTracker) IdleFor() time.Duration {
	if t == nil {
		return 0
	}
	last := t.lastActive.Load()
	if last == 0 {
		return 0
	}
	d := time.Since(time.Unix(0, last))
	if d < 0 {
		return 0
	}
	return d
}

// Wrap returns an http.Handler middleware that tracks in-flight request
// lifetime (including long-lived SSE and hijacked WebSocket handlers) without
// wrapping http.ResponseWriter.
func (t *IdleTracker) Wrap(next http.Handler) http.Handler {
	if t == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.BeginRequest()
		defer t.EndRequest()
		next.ServeHTTP(w, r)
	})
}

func idleCheckInterval(timeout time.Duration) time.Duration {
	interval := timeout / 4
	if interval > maxIdleCheckInterval {
		interval = maxIdleCheckInterval
	}
	if interval < minIdleCheckInterval {
		interval = minIdleCheckInterval
	}
	return interval
}

// StartIdleWatch starts a background goroutine that invokes cancel once
// inFlight == 0, hasActiveWork() is false, and no activity has occurred for at
// least timeout. A timeout <= 0 disables idle watching.
func (t *IdleTracker) StartIdleWatch(ctx context.Context, cancel context.CancelFunc, timeout time.Duration, hasActiveWork func() bool) {
	if t == nil || cancel == nil || timeout <= 0 {
		return
	}
	t.Touch()
	interval := idleCheckInterval(timeout)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if t.InFlight() > 0 || (hasActiveWork != nil && hasActiveWork()) {
					t.Touch()
					continue
				}
				if t.IdleFor() >= timeout {
					if t.InFlight() == 0 && (hasActiveWork == nil || !hasActiveWork()) && t.IdleFor() >= timeout {
						cancel()
						return
					}
				}
			}
		}
	}()
}

// ActiveTurnCount returns the number of active agent turns or pending mid-turn
// tool approvals in the runner.
func (r *ThreadRunner) ActiveTurnCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	n := len(r.active)
	approvals := len(r.toolApprovals)
	r.mu.Unlock()
	if approvals > n {
		n = approvals
	}
	if acp := r.agyACP.ActiveTurns(); acp > n {
		n = acp
	}
	if acp := r.geminiACP.ActiveTurns(); acp > n {
		n = acp
	}
	if acp := r.opencodeACP.ActiveTurns(); acp > n {
		n = acp
	}
	if codex := r.codexApp.ActiveTurns(); codex > n {
		n = codex
	}
	return n
}

// AgyACPActive reports whether any agy ACP turn is currently executing.
// An idle agy acp server process with zero active turns returns false so
// zero-restart hot-swap can drain safely while preserving session persistence.
func (r *ThreadRunner) AgyACPActive() bool {
	if r == nil || r.agyACP == nil {
		return false
	}
	return r.agyACP.ActiveTurns() > 0
}

// HasActiveTurns reports whether any agent turn or mid-turn tool approval is
// currently active in the runner.
func (r *ThreadRunner) HasActiveTurns() bool {
	return r.ActiveTurnCount() > 0
}

// HasBusyWork reports whether the server has any active work that must NOT be
// interrupted by a hot-swap drain (active agent turns, agy ACP turns, open PTY
// WebSockets, open browser WebSockets, or a live agent login attempt). Idle SSE clients are excluded
// because EventSource reconnects automatically.
func (s *Server) HasBusyWork() bool {
	if s == nil {
		return false
	}
	if s.runner != nil && (s.runner.ActiveTurnCount() > 0 || s.runner.AgyACPActive()) {
		return true
	}
	if s.ptySessions.Load() > 0 || s.browserSessions.Load() > 0 {
		return true
	}
	// A live agent login holds a CLI's sign-in in a tmux pane. A drain or an
	// idle exit would end it under the person; its 15-minute life bounds the
	// wait.
	return s.agentLogins.LiveAttempts() > 0
}

// LiveAgentLogins returns the number of agent login attempts in progress.
func (s *Server) LiveAgentLogins() int {
	if s == nil {
		return 0
	}
	return s.agentLogins.LiveAttempts()
}

// HasActiveWork reports whether the server has any connected SSE subscribers,
// interactive WebSocket sessions, or active background agent turns that must
// prevent idle shutdown.
func (s *Server) HasActiveWork() bool {
	if s == nil {
		return false
	}
	if s.broker != nil && s.broker.ClientCount() > 0 {
		return true
	}
	return s.HasBusyWork()
}

// IdleTracker returns the server's request and activity tracker.
func (s *Server) IdleTracker() *IdleTracker {
	if s == nil {
		return nil
	}
	return s.idle
}

// StartIdleWatch monitors request, SSE/WS, and agent-turn activity and invokes
// cancel once the server has been completely idle for timeout.
func (s *Server) StartIdleWatch(ctx context.Context, cancel context.CancelFunc, timeout time.Duration) {
	if s == nil || s.idle == nil {
		return
	}
	s.idle.StartIdleWatch(ctx, cancel, timeout, s.HasActiveWork)
}
