import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Machine, PendingApproval, ThreadSummary } from './types';

// jsdom has no showModal/close on <dialog>, no ResizeObserver and no matchMedia.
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
	workspaceMode: { isHosted: false, isLocal: true, projectIdForSlug: () => undefined }
}));

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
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

import { toast } from 'svelte-sonner';
import * as api from './api';
import { inboxBulkSelect } from './bulkSelect.svelte';
import LeftRail from './components/shell/LeftRail.svelte';
import MobileInboxView from './components/shell/MobileInboxView.svelte';
import type { SidebarOrgState } from './sidebarOrg';
import { forgetDaemon } from './daemonFeatures';

type Target = { machine: string; id: string };
type BatchResult = { succeeded: Target[]; failed: Array<Target & { error: string }> };

const NOW = Date.parse('2026-12-21T12:00:00Z');
const DAY = 24 * 60 * 60 * 1000;

const mockStore = $state({
	initialized: true,
	nowMs: NOW,
	machines: [] as Machine[],
	threads: [] as ThreadSummary[],
	queriedMachines: [] as string[],
	allPendingApprovals: [] as PendingApproval[],
	orphanApprovals: [] as PendingApproval[],
	activeMachineSlug: 'kanali' as string | undefined,
	activeThreadId: undefined as string | undefined,
	draftNewThread: false,
	wakingState: null,
	refreshing: false,
	railGroupMode: 'recent' as 'machine' | 'groups' | 'recent',
	sidebarOrgNonce: 0,
	goals: [],
	goalsSupported: false,
	goalsSupportedOn: vi.fn(() => false),
	goalFor: vi.fn(() => undefined),
	goalReveal: null,
	inspectorMode: null as string | null,
	machineInspectorTab: 'overview',
	mobileTab: 'inbox',
	paletteOpen: false,
	newMachineModalOpen: false,
	projectSwitcherOpen: false,
	terminals: [] as unknown[],
	readSidebarOrg: vi.fn((fallback?: unknown) => fallback),
	commitSidebarOrg: vi.fn(),
	isThreadCachedResting: vi.fn((t: ThreadSummary) => t.machine === 'frozen'),
	isMachineCollapsed: vi.fn(() => false),
	setMachineCollapsed: vi.fn(),
	isMachineWaking: vi.fn(() => false),
	wakingTierFor: vi.fn(() => undefined),
	isRegeneratingTitle: vi.fn(() => false),
	selectThread: vi.fn(async () => {}),
	selectMachine: vi.fn(async () => {}),
	startDraftThread: vi.fn(),
	settleThread: vi.fn(async () => {}),
	deleteThread: vi.fn(async () => {}),
	updateThreadSettings: vi.fn(async () => {}),
	refreshAll: vi.fn(async () => {}),
	batchThreads: vi.fn(
		async (targets: Target[]): Promise<BatchResult> => ({ succeeded: targets, failed: [] })
	)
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

function makeThread(id: string, overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id,
		machine: 'kanali',
		title: `Thread ${id}`,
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
		// Newest first in the rail: a is the top row.
		updated_at: new Date(NOW - 60_000 * (id.charCodeAt(0) - 96)).toISOString(),
		...overrides
	};
}

/** Five open threads a..e on kanali; a is open in the canvas. */
function resetStore(): void {
	mockStore.machines = [makeMachine()];
	mockStore.threads = ['a', 'b', 'c', 'd', 'e'].map((id) => makeThread(id));
	mockStore.activeMachineSlug = 'kanali';
	mockStore.activeThreadId = 'a';
	mockStore.draftNewThread = false;
	mockStore.railGroupMode = 'recent';
	mockStore.paletteOpen = false;
	mockStore.nowMs = NOW;
}

function mountInHk<Props extends Record<string, unknown>>(Comp: Component<Props>, props?: Props) {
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

async function flushAsync(): Promise<void> {
	for (let i = 0; i < 6; i += 1) await Promise.resolve();
	flushSync();
}

function row(target: HTMLElement, id: string): HTMLElement {
	const el = target.querySelector<HTMLElement>(`[data-nav-id="thread:kanali:${id}"]`);
	expect(el, `row ${id}`).not.toBeNull();
	return el!;
}

function click(el: Element, init: MouseEventInit = {}): void {
	el.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, ...init }));
	flushSync();
}

function pressedIds(target: HTMLElement): string[] {
	return [...target.querySelectorAll<HTMLElement>('.rail-thread[aria-pressed="true"]')].map((el) =>
		el.dataset.navId!.replace('thread:kanali:', '')
	);
}

function strip(target: HTMLElement): HTMLElement | null {
	return target.querySelector<HTMLElement>('[data-testid="ws-bulk-strip"]');
}

function bar(target: HTMLElement): HTMLElement | null {
	return target.querySelector<HTMLElement>('[data-testid="ws-bulk-bar"]');
}

function barAction(target: HTMLElement, action: string): HTMLButtonElement {
	const btn = target.querySelector<HTMLButtonElement>(`[data-bulk-action="${action}"]`);
	expect(btn, `bar action ${action}`).not.toBeNull();
	return btn!;
}

function escape(): void {
	window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
	flushSync();
}

beforeEach(() => {
	vi.clearAllMocks();
	window.localStorage.clear();
	resetStore();
});

afterEach(() => {
	forgetDaemon();
	document.body.innerHTML = '';
});

describe('LeftRail Select mode', () => {
	it('shows no selection chrome until Select mode starts', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			expect(strip(target)).toBeNull();
			// The bar waits hidden and inert, so it can slide in.
			expect(bar(target)?.classList.contains('is-shown')).toBe(false);
			expect(bar(target)?.getAttribute('aria-hidden')).toBe('true');
			expect(target.querySelector('.rail-thread[aria-pressed]')).toBeNull();
			expect(target.querySelector('.rail-thread.is-selecting')).toBeNull();

			click(row(target, 'b'));
			expect(mockStore.selectThread).toHaveBeenCalledWith('kanali', 'b');
			expect(strip(target)).toBeNull();
		} finally {
			cleanup();
		}
	});

	it('Ctrl+Click and Cmd+Click enter Select mode and toggle the row without opening it', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			expect(strip(target)).not.toBeNull();
			expect(pressedIds(target)).toEqual(['b']);
			expect(bar(target)?.classList.contains('is-shown')).toBe(true);

			click(row(target, 'd'), { metaKey: true });
			expect(pressedIds(target)).toEqual(['b', 'd']);

			click(row(target, 'b'), { metaKey: true });
			expect(pressedIds(target)).toEqual(['d']);

			// A plain click toggles too once Select mode is on.
			click(row(target, 'c'));
			expect(pressedIds(target)).toEqual(['c', 'd']);
			expect(mockStore.selectThread).not.toHaveBeenCalled();
		} finally {
			cleanup();
		}
	});

	it('Shift+Click selects the range from the anchor, and from the open thread on entry', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			// Entering with Shift: the open thread (a) is the anchor.
			click(row(target, 'c'), { shiftKey: true });
			expect(pressedIds(target)).toEqual(['a', 'b', 'c']);
			expect(mockStore.selectThread).not.toHaveBeenCalled();

			target.querySelector<HTMLButtonElement>('[data-sweep="clear"]')!.click();
			flushSync();
			expect(pressedIds(target)).toEqual([]);

			// A toggled row becomes the anchor; Shift extends from it, upward as well.
			click(row(target, 'd'));
			click(row(target, 'b'), { shiftKey: true });
			expect(pressedIds(target)).toEqual(['b', 'c', 'd']);
		} finally {
			cleanup();
		}
	});

	it('toggles Select mode from the rail menu and pre-selects from a row menu', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			target.querySelector<HTMLButtonElement>('button[aria-label="View options"]')!.click();
			flushSync();
			const item = target.querySelector<HTMLButtonElement>('[role="menuitemcheckbox"][aria-checked="false"]');
			const selectItem = [...target.querySelectorAll<HTMLButtonElement>('[role="menuitemcheckbox"]')].find(
				(b) => /select/i.test(b.textContent ?? '')
			);
			expect(item).not.toBeNull();
			selectItem!.click();
			flushSync();
			expect(strip(target)).not.toBeNull();
			expect(pressedIds(target)).toEqual([]);
			// Nothing is selected yet, so the action bar stays out of the way.
			expect(bar(target)?.classList.contains('is-shown')).toBe(false);

			// Rows drop their hover actions while selecting, show no checkbox, and still drag.
			expect(target.querySelector('.rail-row-actions')).toBeNull();
			expect(target.querySelector('.ws-bulk-check, .ws-bulk-box')).toBeNull();
			expect(row(target, 'b').getAttribute('draggable')).toBe('true');

			strip(target)!.querySelector<HTMLButtonElement>('.ws-bulk-cancel')!.click();
			flushSync();
			expect(strip(target)).toBeNull();
			expect(row(target, 'b').getAttribute('draggable')).toBe('true');

			row(target, 'c').querySelector<HTMLButtonElement>('button[aria-label="Thread actions"]')!.click();
			flushSync();
			[...target.querySelectorAll<HTMLButtonElement>('.rail-pop [role="menuitem"]')]
				.find((b) => b.textContent?.trim() === 'Select')!
				.click();
			flushSync();
			expect(pressedIds(target)).toEqual(['c']);
		} finally {
			cleanup();
		}
	});

	it('keeps threads on a machine that is not running out of the selection', () => {
		mockStore.machines = [
			makeMachine(),
			makeMachine({
				slug: 'frozen',
				name: 'frozen',
				state: 'running',
				resting: { tier: 'frozen', since: '2026-12-20T00:00:00Z' }
			})
		];
		mockStore.threads = [...mockStore.threads, makeThread('f', { machine: 'frozen' })];
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			const resting = target.querySelector<HTMLElement>('[data-nav-id="thread:frozen:f"]')!;
			expect(resting.getAttribute('aria-disabled')).toBe('true');
			expect(resting.hasAttribute('aria-pressed')).toBe(false);
			expect(resting.title).not.toBe('');
			expect(resting.getAttribute('draggable')).toBe('false');
			click(resting);
			expect(target.querySelectorAll('.rail-thread[aria-pressed="true"]')).toHaveLength(1);
			expect(mockStore.selectThread).not.toHaveBeenCalled();
		} finally {
			cleanup();
		}
	});

	it('the Idle sweep checks old open threads for review and a second press unchecks them', () => {
		const old = new Date(NOW - 5 * DAY).toISOString();
		mockStore.threads = [
			makeThread('a', { updated_at: old }), // open in the canvas: never swept
			makeThread('b', { updated_at: old }),
			makeThread('c', { updated_at: old, pinned: true }),
			makeThread('d', { updated_at: old, status: 'working', bucket: 'active' }),
			makeThread('e'),
			makeThread('g', { updated_at: old })
		];
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'e'), { ctrlKey: true });
			const pill = target.querySelector<HTMLButtonElement>('[data-sweep="idle"]')!;
			expect(pill.querySelector('.ws-bulk-pill-count')?.textContent).toBe('(2)');
			expect(pill.getAttribute('aria-pressed')).toBe('false');

			pill.click();
			flushSync();
			expect(pressedIds(target).sort()).toEqual(['b', 'e', 'g']);
			expect(pill.getAttribute('aria-pressed')).toBe('true');
			expect(mockStore.batchThreads).not.toHaveBeenCalled();

			// Uncheck a keeper, then the sweep is no longer complete.
			click(row(target, 'g'));
			expect(pill.getAttribute('aria-pressed')).toBe('false');

			pill.click();
			flushSync();
			pill.click();
			flushSync();
			expect(pressedIds(target)).toEqual(['e']);
		} finally {
			cleanup();
		}
	});

	it('hides the Idle sweep when nothing matches and All Done when no thread is Done', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			expect(target.querySelector('[data-sweep="idle"]')).toBeNull();
			expect(target.querySelector('[data-sweep="done"]')).toBeNull();
			expect(target.querySelector('[data-sweep="clear"]')).not.toBeNull();
		} finally {
			cleanup();
		}
	});

	it('All Done opens the Done shelf, checks every Done thread, and offers Reopen', async () => {
		mockStore.threads = [
			makeThread('a'),
			makeThread('b'),
			makeThread('x', { settled: true, bucket: 'settled' }),
			makeThread('y', { settled: true, bucket: 'settled' })
		];
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			expect(target.querySelector('[data-nav-id="thread:kanali:x"]')).toBeNull();
			target.querySelector<HTMLButtonElement>('button[aria-label="View options"]')!.click();
			flushSync();
			[...target.querySelectorAll<HTMLButtonElement>('[role="menuitemcheckbox"]')]
				.find((b) => /select/i.test(b.textContent ?? ''))!
				.click();
			flushSync();

			target.querySelector<HTMLButtonElement>('[data-sweep="done"]')!.click();
			flushSync();
			expect(pressedIds(target).sort()).toEqual(['x', 'y']);
			expect(
				target.querySelector('[data-nav-id="shelf:settled"]')?.getAttribute('aria-expanded')
			).toBe('true');

			barAction(target, 'reopen').click();
			await flushAsync();
			expect(mockStore.batchThreads).toHaveBeenCalledTimes(1);
			const [targets, action] = mockStore.batchThreads.mock.calls[0] as unknown as [Target[], string];
			expect(action).toBe('reopen');
			expect(targets.map((t) => t.id).sort()).toEqual(['x', 'y']);
		} finally {
			cleanup();
		}
	});

	it('Mark done runs one batch, leaves Select mode, and its toast undoes it', async () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			click(row(target, 'c'));
			barAction(target, 'settle').click();
			await flushAsync();

			expect(mockStore.batchThreads).toHaveBeenCalledTimes(1);
			expect(mockStore.batchThreads).toHaveBeenCalledWith(
				[
					{ machine: 'kanali', id: 'b' },
					{ machine: 'kanali', id: 'c' }
				],
				'settle'
			);
			expect(strip(target)).toBeNull();

			const toastMock = vi.mocked(toast);
			expect(toastMock).toHaveBeenCalledTimes(1);
			const opts = toastMock.mock.calls[0][1] as { action?: { label: string; onClick: () => void } };
			expect(opts.action?.label).toBe('Undo');
			opts.action!.onClick();
			await flushAsync();
			expect(mockStore.batchThreads).toHaveBeenLastCalledWith(
				[
					{ machine: 'kanali', id: 'b' },
					{ machine: 'kanali', id: 'c' }
				],
				'reopen'
			);
		} finally {
			cleanup();
		}
	});

	it('keeps the failed threads selected when a batch fails in part', async () => {
		mockStore.batchThreads.mockImplementationOnce(async (targets: Target[]) => ({
			succeeded: targets.slice(0, 1),
			failed: targets.slice(1).map((t) => ({ ...t, error: 'thread is busy' }))
		}));
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			click(row(target, 'c'));
			barAction(target, 'settle').click();
			await flushAsync();
			expect(strip(target)).not.toBeNull();
			expect(pressedIds(target)).toEqual(['c']);
			expect(vi.mocked(toast.error)).toHaveBeenCalledTimes(1);
		} finally {
			cleanup();
		}
	});

	it('Delete asks once for every selected thread, warns about working and pinned ones, and runs once', async () => {
		window.localStorage.setItem(
			'repose.ws.sidebarOrg.v1',
			JSON.stringify({
				version: 1,
				groups: [
					{
						id: 'g1',
						name: 'Billing',
						pinned: false,
						collapsed: false,
						threadKeys: ['kanali:b', 'kanali:e'],
						createdAt: '2026-12-01T00:00:00Z',
						updatedAt: '2026-12-01T00:00:00Z'
					}
				]
			})
		);
		mockStore.threads = [
			makeThread('a'),
			makeThread('b', { status: 'working', bucket: 'active' }),
			makeThread('c', { pinned: true }),
			makeThread('d'),
			makeThread('e')
		];
		let release: (() => void) | undefined;
		mockStore.batchThreads.mockImplementationOnce(
			(targets: Target[]) =>
				new Promise<BatchResult>((resolve) => {
					release = () => resolve({ succeeded: targets, failed: [] });
				})
		);
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			click(row(target, 'c'));
			click(row(target, 'd'));
			barAction(target, 'delete').click();
			flushSync();

			const dialogs = target.querySelectorAll<HTMLDialogElement>('dialog[open]');
			expect(dialogs).toHaveLength(1);
			const dialog = dialogs[0];
			expect(dialog.dataset.testid).toBe('ws-confirm-delete-threads');
			expect(dialog.textContent).toContain('3 threads');
			expect(dialog.textContent).toMatch(/1 is working/);
			expect(dialog.textContent).toMatch(/1 is pinned/);
			expect(mockStore.batchThreads).not.toHaveBeenCalled();

			// Escape belongs to the dialog while it is open; Select mode stays.
			escape();
			expect(strip(target)).not.toBeNull();

			const confirm = dialog.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!;
			confirm.click();
			confirm.click();
			await flushAsync();
			expect(mockStore.batchThreads).toHaveBeenCalledTimes(1);
			expect(dialog.open).toBe(true);

			release!();
			await flushAsync();
			const [targets, action] = mockStore.batchThreads.mock.calls[0] as unknown as [Target[], string];
			expect(action).toBe('delete');
			expect(targets.map((t) => t.id).sort()).toEqual(['b', 'c', 'd']);
			expect(dialog.open).toBe(false);
			expect(strip(target)).toBeNull();

			// The deleted thread leaves its group in one commit.
			const commits = mockStore.commitSidebarOrg.mock.calls
				.map((c) => (c as unknown as [SidebarOrgState, string])[0])
				.filter((state) => state.groups[0] && !state.groups[0].threadKeys.includes('kanali:b'));
			expect(commits).toHaveLength(1);
			expect(commits[0].groups[0].threadKeys).toEqual(['kanali:e']);
		} finally {
			cleanup();
		}
	});

	it('Group moves every selected thread in one commit and leaves Select mode', () => {
		window.localStorage.setItem(
			'repose.ws.sidebarOrg.v1',
			JSON.stringify({
				version: 1,
				groups: [
					{
						id: 'g1',
						name: 'Billing',
						pinned: false,
						collapsed: false,
						threadKeys: [],
						createdAt: '2026-12-01T00:00:00Z',
						updatedAt: '2026-12-01T00:00:00Z'
					}
				]
			})
		);
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			click(row(target, 'c'));
			mockStore.commitSidebarOrg.mockClear();
			barAction(target, 'group').click();
			flushSync();
			const menu = target.querySelector<HTMLElement>('.ws-bulk-pop[role="menu"]')!;
			expect(menu).not.toBeNull();

			// Escape closes the menu first and keeps the selection.
			escape();
			expect(target.querySelector('.ws-bulk-pop')).toBeNull();
			expect(pressedIds(target)).toEqual(['b', 'c']);

			barAction(target, 'group').click();
			flushSync();
			target.querySelector<HTMLButtonElement>('.ws-bulk-pop [role="menuitem"]')!.click();
			flushSync();
			const moved = mockStore.commitSidebarOrg.mock.calls
				.map((c) => (c as unknown as [SidebarOrgState, string])[0])
				.filter((state) => state.groups[0]?.threadKeys.length > 0);
			expect(moved).toHaveLength(1);
			expect(moved[0].groups[0].threadKeys).toEqual(['kanali:b', 'kanali:c']);
			expect(strip(target)).toBeNull();
		} finally {
			cleanup();
		}
	});

	describe('dragging the selection', () => {
		function seedGroups(groups: Array<{ id: string; name: string; collapsed?: boolean; threadKeys?: string[] }>) {
			window.localStorage.setItem(
				'repose.ws.sidebarOrg.v1',
				JSON.stringify({
					version: 1,
					groups: groups.map((g) => ({
						pinned: false,
						collapsed: false,
						threadKeys: [],
						createdAt: '2026-12-01T00:00:00Z',
						updatedAt: '2026-12-01T00:00:00Z',
						...g
					}))
				})
			);
			mockStore.railGroupMode = 'groups';
		}

		/** A DataTransfer that holds what the handlers set, as a browser's does. */
		function makeTransfer() {
			const data = new Map<string, string>();
			return {
				effectAllowed: 'none',
				dropEffect: 'none',
				setData: (type: string, value: string) => void data.set(type, value),
				getData: (type: string) => data.get(type) ?? '',
				get types() {
					return [...data.keys()];
				},
				setDragImage: vi.fn()
			};
		}

		function fire(el: Element, type: string, transfer: ReturnType<typeof makeTransfer>): void {
			const event = new Event(type, { bubbles: true, cancelable: true });
			Object.defineProperty(event, 'dataTransfer', { value: transfer });
			el.dispatchEvent(event);
			flushSync();
		}

		function groupBlock(target: HTMLElement, id: string): HTMLElement {
			const el = target.querySelector<HTMLElement>(`.rail-group-block[data-group-id="${id}"]`);
			expect(el, `group ${id}`).not.toBeNull();
			return el!;
		}

		function orgCommits(): SidebarOrgState[] {
			return mockStore.commitSidebarOrg.mock.calls.map(
				(c) => (c as unknown as [SidebarOrgState, string])[0]
			);
		}

		it('moves every selected thread into a collapsed group in one commit, opens it, and leaves Select mode', () => {
			seedGroups([{ id: 'g1', name: 'Billing', collapsed: true }]);
			const { target, cleanup } = mountInHk(LeftRail);
			try {
				click(row(target, 'b'), { ctrlKey: true });
				click(row(target, 'c'));
				click(row(target, 'd'));
				mockStore.commitSidebarOrg.mockClear();

				const transfer = makeTransfer();
				fire(row(target, 'c'), 'dragstart', transfer);
				expect(JSON.parse(transfer.getData('application/x-repose-thread-keys'))).toEqual([
					'kanali:b',
					'kanali:c',
					'kanali:d'
				]);
				expect(transfer.getData('text/plain')).toBe('kanali:c');
				// One picture for the bundle, and it leaves the page with the next frame.
				expect(transfer.setDragImage).toHaveBeenCalledTimes(1);
				// Every selected row lifts; the others stay put.
				for (const id of ['b', 'c', 'd']) {
					expect(row(target, id).classList.contains('is-dragging')).toBe(true);
				}
				expect(row(target, 'e').classList.contains('is-dragging')).toBe(false);

				// A bundle has no place between rows.
				fire(row(target, 'e'), 'dragover', transfer);
				expect(target.querySelector('.is-drop-before, .is-drop-after')).toBeNull();

				const block = groupBlock(target, 'g1');
				fire(block, 'dragover', transfer);
				expect(block.classList.contains('is-drop-target')).toBe(true);
				expect(block.querySelector('[data-testid="ws-bulk-drop-badge"]')?.textContent?.trim()).toBe('+3');

				fire(block, 'drop', transfer);
				const commits = orgCommits();
				expect(commits).toHaveLength(1);
				expect(commits[0].groups[0].threadKeys).toEqual(['kanali:b', 'kanali:c', 'kanali:d']);
				expect(commits[0].groups[0].collapsed).toBe(false);
				expect(strip(target)).toBeNull();
				expect(toast).toHaveBeenCalledWith('Moved 3 threads to Billing');
				expect(groupBlock(target, 'g1').classList.contains('is-landed')).toBe(true);
				expect(groupBlock(target, 'g1').classList.contains('is-drop-target')).toBe(false);

				fire(row(target, 'c'), 'dragend', transfer);
				expect(target.querySelector('.rail-thread.is-dragging')).toBeNull();
			} finally {
				cleanup();
			}
		});

		it('an empty open group says how many threads it will take', () => {
			seedGroups([{ id: 'g1', name: 'Billing' }]);
			const { target, cleanup } = mountInHk(LeftRail);
			try {
				click(row(target, 'b'), { ctrlKey: true });
				click(row(target, 'c'));
				const transfer = makeTransfer();
				fire(row(target, 'b'), 'dragstart', transfer);
				expect(groupBlock(target, 'g1').querySelector('.rail-group-empty')?.textContent).toContain('2');
			} finally {
				cleanup();
			}
		});

		it('moves selected threads out of their groups in one commit when dropped on Ungrouped', () => {
			seedGroups([
				{ id: 'g1', name: 'Billing', threadKeys: ['kanali:b', 'kanali:c'] },
				{ id: 'g2', name: 'Docs', threadKeys: ['kanali:d'] }
			]);
			const { target, cleanup } = mountInHk(LeftRail);
			try {
				click(row(target, 'b'), { ctrlKey: true });
				click(row(target, 'c'));
				click(row(target, 'd'));
				mockStore.commitSidebarOrg.mockClear();

				const transfer = makeTransfer();
				fire(row(target, 'b'), 'dragstart', transfer);
				const ungrouped = target.querySelector<HTMLElement>('.rail-section--ungrouped')!;
				expect(ungrouped).not.toBeNull();
				fire(ungrouped, 'dragover', transfer);
				expect(ungrouped.classList.contains('is-drop-target')).toBe(true);
				fire(ungrouped, 'drop', transfer);

				const commits = orgCommits();
				expect(commits).toHaveLength(1);
				expect(commits[0].groups.flatMap((g) => g.threadKeys)).toEqual([]);
				expect(strip(target)).toBeNull();
				expect(toast).toHaveBeenCalledWith('Removed 3 threads from groups');
			} finally {
				cleanup();
			}
		});

		it('a drop that arrives without a drag start reads the keys from the event', () => {
			seedGroups([{ id: 'g1', name: 'Billing' }]);
			const { target, cleanup } = mountInHk(LeftRail);
			try {
				click(row(target, 'b'), { ctrlKey: true });
				click(row(target, 'c'));
				mockStore.commitSidebarOrg.mockClear();
				const transfer = makeTransfer();
				transfer.setData('application/x-repose-thread-keys', JSON.stringify(['kanali:b', 'kanali:c']));
				fire(groupBlock(target, 'g1'), 'drop', transfer);
				const commits = orgCommits();
				expect(commits).toHaveLength(1);
				expect(commits[0].groups[0].threadKeys).toEqual(['kanali:b', 'kanali:c']);
				expect(strip(target)).toBeNull();
			} finally {
				cleanup();
			}
		});

		it('dragging a row outside the selection moves that row alone and keeps Select mode', () => {
			seedGroups([{ id: 'g1', name: 'Billing' }]);
			const { target, cleanup } = mountInHk(LeftRail);
			try {
				click(row(target, 'b'), { ctrlKey: true });
				click(row(target, 'c'));
				mockStore.commitSidebarOrg.mockClear();
				const transfer = makeTransfer();
				fire(row(target, 'e'), 'dragstart', transfer);
				expect(transfer.setDragImage).not.toHaveBeenCalled();
				expect(row(target, 'b').classList.contains('is-dragging')).toBe(false);
				fire(groupBlock(target, 'g1'), 'drop', transfer);
				const commits = orgCommits();
				expect(commits).toHaveLength(1);
				expect(commits[0].groups[0].threadKeys).toEqual(['kanali:e']);
				expect(pressedIds(target)).toEqual(['b', 'c']);
			} finally {
				cleanup();
			}
		});
	});

	it('Escape leaves Select mode and clears the selection', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			expect(strip(target)).not.toBeNull();
			escape();
			expect(strip(target)).toBeNull();
			expect(bar(target)?.classList.contains('is-shown')).toBe(false);
			expect(target.querySelector('.rail-thread[aria-pressed]')).toBeNull();

			// A second entry starts empty.
			click(row(target, 'c'), { ctrlKey: true });
			expect(pressedIds(target)).toEqual(['c']);
		} finally {
			cleanup();
		}
	});

	it('drops a selected thread that disappears from the list', () => {
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			click(row(target, 'b'), { ctrlKey: true });
			click(row(target, 'c'));
			mockStore.threads = mockStore.threads.filter((t) => t.id !== 'b');
			flushSync();
			expect(pressedIds(target)).toEqual(['c']);
			expect(strip(target)?.querySelector('.ws-bulk-count')?.textContent).toMatch(/^\s*1\b/);
		} finally {
			cleanup();
		}
	});

	it('a group\'s "mark all done" goes out as one batch', async () => {
		window.localStorage.setItem(
			'repose.ws.sidebarOrg.v1',
			JSON.stringify({
				version: 1,
				groups: [
					{
						id: 'g1',
						name: 'Billing',
						pinned: false,
						collapsed: false,
						threadKeys: ['kanali:b', 'kanali:c'],
						createdAt: '2026-12-01T00:00:00Z',
						updatedAt: '2026-12-01T00:00:00Z'
					}
				]
			})
		);
		mockStore.railGroupMode = 'groups';
		const { target, cleanup } = mountInHk(LeftRail);
		try {
			target.querySelector<HTMLButtonElement>('.rail-group-head button[aria-haspopup="menu"]')!.click();
			flushSync();
			[...target.querySelectorAll<HTMLButtonElement>('.rail-pop [role="menuitem"]')]
				.find((b) => /done/i.test(b.textContent ?? ''))!
				.click();
			await flushAsync();
			expect(mockStore.batchThreads).toHaveBeenCalledTimes(1);
			const [targets, action] = mockStore.batchThreads.mock.calls[0] as unknown as [Target[], string];
			expect(action).toBe('settle');
			expect(targets.map((t) => t.id).sort()).toEqual(['b', 'c']);
			expect(mockStore.updateThreadSettings).not.toHaveBeenCalled();
		} finally {
			cleanup();
		}
	});
});

describe('MobileInboxView Select mode', () => {
	function mobRow(target: HTMLElement, title: string): HTMLButtonElement {
		const el = [...target.querySelectorAll<HTMLButtonElement>('button.mob-row')].find((b) =>
			b.textContent?.includes(title)
		);
		expect(el, `row ${title}`).not.toBeUndefined();
		return el!;
	}

	it('the header toggle starts Select mode; a tap checks a row and never opens it', async () => {
		const { target, cleanup } = mountInHk(MobileInboxView);
		try {
			const select = inboxBulkSelect.current;
			expect(select).not.toBeNull();
			expect(strip(target)).toBeNull();

			mobRow(target, 'Thread b').click();
			flushSync();
			expect(mockStore.selectThread).toHaveBeenCalledTimes(1);
			mockStore.selectThread.mockClear();

			select!.enter();
			flushSync();
			expect(strip(target)).not.toBeNull();
			// Cancel lives in the inbox header on a phone.
			expect(strip(target)!.querySelector('.ws-bulk-cancel')).toBeNull();

			mobRow(target, 'Thread b').click();
			mobRow(target, 'Thread c').click();
			flushSync();
			expect(mockStore.selectThread).not.toHaveBeenCalled();
			expect(target.querySelectorAll('button.mob-row[aria-pressed="true"]')).toHaveLength(2);
			expect(target.querySelector('.ws-bulk-check, .ws-bulk-box')).toBeNull();
			expect(bar(target)?.classList.contains('is-shown')).toBe(true);

			barAction(target, 'delete').click();
			flushSync();
			const dialog = target.querySelector<HTMLDialogElement>(
				'dialog[data-testid="ws-confirm-delete-threads"]'
			)!;
			expect(dialog.open).toBe(true);
			dialog.querySelector<HTMLButtonElement>('footer button.hk-btn-danger')!.click();
			await flushAsync();
			expect(mockStore.batchThreads).toHaveBeenCalledWith(
				[
					{ machine: 'kanali', id: 'b' },
					{ machine: 'kanali', id: 'c' }
				],
				'delete'
			);
			expect(select!.active).toBe(false);
			expect(strip(target)).toBeNull();
		} finally {
			cleanup();
		}
		expect(inboxBulkSelect.current).toBeNull();
	});

	it('Mark done runs one batch with Undo, and Escape leaves Select mode', async () => {
		const { target, cleanup } = mountInHk(MobileInboxView);
		try {
			inboxBulkSelect.current!.enter();
			flushSync();
			escape();
			expect(strip(target)).toBeNull();

			inboxBulkSelect.current!.enter();
			flushSync();
			mobRow(target, 'Thread d').click();
			flushSync();
			barAction(target, 'settle').click();
			await flushAsync();
			expect(mockStore.batchThreads).toHaveBeenCalledWith([{ machine: 'kanali', id: 'd' }], 'settle');
			const opts = vi.mocked(toast).mock.calls[0][1] as { action?: { label: string } };
			expect(opts.action?.label).toBe('Undo');
		} finally {
			cleanup();
		}
	});
});

describe('api.batchThreads', () => {
	const realFetch = globalThis.fetch;

	afterEach(() => {
		globalThis.fetch = realFetch;
	});

	function json(status: number, body: unknown): Response {
		return new Response(JSON.stringify(body), {
			status,
			headers: { 'Content-Type': 'application/json' }
		});
	}

	it('posts one batch request and returns its answer', async () => {
		const calls: Array<{ url: string; method: string; body: unknown }> = [];
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			if (String(input).endsWith('/health')) return json(200, { ok: true });
			calls.push({
				url: String(input),
				method: init?.method ?? 'GET',
				body: init?.body ? JSON.parse(String(init.body)) : undefined
			});
			return json(200, { succeeded: ['t1'], failed: [{ id: 't2', error: 'thread is busy' }] });
		}) as typeof fetch;

		const res = await api.batchThreads('kanali', 'settle', ['t1', 't2', 't1']);
		expect(res).toEqual({ succeeded: ['t1'], failed: [{ id: 't2', error: 'thread is busy' }] });
		expect(calls).toHaveLength(1);
		expect(calls[0].url).toMatch(/\/machines\/kanali\/threads\/batch$/);
		expect(calls[0].method).toBe('POST');
		expect(calls[0].body).toEqual({ action: 'settle', thread_ids: ['t1', 't2'] });
	});

	it.each([404, 405])(
		'falls back to one request per thread, four at a time, when the daemon answers %i',
		async (status) => {
			const ids = ['t1', 't2', 't3', 't4', 't5', 't6', 't7'];
			const calls: Array<{ url: string; method: string; body: unknown }> = [];
			let inFlight = 0;
			let peak = 0;
			globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
				const url = String(input);
				const method = init?.method ?? 'GET';
				calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
				if (/\/threads\/batch(\?view=light\S*)?$/.test(url)) return json(status, { error: 'not found' });
				inFlight += 1;
				peak = Math.max(peak, inFlight);
				await new Promise((resolve) => setTimeout(resolve, 2));
				inFlight -= 1;
				if (url.endsWith('/t3')) return json(500, { error: 'disk is full' });
				return json(200, { thread: { id: url.split('/').pop(), machine: 'kanali' }, ok: true });
			}) as typeof fetch;

			const settled = await api.batchThreads('kanali', 'settle', ids);
			expect(settled.succeeded).toEqual(['t1', 't2', 't4', 't5', 't6', 't7']);
			expect(settled.failed).toHaveLength(1);
			expect(settled.failed![0].id).toBe('t3');
			expect(typeof settled.failed![0].error).toBe('string');
			expect(peak).toBeGreaterThan(1);
			expect(peak).toBeLessThanOrEqual(4);
			const perThread = calls.filter((c) => !/\/(threads\/batch|health)$/.test(c.url));
			expect(perThread).toHaveLength(ids.length);
			expect(perThread.every((c) => c.method === 'PATCH')).toBe(true);
			expect(perThread[0].body).toEqual({ settled: true });

			calls.length = 0;
			const reopened = await api.batchThreads('kanali', 'reopen', ['t1']);
			expect(reopened).toEqual({ succeeded: ['t1'] });
			expect(calls.find((c) => c.method === 'PATCH')?.body).toEqual({ settled: false });

			calls.length = 0;
			const deleted = await api.batchThreads('kanali', 'delete', ['t1', 't2']);
			expect(deleted).toEqual({ succeeded: ['t1', 't2'] });
			expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(2);
		}
	);

	it('does not fall back on other errors', async () => {
		const batch = vi.fn(async () => json(500, { error: 'boom' }));
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL) =>
			String(input).endsWith('/health') ? json(200, { ok: true }) : batch()
		) as typeof fetch;
		await expect(api.batchThreads('kanali', 'delete', ['t1'])).rejects.toBeInstanceOf(
			api.WorkspaceApiError
		);
		expect(batch).toHaveBeenCalledTimes(1);
	});
});
