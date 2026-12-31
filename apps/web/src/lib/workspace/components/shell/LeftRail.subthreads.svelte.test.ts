import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Goal, Machine, ThreadSummary } from '$lib/workspace/types';
import { defaultSidebarOrgState } from '$lib/workspace/sidebarOrg';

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

function makeMachine(): Machine {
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
		active_threads: 3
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
	activeThreadId: 'parent' as string | undefined,
	draftNewThread: false,
	railGroupMode: 'machine' as 'recent' | 'machine' | 'groups',
	goals: [] as Goal[],
	goalsSupported: false,
	goalListOpen: false,
	goalReveal: null as { lead: string; n: number } | null,
	allPendingApprovals: [],
	orphanApprovals: [],
	wakingState: null,
	initialized: true,
	refreshing: false,
	paletteOpen: false,
	newMachineModalOpen: false,
	nowMs: Date.parse('2026-12-20T10:05:00Z'),
	sidebarOrgNonce: 0,
	queriedMachines: [] as string[],
	goneThreadKeys: new Set<string>(),
	terminals: [],
	inspectorMode: null as string | null,
	sideThread: null as { machine: string; threadId: string } | null,
	machineInspectorTab: 'overview',
	activeGoal: undefined,
	readSidebarOrg: (fallback?: ReturnType<typeof defaultSidebarOrgState>) =>
		fallback ?? defaultSidebarOrgState(),
	commitSidebarOrg: vi.fn(),
	isThreadCachedResting: () => false,
	isMachineCollapsed: () => false,
	setMachineCollapsed: vi.fn(),
	wakingTierFor: () => undefined,
	goalsSupportedOn: () => false,
	goalFor: () => undefined,
	goalStateOf: () => ({ kind: 'working', label: 'Working', attention: false }),
	goalNameOf: (g: Goal) => g.name || g.text,
	selectThread: vi.fn(async () => {}),
	openSideThread: vi.fn(),
	settleThread: vi.fn(async () => {}),
	batchThreads: vi.fn(async () => ({ succeeded: [], failed: [] })),
	deleteThread: vi.fn(async () => {}),
	renameThread: vi.fn(async () => {}),
	regenerateThreadTitle: vi.fn(async () => {}),
	isRegeneratingTitle: () => false,
	toggleThreadSubscribed: vi.fn(async () => {}),
	updateThreadSettings: vi.fn(async () => {}),
	startDraftThread: vi.fn(),
	selectMachine: vi.fn(),
	openInspector: vi.fn(),
	openMachineAccess: vi.fn(),
	openGoal: vi.fn(),
	openGoalList: vi.fn(),
	openStartGoalDialog: vi.fn(),
	refreshAll: vi.fn(async () => {}),
	runLifecycle: vi.fn(async () => {})
});

let mounted: Record<string, unknown> | null = null;
let host: HTMLDivElement | null = null;

afterEach(() => {
	if (mounted) {
		unmount(mounted);
		mounted = null;
	}
	host?.remove();
	host = null;
	vi.clearAllMocks();
});

function renderRail(): HTMLDivElement {
	storeRef.current = mockStore;
	host = document.createElement('div');
	document.body.appendChild(host);
	mounted = mount(LeftRail, { target: host });
	flushSync();
	return host;
}

describe('LeftRail subthread auto-fold, active reveal, and filtering', () => {
	it('hides completed subagents while inactive, shows a single quiet fold row when active, reveals on trigger, and hides on click away', () => {
		mockStore.threads = [
			makeThread({ id: 'parent', title: 'Cutroom video quality leap' }),
			makeThread({
				id: 'sub-done-1',
				title: 'StartCard Tomi Example',
				parent_thread_id: 'parent',
				is_subagent: true,
				subagent_role: 'researcher',
				status: 'idle',
				bucket: 'ready',
				created_at: '2026-12-20T09:50:00Z',
				updated_at: '2026-12-20T10:00:00Z'
			}),
			makeThread({
				id: 'sub-done-2',
				title: 'Audio loudness pass',
				parent_thread_id: 'parent',
				is_subagent: true,
				subagent_role: 'builder',
				status: 'idle',
				bucket: 'ready',
				created_at: '2026-12-20T09:55:00Z',
				updated_at: '2026-12-20T10:02:00Z'
			}),
			makeThread({ id: 'other', title: 'Bold tweet (branch)' })
		];
		mockStore.activeThreadId = 'other';

		const root = renderRail();
		// Inactive parent with only completed subagents starts folded with no count badge clutter.
		expect(root.querySelector('[data-testid="rail-subagents"]')).toBeNull();
		expect(root.querySelector('[data-testid="rail-sub-toggle"]')).toBeNull();

		// Clicking onto the parent shows one quiet "2 done" trigger without shifting the rail by multiple rows.
		mockStore.activeThreadId = 'parent';
		flushSync();
		const foldBtn = root.querySelector<HTMLButtonElement>('[data-testid="rail-sub-fold"]');
		expect(foldBtn?.textContent).toContain('2 done');
		expect(root.querySelector('[data-testid="rail-subagents"]')?.textContent).not.toContain(
			'StartCard Tomi Example'
		);

		// Triggering "2 done" reveals them and keeps them visible while navigating into a subagent.
		foldBtn!.click();
		flushSync();
		expect(root.querySelector('[data-testid="rail-subagents"]')?.textContent).toContain(
			'StartCard Tomi Example'
		);
		expect(root.querySelector('[data-testid="rail-subagents"]')?.textContent).toContain(
			'Audio loudness pass'
		);

		mockStore.activeThreadId = 'sub-done-1';
		flushSync();
		expect(root.querySelector('[data-testid="rail-subagents"]')?.textContent).toContain(
			'Audio loudness pass'
		);

		// Clicking away to an unrelated thread hides the completed subagents again and resets the reveal.
		mockStore.activeThreadId = 'other';
		flushSync();
		expect(root.querySelector('[data-testid="rail-subagents"]')).toBeNull();

		mockStore.activeThreadId = 'parent';
		flushSync();
		expect(root.querySelector('[data-testid="rail-sub-fold"]')?.textContent).toContain('2 done');
	});

	it('shows a single completed subagent directly when its parent is active', () => {
		mockStore.threads = [
			makeThread({ id: 'parent', title: 'Single child parent' }),
			makeThread({
				id: 'sub-only',
				title: 'Only finished child',
				parent_thread_id: 'parent',
				is_subagent: true,
				status: 'idle',
				bucket: 'ready'
			}),
			makeThread({ id: 'other', title: 'Other thread' })
		];
		mockStore.activeThreadId = 'other';

		const root = renderRail();
		expect(root.querySelector('[data-testid="rail-subagents"]')).toBeNull();

		mockStore.activeThreadId = 'parent';
		flushSync();
		expect(root.querySelector('[data-testid="rail-subagents"]')?.textContent).toContain(
			'Only finished child'
		);
		expect(root.querySelector('[data-testid="rail-sub-fold"]')).toBeNull();
	});

	it('keeps live working subagents visible while folding completed siblings behind an inline trigger', () => {
		mockStore.threads = [
			makeThread({ id: 'parent', title: 'Cutroom video quality leap' }),
			makeThread({
				id: 'sub-done',
				title: 'StartCard Tomi Example',
				parent_thread_id: 'parent',
				is_subagent: true,
				status: 'idle',
				bucket: 'ready',
				created_at: '2026-12-20T09:50:00Z',
				updated_at: '2026-12-20T10:00:00Z'
			}),
			makeThread({
				id: 'sub-working',
				title: 'Render comparison pass',
				parent_thread_id: 'parent',
				is_subagent: true,
				status: 'working',
				bucket: 'active',
				created_at: '2026-12-20T09:58:00Z',
				updated_at: '2026-12-20T10:04:00Z'
			}),
			makeThread({ id: 'other', title: 'Bold tweet (branch)' })
		];
		mockStore.activeThreadId = 'other';

		const root = renderRail();
		const subList = root.querySelector('[data-testid="rail-subagents"]');
		expect(subList).not.toBeNull();
		expect(subList?.textContent).toContain('Render comparison pass');
		expect(subList?.textContent).not.toContain('StartCard Tomi Example');

		const foldBtn = root.querySelector<HTMLButtonElement>('[data-testid="rail-sub-fold"]');
		expect(foldBtn?.textContent).toContain('1 done');
		foldBtn!.click();
		flushSync();
		expect(root.querySelector('[data-testid="rail-subagents"]')?.textContent).toContain(
			'StartCard Tomi Example'
		);
	});

	it('matches nested subthreads when filtering in the rail search box', () => {
		mockStore.threads = [
			makeThread({ id: 'parent', title: 'Cutroom video quality leap' }),
			makeThread({
				id: 'sub-done',
				title: 'UniqueSubthreadNeedle',
				parent_thread_id: 'parent',
				is_subagent: true,
				subagent_role: 'reviewer',
				status: 'idle',
				bucket: 'ready'
			}),
			makeThread({ id: 'other', title: 'Unrelated thread' })
		];
		mockStore.activeThreadId = 'other';

		const root = renderRail();
		const filterBtn = root.querySelector<HTMLButtonElement>('button[aria-label="Filter threads"]');
		expect(filterBtn).not.toBeNull();
		filterBtn!.click();
		flushSync();

		const input = root.querySelector<HTMLTextAreaElement>('textarea[aria-label="Filter threads"]');
		expect(input).not.toBeNull();
		input!.value = 'UniqueSubthreadNeedle';
		input!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		expect(root.textContent).toContain('Cutroom video quality leap');
		expect(root.textContent).toContain('UniqueSubthreadNeedle');
		expect(root.textContent).not.toContain('Unrelated thread');
	});
});
