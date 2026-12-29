import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Machine, ThreadSearchResponse, ThreadSummary } from '$lib/workspace/types';
import { defaultSidebarOrgState } from '$lib/workspace/sidebarOrg';
import { goalUiState } from '$lib/workspace/goalUiState.svelte';

const { storeRef, searchAllMock } = vi.hoisted(() => ({
	storeRef: { current: null as Record<string, unknown> | null },
	searchAllMock: vi.fn<() => Promise<ThreadSearchResponse>>()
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
vi.mock('$lib/workspace/crossThreadSearch', async () => {
	const actual = await vi.importActual<typeof import('$lib/workspace/restingSearch')>(
		'$lib/workspace/restingSearch'
	);
	return {
		...actual,
		searchAllThreads: searchAllMock
	};
});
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
		active_threads: 1,
		...overrides
	};
}

function makeThread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'th-1',
		machine: 'kanali',
		title: 'Active task',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'full',
		status: 'idle',
		bucket: 'ready',
		settled: false,
		pinned: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-28T12:00:00Z',
		...overrides
	};
}

describe('LeftRail stopped-machine search hits and coverage note (I-2765)', () => {
	let target: HTMLDivElement;
	let instance: Record<string, unknown> | null = null;

	beforeEach(() => {
		vi.useFakeTimers();
		target = document.createElement('div');
		document.body.appendChild(target);
		goalUiState.reset();
	});

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target.remove();
		vi.useRealTimers();
		vi.clearAllMocks();
	});

	it('renders title-only stopped hits with Stopped badge, opens via selectThread, and displays restingSearchNote', async () => {
		const selectThread = vi.fn(async () => {});
		const jumpToThreadSearchMatch = vi.fn(async () => {});

		storeRef.current = {
			initialized: true,
			loading: false,
			nowMs: Date.parse('2026-12-28T12:05:00Z'),
			machines: [
				makeMachine({ slug: 'kanali', name: 'kanali', state: 'running' }),
				makeMachine({ slug: 'old-billing', name: 'old-billing', state: 'stopped' })
			],
			threads: [makeThread()],
			queriedMachines: ['kanali'],
			goneThreadKeys: new Set<string>(),
			goals: [],
			goalListOpen: false,
			activeMachineSlug: 'kanali',
			activeThreadId: 'th-1',
			draftNewThread: false,
			orphanApprovals: [],
			allPendingApprovals: [],
			sidebarOrg: defaultSidebarOrgState(),
			wakingSlugs: {},
			wakingTierFor: () => undefined,
			isMachineWaking: () => false,
			isThreadGone: () => false,
			isThreadCachedResting: () => false,
			isMachineCollapsed: () => false,
			setMachineCollapsed: vi.fn(),
			toggleMachineCollapsed: vi.fn(),
			isRegeneratingTitle: () => false,
			formatRemainingTtl: () => '2h',
			readSidebarOrg: (fallback?: unknown) => fallback ?? defaultSidebarOrgState(),
			commitSidebarOrg: vi.fn(),
			isMachineReachable: (slug: string) => slug === 'kanali',
			railGroupMode: 'machine',
			railSortMode: 'updated',
			goalsSupported: false,
			goalsSupportedOn: () => false,
			goalFor: () => undefined,
			getDraft: () => '',
			hasDraftFor: () => false,
			wakingState: null,
			approvals: [],
			pendingApprovals: [],
			terminals: [],
			offline: false,
			inspectorMode: null,
			machineInspectorTab: 'overview',
			newMachineModalOpen: false,
			selectThread,
			jumpToThreadSearchMatch,
			updateSidebarOrg: vi.fn(),
			openGoalList: vi.fn(),
			openNewMachineModal: vi.fn()
		};

		searchAllMock.mockResolvedValue({
			query: 'stripe',
			total_threads: 1,
			total_matches: 1,
			resting_searched: 1,
			resting_titles_only: 1,
			resting_uncached: 0,
			resting_total: 1,
			results: [
				{
					thread: makeThread({
						id: 'thr-stopped-title',
						machine: 'old-billing',
						title: 'Rotate Stripe webhook secret'
					}),
					match_count: 1,
					title_match: true,
					cached: true,
					machine_state: 'stopped',
					matches: [
						{
							turn_idx: -1,
							source: 'title',
							snippet: 'Rotate Stripe webhook secret',
							match_start: 7,
							match_end: 13
						}
					]
				}
			]
		});

		instance = mount(LeftRail, { target, props: {} });
		flushSync();

		// Open the filter bar and type a search query.
		const filterBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label*="Filter"], button[aria-label*="Search"]'
		);
		expect(filterBtn).not.toBeNull();
		filterBtn!.click();
		flushSync();

		const input = target.querySelector<HTMLInputElement>('input[type="text"], input[type="search"]');
		expect(input).not.toBeNull();
		input!.value = 'stripe';
		input!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		await vi.advanceTimersByTimeAsync(250);
		await Promise.resolve();
		flushSync();

		expect(searchAllMock).toHaveBeenCalled();
		expect(target.textContent).toContain('Rotate Stripe webhook secret');
		expect(target.textContent).toContain('Stopped');
		expect(target.textContent).toContain('Searched titles for 1 machine that is not running');

		const row = target.querySelector<HTMLButtonElement>('.rail-msg-row');
		expect(row).not.toBeNull();
		row!.click();
		expect(selectThread).toHaveBeenCalledWith('old-billing', 'thr-stopped-title');
		expect(jumpToThreadSearchMatch).not.toHaveBeenCalled();
	});
});
