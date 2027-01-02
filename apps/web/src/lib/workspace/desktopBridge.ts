import { toast } from 'svelte-sonner';
import type {
	ApiWorkspaceStateEnvelope,
	GetWorkspaceStateResult,
	ProjectWorkspaceThreads,
	PutWorkspaceStateResult,
	SizeClass,
	WorkspaceThreadIndexEntry
} from '$lib/api/types';
import * as apiClient from '$lib/api/client';
import { setTheme, theme } from '$lib/theme.svelte';
import { forgetScroll } from './scrollMemory';
import { ptyQuery } from './ptyQuery';
import { WORKSPACE_SSE_TYPES } from './api';
import {
	mapApiTriggerRunToWorkspaceRun,
	mapApiTriggerToWorkspaceTrigger,
	mapApiWebhookToWorkspaceWebhook,
	rememberHostedTriggers
} from './hosted';
import { workspaceMode } from './mode.svelte';
import {
	appendPreviewPath,
	handleLocalhostMarkdownLink,
	registerWorkspaceHost,
	type HostDesktopUpdateStatus,
	type HostTunnelForward,
	type HostTunnelReverse,
	type WorkspaceDesktopUpdatesExtension,
	type WorkspaceHost,
	type WorkspaceHostCapabilities,
	type WorkspaceHostLifecycleContext,
	type WorkspaceMachineOverviewExtension,
	type WorkspacePaletteAction,
	type WorkspacePaletteContext
} from './host';
import {
	normalizeInspectorMode,
	type AgentKind,
	type AgentOption,
	type AgentRelayResponse,
	type ApprovalDecisionRequest,
	type ApprovalDecisionResponse,
	type BrowserTabsResponse,
	type CreateMachineRequest,
	type FindThreadsRequest,
	type FindThreadsResponse,
	type FleetResponse,
	type HealthResponse,
	type LifecycleAction,
	type Machine,
	type MachineGovernance,
	type MachinePreferences,
	type MCPListResponse,
	type PendingApproval,
	type SlashCommandOption,
	type SseStatus,
	type TerminalWindow,
	type ThreadCheckpointsResponse,
	type ThreadDetail,
	type ThreadDigest,
	type ThreadSearchResponse,
	type ThreadSearchScope,
	type ThreadSummary,
	type WorkspaceEvent
} from './types';
import { workspaceThreadCache } from './threadCache';

// ---------- Preload IPC Bridge Contract (window.__REPOSE_DESKTOP__) ----------

export type DesktopMenuAction =
	| 'new-thread'
	| 'toggle-rail'
	| 'open-palette'
	| 'open-preview'
	| 'open-browser'
	| 'open-machine'
	| 'popout-browser'
	| 'switch-machine-1'
	| 'switch-machine-2'
	| 'switch-machine-3'
	| 'switch-machine-4'
	| 'toggle-theme'
	| 'open-updates';

export interface DesktopFocusTarget {
	machine?: string;
	askId?: string;
	threadId?: string;
	inspector?: string;
}

export interface DesktopInfo {
	version: string;
	platform: string;
	mode: 'cloud' | 'local' | 'demo';
	daemonAddr: string;
	isMac: boolean;
	popout?: { kind: 'browser'; machine: string } | null;
}

export interface DesktopRequestInit {
	method?: string;
	headers?: Record<string, string>;
	body?: string;
	timeoutMs?: number;
	requestId?: string;
}

export interface DesktopRequestResult {
	status: number;
	headers: Record<string, string>;
	bodyText: string;
}

export type DesktopUpdateChannel = 'stable' | 'nightly';

/** The shell's update status is the host contract's shape (docs/interfaces/workspace-host.md). */
export type DesktopUpdateStatus = HostDesktopUpdateStatus;

export interface ReposeDesktopBridge {
	readonly info: DesktopInfo;
	request(path: string, init?: DesktopRequestInit): Promise<DesktopRequestResult>;
	cancelRequest?(requestId: string): void;
	openExternal(url: string): Promise<{ ok: boolean; error?: string }>;
	popOutBrowser(machine: string): Promise<{ ok: boolean }>;
	onMenuAction(cb: (action: DesktopMenuAction) => void): () => void;
	onFocusTarget(cb: (target: DesktopFocusTarget) => void): () => void;
	onBeforeClose?(cb: () => Promise<void> | void): () => void;
	onDaemonRestarted?(cb: (info: { daemonAddr: string; mode: string }) => void): () => void;
	getUpdateStatus?(): Promise<DesktopUpdateStatus>;
	checkForUpdates?(): Promise<DesktopUpdateStatus>;
	applyUpdate?(): Promise<{ ok: boolean; error?: string }>;
	setUpdateChannel?(channel: DesktopUpdateChannel): Promise<DesktopUpdateStatus>;
	switchUpdateVersion?(version: string): Promise<{ ok: boolean; error?: string }>;
	copyDiagnostics?(): Promise<{ ok: boolean }>;
	onUpdateStatus?(cb: (status: DesktopUpdateStatus) => void): () => void;
	reportNeedsYouCount?(count: number): void;
	markWorkspaceReady?(meta?: { machines: number; threads: number }): void;
}

declare global {
	interface Window {
		__REPOSE_DESKTOP__?: ReposeDesktopBridge;
	}
}

// ---------- Desktop Daemon Types (docs/interfaces/desktop-daemon.md) ----------

export interface DesktopUser {
	id: string;
	handle: string;
	email?: string;
	github_login?: string;
	plan?: string;
	billing_status?: string;
}

export interface DesktopHealth {
	ok: boolean;
	version: string;
	mode: 'cloud' | 'local' | 'demo';
	authenticated: boolean;
	auth_source: string;
	api_url?: string;
	user?: DesktopUser | null;
	active_machines: number;
	total_machines: number;
	active_tunnels: number;
	pending_asks: number;
	active_bridges: number;
}

export interface DesktopMachine extends Machine {
	id?: string;
	active_tunnels?: number;
	auto_forward_enabled?: boolean;
	bridge_active?: boolean;
	browser_active?: boolean;
	pending_asks?: number;
}

export interface MachineTunnelState {
	auto_forward_enabled: boolean;
	ssh_connected: boolean;
	master_pid: number;
}

export interface ForwardTunnel {
	id: string;
	machine: string;
	direction: 'guest_to_laptop';
	guest_port: number;
	guest_host: string;
	laptop_port: number;
	remapped: boolean;
	process: string;
	url: string;
	status: 'active' | 'retrying' | 'failed';
	error?: string;
}

export interface ReverseTunnel {
	id: string;
	machine: string;
	direction: 'laptop_to_guest';
	machine_port: number;
	laptop_port: number;
	process: string;
	status: 'active' | 'retrying' | 'failed';
	error?: string;
}

export interface TunnelsResponse {
	machines: Record<string, MachineTunnelState>;
	forwards: ForwardTunnel[];
	reverses: ReverseTunnel[];
}

export interface BridgeNavEntry {
	timestamp: string;
	place: string;
	blocked: boolean;
}

export interface BridgeStatus {
	machine: string;
	active: boolean;
	state: 'inactive' | 'starting' | 'waiting_chrome_approval' | 'active' | 'error';
	browser?: string;
	switch_mode?: boolean;
	allow: string[];
	agent_attached?: boolean;
	started_at?: string | null;
	error?: string;
	recent_navs: BridgeNavEntry[];
}

export interface BrowserStatus {
	machine: string;
	active: boolean;
	transport: string;
	rfb_ws_path: string;
	width: number;
	height: number;
	idle_timeout_s: number;
	active_viewers: number;
}

export interface OpenEditorResponse {
	ok: boolean;
	machine: string;
	editor: string;
	label: string;
	host: string;
	dir: string;
	launched: boolean;
	link?: string;
}

export interface DesktopAskGrant {
	connector_id?: string;
	connector: string;
	kind: string;
	scope: string;
	scope_description?: string;
	duration_s: number;
	repeat?: boolean;
	confirm?: boolean;
}

export interface DesktopAsk {
	id: string;
	machine: string;
	project_id?: string;
	thread_id?: string;
	kind: 'question' | 'connector_grant' | 'secret' | 'tool_exec';
	agent?: string;
	window?: string;
	text: string;
	options?: string[];
	state: 'pending' | 'answered' | 'cancelled' | 'expired';
	secret?: string;
	link?: { url: string; label?: string } | null;
	grant?: DesktopAskGrant | null;
	tool_name?: string;
	tool_pattern?: string;
	command?: string;
	created_at: string;
	expires_at?: string;
}

export interface DesktopStateSnapshot {
	health: DesktopHealth | null;
	tunnels: TunnelsResponse | null;
	bridges: Record<string, BridgeStatus>;
	asks: DesktopAsk[];
}

// ---------- Detection Helpers ----------

export function getDesktopBridge(): ReposeDesktopBridge | undefined {
	if (typeof window === 'undefined') return undefined;
	return window.__REPOSE_DESKTOP__;
}

export function isDesktop(): boolean {
	return Boolean(getDesktopBridge());
}

export function isDesktopCloud(): boolean {
	return getDesktopBridge()?.info.mode === 'cloud';
}

export function isDesktopWorkspaceStateSyncEnabled(): boolean {
	const bridge = getDesktopBridge();
	return Boolean(bridge && bridge.info.mode !== 'local');
}

export function isMacDesktop(): boolean {
	return Boolean(getDesktopBridge()?.info.isMac);
}

export function desktopPopoutTarget(): { kind: 'browser'; machine: string } | null {
	const bridge = getDesktopBridge();
	if (!bridge) return null;
	if (bridge.info.popout) return bridge.info.popout;
	if (typeof window !== 'undefined') {
		const params = new URLSearchParams(window.location.search);
		if (params.get('popout') === 'browser') {
			const machine = params.get('machine') || '';
			if (machine) return { kind: 'browser', machine };
		}
	}
	return null;
}

export function desktopDaemonOrigin(): string {
	const addr = getDesktopBridge()?.info.daemonAddr ?? '127.0.0.1:0';
	return `http://${addr}`;
}

export function desktopDaemonWsOrigin(): string {
	const addr = getDesktopBridge()?.info.daemonAddr ?? '127.0.0.1:0';
	return `ws://${addr}`;
}

// ---------- Reactive Snapshot Store (Framework-Agnostic Subscriber) ----------

let stateSnapshot: DesktopStateSnapshot = {
	health: null,
	tunnels: null,
	bridges: {},
	asks: []
};

const listeners = new Set<(snap: DesktopStateSnapshot) => void>();
const knownDesktopAskIds = new Set<string>();
let cachedMachines: DesktopMachine[] = [];
let activeMachineHint = '';
let desktopRequestSeq = 1;
let workspaceReadyReported = false;

function notifyWorkspaceReadyOnce(machines: number, threads: number): void {
	if (workspaceReadyReported) return;
	const bridge = getDesktopBridge();
	if (!bridge?.markWorkspaceReady) return;
	workspaceReadyReported = true;
	const report = () => {
		bridge.markWorkspaceReady?.({ machines, threads });
	};
	if (typeof requestAnimationFrame === 'function') {
		requestAnimationFrame(report);
	} else {
		queueMicrotask(report);
	}
}

function emitDesktopState(patch: Partial<DesktopStateSnapshot>): void {
	stateSnapshot = { ...stateSnapshot, ...patch };
	for (const fn of listeners) {
		try {
			fn(stateSnapshot);
		} catch {
			// Isolate listener errors.
		}
	}
}

export function getDesktopSnapshot(): DesktopStateSnapshot {
	return stateSnapshot;
}

export function subscribeDesktopState(
	listener: (snap: DesktopStateSnapshot) => void
): () => void {
	listeners.add(listener);
	listener(stateSnapshot);
	return () => {
		listeners.delete(listener);
	};
}

export function resetDesktopStateForTest(): void {
	unbindUpdateStatus?.();
	unbindUpdateStatus = null;
	activeCloseBrowserInspector = null;
	updateStatus = null;
	updatesDialogOpen = false;
	stateSnapshot = { health: null, tunnels: null, bridges: {}, asks: [] };
	knownDesktopAskIds.clear();
	cachedMachines = [];
	activeMachineHint = '';
	workspaceReadyReported = false;
	listeners.clear();
}

// ---------- App Updates & Versions (WorkspaceDesktopUpdatesExtension) ----------

const RELEASES_URL = 'https://github.com/Heracraft/repose-desktop/releases';

let updateStatus: DesktopUpdateStatus | null = null;
let updatesDialogOpen = false;
let unbindUpdateStatus: (() => void) | null = null;

function setUpdateStatus(next: DesktopUpdateStatus | null | undefined): void {
	if (!next) return;
	updateStatus = next;
	emitDesktopState({});
}

function setUpdatesDialogOpen(open: boolean): void {
	if (updatesDialogOpen === open) return;
	updatesDialogOpen = open;
	emitDesktopState({});
}

/** Follows the shell's update status from the first read on; safe to call again. */
function bindUpdateStatus(): void {
	const bridge = getDesktopBridge();
	if (unbindUpdateStatus || !bridge?.getUpdateStatus) return;
	unbindUpdateStatus = bridge.onUpdateStatus?.((status) => setUpdateStatus(status)) ?? (() => {});
	void bridge
		.getUpdateStatus()
		.then((status) => {
			// A push that arrived first is newer than this read.
			if (!updateStatus) setUpdateStatus(status);
		})
		.catch(() => {});
}

async function checkDesktopUpdates(): Promise<void> {
	const bridge = getDesktopBridge();
	if (!bridge?.checkForUpdates) return;
	try {
		setUpdateStatus(await bridge.checkForUpdates());
	} catch {
		toast.error('Could not check for updates');
	}
}

async function applyDesktopUpdate(): Promise<void> {
	const res = await getDesktopBridge()
		?.applyUpdate?.()
		.catch(() => ({ ok: false }));
	if (!res?.ok) toast.error('Could not restart into the update');
}

async function setDesktopUpdateChannel(channel: DesktopUpdateChannel): Promise<void> {
	const bridge = getDesktopBridge();
	if (!bridge?.setUpdateChannel) return;
	try {
		setUpdateStatus(await bridge.setUpdateChannel(channel));
	} catch {
		toast.error('Could not change the channel');
		return;
	}
	// The choice means something only once that channel has answered.
	await checkDesktopUpdates();
}

async function switchDesktopVersion(version: string): Promise<void> {
	const res = await getDesktopBridge()
		?.switchUpdateVersion?.(version)
		.catch(() => ({ ok: false }));
	if (!res?.ok) toast.error(`Could not restart on ${version}`);
}

async function copyDesktopDiagnostics(): Promise<boolean> {
	const res = await getDesktopBridge()
		?.copyDiagnostics?.()
		.catch(() => ({ ok: false }));
	return Boolean(res?.ok);
}

const desktopUpdatesExtension: WorkspaceDesktopUpdatesExtension = {
	get status() {
		return updateStatus;
	},
	get dialogOpen() {
		return updatesDialogOpen;
	},
	openDialog: () => setUpdatesDialogOpen(true),
	closeDialog: () => setUpdatesDialogOpen(false),
	check: checkDesktopUpdates,
	apply: applyDesktopUpdate,
	setChannel: setDesktopUpdateChannel,
	switchVersion: switchDesktopVersion,
	copyDiagnostics: copyDesktopDiagnostics,
	openReleaseNotes: () => {
		void desktopOpenExternal(updateStatus?.releaseUrl || RELEASES_URL);
	}
};

/** `null` on a shell from before update status existed, and in a popped-out browser window. */
function getDesktopUpdatesExtension(): WorkspaceDesktopUpdatesExtension | null {
	if (!getDesktopBridge()?.getUpdateStatus || desktopPopoutTarget()) return null;
	bindUpdateStatus();
	return desktopUpdatesExtension;
}

function buildDesktopUpdatePaletteActions(): WorkspacePaletteAction[] {
	const updates = getDesktopUpdatesExtension();
	if (!updates) return [];
	const status = updates.status;
	const actions: WorkspacePaletteAction[] = [];
	if (status?.phase === 'ready') {
		actions.push({
			id: 'desk:update-apply',
			group: 'Actions',
			title: 'Restart to update',
			subtitle: status.latestVersion,
			keywords: 'update upgrade restart relaunch install new version',
			icon: 'refresh',
			run: () => updates.apply()
		});
	}
	actions.push(
		{
			id: 'desk:updates',
			group: 'Actions',
			title: 'Desktop updates & version',
			subtitle: status ? `Repose ${status.currentVersion}` : undefined,
			keywords: 'update upgrade version about channel stable nightly rollback roll back diagnostics',
			icon: 'info',
			searchOnly: true,
			run: () => updates.openDialog()
		},
		{
			id: 'desk:update-check',
			group: 'Actions',
			title: 'Check for updates',
			keywords: 'update upgrade new version desktop app',
			icon: 'refresh',
			searchOnly: true,
			run: () => {
				updates.openDialog();
				return updates.check();
			}
		}
	);
	return actions;
}

// ---------- URL & Link Helpers ----------

export function isLocalhostUrl(raw: string): boolean {
	try {
		const u = new URL(raw);
		if (u.protocol !== 'http:' && u.protocol !== 'https:') return false;
		const host = u.hostname.toLowerCase();
		return host === 'localhost' || host === '127.0.0.1' || host === '[::1]' || host === '::1';
	} catch {
		return false;
	}
}

export function resolveLocalUrlForPort(machine: string, guestPort: number): string {
	const fwds = stateSnapshot.tunnels?.forwards ?? [];
	const match = fwds.find((f) => f.machine === machine && f.guest_port === guestPort);
	if (match?.url) return match.url;
	if (match?.laptop_port) return `http://localhost:${match.laptop_port}`;
	return `http://localhost:${guestPort}`;
}

export async function desktopOpenExternal(url: string): Promise<boolean> {
	const bridge = getDesktopBridge();
	if (!bridge) return false;
	const res = await bridge.openExternal(url);
	return Boolean(res?.ok);
}

export async function desktopOpenPortInBrowser(machine: string, guestPort: number): Promise<boolean> {
	const url = resolveLocalUrlForPort(machine, guestPort);
	return desktopOpenExternal(url);
}

let activeCloseBrowserInspector: ((machine: string) => void) | null = null;

export async function desktopPopOutBrowser(machine: string): Promise<boolean> {
	const bridge = getDesktopBridge();
	if (!bridge || !machine) return false;
	const res = await bridge.popOutBrowser(machine);
	const ok = Boolean(res?.ok);
	if (ok) {
		activeCloseBrowserInspector?.(machine);
	}
	return ok;
}

// ---------- Authenticated Daemon Request Layer ----------

export class DesktopRequestError extends Error {
	readonly status: number;
	readonly code?: string;
	readonly detail?: Record<string, unknown>;

	constructor(status: number, message: string, code?: string, detail?: Record<string, unknown>) {
		super(message);
		this.name = 'DesktopRequestError';
		this.status = status;
		this.code = code;
		this.detail = detail;
	}
}

function parseDesktopError(status: number, bodyText: string): DesktopRequestError {
	let message = `Request failed (${status})`;
	let code: string | undefined;
	let detail: Record<string, unknown> | undefined;
	if (bodyText) {
		try {
			const parsed = JSON.parse(bodyText) as Record<string, unknown>;
			if (parsed.error && typeof parsed.error === 'object') {
				const errObj = parsed.error as Record<string, unknown>;
				if (typeof errObj.message === 'string' && errObj.message) message = errObj.message;
				if (typeof errObj.code === 'string' && errObj.code) code = errObj.code;
				if (errObj.detail && typeof errObj.detail === 'object') {
					detail = errObj.detail as Record<string, unknown>;
				}
			} else if (typeof parsed.error === 'string' && parsed.error) {
				// The workspace daemon's flat shape: {"error": "...", "code": "..."}.
				message = parsed.error;
				if (typeof parsed.code === 'string' && parsed.code) code = parsed.code;
			} else if (typeof parsed.message === 'string' && parsed.message) {
				message = parsed.message;
			}
		} catch {
			if (bodyText.trim()) message = bodyText.trim();
		}
	}
	return new DesktopRequestError(status, message, code, detail);
}

export type DesktopFetchInit = RequestInit & {
	timeoutMs?: number;
};

const DESKTOP_MUTATION_TIMEOUT_MS = 45_000;
const DESKTOP_UPLOAD_TIMEOUT_MS = 60_000;
const DESKTOP_ASIDE_TIMEOUT_MS = 65_000;
const DESKTOP_LIFECYCLE_TIMEOUT_MS = 90_000;
/** Over the daemon's own limit (sizeChangeTimeout), so its answer arrives and not a timeout. */
const DESKTOP_SIZE_TIMEOUT_MS = 11 * 60_000;
const DESKTOP_ATTACHMENT_FETCH_TIMEOUT_MS = 15_000;

function createAbortError(): DOMException {
	return new DOMException('The operation was aborted.', 'AbortError');
}

export async function desktopFetchJson<T>(
	path: string,
	init?: DesktopFetchInit
): Promise<T> {
	const bridge = getDesktopBridge();
	if (!bridge) {
		throw new DesktopRequestError(500, 'Desktop bridge unavailable', 'internal');
	}

	// Multipart/FormData or AbortSignal with non-string body uses Chromium fetch
	// (main process webRequest attaches Authorization: Bearer automatically).
	if (init?.body instanceof FormData) {
		const callerSignal = init.signal;
		if (callerSignal?.aborted) {
			throw createAbortError();
		}
		const effectiveTimeoutMs =
			typeof init.timeoutMs === 'number' && init.timeoutMs > 0
				? init.timeoutMs
				: DESKTOP_UPLOAD_TIMEOUT_MS;
		const ac = new AbortController();
		let abortedByCaller = false;
		let timedOut = false;
		const onCallerAbort = () => {
			abortedByCaller = true;
			ac.abort();
		};
		callerSignal?.addEventListener('abort', onCallerAbort, { once: true });
		const timer = setTimeout(() => {
			timedOut = true;
			ac.abort();
		}, effectiveTimeoutMs);
		try {
			const res = await fetch(`${desktopDaemonOrigin()}${path}`, {
				method: init.method ?? 'POST',
				body: init.body,
				signal: ac.signal
			});
			const text = await res.text();
			if (!res.ok) throw parseDesktopError(res.status, text);
			if (res.status === 204 || !text) return undefined as T;
			return JSON.parse(text) as T;
		} catch (err) {
			if (timedOut) {
				throw new DesktopRequestError(504, 'Upload timed out', 'timeout');
			}
			if (abortedByCaller) {
				throw err instanceof DOMException && err.name === 'AbortError' ? err : createAbortError();
			}
			throw err;
		} finally {
			clearTimeout(timer);
			callerSignal?.removeEventListener('abort', onCallerAbort);
		}
	}

	if (init?.signal?.aborted) {
		throw createAbortError();
	}

	const headers: Record<string, string> = { Accept: 'application/json' };
	if (init?.headers) {
		const h = new Headers(init.headers);
		h.forEach((v, k) => {
			headers[k] = v;
		});
	}
	const body = typeof init?.body === 'string' ? init.body : undefined;
	if (body !== undefined && !headers['Content-Type'] && !headers['content-type']) {
		headers['Content-Type'] = 'application/json';
	}

	const timeoutMs = init?.timeoutMs;
	const signal = init?.signal;
	const hasBounds = (typeof timeoutMs === 'number' && timeoutMs > 0) || Boolean(signal);
	const requestId = hasBounds ? `dr-${desktopRequestSeq++}` : undefined;

	const reqPromise = bridge.request(path, {
		method: init?.method ?? 'GET',
		headers,
		body,
		...(typeof timeoutMs === 'number' && timeoutMs > 0 ? { timeoutMs } : {}),
		...(requestId ? { requestId } : {})
	});

	let result: DesktopRequestResult;
	if (hasBounds) {
		result = await new Promise<DesktopRequestResult>((resolve, reject) => {
			let settled = false;
			let timer: ReturnType<typeof setTimeout> | undefined;
			const onAbort = () => {
				if (settled) return;
				settled = true;
				if (timer !== undefined) clearTimeout(timer);
				if (requestId) bridge.cancelRequest?.(requestId);
				reject(new DOMException('The operation was aborted.', 'AbortError'));
			};
			if (signal) {
				signal.addEventListener('abort', onAbort, { once: true });
			}
			if (typeof timeoutMs === 'number' && timeoutMs > 0) {
				timer = setTimeout(() => {
					if (settled) return;
					settled = true;
					signal?.removeEventListener('abort', onAbort);
					if (requestId) bridge.cancelRequest?.(requestId);
					reject(new DesktopRequestError(504, 'Request timed out', 'timeout'));
				}, timeoutMs);
			}
			reqPromise.then(
				(res) => {
					if (settled) return;
					settled = true;
					if (timer !== undefined) clearTimeout(timer);
					signal?.removeEventListener('abort', onAbort);
					resolve(res);
				},
				(err: unknown) => {
					if (settled) return;
					settled = true;
					if (timer !== undefined) clearTimeout(timer);
					signal?.removeEventListener('abort', onAbort);
					reject(err);
				}
			);
		});
	} else {
		result = await reqPromise;
	}

	if (result.status < 200 || result.status >= 300) {
		throw parseDesktopError(result.status, result.bodyText);
	}
	if (result.status === 204 || !result.bodyText.trim()) {
		return undefined as T;
	}
	return JSON.parse(result.bodyText) as T;
}

// ---------- Normalizers (align demo/local/cloud daemon shapes to Workspace types) ----------

const AGENT_LABELS: Record<string, string> = {
	claude: 'Claude Code',
	codex: 'Codex',
	gemini: 'Gemini CLI',
	opencode: 'OpenCode',
	agy: 'Antigravity',
	pi: 'pi'
};

export function desktopAskToPendingApproval(ask: DesktopAsk): PendingApproval {
	const options =
		ask.kind === 'question' && Array.isArray(ask.options) && ask.options.length > 0
			? ask.options.filter((o) => typeof o === 'string' && o.length > 0)
			: undefined;
	const status: PendingApproval['status'] =
		ask.state === 'pending' ? 'pending' : ask.state === 'answered' ? 'granted' : 'denied';
	return {
		id: ask.id,
		machine: ask.machine,
		thread_id: ask.thread_id ?? '',
		kind: ask.kind,
		connector: ask.grant?.connector ?? (ask.secret || undefined),
		provider_kind: ask.grant?.kind,
		scope: ask.grant?.scope,
		scope_description: ask.grant?.scope_description,
		duration_s: ask.grant?.duration_s,
		...(ask.grant ? { fixed_duration: true } : {}),
		confirm_web_only: ask.grant?.confirm,
		...(ask.tool_name ? { tool_name: ask.tool_name } : {}),
		...(ask.tool_pattern ? { tool_pattern: ask.tool_pattern } : {}),
		...(ask.command ? { command: ask.command } : {}),
		...(options ? { options } : {}),
		...(ask.agent ? { agent: ask.agent } : {}),
		...(ask.window ? { window: ask.window } : {}),
		...(ask.link ? { link: ask.link } : {}),
		reason: ask.text,
		status,
		created_at: ask.created_at
	};
}

function normalizeAnyApproval(raw: unknown, fallbackMachine: string): PendingApproval | null {
	if (!raw || typeof raw !== 'object') return null;
	const rec = raw as Record<string, unknown>;
	if (typeof rec.id !== 'string' || !rec.id) return null;
	// Already PendingApproval shape?
	if (
		typeof rec.status === 'string' &&
		(typeof rec.reason === 'string' || rec.kind === 'questionnaire' || Array.isArray(rec.questions))
	) {
		return rec as unknown as PendingApproval;
	}
	// DesktopAsk shape from demo/cloud daemon
	return desktopAskToPendingApproval({
		...(rec as unknown as DesktopAsk),
		machine: typeof rec.machine === 'string' && rec.machine ? rec.machine : fallbackMachine,
		text: typeof rec.text === 'string' ? rec.text : typeof rec.reason === 'string' ? rec.reason : '',
		state: (typeof rec.state === 'string' ? rec.state : 'pending') as DesktopAsk['state'],
		created_at: typeof rec.created_at === 'string' ? rec.created_at : new Date().toISOString()
	});
}

function normalizeDesktopAgent(raw: Record<string, unknown>): AgentOption {
	const kind = (typeof raw.kind === 'string' ? raw.kind : 'claude') as AgentKind;
	const defaultModel = typeof raw.default_model === 'string' ? raw.default_model : '';
	const rawModels = Array.isArray(raw.models) ? raw.models : [];
	const models =
		rawModels.length > 0
			? rawModels
			: defaultModel
				? [{ id: defaultModel, label: defaultModel }]
				: [];
	return {
		kind,
		label: typeof raw.label === 'string' && raw.label ? raw.label : (AGENT_LABELS[kind] ?? kind),
		installed:
			typeof raw.installed === 'boolean'
				? raw.installed
				: typeof raw.available === 'boolean'
					? raw.available
					: true,
		default_model: defaultModel,
		models: models as AgentOption['models']
	};
}

function enc(seg: string): string {
	return encodeURIComponent(seg);
}

// ---------- High-Level Desktop Daemon APIs ----------

export async function desktopGetHealth(signal?: AbortSignal): Promise<HealthResponse> {
	const health = await desktopFetchJson<DesktopHealth>('/desktop/v1/health', { signal });
	emitDesktopState({ health });
	if (health.authenticated === false) {
		notifyWorkspaceReadyOnce(0, 0);
	}
	return {
		ok: health.ok,
		mode: 'local',
		local_machine: cachedMachines.find((m) => m.state === 'running' && !m.resting)?.slug ?? '',
		preview_origin: ''
	};
}

export async function desktopLogin(opts?: {
	signal?: AbortSignal;
}): Promise<{ status: string; auth_url?: string }> {
	const res = await desktopFetchJson<{ status: string; auth_url?: string }>(
		'/desktop/v1/auth/login',
		{
			method: 'POST',
			body: JSON.stringify({ method: 'pkce', open_browser: true }),
			signal: opts?.signal,
			timeoutMs: 180_000
		}
	);
	await desktopGetHealth().catch(() => {});
	return res;
}

export async function desktopLogout(): Promise<void> {
	forgetScroll();
	await workspaceThreadCache.clearForSignOut().catch(() => {});
	await desktopFetchJson('/desktop/v1/auth/logout', { method: 'POST' });
	await desktopGetHealth().catch(() => {});
}

function getHeaderCaseInsensitive(
	headers: Record<string, string> | undefined,
	name: string
): string | undefined {
	if (!headers) return undefined;
	if (name in headers) return headers[name];
	const target = name.toLowerCase();
	for (const [k, v] of Object.entries(headers)) {
		if (k.toLowerCase() === target) return v;
	}
	return undefined;
}

export async function desktopGetWorkspaceState<TState = unknown>(opts?: {
	ifNoneMatch?: string;
	passive?: boolean;
}): Promise<GetWorkspaceStateResult<TState> | null> {
	const bridge = getDesktopBridge();
	if (!bridge) return null;

	const headers: Record<string, string> = { Accept: 'application/json' };
	if (opts?.ifNoneMatch) {
		headers['If-None-Match'] = opts.ifNoneMatch;
	}
	const result = await bridge.request('/desktop/v1/workspace-state', {
		method: 'GET',
		headers
	});
	if (result.status === 501) {
		return null;
	}
	const etag = getHeaderCaseInsensitive(result.headers, 'etag');
	if (result.status === 304) {
		return { status: 'not_modified', etag };
	}
	if (result.status < 200 || result.status >= 300) {
		throw parseDesktopError(result.status, result.bodyText);
	}
	const envelope = JSON.parse(result.bodyText) as ApiWorkspaceStateEnvelope<TState>;
	return { status: 'ok', envelope, etag };
}

/** The thread index of each machine (I-2609); null in local mode (501). */
export async function desktopListWorkspaceThreadIndex(): Promise<ProjectWorkspaceThreads[] | null> {
	const bridge = getDesktopBridge();
	if (!bridge) return null;
	const result = await bridge.request('/desktop/v1/workspace-threads', {
		method: 'GET',
		headers: { Accept: 'application/json' }
	});
	if (result.status === 501) return null;
	if (result.status < 200 || result.status >= 300) {
		throw parseDesktopError(result.status, result.bodyText);
	}
	const body = JSON.parse(result.bodyText) as { projects?: ProjectWorkspaceThreads[] };
	return Array.isArray(body.projects) ? body.projects : [];
}

export async function desktopPutWorkspaceThreadIndex(
	machine: string,
	threads: WorkspaceThreadIndexEntry[]
): Promise<ProjectWorkspaceThreads | null> {
	const bridge = getDesktopBridge();
	if (!bridge) return null;
	const result = await bridge.request(
		`/desktop/v1/machines/${encodeURIComponent(machine)}/workspace-threads`,
		{
			method: 'PUT',
			headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
			body: JSON.stringify({ threads })
		}
	);
	if (result.status === 501) return null;
	if (result.status < 200 || result.status >= 300) {
		throw parseDesktopError(result.status, result.bodyText);
	}
	return JSON.parse(result.bodyText) as ProjectWorkspaceThreads;
}

/**
 * Unified Desktop search across awake machines and repose-desktopd's local
 * bbolt archive (DECISIONS I-2766). Returns null on older daemons (404/501).
 */
export async function desktopSearchAllThreads(
	params: {
		q: string;
		scope?: ThreadSearchScope;
		caseSensitive?: boolean;
		wholeWord?: boolean;
		regex?: boolean;
		limit?: number;
		snippets?: boolean;
	},
	signal?: AbortSignal
): Promise<ThreadSearchResponse | null> {
	const bridge = getDesktopBridge();
	if (!bridge) return null;
	const qs = new URLSearchParams();
	qs.set('q', params.q);
	if (params.scope && params.scope !== 'all') qs.set('scope', params.scope);
	if (params.caseSensitive) qs.set('case', '1');
	if (params.wholeWord) qs.set('word', '1');
	if (params.regex) qs.set('regex', '1');
	if (params.limit && params.limit > 0) qs.set('limit', String(params.limit));
	if (params.snippets === false) qs.set('snippets', '0');
	const result = await bridge.request(`/desktop/v1/search/threads?${qs.toString()}`, {
		method: 'GET',
		headers: { Accept: 'application/json' },
		timeoutMs: 12_000
	});
	if (signal?.aborted) {
		throw new DOMException('Aborted', 'AbortError');
	}
	if (result.status === 404 || result.status === 501) return null;
	if (result.status < 200 || result.status >= 300) {
		throw parseDesktopError(result.status, result.bodyText);
	}
	return JSON.parse(result.bodyText) as ThreadSearchResponse;
}

/** The answer, or null from a daemon that has no such route. */
async function desktopFetchOrNull<T>(path: string, init: DesktopFetchInit): Promise<T | null> {
	try {
		return await desktopFetchJson<T>(path, init);
	} catch (err) {
		if (err instanceof DesktopRequestError && (err.status === 404 || err.status === 501)) return null;
		throw err;
	}
}

/** Digests of awake machines and of the local archive (DECISIONS I-2807). Returns null on older daemons. */
export function desktopFetchThreadDigests(
	machine?: string,
	signal?: AbortSignal
): Promise<{ digests: ThreadDigest[] } | null> {
	const query = machine ? `?machine=${encodeURIComponent(machine)}` : '';
	return desktopFetchOrNull(`/desktop/v1/search/digests${query}`, { signal, timeoutMs: 10_000 });
}

/** Find by description through repose-desktopd (DECISIONS I-2807). Returns null on older daemons. */
export function desktopFindThreadsByDescription(
	req: FindThreadsRequest,
	opts?: { machine?: string; signal?: AbortSignal; timeoutMs?: number }
): Promise<FindThreadsResponse | null> {
	const query = opts?.machine ? `?machine=${encodeURIComponent(opts.machine)}` : '';
	return desktopFetchOrNull(`/desktop/v1/search/find${query}`, {
		method: 'POST',
		body: JSON.stringify(req),
		signal: opts?.signal,
		timeoutMs: opts?.timeoutMs ?? 15_000
	});
}

/** Reads an archived ThreadDetail from repose-desktopd for read-only viewing of stopped/resting threads. */
export async function desktopGetArchivedThread(
	machine: string,
	threadId: string,
	signal?: AbortSignal
): Promise<{ thread: ThreadDetail } | null> {
	const bridge = getDesktopBridge();
	if (!bridge || !machine || !threadId) return null;
	const result = await bridge.request(
		`/desktop/v1/archive/machines/${encodeURIComponent(machine)}/threads/${encodeURIComponent(threadId)}`,
		{
			method: 'GET',
			headers: { Accept: 'application/json' },
			timeoutMs: 5_000
		}
	);
	if (signal?.aborted) {
		throw new DOMException('Aborted', 'AbortError');
	}
	if (result.status === 404 || result.status === 501) return null;
	if (result.status < 200 || result.status >= 300) return null;
	const parsed = JSON.parse(result.bodyText) as { thread?: ThreadDetail };
	if (!parsed?.thread?.id) return null;
	return { thread: parsed.thread };
}

/** Reads archived thread_id -> updated_at_ms map from repose-desktopd so backfill skips already-archived threads. */
export async function desktopGetArchiveIndex(
	machine: string,
	signal?: AbortSignal
): Promise<Record<string, number> | null> {
	const bridge = getDesktopBridge();
	if (!bridge || !machine) return null;
	const result = await bridge.request(
		`/desktop/v1/archive/machines/${encodeURIComponent(machine)}/index`,
		{
			method: 'GET',
			headers: { Accept: 'application/json' },
			timeoutMs: 5_000
		}
	);
	if (signal?.aborted) return null;
	if (result.status < 200 || result.status >= 300) return null;
	const parsed = JSON.parse(result.bodyText) as { threads?: Record<string, number> };
	return parsed?.threads ?? {};
}

export async function desktopPutWorkspaceState<TState = unknown>(
	baseRevision: number,
	state: TState
): Promise<PutWorkspaceStateResult<TState> | null> {
	const bridge = getDesktopBridge();
	if (!bridge) return null;

	const result = await bridge.request('/desktop/v1/workspace-state', {
		method: 'PUT',
		headers: {
			Accept: 'application/json',
			'Content-Type': 'application/json'
		},
		body: JSON.stringify({ base_revision: baseRevision, state })
	});
	if (result.status === 501) {
		return null;
	}
	const etag = getHeaderCaseInsensitive(result.headers, 'etag');
	if (result.status === 409) {
		const err = parseDesktopError(result.status, result.bodyText);
		if (err.code === 'conflict' && err.detail && typeof err.detail.revision === 'number') {
			return {
				status: 'conflict',
				envelope: {
					user_id: typeof err.detail.user_id === 'string' ? err.detail.user_id : '',
					revision: err.detail.revision,
					updated_at:
						typeof err.detail.updated_at === 'string' ? err.detail.updated_at : null,
					state: (err.detail.state ?? null) as TState | null
				}
			};
		}
		throw err;
	}
	if (result.status < 200 || result.status >= 300) {
		throw parseDesktopError(result.status, result.bodyText);
	}
	const envelope = JSON.parse(result.bodyText) as ApiWorkspaceStateEnvelope<TState>;
	return { status: 'ok', envelope, etag };
}

export async function desktopGetFleet(signal?: AbortSignal): Promise<FleetResponse> {
	const [fleet, asksRes] = await Promise.all([
		desktopFetchJson<{
			machines: DesktopMachine[];
			needs_you_count: number;
			active_count: number;
			pending_asks?: number;
		}>('/desktop/v1/fleet', { signal }),
		desktopFetchJson<{ asks: DesktopAsk[] }>('/desktop/v1/asks?state=pending', { signal }).catch(
			() => ({ asks: [] as DesktopAsk[] })
		)
	]);

	const machines = Array.isArray(fleet.machines) ? fleet.machines : [];
	cachedMachines = machines;
	if (isDesktopCloud()) {
		workspaceMode.registerSlugProjectIds(
			machines.map((m) => ({ slug: m.slug, projectId: m.id }))
		);
	}
	const asks = Array.isArray(asksRes.asks) ? asksRes.asks : [];
	knownDesktopAskIds.clear();
	for (const a of asks) {
		knownDesktopAskIds.add(a.id);
	}
	emitDesktopState({ asks });

	const pendingApprovals = asks
		.filter((a) => a.state === 'pending')
		.map(desktopAskToPendingApproval);

	getDesktopBridge()?.reportNeedsYouCount?.(fleet.needs_you_count ?? pendingApprovals.length);

	return {
		machines,
		needs_you_count: fleet.needs_you_count ?? pendingApprovals.length,
		active_count: fleet.active_count ?? 0,
		pending_approvals: pendingApprovals
	};
}

function upsertCachedMachine(machine: Machine | DesktopMachine | undefined): void {
	if (!machine || !machine.slug) return;
	const idx = cachedMachines.findIndex((m) => m.slug === machine.slug);
	if (idx >= 0) {
		const next = [...cachedMachines];
		next[idx] = {
			...cachedMachines[idx],
			...machine,
			resting: machine.resting
		};
		cachedMachines = next;
	} else {
		cachedMachines = [...cachedMachines, machine];
	}
}

/**
 * Sends one request of the dashboard client to the control plane through the
 * daemon, which holds the login (docs/interfaces/desktop-daemon.md, "Control
 * relay"). The daemon relays a fixed list of routes and answers 404 for the
 * rest; the api's status and body come back as the api wrote them.
 */
export async function desktopControlPlaneRequest(
	path: string,
	init: { method: string; body?: string }
): Promise<Response> {
	const bridge = getDesktopBridge();
	if (!bridge) throw new DesktopRequestError(500, 'Desktop bridge unavailable', 'internal');
	const headers: Record<string, string> = { Accept: 'application/json' };
	if (init.body !== undefined) headers['Content-Type'] = 'application/json';
	const timeoutMs = path.startsWith('/voice/') ? 95_000 : DESKTOP_MUTATION_TIMEOUT_MS;
	const res = await bridge.request(`/desktop/v1/control${path}`, {
		method: init.method,
		headers,
		body: init.body,
		timeoutMs
	});
	const empty = res.status === 204 || res.status === 304 || !res.bodyText;
	return new Response(empty ? null : res.bodyText, {
		status: res.status,
		headers: res.headers
	});
}

export async function desktopCreateMachine(body: CreateMachineRequest): Promise<{ machine: Machine }> {
	const res = await desktopFetchJson<{ machine: Machine }>('/desktop/v1/machines', {
		method: 'POST',
		body: JSON.stringify(body),
		timeoutMs: DESKTOP_LIFECYCLE_TIMEOUT_MS
	});
	upsertCachedMachine(res.machine);
	return { machine: res.machine };
}

export async function desktopRunLifecycle(
	machine: string,
	action: LifecycleAction,
	keepAwake?: boolean
): Promise<{ machine: Machine }> {
	if (action === 'keep_awake') {
		const res = await desktopWorkspaceRequest<{ machine: Machine }>(
			machine,
			`/machines/${enc(machine)}/lifecycle`,
			{
				method: 'POST',
				body: JSON.stringify({ action, keep_awake: keepAwake }),
				timeoutMs: DESKTOP_MUTATION_TIMEOUT_MS
			}
		);
		upsertCachedMachine(res.machine);
		return res;
	}
	const res = await desktopFetchJson<{ machine: Machine }>(
		`/desktop/v1/machines/${enc(machine)}/${enc(action)}`,
		{
			method: 'POST',
			body: JSON.stringify({}),
			timeoutMs: DESKTOP_LIFECYCLE_TIMEOUT_MS
		}
	);
	upsertCachedMachine(res.machine);
	return { machine: res.machine };
}

export async function desktopRestartMachine(machine: string): Promise<{ machine: Machine }> {
	const res = await desktopFetchJson<{ machine: Machine }>(
		`/desktop/v1/machines/${enc(machine)}/restart`,
		{
			method: 'POST',
			body: JSON.stringify({}),
			timeoutMs: DESKTOP_LIFECYCLE_TIMEOUT_MS
		}
	);
	upsertCachedMachine(res.machine);
	return { machine: res.machine };
}

/** Changes a machine's size. A running one is stopped and started again by the daemon. */
export async function desktopChangeMachineSize(
	machine: string,
	size: SizeClass
): Promise<{ machine: Machine }> {
	const res = await desktopFetchJson<{ machine: Machine }>(
		`/desktop/v1/machines/${enc(machine)}/size`,
		{
			method: 'POST',
			body: JSON.stringify({ size }),
			timeoutMs: DESKTOP_SIZE_TIMEOUT_MS
		}
	);
	upsertCachedMachine(res.machine);
	return { machine: res.machine };
}

// ---------- Native Desktop Superpowers (Tunnels, Bridge, Editor) ----------

export async function desktopRefreshTunnels(machine?: string): Promise<TunnelsResponse> {
	const q = machine ? `?machine=${enc(machine)}` : '';
	const res = await desktopFetchJson<TunnelsResponse>(`/desktop/v1/tunnels${q}`);
	const normalized: TunnelsResponse = {
		machines: res.machines ?? {},
		forwards: Array.isArray(res.forwards) ? res.forwards : [],
		reverses: Array.isArray(res.reverses) ? res.reverses : []
	};
	if (!machine) {
		emitDesktopState({ tunnels: normalized });
	}
	return normalized;
}

export async function desktopSetAutoForward(machine: string, enabled: boolean): Promise<void> {
	await desktopFetchJson(`/desktop/v1/machines/${enc(machine)}/tunnels/auto`, {
		method: 'POST',
		body: JSON.stringify({ enabled })
	});
	await desktopRefreshTunnels();
}

export async function desktopAddReverse(
	machine: string,
	laptopPort: number,
	machinePort?: number
): Promise<ReverseTunnel> {
	const res = await desktopFetchJson<{ reverse: ReverseTunnel }>(
		`/desktop/v1/machines/${enc(machine)}/tunnels/reverse`,
		{
			method: 'POST',
			body: JSON.stringify({
				laptop_port: laptopPort,
				machine_port: machinePort ?? laptopPort
			})
		}
	);
	await desktopRefreshTunnels();
	return res.reverse;
}

export async function desktopDeleteReverse(machine: string, machinePort: number): Promise<void> {
	await desktopFetchJson(
		`/desktop/v1/machines/${enc(machine)}/tunnels/reverse/${encodeURIComponent(String(machinePort))}`,
		{ method: 'DELETE' }
	);
	await desktopRefreshTunnels();
}

export async function desktopRefreshBridge(machine: string): Promise<BridgeStatus> {
	const res = await desktopFetchJson<BridgeStatus>(`/desktop/v1/machines/${enc(machine)}/bridge`);
	const normalized: BridgeStatus = {
		...res,
		machine: res.machine || machine,
		allow: Array.isArray(res.allow) ? res.allow : [],
		recent_navs: Array.isArray(res.recent_navs) ? res.recent_navs : []
	};
	emitDesktopState({
		bridges: { ...stateSnapshot.bridges, [machine]: normalized }
	});
	return normalized;
}

export async function desktopStartBridge(
	machine: string,
	allow: string[] = [],
	opts?: { updateAllow?: boolean }
): Promise<BridgeStatus> {
	const prev = stateSnapshot.bridges[machine];
	const isLiveUpdate = Boolean(opts?.updateAllow && prev?.active);
	const optimistic: BridgeStatus = isLiveUpdate
		? {
				...prev!,
				machine,
				allow: [...allow]
			}
		: {
				machine,
				active: false,
				state: 'starting',
				allow: [...allow],
				recent_navs: prev?.recent_navs ?? []
			};
	emitDesktopState({
		bridges: { ...stateSnapshot.bridges, [machine]: optimistic }
	});

	try {
		const res = await desktopFetchJson<BridgeStatus>(
			`/desktop/v1/machines/${enc(machine)}/bridge/start`,
			{
				method: 'POST',
				body: JSON.stringify({
					allow,
					open_inspect: true,
					...(opts?.updateAllow ? { update_allow: true } : {})
				})
			}
		);
		const normalized: BridgeStatus = {
			...res,
			machine: res.machine || machine,
			allow: Array.isArray(res.allow) ? res.allow : [],
			recent_navs: Array.isArray(res.recent_navs) ? res.recent_navs : []
		};
		// Never downgrade a newer SSE state (e.g. already transitioned to active/waiting_chrome_approval)
		// back to 'starting' if bridge_updated arrived before the HTTP response resolved.
		const live = stateSnapshot.bridges[machine];
		const shouldKeepLive =
			normalized.state === 'starting' &&
			live &&
			(live.state === 'active' ||
				live.state === 'waiting_chrome_approval' ||
				live.state === 'error');
		if (!shouldKeepLive) {
			emitDesktopState({
				bridges: { ...stateSnapshot.bridges, [machine]: normalized }
			});
			return normalized;
		}
		return live;
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 409 && err.code === 'bridge_held') {
			if (
				prev &&
				(prev.active || prev.state === 'starting' || prev.state === 'waiting_chrome_approval')
			) {
				emitDesktopState({
					bridges: { ...stateSnapshot.bridges, [machine]: prev }
				});
			}
			void desktopRefreshBridge(machine).catch(() => {});
			throw err;
		}
		const errMsg = err instanceof Error ? err.message : 'Failed to start Chrome bridge';
		emitDesktopState({
			bridges: {
				...stateSnapshot.bridges,
				[machine]: {
					machine,
					active: false,
					state: 'error',
					allow: prev?.allow ?? [...allow],
					error: errMsg,
					recent_navs: prev?.recent_navs ?? []
				}
			}
		});
		throw err;
	}
}

export async function desktopStopBridge(machine: string): Promise<BridgeStatus> {
	const prev = stateSnapshot.bridges[machine];
	const optimistic: BridgeStatus = {
		machine,
		active: false,
		state: 'inactive',
		allow: prev?.allow ?? [],
		recent_navs: prev?.recent_navs ?? []
	};
	emitDesktopState({
		bridges: { ...stateSnapshot.bridges, [machine]: optimistic }
	});

	try {
		const res = await desktopFetchJson<BridgeStatus>(
			`/desktop/v1/machines/${enc(machine)}/bridge/stop`,
			{ method: 'POST', body: JSON.stringify({}) }
		);
		const normalized: BridgeStatus = {
			...res,
			machine: res.machine || machine,
			allow: Array.isArray(res.allow) ? res.allow : [],
			recent_navs: Array.isArray(res.recent_navs) ? res.recent_navs : []
		};
		emitDesktopState({
			bridges: { ...stateSnapshot.bridges, [machine]: normalized }
		});
		return normalized;
	} catch (err) {
		if (prev) {
			emitDesktopState({
				bridges: { ...stateSnapshot.bridges, [machine]: prev }
			});
		}
		throw err;
	}
}

export async function desktopOpenEditor(
	machine: string,
	editor: 'code' | 'cursor' | 'zed' | 'claude' = 'code'
): Promise<OpenEditorResponse> {
	return desktopFetchJson<OpenEditorResponse>(
		`/desktop/v1/machines/${enc(machine)}/open-editor`,
		{
			method: 'POST',
			body: JSON.stringify({ editor })
		}
	);
}

// ---------- Workspace Proxy Routing via repose-desktopd ----------

function workspaceProxyPath(machine: string, apiSubPath: string): string {
	const clean = apiSubPath.startsWith('/') ? apiSubPath : `/${apiSubPath}`;
	return `/desktop/v1/machines/${enc(machine)}/workspace/api/v1${clean}`;
}

const CLOUD_THREADS_TIMEOUT_MS = 8_000;
const CLOUD_RESOURCE_TIMEOUT_MS = 15_000;
const LIST_THREADS_CONCURRENCY = 6;
const BOUNDED_RESOURCE_PATH_RE = /\/(?:git|ports|agents|commands|governance|terminals|scripts|preferences)(?:\/|\?|$)/;

function inferActiveMachineSlug(): string {
	if (activeMachineHint) return activeMachineHint;
	if (typeof window !== 'undefined') {
		const m = window.location.pathname.match(/^\/workspace\/([^/?#]+)/);
		if (m?.[1]) {
			try {
				return decodeURIComponent(m[1]);
			} catch {
				return m[1];
			}
		}
	}
	return '';
}

export async function desktopWorkspaceRequest<T>(
	machine: string,
	apiSubPath: string,
	init?: DesktopFetchInit
): Promise<T> {
	const method = (init?.method ?? 'GET').toUpperCase();
	let defaultTimeoutMs: number | undefined;
	if (init?.timeoutMs === undefined) {
		if (init?.body instanceof FormData || /\/attachments(?:\/|\?|$)/.test(apiSubPath)) {
			defaultTimeoutMs = DESKTOP_UPLOAD_TIMEOUT_MS;
		} else if (
			method === 'POST' &&
			/\/(?:aside|threads\/suggest-done)(?:\/|\?|$)/.test(apiSubPath)
		) {
			defaultTimeoutMs = DESKTOP_ASIDE_TIMEOUT_MS;
		} else if (method !== 'GET' && method !== 'HEAD') {
			defaultTimeoutMs = DESKTOP_MUTATION_TIMEOUT_MS;
		} else if (BOUNDED_RESOURCE_PATH_RE.test(apiSubPath)) {
			defaultTimeoutMs = CLOUD_RESOURCE_TIMEOUT_MS;
		}
	}
	const effectiveInit: DesktopFetchInit | undefined =
		defaultTimeoutMs !== undefined ? { ...init, timeoutMs: defaultTimeoutMs } : init;
	return desktopFetchJson<T>(workspaceProxyPath(machine, apiSubPath), effectiveInit);
}

async function runBoundedPool<T, R>(
	items: readonly T[],
	concurrency: number,
	worker: (item: T) => Promise<R>
): Promise<Array<PromiseSettledResult<R>>> {
	const results = new Array<PromiseSettledResult<R>>(items.length);
	let cursor = 0;
	const workerCount = Math.min(Math.max(1, concurrency), items.length);
	const runners = Array.from({ length: workerCount }, async () => {
		while (cursor < items.length) {
			const idx = cursor;
			cursor += 1;
			try {
				const value = await worker(items[idx]);
				results[idx] = { status: 'fulfilled', value };
			} catch (reason) {
				results[idx] = { status: 'rejected', reason };
			}
		}
	});
	await Promise.all(runners);
	return results;
}

export async function desktopListThreads(
	params?: { machine?: string; status?: string },
	signal?: AbortSignal
): Promise<{ threads: ThreadSummary[]; queried_machines?: string[] }> {
	const qs = new URLSearchParams();
	if (params?.machine) qs.set('machine', params.machine);
	if (params?.status) qs.set('status', params.status);
	const suffix = qs.toString() ? `?${qs.toString()}` : '';
	const timeoutMs = isDesktopCloud() ? CLOUD_THREADS_TIMEOUT_MS : undefined;

	if (params?.machine) {
		const res = await desktopWorkspaceRequest<{ threads?: ThreadSummary[] }>(
			params.machine,
			`/threads${suffix}`,
			{ signal, timeoutMs }
		);
		const authoritative = Array.isArray(res?.threads);
		const cloudSlug = isDesktopCloud() ? params.machine : undefined;
		const threads = authoritative
			? cloudSlug
				? res.threads!.map((th) => (th.machine === cloudSlug ? th : { ...th, machine: cloudSlug }))
				: res.threads!
			: [];
		return {
			threads,
			queried_machines: authoritative ? [params.machine] : []
		};
	}

	const running = cachedMachines.filter((m) => m.state === 'running' && !m.resting);
	if (running.length === 0) {
		return { threads: [], queried_machines: [] };
	}

	const activeSlug = inferActiveMachineSlug();
	const ordered =
		activeSlug && running.some((m) => m.slug === activeSlug)
			? [
					...running.filter((m) => m.slug === activeSlug),
					...running.filter((m) => m.slug !== activeSlug)
				]
			: running;

	const settled = await runBoundedPool(ordered, LIST_THREADS_CONCURRENCY, async (m) => {
		const res = await desktopWorkspaceRequest<{ threads?: ThreadSummary[] }>(
			m.slug,
			`/threads${suffix}`,
			{ signal, timeoutMs }
		);
		const authoritative = Array.isArray(res?.threads);
		return {
			slug: m.slug,
			authoritative,
			threads: authoritative ? res.threads! : []
		};
	});

	const seen = new Set<string>();
	const threads: ThreadSummary[] = [];
	const queried: string[] = [];
	const normalizeCloud = isDesktopCloud();
	for (const item of settled) {
		if (item.status !== 'fulfilled') continue;
		if (item.value.authoritative) {
			queried.push(item.value.slug);
		}
		for (const rawTh of item.value.threads) {
			const th =
				normalizeCloud && rawTh.machine !== item.value.slug
					? { ...rawTh, machine: item.value.slug }
					: rawTh;
			const key = `${th.machine}:${th.id}`;
			if (seen.has(key)) continue;
			seen.add(key);
			threads.push(th);
		}
	}
	return { threads, queried_machines: queried };
}

export async function desktopGetThread(
	machine: string,
	threadId: string,
	signal?: AbortSignal,
	query?: string
): Promise<{ thread: ThreadDetail }> {
	activeMachineHint = machine;
	const res = await desktopWorkspaceRequest<{ thread?: ThreadDetail } | ThreadDetail>(
		machine,
		`/machines/${enc(machine)}/threads/${enc(threadId)}${query ? `?${query}` : ''}`,
		{ signal, timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS }
	);
	const thread = 'thread' in res && res.thread ? res.thread : (res as ThreadDetail);
	if (isDesktopCloud() && thread && thread.machine !== machine) {
		return { thread: { ...thread, machine } };
	}
	return { thread };
}

export async function desktopCreateThread(
	machine: string,
	wireBody: unknown
): Promise<{ thread: ThreadDetail }> {
	activeMachineHint = machine;
	const res = await desktopWorkspaceRequest<{ thread?: ThreadDetail } | ThreadDetail>(
		machine,
		`/machines/${enc(machine)}/threads`,
		{
			method: 'POST',
			body: JSON.stringify(wireBody),
			timeoutMs: DESKTOP_MUTATION_TIMEOUT_MS
		}
	);
	const thread = 'thread' in res && res.thread ? res.thread : (res as ThreadDetail);
	if (isDesktopCloud() && thread && thread.machine !== machine) {
		return { thread: { ...thread, machine } };
	}
	return { thread };
}

export async function desktopGetAgents(
	machine: string,
	signal?: AbortSignal
): Promise<{ agents: AgentOption[] }> {
	activeMachineHint = machine;
	const res = await desktopWorkspaceRequest<{ agents?: Record<string, unknown>[] }>(
		machine,
		`/machines/${enc(machine)}/agents`,
		{ signal, timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS }
	);
	const list = Array.isArray(res.agents) ? res.agents : [];
	return { agents: list.map(normalizeDesktopAgent) };
}

export async function desktopGetTerminals(
	machine: string,
	signal?: AbortSignal
): Promise<{ windows: TerminalWindow[] }> {
	const res = await desktopWorkspaceRequest<{
		windows?: TerminalWindow[];
		terminals?: TerminalWindow[];
	}>(machine, `/machines/${enc(machine)}/terminals`, {
		signal,
		timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS
	});
	const list = Array.isArray(res.windows)
		? res.windows
		: Array.isArray(res.terminals)
			? res.terminals
			: [];
	return { windows: list };
}

export async function desktopGetGovernance(
	machine: string,
	signal?: AbortSignal
): Promise<MachineGovernance> {
	activeMachineHint = machine;
	const cached = cachedMachines.find((m) => m.slug === machine);
	const projectId = (isDesktopCloud() ? cached?.id : undefined) || workspaceMode.projectIdForSlug(machine);
	const useControlPlaneTriggers =
		Boolean(projectId) && isDesktopCloud() && stateSnapshot.health?.authenticated !== false;
	const guestReachable =
		!cached || (cached.state === 'running' && !cached.resting);

	const [govRes, asksRes, cpWebhooks, cpTriggers, cpRuns] = await Promise.all([
		guestReachable
			? desktopWorkspaceRequest<Record<string, unknown>>(
					machine,
					`/machines/${enc(machine)}/governance`,
					{ signal, timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS }
				).catch(() => ({}) as Record<string, unknown>)
			: Promise.resolve({} as Record<string, unknown>),
		desktopFetchJson<{ asks: DesktopAsk[] }>(
			`/desktop/v1/asks?machine=${enc(machine)}&state=pending`,
			{ signal, timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS }
		).catch(() => ({ asks: [] as DesktopAsk[] })),
		useControlPlaneTriggers
			? apiClient.listWebhooks(projectId!).catch(() => null)
			: Promise.resolve(null),
		useControlPlaneTriggers
			? apiClient.listTriggers(projectId!).catch(() => null)
			: Promise.resolve(null),
		useControlPlaneTriggers
			? apiClient.listTriggerRuns(projectId!, undefined, 25).catch(() => null)
			: Promise.resolve(null)
	]);

	if (cpTriggers) {
		rememberHostedTriggers(machine, cpTriggers);
	}

	const seen = new Set<string>();
	const pendingApprovals: PendingApproval[] = [];
	for (const a of asksRes.asks ?? []) {
		knownDesktopAskIds.add(a.id);
		if (a.state !== 'pending' || seen.has(a.id)) continue;
		seen.add(a.id);
		pendingApprovals.push(desktopAskToPendingApproval(a));
	}
	const rawGovPending = Array.isArray(govRes.pending_approvals) ? govRes.pending_approvals : [];
	for (const raw of rawGovPending) {
		const norm = normalizeAnyApproval(raw, machine);
		if (!norm || norm.status !== 'pending' || seen.has(norm.id)) continue;
		seen.add(norm.id);
		pendingApprovals.push(norm);
	}

	return {
		machine,
		notify_when_away:
			typeof govRes.notify_when_away === 'boolean' ? govRes.notify_when_away : undefined,
		notify_channels_configured:
			typeof govRes.notify_channels_configured === 'boolean'
				? govRes.notify_channels_configured
				: undefined,
		connectors: Array.isArray(govRes.connectors)
			? (govRes.connectors as MachineGovernance['connectors'])
			: [],
		pending_approvals: pendingApprovals,
		mcp_servers: Array.isArray(govRes.mcp_servers)
			? (govRes.mcp_servers as MachineGovernance['mcp_servers'])
			: [],
		webhooks: cpWebhooks
			? cpWebhooks.map(mapApiWebhookToWorkspaceWebhook)
			: Array.isArray(govRes.webhooks)
				? (govRes.webhooks as MachineGovernance['webhooks'])
				: [],
		triggers: cpTriggers
			? cpTriggers.map(mapApiTriggerToWorkspaceTrigger)
			: Array.isArray(govRes.triggers)
				? (govRes.triggers as MachineGovernance['triggers'])
				: [],
		trigger_runs: cpRuns
			? cpRuns.map(mapApiTriggerRunToWorkspaceRun)
			: Array.isArray(govRes.trigger_runs)
				? (govRes.trigger_runs as MachineGovernance['trigger_runs'])
				: [],
		snapshots: Array.isArray(govRes.snapshots)
			? (govRes.snapshots as MachineGovernance['snapshots'])
			: []
	};
}

export async function desktopDecideApproval(
	machine: string,
	approvalId: string,
	body: ApprovalDecisionRequest
): Promise<ApprovalDecisionResponse> {
	const isDesktopAsk =
		body.kind !== 'questionnaire' &&
		(knownDesktopAskIds.has(approvalId) ||
			body.secret_value_b64 !== undefined ||
			body.decision === 'answer' ||
			body.decision === 'dismiss' ||
			body.decision === 'grant');

	if (isDesktopAsk) {
		try {
			const res = await desktopFetchJson<{ ask: DesktopAsk; ok: boolean }>(
				`/desktop/v1/asks/${enc(approvalId)}/reply`,
				{
					method: 'POST',
					body: JSON.stringify({
						decision: body.decision,
						answer: body.answer ?? '',
						secret_value_b64: body.secret_value_b64 ?? '',
						approval_scope: body.decision === 'allow_session' ? 'session' : 'once',
						duration_s: body.duration_s ?? 3600,
						scope: body.scope ?? ''
					})
				}
			);
			knownDesktopAskIds.delete(approvalId);
			return { approval: desktopAskToPendingApproval(res.ask) };
		} catch (err) {
			if (!(err instanceof DesktopRequestError && err.status === 404)) {
				throw err;
			}
		}
	}

	return desktopWorkspaceRequest<ApprovalDecisionResponse>(
		machine,
		`/machines/${enc(machine)}/approvals/${enc(approvalId)}`,
		{
			method: 'POST',
			body: JSON.stringify(body)
		}
	);
}

export async function desktopGetBrowserTabs(
	machine: string,
	signal?: AbortSignal
): Promise<BrowserTabsResponse> {
	const [startRes, bridgeRes] = await Promise.all([
		desktopFetchJson<BrowserStatus>(`/desktop/v1/machines/${enc(machine)}/browser/start`, {
			method: 'POST',
			body: JSON.stringify({}),
			signal
		}).catch(() => null),
		desktopRefreshBridge(machine).catch(() => null)
	]);
	return {
		available: Boolean(startRes?.active),
		bridge_active: Boolean(bridgeRes?.active),
		tabs: []
	};
}

export function desktopBrowserWsUrl(machine: string): string {
	return `${desktopDaemonWsOrigin()}/desktop/v1/machines/${enc(machine)}/browser/rfb`;
}

export function desktopPtyWsUrl(
	machine: string,
	windowId: string,
	cols: number,
	rows: number
): string {
	const qs = ptyQuery(machine, windowId, cols, rows);
	return `${desktopDaemonWsOrigin()}/desktop/v1/machines/${enc(machine)}/workspace/ws/v1/pty?${qs}`;
}

export async function desktopFetchFsRawBlob(
	machine: string,
	filePath: string,
	opts?: { download?: boolean; worktree?: string; ifNoneMatch?: string; signal?: AbortSignal }
): Promise<{ blob: Blob; contentType: string; etag?: string; notModified?: boolean }> {
	const qs = new URLSearchParams({ path: filePath });
	if (opts?.worktree) qs.set('worktree', opts.worktree);
	if (opts?.download) qs.set('download', '1');
	const url = `${desktopDaemonOrigin()}${workspaceProxyPath(machine, `/machines/${enc(machine)}/fs/raw?${qs.toString()}`)}`;
	const headers: Record<string, string> = {};
	if (opts?.ifNoneMatch) {
		headers['If-None-Match'] = opts.ifNoneMatch;
	}
	const res = await fetch(url, {
		headers: opts?.ifNoneMatch ? headers : undefined,
		signal: opts?.signal
	});
	if (res.status === 304) {
		return {
			blob: new Blob(),
			contentType: '',
			etag: res.headers.get('ETag') ?? opts?.ifNoneMatch,
			notModified: true
		};
	}
	if (!res.ok) {
		throw parseDesktopError(res.status, await res.text());
	}
	const blob = await res.blob();
	const contentType = (res.headers.get('Content-Type') || blob.type || '')
		.split(';')[0]
		.trim()
		.toLowerCase();
	return { blob, contentType, etag: res.headers.get('ETag') ?? undefined };
}

function parseSafeAttachmentApiSubPath(attachmentUrl: string): string {
	const raw = attachmentUrl.trim();
	if (!raw || !raw.startsWith('/api/v1/')) {
		throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
	}
	// eslint-disable-next-line no-control-regex -- explicitly reject ASCII control chars in attachment paths
	if (raw.startsWith('//') || raw.includes('\\') || /[\x00-\x1f\x7f]/.test(raw)) {
		throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
	}
	const rawPathOnly = raw.split(/[?#]/, 1)[0];
	if (rawPathOnly.includes('//')) {
		throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
	}
	for (const seg of rawPathOnly.split('/')) {
		if (seg === '..' || seg === '.') {
			throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
		}
		try {
			const decoded = decodeURIComponent(seg);
			if (decoded === '..' || decoded === '.' || decoded.includes('/') || decoded.includes('\\')) {
				throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
			}
		} catch (err) {
			if (err instanceof DesktopRequestError) throw err;
			throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
		}
	}
	let parsed: URL;
	try {
		parsed = new URL(raw, 'http://desktop.invalid');
	} catch {
		throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
	}
	if (parsed.origin !== 'http://desktop.invalid' || !parsed.pathname.startsWith('/api/v1/')) {
		throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
	}
	const subPath = `${parsed.pathname.slice('/api/v1'.length)}${parsed.search}`;
	if (!subPath || subPath === '/' || subPath.startsWith('//')) {
		throw new DesktopRequestError(400, 'Invalid attachment URL', 'invalid_attachment_url');
	}
	return subPath;
}

function parseContentDispositionFilename(header: string | null): string | undefined {
	if (!header) return undefined;
	const starMatch = header.match(/filename\*\s*=\s*(?:[^']*'[^']*')?([^;\r\n]+)/i);
	if (starMatch?.[1]) {
		const rawVal = starMatch[1].trim().replace(/^"(.*)"$/, '$1');
		try {
			const decoded = decodeURIComponent(rawVal).replace(/^.*[/\\]/, '').trim();
			if (decoded) return decoded;
		} catch {
			// Fall through to plain filename= parameter.
		}
	}
	const quotedMatch = header.match(/filename\s*=\s*"((?:\\.|[^"\\])*)"/i);
	if (quotedMatch?.[1]) {
		const unescaped = quotedMatch[1]
			.replace(/\\(.)/g, '$1')
			.replace(/^.*[/\\]/, '')
			.trim();
		if (unescaped) return unescaped;
	}
	const plainMatch = header.match(/filename\s*=\s*([^;\s\r\n]+)/i);
	if (plainMatch?.[1]) {
		const clean = plainMatch[1].trim().replace(/^.*[/\\]/, '');
		if (clean) return clean;
	}
	return undefined;
}

export async function desktopFetchAttachmentBlob(
	machine: string,
	attachmentUrl: string,
	opts?: { signal?: AbortSignal; timeoutMs?: number }
): Promise<{ blob: Blob; contentType: string; filename?: string }> {
	const apiSubPath = parseSafeAttachmentApiSubPath(attachmentUrl);
	const callerSignal = opts?.signal;
	if (callerSignal?.aborted) {
		throw createAbortError();
	}
	const timeoutMs =
		typeof opts?.timeoutMs === 'number' && opts.timeoutMs > 0
			? opts.timeoutMs
			: DESKTOP_ATTACHMENT_FETCH_TIMEOUT_MS;
	const ac = new AbortController();
	let abortedByCaller = false;
	let timedOut = false;
	const onCallerAbort = () => {
		abortedByCaller = true;
		ac.abort();
	};
	callerSignal?.addEventListener('abort', onCallerAbort, { once: true });
	const timer = setTimeout(() => {
		timedOut = true;
		ac.abort();
	}, timeoutMs);
	const url = `${desktopDaemonOrigin()}${workspaceProxyPath(machine, apiSubPath)}`;
	try {
		const res = await fetch(url, { signal: ac.signal });
		if (!res.ok) {
			throw parseDesktopError(res.status, await res.text());
		}
		const blob = await res.blob();
		const contentType = (res.headers.get('Content-Type') || blob.type || '')
			.split(';')[0]
			.trim()
			.toLowerCase();
		const filename = parseContentDispositionFilename(res.headers.get('Content-Disposition'));
		return { blob, contentType, ...(filename ? { filename } : {}) };
	} catch (err) {
		if (timedOut) {
			throw new DesktopRequestError(504, 'Attachment fetch timed out', 'timeout');
		}
		if (abortedByCaller) {
			throw err instanceof DOMException && err.name === 'AbortError' ? err : createAbortError();
		}
		throw err;
	} finally {
		clearTimeout(timer);
		callerSignal?.removeEventListener('abort', onCallerAbort);
	}
}

// Graceful defaults for optional endpoints that may not exist in demo mode
export async function desktopGetPreferences(
	machine: string,
	signal?: AbortSignal
): Promise<MachinePreferences> {
	try {
		return await desktopWorkspaceRequest<MachinePreferences>(
			machine,
			`/machines/${enc(machine)}/preferences`,
			{ signal, timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS }
		);
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 404) {
			return { notify_when_away: true };
		}
		throw err;
	}
}

export async function desktopGetCommands(
	machine: string,
	worktree?: string,
	agent?: AgentKind
): Promise<{ commands: SlashCommandOption[] }> {
	const qs = new URLSearchParams();
	if (worktree) qs.set('worktree', worktree);
	if (agent) qs.set('agent', agent);
	const suffix = qs.toString() ? `?${qs.toString()}` : '';
	try {
		const res = await desktopWorkspaceRequest<{ commands?: SlashCommandOption[] }>(
			machine,
			`/machines/${enc(machine)}/commands${suffix}`,
			{ timeoutMs: CLOUD_RESOURCE_TIMEOUT_MS }
		);
		return { commands: Array.isArray(res.commands) ? res.commands : [] };
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 404) {
			return { commands: [] };
		}
		throw err;
	}
}

export async function desktopSearchFiles(
	machine: string,
	params?: { worktree?: string; q?: string },
	signal?: AbortSignal
): Promise<{ files: string[] }> {
	const qs = new URLSearchParams();
	if (params?.worktree) qs.set('worktree', params.worktree);
	if (params?.q) qs.set('q', params.q);
	const suffix = qs.toString() ? `?${qs.toString()}` : '';
	try {
		const res = await desktopWorkspaceRequest<{ files?: string[] }>(
			machine,
			`/machines/${enc(machine)}/files${suffix}`,
			{ signal }
		);
		return { files: Array.isArray(res.files) ? res.files : [] };
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 404) {
			return { files: [] };
		}
		throw err;
	}
}

export async function desktopGetMachineMCPs(
	machine: string,
	signal?: AbortSignal
): Promise<MCPListResponse> {
	try {
		return await desktopWorkspaceRequest<MCPListResponse>(
			machine,
			`/machines/${enc(machine)}/mcps`,
			{ signal }
		);
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 404) {
			return { machine, agents: [], servers: [], available_secrets: [] };
		}
		throw err;
	}
}

export async function desktopGetAgentRelay(
	machine: string,
	signal?: AbortSignal
): Promise<AgentRelayResponse> {
	try {
		return await desktopWorkspaceRequest<AgentRelayResponse>(
			machine,
			`/machines/${enc(machine)}/agents/relay`,
			{ signal }
		);
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 404) {
			return {
				machine,
				relay_available: false,
				relay_enabled: false,
				peers: [],
				messages: [],
				subagents: []
			};
		}
		throw err;
	}
}

export async function desktopListCheckpoints(
	machine: string,
	threadId: string,
	signal?: AbortSignal
): Promise<ThreadCheckpointsResponse> {
	try {
		return await desktopWorkspaceRequest<ThreadCheckpointsResponse>(
			machine,
			`/machines/${enc(machine)}/threads/${enc(threadId)}/checkpoints`,
			{ signal }
		);
	} catch (err) {
		if (err instanceof DesktopRequestError && err.status === 404) {
			return {
				thread_id: threadId,
				worktree: '',
				is_git_repo: false,
				is_isolated_worktree: false,
				checkpoints: []
			};
		}
		throw err;
	}
}

// ---------- Desktop Daemon + Machine Workspace SSE Stream ----------

export interface DesktopEventStreamHandlers {
	onEvent: (event: WorkspaceEvent) => void;
	onStatus?: (status: SseStatus) => void;
	onReconnect?: () => void;
}

export function desktopConnectEvents(
	handlers: DesktopEventStreamHandlers,
	opts?: { machine?: string }
): { close: () => void } {
	if (opts?.machine) {
		activeMachineHint = opts.machine;
	}
	if (typeof window === 'undefined' || typeof EventSource === 'undefined') {
		return { close: () => {} };
	}

	type SourceState = 'idle' | 'connecting' | 'open' | 'reconnecting' | 'offline';

	let closed = false;
	let daemonSource: EventSource | null = null;
	let daemonRetryTimer: ReturnType<typeof setTimeout> | null = null;
	let daemonState: SourceState = 'idle';
	let daemonHasConnected = false;
	let daemonAttempt = 0;

	let wsSource: EventSource | null = null;
	let wsRetryTimer: ReturnType<typeof setTimeout> | null = null;
	let wsState: SourceState = 'idle';
	let wsHasOpenedOnce = false;
	let wsHadError = false;
	let wsAttempt = 0;

	let lastReportedStatus: SseStatus | null = null;

	const currentMode = (): DesktopInfo['mode'] => getDesktopBridge()?.info.mode ?? 'cloud';

	const resolveTargetMachineSlug = (mode: DesktopInfo['mode']): string => {
		if (mode === 'demo') return '';
		if (opts?.machine) return opts.machine;
		if (mode === 'local') return cachedMachines[0]?.slug || 'local';
		return '';
	};

	const isTargetMachineAwake = (mode: DesktopInfo['mode'], slug: string): boolean => {
		if (!slug || mode === 'demo') return false;
		if (mode === 'local') return true;
		const targetMachine = cachedMachines.find((m) => m.slug === slug);
		return !targetMachine || (targetMachine.state === 'running' && !targetMachine.resting);
	};

	const expectsWsStream = (): boolean => {
		const mode = currentMode();
		const slug = resolveTargetMachineSlug(mode);
		return isTargetMachineAwake(mode, slug);
	};

	const emitStatus = (next: SseStatus | null) => {
		if (closed || next === null) return;
		if (lastReportedStatus === next) return;
		lastReportedStatus = next;
		handlers.onStatus?.(next);
	};

	const syncStatus = () => {
		if (closed) return;
		if (expectsWsStream()) {
			if (wsState === 'open') {
				emitStatus('connected');
			} else if (wsState === 'offline') {
				emitStatus('offline');
			} else if (wsState === 'reconnecting') {
				emitStatus('reconnecting');
			} else if (daemonState === 'offline' || daemonState === 'reconnecting') {
				emitStatus(daemonState);
			}
			return;
		}
		if (daemonState === 'open') {
			emitStatus('connected');
		} else if (daemonState === 'offline') {
			emitStatus('offline');
		} else if (daemonState === 'reconnecting') {
			emitStatus('reconnecting');
		}
	};

	const clearDaemonTimer = () => {
		if (daemonRetryTimer !== null) {
			clearTimeout(daemonRetryTimer);
			daemonRetryTimer = null;
		}
	};

	const clearWsTimer = () => {
		if (wsRetryTimer !== null) {
			clearTimeout(wsRetryTimer);
			wsRetryTimer = null;
		}
	};

	const closeDaemon = () => {
		clearDaemonTimer();
		if (daemonSource) {
			daemonSource.close();
			daemonSource = null;
		}
		daemonState = 'idle';
	};

	const closeWs = () => {
		clearWsTimer();
		if (wsSource) {
			wsSource.close();
			wsSource = null;
		}
		wsState = 'idle';
		wsAttempt = 0;
	};

	const scheduleDaemonReconnect = () => {
		if (closed) return;
		clearDaemonTimer();
		const delay = Math.min(10_000, 800 * Math.pow(2, Math.min(daemonAttempt, 4)));
		daemonAttempt += 1;
		daemonState = daemonAttempt > 4 ? 'offline' : 'reconnecting';
		syncStatus();
		daemonRetryTimer = setTimeout(() => {
			daemonRetryTimer = null;
			openDaemon();
		}, delay);
	};

	const scheduleWsReconnect = () => {
		if (closed) return;
		clearWsTimer();
		if (!expectsWsStream()) {
			closeWs();
			syncStatus();
			return;
		}
		const baseMs = Math.min(15_000, 500 * Math.pow(2, Math.min(wsAttempt, 5)));
		const jitterMs = Math.floor(Math.random() * 150);
		wsAttempt += 1;
		wsState = wsAttempt > 4 ? 'offline' : 'reconnecting';
		syncStatus();
		wsRetryTimer = setTimeout(() => {
			wsRetryTimer = null;
			openWs();
		}, baseMs + jitterMs);
	};

	const dispatchWorkspaceFrame = (raw: string, fallbackType?: WorkspaceEvent['type']) => {
		if (!raw) return;
		try {
			const parsed = JSON.parse(raw) as Partial<WorkspaceEvent>;
			const type = parsed.type ?? fallbackType;
			if (!type) return;
			handlers.onEvent({ ...parsed, type } as WorkspaceEvent);
		} catch {
			// Ignore malformed or keepalive frames.
		}
	};

	const openWs = () => {
		if (closed) return;
		const mode = currentMode();
		const slug = resolveTargetMachineSlug(mode);
		if (!isTargetMachineAwake(mode, slug)) {
			closeWs();
			syncStatus();
			return;
		}
		clearWsTimer();
		if (wsSource) {
			wsSource.close();
			wsSource = null;
		}
		if (wsState === 'idle') {
			wsState = 'connecting';
		}

		const origin = desktopDaemonOrigin();
		const wsUrl = `${origin}/desktop/v1/machines/${enc(slug)}/workspace/api/v1/events/stream`;
		const wEs = new EventSource(wsUrl);
		wsSource = wEs;

		wEs.onopen = () => {
			if (closed || wsSource !== wEs) return;
			const shouldReconcile = wsHasOpenedOnce || wsHadError;
			wsHasOpenedOnce = true;
			wsHadError = false;
			wsAttempt = 0;
			wsState = 'open';
			syncStatus();
			if (shouldReconcile) {
				handlers.onReconnect?.();
			}
		};

		wEs.onmessage = (msg) => {
			if (closed || wsSource !== wEs) return;
			dispatchWorkspaceFrame(msg.data);
		};

		for (const evType of WORKSPACE_SSE_TYPES) {
			wEs.addEventListener(evType, (ev) => {
				if (closed || wsSource !== wEs) return;
				dispatchWorkspaceFrame((ev as MessageEvent<string>).data, evType);
			});
		}

		wEs.onerror = () => {
			if (closed || wsSource !== wEs) return;
			wsHadError = true;
			const closedState =
				typeof EventSource !== 'undefined' && typeof EventSource.CLOSED === 'number'
					? EventSource.CLOSED
					: 2;
			if (wEs.readyState === closedState) {
				// Chromium sets readyState = CLOSED on non-200 responses (e.g. 403/502/503)
				// and never auto-retries; tear down and reconnect with capped backoff.
				wEs.close();
				wsSource = null;
				scheduleWsReconnect();
				return;
			}
			// Transient drop (readyState === CONNECTING): keep native EventSource alive so
			// Last-Event-ID is preserved, but surface reconnecting/offline status immediately
			// so store fallback polling activates until wEs.onopen fires again.
			wsAttempt += 1;
			wsState = wsAttempt > 4 ? 'offline' : 'reconnecting';
			syncStatus();
		};
	};

	const syncWsForFleet = () => {
		if (closed) return;
		const mode = currentMode();
		const slug = resolveTargetMachineSlug(mode);
		if (!slug || mode === 'demo') return;
		if (isTargetMachineAwake(mode, slug)) {
			if (!wsSource && wsRetryTimer === null) {
				wsAttempt = 0;
				openWs();
			}
		} else if (wsSource || wsRetryTimer !== null || wsState !== 'idle') {
			closeWs();
			syncStatus();
		}
	};

	const openDaemon = () => {
		if (closed) return;
		closeDaemon();
		daemonState = 'connecting';

		const origin = desktopDaemonOrigin();
		const machineParam = opts?.machine ? `?machine=${enc(opts.machine)}` : '';
		const es = new EventSource(`${origin}/desktop/v1/events${machineParam}`);
		daemonSource = es;

		es.onopen = () => {
			if (closed || daemonSource !== es) return;
			const wasReconnect = daemonHasConnected;
			daemonHasConnected = true;
			daemonAttempt = 0;
			daemonState = 'open';
			syncStatus();
			if (wasReconnect && !expectsWsStream()) {
				handlers.onReconnect?.();
			}
		};

		es.addEventListener('fleet_updated', (ev) => {
			if (closed || daemonSource !== es) return;
			try {
				const frame = JSON.parse((ev as MessageEvent<string>).data) as {
					payload?: { machines?: DesktopMachine[]; needs_you_count?: number };
				};
				if (frame.payload?.machines) {
					cachedMachines = frame.payload.machines;
					syncWsForFleet();
				}
				if (typeof frame.payload?.needs_you_count === 'number') {
					getDesktopBridge()?.reportNeedsYouCount?.(frame.payload.needs_you_count);
				}
				handlers.onEvent({ type: 'fleet.updated', payload: frame.payload } as WorkspaceEvent);
			} catch {
				// Ignore malformed frame.
			}
		});

		es.addEventListener('tunnel_updated', (ev) => {
			if (closed || daemonSource !== es) return;
			try {
				const frame = JSON.parse((ev as MessageEvent<string>).data) as {
					machine?: string;
					payload?: TunnelsResponse;
				};
				if (frame.payload) {
					emitDesktopState({
						tunnels: {
							machines: frame.payload.machines ?? {},
							forwards: Array.isArray(frame.payload.forwards) ? frame.payload.forwards : [],
							reverses: Array.isArray(frame.payload.reverses) ? frame.payload.reverses : []
						}
					});
				}
				handlers.onEvent({
					type: 'ports.updated',
					machine: frame.machine,
					payload: frame.payload
				} as WorkspaceEvent);
			} catch {
				// Ignore malformed frame.
			}
		});

		es.addEventListener('bridge_updated', (ev) => {
			if (closed || daemonSource !== es) return;
			try {
				const frame = JSON.parse((ev as MessageEvent<string>).data) as {
					machine?: string;
					payload?: { status?: BridgeStatus };
				};
				const st = frame.payload?.status;
				if (st && st.machine) {
					emitDesktopState({
						bridges: {
							...stateSnapshot.bridges,
							[st.machine]: {
								...st,
								allow: Array.isArray(st.allow) ? st.allow : [],
								recent_navs: Array.isArray(st.recent_navs) ? st.recent_navs : []
							}
						}
					});
				}
			} catch {
				// Ignore malformed frame.
			}
		});

		es.addEventListener('ask_updated', (ev) => {
			if (closed || daemonSource !== es) return;
			try {
				const frame = JSON.parse((ev as MessageEvent<string>).data) as {
					machine?: string;
					payload?: { asks?: DesktopAsk[] };
				};
				const asks = Array.isArray(frame.payload?.asks) ? frame.payload.asks : [];
				knownDesktopAskIds.clear();
				for (const a of asks) knownDesktopAskIds.add(a.id);
				emitDesktopState({ asks });
				handlers.onEvent({
					type: 'governance.updated',
					machine: frame.machine,
					payload: frame.payload
				} as WorkspaceEvent);
			} catch {
				// Ignore malformed frame.
			}
		});

		es.addEventListener('workspace_event', (ev) => {
			if (closed || daemonSource !== es) return;
			try {
				const frame = JSON.parse((ev as MessageEvent<string>).data) as {
					machine?: string;
					payload?: Partial<WorkspaceEvent>;
				};
				if (frame.payload && frame.payload.type) {
					handlers.onEvent({
						...frame.payload,
						machine: frame.payload.machine ?? frame.machine
					} as WorkspaceEvent);
				}
			} catch {
				// Ignore malformed frame.
			}
		});

		es.onerror = () => {
			if (closed || daemonSource !== es) return;
			es.close();
			daemonSource = null;
			scheduleDaemonReconnect();
		};
	};

	const openAll = () => {
		if (closed) return;
		closeDaemon();
		closeWs();
		openDaemon();
		// In cloud/local modes, also open the machine's proxied workspace SSE stream
		// only when the machine is running and awake (demo mode already mirrors workspace
		// events onto /desktop/v1/events; never open a doomed stream to a frozen/stopped VM).
		if (expectsWsStream()) {
			openWs();
		}
	};

	const unsubDaemonRestarted = getDesktopBridge()?.onDaemonRestarted?.(() => {
		if (closed) return;
		daemonAttempt = 0;
		wsAttempt = 0;
		openAll();
	});

	openAll();

	return {
		close() {
			closed = true;
			unsubDaemonRestarted?.();
			closeDaemon();
			closeWs();
		}
	};
}

// ---------- WorkspaceHost Implementation (DECISIONS I-2356) ----------

async function refreshMachineOverview(slug: string): Promise<void> {
	await Promise.all([
		desktopRefreshTunnels().catch(() => null),
		desktopRefreshBridge(slug).catch(() => null)
	]);
}

async function addMachineReverse(slug: string, localPort: number, remotePort: number): Promise<void> {
	await desktopAddReverse(slug, localPort, remotePort);
}

async function startMachineBridge(slug: string, allow: string[]): Promise<void> {
	const cur = stateSnapshot.bridges[slug];
	await desktopStartBridge(slug, allow, { updateAllow: Boolean(cur?.active) });
}

async function stopMachineBridge(slug: string): Promise<void> {
	await desktopStopBridge(slug);
}

function buildDesktopPaletteActions(ctx: WorkspacePaletteContext): WorkspacePaletteAction[] {
	const actions: WorkspacePaletteAction[] = buildDesktopUpdatePaletteActions();
	const activeSlug = ctx.activeMachineSlug;

	const fwds = (stateSnapshot.tunnels?.forwards ?? []).filter(
		(f) => !activeSlug || f.machine === activeSlug
	);
	for (const fwd of fwds) {
		const remapNote = fwd.remapped ? ` (← :${fwd.guest_port})` : '';
		actions.push({
			id: `desk:fwd-preview:${fwd.id}`,
			group: 'Previews',
			title: `Preview :${fwd.laptop_port}${remapNote}`,
			subtitle: `${fwd.machine}${fwd.process ? ` · ${fwd.process}` : ''} · ${fwd.url}`,
			keywords: `forwarded port preview localhost tunnel ${fwd.guest_port} ${fwd.laptop_port} ${fwd.process} ${fwd.url}`,
			tone: 'none',
			icon: 'globe',
			run: () => {
				ctx.openPortPreview(fwd.guest_port, { userPicked: true });
			}
		});
		actions.push({
			id: `desk:fwd-ext:${fwd.id}`,
			group: 'Previews',
			title: `Open ${fwd.url} in browser`,
			subtitle: `${fwd.machine}${fwd.process ? ` · ${fwd.process}` : ''}${remapNote}`,
			keywords: `forwarded port open browser external localhost tunnel ${fwd.guest_port} ${fwd.laptop_port} ${fwd.process} ${fwd.url}`,
			tone: 'none',
			icon: 'external',
			searchOnly: true,
			run: () => desktopOpenExternal(fwd.url).then(() => undefined)
		});
	}

	if (!activeSlug) return actions;

	const bridge = stateSnapshot.bridges[activeSlug];
	const bridgeOnOrStarting =
		Boolean(bridge?.active) ||
		bridge?.state === 'starting' ||
		bridge?.state === 'waiting_chrome_approval';
	const autoForward = stateSnapshot.tunnels?.machines?.[activeSlug]?.auto_forward_enabled ?? true;

	actions.push(
		{
			id: 'desk:bridge-toggle',
			group: 'Actions',
			title: bridgeOnOrStarting ? 'Stop Chrome bridge' : 'Bridge my Chrome',
			subtitle: activeSlug,
			keywords: 'bridge chrome browser cookies logins laptop attach',
			icon: 'globe',
			run: async () => {
				try {
					if (bridgeOnOrStarting) {
						await desktopStopBridge(activeSlug);
						toast.success('Chrome bridge stopped');
					} else {
						await desktopStartBridge(activeSlug, bridge?.allow ?? []);
						toast.success('Chrome bridge started');
					}
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Chrome bridge action failed');
				}
			}
		},
		{
			id: 'desk:popout-browser',
			group: 'Actions',
			title: 'Pop out internal browser',
			subtitle: `Open floating window for ${activeSlug}`,
			keywords: 'popout pop out browser window floating vnc rfb',
			icon: 'external',
			run: () => {
				void desktopPopOutBrowser(activeSlug);
			}
		},
		{
			id: 'desk:auto-forward',
			group: 'Actions',
			title: autoForward ? 'Disable auto-forward tunnels' : 'Enable auto-forward tunnels',
			subtitle: activeSlug,
			keywords: 'toggle auto forward tunnels ports localhost',
			icon: 'sliders',
			run: async () => {
				try {
					await desktopSetAutoForward(activeSlug, !autoForward);
					toast.success(autoForward ? 'Auto-forward disabled' : 'Auto-forward enabled');
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Could not update tunnels');
				}
			}
		},
		{
			id: 'desk:editor-code',
			group: 'Actions',
			title: 'Open in VS Code',
			subtitle: activeSlug,
			keywords: 'editor vscode vs code ssh remote',
			icon: 'code',
			run: async () => {
				try {
					const res = await desktopOpenEditor(activeSlug, 'code');
					toast.success(`Opened ${res.machine} in ${res.label}`);
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Could not open VS Code');
				}
			}
		},
		{
			id: 'desk:editor-cursor',
			group: 'Actions',
			title: 'Open in Cursor',
			subtitle: activeSlug,
			keywords: 'editor cursor ssh remote',
			icon: 'code',
			searchOnly: true,
			run: async () => {
				try {
					const res = await desktopOpenEditor(activeSlug, 'cursor');
					toast.success(`Opened ${res.machine} in ${res.label}`);
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Could not open Cursor');
				}
			}
		},
		{
			id: 'desk:editor-zed',
			group: 'Actions',
			title: 'Open in Zed',
			subtitle: activeSlug,
			keywords: 'editor zed ssh remote',
			icon: 'code',
			searchOnly: true,
			run: async () => {
				try {
					const res = await desktopOpenEditor(activeSlug, 'zed');
					toast.success(`Opened ${res.machine} in ${res.label}`);
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Could not open Zed');
				}
			}
		}
	);

	return actions;
}

function buildDesktopMachineOverviewExtension(slug: string): WorkspaceMachineOverviewExtension | null {
	if (!slug) return null;
	const tunnelsSnap = stateSnapshot.tunnels;
	const autoForwardEnabled = tunnelsSnap?.machines?.[slug]?.auto_forward_enabled ?? true;
	const forwards: HostTunnelForward[] = autoForwardEnabled
		? (tunnelsSnap?.forwards ?? [])
				.filter((f) => f.machine === slug)
				.map((f) => ({
					machine: f.machine,
					remotePort: f.guest_port,
					localPort: f.laptop_port,
					label: f.process || undefined,
					process: f.process || undefined,
					url: f.url || undefined
				}))
		: [];
	const reverses: HostTunnelReverse[] = (tunnelsSnap?.reverses ?? [])
		.filter((r) => r.machine === slug)
		.map((r) => ({
			machine: r.machine,
			localPort: r.laptop_port,
			remotePort: r.machine_port
		}));
	const bridgeSnap = stateSnapshot.bridges[slug];

	return {
		tunnels: {
			autoForwardEnabled,
			forwards,
			reverses
		},
		bridge: {
			active: Boolean(bridgeSnap?.active),
			state: bridgeSnap?.state ?? (bridgeSnap?.active ? 'active' : 'inactive'),
			allow: bridgeSnap?.allow ?? [],
			...(bridgeSnap?.error ? { error: bridgeSnap.error } : {})
		},
		refresh: refreshMachineOverview,
		setAutoForward: desktopSetAutoForward,
		addReverse: addMachineReverse,
		removeReverse: desktopDeleteReverse,
		startBridge: startMachineBridge,
		stopBridge: stopMachineBridge
	};
}

function bindDesktopLifecycle(ctx: WorkspaceHostLifecycleContext): () => void {
	const bridge = getDesktopBridge();
	if (!bridge) return () => {};

	const closeBrowserInspector = ctx.closeBrowserInspector ?? null;
	activeCloseBrowserInspector = closeBrowserInspector;

	const unbindMenu = bridge.onMenuAction((action) => {
		switch (action) {
			case 'new-thread':
				ctx.startDraftThread();
				break;
			case 'toggle-rail':
				ctx.toggleRail();
				break;
			case 'open-palette':
				ctx.togglePalette();
				break;
			case 'open-preview':
				ctx.toggleInspector('preview');
				break;
			case 'open-browser':
				ctx.toggleInspector('browser');
				break;
			case 'open-machine':
				ctx.toggleInspector('machine');
				break;
			case 'popout-browser': {
				const activeSlug = ctx.getActiveMachineSlug();
				if (activeSlug) void desktopPopOutBrowser(activeSlug);
				break;
			}
			case 'toggle-theme':
				setTheme(theme.resolved === 'dark' ? 'light' : 'dark');
				break;
			case 'open-updates':
				getDesktopUpdatesExtension()?.openDialog();
				break;
			case 'switch-machine-1':
			case 'switch-machine-2':
			case 'switch-machine-3':
			case 'switch-machine-4': {
				const idx = Number(action.slice(-1)) - 1;
				const target = ctx.getMachines()[idx];
				if (target) void ctx.selectMachine(target.slug);
				break;
			}
		}
	});

	const unbindFocus = bridge.onFocusTarget((target) => {
		if (target.threadId && target.machine) {
			void ctx.selectThread(target.machine, target.threadId);
			return;
		}
		if (target.askId && target.machine) {
			void ctx.openMachineAccess(target.machine);
			return;
		}
		if (target.machine) {
			void ctx.selectMachine(target.machine);
		}
		const insp = normalizeInspectorMode(target.inspector);
		if (insp) {
			ctx.openInspector(insp);
		}
	});

	const unbindBeforeClose = bridge.onBeforeClose
		? bridge.onBeforeClose(() => ctx.flushState?.())
		: () => {};

	return () => {
		if (activeCloseBrowserInspector === closeBrowserInspector) {
			activeCloseBrowserInspector = null;
		}
		unbindMenu();
		unbindFocus();
		unbindBeforeClose();
	};
}

export function createDesktopHost(): WorkspaceHost {
	const capabilities: WorkspaceHostCapabilities = Object.freeze({
		localPreview: true,
		browserPopout: true,
		nativeTunnels: true,
		chromeBridge: true,
		externalLinks: true,
		macTitlebar: isMacDesktop()
	});

	const host: WorkspaceHost = {
		kind: 'desktop',
		previewTarget: 'local',
		capabilities,
		transport: {
			initialMode: () => 'local',
			workspaceStateSyncEnabled: () => isDesktopWorkspaceStateSyncEnabled(),
			usesCloudMachineReachability: () => isDesktopCloud(),
			auth: {
				async initAuth() {
					const res = await desktopGetHealth();
					return Boolean(res.ok && stateSnapshot.health?.authenticated);
				},
				async signedInEmail() {
					if (!stateSnapshot.health) {
						await desktopGetHealth().catch(() => {});
					}
					const user = stateSnapshot.health?.user;
					return user?.email || user?.handle || user?.github_login || undefined;
				},
				async signIn(opts) {
					await desktopLogin(opts);
				},
				async signOut() {
					await desktopLogout();
				},
				needsSignIn() {
					return Boolean(stateSnapshot.health && stateSnapshot.health.authenticated === false);
				}
			},
			api: {
				machineRequest: desktopWorkspaceRequest,
				getHealth: desktopGetHealth,
				getFleet: (signal) => desktopGetFleet(signal),
				async refreshWorkspace(signal) {
					const [fleet, threads] = await Promise.all([
						desktopGetFleet(signal),
						desktopListThreads(undefined, signal)
					]);
					return { ok: true, machines: fleet.machines, threads: threads.threads };
				},
				createMachine: desktopCreateMachine,
				runLifecycle: desktopRunLifecycle,
				restartMachine: desktopRestartMachine,
				changeMachineSize: desktopChangeMachineSize,
				async listThreads(params, signal) {
					const res = await desktopListThreads(params, signal);
					notifyWorkspaceReadyOnce(cachedMachines.length, res.threads.length);
					return res;
				},
				createThread: desktopCreateThread,
				getThread: desktopGetThread,
				getCommands: desktopGetCommands,
				getAgents: desktopGetAgents,
				getAgentRelay: desktopGetAgentRelay,
				searchFiles: desktopSearchFiles,
				fetchFsRawBlob: desktopFetchFsRawBlob,
				fetchAttachmentBlob: desktopFetchAttachmentBlob,
				listThreadCheckpoints: desktopListCheckpoints,
				getBrowserTabs: desktopGetBrowserTabs,
				getTerminals: desktopGetTerminals,
				getGovernance: desktopGetGovernance,
				decideApproval: desktopDecideApproval,
				getMachineMCPs: desktopGetMachineMCPs,
				getPreferences: desktopGetPreferences,
				getWorkspaceState: desktopGetWorkspaceState,
				putWorkspaceState: (baseRevision, state) => desktopPutWorkspaceState(baseRevision, state),
				listWorkspaceThreadIndex: desktopListWorkspaceThreadIndex,
				putWorkspaceThreadIndex: desktopPutWorkspaceThreadIndex,
				searchAllThreads: desktopSearchAllThreads,
				fetchThreadDigests: desktopFetchThreadDigests,
				findThreadsByDescription: desktopFindThreadsByDescription,
				getArchivedThread: desktopGetArchivedThread,
				getArchiveIndex: desktopGetArchiveIndex,
				ptyWsUrl: desktopPtyWsUrl,
				browserWsUrl: desktopBrowserWsUrl,
				connectEvents: desktopConnectEvents
			},
			controlPlane: {
				// The demo and local mode have no repose account.
				available: () => isDesktopCloud() && stateSnapshot.health?.authenticated !== false,
				request: desktopControlPlaneRequest
			}
		},

		isRemoteMachineReachable(machine) {
			if (!machine) return true;
			const m = machine as Partial<Machine>;
			if (m.state === 'stopped' || m.state === 'destroyed') return false;
			if (m.resting) return false;
			return true;
		},

		async resolvePreview(machine, port, path) {
			if (stateSnapshot.tunnels === null && isDesktop()) {
				await desktopRefreshTunnels().catch(() => null);
			}
			const baseUrl = resolveLocalUrlForPort(machine, port);
			return {
				url: appendPreviewPath(baseUrl, path),
				expires: false
			};
		},

		openExternal(url) {
			return desktopOpenExternal(url).then(() => undefined);
		},

		handleMarkdownLink(url, event, actions) {
			return handleLocalhostMarkdownLink(this, url, event, actions);
		},

		getPaletteActions: buildDesktopPaletteActions,

		popOutBrowser(machine) {
			return desktopPopOutBrowser(machine).then(() => undefined);
		},

		getMachineOverviewExtension: buildDesktopMachineOverviewExtension,

		getPopoutTarget() {
			return desktopPopoutTarget();
		},

		getDesktopUpdates: getDesktopUpdatesExtension,

		subscribe(listener) {
			const wrapped = () => listener();
			listeners.add(wrapped);
			return () => {
				listeners.delete(wrapped);
			};
		},

		bindLifecycle: bindDesktopLifecycle
	};

	return host;
}

export function registerDesktopHostIfPresent(): WorkspaceHost | null {
	if (!isDesktop()) return null;
	const host = createDesktopHost();
	registerWorkspaceHost(host);
	return host;
}

registerDesktopHostIfPresent();
