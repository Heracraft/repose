//go:build !windows && !desktopd

package cli

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/testguest"
	"github.com/heracraft/repose/internal/wsframe"
)

func TestForwardLocalUnixSocketOverRealControlMaster(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
	}
	f := newSyncFixture(t)
	ctx := context.Background()

	cmDir, err := os.MkdirTemp("", "rp-cm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(cmDir) })

	muxRaw := sshTarget{
		Args: append([]string{
			"-o", "ControlMaster=auto",
			"-o", "ControlPath=" + filepath.Join(cmDir, "cm-%C"),
			"-o", "ControlPersist=60",
			"-o", "StreamLocalBindUnlink=yes",
		}, f.target.Args...),
	}
	mux := SSHTarget{raw: muxRaw}
	t.Cleanup(func() {
		_ = exec.Command("ssh", append([]string{"-O", "exit"}, muxRaw.Args...)...).Run()
	})

	if err := waitForSSH(ctx, muxRaw, sshWaitTimeout, nil, nil); err != nil {
		t.Fatalf("waitForSSH: %v", err)
	}

	// 1. CheckSSHMasterAlive confirms running ControlMaster and returns positive PID.
	pid, alive := CheckSSHMasterAlive(ctx, mux, 5*time.Second)
	if !alive || pid <= 0 {
		t.Fatalf("CheckSSHMasterAlive = (%d, %v), want (pid>0, true)", pid, alive)
	}

	// 2. Stand up a mock guest Unix socket server supporting HTTP, SSE, and RFC 6455 WS.
	guestDir, err := os.MkdirTemp("", "rp-g-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(guestDir) })
	guestSock := filepath.Join(guestDir, "workspace.sock")
	ln, err := net.Listen("unix", guestSock)
	if err != nil {
		t.Fatalf("listen guest unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	muxSrv := http.NewServeMux()
	muxSrv.HandleFunc("/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	muxSrv.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ping\ndata: {\"ok\":true}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	})
	muxSrv.HandleFunc("/ws/v1/pty", func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		key := r.Header.Get("Sec-WebSocket-Key")
		c, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", wsframe.AcceptKey(key))
		op, payload, _, err := wsframe.ReadMessage(brw.Reader, 1<<20, nil)
		if err != nil {
			return
		}
		_, _ = c.Write(wsframe.Encode(op, append([]byte("echo:"), payload...), false))
	})
	srv := &http.Server{Handler: muxSrv}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// 3. Pre-create a stale Unix socket file at localSock to prove pre-unlinking works.
	localSock := filepath.Join(cmDir, "w-test.sock")
	staleLn, err := net.Listen("unix", localSock)
	if err != nil {
		t.Fatalf("create stale socket: %v", err)
	}
	if uln, ok := staleLn.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = staleLn.Close()
	if fi, err := os.Lstat(localSock); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("expected stale socket file at %s", localSock)
	}

	if err := ForwardLocalUnixSocket(ctx, mux, localSock, guestSock); err != nil {
		t.Fatalf("ForwardLocalUnixSocket (over stale socket): %v", err)
	}

	// 4. Verify HTTP REST over the forwarded Unix socket.
	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", localSock)
			},
		},
		Timeout: 5 * time.Second,
	}
	resp, err := unixClient.Get("http://localhost/api/v1/health")
	if err != nil {
		t.Fatalf("HTTP GET over unix mux: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != `{"ok":true}` {
		t.Fatalf("HTTP health = %d %q", resp.StatusCode, body)
	}

	// 5. Verify SSE over the forwarded Unix socket.
	sseResp, err := unixClient.Get("http://localhost/api/v1/events/stream")
	if err != nil {
		t.Fatalf("SSE GET over unix mux: %v", err)
	}
	sseBody, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseBody), "event: ping") {
		t.Fatalf("SSE response = %d %q", sseResp.StatusCode, sseBody)
	}

	// 6. Verify RFC 6455 WebSocket over the forwarded Unix socket.
	wsConn, err := net.DialTimeout("unix", localSock, 3*time.Second)
	if err != nil {
		t.Fatalf("dial unix for WS: %v", err)
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])
	_, err = fmt.Fprintf(wsConn, "GET /ws/v1/pty?window=main:0 HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", wsKey)
	if err != nil {
		t.Fatalf("write WS upgrade: %v", err)
	}
	br := bufio.NewReader(wsConn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, " 101 ") {
		t.Fatalf("WS upgrade status = %q err=%v", status, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read WS header: %v", err)
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break
		}
	}
	if _, err := wsConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("hello-pty"), true)); err != nil {
		t.Fatalf("write WS frame: %v", err)
	}
	_, payload, _, err := wsframe.ReadMessage(br, 1<<20, nil)
	_ = wsConn.Close()
	if err != nil || string(payload) != "echo:hello-pty" {
		t.Fatalf("WS echo = %q err=%v", payload, err)
	}

	// 7. CancelLocalUnixSocket cancels forward and unlinks localSock.
	if err := CancelLocalUnixSocket(ctx, mux, localSock, guestSock); err != nil {
		t.Fatalf("CancelLocalUnixSocket: %v", err)
	}
	if _, err := os.Lstat(localSock); !os.IsNotExist(err) {
		t.Fatalf("expected localSock to be removed after CancelLocalUnixSocket, err=%v", err)
	}

	// 8. After ControlMaster exits, CheckSSHMasterAlive reports (0, false).
	_ = exec.Command("ssh", append([]string{"-O", "exit"}, muxRaw.Args...)...).Run()
	pid2, alive2 := CheckSSHMasterAlive(ctx, mux, 2*time.Second)
	if alive2 || pid2 != 0 {
		t.Fatalf("CheckSSHMasterAlive after exit = (%d, %v), want (0, false)", pid2, alive2)
	}
}

func TestCheckSSHMasterAliveStopsHungMaster(t *testing.T) {
	stopped := fakeSSHMaster(t, false)
	started := time.Now()
	pid, alive := CheckSSHMasterAlive(context.Background(), HostSSHTarget("demo"), 300*time.Millisecond)
	if alive || pid != 0 {
		t.Fatalf("CheckSSHMasterAlive on hung master = (%d, %v), want (0, false)", pid, alive)
	}
	if d := time.Since(started); d > 2*time.Second {
		t.Fatalf("CheckSSHMasterAlive took %v, expected bounded timeout", d)
	}
	if _, err := os.Stat(stopped); err != nil {
		t.Fatalf("expected hung master to receive -O stop: %v", err)
	}
}

func TestForwardLocalUnixSocketValidationAndPrivateSockDir(t *testing.T) {
	target := HostSSHTarget("demo")
	ctx := context.Background()

	// Relative path rejected.
	if err := ForwardLocalUnixSocket(ctx, target, "relative.sock", "/run/repose/workspace/workspace.sock"); err == nil {
		t.Fatal("expected relative localSock to be rejected")
	}
	// Colon rejected.
	if err := ForwardLocalUnixSocket(ctx, target, "/tmp/bad:name.sock", "/run/repose/workspace/workspace.sock"); err == nil {
		t.Fatal("expected localSock with colon to be rejected")
	}
	// Whitespace rejected.
	if err := ForwardLocalUnixSocket(ctx, target, "/tmp/bad name.sock", "/run/repose/workspace/workspace.sock"); err == nil {
		t.Fatal("expected localSock with whitespace to be rejected")
	}
	// sun_path limit enforced.
	tooLong := "/" + strings.Repeat("a", sunPathMax())
	if err := ForwardLocalUnixSocket(ctx, target, tooLong, "/run/repose/workspace/workspace.sock"); err == nil {
		t.Fatalf("expected localSock length %d (> %d) to be rejected", len(tooLong), sunPathMax())
	}
	// Existing regular file is NOT unlinked and is rejected.
	regFile := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ForwardLocalUnixSocket(ctx, target, regFile, "/run/repose/workspace/workspace.sock"); err == nil {
		t.Fatal("expected regular file at localSock to be rejected")
	}
	if _, err := os.Stat(regFile); err != nil {
		t.Fatalf("regular file was unexpectedly removed: %v", err)
	}

	// PrivateSockDir & SweepStaleSockDirs test.
	dir, err := PrivateSockDir("rptest")
	if err != nil {
		t.Fatalf("PrivateSockDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	if !strictPrivateDir(dir) {
		t.Fatalf("PrivateSockDir %q is not 0700 user-owned", dir)
	}
	if len(dir)+maxSockNameReserve > sunPathMax() {
		t.Fatalf("PrivateSockDir %q exceeds sun_path budget", dir)
	}

	// Create a fake stale sibling directory for a dead PID (99999999) and verify SweepStaleSockDirs removes it.
	parent := filepath.Dir(dir)
	var staleName string
	if parent == "/tmp" {
		staleName = fmt.Sprintf("rptest-%d-99999999", os.Getuid())
	} else {
		staleName = "rptest-99999999"
	}
	staleDir := filepath.Join(parent, staleName)
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	SweepStaleSockDirs("rptest")
	if _, err := os.Lstat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale dir %q to be swept, err=%v", staleDir, err)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("live process dir %q was unexpectedly swept: %v", dir, err)
	}
}

func TestPrivateSockDirRejectsSymlinkWithoutChmoddingTarget(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", "")

	targetDir := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}

	prefix := "rpsym"
	symlinkPath := fmt.Sprintf("/tmp/%s-%d-%d", prefix, os.Getuid(), os.Getpid())
	_ = os.Remove(symlinkPath)
	if err := os.Symlink(targetDir, symlinkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(symlinkPath) })

	if dir, err := PrivateSockDir(prefix); err == nil {
		t.Fatalf("expected PrivateSockDir to reject pre-existing symlink, got %q", dir)
	}
	fi, err := os.Stat(targetDir)
	if err != nil {
		t.Fatalf("stat targetDir: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o755 {
		t.Fatalf("symlink target permissions were mutated to %#o, want 0755", perm)
	}
}

func BenchmarkUnixMuxVsCloudProxy(b *testing.B) {
	if _, err := exec.LookPath("ssh"); err != nil {
		b.Skip("no ssh client")
	}
	guestHome := b.TempDir()
	pubRaw, privRaw, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(pubRaw)
	if err != nil {
		b.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(privRaw, "")
	if err != nil {
		b.Fatal(err)
	}
	privPath := filepath.Join(b.TempDir(), "id_ed25519")
	if err := os.WriteFile(privPath, pem.EncodeToMemory(block), 0o600); err != nil {
		b.Fatal(err)
	}
	guest, err := testguest.New(guestHome, pub)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(guest.Close)

	cmDir, err := os.MkdirTemp("", "rp-bm-")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = os.RemoveAll(cmDir) })

	host, port, _ := strings.Cut(guest.Addr, ":")
	muxRaw := sshTarget{Args: []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + filepath.Join(cmDir, "cm-%C"),
		"-o", "ControlPersist=60",
		"-o", "StreamLocalBindUnlink=yes",
		"-p", port,
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "IdentitiesOnly=yes",
		"-o", "BatchMode=yes",
		"-i", privPath,
		"guest@" + host,
	}}
	mux := SSHTarget{raw: muxRaw}
	b.Cleanup(func() {
		_ = exec.Command("ssh", append([]string{"-O", "exit"}, muxRaw.Args...)...).Run()
	})
	ctx := context.Background()
	if err := waitForSSH(ctx, muxRaw, sshWaitTimeout, nil, nil); err != nil {
		b.Fatalf("waitForSSH: %v", err)
	}

	guestSock := filepath.Join(cmDir, "guest-ws.sock")
	ln, err := net.Listen("unix", guestSock)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	wsMux := http.NewServeMux()
	wsMux.HandleFunc("/api/v1/threads", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"threads":[{"id":"t1"}]}`)
	})
	wsMux.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	})
	guestSrv := &http.Server{Handler: wsMux}
	go func() { _ = guestSrv.Serve(ln) }()
	defer func() { _ = guestSrv.Close() }()

	localSock := filepath.Join(cmDir, "local-ws.sock")
	if err := ForwardLocalUnixSocket(ctx, mux, localSock, guestSock); err != nil {
		b.Fatalf("ForwardLocalUnixSocket: %v", err)
	}
	defer func() { _ = CancelLocalUnixSocket(ctx, mux, localSock, guestSock) }()

	unixClient := &http.Client{
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 6,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", localSock)
			},
		},
	}

	// Simulated cloud proxy (25ms edge hop + 25ms ticket mint on SSE).
	const simCloudRTT = 25 * time.Millisecond
	cloudLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = cloudLn.Close() }()
	cloudMux := http.NewServeMux()
	cloudMux.HandleFunc("/v1/projects/p1/workspace/threads", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(simCloudRTT)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"threads":[{"id":"t1"}]}`)
	})
	cloudMux.HandleFunc("/v1/projects/p1/workspace/stream-ticket", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(simCloudRTT)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	cloudMux.HandleFunc("/v1/stream/events", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(simCloudRTT)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n")
	})
	cloudSrv := &http.Server{Handler: cloudMux}
	go func() { _ = cloudSrv.Serve(cloudLn) }()
	defer func() { _ = cloudSrv.Close() }()
	cloudBase := "http://" + cloudLn.Addr().String()
	cloudClient := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 6}}

	b.Run("SSH_UnixMux_REST", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			resp, err := unixClient.Get("http://localhost/api/v1/threads")
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	})
	b.Run("SimCloudProxy_REST_25msHop", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			resp, err := cloudClient.Get(cloudBase + "/v1/projects/p1/workspace/threads")
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	})
	b.Run("SSH_UnixMux_SSE_TTFB", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			resp, err := unixClient.Get("http://localhost/api/v1/events/stream")
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	})
	b.Run("SimCloudProxy_SSE_TicketPlusStream_25msHop", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			tResp, err := cloudClient.Post(cloudBase+"/v1/projects/p1/workspace/stream-ticket", "application/json", nil)
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, tResp.Body)
			_ = tResp.Body.Close()

			sResp, err := cloudClient.Get(cloudBase + "/v1/stream/events")
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, sResp.Body)
			_ = sResp.Body.Close()
		}
	})
}
