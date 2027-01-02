import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	contextMenuStore,
	resolveContextMenuTarget,
	type ContextMenuEntry,
	type ContextMenuItem
} from '$lib/workspace/contextMenu.svelte';
import { defaultSidebarOrgState, type SidebarOrgState } from '$lib/workspace/sidebarOrg';
import { changeSize } from '$lib/workspace/changeSize.svelte';
import { goalUiState } from '$lib/workspace/goalUiState.svelte';
import type { Goal, Machine, ThreadSummary } from '$lib/workspace/types';

const { storeRef } = vi.hoisted(() => ({
	storeRef: { current: null as Record<string, unknown> | null }
}));

// jsdom has no modal dialogs.
if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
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

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p }));
vi.mock('$lib/workspace/mode.svelte', () => ({
	workspaceMode: { isHosted: true, isLocal: false }
}));
vi.mock('$lib/billing.svelte', () => ({
	billingStore: { info: undefined, me: undefined, mode: 'unknown', refresh: async () => {} }
}));
vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), { success: vi.fn(), error: vi.fn() })
}));
vi.mock('$lib/workspace/featureFlags', () => ({ isWorkspaceFeatureEnabled: () => true }));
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
	)
}));

import ContextMenu from './ContextMenu.svelte';
import LeftRail from './LeftRail.svelte';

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
		active_threads: 3,
		...overrides
	};
}

function makeThread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'th-1',
		machine: 'kanali',
		title: 'Thread 1',
		agent: 'claude',
		model: 'claude-sonnet-4',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'supervised',
		status: 'idle',
		bucket: 'ready',
		settled: false,
		pinned: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		created_at: '2026-12-20T09:00:00Z',
		updated_at: '2026-12-20T10:00:00Z',
		...overrides
	};
}

const goal: Goal = {
	lead_thread_id: 'lead-1',
	machine: 'kanali',
	text: 'Ship auth refactor',
	name: 'Auth refactor',
	now: '',
	steps: [],
	decisions: [],
	thread_ids: ['lead-1'],
	created_at: '2026-12-20T09:00:00Z',
	updated_at: '2026-12-20T10:01:00Z',
	revision: 2
};

let org: SidebarOrgState = defaultSidebarOrgState();

const mockStore = $state({
	machines: [makeMachine()],
	threads: [] as ThreadSummary[],
	activeMachineSlug: 'kanali' as string | undefined,
	activeThreadId: 'th-1' as string | undefined,
	draftNewThread: false,
	railGroupMode: 'machine' as 'recent' | 'machine' | 'groups',
	goals: [] as Goal[],
	goalsSupported: false,
	goalListOpen: false,
	goalsSupportedOn: vi.fn(() => false),
	goalFor: vi.fn(() => undefined),
	goalNameOf: vi.fn((g: Goal) => g.name || g.text),
	goalStateOf: vi.fn(() => ({
		kind: 'working' as const,
		label: 'Working',
		working: 1,
		waiting: 0,
		failed: 0,
		held: 0,
		finishing: 0,
		paused: false,
		blocked: 0,
		attention: false,
		leadOpen: true
	})),
	openGoal: vi.fn(),
	openGoalList: vi.fn(),
	openGoalAction: vi.fn(),
	openGoalChanges: vi.fn(),
	openStartGoalDialog: vi.fn(),
	removeGoal: vi.fn(async () => {}),
	goalReveal: null,
	railSortMode: 'updated' as 'updated' | 'created' | 'activity',
	sidebarOrgNonce: 0,
	wakingState: null as { slug: string; threadId?: string } | null,
	orphanApprovals: [] as unknown[],
	approvals: [] as unknown[],
	pendingApprovals: [] as unknown[],
	allPendingApprovals: [] as unknown[],
	terminals: [] as unknown[],
	nowMs: Date.parse('2026-12-20T10:05:00Z'),
	offline: false,
	loading: false,
	refreshing: false,
	inspectorMode: 'none' as string,
	sideThread: null as { machine: string; threadId: string } | null,
	machineInspectorTab: 'overview' as string,
	newMachineModalOpen: false,
	readSidebarOrg: vi.fn(() => org),
	commitSidebarOrg: vi.fn((next: SidebarOrgState) => {
		org = next;
	}),
	isThreadCachedResting: vi.fn<(t: ThreadSummary) => boolean>(() => false),
	isMachineCollapsed: vi.fn(() => false),
	setMachineCollapsed: vi.fn(),
	toggleMachineCollapsed: vi.fn(),
	isMachineWaking: vi.fn(() => false),
	wakingTierFor: vi.fn(() => undefined),
	isRegeneratingTitle: vi.fn(() => false),
	formatRemainingTtl: vi.fn(() => '2h'),
	selectThread: vi.fn(async () => {}),
	selectMachine: vi.fn(async () => {}),
	startDraftThread: vi.fn(),
	openSideThread: vi.fn(),
	settleThread: vi.fn(async () => {}),
	updateThreadSettings: vi.fn(async () => {}),
	toggleThreadSubscribed: vi.fn(async () => {}),
	setThreadRailPosition: vi.fn(async () => {}),
	renameThread: vi.fn(async () => {}),
	regenerateThreadTitle: vi.fn(async () => {}),
	deleteThread: vi.fn(async () => {}),
	batchThreads: vi.fn(
		async (): Promise<{ succeeded: unknown[]; failed: unknown[] }> => ({ succeeded: [], failed: [] })
	),
	runLifecycle: vi.fn(async () => {}),
	refreshAll: vi.fn(async () => {}),
	openMachineAccess: vi.fn(async () => {}),
	openInspector: vi.fn()
});

storeRef.current = mockStore as unknown as Record<string, unknown>;

let target: HTMLDivElement;
let instances: Record<string, unknown>[] = [];

function show(withMenu = false): void {
	target = document.createElement('div');
	target.className = 'hk ws-root';
	document.body.appendChild(target);
	instances = [mount(LeftRail, { target })];
	if (withMenu) instances.push(mount(ContextMenu, { target }));
	flushSync();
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

const row = (id: string) => target.querySelector<HTMLElement>(`[data-nav-id="thread:kanali:${id}"]`);
const dialog = (testid: string) =>
	target.querySelector<HTMLDialogElement>(`dialog[data-testid="${testid}"]`);

beforeEach(() => {
	vi.clearAllMocks();
	goalUiState.reset();
	localStorage.clear();
	org = defaultSidebarOrgState();
	mockStore.machines = [makeMachine()];
	mockStore.threads = [
		makeThread({ id: 'th-1', title: 'First thread', updated_at: '2026-12-20T10:03:00Z' }),
		makeThread({ id: 'th-2', title: 'Second thread', updated_at: '2026-12-20T10:02:00Z' }),
		makeThread({ id: 'th-3', title: 'Third thread', turn_count: 0 })
	];
	mockStore.goals = [];
	mockStore.goalsSupportedOn.mockReturnValue(false);
	mockStore.goalFor.mockReturnValue(undefined);
	mockStore.isThreadCachedResting.mockReturnValue(false);
	mockStore.activeThreadId = 'th-1';
	mockStore.railGroupMode = 'machine';
	mockStore.refreshing = false;
	mockStore.newMachineModalOpen = false;
});

afterEach(() => {
	contextMenuStore.close();
	for (const instance of instances.reverse()) unmount(instance);
	instances = [];
	target.remove();
});

describe('LeftRail right-click menus', () => {
	it('gives a thread row the rows of its "..." menu, in the shared order', () => {
		show();
		const entries = menuOn(row('th-2'));
		expect(ids(entries)).toEqual([
			'open-split',
			'select',
			'rename',
			'retitle',
			'pin',
			'subscribe',
			'settle',
			'move-to-group',
			'delete'
		]);
		expect(pick(entries, 'delete').danger).toBe(true);

		// The centre's own thread has no "Open in split"; a thread with no turn has no title to regenerate.
		expect(ids(menuOn(row('th-1')))).not.toContain('open-split');
		expect(ids(menuOn(row('th-3')))).not.toContain('retitle');
	});

	it('runs the rail handlers: split, pin, subscribe and settle act on the row under the pointer', () => {
		show();
		const entries = menuOn(row('th-2'));
		run(entries, 'open-split');
		expect(mockStore.openSideThread).toHaveBeenCalledWith('kanali', 'th-2', { pin: true });
		run(entries, 'pin');
		expect(mockStore.updateThreadSettings).toHaveBeenCalledWith({ pinned: true }, 'kanali', 'th-2');
		run(entries, 'subscribe');
		expect(mockStore.toggleThreadSubscribed).toHaveBeenCalledWith(
			expect.objectContaining({ id: 'th-2' })
		);
		run(entries, 'settle');
		expect(mockStore.settleThread).toHaveBeenCalledWith('kanali', 'th-2', true);
	});

	it('asks before it deletes: Delete opens the dialog and the dialog deletes', async () => {
		show();
		run(menuOn(row('th-2')), 'delete');
		const confirm = dialog('ws-confirm-delete-thread');
		expect(confirm?.open).toBe(true);
		expect(mockStore.deleteThread).not.toHaveBeenCalled();

		confirm!.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
		await vi.waitFor(() =>
			expect(mockStore.deleteThread).toHaveBeenCalledWith('kanali', 'th-2')
		);
	});

	it('closes the row\'s "..." menu when the right-click menu is built', () => {
		show();
		row('th-2')!.querySelector<HTMLButtonElement>('button[aria-label="Thread actions"]')!.click();
		flushSync();
		expect(target.querySelector('.rail-pop')).not.toBeNull();
		menuOn(row('th-2'));
		expect(target.querySelector('.rail-pop')).toBeNull();
	});

	it('keeps the focus in the rename field when Rename comes from the drawn menu', async () => {
		show(true);
		const second = row('th-2')!;
		second.focus();
		second.dispatchEvent(
			new MouseEvent('contextmenu', {
				bubbles: true,
				cancelable: true,
				button: 2,
				clientX: 40,
				clientY: 80
			})
		);
		flushSync();
		const rename = document.querySelector<HTMLElement>('[data-testid="ctx-rename"]');
		expect(rename).not.toBeNull();
		rename!.click();
		flushSync();

		await vi.waitFor(() => {
			const field = row('th-2')!.querySelector('input');
			expect(field).not.toBeNull();
			expect(document.activeElement).toBe(field);
		});
		expect(document.querySelector('[data-testid="ws-context-menu"]')).toBeNull();
		expect(mockStore.renameThread).not.toHaveBeenCalled();
	});

	it('moves a thread to a group from the submenu, with the current group checked', () => {
		org = {
			...defaultSidebarOrgState(),
			groups: [
				{
					id: 'g1',
					name: 'Billing',
					pinned: false,
					collapsed: false,
					threadKeys: ['kanali:th-1'],
					createdAt: '2026-12-20T09:00:00Z',
					updatedAt: '2026-12-20T09:00:00Z'
				}
			]
		};
		localStorage.setItem('repose.ws.sidebarOrg.v1', JSON.stringify(org));
		show();

		const inGroup = menuOn(row('th-1'));
		expect(pick(inGroup, 'group-g1').checked).toBe(true);
		expect(pick(inGroup, 'group-g1').icon).toBeUndefined();
		expect(() => pick(inGroup, 'remove-from-group')).not.toThrow();

		const outside = menuOn(row('th-2'));
		expect(pick(outside, 'group-g1').checked).toBe(false);
		expect(() => pick(outside, 'remove-from-group')).toThrow();
		run(outside, 'group-g1');
		expect(org.groups[0].threadKeys).toContain('kanali:th-2');
	});

	it('offers a resting thread its wake row and its group, nothing else', () => {
		mockStore.isThreadCachedResting.mockImplementation((t) => t.id === 'th-2');
		show();
		const entries = menuOn(row('th-2'));
		expect(ids(entries)).toEqual(['wake-open', 'move-to-group']);
		run(entries, 'wake-open');
		expect(mockStore.selectThread).toHaveBeenCalledWith('kanali', 'th-2');
	});

	it('in select mode checks the row under the pointer first, then acts on the selection', () => {
		show();
		run(menuOn(row('th-1')), 'select');
		expect(row('th-1')!.getAttribute('aria-pressed')).toBe('true');

		const entries = menuOn(row('th-2'));
		expect(row('th-2')!.getAttribute('aria-pressed')).toBe('true');
		expect(entries?.[0]).toEqual({ type: 'header', label: '2 selected' });
		expect(ids(entries)).toEqual([
			'bulk-settle',
			'move-to-group',
			'bulk-deselect',
			'bulk-cancel',
			'bulk-delete'
		]);

		// A right-click on a row that is checked already leaves the selection as it is.
		expect(menuOn(row('th-2'))?.[0]).toEqual({ type: 'header', label: '2 selected' });

		run(entries, 'bulk-delete');
		expect(dialog('ws-confirm-delete-threads')?.open).toBe(true);
		expect(mockStore.deleteThread).not.toHaveBeenCalled();
	});

	it('gives a resting row no menu of its own in select mode', () => {
		mockStore.isThreadCachedResting.mockImplementation((t) => t.id === 'th-3');
		show();
		run(menuOn(row('th-1')), 'select');
		// The rail's own menu answers in its place.
		expect(ids(menuOn(row('th-3')))).toContain('new-thread');
		expect(row('th-3')!.getAttribute('aria-pressed')).toBeNull();
	});

	it('leaves a thread row to the browser while a bulk action runs', async () => {
		let finish: () => void = () => {};
		mockStore.batchThreads.mockImplementationOnce(
			() =>
				new Promise((resolve) => {
					finish = () => resolve({ succeeded: [], failed: [] });
				})
		);
		show();
		run(menuOn(row('th-1')), 'select');
		run(menuOn(row('th-2')), 'bulk-settle');
		expect(mockStore.batchThreads).toHaveBeenCalledTimes(1);

		// No menu of ours: not the selection's rows, all off, and not the rail's menu in their place.
		expect(menuOn(row('th-2'))).toBeNull();
		expect(menuOn(row('th-3'))).toBeNull();
		// The right-click checked nothing while the rows hold still.
		expect(row('th-3')!.getAttribute('aria-pressed')).toBe('false');

		// The action answered: the row has a menu again.
		finish();
		await vi.waitFor(() => expect(menuOn(row('th-2'))).not.toBeNull());
	});

	it('in select mode the sidebar row leaves it', () => {
		show();
		const resting = pick(menuOn(target.querySelector('.rail-body')), 'select-threads');
		run(menuOn(row('th-1')), 'select');
		expect(row('th-1')!.getAttribute('aria-pressed')).toBe('true');

		const selecting = pick(menuOn(target.querySelector('.rail-body')), 'select-threads');
		// It says what it does now, not what it did before.
		expect(selecting.label).not.toBe(resting.label);
		void selecting.run();
		flushSync();
		expect(row('th-1')!.getAttribute('aria-pressed')).toBeNull();
	});

	it('Escape closes the open menu first and keeps the selection', () => {
		show(true);
		run(menuOn(row('th-1')), 'select');
		const event = new MouseEvent('contextmenu', {
			bubbles: true,
			cancelable: true,
			button: 2,
			clientX: 40,
			clientY: 40
		});
		row('th-2')!.dispatchEvent(event);
		flushSync();
		expect(contextMenuStore.isOpen).toBe(true);
		expect(row('th-2')!.getAttribute('aria-pressed')).toBe('true');

		const escape = () => {
			window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
			flushSync();
		};
		escape();
		expect(contextMenuStore.isOpen).toBe(false);
		expect(row('th-1')!.getAttribute('aria-pressed')).toBe('true');
		expect(row('th-2')!.getAttribute('aria-pressed')).toBe('true');

		// The next Escape is the rail's: Select mode ends.
		escape();
		expect(row('th-1')!.getAttribute('aria-pressed')).toBeNull();
	});

	it('asks before it shuts a machine down, and pauses at once', async () => {
		show();
		const head = target.querySelector('[data-nav-id="machine:kanali"]');
		const entries = menuOn(head);
		expect(ids(entries)).toEqual([
			'new-thread',
			'open-preview',
			'inspect',
			'copy-ssh',
			'pause',
			'freeze',
			'change-size',
			'shutdown'
		]);
		run(entries, 'shutdown');
		expect(dialog('ws-confirm-shutdown-machine')?.open).toBe(true);
		expect(mockStore.runLifecycle).not.toHaveBeenCalled();

		run(entries, 'pause');
		await vi.waitFor(() => expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'pause'));
	});

	it('offers New goal in a machine context menu and pre-selects that machine', () => {
		mockStore.goalsSupported = true;
		mockStore.goalsSupportedOn.mockReturnValue(true);
		show();
		const head = target.querySelector('[data-nav-id="machine:kanali"]');
		const entries = menuOn(head);
		expect(ids(entries)).toContain('new-goal');
		run(entries, 'new-goal');
		expect(mockStore.openStartGoalDialog).toHaveBeenCalledWith({
			groupId: undefined,
			machine: 'kanali'
		});
		mockStore.goalsSupported = false;
	});

	it('opens Change size for the machine, from either menu, and only for one that has a size', () => {
		show();
		const head = () => target.querySelector('[data-nav-id="machine:kanali"]');
		const entries = menuOn(head());
		expect(pick(entries, 'change-size').label).toBe('Change size…');
		run(entries, 'change-size');
		expect(changeSize.slug).toBe('kanali');
		changeSize.close();

		const dots = () => {
			head()!.querySelector<HTMLElement>('button[aria-label="kanali actions"]')!.click();
			flushSync();
			return [...target.querySelectorAll<HTMLElement>('.rail-pop-item')];
		};
		dots()
			.find((b) => b.textContent?.trim() === 'Change size…')!
			.click();
		flushSync();
		expect(changeSize.slug).toBe('kanali');
		expect(target.querySelector('.rail-pop')).toBeNull();
		changeSize.close();

		for (const over of [{ size: 'owned' as const }, { is_local: true }]) {
			mockStore.machines = [makeMachine(over)];
			flushSync();
			expect(ids(menuOn(head()))).not.toContain('change-size');
			expect(dots().map((b) => b.textContent?.trim())).not.toContain('Change size…');
			dots();
		}
	});

	it('offers a stopped machine Start and no power rows', () => {
		mockStore.machines = [makeMachine({ state: 'stopped' })];
		mockStore.threads = [];
		show();
		target.querySelector<HTMLElement>('[data-nav-id="shelf:stopped"]')?.click();
		flushSync();
		const entries = menuOn(target.querySelector('[data-nav-id="machine:kanali"]'));
		expect(ids(entries)).toEqual(['new-thread', 'inspect', 'copy-ssh', 'start', 'change-size']);
	});

	it('answers on blank rail space with the sidebar menu', () => {
		show();
		const entries = menuOn(target.querySelector('.rail-body'));
		expect(ids(entries)).toEqual([
			'new-thread',
			'new-group',
			'new-machine',
			'group-by',
			'select-threads',
			'refresh'
		]);
		expect(pick(entries, 'group-by-machine').checked).toBe(true);
		run(entries, 'group-by-recent');
		expect(mockStore.railGroupMode).toBe('recent');
		run(entries, 'new-machine');
		expect(mockStore.newMachineModalOpen).toBe(true);
		run(entries, 'new-thread');
		expect(mockStore.startDraftThread).toHaveBeenCalledTimes(1);

		mockStore.refreshing = true;
		expect(pick(menuOn(target.querySelector('.rail-body')), 'refresh').disabled).toBe(true);
	});

	it('leaves the brand header and the footer to the browser', () => {
		show();
		expect(menuOn(target.querySelector('.rail-footer'))).toBeNull();
	});

	it('gives a plain group its rows and a goal its shared menu', () => {
		org = {
			...defaultSidebarOrgState(),
			groups: [
				{
					id: 'g1',
					name: 'Billing',
					pinned: false,
					collapsed: false,
					threadKeys: ['kanali:th-1'],
					createdAt: '2026-12-20T09:00:00Z',
					updatedAt: '2026-12-20T09:00:00Z'
				},
				{
					id: 'g2',
					name: 'Auth refactor',
					pinned: false,
					collapsed: false,
					threadKeys: ['kanali:lead-1'],
					createdAt: '2026-12-20T09:01:00Z',
					updatedAt: '2026-12-20T09:01:00Z'
				}
			]
		};
		localStorage.setItem('repose.ws.sidebarOrg.v1', JSON.stringify(org));
		mockStore.railGroupMode = 'groups';
		mockStore.goals = [goal];
		mockStore.threads = [...mockStore.threads, makeThread({ id: 'lead-1', title: 'Auth refactor' })];
		show();

		const plain = menuOn(target.querySelector('[data-nav-id="group:g1"]'));
		expect(ids(plain)).toEqual([
			'new-thread',
			'rename',
			'pin',
			'move-up',
			'move-down',
			'settle-all',
			'ungroup'
		]);
		expect(pick(plain, 'move-up').disabled).toBe(true);
		run(plain, 'pin');
		expect(org.groups.find((g) => g.id === 'g1')?.pinned).toBe(true);
		run(plain, 'ungroup');
		expect(org.groups.some((g) => g.id === 'g1')).toBe(false);

		const goalHead = target.querySelector('[data-testid="rail-goal-row"]');
		const goalRows = menuOn(goalHead);
		expect(ids(goalRows)).toEqual(['open', 'edit', 'pause', 'rotate', 'done', 'rename', 'changes', 'find', 'remove']);
		run(goalRows, 'remove');
		expect(mockStore.openGoalAction).toHaveBeenCalledWith('remove', expect.objectContaining({ lead_thread_id: 'lead-1' }));
		expect(mockStore.removeGoal).not.toHaveBeenCalled();
	});
});
