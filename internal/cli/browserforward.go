package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// The forward of `repose browser` is a small repose process of its own
// (DECISIONS I-1962), not a bare `ssh -N -L`. It holds the laptop port,
// and behind it an ssh forward to a private loopback port, so that:
//
//   - it closes itself after browserForwardIdle with no connection, and
//     a project stops holding a laptop port once nobody watches it;
//   - an ssh that died or went half-dead (the laptop slept, the gateway
//     closed the session, the guest's side of the channel is gone) is
//     noticed on the next connection and replaced, while the laptop port
//     and the link in the tab stay the same. A bare `ssh -L` keeps
//     accepting on the laptop and drops every WebSocket with 1006 until
//     its keepalives give up, and after that the port is simply gone
//     (ENG-389).
//
// The process is started detached, in its own session, by `repose
// browser`, and finds its work in browserForwardEnv. It writes the
// forward's record itself once the port is bound, and exits when the
// record goes or names another process, which is how `repose browser
// stop` and a replacing forward end it without a signal to a pid that
// may have been reused.

// browserForwardHelperCmd is the hidden command the forward runs as.
const browserForwardHelperCmd = "__browser-forward"

// browserForwardEnv carries the forward's spec, base64 JSON.
const browserForwardEnv = "REPOSE_BROWSER_FORWARD"

// browserForwardIdle is how long the forward stays with no connection
// before it closes itself. An open viewer tab holds its WebSocket, so
// this counts from the tab closing (or the laptop losing it).
var browserForwardIdle = 10 * time.Minute

// browserForwardProbeAfter: a connection that arrives after this long
// with nothing proven through the ssh first checks the viewer's healthz
// through it, and replaces an ssh that does not answer.
var browserForwardProbeAfter = 15 * time.Second

// browserForwardRestartGap is the least time between two ssh starts for
// a failed probe: a page retrying against a machine that is down costs
// an ssh connection at most this often.
const browserForwardRestartGap = 5 * time.Second

// browserForwardHelperEnv is added to the forward's environment; tests
// set it so the test binary runs the forward (TestMain).
var browserForwardHelperEnv []string

// browserForwardSpec is what the forward process needs.
type browserForwardSpec struct {
	Slug      string        `json:"slug"`
	Dir       string        `json:"dir"` // the config directory the record lives under
	Target    []string      `json:"target"`
	LocalPort int           `json:"local_port"`
	GuestPort int           `json:"guest_port"`
	Idle      time.Duration `json:"idle"`
	ProbeAt   time.Duration `json:"probe_after"`
}

// spawnBrowserForward starts the forward process detached and returns it
// with its captured stderr, which carries the reason when it cannot
// start.
func spawnBrowserForward(spec browserForwardSpec) (*exec.Cmd, interface{ String() string }, error) {
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(exe, browserForwardHelperCmd)
	cmd.Env = append(append(os.Environ(), browserForwardEnv+"="+base64.StdEncoding.EncodeToString(b)), browserForwardHelperEnv...)
	stderr, err := startDetached(cmd)
	if err != nil {
		return nil, nil, err
	}
	return cmd, stderr, nil
}

func newBrowserForwardHelperCmd() *cobra.Command {
	return &cobra.Command{
		Use:    browserForwardHelperCmd,
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := runBrowserForwardFromEnv(cmd.Context()); err != nil {
				return &exitError{code: ExitGeneric, msg: err.Error(), cause: err}
			}
			return nil
		},
	}
}

// runBrowserForwardFromEnv is the forward process: its spec from the
// environment, and the end of its life on SIGTERM or SIGHUP as well as
// on the interrupt Execute already handles.
func runBrowserForwardFromEnv(ctx context.Context) error {
	raw, err := base64.StdEncoding.DecodeString(os.Getenv(browserForwardEnv))
	if err != nil {
		return err
	}
	var spec browserForwardSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return runBrowserForward(ctx, spec)
}

// runBrowserForward binds the laptop port, starts the first ssh (so a
// forward that cannot start says why to the `repose browser` waiting on
// it), records itself, and then serves until it is idle, its record
// goes, or ctx ends. Past the first ssh it writes nothing to stderr: the
// CLI that read it has exited.
func runBrowserForward(ctx context.Context, spec browserForwardSpec) error {
	lns, err := listenLoopbacks(spec.LocalPort)
	if err != nil {
		return err
	}
	defer func() {
		for _, ln := range lns {
			_ = ln.Close()
		}
	}()
	t := &forwardTunnel{target: sshTarget{Args: spec.Target}, guestPort: spec.GuestPort, probeAfter: spec.ProbeAt}
	defer t.stop()
	if err := t.ensure(ctx); err != nil {
		return err
	}
	e := &Env{Dir: spec.Dir}
	me := os.Getpid()
	if err := writeBrowserForward(e, spec.Slug, browserForward{Port: spec.LocalPort, PID: me, Helper: true}); err != nil {
		return err
	}
	defer func() {
		if f, ok := readBrowserForward(e, spec.Slug); ok && f.PID == me {
			_ = os.Remove(browserForwardPath(e, spec.Slug))
		}
	}()

	var active atomic.Int64
	var last atomic.Int64 // unix nanoseconds of the last connection's start or end
	last.Store(time.Now().UnixNano())
	var wg sync.WaitGroup
	for _, ln := range lns {
		wg.Add(1)
		go func(ln net.Listener) {
			defer wg.Done()
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				active.Add(1)
				last.Store(time.Now().UnixNano())
				go func() {
					defer func() {
						last.Store(time.Now().UnixNano())
						active.Add(-1)
					}()
					t.serve(ctx, c)
				}()
			}
		}(ln)
	}

	idle := spec.Idle
	if idle <= 0 {
		idle = browserForwardIdle
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			if f, ok := readBrowserForward(e, spec.Slug); !ok || f.PID != me {
				return nil // stopped, or replaced by another forward
			}
			if active.Load() == 0 && now.Sub(time.Unix(0, last.Load())) >= idle {
				return nil
			}
		}
	}
}

// listenLoopbacks binds port on 127.0.0.1, which must work, and on ::1
// where the laptop has it, so the "localhost" in the link reaches the
// forward whichever loopback the browser tries first.
func listenLoopbacks(port int) ([]net.Listener, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("laptop port %d: %w", port, err)
	}
	lns := []net.Listener{ln}
	if ln6, err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(port))); err == nil {
		lns = append(lns, ln6)
	}
	return lns, nil
}

// forwardTunnel is the ssh behind the forward: one `ssh -N -L` to a
// private loopback port, started when needed and replaced when dead.
type forwardTunnel struct {
	target     sshTarget
	guestPort  int
	probeAfter time.Duration

	mu        sync.Mutex
	cmd       *exec.Cmd
	exited    chan struct{}
	port      int
	started   time.Time
	lastGood  atomic.Int64 // unix nanoseconds the viewer last answered through this ssh
	stderrBuf *lockedBuffer
}

// lockedBuffer is ssh's stderr, read while ssh may still write it.
type lockedBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.b) < 8<<10 {
		l.b = append(l.b, p...)
	}
	return len(p), nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

func (t *forwardTunnel) aliveLocked() bool {
	if t.cmd == nil {
		return false
	}
	select {
	case <-t.exited:
		return false
	default:
		return true
	}
}

// ensure starts the ssh when none runs.
func (t *forwardTunnel) ensure(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.aliveLocked() {
		return nil
	}
	return t.startLocked(ctx)
}

// startLocked starts an ssh forward to a fresh private port and waits
// until that port accepts, or ssh exits, or browserForwardWait passes.
// A port another process took between the pick and ssh's bind is ssh
// exiting at once with ExitOnForwardFailure; it is tried again.
func (t *forwardTunnel) startLocked(ctx context.Context) error {
	t.killLocked()
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		port, err := freePort()
		if err != nil {
			return err
		}
		cmd := exec.Command("ssh", browserForwardArgs(t.target, port, t.guestPort)...)
		stderr := &lockedBuffer{}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, stderr
		setParentDeathSignal(cmd)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("could not run ssh (%v)", err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.cmd, t.exited, t.port, t.stderrBuf, t.started = cmd, exited, port, stderr, time.Now()
		last = t.waitListening(ctx)
		if last == nil {
			t.lastGood.Store(time.Now().UnixNano())
			return nil
		}
		t.killLocked()
		if !errors.Is(last, errSSHExited) {
			return last
		}
	}
	return last
}

var errSSHExited = errors.New("ssh exited")

func (t *forwardTunnel) waitListening(ctx context.Context) error {
	deadline := time.Now().Add(browserForwardWait)
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(t.port))
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.exited:
			if d := sshStderrDetail(t.stderrBuf.String()); d != "" {
				return fmt.Errorf("%w: %s", errSSHExited, d)
			}
			return errSSHExited
		default:
		}
		if c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
			_ = c.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("ssh did not open its forward within %s", browserForwardWait)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (t *forwardTunnel) killLocked() {
	if t.cmd != nil && t.aliveLocked() {
		_ = t.cmd.Process.Kill()
		<-t.exited
	}
	t.cmd, t.exited, t.port = nil, nil, 0
}

func (t *forwardTunnel) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.killLocked()
}

// dialPort returns the private port a new connection goes to, after making
// sure the ssh behind it is alive and, when nothing has come back through
// it for probeAfter, that the viewer still answers through it.
func (t *forwardTunnel) dialPort(ctx context.Context) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.aliveLocked() && time.Since(time.Unix(0, t.lastGood.Load())) >= t.probeAfterOr() {
		// A half-dead ssh still accepts on its port and drops what it
		// accepted; the viewer's healthz through it tells.
		if viewerHealthy(t.port) {
			t.lastGood.Store(time.Now().UnixNano())
		} else if time.Since(t.started) >= browserForwardRestartGap {
			t.killLocked()
		}
	}
	if !t.aliveLocked() {
		if err := t.startLocked(ctx); err != nil {
			return 0, err
		}
	}
	return t.port, nil
}

func (t *forwardTunnel) probeAfterOr() time.Duration {
	if t.probeAfter > 0 {
		return t.probeAfter
	}
	return browserForwardProbeAfter
}

// serve carries one laptop connection through the ssh. A connection that
// gets nothing back marks the ssh unproven, so the next one probes it.
func (t *forwardTunnel) serve(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	port, err := t.dialPort(ctx)
	if err != nil {
		return
	}
	up, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		t.lastGood.Store(0)
		return
	}
	defer func() { _ = up.Close() }()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(up, c)
		// A browser never half-closes: its end is the connection's end.
		_ = up.Close()
		close(done)
	}()
	n, _ := io.Copy(c, up)
	if n > 0 {
		t.lastGood.Store(time.Now().UnixNano())
	} else {
		t.lastGood.Store(0)
	}
	_ = c.Close()
	<-done
}
