package workspace

import (
	"testing"
	"time"
)

func TestGovernanceDecideQuestionApproval(t *testing.T) {
	gm := NewGovernanceManager("local-box", false, nil)
	now := time.Now().UTC().Format(time.RFC3339)

	gm.mu.Lock()
	gm.machines["local-box"].approvals = []PendingApproval{
		{
			ID:        "q-free-1",
			Machine:   "local-box",
			Kind:      "question",
			Agent:     "claude",
			Window:    "ap-evt_52331",
			Reason:    "Reply with the obsidian path or skip.",
			Status:    "pending",
			CreatedAt: now,
		},
		{
			ID:        "q-choice-1",
			Machine:   "local-box",
			Kind:      "question",
			Agent:     "claude",
			Options:   []string{"staging", "prod", "skip"},
			Reason:    "Pick environment.",
			Status:    "pending",
			CreatedAt: now,
		},
		{
			ID:        "q-dismiss-1",
			Machine:   "local-box",
			Kind:      "question",
			Agent:     "claude",
			Reason:    "Optional note?",
			Status:    "pending",
			CreatedAt: now,
		},
	}
	gm.mu.Unlock()

	// Empty answer is rejected.
	if _, err := gm.DecideApproval("local-box", "q-free-1", ApprovalDecisionRequest{
		Decision: "answer",
		Answer:   "   ",
	}); err == nil {
		t.Fatal("expected empty answer to be rejected")
	}

	// Free-text answer succeeds and stores trimmed text.
	res, err := gm.DecideApproval("local-box", "q-free-1", ApprovalDecisionRequest{
		Decision: "answer",
		Answer:   " /home/dev/obsidian ",
	})
	if err != nil {
		t.Fatalf("unexpected error answering free-text question: %v", err)
	}
	if res.Approval.Status != "granted" || res.Approval.Answer != "/home/dev/obsidian" {
		t.Fatalf("unexpected approval result: %+v", res.Approval)
	}

	// Choice question rejects invalid option and accepts valid option.
	if _, err := gm.DecideApproval("local-box", "q-choice-1", ApprovalDecisionRequest{
		Decision: "answer",
		Answer:   "invalid",
	}); err == nil {
		t.Fatal("expected invalid choice option to be rejected")
	}
	choiceRes, err := gm.DecideApproval("local-box", "q-choice-1", ApprovalDecisionRequest{
		Decision: "answer",
		Answer:   "prod",
	})
	if err != nil {
		t.Fatalf("unexpected error answering choice question: %v", err)
	}
	if choiceRes.Approval.Status != "granted" || choiceRes.Approval.Answer != "prod" {
		t.Fatalf("unexpected choice result: %+v", choiceRes.Approval)
	}

	// Dismiss marks denied cleanly.
	dismissRes, err := gm.DecideApproval("local-box", "q-dismiss-1", ApprovalDecisionRequest{
		Decision: "dismiss",
	})
	if err != nil {
		t.Fatalf("unexpected error dismissing question: %v", err)
	}
	if dismissRes.Approval.Status != "denied" {
		t.Fatalf("expected denied status after dismiss, got %+v", dismissRes.Approval)
	}

	// Re-deciding an already-settled approval must fail.
	if _, err := gm.DecideApproval("local-box", "q-free-1", ApprovalDecisionRequest{
		Decision: "dismiss",
	}); err == nil {
		t.Fatal("expected deciding already-settled approval to fail")
	}
}

func TestGovernanceDecideApprovalKindGuardsAndSliceCloning(t *testing.T) {
	gm := NewGovernanceManager("local-box", false, nil)
	now := time.Now().UTC().Format(time.RFC3339)

	gm.mu.Lock()
	gm.machines["local-box"].connectors = []ConnectorGrant{
		{
			ID:        "grant-gh-live",
			Connector: "github",
			Kind:      "github",
			Health:    "ok",
			Status:    "live",
			Scope:     "repo:edit:Heracraft/repose-internal",
		},
	}
	gm.machines["local-box"].approvals = []PendingApproval{
		{
			ID:        "q-kind-1",
			Machine:   "local-box",
			ThreadID:  "thr-1",
			Kind:      "question",
			Options:   []string{"staging", "prod"},
			Reason:    "Pick environment",
			Status:    "pending",
			CreatedAt: now,
		},
		{
			ID:        "sec-colliding-name",
			Machine:   "local-box",
			Kind:      "secret",
			Connector: "github",
			Reason:    "Secret whose name collides with a live connector",
			Status:    "pending",
			CreatedAt: now,
		},
		{
			ID:        "grant-req-1",
			Machine:   "local-box",
			Kind:      "connector_grant",
			Connector: "github",
			Scope:     "repo:read",
			Reason:    "Read repo",
			Status:    "pending",
			CreatedAt: now,
		},
	}
	gm.mu.Unlock()

	// AllPendingApprovals and ApprovalsForThread must return cloned Options slices.
	all := gm.AllPendingApprovals()
	for i := range all {
		if all[i].ID == "q-kind-1" {
			all[i].Options[0] = "MUTATED"
		}
	}
	forThread := gm.ApprovalsForThread("local-box", "thr-1")
	if len(forThread) != 1 || forThread[0].Options[0] != "staging" {
		t.Fatalf("AllPendingApprovals leaked internal Options slice: %+v", forThread)
	}
	forThread[0].Options[0] = "MUTATED_AGAIN"
	forThread2 := gm.ApprovalsForThread("local-box", "thr-1")
	if forThread2[0].Options[0] != "staging" {
		t.Fatalf("ApprovalsForThread leaked internal Options slice: %+v", forThread2)
	}

	// Reject invalid kind/decision combinations.
	if _, err := gm.DecideApproval("local-box", "q-kind-1", ApprovalDecisionRequest{
		Decision: "grant",
	}); err == nil {
		t.Fatal("expected grant on question to be rejected")
	}
	if _, err := gm.DecideApproval("local-box", "sec-colliding-name", ApprovalDecisionRequest{
		Decision: "grant",
	}); err == nil {
		t.Fatal("expected grant on secret to be rejected")
	}
	if _, err := gm.DecideApproval("local-box", "grant-req-1", ApprovalDecisionRequest{
		Decision: "answer",
		Answer:   "yes",
	}); err == nil {
		t.Fatal("expected answer on connector_grant to be rejected")
	}

	// Dismissing a secret prompt whose Connector matches a live connector must NOT revoke that connector.
	if _, err := gm.DecideApproval("local-box", "sec-colliding-name", ApprovalDecisionRequest{
		Decision: "dismiss",
	}); err != nil {
		t.Fatalf("unexpected error dismissing secret prompt: %v", err)
	}
	gov := gm.Get("local-box")
	if len(gov.Connectors) != 1 || gov.Connectors[0].Status != "live" {
		t.Fatalf("dismissing non-grant approval mutated live connector: %+v", gov.Connectors)
	}
}
