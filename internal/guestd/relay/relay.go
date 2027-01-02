// Package relay is the agent relay (DECISIONS I-1786, I-2758,
// docs/proposals/2026-11-30-agent-relay.md): one agent on the machine
// sends another a message and hears back. Delivery is `repose say`'s own
// path (sample.Watcher.Say) with an agent as the sender; this package
// adds what say has not: the sender named from the caller's process
// tree, a mailbox per sender, subscriptions to the target's turn end, a
// waker that brings the mailbox to an idle sender, delegation depth,
// pair burst, hourly pair and machine rate limits, a machine switch,
// and msg_ids kept across a guestd restart.
//
// Text is tenant content. It is kept in memory only, never written to
// disk, and never logged; log lines carry ids, agents, codes, sizes and
// durations.
package relay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/obs"
)

// Limits (I-1786, I-2758). Variables so tests can shorten the clocks.
var (
	// PairPerHour bounds deliveries between two sessions in a rolling hour,
	// both ways counted together.
	PairPerHour = 30
	// PairBurst bounds deliveries between two sessions inside PairBurstWindow
	// to catch fast two-agent ping-pong loops early without blocking normal
	// multi-round exchanges (I-2758).
	PairBurst = 10
	// PairBurstWindow bounds the sliding window for PairBurst.
	PairBurstWindow = 5 * time.Minute
	// SenderPerMinute bounds one session's sends in a rolling minute.
	SenderPerMinute = 30
	// MachinePerHour bounds total relay deliveries across the whole machine
	// in a rolling hour so multi-agent rings cannot spin unchecked (I-2758).
	MachinePerHour = 120
	// MaxSpawnDepth bounds nested delegate_task ancestry (human thread = 0,
	// worker = 1, helper = 2, leaf = 3) so recursive spawns stop without
	// blocking a depth-0 lead from spawning many workers (I-2758).
	MaxSpawnDepth = 3
	// SpawnPerMinute bounds one session's delegate_task calls (I-2604, I-2645).
	SpawnPerMinute = 6
	// SpawnPerHour bounds total delegate_task calls per machine per hour (I-2604, I-2645).
	SpawnPerHour = 20
	// MaxSpawnActiveThreads is kept for wire compatibility; delegate_task enforces
	// machine-scaled working and agent-spawned open limits instead (I-2632).
	MaxSpawnActiveThreads = 32
	// MaxWorkingThreadsOverride and MaxSpawnedOpenThreadsOverride override the
	// machine-memory-scaled spawn caps in tests when > 0 (I-2632).
	MaxWorkingThreadsOverride     = 0
	MaxSpawnedOpenThreadsOverride = 0
	// ListActiveIdleWindow bounds how long an idle Workspace peer appears in
	// agents_list's default "active" scope (I-2632).
	ListActiveIdleWindow = 24 * time.Hour
	// ListActiveDefaultLimit caps default agents_list entries in "active" scope.
	ListActiveDefaultLimit = 16
	// ListAllDefaultLimit caps agents_list entries in "all"/"working"/"spawned"/query scopes.
	ListAllDefaultLimit = 50
	// ListMaxLimit is the hard ceiling on agents_list's limit argument.
	ListMaxLimit = MaxWorkspacePeers
	// BroadcastIdleWindow bounds how recently an idle Workspace peer must have
	// been active to receive an "@all" broadcast (I-2632).
	BroadcastIdleWindow = 15 * time.Minute
	// SpawnIDsKept bounds in-memory request_id replay records for delegate_task.
	SpawnIDsKept = 256
	// MailboxCap and EventTTL bound a sender's mailbox.
	MailboxCap = 64
	// TargetQueueCap bounds outbound messages queued per target while it is
	// busy or in tmux copy-mode (I-2090).
	TargetQueueCap = 16
	EventTTL       = 30 * time.Minute
	// WakeAfter is how long an event waits for an agent_wait before the
	// waker brings it to its sender; WakeRetry is how long an offered
	// wake waits for the sender's prompt before it is offered again.
	WakeAfter = 15 * time.Second
	WakeRetry = 10 * time.Minute
	// ArmTTL is how long a delivery waits for the prompt hook that
	// starts the target's turn on it.
	ArmTTL = 10 * time.Minute
	// MaxWait caps one agent_wait; the MCP server caps it lower per
	// client (each client's own tool timeout).
	MaxWait = 600 * time.Second
	// IDsKept is how many msg_ids are remembered across a restart.
	IDsKept = 1000
	// Tick is the waker's period.
	Tick = 5 * time.Second
)

// TextCap is a message's cap: say's, less room for say's prefix and the
// reply line the relay adds.
const TextCap = sample.SayTextCap - 256

// SpawnPromptCap caps the initial prompt passed to delegate_task (16 KiB, I-2604, I-2645).
const SpawnPromptCap = 16 << 10

// Refusal codes, beside sysdep's not_found and invalid_argument.
const (
	CodeOff              = "relay_off"
	CodeNoSender         = "no_sender"
	CodeTrigger          = "trigger_run"
	CodeSelf             = "self"
	CodeSpawnDepth       = "spawn_depth"
	CodePairLoop         = "pair_loop"
	CodeBroadcastLoop    = "broadcast_loop"
	CodePair             = "pair_budget"
	CodeRate             = "rate"
	CodeSpawnLimit       = "spawn_limit"
	CodeAccessEscalation = "access_mode_escalation"
	CodeForbidden        = "forbidden"
	CodeBusy             = "busy"
	CodeQueueFull        = "queue_full"
	CodeAtDialog         = sample.CodeAtDialog
	CodeNoReach          = "no_reach"
	CodeReplaced         = "replaced"
	CodeRestarted        = "relay_restarted"
	CodeUsedID           = "msg_id_used"
	CodeNotFound         = sysdep.CodeNotFound
	CodeInvalidArg       = sysdep.CodeInvalidArgument
)

// Event kinds in a mailbox.
const (
	KindMessage      = "message"
	KindTurnEnded    = "turn_ended"
	KindNeedsInput   = "needs_input"
	KindError        = "error"
	KindQuestion     = "question"
	KindNotDelivered = "not_delivered"
	KindTimeout      = "timeout"
)

// Refusal is an answer the caller reads: a code, one plain sentence, an
// optional self-correcting recovery hint (I-2090), and an optional retry
// delay in seconds for sliding-window rate limits (I-2758).
type Refusal struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	Hint        string `json:"hint,omitempty"`
	RetryAfterS int    `json:"retry_after_s,omitempty"`
}

func (r *Refusal) Error() string { return r.Message }

func refuse(code, format string, args ...any) error {
	return &Refusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

func refuseHint(code, hint, format string, args ...any) error {
	return &Refusal{Code: code, Message: fmt.Sprintf(format, args...), Hint: hint}
}

func refuseRetry(code string, retryAfterS int, hint, format string, args ...any) error {
	return &Refusal{Code: code, Message: fmt.Sprintf(format, args...), Hint: hint, RetryAfterS: retryAfterS}
}

// retryAfterSeconds returns how many whole seconds (rounded up, at least 1)
// remain until the oldest timestamp in a pruned sliding-window slice ages out.
func retryAfterSeconds(ts []time.Time, now time.Time, window time.Duration) int {
	if len(ts) == 0 {
		return 1
	}
	rem := window - now.Sub(ts[0])
	if rem <= 0 {
		return 1
	}
	return int((rem + time.Second - 1) / time.Second)
}

func formatWindow(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		m := int(d / time.Minute)
		if m == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", m)
	}
	return d.String()
}

// AsRefusal turns any error into the refusal the caller is shown.
func AsRefusal(err error) *Refusal {
	var r *Refusal
	if errors.As(err, &r) {
		return r
	}
	return &Refusal{Code: sysdep.CodeOf(err), Message: err.Error()}
}

// Source is what the relay reads of the machine: the agents (the
// watcher's windows and registry records), who waits on a window, and
// delivery (say).
type Source interface {
	RelayAgents() []sample.RelayAgent
	PendingSayFrom(window string) (string, bool)
	Say(ctx context.Context, r sample.SayRequest) (sample.SayOutcome, error)
}

// Config builds a Relay.
type Config struct {
	Source Source
	// ProcRoot is where callers' process trees are read (/proc).
	ProcRoot string
	// IDsFile keeps msg_ids and their answers (no text) across a guestd
	// restart; "" keeps them in memory only.
	IDsFile string
	// Enabled is the machine switch; nil is on.
	Enabled func() bool
	Now     func() time.Time
	// Emit records an agent_prompted event (the machine's delivery
	// event, I-1144) for a message the relay hands to an agent itself,
	// straight into its agent_wait or with a wake, as say emits one for
	// what it types: summary is the sender's name, never the text.
	Emit func(agent, window, agentID, summary string)
	// WorkspaceCgroupProcs is /sys/fs/cgroup/system.slice/repose-workspace.service/cgroup.procs
	// when running on a guest, used to verify repose-workspace on /relay/workspace/*.
	WorkspaceCgroupProcs string
	// AllowedWorkspaceSockDir restricts the callback socket path repose-workspace
	// may register (defaults to /run/repose/workspace).
	AllowedWorkspaceSockDir string
	// WorkspaceActivateSocket is repose-workspace's socket-activated HTTP Unix
	// socket (e.g. /run/repose/workspace/workspace.sock). When set and
	// repose-workspace has exited on idle timeout, the relay can poke
	// GET /api/v1/health to wake it before listing or delivering (DECISIONS I-2588).
	WorkspaceActivateSocket string
	// VerifyWorkspaceCaller overrides /proc+cgroup verification in tests.
	VerifyWorkspaceCaller func(pid int) bool
	// WorkspaceMainPID is the main process of repose-workspace.service, 0 when
	// none runs. Only that process registers threads (I-2736). Nil accepts any
	// process that passes the verification above.
	WorkspaceMainPID func(ctx context.Context) (int, error)
	// WorkspaceDeliver overrides Unix socket POST /internal/relay/deliver in tests.
	WorkspaceDeliver func(ctx context.Context, req WorkspaceDeliverRequest) (WorkspaceDeliverResponse, error)
	// WorkspaceSpawn overrides Unix socket POST /internal/relay/spawn in tests (I-2604).
	WorkspaceSpawn func(ctx context.Context, req WorkspaceSpawnRequest) (WorkspaceSpawnResponse, error)
	// WorkspaceModels overrides Unix socket GET /internal/relay/models in tests (I-2813).
	WorkspaceModels func(ctx context.Context) ([]AgentModelCatalog, error)
	// WorkspaceManageSubagent overrides Unix socket POST /internal/relay/subagent/manage in tests (I-3050).
	WorkspaceManageSubagent func(ctx context.Context, req WorkspaceManageSubagentRequest) (WorkspaceManageSubagentResponse, error)
	// OnFeedEvent receives live relay feed events in-process (tests/observers).
	OnFeedEvent func(ev RelayFeedEvent)
	Log         *slog.Logger
}

// Agent is one row of agents_list. Dir, Branch, Pane, Title, ThreadID,
// UpdatedAt and SpawnedBy are local-only context read in guestd memory and
// never logged or sent off-guest (I-2090, I-2340, I-2632, I-2645).
type Agent struct {
	ID             string `json:"id"`
	Agent          string `json:"agent"`
	Model          string `json:"model,omitempty"`
	Name           string `json:"name"`
	Title          string `json:"title,omitempty"`
	ThreadID       string `json:"thread_id,omitempty"`
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	IsSubagent     bool   `json:"is_subagent,omitempty"`
	Role           string `json:"role,omitempty"`
	Dir            string `json:"dir,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Pane           string `json:"pane,omitempty"`
	Terminal       string `json:"terminal"`
	State          string `json:"state"`
	Reach          string `json:"reach"`
	CanSend        bool   `json:"can_send"`
	Queued         int    `json:"queued,omitempty"`
	Unread         int    `json:"unread,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	SpawnedBy      string `json:"spawned_by,omitempty"`
	Self           bool   `json:"self,omitempty"`
}

// ListRequest filters agents_list output (I-2632, I-2813). An empty request uses
// scope="active" and returns self, live working/needs_input peers, peers
// spawned by self, peers with queued/unread mail, and recently active peers.
type ListRequest struct {
	Scope         string `json:"scope,omitempty"` // active (default) | working | spawned | all
	Query         string `json:"query,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	IncludeModels bool   `json:"include_models,omitempty"`
}

// ListResult is the structured agents_list response (I-2632, I-2813). Callers that
// only read .agents remain compatible.
type ListResult struct {
	Agents          []Agent             `json:"agents"`
	Total           int                 `json:"total"`
	Omitted         int                 `json:"omitted,omitempty"`
	Hint            string              `json:"hint,omitempty"`
	AvailableModels []AgentModelCatalog `json:"available_models,omitempty"`
}

// SendRequest is agent_send. To accepts a single peer target, "@all", or
// (via JSON unmarshaling) a string array decoded into Targets (I-2341).
type SendRequest struct {
	To      string   `json:"to"`
	Targets []string `json:"targets,omitempty"`
	Text    string   `json:"text"`
	MsgID   string   `json:"msg_id,omitempty"`
	ReplyTo string   `json:"reply_to,omitempty"`
}

// SendResult is agent_send's answer.
type SendResult struct {
	MsgID         string            `json:"msg_id"`
	To            string            `json:"to"`
	ToName        string            `json:"to_name,omitempty"`
	State         string            `json:"state"`
	TargetState   string            `json:"target_state,omitempty"`
	QueuePosition int               `json:"queue_position,omitempty"`
	Hint          string            `json:"hint,omitempty"`
	Broadcast     bool              `json:"broadcast,omitempty"`
	Recipients    []RecipientResult `json:"recipients,omitempty"`
}

// WaitRequest is agent_wait.
type WaitRequest struct {
	From     string `json:"from,omitempty"`
	TimeoutS int    `json:"timeout_s,omitempty"`
	Block    *bool  `json:"block,omitempty"`
}

// PeerStatus summarises one peer the caller is waiting on when agent_wait
// returns timeout (I-2090).
type PeerStatus struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Queued int    `json:"queued,omitempty"`
}

// Event is one thing a sender hears.
type Event struct {
	Kind        string       `json:"kind"`
	From        string       `json:"from"`
	FromName    string       `json:"from_name"`
	MsgID       string       `json:"msg_id,omitempty"`
	ReplyTo     string       `json:"reply_to,omitempty"`
	BroadcastID string       `json:"broadcast_id,omitempty"`
	IsBroadcast bool         `json:"is_broadcast,omitempty"`
	Text        string       `json:"text,omitempty"`
	Summary     string       `json:"summary,omitempty"`
	Message     string       `json:"message,omitempty"`
	WaitingOn   []PeerStatus `json:"waiting_on,omitempty"`
	Hint        string       `json:"hint,omitempty"`

	at            time.Time
	fromBroadcast bool
	fromAgent     string
	fromThreadID  string
	fromBranch    string
	fromShort     string
	// wake is the say id of the wake that is bringing this event to its
	// sender; offered is when that wake went in. An agent_wait takes
	// neither, so no event is handed over twice.
	wake    string
	offered time.Time
}

// arm is a delivery waiting for the prompt hook that starts the
// target's turn on it. It is set when the message goes in (say's
// SayTyped), not when it is queued.
type arm struct {
	sub, msgID    string
	fromBroadcast bool
	at            time.Time
	// sayID is the say that is typing it, so a drop takes it back.
	sayID string
}

// sub is a sender waiting for a target's turn to end.
type sub struct {
	key, msgID string
}

// queuedSend is one outbound relay message waiting in a target's FIFO queue
// while the target works, has a pending say, or is in tmux copy-mode (I-2090).
// Kept in memory, and between two guestds on the tmpfs (save.go); never on the
// disk, never logged.
type queuedSend struct {
	from, to     string // keys
	fromID       string
	fromName     string
	fromShort    string
	fromAgent    string
	fromThreadID string
	fromBranch   string
	toID         string
	toName       string
	msgID        string
	replyTo      string
	broadcastID  string
	isBroadcast  bool
	toAll        bool
	recipients   []string
	text         string
	idKey        string
	at           time.Time
}

// pend is a send say holds: typed later at its target's turn end, or
// dropped.
type pend struct {
	from, to     string // keys
	fromID       string
	fromName     string
	fromShort    string
	fromAgent    string
	fromThreadID string
	fromBranch   string
	toID         string
	msgID        string
	replyTo      string
	broadcastID  string
	isBroadcast  bool
	text         string
	idKey        string
	targetName   string
	at           time.Time
}

// idRecord is what a msg_id is answered with on a resend.
type idRecord struct {
	Key        string            `json:"key"` // sender key + msg_id
	ID         string            `json:"id"`
	To         string            `json:"to,omitempty"`
	State      string            `json:"state,omitempty"`
	Code       string            `json:"code,omitempty"`
	Message    string            `json:"message,omitempty"`
	Recipients []RecipientResult `json:"recipients,omitempty"`
}

type waiter struct {
	from string
	ch   chan Event
	done chan struct{}
}

// peerName keeps a session's last display label, wire id, window name, and
// last-seen time by session key so events from a recently exited peer still
// name it while letting reapLocked bound the map over long uptimes (ENG-319).
type peerName struct {
	label  string
	id     string
	window string
	seen   time.Time
}

// Relay is the machine's relay. One lock covers every check and every
// counter it moves.
type Relay struct {
	cfg Config
	log *slog.Logger
	now func() time.Time

	mu            sync.Mutex
	spawnDepth    map[string]int
	fromBroadcast map[string]bool
	arms          map[string][]arm
	subs          map[string][]sub
	mail          map[string][]*Event
	outbox        map[string][]*queuedSend
	waiters       map[string]*waiter
	sends         map[string][]time.Time
	pairs         map[string][]time.Time
	pairBurst     map[string][]time.Time
	machineSends  []time.Time
	broadcasts    []time.Time
	spawnSender   map[string][]time.Time
	spawnGlobal   []time.Time
	spawnIDs      map[string]spawnRecord
	spawnIDOrder  []string
	spawnInFlight map[string]bool
	pends         map[string]pend // by say id
	wakes         map[string]string
	ids           map[string]idRecord
	idOrder       []string
	// names: a session's last name and id by key, kept so an event from an
	// agent that has since gone still names it.
	names map[string]peerName
	// questions are the question ids already taken (ObserveQuestion).
	questions map[string]bool
	// Workspace bridge state (DECISIONS I-2340, I-2588).
	wsPeers        map[string]WorkspacePeer
	wsTokens       map[string]string
	wsDaemonPIDs   map[int]string
	wsCallbackSock string
	wsPID          int
	wsStart        string
	wsPeersDigest  string
	wsSyncedAt     time.Time
	wsTriggerDone  func(WorkspaceTriggerDoneRequest)
	wsHadPeers     bool
	wsMain         string // "pid:starttime" systemd named as the unit's main process
	wsOther        string // the last one that was not
	wsOtherAt      time.Time
	wsSyncCh       chan struct{}
	wsWakeLastFail time.Time
	wsWakeMu       sync.Mutex

	drainCh chan struct{}
	wakeCh  chan struct{}
	feedCh  chan RelayFeedEvent
}

// New builds a relay and reads the msg_ids an earlier guestd kept.
func New(cfg Config) *Relay {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = obs.Nop(obs.ComponentGuestd)
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	r := &Relay{cfg: cfg, log: cfg.Log, now: cfg.Now,
		spawnDepth: map[string]int{}, fromBroadcast: map[string]bool{}, arms: map[string][]arm{}, subs: map[string][]sub{},
		mail: map[string][]*Event{}, outbox: map[string][]*queuedSend{}, waiters: map[string]*waiter{},
		sends: map[string][]time.Time{}, pairs: map[string][]time.Time{}, pairBurst: map[string][]time.Time{},
		spawnSender: map[string][]time.Time{}, spawnIDs: map[string]spawnRecord{}, spawnInFlight: map[string]bool{},
		pends: map[string]pend{},
		wakes: map[string]string{}, ids: map[string]idRecord{}, names: map[string]peerName{},
		wsPeers: map[string]WorkspacePeer{}, wsTokens: map[string]string{}, wsDaemonPIDs: map[int]string{},
		wsSyncCh: make(chan struct{}),
		drainCh:  make(chan struct{}, 1), wakeCh: make(chan struct{}, 1), feedCh: make(chan RelayFeedEvent, feedQueueCap)}
	r.loadIDs()
	r.loadSaved()
	return r
}

func (r *Relay) enabled() bool { return r.cfg.Enabled == nil || r.cfg.Enabled() }

func errOff() error {
	return refuse(CodeOff, "the agent relay is off for this machine")
}

// key is how the relay keeps a session: a Workspace thread by its thread id
// (I-2340); a tmux window by its immutable tmux window id ("@12", ENG-319) so
// `tmux rename-window` never resets hop, rate, or pair budgets or strands
// mailboxes and subscriptions; herdr panes and legacy fixtures without WindowID
// by window name; and an agent with no terminal by its process.
func key(a sample.RelayAgent) string {
	if a.ThreadID != "" {
		return "ws:" + a.ThreadID
	}
	if a.WindowID != "" {
		return "wid:" + a.WindowID
	}
	if a.Window != "" {
		return "w:" + a.Window
	}
	return a.Proc
}

// name is the label a session is shown by: its explicit Workspace peer name,
// else its window, else its agent.
func name(a sample.RelayAgent) string {
	if a.Name != "" {
		return a.Name
	}
	if a.Window != "" {
		return a.Window
	}
	return a.Agent
}

func short(id string) string {
	if len(id) > 9 {
		return id[:9]
	}
	return id
}

// label names a session in a message's prefix and in refusals:
// "codex w2 (a1b2c3d4e)".
func label(a sample.RelayAgent) string {
	n := name(a)
	if n == a.Agent {
		return fmt.Sprintf("%s (%s)", a.Agent, short(a.ID))
	}
	return fmt.Sprintf("%s %s (%s)", a.Agent, n, short(a.ID))
}

// canSend reports whether a session can call agent_send itself: a
// trigger run may not, a Workspace thread has per-thread capability tokens
// (I-2340), and a tmux codex or opencode whose MCP servers run in a process
// shared with another window cannot be named as a sender.
func canSend(a sample.RelayAgent, all []sample.RelayAgent) bool {
	return canSendWithDaemons(a, all, nil)
}

func canSendWithDaemons(a sample.RelayAgent, all []sample.RelayAgent, wsDaemonAgents map[string]bool) bool {
	if a.Trigger {
		return false
	}
	if a.ThreadID != "" {
		// Codex app-server shares one global MCP config across concurrent
		// Workspace threads without per-thread MCP env overrides; when two or
		// more Codex Workspace threads share that daemon without per-turn PIDs,
		// sender identity is ambiguous so can_send is false (I-2340).
		if a.Agent == "codex" && len(a.PIDs) == 0 && wsDaemonAgents["codex"] {
			n := 0
			for _, b := range all {
				if b.ThreadID != "" && b.Agent == "codex" {
					n++
				}
			}
			if n > 1 {
				return false
			}
		}
		return true
	}
	if shared[a.Agent] {
		n := 0
		for _, b := range all {
			if b.Agent == a.Agent && b.Window != "" {
				n++
			}
		}
		return n <= 1
	}
	return true
}

// shared are the agents whose MCP servers can run in one process for
// several sessions: Codex's app-server daemon (I-547), opencode's
// background service (I-1562).
var shared = map[string]bool{"codex": true, "opencode": true}

// List is agents_list for the caller at pid (all peers, unfiltered for Go callers).
func (r *Relay) List(pid int) ([]Agent, error) {
	return r.ListAs(Caller{PID: pid})
}

// ListAs is agents_list for caller (PID + optional Workspace token, I-2340).
func (r *Relay) ListAs(caller Caller) ([]Agent, error) {
	res, err := r.ListFiltered(caller, ListRequest{Scope: "all", Limit: ListMaxLimit})
	if err != nil {
		return nil, err
	}
	return res.Agents, nil
}

// ListFiltered returns a prioritized, filtered view of peers for agents_list
// without ever dropping direct addressing or capability auth (I-2632).
func (r *Relay) ListFiltered(caller Caller, req ListRequest) (ListResult, error) {
	if !r.enabled() {
		return ListResult{}, errOff()
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	query := strings.ToLower(strings.TrimSpace(req.Query))
	if scope == "" {
		if query != "" {
			scope = "all"
		} else {
			scope = "active"
		}
	}
	switch scope {
	case "active", "working", "spawned", "all":
	default:
		return ListResult{}, refuse(CodeInvalidArg, "unknown scope %q; use active, working, spawned, or all", req.Scope)
	}
	limit := req.Limit
	if limit <= 0 {
		if scope == "active" && query == "" {
			limit = ListActiveDefaultLimit
		} else {
			limit = ListAllDefaultLimit
		}
	}
	if limit > ListMaxLimit {
		limit = ListMaxLimit
	}

	r.ensureWorkspaceAwake(context.Background(), false)
	self, all, _ := r.callerAgent(context.Background(), caller)
	now := r.now()

	r.mu.Lock()
	queuedByKey := make(map[string]int, len(all))
	for _, a := range all {
		k := key(a)
		r.expireOutboxLocked(k, now)
		queuedByKey[k] = len(r.outbox[k])
	}
	for _, p := range r.pends {
		queuedByKey[p.to]++
	}
	selfUnread := 0
	if self != nil {
		sk := key(*self)
		r.expireLocked(sk, now)
		for _, e := range r.mail[sk] {
			if e.wake == "" && e.offered.IsZero() {
				selfUnread++
			}
		}
		selfUnread += len(r.outbox[sk])
	}
	wsDaemonAgents := make(map[string]bool, len(r.wsDaemonPIDs))
	for _, ag := range r.wsDaemonPIDs {
		wsDaemonAgents[ag] = true
	}
	r.mu.Unlock()

	names := map[string]int{}
	built := make([]Agent, 0, len(all))
	for _, a := range all {
		n := name(a)
		names[n]++
		if names[n] > 1 {
			n = fmt.Sprintf("%s-%d", n, names[n])
		}
		isSelf := self != nil && a.ID == self.ID
		unread := 0
		if isSelf {
			unread = selfUnread
		}
		built = append(built, Agent{
			ID: a.ID, Agent: a.Agent, Model: a.Model, Name: n, Title: a.Title, ThreadID: a.ThreadID,
			ParentThreadID: a.ParentThreadID, IsSubagent: a.IsSubagent, Role: a.SubagentRole,
			Dir: a.Dir, Branch: a.Branch, Pane: a.Pane,
			Terminal: a.Terminal, State: a.State, Reach: a.Reach, CanSend: canSendWithDaemons(a, all, wsDaemonAgents),
			Queued: queuedByKey[key(a)], Unread: unread, UpdatedAt: a.UpdatedAt, SpawnedBy: a.SpawnedBy, Self: isSelf,
		})
	}

	selfID := ""
	selfThreadID := ""
	if self != nil {
		selfID = self.ID
		selfThreadID = self.ThreadID
	}
	isSpawnedBySelf := func(ag Agent) bool {
		if ag.SpawnedBy == "" {
			return false
		}
		return (selfID != "" && ag.SpawnedBy == selfID) || (selfThreadID != "" && ag.SpawnedBy == selfThreadID)
	}

	// Order self first, then live/mail priority, then caller-spawned threads,
	// preserving allAgents' recency order within each bucket (no tmux priority).
	sort.SliceStable(built, func(i, j int) bool {
		pi := listRelevanceRank(built[i], isSpawnedBySelf(built[i]))
		pj := listRelevanceRank(built[j], isSpawnedBySelf(built[j]))
		return pi < pj
	})

	matched := make([]Agent, 0, len(built))
	for _, ag := range built {
		if query != "" && !agentMatchesQuery(ag, query) {
			continue
		}
		switch scope {
		case "working":
			if !ag.Self && ag.State != sample.StateWorking && ag.State != sample.StateNeedsInput {
				continue
			}
		case "spawned":
			if !ag.Self && !isSpawnedBySelf(ag) {
				continue
			}
		case "active":
			if !ag.Self && !isSpawnedBySelf(ag) &&
				ag.State != sample.StateWorking && ag.State != sample.StateNeedsInput &&
				ag.Queued == 0 && ag.Unread == 0 {
				if ts, ok := parsePeerTime(ag.UpdatedAt); ok && now.Sub(ts) > ListActiveIdleWindow {
					continue
				}
			}
		}
		matched = append(matched, ag)
	}

	out := matched
	if len(out) > limit {
		out = out[:limit]
	}
	total := len(built)
	omitted := total - len(out)
	if omitted < 0 {
		omitted = 0
	}
	hint := ""
	if omitted > 0 && query == "" && scope == "active" {
		hint = fmt.Sprintf("%d older idle threads hidden; pass scope=\"all\" or query=\"...\" to search them, or address any thread directly with agent_send", omitted)
	}
	res := ListResult{
		Agents:  out,
		Total:   total,
		Omitted: omitted,
		Hint:    hint,
	}
	if req.IncludeModels {
		mCtx, cancel := context.WithTimeout(context.Background(), wsModelsTimeout)
		models, merr := r.fetchWorkspaceModels(mCtx)
		cancel()
		if merr == nil && len(models) > 0 {
			res.AvailableModels = models
		} else if merr != nil && res.Hint == "" {
			res.Hint = "model catalog is temporarily unavailable (" + merr.Error() + ")"
		}
	}
	return res, nil
}

func listRelevanceRank(ag Agent, spawnedBySelf bool) int {
	switch {
	case ag.Self:
		return 0
	case ag.State == sample.StateWorking:
		return 1
	case ag.State == sample.StateNeedsInput:
		return 2
	case ag.Queued > 0 || ag.Unread > 0:
		return 3
	case spawnedBySelf:
		return 4
	default:
		return 5
	}
}

func agentMatchesQuery(ag Agent, q string) bool {
	return strings.Contains(strings.ToLower(ag.Name), q) ||
		strings.Contains(strings.ToLower(ag.Title), q) ||
		strings.Contains(strings.ToLower(ag.Branch), q) ||
		strings.Contains(strings.ToLower(ag.Dir), q) ||
		strings.Contains(strings.ToLower(ag.Agent), q) ||
		strings.Contains(strings.ToLower(ag.ThreadID), q) ||
		strings.Contains(strings.ToLower(ag.ID), q)
}

// MachineSpawnCaps returns machine-scaled (maxWorking, maxSpawnedOpen) thread
// limits for delegate_task based on total VM memory (I-2632).
// Sizes match billing.ClassMemoryGB: tiny 2 GB, small 4 GB, large 8 GB, xl 16 GB,
// owned servers 32 GB+.
func MachineSpawnCaps(memTotalBytes int64) (maxWorking, maxSpawnedOpen int) {
	const giB = int64(1 << 30)
	if memTotalBytes <= 0 {
		return 16, 32
	}
	switch {
	case memTotalBytes <= 3*giB:
		return 4, 16
	case memTotalBytes <= 6*giB:
		return 8, 16
	case memTotalBytes <= 12*giB:
		return 16, 32
	case memTotalBytes <= 24*giB:
		return 24, 48
	default:
		return 32, 64
	}
}

// ReadMemTotalBytes parses MemTotal from a procfs meminfo file (defaults to /proc/meminfo).
func ReadMemTotalBytes(procRoot string) int64 {
	if strings.TrimSpace(procRoot) == "" {
		procRoot = "/proc"
	}
	raw, err := os.ReadFile(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb <= 0 {
			return 0
		}
		return kb << 10
	}
	return 0
}

func (r *Relay) spawnCaps() (maxWorking, maxSpawnedOpen int) {
	maxWorking, maxSpawnedOpen = MachineSpawnCaps(ReadMemTotalBytes(r.cfg.ProcRoot))
	if MaxWorkingThreadsOverride > 0 {
		maxWorking = MaxWorkingThreadsOverride
	}
	if MaxSpawnedOpenThreadsOverride > 0 {
		maxSpawnedOpen = MaxSpawnedOpenThreadsOverride
	}
	return maxWorking, maxSpawnedOpen
}

// peersSummary formats up to 8 agents as a concise inline list for
// self-correcting refusal hints (I-2090).
func peersSummary(all []sample.RelayAgent) string {
	if len(all) == 0 {
		return "none running"
	}
	lim := min(len(all), 8)
	parts := make([]string, 0, lim)
	for _, a := range all[:lim] {
		s := fmt.Sprintf("%s (%s, %s", name(a), short(a.ID), a.State)
		if a.Branch != "" {
			s += ", " + a.Branch
		} else if a.Dir != "" {
			s += ", " + a.Dir
		}
		s += ")"
		parts = append(parts, s)
	}
	if len(all) > lim {
		parts = append(parts, fmt.Sprintf("+%d more", len(all)-lim))
	}
	return strings.Join(parts, "; ")
}

// target finds to among the agents: exact id, exact thread_id, exact pane id,
// exact name/window, unique dir, unique branch, short id (6+ chars), or unique
// agent type (I-2090, I-2340).
func target(to string, all []sample.RelayAgent) (sample.RelayAgent, error) {
	to = strings.TrimSpace(to)
	if to == "" {
		return sample.RelayAgent{}, refuseHint(CodeInvalidArg, "available agents: "+peersSummary(all), "no agent named; pass an id, name, pane, dir or branch from agents_list")
	}
	for _, a := range all {
		if a.ID == to {
			return a, nil
		}
	}
	for _, a := range all {
		if a.ThreadID != "" && a.ThreadID == to {
			return a, nil
		}
	}
	for _, a := range all {
		if a.Pane != "" && a.Pane == to {
			return a, nil
		}
	}
	matchers := []func(sample.RelayAgent) bool{
		func(a sample.RelayAgent) bool { return a.Name != "" && a.Name == to },
		func(a sample.RelayAgent) bool {
			return a.Window == to || (a.Window == "" && a.Name == "" && a.Agent == to)
		},
		func(a sample.RelayAgent) bool { return a.Dir != "" && a.Dir == to },
		func(a sample.RelayAgent) bool { return a.Branch != "" && a.Branch == to },
		func(a sample.RelayAgent) bool { return len(to) >= 6 && strings.HasPrefix(a.ID, to) },
		func(a sample.RelayAgent) bool { return a.Agent == to },
	}
	for _, match := range matchers {
		var hit []sample.RelayAgent
		for _, a := range all {
			if match(a) {
				hit = append(hit, a)
			}
		}
		if len(hit) == 1 {
			return hit[0], nil
		}
		if len(hit) > 1 {
			return sample.RelayAgent{}, refuseHint(CodeInvalidArg, "matching agents: "+peersSummary(hit),
				"%d agents match %s; send to one by its id or pane", len(hit), to)
		}
	}
	return sample.RelayAgent{}, refuseHint(CodeNotFound, "available agents: "+peersSummary(all),
		"no agent %s on this machine", to)
}

func validReplyTo(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return false
		}
	}
	return true
}

func formatDeliveredText(text, replyTo, msgID, fromID, fromName string, targetCanSend bool) string {
	body := text
	if replyTo != "" {
		body = "[reply_to " + replyTo + "] " + body
	}
	if !targetCanSend {
		return body + "\n\n(" + fromName + " hears when this turn ends)"
	}
	return body + "\n\n(reply with agent_send to " + fromID + " reply_to=" + msgID + ")"
}

func sendQueueHint(to sample.RelayAgent, pos int) string {
	if to.InMode {
		return fmt.Sprintf("%s is in tmux scrollback (copy-mode); queued at position %d and delivered when scrollback closes", name(to), pos)
	}
	return fmt.Sprintf("%s is %s; queued at position %d and delivered when its current turn ends (or immediately if it calls agent_wait)", name(to), to.State, pos)
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// prune drops times older than d.
func prune(ts []time.Time, now time.Time, d time.Duration) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= d {
		i++
	}
	return ts[i:]
}

func pairKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}

// recordDeliveryLocked charges an accepted delivery against per-sender,
// per-pair (hourly and burst), and machine-wide sliding budgets. Caller holds r.mu.
func (r *Relay) recordDeliveryLocked(fk, pk string, now time.Time) {
	r.sends[fk] = append(r.sends[fk], now)
	r.pairs[pk] = append(r.pairs[pk], now)
	r.pairBurst[pk] = append(r.pairBurst[pk], now)
	r.machineSends = append(r.machineSends, now)
}

// clearPairBurstForLocked resets fast ping-pong burst windows involving k when
// a human starts a prompt on k (I-2758). Caller holds r.mu.
func (r *Relay) clearPairBurstForLocked(k string) {
	prefix := k + "|"
	suffix := "|" + k
	for pk := range r.pairBurst {
		if strings.HasPrefix(pk, prefix) || strings.HasSuffix(pk, suffix) {
			delete(r.pairBurst, pk)
		}
	}
}

// Send is agent_send from the caller at pid.
func (r *Relay) Send(ctx context.Context, pid int, req SendRequest) (SendResult, error) {
	return r.SendAs(ctx, Caller{PID: pid}, req)
}

// SendAs is agent_send from caller (PID + optional Workspace token, I-2340).
func (r *Relay) SendAs(ctx context.Context, caller Caller, req SendRequest) (SendResult, error) {
	start := r.now()
	res, err := r.send(ctx, caller, req)
	outcome := res.State
	if err != nil {
		outcome = AsRefusal(err).Code
	}
	r.log.Info("relay send", "event", "relay_send", "to_id", res.To, "outcome", outcome,
		"bytes", len(req.Text), "duration_ms", r.now().Sub(start).Milliseconds())
	return res, err
}

// awaits reports whether the session k is waiting to hear from the
// session from: it sent to from and that send's turn has not ended.
// The caller holds the lock.
func (r *Relay) awaitsLocked(k, from string) bool {
	for _, s := range r.subs[from] {
		if s.key == k {
			return true
		}
	}
	for _, a := range r.arms[from] {
		if a.sub == k {
			return true
		}
	}
	for _, p := range r.pends {
		if p.from == k && p.to == from {
			return true
		}
	}
	for _, q := range r.outbox[from] {
		if q.from == k {
			return true
		}
	}
	return false
}

func (r *Relay) send(ctx context.Context, caller Caller, req SendRequest) (SendResult, error) {
	if !r.enabled() {
		return SendResult{}, errOff()
	}
	if strings.TrimSpace(req.Text) == "" {
		return SendResult{}, refuse(CodeInvalidArg, "a message with nothing in it")
	}
	if len(req.Text) > TextCap {
		return SendResult{}, refuseHint(CodeInvalidArg, "write longer handoffs to a file in the checkout and send its path",
			"a message of %d bytes; at most %d", len(req.Text), TextCap)
	}
	req.ReplyTo = strings.TrimSpace(req.ReplyTo)
	if !validReplyTo(req.ReplyTo) {
		return SendResult{}, refuse(CodeInvalidArg, "invalid reply_to; use the msg_id from an incoming message")
	}
	r.ensureWorkspaceAwake(ctx, false)
	fromp, all, err := r.callerAgent(ctx, caller)
	if err != nil {
		return SendResult{MsgID: req.MsgID}, err
	}
	from := *fromp
	if from.Trigger {
		return SendResult{MsgID: req.MsgID}, refuse(CodeTrigger, "a trigger run cannot message other agents")
	}
	if isBroadcastRequest(req) {
		if r.ensureWorkspaceAwake(ctx, true) {
			all = r.allAgents()
		}
		return r.sendBroadcast(ctx, from, req, all)
	}
	if req.To == "" && len(req.Targets) == 1 {
		req.To = req.Targets[0]
	}
	to, err := target(req.To, all)
	if err != nil {
		if AsRefusal(err).Code == CodeNotFound && r.ensureWorkspaceAwake(ctx, true) {
			all = r.allAgents()
			to, err = target(req.To, all)
		}
	}
	if err != nil {
		return SendResult{MsgID: req.MsgID}, err
	}
	fk, tk := key(from), key(to)
	if req.MsgID == "" {
		req.MsgID = newID()
	}
	res := SendResult{MsgID: req.MsgID, To: to.ID, ToName: name(to), TargetState: to.State}
	// A msg_id is the sender's own: another agent's id never answers
	// for this one, and a resend must name the same agent.
	idKey := fk + "\x00" + req.MsgID
	sender := label(from)
	now := r.now()

	emitMessage := func(status string, queuePos int) {
		r.emitFeedEvent(RelayFeedEvent{
			Type:          "relay.message",
			ID:            req.MsgID,
			From:          from.ID,
			FromName:      name(from),
			FromAgent:     from.Agent,
			FromThreadID:  from.ThreadID,
			FromBranch:    from.Branch,
			To:            to.ID,
			ToName:        name(to),
			ToAgent:       to.Agent,
			ToThreadID:    to.ThreadID,
			ToBranch:      to.Branch,
			Body:          req.Text,
			ReplyTo:       req.ReplyTo,
			Status:        status,
			QueuePosition: queuePos,
			Timestamp:     now.UTC().Format(time.RFC3339),
		})
		if req.ReplyTo != "" {
			r.emitFeedEvent(RelayFeedEvent{
				Type:        "relay.delivery",
				ID:          req.ReplyTo,
				RecipientID: from.ID,
				Status:      "replied",
				Timestamp:   now.UTC().Format(time.RFC3339),
			})
		}
	}

	r.mu.Lock()
	if rec, seen := r.ids[idKey]; seen {
		r.mu.Unlock()
		if rec.To != to.ID {
			return res, refuse(CodeUsedID, "this agent already used msg_id %s for another agent", req.MsgID)
		}
		if rec.Code != "" {
			return res, &Refusal{Code: rec.Code, Message: rec.Message}
		}
		res.State = rec.State
		return res, nil
	}
	if to.ID == from.ID {
		r.mu.Unlock()
		return res, refuse(CodeSelf, "that is this agent's own id")
	}
	r.names[fk] = peerName{label: sender, id: from.ID, window: name(from), seen: now}
	r.names[tk] = peerName{label: label(to), id: to.ID, window: name(to), seen: now}
	r.sends[fk] = prune(r.sends[fk], now, time.Minute)
	pk := pairKey(fk, tk)
	r.pairs[pk] = prune(r.pairs[pk], now, time.Hour)
	r.pairBurst[pk] = prune(r.pairBurst[pk], now, PairBurstWindow)
	r.machineSends = prune(r.machineSends, now, time.Hour)
	switch {
	case len(r.pairBurst[pk]) >= PairBurst:
		wait := retryAfterSeconds(r.pairBurst[pk], now, PairBurstWindow)
		r.mu.Unlock()
		return res, refuseRetry(CodePairLoop, wait,
			fmt.Sprintf("wait %ds or let the user send a prompt to either agent to continue", wait),
			"%s and %s exchanged %d messages in %s", name(from), name(to), PairBurst, formatWindow(PairBurstWindow))
	case len(r.pairs[pk]) >= PairPerHour:
		wait := retryAfterSeconds(r.pairs[pk], now, time.Hour)
		r.mu.Unlock()
		return res, refuseRetry(CodePair, wait,
			fmt.Sprintf("wait %ds before messaging %s again", wait, name(to)),
			"%s and %s have sent each other %d messages this hour", name(from), name(to), PairPerHour)
	case len(r.sends[fk]) >= SenderPerMinute:
		wait := retryAfterSeconds(r.sends[fk], now, time.Minute)
		r.mu.Unlock()
		return res, refuseRetry(CodeRate, wait,
			fmt.Sprintf("wait %ds before sending more messages", wait),
			"this agent sent %d messages in the last minute; wait a minute", SenderPerMinute)
	case len(r.machineSends) >= MachinePerHour:
		wait := retryAfterSeconds(r.machineSends, now, time.Hour)
		r.mu.Unlock()
		return res, refuseRetry(CodeRate, wait,
			fmt.Sprintf("wait %ds for the hourly machine relay budget to reopen", wait),
			"agents on this machine sent %d relay messages this hour", MachinePerHour)
	}
	ev := &Event{
		Kind: KindMessage, From: from.ID, FromName: sender, MsgID: req.MsgID, ReplyTo: req.ReplyTo,
		Text: req.Text, at: now,
		fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch, fromShort: name(from),
	}

	// The target is inside agent_wait: the message is its answer, with no
	// turn and nothing typed.
	if w := r.waiters[tk]; w != nil && (w.from == "" || w.from == from.ID) {
		r.recordDeliveryLocked(fk, pk, now)
		r.postLocked(tk, ev)
		res.State = sample.SayDelivered
		r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
		r.mu.Unlock()
		r.emit(to, sender)
		emitMessage("delivered", 0)
		return res, nil
	}
	if to.Reach == sample.ReachNone {
		err := refuseHint(CodeNoReach, "start an agent in tmux or open a Workspace thread",
			"%s has no terminal repose can type into and no inbox", label(to))
		r.rememberLocked(idKey, req.MsgID, to.ID, "", err)
		r.mu.Unlock()
		return res, err
	}
	// Check whether another message already waits on this window.
	hasPending := false
	pendingOther := false
	if to.Window != "" {
		who, waiting := r.cfg.Source.PendingSayFrom(to.Window)
		hasPending = waiting
		pendingOther = waiting && who != sender
	}
	// An answer to an agent that is waiting to hear from this one, while
	// it works, is in copy-mode, or has a message waiting: it goes to its
	// mailbox, and agent_wait or the next wake brings it (cr-relay pass 3 P2-3).
	if r.awaitsLocked(tk, fk) && (pendingOther || to.State == sample.StateWorking || to.InMode) {
		r.recordDeliveryLocked(fk, pk, now)
		r.postLocked(tk, ev)
		res.State = sample.SayWaiting
		res.Hint = fmt.Sprintf("%s is %s; reply placed in its mailbox for agent_wait or wake", name(to), to.State)
		r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
		r.mu.Unlock()
		emitMessage("queued", 0)
		return res, nil
	}

	// Workspace peer delivery & per-target FIFO queueing (DECISIONS I-2340).
	if to.Reach == sample.ReachWorkspace {
		r.expireOutboxLocked(tk, now)
		if to.State == sample.StateWorking || len(r.outbox[tk]) > 0 {
			if len(r.outbox[tk]) >= TargetQueueCap {
				r.mu.Unlock()
				return res, refuseHint(CodeQueueFull, "wait for "+name(to)+" to finish its queued turns before sending more",
					"%s already has %d queued messages", name(to), TargetQueueCap)
			}
			r.recordDeliveryLocked(fk, pk, now)
			r.outbox[tk] = append(r.outbox[tk], &queuedSend{
				from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
				fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
				toID: to.ID, toName: name(to), msgID: req.MsgID, replyTo: req.ReplyTo,
				text: req.Text, idKey: idKey, at: now,
			})
			pos := len(r.outbox[tk])
			res.State = sample.SayWaiting
			res.QueuePosition = pos
			res.Hint = sendQueueHint(to, pos)
			r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
			r.mu.Unlock()
			emitMessage("queued", pos)
			return res, nil
		}
		r.recordDeliveryLocked(fk, pk, now)
		r.mu.Unlock()

		sayID := "relay-ws-" + newID()
		wsRes, err := r.deliverWorkspace(ctx, WorkspaceDeliverRequest{
			SayID:         sayID,
			ThreadID:      to.ThreadID,
			MsgID:         req.MsgID,
			ReplyTo:       req.ReplyTo,
			FromID:        from.ID,
			FromName:      name(from),
			FromLabel:     sender,
			FromAgent:     from.Agent,
			FromThreadID:  from.ThreadID,
			FromBranch:    from.Branch,
			FromCanSend:   canSend(from, all),
			TargetCanSend: true,
			Text:          req.Text,
			Timestamp:     now.UTC().Format(time.RFC3339),
		})
		r.mu.Lock()
		if err != nil {
			code := AsRefusal(err).Code
			if code == CodeNotFound || code == CodeInvalidArg {
				r.rememberLocked(idKey, req.MsgID, to.ID, "", err)
			}
			r.mu.Unlock()
			emitMessage("failed", 0)
			return res, err
		}
		if wsRes.State == sample.SayWaiting {
			if len(r.outbox[tk]) >= TargetQueueCap {
				r.mu.Unlock()
				return res, refuseHint(CodeQueueFull, "wait for "+name(to)+" to finish its queued turns before sending more",
					"%s already has %d queued messages", name(to), TargetQueueCap)
			}
			r.outbox[tk] = append(r.outbox[tk], &queuedSend{
				from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
				fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
				toID: to.ID, toName: name(to), msgID: req.MsgID, replyTo: req.ReplyTo,
				text: req.Text, idKey: idKey, at: now,
			})
			pos := len(r.outbox[tk])
			res.State = sample.SayWaiting
			res.QueuePosition = pos
			res.Hint = sendQueueHint(to, pos)
			r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
			r.mu.Unlock()
			emitMessage("queued", pos)
			return res, nil
		}
		// wsRes.ResetHop is ignored after I-2758 removed message hop budgets.
		r.fromBroadcast[tk] = false
		r.subs[tk] = append(r.subs[tk], sub{key: fk, msgID: req.MsgID})
		if p, ok := r.wsPeers[to.ThreadID]; ok {
			p.State = sample.StateWorking
			r.wsPeers[to.ThreadID] = p
		}
		res.State = sample.SayDelivered
		r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
		r.mu.Unlock()
		r.emit(to, sender)
		emitMessage("delivered", 0)
		return res, nil
	}

	// Per-target FIFO queue (I-2090): when a typed target already has a
	// pending say (from the owner or any peer), already has queued relay
	// messages, or is in tmux copy-mode, enqueue cleanly instead of bouncing
	// with busy or overwriting an earlier message.
	r.expireOutboxLocked(tk, now)
	if to.Reach == sample.ReachTyped && (hasPending || len(r.outbox[tk]) > 0 || to.InMode) {
		if len(r.outbox[tk]) >= TargetQueueCap {
			r.mu.Unlock()
			return res, refuseHint(CodeQueueFull, "wait for "+name(to)+" to finish its queued turns before sending more",
				"%s already has %d queued messages", name(to), TargetQueueCap)
		}
		r.recordDeliveryLocked(fk, pk, now)
		r.outbox[tk] = append(r.outbox[tk], &queuedSend{
			from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
			fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
			toID: to.ID, toName: name(to), msgID: req.MsgID, replyTo: req.ReplyTo,
			text: req.Text, idKey: idKey, at: now,
		})
		pos := len(r.outbox[tk])
		if hasPending {
			pos++
		}
		res.State = sample.SayWaiting
		res.QueuePosition = pos
		res.Hint = sendQueueHint(to, pos)
		r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
		r.mu.Unlock()
		emitMessage("queued", pos)
		return res, nil
	}
	r.recordDeliveryLocked(fk, pk, now)
	sayID := "relay-" + newID()
	r.pends[sayID] = pend{
		from: fk, to: tk, fromID: from.ID, fromName: sender, fromShort: name(from),
		fromAgent: from.Agent, fromThreadID: from.ThreadID, fromBranch: from.Branch,
		toID: to.ID, msgID: req.MsgID, replyTo: req.ReplyTo, text: req.Text,
		idKey: idKey, targetName: name(to), at: now,
	}
	r.mu.Unlock()

	// Say's prefix names the sender ("[from claude w1 (a1b2c3d4e)] "),
	// and the event a delivery emits carries the same name; one line
	// after the text says how the answer comes back with its reply_to id.
	text := formatDeliveredText(req.Text, req.ReplyTo, req.MsgID, from.ID, name(from), canSend(to, all))
	window := to.Window
	if window == "" {
		window = to.ID // an inbox record, by its agent_id (I-1766)
	}
	out, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: sayID, Window: window, Text: text, Sender: sender})
	r.mu.Lock()
	if err != nil {
		if p, ok := r.pends[sayID]; ok {
			r.disarmLocked(sayID, p)
		}
		delete(r.pends, sayID)
		switch sysdep.CodeOf(err) {
		case CodeAtDialog:
			r.mu.Unlock()
			emitMessage("failed", 0)
			return res, refuseHint(CodeAtDialog, "do not retry in a loop; ask the user to answer the dialog in "+name(to)+"'s terminal",
				"%s is showing a dialog, so the message was not typed; its user has to answer it", name(to))
		case CodeNotFound, CodeInvalidArg:
			r.rememberLocked(idKey, req.MsgID, to.ID, "", err)
			r.mu.Unlock()
			emitMessage("failed", 0)
			return res, err
		}
		r.mu.Unlock()
		emitMessage("failed", 0)
		return res, err
	}
	res.State = out.State
	if out.State == sample.SayDelivered {
		delete(r.pends, sayID)
	} else {
		res.QueuePosition = 1
		res.Hint = sendQueueHint(to, 1)
	}
	r.rememberLocked(idKey, req.MsgID, to.ID, out.State, nil)
	r.mu.Unlock()
	if out.State == sample.SayDelivered {
		emitMessage("delivered", 0)
	} else {
		emitMessage("queued", 1)
	}
	return res, nil
}

// emit records the delivery event for a message the relay handed over
// itself. Windowed agents emit with empty agentID (matching onHook and
// say.go so api hookStates tracks them under tmux_window, I-2026);
// Workspace peers pass "ws:"+ThreadID so guestd hashes it with WireID to an
// opaque ^a[0-9a-f]{16}$ id (DECISIONS I-2584); windowless registry agents
// keep their opaque WireID (to.ID).
func (r *Relay) emit(to sample.RelayAgent, sender string) {
	if r.cfg.Emit == nil {
		return
	}
	window := to.Window
	agentID := ""
	if window == "" {
		window = to.Agent
		if to.ThreadID != "" {
			agentID = "ws:" + to.ThreadID
		} else {
			agentID = to.ID
		}
	}
	r.cfg.Emit(to.Agent, window, agentID, sender)
}

// SayTyping is say telling the relay a message is going in now: its
// target's prompt hook may fire before the typing returns (cr-relay pass
// 4, the order presence measured), so the arm is set here, before, and
// only here, so a person's prompt typed before it takes nothing. A wake
// marks its events offered for the same reason.
func (r *Relay) SayTyping(sayID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if p, ok := r.pends[sayID]; ok {
		r.arms[p.to] = append(r.arms[p.to], arm{
			sub: p.from, msgID: p.msgID, fromBroadcast: p.isBroadcast, at: now, sayID: sayID,
		})
		return
	}
	if k, ok := r.wakes[sayID]; ok {
		for _, e := range r.mail[k] {
			if e.wake == sayID {
				e.offered = now
			}
		}
	}
}

// SayTyped is say telling the relay the message went in: the arm
// SayTyping set stands, and its msg_id answers delivered.
func (r *Relay) SayTyped(sayID string) {
	var deliveredEv *RelayFeedEvent
	r.mu.Lock()
	if p, ok := r.pends[sayID]; ok {
		delete(r.pends, sayID)
		if rec, seen := r.ids[p.idKey]; seen && rec.Code == "" {
			rec.State = sample.SayDelivered
			r.ids[p.idKey] = rec
			r.saveIDsLocked()
		}
		deliveredEv = &RelayFeedEvent{
			Type:        "relay.delivery",
			ID:          p.msgID,
			RecipientID: p.toID,
			Status:      "delivered",
			Timestamp:   r.now().UTC().Format(time.RFC3339),
		}
		r.mu.Unlock()
		r.emitFeedEvent(*deliveredEv)
		return
	}
	delete(r.wakes, sayID)
	r.mu.Unlock()
}

// disarmLocked takes back what SayTyping set for a say that did not go
// in: its arm, or, when a prompt hook already took the arm, the
// subscription it made.
func (r *Relay) disarmLocked(sayID string, p pend) {
	arms := r.arms[p.to][:0]
	for _, a := range r.arms[p.to] {
		if a.sayID != sayID {
			arms = append(arms, a)
		}
	}
	r.arms[p.to] = arms
	subs := r.subs[p.to][:0]
	for _, x := range r.subs[p.to] {
		if x.key != p.from || x.msgID != p.msgID {
			subs = append(subs, x)
		}
	}
	r.subs[p.to] = subs
}

// SayDropped is say telling the relay a waiting message never went in.
// When an owner's `repose say` replaced a waiting relay message, the relay
// re-queues it at the front of the target's outbox so peer work is not lost
// (I-2090). Any other drop tells the sender not_delivered with the sentence;
// a wake's events wait for the next wake.
func (r *Relay) SayDropped(sayID, why string) {
	var failedEv *RelayFeedEvent
	r.mu.Lock()
	now := r.now()
	if p, ok := r.pends[sayID]; ok {
		delete(r.pends, sayID)
		r.disarmLocked(sayID, p)
		if strings.Contains(why, "took the place of yours") && p.text != "" && now.Sub(p.at) < EventTTL && len(r.outbox[p.to]) < TargetQueueCap {
			q := &queuedSend{
				from: p.from, to: p.to, fromID: p.fromID, fromName: p.fromName, fromShort: p.fromShort,
				fromAgent: p.fromAgent, fromThreadID: p.fromThreadID, fromBranch: p.fromBranch,
				toID: p.toID, toName: p.targetName, msgID: p.msgID, replyTo: p.replyTo,
				broadcastID: p.broadcastID, isBroadcast: p.isBroadcast,
				text: p.text, idKey: p.idKey, at: p.at,
			}
			r.outbox[p.to] = append([]*queuedSend{q}, r.outbox[p.to]...)
			r.mu.Unlock()
			return
		}
		r.postLocked(p.from, &Event{Kind: KindNotDelivered, From: p.toID, FromName: r.names[p.to].label, ReplyTo: p.msgID, Message: why, at: now})
		if rec, seen := r.ids[p.idKey]; seen {
			rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
			r.ids[p.idKey] = rec
			r.saveIDsLocked()
		}
		failedEv = &RelayFeedEvent{
			Type:        "relay.delivery",
			ID:          p.msgID,
			RecipientID: p.toID,
			Status:      "failed",
			Reason:      why,
			Timestamp:   now.UTC().Format(time.RFC3339),
		}
		r.mu.Unlock()
		r.emitFeedEvent(*failedEv)
		return
	}
	if k, ok := r.wakes[sayID]; ok {
		delete(r.wakes, sayID)
		for _, e := range r.mail[k] {
			if e.wake == sayID {
				e.wake, e.offered = "", time.Time{}
			}
		}
	}
	r.mu.Unlock()
}

// rememberLocked keeps a msg_id's answer, persisted without the text.
func (r *Relay) rememberLocked(idKey, id, to, state string, err error) {
	rec := idRecord{Key: idKey, ID: id, To: to, State: state}
	if err != nil {
		ref := AsRefusal(err)
		rec.Code, rec.Message, rec.State = ref.Code, ref.Message, ""
	}
	if _, seen := r.ids[idKey]; !seen {
		r.idOrder = append(r.idOrder, idKey)
	}
	r.ids[idKey] = rec
	for len(r.idOrder) > IDsKept {
		delete(r.ids, r.idOrder[0])
		r.idOrder = r.idOrder[1:]
	}
	r.saveIDsLocked()
}

type idsFile struct {
	Version int        `json:"version"`
	IDs     []idRecord `json:"ids"`
}

func (r *Relay) loadIDs() {
	if r.cfg.IDsFile == "" {
		return
	}
	b, err := os.ReadFile(r.cfg.IDsFile)
	if err != nil {
		return
	}
	var f idsFile
	if json.Unmarshal(b, &f) != nil || f.Version != 2 {
		return // version 1 keyed ids machine-wide; it is dropped
	}
	for _, rec := range f.IDs {
		if rec.Key == "" || (rec.Code == "" && rec.State == sample.SayWaiting) {
			// A message still waiting when guestd stopped was dropped with
			// it; its id is unknown again, so a resend goes (pass 4 P3-3).
			continue
		}
		if _, seen := r.ids[rec.Key]; !seen {
			r.idOrder = append(r.idOrder, rec.Key)
		}
		r.ids[rec.Key] = rec
	}
}

func (r *Relay) saveIDsLocked() {
	if r.cfg.IDsFile == "" {
		return
	}
	f := idsFile{Version: 2, IDs: make([]idRecord, 0, len(r.idOrder))}
	for _, k := range r.idOrder {
		f.IDs = append(f.IDs, r.ids[k])
	}
	b, err := json.Marshal(f)
	if err != nil {
		return
	}
	tmp := r.cfg.IDsFile + ".tmp"
	if os.MkdirAll(filepath.Dir(r.cfg.IDsFile), 0o755) != nil || os.WriteFile(tmp, b, 0o600) != nil {
		return
	}
	_ = os.Rename(tmp, r.cfg.IDsFile)
}

func findAgent(all []sample.RelayAgent, window, proc string) *sample.RelayAgent {
	for _, x := range all {
		if (window != "" && x.Window == window) || (window == "" && proc != "" && x.Proc == proc) {
			x := x
			return &x
		}
	}
	return nil
}

// ObserveHook takes a hook from the hook socket together with the socket
// peer's kernel-verified PID (SO_PEERCRED). It verifies caller ownership of
// the target session via /proc before resetting loop/depth state or delivering
// turn-end events, so a process in window A or outside tmux cannot spoof
// hooks for window B (ENG-318). Returns true if the hook was accepted.
func (r *Relay) ObserveHook(pid int, window, proc, kind, summary string) bool {
	all := r.cfg.Source.RelayAgents()
	a := findAgent(all, window, proc)
	if a == nil {
		return false
	}
	if !r.verifyHookCaller(pid, *a, all) {
		r.log.Warn("relay hook caller rejected", "event", "relay_hook_rejected",
			"target_id", a.ID, "kind", kind)
		return false
	}
	r.observeAgent(*a, kind, summary)
	return true
}

// Observe takes a trusted hook (such as a windowless agent hook whose proc
// was already derived from SO_PEERCRED, or a direct test call): window for a
// tmux window's agent, proc ("pid:starttime") for a registry record. A prompt
// starts a turn (on the deliveries armed for it, or a person's turn at hop 0);
// a completion or an error ends one and tells its subscribers; needs_input
// and a question tell them and keep them.
func (r *Relay) Observe(window, proc, kind, summary string) {
	a := findAgent(r.cfg.Source.RelayAgents(), window, proc)
	if a == nil {
		return
	}
	r.observeAgent(*a, kind, summary)
}

func (r *Relay) observeAgent(a sample.RelayAgent, kind, summary string) {
	r.observeAgentWithNotify(a, kind, summary, "")
}

func (r *Relay) observeAgentWithNotify(a sample.RelayAgent, kind, summary, notifyThreadID string) {
	k := key(a)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names[k] = peerName{label: label(a), id: a.ID, window: name(a), seen: now}
	switch kind {
	case sample.KindPrompt:
		arms := r.arms[k]
		delete(r.arms, k)
		armed, anyBcast := false, false
		for _, x := range arms {
			if now.Sub(x.at) > ArmTTL {
				continue
			}
			armed = true
			if x.sub != "" {
				r.subs[k] = append(r.subs[k], sub{key: x.sub, msgID: x.msgID})
			}
			if x.fromBroadcast {
				anyBcast = true
			}
		}
		woken, wokenBcast := r.takeOfferedLocked(k)
		switch {
		case armed:
			r.fromBroadcast[k] = anyBcast || wokenBcast
		case woken:
			r.fromBroadcast[k] = wokenBcast
		default:
			// Human-started turn: clear broadcast taint, reset pair burst loop
			// guards involving this session, and reset delegation depth to 0
			// when this session is a delegated child (I-2758).
			delete(r.fromBroadcast, k)
			r.clearPairBurstForLocked(k)
			if r.spawnDepth[k] != 0 || r.hasSpawnParentLocked(a) {
				r.spawnDepth[k] = 0
			}
		}
	case sample.KindResume:
		// Claude's own turn after a background task: same chain.
	case sample.KindCompleted, sample.KindError, sample.KindNeedsInput, KindQuestion:
		ev := KindTurnEnded
		switch kind {
		case sample.KindError:
			ev = KindError
		case sample.KindNeedsInput:
			ev = KindNeedsInput
		case KindQuestion:
			ev = KindQuestion
		}
		notified := make(map[string]bool, len(r.subs[k])+1)
		for _, s := range r.subs[k] {
			notified[s.key] = true
			r.postLocked(s.key, &Event{
				Kind: ev, From: a.ID, FromName: label(a), ReplyTo: s.msgID,
				Summary: truncate(summary, sample.SayTextCap/4), at: now,
				fromAgent: a.Agent, fromThreadID: a.ThreadID, fromBranch: a.Branch, fromShort: name(a),
			})
		}
		if notifyThreadID != "" {
			nk := "ws:" + notifyThreadID
			if nk != k && !notified[nk] {
				r.postLocked(nk, &Event{
					Kind: ev, From: a.ID, FromName: label(a),
					Summary: truncate(summary, sample.SayTextCap/4), at: now,
					fromAgent: a.Agent, fromThreadID: a.ThreadID, fromBranch: a.Branch, fromShort: name(a),
				})
			}
		}
		if kind == sample.KindCompleted || kind == sample.KindError {
			delete(r.subs, k)
			if len(r.outbox[k]) > 0 {
				r.signalDrain()
			}
		}
	}
}

func (r *Relay) signalDrain() {
	if r.drainCh == nil {
		return
	}
	select {
	case r.drainCh <- struct{}{}:
	default:
	}
}

func (r *Relay) signalWake() {
	if r.wakeCh == nil {
		return
	}
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
}

// ObserveQuestion takes a `repose-ask` that opened, from a window or a
// registry record's process: its subscribers hear the question. guestd
// sends an open question again on every hostd connection, so each id is
// taken once.
func (r *Relay) ObserveQuestion(id, window, proc, text string) {
	all := r.cfg.Source.RelayAgents()
	a := findAgent(all, window, proc)
	if a == nil {
		return
	}
	if !r.verifyQuestionCaller(proc, *a, all) {
		r.log.Warn("relay question caller rejected", "event", "relay_hook_rejected",
			"target_id", a.ID, "kind", KindQuestion)
		return
	}
	r.mu.Lock()
	if r.questions == nil {
		r.questions = map[string]bool{}
	}
	if r.questions[id] {
		r.mu.Unlock()
		return
	}
	if len(r.questions) >= IDsKept {
		r.questions = map[string]bool{}
	}
	r.questions[id] = true
	r.mu.Unlock()
	r.observeAgent(*a, KindQuestion, text)
}

// postLocked hands ev to k's open agent_wait, or keeps it in k's mailbox.
func (r *Relay) postLocked(k string, ev *Event) {
	if w := r.waiters[k]; w != nil && (w.from == "" || w.from == ev.From) {
		select {
		case w.ch <- *ev:
			delete(r.waiters, k)
			r.takeEventFlagsLocked(k, ev)
			return
		default:
		}
	}
	box := append(r.mail[k], ev)
	if len(box) > MailboxCap {
		box = box[len(box)-MailboxCap:]
	}
	r.mail[k] = box
	if tid, ok := strings.CutPrefix(k, "ws:"); ok {
		if p, exists := r.wsPeers[tid]; exists && p.State != sample.StateWorking {
			r.signalWake()
		}
	}
}

// takeEventFlagsLocked carries broadcast-taint state to the session that took ev.
func (r *Relay) takeEventFlagsLocked(k string, ev *Event) {
	if ev.fromBroadcast {
		r.fromBroadcast[k] = true
	}
}

// requeueLocked puts back an event its agent_wait could not hand over
// (the caller went away as it came).
func (r *Relay) requeueLocked(k string, ev Event) {
	e := ev
	r.mail[k] = append([]*Event{&e}, r.mail[k]...)
}

// takeOfferedLocked removes the events a wake offered to k, which its
// prompt hook now says it read, and reports whether there were any and
// whether any came from a broadcast.
func (r *Relay) takeOfferedLocked(k string) (bool, bool) {
	box := r.mail[k]
	kept := box[:0]
	took, anyBcast := false, false
	for _, e := range box {
		if !e.offered.IsZero() {
			took = true
			if e.fromBroadcast {
				anyBcast = true
			}
			continue
		}
		kept = append(kept, e)
	}
	r.mail[k] = kept
	return took, anyBcast
}

// Wait is agent_wait for the caller at pid.
func (r *Relay) Wait(ctx context.Context, pid int, req WaitRequest) (Event, error) {
	return r.WaitAs(ctx, Caller{PID: pid}, req)
}

// WaitAs is agent_wait for caller (PID + optional Workspace token, I-2340).
func (r *Relay) WaitAs(ctx context.Context, caller Caller, req WaitRequest) (Event, error) {
	start := r.now()
	ev, err := r.wait(ctx, caller, req)
	outcome := ev.Kind
	if err != nil {
		outcome = AsRefusal(err).Code
	}
	r.log.Info("relay wait", "event", "relay_wait", "from_id", ev.From, "outcome", outcome,
		"duration_ms", r.now().Sub(start).Milliseconds())
	return ev, err
}

// resolveWaitFrom maps a caller's `from` filter (id, 6+ char short id, name,
// pane, dir, or branch) to the peer's full agent_id, including recently
// exited peers in r.names (I-2090). The caller holds no lock.
func (r *Relay) resolveWaitFrom(from string, all []sample.RelayAgent) string {
	from = strings.TrimSpace(from)
	if from == "" {
		return ""
	}
	if a, err := target(from, all); err == nil {
		return a.ID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.names {
		if p.id == from || p.window == from || p.label == from || (len(from) >= 6 && strings.HasPrefix(p.id, from)) {
			return p.id
		}
	}
	return from
}

// timeoutEvent builds an informative timeout event listing the peers the
// caller is waiting on and a concrete anti-polling hint (I-2090).
func (r *Relay) timeoutEvent(k, wantFrom string, noWait bool) Event {
	all := r.allAgents()
	byID := make(map[string]sample.RelayAgent, len(all))
	byKey := make(map[string]sample.RelayAgent, len(all))
	for _, a := range all {
		byID[a.ID] = a
		byKey[key(a)] = a
	}

	r.mu.Lock()
	queuedByKey := map[string]int{}
	for tk, q := range r.outbox {
		queuedByKey[tk] += len(q)
	}
	for _, p := range r.pends {
		queuedByKey[p.to]++
	}
	var waiting []PeerStatus
	seen := map[string]bool{}
	addKey := func(tk string) {
		if seen[tk] {
			return
		}
		seen[tk] = true
		if a, ok := byKey[tk]; ok {
			waiting = append(waiting, PeerStatus{ID: a.ID, Name: name(a), State: a.State, Queued: queuedByKey[tk]})
		} else if p, ok := r.names[tk]; ok {
			waiting = append(waiting, PeerStatus{ID: p.id, Name: p.label, State: "exited"})
		}
	}
	if wantFrom != "" {
		if a, ok := byID[wantFrom]; ok {
			addKey(key(a))
		} else {
			for tk, p := range r.names {
				if p.id == wantFrom {
					addKey(tk)
					break
				}
			}
		}
	} else {
		for tk, ss := range r.subs {
			for _, s := range ss {
				if s.key == k {
					addKey(tk)
				}
			}
		}
		for tk, as := range r.arms {
			for _, a := range as {
				if a.sub == k {
					addKey(tk)
				}
			}
		}
		for _, p := range r.pends {
			if p.from == k {
				addKey(p.to)
			}
		}
		for tk, qs := range r.outbox {
			for _, q := range qs {
				if q.from == k {
					addKey(tk)
				}
			}
		}
	}
	r.mu.Unlock()

	sort.Slice(waiting, func(i, j int) bool { return waiting[i].Name < waiting[j].Name })
	hint := timeoutHint(waiting, noWait)
	return Event{Kind: KindTimeout, WaitingOn: waiting, Hint: hint}
}

func timeoutHint(waiting []PeerStatus, noWait bool) string {
	if len(waiting) == 0 {
		if noWait {
			return "no unread messages"
		}
		return "no replies arrived; call agents_list to check peers or continue other work"
	}
	working, needsInput, exited := false, false, false
	for _, w := range waiting {
		switch w.State {
		case sample.StateWorking, sample.StateRunning:
			working = true
		case sample.StateNeedsInput:
			needsInput = true
		case "exited":
			exited = true
		}
	}
	switch {
	case needsInput:
		return "peer needs user input in its terminal; wait for the user or continue other work"
	case working:
		return "still working; do other work or end your turn and the agent relay will wake you when they reply or finish"
	case exited:
		return "peer exited; call agents_list to see active agents"
	default:
		if noWait {
			return "no unread messages; peer is idle"
		}
		return "peer is idle with no pending reply; send a follow-up or check its work"
	}
}

func (r *Relay) wait(ctx context.Context, caller Caller, req WaitRequest) (Event, error) {
	if !r.enabled() {
		return Event{}, errOff()
	}
	from, all, err := r.callerAgent(ctx, caller)
	if err != nil {
		return Event{}, err
	}
	k := key(*from)
	wantFrom := r.resolveWaitFrom(req.From, all)
	noWait := req.Block != nil && !*req.Block
	d := time.Duration(req.TimeoutS) * time.Second
	if d <= 0 || d > MaxWait {
		d = MaxWait
		if req.TimeoutS <= 0 {
			d = 120 * time.Second
		}
	}
	now := r.now()
	r.mu.Lock()
	r.expireLocked(k, now)
	for i, e := range r.mail[k] {
		if e.wake != "" || !e.offered.IsZero() {
			continue // a wake is bringing it; it is not handed over twice
		}
		if wantFrom == "" || e.From == wantFrom {
			r.mail[k] = append(r.mail[k][:i], r.mail[k][i+1:]...)
			r.takeEventFlagsLocked(k, e)
			r.mu.Unlock()
			return *e, nil
		}
	}
	// Pull-through-agent_wait (I-2090): if an inbound peer message is queued
	// in our outbox waiting for our terminal or Workspace thread, hand it over
	// directly as structured JSON so active agents read it immediately.
	r.expireOutboxLocked(k, now)
	for i, q := range r.outbox[k] {
		if wantFrom == "" || q.fromID == wantFrom {
			r.outbox[k] = append(r.outbox[k][:i], r.outbox[k][i+1:]...)
			ev := Event{
				Kind: KindMessage, From: q.fromID, FromName: q.fromName,
				MsgID: q.msgID, ReplyTo: q.replyTo, BroadcastID: q.broadcastID, IsBroadcast: q.isBroadcast,
				Text: q.text, at: q.at, fromBroadcast: q.isBroadcast,
			}
			r.takeEventFlagsLocked(k, &ev)
			if rec, seen := r.ids[q.idKey]; seen && rec.Code == "" {
				rec.State = sample.SayDelivered
				r.ids[q.idKey] = rec
				r.saveIDsLocked()
			}
			r.mu.Unlock()
			r.emit(*from, q.fromName)
			r.emitFeedEvent(RelayFeedEvent{
				Type:        "relay.delivery",
				ID:          q.msgID,
				RecipientID: from.ID,
				Status:      "delivered",
				Timestamp:   now.UTC().Format(time.RFC3339),
			})
			return ev, nil
		}
	}
	if noWait {
		r.mu.Unlock()
		return r.timeoutEvent(k, wantFrom, true), nil
	}
	if old := r.waiters[k]; old != nil {
		close(old.done) // one waiter per sender: the first ends replaced
	}
	w := &waiter{from: wantFrom, ch: make(chan Event, 1), done: make(chan struct{})}
	r.waiters[k] = w
	r.mu.Unlock()

	t := time.NewTimer(d)
	defer t.Stop()
	var got *Event
	select {
	case ev := <-w.ch:
		got = &ev
	case <-w.done:
		return Event{}, refuse(CodeReplaced, "another agent_wait from this agent took over")
	case <-t.C:
	case <-ctx.Done():
	}
	r.mu.Lock()
	if r.waiters[k] == w {
		delete(r.waiters, k)
	}
	if got == nil {
		select {
		case ev := <-w.ch: // posted just as the wait ended
			got = &ev
		default:
		}
	}
	if got == nil {
		r.mu.Unlock()
		return r.timeoutEvent(k, wantFrom, false), nil
	}
	if ctx.Err() != nil {
		// The caller is gone (the client cancelled the call): the event
		// goes back for the next agent_wait or wake (cr-relay P2-1).
		r.requeueLocked(k, *got)
		r.mu.Unlock()
		return Event{Kind: KindTimeout}, nil
	}
	r.mu.Unlock()
	return *got, nil
}

func (r *Relay) expireLocked(k string, now time.Time) {
	box := r.mail[k]
	kept := box[:0]
	for _, e := range box {
		if now.Sub(e.at) < EventTTL {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		delete(r.mail, k)
	} else {
		r.mail[k] = kept
	}
}

func (r *Relay) expireOutboxLocked(k string, now time.Time) {
	qs := r.outbox[k]
	if len(qs) == 0 {
		return
	}
	kept := qs[:0]
	for _, q := range qs {
		if now.Sub(q.at) < EventTTL {
			kept = append(kept, q)
			continue
		}
		why := "queued message expired before " + q.toName + " became free"
		r.postLocked(q.from, &Event{Kind: KindNotDelivered, From: q.toID, FromName: r.names[q.to].label, ReplyTo: q.msgID, Message: why, at: now})
		if rec, seen := r.ids[q.idKey]; seen {
			rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
			r.ids[q.idKey] = rec
			r.saveIDsLocked()
		}
	}
	if len(kept) == 0 {
		delete(r.outbox, k)
	} else {
		r.outbox[k] = kept
	}
}

// Run is the waker, outbox drainer, and live feed dispatcher: every Tick (or
// on turn-end / idle-wake signals) it delivers queued outbound messages to free
// targets and brings unread mailboxes to idle senders. A wake is not a hop.
func (r *Relay) Run(ctx context.Context) {
	go r.runFeedLoop(ctx)
	go r.askForThreads(ctx)
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.Wake(ctx)
		case <-r.drainCh:
			r.DrainOutbox(ctx)
		case <-r.wakeCh:
			r.Wake(ctx)
		}
	}
}

// DrainOutbox delivers the next FIFO queued message for each target that is
// free and ready, and notifies senders whose targets closed or expired (I-2090, I-2340).
func (r *Relay) DrainOutbox(ctx context.Context) {
	if !r.enabled() {
		return
	}
	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	needWSWake := false
	if r.wsPID <= 1 {
		for k, q := range r.outbox {
			if strings.HasPrefix(k, "ws:") && len(q) > 0 {
				needWSWake = true
				break
			}
		}
	}
	r.mu.Unlock()
	if needWSWake {
		r.ensureWorkspaceAwake(ctx, true)
	}
	all := r.allAgents()
	byKey := map[string]sample.RelayAgent{}
	for _, a := range all {
		byKey[key(a)] = a
	}
	now := r.now()
	var candidates []string
	var closedFailures []RelayFeedEvent
	r.mu.Lock()
	keys := make([]string, 0, len(r.outbox))
	for k := range r.outbox {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, tk := range keys {
		r.expireOutboxLocked(tk, now)
		if len(r.outbox[tk]) == 0 {
			continue
		}
		to, ok := byKey[tk]
		if !ok {
			if strings.HasPrefix(tk, "ws:") && r.wsPID <= 1 {
				// Workspace daemon is not currently connected (idle-exited or restarting);
				// keep queued Workspace messages until it reconnects or EventTTL expires.
				continue
			}
			for _, q := range r.outbox[tk] {
				why := q.toName + " closed before your queued message went in"
				r.postLocked(q.from, &Event{Kind: KindNotDelivered, From: q.toID, FromName: r.names[tk].label, ReplyTo: q.msgID, Message: why, at: now})
				if rec, seen := r.ids[q.idKey]; seen {
					rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
					r.ids[q.idKey] = rec
					r.saveIDsLocked()
				}
				closedFailures = append(closedFailures, RelayFeedEvent{
					Type: "relay.delivery", ID: q.msgID, RecipientID: q.toID, Status: "failed", Reason: why,
					Timestamp: now.UTC().Format(time.RFC3339),
				})
			}
			delete(r.outbox, tk)
			continue
		}
		if to.Reach == sample.ReachNone || to.InMode {
			continue
		}
		if (to.Reach == sample.ReachTyped || to.Reach == sample.ReachWorkspace) && to.State == sample.StateWorking {
			continue
		}
		candidates = append(candidates, tk)
	}
	r.mu.Unlock()

	for _, fe := range closedFailures {
		r.emitFeedEvent(fe)
	}

	for _, tk := range candidates {
		to := byKey[tk]
		if to.Reach == sample.ReachWorkspace {
			r.mu.Lock()
			if len(r.outbox[tk]) == 0 {
				r.mu.Unlock()
				continue
			}
			q := r.outbox[tk][0]
			r.outbox[tk] = r.outbox[tk][1:]
			if len(r.outbox[tk]) == 0 {
				delete(r.outbox, tk)
			}
			r.mu.Unlock()

			sayID := "relay-ws-" + newID()
			wsRes, err := r.deliverWorkspace(ctx, WorkspaceDeliverRequest{
				SayID:         sayID,
				ThreadID:      to.ThreadID,
				MsgID:         q.msgID,
				ReplyTo:       q.replyTo,
				BroadcastID:   q.broadcastID,
				IsBroadcast:   q.isBroadcast,
				ToAll:         q.toAll,
				Recipients:    q.recipients,
				FromID:        q.fromID,
				FromName:      q.fromShort,
				FromLabel:     q.fromName,
				FromAgent:     q.fromAgent,
				FromThreadID:  q.fromThreadID,
				FromBranch:    q.fromBranch,
				FromCanSend:   true,
				TargetCanSend: true,
				Text:          q.text,
				Timestamp:     q.at.UTC().Format(time.RFC3339),
			})
			r.mu.Lock()
			if err != nil {
				switch AsRefusal(err).Code {
				case CodeNotFound:
					why := name(to) + " closed before your queued message went in"
					r.postLocked(q.from, &Event{Kind: KindNotDelivered, From: q.toID, FromName: r.names[tk].label, ReplyTo: q.msgID, Message: why, at: r.now()})
					if rec, seen := r.ids[q.idKey]; seen {
						rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
						r.ids[q.idKey] = rec
						r.saveIDsLocked()
					}
					r.mu.Unlock()
					r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: q.msgID, RecipientID: q.toID, Status: "failed", Reason: why})
					continue
				default:
					if r.now().Sub(q.at) < EventTTL {
						r.outbox[tk] = append([]*queuedSend{q}, r.outbox[tk]...)
					}
					r.mu.Unlock()
					continue
				}
			}
			if wsRes.State == sample.SayWaiting {
				if r.now().Sub(q.at) < EventTTL {
					r.outbox[tk] = append([]*queuedSend{q}, r.outbox[tk]...)
				}
				r.mu.Unlock()
				continue
			}
			// wsRes.ResetHop is ignored after I-2758 removed message hop budgets.
			r.fromBroadcast[tk] = q.isBroadcast
			r.subs[tk] = append(r.subs[tk], sub{key: q.from, msgID: q.msgID})
			if p, ok := r.wsPeers[to.ThreadID]; ok {
				p.State = sample.StateWorking
				r.wsPeers[to.ThreadID] = p
			}
			if rec, seen := r.ids[q.idKey]; seen && rec.Code == "" {
				rec.State = sample.SayDelivered
				r.ids[q.idKey] = rec
				r.saveIDsLocked()
			}
			r.mu.Unlock()
			r.emit(to, q.fromName)
			r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: q.msgID, RecipientID: q.toID, Status: "delivered"})
			continue
		}

		if to.Window != "" {
			if _, waiting := r.cfg.Source.PendingSayFrom(to.Window); waiting {
				continue
			}
		}
		r.mu.Lock()
		if len(r.outbox[tk]) == 0 {
			r.mu.Unlock()
			continue
		}
		q := r.outbox[tk][0]
		r.outbox[tk] = r.outbox[tk][1:]
		if len(r.outbox[tk]) == 0 {
			delete(r.outbox, tk)
		}
		sayID := "relay-" + newID()
		r.pends[sayID] = pend{
			from: q.from, to: q.to, fromID: q.fromID, fromName: q.fromName, fromShort: q.fromShort,
			fromAgent: q.fromAgent, fromThreadID: q.fromThreadID, fromBranch: q.fromBranch,
			toID: q.toID, msgID: q.msgID, replyTo: q.replyTo, broadcastID: q.broadcastID, isBroadcast: q.isBroadcast,
			text: q.text, idKey: q.idKey, targetName: q.toName, at: q.at,
		}
		r.mu.Unlock()

		var text string
		if q.isBroadcast {
			text = formatBroadcastDeliveredText(q.text, q.replyTo, q.msgID, q.fromID, q.fromShort, canSend(to, all))
		} else {
			text = formatDeliveredText(q.text, q.replyTo, q.msgID, q.fromID, q.fromShort, canSend(to, all))
		}
		window := to.Window
		if window == "" {
			window = to.ID
		}
		out, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: sayID, Window: window, Text: text, Sender: q.fromName})
		r.mu.Lock()
		if err != nil {
			if p, ok := r.pends[sayID]; ok {
				r.disarmLocked(sayID, p)
			}
			delete(r.pends, sayID)
			switch sysdep.CodeOf(err) {
			case CodeAtDialog:
				why := name(to) + " is showing a dialog, so the message was not typed; its user has to answer it"
				r.postLocked(q.from, &Event{Kind: KindNotDelivered, From: q.toID, FromName: r.names[tk].label, ReplyTo: q.msgID, Message: why, at: r.now()})
				if rec, seen := r.ids[q.idKey]; seen {
					rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
					r.ids[q.idKey] = rec
					r.saveIDsLocked()
				}
				r.mu.Unlock()
				r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: q.msgID, RecipientID: q.toID, Status: "failed", Reason: why})
				continue
			case CodeNotFound:
				why := name(to) + " closed before your queued message went in"
				r.postLocked(q.from, &Event{Kind: KindNotDelivered, From: q.toID, FromName: r.names[tk].label, ReplyTo: q.msgID, Message: why, at: r.now()})
				if rec, seen := r.ids[q.idKey]; seen {
					rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
					r.ids[q.idKey] = rec
					r.saveIDsLocked()
				}
				r.mu.Unlock()
				r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: q.msgID, RecipientID: q.toID, Status: "failed", Reason: why})
				continue
			default:
				// Transient error: keep at front of outbox for next tick if unexpired.
				if r.now().Sub(q.at) < EventTTL {
					r.outbox[tk] = append([]*queuedSend{q}, r.outbox[tk]...)
				}
			}
			r.mu.Unlock()
			continue
		}
		delivered := out.State == sample.SayDelivered
		if delivered {
			delete(r.pends, sayID)
			if rec, seen := r.ids[q.idKey]; seen && rec.Code == "" {
				rec.State = sample.SayDelivered
				r.ids[q.idKey] = rec
				r.saveIDsLocked()
			}
		}
		r.mu.Unlock()
		if delivered {
			r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: q.msgID, RecipientID: q.toID, Status: "delivered"})
		}
	}
}

// WakeSender is the prefix a wake is typed under: "[from the agent
// relay] ...".
const WakeSender = "the agent relay"

// Wake runs one waker and outbox-drain pass (Run's, and tests').
func (r *Relay) Wake(ctx context.Context) {
	if !r.enabled() {
		return
	}
	r.DrainOutbox(ctx)
	r.mu.Lock()
	r.reapDeadWorkspaceLocked()
	needWSWake := false
	if r.wsPID <= 1 {
		for k, evs := range r.mail {
			if strings.HasPrefix(k, "ws:") && len(evs) > 0 {
				needWSWake = true
				break
			}
		}
	}
	r.mu.Unlock()
	if needWSWake {
		r.ensureWorkspaceAwake(ctx, true)
	}
	all := r.allAgents()
	byKey := map[string]sample.RelayAgent{}
	for _, a := range all {
		byKey[key(a)] = a
	}
	now := r.now()
	type wake struct {
		to   sample.RelayAgent
		k    string
		text string
		evs  []*Event
	}
	var wakes []wake
	r.mu.Lock()
	r.reapLocked(byKey, now)
	keys := make([]string, 0, len(r.mail))
	for k := range r.mail {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r.expireLocked(k, now)
		if r.waiters[k] != nil {
			continue
		}
		to, ok := byKey[k]
		if !ok || to.Reach == sample.ReachNone || to.InMode {
			continue
		}
		if to.Reach == sample.ReachWorkspace && to.State == sample.StateWorking {
			// Active Workspace turn will either pull via agent_wait or wake
			// immediately when its turn finishes.
			continue
		}
		due := false
		var evs []*Event
		for _, e := range r.mail[k] {
			if !e.offered.IsZero() && now.Sub(e.offered) >= WakeRetry {
				e.offered = time.Time{} // offered and never read: again
				e.wake = ""
			}
			if !e.offered.IsZero() {
				continue
			}
			// Idle Workspace threads cannot call agent_wait while parked, so
			// wake them immediately rather than waiting WakeAfter (I-2340).
			if e.wake == "" && ((to.Reach == sample.ReachWorkspace && to.State != sample.StateWorking) || now.Sub(e.at) >= WakeAfter) {
				due = true
			}
			evs = append(evs, e)
		}
		if !due {
			continue
		}
		wakes = append(wakes, wake{to: to, k: k, evs: evs, text: wakeText(evs)})
	}
	r.mu.Unlock()

	for _, w := range wakes {
		if w.to.Reach == sample.ReachWorkspace {
			sayID := "relay-wake-ws-" + newID()
			r.mu.Lock()
			for _, e := range w.evs {
				e.wake = sayID
				e.offered = now
			}
			r.mu.Unlock()

			req := buildWorkspaceWakeRequest(sayID, w.to, w.evs, w.text, now)
			wsRes, err := r.deliverWorkspace(ctx, req)
			if err != nil || wsRes.State == sample.SayWaiting {
				r.mu.Lock()
				for _, e := range w.evs {
					if e.wake == sayID {
						e.wake, e.offered = "", time.Time{}
					}
				}
				r.mu.Unlock()
				if err != nil {
					r.log.Info("relay wake not delivered", "event", "relay_wake", "to_id", w.to.ID, "outcome", AsRefusal(err).Code)
				}
				continue
			}
			r.mu.Lock()
			_, wokenBcast := r.takeOfferedLocked(w.k)
			r.fromBroadcast[w.k] = wokenBcast
			if p, ok := r.wsPeers[w.to.ThreadID]; ok {
				p.State = sample.StateWorking
				r.wsPeers[w.to.ThreadID] = p
			}
			r.mu.Unlock()
			for _, e := range w.evs {
				if e.Kind == KindMessage {
					r.emit(w.to, e.FromName)
					if e.MsgID != "" {
						r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: e.MsgID, RecipientID: w.to.ID, Status: "woke"})
					}
				} else if e.ReplyTo != "" {
					r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: e.ReplyTo, RecipientID: w.to.ID, Status: "woke"})
				}
			}
			r.log.Info("relay wake", "event", "relay_wake", "to_id", w.to.ID, "events", len(w.evs))
			continue
		}

		if w.to.Window != "" {
			if who, waiting := r.cfg.Source.PendingSayFrom(w.to.Window); waiting && who != WakeSender {
				continue // another sender's message waits; next pass
			}
		}
		window := w.to.Window
		if window == "" {
			window = w.to.ID
		}
		sayID := "relay-wake-" + newID()
		r.mu.Lock()
		r.wakes[sayID] = w.k
		for _, e := range w.evs {
			e.wake = sayID
		}
		r.mu.Unlock()
		_, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: sayID, Window: window, Text: w.text, Sender: WakeSender})
		if err != nil {
			r.SayDropped(sayID, "")
			r.log.Info("relay wake not delivered", "event", "relay_wake", "to_id", w.to.ID, "outcome", AsRefusal(err).Code)
			continue
		}
		for _, e := range w.evs {
			if e.Kind == KindMessage {
				r.emit(w.to, e.FromName)
				if e.MsgID != "" {
					r.emitFeedEvent(RelayFeedEvent{Type: "relay.delivery", ID: e.MsgID, RecipientID: w.to.ID, Status: "woke"})
				}
			}
		}
		r.log.Info("relay wake", "event", "relay_wake", "to_id", w.to.ID, "events", len(w.evs))
	}
}

func buildWorkspaceWakeRequest(sayID string, to sample.RelayAgent, evs []*Event, fallbackText string, now time.Time) WorkspaceDeliverRequest {
	req := WorkspaceDeliverRequest{
		SayID:         sayID,
		ThreadID:      to.ThreadID,
		FromID:        "relay",
		FromName:      WakeSender,
		FromLabel:     WakeSender,
		TargetCanSend: true,
		Text:          fallbackText,
		IsWake:        true,
		Timestamp:     now.UTC().Format(time.RFC3339),
	}
	if len(evs) == 1 {
		e := evs[0]
		req.WakeKind = e.Kind
		req.FromID = e.From
		req.FromName = e.fromShort
		if req.FromName == "" {
			req.FromName = e.FromName
		}
		req.FromLabel = e.FromName
		req.FromAgent = e.fromAgent
		req.FromThreadID = e.fromThreadID
		req.FromBranch = e.fromBranch
		req.MsgID = e.MsgID
		req.ReplyTo = e.ReplyTo
		req.BroadcastID = e.BroadcastID
		req.IsBroadcast = e.IsBroadcast
		if e.Kind == KindMessage {
			req.Text = e.Text
			req.IsWake = false
		}
	}
	return req
}

// reapLocked removes expired budgets and stale session state so immutable tmux
// window IDs ("@1", "@2", ...) never accumulate unboundedly across long
// uptimes, while preserving budgets, unread mail, arms, and subscriptions
// across transient watcher misses such as a renamed window running a
// foreground command or focusing a split shell pane (ENG-319). Caller holds
// r.mu.
func (r *Relay) reapLocked(byKey map[string]sample.RelayAgent, now time.Time) {
	live := func(k string) bool { _, ok := byKey[k]; return ok }
	for k, a := range byKey {
		if p, ok := r.names[k]; ok {
			p.label = label(a)
			p.id = a.ID
			p.window = name(a)
			p.seen = now
			r.names[k] = p
		}
	}
	stale := func(k string) bool {
		if live(k) {
			return false
		}
		p, ok := r.names[k]
		return !ok || now.Sub(p.seen) >= EventTTL
	}

	// sends, pairs, arms, and mail are governed strictly by their own TTLs,
	// never wiped on a single !live(k) tick.
	for k, as := range r.arms {
		kept := as[:0]
		for _, a := range as {
			if now.Sub(a.at) <= ArmTTL {
				kept = append(kept, a)
			}
		}
		if len(kept) == 0 {
			delete(r.arms, k)
		} else {
			r.arms[k] = kept
		}
	}
	for k, ts := range r.sends {
		ts = prune(ts, now, time.Minute)
		if len(ts) == 0 {
			delete(r.sends, k)
		} else {
			r.sends[k] = ts
		}
	}
	for pk, ts := range r.pairs {
		ts = prune(ts, now, time.Hour)
		if len(ts) == 0 {
			delete(r.pairs, pk)
		} else {
			r.pairs[pk] = ts
		}
	}
	for pk, ts := range r.pairBurst {
		ts = prune(ts, now, PairBurstWindow)
		if len(ts) == 0 {
			delete(r.pairBurst, pk)
		} else {
			r.pairBurst[pk] = ts
		}
	}
	r.machineSends = prune(r.machineSends, now, time.Hour)
	r.broadcasts = prune(r.broadcasts, now, time.Hour)
	for k, ts := range r.spawnSender {
		ts = prune(ts, now, time.Minute)
		if len(ts) == 0 {
			delete(r.spawnSender, k)
		} else {
			r.spawnSender[k] = ts
		}
	}
	r.spawnGlobal = prune(r.spawnGlobal, now, time.Hour)
	r.pruneSpawnIDsLocked(now)
	for k := range r.mail {
		r.expireLocked(k, now)
	}

	// spawnDepth, fromBroadcast, and subs have no intrinsic timestamp; reap
	// them only after the session has stayed absent past EventTTL (or cap
	// non-live entries at IDsKept under rapid window churn).
	for k := range r.spawnDepth {
		if stale(k) {
			delete(r.spawnDepth, k)
		}
	}
	if len(r.spawnDepth) > IDsKept {
		r.capStaleKeysLocked(byKey, func(k string) bool { _, ok := r.spawnDepth[k]; return ok }, func(k string) { delete(r.spawnDepth, k) }, len(r.spawnDepth)-IDsKept)
	}
	for k := range r.fromBroadcast {
		if stale(k) {
			delete(r.fromBroadcast, k)
		}
	}
	if len(r.fromBroadcast) > IDsKept {
		r.capStaleKeysLocked(byKey, func(k string) bool { _, ok := r.fromBroadcast[k]; return ok }, func(k string) { delete(r.fromBroadcast, k) }, len(r.fromBroadcast)-IDsKept)
	}
	for k, ss := range r.subs {
		if len(ss) == 0 || stale(k) {
			delete(r.subs, k)
		}
	}
	if len(r.subs) > IDsKept {
		r.capStaleKeysLocked(byKey, func(k string) bool { _, ok := r.subs[k]; return ok }, func(k string) { delete(r.subs, k) }, len(r.subs)-IDsKept)
	}

	// Keep r.names for live sessions, referenced keys, and recently exited
	// peers (up to EventTTL, hard-capped at IDsKept under rapid churn).
	ref := make(map[string]bool, len(byKey))
	for k := range byKey {
		ref[k] = true
	}
	for k := range r.spawnDepth {
		ref[k] = true
	}
	for k := range r.mail {
		ref[k] = true
	}
	for k := range r.outbox {
		ref[k] = true
	}
	for _, p := range r.pends {
		ref[p.from] = true
		ref[p.to] = true
	}
	for k, ss := range r.subs {
		ref[k] = true
		for _, s := range ss {
			ref[s.key] = true
		}
	}
	for k, as := range r.arms {
		ref[k] = true
		for _, a := range as {
			ref[a.sub] = true
		}
	}
	for k := range r.waiters {
		ref[k] = true
	}
	for k, p := range r.names {
		if !ref[k] && now.Sub(p.seen) >= EventTTL {
			delete(r.names, k)
		}
	}
	if len(r.names) > IDsKept {
		type staleName struct {
			k    string
			seen time.Time
		}
		var cand []staleName
		for k, p := range r.names {
			if !ref[k] {
				cand = append(cand, staleName{k: k, seen: p.seen})
			}
		}
		sort.Slice(cand, func(i, j int) bool { return cand[i].seen.Before(cand[j].seen) })
		for _, c := range cand {
			if len(r.names) <= IDsKept {
				break
			}
			delete(r.names, c.k)
		}
	}
}

// capStaleKeysLocked evicts up to excess non-live keys ordered oldest-seen
// first so extreme window churn within EventTTL cannot grow hops or subs
// unboundedly. Caller holds r.mu.
func (r *Relay) capStaleKeysLocked(byKey map[string]sample.RelayAgent, has func(string) bool, del func(string), excess int) {
	if excess <= 0 {
		return
	}
	type staleKey struct {
		k    string
		seen time.Time
	}
	var cand []staleKey
	for k, p := range r.names {
		if _, live := byKey[k]; !live && has(k) {
			cand = append(cand, staleKey{k: k, seen: p.seen})
		}
	}
	sort.Slice(cand, func(i, j int) bool { return cand[i].seen.Before(cand[j].seen) })
	for i := 0; i < len(cand) && i < excess; i++ {
		del(cand[i].k)
	}
}

// wakeText is the events as one message, under say's cap with its
// prefix: a line each, summaries cut to share what is left.
func wakeText(evs []*Event) string {
	budget := sample.SayTextCap - len("[from "+WakeSender+"] ") - 64
	per := budget / max(1, len(evs))
	var b strings.Builder
	for _, e := range evs {
		line := e.FromName + " "
		switch e.Kind {
		case KindMessage:
			if e.ReplyTo != "" {
				line += "[reply_to " + short(e.ReplyTo) + "] "
			}
			if e.MsgID != "" {
				line += "(msg " + short(e.MsgID) + ") "
			}
			line += "says: " + e.Text
		case KindTurnEnded:
			line += "finished its turn: " + e.Summary
		case KindNeedsInput:
			line += "needs input: " + e.Summary
		case KindError:
			line += "stopped with an error: " + e.Summary
		case KindQuestion:
			line += "is asking its user: " + e.Summary
		case KindNotDelivered:
			line += "did not get your message: " + e.Message
		}
		b.WriteString(truncate(line, per))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
