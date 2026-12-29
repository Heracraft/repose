package workspace

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

func TestGoalRuntimeAuthoritativeLeasesAndReactiveSSE(t *testing.T) {
	g := newGoalRig(t, "ok", "steered", "ok")
	events, unsub := g.srv.broker.Subscribe()
	defer unsub()

	lead := g.startGoal("Ship authoritative goal runtime")
	g.goal("PUT", "/goals/"+lead+"/steps", PutGoalStepsRequest{
		Now:   "Dispatching worker",
		Steps: []GoalStepInput{{Title: "Implement runtime", State: "doing"}},
	})

	worker := g.spawn(lead)
	// Start worker turn that waits until steered while lead stays idle.
	g.deliver(worker, lead, "build the runtime")
	g.c.hanging()

	runningGoal := g.goal("GET", "/goals/"+lead, nil)
	if runningGoal.Runtime == nil || runningGoal.Runtime.Phase != GoalPhaseRunning {
		t.Fatalf("expected phase=running while worker works and lead is idle, got %+v", runningGoal.Runtime)
	}
	if runningGoal.Runtime.WorkingCount != 1 {
		t.Fatalf("expected working_count=1, got %d", runningGoal.Runtime.WorkingCount)
	}
	if !slices.ContainsFunc(runningGoal.Runtime.Leases, func(l GoalLease) bool {
		return l.ThreadID == worker && l.Kind == "execution"
	}) {
		t.Fatalf("expected execution lease for worker %s, got %+v", worker, runningGoal.Runtime.Leases)
	}

	// Persisted goal JSON on disk must never contain runtime.
	raw, err := os.ReadFile(filepath.Join(g.dir, "threads", goalsDirName, lead+".json"))
	if err != nil {
		t.Fatalf("read persisted goal: %v", err)
	}
	if strings.Contains(string(raw), `"runtime"`) {
		t.Fatalf("persisted goal JSON must not contain runtime: %s", string(raw))
	}

	// Let steered worker finish cleanly.
	if code, out := g.call("POST", "/threads/"+worker+"/messages", SendMessageRequest{Text: "finish up", Mode: "steer"}); code != http.StatusOK {
		t.Fatalf("steer worker: %d %s", code, out["error"])
	}
	g.idle(worker)

	// Reactive goal.updated events should have observed running -> 0 active workers.
	sawRunning := false
	sawPostWorker := false
	drainDeadline := time.After(2 * time.Second)
	for !sawRunning || !sawPostWorker {
		select {
		case ev := <-events:
			if ev.Type != "goal.updated" || ev.ThreadID != lead {
				continue
			}
			b, _ := json.Marshal(ev.Payload)
			var evGoal Goal
			if json.Unmarshal(b, &evGoal) == nil && evGoal.Runtime != nil {
				if evGoal.Runtime.Phase == GoalPhaseRunning && evGoal.Runtime.WorkingCount > 0 {
					sawRunning = true
				}
				if sawRunning && evGoal.Runtime.WorkingCount == 0 {
					sawPostWorker = true
				}
			}
		case <-drainDeadline:
			t.Fatalf("did not observe reactive goal.updated transitions: sawRunning=%v sawPostWorker=%v", sawRunning, sawPostWorker)
		}
	}
}

func TestGoalWakeIdempotentLeaseAware(t *testing.T) {
	g := newGoalRig(t, "ok", "hang", "ok")
	lead := g.startGoal("Verify lease-aware wake")
	g.goal("PUT", "/goals/"+lead+"/steps", PutGoalStepsRequest{
		Now:   "Working",
		Steps: []GoalStepInput{{Title: "Do work", State: "doing"}},
	})

	worker := g.spawn(lead)
	g.deliver(worker, lead, "start working")
	g.c.hanging()

	turnsBefore := len(g.thread(lead).Turns)
	code, out := g.call("POST", "/goals/"+lead+"/wake", nil)
	if code != http.StatusOK {
		t.Fatalf("wake while running: %d %s", code, out["error"])
	}
	var status string
	_ = json.Unmarshal(out["status"], &status)
	if status != "already_running" {
		t.Fatalf("expected status=already_running, got %q", status)
	}
	if got := len(g.thread(lead).Turns); got != turnsBefore {
		t.Fatalf("wake while worker running must not start a lead turn: before=%d after=%d", turnsBefore, got)
	}

	// Cancel worker so 0 leases remain while step is still doing.
	if _, err := g.srv.runner.CancelTurn(context.Background(), g.m, worker); err != nil {
		t.Fatalf("cancel worker: %v", err)
	}
	g.idle(worker)

	// Paused goal refuses wake cleanly.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	code, out = g.call("POST", "/goals/"+lead+"/wake", nil)
	if code != http.StatusOK {
		t.Fatalf("wake while paused: %d", code)
	}
	_ = json.Unmarshal(out["status"], &status)
	if status != "paused" {
		t.Fatalf("expected status=paused, got %q", status)
	}

	// Resume so goal is truly stalled (0 leases, open step).
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	code, out = g.call("POST", "/goals/"+lead+"/wake", nil)
	if code != http.StatusOK {
		t.Fatalf("wake when stalled: %d %s", code, out["error"])
	}
	_ = json.Unmarshal(out["status"], &status)
	if status != "woken" {
		t.Fatalf("expected status=woken, got %q", status)
	}
	g.idle(lead)
	leadTD := g.thread(lead)
	if len(leadTD.Turns) != turnsBefore+1 {
		t.Fatalf("expected lead turn count %d, got %d", turnsBefore+1, len(leadTD.Turns))
	}
	lastTurn := leadTD.Turns[len(leadTD.Turns)-1]
	if lastTurn.SystemNote != goalNudgeNote {
		t.Fatalf("expected daemon system note %q, got %q (prompt=%q)", goalNudgeNote, lastTurn.SystemNote, lastTurn.Prompt)
	}
	if lastTurn.Prompt != "" {
		t.Fatalf("wake should not inject raw user prompt text, got %q", lastTurn.Prompt)
	}
}

func TestGoalDrainVsHardStopAll(t *testing.T) {
	g := newGoalRig(t, "ok", "steered", "hang")
	lead := g.startGoal("Drain vs stop all")
	g.goal("PUT", "/goals/"+lead+"/steps", PutGoalStepsRequest{
		Now:   "Running",
		Steps: []GoalStepInput{{Title: "Step A", State: "doing"}},
	})

	w1 := g.spawn(lead)
	g.deliver(w1, lead, "run drainable work")
	g.c.hanging()

	// 1. Drain pause -> phase is draining while worker finishes, then held.
	draining := g.goal("POST", "/goals/"+lead+"/pause", map[string]string{"mode": "drain"})
	if draining.Runtime == nil || draining.Runtime.Phase != GoalPhaseDraining || draining.Runtime.DrainingCount != 1 {
		t.Fatalf("expected phase=draining with draining_count=1, got %+v", draining.Runtime)
	}
	// Finish steered w1 cleanly.
	if code, out := g.call("POST", "/threads/"+w1+"/messages", SendMessageRequest{Text: "wrap up", Mode: "steer"}); code != http.StatusOK {
		t.Fatalf("steer w1: %d %s", code, out["error"])
	}
	g.idle(w1)
	held := g.goal("GET", "/goals/"+lead, nil)
	if held.Runtime == nil || held.Runtime.Phase != GoalPhaseHeld || held.Runtime.HeldBy != goalHoldPaused {
		t.Fatalf("expected phase=held (paused) after drain finished, got %+v", held.Runtime)
	}

	// 2. Resume and start long-running worker, then hard Stop all now.
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	_ = os.Remove(filepath.Join(g.c.dir, "hang"))
	w2 := g.spawn(lead)
	g.deliver(w2, lead, "run cancellable work")
	g.c.hanging()

	code, out := g.call("POST", "/goals/"+lead+"/stop", nil)
	if code != http.StatusOK {
		t.Fatalf("stop all: %d %s", code, out["error"])
	}
	var stoppedIDs []string
	_ = json.Unmarshal(out["stopped_threads"], &stoppedIDs)
	if !slices.Contains(stoppedIDs, w2) {
		t.Fatalf("expected stopped_threads to include %s, got %v", w2, stoppedIDs)
	}
	var stoppedGoal Goal
	_ = json.Unmarshal(out["goal"], &stoppedGoal)
	if stoppedGoal.Runtime == nil || stoppedGoal.Runtime.Phase != GoalPhaseHeld || stoppedGoal.Runtime.WorkingCount != 0 {
		t.Fatalf("expected phase=held with working_count=0 after hard stop, got %+v", stoppedGoal.Runtime)
	}
}

func TestGoalWaveBarrierAndEmptyRelayWakeSuppression(t *testing.T) {
	g := newGoalRig(t, "ok", "ok", "ok", "ok")
	lead := g.startGoal("Parallel wave test")
	w1 := g.spawn(lead)
	w2 := g.spawn(lead)

	// Arm wave barrier waiting on w1 and w2.
	armed := g.goal("POST", "/goals/"+lead+"/wave", SetGoalWaveRequest{
		WaitFor: []string{w1, w2},
		Label:   "Wave 1 builders",
		WakeOn:  "all_done",
	})
	if armed.Runtime == nil || armed.Runtime.Wave == nil || len(armed.Runtime.Wave.WaitFor) != 2 {
		t.Fatalf("expected wave barrier with 2 workers, got %+v", armed.Runtime)
	}

	turnsBefore := len(g.thread(lead).Turns)

	// w1 finishes and reports to lead -> buffered, lead NOT woken!
	g.deliver(lead, w1, "w1 built the parser cleanly")
	afterW1 := g.goal("GET", "/goals/"+lead, nil)
	if len(g.thread(lead).Turns) != turnsBefore {
		t.Fatalf("w1 report should be buffered without waking lead: turns before=%d after=%d", turnsBefore, len(g.thread(lead).Turns))
	}
	if afterW1.Runtime == nil || afterW1.Runtime.Wave == nil || !slices.Contains(afterW1.Runtime.Wave.DoneIDs, w1) {
		t.Fatalf("expected wave done_ids to include %s, got %+v", w1, afterW1.Runtime)
	}

	// w2 finishes and reports to lead -> wave releases and wakes lead ONCE with both reports!
	g.deliver(lead, w2, "w2 built the renderer cleanly")
	g.idle(lead)
	afterW2 := g.goal("GET", "/goals/"+lead, nil)
	if afterW2.Runtime == nil || afterW2.Runtime.Wave != nil {
		t.Fatalf("expected wave to clear after release, got %+v", afterW2.Runtime)
	}
	leadTD := g.thread(lead)
	if len(leadTD.Turns) != turnsBefore+1 {
		t.Fatalf("expected exactly one consolidated wake turn, before=%d after=%d", turnsBefore, len(leadTD.Turns))
	}
	prompt := leadTD.Turns[len(leadTD.Turns)-1].Prompt
	if !strings.Contains(prompt, "Wave complete: Wave 1 builders") || !strings.Contains(prompt, "w1 built the parser") || !strings.Contains(prompt, "w2 built the renderer") {
		t.Fatalf("consolidated wave prompt missing expected reports: %q", prompt)
	}

	// Test spurious from_id="relay" turn_ended wake with empty FromThreadID:
	// Run a turn on w1 and deliver a direct report to lead so reportedToLead records it.
	g.deliver(w1, lead, "small follow-up")
	g.idle(w1)
	g.deliver(lead, w1, "follow-up report from w1")
	g.idle(lead)
	turnsBeforeRelayWake := len(g.thread(lead).Turns)

	// Simulate guestd relay sending a turn_ended wake with FromID="relay", FromThreadID="" mentioning w1's peer ID.
	rec := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
		ThreadID: lead,
		FromID:   "relay",
		FromName: "relay",
		IsWake:   true,
		WakeKind: relay.KindTurnEnded,
		Text:     "Worker " + wsPeerID(w1) + " finished its turn.",
		MsgID:    "m-relay-dup",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("relay wake deliver: %d %s", rec.Code, rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if got := len(g.thread(lead).Turns); got != turnsBeforeRelayWake {
		t.Fatalf("redundant from_id=relay turn_ended wake should be suppressed: before=%d after=%d", turnsBeforeRelayWake, got)
	}
}

func TestGoalPolicyEnvelopeEnforcement(t *testing.T) {
	g := newGoalRig(t, "ok", "ok")
	pol := &GoalPolicy{
		BlockBrowserBridge: true,
		BlockGitPush:       true,
		WorktreesOnly:      true,
		BaseBranch:         "main",
	}
	goal := g.goal("POST", "/goals", StartGoalRequest{
		Text:   "Enforce policy envelope",
		Agent:  AgentClaude,
		Policy: pol,
	})
	g.idle(goal.LeadThreadID)
	if goal.Policy == nil || !goal.Policy.BlockBrowserBridge || !goal.Policy.BlockGitPush || !goal.Policy.WorktreesOnly || goal.Policy.BaseBranch != "main" {
		t.Fatalf("policy not preserved on goal: %+v", goal.Policy)
	}

	// Verify daemon injects policy environment variables into lead and workers.
	g.srv.runner.mu.Lock()
	leadTD := g.srv.runner.managed[threadKey(g.m, goal.LeadThreadID)]
	env := g.srv.runner.threadExtraEnvLocked(leadTD, goal.LeadThreadID)
	g.srv.runner.mu.Unlock()
	for _, want := range []string{
		"REPOSE_DISABLE_BROWSER_BRIDGE=1",
		"REPOSE_BLOCK_GIT_PUSH=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=remote.origin.pushurl",
		"GIT_CONFIG_VALUE_0=DISABLED_BY_GOAL_POLICY",
		"REPOSE_GOAL_WORKTREES_ONLY=1",
		"REPOSE_GOAL_BASE_BRANCH=main",
	} {
		if !slices.Contains(env, want) {
			t.Fatalf("expected env %q in %v", want, env)
		}
	}

	// Invalid base_branch is rejected cleanly on PATCH.
	code, _ := g.call("PATCH", "/goals/"+goal.LeadThreadID, map[string]any{
		"policy": map[string]any{"base_branch": "--bad-branch"},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid base_branch, got %d", code)
	}

	// Live update clears BlockGitPush and keeps BlockBrowserBridge.
	updated := g.goal("PATCH", "/goals/"+goal.LeadThreadID, map[string]any{
		"policy": map[string]any{"block_browser_bridge": true, "block_git_push": false},
	})
	if updated.Policy == nil || !updated.Policy.BlockBrowserBridge || updated.Policy.BlockGitPush {
		t.Fatalf("expected updated policy, got %+v", updated.Policy)
	}
}

func TestGoalBlackboardRotationAndDaemonChecks(t *testing.T) {
	g := newGoalRig(t, "ok", "ok")
	lead := g.startGoal("Ship checks and blackboard rotation")
	g.goal("PUT", "/goals/"+lead+"/steps", PutGoalStepsRequest{
		Now:   "Verifying",
		Steps: []GoalStepInput{{Title: "Run verification", State: "doing"}},
	})

	// 1. Run a passing daemon check.
	code, out := g.call("POST", "/goals/"+lead+"/checks/run", RunGoalCheckRequest{
		Name:    "Unit tests",
		Command: "echo 'all 42 tests passed'",
	})
	if code != http.StatusOK {
		t.Fatalf("check pass: %d %s", code, out["error"])
	}
	var chk GoalCheck
	_ = json.Unmarshal(out["check"], &chk)
	if chk.Status != "pass" || chk.ExitCode != 0 || !strings.Contains(chk.Summary, "all 42 tests passed") {
		t.Fatalf("unexpected passing check: %+v", chk)
	}

	// 2. Run a failing daemon check.
	code, out = g.call("POST", "/goals/"+lead+"/checks/run", RunGoalCheckRequest{
		Name:    "Lint",
		Command: "echo 'unused var foo' >&2; exit 3",
	})
	if code != http.StatusOK {
		t.Fatalf("check fail: %d %s", code, out["error"])
	}
	_ = json.Unmarshal(out["check"], &chk)
	if chk.Status != "fail" || chk.ExitCode != 3 || !strings.Contains(chk.Summary, "unused var foo") {
		t.Fatalf("unexpected failing check: %+v", chk)
	}

	// Verify checks are persisted on the goal.
	cur := g.goal("GET", "/goals/"+lead, nil)
	if len(cur.Checks) != 2 {
		t.Fatalf("expected 2 checks on goal, got %d", len(cur.Checks))
	}

	// 3. Rotate conductor with Blackboard handoff and wake.
	rotated := g.goal("POST", "/goals/"+lead+"/rotate", RotateGoalConductorRequest{
		Note: "Fix unused var foo then run finish",
		Wake: true,
	})
	g.idle(lead)
	if rotated.Runtime == nil || rotated.Runtime.WaveRotations != 1 {
		t.Fatalf("expected wave_rotations=1, got %+v", rotated.Runtime)
	}
	// Verify the rotated prompt sent to the CLI contained the Blackboard snapshot (call 1 is the second turn).
	lastPrompt := g.c.call(1).Text
	for _, want := range []string{
		"Conductor context reset (wave rotation #1)",
		"Ship checks and blackboard rotation",
		"Fix unused var foo then run finish",
		"Unit tests",
		"Lint",
	} {
		if !strings.Contains(lastPrompt, want) {
			t.Fatalf("expected Blackboard prompt to contain %q, got:\n%s", want, lastPrompt)
		}
	}

	// Verify ContextTokens was reset without losing turn history.
	td, err := g.srv.runner.GetThread(context.Background(), g.m, lead)
	if err != nil {
		t.Fatal(err)
	}
	if len(td.Turns) < 2 {
		t.Fatalf("expected UI turns preserved across rotation, got %d", len(td.Turns))
	}
}
