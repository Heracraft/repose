package relay

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

func TestSpawnDefaultNoAutoSubscribeAndOptInNotify(t *testing.T) {
	proc := procTree(t, map[int]proc{
		400: {ppid: 1, comm: "agy"},
		401: {ppid: 400, comm: "repose-hook"},
	})
	tokLead := strings.Repeat("a", 64)
	tokChild1 := strings.Repeat("b", 64)
	tokChild2 := strings.Repeat("c", 64)

	var (
		mu         sync.Mutex
		spawnCalls int
		delivered  []WorkspaceDeliverRequest
		logBuf     bytes.Buffer
	)
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              proc,
		Log:                   logger,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 900 },
		WorkspaceSpawn: func(_ context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			spawnCalls++
			tid := fmt.Sprintf("thr-child-%d", spawnCalls)
			tok := tokChild1
			if spawnCalls == 2 {
				tok = tokChild2
			}
			ag := req.Agent
			if ag == "" {
				ag = "codex"
			}
			return WorkspaceSpawnResponse{
				Peer: WorkspacePeer{
					ID:         fmt.Sprintf("ws-child-%d", spawnCalls),
					ThreadID:   tid,
					Name:       fmt.Sprintf("child-%d", spawnCalls),
					Title:      req.Title,
					Agent:      ag,
					Dir:        "kanali-wt",
					Branch:     "feat/spawn",
					AccessMode: req.AccessMode,
					State:      sample.StateIdle,
					Token:      tok,
				},
				Model:      "gpt-5.4",
				AccessMode: req.AccessMode,
				Dir:        "/home/dev/kanali-wt",
				Branch:     "feat/spawn",
			}, nil
		},
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			mu.Lock()
			delivered = append(delivered, req)
			mu.Unlock()
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})

	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-lead", ThreadID: "thr-lead", Name: "lead", Title: "Lead", Agent: "agy", AccessMode: "full", State: sample.StateWorking, Token: tokLead},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 400, Agent: "agy"}},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// 1. Spawn with default notify=false: starts turn, sets IsSpawn, registers peer immediately,
	//    and does NOT notify the spawner when the child finishes.
	res1, err := rl.SpawnAs(context.Background(), Caller{PID: 401, Token: tokLead}, SpawnRequest{
		Agent:  "agy",
		Title:  "Quiet worker",
		Prompt: "SECRET_SPAWN_PROMPT_DO_NOT_LOG",
	})
	if err != nil {
		t.Fatalf("SpawnAs default: %v", err)
	}
	if res1.ThreadID != "thr-child-1" || res1.PeerID != "ws-child-1" || res1.Status != sample.StateWorking || res1.Subscribed {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	mu.Lock()
	if len(delivered) != 1 || !delivered[0].IsSpawn || delivered[0].ThreadID != "thr-child-1" {
		mu.Unlock()
		t.Fatalf("expected IsSpawn delivery for child 1, got %+v", delivered)
	}
	mu.Unlock()

	// Child 1 is immediately visible in agents_list and can authenticate with its token
	// BEFORE any SyncWorkspace runs!
	listChild1, err := rl.ListAs(Caller{PID: 401, Token: tokChild1})
	if err != nil {
		t.Fatalf("ListAs child 1 immediately after spawn: %v", err)
	}
	foundSelf := false
	for _, a := range listChild1 {
		if a.ThreadID == "thr-child-1" && a.Self {
			foundSelf = true
		}
	}
	if !foundSelf {
		t.Fatalf("expected child 1 to appear as self immediately after spawn, got %+v", listChild1)
	}

	// Child 1 runs its spawned turn (repose-workspace omits KindPrompt for
	// peer-origin turns) and finishes. Verify hop=1 during the turn, no
	// notification when notify=false, and a subsequent human KindPrompt resets hop to 0.
	rl.mu.Lock()
	child1Hop := rl.hops["ws:thr-child-1"]
	rl.mu.Unlock()
	if child1Hop != 1 {
		t.Fatalf("expected child 1 hop=1 during spawned turn, got %d", child1Hop)
	}
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: "thr-child-1", Kind: sample.KindCompleted}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn completed child 1: %v", err)
	}
	blockFalse := false
	ev, err := rl.WaitAs(context.Background(), Caller{PID: 401, Token: tokLead}, WaitRequest{Block: &blockFalse})
	if err != nil {
		t.Fatalf("WaitAs lead after notify=false child finished: %v", err)
	}
	if ev.Kind != KindTimeout {
		t.Fatalf("expected no notification for notify=false spawn, got %+v", ev)
	}
	// A subsequent human prompt on child 1 must reset its hop back to 0.
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: "thr-child-1", Kind: sample.KindPrompt}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn human prompt child 1: %v", err)
	}
	rl.mu.Lock()
	humanHop := rl.hops["ws:thr-child-1"]
	rl.mu.Unlock()
	if humanHop != 0 {
		t.Fatalf("expected human prompt on child 1 to reset hop to 0, got %d", humanHop)
	}

	// 2. Spawn with notify=true: lead DOES receive turn_ended when child 2 finishes
	//    (directly on KindCompleted, matching real repose-workspace).
	res2, err := rl.SpawnAs(context.Background(), Caller{PID: 401, Token: tokLead}, SpawnRequest{
		Agent:  "agy",
		Title:  "Watched worker",
		Prompt: "run tests and finish",
		Notify: true,
	})
	if err != nil {
		t.Fatalf("SpawnAs notify=true: %v", err)
	}
	if !res2.Subscribed || res2.ThreadID != "thr-child-2" {
		t.Fatalf("expected Subscribed=true on child 2, got %+v", res2)
	}
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: "thr-child-2", Kind: sample.KindCompleted}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn completed child 2: %v", err)
	}
	ev2, err := rl.WaitAs(context.Background(), Caller{PID: 401, Token: tokLead}, WaitRequest{Block: &blockFalse})
	if err != nil {
		t.Fatalf("WaitAs lead after notify=true child finished: %v", err)
	}
	if ev2.Kind != KindTurnEnded || ev2.From != "ws-child-2" {
		t.Fatalf("expected turn_ended from ws-child-2, got %+v", ev2)
	}

	// 3. Privacy: logs must never contain tenant prompt, title, dir, branch, or token.
	logged := logBuf.String()
	for _, secret := range []string{"SECRET_SPAWN_PROMPT_DO_NOT_LOG", "Quiet worker", "kanali-wt", "feat/spawn", tokLead, tokChild1} {
		if strings.Contains(logged, secret) {
			t.Fatalf("privacy violation: guestd log contained %q:\n%s", secret, logged)
		}
	}
}

func TestSpawnAccessModeCeilingHopBudgetIdempotencyAndCaps(t *testing.T) {
	proc := procTree(t, map[int]proc{
		500: {ppid: 1, comm: "agy"},
		501: {ppid: 500, comm: "repose-hook"},
	})
	tokPlan := strings.Repeat("1", 64)
	tokSup := strings.Repeat("2", 64)
	tokFull := strings.Repeat("3", 64)

	spawnCount := 0
	var lastWSReq WorkspaceSpawnRequest
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              proc,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 900 },
		WorkspaceSpawn: func(_ context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
			spawnCount++
			lastWSReq = req
			effAccess := req.AccessMode
			if effAccess == "" {
				effAccess = req.CallerAccessMode
			}
			tid := fmt.Sprintf("thr-sp-%d", spawnCount)
			return WorkspaceSpawnResponse{
				SyncGen: uint64(spawnCount),
				Peer: WorkspacePeer{
					ID:         fmt.Sprintf("ws-sp-%d", spawnCount),
					ThreadID:   tid,
					Name:       fmt.Sprintf("sp-%d", spawnCount),
					Title:      "Spawned",
					Agent:      "agy",
					AccessMode: effAccess,
					State:      sample.StateIdle,
					Token:      fmt.Sprintf("spawn-token-%052d", spawnCount),
				},
				AccessMode: effAccess,
			}, nil
		},
		WorkspaceDeliver: func(_ context.Context, _ WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})

	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-plan", ThreadID: "thr-plan", Name: "planner", Agent: "agy", AccessMode: "plan", State: sample.StateWorking, Token: tokPlan},
			{ID: "ws-sup", ThreadID: "thr-sup", Name: "sup", Agent: "agy", AccessMode: "supervised", State: sample.StateWorking, Token: tokSup},
			{ID: "ws-full", ThreadID: "thr-full", Name: "full", Agent: "agy", AccessMode: "full", State: sample.StateWorking, Token: tokFull},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// 1. Plan caller cannot escalate to supervised or full, and inherits plan when omitted.
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{AccessMode: "full"}); AsRefusal(err).Code != CodeAccessEscalation {
		t.Fatalf("expected access_mode_escalation for plan->full, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{AccessMode: "supervised"}); AsRefusal(err).Code != CodeAccessEscalation {
		t.Fatalf("expected access_mode_escalation for plan->supervised, got %v", err)
	}
	resPlan, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{Notify: true})
	if err != nil {
		t.Fatalf("plan caller idle spawn failed: %v", err)
	}
	if resPlan.AccessMode != "plan" || lastWSReq.AccessMode != "" || lastWSReq.CallerAccessMode != "plan" || resPlan.Status != sample.StateIdle || resPlan.Subscribed {
		t.Fatalf("expected inherited plan idle thread without subscription, got res=%+v req=%+v", resPlan, lastWSReq)
	}

	// Stale SyncWorkspace (SyncGen=0 < SpawnGen=1) must NOT wipe the newly spawned peer!
	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		SyncGen:        0,
		Peers: []WorkspacePeer{
			{ID: "ws-plan", ThreadID: "thr-plan", Name: "planner", Agent: "agy", AccessMode: "plan", State: sample.StateWorking, Token: tokPlan},
			{ID: "ws-sup", ThreadID: "thr-sup", Name: "sup", Agent: "agy", AccessMode: "supervised", State: sample.StateWorking, Token: tokSup},
			{ID: "ws-full", ThreadID: "thr-full", Name: "full", Agent: "agy", AccessMode: "full", State: sample.StateWorking, Token: tokFull},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
	}); err != nil {
		t.Fatalf("stale SyncWorkspace: %v", err)
	}
	rl.mu.Lock()
	_, stillPresent := rl.wsPeers[resPlan.ThreadID]
	rl.mu.Unlock()
	if !stillPresent {
		t.Fatalf("stale SyncWorkspace erased freshly spawned thread %s", resPlan.ThreadID)
	}

	// 2. Supervised caller cannot escalate to full, but can spawn plan.
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokSup}, SpawnRequest{AccessMode: "full"}); AsRefusal(err).Code != CodeAccessEscalation {
		t.Fatalf("expected access_mode_escalation for supervised->full, got %v", err)
	}
	resSupDown, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokSup}, SpawnRequest{AccessMode: "plan"})
	if err != nil || resSupDown.AccessMode != "plan" {
		t.Fatalf("expected supervised->plan to succeed, got res=%+v err=%v", resSupDown, err)
	}

	// 3. Idempotency with request_id returns cached result with replayed=true without spawning twice.
	before := spawnCount
	rA, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{RequestID: "req-1", Title: "Idem"})
	if err != nil || rA.Replayed {
		t.Fatalf("first request_id spawn: res=%+v err=%v", rA, err)
	}
	rB, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{RequestID: "req-1", Title: "Idem"})
	if err != nil || !rB.Replayed || rB.ThreadID != rA.ThreadID || spawnCount != before+1 {
		t.Fatalf("second request_id spawn should replay: res=%+v err=%v spawnCount=%d (want %d)", rB, err, spawnCount, before+1)
	}

	// 4. Validation refusals.
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{Agent: "bogus"}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("expected invalid_argument for bogus agent, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{Dir: "wt", NewWorktree: true}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("expected invalid_argument for dir+new_worktree, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{Branch: "feat/x"}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("expected invalid_argument for branch without new_worktree, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{Prompt: strings.Repeat("x", SpawnPromptCap+1)}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("expected invalid_argument for oversized prompt, got %v", err)
	}

	// 5. Hop budget stops recursive spawn chains past MaxHops.
	rl.mu.Lock()
	rl.hops["ws:thr-full"] = MaxHops
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{Prompt: "fork bomb"}); AsRefusal(err).Code != CodeHops {
		t.Fatalf("expected hop_budget at MaxHops, got %v", err)
	}

	// 6. Rate cap (SpawnPerMinute) stops burst storms.
	rl.mu.Lock()
	rl.hops["ws:thr-full"] = 0
	now := rl.now()
	rl.spawnSender["ws:thr-full"] = make([]time.Time, SpawnPerMinute)
	for i := range rl.spawnSender["ws:thr-full"] {
		rl.spawnSender["ws:thr-full"][i] = now
	}
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{}); AsRefusal(err).Code != CodeRate {
		t.Fatalf("expected rate refusal at SpawnPerMinute, got %v", err)
	}

	// 7. Active thread cap (MaxSpawnActiveThreads) stops unbounded thread growth.
	rl.mu.Lock()
	rl.spawnSender["ws:thr-full"] = nil
	for i := 0; i < MaxSpawnActiveThreads; i++ {
		tid := fmt.Sprintf("thr-fill-%d", i)
		rl.wsPeers[tid] = WorkspacePeer{ID: fmt.Sprintf("ws-fill-%d", i), ThreadID: tid, Agent: "claude", State: sample.StateIdle}
	}
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{}); AsRefusal(err).Code != CodeSpawnLimit {
		t.Fatalf("expected spawn_limit at MaxSpawnActiveThreads, got %v", err)
	}
}
