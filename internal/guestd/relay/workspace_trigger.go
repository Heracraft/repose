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

// ErrWorkspaceTriggerUnavailable indicates repose-workspace is not running,
// not installed, or predates /internal/relay/trigger, so guestd/trigger may
// fall back to tmux (DECISIONS I-2771).
var ErrWorkspaceTriggerUnavailable = errors.New("workspace trigger bridge unavailable")

// WorkspaceTriggerRequest is POST /internal/relay/trigger from guestd to
// repose-workspace for an interactive trigger run (DECISIONS I-2771).
type WorkspaceTriggerRequest struct {
	RunID          string   `json:"run_id"`
	TriggerName    string   `json:"trigger_name"`
	Kind           string   `json:"kind"`
	Source         string   `json:"source"`
	Agent          string   `json:"agent"`
	Workdir        string   `json:"workdir"`
	Prompt         string   `json:"prompt"`
	PayloadPath    string   `json:"payload_path,omitempty"`
	HeadersPath    string   `json:"headers_path,omitempty"`
	PayloadPreview string   `json:"payload_preview,omitempty"`
	ReplayOf       string   `json:"replay_of,omitempty"`
	Env            []string `json:"env,omitempty"`
	TimeoutS       uint32   `json:"timeout_s,omitempty"`
}

// WorkspaceTriggerResponse is the JSON answer from POST /internal/relay/trigger.
type WorkspaceTriggerResponse struct {
	OK       bool   `json:"ok"`
	ThreadID string `json:"thread_id,omitempty"`
	Code     string `json:"code,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// WorkspaceTriggerCancelRequest is POST /internal/relay/trigger-cancel from
// guestd to repose-workspace when a trigger run times out or hits wall cap.
type WorkspaceTriggerCancelRequest struct {
	RunID    string `json:"run_id"`
	ThreadID string `json:"thread_id,omitempty"`
}

// WorkspaceTriggerDoneRequest is POST /relay/workspace/trigger-done on
// hooks.sock from repose-workspace to guestd when Turn 0 finishes (I-2771).
type WorkspaceTriggerDoneRequest struct {
	RunID    string `json:"run_id"`
	ThreadID string `json:"thread_id"`
	State    string `json:"state"`             // "done" | "failed"
	Reason   string `json:"reason,omitempty"`  // e.g. "not_logged_in", "agent_exit"
	Summary  string `json:"summary,omitempty"` // optional concise summary (never logged)
}

const (
	wsTriggerTimeout       = 15 * time.Second
	wsTriggerCancelTimeout = 5 * time.Second
)

// SetWorkspaceTriggerDoneSink registers the callback invoked when
// repose-workspace reports a trigger run's Turn 0 completion.
func (r *Relay) SetWorkspaceTriggerDoneSink(fn func(WorkspaceTriggerDoneRequest)) {
	r.mu.Lock()
	r.wsTriggerDone = fn
	r.mu.Unlock()
}

// WorkspaceThreadState returns the live state of a registered Workspace thread
// (e.g. "working", "needs_input", "idle") if currently known to guestd.
func (r *Relay) WorkspaceThreadState(threadID string) (string, bool) {
	if strings.TrimSpace(threadID) == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reapDeadWorkspaceLocked()
	p, ok := r.wsPeers[threadID]
	if !ok {
		return "", false
	}
	return p.State, true
}

// ReportWorkspaceTriggerDone verifies the repose-workspace caller via
// SO_PEERCRED and delivers the terminal trigger outcome to guestd/trigger.
func (r *Relay) ReportWorkspaceTriggerDone(pid int, req WorkspaceTriggerDoneRequest) error {
	if ok, reason := r.verifyWorkspaceCallerReason(pid); !ok {
		r.log.Warn("relay workspace trigger-done rejected", "event", "relay_workspace_rejected", "code", "unauthorized", "reason", reason)
		return refuse(CodeNoSender, "only repose-workspace may report trigger completion")
	}
	req.RunID = strings.TrimSpace(req.RunID)
	req.ThreadID = strings.TrimSpace(req.ThreadID)
	req.State = strings.TrimSpace(req.State)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.RunID == "" {
		return refuse(CodeInvalidArg, "run_id is required")
	}
	r.mu.Lock()
	fn := r.wsTriggerDone
	r.mu.Unlock()
	if fn != nil {
		fn(req)
	}
	r.log.Info("workspace trigger completed",
		"event", "trigger_run",
		"run_id", req.RunID,
		"state", req.State,
		"reason", req.Reason,
	)
	return nil
}

// DispatchWorkspaceTrigger sends an interactive trigger run to repose-workspace
// over the authenticated Unix callback socket, socket-activating the daemon if
// idle. Returns ErrWorkspaceTriggerUnavailable if Workspace is not running or
// predates /internal/relay/trigger.
func (r *Relay) DispatchWorkspaceTrigger(ctx context.Context, req WorkspaceTriggerRequest) (WorkspaceTriggerResponse, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return WorkspaceTriggerResponse{}, fmt.Errorf("encode workspace trigger: %w", err)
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
			return WorkspaceTriggerResponse{}, ErrWorkspaceTriggerUnavailable
		}

		reqCtx, cancel := context.WithTimeout(ctx, wsTriggerTimeout)
		client, cleanup := r.workspaceHTTPClient(wsTriggerTimeout, sock, expectedPID, verifyPeer)
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/trigger", bytes.NewReader(raw))
		if err != nil {
			cleanup()
			cancel()
			return WorkspaceTriggerResponse{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(httpReq)
		if err != nil {
			cleanup()
			cancel()
			canRetry := attempt == 0 && (errors.Is(err, errWorkspaceBridgeDial) || errors.Is(err, errWorkspaceSocketMismatch))
			if canRetry && r.recoverWorkspaceBridge(ctx, expectedPID, syncedAt) {
				continue
			}
			if errors.Is(err, errWorkspaceBridgeDial) || errors.Is(err, errWorkspaceSocketMismatch) {
				return WorkspaceTriggerResponse{}, ErrWorkspaceTriggerUnavailable
			}
			return WorkspaceTriggerResponse{}, fmt.Errorf("workspace trigger request: %w", err)
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		_ = resp.Body.Close()
		cleanup()
		cancel()

		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusServiceUnavailable {
			return WorkspaceTriggerResponse{}, ErrWorkspaceTriggerUnavailable
		}
		var out WorkspaceTriggerResponse
		_ = json.Unmarshal(body, &out)
		if resp.StatusCode != http.StatusOK {
			msg := strings.TrimSpace(out.Reason)
			if msg == "" {
				msg = fmt.Sprintf("workspace trigger returned %d", resp.StatusCode)
			}
			return out, errors.New(msg)
		}
		if strings.TrimSpace(out.ThreadID) == "" {
			return out, errors.New("workspace trigger returned empty thread_id")
		}
		return out, nil
	}
	return WorkspaceTriggerResponse{}, ErrWorkspaceTriggerUnavailable
}

// CancelWorkspaceTrigger asks repose-workspace to abort an in-flight trigger
// thread turn when guestd enforces timeout or wall cap (I-2771).
func (r *Relay) CancelWorkspaceTrigger(ctx context.Context, runID, threadID string) error {
	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	sock := r.wsCallbackSock
	expectedPID := r.wsPID
	verifyPeer := r.wsPID > 1 && r.wsStart != ""
	r.mu.Unlock()
	if sock == "" {
		return nil
	}
	raw, err := json.Marshal(WorkspaceTriggerCancelRequest{
		RunID:    runID,
		ThreadID: threadID,
	})
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, wsTriggerCancelTimeout)
	defer cancel()
	client, cleanup := r.workspaceHTTPClient(wsTriggerCancelTimeout, sock, expectedPID, verifyPeer)
	defer cleanup()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/trigger-cancel", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
	_ = resp.Body.Close()
	return nil
}
