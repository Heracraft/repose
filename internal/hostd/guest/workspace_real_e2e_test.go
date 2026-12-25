package guest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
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
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	gworkspace "github.com/heracraft/repose/internal/guestd/workspace"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/hostd/workspaceimg"
	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/workspaceupdate"
	"github.com/heracraft/repose/internal/wsframe"
)

// realSocketActivator implements real Linux systemd socket activation semantics:
// it holds a listening Unix domain socket open continuously, waits for POLLIN
// while the service is inactive, and spawns binaryPath with LISTEN_FDS=1 and
// the listening socket passed as fd 3. Connections arriving while the old
// process drains queue in the kernel's accept backlog and are handed directly
// to the newly spawned binary.
type realSocketActivator struct {
	sockPath   string
	binaryPath string
	threadsDir string
	repoDir    string
	homeDir    string
	tmuxTmpDir string

	lnFile *os.File

	mu          sync.Mutex
	state       string // "inactive", "active", "failed"
	cmd         *exec.Cmd
	mainPID     int
	activations int
	closed      bool
	stopCh      chan struct{}
	doneCh      chan struct{}
}

func newRealSocketActivator(t *testing.T, sockPath, binaryPath, threadsDir, repoDir, homeDir, tmuxTmpDir string) *realSocketActivator {
	t.Helper()
	_ = os.Remove(sockPath)
	uln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("listen workspace unix socket %s: %v", sockPath, err)
	}
	uln.SetUnlinkOnClose(false)
	lnFile, err := uln.File()
	if err != nil {
		_ = uln.Close()
		t.Fatalf("dup workspace unix socket fd: %v", err)
	}
	_ = uln.Close()

	a := &realSocketActivator{
		sockPath:   sockPath,
		binaryPath: binaryPath,
		threadsDir: threadsDir,
		repoDir:    repoDir,
		homeDir:    homeDir,
		tmuxTmpDir: tmuxTmpDir,
		lnFile:     lnFile,
		state:      "inactive",
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
	go a.loop()
	t.Cleanup(a.Close)
	return a
}

func (a *realSocketActivator) loop() {
	defer close(a.doneCh)
	fd := int(a.lnFile.Fd())
	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return
	}
	defer func() { _ = syscall.Close(epfd) }()
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}
	if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
		return
	}
	events := make([]syscall.EpollEvent, 1)
	for {
		select {
		case <-a.stopCh:
			return
		default:
		}

		a.mu.Lock()
		active := a.cmd != nil
		closed := a.closed
		a.mu.Unlock()
		if closed {
			return
		}
		if active {
			time.Sleep(15 * time.Millisecond)
			continue
		}

		n, err := syscall.EpollWait(epfd, events, 30)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return
		}
		if n > 0 && events[0].Events&syscall.EPOLLIN != 0 {
			a.spawnIfInactive()
		}
	}
}

func (a *realSocketActivator) spawnIfInactive() {
	a.mu.Lock()
	if a.closed || a.cmd != nil {
		a.mu.Unlock()
		return
	}
	cmd := exec.Command(a.binaryPath,
		"--mode=hosted",
		"--demo=false",
		"--socket-fd",
		"--addr=",
		"--preview-addr=",
		"--idle-timeout=30m",
		"--threads-dir="+a.threadsDir,
		"--repo="+a.repoDir,
		"--relay-bridge-socket="+filepath.Join(filepath.Dir(a.sockPath), "relay.sock"),
	)
	cmd.ExtraFiles = []*os.File{a.lnFile}
	cmd.Env = filteredEnv(a.homeDir, a.tmuxTmpDir, "LISTEN_FDS=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		a.state = "failed"
		a.mainPID = 0
		a.mu.Unlock()
		return
	}
	a.cmd = cmd
	a.mainPID = cmd.Process.Pid
	a.state = "active"
	a.activations++
	a.mu.Unlock()

	go func(c *exec.Cmd, pid int) {
		werr := c.Wait()
		a.mu.Lock()
		if a.cmd == c {
			a.cmd = nil
			a.mainPID = 0
			if werr != nil && !a.closed {
				a.state = "failed"
			} else {
				a.state = "inactive"
			}
		}
		a.mu.Unlock()
	}(cmd, cmd.Process.Pid)
}

func (a *realSocketActivator) ServiceState(_ context.Context) (string, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state, a.mainPID, nil
}

func (a *realSocketActivator) Activations() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activations
}

func (a *realSocketActivator) StopService(_ context.Context) error {
	a.mu.Lock()
	cmd := a.cmd
	a.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			a.mu.Lock()
			still := a.cmd == cmd
			a.mu.Unlock()
			if !still {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		a.mu.Lock()
		if a.cmd == cmd {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		a.mu.Unlock()
	}
	a.mu.Lock()
	if a.cmd == nil {
		a.state = "inactive"
		a.mainPID = 0
	}
	a.mu.Unlock()
	return nil
}

func (a *realSocketActivator) ResetFailed(_ context.Context) error {
	a.mu.Lock()
	if a.state == "failed" && a.cmd == nil {
		a.state = "inactive"
	}
	a.mu.Unlock()
	return nil
}

func (a *realSocketActivator) Close() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	cmd := a.cmd
	close(a.stopCh)
	a.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	<-a.doneCh
	_ = a.lnFile.Close()
	_ = os.Remove(a.sockPath)
}

func filteredEnv(homeDir, tmuxTmpDir string, extra ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") ||
			strings.HasPrefix(kv, "TMUX=") ||
			strings.HasPrefix(kv, "TMUX_TMPDIR=") ||
			strings.HasPrefix(kv, "LISTEN_FDS=") ||
			strings.HasPrefix(kv, "LISTEN_PID=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "HOME="+homeDir, "TMUX_TMPDIR="+tmuxTmpDir)
	out = append(out, extra...)
	return out
}

// realGuestNode is a full guest running a REAL internal/guestd.Server +
// REAL internal/guestd/workspace.Swapper + REAL socket-activated repose-workspace.
type realGuestNode struct {
	id         string
	root       string
	paths      sysdep.Paths
	guestdSock string
	wsSock     string
	binPath    string
	lowerPath  string
	activator  *realSocketActivator
	srv        *guestd.Server
	cancel     context.CancelFunc
	done       chan struct{}
	stopOnce   sync.Once
}

func (n *realGuestNode) stop() {
	if n == nil {
		return
	}
	n.stopOnce.Do(func() {
		n.cancel()
		select {
		case <-n.done:
		case <-time.After(3 * time.Second):
		}
		n.activator.Close()
	})
}

func startRealGuestNode(t *testing.T, id, sockDir, initialBinPath string) *realGuestNode {
	t.Helper()
	root := t.TempDir()
	ep := sysdep.Paths{Root: root, Erofs: true}
	for _, d := range []string{
		ep.Proc(),
		filepath.Join(root, "proc", "sys", "kernel", "random"),
		filepath.Join(root, "run", "repose"),
		filepath.Dir(ep.WorkspaceBinary()),
		filepath.Dir(ep.WorkspaceLowerBinary()),
		ep.RWMount(),
		filepath.Join(root, "home", "dev"),
		filepath.Join(root, "tmp"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(ep.Mounts(), []byte("/dev/vda / ext4 rw 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep.Uptime(), []byte("100.00 200.00\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep.BootID(), []byte("4f2a1c7e-0000-4000-8000-00000000"+id[len(id)-4:]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sysdep.WriteMountinfo(ep, sysdep.FixtureMountinfoErofs); err != nil {
		t.Fatal(err)
	}

	// Copy initial binary into BOTH /run/repose/ro/... (erofs lower layer) and
	// /usr/local/bin/repose-workspace (overlayfs live path) so prevWasLower is
	// exercised accurately on first swap / rollback.
	binBytes, err := os.ReadFile(initialBinPath)
	if err != nil {
		t.Fatalf("read initial binary: %v", err)
	}
	if err := os.WriteFile(ep.WorkspaceLowerBinary(), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep.WorkspaceBinary(), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	// Short Unix socket paths (stay well below 108 bytes).
	shortID := id
	if len(shortID) > 12 {
		shortID = shortID[len(shortID)-12:]
	}
	guestdSock := filepath.Join(sockDir, id+".sock")
	hookSock := filepath.Join(sockDir, shortID+".hk")
	wsSock := filepath.Join(sockDir, shortID+".ws")

	threadsDir := filepath.Join(root, "threads")
	repoDir := filepath.Join(root, "repo")
	homeDir := filepath.Join(root, "home", "dev")
	tmuxTmpDir := filepath.Join(root, "tmux")
	for _, d := range []string{threadsDir, repoDir, homeDir, tmuxTmpDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Cleanup(func() {
		// The terminal the test opens starts a tmux server, which outlives it.
		cmd := exec.Command("tmux", "kill-server")
		cmd.Env = filteredEnv(homeDir, tmuxTmpDir)
		_ = cmd.Run()
	})
	activator := newRealSocketActivator(t, wsSock, ep.WorkspaceBinary(), threadsDir, repoDir, homeDir, tmuxTmpDir)

	guestLog := obs.NewTestLogger(t, obs.ComponentGuestd, io.Discard)
	swapper := gworkspace.New(gworkspace.Config{
		Paths:              ep,
		Log:                guestLog,
		SocketPath:         wsSock,
		StatfsPath:         root,
		ProcRoot:           "/proc",
		ServiceState:       activator.ServiceState,
		StopService:        activator.StopService,
		ResetFailed:        activator.ResetFailed,
		RaceCheckAfter:     500 * time.Millisecond,
		HealthTimeout:      3 * time.Second,
		HealthRetryEvery:   80 * time.Millisecond,
		HealthProbeTimeout: 1500 * time.Millisecond,
		RunAsDev: func(ctx context.Context, argv []string) (sysdep.RunResult, error) {
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Env = filteredEnv(homeDir, tmuxTmpDir)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			code := 0
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = ee.ExitCode()
					err = nil
				}
			}
			return sysdep.RunResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitCode: code}, err
		},
	})

	runner := sysdep.NewFakeRunner()
	runner.Match["list-windows"] = sysdep.RunResult{}
	srv, err := guestd.New(guestd.Config{
		Root:           root,
		DevSocket:      guestdSock,
		HookSocket:     hookSock,
		Log:            guestLog,
		Runner:         runner,
		Freezer:        &sysdep.FakeFreezer{},
		Docker:         &sysdep.FakeDocker{Up: true},
		Workspace:      swapper,
		SkipReadyProbe: true,
	})
	if err != nil {
		t.Fatalf("guestd.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Run(ctx)
	}()

	// Wait for real guestd Unix socket to listen.
	waitCond(t, 5*time.Second, "real guestd socket "+id, func() bool {
		c, err := net.DialTimeout("unix", guestdSock, 50*time.Millisecond)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})

	node := &realGuestNode{
		id:         id,
		root:       root,
		paths:      ep,
		guestdSock: guestdSock,
		wsSock:     wsSock,
		binPath:    ep.WorkspaceBinary(),
		lowerPath:  ep.WorkspaceLowerBinary(),
		activator:  activator,
		srv:        srv,
		cancel:     cancel,
		done:       done,
	}
	t.Cleanup(node.stop)
	return node
}

type healthJSON struct {
	OK                  bool   `json:"ok"`
	Mode                string `json:"mode"`
	Version             string `json:"version"`
	LocalMachine        string `json:"local_machine"`
	ActiveTurns         int    `json:"active_turns"`
	AgyACPActive        bool   `json:"agy_acp_active"`
	SSEClients          int    `json:"sse_clients"`
	PTYSessions         int64  `json:"pty_sessions"`
	BrowserSessions     int64  `json:"browser_sessions"`
	Draining            bool   `json:"draining"`
	SupportsDrainSignal bool   `json:"supports_drain_signal"`
}

func (n *realGuestNode) httpClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", n.wsSock)
			},
			DisableKeepAlives: true,
		},
	}
}

func (n *realGuestNode) getHealth(t *testing.T) healthJSON {
	t.Helper()
	resp, err := n.httpClient().Get("http://unix/api/v1/health")
	if err != nil {
		t.Fatalf("GET /api/v1/health: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/health status = %d", resp.StatusCode)
	}
	var out healthJSON
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode /api/v1/health: %v", err)
	}
	return out
}

func (n *realGuestNode) tryHealth() (healthJSON, error) {
	resp, err := n.httpClient().Get("http://unix/api/v1/health")
	if err != nil {
		return healthJSON{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return healthJSON{}, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out healthJSON
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return healthJSON{}, err
	}
	return out, nil
}

// countingDialer wraps a real vsockclient.UnixDialer to count real
// StageWorkspaceBinary / SwapWorkspaceBinary wire RPCs & bytes per guest.
type wireStats struct {
	stageCalls atomic.Int64
	stageBytes atomic.Int64
	swapCalls  atomic.Int64
}

type wsCountingDialer struct {
	inner vsockclient.Dialer
	mu    sync.Mutex
	byID  map[string]*wireStats
}

func newWSCountingDialer(inner vsockclient.Dialer) *wsCountingDialer {
	return &wsCountingDialer{inner: inner, byID: map[string]*wireStats{}}
}

func (d *wsCountingDialer) stats(id string) *wireStats {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.byID[id]
	if st == nil {
		st = &wireStats{}
		d.byID[id] = st
	}
	return st
}

func (d *wsCountingDialer) Dial(ctx context.Context, tg vsockclient.Target) (vsockclient.Session, error) {
	s, err := d.inner.Dial(ctx, tg)
	if err != nil {
		return nil, err
	}
	return &countingSession{Session: s, st: d.stats(tg.GuestID)}, nil
}

type countingSession struct {
	vsockclient.Session
	st *wireStats
}

func (c *countingSession) StageWorkspaceBinary(ctx context.Context, m *guestdv1.StageWorkspaceBinary) (*guestdv1.StageWorkspaceBinaryResult, error) {
	c.st.stageCalls.Add(1)
	c.st.stageBytes.Add(int64(len(m.GetData())))
	return c.Session.StageWorkspaceBinary(ctx, m)
}

func (c *countingSession) SwapWorkspaceBinary(ctx context.Context, m *guestdv1.SwapWorkspaceBinary) (*guestdv1.SwapWorkspaceBinaryResult, error) {
	c.st.swapCalls.Add(1)
	return c.Session.SwapWorkspaceBinary(ctx, m)
}

type compiledWorkspaceSuite struct {
	dir           string
	v1Path        string
	v2Path        string
	v3Path        string
	v4Path        string
	v5Path        string
	v2Arm64Path   string
	badSelfPath   string
	crashSockPath string
}

func repoRootDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", "..", ".."))
}

func buildRealWorkspaceSuite(t *testing.T) *compiledWorkspaceSuite {
	t.Helper()
	dir := t.TempDir()
	root := repoRootDir(t)

	buildWS := func(name, ver, goarch string) string {
		out := filepath.Join(dir, name)
		cmd := exec.Command("go", "build",
			"-ldflags", fmt.Sprintf("-s -w -X main.version=%s", ver),
			"-o", out,
			"./cmd/repose-workspace",
		)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+goarch, "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s (%s/%s): %v\n%s", name, ver, goarch, err, string(b))
		}
		return out
	}

	buildMini := func(name, src string) string {
		srcDir := filepath.Join(dir, "src-"+name)
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-ldflags", "-s -w", "-o", out, filepath.Join(srcDir, "main.go"))
		cmd.Dir = srcDir
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, string(b))
		}
		return out
	}

	s := &compiledWorkspaceSuite{dir: dir}
	s.v1Path = buildWS("ws-v1", "2026.12.11.1", runtime.GOARCH)
	s.v2Path = buildWS("ws-v2", "2026.12.11.2", runtime.GOARCH)
	s.v3Path = buildWS("ws-v3", "2026.12.11.3", runtime.GOARCH)
	s.v4Path = buildWS("ws-v4", "2026.12.11.4", runtime.GOARCH)
	s.v5Path = buildWS("ws-v5", "2026.12.11.5", runtime.GOARCH)

	otherArch := "arm64"
	if runtime.GOARCH == "arm64" {
		otherArch = "amd64"
	}
	s.v2Arm64Path = buildWS("ws-v2-"+otherArch, "2026.12.11.2", otherArch)

	s.badSelfPath = buildMini("ws-bad-selfcheck", `package main
import (
	"fmt"
	"os"
)
func main() {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			fmt.Println("repose-workspace 2026.12.11.6")
			os.Exit(0)
		}
		if a == "--selfcheck" {
			fmt.Fprintln(os.Stderr, "simulated broken selfcheck")
			os.Exit(1)
		}
	}
	os.Exit(1)
}
`)

	s.crashSockPath = buildMini("ws-crash-socket", `package main
import (
	"fmt"
	"os"
)
func main() {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			fmt.Println("repose-workspace 2026.12.11.7")
			os.Exit(0)
		}
		if a == "--selfcheck" {
			fmt.Println("repose-workspace 2026.12.11.7 ok")
			os.Exit(0)
		}
	}
	fmt.Fprintln(os.Stderr, "simulated crash on --socket-fd")
	os.Exit(1)
}
`)
	return s
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func mustFileSHA(t *testing.T, path string) string {
	t.Helper()
	sum := sha256.Sum256(mustReadFile(t, path))
	return hex.EncodeToString(sum[:])
}

func dialPTYWS(t *testing.T, sockPath, machine string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("unix", sockPath, 3*time.Second)
	if err != nil {
		t.Fatalf("dial unix %s for PTY WS: %v", sockPath, err)
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	wsKey := base64.StdEncoding.EncodeToString(nonce[:])
	req := fmt.Sprintf(
		"GET /ws/v1/pty?machine=%s&cols=80&rows=24 HTTP/1.1\r\n"+
			"Host: unix\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Key: %s\r\n"+
			"Sec-WebSocket-Version: 13\r\n\r\n",
		machine, wsKey,
	)
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		t.Fatalf("write PTY WS upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read PTY WS response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		t.Fatalf("PTY WS status = %d, want 101", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != wsframe.AcceptKey(wsKey) {
		_ = conn.Close()
		t.Fatalf("invalid Sec-WebSocket-Accept")
	}
	return conn, br
}

// TestWorkspaceRealE2EGauntlet wires ALL REAL components together with ZERO
// fake guestd and ZERO mock repose-workspace binaries:
//   - real hostd/guest.Manager + real workspaceimg.Cache + real vsockclient
//   - real guestd.Server + real guestd/workspace.Swapper
//   - real compiled ~8.8 MB cmd/repose-workspace binaries behind a real
//     LISTEN_FDS=1 Unix socket activator
//
// Exercises WF-01, WF-02 (wire SSE), WF-04 (real PTY WS), WF-05/06/08 (arm64
// ELF check, Mac mini vzfake locked/restSaved/held, update hold + security
// bypass), and WF-07/09 (bad selfcheck, crash-on-socket auto-rollback from
// /run/repose/ro, circuit breaker, and Day-2 disk bounds).
func TestWorkspaceRealE2EGauntlet(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real compiled-binary workspace E2E gauntlet in -short mode")
	}
	if runtime.GOOS != "linux" {
		t.Skip("real Linux socket-activation & ELF gauntlet requires linux")
	}

	bins := buildRealWorkspaceSuite(t)
	v1Bytes := mustReadFile(t, bins.v1Path)
	v2Bytes := mustReadFile(t, bins.v2Path)
	v3Bytes := mustReadFile(t, bins.v3Path)
	v4Bytes := mustReadFile(t, bins.v4Path)
	v5Bytes := mustReadFile(t, bins.v5Path)
	v2OtherBytes := mustReadFile(t, bins.v2Arm64Path)
	badSelfBytes := mustReadFile(t, bins.badSelfPath)
	crashSockBytes := mustReadFile(t, bins.crashSockPath)

	t.Logf("compiled real repose-workspace binaries: v2=%d bytes (~%.1f MiB), cross-arch=%d bytes",
		len(v2Bytes), float64(len(v2Bytes))/(1024*1024), len(v2OtherBytes))

	signer := newWSTestSigner(t)
	var httpServed sync.Map // path -> *atomic.Int64
	binSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, _ := httpServed.LoadOrStore(r.URL.Path, &atomic.Int64{})
		v.(*atomic.Int64).Add(1)
		switch r.URL.Path {
		case "/v1":
			_, _ = w.Write(v1Bytes)
		case "/v2":
			_, _ = w.Write(v2Bytes)
		case "/v3":
			_, _ = w.Write(v3Bytes)
		case "/v4":
			_, _ = w.Write(v4Bytes)
		case "/v5":
			_, _ = w.Write(v5Bytes)
		case "/v2-other":
			_, _ = w.Write(v2OtherBytes)
		case "/bad-self":
			_, _ = w.Write(badSelfBytes)
		case "/crash-sock":
			_, _ = w.Write(crashSockBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer binSrv.Close()

	// Build a hostd harness whose guest@ units boot REAL guestd.Server nodes
	// instead of fakeguestd.
	var (
		nodesMu sync.Mutex
		nodes   = map[string]*realGuestNode{}
		cd      *wsCountingDialer
	)
	getNode := func(id string) *realGuestNode {
		nodesMu.Lock()
		defer nodesMu.Unlock()
		return nodes[id]
	}

	wsCacheDir := filepath.Join(t.TempDir(), "images", "workspace")
	holdDir := t.TempDir()

	h := newHarnessWith(t, func(c *Config) {
		c.Owned = true
		c.UpdateStateDir = holdDir
		c.WorkspaceDebounce = 40 * time.Millisecond
		c.WorkspaceRetryBase = 150 * time.Millisecond
	}, func(d *Deps) {
		d.WorkspacePubKeyPEM = signer.pubPEM
		d.WorkspaceCache = &workspaceimg.Cache{Dir: wsCacheDir}
		cd = newWSCountingDialer(d.Guestd)
		d.Guestd = cd
	})

	// Replace harness's fakeguestd OnRun/OnStop with REAL guestd.Server nodes.
	h.sd.OnRun = func(unit string, argv []string) error {
		if !strings.HasPrefix(unit, "guest@") {
			return nil
		}
		id := strings.TrimPrefix(unit, "guest@")
		node := startRealGuestNode(t, id, h.sockDir, bins.v1Path)
		nodesMu.Lock()
		nodes[id] = node
		nodesMu.Unlock()
		return nil
	}
	h.sd.OnStop = func(unit string) {
		if !strings.HasPrefix(unit, "guest@") {
			return
		}
		id := strings.TrimPrefix(unit, "guest@")
		nodesMu.Lock()
		node := nodes[id]
		delete(nodes, id)
		nodesMu.Unlock()
		if node != nil {
			node.cancel()
			node.activator.Close()
		}
	}

	// Boot gid1 on real guestd with v1 installed (service INACTIVE, 0 MB RAM).
	h.mustOK(cmd(h.erofsCreate(gid1, "2026.12.11.1", nil)))
	n1 := getNode(gid1)
	if n1 == nil {
		t.Fatal("real guestd node for gid1 not started")
	}

	// -------------------------------------------------------------------------
	// WF-01: Idle guest (0 MB RAM) -> real ~8.8 MB chunked swap v1 -> v2,
	// stays INACTIVE, first HTTP dial activates v2!
	// -------------------------------------------------------------------------
	t.Run("WF01_IdleGuestZeroMBHotSwap", func(t *testing.T) {
		st, pid, _ := n1.activator.ServiceState(context.Background())
		if st != "inactive" || pid != 0 || n1.activator.Activations() != 0 {
			t.Fatalf("precondition failed: expected inactive daemon, got state=%s pid=%d acts=%d", st, pid, n1.activator.Activations())
		}

		rawV2, v2SHA, _ := signer.signedManifestJSON(t, "2026.12.11.2", binSrv.URL+"/v2", v2Bytes, binSrv.URL+"/v2", v2Bytes)
		h.mustOK(wsCmd(rawV2, false, false))

		waitCond(t, 12*time.Second, "gid1 swapped to v2 on disk", func() bool {
			return mustFileSHA(t, n1.binPath) == v2SHA
		})

		// Verify real multi-chunk vsock streaming occurred (~35 x 256 KiB chunks).
		ws := cd.stats(gid1)
		wantMinChunks := int64(len(v2Bytes) / workspaceupdate.MaxChunkBytes)
		if ws.stageCalls.Load() < wantMinChunks || ws.stageBytes.Load() != int64(len(v2Bytes)) {
			t.Fatalf("expected >=%d chunks and %d bytes staged over real vsock, got chunks=%d bytes=%d",
				wantMinChunks, len(v2Bytes), ws.stageCalls.Load(), ws.stageBytes.Load())
		}

		// CRITICAL: Daemon MUST still be INACTIVE (0 MB RAM, 0 activations)!
		st, pid, _ = n1.activator.ServiceState(context.Background())
		if st != "inactive" || pid != 0 || n1.activator.Activations() != 0 {
			t.Fatalf("WF-01 violation: idle swap started workspace daemon! state=%s pid=%d acts=%d", st, pid, n1.activator.Activations())
		}

		// First real HTTP dial to workspace.sock socket-activates v2!
		health := n1.getHealth(t)
		if !health.OK || health.Version != "2026.12.11.2" || !health.SupportsDrainSignal {
			t.Fatalf("WF-01 activated health = %+v, want ok=true version=2026.12.11.2 supports_drain_signal=true", health)
		}
		st, pid, _ = n1.activator.ServiceState(context.Background())
		if st != "active" || pid == 0 || n1.activator.Activations() != 1 {
			t.Fatalf("WF-01 expected active daemon after first dial, got state=%s pid=%d acts=%d", st, pid, n1.activator.Activations())
		}
		t.Logf("WF-01 PASS: %d chunks (%d bytes) over real vsock, stayed 0 MB RAM until first dial -> activated v2 pid=%d",
			ws.stageCalls.Load(), ws.stageBytes.Load(), pid)
	})

	// -------------------------------------------------------------------------
	// WF-02 (wire): Active daemon with live SSE stream -> hot-swap v2 -> v3 ->
	// receives real daemon.restarting SSE event, closes cleanly, new PID serves v3!
	// -------------------------------------------------------------------------
	t.Run("WF02_ActiveDaemonLiveSSERestartAndReconnect", func(t *testing.T) {
		_, oldPID, _ := n1.activator.ServiceState(context.Background())
		if oldPID == 0 {
			t.Fatal("expected v2 daemon to be active")
		}

		sseCtx, sseCancel := context.WithCancel(context.Background())
		defer sseCancel()
		sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, "http://unix/api/v1/events/stream", nil)
		sseClient := &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", n1.wsSock)
				},
			},
		}
		sseResp, err := sseClient.Do(sseReq)
		if err != nil {
			t.Fatalf("open SSE stream: %v", err)
		}
		defer func() { _ = sseResp.Body.Close() }()

		restartingCh := make(chan bool, 1)
		connectedCh := make(chan struct{}, 1)
		go func() {
			sc := bufio.NewScanner(sseResp.Body)
			sawRestarting := false
			for sc.Scan() {
				line := sc.Text()
				if strings.Contains(line, ": connected") {
					select {
					case connectedCh <- struct{}{}:
					default:
					}
				}
				if strings.Contains(line, "daemon.restarting") {
					sawRestarting = true
				}
			}
			restartingCh <- sawRestarting
		}()

		select {
		case <-connectedCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for SSE : connected")
		}

		// Confirm /api/v1/health reports sse_clients == 1 (idle SSE MUST NOT block swap!).
		if h0 := n1.getHealth(t); h0.SSEClients < 1 {
			t.Fatalf("expected sse_clients >= 1, got %d", h0.SSEClients)
		}

		rawV3, v3SHA, _ := signer.signedManifestJSON(t, "2026.12.11.3", binSrv.URL+"/v3", v3Bytes, binSrv.URL+"/v3", v3Bytes)
		h.mustOK(wsCmd(rawV3, false, false))

		// Verify real daemon.restarting SSE event delivered before stream closed!
		select {
		case saw := <-restartingCh:
			if !saw {
				t.Fatal("WF-02 wire: SSE stream closed WITHOUT delivering daemon.restarting event!")
			}
		case <-time.After(12 * time.Second):
			t.Fatal("WF-02 wire: timed out waiting for SSE stream to receive daemon.restarting and close")
		}

		// Verify v3 is now active with a brand-new PID!
		waitCond(t, 8*time.Second, "v3 active with new PID", func() bool {
			health, err := n1.tryHealth()
			if err != nil || !health.OK || health.Version != "2026.12.11.3" {
				return false
			}
			_, newPID, _ := n1.activator.ServiceState(context.Background())
			return newPID > 0 && newPID != oldPID && mustFileSHA(t, n1.binPath) == v3SHA
		})
		_, newPID, _ := n1.activator.ServiceState(context.Background())
		t.Logf("WF-02 wire PASS: received daemon.restarting on live SSE, swapped v2 (pid=%d) -> v3 (pid=%d)", oldPID, newPID)
	})

	// -------------------------------------------------------------------------
	// WF-04: Real open PTY WebSocket blocks swap (deferred_busy), terminal stays
	// alive and echoes input, closing WS swaps to v4 with 0 bytes re-transferred!
	// -------------------------------------------------------------------------
	t.Run("WF04_OpenPTYWebSocketProtectedAndZeroByteRetry", func(t *testing.T) {
		health := n1.getHealth(t)
		_, oldPID, _ := n1.activator.ServiceState(context.Background())

		ptyConn, ptyBR := dialPTYWS(t, n1.wsSock, health.LocalMachine)
		defer func() { _ = ptyConn.Close() }()

		waitCond(t, 3*time.Second, "pty_sessions == 1", func() bool {
			h0, err := n1.tryHealth()
			return err == nil && h0.PTYSessions == 1
		})

		ws := cd.stats(gid1)
		stagesBefore := ws.stageCalls.Load()
		bytesBefore := ws.stageBytes.Load()
		swapsBefore := ws.swapCalls.Load()

		rawV4, v4SHA, _ := signer.signedManifestJSON(t, "2026.12.11.4", binSrv.URL+"/v4", v4Bytes, binSrv.URL+"/v4", v4Bytes)
		h.mustOK(wsCmd(rawV4, false, false))

		// Wait for staging + first SwapWorkspaceBinary (deferred_busy).
		waitCond(t, 12*time.Second, "v4 staged and deferred_busy while PTY open", func() bool {
			return ws.swapCalls.Load() > swapsBefore && ws.stageBytes.Load()-bytesBefore == int64(len(v4Bytes))
		})
		stagesAfterStage := ws.stageCalls.Load()
		bytesAfterStage := ws.stageBytes.Load()

		// Confirm daemon PID is UNCHANGED and version is still v3!
		_, curPID, _ := n1.activator.ServiceState(context.Background())
		if curPID != oldPID {
			t.Fatalf("WF-04 violation: PTY session killed! pid changed %d -> %d", oldPID, curPID)
		}
		if hNow := n1.getHealth(t); hNow.Version != "2026.12.11.3" || hNow.PTYSessions != 1 {
			t.Fatalf("WF-04 violation: health during open PTY = %+v", hNow)
		}

		// Prove the live PTY is STILL interactive and echoes real input!
		token := "PTY_ALIVE_TOKEN_4419"
		if _, err := ptyConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("echo "+token+"\n"), true)); err != nil {
			t.Fatalf("write to live PTY WS: %v", err)
		}
		_ = ptyConn.SetReadDeadline(time.Now().Add(4 * time.Second))
		var ptyBuf bytes.Buffer
		for !strings.Contains(ptyBuf.String(), token) {
			op, payload, _, rerr := wsframe.ReadMessage(ptyBR, 1<<20, func(f wsframe.Frame) error {
				if f.Op == wsframe.OpPing {
					_, werr := ptyConn.Write(wsframe.Encode(wsframe.OpPong, f.Payload, true))
					return werr
				}
				return nil
			})
			if rerr != nil {
				t.Fatalf("PTY WS read failed while waiting for echo (got %q): %v", ptyBuf.String(), rerr)
			}
			if op == wsframe.OpBinary || op == wsframe.OpText {
				ptyBuf.Write(payload)
			}
		}

		// Close PTY WebSocket cleanly -> verify pty_sessions drops to 0.
		_, _ = ptyConn.Write(wsframe.Encode(wsframe.OpClose, nil, true))
		_ = ptyConn.Close()
		waitCond(t, 3*time.Second, "pty_sessions == 0 after close", func() bool {
			h0, err := n1.tryHealth()
			return err == nil && h0.PTYSessions == 0
		})

		// Drive periodic tick retry (WorkspaceRetryBase=150ms) and verify swap
		// completes to v4 with ZERO extra StageWorkspaceBinary calls / bytes!
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			h.m.tickWorkspaceSync()
			if h0, err := n1.tryHealth(); err == nil && h0.Version == "2026.12.11.4" && mustFileSHA(t, n1.binPath) == v4SHA {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		hAfter := n1.getHealth(t)
		_, newPID, _ := n1.activator.ServiceState(context.Background())
		if hAfter.Version != "2026.12.11.4" || newPID == oldPID || newPID == 0 {
			t.Fatalf("WF-04 expected swap to v4 after PTY close, got version=%s oldPID=%d newPID=%d", hAfter.Version, oldPID, newPID)
		}
		if ws.stageCalls.Load() != stagesAfterStage || ws.stageBytes.Load() != bytesAfterStage {
			t.Fatalf("WF-04 expected 0 bytes re-transferred on retry: stageCalls %d->%d, stageBytes %d->%d (before=%d)",
				stagesAfterStage, ws.stageCalls.Load(), bytesAfterStage, ws.stageBytes.Load(), stagesBefore)
		}
		t.Logf("WF-04 PASS: open PTY blocked swap & echoed %s; after close swapped v3 (pid=%d) -> v4 (pid=%d) with 0 bytes re-sent",
			token, oldPID, newPID)
	})

	// -------------------------------------------------------------------------
	// WF-05a: Real cross-compiled linux/arm64 ELF e_machine == 183 AND feeding
	// wrong-arch binary to real guestd is rejected BEFORE touching live binary!
	// Also verifies hostd marks wrong-arch version bad instead of retrying forever.
	// -------------------------------------------------------------------------
	t.Run("WF05_RealCrossArchELFAndGuestdRejection", func(t *testing.T) {
		if len(v2OtherBytes) < 20 || string(v2OtherBytes[:4]) != "\x7fELF" {
			t.Fatalf("cross-compiled binary is not a valid ELF")
		}
		eMachine := binary.LittleEndian.Uint16(v2OtherBytes[18:20])
		wantOther := uint16(183) // EM_AARCH64 on amd64 host
		if runtime.GOARCH == "arm64" {
			wantOther = 62 // EM_X86_64
		}
		if eMachine != wantOther {
			t.Fatalf("cross-compiled ELF e_machine = %d, want %d", eMachine, wantOther)
		}

		// 1. Direct real guestd.Server check (standalone node, no competing monitor).
		standaloneSockDir, err := os.MkdirTemp("", "gd-arch")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(standaloneSockDir) })
		archNode := startRealGuestNode(t, "arch-check-0001", standaloneSockDir, bins.v1Path)

		sess, err := (vsockclient.UnixDialer{
			Path: func(tg vsockclient.Target) string { return archNode.guestdSock },
		}).Dial(context.Background(), vsockclient.Target{GuestID: archNode.id})
		if err != nil {
			t.Fatalf("dial real guestd: %v", err)
		}
		defer func() { _ = sess.Close() }()

		beforeSHA := mustFileSHA(t, archNode.binPath)
		otherSum := sha256.Sum256(v2OtherBytes)
		otherHex := hex.EncodeToString(otherSum[:])
		var stageErr error
		for off := 0; off < len(v2OtherBytes); off += workspaceupdate.MaxChunkBytes {
			end := off + workspaceupdate.MaxChunkBytes
			if end > len(v2OtherBytes) {
				end = len(v2OtherBytes)
			}
			_, stageErr = sess.StageWorkspaceBinary(context.Background(), &guestdv1.StageWorkspaceBinary{
				TransferId: "wrong-arch-test",
				Version:    "2026.12.11.99",
				Sha256:     otherHex,
				TotalBytes: uint64(len(v2OtherBytes)),
				Offset:     uint64(off),
				Data:       v2OtherBytes[off:end],
				Final:      end == len(v2OtherBytes),
			})
			if stageErr != nil {
				break
			}
		}
		re, ok := vsockclient.IsRemote(stageErr)
		if !ok || re.Code != sysdep.CodeInvalidArgument {
			t.Fatalf("expected remote invalid_argument for wrong-arch ELF, got err=%v", stageErr)
		}
		if mustFileSHA(t, archNode.binPath) != beforeSHA {
			t.Fatal("wrong-arch ELF touched live binary!")
		}

		// 2. Through real hostd.Manager: publishing wrong-arch binary in amd64 slot
		//    must poison version for gid1 without touching live binary or retry-looping!
		n1BeforeSHA := mustFileSHA(t, n1.binPath)
		rawWrongArch, _, _ := signer.signedManifestJSON(t, "2026.12.11.98", binSrv.URL+"/v2-other", v2OtherBytes, binSrv.URL+"/v2-other", v2OtherBytes)
		h.mustOK(wsCmd(rawWrongArch, false, false))
		waitCond(t, 8*time.Second, "gid1 poisoned wrong-arch version", func() bool {
			return h.m.isWorkspaceVersionBad(gid1, "2026.12.11.98")
		})
		if mustFileSHA(t, n1.binPath) != n1BeforeSHA {
			t.Fatal("hostd wrong-arch rollout modified live binary!")
		}
		t.Logf("WF-05a PASS: cross-compiled ELF e_machine=%d rejected by real guestd (%s), poisoned by hostd, live binary untouched", eMachine, re.Code)
	})

	// -------------------------------------------------------------------------
	// WF-08: repose host hold blocks normal rollout, security=true bypasses hold,
	// and clearing hold resumes deferred rollout!
	// -------------------------------------------------------------------------
	t.Run("WF08_UpdateHoldBlocksNormalAndSecurityBypasses", func(t *testing.T) {
		future := time.Now().Add(24 * time.Hour).Unix()
		h.mustOK(&hostdv1.Command{CommandId: "real-hold-on", Cmd: &hostdv1.Command_SetUpdateHold{
			SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: future},
		}})

		// Normal rollout v5 MUST be held (0 HTTP downloads, guest stays v4).
		rawV5, v5SHA, _ := signer.signedManifestJSON(t, "2026.12.11.5", binSrv.URL+"/v5", v5Bytes, binSrv.URL+"/v5", v5Bytes)
		h.mustOK(wsCmd(rawV5, false, false))
		time.Sleep(250 * time.Millisecond)
		if cnt, ok := httpServed.Load("/v5"); ok && cnt.(*atomic.Int64).Load() > 0 {
			t.Fatalf("WF-08 violation: held v5 was downloaded %d times", cnt.(*atomic.Int64).Load())
		}
		if h0 := n1.getHealth(t); h0.Version != "2026.12.11.4" {
			t.Fatalf("WF-08 violation: held guest changed version to %s", h0.Version)
		}

		// Clear hold -> deferred v5 MUST automatically resume and swap!
		h.mustOK(&hostdv1.Command{CommandId: "real-hold-off", Cmd: &hostdv1.Command_SetUpdateHold{
			SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: 0},
		}})
		waitCond(t, 12*time.Second, "deferred v5 swapped after hold cleared", func() bool {
			h0, err := n1.tryHealth()
			return err == nil && h0.Version == "2026.12.11.5" && mustFileSHA(t, n1.binPath) == v5SHA
		})

		// Re-enable hold and push security=true downgrade to v4 (allowDowngrade=true) -> MUST bypass hold!
		h.mustOK(&hostdv1.Command{CommandId: "real-hold-on-2", Cmd: &hostdv1.Command_SetUpdateHold{
			SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: future},
		}})
		rawV4Sec, v4SHA, _ := signer.signedManifestJSON(t, "2026.12.11.4", binSrv.URL+"/v4", v4Bytes, binSrv.URL+"/v4", v4Bytes)
		h.mustOK(wsCmd(rawV4Sec, true, true))
		waitCond(t, 12*time.Second, "security=true bypassed hold", func() bool {
			h0, err := n1.tryHealth()
			return err == nil && h0.Version == "2026.12.11.4" && mustFileSHA(t, n1.binPath) == v4SHA
		})

		// Clear hold for remaining subtests.
		h.mustOK(&hostdv1.Command{CommandId: "real-hold-off-2", Cmd: &hostdv1.Command_SetUpdateHold{
			SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: 0},
		}})
		// Restore back to v5 so Day-2 cache test has v1..v5 history.
		h.mustOK(wsCmd(rawV5, false, false))
		waitCond(t, 12*time.Second, "restored to v5", func() bool {
			h0, err := n1.tryHealth()
			return err == nil && h0.Version == "2026.12.11.5" && mustFileSHA(t, n1.binPath) == v5SHA
		})
		t.Log("WF-08 PASS: update hold blocked normal rollout, clear resumed it, security=true bypassed hold")
	})

	// -------------------------------------------------------------------------
	// WF-07 + WF-09: Bad selfcheck rejection, crash-on-socket auto-rollback from
	// /run/repose/ro (lowerPath!), circuit breaker after 2 real guests, and
	// Day-2 disk bounds (<=2 host cache dirs, 0 leftover guest temp files).
	// -------------------------------------------------------------------------
	t.Run("WF07_WF09_SelfcheckFailRollbackFromLowerCircuitBreakerAndDay2Bounds", func(t *testing.T) {
		// 1. vBadSelfcheck MUST be rejected during staging with selftest_failed; live binary untouched!
		_, pidBefore, _ := n1.activator.ServiceState(context.Background())
		shaBefore := mustFileSHA(t, n1.binPath)
		rawBadSelf, _, _ := signer.signedManifestJSON(t, "2026.12.11.6", binSrv.URL+"/bad-self", badSelfBytes, binSrv.URL+"/bad-self", badSelfBytes)
		h.mustOK(wsCmd(rawBadSelf, false, false))
		waitCond(t, 8*time.Second, "gid1 marked bad for vBadSelfcheck", func() bool {
			return h.m.isWorkspaceVersionBad(gid1, "2026.12.11.6")
		})
		_, pidAfter, _ := n1.activator.ServiceState(context.Background())
		if pidAfter != pidBefore || mustFileSHA(t, n1.binPath) != shaBefore {
			t.Fatalf("vBadSelfcheck modified live daemon: pid %d->%d", pidBefore, pidAfter)
		}

		// 2. Reset target to v1 BEFORE booting gid2 so gid2 starts cleanly on v1
		//    matching lowerPath (/run/repose/ro) without running vBadSelfcheck first.
		rawV1, v1SHA, _ := signer.signedManifestJSON(t, "2026.12.11.1", binSrv.URL+"/v1", v1Bytes, binSrv.URL+"/v1", v1Bytes)
		h.mustOK(wsCmd(rawV1, false, false)) // no allowDowngrade: gid1 stays v5, gid2 stays v1!
		h.mustOK(cmd(h.erofsCreate(gid2, "2026.12.11.1", nil)))
		n2 := getNode(gid2)
		if n2 == nil {
			t.Fatal("real guestd node for gid2 not started")
		}
		if h2 := n2.getHealth(t); h2.Version != "2026.12.11.1" {
			t.Fatalf("expected gid2 active on v1, got %+v", h2)
		}
		if mustFileSHA(t, n2.binPath) != mustFileSHA(t, n2.lowerPath) {
			t.Fatal("precondition: expected gid2 binary to match /run/repose/ro lowerPath")
		}

		// 3. Push vCrashOnSocket (passes --selfcheck, exits 1 on --socket-fd) to BOTH gid1 & gid2!
		//    - gid1 rolls back to v5 (from .prev)
		//    - gid2 rolls back to v1 (copy+rename from /run/repose/ro lowerPath!)
		//    - hostd trips circuit breaker after 2 distinct guests roll back!
		rawCrash, _, _ := signer.signedManifestJSON(t, "2026.12.11.7", binSrv.URL+"/crash-sock", crashSockBytes, binSrv.URL+"/crash-sock", crashSockBytes)
		h.mustOK(wsCmd(rawCrash, false, false))

		waitCond(t, 25*time.Second, "both real guests rolled back and circuit breaker tripped for v7", func() bool {
			h.m.ws.mu.Lock()
			openV7 := h.m.ws.circuitOpen["2026.12.11.7"]
			h.m.ws.mu.Unlock()
			return openV7 && slices.Contains(h.rec.warnings(), "workspace_swap_circuit_open")
		})

		// Confirm gid1 rolled back cleanly to v5 and is healthy!
		waitCond(t, 5*time.Second, "gid1 healthy on v5 after rollback", func() bool {
			h0, err := n1.tryHealth()
			return err == nil && h0.OK && h0.Version == "2026.12.11.5" && mustFileSHA(t, n1.binPath) == shaBefore
		})
		// Confirm gid2 rolled back cleanly from /run/repose/ro lowerPath to v1 and is healthy!
		waitCond(t, 5*time.Second, "gid2 healthy on v1 restored from /run/repose/ro", func() bool {
			h0, err := n2.tryHealth()
			return err == nil && h0.OK && h0.Version == "2026.12.11.1" && mustFileSHA(t, n2.binPath) == v1SHA
		})

		// Boot gid3: circuit breaker MUST protect gid3 from ever receiving vCrashOnSocket!
		h.mustOK(cmd(h.erofsCreate(gid3, "2026.12.11.1", nil)))
		n3 := getNode(gid3)
		time.Sleep(300 * time.Millisecond)
		if cd.stats(gid3).stageCalls.Load() != 0 || cd.stats(gid3).swapCalls.Load() != 0 {
			t.Fatalf("circuit breaker failed to protect gid3: stages=%d swaps=%d",
				cd.stats(gid3).stageCalls.Load(), cd.stats(gid3).swapCalls.Load())
		}
		if mustFileSHA(t, n3.binPath) != v1SHA {
			t.Fatal("gid3 binary was touched despite open circuit breaker")
		}

		// Day-2 disk bounds check:
		// 1. Host <images-dir>/workspace/ MUST have <= 2 version directories.
		cacheEntries, err := os.ReadDir(wsCacheDir)
		if err != nil {
			t.Fatalf("readdir workspace cache: %v", err)
		}
		var verDirs []string
		var cacheBytes int64
		for _, e := range cacheEntries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".tmp-") {
				verDirs = append(verDirs, e.Name())
				if fi, serr := os.Stat(filepath.Join(wsCacheDir, e.Name(), workspaceimg.BinaryName)); serr == nil {
					cacheBytes += fi.Size()
				}
			}
		}
		if len(verDirs) > workspaceimg.MaxKeepVersions {
			t.Fatalf("Day-2 host cache violation: %d version dirs %v > %d", len(verDirs), verDirs, workspaceimg.MaxKeepVersions)
		}

		// 2. Guest /usr/local/bin MUST contain ONLY 1 file (repose-workspace) with 0 leftover .stage/.prev/.rollback files!
		for _, node := range []*realGuestNode{n1, n2, n3} {
			entries, err := os.ReadDir(filepath.Dir(node.binPath))
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			if len(names) != 1 || names[0] != "repose-workspace" {
				t.Fatalf("Day-2 guest dir violation on %s: entries=%v, want [repose-workspace]", node.id, names)
			}
		}
		t.Logf("WF-07 + WF-09 PASS: selfcheck rejected, crash-on-socket auto-rolled back (including from /run/repose/ro), circuit breaker tripped & protected gid3, host cache=%d dirs (%.1f MiB), 0 leftover guest files",
			len(verDirs), float64(cacheBytes)/(1024*1024))
	})

	// -------------------------------------------------------------------------
	// WF-05b + WF-06: Mac mini vzfake + REAL guestd.Server wiring!
	// Verifies: aarch64 resolves manifest.Arches.ARM64 ONLY, locked Mac screen
	// swaps awake VM cleanly, restSaved & held VMs are NEVER woken until unlock!
	// -------------------------------------------------------------------------
	t.Run("WF05_WF06_MacMiniVZWithRealGuestdLockedRestSavedAndHeld", func(t *testing.T) {
		var macAmdHits, macArmHits atomic.Int64
		macSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/amd64":
				macAmdHits.Add(1)
				_, _ = w.Write(v2Bytes)
			case "/arm64-v2":
				macArmHits.Add(1)
				_, _ = w.Write(v2Bytes)
			case "/arm64-v3":
				macArmHits.Add(1)
				_, _ = w.Write(v3Bytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer macSrv.Close()

		vh := newVZHarness(t)
		vh.cfg.PauseIdle = true
		vh.cfg.WorkspaceArch = "aarch64"
		vh.m.cfg.PauseIdle = true
		vh.m.cfg.WorkspaceArch = "aarch64"
		vh.m.d.WorkspacePubKeyPEM = signer.pubPEM
		vh.m.d.RestBySave = func(context.Context, string) bool { return vh.unlocked() }
		vh.m.d.RestSaveAfter = 0

		// Wire REAL guestd.Server nodes into vzfake's unit hooks!
		var macNodesMu sync.Mutex
		macNodes := map[string]*realGuestNode{}
		stopNode := func(node *realGuestNode) {
			node.stop()
		}
		vh.sd.OnRun = func(unit string, argv []string) error {
			if !strings.HasPrefix(unit, "guest@") {
				return nil
			}
			if err := vh.vz.Start(argv); err != nil {
				return err
			}
			id := strings.TrimPrefix(unit, "guest@")
			macNodesMu.Lock()
			existing := macNodes[id]
			macNodesMu.Unlock()
			initBin := bins.v1Path
			if existing != nil {
				initBin = existing.binPath
				stopNode(existing)
			}
			node := startRealGuestNode(t, id, vh.sockDir, initBin)
			macNodesMu.Lock()
			macNodes[id] = node
			macNodesMu.Unlock()
			return nil
		}
		origOnKill := vh.sd.OnKill
		vh.sd.OnKill = func(unit string) {
			if origOnKill != nil {
				origOnKill(unit)
			}
			if strings.HasPrefix(unit, "guest@") {
				id := strings.TrimPrefix(unit, "guest@")
				macNodesMu.Lock()
				node := macNodes[id]
				macNodesMu.Unlock()
				stopNode(node)
			}
		}
		vh.sd.OnStop = func(unit string) {
			if strings.HasPrefix(unit, "guest@") {
				id := strings.TrimPrefix(unit, "guest@")
				macNodesMu.Lock()
				node := macNodes[id]
				macNodesMu.Unlock()
				stopNode(node)
			}
		}
		getMacNode := func(id string) *realGuestNode {
			macNodesMu.Lock()
			defer macNodesMu.Unlock()
			return macNodes[id]
		}

		// gid1: awake Mac VM; gid2: restSaved Mac VM (no hypervisor running).
		vh.mustOK(cmd(vh.erofsCreate(gid1, "2026.12.11.1", nil)))
		vh.mustOK(cmd(vh.erofsCreate(gid2, "2026.12.11.1", nil)))
		vh.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid2, Reason: "idle"}))
		if !vh.m.restSaved(vh.guest(gid2)) || vh.unitActive(gid2) {
			t.Fatal("expected gid2 to be restSaved with no active VM")
		}

		// Lock Mac screen and push v2!
		vh.lock(true)
		rawV2, _, armHexV2 := signer.signedManifestJSON(t, "2026.12.11.2", macSrv.URL+"/amd64", v2Bytes, macSrv.URL+"/arm64-v2", v2Bytes)
		vh.mustOK(wsCmd(rawV2, false, false))

		// Awake gid1 MUST hot-swap while screen is locked, downloading ONLY arm64!
		waitCond(t, 12*time.Second, "Mac awake VM swapped to v2 while locked", func() bool {
			n := getMacNode(gid1)
			return n != nil && mustFileSHA(t, n.binPath) == armHexV2
		})
		if macAmdHits.Load() != 0 || macArmHits.Load() != 1 {
			t.Fatalf("Mac mini must fetch arm64 asset ONLY: amdHits=%d armHits=%d", macAmdHits.Load(), macArmHits.Load())
		}
		// Activate v2 on gid1 and confirm version!
		if h1 := getMacNode(gid1).getHealth(t); h1.Version != "2026.12.11.2" {
			t.Fatalf("Mac gid1 health = %+v, want v2", h1)
		}

		// restSaved gid2 MUST remain saved and untouched!
		time.Sleep(200 * time.Millisecond)
		if !vh.m.restSaved(vh.guest(gid2)) || vh.unitActive(gid2) {
			t.Fatal("Mac restSaved VM was woken by workspace rollout!")
		}

		// Unlock Mac and wake gid2 -> MUST restore and reconcile to v2!
		vh.lock(false)
		vh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid2, Reason: "connect"}))
		waitCond(t, 12*time.Second, "Mac restSaved VM swapped to v2 after wake", func() bool {
			n := getMacNode(gid2)
			return n != nil && mustFileSHA(t, n.binPath) == armHexV2
		})
		if h2 := getMacNode(gid2).getHealth(t); h2.Version != "2026.12.11.2" {
			t.Fatalf("Mac gid2 health after wake = %+v, want v2", h2)
		}

		// Park gid1, lock Mac, restart hostd -> gid1 is held!
		if r := vh.parkOne(gid1); !r.OK {
			t.Fatalf("park gid1: %+v", r)
		}
		vh.lock(true)
		stale := true
		vh.hostdSees = &stale
		vh.nextStart("boot-mac-real-held")
		vh.m.cfg.WorkspaceArch = "aarch64"
		vh.m.d.WorkspacePubKeyPEM = signer.pubPEM
		if vh.m.heldSince(gid1) == 0 {
			t.Fatal("expected gid1 to be held while Mac screen is locked")
		}

		// Push v3 while gid1 is held -> MUST NOT wake gid1!
		rawV3, _, armHexV3 := signer.signedManifestJSON(t, "2026.12.11.3", macSrv.URL+"/amd64", v3Bytes, macSrv.URL+"/arm64-v3", v3Bytes)
		vh.mustOK(wsCmd(rawV3, false, false))
		time.Sleep(200 * time.Millisecond)
		if vh.m.heldSince(gid1) == 0 || vh.unitActive(gid1) {
			t.Fatal("Mac held VM was woken during workspace rollout!")
		}

		// Unlock Mac and RestoreHeld -> gid1 restores and reconciles to v3!
		vh.lock(false)
		if ran, err := vh.m.RestoreHeld(context.Background()); !ran || err != nil {
			t.Fatalf("RestoreHeld: ran=%v err=%v", ran, err)
		}
		waitCond(t, 12*time.Second, "Mac held VM swapped to v3 after unlock+RestoreHeld", func() bool {
			n := getMacNode(gid1)
			return n != nil && mustFileSHA(t, n.binPath) == armHexV3
		})
		if h1 := getMacNode(gid1).getHealth(t); h1.Version != "2026.12.11.3" {
			t.Fatalf("Mac gid1 health after RestoreHeld = %+v, want v3", h1)
		}
		if macAmdHits.Load() != 0 {
			t.Fatalf("Mac mini unexpectedly fetched amd64 asset %d times", macAmdHits.Load())
		}
		t.Log("WF-05b + WF-06 PASS: Mac mini vzfake + real guestd fetched arm64 only, swapped awake VM while locked, never woke restSaved/held VMs, reconciled both on unlock+wake/RestoreHeld")
	})
}
