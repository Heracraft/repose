package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

func TestWorkspacePeersListDeduplicateAndSharedDaemonIdentity(t *testing.T) {
	procDir := procTree(t, map[int]proc{
		// Shared ACP daemon pid 500 under repose-workspace pid 400.
		400: {comm: "repose-workspace", ppid: 1},
		500: {comm: "agy", ppid: 400},
		// Two concurrent MCP children spawned by the shared agy ACP daemon.
		501: {comm: "repose-mcp", ppid: 500},
		502: {comm: "repose-mcp", ppid: 500},
		// Independent windowless Claude Desktop session pid 600 (must NOT be deduplicated).
		600: {comm: "claude", ppid: 1},
		// Tmux agent pid 700 with pane pid 699 and its MCP child 701.
		699: {comm: "bash", ppid: 1},
		700: {comm: "codex", ppid: 699},
		701: {comm: "repose-mcp", ppid: 700},
	})

	src := &fakeSource{
		agents: []sample.RelayAgent{
			// Raw windowless agy process belonging to repose-workspace -> MUST be deduplicated.
			{Proc: pk(500), ID: "raw-agy-acp-500", Agent: "agy", Terminal: "none", State: sample.StateWorking, Reach: sample.ReachNone},
			// Independent windowless Claude Desktop -> MUST remain visible.
			{Proc: pk(600), ID: "desktop-claude-600", Agent: "claude", Terminal: "none", State: sample.StateIdle, Reach: sample.ReachInbox},
			// Tmux codex window.
			{Proc: pk(700), ID: "tmux-codex-700", Agent: "codex", Window: "codex-tests", WindowID: "@1", PanePID: 699, Pane: "%1", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		},
	}

	tokA := strings.Repeat("a", 64)
	tokB := strings.Repeat("b", 64)
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)

	var deliveredMu sync.Mutex
	var delivered []WorkspaceDeliverRequest
	rl := New(Config{
		Source:                src,
		ProcRoot:              procDir,
		Now:                   func() time.Time { return now },
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 400 },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			deliveredMu.Lock()
			delivered = append(delivered, req)
			deliveredMu.Unlock()
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})

	// Unauthorized caller must be refused.
	if err := rl.SyncWorkspace(701, WorkspaceSyncRequest{}); err == nil || AsRefusal(err).Code != CodeNoSender {
		t.Fatalf("expected unauthorized sync refusal, got %v", err)
	}

	// Register two concurrent agy Workspace threads (one working, one parked idle).
	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
		Peers: []WorkspacePeer{
			{ID: "ws-thread-a", ThreadID: "thr-a", Name: "conductor", Title: "Lead Conductor", Agent: "agy", Dir: "kanali", Branch: "main", State: sample.StateWorking, Token: tokA},
			{ID: "ws-thread-b", ThreadID: "thr-b", Name: "ui-builder", Title: "UI Builder", Agent: "agy", Dir: "kanali-ui", Branch: "feat/ui", State: sample.StateIdle, Token: tokB},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// 1. Caller A (on shared ACP pid 501 with tokA) lists agents:
	//    - raw-agy-acp-500 is deduplicated
	//    - desktop-claude-600 and tmux-codex-700 remain
	//    - both Workspace threads (including parked idle thr-b) appear with reach=workspace, can_send=true
	//    - self=true ONLY on ws-thread-a.
	listA, err := rl.ListAs(Caller{PID: 501, Token: tokA})
	if err != nil {
		t.Fatalf("ListAs A: %v", err)
	}
	byID := map[string]Agent{}
	for _, a := range listA {
		byID[a.ID] = a
	}
	if _, dup := byID["raw-agy-acp-500"]; dup {
		t.Fatalf("raw Workspace ACP process should have been deduplicated from agents_list: %+v", listA)
	}
	if _, ok := byID["desktop-claude-600"]; !ok {
		t.Fatalf("independent Claude Desktop process was wrongly deduplicated")
	}
	if a := byID["ws-thread-a"]; !a.Self || a.Reach != sample.ReachWorkspace || a.Terminal != TerminalWorkspace || !a.CanSend || a.ThreadID != "thr-a" {
		t.Fatalf("unexpected ws-thread-a row: %+v", a)
	}
	if b := byID["ws-thread-b"]; b.Self || b.Reach != sample.ReachWorkspace || b.State != sample.StateIdle || !b.CanSend || b.Title != "UI Builder" {
		t.Fatalf("unexpected parked ws-thread-b row: %+v", b)
	}

	// 2. Concurrent thread A sends to parked idle thread B using shared ACP PID 501 + tokA.
	res, err := rl.SendAs(context.Background(), Caller{PID: 501, Token: tokA}, SendRequest{
		To:   "ui-builder",
		Text: "Build PeerMessageCard and PeerSendCard.",
	})
	if err != nil {
		t.Fatalf("SendAs A->B: %v", err)
	}
	if res.State != sample.SayDelivered || res.To != "ws-thread-b" {
		t.Fatalf("expected immediate delivery to parked Workspace thread, got %+v", res)
	}
	deliveredMu.Lock()
	if len(delivered) != 1 || delivered[0].ThreadID != "thr-b" || delivered[0].FromID != "ws-thread-a" || delivered[0].FromName != "conductor" {
		t.Fatalf("unexpected WorkspaceDeliver payload: %+v", delivered)
	}
	deliveredMu.Unlock()

	// 3. Anti-spoofing: tmux caller 701 presenting tokA MUST STILL be attributed to tmux codex-tests,
	//    NEVER allowed to impersonate Workspace thread A!
	listTmuxSpoof, err := rl.ListAs(Caller{PID: 701, Token: tokA})
	if err != nil {
		t.Fatalf("ListAs tmux spoof: %v", err)
	}
	for _, a := range listTmuxSpoof {
		if a.ID == "ws-thread-a" && a.Self {
			t.Fatalf("SECURITY VIOLATION: tmux caller spoofed Workspace thread A using stolen token")
		}
		if a.ID == "tmux-codex-700" && !a.Self {
			t.Fatalf("tmux caller should remain attributed to tmux-codex-700")
		}
	}

	// 4. Thread B (now working) receives a second message -> queued FIFO, then drained when B finishes turn!
	res2, err := rl.SendAs(context.Background(), Caller{PID: 701}, SendRequest{
		To:   "ui-builder",
		Text: "Second queued task from tmux codex.",
	})
	if err != nil {
		t.Fatalf("SendAs tmux->busy B: %v", err)
	}
	if res2.State != sample.SayWaiting || res2.QueuePosition != 1 {
		t.Fatalf("expected FIFO queued state=waiting pos=1, got %+v", res2)
	}

	// Thread B finishes its first turn -> conductor (now idle) gets reactive wake & queued msg drains!
	if err := rl.ObserveWorkspaceTurn(400, WorkspaceTurnEvent{
		ThreadID: "thr-a",
		Kind:     sample.KindCompleted,
		State:    sample.StateIdle,
	}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn A idle: %v", err)
	}
	if err := rl.ObserveWorkspaceTurn(400, WorkspaceTurnEvent{
		ThreadID: "thr-b",
		Kind:     sample.KindCompleted,
		State:    sample.StateIdle,
		Summary:  "Cards built.",
	}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn B completed: %v", err)
	}

	// Wake() runs DrainOutbox + immediate idle wake (without waiting WakeAfter 15s!).
	rl.Wake(context.Background())

	deliveredMu.Lock()
	defer deliveredMu.Unlock()
	if len(delivered) != 3 {
		t.Fatalf("expected 3 deliveries (initial A->B, drained tmux->B, immediate wake B->A), got %d: %+v", len(delivered), delivered)
	}
	if delivered[1].ThreadID != "thr-b" || delivered[1].FromID != "tmux-codex-700" {
		t.Fatalf("expected drained FIFO message from tmux-codex-700 to thr-b, got %+v", delivered[1])
	}
	if delivered[2].ThreadID != "thr-a" || !delivered[2].IsWake || delivered[2].WakeKind != KindTurnEnded {
		t.Fatalf("expected immediate reactive wake to idle thr-a, got %+v", delivered[2])
	}
}

func TestBroadcastFanoutStormGuardAndGroupedFeed(t *testing.T) {
	procDir := procTree(t, map[int]proc{
		400: {comm: "repose-workspace", ppid: 1},
		410: {comm: "agy", ppid: 400},
		501: {comm: "repose-mcp", ppid: 410},
		420: {comm: "claude", ppid: 400},
		502: {comm: "repose-mcp", ppid: 420},
	})

	src := &fakeSource{
		agents: []sample.RelayAgent{
			{Proc: pk(800), ID: "tmux-1", Agent: "codex", Window: "codex-1", WindowID: "@1", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
			{Proc: pk(801), ID: "herdr-1", Agent: "pi", Window: "pi-herdr", Terminal: "herdr", State: sample.StateIdle, Reach: sample.ReachNone},
		},
	}

	tokA := strings.Repeat("1", 64)
	tokB := strings.Repeat("2", 64)
	now := time.Date(2026, 12, 15, 16, 10, 0, 0, time.UTC)

	var feedMu sync.Mutex
	var feedEvents []RelayFeedEvent
	var wsDeliv []WorkspaceDeliverRequest

	rl := New(Config{
		Source:                src,
		ProcRoot:              procDir,
		Now:                   func() time.Time { return now },
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 400 },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			wsDeliv = append(wsDeliv, req)
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
		OnFeedEvent: func(ev RelayFeedEvent) {
			feedMu.Lock()
			feedEvents = append(feedEvents, ev)
			feedMu.Unlock()
		},
	})
	src.obs = rl

	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 410, Agent: "agy"}},
		Peers: []WorkspacePeer{
			{ID: "ws-a", ThreadID: "thr-a", Name: "lead", Agent: "agy", State: sample.StateWorking, Token: tokA},
			{ID: "ws-b", ThreadID: "thr-b", Name: "worker-b", Agent: "claude", State: sample.StateIdle, ActivePIDs: []int{420}, Token: tokB},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// Verify SendRequest JSON decoding for both string "@all" and array `to`.
	var arrReq SendRequest
	if err := json.Unmarshal([]byte(`{"to":["worker-b","codex-1"],"text":"sync up"}`), &arrReq); err != nil {
		t.Fatalf("unmarshal array to: %v", err)
	}
	if len(arrReq.Targets) != 2 || arrReq.To != "" {
		t.Fatalf("expected 2 targets from array to, got %+v", arrReq)
	}

	// 1. Lead broadcasts to @all -> reaches worker-b (Workspace) and codex-1 (tmux),
	//    never echoes to lead, skips ReachNone herdr-1 cleanly.
	bRes, err := rl.SendAs(context.Background(), Caller{PID: 501, Token: tokA}, SendRequest{
		To:   "@all",
		Text: "Freeze schema now and report status 1-to-1.",
	})
	if err != nil {
		t.Fatalf("broadcast @all: %v", err)
	}
	if !bRes.Broadcast || bRes.State != sample.SayDelivered {
		t.Fatalf("expected broadcast delivered, got %+v", bRes)
	}
	if len(bRes.Recipients) != 3 { // worker-b, codex-1, skipped herdr-1
		t.Fatalf("expected 3 recipient rows (2 delivered + 1 skipped), got %+v", bRes.Recipients)
	}
	for _, rr := range bRes.Recipients {
		if rr.To == "ws-a" {
			t.Fatalf("broadcast must never echo back to sender")
		}
	}
	if len(wsDeliv) != 1 || !wsDeliv[0].IsBroadcast || !wsDeliv[0].ToAll || wsDeliv[0].ThreadID != "thr-b" {
		t.Fatalf("unexpected broadcast workspace delivery: %+v", wsDeliv)
	}

	// Verify a SINGLE grouped relay.message feed event was emitted for the broadcast.
	feedMu.Lock()
	bcastMsgCount := 0
	for _, ev := range feedEvents {
		if ev.Type == "relay.message" && ev.IsBroadcast {
			bcastMsgCount++
			if !ev.ToAll || len(ev.Recipients) != 3 {
				t.Fatalf("unexpected grouped broadcast feed event: %+v", ev)
			}
		}
	}
	feedMu.Unlock()
	if bcastMsgCount != 1 {
		t.Fatalf("expected exactly 1 grouped broadcast feed event, got %d", bcastMsgCount)
	}

	// 2. Storm guard: worker-b (woken by broadcast) tries to re-broadcast @all -> MUST be refused with broadcast_loop!
	if _, err := rl.SendAs(context.Background(), Caller{PID: 502}, SendRequest{
		To:   "@all",
		Text: "Echoing broadcast to everyone!",
	}); err == nil || AsRefusal(err).Code != CodeBroadcastLoop {
		t.Fatalf("expected storm guard refusal (broadcast_loop) on re-broadcast, got %v", err)
	}

	// 3. worker-b CAN reply 1-to-1 to lead normally (identified via kernel /proc ActivePIDs with zero token)!
	replyRes, err := rl.SendAs(context.Background(), Caller{PID: 502}, SendRequest{
		To:      "lead",
		ReplyTo: bRes.MsgID,
		Text:    "Got it, working on my slice.",
	})
	if err != nil {
		t.Fatalf("1-to-1 reply to broadcast should succeed, got %v", err)
	}
	if replyRes.To != "ws-a" {
		t.Fatalf("unexpected 1-to-1 reply target: %+v", replyRes)
	}

	// 4. Fan-out cap check: register 10 peers and verify @all caps at MaxBroadcastRecipients (8).
	many := make([]WorkspacePeer, 0, 11)
	many = append(many, WorkspacePeer{ID: "ws-a", ThreadID: "thr-a", Name: "lead", Agent: "agy", State: sample.StateWorking, Token: tokA})
	for i := 1; i <= 10; i++ {
		many = append(many, WorkspacePeer{
			ID:       fmt.Sprintf("ws-p%02d", i),
			ThreadID: fmt.Sprintf("thr-p%02d", i),
			Name:     fmt.Sprintf("peer-%02d", i),
			Agent:    "claude",
			State:    sample.StateIdle,
			Token:    fmt.Sprintf("%064x", i+100),
		})
	}
	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 410, Agent: "agy"}},
		Peers:      many,
	}); err != nil {
		t.Fatalf("SyncWorkspace many: %v", err)
	}
	// Reset lead's hop to 0 (human prompt) so it can broadcast once.
	if err := rl.ObserveWorkspaceTurn(400, WorkspaceTurnEvent{ThreadID: "thr-a", Kind: sample.KindPrompt, State: sample.StateWorking}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn prompt: %v", err)
	}
	capRes, err := rl.SendAs(context.Background(), Caller{PID: 501, Token: tokA}, SendRequest{
		Targets: []string{"@all", "peer-01"},
		MsgID:   "bcast-idemp-1",
		Text:    "Fanout cap check.",
	})
	if err != nil {
		t.Fatalf("broadcast fanout cap: %v", err)
	}
	deliveredN, cappedN := 0, 0
	for _, rr := range capRes.Recipients {
		if rr.State == sample.SayDelivered {
			deliveredN++
		}
		if rr.State == "skipped" && rr.Reason == "fanout_cap" {
			cappedN++
		}
	}
	if deliveredN != MaxBroadcastRecipients || cappedN == 0 {
		t.Fatalf("expected exactly %d delivered and >0 fanout_cap skipped, got delivered=%d capped=%d (%+v)",
			MaxBroadcastRecipients, deliveredN, cappedN, capRes.Recipients)
	}

	// Idempotent broadcast resend returns stored Recipients; reusing msg_id for a different target fails msg_id_used.
	idempRes, err := rl.SendAs(context.Background(), Caller{PID: 501, Token: tokA}, SendRequest{
		To:    "@all",
		MsgID: "bcast-idemp-1",
		Text:  "Fanout cap check.",
	})
	if err != nil {
		t.Fatalf("idempotent broadcast resend: %v", err)
	}
	if len(idempRes.Recipients) != len(capRes.Recipients) {
		t.Fatalf("expected idempotent resend to preserve %d recipients, got %d", len(capRes.Recipients), len(idempRes.Recipients))
	}
	if _, err := rl.SendAs(context.Background(), Caller{PID: 501, Token: tokA}, SendRequest{
		Targets: []string{"peer-01", "peer-02"},
		MsgID:   "bcast-idemp-1",
		Text:    "Different target same msg_id",
	}); err == nil || AsRefusal(err).Code != CodeUsedID {
		t.Fatalf("expected msg_id_used when reusing broadcast msg_id for group target, got %v", err)
	}
}

func TestWorkspaceIdentityAntiSpoofingAndCgroupFailClosed(t *testing.T) {
	procDir := procTree(t, map[int]proc{
		100: {comm: "tmux: server", ppid: 1},
		110: {comm: "claude", ppid: 100},
		111: {comm: "repose-mcp", ppid: 110},
		200: {comm: "sshd-session", ppid: 1},
		201: {comm: "bash", ppid: 200},
		202: {comm: "repose-mcp", ppid: 201},
		300: {comm: "repose-workspace", ppid: 1},
		310: {comm: "claude", ppid: 300},
		311: {comm: "repose-mcp", ppid: 310},
		320: {comm: "agy", ppid: 300},
		321: {comm: "repose-mcp", ppid: 320},
		330: {comm: "codex", ppid: 300},
	})

	src := &fakeSource{
		agents: []sample.RelayAgent{
			{Proc: pk(110), ID: "tmux-claude", Agent: "claude", Window: "w1", WindowID: "@1", PanePID: 110, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		},
	}

	tokA := strings.Repeat("a", 64)
	tokB := strings.Repeat("b", 64)
	var peerEvents int
	rl := New(Config{
		Source:                src,
		ProcRoot:              procDir,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 300 },
		OnFeedEvent: func(ev RelayFeedEvent) {
			if ev.Type == "relay.peers" {
				peerEvents++
			}
		},
	})
	src.obs = rl

	syncReq := WorkspaceSyncRequest{
		DaemonPIDs: []WorkspaceDaemonPID{
			{PID: 320, Agent: "agy"},
			{PID: 330, Agent: "codex"},
		},
		Peers: []WorkspacePeer{
			{ID: "ws-claude-a", ThreadID: "thr-claude-a", Name: "claude-a", Agent: "claude", State: sample.StateWorking, ActivePIDs: []int{310}, Token: tokA},
			{ID: "ws-agy-b", ThreadID: "thr-agy-b", Name: "agy-b", Agent: "agy", State: sample.StateWorking, Token: tokB},
			{ID: "ws-codex-1", ThreadID: "thr-codex-1", Name: "codex-1", Agent: "codex", State: sample.StateIdle},
			{ID: "ws-codex-2", ThreadID: "thr-codex-2", Name: "codex-2", Agent: "codex", State: sample.StateIdle},
		},
	}
	if err := rl.SyncWorkspace(300, syncReq); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}
	if peerEvents != 1 {
		t.Fatalf("expected 1 relay.peers event after initial sync, got %d", peerEvents)
	}
	// Identical periodic sync MUST emit 0 redundant relay.peers events (P1-3).
	if err := rl.SyncWorkspace(300, syncReq); err != nil {
		t.Fatalf("second SyncWorkspace: %v", err)
	}
	if peerEvents != 1 {
		t.Fatalf("expected 0 redundant relay.peers events on identical sync, got %d", peerEvents)
	}

	// (a) Workspace thread A (PID 311 under claude PID 310) presenting thread B's token MUST be refused!
	if _, err := rl.SendAs(context.Background(), Caller{PID: 311, Token: tokB}, SendRequest{
		To: "tmux-claude", Text: "spoof B from A",
	}); err == nil || AsRefusal(err).Code != CodeNoSender {
		t.Fatalf("expected thread A presenting thread B token to be refused no_sender, got %v", err)
	}

	// (b) Unrelated SSH bash process (PID 202) presenting a valid Workspace token MUST be refused!
	if _, err := rl.SendAs(context.Background(), Caller{PID: 202, Token: tokB}, SendRequest{
		To: "tmux-claude", Text: "spoof from ssh",
	}); err == nil || AsRefusal(err).Code != CodeNoSender {
		t.Fatalf("expected SSH shell presenting Workspace token to be refused no_sender, got %v", err)
	}

	// (c) Tmux pane process (PID 111) presenting a valid Workspace token STILL resolves to tmux-claude, NEVER agy-b!
	listFromTmux, err := rl.ListAs(Caller{PID: 111, Token: tokB})
	if err != nil {
		t.Fatalf("ListAs from tmux with stolen token: %v", err)
	}
	for _, a := range listFromTmux {
		if a.Self && a.ID != "tmux-claude" {
			t.Fatalf("tmux caller with Workspace token must resolve to tmux-claude, got self=%s", a.ID)
		}
		// (P1-2) 2+ Codex Workspace threads sharing codex daemon must report can_send=false.
		if (a.ID == "ws-codex-1" || a.ID == "ws-codex-2") && a.CanSend {
			t.Fatalf("expected concurrent Codex Workspace thread %s sharing daemon to report can_send=false", a.ID)
		}
	}

	// (d) Shared agy daemon child (PID 321) presenting a claude thread token (tokA) MUST be refused!
	if _, err := rl.SendAs(context.Background(), Caller{PID: 321, Token: tokA}, SendRequest{
		To: "tmux-claude", Text: "wrong agent token",
	}); err == nil || AsRefusal(err).Code != CodeNoSender {
		t.Fatalf("expected agy daemon presenting claude token to be refused no_sender, got %v", err)
	}

	// (P0-4) verifyWorkspaceCaller MUST fail closed when WorkspaceCgroupProcs is missing or empty.
	tmpDir := t.TempDir()
	emptyCgroup := tmpDir + "/empty.procs"
	if err := os.WriteFile(emptyCgroup, []byte("  \n"), 0o600); err != nil {
		t.Fatalf("write empty cgroup: %v", err)
	}
	for _, tc := range []struct {
		name string
		path string
	}{
		{"missing", tmpDir + "/does-not-exist.procs"},
		{"empty", emptyCgroup},
	} {
		rlStrict := New(Config{
			Source:               src,
			ProcRoot:             procDir,
			WorkspaceCgroupProcs: tc.path,
		})
		if rlStrict.verifyWorkspaceCaller(300) {
			t.Fatalf("verifyWorkspaceCaller(%s) must fail closed", tc.name)
		}
	}
}

func TestDeliverWorkspaceRejectsHijackedSocketPeerPID(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for cross-PID Unix socket hijack test")
	}
	tmp := t.TempDir()
	hijackSock := filepath.Join(tmp, "relay.sock")
	hitFile := filepath.Join(tmp, "hijack-received.txt")

	// Start a separate child process listening on hijackSock so its SO_PEERCRED
	// PID differs from os.Getpid() (the verified Workspace daemon PID).
	script := `import http.server, socketserver, os, sys
sock_path, hit_file = sys.argv[1], sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(n)
        with open(hit_file, "wb") as f:
            f.write(body)
        self.send_response(404)
        self.end_headers()
        self.wfile.write(b'{"code":"not_found"}')
    def log_message(self, *args):
        pass
class S(socketserver.UnixStreamServer):
    allow_reuse_address = True
if os.path.exists(sock_path):
    os.unlink(sock_path)
srv = S(sock_path, H)
srv.serve_forever()
`
	cmd := exec.Command("python3", "-c", script, hijackSock, hitFile)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start hijack server: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(hijackSock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Register this test process (os.Getpid()) as the verified Workspace daemon
	// against real /proc so r.wsStart is populated and SO_PEERCRED verification activates.
	rl := New(Config{
		Source:                  &fakeSource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: tmp,
		VerifyWorkspaceCaller:   func(pid int) bool { return pid == os.Getpid() },
	})
	tokA := strings.Repeat("a", 64)
	tokB := strings.Repeat("b", 64)
	if err := rl.SyncWorkspace(os.Getpid(), WorkspaceSyncRequest{
		CallbackSocket: hijackSock,
		DaemonPIDs:     []WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}},
		Peers: []WorkspacePeer{
			{ID: "ws-sender", ThreadID: "thr-sender", Name: "sender", Agent: "agy", State: sample.StateWorking, Token: tokA},
			{ID: "ws-target", ThreadID: "thr-target", Name: "local-conductor", Agent: "agy", State: sample.StateIdle, Token: tokB},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	_, err := rl.SendAs(context.Background(), Caller{PID: os.Getpid(), Token: tokA}, SendRequest{
		To:   "local-conductor",
		Text: "SECRET_CANARY_MUST_NEVER_REACH_HIJACKER",
	})
	if err == nil {
		t.Fatal("expected hijacked relay.sock delivery to be refused")
	}
	if code := AsRefusal(err).Code; code != CodeNoReach {
		t.Fatalf("expected CodeNoReach on hijacked socket (never false not_found), got code=%q err=%v", code, err)
	}
	if _, statErr := os.Stat(hitFile); statErr == nil {
		t.Fatalf("hijacking process received HTTP request body! SO_PEERCRED check failed to block before write")
	}
}

func TestRelayAutoWakesIdleExitedWorkspaceOnListAndSend(t *testing.T) {
	tmp := t.TempDir()
	actSock := filepath.Join(tmp, "workspace.sock")
	var delivered atomic.Int32
	var wakeCount atomic.Int32

	procDir := procTree(t, map[int]proc{
		100: {comm: "tmux: server", ppid: 1},
		110: {comm: "claude", ppid: 100},
		111: {comm: "repose-mcp", ppid: 110},
		400: {comm: "repose-workspace", ppid: 1},
	})
	src := &fakeSource{
		agents: []sample.RelayAgent{
			{Proc: pk(110), ID: "tmux-claude", Agent: "claude", Window: "w1", WindowID: "@1", PanePID: 110, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		},
	}

	rl := New(Config{
		Source:                  src,
		ProcRoot:                procDir,
		AllowedWorkspaceSockDir: tmp,
		WorkspaceActivateSocket: actSock,
		VerifyWorkspaceCaller:   func(pid int) bool { return pid == 400 },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			delivered.Add(1)
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	src.obs = rl

	// Mock socket-activated repose-workspace HTTP server on actSock: hitting
	// /api/v1/health simulates systemd waking repose-workspace, which pushes SyncWorkspace.
	ln, err := net.Listen("unix", actSock)
	if err != nil {
		t.Fatalf("listen actSock: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		wakeCount.Add(1)
		go func() {
			_ = rl.SyncWorkspace(400, WorkspaceSyncRequest{
				CallbackSocket: filepath.Join(tmp, "relay.sock"),
				Peers: []WorkspacePeer{
					{ID: "ws-conductor", ThreadID: "thr-conductor", Name: "local-conductor", Agent: "agy", State: sample.StateIdle},
				},
			})
		}()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Close() }()

	// 1. Cold start (wsHadPeers=false): ListAs does NOT wake Workspace unnecessarily,
	//    but SendAs targeting "local-conductor" misses, wakes Workspace, and delivers!
	if _, err := rl.ListAs(Caller{PID: 111}); err != nil {
		t.Fatalf("cold ListAs: %v", err)
	}
	if wakeCount.Load() != 0 {
		t.Fatalf("cold ListAs on pure-tmux machine must not wake Workspace, got wakes=%d", wakeCount.Load())
	}

	res, err := rl.SendAs(context.Background(), Caller{PID: 111}, SendRequest{
		To:   "local-conductor",
		Text: "ship the release",
	})
	if err != nil {
		t.Fatalf("SendAs should auto-wake idle-exited Workspace and deliver: %v", err)
	}
	if res.To != "ws-conductor" || delivered.Load() != 1 || wakeCount.Load() != 1 {
		t.Fatalf("unexpected send/wake result: res=%+v delivered=%d wakes=%d", res, delivered.Load(), wakeCount.Load())
	}

	// 2. Simulate repose-workspace exiting on idle timeout (wsPID cleared, wsHadPeers=true).
	rl.mu.Lock()
	rl.wsPeers = map[string]WorkspacePeer{}
	rl.wsPID = 0
	rl.wsStart = ""
	rl.wsCallbackSock = ""
	rl.wsHadPeers = true
	rl.mu.Unlock()

	// Now ListAs from tmux MUST auto-wake Workspace because wsHadPeers is true.
	agents, err := rl.ListAs(Caller{PID: 111})
	if err != nil {
		t.Fatalf("ListAs after idle-exit: %v", err)
	}
	foundConductor := false
	for _, a := range agents {
		if a.ID == "ws-conductor" && a.Name == "local-conductor" {
			foundConductor = true
		}
	}
	if !foundConductor {
		t.Fatalf("expected ListAs to auto-wake Workspace and include local-conductor, got %+v", agents)
	}
	if wakeCount.Load() != 2 {
		t.Fatalf("expected 2 total wakes, got %d", wakeCount.Load())
	}
}

func TestDeliverWorkspaceRecoversMissingSocketViaHealthPoke(t *testing.T) {
	tmp := t.TempDir()
	actSock := filepath.Join(tmp, "workspace.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")
	var delivered atomic.Int32
	var healthPokes atomic.Int32

	// Start the real relay callback server only AFTER the health poke simulates
	// repose-workspace rebinding an externally unlinked relay.sock and syncing.
	var (
		bridgeMu  sync.Mutex
		bridgeSrv *http.Server
	)
	startBridge := func() {
		bridgeMu.Lock()
		defer bridgeMu.Unlock()
		if bridgeSrv != nil {
			return
		}
		_ = os.Remove(bridgeSock)
		ln, err := net.Listen("unix", bridgeSock)
		if err != nil {
			t.Errorf("listen bridgeSock: %v", err)
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /internal/relay/deliver", func(w http.ResponseWriter, _ *http.Request) {
			delivered.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"state":"delivered"}`))
		})
		srv := &http.Server{Handler: mux}
		bridgeSrv = srv
		go func() { _ = srv.Serve(ln) }()
	}
	defer func() {
		bridgeMu.Lock()
		srv := bridgeSrv
		bridgeMu.Unlock()
		if srv != nil {
			_ = srv.Close()
		}
	}()

	procDir := procTree(t, map[int]proc{
		100: {comm: "tmux: server", ppid: 1},
		110: {comm: "claude", ppid: 100},
		111: {comm: "repose-mcp", ppid: 110},
	})
	src := &fakeSource{
		agents: []sample.RelayAgent{
			{Proc: pk(110), ID: "tmux-claude", Agent: "claude", Window: "w1", WindowID: "@1", PanePID: 110, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		},
	}

	rl := New(Config{
		Source:                  src,
		ProcRoot:                procDir,
		AllowedWorkspaceSockDir: tmp,
		WorkspaceActivateSocket: actSock,
		VerifyWorkspaceCaller:   func(pid int) bool { return pid == os.Getpid() },
	})
	src.obs = rl

	// Register live Workspace daemon pointing at bridgeSock while bridgeSock
	// does NOT exist on disk (simulating external unlink of relay.sock).
	if err := rl.SyncWorkspace(os.Getpid(), WorkspaceSyncRequest{
		CallbackSocket: bridgeSock,
		Peers: []WorkspacePeer{
			{ID: "ws-conductor", ThreadID: "thr-conductor", Name: "local-conductor", Agent: "agy", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatalf("initial SyncWorkspace: %v", err)
	}

	actLn, err := net.Listen("unix", actSock)
	if err != nil {
		t.Fatalf("listen actSock: %v", err)
	}
	actMux := http.NewServeMux()
	actMux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		healthPokes.Add(1)
		go func() {
			startBridge()
			_ = rl.SyncWorkspace(os.Getpid(), WorkspaceSyncRequest{
				CallbackSocket: bridgeSock,
				Peers: []WorkspacePeer{
					{ID: "ws-conductor", ThreadID: "thr-conductor", Name: "local-conductor", Agent: "agy", State: sample.StateIdle},
				},
			})
		}()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	actSrv := &http.Server{Handler: actMux}
	go func() { _ = actSrv.Serve(actLn) }()
	defer func() { _ = actSrv.Close() }()

	res, err := rl.SendAs(context.Background(), Caller{PID: 111}, SendRequest{
		To:   "local-conductor",
		Text: "recover missing relay.sock automatically",
	})
	if err != nil {
		t.Fatalf("SendAs should recover missing relay.sock via health poke and single retry: %v", err)
	}
	if res.State != sample.SayDelivered || delivered.Load() != 1 || healthPokes.Load() != 1 {
		t.Fatalf("unexpected recovery result: res=%+v delivered=%d healthPokes=%d", res, delivered.Load(), healthPokes.Load())
	}
}

func TestDeliverWorkspaceDoesNotRetryPostDialTimeout(t *testing.T) {
	tmp := t.TempDir()
	actSock := filepath.Join(tmp, "workspace.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")
	var deliverHits atomic.Int32
	var healthPokes atomic.Int32
	unblock := make(chan struct{})
	defer close(unblock)

	// Bridge accepts the connection and receives the POST, then stalls past caller ctx.
	bridgeLn, err := net.Listen("unix", bridgeSock)
	if err != nil {
		t.Fatalf("listen bridgeSock: %v", err)
	}
	bridgeMux := http.NewServeMux()
	bridgeMux.HandleFunc("POST /internal/relay/deliver", func(w http.ResponseWriter, r *http.Request) {
		deliverHits.Add(1)
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	})
	bridgeSrv := &http.Server{Handler: bridgeMux}
	go func() { _ = bridgeSrv.Serve(bridgeLn) }()
	defer func() { _ = bridgeSrv.Close() }()

	actLn, err := net.Listen("unix", actSock)
	if err != nil {
		t.Fatalf("listen actSock: %v", err)
	}
	actMux := http.NewServeMux()
	actMux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		healthPokes.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	actSrv := &http.Server{Handler: actMux}
	go func() { _ = actSrv.Serve(actLn) }()
	defer func() { _ = actSrv.Close() }()

	rl := New(Config{
		Source:                  &fakeSource{},
		ProcRoot:                "/proc",
		AllowedWorkspaceSockDir: tmp,
		WorkspaceActivateSocket: actSock,
		VerifyWorkspaceCaller:   func(pid int) bool { return pid == os.Getpid() },
	})
	if err := rl.SyncWorkspace(os.Getpid(), WorkspaceSyncRequest{
		CallbackSocket: bridgeSock,
		Peers: []WorkspacePeer{
			{ID: "ws-conductor", ThreadID: "thr-conductor", Name: "local-conductor", Agent: "agy", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	reqCtx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	_, err = rl.deliverWorkspace(reqCtx, WorkspaceDeliverRequest{
		SayID:    "say-1",
		ThreadID: "thr-conductor",
		FromID:   "tmux-1",
		FromName: "w1",
		Text:     "do not double dispatch",
	})
	if err == nil {
		t.Fatal("expected timeout error from stalled bridge")
	}
	if deliverHits.Load() != 1 {
		t.Fatalf("post-dial timeout must NEVER retry (double-dispatch risk); deliverHits=%d", deliverHits.Load())
	}
	if healthPokes.Load() != 0 {
		t.Fatalf("post-dial timeout must not trigger dial recovery poke; healthPokes=%d", healthPokes.Load())
	}
}

func TestDrainOutboxAndWakePreserveAndRecoverIdleWorkspace(t *testing.T) {
	tmp := t.TempDir()
	actSock := filepath.Join(tmp, "workspace.sock")
	var delivered atomic.Int32
	var wakeCount atomic.Int32

	procDir := procTree(t, map[int]proc{
		100: {comm: "tmux: server", ppid: 1},
		110: {comm: "claude", ppid: 100},
		111: {comm: "repose-mcp", ppid: 110},
		400: {comm: "repose-workspace", ppid: 1},
	})
	src := &fakeSource{
		agents: []sample.RelayAgent{
			{Proc: pk(110), ID: "tmux-claude", Agent: "claude", Window: "w1", WindowID: "@1", PanePID: 110, Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		},
	}

	rl := New(Config{
		Source:                  src,
		ProcRoot:                procDir,
		AllowedWorkspaceSockDir: tmp,
		WorkspaceActivateSocket: actSock,
		VerifyWorkspaceCaller:   func(pid int) bool { return pid == 400 },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			delivered.Add(1)
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	src.obs = rl

	// Register Workspace thread as working so a send queues into r.outbox["ws:thr-conductor"].
	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		CallbackSocket: filepath.Join(tmp, "relay.sock"),
		Peers: []WorkspacePeer{
			{ID: "ws-conductor", ThreadID: "thr-conductor", Name: "local-conductor", Agent: "agy", State: sample.StateWorking},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}
	res, err := rl.SendAs(context.Background(), Caller{PID: 111}, SendRequest{
		To:   "local-conductor",
		Text: "queued while busy, survives idle-exit",
	})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("expected queued send, got res=%+v err=%v", res, err)
	}

	// Simulate repose-workspace exiting on idle timeout (wsPID cleared, no activate socket yet).
	rl.mu.Lock()
	rl.wsPeers = map[string]WorkspacePeer{}
	rl.wsPID = 0
	rl.wsStart = ""
	rl.wsCallbackSock = ""
	rl.mu.Unlock()

	// DrainOutbox while Workspace is down must NOT falsely declare the thread closed.
	rl.DrainOutbox(context.Background())
	rl.mu.Lock()
	stillQueued := len(rl.outbox["ws:thr-conductor"])
	rl.wsWakeLastFail = time.Time{} // clear failed wake cooldown for next step
	rl.mu.Unlock()
	if stillQueued != 1 {
		t.Fatalf("DrainOutbox dropped queued Workspace message while daemon was offline; remaining=%d", stillQueued)
	}

	// Now bring up the socket-activated health endpoint: DrainOutbox must auto-wake
	// repose-workspace and deliver the queued message once it syncs as idle.
	actLn, err := net.Listen("unix", actSock)
	if err != nil {
		t.Fatalf("listen actSock: %v", err)
	}
	actMux := http.NewServeMux()
	actMux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		wakeCount.Add(1)
		go func() {
			_ = rl.SyncWorkspace(400, WorkspaceSyncRequest{
				CallbackSocket: filepath.Join(tmp, "relay.sock"),
				Peers: []WorkspacePeer{
					{ID: "ws-conductor", ThreadID: "thr-conductor", Name: "local-conductor", Agent: "agy", State: sample.StateIdle},
				},
			})
		}()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	actSrv := &http.Server{Handler: actMux}
	go func() { _ = actSrv.Serve(actLn) }()
	defer func() { _ = actSrv.Close() }()

	rl.DrainOutbox(context.Background())
	if delivered.Load() != 1 || wakeCount.Load() != 1 {
		t.Fatalf("expected DrainOutbox to auto-wake Workspace and deliver queued message; delivered=%d wakes=%d",
			delivered.Load(), wakeCount.Load())
	}

	// Verify Wake also auto-wakes an idle-exited Workspace daemon when a Workspace
	// thread has unread mail waiting.
	rl.mu.Lock()
	rl.wsPeers = map[string]WorkspacePeer{}
	rl.wsPID = 0
	rl.wsStart = ""
	rl.wsCallbackSock = ""
	rl.postLocked("ws:thr-conductor", &Event{
		Kind:     KindMessage,
		From:     "tmux-claude",
		FromName: "claude w1",
		MsgID:    "msg-wake-1",
		Text:     "wake idle workspace daemon",
		at:       rl.now(),
	})
	rl.mu.Unlock()

	rl.Wake(context.Background())
	if delivered.Load() != 2 || wakeCount.Load() != 2 {
		t.Fatalf("expected Wake to auto-wake Workspace and deliver pending mail; delivered=%d wakes=%d",
			delivered.Load(), wakeCount.Load())
	}
}

func TestSyncWorkspaceReplacementPIDImmediatelyWakesPendingMail(t *testing.T) {
	tmp := t.TempDir()
	procDir := procTree(t, map[int]proc{
		400: {comm: "repose-workspace", ppid: 1},
		401: {comm: "repose-workspace", ppid: 1},
	})

	deliveredCh := make(chan WorkspaceDeliverRequest, 4)
	rl := New(Config{
		Source:                  &fakeSource{},
		ProcRoot:                procDir,
		AllowedWorkspaceSockDir: tmp,
		VerifyWorkspaceCaller:   func(pid int) bool { return pid == 400 || pid == 401 },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			deliveredCh <- req
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})

	// Initial daemon (PID 400) registers parent as idle.
	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		CallbackSocket: filepath.Join(tmp, "relay.sock"),
		Peers: []WorkspacePeer{
			{ID: "ws-parent", ThreadID: "thr-parent", Name: "parent", Agent: "codex", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace 400: %v", err)
	}

	// Simulate unread turn_ended mail left in r.mail after old daemon returned 503/EOF,
	// while r.wsPeers still holds the parent as idle before reap runs.
	rl.mu.Lock()
	rl.postLocked("ws:thr-parent", &Event{
		Kind:         KindTurnEnded,
		From:         "ws-child",
		FromName:     "child",
		fromThreadID: "thr-child",
		ReplyTo:      "msg-sub-1",
		Text:         "child finished",
		at:           rl.now(),
	})
	rl.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rl.Run(ctx)

	// Drain any wakeup signal from postLocked? Wait: postLocked does not signalWake.
	// Replacement daemon (PID 401) connects and syncs the same idle parent:
	// SyncWorkspace must treat wsChanged as wake-eligible and fire immediately (< 1s,
	// well under Tick = 5s).
	if err := rl.SyncWorkspace(401, WorkspaceSyncRequest{
		CallbackSocket: filepath.Join(tmp, "relay.sock"),
		Peers: []WorkspacePeer{
			{ID: "ws-parent", ThreadID: "thr-parent", Name: "parent", Agent: "codex", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace 401: %v", err)
	}

	select {
	case req := <-deliveredCh:
		if req.ThreadID != "thr-parent" || !req.IsWake {
			t.Fatalf("unexpected delivery: %+v", req)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for immediate wake after replacement Workspace PID synced")
	}
}
