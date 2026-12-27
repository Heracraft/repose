package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveAgyACPConfig(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		effort      EffortLevel
		access      AccessMode
		wantModel   string
		wantThought string
		wantMode    string
	}{
		{
			name:        "orchestrator carbon omits thought_level even with stale effort max",
			model:       "gemini-pro-orchestrator",
			effort:      EffortMax,
			access:      AccessFull,
			wantModel:   "gemini-pro-orchestrator",
			wantThought: "",
			wantMode:    "auto",
		},
		{
			name:        "orchestrator neon omits thought_level in plan mode",
			model:       "gemini-pro-orchestrator-neon",
			effort:      EffortHigh,
			access:      AccessPlan,
			wantModel:   "gemini-pro-orchestrator-neon",
			wantThought: "",
			wantMode:    "plan",
		},
		{
			name:        "neon xhigh variant splits into base model + xhigh thought_level",
			model:       "gemini-4-neon-xhigh",
			effort:      EffortXHigh,
			access:      AccessSupervised,
			wantModel:   "gemini-4-neon",
			wantThought: "xhigh",
			wantMode:    "default",
		},
		{
			name:        "neon xhigh variant keeps legacy EffortMax compatible",
			model:       "gemini-4-neon-xhigh",
			effort:      EffortMax,
			access:      AccessSupervised,
			wantModel:   "gemini-4-neon",
			wantThought: "xhigh",
			wantMode:    "default",
		},
		{
			name:        "carbon low variant defaults to embedded effort when effort unset",
			model:       "gemini-4-carbon-low",
			effort:      "",
			access:      AccessFull,
			wantModel:   "gemini-4-carbon",
			wantThought: "low",
			wantMode:    "auto",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, th, mode := resolveAgyACPConfig(tc.model, tc.effort, tc.access)
			if m != tc.wantModel || th != tc.wantThought || mode != tc.wantMode {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", m, th, mode, tc.wantModel, tc.wantThought, tc.wantMode)
			}
		})
	}
}

func TestACPTurnSinkHandlesToolCallUpdateWithContentArray(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	sink := &acpTurnSink{
		ctx:       context.Background(),
		runner:    runner,
		machine:   fleet.LocalSlug(),
		threadID:  "thr-acp-test",
		turnID:    "turn-1",
		workDir:   "/repo",
		homeDir:   "/home/dev",
		access:    AccessFull,
		stepsByID: make(map[string]ToolStep),
	}

	// Regression test for real agy 1.5.20 wire shape: tool_call_update carries content as an array.
	bashUpdate := json.RawMessage(`{
		"sessionUpdate": "tool_call_update",
		"toolCallId": "call_bash_1",
		"name": "run_command",
		"args": {"CommandLine": "echo hi", "toolSummary": "Echo hi"},
		"status": "completed",
		"kind": "execute",
		"rawOutput": {"output": "Created At: 2026-12-11T01:30:27-05:00\nCompleted At: 2026-12-11T01:30:27-05:00\nCommand exited with code 0.\n\nCommand output:\nhi\r\n", "exit_code": 0},
		"content": [{"type": "content", "content": {"type": "text", "text": "Command output:\nhi"}}]
	}`)
	sink.handleUpdate(bashUpdate)

	st, ok := sink.stepsByID["call_bash_1"]
	if !ok {
		t.Fatal("expected call_bash_1 step to be recorded")
	}
	if st.Status != "ok" || st.ExitCode == nil || *st.ExitCode != 0 || st.Output != "hi" {
		t.Fatalf("unexpected bash step: %+v", st)
	}

	// Verify structured diff content block on edit_file.
	editUpdate := json.RawMessage(`{
		"sessionUpdate": "tool_call_update",
		"toolCallId": "call_edit_1",
		"name": "edit_file",
		"args": {"Path": "/repo/main.go"},
		"status": "completed",
		"kind": "edit",
		"content": [{"type": "diff", "path": "/repo/main.go", "oldText": "oldLine", "newText": "newLine"}]
	}`)
	sink.handleUpdate(editUpdate)

	est, ok := sink.stepsByID["call_edit_1"]
	if !ok || est.OldString != "oldLine" || est.NewString != "newLine" || est.FilePath != "main.go" {
		t.Fatalf("unexpected edit diff step: %+v", est)
	}
}

func TestPinnedThreadsSortAboveRunningThreads(t *testing.T) {
	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	local := fleet.LocalSlug()
	now := time.Now().UTC()
	runner.mu.Lock()
	runner.managed[threadKey(local, "thr-pinned-idle")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-pinned-idle",
			Machine:   local,
			Title:     "Pinned Idle",
			Status:    "idle",
			Bucket:    BucketReady,
			Pinned:    true,
			UpdatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
		},
	}
	runner.managed[threadKey(local, "thr-working")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-working",
			Machine:   local,
			Title:     "Running Task",
			Status:    "working",
			Bucket:    BucketActive,
			Pinned:    false,
			UpdatedAt: now.Format(time.RFC3339),
		},
	}
	runner.toolApprovals[toolApprovalKey(local, "apr-1")] = &pendingToolApproval{
		approval: PendingApproval{ID: "apr-1", Machine: local, ThreadID: "thr-needs-you", Kind: "tool_exec", Status: "pending"},
	}
	runner.managed[threadKey(local, "thr-needs-you")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-needs-you",
			Machine:   local,
			Title:     "Needs Approval",
			Status:    "needs_you",
			Bucket:    BucketNeedsYou,
			Pinned:    false,
			UpdatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
		},
		PendingApprovals: []PendingApproval{{ID: "apr-1", Status: "pending"}},
	}
	runner.managed[threadKey(local, "thr-settled-pinned")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:        "thr-settled-pinned",
			Machine:   local,
			Title:     "Done Pinned",
			Status:    "idle",
			Bucket:    BucketSettled,
			Settled:   true,
			Pinned:    true,
			UpdatedAt: now.Format(time.RFC3339),
		},
	}
	runner.mu.Unlock()

	list := runner.ListThreads(context.Background(), local, "")
	if len(list) != 4 {
		t.Fatalf("expected 4 threads, got %d", len(list))
	}
	wantOrder := []string{"thr-pinned-idle", "thr-needs-you", "thr-working", "thr-settled-pinned"}
	for i, want := range wantOrder {
		if list[i].ID != want {
			t.Fatalf("index %d: got %q, want %q (full order: %+v)", i, list[i].ID, want, list)
		}
	}
}

func TestAgyACPIdleReaperClosesProcess(t *testing.T) {
	mgr := newAgyACPManager(nil, "")
	mgr.idleTimeout = 80 * time.Millisecond
	defer mgr.Close()

	// Spawn a lightweight sleep subprocess to prove the idle reaper actually kills it.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	proc := &agyACPProcess{
		io:      &agentIO{wait: cmd.Wait},
		pid:     cmd.Process.Pid,
		pending: make(map[string]chan acpRPCMessage),
		sinks:   make(map[string]*acpTurnSink),
		loaded:  make(map[string]bool),
		deadCh:  make(chan struct{}),
	}
	go proc.waitLoop()

	mgr.mu.Lock()
	mgr.proc = proc
	mgr.mu.Unlock()

	mgr.beginTurn()
	mgr.endTurn()

	select {
	case <-proc.deadCh:
	case <-time.After(3 * time.Second):
		proc.shutdown()
		t.Fatal("expected idle reaper to shut down agyACPProcess after idleTimeout")
	}
}

func writeFakeACPStub(t *testing.T, dir, name, logPath string, rejectProcessPerSession bool) string {
	t.Helper()
	rejectFlag := "False"
	if rejectProcessPerSession {
		rejectFlag = "True"
	}
	script := `#!/usr/bin/env python3
import json, os, sys

log_path = ` + jsonStringLit(logPath) + `
reject_pps = ` + rejectFlag + `

if reject_pps and "--process-per-session" in sys.argv:
    sys.stderr.write("unknown flag: --process-per-session\n")
    sys.stderr.flush()
    sys.exit(2)

if os.environ.get("OPENCODE_CONFIG_CONTENT"):  # what the real one does with the access gate
    for entry in json.loads(os.environ["OPENCODE_CONFIG_CONTENT"])["plugins"]:
        open(entry["options"]["modeFile"] + ".ready", "w").close()

def record(ev):
    with open(log_path, "a") as f:
        f.write(json.dumps(ev) + "\n")
        f.flush()

record({"event": "start", "pid": os.getpid(), "argv": sys.argv[1:]})
seq = 0
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method", "")
    params = msg.get("params") or {}
    if mid is None:
        continue
    if method == "initialize":
        resp = {"jsonrpc": "2.0", "id": mid, "result": {
            "protocolVersion": 1,
            "agentCapabilities": {"sessionCapabilities": {"resume": {}, "close": {}, "load": {}}},
        }}
    elif method in ("session/new", "session/resume", "session/load"):
        seq += 1
        sid = params.get("sessionId") or f"sess-{os.getpid()}-{seq}"
        toks = []
        for s in (params.get("mcpServers") or []):
            for e in (s.get("env") or []):
                if e.get("name") == "REPOSE_RELAY_TOKEN":
                    toks.append(e.get("value", ""))
        record({"event": method, "pid": os.getpid(), "sid": sid, "tokens": toks})
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"sessionId": sid}}
    elif method == "session/close":
        record({"event": "session/close", "pid": os.getpid(), "sid": params.get("sessionId", "")})
        resp = {"jsonrpc": "2.0", "id": mid, "result": {}}
    elif method == "session/prompt":
        sid = params.get("sessionId", "")
        sys.stdout.write(json.dumps({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "ok"}}},
        }) + "\n")
        sys.stdout.flush()
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}}
    else:
        resp = {"jsonrpc": "2.0", "id": mid, "result": {}}
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake acp stub: %v", err)
	}
	return p
}

func jsonStringLit(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func newTestACPTestRunner(t *testing.T) *ThreadRunner {
	t.Helper()
	broker := NewEventBroker()
	t.Cleanup(broker.Close)
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	t.Cleanup(runner.Close)
	return runner
}

func TestAgyACPProcessPerSessionFallbackAndLRUEviction(t *testing.T) {
	// 1. Default agy ACP launches with --process-per-session and evicts LRU idle
	// sessions via session/close before opening a new session when maxWarmIdleSessions=1.
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "agy.jsonl")
	writeFakeACPStub(t, binDir, "agy", logPath, false)
	// Ensure repose-mcp exists on PATH so acpRelayMCPServers emits REPOSE_RELAY_TOKEN.
	fakeMCP := filepath.Join(binDir, "repose-mcp")
	if err := os.WriteFile(fakeMCP, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake repose-mcp: %v", err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	runner := newTestACPTestRunner(t)
	mgr := newAgentACPManager(runner, AgentAgy, t.TempDir())
	mgr.maxWarmIdleSessions = 1
	defer mgr.Close()

	ctx := context.Background()
	r1, err := mgr.RunTurn(ctx, "kanali", "thr-1", "turn-1", cliRunSpec{
		Agent:      AgentAgy,
		WorkDir:    t.TempDir(),
		Prompt:     "hello 1",
		AccessMode: AccessFull,
		RelayToken: "tok-thread-1-11111111111111111111111111111111",
	})
	if err != nil || r1.ErrMsg != "" || r1.SessionID == "" {
		t.Fatalf("turn 1 failed: res=%+v err=%v", r1, err)
	}

	r2, err := mgr.RunTurn(ctx, "kanali", "thr-2", "turn-2", cliRunSpec{
		Agent:      AgentAgy,
		WorkDir:    t.TempDir(),
		Prompt:     "hello 2",
		AccessMode: AccessFull,
		RelayToken: "tok-thread-2-22222222222222222222222222222222",
	})
	if err != nil || r2.ErrMsg != "" || r2.SessionID == "" {
		t.Fatalf("turn 2 failed: res=%+v err=%v", r2, err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read agy log: %v", err)
	}
	var sawPPS, sawClosedFirst bool
	var events []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
			SID   string   `json:"sid"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		events = append(events, ev.Event+":"+ev.SID)
		if ev.Event == "start" {
			for _, a := range ev.Argv {
				if a == "--process-per-session" {
					sawPPS = true
				}
			}
		}
		if ev.Event == "session/close" && ev.SID == r1.SessionID {
			sawClosedFirst = true
		}
	}
	if !sawPPS {
		t.Fatalf("expected agy ACP to pass --process-per-session, log:\n%s", string(raw))
	}
	if !sawClosedFirst {
		t.Fatalf("expected maxWarmIdleSessions=1 to close idle session %q before loading session 2; events=%v", r1.SessionID, events)
	}

	// 2. Older agy binary rejecting --process-per-session transparently falls back.
	oldBinDir := t.TempDir()
	oldLog := filepath.Join(t.TempDir(), "old-agy.jsonl")
	writeFakeACPStub(t, oldBinDir, "agy", oldLog, true)
	if err := os.WriteFile(filepath.Join(oldBinDir, "repose-mcp"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake repose-mcp: %v", err)
	}
	t.Setenv("PATH", oldBinDir+":"+os.Getenv("PATH"))

	oldMgr := newAgentACPManager(runner, AgentAgy, t.TempDir())
	defer oldMgr.Close()
	rOld, err := oldMgr.RunTurn(ctx, "kanali", "thr-old", "turn-old", cliRunSpec{
		Agent:      AgentAgy,
		WorkDir:    t.TempDir(),
		Prompt:     "hello old",
		AccessMode: AccessFull,
	})
	if err != nil || rOld.ErrMsg != "" {
		t.Fatalf("expected graceful fallback when --process-per-session is unsupported, got res=%+v err=%v", rOld, err)
	}
	oldMgr.mu.Lock()
	fellBack := oldMgr.noProcessPerSession
	oldMgr.mu.Unlock()
	if !fellBack {
		t.Fatalf("expected noProcessPerSession=true after fallback")
	}
}

func TestOpenCodeACPIsolatesProcessPerThreadAndEvictsLRU(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "opencode.jsonl")
	writeFakeACPStub(t, binDir, "opencode", logPath, false)
	if err := os.WriteFile(filepath.Join(binDir, "repose-mcp"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake repose-mcp: %v", err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	runner := newTestACPTestRunner(t)
	mgr := newAgentACPManager(runner, AgentOpenCode, t.TempDir())
	mgr.maxWarmIdleSessions = 2
	defer mgr.Close()

	ctx := context.Background()
	tok1 := "tok-opencode-1-111111111111111111111111111111"
	tok2 := "tok-opencode-2-222222222222222222222222222222"
	tok3 := "tok-opencode-3-333333333333333333333333333333"

	if r1, err := mgr.RunTurn(ctx, "kanali", "thr-oc-1", "t1", cliRunSpec{
		Agent: AgentOpenCode, WorkDir: t.TempDir(), Prompt: "one", RelayToken: tok1,
	}); err != nil || r1.ErrMsg != "" {
		t.Fatalf("opencode turn 1: res=%+v err=%v", r1, err)
	}
	if r2, err := mgr.RunTurn(ctx, "kanali", "thr-oc-2", "t2", cliRunSpec{
		Agent: AgentOpenCode, WorkDir: t.TempDir(), Prompt: "two", RelayToken: tok2,
	}); err != nil || r2.ErrMsg != "" {
		t.Fatalf("opencode turn 2: res=%+v err=%v", r2, err)
	}

	pids := mgr.PIDs()
	if len(pids) != 2 || pids[0] == pids[1] {
		t.Fatalf("expected 2 distinct isolated opencode ACP processes, got pids=%v", pids)
	}

	// Opening a 3rd thread with maxWarmIdleSessions=2 must evict the LRU idle process (thr-oc-1).
	if r3, err := mgr.RunTurn(ctx, "kanali", "thr-oc-3", "t3", cliRunSpec{
		Agent: AgentOpenCode, WorkDir: t.TempDir(), Prompt: "three", RelayToken: tok3,
	}); err != nil || r3.ErrMsg != "" {
		t.Fatalf("opencode turn 3: res=%+v err=%v", r3, err)
	}
	pidsAfter := mgr.PIDs()
	if len(pidsAfter) > 2 {
		t.Fatalf("expected LRU eviction to cap opencode processes at 2, got pids=%v", pidsAfter)
	}

	// Verify each opencode PID only ever saw ONE thread's token (zero cross-thread clobbering).
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read opencode log: %v", err)
	}
	tokensByPID := make(map[int]map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev struct {
			Event  string   `json:"event"`
			PID    int      `json:"pid"`
			Tokens []string `json:"tokens"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Event != "session/new" {
			continue
		}
		if tokensByPID[ev.PID] == nil {
			tokensByPID[ev.PID] = make(map[string]bool)
		}
		for _, tok := range ev.Tokens {
			tokensByPID[ev.PID][tok] = true
		}
	}
	if len(tokensByPID) < 3 {
		t.Fatalf("expected 3 distinct opencode processes across 3 threads, got %v", tokensByPID)
	}
	for pid, toks := range tokensByPID {
		if len(toks) != 1 {
			t.Fatalf("opencode pid %d saw multiple thread tokens: %v", pid, toks)
		}
	}
}
