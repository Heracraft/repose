package relay

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

func TestAgentsListRecencyNoTmuxPriorityAndScopes(t *testing.T) {
	now := time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)
	src := &fakeSource{
		agents: []sample.RelayAgent{
			// An idle tmux peer with no newer activity must NOT outrank working
			// or newer Workspace threads (I-2632).
			{
				Proc: "300:1", ID: "tmux-idle", Agent: "claude", Window: "aaa-tmux",
				Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped,
			},
		},
	}
	rl := New(Config{
		Source:                src,
		ProcRoot:              procTree(t, map[int]proc{700: {ppid: 1, comm: "agy"}}),
		Now:                   func() time.Time { return now },
		VerifyWorkspaceCaller: func(int) bool { return true },
		WorkspaceDeliver: func(_ context.Context, _ WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})

	tokSelf := strings.Repeat("1", 40)
	if err := rl.SyncWorkspace(77, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-self", ThreadID: "thr-self", Name: "zebra-self", Agent: "agy", State: sample.StateWorking, ActivePIDs: []int{700}, Token: tokSelf, UpdatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339)},
			{ID: "ws-work", ThreadID: "thr-work", Name: "zzz-working", Agent: "claude", State: sample.StateWorking, UpdatedAt: now.Add(-2 * time.Minute).Format(time.RFC3339)},
			{ID: "ws-spawn", ThreadID: "thr-spawn", Name: "my-worker", Agent: "claude", State: sample.StateIdle, SpawnedBy: "ws-self", UpdatedAt: now.Add(-48 * time.Hour).Format(time.RFC3339)},
			{ID: "ws-recent", ThreadID: "thr-recent", Name: "recent-chat", Agent: "agy", State: sample.StateIdle, UpdatedAt: now.Add(-30 * time.Minute).Format(time.RFC3339)},
			{ID: "ws-old", ThreadID: "thr-old", Name: "aaa-ancient-mac-mini", Title: "Buy Mac mini", Agent: "claude", State: sample.StateIdle, UpdatedAt: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	caller := Caller{PID: 700, Token: tokSelf}

	// Default scope ("active"): self -> working -> spawned by self -> recent idle -> tmux idle; omits >24h idle.
	res, err := rl.ListFiltered(caller, ListRequest{})
	if err != nil {
		t.Fatalf("ListFiltered default: %v", err)
	}
	if res.Total != 6 || res.Omitted != 1 {
		t.Fatalf("expected total=6 omitted=1, got total=%d omitted=%d", res.Total, res.Omitted)
	}
	if len(res.Agents) != 5 {
		t.Fatalf("expected 5 active agents, got %d: %+v", len(res.Agents), res.Agents)
	}
	if res.Agents[0].ID != "ws-self" || res.Agents[1].ID != "ws-work" || res.Agents[2].ID != "ws-spawn" || res.Agents[3].ID != "ws-recent" || res.Agents[4].ID != "tmux-idle" {
		t.Fatalf("unexpected priority ordering (no tmux priority): %v, %v, %v, %v, %v",
			res.Agents[0].ID, res.Agents[1].ID, res.Agents[2].ID, res.Agents[3].ID, res.Agents[4].ID)
	}
	if res.Hint == "" {
		t.Fatalf("expected non-empty hint when older idle threads are omitted")
	}

	// Query finds the omitted ancient thread across all open peers.
	qRes, err := rl.ListFiltered(caller, ListRequest{Query: "mac mini"})
	if err != nil {
		t.Fatalf("ListFiltered query: %v", err)
	}
	if len(qRes.Agents) != 1 || qRes.Agents[0].ID != "ws-old" {
		t.Fatalf("expected query to find ws-old, got %+v", qRes.Agents)
	}

	// scope=spawned returns only self + caller's spawned threads.
	spRes, err := rl.ListFiltered(caller, ListRequest{Scope: "spawned"})
	if err != nil {
		t.Fatalf("ListFiltered spawned: %v", err)
	}
	if len(spRes.Agents) != 2 || spRes.Agents[0].ID != "ws-self" || spRes.Agents[1].ID != "ws-spawn" {
		t.Fatalf("unexpected spawned scope: %+v", spRes.Agents)
	}

	// scope=working returns only self + working/needs_input.
	wRes, err := rl.ListFiltered(caller, ListRequest{Scope: "working"})
	if err != nil {
		t.Fatalf("ListFiltered working: %v", err)
	}
	if len(wRes.Agents) != 2 || wRes.Agents[0].ID != "ws-self" || wRes.Agents[1].ID != "ws-work" {
		t.Fatalf("unexpected working scope: %+v", wRes.Agents)
	}

	// Direct agent_send still reaches the omitted ancient thread by name and wakes it.
	if _, err := rl.SendAs(context.Background(), caller, SendRequest{To: "aaa-ancient-mac-mini", Text: "wake up"}); err != nil {
		t.Fatalf("expected agent_send to reach omitted idle thread directly, got %v", err)
	}
	wResAfter, err := rl.ListFiltered(caller, ListRequest{Scope: "working"})
	if err != nil || len(wResAfter.Agents) != 3 {
		t.Fatalf("expected woken ws-old in working scope, got %+v err=%v", wResAfter.Agents, err)
	}

	// scope=all returns all 6 peers.
	allRes, err := rl.ListFiltered(caller, ListRequest{Scope: "all"})
	if err != nil {
		t.Fatalf("ListFiltered all: %v", err)
	}
	if len(allRes.Agents) != 6 || allRes.Omitted != 0 {
		t.Fatalf("expected all 6 peers with omitted=0, got len=%d omitted=%d", len(allRes.Agents), allRes.Omitted)
	}

	// Unknown scope fails with invalid_argument.
	if _, err := rl.ListFiltered(caller, ListRequest{Scope: "bogus"}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("expected invalid_argument for bogus scope, got %v", err)
	}
}

func TestBroadcastAllSkipsStaleIdleWorkspaceThreads(t *testing.T) {
	now := time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)
	var delivered []string
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              procTree(t, map[int]proc{800: {ppid: 1, comm: "agy"}}),
		Now:                   func() time.Time { return now },
		VerifyWorkspaceCaller: func(int) bool { return true },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			delivered = append(delivered, req.ThreadID)
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	tokLead := strings.Repeat("c", 40)
	if err := rl.SyncWorkspace(88, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-lead", ThreadID: "thr-lead", Name: "lead", Agent: "agy", State: sample.StateWorking, ActivePIDs: []int{800}, Token: tokLead, UpdatedAt: now.Format(time.RFC3339)},
			{ID: "ws-stale", ThreadID: "thr-stale", Name: "aaa-stale", Agent: "claude", State: sample.StateIdle, UpdatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
			{ID: "ws-fresh", ThreadID: "thr-fresh", Name: "zzz-fresh", Agent: "claude", State: sample.StateIdle, UpdatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	res, err := rl.SendAs(context.Background(), Caller{PID: 800, Token: tokLead}, SendRequest{To: "@all", Text: "status check"})
	if err != nil {
		t.Fatalf("broadcast @all: %v", err)
	}
	if len(delivered) != 1 || delivered[0] != "thr-fresh" {
		t.Fatalf("expected @all to deliver only to thr-fresh and skip stale idle thread, delivered=%v", delivered)
	}
	foundStaleSkip := false
	for _, r := range res.Recipients {
		if r.To == "ws-stale" && r.State == "skipped" && r.Reason == "idle_stale" {
			foundStaleSkip = true
		}
	}
	if !foundStaleSkip {
		t.Fatalf("expected ws-stale to be reported skipped with reason=idle_stale, got %+v", res.Recipients)
	}
}

func TestBroadcastAllowsAfterOneToOneAndEnforcesHourlyCapAndSpawnTaint(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)}
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              procTree(t, map[int]proc{810: {ppid: 1, comm: "agy"}, 811: {ppid: 810, comm: "repose-hook"}}),
		Now:                   c.now,
		VerifyWorkspaceCaller: func(int) bool { return true },
		WorkspaceSpawn: func(_ context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
			return WorkspaceSpawnResponse{
				Peer: WorkspacePeer{
					ID:             "ws-tainted-child",
					ThreadID:       "thr-tainted-child",
					ParentThreadID: req.FromThreadID,
					IsSubagent:     true,
					Name:           "tainted-child",
					Agent:          "agy",
					AccessMode:     "full",
					State:          sample.StateIdle,
					SpawnedBy:      req.FromThreadID,
					Token:          strings.Repeat("f", 64),
				},
			}, nil
		},
		WorkspaceDeliver: func(_ context.Context, _ WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	tokLead := strings.Repeat("a", 64)
	tokW1 := strings.Repeat("b", 64)
	tokW2 := strings.Repeat("c", 64)
	if err := rl.SyncWorkspace(88, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-lead", ThreadID: "thr-lead", Name: "lead", Agent: "agy", AccessMode: "full", State: sample.StateIdle, Token: tokLead, UpdatedAt: c.now().Format(time.RFC3339)},
			{ID: "ws-w1", ThreadID: "thr-w1", Name: "w1", Agent: "agy", AccessMode: "full", State: sample.StateIdle, Token: tokW1, UpdatedAt: c.now().Format(time.RFC3339)},
			{ID: "ws-w2", ThreadID: "thr-w2", Name: "w2", Agent: "agy", AccessMode: "full", State: sample.StateIdle, Token: tokW2, UpdatedAt: c.now().Format(time.RFC3339)},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 810, Agent: "agy"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Receiving a 1-to-1 message does not block the recipient from broadcasting (I-2758).
	if _, err := rl.SendAs(context.Background(), Caller{PID: 811, Token: tokW1}, SendRequest{To: "ws-lead", Text: "1-to-1 update"}); err != nil {
		t.Fatalf("1-to-1 to lead: %v", err)
	}
	if _, err := rl.SendAs(context.Background(), Caller{PID: 811, Token: tokLead}, SendRequest{To: "@all", Text: "broadcast 1"}); err != nil {
		t.Fatalf("broadcast after 1-to-1 should succeed, got %v", err)
	}

	// 2. A peer woken by a broadcast cannot re-broadcast, and a child it spawns inherits broadcast taint.
	if _, err := rl.SendAs(context.Background(), Caller{PID: 811, Token: tokW1}, SendRequest{To: "@all", Text: "rebroadcast"}); AsRefusal(err).Code != CodeBroadcastLoop {
		t.Fatalf("expected %s on rebroadcast, got %v", CodeBroadcastLoop, err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 811, Token: tokW1}, SpawnRequest{Title: "child", Prompt: "help"}); err != nil {
		t.Fatalf("spawn from broadcast turn: %v", err)
	}
	if _, err := rl.SendAs(context.Background(), Caller{PID: 811, Token: strings.Repeat("f", 64)}, SendRequest{To: "@all", Text: "tainted child rebroadcast"}); AsRefusal(err).Code != CodeBroadcastLoop {
		t.Fatalf("expected %s on child spawned during broadcast turn, got %v", CodeBroadcastLoop, err)
	}

	// 3. Machine-wide BroadcastPerHour (12) stops repeated broadcasts with CodeRate and RetryAfterS > 0.
	// 1 broadcast already sent above; send the remaining BroadcastPerHour-1 spaced so PairBurst does not fire first.
	for i := 1; i < BroadcastPerHour; i++ {
		c.add(4 * time.Minute)
		if err := rl.ObserveWorkspaceTurn(88, WorkspaceTurnEvent{ThreadID: "thr-w1", Kind: sample.KindCompleted}); err != nil {
			t.Fatal(err)
		}
		if err := rl.ObserveWorkspaceTurn(88, WorkspaceTurnEvent{ThreadID: "thr-w2", Kind: sample.KindCompleted}); err != nil {
			t.Fatal(err)
		}
		if _, err := rl.SendAs(context.Background(), Caller{PID: 811, Token: tokLead}, SendRequest{Targets: []string{"ws-w1", "ws-w2"}, Text: "update"}); err != nil {
			t.Fatalf("broadcast %d: %v", i+1, err)
		}
	}
	_, err := rl.SendAs(context.Background(), Caller{PID: 811, Token: tokLead}, SendRequest{Targets: []string{"ws-w1", "ws-w2"}, Text: "over hourly broadcast cap"})
	ref := AsRefusal(err)
	if ref.Code != CodeRate || ref.RetryAfterS <= 0 || !strings.Contains(ref.Message, "broadcasts this hour") {
		t.Fatalf("over broadcast cap: ref = %+v, want %s with retry_after_s > 0", ref, CodeRate)
	}
}
