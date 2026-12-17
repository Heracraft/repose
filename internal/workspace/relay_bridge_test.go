package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sample"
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

	// Steer the active turn: Turn 1 cancels as superseded while Turn 2 starts.
	if _, err := srv.runner.SendMessage(runCtx, localSlug, td.ID, SendMessageRequest{
		Text: "steered turn 2",
		Mode: "steer",
	}); err != nil {
		t.Fatalf("Steer SendMessage: %v", err)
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
