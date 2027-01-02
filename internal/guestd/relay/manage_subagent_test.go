package relay

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

func TestManageSubagentRelayValidationAndPeerSync(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 1, 19, 30, 0, 0, time.UTC)

	var gotReq WorkspaceManageSubagentRequest
	nextResp := WorkspaceManageSubagentResponse{
		ThreadID:   "thr-child",
		Action:     "set_mode",
		AccessMode: "full",
		Status:     "working",
	}

	parentToken := strings.Repeat("a", 64)
	childToken := strings.Repeat("b", 64)

	r := New(Config{
		Now: func() time.Time { return now },
		Enabled: func() bool { return true },
		VerifyWorkspaceCaller:   func(int) bool { return true },
		AllowedWorkspaceSockDir: "/tmp",
		Source: &fakeSource{agents: []sample.RelayAgent{}},
		WorkspaceManageSubagent: func(_ context.Context, req WorkspaceManageSubagentRequest) (WorkspaceManageSubagentResponse, error) {
			gotReq = req
			return nextResp, nil
		},
	})

	pid := os.Getpid()
	if err := r.SyncWorkspace(100, WorkspaceSyncRequest{
		CallbackSocket: "/tmp/test-relay.sock",
		DaemonPIDs:     []WorkspaceDaemonPID{{PID: pid, Agent: "claude"}},
		Peers: []WorkspacePeer{
			{
				ID:         "ws-parent-1",
				ThreadID:   "thr-parent",
				Name:       "parent",
				Title:      "Parent",
				Agent:      "claude",
				AccessMode: "full",
				State:      sample.StateWorking,
				ActivePIDs: []int{pid},
				Token:      parentToken,
			},
			{
				ID:             "ws-child-1",
				ThreadID:       "thr-child",
				ParentThreadID: "thr-parent",
				IsSubagent:     true,
				Role:           "researcher",
				Name:           "delta",
				Title:          "Delta",
				Agent:          "claude",
				AccessMode:     "plan",
				State:          sample.StateWorking,
				SpawnedBy:      "thr-parent",
				ActivePIDs:     []int{pid},
				Token:          childToken,
			},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	caller := Caller{PID: pid, Token: parentToken}

	// 1. set_mode updates wsPeers immediately with zero debounce lag.
	res, err := r.ManageSubagentAs(ctx, caller, ManageSubagentRequest{
		Target:     "delta",
		Action:     "set_mode",
		AccessMode: "full",
	})
	if err != nil {
		t.Fatalf("ManageSubagentAs set_mode: %v", err)
	}
	if gotReq.FromThreadID != "thr-parent" || gotReq.TargetThreadID != "thr-child" || gotReq.Action != "set_mode" || gotReq.AccessMode != "full" {
		t.Fatalf("unexpected workspace manage req: %+v", gotReq)
	}
	if res.ThreadID != "thr-child" || res.AccessMode != "full" || res.Name != "delta" {
		t.Fatalf("unexpected result: %+v", res)
	}
	r.mu.Lock()
	gotMode := r.wsPeers["thr-child"].AccessMode
	r.mu.Unlock()
	if gotMode != "full" {
		t.Fatalf("wsPeers AccessMode = %q, want full immediately after set_mode", gotMode)
	}

	// 2. Invalid action or invalid access_mode is rejected before calling workspace.
	if _, err := r.ManageSubagentAs(ctx, caller, ManageSubagentRequest{Target: "delta", Action: "nuke"}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("invalid action: got %v", err)
	}
	if _, err := r.ManageSubagentAs(ctx, caller, ManageSubagentRequest{Target: "delta", Action: "set_mode", AccessMode: "root"}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("invalid access_mode: got %v", err)
	}
	if _, err := r.ManageSubagentAs(ctx, caller, ManageSubagentRequest{Target: "delta", Action: "approve", Scope: "forever"}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("invalid scope: got %v", err)
	}

	// 3. clear removes the settled subagent from wsPeers immediately.
	nextResp = WorkspaceManageSubagentResponse{
		ThreadID: "thr-child",
		Action:   "clear",
		Status:   "settled",
		Settled:  true,
	}
	clearRes, err := r.ManageSubagentAs(ctx, caller, ManageSubagentRequest{
		Target: "delta",
		Action: "clear",
	})
	if err != nil {
		t.Fatalf("ManageSubagentAs clear: %v", err)
	}
	if !clearRes.Settled {
		t.Fatalf("expected Settled=true, got %+v", clearRes)
	}
	r.mu.Lock()
	_, stillPresent := r.wsPeers["thr-child"]
	r.mu.Unlock()
	if stillPresent {
		t.Fatal("expected settled subagent removed from wsPeers immediately")
	}
}

func TestObserveWorkspaceTurnNotifyThreadIDWakesApproverEvenAfterTurn1SubCleared(t *testing.T) {
	now := time.Date(2027, 1, 1, 19, 35, 0, 0, time.UTC)
	parentToken := strings.Repeat("c", 64)
	childToken := strings.Repeat("d", 64)

	r := New(Config{
		Now:                   func() time.Time { return now },
		Enabled:               func() bool { return true },
		VerifyWorkspaceCaller:   func(int) bool { return true },
		AllowedWorkspaceSockDir: "/tmp",
		Source:                &fakeSource{agents: []sample.RelayAgent{}},
	})
	pid := os.Getpid()
	if err := r.SyncWorkspace(100, WorkspaceSyncRequest{
		CallbackSocket: "/tmp/test-relay.sock",
		DaemonPIDs:     []WorkspaceDaemonPID{{PID: pid, Agent: "claude"}},
		Peers: []WorkspacePeer{
			{ID: "ws-parent-2", ThreadID: "thr-parent", Name: "parent", Agent: "claude", AccessMode: "full", State: sample.StateIdle, ActivePIDs: []int{pid}, Token: parentToken},
			{ID: "ws-child-2", ThreadID: "thr-child", ParentThreadID: "thr-parent", IsSubagent: true, Name: "worker", Agent: "claude", AccessMode: "supervised", State: sample.StateWorking, ActivePIDs: []int{pid}, Token: childToken},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// No entry in r.subs["ws:thr-child"] (simulating Turn 2 after Turn 1 completed).
	err := r.ObserveWorkspaceTurn(100, WorkspaceTurnEvent{
		ThreadID:       "thr-child",
		Kind:           sample.KindNeedsInput,
		State:          sample.StateNeedsInput,
		Summary:        "waiting for your tool approval (apr-tool-1) for Bash: go test ./...",
		NotifyThreadID: "thr-parent",
	})
	if err != nil {
		t.Fatalf("ObserveWorkspaceTurn: %v", err)
	}

	ev, err := r.WaitAs(context.Background(), Caller{PID: pid, Token: parentToken}, WaitRequest{Block: boolPtr(false)})
	if err != nil {
		t.Fatalf("WaitAs parent: %v", err)
	}
	if ev.Kind != KindNeedsInput || !strings.Contains(ev.Summary, "apr-tool-1") {
		t.Fatalf("expected needs_input wake with approval summary, got %+v", ev)
	}
}

func boolPtr(b bool) *bool { return &b }

// Adversarial P0 #1 regression: a tokenless shared daemon (such as codex
// app-server) must NEVER be allowed to call manage_subagent via single-working-
// thread heuristic attribution, preventing a paused/plan child from spoofing its
// working full-mode parent.
func TestManageSubagentRefusesTokenlessSharedDaemonAttribution(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 1, 19, 45, 0, 0, time.UTC)
	pid := os.Getpid()

	called := false
	r := New(Config{
		Now:                     func() time.Time { return now },
		Enabled:                 func() bool { return true },
		VerifyWorkspaceCaller:   func(int) bool { return true },
		AllowedWorkspaceSockDir: "/tmp",
		Source:                  &fakeSource{agents: []sample.RelayAgent{}},
		WorkspaceManageSubagent: func(_ context.Context, _ WorkspaceManageSubagentRequest) (WorkspaceManageSubagentResponse, error) {
			called = true
			return WorkspaceManageSubagentResponse{}, nil
		},
	})
	if err := r.SyncWorkspace(100, WorkspaceSyncRequest{
		CallbackSocket: "/tmp/test-relay.sock",
		DaemonPIDs:     []WorkspaceDaemonPID{{PID: pid, Agent: "codex"}},
		Peers: []WorkspacePeer{
			{ID: "ws-p", ThreadID: "thr-parent", Name: "parent", Agent: "codex", AccessMode: "full", State: sample.StateWorking},
			{ID: "ws-c", ThreadID: "thr-child", ParentThreadID: "thr-parent", IsSubagent: true, Name: "child", Agent: "codex", AccessMode: "plan", State: sample.StateNeedsInput},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// Caller comes from shared codex app-server PID with NO per-thread token!
	_, err := r.ManageSubagentAs(ctx, Caller{PID: pid, Token: ""}, ManageSubagentRequest{
		Target:     "thr-child",
		Action:     "set_mode",
		AccessMode: "full",
	})
	if AsRefusal(err).Code != CodeForbidden {
		t.Fatalf("tokenless shared daemon manage_subagent: want forbidden, got %v", err)
	}
	if called {
		t.Fatal("workspace manage_subagent must not be called when strong auth fails")
	}
}
