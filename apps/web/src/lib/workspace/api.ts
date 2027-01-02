import * as apiClient from '$lib/api/client';
import { ApiError } from '$lib/api/errors';
import { getApiRelay } from '$lib/api/relay';
import type { SizeClass } from '$lib/api/types';
import { getAccessToken } from '$lib/auth.svelte';
import {
	changeHostedMachineSize,
	clearHostedBrowserViewCache,
	createHostedMachine,
	decideHostedControlPlaneQuestion,
	decideHostedControlPlaneQuestionFallback,
	fetchHostedFleet,
	fetchHostedGovernance,
	getCachedHostedBrowserWsUrl,
	getControlPlaneQuestion,
	holdHostedControlPlaneQuestion,
	mapApiTriggerRunToWorkspaceRun,
	mapApiTriggerToWorkspaceTrigger,
	mintHostedBrowserView,
	mintHostedBrowserViewUrl,
	parseWorkspaceErrorBody,
	projectToMachine,
	rememberHostedTriggers,
	resolveHostedTriggerName,
	restartHostedMachine,
	runHostedLifecycle,
	waitForOp
} from './hosted';
import { workspaceHost } from './host';
import { workspaceMode } from './mode.svelte';
import { ptyQuery } from './ptyQuery';
import { daemonCan, daemonLacks, forgetDaemon, type DaemonFeature } from './daemonFeatures';
import { getFinderExcludedMachines, workspaceThreadCache } from './threadCache';
import {
	buildFinderCandidates,
	isAwakeMachine,
	pickFinderMachine,
	type FinderFleet
} from './threadFinder';
import { rankBySharedWords } from './threadMatch';
import type { CommitProof } from './goals';
import { heldMark, spliceLight } from './threadOpen';
import type {
	AccountUsage,
	AgentKind,
	AgentLogin,
	AgentOption,
	AgentRelayResponse,
	AttentionBeat,
	DeskResponse,
	DeskView,
	ApprovalDecisionRequest,
	ApprovalDecisionResponse,
	AsideQuestionRequest,
	AsideQuestionResponse,
	AttachmentRef,
	BatchThreadAction,
	BatchThreadsResponse,
	BrowserStatusResponse,
	BrowserTab,
	BrowserTabActionRequest,
	BrowserTabsResponse,
	CheckpointDiffResponse,
	CompactMutationResponse,
	ConnectorGrant,
	CreateMachineRequest,
	CreateThreadRequest,
	CreateTriggerRequest,
	EffortLevel,
	FindThreadCandidate,
	FindThreadHit,
	FindThreadsRequest,
	FindThreadsResponse,
	FireTriggerResponse,
	FleetResponse,
	ForkThreadRequest,
	FsBreadcrumb,
	FsResponse,
	GitBranchesResponse,
	GitCommitResponse,
	GitDiffResponse,
	GitShipRequest,
	GitShipResponse,
	GitStageAction,
	GitState,
	Goal,
	GoalCheck,
	GoalContext,
	GoalPolicy,
	GoalWorkers,
	GoalStepState,
	HealthResponse,
	LifecycleAction,
	ListeningPort,
	Machine,
	MachineGovernance,
	MachinePreferences,
	MCPListResponse,
	MCPMutationResponse,
	MCPServerItem,
	MCPServerStatus,
	MCPUpsertRequest,
	PendingApproval,
	PreviewMintResponse,
	QueuedMessage,
	RelaySendRequest,
	RelaySendResponse,
	RerunTurnRequest,
	RewindThreadRequest,
	RewindThreadResponse,
	ScreenshotCaptureRequest,
	ScreenshotCaptureResponse,
	SendMessageRequest,
	SkillOption,
	SlashCommandOption,
	Snapshot,
	SseStatus,
	SuggestDoneRequest,
	SuggestDoneResponse,
	StartGoalRequest,
	TerminalWindow,
	WorkspaceScript,
	DetectedScript,
	ThreadCheckpointsResponse,
	ThreadDetail,
	ThreadDigest,
	ThreadSearchResponse,
	ThreadSearchResult,
	ThreadSearchScope,
	ThreadSummary,
	ToolStep,
	TriggerDef,
	Turn,
	UpdateThreadRequest,
	UpdateTriggerRequest,
	WakeGoalResult,
	WorkspaceEvent
} from './types';

function coerceArray<T>(value: T[] | null | undefined): T[] {
	return Array.isArray(value) ? value : [];
}

const IMAGE_EXT_RE = /\.(png|jpe?g|gif|webp|avif|bmp|ico)$/i;
const SVG_EXT_RE = /\.svgz?$/i;

export function isEphemeralPreviewUrl(url?: string): boolean {
	if (!url) return false;
	const lower = url.trim().toLowerCase();
	return lower.startsWith('data:') || lower.startsWith('blob:');
}

// Strip client-only preview state (data:/blob: URLs, data_url) before
// sending attachment references to the guest. The guest resolves uploaded
// attachments strictly by ID from AttachmentStore.
export function toWireAttachments(atts?: AttachmentRef[]): AttachmentRef[] | undefined {
	if (!atts || atts.length === 0) return undefined;
	const wire: AttachmentRef[] = [];
	for (const att of atts) {
		const id = att.id?.trim();
		if (id) {
			wire.push({ id, name: att.name });
			continue;
		}
		const safeUrl = att.url && !isEphemeralPreviewUrl(att.url) ? att.url : undefined;
		const safePreview =
			att.preview_url && !isEphemeralPreviewUrl(att.preview_url) ? att.preview_url : safeUrl;
		wire.push({
			id: att.id,
			name: att.name,
			kind: att.kind,
			path: att.path,
			mime: att.mime,
			size: att.size ?? att.size_bytes,
			size_bytes: att.size_bytes ?? att.size,
			is_image: att.is_image,
			url: safeUrl,
			preview_url: safePreview,
			width: att.width,
			height: att.height
		});
	}
	return wire;
}

export function normalizeAttachment(att: AttachmentRef): AttachmentRef {
	const mimeLower = (att.mime ?? '').split(';')[0].trim().toLowerCase();
	const isSvg = mimeLower === 'image/svg+xml' || SVG_EXT_RE.test(att.name ?? '');
	const isImage =
		!isSvg &&
		(att.is_image ??
			(att.kind === 'image' ||
				mimeLower.startsWith('image/') ||
				IMAGE_EXT_RE.test(att.name ?? '')));
	const canonicalUrl =
		att.url && !isEphemeralPreviewUrl(att.url)
			? att.url
			: att.preview_url && !isEphemeralPreviewUrl(att.preview_url)
				? att.preview_url
				: undefined;
	const previewUrl = att.preview_url || canonicalUrl || att.data_url;
	const size = att.size ?? att.size_bytes;
	return {
		...att,
		kind: isImage ? 'image' : 'file',
		is_image: isImage,
		size,
		size_bytes: size,
		url: canonicalUrl,
		preview_url: previewUrl
	};
}

export function normalizeToolStep(step: ToolStep): ToolStep {
	if (!step.substeps || !Array.isArray(step.substeps)) return step;
	return {
		...step,
		substeps: step.substeps.map(normalizeToolStep)
	};
}

export function normalizeTurn(turn: Turn): Turn {
	return {
		...turn,
		steps: coerceArray(turn.steps).map(normalizeToolStep),
		blocks: Array.isArray(turn.blocks) ? turn.blocks : undefined,
		approvals: Array.isArray(turn.approvals) ? turn.approvals : undefined,
		edited_files: coerceArray(turn.edited_files),
		attachments: Array.isArray(turn.attachments)
			? turn.attachments.map(normalizeAttachment)
			: undefined
	};
}

export function normalizeQueuedMessage(item: QueuedMessage): QueuedMessage {
	return {
		...item,
		attachments: Array.isArray(item.attachments)
			? item.attachments.map(normalizeAttachment)
			: undefined
	};
}

export function normalizeCompactMutation(
	res: CompactMutationResponse
): CompactMutationResponse {
	return {
		summary: res.summary,
		turn: res.turn ? normalizeTurn(res.turn) : undefined,
		turn_id: res.turn_id,
		step: res.step ? normalizeToolStep(res.step) : undefined,
		queue: coerceArray(res.queue).map(normalizeQueuedMessage),
		pending_approvals: coerceArray(res.pending_approvals)
	};
}

export function normalizeThreadDetail(thread: ThreadDetail): ThreadDetail {
	return {
		...thread,
		turns: coerceArray(thread.turns).map(normalizeTurn),
		queue: coerceArray(thread.queue).map(normalizeQueuedMessage),
		pending_approvals: coerceArray(thread.pending_approvals)
	};
}

export function normalizeConnectorGrant(grant: ConnectorGrant): ConnectorGrant {
	return {
		...grant,
		available_scopes: coerceArray(grant.available_scopes)
	};
}

function normalizeMCPServer(server: MCPServerStatus): MCPServerStatus {
	return {
		...server,
		agents: coerceArray(server.agents)
	};
}

export function normalizeGovernance(gov: MachineGovernance): MachineGovernance {
	return {
		...gov,
		connectors: coerceArray(gov.connectors).map(normalizeConnectorGrant),
		pending_approvals: coerceArray(gov.pending_approvals),
		mcp_servers: coerceArray(gov.mcp_servers).map(normalizeMCPServer),
		webhooks: coerceArray(gov.webhooks),
		triggers: coerceArray(gov.triggers),
		trigger_runs: coerceArray(gov.trigger_runs),
		snapshots: coerceArray(gov.snapshots)
	};
}

export function normalizeGitState(state: GitState): GitState {
	return {
		...state,
		worktrees: coerceArray(state.worktrees),
		files: coerceArray(state.files)
	};
}

function normalizeAgentOption(agent: AgentOption): AgentOption {
	const seen = new Set<string>();
	const models = [];
	for (const m of coerceArray(agent.models)) {
		if (!m || typeof m.id !== 'string' || !m.id || seen.has(m.id)) continue;
		seen.add(m.id);
		models.push(m);
	}
	return {
		...agent,
		models
	};
}

export class WorkspaceApiError extends Error {
	readonly status: number;
	readonly code?: string;
	readonly hint?: string;
	readonly pendingBaseVersion?: string | null;
	readonly displayPath?: string;
	readonly parentPath?: string;
	readonly breadcrumbs?: FsBreadcrumb[];
	readonly approval?: PendingApproval;

	constructor(
		status: number,
		message: string,
		code?: string,
		pendingBaseVersion?: string | null,
		fsMeta?: {
			hint?: string;
			displayPath?: string;
			parentPath?: string;
			breadcrumbs?: FsBreadcrumb[];
			approval?: PendingApproval;
		}
	) {
		super(message);
		this.name = 'WorkspaceApiError';
		this.status = status;
		this.code = code;
		this.hint = fsMeta?.hint;
		this.pendingBaseVersion = pendingBaseVersion;
		this.displayPath = fsMeta?.displayPath;
		this.parentPath = fsMeta?.parentPath;
		this.breadcrumbs = fsMeta?.breadcrumbs;
		this.approval = fsMeta?.approval;
	}
}

export function isWorkspaceUnavailableError(err: unknown): err is WorkspaceApiError {
	return (
		err instanceof WorkspaceApiError &&
		err.code === 'workspace_unavailable' &&
		err.status === 503
	);
}

const API_BASE = '/api/v1';

function enc(segment: string): string {
	return encodeURIComponent(segment);
}

function withQuery(
	path: string,
	params?: Record<string, string | number | boolean | undefined>
): string {
	if (!params) return path;
	const qs = new URLSearchParams();
	for (const [key, val] of Object.entries(params)) {
		if (val !== undefined && val !== '') {
			qs.set(key, String(val));
		}
	}
	const str = qs.toString();
	return str ? `${path}?${str}` : path;
}

async function parseErrorResponse(res: Response): Promise<WorkspaceApiError> {
	let text = '';
	let data: unknown;
	try {
		text = await res.text();
		data = text ? (JSON.parse(text) as unknown) : undefined;
	} catch {
		// Plain text or empty body.
	}
	const parsed = parseWorkspaceErrorBody(res.status, data, text);
	return new WorkspaceApiError(res.status, parsed.message, parsed.code, parsed.pendingBaseVersion, {
		hint: parsed.hint,
		displayPath: parsed.displayPath,
		parentPath: parsed.parentPath,
		breadcrumbs: parsed.breadcrumbs,
		approval: parsed.approval
	});
}

export type WorkspaceRequestInit = RequestInit & {
	timeoutMs?: number;
};

const WRITE_REQUEST_TIMEOUT_MS = 45_000;
/**
 * An inline `!cmd`. The daemon ends it after 50 s and answers with what it printed
 * (inlineShellCommandTimeout), and the hosted proxy waits 60 s: the page must not
 * give up before either.
 */
export const SHELL_REQUEST_TIMEOUT_MS = 60_000;
const ATTACHMENT_UPLOAD_TIMEOUT_MS = 60_000;
const ASIDE_REQUEST_TIMEOUT_MS = 65_000;
const LIFECYCLE_REQUEST_TIMEOUT_MS = 90_000;
const SUGGEST_DONE_TIMEOUT_MS = 45_000;

function resolveRequestTimeoutMs(init?: WorkspaceRequestInit): number | undefined {
	if (typeof init?.timeoutMs === 'number' && init.timeoutMs > 0) {
		return init.timeoutMs;
	}
	if (init?.body instanceof FormData) {
		return ATTACHMENT_UPLOAD_TIMEOUT_MS;
	}
	const method = (init?.method ?? 'GET').toUpperCase();
	if (method !== 'GET' && method !== 'HEAD') {
		return WRITE_REQUEST_TIMEOUT_MS;
	}
	return undefined;
}

async function runBoundedJsonFetch<T>(
	url: string,
	init: WorkspaceRequestInit | undefined,
	headers: Headers,
	credentials?: RequestCredentials
): Promise<T> {
	const timeoutMs = resolveRequestTimeoutMs(init);
	const callerSignal = init?.signal ?? undefined;
	if (callerSignal?.aborted) {
		throw new DOMException('The operation was aborted.', 'AbortError');
	}

	const fetchInit: RequestInit = { ...init, headers };
	delete (fetchInit as WorkspaceRequestInit).timeoutMs;
	if (credentials) {
		fetchInit.credentials = credentials;
	}

	let timer: ReturnType<typeof setTimeout> | undefined;
	let onCallerAbort: (() => void) | undefined;
	let timedOut = false;
	let abortedByCaller = false;

	if (timeoutMs !== undefined) {
		const ac = new AbortController();
		fetchInit.signal = ac.signal;
		if (callerSignal) {
			onCallerAbort = () => {
				abortedByCaller = true;
				ac.abort();
			};
			callerSignal.addEventListener('abort', onCallerAbort, { once: true });
		}
		timer = setTimeout(() => {
			timedOut = true;
			ac.abort();
		}, timeoutMs);
	}

	try {
		const res = await fetch(url, fetchInit);

		if (!res.ok) {
			throw await parseErrorResponse(res);
		}

		if (res.status === 204) {
			return undefined as T;
		}
		return (await res.json()) as T;
	} catch (err) {
		if (timedOut) {
			throw new WorkspaceApiError(504, 'Request timed out', 'timeout');
		}
		if (abortedByCaller) {
			throw err instanceof DOMException && err.name === 'AbortError'
				? err
				: new DOMException('The operation was aborted.', 'AbortError');
		}
		throw err;
	} finally {
		if (timer !== undefined) clearTimeout(timer);
		if (callerSignal && onCallerAbort) {
			callerSignal.removeEventListener('abort', onCallerAbort);
		}
	}
}

async function localRequest<T>(path: string, init?: WorkspaceRequestInit): Promise<T> {
	const headers = new Headers(init?.headers);
	if (init?.body !== undefined && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
		headers.set('Content-Type', 'application/json');
	}
	headers.set('Accept', 'application/json');

	return runBoundedJsonFetch<T>(`${API_BASE}${path}`, init, headers, 'same-origin');
}

function requireHostedProjectId(machine: string): string {
	const id = workspaceMode.projectIdForSlug(machine);
	// Before the account's machines are known, a link's own name will do: the api takes both.
	if (!id && workspaceMode.listRegisteredProjects().length === 0 && /^[a-z0-9][a-z0-9-]*$/.test(machine)) {
		return machine;
	}
	if (!id) {
		throw new WorkspaceApiError(404, `Unknown machine: ${machine}`, 'not_found');
	}
	return id;
}

async function hostedGuestRequest<T>(
	machine: string,
	path: string,
	init?: WorkspaceRequestInit
): Promise<T> {
	const projectId = requireHostedProjectId(machine);
	const token = await getAccessToken();
	const headers = new Headers(init?.headers);
	headers.set('Authorization', `Bearer ${token}`);
	if (init?.body !== undefined && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
		headers.set('Content-Type', 'application/json');
	}
	headers.set('Accept', 'application/json');

	return runBoundedJsonFetch<T>(apiClient.workspaceApiUrl(projectId, path), init, headers);
}

function normalizeTransportError(err: unknown): never {
	if (err instanceof WorkspaceApiError) throw err;
	if (
		err &&
		typeof err === 'object' &&
		'status' in err &&
		typeof (err as { status: unknown }).status === 'number'
	) {
		const e = err as { status: number; message?: string; code?: string };
		throw new WorkspaceApiError(e.status, e.message || 'Request failed', e.code);
	}
	throw err;
}

async function runHostApi<T>(fn: () => Promise<T>): Promise<T> {
	try {
		return await fn();
	} catch (err) {
		normalizeTransportError(err);
	}
}

async function machineRequest<T>(
	machine: string,
	path: string,
	init?: WorkspaceRequestInit
): Promise<T> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.machineRequest) {
		return runHostApi(() => hostApi.machineRequest!<T>(machine, path, init));
	}
	if (workspaceMode.isHosted) {
		return hostedGuestRequest<T>(machine, path, init);
	}
	return localRequest<T>(path, init);
}

/** Whether the machine's daemon has what a later page asks for (daemonFeatures.ts). */
function can(machine: string, feature: DaemonFeature): Promise<boolean> {
	return daemonCan(machine, feature, () => machineRequest<HealthResponse>(machine, '/health'));
}

// ---------- Hosted Image Attachment Preview Hydration (CSP-safe: img-src 'self' data: blob: https:) ----------

const MAX_IMAGE_PREVIEW_CACHE = 80;
const MAX_IMAGE_PERMANENT_FAILURES = 500;
const MAX_HYDRATE_BLOB_BYTES = 25 * 1024 * 1024;
const MAX_HYDRATE_DATA_URL_BYTES = 5 * 1024 * 1024;
export const ATTACHMENT_HYDRATE_TIMEOUT_MS = 15_000;
const ALLOWED_HYDRATE_IMAGE_MIMES = new Set([
	'image/png',
	'image/jpeg',
	'image/webp',
	'image/gif'
]);
const PERMANENT_ATTACHMENT_FAILURE_STATUSES = new Set([400, 403, 404, 410, 413, 415]);
const hostedImagePreviewCache = new Map<string, string>();
const liveHostedBlobUrls = new Set<string>();
const hostedImageHydrateInFlight = new Map<string, Promise<string | undefined>>();
const hostedImagePermanentFailures = new Set<string>();

function markHostedAttachmentPermanentlyFailed(cacheKey: string): void {
	if (hostedImagePermanentFailures.has(cacheKey)) return;
	if (hostedImagePermanentFailures.size >= MAX_IMAGE_PERMANENT_FAILURES) {
		const oldest = hostedImagePermanentFailures.values().next().value;
		if (oldest !== undefined) hostedImagePermanentFailures.delete(oldest);
	}
	hostedImagePermanentFailures.add(cacheKey);
}

function extractAttachmentHttpStatus(err: unknown): number | undefined {
	if (err && typeof err === 'object' && 'status' in err) {
		const st = (err as { status?: unknown }).status;
		if (typeof st === 'number' && Number.isFinite(st)) return st;
	}
	return undefined;
}

function canCreateObjectURL(): boolean {
	return typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function';
}

function maxHostedHydrateBytes(): number {
	return canCreateObjectURL() ? MAX_HYDRATE_BLOB_BYTES : MAX_HYDRATE_DATA_URL_BYTES;
}

function revokeBlobUrl(url?: string): void {
	if (!url || !url.toLowerCase().startsWith('blob:')) return;
	liveHostedBlobUrls.delete(url);
	if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
		try {
			URL.revokeObjectURL(url);
		} catch {
			// Best-effort cleanup.
		}
	}
}

export function isLiveHostedPreviewUrl(url?: string): boolean {
	if (!url) return false;
	const lower = url.trim().toLowerCase();
	if (lower.startsWith('data:')) return true;
	if (lower.startsWith('blob:')) return liveHostedBlobUrls.has(url);
	return false;
}

export function clearHostedAttachmentFailureCache(): void {
	hostedImagePermanentFailures.clear();
}

export function clearHostedImagePreviewCacheForTest(): void {
	for (const url of hostedImagePreviewCache.values()) {
		revokeBlobUrl(url);
	}
	hostedImagePreviewCache.clear();
	liveHostedBlobUrls.clear();
	hostedImageHydrateInFlight.clear();
	hostedImagePermanentFailures.clear();
}

function setCachedImagePreviewUrl(key: string, previewUrl: string): string {
	hostedImagePermanentFailures.delete(key);
	// If another concurrent caller already cached a live preview for this key,
	// keep the existing URL (which may already be mounted in the DOM) and drop
	// the newly minted duplicate instead of revoking a live DOM URL.
	const existing = hostedImagePreviewCache.get(key);
	if (existing && isLiveHostedPreviewUrl(existing)) {
		if (existing !== previewUrl) {
			revokeBlobUrl(previewUrl);
		}
		hostedImagePreviewCache.delete(key);
		hostedImagePreviewCache.set(key, existing);
		return existing;
	}
	if (existing && existing !== previewUrl) {
		revokeBlobUrl(existing);
	}
	hostedImagePreviewCache.delete(key);
	hostedImagePreviewCache.set(key, previewUrl);
	if (previewUrl.toLowerCase().startsWith('blob:')) {
		liveHostedBlobUrls.add(previewUrl);
	}
	while (hostedImagePreviewCache.size > MAX_IMAGE_PREVIEW_CACHE) {
		const oldestKey = hostedImagePreviewCache.keys().next().value;
		if (!oldestKey) break;
		const oldestVal = hostedImagePreviewCache.get(oldestKey);
		hostedImagePreviewCache.delete(oldestKey);
		revokeBlobUrl(oldestVal);
	}
	return previewUrl;
}

function blobToDataUrl(blob: Blob): Promise<string | undefined> {
	if (typeof FileReader === 'undefined' || blob.size > MAX_HYDRATE_DATA_URL_BYTES) {
		return Promise.resolve(undefined);
	}
	return new Promise((resolve) => {
		const reader = new FileReader();
		reader.onload = () => {
			resolve(typeof reader.result === 'string' ? reader.result : undefined);
		};
		reader.onerror = () => resolve(undefined);
		reader.readAsDataURL(blob);
	});
}

async function blobToPreviewUrl(blob: Blob, safeMime?: string): Promise<string | undefined> {
	if (canCreateObjectURL()) {
		if (blob.size > MAX_HYDRATE_BLOB_BYTES) return undefined;
		const typedBlob =
			safeMime && blob.type !== safeMime && typeof blob.slice === 'function'
				? blob.slice(0, blob.size, safeMime)
				: blob;
		try {
			return URL.createObjectURL(typedBlob);
		} catch {
			// Fall through to FileReader fallback when createObjectURL is unavailable/fails.
		}
	}
	return blobToDataUrl(blob);
}

export function needsAttachmentHydration(): boolean {
	return workspaceMode.isHosted || Boolean(workspaceHost.transport?.api?.fetchAttachmentBlob);
}

function guestAttachmentUrl(att: AttachmentRef): string | undefined {
	const raw = att.url || att.preview_url || '';
	if (!raw.startsWith('/api/v1/')) return undefined;
	return raw;
}

function guestRelativeAttachmentPath(att: AttachmentRef): string | undefined {
	const raw = guestAttachmentUrl(att);
	if (!raw) return undefined;
	return raw.slice('/api/v1/'.length);
}

function attachmentCacheScope(machine: string): string | undefined {
	if (workspaceHost.transport?.api?.fetchAttachmentBlob) {
		const slug = machine.trim();
		return slug ? `host:${workspaceHost.kind}:${slug}` : undefined;
	}
	if (workspaceMode.isHosted) {
		return workspaceMode.projectIdForSlug(machine);
	}
	return undefined;
}

function hostedImageCacheKey(
	scopeId: string,
	att: AttachmentRef,
	fallbackName?: string
): string | undefined {
	const relPath = guestRelativeAttachmentPath(att);
	const keySuffix = att.id?.trim() || relPath || fallbackName;
	if (!keySuffix) return undefined;
	return `${scopeId}:${keySuffix}`;
}

export function getCachedHostedImagePreviewUrl(
	machine: string,
	att: AttachmentRef
): string | undefined {
	if (!needsAttachmentHydration()) return undefined;
	const scopeId = attachmentCacheScope(machine);
	if (!scopeId) return undefined;
	const cacheKey = hostedImageCacheKey(scopeId, att);
	if (!cacheKey) return undefined;
	const cached = hostedImagePreviewCache.get(cacheKey);
	if (!cached || !isLiveHostedPreviewUrl(cached)) return undefined;
	hostedImagePreviewCache.delete(cacheKey);
	hostedImagePreviewCache.set(cacheKey, cached);
	return cached;
}

export function isHostedAttachmentPermanentlyFailed(
	machine: string,
	att: AttachmentRef
): boolean {
	if (!needsAttachmentHydration()) return false;
	const scopeId = attachmentCacheScope(machine);
	if (!scopeId) return false;
	const cacheKey = hostedImageCacheKey(scopeId, att);
	if (!cacheKey) return false;
	return hostedImagePermanentFailures.has(cacheKey);
}

export function applyCachedHostedImagePreview(
	machine: string,
	att: AttachmentRef
): AttachmentRef {
	const norm = normalizeAttachment(att);
	if (!needsAttachmentHydration() || !norm.is_image) return norm;
	if (isLiveHostedPreviewUrl(norm.preview_url)) return norm;
	const cached = getCachedHostedImagePreviewUrl(machine, norm);
	if (!cached) return norm;
	return { ...norm, preview_url: cached };
}

export function applyCachedHostedImagePreviewsToThread(
	machine: string,
	thread: ThreadDetail
): ThreadDetail {
	const norm = normalizeThreadDetail(thread);
	if (!needsAttachmentHydration()) return norm;
	const hasImages =
		norm.turns.some((t) => t.attachments?.some((a) => a.is_image)) ||
		norm.queue.some((q) => q.attachments?.some((a) => a.is_image));
	if (!hasImages) return norm;

	const turns = norm.turns.map((turn) =>
		turn.attachments && turn.attachments.length > 0
			? {
					...turn,
					attachments: turn.attachments.map((a) => applyCachedHostedImagePreview(machine, a))
				}
			: turn
	);
	const queue = norm.queue.map((item) =>
		item.attachments && item.attachments.length > 0
			? {
					...item,
					attachments: item.attachments.map((a) => applyCachedHostedImagePreview(machine, a))
				}
			: item
	);
	return { ...norm, turns, queue };
}

export function applyCachedHostedImagePreviewsToMutation(
	machine: string,
	res: CompactMutationResponse
): CompactMutationResponse {
	const norm = normalizeCompactMutation(res);
	if (!needsAttachmentHydration()) return norm;
	const turn =
		norm.turn && norm.turn.attachments && norm.turn.attachments.length > 0
			? {
					...norm.turn,
					attachments: norm.turn.attachments.map((a) => applyCachedHostedImagePreview(machine, a))
				}
			: norm.turn;
	const queue = norm.queue.map((item) =>
		item.attachments && item.attachments.length > 0
			? {
					...item,
					attachments: item.attachments.map((a) => applyCachedHostedImagePreview(machine, a))
				}
			: item
	);
	return { ...norm, turn, queue };
}

export async function hydrateHostedAttachment(
	machine: string,
	att: AttachmentRef,
	opts?: { timeoutMs?: number }
): Promise<AttachmentRef> {
	const norm = normalizeAttachment(att);
	if (!needsAttachmentHydration() || !norm.is_image) return norm;
	if (isLiveHostedPreviewUrl(norm.preview_url)) return norm;

	const rawUrl = guestAttachmentUrl(norm);
	const relPath = guestRelativeAttachmentPath(norm);
	const scopeId = attachmentCacheScope(machine);
	if (!rawUrl || !relPath || !scopeId) return norm;

	const cacheKey = hostedImageCacheKey(scopeId, norm);
	if (!cacheKey) return norm;

	const cached = hostedImagePreviewCache.get(cacheKey);
	if (cached && isLiveHostedPreviewUrl(cached)) {
		hostedImagePreviewCache.delete(cacheKey);
		hostedImagePreviewCache.set(cacheKey, cached);
		return { ...norm, preview_url: cached };
	}

	if (hostedImagePermanentFailures.has(cacheKey)) {
		return norm;
	}

	// Skip fetching images known to exceed the preview byte cap so huge images
	// never waste tenant egress or RAM on repeated thread loads.
	const declaredSize = norm.size_bytes ?? norm.size ?? 0;
	if (declaredSize > maxHostedHydrateBytes()) {
		markHostedAttachmentPermanentlyFailed(cacheKey);
		return norm;
	}

	const timeoutMs =
		typeof opts?.timeoutMs === 'number' && opts.timeoutMs > 0
			? opts.timeoutMs
			: ATTACHMENT_HYDRATE_TIMEOUT_MS;
	const hostFetchBlob = workspaceHost.transport?.api?.fetchAttachmentBlob;
	let inflight = hostedImageHydrateInFlight.get(cacheKey);
	if (!inflight) {
		inflight = (async () => {
			const ac = new AbortController();
			let timer: ReturnType<typeof setTimeout> | undefined;
			const timeoutPromise = new Promise<never>((_resolve, reject) => {
				timer = setTimeout(() => {
					ac.abort();
					reject(new WorkspaceApiError(504, 'Attachment preview timed out', 'timeout'));
				}, timeoutMs);
			});
			try {
				const loaded = await Promise.race([
					(async (): Promise<{ blob: Blob; mime: string } | undefined> => {
						if (hostFetchBlob) {
							const fetched = await hostFetchBlob(machine, rawUrl, { signal: ac.signal });
							const blob = fetched.blob;
							const mime = (fetched.contentType || blob.type || '')
								.split(';')[0]
								.trim()
								.toLowerCase();
							return { blob, mime };
						}
						const projectId = workspaceMode.projectIdForSlug(machine);
						if (!projectId) return undefined;
						const token = await getAccessToken();
						const res = await fetch(apiClient.workspaceApiUrl(projectId, relPath), {
							headers: { Authorization: `Bearer ${token}` },
							signal: ac.signal
						});
						if (!res.ok) {
							if (PERMANENT_ATTACHMENT_FAILURE_STATUSES.has(res.status)) {
								markHostedAttachmentPermanentlyFailed(cacheKey);
							}
							return undefined;
						}
						const blob = await res.blob();
						const mime = (res.headers.get('Content-Type') || blob.type || '')
							.split(';')[0]
							.trim()
							.toLowerCase();
						return { blob, mime };
					})(),
					timeoutPromise
				]);
				if (!loaded) return undefined;
				const { blob, mime } = loaded;
				if (!ALLOWED_HYDRATE_IMAGE_MIMES.has(mime)) {
					markHostedAttachmentPermanentlyFailed(cacheKey);
					return undefined;
				}
				if (blob.size > maxHostedHydrateBytes()) {
					markHostedAttachmentPermanentlyFailed(cacheKey);
					return undefined;
				}
				const previewUrl = await blobToPreviewUrl(blob, mime);
				if (!previewUrl) return undefined;
				return setCachedImagePreviewUrl(cacheKey, previewUrl);
			} catch (err) {
				const status = extractAttachmentHttpStatus(err);
				if (status !== undefined && PERMANENT_ATTACHMENT_FAILURE_STATUSES.has(status)) {
					markHostedAttachmentPermanentlyFailed(cacheKey);
				}
				return undefined;
			} finally {
				if (timer !== undefined) clearTimeout(timer);
			}
		})();
		hostedImageHydrateInFlight.set(cacheKey, inflight);
		void inflight.finally(() => {
			if (hostedImageHydrateInFlight.get(cacheKey) === inflight) {
				hostedImageHydrateInFlight.delete(cacheKey);
			}
		});
	}

	const previewUrl = await inflight;
	if (!previewUrl) return norm;
	return { ...norm, preview_url: previewUrl };
}

export async function hydrateHostedThreadDetail(
	machine: string,
	thread: ThreadDetail
): Promise<ThreadDetail> {
	const norm = normalizeThreadDetail(thread);
	if (!needsAttachmentHydration()) return norm;

	const hasImages =
		norm.turns.some((t) => t.attachments?.some((a) => a.is_image)) ||
		norm.queue.some((q) => q.attachments?.some((a) => a.is_image));
	if (!hasImages) return norm;

	const [turns, queue] = await Promise.all([
		Promise.all(
			norm.turns.map(async (turn) =>
				turn.attachments && turn.attachments.length > 0
					? {
							...turn,
							attachments: await Promise.all(
								turn.attachments.map((a) => hydrateHostedAttachment(machine, a))
							)
						}
					: turn
			)
		),
		Promise.all(
			norm.queue.map(async (item) =>
				item.attachments && item.attachments.length > 0
					? {
							...item,
							attachments: await Promise.all(
								item.attachments.map((a) => hydrateHostedAttachment(machine, a))
							)
						}
					: item
			)
		)
	]);

	return { ...norm, turns, queue };
}

export type ThreadMutationResult =
	| { thread: ThreadDetail; compact?: undefined }
	| { compact: CompactMutationResponse; thread?: undefined };

function parseThreadMutationResponse(machine: string, res: unknown): ThreadMutationResult {
	if (typeof res === 'object' && res !== null && 'summary' in res) {
		const raw = res as CompactMutationResponse;
		return {
			compact: applyCachedHostedImagePreviewsToMutation(machine, {
				summary: raw.summary,
				turn: raw.turn,
				turn_id: raw.turn_id,
				step: raw.step,
				queue: coerceArray(raw.queue),
				pending_approvals: coerceArray(raw.pending_approvals)
			})
		};
	}
	if (typeof res === 'object' && res !== null && 'thread' in res) {
		const wrapped = res as { thread: ThreadDetail };
		return { thread: applyCachedHostedImagePreviewsToThread(machine, wrapped.thread) };
	}
	return { thread: applyCachedHostedImagePreviewsToThread(machine, res as ThreadDetail) };
}

/** Downloads a guest attachment via the host attachment adapter or hosted Bearer auth. */
export async function downloadHostedAttachment(
	machine: string,
	att: AttachmentRef
): Promise<void> {
	const rawUrl = guestAttachmentUrl(att);
	const relPath = guestRelativeAttachmentPath(att);
	if (!rawUrl || !relPath || typeof document === 'undefined') return;
	const hostApi = workspaceHost.transport?.api;
	let blob: Blob;
	let headerFilename: string | undefined;
	if (hostApi?.fetchAttachmentBlob) {
		const fetched = await runHostApi(() => hostApi.fetchAttachmentBlob!(machine, rawUrl));
		blob = fetched.blob;
		headerFilename = fetched.filename;
	} else {
		const projectId = requireHostedProjectId(machine);
		const token = await getAccessToken();
		const res = await fetch(apiClient.workspaceApiUrl(projectId, relPath), {
			headers: { Authorization: `Bearer ${token}` }
		});
		if (!res.ok) {
			throw await parseErrorResponse(res);
		}
		blob = await res.blob();
	}
	const href = URL.createObjectURL(blob);
	try {
		const a = document.createElement('a');
		a.href = href;
		a.download = att.name || headerFilename || 'attachment';
		document.body.appendChild(a);
		a.click();
		a.remove();
	} finally {
		setTimeout(() => URL.revokeObjectURL(href), 1000);
	}
}

// ---------- Health & Fleet ----------

export async function getHealth(signal?: AbortSignal): Promise<HealthResponse> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getHealth) return runHostApi(() => hostApi.getHealth!(signal));
	if (workspaceMode.isHosted) {
		return {
			ok: true,
			mode: 'hosted',
			local_machine: '',
			preview_origin: ''
		};
	}
	return localRequest<HealthResponse>('/health', { signal });
}

export async function getFleet(
	signal?: AbortSignal,
	opts?: { passive?: boolean }
): Promise<FleetResponse> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getFleet) return runHostApi(() => hostApi.getFleet!(signal, opts));
	if (workspaceMode.isHosted) {
		return fetchHostedFleet(opts);
	}
	const res = await localRequest<FleetResponse>('/fleet', { signal });
	return { ...res, machines: coerceArray(res.machines) };
}

export async function refreshWorkspace(
	signal?: AbortSignal
): Promise<{ ok: boolean; machines?: Machine[]; threads?: ThreadSummary[] }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.refreshWorkspace) return runHostApi(() => hostApi.refreshWorkspace!(signal));
	if (workspaceMode.isHosted) {
		const fleet = await fetchHostedFleet();
		return { ok: true, machines: fleet.machines };
	}
	const res = await localRequest<{ ok: boolean; machines?: Machine[]; threads?: ThreadSummary[] }>(
		'/refresh',
		{
			method: 'POST',
			signal
		}
	);
	return {
		...res,
		machines: res.machines ? coerceArray(res.machines) : undefined,
		threads: res.threads ? coerceArray(res.threads) : undefined
	};
}

export async function createMachine(body: CreateMachineRequest): Promise<{ machine: Machine }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.createMachine) return runHostApi(() => hostApi.createMachine!(body));
	if (workspaceMode.isHosted) {
		return createHostedMachine(body);
	}
	const res = await localRequest<{ machine?: Machine } | Machine>('/machines', {
		method: 'POST',
		body: JSON.stringify(body)
	});
	const machine = 'machine' in res && res.machine ? res.machine : (res as Machine);
	return { machine };
}

export async function runLifecycle(
	machine: string,
	action: LifecycleAction,
	keepAwake?: boolean,
	opts?: { swapFreezeProjectIds?: string[] }
): Promise<{ machine: Machine }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.runLifecycle) {
		return runHostApi(() => hostApi.runLifecycle!(machine, action, keepAwake));
	}
	if (workspaceMode.isHosted) {
		return runHostedLifecycle(machine, action, keepAwake, opts);
	}
	const body: {
		action: LifecycleAction;
		keep_awake?: boolean;
		swap_freeze_project_ids?: string[];
	} = { action };
	if (keepAwake !== undefined) body.keep_awake = keepAwake;
	if (opts?.swapFreezeProjectIds?.length) body.swap_freeze_project_ids = opts.swapFreezeProjectIds;
	return localRequest<{ machine: Machine }>(`/machines/${enc(machine)}/lifecycle`, {
		method: 'POST',
		body: JSON.stringify(body),
		timeoutMs: LIFECYCLE_REQUEST_TIMEOUT_MS
	});
}

export async function restartMachine(machine: string): Promise<{ machine: Machine }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.restartMachine) return runHostApi(() => hostApi.restartMachine!(machine));
	if (workspaceMode.isHosted) {
		return restartHostedMachine(machine);
	}
	await runLifecycle(machine, 'stop');
	return runLifecycle(machine, 'start');
}

export async function changeMachineSize(
	machine: string,
	size: SizeClass
): Promise<{ machine: Machine }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.changeMachineSize) {
		return runHostApi(() => hostApi.changeMachineSize!(machine, size));
	}
	if (workspaceMode.isHosted) return changeHostedMachineSize(machine, size);
	throw new Error(`${machine} has no size to change.`);
}

// ---------- Threads & Composer ----------

export async function listThreads(
	params?: { machine?: string; status?: string },
	signal?: AbortSignal
): Promise<{ threads: ThreadSummary[]; queried_machines?: string[] }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.listThreads) return runHostApi(() => hostApi.listThreads!(params, signal));
	if (workspaceMode.isHosted) {
		if (params?.machine) {
			const res = await hostedGuestRequest<{ threads?: ThreadSummary[] }>(
				params.machine,
				withQuery('/threads', params),
				{ signal }
			);
			const authoritative = Array.isArray(res?.threads);
			const slug = params.machine;
			return {
				threads: coerceArray(res?.threads).map((th) =>
					th.machine === slug ? th : { ...th, machine: slug }
				),
				queried_machines: authoritative ? [slug] : []
			};
		}
		// Aggregate threads from running non-resting projects without waking sleeping ones.
		const projects = workspaceMode
			.listRegisteredProjects()
			.filter((p) => p.state === 'running' && !p.resting)
			.slice(0, 12);
		if (projects.length === 0) {
			return { threads: [], queried_machines: [] };
		}
		const settled = await Promise.allSettled(
			projects.map(async (p) => {
				const value = await hostedGuestRequest<{ threads?: ThreadSummary[] }>(
					p.slug,
					withQuery('/threads', { ...params, machine: p.slug }),
					{ signal }
				);
				return {
					slug: p.slug,
					authoritative: Array.isArray(value?.threads),
					threads: coerceArray(value?.threads).map((th) =>
						th.machine === p.slug ? th : { ...th, machine: p.slug }
					)
				};
			})
		);
		const threads: ThreadSummary[] = [];
		const queried: string[] = [];
		for (const item of settled) {
			if (item.status === 'fulfilled') {
				if (item.value.authoritative) {
					queried.push(item.value.slug);
				}
				threads.push(...item.value.threads);
			}
		}
		return { threads, queried_machines: queried };
	}

	const res = await localRequest<{ threads?: ThreadSummary[]; queried_machines?: string[] }>(
		withQuery('/threads', params),
		{ signal }
	);
	const authoritative = Array.isArray(res?.threads);
	return {
		threads: coerceArray(res?.threads),
		queried_machines: Array.isArray(res?.queried_machines)
			? res.queried_machines
			: params?.machine
				? authoritative
					? [params.machine]
					: []
				: authoritative
					? undefined
					: []
	};
}

export async function createThread(
	machine: string,
	body: CreateThreadRequest
): Promise<{ thread: ThreadDetail }> {
	const wireBody: CreateThreadRequest = {
		...body,
		attachments: toWireAttachments(body.attachments)
	};
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.createThread) {
		const res = await runHostApi(() => hostApi.createThread!(machine, wireBody));
		return { thread: applyCachedHostedImagePreviewsToThread(machine, res.thread) };
	}
	const res = await machineRequest<{ thread: ThreadDetail }>(
		machine,
		`/machines/${enc(machine)}/threads`,
		{
			method: 'POST',
			body: JSON.stringify(wireBody),
			timeoutMs: WRITE_REQUEST_TIMEOUT_MS
		}
	);
	return { thread: applyCachedHostedImagePreviewsToThread(machine, res.thread) };
}

export async function getThread(
	machine: string,
	threadId: string,
	signal?: AbortSignal
): Promise<{ thread: ThreadDetail }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getThread) {
		const res = await runHostApi(() => hostApi.getThread!(machine, threadId, signal));
		return { thread: applyCachedHostedImagePreviewsToThread(machine, res.thread) };
	}
	const res = await machineRequest<{ thread: ThreadDetail }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}`,
		{ signal }
	);
	return { thread: applyCachedHostedImagePreviewsToThread(machine, res.thread) };
}

/**
 * Opens a thread by its light view: the newest turns first, long step text left
 * out, and only what is new when `base` is a copy that the daemon knows. A
 * daemon from before the light view ignores the query and sends it all.
 */
export async function openThread(
	machine: string,
	threadId: string,
	base?: ThreadDetail,
	/** Nobody has opened it yet: Repose Desktop need not save it for search. */
	ahead = false
): Promise<{ thread: ThreadDetail }> {
	const have = heldMark(base);
	const hostApi = workspaceHost.transport?.api;
	// The mark goes in a header where the browser asks another origin: in the URL it
	// would make each open a new URL, and each new URL costs a preflight.
	const res = hostApi?.getThread
		? await runHostApi(() =>
				hostApi.getThread!(
					machine,
					threadId,
					undefined,
					`view=light${have ? `&have=${have}` : ''}${ahead ? '&ahead=1' : ''}`
				)
			)
		: await machineRequest<{ thread: ThreadDetail }>(
				machine,
				`/machines/${enc(machine)}/threads/${enc(threadId)}?view=light`,
				{ headers: have ? { 'If-None-Match': `"${have}"` } : undefined }
			);
	const thread = applyCachedHostedImagePreviewsToThread(machine, res.thread);
	return { thread: spliceLight(thread, base) };
}

/**
 * The newest of the turns [from, to) that fit in one answer: light, or with all
 * of their step text. `from` says which one is first.
 */
export async function getThreadTurns(
	machine: string,
	threadId: string,
	from: number,
	to: number,
	opts?: { light?: boolean; signal?: AbortSignal }
): Promise<{ from: number; turns: Turn[] }> {
	const res = await machineRequest<{ from: number; turns: Turn[] }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/turns?from=${from}&to=${to}${opts?.light ? '&view=light' : ''}`,
		{ signal: opts?.signal }
	);
	return { from: res.from ?? from, turns: coerceArray(res.turns).map(normalizeTurn) };
}

/** Steps of one turn with all of their text. */
export async function getThreadSteps(
	machine: string,
	threadId: string,
	turnId: string,
	stepIds: readonly string[]
): Promise<ToolStep[]> {
	const ids = stepIds.map((id) => `&id=${enc(id)}`).join('');
	const res = await machineRequest<{ steps: ToolStep[] }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/steps?turn=${enc(turnId)}${ids}`
	);
	return coerceArray(res.steps).map(normalizeToolStep);
}

export interface FoundStep {
	turn_id: string;
	step: ToolStep;
}

/** The steps with a match in the text that a light view leaves out, whole. */
export async function findThreadSteps(
	machine: string,
	threadId: string,
	q: string,
	opts: { caseSensitive?: boolean; wholeWord?: boolean; regex?: boolean },
	signal?: AbortSignal
): Promise<FoundStep[]> {
	const query = new URLSearchParams({ q });
	if (opts.caseSensitive) query.set('case', '1');
	if (opts.wholeWord) query.set('word', '1');
	if (opts.regex) query.set('regex', '1');
	const res = await machineRequest<{ steps: FoundStep[] }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/find?${query}`,
		{ signal }
	);
	return coerceArray(res.steps).map((f) => ({ ...f, step: normalizeToolStep(f.step) }));
}

export interface SearchThreadsParams {
	q: string;
	machine?: string;
	scope?: ThreadSearchScope;
	caseSensitive?: boolean;
	wholeWord?: boolean;
	regex?: boolean;
	limit?: number;
	/** False asks which threads match, without excerpts and without tool output. */
	snippets?: boolean;
}

function buildSearchThreadsQuery(params: SearchThreadsParams): Record<string, string | number | undefined> {
	return {
		q: params.q,
		scope: params.scope && params.scope !== 'all' ? params.scope : undefined,
		case: params.caseSensitive ? '1' : undefined,
		word: params.wholeWord ? '1' : undefined,
		regex: params.regex ? '1' : undefined,
		limit: params.limit,
		snippets: params.snippets === false ? '0' : undefined
	};
}

export async function searchThreads(
	params: SearchThreadsParams,
	signal?: AbortSignal
): Promise<ThreadSearchResponse> {
	const q = params.q.trim();
	if (!q) {
		return { query: '', total_threads: 0, total_matches: 0, results: [] };
	}
	const qp = buildSearchThreadsQuery({ ...params, q });

	if (params.machine) {
		const res = await machineRequest<ThreadSearchResponse>(
			params.machine,
			withQuery(`/machines/${enc(params.machine)}/threads/search`, qp),
			{ signal }
		);
		return {
			query: res?.query ?? q,
			total_threads: res?.total_threads ?? coerceArray(res?.results).length,
			total_matches: res?.total_matches ?? 0,
			results: coerceArray(res?.results)
		};
	}

	if (workspaceMode.isHosted) {
		const projects = workspaceMode
			.listRegisteredProjects()
			.filter((p) => p.state === 'running' && !p.resting)
			.slice(0, 6);
		if (projects.length === 0) {
			return { query: q, total_threads: 0, total_matches: 0, results: [] };
		}
		const settled = await Promise.allSettled(
			projects.map((p) =>
				hostedGuestRequest<ThreadSearchResponse>(
					p.slug,
					withQuery(`/machines/${enc(p.slug)}/threads/search`, qp),
					{ signal }
				)
			)
		);
		const results: ThreadSearchResult[] = [];
		let totalThreads = 0;
		let totalMatches = 0;
		let firstInvalidErr: Error | null = null;
		const unanswered: string[] = [];
		for (const [i, item] of settled.entries()) {
			if (item.status === 'rejected' && (item.reason as { status?: unknown } | null)?.status !== 400) {
				// An older base lacks the route and answers 404; a relay can time out.
				unanswered.push(projects[i].slug);
			}
			if (item.status === 'fulfilled' && item.value) {
				totalThreads += item.value.total_threads ?? coerceArray(item.value.results).length;
				totalMatches += item.value.total_matches ?? 0;
				results.push(...coerceArray(item.value.results));
			} else if (
				item.status === 'rejected' &&
				item.reason instanceof ApiError &&
				item.reason.status === 400 &&
				!firstInvalidErr
			) {
				firstInvalidErr = item.reason;
			}
		}
		if (results.length === 0 && firstInvalidErr) {
			throw firstInvalidErr;
		}
		results.sort((a, b) => {
			if (Boolean(a.title_match) !== Boolean(b.title_match)) {
				return a.title_match ? -1 : 1;
			}
			if (a.thread.settled !== b.thread.settled) {
				return a.thread.settled ? 1 : -1;
			}
			if (a.thread.updated_at !== b.thread.updated_at) {
				return b.thread.updated_at.localeCompare(a.thread.updated_at);
			}
			return b.match_count - a.match_count;
		});
		const limit = params.limit && params.limit > 0 ? params.limit : 25;
		return {
			query: q,
			total_threads: totalThreads,
			total_matches: totalMatches,
			results: results.slice(0, limit),
			unanswered_machines: unanswered
		};
	}

	// Non-hosted local/desktop mode without explicit machine: query all known machines
	// if caller didn't specify one, falling back cleanly if empty.
	const activeMachine = params.machine;
	if (!activeMachine) {
		return { query: q, total_threads: 0, total_matches: 0, results: [] };
	}
	return searchThreads({ ...params, machine: activeMachine }, signal);
}

/** What each thread on one machine was about; kept on this device for search. */
export async function fetchThreadDigests(
	machine: string,
	signal?: AbortSignal
): Promise<ThreadDigest[]> {
	const res = await machineRequest<{ digests: ThreadDigest[] }>(
		machine,
		`/machines/${enc(machine)}/threads/digests`,
		{ signal, timeoutMs: 10_000 }
	);
	const digests = coerceArray(res?.digests).map((d) => ({ ...d, machine }));
	workspaceThreadCache.saveDigests(digests);
	return digests;
}

const DIGESTS_FRESH_MS = 5 * 60_000;
const MAX_DIGEST_MACHINES = 6;
const digestsAskedAt = new Map<string, number>();

/**
 * Brings the saved digests of awake machines up to date, at most once in five
 * minutes each. Never throws: a machine from before the route has none to give.
 */
export async function refreshThreadDigests(machines: readonly Machine[]): Promise<void> {
	const now = Date.now();
	const due = machines
		.filter((m) => isAwakeMachine(m) && now - (digestsAskedAt.get(m.slug) ?? 0) > DIGESTS_FRESH_MS)
		.slice(0, MAX_DIGEST_MACHINES);
	if (due.length === 0) return;
	for (const m of due) digestsAskedAt.set(m.slug, now);
	// Desktop answers for the whole fleet, its saved threads of resting machines included.
	const fromHost = await workspaceHost.transport?.api
		?.fetchThreadDigests?.()
		.catch(() => null);
	if (fromHost) {
		workspaceThreadCache.saveDigests(coerceArray(fromHost.digests));
		return;
	}
	await Promise.allSettled(due.map((m) => fetchThreadDigests(m.slug)));
}

function toFinderHit({ key, machine, id }: FindThreadCandidate): FindThreadHit {
	return { key, machine, id };
}

/** The model may read a long list; past this the shared words answer. */
const FIND_REQUEST_TIMEOUT_MS = 15_000;

/**
 * Finds the threads that fit a description. One awake machine reads the list of
 * candidates; no resting or stopped machine is woken for it. With no machine to
 * ask, or when it fails, the words the description shares with each thread decide.
 */
export async function findThreadsByDescription(
	query: string,
	fleet: FinderFleet,
	signal?: AbortSignal,
	limit = 3
): Promise<FindThreadsResponse> {
	const excluded = new Set(getFinderExcludedMachines());
	const candidates = buildFinderCandidates(query, fleet, workspaceThreadCache, excluded);
	const server = pickFinderMachine(fleet.machines, fleet.activeMachine, excluded);
	if (server && candidates.length > 0) {
		try {
			const req: FindThreadsRequest = { query, candidates, limit };
			const timeoutMs = FIND_REQUEST_TIMEOUT_MS;
			// Desktop goes on to the next awake machine when one cannot answer. It does not
			// know which are excluded, so with an exclusion the page asks its machine itself.
			const fromHost =
				excluded.size === 0
					? await workspaceHost.transport?.api?.findThreadsByDescription?.(req, {
							machine: server,
							signal,
							timeoutMs
						})
					: null;
			const res =
				fromHost ??
				(await machineRequest<FindThreadsResponse>(
					server,
					`/machines/${enc(server)}/threads/find`,
					{ method: 'POST', body: JSON.stringify(req), signal, timeoutMs }
				));
			if (!Array.isArray(res?.hits)) throw new Error('The machine sent no answer.');
			const byKey = new Map(candidates.map((c) => [c.key, c]));
			const hits = res.hits.flatMap((h) => byKey.get(h.key) ?? []);
			return { ...res, query, hits: hits.slice(0, limit).map(toFinderHit) };
		} catch {
			// An older machine without the route, a timeout or a lost connection: answer here.
		}
	}
	if (signal?.aborted) throw new DOMException('Aborted', 'AbortError');
	return {
		query,
		hits: rankBySharedWords(query, candidates, limit).map(toFinderHit),
		fallback: true
	};
}

export async function sendMessage(
	machine: string,
	threadId: string,
	body: SendMessageRequest
): Promise<ThreadMutationResult> {
	const wireBody: SendMessageRequest = {
		...body,
		attachments: toWireAttachments(body.attachments)
	};
	const res = await machineRequest<unknown>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/messages?view=delta`,
		{
			method: 'POST',
			body: JSON.stringify(wireBody)
		}
	);
	return parseThreadMutationResponse(machine, res);
}

export async function deleteQueuedMessage(
	machine: string,
	threadId: string,
	queueId: string
): Promise<ThreadMutationResult> {
	const res = await machineRequest<unknown>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/queue/${enc(queueId)}?view=delta`,
		{ method: 'DELETE' }
	);
	return parseThreadMutationResponse(machine, res);
}

export async function cancelTurn(
	machine: string,
	threadId: string
): Promise<ThreadMutationResult> {
	const res = await machineRequest<unknown>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/cancel?view=delta`,
		{ method: 'POST' }
	);
	return parseThreadMutationResponse(machine, res);
}

export function updateThread(
	machine: string,
	threadId: string,
	body: UpdateThreadRequest
): Promise<{ thread: ThreadSummary }> {
	return machineRequest<{ thread: ThreadSummary }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}`,
		{
			method: 'PATCH',
			body: JSON.stringify(body)
		}
	);
}

export function regenerateThreadTitle(
	machine: string,
	threadId: string
): Promise<{ thread: ThreadSummary }> {
	return machineRequest<{ thread: ThreadSummary }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/regenerate-title`,
		{ method: 'POST' }
	);
}

export async function forkThread(
	machine: string,
	threadId: string,
	body: ForkThreadRequest
): Promise<{ thread: ThreadDetail }> {
	const res = await machineRequest<{ thread?: ThreadDetail } | ThreadDetail>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/fork`,
		{
			method: 'POST',
			body: JSON.stringify(body),
			timeoutMs: WRITE_REQUEST_TIMEOUT_MS
		}
	);
	const raw = 'thread' in res && res.thread ? res.thread : (res as ThreadDetail);
	return { thread: applyCachedHostedImagePreviewsToThread(machine, raw) };
}

export function deleteThread(machine: string, threadId: string): Promise<{ ok: boolean }> {
	return machineRequest<{ ok: boolean }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}`,
		{ method: 'DELETE' }
	);
}

/** The most thread ids one batch request carries; the server refuses more. */
const BATCH_THREADS_MAX = 200;
const BATCH_FALLBACK_CONCURRENCY = 4;

function batchErrorText(err: unknown): string {
	return err instanceof Error && err.message ? err.message : 'Request failed';
}

/** One request per thread, four at a time, for a machine whose daemon has no batch endpoint. */
async function batchThreadsOneByOne(
	machine: string,
	action: BatchThreadAction,
	threadIds: string[]
): Promise<BatchThreadsResponse> {
	const succeeded = new Set<string>();
	const failed: Array<{ id: string; error: string }> = [];
	let cursor = 0;
	const worker = async (): Promise<void> => {
		while (cursor < threadIds.length) {
			const id = threadIds[cursor];
			cursor += 1;
			try {
				if (action === 'delete') {
					await deleteThread(machine, id);
				} else {
					await updateThread(machine, id, { settled: action === 'settle' });
				}
				succeeded.add(id);
			} catch (err) {
				failed.push({ id, error: batchErrorText(err) });
			}
		}
	};
	await Promise.all(
		Array.from({ length: Math.min(BATCH_FALLBACK_CONCURRENCY, threadIds.length) }, worker)
	);
	const res: BatchThreadsResponse = { succeeded: threadIds.filter((id) => succeeded.has(id)) };
	if (failed.length > 0) res.failed = failed;
	return res;
}

/**
 * Marks done, reopens or deletes many threads on one machine. A daemon from before the
 * batch endpoint answers 404 or 405; the same work then goes out one thread at a time.
 */
export async function batchThreads(
	machine: string,
	action: BatchThreadAction,
	threadIds: string[]
): Promise<BatchThreadsResponse> {
	const ids = Array.from(new Set(threadIds.filter(Boolean)));
	const succeeded: string[] = [];
	const failed: Array<{ id: string; error: string }> = [];
	for (let start = 0; start < ids.length; start += BATCH_THREADS_MAX) {
		const chunk = ids.slice(start, start + BATCH_THREADS_MAX);
		let res: BatchThreadsResponse;
		if (!(await can(machine, 'batch'))) {
			res = await batchThreadsOneByOne(machine, action, chunk);
			if (Array.isArray(res.succeeded)) succeeded.push(...res.succeeded);
			if (Array.isArray(res.failed)) failed.push(...res.failed);
			continue;
		}
		try {
			res = await machineRequest<BatchThreadsResponse>(
				machine,
				`/machines/${enc(machine)}/threads/batch`,
				{ method: 'POST', body: JSON.stringify({ action, thread_ids: chunk }) }
			);
		} catch (err) {
			if (!(err instanceof WorkspaceApiError) || (err.status !== 404 && err.status !== 405)) {
				throw err;
			}
			daemonLacks(machine, 'batch');
			res = await batchThreadsOneByOne(machine, action, chunk);
		}
		if (Array.isArray(res?.succeeded)) succeeded.push(...res.succeeded);
		if (Array.isArray(res?.failed)) failed.push(...res.failed);
	}
	const out: BatchThreadsResponse = { succeeded };
	if (failed.length > 0) out.failed = failed;
	return out;
}

/**
 * Asks the machine which open threads look finished. It only reads; no thread changes.
 * A daemon from before this route answers 404 or 405.
 */
export async function suggestDoneThreads(
	machine: string,
	req: SuggestDoneRequest,
	init?: { signal?: AbortSignal }
): Promise<SuggestDoneResponse> {
	return machineRequest<SuggestDoneResponse>(
		machine,
		`/machines/${enc(machine)}/threads/suggest-done`,
		{
			method: 'POST',
			body: JSON.stringify(req),
			signal: init?.signal,
			timeoutMs: SUGGEST_DONE_TIMEOUT_MS
		}
	);
}

export async function compactThread(
	machine: string,
	threadId: string,
	instructions?: string
): Promise<ThreadMutationResult> {
	const res = await machineRequest<unknown>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/compact?view=delta`,
		{
			method: 'POST',
			body: JSON.stringify(instructions ? { instructions } : {})
		}
	);
	return parseThreadMutationResponse(machine, res);
}

export async function runThreadShell(
	machine: string,
	threadId: string,
	command: string
): Promise<ThreadMutationResult> {
	const res = await machineRequest<unknown>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/shell?view=delta`,
		{
			method: 'POST',
			body: JSON.stringify({ command }),
			timeoutMs: SHELL_REQUEST_TIMEOUT_MS
		}
	);
	return parseThreadMutationResponse(machine, res);
}

export async function askThreadAside(
	machine: string,
	threadId: string,
	body: AsideQuestionRequest,
	signal?: AbortSignal
): Promise<AsideQuestionResponse> {
	return machineRequest<AsideQuestionResponse>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/aside`,
		{
			method: 'POST',
			body: JSON.stringify(body),
			signal,
			timeoutMs: ASIDE_REQUEST_TIMEOUT_MS
		}
	);
}

export async function askMachineAside(
	machine: string,
	body: AsideQuestionRequest,
	signal?: AbortSignal
): Promise<AsideQuestionResponse> {
	return machineRequest<AsideQuestionResponse>(
		machine,
		`/machines/${enc(machine)}/aside`,
		{
			method: 'POST',
			body: JSON.stringify(body),
			signal,
			timeoutMs: ASIDE_REQUEST_TIMEOUT_MS
		}
	);
}

export async function getCommands(
	machine: string,
	worktree?: string,
	agent?: AgentKind
): Promise<{ commands: SlashCommandOption[] }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getCommands) {
		return runHostApi(() => hostApi.getCommands!(machine, worktree, agent));
	}
	const res = await machineRequest<{ commands?: SlashCommandOption[] }>(
		machine,
		withQuery(`/machines/${enc(machine)}/commands`, { worktree, agent })
	);
	return { commands: Array.isArray(res.commands) ? res.commands : [] };
}

export async function rerunTurn(
	machine: string,
	threadId: string,
	turnIndex: number,
	body: RerunTurnRequest
): Promise<{ thread: ThreadDetail }> {
	const wireBody: RerunTurnRequest = {
		...body,
		attachments: toWireAttachments(body.attachments)
	};
	const res = await machineRequest<{ thread?: ThreadDetail } | ThreadDetail>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/turns/${turnIndex}/rerun`,
		{
			method: 'POST',
			body: JSON.stringify(wireBody),
			timeoutMs: WRITE_REQUEST_TIMEOUT_MS
		}
	);
	const raw = 'thread' in res && res.thread ? res.thread : (res as ThreadDetail);
	return { thread: applyCachedHostedImagePreviewsToThread(machine, raw) };
}

// ---------- Attachments ----------

export async function uploadAttachment(
	machine: string,
	file: File,
	opts?: { signal?: AbortSignal }
): Promise<{ attachment: AttachmentRef }> {
	const form = new FormData();
	form.append('file', file, file.name);

	const raw = await machineRequest<{ attachment?: AttachmentRef } | AttachmentRef>(
		machine,
		`/machines/${enc(machine)}/attachments`,
		{
			method: 'POST',
			body: form,
			signal: opts?.signal,
			timeoutMs: ATTACHMENT_UPLOAD_TIMEOUT_MS
		}
	);

	const att = 'attachment' in raw && raw.attachment ? raw.attachment : (raw as AttachmentRef);
	const norm = normalizeAttachment(att);

	if (needsAttachmentHydration() && norm.is_image) {
		if (file.size > maxHostedHydrateBytes()) {
			return { attachment: norm };
		}
		// Prefer server-verified MIME over browser-supplied file.type when both are valid raster types.
		const serverMime = (norm.mime || '').split(';')[0].trim().toLowerCase();
		const fileMime = (file.type || '').split(';')[0].trim().toLowerCase();
		const safeMime = ALLOWED_HYDRATE_IMAGE_MIMES.has(serverMime)
			? serverMime
			: ALLOWED_HYDRATE_IMAGE_MIMES.has(fileMime)
				? fileMime
				: '';
		if (safeMime) {
			const previewUrl = await blobToPreviewUrl(file, safeMime);
			if (previewUrl) {
				const scopeId = attachmentCacheScope(machine);
				const cacheKey = scopeId ? hostedImageCacheKey(scopeId, norm, file.name) : undefined;
				const storedUrl = cacheKey ? setCachedImagePreviewUrl(cacheKey, previewUrl) : previewUrl;
				return { attachment: { ...norm, preview_url: storedUrl } };
			}
		}
		// Never block upload completion on a remote download for unsupported raster formats (.avif/.bmp/.ico).
		return { attachment: norm };
	}

	return { attachment: norm };
}

// ---------- Local / Host GPU Voice Dictation (I-2819, I-2822) ----------

export interface VoiceStatus {
	available: boolean;
	ready: boolean;
	state?: string;
	preload_eligible?: boolean;
	backend?: string;
	model?: string;
	language?: string;
	host_id?: string;
	host_name?: string;
	host_label?: string;
}

export interface VoiceWarmResponse {
	ready: boolean;
	model: string;
	warm_ms: number;
}

export interface VoiceTranscribeResponse {
	transcript: string;
	duration_ms: number;
	inference_ms: number;
	backend: string;
	model: string;
	host_id?: string;
	host_name?: string;
	host_label?: string;
}

const VOICE_TRANSCRIBE_TIMEOUT_MS = 65_000;

function useAccountVoice(): boolean {
	return workspaceMode.isHosted || Boolean(getApiRelay());
}

export async function getVoiceStatus(_machine?: string): Promise<VoiceStatus> {
	void _machine;
	try {
		if (useAccountVoice()) {
			const st = await apiClient.getAccountVoiceStatus();
			return {
				available: Boolean(st.available),
				ready: Boolean(st.ready),
				state: st.state,
				preload_eligible: Boolean(st.preload_eligible),
				backend: st.backend,
				model: st.model,
				language: st.language,
				host_id: st.host_id,
				host_name: st.host_name,
				host_label: st.host_label
			};
		}
		return await localRequest<VoiceStatus>('/voice/status', { timeoutMs: 4_000 });
	} catch {
		return { available: false, ready: false };
	}
}

export async function enableVoiceHost(hostId: string): Promise<void> {
	if (!hostId || !useAccountVoice()) return;
	try {
		await apiClient.setHostVoice(hostId, 'on');
	} catch {
		// Best-effort promotion on first tap; retry or warm handles transient errors.
	}
}

export async function warmVoice(_machine?: string): Promise<VoiceWarmResponse | null> {
	void _machine;
	try {
		if (useAccountVoice()) {
			const res = await apiClient.warmAccountVoice();
			return { ready: res.ready, model: res.model, warm_ms: res.warm_ms };
		}
		return await localRequest<VoiceWarmResponse>('/voice/warm', {
			method: 'POST',
			timeoutMs: 90_000
		});
	} catch {
		return null;
	}
}

export async function transcribeVoice(
	wav: Blob,
	opts?: { machine?: string; signal?: AbortSignal }
): Promise<VoiceTranscribeResponse> {
	if (useAccountVoice()) {
		const res = await apiClient.transcribeAccountVoice(wav, opts?.signal);
		return {
			transcript: res.transcript,
			duration_ms: res.duration_ms,
			inference_ms: res.inference_ms,
			backend: res.backend,
			model: res.model,
			host_id: res.host_id,
			host_name: res.host_name,
			host_label: res.host_label
		};
	}
	const init: WorkspaceRequestInit = {
		method: 'POST',
		body: wav,
		headers: { 'Content-Type': 'audio/wav' },
		signal: opts?.signal,
		timeoutMs: VOICE_TRANSCRIBE_TIMEOUT_MS
	};
	return await localRequest<VoiceTranscribeResponse>('/voice/transcribe', init);
}

// ---------- Agents & Files ----------

export async function getAgents(
	machine: string,
	signal?: AbortSignal
): Promise<{ agents: AgentOption[] }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getAgents) {
		const res = await runHostApi(() => hostApi.getAgents!(machine, signal));
		return { agents: coerceArray(res.agents).map(normalizeAgentOption) };
	}
	const res = await machineRequest<{ agents: AgentOption[] }>(
		machine,
		`/machines/${enc(machine)}/agents`,
		{ signal }
	);
	return { agents: coerceArray(res.agents).map(normalizeAgentOption) };
}

// ---------- Agent logins ----------
// docs/interfaces/workspace-agent-logins.md. The pasted code travels in one
// request body and nowhere else: these functions never log, and an error
// they throw carries the daemon's code and message, never the request.

function normalizeAgentLogin(entry: AgentLogin): AgentLogin {
	return {
		...entry,
		methods: coerceArray(entry.methods),
		secret_names: coerceArray(entry.secret_names),
		attempt: entry.attempt ?? null
	};
}

/**
 * Every agent's login state on a machine. `null` when the machine's daemon
 * has no such resource (an older base answers 404): the caller then shows no
 * entry point.
 */
export async function getAgentLogins(
	machine: string,
	signal?: AbortSignal
): Promise<{ agents: AgentLogin[] } | null> {
	if (!(await can(machine, 'agent_logins'))) return null;
	try {
		const res = await machineRequest<{ agents: AgentLogin[] }>(
			machine,
			`/machines/${enc(machine)}/agent-logins`,
			{ signal }
		);
		return { agents: coerceArray(res?.agents).map(normalizeAgentLogin) };
	} catch (err) {
		if (err instanceof WorkspaceApiError && err.status === 404) {
			daemonLacks(machine, 'agent_logins');
			return null;
		}
		throw err;
	}
}

/** Reads what a daemon sent as accounts; anything malformed is dropped. */
export function normalizeAccounts(raw: unknown): AccountUsage[] {
	return coerceArray(raw as AccountUsage[]).filter(
		(a): a is AccountUsage => !!a && typeof a === 'object' && typeof a.agent === 'string'
	).map((a) => ({ ...a, windows: coerceArray(a.windows) }));
}

export interface UsageAnswer {
	accounts: AccountUsage[];
	/** The machine's clock, RFC 3339. Absent from a daemon before it. */
	now?: string;
}

async function usageRequest(machine: string, path: string, method: 'GET' | 'POST'): Promise<UsageAnswer | null> {
	if (!(await can(machine, 'usage'))) return null;
	try {
		const res = await machineRequest<UsageAnswer>(
			machine,
			`/machines/${enc(machine)}/${path}`,
			{ method }
		);
		return { accounts: normalizeAccounts(res?.accounts), now: typeof res?.now === 'string' ? res.now : undefined };
	} catch (err) {
		if (err instanceof WorkspaceApiError && (err.status === 404 || err.status === 405)) {
			daemonLacks(machine, 'usage');
			return null;
		}
		throw err;
	}
}

/** The machine's account usage, or null from a daemon without it. */
export function getUsage(machine: string): Promise<UsageAnswer | null> {
	return usageRequest(machine, 'usage', 'GET');
}

/** Asks the agents that can say, then answers like getUsage. Takes up to 15 seconds. */
export function refreshUsage(machine: string): Promise<UsageAnswer | null> {
	return usageRequest(machine, 'usage/refresh', 'POST');
}

// ---------- Goals (docs/interfaces/workspace-goals.md, DECISIONS I-2650) ----------

/** Reads what a daemon sent as a goal; null when it is not one. */
export function normalizeGoal(raw: unknown, machine?: string): Goal | null {
	if (!raw || typeof raw !== 'object') return null;
	const g = raw as Partial<Goal>;
	if (typeof g.lead_thread_id !== 'string' || !g.lead_thread_id) return null;
	const threadIds = coerceArray(g.thread_ids).filter((id): id is string => typeof id === 'string');
	const checks = Array.isArray(g.checks)
		? g.checks.filter((c) => !!c && typeof c === 'object')
		: undefined;
	const runtime =
		g.runtime && typeof g.runtime === 'object'
			? {
					...g.runtime,
					leases: coerceArray(g.runtime.leases).filter((l) => !!l && typeof l === 'object'),
					wave:
						g.runtime.wave && typeof g.runtime.wave === 'object'
							? {
									...g.runtime.wave,
									wait_for: coerceArray(g.runtime.wave.wait_for),
									done_ids: coerceArray(g.runtime.wave.done_ids)
								}
							: undefined
				}
			: undefined;
	return {
		...(g as Goal),
		machine: machine || (typeof g.machine === 'string' ? g.machine : ''),
		text: typeof g.text === 'string' ? g.text : '',
		name: typeof g.name === 'string' ? g.name : '',
		now: typeof g.now === 'string' ? g.now : '',
		steps: coerceArray(g.steps).filter((s) => !!s && typeof s === 'object'),
		decisions: coerceArray(g.decisions).filter((d) => !!d && typeof d === 'object'),
		thread_ids: threadIds.includes(g.lead_thread_id) ? threadIds : [g.lead_thread_id, ...threadIds],
		checks,
		runtime,
		revision: typeof g.revision === 'number' ? g.revision : 0
	};
}

function goalPath(machine: string, lead?: string, rest = ''): string {
	return `/machines/${enc(machine)}/goals${lead ? `/${enc(lead)}` : ''}${rest}`;
}

async function goalWrite(
	machine: string,
	path: string,
	method: 'POST' | 'PATCH' | 'PUT',
	body?: unknown
): Promise<Goal> {
	const res = await machineRequest<{ goal?: unknown }>(machine, path, {
		method,
		body: body === undefined ? undefined : JSON.stringify(body),
		timeoutMs: WRITE_REQUEST_TIMEOUT_MS
	});
	const goal = normalizeGoal(res?.goal, machine);
	if (!goal) throw new WorkspaceApiError(502, 'The machine sent no goal back.', 'bad_goal');
	return goal;
}

/** The machine's goals, or null from a daemon without them (404 or 405). */
export async function listGoals(machine: string, signal?: AbortSignal): Promise<Goal[] | null> {
	if (!(await can(machine, 'goals'))) return null;
	try {
		const res = await machineRequest<{ goals?: unknown[] }>(machine, goalPath(machine), { signal });
		// A stand-in or a proxy that answers `{}` to every GET is not a daemon with goals.
		if (!res || !Array.isArray(res.goals)) return null;
		return res.goals
			.map((g) => normalizeGoal(g, machine))
			.filter((g): g is Goal => g !== null);
	} catch (err) {
		if (err instanceof WorkspaceApiError && (err.status === 404 || err.status === 405)) {
			daemonLacks(machine, 'goals');
			return null;
		}
		throw err;
	}
}

/** Starts a goal. With `thread_id` that thread leads it; without, the daemon makes the lead. */
export async function startGoal(
	machine: string,
	body: StartGoalRequest
): Promise<{ goal: Goal; thread: ThreadDetail }> {
	const res = await machineRequest<{ goal?: unknown; thread: ThreadDetail }>(
		machine,
		goalPath(machine),
		{ method: 'POST', body: JSON.stringify(body), timeoutMs: WRITE_REQUEST_TIMEOUT_MS }
	);
	const goal = normalizeGoal(res?.goal, machine);
	if (!goal || !res?.thread) {
		throw new WorkspaceApiError(502, 'The machine sent no goal back.', 'bad_goal');
	}
	return {
		goal,
		thread: applyCachedHostedImagePreviewsToThread(machine, normalizeThreadDetail(res.thread))
	};
}

/** Left out, `workers`, `context`, and `policy` stay as they are; null resets them. */
export function editGoal(
	machine: string,
	lead: string,
	change: {
		text?: string;
		name?: string;
		workers?: GoalWorkers | null;
		context?: GoalContext | null;
		policy?: GoalPolicy | null;
		steer_active?: boolean;
	}
): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead), 'PATCH', change);
}

/** Portable repo and user skills installed on the machine for Start/Edit Goal context. */
export async function listSkills(machine: string, signal?: AbortSignal): Promise<SkillOption[]> {
	try {
		const res = await machineRequest<{ skills?: unknown[] }>(
			machine,
			`/machines/${enc(machine)}/skills`,
			{ signal }
		);
		if (!res || !Array.isArray(res.skills)) return [];
		return res.skills.filter(
			(s): s is SkillOption =>
				Boolean(s && typeof s === 'object' && typeof (s as SkillOption).name === 'string')
		);
	} catch (err) {
		if (err instanceof WorkspaceApiError && (err.status === 404 || err.status === 405)) return [];
		throw err;
	}
}

/** Everything committed in the lead's checkout since the goal began. */
export function getGoalChanges(machine: string, lead: string): Promise<CommitProof> {
	return machineRequest<CommitProof>(machine, goalPath(machine, lead, '/changes'));
}

export function pauseGoal(machine: string, lead: string, mode?: 'drain' | 'stop'): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead, '/pause'), 'POST', mode ? { mode } : undefined);
}

/** Cancels every active turn and check in the goal and marks it paused (DECISIONS I-2768). */
export async function stopGoalAll(
	machine: string,
	lead: string
): Promise<{ goal: Goal; stopped_threads: string[] }> {
	const res = await machineRequest<{ goal?: unknown; stopped_threads?: unknown }>(
		machine,
		goalPath(machine, lead, '/stop'),
		{ method: 'POST', timeoutMs: WRITE_REQUEST_TIMEOUT_MS }
	);
	const goal = normalizeGoal(res?.goal, machine);
	if (!goal) throw new WorkspaceApiError(502, 'The machine sent no goal back.', 'bad_goal');
	return {
		goal,
		stopped_threads: coerceArray(res?.stopped_threads as string[]).filter(
			(id): id is string => typeof id === 'string'
		)
	};
}

/** Lease-aware wake: wakes the lead only when no active leases exist (DECISIONS I-2768). */
export async function wakeGoal(machine: string, lead: string): Promise<WakeGoalResult> {
	const res = await machineRequest<{ goal?: unknown; status?: string; message?: string }>(
		machine,
		goalPath(machine, lead, '/wake'),
		{ method: 'POST', timeoutMs: WRITE_REQUEST_TIMEOUT_MS }
	);
	const goal = normalizeGoal(res?.goal, machine);
	if (!goal) throw new WorkspaceApiError(502, 'The machine sent no goal back.', 'bad_goal');
	const status = (res?.status || 'woken') as WakeGoalResult['status'];
	return { goal, status, message: typeof res?.message === 'string' ? res.message : undefined };
}

/** Rotates the lead's provider session with a compact Blackboard snapshot (DECISIONS I-2768). */
export function rotateGoalConductor(
	machine: string,
	lead: string,
	req?: { note?: string; wake?: boolean }
): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead, '/rotate'), 'POST', req ?? {});
}

/** Runs a daemon-verified check command on the goal and persists pass/fail (DECISIONS I-2768). */
export async function runGoalCheck(
	machine: string,
	lead: string,
	req: { name: string; command: string; worktree?: string }
): Promise<{ goal: Goal; check: GoalCheck }> {
	const res = await machineRequest<{ goal?: unknown; check?: GoalCheck }>(
		machine,
		goalPath(machine, lead, '/checks/run'),
		{ method: 'POST', body: JSON.stringify(req), timeoutMs: 135_000 }
	);
	const goal = normalizeGoal(res?.goal, machine);
	if (!goal || !res?.check) throw new WorkspaceApiError(502, 'The machine sent no check back.', 'bad_goal');
	return { goal, check: res.check };
}

export function resumeGoal(machine: string, lead: string): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead, '/resume'), 'POST');
}

/** Removes the goal. Its threads stay. */
export async function removeGoal(machine: string, lead: string): Promise<void> {
	await machineRequest<unknown>(machine, goalPath(machine, lead), {
		method: 'DELETE',
		timeoutMs: WRITE_REQUEST_TIMEOUT_MS
	});
}

export interface GoalStepsWrite {
	name?: string;
	now: string;
	steps: {
		id?: string;
		title: string;
		state: GoalStepState;
		thread_id?: string;
		proof?: string;
		note?: string;
	}[];
}

/** The lead's own writes. The app has no control that calls them; they are here for tools and tests. */
export function putGoalSteps(machine: string, lead: string, body: GoalStepsWrite): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead, '/steps'), 'PUT', body);
}

export function addGoalDecision(
	machine: string,
	lead: string,
	body: { what: string; why: string }
): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead, '/decisions'), 'POST', body);
}

export function finishGoal(machine: string, lead: string, now: string): Promise<Goal> {
	return goalWrite(machine, goalPath(machine, lead, '/finish'), 'POST', { now });
}

/** Goes on now from a usage limit, on the named agent or the thread's own. */
export async function continueThread(
	machine: string,
	threadId: string,
	body: { agent?: AgentKind; model?: string; effort?: EffortLevel } = {}
): Promise<{ thread: ThreadDetail }> {
	const res = await machineRequest<{ thread: ThreadDetail }>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/continue`,
		{ method: 'POST', body: JSON.stringify(body), timeoutMs: WRITE_REQUEST_TIMEOUT_MS }
	);
	return { thread: applyCachedHostedImagePreviewsToThread(machine, res.thread) };
}

/** One agent with its live attempt's sign-in URL and device code. */
export async function getAgentLogin(
	machine: string,
	agent: AgentKind,
	signal?: AbortSignal
): Promise<AgentLogin> {
	const res = await machineRequest<{ agent: AgentLogin }>(
		machine,
		`/machines/${enc(machine)}/agent-logins/${enc(agent)}`,
		{ signal }
	);
	return normalizeAgentLogin(res.agent);
}

/**
 * Starts the CLI's login, or joins the one already running for that agent.
 * The daemon answers once it has a sign-in page, or after 30 seconds.
 */
export async function startAgentLogin(
	machine: string,
	agent: AgentKind,
	method?: string
): Promise<{ agent: AgentLogin; joined: boolean }> {
	const res = await machineRequest<{ agent: AgentLogin; joined?: boolean }>(
		machine,
		`/machines/${enc(machine)}/agent-logins/${enc(agent)}/attempt`,
		{
			method: 'POST',
			body: JSON.stringify(method ? { method } : {}),
			timeoutMs: WRITE_REQUEST_TIMEOUT_MS
		}
	);
	return { agent: normalizeAgentLogin(res.agent), joined: res.joined === true };
}

/** Hands the pasted code to the CLI. */
export async function submitAgentLoginCode(
	machine: string,
	agent: AgentKind,
	attemptId: string,
	code: string
): Promise<AgentLogin> {
	const res = await machineRequest<{ agent: AgentLogin }>(
		machine,
		`/machines/${enc(machine)}/agent-logins/${enc(agent)}/attempt/code`,
		{
			method: 'POST',
			body: JSON.stringify({ attempt_id: attemptId, code })
		}
	);
	return normalizeAgentLogin(res.agent);
}

/** Ends the live attempt; with none, the daemon still answers 200. */
export async function cancelAgentLogin(machine: string, agent: AgentKind): Promise<AgentLogin> {
	const res = await machineRequest<{ agent: AgentLogin }>(
		machine,
		`/machines/${enc(machine)}/agent-logins/${enc(agent)}/attempt`,
		{ method: 'DELETE' }
	);
	return normalizeAgentLogin(res.agent);
}

export async function getAgentRelay(
	machine: string,
	signal?: AbortSignal
): Promise<AgentRelayResponse> {
	const hostApi = workspaceHost.transport?.api;
	const res = hostApi?.getAgentRelay
		? await runHostApi(() => hostApi.getAgentRelay!(machine, signal))
		: await machineRequest<AgentRelayResponse>(
				machine,
				`/machines/${enc(machine)}/agents/relay`,
				{ signal }
			);
	const rawMessages = coerceArray(res.messages);
	const seenIds = new Set<string>();
	const dedupedMessages = rawMessages.filter((m) => {
		if (!m || !m.id) return false;
		if (seenIds.has(m.id)) return false;
		seenIds.add(m.id);
		return true;
	});
	return {
		machine: res.machine || machine,
		relay_available: Boolean(res.relay_available),
		relay_enabled: Boolean(res.relay_enabled),
		peers: coerceArray(res.peers),
		messages: dedupedMessages,
		subagents: coerceArray(res.subagents)
	};
}

export async function sendAgentRelay(
	machine: string,
	req: RelaySendRequest
): Promise<RelaySendResponse> {
	return machineRequest<RelaySendResponse>(
		machine,
		`/machines/${enc(machine)}/agents/relay/send`,
		{
			method: 'POST',
			body: JSON.stringify(req)
		}
	);
}

export async function searchFiles(
	machine: string,
	params?: { worktree?: string; q?: string },
	signal?: AbortSignal
): Promise<{ files: string[] }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.searchFiles) {
		const res = await runHostApi(() => hostApi.searchFiles!(machine, params, signal));
		return { files: coerceArray(res.files) };
	}
	const res = await machineRequest<{ files: string[] }>(
		machine,
		withQuery(`/machines/${enc(machine)}/files`, params),
		{ signal }
	);
	return { files: coerceArray(res.files) };
}

// ---------- Universal File & Folder Viewer ----------

function normalizeFsResponse(res: FsResponse): FsResponse {
	return {
		...res,
		breadcrumbs: coerceArray(res.breadcrumbs),
		entries: Array.isArray(res.entries) ? res.entries : undefined,
		siblings: Array.isArray(res.siblings) ? res.siblings : undefined
	};
}

export async function getMachineFS(
	machine: string,
	opts?: {
		path?: string;
		worktree?: string;
		showHidden?: boolean;
		offset?: number;
		limit?: number;
	},
	signal?: AbortSignal
): Promise<FsResponse> {
	const res = await machineRequest<FsResponse>(
		machine,
		withQuery(`/machines/${enc(machine)}/fs`, {
			path: opts?.path,
			worktree: opts?.worktree,
			show_hidden: opts?.showHidden ? '1' : undefined,
			offset: opts?.offset && opts.offset > 0 ? opts.offset : undefined,
			limit: opts?.limit && opts.limit > 0 ? opts.limit : undefined
		}),
		{ signal }
	);
	return normalizeFsResponse(res);
}

export function getFsRawDirectUrl(
	machine: string,
	path: string,
	download?: boolean,
	worktree?: string
): string {
	return `${API_BASE}${withQuery(`/machines/${enc(machine)}/fs/raw`, {
		path,
		worktree,
		download: download ? '1' : undefined
	})}`;
}

export async function fetchFsRawBlob(
	machine: string,
	path: string,
	opts?: { download?: boolean; worktree?: string; ifNoneMatch?: string; signal?: AbortSignal }
): Promise<{ blob: Blob; contentType: string; etag?: string; notModified?: boolean }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.fetchFsRawBlob) {
		return runHostApi(() => hostApi.fetchFsRawBlob!(machine, path, opts));
	}
	const relPath = withQuery(`/machines/${enc(machine)}/fs/raw`, {
		path,
		worktree: opts?.worktree,
		download: opts?.download ? '1' : undefined
	});

	let res: Response;
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		const token = await getAccessToken();
		const headers: Record<string, string> = { Authorization: `Bearer ${token}` };
		if (opts?.ifNoneMatch) headers['If-None-Match'] = opts.ifNoneMatch;
		res = await fetch(apiClient.workspaceApiUrl(projectId, relPath), {
			headers,
			signal: opts?.signal
		});
	} else {
		const headers: Record<string, string> = {};
		if (opts?.ifNoneMatch) headers['If-None-Match'] = opts.ifNoneMatch;
		res = await fetch(`${API_BASE}${relPath}`, {
			credentials: 'same-origin',
			headers: opts?.ifNoneMatch ? headers : undefined,
			signal: opts?.signal
		});
	}

	if (res.status === 304) {
		return {
			blob: new Blob(),
			contentType: '',
			etag: res.headers.get('ETag') ?? opts?.ifNoneMatch,
			notModified: true
		};
	}

	if (!res.ok) {
		throw await parseErrorResponse(res);
	}

	const blob = await res.blob();
	const contentType = (res.headers.get('Content-Type') || blob.type || '')
		.split(';')[0]
		.trim()
		.toLowerCase();
	const etag = res.headers.get('ETag') ?? undefined;
	return { blob, contentType, etag };
}

export async function downloadFsFile(
	machine: string,
	path: string,
	filename?: string,
	worktree?: string
): Promise<void> {
	if (typeof document === 'undefined') return;
	const { blob } = await fetchFsRawBlob(machine, path, { download: true, worktree });
	const href = URL.createObjectURL(blob);
	try {
		const a = document.createElement('a');
		a.href = href;
		a.download = filename || path.split('/').pop() || 'file';
		document.body.appendChild(a);
		a.click();
		a.remove();
	} finally {
		setTimeout(() => URL.revokeObjectURL(href), 1000);
	}
}

// ---------- Git & Diffs ----------

export async function getGitState(
	machine: string,
	worktree?: string,
	signal?: AbortSignal
): Promise<GitState> {
	const res = await machineRequest<GitState>(
		machine,
		withQuery(`/machines/${enc(machine)}/git`, { worktree }),
		{ signal }
	);
	return normalizeGitState(res);
}

/** One commit, for a goal step's proof (docs/interfaces/workspace-goals.md, "A commit as proof"). */
export function getGitCommitShow(
	machine: string,
	params: { sha: string; worktree?: string },
	signal?: AbortSignal
): Promise<CommitProof> {
	return machineRequest<CommitProof>(
		machine,
		withQuery(`/machines/${enc(machine)}/git/commits/${enc(params.sha)}`, { worktree: params.worktree }),
		{ signal }
	);
}

export function getGitDiff(
	machine: string,
	params: { worktree?: string; path: string; staged?: boolean },
	signal?: AbortSignal
): Promise<GitDiffResponse> {
	return machineRequest<GitDiffResponse>(
		machine,
		withQuery(`/machines/${enc(machine)}/git/diff`, {
			worktree: params.worktree,
			path: params.path,
			staged: params.staged ? 'true' : undefined
		}),
		{ signal }
	);
}

export function stageGitFiles(
	machine: string,
	body: { worktree: string; paths: string[]; action: GitStageAction }
): Promise<{ ok: boolean }> {
	return machineRequest<{ ok: boolean }>(machine, `/machines/${enc(machine)}/git/stage`, {
		method: 'POST',
		body: JSON.stringify(body)
	});
}

export function commitGit(
	machine: string,
	body: { worktree: string; message: string }
): Promise<GitCommitResponse> {
	return machineRequest<GitCommitResponse>(machine, `/machines/${enc(machine)}/git/commit`, {
		method: 'POST',
		body: JSON.stringify(body)
	});
}

export async function listThreadCheckpoints(
	machine: string,
	threadId: string,
	signal?: AbortSignal
): Promise<ThreadCheckpointsResponse> {
	const hostApi = workspaceHost.transport?.api;
	const res = hostApi?.listThreadCheckpoints
		? await runHostApi(() => hostApi.listThreadCheckpoints!(machine, threadId, signal))
		: await machineRequest<ThreadCheckpointsResponse>(
				machine,
				`/machines/${enc(machine)}/threads/${enc(threadId)}/checkpoints`,
				{ signal }
			);
	return {
		...res,
		checkpoints: coerceArray(res.checkpoints).map((cp) => ({
			...cp,
			files: coerceArray(cp.files)
		}))
	};
}

export async function getCheckpointDiff(
	machine: string,
	threadId: string,
	ordinal: number,
	fromOrdinal?: number,
	signal?: AbortSignal
): Promise<CheckpointDiffResponse> {
	const res = await machineRequest<CheckpointDiffResponse>(
		machine,
		withQuery(
			`/machines/${enc(machine)}/threads/${enc(threadId)}/checkpoints/${ordinal}/diff`,
			fromOrdinal !== undefined ? { from: String(fromOrdinal) } : undefined
		),
		{ signal }
	);
	return {
		...res,
		files: coerceArray(res.files)
	};
}

export async function rewindThread(
	machine: string,
	threadId: string,
	body: RewindThreadRequest
): Promise<RewindThreadResponse> {
	const res = await machineRequest<RewindThreadResponse>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}/rewind`,
		{
			method: 'POST',
			body: JSON.stringify(body),
			timeoutMs: WRITE_REQUEST_TIMEOUT_MS
		}
	);
	return {
		...res,
		thread: applyCachedHostedImagePreviewsToThread(machine, res.thread),
		attachments: Array.isArray(res.attachments)
			? res.attachments.map((att) => applyCachedHostedImagePreview(machine, att))
			: undefined
	};
}

export async function getGitBranches(
	machine: string,
	worktree?: string,
	signal?: AbortSignal
): Promise<GitBranchesResponse> {
	const res = await machineRequest<GitBranchesResponse>(
		machine,
		withQuery(`/machines/${enc(machine)}/git/branches`, { worktree }),
		{ signal }
	);
	return {
		...res,
		branches: coerceArray(res.branches),
		worktrees: coerceArray(res.worktrees)
	};
}

export function shipGit(machine: string, body: GitShipRequest): Promise<GitShipResponse> {
	return machineRequest<GitShipResponse>(machine, `/machines/${enc(machine)}/git/ship`, {
		method: 'POST',
		body: JSON.stringify(body)
	});
}

// ---------- Ports, Preview & Browser ----------

export async function getPorts(
	machine: string,
	signalOrOpts?: AbortSignal | { signal?: AbortSignal; fresh?: boolean }
): Promise<{ ports: ListeningPort[] }> {
	const signal =
		signalOrOpts && 'aborted' in signalOrOpts ? signalOrOpts : signalOrOpts?.signal;
	const fresh =
		signalOrOpts && !('aborted' in signalOrOpts) ? Boolean(signalOrOpts.fresh) : false;
	const res = await machineRequest<{ ports: ListeningPort[] }>(
		machine,
		withQuery(`/machines/${enc(machine)}/ports`, fresh ? { fresh: 1 } : undefined),
		{ signal }
	);
	return { ports: coerceArray(res.ports) };
}

export async function stopPort(machine: string, port: number): Promise<{ ok: boolean; port: number }> {
	return machineRequest<{ ok: boolean; port: number }>(
		machine,
		`/machines/${enc(machine)}/ports/${port}/stop`,
		{ method: 'POST' }
	);
}

export async function mintPreview(machine: string, port: number): Promise<PreviewMintResponse> {
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		return apiClient.mintWorkspacePreview(projectId, port);
	}
	return localRequest<PreviewMintResponse>(`/machines/${enc(machine)}/preview/mint`, {
		method: 'POST',
		body: JSON.stringify({ port })
	});
}

export async function capturePreviewScreenshot(
	machine: string,
	port: number,
	opts?: Omit<ScreenshotCaptureRequest, 'port'>,
	signal?: AbortSignal
): Promise<ScreenshotCaptureResponse> {
	const res = await machineRequest<ScreenshotCaptureResponse>(
		machine,
		`/machines/${enc(machine)}/preview/screenshot`,
		{
			method: 'POST',
			body: JSON.stringify({ port, ...opts }),
			signal
		}
	);
	return {
		...res,
		attachment: await hydrateHostedAttachment(machine, res.attachment)
	};
}

export async function captureBrowserScreenshot(
	machine: string,
	signal?: AbortSignal
): Promise<ScreenshotCaptureResponse> {
	const res = await machineRequest<ScreenshotCaptureResponse>(
		machine,
		`/machines/${enc(machine)}/browser/screenshot`,
		{
			method: 'POST',
			body: JSON.stringify({}),
			signal
		}
	);
	return {
		...res,
		attachment: await hydrateHostedAttachment(machine, res.attachment)
	};
}

let noVncModulePromise: Promise<typeof import('@novnc/novnc')> | null = null;

/** Preloads and memoizes @novnc/novnc so opening the browser tab never stalls on a cold chunk fetch. */
export function preloadNoVNC(): Promise<typeof import('@novnc/novnc')> {
	if (!noVncModulePromise) {
		noVncModulePromise = import('@novnc/novnc').catch((err) => {
			noVncModulePromise = null;
			throw err;
		});
	}
	return noVncModulePromise;
}

export interface PreparedBrowserStream {
	available: boolean;
	bridge_active: boolean;
	/** Hosted mint answered that the machine is resting; do not open the stream. */
	resting?: boolean;
}

/** True when the browser stream rides the control-plane API view route (ticket mint + close reasons). */
export function isHostedBrowserStream(): boolean {
	return !workspaceHost.transport?.api?.browserWsUrl && workspaceMode.isHosted;
}

export { clearHostedBrowserViewCache };

/**
 * Fast-path stream preparation for MachineBrowserView:
 * - Desktop: returns immediately (0ms) because desktopd's /browser/rfb endpoint
 *   lazily bootstraps SSH + cached VNC password on WebSocket upgrade.
 * - Hosted/Mobile: only awaits the control-plane view-ticket mint (never blocks
 *   on a secondary guest HTTP /browser/tabs round-trip).
 * - Local: probes local /browser/tabs directly.
 * Throws on transport/API failures so callers distinguish an unreachable daemon or
 * refused mint from an explicit `available: false` answer.
 */
export async function prepareBrowserStream(
	machine: string,
	signal?: AbortSignal,
	opts?: { force?: boolean }
): Promise<PreparedBrowserStream> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.browserWsUrl) {
		const bridgeActive = Boolean(
			workspaceHost.getMachineOverviewExtension?.(machine)?.bridge?.active
		);
		return { available: true, bridge_active: bridgeActive };
	}
	if (workspaceMode.isHosted) {
		const minted = await mintHostedBrowserView(machine, { force: opts?.force });
		return { available: true, bridge_active: false, resting: minted.resting };
	}
	const res = await localRequest<BrowserTabsResponse>(
		`/machines/${enc(machine)}/browser/tabs`,
		{ signal }
	);
	return { available: Boolean(res.available), bridge_active: Boolean(res.bridge_active) };
}

/** Non-blocking background check for whether the laptop Chrome bridge is active on machine. */
export async function fetchBrowserBridgeActive(
	machine: string,
	signal?: AbortSignal
): Promise<boolean> {
	if (workspaceHost.transport?.api?.browserWsUrl) {
		return Boolean(workspaceHost.getMachineOverviewExtension?.(machine)?.bridge?.active);
	}
	if (workspaceMode.isHosted) {
		const guestTabs = await hostedGuestRequest<BrowserTabsResponse>(
			machine,
			`/machines/${enc(machine)}/browser/tabs`,
			{ signal }
		).catch(() => undefined);
		return Boolean(guestTabs?.bridge_active);
	}
	const res = await localRequest<BrowserTabsResponse>(
		`/machines/${enc(machine)}/browser/tabs`,
		{ signal }
	).catch(() => undefined);
	return Boolean(res?.bridge_active);
}

/**
 * Passively asks the guest daemon whether Chromium is still running without
 * triggering socket activation on port 9224 (DECISIONS I-2770).
 * Returns `true` when running, `false` when confirmed exited, or `null` when
 * the daemon is unreachable, older (404), or omits the `running` boolean.
 */
export async function fetchBrowserRunningStatus(
	machine: string,
	signal?: AbortSignal
): Promise<boolean | null> {
	try {
		const res = await machineRequest<Partial<BrowserStatusResponse>>(
			machine,
			`/machines/${enc(machine)}/browser/status`,
			{ signal, timeoutMs: 2500 }
		);
		if (typeof res?.running === 'boolean') {
			return res.running;
		}
		return null;
	} catch {
		return null;
	}
}

export async function getBrowserTabs(
	machine: string,
	signal?: AbortSignal
): Promise<BrowserTabsResponse> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getBrowserTabs) {
		const res = await runHostApi(() => hostApi.getBrowserTabs!(machine, signal));
		return { ...res, tabs: coerceArray(res.tabs) };
	}
	if (workspaceMode.isHosted) {
		try {
			await mintHostedBrowserViewUrl(machine);
		} catch {
			return { available: false, bridge_active: false, tabs: [] };
		}
		// Optionally enrich bridge/tab metadata from guest daemon without failing VNC availability.
		const guestTabs = await hostedGuestRequest<BrowserTabsResponse>(
			machine,
			`/machines/${enc(machine)}/browser/tabs`,
			{ signal }
		).catch(() => undefined);
		return {
			available: true,
			bridge_active: guestTabs?.bridge_active ?? false,
			tabs: coerceArray(guestTabs?.tabs)
		};
	}

	const res = await localRequest<BrowserTabsResponse>(
		`/machines/${enc(machine)}/browser/tabs`,
		{ signal }
	);
	return { ...res, tabs: coerceArray(res.tabs) };
}

export async function mutateBrowserTabs(
	machine: string,
	body: BrowserTabActionRequest
): Promise<{ tabs: BrowserTab[] }> {
	const res = await machineRequest<{ tabs: BrowserTab[] }>(
		machine,
		`/machines/${enc(machine)}/browser/tabs`,
		{
			method: 'POST',
			body: JSON.stringify(body)
		}
	);
	return { tabs: coerceArray(res.tabs) };
}

// ---------- Terminals ----------

export async function getTerminals(
	machine: string,
	signal?: AbortSignal
): Promise<{ windows: TerminalWindow[] }> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getTerminals) {
		const res = await runHostApi(() => hostApi.getTerminals!(machine, signal));
		return { windows: coerceArray(res.windows) };
	}
	const res = await machineRequest<{ windows: TerminalWindow[] }>(
		machine,
		`/machines/${enc(machine)}/terminals`,
		{ signal }
	);
	return { windows: coerceArray(res.windows) };
}

export function createTerminal(
	machine: string,
	body?: { cwd?: string; name?: string; command?: string }
): Promise<{ window: TerminalWindow }> {
	return machineRequest<{ window: TerminalWindow }>(
		machine,
		`/machines/${enc(machine)}/terminals`,
		{
			method: 'POST',
			body: JSON.stringify(body ?? {})
		}
	);
}

export function deleteTerminal(machine: string, windowId: string): Promise<{ ok: boolean }> {
	return machineRequest<{ ok: boolean }>(
		machine,
		`/machines/${enc(machine)}/terminals/${enc(windowId)}`,
		{ method: 'DELETE' }
	);
}

// ---------- Scripts ----------

export interface ScriptsResponse {
	scripts: WorkspaceScript[];
	detected: DetectedScript[];
}

/** null: the machine's daemon is from before scripts. */
export async function getScripts(
	machine: string,
	worktree?: string
): Promise<ScriptsResponse | null> {
	if (!(await can(machine, 'scripts'))) return null;
	const qs = worktree ? `?worktree=${encodeURIComponent(worktree)}` : '';
	try {
		const res = await machineRequest<ScriptsResponse>(
			machine,
			`/machines/${enc(machine)}/scripts${qs}`
		);
		if (!Array.isArray(res?.scripts)) return null; // something else answered for the route
		return { scripts: res.scripts, detected: coerceArray(res.detected) };
	} catch (err) {
		if (err instanceof WorkspaceApiError && (err.status === 404 || err.status === 405)) {
			daemonLacks(machine, 'scripts');
			return null;
		}
		throw err;
	}
}

// ---------- Attention and desks (docs/interfaces/workspace-attention.md) ----------

async function gated<T>(
	machine: string,
	feature: DaemonFeature,
	call: () => Promise<T>
): Promise<T | null> {
	if (!(await can(machine, feature))) return null;
	try {
		return await call();
	} catch (err) {
		if (err instanceof WorkspaceApiError && (err.status === 404 || err.status === 405)) {
			daemonLacks(machine, feature);
			return null;
		}
		throw err;
	}
}

/** Tells a machine's daemon which of its threads are on your screen. False: it has no such route. */
export async function putAttention(machine: string, beat: AttentionBeat): Promise<boolean> {
	const res = await gated(machine, 'attention', () =>
		machineRequest<{ ok: boolean }>(machine, `/machines/${enc(machine)}/attention`, {
			method: 'PUT',
			body: JSON.stringify(beat),
			keepalive: true
		})
	);
	return res !== null;
}

/** What you have beside a thread and what its agent put there. Null on a daemon without desks. */
export async function getDesk(machine: string, threadId: string): Promise<DeskResponse | null> {
	const res = await gated(machine, 'desk', () =>
		machineRequest<DeskResponse>(machine, `/machines/${enc(machine)}/threads/${enc(threadId)}/desk`)
	);
	if (!res || !Array.isArray(res.items)) return null;
	return res;
}

/** Tells the daemon what is open beside a thread, and which of the agent's items you opened. */
export async function putDesk(
	machine: string,
	threadId: string,
	body: DeskView & { client_id: string; seen_item_ids?: string[] }
): Promise<DeskResponse | null> {
	const res = await gated(machine, 'desk', () =>
		machineRequest<DeskResponse>(machine, `/machines/${enc(machine)}/threads/${enc(threadId)}/desk`, {
			method: 'PUT',
			body: JSON.stringify(body)
		})
	);
	if (!res || !Array.isArray(res.items)) return null;
	return res;
}

/** Adds a script, or replaces the one with its id. */
export async function saveScript(
	machine: string,
	script: Omit<WorkspaceScript, 'id'> & { id?: string },
	worktree?: string
): Promise<WorkspaceScript> {
	const { id, ...body } = script;
	const res = await machineRequest<{ script: WorkspaceScript }>(
		machine,
		`/machines/${enc(machine)}/scripts${id ? `/${enc(id)}` : ''}`,
		{ method: id ? 'PUT' : 'POST', body: JSON.stringify({ ...body, worktree }) }
	);
	return res.script;
}

export async function deleteScript(machine: string, id: string, worktree?: string): Promise<void> {
	const qs = worktree ? `?worktree=${encodeURIComponent(worktree)}` : '';
	await machineRequest<{ ok: boolean }>(
		machine,
		`/machines/${enc(machine)}/scripts/${enc(id)}${qs}`,
		{ method: 'DELETE' }
	);
}

/** Runs a script in its own window, or finds the one where it runs. */
export function runScript(
	machine: string,
	id: string,
	body: { worktree?: string; restart?: boolean }
): Promise<{ window: TerminalWindow; already_running?: boolean }> {
	return machineRequest<{ window: TerminalWindow; already_running?: boolean }>(
		machine,
		`/machines/${enc(machine)}/scripts/${enc(id)}/run`,
		{ method: 'POST', body: JSON.stringify(body) }
	);
}

// ---------- Governance, Approvals, Grants, Triggers & Snapshots ----------

export async function getGovernance(
	machine: string,
	signal?: AbortSignal
): Promise<MachineGovernance> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getGovernance) {
		return normalizeGovernance(await runHostApi(() => hostApi.getGovernance!(machine, signal)));
	}
	if (workspaceMode.isHosted) {
		const project = workspaceMode.projectForSlug(machine);
		const guestPromise =
			project && project.state === 'running' && !project.resting
				? hostedGuestRequest<MachineGovernance>(
						machine,
						`/machines/${enc(machine)}/governance`,
						{ signal }
					)
						.then(normalizeGovernance)
						.catch(() => undefined)
				: Promise.resolve(undefined);
		const [cpGov, guestGov] = await Promise.all([fetchHostedGovernance(machine), guestPromise]);
		if (guestGov) {
			const seenIds = new Set(cpGov.pending_approvals.map((a) => a.id));
			const mergedApprovals: PendingApproval[] = [...cpGov.pending_approvals];
			for (const item of guestGov.pending_approvals) {
				if (!seenIds.has(item.id)) {
					seenIds.add(item.id);
					mergedApprovals.push(item);
				}
			}
			return normalizeGovernance({
				...cpGov,
				notify_when_away: guestGov.notify_when_away ?? cpGov.notify_when_away,
				notify_channels_configured:
					guestGov.notify_channels_configured ?? cpGov.notify_channels_configured,
				mcp_servers: guestGov.mcp_servers,
				pending_approvals: mergedApprovals
			});
		}
		return normalizeGovernance(cpGov);
	}

	const res = await localRequest<MachineGovernance>(`/machines/${enc(machine)}/governance`, {
		signal
	});
	return normalizeGovernance(res);
}

export async function decideApproval(
	machine: string,
	approvalId: string,
	body: ApprovalDecisionRequest
): Promise<ApprovalDecisionResponse> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.decideApproval) {
		const res = await runHostApi(() => hostApi.decideApproval!(machine, approvalId, body));
		return {
			...res,
			grant: res.grant ? normalizeConnectorGrant(res.grant) : undefined
		};
	}
	if (workspaceMode.isHosted && body.kind !== 'questionnaire') {
		const question = getControlPlaneQuestion(approvalId);
		if (question) {
			return decideHostedControlPlaneQuestion(question, machine, body);
		}
		const fallback = await decideHostedControlPlaneQuestionFallback(machine, approvalId, body);
		if (fallback) {
			return fallback;
		}
	}
	if (body.secret_value_b64 !== undefined) {
		throw new Error('Secrets can only be saved to the control plane.');
	}
	const res = await machineRequest<ApprovalDecisionResponse>(
		machine,
		`/machines/${enc(machine)}/approvals/${enc(approvalId)}`,
		{
			method: 'POST',
			body: JSON.stringify(body)
		}
	);
	return {
		...res,
		grant: res.grant ? normalizeConnectorGrant(res.grant) : undefined
	};
}

export async function holdApprovalQuestion(machine: string, approvalId: string): Promise<void> {
	if (!workspaceMode.isHosted) return;
	await holdHostedControlPlaneQuestion(machine, approvalId);
}

export async function grantConnector(
	machine: string,
	body: { connector: string; scope: string; duration_s: number }
): Promise<{ grant: ConnectorGrant }> {
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		const created = await apiClient.createProjectGrant(projectId, body);
		return {
			grant: normalizeConnectorGrant({
				id: created.id,
				connector: created.connector,
				kind: (created.kind as ConnectorGrant['kind']) || 'github',
				health: 'ok',
				status: 'live',
				scope: created.scope,
				available_scopes: [],
				expires_at: created.expires_at
			})
		};
	}
	const res = await localRequest<{ grant: ConnectorGrant }>(`/machines/${enc(machine)}/grants`, {
		method: 'POST',
		body: JSON.stringify(body)
	});
	return { grant: normalizeConnectorGrant(res.grant) };
}

export async function revokeGrant(machine: string, grantId: string): Promise<{ ok: boolean }> {
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		await apiClient.revokeProjectGrant(projectId, grantId);
		return { ok: true };
	}
	return localRequest<{ ok: boolean }>(`/machines/${enc(machine)}/grants/${enc(grantId)}`, {
		method: 'DELETE'
	});
}

// ---------- MCP Servers ----------

function normalizeMCPServerItem(item: MCPServerItem): MCPServerItem {
	return {
		...item,
		agents: coerceArray(item.agents),
		args: item.args ? coerceArray(item.args) : undefined,
		missing_secrets: item.missing_secrets ? coerceArray(item.missing_secrets) : undefined,
		missing_commands: item.missing_commands ? coerceArray(item.missing_commands) : undefined
	};
}

export async function getMachineMCPs(
	machine: string,
	signal?: AbortSignal
): Promise<MCPListResponse> {
	const hostApi = workspaceHost.transport?.api;
	const res = hostApi?.getMachineMCPs
		? await runHostApi(() => hostApi.getMachineMCPs!(machine, signal))
		: await machineRequest<MCPListResponse>(machine, `/machines/${enc(machine)}/mcps`, { signal });
	return {
		...res,
		agents: coerceArray(res.agents),
		servers: coerceArray(res.servers).map(normalizeMCPServerItem),
		available_secrets: coerceArray(res.available_secrets),
		problems: res.problems ? coerceArray(res.problems) : undefined
	};
}

export async function upsertMachineMCP(
	machine: string,
	body: MCPUpsertRequest
): Promise<MCPMutationResponse> {
	const res = await machineRequest<MCPMutationResponse>(
		machine,
		`/machines/${enc(machine)}/mcps`,
		{
			method: 'POST',
			body: JSON.stringify(body)
		}
	);
	return {
		...res,
		server: res.server ? normalizeMCPServerItem(res.server) : undefined,
		servers: coerceArray(res.servers).map(normalizeMCPServerItem),
		available_secrets: coerceArray(res.available_secrets),
		warnings: res.warnings ? coerceArray(res.warnings) : undefined
	};
}

export async function deleteMachineMCP(
	machine: string,
	name: string
): Promise<MCPMutationResponse> {
	const res = await machineRequest<MCPMutationResponse>(
		machine,
		`/machines/${enc(machine)}/mcps/${enc(name)}`,
		{ method: 'DELETE' }
	);
	return {
		...res,
		servers: coerceArray(res.servers).map(normalizeMCPServerItem),
		available_secrets: coerceArray(res.available_secrets),
		warnings: res.warnings ? coerceArray(res.warnings) : undefined
	};
}

function controlPlaneTriggerProjectId(machine: string): string | undefined {
	if (!workspaceMode.hasAccount) return undefined;
	const pid = workspaceMode.projectIdForSlug(machine);
	if (pid) return pid;
	if (workspaceMode.isHosted) {
		return requireHostedProjectId(machine);
	}
	return undefined;
}

export async function fireTrigger(
	machine: string,
	triggerId: string,
	replayRunId?: string
): Promise<FireTriggerResponse> {
	const projectId = controlPlaneTriggerProjectId(machine);
	if (projectId) {
		const name = resolveHostedTriggerName(machine, triggerId);
		const run = await apiClient.fireTrigger(projectId, name, {
			payloadRun: replayRunId
		});
		const mapped = mapApiTriggerRunToWorkspaceRun(run);
		return { run: mapped, thread_id: mapped.thread_id };
	}
	const body: { replay_run_id?: string } = {};
	if (replayRunId) body.replay_run_id = replayRunId;
	return machineRequest<FireTriggerResponse>(
		machine,
		`/machines/${enc(machine)}/triggers/${enc(triggerId)}/fire`,
		{
			method: 'POST',
			body: JSON.stringify(body)
		}
	);
}

export async function createTrigger(
	machine: string,
	req: CreateTriggerRequest
): Promise<{ trigger: TriggerDef }> {
	const projectId = controlPlaneTriggerProjectId(machine);
	if (projectId) {
		const created = await apiClient.putTrigger(projectId, {
			name: req.name,
			kind: 'schedule',
			spec: req.spec,
			...(req.zone ? { zone: req.zone } : {}),
			agent: req.agent,
			prompt: req.prompt,
			enabled: req.enabled ?? true,
			...(req.headless !== undefined ? { headless: req.headless } : {}),
			...(req.allow_start !== undefined ? { allow_start: req.allow_start } : {}),
			...(req.stop_after !== undefined ? { stop_after: req.stop_after } : {})
		});
		rememberHostedTriggers(machine, [created]);
		return { trigger: mapApiTriggerToWorkspaceTrigger(created) };
	}
	const res = await machineRequest<{ trigger?: TriggerDef } | TriggerDef>(
		machine,
		`/machines/${enc(machine)}/triggers`,
		{
			method: 'POST',
			body: JSON.stringify(req)
		}
	);
	const trigger = 'trigger' in res && res.trigger ? res.trigger : (res as TriggerDef);
	return { trigger };
}

export async function updateTrigger(
	machine: string,
	triggerId: string,
	req: UpdateTriggerRequest
): Promise<{ trigger: TriggerDef }> {
	const projectId = controlPlaneTriggerProjectId(machine);
	if (projectId) {
		const name = resolveHostedTriggerName(machine, triggerId);
		const updated = await apiClient.putTrigger(projectId, {
			name: req.name ?? name,
			...(req.enabled !== undefined ? { enabled: req.enabled } : {}),
			...(req.spec !== undefined ? { spec: req.spec } : {}),
			...(req.zone !== undefined ? { zone: req.zone } : {}),
			...(req.agent !== undefined ? { agent: req.agent } : {}),
			...(req.prompt !== undefined ? { prompt: req.prompt } : {}),
			...(req.headless !== undefined ? { headless: req.headless } : {}),
			...(req.allow_start !== undefined ? { allow_start: req.allow_start } : {}),
			...(req.stop_after !== undefined ? { stop_after: req.stop_after } : {})
		});
		rememberHostedTriggers(machine, [updated]);
		return { trigger: mapApiTriggerToWorkspaceTrigger(updated) };
	}
	const res = await machineRequest<{ trigger?: TriggerDef } | TriggerDef>(
		machine,
		`/machines/${enc(machine)}/triggers/${enc(triggerId)}`,
		{
			method: 'PATCH',
			body: JSON.stringify(req)
		}
	);
	const trigger = 'trigger' in res && res.trigger ? res.trigger : (res as TriggerDef);
	return { trigger };
}

export async function deleteTrigger(machine: string, triggerId: string): Promise<{ ok: boolean }> {
	const projectId = controlPlaneTriggerProjectId(machine);
	if (projectId) {
		const name = resolveHostedTriggerName(machine, triggerId);
		await apiClient.deleteTrigger(projectId, name);
		return { ok: true };
	}
	return machineRequest<{ ok: boolean }>(
		machine,
		`/machines/${enc(machine)}/triggers/${enc(triggerId)}`,
		{ method: 'DELETE' }
	);
}

export function getPreferences(
	machine: string,
	signal?: AbortSignal
): Promise<MachinePreferences> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getPreferences) {
		return runHostApi(() => hostApi.getPreferences!(machine, signal));
	}
	return machineRequest<MachinePreferences>(machine, `/machines/${enc(machine)}/preferences`, {
		signal
	});
}

export function updatePreferences(
	machine: string,
	prefs: Partial<MachinePreferences>
): Promise<MachinePreferences> {
	return machineRequest<MachinePreferences>(machine, `/machines/${enc(machine)}/preferences`, {
		method: 'PATCH',
		body: JSON.stringify(prefs)
	});
}

export async function getWorkspaceState<TState = unknown>(opts?: {
	ifNoneMatch?: string;
	passive?: boolean;
}): Promise<import('$lib/api/types').GetWorkspaceStateResult<TState> | null> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.getWorkspaceState) {
		return runHostApi(() => hostApi.getWorkspaceState!<TState>(opts));
	}
	if (!workspaceMode.isHosted) return null;
	return apiClient.getWorkspaceState<TState>(opts);
}

export async function putWorkspaceState<TState = unknown>(
	baseRevision: number,
	state: TState,
	opts?: { keepalive?: boolean; passive?: boolean }
): Promise<import('$lib/api/types').PutWorkspaceStateResult<TState> | null> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.putWorkspaceState) {
		return runHostApi(() => hostApi.putWorkspaceState!<TState>(baseRevision, state, opts));
	}
	if (!workspaceMode.isHosted) return null;
	return apiClient.putWorkspaceState<TState>(baseRevision, state, opts);
}

/**
 * The saved thread index of each machine (DECISIONS I-2609). Null where
 * nothing syncs: a local workspace with no account.
 */
export async function listWorkspaceThreadIndex(): Promise<
	import('$lib/api/types').ProjectWorkspaceThreads[] | null
> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.listWorkspaceThreadIndex) {
		return runHostApi(() => hostApi.listWorkspaceThreadIndex!());
	}
	if (!workspaceMode.isHosted) return null;
	return apiClient.listWorkspaceThreadIndex();
}

export async function putWorkspaceThreadIndex(
	machine: string,
	threads: import('$lib/api/types').WorkspaceThreadIndexEntry[],
	opts?: { keepalive?: boolean }
): Promise<import('$lib/api/types').ProjectWorkspaceThreads | null> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.putWorkspaceThreadIndex) {
		return runHostApi(() => hostApi.putWorkspaceThreadIndex!(machine, threads));
	}
	if (!workspaceMode.isHosted) return null;
	return apiClient.putWorkspaceThreads(machine, threads, opts);
}

export async function createSnapshot(
	machine: string,
	label?: string
): Promise<{ snapshot: Snapshot }> {
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		const { op_id } = await apiClient.createSnapshot(projectId);
		if (op_id) {
			await waitForOp(projectId, op_id);
		}
		const list = await apiClient.listSnapshots(projectId);
		const latest = list[0];
		return {
			snapshot: latest
				? {
						id: latest.id,
						label: label || latest.reason || 'Snapshot',
						kind: 'manual',
						size_mb: Math.max(1, Math.round((latest.bytes || 0) / (1024 * 1024))),
						created_at: latest.created_at
					}
				: {
						id: `snap-${Date.now()}`,
						label: label || 'Manual snapshot',
						kind: 'manual',
						size_mb: 1,
						created_at: new Date().toISOString()
					}
		};
	}
	const body: { label?: string } = {};
	if (label) body.label = label;
	return localRequest<{ snapshot: Snapshot }>(`/machines/${enc(machine)}/snapshots`, {
		method: 'POST',
		body: JSON.stringify(body)
	});
}

export async function restoreSnapshot(
	machine: string,
	snapshotId: string
): Promise<{ ok: boolean; machine: Machine }> {
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		const { op_id } = await apiClient.restoreSnapshot(projectId, snapshotId);
		if (op_id) {
			await waitForOp(projectId, op_id);
		}
		const updated = await apiClient.getProject(projectId);
		workspaceMode.registerProject(updated);
		return { ok: true, machine: projectToMachine(updated) };
	}
	return localRequest<{ ok: boolean; machine: Machine }>(
		`/machines/${enc(machine)}/snapshots/${enc(snapshotId)}/restore`,
		{ method: 'POST' }
	);
}

export async function deleteSnapshot(machine: string, snapshotId: string): Promise<{ ok: boolean }> {
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		await apiClient.deleteProjectSnapshot(projectId, snapshotId);
		return { ok: true };
	}
	return localRequest<{ ok: boolean }>(
		`/machines/${enc(machine)}/snapshots/${enc(snapshotId)}`,
		{ method: 'DELETE' }
	);
}

// ---------- WebSocket URL Builders ----------

function wsOrigin(): string {
	if (typeof window === 'undefined') return 'ws://127.0.0.1:4173';
	const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
	return `${proto}//${window.location.host}`;
}

export function ptyWsUrl(
	machine: string,
	windowId: string,
	cols: number,
	rows: number
): string {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.ptyWsUrl) {
		return hostApi.ptyWsUrl(machine, windowId, cols, rows);
	}
	const qs = ptyQuery(machine, windowId, cols, rows);
	if (workspaceMode.isHosted) {
		const projectId = workspaceMode.projectIdForSlug(machine);
		return apiClient.workspacePtyStreamUrl(`/v1/workspace/stream/pty?${qs}`, projectId);
	}
	return `${wsOrigin()}/ws/v1/pty?${qs}`;
}

/** Mints a hosted stream ticket before returning the PTY WebSocket URL. */
/** The api's ticket lives for 2 minutes; a cookie holds it. */
const PTY_TICKET_REUSE_MS = 60_000;
const ptyTickets = new Map<string, { ptyPath: string; until: number }>();

/**
 * The address of a terminal's socket. A ticket from the last minute opens the next
 * terminal too, which saves a round trip. fresh asks for a new one: after a socket that
 * did not open, the reason may be the ticket, and a new one says when the machine rests.
 */
export async function preparePtyWsUrl(
	machine: string,
	windowId: string,
	cols: number,
	rows: number,
	fresh = false
): Promise<string> {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.preparePtyWsUrl) {
		return runHostApi(() => hostApi.preparePtyWsUrl!(machine, windowId, cols, rows));
	}
	if (hostApi?.ptyWsUrl) {
		return hostApi.ptyWsUrl(machine, windowId, cols, rows);
	}
	if (workspaceMode.isHosted) {
		const projectId = requireHostedProjectId(machine);
		let ticket = fresh ? undefined : ptyTickets.get(projectId);
		if (!ticket || Date.now() > ticket.until) {
			const until = Date.now() + PTY_TICKET_REUSE_MS;
			try {
				const minted = await apiClient.mintWorkspaceStreamTicket(projectId);
				ticket = { ptyPath: minted.pty_path, until };
				ptyTickets.set(projectId, ticket);
			} catch (err) {
				ptyTickets.delete(projectId);
				if (err instanceof ApiError) {
					const pending =
						typeof err.detail?.pending_base_version === 'string'
							? err.detail.pending_base_version
							: null;
					throw new WorkspaceApiError(err.status, err.message, err.code, pending);
				}
				throw err;
			}
		}
		const qs = ptyQuery(machine, windowId, cols, rows);
		const sep = ticket.ptyPath.includes('?') ? '&' : '?';
		return apiClient.workspacePtyStreamUrl(`${ticket.ptyPath}${sep}${qs}`, projectId);
	}
	return ptyWsUrl(machine, windowId, cols, rows);
}

export function browserWsUrl(machine: string): string {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.browserWsUrl) {
		return hostApi.browserWsUrl(machine);
	}
	if (workspaceMode.isHosted) {
		return getCachedHostedBrowserWsUrl(machine);
	}
	const qs = new URLSearchParams({ machine });
	return `${wsOrigin()}/ws/v1/browser?${qs.toString()}`;
}

// ---------- Resilient SSE Stream ----------

export const WORKSPACE_SSE_TYPES: readonly WorkspaceEvent['type'][] = [
	'fleet.updated',
	'thread.updated',
	'thread.deleted',
	'thread.delta',
	'approval.updated',
	'governance.updated',
	'git.updated',
	'ports.updated',
	'terminals.updated',
	'agents.updated',
	'agent_login.updated',
	'usage.updated',
	'goal.updated',
	'goal.removed',
	'desk.updated',
	'daemon.restarting',
	'resync.required',
	'relay.message',
	'relay.delivery',
	'relay.peers',
	'relay.updated'
];

export interface EventStreamHandlers {
	onEvent: (event: WorkspaceEvent) => void;
	onStatus?: (status: SseStatus) => void;
	onReconnect?: () => void;
	onUnavailable?: (err: WorkspaceApiError) => void;
}

export interface EventStreamHandle {
	close: () => void;
}

/**
 * Opens an EventSource for workspace updates:
 * - Local mode: same-origin `/api/v1/events/stream`.
 * - Hosted mode: mints a fresh cookie ticket via `POST /v1/projects/{id}/workspace/stream-ticket`
 *   before connecting to `${apiOrigin}/v1/workspace/stream/events` with `withCredentials: true`,
 *   and stops cleanly if the machine is not running or lacks Workspace (`workspace_unavailable`).
 */
export function connectEvents(
	handlers: EventStreamHandlers,
	opts?: { machine?: string }
): EventStreamHandle {
	const hostApi = workspaceHost.transport?.api;
	if (hostApi?.connectEvents) {
		return hostApi.connectEvents(
			{
				...handlers,
				onReconnect: () => {
					forgetDaemon(opts?.machine);
					handlers.onReconnect?.();
				}
			},
			opts
		);
	}
	if (typeof window === 'undefined' || typeof EventSource === 'undefined') {
		return { close: () => {} };
	}

	const hosted = workspaceMode.isHosted;
	const targetMachine = opts?.machine;
	if (hosted && !targetMachine) {
		handlers.onStatus?.('offline');
		return { close: () => {} };
	}

	let closed = false;
	let source: EventSource | null = null;
	let retryTimer: ReturnType<typeof setTimeout> | null = null;
	let attempt = 0;
	let hasConnectedOnce = false;
	let consecutiveZeroOpenFailures = 0;

	const clearTimer = () => {
		if (retryTimer !== null) {
			clearTimeout(retryTimer);
			retryTimer = null;
		}
	};

	const closeSource = () => {
		if (source) {
			source.close();
			source = null;
		}
	};

	const stopPermanent = (unavailableErr?: WorkspaceApiError) => {
		closed = true;
		clearTimer();
		closeSource();
		handlers.onStatus?.('offline');
		if (unavailableErr) {
			handlers.onUnavailable?.(unavailableErr);
		}
	};

	const parseAndDispatch = (raw: string, fallbackType?: WorkspaceEvent['type']) => {
		if (!raw) return;
		try {
			const parsed = JSON.parse(raw) as Partial<WorkspaceEvent>;
			const type = parsed.type ?? fallbackType;
			if (!type) return;
			handlers.onEvent({ ...parsed, type } as WorkspaceEvent);
		} catch {
			// Ignore malformed or heartbeat comment frames.
		}
	};

	const scheduleReconnect = () => {
		if (closed) return;
		clearTimer();
		// The first try is quick: most often the daemon was replaced, and the next one is there.
		const quick = attempt === 0 && hasConnectedOnce;
		const baseMs = quick ? 150 : Math.min(15_000, 1000 * Math.pow(2, Math.min(attempt, 4)));
		const jitter = Math.floor(Math.random() * (quick ? 150 : 400));
		attempt += 1;
		handlers.onStatus?.(attempt > 4 ? 'offline' : 'reconnecting');
		retryTimer = setTimeout(() => {
			retryTimer = null;
			void open();
		}, baseMs + jitter);
	};

	const probeHostedAvailability = async (machineSlug: string, zeroOpenCount: number) => {
		let healthOk = false;
		try {
			await hostedGuestRequest<HealthResponse>(machineSlug, '/health');
			healthOk = true;
		} catch (err) {
			if (closed) return;
			if (
				err instanceof WorkspaceApiError &&
				((err.code === 'workspace_unavailable' && err.status === 503) ||
					err.code === 'machine_not_running' ||
					err.code === 'not_found')
			) {
				stopPermanent(err);
				return;
			}
			// Transient network/offline/5xx errors must never kill SSE permanently;
			// keep retrying with bounded backoff so returning online recovers automatically.
		}
		if (closed) return;
		// Even when /health answers 200, transient EventSource/proxy drops must recover
		// via bounded exponential backoff instead of permanently killing live updates (I-2768).
		void healthOk;
		void zeroOpenCount;
		scheduleReconnect();
	};

	const attachSource = (url: string) => {
		if (closed) return;
		const es = new EventSource(url, { withCredentials: true });
		source = es;

		es.onopen = () => {
			if (closed || source !== es) return;
			const wasReconnect = hasConnectedOnce;
			hasConnectedOnce = true;
			consecutiveZeroOpenFailures = 0;
			attempt = 0;
			handlers.onStatus?.('connected');
			if (wasReconnect) {
				forgetDaemon(targetMachine);
				handlers.onReconnect?.();
			}
		};

		es.onmessage = (msg) => {
			if (closed || source !== es) return;
			parseAndDispatch(msg.data);
		};

		for (const eventType of WORKSPACE_SSE_TYPES) {
			es.addEventListener(eventType, (ev) => {
				if (closed || source !== es) return;
				parseAndDispatch((ev as MessageEvent<string>).data, eventType);
			});
		}

		es.onerror = () => {
			if (closed || source !== es) return;
			closeSource();
			if (typeof navigator !== 'undefined' && navigator.onLine === false) {
				handlers.onStatus?.('offline');
				scheduleReconnect();
				return;
			}
			if (hosted && !hasConnectedOnce && targetMachine) {
				consecutiveZeroOpenFailures += 1;
				void probeHostedAvailability(targetMachine, consecutiveZeroOpenFailures);
				return;
			}
			scheduleReconnect();
		};
	};

	const open = async () => {
		if (closed) return;
		closeSource();
		clearTimer();

		if (!hosted) {
			attachSource(`${API_BASE}/events/stream`);
			return;
		}

		const projectId = targetMachine ? workspaceMode.projectIdForSlug(targetMachine) : undefined;
		if (!projectId) {
			handlers.onStatus?.('offline');
			return;
		}

		try {
			const ticket = await apiClient.mintWorkspaceStreamTicket(projectId);
			if (closed) return;
			attachSource(apiClient.workspaceStreamUrl(ticket.events_path, projectId));
		} catch (err) {
			if (closed) return;
			if (err instanceof ApiError) {
				// Do not spin an infinite retry/wake loop if the machine stopped, paused, froze, or lacks Workspace.
				if (
					(err.code === 'workspace_unavailable' && err.status === 503) ||
					err.code === 'machine_not_running' ||
					err.code === 'not_found'
				) {
					const pending =
						typeof err.detail?.pending_base_version === 'string'
							? err.detail.pending_base_version
							: null;
					stopPermanent(new WorkspaceApiError(err.status, err.message, err.code, pending));
					return;
				}
			}
			scheduleReconnect();
		}
	};

	void open();

	return {
		close() {
			closed = true;
			clearTimer();
			closeSource();
		}
	};
}
