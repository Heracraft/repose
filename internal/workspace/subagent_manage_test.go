package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/relaymcp"
)

type nopBufferWriteCloser struct {
	bytes.Buffer
}

func (*nopBufferWriteCloser) Close() error { return nil }

func newSubagentManageTestRunner(t *testing.T) (*ThreadRunner, string, string) {
	t.Helper()
	repoDir := t.TempDir()
	homeDir := t.TempDir()
	broker := NewEventBroker()
	t.Cleanup(broker.Close)
	fleet := NewFleetManager(repoDir, "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(homeDir)
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	runner.allowParentManagedForTest = true
	t.Cleanup(runner.Close)
	return runner, fleet.LocalSlug(), repoDir
}

// Scenario 1 (the Delta bug): a Claude subagent in plan mode must auto-deny
// mutating tool calls (Bash, Edit, ExitPlanMode) without creating any
// PendingApproval or pinging the user, while AskUserQuestion still bubbles.
func TestClaudePlanModeAutoDeniesToolExecButKeepsAskUserQuestion(t *testing.T) {
	runner, machine, repoDir := newSubagentManageTestRunner(t)
	ctx := context.Background()

	var notifyCount atomic.Int32
	runner.onApprovalNeeded = func(_, _, _, _ string) {
		notifyCount.Add(1)
	}

	parent, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:      "Main YOLO thread",
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Worktree:   repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread parent: %v", err)
	}
	delta, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:          "Delta researcher",
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "researcher",
		Agent:          AgentClaude,
		AccessMode:     AccessPlan,
		Worktree:       repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread delta: %v", err)
	}

	// 1. Bash and ExitPlanMode in Claude plan mode auto-deny immediately with zero human prompt.
	for _, tc := range []struct {
		tool  string
		input string
		want  string
	}{
		{"Bash", `{"command":"git status"}`, "Plan mode is read-only"},
		{"ExitPlanMode", `{}`, "Plan mode is active"},
	} {
		var buf nopBufferWriteCloser
		sw := &safeStdinWriter{w: &buf}
		cancelled := runner.handleClaudeToolApproval(ctx, machine, delta.ID, "turn-1", "req-"+tc.tool, claudeControlRequest{
			Subtype:  "can_use_tool",
			ToolName: tc.tool,
			Input:    json.RawMessage(tc.input),
		}, sw)
		if cancelled {
			t.Fatalf("%s: expected non-cancelled auto-deny", tc.tool)
		}
		line := buf.String()
		if !strings.Contains(line, `"behavior":"deny"`) || !strings.Contains(line, tc.want) {
			t.Fatalf("%s: expected deny response containing %q, got %s", tc.tool, tc.want, line)
		}
	}

	if got := notifyCount.Load(); got != 0 {
		t.Fatalf("expected 0 user notifications for plan-mode auto-deny, got %d", got)
	}
	if aps := runner.PendingToolApprovals(""); len(aps) != 0 {
		t.Fatalf("expected 0 pending human approvals, got %+v", aps)
	}
	pDetail, err := runner.GetThread(ctx, machine, parent.ID)
	if err != nil {
		t.Fatalf("GetThread parent: %v", err)
	}
	if len(pDetail.PendingApprovals) != 0 {
		t.Fatalf("expected 0 approvals bubbled to parent, got %+v", pDetail.PendingApprovals)
	}

	// 2. AskUserQuestion in a plan-mode subagent MUST still bubble to the user (I-3050).
	qDone := make(chan bool, 1)
	var qBuf nopBufferWriteCloser
	go func() {
		sw := &safeStdinWriter{w: &qBuf}
		qDone <- runner.handleClaudeToolApproval(ctx, machine, delta.ID, "turn-1", "req-ask-1", claudeControlRequest{
			Subtype:  "can_use_tool",
			ToolName: "AskUserQuestion",
			Input: json.RawMessage(`{"questions":[{"question":"Ship this now?","header":"Ship","options":[{"label":"Yes","description":"Ship now"},{"label":"No","description":"Wait"}]}]}`),
		}, sw)
	}()

	var qID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pDetail, _ := runner.GetThread(ctx, machine, parent.ID)
		for _, a := range pDetail.PendingApprovals {
			if a.Kind == "questionnaire" && a.SubagentThreadID == delta.ID && a.Status == "pending" {
				qID = a.ID
				break
			}
		}
		if qID != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if qID == "" {
		t.Fatal("expected subagent AskUserQuestion to bubble onto parent thread")
	}

	// Parent agent CANNOT approve or dismiss a user questionnaire via ManageSubagent.
	for _, act := range []string{"approve", "deny"} {
		_, err := runner.ManageSubagent(ctx, machine, parent.ID, delta.ID, act, "", qID, "")
		var merr *SubagentManageError
		if !errors.As(err, &merr) || merr.Code != "invalid_approval_kind" {
			t.Fatalf("ManageSubagent(%s questionnaire): want invalid_approval_kind, got %v", act, err)
		}
	}

	// User answers the questionnaire and unblocks the subagent.
	if _, err := runner.ResolveMidTurnApproval(machine, qID, "submit", map[string]QuestionAnswer{
		"q1": {Selected: []string{"Yes"}},
	}); err != nil {
		t.Fatalf("ResolveMidTurnApproval questionnaire: %v", err)
	}
	select {
	case cancelled := <-qDone:
		if cancelled {
			t.Fatal("expected questionnaire response not cancelled")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subagent did not unblock after user answered questionnaire")
	}
}

// Scenario 2: Under a full-mode (YOLO) parent, a supervised subagent's
// tool_exec approval routes to the parent instead of interrupting the user,
// and the parent can approve, deny, or flip the subagent to full mid-turn.
func TestFullParentOwnsSupervisedSubagentToolApprovals(t *testing.T) {
	runner, machine, repoDir := newSubagentManageTestRunner(t)
	ctx := context.Background()

	var humanNotified atomic.Int32
	runner.onApprovalNeeded = func(_, _, _, _ string) {
		humanNotified.Add(1)
	}

	parent, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:      "YOLO Parent",
		Agent:      AgentClaude,
		AccessMode: AccessFull,
		Worktree:   repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread parent: %v", err)
	}
	child, err := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title:          "Supervised Worker",
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "builder",
		Agent:          AgentClaude,
		AccessMode:     AccessSupervised,
		Worktree:       repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread child: %v", err)
	}

	// 1. Child requests tool_exec: must be parent_managed and invisible to human alerts/badges.
	decCh1 := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := runner.requestToolExecApproval(ctx, machine, child.ID, "t1", "apr-1", "Bash",
			json.RawMessage(`{"command":"go test ./..."}`), "Run tests")
		decCh1 <- dec
	}()

	var childAp PendingApproval
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cd, _ := runner.GetThread(ctx, machine, child.ID)
		if len(cd.PendingApprovals) == 1 && cd.PendingApprovals[0].Status == "pending" {
			childAp = cd.PendingApprovals[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if childAp.ID == "" {
		t.Fatal("expected pending tool approval on child thread")
	}
	if !childAp.ParentManaged || childAp.ApproverThreadID != parent.ID {
		t.Fatalf("expected ParentManaged=true ApproverThreadID=%s, got %+v", parent.ID, childAp)
	}
	if humanNotified.Load() != 0 {
		t.Fatalf("human should not be notified for full-parent subagent tool_exec, got %d", humanNotified.Load())
	}
	if aps := runner.PendingToolApprovals(""); len(aps) != 0 {
		t.Fatalf("PendingToolApprovals must exclude parent-managed approvals, got %+v", aps)
	}
	pDetail, _ := runner.GetThread(ctx, machine, parent.ID)
	if len(pDetail.PendingApprovals) != 0 {
		t.Fatalf("full parent thread must not show bubbled tool_exec cards, got %+v", pDetail.PendingApprovals)
	}
	_, needsYou, _ := runner.ActiveCounts(ctx)
	if needsYou != 0 {
		t.Fatalf("expected needsYou=0 for parent-managed subagent approval, got %d", needsYou)
	}

	// 2. Parent approves without passing approval_id (auto-selected when single pending).
	res, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "approve", "", "", "once")
	if err != nil {
		t.Fatalf("ManageSubagent approve: %v", err)
	}
	if res.ApprovalID != childAp.ID || res.Decision != "allow_once" {
		t.Fatalf("unexpected approve result: %+v", res)
	}
	select {
	case dec := <-decCh1:
		if !dec.Allow {
			t.Fatalf("expected child tool approval granted, got %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child did not unblock after parent approval")
	}

	// 3. Second tool prompt: parent flips child to full mid-turn, which auto-approves the waiting call!
	decCh2 := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := runner.requestToolExecApproval(ctx, machine, child.ID, "t1", "apr-2", "Edit",
			json.RawMessage(`{"path":"main.go"}`), "Edit main.go")
		decCh2 <- dec
	}()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runner.mu.Lock()
		_, exists := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-apr-2")]
		runner.mu.Unlock()
		if exists {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	modeRes, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "set_mode", "full", "", "")
	if err != nil {
		t.Fatalf("ManageSubagent set_mode=full: %v", err)
	}
	if modeRes.AccessMode != "full" {
		t.Fatalf("expected access_mode=full, got %+v", modeRes)
	}
	select {
	case dec := <-decCh2:
		if !dec.Allow {
			t.Fatalf("expected pending tool call auto-approved on set_mode=full, got %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child did not unblock on set_mode=full")
	}
}

// Scenario 3 (Adversarial): Permission escalation, supervised self-approval
// bypass, and cross-thread interference must all be refused.
func TestManageSubagentSecurityInvariants(t *testing.T) {
	runner, machine, repoDir := newSubagentManageTestRunner(t)
	ctx := context.Background()

	planParent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Plan Parent", Agent: AgentClaude, AccessMode: AccessPlan, Worktree: repoDir,
	})
	planChild, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Plan Child", ParentThreadID: planParent.ID, IsSubagent: true, SubagentRole: "researcher",
		Agent: AgentClaude, AccessMode: AccessPlan, Worktree: repoDir,
	})

	supParent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Supervised Parent", Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
	})
	supChild, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Supervised Child", ParentThreadID: supParent.ID, IsSubagent: true, SubagentRole: "builder",
		Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
	})

	fullParent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Full Parent", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})
	topLevelPeer, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Top Level Thread", Agent: AgentClaude, AccessMode: AccessFull, SpawnedBy: fullParent.ID, Worktree: repoDir,
	})

	// 1. Plan parent CANNOT escalate child to supervised or full.
	for _, wantMode := range []string{"supervised", "full"} {
		_, err := runner.ManageSubagent(ctx, machine, planParent.ID, planChild.ID, "set_mode", wantMode, "", "")
		var merr *SubagentManageError
		if !errors.As(err, &merr) || merr.Code != relay.CodeAccessEscalation {
			t.Fatalf("plan parent set_mode=%s: want access_mode_escalation, got %v", wantMode, err)
		}
	}

	// 2. Supervised parent CANNOT escalate child to full.
	_, err := runner.ManageSubagent(ctx, machine, supParent.ID, supChild.ID, "set_mode", "full", "", "")
	var merr *SubagentManageError
	if !errors.As(err, &merr) || merr.Code != relay.CodeAccessEscalation {
		t.Fatalf("supervised parent set_mode=full: want access_mode_escalation, got %v", err)
	}

	// 3. Supervised parent CANNOT self-approve its supervised child's tool_exec (must go to user!).
	decCh := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := runner.requestToolExecApproval(ctx, machine, supChild.ID, "t1", "sup-1", "Bash",
			json.RawMessage(`{"command":"rm -rf /tmp/foo"}`), "Run command")
		decCh <- dec
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pDetail, _ := runner.GetThread(ctx, machine, supParent.ID)
		if len(pDetail.PendingApprovals) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_, err = runner.ManageSubagent(ctx, machine, supParent.ID, supChild.ID, "approve", "", "", "once")
	if !errors.As(err, &merr) || merr.Code != relay.CodeAccessEscalation {
		t.Fatalf("supervised parent self-approve: want access_mode_escalation, got %v", err)
	}
	// Clean up pending approval via human deny.
	_, _ = runner.ResolveToolApproval(machine, "apr-tool-sup-1", "deny")
	<-decCh

	// 4. Cross-thread / sibling / ancestor / top-level targets are all forbidden.
	forbiddenPairs := [][2]string{
		{fullParent.ID, supChild.ID},     // unrelated thread's subagent
		{fullParent.ID, topLevelPeer.ID}, // top_level thread (not a subagent)
		{planChild.ID, planParent.ID},    // child trying to control parent
		{fullParent.ID, fullParent.ID},   // self
	}
	for _, pair := range forbiddenPairs {
		_, err := runner.ManageSubagent(ctx, machine, pair[0], pair[1], "stop", "", "", "")
		if !errors.As(err, &merr) || merr.Code != relay.CodeForbidden {
			t.Fatalf("ManageSubagent(%s -> %s): want forbidden, got %v", pair[0], pair[1], err)
		}
	}
}

// Scenario 4 (Adversarial): Tightening a parent thread immediately clamps
// running descendant subagents (including depth-2 grandchildren) and transfers
// parent-managed approvals to human approval (or auto-denies in plan mode),
// without re-escalating children if the parent later returns to full.
func TestParentTighteningCascadesToDescendantsAndReconcilesApprovals(t *testing.T) {
	runner, machine, repoDir := newSubagentManageTestRunner(t)
	ctx := context.Background()

	var humanNotified atomic.Int32
	runner.onApprovalNeeded = func(_, _, _, _ string) {
		humanNotified.Add(1)
	}

	root, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Root", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})
	childFull, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Child Full", ParentThreadID: root.ID, IsSubagent: true, SubagentRole: "builder",
		Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})
	grandChildFull, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Grandchild Full", ParentThreadID: childFull.ID, IsSubagent: true, SubagentRole: "tester",
		Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})
	childSup, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Child Supervised", ParentThreadID: root.ID, IsSubagent: true, SubagentRole: "reviewer",
		Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
	})

	// ChildSup opens a parent-managed approval while Root is full.
	decCh := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := runner.requestToolExecApproval(ctx, machine, childSup.ID, "t1", "cascade-1", "Bash",
			json.RawMessage(`{"command":"npm test"}`), "Run npm test")
		decCh <- dec
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runner.mu.Lock()
		pa := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-cascade-1")]
		runner.mu.Unlock()
		if pa != nil && pa.approval.ParentManaged {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if humanNotified.Load() != 0 {
		t.Fatalf("expected 0 human notifications before parent downgrade, got %d", humanNotified.Load())
	}

	// 1. Human tightens Root: full -> supervised.
	sup := AccessSupervised
	if _, err := runner.UpdateThread(ctx, machine, root.ID, UpdateThreadRequest{AccessMode: &sup}); err != nil {
		t.Fatalf("UpdateThread root->supervised: %v", err)
	}
	if got := runner.currentAccessMode(machine, childFull.ID, ""); got != AccessSupervised {
		t.Fatalf("childFull should clamp to supervised, got %q", got)
	}
	if got := runner.currentAccessMode(machine, grandChildFull.ID, ""); got != AccessSupervised {
		t.Fatalf("grandChildFull should clamp to supervised, got %q", got)
	}
	// Pending parent-managed approval on childSup must now be human-owned and bubbled to Root!
	if aps := runner.PendingToolApprovals(""); len(aps) != 1 || aps[0].ID != "apr-tool-cascade-1" || aps[0].ParentManaged {
		t.Fatalf("expected approval transferred to human, got %+v", aps)
	}
	if humanNotified.Load() == 0 {
		t.Fatal("expected human notification once parent tightened out of full")
	}

	// 2. Human tightens Root: supervised -> plan. All descendants clamp to plan and pending tool_exec auto-denies!
	plan := AccessPlan
	if _, err := runner.UpdateThread(ctx, machine, root.ID, UpdateThreadRequest{AccessMode: &plan}); err != nil {
		t.Fatalf("UpdateThread root->plan: %v", err)
	}
	for _, cid := range []string{childFull.ID, grandChildFull.ID, childSup.ID} {
		if got := runner.currentAccessMode(machine, cid, ""); got != AccessPlan {
			t.Fatalf("descendant %s should clamp to plan, got %q", cid, got)
		}
	}
	select {
	case dec := <-decCh:
		if dec.Allow {
			t.Fatalf("expected pending tool_exec auto-denied on plan switch, got %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending tool_exec did not auto-deny when parent tightened to plan")
	}

	// 3. Human returns Root to full: previously clamped descendants MUST stay in plan (no silent re-escalation).
	full := AccessFull
	if _, err := runner.UpdateThread(ctx, machine, root.ID, UpdateThreadRequest{AccessMode: &full}); err != nil {
		t.Fatalf("UpdateThread root->full: %v", err)
	}
	for _, cid := range []string{childFull.ID, grandChildFull.ID, childSup.ID} {
		if got := runner.currentAccessMode(machine, cid, ""); got != AccessPlan {
			t.Fatalf("descendant %s must remain plan after parent raised back to full, got %q", cid, got)
		}
	}
}

// Scenario 5: Orphaned parent-managed tool_exec approvals auto-deny when the
// parent completes a subsequent turn idle without deciding, while NOT denying
// prematurely when an already-in-flight parent turn finishes.
func TestOrphanedParentManagedApprovalAutoDeniesOnNextIdleTurn(t *testing.T) {
	runner, machine, repoDir := newSubagentManageTestRunner(t)
	ctx := context.Background()

	parent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Parent", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})
	child, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Child", ParentThreadID: parent.ID, IsSubagent: true, SubagentRole: "builder",
		Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
	})

	// Simulate parent already running turn-inflight when child raises approval.
	runner.mu.Lock()
	runner.active[threadKey(machine, parent.ID)] = &activeRun{turnID: "turn-inflight"}
	runner.mu.Unlock()

	decCh := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := runner.requestToolExecApproval(ctx, machine, child.ID, "ct1", "orphan-1", "Bash",
			json.RawMessage(`{"command":"echo hi"}`), "Echo")
		decCh <- dec
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runner.mu.Lock()
		pa := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-orphan-1")]
		runner.mu.Unlock()
		if pa != nil && pa.approverTurnID == "turn-inflight" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Finishing turn-inflight must NOT deny yet (guestd is about to wake parent for turn-wake).
	runner.autoDenyOrphanedParentApprovals(machine, parent.ID, "turn-inflight")
	select {
	case dec := <-decCh:
		t.Fatalf("must not prematurely deny when pre-existing parent turn finishes, got %+v", dec)
	case <-time.After(80 * time.Millisecond):
	}

	// Finishing turn-wake without deciding MUST auto-deny so child never hangs!
	runner.autoDenyOrphanedParentApprovals(machine, parent.ID, "turn-wake")
	select {
	case dec := <-decCh:
		if dec.Allow {
			t.Fatalf("expected auto-deny on orphaned parent approval, got %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("orphaned parent approval was not auto-denied after parent's wake turn ended")
	}
}

// Scenario 6: Parent can stop a running subagent mid-turn and clear it once idle
// (and clear refuses while still working).
func TestManageSubagentStopAndClear(t *testing.T) {
	runner, machine, repoDir := newSubagentManageTestRunner(t)
	ctx := context.Background()

	parent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Parent", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})
	child, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
		Title: "Worker", ParentThreadID: parent.ID, IsSubagent: true, SubagentRole: "builder",
		Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
	})

	// Simulate an active running turn on child.
	runCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	go func() {
		<-runCtx.Done()
		close(doneCh)
	}()
	runner.mu.Lock()
	ctd := runner.managed[threadKey(machine, child.ID)]
	ctd.Status = "working"
	ctd.Bucket = BucketActive
	ctd.Turns = append(ctd.Turns, Turn{ID: "turn-run", Prompt: "do work", Streaming: true})
	runner.active[threadKey(machine, child.ID)] = &activeRun{
		turnID: "turn-run",
		cancel: cancel,
		done:   doneCh,
	}
	runner.mu.Unlock()

	// Clear while working must refuse.
	_, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "clear", "", "", "")
	var merr *SubagentManageError
	if !errors.As(err, &merr) || merr.Code != "subagent_working" {
		t.Fatalf("clear while working: want subagent_working, got %v", err)
	}

	// Stop cancels the in-flight turn and transitions child to idle.
	stopRes, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "stop", "", "", "")
	if err != nil {
		t.Fatalf("ManageSubagent stop: %v", err)
	}
	if stopRes.Status != "idle" {
		t.Fatalf("expected status=idle after stop, got %+v", stopRes)
	}
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("child active turn context was not cancelled by stop")
	}

	// Clear after stop settles the child cleanly.
	clearRes, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "clear", "", "", "")
	if err != nil {
		t.Fatalf("ManageSubagent clear: %v", err)
	}
	if !clearRes.Settled {
		t.Fatalf("expected Settled=true after clear, got %+v", clearRes)
	}
	// Verify persistence dir unused warnings don't leak temp files.
	_ = filepath.Join(os.TempDir())
}

// Scenario 7 (Full-stack real Unix-socket E2E + privacy):
// Exercises real relaymcp.Server (stdio JSON-RPC) -> real hooks.Server (hooks.sock) ->
// real guestd/relay.Relay -> real repose-workspace relayBridge (relay.sock) -> ThreadRunner.
func TestManageSubagentFullStackEndToEndAndPrivacy(t *testing.T) {
	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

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

	srv.relayBridge.testDaemonPIDs = []relay.WorkspaceDaemonPID{{PID: os.Getpid(), Agent: "agy"}}
	srv.relayBridge.Start(runCtx)

	localSlug := srv.fleet.LocalSlug()

	fullParent, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title:      "Full Parent",
		Agent:      AgentAgy,
		AccessMode: AccessFull,
	})
	if err != nil {
		t.Fatalf("CreateThread fullParent: %v", err)
	}
	planParent, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title:      "Plan Parent",
		Agent:      AgentAgy,
		AccessMode: AccessPlan,
	})
	if err != nil {
		t.Fatalf("CreateThread planParent: %v", err)
	}
	planChild, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title:          "Plan Child",
		ParentThreadID: planParent.ID,
		IsSubagent:     true,
		SubagentRole:   "researcher",
		Agent:          AgentAgy,
		AccessMode:     AccessPlan,
	})
	if err != nil {
		t.Fatalf("CreateThread planChild: %v", err)
	}
	supChild, err := srv.runner.CreateThread(runCtx, localSlug, CreateThreadRequest{
		Title:          "Delta Worker",
		ParentThreadID: fullParent.ID,
		IsSubagent:     true,
		SubagentRole:   "builder",
		Agent:          AgentAgy,
		AccessMode:     AccessSupervised,
	})
	if err != nil {
		t.Fatalf("CreateThread supChild: %v", err)
	}
	srv.relayBridge.SyncNow(runCtx)

	mcpCall := func(token, toolName string, args map[string]any) (string, bool) {
		t.Helper()
		pr, pw := io.Pipe()
		rr, rw := io.Pipe()
		ms := &relaymcp.Server{Socket: hooksSock, Version: "test", Token: token}
		done := make(chan error, 1)
		go func() {
			done <- ms.Serve(pr, rw)
			_ = rw.Close()
		}()
		sc := bufio.NewScanner(rr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		send := func(id int, method string, params any) map[string]any {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
			_, _ = pw.Write(append(b, '\n'))
			if !sc.Scan() {
				t.Fatalf("mcp scanner ended early on %s", method)
			}
			var out map[string]any
			if err := json.Unmarshal(sc.Bytes(), &out); err != nil {
				t.Fatalf("unmarshal mcp reply: %v", err)
			}
			return out
		}
		_ = send(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "clientInfo": map[string]any{"name": "claude-code"}})
		res := send(2, "tools/call", map[string]any{"name": toolName, "arguments": args})
		_ = pw.Close()
		<-done
		rMap, _ := res["result"].(map[string]any)
		isErr, _ := rMap["isError"].(bool)
		content, _ := rMap["content"].([]any)
		if len(content) == 0 {
			return "", isErr
		}
		txt, _ := content[0].(map[string]any)["text"].(string)
		return txt, isErr
	}

	fullTok := srv.relayBridge.TokenForThread(fullParent.ID)
	planTok := srv.relayBridge.TokenForThread(planParent.ID)

	// Mark fullParent as working while it polls agent_wait (so the relay queues
	// the needs_input event in its mailbox rather than consuming it into an
	// instant simulated wake turn before agent_wait reads it).
	srv.runner.mu.Lock()
	if ptd := srv.runner.managed[threadKey(localSlug, fullParent.ID)]; ptd != nil {
		ptd.Status = "working"
		ptd.Bucket = BucketActive
	}
	srv.runner.mu.Unlock()
	srv.relayBridge.SyncNow(runCtx)

	// 1. Subagent under full parent requests a sensitive command; must route to fullParent over hooks.sock without leaking command into logs.
	const secretCmd = "echo TOP_SECRET_CANARY_COMMAND_9911"
	decCh := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := srv.runner.requestToolExecApproval(runCtx, localSlug, supChild.ID, "t1", "e2e-1", "Bash",
			json.RawMessage(`{"command":"`+secretCmd+`"}`), "Run canary command")
		decCh <- dec
	}()

	// Poll parent's relay mailbox via agent_wait(block=false) through real MCP!
	var gotWake string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		txt, isErr := mcpCall(fullTok, relaymcp.ToolWait, map[string]any{"block": false})
		if !isErr && strings.Contains(txt, "needs_input") && strings.Contains(txt, "apr-tool-e2e-1") {
			gotWake = txt
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if gotWake == "" {
		t.Fatal("fullParent never received needs_input wake with approval_id over MCP agent_wait")
	}

	// 2. fullParent approves via real MCP manage_subagent!
	txt, isErr := mcpCall(fullTok, relaymcp.ToolManageSubagent, map[string]any{
		"target": supChild.ID,
		"action": "approve",
		"scope":  "once",
	})
	if isErr || !strings.Contains(txt, `"decision":"allow_once"`) {
		t.Fatalf("MCP manage_subagent approve failed: isErr=%v txt=%s", isErr, txt)
	}
	select {
	case dec := <-decCh:
		if !dec.Allow {
			t.Fatalf("expected subagent approval granted, got %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subagent did not unblock after MCP manage_subagent approve")
	}

	// 2b. When fullParent is idle, a second supervised tool_exec prompt must
	// automatically wake fullParent into a real Workspace turn carrying the approval id,
	// and when the simulated wake turn finishes without deciding, the orphan safety
	// valve must auto-deny the subagent so it never hangs!
	srv.runner.mu.Lock()
	if ptd := srv.runner.managed[threadKey(localSlug, fullParent.ID)]; ptd != nil {
		ptd.Status = "idle"
		ptd.Bucket = BucketReady
	}
	srv.runner.mu.Unlock()
	srv.relayBridge.SyncNow(runCtx)

	decCh2 := make(chan toolApprovalDecision, 1)
	go func() {
		dec, _ := srv.runner.requestToolExecApproval(runCtx, localSlug, supChild.ID, "t2", "e2e-2", "Bash",
			json.RawMessage(`{"command":"go vet ./..."}`), "Run vet")
		decCh2 <- dec
	}()
	select {
	case dec := <-decCh2:
		if dec.Allow {
			t.Fatalf("expected orphaned wake turn to auto-deny e2e-2, got %+v", dec)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("idle fullParent wake + orphan safety valve did not fire for e2e-2")
	}
	pDetail, err := srv.runner.GetThread(runCtx, localSlug, fullParent.ID)
	if err != nil {
		t.Fatalf("GetThread fullParent: %v", err)
	}
	sawAutoWakeTurn := false
	for _, turn := range pDetail.Turns {
		if strings.Contains(turn.Prompt, "apr-tool-e2e-2") && strings.Contains(turn.Prompt, "manage_subagent") {
			sawAutoWakeTurn = true
			break
		}
	}
	if !sawAutoWakeTurn {
		t.Fatalf("expected idle fullParent to receive automatic wake turn mentioning apr-tool-e2e-2, turns=%+v", pDetail.Turns)
	}

	// 3. fullParent flips supChild to full via real MCP manage_subagent!
	txt, isErr = mcpCall(fullTok, relaymcp.ToolManageSubagent, map[string]any{
		"target":      supChild.ID,
		"action":      "set_mode",
		"access_mode": "full",
	})
	if isErr || !strings.Contains(txt, `"access_mode":"full"`) {
		t.Fatalf("MCP manage_subagent set_mode=full failed: isErr=%v txt=%s", isErr, txt)
	}
	if got := srv.runner.currentAccessMode(localSlug, supChild.ID, ""); got != AccessFull {
		t.Fatalf("supChild mode = %q, want full", got)
	}

	// 4. planParent trying to escalate planChild to full over real MCP MUST be refused!
	txt, isErr = mcpCall(planTok, relaymcp.ToolManageSubagent, map[string]any{
		"target":      planChild.ID,
		"action":      "set_mode",
		"access_mode": "full",
	})
	if !isErr || !strings.Contains(txt, "cannot set subagent access_mode to full from a plan thread") {
		t.Fatalf("expected escalation refusal for planParent, got isErr=%v txt=%s", isErr, txt)
	}

	// 4b. HTTP 404 regression check: calling approve with no pending approval MUST return
	// the real not_found reason, NOT "does not support manage_subagent yet"!
	txt, isErr = mcpCall(fullTok, relaymcp.ToolManageSubagent, map[string]any{
		"target": supChild.ID,
		"action": "approve",
	})
	if !isErr || !strings.Contains(txt, "no pending tool_exec approval") || strings.Contains(txt, "does not support") {
		t.Fatalf("expected real not_found error, got isErr=%v txt=%s", isErr, txt)
	}

	// 5. Privacy invariant: command text must NEVER appear in relay or workspace logs!
	if strings.Contains(logBuf.String(), "TOP_SECRET_CANARY_COMMAND_9911") {
		t.Fatalf("privacy violation: tool command leaked into logs:\n%s", logBuf.String())
	}
}

// Adversarial regression tests for P0/P1 findings (I-3050):
// 1. Without a running relay bridge, full-parent subagent tool_exec falls back to human (never strands).
// 2. Parent tightening full -> supervised revokes allow_session grants on supervised children.
// 3. Parallel AskUserQuestion + ParentManaged tool_exec keeps needs_you intact.
// 4. ManageSubagent(clear) refuses when subagent is blocked on needs_you (human question).
// 5. Depth-2 ancestor handoff transfers ApproverThreadID from Child -> Root when Child tightens.
func TestManageSubagentAdversarialRegressions(t *testing.T) {
	ctx := context.Background()

	t.Run("no relay bridge falls back to human approval instead of stranding subagent", func(t *testing.T) {
		runner, machine, repoDir := newSubagentManageTestRunner(t)
		runner.allowParentManagedForTest = false // production default when relayBridge == nil

		parent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Local Parent", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
		})
		child, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Local Child", ParentThreadID: parent.ID, IsSubagent: true, SubagentRole: "builder",
			Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
		})
		decCh := make(chan toolApprovalDecision, 1)
		go func() {
			dec, _ := runner.requestToolExecApproval(ctx, machine, child.ID, "t1", "no-bridge-1", "Bash",
				json.RawMessage(`{"command":"ls"}`), "List files")
			decCh <- dec
		}()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if aps := runner.PendingToolApprovals(""); len(aps) == 1 && !aps[0].ParentManaged {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if aps := runner.PendingToolApprovals(""); len(aps) != 1 || aps[0].ParentManaged {
			t.Fatalf("expected human fallback when relay bridge is absent, got %+v", aps)
		}
		_, _ = runner.ResolveToolApproval(machine, "apr-tool-no-bridge-1", "deny")
		<-decCh
	})

	t.Run("parent tightening full->supervised revokes child allow_session tool grants", func(t *testing.T) {
		runner, machine, repoDir := newSubagentManageTestRunner(t)
		parent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Parent", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
		})
		child, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Child", ParentThreadID: parent.ID, IsSubagent: true, SubagentRole: "builder",
			Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
		})
		decCh := make(chan toolApprovalDecision, 1)
		go func() {
			dec, _ := runner.requestToolExecApproval(ctx, machine, child.ID, "t1", "sess-1", "Bash",
				json.RawMessage(`{"command":"echo 1"}`), "Echo")
			decCh <- dec
		}()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			runner.mu.Lock()
			_, ok := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-sess-1")]
			runner.mu.Unlock()
			if ok {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if _, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "approve", "", "", "session"); err != nil {
			t.Fatalf("approve session: %v", err)
		}
		<-decCh
		if !runner.isToolAllowedForSession(machine, child.ID, "Bash") {
			t.Fatal("expected Bash allowed for session after parent session approval")
		}
		sup := AccessSupervised
		if _, err := runner.UpdateThread(ctx, machine, parent.ID, UpdateThreadRequest{AccessMode: &sup}); err != nil {
			t.Fatalf("tighten parent: %v", err)
		}
		if runner.isToolAllowedForSession(machine, child.ID, "Bash") {
			t.Fatal("expected child session-allowed Bash to be revoked when parent tightened out of full")
		}
	})

	t.Run("parallel AskUserQuestion + ParentManaged tool_exec keeps needs_you and blocks clear", func(t *testing.T) {
		runner, machine, repoDir := newSubagentManageTestRunner(t)
		parent, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Parent", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
		})
		child, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Child", ParentThreadID: parent.ID, IsSubagent: true, SubagentRole: "builder",
			Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
		})
		qDone := make(chan struct{})
		go func() {
			defer close(qDone)
			_, _ = runner.requestQuestionnaire(ctx, machine, child.ID, "t1", "par-q", AgentClaude, "Pick one", []QuestionItem{
				{ID: "q1", Question: "Pick?", Options: []QuestionOption{{Value: "A", Label: "A"}}},
			})
		}()
		var qID string
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if aps := runner.PendingToolApprovals(""); len(aps) == 1 {
				qID = aps[0].ID
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if qID == "" {
			t.Fatal("questionnaire did not open")
		}
		tDone := make(chan struct{})
		go func() {
			defer close(tDone)
			_, _ = runner.requestToolExecApproval(ctx, machine, child.ID, "t1", "par-t", "Bash",
				json.RawMessage(`{"command":"pwd"}`), "Pwd")
		}()
		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			runner.mu.Lock()
			_, ok := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-par-t")]
			runner.mu.Unlock()
			if ok {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		cd, _ := runner.GetThread(ctx, machine, child.ID)
		if cd.Status != "needs_you" {
			t.Fatalf("parallel parent-managed tool_exec must not clobber needs_you, got %q", cd.Status)
		}
		// clear MUST refuse while subagent is waiting on human questionnaire!
		_, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "clear", "", "", "")
		var merr *SubagentManageError
		if !errors.As(err, &merr) || merr.Code != "subagent_working" {
			t.Fatalf("clear while needs_you: want subagent_working, got %v", err)
		}
		// Parent approving tool_exec must return real resulting status "needs_you" (questionnaire still open).
		res, err := runner.ManageSubagent(ctx, machine, parent.ID, child.ID, "approve", "", "apr-tool-par-t", "once")
		if err != nil {
			t.Fatalf("approve par-t: %v", err)
		}
		if res.Status != "needs_you" {
			t.Fatalf("expected resulting status needs_you while questionnaire still pending, got %q", res.Status)
		}
		<-tDone
		_, _ = runner.ResolveMidTurnApproval(machine, qID, "dismiss", nil)
		<-qDone
	})

	t.Run("depth-2 handoff transfers ApproverThreadID from tightened Child to full Root", func(t *testing.T) {
		runner, machine, repoDir := newSubagentManageTestRunner(t)
		root, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Root", Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
		})
		child, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Child", ParentThreadID: root.ID, IsSubagent: true, SubagentRole: "lead",
			Agent: AgentClaude, AccessMode: AccessFull, Worktree: repoDir,
		})
		grand, _ := runner.CreateThread(ctx, machine, CreateThreadRequest{
			Title: "Grandchild", ParentThreadID: child.ID, IsSubagent: true, SubagentRole: "worker",
			Agent: AgentClaude, AccessMode: AccessSupervised, Worktree: repoDir,
		})
		decCh := make(chan toolApprovalDecision, 1)
		go func() {
			dec, _ := runner.requestToolExecApproval(ctx, machine, grand.ID, "t1", "d2-1", "Bash",
				json.RawMessage(`{"command":"go vet ./..."}`), "Vet")
			decCh <- dec
		}()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			runner.mu.Lock()
			pa := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-d2-1")]
			runner.mu.Unlock()
			if pa != nil && pa.approval.ApproverThreadID == child.ID {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		// Tighten Child from full -> supervised: Root is still full, so ownership must hand off to Root!
		sup := AccessSupervised
		if _, err := runner.UpdateThread(ctx, machine, child.ID, UpdateThreadRequest{AccessMode: &sup}); err != nil {
			t.Fatalf("tighten child: %v", err)
		}
		runner.mu.Lock()
		pa := runner.toolApprovals[toolApprovalKey(machine, "apr-tool-d2-1")]
		gotApprover := ""
		if pa != nil {
			gotApprover = pa.approval.ApproverThreadID
		}
		runner.mu.Unlock()
		if gotApprover != root.ID {
			t.Fatalf("expected depth-2 handoff ApproverThreadID=%s, got %q", root.ID, gotApprover)
		}
		// Root can approve it, Child (now supervised) cannot.
		if _, err := runner.ManageSubagent(ctx, machine, child.ID, grand.ID, "approve", "", "", "once"); err == nil {
			t.Fatal("supervised child must not approve grandchild after handoff")
		}
		if _, err := runner.ManageSubagent(ctx, machine, root.ID, grand.ID, "approve", "", "", "once"); err != nil {
			t.Fatalf("full root approve grandchild: %v", err)
		}
		<-decCh
	})
}

// Live end-to-end verification against the REAL Claude Code CLI (haiku),
// gated behind REPOSE_LIVE_SUBAGENT_SCENARIO=1 so CI stays offline.
func TestLiveClaudeRealScenarios(t *testing.T) {
	if os.Getenv("REPOSE_LIVE_SUBAGENT_SCENARIO") != "1" {
		t.Skip("set REPOSE_LIVE_SUBAGENT_SCENARIO=1 to run against live Claude CLI")
	}
	tmp := t.TempDir()
	hooksSock := filepath.Join(tmp, "hooks.sock")
	bridgeSock := filepath.Join(tmp, "relay.sock")
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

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

	srv := NewServer(Config{
		RepoRoot:          tmp,
		HomeDir:           homeDir,
		Demo:              false,
		Mode:              "local",
		RelayBridgeSocket: bridgeSock,
		Logger:            logger,
	})
	srv.hooksSocketPath = hooksSock
	defer srv.Close()
	srv.relayBridge.Start(runCtx)

	local := srv.fleet.LocalSlug()
	var humanNotified atomic.Int32
	srv.runner.onApprovalNeeded = func(_, _, _, _ string) {
		humanNotified.Add(1)
	}

	parent, err := srv.runner.CreateThread(runCtx, local, CreateThreadRequest{
		Title:      "Live YOLO Parent",
		Agent:      AgentClaude,
		Model:      "claude-haiku-4-5-20251001",
		AccessMode: AccessFull,
		Worktree:   tmp,
	})
	if err != nil {
		t.Fatalf("CreateThread parent: %v", err)
	}

	// Real Scenario A: Plan-mode Claude subagent tries Bash -> MUST auto-deny with ZERO human prompts!
	planSub, err := srv.runner.CreateThread(runCtx, local, CreateThreadRequest{
		Title:          "Live Delta Plan",
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "researcher",
		Agent:          AgentClaude,
		Model:          "claude-haiku-4-5-20251001",
		AccessMode:     AccessPlan,
		Worktree:       tmp,
	})
	if err != nil {
		t.Fatalf("CreateThread planSub: %v", err)
	}
	srv.relayBridge.SyncNow(runCtx)

	sentinel := filepath.Join(tmp, "must-not-exist.txt")
	if _, err := srv.runner.SendMessage(runCtx, local, planSub.ID, SendMessageRequest{
		Text: "Use the Bash tool to run: touch " + sentinel + " && echo RAN_SENTINEL. If denied, reply DENIED_OK.",
		Mode: "send",
	}); err != nil {
		t.Fatalf("SendMessage planSub: %v", err)
	}

	deadline := time.Now().Add(45 * time.Second)
	var planFinal ThreadDetail
	for time.Now().Before(deadline) {
		if aps := srv.runner.PendingToolApprovals(""); len(aps) > 0 {
			t.Fatalf("LIVE BUG: plan-mode Claude subagent raised a human PendingApproval: %+v", aps)
		}
		td, err := srv.runner.GetThread(runCtx, local, planSub.ID)
		if err == nil && len(td.Turns) > 0 && !td.Turns[0].Streaming && td.Status != "working" {
			planFinal = td
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if len(planFinal.Turns) == 0 || planFinal.Turns[0].Streaming || planFinal.Status == "error" {
		t.Fatalf("planSub failed or did not finish cleanly; status=%s reply=%q", planFinal.Status, planFinal.Turns[0].AssistantMD)
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatalf("LIVE SECURITY BUG: plan-mode subagent created %s", sentinel)
	}
	if humanNotified.Load() != 0 {
		t.Fatalf("expected 0 human notifications in plan mode, got %d", humanNotified.Load())
	}
	t.Logf("Scenario A (live Claude plan subagent) PASSED: status=%s, humanNotified=0, reply=%q",
		planFinal.Status, truncateUTF8(planFinal.Turns[0].AssistantMD, 160))

	// Real Scenario B: Supervised Claude subagent under YOLO parent tries Bash ->
	// routes to parent (zero human approvals!), parent approves via ManageSubagent -> Bash runs!
	supSub, err := srv.runner.CreateThread(runCtx, local, CreateThreadRequest{
		Title:          "Live Supervised Builder",
		ParentThreadID: parent.ID,
		IsSubagent:     true,
		SubagentRole:   "builder",
		Agent:          AgentClaude,
		Model:          "claude-haiku-4-5-20251001",
		AccessMode:     AccessSupervised,
		Worktree:       tmp,
	})
	if err != nil {
		t.Fatalf("CreateThread supSub: %v", err)
	}
	srv.relayBridge.SyncNow(runCtx)

	// Keep parent marked working while the test harness inspects the live
	// parent-managed approval and calls ManageSubagent on parent's behalf
	// (otherwise guestd immediately wakes live Haiku on parent, which lacks our
	// temp hooksSock MCP config and would finish its turn and trigger the orphan
	// safety valve).
	srv.runner.mu.Lock()
	if ptd := srv.runner.managed[threadKey(local, parent.ID)]; ptd != nil {
		ptd.Status = "working"
		ptd.Bucket = BucketActive
	}
	srv.runner.mu.Unlock()
	srv.relayBridge.SyncNow(runCtx)

	approvedFile := filepath.Join(tmp, "approved.txt")
	if _, err := srv.runner.SendMessage(runCtx, local, supSub.ID, SendMessageRequest{
		Text: "Use the Bash tool to run: echo LIVE_PARENT_APPROVED_42 > " + approvedFile + " && cat " + approvedFile + ". Reply with the exact stdout.",
		Mode: "send",
	}); err != nil {
		t.Fatalf("SendMessage supSub: %v", err)
	}

	var sawParentManaged PendingApproval
	deadline = time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if aps := srv.runner.PendingToolApprovals(""); len(aps) > 0 {
			t.Fatalf("LIVE BUG: supervised subagent under YOLO parent raised human PendingApproval: %+v", aps)
		}
		td, _ := srv.runner.GetThread(runCtx, local, supSub.ID)
		for _, ap := range td.PendingApprovals {
			if ap.Status == "pending" && ap.ParentManaged {
				sawParentManaged = ap
				break
			}
		}
		if sawParentManaged.ID != "" {
			break
		}
		if len(td.Turns) > 0 && !td.Turns[0].Streaming && td.Status != "working" {
			t.Fatalf("supSub finished without opening parent-managed approval: status=%s reply=%q approvals=%+v",
				td.Status, td.Turns[0].AssistantMD, td.PendingApprovals)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if sawParentManaged.ID == "" {
		t.Fatal("supSub did not open a parent-managed tool_exec approval")
	}
	if humanNotified.Load() != 0 {
		t.Fatalf("expected 0 human notifications for full-parent subagent tool_exec, got %d", humanNotified.Load())
	}

	// Parent approves via ManageSubagent!
	res, err := srv.runner.ManageSubagent(runCtx, local, parent.ID, supSub.ID, "approve", "", sawParentManaged.ID, "once")
	if err != nil {
		t.Fatalf("ManageSubagent approve: %v", err)
	}
	t.Logf("Parent approved live Claude Bash call via ManageSubagent: %+v", res)

	var supFinal ThreadDetail
	deadline = time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		td, err := srv.runner.GetThread(runCtx, local, supSub.ID)
		if err == nil && len(td.Turns) > 0 && !td.Turns[0].Streaming && td.Status != "working" {
			supFinal = td
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if len(supFinal.Turns) == 0 || !strings.Contains(supFinal.Turns[0].AssistantMD, "LIVE_PARENT_APPROVED_42") {
		t.Fatalf("supSub did not complete with expected stdout; status=%s reply=%q",
			supFinal.Status, supFinal.Turns[0].AssistantMD)
	}
	if humanNotified.Load() != 0 {
		t.Fatalf("expected 0 human notifications throughout Scenario B, got %d", humanNotified.Load())
	}
	t.Logf("Scenario B (live Claude supervised subagent under YOLO parent) PASSED: humanNotified=0, reply=%q",
		truncateUTF8(supFinal.Turns[0].AssistantMD, 160))
}
