package workspace

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestTurnApprovalBlocksChronologicalAndMultiple(t *testing.T) {
	ctx := context.Background()
	srv := NewServer(Config{
		RepoRoot: t.TempDir(),
		HomeDir:  t.TempDir(),
	})
	defer srv.Close()
	runner := srv.runner
	machine := srv.fleet.LocalSlug()
	threadID := "thr-inline-order"
	turnID := "turn-1"

	runner.mu.Lock()
	runner.managed[threadKey(machine, threadID)] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:         threadID,
			Machine:    machine,
			Title:      "Chronological approvals",
			Agent:      AgentAgy,
			AccessMode: AccessSupervised,
			Status:     "working",
			Bucket:     BucketActive,
		},
		Turns: []Turn{{
			ID:        turnID,
			Index:     0,
			Prompt:    "Build download variants",
			Streaming: true,
			Steps:     []ToolStep{},
		}},
	}
	runner.mu.Unlock()

	// 1. Pre-question step
	runner.emitStep(machine, threadID, turnID, ToolStep{
		ID:     "step-pre",
		Kind:   "read",
		Label:  "Read download page",
		Status: "ok",
	})

	// 2. First mid-turn questionnaire
	doneQ1 := make(chan struct{})
	go func() {
		defer close(doneQ1)
		runner.requestQuestionnaire(
			ctx,
			machine,
			threadID,
			turnID,
			"q1",
			AgentAgy,
			"Choose layout",
			[]QuestionItem{{
				ID:       "layout",
				Question: "Which layout?",
				Options: []QuestionOption{
					{Value: "both", Label: "Build both"},
				},
			}},
		)
	}()

	var q1ID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if aps := runner.PendingToolApprovals(machine); len(aps) == 1 {
			q1ID = aps[0].ID
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if q1ID == "" {
		t.Fatal("timed out waiting for q1 approval")
	}

	if _, err := runner.ResolveMidTurnApproval(machine, q1ID, "submit", map[string]QuestionAnswer{
		"layout": {Selected: []string{"both"}},
	}); err != nil {
		t.Fatalf("ResolveMidTurnApproval q1: %v", err)
	}
	<-doneQ1

	// 3. Post-answer step and prose
	runner.emitStep(machine, threadID, turnID, ToolStep{
		ID:     "step-post-1",
		Kind:   "write",
		Label:  "Created download-v1",
		Status: "ok",
	})
	runner.emitDelta(machine, threadID, turnID, "Built v1, checking one more thing.")

	// 4. Second mid-turn approval (tool_exec) in the same turn
	doneTool := make(chan struct{})
	go func() {
		defer close(doneTool)
		runner.requestToolExecApproval(
			ctx,
			machine,
			threadID,
			turnID,
			"bash-1",
			"Bash",
			[]byte(`{"command":"npm run build"}`),
			"Build web app",
		)
	}()

	var toolID string
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if aps := runner.PendingToolApprovals(machine); len(aps) == 1 {
			toolID = aps[0].ID
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if toolID == "" {
		t.Fatal("timed out waiting for tool approval")
	}
	if _, err := runner.ResolveToolApproval(machine, toolID, "allow_once"); err != nil {
		t.Fatalf("ResolveToolApproval: %v", err)
	}
	<-doneTool

	// 5. Final step and final reply
	runner.emitStep(machine, threadID, turnID, ToolStep{
		ID:     "step-post-2",
		Kind:   "bash",
		Label:  "npm run build",
		Status: "ok",
	})
	runner.emitDelta(machine, threadID, turnID, "All variants ready.")

	runner.mu.Lock()
	turn := cloneTurn(runner.managed[threadKey(machine, threadID)].Turns[0])
	runner.mu.Unlock()

	if len(turn.Approvals) != 2 {
		t.Fatalf("expected 2 preserved approvals on turn, got %d: %+v", len(turn.Approvals), turn.Approvals)
	}
	if turn.Approvals[0].ID != q1ID || turn.Approvals[0].Status != "granted" {
		t.Fatalf("unexpected first approval: %+v", turn.Approvals[0])
	}
	if turn.Approvals[1].ID != toolID || turn.Approvals[1].Status != "granted" {
		t.Fatalf("unexpected second approval: %+v", turn.Approvals[1])
	}
	if turn.Approval == nil || turn.Approval.ID != toolID {
		t.Fatalf("expected legacy Approval to mirror latest approval %q, got %+v", toolID, turn.Approval)
	}

	wantKinds := []string{"step", "approval", "step", "text", "approval", "step", "text"}
	if len(turn.Blocks) != len(wantKinds) {
		t.Fatalf("expected %d blocks %v, got %d: %+v", len(wantKinds), wantKinds, len(turn.Blocks), turn.Blocks)
	}
	for i, want := range wantKinds {
		if turn.Blocks[i].Kind != want {
			t.Fatalf("block[%d] kind = %q, want %q (all blocks: %+v)", i, turn.Blocks[i].Kind, want, turn.Blocks)
		}
	}
	if turn.Blocks[1].ApprovalID != q1ID || turn.Blocks[4].ApprovalID != toolID {
		t.Fatalf("unexpected approval block IDs: %+v", turn.Blocks)
	}
}

func TestReconcilePendingTurnApprovalsAndCap(t *testing.T) {
	turn := Turn{
		ID: "turn-cap",
		Steps: []ToolStep{
			{ID: "s1", Kind: "read", Label: "Read", Status: "ok"},
		},
	}

	// Fill past maxTurnApprovals with settled approvals + 1 trailing pending approval.
	for i := 0; i < maxTurnApprovals+4; i++ {
		status := "granted"
		if i == maxTurnApprovals+3 {
			status = "pending"
		}
		upsertTurnApproval(&turn, PendingApproval{
			ID:     fmt.Sprintf("apr-%d", i),
			Kind:   "tool_exec",
			Status: status,
		}, true)
	}

	if len(turn.Approvals) != maxTurnApprovals {
		t.Fatalf("expected Approvals capped at %d, got %d", maxTurnApprovals, len(turn.Approvals))
	}

	// Reconcile drops the trailing pending approval and its block while preserving settled ones.
	reconcilePendingTurnApprovals(&turn)
	if len(turn.Approvals) != maxTurnApprovals-1 {
		t.Fatalf("expected %d settled approvals after reconcile, got %d", maxTurnApprovals-1, len(turn.Approvals))
	}
	if turn.Approval == nil || turn.Approval.Status != "granted" {
		t.Fatalf("expected legacy Approval to fall back to last settled approval, got %+v", turn.Approval)
	}
	for _, blk := range turn.Blocks {
		if blk.Kind == "approval" && blk.ApprovalID == fmt.Sprintf("apr-%d", maxTurnApprovals+3) {
			t.Fatalf("expected pending approval block to be dropped on reconcile: %+v", blk)
		}
	}
}
