import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type {
	FindThreadsResponse,
	Machine,
	ThreadSearchResponse,
	ThreadSearchResult,
	ThreadSummary
} from '$lib/workspace/types';

const { storeRef, searchAllMock, findMock, searchFilesMock } = vi.hoisted(() => ({
	storeRef: { current: null as Record<string, unknown> | null },
	searchAllMock: vi.fn<(params: { q: string }) => Promise<ThreadSearchResponse>>(),
	findMock: vi.fn<(query: string) => Promise<FindThreadsResponse>>(),
	searchFilesMock: vi.fn<() => Promise<{ files: string[] }>>()
}));

if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
	Object.defineProperty(window, 'matchMedia', {
		writable: true,
		value: (query: string) => ({
			matches: false,
			media: query,
			addListener: () => {},
			removeListener: () => {},
			addEventListener: () => {},
			removeEventListener: () => {}
		})
	});
}

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
vi.mock('$lib/workspace/mode.svelte', () => ({
	workspaceMode: { isHosted: false, isLocal: true }
}));
vi.mock('$lib/workspace/terminalPanel.svelte', () => ({
	terminalPanel: { scripts: [], scriptsSupported: false }
}));
vi.mock('$lib/workspace/agentLogins.svelte', () => ({ agentLogins: { list: () => [] } }));
vi.mock('$lib/workspace/crossThreadSearch', async () => ({
	...(await vi.importActual<typeof import('$lib/workspace/restingSearch')>(
		'$lib/workspace/restingSearch'
	)),
	searchAllThreads: searchAllMock
}));
vi.mock('$lib/workspace/api', async () => ({
	...(await vi.importActual<typeof import('$lib/workspace/api')>('$lib/workspace/api')),
	findThreadsByDescription: findMock,
	refreshThreadDigests: vi.fn(async () => {}),
	searchFiles: searchFilesMock
}));
vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get: (_target, prop) => storeRef.current?.[prop as string],
			set(_target, prop, value) {
				if (storeRef.current) storeRef.current[prop as string] = value;
				return true;
			}
		}
	)
}));

import CommandPalette from './CommandPalette.svelte';

function makeThread(id: string, title: string, overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id,
		machine: 'kanali',
		title,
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

function response(results: ThreadSearchResult[]): ThreadSearchResponse {
	return { query: '', total_threads: results.length, total_matches: results.length, results };
}

function bodyHit(id: string, title: string): ThreadSearchResult {
	return {
		thread: makeThread(id, title),
		match_count: 1,
		matches: [
			{ turn_id: 'turn-2', turn_idx: 2, source: 'reply', snippet: '', match_start: 0, match_end: 0 }
		]
	};
}

describe('CommandPalette thread search (I-2807)', () => {
	let target: HTMLDivElement;
	let instance: Record<string, unknown> | null = null;
	const selectThread = vi.fn(async () => {});
	const jumpToThreadSearchMatch = vi.fn(async () => {});

	beforeEach(() => {
		vi.useFakeTimers();
		target = document.createElement('div');
		document.body.appendChild(target);
		searchAllMock.mockResolvedValue(response([]));
		searchFilesMock.mockResolvedValue({ files: [] });
	});

	afterEach(() => {
		if (instance) unmount(instance);
		instance = null;
		target.remove();
		vi.useRealTimers();
		vi.resetAllMocks();
	});

	function open(threads: ThreadSummary[]): void {
		const machine = { slug: 'kanali', name: 'kanali', state: 'running', size: 'small' } as Machine;
		const store = $state({
			paletteOpen: true,
			machines: [machine],
			activeMachine: machine,
			activeMachineSlug: 'kanali',
			activeWorktreePath: '',
			threads,
			goals: [],
			ports: [],
			allPendingApprovals: [],
			goalsSupported: false,
			goalsSupportedOn: () => false,
			nowMs: Date.parse('2026-12-28T12:05:00Z'),
			selectThread,
			jumpToThreadSearchMatch,
			openGlobalSearch: vi.fn()
		});
		storeRef.current = store;
		instance = mount(CommandPalette, { target });
		flushSync();
	}

	const field = () => target.querySelector<HTMLInputElement>('.ws-palette-input')!;
	const rows = () =>
		Array.from(target.querySelectorAll('.ws-palette-row')).map(
			(el) => el.querySelector('.ws-palette-title')!.textContent
		);
	const selected = () =>
		target.querySelector('[data-selected="true"] .ws-palette-title')?.textContent;

	function type(text: string): void {
		field().value = text;
		field().dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
	}
	function press(key: string): void {
		field().dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }));
		flushSync();
	}
	async function settle(): Promise<void> {
		await vi.advanceTimersByTimeAsync(250);
		flushSync();
	}

	it('keeps places for Done threads when open ones fill the list', () => {
		open([
			...Array.from({ length: 12 }, (_, i) => makeThread(`o${i}`, `Webhook open ${i}`)),
			...Array.from({ length: 5 }, (_, i) =>
				makeThread(`d${i}`, `Webhook done ${i}`, { settled: true })
			)
		]);
		type('webhook');
		const threads = rows().filter((title) => title?.startsWith('Webhook'));
		expect(threads).toHaveLength(8);
		expect(threads.filter((title) => title?.includes('done'))).toHaveLength(3);
	});

	it('puts late conversation matches last, once each, and jumps to where they matched', async () => {
		open([makeThread('a', 'Webhook retries'), makeThread('b', 'Landing copy')]);
		searchAllMock.mockResolvedValue(
			response([bodyHit('a', 'Webhook retries'), bodyHit('b', 'Landing copy')])
		);
		type('webhook');
		const before = rows();
		await settle();
		expect(searchAllMock).toHaveBeenCalledWith(
			expect.objectContaining({ snippets: false }),
			expect.anything()
		);
		expect(rows()).toEqual([...before, 'Landing copy']);
		expect(target.querySelector('mark')).toBeNull();

		target.querySelectorAll<HTMLButtonElement>('.ws-palette-row')[before.length].click();
		expect(jumpToThreadSearchMatch).toHaveBeenCalledWith(
			'kanali',
			'b',
			expect.objectContaining({ turnId: 'turn-2' })
		);
	});

	it('keeps the selected row when files arrive above it', async () => {
		open([]);
		searchFilesMock.mockResolvedValue({ files: ['docs/search.all.md'] });
		type('search.all');
		const chosen = selected();
		expect(chosen).toBeTruthy();
		await settle();
		expect(rows()[0]).toBe('search.all.md');
		expect(selected()).toBe(chosen);
	});

	it('finds by description in place, and Enter opens the answer', async () => {
		open([makeThread('x', 'Lab notes')]);
		findMock.mockResolvedValue({
			query: '',
			hits: [{ key: 'kanali::x', machine: 'kanali', id: 'x' }]
		});
		type('the one where sleeping broke');
		expect(selected()).toBe('Find by description');
		press('Enter');
		expect(target.querySelector('.ws-palette-modal')).not.toBeNull();
		await settle();
		expect(selected()).toBe('Lab notes');
		press('Enter');
		expect(selectThread).toHaveBeenCalledWith('kanali', 'x');
		expect(target.querySelector('.ws-palette-modal')).toBeNull();
	});
});
