import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type {
	FindThreadsResponse,
	Machine,
	PendingApproval,
	ThreadSearchResponse,
	ThreadSearchResult,
	ThreadSummary
} from '$lib/workspace/types';
import { defaultSidebarOrgState } from '$lib/workspace/sidebarOrg';
import { goalUiState } from '$lib/workspace/goalUiState.svelte';

const { storeRef, searchAllMock, findMock } = vi.hoisted(() => ({
	storeRef: { current: null as Record<string, unknown> | null },
	searchAllMock:
		vi.fn<
			(params: { q: string; snippets?: boolean }, signal: AbortSignal) => Promise<ThreadSearchResponse>
		>(),
	findMock:
		vi.fn<(query: string, fleet: unknown, signal: AbortSignal) => Promise<FindThreadsResponse>>()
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
vi.mock('$lib/workspace/api', async () => ({
	...(await vi.importActual<typeof import('$lib/workspace/api')>('$lib/workspace/api')),
	findThreadsByDescription: findMock,
	refreshThreadDigests: vi.fn(async () => {})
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

import { workspaceThreadCache } from '$lib/workspace/threadCache';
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

function makeHit(thread: Partial<ThreadSummary>, overrides: Partial<ThreadSearchResult> = {}): ThreadSearchResult {
	return {
		thread: makeThread(thread),
		match_count: 1,
		matches: [
			{ turn_id: 'turn-3', turn_idx: 3, source: 'reply', snippet: '', match_start: 0, match_end: 0 }
		],
		machine_state: 'running',
		...overrides
	};
}

function response(results: ThreadSearchResult[], rest: Partial<ThreadSearchResponse> = {}): ThreadSearchResponse {
	return { query: '', total_threads: results.length, total_matches: results.length, results, ...rest };
}

describe('LeftRail filter (I-2765, I-2807)', () => {
	let target: HTMLDivElement;
	let instance: Record<string, unknown> | null = null;
	const selectThread = vi.fn(async () => {});
	const jumpToThreadSearchMatch = vi.fn(async () => {});
	const openGlobalSearch = vi.fn();

	beforeEach(() => {
		vi.useFakeTimers();
		localStorage.clear();
		workspaceThreadCache.clear();
		target = document.createElement('div');
		document.body.appendChild(target);
		goalUiState.reset();
		searchAllMock.mockResolvedValue(response([]));
	});

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target.remove();
		workspaceThreadCache.clear();
		vi.useRealTimers();
		vi.resetAllMocks();
	});

	function mountRail(threads: ThreadSummary[], overrides: Record<string, unknown> = {}) {
		const store = $state({
			initialized: true,
			loading: false,
			nowMs: Date.parse('2026-12-28T12:05:00Z'),
			machines: [
				makeMachine({ slug: 'kanali', name: 'kanali', state: 'running' }),
				makeMachine({ slug: 'old-billing', name: 'old-billing', state: 'stopped' })
			],
			threads,
			queriedMachines: ['kanali'],
			goneThreadKeys: new Set<string>(),
			goals: [],
			goalListOpen: false,
			activeMachineSlug: 'kanali',
			activeThreadId: 'none',
			draftNewThread: false,
			orphanApprovals: [] as PendingApproval[],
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
			goalsSupported: true,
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
			openGlobalSearch,
			updateSidebarOrg: vi.fn(),
			openGoalList: vi.fn(),
			openNewMachineModal: vi.fn(),
			...overrides
		});
		storeRef.current = store;
		instance = mount(LeftRail, { target, props: {} });
		flushSync();
		target.querySelector<HTMLButtonElement>('button[aria-label="Filter threads"]')!.click();
		flushSync();
		return store;
	}

	const input = () => target.querySelector<HTMLTextAreaElement>('textarea[aria-label="Filter threads"]')!;

	function type(text: string): void {
		input().value = text;
		input().dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
	}

	function press(key: string, init: KeyboardEventInit = {}, on: Element = input()): void {
		on.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...init }));
		flushSync();
	}

	async function settle(ms = 250): Promise<void> {
		await vi.advanceTimersByTimeAsync(ms);
		await Promise.resolve();
		flushSync();
	}

	const rowIds = () =>
		Array.from(target.querySelectorAll<HTMLElement>('.rail-body [data-nav-id]')).map(
			(el) => el.dataset.navId
		);
	const foot = () => target.querySelector<HTMLElement>('.rail-search-foot');

	it('shows a stopped machine\'s title match with its state, opens it, and says what was covered', async () => {
		mountRail([makeThread()]);
		searchAllMock.mockResolvedValue(
			response(
				[
					makeHit(
						{ id: 'thr-stopped-title', machine: 'old-billing', title: 'Rotate Stripe webhook secret' },
						{
							title_match: true,
							cached: true,
							machine_state: 'stopped',
							matches: [
								{ turn_idx: -1, source: 'title', snippet: '', match_start: 0, match_end: 0 }
							]
						}
					)
				],
				{ resting_searched: 1, resting_titles_only: 1, resting_uncached: 0, resting_total: 1 }
			)
		);
		type('stripe');
		await settle();

		const row = target.querySelector<HTMLButtonElement>('[data-nav-id="hit:old-billing:thr-stopped-title"]')!;
		expect(row.textContent).toContain('Rotate Stripe webhook secret');
		expect(row.textContent).toContain('Stopped');
		const note = target.querySelector('.rail-search-note')!;
		expect(note.textContent).toContain('1 machine');
		expect(row.compareDocumentPosition(note) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

		row.click();
		expect(selectThread).toHaveBeenCalledWith('old-billing', 'thr-stopped-title');
		expect(jumpToThreadSearchMatch).not.toHaveBeenCalled();
	});

	it('lists open and Done matches flat, and brings the sections back when cleared', () => {
		mountRail([
			makeThread({ id: 'done', title: 'Freeze on the Mac mini', settled: true, bucket: 'settled' }),
			makeThread({ id: 'open', title: 'Mac freeze follow-up' }),
			makeThread({ id: 'other', title: 'Landing copy' })
		]);
		const before = rowIds();
		expect(before).toContain('goals:all');
		expect(before).toContain('shelf:settled');

		type('mac  freeze');
		expect(rowIds()).toEqual(['thread:kanali:open', 'thread:kanali:done']);
		const done = target.querySelector('[data-nav-id="thread:kanali:done"]')!;
		expect(done.classList.contains('is-settled')).toBe(true);
		expect(done.textContent).toContain('Done');

		type('');
		expect(rowIds()).toEqual(before);
	});

	it('finds a thread by a file it edited', () => {
		workspaceThreadCache.saveDigests([
			{
				machine: 'kanali',
				id: 'th-1',
				title: '',
				settled: false,
				updated_at: '2026-12-28T12:00:00Z',
				opening_prompt: '',
				last_prompt: '',
				edited_files: ['internal/hostd/snapshot.go']
			}
		]);
		mountRail([makeThread()]);
		type('snapshot');
		expect(rowIds()).toEqual(['thread:kanali:th-1']);
		expect(target.querySelector('.rail-thread')!.textContent).toContain('snapshot.go');
	});

	it('holds the order while a query is on screen', () => {
		const store = mountRail([
			makeThread({ id: 'a', title: 'Billing a', updated_at: '2026-12-28T12:00:00Z' }),
			makeThread({ id: 'b', title: 'Billing b', updated_at: '2026-12-28T11:00:00Z' })
		]);
		type('billing');
		const order = ['thread:kanali:a', 'thread:kanali:b'];
		expect(rowIds()).toEqual(order);

		store.threads[1].updated_at = '2026-12-28T12:04:00Z';
		store.threads[1].status = 'working';
		store.threads[1].bucket = 'active';
		flushSync();
		expect(rowIds()).toEqual(order);
		expect(target.querySelector<HTMLElement>('[data-nav-id="thread:kanali:b"]')!.dataset.status).toBe(
			'working'
		);

		type('billin');
		expect(rowIds()).toEqual([...order].reverse());
	});

	it('adds conversation matches under the titles, below a line, without excerpts', async () => {
		mountRail([
			makeThread({ id: 'title', title: 'Webhook retries' }),
			makeThread({ id: 'body', title: 'Landing copy' })
		]);
		searchAllMock.mockResolvedValue(
			response([
				makeHit({ id: 'title', title: 'Webhook retries' }),
				makeHit({ id: 'body', title: 'Landing copy' }),
				...Array.from({ length: 10 }, (_, i) => makeHit({ id: `h${i}`, title: `Hit ${i}` }))
			])
		);
		type('webhook');
		expect(rowIds()).toEqual(['thread:kanali:title']);
		expect(searchAllMock).not.toHaveBeenCalled();
		await settle(80);
		expect(searchAllMock.mock.calls[0][0]).toMatchObject({ q: 'webhook', limit: 12, snippets: false });

		const ids = rowIds();
		expect(ids.slice(0, 2)).toEqual(['thread:kanali:title', 'hit:kanali:body']);
		expect(ids).toHaveLength(1 + 8);
		expect(target.querySelector('mark')).toBeNull();
		const line = target.querySelector('.rail-search-hairline')!;
		expect(line.textContent).toBe('');
		expect(line.previousElementSibling?.getAttribute('data-nav-id')).toBe('thread:kanali:title');

		target.querySelector<HTMLButtonElement>('.rail-body .rail-show-more')!.click();
		flushSync();
		expect(rowIds()).toHaveLength(1 + 11);

		target.querySelector<HTMLButtonElement>('[data-nav-id="hit:kanali:body"]')!.click();
		expect(jumpToThreadSearchMatch).toHaveBeenCalledWith('kanali', 'body', {
			query: 'webhook',
			turnId: 'turn-3',
			stepId: undefined
		});
	});

	it('drops the answer to an earlier query', async () => {
		mountRail([makeThread()]);
		searchAllMock.mockResolvedValue(response([makeHit({ id: 'x', title: 'X' })]));
		type('first');
		await settle(80);
		expect(rowIds()).toEqual(['hit:kanali:x']);
		searchAllMock.mockReturnValue(new Promise(() => {}));
		type('second');
		await settle(80);
		expect(rowIds()).toEqual([]);
		expect(foot()).toBeNull();
	});

	it('offers message search on Enter for one word that no thread has', async () => {
		mountRail([makeThread()]);
		type('ECONNRESET');
		expect(foot()).toBeNull();
		press('Enter');
		expect(openGlobalSearch).not.toHaveBeenCalled();
		await settle();
		expect(foot()!.closest('.rail-body')).toBeNull();
		expect(foot()!.querySelectorAll('button')[0].textContent).toContain('Search messages');

		press('Enter');
		expect(openGlobalSearch).toHaveBeenCalledWith('ECONNRESET');
		expect(findMock).not.toHaveBeenCalled();

		findMock.mockReturnValue(new Promise(() => {}));
		press('Enter', { metaKey: true });
		await settle();
		expect(findMock).toHaveBeenCalledWith('ECONNRESET', expect.anything(), expect.anything());
	});

	it('finds by description on Enter and opens the thread it found', async () => {
		workspaceThreadCache.saveDigests([
			{
				machine: 'kanali',
				id: 'found',
				title: 'Lab notes',
				settled: true,
				updated_at: '2026-12-28T12:00:00Z',
				opening_prompt: 'The guest crashes after a freeze',
				last_prompt: '',
				edited_files: []
			}
		]);
		mountRail([
			makeThread(),
			makeThread({ id: 'found', title: 'Lab notes', settled: true, bucket: 'settled' })
		]);
		let answer: (res: FindThreadsResponse) => void = () => {};
		findMock.mockReturnValue(new Promise((resolve) => (answer = resolve)));
		type('the one where sleeping broke');
		expect(foot()!.textContent).toContain('Find by description');
		await settle(3000);
		expect(findMock).not.toHaveBeenCalled();

		press('Enter');
		await settle();
		expect(findMock).toHaveBeenCalledTimes(1);
		expect(target.querySelectorAll('[data-testid="rail-finder-blank"]')).toHaveLength(3);
		press('Enter');
		await settle();
		expect(findMock).toHaveBeenCalledTimes(1);

		answer({ query: '', hits: [{ key: 'kanali::found', machine: 'kanali', id: 'found' }] });
		await settle();
		expect(rowIds()).toEqual(['found:kanali:found']);
		const row = target.querySelector<HTMLElement>('[data-nav-id="found:kanali:found"]')!;
		expect(row.textContent).toContain('The guest crashes after a freeze');

		press('ArrowDown');
		expect(document.activeElement).toBe(row);
		press('Enter', {}, row);
		expect(selectThread).toHaveBeenCalledWith('kanali', 'found');
		press('ArrowUp', {}, row);
		expect(document.activeElement).toBe(input());
	});

	it('cancels the finder on the next keystroke', async () => {
		mountRail([makeThread()]);
		findMock.mockReturnValue(new Promise(() => {}));
		type('the one where sleeping broke');
		press('Enter');
		await settle();
		const signal = findMock.mock.calls[0][2];
		expect(signal.aborted).toBe(false);
		type('the one where sleeping broke t');
		expect(signal.aborted).toBe(true);
		expect(target.querySelector('[data-testid="rail-finder-blank"]')).toBeNull();
	});

	it('says when no thread fits and keeps message search at hand', async () => {
		mountRail([makeThread()]);
		findMock.mockResolvedValue({ query: '', hits: [], fallback: true });
		type('the one where sleeping broke');
		press('Enter');
		await settle();
		expect(target.querySelector('.rail-finder-none')).not.toBeNull();
		expect(foot()!.textContent).toContain('Search messages');
		press('f', { metaKey: true, shiftKey: true });
		expect(openGlobalSearch).toHaveBeenCalledWith('the one where sleeping broke');
	});

	it('leaves Enter to an input method, and never adds a line', async () => {
		mountRail([makeThread()]);
		type('the one where sleeping broke');
		press('Enter', { isComposing: true });
		await settle();
		expect(findMock).not.toHaveBeenCalled();
		const event = new KeyboardEvent('keydown', { key: 'Enter', shiftKey: true, bubbles: true, cancelable: true });
		findMock.mockReturnValue(new Promise(() => {}));
		input().dispatchEvent(event);
		expect(event.defaultPrevented).toBe(true);
	});

	it('clears on Escape', async () => {
		mountRail([makeThread()]);
		type('active');
		press('Escape');
		expect(target.querySelector('textarea')).toBeNull();
		expect(rowIds()).toContain('goals:all');
	});

	it('keeps a question that waits below the results', () => {
		mountRail([makeThread()], {
			orphanApprovals: [
				{
					id: 'apr-1',
					machine: 'kanali',
					kind: 'secret',
					status: 'pending',
					created_at: '2026-12-28T12:00:00Z'
				} as PendingApproval
			]
		});
		expect(rowIds()[0]).toBe('approval:apr-1');
		type('active');
		expect(rowIds()).toEqual(['thread:kanali:th-1', 'approval:apr-1']);
	});
});
