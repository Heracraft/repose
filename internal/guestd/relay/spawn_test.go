package relay

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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
					ID:       fmt.Sprintf("ws-child-%d", spawnCalls),
					ThreadID: tid,
					ParentThreadID: func() string {
						if !req.TopLevel {
							return req.FromThreadID
						}
						return ""
					}(),
					IsSubagent: !req.TopLevel && req.FromThreadID != "",
					Role:       req.Role,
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

	// 1. Top-level spawn with default notify=false: starts turn, sets IsSpawn, registers peer immediately,
	//    and does NOT notify the spawner when the child finishes.
	res1, err := rl.SpawnAs(context.Background(), Caller{PID: 401, Token: tokLead}, SpawnRequest{
		Agent:    "agy",
		Title:    "Quiet worker",
		Prompt:   "SECRET_SPAWN_PROMPT_DO_NOT_LOG",
		TopLevel: true,
	})
	if err != nil {
		t.Fatalf("SpawnAs top_level default: %v", err)
	}
	if res1.ThreadID != "thr-child-1" || res1.PeerID != "ws-child-1" || res1.Status != sample.StateWorking || res1.Subscribed || res1.Subagent {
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
	// peer-origin turns) and finishes. Verify spawnDepth=1 during the turn, no
	// notification when notify=false, and a subsequent human KindPrompt resets spawnDepth to 0.
	rl.mu.Lock()
	child1Depth := rl.spawnDepth["ws:thr-child-1"]
	rl.mu.Unlock()
	if child1Depth != 1 {
		t.Fatalf("expected child 1 spawnDepth=1 during spawned turn, got %d", child1Depth)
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
	// A subsequent human prompt on child 1 must reset its spawnDepth back to 0.
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: "thr-child-1", Kind: sample.KindPrompt}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn human prompt child 1: %v", err)
	}
	rl.mu.Lock()
	humanDepth := rl.spawnDepth["ws:thr-child-1"]
	rl.mu.Unlock()
	if humanDepth != 0 {
		t.Fatalf("expected human prompt on child 1 to reset spawnDepth to 0, got %d", humanDepth)
	}

	// 2. Default subagent delegation (TopLevel=false, Notify omitted -> defaults to true!):
	//    creates a child subagent tucked under parent, returns a wakeup hint, and lead
	//    receives turn_ended when child 2 finishes.
	res2, err := rl.SpawnAs(context.Background(), Caller{PID: 401, Token: tokLead}, SpawnRequest{
		Agent:  "agy",
		Title:  "Watched worker",
		Role:   "reviewer",
		Prompt: "run tests and finish",
	})
	if err != nil {
		t.Fatalf("SpawnAs default subagent: %v", err)
	}
	if !res2.Subscribed || !res2.Subagent || res2.ParentThreadID != "thr-lead" || res2.Role != "reviewer" || res2.Hint == "" || res2.ThreadID != "thr-child-2" {
		t.Fatalf("expected default subagent with auto-subscribe and hint on child 2, got %+v", res2)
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
	// Subagent without prompt is refused; idle threads require top_level=true.
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{}); AsRefusal(err).Code != CodeInvalidArg {
		t.Fatalf("expected invalid_argument for subagent without prompt, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{AccessMode: "full", TopLevel: true}); AsRefusal(err).Code != CodeAccessEscalation {
		t.Fatalf("expected access_mode_escalation for plan->full, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{AccessMode: "supervised", TopLevel: true}); AsRefusal(err).Code != CodeAccessEscalation {
		t.Fatalf("expected access_mode_escalation for plan->supervised, got %v", err)
	}
	notifyTrue := true
	resPlan, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokPlan}, SpawnRequest{TopLevel: true, Notify: &notifyTrue})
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
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokSup}, SpawnRequest{AccessMode: "full", TopLevel: true}); AsRefusal(err).Code != CodeAccessEscalation {
		t.Fatalf("expected access_mode_escalation for supervised->full, got %v", err)
	}
	resSupDown, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokSup}, SpawnRequest{AccessMode: "plan", TopLevel: true})
	if err != nil || resSupDown.AccessMode != "plan" {
		t.Fatalf("expected supervised->plan to succeed, got res=%+v err=%v", resSupDown, err)
	}

	// 3. Idempotency with request_id returns cached result with replayed=true without spawning twice.
	before := spawnCount
	rA, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{RequestID: "req-1", Title: "Idem", TopLevel: true})
	if err != nil || rA.Replayed {
		t.Fatalf("first request_id spawn: res=%+v err=%v", rA, err)
	}
	rB, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{RequestID: "req-1", Title: "Idem", TopLevel: true})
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

	// 5. Delegation depth stops recursive spawn chains at MaxSpawnDepth (I-2758).
	rl.mu.Lock()
	rl.spawnDepth["ws:thr-full"] = MaxSpawnDepth
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{Prompt: "fork bomb"}); AsRefusal(err).Code != CodeSpawnDepth {
		t.Fatalf("expected spawn_depth at MaxSpawnDepth, got %v", err)
	}

	// 6. Rate cap (SpawnPerMinute) stops burst storms and reports retry_after_s.
	rl.mu.Lock()
	rl.spawnDepth["ws:thr-full"] = 0
	now := rl.now()
	rl.spawnSender["ws:thr-full"] = make([]time.Time, SpawnPerMinute)
	for i := range rl.spawnSender["ws:thr-full"] {
		rl.spawnSender["ws:thr-full"][i] = now
	}
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{TopLevel: true}); AsRefusal(err).Code != CodeRate || AsRefusal(err).RetryAfterS <= 0 {
		t.Fatalf("expected rate refusal with retry_after_s at SpawnPerMinute, got %+v", AsRefusal(err))
	}

	// 7. Manual human open threads never block agent_spawn; machine-scaled
	// spawned-open and concurrent working caps enforce resource bounds (I-2632).
	rl.mu.Lock()
	rl.spawnSender["ws:thr-full"] = nil
	rl.spawnGlobal = nil
	for i := 0; i < 45; i++ {
		tid := fmt.Sprintf("thr-human-%d", i)
		rl.wsPeers[tid] = WorkspacePeer{ID: fmt.Sprintf("ws-human-%d", i), ThreadID: tid, Agent: "claude", State: sample.StateIdle}
	}
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{TopLevel: true}); err != nil {
		t.Fatalf("expected spawn to succeed with 45 manual human idle threads, got %v", err)
	}

	// Fill open agent-spawned threads to the machine's cap -> spawn_limit.
	_, maxSpawnedOpen := rl.spawnCaps()
	rl.mu.Lock()
	rl.spawnSender["ws:thr-full"] = nil
	rl.spawnGlobal = nil
	for i := 0; i < maxSpawnedOpen; i++ {
		tid := fmt.Sprintf("thr-spawned-%d", i)
		rl.wsPeers[tid] = WorkspacePeer{
			ID:        fmt.Sprintf("ws-spawned-%d", i),
			ThreadID:  tid,
			Agent:     "claude",
			State:     sample.StateIdle,
			SpawnedBy: "ws-full",
		}
	}
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 501, Token: tokFull}, SpawnRequest{TopLevel: true}); AsRefusal(err).Code != CodeSpawnLimit {
		t.Fatalf("expected spawn_limit at maxSpawnedOpen=%d, got %v", maxSpawnedOpen, err)
	} else if strings.Contains(strings.ToLower(AsRefusal(err).Hint), "archive") {
		t.Fatalf("refusal hint must use Workspace 'done' wording, not 'archive': %q", AsRefusal(err).Hint)
	}
}

func TestMachineSpawnCapsScaleWithMemory(t *testing.T) {
	const giB = int64(1 << 30)
	cases := []struct {
		name           string
		memBytes       int64
		wantWorking    int
		wantSpawnedCap int
	}{
		{"tiny-2g", 2 * giB, 4, 16},
		{"small-4g", 4 * giB, 8, 16},
		{"large-8g", 8 * giB, 16, 32},
		{"xl-16g", 16 * giB, 24, 48},
		{"owned-64g", 64 * giB, 32, 64},
		{"unknown", 0, 16, 32},
	}
	for _, tc := range cases {
		w, s := MachineSpawnCaps(tc.memBytes)
		if w != tc.wantWorking || s != tc.wantSpawnedCap {
			t.Errorf("%s: MachineSpawnCaps(%d) = (%d, %d), want (%d, %d)", tc.name, tc.memBytes, w, s, tc.wantWorking, tc.wantSpawnedCap)
		}
	}

	// Verify working cap scales from fake /proc/meminfo (tiny 2 GiB -> maxWorking=4)
	// and only blocks spawns that start a working turn (prompt != ""), not idle spawns.
	procDir := procTree(t, map[int]proc{
		600: {ppid: 1, comm: "claude"},
	})
	if err := os.WriteFile(filepath.Join(procDir, "meminfo"), []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{}
	var spawnN int
	rl := New(Config{
		Source:                src,
		ProcRoot:              procDir,
		VerifyWorkspaceCaller: func(int) bool { return true },
		WorkspaceSpawn: func(_ context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
			spawnN++
			tid := fmt.Sprintf("thr-scale-%d", spawnN)
			return WorkspaceSpawnResponse{
				Peer: WorkspacePeer{
					ID:        fmt.Sprintf("ws-scale-%d", spawnN),
					ThreadID:  tid,
					Name:      tid,
					Agent:     "claude",
					State:     sample.StateIdle,
					SpawnedBy: req.FromID,
					Token:     strings.Repeat("b", 40),
				},
			}, nil
		},
		WorkspaceDeliver: func(_ context.Context, _ WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	tok := strings.Repeat("a", 40)
	if err := rl.SyncWorkspace(42, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-lead", ThreadID: "thr-lead", Name: "lead", Agent: "claude", AccessMode: "full", State: sample.StateWorking, ActivePIDs: []int{600}, Token: tok},
			{ID: "ws-w1", ThreadID: "thr-w1", Name: "w1", Agent: "claude", AccessMode: "full", State: sample.StateWorking},
			{ID: "ws-w2", ThreadID: "thr-w2", Name: "w2", Agent: "claude", AccessMode: "full", State: sample.StateWorking},
			{ID: "ws-w3", ThreadID: "thr-w3", Name: "w3", Agent: "claude", AccessMode: "full", State: sample.StateWorking},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// 4 working threads == tiny limit (4): prompt spawn must refuse, empty idle spawn succeeds.
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 600, Token: tok}, SpawnRequest{Prompt: "run work"}); AsRefusal(err).Code != CodeSpawnLimit {
		t.Fatalf("expected working spawn_limit on tiny 2 GiB machine at 4 working threads, got %v", err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 600, Token: tok}, SpawnRequest{Title: "idle helper", TopLevel: true}); err != nil {
		t.Fatalf("expected idle spawn without prompt to succeed when at working cap, got %v", err)
	}
}

func TestNestedBashCLICannotImpersonateParentWorkspaceThread(t *testing.T) {
	// Parent Workspace claude (PID 700) -> bash (PID 701) -> child claude -p (PID 702) -> repose-mcp (PID 703).
	proc := procTree(t, map[int]proc{
		700: {ppid: 1, comm: "claude"},
		701: {ppid: 700, comm: "bash"},
		702: {ppid: 701, comm: "claude"},
		703: {ppid: 702, comm: "repose-hook"},
		704: {ppid: 700, comm: "repose-hook"},
	})
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              proc,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 900 },
	})
	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-parent", ThreadID: "thr-parent", Name: "parent", Agent: "claude", AccessMode: "full", State: sample.StateWorking, ActivePIDs: []int{700}},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// Direct MCP child of parent claude (PID 704) resolves to parent cleanly.
	all := rl.allAgents()
	if sender, err := rl.senderOfCaller(Caller{PID: 704}, all); err != nil || sender == nil || sender.ThreadID != "thr-parent" {
		t.Fatalf("direct parent MCP caller failed: sender=%+v err=%v", sender, err)
	}
	// Nested claude -p spawned inside bash (PID 703) must NOT impersonate thr-parent!
	if _, err := rl.senderOfCaller(Caller{PID: 703}, all); AsRefusal(err).Code != CodeNoSender {
		t.Fatalf("expected nested claude -p in bash to be refused with no_sender, got %v", err)
	}
}

func TestBroadcastAllSkipsOtherThreadsPrivateSubagents(t *testing.T) {
	proc := procTree(t, map[int]proc{
		800: {ppid: 1, comm: "agy"},
		801: {ppid: 800, comm: "repose-hook"},
	})
	tokA := strings.Repeat("a", 64)
	tokB := strings.Repeat("b", 64)
	tokSubB := strings.Repeat("c", 64)
	tokSubA := strings.Repeat("d", 64)

	var mu sync.Mutex
	var delivered []string
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              proc,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 900 },
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			mu.Lock()
			delivered = append(delivered, req.ThreadID)
			mu.Unlock()
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-a", ThreadID: "thr-a", Name: "a", Agent: "agy", State: sample.StateWorking, Token: tokA},
			{ID: "ws-b", ThreadID: "thr-b", Name: "b", Agent: "agy", State: sample.StateIdle, Token: tokB},
			{ID: "ws-sub-b", ThreadID: "thr-sub-b", ParentThreadID: "thr-b", IsSubagent: true, Role: "reviewer", Name: "sub-b", Agent: "agy", State: sample.StateIdle, Token: tokSubB},
			{ID: "ws-sub-a", ThreadID: "thr-sub-a", ParentThreadID: "thr-a", IsSubagent: true, Role: "researcher", Name: "sub-a", Agent: "agy", State: sample.StateIdle, Token: tokSubA},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 800, Agent: "agy"}},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	if _, err := rl.SendAs(context.Background(), Caller{PID: 801, Token: tokA}, SendRequest{To: "@all", Text: "heads up"}); err != nil {
		t.Fatalf("SendAs @all: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, tid := range delivered {
		if tid == "thr-sub-b" {
			t.Fatalf("@all must skip private subagent belonging to another thread, delivered=%v", delivered)
		}
	}
	if len(delivered) != 2 {
		t.Fatalf("expected @all to reach thr-b and own thr-sub-a only, got %v", delivered)
	}
}

func TestGoalLeadDefaultNotifyHintAndSyncHopReset(t *testing.T) {
	proc := procTree(t, map[int]proc{
		910: {ppid: 1, comm: "agy"},
		911: {ppid: 910, comm: "repose-hook"},
	})
	tokLead := strings.Repeat("d", 64)
	tokChild := strings.Repeat("e", 64)

	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              proc,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 900 },
		WorkspaceSpawn: func(_ context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
			return WorkspaceSpawnResponse{
				Peer: WorkspacePeer{
					ID:       "ws-worker-1",
					ThreadID: "thr-worker-1",
					Name:     "worker-1",
					Title:    req.Title,
					Agent:    "agy",
					State:    sample.StateIdle,
					Token:    tokChild,
				},
				Model:         "claude-haiku-5-5",
				AccessMode:    "full",
				DefaultNotify: true,
				Hint:          "Goal worker policy (strict) selected claude/claude-haiku-5-5.",
			}, nil
		},
		WorkspaceDeliver: func(_ context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			return WorkspaceDeliverResponse{
				State:    sample.SayDelivered,
				ResetHop: req.ThreadID == "thr-lead",
			}, nil
		},
	})

	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-lead", ThreadID: "thr-lead", Name: "lead", Agent: "agy", AccessMode: "full", State: sample.StateWorking, Token: tokLead},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 910, Agent: "agy"}},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// DefaultNotify=true subscribes a TopLevel spawn when Notify is omitted and propagates Hint.
	res, err := rl.SpawnAs(context.Background(), Caller{PID: 911, Token: tokLead}, SpawnRequest{
		Title:    "worker",
		Prompt:   "build feature",
		TopLevel: true,
	})
	if err != nil {
		t.Fatalf("SpawnAs: %v", err)
	}
	if !res.Subscribed || !strings.Contains(res.Hint, "strict") {
		t.Fatalf("expected DefaultNotify subscription and Hint propagation, got %+v", res)
	}

	// Explicit notify=false still overrides DefaultNotify=true.
	notifyFalse := false
	resNoNotify, err := rl.SpawnAs(context.Background(), Caller{PID: 911, Token: tokLead}, SpawnRequest{
		Title:    "worker-quiet",
		Prompt:   "quiet task",
		TopLevel: true,
		Notify:   &notifyFalse,
	})
	if err != nil {
		t.Fatalf("SpawnAs notify=false: %v", err)
	}
	if resNoNotify.Subscribed {
		t.Fatalf("explicit notify=false was ignored: %+v", resNoNotify)
	}

	// Worker replies never bump the lead's delegation depth or block future sends/spawns (I-2758).
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: "thr-lead", Kind: sample.KindCompleted}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn lead idle: %v", err)
	}
	sendRes, err := rl.SendAs(context.Background(), Caller{PID: 911, Token: tokChild}, SendRequest{
		To:   "ws-lead",
		Text: "step done",
	})
	if err != nil {
		t.Fatalf("SendAs worker->lead: %v", err)
	}
	if sendRes.State != sample.SayDelivered {
		t.Fatalf("expected direct delivery to idle lead, got %+v", sendRes)
	}
	rl.mu.Lock()
	leadDepth := rl.spawnDepthLocked(sample.RelayAgent{ThreadID: "thr-lead"})
	rl.mu.Unlock()
	if leadDepth != 0 {
		t.Fatalf("expected lead spawnDepth to stay 0 after worker reply, got %d", leadDepth)
	}

	// Synthetic GoalChainReset prompt events (for pre-I-2758 guestd compat) must NOT clear PairBurst.
	rl.mu.Lock()
	pk := pairKey("ws:thr-lead", "ws:thr-worker-1")
	rl.pairBurst[pk] = make([]time.Time, PairBurst)
	for i := range rl.pairBurst[pk] {
		rl.pairBurst[pk][i] = rl.now()
	}
	rl.mu.Unlock()
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{
		ThreadID:       "thr-lead",
		Kind:           sample.KindPrompt,
		State:          sample.StateWorking,
		GoalChainReset: true,
	}); err != nil {
		t.Fatalf("ObserveWorkspaceTurn GoalChainReset: %v", err)
	}
	if _, err := rl.SendAs(context.Background(), Caller{PID: 911, Token: tokChild}, SendRequest{
		To:   "ws-lead",
		Text: "ping-pong after synthetic goal reset",
	}); AsRefusal(err).Code != CodePairLoop {
		t.Fatalf("GoalChainReset must not clear PairBurst, got %v", err)
	}
}

func TestDelegationDepthAllowsManyWorkersAndStopsDeepNesting(t *testing.T) {
	proc := procTree(t, map[int]proc{
		920: {ppid: 1, comm: "agy"},
		921: {ppid: 920, comm: "repose-hook"},
	})
	tokLead := strings.Repeat("1", 64)
	c := &clock{t: time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)}
	var seq int
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              proc,
		Now:                   c.now,
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 900 },
		WorkspaceSpawn: func(_ context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
			seq++
			tid := fmt.Sprintf("thr-d-%d", seq)
			tok := fmt.Sprintf("%064x", seq+10)
			return WorkspaceSpawnResponse{
				Peer: WorkspacePeer{
					ID:             fmt.Sprintf("ws-d-%d", seq),
					ThreadID:       tid,
					ParentThreadID: req.FromThreadID,
					IsSubagent:     !req.TopLevel,
					Name:           tid,
					Agent:          "agy",
					AccessMode:     "full",
					State:          sample.StateIdle,
					SpawnedBy:      req.FromThreadID,
					Token:          tok,
				},
			}, nil
		},
		WorkspaceDeliver: func(_ context.Context, _ WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
			return WorkspaceDeliverResponse{State: sample.SayDelivered}, nil
		},
	})
	if err := rl.SyncWorkspace(900, WorkspaceSyncRequest{
		CallbackSocket: "/run/repose/workspace/relay.sock",
		Peers: []WorkspacePeer{
			{ID: "ws-lead", ThreadID: "thr-lead", Name: "lead", Agent: "agy", AccessMode: "full", State: sample.StateWorking, Token: tokLead},
		},
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 920, Agent: "agy"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Depth-0 lead spawns 8 sequential workers and each replies via agent_send:
	//    never hits a hop wall and lead remains at depth 0.
	for i := range 8 {
		res, err := rl.SpawnAs(context.Background(), Caller{PID: 921, Token: tokLead}, SpawnRequest{
			Title:  fmt.Sprintf("w-%d", i),
			Prompt: "do slice",
		})
		if err != nil {
			t.Fatalf("sequential worker %d spawn: %v", i, err)
		}
		rl.mu.Lock()
		wTok := rl.wsPeers[res.ThreadID].Token
		rl.mu.Unlock()
		if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: "thr-lead", Kind: sample.KindCompleted}); err != nil {
			t.Fatal(err)
		}
		if _, err := rl.SendAs(context.Background(), Caller{PID: 921, Token: wTok}, SendRequest{To: "ws-lead", Text: "slice done"}); err != nil {
			t.Fatalf("sequential worker %d reply: %v", i, err)
		}
		if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: res.ThreadID, Kind: sample.KindCompleted}); err != nil {
			t.Fatal(err)
		}
		c.add(15 * time.Second) // stay below SpawnPerMinute (6/m)
	}

	// 2. Recursive delegation chain: depth 0 -> 1 -> 2 -> 3 succeeds; depth 3 -> 4 refuses with spawn_depth.
	curTok := tokLead
	var leafTID string
	for depth := 1; depth <= MaxSpawnDepth; depth++ {
		res, err := rl.SpawnAs(context.Background(), Caller{PID: 921, Token: curTok}, SpawnRequest{
			Title:  fmt.Sprintf("level-%d", depth),
			Prompt: "go deeper",
		})
		if err != nil {
			t.Fatalf("depth %d spawn failed: %v", depth, err)
		}
		leafTID = res.ThreadID
		rl.mu.Lock()
		curTok = rl.wsPeers[leafTID].Token
		rl.mu.Unlock()
		c.add(15 * time.Second)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 921, Token: curTok}, SpawnRequest{
		Title:  "too-deep",
		Prompt: "fork bomb",
	}); AsRefusal(err).Code != CodeSpawnDepth {
		t.Fatalf("expected %s at depth %d, got %v", CodeSpawnDepth, MaxSpawnDepth, err)
	}

	// 3. Even after clearing in-memory spawnDepth (simulating guestd restart),
	//    ancestry fallback from wsPeers still enforces MaxSpawnDepth.
	rl.mu.Lock()
	rl.spawnDepth = map[string]int{}
	rl.mu.Unlock()
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 921, Token: curTok}, SpawnRequest{
		Title:  "too-deep-after-restart",
		Prompt: "still blocked",
	}); AsRefusal(err).Code != CodeSpawnDepth {
		t.Fatalf("after restart simulation, expected %s, got %v", CodeSpawnDepth, err)
	}

	// 4. A human prompt on the leaf thread resets its delegation depth to 0 so it can delegate again.
	if err := rl.ObserveWorkspaceTurn(900, WorkspaceTurnEvent{ThreadID: leafTID, Kind: sample.KindPrompt}); err != nil {
		t.Fatal(err)
	}
	if _, err := rl.SpawnAs(context.Background(), Caller{PID: 921, Token: curTok}, SpawnRequest{
		Title:  "human-reset-child",
		Prompt: "allowed after human prompt",
	}); err != nil {
		t.Fatalf("expected spawn to succeed after human prompt reset on leaf, got %v", err)
	}
}
