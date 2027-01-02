import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type {
	GitState,
	Machine,
	MachineGovernance,
	MCPListResponse,
	PendingApproval,
	ThreadDetail,
	ThreadSummary
} from './types';
import {
	countActiveThreadsForMachine,
	deleteScheduleDescription,
	deleteSnapshotDescription,
	deleteThreadDescription,
	discardFileChangesDescription,
	removeMcpServerDescription,
	changeSizeDescription,
	restartMachineDescription,
	restoreSnapshotDescription,
	revokeConnectorGrantDescription,
	shutdownMachineDescription
} from './confirmCopy';

// jsdom does not implement HTMLDialogElement.prototype.showModal / close, ResizeObserver, or matchMedia.
if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

if (typeof globalThis.ResizeObserver === 'undefined') {
	globalThis.ResizeObserver = class {
		observe() {}
		unobserve() {}
		disconnect() {}
	};
}

if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
	Object.defineProperty(window, 'matchMedia', {
		writable: true,
		value: vi.fn((query: string) => ({
			matches: false,
			media: query,
			onchange: null,
			addListener: vi.fn(),
			removeListener: vi.fn(),
			addEventListener: vi.fn(),
			removeEventListener: vi.fn(),
			dispatchEvent: vi.fn()
		}))
	});
}

const storeRef = vi.hoisted(() => ({
	current: null as Record<string, unknown> | null
}));

const apiMocks = vi.hoisted(() => ({
	listThreadCheckpoints: vi.fn(async () => null),
	getCheckpointDiff: vi.fn(async () => null),
	getGitDiff: vi.fn(async () => ({
		path: 'src/app.ts',
		staged: false,
		binary: false,
		truncated: false,
		old_content: 'const a = 1;\n',
		new_content: 'const a = 2;\n',
		unified: ''
	})),
	downloadHostedAttachment: vi.fn(async () => {}),
	needsAttachmentHydration: vi.fn(() => true),
	getMachineMCPs: vi.fn<() => Promise<MCPListResponse>>(async () => ({
		machine: 'kanali',
		agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi'],
		available_secrets: [],
		servers: []
	})),
	upsertMachineMCP: vi.fn(),
	deleteMachineMCP: vi.fn<() => Promise<MCPListResponse>>(async () => ({
		machine: 'kanali',
		agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi'],
		available_secrets: [],
		servers: []
	})),
	getVoiceStatus: vi.fn(async () => ({ available: false, ready: false })),
	warmVoice: vi.fn(async () => null)
}));

vi.mock('$env/dynamic/public', () => ({ env: { PUBLIC_API_URL: 'https://api.repose.test/v1' } }));
vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get(_target, prop) {
				return storeRef.current?.[prop as string];
			},
			set(_target, prop, value) {
				if (storeRef.current) {
					storeRef.current[prop as string] = value;
				}
				return true;
			}
		}
	),
	formatModelName: (m?: string) => m ?? ''
}));

vi.mock('$lib/workspace/mode.svelte', () => ({
	workspaceMode: { isHosted: true, isLocal: false }
}));

vi.mock('$lib/billing.svelte', () => ({
	billingStore: { info: undefined, me: undefined, mode: 'unknown', refresh: async () => {} }
}));

vi.mock('$app/paths', () => ({
	resolve: (path: string) => path
}));

vi.mock('svelte-sonner', () => {
	const toastFn = Object.assign(vi.fn(), {
		success: vi.fn(),
		error: vi.fn(),
		message: vi.fn()
	});
	return { toast: toastFn };
});

vi.mock('$lib/workspace/api', () => ({
	...apiMocks,
	WorkspaceApiError: class extends Error {
		status = 500;
	}
}));

import AgentCanvas from './components/canvas/AgentCanvas.svelte';
import DiffInspector from './components/inspector/DiffInspector.svelte';
import MachineInspector from './components/inspector/MachineInspector.svelte';
import McpSetupSection from './components/inspector/McpSetupSection.svelte';
import LeftRail from './components/shell/LeftRail.svelte';
import MobileInboxView from './components/shell/MobileInboxView.svelte';
import TopHeader from './components/shell/TopHeader.svelte';
import { bindWorkspaceShortcuts } from './shortcuts';

const mockStore = $state({
	initialized: true,
	nowMs: Date.parse('2026-12-16T06:00:00Z'),
	machines: [] as Machine[],
	threads: [] as ThreadSummary[],
	queriedMachines: [] as string[],
	allPendingApprovals: [] as PendingApproval[],
	activePendingApprovals: [] as PendingApproval[],
	orphanApprovals: [] as PendingApproval[],
	activeMachineSlug: 'kanali' as string | undefined,
	activeMachine: undefined as Machine | undefined,
	activeThreadId: 'th-1' as string | undefined,
	activeThread: undefined as ThreadDetail | undefined,
	activeThreadSummary: undefined as ThreadSummary | undefined,
	activeWorktreePath: undefined as string | undefined,
	draftNewThread: false,
	loadingThread: false,
	wakingState: null as null | { slug: string; threadId?: string; threadTitle?: string; tier?: string; startedAt: number },
	wakeError: null as null | { slug: string; message: string; threadTitle?: string; tier?: string; isMemoryFull?: boolean },
	workspaceUnavailable: null as null | { slug: string; pendingBaseVersion?: string },
	restartingMachine: false,
	rewinding: false,
	refreshing: false,
	railOpen: true,
	railGroupMode: 'machine' as 'machine' | 'groups' | 'recent',
	sidebarOrgNonce: 0,
	goals: [],
	goalsSupported: false,
	goalsSupportedOn: vi.fn(() => false),
	goalFor: vi.fn(() => undefined),
	goalReveal: null,
	inspectorMode: null as null | 'machine' | 'preview' | 'browser' | 'diff',
	machineInspectorTab: 'overview' as 'overview' | 'access' | 'automations' | 'snapshots',
	mobileTab: 'chat' as 'inbox' | 'chat' | 'preview' | 'project',
	projectSwitcherOpen: false,
	newMachineModalOpen: false,
	paletteOpen: false,
	findInThreadOpen: false,
	findFocusNonce: 0,
	findMode: 'thread',
	findStepRequest: { direction: 1, nonce: 0 },
	findJumpTarget: null,
	chatFontSize: 14,
	composerDraft: '',
	composerAttachments: [] as unknown[],
	slashCommands: [] as { category: string; name: string }[],
	models: [] as unknown[],
	activeAgent: 'claude',
	activeModel: 'sonnet',
	activeEffort: 'medium',
	activeAccessMode: 'supervised',
	asideOpen: false,
	asideBusy: false,
	asideResponse: null as unknown,
	composerFocusNonce: 0,
	error: null as string | null,
	ports: [] as { port: number; title?: string; framework?: string; process?: string }[],
	terminals: [] as unknown[],
	runningShellCommand: () => undefined,
	agents: [] as { kind: string; label: string; installed: boolean }[],
	governance: undefined as MachineGovernance | undefined,
	gitBranches: undefined as { worktree?: string } | undefined,
	refreshGitBranches: vi.fn(async () => {}),
	gitState: undefined as GitState | undefined,
	selectedDiffPath: undefined as string | undefined,
	selectedCheckpointOrdinal: null as number | null,
	fsGitRefreshNonce: 0,
	currentModelOption: undefined as { effort_levels?: string[] } | undefined,
	brokenConnectorsCount: 0,
	needsYouCount: 0,
	notifyWhenAway: false,
	notifyChannelsConfigured: true,
	readSidebarOrg: vi.fn((fallback?: unknown) => fallback ?? { version: 1, groups: [], threadGroups: {}, pinned: [], workingSince: {} }),
	commitSidebarOrg: vi.fn(),
	isThreadCachedResting: vi.fn(() => false),
	isMachineCollapsed: vi.fn(() => false),
	setMachineCollapsed: vi.fn(),
	toggleMachineCollapsed: vi.fn(),
	isMachineWaking: vi.fn(() => false),
	wakingTierFor: vi.fn(() => undefined),
	isRegeneratingTitle: vi.fn(() => false),
	formatRemainingTtl: vi.fn(() => '2h'),
	runLifecycle: vi.fn(async () => {}),
	restartMachine: vi.fn(async () => {}),
	deleteThread: vi.fn(async () => {}),
	restoreSnapshot: vi.fn(async () => {}),
	deleteSnapshot: vi.fn(async () => {}),
	deleteTrigger: vi.fn(async () => {}),
	selectThread: vi.fn(async () => {}),
	selectMachine: vi.fn(async () => {}),
	startDraftThread: vi.fn(),
	openInspector: vi.fn(),
	toggleInspector: vi.fn(),
	openBrowser: vi.fn(),
	openMachineAccess: vi.fn(async () => {}),
	openFile: vi.fn(),
	openPortPreview: vi.fn(),
	openChanges: vi.fn(),
	openFindInThread: vi.fn(),
	closeTopOverlay: vi.fn(() => true),
	cancelTurn: vi.fn(async () => {}),
	recallLatestQueued: vi.fn(async () => false),
	cycleEffort: vi.fn(async () => null),
	adjustChatFontSize: vi.fn(() => 14),
	resetChatFontSize: vi.fn(() => 14),
	refreshAll: vi.fn(async () => {}),
	refreshCommandsForAgent: vi.fn(async () => {}),
	refreshGit: vi.fn(async () => {}),
	stageGitFiles: vi.fn(async () => {}),
	commitGitChanges: vi.fn(async () => ({ sha: 'abc1234' })),
	injectComposerContext: vi.fn(),
	selectNextPendingApproval: vi.fn(async () => {}),
	updateThreadSettings: vi.fn(async () => {}),
	settleThread: vi.fn(async () => {}),
	renameThread: vi.fn(async () => {}),
	regenerateThreadTitle: vi.fn(async () => {}),
	decideApproval: vi.fn(async () => {}),
	revokeGrant: vi.fn(async () => {}),
	fireTrigger: vi.fn(async () => {}),
	createTrigger: vi.fn(async () => {}),
	toggleTrigger: vi.fn(async () => {}),
	createSnapshot: vi.fn(async () => {}),
	setNotifyWhenAway: vi.fn(async () => {}),
	retryWake: vi.fn(async () => {}),
	cancelWakeView: vi.fn(),
	rewindThread: vi.fn(async () => null),
	forkThread: vi.fn(async () => {}),
	deleteQueuedMessage: vi.fn(async () => {}),
	sendMessage: vi.fn(async () => {}),
	attachToComposer: vi.fn(),
	focusComposer: vi.fn(),
	refreshActiveThread: vi.fn(async () => {}),
	rerunTurn: vi.fn(async () => {}),
	approvePlanAndBuild: vi.fn(async () => {}),
	createThread: vi.fn(async () => {})
});

storeRef.current = mockStore as unknown as Record<string, unknown>;

function makeMachine(overrides: Partial<Machine> = {}): Machine {
	return {
		slug: 'kanali',
		name: 'kanali',
		state: 'running',
		size: 'small',
		memory_mb: 4096,
		memory_used_mb: 1024,
		disk_gb: 40,
		disk_used_gb: 10,
		keep_awake: false,
		is_local: false,
		default_repo: '/home/dev/kanali',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 2,
		...overrides
	};
}

function makeThread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'th-1',
		machine: 'kanali',
		title: 'Fix auth middleware',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'supervised',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 2,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-16T05:55:00Z',
		...overrides
	};
}

function makeThreadDetail(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		...makeThread(),
		turns: [],
		queue: [],
		pending_approvals: [],
		...overrides
	};
}

function resetStore(): void {
	const m = makeMachine();
	const t1 = makeThread({ id: 'th-1', title: 'Fix auth middleware', status: 'working' });
	const t2 = makeThread({ id: 'th-2', title: 'Audit logs', status: 'needs_you' });
	const t3 = makeThread({ id: 'th-3', title: 'Old notes', status: 'idle' });
	mockStore.machines = [m];
	mockStore.threads = [t1, t2, t3];
	mockStore.allPendingApprovals = [];
	mockStore.activePendingApprovals = [];
	mockStore.orphanApprovals = [];
	mockStore.activeMachineSlug = m.slug;
	mockStore.activeMachine = m;
	mockStore.activeThreadId = t1.id;
	mockStore.activeThreadSummary = t1;
	mockStore.activeThread = makeThreadDetail({ id: t1.id, title: t1.title, status: t1.status });
	mockStore.draftNewThread = false;
	mockStore.workspaceUnavailable = null;
	mockStore.restartingMachine = false;
	mockStore.railOpen = true;
	mockStore.paletteOpen = false;
	mockStore.railGroupMode = 'machine';
	mockStore.machineInspectorTab = 'overview';
	mockStore.mobileTab = 'chat';
	mockStore.selectedDiffPath = 'src/app.ts';
	mockStore.selectedCheckpointOrdinal = null;
	mockStore.gitState = {
		active_worktree: '/home/dev/kanali',
		ahead: 0,
		behind: 0,
		worktrees: [{ path: '/home/dev/kanali', branch: 'main', name: 'main', is_primary: true, dirty_count: 2 }],
		files: [
			{ path: 'src/app.ts', status: 'M', staged: false, additions: 4, deletions: 1 },
			{ path: 'src/new.ts', status: 'U', staged: false, additions: 10, deletions: 0 }
		]
	};
	mockStore.governance = {
		machine: 'kanali',
		pending_approvals: [],
		connectors: [
			{
				id: 'grant-1',
				connector: 'github',
				kind: 'github',
				scope: 'repo:read:acme/app',
				available_scopes: [{ name: 'repo:read:acme/app', description: 'Read repository' }],
				status: 'live',
				health: 'ok',
				standing: false,
				expires_at: '2026-12-16T10:00:00Z'
			}
		],
		mcp_servers: [],
		webhooks: [],
		triggers: [
			{
				id: 'trig-1',
				name: 'Morning triage',
				kind: 'schedule',
				spec: 'daily 08:00 UTC',
				agent: 'claude',
				prompt: 'Review open issues',
				enabled: true
			}
		],
		trigger_runs: [],
		snapshots: [
			{
				id: 'snap-1',
				label: 'before-upgrade',
				kind: 'manual',
				size_mb: 512,
				created_at: '2026-12-16T05:00:00Z'
			}
		]
	};
}

async function flushAsync(): Promise<void> {
	await Promise.resolve();
	await Promise.resolve();
	flushSync();
}

function mountInHk<Props extends Record<string, unknown>>(
	Comp: Component<Props>,
	props?: Props
) {
	const target = document.createElement('div');
	target.className = 'hk ws-root';
	document.body.appendChild(target);
	const instance = mount(Comp, { target, props: (props ?? {}) as Props });
	flushSync();
	return {
		target,
		cleanup() {
			unmount(instance);
			target.remove();
		}
	};
}

describe('confirmCopy helpers', () => {
	it('counts only active unsettled threads for the matching machine', () => {
		const threads = [
			makeThread({ id: 'a', machine: 'kanali', status: 'working' }),
			makeThread({ id: 'b', machine: 'kanali', status: 'needs_you' }),
			makeThread({ id: 'c', machine: 'kanali', status: 'idle', waiting_background: true }),
			makeThread({ id: 'd', machine: 'kanali', status: 'idle' }),
			makeThread({ id: 'e', machine: 'kanali', status: 'working', settled: true }),
			makeThread({ id: 'f', machine: 'other', status: 'working' })
		];
		expect(countActiveThreadsForMachine(threads, 'kanali')).toBe(3);
		expect(countActiveThreadsForMachine(threads, 'other')).toBe(1);
		expect(countActiveThreadsForMachine(threads, 'empty')).toBe(0);
	});

	it('produces crisp stop-slop descriptions with zero em dashes', () => {
		const strings = [
			shutdownMachineDescription('kanali', 0),
			shutdownMachineDescription('kanali', 1),
			shutdownMachineDescription('kanali', 2),
			restartMachineDescription('kanali', 0),
			restartMachineDescription('kanali', 2),
			changeSizeDescription('kanali', true, 0),
			changeSizeDescription('kanali', true, 2),
			changeSizeDescription('kanali', false, 0),
			deleteThreadDescription('Fix auth'),
			deleteThreadDescription(''),
			restoreSnapshotDescription('kanali'),
			deleteSnapshotDescription('kanali'),
			deleteScheduleDescription('Morning triage'),
			discardFileChangesDescription('src/app.ts', false),
			discardFileChangesDescription('src/new.ts', true),
			revokeConnectorGrantDescription('github', 'kanali'),
			removeMcpServerDescription('linear')
		];
		for (const s of strings) {
			expect(s).not.toContain('—');
			expect(s).not.toContain('--');
		}
		expect(shutdownMachineDescription('kanali', 2)).toBe(
			'2 active threads on kanali will stop. kanali saves a snapshot before stopping.'
		);
		expect(restartMachineDescription('kanali', 2)).toBe(
			'2 active threads and running processes on kanali will stop without a snapshot.'
		);
		expect(changeSizeDescription('kanali', true, 1)).toBe(
			'kanali restarts at its new size. 1 active thread and running processes on it will stop. Your files stay.'
		);
		expect(changeSizeDescription('kanali', true, 0)).toBe(
			'kanali restarts at its new size. Running processes on it will stop. Your files stay.'
		);
		expect(changeSizeDescription('kanali', false, 1)).toBe(
			'kanali is off. It has its new size the next time it starts.'
		);
		expect(deleteThreadDescription('Fix auth')).toBe(
			'Removes "Fix auth" and its conversation history.'
		);
		expect(deleteThreadDescription('')).toBe(
			'Removes this thread and its conversation history.'
		);
	});
});

describe('Global keyboard shortcut suppression behind open <dialog>', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		resetStore();
	});

	afterEach(() => {
		document.body.innerHTML = '';
	});

	it('suppresses Escape, Alt+Y, Cmd+K, [, and Cmd+Shift+I while a native <dialog open> is active', () => {
		mockStore.activePendingApprovals = [
			{
				id: 'apr-1',
				machine: 'kanali',
				thread_id: 'th-1',
				kind: 'connector_grant',
				connector: 'github',
				scope: 'repo:read:acme/app',
				reason: 'Read repository metadata',
				status: 'pending',
				created_at: '2026-12-16T05:55:00Z'
			}
		];
		const onEscape = vi.fn(() => true);
		const unbind = bindWorkspaceShortcuts({ onEscape });
		const dialog = document.createElement('dialog');
		dialog.className = 'hk-dialog';
		dialog.open = true;
		document.body.appendChild(dialog);

		try {
			window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }));
			window.dispatchEvent(
				new KeyboardEvent('keydown', { key: 'y', code: 'KeyY', altKey: true, cancelable: true })
			);
			window.dispatchEvent(
				new KeyboardEvent('keydown', { key: 'k', code: 'KeyK', metaKey: true, cancelable: true })
			);
			window.dispatchEvent(new KeyboardEvent('keydown', { key: '[', cancelable: true }));
			window.dispatchEvent(
				new KeyboardEvent('keydown', {
					key: 'i',
					code: 'KeyI',
					metaKey: true,
					shiftKey: true,
					cancelable: true
				})
			);

			expect(onEscape).not.toHaveBeenCalled();
			expect(mockStore.closeTopOverlay).not.toHaveBeenCalled();
			expect(mockStore.cancelTurn).not.toHaveBeenCalled();
			expect(mockStore.decideApproval).not.toHaveBeenCalled();
			expect(mockStore.paletteOpen).toBe(false);
			expect(mockStore.railOpen).toBe(true);
			expect(mockStore.toggleInspector).not.toHaveBeenCalled();

			// Closing the dialog restores global shortcuts immediately.
			dialog.open = false;
			window.dispatchEvent(
				new KeyboardEvent('keydown', { key: 'k', code: 'KeyK', metaKey: true, cancelable: true })
			);
			expect(mockStore.paletteOpen).toBe(true);
		} finally {
			unbind();
			dialog.remove();
		}
	});
});

describe('Workspace destructive ConfirmDialog gating', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		resetStore();
	});

	afterEach(() => {
		document.body.innerHTML = '';
	});

	it('LeftRail gates Shut down behind ConfirmDialog, cancels cleanly, and leaves Pause/Freeze immediate', async () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			const openMachineMenu = () => {
				const btn = target.querySelector<HTMLButtonElement>('button[aria-label="kanali actions"]');
				expect(btn).not.toBeNull();
				btn!.click();
				flushSync();
			};

			// Freeze stays immediate (no confirm dialog).
			openMachineMenu();
			const freezeItem = [...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
				(b) => b.textContent?.trim() === 'Freeze'
			);
			expect(freezeItem).not.toBeNull();
			freezeItem!.click();
			await flushAsync();
			expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'freeze');
			expect(target.querySelector('dialog[open]')).toBeNull();

			// Pause stays immediate (no confirm dialog).
			vi.mocked(mockStore.runLifecycle).mockClear();
			openMachineMenu();
			const pauseItem = [...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
				(b) => b.textContent?.trim() === 'Pause'
			);
			expect(pauseItem).not.toBeNull();
			pauseItem!.click();
			await flushAsync();
			expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'pause');
			expect(target.querySelector('dialog[open]')).toBeNull();

			// Shut down opens ConfirmDialog and does NOT call runLifecycle yet.
			vi.mocked(mockStore.runLifecycle).mockClear();
			openMachineMenu();
			const shutdownItem = [...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
				(b) => b.textContent?.trim() === 'Shut down'
			);
			expect(shutdownItem).not.toBeNull();
			shutdownItem!.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-shutdown-machine"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Shut down kanali?');
			expect(dialog?.textContent).toContain('2 active threads on kanali will stop.');
			expect(mockStore.runLifecycle).not.toHaveBeenCalled();

			// Cancel dismisses without calling runLifecycle.
			const cancelBtn = dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-ghost');
			cancelBtn!.click();
			flushSync();
			expect(dialog?.open).toBe(false);
			expect(mockStore.runLifecycle).not.toHaveBeenCalled();

			// Re-open and confirm fires runLifecycle('kanali', 'stop').
			openMachineMenu();
			const shutdownItem2 = [...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
				(b) => b.textContent?.trim() === 'Shut down'
			);
			shutdownItem2!.click();
			flushSync();
			const dangerBtn = dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger');
			expect(dangerBtn?.textContent?.trim()).toBe('Shut down');
			dangerBtn!.click();
			await flushAsync();
			expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'stop');
		} finally {
			cleanup();
		}
	});

	it('LeftRail gates Delete thread behind ConfirmDialog and auto-dismisses when target disappears', async () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			const openFirstThreadMenu = () => {
				const btn = target.querySelector<HTMLButtonElement>('button[aria-label="Thread actions"]');
				expect(btn).not.toBeNull();
				btn!.click();
				flushSync();
			};

			openFirstThreadMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-thread"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Delete thread?');
			expect(dialog?.textContent).toContain('Fix auth middleware');
			expect(mockStore.deleteThread).not.toHaveBeenCalled();

			// Stale entity auto-dismiss: thread removed remotely closes dialog cleanly.
			mockStore.threads = mockStore.threads.filter((t) => t.id !== 'th-1');
			flushSync();
			expect(dialog?.open).toBe(false);

			// Restore threads, re-open, and confirm deletes the thread.
			resetStore();
			flushSync();
			openFirstThreadMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-1');

			// Machine stops remotely while Shut down dialog is open -> auto-dismisses.
			target.querySelector<HTMLButtonElement>('button[aria-label="kanali actions"]')!.click();
			flushSync();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Shut down')!
				.click();
			flushSync();
			const stopDialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-shutdown-machine"]'
			);
			expect(stopDialog?.open).toBe(true);
			mockStore.machines = [makeMachine({ state: 'stopped' })];
			flushSync();
			expect(stopDialog?.open).toBe(false);
		} finally {
			cleanup();
		}
	});

	it('MachineInspector gates Restart, Shut down, snapshot, schedule delete, and grant revoke behind ConfirmDialog', async () => {
		const { target, cleanup } = mountInHk(MachineInspector);
		try {
			const openPowerMenu = () => {
				const btn = target.querySelector<HTMLButtonElement>('button[aria-label="Machine actions"]');
				expect(btn).not.toBeNull();
				btn!.click();
				flushSync();
			};

			// Freeze stays immediate.
			const freezeBtn = [...target.querySelectorAll<HTMLButtonElement>('button')].find(
				(b) => b.textContent?.trim() === 'Freeze'
			);
			expect(freezeBtn).not.toBeNull();
			freezeBtn!.click();
			await flushAsync();
			expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'freeze', undefined);
			expect(target.querySelector('dialog[open]')).toBeNull();

			// Restart opens ConfirmDialog and warns about active threads + no snapshot.
			openPowerMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Restart')!
				.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-restart-machine"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Restart kanali?');
			expect(dialog?.textContent).toContain('2 active threads');
			expect(dialog?.textContent).toContain('without a snapshot');
			expect(mockStore.restartMachine).not.toHaveBeenCalled();

			// Cancel dismisses without restarting.
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-ghost')!.click();
			flushSync();
			expect(dialog?.open).toBe(false);
			expect(mockStore.restartMachine).not.toHaveBeenCalled();

			// Confirm calls restartMachine.
			openPowerMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Restart')!
				.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.restartMachine).toHaveBeenCalledWith('kanali');

			// Shut down uses ConfirmDialog (not inline confirm).
			vi.mocked(mockStore.runLifecycle).mockClear();
			openPowerMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Shut down')!
				.click();
			flushSync();
			const stopDialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-shutdown-machine"]'
			);
			expect(stopDialog?.open).toBe(true);
			expect(mockStore.runLifecycle).not.toHaveBeenCalled();
			stopDialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'stop', undefined);
		} finally {
			cleanup();
		}
	});

	it('MachineInspector gates snapshot restore/delete, schedule delete, and grant revoke + auto-dismisses stale targets', async () => {
		mockStore.machineInspectorTab = 'snapshots';
		const snapView = mountInHk(MachineInspector, { activeTab: 'snapshots' });
		try {
			const restoreBtn = [...snapView.target.querySelectorAll<HTMLButtonElement>('button')].find(
				(b) => b.textContent?.trim() === 'Restore'
			);
			restoreBtn!.click();
			flushSync();

			const restoreDialog = snapView.target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-restore-snapshot"]'
			);
			expect(restoreDialog?.open).toBe(true);
			expect(mockStore.restoreSnapshot).not.toHaveBeenCalled();

			// Snapshot disappears remotely -> dialog auto-dismisses.
			mockStore.governance = { ...mockStore.governance!, snapshots: [] };
			flushSync();
			expect(restoreDialog?.open).toBe(false);

			// Restore fixture, re-open, and confirm.
			resetStore();
			flushSync();
			[...snapView.target.querySelectorAll<HTMLButtonElement>('button')]
				.find((b) => b.textContent?.trim() === 'Restore')!
				.click();
			flushSync();
			restoreDialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.restoreSnapshot).toHaveBeenCalledWith('kanali', 'snap-1');

			// Delete snapshot opens ConfirmDialog.
			snapView.target
				.querySelector<HTMLButtonElement>('button[aria-label="More actions for before-upgrade"]')!
				.click();
			flushSync();
			[...snapView.target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete snapshot')!
				.click();
			flushSync();

			const delDialog = snapView.target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-snapshot"]'
			);
			expect(delDialog?.open).toBe(true);
			expect(mockStore.deleteSnapshot).not.toHaveBeenCalled();
			delDialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.deleteSnapshot).toHaveBeenCalledWith('kanali', 'snap-1');
		} finally {
			snapView.cleanup();
		}

		// Automations tab: Delete schedule opens ConfirmDialog.
		const autoView = mountInHk(MachineInspector, { activeTab: 'automations' });
		try {
			autoView.target
				.querySelector<HTMLButtonElement>('button[aria-label="More actions for Morning triage"]')!
				.click();
			flushSync();
			[...autoView.target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();

			const schedDialog = autoView.target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-schedule"]'
			);
			expect(schedDialog?.open).toBe(true);
			expect(schedDialog?.textContent).toContain('Delete Morning triage?');
			expect(mockStore.deleteTrigger).not.toHaveBeenCalled();
			schedDialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.deleteTrigger).toHaveBeenCalledWith('kanali', 'trig-1');
		} finally {
			autoView.cleanup();
		}

		// Access tab: Revoke connector grant opens ConfirmDialog.
		const accessView = mountInHk(MachineInspector, { activeTab: 'access' });
		try {
			const revokeBtn = [...accessView.target.querySelectorAll<HTMLButtonElement>('button')].find(
				(b) => b.textContent?.trim() === 'Revoke'
			);
			expect(revokeBtn).not.toBeNull();
			revokeBtn!.click();
			flushSync();

			const revokeDialog = accessView.target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-revoke-grant"]'
			);
			expect(revokeDialog?.open).toBe(true);
			expect(revokeDialog?.textContent).toContain('Revoke github?');
			expect(mockStore.revokeGrant).not.toHaveBeenCalled();
			revokeDialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.revokeGrant).toHaveBeenCalledWith('kanali', 'grant-1');
		} finally {
			accessView.cleanup();
		}
	});

	it('DiffInspector gates file discard behind ConfirmDialog', async () => {
		const { target, cleanup } = mountInHk(DiffInspector);
		try {
			const discardBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Discard src/app.ts"]');
			expect(discardBtn).not.toBeNull();
			discardBtn!.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-discard-file"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Discard app.ts?');
			expect(dialog?.textContent).toContain('Reverts uncommitted changes to src/app.ts.');
			expect(mockStore.stageGitFiles).not.toHaveBeenCalled();

			// Cancel dismisses without discarding.
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-ghost')!.click();
			flushSync();
			expect(dialog?.open).toBe(false);
			expect(mockStore.stageGitFiles).not.toHaveBeenCalled();

			// Confirm calls stageGitFiles(..., 'discard', ...).
			discardBtn!.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.stageGitFiles).toHaveBeenCalledWith(['src/app.ts'], 'discard', '/home/dev/kanali');
		} finally {
			cleanup();
		}
	});

	it('McpSetupSection gates MCP server removal behind ConfirmDialog', async () => {
		apiMocks.getMachineMCPs.mockResolvedValue({
			machine: 'kanali',
			agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi'],
			available_secrets: [],
			servers: [
				{
					name: 'linear',
					source: 'user',
					transport: 'http',
					url: 'https://mcp.linear.app/mcp',
					status: 'ready',
					enabled: true,
					managed: false,
					editable: true,
					agents: ['claude']
				}
			]
		});
		const { target, cleanup } = mountInHk(McpSetupSection, {
			machineSlug: 'kanali',
			isAwake: true,
			refreshKey: 0
		});
		try {
			await flushAsync();
			const removeBtn = [...target.querySelectorAll<HTMLButtonElement>('button')].find(
				(b) => b.textContent?.trim() === 'Remove'
			);
			expect(removeBtn).not.toBeNull();
			removeBtn!.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-remove-mcp"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Remove linear?');
			expect(dialog?.textContent).toContain('Removes linear from every agent on this machine.');
			expect(apiMocks.deleteMachineMCP).not.toHaveBeenCalled();

			// Cancel dismisses cleanly.
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-ghost')!.click();
			flushSync();
			expect(dialog?.open).toBe(false);
			expect(apiMocks.deleteMachineMCP).not.toHaveBeenCalled();

			// Confirm removes the MCP server.
			removeBtn!.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(apiMocks.deleteMachineMCP).toHaveBeenCalledWith('kanali', 'linear');
		} finally {
			cleanup();
		}
	});

	it('AgentCanvas gates Restart machine behind ConfirmDialog when running and auto-dismisses if state clears', async () => {
		mockStore.workspaceUnavailable = { slug: 'kanali', pendingBaseVersion: '2026.12.16' };
		const { target, cleanup } = mountInHk(AgentCanvas);
		try {
			const restartBtn = target.querySelector<HTMLButtonElement>('button.unavailable-btn');
			expect(restartBtn?.textContent?.trim()).toBe('Restart machine');
			restartBtn!.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-restart-machine"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Restart kanali?');
			expect(mockStore.restartMachine).not.toHaveBeenCalled();

			// Stale-state auto-dismiss when workspaceUnavailable clears.
			mockStore.workspaceUnavailable = null;
			flushSync();
			expect(dialog?.open).toBe(false);

			// Restore unavailable, re-open, and confirm calls restartMachine.
			mockStore.workspaceUnavailable = { slug: 'kanali', pendingBaseVersion: '2026.12.16' };
			flushSync();
			target.querySelector<HTMLButtonElement>('button.unavailable-btn')!.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.restartMachine).toHaveBeenCalledWith('kanali');
		} finally {
			cleanup();
		}
	});

	it('TopHeader gates Delete thread behind ConfirmDialog on desktop and mobile', async () => {
		const { target, cleanup } = mountInHk(TopHeader, { compact: false });
		try {
			const openMenu = () => {
				target.querySelector<HTMLButtonElement>('button[aria-label="Thread actions"]')!.click();
				flushSync();
			};
			openMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-thread"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Delete thread?');
			expect(dialog?.textContent).toContain('Fix auth middleware');
			expect(mockStore.deleteThread).not.toHaveBeenCalled();

			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-ghost')!.click();
			flushSync();
			expect(dialog?.open).toBe(false);
			expect(mockStore.deleteThread).not.toHaveBeenCalled();

			openMenu();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-1');
		} finally {
			cleanup();
		}

		// Mobile compact action sheet also delegates Delete to shared ConfirmDialog.
		vi.mocked(mockStore.deleteThread).mockClear();
		const mobile = mountInHk(TopHeader, { compact: true });
		try {
			mobile.target.querySelector<HTMLButtonElement>('button[aria-label="Thread actions"]')!.click();
			flushSync();
			[...mobile.target.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();

			const dialog = mobile.target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-thread"]'
			);
			expect(dialog?.open).toBe(true);
			expect(mockStore.deleteThread).not.toHaveBeenCalled();

			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-1');
		} finally {
			mobile.cleanup();
		}
	});

	it('MobileInboxView gates Delete thread behind ConfirmDialog and auto-dismisses when thread disappears', async () => {
		const { target, cleanup } = mountInHk(MobileInboxView);
		try {
			const openSheet = () => {
				const btn = target.querySelector<HTMLButtonElement>(
					'button[aria-label="Thread actions for Fix auth middleware"]'
				);
				expect(btn).not.toBeNull();
				btn!.click();
				flushSync();
			};

			openSheet();
			[...target.querySelectorAll<HTMLButtonElement>('.mob-sheet-item')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();

			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-thread"]'
			);
			expect(dialog?.open).toBe(true);
			expect(dialog?.textContent).toContain('Delete thread?');
			expect(dialog?.textContent).toContain('Fix auth middleware');
			expect(mockStore.deleteThread).not.toHaveBeenCalled();

			// Thread removed remotely -> auto-dismisses.
			mockStore.threads = mockStore.threads.filter((t) => t.id !== 'th-1');
			flushSync();
			expect(dialog?.open).toBe(false);

			// Restore, re-open, and confirm deletes.
			resetStore();
			flushSync();
			openSheet();
			[...target.querySelectorAll<HTMLButtonElement>('.mob-sheet-item')]
				.find((b) => b.textContent?.trim() === 'Delete')!
				.click();
			flushSync();
			dialog!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-1');
		} finally {
			cleanup();
		}
	});

	it('removes bespoke inline confirm markup and uses shared ConfirmDialog across all 7 surfaces', () => {
		const root = import.meta.dirname;
		const targets = [
			'components/shell/LeftRail.svelte',
			'components/inspector/MachineInspector.svelte',
			'components/inspector/DiffInspector.svelte',
			'components/inspector/McpSetupSection.svelte',
			'components/canvas/AgentCanvas.svelte',
			'components/shell/TopHeader.svelte',
			'components/shell/MobileInboxView.svelte'
		];
		const banned = [
			'mi-inline-confirm',
			'mi-shutdown-confirm',
			'rail-pop-confirm',
			'menu-confirm',
			'mob-confirm-del',
			'mob-sheet-confirm',
			'ws-discard-confirm',
			'ws-confirm-btn--danger'
		];
		for (const rel of targets) {
			const src = readFileSync(join(root, rel), 'utf8');
			expect(src, `${rel} must import ConfirmDialog`).toContain(
				"import ConfirmDialog from '$lib/components/ConfirmDialog.svelte'"
			);
			for (const cls of banned) {
				expect(src, `${rel} must not contain bespoke class ${cls}`).not.toContain(cls);
			}
		}
	});
});
