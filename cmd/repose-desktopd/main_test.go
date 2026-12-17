package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/desktopd"
)

func TestReposeDesktopdBinaryDemoMode(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "repose-desktopd")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	sock := filepath.Join(t.TempDir(), "desktopd.sock")
	cmd := exec.Command(bin, "--mode", "demo", "--socket", sock, "--listen", "127.0.0.1:0", "--print-endpoint")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	}()

	lineCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			lineCh <- sc.Text()
		}
	}()

	var line string
	select {
	case line = <-lineCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for --print-endpoint JSON line")
	}

	var info desktopd.EndpointInfo
	if err := json.Unmarshal([]byte(line), &info); err != nil {
		t.Fatalf("invalid endpoint JSON %q: %v", line, err)
	}
	if info.Mode != "demo" || info.Addr == "" || len(info.Token) != 64 || info.Socket != sock {
		t.Fatalf("unexpected endpoint info: %+v", info)
	}

	// Unauthenticated request rejected with 401.
	resp, err := http.Get("http://" + info.Addr + "/desktop/v1/health")
	if err != nil {
		t.Fatalf("unauth GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", resp.StatusCode)
	}

	// Authenticated request succeeds.
	req, _ := http.NewRequest(http.MethodGet, "http://"+info.Addr+"/desktop/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("auth GET: %v", err)
	}
	var health desktopd.HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	_ = resp.Body.Close()
	if !health.OK || health.Mode != "demo" {
		t.Fatalf("unexpected health: %+v", health)
	}

	// SIGTERM triggers clean exit code 0.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("expected clean SIGTERM exit, got: %v", err)
	}
}

func TestRunRejectsNonLoopbackBind(t *testing.T) {
	code := run([]string{"--mode", "demo", "--socket", "", "--listen", "0.0.0.0:9999"})
	if code == 0 {
		t.Fatal("expected non-zero exit for non-loopback bind")
	}
	// Check --version works cleanly.
	if code := run([]string{"--version"}); code != 0 {
		t.Fatalf("--version exit code = %d, want 0", code)
	}
	_ = strings.TrimSpace
}
