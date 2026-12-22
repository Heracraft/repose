package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/agentproc"
	"github.com/heracraft/repose/internal/agentprompt"
)

const (
	defaultHooksSocketPath = "/run/repose/hooks.sock"
	relaySocketTimeout     = 2 * time.Second
	relaySendTimeout       = 10 * time.Second

	maxRelaySendBodyBytes     = 16 << 10 // 16 KiB raw JSON body cap
	maxRelayTextBytes         = 3840     // matches internal/guestd/relay.TextCap (4096 - 256)
	maxRelayReplyToLen        = 64
	maxRelayHistoryPerMachine = 80
	maxRelayHistoryMachines   = 16
	maxObservedRelayMessages  = 80
	maxObservedSubagents      = 40
	maxRelayThreadsInspect    = 16
	relayPreviewRunes         = 180
)

// RelayPeerAgent represents a live peer agent reported by repose-agents on the machine.
type RelayPeerAgent struct {
	ID       string    `json:"id"`
	Agent    AgentKind `json:"agent"`
	Name     string    `json:"name"`
	Title    string    `json:"title,omitempty"`
	Dir      string    `json:"dir,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Pane     string    `json:"pane,omitempty"`
	Terminal string    `json:"terminal,omitempty"` // workspace | tmux | herdr | none
	State    string    `json:"state"`              // working | idle | needs_input
	Reach    string    `json:"reach,omitempty"`    // workspace | typed | inbox | none
	CanSend  bool      `json:"can_send"`
	Queued   int       `json:"queued,omitempty"`
	Unread   int       `json:"unread,omitempty"`
	ThreadID string    `json:"thread_id,omitempty"`
}

// RelayRecipientStatus tracks one recipient's delivery state inside a broadcast
// or group message (DECISIONS I-2341, I-2342).
type RelayRecipientStatus struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Agent         AgentKind `json:"agent,omitempty"`
	ThreadID      string    `json:"thread_id,omitempty"`
	Status        string    `json:"status"` // delivered | queued | waiting | woke | replied | skipped | failed
	QueuePosition int       `json:"queue_position,omitempty"`
	Reason        string    `json:"reason,omitempty"`
}

// RelayMessage is a bounded cross-agent relay message visible in Workspace.
// Bodies stay in memory only and are never persisted or logged.
type RelayMessage struct {
	ID           string                 `json:"id"`
	BroadcastID  string                 `json:"broadcast_id,omitempty"`
	IsBroadcast  bool                   `json:"is_broadcast,omitempty"`
	ToAll        bool                   `json:"to_all,omitempty"`
	From         string                 `json:"from"`
	FromName     string                 `json:"from_name"`
	FromAgent    AgentKind              `json:"from_agent,omitempty"`
	FromThreadID string                 `json:"from_thread_id,omitempty"`
	FromBranch   string                 `json:"from_branch,omitempty"`
	To           string                 `json:"to"`
	ToName       string                 `json:"to_name"`
	ToAgent      AgentKind              `json:"to_agent,omitempty"`
	ToThreadID   string                 `json:"to_thread_id,omitempty"`
	ToBranch     string                 `json:"to_branch,omitempty"`
	Recipients   []RelayRecipientStatus `json:"recipients,omitempty"`
	Timestamp    string                 `json:"timestamp"`
	Preview      string                 `json:"preview"`
	Body         string                 `json:"body,omitempty"`
	ReplyTo      string                 `json:"reply_to,omitempty"`
	Status       string                 `json:"status"` // delivered | queued | waiting | woke | replied | observed | failed
	ThreadID     string                 `json:"thread_id,omitempty"`
}

// ObservedSubagent summarizes an active or recent subagent step observed in a
// thread, or a platform-managed delegated subagent thread (DECISIONS I-2645).
type ObservedSubagent struct {
	ID             string    `json:"id"`
	StepID         string    `json:"step_id,omitempty"`
	ChildThreadID  string    `json:"child_thread_id,omitempty"`
	ParentThreadID string    `json:"parent_thread_id,omitempty"`
	Agent          AgentKind `json:"agent,omitempty"`
	Role           string    `json:"role"`
	Description    string    `json:"description"`
	Status         string    `json:"status"` // running | ok | error
	ThreadID       string    `json:"thread_id"`
	ThreadTitle    string    `json:"thread_title,omitempty"`
	TurnID         string    `json:"turn_id"`
	DurationMs     int64     `json:"duration_ms,omitempty"`
	StepCount      int       `json:"step_count,omitempty"`
}

// AgentRelayResponse is returned by GET /api/v1/machines/{m}/agents/relay.
type AgentRelayResponse struct {
	Machine        string             `json:"machine"`
	RelayAvailable bool               `json:"relay_available"`
	RelayEnabled   bool               `json:"relay_enabled"`
	Peers          []RelayPeerAgent   `json:"peers"`
	Messages       []RelayMessage     `json:"messages"`
	Subagents      []ObservedSubagent `json:"subagents"`
}

// RelaySendRequest is the body of POST /api/v1/machines/{m}/agents/relay/send.
type RelaySendRequest struct {
	To      string   `json:"to"`
	Targets []string `json:"targets,omitempty"`
	Text    string   `json:"text"`
	ReplyTo string   `json:"reply_to,omitempty"`
}

// RelaySendResponse is returned by POST /api/v1/machines/{m}/agents/relay/send.
type RelaySendResponse struct {
	OK            bool                   `json:"ok"`
	MsgID         string                 `json:"msg_id"`
	To            string                 `json:"to"`
	ToName        string                 `json:"to_name"`
	Status        string                 `json:"status"` // delivered | queued | waiting
	QueuePosition int                    `json:"queue_position,omitempty"`
	Hint          string                 `json:"hint,omitempty"`
	ThreadID      string                 `json:"thread_id,omitempty"`
	Broadcast     bool                   `json:"broadcast,omitempty"`
	Recipients    []RelayRecipientStatus `json:"recipients,omitempty"`
	Message       RelayMessage           `json:"message"`
}

// hooksRelayAgent matches guestd's GET /relay/agents row shape.
type hooksRelayAgent struct {
	ID       string `json:"id"`
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
	Dir      string `json:"dir,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Pane     string `json:"pane,omitempty"`
	Terminal string `json:"terminal,omitempty"`
	State    string `json:"state"`
	Reach    string `json:"reach,omitempty"`
	CanSend  bool   `json:"can_send"`
	Queued   int    `json:"queued,omitempty"`
	Unread   int    `json:"unread,omitempty"`
}

type hooksRelayListResp struct {
	Agents []hooksRelayAgent `json:"agents"`
}

type hooksRelaySendResp struct {
	MsgID         string `json:"msg_id"`
	To            string `json:"to"`
	ToName        string `json:"to_name,omitempty"`
	State         string `json:"state"`
	TargetState   string `json:"target_state,omitempty"`
	QueuePosition int    `json:"queue_position,omitempty"`
	Hint          string `json:"hint,omitempty"`
}

type hooksRelayRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type tmuxPaneInfo struct {
	Dead    bool
	InMode  bool
	Command string
	PID     int
}

var (
	relayFromHeaderRe  = regexp.MustCompile(`^\[from\s+([^\]]+)\]\s*`)
	relayReplyPrefixRe = regexp.MustCompile(`^\[reply_to\s+([A-Za-z0-9._:-]{1,64})\]\s*`)
	relayReplyFooterRe = regexp.MustCompile(`\n\n\(reply with agent_send to ([A-Za-z0-9._:-]+) reply_to=([A-Za-z0-9._:-]+)\)\s*$`)
	relaySenderIDRe    = regexp.MustCompile(`\(([a-f0-9]{6,32})\)$`)
	tmuxPaneIDRe       = regexp.MustCompile(`^%[0-9]+$`)
)

var plainShellCommands = map[string]bool{
	"bash": true, "-bash": true,
	"sh": true, "-sh": true,
	"zsh": true, "-zsh": true,
	"fish": true, "-fish": true,
	"dash": true, "-dash": true,
}

func (s *Server) handleAgentRelay(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) {
		writeJSONError(w, http.StatusBadRequest, "invalid machine slug")
		return
	}
	if _, ok := s.fleet.Get(m); !ok {
		writeJSONError(w, http.StatusNotFound, "machine not found")
		return
	}

	if !s.fleet.IsLocal(m) {
		if s.cfg.Demo {
			writeJSON(w, http.StatusOK, s.buildDemoAgentRelay(r.Context(), m))
			return
		}
		writeJSON(w, http.StatusOK, AgentRelayResponse{
			Machine:        m,
			RelayAvailable: false,
			RelayEnabled:   false,
			Peers:          []RelayPeerAgent{},
			Messages:       []RelayMessage{},
			Subagents:      []ObservedSubagent{},
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), relaySocketTimeout+2*time.Second)
	defer cancel()

	threads := s.runner.ListThreads(ctx, m, "")
	rawPeers, available, enabled := s.fetchHooksRelayAgents(ctx)
	peers := s.mergeWorkspacePeers(rawPeers, threads)

	observedMsgs, subagents := s.collectThreadRelayData(ctx, m, threads)
	historyMsgs := s.relayHistorySnapshot(m)
	messages := mergeRelayMessages(historyMsgs, observedMsgs, maxObservedRelayMessages)

	writeJSON(w, http.StatusOK, AgentRelayResponse{
		Machine:        m,
		RelayAvailable: available,
		RelayEnabled:   enabled,
		Peers:          nonNilSlice(peers),
		Messages:       nonNilSlice(messages),
		Subagents:      nonNilSlice(subagents),
	})
}

func (s *Server) mergeWorkspacePeers(rawPeers []hooksRelayAgent, threads []ThreadSummary) []RelayPeerAgent {
	peers := make([]RelayPeerAgent, 0, len(rawPeers)+len(threads))
	seenThread := make(map[string]bool, len(threads))
	threadByID := make(map[string]ThreadSummary, len(threads))
	for _, th := range threads {
		threadByID[th.ID] = th
	}
	claimedThreads := make(map[string]bool, len(rawPeers))
	for _, rp := range rawPeers {
		if tid := strings.TrimSpace(rp.ThreadID); tid != "" {
			claimedThreads[tid] = true
		}
	}
	for _, rp := range rawPeers {
		peer := RelayPeerAgent{
			ID:       rp.ID,
			Agent:    normalizeRelayAgentKind(rp.Agent),
			Name:     fallbackStr(strings.TrimSpace(rp.Name), rp.Agent),
			Title:    strings.TrimSpace(rp.Title),
			Dir:      rp.Dir,
			Branch:   rp.Branch,
			Pane:     rp.Pane,
			Terminal: rp.Terminal,
			State:    normalizePeerState(rp.State),
			Reach:    rp.Reach,
			CanSend:  rp.CanSend,
			Queued:   rp.Queued,
			Unread:   rp.Unread,
			ThreadID: strings.TrimSpace(rp.ThreadID),
		}
		if peer.ThreadID == "" && peer.Terminal != "tmux" && peer.Terminal != "herdr" {
			peer.ThreadID = matchPeerThreadID(peer, threads, claimedThreads)
		}
		if peer.ThreadID != "" {
			seenThread[peer.ThreadID] = true
			claimedThreads[peer.ThreadID] = true
			if th, ok := threadByID[peer.ThreadID]; ok && peer.Title == "" {
				peer.Title = th.Title
			}
		}
		peers = append(peers, peer)
	}
	// Expose active (unsettled) Workspace threads even before the first guestd
	// sync or when guestd is temporarily unavailable (DECISIONS I-2340).
	activeThreads := make([]ThreadSummary, 0, len(threads))
	for _, th := range threads {
		if !th.Settled {
			activeThreads = append(activeThreads, th)
		}
	}
	slugs := buildWorkspacePeerSlugs(activeThreads)
	for _, th := range activeThreads {
		if seenThread[th.ID] {
			continue
		}
		peers = append(peers, RelayPeerAgent{
			ID:       wsPeerID(th.ID),
			Agent:    th.Agent,
			Name:     slugs[th.ID],
			Title:    th.Title,
			Dir:      shortWorkspaceDir(th.Worktree, s.homeDir),
			Branch:   th.Branch,
			Terminal: "workspace",
			State:    normalizePeerState(th.Status),
			Reach:    "workspace",
			CanSend:  true,
			ThreadID: th.ID,
		})
	}
	return peers
}

func isWorkspaceBroadcastTarget(req RelaySendRequest) bool {
	t := strings.ToLower(strings.TrimSpace(req.To))
	if t == "@all" || t == "all" {
		return true
	}
	if len(req.Targets) > 1 {
		return true
	}
	if len(req.Targets) == 1 {
		t0 := strings.ToLower(strings.TrimSpace(req.Targets[0]))
		return t0 == "@all" || t0 == "all"
	}
	return false
}

func (s *Server) handleAgentRelaySend(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	m := r.PathValue("m")
	if !isSafeSlug(m) {
		writeJSONError(w, http.StatusBadRequest, "invalid machine slug")
		return
	}
	if _, ok := s.fleet.Get(m); !ok {
		writeJSONError(w, http.StatusNotFound, "machine not found")
		return
	}

	var req RelaySendRequest
	if err := decodeJSON(w, r, &req, maxRelaySendBodyBytes); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	req.To = strings.TrimSpace(req.To)
	req.ReplyTo = strings.TrimSpace(req.ReplyTo)
	req.Text = strings.ReplaceAll(req.Text, "\r\n", "\n")
	trimmedText := strings.TrimSpace(req.Text)

	if req.To == "" && len(req.Targets) == 0 {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_argument", "target agent is required")
		return
	}
	if req.To == "" && len(req.Targets) == 1 {
		req.To = strings.TrimSpace(req.Targets[0])
	}
	if trimmedText == "" {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_argument", "message text cannot be empty")
		return
	}
	if hasDisallowedControlBytes(req.Text) {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_argument", "message contains disallowed control characters")
		return
	}
	if len(req.Text) > maxRelayTextBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
			"code":  "payload_too_large",
			"error": fmt.Sprintf("message is %d bytes; at most %d bytes allowed", len(req.Text), maxRelayTextBytes),
			"hint":  "Write longer handoffs to a file in the checkout and send its path.",
		})
		return
	}
	if !validRelayReplyTo(req.ReplyTo) {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_argument", "invalid reply_to identifier")
		return
	}

	if !s.fleet.IsLocal(m) {
		if !s.cfg.Demo {
			writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "relay_unavailable", "agent relay is only available on the local machine")
			return
		}
		resp := s.handleDemoAgentRelaySend(r.Context(), m, req)
		s.log.Info("workspace relay send",
			"event", "workspace_relay_send",
			"machine", m,
			"outcome", resp.Status,
			"bytes", len(req.Text),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		writeJSON(w, http.StatusOK, resp)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), relaySendTimeout)
	defer cancel()

	threads := s.runner.ListThreads(ctx, m, "")
	rawPeers, available, enabled := s.fetchHooksRelayAgents(ctx)
	peers := s.mergeWorkspacePeers(rawPeers, threads)

	if available && !enabled {
		s.log.Info("workspace relay send refused",
			"event", "workspace_relay_send",
			"machine", m,
			"outcome", "relay_off",
			"bytes", len(req.Text),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		writeJSONErrorWithCode(w, http.StatusConflict, "relay_off", "the agent relay is off for this machine")
		return
	}

	if isWorkspaceBroadcastTarget(req) {
		s.handleWorkspaceBroadcastSend(w, ctx, m, req, peers, threads, start)
		return
	}

	peer, directThread, resolveErr := resolveRelayTarget(req.To, peers, threads)
	if resolveErr != nil {
		if !available && directThread == nil {
			s.log.Info("workspace relay send unavailable",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", "relay_unavailable",
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "relay_unavailable", "agent relay is not available on this machine")
			return
		}
		s.log.Info("workspace relay send refused",
			"event", "workspace_relay_send",
			"machine", m,
			"outcome", resolveErr.Code,
			"bytes", len(req.Text),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		writeRelayRefusal(w, http.StatusConflict, resolveErr)
		return
	}

	msgID := newRelayMsgID()
	now := time.Now().UTC().Format(time.RFC3339)
	targetID := peer.ID
	targetName := peer.Name
	targetThreadID := peer.ThreadID
	targetAgent := peer.Agent
	targetBranch := peer.Branch
	if directThread != nil && targetID == "" {
		targetID = directThread.ID
		targetName = fallbackStr(directThread.Title, string(directThread.Agent))
		targetThreadID = directThread.ID
		targetAgent = directThread.Agent
		targetBranch = directThread.Branch
	}

	deliveredText := formatWorkspaceRelayText(req.Text, req.ReplyTo)
	var (
		status   string
		queuePos int
		hint     string
	)

	switch {
	case directThread != nil && peer.ID == "":
		if _, err := s.runner.SendMessage(ctx, m, directThread.ID, SendMessageRequest{
			Text: deliveredText,
			Mode: "steer",
		}); err != nil {
			s.log.Info("workspace relay send thread failed",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", "thread_send_failed",
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeJSONErrorWithCode(w, http.StatusConflict, "thread_send_failed", err.Error())
			return
		}
		status = "delivered"

	case peer.Reach == "workspace" && targetThreadID != "":
		wasActive := s.runner.IsActive(m, targetThreadID)
		if _, err := s.runner.SendMessage(ctx, m, targetThreadID, SendMessageRequest{
			Text: deliveredText,
			Mode: "send",
		}); err != nil {
			s.log.Info("workspace relay send thread failed",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", "thread_send_failed",
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeJSONErrorWithCode(w, http.StatusConflict, "thread_send_failed", err.Error())
			return
		}
		if wasActive {
			status = "queued"
		} else {
			status = "delivered"
		}

	case peer.Reach == "none" && targetThreadID != "":
		if _, err := s.runner.SendMessage(ctx, m, targetThreadID, SendMessageRequest{
			Text: deliveredText,
			Mode: "steer",
		}); err != nil {
			s.log.Info("workspace relay send thread failed",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", "thread_send_failed",
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeJSONErrorWithCode(w, http.StatusConflict, "thread_send_failed", err.Error())
			return
		}
		status = "delivered"

	default:
		// Try guestd's POST /relay/send over hooks.sock first; when guestd returns
		// no_sender (expected when repose-workspace runs under systemd instead of an
		// agent process), deliver via gated tmux agentprompt guard or matched thread.
		sendTarget := fallbackStr(peer.ID, req.To)
		hooksRes, hooksRef, hooksReachable := s.postHooksRelaySend(ctx, RelaySendRequest{
			To:      sendTarget,
			Text:    req.Text,
			ReplyTo: req.ReplyTo,
		})
		if hooksReachable && hooksRef == nil {
			msgID = fallbackStr(hooksRes.MsgID, msgID)
			targetID = fallbackStr(hooksRes.To, targetID)
			targetName = fallbackStr(hooksRes.ToName, targetName)
			status = normalizeDeliveryStatus(hooksRes.State)
			queuePos = hooksRes.QueuePosition
			hint = hooksRes.Hint
		} else if hooksReachable && hooksRef != nil && hooksRef.Code != "no_sender" {
			s.log.Info("workspace relay send refused",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", hooksRef.Code,
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeRelayRefusal(w, http.StatusConflict, hooksRef)
			return
		} else if isTmuxRelayPeer(peer) {
			st, ref := s.deliverToTmuxPeer(ctx, peer, deliveredText)
			if ref != nil {
				s.log.Info("workspace relay send refused",
					"event", "workspace_relay_send",
					"machine", m,
					"outcome", ref.Code,
					"bytes", len(req.Text),
					"duration_ms", time.Since(start).Milliseconds(),
				)
				writeRelayRefusal(w, http.StatusConflict, ref)
				return
			}
			status = st
		} else if targetThreadID != "" {
			if _, err := s.runner.SendMessage(ctx, m, targetThreadID, SendMessageRequest{
				Text: deliveredText,
				Mode: "steer",
			}); err != nil {
				s.log.Info("workspace relay send thread failed",
					"event", "workspace_relay_send",
					"machine", m,
					"outcome", "thread_send_failed",
					"bytes", len(req.Text),
					"duration_ms", time.Since(start).Milliseconds(),
				)
				writeJSONErrorWithCode(w, http.StatusConflict, "thread_send_failed", err.Error())
				return
			}
			status = "delivered"
		} else if !hooksReachable {
			s.log.Info("workspace relay send unavailable",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", "relay_unavailable",
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "relay_unavailable", "agent relay is not available on this machine")
			return
		} else {
			ref := &hooksRelayRefusal{
				Code:    "no_reach",
				Message: fmt.Sprintf("%s has no tmux terminal or Workspace thread that accepts messages", targetName),
				Hint:    "Start the agent in tmux or open it as a Workspace thread.",
			}
			s.log.Info("workspace relay send refused",
				"event", "workspace_relay_send",
				"machine", m,
				"outcome", ref.Code,
				"bytes", len(req.Text),
				"duration_ms", time.Since(start).Milliseconds(),
			)
			writeRelayRefusal(w, http.StatusConflict, ref)
			return
		}
	}

	msg := RelayMessage{
		ID:         msgID,
		From:       "workspace",
		FromName:   "You",
		To:         targetID,
		ToName:     targetName,
		ToAgent:    targetAgent,
		ToThreadID: targetThreadID,
		ToBranch:   targetBranch,
		Timestamp:  now,
		Preview:    buildRelayPreview(trimmedText),
		Body:       req.Text,
		ReplyTo:    req.ReplyTo,
		Status:     status,
		ThreadID:   targetThreadID,
	}
	s.recordRelayMessage(m, msg)
	s.broker.Publish(WorkspaceEvent{
		Type:    "relay.message",
		Machine: m,
		Payload: msg,
	})

	s.log.Info("workspace relay send",
		"event", "workspace_relay_send",
		"machine", m,
		"outcome", status,
		"bytes", len(req.Text),
		"duration_ms", time.Since(start).Milliseconds(),
	)

	writeJSON(w, http.StatusOK, RelaySendResponse{
		OK:            true,
		MsgID:         msgID,
		To:            targetID,
		ToName:        targetName,
		Status:        status,
		QueuePosition: queuePos,
		Hint:          hint,
		ThreadID:      targetThreadID,
		Message:       msg,
	})
}

func (s *Server) handleWorkspaceBroadcastSend(
	w http.ResponseWriter,
	ctx context.Context,
	machine string,
	req RelaySendRequest,
	peers []RelayPeerAgent,
	threads []ThreadSummary,
	start time.Time,
) {
	const maxBroadcastCap = 8
	toAll := strings.EqualFold(strings.TrimSpace(req.To), "@all") ||
		strings.EqualFold(strings.TrimSpace(req.To), "all") ||
		(len(req.Targets) == 1 && (strings.EqualFold(strings.TrimSpace(req.Targets[0]), "@all") || strings.EqualFold(strings.TrimSpace(req.Targets[0]), "all")))

	var targets []RelayPeerAgent
	var results []RelayRecipientStatus
	seen := make(map[string]bool)

	if toAll {
		for _, p := range peers {
			if seen[p.ID] {
				continue
			}
			if p.Reach != "workspace" && !isTmuxRelayPeer(p) && p.ThreadID == "" {
				results = append(results, RelayRecipientStatus{
					ID: p.ID, Name: p.Name, Agent: p.Agent, ThreadID: p.ThreadID,
					Status: "skipped", Reason: "no_reach",
				})
				continue
			}
			if len(targets) >= maxBroadcastCap {
				results = append(results, RelayRecipientStatus{
					ID: p.ID, Name: p.Name, Agent: p.Agent, ThreadID: p.ThreadID,
					Status: "skipped", Reason: "fanout_cap",
				})
				continue
			}
			seen[p.ID] = true
			targets = append(targets, p)
		}
	} else {
		rawList := req.Targets
		if req.To != "" {
			rawList = append([]string{req.To}, rawList...)
		}
		for _, rawT := range rawList {
			p, dt, err := resolveRelayTarget(strings.TrimSpace(rawT), peers, threads)
			if err != nil {
				results = append(results, RelayRecipientStatus{
					ID: rawT, Name: rawT, Status: "skipped", Reason: err.Code,
				})
				continue
			}
			if dt != nil && p.ID == "" {
				p = RelayPeerAgent{
					ID: wsPeerID(dt.ID), Agent: dt.Agent, Name: fallbackStr(dt.Title, string(dt.Agent)),
					Terminal: "workspace", Reach: "workspace", ThreadID: dt.ID,
				}
			}
			if seen[p.ID] {
				continue
			}
			if len(targets) >= maxBroadcastCap {
				writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("broadcast supports at most %d recipients", maxBroadcastCap))
				return
			}
			seen[p.ID] = true
			targets = append(targets, p)
		}
	}

	if len(targets) == 0 {
		writeRelayRefusal(w, http.StatusConflict, &hooksRelayRefusal{
			Code:    "not_found",
			Message: "no reachable peers on this machine to broadcast to",
			Hint:    "Start an agent in tmux or open a Workspace thread.",
		})
		return
	}

	msgID := newRelayMsgID()
	now := time.Now().UTC().Format(time.RFC3339)
	deliveredText := formatWorkspaceRelayText(req.Text, req.ReplyTo)
	deliveredCount := 0
	queuedCount := 0
	var recipientNames []string

	for _, peer := range targets {
		recipientNames = append(recipientNames, peer.Name)
		rs := RelayRecipientStatus{
			ID:       peer.ID,
			Name:     peer.Name,
			Agent:    peer.Agent,
			ThreadID: peer.ThreadID,
		}
		if peer.ThreadID != "" && (peer.Reach == "workspace" || !isTmuxRelayPeer(peer)) {
			wasActive := s.runner.IsActive(machine, peer.ThreadID)
			if _, err := s.runner.SendMessage(ctx, machine, peer.ThreadID, SendMessageRequest{
				Text: deliveredText,
				Mode: "send",
			}); err != nil {
				rs.Status = "failed"
				rs.Reason = err.Error()
			} else if wasActive {
				rs.Status = "queued"
				queuedCount++
			} else {
				rs.Status = "delivered"
				deliveredCount++
			}
		} else if isTmuxRelayPeer(peer) {
			st, ref := s.deliverToTmuxPeer(ctx, peer, deliveredText)
			if ref != nil {
				rs.Status = "skipped"
				rs.Reason = ref.Code
			} else {
				rs.Status = normalizeDeliveryStatus(st)
				if rs.Status == "queued" || rs.Status == "waiting" {
					queuedCount++
				} else {
					deliveredCount++
				}
			}
		} else {
			rs.Status = "skipped"
			rs.Reason = "no_reach"
		}
		results = append(results, rs)
	}

	if deliveredCount == 0 && queuedCount == 0 {
		writeRelayRefusal(w, http.StatusConflict, &hooksRelayRefusal{
			Code:    "delivery_failed",
			Message: "no broadcast recipient accepted the message",
		})
		return
	}

	status := aggregateBroadcastStatus(results)
	toCode := "@all"
	toName := fmt.Sprintf("All peers (%d)", len(targets))
	if !toAll {
		toCode = "group"
		toName = strings.Join(recipientNames, ", ")
	}
	msg := RelayMessage{
		ID:          msgID,
		BroadcastID: msgID,
		IsBroadcast: true,
		ToAll:       toAll,
		From:        "workspace",
		FromName:    "You",
		To:          toCode,
		ToName:      toName,
		Recipients:  results,
		Timestamp:   now,
		Preview:     buildRelayPreview(strings.TrimSpace(req.Text)),
		Body:        req.Text,
		ReplyTo:     req.ReplyTo,
		Status:      status,
	}
	s.recordRelayMessage(machine, msg)
	s.broker.Publish(WorkspaceEvent{
		Type:    "relay.message",
		Machine: machine,
		Payload: msg,
	})
	s.log.Info("workspace relay broadcast",
		"event", "workspace_relay_send",
		"machine", machine,
		"outcome", status,
		"recipients", len(targets),
		"bytes", len(req.Text),
		"duration_ms", time.Since(start).Milliseconds(),
	)
	writeJSON(w, http.StatusOK, RelaySendResponse{
		OK:         true,
		MsgID:      msgID,
		To:         toCode,
		ToName:     toName,
		Status:     status,
		Broadcast:  true,
		Recipients: results,
		Message:    msg,
	})
}

func hasDisallowedControlBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == 0x00 || b == 0x7f || (b < 0x20 && b != '\n' && b != '\t') {
			return true
		}
	}
	return false
}

func isTmuxRelayPeer(peer RelayPeerAgent) bool {
	if peer.Reach != "typed" {
		return false
	}
	term := strings.ToLower(strings.TrimSpace(peer.Terminal))
	if term == "tmux" {
		return true
	}
	if term == "" && tmuxPaneIDRe.MatchString(strings.TrimSpace(peer.Pane)) {
		return true
	}
	return false
}

func (s *Server) hooksUnixClient(timeout time.Duration) (*http.Client, func()) {
	sock := s.hooksSocketPath
	if sock == "" {
		sock = defaultHooksSocketPath
	}
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, tr.CloseIdleConnections
}

func (s *Server) fetchHooksRelayAgents(ctx context.Context) (agents []hooksRelayAgent, available bool, enabled bool) {
	if strings.TrimSpace(s.hooksSocketPath) == "" {
		return nil, false, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, relaySocketTimeout)
	defer cancel()

	client, cleanup := s.hooksUnixClient(relaySocketTimeout)
	defer cleanup()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://guestd/relay/agents", nil)
	if err != nil {
		return nil, false, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, false
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, false, false
	}
	if resp.StatusCode == http.StatusConflict {
		var ref hooksRelayRefusal
		if json.Unmarshal(body, &ref) == nil && ref.Code == "relay_off" {
			return nil, true, false
		}
		return nil, true, true
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, false
	}
	var parsed hooksRelayListResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, false, false
	}
	return parsed.Agents, true, true
}

func (s *Server) postHooksRelaySend(ctx context.Context, payload RelaySendRequest) (hooksRelaySendResp, *hooksRelayRefusal, bool) {
	if strings.TrimSpace(s.hooksSocketPath) == "" {
		return hooksRelaySendResp{}, nil, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, relaySendTimeout)
	defer cancel()

	client, cleanup := s.hooksUnixClient(relaySendTimeout)
	defer cleanup()

	raw, err := json.Marshal(payload)
	if err != nil {
		return hooksRelaySendResp{}, &hooksRelayRefusal{Code: "invalid_argument", Message: "could not encode relay request"}, true
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://guestd/relay/send", bytes.NewReader(raw))
	if err != nil {
		return hooksRelaySendResp{}, nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return hooksRelaySendResp{}, nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return hooksRelaySendResp{}, &hooksRelayRefusal{Code: "relay_error", Message: "could not read relay response"}, true
	}
	if resp.StatusCode == http.StatusConflict {
		var ref hooksRelayRefusal
		if json.Unmarshal(body, &ref) != nil || ref.Code == "" {
			ref = hooksRelayRefusal{Code: "relay_error", Message: "agent relay refused the message"}
		}
		return hooksRelaySendResp{}, &ref, true
	}
	if resp.StatusCode != http.StatusOK {
		return hooksRelaySendResp{}, &hooksRelayRefusal{
			Code:    "relay_error",
			Message: fmt.Sprintf("agent relay returned HTTP %d", resp.StatusCode),
		}, true
	}
	var out hooksRelaySendResp
	if err := json.Unmarshal(body, &out); err != nil {
		return hooksRelaySendResp{}, &hooksRelayRefusal{Code: "relay_error", Message: "invalid relay response"}, true
	}
	return out, nil, true
}

func (s *Server) deliverToTmuxPeer(ctx context.Context, peer RelayPeerAgent, text string) (string, *hooksRelayRefusal) {
	if !isTmuxRelayPeer(peer) {
		return "", &hooksRelayRefusal{
			Code:    "no_reach",
			Message: fmt.Sprintf("%s is not running in tmux", peer.Name),
		}
	}
	if peer.State == "working" {
		return "", &hooksRelayRefusal{
			Code:    "busy",
			Message: fmt.Sprintf("%s is currently working; wait for its turn to finish before steering", peer.Name),
			Hint:    "Wait until the peer is idle or needs input, then send again.",
		}
	}
	target, ok := formatTmuxPeerTarget(s.fleet.LocalSlug(), peer)
	if !ok {
		return "", &hooksRelayRefusal{
			Code:    "invalid_argument",
			Message: fmt.Sprintf("%s has no valid tmux target", peer.Name),
		}
	}

	inspectFn := s.tmuxInspectFn
	if inspectFn == nil {
		inspectFn = inspectLiveTmuxPane
	}
	paneInfo, err := inspectFn(ctx, target)
	if err != nil || paneInfo.Dead {
		return "", &hooksRelayRefusal{
			Code:    "pane_gone",
			Message: fmt.Sprintf("%s pane is no longer running", peer.Name),
			Hint:    "Refresh peers to see currently running agents.",
		}
	}
	if paneInfo.InMode {
		return "", &hooksRelayRefusal{
			Code:    "in_copy_mode",
			Message: fmt.Sprintf("%s is in tmux scrollback (copy-mode)", peer.Name),
			Hint:    "Exit scrollback in the agent terminal, then send again.",
		}
	}
	if !paneRunsLiveAgent(paneInfo, peer.Agent, "/proc") {
		return "", &hooksRelayRefusal{
			Code:    "no_reach",
			Message: fmt.Sprintf("%s is sitting at a shell prompt with no live agent process", peer.Name),
			Hint:    "Restart the agent in that window before sending a message.",
		}
	}

	if s.relayDeliverFn != nil {
		st, deliverErr := s.relayDeliverFn(ctx, peer, text)
		if deliverErr != nil {
			return "", relayRefusalFromError(deliverErr)
		}
		return fallbackStr(st, "delivered"), nil
	}

	sh := agentprompt.TmuxShell(agentprompt.Quote(target))
	script := agentprompt.Guard(sh) + agentprompt.For(sh, text)
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	err = cmd.Run()
	if err == nil {
		return "delivered", nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		switch ee.ExitCode() {
		case agentprompt.ExitTrustDialog, agentprompt.ExitMCPDialog, agentprompt.ExitQuestionDialog, agentprompt.ExitSetupScreen:
			return "", &hooksRelayRefusal{
				Code:    "at_dialog",
				Message: fmt.Sprintf("%s is showing a dialog; answer it in the terminal before sending", peer.Name),
				Hint:    "Open the agent terminal to answer the prompt, then retry.",
			}
		case agentprompt.ExitNotSubmitted:
			return "", &hooksRelayRefusal{
				Code:    "not_submitted",
				Message: fmt.Sprintf("%s did not accept the submitted prompt", peer.Name),
				Hint:    "Check whether the agent is busy or in scrollback.",
			}
		}
	}
	return "", &hooksRelayRefusal{
		Code:    "delivery_failed",
		Message: fmt.Sprintf("could not deliver message to %s", peer.Name),
	}
}

func formatTmuxPeerTarget(localSlug string, peer RelayPeerAgent) (string, bool) {
	if pane := strings.TrimSpace(peer.Pane); pane != "" {
		if !tmuxPaneIDRe.MatchString(pane) {
			return "", false
		}
		return pane, true
	}
	win := strings.TrimSpace(peer.Name)
	if !isSafeTmuxWindowName(win) || !isSafeSlug(localSlug) {
		return "", false
	}
	return "=" + localSlug + ":=" + win, true
}

func isSafeTmuxWindowName(name string) bool {
	if name == "" || len(name) > 128 || name[0] == '-' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func inspectLiveTmuxPane(ctx context.Context, target string) (tmuxPaneInfo, error) {
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", target,
		"#{pane_dead}\t#{pane_in_mode}\t#{pane_current_command}\t#{pane_pid}").Output()
	if err != nil {
		return tmuxPaneInfo{}, err
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "\t")
	if len(parts) < 4 {
		return tmuxPaneInfo{}, errors.New("unexpected tmux display-message output")
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(parts[3]))
	return tmuxPaneInfo{
		Dead:    parts[0] == "1",
		InMode:  parts[1] == "1",
		Command: strings.TrimSpace(parts[2]),
		PID:     pid,
	}, nil
}

func paneRunsLiveAgent(info tmuxPaneInfo, agent AgentKind, procRoot string) bool {
	cmd := strings.TrimSpace(info.Command)
	if cmd == "" || plainShellCommands[strings.ToLower(cmd)] {
		return false
	}
	if agentproc.IsAgentCommand(string(agent), cmd) {
		return true
	}
	if info.PID > 1 && procRoot != "" {
		return paneTreeHasAgent(procRoot, info.PID, string(agent))
	}
	return false
}

func paneTreeHasAgent(procRoot string, rootPID int, agent string) bool {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return false
	}
	children := make(map[int][]int)
	comms := make(map[int]string)
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		comm, ppid, ok := readProcCommParent(procRoot, pid)
		if !ok {
			continue
		}
		comms[pid] = comm
		children[ppid] = append(children[ppid], pid)
	}
	visited := make(map[int]bool)
	queue := []int{rootPID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		if comm := comms[cur]; comm != "" && agentproc.IsAgentCommand(agent, comm) {
			return true
		}
		if exe, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(cur), "exe")); err == nil {
			if agentproc.IsAgentCommand(agent, filepath.Base(exe)) {
				return true
			}
		}
		queue = append(queue, children[cur]...)
	}
	return false
}

func readProcCommParent(procRoot string, pid int) (comm string, ppid int, ok bool) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, false
	}
	st := string(b)
	open, end := strings.IndexByte(st, '('), strings.LastIndexByte(st, ')')
	if open < 0 || end < open {
		return "", 0, false
	}
	fields := strings.Fields(st[end+1:])
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, false
	}
	return st[open+1 : end], ppid, true
}

func resolveRelayTarget(to string, peers []RelayPeerAgent, threads []ThreadSummary) (RelayPeerAgent, *ThreadSummary, *hooksRelayRefusal) {
	// 1. Exact peer ID
	for _, p := range peers {
		if p.ID == to {
			return p, nil, nil
		}
	}
	// 2. Exact pane
	for _, p := range peers {
		if p.Pane != "" && p.Pane == to {
			return p, nil, nil
		}
	}
	// 3. Exact linked thread ID on a peer
	for _, p := range peers {
		if p.ThreadID != "" && p.ThreadID == to {
			return p, nil, nil
		}
	}
	// 4. Unique match by name, dir, branch, 6+ char ID prefix, or agent kind
	matchers := []func(RelayPeerAgent) bool{
		func(p RelayPeerAgent) bool { return p.Name == to },
		func(p RelayPeerAgent) bool { return p.Dir != "" && p.Dir == to },
		func(p RelayPeerAgent) bool { return p.Branch != "" && p.Branch == to },
		func(p RelayPeerAgent) bool { return len(to) >= 6 && strings.HasPrefix(p.ID, to) },
		func(p RelayPeerAgent) bool { return string(p.Agent) == to },
	}
	for _, match := range matchers {
		var hits []RelayPeerAgent
		for _, p := range peers {
			if match(p) {
				hits = append(hits, p)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil, nil
		}
		if len(hits) > 1 {
			return RelayPeerAgent{}, nil, &hooksRelayRefusal{
				Code:    "invalid_argument",
				Message: fmt.Sprintf("%d agents match %q; pick one by its id", len(hits), to),
			}
		}
	}
	// 5. Direct Workspace thread ID fallback
	for i := range threads {
		if threads[i].ID == to {
			cp := threads[i]
			return RelayPeerAgent{}, &cp, nil
		}
	}
	return RelayPeerAgent{}, nil, &hooksRelayRefusal{
		Code:    "not_found",
		Message: fmt.Sprintf("no agent %q on this machine", to),
	}
}

func matchPeerThreadID(peer RelayPeerAgent, threads []ThreadSummary, claimed map[string]bool) string {
	if len(threads) == 0 {
		return ""
	}
	var sameAgent []ThreadSummary
	for _, th := range threads {
		if th.Agent == peer.Agent && !th.Settled && !claimed[th.ID] {
			sameAgent = append(sameAgent, th)
		}
	}
	if len(sameAgent) == 0 {
		return ""
	}
	// Prefer exact branch match.
	if peer.Branch != "" {
		var branchHits []ThreadSummary
		for _, th := range sameAgent {
			if th.Branch == peer.Branch {
				branchHits = append(branchHits, th)
			}
		}
		if len(branchHits) == 1 {
			return branchHits[0].ID
		}
		for _, th := range branchHits {
			if th.Status == "working" {
				return th.ID
			}
		}
		if len(branchHits) > 0 {
			return branchHits[0].ID
		}
	}
	// Next prefer worktree / directory match.
	if peer.Dir != "" && peer.Dir != "." {
		peerBase := lastPathSegment(peer.Dir)
		var dirHits []ThreadSummary
		for _, th := range sameAgent {
			if th.Worktree == peer.Dir || lastPathSegment(th.Worktree) == peerBase {
				dirHits = append(dirHits, th)
			}
		}
		if len(dirHits) == 1 {
			return dirHits[0].ID
		}
	}
	// If only one unsettled thread of this agent kind exists, link it.
	if len(sameAgent) == 1 {
		return sameAgent[0].ID
	}
	return ""
}

func lastPathSegment(p string) string {
	p = strings.TrimRight(strings.TrimSpace(p), "/")
	if idx := strings.LastIndex(p, "/"); idx >= 0 && idx < len(p)-1 {
		return p[idx+1:]
	}
	return p
}

func (s *Server) collectThreadRelayData(ctx context.Context, machine string, summaries []ThreadSummary) ([]RelayMessage, []ObservedSubagent) {
	if len(summaries) == 0 {
		return []RelayMessage{}, []ObservedSubagent{}
	}
	limit := min(len(summaries), maxRelayThreadsInspect)
	var (
		messages  []RelayMessage
		subagents []ObservedSubagent
	)

	parentTitles := make(map[string]string, len(summaries))
	for _, sum := range summaries {
		parentTitles[sum.ID] = sum.Title
	}
	for i := 0; i < limit; i++ {
		sum := summaries[i]
		if sum.IsSubagent && sum.ParentThreadID != "" {
			st := "ok"
			switch sum.Status {
			case "working", "needs_you":
				st = "running"
			case "error":
				st = "error"
			}
			subagents = append(subagents, ObservedSubagent{
				ID:             sum.ID,
				ChildThreadID:  sum.ID,
				ParentThreadID: sum.ParentThreadID,
				Agent:          sum.Agent,
				Role:           fallbackStr(strings.TrimSpace(sum.SubagentRole), "subagent"),
				Description:    fallbackStr(strings.TrimSpace(sum.Title), "Delegated subagent"),
				Status:         st,
				ThreadID:       sum.ParentThreadID,
				ThreadTitle:    parentTitles[sum.ParentThreadID],
				StepCount:      sum.TurnCount,
			})
		}
		td, err := s.runner.GetThread(ctx, machine, sum.ID)
		if err != nil {
			continue
		}
		for ti := range td.Turns {
			turn := td.Turns[ti]
			// 1. Inbound cross-agent relay message in turn prompt.
			if msg, ok := parseInboundRelayPrompt(td, turn); ok {
				messages = append(messages, msg)
			}
			// 2. Outbound relay tool steps & subagent steps.
			for si := range turn.Steps {
				st := turn.Steps[si]
				if msg, ok := parseOutboundRelayStep(td, turn, st); ok {
					messages = append(messages, msg)
				}
				if isSubagentStep(st) {
					subagents = append(subagents, ObservedSubagent{
						ID:          fallbackStr(st.SubagentID, st.ID),
						StepID:      st.ID,
						Role:        fallbackStr(strings.TrimSpace(st.SubagentRole), "subagent"),
						Description: fallbackStr(strings.TrimSpace(st.Label), "Subagent task"),
						Status:      normalizeSubagentStatus(st.SubagentStatus, st.Status),
						ThreadID:    td.ID,
						ThreadTitle: td.Title,
						TurnID:      turn.ID,
						DurationMs:  st.DurationMs,
						StepCount:   len(st.Substeps),
					})
				}
			}
		}
	}

	sort.SliceStable(subagents, func(i, j int) bool {
		ri := subagents[i].Status == "running"
		rj := subagents[j].Status == "running"
		if ri != rj {
			return ri
		}
		return false
	})
	if len(subagents) > maxObservedSubagents {
		subagents = subagents[:maxObservedSubagents]
	}
	return messages, subagents
}

func isSubagentStep(st ToolStep) bool {
	if st.Kind == "subagent" {
		return true
	}
	if st.Kind != "" && st.Kind != "other" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(st.Label))
	return strings.HasPrefix(lower, "run ") && strings.Contains(lower, " subagent")
}

func normalizeSubagentStatus(subStatus, stepStatus string) string {
	s := strings.ToLower(strings.TrimSpace(fallbackStr(subStatus, stepStatus)))
	switch s {
	case "running", "in_progress", "pending":
		return "running"
	case "error", "failed":
		return "error"
	default:
		return "ok"
	}
}

func parseInboundRelayPrompt(td ThreadDetail, turn Turn) (RelayMessage, bool) {
	if turn.PeerOrigin != nil {
		po := turn.PeerOrigin
		body := strings.TrimSpace(turn.Prompt)
		if body == "" {
			return RelayMessage{}, false
		}
		ts := fallbackStr(po.ReceivedAt, fallbackStr(turn.CreatedAt, td.UpdatedAt))
		msgID := fallbackStr(po.MsgID, fmt.Sprintf("obs-in-%s-%s", td.ID, turn.ID))
		toName := fallbackStr(td.Title, string(td.Agent))
		toID := wsPeerID(td.ID)
		if po.IsBroadcast && po.ToAll {
			toID = "@all"
			toName = "All peers"
		}
		return RelayMessage{
			ID:           msgID,
			BroadcastID:  po.BroadcastID,
			IsBroadcast:  po.IsBroadcast,
			ToAll:        po.ToAll,
			From:         po.FromID,
			FromName:     fallbackStr(po.FromName, po.FromLabel),
			FromAgent:    po.FromAgent,
			FromThreadID: po.FromThreadID,
			FromBranch:   po.FromBranch,
			To:           toID,
			ToName:       toName,
			ToAgent:      td.Agent,
			ToThreadID:   td.ID,
			ToBranch:     td.Branch,
			Timestamp:    ts,
			Preview:      buildRelayPreview(body),
			Body:         truncateUTF8(body, maxRelayTextBytes),
			ReplyTo:      po.ReplyTo,
			Status:       "delivered",
			ThreadID:     td.ID,
		}, true
	}
	raw := strings.TrimSpace(turn.Prompt)
	m := relayFromHeaderRe.FindStringSubmatchIndex(raw)
	if m == nil {
		return RelayMessage{}, false
	}
	fromLabel := strings.TrimSpace(raw[m[2]:m[3]])
	body := strings.TrimSpace(raw[m[1]:])
	replyTo := ""
	msgID := fmt.Sprintf("obs-in-%s-%s", td.ID, turn.ID)
	fromID := fromLabel

	if idMatch := relaySenderIDRe.FindStringSubmatch(fromLabel); len(idMatch) == 2 {
		fromID = idMatch[1]
	}
	if rm := relayReplyPrefixRe.FindStringSubmatchIndex(body); rm != nil {
		replyTo = body[rm[2]:rm[3]]
		body = strings.TrimSpace(body[rm[1]:])
	}
	if fm := relayReplyFooterRe.FindStringSubmatchIndex(body); fm != nil {
		if fFrom := body[fm[2]:fm[3]]; fFrom != "" {
			fromID = fFrom
		}
		if fMsg := body[fm[4]:fm[5]]; fMsg != "" {
			msgID = fMsg
		}
		body = strings.TrimSpace(body[:fm[0]])
	}
	if body == "" {
		return RelayMessage{}, false
	}
	ts := turn.CreatedAt
	if ts == "" {
		ts = td.UpdatedAt
	}
	return RelayMessage{
		ID:         msgID,
		From:       fromID,
		FromName:   fromLabel,
		To:         td.ID,
		ToName:     fallbackStr(td.Title, string(td.Agent)),
		ToAgent:    td.Agent,
		ToThreadID: td.ID,
		ToBranch:   td.Branch,
		Timestamp:  ts,
		Preview:    buildRelayPreview(body),
		Body:       truncateUTF8(body, maxRelayTextBytes),
		ReplyTo:    replyTo,
		Status:     "observed",
		ThreadID:   td.ID,
	}, true
}

func parseOutboundRelayStep(td ThreadDetail, turn Turn, st ToolStep) (RelayMessage, bool) {
	if st.Kind != "" && st.Kind != "other" {
		return RelayMessage{}, false
	}
	lowerLabel := strings.ToLower(strings.TrimSpace(st.Label))
	isRelaySend := strings.Contains(lowerLabel, "agent_send") ||
		strings.Contains(lowerLabel, "agent send") ||
		strings.Contains(lowerLabel, "repose-agents: send") ||
		lowerLabel == "sendmessage" ||
		lowerLabel == "send_message" ||
		strings.HasPrefix(lowerLabel, "send message")
	if !isRelaySend {
		return RelayMessage{}, false
	}

	rawBody := strings.TrimSpace(fallbackStr(st.Detail, fallbackStr(st.Summary, st.Output)))
	toTarget := "peer"
	toName := ""
	bodyText := rawBody
	replyTo := ""
	msgID := ""
	isBroadcast := false
	toAll := false
	status := "observed"

	// Try JSON arguments if Detail holds a JSON object (common in MCP tool steps).
	if strings.HasPrefix(rawBody, "{") {
		var args map[string]any
		if json.Unmarshal([]byte(rawBody), &args) == nil {
			if v := strMapVal(args, "to", "recipient", "Recipient", "target"); v != "" {
				toTarget = v
				if strings.EqualFold(v, "@all") || strings.EqualFold(v, "all") {
					isBroadcast = true
					toAll = true
				}
			}
			if list, ok := args["targets"].([]any); ok && len(list) > 1 {
				isBroadcast = true
			}
			if v := strMapVal(args, "text", "message", "Message", "content"); v != "" {
				bodyText = v
			}
			if v := strMapVal(args, "reply_to", "replyTo"); v != "" {
				replyTo = v
			}
			if v := strMapVal(args, "msg_id"); v != "" {
				msgID = v
			}
		}
	}
	// Parse tool output JSON for msg_id, resolved target, broadcast metadata, and delivery state
	// so observed steps deduplicate cleanly against live relayHistory entries (P1-1).
	if outRaw := strings.TrimSpace(st.Output); strings.HasPrefix(outRaw, "{") {
		var out map[string]any
		if json.Unmarshal([]byte(outRaw), &out) == nil {
			if v := strMapVal(out, "msg_id"); v != "" {
				msgID = v
			}
			if v := strMapVal(out, "to"); v != "" {
				toTarget = v
				if strings.EqualFold(v, "@all") || strings.EqualFold(v, "all") {
					isBroadcast = true
					toAll = true
				}
			}
			if v := strMapVal(out, "to_name"); v != "" {
				toName = v
			}
			if b, ok := out["broadcast"].(bool); ok && b {
				isBroadcast = true
			}
			if v := strMapVal(out, "state"); v != "" {
				status = normalizeDeliveryStatus(v)
			}
		}
	}
	if bodyText == "" {
		bodyText = st.Label
	}
	if toName == "" {
		toName = toTarget
	}
	switch st.Status {
	case "error":
		status = "failed"
	case "running":
		status = "waiting"
	}
	ts := turn.CreatedAt
	if ts == "" {
		ts = td.UpdatedAt
	}
	id := msgID
	if id == "" {
		id = fmt.Sprintf("obs-out-%s-%s", td.ID, st.ID)
	}
	return RelayMessage{
		ID:           id,
		BroadcastID:  func() string { if isBroadcast { return id }; return "" }(),
		IsBroadcast:  isBroadcast,
		ToAll:        toAll,
		From:         wsPeerID(td.ID),
		FromName:     fallbackStr(td.Title, string(td.Agent)),
		FromAgent:    td.Agent,
		FromThreadID: td.ID,
		FromBranch:   td.Branch,
		To:           toTarget,
		ToName:       toName,
		Timestamp:    ts,
		Preview:      buildRelayPreview(bodyText),
		Body:         truncateUTF8(bodyText, maxRelayTextBytes),
		ReplyTo:      replyTo,
		Status:       status,
		ThreadID:     td.ID,
	}, true
}

func cloneRelayMessage(m RelayMessage) RelayMessage {
	if len(m.Recipients) > 0 {
		rec := make([]RelayRecipientStatus, len(m.Recipients))
		copy(rec, m.Recipients)
		m.Recipients = rec
	}
	return m
}

func aggregateBroadcastStatus(recips []RelayRecipientStatus) string {
	if len(recips) == 0 {
		return "delivered"
	}
	var pending, delivered, woke, replied, failed, skipped int
	for _, r := range recips {
		switch r.Status {
		case "queued", "waiting":
			pending++
		case "woke":
			woke++
		case "replied":
			replied++
		case "delivered":
			delivered++
		case "failed":
			failed++
		case "skipped":
			skipped++
		default:
			delivered++
		}
	}
	if pending > 0 {
		return "queued"
	}
	if failed > 0 && delivered == 0 && woke == 0 && replied == 0 {
		return "failed"
	}
	if replied > 0 && delivered == 0 && woke == 0 && failed == 0 {
		return "replied"
	}
	if woke > 0 && delivered == 0 && failed == 0 {
		return "woke"
	}
	if delivered > 0 || woke > 0 || replied > 0 {
		return "delivered"
	}
	if skipped > 0 {
		return "skipped"
	}
	return "delivered"
}

func (s *Server) recordRelayMessage(machine string, msg RelayMessage) {
	msg = cloneRelayMessage(msg)
	s.relayHistoryMu.Lock()
	defer s.relayHistoryMu.Unlock()
	if s.relayHistory == nil {
		s.relayHistory = make(map[string][]RelayMessage)
	}
	// Maintain explicit LRU order across machines so the oldest inactive
	// machine is evicted deterministically once maxRelayHistoryMachines is reached.
	if _, exists := s.relayHistory[machine]; exists {
		for i, k := range s.relayHistoryOrder {
			if k == machine {
				s.relayHistoryOrder = append(s.relayHistoryOrder[:i], s.relayHistoryOrder[i+1:]...)
				break
			}
		}
	} else if len(s.relayHistory) >= maxRelayHistoryMachines && len(s.relayHistoryOrder) > 0 {
		evict := s.relayHistoryOrder[0]
		s.relayHistoryOrder = s.relayHistoryOrder[1:]
		delete(s.relayHistory, evict)
	}
	s.relayHistoryOrder = append(s.relayHistoryOrder, machine)

	list := s.relayHistory[machine]
	// Upsert by message ID when present so status updates never duplicate rows.
	replaced := false
	if msg.ID != "" {
		for i := range list {
			if list[i].ID == msg.ID {
				list[i] = msg
				replaced = true
				break
			}
		}
	}
	if !replaced {
		list = append(list, msg)
	}
	if len(list) > maxRelayHistoryPerMachine {
		trimmed := make([]RelayMessage, maxRelayHistoryPerMachine)
		copy(trimmed, list[len(list)-maxRelayHistoryPerMachine:])
		list = trimmed
	}
	s.relayHistory[machine] = list
}

func (s *Server) updateRelayMessageDelivery(machine, msgID, recipientID, status, reason string) {
	if msgID == "" {
		return
	}
	s.relayHistoryMu.Lock()
	defer s.relayHistoryMu.Unlock()
	list := s.relayHistory[machine]
	for i := range list {
		if list[i].ID != msgID {
			continue
		}
		if list[i].IsBroadcast && recipientID != "" && len(list[i].Recipients) > 0 {
			// Copy-on-write slice so concurrent readers of snapshots never race (P0-5).
			nextRec := make([]RelayRecipientStatus, len(list[i].Recipients))
			copy(nextRec, list[i].Recipients)
			for j := range nextRec {
				if nextRec[j].ID == recipientID {
					nextRec[j].Status = status
					if reason != "" {
						nextRec[j].Reason = reason
					}
					break
				}
			}
			list[i].Recipients = nextRec
			list[i].Status = aggregateBroadcastStatus(nextRec)
			return
		}
		if status != "" {
			list[i].Status = status
		}
		return
	}
}

func (s *Server) relayHistorySnapshot(machine string) []RelayMessage {
	s.relayHistoryMu.Lock()
	defer s.relayHistoryMu.Unlock()
	src := s.relayHistory[machine]
	if len(src) == 0 {
		return nil
	}
	out := make([]RelayMessage, len(src))
	for i := range src {
		out[i] = cloneRelayMessage(src[i])
	}
	return out
}

func mergeRelayMessages(history, observed []RelayMessage, capCount int) []RelayMessage {
	seen := make(map[string]bool, len(history)+len(observed))
	merged := make([]RelayMessage, 0, len(history)+len(observed))
	for _, m := range history {
		if m.ID != "" && seen[m.ID] {
			continue
		}
		if m.ID != "" {
			seen[m.ID] = true
		}
		merged = append(merged, m)
	}
	for _, m := range observed {
		if m.ID != "" && seen[m.ID] {
			continue
		}
		if m.ID != "" {
			seen[m.ID] = true
		}
		merged = append(merged, m)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].Timestamp < merged[j].Timestamp
	})
	if capCount > 0 && len(merged) > capCount {
		merged = merged[len(merged)-capCount:]
	}
	return merged
}

func (s *Server) buildDemoAgentRelay(ctx context.Context, machine string) AgentRelayResponse {
	threads := s.runner.ListThreads(ctx, machine, "")
	firstThread := ""
	secondThread := ""
	if len(threads) > 0 {
		firstThread = threads[0].ID
	}
	if len(threads) > 1 {
		secondThread = threads[1].ID
	}
	now := time.Now().UTC()
	peers := []RelayPeerAgent{
		{
			ID:       "ws-conductor001",
			Agent:    AgentAgy,
			Name:     "conductor",
			Title:    "Investigate staging gateway p99 latency spike",
			Dir:      machine,
			Branch:   "main",
			Terminal: "workspace",
			State:    "working",
			Reach:    "workspace",
			CanSend:  true,
			ThreadID: firstThread,
		},
		{
			ID:       "ws-uibuilder02",
			Agent:    AgentClaude,
			Name:     "ui-builder",
			Title:    "Polish Workspace Comms timeline and cards",
			Dir:      machine + "-ui",
			Branch:   "feat/comms-ui",
			Terminal: "workspace",
			State:    "idle",
			Reach:    "workspace",
			CanSend:  true,
			ThreadID: secondThread,
		},
		{
			ID:       "a91d4408e2c72002",
			Agent:    AgentCodex,
			Name:     "codex-tests",
			Dir:      machine + "-tests",
			Branch:   "fix/retry-backoff",
			Pane:     "%2",
			Terminal: "tmux",
			State:    "idle",
			Reach:    "typed",
			CanSend:  true,
			Unread:   1,
		},
	}
	demoMsgs := []RelayMessage{
		{
			ID:           "demo-bcast-1",
			BroadcastID:  "demo-bcast-1",
			IsBroadcast:  true,
			ToAll:        true,
			From:         "ws-conductor001",
			FromName:     "conductor",
			FromAgent:    AgentAgy,
			FromThreadID: firstThread,
			FromBranch:   "main",
			To:           "@all",
			ToName:       "All peers (2)",
			Recipients: []RelayRecipientStatus{
				{ID: "ws-uibuilder02", Name: "ui-builder", Agent: AgentClaude, ThreadID: secondThread, Status: "delivered"},
				{ID: "a91d4408e2c72002", Name: "codex-tests", Agent: AgentCodex, Status: "delivered"},
			},
			Timestamp: now.Add(-6 * time.Minute).Format(time.RFC3339),
			Preview:   "Schema freeze on relay SSE events. ui-builder owns PeerMessageCard + Comms view; codex-tests runs race tests on fix/retry-backoff.",
			Body:      "Schema freeze on relay SSE events. ui-builder owns PeerMessageCard + Comms view; codex-tests runs race tests on fix/retry-backoff.",
			Status:    "delivered",
			ThreadID:  firstThread,
		},
		{
			ID:           "demo-relay-1",
			From:         "ws-conductor001",
			FromName:     "conductor",
			FromAgent:    AgentAgy,
			FromThreadID: firstThread,
			FromBranch:   "main",
			To:           "a91d4408e2c72002",
			ToName:       "codex-tests",
			ToAgent:      AgentCodex,
			ToBranch:     "fix/retry-backoff",
			Timestamp:    now.Add(-3 * time.Minute).Format(time.RFC3339),
			Preview:      "Run the integration test suite on fix/retry-backoff and report any race failures.",
			Body:         "Run the integration test suite on fix/retry-backoff and report any race failures.",
			Status:       "replied",
			ThreadID:     firstThread,
		},
		{
			ID:           "demo-relay-2",
			From:         "a91d4408e2c72002",
			FromName:     "codex-tests",
			FromAgent:    AgentCodex,
			FromBranch:   "fix/retry-backoff",
			To:           "ws-conductor001",
			ToName:       "conductor",
			ToAgent:      AgentAgy,
			ToThreadID:   firstThread,
			ToBranch:     "main",
			Timestamp:    now.Add(-2 * time.Minute).Format(time.RFC3339),
			Preview:      "All 42 race tests pass on fix/retry-backoff; ready for merge.",
			Body:         "All 42 race tests pass on fix/retry-backoff; ready for merge.",
			ReplyTo:      "demo-relay-1",
			Status:       "woke",
			ThreadID:     firstThread,
		},
		{
			ID:           "demo-relay-3",
			From:         "ws-uibuilder02",
			FromName:     "ui-builder",
			FromAgent:    AgentClaude,
			FromThreadID: secondThread,
			FromBranch:   "feat/comms-ui",
			To:           "ws-conductor001",
			ToName:       "conductor",
			ToAgent:      AgentAgy,
			ToThreadID:   firstThread,
			ToBranch:     "main",
			Timestamp:    now.Add(-40 * time.Second).Format(time.RFC3339),
			Preview:      "PeerMessageCard and Comms view are ready. Verified 1440x900 and 390x844 in light and dark themes.",
			Body:         "PeerMessageCard and Comms view are ready. Verified 1440x900 and 390x844 in light and dark themes.",
			ReplyTo:      "demo-bcast-1",
			Status:       "delivered",
			ThreadID:     firstThread,
		},
	}
	observedMsgs, subagents := s.collectThreadRelayData(ctx, machine, threads)
	historyMsgs := s.relayHistorySnapshot(machine)
	allMsgs := mergeRelayMessages(append(demoMsgs, historyMsgs...), observedMsgs, maxObservedRelayMessages)
	return AgentRelayResponse{
		Machine:        machine,
		RelayAvailable: true,
		RelayEnabled:   true,
		Peers:          peers,
		Messages:       nonNilSlice(allMsgs),
		Subagents:      nonNilSlice(subagents),
	}
}

func (s *Server) handleDemoAgentRelaySend(ctx context.Context, machine string, req RelaySendRequest) RelaySendResponse {
	demo := s.buildDemoAgentRelay(ctx, machine)
	msgID := newRelayMsgID()
	now := time.Now().UTC().Format(time.RFC3339)
	if isWorkspaceBroadcastTarget(req) {
		recips := make([]RelayRecipientStatus, 0, len(demo.Peers))
		for _, p := range demo.Peers {
			recips = append(recips, RelayRecipientStatus{
				ID: p.ID, Name: p.Name, Agent: p.Agent, ThreadID: p.ThreadID, Status: "delivered",
			})
		}
		toName := fmt.Sprintf("All peers (%d)", len(recips))
		msg := RelayMessage{
			ID:          msgID,
			BroadcastID: msgID,
			IsBroadcast: true,
			ToAll:       true,
			From:        "workspace",
			FromName:    "You",
			To:          "@all",
			ToName:      toName,
			Recipients:  recips,
			Timestamp:   now,
			Preview:     buildRelayPreview(strings.TrimSpace(req.Text)),
			Body:        req.Text,
			ReplyTo:     req.ReplyTo,
			Status:      "delivered",
		}
		s.recordRelayMessage(machine, msg)
		s.broker.Publish(WorkspaceEvent{Type: "relay.message", Machine: machine, Payload: msg})
		return RelaySendResponse{
			OK:         true,
			MsgID:      msgID,
			To:         "@all",
			ToName:     toName,
			Status:     "delivered",
			Broadcast:  true,
			Recipients: recips,
			Message:    msg,
		}
	}

	targetID := req.To
	targetName := req.To
	targetThread := ""
	var targetAgent AgentKind
	targetBranch := ""
	for _, p := range demo.Peers {
		if p.ID == req.To || p.Name == req.To || string(p.Agent) == req.To {
			targetID = p.ID
			targetName = p.Name
			targetThread = p.ThreadID
			targetAgent = p.Agent
			targetBranch = p.Branch
			break
		}
	}
	msg := RelayMessage{
		ID:         msgID,
		From:       "workspace",
		FromName:   "You",
		To:         targetID,
		ToName:     targetName,
		ToAgent:    targetAgent,
		ToThreadID: targetThread,
		ToBranch:   targetBranch,
		Timestamp:  now,
		Preview:    buildRelayPreview(strings.TrimSpace(req.Text)),
		Body:       req.Text,
		ReplyTo:    req.ReplyTo,
		Status:     "delivered",
		ThreadID:   targetThread,
	}
	s.recordRelayMessage(machine, msg)
	s.broker.Publish(WorkspaceEvent{
		Type:    "relay.message",
		Machine: machine,
		Payload: msg,
	})
	return RelaySendResponse{
		OK:       true,
		MsgID:    msgID,
		To:       targetID,
		ToName:   targetName,
		Status:   "delivered",
		ThreadID: targetThread,
		Message:  msg,
	}
}

func formatWorkspaceRelayText(text, replyTo string) string {
	if replyTo != "" {
		return "[reply_to " + replyTo + "] " + text
	}
	return text
}

func buildRelayPreview(text string) string {
	oneLine := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	return truncateUTF8(oneLine, relayPreviewRunes)
}

func normalizeRelayAgentKind(raw string) AgentKind {
	k := AgentKind(strings.ToLower(strings.TrimSpace(raw)))
	if isValidAgentKind(k) {
		return k
	}
	return AgentClaude
}

func normalizePeerState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "working", "busy", "active":
		return "working"
	case "needs_input", "needs_you", "waiting_input":
		return "needs_input"
	default:
		return "idle"
	}
}

func normalizeDeliveryStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "delivered":
		return "delivered"
	case "queued":
		return "queued"
	case "waiting":
		return "waiting"
	case "woke":
		return "woke"
	case "replied":
		return "replied"
	case "skipped":
		return "skipped"
	case "failed":
		return "failed"
	case "observed":
		return "observed"
	default:
		return "delivered"
	}
}

func validRelayReplyTo(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > maxRelayReplyToLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return false
		}
	}
	return true
}

func newRelayMsgID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "msg-" + hex.EncodeToString(b)
}

func relayRefusalFromError(err error) *hooksRelayRefusal {
	var ref *hooksRelayRefusal
	if errors.As(err, &ref) && ref != nil {
		return ref
	}
	return &hooksRelayRefusal{
		Code:    "delivery_failed",
		Message: err.Error(),
	}
}

func (r *hooksRelayRefusal) Error() string {
	if r == nil {
		return ""
	}
	return r.Message
}

func writeRelayRefusal(w http.ResponseWriter, status int, ref *hooksRelayRefusal) {
	payload := map[string]string{
		"code":  fallbackStr(ref.Code, "relay_error"),
		"error": fallbackStr(ref.Message, "agent relay refused the message"),
	}
	if ref.Hint != "" {
		payload["hint"] = ref.Hint
	}
	writeJSON(w, status, payload)
}
