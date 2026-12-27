import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Goal, Machine, ThreadSummary } from '$lib/workspace/types';
import { defaultSidebarOrgState } from '$lib/workspace/sidebarOrg';
import { goalUiState } from '$lib/workspace/goalUiState.svelte';

const { storeRef } = vi.hoisted(() => ({
	storeRef: { current: null as Record<string, unknown> | null }
}));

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

vi.mock('$env/dynamic/public', () => ({
	env: {}
}));

vi.mock('$app/paths', () => ({
	resolve: (p: string) => p
}));

vi.mock('$lib/workspace/mode.svelte', () => ({
	workspaceMode: { isHosted: true, isLocal: false }
}));

vi.mock('$lib/billing.svelte', () => ({
	billingStore: { info: undefined, me: undefined, mode: 'unknown', refresh: async () => {} }
}));

vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), {
		success: vi.fn(),
		error: vi.fn()
	})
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
	)
}));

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
	openStartGoalDialog: vi.fn(),
	goalReveal: null,
	railSortMode: 'updated' as 'updated' | 'created' | 'activity',
	sidebarOrg: defaultSidebarOrgState(),
	wakingState: null as { slug: string; threadId?: string } | null,
	orphanApprovals: [] as unknown[],
	approvals: [] as unknown[],
	pendingApprovals: [] as unknown[],
	allPendingApprovals: [] as unknown[],
	terminals: [] as unknown[],
	nowMs: Date.parse('2026-12-20T10:05:00Z'),
	offline: false,
	loading: false,
	inspectorMode: 'none' as string,
	machineInspectorTab: 'overview' as string,
	newMachineModalOpen: false,
	readSidebarOrg: vi.fn((fallback?: unknown) => fallback ?? defaultSidebarOrgState()),
	commitSidebarOrg: vi.fn(),
	isThreadCachedResting: vi.fn(() => false),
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
	settleThread: vi.fn<(_m: string, id: string, settled: boolean) => Promise<void>>(async () => {}),
	updateThreadSettings: vi.fn(async () => {}),
	toggleThreadSubscribed: vi.fn(async () => {}),
	setThreadRailPosition: vi.fn(async () => {}),
	renameThread: vi.fn(async () => {}),
	regenerateThreadTitle: vi.fn(async () => {}),
	deleteThread: vi.fn(async () => {}),
	openMachineAccess: vi.fn(async () => {}),
	openInspector: vi.fn()
});

storeRef.current = mockStore as unknown as Record<string, unknown>;

async function flushRaf(): Promise<void> {
	await new Promise<void>((resolve) => {
		queueMicrotask(() => {
			setTimeout(() => resolve(), 30);
		});
	});
}

function resetStore(): void {
	goalUiState.reset();
	mockStore.machines = [makeMachine()];
	mockStore.threads = [
		makeThread({ id: 'th-1', title: 'First thread', updated_at: '2026-12-20T10:03:00Z' }),
		makeThread({ id: 'th-2', title: 'Second thread', updated_at: '2026-12-20T10:02:00Z' }),
		makeThread({ id: 'th-3', title: 'Third thread', updated_at: '2026-12-20T10:01:00Z' }),
		makeThread({
			id: 'th-done',
			title: 'Older settled',
			settled: true,
			bucket: 'settled',
			updated_at: '2026-12-20T08:00:00Z'
		})
	];
	mockStore.goals = [];
	mockStore.goalsSupported = false;
	mockStore.goalListOpen = false;
	mockStore.goalsSupportedOn.mockReturnValue(false);
	mockStore.openGoal.mockReset();
	mockStore.openGoalList.mockReset();
	mockStore.openStartGoalDialog.mockReset();
	mockStore.activeMachineSlug = 'kanali';
	mockStore.activeThreadId = 'th-1';
	mockStore.railGroupMode = 'machine';
	mockStore.settleThread.mockReset();
}

describe('LeftRail settle focus recovery', () => {
	let target: HTMLDivElement | null = null;
	let instance: Record<string, unknown> | null = null;

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target?.remove();
		target = null;
		vi.restoreAllMocks();
	});

	it('recovers focus without scrolling and never jumps to Done when settling with Done expanded', async () => {
		resetStore();
		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		// Expand Done shelf first (which also focuses shelf:settled).
		const doneToggle = target.querySelector<HTMLButtonElement>('[data-nav-id="shelf:settled"]')!;
		doneToggle.focus();
		doneToggle.click();
		flushSync();
		expect(doneToggle.getAttribute('aria-expanded')).toBe('true');

		const focusCalls: Array<{ navId: string | undefined; opts: FocusOptions | undefined }> = [];
		const origFocus = HTMLElement.prototype.focus;
		vi.spyOn(HTMLElement.prototype, 'focus').mockImplementation(function (
			this: HTMLElement,
			opts?: FocusOptions
		) {
			focusCalls.push({ navId: this.dataset.navId, opts });
			return origFocus.call(this, opts);
		});

		mockStore.settleThread.mockImplementation(async (_m: string, id: string, settled: boolean) => {
			mockStore.threads = mockStore.threads.map((t) =>
				t.id === id ? { ...t, settled, bucket: settled ? 'settled' : 'ready' } : t
			);
			flushSync();
		});

		// Click "Mark done" directly on the second row without focusing the row div first.
		const row2 = target.querySelector<HTMLElement>('[data-nav-id="thread:kanali:th-2"]')!;
		const doneBtn = row2.querySelector<HTMLButtonElement>('button[aria-label="Mark done"]')!;
		doneBtn.focus();
		focusCalls.length = 0;
		doneBtn.click();
		// The rail moves focus on an animation frame, which a busy machine delays.
		await vi.waitFor(() => expect(focusCalls.length).toBeGreaterThan(0));
		await flushRaf();
		const recovered = focusCalls[focusCalls.length - 1];
		expect(recovered.navId).toBe('thread:kanali:th-3');
		expect(recovered.opts).toEqual({ preventScroll: true });
	});

	it('does not jump focus to shelf:settled across the two-step active-thread settle transition', async () => {
		resetStore();
		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		const row1 = target.querySelector<HTMLElement>('[data-nav-id="thread:kanali:th-1"]')!;
		row1.focus();
		flushSync();

		const focusCalls: Array<{ navId: string | undefined; opts: FocusOptions | undefined }> = [];
		const origFocus = HTMLElement.prototype.focus;
		vi.spyOn(HTMLElement.prototype, 'focus').mockImplementation(function (
			this: HTMLElement,
			opts?: FocusOptions
		) {
			focusCalls.push({ navId: this.dataset.navId, opts });
			return origFocus.call(this, opts);
		});

		// Mirror store.settleThread: first thread.settled flips true while still active (mounts activeSettledThread under Done),
		// then activeThreadId switches to the next open thread before the animation frame runs.
		mockStore.settleThread.mockImplementation(async (_m: string, id: string, settled: boolean) => {
			mockStore.threads = mockStore.threads.map((t) =>
				t.id === id ? { ...t, settled, bucket: settled ? 'settled' : 'ready' } : t
			);
			flushSync();
			await Promise.resolve();
			mockStore.activeThreadId = 'th-2';
			flushSync();
		});

		const doneBtn = row1.querySelector<HTMLButtonElement>('button[aria-label="Mark done"]')!;
		doneBtn.focus();
		focusCalls.length = 0;
		doneBtn.click();
		// The rail moves focus on an animation frame, which a busy machine delays.
		await vi.waitFor(() => expect(focusCalls.length).toBeGreaterThan(0));
		await flushRaf();
		const recovered = focusCalls[focusCalls.length - 1];
		expect(recovered.navId).toBe('thread:kanali:th-2');
		expect(recovered.opts).toEqual({ preventScroll: true });
	});

	it('renders persistent Goals entry in machine mode, supports whole-row click, chevron fold, and keyboard open (UX-13, UX-14, UX-16)', () => {
		resetStore();
		const goal: Goal = {
			lead_thread_id: 'lead-1',
			machine: 'kanali',
			text: 'Ship auth refactor',
			name: 'Auth refactor',
			now: 'Writing tests',
			steps: [
				{ id: 's1', title: 'Design', state: 'done', changed_at: '2026-12-20T10:00:00Z' },
				{ id: 's2', title: 'Tests', state: 'doing', thread_id: 'w-1', changed_at: '2026-12-20T10:01:00Z' }
			],
			decisions: [],
			thread_ids: ['lead-1', 'w-1'],
			created_at: '2026-12-20T09:00:00Z',
			updated_at: '2026-12-20T10:01:00Z',
			revision: 2
		};
		mockStore.goalsSupported = true;
		mockStore.goalsSupportedOn.mockReturnValue(true);
		mockStore.goals = [goal];
		mockStore.threads = [
			makeThread({ id: 'lead-1', title: 'Auth refactor' }),
			makeThread({ id: 'w-1', title: 'Write tests', status: 'working' }),
			makeThread({ id: 'th-1', title: 'Standalone thread' })
		];

		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		// Persistent top Goals bar + New goal button exist in machine mode.
		const goalsEntry = target.querySelector<HTMLButtonElement>('[data-testid="rail-goals-entry"]');
		expect(goalsEntry).toBeTruthy();
		goalsEntry!.click();
		expect(mockStore.openGoalList).toHaveBeenCalledTimes(1);

		const newGoalBtn = target.querySelector<HTMLButtonElement>('[data-testid="rail-new-goal"]');
		expect(newGoalBtn).toBeTruthy();
		newGoalBtn!.click();
		expect(mockStore.openStartGoalDialog).toHaveBeenCalledTimes(1);

		// Goal lead and worker do not duplicate inside the flat machine thread list.
		const machineThreads = target.querySelectorAll('.rail-machine-threads [data-nav-id^="thread:"]');
		expect(Array.from(machineThreads).map((el) => (el as HTMLElement).dataset.navId)).toEqual([
			'thread:kanali:th-1'
		]);

		// Clicking anywhere on the goal row (including progress badge) opens the goal.
		const goalRow = target.querySelector<HTMLElement>('[data-testid="rail-goal-row"]')!;
		expect(goalRow).toBeTruthy();
		const progressEl = goalRow.querySelector<HTMLElement>('[data-testid="rail-goal-progress"]')!;
		expect(progressEl.textContent).toContain('1/2');
		progressEl.click();
		expect(mockStore.openGoal).toHaveBeenCalledWith('lead-1', { machine: 'kanali' });

		// Dedicated chevron button folds/unfolds workers without triggering openGoal.
		mockStore.openGoal.mockClear();
		const foldBtn = goalRow.querySelector<HTMLButtonElement>('[data-testid="rail-goal-fold-btn"]')!;
		expect(foldBtn.getAttribute('aria-expanded')).toBe('true');
		foldBtn.click();
		flushSync();
		expect(mockStore.openGoal).not.toHaveBeenCalled();
		expect(foldBtn.getAttribute('aria-expanded')).toBe('false');

		// Keyboard ArrowRight expands workers and Enter opens the goal.
		goalRow.focus();
		goalRow.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
		flushSync();
		expect(foldBtn.getAttribute('aria-expanded')).toBe('true');

		goalRow.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
		flushSync();
		expect(mockStore.openGoal).toHaveBeenCalledWith('lead-1', { machine: 'kanali' });
	});

	it('shows the updated goal title in Groups mode and settled lead rows even if group.name still holds the prompt', () => {
		const goal: Goal = {
			lead_thread_id: 'lead-1',
			machine: 'kanali',
			text: 'Investigate why the left sidebar still shows the prompt text',
			name: 'Sync sidebar goal titles',
			now: 'Updating left rail',
			steps: [],
			decisions: [],
			thread_ids: ['lead-1'],
			created_at: '2026-12-20T09:00:00Z',
			updated_at: '2026-12-20T10:01:00Z',
			revision: 2
		};
		const groupOrg = {
			...defaultSidebarOrgState(),
			groups: [
				{
					id: 'goal-kanali-lead-1',
					name: 'Investigate why the left…',
					pinned: false,
					collapsed: false,
					threadKeys: ['kanali:lead-1'],
					createdAt: '2026-12-20T09:00:00Z',
					updatedAt: '2026-12-20T09:00:00Z'
				}
			]
		};
		let currentOrg = groupOrg;
		mockStore.railGroupMode = 'groups';
		mockStore.goalsSupported = true;
		mockStore.goalsSupportedOn.mockReturnValue(true);
		mockStore.goals = [goal];
		mockStore.threads = [makeThread({ id: 'lead-1', title: 'Investigate why the left sidebar...' })];
		mockStore.readSidebarOrg.mockImplementation(() => currentOrg);
		mockStore.commitSidebarOrg.mockImplementation((next) => {
			currentOrg = next as typeof groupOrg;
		});
		localStorage.setItem('repose.ws.sidebarOrg.v1', JSON.stringify(groupOrg));

		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		const groupNameEl = target.querySelector<HTMLElement>('[data-testid="rail-goal-row"] .rail-group-name');
		expect(groupNameEl?.textContent?.trim()).toBe('Sync sidebar goal titles');
		expect(groupNameEl?.getAttribute('title')).toBe('Sync sidebar goal titles');

		// Settled goal leads rendered in the Done shelf also show the goal's current title.
		mockStore.threads = [
			makeThread({ id: 'lead-1', title: 'Investigate why the left sidebar...', settled: true, bucket: 'settled' })
		];
		flushSync();
		const doneToggle = target.querySelector<HTMLButtonElement>('[data-nav-id="shelf:settled"]')!;
		doneToggle.click();
		flushSync();
		const settledTitleEl = target.querySelector<HTMLElement>('.rail-shelf-rows .rail-thread-title');
		expect(settledTitleEl?.textContent?.trim()).toBe('Sync sidebar goal titles');
	});

	it('uses resolved goal titles with ellipsis and full-title tooltip in the thread Move to group menu', () => {
		const longTitle = 'Compare Repose Workspace vs T3 Code: 10 real workflows & UX gap audit';
		const goal: Goal = {
			lead_thread_id: 'lead-1',
			machine: 'kanali',
			text: 'Old prompt text that never synced into group name',
			name: longTitle,
			now: '',
			steps: [],
			decisions: [],
			thread_ids: ['lead-1'],
			created_at: '2026-12-20T09:00:00Z',
			updated_at: '2026-12-20T10:01:00Z',
			revision: 2
		};
		const groupOrg = {
			...defaultSidebarOrgState(),
			groups: [
				{
					id: 'goal-kanali-lead-1',
					name: 'Old prompt text that never…',
					pinned: false,
					collapsed: false,
					threadKeys: ['kanali:lead-1'],
					createdAt: '2026-12-20T09:00:00Z',
					updatedAt: '2026-12-20T09:00:00Z'
				}
			]
		};
		let currentOrg = groupOrg;
		mockStore.railGroupMode = 'machine';
		mockStore.goalsSupported = true;
		mockStore.goalsSupportedOn.mockReturnValue(true);
		mockStore.goals = [goal];
		mockStore.threads = [
			makeThread({ id: 'lead-1', title: longTitle }),
			makeThread({ id: 'th-1', title: 'Fix subthread spacing' })
		];
		mockStore.readSidebarOrg.mockImplementation(() => currentOrg);
		mockStore.commitSidebarOrg.mockImplementation((next) => {
			currentOrg = next as typeof groupOrg;
		});
		localStorage.setItem('repose.ws.sidebarOrg.v1', JSON.stringify(groupOrg));

		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		const threadRow = target.querySelector<HTMLElement>('[data-nav-id="thread:kanali:th-1"]')!;
		const menuBtn = threadRow.querySelector<HTMLButtonElement>('button[aria-label="Thread actions"]')!;
		menuBtn.click();
		flushSync();

		const groupItem = target.querySelector<HTMLButtonElement>('.rail-pop [role="menuitemradio"]')!;
		expect(groupItem).toBeTruthy();
		expect(groupItem.getAttribute('title')).toBe(longTitle);
		expect(groupItem.querySelector('.rail-pop-ellipsis')?.textContent?.trim()).toBe(longTitle);
	});
});
