package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ControlPlaneTriggerRequest is POST /internal/relay/trigger from guestd when
// an interactive control-plane trigger fires (DECISIONS I-2771).
type ControlPlaneTriggerRequest struct {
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

// ControlPlaneTriggerResponse is returned to guestd from POST /internal/relay/trigger.
type ControlPlaneTriggerResponse struct {
	OK       bool   `json:"ok"`
	ThreadID string `json:"thread_id,omitempty"`
	Code     string `json:"code,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// ControlPlaneTriggerCancelRequest is POST /internal/relay/trigger-cancel from
// guestd when a trigger run exceeds timeout or wall cap.
type ControlPlaneTriggerCancelRequest struct {
	RunID    string `json:"run_id"`
	ThreadID string `json:"thread_id,omitempty"`
}

// ControlPlaneTriggerDoneRequest is POST /relay/workspace/trigger-done on
// guestd's hooks.sock when Turn 0 of an interactive trigger thread finishes.
type ControlPlaneTriggerDoneRequest struct {
	RunID    string `json:"run_id"`
	ThreadID string `json:"thread_id"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

func (b *relayBridge) handleTrigger(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSONError(w, http.StatusForbidden, "unauthorized peer")
		return
	}
	b.mu.Lock()
	leaving := b.closed || b.leaving
	if !leaving {
		b.deliverWG.Add(1)
	}
	b.mu.Unlock()
	if leaving {
		writeJSON(w, http.StatusServiceUnavailable, ControlPlaneTriggerResponse{
			OK:     false,
			Code:   "unavailable",
			Reason: "workspace daemon is restarting",
		})
		return
	}
	defer b.deliverWG.Done()

	var req ControlPlaneTriggerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ControlPlaneTriggerResponse{
			OK:     false,
			Code:   "invalid_argument",
			Reason: "malformed json",
		})
		return
	}
	if strings.TrimSpace(req.RunID) == "" || strings.TrimSpace(req.TriggerName) == "" {
		writeJSON(w, http.StatusBadRequest, ControlPlaneTriggerResponse{
			OK:     false,
			Code:   "invalid_argument",
			Reason: "run_id and trigger_name are required",
		})
		return
	}
	if b.server == nil || b.server.runner == nil {
		writeJSON(w, http.StatusServiceUnavailable, ControlPlaneTriggerResponse{
			OK:     false,
			Code:   "unavailable",
			Reason: "workspace runner unavailable",
		})
		return
	}
	threadID, err := b.server.runner.SpawnControlPlaneTrigger(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ControlPlaneTriggerResponse{
			OK:     false,
			Code:   "trigger_error",
			Reason: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, ControlPlaneTriggerResponse{
		OK:       true,
		ThreadID: threadID,
	})
}

func (b *relayBridge) handleTriggerCancel(w http.ResponseWriter, r *http.Request) {
	if !b.authorizePeer(r) {
		writeJSONError(w, http.StatusForbidden, "unauthorized peer")
		return
	}
	var req ControlPlaneTriggerCancelRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed json")
		return
	}
	if b.server != nil && b.server.runner != nil {
		b.server.runner.CancelControlPlaneTrigger(req.RunID, req.ThreadID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ReportTriggerDone delivers a trigger run's terminal state back to guestd over
// hooks.sock with bounded retries so a transient guestd reload does not lose it.
func (b *relayBridge) ReportTriggerDone(req ControlPlaneTriggerDoneRequest) {
	if b == nil || b.server == nil || strings.TrimSpace(b.server.hooksSocketPath) == "" {
		return
	}
	backoffs := []time.Duration{0, 250 * time.Millisecond, 1 * time.Second}
	for _, wait := range backoffs {
		if wait > 0 {
			time.Sleep(wait)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ok := b.postToGuestd(ctx, "/relay/workspace/trigger-done", req)
		cancel()
		if ok {
			return
		}
	}
}

// SpawnControlPlaneTrigger creates (or idempotently returns for a duplicate
// run_id) a live Workspace thread for an interactive control-plane trigger run
// dispatched by guestd (DECISIONS I-2771).
func (r *ThreadRunner) SpawnControlPlaneTrigger(ctx context.Context, req ControlPlaneTriggerRequest) (string, error) {
	runID := strings.TrimSpace(req.RunID)
	trigName := strings.TrimSpace(req.TriggerName)
	prompt := strings.TrimSpace(req.Prompt)
	if runID == "" || trigName == "" {
		return "", errors.New("run_id and trigger_name are required")
	}
	if prompt == "" {
		return "", errors.New("prompt is required")
	}

	machine := r.fleet.LocalSlug()
	agent := matchAgentKind(req.Agent)
	if agent == "" {
		agent = AgentClaude
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return "", errors.New("workspace runner is closing")
	}
	if r.triggerRunThreads == nil {
		r.triggerRunThreads = make(map[string]string)
	}
	if existing, ok := r.triggerRunThreads[runID]; ok && existing != "" {
		r.mu.Unlock()
		return existing, nil
	}

	now := time.Now().UTC()
	threadID := "thr-" + shortRandHex(6)
	r.triggerRunThreads[runID] = threadID
	// Bound run_id idempotency map size to prevent unbounded growth.
	if len(r.triggerRunThreads) > 512 {
		for oldRun := range r.triggerRunThreads {
			if oldRun != runID {
				delete(r.triggerRunThreads, oldRun)
				if len(r.triggerRunThreads) <= 256 {
					break
				}
			}
		}
	}
	r.mu.Unlock()

	wt := strings.TrimSpace(req.Workdir)
	branch := "main"
	if wt == "" {
		wt = r.fleet.LocalRepo()
	}
	if wt != "" {
		wts := r.discoverWorktreesCached(ctx, r.fleet.LocalRepo())
		resolvedWT, resolvedBranch := ResolveWorktreeForPath(wt, wts)
		if resolvedWT != "" {
			wt = resolvedWT
		}
		if resolvedBranch != "" {
			branch = resolvedBranch
		}
	}

	originKind := "schedule"
	if strings.EqualFold(strings.TrimSpace(req.Kind), "route") || strings.EqualFold(strings.TrimSpace(req.Kind), "webhook") {
		originKind = "webhook"
	}
	originRoute := strings.TrimSpace(req.Source)
	if originRoute == "" {
		originRoute = originKind
	}
	origin := &TriggerOrigin{
		Kind:           originKind,
		Route:          originRoute,
		TriggerName:    trigName,
		ReceivedAt:     now.Format(time.RFC3339),
		StatusCode:     200,
		PayloadPreview: req.PayloadPreview,
	}

	title := fmt.Sprintf("Trigger: %s", trigName)
	if strings.TrimSpace(req.ReplayOf) != "" {
		title = fmt.Sprintf("Replay: %s", trigName)
	}
	model := r.defaultModelForMachine(ctx, machine, agent)
	turnID := "turn-" + shortRandHex(5)
	td := &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:            threadID,
			Machine:       machine,
			Title:         title,
			Agent:         agent,
			Model:         model,
			Worktree:      wt,
			Branch:        branch,
			AccessMode:    AccessFull,
			Bucket:        BucketActive,
			Status:        "working",
			StatusLine:    "Running trigger " + trigName,
			TriggerOrigin: origin,
			TurnCount:     1,
			UpdatedAt:     now.Format(time.RFC3339),
			CreatedAt:     now.Format(time.RFC3339),
		},
		Turns: []Turn{
			{
				ID:          turnID,
				Index:       0,
				Prompt:      prompt,
				CreatedAt:   now.Format(time.RFC3339),
				Steps:       []ToolStep{},
				AssistantMD: "",
				Streaming:   true,
				EditedFiles: []string{},
				AccessMode:  AccessFull,
				Agent:       agent,
			},
		},
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	}

	extraEnv := make([]string, 0, len(req.Env)+1)
	for _, kv := range req.Env {
		if strings.Contains(kv, "=") && !strings.HasPrefix(kv, "REPOSE_WINDOW=") {
			extraEnv = append(extraEnv, kv)
		}
	}
	extraEnv = append(extraEnv, "REPOSE_WINDOW=ws:"+threadID)

	k := threadKey(machine, threadID)
	runCtx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	r.mu.Lock()
	if r.closed {
		delete(r.triggerRunThreads, runID)
		r.mu.Unlock()
		cancel()
		return "", errors.New("workspace runner is closing")
	}
	if r.triggerExtraEnv == nil {
		r.triggerExtraEnv = make(map[string][]string)
	}
	r.triggerExtraEnv[k] = extraEnv
	r.managed[k] = td
	r.active[k] = &activeRun{cancel: cancel, turnID: turnID, agent: agent, done: runDone}
	r.markPersistDirtyLocked(machine, threadID)
	cp := cloneThreadDetail(td)
	r.mu.Unlock()

	r.publishThread(cp)
	r.triggerRelaySync()
	startRef := r.turnStarts(machine, threadID, turnID, prompt, nil)

	go func() {
		r.executeTurn(runCtx, machine, threadID, turnID, prompt, nil, nil, runDone, nil, startRef)
		state := "done"
		reason := ""
		r.mu.Lock()
		if cur, ok := r.managed[k]; ok {
			if cur.Status == "error" || runCtx.Err() != nil {
				state = "failed"
				errMsg := cur.StatusLine
				if len(cur.Turns) > 0 && cur.Turns[0].ErrorCode == "not_logged_in" {
					reason = "not_logged_in"
				} else {
					reason = classifyWorkspaceTriggerFailure(errMsg, runCtx.Err())
				}
			}
		} else if runCtx.Err() != nil {
			state = "failed"
			reason = "agent_exit"
		}
		bridge := r.relayBridge.Load()
		r.mu.Unlock()

		if bridge != nil {
			bridge.ReportTriggerDone(ControlPlaneTriggerDoneRequest{
				RunID:    runID,
				ThreadID: threadID,
				State:    state,
				Reason:   reason,
			})
		}
	}()

	return threadID, nil
}

// CancelControlPlaneTrigger aborts an active trigger thread turn when guestd
// enforces timeout or wall cap.
func (r *ThreadRunner) CancelControlPlaneTrigger(runID, threadID string) {
	machine := r.fleet.LocalSlug()
	r.mu.Lock()
	if strings.TrimSpace(threadID) == "" && r.triggerRunThreads != nil {
		threadID = r.triggerRunThreads[strings.TrimSpace(runID)]
	}
	if strings.TrimSpace(threadID) == "" {
		r.mu.Unlock()
		return
	}
	k := threadKey(machine, threadID)
	ar := r.active[k]
	r.mu.Unlock()
	if ar != nil && ar.cancel != nil {
		ar.cancel()
	}
}

func classifyWorkspaceTriggerFailure(lastErr string, ctxErr error) string {
	lower := strings.ToLower(strings.TrimSpace(lastErr))
	if strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "authentication_failed") ||
		strings.Contains(lower, "oauth") ||
		strings.Contains(lower, "please run /login") {
		return "not_logged_in"
	}
	if ctxErr != nil {
		return "timeout"
	}
	return "agent_exit"
}
