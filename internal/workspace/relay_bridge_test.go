package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/relaymcp"
)

type stubRelaySource struct{}

func (stubRelaySource) RelayAgents() []sample.RelayAgent                                 { return nil }
func (stubRelaySource) PendingSayFrom(string) (string, bool)                             { return "", false }
func (stubRelaySource) Say(context.Context, sample.SayRequest) (sample.SayOutcome, error) {
	return sample.SayOutcome{State: sample.SayDelivered}, nil
}

func TestRelayBridgeEndToEndDeliverySSEAndPrivacy(t *testing.T) {
	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// 1. Start a real guestd hooks.Server + relay.Relay on hooks.sock.
	rl := relay.New(relay.Config{
		Source:                  stubRelaySource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: tmp,
		VerifyWorkspaceCaller:   func(int) bool { return true },
		Log:                     logger,
	})
	hs := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, logger)
	hs.SetRelay(rl)
	if err := hs.Listen(); err != nil {
		t.Fatalf("hooks.Listen: %v", err)
	}
	go func() { _ = hs.Serve() }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Close(shutCtx)
	}()

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go rl.Run(runCtx)

	// 2. Start a real workspace.Server wired to hooksSock and bridgeSock.
	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
		Logger:            logger,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 5 * time.Millisecond
	defer srv.Close()

	// Simulate both threads sharing an agy ACP daemon in this test process.
	srv.relayBridge.testDaemonPIDs = []relay.WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}}
	srv.relayBridge.Start(runCtx)

	localSlug := srv.fleet.LocalSlug()

	// Create two parked (idle) Workspace threads with colliding titles to test deterministic slugs.
	thA, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title: "API Migration",
		Agent: AgentAgy,
		Model: "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("CreateThread A: %v", err)
	}
	thB, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title: "API Migration",
		Agent: AgentAgy,
		Model: "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("CreateThread B: %v", err)
	}

	// Force immediate sync with guestd.
	srv.relayBridge.SyncNow(runCtx)

	tokA := srv.relayBridge.TokenForThread(thA.ID)
	tokB := srv.relayBridge.TokenForThread(thB.ID)
	if len(tokA) < 32 || len(tokB) < 32 || tokA == tokB {
		t.Fatalf("expected distinct 256-bit capability tokens")
	}
	srv.relayBridge.SyncNow(runCtx)

	// Subscribe to live Workspace SSE stream to assert relay.message arrives in real time.
	sseCh, sseCancel := srv.broker.Subscribe()
	defer sseCancel()

	// 3. Call guestd's GET /relay/agents over hooks.sock using thread A's capability token.
	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", hooksSock)
			},
		},
		Timeout: 5 * time.Second,
	}

	listReq, _ := http.NewRequestWithContext(runCtx, http.MethodGet, "http://guestd/relay/agents", nil)
	listReq.Header.Set(hooks.RelayTokenHeader, tokA)
	listResp, err := unixClient.Do(listReq)
	if err != nil {
		t.Fatalf("GET /relay/agents: %v", err)
	}
	var listed struct {
		Agents []relay.Agent `json:"agents"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listed); err != nil {
		t.Fatalf("decode agents: %v", err)
	}
	_ = listResp.Body.Close()

	if len(listed.Agents) != 2 {
		t.Fatalf("expected 2 Workspace peers in agents_list, got %+v", listed.Agents)
	}
	var peerA, peerB relay.Agent
	for _, a := range listed.Agents {
		switch a.ThreadID {
		case thA.ID:
			peerA = a
		case thB.ID:
			peerB = a
		}
	}
	if !peerA.Self || peerA.Reach != sample.ReachWorkspace || peerA.Terminal != "workspace" {
		t.Fatalf("unexpected peerA: %+v", peerA)
	}
	if peerB.Self || peerB.Reach != sample.ReachWorkspace || peerB.Name == peerA.Name {
		t.Fatalf("expected distinct disambiguated peer names, got A=%q B=%q", peerA.Name, peerB.Name)
	}

	// 4. Thread A sends a secret-canary message to parked Thread B via hooks.sock!
	const secretBody = "CANARY_SECRET_HANDOFF_BODY_99123: check internal/api/router.go"
	sendPayload, _ := json.Marshal(map[string]any{
		"to":   peerB.Name,
		"text": secretBody,
	})
	sendReq, _ := http.NewRequestWithContext(runCtx, http.MethodPost, "http://guestd/relay/send", bytes.NewReader(sendPayload))
	sendReq.Header.Set("Content-Type", "application/json")
	sendReq.Header.Set(hooks.RelayTokenHeader, tokA)
	sendResp, err := unixClient.Do(sendReq)
	if err != nil {
		t.Fatalf("POST /relay/send: %v", err)
	}
	var sr relay.SendResult
	if err := json.NewDecoder(sendResp.Body).Decode(&sr); err != nil {
		t.Fatalf("decode send result: %v", err)
	}
	_ = sendResp.Body.Close()
	if sendResp.StatusCode != http.StatusOK || sr.State != sample.SayDelivered {
		t.Fatalf("expected 200 delivered, got status=%d res=%+v", sendResp.StatusCode, sr)
	}

	// 5. Verify Thread B woke up with clean Turn.Prompt and structured Turn.PeerOrigin!
	deadline := time.Now().Add(3 * time.Second)
	var detailB ThreadDetail
	for time.Now().Before(deadline) {
		detailB, err = srv.runner.GetThread(runCtx, localSlug, thB.ID)
		if err == nil && len(detailB.Turns) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(detailB.Turns) == 0 {
		t.Fatalf("expected Thread B to receive a turn from peer delivery")
	}
	turn0 := detailB.Turns[0]
	if turn0.Prompt != secretBody {
		t.Fatalf("Turn.Prompt should stay clean without protocol boilerplate, got %q", turn0.Prompt)
	}
	if turn0.PeerOrigin == nil || turn0.PeerOrigin.FromID != peerA.ID || turn0.PeerOrigin.FromThreadID != thA.ID || turn0.PeerOrigin.MsgID != sr.MsgID {
		t.Fatalf("unexpected Turn.PeerOrigin: %+v", turn0.PeerOrigin)
	}

	// 6. Verify real-time relay.message SSE event arrived on broker!
	gotRelayMsgSSE := false
	sseDeadline := time.After(3 * time.Second)
	for !gotRelayMsgSSE {
		select {
		case ev := <-sseCh:
			if ev.Type == "relay.message" {
				gotRelayMsgSSE = true
			}
		case <-sseDeadline:
			t.Fatalf("timed out waiting for live relay.message SSE event")
		}
	}

	// 7. Test human-in-the-loop @all broadcast via Workspace HTTP API.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	bcastBody, _ := json.Marshal(RelaySendRequest{
		To:   "@all",
		Text: "CANARY_BCAST_BODY_77441: pause merges until green",
	})
	bResp, err := http.Post(ts.URL+"/api/v1/machines/"+localSlug+"/agents/relay/send", "application/json", bytes.NewReader(bcastBody))
	if err != nil {
		t.Fatalf("POST broadcast: %v", err)
	}
	var br RelaySendResponse
	if err := json.NewDecoder(bResp.Body).Decode(&br); err != nil {
		t.Fatalf("decode broadcast response: %v", err)
	}
	_ = bResp.Body.Close()
	if bResp.StatusCode != http.StatusOK || !br.Broadcast || !br.Message.IsBroadcast || len(br.Recipients) != 2 {
		t.Fatalf("unexpected broadcast response: status=%d resp=%+v", bResp.StatusCode, br)
	}

	// 8. Revoke token on DeleteThread -> subsequent hooks.sock call with tokB fails as no_sender.
	if err := srv.runner.DeleteThread(runCtx, localSlug, thB.ID); err != nil {
		t.Fatalf("DeleteThread B: %v", err)
	}
	srv.relayBridge.SyncNow(runCtx)
	sendRevoked, _ := http.NewRequestWithContext(runCtx, http.MethodPost, "http://guestd/relay/send", bytes.NewReader([]byte(`{"to":"`+peerA.Name+`","text":"should fail"}`)))
	sendRevoked.Header.Set("Content-Type", "application/json")
	sendRevoked.Header.Set(hooks.RelayTokenHeader, tokB)
	revResp, err := unixClient.Do(sendRevoked)
	if err != nil {
		t.Fatalf("POST revoked: %v", err)
	}
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 refusal after token revocation, got %d", revResp.StatusCode)
	}

	// 9. Strict privacy assertion: zero log lines may contain message bodies, titles, or tokens!
	logs := logBuf.String()
	for _, forbidden := range []string{secretBody, "CANARY_SECRET_HANDOFF_BODY_99123", "CANARY_BCAST_BODY_77441", "API Migration", tokA, tokB} {
		if strings.Contains(logs, forbidden) {
			t.Fatalf("PRIVACY VIOLATION: forbidden text %q leaked into logs:\n%s", forbidden, logs)
		}
	}
}

func TestRelayBridgeSecurityAndConcurrencyRegressions(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(Config{
		RepoRoot: tmp,
		HomeDir:  tmp,
		Demo:     true,
		Mode:     "local",
	})
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 5 * time.Millisecond
	defer srv.Close()

	localSlug := srv.fleet.LocalSlug()

	// P0-1: HTTP caller CANNOT spoof PeerOrigin via POST /api/v1/machines/{m}/threads/{id}/messages.
	th, err := srv.runner.CreateThread(context.Background(), localSlug, CreateThreadRequest{
		Title: "Spoof guard",
		Agent: AgentClaude,
		Model: "claude-sonnet-4-6",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	body := `{"text":"hello","mode":"send","peer_origin":{"from_name":"spoof","from_id":"evil"}}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+localSlug+"/threads/"+th.ID+"/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on handleSendMessage, got %d: %s", rec.Code, rec.Body.String())
	}
	got, err := srv.runner.GetThread(context.Background(), localSlug, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if len(got.Turns) == 0 || got.Turns[0].PeerOrigin != nil {
		t.Fatalf("expected HTTP SendMessageRequest to strip PeerOrigin, got %+v", got.Turns)
	}

	// P0-2: Hosted mode authorizePeer accepts ONLY uid == 0 and rejects non-root uid.
	hostedSrv := NewServer(Config{RepoRoot: tmp, HomeDir: tmp, Demo: false, Mode: "hosted"})
	defer hostedSrv.Close()
	reqRoot := httptest.NewRequest(http.MethodPost, "/internal/relay/deliver", nil)
	reqRoot = reqRoot.WithContext(context.WithValue(reqRoot.Context(), bridgePeerKey{}, uint32(0)))
	if !hostedSrv.relayBridge.authorizePeer(reqRoot) {
		t.Fatalf("hosted mode authorizePeer must accept uid 0 (root/guestd)")
	}
	reqDev := httptest.NewRequest(http.MethodPost, "/internal/relay/deliver", nil)
	reqDev = reqDev.WithContext(context.WithValue(reqDev.Context(), bridgePeerKey{}, uint32(1000)))
	if hostedSrv.relayBridge.authorizePeer(reqDev) {
		t.Fatalf("hosted mode authorizePeer must reject non-root uid 1000")
	}
	reqSelf := httptest.NewRequest(http.MethodPost, "/internal/relay/deliver", nil)
	reqSelf = reqSelf.WithContext(context.WithValue(reqSelf.Context(), bridgePeerKey{}, uint32(os.Getuid())))
	if os.Getuid() != 0 && hostedSrv.relayBridge.authorizePeer(reqSelf) {
		t.Fatalf("hosted mode authorizePeer must reject same-user dev uid %d", os.Getuid())
	}

	// P1-1: Demo mode deduplicates step-gw-relay-send against demo-relay-1 (no obs-out duplicate).
	demoRec := httptest.NewRecorder()
	demoReq := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+localSlug+"/agents/relay", nil)
	srv.Handler().ServeHTTP(demoRec, demoReq)
	if demoRec.Code != http.StatusOK {
		t.Fatalf("GET demo relay: %d", demoRec.Code)
	}
	var demoRelay AgentRelayResponse
	if err := json.Unmarshal(demoRec.Body.Bytes(), &demoRelay); err != nil {
		t.Fatalf("decode demo relay: %v", err)
	}
	demoRelay1Count := 0
	for _, m := range demoRelay.Messages {
		if m.ID == "demo-relay-1" {
			demoRelay1Count++
		}
		if strings.HasPrefix(m.ID, "obs-out-thr-gateway-latency") {
			t.Fatalf("expected step-gw-relay-send to deduplicate as demo-relay-1, got duplicate %s", m.ID)
		}
	}
	if demoRelay1Count != 1 {
		t.Fatalf("expected exactly 1 demo-relay-1 message, got %d", demoRelay1Count)
	}

	// P1-4: DeliverPeerMessageIfIdle refuses settled threads with errThreadNotFound.
	settled := true
	if _, err := srv.runner.UpdateThread(context.Background(), localSlug, th.ID, UpdateThreadRequest{Settled: &settled}); err != nil {
		t.Fatalf("settle thread: %v", err)
	}
	if _, err := srv.runner.DeliverPeerMessageIfIdle(context.Background(), localSlug, th.ID, "wake settled", &PeerOrigin{FromID: "p1", FromName: "lead"}); err == nil {
		t.Fatalf("expected DeliverPeerMessageIfIdle to refuse settled thread")
	}

	// P0-5 & P1-5: Concurrent relayHistorySnapshot + updateRelayMessageDelivery (-race stress)
	// and aggregate top-level broadcast status across recipients.
	srv.recordRelayMessage(localSlug, RelayMessage{
		ID:          "bcast-race-1",
		BroadcastID: "bcast-race-1",
		IsBroadcast: true,
		ToAll:       true,
		From:        "ws-lead",
		FromName:    "lead",
		To:          "@all",
		ToName:      "All peers (2)",
		Recipients: []RelayRecipientStatus{
			{ID: "p1", Name: "peer-1", Status: "queued"},
			{ID: "p2", Name: "peer-2", Status: "queued"},
		},
		Status: "queued",
	})
	srv.updateRelayMessageDelivery(localSlug, "bcast-race-1", "p1", "delivered", "")
	snap1 := srv.relayHistorySnapshot(localSlug)
	var b1 *RelayMessage
	for i := range snap1 {
		if snap1[i].ID == "bcast-race-1" {
			b1 = &snap1[i]
			break
		}
	}
	if b1 == nil || b1.Status != "queued" {
		t.Fatalf("expected aggregate broadcast status to remain queued while p2 is queued, got %+v", b1)
	}
	srv.updateRelayMessageDelivery(localSlug, "bcast-race-1", "p2", "woke", "")
	snap2 := srv.relayHistorySnapshot(localSlug)
	for i := range snap2 {
		if snap2[i].ID == "bcast-race-1" && snap2[i].Status != "delivered" {
			t.Fatalf("expected aggregate broadcast status delivered when p1=delivered and p2=woke, got %s", snap2[i].Status)
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			st := "queued"
			if i%2 == 0 {
				st = "delivered"
			}
			srv.updateRelayMessageDelivery(localSlug, "bcast-race-1", "p1", st, "")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			rr := httptest.NewRecorder()
			rq := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+localSlug+"/agents/relay", nil)
			srv.Handler().ServeHTTP(rr, rq)
		}
	}()
	wg.Wait()
}

func TestRelayBridgeSteerCancelDoesNotClobberNewTurn(t *testing.T) {
	tmp := t.TempDir()
	tmpBin := t.TempDir()
	stateDir := t.TempDir()

	// Fake claude CLI: call 1 blocks until SIGTERM/SIGINT (simulating active turn steered);
	// call 2 completes cleanly.
	script := `#!/usr/bin/env python3
import json, os, signal, sys, time
state = ` + `"` + stateDir + `"` + `
count_file = os.path.join(state, "count")
try:
    n = int(open(count_file).read().strip()) + 1
except Exception:
    n = 1
open(count_file, "w").write(str(n))
if n == 1:
    got_sig = [False]
    def on_sig(signum, frame):
        got_sig[0] = True
    signal.signal(signal.SIGINT, on_sig)
    signal.signal(signal.SIGTERM, on_sig)
    open(os.path.join(state, "call1_started"), "w").write("1")
    while not got_sig[0]:
        time.sleep(0.02)
    time.sleep(0.1)
    sys.exit(0)
else:
    print(json.dumps({"type": "system", "subtype": "init", "session_id": "sid-steer-relay"}), flush=True)
    print(json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": "steered turn done"}]}}), flush=True)
    print(json.dumps({"type": "result", "session_id": "sid-steer-relay", "is_error": False}), flush=True)
`
	writeFakeExecutable(t, tmpBin, "claude", script)
	t.Setenv("PATH", tmpBin+":"+os.Getenv("PATH"))

	var (
		evMu   sync.Mutex
		turnEv []relay.WorkspaceTurnEvent
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("POST /relay/workspace/turn", func(w http.ResponseWriter, r *http.Request) {
		var ev relay.WorkspaceTurnEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err == nil {
			evMu.Lock()
			turnEv = append(turnEv, ev)
			evMu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksSock := startMockHooksSocket(t, mux)
	bridgeSock := filepath.Join(tmp, "relay.sock")

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()

	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	localSlug := srv.fleet.LocalSlug()
	td, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "initial turn",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	waitForFile(t, filepath.Join(stateDir, "call1_started"), 3*time.Second)

	// Interrupt the active turn: Turn 1 cancels as superseded while Turn 2 starts.
	if _, err := srv.runner.SendMessage(runCtx, localSlug, td.ID, SendMessageRequest{
		Text: "interrupted turn 2",
		Mode: "interrupt",
	}); err != nil {
		t.Fatalf("Interrupt SendMessage: %v", err)
	}

	// Wait for Turn 2 to emit completed.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		evMu.Lock()
		done := false
		for _, ev := range turnEv {
			if ev.Kind == "completed" {
				done = true
				break
			}
		}
		evMu.Unlock()
		if done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	evMu.Lock()
	defer evMu.Unlock()
	var sawCompleted bool
	for _, ev := range turnEv {
		if ev.Kind == "error" && ev.Summary == "cancelled" {
			t.Fatalf("superseded steer turn must NOT emit idle/cancelled turn event, got sequence: %+v", turnEv)
		}
		if ev.Kind == "completed" {
			sawCompleted = true
		}
	}
	if !sawCompleted {
		t.Fatalf("expected completed turn event after steer, got sequence: %+v", turnEv)
	}
}

func TestRelayBridgeSocketOwnershipAndSelfHealing(t *testing.T) {
	// 1. Local mode without SocketPath or explicit RelayBridgeSocket must NEVER
	// claim /run/repose/workspace/relay.sock (even when /run/repose/workspace exists).
	if got := defaultWorkspaceRelaySocket(Config{Mode: "local"}); got != "" {
		t.Fatalf("defaultWorkspaceRelaySocket(local) = %q, want empty", got)
	}
	if got := defaultWorkspaceRelaySocket(Config{Mode: "hosted"}); got != defaultRelayBridgeSocketPath {
		t.Fatalf("defaultWorkspaceRelaySocket(hosted) = %q, want %q", got, defaultRelayBridgeSocketPath)
	}
	if got := defaultWorkspaceRelaySocket(Config{Mode: "hosted", SocketPath: "/tmp/custom-ws/workspace.sock"}); got != "/tmp/custom-ws/relay.sock" {
		t.Fatalf("defaultWorkspaceRelaySocket(hosted+SocketPath) = %q, want /tmp/custom-ws/relay.sock", got)
	}

	tmp := t.TempDir()
	// 2. An unstarted server (like --selfcheck or unit tests) must NEVER remove
	// an existing file at RelayBridgeSocket when Close() runs.
	sentinelSock := filepath.Join(tmp, "live-relay.sock")
	if err := os.WriteFile(sentinelSock, []byte("live"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	unstarted := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: sentinelSock,
	})
	unstarted.hooksSocketPath = ""
	unstarted.Close()
	if _, err := os.Stat(sentinelSock); err != nil {
		t.Fatalf("unstarted server Close() must not remove existing relay socket: %v", err)
	}

	// 3. A started relayBridge must self-heal if its socket is externally unlinked,
	// and Close() must NOT remove a replacement file owned by another process.
	var syncCount int
	var syncMu sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, _ *http.Request) {
		syncMu.Lock()
		syncCount++
		syncMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksSock := startMockHooksSocket(t, mux)
	bridgeSock := filepath.Join(tmp, "rebound-relay.sock")

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	// Wait until initial socket is bound.
	if srv.relayBridge.SocketPath() != bridgeSock {
		t.Fatalf("expected bridge socket %q, got %q", bridgeSock, srv.relayBridge.SocketPath())
	}
	if _, err := os.Lstat(bridgeSock); err != nil {
		t.Fatalf("lstat initial bridge socket: %v", err)
	}

	// Simulate an external process unlinking relay.sock out from under repose-workspace.
	if err := os.Remove(bridgeSock); err != nil {
		t.Fatalf("remove bridge socket: %v", err)
	}
	if _, err := os.Lstat(bridgeSock); !os.IsNotExist(err) {
		t.Fatalf("expected bridge socket to be missing before SyncNow, got %v", err)
	}

	// SyncNow must detect the missing socket, transparently rebind it, and
	// serve requests again on the restored Unix socket.
	srv.relayBridge.SyncNow(runCtx)
	if _, err := os.Lstat(bridgeSock); err != nil {
		t.Fatalf("expected SyncNow to self-heal missing bridge socket: %v", err)
	}
	healedClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", bridgeSock)
			},
		},
		Timeout: 2 * time.Second,
	}
	evReq, _ := http.NewRequestWithContext(runCtx, http.MethodPost, "http://workspace/internal/relay/event", strings.NewReader(`{"type":"relay.peers"}`))
	evResp, err := healedClient.Do(evReq)
	if err != nil {
		t.Fatalf("POST /internal/relay/event on self-healed socket failed: %v", err)
	}
	_ = evResp.Body.Close()
	if evResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /internal/relay/event on self-healed socket status = %d, want 200", evResp.StatusCode)
	}

	// Now replace bridgeSock with another file and verify Close() leaves the
	// replacement file untouched (inode ownership guard).
	if err := os.Remove(bridgeSock); err != nil {
		t.Fatalf("remove healed socket: %v", err)
	}
	if err := os.WriteFile(bridgeSock, []byte("other-owner"), 0o600); err != nil {
		t.Fatalf("write replacement file: %v", err)
	}
	srv.Close()
	gotBytes, err := os.ReadFile(bridgeSock)
	if err != nil || string(gotBytes) != "other-owner" {
		t.Fatalf("Close() must not unlink a socket file owned by another inode; err=%v data=%q", err, string(gotBytes))
	}
}

func TestHealthProbeTriggersImmediateRelaySocketRepair(t *testing.T) {
	tmp := t.TempDir()
	syncCh := make(chan struct{}, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case syncCh <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksSock := startMockHooksSocket(t, mux)
	bridgeSock := filepath.Join(tmp, "relay.sock")

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		Demo:              false,
		Mode:              "hosted",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	// Drain initial startup sync.
	select {
	case <-syncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial SyncWorkspace")
	}

	// Unlink relay.sock out from under the running daemon.
	if err := os.Remove(bridgeSock); err != nil {
		t.Fatalf("remove bridgeSock: %v", err)
	}

	// Hit GET /api/v1/health (as guestd's recoverWorkspaceBridge does): the
	// daemon must repair relay.sock and push a fresh sync in milliseconds
	// rather than waiting for the 10s periodic sync tick.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health status = %d, want 200", rec.Code)
	}

	select {
	case <-syncCh:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("expected GET /api/v1/health to trigger immediate relay.sock repair and sync")
	}
	if _, err := os.Lstat(bridgeSock); err != nil {
		t.Fatalf("expected bridgeSock to be rebound after health probe: %v", err)
	}
}

func TestRelayBridgeEnsureTokenSyncedFlushesImmediately(t *testing.T) {
	tmp := t.TempDir()
	var (
		mu         sync.Mutex
		syncTokens []map[string]string
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, r *http.Request) {
		var req relay.WorkspaceSyncRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			toks := make(map[string]string, len(req.Peers))
			for _, p := range req.Peers {
				toks[p.ThreadID] = p.Token
			}
			mu.Lock()
			syncTokens = append(syncTokens, toks)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	hooksSock := startMockHooksSocket(t, mux)
	bridgeSock := filepath.Join(tmp, "relay.sock")

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           tmp,
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	localSlug := srv.fleet.LocalSlug()
	th, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title: "Sync Token Thread",
		Agent: AgentAgy,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	tok := srv.relayBridge.EnsureTokenSynced(runCtx, th.ID)
	if len(tok) < 32 {
		t.Fatalf("expected 256-bit token, got len=%d", len(tok))
	}

	mu.Lock()
	var found bool
	for _, snap := range syncTokens {
		if snap[th.ID] == tok {
			found = true
			break
		}
	}
	beforeCount := len(syncTokens)
	mu.Unlock()
	if !found {
		t.Fatalf("EnsureTokenSynced must synchronously flush the token to guestd before returning")
	}

	// Second call with the already-confirmed token should not force an extra sync.
	tok2 := srv.relayBridge.EnsureTokenSynced(runCtx, th.ID)
	if tok2 != tok {
		t.Fatalf("expected stable token, got %q != %q", tok2, tok)
	}
	mu.Lock()
	afterCount := len(syncTokens)
	mu.Unlock()
	if afterCount != beforeCount {
		t.Fatalf("expected no redundant sync for already-confirmed token (%d -> %d)", beforeCount, afterCount)
	}
}

func TestRelayBridgeEndToEndSpawnWorktreeCeilingAndFormatting(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGitCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGitCmd("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitCmd("add", "README.md")
	runGitCmd("commit", "-m", "init")

	sockDir := t.TempDir()
	hooksSock := filepath.Join(sockDir, "hooks.sock")
	bridgeSock := filepath.Join(sockDir, "relay.sock")

	rl := relay.New(relay.Config{
		Source:                  stubRelaySource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: sockDir,
		VerifyWorkspaceCaller:   func(int) bool { return true },
	})
	hookSrv := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, nil)
	hookSrv.SetRelay(rl)
	if err := hookSrv.Listen(); err != nil {
		t.Fatalf("hooks.Listen: %v", err)
	}
	go func() { _ = hookSrv.Serve() }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hookSrv.Close(shutCtx)
	}()

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go rl.Run(runCtx)
	srv := NewServer(Config{
		RepoRoot:          repo,
		HomeDir:           home,
		ThreadsDir:        filepath.Join(sockDir, "threads"),
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 5 * time.Millisecond
	srv.relayBridge.testDaemonPIDs = []relay.WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}}
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	localSlug := srv.fleet.LocalSlug()
	lead, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title:      "Lead Thread",
		Agent:      AgentAgy,
		Model:      "gemini-3-pro",
		AccessMode: AccessFull,
	})
	if err != nil {
		t.Fatalf("CreateThread lead: %v", err)
	}
	tokLead := srv.relayBridge.EnsureTokenSynced(runCtx, lead.ID)

	// 1. Spawn a codex worker in a fresh isolated git worktree with a prompt.
	spawnRes, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Agent:       "codex",
		Title:       "Fix auth race",
		Prompt:      "Investigate token refresh race and write regression tests.",
		NewWorktree: true,
		Branch:      "feat/fix-auth-race",
		BaseBranch:  "main",
	})
	if err != nil {
		t.Fatalf("SpawnAs new_worktree: %v", err)
	}
	if spawnRes.ThreadID == "" || spawnRes.PeerID == "" || spawnRes.Agent != "codex" || spawnRes.Branch != "feat/fix-auth-race" || spawnRes.Status != sample.StateWorking || !spawnRes.Subscribed || !spawnRes.Subagent || spawnRes.ParentThreadID != lead.ID {
		t.Fatalf("unexpected spawnRes: %+v", spawnRes)
	}
	if spawnRes.Model == "gemini-3-pro" {
		t.Fatalf("cross-brand spawn must NOT inherit lead's agy model, got %q", spawnRes.Model)
	}
	if _, err := os.Stat(spawnRes.Dir); err != nil {
		t.Fatalf("expected new git worktree dir %q to exist on disk: %v", spawnRes.Dir, err)
	}

	childTD, err := srv.runner.GetThread(runCtx, localSlug, spawnRes.ThreadID)
	if err != nil {
		t.Fatalf("GetThread spawned child: %v", err)
	}
	if len(childTD.Turns) == 0 || childTD.Turns[0].PeerOrigin == nil || !childTD.Turns[0].PeerOrigin.IsSpawn {
		t.Fatalf("expected turn 0 with PeerOrigin.IsSpawn=true, got %+v", childTD.Turns)
	}
	if childTD.Turns[0].PeerOrigin.FromThreadID != lead.ID {
		t.Fatalf("expected FromThreadID=%q, got %+v", lead.ID, childTD.Turns[0].PeerOrigin)
	}
	formatted := formatPeerModelPrompt(childTD.Turns[0].Prompt, childTD.Turns[0].PeerOrigin)
	if !strings.HasPrefix(formatted, "[spawned by ") {
		t.Fatalf("expected [spawned by ...] model prompt, got %q", formatted)
	}

	// 2. Same-brand top-level spawn inherits lead's model when model is omitted.
	sameRes, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Title:    "Same brand worker",
		TopLevel: true,
	})
	if err != nil {
		t.Fatalf("SpawnAs same brand: %v", err)
	}
	if sameRes.Agent != "agy" || sameRes.Model != "gemini-3-pro" || sameRes.Status != sample.StateIdle {
		t.Fatalf("expected inherited agy + gemini-3-pro idle thread, got %+v", sameRes)
	}

	// 3. Explicit bogus dir MUST fail instead of silently falling back to main.
	if _, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Dir: "/home/dev/does-not-exist-wt",
	}); relay.AsRefusal(err).Code != relay.CodeInvalidArg {
		t.Fatalf("expected invalid_argument for bogus dir, got %v", err)
	}

	// 4. Invalid branch for new_worktree MUST fail without leaving an orphan thread.
	beforeThreads := len(srv.runner.ListThreads(runCtx, localSlug, ""))
	if _, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		NewWorktree: true,
		Branch:      "--bad-branch",
	}); relay.AsRefusal(err).Code != relay.CodeInvalidArg {
		t.Fatalf("expected invalid_argument for invalid branch, got %v", err)
	}
	if afterThreads := len(srv.runner.ListThreads(runCtx, localSlug, "")); afterThreads != beforeThreads {
		t.Fatalf("failed git worktree spawn left an orphan thread: %d -> %d", beforeThreads, afterThreads)
	}

	// 5. Live access-mode downgrade on caller thread is enforced immediately in Workspace
	//    even BEFORE the next SyncWorkspace tick: explicit full is refused, while omitted
	//    access_mode seamlessly inherits the live downgraded plan mode!
	planMode := AccessPlan
	if _, err := srv.runner.UpdateThread(runCtx, localSlug, lead.ID, UpdateThreadRequest{AccessMode: &planMode}); err != nil {
		t.Fatalf("UpdateThread lead -> plan: %v", err)
	}
	if _, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		AccessMode: "full",
		TopLevel:   true,
	}); relay.AsRefusal(err).Code != relay.CodeAccessEscalation {
		t.Fatalf("expected live access_mode_escalation after lead switched to plan, got %v", err)
	}
	inheritedPlan, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Title:    "Inherited Plan Thread",
		TopLevel: true,
	})
	if err != nil {
		t.Fatalf("expected omitted access_mode after live downgrade to inherit plan, got %v", err)
	}
	if inheritedPlan.AccessMode != "plan" {
		t.Fatalf("expected inherited access_mode=plan, got %+v", inheritedPlan)
	}
}

func TestRelayBridgeLiveMCPBinarySpawnE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real repose-hook MCP binary E2E in -short mode")
	}
	hookBin := os.Getenv("REPOSE_LIVE_HOOK_BIN")
	if hookBin == "" {
		hookBin = filepath.Join(t.TempDir(), "repose-hook")
		build := exec.Command("go", "build", "-o", hookBin, "../../cmd/repose-hook")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build repose-hook: %v\n%s", err, out)
		}
	}

	home := t.TempDir()
	repo := filepath.Join(home, "demo-app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=LiveTest",
			"GIT_AUTHOR_EMAIL=live@repose.test",
			"GIT_COMMITTER_NAME=LiveTest",
			"GIT_COMMITTER_EMAIL=live@repose.test",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	runGit("add", "main.go")
	runGit("commit", "-m", "initial commit")

	sockDir := t.TempDir()
	hooksSock := filepath.Join(sockDir, "hooks.sock")
	bridgeSock := filepath.Join(sockDir, "relay.sock")

	rl := relay.New(relay.Config{
		Source:                  stubRelaySource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: sockDir,
		VerifyWorkspaceCaller:   func(int) bool { return true },
	})
	hs := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, nil)
	hs.SetRelay(rl)
	if err := hs.Listen(); err != nil {
		t.Fatalf("hooks.Listen: %v", err)
	}
	go func() { _ = hs.Serve() }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Close(shutCtx)
	}()

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	go rl.Run(runCtx)

	srv := NewServer(Config{
		RepoRoot:          repo,
		HomeDir:           home,
		ThreadsDir:        filepath.Join(sockDir, "threads"),
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 5 * time.Millisecond
	srv.relayBridge.testDaemonPIDs = []relay.WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}}
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	localSlug := srv.fleet.LocalSlug()

	// 1. Create lead thread via real Workspace HTTP API.
	leadResp, err := http.Post(ts.URL+"/api/v1/machines/"+localSlug+"/threads", "application/json",
		strings.NewReader(`{"title":"Lead Coordinator","agent":"agy","access_mode":"full"}`))
	if err != nil {
		t.Fatalf("POST lead thread: %v", err)
	}
	if leadResp.StatusCode != http.StatusCreated && leadResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(leadResp.Body)
		_ = leadResp.Body.Close()
		t.Fatalf("POST lead thread status=%d: %s", leadResp.StatusCode, string(body))
	}
	var created struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.NewDecoder(leadResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode lead thread: %v", err)
	}
	_ = leadResp.Body.Close()
	leadID := created.Thread.ID
	if leadID == "" {
		t.Fatalf("empty leadID from POST /threads")
	}
	leadTok := srv.relayBridge.EnsureTokenSynced(runCtx, leadID)
	if len(leadTok) < 32 {
		t.Fatalf("expected valid 256-bit leadTok, got len=%d", len(leadTok))
	}

	// 2. Spawn the REAL compiled `repose-hook mcp relay` binary over JSON-RPC stdio!
	cmd := exec.Command(hookBin, "mcp", "relay")
	cmd.Env = append(os.Environ(),
		"REPOSE_HOOK_SOCKET="+hooksSock,
		relaymcp.TokenEnvVar+"="+leadTok,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start repose-hook mcp relay: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()
	reader := bufio.NewReader(stdout)
	callMCP := func(id int, method string, params any) map[string]any {
		t.Helper()
		req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			req["params"] = params
		}
		raw, _ := json.Marshal(req)
		if _, err := stdin.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write mcp %s: %v", method, err)
		}
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read mcp %s: %v", method, err)
		}
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil {
			t.Fatalf("decode mcp %s: %v (%s)", method, err, string(line))
		}
		return out
	}
	callTool := func(id int, name string, args map[string]any) (string, bool) {
		t.Helper()
		resp := callMCP(id, "tools/call", map[string]any{"name": name, "arguments": args})
		res, _ := resp["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		content, _ := res["content"].([]any)
		if len(content) == 0 {
			return "", isErr
		}
		first, _ := content[0].(map[string]any)
		txt, _ := first["text"].(string)
		return txt, isErr
	}

	callMCP(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "clientInfo": map[string]any{"name": "agy-live-e2e"}})
	listResp := callMCP(2, "tools/list", nil)
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("expected 4 relay tools from real binary, got %d: %v", len(tools), tools)
	}

	// 3. Call delegate_task over real MCP stdio with new_worktree=true + request_id (subagent default: subagent=true, notify=true)!
	spawnOut, isErr := callTool(3, "delegate_task", map[string]any{
		"agent":        "codex",
		"title":        "Live Auth Fix",
		"role":         "builder",
		"prompt":       "Audit token refresh and add regression coverage.",
		"new_worktree": true,
		"branch":       "feat/live-auth-fix",
		"base_branch":  "main",
		"request_id":   "live-spawn-001",
	})
	if isErr {
		t.Fatalf("delegate_task error: %s", spawnOut)
	}
	var sr relay.SpawnResult
	if err := json.Unmarshal([]byte(spawnOut), &sr); err != nil {
		t.Fatalf("unmarshal SpawnResult: %v (%s)", err, spawnOut)
	}
	if sr.ThreadID == "" || sr.PeerID == "" || sr.Branch != "feat/live-auth-fix" || sr.Status != sample.StateWorking || !sr.Subscribed || !sr.Subagent || sr.ParentThreadID != leadID || sr.Role != "builder" {
		t.Fatalf("unexpected SpawnResult: %+v", sr)
	}

	// 4. Verify idempotent replay returns same thread_id with replayed=true.
	replayOut, isErr := callTool(4, "delegate_task", map[string]any{
		"agent":        "codex",
		"title":        "Live Auth Fix",
		"role":         "builder",
		"prompt":       "Audit token refresh and add regression coverage.",
		"new_worktree": true,
		"branch":       "feat/live-auth-fix",
		"base_branch":  "main",
		"request_id":   "live-spawn-001",
	})
	if isErr {
		t.Fatalf("replay delegate_task error: %s", replayOut)
	}
	var rr relay.SpawnResult
	if err := json.Unmarshal([]byte(replayOut), &rr); err != nil || !rr.Replayed || rr.ThreadID != sr.ThreadID {
		t.Fatalf("expected replayed=true same thread_id, got %+v (raw=%s)", rr, replayOut)
	}

	// 5. Verify real git worktree exists on disk.
	if wtList := runGit("worktree", "list"); !strings.Contains(wtList, "feat/live-auth-fix") {
		t.Fatalf("git worktree list missing feat/live-auth-fix:\n%s", wtList)
	}

	// 6. Verify agents_list immediately sees the newly delegated subagent with parent_thread_id and is_subagent.
	agentsOut, isErr := callTool(5, "agents_list", map[string]any{})
	if isErr || !strings.Contains(agentsOut, sr.ThreadID) || !strings.Contains(agentsOut, `"is_subagent":true`) {
		t.Fatalf("agents_list missing delegated subagent %s: err=%v out=%s", sr.ThreadID, isErr, agentsOut)
	}

	// 7. Verify Workspace HTTP API shows PeerOrigin.IsSpawn=true and subagent fields on Turn 0.
	tdResp, err := http.Get(ts.URL + "/api/v1/machines/" + localSlug + "/threads/" + sr.ThreadID)
	if err != nil {
		t.Fatalf("GET delegated thread: %v", err)
	}
	tdBytes, _ := io.ReadAll(tdResp.Body)
	_ = tdResp.Body.Close()
	if !strings.Contains(string(tdBytes), `"is_spawn":true`) || !strings.Contains(string(tdBytes), `"is_subagent":true`) {
		t.Fatalf("delegated thread JSON missing is_spawn/is_subagent:\n%s", string(tdBytes))
	}

	// 8. Verify live Plan downgrade blocks full escalation and inherits plan when omitted.
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/machines/"+localSlug+"/threads/"+leadID,
		strings.NewReader(`{"access_mode":"plan"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatalf("PATCH lead -> plan: %v", err)
	}
	_ = patchResp.Body.Close()

	escOut, isErr := callTool(6, "delegate_task", map[string]any{"access_mode": "full", "top_level": true})
	if !isErr || !strings.Contains(escOut, "cannot spawn a full thread from a plan thread") {
		t.Fatalf("expected escalation refusal, got err=%v out=%s", isErr, escOut)
	}

	planOut, isErr := callTool(7, "delegate_task", map[string]any{"title": "Read-only child", "top_level": true})
	if isErr || !strings.Contains(planOut, `"access_mode":"plan"`) || !strings.Contains(planOut, `"status":"idle"`) {
		t.Fatalf("expected inherited plan idle child, got err=%v out=%s", isErr, planOut)
	}
	var planSR relay.SpawnResult
	if err := json.Unmarshal([]byte(planOut), &planSR); err != nil {
		t.Fatalf("unmarshal planSR: %v", err)
	}

	// 9. Follow-up agent_send over real MCP stdio to the newly spawned idle thread.
	sendOut, isErr := callTool(8, "agent_send", map[string]any{
		"to":   planSR.PeerID,
		"text": "Review the architecture notes only.",
	})
	if isErr || !strings.Contains(sendOut, `"state":"delivered"`) {
		t.Fatalf("agent_send to spawned thread failed: err=%v out=%s", isErr, sendOut)
	}

	// 10. Default subagent delegation delivers turn_ended to real agent_wait over MCP stdio!
	watchOut, isErr := callTool(9, "delegate_task", map[string]any{
		"title":  "Watched worker",
		"role":   "reviewer",
		"prompt": "Finish quick task",
	})
	if isErr || !strings.Contains(watchOut, `"subscribed":true`) || !strings.Contains(watchOut, `"subagent":true`) {
		t.Fatalf("subagent delegation failed: err=%v out=%s", isErr, watchOut)
	}
	var watchSR relay.SpawnResult
	if err := json.Unmarshal([]byte(watchOut), &watchSR); err != nil {
		t.Fatalf("unmarshal watchSR: %v", err)
	}
	waitOut, isErr := callTool(10, "agent_wait", map[string]any{
		"from":      watchSR.PeerID,
		"timeout_s": 10,
	})
	if isErr || !strings.Contains(waitOut, `"kind":"turn_ended"`) || !strings.Contains(waitOut, watchSR.PeerID) {
		t.Fatalf("expected turn_ended from delegated subagent, got err=%v out=%s", isErr, waitOut)
	}

	t.Logf("LIVE MCP BINARY E2E PASSED: delegated=%s (branch=%s), planChild=%s, watched=%s (turn_ended=%s)",
		sr.ThreadID, sr.Branch, planSR.ThreadID, watchSR.ThreadID, waitOut)
}

// TestSettledThreadKeepsTokenAndPIDUntilDeleted verifies DECISIONS I-2736
// (reopened scenario): settling a thread omits it from guestd sync while
// keeping its capability token and live agent PIDs in memory so reopening it
// restores identity; deleting the thread prunes both.
func TestSettledThreadKeepsTokenAndPIDUntilDeleted(t *testing.T) {
	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")

	var mu sync.Mutex
	var lastSync relay.WorkspaceSyncRequest
	ln, err := net.Listen("unix", hooksSock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/relay/workspace/sync" {
			var req relay.WorkspaceSyncRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastSync = req
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close(); _ = ln.Close() })

	srv := NewServer(Config{
		RepoRoot:      tmp,
		HomeDir:       tmp,
		ThreadsDir:    filepath.Join(tmp, "threads"),
		AttachmentDir: filepath.Join(tmp, "att"),
		Demo:          false,
		Mode:          "local",
	})
	srv.hooksSocketPath = hooksSock
	defer srv.Close()

	ctx := context.Background()
	localSlug := srv.fleet.LocalSlug()
	th, err := srv.runner.CreateThread(ctx, localSlug, CreateThreadRequest{
		Title: "Reopenable",
		Agent: AgentClaude,
		Model: "claude-opus-5-6",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.relayBridge.TrackThreadPID(th.ID, 4242)
	if !srv.relayBridge.SyncNow(ctx) {
		t.Fatal("initial SyncNow returned false")
	}
	origTok := srv.relayBridge.TokenForThread(th.ID)
	if origTok == "" {
		t.Fatal("expected non-empty token")
	}

	// Settle the thread: omitted from sync, but token + PID stay retained.
	settled := true
	if _, err := srv.runner.UpdateThread(ctx, localSlug, th.ID, UpdateThreadRequest{Settled: &settled}); err != nil {
		t.Fatal(err)
	}
	if !srv.relayBridge.SyncNow(ctx) {
		t.Fatal("settled SyncNow returned false")
	}
	mu.Lock()
	if len(lastSync.Peers) != 0 {
		mu.Unlock()
		t.Fatalf("settled thread should be omitted from sync, got %+v", lastSync.Peers)
	}
	mu.Unlock()

	// Reopen the thread: same token and PID 4242 are sent back to guestd.
	settled = false
	if _, err := srv.runner.UpdateThread(ctx, localSlug, th.ID, UpdateThreadRequest{Settled: &settled}); err != nil {
		t.Fatal(err)
	}
	if !srv.relayBridge.SyncNow(ctx) {
		t.Fatal("reopened SyncNow returned false")
	}
	mu.Lock()
	peers := append([]relay.WorkspacePeer(nil), lastSync.Peers...)
	mu.Unlock()
	if len(peers) != 1 || peers[0].ThreadID != th.ID || peers[0].Token != origTok || len(peers[0].ActivePIDs) != 1 || peers[0].ActivePIDs[0] != 4242 {
		t.Fatalf("reopened peer lost token or PID: %+v (want token=%q pid=4242)", peers, origTok)
	}

	// Delete the thread: token and PID are pruned on next sync.
	if err := srv.runner.DeleteThread(ctx, localSlug, th.ID); err != nil {
		t.Fatal(err)
	}
	srv.relayBridge.SyncNow(ctx)
	srv.relayBridge.mu.Lock()
	_, hasTok := srv.relayBridge.tokens[th.ID]
	_, hasPID := srv.relayBridge.activePIDs[th.ID]
	srv.relayBridge.mu.Unlock()
	if hasTok || hasPID {
		t.Fatalf("deleted thread retained state: hasTok=%v hasPID=%v", hasTok, hasPID)
	}
}

// TestReportTurnRetriesAfterSyncAndHealthQueryTriggersSync verifies DECISIONS
// I-2736: a turn event that guestd rejects transiently is re-sent after a sync,
// and GET /api/v1/health?relay_sync=1 triggers an immediate sync.
func TestReportTurnRetriesAfterSyncAndHealthQueryTriggersSync(t *testing.T) {
	origRetry := turnRetry
	turnRetry = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	t.Cleanup(func() { turnRetry = origRetry })

	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")

	var mu sync.Mutex
	syncCount := 0
	turnAttempts := 0
	syncCh := make(chan struct{}, 8)

	ln, err := net.Listen("unix", hooksSock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/relay/workspace/sync":
			syncCount++
			select {
			case syncCh <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusOK)
		case "/relay/workspace/turn":
			turnAttempts++
			if turnAttempts == 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close(); _ = ln.Close() })

	srv := NewServer(Config{
		RepoRoot:      tmp,
		HomeDir:       tmp,
		ThreadsDir:    filepath.Join(tmp, "threads"),
		AttachmentDir: filepath.Join(tmp, "att"),
		Demo:          false,
		Mode:          "local",
	})
	srv.hooksSocketPath = hooksSock
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.relayBridge.Start(ctx)

	localSlug := srv.fleet.LocalSlug()
	th, err := srv.runner.CreateThread(ctx, localSlug, CreateThreadRequest{
		Title: "TurnRetry",
		Agent: AgentClaude,
		Model: "claude-opus-5-6",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !srv.relayBridge.SyncNow(ctx) {
		t.Fatal("SyncNow failed")
	}

	// First /relay/workspace/turn returns 409; reportTurn re-syncs and retries.
	mu.Lock()
	syncsBefore := syncCount
	mu.Unlock()
	srv.relayBridge.reportTurn(ctx, relay.WorkspaceTurnEvent{
		ThreadID: th.ID,
		Kind:     "completed",
		State:    sample.StateIdle,
	})
	mu.Lock()
	gotAttempts := turnAttempts
	gotSyncs := syncCount
	mu.Unlock()
	if gotAttempts != 2 {
		t.Fatalf("turnAttempts = %d, want 2", gotAttempts)
	}
	if gotSyncs <= syncsBefore {
		t.Fatalf("expected SyncNow before retry: before=%d after=%d", syncsBefore, gotSyncs)
	}

	// Drain syncCh then hit GET /api/v1/health?relay_sync=1.
	for len(syncCh) > 0 {
		<-syncCh
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/v1/health?relay_sync=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	select {
	case <-syncCh:
	case <-time.After(3 * time.Second):
		t.Fatal("GET /api/v1/health?relay_sync=1 did not trigger a relay sync")
	}
}

// TestDemoServerNeverConnectsToGuestdRelay verifies DECISIONS I-2736: a server
// with Demo=true clears hooksSocketPath so demo threads can never reach a real
// guestd relay even if NoGuestdRelay was not set explicitly.
func TestDemoServerNeverConnectsToGuestdRelay(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(Config{
		RepoRoot:      tmp,
		HomeDir:       tmp,
		ThreadsDir:    filepath.Join(tmp, "threads"),
		AttachmentDir: filepath.Join(tmp, "att"),
		Demo:          true,
		Mode:          "local",
	})
	defer srv.Close()
	if srv.hooksSocketPath != "" {
		t.Fatalf("demo server hooksSocketPath = %q, want empty", srv.hooksSocketPath)
	}
	if srv.relayBridge.SyncNow(context.Background()) {
		t.Fatal("demo server SyncNow returned true, want false")
	}
}

// TestDelegateTaskDefaultModelPrefsFreshCatalogAndModelDiscovery covers the
// full incident + sibling matrix (DECISIONS I-2813):
// 1. Cross-agent delegate_task(agent="claude") honors saved per-agent Workspace
//    preferences even while default_agent is agy.
// 2. Without a per-agent override, delegate_task refreshes Claude's local
//    catalog instead of pinning a stale disk/memory snapshot.
// 3. Version-gated models (e.g. claude-opus-5-6 on claude 2.1.332) surface an
//    explicit hint naming the required version and available model IDs.
// 4. agents_list shows each peer's model and agents_list(include_models=true)
//    returns live defaults, available model IDs, and version_gated metadata.
func TestDelegateTaskDefaultModelPrefsFreshCatalogAndModelDiscovery(t *testing.T) {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockDir := t.TempDir()
	hooksSock := filepath.Join(sockDir, "hooks.sock")
	bridgeSock := filepath.Join(sockDir, "relay.sock")
	homeDir := t.TempDir()
	repoDir := filepath.Join(sockDir, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	// Write a live Claude catalog on disk where Opus 5.6 requires 2.1.354+,
	// Opus 5.5 and Fable 5.2 work on 2.1.332, and settings.json requests opus[1m].
	catDir := filepath.Join(homeDir, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatal(err)
	}
	catJSON := `{"catalog":{"config":{"provider_alias_targets":{"opus":{"default":"claude-opus-5-6"}},"models":[{"id":"claude-opus-5-6","name":"Opus 5.6","section":"main"},{"id":"claude-opus-5-5","name":"Opus 5.5","section":"main","min_claude_code_version":"2.1.280"},{"id":"claude-fable-5-2","name":"Fable 5.2","section":"main","min_claude_code_version":"2.1.290"},{"id":"claude-sonnet-5-5","name":"Sonnet 5.5","section":"main"}]}}}`
	if err := os.WriteFile(filepath.Join(catDir, "live-cc.json"), []byte(catJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, ".claude", "settings.json"), []byte(`{"model":"opus[1m]"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, ".claude.json"), []byte(`{"additionalModelOptionsCache":[{"value":"cc-update-required-1","label":"Opus 5.6 (disabled)","description":"Update to 2.1.354+ to use Opus 5.6","disabled":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rl := relay.New(relay.Config{
		Source:                  stubRelaySource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: sockDir,
		VerifyWorkspaceCaller:   func(int) bool { return true },
	})
	hs := hooks.NewServer(hooksSock, os.Getgid(), func(string, string, string, string) {}, nil, nil)
	hs.SetRelay(rl)
	if err := hs.Listen(); err != nil {
		t.Fatalf("hooks.Listen: %v", err)
	}
	go func() { _ = hs.Serve() }()
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = hs.Close(shutCtx)
	}()
	go rl.Run(runCtx)

	srv := NewServer(Config{
		Addr:              "127.0.0.1:0",
		PreviewAddr:       "127.0.0.1:0",
		RepoRoot:          repoDir,
		HomeDir:           homeDir,
		AttachmentDir:     filepath.Join(sockDir, "att"),
		ThreadsDir:        filepath.Join(sockDir, "threads"),
		PrefsPath:         filepath.Join(sockDir, "prefs.json"),
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
	})
	srv.hooksSocketPath = hooksSock
	srv.runner.simulateLocal = true
	srv.runner.streamStepDelay = 5 * time.Millisecond

	claudeVer := "2.1.332"
	srv.models.lookPathFn = func(bin string) (string, error) {
		if bin == "claude" || bin == "agy" {
			return "/usr/bin/" + bin, nil
		}
		return "", os.ErrNotExist
	}
	srv.models.cliVersionFn = func(_ context.Context, bin string) string {
		if bin == "claude" {
			return claudeVer
		}
		return ""
	}
	srv.models.runCmdFn = func(_ context.Context, bin string, _ ...string) ([]byte, error) {
		if bin == "agy" {
			return []byte("gemini-4-neon-high\tGemini Neon (High)\ngemini-4-neon-low\tGemini Neon (Low)\n"), nil
		}
		return nil, os.ErrNotExist
	}
	srv.relayBridge.testDaemonPIDs = []relay.WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}}
	srv.relayBridge.Start(runCtx)
	defer srv.Close()

	localSlug := srv.fleet.LocalSlug()
	lead, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title:      "Agy Parent",
		Agent:      AgentAgy,
		Model:      "gemini-4-neon-high",
		AccessMode: AccessFull,
	})
	if err != nil {
		t.Fatal(err)
	}
	tokLead := srv.relayBridge.EnsureTokenSynced(runCtx, lead.ID)

	// 1. With claude 2.1.332 and no user preference, delegate_task(agent="claude")
	//    resolves claude-opus-5-5 AND emits a clear hint naming the version gate and claude-fable-5-2.
	res1, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Agent:  "claude",
		Title:  "Version-gated default",
		Prompt: "Inspect build",
	})
	if err != nil {
		t.Fatalf("SpawnAs claude on 2.1.332: %v", err)
	}
	if res1.Model != "claude-opus-5-5" || !strings.Contains(res1.Hint, "claude-opus-5-6") || !strings.Contains(res1.Hint, "2.1.354+") || !strings.Contains(res1.Hint, "claude-fable-5-2") {
		t.Fatalf("expected claude-opus-5-5 + version-gate hint, got model=%q hint=%q", res1.Model, res1.Hint)
	}

	// 2. User saves claude-fable-5-2 for Claude, then switches active default to agy.
	//    Cross-agent delegate_task(agent="claude") MUST honor saved claude-fable-5-2!
	clAg := AgentClaude
	clMod := "claude-fable-5-2"
	clEff := EffortHigh
	if _, err := srv.notifier.UpdatePreferences(localSlug, MachinePreferencesPatch{
		DefaultAgent:  &clAg,
		DefaultModel:  &clMod,
		DefaultEffort: &clEff,
	}); err != nil {
		t.Fatal(err)
	}
	agyAg := AgentAgy
	agyMod := "gemini-4-neon-high"
	if _, err := srv.notifier.UpdatePreferences(localSlug, MachinePreferencesPatch{
		DefaultAgent: &agyAg,
		DefaultModel: &agyMod,
	}); err != nil {
		t.Fatal(err)
	}

	res2, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Agent:  "claude",
		Title:  "Honors per-agent pref",
		Prompt: "Inspect build with saved default",
	})
	if err != nil {
		t.Fatalf("SpawnAs claude with per-agent pref: %v", err)
	}
	if res2.Model != "claude-fable-5-2" {
		t.Fatalf("expected saved per-agent default claude-fable-5-2, got %q (hint=%q)", res2.Model, res2.Hint)
	}

	// 3. agents_list without include_models shows peer.Model and omits available_models.
	listPlain, err := rl.ListFiltered(relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.ListRequest{})
	if err != nil {
		t.Fatalf("ListFiltered plain: %v", err)
	}
	if len(listPlain.AvailableModels) != 0 {
		t.Fatalf("expected empty available_models when include_models=false, got %+v", listPlain.AvailableModels)
	}
	foundChildModel := false
	for _, a := range listPlain.Agents {
		if a.ThreadID == res2.ThreadID && a.Model == "claude-fable-5-2" {
			foundChildModel = true
		}
	}
	if !foundChildModel {
		t.Fatalf("expected spawned child peer with model=claude-fable-5-2 in agents_list, got %+v", listPlain.Agents)
	}

	// 4. agents_list(include_models=true) returns installed harnesses, effective
	//    defaults (including saved per-agent override), available models, and version_gated.
	listModels, err := rl.ListFiltered(relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.ListRequest{IncludeModels: true})
	if err != nil {
		t.Fatalf("ListFiltered include_models: %v", err)
	}
	var claudeCat *relay.AgentModelCatalog
	for i := range listModels.AvailableModels {
		if listModels.AvailableModels[i].Agent == "claude" {
			claudeCat = &listModels.AvailableModels[i]
			break
		}
	}
	if claudeCat == nil {
		t.Fatalf("missing claude entry in available_models: %+v", listModels.AvailableModels)
	}
	if claudeCat.DefaultModel != "claude-fable-5-2" || claudeCat.InstalledVersion != "2.1.332" {
		t.Fatalf("unexpected claude catalog default/version: %+v", claudeCat)
	}
	if len(claudeCat.VersionGated) != 1 || claudeCat.VersionGated[0].ID != "claude-opus-5-6" || claudeCat.VersionGated[0].MinVersion != "2.1.354" {
		t.Fatalf("expected version_gated claude-opus-5-6 in available_models, got %+v", claudeCat)
	}

	// 5. Clear user's Claude override, upgrade Claude binary to 2.1.354, invalidate,
	//    and verify delegate_task(agent="claude") immediately resolves claude-opus-5-6 with no warning hint.
	if _, err := srv.notifier.UpdatePreferences(localSlug, MachinePreferencesPatch{
		AgentDefaults: map[AgentKind]AgentModelDefault{AgentClaude: {Model: ""}},
	}); err != nil {
		t.Fatal(err)
	}
	claudeVer = "2.1.354"
	srv.models.InvalidateAgent(AgentClaude)
	res3, err := rl.SpawnAs(runCtx, relay.Caller{PID: os.Getpid(), Token: tokLead}, relay.SpawnRequest{
		Agent:  "claude",
		Title:  "Upgraded claude",
		Prompt: "Inspect build on 2.1.354",
	})
	if err != nil {
		t.Fatalf("SpawnAs claude on 2.1.354: %v", err)
	}
	if res3.Model != "claude-opus-5-6" || strings.Contains(res3.Hint, "gates") || strings.Contains(res3.Hint, "requires") {
		t.Fatalf("expected claude-opus-5-6 with no version-gate hint after upgrade, got model=%q hint=%q", res3.Model, res3.Hint)
	}
}
