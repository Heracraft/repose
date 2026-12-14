package gateway

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/ca/testca"
)

// fakeStreamLocalGuest is an in-process sshd that supports
// direct-streamlocal@openssh.com alongside session and direct-tcpip (so a
// single guest can serve both VNC browser view and workspace streams).
type fakeStreamLocalGuest struct {
	ln     net.Listener
	config *ssh.ServerConfig

	mu           sync.Mutex
	socketTarget string // local unix socket path to connect to; empty rejects
	hangStream   bool
	seenPaths    []string
	vncRedirect  string
	vncPassword  string
	handshakes   atomic.Int64
	activeConns  []*ssh.ServerConn
}

func newFakeStreamLocalGuest(t *testing.T, ca *testca.CA, projectID, hostPrincipal string) *fakeStreamLocalGuest {
	t.Helper()
	g := &fakeStreamLocalGuest{}
	checker := &ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool { return keysEqual(auth, ca.User.Signer.PublicKey()) },
	}
	g.config = &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() != "dev" {
				return nil, fmt.Errorf("AllowUsers dev")
			}
			cert, ok := key.(*ssh.Certificate)
			if !ok {
				return nil, fmt.Errorf("certificate required")
			}
			if err := checker.CheckCert(projectID, cert); err != nil {
				return nil, err
			}
			return &ssh.Permissions{Extensions: map[string]string{"key_id": cert.KeyId}}, nil
		},
	}
	privPEM, certLine, err := ca.NewHostKey([]string{hostPrincipal})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(privPEM)
	if err != nil {
		t.Fatal(err)
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(certLine))
	if err != nil {
		t.Fatal(err)
	}
	certSigner, err := ssh.NewCertSigner(pk.(*ssh.Certificate), signer)
	if err != nil {
		t.Fatal(err)
	}
	g.config.AddHostKey(certSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.ln = ln
	go g.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return g
}

func (g *fakeStreamLocalGuest) addr() string { return g.ln.Addr().String() }

func (g *fakeStreamLocalGuest) serve() {
	for {
		c, err := g.ln.Accept()
		if err != nil {
			return
		}
		go g.handle(c)
	}
}

func (g *fakeStreamLocalGuest) handle(c net.Conn) {
	sconn, chans, reqs, err := ssh.NewServerConn(c, g.config)
	if err != nil {
		_ = c.Close()
		return
	}
	g.handshakes.Add(1)
	g.mu.Lock()
	g.activeConns = append(g.activeConns, sconn)
	g.mu.Unlock()
	defer func() { _ = sconn.Close() }()
	go ssh.DiscardRequests(reqs)

	for nc := range chans {
		switch nc.ChannelType() {
		case "direct-streamlocal@openssh.com":
			var req struct {
				SocketPath string
				Reserved0  string
				Reserved1  uint32
			}
			if err := ssh.Unmarshal(nc.ExtraData(), &req); err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, "bad payload")
				continue
			}
			g.mu.Lock()
			g.seenPaths = append(g.seenPaths, req.SocketPath)
			targetPath := g.socketTarget
			hang := g.hangStream
			g.mu.Unlock()

			if hang {
				// Simulate stalled guest sshd until connection closes.
				go func() {
					_ = sconn.Wait()
				}()
				continue
			}
			if targetPath == "" || req.SocketPath != WorkspaceSocketPath {
				_ = nc.Reject(ssh.ConnectionFailed, "connect failed: ENOENT")
				continue
			}
			uc, err := net.Dial("unix", targetPath)
			if err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, "connect failed: "+err.Error())
				continue
			}
			ch, creqs, err := nc.Accept()
			if err != nil {
				_ = uc.Close()
				continue
			}
			go ssh.DiscardRequests(creqs)
			go func() {
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					_, _ = io.Copy(ch, uc)
					_ = ch.CloseWrite()
				}()
				go func() {
					defer wg.Done()
					_, _ = io.Copy(uc, ch)
					if cw, ok := uc.(interface{ CloseWrite() error }); ok {
						_ = cw.CloseWrite()
					}
				}()
				wg.Wait()
				_ = ch.Close()
				_ = uc.Close()
			}()

		case "session":
			ch, creqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go func() {
				defer func() { _ = ch.Close() }()
				for r := range creqs {
					if r.Type == "exec" {
						var e struct{ Command string }
						_ = ssh.Unmarshal(r.Payload, &e)
						_ = r.Reply(true, nil)
						if e.Command == desktopStartCmd {
							g.mu.Lock()
							pw := g.vncPassword
							g.mu.Unlock()
							_, _ = fmt.Fprintf(ch, "%s\n", pw)
							_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
							return
						}
						_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{127}))
						return
					}
					if r.WantReply {
						_ = r.Reply(false, nil)
					}
				}
			}()

		case "direct-tcpip":
			g.mu.Lock()
			redir := g.vncRedirect
			g.mu.Unlock()
			if redir == "" {
				_ = nc.Reject(ssh.ConnectionFailed, "no redirect")
				continue
			}
			target, err := net.Dial("tcp", redir)
			if err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, creqs, err := nc.Accept()
			if err != nil {
				_ = target.Close()
				continue
			}
			go ssh.DiscardRequests(creqs)
			go pipeConn(ch, target)

		default:
			_ = nc.Reject(ssh.UnknownChannelType, "unknown")
		}
	}
}

func startFakeWorkspaceUnixHTTP(t *testing.T, handler http.Handler) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "workspace.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sockPath
}

func TestViewRelayWorkspaceSuccessAndHardcodedSocketPath(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("F")})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Workspace-Path", r.URL.Path)
		_, _ = w.Write([]byte("hello-workspace"))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	req := v.ok()
	req.Kind = "workspace"
	c, reply := v.request(t, req)
	if !reply.OK || reply.Code != "" {
		t.Fatalf("workspace reply = %+v, want ok", reply)
	}

	// Send a raw HTTP/1.1 request over the relayed byte pipe (no RFB handshake).
	if _, err := io.WriteString(c, "GET /api/v1/health HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("read HTTP response over workspace relay: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hello-workspace" {
		t.Fatalf("HTTP status=%d body=%q, want 200 hello-workspace", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Workspace-Path"); got != "/api/v1/health" {
		t.Fatalf("X-Workspace-Path = %q, want /api/v1/health", got)
	}

	wsGuest.mu.Lock()
	seen := append([]string(nil), wsGuest.seenPaths...)
	wsGuest.mu.Unlock()
	if len(seen) != 1 || seen[0] != WorkspaceSocketPath {
		t.Fatalf("direct-streamlocal paths = %v, want [%s]", seen, WorkspaceSocketPath)
	}
	if n := viewResults(t, v.harness, WorkspaceRelayed); n != 1 {
		t.Fatalf("workspace_relayed counter = %d, want 1", n)
	}
}

func TestViewRelayWorkspaceIsolatedFromVNCConcurrency(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("FRAME")}, func(r *ViewRelay) {
		r.busyWait = 100 * time.Millisecond
		r.workspaceBusyWait = 100 * time.Millisecond
		r.wsPerProject = newKeyedCounter(2)
	})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.vncRedirect = v.xvnc.addr()
	wsGuest.vncPassword = "pw123456"
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	// 1. Open a VNC view (explicit kind: "view"). This fills viewsPerProject = 1.
	vncReq := v.ok()
	vncReq.Kind = "view"
	vncConn, reply := v.request(t, vncReq)
	if !reply.OK {
		t.Fatalf("VNC view failed: %+v", reply)
	}
	clientHandshake(t, vncConn)

	// 2. While VNC is active, open 2 workspace connections on the same project — both must succeed.
	wsReq := v.ok()
	wsReq.Kind = "workspace"
	ws1, reply := v.request(t, wsReq)
	if !reply.OK {
		t.Fatalf("workspace #1 while VNC open failed: %+v", reply)
	}
	ws2, reply := v.request(t, wsReq)
	if !reply.OK {
		t.Fatalf("workspace #2 while VNC open failed: %+v", reply)
	}

	// 3. A 3rd workspace connection hits wsPerProject = 2 -> workspace_busy.
	if _, reply := v.request(t, wsReq); reply.Code != WorkspaceBusy {
		t.Fatalf("workspace #3 = %+v, want %s", reply, WorkspaceBusy)
	}

	// 4. Close VNC, keep both workspace slots full, and verify a new VNC view (kind: "") STILL succeeds!
	_ = vncConn.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, r := v.request(t, v.ok())
		if r.OK {
			clientHandshake(t, c)
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("VNC blocked by active workspace connections: %+v", r)
		}
		time.Sleep(30 * time.Millisecond)
	}
	_ = ws1.Close()
	_ = ws2.Close()
}

func TestViewRelayWorkspaceGlobalCapacityAndUnknownKind(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"}, func(r *ViewRelay) {
		r.wsGlobal = &connCounter{max: 1}
	})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	// Unknown kind is rejected immediately with view_bad_request.
	for _, badKind := range []string{"shell", "direct-tcpip", "preview", "WORKSPACE"} {
		bad := v.ok()
		bad.Kind = badKind
		if _, reply := v.request(t, bad); reply.Code != ViewBadRequest {
			t.Fatalf("kind %q: got %+v, want %s", badKind, reply, ViewBadRequest)
		}
	}

	// Fill wsGlobal = 1.
	wsReq := v.ok()
	wsReq.Kind = "workspace"
	first, reply := v.request(t, wsReq)
	if !reply.OK {
		t.Fatalf("first workspace: %+v", reply)
	}
	other := viewRequest{
		ProjectID: "0193f0c8-2c5a-7000-8000-00000000beef",
		Login:     "other.handle",
		GuestIP:   "10.64.9.9",
		Kind:      "workspace",
	}
	if _, reply := v.request(t, other); reply.Code != WorkspaceCapacity {
		t.Fatalf("past wsGlobal: %+v, want %s", reply, WorkspaceCapacity)
	}
	_ = first.Close()
}

func TestViewRelayWorkspaceUnavailableAndCrossTenantHostPinning(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"})
	// Guest whose sshd rejects direct-streamlocal (workspace daemon not running / ENOENT).
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	v.route(v.project.GuestIP, wsGuest.addr())

	wsReq := v.ok()
	wsReq.Kind = "workspace"
	if _, reply := v.request(t, wsReq); reply.Code != WorkspaceUnavailable {
		t.Fatalf("missing socket: %+v, want %s", reply, WorkspaceUnavailable)
	}
	if n := viewResults(t, v.harness, WorkspaceUnavailable); n != 1 {
		t.Fatalf("workspace_unavailable counter = %d, want 1", n)
	}

	// Impostor guest whose host certificate names only its IP (not req.Login).
	impostor := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.project.GuestIP)
	v.route(v.project.GuestIP, impostor.addr())
	if _, reply := v.request(t, wsReq); reply.Code != WorkspaceDialFailed {
		t.Fatalf("impostor guest: %+v, want %s", reply, WorkspaceDialFailed)
	}
	if n := viewResults(t, v.harness, WorkspaceDialFailed); n != 1 {
		t.Fatalf("workspace_dial_failed counter = %d, want 1", n)
	}

	// Ensure privacy invariant: logs never contain the socket path or guest IP.
	logs := v.logs.String()
	if strings.Contains(logs, WorkspaceSocketPath) || strings.Contains(logs, v.project.GuestIP) {
		t.Fatalf("logs leaked socket path or guest IP: %s", logs)
	}
}

func TestViewRelayWorkspaceStalledSocketDialLeaksNoGoroutine(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"}, func(r *ViewRelay) {
		r.handshake = 300 * time.Millisecond
	})
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.hangStream = true
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	before := runtime.NumGoroutine()
	wsReq := v.ok()
	wsReq.Kind = "workspace"
	c, reply := v.request(t, wsReq)
	if reply.Code != WorkspaceUnavailable {
		t.Fatalf("stalled workspace socket: %+v, want %s", reply, WorkspaceUnavailable)
	}
	_ = c.Close()

	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+3 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+3 {
		t.Fatalf("goroutines %d -> %d after stalled workspace dial", before, after)
	}
}

func (g *fakeStreamLocalGuest) closeAllConns() {
	g.mu.Lock()
	conns := append([]*ssh.ServerConn(nil), g.activeConns...)
	g.activeConns = nil
	g.mu.Unlock()
	for _, sc := range conns {
		_ = sc.Close()
	}
}

func doWorkspaceHealthHTTP(t *testing.T, c net.Conn) string {
	t.Helper()
	if _, err := io.WriteString(c, "GET /api/v1/health HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatalf("write HTTP request: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("read HTTP response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", resp.StatusCode)
	}
	return string(body)
}

func TestViewRelayWorkspacePoolsSSHAcrossRequests(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pooled-ok"))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	req := v.ok()
	req.Kind = "workspace"
	for i := 0; i < 5; i++ {
		c, reply := v.request(t, req)
		if !reply.OK {
			t.Fatalf("request #%d failed: %+v", i, reply)
		}
		if got := doWorkspaceHealthHTTP(t, c); got != "pooled-ok" {
			t.Fatalf("request #%d body = %q, want pooled-ok", i, got)
		}
		_ = c.Close()
	}

	if got := wsGuest.handshakes.Load(); got != 1 {
		t.Fatalf("SSH handshakes across 5 sequential workspace requests = %d, want 1", got)
	}

	// Two concurrent streams also multiplex onto the same pooled SSH connection.
	c1, r1 := v.request(t, req)
	if !r1.OK {
		t.Fatalf("concurrent #1 failed: %+v", r1)
	}
	c2, r2 := v.request(t, req)
	if !r2.OK {
		t.Fatalf("concurrent #2 failed: %+v", r2)
	}
	if got := doWorkspaceHealthHTTP(t, c1); got != "pooled-ok" {
		t.Fatalf("concurrent #1 body = %q", got)
	}
	if got := doWorkspaceHealthHTTP(t, c2); got != "pooled-ok" {
		t.Fatalf("concurrent #2 body = %q", got)
	}
	_ = c1.Close()
	_ = c2.Close()

	if got := wsGuest.handshakes.Load(); got != 1 {
		t.Fatalf("SSH handshakes after concurrent requests = %d, want 1", got)
	}
}

func TestViewRelayWorkspacePoolRecoversFromDroppedSSH(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("recovered-ok"))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	req := v.ok()
	req.Kind = "workspace"

	c1, r1 := v.request(t, req)
	if !r1.OK {
		t.Fatalf("initial request failed: %+v", r1)
	}
	if got := doWorkspaceHealthHTTP(t, c1); got != "recovered-ok" {
		t.Fatalf("initial body = %q", got)
	}
	_ = c1.Close()

	// Drop the guest SSH connection out from under the idle pool entry.
	wsGuest.closeAllConns()
	time.Sleep(40 * time.Millisecond)

	c2, r2 := v.request(t, req)
	if !r2.OK {
		t.Fatalf("post-drop request failed: %+v", r2)
	}
	if got := doWorkspaceHealthHTTP(t, c2); got != "recovered-ok" {
		t.Fatalf("post-drop body = %q", got)
	}
	_ = c2.Close()

	if got := wsGuest.handshakes.Load(); got != 2 {
		t.Fatalf("SSH handshakes after drop+recovery = %d, want 2", got)
	}
}

func TestViewRelayWorkspacePoolActiveStreamSurvivesIdleTTL(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456"}, func(r *ViewRelay) {
		r.wsSSHPool = newWorkspaceSSHPool(nil, 60*time.Millisecond)
	})
	holdCh := make(chan struct{})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("open\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-holdCh
			_, _ = w.Write([]byte("done\n"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	req := v.ok()
	req.Kind = "workspace"
	streamConn, reply := v.request(t, req)
	if !reply.OK {
		t.Fatalf("stream open failed: %+v", reply)
	}
	if _, err := io.WriteString(streamConn, "GET /stream HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(streamConn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("stream ReadResponse: %v", err)
	}
	firstLine, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || firstLine != "open\n" {
		t.Fatalf("first chunk = %q err=%v", firstLine, err)
	}

	// Hold past 2x idleTTL while stream is active: pool must NOT close the SSH connection.
	time.Sleep(150 * time.Millisecond)
	close(holdCh)
	rest, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	_ = streamConn.Close()
	if err != nil || string(rest) != "done\n" {
		t.Fatalf("second chunk after idleTTL = %q err=%v", string(rest), err)
	}

	if got := wsGuest.handshakes.Load(); got != 1 {
		t.Fatalf("handshakes = %d, want 1", got)
	}
}

func TestViewRelayWorkspaceColdParallelRequestsSingleflightOneSSHHandshake(t *testing.T) {
	v := newViewHarness(t, &fakeXvnc{password: "pw123456", frame: []byte("F")})
	sockPath := startFakeWorkspaceUnixHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok:" + r.URL.Path))
	}))
	wsGuest := newFakeStreamLocalGuest(t, v.ca, v.project.ID, v.login)
	wsGuest.mu.Lock()
	wsGuest.socketTarget = sockPath
	wsGuest.mu.Unlock()
	v.route(v.project.GuestIP, wsGuest.addr())

	// Fire 8 concurrent cold requests simultaneously (mirroring Workspace startup burst).
	const burst = 8
	var wg sync.WaitGroup
	errs := make(chan error, burst)
	startGate := make(chan struct{})
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			req := v.ok()
			req.Kind = "workspace"
			conn, reply := v.request(t, req)
			if !reply.OK {
				errs <- fmt.Errorf("req %d refused: %+v", idx, reply)
				return
			}
			defer func() { _ = conn.Close() }()
			if _, err := io.WriteString(conn, fmt.Sprintf("GET /r%d HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n", idx)); err != nil {
				errs <- err
				return
			}
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				errs <- err
				return
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || string(body) != fmt.Sprintf("ok:/r%d", idx) {
				errs <- fmt.Errorf("req %d body=%q err=%v", idx, string(body), err)
			}
		}(i)
	}
	close(startGate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// Singleflight must collapse the 8-way cold thundering herd into 1 SSH handshake.
	if got := wsGuest.handshakes.Load(); got != 1 {
		t.Fatalf("cold parallel burst performed %d SSH handshakes, want 1", got)
	}
}
