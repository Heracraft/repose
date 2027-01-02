package relay

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

var (
	errWorkspaceSocketMismatch = errors.New("workspace callback socket peer pid mismatch")
	errWorkspaceBridgeDial     = errors.New("workspace bridge dial failed")
)

// Workspace bridge constants (DECISIONS I-2340, I-2342).
const (
	// TerminalWorkspace identifies a Workspace-managed peer in agents_list.
	TerminalWorkspace = "workspace"
	// MaxWorkspacePeers bounds how many Workspace threads guestd accepts
	// in one sync snapshot.
	MaxWorkspacePeers = 128
	// MaxWorkspaceDaemonPIDs bounds tracked shared daemon PIDs (agy/gemini/opencode/codex).
	MaxWorkspaceDaemonPIDs = 32
	// feedQueueCap bounds in-memory relay events waiting to be pushed to repose-workspace.
	feedQueueCap = 256

	// wsDialTimeout bounds Unix socket dialing to repose-workspace's local bridge.
	wsDialTimeout = 1 * time.Second
	// wsDeliverTimeout bounds a single synchronous POST /internal/relay/deliver handoff
	// to repose-workspace (which starts or queues a turn in memory and returns immediately).
	wsDeliverTimeout = 5 * time.Second
	// wsSpawnTimeout bounds POST /internal/relay/spawn (which may run git worktree add).
	wsSpawnTimeout = 30 * time.Second
	// wsEventTimeout bounds pushing one live relay.message / relay.delivery / relay.peers
	// event to repose-workspace's in-memory SSE broker.
	wsEventTimeout = 1500 * time.Millisecond
	// wsModelsTimeout bounds GET /internal/relay/models on relay.sock when an
	// agent calls agents_list(include_models=true) (DECISIONS I-2813).
	wsModelsTimeout = 5 * time.Second
	// wsMainTimeout bounds asking systemd for the unit's main process, inside
	// the 2.5 s the daemon waits for its sync.
	wsMainTimeout = 2 * time.Second
	// wsOtherFor is how long a daemon that is not the unit's own is refused
	// without asking systemd again.
	wsOtherFor = time.Minute
	// workspaceUnit is the unit every Workspace agent runs in.
	workspaceUnit = "repose-workspace.service"
	// wsHealthSync asks the daemon for its thread list at once; an older one
	// answers as to any health check.
	wsHealthSync = "/api/v1/health?relay_sync=1"
)

// Caller identifies who invoked a relay route on /run/repose/hooks.sock.
// PID comes from kernel SO_PEERCRED; Token is an optional per-thread ephemeral
// Workspace capability token sent via X-Repose-Relay-Token (DECISIONS I-2340).
type Caller struct {
	PID   int
	Token string
}

// WorkspacePeer describes one active (non-archived, non-deleted) Workspace thread
// synchronized from repose-workspace to guestd (DECISIONS I-2340, I-2632, I-2645).
type WorkspacePeer struct {
	ID             string `json:"id"`
	ThreadID       string `json:"thread_id"`
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	IsSubagent     bool   `json:"is_subagent,omitempty"`
	Role           string `json:"role,omitempty"`
	Name           string `json:"name"`
	Title          string `json:"title,omitempty"`
	Agent          string `json:"agent"`
	Model          string `json:"model,omitempty"`
	Dir            string `json:"dir,omitempty"`
	Branch         string `json:"branch,omitempty"`
	AccessMode     string `json:"access_mode,omitempty"` // plan | supervised | full (I-2604)
	State          string `json:"state"`                 // idle | working | needs_input
	UpdatedAt      string `json:"updated_at,omitempty"`  // RFC3339 last activity timestamp (I-2632)
	SpawnedBy      string `json:"spawned_by,omitempty"`  // thread ID of the caller that created this thread via delegate_task, or its peer ID when the caller has no thread (I-2632, I-2650)
	ActivePIDs     []int  `json:"active_pids,omitempty"`
	Token          string `json:"token,omitempty"`
	SpawnGen       uint64 `json:"-"`
}

// WorkspaceDaemonPID identifies a shared harness daemon managed by repose-workspace
// (such as agy/gemini/opencode ACP or codex app-server) for process deduplication.
type WorkspaceDaemonPID struct {
	PID   int    `json:"pid"`
	Agent string `json:"agent"`
}

// WorkspaceSyncRequest is POST /relay/workspace/sync on hooks.sock from repose-workspace.
type WorkspaceSyncRequest struct {
	CallbackSocket string               `json:"callback_socket,omitempty"`
	SyncGen        uint64               `json:"sync_gen,omitempty"`
	Peers          []WorkspacePeer      `json:"peers"`
	DaemonPIDs     []WorkspaceDaemonPID `json:"daemon_pids,omitempty"`
}

// WorkspaceTurnEvent is POST /relay/workspace/turn on hooks.sock from repose-workspace
// reporting turn lifecycle transitions for a Workspace thread (prompt, completed, error, needs_input).
type WorkspaceTurnEvent struct {
	ThreadID string `json:"thread_id"`
	Kind     string `json:"kind"` // prompt | completed | error | needs_input
	State    string `json:"state,omitempty"`
	Summary  string `json:"summary,omitempty"`
	// NotifyThreadID names a specific Workspace thread (e.g. a full-mode parent
	// or ancestor approver for a subagent's tool_exec prompt, I-3050) that must
	// receive this event even if its one-shot Turn-1 subscription already ended.
	NotifyThreadID string `json:"notify_thread_id,omitempty"`
	// GoalChainReset marks synthetic prompt events sent by repose-workspace's
	// restartGoalChain for older guestd builds (pre-I-2758). New guestd ignores
	// them for loop/depth resets so Goal threads keep PairBurst protection.
	GoalChainReset bool `json:"goal_chain_reset,omitempty"`
}

// WorkspaceDeliverRequest is POST /internal/relay/deliver from guestd to repose-workspace.
type WorkspaceDeliverRequest struct {
	SayID         string   `json:"say_id"`
	ThreadID      string   `json:"thread_id"`
	MsgID         string   `json:"msg_id,omitempty"`
	ReplyTo       string   `json:"reply_to,omitempty"`
	BroadcastID   string   `json:"broadcast_id,omitempty"`
	IsBroadcast   bool     `json:"is_broadcast,omitempty"`
	ToAll         bool     `json:"to_all,omitempty"`
	Recipients    []string `json:"recipients,omitempty"`
	FromID        string   `json:"from_id"`
	FromName      string   `json:"from_name"`
	FromLabel     string   `json:"from_label,omitempty"`
	FromAgent     string   `json:"from_agent,omitempty"`
	FromThreadID  string   `json:"from_thread_id,omitempty"`
	FromBranch    string   `json:"from_branch,omitempty"`
	FromCanSend   bool     `json:"from_can_send,omitempty"`
	TargetCanSend bool     `json:"target_can_send,omitempty"`
	Text          string   `json:"text"`
	IsSpawn       bool     `json:"is_spawn,omitempty"`
	IsWake        bool     `json:"is_wake,omitempty"`
	WakeKind      string   `json:"wake_kind,omitempty"`
	Timestamp     string   `json:"timestamp,omitempty"`
}

// WorkspaceDeliverResponse is the JSON answer from POST /internal/relay/deliver.
type WorkspaceDeliverResponse struct {
	State string `json:"state"` // delivered | waiting
	// ResetHop is retained on the wire for one release during rolling upgrades
	// after I-2758 removed message hop budgets.
	ResetHop bool   `json:"reset_hop,omitempty"`
	Code     string `json:"code,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// RelayFeedRecipient records one recipient's delivery state inside a grouped broadcast feed event.
type RelayFeedRecipient struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Agent         string `json:"agent,omitempty"`
	ThreadID      string `json:"thread_id,omitempty"`
	Status        string `json:"status"` // delivered | queued | waiting | woke | replied | skipped | failed
	QueuePosition int    `json:"queue_position,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// RelayFeedEvent is a real-time in-memory event pushed from guestd to repose-workspace
// (POST /internal/relay/event) so the Workspace Comms UI updates via SSE without polling
// or scraping thread markdown (DECISIONS I-2342). Bodies stay in memory only and are
// never persisted or logged.
type RelayFeedEvent struct {
	Type          string               `json:"type"` // relay.message | relay.delivery | relay.peers
	ID            string               `json:"id,omitempty"`
	BroadcastID   string               `json:"broadcast_id,omitempty"`
	IsBroadcast   bool                 `json:"is_broadcast,omitempty"`
	ToAll         bool                 `json:"to_all,omitempty"`
	From          string               `json:"from,omitempty"`
	FromName      string               `json:"from_name,omitempty"`
	FromAgent     string               `json:"from_agent,omitempty"`
	FromThreadID  string               `json:"from_thread_id,omitempty"`
	FromBranch    string               `json:"from_branch,omitempty"`
	To            string               `json:"to,omitempty"`
	ToName        string               `json:"to_name,omitempty"`
	ToAgent       string               `json:"to_agent,omitempty"`
	ToThreadID    string               `json:"to_thread_id,omitempty"`
	ToBranch      string               `json:"to_branch,omitempty"`
	Recipients    []RelayFeedRecipient `json:"recipients,omitempty"`
	RecipientID   string               `json:"recipient_id,omitempty"`
	Body          string               `json:"body,omitempty"`
	ReplyTo       string               `json:"reply_to,omitempty"`
	Status        string               `json:"status,omitempty"` // delivered | queued | waiting | woke | replied | failed
	QueuePosition int                  `json:"queue_position,omitempty"`
	Reason        string               `json:"reason,omitempty"`
	Timestamp     string               `json:"timestamp,omitempty"`
}

// SyncWorkspace registers or refreshes the active Workspace threads, shared daemon PIDs,
// per-thread capability tokens, and local delivery callback socket from repose-workspace.
func (r *Relay) SyncWorkspace(pid int, req WorkspaceSyncRequest) error {
	if ok, reason := r.machineWorkspaceReason(pid); !ok {
		r.log.Warn("relay workspace sync rejected", "event", "relay_workspace_rejected", "code", "unauthorized", "reason", reason)
		return refuse(CodeNoSender, "only repose-workspace may register workspace threads")
	}
	sock := strings.TrimSpace(req.CallbackSocket)
	if sock != "" && !r.allowedWorkspaceSocket(sock) {
		r.log.Warn("relay workspace callback socket rejected", "event", "relay_workspace_rejected", "code", "invalid_socket")
		return refuse(CodeInvalidArg, "workspace callback socket path is outside the allowed directory")
	}

	now := r.now()
	peers := make(map[string]WorkspacePeer, min(len(req.Peers), MaxWorkspacePeers))
	tokens := make(map[string]string, min(len(req.Peers), MaxWorkspacePeers))
	var becameIdle []string

	for _, p := range req.Peers {
		if len(peers) >= MaxWorkspacePeers {
			break
		}
		tid := strings.TrimSpace(p.ThreadID)
		id := strings.TrimSpace(p.ID)
		if tid == "" || id == "" {
			continue
		}
		p.ThreadID = tid
		p.ID = id
		p.Agent = normalizeWorkspaceAgent(p.Agent)
		p.Name = sanitizeWorkspacePeerName(p.Name, p.Agent, tid)
		p.State = normalizeWorkspaceState(p.State)
		p.AccessMode = normalizeAccessMode(p.AccessMode)
		if len(p.ActivePIDs) > 16 {
			p.ActivePIDs = p.ActivePIDs[:16]
		}
		peers[tid] = p
		if tok := strings.TrimSpace(p.Token); len(tok) >= 32 {
			tokens[tok] = tid
		}
	}

	daemons := make(map[int]string, min(len(req.DaemonPIDs), MaxWorkspaceDaemonPIDs))
	for _, d := range req.DaemonPIDs {
		if len(daemons) >= MaxWorkspaceDaemonPIDs {
			break
		}
		if d.PID > 1 {
			daemons[d.PID] = normalizeWorkspaceAgent(d.Agent)
		}
	}

	_, _, wsStart, _ := procStat(r.cfg.ProcRoot, pid)

	r.mu.Lock()
	// Preserve any thread spawned at a newer state generation than this sync
	// snapshot so an in-flight SyncNow started before handleSpawn cannot erase
	// a newly spawned peer or its capability token (I-2604). Generations count
	// within one daemon: the next one starts at 0 and lists what it loaded.
	if r.wsPID == pid && r.wsStart == wsStart {
		for tid, prev := range r.wsPeers {
			if prev.SpawnGen > req.SyncGen {
				if _, exists := peers[tid]; !exists && len(peers) < MaxWorkspacePeers {
					peers[tid] = prev
					if tok := strings.TrimSpace(prev.Token); len(tok) >= 32 {
						tokens[tok] = tid
					}
				}
			}
		}
	}
	wsChanged := pid != r.wsPID || wsStart != r.wsStart
	digest := workspacePeersFingerprint(peers)
	peerCount := len(peers)
	for tid, p := range peers {
		prev, existed := r.wsPeers[tid]
		if p.State != sample.StateWorking && (!existed || prev.State == sample.StateWorking || wsChanged) {
			becameIdle = append(becameIdle, "ws:"+tid)
		}
	}
	peersChanged := digest != r.wsPeersDigest
	r.wsPeers = peers
	r.wsTokens = tokens
	r.wsDaemonPIDs = daemons
	r.wsCallbackSock = sock
	r.wsPID = pid
	r.wsStart = wsStart
	r.wsPeersDigest = digest
	r.wsSyncedAt = now
	if len(peers) > 0 {
		r.wsHadPeers = true
	}
	r.wsWakeLastFail = time.Time{}
	if r.wsSyncCh != nil {
		close(r.wsSyncCh)
		r.wsSyncCh = make(chan struct{})
	}
	hasPendingWork := false
	for _, k := range becameIdle {
		if len(r.outbox[k]) > 0 || len(r.mail[k]) > 0 {
			hasPendingWork = true
			break
		}
	}
	r.mu.Unlock()

	if hasPendingWork {
		r.signalDrain()
		r.signalWake()
	}
	if peersChanged {
		r.emitFeedEvent(RelayFeedEvent{
			Type:      "relay.peers",
			Timestamp: now.UTC().Format(time.RFC3339),
		})
	}
	r.log.Info("relay workspace synced", "event", "relay_workspace_sync", "count", peerCount)
	return nil
}

func workspacePeersFingerprint(peers map[string]WorkspacePeer) string {
	if len(peers) == 0 {
		return ""
	}
	keys := make([]string, 0, len(peers))
	for k := range peers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		p := peers[k]
		b.WriteString(p.ThreadID)
		b.WriteByte('|')
		b.WriteString(p.ID)
		b.WriteByte('|')
		b.WriteString(p.Agent)
		b.WriteByte('|')
		b.WriteString(p.Model)
		b.WriteByte('|')
		b.WriteString(p.Name)
		b.WriteByte('|')
		b.WriteString(p.Title)
		b.WriteByte('|')
		b.WriteString(p.State)
		b.WriteByte('|')
		b.WriteString(p.Branch)
		b.WriteByte('|')
		b.WriteString(p.Dir)
		b.WriteByte('|')
		b.WriteString(p.SpawnedBy)
		b.WriteByte('|')
		b.WriteString(p.ParentThreadID)
		b.WriteByte('|')
		if p.IsSubagent {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		b.WriteByte('|')
		b.WriteString(p.Role)
		b.WriteByte('|')
		b.WriteString(p.AccessMode)
		b.WriteByte('\n')
	}
	return b.String()
}

// ObserveWorkspaceTurn records a turn lifecycle event for a Workspace thread
// (prompt, completed, error, needs_input), updating its live state, notifying
// subscribers, and draining any queued peer messages or reactive wakes.
func (r *Relay) ObserveWorkspaceTurn(pid int, ev WorkspaceTurnEvent) error {
	if ok, reason := r.machineWorkspaceReason(pid); !ok {
		r.log.Warn("relay workspace turn rejected", "event", "relay_workspace_rejected", "code", "unauthorized", "reason", reason)
		return refuse(CodeNoSender, "only repose-workspace may report workspace turn events")
	}
	tid := strings.TrimSpace(ev.ThreadID)
	if tid == "" {
		return refuse(CodeInvalidArg, "thread_id is required")
	}

	r.mu.Lock()
	p, ok := r.wsPeers[tid]
	if !ok {
		r.mu.Unlock()
		return refuse(CodeNotFound, "workspace thread %s is not registered", tid)
	}
	if ev.State != "" {
		p.State = normalizeWorkspaceState(ev.State)
	} else {
		switch ev.Kind {
		case sample.KindPrompt, sample.KindResume:
			p.State = sample.StateWorking
		case sample.KindNeedsInput:
			p.State = sample.StateNeedsInput
		case sample.KindCompleted, sample.KindError:
			p.State = sample.StateIdle
		}
	}
	p.UpdatedAt = r.now().UTC().Format(time.RFC3339)
	r.wsPeers[tid] = p
	r.wsPeersDigest = workspacePeersFingerprint(r.wsPeers)
	agent := workspacePeerToRelayAgent(p)
	r.mu.Unlock()

	if !ev.GoalChainReset {
		r.observeAgentWithNotify(agent, ev.Kind, ev.Summary, strings.TrimSpace(ev.NotifyThreadID))
	}
	if ev.Kind == sample.KindCompleted || ev.Kind == sample.KindError {
		r.signalDrain()
		r.signalWake()
	}
	r.emitFeedEvent(RelayFeedEvent{
		Type:      "relay.peers",
		Timestamp: r.now().UTC().Format(time.RFC3339),
	})
	return nil
}

// machineWorkspaceReason reports whether pid is the machine's own Workspace daemon
// and returns a fixed, privacy-safe rejection reason on failure.
// Its binary and its cgroup do not tell: an agent of a thread runs in the
// daemon's unit, and a repose-workspace it starts has both (I-2736). systemd
// knows the unit's one main process.
func (r *Relay) machineWorkspaceReason(pid int) (bool, string) {
	if ok, reason := r.verifyWorkspaceCallerReason(pid); !ok {
		return false, reason
	}
	if r.cfg.WorkspaceMainPID == nil {
		return true, ""
	}
	_, _, start, ok := procStat(r.cfg.ProcRoot, pid)
	if !ok {
		return false, "proc_stat_failed"
	}
	proc := strconv.Itoa(pid) + ":" + start
	r.mu.Lock()
	switch {
	case proc == r.wsMain:
		r.mu.Unlock()
		return true, ""
	case proc == r.wsOther && r.now().Sub(r.wsOtherAt) < wsOtherFor:
		r.mu.Unlock()
		return false, "second_daemon"
	}
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), wsMainTimeout)
	defer cancel()
	main, err := r.cfg.WorkspaceMainPID(ctx)

	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		// No answer from systemd: the daemon that is registered stays.
		r.reapDeadWorkspaceLocked()
		if r.wsPID <= 1 || r.wsPID == pid {
			return true, ""
		}
		return false, "second_daemon"
	}
	if main == pid {
		r.wsMain = proc
		return true, ""
	}
	if proc != r.wsOther {
		r.log.Warn("a second workspace daemon is not registered", "event", "relay_workspace_rejected", "code", "second_daemon")
	}
	r.wsOther, r.wsOtherAt = proc, r.now()
	return false, "second_daemon"
}

func (r *Relay) verifyWorkspaceCaller(pid int) bool {
	ok, _ := r.verifyWorkspaceCallerReason(pid)
	return ok
}

// verifyWorkspaceCallerReason checks whether pid is an authentic installed
// repose-workspace binary inside repose-workspace.service's cgroup and returns
// a fixed, privacy-safe rejection reason on failure (never paths or tenant text).
func (r *Relay) verifyWorkspaceCallerReason(pid int) (bool, string) {
	if r.cfg.VerifyWorkspaceCaller != nil {
		if r.cfg.VerifyWorkspaceCaller(pid) {
			return true, ""
		}
		return false, "override"
	}
	if pid <= 1 {
		return false, "invalid_pid"
	}
	rawExe := exePath(r.cfg.ProcRoot, pid)
	if rawExe == "" {
		return false, "missing_exe"
	}
	exe := cleanWorkspaceExe(rawExe)
	if exe == "" {
		return false, "wrong_basename"
	}
	fi, err := os.Stat(filepath.Join(r.cfg.ProcRoot, strconv.Itoa(pid), "exe"))
	if err != nil {
		return false, "stat_failed"
	}
	if !isTrustedWorkspaceExe(exe, fi) {
		return false, "untrusted_exe"
	}
	if cgroupPath := r.cfg.WorkspaceCgroupProcs; cgroupPath != "" {
		b, err := os.ReadFile(cgroupPath)
		if err != nil {
			return false, "cgroup_missing"
		}
		trimmed := strings.TrimSpace(string(b))
		if trimmed == "" {
			return false, "cgroup_empty"
		}
		want := strconv.Itoa(pid)
		found := false
		for _, line := range strings.Split(trimmed, "\n") {
			if strings.TrimSpace(line) == want {
				found = true
				break
			}
		}
		if !found {
			return false, "cgroup_mismatch"
		}
	}
	return true, ""
}

// cleanWorkspaceExe strips Linux's single trailing " (deleted)" suffix from
// /proc/<pid>/exe so a running repose-workspace draining turns after a live
// layer switch or binary swap still verifies against its root-owned open inode (I-2736).
func cleanWorkspaceExe(raw string) string {
	exe := strings.TrimSuffix(raw, " (deleted)")
	if exe == "" || filepath.Base(exe) != "repose-workspace" {
		return ""
	}
	return exe
}

func isTrustedWorkspaceExe(exe string, fi os.FileInfo) bool {
	return isTrustedSystemExe(exe, fi)
}

func (r *Relay) allowedWorkspaceSocket(sock string) bool {
	clean := filepath.Clean(sock)
	if !filepath.IsAbs(clean) {
		return false
	}
	if dir := strings.TrimSpace(r.cfg.AllowedWorkspaceSockDir); dir != "" {
		allowed := filepath.Clean(dir)
		return clean == allowed || strings.HasPrefix(clean, allowed+string(os.PathSeparator))
	}
	// Default guest convention: /run/repose/workspace/*.sock
	return strings.HasPrefix(clean, "/run/repose/workspace/")
}

func normalizeWorkspaceAgent(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "claude", "codex", "opencode", "gemini", "agy", "pi":
		return strings.ToLower(strings.TrimSpace(a))
	default:
		return "claude"
	}
}

func normalizeWorkspaceState(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case sample.StateWorking, "busy", "active":
		return sample.StateWorking
	case sample.StateNeedsInput, "needs_you", "waiting_input":
		return sample.StateNeedsInput
	default:
		return sample.StateIdle
	}
}

func sanitizeWorkspacePeerName(name, agent, threadID string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		if len(name) > 48 {
			name = name[:48]
		}
		return name
	}
	if len(threadID) >= 6 {
		return agent + "-" + threadID[len(threadID)-6:]
	}
	return agent
}

// VersionGatedCatalog describes a model filtered out by the installed CLI
// version floor so agents know why a newer model ID is unavailable (I-2813).
type VersionGatedCatalog struct {
	ID         string `json:"id"`
	MinVersion string `json:"min_version"`
}

// AgentModelCatalog is one installed harness entry returned by
// GET /internal/relay/models and agents_list(include_models=true) (I-2813).
type AgentModelCatalog struct {
	Agent            string                `json:"agent"`
	DefaultModel     string                `json:"default_model,omitempty"`
	DefaultEffort    string                `json:"default_effort,omitempty"`
	Models           []string              `json:"models,omitempty"`
	TotalModels      int                   `json:"total_models,omitempty"`
	InstalledVersion string                `json:"installed_version,omitempty"`
	VersionGated     []VersionGatedCatalog `json:"version_gated,omitempty"`
}

// WorkspaceModelsResponse is the JSON answer from GET /internal/relay/models.
type WorkspaceModelsResponse struct {
	Agents []AgentModelCatalog `json:"agents"`
}

func workspacePeerToRelayAgent(p WorkspacePeer) sample.RelayAgent {
	pids := make([]int, len(p.ActivePIDs))
	copy(pids, p.ActivePIDs)
	return sample.RelayAgent{
		ID:             p.ID,
		Agent:          p.Agent,
		Model:          p.Model,
		Name:           p.Name,
		Title:          p.Title,
		ThreadID:       p.ThreadID,
		ParentThreadID: p.ParentThreadID,
		IsSubagent:     p.IsSubagent,
		SubagentRole:   p.Role,
		PIDs:           pids,
		Terminal:       TerminalWorkspace,
		State:          p.State,
		Reach:          sample.ReachWorkspace,
		Dir:            p.Dir,
		Branch:         p.Branch,
		UpdatedAt:      p.UpdatedAt,
		SpawnedBy:      p.SpawnedBy,
	}
}

// fetchWorkspaceModels queries GET /internal/relay/models over relay.sock so
// agents_list(include_models=true) returns live defaults and available model IDs
// without bloating guestd memory or default peer listings (I-2813).
func (r *Relay) fetchWorkspaceModels(ctx context.Context) ([]AgentModelCatalog, error) {
	if r.cfg.WorkspaceModels != nil {
		return r.cfg.WorkspaceModels(ctx)
	}
	r.ensureWorkspaceAwake(ctx, true)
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
			return nil, errors.New("workspace bridge not connected")
		}

		reqCtx, cancel := context.WithTimeout(ctx, wsModelsTimeout)
		client, cleanup := r.workspaceHTTPClient(wsModelsTimeout, sock, expectedPID, verifyPeer)
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://workspace/internal/relay/models", nil)
		if err != nil {
			cleanup()
			cancel()
			return nil, err
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			cleanup()
			cancel()
			canRetry := attempt == 0 && (errors.Is(err, errWorkspaceBridgeDial) || errors.Is(err, errWorkspaceSocketMismatch))
			if canRetry && r.recoverWorkspaceBridge(ctx, expectedPID, syncedAt) {
				continue
			}
			return nil, errors.New("workspace bridge did not answer")
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		_ = resp.Body.Close()
		cleanup()
		cancel()

		if resp.StatusCode == http.StatusNotFound {
			return nil, errors.New("workspace daemon predates model discovery")
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("workspace bridge returned HTTP %d", resp.StatusCode)
		}
		var out WorkspaceModelsResponse
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, errors.New("invalid model catalog response")
		}
		return out.Agents, nil
	}
	return nil, errors.New("workspace bridge did not answer")
}

// reapDeadWorkspaceLocked drops stale Workspace registration state when
// repose-workspace has exited or its PID was reused. Caller holds r.mu.
func (r *Relay) reapDeadWorkspaceLocked() {
	if r.wsPID <= 1 {
		return
	}
	if r.cfg.VerifyWorkspaceCaller != nil && r.wsStart == "" {
		return
	}
	_, _, start, alive := procStat(r.cfg.ProcRoot, r.wsPID)
	if !alive || (r.wsStart != "" && start != r.wsStart) {
		if len(r.wsPeers) > 0 {
			r.wsHadPeers = true
		}
		r.wsPeers = map[string]WorkspacePeer{}
		r.wsTokens = map[string]string{}
		r.wsDaemonPIDs = map[int]string{}
		r.wsCallbackSock = ""
		r.wsPID = 0
		r.wsStart = ""
		r.wsPeersDigest = ""
	}
}

// ensureWorkspaceAwake socket-activates an idle-exited repose-workspace daemon
// via GET /api/v1/health on WorkspaceActivateSocket and waits briefly for its
// initial SyncWorkspace so tmux agents can still list and wake parked Workspace
// threads after repose-workspace's idle timeout (DECISIONS I-2588).
func (r *Relay) ensureWorkspaceAwake(ctx context.Context, force bool) bool {
	actSock := strings.TrimSpace(r.cfg.WorkspaceActivateSocket)
	if actSock == "" {
		return false
	}
	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	if r.wsPID > 1 {
		r.mu.Unlock()
		return false
	}
	if !force && !r.wsHadPeers {
		r.mu.Unlock()
		return false
	}
	if !r.wsWakeLastFail.IsZero() && r.now().Sub(r.wsWakeLastFail) < 5*time.Second {
		r.mu.Unlock()
		return false
	}
	r.mu.Unlock()

	r.wsWakeMu.Lock()
	defer r.wsWakeMu.Unlock()

	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	if r.wsPID > 1 {
		r.mu.Unlock()
		return true
	}
	if !force && !r.wsHadPeers {
		r.mu.Unlock()
		return false
	}
	if !r.wsWakeLastFail.IsZero() && r.now().Sub(r.wsWakeLastFail) < 5*time.Second {
		r.mu.Unlock()
		return false
	}
	syncCh := r.wsSyncCh
	r.mu.Unlock()

	if _, err := os.Stat(actSock); err != nil {
		r.mu.Lock()
		r.wsWakeLastFail = r.now()
		r.mu.Unlock()
		return false
	}

	pokeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, cleanup := r.workspaceHTTPClient(2*time.Second, actSock, 0, false)
	defer cleanup()
	req, err := http.NewRequestWithContext(pokeCtx, http.MethodGet, "http://workspace/api/v1/health", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		r.mu.Lock()
		r.wsWakeLastFail = r.now()
		r.mu.Unlock()
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()

	// Wait briefly for the newly activated repose-workspace to push SyncWorkspace.
	waitTimer := time.NewTimer(2 * time.Second)
	defer waitTimer.Stop()
	select {
	case <-syncCh:
		return true
	case <-waitTimer.C:
		r.mu.Lock()
		awake := r.wsPID > 1
		r.mu.Unlock()
		return awake
	case <-ctx.Done():
		return false
	}
}

// ownedWorkspacePIDsLocked returns all live PIDs owned by repose-workspace
// (the daemon itself, shared harness daemons, and per-thread active PIDs).
// Caller holds r.mu.
func (r *Relay) ownedWorkspacePIDsLocked() map[int]bool {
	owned := make(map[int]bool, len(r.wsDaemonPIDs)+len(r.wsPeers)+1)
	if r.wsPID > 1 {
		owned[r.wsPID] = true
	}
	for pid := range r.wsDaemonPIDs {
		if pid > 1 {
			owned[pid] = true
		}
	}
	for _, p := range r.wsPeers {
		for _, pid := range p.ActivePIDs {
			if pid > 1 {
				owned[pid] = true
			}
		}
	}
	return owned
}

// WorkspaceSignals returns a point-in-time snapshot of live Workspace threads
// and all Workspace-owned PIDs for sample.Watcher.Signals (DECISIONS I-2584).
// Stale Workspace peers are reaped immediately when repose-workspace has exited
// or its PID was reused. Never reads /proc/*/cmdline or /proc/*/environ.
func (r *Relay) WorkspaceSignals() ([]sample.WorkspaceSignal, map[int]bool) {
	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	owned := r.ownedWorkspacePIDsLocked()
	peers := make([]sample.WorkspaceSignal, 0, len(r.wsPeers))
	for _, p := range r.wsPeers {
		peers = append(peers, sample.WorkspaceSignal{
			ThreadID: p.ThreadID,
			Agent:    p.Agent,
			State:    p.State,
		})
	}
	r.mu.Unlock()
	return peers, owned
}

// IsWorkspaceOwnedProc reports whether a "pid:starttime" process key belongs
// to repose-workspace or any tracked Workspace daemon or thread subprocess.
func (r *Relay) IsWorkspaceOwnedProc(procKey string) bool {
	if procKey == "" {
		return false
	}
	pidS, _, ok := strings.Cut(procKey, ":")
	if !ok {
		return false
	}
	pid, err := strconv.Atoi(pidS)
	if err != nil || pid <= 1 {
		return false
	}
	return r.IsWorkspaceOwnedPID(pid)
}

// IsWorkspaceOwnedPID reports whether pid or any of its /proc ancestors
// (reading only /proc/<pid>/stat) belongs to repose-workspace or any tracked
// Workspace daemon or thread subprocess.
func (r *Relay) IsWorkspaceOwnedPID(pid int) bool {
	if pid <= 1 {
		return false
	}
	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	owned := r.ownedWorkspacePIDsLocked()
	r.mu.Unlock()
	if len(owned) == 0 {
		return false
	}
	return r.isPIDOwnedByWorkspace(pid, owned)
}

// allAgents merges the watcher's live agents with registered Workspace threads,
// deduplicates raw windowless OS processes owned by repose-workspace, and sorts
// uniformly by live state (working/needs_input first), recency (newest
// UpdatedAt descending), then name and ID without giving tmux priority over
// Workspace threads (DECISIONS I-2340, I-2632).
func (r *Relay) allAgents() []sample.RelayAgent {
	raw := r.cfg.Source.RelayAgents()

	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	ownedPIDs := r.ownedWorkspacePIDsLocked()
	wsList := make([]WorkspacePeer, 0, len(r.wsPeers))
	for _, p := range r.wsPeers {
		wsList = append(wsList, p)
	}
	r.mu.Unlock()

	out := make([]sample.RelayAgent, 0, len(raw)+len(wsList))
	for _, a := range raw {
		if a.Terminal == "none" && len(ownedPIDs) > 0 && r.isOwnedByWorkspace(a.Proc, ownedPIDs) {
			// Deduplicate raw windowless process already represented as a Workspace peer.
			continue
		}
		out = append(out, a)
	}
	for _, p := range wsList {
		out = append(out, workspacePeerToRelayAgent(p))
	}

	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := relayStateSortRank(out[i].State), relayStateSortRank(out[j].State)
		if ri != rj {
			return ri < rj
		}
		ti, oki := parsePeerTime(out[i].UpdatedAt)
		tj, okj := parsePeerTime(out[j].UpdatedAt)
		if oki && okj && !ti.Equal(tj) {
			return ti.After(tj)
		}
		if oki != okj {
			return oki
		}
		ni, nj := name(out[i]), name(out[j])
		if ni != nj {
			return ni < nj
		}
		if out[i].ThreadID != out[j].ThreadID {
			return out[i].ThreadID < out[j].ThreadID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func relayStateSortRank(state string) int {
	switch state {
	case sample.StateWorking:
		return 0
	case sample.StateNeedsInput:
		return 1
	default:
		return 2
	}
}

func parsePeerTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func (r *Relay) isOwnedByWorkspace(proc string, ownedPIDs map[int]bool) bool {
	if proc == "" || len(ownedPIDs) == 0 {
		return false
	}
	pidS, _, ok := strings.Cut(proc, ":")
	if !ok {
		return false
	}
	pid, err := strconv.Atoi(pidS)
	if err != nil || pid <= 1 {
		return false
	}
	return r.isPIDOwnedByWorkspace(pid, ownedPIDs)
}

func (r *Relay) isPIDOwnedByWorkspace(pid int, ownedPIDs map[int]bool) bool {
	if pid <= 1 || len(ownedPIDs) == 0 {
		return false
	}
	if ownedPIDs[pid] {
		return true
	}
	cur := pid
	for i := 0; i < walkDepth && cur > 1; i++ {
		if ownedPIDs[cur] {
			return true
		}
		comm, ppid, _, ok := procStat(r.cfg.ProcRoot, cur)
		if !ok || stopAt[comm] || ppid == cur {
			break
		}
		cur = ppid
	}
	return false
}

// lookupWorkspaceTokenLocked matches tok against registered per-thread tokens
// using constant-time comparison so no timing oracle exists on token bytes.
// Caller holds r.mu.
func (r *Relay) lookupWorkspaceTokenLocked(tok string) (WorkspacePeer, bool) {
	if tok == "" || len(r.wsTokens) == 0 {
		return WorkspacePeer{}, false
	}
	if tid, ok := r.wsTokens[tok]; ok {
		if p, exists := r.wsPeers[tid]; exists && subtle.ConstantTimeCompare([]byte(p.Token), []byte(tok)) == 1 {
			return p, true
		}
	}
	return WorkspacePeer{}, false
}

func (r *Relay) workspaceHTTPClient(timeout time.Duration, sock string, expectedPID int, verifyPeer bool) (*http.Client, func()) {
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: wsDialTimeout}
			conn, err := d.DialContext(ctx, "unix", sock)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errWorkspaceBridgeDial, err)
			}
			if verifyPeer && expectedPID > 1 {
				if err := verifyUnixPeerPID(conn, expectedPID); err != nil {
					_ = conn.Close()
					return nil, err
				}
			}
			return conn, nil
		},
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, tr.CloseIdleConnections
}

// classifyWorkspaceBridgeErr maps a transport error to a fixed, privacy-safe
// reason code for guestd logs (never carrying paths or tenant content).
func classifyWorkspaceBridgeErr(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, errWorkspaceSocketMismatch):
		return "peer_mismatch"
	case errors.Is(err, syscall.ENOENT):
		return "enoent"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "econnrefused"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	case errors.Is(err, errWorkspaceBridgeDial):
		return "dial_err"
	default:
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return "timeout"
		}
		return "other"
	}
}

// recoverWorkspaceBridge pokes GET /api/v1/health on WorkspaceActivateSocket to
// either socket-activate an idle-exited/restarting repose-workspace daemon or
// prompt a live daemon to repair an externally removed/replaced relay.sock,
// then waits briefly for a fresh SyncWorkspace snapshot.
func (r *Relay) recoverWorkspaceBridge(ctx context.Context, prevPID int, prevSyncAt time.Time) bool {
	actSock := strings.TrimSpace(r.cfg.WorkspaceActivateSocket)
	if actSock == "" {
		return false
	}

	r.wsWakeMu.Lock()
	defer r.wsWakeMu.Unlock()

	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	if r.wsCallbackSock != "" && (!r.wsSyncedAt.Equal(prevSyncAt) || (r.wsPID > 1 && r.wsPID != prevPID)) {
		r.mu.Unlock()
		return true
	}
	if !r.wsWakeLastFail.IsZero() && r.now().Sub(r.wsWakeLastFail) < 5*time.Second {
		r.mu.Unlock()
		return false
	}
	syncCh := r.wsSyncCh
	r.mu.Unlock()

	if _, err := os.Stat(actSock); err != nil {
		r.mu.Lock()
		r.wsWakeLastFail = r.now()
		r.mu.Unlock()
		return false
	}

	pokeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, cleanup := r.workspaceHTTPClient(2*time.Second, actSock, 0, false)
	defer cleanup()
	req, err := http.NewRequestWithContext(pokeCtx, http.MethodGet, "http://workspace"+wsHealthSync, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		r.mu.Lock()
		r.wsWakeLastFail = r.now()
		r.mu.Unlock()
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()

	waitTimer := time.NewTimer(2 * time.Second)
	defer waitTimer.Stop()
	select {
	case <-syncCh:
		r.mu.Lock()
		ready := r.wsCallbackSock != ""
		r.mu.Unlock()
		return ready
	case <-waitTimer.C:
		r.mu.Lock()
		ready := r.wsCallbackSock != "" && (!r.wsSyncedAt.Equal(prevSyncAt) || (r.wsPID > 1 && r.wsPID != prevPID))
		if !ready {
			r.wsWakeLastFail = r.now()
		}
		r.mu.Unlock()
		return ready
	case <-ctx.Done():
		return false
	}
}

// deliverWorkspace sends a structured delivery or wake request to repose-workspace.
// When the callback socket is missing or fails at the dial/peercred stage
// (guaranteeing zero bytes reached the server), it attempts one bounded recovery
// via WorkspaceActivateSocket before refusing.
func (r *Relay) deliverWorkspace(ctx context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error) {
	if r.cfg.WorkspaceDeliver != nil {
		return r.cfg.WorkspaceDeliver(ctx, req)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return WorkspaceDeliverResponse{}, fmt.Errorf("encode workspace delivery: %w", err)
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
			r.log.Warn("workspace relay delivery failed",
				"event", "relay_workspace_deliver_failed",
				"reason", "not_connected",
				"retried", attempt > 0,
			)
			return WorkspaceDeliverResponse{}, refuseHint(CodeNoReach, "open Workspace or check repose-workspace service",
				"workspace bridge is not connected on this machine")
		}

		reqCtx, cancel := context.WithTimeout(ctx, wsDeliverTimeout)
		client, cleanup := r.workspaceHTTPClient(wsDeliverTimeout, sock, expectedPID, verifyPeer)
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/deliver", bytes.NewReader(raw))
		if err != nil {
			cleanup()
			cancel()
			return WorkspaceDeliverResponse{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(httpReq)
		if err != nil {
			cleanup()
			cancel()
			// Only retry dial/peercred failures where DialContext returned an
			// error before any HTTP request bytes were written, so a Workspace
			// turn is never double-dispatched.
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
				return WorkspaceDeliverResponse{}, refuseHint(CodeNoReach, "workspace bridge socket changed; retry shortly",
					"workspace bridge socket belongs to an unexpected process")
			}
			r.log.Warn("workspace relay delivery failed",
				"event", "relay_workspace_deliver_failed",
				"reason", classifyWorkspaceBridgeErr(err),
				"ws_pid", expectedPID,
				"retried", attempt > 0,
			)
			return WorkspaceDeliverResponse{}, refuseHint(CodeNoReach, "workspace daemon may be restarting; retry shortly",
				"workspace bridge did not answer")
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		_ = resp.Body.Close()
		cleanup()
		cancel()

		var out WorkspaceDeliverResponse
		_ = json.Unmarshal(body, &out)
		if resp.StatusCode == http.StatusNotFound {
			return out, refuse(CodeNotFound, "workspace thread is no longer open")
		}
		if resp.StatusCode == http.StatusConflict {
			code := out.Code
			if code == "" {
				code = CodeBusy
			}
			msg := out.Reason
			if msg == "" {
				msg = "workspace thread could not take the message"
			}
			return out, refuse(code, "%s", msg)
		}
		if resp.StatusCode != http.StatusOK {
			return out, refuse(CodeNoReach, "workspace bridge returned HTTP %d", resp.StatusCode)
		}
		if out.State == "" {
			out.State = sample.SayDelivered
		}
		return out, nil
	}

	return WorkspaceDeliverResponse{}, refuseHint(CodeNoReach, "workspace daemon may be restarting; retry shortly",
		"workspace bridge did not answer")
}

// emitFeedEvent queues a real-time in-memory feed event for repose-workspace
// without ever blocking guestd's relay lock or delivery path.
func (r *Relay) emitFeedEvent(ev RelayFeedEvent) {
	if ev.Timestamp == "" {
		ev.Timestamp = r.now().UTC().Format(time.RFC3339)
	}
	if r.cfg.OnFeedEvent != nil {
		r.cfg.OnFeedEvent(ev)
	}
	if r.feedCh == nil {
		return
	}
	select {
	case r.feedCh <- ev:
	default:
		// Drop oldest queued feed event when consumer lags so guestd never stalls.
		select {
		case <-r.feedCh:
		default:
		}
		select {
		case r.feedCh <- ev:
		default:
		}
	}
}

func (r *Relay) runFeedLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-r.feedCh:
			r.pushFeedEvent(ctx, ev)
		}
	}
}

func (r *Relay) pushFeedEvent(ctx context.Context, ev RelayFeedEvent) {
	r.mu.Lock()
	sock := r.wsCallbackSock
	expectedPID := r.wsPID
	verifyPeer := r.wsPID > 1 && r.wsStart != ""
	r.mu.Unlock()
	if sock == "" {
		return
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, wsEventTimeout)
	defer cancel()
	client, cleanup := r.workspaceHTTPClient(wsEventTimeout, sock, expectedPID, verifyPeer)
	defer cleanup()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://workspace/internal/relay/event", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}
