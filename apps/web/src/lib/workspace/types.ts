export type GuestState =
	| 'creating'
	| 'building'
	| 'starting'
	| 'running'
	| 'stopping'
	| 'stopped'
	| 'restoring'
	| 'destroying'
	| 'destroyed'
	| 'error';

export type RestTier = 'paused' | 'frozen';
export type AgentKind = 'claude' | 'codex' | 'opencode' | 'gemini' | 'agy' | 'pi';
export type AccessMode = 'supervised' | 'full' | 'plan';
export type EffortLevel = 'low' | 'medium' | 'high' | 'xhigh' | 'max';
export type ReasoningEffort = EffortLevel;
export type ApprovalDecision =
	| 'grant'
	| 'allow_once'
	| 'allow_session'
	| 'deny'
	| 'answer'
	| 'dismiss'
	| 'submit'
	| 'cancel';
export type ThreadBucket = 'needs_you' | 'active' | 'ready' | 'settled';
export type InspectorMode = 'preview' | 'browser' | 'machine' | 'file' | 'diff' | 'commit' | 'thread';
export type RailGroupMode = 'machine' | 'groups' | 'recent';
export type RailSortMode = 'updated_at' | 'created_at';
export type MobileTab = 'inbox' | 'chat' | 'preview' | 'project';
export type MachineInspectorTab = 'overview' | 'access' | 'automations' | 'snapshots';
export type LifecycleAction = 'wake' | 'freeze' | 'pause' | 'start' | 'stop' | 'keep_awake';

export function normalizeInspectorMode(raw: string | null | undefined): InspectorMode | undefined {
	if (!raw) return undefined;
	if (raw === 'preview' || raw === 'browser' || raw === 'machine' || raw === 'file' || raw === 'diff')
		return raw;
	return undefined;
}
export type GitStageAction = 'stage' | 'unstage' | 'discard';
export type SseStatus = 'connected' | 'reconnecting' | 'offline';
export type PreviewTarget = { kind: 'port'; port: number; path?: string } | { kind: 'browser' };

export interface Machine {
	slug: string;
	name: string;
	state: GuestState;
	resting?: { since: string; tier: RestTier };
	size: 'tiny' | 'small' | 'large' | 'xl' | 'owned';
	host_name?: string;
	is_local: boolean;
	memory_mb: number;
	memory_used_mb: number;
	disk_gb: number;
	disk_used_gb: number;
	keep_awake: boolean;
	notify_when_away?: boolean;
	default_repo: string;
	active_ports: number;
	pending_approvals: number;
	active_threads: number;
}

export interface AgentModelDefault {
	model: string;
	effort?: EffortLevel | '';
}

export interface MachinePreferences {
	notify_when_away: boolean;
	notify_channels_configured?: boolean;
	default_agent?: AgentKind | '';
	default_model?: string;
	default_effort?: EffortLevel | '';
	/** Per-agent saved Workspace defaults so switching harnesses preserves each harness's chosen model (I-2813). */
	agent_defaults?: Partial<Record<AgentKind, AgentModelDefault>>;
	/** Threads a usage limit stopped wait for the person. Absent from an older daemon. */
	wait_at_limit?: boolean;
	/** Percent of each account's limit that goals leave for the person: 0, 10, 20 or 30. */
	usage_reserve?: number;
}

export interface ThreadSummary {
	id: string;
	parent_thread_id?: string;
	is_subagent?: boolean;
	subagent_role?: string;
	machine: string;
	title: string;
	agent: AgentKind;
	model: string;
	effort?: EffortLevel;
	worktree: string;
	branch: string;
	access_mode: AccessMode;
	bucket: ThreadBucket;
	status: 'idle' | 'working' | 'needs_you' | 'error';
	/** Things an agent put beside this thread that you have not opened (daemons with `desk`). */
	desk_unseen?: number;
	/** How the last turn ended: `failed` when it errored or its last command did not pass. */
	outcome?: 'ok' | 'failed';
	/** One line on where the thread stands: the agent's own, or the end of its last reply. */
	handoff?: ThreadHandoff;
	status_line?: string;
	waiting_background?: boolean;
	pinned: boolean;
	/** Workspace plays a chime when this thread stops working (DECISIONS I-2617). */
	subscribed?: boolean;
	settled: boolean;
	trigger_origin?: TriggerOrigin;
	diff_additions: number;
	diff_deletions: number;
	turn_count: number;
	context_tokens: number;
	/** From the agent; absent means it has not said (docs/interfaces/workspace-compaction.md). */
	context_window?: number;
	auto_compact_at?: number;
	can_compact?: boolean;
	/** The agent's account usage as it last said, fullest first. */
	usage?: UsageWindow[];
	/** Set while a usage limit holds the thread (docs/interfaces/workspace-usage-limits.md). */
	hold?: UsageHold;
	compact_focus?: boolean;
	/** The id of the thread that started this one through the agent relay, when one did. */
	spawned_by?: string;
	/** The lead of the goal this thread belongs to; its own id on the lead. */
	goal_lead?: string;
	/** A turn waits because the goal is paused, or because of the part of the limit kept for the person. */
	goal_hold?: 'paused' | 'reserve';
	output_tokens: number;
	updated_at: string;
	created_at?: string;
	/** When a settled thread last opened again; it places the row with created_at (DECISIONS I-2621). */
	unsettled_at?: string;
	/** Where the owner dropped the row in the rail, in place units (ms); absent means not moved. */
	rail_position?: number;
	last_error?: string;
	pr_number?: number;
	pr_url?: string;
	pr_state?: 'open' | 'draft' | 'merged' | 'closed';
}

export type BatchThreadAction = 'settle' | 'reopen' | 'delete';

export interface BatchThreadsResponse {
	succeeded: string[];
	failed?: Array<{ id: string; error: string }>;
}

/** POST /machines/{m}/threads/suggest-done: a model reads open threads and names the finished ones. */
export interface SuggestDoneRequest {
	active_thread_id?: string;
	candidate_ids?: string[];
}

export interface SuggestDoneItem {
	id: string;
	reason: string;
}

export interface SuggestDoneResponse {
	suggestions: SuggestDoneItem[];
	scanned: number;
	model?: string;
	agent?: string;
	duration_ms?: number;
}

/** docs/interfaces/workspace-goals.md (DECISIONS I-2650). */
export type GoalStepState = 'todo' | 'doing' | 'done' | 'blocked';

export interface GoalStep {
	id: string;
	title: string;
	state: GoalStepState;
	thread_id?: string;
	/** A commit, PR, URL or path. Always there on a done step. */
	proof?: string;
	/** On a done step: what the person now has, in plain words. On an open one: what it waits for. */
	note?: string;
	changed_at: string;
}

/** Something the person can open and look at, as the lead names it: the running page, a report. */
export interface GoalOpenLink {
	label: string;
	url: string;
}

export interface GoalDecision {
	id: string;
	at: string;
	what: string;
	why: string;
	by?: string;
}

/** How a goal's lead chooses worker models (DECISIONS I-2653, I-2742). */
export type GoalWorkerMode = 'auto' | 'pool' | 'pinned';

export interface GoalWorkerPoolEntry {
	agent: AgentKind;
	family?: string;
	model?: string;
	effort?: EffortLevel;
	label?: string;
}

/** Shared context attached to a goal and inherited by the lead and every worker (DECISIONS I-2742). */
export interface GoalContext {
	instructions?: string;
	skills?: string[];
	files?: string[];
	attachments?: AttachmentRef[];
	thread_ids?: string[];
}

export interface SkillOption {
	name: string;
	description?: string;
	source?: 'repo' | 'user' | string;
	path?: string;
}

/** Who does the work of a goal, when the person chose it (DECISIONS I-2653, I-2742). */
export interface GoalWorkers {
	mode?: GoalWorkerMode;
	pool?: GoalWorkerPoolEntry[];
	allow_fallback?: boolean;
	agent?: AgentKind;
	model?: string;
	effort?: EffortLevel;
	/** Enforces this pick on every spawn; when false (default), acts as the default when caller omits agent/model/effort. */
	strict?: boolean;
}

/** Daemon-enforced guardrails for a goal (DECISIONS I-2768). */
export interface GoalPolicy {
	block_browser_bridge?: boolean;
	block_git_push?: boolean;
	worktrees_only?: boolean;
	base_branch?: string;
}

/** Daemon-executed verification check attached to a goal (DECISIONS I-2768). */
export interface GoalCheck {
	id: string;
	name: string;
	command: string;
	worktree?: string;
	status: 'running' | 'pass' | 'fail';
	exit_code: number;
	duration_ms?: number;
	summary?: string;
	ran_at: string;
}

export type GoalPhase =
	| 'running'
	| 'waiting_you'
	| 'draining'
	| 'held'
	| 'needs_attention'
	| 'done'
	| 'closed';

export interface GoalLease {
	thread_id: string;
	title?: string;
	kind: 'execution' | 'human' | 'failed' | 'cooldown' | 'queued' | 'verification';
	agent?: string;
	model?: string;
	effort?: string;
	status_line?: string;
	branch?: string;
	step_id?: string;
	is_lead?: boolean;
	last_error?: string;
	updated_at?: string;
}

export interface GoalWaveState {
	id: string;
	label?: string;
	wait_for: string[];
	done_ids: string[];
	wake_on?: 'all_done' | 'any_done';
	created_at: string;
}

/** Authoritative live lease state computed by the daemon (DECISIONS I-2768). */
export interface GoalRuntime {
	phase: GoalPhase;
	attention_reason?: 'waiting' | 'failed' | 'blocked' | 'stalled';
	working_count: number;
	waiting_count: number;
	failed_count: number;
	held_count: number;
	queued_count: number;
	blocked_count: number;
	draining_count: number;
	held_by?: 'paused' | 'reserve' | 'limit';
	held_agent?: string;
	held_opens_at?: string;
	lead_open: boolean;
	lead_context_tokens?: number;
	lead_context_window?: number;
	leases: GoalLease[];
	wave?: GoalWaveState;
	wave_rotations?: number;
	stalled_since?: string;
	state_rev: number;
}

export interface WakeGoalResult {
	goal: Goal;
	status: 'already_running' | 'waiting_you' | 'paused' | 'held' | 'finished' | 'woken';
	message?: string;
}

export interface Goal {
	lead_thread_id: string;
	machine: string;
	text: string;
	name: string;
	now: string;
	now_at?: string;
	steps: GoalStep[];
	/** Newest first. */
	decisions: GoalDecision[];
	/** The lead, then every thread it or its threads started. */
	thread_ids: string[];
	/** Absent while workers dynamically pick across healthy installed models. */
	workers?: GoalWorkers;
	/** Shared instructions, skills, focus files, attachments, and reference threads. */
	context?: GoalContext;
	/** Daemon-enforced guardrails for lead and workers. */
	policy?: GoalPolicy;
	/** Daemon-verified checks run on this goal. */
	checks?: GoalCheck[];
	/** Live daemon-authoritative lease state (not persisted on disk). */
	runtime?: GoalRuntime;
	/** What the lead says to look at, at most 6. */
	links?: GoalOpenLink[];
	/** Said by the lead as it finishes: what it ran, and what it did not do. */
	tested?: string;
	left_out?: string;
	paused_at?: string;
	finished_at?: string;
	created_at: string;
	updated_at: string;
	revision: number;
}

export interface StartGoalRequest {
	text: string;
	name?: string;
	agent?: AgentKind;
	model?: string;
	effort?: EffortLevel;
	access_mode?: AccessMode;
	worktree?: string;
	thread_id?: string;
	workers?: GoalWorkers;
	context?: GoalContext;
	policy?: GoalPolicy;
}

export interface TriggerOrigin {
	kind: 'webhook' | 'schedule';
	route: string;
	trigger_name: string;
	received_at: string;
	wake_ms?: number;
	status_code: number;
	payload_preview: string;
}

export interface ToolStep {
	id: string;
	kind:
		| 'read'
		| 'edit'
		| 'write'
		| 'bash'
		| 'search'
		| 'browser'
		| 'grant'
		| 'think'
		| 'subagent'
		| 'compaction'
		| 'other';
	label: string;
	summary?: string;
	command?: string;
	detail?: string;
	file_path?: string;
	start_line?: number;
	end_line?: number;
	old_string?: string;
	new_string?: string;
	output?: string;
	exit_code?: number;
	error_msg?: string;
	status: 'running' | 'ok' | 'error';
	duration_ms?: number;
	subagent_id?: string;
	subagent_role?: string;
	subagent_status?: 'running' | 'ok' | 'error';
	/** A `!` command the person ran while the agent worked. */
	by_user?: boolean;
	/** Set in the browser on a delegated subagent's step: the thread it runs in. */
	thread_id?: string;
	substeps?: ToolStep[];
	/** Set when kind is 'compaction'. */
	compaction?: Compaction;
	/** Long text that a light view left out (docs/interfaces/workspace-thread-open.md). */
	omitted?: OmittedText;
}

export interface OmittedText {
	bytes: number;
	fields: string[];
	added?: number;
	removed?: number;
	ports?: number[];
	/** Set in the browser once the step has its text. */
	loaded?: boolean;
}

/** On a thread that came as a light view. */
export interface ThreadLight {
	from: number;
	total: number;
	stubs: number;
	/** About the size of the whole thread. */
	bytes?: number;
	mark: { n: number; h: string };
}

/** The limits of the account behind an agent (docs/interfaces/workspace-usage-limits.md). */
export type UsageWindowName = 'five_hour' | 'weekly' | 'model' | 'credits' | 'other';

export interface UsageLimit {
	agent: AgentKind;
	window: UsageWindowName;
	/** The model a `model` limit covers, as the agent names it. */
	model?: string;
	resets_at?: string;
}

export interface UsageWindow {
	window: UsageWindowName;
	model?: string;
	used_percent: number;
	resets_at?: string;
}

/** A thread that waits at a usage limit. Absent from an older daemon. */
export interface UsageHold extends UsageLimit {
	since?: string;
	/** When the daemon continues the thread by itself. Absent: it waits for the person. */
	continues_at?: string;
	/** The limit went before its time. */
	lifted?: boolean;
	on_model?: string;
	tries?: number;
}

/** What an agent last said about its account; one account serves every thread of the agent. */
export interface AccountUsage {
	agent: AgentKind;
	/** Only for opencode and pi, which hold an account per provider. */
	provider?: string;
	windows: UsageWindow[];
	said_at?: string;
	/** Paid usage carries on past a full plan. */
	extra?: boolean;
	/** The limit that refuses work now. */
	limit?: UsageLimit;
	held?: number;
	waiting?: number;
}

/** One context compaction (docs/interfaces/workspace-compaction.md). */
export interface Compaction {
	state: 'running' | 'done' | 'failed' | 'stopped';
	trigger: 'manual' | 'auto';
	focus?: string;
	started_at: string;
	duration_ms?: number;
	before_tokens?: number;
	after_tokens?: number;
	summary?: string;
	error?: string;
}

export interface TurnBlock {
	kind: 'text' | 'step' | 'approval';
	text?: string;
	step_id?: string;
	approval_id?: string;
}

export interface PeerOrigin {
	from_id: string;
	from_name: string;
	from_label?: string;
	from_agent?: AgentKind;
	from_thread_id?: string;
	from_branch?: string;
	msg_id?: string;
	reply_to?: string;
	broadcast_id?: string;
	is_broadcast?: boolean;
	to_all?: boolean;
	recipients?: string[];
	is_spawn?: boolean;
	is_wake?: boolean;
	wake_kind?: string;
	received_at?: string;
}

export interface Turn {
	id: string;
	index: number;
	prompt: string;
	attachments?: AttachmentRef[];
	access_mode?: AccessMode;
	plan_ready?: boolean;
	plan_approved?: boolean;
	system_note?: string;
	peer_origin?: PeerOrigin;
	created_at: string;
	duration_ms?: number;
	steps: ToolStep[];
	blocks?: TurnBlock[];
	assistant_md: string;
	streaming: boolean;
	edited_files: string[];
	executed_model?: string;
	/** The agent that ran this turn; a thread may switch agents between turns. */
	agent?: AgentKind;
	/** Why the turn failed, when the daemon knows: `not_logged_in` or `usage_limit`. */
	error_code?: string;
	/** Set with `usage_limit` (docs/interfaces/workspace-usage-limits.md). */
	limit?: UsageLimit;
	context_tokens: number;
	output_tokens: number;
	approval?: PendingApproval;
	approvals?: PendingApproval[];
	/** This turn's content is still on the machine, or is an older copy of it. */
	stub?: boolean;
}

export interface QueuedMessage {
	id: string;
	text: string;
	attachments?: AttachmentRef[];
	created_at: string;
	/** Set on a message an agent sent: it waits here while a goal's gate is shut, and is not the person's to send or edit. */
	peer_origin?: PeerOrigin;
}

export interface ThreadDetail extends ThreadSummary {
	turns: Turn[];
	queue: QueuedMessage[];
	pending_approvals: PendingApproval[];
	light?: ThreadLight;
}

export interface ThreadDeltaPatch {
	turn?: Turn;
	queue: QueuedMessage[];
	pending_approvals: PendingApproval[];
}

export interface ThreadPatchedEvent extends ThreadSummary {
	patch: ThreadDeltaPatch;
}

export interface CompactMutationResponse {
	summary: ThreadSummary;
	turn?: Turn;
	/** One step that turn_id got while its agent writes, in place of the whole turn. */
	turn_id?: string;
	step?: ToolStep;
	queue: QueuedMessage[];
	pending_approvals: PendingApproval[];
}

export interface QuestionOption {
	value: string;
	label: string;
	description?: string;
	recommended?: boolean;
}

export interface QuestionItem {
	id: string;
	header?: string;
	question: string;
	multi_select?: boolean;
	options?: QuestionOption[];
	allow_other?: boolean;
	required?: boolean;
}

export interface QuestionAnswer {
	selected?: string[];
	other_text?: string;
}

export interface PendingApproval {
	id: string;
	machine: string;
	thread_id: string;
	subagent_thread_id?: string;
	subagent_title?: string;
	subagent_role?: string;
	/** True when a full-mode parent agent owns this subagent's tool_exec approval instead of the user (I-3050). */
	parent_managed?: boolean;
	approver_thread_id?: string;
	kind: 'connector_grant' | 'tool_exec' | 'secret' | 'question' | 'questionnaire';
	connector?: string;
	provider_kind?: string;
	scope?: string;
	scope_description?: string;
	duration_s?: number;
	/** True when the requested duration is fixed on the server (e.g. control-plane repose-ask --grant). */
	fixed_duration?: boolean;
	tool_name?: string;
	tool_pattern?: string;
	command?: string;
	/** Choice options from repose-ask --options; empty or omitted means free-text input. */
	options?: string[];
	/** Ordered structured questions for kind === 'questionnaire'. */
	questions?: QuestionItem[];
	/** Structured per-question answers keyed by QuestionItem.id once submitted. */
	answers?: Record<string, QuestionAnswer>;
	/** Agent that raised the control-plane question (e.g. claude). */
	agent?: string;
	/** Agent window that raised the question (e.g. ap-evt_52331). */
	window?: string;
	/** Optional external link attached via repose-ask --link. */
	link?: { url: string; label?: string };
	/** Recorded answer text after a question closes (never populated for secrets). */
	answer?: string;
	reason: string;
	confirm_web_only?: boolean;
	decision_scope?: 'once' | 'session';
	status: 'pending' | 'granted' | 'denied';
	created_at: string;
	/** The folder the asking thread works in, and its branch. */
	cwd?: string;
	branch?: string;
	/** Same for two requests only when kind, tool, folder, branch and the whole input match. */
	group_key?: string;
}

export interface ConnectorGrant {
	id: string;
	connector: string;
	kind: 'aws' | 'cloudflare' | 'coolify' | 'github' | 'grafana' | 'azure' | 'gcp';
	health: 'ok' | 'broken' | 'not_on_this_host';
	status: 'none' | 'pending' | 'live';
	scope?: string;
	available_scopes: { name: string; description: string }[];
	expires_at?: string;
	standing?: boolean;
}

export interface MCPServerStatus {
	name: string;
	status: 'ready' | 'needs_grant' | 'needs_secret' | 'error';
	connector?: string;
	agents: AgentKind[];
	missing_secret?: string;
}

export type MCPServerSource =
	| 'connector'
	| 'platform'
	| 'user'
	| 'laptop'
	| 'forward'
	| 'project'
	| 'machine';

export type MCPTransport = 'http' | 'sse' | 'stdio' | 'connector';

export interface MCPServerItem {
	name: string;
	source: MCPServerSource;
	transport: MCPTransport;
	status: 'ready' | 'needs_grant' | 'needs_secret' | 'disabled' | 'error';
	enabled: boolean;
	managed: boolean;
	editable: boolean;
	connector?: string;
	checkout?: string;
	url?: string;
	headers?: Record<string, string>;
	command?: string;
	args?: string[];
	env?: Record<string, string>;
	agents: AgentKind[];
	skipped?: Record<string, string>;
	missing_secrets?: string[];
	missing_commands?: string[];
	state?: string;
}

export interface MCPListResponse {
	machine: string;
	agents: AgentKind[];
	servers: MCPServerItem[];
	available_secrets: string[];
	problems?: string[];
}

export interface MCPUpsertRequest {
	name: string;
	transport: 'http' | 'sse' | 'stdio';
	url?: string;
	headers?: Record<string, string>;
	command?: string;
	args?: string[];
	env?: Record<string, string>;
	enabled?: boolean;
}

export interface MCPMutationResponse {
	ok: boolean;
	server?: MCPServerItem;
	servers: MCPServerItem[];
	available_secrets: string[];
	warnings?: string[];
}

export interface WebhookRoute {
	id: string;
	name: string;
	url: string;
	target_port: number;
	allow_start: boolean;
	last_delivery_at?: string;
	last_status?: number;
}

export interface TriggerDef {
	id: string;
	name: string;
	kind: 'webhook' | 'schedule';
	spec: string;
	zone?: string;
	next_at?: string;
	agent: AgentKind;
	model?: string;
	prompt?: string;
	enabled: boolean;
	headless?: boolean;
	allow_start?: boolean;
	stop_after?: boolean;
	last_run?: TriggerRun;
}

export interface CreateTriggerRequest {
	name: string;
	kind: 'schedule';
	spec: string;
	zone?: string;
	agent: AgentKind;
	prompt: string;
	enabled?: boolean;
	headless?: boolean;
	allow_start?: boolean;
	stop_after?: boolean;
}

export interface UpdateTriggerRequest {
	enabled?: boolean;
	name?: string;
	spec?: string;
	zone?: string;
	agent?: AgentKind;
	prompt?: string;
	headless?: boolean;
	allow_start?: boolean;
	stop_after?: boolean;
}

export interface TriggerRun {
	id: string;
	trigger_id: string;
	trigger_name: string;
	status: 'running' | 'ok' | 'error' | 'skipped';
	started_at: string;
	duration_ms?: number;
	wake_ms?: number;
	thread_id?: string;
	window?: string;
	summary?: string;
	reason?: string;
}

export interface Snapshot {
	id: string;
	label: string;
	kind: 'manual' | 'auto';
	size_mb: number;
	created_at: string;
}

export interface MachineGovernance {
	machine: string;
	notify_when_away?: boolean;
	notify_channels_configured?: boolean;
	connectors: ConnectorGrant[];
	pending_approvals: PendingApproval[];
	mcp_servers: MCPServerStatus[];
	webhooks: WebhookRoute[];
	triggers: TriggerDef[];
	trigger_runs: TriggerRun[];
	snapshots: Snapshot[];
}

export interface Worktree {
	path: string;
	name: string;
	branch: string;
	is_primary: boolean;
	dirty_count: number;
}

export interface GitFileChange {
	path: string;
	status: 'M' | 'A' | 'D' | 'R' | 'U';
	staged: boolean;
	additions: number;
	deletions: number;
}

export interface GitState {
	worktrees: Worktree[];
	active_worktree: string;
	files: GitFileChange[];
	tracked_count?: number;
	untracked_count?: number;
	ahead: number;
	behind: number;
}

export interface GitDiffResponse {
	path: string;
	old_content: string;
	new_content: string;
	unified: string;
	binary: boolean;
	truncated: boolean;
	additions: number;
	deletions: number;
}

export interface GitCommitResponse {
	sha: string;
	summary: string;
}

export interface ListeningPort {
	port: number;
	host: string;
	pid: number;
	process: string;
	title?: string;
	framework?: string;
	tmux_window?: string;
	/** The TerminalWindow it was started in. */
	terminal_id?: string;
	agent?: AgentKind;
	thread_id?: string;
	thread_title?: string;
	scope?: string;
	can_stop?: boolean;
	http_ok: boolean;
}

export interface PreviewMintResponse {
	url: string;
	token: string;
	expires_at: string;
}

export interface BrowserTab {
	id: string;
	title: string;
	url: string;
	active: boolean;
}

export interface BrowserTabsResponse {
	available: boolean;
	bridge_active: boolean;
	tabs: BrowserTab[];
}

export interface BrowserStatusResponse {
	available: boolean;
	running: boolean;
	bridge_active: boolean;
	reason?: string;
}

export interface BrowserTabActionRequest {
	action: 'new' | 'activate' | 'close';
	url?: string;
	tab_id?: string;
}

export interface TerminalWindow {
	id: string;
	name: string;
	cwd: string;
	command: string;
	active: boolean;
	/** A program has the terminal, and not its shell. */
	running?: boolean;
	/** The saved script this window was opened for. */
	script_id?: string;
}

/** A command the user saved for a repository (docs/interfaces/workspace-terminal.md). */
export interface WorkspaceScript {
	id: string;
	name: string;
	command: string;
	/** A folder inside the checkout; absent for its root. */
	cwd?: string;
	/** "1" to "9": Ctrl+Shift and that digit. */
	hotkey?: string;
	preview_port?: number;
}

/** A command the repository itself defines. */
export interface DetectedScript {
	name: string;
	command: string;
	cwd?: string;
	source: string;
}

export interface AgentModelOption {
	id: string;
	label: string;
	provider?: string;
	section?: string;
	effort_levels?: EffortLevel[];
	default_effort?: EffortLevel;
	supports_images?: boolean;
}

export interface VersionGatedModel {
	id: string;
	label?: string;
	min_version: string;
}

export interface AgentOption {
	kind: AgentKind;
	label: string;
	installed: boolean;
	degraded?: boolean;
	models: AgentModelOption[];
	default_model: string;
	installed_version?: string;
	version_gated?: VersionGatedModel[];
}

// ---------- Agent logins (docs/interfaces/workspace-agent-logins.md, I-2610) ----------

export type AgentLoginState = 'logged_in' | 'not_logged_in' | 'unknown';
/** `secret`: the agent takes a named secret and has no login to run here. */
export type AgentLoginFlow = 'paste_code' | 'device_code' | 'secret';
export type AgentLoginAttemptState =
	| 'starting'
	| 'awaiting_user'
	| 'submitting'
	| 'verifying'
	| 'done'
	| 'failed'
	| 'expired'
	| 'cancelled';
export type AgentLoginErrorCode =
	| 'start_failed'
	| 'unexpected_screen'
	| 'code_rejected'
	| 'cli_exited'
	| 'still_not_logged_in';

/**
 * One run of a CLI's own login. `url` and `device_code` come only from the
 * single-agent route, only while `awaiting_user`, and live only in the open
 * dialog: never in a store, in storage or in the page URL.
 */
export interface AgentLoginAttempt {
	id: string;
	state: AgentLoginAttemptState;
	method?: string;
	started_at: string;
	expires_at: string;
	url?: string;
	device_code?: string;
	needs_code?: boolean;
	error_code?: AgentLoginErrorCode | '';
	/** Still `awaiting_user`: the CLI asked for the code again. `code_incomplete` is the one value so far. */
	last_error?: string;
}

export interface AgentLogin {
	agent: AgentKind;
	label: string;
	installed: boolean;
	flow: AgentLoginFlow;
	methods?: string[];
	secret_names?: string[];
	login: AgentLoginState;
	login_source?: 'status' | 'turn';
	checked_at?: string;
	attempt: AgentLoginAttempt | null;
}

export interface HealthResponse {
	ok: boolean;
	mode: 'local' | 'hosted';
	local_machine: string;
	preview_origin: string;
	/** Words for what the daemon can do; absent from a daemon before them. */
	features?: string[];
}

export interface FleetResponse {
	machines: Machine[];
	needs_you_count: number;
	active_count: number;
	pending_approvals?: PendingApproval[];
}

export interface AttachmentRef {
	id?: string;
	name: string;
	kind?: 'image' | 'file' | string;
	path?: string;
	mime?: string;
	size?: number;
	size_bytes?: number;
	is_image?: boolean;
	preview_url?: string;
	url?: string;
	data_url?: string;
	width?: number;
	height?: number;
}

export interface ComposerAttachment extends AttachmentRef {
	local_id: string;
	object_url?: string;
	upload_state: 'uploading' | 'ready' | 'error';
	error_message?: string;
}

export interface ScreenshotCaptureRequest {
	port?: number;
	viewport?: 'fill' | 'desktop' | 'mobile';
	width?: number;
	height?: number;
}

export interface ScreenshotCaptureResponse {
	attachment: AttachmentRef;
	url?: string;
	title?: string;
}

export interface CreateMachineRequest {
	name: string;
	size: 'tiny' | 'small' | 'large' | 'xl';
	repo?: string;
	clone?: boolean;
	placement?: 'own' | 'hosted';
	host?: string;
}

export interface CreateThreadRequest {
	title?: string;
	agent: AgentKind;
	model: string;
	effort?: EffortLevel;
	worktree?: string;
	access_mode?: AccessMode;
	prompt?: string;
	mentions?: string[];
	attachments?: AttachmentRef[];
}

export interface ForkThreadRequest {
	turn_index: number;
}

export interface RerunTurnRequest {
	text: string;
	attachments?: AttachmentRef[];
	mentions?: string[];
}

export interface SendMessageRequest {
	text: string;
	mode: 'send' | 'steer' | 'interrupt' | 'queue';
	/** Steer the running turn, or wait in the queue; never end the turn. An older daemon goes by `mode`. */
	steer_or_queue?: boolean;
	effort?: EffortLevel;
	mentions?: string[];
	attachments?: AttachmentRef[];
	approve_plan?: boolean;
	next_access_mode?: AccessMode;
	fresh_session?: boolean;
}

export interface CompactThreadRequest {
	instructions?: string;
}

export interface AsideQuestionRequest {
	question: string;
	model?: string;
	agent?: AgentKind;
	worktree?: string;
}

export interface AsideQuestionResponse {
	question: string;
	answer_md: string;
	agent: AgentKind;
	model: string;
	duration_ms: number;
}

export interface AsideEntry {
	id: string;
	machine: string;
	threadId?: string;
	question: string;
	answerMd: string;
	agent?: AgentKind;
	model?: string;
	durationMs?: number;
	status: 'loading' | 'ready' | 'error';
	errorMessage?: string;
	createdAt: number;
}

export interface SlashCommandOption {
	name: string;
	description?: string;
	category?: string;
	source?: string;
	arg_hint?: string;
	manual_only?: boolean;
}

export interface UpdateThreadRequest {
	title?: string;
	settled?: boolean;
	pinned?: boolean;
	subscribed?: boolean;
	/** 0 clears a dragged position. */
	rail_position?: number;
	agent?: AgentKind;
	model?: string;
	effort?: EffortLevel;
	worktree?: string;
	access_mode?: AccessMode;
	/** true: go on when the limit lifts. false: wait for the person. */
	continue_after_limit?: boolean;
}

export interface ApprovalDecisionRequest {
	decision: ApprovalDecision;
	allow_session?: boolean;
	approval_scope?: 'once' | 'session';
	duration_s?: number;
	scope?: string;
	/** Free-text or chosen option answer for kind === 'question'. */
	answer?: string;
	/** Structured per-question answers keyed by QuestionItem.id for kind === 'questionnaire'. */
	answers?: Record<string, QuestionAnswer>;
	/** Base64-encoded value for kind === 'secret' (control plane only; never sent to guest or logged). */
	secret_value_b64?: string;
	/** Optional approval kind hint for control-plane fallback on cache miss. */
	kind?: PendingApproval['kind'];
}

export interface ApprovalDecisionResponse {
	approval: PendingApproval;
	grant?: ConnectorGrant;
}

export interface FireTriggerResponse {
	run: TriggerRun;
	thread_id?: string;
}

export interface StepDelta {
	step_id: string;
	parent_step_id?: string;
	field: 'output' | 'detail' | 'label';
	text: string;
	append: boolean;
}

export interface WorkspaceEvent {
	type:
		| 'fleet.updated'
		| 'thread.updated'
		| 'thread.deleted'
		| 'thread.delta'
		| 'approval.updated'
		| 'governance.updated'
		| 'git.updated'
		| 'ports.updated'
		| 'terminals.updated'
		| 'agents.updated'
		| 'agent_login.updated'
		| 'usage.updated'
		| 'goal.updated'
		| 'goal.removed'
		| 'desk.updated'
		| 'daemon.restarting'
		| 'resync.required'
		| 'relay.message'
		| 'relay.delivery'
		| 'relay.peers'
		| 'relay.updated';
	machine?: string;
	thread_id?: string;
	turn_id?: string;
	delta?: string;
	step?: ToolStep;
	step_id?: string;
	parent_step_id?: string;
	step_delta?: string | StepDelta;
	payload?: unknown;
}

// ---------- Universal File & Folder Viewer ----------

export type FsKind =
	| 'dir'
	| 'text'
	| 'markdown'
	| 'image'
	| 'svg'
	| 'html'
	| 'pdf'
	| 'audio'
	| 'video'
	| 'binary';

export interface FsBreadcrumb {
	name: string;
	path: string;
}

export interface FsEntry {
	name: string;
	path: string;
	display_path?: string;
	kind: FsKind;
	size_bytes: number;
	mtime?: string;
	mime?: string;
	is_symlink?: boolean;
	blocked?: boolean;
	raw_url?: string;
	git_status?: string;
}

export interface FsResponse {
	kind: FsKind;
	path: string;
	display_path: string;
	name: string;
	parent_path: string;
	breadcrumbs: FsBreadcrumb[];
	size_bytes: number;
	mtime: string;
	etag: string;
	mime: string;
	is_symlink: boolean;
	git_status?: string;
	git_worktree?: string;
	git_rel_path?: string;
	content?: string;
	truncated?: boolean;
	line_count?: number;
	width?: number;
	height?: number;
	entries?: FsEntry[];
	total_entries?: number;
	has_images?: number;
	siblings?: FsEntry[];
	raw_url?: string;
}

export type FileViewMode = 'preview' | 'code' | 'diff' | 'table' | 'tree' | 'raw';

// ---------- Attention and desks (docs/interfaces/workspace-attention.md) ----------

export interface ThreadHandoff {
	line: string;
	needs?: 'answer' | 'review' | 'nothing';
	/** `agent`: written with `repose-workspace handoff`. `reply`: the daemon took it from the reply. */
	source: 'agent' | 'reply';
	at?: string;
	/** The turn the line belongs to. */
	turn_id?: string;
}

/** What this page tells a machine's daemon about your screen. Kept in memory there, for 90 s. */
export interface AttentionBeat {
	client_id: string;
	kind: 'desktop' | 'phone';
	visible: boolean;
	input_at: string;
	focused_thread_id?: string;
	/** The side thread shown in the dock. */
	beside_thread_id?: string;
	open_thread_ids: string[];
	/** The page is closing: the daemon forgets it now. */
	gone?: boolean;
}

export interface DeskViewFile {
	path: string;
	worktree?: string;
	lines?: string;
	shown?: boolean;
}

/** What you have open beside one thread, as the daemon holds it for that thread's agent. */
export interface DeskView {
	surface: InspectorMode | '';
	files: DeskViewFile[];
	preview: { port: number; path?: string } | null;
	terminal: { name: string; running: boolean; open: boolean } | null;
	side_thread_id?: string;
}

export type DeskItemKind = 'file' | 'port' | 'commit' | 'thread';

/** Something an agent put beside its thread for you to look at. */
export interface DeskItem {
	id: string;
	kind: DeskItemKind;
	path?: string;
	worktree?: string;
	lines?: string;
	port?: number;
	url_path?: string;
	sha?: string;
	thread_id?: string;
	note?: string;
	from_thread_id?: string;
	/** `turn`: the daemon put it here when a turn ended (a file it edited, a link in its reply). */
	source?: 'agent' | 'turn';
	added_at: string;
	seen: boolean;
	seen_at?: string;
}

export interface DeskResponse {
	thread_id: string;
	person: 'here' | 'elsewhere' | 'away';
	/** Where the person is, in facts an agent can doubt: how old each one is. */
	presence?: {
		on_thread: 'this' | 'other' | 'none';
		input_age_s?: number;
		beat_age_s?: number;
		visible_pages: number;
		other_window: boolean;
	};
	view: (DeskView & { client_kind?: string; updated_at?: string; age_s?: number }) | null;
	items: DeskItem[];
}

export interface OpenFileTab {
	id: string;
	machine: string;
	path: string;
	name: string;
	worktree?: string;
	isPreview: boolean;
	startLine?: number;
	endLine?: number;
	viewMode?: FileViewMode;
	nonce: number;
}

export type RelayPeerState = 'working' | 'idle' | 'needs_input';

export interface RelayPeerAgent {
	id: string;
	agent: AgentKind;
	name: string;
	title?: string;
	dir?: string;
	branch?: string;
	pane?: string;
	terminal?: 'workspace' | 'tmux' | 'herdr' | 'none' | string;
	state: RelayPeerState;
	reach?: 'workspace' | 'typed' | 'inbox' | 'none' | string;
	can_send: boolean;
	queued?: number;
	unread?: number;
	thread_id?: string;
}

export type RelayMessageStatus =
	| 'delivered'
	| 'queued'
	| 'waiting'
	| 'woke'
	| 'replied'
	| 'skipped'
	| 'observed'
	| 'failed';

export interface RelayRecipientStatus {
	id: string;
	name: string;
	agent?: AgentKind;
	thread_id?: string;
	status: RelayMessageStatus;
	queue_position?: number;
	reason?: string;
}

export interface RelayMessage {
	id: string;
	broadcast_id?: string;
	is_broadcast?: boolean;
	to_all?: boolean;
	from: string;
	from_name: string;
	from_agent?: AgentKind;
	from_thread_id?: string;
	from_branch?: string;
	to: string;
	to_name: string;
	to_agent?: AgentKind;
	to_thread_id?: string;
	to_branch?: string;
	recipients?: RelayRecipientStatus[];
	timestamp: string;
	preview: string;
	body?: string;
	reply_to?: string;
	status: RelayMessageStatus;
	thread_id?: string;
}

export interface ObservedSubagent {
	id: string;
	step_id?: string;
	child_thread_id?: string;
	parent_thread_id?: string;
	agent?: AgentKind;
	role: string;
	description: string;
	status: 'running' | 'ok' | 'error';
	thread_id: string;
	thread_title?: string;
	turn_id: string;
	duration_ms?: number;
	step_count?: number;
}

export interface AgentRelayResponse {
	machine: string;
	relay_available: boolean;
	relay_enabled: boolean;
	peers: RelayPeerAgent[];
	messages: RelayMessage[];
	subagents: ObservedSubagent[];
}

export interface RelaySendRequest {
	to: string;
	targets?: string[];
	text: string;
	reply_to?: string;
}

export interface RelaySendResponse {
	ok: boolean;
	msg_id: string;
	to: string;
	to_name: string;
	status: RelayMessageStatus;
	queue_position?: number;
	hint?: string;
	thread_id?: string;
	broadcast?: boolean;
	recipients?: RelayRecipientStatus[];
	message: RelayMessage;
}

// ---------- Per-Turn Checkpoints & Rewind ----------

export interface CheckpointFileStat {
	path: string;
	status: 'M' | 'A' | 'D' | 'R' | 'U' | string;
	additions: number;
	deletions: number;
	binary?: boolean;
}

export interface TurnCheckpoint {
	ordinal: number;
	turn_index: number;
	turn_id?: string;
	ref?: string;
	commit_oid?: string;
	status: 'ready' | 'missing' | 'error';
	created_at?: string;
	files: CheckpointFileStat[];
	additions: number;
	deletions: number;
}

export interface ThreadCheckpointsResponse {
	thread_id: string;
	worktree: string;
	is_git_repo: boolean;
	is_isolated_worktree: boolean;
	checkpoints: TurnCheckpoint[];
}

export interface CheckpointDiffResponse {
	thread_id: string;
	from_ordinal: number;
	to_ordinal: number;
	status: 'ready' | 'missing';
	files: CheckpointFileStat[];
	additions: number;
	deletions: number;
	patch: string;
	truncated?: boolean;
}

export interface RewindThreadRequest {
	turn_index: number;
	revert_files: boolean;
}

export interface RewindThreadResponse {
	thread: ThreadDetail;
	prompt: string;
	attachments?: AttachmentRef[];
	reverted_files: boolean;
	pruned_checkpoints: number;
}

// ---------- Branches, Worktrees & Ship / PR ----------

export interface GitBranchInfo {
	name: string;
	is_current: boolean;
	is_default: boolean;
	is_remote: boolean;
	worktree_path?: string;
	upstream?: string;
	ahead?: number;
	behind?: number;
}

export interface GitPRInfo {
	number: number;
	title: string;
	url: string;
	state: 'OPEN' | 'MERGED' | 'CLOSED' | string;
	is_draft?: boolean;
	head_ref_name?: string;
	base_ref_name?: string;
}

export interface GitBranchesResponse {
	is_git_repo: boolean;
	worktree: string;
	current_branch: string;
	default_branch: string;
	has_remote: boolean;
	ahead: number;
	behind: number;
	ahead_of_default: number;
	branches: GitBranchInfo[];
	worktrees: Worktree[];
	pr?: GitPRInfo;
}

export type GitShipAction =
	| 'init'
	| 'commit'
	| 'push'
	| 'commit_push'
	| 'commit_push_pr'
	| 'push_pr'
	| 'create_pr'
	| 'pull';

export interface GitShipRequest {
	worktree?: string;
	action: GitShipAction;
	message?: string;
	files?: string[];
	new_branch?: string;
	confirm_default_branch?: boolean;
	pr_title?: string;
	pr_body?: string;
	base_branch?: string;
	draft?: boolean;
}

export interface GitShipResponse {
	action: GitShipAction | string;
	branch: string;
	created_branch?: string;
	commit_sha?: string;
	commit_summary?: string;
	pushed?: boolean;
	pulled?: boolean;
	pr?: GitPRInfo;
	initialized?: boolean;
}

// ---------- Thread Full-Text Search ----------

export type ThreadSearchScope = 'all' | 'prompts' | 'replies' | 'tools';

export type FindMode = 'thread' | 'all';

export interface FindOptions {
	caseSensitive?: boolean;
	wholeWord?: boolean;
	regex?: boolean;
	scope?: ThreadSearchScope;
}

export interface FindJumpTarget {
	query: string;
	turnId?: string;
	stepId?: string;
	scope?: ThreadSearchScope;
	caseSensitive?: boolean;
	wholeWord?: boolean;
	regex?: boolean;
	nonce: number;
}

export interface ThreadSearchMatch {
	turn_id?: string;
	turn_idx: number;
	source: 'title' | 'prompt' | 'reply' | 'tool' | 'system';
	step_id?: string;
	step_kind?: string;
	step_label?: string;
	snippet: string;
	match_start: number;
	match_end: number;
}

export interface ThreadSearchResult {
	thread: ThreadSummary;
	match_count: number;
	title_match?: boolean;
	matches: ThreadSearchMatch[];
	/** True when this hit came from local device cache on a resting/stopped machine. */
	cached?: boolean;
	/** Machine state when known, used to label frozen/paused/stopped hits quietly. */
	machine_state?: 'running' | 'paused' | 'frozen' | 'stopped';
}

export interface ThreadSearchResponse {
	query: string;
	total_threads: number;
	total_matches: number;
	results: ThreadSearchResult[];
	/** Resting/stopped machines searched from local device cache without waking. */
	resting_searched?: number;
	/** Resting/stopped machines searched by synced titles only (no message bodies saved on this device). */
	resting_titles_only?: number;
	/** Resting/stopped machines with no cached threads on this device. */
	resting_uncached?: number;
	/** Total resting/stopped machines not queried live. */
	resting_total?: number;
	/** Running machines beyond the parallel live-search limit that were not queried. */
	skipped_running?: number;
	/** Running machines whose live search failed; their saved threads were searched on this device. */
	unanswered_machines?: string[];
	/** Resting/stopped machines with no archived threads in the Desktop local archive. */
	uncached_resting_machines?: string[];
}

/** What a thread was about, small enough to keep for every thread. */
export interface ThreadDigest {
	machine: string;
	id: string;
	title: string;
	settled: boolean;
	updated_at: string;
	opening_prompt: string;
	last_prompt: string;
	edited_files: string[];
}

export interface FindThreadCandidate {
	key: string;
	machine: string;
	id: string;
	title: string;
	settled: boolean;
	updated_at: string;
	opening_prompt?: string;
	last_prompt?: string;
	edited_files?: string[];
}

export interface FindThreadsRequest {
	query: string;
	candidates: FindThreadCandidate[];
	limit?: number;
}

export interface FindThreadHit {
	key: string;
	machine: string;
	id: string;
}

export interface FindThreadsResponse {
	query: string;
	hits: FindThreadHit[];
	model?: string;
	/** True when no model answered and the hits come from shared words. */
	fallback?: boolean;
	duration_ms?: number;
}
