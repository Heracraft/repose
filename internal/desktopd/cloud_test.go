package desktopd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/cli"
	"github.com/heracraft/repose/internal/wsframe"
)

type fakeDesktopForwarder struct {
	slug     string
	onChange func([]cli.DesktopForwardEntry, int)

	mu      sync.Mutex
	started bool
	stopped bool
	startCh chan struct{}
	stopCh  chan struct{}
}

func newFakeDesktopForwarder(slug string, onChange func([]cli.DesktopForwardEntry, int)) *fakeDesktopForwarder {
	return &fakeDesktopForwarder{
		slug:     slug,
		onChange: onChange,
		startCh:  make(chan struct{}),
		stopCh:   make(chan struct{}),
	}
}

func (f *fakeDesktopForwarder) Start(_ context.Context) {
	f.mu.Lock()
	if !f.started {
		f.started = true
		close(f.startCh)
	}
	f.mu.Unlock()
}

func (f *fakeDesktopForwarder) Stop() {
	f.mu.Lock()
	if !f.stopped {
		f.stopped = true
		close(f.stopCh)
	}
	f.mu.Unlock()
}

func (f *fakeDesktopForwarder) SetReverse(_ []cli.DesktopReverseHeld) {}

func (f *fakeDesktopForwarder) emit(entries []cli.DesktopForwardEntry, pid int) {
	if f.onChange != nil {
		f.onChange(entries, pid)
	}
}

func startCloudTestServer(t *testing.T, apiURL string) (*Server, *cloudBackend, EndpointInfo, string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("REPOSE_TOKEN", "test-cloud-token")

	sock := filepath.Join(t.TempDir(), "cloud.sock")
	srv, err := NewServer(Config{
		Mode:       "cloud",
		APIURL:     apiURL,
		SocketPath: sock,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer(cloud): %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start(cloud): %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	cb, ok := srv.backend.(*cloudBackend)
	if !ok {
		t.Fatalf("expected *cloudBackend, got %T", srv.backend)
	}
	return srv, cb, info, "http://" + info.Addr
}

func TestCloudStartupHealthTunnelsBridgeNeverBlockOnSlowOrUnreachableAPI(t *testing.T) {
	t.Run("hanging_api", func(t *testing.T) {
		hangDone := make(chan struct{})
		defer close(hangDone)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-hangDone:
			case <-time.After(10 * time.Second):
			}
		}))
		defer ts.Close()

		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		t.Setenv("REPOSE_TOKEN", "test-cloud-token")

		startAt := time.Now()
		srv, err := NewServer(Config{
			Mode:       "cloud",
			APIURL:     ts.URL + "/v1",
			SocketPath: filepath.Join(t.TempDir(), "hang.sock"),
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
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}()
		bootElapsed := time.Since(startAt)
		if bootElapsed > 250*time.Millisecond {
			t.Fatalf("cloud startup took %v, want < 250ms", bootElapsed)
		}

		base := "http://" + info.Addr

		// /desktop/v1/health must answer instantaneously from cache even while API hangs.
		hStart := time.Now()
		resp := authedReq(t, http.MethodGet, base+"/desktop/v1/health", info.Token, nil)
		hElapsed := time.Since(hStart)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("health status = %d, want 200", resp.StatusCode)
		}
		var health HealthResponse
		decodeResp(t, resp, &health)
		if !health.OK || health.Mode != "cloud" || !health.Authenticated || health.AuthSource != "env_token" {
			t.Fatalf("unexpected health: %+v", health)
		}
		if hElapsed > 50*time.Millisecond {
			t.Fatalf("health took %v while API hung, want < 50ms", hElapsed)
		}

		// /desktop/v1/tunnels must answer instantaneously.
		tStart := time.Now()
		resp = authedReq(t, http.MethodGet, base+"/desktop/v1/tunnels", info.Token, nil)
		tElapsed := time.Since(tStart)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("tunnels status = %d, want 200", resp.StatusCode)
		}
		_ = resp.Body.Close()
		if tElapsed > 50*time.Millisecond {
			t.Fatalf("tunnels took %v while API hung, want < 50ms", tElapsed)
		}

		// /desktop/v1/machines/{id}/bridge must answer instantaneously.
		bStart := time.Now()
		resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/bridge", info.Token, nil)
		bElapsed := time.Since(bStart)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("bridge status = %d, want 200", resp.StatusCode)
		}
		var bridge BridgeStatus
		decodeResp(t, resp, &bridge)
		if bridge.Machine != "kanali" || bridge.State != "inactive" {
			t.Fatalf("unexpected bridge: %+v", bridge)
		}
		if bElapsed > 50*time.Millisecond {
			t.Fatalf("bridge took %v while API hung, want < 50ms", bElapsed)
		}
	})

	t.Run("unreachable_api", func(t *testing.T) {
		startAt := time.Now()
		srv, _, info, base := startCloudTestServer(t, "http://127.0.0.1:1/v1")
		if d := time.Since(startAt); d > 250*time.Millisecond {
			t.Fatalf("cloud startup with unreachable API took %v, want < 250ms", d)
		}

		hStart := time.Now()
		resp := authedReq(t, http.MethodGet, base+"/desktop/v1/health", info.Token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("health status = %d, want 200", resp.StatusCode)
		}
		_ = resp.Body.Close()
		if d := time.Since(hStart); d > 50*time.Millisecond {
			t.Fatalf("health with unreachable API took %v, want < 50ms", d)
		}

		shutStart := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if d := time.Since(shutStart); d > 500*time.Millisecond {
			t.Fatalf("Shutdown took %v, want < 500ms", d)
		}
	})
}

func TestCloudIPCNoHeadOfLineBlocking(t *testing.T) {
	releaseProjects := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(releaseProjects) })

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			select {
			case <-releaseProjects:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	_, _, info, _ := startCloudTestServer(t, ts.URL+"/v1")

	conn, err := net.DialTimeout("unix", info.Socket, time.Second)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	defer func() { _ = conn.Close() }()

	handshake := "GET /desktop/v1/ipc HTTP/1.1\r\n" +
		"Host: " + info.Addr + "\r\n" +
		"Authorization: Bearer " + info.Token + "\r\n" +
		"Connection: Upgrade\r\n" +
		"Upgrade: repose-ipc-v2\r\n\r\n"
	if _, err := conn.Write([]byte(handshake)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(statusLine, "HTTP/1.1 101") {
		t.Fatalf("handshake status = %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read handshake header: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}

	writeFrame := func(id uint32, p string) {
		var hdr [12]byte
		binary.LittleEndian.PutUint32(hdr[0:4], id)
		hdr[4] = 0 // GET
		hdr[5] = 0
		binary.LittleEndian.PutUint16(hdr[6:8], uint16(len(p)))
		binary.LittleEndian.PutUint32(hdr[8:12], 0)
		if _, err := conn.Write(append(hdr[:], []byte(p)...)); err != nil {
			t.Fatalf("write frame %d: %v", id, err)
		}
	}

	readFrame := func() (uint32, uint16, []byte) {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var hdr [12]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			t.Fatalf("read frame hdr: %v", err)
		}
		id := binary.LittleEndian.Uint32(hdr[0:4])
		status := binary.LittleEndian.Uint16(hdr[4:6])
		flags := binary.LittleEndian.Uint16(hdr[6:8])
		bodyLen := binary.LittleEndian.Uint32(hdr[8:12])
		if flags&ipcV2RespFlagHeaders != 0 {
			var hlenBuf [2]byte
			if _, err := io.ReadFull(br, hlenBuf[:]); err != nil {
				t.Fatalf("read resp hdr len: %v", err)
			}
			hlen := binary.LittleEndian.Uint16(hlenBuf[:])
			if _, err := io.CopyN(io.Discard, br, int64(hlen)); err != nil {
				t.Fatalf("skip resp hdr: %v", err)
			}
		}
		body := make([]byte, bodyLen)
		if _, err := io.ReadFull(br, body); err != nil {
			t.Fatalf("read resp body: %v", err)
		}
		return id, status, body
	}

	// Send blocking /fleet first, then immediately /health and /tunnels on the SAME socket.
	t0 := time.Now()
	writeFrame(1, "/desktop/v1/fleet")
	writeFrame(2, "/desktop/v1/health")
	writeFrame(3, "/desktop/v1/tunnels")

	got := map[uint32]uint16{}
	for len(got) < 2 {
		id, status, _ := readFrame()
		if id == 1 {
			t.Fatalf("fleet finished before releaseProjects was closed")
		}
		got[id] = status
	}
	if d := time.Since(t0); d > 100*time.Millisecond {
		t.Fatalf("/health + /tunnels behind blocked /fleet took %v, want < 100ms", d)
	}
	if got[2] != 200 || got[3] != 200 {
		t.Fatalf("unexpected statuses for health/tunnels: %+v", got)
	}

	// Release /v1/projects and confirm frame 1 completes cleanly.
	releaseOnce.Do(func() { close(releaseProjects) })
	id, status, _ := readFrame()
	if id != 1 || status != 200 {
		t.Fatalf("expected fleet frame 1 status 200, got id=%d status=%d", id, status)
	}
}

func TestCloudProjectCacheCoalescesAndWorkspaceProxyFastFailsAndTimesOut(t *testing.T) {
	var projectsHits atomic.Int32
	var workspaceHits atomic.Int32
	slowDone := make(chan struct{})
	defer close(slowDone)

	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[
		{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"},
		{"id":"p-stopped","slug":"staging-web","name":"staging-web","state":"stopped","class":"tiny","created_at":"` + now + `"},
		{"id":"p-frozen","slug":"frozen-box","name":"frozen-box","state":"running","resting":{"since":"` + now + `","tier":"frozen"},"class":"small","created_at":"` + now + `"}
	]`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			projectsHits.Add(1)
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/workspace/threads":
			workspaceHits.Add(1)
			_, _ = w.Write([]byte(`{"threads":[]}`))
		case "/v1/projects/p-kanali/workspace/slow":
			select {
			case <-r.Context().Done():
			case <-slowDone:
			case <-time.After(5 * time.Second):
			}
		default:
			workspaceHits.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	_, _, info, base := newHookedCloudServer(t, ts.URL+"/v1", func(cb *cloudBackend) {
		// Avoid spawning real ssh during this workspace proxy test.
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.SSHTarget{}, errors.New("ssh disabled in proxy test")
		}
		cb.wsReadTransport.ResponseHeaderTimeout = 150 * time.Millisecond
	})

	// Populate project cache once via /desktop/v1/fleet.
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fleet status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	projectsBefore := projectsHits.Load()

	// Fire 8 concurrent workspace requests for kanali; project cache must serve all 8 with ZERO extra /v1/projects hits.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
			defer func() { _ = r.Body.Close() }()
			if r.StatusCode != http.StatusOK {
				t.Errorf("workspace threads status = %d, want 200", r.StatusCode)
			}
		}()
	}
	wg.Wait()

	if got := projectsHits.Load() - projectsBefore; got != 0 {
		t.Fatalf("expected 0 extra /v1/projects hits from 8 workspace requests, got %d", got)
	}
	if workspaceHits.Load() != 8 {
		t.Fatalf("expected 8 upstream workspace hits, got %d", workspaceHits.Load())
	}

	// Stopped and frozen machines must fast-fail locally with 409 machine_not_running without hitting upstream.
	wsHitsBefore := workspaceHits.Load()
	for _, slug := range []string{"staging-web", "frozen-box"} {
		t0 := time.Now()
		r := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/"+slug+"/workspace/api/v1/threads", info.Token, nil)
		elapsed := time.Since(t0)
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("%s workspace status = %d, want 409", slug, r.StatusCode)
		}
		var body map[string]any
		decodeResp(t, r, &body)
		if body["code"] != "machine_not_running" {
			t.Fatalf("%s code = %v, want machine_not_running", slug, body["code"])
		}
		if elapsed > 50*time.Millisecond {
			t.Fatalf("%s fast-fail took %v, want < 50ms", slug, elapsed)
		}
	}
	if workspaceHits.Load() != wsHitsBefore {
		t.Fatalf("expected 0 upstream hits for stopped/frozen machines, got %d", workspaceHits.Load()-wsHitsBefore)
	}

	// Hung guest workspace GET must fail with 504 at ResponseHeaderTimeout instead of hanging 60s.
	t0 := time.Now()
	r := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/slow", info.Token, nil)
	elapsed := time.Since(t0)
	if r.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("slow workspace status = %d, want 504", r.StatusCode)
	}
	var errEnv ErrorEnvelope
	decodeResp(t, r, &errEnv)
	if errEnv.Error.Code != "workspace_timeout" {
		t.Fatalf("slow workspace code = %q, want workspace_timeout", errEnv.Error.Code)
	}
	if elapsed > 800*time.Millisecond {
		t.Fatalf("slow workspace timeout took %v, want < 800ms", elapsed)
	}
}

func TestCloudAutoForwardDefaultOnLifecycleAndBackoff(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)

	var stateMu sync.Mutex
	kanaliState := "running"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			stateMu.Lock()
			ks := kanaliState
			stateMu.Unlock()
			payload := `[
				{"id":"p-kanali","slug":"kanali","name":"kanali","state":"` + ks + `","class":"large","created_at":"` + now + `"},
				{"id":"p-frozen","slug":"billing-worker","name":"billing-worker","state":"running","resting":{"since":"` + now + `","tier":"frozen"},"class":"small","created_at":"` + now + `"},
				{"id":"p-stopped","slug":"staging-web","name":"staging-web","state":"stopped","class":"tiny","created_at":"` + now + `"}
			]`
			_, _ = w.Write([]byte(payload))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// Create server with NO auth first so we can install hooks cleanly before fleet triggers SSH,
	// or install hooks right away and gate ensureSSH.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("REPOSE_TOKEN", "test-cloud-token")

	hub := NewEventHub()
	defer hub.Close()
	cb, err := newCloudBackend("0.1.0-test", ts.URL+"/v1", filepath.Join(t.TempDir(), "archive.db"), nil, hub)
	if err != nil {
		t.Fatalf("newCloudBackend: %v", err)
	}
	// Cancel initial startup warmup race by installing test hooks on a freshly constructed cloudBackend
	// without real SSH (shut down the first one cleanly).
	cb.Close()

	// Build a server with mode=cloud and REPOSE_TOKEN unset during NewServer so warmStartupAsync
	// doesn't race hook installation, then install hooks and set token.
	t.Setenv("REPOSE_TOKEN", "")
	srv, err := NewServer(Config{
		Mode:       "cloud",
		APIURL:     ts.URL + "/v1",
		SocketPath: filepath.Join(t.TempDir(), "autofwd.sock"),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	cb = srv.backend.(*cloudBackend)

	var (
		sshMu          sync.Mutex
		sshCalls       = map[string]int{}
		sshGate        = make(chan struct{})
		sshFailNext    bool
		fwdsMu         sync.Mutex
		createdFwds    = map[string][]*fakeDesktopForwarder{}
		fwdCreatedCh   = make(chan *fakeDesktopForwarder, 8)
	)
	cb.autoFwdBackoffMin = 50 * time.Millisecond
	cb.ensureSSHFn = func(ctx context.Context, _ *cli.Env, p *cli.Project) (cli.SSHTarget, error) {
		select {
		case <-sshGate:
		case <-ctx.Done():
			return cli.SSHTarget{}, ctx.Err()
		}
		sshMu.Lock()
		sshCalls[p.Slug]++
		fail := sshFailNext
		sshMu.Unlock()
		if fail {
			return cli.SSHTarget{}, errors.New("simulated ssh unreachable")
		}
		return cli.SSHTarget{}, nil
	}
	cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 4242 }
	cb.closeSSHMasterFn = func(context.Context, *cli.Env, string) {}
	cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
		f := newFakeDesktopForwarder(slug, onChange)
		fwdsMu.Lock()
		createdFwds[slug] = append(createdFwds[slug], f)
		fwdsMu.Unlock()
		fwdCreatedCh <- f
		return f
	}

	// Now inject authenticated env for the mock API.
	t.Setenv("REPOSE_TOKEN", "test-cloud-token")
	authedEnv, src, err := cli.LoadDesktopEnv(ts.URL + "/v1")
	if err != nil {
		t.Fatalf("LoadDesktopEnv: %v", err)
	}
	cb.setEnv(authedEnv, src)

	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	base := "http://" + info.Addr

	// Open SSE stream to observe tunnel_updated events.
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/desktop/v1/events", nil)
	sseReq.Header.Set("Authorization", "Bearer "+info.Token)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	tunnelEvents := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		var curEvent string
		for sc.Scan() {
			line := sc.Text()
			if ev, ok := strings.CutPrefix(line, "event: "); ok {
				curEvent = strings.TrimSpace(ev)
			} else if data, ok := strings.CutPrefix(line, "data: "); ok && curEvent == "tunnel_updated" {
				tunnelEvents <- data
			}
		}
	}()

	// 1. GET /desktop/v1/fleet must return immediately even while sshGate is blocked,
	//    with auto_forward_enabled=true for running machines and false for stopped.
	fStart := time.Now()
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fleet status = %d", resp.StatusCode)
	}
	if d := time.Since(fStart); d > 200*time.Millisecond {
		t.Fatalf("fleet blocked on SSH (%v)", d)
	}
	var fleet FleetResponse
	decodeResp(t, resp, &fleet)
	bySlug := map[string]DesktopMachine{}
	for _, m := range fleet.Machines {
		bySlug[m.Slug] = m
	}
	if !bySlug["kanali"].AutoForwardEnabled {
		t.Fatalf("expected kanali AutoForwardEnabled=true by default")
	}
	if !bySlug["billing-worker"].AutoForwardEnabled {
		t.Fatalf("expected frozen billing-worker AutoForwardEnabled=true by default")
	}
	if bySlug["staging-web"].AutoForwardEnabled {
		t.Fatalf("expected stopped staging-web AutoForwardEnabled=false")
	}

	// 2. Release SSH gate: forwarder must auto-start ONLY for awake running kanali.
	close(sshGate)
	var firstFwd *fakeDesktopForwarder
	select {
	case firstFwd = <-fwdCreatedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for auto-forwarder to start for kanali")
	}
	if firstFwd.slug != "kanali" {
		t.Fatalf("unexpected auto-forwarder slug %q, want kanali", firstFwd.slug)
	}
	select {
	case <-firstFwd.startCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("forwarder.Start was not called")
	}

	sshMu.Lock()
	if sshCalls["billing-worker"] != 0 || sshCalls["staging-web"] != 0 {
		t.Fatalf("should not SSH into resting/stopped machines: %+v", sshCalls)
	}
	sshMu.Unlock()

	// 3. Forwarder discovers a listening port -> tunnels + SSE tunnel_updated update immediately.
	firstFwd.emit([]cli.DesktopForwardEntry{
		{GuestPort: 5173, GuestHost: "127.0.0.1", LocalPort: 5173, URL: "http://localhost:5173", Status: "active"},
	}, 4242)

	deadline := time.After(2 * time.Second)
	sawPortEvent := false
	for !sawPortEvent {
		select {
		case raw := <-tunnelEvents:
			if strings.Contains(raw, "http://localhost:5173") {
				sawPortEvent = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for tunnel_updated SSE with localhost:5173")
		}
	}

	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/tunnels", info.Token, nil)
	var tunnels TunnelsResponse
	decodeResp(t, resp, &tunnels)
	if !tunnels.Machines["kanali"].AutoForwardEnabled || !tunnels.Machines["kanali"].SSHConnected {
		t.Fatalf("unexpected kanali tunnel state: %+v", tunnels.Machines["kanali"])
	}
	if len(tunnels.Forwards) != 1 || tunnels.Forwards[0].LaptopPort != 5173 {
		t.Fatalf("unexpected forwards: %+v", tunnels.Forwards)
	}

	// 4. Explicit toggle OFF disables auto-forward, stops forwarder, and stays OFF across future fleet polls.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/tunnels/auto", info.Token, AutoForwardRequest{Enabled: false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable auto-forward status = %d", resp.StatusCode)
	}
	var afResp AutoForwardResponse
	decodeResp(t, resp, &afResp)
	if afResp.AutoForwardEnabled || len(afResp.Forwards) != 0 {
		t.Fatalf("expected auto-forward disabled and empty forwards: %+v", afResp)
	}
	select {
	case <-firstFwd.stopCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected first forwarder to stop on disable")
	}

	// Force fleet refresh -> must stay disabled and NOT start another forwarder.
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce: %v", err)
	}
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	decodeResp(t, resp, &fleet)
	for _, m := range fleet.Machines {
		if m.Slug == "kanali" && m.AutoForwardEnabled {
			t.Fatalf("kanali must remain AutoForwardEnabled=false after explicit disable")
		}
	}

	// 5. Explicit toggle ON re-enables and restarts asynchronously.
	resp = authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/tunnels/auto", info.Token, AutoForwardRequest{Enabled: true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-enable auto-forward status = %d", resp.StatusCode)
	}
	decodeResp(t, resp, &afResp)
	if !afResp.AutoForwardEnabled {
		t.Fatalf("expected AutoForwardEnabled=true after re-enable")
	}
	var secondFwd *fakeDesktopForwarder
	select {
	case secondFwd = <-fwdCreatedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected second forwarder to start on re-enable")
	}
	select {
	case <-secondFwd.startCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("second forwarder did not start")
	}

	// 6. When kanali transitions to stopped, forwarder stops cleanly.
	stateMu.Lock()
	kanaliState = "stopped"
	stateMu.Unlock()
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce(stopped): %v", err)
	}
	select {
	case <-secondFwd.stopCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected forwarder to stop when machine transitions to stopped")
	}

	// 7. Backoff on SSH failure when machine comes back running: repeated fleet polls must NOT hammer SSH.
	sshMu.Lock()
	sshFailNext = true
	callsBefore := sshCalls["kanali"]
	sshMu.Unlock()
	cb.autoFwdBackoffMin = 2 * time.Second

	stateMu.Lock()
	kanaliState = "running"
	stateMu.Unlock()
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce(running again): %v", err)
	}
	// Wait briefly for the first failed attempt to record backoff.
	time.Sleep(80 * time.Millisecond)
	for i := 0; i < 3; i++ {
		if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
			t.Fatalf("fleetWithForce backoff poll %d: %v", i, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	sshMu.Lock()
	extraCalls := sshCalls["kanali"] - callsBefore
	sshMu.Unlock()
	if extraCalls != 1 {
		t.Fatalf("expected exactly 1 SSH attempt before backoff window, got %d", extraCalls)
	}
}

func TestCloudWorkspaceStateProxyAndConcurrentIPC(t *testing.T) {
	var (
		mu       sync.Mutex
		rev      int64
		stateRaw = []byte("null")
		slowNext bool
		slowCh   = make(chan struct{})
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/me/workspace-state" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"projects":[],"questions":[]}`))
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-cloud-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"bad token"}}`))
			return
		}

		mu.Lock()
		shouldSlow := slowNext
		slowNext = false
		mu.Unlock()
		if shouldSlow {
			select {
			case <-slowCh:
			case <-r.Context().Done():
				return
			}
		}

		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			curRev := rev
			curState := append([]byte(nil), stateRaw...)
			mu.Unlock()
			etag := workspaceStateETag(curRev)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"user_id":"user-cloud-1","revision":` + strconv.FormatInt(curRev, 10) + `,"updated_at":null,"state":` + string(curState) + `}`))
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			var req struct {
				BaseRevision int64           `json:"base_revision"`
				State        json.RawMessage `json:"state"`
			}
			_ = json.Unmarshal(body, &req)
			mu.Lock()
			if req.BaseRevision != rev {
				curRev := rev
				curState := append([]byte(nil), stateRaw...)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"workspace state changed","detail":{"user_id":"user-cloud-1","revision":` + strconv.FormatInt(curRev, 10) + `,"updated_at":"2026-12-15T22:00:00Z","state":` + string(curState) + `}}}`))
				return
			}
			rev++
			stateRaw = append([]byte(nil), req.State...)
			curRev := rev
			curState := append([]byte(nil), stateRaw...)
			mu.Unlock()
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("ETag", workspaceStateETag(curRev))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"user_id":"user-cloud-1","revision":` + strconv.FormatInt(curRev, 10) + `,"updated_at":"2026-12-15T22:00:00Z","state":` + string(curState) + `}`))
		}
	}))
	defer ts.Close()
	defer close(slowCh)

	_, _, info, base := startCloudTestServer(t, ts.URL+"/v1")

	doReq := func(method string, headers map[string]string, body string) (*http.Response, []byte) {
		t.Helper()
		var br io.Reader
		if body != "" {
			br = strings.NewReader(body)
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

	// GET 200 + ETag
	resp, raw := doReq(http.MethodGet, nil, "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") != `"ws-rev-0"` || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("cloud GET unexpected: status=%d etag=%q cc=%q body=%s", resp.StatusCode, resp.Header.Get("ETag"), resp.Header.Get("Cache-Control"), raw)
	}

	// Conditional GET -> 304
	resp, raw = doReq(http.MethodGet, map[string]string{"If-None-Match": `"ws-rev-0"`}, "")
	if resp.StatusCode != http.StatusNotModified || len(raw) != 0 || resp.Header.Get("ETag") != `"ws-rev-0"` {
		t.Fatalf("cloud 304 unexpected: status=%d etag=%q len=%d", resp.StatusCode, resp.Header.Get("ETag"), len(raw))
	}

	// PUT -> 200 + incremented revision & ETag
	resp, raw = doReq(http.MethodPut, map[string]string{"Content-Type": "application/json"}, `{"base_revision":0,"state":{"version":1,"rail_group_mode":"groups"}}`)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") != `"ws-rev-1"` || !strings.Contains(string(raw), `"revision":1`) {
		t.Fatalf("cloud PUT unexpected: status=%d etag=%q body=%s", resp.StatusCode, resp.Header.Get("ETag"), raw)
	}

	// Stale PUT -> 409 Conflict with latest state in error.detail
	resp, raw = doReq(http.MethodPut, map[string]string{"Content-Type": "application/json"}, `{"base_revision":0,"state":{"version":1,"rail_group_mode":"recent"}}`)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"code":"conflict"`) || !strings.Contains(string(raw), `"revision":1`) {
		t.Fatalf("cloud 409 unexpected: status=%d body=%s", resp.StatusCode, raw)
	}

	// Verify slow cloud GET /desktop/v1/workspace-state over IPC v2 does NOT block concurrent /desktop/v1/health.
	mu.Lock()
	slowNext = true
	mu.Unlock()

	conn, err := net.DialTimeout("tcp", info.Addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial ipc: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte("GET /desktop/v1/ipc HTTP/1.1\r\nHost: " + info.Addr + "\r\nAuthorization: Bearer " + info.Token + "\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n"))
	if err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read upgrade: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	writeV2 := func(id uint32, p string) {
		var hdr [12]byte
		binary.LittleEndian.PutUint32(hdr[0:4], id)
		hdr[4] = 0
		hdr[5] = 0
		binary.LittleEndian.PutUint16(hdr[6:8], uint16(len(p)))
		binary.LittleEndian.PutUint32(hdr[8:12], 0)
		_, _ = conn.Write(hdr[:])
		_, _ = conn.Write([]byte(p))
	}
	writeV2(101, "/desktop/v1/workspace-state")
	writeV2(102, "/desktop/v1/health")

	_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
	var respHdr [12]byte
	if _, err := io.ReadFull(br, respHdr[:]); err != nil {
		t.Fatalf("expected /health frame immediately while /workspace-state is slow: %v", err)
	}
	firstID := binary.LittleEndian.Uint32(respHdr[0:4])
	if firstID != 102 {
		t.Fatalf("first completed IPC frame id = %d, want 102 (/health must not be blocked by /workspace-state)", firstID)
	}
}

// startMockUnixWorkspaceServer binds a real Unix domain socket at sockPath serving
// handler, simulating a forwarded guest /run/repose/workspace/workspace.sock.
func startMockUnixWorkspaceServer(t *testing.T, sockPath string, handler http.Handler) *http.Server {
	t.Helper()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.Remove(sockPath)
	})
	return srv
}

// newHookedCloudServer creates a cloud-mode Server with auth installed AFTER test hooks
// so startup async warmup never races test hook setup.
func newHookedCloudServer(t *testing.T, apiURL string, setupHooks func(cb *cloudBackend)) (*Server, *cloudBackend, EndpointInfo, string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("REPOSE_TOKEN", "")

	srv, err := NewServer(Config{
		Mode:       "cloud",
		APIURL:     apiURL,
		SocketPath: filepath.Join(t.TempDir(), "cloud-ssh.sock"),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	cb := srv.backend.(*cloudBackend)
	cb.closeSSHMasterFn = func(context.Context, *cli.Env, string) {}
	cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
		return newFakeDesktopForwarder(slug, onChange)
	}
	if setupHooks != nil {
		setupHooks(cb)
	}

	t.Setenv("REPOSE_TOKEN", "test-cloud-token")
	authedEnv, src, err := cli.LoadDesktopEnv(apiURL)
	if err != nil {
		t.Fatalf("LoadDesktopEnv: %v", err)
	}
	cb.setEnv(authedEnv, src)

	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, cb, info, "http://" + info.Addr
}

func TestCloudSSHWorkspaceFastPathRESTSSEPTYAndHeaderSanitization(t *testing.T) {
	var (
		cloudWSHits     atomic.Int32
		streamTicketHit atomic.Int32
		guestRESTHits   atomic.Int32
		guestSSELastID  atomic.Value
		guestPTYRawURI  atomic.Value
	)
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/workspace/stream-ticket":
			streamTicketHit.Add(1)
			http.Error(w, "should not mint ticket on ssh fast path", http.StatusInternalServerError)
		default:
			cloudWSHits.Add(1)
			http.Error(w, "should not hit cloud workspace proxy", http.StatusInternalServerError)
		}
	}))
	defer apiTS.Close()

	guestHandler := http.NewServeMux()
	guestHandler.HandleFunc("/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	guestHandler.HandleFunc("/api/v1/threads", func(w http.ResponseWriter, r *http.Request) {
		guestRESTHits.Add(1)
		if r.Host != "localhost" {
			http.Error(w, "bad host: "+r.Host, http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Upgrade") != "" {
			http.Error(w, "sensitive inbound header leaked", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "evil=1; Path=/")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		_, _ = io.WriteString(w, `{"threads":[{"id":"t1"}],"via":"ssh"}`)
	})
	guestHandler.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		guestSSELastID.Store(r.Header.Get("Last-Event-ID"))
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "id: 7\nevent: thread.updated\ndata: {\"via\":\"ssh\"}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	})
	guestHandler.HandleFunc("/ws/v1/pty", func(w http.ResponseWriter, r *http.Request) {
		guestPTYRawURI.Store(r.RequestURI)
		wsConn, brw, err := acceptWSBinary(w, r)
		if err != nil {
			return
		}
		defer func() { _ = wsConn.Close() }()
		for {
			op, payload, _, err := wsframe.ReadMessage(brw.Reader, 1<<20, nil)
			if err != nil {
				return
			}
			_, _ = wsConn.Write(wsframe.Encode(op, append([]byte("ssh-pty:"), payload...), false))
		}
	})

	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 5511 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 5511, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, remoteSock string) error {
			if remoteSock != guestWorkspaceSocketPath {
				return fmt.Errorf("unexpected remoteSock %q", remoteSock)
			}
			startMockUnixWorkspaceServer(t, localSock, guestHandler)
			return nil
		}
		cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			_ = os.Remove(localSock)
			return nil
		}
	})

	// Pre-warm SSH workspace tunnel so subsequent REST/SSE/PTY requests exercise the warm fast path.
	p, err := cb.resolveProject(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("resolveProject: %v", err)
	}
	if _, err := cb.acquireWorkspaceTunnel(context.Background(), p); err != nil {
		t.Fatalf("acquireWorkspaceTunnel: %v", err)
	}

	// 1. REST over SSH Unix socket + strict inbound/outbound header sanitization.
	req, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Cookie", "session=secret-cookie")
	req.Header.Set("Upgrade", "h2c")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("REST GET: %v", err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(rawBody), `"via":"ssh"`) {
		t.Fatalf("REST status=%d body=%s", resp.StatusCode, rawBody)
	}
	if resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Access-Control-Allow-Origin") != "" || resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("outbound sensitive headers were not stripped: %+v", resp.Header)
	}
	if cloudWSHits.Load() != 0 || guestRESTHits.Load() != 1 {
		t.Fatalf("cloudHits=%d guestHits=%d, want 0 and 1", cloudWSHits.Load(), guestRESTHits.Load())
	}

	// Verify fleet telemetry reports workspace_transport="ssh" and ssh_connected=true.
	fleetResp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	var fleet FleetResponse
	decodeResp(t, fleetResp, &fleet)
	if len(fleet.Machines) != 1 || fleet.Machines[0].WorkspaceTransport != "ssh" || !fleet.Machines[0].SSHConnected {
		t.Fatalf("unexpected fleet transport telemetry: %+v", fleet.Machines)
	}

	// 2. SSE over SSH Unix socket (0 stream-ticket mints, Last-Event-ID forwarded).
	sseReq, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/events/stream", nil)
	sseReq.Header.Set("Authorization", "Bearer "+info.Token)
	sseReq.Header.Set("Last-Event-ID", "6")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE GET: %v", err)
	}
	sseBytes, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseBytes), `"via":"ssh"`) {
		t.Fatalf("SSE status=%d body=%q", sseResp.StatusCode, sseBytes)
	}
	if got, _ := guestSSELastID.Load().(string); got != "6" {
		t.Fatalf("Last-Event-ID = %q, want 6", got)
	}
	if streamTicketHit.Load() != 0 {
		t.Fatalf("MintWorkspaceStreamTicket called %d times on SSE fast path, want 0", streamTicketHit.Load())
	}

	// 3. PTY WebSocket over SSH Unix socket (0 stream-ticket mints, raw query preserved, bidirectional).
	ptyURL := "ws://" + info.Addr + "/desktop/v1/machines/kanali/workspace/ws/v1/pty?window=main%3A0&cols=120&rows=36&token=" + info.Token
	wsConn, wsBR, err := dialUpstreamWS(context.Background(), ptyURL, nil, "")
	if err != nil {
		t.Fatalf("PTY WS dial: %v", err)
	}
	defer func() { _ = wsConn.Close() }()

	if _, err := wsConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("ls -la\n"), true)); err != nil {
		t.Fatalf("PTY write binary: %v", err)
	}
	op, payload, _, err := wsframe.ReadMessage(wsBR, 1<<20, nil)
	if err != nil || op != wsframe.OpBinary || string(payload) != "ssh-pty:ls -la\n" {
		t.Fatalf("PTY binary echo = op=%d payload=%q err=%v", op, payload, err)
	}
	if _, err := wsConn.Write(wsframe.Encode(wsframe.OpText, []byte(`{"type":"resize","cols":140,"rows":40}`), true)); err != nil {
		t.Fatalf("PTY write text: %v", err)
	}
	op, payload, _, err = wsframe.ReadMessage(wsBR, 1<<20, nil)
	if err != nil || op != wsframe.OpText || !strings.Contains(string(payload), `"cols":140`) {
		t.Fatalf("PTY text echo = op=%d payload=%q err=%v", op, payload, err)
	}
	if rawURI, _ := guestPTYRawURI.Load().(string); !strings.Contains(rawURI, "window=main%3A0") || !strings.Contains(rawURI, "machine=kanali") {
		t.Fatalf("unexpected PTY raw URI on guest unix socket: %q", rawURI)
	}
	if streamTicketHit.Load() != 0 {
		t.Fatalf("MintWorkspaceStreamTicket called %d times on PTY fast path, want 0", streamTicketHit.Load())
	}
}

func TestCloudSSHWorkspaceFallbackBackoffAndMidFlightMasterPIDChange(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	var (
		cloudRESTHits    atomic.Int32
		cloudSSEHits     atomic.Int32
		cloudPTYHits     atomic.Int32
		ticketMintHits   atomic.Int32
		cloudSSEOrigin   atomic.Value
		cloudSSELastID   atomic.Value
		cloudPTYOrigin   atomic.Value
	)
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/workspace/threads":
			cloudRESTHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"via":"cloud_proxy"}`))
		case "/v1/projects/p-kanali/workspace/stream-ticket":
			ticketMintHits.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "ws_ticket", Value: "ok"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"events_path":"/v1/stream/events","pty_path":"/v1/stream/pty"}`))
		case "/v1/stream/events":
			if strings.TrimSpace(r.Header.Get("Origin")) == "" {
				http.Error(w, `{"error":"that origin may not open a workspace stream"}`, http.StatusForbidden)
				return
			}
			cloudSSEOrigin.Store(r.Header.Get("Origin"))
			cloudSSELastID.Store(r.Header.Get("Last-Event-ID"))
			cloudSSEHits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: fallback\ndata: {\"via\":\"cloud_sse\"}\n\n")
		case "/v1/stream/pty":
			if strings.TrimSpace(r.Header.Get("Origin")) == "" {
				http.Error(w, `{"error":"that origin may not open a workspace stream"}`, http.StatusForbidden)
				return
			}
			cloudPTYOrigin.Store(r.Header.Get("Origin"))
			cloudPTYHits.Add(1)
			wsConn, brw, err := acceptWSBinary(w, r)
			if err != nil {
				return
			}
			defer func() { _ = wsConn.Close() }()
			op, payload, _, err := wsframe.ReadMessage(brw.Reader, 1<<20, nil)
			if err == nil {
				_, _ = wsConn.Write(wsframe.Encode(op, append([]byte("cloud-pty:"), payload...), false))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	// 1. Health probe failure (missing workspace.sock / 503) -> backoff + transparent fallback to cloud REST/SSE/PTY.
	var (
		forwardAttempts atomic.Int32
		cancelCalls     atomic.Int32
	)
	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.wsBackoffDurations = []time.Duration{5 * time.Second, 10 * time.Second}
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 7001 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 7001, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			forwardAttempts.Add(1)
			// Health probe returns 503 simulating older guest without workspace daemon.
			startMockUnixWorkspaceServer(t, localSock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
			}))
			return nil
		}
		cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			cancelCalls.Add(1)
			_ = os.Remove(localSock)
			return nil
		}
	})

	for i := 0; i < 4; i++ {
		r := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK || !strings.Contains(string(body), `"via":"cloud_proxy"`) {
			t.Fatalf("fallback REST #%d = %d %s", i, r.StatusCode, body)
		}
	}
	waitDeadline := time.Now().Add(2 * time.Second)
	for cancelCalls.Load() < 1 && time.Now().Before(waitDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if forwardAttempts.Load() != 1 {
		t.Fatalf("expected exactly 1 SSH forward attempt before backoff cooldown, got %d", forwardAttempts.Load())
	}
	if cancelCalls.Load() != 1 {
		t.Fatalf("expected failed health probe to cancel & clean up socket once, got %d", cancelCalls.Load())
	}
	if cloudRESTHits.Load() != 4 {
		t.Fatalf("expected 4 cloud fallback REST hits, got %d", cloudRESTHits.Load())
	}

	// SSE & PTY also fall back seamlessly during cooldown, forwarding Origin and Last-Event-ID.
	sseReq, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/events/stream", nil)
	sseReq.Header.Set("Authorization", "Bearer "+info.Token)
	sseReq.Header.Set("Last-Event-ID", "42")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE fallback request: %v", err)
	}
	sseBody, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseBody), "cloud_sse") {
		t.Fatalf("SSE fallback failed: %d %q", sseResp.StatusCode, sseBody)
	}
	wantOrigin := cloudStreamOrigin(apiTS.URL + "/v1")
	if got, _ := cloudSSEOrigin.Load().(string); got != wantOrigin {
		t.Fatalf("cloud SSE Origin = %q, want %q", got, wantOrigin)
	}
	if got, _ := cloudSSELastID.Load().(string); got != "42" {
		t.Fatalf("cloud SSE Last-Event-ID = %q, want %q", got, "42")
	}
	ptyURL := "ws://" + info.Addr + "/desktop/v1/machines/kanali/workspace/ws/v1/pty?token=" + info.Token
	pConn, pBR, err := dialUpstreamWS(context.Background(), ptyURL, nil, "")
	if err != nil {
		t.Fatalf("PTY fallback dial: %v", err)
	}
	_, _ = pConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("hi"), true))
	_, pOut, _, err := wsframe.ReadMessage(pBR, 1<<20, nil)
	_ = pConn.Close()
	if err != nil || string(pOut) != "cloud-pty:hi" {
		t.Fatalf("PTY fallback echo = %q err=%v", pOut, err)
	}
	if got, _ := cloudPTYOrigin.Load().(string); got != wantOrigin {
		t.Fatalf("cloud PTY Origin = %q, want %q", got, wantOrigin)
	}
	if cloudSSEHits.Load() != 1 || cloudPTYHits.Load() != 1 || ticketMintHits.Load() != 2 {
		t.Fatalf("unexpected fallback counts: sse=%d pty=%d tickets=%d", cloudSSEHits.Load(), cloudPTYHits.Load(), ticketMintHits.Load())
	}

	// 2. Mid-flight ControlMaster PID change via DesktopForwarder onChange invalidates active wsTunnel.
	var (
		createdFwd *fakeDesktopForwarder
		fwdReady   = make(chan *fakeDesktopForwarder, 2)
	)
	_, cb2, info2, base2 := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 8100 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 8100, true }
		cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
			f := newFakeDesktopForwarder(slug, onChange)
			select {
			case fwdReady <- f:
			default:
			}
			return f
		}
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			startMockUnixWorkspaceServer(t, localSock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			return nil
		}
	})
	_ = cb

	// Trigger fleet + workspace request to establish forwarder and wsTunnel under PID 8100.
	resp := authedReq(t, http.MethodGet, base2+"/desktop/v1/fleet", info2.Token, nil)
	_ = resp.Body.Close()
	select {
	case createdFwd = <-fwdReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarder")
	}
	resp = authedReq(t, http.MethodGet, base2+"/desktop/v1/machines/kanali/workspace/api/v1/health", info2.Token, nil)
	_ = resp.Body.Close()

	var origTun *wsSSHTunnel
	warmDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(warmDeadline) {
		cb2.mu.RLock()
		if rt := cb2.runtimes["kanali"]; rt != nil {
			origTun = rt.wsTunnel
		}
		cb2.mu.RUnlock()
		if origTun != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if origTun == nil || origTun.masterPID != 8100 {
		t.Fatalf("expected active wsTunnel with masterPID=8100, got %+v", origTun)
	}

	// Simulate ControlMaster reconnect with new PID 8200.
	createdFwd.emit(nil, 8200)

	deadline := time.Now().Add(2 * time.Second)
	for {
		cb2.mu.RLock()
		curTun := cb2.runtimes["kanali"].wsTunnel
		cb2.mu.RUnlock()
		if curTun == nil && origTun.closed.Load() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected wsTunnel to be invalidated and closed on master PID change")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestCloudSSHWorkspaceMutatingPostAfterDialDoesNotDoubleSubmit(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	var (
		cloudPostHits atomic.Int32
		cloudGetHits  atomic.Int32
	)
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/workspace/threads/t1/messages":
			cloudPostHits.Add(1)
			_, _ = w.Write([]byte(`{"replayed":true}`))
		case "/v1/projects/p-kanali/workspace/threads":
			cloudGetHits.Add(1)
			_, _ = w.Write([]byte(`{"via":"cloud_get_fallback"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	// Guest Unix socket passes /api/v1/health, then hijacks & drops connection on
	// POST /messages and GET /threads AFTER dial succeeds!
	dropHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				_ = c.Close()
			}
		}
	})

	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 9001 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 9001, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			startMockUnixWorkspaceServer(t, localSock, dropHandler)
			return nil
		}
	})

	// Warm tunnel before testing post-dial drop on mutating POST vs idempotent GET.
	p, err := cb.resolveProject(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("resolveProject: %v", err)
	}
	if _, err := cb.acquireWorkspaceTunnel(context.Background(), p); err != nil {
		t.Fatalf("acquireWorkspaceTunnel: %v", err)
	}

	// 1. Mutating POST that fails AFTER dialSucceeded MUST return 502 workspace_unavailable and NOT replay to api.repose.run.
	resp := authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads/t1/messages", info.Token, map[string]string{"text": "ship it"})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("POST after dial drop status = %d, want 502", resp.StatusCode)
	}
	var errEnv ErrorEnvelope
	decodeResp(t, resp, &errEnv)
	if errEnv.Error.Code != "workspace_unavailable" {
		t.Fatalf("POST error code = %q, want workspace_unavailable", errEnv.Error.Code)
	}
	if cloudPostHits.Load() != 0 {
		t.Fatalf("mutating POST was blindly replayed to api.repose.run (%d times)", cloudPostHits.Load())
	}

	// 2. Idempotent GET hitting the same drop DOES fall back transparently to api.repose.run.
	resp = authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "cloud_get_fallback") {
		t.Fatalf("GET fallback after drop = %d %s", resp.StatusCode, body)
	}
	if cloudGetHits.Load() != 1 {
		t.Fatalf("cloud GET hits = %d, want 1", cloudGetHits.Load())
	}
}

// startMockVNCServer simulates Xvnc RFB 3.8 VncAuth on a net.Pipe pair, accepting
// only expectedPW and echoing back "VNC-READY" after SecurityResult OK.
func startMockVNCConn(expectedPW string) net.Conn {
	client, server := net.Pipe()
	go func() {
		defer func() { _ = server.Close() }()
		_, _ = server.Write([]byte(rfbProtoVersion))
		var ver [12]byte
		if _, err := io.ReadFull(server, ver[:]); err != nil {
			return
		}
		_, _ = server.Write([]byte{1, rfbSecVncAuth})
		var chosen [1]byte
		if _, err := io.ReadFull(server, chosen[:]); err != nil || chosen[0] != rfbSecVncAuth {
			return
		}
		challenge := []byte("0123456789abcdef")
		_, _ = server.Write(challenge)
		var resp [16]byte
		if _, err := io.ReadFull(server, resp[:]); err != nil {
			return
		}
		want, _ := vncAuthDES(expectedPW, challenge)
		if string(resp[:]) != string(want) {
			_, _ = server.Write([]byte{0, 0, 0, 1}) // auth rejected
			return
		}
		_, _ = server.Write([]byte{0, 0, 0, 0}) // auth OK
		// Read ClientInit (1 byte) and respond with mock marker payload.
		var ci [1]byte
		if _, err := io.ReadFull(server, ci[:]); err != nil {
			return
		}
		_, _ = server.Write([]byte("VNC-READY"))
	}()
	return client
}

func TestCloudBrowserRFBMuxStalePasswordRetryAndGatewayFallback(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	var (
		gatewayMints atomic.Int32
		gatewayWS    atomic.Int32
	)
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/browser/view":
			gatewayMints.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "view_ticket", Value: "gw"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"stream_path":"/v1/view/rfb"}`))
		case "/v1/view/rfb":
			gatewayWS.Add(1)
			wsConn, brw, err := acceptWSBinary(w, r)
			if err != nil {
				return
			}
			defer func() { _ = wsConn.Close() }()
			_ = brw
			_, _ = wsConn.Write(wsframe.Encode(wsframe.OpBinary, []byte("GW-RFB-FALLBACK"), false))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	// 1. Stale password single retry over DialGuestVNCMux (both /browser/rfb and /workspace/ws/v1/browser).
	var (
		desktopStarts atomic.Int32
		muxDials      atomic.Int32
		muxCleanups   atomic.Int32
	)
	_, _, info, _ := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 6100 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 6100, true }
		cb.startGuestDesktopFn = func(context.Context, cli.SSHTarget) (string, error) {
			if desktopStarts.Add(1) == 1 {
				return "stale-pw", nil
			}
			return "fresh-pw", nil
		}
		cb.dialGuestVNCMuxFn = func(_ context.Context, _ cli.SSHTarget, sockDir string) (net.Conn, func(), error) {
			muxDials.Add(1)
			if sockDir == "" {
				t.Error("expected non-empty sockDir for DialGuestVNCMux")
			}
			conn := startMockVNCConn("fresh-pw")
			return conn, func() { muxCleanups.Add(1) }, nil
		}
	})

	// Hit /workspace/ws/v1/browser WITHOUT calling BrowserStart first -> lazy SSH bootstrap + stale password retry!
	rfbURL := "ws://" + info.Addr + "/desktop/v1/machines/kanali/workspace/ws/v1/browser?token=" + info.Token
	wsConn, wsBR, err := dialUpstreamWS(context.Background(), rfbURL, nil, "binary")
	if err != nil {
		t.Fatalf("RFB WS dial: %v", err)
	}
	stream := newWSBinaryStream(wsConn, wsBR)
	var srvVer [12]byte
	if _, err := io.ReadFull(stream, srvVer[:]); err != nil || string(srvVer[:]) != rfbProtoVersion {
		t.Fatalf("RFB server version = %q err=%v", srvVer, err)
	}
	_, _ = stream.Write([]byte(rfbProtoVersion))
	var secHdr [2]byte
	if _, err := io.ReadFull(stream, secHdr[:]); err != nil || secHdr[0] != 1 || secHdr[1] != rfbSecNone {
		t.Fatalf("RFB sec header = %v err=%v", secHdr, err)
	}
	_, _ = stream.Write([]byte{rfbSecNone})
	var secRes [4]byte
	if _, err := io.ReadFull(stream, secRes[:]); err != nil || binary.BigEndian.Uint32(secRes[:]) != 0 {
		t.Fatalf("RFB sec result = %v err=%v", secRes, err)
	}
	_, _ = stream.Write([]byte{1}) // ClientInit
	var marker [9]byte
	if _, err := io.ReadFull(stream, marker[:]); err != nil || string(marker[:]) != "VNC-READY" {
		t.Fatalf("RFB marker = %q err=%v", marker, err)
	}
	_ = wsConn.Close()

	if desktopStarts.Load() != 2 || muxDials.Load() != 2 || gatewayMints.Load() != 0 {
		t.Fatalf("expected 2 desktop starts (stale+fresh), 2 mux dials, 0 gateway mints; got %d/%d/%d",
			desktopStarts.Load(), muxDials.Load(), gatewayMints.Load())
	}

	// 2. When SSH VNC fails completely, BrowserRFB falls back transparently to MintBrowserView gateway WS.
	_, _, info2, _ := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 6200 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 6200, true }
		cb.startGuestDesktopFn = func(context.Context, cli.SSHTarget) (string, error) {
			return "wrong-pw", nil
		}
		cb.dialGuestVNCMuxFn = func(context.Context, cli.SSHTarget, string) (net.Conn, func(), error) {
			return startMockVNCConn("other-pw"), func() {}, nil
		}
	})
	gwURL := "ws://" + info2.Addr + "/desktop/v1/machines/kanali/browser/rfb?token=" + info2.Token
	gwConn, gwBR, err := dialUpstreamWS(context.Background(), gwURL, nil, "binary")
	if err != nil {
		t.Fatalf("gateway fallback RFB dial: %v", err)
	}
	_, payload, _, err := wsframe.ReadMessage(gwBR, 1<<20, nil)
	_ = gwConn.Close()
	if err != nil || string(payload) != "GW-RFB-FALLBACK" {
		t.Fatalf("gateway fallback payload = %q err=%v", payload, err)
	}
	if gatewayMints.Load() != 1 || gatewayWS.Load() != 1 {
		t.Fatalf("expected 1 gateway mint + 1 gateway WS, got %d/%d", gatewayMints.Load(), gatewayWS.Load())
	}

	// 3. When the warm fast-path dial fails (e.g. Xvnc stopped after Chromium's
	// last window closed, I-2770), BrowserRFB clears the cached password and
	// runs startGuestDesktopFn to bring desktop+Chromium back over SSH without
	// falling back to the gateway.
	var warmDesktopStarts, warmMuxDials atomic.Int32
	_, cb3, info3, _ := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 6300 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 6300, true }
		cb.startGuestDesktopFn = func(context.Context, cli.SSHTarget) (string, error) {
			warmDesktopStarts.Add(1)
			return "fresh-pw", nil
		}
		cb.dialGuestVNCMuxFn = func(context.Context, cli.SSHTarget, string) (net.Conn, func(), error) {
			if warmMuxDials.Add(1) == 1 {
				return nil, nil, errors.New("connection refused: Xvnc stopped")
			}
			return startMockVNCConn("fresh-pw"), func() {}, nil
		}
	})
	// Pre-warm the runtime cache as if a previous browser session had connected.
	cb3.mu.Lock()
	rt3 := cb3.getOrCreateRuntimeLocked("kanali")
	rt3.browserMode = "ssh_vnc"
	rt3.vncPassword = "cached-pw"
	rt3.target = cli.HostSSHTarget("kanali")
	cb3.pids["kanali"] = 6300
	cb3.mu.Unlock()

	warmURL := "ws://" + info3.Addr + "/desktop/v1/machines/kanali/browser/rfb?token=" + info3.Token
	wConn, wBR, err := dialUpstreamWS(context.Background(), warmURL, nil, "binary")
	if err != nil {
		t.Fatalf("warm recovery RFB dial: %v", err)
	}
	wStream := newWSBinaryStream(wConn, wBR)
	var wVer [12]byte
	if _, err := io.ReadFull(wStream, wVer[:]); err != nil || string(wVer[:]) != rfbProtoVersion {
		t.Fatalf("warm recovery RFB version = %q err=%v", string(wVer[:]), err)
	}
	_ = wConn.Close()
	if warmDesktopStarts.Load() != 1 || warmMuxDials.Load() != 2 || gatewayMints.Load() != 1 {
		t.Fatalf("expected 1 desktop start, 2 mux dials, 0 new gateway mints; got %d/%d/%d",
			warmDesktopStarts.Load(), warmMuxDials.Load(), gatewayMints.Load())
	}
}

func TestCloudSSHWorkspaceSingleflight16Concurrent(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.Error(w, "unexpected cloud proxy call", http.StatusInternalServerError)
		}
	}))
	defer apiTS.Close()

	var (
		ensureCalls  atomic.Int32
		forwardCalls atomic.Int32
		guestHits    atomic.Int32
	)
	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			ensureCalls.Add(1)
			time.Sleep(40 * time.Millisecond)
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 7777 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 7777, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			forwardCalls.Add(1)
			time.Sleep(30 * time.Millisecond)
			startMockUnixWorkspaceServer(t, localSock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/threads" {
					guestHits.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			return nil
		}
	})

	// Disable background auto-forward for kanali before firing the 16 concurrent Workspace
	// tunnel acquires so EnsureSSH is driven purely by the 16 concurrent callers.
	cbResp := authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/tunnels/auto", info.Token, AutoForwardRequest{Enabled: false})
	_ = cbResp.Body.Close()

	p, err := cb.resolveProject(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("resolveProject: %v", err)
	}

	var acquireWG sync.WaitGroup
	for i := 0; i < 16; i++ {
		acquireWG.Add(1)
		go func() {
			defer acquireWG.Done()
			if _, aerr := cb.acquireWorkspaceTunnel(context.Background(), p); aerr != nil {
				t.Errorf("concurrent acquireWorkspaceTunnel: %v", aerr)
			}
		}()
	}
	acquireWG.Wait()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
			defer func() { _ = r.Body.Close() }()
			if r.StatusCode != http.StatusOK {
				t.Errorf("concurrent workspace request status = %d, want 200", r.StatusCode)
			}
		}()
	}
	wg.Wait()

	if ensureCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 EnsureSSH call across 16 concurrent requests, got %d", ensureCalls.Load())
	}
	if forwardCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 ForwardLocalUnixSocket call across 16 concurrent requests, got %d", forwardCalls.Load())
	}
	if guestHits.Load() != 16 {
		t.Fatalf("expected 16 guest hits, got %d", guestHits.Load())
	}
}

func TestCloudSSHWorkspaceCleanupOnStopRestingLogoutAndClose(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)

	var (
		stateMu     sync.Mutex
		kanaliState = "running"
		kanaliRest  = false
	)
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			stateMu.Lock()
			st, rest := kanaliState, kanaliRest
			stateMu.Unlock()
			restJSON := "null"
			if rest {
				restJSON = `{"since":"` + now + `","tier":"paused"}`
			}
			_, _ = w.Write([]byte(`[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"` + st + `","resting":` + restJSON + `,"class":"large","created_at":"` + now + `"}]`))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/stop":
			_, _ = w.Write([]byte(`{"op_id":""}`))
		case "/v1/projects/p-kanali":
			_, _ = w.Write([]byte(`{"id":"p-kanali","slug":"kanali","name":"kanali","state":"stopped","class":"large","created_at":"` + now + `"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer apiTS.Close()

	var (
		cancelCount atomic.Int32
		lastSockMu  sync.Mutex
		lastSock    string
	)
	srv, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.wsIdleTTL = 10 * time.Minute
		cb.wsIdleTTLNoAutoFwd = 50 * time.Millisecond
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 9901 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 9901, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			lastSockMu.Lock()
			lastSock = localSock
			lastSockMu.Unlock()
			startMockUnixWorkspaceServer(t, localSock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			return nil
		}
		cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			cancelCount.Add(1)
			_ = os.Remove(localSock)
			return nil
		}
	})

	openTunnel := func() string {
		t.Helper()
		p, perr := cb.resolveProject(context.Background(), "kanali")
		if perr != nil {
			t.Fatalf("openTunnel resolveProject: %v", perr)
		}
		if _, terr := cb.acquireWorkspaceTunnel(context.Background(), p); terr != nil {
			t.Fatalf("openTunnel acquireWorkspaceTunnel: %v", terr)
		}
		r := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/health", info.Token, nil)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("openTunnel status = %d", r.StatusCode)
		}
		lastSockMu.Lock()
		defer lastSockMu.Unlock()
		return lastSock
	}

	// 1. Idle reaper respects activeSSE/activePTY within wsIdleTTL, reaps idle
	// keepalive-only SSE tunnels past wsIdleTTL so idle VMs can rest (I-3045),
	// and reaps idle non-SSE tunnels after wsIdleTTLNoAutoFwd when auto-forward is disabled.
	sock1 := openTunnel()
	cb.mu.Lock()
	cb.autoDisabled["kanali"] = true
	cb.runtimes["kanali"].autoEnabled = false
	tun1 := cb.runtimes["kanali"].wsTunnel
	tun1.activeSSE.Store(1)
	cb.mu.Unlock()

	// Within wsIdleTTL (5m < 10m, even though >> wsIdleTTLNoAutoFwd=50ms),
	// activeSSE > 0 MUST keep the tunnel alive.
	cb.reapIdleWorkspaceTunnels(time.Now().Add(5 * time.Minute))
	if tun1.closed.Load() {
		t.Fatal("reaper closed tunnel while activeSSE > 0 within wsIdleTTL")
	}
	// Once activeSSE drops to 0, reaper closes it after wsIdleTTLNoAutoFwd.
	tun1.activeSSE.Store(0)
	cb.reapIdleWorkspaceTunnels(time.Now().Add(time.Second))
	if !tun1.closed.Load() {
		t.Fatal("reaper did not close idle tunnel after wsIdleTTLNoAutoFwd")
	}
	if _, err := os.Lstat(sock1); !os.IsNotExist(err) {
		t.Fatalf("expected sock1 removed by reaper, err=%v", err)
	}

	// 2. Machine transitioning to resting tears down wsTunnel.
	cb.mu.Lock()
	delete(cb.autoDisabled, "kanali")
	cb.mu.Unlock()
	sock2 := openTunnel()
	stateMu.Lock()
	kanaliRest = true
	stateMu.Unlock()
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce(resting): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Lstat(sock2); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected sock2 removed when machine went resting")
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 3. Machine stop tears down wsTunnel.
	stateMu.Lock()
	kanaliRest = false
	kanaliState = "running"
	stateMu.Unlock()
	_, _ = cb.fleetWithForce(context.Background(), true)
	sock3 := openTunnel()
	stopResp := authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/stop", info.Token, MachineActionRequest{})
	_ = stopResp.Body.Close()
	if _, err := os.Lstat(sock3); !os.IsNotExist(err) {
		t.Fatalf("expected sock3 removed on stop, err=%v", err)
	}

	// 4. Logout tears down wsTunnel.
	_, _ = cb.fleetWithForce(context.Background(), true)
	sock4 := openTunnel()
	_ = cb.Logout(context.Background())
	if _, err := os.Lstat(sock4); !os.IsNotExist(err) {
		t.Fatalf("expected sock4 removed on Logout, err=%v", err)
	}

	// 5. Close() removes wsSockDir completely.
	sockDir := cb.wsSockDir
	if sockDir == "" {
		t.Fatal("expected non-empty wsSockDir")
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, err := os.Lstat(sockDir); !os.IsNotExist(err) {
		t.Fatalf("expected wsSockDir %q removed on Close(), err=%v", sockDir, err)
	}
	if cancelCount.Load() < 4 {
		t.Fatalf("expected >= 4 cancelUnixSockFn calls across reaper/resting/stop/logout, got %d", cancelCount.Load())
	}
}

func TestCloudSSHWorkspaceStaleCacheRestingNeverWakesSSH(t *testing.T) {
	now := time.Now().UTC()
	var (
		sshCalls     atomic.Int32
		forwardCalls atomic.Int32
		cloudHits    atomic.Int32
	)
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(`[{"id":"p-frozen","slug":"frozen-box","name":"frozen-box","state":"running","resting":{"since":"` + now.Add(-5*time.Minute).Format(time.RFC3339) + `","tier":"frozen"},"class":"small","created_at":"` + now.Format(time.RFC3339) + `"}]`))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-frozen/workspace/threads":
			cloudHits.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"frozen-box is resting","code":"machine_not_running"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			sshCalls.Add(1)
			return cli.HostSSHTarget("frozen-box"), nil
		}
		cb.forwardUnixSockFn = func(context.Context, cli.SSHTarget, string, string) error {
			forwardCalls.Add(1)
			return nil
		}
	})

	// Populate project cache with a resting machine and backdate projectsFetchedAt
	// to 10s ago (past 5s cloudNotRunningFastTTL, inside 20s cloudProjectCacheTTL).
	frozenProj := cli.Project{
		ID:      "p-frozen",
		Slug:    "frozen-box",
		Name:    "frozen-box",
		State:   "running",
		Resting: &cli.ProjectResting{Since: now.Add(-5 * time.Minute), Tier: "frozen"},
	}
	cb.updateProjectsCache([]cli.Project{frozenProj})
	cb.cacheMu.Lock()
	cb.projectsFetchedAt = time.Now().Add(-10 * time.Second)
	cb.cacheMu.Unlock()

	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/frozen-box/workspace/api/v1/threads", info.Token, nil)
	_ = resp.Body.Close()

	if sshCalls.Load() != 0 || forwardCalls.Load() != 0 {
		t.Fatalf("stale-cached resting machine must NEVER invoke SSH or Unix forward (ssh=%d forward=%d)", sshCalls.Load(), forwardCalls.Load())
	}
	if cloudHits.Load() != 1 || resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected fallthrough to api.repose.run (cloudHits=%d status=%d)", cloudHits.Load(), resp.StatusCode)
	}

	// Non-WebSocket request to /workspace/ws/v1/pty must fail cleanly with 400 Bad Request
	// before dialing upstream (never empty 200 OK).
	nonWSResp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/frozen-box/workspace/ws/v1/pty", info.Token, nil)
	_ = nonWSResp.Body.Close()
	if nonWSResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-WS GET to /ws/v1/pty status = %d, want 400", nonWSResp.StatusCode)
	}
}

func TestProxyWorkspaceColdSSHFallsBackImmediately(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	var (
		cloudHits atomic.Int32
		sshHits   atomic.Int32
	)
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/projects/p-kanali/workspace/threads":
			cloudHits.Add(1)
			_, _ = w.Write([]byte(`{"threads":[{"id":"t-cloud"}],"via":"api"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	guestMux := http.NewServeMux()
	guestMux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	guestMux.HandleFunc("/api/v1/threads", func(w http.ResponseWriter, _ *http.Request) {
		sshHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"threads":[{"id":"t-ssh"}],"via":"ssh"}`)
	})

	unblockSSH := make(chan struct{})
	sshStarted := make(chan struct{}, 4)

	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(ctx context.Context, _ *cli.Env, _ *cli.Project) (cli.SSHTarget, error) {
			select {
			case sshStarted <- struct{}{}:
			default:
			}
			select {
			case <-unblockSSH:
				return cli.HostSSHTarget("kanali"), nil
			case <-ctx.Done():
				return cli.SSHTarget{}, ctx.Err()
			}
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 5555 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 5555, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			startMockUnixWorkspaceServer(t, localSock, guestMux)
			return nil
		}
	})

	// 1. Cold request MUST NOT block on ensureSSHFn; it returns via api.repose.run in < 200ms
	// while kicking off background SSH tunnel warming asynchronously.
	start := time.Now()
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"via":"api"`) {
		t.Fatalf("cold REST status=%d body=%s", resp.StatusCode, body)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("cold REST blocked on SSH setup for %v (want < 200ms)", elapsed)
	}
	if cloudHits.Load() != 1 || sshHits.Load() != 0 {
		t.Fatalf("expected 1 cloud hit and 0 ssh hits while cold, got cloud=%d ssh=%d", cloudHits.Load(), sshHits.Load())
	}

	// Verify background SSH warm-up started, then unblock it and wait for tunnel installation.
	select {
	case <-sshStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected warmWorkspaceTunnelAsync to invoke ensureSSHFn in background")
	}
	close(unblockSSH)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cb.mu.RLock()
		rt := cb.runtimes["kanali"]
		warm := rt != nil && rt.wsTunnel != nil && !rt.wsTunnel.closed.Load()
		cb.mu.RUnlock()
		if warm {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 2. Subsequent request MUST use the now-warm SSH Unix socket fast path.
	resp2 := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), `"via":"ssh"`) {
		t.Fatalf("warm REST status=%d body=%s", resp2.StatusCode, body2)
	}
	if sshHits.Load() != 1 {
		t.Fatalf("expected 1 warm ssh hit, got %d", sshHits.Load())
	}

	// 3. Immediate EOF/reset on direct-streamlocal jumps straight to max backoff (15m).
	cb.recordWSTunnelFailure("eof-box", isStreamlocalUnsupportedErr(io.EOF))
	cb.mu.RLock()
	eofRT := cb.runtimes["eof-box"]
	nextIn := time.Until(eofRT.wsNextTry)
	cb.mu.RUnlock()
	if nextIn < 14*time.Minute {
		t.Fatalf("expected immediate EOF to jump to 15m max backoff, got %v", nextIn)
	}
}

func TestWorkspaceStatePrefersOIDCOverAPIToken(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("REPOSE_TOKEN", "rpt_ambient_api_token")

	// Write saved OIDC credentials alongside ambient REPOSE_TOKEN.
	reposeDir := filepath.Join(cfgHome, "repose")
	if err := os.MkdirAll(reposeDir, 0o700); err != nil {
		t.Fatalf("mkdir reposeDir: %v", err)
	}
	credsJSON := fmt.Sprintf(
		`{"access_token":"oidc-valid-token","refresh_token":"oidc-refresh","expires_at":%q,"logto_issuer":"https://auth.repose.test","logto_client_id":"cli-test"}`,
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	)
	if err := os.WriteFile(filepath.Join(reposeDir, "credentials.json"), []byte(credsJSON), 0o600); err != nil {
		t.Fatalf("write credentials.json: %v", err)
	}

	var seenAuths []string
	var authMu sync.Mutex
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/me/workspace-state":
			auth := r.Header.Get("Authorization")
			authMu.Lock()
			seenAuths = append(seenAuths, auth)
			authMu.Unlock()
			if auth != "Bearer oidc-valid-token" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"API tokens cannot access workspace-state"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"ws-rev-3"`)
			_, _ = w.Write([]byte(`{"user_id":"u1","revision":3,"updated_at":"2026-12-16T00:00:00Z","state":{"version":1,"rail_group_mode":"groups"}}`))
		case "/v1/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev"}`))
		case "/v1/projects", "/v1/questions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	srv, err := NewServer(Config{
		Mode:       "cloud",
		APIURL:     apiTS.URL + "/v1",
		SocketPath: filepath.Join(t.TempDir(), "ws.sock"),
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

	base := "http://" + info.Addr
	getResp := authedReq(t, http.MethodGet, base+"/desktop/v1/workspace-state", info.Token, nil)
	getBody, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK || !strings.Contains(string(getBody), `"revision":3`) {
		t.Fatalf("GET /workspace-state with REPOSE_TOKEN + OIDC = %d %s", getResp.StatusCode, getBody)
	}

	putResp := authedReq(t, http.MethodPut, base+"/desktop/v1/workspace-state", info.Token, map[string]any{
		"base_revision": 3,
		"state":         map[string]any{"version": 1, "rail_group_mode": "groups"},
	})
	putBody, _ := io.ReadAll(putResp.Body)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK || !strings.Contains(string(putBody), `"revision":3`) {
		t.Fatalf("PUT /workspace-state with REPOSE_TOKEN + OIDC = %d %s", putResp.StatusCode, putBody)
	}

	authMu.Lock()
	defer authMu.Unlock()
	if len(seenAuths) != 2 || seenAuths[0] != "Bearer oidc-valid-token" || seenAuths[1] != "Bearer oidc-valid-token" {
		t.Fatalf("expected OIDC bearer token preferred on GET and PUT, saw %v", seenAuths)
	}
}

func TestCloudStreamOrigin(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://api.repose.run/v1", "https://repose.run"},
		{"https://api.repose.run:443/v1", "https://repose.run"},
		{"http://api.repose.run:80/v1", "http://repose.run"},
		{"https://api.repose.run:8443/v1", "https://repose.run:8443"},
		{"https://API.REPOSE.RUN/v1", "https://repose.run"},
		{"https://api.staging.repose.run/v1", "https://staging.repose.run"},
		{"https://repose.run/v1", "https://repose.run"},
		{"http://127.0.0.1:41234/v1", "http://127.0.0.1:41234"},
		{"http://api.localhost:8080/v1", "http://localhost:8080"},
		{"http://[::1]:8080/v1", "http://[::1]:8080"},
		{"http://[::1]:80/v1", "http://[::1]"},
		{"", "https://repose.run"},
	}
	for _, tc := range cases {
		if got := cloudStreamOrigin(tc.in); got != tc.want {
			t.Errorf("cloudStreamOrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTryProxySSHWorkspaceSSEMidStreamReadErrorInvalidatesTunnel(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`

	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(projectsJSON))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	guestMux := http.NewServeMux()
	guestMux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	guestMux.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, _ *http.Request) {
		// Write headers + one chunked SSE event, then hijack and abruptly close the
		// raw socket without a terminating chunk so resp.Body.Read returns an
		// unexpected-EOF error (simulating a dead SSH tunnel mid-stream).
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: thread.updated\ndata: {\"id\":\"t1\"}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	})

	var cancelCalls atomic.Int32
	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 9001 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 9001, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			startMockUnixWorkspaceServer(t, localSock, guestMux)
			return nil
		}
		cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			cancelCalls.Add(1)
			_ = os.Remove(localSock)
			return nil
		}
	})

	p, err := cb.resolveProject(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("resolveProject: %v", err)
	}
	if _, err := cb.acquireWorkspaceTunnel(context.Background(), p); err != nil {
		t.Fatalf("acquireWorkspaceTunnel: %v", err)
	}

	sseResp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/events/stream", info.Token, nil)
	sseBody, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseBody), `"id":"t1"`) {
		t.Fatalf("expected initial SSE frame before drop, got %d %q", sseResp.StatusCode, sseBody)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cb.mu.RLock()
		rt := cb.runtimes["kanali"]
		cleared := rt == nil || rt.wsTunnel == nil
		cb.mu.RUnlock()
		if cleared && cancelCalls.Load() >= 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	cb.mu.RLock()
	rt := cb.runtimes["kanali"]
	stillWarm := rt != nil && rt.wsTunnel != nil
	cb.mu.RUnlock()
	t.Fatalf("expected mid-stream SSH SSE read error to invalidate cached tunnel (stillWarm=%v cancelCalls=%d)", stillWarm, cancelCalls.Load())
}

func TestCloudSSHWorkspaceSSEIdleWatchdogInvalidatesStalledTunnel(t *testing.T) {
	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"p1","slug":"kanali","state":"running","size":"small"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiTS.Close()

	unblockUpstream := make(chan struct{})
	defer close(unblockUpstream)

	guestMux := http.NewServeMux()
	guestMux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	guestMux.HandleFunc("/api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ": connected\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		// Stall silently with no further frames or keepalives.
		select {
		case <-r.Context().Done():
		case <-unblockUpstream:
		}
	})

	var cancelCalls atomic.Int32
	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.sseIdleReadTimeout = 120 * time.Millisecond
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 9002 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 9002, true }
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			startMockUnixWorkspaceServer(t, localSock, guestMux)
			return nil
		}
		cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			cancelCalls.Add(1)
			_ = os.Remove(localSock)
			return nil
		}
	})

	p, err := cb.resolveProject(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("resolveProject: %v", err)
	}
	if _, err := cb.acquireWorkspaceTunnel(context.Background(), p); err != nil {
		t.Fatalf("acquireWorkspaceTunnel: %v", err)
	}

	sseResp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/events/stream", info.Token, nil)
	doneRead := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(sseResp.Body)
		_ = sseResp.Body.Close()
		doneRead <- string(b)
	}()

	select {
	case body := <-doneRead:
		if sseResp.StatusCode != http.StatusOK || !strings.Contains(body, ": connected") {
			t.Fatalf("unexpected SSE body: %d %q", sseResp.StatusCode, body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled SSH SSE stream did not terminate after sseIdleReadTimeout")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cb.mu.RLock()
		rt := cb.runtimes["kanali"]
		cleared := rt == nil || rt.wsTunnel == nil
		cb.mu.RUnlock()
		if cleared && cancelCalls.Load() >= 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected stalled SSH SSE idle watchdog to invalidate cached tunnel (cancelCalls=%d)", cancelCalls.Load())
}

func TestProxyWorkspaceStripsUpstreamCORSAndPreservesBinaryHeaders(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	projectsJSON := `[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","class":"large","created_at":"` + now + `"}]`
	pngPayload := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R', 0x01, 0x02, 0x03, 0x04}

	writePollutedImage := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("ETag", `"raw-etag-42"`)
		w.Header().Set("Content-Disposition", `inline; filename="shot.png"`)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Expose-Headers", "X-Upstream-Only")
		w.Header().Set("Access-Control-Max-Age", "3600")
		w.Header().Set("Set-Cookie", "a=b; Path=/")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pngPayload)
	}

	assertCleanCORSImageResponse := func(t *testing.T, resp *http.Response) {
		t.Helper()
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
		if got := resp.Header.Get("ETag"); got != `"raw-etag-42"` {
			t.Fatalf("ETag = %q, want %q", got, `"raw-etag-42"`)
		}
		if got := resp.Header.Get("Content-Disposition"); got != `inline; filename="shot.png"` {
			t.Fatalf("Content-Disposition = %q, want %q", got, `inline; filename="shot.png"`)
		}
		if got := resp.Header.Get("Content-Type"); got != "image/png" {
			t.Fatalf("Content-Type = %q, want image/png", got)
		}
		if !bytes.Equal(body, pngPayload) {
			t.Fatalf("binary payload mismatch: got %x, want %x", body, pngPayload)
		}
	}

	t.Run("cloud_http_fallback", func(t *testing.T) {
		apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/me":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
			case "/v1/projects":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(projectsJSON))
			case "/v1/questions":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[]`))
			case "/v1/projects/p-kanali/workspace/machines/kanali/fs/raw":
				writePollutedImage(w)
			default:
				http.NotFound(w, r)
			}
		}))
		defer apiTS.Close()

		_, _, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
			cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
				return cli.SSHTarget{}, errors.New("ssh unavailable")
			}
		})

		req, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/fs/raw?path=shot.png", nil)
		req.Header.Set("Authorization", "Bearer "+info.Token)
		req.Header.Set("Origin", "repose-app://desktop")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET cloud fallback fs/raw: %v", err)
		}
		assertCleanCORSImageResponse(t, resp)
	})

	t.Run("ssh_fast_path", func(t *testing.T) {
		apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/me":
				_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
			case "/v1/projects":
				_, _ = w.Write([]byte(projectsJSON))
			case "/v1/questions":
				_, _ = w.Write([]byte(`[]`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer apiTS.Close()

		guestMux := http.NewServeMux()
		guestMux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		})
		guestMux.HandleFunc("/api/v1/machines/kanali/fs/raw", func(w http.ResponseWriter, _ *http.Request) {
			writePollutedImage(w)
		})

		_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
			cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
				return cli.HostSSHTarget("kanali"), nil
			}
			cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 7777 }
			cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 7777, true }
			cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
				startMockUnixWorkspaceServer(t, localSock, guestMux)
				return nil
			}
			cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
				_ = os.Remove(localSock)
				return nil
			}
		})

		p, err := cb.resolveProject(context.Background(), "kanali")
		if err != nil {
			t.Fatalf("resolveProject: %v", err)
		}
		if _, err := cb.acquireWorkspaceTunnel(context.Background(), p); err != nil {
			t.Fatalf("acquireWorkspaceTunnel: %v", err)
		}

		req, _ := http.NewRequest(http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/fs/raw?path=shot.png", nil)
		req.Header.Set("Authorization", "Bearer "+info.Token)
		req.Header.Set("Origin", "repose-app://desktop")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET ssh fast path fs/raw: %v", err)
		}
		assertCleanCORSImageResponse(t, resp)
	})
}

func TestCloudBridgeStartIsNonBlockingAndPropagatesForwardProcess(t *testing.T) {
	// Slow API server: blocks /projects until unblocked so we prove BridgeStart
	// returns {state: "starting"} immediately (< 100ms) instead of blocking.
	blockAPI := make(chan struct{})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-blockAPI:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"upstream down"}`))
	}))
	defer apiSrv.Close()

	var capturedOnChange func([]cli.DesktopForwardEntry, int)
	_, cb, _, _ := newHookedCloudServer(t, apiSrv.URL, func(b *cloudBackend) {
		b.newForwarderFn = func(target cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
			capturedOnChange = onChange
			return newFakeDesktopForwarder(slug, onChange)
		}
	})
	defer close(blockAPI)

	// 1. ForwardTunnel.Process propagation from DesktopForwardEntry.
	cb.mu.Lock()
	rt := cb.getOrCreateRuntimeLocked("kanali")
	rt.autoEnabled = true
	cb.mu.Unlock()
	_ = cb.newForwarderForSlug(cli.HostSSHTarget("kanali"), "kanali")
	if capturedOnChange == nil {
		t.Fatal("expected capturedOnChange callback")
	}
	capturedOnChange([]cli.DesktopForwardEntry{
		{GuestPort: 5173, GuestHost: "127.0.0.1", LocalPort: 5173, Process: "vite", URL: "http://localhost:5173", Status: "active"},
	}, 4242)
	tunnels, err := cb.Tunnels(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("Tunnels: %v", err)
	}
	if len(tunnels.Forwards) != 1 || tunnels.Forwards[0].Process != "vite" {
		t.Fatalf("forwards = %+v, want Process=vite", tunnels.Forwards)
	}

	// 2. Subscribe to bridge_updated SSE events.
	sub, unsub := cb.hub.subscribe("kanali")
	defer unsub()

	start := time.Now()
	st, err := cb.BridgeStart(context.Background(), "kanali", BridgeStartRequest{Allow: []string{"github.com"}})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("BridgeStart: %v", err)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("BridgeStart blocked for %v, expected immediate < 200ms response", elapsed)
	}
	if st.Active || st.State != "starting" {
		t.Fatalf("initial BridgeStart status = %+v, want state=starting active=false", st)
	}

	// 3. Duplicate BridgeStart while starting must return 409 bridge_held.
	if _, err := cb.BridgeStart(context.Background(), "kanali", BridgeStartRequest{}); err == nil {
		t.Fatal("expected 409 bridge_held on concurrent BridgeStart")
	} else {
		var he *httpError
		if !errors.As(err, &he) || he.Status != http.StatusConflict || he.Code != "bridge_held" {
			t.Fatalf("duplicate BridgeStart err = %v, want 409 bridge_held", err)
		}
	}

	// 4. BridgeStop while starting cancels cleanly and publishes inactive.
	stopped, err := cb.BridgeStop(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("BridgeStop: %v", err)
	}
	if stopped.Active || stopped.State != "inactive" {
		t.Fatalf("BridgeStop status = %+v, want inactive", stopped)
	}
	gotInactive := false
	deadline := time.After(2 * time.Second)
	for !gotInactive {
		select {
		case frame := <-sub.ch:
			raw := string(frame.raw)
			if strings.Contains(raw, "event: bridge_updated") && strings.Contains(raw, `"state":"inactive"`) {
				gotInactive = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for bridge_updated inactive event")
		}
	}
}
