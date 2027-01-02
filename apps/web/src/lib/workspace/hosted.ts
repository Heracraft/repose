import * as apiClient from '$lib/api/client';
import { ApiError, NetworkError } from '$lib/api/errors';
import { remoteForApi } from '$lib/format';
import { parseGitHubRepo } from '$lib/githubRepo';
import type {
	ConnectorGrant as ApiConnectorGrant,
	Project,
	ProjectConnector,
	Question,
	SizeClass,
	Snapshot as ApiSnapshot,
	Trigger as ApiTrigger,
	TriggerRun as ApiTriggerRun,
	WebhookRoute as ApiWebhookRoute
} from '$lib/api/types';
import { workspaceMode } from './mode.svelte';
import type {
	AgentKind,
	ApprovalDecisionRequest,
	ApprovalDecisionResponse,
	ConnectorGrant,
	CreateMachineRequest,
	FleetResponse,
	FsBreadcrumb,
	LifecycleAction,
	Machine,
	MachineGovernance,
	PendingApproval,
	Snapshot,
	TriggerDef,
	TriggerRun,
	WebhookRoute
} from './types';

export const SIZE_MEMORY_MB: Record<SizeClass, number> = {
	tiny: 2048,
	small: 4096,
	large: 8192,
	xl: 16384
};

const KNOWN_CONNECTOR_KINDS = new Set<ConnectorGrant['kind']>([
	'aws',
	'cloudflare',
	'coolify',
	'github',
	'grafana',
	'azure',
	'gcp'
]);

const KNOWN_AGENT_KINDS = new Set<AgentKind>([
	'claude',
	'codex',
	'opencode',
	'gemini',
	'agy',
	'pi'
]);

/** Maps a control-plane Project row into the Workspace Machine shape (Spec Section 7.2). */
export function projectToMachine(project: Project, pendingApprovals = 0): Machine {
	const memBytes = project.vm?.mem_bytes;
	const memoryMb =
		typeof memBytes === 'number' && memBytes > 0
			? Math.round(memBytes / (1024 * 1024))
			: (SIZE_MEMORY_MB[project.class] ?? 4096);

	const memoryUsedMb =
		typeof project.mem_used_bytes === 'number' && project.mem_used_bytes > 0
			? Math.round(project.mem_used_bytes / (1024 * 1024))
			: 0;

	const diskGb = Math.round((project.volume_bytes || 0) / 1024 ** 3);
	const diskUsedGb =
		typeof project.disk_used_bytes === 'number' && project.disk_used_bytes > 0
			? Math.round((project.disk_used_bytes / 1024 ** 3) * 10) / 10
			: 0;

	return {
		slug: project.slug,
		name: project.name,
		state: project.state,
		resting: project.resting
			? { since: project.resting.since, tier: project.resting.tier ?? 'paused' }
			: undefined,
		size: project.sized === false ? 'owned' : project.class,
		host_name: project.host_name,
		is_local: false,
		memory_mb: memoryMb,
		memory_used_mb: memoryUsedMb,
		disk_gb: diskGb,
		disk_used_gb: diskUsedGb,
		keep_awake: Boolean(project.keep_awake),
		default_repo: project.checkout || project.remote_url || '',
		active_ports: 0,
		pending_approvals: pendingApprovals,
		active_threads: project.signals?.agents?.filter((a) => a.state === 'working').length ?? 0
	};
}

/** Maps a control-plane repose-ask Question into Workspace PendingApproval (Spec Section 7.2). */
export function questionToPendingApproval(q: Question, machineSlug: string): PendingApproval {
	const kind: PendingApproval['kind'] = q.grant
		? 'connector_grant'
		: q.secret
			? 'secret'
			: 'question';
	const options =
		kind === 'question' && Array.isArray(q.options) && q.options.length > 0
			? q.options.filter((o) => typeof o === 'string' && o.length > 0)
			: undefined;
	return {
		id: q.id,
		machine: machineSlug || q.project,
		thread_id: '',
		kind,
		connector: q.grant?.connector ?? (q.secret || undefined),
		provider_kind: q.grant?.kind,
		scope: q.grant?.scope,
		scope_description: q.grant?.scope_description,
		duration_s: q.grant?.duration_s,
		...(q.grant ? { fixed_duration: true } : {}),
		confirm_web_only: q.grant?.confirm,
		...(options && options.length > 0 ? { options } : {}),
		...(q.agent ? { agent: q.agent } : {}),
		...(q.window ? { window: q.window } : {}),
		...(q.link ? { link: q.link } : {}),
		...(!q.secret && q.answer ? { answer: q.answer } : {}),
		reason: q.text,
		status: q.state === 'pending' ? 'pending' : q.state === 'answered' ? 'granted' : 'denied',
		created_at: q.created_at
	};
}

/** True only when a machine is actively running and not paused/frozen. */
export function isMachineReachable(machine: Machine | undefined): boolean {
	return Boolean(machine && machine.state === 'running' && !machine.resting);
}

/** Selects the best default machine slug in hosted mode: first running non-resting, else first running, else first. */
export function pickDefaultHostedSlug(machines: readonly Machine[]): string {
	return (
		machines.find((m) => m.state === 'running' && !m.resting)?.slug ??
		machines.find((m) => m.state === 'running')?.slug ??
		machines[0]?.slug ??
		''
	);
}

export interface ParsedWorkspaceError {
	message: string;
	code?: string;
	hint?: string;
	pendingBaseVersion?: string | null;
	displayPath?: string;
	parentPath?: string;
	breadcrumbs?: FsBreadcrumb[];
	approval?: PendingApproval;
}

function parseFsBreadcrumbs(raw: unknown): FsBreadcrumb[] | undefined {
	if (!Array.isArray(raw)) return undefined;
	const crumbs: FsBreadcrumb[] = [];
	for (const item of raw) {
		if (!item || typeof item !== 'object') continue;
		const rec = item as Record<string, unknown>;
		if (typeof rec.name === 'string' && typeof rec.path === 'string' && rec.name) {
			crumbs.push({ name: rec.name, path: rec.path });
		}
	}
	return crumbs.length > 0 ? crumbs : undefined;
}

/**
 * Parses both flat guest/proxy errors `{ error, code, pending_base_version }`
 * and standard control-plane API errors `{ error: { code, message, detail } }`.
 */
export function parseWorkspaceErrorBody(
	status: number,
	data: unknown,
	fallbackText?: string
): ParsedWorkspaceError {
	let message = fallbackText?.trim() || `Request failed (${status})`;
	let code: string | undefined;
	let hint: string | undefined;
	let pendingBaseVersion: string | null | undefined;
	let displayPath: string | undefined;
	let parentPath: string | undefined;
	let breadcrumbs: FsBreadcrumb[] | undefined;
	let approval: PendingApproval | undefined;

	if (data && typeof data === 'object') {
		const rec = data as Record<string, unknown>;
		if (rec.approval && typeof rec.approval === 'object') {
			const ap = rec.approval as Partial<PendingApproval>;
			if (typeof ap.id === 'string' && typeof ap.status === 'string') {
				approval = ap as PendingApproval;
			}
		}
		if (rec.error && typeof rec.error === 'object') {
			const nested = rec.error as Record<string, unknown>;
			if (typeof nested.message === 'string' && nested.message) {
				message = nested.message;
			}
			if (typeof nested.code === 'string' && nested.code) {
				code = nested.code;
			}
			if (typeof nested.hint === 'string' && nested.hint) {
				hint = nested.hint;
			}
			if (nested.detail && typeof nested.detail === 'object') {
				const detail = nested.detail as Record<string, unknown>;
				if (typeof detail.pending_base_version === 'string') {
					pendingBaseVersion = detail.pending_base_version;
				} else if (detail.pending_base_version === null) {
					pendingBaseVersion = null;
				}
				if (!hint && typeof detail.hint === 'string' && detail.hint) {
					hint = detail.hint;
				}
				if (typeof detail.display_path === 'string' && detail.display_path) {
					displayPath = detail.display_path;
				}
				if (typeof detail.parent_path === 'string' && detail.parent_path) {
					parentPath = detail.parent_path;
				}
				breadcrumbs = parseFsBreadcrumbs(detail.breadcrumbs);
			}
		} else {
			if (typeof rec.error === 'string' && rec.error) {
				message = rec.error;
			} else if (typeof rec.message === 'string' && rec.message) {
				message = rec.message;
			}
			if (typeof rec.code === 'string' && rec.code) {
				code = rec.code;
			}
		}

		if (!hint && typeof rec.hint === 'string' && rec.hint) {
			hint = rec.hint;
		}
		if (pendingBaseVersion === undefined) {
			if (typeof rec.pending_base_version === 'string') {
				pendingBaseVersion = rec.pending_base_version;
			} else if (rec.pending_base_version === null) {
				pendingBaseVersion = null;
			}
		}
		if (!displayPath && typeof rec.display_path === 'string' && rec.display_path) {
			displayPath = rec.display_path;
		}
		if (!parentPath && typeof rec.parent_path === 'string' && rec.parent_path) {
			parentPath = rec.parent_path;
		}
		if (!breadcrumbs) {
			breadcrumbs = parseFsBreadcrumbs(rec.breadcrumbs);
		}
	}

	return {
		message,
		code,
		...(hint ? { hint } : {}),
		pendingBaseVersion,
		...(displayPath ? { displayPath } : {}),
		...(parentPath ? { parentPath } : {}),
		...(breadcrumbs ? { breadcrumbs } : {}),
		...(approval ? { approval } : {})
	};
}

function normalizeConnectorKind(raw: string): ConnectorGrant['kind'] {
	const lower = raw.toLowerCase() as ConnectorGrant['kind'];
	return KNOWN_CONNECTOR_KINDS.has(lower) ? lower : 'github';
}

function normalizeAgentKind(raw?: string): AgentKind {
	const lower = (raw ?? '').toLowerCase() as AgentKind;
	return KNOWN_AGENT_KINDS.has(lower) ? lower : 'claude';
}

export function mapProjectConnectorToWorkspaceGrant(
	pc: ProjectConnector,
	liveGrants: readonly ApiConnectorGrant[]
): ConnectorGrant {
	const live = liveGrants.find((g) => g.connector === pc.name && g.state === 'live');
	return {
		id: live?.id ?? `conn:${pc.name}`,
		connector: pc.name,
		kind: normalizeConnectorKind(pc.kind),
		health: pc.state,
		status: pc.grant,
		scope: pc.scope ?? live?.scope,
		available_scopes: (pc.scopes ?? []).map((name) => ({ name, description: '' })),
		expires_at: pc.expires_at ?? live?.expires_at,
		standing: live?.granted_via === 'standing'
	};
}

export function mapApiWebhookToWorkspaceWebhook(w: ApiWebhookRoute): WebhookRoute {
	return {
		id: w.route_id,
		name: w.name,
		url: w.url,
		target_port: w.port,
		allow_start: w.allow_start,
		last_delivery_at: w.last_delivery?.at,
		last_status: w.last_delivery?.status
	};
}

export function mapApiTriggerToWorkspaceTrigger(t: ApiTrigger): TriggerDef {
	return {
		id: t.trigger_id,
		name: t.name,
		kind: t.kind === 'route' ? 'webhook' : 'schedule',
		spec: t.spec ?? t.route?.name ?? '',
		zone: t.zone,
		next_at: t.next_at,
		agent: normalizeAgentKind(t.agent),
		enabled: t.enabled,
		headless: t.headless,
		allow_start: t.allow_start,
		stop_after: t.stop_after,
		last_run: t.last_run ? mapApiTriggerRunToWorkspaceRun(t.last_run) : undefined
	};
}

export function mapApiTriggerRunToWorkspaceRun(r: ApiTriggerRun): TriggerRun {
	const status: TriggerRun['status'] =
		r.state === 'done'
			? 'ok'
			: r.state === 'failed' || r.state === 'timeout'
				? 'error'
				: r.state === 'skipped'
					? 'skipped'
					: 'running';
	let durationMs: number | undefined;
	if (r.started_at && r.finished_at) {
		const diff = Date.parse(r.finished_at) - Date.parse(r.started_at);
		if (Number.isFinite(diff) && diff >= 0) durationMs = diff;
	}
	const threadId = r.window?.startsWith('ws:') ? r.window.slice(3) : undefined;
	return {
		id: r.run_id,
		trigger_id: r.trigger_id ?? r.trigger,
		trigger_name: r.trigger,
		status,
		started_at: r.started_at ?? r.created_at,
		duration_ms: durationMs,
		thread_id: threadId,
		window: r.window,
		summary: r.summary,
		reason: r.reason
	};
}

export function mapApiSnapshotToWorkspaceSnapshot(s: ApiSnapshot): Snapshot {
	const isManual = s.reason === 'manual' || s.reason === 'user';
	return {
		id: s.id,
		label: s.reason || 'Snapshot',
		kind: isManual ? 'manual' : 'auto',
		size_mb: Math.max(1, Math.round((s.bytes || 0) / (1024 * 1024))),
		created_at: s.created_at
	};
}

// ---------- Control-plane Caches (Bounded) ----------

const MAX_QUESTION_CACHE = 200;
const controlPlaneQuestions = new Map<string, Question>();
const hostedTriggersByMachine = new Map<string, Map<string, ApiTrigger>>();
let lastBrowserView: { slug: string; wsUrl: string; mintedAt: number } | null = null;

const BROWSER_TICKET_FRESH_MS = 15_000;

export function rememberControlPlaneQuestions(
	questions: readonly Question[],
	replaceAll = false
): void {
	if (replaceAll) {
		controlPlaneQuestions.clear();
	}
	for (const q of questions) {
		controlPlaneQuestions.set(q.id, q);
	}
	while (controlPlaneQuestions.size > MAX_QUESTION_CACHE) {
		const oldest = controlPlaneQuestions.keys().next().value;
		if (!oldest) break;
		controlPlaneQuestions.delete(oldest);
	}
}

export function getControlPlaneQuestion(id: string): Question | undefined {
	return controlPlaneQuestions.get(id);
}

export function deleteControlPlaneQuestion(id: string): void {
	controlPlaneQuestions.delete(id);
}

export function clearControlPlaneCaches(): void {
	controlPlaneQuestions.clear();
	hostedTriggersByMachine.clear();
	lastBrowserView = null;
}

export function rememberHostedTriggers(machineSlug: string, triggers: readonly ApiTrigger[]): void {
	const byId = new Map<string, ApiTrigger>();
	for (const t of triggers) {
		byId.set(t.trigger_id, t);
		byId.set(t.name, t);
	}
	hostedTriggersByMachine.set(machineSlug, byId);
}

export function resolveHostedTriggerName(machineSlug: string, triggerId: string): string {
	return hostedTriggersByMachine.get(machineSlug)?.get(triggerId)?.name ?? triggerId;
}

// ---------- Hosted Control-Plane Operations ----------

export async function fetchHostedFleet(opts?: {
	passive?: boolean;
}): Promise<FleetResponse & { local_slug: string }> {
	let questionsLoaded = true;
	const [projects, questions] = await Promise.all([
		apiClient.listProjects(opts?.passive ? { passive: true } : undefined),
		apiClient.listQuestions('pending', { passive: true }).catch(() => {
			questionsLoaded = false;
			return [] as Question[];
		})
	]);

	workspaceMode.registerProjects(projects);
	if (questionsLoaded) {
		rememberControlPlaneQuestions(questions, true);
	}

	const slugById = new Map(projects.map((p) => [p.id, p.slug]));
	const pendingApprovals: PendingApproval[] = [];
	const pendingByProject = new Map<string, number>();
	for (const q of questions) {
		if (q.state !== 'pending') continue;
		pendingByProject.set(q.project_id, (pendingByProject.get(q.project_id) ?? 0) + 1);
		pendingApprovals.push(questionToPendingApproval(q, slugById.get(q.project_id) ?? q.project));
	}

	const machines = projects.map((p) => projectToMachine(p, pendingByProject.get(p.id) ?? 0));
	const needsYouCount = pendingApprovals.length;
	const activeCount = machines.reduce((acc, m) => acc + (m.active_threads || 0), 0);

	return {
		machines,
		needs_you_count: needsYouCount,
		active_count: activeCount,
		pending_approvals: pendingApprovals,
		local_slug: pickDefaultHostedSlug(machines)
	};
}

export async function fetchHostedGovernance(machineSlug: string): Promise<MachineGovernance> {
	const projectId = workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId) {
		throw new Error(`Unknown machine: ${machineSlug}`);
	}

	const [connectors, liveGrants, questions, webhooks, triggers, triggerRuns, snapshots] =
		await Promise.all([
			apiClient.listProjectConnectors(projectId, { passive: true }).catch(() => []),
			apiClient.listProjectGrants(projectId, { passive: true }).catch(() => []),
			apiClient.listProjectQuestions(projectId, true, { passive: true }).catch(() => []),
			apiClient.listWebhooks(projectId).catch(() => []),
			apiClient.listTriggers(projectId).catch(() => []),
			apiClient.listTriggerRuns(projectId, undefined, 25).catch(() => []),
			apiClient.listSnapshots(projectId).catch(() => [])
		]);

	rememberControlPlaneQuestions(questions, false);
	rememberHostedTriggers(machineSlug, triggers);

	return {
		machine: machineSlug,
		connectors: connectors.map((c) => mapProjectConnectorToWorkspaceGrant(c, liveGrants)),
		pending_approvals: questions
			.filter((q) => q.state === 'pending')
			.map((q) => questionToPendingApproval(q, machineSlug)),
		mcp_servers: [],
		webhooks: webhooks.map(mapApiWebhookToWorkspaceWebhook),
		triggers: triggers.map(mapApiTriggerToWorkspaceTrigger),
		trigger_runs: triggerRuns.map(mapApiTriggerRunToWorkspaceRun),
		snapshots: snapshots.map(mapApiSnapshotToWorkspaceSnapshot)
	};
}

export function isClosedQuestionApiError(err: unknown): boolean {
	if (err instanceof ApiError) {
		return err.code === 'conflict' || err.status === 409 || err.status === 404 || err.status === 410;
	}
	if (err && typeof err === 'object' && 'status' in err) {
		const status = (err as { status?: unknown }).status;
		const code = (err as { code?: unknown }).code;
		return code === 'conflict' || status === 409 || status === 404 || status === 410;
	}
	return false;
}

/**
 * Extracts a settled PendingApproval from a 409/404/410 control-plane question
 * or guest questionnaire error so Workspace removes stale cards cleanly.
 */
export function extractClosedApprovalFromError(
	err: unknown,
	machineSlug: string,
	approvalId: string,
	fallback?: Partial<PendingApproval>
): PendingApproval | undefined {
	if (!isClosedQuestionApiError(err)) return undefined;
	deleteControlPlaneQuestion(approvalId);
	if (err && typeof err === 'object' && 'approval' in err) {
		const ap = (err as { approval?: PendingApproval }).approval;
		if (ap && typeof ap.id === 'string' && ap.status !== 'pending') {
			return ap;
		}
	}
	const rawQ = err instanceof ApiError ? (err.detail?.question as Question | undefined) : undefined;
	if (rawQ && typeof rawQ === 'object' && typeof rawQ.id === 'string') {
		const mapped = questionToPendingApproval(rawQ, machineSlug);
		if (mapped.status !== 'pending') {
			return mapped;
		}
	}
	return {
		id: approvalId,
		machine: fallback?.machine || machineSlug,
		thread_id: fallback?.thread_id ?? '',
		kind: fallback?.kind ?? 'question',
		connector: fallback?.connector,
		provider_kind: fallback?.provider_kind,
		scope: fallback?.scope,
		scope_description: fallback?.scope_description,
		duration_s: fallback?.duration_s,
		fixed_duration: fallback?.fixed_duration,
		agent: fallback?.agent,
		window: fallback?.window,
		reason: fallback?.reason ?? '',
		status: 'denied',
		created_at: fallback?.created_at ?? new Date().toISOString()
	};
}

export async function decideHostedControlPlaneQuestion(
	q: Question,
	machineSlug: string,
	body: ApprovalDecisionRequest
): Promise<ApprovalDecisionResponse> {
	const isCancel = body.decision === 'deny' || body.decision === 'dismiss';
	let updated: Question;
	try {
		if (q.grant) {
			const answer = isCancel ? 'Deny' : 'Grant';
			updated = await apiClient.answerQuestion(q.project_id, q.id, answer);
		} else if (q.secret) {
			if (isCancel) {
				updated = await apiClient.cancelQuestion(q.project_id, q.id);
			} else {
				const encoded = body.secret_value_b64?.trim();
				if (!encoded) {
					throw new Error('Enter a secret value before saving.');
				}
				updated = await apiClient.answerSecretQuestion(q.project_id, q.id, encoded);
			}
		} else if (isCancel) {
			updated = await apiClient.cancelQuestion(q.project_id, q.id);
		} else {
			const answer = body.answer?.trim();
			if (!answer) {
				throw new Error('Enter an answer before sending.');
			}
			updated = await apiClient.answerQuestion(q.project_id, q.id, answer);
		}
	} catch (err) {
		if (isClosedQuestionApiError(err)) {
			deleteControlPlaneQuestion(q.id);
		}
		throw err;
	}
	deleteControlPlaneQuestion(q.id);
	return {
		approval: questionToPendingApproval(updated, machineSlug)
	};
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/**
 * Fallback for hosted control-plane questions/grants/secrets when the in-memory
 * question map missed (e.g. transient poll error or cross-tab cache race). Only
 * triggers for UUID approval IDs so guest-local tool_exec IDs still route to the guest.
 */
export async function decideHostedControlPlaneQuestionFallback(
	machineSlug: string,
	approvalId: string,
	body: ApprovalDecisionRequest
): Promise<ApprovalDecisionResponse | undefined> {
	if (!UUID_RE.test(approvalId)) return undefined;
	if (body.decision === 'allow_once' || body.decision === 'allow_session') return undefined;
	const projectId = workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId) return undefined;
	const isCancel = body.decision === 'deny' || body.decision === 'dismiss';
	let updated: Question;
	try {
		if (body.kind === 'secret' || body.secret_value_b64 !== undefined) {
			if (isCancel) {
				updated = await apiClient.cancelQuestion(projectId, approvalId);
			} else {
				const encoded = body.secret_value_b64?.trim();
				if (!encoded) {
					throw new Error('Enter a secret value before saving.');
				}
				updated = await apiClient.answerSecretQuestion(projectId, approvalId, encoded);
			}
		} else if (
			body.kind === 'question' ||
			body.answer !== undefined ||
			body.decision === 'answer' ||
			body.decision === 'dismiss'
		) {
			if (isCancel) {
				updated = await apiClient.cancelQuestion(projectId, approvalId);
			} else {
				const answer = body.answer?.trim();
				if (!answer) {
					throw new Error('Enter an answer before sending.');
				}
				updated = await apiClient.answerQuestion(projectId, approvalId, answer);
			}
		} else {
			const answer = isCancel ? 'Deny' : 'Grant';
			updated = await apiClient.answerQuestion(projectId, approvalId, answer);
		}
	} catch (err) {
		if (isClosedQuestionApiError(err)) {
			deleteControlPlaneQuestion(approvalId);
		}
		throw err;
	}
	deleteControlPlaneQuestion(approvalId);
	return {
		approval: questionToPendingApproval(updated, machineSlug)
	};
}

/** Keeps a hosted control-plane question open while the user types an answer. */
export async function holdHostedControlPlaneQuestion(
	machineSlug: string,
	approvalId: string
): Promise<void> {
	const cached = getControlPlaneQuestion(approvalId);
	const projectId = cached?.project_id ?? workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId || (!cached && !UUID_RE.test(approvalId))) return;
	try {
		await apiClient.holdQuestion(projectId, approvalId);
	} catch (err) {
		if (isClosedQuestionApiError(err)) {
			deleteControlPlaneQuestion(approvalId);
		}
		throw err;
	}
}

export async function createHostedMachine(
	body: CreateMachineRequest
): Promise<{ machine: Machine }> {
	const rawRepo = body.repo?.trim() || '';
	const parsedGitHub = rawRepo ? parseGitHubRepo(rawRepo) : null;
	const remoteUrl = parsedGitHub
		? parsedGitHub.remoteUrl
		: rawRepo
			? remoteForApi(rawRepo)
			: undefined;
	const shouldClone = Boolean(parsedGitHub && (body.clone ?? true));
	const tz =
		typeof Intl !== 'undefined'
			? Intl.DateTimeFormat().resolvedOptions().timeZone || undefined
			: undefined;

	const project = await apiClient.createProject({
		name: body.name,
		class: body.size,
		...(remoteUrl ? { remote_url: remoteUrl } : undefined),
		...(shouldClone ? { clone: true } : undefined),
		...(tz ? { tz } : undefined),
		...(body.placement ? { placement: body.placement } : undefined),
		...(body.host ? { host: body.host } : undefined)
	});
	workspaceMode.registerProject(project);
	return { machine: projectToMachine(project) };
}

export async function waitForOp(
	projectId: string,
	opId: string,
	timeoutMs = 180_000,
	maxBlips = 5
): Promise<void> {
	const deadline = Date.now() + timeoutMs;
	let consecutiveTransientErrors = 0;
	while (Date.now() < deadline) {
		try {
			const status = await apiClient.getOp(projectId, opId);
			consecutiveTransientErrors = 0;
			if (status.state === 'done') return;
			if (status.state === 'error') {
				// The api sends {code, message} (internal/api's opJSON), though OpStatus says a string.
				const e = status.error as string | { message?: string } | undefined;
				throw new Error((typeof e === 'string' ? e : e?.message) || 'Machine operation failed');
			}
		} catch (err) {
			// Tolerate brief offline/network/5xx hiccups while polling an in-flight op;
			// rethrow definite op errors or 4xx API errors immediately.
			const isTransient =
				err instanceof NetworkError ||
				err instanceof TypeError ||
				(err instanceof ApiError && err.status >= 500);
			if (!isTransient) {
				throw err;
			}
			consecutiveTransientErrors += 1;
			if (consecutiveTransientErrors >= maxBlips) {
				throw err;
			}
		}
		await new Promise((r) => setTimeout(r, 1200));
	}
	throw new Error('Machine operation timed out');
}

export async function runHostedLifecycle(
	machineSlug: string,
	action: LifecycleAction,
	keepAwake?: boolean,
	opts?: { swapFreezeProjectIds?: string[] }
): Promise<{ machine: Machine }> {
	const projectId = workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId) {
		throw new Error(`Unknown machine: ${machineSlug}`);
	}

	let project: Project;
	switch (action) {
		case 'wake': {
			await apiClient.wakeProject(projectId, opts);
			project = await apiClient.getProject(projectId);
			break;
		}
		case 'start': {
			const { op_id } = await apiClient.startProject(projectId, opts);
			if (op_id) await waitForOp(projectId, op_id, 180_000);
			project = await apiClient.getProject(projectId);
			break;
		}
		case 'freeze': {
			await apiClient.freezeProject(projectId);
			project = await apiClient.getProject(projectId);
			break;
		}
		case 'stop': {
			const { op_id } = await apiClient.stopProject(projectId);
			// Stop snapshots on large volumes can take 2-3+ minutes; avoid timing out prematurely.
			if (op_id) await waitForOp(projectId, op_id, 300_000);
			project = await apiClient.getProject(projectId);
			break;
		}
		case 'keep_awake': {
			project = await apiClient.patchProject(projectId, { keep_awake: keepAwake });
			break;
		}
		default: {
			project = await apiClient.getProject(projectId);
			break;
		}
	}

	workspaceMode.registerProject(project);
	const pending = Array.from(controlPlaneQuestions.values()).filter(
		(q) => q.project_id === project.id && q.state === 'pending'
	).length;
	return { machine: projectToMachine(project, pending) };
}

/** Restarts a running hosted machine (stop -> start) to pick up a new base image or Workspace daemon. */
export async function restartHostedMachine(machineSlug: string): Promise<{ machine: Machine }> {
	const projectId = workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId) {
		throw new Error(`Unknown machine: ${machineSlug}`);
	}

	const current = await apiClient.getProject(projectId);
	if (current.state !== 'stopped') {
		const stopRes = await apiClient.stopProject(projectId, false);
		if (stopRes.op_id) {
			await waitForOp(projectId, stopRes.op_id, 60_000);
		}
	}

	const startRes = await apiClient.startProject(projectId);
	if (startRes.op_id) {
		await waitForOp(projectId, startRes.op_id, 90_000);
	}
	return { machine: await readHostedMachine(projectId) };
}

async function readHostedMachine(projectId: string): Promise<Machine> {
	const project = await apiClient.getProject(projectId);
	workspaceMode.registerProject(project);
	const pending = Array.from(controlPlaneQuestions.values()).filter(
		(q) => q.project_id === project.id && q.state === 'pending'
	).length;
	return projectToMachine(project, pending);
}

// Giving up between the stop and the start leaves the machine off, so a size change waits
// longer than a restart does: a machine gets a minute to shut down, and the api may be away
// for 30 seconds (a laptop between two networks), as Repose Desktop's daemon allows.
const SIZE_STOP_TIMEOUT_MS = 180_000;
const SIZE_START_TIMEOUT_MS = 300_000;
const SIZE_MAX_BLIPS = 25;

/**
 * Changes a hosted machine's size, as `repose resize --size` does (DECISIONS I-260). The api
 * takes a new size only while the machine is stopped, so a running one is stopped, changed and
 * started again. A stopped one takes the size and stays stopped.
 */
export async function changeHostedMachineSize(
	machineSlug: string,
	size: SizeClass
): Promise<{ machine: Machine }> {
	const projectId = workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId) {
		throw new Error(`Unknown machine: ${machineSlug}`);
	}

	const project = await apiClient.getProject(projectId);
	if (project.class !== size) {
		if (project.state === 'running') {
			await restartAtSize(project, size);
		} else if (project.state === 'stopped') {
			await apiClient.patchProject(projectId, { class: size });
		} else {
			throw new Error(
				`${project.slug} is ${project.state}. Its size can be changed once it is running or stopped.`
			);
		}
	}
	return { machine: await readHostedMachine(projectId) };
}

async function restartAtSize(project: Project, size: SizeClass): Promise<void> {
	const { id, slug, class: was } = project;
	try {
		const stop = await apiClient.stopProject(id, false);
		if (stop.op_id) await waitForOp(id, stop.op_id, SIZE_STOP_TIMEOUT_MS, SIZE_MAX_BLIPS);
	} catch (err) {
		throw leadError(`${slug} did not finish stopping, so it is still ${was}.`, err);
	}
	// Changed or refused, the machine was running and starts again.
	let refusal: unknown;
	try {
		await apiClient.patchProject(id, { class: size });
	} catch (err) {
		refusal = err;
	}
	try {
		const start = await apiClient.startProject(id);
		if (start.op_id) await waitForOp(id, start.op_id, SIZE_START_TIMEOUT_MS, SIZE_MAX_BLIPS);
	} catch (err) {
		throw refusal
			? leadError(`${slug} is still ${was}, and it did not start again.`, refusal)
			: leadError(`${slug} is ${size} now, but it did not finish starting.`, err);
	}
	if (refusal) throw refusal;
}

/** `err` with `lead` in front of its message; its code and detail stay. */
function leadError(lead: string, err: unknown): Error {
	if (!(err instanceof Error)) return new Error(lead);
	err.message = `${lead} ${err.message}`;
	return err;
}

export interface MintedHostedBrowserView {
	wsUrl: string;
	resting: boolean;
}

export function clearHostedBrowserViewCache(machineSlug?: string): void {
	if (!machineSlug || lastBrowserView?.slug === machineSlug) {
		lastBrowserView = null;
	}
}

/** Mints a browser view ticket via control-plane API and caches only the active repose_view slug. */
export async function mintHostedBrowserView(
	machineSlug: string,
	opts?: { force?: boolean }
): Promise<MintedHostedBrowserView> {
	if (
		!opts?.force &&
		lastBrowserView &&
		lastBrowserView.slug === machineSlug &&
		Date.now() - lastBrowserView.mintedAt < BROWSER_TICKET_FRESH_MS
	) {
		return { wsUrl: lastBrowserView.wsUrl, resting: false };
	}
	if (lastBrowserView && lastBrowserView.slug !== machineSlug) {
		lastBrowserView = null;
	}
	const projectId = workspaceMode.projectIdForSlug(machineSlug);
	if (!projectId) {
		throw new Error(`Unknown machine: ${machineSlug}`);
	}
	const ticket = await apiClient.mintBrowserView(projectId);
	const wsUrl = apiClient.viewStreamUrl(ticket.stream_path);
	if (ticket.resting) {
		lastBrowserView = null;
		return { wsUrl, resting: true };
	}
	lastBrowserView = { slug: machineSlug, wsUrl, mintedAt: Date.now() };
	return { wsUrl, resting: false };
}

/** Mints a browser view ticket via control-plane API and caches only the active repose_view slug. */
export async function mintHostedBrowserViewUrl(machineSlug: string): Promise<string> {
	const res = await mintHostedBrowserView(machineSlug);
	return res.wsUrl;
}

export function getCachedHostedBrowserWsUrl(machineSlug: string): string {
	return lastBrowserView && lastBrowserView.slug === machineSlug
		? lastBrowserView.wsUrl
		: apiClient.viewStreamUrl('/v1/browser/stream');
}
