package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const wsManageSubagentTimeout = 15 * time.Second

// ManageSubagentRequest is the JSON input for POST /relay/subagent/manage (manage_subagent, I-3050).
type ManageSubagentRequest struct {
	Target     string `json:"target"`
	Action     string `json:"action"` // set_mode | stop | approve | deny | clear
	AccessMode string `json:"access_mode,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Scope      string `json:"scope,omitempty"` // once | session (for approve)
}

// ManageSubagentResult is the JSON answer from POST /relay/subagent/manage (manage_subagent, I-3050).
type ManageSubagentResult struct {
	ThreadID   string `json:"thread_id"`
	PeerID     string `json:"peer_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Action     string `json:"action"`
	AccessMode string `json:"access_mode,omitempty"`
	Status     string `json:"status,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Decision   string `json:"decision,omitempty"`
	Settled    bool   `json:"settled,omitempty"`
}

// WorkspaceManageSubagentRequest is POST /internal/relay/subagent/manage from guestd to repose-workspace.
type WorkspaceManageSubagentRequest struct {
	FromID         string `json:"from_id"`
	FromThreadID   string `json:"from_thread_id"`
	TargetThreadID string `json:"target_thread_id"`
	Action         string `json:"action"`
	AccessMode     string `json:"access_mode,omitempty"`
	ApprovalID     string `json:"approval_id,omitempty"`
	Scope          string `json:"scope,omitempty"`
}

// WorkspaceManageSubagentResponse is the JSON answer from POST /internal/relay/subagent/manage.
type WorkspaceManageSubagentResponse struct {
	ThreadID   string `json:"thread_id,omitempty"`
	Action     string `json:"action,omitempty"`
	AccessMode string `json:"access_mode,omitempty"`
	Status     string `json:"status,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Decision   string `json:"decision,omitempty"`
	Settled    bool   `json:"settled,omitempty"`
	Code       string `json:"code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Hint       string `json:"hint,omitempty"`
}

// ManageSubagentAs controls a delegated subagent owned by caller (I-3050).
func (r *Relay) ManageSubagentAs(ctx context.Context, caller Caller, req ManageSubagentRequest) (ManageSubagentResult, error) {
	start := r.now()
	res, err := r.manageSubagent(ctx, caller, req)
	outcome := "ok"
	if err != nil {
		outcome = AsRefusal(err).Code
	}
	loggedAction := "invalid"
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "set_mode", "stop", "approve", "deny", "clear":
		loggedAction = strings.ToLower(strings.TrimSpace(req.Action))
	}
	r.log.Info("relay manage_subagent",
		"event", "relay_manage_subagent",
		"action", loggedAction,
		"outcome", outcome,
		"duration_ms", r.now().Sub(start).Milliseconds(),
	)
	return res, err
}

func (r *Relay) manageSubagent(ctx context.Context, caller Caller, req ManageSubagentRequest) (ManageSubagentResult, error) {
	if !r.enabled() {
		return ManageSubagentResult{}, errOff()
	}

	req.Target = strings.TrimSpace(req.Target)
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	req.AccessMode = strings.ToLower(strings.TrimSpace(req.AccessMode))
	req.ApprovalID = strings.TrimSpace(req.ApprovalID)
	req.Scope = strings.ToLower(strings.TrimSpace(req.Scope))

	if req.Target == "" {
		return ManageSubagentResult{}, refuse(CodeInvalidArg, "target is required")
	}
	switch req.Action {
	case "set_mode", "stop", "approve", "deny", "clear":
	default:
		return ManageSubagentResult{}, refuse(CodeInvalidArg, "unknown action %q; use set_mode, stop, approve, deny, or clear", req.Action)
	}
	if req.Action == "set_mode" {
		if AccessModeRank(req.AccessMode) < 0 {
			return ManageSubagentResult{}, refuse(CodeInvalidArg, "unknown access_mode %q; use plan, supervised, or full", req.AccessMode)
		}
	}
	if req.Action == "approve" && req.Scope != "" && req.Scope != "once" && req.Scope != "session" {
		return ManageSubagentResult{}, refuse(CodeInvalidArg, "unknown scope %q; use once or session", req.Scope)
	}

	r.ensureWorkspaceAwake(ctx, true)

	fromp, all, err := r.callerAgentStrong(ctx, caller)
	if err != nil {
		return ManageSubagentResult{}, err
	}
	from := *fromp
	if from.Trigger {
		return ManageSubagentResult{}, refuse(CodeTrigger, "a trigger run cannot manage subagents")
	}
	if strings.TrimSpace(from.ThreadID) == "" {
		return ManageSubagentResult{}, refuse(CodeForbidden, "manage_subagent can only be called from a Workspace parent thread")
	}

	targetTID := ""
	targetPeerID := ""
	targetName := ""
	if tgt, err := target(req.Target, all); err == nil {
		targetTID = strings.TrimSpace(tgt.ThreadID)
		targetPeerID = tgt.ID
		targetName = name(tgt)
	} else {
		// Allow direct thread_id lookup even if the target hasn't synced yet.
		r.mu.Lock()
		if p, ok := r.wsPeers[req.Target]; ok {
			targetTID = p.ThreadID
			targetPeerID = p.ID
			targetName = p.Name
		}
		r.mu.Unlock()
		if targetTID == "" && strings.HasPrefix(req.Target, "thr-") {
			targetTID = req.Target
		}
		if targetTID == "" {
			return ManageSubagentResult{}, err
		}
	}
	if targetTID == "" {
		return ManageSubagentResult{}, refuse(CodeForbidden, "you can only manage your own delegated Workspace subagents")
	}

	wsResp, err := r.manageWorkspaceSubagent(ctx, WorkspaceManageSubagentRequest{
		FromID:         from.ID,
		FromThreadID:   from.ThreadID,
		TargetThreadID: targetTID,
		Action:         req.Action,
		AccessMode:     req.AccessMode,
		ApprovalID:     req.ApprovalID,
		Scope:          req.Scope,
	})
	if err != nil {
		return ManageSubagentResult{}, err
	}

	// Update local wsPeers immediately so subsequent agents_list / delegate_task
	// calls reflect the change with zero sync debounce lag.
	now := r.now()
	r.mu.Lock()
	if p, ok := r.wsPeers[targetTID]; ok {
		if wsResp.Settled {
			delete(r.wsPeers, targetTID)
			if p.Token != "" {
				delete(r.wsTokens, p.Token)
			}
		} else {
			if am := normalizeAccessMode(wsResp.AccessMode); am != "" {
				p.AccessMode = am
			}
			if wsResp.Status != "" {
				p.State = normalizeWorkspaceState(wsResp.Status)
			}
			p.UpdatedAt = now.UTC().Format(time.RFC3339)
			r.wsPeers[targetTID] = p
		}
		r.wsPeersDigest = workspacePeersFingerprint(r.wsPeers)
	}
	r.mu.Unlock()

	r.emitFeedEvent(RelayFeedEvent{
		Type:      "relay.peers",
		Timestamp: now.UTC().Format(time.RFC3339),
	})

	return ManageSubagentResult{
		ThreadID:   targetTID,
		PeerID:     targetPeerID,
		Name:       targetName,
		Action:     req.Action,
		AccessMode: wsResp.AccessMode,
		Status:     wsResp.Status,
		ApprovalID: wsResp.ApprovalID,
		Decision:   wsResp.Decision,
		Settled:    wsResp.Settled,
	}, nil
}

func (r *Relay) manageWorkspaceSubagent(ctx context.Context, req WorkspaceManageSubagentRequest) (WorkspaceManageSubagentResponse, error) {
	if r.cfg.WorkspaceManageSubagent != nil {
		return r.cfg.WorkspaceManageSubagent(ctx, req)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return WorkspaceManageSubagentResponse{}, fmt.Errorf("encode workspace manage_subagent: %w", err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		r.mu.Lock()
		r.reapDeadWorkspaceLocked()
		sock := r.wsCallbackSock
		expectedPID := r.wsPID
		verifyPeer := r.wsPID > 1 && r.wsStart != ""
		syncedAt := r.wsSyncedAt
		r.mu.Unlock()

		if sock == "" {
			if attempt == 0 && r.recoverWorkspaceBridge(ctx, expectedPID, syncedAt) {
				continue
			}
			return WorkspaceManageSubagentResponse{}, refuseHint(CodeNoReach, "open Workspace or check repose-workspace service",
				"workspace bridge is not connected on this machine")
		}

		reqCtx, cancel := context.WithTimeout(ctx, wsManageSubagentTimeout)
		client, cleanup := r.workspaceHTTPClient(wsManageSubagentTimeout, sock, expectedPID, verifyPeer)
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/subagent/manage", bytes.NewReader(raw))
		if err != nil {
			cleanup()
			cancel()
			return WorkspaceManageSubagentResponse{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(httpReq)
		if err != nil {
			cleanup()
			cancel()
			if attempt == 0 && (errors.Is(err, errWorkspaceBridgeDial) || errors.Is(err, errWorkspaceSocketMismatch)) &&
				r.recoverWorkspaceBridge(ctx, expectedPID, syncedAt) {
				continue
			}
			if errors.Is(err, errWorkspaceSocketMismatch) {
				return WorkspaceManageSubagentResponse{}, refuseHint(CodeNoReach, "workspace bridge socket changed; retry shortly",
					"workspace bridge socket peer did not match repose-workspace")
			}
			return WorkspaceManageSubagentResponse{}, refuseHint(CodeNoReach, "workspace daemon may be restarting; retry shortly",
				"could not reach repose-workspace to manage subagent")
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		cleanup()
		cancel()

		var out WorkspaceManageSubagentResponse
		_ = json.Unmarshal(body, &out)
		if resp.StatusCode == http.StatusOK {
			return out, nil
		}
		if (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) && out.Code == "" {
			return WorkspaceManageSubagentResponse{}, refuseHint(CodeNoReach, "update repose-workspace on this machine",
				"repose-workspace on this machine does not support manage_subagent yet")
		}
		code := out.Code
		if code == "" {
			code = CodeInvalidArg
		}
		reason := out.Reason
		if reason == "" {
			reason = fmt.Sprintf("repose-workspace refused manage_subagent (HTTP %d)", resp.StatusCode)
		}
		return WorkspaceManageSubagentResponse{}, refuseHint(code, out.Hint, "%s", reason)
	}
	return WorkspaceManageSubagentResponse{}, refuseHint(CodeNoReach, "workspace daemon may be restarting; retry shortly",
		"could not reach repose-workspace to manage subagent")
}
