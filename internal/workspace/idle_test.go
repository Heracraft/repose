package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestResolveIdleTimeout(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		flagVal time.Duration
		want    time.Duration
	}{
		{name: "local unset sentinel", mode: "local", flagVal: -time.Second, want: 0},
		{name: "hosted unset sentinel", mode: "hosted", flagVal: -time.Second, want: 30 * time.Minute},
		{name: "hosted explicit disable", mode: "hosted", flagVal: 0, want: 0},
		{name: "hosted explicit override", mode: "hosted", flagVal: 5 * time.Minute, want: 5 * time.Minute},
		{name: "local explicit override", mode: "local", flagVal: 2 * time.Minute, want: 2 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveIdleTimeout(tc.mode, tc.flagVal); got != tc.want {
				t.Fatalf("ResolveIdleTimeout(%q, %v) = %v, want %v", tc.mode, tc.flagVal, got, tc.want)
			}
		})
	}
}

func TestListenSystemdSocketValidation(t *testing.T) {
	t.Run("missing LISTEN_FDS", func(t *testing.T) {
		t.Setenv("LISTEN_FDS", "")
		t.Setenv("LISTEN_PID", "")
		_, err := listenSystemdSocket(99, os.Getpid())
		if !errors.Is(err, ErrNoSocketActivation) {
			t.Fatalf("expected ErrNoSocketActivation, got %v", err)
		}
	})

	for _, bad := range []string{"0", "-1", "abc"} {
		t.Run("invalid LISTEN_FDS "+bad, func(t *testing.T) {
			t.Setenv("LISTEN_FDS", bad)
			t.Setenv("LISTEN_PID", "")
			_, err := listenSystemdSocket(99, os.Getpid())
			if !errors.Is(err, ErrInvalidSocketActivation) {
				t.Fatalf("expected ErrInvalidSocketActivation for %q, got %v", bad, err)
			}
		})
	}

	t.Run("mismatched LISTEN_PID preserves env", func(t *testing.T) {
		otherPID := strconv.Itoa(os.Getpid() + 99999)
		t.Setenv("LISTEN_FDS", "1")
		t.Setenv("LISTEN_PID", otherPID)
		_, err := listenSystemdSocket(99, os.Getpid())
		if !errors.Is(err, ErrInvalidSocketActivation) {
			t.Fatalf("expected ErrInvalidSocketActivation, got %v", err)
		}
		if os.Getenv("LISTEN_FDS") != "1" || os.Getenv("LISTEN_PID") != otherPID {
			t.Fatalf("expected env vars preserved on PID mismatch, got LISTEN_FDS=%q LISTEN_PID=%q",
				os.Getenv("LISTEN_FDS"), os.Getenv("LISTEN_PID"))
		}
	})

	t.Run("non-numeric LISTEN_PID", func(t *testing.T) {
		t.Setenv("LISTEN_FDS", "1")
		t.Setenv("LISTEN_PID", "not-a-pid")
		_, err := listenSystemdSocket(99, os.Getpid())
		if !errors.Is(err, ErrInvalidSocketActivation) {
			t.Fatalf("expected ErrInvalidSocketActivation, got %v", err)
		}
	})
}

func TestListenSystemdSocketAdoptAndClearEnv(t *testing.T) {
	for _, tc := range []struct {
		name      string
		listenPID string
	}{
		{name: "empty LISTEN_PID", listenPID: ""},
		{name: "matching LISTEN_PID", listenPID: strconv.Itoa(os.Getpid())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sockPath := filepath.Join(t.TempDir(), "workspace.sock")
			origLn, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatalf("listen unix: %v", err)
			}
			defer func() { _ = origLn.Close() }()

			unixLn := origLn.(*net.UnixListener)
			unixLn.SetUnlinkOnClose(false)
			sockFile, err := unixLn.File()
			if err != nil {
				t.Fatalf("unix listener File(): %v", err)
			}
			// Duplicate into a standalone raw fd with no Go finalizer (matching how
			// systemd passes fd 3 to a freshly exec'd process).
			rawFD, err := syscall.Dup(int(sockFile.Fd()))
			_ = sockFile.Close()
			_ = origLn.Close()
			if err != nil {
				t.Fatalf("dup socket fd: %v", err)
			}

			t.Setenv("LISTEN_FDS", "1")
			t.Setenv("LISTEN_PID", tc.listenPID)

			adopted, err := listenSystemdSocket(rawFD, os.Getpid())
			if err != nil {
				_ = syscall.Close(rawFD)
				t.Fatalf("listenSystemdSocket failed: %v", err)
			}
			defer func() { _ = adopted.Close() }()

			if v := os.Getenv("LISTEN_FDS"); v != "" {
				t.Fatalf("LISTEN_FDS not cleared: %q", v)
			}
			if v := os.Getenv("LISTEN_PID"); v != "" {
				t.Fatalf("LISTEN_PID not cleared: %q", v)
			}

			// Verify HTTP requests succeed over the adopted Unix listener.
			srv := NewServer(Config{
				HomeDir:  t.TempDir(),
				RepoRoot: t.TempDir(),
				Mode:     "hosted",
				Demo:     false,
			})
			defer srv.Close()

			hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
			go func() { _ = hs.Serve(adopted) }()
			defer func() { _ = hs.Close() }()

			client := unixHTTPClient(sockPath)
			resp, err := client.Get("http://unix/api/v1/health")
			if err != nil {
				t.Fatalf("GET /api/v1/health over adopted socket: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			var health HealthResponse
			if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
				t.Fatalf("decode health: %v", err)
			}
			if !health.OK || health.Mode != "hosted" || health.PreviewOrigin != "" {
				t.Fatalf("unexpected health response: %+v", health)
			}
		})
	}
}

func TestIdleTrackerShutsDownWhenQuiet(t *testing.T) {
	tracker := NewIdleTracker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Timeout <= 0 must be a no-op.
	tracker.StartIdleWatch(ctx, cancel, 0, nil)
	select {
	case <-ctx.Done():
		t.Fatal("timeout=0 unexpectedly cancelled context")
	case <-time.After(30 * time.Millisecond):
	}

	// Positive timeout cancels once quiet.
	start := time.Now()
	tracker.StartIdleWatch(ctx, cancel, 60*time.Millisecond, func() bool { return false })
	select {
	case <-ctx.Done():
		if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
			t.Fatalf("cancelled too early after %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle watcher did not cancel context when quiet")
	}
}

func TestIdleTrackerDoesNotShutDownDuringHTTPRequest(t *testing.T) {
	tracker := NewIdleTracker()
	entered := make(chan struct{})
	release := make(chan struct{})

	h := tracker.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	ts := httptest.NewServer(h)
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker.StartIdleWatch(ctx, cancel, 60*time.Millisecond, nil)

	reqDone := make(chan error, 1)
	go func() {
		resp, err := ts.Client().Get(ts.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
		reqDone <- err
	}()

	<-entered
	if tracker.InFlight() != 1 {
		t.Fatalf("inFlight = %d, want 1", tracker.InFlight())
	}

	// Hold request open for >3x idle timeout; context must remain active.
	select {
	case <-ctx.Done():
		t.Fatal("idle watcher cancelled while HTTP request was in flight")
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	if err := <-reqDone; err != nil {
		t.Fatalf("request error: %v", err)
	}
	if tracker.InFlight() != 0 {
		t.Fatalf("inFlight = %d after completion, want 0", tracker.InFlight())
	}

	// Once quiet, watcher cancels promptly.
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle watcher did not cancel after HTTP request finished")
	}
}

func TestIdleTrackerDoesNotShutDownDuringSSEStream(t *testing.T) {
	srv := NewServer(Config{
		HomeDir:  t.TempDir(),
		RepoRoot: t.TempDir(),
		Mode:     "hosted",
		Demo:     false,
	})
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	srv.StartIdleWatch(watchCtx, watchCancel, 60*time.Millisecond)

	sseCtx, sseCancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("open SSE stream: %v", err)
	}
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": connected") {
		_ = resp.Body.Close()
		sseCancel()
		t.Fatalf("expected SSE connected comment, got %q (err=%v)", line, err)
	}

	if !srv.HasActiveWork() {
		t.Fatal("expected HasActiveWork() == true while SSE client is connected")
	}

	select {
	case <-watchCtx.Done():
		t.Fatal("idle watcher cancelled while SSE stream was open")
	case <-time.After(200 * time.Millisecond):
	}

	// Disconnect SSE client and confirm shutdown happens after idle timeout.
	sseCancel()
	_ = resp.Body.Close()

	select {
	case <-watchCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle watcher did not cancel after SSE client disconnected")
	}
}

func TestIdleTrackerDoesNotShutDownDuringActiveTurn(t *testing.T) {
	srv := NewServer(Config{
		HomeDir:  t.TempDir(),
		RepoRoot: t.TempDir(),
		Mode:     "hosted",
		Demo:     false,
	})
	defer srv.Close()

	key := threadKey(srv.fleet.LocalSlug(), "thr-active-test")
	srv.runner.mu.Lock()
	srv.runner.active[key] = &activeRun{cancel: func() {}, turnID: "turn-1"}
	srv.runner.mu.Unlock()

	if !srv.runner.HasActiveTurns() || !srv.HasActiveWork() {
		t.Fatal("expected HasActiveTurns() and HasActiveWork() to be true")
	}

	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	srv.StartIdleWatch(watchCtx, watchCancel, 80*time.Millisecond)

	// Stay active across >3x idle timeout; watcher must NOT cancel.
	select {
	case <-watchCtx.Done():
		t.Fatal("idle watcher cancelled while agent turn was active")
	case <-time.After(250 * time.Millisecond):
	}

	// Complete the active turn and verify the daemon waits the full idle window
	// before cancelling (i.e. does not cancel immediately from stale lastActive).
	finishedAt := time.Now()
	srv.runner.mu.Lock()
	delete(srv.runner.active, key)
	srv.runner.mu.Unlock()

	if srv.runner.HasActiveTurns() || srv.HasActiveWork() {
		t.Fatal("expected HasActiveTurns() and HasActiveWork() to be false after turn cleared")
	}

	select {
	case <-watchCtx.Done():
		if elapsed := time.Since(finishedAt); elapsed < 50*time.Millisecond {
			t.Fatalf("cancelled too quickly after active turn ended (%v); expected fresh idle window", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle watcher did not cancel after active turn completed")
	}
}

func TestHostedModeDisablesDefaultPreviewPort(t *testing.T) {
	srv := NewServer(Config{
		HomeDir:  t.TempDir(),
		RepoRoot: t.TempDir(),
		Mode:     "hosted",
		Demo:     false,
	})
	defer srv.Close()

	if srv.cfg.PreviewAddr != "" {
		t.Fatalf("hosted mode PreviewAddr = %q, want empty", srv.cfg.PreviewAddr)
	}
	if srv.cfg.PreviewOrigin != "" {
		t.Fatalf("hosted mode PreviewOrigin = %q, want empty", srv.cfg.PreviewOrigin)
	}
	if srv.previewPort != 0 {
		t.Fatalf("hosted mode previewPort = %d, want 0", srv.previewPort)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", rec.Code)
	}
	var health HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if !health.OK || health.Mode != "hosted" || health.PreviewOrigin != "" {
		t.Fatalf("unexpected hosted health: %+v", health)
	}
}

func TestSocketFDZeroTCPPortsAndIdleExitEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary build in -short mode")
	}

	binPath := filepath.Join(t.TempDir(), "repose-workspace")
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/repose-workspace")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build cmd/repose-workspace failed: %v\n%s", err, out)
	}

	// 1. Fail fast when --socket-fd is set without LISTEN_FDS.
	failCmd := exec.Command(binPath, "--mode=hosted", "--socket-fd", "--addr=", "--preview-addr=")
	failCmd.Env = filteredEnv("LISTEN_FDS", "LISTEN_PID")
	if err := failCmd.Run(); err == nil {
		t.Fatal("expected non-zero exit when --socket-fd is passed without LISTEN_FDS")
	}

	// 2. Socket activation on exact fd 3 (via ExtraFiles), matching LISTEN_PID,
	//    zero TCP listening ports, hosted demo=false default, and clean idle exit.
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "workspace.sock")
	origLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = origLn.Close() }()

	sockFile, err := origLn.(*net.UnixListener).File()
	if err != nil {
		t.Fatalf("listener File(): %v", err)
	}
	defer func() { _ = sockFile.Close() }()

	// Launch via `sh -c 'LISTEN_PID=$$ exec ...'` so LISTEN_PID matches the exact
	// PID of repose-workspace and ExtraFiles[0] arrives at fd 3. Pass an isolated
	// relay bridge socket inside tmpDir so running `go test` on a live repose
	// machine never touches /run/repose/workspace/relay.sock (DECISIONS I-2588).
	relaySockPath := filepath.Join(tmpDir, "relay.sock")
	child := exec.Command("sh", "-c",
		`LISTEN_PID=$$ exec "$0" --mode=hosted --socket-fd --addr= --preview-addr= --idle-timeout=300ms --repo="$1" --relay-bridge-socket="$2"`,
		binPath, tmpDir, relaySockPath,
	)
	child.ExtraFiles = []*os.File{sockFile}
	child.Env = append(filteredEnv("LISTEN_FDS", "LISTEN_PID", "HOME", "PATH"),
		"HOME="+tmpDir,
		"PATH=/usr/bin:/bin",
		"LISTEN_FDS=1",
	)
	var stderrBuf strings.Builder
	child.Stderr = &stderrBuf

	if err := child.Start(); err != nil {
		t.Fatalf("start repose-workspace: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- child.Wait() }()

	// Poll /api/v1/health over the Unix socket until ready.
	client := unixHTTPClient(sockPath)
	var health HealthResponse
	ready := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, gerr := client.Get("http://unix/api/v1/health")
		if gerr == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && json.Unmarshal(body, &health) == nil {
				ready = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		_ = child.Process.Kill()
		t.Fatalf("repose-workspace did not become ready on socket-fd; stderr:\n%s", stderrBuf.String())
	}
	if !health.OK || health.Mode != "hosted" || health.PreviewOrigin != "" {
		_ = child.Process.Kill()
		t.Fatalf("unexpected health response: %+v", health)
	}

	// Verify --demo defaulted to false in hosted mode (only 1 local machine in fleet).
	fleetResp, err := client.Get("http://unix/api/v1/fleet")
	if err != nil {
		_ = child.Process.Kill()
		t.Fatalf("GET /api/v1/fleet: %v", err)
	}
	var fleet FleetResponse
	if err := json.NewDecoder(fleetResp.Body).Decode(&fleet); err != nil {
		_ = fleetResp.Body.Close()
		_ = child.Process.Kill()
		t.Fatalf("decode fleet: %v", err)
	}
	_ = fleetResp.Body.Close()
	if len(fleet.Machines) != 1 || !fleet.Machines[0].IsLocal {
		_ = child.Process.Kill()
		t.Fatalf("expected 1 local machine with demo=false in hosted mode, got %d machines", len(fleet.Machines))
	}

	// Verify ZERO TCP listening sockets are held by the child process.
	tcpPorts, err := processListeningTCPPorts(child.Process.Pid)
	if err != nil {
		_ = child.Process.Kill()
		t.Fatalf("inspect listening TCP ports: %v", err)
	}
	if len(tcpPorts) != 0 {
		_ = child.Process.Kill()
		t.Fatalf("expected 0 TCP listening ports with --addr= --preview-addr=, found %v", tcpPorts)
	}

	// Wait for clean idle shutdown (exit code 0).
	select {
	case werr := <-waitCh:
		if werr != nil {
			t.Fatalf("expected clean exit 0 on idle timeout, got %v\nstderr:\n%s", werr, stderrBuf.String())
		}
	case <-time.After(5 * time.Second):
		_ = child.Process.Kill()
		t.Fatalf("repose-workspace did not exit after idle timeout\nstderr:\n%s", stderrBuf.String())
	}
}

func unixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func filteredEnv(drop ...string) []string {
	skip := make(map[string]bool, len(drop))
	for _, k := range drop {
		skip[k] = true
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !skip[k] {
			out = append(out, kv)
		}
	}
	return out
}

// processListeningTCPPorts returns any TCP listening ports currently owned by pid
// by correlating /proc/<pid>/fd socket inodes with /proc/<pid>/net/tcp{,6}.
func processListeningTCPPorts(pid int) ([]int, error) {
	fdDir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	inodes := make(map[string]bool)
	for _, e := range entries {
		target, lerr := os.Readlink(filepath.Join(fdDir, e.Name()))
		if lerr != nil {
			continue
		}
		if strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
			inode := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
			inodes[inode] = true
		}
	}

	var ports []int
	for _, table := range []string{"tcp", "tcp6"} {
		data, rerr := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, table))
		if rerr != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		for _, line := range lines[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			// State 0A is TCP_LISTEN.
			if fields[3] != "0A" {
				continue
			}
			if !inodes[fields[9]] {
				continue
			}
			_, hexPort, ok := strings.Cut(fields[1], ":")
			if !ok {
				continue
			}
			if p, perr := strconv.ParseInt(hexPort, 16, 32); perr == nil {
				ports = append(ports, int(p))
			}
		}
	}
	return ports, nil
}
