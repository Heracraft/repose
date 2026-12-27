package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestServerScopeTokenRoundTrip(t *testing.T) {
	cases := []string{
		"thr-abc123",
		"t_0195f1e2-a3b4-7c8d-9e0f-123456789abc",
		"plain",
		"with.dots:and/slashes_and-dashes",
	}
	for _, tid := range cases {
		scope := serverScopeNameForThread(tid, 42424)
		gotTID, gotPID, ok := parseServerScopeName(scope)
		if !ok {
			t.Fatalf("parseServerScopeName(%q) failed", scope)
		}
		if gotTID != tid || gotPID != 42424 {
			t.Fatalf("roundtrip(%q): got (%q, %d), want (%q, 42424)", tid, gotTID, gotPID, tid)
		}
		if !strings.HasPrefix(scope, serverScopePrefixForThread(tid)) {
			t.Fatalf("scope %q missing thread prefix %q", scope, serverScopePrefixForThread(tid))
		}
	}
	if _, _, ok := parseServerScopeName("repose-agent-claude-1234.scope"); ok {
		t.Fatal("agent scope should not parse as server scope")
	}
	if _, _, ok := parseServerScopeName("repose-srv-bad_zz-123.scope"); ok {
		t.Fatal("malformed hex token should not parse")
	}
}

func freeTestTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitForPortListening(t *testing.T, port int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pid := findPortPID(port); pid > 0 {
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for port %d to listen", port)
	return 0
}

func waitForPortClosed(t *testing.T, port int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if findPortPID(port) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("port %d still listening (pid=%d) after %s", port, findPortPID(port), timeout)
}

func writeTestHTTPServerScript(t *testing.T, dir string) string {
	t.Helper()
	script := filepath.Join(dir, "srv.py")
	src := `import http.server, os, sys
port = int(sys.argv[1])
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        sys.stdout.write(f"stdout hit {self.path}\n"); sys.stdout.flush()
        sys.stderr.write(f"stderr hit {self.path}\n"); sys.stderr.flush()
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(f"ok pid={os.getpid()}".encode())
    def log_message(self, *args):
        pass
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
`
	if err := os.WriteFile(script, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestEvacuateSubtreePreservingReapAndDoneStop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only /proc & systemd test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss unavailable")
	}

	dir := t.TempDir()
	script := writeTestHTTPServerScript(t, dir)
	port := freeTestTCPPort(t)
	logPath := filepath.Join(dir, "srv.log")

	// Simulate an idle agent process (with a SIGTERM trap that tries to kill its
	// background server, mimicking Claude Code) spawning a multi-process server
	// subtree (`bash` wrapper -> `python3 srv.py`) redirected to a log file.
	agentScript := filepath.Join(dir, "fake-agent.sh")
	agentSrc := fmt.Sprintf(`#!/usr/bin/env bash
bash -c 'python3 %q %d > %q 2>&1' &
SRV_WRAP=$!
trap 'kill -9 "$SRV_WRAP" 2>/dev/null; exit 0' TERM
sleep 60
`, script, port, logPath)
	if err := os.WriteFile(agentScript, []byte(agentSrc), 0o755); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Config{
		HomeDir:       t.TempDir(),
		RepoRoot:      dir,
		ThreadsDir:    filepath.Join(t.TempDir(), "threads"),
		Mode:          "hosted",
		NoGuestdRelay: true,
	})
	defer srv.Close()

	// Enable real systemd user scope controller if available on this host.
	useRealSystemd := systemdServerScopeController{}.Available()
	if useRealSystemd {
		srv.runner.servers.ctrl = systemdServerScopeController{}
	}

	machine := srv.fleet.LocalSlug()
	ctx := context.Background()
	td, err := srv.runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:    "Dev Server Thread",
		Agent:    AgentClaude,
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("/bin/bash", agentScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	agentPID := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-agentPID, syscall.SIGKILL)
		_ = cmd.Wait()
		srv.runner.servers.StopThreadServers(context.Background(), td.ID)
	})

	srvPID := waitForPortListening(t, port, 5*time.Second)

	// Evacuate the server subtree under the thread.
	evacCount := srv.runner.servers.EvacuateForTurn(ctx, td.ID, agentPID, dir)
	if evacCount == 0 {
		t.Fatalf("expected server pid=%d on port=%d to be evacuated", srvPID, port)
	}

	// Verify OOM score was raised to +300.
	if oomRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", srvPID)); err == nil {
		if got := strings.TrimSpace(string(oomRaw)); got != strconv.Itoa(serverOOMScoreAdj) {
			t.Fatalf("oom_score_adj=%s, want %d", got, serverOOMScoreAdj)
		}
	}

	// Verify real systemd scope membership when user manager is present.
	if useRealSystemd {
		unit := readProcCgroupUnit(srvPID)
		gotTID, _, ok := parseServerScopeName(unit)
		if !ok || gotTID != td.ID {
			t.Fatalf("expected pid %d in repose-srv scope for %q, got unit %q", srvPID, td.ID, unit)
		}
		if raw := readProcCgroupRaw(srvPID); !strings.Contains(raw, "/"+serverSliceName+"/") {
			t.Fatalf("expected pid %d in %s, got cgroup %q", srvPID, serverSliceName, raw)
		}
	}

	// Untethered server (stdout/stderr -> log file) must NOT tether the agent.
	if srv.runner.servers.IsAgentTethered(ctx, agentPID) {
		t.Fatalf("log-redirected server should not tether agent pid %d", agentPID)
	}

	// Verify GET /ports reports thread attribution and can_stop=true.
	ports := srv.ListPortsFresh(ctx, machine)
	found := false
	for _, p := range ports {
		if p.Port == port {
			found = true
			if p.ThreadID != td.ID || p.ThreadTitle != "Dev Server Thread" || !p.CanStop {
				t.Fatalf("unexpected ListeningPort metadata: %+v", p)
			}
		}
	}
	if !found {
		t.Fatalf("port %d not returned by ListPortsFresh: %+v", port, ports)
	}

	// Reap idle Claude-style agent with immediateSIGKILL=true so its SIGTERM trap
	// never runs and cannot kill the evacuated server.
	srv.runner.servers.KillAgentPreservingServers(agentPID, true)
	_ = cmd.Wait()

	// Hammer the server with 20 noisy HTTP requests AFTER the agent is gone!
	okHits, herr := hammerHTTP(port, 20)
	if herr != nil || okHits != 20 {
		t.Fatalf("server failed after agent reap: %d/20 ok, err=%v", okHits, herr)
	}

	// Mark thread Done (Settled=true) -> server subtree must stop immediately!
	settledTrue := true
	if _, err := srv.runner.UpdateThread(ctx, machine, td.ID, UpdateThreadRequest{Settled: &settledTrue}); err != nil {
		t.Fatalf("UpdateThread(Settled=true): %v", err)
	}
	waitForPortClosed(t, port, 5*time.Second)
}

func TestTetherDetectionPTYAndSocketpair(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only /proc tether test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss unavailable")
	}

	for _, mode := range []string{"pty", "socketpair"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			script := writeTestHTTPServerScript(t, dir)
			port := freeTestTCPPort(t)

			// Spawn a fake tethered agent that opens either a PTY or a socketpair
			// to a noisy HTTP server child (mimicking agy IsDaemon & gemini).
			holderScript := filepath.Join(dir, "tethered-agent.py")
			holderSrc := `import os, pty, socket, subprocess, sys, time
mode, srv_script, port = sys.argv[1], sys.argv[2], sys.argv[3]
if mode == "pty":
    m, s = pty.openpty()
    p = subprocess.Popen(["python3", srv_script, port], stdin=s, stdout=s, stderr=s, start_new_session=True)
    os.close(s)
    keep = m
else:
    s1, s2 = socket.socketpair()
    p = subprocess.Popen(["python3", srv_script, port], stdin=subprocess.DEVNULL, stdout=s2, stderr=s2, start_new_session=True)
    s2.close()
    keep = s1
time.sleep(60)
`
			if err := os.WriteFile(holderScript, []byte(holderSrc), 0o644); err != nil {
				t.Fatal(err)
			}

			srv := NewServer(Config{
				HomeDir:       t.TempDir(),
				RepoRoot:      dir,
				ThreadsDir:    filepath.Join(t.TempDir(), "threads"),
				Mode:          "hosted",
				NoGuestdRelay: true,
			})
			defer srv.Close()
			if (systemdServerScopeController{}).Available() {
				srv.runner.servers.ctrl = systemdServerScopeController{}
			}

			machine := srv.fleet.LocalSlug()
			ctx := context.Background()
			td, err := srv.runner.CreateThread(ctx, machine, CreateThreadRequest{
				Title:    "Tethered " + mode,
				Agent:    AgentAgy,
				Worktree: dir,
			})
			if err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("python3", holderScript, mode, script, strconv.Itoa(port))
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			agentPID := cmd.Process.Pid
			t.Cleanup(func() {
				_ = syscall.Kill(-agentPID, syscall.SIGKILL)
				_ = cmd.Wait()
				srv.runner.servers.StopThreadServers(context.Background(), td.ID)
			})

			_ = waitForPortListening(t, port, 5*time.Second)
			if n := srv.runner.servers.EvacuateForTurn(ctx, td.ID, agentPID, dir); n == 0 {
				t.Fatalf("expected %s server to evacuate", mode)
			}

			// Must detect the live FD tether!
			if !srv.runner.servers.IsAgentTethered(ctx, agentPID) {
				t.Fatalf("expected IsAgentTethered=true for %s server", mode)
			}
			tids := srv.runner.servers.TetheredAgyThreads(ctx, agentPID)
			if !tids[td.ID] {
				t.Fatalf("expected TetheredAgyThreads to include %q, got %v", td.ID, tids)
			}

			// Server works cleanly while tethered agent stays alive.
			if okHits, err := hammerHTTP(port, 10); err != nil || okHits != 10 {
				t.Fatalf("server failed while tethered: %d/10, err=%v", okHits, err)
			}

			// Mark thread Done -> server stops AND tether clears immediately!
			settledTrue := true
			if _, err := srv.runner.UpdateThread(ctx, machine, td.ID, UpdateThreadRequest{Settled: &settledTrue}); err != nil {
				t.Fatalf("UpdateThread(Settled=true): %v", err)
			}
			waitForPortClosed(t, port, 5*time.Second)

			if srv.runner.servers.IsAgentTethered(ctx, agentPID) {
				t.Fatalf("expected IsAgentTethered=false after thread marked Done")
			}
		})
	}
}

func TestStopPortEndpointAndProtection(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only /proc port stop test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss unavailable")
	}

	dir := t.TempDir()
	script := writeTestHTTPServerScript(t, dir)
	port := freeTestTCPPort(t)

	srv := NewServer(Config{
		HomeDir:       t.TempDir(),
		RepoRoot:      dir,
		ThreadsDir:    filepath.Join(t.TempDir(), "threads"),
		Mode:          "hosted",
		NoGuestdRelay: true,
	})
	defer srv.Close()
	machine := srv.fleet.LocalSlug()

	// Platform port must be rejected.
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/machines/%s/ports/9225/stop", machine), nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for protected platform port 9225, got %d (%s)", w.Code, w.Body.String())
	}

	// Start a real user server and stop it through POST /ports/{port}/stop.
	cmd := exec.Command("python3", script, strconv.Itoa(port))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	_ = waitForPortListening(t, port, 5*time.Second)

	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/machines/%s/ports/%d/stop", machine, port), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /ports/%d/stop failed: %d %s", port, w.Code, w.Body.String())
	}
	var resp struct {
		OK   bool `json:"ok"`
		Port int  `json:"port"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || !resp.OK || resp.Port != port {
		t.Fatalf("unexpected stop response: %s", w.Body.String())
	}
	waitForPortClosed(t, port, 5*time.Second)
	_ = cmd.Wait()
}

func TestBatchSettleAndDeleteStopsOnlyTargetedThreadServers(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss unavailable")
	}

	dir := t.TempDir()
	script := writeTestHTTPServerScript(t, dir)
	portA := freeTestTCPPort(t)
	portB := freeTestTCPPort(t)
	portC := freeTestTCPPort(t)

	srv := NewServer(Config{
		HomeDir:       t.TempDir(),
		RepoRoot:      dir,
		ThreadsDir:    filepath.Join(t.TempDir(), "threads"),
		Mode:          "hosted",
		NoGuestdRelay: true,
	})
	defer srv.Close()
	if (systemdServerScopeController{}).Available() {
		srv.runner.servers.ctrl = systemdServerScopeController{}
	}
	machine := srv.fleet.LocalSlug()
	ctx := context.Background()

	mkThread := func(title string, port int) (ThreadDetail, *exec.Cmd) {
		td, err := srv.runner.CreateThread(ctx, machine, CreateThreadRequest{Title: title, Agent: AgentClaude, Worktree: dir})
		if err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(dir, title+".log")
		// Launch detached via bash (mimicking agent shell command).
		sh := fmt.Sprintf("python3 %q %d > %q 2>&1 & sleep 60", script, port, logPath)
		c := exec.Command("/bin/bash", "-c", sh)
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
			_ = c.Wait()
			srv.runner.servers.StopThreadServers(context.Background(), td.ID)
		})
		_ = waitForPortListening(t, port, 5*time.Second)
		if n := srv.runner.servers.EvacuateForTurn(ctx, td.ID, c.Process.Pid, dir); n == 0 {
			t.Fatalf("failed to evacuate %s on port %d", title, port)
		}
		return td, c
	}

	tdA, _ := mkThread("ThreadA", portA)
	tdB, _ := mkThread("ThreadB", portB)
	_, _ = mkThread("ThreadC", portC)

	// Batch-settle ThreadA -> stops ONLY portA!
	if _, err := srv.runner.BatchThreads(ctx, machine, BatchThreadsRequest{
		Action:    "settle",
		ThreadIDs: []string{tdA.ID},
	}); err != nil {
		t.Fatal(err)
	}
	waitForPortClosed(t, portA, 5*time.Second)
	if okHits, err := hammerHTTP(portB, 3); err != nil || okHits != 3 {
		t.Fatalf("portB should still be alive: %d/3 err=%v", okHits, err)
	}
	if okHits, err := hammerHTTP(portC, 3); err != nil || okHits != 3 {
		t.Fatalf("portC should still be alive: %d/3 err=%v", okHits, err)
	}

	// Delete ThreadB -> stops ONLY portB; Open ThreadC survives!
	if err := srv.runner.DeleteThread(ctx, machine, tdB.ID); err != nil {
		t.Fatal(err)
	}
	waitForPortClosed(t, portB, 5*time.Second)
	if okHits, err := hammerHTTP(portC, 5); err != nil || okHits != 5 {
		t.Fatalf("portC (Open) should still be alive: %d/5 err=%v", okHits, err)
	}
}

func TestInlineBangCommandServerStopsOnDone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss unavailable")
	}

	dir := t.TempDir()
	script := writeTestHTTPServerScript(t, dir)
	port := freeTestTCPPort(t)
	logPath := filepath.Join(dir, "bang.log")

	srv := NewServer(Config{
		HomeDir:       t.TempDir(),
		RepoRoot:      dir,
		ThreadsDir:    filepath.Join(t.TempDir(), "threads"),
		Mode:          "hosted",
		NoGuestdRelay: true,
	})
	defer srv.Close()
	if (systemdServerScopeController{}).Available() {
		srv.runner.servers.ctrl = systemdServerScopeController{}
	}
	machine := srv.fleet.LocalSlug()
	ctx := context.Background()

	td, err := srv.runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:    "Inline Bang Thread",
		Agent:    AgentClaude,
		Worktree: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.runner.servers.StopThreadServers(context.Background(), td.ID)
	})

	cmdStr := fmt.Sprintf("nohup python3 %q %d > %q 2>&1 </dev/null & sleep 0.5", script, port, logPath)
	out, code, _ := execInlineShellCommandWithOwner(ctx, dir, cmdStr, srv.runner.servers, td.ID)
	if code != 0 {
		t.Fatalf("inline shell failed code=%d out=%q", code, out)
	}
	_ = waitForPortListening(t, port, 5*time.Second)
	if okHits, err := hammerHTTP(port, 5); err != nil || okHits != 5 {
		t.Fatalf("inline server failed: %d/5 err=%v", okHits, err)
	}

	settledTrue := true
	if _, err := srv.runner.UpdateThread(ctx, machine, td.ID, UpdateThreadRequest{Settled: &settledTrue}); err != nil {
		t.Fatal(err)
	}
	waitForPortClosed(t, port, 5*time.Second)
}

func hammerHTTP(port, n int) (int, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	ok := 0
	for i := 0; i < n; i++ {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/hit/%d", port, i))
		if err != nil {
			return ok, err
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			ok++
		}
	}
	return ok, nil
}
