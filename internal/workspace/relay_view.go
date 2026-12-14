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
	Dir      string    `json:"dir,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Pane     string    `json:"pane,omitempty"`
	Terminal string    `json:"terminal,omitempty"` // tmux | herdr | none
	State    string    `json:"state"`              // working | idle | needs_input
	Reach    string    `json:"reach,omitempty"`    // typed | inbox | none
	CanSend  bool      `json:"can_send"`
	Queued   int       `json:"queued,omitempty"`
	Unread   int       `json:"unread,omitempty"`
	ThreadID string    `json:"thread_id,omitempty"`
}

// RelayMessage is a bounded cross-agent relay message visible in Workspace.
// Bodies stay in memory only and are never persisted or logged.
type RelayMessage struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	FromName  string `json:"from_name"`
	To        string `json:"to"`
	ToName    string `json:"to_name"`
	Timestamp string `json:"timestamp"`
	Preview   string `json:"preview"`
	Body      string `json:"body,omitempty"`
	ReplyTo   string `json:"reply_to,omitempty"`
	Status    string `json:"status"` // delivered | queued | waiting | observed | failed
	ThreadID  string `json:"thread_id,omitempty"`
}

// ObservedSubagent summarizes an active or recent subagent step observed in a thread.
type ObservedSubagent struct {
	ID          string `json:"id"`
	StepID      string `json:"step_id,omitempty"`
	Role        string `json:"role"`
	Description string `json:"description"`
	Status      string `json:"status"` // running | ok | error
	ThreadID    string `json:"thread_id"`
	ThreadTitle string `json:"thread_title,omitempty"`
	TurnID      string `json:"turn_id"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	StepCount   int    `json:"step_count,omitempty"`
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
	To      string `json:"to"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to,omitempty"`
}

// RelaySendResponse is returned by POST /api/v1/machines/{m}/agents/relay/send.
type RelaySendResponse struct {
	OK            bool         `json:"ok"`
	MsgID         string       `json:"msg_id"`
	To            string       `json:"to"`
	ToName        string       `json:"to_name"`
	Status        string       `json:"status"` // delivered | queued | waiting
	QueuePosition int          `json:"queue_position,omitempty"`
	Hint          string       `json:"hint,omitempty"`
	ThreadID      string       `json:"thread_id,omitempty"`
	Message       RelayMessage `json:"message"`
}

// hooksRelayAgent matches guestd's GET /relay/agents row shape.
type hooksRelayAgent struct {
	ID       string `json:"id"`
	Agent    string `json:"agent"`
	Name     string `json:"name"`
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
	peers := make([]RelayPeerAgent, 0, len(rawPeers))
	for _, rp := range rawPeers {
		peer := RelayPeerAgent{
			ID:       rp.ID,
			Agent:    normalizeRelayAgentKind(rp.Agent),
			Name:     fallbackStr(strings.TrimSpace(rp.Name), rp.Agent),
			Dir:      rp.Dir,
			Branch:   rp.Branch,
			Pane:     rp.Pane,
			Terminal: rp.Terminal,
			State:    normalizePeerState(rp.State),
			Reach:    rp.Reach,
			CanSend:  rp.CanSend,
			Queued:   rp.Queued,
			Unread:   rp.Unread,
		}
		peer.ThreadID = matchPeerThreadID(peer, threads)
		peers = append(peers, peer)
	}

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

	if req.To == "" {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_argument", "target agent is required")
		return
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
	peers := make([]RelayPeerAgent, 0, len(rawPeers))
	for _, rp := range rawPeers {
		peer := RelayPeerAgent{
			ID:       rp.ID,
			Agent:    normalizeRelayAgentKind(rp.Agent),
			Name:     fallbackStr(strings.TrimSpace(rp.Name), rp.Agent),
			Dir:      rp.Dir,
			Branch:   rp.Branch,
			Pane:     rp.Pane,
			Terminal: rp.Terminal,
			State:    normalizePeerState(rp.State),
			Reach:    rp.Reach,
			CanSend:  rp.CanSend,
			Queued:   rp.Queued,
			Unread:   rp.Unread,
		}
		peer.ThreadID = matchPeerThreadID(peer, threads)
		peers = append(peers, peer)
	}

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
	if directThread != nil && targetID == "" {
		targetID = directThread.ID
		targetName = fallbackStr(directThread.Title, string(directThread.Agent))
		targetThreadID = directThread.ID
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
		ID:        msgID,
		From:      "workspace",
		FromName:  "You (Workspace)",
		To:        targetID,
		ToName:    targetName,
		Timestamp: now,
		Preview:   buildRelayPreview(trimmedText),
		Body:      req.Text,
		ReplyTo:   req.ReplyTo,
		Status:    status,
		ThreadID:  targetThreadID,
	}
	s.recordRelayMessage(m, msg)
	s.broker.Publish(WorkspaceEvent{
		Type:    "relay.updated",
		Machine: m,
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

func matchPeerThreadID(peer RelayPeerAgent, threads []ThreadSummary) string {
	if len(threads) == 0 {
		return ""
	}
	var sameAgent []ThreadSummary
	for _, th := range threads {
		if th.Agent == peer.Agent && !th.Settled {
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

	for i := 0; i < limit; i++ {
		td, err := s.runner.GetThread(ctx, machine, summaries[i].ID)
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
		ID:        msgID,
		From:      fromID,
		FromName:  fromLabel,
		To:        td.ID,
		ToName:    fallbackStr(td.Title, string(td.Agent)),
		Timestamp: ts,
		Preview:   buildRelayPreview(body),
		Body:      truncateUTF8(body, maxRelayTextBytes),
		ReplyTo:   replyTo,
		Status:    "observed",
		ThreadID:  td.ID,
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
	bodyText := rawBody
	replyTo := ""

	// Try JSON arguments if Detail holds a JSON object (common in MCP tool steps).
	if strings.HasPrefix(rawBody, "{") {
		var args map[string]any
		if json.Unmarshal([]byte(rawBody), &args) == nil {
			if v := strMapVal(args, "to", "recipient", "Recipient", "target"); v != "" {
				toTarget = v
			}
			if v := strMapVal(args, "text", "message", "Message", "content"); v != "" {
				bodyText = v
			}
			if v := strMapVal(args, "reply_to", "replyTo"); v != "" {
				replyTo = v
			}
		}
	}
	if bodyText == "" {
		bodyText = st.Label
	}
	status := "observed"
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
	return RelayMessage{
		ID:        fmt.Sprintf("obs-out-%s-%s", td.ID, st.ID),
		From:      td.ID,
		FromName:  fallbackStr(td.Title, string(td.Agent)),
		To:        toTarget,
		ToName:    toTarget,
		Timestamp: ts,
		Preview:   buildRelayPreview(bodyText),
		Body:      truncateUTF8(bodyText, maxRelayTextBytes),
		ReplyTo:   replyTo,
		Status:    status,
		ThreadID:  td.ID,
	}, true
}

func (s *Server) recordRelayMessage(machine string, msg RelayMessage) {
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

	list := append(s.relayHistory[machine], msg)
	if len(list) > maxRelayHistoryPerMachine {
		trimmed := make([]RelayMessage, maxRelayHistoryPerMachine)
		copy(trimmed, list[len(list)-maxRelayHistoryPerMachine:])
		list = trimmed
	}
	s.relayHistory[machine] = list
}

func (s *Server) relayHistorySnapshot(machine string) []RelayMessage {
	s.relayHistoryMu.Lock()
	defer s.relayHistoryMu.Unlock()
	src := s.relayHistory[machine]
	if len(src) == 0 {
		return nil
	}
	out := make([]RelayMessage, len(src))
	copy(out, src)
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
	if len(threads) > 0 {
		firstThread = threads[0].ID
	}
	now := time.Now().UTC()
	peers := []RelayPeerAgent{
		{
			ID:       "a7f2c901b4e11001",
			Agent:    AgentClaude,
			Name:     "claude-main",
			Dir:      machine,
			Branch:   "main",
			Pane:     "%1",
			Terminal: "tmux",
			State:    "working",
			Reach:    "typed",
			CanSend:  true,
			ThreadID: firstThread,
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
			ID:        "demo-relay-1",
			From:      "a7f2c901b4e11001",
			FromName:  "claude-main",
			To:        "a91d4408e2c72002",
			ToName:    "codex-tests",
			Timestamp: now.Add(-3 * time.Minute).Format(time.RFC3339),
			Preview:   "Run the integration test suite on fix/retry-backoff and report any race failures.",
			Body:      "Run the integration test suite on fix/retry-backoff and report any race failures.",
			Status:    "delivered",
			ThreadID:  firstThread,
		},
		{
			ID:        "demo-relay-2",
			From:      "a91d4408e2c72002",
			FromName:  "codex-tests",
			To:        "a7f2c901b4e11001",
			ToName:    "claude-main",
			Timestamp: now.Add(-1 * time.Minute).Format(time.RFC3339),
			Preview:   "All 42 race tests pass on fix/retry-backoff; ready for merge.",
			Body:      "All 42 race tests pass on fix/retry-backoff; ready for merge.",
			ReplyTo:   "demo-relay-1",
			Status:    "delivered",
			ThreadID:  firstThread,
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
	targetID := req.To
	targetName := req.To
	targetThread := ""
	for _, p := range demo.Peers {
		if p.ID == req.To || p.Name == req.To || string(p.Agent) == req.To {
			targetID = p.ID
			targetName = p.Name
			targetThread = p.ThreadID
			break
		}
	}
	msgID := newRelayMsgID()
	msg := RelayMessage{
		ID:        msgID,
		From:      "workspace",
		FromName:  "You (Workspace)",
		To:        targetID,
		ToName:    targetName,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Preview:   buildRelayPreview(strings.TrimSpace(req.Text)),
		Body:      req.Text,
		ReplyTo:   req.ReplyTo,
		Status:    "delivered",
		ThreadID:  targetThread,
	}
	s.recordRelayMessage(machine, msg)
	s.broker.Publish(WorkspaceEvent{
		Type:    "relay.updated",
		Machine: machine,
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
