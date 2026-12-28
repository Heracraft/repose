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
	"unicode/utf8"

	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/relaymcp"
)

// SpawnRequest is the JSON input for POST /relay/delegate (delegate_task, I-2604, I-2645).
type SpawnRequest struct {
	Agent       string `json:"agent,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Title       string `json:"title,omitempty"`
	Role        string `json:"role,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	Dir         string `json:"dir,omitempty"`
	NewWorktree bool   `json:"new_worktree,omitempty"`
	Branch      string `json:"branch,omitempty"`
	BaseBranch  string `json:"base_branch,omitempty"`
	AccessMode  string `json:"access_mode,omitempty"`
	TopLevel    bool   `json:"top_level,omitempty"`
	Notify      *bool  `json:"notify,omitempty"`
	RequestID   string `json:"request_id,omitempty"`
}

// SpawnResult is the JSON answer from POST /relay/delegate (delegate_task, I-2604, I-2645).
type SpawnResult struct {
	ThreadID       string `json:"thread_id"`
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	Subagent       bool   `json:"subagent,omitempty"`
	Role           string `json:"role,omitempty"`
	PeerID         string `json:"peer_id"`
	Name           string `json:"name"`
	Title          string `json:"title"`
	Agent          string `json:"agent"`
	Model          string `json:"model,omitempty"`
	AccessMode     string `json:"access_mode"`
	Dir            string `json:"dir,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Status         string `json:"status"` // idle | working
	Subscribed     bool   `json:"subscribed"`
	Replayed       bool   `json:"replayed,omitempty"`
	Hint           string `json:"hint,omitempty"`
}

// WorkspaceSpawnRequest is POST /internal/relay/delegate from guestd to repose-workspace.
type WorkspaceSpawnRequest struct {
	FromID                string `json:"from_id"`
	FromName              string `json:"from_name"`
	FromAgent             string `json:"from_agent,omitempty"`
	FromThreadID          string `json:"from_thread_id,omitempty"`
	FromDir               string `json:"from_dir,omitempty"`
	CallerAccessMode      string `json:"caller_access_mode,omitempty"`
	Agent                 string `json:"agent,omitempty"`
	Title                 string `json:"title,omitempty"`
	Role                  string `json:"role,omitempty"`
	PromptHint            string `json:"prompt_hint,omitempty"`
	Model                 string `json:"model,omitempty"`
	Effort                string `json:"effort,omitempty"`
	Dir                   string `json:"dir,omitempty"`
	NewWorktree           bool   `json:"new_worktree,omitempty"`
	Branch                string `json:"branch,omitempty"`
	BaseBranch            string `json:"base_branch,omitempty"`
	AccessMode            string `json:"access_mode,omitempty"`
	MaxActiveThreads      int    `json:"max_active_threads,omitempty"`
	MaxWorkingThreads     int    `json:"max_working_threads,omitempty"`
	MaxSpawnedOpenThreads int    `json:"max_spawned_open_threads,omitempty"`
	TopLevel              bool   `json:"top_level,omitempty"`
}

// WorkspaceSpawnResponse is the JSON answer from POST /internal/relay/spawn.
type WorkspaceSpawnResponse struct {
	Peer          WorkspacePeer `json:"peer"`
	SyncGen       uint64        `json:"sync_gen,omitempty"`
	Model         string        `json:"model,omitempty"`
	AccessMode    string        `json:"access_mode,omitempty"`
	Dir           string        `json:"dir,omitempty"`
	Branch        string        `json:"branch,omitempty"`
	DefaultNotify bool          `json:"default_notify,omitempty"`
	Code          string        `json:"code,omitempty"`
	Reason        string        `json:"reason,omitempty"`
	Hint          string        `json:"hint,omitempty"`
}

type spawnRecord struct {
	Result SpawnResult
	At     time.Time
}

// AccessModeRank orders Workspace permission modes from narrowest to broadest (I-2604).
func AccessModeRank(mode string) int {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plan":
		return 0
	case "supervised":
		return 1
	case "full":
		return 2
	default:
		return -1
	}
}

func normalizeAccessMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plan":
		return "plan"
	case "supervised":
		return "supervised"
	case "full":
		return "full"
	default:
		return ""
	}
}

func validSpawnAgent(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "claude", "codex", "agy", "gemini", "opencode", "pi":
		return true
	default:
		return false
	}
}

func validSpawnEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func validRequestID(id string) bool {
	if id == "" {
		return true
	}
	if len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

// Spawn creates a new top-level Workspace thread for the caller at pid.
func (r *Relay) Spawn(ctx context.Context, pid int, req SpawnRequest) (SpawnResult, error) {
	return r.SpawnAs(ctx, Caller{PID: pid}, req)
}

// SpawnAs creates a new top-level Workspace thread for caller (PID + optional Workspace token, I-2604).
func (r *Relay) SpawnAs(ctx context.Context, caller Caller, req SpawnRequest) (SpawnResult, error) {
	start := r.now()
	res, err := r.spawn(ctx, caller, req)
	outcome := "ok"
	if err != nil {
		outcome = AsRefusal(err).Code
	}
	r.log.Info("relay delegate",
		"event", "relay_delegate",
		"agent", strings.ToLower(strings.TrimSpace(req.Agent)),
		"outcome", outcome,
		"subagent", !req.TopLevel,
		"new_worktree", req.NewWorktree,
		"notify", res.Subscribed,
		"bytes", len(req.Prompt),
		"replayed", res.Replayed,
		"duration_ms", r.now().Sub(start).Milliseconds(),
	)
	return res, err
}

func (r *Relay) spawn(ctx context.Context, caller Caller, req SpawnRequest) (SpawnResult, error) {
	if !r.enabled() {
		return SpawnResult{}, errOff()
	}

	req.Agent = strings.ToLower(strings.TrimSpace(req.Agent))
	req.Title = strings.TrimSpace(req.Title)
	req.Role = strings.ToLower(strings.TrimSpace(req.Role))
	if len(req.Role) > 32 {
		req.Role = truncateUTF8Bytes(req.Role, 32)
	}
	req.Model = strings.TrimSpace(req.Model)
	req.Effort = strings.ToLower(strings.TrimSpace(req.Effort))
	req.Dir = strings.TrimSpace(req.Dir)
	req.Branch = strings.TrimSpace(req.Branch)
	req.BaseBranch = strings.TrimSpace(req.BaseBranch)
	req.AccessMode = strings.ToLower(strings.TrimSpace(req.AccessMode))
	req.RequestID = strings.TrimSpace(req.RequestID)
	prompt := strings.TrimSpace(req.Prompt)

	if !req.TopLevel && prompt == "" {
		return SpawnResult{}, refuseHint(CodeInvalidArg, "pass a prompt to delegate a task, or set top_level=true to open an idle sidebar thread",
			"prompt is required when delegating a subagent")
	}
	if len(prompt) > SpawnPromptCap {
		return SpawnResult{}, refuseHint(CodeInvalidArg, "write longer briefs to a file in the checkout and reference its path",
			"a prompt of %d bytes; at most %d", len(prompt), SpawnPromptCap)
	}
	if req.Agent != "" && !validSpawnAgent(req.Agent) {
		return SpawnResult{}, refuse(CodeInvalidArg, "unknown agent %q; use claude, codex, agy, gemini, opencode, or pi", req.Agent)
	}
	if !validSpawnEffort(req.Effort) {
		return SpawnResult{}, refuse(CodeInvalidArg, "unknown effort %q; use low, medium, high, xhigh, or max", req.Effort)
	}
	if req.AccessMode != "" && AccessModeRank(req.AccessMode) < 0 {
		return SpawnResult{}, refuse(CodeInvalidArg, "unknown access_mode %q; use plan, supervised, or full", req.AccessMode)
	}
	if req.Dir != "" && req.NewWorktree {
		return SpawnResult{}, refuse(CodeInvalidArg, "cannot set both dir and new_worktree")
	}
	if !req.NewWorktree && (req.Branch != "" || req.BaseBranch != "") {
		return SpawnResult{}, refuse(CodeInvalidArg, "branch and base_branch require new_worktree=true")
	}
	if !validRequestID(req.RequestID) {
		return SpawnResult{}, refuse(CodeInvalidArg, "invalid request_id; use up to 128 visible ASCII characters")
	}

	// Wake repose-workspace on demand (even if nobody opened Workspace yet).
	r.ensureWorkspaceAwake(ctx, true)

	fromp, all, err := r.callerAgent(ctx, caller)
	if err != nil {
		return SpawnResult{}, err
	}
	from := *fromp
	if from.Trigger {
		return SpawnResult{}, refuse(CodeTrigger, "a trigger run cannot spawn threads")
	}

	fk := key(from)
	now := r.now()
	idKey := ""
	if req.RequestID != "" {
		idKey = fk + "\x00" + req.RequestID
	}

	r.mu.Lock()
	r.pruneSpawnIDsLocked(now)
	if idKey != "" {
		if rec, ok := r.spawnIDs[idKey]; ok {
			out := rec.Result
			out.Replayed = true
			r.mu.Unlock()
			return out, nil
		}
		if r.spawnInFlight[idKey] {
			r.mu.Unlock()
			return SpawnResult{}, refuseHint(CodeBusy, "wait for the first "+relaymcp.ToolDelegate+" call to finish before retrying",
				"a delegation with request_id %s is already in flight", req.RequestID)
		}
	}

	// Determine caller's permission ceiling: Workspace threads carry their
	// live AccessMode (defaulting to supervised if unset on an older sync),
	// while tmux callers run with full guest permissions.
	callerAccess := "full"
	if from.ThreadID != "" {
		if peer, ok := r.wsPeers[from.ThreadID]; ok && peer.AccessMode != "" {
			callerAccess = peer.AccessMode
		}
	}
	effectiveAccess := req.AccessMode
	if effectiveAccess == "" {
		effectiveAccess = callerAccess
	}
	if AccessModeRank(effectiveAccess) > AccessModeRank(callerAccess) {
		r.mu.Unlock()
		return SpawnResult{}, refuseHint(CodeAccessEscalation,
			fmt.Sprintf("omit access_mode or pass %s", callerAccess),
			"cannot spawn a %s thread from a %s thread", effectiveAccess, callerAccess)
	}

	callerDepth := r.spawnDepthLocked(from)
	childDepth := callerDepth + 1
	r.spawnSender[fk] = prune(r.spawnSender[fk], now, time.Minute)
	r.spawnGlobal = prune(r.spawnGlobal, now, time.Hour)
	maxWorking, maxSpawnedOpen := r.spawnCaps()
	workingThreads := 0
	spawnedOpenThreads := 0
	for _, p := range r.wsPeers {
		if p.State == sample.StateWorking {
			workingThreads++
		}
		if strings.TrimSpace(p.SpawnedBy) != "" {
			spawnedOpenThreads++
		}
	}
	switch {
	case callerDepth >= MaxSpawnDepth:
		r.mu.Unlock()
		return SpawnResult{}, refuseHint(CodeSpawnDepth,
			"reply to your parent or do this step directly instead of delegating deeper",
			"delegation depth limit reached (%d); cannot delegate from depth %d", MaxSpawnDepth, callerDepth)
	case len(r.spawnSender[fk]) >= SpawnPerMinute:
		wait := retryAfterSeconds(r.spawnSender[fk], now, time.Minute)
		r.mu.Unlock()
		return SpawnResult{}, refuseRetry(CodeRate, wait,
			fmt.Sprintf("wait %ds before spawning more threads", wait),
			"this agent spawned %d threads in the last minute", SpawnPerMinute)
	case len(r.spawnGlobal) >= SpawnPerHour:
		wait := retryAfterSeconds(r.spawnGlobal, now, time.Hour)
		r.mu.Unlock()
		return SpawnResult{}, refuseRetry(CodeRate, wait,
			fmt.Sprintf("reuse existing threads with agent_send or wait %ds before spawning more", wait),
			"this machine spawned %d threads in the last hour", SpawnPerHour)
	case spawnedOpenThreads >= maxSpawnedOpen:
		r.mu.Unlock()
		return SpawnResult{}, refuseHint(CodeSpawnLimit, "reuse an existing thread with agent_send or mark finished threads done",
			"this machine already has %d open agent-spawned Workspace threads (limit %d for this machine size)", spawnedOpenThreads, maxSpawnedOpen)
	case prompt != "" && workingThreads >= maxWorking:
		r.mu.Unlock()
		return SpawnResult{}, refuseHint(CodeSpawnLimit, "wait for a working thread to finish or resize the machine for more concurrency",
			"this machine already has %d working Workspace threads (limit %d for this machine size)", workingThreads, maxWorking)
	}

	r.names[fk] = peerName{label: label(from), id: from.ID, window: name(from), seen: now}
	if idKey != "" {
		r.spawnInFlight[idKey] = true
	}
	wsDaemonAgents := make(map[string]bool, len(r.wsDaemonPIDs))
	for _, ag := range r.wsDaemonPIDs {
		wsDaemonAgents[ag] = true
	}
	r.mu.Unlock()

	if idKey != "" {
		defer func() {
			r.mu.Lock()
			delete(r.spawnInFlight, idKey)
			r.mu.Unlock()
		}()
	}

	// Truncate prompt hint on a valid UTF-8 boundary for auto-title derivation
	// so spawn creation does not transfer huge payloads twice.
	promptHint := truncateUTF8Bytes(prompt, 256)
	// Forward req.AccessMode verbatim (empty when omitted) so repose-workspace
	// inherits the caller's live AccessMode even if it changed since the last sync,
	// while still refusing any explicit escalation above callerAccess.
	wsReq := WorkspaceSpawnRequest{
		FromID:                from.ID,
		FromName:              name(from),
		FromAgent:             from.Agent,
		FromThreadID:          from.ThreadID,
		FromDir:               from.Dir,
		CallerAccessMode:      callerAccess,
		Agent:                 req.Agent,
		Title:                 req.Title,
		Role:                  req.Role,
		PromptHint:            promptHint,
		Model:                 req.Model,
		Effort:                req.Effort,
		Dir:                   req.Dir,
		NewWorktree:           req.NewWorktree,
		Branch:                req.Branch,
		BaseBranch:            req.BaseBranch,
		AccessMode:            req.AccessMode,
		MaxWorkingThreads:     maxWorking,
		MaxSpawnedOpenThreads: maxSpawnedOpen,
		TopLevel:              req.TopLevel,
	}

	wsResp, err := r.spawnWorkspace(ctx, wsReq)
	if err != nil {
		return SpawnResult{}, err
	}

	peer := wsResp.Peer
	peer.ThreadID = strings.TrimSpace(peer.ThreadID)
	peer.ID = strings.TrimSpace(peer.ID)
	if peer.ThreadID == "" || peer.ID == "" {
		return SpawnResult{}, refuse(CodeNoReach, "workspace bridge returned an incomplete thread record")
	}
	peer.Agent = normalizeWorkspaceAgent(peer.Agent)
	peer.Name = sanitizeWorkspacePeerName(peer.Name, peer.Agent, peer.ThreadID)
	peer.State = normalizeWorkspaceState(peer.State)
	if strings.TrimSpace(peer.SpawnedBy) == "" {
		peer.SpawnedBy = from.ID
	}
	if strings.TrimSpace(peer.UpdatedAt) == "" {
		peer.UpdatedAt = now.UTC().Format(time.RFC3339)
	}
	if peer.AccessMode == "" {
		peer.AccessMode = normalizeAccessMode(wsResp.AccessMode)
	}
	if peer.AccessMode == "" {
		peer.AccessMode = effectiveAccess
	}
	peer.SpawnGen = wsResp.SyncGen

	childAgent := workspacePeerToRelayAgent(peer)
	childKey := key(childAgent)
	spawnMsgID := newID()
	sayID := "spawn-" + newID()
	wantNotify := !req.TopLevel || wsResp.DefaultNotify // subagents and goal-lead spawns default to notify=true; other top-level threads default to false (I-2645, I-2716)
	if req.Notify != nil {
		wantNotify = *req.Notify
	}
	subscribed := wantNotify && prompt != ""

	r.mu.Lock()
	// Register the spawned thread immediately so agents_list, agent_send, and
	// the child's own first MCP call succeed with zero debounce gap.
	r.wsPeers[peer.ThreadID] = peer
	if tok := strings.TrimSpace(peer.Token); len(tok) >= 32 {
		r.wsTokens[tok] = peer.ThreadID
	}
	r.wsPeersDigest = workspacePeersFingerprint(r.wsPeers)
	r.wsHadPeers = true
	r.names[childKey] = peerName{label: label(childAgent), id: childAgent.ID, window: name(childAgent), seen: now}
	r.spawnDepth[childKey] = childDepth
	r.fromBroadcast[childKey] = r.fromBroadcast[fk]
	r.spawnSender[fk] = append(r.spawnSender[fk], now)
	r.spawnGlobal = append(r.spawnGlobal, now)
	if subscribed {
		// repose-workspace omits KindPrompt for peer-origin turns (runner.go),
		// so subscribe directly in r.subs BEFORE deliverWorkspace (avoiding a
		// race with fast turn completion) and leave r.arms untouched so a later
		// human prompt resets spawn depth and broadcast state cleanly.
		r.subs[childKey] = append(r.subs[childKey], sub{key: fk, msgID: spawnMsgID})
	}
	r.mu.Unlock()

	r.emitFeedEvent(RelayFeedEvent{
		Type:      "relay.peers",
		Timestamp: now.UTC().Format(time.RFC3339),
	})

	status := sample.StateIdle
	if prompt != "" {
		allWithChild := append(all, childAgent)
		fromCanSend := canSendWithDaemons(from, allWithChild, wsDaemonAgents)
		targetCanSend := canSendWithDaemons(childAgent, allWithChild, wsDaemonAgents)
		_, derr := r.deliverWorkspace(ctx, WorkspaceDeliverRequest{
			SayID:         sayID,
			ThreadID:      peer.ThreadID,
			MsgID:         spawnMsgID,
			FromID:        from.ID,
			FromName:      name(from),
			FromLabel:     label(from),
			FromAgent:     from.Agent,
			FromThreadID:  from.ThreadID,
			FromBranch:    from.Branch,
			FromCanSend:   fromCanSend,
			TargetCanSend: targetCanSend,
			Text:          prompt,
			IsSpawn:       true,
			Timestamp:     now.UTC().Format(time.RFC3339),
		})
		if derr != nil {
			if subscribed {
				r.mu.Lock()
				r.dropSubLocked(childKey, fk, spawnMsgID)
				r.mu.Unlock()
			}
			return SpawnResult{}, derr
		}
		status = sample.StateWorking
		r.mu.Lock()
		if cur, ok := r.wsPeers[peer.ThreadID]; ok {
			cur.State = sample.StateWorking
			r.wsPeers[peer.ThreadID] = cur
			r.wsPeersDigest = workspacePeersFingerprint(r.wsPeers)
		}
		r.mu.Unlock()

		r.emit(childAgent, label(from))
		r.emitFeedEvent(RelayFeedEvent{
			Type:         "relay.message",
			ID:           spawnMsgID,
			From:         from.ID,
			FromName:     name(from),
			FromAgent:    from.Agent,
			FromThreadID: from.ThreadID,
			FromBranch:   from.Branch,
			To:           childAgent.ID,
			ToName:       name(childAgent),
			ToAgent:      childAgent.Agent,
			ToThreadID:   childAgent.ThreadID,
			ToBranch:     childAgent.Branch,
			Body:         prompt,
			Status:       "delivered",
			Timestamp:    now.UTC().Format(time.RFC3339),
		})
	}

	outDir := wsResp.Dir
	if outDir == "" {
		outDir = peer.Dir
	}
	outBranch := wsResp.Branch
	if outBranch == "" {
		outBranch = peer.Branch
	}
	out := SpawnResult{
		ThreadID:       peer.ThreadID,
		ParentThreadID: peer.ParentThreadID,
		Subagent:       peer.IsSubagent,
		Role:           peer.Role,
		PeerID:         peer.ID,
		Name:           peer.Name,
		Title:          peer.Title,
		Agent:          peer.Agent,
		Model:          wsResp.Model,
		AccessMode:     peer.AccessMode,
		Dir:            outDir,
		Branch:         outBranch,
		Status:         status,
		Subscribed:     subscribed,
	}
	if subscribed && peer.IsSubagent {
		out.Hint = "End turn; wake is automatic."
	}
	if h := strings.TrimSpace(wsResp.Hint); h != "" {
		if out.Hint != "" {
			out.Hint += " " + h
		} else {
			out.Hint = h
		}
	}

	if idKey != "" {
		r.mu.Lock()
		r.rememberSpawnLocked(idKey, out, now)
		r.mu.Unlock()
	}
	return out, nil
}

func (r *Relay) rememberSpawnLocked(idKey string, res SpawnResult, now time.Time) {
	if _, existed := r.spawnIDs[idKey]; !existed {
		r.spawnIDOrder = append(r.spawnIDOrder, idKey)
	}
	r.spawnIDs[idKey] = spawnRecord{Result: res, At: now}
	for len(r.spawnIDOrder) > SpawnIDsKept {
		old := r.spawnIDOrder[0]
		r.spawnIDOrder = r.spawnIDOrder[1:]
		delete(r.spawnIDs, old)
	}
}

func (r *Relay) pruneSpawnIDsLocked(now time.Time) {
	if len(r.spawnIDOrder) == 0 {
		return
	}
	kept := r.spawnIDOrder[:0]
	for _, k := range r.spawnIDOrder {
		rec, ok := r.spawnIDs[k]
		if !ok || now.Sub(rec.At) >= EventTTL {
			delete(r.spawnIDs, k)
			continue
		}
		kept = append(kept, k)
	}
	r.spawnIDOrder = kept
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func (r *Relay) dropSubLocked(targetKey, subKey, msgID string) {
	ss := r.subs[targetKey]
	if len(ss) == 0 {
		return
	}
	kept := ss[:0]
	for _, s := range ss {
		if s.key != subKey || s.msgID != msgID {
			kept = append(kept, s)
		}
	}
	if len(kept) == 0 {
		delete(r.subs, targetKey)
	} else {
		r.subs[targetKey] = kept
	}
}

// spawnWorkspace posts a thread-spawn request to repose-workspace over relay.sock.
// Like deliverWorkspace, it retries once ONLY on dial/peercred failure before any
// HTTP bytes leave guestd so a thread or worktree is never double-created.
func (r *Relay) spawnWorkspace(ctx context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error) {
	if r.cfg.WorkspaceSpawn != nil {
		return r.cfg.WorkspaceSpawn(ctx, req)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return WorkspaceSpawnResponse{}, fmt.Errorf("encode workspace spawn: %w", err)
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
			r.log.Warn("workspace relay spawn failed",
				"event", "relay_workspace_spawn_failed",
				"reason", "not_connected",
				"retried", attempt > 0,
			)
			return WorkspaceSpawnResponse{}, refuseHint(CodeNoReach, "open Workspace or check repose-workspace service",
				"workspace bridge is not connected on this machine")
		}

		reqCtx, cancel := context.WithTimeout(ctx, wsSpawnTimeout)
		client, cleanup := r.workspaceHTTPClient(wsSpawnTimeout, sock, expectedPID, verifyPeer)
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/delegate", bytes.NewReader(raw))
		if err != nil {
			cleanup()
			cancel()
			return WorkspaceSpawnResponse{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(httpReq)
		if err == nil && resp.StatusCode == http.StatusNotFound {
			// Fall back to /internal/relay/spawn for one release during rolling upgrades.
			_ = resp.Body.Close()
			if fallbackReq, ferr := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/spawn", bytes.NewReader(raw)); ferr == nil {
				fallbackReq.Header.Set("Content-Type", "application/json")
				resp, err = client.Do(fallbackReq)
			}
		}
		if err != nil {
			cleanup()
			cancel()
			canRetry := attempt == 0 && (errors.Is(err, errWorkspaceBridgeDial) || errors.Is(err, errWorkspaceSocketMismatch))
			if canRetry && r.recoverWorkspaceBridge(ctx, expectedPID, syncedAt) {
				continue
			}
			if errors.Is(err, errWorkspaceSocketMismatch) {
				r.log.Warn("workspace relay callback socket peer pid mismatch",
					"event", "relay_workspace_peer_mismatch",
					"expected_pid", expectedPID,
					"retried", attempt > 0,
				)
				return WorkspaceSpawnResponse{}, refuseHint(CodeNoReach, "workspace bridge socket changed; retry shortly",
					"workspace bridge socket belongs to an unexpected process")
			}
			r.log.Warn("workspace relay spawn failed",
				"event", "relay_workspace_spawn_failed",
				"reason", classifyWorkspaceBridgeErr(err),
				"ws_pid", expectedPID,
				"retried", attempt > 0,
			)
			return WorkspaceSpawnResponse{}, refuseHint(CodeNoReach, "workspace daemon may be restarting; retry shortly",
				"workspace bridge did not answer")
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		cleanup()
		cancel()

		var out WorkspaceSpawnResponse
		_ = json.Unmarshal(body, &out)
		if resp.StatusCode == http.StatusNotFound {
			return out, refuseHint(CodeNoReach, "update repose-workspace on this machine to support "+relaymcp.ToolDelegate,
				"workspace bridge on this machine does not support "+relaymcp.ToolDelegate+" yet")
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusForbidden {
			code := out.Code
			if code == "" {
				if resp.StatusCode == http.StatusBadRequest {
					code = CodeInvalidArg
				} else {
					code = CodeNoReach
				}
			}
			msg := out.Reason
			if msg == "" {
				msg = "workspace refused to spawn the thread"
			}
			if out.Hint != "" {
				return out, refuseHint(code, out.Hint, "%s", msg)
			}
			return out, refuse(code, "%s", msg)
		}
		if resp.StatusCode != http.StatusOK {
			return out, refuse(CodeNoReach, "workspace bridge returned HTTP %d", resp.StatusCode)
		}
		return out, nil
	}

	return WorkspaceSpawnResponse{}, refuseHint(CodeNoReach, "workspace daemon may be restarting; retry shortly",
		"workspace bridge did not answer")
}

// spawnDepthLocked returns the caller's current delegation depth (I-2758).
// A human-started thread or tmux window is depth 0; each delegate_task adds 1.
// An explicit entry in r.spawnDepth (including 0 after a human prompt) wins;
// otherwise live WorkspacePeer parent/spawned_by ancestry is walked so depth
// survives guestd restarts. Caller holds r.mu.
func (r *Relay) spawnDepthLocked(from sample.RelayAgent) int {
	fk := key(from)
	if d, ok := r.spawnDepth[fk]; ok {
		return d
	}
	if from.ThreadID == "" {
		return 0
	}
	depth := 0
	curTID := from.ThreadID
	seen := map[string]bool{curTID: true}
	for depth < MaxSpawnDepth+4 {
		p, ok := r.wsPeers[curTID]
		if !ok {
			break
		}
		parentTID := strings.TrimSpace(p.ParentThreadID)
		if parentTID == "" && strings.TrimSpace(p.SpawnedBy) != "" {
			sb := strings.TrimSpace(p.SpawnedBy)
			if _, exists := r.wsPeers[sb]; exists {
				parentTID = sb
			} else {
				for tid, cand := range r.wsPeers {
					if cand.ID == sb {
						parentTID = tid
						break
					}
				}
			}
		}
		if parentTID == "" {
			// Spawned by a tmux or external peer not in wsPeers.
			if strings.TrimSpace(p.SpawnedBy) != "" {
				depth++
			}
			break
		}
		depth++
		if seen[parentTID] {
			break
		}
		seen[parentTID] = true
		if d, has := r.spawnDepth["ws:"+parentTID]; has {
			return depth + d
		}
		curTID = parentTID
	}
	return depth
}

// hasSpawnParentLocked reports whether a has a parent/spawned_by link in
// live Workspace peer metadata, so a human prompt on a delegated child records
// an explicit depth-0 override instead of falling back to historical ancestry.
// Caller holds r.mu.
func (r *Relay) hasSpawnParentLocked(a sample.RelayAgent) bool {
	if a.ParentThreadID != "" || a.SpawnedBy != "" {
		return true
	}
	if a.ThreadID != "" {
		if p, ok := r.wsPeers[a.ThreadID]; ok {
			return strings.TrimSpace(p.ParentThreadID) != "" || strings.TrimSpace(p.SpawnedBy) != ""
		}
	}
	return false
}
