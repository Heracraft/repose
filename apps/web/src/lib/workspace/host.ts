import { setApiRelay, type ApiRelay } from '$lib/api/relay';
import type {
	GetWorkspaceStateResult,
	ProjectWorkspaceThreads,
	PutWorkspaceStateResult,
	SizeClass,
	WorkspaceThreadIndexEntry
} from '$lib/api/types';
import type { EventStreamHandle, EventStreamHandlers } from './api';
import type {
	AgentKind,
	AgentOption,
	AgentRelayResponse,
	ApprovalDecisionRequest,
	ApprovalDecisionResponse,
	BrowserTabsResponse,
	CreateMachineRequest,
	CreateThreadRequest,
	HealthResponse,
	InspectorMode,
	LifecycleAction,
	Machine,
	MachineGovernance,
	MachineInspectorTab,
	MachinePreferences,
	MCPListResponse,
	SlashCommandOption,
	TerminalWindow,
	ThreadCheckpointsResponse,
	ThreadDetail,
	FindThreadsRequest,
	FindThreadsResponse,
	ThreadDigest,
	ThreadSearchResponse,
	ThreadSearchScope,
	ThreadSummary,
	FleetResponse
} from './types';

export type WorkspaceHostKind = 'web' | 'desktop';
export type WorkspacePreviewTargetMode = 'token' | 'local';

export interface WorkspaceHostCapabilities {
	readonly localPreview: boolean;
	readonly browserPopout: boolean;
	readonly nativeTunnels: boolean;
	readonly chromeBridge: boolean;
	readonly externalLinks: boolean;
	readonly macTitlebar: boolean;
}

export interface ResolvedPreview {
	url: string;
	expires: boolean;
	expiresAt?: string;
}

export type PortPreviewOpener = (
	port: number,
	opts?: { path?: string; userPicked?: boolean }
) => void;

export interface MarkdownLinkActions {
	openPortPreview?: PortPreviewOpener;
}

export interface WorkspacePopoutTarget {
	kind: 'browser';
	machine: string;
}

export type WorkspacePaletteGroup =
	| 'Files'
	| 'Machines'
	| 'Threads'
	| 'Previews'
	| 'Actions'
	| 'Access';

export interface WorkspacePaletteContext {
	activeMachineSlug: string;
	activeMachine?: Machine;
	openMachineTab: (tab: MachineInspectorTab) => void;
	openPortPreview: PortPreviewOpener;
}

export interface WorkspacePaletteAction {
	id: string;
	group: WorkspacePaletteGroup;
	title: string;
	subtitle?: string;
	meta?: string;
	keywords?: string;
	shortcut?: string;
	tone?: 'warn' | 'ice' | 'paused' | 'stopped' | 'busy' | 'idle' | 'err' | 'none';
	icon?: string;
	searchOnly?: boolean;
	run: () => void | Promise<void>;
}

export interface HostTunnelForward {
	machine?: string;
	localPort: number;
	remotePort: number;
	label?: string;
	process?: string;
	url?: string;
}

export interface HostTunnelReverse {
	machine: string;
	localPort: number;
	remotePort: number;
}

export interface HostTunnelSnapshot {
	autoForwardEnabled: boolean;
	forwards: HostTunnelForward[];
	reverses: HostTunnelReverse[];
}

export type HostChromeBridgeState =
	| 'inactive'
	| 'starting'
	| 'waiting_chrome_approval'
	| 'active'
	| 'error';

export interface HostChromeBridgeSnapshot {
	active: boolean;
	state?: HostChromeBridgeState;
	allow: string[];
	error?: string;
}

export interface WorkspaceMachineOverviewExtension {
	tunnels?: HostTunnelSnapshot;
	bridge?: HostChromeBridgeSnapshot;
	refresh?: (slug: string) => Promise<void>;
	setAutoForward?: (slug: string, enabled: boolean) => Promise<void>;
	addReverse?: (slug: string, localPort: number, remotePort: number) => Promise<void>;
	removeReverse?: (slug: string, port: number) => Promise<void>;
	startBridge?: (slug: string, allow: string[]) => Promise<void>;
	stopBridge?: (slug: string) => Promise<void>;
}

export type HostUpdateChannel = 'stable' | 'nightly';

export type HostUpdatePhase =
	| 'idle'
	| 'checking'
	| 'available'
	| 'downloading'
	| 'ready'
	| 'up-to-date'
	| 'error';

export type HostInstallMode =
	| 'portable'
	| 'pacman'
	| 'apt'
	| 'rpm'
	| 'homebrew'
	| 'dmg'
	| 'unknown';

export interface HostInstalledVersion {
	version: string;
	/** Starts on the next launch. */
	current: boolean;
	/** The build the app falls back to. */
	previous: boolean;
}

/** The host app's own version and update state. Every optional field may be absent on an older shell. */
export interface HostDesktopUpdateStatus {
	phase: HostUpdatePhase;
	channel: HostUpdateChannel;
	currentVersion: string;
	latestVersion?: string;
	releaseUrl?: string;
	installMode: HostInstallMode | (string & {});
	/** The app downloads and installs the update itself. */
	selfUpdatable: boolean;
	/** The exact command for a package-managed install. */
	upgradeHint?: string;
	progressPct?: number;
	/** The code and step in one string, for diagnostics. The UI words come from `errorCode`. */
	error?: string;
	/** `install`: the download arrived and the machine could not put it in place. */
	errorCode?: 'network' | 'verification' | 'install' | 'failed';
	/** Where the update stopped. */
	errorStep?: 'check' | 'download' | 'verify' | 'extract' | 'swap' | 'handoff';
	checkedAt?: number;
	publishedAt?: string;
	assetSize?: number;
	previousVersion?: string;
	installedVersions?: HostInstalledVersion[];
	/** The version automatic updates leave alone. */
	skippedVersion?: string;
	skippedReason?: 'crash' | 'manual';
	daemonVersion?: string;
}

export interface WorkspaceDesktopUpdatesExtension {
	/** `null` until the host has reported once. */
	readonly status: HostDesktopUpdateStatus | null;
	readonly dialogOpen: boolean;
	openDialog(): void;
	closeDialog(): void;
	check(): Promise<void>;
	/** Restarts the app into the downloaded update. */
	apply(): Promise<void>;
	setChannel(channel: HostUpdateChannel): Promise<void>;
	/** Restarts the app on another installed version. */
	switchVersion(version: string): Promise<void>;
	/** Resolves `true` once the diagnostics are on the clipboard. */
	copyDiagnostics(): Promise<boolean>;
	openReleaseNotes(): void;
}

export interface WorkspaceHostAuthAdapter {
	initAuth(): Promise<boolean>;
	signedInEmail(): Promise<string | undefined>;
	signIn(opts?: { signal?: AbortSignal }): Promise<void>;
	signOut(): Promise<void>;
	needsSignIn?(): boolean;
}

export interface WorkspaceHostApiAdapter {
	machineRequest?<T>(machine: string, path: string, init?: RequestInit): Promise<T>;
	getHealth?(signal?: AbortSignal): Promise<HealthResponse>;
	getFleet?(signal?: AbortSignal, opts?: { passive?: boolean }): Promise<FleetResponse>;
	refreshWorkspace?(
		signal?: AbortSignal
	): Promise<{ ok: boolean; machines?: Machine[]; threads?: ThreadSummary[] }>;
	createMachine?(body: CreateMachineRequest): Promise<{ machine: Machine }>;
	runLifecycle?(
		machine: string,
		action: LifecycleAction,
		keepAwake?: boolean
	): Promise<{ machine: Machine }>;
	restartMachine?(machine: string): Promise<{ machine: Machine }>;
	changeMachineSize?(machine: string, size: SizeClass): Promise<{ machine: Machine }>;
	listThreads?(
		params?: { machine?: string; status?: string },
		signal?: AbortSignal
	): Promise<{ threads: ThreadSummary[]; queried_machines?: string[] }>;
	createThread?(machine: string, body: CreateThreadRequest): Promise<{ thread: ThreadDetail }>;
	getThread?(
		machine: string,
		threadId: string,
		signal?: AbortSignal,
		/** Query of the light view (docs/interfaces/workspace-thread-open.md). */
		query?: string
	): Promise<{ thread: ThreadDetail }>;
	getCommands?(
		machine: string,
		worktree?: string,
		agent?: AgentKind
	): Promise<{ commands: SlashCommandOption[] }>;
	getAgents?(machine: string, signal?: AbortSignal): Promise<{ agents: AgentOption[] }>;
	getAgentRelay?(machine: string, signal?: AbortSignal): Promise<AgentRelayResponse>;
	searchFiles?(
		machine: string,
		params?: { q?: string; worktree?: string; limit?: number },
		signal?: AbortSignal
	): Promise<{ files: string[] }>;
	fetchFsRawBlob?(
		machine: string,
		path: string,
		opts?: { download?: boolean; worktree?: string; ifNoneMatch?: string; signal?: AbortSignal }
	): Promise<{ blob: Blob; contentType: string; etag?: string; notModified?: boolean }>;
	fetchAttachmentBlob?(
		machine: string,
		attachmentUrl: string,
		opts?: { signal?: AbortSignal }
	): Promise<{ blob: Blob; contentType: string; filename?: string }>;
	listThreadCheckpoints?(
		machine: string,
		threadId: string,
		signal?: AbortSignal
	): Promise<ThreadCheckpointsResponse>;
	getBrowserTabs?(machine: string, signal?: AbortSignal): Promise<BrowserTabsResponse>;
	getTerminals?(machine: string, signal?: AbortSignal): Promise<{ windows: TerminalWindow[] }>;
	getGovernance?(machine: string, signal?: AbortSignal): Promise<MachineGovernance>;
	decideApproval?(
		machine: string,
		approvalId: string,
		body: ApprovalDecisionRequest
	): Promise<ApprovalDecisionResponse>;
	getMachineMCPs?(machine: string, signal?: AbortSignal): Promise<MCPListResponse>;
	getPreferences?(machine: string, signal?: AbortSignal): Promise<MachinePreferences>;
	getWorkspaceState?<TState = unknown>(opts?: {
		ifNoneMatch?: string;
		passive?: boolean;
	}): Promise<GetWorkspaceStateResult<TState> | null>;
	putWorkspaceState?<TState = unknown>(
		baseRevision: number,
		state: TState,
		opts?: { keepalive?: boolean; passive?: boolean }
	): Promise<PutWorkspaceStateResult<TState> | null>;
	/**
	 * The saved thread index of each machine (DECISIONS I-2609), or null where
	 * this host has no account to sync with.
	 */
	listWorkspaceThreadIndex?(): Promise<ProjectWorkspaceThreads[] | null>;
	putWorkspaceThreadIndex?(
		machine: string,
		threads: WorkspaceThreadIndexEntry[]
	): Promise<ProjectWorkspaceThreads | null>;
	/**
	 * Unified Desktop search across live running machines and the local bbolt
	 * thread archive (DECISIONS I-2766). Returns null on older daemons.
	 */
	searchAllThreads?(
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
	): Promise<ThreadSearchResponse | null>;
	/**
	 * What the threads were about, on one machine or, with none named, on every
	 * machine, saved threads of resting ones included. Null on older daemons.
	 */
	fetchThreadDigests?(
		machine?: string,
		signal?: AbortSignal
	): Promise<{ digests: ThreadDigest[] } | null>;
	/**
	 * Has an awake machine read the description, `machine` first. It may go on
	 * to any other awake machine, and wakes none. Null on older daemons.
	 */
	findThreadsByDescription?(
		req: FindThreadsRequest,
		opts?: { machine?: string; signal?: AbortSignal; timeoutMs?: number }
	): Promise<FindThreadsResponse | null>;
	/** Reads a full archived ThreadDetail for read-only viewing of stopped/resting threads. */
	getArchivedThread?(
		machine: string,
		threadId: string,
		signal?: AbortSignal
	): Promise<{ thread: ThreadDetail } | null>;
	/** Returns thread_id -> updated_at_ms for threads archived locally for one machine. */
	getArchiveIndex?(
		machine: string,
		signal?: AbortSignal
	): Promise<Record<string, number> | null>;
	ptyWsUrl?(machine: string, windowId: string, cols: number, rows: number): string;
	preparePtyWsUrl?(
		machine: string,
		windowId: string,
		cols: number,
		rows: number
	): Promise<string>;
	browserWsUrl?(machine: string): string;
	connectEvents?(handlers: EventStreamHandlers, opts?: { machine?: string }): EventStreamHandle;
}

/**
 * The account's control plane, for a host that holds the login itself
 * (DECISIONS I-2624). With it the New machine dialog is the dashboard's form
 * in that host too: same fields, same refusals.
 */
export interface WorkspaceHostControlPlane {
	/** Whether the host has a repose account to ask (Desktop on the cloud, signed in). */
	available(): boolean;
	/** Sends one request of the dashboard client (`$lib/api/client`) and resolves the api's answer. */
	request: ApiRelay;
}

export interface WorkspaceHostTransport {
	initialMode?: () => 'local' | 'hosted' | null;
	workspaceStateSyncEnabled?: () => boolean;
	usesCloudMachineReachability?: () => boolean;
	auth?: WorkspaceHostAuthAdapter;
	api?: WorkspaceHostApiAdapter;
	controlPlane?: WorkspaceHostControlPlane;
}

export interface WorkspaceHostLifecycleContext {
	startDraftThread: () => void;
	toggleRail: () => void;
	togglePalette: () => void;
	toggleInspector: (mode: InspectorMode) => void;
	openInspector: (mode: InspectorMode) => void;
	closeBrowserInspector?: (machine: string) => void;
	selectMachine: (slug: string) => Promise<void>;
	selectThread: (machine: string, threadId: string) => Promise<void>;
	openMachineAccess: (slug: string) => Promise<void>;
	openPortPreview: PortPreviewOpener;
	getMachines: () => readonly Machine[];
	getActiveMachineSlug: () => string;
	flushState?: () => Promise<void>;
}

export interface WorkspaceHost {
	readonly kind: WorkspaceHostKind;
	readonly previewTarget: WorkspacePreviewTargetMode;
	readonly capabilities: WorkspaceHostCapabilities;
	readonly transport: WorkspaceHostTransport | null;

	isRemoteMachineReachable(
		machine: Pick<Machine, 'is_local'> | null | undefined,
		healthMode: 'local' | 'hosted' | undefined
	): boolean;

	resolvePreview(machine: string, port: number, path?: string): Promise<ResolvedPreview>;

	openExternal(url: string): void | Promise<void>;

	handleMarkdownLink(
		url: string,
		event: Pick<MouseEvent, 'metaKey' | 'ctrlKey'>,
		actions?: MarkdownLinkActions
	): boolean;

	getPaletteActions(ctx: WorkspacePaletteContext): WorkspacePaletteAction[];

	popOutBrowser(machine: string): void | Promise<void>;

	getMachineOverviewExtension(slug: string): WorkspaceMachineOverviewExtension | null;

	getPopoutTarget(): WorkspacePopoutTarget | null;

	/** The host app's own updates and versions. Absent or `null` on hosts that are not an installed app. */
	getDesktopUpdates?(): WorkspaceDesktopUpdatesExtension | null;

	subscribe?(listener: () => void): () => void;

	bindLifecycle?(ctx: WorkspaceHostLifecycleContext): () => void;
}

export const DEFAULT_HOSTED_WEB_ORIGIN = 'https://repose.run';

/**
 * Resolves a hosted dashboard path (e.g. `/projects`, `/connectors`) to an absolute
 * web URL so desktop and standalone local hosts can open it in the system browser
 * without navigating the SPA to a nonexistent local route.
 */
export function hostedDashboardUrl(path: string, apiUrl?: string): string {
	const cleanPath = path.startsWith('/') ? path : `/${path}`;
	let origin = DEFAULT_HOSTED_WEB_ORIGIN;
	if (apiUrl) {
		try {
			const parsed = new URL(apiUrl);
			if (
				(parsed.protocol === 'https:' || parsed.protocol === 'http:') &&
				parsed.hostname.startsWith('api.') &&
				parsed.hostname.length > 4
			) {
				origin = `${parsed.protocol}//${parsed.hostname.slice(4)}${parsed.port ? `:${parsed.port}` : ''}`;
			}
		} catch {
			// Fall back to default hosted web origin.
		}
	}
	return `${origin}${cleanPath}`;
}

/**
 * Sanitizes an optional relative path, query, or hash suffix for preview URLs.
 * Rejects protocol-relative and absolute-scheme strings so previews stay on the target origin.
 */
export function normalizePreviewPath(rawPath?: string): string {
	if (!rawPath) return '';
	const trimmed = rawPath.trim();
	if (!trimmed || trimmed === '/') return '';
	if (/^\/\//.test(trimmed) || /^[a-z][a-z0-9+.-]*:/i.test(trimmed)) {
		return '';
	}
	if (trimmed.startsWith('/') || trimmed.startsWith('?') || trimmed.startsWith('#')) {
		return trimmed;
	}
	return `/${trimmed}`;
}

/**
 * Joins a normalized path/query/hash suffix onto a preview base URL without duplicating slashes.
 */
export function appendPreviewPath(baseUrl: string, rawPath?: string): string {
	const suffix = normalizePreviewPath(rawPath);
	if (!suffix) return baseUrl;
	if (suffix.startsWith('?') || suffix.startsWith('#')) {
		return baseUrl.endsWith('/') ? `${baseUrl}${suffix}` : `${baseUrl}/${suffix}`;
	}
	const cleanBase = baseUrl.endsWith('/') ? baseUrl.slice(0, -1) : baseUrl;
	return `${cleanBase}${suffix}`;
}

/**
 * Parses `http(s)://localhost:<port>[/path][?query][#hash]` (plus `127.0.0.1` and `[::1]`)
 * into a port and optional normalized path suffix.
 */
export function parseLocalhostPreviewUrl(
	rawUrl: string
): { port: number; path: string } | null {
	if (!rawUrl) return null;
	let parsed: URL;
	try {
		parsed = new URL(rawUrl.trim());
	} catch {
		return null;
	}
	if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
		return null;
	}
	const host = parsed.hostname.toLowerCase();
	if (host !== 'localhost' && host !== '127.0.0.1' && host !== '[::1]' && host !== '::1') {
		return null;
	}
	if (!parsed.port) return null;
	const port = Number(parsed.port);
	if (!Number.isInteger(port) || port < 1 || port > 65535) {
		return null;
	}
	const rawSuffix = `${parsed.pathname}${parsed.search}${parsed.hash}`;
	return {
		port,
		path: normalizePreviewPath(rawSuffix)
	};
}

/**
 * Shared link handler for hosts with `previewTarget === 'local'`:
 * - Plain click on `localhost:<port>[/path]` opens inside the split PreviewInspector.
 * - Cmd/Ctrl+click on `localhost:<port>[/path]` opens in the OS browser via `openExternal`.
 * - Any other `http(s)://` link opens via `openExternal` when `capabilities.externalLinks` is true.
 */
export function handleLocalhostMarkdownLink(
	host: Pick<WorkspaceHost, 'kind' | 'capabilities' | 'openExternal'>,
	url: string,
	event: Pick<MouseEvent, 'metaKey' | 'ctrlKey'>,
	actions?: MarkdownLinkActions
): boolean {
	const localTarget = parseLocalhostPreviewUrl(url);
	if (localTarget) {
		if (event.metaKey || event.ctrlKey || !actions?.openPortPreview) {
			void host.openExternal(url);
			return true;
		}
		actions.openPortPreview(localTarget.port, {
			path: localTarget.path || undefined,
			userPicked: true
		});
		return true;
	}
	if ((host.capabilities.externalLinks || host.kind === 'desktop') && /^https?:\/\//i.test(url)) {
		void host.openExternal(url);
		return true;
	}
	return false;
}

const WEB_CAPABILITIES: WorkspaceHostCapabilities = Object.freeze({
	localPreview: false,
	browserPopout: false,
	nativeTunnels: false,
	chromeBridge: false,
	externalLinks: false,
	macTitlebar: false
});

export const webHost: WorkspaceHost = {
	kind: 'web',
	previewTarget: 'token',
	capabilities: WEB_CAPABILITIES,
	transport: null,

	isRemoteMachineReachable(machine, healthMode) {
		if (!machine) return true;
		if (machine.is_local) return true;
		return healthMode !== 'local';
	},

	async resolvePreview(machine, port, path) {
		const { mintPreview } = await import('./api');
		const res = await mintPreview(machine, port);
		return {
			url: appendPreviewPath(res.url, path),
			expires: true,
			expiresAt: res.expires_at
		};
	},

	openExternal(url) {
		if (typeof window !== 'undefined' && typeof window.open === 'function') {
			window.open(url, '_blank', 'noopener,noreferrer');
		}
	},

	handleMarkdownLink(url, event, actions) {
		if (this.previewTarget === 'local') {
			return handleLocalhostMarkdownLink(this, url, event, actions);
		}
		const localTarget = parseLocalhostPreviewUrl(url);
		if (localTarget && !event.metaKey && !event.ctrlKey && actions?.openPortPreview) {
			actions.openPortPreview(localTarget.port, {
				path: localTarget.path || undefined,
				userPicked: true
			});
			return true;
		}
		return false;
	},

	getPaletteActions() {
		return [];
	},

	popOutBrowser() {
		// No-op on web.
	},

	getMachineOverviewExtension() {
		return null;
	},

	getPopoutTarget() {
		return null;
	},

	getDesktopUpdates() {
		return null;
	}
};

let activeHost: WorkspaceHost = webHost;
const hostSubscribers = new Set<() => void>();
let defaultPortPreviewOpener: PortPreviewOpener | undefined;

function notifyHostSubscribers(): void {
	for (const listener of hostSubscribers) {
		try {
			listener();
		} catch {
			// Isolate subscriber errors so registration never throws.
		}
	}
}

export function getWorkspaceHost(): WorkspaceHost {
	return activeHost;
}

export function registerWorkspaceHost(host: WorkspaceHost): void {
	activeHost = host;
	setApiRelay(host.transport?.controlPlane?.request ?? null);
	notifyHostSubscribers();
}

export function resetWorkspaceHost(): void {
	activeHost = webHost;
	setApiRelay(null);
	notifyHostSubscribers();
}

export function subscribeWorkspaceHost(listener: () => void): () => void {
	hostSubscribers.add(listener);
	let unsubInner = activeHost.subscribe?.(listener);
	const wrapped = () => {
		unsubInner?.();
		unsubInner = activeHost.subscribe?.(listener);
		listener();
	};
	hostSubscribers.delete(listener);
	hostSubscribers.add(wrapped);
	return () => {
		hostSubscribers.delete(wrapped);
		unsubInner?.();
	};
}

export function setWorkspacePortPreviewOpener(opener: PortPreviewOpener | null): void {
	defaultPortPreviewOpener = opener ?? undefined;
}

export function getWorkspacePortPreviewOpener(): PortPreviewOpener | undefined {
	return defaultPortPreviewOpener;
}

/**
 * Live facade delegating every read and call to the currently registered WorkspaceHost.
 */
export const workspaceHost: WorkspaceHost = {
	get kind() {
		return activeHost.kind;
	},
	get previewTarget() {
		return activeHost.previewTarget;
	},
	get capabilities() {
		return activeHost.capabilities;
	},
	get transport() {
		return activeHost.transport;
	},
	isRemoteMachineReachable(machine, healthMode) {
		return activeHost.isRemoteMachineReachable(machine, healthMode);
	},
	resolvePreview(machine, port, path) {
		return activeHost.resolvePreview(machine, port, path);
	},
	openExternal(url) {
		return activeHost.openExternal(url);
	},
	handleMarkdownLink(url, event, actions) {
		return activeHost.handleMarkdownLink(url, event, actions);
	},
	getPaletteActions(ctx) {
		return activeHost.getPaletteActions(ctx);
	},
	popOutBrowser(machine) {
		return activeHost.popOutBrowser(machine);
	},
	getMachineOverviewExtension(slug) {
		return activeHost.getMachineOverviewExtension(slug);
	},
	getPopoutTarget() {
		return activeHost.getPopoutTarget();
	},
	getDesktopUpdates() {
		return activeHost.getDesktopUpdates?.() ?? null;
	},
	subscribe(listener) {
		return subscribeWorkspaceHost(listener);
	},
	bindLifecycle(ctx) {
		return activeHost.bindLifecycle ? activeHost.bindLifecycle(ctx) : () => {};
	}
};
