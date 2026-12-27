package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsBrowserProxy(t *testing.T) {
	if args, ok := isBrowserProxy([]string{"/usr/local/bin/repose-browser-proxy", "--exit-idle-time=10s", "127.0.0.1:9225"}); !ok || len(args) != 2 {
		t.Fatalf("symlink dispatch = (%v, %v)", args, ok)
	}
	if args, ok := isBrowserProxy([]string{"repose-hook", "browser-proxy", "127.0.0.1:9225"}); !ok || len(args) != 1 {
		t.Fatalf("subcommand dispatch = (%v, %v)", args, ok)
	}
	if _, ok := isBrowserProxy([]string{"repose-hook", "--agent", "claude"}); ok {
		t.Fatal("plain repose-hook must not match browser-proxy")
	}
}

func TestBrowserProxySocketActivationAndIdleExit(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"Browser":"Test/1","webSocketDebuggerUrl":"ws://%s/devtools/browser/test"}`, r.Host)
	}))
	defer upstream.Close()

	bin := filepath.Join(t.TempDir(), "repose-browser-proxy")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build repose-hook: %v\n%s", err, out)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpLn := ln.(*net.TCPListener)
	lnFile, err := tcpLn.File()
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	defer func() { _ = lnFile.Close() }()

	// Pass socket as fd 3 (LISTEN_FDS=1, unset LISTEN_PID so child inherits).
	cmd := exec.Command(bin, "--exit-idle-time=300ms", strings.TrimPrefix(upstream.URL, "http://"))
	cmd.ExtraFiles = []*os.File{lnFile}
	cmd.Env = append(os.Environ(), "LISTEN_FDS=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Close parent copy so only the child holds the listening socket.
	_ = lnFile.Close()

	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + addr + "/json/version/")
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("GET /json/version/ via socket-activated proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "ws://"+addr+"/devtools/browser/test") {
		_ = cmd.Process.Kill()
		t.Fatalf("unexpected rewritten /json/version/ body: %s", body)
	}

	// Process should exit cleanly with code 0 after idle timeout.
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("proxy exited with error after idle timeout: %v", err)
		}
	case <-time.After(4 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("socket-activated proxy did not exit after --exit-idle-time")
	}
}
