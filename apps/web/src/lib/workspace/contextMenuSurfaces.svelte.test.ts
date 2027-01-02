import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	contextMenuStore,
	resolveContextMenuTarget,
	type ContextMenuEntry,
	type ContextMenuItem
} from './contextMenu.svelte';
import type {
	GitState,
	Goal,
	Machine,
	MachineGovernance,
	PendingApproval,
	ThreadDetail,
	ThreadSummary,
	Turn
} from './types';

// jsdom has no modal dialogs, ResizeObserver or matchMedia.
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

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));
vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get(_target, prop) {
				return storeRef.current?.[prop as string];
			},
			set(_target, prop, value) {
				if (storeRef.current) storeRef.current[prop as string] = value;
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
vi.mock('$app/paths', () => ({ resolve: (path: string) => path }));
vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), { success: vi.fn(), error: vi.fn(), message: vi.fn() })
}));
vi.mock('$lib/workspace/featureFlags', () => ({ isWorkspaceFeatureEnabled: () => true }));

import AgentCanvas from './components/canvas/AgentCanvas.svelte';
import SplitThreadHead from './components/canvas/SplitThreadHead.svelte';
import SurfaceRail from './components/shell/SurfaceRail.svelte';
import TopHeader from './components/shell/TopHeader.svelte';
import { deskTabs } from './deskTabs.svelte';

const mockStore = $state({
	focusedPane: 'main' as 'main' | 'split',
	setFocusedPane: vi.fn(),
	sideThread: null as null | { machine: string; threadId: string },
	splitThread: undefined as ThreadDetail | undefined,
	splitThreadSummary: undefined as ThreadSummary | undefined,
	commitProof: null as null | { sha: string; goalLead?: string },
	openFileTabs: [] as unknown[],
	showSideThread: vi.fn(),
	promoteSideThread: vi.fn(),
	closeSideThread: vi.fn(),
	getThreadDetail: vi.fn((): ThreadDetail | undefined => undefined),
	getThreadSummary: vi.fn((): ThreadSummary | undefined => undefined),
	toggleThreadSubscribed: vi.fn(async () => {}),
	openGoal: vi.fn(),
	openGoalAction: vi.fn(),
	openGoalChanges: vi.fn(),
	openStartGoalDialog: vi.fn(),
	setGoalLog: vi.fn(),
	goalLogOpen: false,
	goalNameOf: vi.fn((g: Goal) => g.name || g.text),
	goalListOpen: false,
	closeGoalList: vi.fn(),
	settingsOpen: false,
	closeSettings: vi.fn(),
	openSideThread: vi.fn(),
	getComposerDraft: vi.fn(() => ''),
	setComposerDraft: vi.fn(),
	isRewinding: vi.fn(() => false),
	getPendingApprovals: vi.fn(() => [] as PendingApproval[]),
	// What the side pane's composer asks about its own thread.
	isFreshSessionArmed: vi.fn(() => false),
	isSendingMessage: vi.fn(() => false),
	getAgentFor: vi.fn(() => 'claude'),
	getModelFor: vi.fn(() => 'sonnet'),
	getEffortFor: vi.fn(() => 'medium'),
	getModelOptionFor: vi.fn(() => undefined),
	getComposerAttachments: vi.fn(() => []),
	refreshThread: vi.fn(async () => {}),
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
	gitState: undefined as GitState | undefined,
	selectedDiffPath: undefined as string | undefined,
	selectedCheckpointOrdinal: null as number | null,
	fsGitRefreshNonce: 0,
	currentModelOption: undefined as { effort_levels?: string[] } | undefined,
	brokenConnectorsCount: 0,
	needsYouCount: 0,
	notifyWhenAway: false,
	notifyChannelsConfigured: true,
	readSidebarOrg: vi.fn((fallback?: unknown) => fallback ?? { version: 1, groups: [], threadGroups: {}, pinned: [], workingSince: {}, visitedAt: {}, completedUnseenAt: {} }),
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

function makeTurn(overrides: Partial<Turn> = {}): Turn {
	return {
		id: 'turn-1',
		index: 0,
		prompt: 'Fix the login redirect',
		created_at: '2026-12-16T05:50:00Z',
		steps: [],
		assistant_md: 'Done. See [the docs](https://example.com/auth) and run `pnpm test`.',
		streaming: false,
		edited_files: [],
		context_tokens: 0,
		output_tokens: 0,
		...overrides
	};
}

function setThread(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	const summary = makeThread(overrides);
	const detail: ThreadDetail = {
		...summary,
		turns: [makeTurn()],
		queue: [],
		pending_approvals: [],
		...overrides
	};
	const m = makeMachine();
	mockStore.machines = [m];
	mockStore.activeMachine = m;
	mockStore.activeMachineSlug = m.slug;
	mockStore.threads = [summary];
	mockStore.activeThreadId = detail.id;
	mockStore.activeThreadSummary = summary;
	mockStore.activeThread = detail;
	return detail;
}

let cleanups: (() => void)[] = [];

function show<Props extends Record<string, unknown>>(Comp: Component<Props>, props?: Props) {
	const target = document.createElement('div');
	target.className = 'hk ws-root';
	document.body.appendChild(target);
	const instance = mount(Comp, { target, props: (props ?? {}) as Props });
	flushSync();
	cleanups.push(() => {
		unmount(instance);
		target.remove();
	});
	return target;
}

/** The menu a right-click on this element would open, without drawing it. */
function menuOn(el: Element | null): ContextMenuEntry[] | null {
	if (!el) throw new Error('nothing to right-click');
	const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 });
	Object.defineProperty(event, 'target', { value: el });
	const hit = resolveContextMenuTarget(event);
	flushSync();
	return hit?.entries ?? null;
}

const ids = (entries: readonly ContextMenuEntry[] | null) =>
	(entries ?? []).flatMap((entry) =>
		entry.type === 'item' || entry.type === 'submenu' ? [entry.id] : []
	);

function pick(entries: readonly ContextMenuEntry[] | null, id: string): ContextMenuItem {
	for (const entry of entries ?? []) {
		if (entry.type === 'item' && entry.id === id) return entry;
		if (entry.type === 'submenu') {
			const inner = entry.items.find((e) => e.type === 'item' && e.id === id);
			if (inner && inner.type === 'item') return inner;
		}
	}
	throw new Error(`no row ${id}`);
}

function run(entries: readonly ContextMenuEntry[] | null, id: string): void {
	void pick(entries, id).run();
	flushSync();
}

const writeText = vi.fn(async () => {});

beforeEach(() => {
	vi.clearAllMocks();
	vi.stubGlobal('navigator', { clipboard: { writeText }, userAgent: 'jsdom', platform: 'Linux' });
	mockStore.draftNewThread = false;
	mockStore.workspaceUnavailable = null;
	mockStore.inspectorMode = null;
	mockStore.sideThread = null;
	mockStore.commitProof = null;
	mockStore.goalListOpen = false;
	mockStore.goalFor.mockReturnValue(undefined);
	mockStore.goalsSupportedOn.mockReturnValue(false);
	setThread();
});

afterEach(() => {
	contextMenuStore.close();
	for (const cleanup of cleanups.reverse()) cleanup();
	cleanups = [];
	window.getSelection()?.removeAllRanges();
	document.body.innerHTML = '';
	vi.unstubAllGlobals();
});

describe('TopHeader title menu', () => {
	it('lists the thread rows in the rail\'s order and asks before it deletes', async () => {
		const target = show(TopHeader, { compact: false });
		const entries = menuOn(target.querySelector('h1.thread-title'));
		expect(ids(entries)).toEqual([
			'rename',
			'retitle',
			'pin',
			'subscribe',
			'settle',
			'find',
			'copy-link',
			'delete'
		]);

		run(entries, 'settle');
		expect(mockStore.settleThread).toHaveBeenCalledWith('kanali', 'th-1', true);
		run(entries, 'find');
		expect(mockStore.openFindInThread).toHaveBeenCalledTimes(1);

		run(entries, 'delete');
		const confirm = target.querySelector<HTMLDialogElement>(
			'dialog[data-testid="ws-confirm-delete-thread"]'
		);
		expect(confirm?.open).toBe(true);
		expect(mockStore.deleteThread).not.toHaveBeenCalled();
		confirm!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
		await vi.waitFor(() => expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-1'));
	});

	it('renames in the title, and the field keeps the browser\'s menu', async () => {
		const target = show(TopHeader, { compact: false });
		run(menuOn(target.querySelector('h1.thread-title')), 'rename');
		const field = target.querySelector<HTMLInputElement>('input.header-rename-input');
		expect(field).not.toBeNull();
		expect(menuOn(field)).toBeNull();
	});

	it('has no menu on a draft or on the list of goals', () => {
		mockStore.draftNewThread = true;
		const target = show(TopHeader, { compact: false });
		expect(menuOn(target.querySelector('h1.thread-title'))).toBeNull();
	});

	it('gives a goal\'s page the shared goal rows without Open, and Copy link before the red row', () => {
		const goal = {
			lead_thread_id: 'th-1',
			machine: 'kanali',
			text: 'Ship auth',
			name: 'Ship auth',
			now: '',
			steps: [],
			decisions: [],
			thread_ids: ['th-1'],
			created_at: '2026-12-16T05:00:00Z',
			updated_at: '2026-12-16T05:00:00Z',
			revision: 1
		} as Goal;
		mockStore.goalFor.mockReturnValue(goal as never);
		const target = show(TopHeader, { compact: false });
		const entries = menuOn(target.querySelector('h1.thread-title'));
		expect(ids(entries)).toEqual([
			'edit',
			'pause',
			'rotate',
			'done',
			'rename',
			'changes',
			'find',
			'copy-link',
			'remove'
		]);
		run(entries, 'remove');
		expect(mockStore.openGoalAction).toHaveBeenCalledWith('remove', goal);
	});
});

describe('the header\'s tabs', () => {
	const tabs = (target: HTMLElement) => [...target.querySelectorAll<HTMLElement>('[role="tab"]')];
	const press = (el: Element, key: string, init: KeyboardEventInit = {}) =>
		el.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...init }));

	beforeEach(() => {
		deskTabs.reset();
		deskTabs.enter('kanali', 'th-1', { keep: true });
		deskTabs.enter('kanali', 'th-2', { keep: true });
		deskTabs.enter('kanali', 'th-3');
		mockStore.settingsOpen = false;
	});
	afterEach(() => {
		deskTabs.reset();
		mockStore.settingsOpen = false;
	});

	it('gives the shown tab one menu: the tab\'s rows, a hairline, the thread\'s rows', () => {
		const target = show(TopHeader, { compact: false });
		const entries = menuOn(target.querySelector('[data-testid="desk-tab-shown"]'));
		expect(ids(entries)).toEqual([
			'tab-close',
			'rename',
			'retitle',
			'pin',
			'subscribe',
			'settle',
			'find',
			'copy-link',
			'delete'
		]);
		expect(entries?.[1].type).toBe('separator');
		expect(pick(entries, 'tab-close').shortcut).toBe('⌥W');
		// Its words answer as the tab does.
		expect(ids(menuOn(target.querySelector('h1.thread-title')))).toEqual(ids(entries));
	});

	it('gives another tab its own rows, and Keep open to the italic one', () => {
		const target = show(TopHeader, { compact: false });
		const [, kept, italic] = tabs(target);
		expect(ids(menuOn(kept))).toEqual(['tab-split', 'tab-close']);
		const entries = menuOn(italic);
		expect(ids(entries)).toEqual(['tab-keep', 'tab-split', 'tab-close']);
		expect(pick(entries, 'tab-close').shortcut).toBeUndefined();

		run(entries, 'tab-keep');
		expect(deskTabs.find('kanali', 'th-3')?.kept).toBe(true);
		run(entries, 'tab-split');
		expect(mockStore.openSideThread).toHaveBeenCalledWith('kanali', 'th-3', { pin: true });
		run(entries, 'tab-close');
		expect(deskTabs.has('kanali', 'th-3')).toBe(false);
	});

	it('opens the menu with Shift+F10 on a tab', () => {
		const target = show(TopHeader, { compact: false });
		press(tabs(target)[1], 'F10', { shiftKey: true });
		expect(contextMenuStore.state?.keyboard).toBe(true);
		expect(ids(contextMenuStore.state?.entries ?? null)).toEqual(['tab-split', 'tab-close']);
	});

	it.each([
		['Workspace settings', () => (mockStore.settingsOpen = true)],
		['Goals', () => (mockStore.goalListOpen = true)],
		['New thread', () => (mockStore.draftNewThread = true)]
	])('keeps the tabs beside the title of %s, and a tab leaves it', (title, open) => {
		open();
		const target = show(TopHeader, { compact: false });
		expect(target.querySelectorAll('h1')).toHaveLength(1);
		expect(target.querySelector('h1')?.textContent?.trim()).toBe(title);
		expect(tabs(target)).toHaveLength(3);
		expect(tabs(target).filter((t) => t.getAttribute('aria-selected') === 'true')).toEqual([]);
		// The keyboard still has a way into the row.
		expect(tabs(target).map((t) => t.tabIndex)).toEqual([0, -1, -1]);
		// The thread under the page cannot stand beside itself.
		if (!mockStore.draftNewThread) expect(ids(menuOn(tabs(target)[0]))).toEqual(['tab-close']);

		tabs(target)[0].click();
		expect(mockStore.closeSettings).toHaveBeenCalled();
		expect(mockStore.closeGoalList).toHaveBeenCalled();
		expect(mockStore.draftNewThread).toBe(false);
		expect(mockStore.selectThread).toHaveBeenCalledWith('kanali', 'th-1');
	});

	it('shows no tab and no title before there is a machine', () => {
		mockStore.machines = [];
		mockStore.activeThreadId = undefined;
		mockStore.activeThread = undefined;
		mockStore.activeThreadSummary = undefined;
		const target = show(TopHeader, { compact: false });
		expect(target.querySelector('[data-testid="desk-tabs"]')).toBeNull();
		expect(target.querySelector('h1')).toBeNull();
	});
});

describe('SplitThreadHead menu', () => {
	const threadTarget = { machine: 'kanali', threadId: 'th-2' };

	it('promotes, closes and stops the side thread, and asks before it deletes', async () => {
		const side = makeThread({ id: 'th-2', title: 'Audit logs', status: 'working' });
		mockStore.getThreadSummary.mockReturnValue(side);
		const onPromote = vi.fn();
		const onClose = vi.fn();
		const target = show(SplitThreadHead, { threadTarget, onPromote, onClose });

		const entries = menuOn(target.querySelector('.sth-lead'));
		expect(ids(entries)).toEqual(['promote', 'find', 'rename', 'settle', 'stop', 'close', 'delete']);
		run(entries, 'promote');
		expect(onPromote).toHaveBeenCalledTimes(1);
		run(entries, 'close');
		expect(onClose).toHaveBeenCalledTimes(1);
		run(entries, 'stop');
		expect(mockStore.cancelTurn).toHaveBeenCalledWith(threadTarget);
		run(entries, 'find');
		expect(mockStore.setFocusedPane).toHaveBeenCalledWith('split');

		run(entries, 'delete');
		const confirm = target.querySelector<HTMLDialogElement>('dialog');
		expect(confirm?.open).toBe(true);
		expect(mockStore.deleteThread).not.toHaveBeenCalled();
		confirm!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
		await vi.waitFor(() => expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-2'));
	});

	it('has no Stop for an idle thread', () => {
		mockStore.getThreadSummary.mockReturnValue(makeThread({ id: 'th-2', status: 'idle' }));
		const target = show(SplitThreadHead, { threadTarget });
		expect(ids(menuOn(target.querySelector('.sth-lead')))).not.toContain('stop');
	});
});

describe('SurfaceRail menu', () => {
	it('lists every surface as a checked row with no icon', () => {
		mockStore.inspectorMode = 'preview';
		const target = show(SurfaceRail);
		const entries = menuOn(target.querySelector('nav.sr'));
		expect(ids(entries)).toEqual(['preview', 'browser', 'files', 'machine', 'terminal']);
		const rows = (entries ?? []).filter((e): e is ContextMenuItem => e.type === 'item');
		expect(rows.every((row) => typeof row.checked === 'boolean' && !row.icon)).toBe(true);
		expect(pick(entries, 'preview').checked).toBe(true);
		expect(pick(entries, 'machine').checked).toBe(false);

		run(entries, 'machine');
		expect(mockStore.openInspector).toHaveBeenCalledWith('machine');
	});

	it('hides its hover labels while a context menu is open', () => {
		const target = show(SurfaceRail);
		const item = target.querySelector('[data-testid="surface-files"]')!;
		expect(item.classList.contains('is-hushed')).toBe(false);

		// A label left showing stands beside the menu the right-click opened.
		contextMenuStore.open({ x: 10, y: 10, entries: menuOn(target.querySelector('nav.sr')) ?? [] });
		flushSync();
		expect(item.classList.contains('is-hushed')).toBe(true);

		contextMenuStore.close();
		flushSync();
		expect(item.classList.contains('is-hushed')).toBe(false);
	});

	it('gives the held side thread its own two rows', () => {
		mockStore.sideThread = { machine: 'kanali', threadId: 'th-2' };
		mockStore.splitThreadSummary = makeThread({ id: 'th-2', title: 'Audit logs' });
		const target = show(SurfaceRail);

		expect(ids(menuOn(target.querySelector('nav.sr')))).toContain('thread');
		const entries = menuOn(target.querySelector('[data-testid="surface-thread"]'));
		expect(ids(entries)).toEqual(['promote', 'close']);
		run(entries, 'promote');
		expect(mockStore.promoteSideThread).toHaveBeenCalledTimes(1);
		run(entries, 'close');
		expect(mockStore.closeSideThread).toHaveBeenCalledTimes(1);
	});
});

describe('AgentCanvas timeline menu', () => {
	const turnEl = (target: HTMLElement, id = 'turn-1') =>
		target.querySelector<HTMLElement>(`[data-turn-id="${id}"]`);

	it('adds the reply\'s rows under what the pointer is on', () => {
		const target = show(AgentCanvas);
		const link = turnEl(target)!.querySelector('a.ws-md-link');
		const entries = menuOn(link);
		expect(ids(entries)).toEqual(['open-link', 'copy-link', 'copy-reply', 'branch', 'find']);

		run(entries, 'copy-reply');
		expect(writeText).toHaveBeenLastCalledWith(
			'Done. See [the docs](https://example.com/auth) and run `pnpm test`.'
		);
		run(entries, 'branch');
		expect(mockStore.forkThread).toHaveBeenCalledWith(0);
		run(entries, 'find');
		expect(mockStore.setFocusedPane).toHaveBeenCalledWith('main');
		expect(mockStore.openFindInThread).toHaveBeenCalledTimes(1);
	});

	it('gives a user message copy, edit, rewind, and the rewind opens its dialog first', async () => {
		const target = show(AgentCanvas);
		const entries = menuOn(turnEl(target)!.querySelector('.user-bubble .user-text'));
		expect(ids(entries)).toEqual(['copy-message', 'edit-message', 'rewind']);

		run(entries, 'copy-message');
		expect(writeText).toHaveBeenLastCalledWith('Fix the login redirect');

		run(entries, 'rewind');
		await vi.waitFor(() =>
			expect(
				target.querySelector<HTMLDialogElement>('dialog[data-testid="ws-rewind-dialog"]')?.open
			).toBe(true)
		);
		expect(mockStore.rewindThread).not.toHaveBeenCalled();
	});

	it('finds the turn again by its id when the row runs', () => {
		const target = show(AgentCanvas);
		const entries = menuOn(turnEl(target)!.querySelector('.ws-md p'));
		// An earlier turn arrives while the menu is open: the turn's place in the thread moved.
		mockStore.activeThread = {
			...mockStore.activeThread!,
			turns: [
				makeTurn({ id: 'turn-0', prompt: 'Earlier', assistant_md: 'Earlier reply' }),
				makeTurn()
			]
		};
		flushSync();
		run(entries, 'branch');
		expect(mockStore.forkThread).toHaveBeenCalledWith(1);
	});

	it('acts on the side pane\'s own thread', () => {
		const side = setThread({ id: 'th-2', title: 'Audit logs' });
		mockStore.splitThread = side;
		mockStore.splitThreadSummary = side;
		mockStore.sideThread = { machine: 'kanali', threadId: 'th-2' };
		mockStore.getThreadDetail.mockReturnValue(side);
		mockStore.getThreadSummary.mockReturnValue(side);
		const threadTarget = { machine: 'kanali', threadId: 'th-2' };
		const target = show(AgentCanvas, { threadTarget, pane: 'split' as const });

		const entries = menuOn(turnEl(target)!.querySelector('.ws-md p'));
		run(entries, 'branch');
		expect(mockStore.forkThread).toHaveBeenCalledWith(0, 'kanali', 'th-2');
		run(entries, 'find');
		expect(mockStore.setFocusedPane).toHaveBeenCalledWith('split');
	});

	it('keeps a streaming turn to what is under the pointer and Find', () => {
		setThread({
			status: 'working',
			turns: [makeTurn({ streaming: true })]
		});
		const target = show(AgentCanvas);
		const entries = menuOn(turnEl(target)!.querySelector('a.ws-md-link'));
		expect(ids(entries)).toEqual(['open-link', 'copy-link', 'find']);
	});

	it('offers find and text size on blank timeline space', () => {
		const target = show(AgentCanvas);
		const entries = menuOn(target.querySelector('.timeline-inner'));
		expect(ids(entries)).toEqual(['find', 'text-size']);
		run(entries, 'text-larger');
		expect(mockStore.adjustChatFontSize).toHaveBeenCalledWith(1);
		run(entries, 'text-reset');
		expect(mockStore.resetChatFontSize).toHaveBeenCalledTimes(1);
	});

	it('sends, edits and removes a queued follow-up from its row', () => {
		setThread({
			status: 'working',
			turns: [makeTurn({ streaming: true })],
			queue: [{ id: 'q1', text: 'Then add tests', created_at: '2026-12-16T05:56:00Z' }]
		} as Partial<ThreadDetail>);
		const target = show(AgentCanvas);
		const entries = menuOn(target.querySelector('.queue-row .queue-text'));
		expect(ids(entries)).toEqual(['send-now', 'edit-queued', 'remove-queued']);
		run(entries, 'remove-queued');
		expect(mockStore.deleteQueuedMessage).toHaveBeenCalledWith('q1');
	});
});
