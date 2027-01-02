package desktopd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/workspace"
	"github.com/heracraft/repose/internal/wsframe"
)

func startDemoServer(t *testing.T) (*Server, EndpointInfo, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "sub", "desktopd.sock")
	srv, err := NewServer(Config{
		Mode:       "demo",
		SocketPath: sock,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, info, "http://" + info.Addr
}

func authedReq(t *testing.T, method, urlStr, token string, body any) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, urlStr, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, urlStr, err)
	}
	return resp
}

func decodeResp(t *testing.T, resp *http.Response, dst any) {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal %s: %v", string(b), err)
	}
}

func TestSecurityAuthOriginLoopbackAndUnixSocket(t *testing.T) {
	// Reject non-loopback bind addresses.
	for _, bad := range []string{"0.0.0.0:8080", "192.168.1.10:8080", ":8080", "[::]:8080"} {
		if _, err := NewServer(Config{Mode: "demo", ListenAddr: bad}); err == nil {
			t.Fatalf("expected error for non-loopback bind %q", bad)
		}
	}

	_, info, base := startDemoServer(t)

	// Verify Unix socket permissions (0600) and parent dir (0700).
	st, err := os.Stat(info.Socket)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket perm = %o, want 0600", got)
	}
	dirSt, err := os.Stat(filepath.Dir(info.Socket))
	if err != nil {
		t.Fatalf("stat socket dir: %v", err)
	}
	if got := dirSt.Mode().Perm(); got != 0o700 {
		t.Fatalf("socket dir perm = %o, want 0700", got)
	}

	// Refuses second daemon on live socket.
	if _, err := ListenUnixSocket(info.Socket); err == nil {
		t.Fatalf("expected ListenUnixSocket to refuse active socket")
	}

	// Missing token -> 401.
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/health", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token status = %d, want 401", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Wrong token -> 401.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/health", "deadbeef", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token status = %d, want 401", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Non-loopback Origin -> 403.
	req, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "https://evil.example.com")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("origin req: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-loopback origin status = %d, want 403", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Arbitrary loopback preview Origin is rejected by default -> 403 (no CORS reflection).
	req, _ = http.NewRequest(http.MethodGet, base+"/desktop/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "http://localhost:5173")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("loopback preview origin req: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unconfigured loopback origin status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unconfigured loopback origin leaked ACAO = %q, want empty", got)
	}
	_ = resp.Body.Close()

	// Trusted Electron custom protocol Origin -> 200; wrong host -> 403.
	req, _ = http.NewRequest(http.MethodGet, base+"/desktop/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "repose-app://desktop")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("desktop protocol origin req: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("desktop protocol origin status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Values("Access-Control-Allow-Origin"); len(got) != 1 || got[0] != "repose-app://desktop" {
		t.Fatalf("Access-Control-Allow-Origin = %#v, want [repose-app://desktop]", got)
	}
	if got := resp.Header.Get("Access-Control-Expose-Headers"); got != "ETag, Content-Disposition" {
		t.Fatalf("Access-Control-Expose-Headers = %q, want %q", got, "ETag, Content-Disposition")
	}
	_ = resp.Body.Close()

	// CORS OPTIONS preflight caches for 24h via Access-Control-Max-Age.
	req, _ = http.NewRequest(http.MethodOptions, base+"/desktop/v1/health", nil)
	req.Header.Set("Origin", "repose-app://desktop")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "authorization, if-none-match")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("desktop protocol preflight req: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("desktop protocol preflight status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Max-Age"); got != "86400" {
		t.Fatalf("Access-Control-Max-Age = %q, want 86400", got)
	}
	_ = resp.Body.Close()

	req, _ = http.NewRequest(http.MethodGet, base+"/desktop/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "repose-app://evil")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("untrusted protocol origin req: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("untrusted protocol origin status = %d, want 403", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Connect over Unix socket directly.
	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", info.Socket)
			},
		},
	}
	uReq, _ := http.NewRequest(http.MethodGet, "http://localhost/desktop/v1/health", nil)
	uReq.Header.Set("Authorization", "Bearer "+info.Token)
	uResp, err := unixClient.Do(uReq)
	if err != nil {
		t.Fatalf("unix socket GET /health: %v", err)
	}
	var health HealthResponse
	decodeResp(t, uResp, &health)
	if !health.OK || health.Mode != "demo" || !health.Authenticated {
		t.Fatalf("unexpected health over unix socket: %+v", health)
	}
}

func TestStaleUnixSocketReplaced(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "stale.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("seed unix listen: %v", err)
	}
	// Close listener without removing file to simulate a crashed daemon leaving a stale socket.
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = ln.Close()

	ln2, err := ListenUnixSocket(sock)
	if err != nil {
		t.Fatalf("ListenUnixSocket should replace stale socket: %v", err)
	}
	_ = ln2.Close()
}

func TestDemoFleetTunnelsBridgeAsksAndSSE(t *testing.T) {
	_, info, base := startDemoServer(t)

	// Open SSE stream first to verify live event broadcasts.
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/desktop/v1/events", nil)
	sseReq.Header.Set("Authorization", "Bearer "+info.Token)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	eventsCh := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if ev, ok := strings.CutPrefix(line, "event: "); ok {
				eventsCh <- strings.TrimSpace(ev)
			}
		}
	}()

	waitEvent := func(want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-eventsCh:
				if ev == want {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for SSE event %q", want)
			}
		}
	}

	// Fleet check.
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	var fleet FleetResponse
	decodeResp(t, resp, &fleet)
	if len(fleet.Machines) < 3 {
		t.Fatalf("expected >= 3 demo machines, got %d", len(fleet.Machines))
	}

	// Wake billing-worker.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/billing-worker/wake", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wake status = %d", resp.StatusCode)
	}
	var actResp MachineActionResponse
	decodeResp(t, resp, &actResp)
	if actResp.Machine.Resting != nil {
		t.Fatalf("expected billing-worker awake, resting=%+v", actResp.Machine.Resting)
	}
	waitEvent("fleet_updated")

	// Reverse port validation: denied laptop ports (9222, 9229, 2375, 2376) -> 403 port_denied.
	for _, denied := range []int{9222, 9229, 2375, 2376} {
		resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/tunnels/reverse", info.Token, AddReverseRequest{
			LaptopPort: denied,
		})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("denied port %d status = %d, want 403", denied, resp.StatusCode)
		}
		var env ErrorEnvelope
		decodeResp(t, resp, &env)
		if env.Error.Code != "port_denied" {
			t.Fatalf("denied port %d code = %q, want port_denied", denied, env.Error.Code)
		}
	}

	// Add valid reverse port 11434 -> 201 + tunnel_updated.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/tunnels/reverse", info.Token, AddReverseRequest{
		LaptopPort: 11434,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add reverse 11434 status = %d, want 201", resp.StatusCode)
	}
	var revResp AddReverseResponse
	decodeResp(t, resp, &revResp)
	if revResp.Reverse.MachinePort != 11434 || revResp.Reverse.Process != "ollama" {
		t.Fatalf("unexpected reverse response: %+v", revResp)
	}
	waitEvent("tunnel_updated")

	// Delete reverse port 11434 -> 200.
	resp = authedReq(t, http.MethodDelete, base+"/desktop/v1/machines/kanali/tunnels/reverse/11434", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete reverse status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	waitEvent("tunnel_updated")

	// Toggle auto-forward off -> 200 + clears forwards.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/tunnels/auto", info.Token, AutoForwardRequest{Enabled: false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("auto-forward off status = %d", resp.StatusCode)
	}
	var afResp AutoForwardResponse
	decodeResp(t, resp, &afResp)
	if afResp.AutoForwardEnabled || len(afResp.Forwards) != 0 {
		t.Fatalf("expected auto-forward disabled with 0 forwards: %+v", afResp)
	}

	// Chrome bridge start -> 200 + bridge_updated; second start -> 409 bridge_held; stop -> 200.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/bridge/start", info.Token, BridgeStartRequest{
		Allow: []string{"github.com", "*.repose.run"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bridge start status = %d", resp.StatusCode)
	}
	var brStatus BridgeStatus
	decodeResp(t, resp, &brStatus)
	if !brStatus.Active || brStatus.State != "active" || len(brStatus.Allow) != 2 {
		t.Fatalf("unexpected bridge status: %+v", brStatus)
	}
	waitEvent("bridge_updated")

	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/bridge/start", info.Token, BridgeStartRequest{})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate bridge start status = %d, want 409", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Live allowlist update while active succeeds in place without 409.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/bridge/start", info.Token, BridgeStartRequest{
		Allow:       []string{"github.com", "*.repose.run", "vercel.com"},
		UpdateAllow: true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("live allowlist update status = %d, want 200", resp.StatusCode)
	}
	decodeResp(t, resp, &brStatus)
	if !brStatus.Active || brStatus.State != "active" || len(brStatus.Allow) != 3 {
		t.Fatalf("unexpected live-updated bridge status: %+v", brStatus)
	}
	waitEvent("bridge_updated")

	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/bridge/stop", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bridge stop status = %d", resp.StatusCode)
	}
	decodeResp(t, resp, &brStatus)
	if brStatus.Active || brStatus.State != "inactive" {
		t.Fatalf("expected inactive bridge: %+v", brStatus)
	}

	// Open editor -> claude link & unknown editor refusal.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/open-editor", info.Token, OpenEditorRequest{Editor: "claude"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("open-editor claude status = %d", resp.StatusCode)
	}
	var edResp OpenEditorResponse
	decodeResp(t, resp, &edResp)
	if !strings.HasPrefix(edResp.Link, "claude://code/new?ssh_host=kanali.repose") {
		t.Fatalf("unexpected claude link: %q", edResp.Link)
	}

	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/open-editor", info.Token, OpenEditorRequest{Editor: "notepad"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown editor status = %d, want 400", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Asks list & reply.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/asks", info.Token, nil)
	var asks AsksResponse
	decodeResp(t, resp, &asks)
	if len(asks.Asks) < 2 {
		t.Fatalf("expected >= 2 demo asks, got %d", len(asks.Asks))
	}
	firstAsk := asks.Asks[0]
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/asks/"+firstAsk.ID+"/reply", info.Token, AskReplyRequest{
		Decision: "grant",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reply ask status = %d", resp.StatusCode)
	}
	var replyResp AskReplyResponse
	decodeResp(t, resp, &replyResp)
	if !replyResp.OK || replyResp.Ask.State != "answered" {
		t.Fatalf("unexpected reply response: %+v", replyResp)
	}
	waitEvent("ask_updated")

	// Workspace send message -> streams workspace_event deltas!
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/threads/0194c000-0000-7000-8000-000000000001/messages", info.Token, map[string]string{
		"text": "Verify live streaming works",
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("send message status = %d, want 202", resp.StatusCode)
	}
	_ = resp.Body.Close()
	waitEvent("workspace_event")
}

func TestDemoRFBAndPTYWebSockets(t *testing.T) {
	_, info, base := startDemoServer(t)

	// Start browser first.
	resp := authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/browser/start", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("browser start status = %d", resp.StatusCode)
	}
	var bs BrowserStatus
	decodeResp(t, resp, &bs)
	if !bs.Active || bs.Transport != "demo_rfb" || bs.Width != 1280 || bs.Height != 800 {
		t.Fatalf("unexpected browser status: %+v", bs)
	}

	// Connect to RFB WebSocket using ?token= fallback and complete RFB 3.8 handshake + 1 frame!
	rfbURL := "ws://" + info.Addr + bs.RFBWSPath + "?token=" + info.Token
	conn, br, err := dialUpstreamWS(context.Background(), rfbURL, nil, "binary")
	if err != nil {
		t.Fatalf("dial RFB WS: %v", err)
	}
	defer func() { _ = conn.Close() }()

	var pending []byte
	readWSBin := func(want int) []byte {
		t.Helper()
		for len(pending) < want {
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			_, payload, _, rerr := wsframe.ReadMessage(br, 8<<20, func(f wsframe.Frame) error { return nil })
			if rerr != nil {
				t.Fatalf("read ws bin: %v", rerr)
			}
			pending = append(pending, payload...)
		}
		out := append([]byte(nil), pending[:want]...)
		pending = pending[want:]
		return out
	}
	writeWSBin := func(b []byte) {
		t.Helper()
		if _, werr := conn.Write(wsframe.Encode(wsframe.OpBinary, b, true)); werr != nil {
			t.Fatalf("write ws bin: %v", werr)
		}
	}

	// Server -> Client version "RFB 003.008\n"
	ver := readWSBin(12)
	if string(ver) != "RFB 003.008\n" {
		t.Fatalf("rfb version = %q", string(ver))
	}
	writeWSBin([]byte("RFB 003.008\n"))

	// Server -> Client security types: [1, 1] (None)
	sec := readWSBin(2)
	if sec[0] != 1 || sec[1] != 1 {
		t.Fatalf("unexpected security types: %v", sec)
	}
	writeWSBin([]byte{1})

	// SecurityResult OK (0)
	res := readWSBin(4)
	if binary.BigEndian.Uint32(res) != 0 {
		t.Fatalf("security result = %v", res)
	}

	// ClientInit (shared=1)
	writeWSBin([]byte{1})

	// ServerInit (24 bytes + desktop name)
	si := readWSBin(24)
	w := binary.BigEndian.Uint16(si[0:2])
	h := binary.BigEndian.Uint16(si[2:4])
	nameLen := binary.BigEndian.Uint32(si[20:24])
	if w != 1280 || h != 800 || nameLen == 0 {
		t.Fatalf("unexpected ServerInit: w=%d h=%d nameLen=%d", w, h, nameLen)
	}
	_ = readWSBin(int(nameLen))

	// Send PointerEvent + KeyEvent + small FramebufferUpdateRequest (16x16).
	writeWSBin([]byte{5, 1, 0, 100, 0, 100}) // click at (100,100)
	writeWSBin([]byte{4, 1, 0, 0, 0, 0, 0, 'A'})
	var fbuReq [10]byte
	fbuReq[0] = 3 // FramebufferUpdateRequest
	fbuReq[1] = 0 // non-incremental
	binary.BigEndian.PutUint16(fbuReq[6:8], 16)
	binary.BigEndian.PutUint16(fbuReq[8:10], 16)
	writeWSBin(fbuReq[:])

	// Expect FramebufferUpdate: 4 byte header + 12 byte rect header + 16*16*4 pixels = 1040 bytes.
	fbu := readWSBin(16 + 16*16*4)
	if fbu[0] != 0 || binary.BigEndian.Uint16(fbu[2:4]) != 1 {
		t.Fatalf("unexpected FBU header: %v", fbu[:16])
	}
	_ = conn.Close()

	// Connect to Demo PTY WebSocket and execute 'pwd' + resize + 'exit'.
	ptyURL := "ws://" + info.Addr + "/desktop/v1/machines/kanali/workspace/ws/v1/pty?cols=100&rows=30&token=" + info.Token
	pConn, pBR, err := dialUpstreamWS(context.Background(), ptyURL, nil, "")
	if err != nil {
		t.Fatalf("dial PTY WS: %v", err)
	}
	defer func() { _ = pConn.Close() }()

	// Read welcome banner.
	_, banner, _, err := wsframe.ReadMessage(pBR, 64<<10, func(f wsframe.Frame) error { return nil })
	if err != nil || !strings.Contains(string(banner), "Repose demo shell") {
		t.Fatalf("unexpected PTY banner: %q err=%v", string(banner), err)
	}
	// Send JSON resize control frame.
	_, _ = pConn.Write(wsframe.Encode(wsframe.OpText, []byte(`{"type":"resize","cols":120,"rows":40}`), true))
	// Run pwd.
	_, _ = pConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("pwd\r"), true))

	var output strings.Builder
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(output.String(), "/home/dev/kanali") {
		_ = pConn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		_, p, _, rerr := wsframe.ReadMessage(pBR, 64<<10, func(f wsframe.Frame) error { return nil })
		if rerr != nil {
			break
		}
		output.Write(p)
	}
	if !strings.Contains(output.String(), "/home/dev/kanali") {
		t.Fatalf("expected pwd output in PTY, got %q", output.String())
	}
	_, _ = pConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("exit\r"), true))
	_ = base
}

func TestLocalEmbeddedMode(t *testing.T) {
	dir := t.TempDir()
	srv, err := NewServer(Config{
		Mode:       "local",
		SocketPath: "",
		ListenAddr: "127.0.0.1:0",
		LocalDir:   dir,
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer local: %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start local: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	base := "http://" + info.Addr

	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/health", info.Token, nil)
	var health HealthResponse
	decodeResp(t, resp, &health)
	if health.Mode != "local" || !health.Authenticated || health.AuthSource != "local" {
		t.Fatalf("unexpected local health: %+v", health)
	}

	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	var fleet FleetResponse
	decodeResp(t, resp, &fleet)
	if len(fleet.Machines) != 1 || !fleet.Machines[0].IsLocal {
		t.Fatalf("unexpected local fleet: %+v", fleet)
	}

	// Hit embedded workspace /api/v1/health through workspace proxy.
	slug := fleet.Machines[0].Slug
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/"+slug+"/workspace/api/v1/health", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("embedded workspace health status = %d", resp.StatusCode)
	}
	var wsHealth map[string]any
	decodeResp(t, resp, &wsHealth)
	if ok, _ := wsHealth["ok"].(bool); !ok {
		t.Fatalf("expected embedded workspace ok=true, got %+v", wsHealth)
	}
}

func TestCloudModeProxyAndStreamTicket(t *testing.T) {
	var sawSecretHeader bool
	var sawStreamCookie bool
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me":
			if r.Header.Get("Authorization") != "Bearer test-cloud-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"id": "u-1", "handle": "alex", "email": "alex@example.com",
				"billing": map[string]any{"status": "active", "plan": "pro"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects":
			writeJSON(w, http.StatusOK, []map[string]any{
				{
					"id": "proj-1", "name": "kanali", "slug": "kanali",
					"class": "large", "state": "running", "created_at": nowRFC3339(),
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/questions":
			writeJSON(w, http.StatusOK, map[string]any{"questions": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/proj-1/workspace/threads":
			if r.Header.Get("Authorization") == "Bearer test-cloud-token" {
				sawSecretHeader = true
			}
			writeJSON(w, http.StatusOK, map[string]any{"threads": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/proj-1/workspace/stream-ticket":
			http.SetCookie(w, &http.Cookie{Name: "repose_ws_stream", Value: "ticket-xyz", Path: "/v1/workspace/stream"})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":          true,
				"events_path": "/v1/workspace/stream/events",
				"pty_path":    "/v1/workspace/stream/pty",
				"expires_at":  time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/workspace/stream/events":
			if ck, err := r.Cookie("repose_ws_stream"); err == nil && ck.Value == "ticket-xyz" {
				sawStreamCookie = true
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "event: thread.updated\ndata: {\"ok\":true}\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	t.Setenv("REPOSE_TOKEN", "test-cloud-token")
	srv, err := NewServer(Config{
		Mode:       "cloud",
		SocketPath: "",
		ListenAddr: "127.0.0.1:0",
		APIURL:     apiSrv.URL + "/v1",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer cloud: %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start cloud: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	base := "http://" + info.Addr

	// Fleet check via mock control plane.
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	var fleet FleetResponse
	decodeResp(t, resp, &fleet)
	if len(fleet.Machines) != 1 || fleet.Machines[0].Slug != "kanali" {
		t.Fatalf("unexpected cloud fleet: %+v", fleet)
	}

	// HTTP workspace proxy check.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
	if resp.StatusCode != http.StatusOK || !sawSecretHeader {
		t.Fatalf("workspace HTTP proxy failed: status=%d sawAuth=%v", resp.StatusCode, sawSecretHeader)
	}
	_ = resp.Body.Close()

	// Transparent stream-ticket SSE proxy check.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/events/stream", info.Token, nil)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !sawStreamCookie || !strings.Contains(string(body), "thread.updated") {
		t.Fatalf("cloud SSE stream-ticket proxy failed: status=%d sawCookie=%v body=%q", resp.StatusCode, sawStreamCookie, string(body))
	}
}

func TestSecretAskNeverEchoedInReply(t *testing.T) {
	srv, info, base := startDemoServer(t)
	db := srv.backend.(*demoBackend)
	secretAskID := newID()
	db.mu.Lock()
	db.asks[secretAskID] = &DesktopAsk{
		ID:        secretAskID,
		Machine:   "kanali",
		ProjectID: db.machines["kanali"].ID,
		Kind:      "secret",
		Agent:     "claude",
		Text:      "Need STRIPE_KEY",
		Options:   []string{},
		State:     "pending",
		Secret:    "STRIPE_KEY",
		CreatedAt: nowRFC3339(),
		ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	db.askOrder = append(db.askOrder, secretAskID)
	db.mu.Unlock()

	secretVal := "sk_live_super_secret_12345"
	resp := authedReq(t, http.MethodPost, base+"/desktop/v1/asks/"+secretAskID+"/reply", info.Token, AskReplyRequest{
		Decision:       "answer",
		SecretValueB64: base64.StdEncoding.EncodeToString([]byte(secretVal)),
	})
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("secret reply status = %d body = %s", resp.StatusCode, string(rawBody))
	}
	if strings.Contains(string(rawBody), secretVal) {
		t.Fatalf("secret value leaked in response body!")
	}
}

func TestDemoWorkspaceFSSchemaGitDiffAndMutations(t *testing.T) {
	_, info, base := startDemoServer(t)

	// 1. /fs root directory matches workspace.FsResponse schema.
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/fs?path=", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /fs root status = %d", resp.StatusCode)
	}
	var rootFS workspace.FsResponse
	decodeResp(t, resp, &rootFS)
	if rootFS.Kind != workspace.FsKindDir || rootFS.Name != "kanali" || len(rootFS.Entries) == 0 {
		t.Fatalf("unexpected root fs response: %+v", rootFS)
	}
	foundReadme := false
	foundInternal := false
	for _, e := range rootFS.Entries {
		if e.Name == "README.md" && e.Kind == workspace.FsKindMarkdown && e.SizeBytes > 0 {
			foundReadme = true
		}
		if e.Name == "internal" && e.Kind == workspace.FsKindDir {
			foundInternal = true
		}
	}
	if !foundReadme || !foundInternal {
		t.Fatalf("missing expected entries in root fs: %+v", rootFS.Entries)
	}

	// 2. /fs for a file returns content and file metadata.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/fs?path=README.md", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /fs file status = %d", resp.StatusCode)
	}
	var fileFS workspace.FsResponse
	decodeResp(t, resp, &fileFS)
	if fileFS.Kind != workspace.FsKindMarkdown || fileFS.Name != "README.md" || !strings.Contains(fileFS.Content, "Repose") || fileFS.LineCount == 0 {
		t.Fatalf("unexpected file fs response: %+v", fileFS)
	}

	// 3. /git matches workspace.GitState schema.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/git", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /git status = %d", resp.StatusCode)
	}
	var gitState workspace.GitState
	decodeResp(t, resp, &gitState)
	if len(gitState.Worktrees) != 1 || gitState.ActiveWorktree == "" || len(gitState.Files) < 3 {
		t.Fatalf("unexpected git state: %+v", gitState)
	}

	// 4. /git/diff returns unified, old_content, new_content (workspace.GitDiffResponse).
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/git/diff?path=internal/desktopd/rfb.go", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /git/diff status = %d", resp.StatusCode)
	}
	var diffResp workspace.GitDiffResponse
	decodeResp(t, resp, &diffResp)
	if diffResp.Path != "internal/desktopd/rfb.go" || !strings.Contains(diffResp.Unified, "pendingUpdate") || diffResp.OldContent == "" || diffResp.NewContent == "" {
		t.Fatalf("unexpected git diff response: %+v", diffResp)
	}

	// 5. POST /api/v1/threads (top-level shorthand) creates a thread cleanly.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, map[string]any{
		"title": "Test created thread",
		"agent": "claude",
		"model": "claude-sonnet-4-5",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/threads status = %d, want 201", resp.StatusCode)
	}
	var created demoThread
	decodeResp(t, resp, &created)
	if created.ID == "" || created.Title != "Test created thread" || created.Machine != "kanali" {
		t.Fatalf("unexpected created thread: %+v", created)
	}

	// 6. POST /api/v1/git/commit commits staged files and increments ahead.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/workspace/api/v1/git/commit", info.Token, workspace.GitCommitRequest{
		Message: "Fix demo workspace schemas",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/git/commit status = %d, want 200", resp.StatusCode)
	}
	var commitResp workspace.GitCommitResponse
	decodeResp(t, resp, &commitResp)
	if commitResp.SHA == "" || commitResp.Summary != "Fix demo workspace schemas" {
		t.Fatalf("unexpected commit response: %+v", commitResp)
	}
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/git", info.Token, nil)
	var afterCommit workspace.GitState
	decodeResp(t, resp, &afterCommit)
	if afterCommit.Ahead != gitState.Ahead+1 || len(afterCommit.Files) >= len(gitState.Files) {
		t.Fatalf("expected commit to clear staged files and increment ahead: before=%+v after=%+v", gitState, afterCommit)
	}
}

func TestDemoRFBIncrementalUpdateAfterPointerAndKey(t *testing.T) {
	_, info, base := startDemoServer(t)

	resp := authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/browser/start", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("browser start status = %d", resp.StatusCode)
	}
	var bs BrowserStatus
	decodeResp(t, resp, &bs)

	rfbURL := "ws://" + info.Addr + bs.RFBWSPath + "?token=" + info.Token
	conn, br, err := dialUpstreamWS(context.Background(), rfbURL, nil, "binary")
	if err != nil {
		t.Fatalf("dial RFB WS: %v", err)
	}
	defer func() { _ = conn.Close() }()

	var pending []byte
	readWSBin := func(want int) []byte {
		t.Helper()
		for len(pending) < want {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, payload, _, rerr := wsframe.ReadMessage(br, 8<<20, func(f wsframe.Frame) error { return nil })
			if rerr != nil {
				t.Fatalf("read ws bin (need %d, have %d): %v", want, len(pending), rerr)
			}
			pending = append(pending, payload...)
		}
		out := append([]byte(nil), pending[:want]...)
		pending = pending[want:]
		return out
	}
	writeWSBin := func(b []byte) {
		t.Helper()
		if _, werr := conn.Write(wsframe.Encode(wsframe.OpBinary, b, true)); werr != nil {
			t.Fatalf("write ws bin: %v", werr)
		}
	}

	// Complete RFB 3.8 handshake.
	_ = readWSBin(12) // server version
	writeWSBin([]byte("RFB 003.008\n"))
	_ = readWSBin(2) // security types
	writeWSBin([]byte{1})
	_ = readWSBin(4) // SecurityResult
	writeWSBin([]byte{1})
	si := readWSBin(24)
	nameLen := binary.BigEndian.Uint32(si[20:24])
	_ = readWSBin(int(nameLen))

	sendFBUReq := func(incremental byte, rw, rh uint16) {
		var req [10]byte
		req[0] = 3
		req[1] = incremental
		binary.BigEndian.PutUint16(req[6:8], rw)
		binary.BigEndian.PutUint16(req[8:10], rh)
		writeWSBin(req[:])
	}

	// 1. Initial non-incremental frame clears dirty flag.
	sendFBUReq(0, 16, 16)
	fbu1 := readWSBin(16 + 16*16*4)
	if fbu1[0] != 0 || binary.BigEndian.Uint16(fbu1[2:4]) != 1 {
		t.Fatalf("unexpected initial FBU header: %v", fbu1[:16])
	}

	// 2. Send incremental FBU while clean -> server records pendingUpdate, then
	//    send a PointerEvent -> server MUST immediately flush a fresh FramebufferUpdate!
	sendFBUReq(1, 16, 16)
	writeWSBin([]byte{5, 1, 0, 200, 0, 220}) // PointerEvent click at (200, 220)
	fbu2 := readWSBin(16 + 16*16*4)
	if fbu2[0] != 0 || binary.BigEndian.Uint16(fbu2[2:4]) != 1 {
		t.Fatalf("unexpected pointer-triggered FBU header: %v", fbu2[:16])
	}

	// 3. Send another incremental FBU while clean -> send a KeyEvent -> must flush!
	sendFBUReq(1, 16, 16)
	writeWSBin([]byte{4, 1, 0, 0, 0, 0, 0, 'X'})
	fbu3 := readWSBin(16 + 16*16*4)
	if fbu3[0] != 0 || binary.BigEndian.Uint16(fbu3[2:4]) != 1 {
		t.Fatalf("unexpected key-triggered FBU header: %v", fbu3[:16])
	}
}

func TestDemoWorkspaceStateSyncAndConflict(t *testing.T) {
	_, info, base := startDemoServer(t)

	doReq := func(method string, headers map[string]string, body []byte) (*http.Response, []byte) {
		t.Helper()
		var br io.Reader
		if body != nil {
			br = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, base+"/desktop/v1/workspace-state", br)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+info.Token)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s /workspace-state: %v", method, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, raw
	}

	// 1. Initial GET -> 200 with revision 0, state null, ETag, Cache-Control: no-store.
	resp, raw := doReq(http.MethodGet, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial GET status = %d, want 200: %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("ETag"); got != `"ws-rev-0"` {
		t.Fatalf("initial ETag = %q, want %q", got, `"ws-rev-0"`)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var env struct {
		UserID    string          `json:"user_id"`
		Revision  int64           `json:"revision"`
		UpdatedAt *string         `json:"updated_at"`
		State     json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode initial env: %v", err)
	}
	if env.Revision != 0 || env.UserID == "" || string(env.State) != "null" {
		t.Fatalf("unexpected initial envelope: %+v", env)
	}

	// 2. Conditional GET with matching If-None-Match -> 304 Not Modified.
	resp, raw = doReq(http.MethodGet, map[string]string{"If-None-Match": `"ws-rev-0"`}, nil)
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional GET status = %d, want 304", resp.StatusCode)
	}
	if len(raw) != 0 {
		t.Fatalf("304 body length = %d, want 0", len(raw))
	}
	if got := resp.Header.Get("ETag"); got != `"ws-rev-0"` {
		t.Fatalf("304 ETag = %q, want %q", got, `"ws-rev-0"`)
	}

	// 3. PUT base_revision 0 -> 200 with revision 1 and updated ETag.
	payload := []byte(`{"base_revision":0,"state":{"version":1,"rail_group_mode":"groups","chat_font_size":15}}`)
	resp, raw = doReq(http.MethodPut, map[string]string{"Content-Type": "application/json"}, payload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200: %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("ETag"); got != `"ws-rev-1"` {
		t.Fatalf("PUT ETag = %q, want %q", got, `"ws-rev-1"`)
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode PUT env: %v", err)
	}
	if env.Revision != 1 || env.UpdatedAt == nil {
		t.Fatalf("unexpected PUT envelope: %+v", env)
	}

	// 4. Identical canonical PUT at base_revision 1 -> idempotent no-op (revision stays 1).
	samePayload := []byte(`{"base_revision":1,"state":{"chat_font_size":15,"rail_group_mode":"groups","version":1}}`)
	resp, raw = doReq(http.MethodPut, map[string]string{"Content-Type": "application/json"}, samePayload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("idempotent PUT status = %d, want 200: %s", resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode idempotent PUT: %v", err)
	}
	if env.Revision != 1 {
		t.Fatalf("idempotent PUT bumped revision to %d, want 1", env.Revision)
	}

	// 5. Stale base_revision 0 -> 409 Conflict with latest state in error.detail.
	stalePayload := []byte(`{"base_revision":0,"state":{"version":1,"rail_group_mode":"recent","chat_font_size":16}}`)
	resp, raw = doReq(http.MethodPut, map[string]string{"Content-Type": "application/json"}, stalePayload)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale PUT status = %d, want 409: %s", resp.StatusCode, raw)
	}
	var errEnv struct {
		Error struct {
			Code   string `json:"code"`
			Detail struct {
				UserID   string         `json:"user_id"`
				Revision int64          `json:"revision"`
				State    map[string]any `json:"state"`
			} `json:"detail"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &errEnv); err != nil {
		t.Fatalf("decode 409 body: %v", err)
	}
	if errEnv.Error.Code != "conflict" || errEnv.Error.Detail.Revision != 1 || errEnv.Error.Detail.State["rail_group_mode"] != "groups" {
		t.Fatalf("unexpected 409 envelope: %s", raw)
	}

	// 6. Oversized PUT (> 128 KiB) -> 400 invalid.
	big := bytes.Repeat([]byte("a"), 130<<10)
	oversized := append([]byte(`{"base_revision":1,"state":{"blob":"`), big...)
	oversized = append(oversized, []byte(`"}}`)...)
	resp, raw = doReq(http.MethodPut, map[string]string{"Content-Type": "application/json"}, oversized)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized PUT status = %d, want 400: %s", resp.StatusCode, raw)
	}
}

func TestLocalModeWorkspaceStateReturns501(t *testing.T) {
	srv, err := NewServer(Config{
		Mode:       "local",
		LocalDir:   t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		SocketPath: "",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer(local): %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start(local): %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	base := "http://" + info.Addr

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		var body any
		if method == http.MethodPut {
			body = map[string]any{"base_revision": 0, "state": map[string]any{"version": 1}}
		}
		resp := authedReq(t, method, base+"/desktop/v1/workspace-state", info.Token, body)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("%s local /workspace-state status = %d, want 501", method, resp.StatusCode)
		}
		var errEnv struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		decodeResp(t, resp, &errEnv)
		if errEnv.Error.Code != "not_supported" {
			t.Fatalf("%s local error code = %q, want not_supported", method, errEnv.Error.Code)
		}
	}
}

func TestLocalProxyWorkspaceStripsUpstreamCORSAndPreservesBinaryHeaders(t *testing.T) {
	pngPayload := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R', 0xaa, 0xbb, 0xcc, 0xdd}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"local_machine":"local-box"}`)
		case "/api/v1/machines/local-box/attachments/att-0123456789abcdef":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"att-etag-99"`)
			w.Header().Set("Content-Disposition", `inline; filename="capture.png"`)
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", "X-Leak")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.Header().Set("Set-Cookie", "a=b; HttpOnly")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pngPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	srv, err := NewServer(Config{
		Mode:         "local",
		WorkspaceURL: upstream.URL,
		ListenAddr:   "127.0.0.1:0",
		SocketPath:   "",
		Version:      "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer(local): %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start(local): %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	base := "http://" + info.Addr

	// Prime local slug from upstream health via /fleet.
	fleetResp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	_ = fleetResp.Body.Close()

	req, err := http.NewRequest(http.MethodGet, base+"/desktop/v1/machines/local-box/workspace/api/v1/machines/local-box/attachments/att-0123456789abcdef", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "repose-app://desktop")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET local proxy attachment: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", resp.StatusCode, body)
	}
	if got := resp.Header.Values("Access-Control-Allow-Origin"); len(got) != 1 || got[0] != "repose-app://desktop" {
		t.Fatalf("Access-Control-Allow-Origin = %#v, want single [repose-app://desktop]", got)
	}
	if got := resp.Header.Values("Access-Control-Expose-Headers"); len(got) != 1 || got[0] != "ETag, Content-Disposition" {
		t.Fatalf("Access-Control-Expose-Headers = %#v, want [ETag, Content-Disposition]", got)
	}
	for _, stripped := range []string{
		"Set-Cookie",
		"Access-Control-Allow-Headers",
		"Access-Control-Allow-Methods",
		"Access-Control-Allow-Credentials",
		"Access-Control-Max-Age",
	} {
		if vals := resp.Header.Values(stripped); len(vals) != 0 {
			t.Fatalf("expected %s to be stripped, got %#v", stripped, vals)
		}
	}
	if got := resp.Header.Get("ETag"); got != `"att-etag-99"` {
		t.Fatalf("ETag = %q, want %q", got, `"att-etag-99"`)
	}
	if got := resp.Header.Get("Content-Disposition"); got != `inline; filename="capture.png"` {
		t.Fatalf("Content-Disposition = %q, want %q", got, `inline; filename="capture.png"`)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", got)
	}
	if !bytes.Equal(body, pngPayload) {
		t.Fatalf("binary payload mismatch: got %x, want %x", body, pngPayload)
	}
}

// TestLocalEmbeddedAgentLoginSocketIsItsOwn: the desktop app's local mode
// embeds the workspace server. Its agent-login tmux socket, on which it runs
// kill-server at start to clear its own leftover panes, has a name derived
// from its mode, home and project root: the same at every start of the app
// on that project, another for another project, and never the name the
// machine's own daemon holds on a repose machine.
func TestLocalEmbeddedAgentLoginSocketIsItsOwn(t *testing.T) {
	const production = "repose-agent-login"
	socketOf := func(dir string) string {
		t.Helper()
		lb, err := newLocalBackend("0.1.0-test", "", dir, filepath.Join(t.TempDir(), "archive.db"), nil, NewEventHub())
		if err != nil {
			t.Fatalf("newLocalBackend: %v", err)
		}
		defer lb.Close()
		if lb.wsServer == nil {
			t.Fatal("local mode did not embed a workspace server")
		}
		return lb.wsServer.AgentLoginTmuxSocket()
	}
	project, other := t.TempDir(), t.TempDir()
	first, again, second := socketOf(project), socketOf(project), socketOf(other)
	if first == production || !strings.HasPrefix(first, production+"-") {
		t.Fatalf("the embedded server's socket name is %q, want a derived one", first)
	}
	if first != again {
		t.Errorf("the name changed between two starts on one project: %q then %q", first, again)
	}
	if first == second {
		t.Errorf("two projects share the socket name %q", first)
	}
}
