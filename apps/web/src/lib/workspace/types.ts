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
export type EffortLevel = 'low' | 'medium' | 'high' | 'max';
export type ReasoningEffort = EffortLevel;
export type ApprovalDecision = 'grant' | 'allow_once' | 'allow_session' | 'deny';
export type ThreadBucket = 'needs_you' | 'active' | 'ready' | 'settled';
export type InspectorMode = 'preview' | 'browser' | 'machine' | 'file';
export type RailGroupMode = 'machine' | 'recent';
export type MobileTab = 'inbox' | 'chat' | 'preview' | 'project';
export type MachineInspectorTab = 'overview' | 'access' | 'automations' | 'snapshots';
export type LifecycleAction = 'wake' | 'freeze' | 'pause' | 'start' | 'stop' | 'keep_awake';

export function normalizeInspectorMode(raw: string | null | undefined): InspectorMode | undefined {
	if (!raw) return undefined;
	if (raw === 'preview' || raw === 'browser' || raw === 'machine' || raw === 'file') return raw;
	return undefined;
}
export type GitStageAction = 'stage' | 'unstage' | 'discard';
export type SseStatus = 'connected' | 'reconnecting' | 'offline';
export type PreviewTarget = { kind: 'port'; port: number } | { kind: 'browser' };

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

export interface MachinePreferences {
	notify_when_away: boolean;
	notify_channels_configured?: boolean;
}

export interface ThreadSummary {
	id: string;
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
	status_line?: string;
	pinned: boolean;
	settled: boolean;
	trigger_origin?: TriggerOrigin;
	diff_additions: number;
	diff_deletions: number;
	turn_count: number;
	context_tokens: number;
	output_tokens: number;
	updated_at: string;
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
	substeps?: ToolStep[];
}

export interface TurnBlock {
	kind: 'text' | 'step';
	text?: string;
	step_id?: string;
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
	created_at: string;
	duration_ms?: number;
	steps: ToolStep[];
	blocks?: TurnBlock[];
	assistant_md: string;
	streaming: boolean;
	edited_files: string[];
	executed_model?: string;
	context_tokens: number;
	output_tokens: number;
	approval?: PendingApproval;
}

export interface QueuedMessage {
	id: string;
	text: string;
	attachments?: AttachmentRef[];
	created_at: string;
}

export interface ThreadDetail extends ThreadSummary {
	turns: Turn[];
	queue: QueuedMessage[];
	pending_approvals: PendingApproval[];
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
	queue: QueuedMessage[];
	pending_approvals: PendingApproval[];
}

export interface PendingApproval {
	id: string;
	machine: string;
	thread_id: string;
	kind: 'connector_grant' | 'tool_exec' | 'secret';
	connector?: string;
	provider_kind?: string;
	scope?: string;
	scope_description?: string;
	duration_s?: number;
	tool_name?: string;
	tool_pattern?: string;
	command?: string;
	reason: string;
	confirm_web_only?: boolean;
	decision_scope?: 'once' | 'session';
	status: 'pending' | 'granted' | 'denied';
	created_at: string;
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
	agent: AgentKind;
	model?: string;
	prompt?: string;
	enabled: boolean;
	last_run?: TriggerRun;
}

export interface CreateTriggerRequest {
	name: string;
	kind: 'schedule';
	spec: string;
	agent: AgentKind;
	prompt: string;
	enabled?: boolean;
}

export interface UpdateTriggerRequest {
	enabled?: boolean;
	name?: string;
	spec?: string;
	agent?: AgentKind;
	prompt?: string;
}

export interface TriggerRun {
	id: string;
	trigger_id: string;
	trigger_name: string;
	status: 'running' | 'ok' | 'error';
	started_at: string;
	duration_ms?: number;
	wake_ms?: number;
	thread_id?: string;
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
	agent?: AgentKind;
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

export interface AgentOption {
	kind: AgentKind;
	label: string;
	installed: boolean;
	models: AgentModelOption[];
	default_model: string;
}

export interface HealthResponse {
	ok: boolean;
	mode: 'local' | 'hosted';
	local_machine: string;
	preview_origin: string;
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
	mode: 'send' | 'steer' | 'queue';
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
	agent?: AgentKind;
	model?: string;
	effort?: EffortLevel;
	worktree?: string;
	access_mode?: AccessMode;
}

export interface ApprovalDecisionRequest {
	decision: ApprovalDecision;
	allow_session?: boolean;
	approval_scope?: 'once' | 'session';
	duration_s?: number;
	scope?: string;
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
		| 'thread.delta'
		| 'approval.updated'
		| 'governance.updated'
		| 'git.updated'
		| 'ports.updated';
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
