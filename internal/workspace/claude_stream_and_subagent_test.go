package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func installFakePersistentClaude(t *testing.T, script string) string {
	t.Helper()
	binDir := t.TempDir()
	claudePath := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudePath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	return binDir
}

// TestClaudePersistentProcessReusedAcrossTurnsSteerAndGracefulInterrupt verifies
// DECISIONS I-2644:
//  1. Turn 1 and Turn 2 reuse the exact same warm Claude stream-json PID (prompt cache warm).
//  2. Steer on a normal active turn (e.g. while a Bash CLI subagent runs, with zero native
//     background subagents) injects directly over stdin WITHOUT killing -pid or the session.
//  3. Explicit Interrupt sends control_request: interrupt, waits for Claude's clean result ack,
//     keeps the same Claude PID alive, and dispatches the follow-up turn on the warm session.
func TestClaudePersistentProcessReusedAcrossTurnsSteerAndGracefulInterrupt(t *testing.T) {
	script := `#!/usr/bin/env python3
import json, os, sys, threading, time

pid = os.getpid()
sid = f"sess-warm-{pid}"
print(json.dumps({"type": "system", "subtype": "init", "session_id": sid}), flush=True)

interrupted = threading.Event()
turn_lock = threading.Lock()

def emit(obj):
    print(json.dumps(obj), flush=True)

def handle_user(text):
    interrupted.clear()
    if "SLOW_BASH_STEER" in text:
        emit({"type": "assistant", "session_id": sid, "message": {"id": "m-bash", "content": [
            {"type": "tool_use", "id": "toolu_bash_1", "name": "Bash", "input": {"command": "fable-worker --run"}}
        ]}})
        # Stay busy until a live steer message arrives or timeout.
        deadline = time.time() + 4.0
        while time.time() < deadline and not interrupted.is_set():
            time.sleep(0.05)
        return
    if "SLOW_INTERRUPT_ME" in text:
        emit({"type": "assistant", "session_id": sid, "message": {"id": "m-int", "content": [
            {"type": "tool_use", "id": "toolu_bash_2", "name": "Bash", "input": {"command": "sleep 30"}}
        ]}})
        if interrupted.wait(timeout=4.0):
            emit({"type": "user", "session_id": sid, "message": {"content": [
                {"type": "tool_result", "tool_use_id": "toolu_bash_2", "content": "interrupted cleanly", "is_error": True}
            ]}})
            emit({"type": "result", "subtype": "interrupted", "session_id": sid, "is_error": False, "result": ""})
        return
    emit({"type": "assistant", "session_id": sid, "message": {"id": f"m-{time.time_ns()}", "content": [
        {"type": "text", "text": f"PID={pid} ECHO={text}"}
    ]}})
    emit({"type": "result", "session_id": sid, "is_error": False, "result": f"PID={pid} ECHO={text}"})

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    mtype = msg.get("type")
    if mtype == "control_request":
        req = msg.get("request") or {}
        if req.get("subtype") == "interrupt":
            interrupted.set()
            continue
    if mtype == "user":
        content = (msg.get("message") or {}).get("content") or []
        txt = ""
        for b in content:
            if isinstance(b, dict) and b.get("type") == "text":
                txt = b.get("text", "")
                break
        if "STEERED_LIVE" in txt:
            interrupted.set()
            emit({"type": "user", "session_id": sid, "message": {"content": [
                {"type": "tool_result", "tool_use_id": "toolu_bash_1", "content": "bash finished"}
            ]}})
            emit({"type": "assistant", "session_id": sid, "message": {"id": "m-steer-reply", "content": [
                {"type": "text", "text": f"PID={pid} STEERED_OK"}
            ]}})
            emit({"type": "result", "session_id": sid, "is_error": False, "result": f"PID={pid} STEERED_OK"})
            continue
        t = threading.Thread(target=handle_user, args=(txt,), daemon=True)
        t.start()
`
	installFakePersistentClaude(t, script)

	repoDir := t.TempDir()
	homeDir := t.TempDir()
	broker := NewEventBroker()
	fleet := NewFleetManager(repoDir, homeDir, false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(homeDir), broker, false)
	t.Cleanup(runner.Close)

	ctx := context.Background()
	machine := fleet.LocalSlug()
	td, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Worktree:   repoDir,
		Prompt:     "TURN_ONE",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	waitIdle := func(wantTurns int) ThreadDetail {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			cur, err := runner.GetThread(ctx, machine, td.ID)
			if err == nil && cur.Status == "idle" && len(cur.Turns) == wantTurns {
				return cur
			}
			time.Sleep(25 * time.Millisecond)
		}
		cur, _ := runner.GetThread(ctx, machine, td.ID)
		t.Fatalf("timed out waiting for idle with %d turns; status=%q turns=%d last=%q",
			wantTurns, cur.Status, len(cur.Turns), func() string {
				if len(cur.Turns) > 0 {
					return cur.Turns[len(cur.Turns)-1].AssistantMD
				}
				return ""
			}())
		return cur
	}

	t1 := waitIdle(1)
	if !strings.Contains(t1.Turns[0].AssistantMD, "ECHO=TURN_ONE") {
		t.Fatalf("unexpected Turn 1 reply: %q", t1.Turns[0].AssistantMD)
	}
	pidPrefix := strings.SplitN(t1.Turns[0].AssistantMD, " ", 2)[0]
	if !strings.HasPrefix(pidPrefix, "PID=") {
		t.Fatalf("expected PID prefix in %q", t1.Turns[0].AssistantMD)
	}

	// Turn 2 must reuse the EXACT same warm Claude PID!
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "TURN_TWO", Mode: "send"}); err != nil {
		t.Fatalf("SendMessage Turn 2: %v", err)
	}
	t2 := waitIdle(2)
	if !strings.Contains(t2.Turns[1].AssistantMD, pidPrefix+" ECHO=TURN_TWO") {
		t.Fatalf("Turn 2 did not reuse warm Claude process (%s): got %q", pidPrefix, t2.Turns[1].AssistantMD)
	}

	// Turn 3 starts a slow Bash command (NO native background subagents), then user sends
	// mode="steer": must live-inject into stdin without killing the process!
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "SLOW_BASH_STEER", Mode: "send"}); err != nil {
		t.Fatalf("SendMessage Turn 3: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := runner.GetThread(ctx, machine, td.ID)
		if len(cur.Turns) == 3 && len(cur.Turns[2].Steps) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "STEERED_LIVE", Mode: "steer"}); err != nil {
		t.Fatalf("SendMessage Steer: %v", err)
	}
	t4 := waitIdle(4)
	if !strings.Contains(t4.Turns[3].AssistantMD, pidPrefix+" STEERED_OK") {
		t.Fatalf("Steer should have kept same warm PID (%s), got %q", pidPrefix, t4.Turns[3].AssistantMD)
	}

	// Turn 5 starts a slow turn, then user sends mode="interrupt": must send
	// control_request: interrupt, let Claude ack cleanly, keep the SAME warm PID alive,
	// and execute Turn 6 cleanly without dying!
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "SLOW_INTERRUPT_ME", Mode: "send"}); err != nil {
		t.Fatalf("SendMessage Turn 5: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := runner.GetThread(ctx, machine, td.ID)
		if len(cur.Turns) == 5 && len(cur.Turns[4].Steps) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "AFTER_INTERRUPT", Mode: "interrupt"}); err != nil {
		t.Fatalf("SendMessage Interrupt: %v", err)
	}
	t6 := waitIdle(6)
	if !strings.Contains(t6.Turns[5].AssistantMD, pidPrefix+" ECHO=AFTER_INTERRUPT") {
		t.Fatalf("Graceful Interrupt should preserve warm Claude PID (%s), got %q", pidPrefix, t6.Turns[5].AssistantMD)
	}
}

// TestDelegatedSubagentApprovalBubblingAndCascadeDelete verifies DECISIONS I-2645:
//  1. A delegated subagent requesting a tool_exec approval bubbles it up to its parent
//     thread (parent flips to needs_you and GetThread returns the approval tagged with
//     SubagentThreadID + SubagentRole).
//  2. Resolving that approval via ResolveToolApproval unblocks the child subagent and
//     clears needs_you on the parent.
//  3. Deleting the parent thread cascades deletion to its delegated child subagent.
func TestDelegatedSubagentApprovalBubblingAndCascadeDelete(t *testing.T) {
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	broker := NewEventBroker()
	fleet := NewFleetManager(repoDir, homeDir, false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(homeDir), broker, false)
	t.Cleanup(runner.Close)

	ctx := context.Background()
	machine := fleet.LocalSlug()

	parent, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:      "Parent Orchestrator",
		Agent:      AgentClaude,
		AccessMode: AccessSupervised,
		Worktree:   repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread parent: %v", err)
	}
	child, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:          "Review auth middleware",
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "reviewer",
		Agent:          AgentCodex,
		AccessMode:     AccessSupervised,
		Worktree:       repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread child subagent: %v", err)
	}
	if !child.IsSubagent || child.ParentThreadID != parent.ID || child.SubagentRole != "reviewer" {
		t.Fatalf("expected child subagent metadata, got %+v", child.ThreadSummary)
	}

	// Simulate child subagent requesting a tool_exec approval in a goroutine.
	decCh := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := runner.requestToolExecApproval(
			ctx,
			machine,
			child.ID,
			"turn-child-1",
			"sub-apr-1",
			"Bash",
			json.RawMessage(`{"command":"go test ./..."}`),
			"Run test suite",
		)
		decCh <- dec
	}()

	// Wait for approval to appear bubbled on the parent thread!
	var bubbledID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pDetail, err := runner.GetThread(ctx, machine, parent.ID)
		if err == nil && len(pDetail.PendingApprovals) > 0 {
			ap := pDetail.PendingApprovals[0]
			if ap.SubagentThreadID == child.ID && ap.SubagentRole == "reviewer" && ap.ThreadID == parent.ID {
				bubbledID = ap.ID
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if bubbledID == "" {
		t.Fatalf("expected subagent approval to bubble onto parent thread")
	}

	// Parent summary in ListThreads must reflect BucketNeedsYou.
	threads := runner.ListThreads(ctx, machine, "")
	parentNeedsYou := false
	for _, th := range threads {
		if th.ID == parent.ID && th.Bucket == BucketNeedsYou && th.Status == "needs_you" {
			parentNeedsYou = true
		}
	}
	if !parentNeedsYou {
		t.Fatalf("expected parent thread in ListThreads to be needs_you while child awaits approval, got %+v", threads)
	}
	// ActiveCounts must count the bubbled approval ONCE (on the parent), not twice.
	_, needsYouCount, _ := runner.ActiveCounts(ctx)
	if needsYouCount != 1 {
		t.Fatalf("expected ActiveCounts needsYou=1 (no double count for bubbled subagent approval), got %d", needsYouCount)
	}

	// Resolving the bubbled approval must unblock the child subagent!
	if _, err := runner.ResolveToolApproval(machine, bubbledID, "allow_once"); err != nil {
		t.Fatalf("ResolveToolApproval: %v", err)
	}
	select {
	case dec := <-decCh:
		if !dec.Allow {
			t.Fatalf("expected child approval to be granted, got %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child subagent did not unblock after parent resolved bubbled approval")
	}

	// Deleting parent must cascade delete child subagent.
	if err := runner.DeleteThread(ctx, machine, parent.ID); err != nil {
		t.Fatalf("DeleteThread parent: %v", err)
	}
	if _, err := runner.GetThread(ctx, machine, child.ID); err == nil {
		t.Fatalf("expected child subagent %s to be deleted when parent was deleted", child.ID)
	}
}

// TestRepairClaudeSessionJSONLTail verifies surgical crash/OOM recovery on
// Claude Code session JSONL files so cold `--resume` keeps prior context and
// prompt cache instead of failing on a truncated line or dangling tool_use.
func TestRepairClaudeSessionJSONLTail(t *testing.T) {
	homeDir := t.TempDir()
	workDir := filepath.Join(homeDir, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	writeSession := func(sid, content string) string {
		t.Helper()
		p := claudeSessionJSONLPath(homeDir, workDir, sid)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir proj dir: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write jsonl: %v", err)
		}
		return p
	}

	validHead := "{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n" +
		"{\"type\":\"assistant\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"hello\"}]}}\n"

	// 1. Clean transcript must not be modified.
	pClean := writeSession("sess-clean-1", validHead)
	if repairClaudeSessionJSONLTail(homeDir, workDir, "sess-clean-1") {
		t.Fatal("expected clean JSONL not to be modified")
	}
	gotClean, _ := os.ReadFile(pClean)
	if string(gotClean) != validHead {
		t.Fatalf("clean JSONL mutated: %q", string(gotClean))
	}

	// 2. Truncated trailing JSON line must be trimmed while preserving validHead.
	pTrunc := writeSession("sess-trunc-1", validHead+"{\"type\":\"assistant\",\"message\":{\"role\":\"ass")
	if !repairClaudeSessionJSONLTail(homeDir, workDir, "sess-trunc-1") {
		t.Fatal("expected truncated trailing JSON line to be repaired")
	}
	gotTrunc, _ := os.ReadFile(pTrunc)
	if string(gotTrunc) != validHead {
		t.Fatalf("truncated JSONL mismatch: got %q, want %q", string(gotTrunc), validHead)
	}

	// 3. Dangling assistant tool_use at EOF (no subsequent tool_result) must be trimmed.
	dangling := "{\"type\":\"assistant\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"Bash\"}]}}\n"
	pDangle := writeSession("sess-dangle-1", validHead+dangling)
	if !repairClaudeSessionJSONLTail(homeDir, workDir, "sess-dangle-1") {
		t.Fatal("expected dangling tool_use line to be repaired")
	}
	gotDangle, _ := os.ReadFile(pDangle)
	if string(gotDangle) != validHead {
		t.Fatalf("dangling tool_use repair mismatch: got %q, want %q", string(gotDangle), validHead)
	}
}

// A command that runs when the person steers finishes in the turn that
// started it: its output shows and it stops reading as running.
func TestSteeredTurnKeepsItsCommandsResult(t *testing.T) {
	srv := NewServer(Config{Mode: "dev", HomeDir: t.TempDir(), ThreadsDir: t.TempDir(), NoGuestdRelay: true})
	defer srv.Close()
	r, local := srv.runner, srv.fleet.LocalSlug()
	td, err := r.CreateThread(context.Background(), local, CreateThreadRequest{Title: "Steer", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(local, td.ID)
	r.mu.Lock()
	r.managed[k].Turns = []Turn{
		{ID: "t1", Steps: []ToolStep{{ID: "cmd", Kind: "bash", Status: "running"}, {ID: "done", Kind: "bash", Status: "ok", Output: "kept"}}},
		{ID: "t2", Streaming: true},
	}
	act := &activeRun{turnID: "t2"}
	act.addOwnedTurn("t1")
	r.active[k] = act
	r.mu.Unlock()

	r.emitStep(local, td.ID, "t1", ToolStep{ID: "cmd", Kind: "bash", Status: "ok", Output: "hey"})
	r.emitStep(local, td.ID, "t1", ToolStep{ID: "done", Kind: "bash", Status: "error", Output: "late"})

	r.mu.Lock()
	steps := append([]ToolStep(nil), r.managed[k].Turns[0].Steps...)
	delete(r.active, k)
	r.mu.Unlock()
	if steps[0].Status != "ok" || steps[0].Output != "hey" {
		t.Fatalf("the command after the steer: %+v", steps[0])
	}
	if steps[1].Status != "ok" || steps[1].Output != "kept" {
		t.Fatalf("a finished command changed: %+v", steps[1])
	}
}

// A command shows what it printed, never its description. The fake sends what
// Claude Code 2.1.332 sent for a command in the foreground that a steer
// arrived beside, and for one started in the background.
func TestACommandShowsItsOutputAndNotItsDescription(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "task.output")
	script := `#!/usr/bin/env python3
import json, sys
OUT = ` + strconv.Quote(outFile) + `
def emit(o):
    o["session_id"] = "sess-out"
    print(json.dumps(o), flush=True)
def bash(i, d, bg):
    emit({"type": "assistant", "message": {"id": "m-" + i, "content": [{"type": "tool_use", "id": i, "name": "Bash", "input": {"command": "sleep 1 && echo x", "description": d}}]}})
    emit({"type": "system", "subtype": "task_started", "task_id": "task-" + i, "tool_use_id": i, "description": d, "is_backgrounded": bg, "task_type": "local_bash"})
def result(i, text, **extra):
    emit(dict({"type": "user", "message": {"role": "user", "content": [{"tool_use_id": i, "type": "tool_result", "content": text, "is_error": False}]}}, **extra))
n = 0
for raw in sys.stdin:
    msg = json.loads(raw)
    if msg.get("type") != "user":
        continue
    n += 1
    if n == 1:
        bash("fg", "Sleep then echo hey2", False)
        continue
    emit({"type": "system", "subtype": "task_notification", "task_id": "task-fg", "tool_use_id": "fg", "status": "completed", "output_file": "", "summary": "Sleep then echo hey2"})
    result("fg", "hey2", tool_use_result={"stdout": "hey2"})
    bash("bg", "Sleep then echo hey3", True)
    result("bg", "Command running in background with ID: task-bg. Output is being written to: " + OUT, tool_use_result={"stdout": "", "backgroundTaskId": "task-bg"})
    open(OUT, "w").write("hey3\n")
    emit({"type": "system", "subtype": "task_notification", "task_id": "task-bg", "tool_use_id": "bg", "status": "completed", "output_file": OUT, "summary": "Background command \"Sleep then echo hey3\" completed (exit code 0)"})
    emit({"type": "assistant", "message": {"id": "m-end", "content": [{"type": "text", "text": "both ran"}]}})
    emit({"type": "result", "is_error": False, "result": "both ran"})
`
	installFakePersistentClaude(t, script)
	repoDir, homeDir := t.TempDir(), t.TempDir()
	broker := NewEventBroker()
	fleet := NewFleetManager(repoDir, homeDir, false, broker)
	runner := NewThreadRunner(fleet, NewGovernanceManager(fleet.LocalSlug(), false, broker), NewTranscriptScanner(homeDir), broker, false)
	t.Cleanup(runner.Close)
	ctx, machine := context.Background(), fleet.LocalSlug()
	td, err := runner.CreateThread(ctx, machine, CreateThreadRequest{Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir, Prompt: "run both"})
	if err != nil {
		t.Fatal(err)
	}
	get := func() ThreadDetail {
		t.Helper()
		d, err := runner.GetThread(ctx, machine, td.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for deadline := time.Now().Add(5 * time.Second); len(get().Turns[0].Steps) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
	}
	if _, err := runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: "and this", Mode: "steer"}); err != nil {
		t.Fatal(err)
	}
	waitForRunnerThreadIdle(t, runner, machine, td.ID, 10*time.Second)
	steps := get().Turns[0].Steps
	if len(steps) != 1 || steps[0].Status != "ok" || steps[0].Output != "hey2" {
		t.Fatalf("the command beside the steer: %+v", steps)
	}
	later := get().Turns[1].Steps
	if len(later) != 1 || later[0].Status != "ok" || later[0].Output != "hey3" {
		t.Fatalf("the command in the background: %+v", later)
	}
}
