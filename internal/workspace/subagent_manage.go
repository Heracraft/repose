package workspace

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

// SubagentManageError is a structured refusal returned by ManageSubagent so
// the relay bridge can report exact error codes and hints to the caller.
type SubagentManageError struct {
	Code   string
	Reason string
	Hint   string
}

func (e *SubagentManageError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// ManageSubagentResult is returned by ThreadRunner.ManageSubagent.
type ManageSubagentResult struct {
	ThreadID   string `json:"thread_id"`
	Action     string `json:"action"`
	AccessMode string `json:"access_mode,omitempty"`
	Status     string `json:"status,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Decision   string `json:"decision,omitempty"`
	Settled    bool   `json:"settled,omitempty"`
}

func (r *ThreadRunner) canWakeRelayApprover() bool {
	if r == nil {
		return false
	}
	if r.allowParentManagedForTest {
		return true
	}
	b := r.getRelayBridge()
	return b != nil && b.canWakeApprover()
}

func (r *ThreadRunner) isThreadActive(machine, threadID string) bool {
	if r == nil || threadID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[threadKey(machine, threadID)] != nil
}

func (r *ThreadRunner) liveAccessModeLocked(machine, threadID string, fallback AccessMode) AccessMode {
	if threadID == "" {
		return fallback
	}
	tk := threadKey(machine, threadID)
	if r.deleted[tk] {
		return fallback
	}
	if td, ok := r.managed[tk]; ok && td != nil && td.AccessMode != "" {
		return td.AccessMode
	}
	if sum, ok := r.persistedIndex[tk]; ok && sum.AccessMode != "" {
		return sum.AccessMode
	}
	return fallback
}

// isSubagentThread reports whether (machine, threadID) is a delegated subagent.
func (r *ThreadRunner) isSubagentThread(machine, threadID string) bool {
	if r == nil || threadID == "" {
		return false
	}
	tk := threadKey(machine, threadID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if td, ok := r.managed[tk]; ok && td != nil {
		return td.IsSubagent && td.ParentThreadID != ""
	}
	if sum, ok := r.persistedIndex[tk]; ok {
		return sum.IsSubagent && sum.ParentThreadID != ""
	}
	return false
}

// fullParentApproverLocked walks up the subagent parent chain of td and
// returns the nearest non-deleted, non-settled ancestor thread whose live
// AccessMode is AccessFull (YOLO). When found, tool_exec approvals on td belong
// to that ancestor agent rather than bubbling to the user (DECISIONS I-3050).
// Returns "" when td is not a subagent or no live ancestor is in AccessFull.
func (r *ThreadRunner) fullParentApproverLocked(machine string, td *ThreadDetail) string {
	if td == nil || !td.IsSubagent || td.ParentThreadID == "" {
		return ""
	}
	curID := td.ParentThreadID
	visited := map[string]bool{td.ID: true}
	for depth := 0; depth < 8 && curID != ""; depth++ {
		if visited[curID] {
			return ""
		}
		visited[curID] = true
		pk := threadKey(machine, curID)
		if r.deleted[pk] {
			return ""
		}
		if ptd, ok := r.managed[pk]; ok && ptd != nil {
			if ptd.AccessMode == AccessFull && !ptd.Settled {
				return ptd.ID
			}
			if !ptd.IsSubagent {
				return ""
			}
			curID = ptd.ParentThreadID
			continue
		}
		if sum, ok := r.persistedIndex[pk]; ok {
			if sum.AccessMode == AccessFull && !sum.Settled {
				return sum.ID
			}
			if !sum.IsSubagent {
				return ""
			}
			curID = sum.ParentThreadID
			continue
		}
		return ""
	}
	return ""
}

// isAncestorSubagentLocked reports whether targetID is a delegated subagent
// nested under ancestorID (directly or through intermediate subagents).
func (r *ThreadRunner) isAncestorSubagentLocked(machine, ancestorID, targetID string) bool {
	if ancestorID == "" || targetID == "" || ancestorID == targetID {
		return false
	}
	curID := targetID
	visited := map[string]bool{}
	for depth := 0; depth < 8 && curID != ""; depth++ {
		if visited[curID] {
			return false
		}
		visited[curID] = true
		ck := threadKey(machine, curID)
		if r.deleted[ck] {
			return false
		}
		var isSub bool
		var parentID string
		if td, ok := r.managed[ck]; ok && td != nil {
			isSub = td.IsSubagent
			parentID = td.ParentThreadID
		} else if sum, ok := r.persistedIndex[ck]; ok {
			isSub = sum.IsSubagent
			parentID = sum.ParentThreadID
		} else {
			return false
		}
		if !isSub || parentID == "" {
			return false
		}
		if parentID == ancestorID {
			return true
		}
		curID = parentID
	}
	return false
}

func hasHumanPendingApprovalLocked(td *ThreadDetail) bool {
	for _, a := range td.PendingApprovals {
		if a.Status == "pending" && !a.ParentManaged {
			return true
		}
	}
	return false
}

func formatParentApprovalRelaySummary(approvalID, toolName, command string) string {
	preview := strings.TrimSpace(command)
	if len(preview) > 140 {
		preview = truncateUTF8(preview, 140) + "..."
	}
	if preview != "" {
		return fmt.Sprintf("waiting for your tool approval (%s) for %s: %s; call manage_subagent (approve, deny, set_mode=full, or stop)", approvalID, toolName, preview)
	}
	return fmt.Sprintf("waiting for your tool approval (%s) for %s; call manage_subagent (approve, deny, set_mode=full, or stop)", approvalID, toolName)
}

// autoDenyThreadToolApprovalsLocked resolves all pending tool_exec approvals
// on (machine, threadID) as denied when the thread switches into Plan mode.
// Questionnaires, connector grants, and secret prompts are untouched.
// Caller must hold r.mu.
func (r *ThreadRunner) autoDenyThreadToolApprovalsLocked(machine, threadID string) ([]PendingApproval, []chan toolApprovalDecision) {
	seen := make(map[string]bool)
	var denied []PendingApproval
	var wakes []chan toolApprovalDecision

	for key, pa := range r.toolApprovals {
		if pa != nil && pa.approval.Machine == machine && pa.approval.ThreadID == threadID && pa.approval.Kind == "tool_exec" {
			delete(r.toolApprovals, key)
			pa.approval.Status = "denied"
			r.recordResolvedToolApprovalLocked(key, pa.approval)
			seen[pa.approval.ID] = true
			denied = append(denied, clonePendingApproval(pa.approval))
			wakes = append(wakes, pa.decisionCh)
		}
	}

	if td, ok := r.managed[threadKey(machine, threadID)]; ok && td != nil {
		for i := range td.Turns {
			if td.Turns[i].Approval != nil && td.Turns[i].Approval.Kind == "tool_exec" && td.Turns[i].Approval.Status == "pending" {
				td.Turns[i].Approval.Status = "denied"
				if !seen[td.Turns[i].Approval.ID] {
					seen[td.Turns[i].Approval.ID] = true
					denied = append(denied, clonePendingApproval(*td.Turns[i].Approval))
				}
			}
			for j := range td.Turns[i].Approvals {
				if td.Turns[i].Approvals[j].Kind == "tool_exec" && td.Turns[i].Approvals[j].Status == "pending" {
					td.Turns[i].Approvals[j].Status = "denied"
					if !seen[td.Turns[i].Approvals[j].ID] {
						seen[td.Turns[i].Approvals[j].ID] = true
						denied = append(denied, clonePendingApproval(td.Turns[i].Approvals[j]))
					}
				}
			}
		}
		otherHumanPending := false
		for i := range td.PendingApprovals {
			if td.PendingApprovals[i].Kind == "tool_exec" && td.PendingApprovals[i].Status == "pending" {
				td.PendingApprovals[i].Status = "denied"
				if !seen[td.PendingApprovals[i].ID] {
					seen[td.PendingApprovals[i].ID] = true
					denied = append(denied, clonePendingApproval(td.PendingApprovals[i]))
				}
			} else if td.PendingApprovals[i].Status == "pending" && !td.PendingApprovals[i].ParentManaged {
				otherHumanPending = true
			}
		}
		if len(denied) > 0 && !otherHumanPending {
			if td.Status == "needs_you" || strings.HasPrefix(td.StatusLine, "Waiting for parent approval:") {
				td.Status = "working"
				td.Bucket = BucketActive
				td.StatusLine = "Switched to Plan (read-only)"
				td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
		}
	}

	return denied, wakes
}

func (r *ThreadRunner) publishAutoDeniedToolApprovals(machine, threadID string, denied []PendingApproval) {
	if len(denied) == 0 {
		return
	}
	var parentID string
	r.mu.Lock()
	if td := r.managed[threadKey(machine, threadID)]; td != nil && td.IsSubagent && td.ParentThreadID != "" {
		parentID = td.ParentThreadID
	}
	r.mu.Unlock()

	if r.broker != nil {
		hadHuman := false
		for _, ap := range denied {
			r.broker.Publish(WorkspaceEvent{
				Type:     "approval.updated",
				Machine:  machine,
				ThreadID: threadID,
				Payload:  ap,
			})
			if !ap.ParentManaged {
				hadHuman = true
				if parentID != "" {
					r.publishParentSubagentApprovalSync(machine, parentID, ap)
				}
			}
		}
		if hadHuman {
			r.broker.Publish(WorkspaceEvent{
				Type:    "fleet.updated",
				Machine: machine,
			})
		}
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
}

// promoteToolApprovalToHuman transfers a single pending parent-managed
// tool_exec approval to human approval when the relay wakeup fails (e.g.
// agent_relay is off or the wake queue dropped the event), so the subagent
// never hangs silently (DECISIONS I-3050).
func (r *ThreadRunner) promoteToolApprovalToHuman(machine, approvalID string) {
	if r == nil || approvalID == "" {
		return
	}
	ak := toolApprovalKey(machine, approvalID)
	r.mu.Lock()
	pa := r.toolApprovals[ak]
	if pa == nil || pa.approval.Status != "pending" || !pa.approval.ParentManaged {
		r.mu.Unlock()
		return
	}
	td := r.managed[threadKey(machine, pa.approval.ThreadID)]
	if td == nil {
		r.mu.Unlock()
		return
	}
	pa.approval.ParentManaged = false
	pa.approval.ApproverThreadID = ""
	pa.approverTurnID = ""
	pa.approverQueuedTurns = 0
	apCopy := clonePendingApproval(pa.approval)
	matchedIdx := -1
	for i := range td.Turns {
		if updateTurnApproval(&td.Turns[i], apCopy) {
			matchedIdx = i
		}
	}
	for i := range td.PendingApprovals {
		if td.PendingApprovals[i].ID == apCopy.ID {
			td.PendingApprovals[i] = clonePendingApproval(apCopy)
		}
	}
	td.Status = "needs_you"
	td.Bucket = BucketNeedsYou
	td.StatusLine = "Waiting for approval: " + pa.toolName
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	childID := td.ID
	parentID := td.ParentThreadID
	patch := buildCompactMutationLocked(td, matchedIdx)
	onBlocked := r.onApprovalNeeded
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "approval.updated",
			Machine:  machine,
			ThreadID: childID,
			Payload:  apCopy,
		})
		r.publishThreadPatch(patch)
		if parentID != "" {
			r.publishParentSubagentApprovalSync(machine, parentID, apCopy)
		}
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
	if onBlocked != nil {
		onBlocked(machine, childID, "tool_exec", apCopy.ToolName)
	}
}

// reconcileDescendantParentManagedApprovals re-evaluates every pending
// parent-managed tool_exec approval under parentID after parentID tightens its
// AccessMode or is settled. If a descendant still has a live full-mode
// ancestor, ownership transfers and wakes that ancestor; otherwise ownership
// transfers to the user so the approval bubbles immediately (DECISIONS I-3050).
func (r *ThreadRunner) reconcileDescendantParentManagedApprovals(machine, parentID string) {
	type promoted struct {
		childID  string
		parentID string
		ap       PendingApproval
		patch    CompactMutationResponse
		hasPatch bool
	}
	type handoff struct {
		childID    string
		approverID string
		ap         PendingApproval
		toolName   string
	}
	var toPromote []promoted
	var toHandoff []handoff
	canWake := r.canWakeRelayApprover()

	r.mu.Lock()
	descendants := r.descendantSubagentIDsLocked(machine, parentID)
	descSet := make(map[string]bool, len(descendants))
	for _, cid := range descendants {
		descSet[cid] = true
	}
	for _, pa := range r.toolApprovals {
		if pa == nil || pa.approval.Machine != machine || pa.approval.Status != "pending" || !pa.approval.ParentManaged {
			continue
		}
		if !descSet[pa.approval.ThreadID] {
			continue
		}
		td := r.managed[threadKey(machine, pa.approval.ThreadID)]
		if td == nil {
			continue
		}
		nextApprover := ""
		if canWake {
			nextApprover = r.fullParentApproverLocked(machine, td)
		}
		if nextApprover != "" {
			if nextApprover != pa.approval.ApproverThreadID {
				pa.approval.ApproverThreadID = nextApprover
				akParent := threadKey(machine, nextApprover)
				if act := r.active[akParent]; act != nil {
					pa.approverTurnID = act.turnID
				} else {
					pa.approverTurnID = ""
				}
				if ptd := r.managed[akParent]; ptd != nil {
					pa.approverQueuedTurns = len(ptd.Queue)
				} else {
					pa.approverQueuedTurns = 0
				}
				apCopy := clonePendingApproval(pa.approval)
				for i := range td.Turns {
					updateTurnApproval(&td.Turns[i], apCopy)
				}
				for i := range td.PendingApprovals {
					if td.PendingApprovals[i].ID == apCopy.ID {
						td.PendingApprovals[i] = clonePendingApproval(apCopy)
					}
				}
				toHandoff = append(toHandoff, handoff{
					childID:    td.ID,
					approverID: nextApprover,
					ap:         apCopy,
					toolName:   pa.toolName,
				})
			}
			continue
		}
		// No live full-mode ancestor remains: transfer to human approval now.
		pa.approval.ParentManaged = false
		pa.approval.ApproverThreadID = ""
		pa.approverTurnID = ""
		pa.approverQueuedTurns = 0
		apCopy := clonePendingApproval(pa.approval)
		matchedIdx := -1
		for i := range td.Turns {
			if updateTurnApproval(&td.Turns[i], apCopy) {
				matchedIdx = i
			}
		}
		for i := range td.PendingApprovals {
			if td.PendingApprovals[i].ID == apCopy.ID {
				td.PendingApprovals[i] = clonePendingApproval(apCopy)
			}
		}
		td.Status = "needs_you"
		td.Bucket = BucketNeedsYou
		td.StatusLine = "Waiting for approval: " + pa.toolName
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		toPromote = append(toPromote, promoted{
			childID:  td.ID,
			parentID: td.ParentThreadID,
			ap:       apCopy,
			patch:    buildCompactMutationLocked(td, matchedIdx),
			hasPatch: true,
		})
	}
	onBlocked := r.onApprovalNeeded
	r.mu.Unlock()

	for _, item := range toHandoff {
		if r.broker != nil {
			r.broker.Publish(WorkspaceEvent{
				Type:     "approval.updated",
				Machine:  machine,
				ThreadID: item.childID,
				Payload:  item.ap,
			})
		}
		aid := item.ap.ID
		relaySummary := formatParentApprovalRelaySummary(aid, item.toolName, item.ap.Command)
		r.notifyRelayTurnForApprover(machine, item.childID, item.approverID, "needs_input", "needs_input", relaySummary, func() {
			r.promoteToolApprovalToHuman(machine, aid)
		})
	}

	if len(toPromote) == 0 {
		return
	}
	for _, item := range toPromote {
		if r.broker != nil {
			r.broker.Publish(WorkspaceEvent{
				Type:     "approval.updated",
				Machine:  machine,
				ThreadID: item.childID,
				Payload:  item.ap,
			})
			if item.hasPatch {
				r.publishThreadPatch(item.patch)
			}
			if item.parentID != "" {
				r.publishParentSubagentApprovalSync(machine, item.parentID, item.ap)
			}
		}
		if onBlocked != nil {
			onBlocked(machine, item.childID, "tool_exec", item.ap.ToolName)
		}
	}
	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:    "fleet.updated",
			Machine: machine,
		})
	}
	if r.gov != nil {
		r.gov.PublishState(machine)
	}
}

// autoDenyOrphanedParentApprovals prevents a supervised subagent from hanging
// indefinitely if its full-mode approver thread ran a turn after the approval
// opened and finished idle without approving, denying, promoting, or stopping
// the subagent (DECISIONS I-3050).
func (r *ThreadRunner) autoDenyOrphanedParentApprovals(machine, approverThreadID, finishedTurnID string) {
	if r == nil || approverThreadID == "" {
		return
	}
	r.mu.Lock()
	var orphanedIDs []string
	for _, pa := range r.toolApprovals {
		if pa == nil || pa.approval.Machine != machine || pa.approval.Status != "pending" {
			continue
		}
		if !pa.approval.ParentManaged || pa.approval.ApproverThreadID != approverThreadID {
			continue
		}
		// Do not auto-deny if this is the turn that was already running when
		// the approval arrived; guestd will wake the approver on the next turn.
		if pa.approverTurnID != "" && pa.approverTurnID == finishedTurnID {
			pa.approverTurnID = ""
			continue
		}
		// Do not auto-deny while pre-existing queued user turns are draining
		// ahead of guestd's relay wake.
		if pa.approverQueuedTurns > 0 {
			pa.approverQueuedTurns--
			continue
		}
		orphanedIDs = append(orphanedIDs, pa.approval.ID)
	}
	r.mu.Unlock()

	for _, aid := range orphanedIDs {
		_, _ = r.ResolveToolApproval(machine, aid, "deny")
	}
}

// ManageSubagent executes an authenticated parent-agent control action on a
// descendant delegated subagent (DECISIONS I-3050).
//
// Supported actions:
//   - set_mode: live-switch subagent access_mode (clamped to caller's live ceiling)
//   - stop:     gracefully stop the subagent's in-flight turn
//   - approve:  approve a pending parent-managed tool_exec approval (requires caller in full mode)
//   - deny:     deny a pending parent-managed tool_exec approval (requires caller in full mode)
//   - clear:    settle a finished idle subagent
func (r *ThreadRunner) ManageSubagent(
	ctx context.Context,
	machine, callerThreadID, targetThreadID, action, accessMode, approvalID, scope string,
) (ManageSubagentResult, error) {
	callerThreadID = strings.TrimSpace(callerThreadID)
	targetThreadID = strings.TrimSpace(targetThreadID)
	action = strings.ToLower(strings.TrimSpace(action))
	accessMode = strings.ToLower(strings.TrimSpace(accessMode))
	approvalID = strings.TrimSpace(approvalID)
	scope = strings.ToLower(strings.TrimSpace(scope))

	if callerThreadID == "" {
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeForbidden,
			Reason: "manage_subagent can only be called from a Workspace parent thread",
		}
	}
	if targetThreadID == "" {
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeInvalidArg,
			Reason: "target is required",
		}
	}
	switch action {
	case "set_mode", "stop", "approve", "deny", "clear":
	default:
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeInvalidArg,
			Reason: fmt.Sprintf("unknown action %q; use set_mode, stop, approve, deny, or clear", action),
		}
	}

	// Ensure caller and target threads are loaded so live AccessMode and
	// parent links are checked against current state under lock.
	if _, err := r.ensureManagedThread(ctx, machine, callerThreadID); err != nil {
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeNotFound,
			Reason: "caller thread not found",
		}
	}
	if _, err := r.ensureManagedThread(ctx, machine, targetThreadID); err != nil {
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeNotFound,
			Reason: fmt.Sprintf("subagent %q not found", targetThreadID),
		}
	}

	r.mu.Lock()
	callerTD := r.managed[threadKey(machine, callerThreadID)]
	targetTD := r.managed[threadKey(machine, targetThreadID)]
	if callerTD == nil || r.deleted[threadKey(machine, callerThreadID)] {
		r.mu.Unlock()
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeNotFound,
			Reason: "caller thread not found",
		}
	}
	if targetTD == nil || r.deleted[threadKey(machine, targetThreadID)] {
		r.mu.Unlock()
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeNotFound,
			Reason: fmt.Sprintf("subagent %q not found", targetThreadID),
		}
	}
	if !r.isAncestorSubagentLocked(machine, callerThreadID, targetThreadID) {
		r.mu.Unlock()
		return ManageSubagentResult{}, &SubagentManageError{
			Code:   relay.CodeForbidden,
			Reason: "you can only manage your own delegated subagents",
			Hint:   "pass the thread_id or name of a subagent you spawned with delegate_task (top_level=false)",
		}
	}
	callerAccess := callerTD.AccessMode
	if callerAccess == "" {
		callerAccess = AccessSupervised
	}
	targetWorktree := targetTD.Worktree
	r.mu.Unlock()

	switch action {
	case "set_mode":
		parsed := parseAccessModeStrict(accessMode)
		if parsed == "" {
			return ManageSubagentResult{}, &SubagentManageError{
				Code:   relay.CodeInvalidArg,
				Reason: fmt.Sprintf("unknown access_mode %q; use plan, supervised, or full", accessMode),
			}
		}
		if relay.AccessModeRank(string(parsed)) > relay.AccessModeRank(string(callerAccess)) {
			return ManageSubagentResult{}, &SubagentManageError{
				Code:   relay.CodeAccessEscalation,
				Reason: fmt.Sprintf("cannot set subagent access_mode to %s from a %s thread", parsed, callerAccess),
				Hint:   fmt.Sprintf("use %s or narrower", callerAccess),
			}
		}
		// Enforce Goal WorktreesOnly policy when promoting a plan subagent to write-capable mode.
		if parsed != AccessPlan {
			if pol := r.goalPolicy(machine, callerThreadID); pol != nil && pol.WorktreesOnly && r.checkWorktreePolicyViolation(targetWorktree) {
				return ManageSubagentResult{}, &SubagentManageError{
					Code:   "policy_refused",
					Reason: "goal policy requires isolated worktrees for write-capable workers",
					Hint:   "spawn a new subagent with new_worktree=true instead of promoting one on the main checkout",
				}
			}
		}
		sum, err := r.UpdateThread(ctx, machine, targetThreadID, UpdateThreadRequest{
			AccessMode:      &parsed,
			CeilingThreadID: callerThreadID,
		})
		if err != nil {
			if errors.Is(err, errAccessModeEscalation) {
				liveCaller := r.currentAccessMode(machine, callerThreadID, AccessSupervised)
				return ManageSubagentResult{}, &SubagentManageError{
					Code:   relay.CodeAccessEscalation,
					Reason: fmt.Sprintf("cannot set subagent access_mode to %s from a %s thread", parsed, liveCaller),
					Hint:   fmt.Sprintf("use %s or narrower", liveCaller),
				}
			}
			return ManageSubagentResult{}, &SubagentManageError{
				Code:   "update_failed",
				Reason: err.Error(),
			}
		}
		return ManageSubagentResult{
			ThreadID:   targetThreadID,
			Action:     action,
			AccessMode: string(sum.AccessMode),
			Status:     sum.Status,
		}, nil

	case "stop":
		td, err := r.CancelTurn(ctx, machine, targetThreadID)
		if err != nil {
			return ManageSubagentResult{}, &SubagentManageError{
				Code:   "stop_failed",
				Reason: err.Error(),
			}
		}
		return ManageSubagentResult{
			ThreadID:   targetThreadID,
			Action:     action,
			AccessMode: string(td.AccessMode),
			Status:     td.Status,
		}, nil

	case "approve", "deny":
		decision := "deny"
		if action == "approve" {
			switch scope {
			case "", "once":
				decision = "allow_once"
			case "session":
				decision = "allow_session"
			default:
				return ManageSubagentResult{}, &SubagentManageError{
					Code:   relay.CodeInvalidArg,
					Reason: fmt.Sprintf("unknown scope %q; use once or session", scope),
				}
			}
		}
		resolvedID, resultingStatus, resolveErr := r.resolveParentManagedToolApproval(machine, callerThreadID, targetThreadID, approvalID, decision)
		if resolveErr != nil {
			return ManageSubagentResult{}, resolveErr
		}
		return ManageSubagentResult{
			ThreadID:   targetThreadID,
			Action:     action,
			ApprovalID: resolvedID,
			Decision:   decision,
			Status:     resultingStatus,
		}, nil

	case "clear":
		res, err := r.SettleSubagents(ctx, machine, callerThreadID, SettleSubagentsRequest{ThreadID: targetThreadID})
		if err != nil {
			code := "clear_failed"
			switch err {
			case errSubagentWorking:
				code = "subagent_working"
			case errSubagentNotFound:
				code = relay.CodeNotFound
			}
			return ManageSubagentResult{}, &SubagentManageError{
				Code:   code,
				Reason: err.Error(),
				Hint:   "stop the subagent first with action=stop, or wait for its turn to finish",
			}
		}
		return ManageSubagentResult{
			ThreadID: targetThreadID,
			Action:   action,
			Status:   "settled",
			Settled:  len(res.Settled) > 0,
		}, nil
	}

	return ManageSubagentResult{}, &SubagentManageError{
		Code:   relay.CodeInvalidArg,
		Reason: "unsupported action",
	}
}

// resolveParentManagedToolApproval atomically verifies caller live AccessFull,
// descendant ancestry, and tool_exec + ParentManaged ownership under a single
// r.mu acquisition before resolving the pending approval (eliminates TOCTOU
// bypass against concurrent parent mode tightening, I-3050).
func (r *ThreadRunner) resolveParentManagedToolApproval(
	machine, callerThreadID, targetThreadID, approvalID, decision string,
) (string, string, *SubagentManageError) {
	var allow, allowSession bool
	var status, decScope string
	switch decision {
	case "allow_once":
		allow = true
		status = "granted"
		decScope = "once"
	case "allow_session":
		allow = true
		allowSession = true
		status = "granted"
		decScope = "session"
	case "deny":
		allow = false
		status = "denied"
	default:
		return "", "", &SubagentManageError{
			Code:   relay.CodeInvalidArg,
			Reason: "invalid approval decision",
		}
	}

	r.mu.Lock()
	callerTD := r.managed[threadKey(machine, callerThreadID)]
	if callerTD == nil || r.deleted[threadKey(machine, callerThreadID)] || callerTD.Settled {
		r.mu.Unlock()
		return "", "", &SubagentManageError{
			Code:   relay.CodeNotFound,
			Reason: "caller thread not found",
		}
	}
	if !r.isAncestorSubagentLocked(machine, callerThreadID, targetThreadID) {
		r.mu.Unlock()
		return "", "", &SubagentManageError{
			Code:   relay.CodeForbidden,
			Reason: "you can only manage your own delegated subagents",
		}
	}
	callerAccess := callerTD.AccessMode
	if callerAccess == "" {
		callerAccess = AccessSupervised
	}
	if callerAccess != AccessFull {
		r.mu.Unlock()
		return "", "", &SubagentManageError{
			Code:   relay.CodeAccessEscalation,
			Reason: fmt.Sprintf("cannot approve or deny subagent tool calls from a %s thread", callerAccess),
			Hint:   "only a full-mode parent can resolve subagent tool_exec approvals; in supervised mode the user decides",
		}
	}

	var pa *pendingToolApproval
	var ak string
	if approvalID != "" {
		ak = toolApprovalKey(machine, approvalID)
		cand, ok := r.toolApprovals[ak]
		if !ok || cand == nil || cand.approval.ThreadID != targetThreadID {
			r.mu.Unlock()
			return "", "", &SubagentManageError{
				Code:   relay.CodeNotFound,
				Reason: fmt.Sprintf("pending approval %q not found on subagent %s", approvalID, targetThreadID),
			}
		}
		if cand.approval.Kind != "tool_exec" {
			r.mu.Unlock()
			return "", "", &SubagentManageError{
				Code:   "invalid_approval_kind",
				Reason: fmt.Sprintf("cannot resolve %s approval from a parent agent; only the user can answer questions or grant connectors/secrets", cand.approval.Kind),
			}
		}
		if !cand.approval.ParentManaged {
			r.mu.Unlock()
			return "", "", &SubagentManageError{
				Code:   relay.CodeAccessEscalation,
				Reason: "this approval is owned by the user and cannot be resolved by a parent agent",
			}
		}
		pa = cand
	} else {
		var pendingToolIDs []string
		var hasNonTool bool
		for _, cand := range r.toolApprovals {
			if cand == nil || cand.approval.Machine != machine || cand.approval.ThreadID != targetThreadID || cand.approval.Status != "pending" {
				continue
			}
			if cand.approval.Kind == "tool_exec" && cand.approval.ParentManaged {
				pendingToolIDs = append(pendingToolIDs, cand.approval.ID)
			} else if cand.approval.Kind != "tool_exec" {
				hasNonTool = true
			}
		}
		sort.Strings(pendingToolIDs)
		switch len(pendingToolIDs) {
		case 0:
			r.mu.Unlock()
			if hasNonTool {
				return "", "", &SubagentManageError{
					Code:   "invalid_approval_kind",
					Reason: "subagent is waiting on a user question or connector/secret grant, not a tool_exec approval",
				}
			}
			return "", "", &SubagentManageError{
				Code:   relay.CodeNotFound,
				Reason: "subagent has no pending tool_exec approval",
			}
		case 1:
			ak = toolApprovalKey(machine, pendingToolIDs[0])
			pa = r.toolApprovals[ak]
		default:
			r.mu.Unlock()
			return "", "", &SubagentManageError{
				Code:   relay.CodeInvalidArg,
				Reason: fmt.Sprintf("subagent has %d pending tool approvals; pass approval_id", len(pendingToolIDs)),
				Hint:   "pending approval_ids: " + strings.Join(pendingToolIDs, ", "),
			}
		}
	}

	delete(r.toolApprovals, ak)
	pa.approval.Status = status
	pa.approval.DecisionScope = decScope
	apCopy := clonePendingApproval(pa.approval)
	r.recordResolvedToolApprovalLocked(ak, apCopy)
	tk := threadKey(machine, pa.approval.ThreadID)

	if allow && allowSession && pa.toolName != "" {
		if r.sessionAllowedTools[tk] == nil {
			r.sessionAllowedTools[tk] = make(map[string]bool)
		}
		r.sessionAllowedTools[tk][strings.ToLower(pa.toolName)] = true
		r.carryAllowedLocked(tk)
	}

	resultingStatus := "working"
	var tdPatch CompactMutationResponse
	hasTD := false
	if td, exists := r.managed[tk]; exists {
		matchedIdx := -1
		for i := range td.Turns {
			if updateTurnApproval(&td.Turns[i], apCopy) {
				matchedIdx = i
			}
		}
		otherPending := false
		otherHumanPending := false
		for i := range td.PendingApprovals {
			if td.PendingApprovals[i].ID == apCopy.ID {
				td.PendingApprovals[i] = clonePendingApproval(apCopy)
			} else if td.PendingApprovals[i].Status == "pending" {
				otherPending = true
				if !td.PendingApprovals[i].ParentManaged {
					otherHumanPending = true
				}
			}
		}
		if !otherHumanPending {
			td.Status = "working"
			td.Bucket = BucketActive
			if !otherPending {
				if allow {
					td.StatusLine = "Resuming after approval"
				} else {
					td.StatusLine = "Tool denied, continuing"
				}
			}
			r.steerWaitingLocked(machine, pa.approval.ThreadID, r.active[tk], td)
		}
		resultingStatus = td.Status
		td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		tdPatch = buildCompactMutationLocked(td, matchedIdx)
		hasTD = true
	}
	r.mu.Unlock()

	select {
	case pa.decisionCh <- toolApprovalDecision{
		Allow:        allow,
		AllowSession: allowSession,
	}:
	default:
	}

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "approval.updated",
			Machine:  machine,
			ThreadID: apCopy.ThreadID,
			Payload:  apCopy,
		})
		if hasTD {
			r.publishThreadPatch(tdPatch)
		}
	}

	return apCopy.ID, resultingStatus, nil
}
