package workspace_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	gworkspace "github.com/heracraft/repose/internal/guestd/workspace"
	"github.com/heracraft/repose/internal/testagents"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

type builtBinaries struct {
	vA            string
	vASHA         string
	vB            string
	vBSHA         string
	vBadSelfcheck string
	vBadSHA       string
	vCrashSocket  string
	vCrashSHA     string
	dir           string
}

var (
	binsOnce sync.Once
	bins     builtBinaries
	binsErr  error
)

func getBinaries(t *testing.T) builtBinaries {
	t.Helper()
	binsOnce.Do(func() {
		dir, err := os.MkdirTemp("", "repose-ws-swap-bins-*")
		if err != nil {
			binsErr = err
			return
		}
		bins.dir = dir

		repoRoot, err := findRepoRoot()
		if err != nil {
			binsErr = err
			return
		}

		// Build real repose-workspace binaries vA and vB.
		bins.vA = filepath.Join(dir, "repose-workspace-vA")
		if err := buildGoBin(repoRoot, "./cmd/repose-workspace", bins.vA, "-ldflags", "-X main.version=2026.12.11.1"); err != nil {
			binsErr = fmt.Errorf("build vA: %w", err)
			return
		}
		bins.vASHA = mustSHA(bins.vA)

		bins.vB = filepath.Join(dir, "repose-workspace-vB")
		if err := buildGoBin(repoRoot, "./cmd/repose-workspace", bins.vB, "-ldflags", "-X main.version=2026.12.11.2"); err != nil {
			binsErr = fmt.Errorf("build vB: %w", err)
			return
		}
		bins.vBSHA = mustSHA(bins.vB)

		// Build vBadSelfcheck (real ELF for current arch; --selfcheck exits 1).
		badSrcDir := filepath.Join(dir, "badselfcheck")
		_ = os.MkdirAll(badSrcDir, 0o755)
		_ = os.WriteFile(filepath.Join(badSrcDir, "main.go"), []byte(`package main
import (
	"fmt"
	"os"
)
func main() {
	for _, a := range os.Args[1:] {
		if a == "--selfcheck" {
			fmt.Fprintln(os.Stderr, "broken invariant")
			os.Exit(1)
		}
	}
	os.Exit(0)
}
`), 0o644)
		bins.vBadSelfcheck = filepath.Join(dir, "repose-workspace-badselfcheck")
		if err := buildGoBin(repoRoot, filepath.Join(badSrcDir, "main.go"), bins.vBadSelfcheck); err != nil {
			binsErr = fmt.Errorf("build vBadSelfcheck: %w", err)
			return
		}
		bins.vBadSHA = mustSHA(bins.vBadSelfcheck)

		// Build vCrashOnSocket (passes --selfcheck, crashes immediately on --socket-fd).
		crashSrcDir := filepath.Join(dir, "crashsocket")
		_ = os.MkdirAll(crashSrcDir, 0o755)
		_ = os.WriteFile(filepath.Join(crashSrcDir, "main.go"), []byte(`package main
import (
	"fmt"
	"os"
)
func main() {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			fmt.Println("repose-workspace 2026.12.11.9")
			os.Exit(0)
		}
		if a == "--selfcheck" {
			fmt.Println("repose-workspace 2026.12.11.9 ok")
			os.Exit(0)
		}
	}
	fmt.Fprintln(os.Stderr, "crash on socket activation")
	os.Exit(1)
}
`), 0o644)
		bins.vCrashSocket = filepath.Join(dir, "repose-workspace-crashsocket")
		if err := buildGoBin(repoRoot, filepath.Join(crashSrcDir, "main.go"), bins.vCrashSocket); err != nil {
			binsErr = fmt.Errorf("build vCrashOnSocket: %w", err)
			return
		}
		bins.vCrashSHA = mustSHA(bins.vCrashSocket)
	})
	if binsErr != nil {
		t.Fatalf("build test binaries: %v", binsErr)
	}
	return bins
}

func TestMain(m *testing.M) {
	code := testagents.Run(m)
	if bins.dir != "" {
		_ = os.RemoveAll(bins.dir)
	}
	os.Exit(code)
}

func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd, nil
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			return "", errors.New("go.mod not found")
		}
		wd = parent
	}
}

func buildGoBin(repoRoot, target, out string, extra ...string) error {
	args := []string{"build"}
	args = append(args, extra...)
	args = append(args, "-o", out, target)
	cmd := exec.Command("go", args...)
	cmd.Dir = repoRoot
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return nil
}

func mustSHA(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// socketActivator simulates systemd's repose-workspace.socket + repose-workspace.service
// over a real Unix domain socket. The listening socket stays open continuously
// across daemon exits and restarts, passing a duped fd 3 (LISTEN_FDS=1) to each
// spawned binary at binPath.
type socketActivator struct {
	t        *testing.T
	binPath  string
	sockPath string
	homeDir  string
	repoDir  string
	ln       *net.UnixListener

	mu          sync.Mutex
	cmd         *exec.Cmd
	pid         int
	pgids       []int
	doneCh      chan struct{}
	lastExitErr error
	spawnCount  int
	stopCount   int
	resetCount  int
	stderr      bytes.Buffer
}

func newSocketActivator(t *testing.T, binPath, sockPath string) *socketActivator {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(sockPath)
	rawLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	uln := rawLn.(*net.UnixListener)
	uln.SetUnlinkOnClose(false)

	a := &socketActivator{
		t:        t,
		binPath:  binPath,
		sockPath: sockPath,
		homeDir:  t.TempDir(),
		repoDir:  t.TempDir(),
		ln:       uln,
	}
	t.Cleanup(func() {
		_ = a.Stop(context.Background())
		a.mu.Lock()
		pgids := append([]int(nil), a.pgids...)
		a.mu.Unlock()
		for _, pgid := range pgids {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		_ = a.ln.Close()
		_ = os.Remove(sockPath)
	})
	return a
}

func (a *socketActivator) Start() (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cmd != nil {
		return a.pid, nil
	}
	f, err := a.ln.File()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(a.binPath,
		"--mode=hosted",
		"--demo=false",
		"--socket-fd",
		"--addr=",
		"--preview-addr=",
		"--idle-timeout=30m",
		"--repo="+a.repoDir,
		"--relay-bridge-socket="+filepath.Join(filepath.Dir(a.sockPath), "relay.sock"),
	)
	cmd.ExtraFiles = []*os.File{f} // fd 3
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + a.homeDir,
		"TMUX_TMPDIR=" + filepath.Join(a.homeDir, "tmux-none"),
		"LISTEN_FDS=1",
		"LISTEN_PID=",
	}
	a.stderr.Reset()
	cmd.Stderr = &a.stderr
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return 0, err
	}
	_ = f.Close() // child has its own dup of fd 3; parent keeps a.ln open

	doneCh := make(chan struct{})
	pid := cmd.Process.Pid
	a.cmd = cmd
	a.pid = pid
	a.pgids = append(a.pgids, pid)
	a.doneCh = doneCh
	a.spawnCount++

	go func(c *exec.Cmd, ch chan struct{}) {
		werr := c.Wait()
		a.mu.Lock()
		if a.cmd == c {
			a.cmd = nil
			a.pid = 0
			a.lastExitErr = werr
		}
		a.mu.Unlock()
		close(ch)
	}(cmd, doneCh)

	return pid, nil
}

func (a *socketActivator) State(_ context.Context) (string, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cmd != nil && a.pid > 0 {
		return "active", a.pid, nil
	}
	return "inactive", 0, nil
}

func (a *socketActivator) Stop(_ context.Context) error {
	a.mu.Lock()
	a.stopCount++
	cmd := a.cmd
	ch := a.doneCh
	a.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-ch
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	return nil
}

func (a *socketActivator) ResetFailed(_ context.Context) error {
	a.mu.Lock()
	a.resetCount++
	a.mu.Unlock()
	return nil
}

func (a *socketActivator) DialSocket(ctx context.Context, _, _ string) (net.Conn, error) {
	if _, err := a.Start(); err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", a.sockPath)
}

func (a *socketActivator) Spawns() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spawnCount
}

func (a *socketActivator) Stops() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopCount
}

func (a *socketActivator) PID() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pid
}

func (a *socketActivator) WaitReady(t *testing.T, wantVersion string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tr := &http.Transport{
			DialContext:       a.DialSocket,
			DisableKeepAlives: true,
		}
		client := &http.Client{Transport: tr, Timeout: 1 * time.Second}
		resp, err := client.Get("http://unix/api/v1/health")
		if err == nil {
			var h struct {
				OK                  bool   `json:"ok"`
				Version             string `json:"version"`
				SupportsDrainSignal bool   `json:"supports_drain_signal"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&h)
			_ = resp.Body.Close()
			tr.CloseIdleConnections()
			if resp.StatusCode == http.StatusOK && h.OK && (wantVersion == "" || h.Version == wantVersion) {
				return a.PID()
			}
		}
		tr.CloseIdleConnections()
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("daemon did not become ready (wantVersion=%q), stderr=%s", wantVersion, a.stderr.String())
	return 0
}

func runLocalAsDev(ctx context.Context, argv []string) (sysdep.RunResult, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	res := sysdep.RunResult{Stdout: out.Bytes(), Stderr: errBuf.Bytes()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		res.ExitCode = 0
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	default:
		return res, err
	}
	return res, nil
}

func stageBinary(t *testing.T, s *gworkspace.Swapper, binPath, version, sha, transferID string) *guestdv1.StageWorkspaceBinaryResult {
	t.Helper()
	data, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	total := uint64(len(data))
	var last *guestdv1.StageWorkspaceBinaryResult
	for off := 0; off < len(data); off += workspaceupdate.MaxChunkBytes {
		end := off + workspaceupdate.MaxChunkBytes
		if end > len(data) {
			end = len(data)
		}
		final := end == len(data)
		res, err := s.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
			TransferId: transferID,
			Version:    version,
			Sha256:     sha,
			TotalBytes: total,
			Offset:     uint64(off),
			Data:       data[off:end],
			Final:      final,
		})
		if err != nil {
			t.Fatalf("Stage offset=%d final=%v: %v", off, final, err)
		}
		last = res
	}
	return last
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func newTestSwapper(t *testing.T, root string, act *socketActivator, mutate func(*gworkspace.Config)) *gworkspace.Swapper {
	t.Helper()
	paths := sysdep.Paths{Root: root, Erofs: true}
	_ = os.MkdirAll(paths.RWMount(), 0o755)
	_ = os.MkdirAll(paths.RunDir(), 0o755)
	cfg := gworkspace.Config{
		Paths:              paths,
		RunAsDev:           runLocalAsDev,
		PollInterval:       20 * time.Millisecond,
		RaceCheckAfter:     200 * time.Millisecond,
		HealthRetryEvery:   40 * time.Millisecond,
		HealthTimeout:      4 * time.Second,
		HealthProbeTimeout: 2 * time.Second,
		SelfcheckTimeout:   5 * time.Second,
	}
	if act != nil {
		cfg.SocketPath = act.sockPath
		cfg.ServiceState = act.State
		cfg.StopService = act.Stop
		cfg.ResetFailed = act.ResetFailed
		cfg.DialSocket = act.DialSocket
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return gworkspace.New(cfg)
}

// TestActiveHotSwapRealBinariesAndSSEDrain exercises a real compiled vA -> vB
// hot-swap over a real Unix socket with simulated systemd socket activation,
// SIGUSR1 graceful drain, and a live SSE client receiving daemon.restarting.
func TestActiveHotSwapRealBinariesAndSSEDrain(t *testing.T) {
	b := getBinaries(t)
	root := t.TempDir()
	binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
	sockPath := filepath.Join(t.TempDir(), "ws.sock")
	copyFile(t, b.vA, binPath)

	act := newSocketActivator(t, binPath, sockPath)
	oldPID := act.WaitReady(t, "2026.12.11.1")

	swapper := newTestSwapper(t, root, act, nil)

	// Verify Info() caches version + sha256 and writes cache file.
	ver, sha := swapper.Info()
	if ver != "2026.12.11.1" || sha != b.vASHA {
		t.Fatalf("Info() = (%q, %q), want (2026.12.11.1, %s)", ver, sha, b.vASHA)
	}
	if _, err := os.Stat(filepath.Join(root, "run", "repose", "workspace-binary.json")); err != nil {
		t.Fatalf("cache file missing: %v", err)
	}

	// Open a real SSE stream against vA before swapping.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer sseCancel()
	sseTr := &http.Transport{DialContext: act.DialSocket}
	defer sseTr.CloseIdleConnections()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, "http://unix/api/v1/events/stream", nil)
	sseResp, err := (&http.Client{Transport: sseTr}).Do(sseReq)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	sseLines := make(chan string, 64)
	sseErrCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			sseLines <- sc.Text()
		}
		sseErrCh <- sc.Err()
		close(sseLines)
	}()

	// Wait for initial ": connected" line so SSE client is registered.
	select {
	case line := <-sseLines:
		if !strings.Contains(line, "connected") {
			t.Fatalf("unexpected first SSE line: %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE connected")
	}

	// Stage vB in 256 KiB chunks.
	stRes := stageBinary(t, swapper, b.vB, "2026.12.11.2", b.vBSHA, "tx-1")
	if !stRes.GetVerified() {
		t.Fatalf("expected verified=true, got %+v", stRes)
	}

	// Swap active daemon from vA to vB.
	swRes, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version:       "2026.12.11.2",
		Sha256:        b.vBSHA,
		DrainTimeoutS: 5,
	})
	if err != nil {
		t.Fatalf("Swap failed: %v", err)
	}
	if swRes.GetState() != gworkspace.StateSwapped || swRes.GetActiveVersion() != "2026.12.11.2" || swRes.GetActiveSha256() != b.vBSHA {
		t.Fatalf("unexpected Swap result: %+v", swRes)
	}
	newPID := act.PID()
	if newPID == 0 || newPID == oldPID {
		t.Fatalf("expected new PID != %d, got %d", oldPID, newPID)
	}
	if act.Stops() != 0 {
		t.Fatalf("expected SIGUSR1 drain (0 systemctl stops), got %d stops", act.Stops())
	}

	// Verify SSE client received daemon.restarting and closed cleanly.
	gotRestarting := false
	sseTimeout := time.After(3 * time.Second)
	for {
		select {
		case line, ok := <-sseLines:
			if !ok {
				if err := <-sseErrCh; err != nil {
					t.Fatalf("SSE ended with error: %v", err)
				}
				goto sseChecked
			}
			if strings.Contains(line, "daemon.restarting") {
				gotRestarting = true
			}
		case <-sseTimeout:
			t.Fatal("timed out waiting for SSE stream to close after SIGUSR1")
		}
	}
sseChecked:
	if !gotRestarting {
		t.Fatal("SSE client did not receive daemon.restarting event")
	}

	// Verify staging/backup files are cleaned up.
	for _, leftover := range []string{".repose-workspace.stage", ".repose-workspace.prev", ".repose-workspace.stage.bak"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(binPath), leftover)); !os.IsNotExist(err) {
			t.Fatalf("leftover file %s still exists", leftover)
		}
	}

	// Verify Info() updated to vB and idempotent Swap / Stage short-circuit.
	ver2, sha2 := swapper.Info()
	if ver2 != "2026.12.11.2" || sha2 != b.vBSHA {
		t.Fatalf("Info() after swap = (%q, %q), want (2026.12.11.2, %s)", ver2, sha2, b.vBSHA)
	}
	again, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version: "2026.12.11.2",
		Sha256:  b.vBSHA,
	})
	if err != nil || again.GetState() != gworkspace.StateAlreadyCurrent {
		t.Fatalf("idempotent Swap = (%+v, %v), want already_current", again, err)
	}
	shortStage, err := swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
		TransferId: "tx-dup",
		Version:    "2026.12.11.2",
		Sha256:     b.vBSHA,
		TotalBytes: 1234,
		Offset:     0,
		Data:       []byte("ignored"),
		Final:      false,
	})
	if err != nil || !shortStage.GetVerified() {
		t.Fatalf("idempotent Stage = (%+v, %v), want verified=true", shortStage, err)
	}
}

// TestInactiveServiceSwapPreservesZeroRAM verifies that swapping when
// repose-workspace.service is inactive replaces the binary on disk without
// starting the daemon, and the first later activation boots vB.
func TestInactiveServiceSwapPreservesZeroRAM(t *testing.T) {
	b := getBinaries(t)
	root := t.TempDir()
	binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
	sockPath := filepath.Join(t.TempDir(), "ws.sock")
	copyFile(t, b.vA, binPath)

	act := newSocketActivator(t, binPath, sockPath)
	swapper := newTestSwapper(t, root, act, nil)

	stageBinary(t, swapper, b.vB, "2026.12.11.2", b.vBSHA, "tx-inactive")

	res, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version: "2026.12.11.2",
		Sha256:  b.vBSHA,
	})
	if err != nil {
		t.Fatalf("Swap inactive failed: %v", err)
	}
	if res.GetState() != gworkspace.StateSwapped || res.GetActiveVersion() != "2026.12.11.2" {
		t.Fatalf("unexpected Swap result: %+v", res)
	}
	if act.Spawns() != 0 {
		t.Fatalf("inactive swap spawned daemon %d times, want 0 (0 MB RAM)", act.Spawns())
	}
	if mustSHA(binPath) != b.vBSHA {
		t.Fatalf("binary on disk not updated to vB")
	}

	// First real socket activation now boots vB directly.
	act.WaitReady(t, "2026.12.11.2")
}

// TestBusyDeferralWithRealPTYWebSocket verifies that an open PTY WebSocket
// against a real vA daemon defers swap with deferred_busy (keeping .stage on
// disk), causes vA to refuse SIGUSR1, and completes swap with 0 bytes re-staged
// once the PTY WebSocket closes.
func TestBusyDeferralWithRealPTYWebSocket(t *testing.T) {
	b := getBinaries(t)
	root := t.TempDir()
	binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
	sockPath := filepath.Join(t.TempDir(), "ws.sock")
	copyFile(t, b.vA, binPath)

	act := newSocketActivator(t, binPath, sockPath)
	oldPID := act.WaitReady(t, "2026.12.11.1")
	swapper := newTestSwapper(t, root, act, nil)

	// Open a real RFC 6455 WebSocket to /ws/v1/pty on vA.
	wsConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial unix for PTY WS: %v", err)
	}
	defer func() { _ = wsConn.Close() }()
	_, err = fmt.Fprintf(wsConn,
		"GET /ws/v1/pty?cols=80&rows=24 HTTP/1.1\r\n"+
			"Host: unix\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"+
			"Sec-WebSocket-Version: 13\r\n\r\n")
	if err != nil {
		t.Fatalf("write WS handshake: %v", err)
	}
	br := bufio.NewReader(wsConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q (err=%v)", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read WS headers: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}

	// Stage vB while PTY WS is open.
	stageBinary(t, swapper, b.vB, "2026.12.11.2", b.vBSHA, "tx-busy")

	// Swap must defer and keep .stage on disk.
	res, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version: "2026.12.11.2",
		Sha256:  b.vBSHA,
	})
	if err != nil {
		t.Fatalf("Swap while busy: %v", err)
	}
	if res.GetState() != gworkspace.StateDeferredBusy || res.GetActiveSessions() < 1 {
		t.Fatalf("expected deferred_busy with active_sessions>=1, got %+v", res)
	}
	if act.PID() != oldPID {
		t.Fatalf("vA PID changed while PTY was open: %d -> %d", oldPID, act.PID())
	}
	stagePath := filepath.Join(filepath.Dir(binPath), ".repose-workspace.stage")
	if _, err := os.Stat(stagePath); err != nil {
		t.Fatalf(".stage should stay on disk after deferred_busy: %v", err)
	}

	// Direct SIGUSR1 to vA while PTY is open MUST be refused (process stays alive!).
	if err := syscall.Kill(oldPID, syscall.SIGUSR1); err != nil {
		t.Fatalf("kill SIGUSR1: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if act.PID() != oldPID {
		t.Fatalf("vA exited on SIGUSR1 while PTY WS was open! stderr=%s", act.stderr.String())
	}

	// Close PTY WS and wait until vA reports pty_sessions == 0.
	_ = wsConn.Close()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tr := &http.Transport{DialContext: act.DialSocket, DisableKeepAlives: true}
		resp, gerr := (&http.Client{Transport: tr, Timeout: time.Second}).Get("http://unix/api/v1/health")
		if gerr == nil {
			var h struct {
				PTYSessions int64 `json:"pty_sessions"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&h)
			_ = resp.Body.Close()
			tr.CloseIdleConnections()
			if h.PTYSessions == 0 {
				break
			}
		} else {
			tr.CloseIdleConnections()
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Retry Swap with ZERO bytes re-staged -> succeeds!
	res2, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version:       "2026.12.11.2",
		Sha256:        b.vBSHA,
		DrainTimeoutS: 5,
	})
	if err != nil {
		t.Fatalf("retry Swap failed: %v", err)
	}
	if res2.GetState() != gworkspace.StateSwapped || res2.GetActiveVersion() != "2026.12.11.2" {
		t.Fatalf("retry Swap = %+v, want swapped vB", res2)
	}
}

// TestBadSelfcheckRejectedDuringStage verifies that a real ELF binary whose
// --selfcheck fails is rejected with selftest_failed and never touches live vA.
func TestBadSelfcheckRejectedDuringStage(t *testing.T) {
	b := getBinaries(t)
	root := t.TempDir()
	binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
	copyFile(t, b.vA, binPath)

	swapper := newTestSwapper(t, root, nil, nil)
	data, err := os.ReadFile(b.vBadSelfcheck)
	if err != nil {
		t.Fatal(err)
	}
	_, err = swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
		TransferId: "tx-badself",
		Version:    "2026.12.11.8",
		Sha256:     b.vBadSHA,
		TotalBytes: uint64(len(data)),
		Offset:     0,
		Data:       data[:min(len(data), workspaceupdate.MaxChunkBytes)],
		Final:      len(data) <= workspaceupdate.MaxChunkBytes,
	})
	// Stream remaining chunks if larger than MaxChunkBytes.
	for off := workspaceupdate.MaxChunkBytes; off < len(data) && err == nil; off += workspaceupdate.MaxChunkBytes {
		end := min(off+workspaceupdate.MaxChunkBytes, len(data))
		_, err = swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
			TransferId: "tx-badself",
			Version:    "2026.12.11.8",
			Sha256:     b.vBadSHA,
			TotalBytes: uint64(len(data)),
			Offset:     uint64(off),
			Data:       data[off:end],
			Final:      end == len(data),
		})
	}
	if err == nil || sysdep.CodeOf(err) != sysdep.CodeSelftestFailed {
		t.Fatalf("expected selftest_failed, got %v (code=%s)", err, sysdep.CodeOf(err))
	}
	if mustSHA(binPath) != b.vASHA {
		t.Fatal("live vA binary was modified on selftest failure")
	}
	if _, serr := os.Stat(filepath.Join(filepath.Dir(binPath), ".repose-workspace.stage")); !os.IsNotExist(serr) {
		t.Fatal(".stage was not removed after selftest_failed")
	}
}

// TestCrashOnSocketTriggersOverlayfsLowerRollback exercises a binary that
// passes --selfcheck but crashes on --socket-fd, verifying automatic rollback
// from /run/repose/ro/usr/local/bin/repose-workspace (overlayfs lower copy+rename,
// never unlink/whiteout!) and automatic re-activation of vA.
func TestCrashOnSocketTriggersOverlayfsLowerRollback(t *testing.T) {
	b := getBinaries(t)
	for _, tc := range []struct {
		name         string
		prevWasLower bool
	}{
		{"lower_erofs_restore", true},
		{"upper_prev_restore", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
			lowerPath := filepath.Join(root, "run", "repose", "ro", "usr", "local", "bin", "repose-workspace")
			sockPath := filepath.Join(t.TempDir(), "ws.sock")

			copyFile(t, b.vA, binPath)
			if tc.prevWasLower {
				copyFile(t, b.vA, lowerPath)
			}

			act := newSocketActivator(t, binPath, sockPath)
			act.WaitReady(t, "2026.12.11.1")

			swapper := newTestSwapper(t, root, act, func(cfg *gworkspace.Config) {
				cfg.HealthTimeout = 1 * time.Second
			})

			// Stage vCrashOnSocket — passes --selfcheck!
			stRes := stageBinary(t, swapper, b.vCrashSocket, "2026.12.11.9", b.vCrashSHA, "tx-crash")
			if !stRes.GetVerified() {
				t.Fatalf("expected vCrashOnSocket to pass --selfcheck")
			}

			// Swap -> vA drains, vCrashOnSocket crashes -> auto-rollback to vA!
			swRes, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
				Version:       "2026.12.11.9",
				Sha256:        b.vCrashSHA,
				DrainTimeoutS: 3,
			})
			if err != nil {
				t.Fatalf("Swap returned error instead of rolled_back: %v", err)
			}
			if swRes.GetState() != gworkspace.StateRolledBack {
				t.Fatalf("expected rolled_back, got %+v", swRes)
			}
			if swRes.GetActiveVersion() != "2026.12.11.1" || swRes.GetActiveSha256() != b.vASHA {
				t.Fatalf("rolled back active = (%q, %q), want (2026.12.11.1, %s)",
					swRes.GetActiveVersion(), swRes.GetActiveSha256(), b.vASHA)
			}
			if mustSHA(binPath) != b.vASHA {
				t.Fatalf("binary on disk after rollback != vA")
			}
			// Verify restored vA is healthy and answering on the Unix socket.
			act.WaitReady(t, "2026.12.11.1")
		})
	}
}

// TestStageRefusals covers wrong-arch ELF, no_space, checksum_mismatch,
// non-erofs unimplemented, and Swap missing stage (failed_precondition).
func TestStageRefusals(t *testing.T) {
	t.Run("wrong_arch_elf", func(t *testing.T) {
		root := t.TempDir()
		swapper := newTestSwapper(t, root, nil, nil)

		// Craft valid 64-bit LSB ELF header with the OPPOSITE e_machine.
		buf := make([]byte, 64)
		copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
		buf[4] = 2                    // ELFCLASS64
		buf[5] = 1                    // ELFDATA2LSB
		var wrongMachine uint16 = 183 // EM_AARCH64
		if runtime.GOARCH == "arm64" {
			wrongMachine = 62 // EM_X86_64
		}
		binary.LittleEndian.PutUint16(buf[18:20], wrongMachine)
		sum := sha256.Sum256(buf)
		sha := hex.EncodeToString(sum[:])

		_, err := swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
			TransferId: "tx-arch",
			Version:    "2026.12.11.3",
			Sha256:     sha,
			TotalBytes: uint64(len(buf)),
			Offset:     0,
			Data:       buf,
			Final:      true,
		})
		if err == nil || sysdep.CodeOf(err) != sysdep.CodeInvalidArgument {
			t.Fatalf("expected invalid_argument for wrong-arch ELF, got %v (code=%s)", err, sysdep.CodeOf(err))
		}
		if _, serr := os.Stat(filepath.Join(root, "usr", "local", "bin", ".repose-workspace.stage")); !os.IsNotExist(serr) {
			t.Fatal(".stage was not removed on wrong-arch ELF")
		}
	})

	t.Run("no_space", func(t *testing.T) {
		root := t.TempDir()
		swapper := newTestSwapper(t, root, nil, func(cfg *gworkspace.Config) {
			cfg.FreeBytes = func(string) (uint64, error) { return 10 << 20, nil } // < 32 MiB margin
		})
		payload := []byte("hello")
		sum := sha256.Sum256(payload)
		_, err := swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
			TransferId: "tx-nospace",
			Version:    "2026.12.11.3",
			Sha256:     hex.EncodeToString(sum[:]),
			TotalBytes: uint64(len(payload)),
			Offset:     0,
			Data:       payload,
			Final:      true,
		})
		if err == nil || sysdep.CodeOf(err) != sysdep.CodeNoSpace {
			t.Fatalf("expected no_space, got %v (code=%s)", err, sysdep.CodeOf(err))
		}
	})

	t.Run("checksum_mismatch", func(t *testing.T) {
		root := t.TempDir()
		swapper := newTestSwapper(t, root, nil, nil)
		payload := []byte("corrupted-bytes")
		wrongSHA := strings.Repeat("a", 64)
		_, err := swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{
			TransferId: "tx-badsha",
			Version:    "2026.12.11.3",
			Sha256:     wrongSHA,
			TotalBytes: uint64(len(payload)),
			Offset:     0,
			Data:       payload,
			Final:      true,
		})
		if err == nil || sysdep.CodeOf(err) != sysdep.CodeChecksumMismatch {
			t.Fatalf("expected checksum_mismatch, got %v (code=%s)", err, sysdep.CodeOf(err))
		}
	})

	t.Run("non_erofs_unimplemented", func(t *testing.T) {
		root := t.TempDir()
		swapper := gworkspace.New(gworkspace.Config{Paths: sysdep.Paths{Root: root, Erofs: false}})
		_, err1 := swapper.Stage(context.Background(), &guestdv1.StageWorkspaceBinary{})
		_, err2 := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{})
		if sysdep.CodeOf(err1) != sysdep.CodeUnimplemented || sysdep.CodeOf(err2) != sysdep.CodeUnimplemented {
			t.Fatalf("expected unimplemented on Nix guest, got %v / %v", err1, err2)
		}
	})

	t.Run("swap_missing_stage_failed_precondition", func(t *testing.T) {
		root := t.TempDir()
		swapper := newTestSwapper(t, root, nil, func(cfg *gworkspace.Config) {
			cfg.ServiceState = func(context.Context) (string, int, error) { return "inactive", 0, nil }
		})
		_, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
			Version: "2026.12.11.3",
			Sha256:  strings.Repeat("b", 64),
		})
		if err == nil || sysdep.CodeOf(err) != sysdep.CodeFailedPrecondition {
			t.Fatalf("expected failed_precondition, got %v (code=%s)", err, sysdep.CodeOf(err))
		}
	})
}

// TestOldDaemonCompatibilityAndCgroupFallback verifies that when an older
// repose-workspace lacks active_turns and supports_drain_signal:
// 1. A running agent child in cgroup.procs defers the swap (deferred_busy).
// 2. When cgroup has no agent child, guestd uses systemctl stop (NEVER SIGUSR1!).
func TestOldDaemonCompatibilityAndCgroupFallback(t *testing.T) {
	b := getBinaries(t)
	root := t.TempDir()
	binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
	copyFile(t, b.vA, binPath)

	// Fake HTTP server mimicking an old daemon without active_turns or supports_drain_signal.
	sockPath := filepath.Join(t.TempDir(), "old.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var mu sync.Mutex
	curVersion := "2026.12.10.1"
	curPID := 4242
	alive := true
	sentUSR1 := false
	stopped := false

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		v := curVersion
		mu.Unlock()
		if v == "2026.12.10.1" {
			// Old health shape: no active_turns, no supports_drain_signal.
			_, _ = io.WriteString(w, `{"ok":true,"mode":"hosted","local_machine":"test"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"ok":true,"mode":"hosted","version":%q,"active_turns":0,"supports_drain_signal":true}`, v)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// Populate fake cgroup.procs with mainPID + a claude child process.
	cgroupFile := filepath.Join(root, "sys", "fs", "cgroup", "system.slice", "repose-workspace.service", "cgroup.procs")
	_ = os.MkdirAll(filepath.Dir(cgroupFile), 0o755)
	_ = os.WriteFile(cgroupFile, []byte("4242\n5555\n"), 0o644)
	procComm := filepath.Join(root, "proc", "5555", "comm")
	_ = os.MkdirAll(filepath.Dir(procComm), 0o755)
	_ = os.WriteFile(procComm, []byte("claude\n"), 0o644)

	swapper := newTestSwapper(t, root, nil, func(cfg *gworkspace.Config) {
		cfg.SocketPath = sockPath
		cfg.ServiceState = func(context.Context) (string, int, error) {
			mu.Lock()
			defer mu.Unlock()
			return "active", curPID, nil
		}
		cfg.ProcessAlive = func(pid int) bool {
			mu.Lock()
			defer mu.Unlock()
			return alive && pid == 4242
		}
		cfg.SendSignal = func(_ int, sig syscall.Signal) error {
			if sig == syscall.SIGUSR1 {
				mu.Lock()
				sentUSR1 = true
				mu.Unlock()
			}
			return nil
		}
		cfg.StopService = func(context.Context) error {
			mu.Lock()
			stopped = true
			alive = false
			curVersion = "2026.12.11.2"
			curPID = 9999
			mu.Unlock()
			return nil
		}
	})

	stageBinary(t, swapper, b.vB, "2026.12.11.2", b.vBSHA, "tx-old")

	// 1. With claude in cgroup.procs -> deferred_busy.
	res1, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version: "2026.12.11.2",
		Sha256:  b.vBSHA,
	})
	if err != nil || res1.GetState() != gworkspace.StateDeferredBusy {
		t.Fatalf("expected cgroup fallback deferred_busy, got (%+v, %v)", res1, err)
	}

	// 2. Remove claude from cgroup.procs -> swaps via systemctl stop, NEVER SIGUSR1!
	_ = os.WriteFile(cgroupFile, []byte("4242\n"), 0o644)
	res2, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version: "2026.12.11.2",
		Sha256:  b.vBSHA,
	})
	if err != nil || res2.GetState() != gworkspace.StateSwapped {
		t.Fatalf("expected old-daemon swap to succeed via systemctl stop, got (%+v, %v)", res2, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sentUSR1 {
		t.Fatal("sent SIGUSR1 to old daemon lacking supports_drain_signal!")
	}
	if !stopped {
		t.Fatal("expected systemctl stop for old daemon")
	}
}

// TestRaceGuardAbortRestoresPreviousAndStage simulates the 1ms race where a
// turn starts after initial /health returns idle and before SIGUSR1 arrives:
// daemon refuses SIGUSR1, stays alive, and reports active_turns=1 on re-probe.
// Swapper must restore live binary + .stage and return deferred_busy.
func TestRaceGuardAbortRestoresPreviousAndStage(t *testing.T) {
	b := getBinaries(t)
	root := t.TempDir()
	binPath := filepath.Join(root, "usr", "local", "bin", "repose-workspace")
	copyFile(t, b.vA, binPath)

	sockPath := filepath.Join(t.TempDir(), "race.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var mu sync.Mutex
	healthCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		healthCalls++
		n := healthCalls
		mu.Unlock()
		turns := 0
		if n >= 2 {
			// Turn started in the 1ms race window before SIGUSR1 arrived!
			turns = 1
		}
		_, _ = fmt.Fprintf(w,
			`{"ok":true,"mode":"hosted","version":"2026.12.11.1","active_turns":%d,"draining":false,"supports_drain_signal":true}`,
			turns)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	swapper := newTestSwapper(t, root, nil, func(cfg *gworkspace.Config) {
		cfg.SocketPath = sockPath
		cfg.RaceCheckAfter = 80 * time.Millisecond
		cfg.ServiceState = func(context.Context) (string, int, error) { return "active", 7777, nil }
		cfg.ProcessAlive = func(int) bool { return true }
		cfg.SendSignal = func(int, syscall.Signal) error { return nil } // daemon refused SIGUSR1
	})

	stageBinary(t, swapper, b.vB, "2026.12.11.2", b.vBSHA, "tx-race")

	res, err := swapper.Swap(context.Background(), &guestdv1.SwapWorkspaceBinary{
		Version:       "2026.12.11.2",
		Sha256:        b.vBSHA,
		DrainTimeoutS: 2,
	})
	if err != nil {
		t.Fatalf("race guard Swap returned error: %v", err)
	}
	if res.GetState() != gworkspace.StateDeferredBusy || res.GetActiveTurns() != 1 {
		t.Fatalf("expected deferred_busy (active_turns=1), got %+v", res)
	}
	if mustSHA(binPath) != b.vASHA {
		t.Fatal("live binary was not restored to vA after race-guard abort")
	}
	stagePath := filepath.Join(filepath.Dir(binPath), ".repose-workspace.stage")
	if mustSHA(stagePath) != b.vBSHA {
		t.Fatal(".stage was not restored to vB after race-guard abort")
	}
	_ = strconv.Itoa(0)
}
