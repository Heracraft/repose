package workspace

import "strings"

// Canonical workspace API types matching apps/web/src/lib/workspace/types.ts verbatim.

type GuestState string

const (
	StateCreating   GuestState = "creating"
	StateBuilding   GuestState = "building"
	StateStarting   GuestState = "starting"
	StateRunning    GuestState = "running"
	StateStopping   GuestState = "stopping"
	StateStopped    GuestState = "stopped"
	StateRestoring  GuestState = "restoring"
	StateDestroying GuestState = "destroying"
	StateDestroyed  GuestState = "destroyed"
	StateError      GuestState = "error"
)

type RestTier string

const (
	RestPaused RestTier = "paused"
	RestFrozen RestTier = "frozen"
)

type AgentKind string

const (
	AgentClaude   AgentKind = "claude"
	AgentCodex    AgentKind = "codex"
	AgentOpenCode AgentKind = "opencode"
	AgentGemini   AgentKind = "gemini"
	AgentAgy      AgentKind = "agy"
	AgentPi       AgentKind = "pi"
)

func isValidAgentKind(a AgentKind) bool {
	switch a {
	case AgentClaude, AgentCodex, AgentOpenCode, AgentGemini, AgentAgy, AgentPi:
		return true
	default:
		return false
	}
}

type AccessMode string

const (
	AccessSupervised AccessMode = "supervised"
	AccessFull       AccessMode = "full"
	AccessPlan       AccessMode = "plan"
)

type EffortLevel string

const (
	EffortNone   EffortLevel = ""
	EffortLow    EffortLevel = "low"
	EffortMedium EffortLevel = "medium"
	EffortHigh   EffortLevel = "high"
	EffortXHigh  EffortLevel = "xhigh"
	EffortMax    EffortLevel = "max"
)

func normalizeEffort(e EffortLevel) EffortLevel {
	switch strings.ToLower(strings.TrimSpace(string(e))) {
	case "low":
		return EffortLow
	case "medium", "med":
		return EffortMedium
	case "high":
		return EffortHigh
	case "xhigh", "extra_high", "extra-high", "extra high":
		return EffortXHigh
	case "max":
		return EffortMax
	default:
		return EffortNone
	}
}

type ThreadBucket string

const (
	BucketNeedsYou ThreadBucket = "needs_you"
	BucketActive   ThreadBucket = "active"
	BucketReady    ThreadBucket = "ready"
	BucketSettled  ThreadBucket = "settled"
)

type MachineResting struct {
	Since string   `json:"since"`
	Tier  RestTier `json:"tier"`
}

type Machine struct {
	Slug             string          `json:"slug"`
	Name             string          `json:"name"`
	State            GuestState      `json:"state"`
	Resting          *MachineResting `json:"resting,omitempty"`
	Size             string          `json:"size"`
	HostName         string          `json:"host_name,omitempty"`
	IsLocal          bool            `json:"is_local"`
	MemoryMB         int             `json:"memory_mb"`
	MemoryUsedMB     int             `json:"memory_used_mb"`
	DiskGB           float64         `json:"disk_gb"`
	DiskUsedGB       float64         `json:"disk_used_gb"`
	KeepAwake        bool            `json:"keep_awake"`
	NotifyWhenAway   bool            `json:"notify_when_away,omitempty"`
	DefaultRepo      string          `json:"default_repo"`
	ActivePorts      int             `json:"active_ports"`
	PendingApprovals int             `json:"pending_approvals"`
	ActiveThreads    int             `json:"active_threads"`
}

type TriggerOrigin struct {
	Kind           string `json:"kind"`
	Route          string `json:"route"`
	TriggerName    string `json:"trigger_name"`
	ReceivedAt     string `json:"received_at"`
	WakeMs         int64  `json:"wake_ms,omitempty"`
	StatusCode     int    `json:"status_code"`
	PayloadPreview string `json:"payload_preview"`
}

type ThreadSummary struct {
	ID                string       `json:"id"`
	ParentThreadID    string       `json:"parent_thread_id,omitempty"`
	IsSubagent        bool         `json:"is_subagent,omitempty"`
	SubagentRole      string       `json:"subagent_role,omitempty"`
	Machine           string       `json:"machine"`
	Title             string       `json:"title"`
	Agent             AgentKind    `json:"agent"`
	Model             string       `json:"model"`
	Effort            EffortLevel  `json:"effort,omitempty"`
	Worktree          string       `json:"worktree"`
	Branch            string       `json:"branch"`
	AccessMode        AccessMode   `json:"access_mode"`
	Bucket            ThreadBucket `json:"bucket"`
	Status            string       `json:"status"`
	StatusLine        string       `json:"status_line,omitempty"`
	WaitingBackground bool         `json:"waiting_background,omitempty"`
	Pinned            bool         `json:"pinned"`
	Subscribed        bool         `json:"subscribed,omitempty"`
	Settled           bool         `json:"settled"`
	// SpawnedBy is the thread whose agent started this one, by thread id
	// (thr-...). An agent outside Workspace, in a tmux pane, has no thread: its
	// relay peer id stands there. Empty on a thread a person started. The
	// spawn caps count it (I-2632), and a goal finds its workers by it (I-2650).
	SpawnedBy     string         `json:"spawned_by,omitempty"`
	TriggerOrigin *TriggerOrigin `json:"trigger_origin,omitempty"`
	DiffAdditions int            `json:"diff_additions"`
	DiffDeletions int            `json:"diff_deletions"`
	TurnCount     int            `json:"turn_count"`
	ContextTokens int64          `json:"context_tokens"`
	OutputTokens  int64          `json:"output_tokens"`
	// These four are always sent: 0 or false means the agent has not said or
	// cannot, a missing field means an older daemon
	// (docs/interfaces/workspace-compaction.md).
	ContextWindow int64 `json:"context_window"`
	AutoCompactAt int64 `json:"auto_compact_at"`
	CanCompact    bool  `json:"can_compact"`
	CompactFocus  bool  `json:"compact_focus"`
	// Usage is the agent's account usage as it last said, fullest first.
	Usage []UsageWindow `json:"usage,omitempty"`
	// Hold is set while a usage limit keeps the thread waiting
	// (docs/interfaces/workspace-usage-limits.md).
	Hold *UsageHold `json:"hold,omitempty"`
	// GoalLead is the lead of the goal the thread belongs to, its own id on
	// the lead. GoalHold is "paused" or "reserve" while a turn waits at the
	// goal's gate (docs/interfaces/workspace-goals.md).
	GoalLead  string `json:"goal_lead,omitempty"`
	GoalHold  string `json:"goal_hold,omitempty"`
	UpdatedAt string `json:"updated_at"`
	// CreatedAt, UnsettledAt and RailPosition place the thread in the
	// Workspace rail; agent activity never changes them (DECISIONS I-2621).
	CreatedAt    string  `json:"created_at,omitempty"`
	UnsettledAt  string  `json:"unsettled_at,omitempty"`
	RailPosition float64 `json:"rail_position,omitempty"`
	// DeskItems is what agents put beside this thread for the person, kept
	// with the thread; DeskUnseen counts those the person has not opened
	// (docs/interfaces/workspace-attention.md). A page reads the items from
	// GET .../desk, where a child thread sees only its own.
	DeskItems  []DeskItem `json:"desk_items,omitempty"`
	DeskUnseen int        `json:"desk_unseen,omitempty"`
	// Outcome says how the last turn ended: "ok", or "failed" when the turn
	// errored or its last command ended in an error. Empty while a turn runs
	// and after one the person stopped. Handoff is the one line a tab shows
	// for the thread (docs/interfaces/workspace-attention.md). Never log it.
	Outcome string   `json:"outcome,omitempty"`
	Handoff *Handoff `json:"handoff,omitempty"`
}

// Handoff is one line about where a thread stands: the agent's own, written
// with `repose-workspace handoff`, or the first sentence of its last reply.
// A stored Handoff is never changed in place: a new one replaces it.
type Handoff struct {
	Line   string `json:"line"`
	Needs  string `json:"needs,omitempty"` // answer | review | nothing
	Source string `json:"source"`          // agent | reply
	At     string `json:"at"`
	TurnID string `json:"turn_id,omitempty"`
}

type ToolStep struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"` // read | edit | write | bash | search | browser | grant | think | subagent | other
	Label          string     `json:"label"`
	Summary        string     `json:"summary,omitempty"`
	Command        string     `json:"command,omitempty"`
	Detail         string     `json:"detail,omitempty"`
	FilePath       string     `json:"file_path,omitempty"`
	StartLine      int        `json:"start_line,omitempty"`
	EndLine        int        `json:"end_line,omitempty"`
	OldString      string     `json:"old_string,omitempty"`
	NewString      string     `json:"new_string,omitempty"`
	Output         string     `json:"output,omitempty"`
	ExitCode       *int       `json:"exit_code,omitempty"`
	ErrorMsg       string     `json:"error_msg,omitempty"`
	Status         string     `json:"status"`
	DurationMs     int64      `json:"duration_ms,omitempty"`
	SubagentID     string     `json:"subagent_id,omitempty"`
	SubagentRole   string     `json:"subagent_role,omitempty"`
	SubagentStatus string     `json:"subagent_status,omitempty"`
	Substeps       []ToolStep `json:"substeps,omitempty"`
	// ByUser marks a `!` command the person ran while the agent worked: it is a
	// step of the running turn, and no tool of the agent's.
	ByUser bool `json:"by_user,omitempty"`
	// Compaction is set on a step whose Kind is "compaction"
	// (docs/interfaces/workspace-compaction.md).
	Compaction *Compaction `json:"compaction,omitempty"`
	// Omitted is only on a step of a light view, whose long text stayed behind
	// (docs/interfaces/workspace-thread-open.md). It is never saved.
	Omitted *OmittedText `json:"omitted,omitempty"`
}

// CompactionState is where a context compaction stands.
type CompactionState string

const (
	CompactionRunning CompactionState = "running"
	CompactionDone    CompactionState = "done"
	CompactionFailed  CompactionState = "failed"
	CompactionStopped CompactionState = "stopped"
)

// Compaction describes one context compaction. The contract, field by field,
// is docs/interfaces/workspace-compaction.md. Summary quotes the person's
// conversation: never log it.
type Compaction struct {
	State        CompactionState `json:"state"`
	Trigger      string          `json:"trigger"` // manual | auto
	Focus        string          `json:"focus,omitempty"`
	StartedAt    string          `json:"started_at"`
	DurationMs   int64           `json:"duration_ms,omitempty"`
	BeforeTokens int64           `json:"before_tokens,omitempty"`
	AfterTokens  int64           `json:"after_tokens,omitempty"`
	Summary      string          `json:"summary,omitempty"`
	Error        string          `json:"error,omitempty"`
}

// TurnBlock records the chronological interleaving of assistant prose, tool
// steps, and mid-turn approval/question cards within a single turn. Step and
// approval blocks reference Turn.Steps / Turn.Approvals by ID so live updates
// never duplicate payloads across REST, SSE, or disk persistence.
type TurnBlock struct {
	Kind       string `json:"kind"` // "text" | "step" | "approval"
	Text       string `json:"text,omitempty"`
	StepID     string `json:"step_id,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
}

// PeerOrigin records structured provenance for a Workspace turn initiated by
// another agent through the local agent relay (DECISIONS I-2340, I-2342).
// Stored on Turn so the UI renders PeerMessageCard cleanly without scraping
// protocol headers out of Prompt.
type PeerOrigin struct {
	FromID       string    `json:"from_id"`
	FromName     string    `json:"from_name"`
	FromLabel    string    `json:"from_label,omitempty"`
	FromAgent    AgentKind `json:"from_agent,omitempty"`
	FromThreadID string    `json:"from_thread_id,omitempty"`
	FromBranch   string    `json:"from_branch,omitempty"`
	MsgID        string    `json:"msg_id,omitempty"`
	ReplyTo      string    `json:"reply_to,omitempty"`
	BroadcastID  string    `json:"broadcast_id,omitempty"`
	IsBroadcast  bool      `json:"is_broadcast,omitempty"`
	ToAll        bool      `json:"to_all,omitempty"`
	Recipients   []string  `json:"recipients,omitempty"`
	IsSpawn      bool      `json:"is_spawn,omitempty"`
	IsWake       bool      `json:"is_wake,omitempty"`
	WakeKind     string    `json:"wake_kind,omitempty"`
	ReceivedAt   string    `json:"received_at,omitempty"`
}

type Turn struct {
	ID            string            `json:"id"`
	Index         int               `json:"index"`
	Prompt        string            `json:"prompt"`
	SystemNote    string            `json:"system_note,omitempty"`
	PeerOrigin    *PeerOrigin       `json:"peer_origin,omitempty"`
	CreatedAt     string            `json:"created_at"`
	DurationMs    int64             `json:"duration_ms,omitempty"`
	Steps         []ToolStep        `json:"steps"`
	Blocks        []TurnBlock       `json:"blocks,omitempty"`
	AssistantMD   string            `json:"assistant_md"`
	Streaming     bool              `json:"streaming"`
	EditedFiles   []string          `json:"edited_files"`
	Attachments   []AttachmentRef   `json:"attachments,omitempty"`
	AccessMode    AccessMode        `json:"access_mode,omitempty"`
	PlanReady     bool              `json:"plan_ready,omitempty"`
	PlanApproved  bool              `json:"plan_approved,omitempty"`
	ContextTokens int64             `json:"context_tokens"`
	OutputTokens  int64             `json:"output_tokens"`
	ExecutedModel string            `json:"executed_model,omitempty"`
	Agent         AgentKind         `json:"agent,omitempty"`
	Approval      *PendingApproval  `json:"approval,omitempty"`
	Approvals     []PendingApproval `json:"approvals,omitempty"`
	// ErrorCode names why the turn failed, when Workspace can act on it:
	// "not_logged_in" (docs/interfaces/workspace-agent-logins.md) or
	// "usage_limit" (docs/interfaces/workspace-usage-limits.md).
	ErrorCode string `json:"error_code,omitempty"`
	// Limit is set with ErrorCode "usage_limit"
	// (docs/interfaces/workspace-usage-limits.md).
	Limit *UsageLimit `json:"limit,omitempty"`
}

type QueuedMessage struct {
	ID             string          `json:"id"`
	Text           string          `json:"text"`
	Mentions       []string        `json:"mentions,omitempty"`
	Effort         EffortLevel     `json:"effort,omitempty"`
	Attachments    []AttachmentRef `json:"attachments,omitempty"`
	PeerOrigin     *PeerOrigin     `json:"peer_origin,omitempty"`
	Steer          bool            `json:"steer,omitempty"` // goes into the running turn as soon as the agent can take it
	WaitForTurnEnd bool            `json:"wait_for_turn_end,omitempty"`
	CreatedAt      string          `json:"created_at"`
}

type ThreadDetail struct {
	ThreadSummary
	Turns            []Turn            `json:"turns"`
	Queue            []QueuedMessage   `json:"queue"`
	PendingApprovals []PendingApproval `json:"pending_approvals"`
}

// ThreadDeltaPatch carries O(1) incremental thread state for single-turn or
// queue mutations so long threads never serialize full history on every prompt
// send, turn completion, cancel, or queue update.
type ThreadDeltaPatch struct {
	Turn             *Turn             `json:"turn,omitempty"`
	Queue            []QueuedMessage   `json:"queue"`
	PendingApprovals []PendingApproval `json:"pending_approvals"`
}

// ThreadPatchedEvent is broadcast as a `thread.updated` SSE payload for
// single-turn / queue mutations. Older clients ignore `patch` and refresh via
// summary; updated clients apply `patch` in O(1) without refetching the thread.
type ThreadPatchedEvent struct {
	ThreadSummary
	Patch *ThreadDeltaPatch `json:"patch"`
}

// CompactMutationResponse is returned by thread mutation HTTP endpoints when
// the caller requests `?view=delta`.
type CompactMutationResponse struct {
	Summary ThreadSummary `json:"summary"`
	Turn    *Turn         `json:"turn,omitempty"`
	// TurnID and Step are one step that a turn got while its agent writes. The whole
	// turn in Turn would race the agent's words, which go out one by one.
	TurnID           string            `json:"turn_id,omitempty"`
	Step             *ToolStep         `json:"step,omitempty"`
	Queue            []QueuedMessage   `json:"queue"`
	PendingApprovals []PendingApproval `json:"pending_approvals"`
}

type QuestionOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type QuestionItem struct {
	ID          string           `json:"id"`
	Header      string           `json:"header,omitempty"`
	Question    string           `json:"question"`
	MultiSelect bool             `json:"multi_select,omitempty"`
	Options     []QuestionOption `json:"options,omitempty"`
	AllowOther  bool             `json:"allow_other,omitempty"`
	Required    bool             `json:"required,omitempty"`
}

type QuestionAnswer struct {
	Selected  []string `json:"selected,omitempty"`
	OtherText string   `json:"other_text,omitempty"`
}

type PendingApproval struct {
	ID               string                    `json:"id"`
	Machine          string                    `json:"machine"`
	ThreadID         string                    `json:"thread_id"`
	SubagentThreadID string                    `json:"subagent_thread_id,omitempty"`
	SubagentTitle    string                    `json:"subagent_title,omitempty"`
	SubagentRole     string                    `json:"subagent_role,omitempty"`
	ParentManaged    bool                      `json:"parent_managed,omitempty"`
	ApproverThreadID string                    `json:"approver_thread_id,omitempty"`
	Kind             string                    `json:"kind"`
	Connector        string                    `json:"connector,omitempty"`
	ProviderKind     string                    `json:"provider_kind,omitempty"`
	Scope            string                    `json:"scope,omitempty"`
	ScopeDescription string                    `json:"scope_description,omitempty"`
	DurationS        int                       `json:"duration_s,omitempty"`
	ToolName         string                    `json:"tool_name,omitempty"`
	ToolPattern      string                    `json:"tool_pattern,omitempty"`
	Command          string                    `json:"command,omitempty"`
	Options          []string                  `json:"options,omitempty"`
	Questions        []QuestionItem            `json:"questions,omitempty"`
	Answers          map[string]QuestionAnswer `json:"answers,omitempty"`
	Agent            string                    `json:"agent,omitempty"`
	Window           string                    `json:"window,omitempty"`
	Answer           string                    `json:"answer,omitempty"`
	Reason           string                    `json:"reason"`
	ConfirmWebOnly   bool                      `json:"confirm_web_only,omitempty"`
	DecisionScope    string                    `json:"decision_scope,omitempty"`
	Status           string                    `json:"status"`
	CreatedAt        string                    `json:"created_at"`
	// Cwd and Branch are the asking thread's folder and branch. GroupKey is
	// the same for two requests only when kind, tool, folder, branch and the
	// whole tool input are the same. Cwd is the tenant's: never log it.
	Cwd      string `json:"cwd,omitempty"`
	Branch   string `json:"branch,omitempty"`
	GroupKey string `json:"group_key,omitempty"`
}

type ConnectorScope struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ConnectorGrant struct {
	ID              string           `json:"id"`
	Connector       string           `json:"connector"`
	Kind            string           `json:"kind"`
	Health          string           `json:"health"`
	Status          string           `json:"status"`
	Scope           string           `json:"scope,omitempty"`
	AvailableScopes []ConnectorScope `json:"available_scopes"`
	ExpiresAt       string           `json:"expires_at,omitempty"`
	Standing        bool             `json:"standing,omitempty"`
}

type MCPServerStatus struct {
	Name          string      `json:"name"`
	Status        string      `json:"status"`
	Connector     string      `json:"connector,omitempty"`
	Agents        []AgentKind `json:"agents"`
	MissingSecret string      `json:"missing_secret,omitempty"`
	Note          string      `json:"note,omitempty"`
}

type WebhookRoute struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	URL            string `json:"url"`
	TargetPort     int    `json:"target_port"`
	AllowStart     bool   `json:"allow_start"`
	LastDeliveryAt string `json:"last_delivery_at,omitempty"`
	LastStatus     int    `json:"last_status,omitempty"`
}

type TriggerDef struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Kind    string      `json:"kind"`
	Spec    string      `json:"spec"`
	Agent   AgentKind   `json:"agent"`
	Model   string      `json:"model,omitempty"`
	Prompt  string      `json:"prompt,omitempty"`
	Enabled bool        `json:"enabled"`
	LastRun *TriggerRun `json:"last_run,omitempty"`
}

type TriggerRun struct {
	ID          string `json:"id"`
	TriggerID   string `json:"trigger_id"`
	TriggerName string `json:"trigger_name"`
	Status      string `json:"status"`
	StartedAt   string `json:"started_at"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	WakeMs      int64  `json:"wake_ms,omitempty"`
	ThreadID    string `json:"thread_id,omitempty"`
}

type Snapshot struct {
	ID        string  `json:"id"`
	Label     string  `json:"label"`
	Kind      string  `json:"kind"`
	SizeMB    float64 `json:"size_mb"`
	CreatedAt string  `json:"created_at"`
}

type MachineGovernance struct {
	Machine                  string            `json:"machine"`
	Connectors               []ConnectorGrant  `json:"connectors"`
	PendingApprovals         []PendingApproval `json:"pending_approvals"`
	MCPServers               []MCPServerStatus `json:"mcp_servers"`
	Webhooks                 []WebhookRoute    `json:"webhooks"`
	Triggers                 []TriggerDef      `json:"triggers"`
	TriggerRuns              []TriggerRun      `json:"trigger_runs"`
	Snapshots                []Snapshot        `json:"snapshots"`
	NotifyWhenAway           bool              `json:"notify_when_away"`
	NotifyChannelsConfigured bool              `json:"notify_channels_configured"`
}

type Worktree struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Branch     string `json:"branch"`
	IsPrimary  bool   `json:"is_primary"`
	DirtyCount int    `json:"dirty_count"`
}

type GitFileChange struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Staged    bool   `json:"staged"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type GitState struct {
	Worktrees      []Worktree      `json:"worktrees"`
	ActiveWorktree string          `json:"active_worktree"`
	Files          []GitFileChange `json:"files"`
	TrackedCount   int             `json:"tracked_count"`
	UntrackedCount int             `json:"untracked_count"`
	Ahead          int             `json:"ahead"`
	Behind         int             `json:"behind"`
}

type GitDiffResponse struct {
	Path       string `json:"path"`
	OldContent string `json:"old_content"`
	NewContent string `json:"new_content"`
	Unified    string `json:"unified"`
	Binary     bool   `json:"binary"`
	Truncated  bool   `json:"truncated"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
}

type GitCommitResponse struct {
	SHA     string `json:"sha"`
	Summary string `json:"summary"`
}

type ListeningPort struct {
	Port        int       `json:"port"`
	Host        string    `json:"host"`
	PID         int       `json:"pid"`
	Process     string    `json:"process"`
	Title       string    `json:"title,omitempty"`
	Framework   string    `json:"framework,omitempty"`
	TmuxWindow  string    `json:"tmux_window,omitempty"`
	TerminalID  string    `json:"terminal_id,omitempty"` // the TerminalWindow it was started in
	Agent       AgentKind `json:"agent,omitempty"`
	ThreadID    string    `json:"thread_id,omitempty"`
	ThreadTitle string    `json:"thread_title,omitempty"`
	Scope       string    `json:"scope,omitempty"`
	CanStop     bool      `json:"can_stop,omitempty"`
	HTTPOK      bool      `json:"http_ok"`
}

type PreviewMintResponse struct {
	URL       string `json:"url"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

type BrowserTab struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

type BrowserTabsResponse struct {
	Available    bool         `json:"available"`
	BridgeActive bool         `json:"bridge_active"`
	Reason       string       `json:"reason,omitempty"`
	Tabs         []BrowserTab `json:"tabs"`
}

// BrowserStatusResponse reports whether the guest's headed browser is currently
// running without triggering socket activation on port 9224 (DECISIONS I-2770).
type BrowserStatusResponse struct {
	Available    bool   `json:"available"`
	Running      bool   `json:"running"`
	BridgeActive bool   `json:"bridge_active"`
	Reason       string `json:"reason,omitempty"`
}

type TerminalWindow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	CWD     string `json:"cwd"`
	Command string `json:"command"`
	Active  bool   `json:"active"`
	// Running says that a program has the terminal, and not its shell.
	Running bool `json:"running,omitempty"`
	// ScriptID names the saved script this window was opened for.
	ScriptID string `json:"script_id,omitempty"`
}

type AgentModelOption struct {
	ID             string        `json:"id"`
	Label          string        `json:"label"`
	Provider       string        `json:"provider,omitempty"`
	Section        string        `json:"section,omitempty"` // e.g. "main" | "overflow"
	EffortLevels   []EffortLevel `json:"effort_levels,omitempty"`
	DefaultEffort  EffortLevel   `json:"default_effort,omitempty"`
	SupportsImages bool          `json:"supports_images,omitempty"`
	// noEffort records an explicit "thinking: none" catalog entry so fallback
	// capability defaults do not invent effort levels for non-thinking models.
	noEffort bool
}

// ModelOption is an alias for AgentModelOption.
type ModelOption = AgentModelOption

// VersionGatedModel describes a model omitted from Models because the
// installed CLI binary is below MinVersion (DECISIONS I-2776, I-2813).
type VersionGatedModel struct {
	ID         string `json:"id"`
	Label      string `json:"label,omitempty"`
	MinVersion string `json:"min_version"`
}

type AgentOption struct {
	Kind             AgentKind           `json:"kind"`
	Label            string              `json:"label"`
	Installed        bool                `json:"installed"`
	Degraded         bool                `json:"degraded,omitempty"`
	Models           []AgentModelOption  `json:"models"`
	DefaultModel     string              `json:"default_model"`
	InstalledVersion string              `json:"installed_version,omitempty"`
	VersionGated     []VersionGatedModel `json:"version_gated,omitempty"`
}

type HealthResponse struct {
	OK            bool   `json:"ok"`
	Mode          string `json:"mode"`
	Version       string `json:"version"`
	LocalMachine  string `json:"local_machine"`
	PreviewOrigin string `json:"preview_origin"`
	ActiveTurns   int    `json:"active_turns"`
	AgyACPActive  bool   `json:"agy_acp_active"`
	SSEClients    int    `json:"sse_clients"`
	// PTYSessions counts open terminal WebSockets and live agent login panes.
	// guestd reads it to defer a hot-swap (SwapWorkspaceBinary), and a guestd
	// older than agent logins knows no other field for them.
	PTYSessions         int64 `json:"pty_sessions"`
	AgentLogins         int   `json:"agent_logins"`
	BrowserSessions     int64 `json:"browser_sessions"`
	Draining            bool  `json:"draining"`
	SupportsDrainSignal bool  `json:"supports_drain_signal"`
	// Handover says that agents outlive this daemon, and HandoverBlockedBy names
	// what a restart would cut all the same, "" when nothing. HandoverWaitS is
	// the longest that can last, 0 when nobody can say
	// (docs/interfaces/guest-layer.md, "Busy").
	Handover          bool   `json:"handover"`
	HandoverBlockedBy string `json:"handover_blocked_by"`
	HandoverWaitS     int    `json:"handover_wait_s,omitempty"`
	// Features are words for what this daemon can do beyond its first version.
	// The page asks for a word before it calls a route that came later
	// (docs/interfaces/guest-conventions.md, "Workspace daemon").
	Features []string `json:"features"`
}

// daemonFeatures grows with each group of routes that a page may call. A word
// is never taken back while a page in use asks for it.
var daemonFeatures = []string{"agent_logins", "attention", "batch", "desk", "goals", "handoff", "scripts", "stop_port", "usage"}

type FleetResponse struct {
	Machines      []Machine `json:"machines"`
	NeedsYouCount int       `json:"needs_you_count"`
	ActiveCount   int       `json:"active_count"`
}

type AttachmentRef struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	Kind       string `json:"kind,omitempty"`
	Path       string `json:"path,omitempty"`
	MIME       string `json:"mime,omitempty"`
	Size       int64  `json:"size,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	IsImage    bool   `json:"is_image,omitempty"`
	PreviewURL string `json:"preview_url,omitempty"`
	URL        string `json:"url,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	DataURL    string `json:"data_url,omitempty"`
}

type WorkspaceEvent struct {
	Type         string    `json:"type"`
	Machine      string    `json:"machine,omitempty"`
	ThreadID     string    `json:"thread_id,omitempty"`
	TurnID       string    `json:"turn_id,omitempty"`
	Delta        string    `json:"delta,omitempty"`
	Step         *ToolStep `json:"step,omitempty"`
	StepID       string    `json:"step_id,omitempty"`
	StepDelta    string    `json:"step_delta,omitempty"`
	ParentStepID string    `json:"parent_step_id,omitempty"`
	Payload      any       `json:"payload,omitempty"`
}

// ---------- Request Payloads ----------

type CreateMachineRequest struct {
	Name string `json:"name"`
	Size string `json:"size,omitempty"`
	Repo string `json:"repo,omitempty"`
}

type LifecycleRequest struct {
	Action    string `json:"action"`
	KeepAwake *bool  `json:"keep_awake,omitempty"`
}

type CreateThreadRequest struct {
	Title          string          `json:"title,omitempty"`
	ParentThreadID string          `json:"parent_thread_id,omitempty"`
	IsSubagent     bool            `json:"is_subagent,omitempty"`
	SubagentRole   string          `json:"subagent_role,omitempty"`
	Agent          AgentKind       `json:"agent"`
	Model          string          `json:"model"`
	Effort         EffortLevel     `json:"effort,omitempty"`
	Worktree       string          `json:"worktree,omitempty"`
	AccessMode     AccessMode      `json:"access_mode,omitempty"`
	Prompt         string          `json:"prompt,omitempty"`
	Mentions       []string        `json:"mentions,omitempty"`
	Attachments    []AttachmentRef `json:"attachments,omitempty"`
	// SpawnedBy is set only by the internal relay bridge (never trusted from
	// browser HTTP callers) so delegate_task can bound agent-spawned threads
	// independently of user-created sidebar threads (I-2632). It is the
	// caller's thread id, or its relay peer id when the caller has no thread.
	SpawnedBy string `json:"-"`
}

// BatchThreadsRequest mutates multiple threads in one coalesced request (I-2632).
type BatchThreadsRequest struct {
	Action    string   `json:"action"` // settle | reopen | delete
	ThreadIDs []string `json:"thread_ids"`
}

type BatchThreadFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

type BatchThreadsResponse struct {
	Succeeded []string             `json:"succeeded"`
	Failed    []BatchThreadFailure `json:"failed,omitempty"`
}

// SettleSubagentsRequest settles one finished subagent (by thread_id or ws- peer id)
// or all finished idle subagents tucked under a parent thread.
type SettleSubagentsRequest struct {
	ThreadID string `json:"thread_id,omitempty"`
	All      bool   `json:"all,omitempty"`
}

type SettleSubagentsResponse struct {
	Settled        []string `json:"settled"`
	SkippedWorking []string `json:"skipped_working,omitempty"`
}

type ForkThreadRequest struct {
	TurnIndex *int   `json:"turn_index,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
}

type SendMessageRequest struct {
	Text           string          `json:"text"`
	Mode           string          `json:"mode"`
	SteerOrQueue   bool            `json:"steer_or_queue,omitempty"` // steer the running turn, or wait in the queue; never end the turn
	Effort         EffortLevel     `json:"effort,omitempty"`
	Mentions       []string        `json:"mentions,omitempty"`
	Attachments    []AttachmentRef `json:"attachments,omitempty"`
	PeerOrigin     *PeerOrigin     `json:"-"`
	queuedID       string          // set by steerQueued: the queued message this one is
	hold           *UsageHold      // set by continueHeld: start only while this hold stands
	note           string          // the new turn's system note
	taken          []string        // queued messages this one carries
	again          *rerunOfFailed  // the failed last turn this one replaces
	ApprovePlan    bool            `json:"approve_plan,omitempty"`
	NextAccessMode AccessMode      `json:"next_access_mode,omitempty"`
	FreshSession   bool            `json:"fresh_session,omitempty"`
}

type CompactThreadRequest struct {
	Instructions string `json:"instructions,omitempty"`
}

type RunShellRequest struct {
	Command string `json:"command"`
}

type AsideQuestionRequest struct {
	Question string    `json:"question"`
	Model    string    `json:"model,omitempty"`
	Agent    AgentKind `json:"agent,omitempty"`
	Worktree string    `json:"worktree,omitempty"`
}

type AsideQuestionResponse struct {
	Question   string    `json:"question"`
	AnswerMD   string    `json:"answer_md"`
	Agent      AgentKind `json:"agent"`
	Model      string    `json:"model"`
	DurationMs int64     `json:"duration_ms"`
}

type SlashCommandOption struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
	Source      string `json:"source,omitempty"`
	ArgHint     string `json:"arg_hint,omitempty"`
	ManualOnly  bool   `json:"manual_only,omitempty"`
}

type RerunTurnRequest struct {
	Text        string          `json:"text"`
	Mentions    []string        `json:"mentions,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	hold        *UsageHold      // set by continueHeld: start only while this hold stands
	taken       []string        // queued messages this one carries
	effort      EffortLevel
}

type UpdateThreadRequest struct {
	Title      *string `json:"title,omitempty"`
	Settled    *bool   `json:"settled,omitempty"`
	Pinned     *bool   `json:"pinned,omitempty"`
	Subscribed *bool   `json:"subscribed,omitempty"`
	// RailPosition is where the owner dropped the thread in the rail; 0 clears it.
	RailPosition *float64     `json:"rail_position,omitempty"`
	Agent        *AgentKind   `json:"agent,omitempty"`
	Model        *string      `json:"model,omitempty"`
	Effort       *EffortLevel `json:"effort,omitempty"`
	Worktree     *string      `json:"worktree,omitempty"`
	AccessMode   *AccessMode  `json:"access_mode,omitempty"`
	// ContinueAfterLimit says whether a thread a usage limit holds goes on by
	// itself when the limit lifts.
	ContinueAfterLimit *bool `json:"continue_after_limit,omitempty"`
	// CeilingThreadID (internal, never decoded from JSON) enforces that an
	// AccessMode update on a descendant subagent cannot exceed that ancestor's
	// live AccessMode under ThreadRunner.mu (DECISIONS I-3050).
	CeilingThreadID string `json:"-"`
}

type GitStageRequest struct {
	Worktree string   `json:"worktree"`
	Paths    []string `json:"paths"`
	Action   string   `json:"action"`
}

type GitCommitRequest struct {
	Worktree string `json:"worktree"`
	Message  string `json:"message"`
}

type PreviewMintRequest struct {
	Port int `json:"port"`
}

type BrowserTabActionRequest struct {
	Action string `json:"action"`
	URL    string `json:"url,omitempty"`
	TabID  string `json:"tab_id,omitempty"`
}

type CreateTerminalRequest struct {
	CWD  string `json:"cwd,omitempty"`
	Name string `json:"name,omitempty"`
	// Command is typed at the new window's prompt.
	Command string `json:"command,omitempty"`
}

type ApprovalDecisionRequest struct {
	Decision      string                    `json:"decision"`
	AllowSession  bool                      `json:"allow_session,omitempty"`
	ApprovalScope string                    `json:"approval_scope,omitempty"`
	DurationS     int                       `json:"duration_s,omitempty"`
	Scope         string                    `json:"scope,omitempty"`
	Answer        string                    `json:"answer,omitempty"`
	Answers       map[string]QuestionAnswer `json:"answers,omitempty"`
	Kind          string                    `json:"kind,omitempty"`
}

type ApprovalDecisionResponse struct {
	Approval PendingApproval `json:"approval"`
	Grant    *ConnectorGrant `json:"grant,omitempty"`
}

type GrantConnectorRequest struct {
	Connector string `json:"connector"`
	Scope     string `json:"scope"`
	DurationS int    `json:"duration_s"`
}

type FireTriggerRequest struct {
	ReplayRunID string `json:"replay_run_id,omitempty"`
}

type FireTriggerResponse struct {
	Run      TriggerRun `json:"run"`
	ThreadID string     `json:"thread_id,omitempty"`
}

type CreateTriggerRequest struct {
	Name    string    `json:"name"`
	Kind    string    `json:"kind,omitempty"`
	Spec    string    `json:"spec"`
	Agent   AgentKind `json:"agent"`
	Model   string    `json:"model,omitempty"`
	Prompt  string    `json:"prompt"`
	Enabled *bool     `json:"enabled,omitempty"`
}

type UpdateTriggerRequest struct {
	Enabled *bool      `json:"enabled,omitempty"`
	Name    *string    `json:"name,omitempty"`
	Spec    *string    `json:"spec,omitempty"`
	Agent   *AgentKind `json:"agent,omitempty"`
	Model   *string    `json:"model,omitempty"`
	Prompt  *string    `json:"prompt,omitempty"`
}

// AgentModelDefault stores a user's preferred Workspace model and effort for a
// specific agent brand so switching between harnesses preserves each harness's
// chosen default (DECISIONS I-2813).
type AgentModelDefault struct {
	Model  string      `json:"model"`
	Effort EffortLevel `json:"effort,omitempty"`
}

type MachinePreferences struct {
	NotifyWhenAway bool `json:"notify_when_away"`
	// WaitAtLimit keeps a thread a usage limit stopped where it is, until the
	// person continues it.
	WaitAtLimit              bool                            `json:"wait_at_limit"`
	NotifyChannelsConfigured bool                            `json:"notify_channels_configured"`
	DefaultAgent             AgentKind                       `json:"default_agent,omitempty"`
	DefaultModel             string                          `json:"default_model,omitempty"`
	DefaultEffort            EffortLevel                     `json:"default_effort,omitempty"`
	AgentDefaults            map[AgentKind]AgentModelDefault `json:"agent_defaults,omitempty"`
	// UsageReserve is the percent of each account's limit that goals leave for
	// the person: 0, 10, 20 or 30 (docs/interfaces/workspace-goals.md).
	UsageReserve int `json:"usage_reserve"`
}

type MachinePreferencesPatch struct {
	UsageReserve   *int                            `json:"usage_reserve,omitempty"`
	NotifyWhenAway *bool                           `json:"notify_when_away,omitempty"`
	WaitAtLimit    *bool                           `json:"wait_at_limit,omitempty"`
	DefaultAgent   *AgentKind                      `json:"default_agent,omitempty"`
	DefaultModel   *string                         `json:"default_model,omitempty"`
	DefaultEffort  *EffortLevel                    `json:"default_effort,omitempty"`
	AgentDefaults  map[AgentKind]AgentModelDefault `json:"agent_defaults,omitempty"`
}

type ScreenshotCaptureRequest struct {
	Port     int    `json:"port,omitempty"`
	Viewport string `json:"viewport,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

type ScreenshotCaptureResponse struct {
	Attachment AttachmentRef `json:"attachment"`
	URL        string        `json:"url"`
	Title      string        `json:"title"`
}

type CreateSnapshotRequest struct {
	Label string `json:"label,omitempty"`
}

// ---------- Universal File & Folder Viewer ----------

type FsKind string

const (
	FsKindDir      FsKind = "dir"
	FsKindText     FsKind = "text"
	FsKindMarkdown FsKind = "markdown"
	FsKindImage    FsKind = "image"
	FsKindSVG      FsKind = "svg"
	FsKindHTML     FsKind = "html"
	FsKindPDF      FsKind = "pdf"
	FsKindAudio    FsKind = "audio"
	FsKindVideo    FsKind = "video"
	FsKindBinary   FsKind = "binary"
)

type FsBreadcrumb struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type FsEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	DisplayPath string `json:"display_path,omitempty"`
	Kind        FsKind `json:"kind"`
	SizeBytes   int64  `json:"size_bytes"`
	Mtime       string `json:"mtime,omitempty"`
	MIME        string `json:"mime,omitempty"`
	IsSymlink   bool   `json:"is_symlink,omitempty"`
	Blocked     bool   `json:"blocked,omitempty"`
	RawURL      string `json:"raw_url,omitempty"`
	GitStatus   string `json:"git_status,omitempty"`
}

type FsResponse struct {
	Kind         FsKind         `json:"kind"`
	Path         string         `json:"path"`
	DisplayPath  string         `json:"display_path"`
	Name         string         `json:"name"`
	ParentPath   string         `json:"parent_path"`
	Breadcrumbs  []FsBreadcrumb `json:"breadcrumbs"`
	SizeBytes    int64          `json:"size_bytes"`
	Mtime        string         `json:"mtime"`
	ETag         string         `json:"etag"`
	MIME         string         `json:"mime"`
	IsSymlink    bool           `json:"is_symlink"`
	GitStatus    string         `json:"git_status,omitempty"`
	GitWorktree  string         `json:"git_worktree,omitempty"`
	GitRelPath   string         `json:"git_rel_path,omitempty"`
	Content      string         `json:"content,omitempty"`
	Truncated    bool           `json:"truncated,omitempty"`
	LineCount    int            `json:"line_count,omitempty"`
	Width        int            `json:"width,omitempty"`
	Height       int            `json:"height,omitempty"`
	Entries      []FsEntry      `json:"entries,omitempty"`
	TotalEntries int            `json:"total_entries,omitempty"`
	HasImages    int            `json:"has_images,omitempty"`
	Siblings     []FsEntry      `json:"siblings,omitempty"`
	RawURL       string         `json:"raw_url,omitempty"`
}

// ---------- Per-Turn Checkpoints & Rewind ----------

type CheckpointFileStat struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
}

type TurnCheckpoint struct {
	Ordinal   int                  `json:"ordinal"`
	TurnIndex int                  `json:"turn_index"`
	TurnID    string               `json:"turn_id,omitempty"`
	Ref       string               `json:"ref,omitempty"`
	CommitOID string               `json:"commit_oid,omitempty"`
	Status    string               `json:"status"` // "ready" | "missing" | "error"
	CreatedAt string               `json:"created_at,omitempty"`
	Files     []CheckpointFileStat `json:"files"`
	Additions int                  `json:"additions"`
	Deletions int                  `json:"deletions"`
}

type ThreadCheckpointsResponse struct {
	ThreadID           string           `json:"thread_id"`
	Worktree           string           `json:"worktree"`
	IsGitRepo          bool             `json:"is_git_repo"`
	IsIsolatedWorktree bool             `json:"is_isolated_worktree"`
	Checkpoints        []TurnCheckpoint `json:"checkpoints"`
}

type CheckpointDiffResponse struct {
	ThreadID    string               `json:"thread_id"`
	FromOrdinal int                  `json:"from_ordinal"`
	ToOrdinal   int                  `json:"to_ordinal"`
	Status      string               `json:"status"` // "ready" | "missing"
	Files       []CheckpointFileStat `json:"files"`
	Additions   int                  `json:"additions"`
	Deletions   int                  `json:"deletions"`
	Patch       string               `json:"patch"`
	Truncated   bool                 `json:"truncated,omitempty"`
}

type RewindThreadRequest struct {
	TurnIndex   int  `json:"turn_index"`
	RevertFiles bool `json:"revert_files"`
}

type RewindThreadResponse struct {
	Thread            ThreadDetail    `json:"thread"`
	Prompt            string          `json:"prompt"`
	Attachments       []AttachmentRef `json:"attachments,omitempty"`
	RevertedFiles     bool            `json:"reverted_files"`
	PrunedCheckpoints int             `json:"pruned_checkpoints"`
}

// ---------- Branches, Worktrees & Ship / PR ----------

type GitBranchInfo struct {
	Name         string `json:"name"`
	IsCurrent    bool   `json:"is_current"`
	IsDefault    bool   `json:"is_default"`
	IsRemote     bool   `json:"is_remote"`
	WorktreePath string `json:"worktree_path,omitempty"`
	Upstream     string `json:"upstream,omitempty"`
	Ahead        int    `json:"ahead,omitempty"`
	Behind       int    `json:"behind,omitempty"`
}

type GitPRInfo struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	State       string `json:"state"` // "OPEN" | "MERGED" | "CLOSED"
	IsDraft     bool   `json:"is_draft,omitempty"`
	HeadRefName string `json:"head_ref_name,omitempty"`
	BaseRefName string `json:"base_ref_name,omitempty"`
}

type GitBranchesResponse struct {
	IsGitRepo      bool            `json:"is_git_repo"`
	Worktree       string          `json:"worktree"`
	CurrentBranch  string          `json:"current_branch"`
	DefaultBranch  string          `json:"default_branch"`
	HasRemote      bool            `json:"has_remote"`
	Ahead          int             `json:"ahead"`
	Behind         int             `json:"behind"`
	AheadOfDefault int             `json:"ahead_of_default"`
	Branches       []GitBranchInfo `json:"branches"`
	Worktrees      []Worktree      `json:"worktrees"`
	PR             *GitPRInfo      `json:"pr,omitempty"`
}

type CreateWorktreeRequest struct {
	Branch     string `json:"branch,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	FromRemote bool   `json:"from_remote,omitempty"`
	Path       string `json:"path,omitempty"`
}

type CreateWorktreeResponse struct {
	Worktree  Worktree   `json:"worktree"`
	Worktrees []Worktree `json:"worktrees"`
}

type CheckoutBranchRequest struct {
	Worktree   string `json:"worktree,omitempty"`
	Branch     string `json:"branch"`
	Create     bool   `json:"create,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
}

type CheckoutBranchResponse struct {
	Branch   string `json:"branch"`
	Worktree string `json:"worktree"`
}

type GitShipRequest struct {
	Worktree             string   `json:"worktree,omitempty"`
	Action               string   `json:"action"` // "init" | "commit" | "push" | "commit_push" | "commit_push_pr" | "push_pr" | "create_pr" | "pull"
	Message              string   `json:"message,omitempty"`
	Files                []string `json:"files,omitempty"`
	NewBranch            string   `json:"new_branch,omitempty"`
	ConfirmDefaultBranch bool     `json:"confirm_default_branch,omitempty"`
	PRTitle              string   `json:"pr_title,omitempty"`
	PRBody               string   `json:"pr_body,omitempty"`
	BaseBranch           string   `json:"base_branch,omitempty"`
	Draft                bool     `json:"draft,omitempty"`
}

type GitShipResponse struct {
	Action        string     `json:"action"`
	Branch        string     `json:"branch"`
	CreatedBranch string     `json:"created_branch,omitempty"`
	CommitSHA     string     `json:"commit_sha,omitempty"`
	CommitSummary string     `json:"commit_summary,omitempty"`
	Pushed        bool       `json:"pushed,omitempty"`
	Pulled        bool       `json:"pulled,omitempty"`
	PR            *GitPRInfo `json:"pr,omitempty"`
	Initialized   bool       `json:"initialized,omitempty"`
}

// ---------- Thread Full-Text Search ----------

type ThreadSearchScope string

const (
	SearchScopeAll     ThreadSearchScope = "all"
	SearchScopePrompts ThreadSearchScope = "prompts"
	SearchScopeReplies ThreadSearchScope = "replies"
	SearchScopeTools   ThreadSearchScope = "tools"
)

type ThreadSearchOptions struct {
	Scope         ThreadSearchScope
	CaseSensitive bool
	WholeWord     bool
	Regex         bool
	Limit         int
	// NoSnippets is the search as the person types (snippets=0): titles,
	// prompts and replies only, the first match of each thread, no snippet.
	NoSnippets bool
}

type ThreadSearchMatch struct {
	TurnID     string `json:"turn_id,omitempty"`
	TurnIdx    int    `json:"turn_idx"`
	Source     string `json:"source"` // "title" | "prompt" | "reply" | "tool" | "system"
	StepID     string `json:"step_id,omitempty"`
	StepKind   string `json:"step_kind,omitempty"`
	StepLabel  string `json:"step_label,omitempty"`
	Snippet    string `json:"snippet"`
	MatchStart int    `json:"match_start"` // UTF-16 code unit offset in Snippet
	MatchEnd   int    `json:"match_end"`   // UTF-16 code unit offset in Snippet
}

type ThreadSearchResult struct {
	Thread       ThreadSummary       `json:"thread"`
	MatchCount   int                 `json:"match_count"`
	TitleMatch   bool                `json:"title_match,omitempty"`
	Matches      []ThreadSearchMatch `json:"matches"`
	Cached       bool                `json:"cached,omitempty"`
	MachineState string              `json:"machine_state,omitempty"`
}

type ThreadSearchResponse struct {
	Query                   string               `json:"query"`
	TotalThreads            int                  `json:"total_threads"`
	TotalMatches            int                  `json:"total_matches"`
	Results                 []ThreadSearchResult `json:"results"`
	RestingSearched         int                  `json:"resting_searched,omitempty"`
	RestingTitlesOnly       int                  `json:"resting_titles_only,omitempty"`
	RestingUncached         int                  `json:"resting_uncached,omitempty"`
	RestingTotal            int                  `json:"resting_total,omitempty"`
	SkippedRunning          int                  `json:"skipped_running,omitempty"`
	UnansweredMachines      []string             `json:"unanswered_machines,omitempty"`
	UncachedRestingMachines []string             `json:"uncached_resting_machines,omitempty"`
	// IndexReady is sent for a search without snippets. False means some
	// threads were not read yet, and the same search finds more a moment later.
	IndexReady *bool `json:"index_ready,omitempty"`
}

// SuggestDoneRequest is POST /api/v1/machines/{m}/threads/suggest-done: a
// small model reads the open threads and names the ones that look finished.
type SuggestDoneRequest struct {
	ActiveThreadID string   `json:"active_thread_id,omitempty"`
	CandidateIDs   []string `json:"candidate_ids,omitempty"`
}

// SuggestDoneItem is one thread the model thinks is finished, with its reason.
type SuggestDoneItem struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// SuggestDoneResponse lists the suggestions; no thread changes.
type SuggestDoneResponse struct {
	Suggestions []SuggestDoneItem `json:"suggestions"`
	Scanned     int               `json:"scanned"`
	Model       string            `json:"model,omitempty"`
	Agent       AgentKind         `json:"agent,omitempty"`
	DurationMs  int64             `json:"duration_ms,omitempty"`
}
