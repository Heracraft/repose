// The store against a stubbed daemon: what a person's clicks on a held thread
// send (docs/interfaces/workspace-usage-limits.md), and what an older daemon
// leaves working.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: 'https://api.repose.test/v1', PUBLIC_WORKSPACE_MODE: 'local' }
}));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt-test-token') }));

import { WorkspaceStore } from './store.svelte';
import { WorkspaceThreadCache } from './threadCache';
import { usageAccounts } from './usageAccounts.svelte';
import type { ThreadDetail } from './types';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

const queue = [
	{ id: 'q1', text: 'then run the tests', created_at: '2026-12-22T01:00:00Z' },
	{ id: 'q2', text: 'then open the PR', created_at: '2026-12-22T01:01:00Z' }
];

function heldThread(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		id: 'thr-1',
		machine: 'devbox',
		title: 'Port the importer',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'error',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 1200,
		output_tokens: 340,
		updated_at: '2026-12-22T01:02:00Z',
		hold: {
			agent: 'claude',
			window: 'five_hour',
			resets_at: '2099-01-01T04:00:00Z',
			continues_at: '2099-01-01T04:00:00Z',
			since: '2026-12-22T01:02:00Z'
		},
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'Port the importer',
				created_at: '2026-12-22T00:40:00Z',
				steps: [],
				assistant_md: "Error: You've hit your limit",
				streaming: false,
				edited_files: [],
				error_code: 'usage_limit',
				limit: { agent: 'claude', window: 'five_hour', resets_at: '2099-01-01T04:00:00Z' },
				context_tokens: 1200,
				output_tokens: 340
			}
		],
		queue,
		pending_approvals: [],
		...overrides
	};
}

function summaryOf(t: ThreadDetail): Record<string, unknown> {
	const rest: Record<string, unknown> = { ...t };
	for (const key of ['turns', 'queue', 'pending_approvals']) delete rest[key];
	return rest;
}

describe('a held thread in the store', () => {
	const originalFetch = globalThis.fetch;
	let store: WorkspaceStore;
	let thread: ThreadDetail;
	let calls: { url: string; method: string; body: Record<string, unknown> }[];
	let usageStatus: number;
	let continueAnswer: () => Response;
	let patchAnswer: Record<string, unknown> | undefined;
	let usageNow: string | undefined;

	beforeEach(async () => {
		usageAccounts.reset();
		store = new WorkspaceStore();
		thread = heldThread();
		calls = [];
		usageStatus = 200;
		patchAnswer = undefined;
		usageNow = undefined;
		const working = () => ({ ...thread, status: 'working' as const, hold: undefined });
		continueAnswer = () => jsonResponse({ thread: working() });
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			const method = (init?.method ?? 'GET').toUpperCase();
			const body = typeof init?.body === 'string' ? JSON.parse(init.body) : {};
			if (method !== 'GET') calls.push({ url, method, body });
			if (url.endsWith('/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'devbox', preview_origin: '' });
			}
			if (url.endsWith('/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'devbox', name: 'devbox', state: 'running', size: 'small', is_local: true }],
					needs_you_count: 0,
					active_count: 0
				});
			}
			if (url.endsWith('/usage') || url.endsWith('/usage/refresh')) {
				return usageStatus === 200
					? jsonResponse({ accounts: [{ agent: 'claude', windows: null, held: 1, waiting: 1 }, 'junk'], now: usageNow })
					: jsonResponse({ error: 'not found' }, usageStatus);
			}
			if (url.endsWith('/continue')) return continueAnswer();
			if (url.includes('/rerun')) return jsonResponse({ thread: { ...working(), queue } });
			if (url.includes('/messages')) {
				return jsonResponse({ thread: { ...thread, queue: [...queue, { id: 'q3', text: body.text, created_at: '' }] } });
			}
			if (/\/threads\/thr-1(\?view=light\S*)?$/.test(url)) {
				if (method === 'PATCH' && patchAnswer) return jsonResponse({ thread: patchAnswer });
				if (method === 'PATCH') {
					const summary = summaryOf(thread);
					return jsonResponse({ thread: { ...summary, hold: { ...thread.hold, continues_at: undefined } } });
				}
				return jsonResponse({ thread });
			}
			if (url.includes('/threads')) return jsonResponse({ threads: [thread] });
			if (url.includes('/agents')) return jsonResponse({ agents: [] });
			if (url.includes('/commands')) return jsonResponse({ commands: [] });
			if (url.includes('/ports')) return jsonResponse({ ports: [] });
			if (url.includes('/terminals')) return jsonResponse({ terminals: [] });
			return jsonResponse({});
		}) as typeof fetch;
		await store.selectMachine('devbox');
		await store.selectThread('devbox', 'thr-1');
	});

	afterEach(() => {
		globalThis.fetch = originalFetch;
		vi.restoreAllMocks();
	});

	it('keeps the queue when the last, limited turn runs again', async () => {
		const seen: number[] = [];
		const run = store.rerunTurn(0, 'Port the importer');
		seen.push(store.activeThread?.queue.length ?? -1);
		await run;
		seen.push(store.activeThread?.queue.length ?? -1);
		expect(seen).toEqual([2, 2]);
	});

	it('continues on the thread’s own agent or a named one', async () => {
		await store.continueThread();
		await store.continueThread('codex');
		const sent = calls.filter((c) => c.url.endsWith('/threads/thr-1/continue'));
		expect(sent.map((c) => c.body)).toEqual([{}, { agent: 'codex' }]);
		expect(store.activeThread?.status).toBe('working');
	});

	it('does not raise when another tab already took the thread on', async () => {
		continueAnswer = () => jsonResponse({ error: 'no usage limit holds this thread', code: 'not_held' }, 409);
		await expect(store.continueThread()).resolves.toBeUndefined();
		continueAnswer = () => jsonResponse({ error: 'the agent is not installed' }, 409);
		await expect(store.continueThread('pi')).rejects.toThrow();
	});

	it('patches whether the thread goes on by itself and shows the answer', async () => {
		await store.setContinueAfterLimit(false);
		const patch = calls.find((c) => c.method === 'PATCH');
		expect(patch?.body).toEqual({ continue_after_limit: false });
		expect(store.activeThread?.hold?.continues_at).toBeUndefined();
		expect(store.activeThread?.queue).toHaveLength(2);
	});

	it('queues a message to a thread held until a time, and tries a steer now', async () => {
		await store.sendMessage('one more thing');
		await store.sendMessage('do this first', { mode: 'steer' });
		const sent = calls.filter((c) => c.url.includes('/messages')).map((c) => c.body.mode);
		expect(sent).toEqual(['queue', 'steer']);
	});

	it('reads accounts once for the machine and drops what is malformed', async () => {
		await usageAccounts.load('devbox', { force: true });
		expect(usageAccounts.list('devbox')).toEqual([{ agent: 'claude', windows: [], held: 1, waiting: 1 }]);
	});

	it('takes the event’s list in place of its own', () => {
		usageAccounts.noteEvent(
			{ type: 'usage.updated', machine: 'devbox', payload: { accounts: [{ agent: 'codex', windows: [] }] } },
			undefined
		);
		expect(usageAccounts.list('devbox').map((a) => a.agent)).toEqual(['codex']);
	});

	it('keeps an event’s list over an answer that was asked for before it', async () => {
		const asked = usageAccounts.load('devbox', { force: true });
		usageAccounts.noteEvent(
			{ type: 'usage.updated', machine: 'devbox', payload: { accounts: [{ agent: 'codex', windows: [] }] } },
			undefined
		);
		await asked;
		expect(usageAccounts.list('devbox').map((a) => a.agent)).toEqual(['codex']);
	});

	it('drops the hold when the daemon’s summary no longer carries one', async () => {
		expect(store.activeThread?.hold).toBeTruthy();
		const summary = { ...summaryOf(thread), hold: undefined };
		// A PATCH answer, and a summary event: both omit an empty hold.
		patchAnswer = { ...summary, status: 'idle' };
		await store.updateThreadSettings({ pinned: true });
		expect(store.activeThread?.hold).toBeUndefined();
		expect(store.threads.find((t) => t.id === 'thr-1')?.hold).toBeUndefined();
	});

	it('reads the machine’s clock from the daemon, for a browser that runs fast', async () => {
		const real = Date.now();
		usageNow = new Date(real - 10 * 60_000).toISOString();
		await usageAccounts.load('devbox', { force: true });
		expect(Math.round((usageAccounts.now('devbox', real) - real) / 60_000)).toBe(-10);
		// A machine that has not said keeps the browser's time.
		expect(usageAccounts.now('other', real)).toBe(real);
	});

	it('runs the turn that went on after a limit again, with no words of the person’s', async () => {
		thread = heldThread({
			hold: undefined,
			turns: [{ ...heldThread().turns[0], prompt: '', system_note: 'Continued after a usage limit' }]
		});
		await store.selectThread('devbox', 'thr-1');
		await store.rerunTurn(0, '');
		expect(calls.some((c) => c.url.includes('/turns/0/rerun'))).toBe(true);
	});

	it('asks the agents once a minute when the picker opens, and at once when the person presses', async () => {
		usageAccounts.reset();
		await usageAccounts.refresh('devbox');
		calls = [];
		await usageAccounts.refresh('devbox');
		const asked = () => calls.filter((c) => JSON.stringify(c).includes('/usage/refresh')).length;
		expect(asked()).toBe(0);
		const read = usageAccounts.refresh('devbox', { pressed: true });
		expect(usageAccounts.reading('devbox')).toBe(true);
		await read;
		expect(asked()).toBe(1);
		expect(usageAccounts.reading('devbox')).toBe(false);
	});

	it('shows no accounts and asks for no read on a daemon without the route', async () => {
		usageStatus = 404;
		await usageAccounts.load('devbox', { force: true });
		expect(usageAccounts.list('devbox')).toEqual([]);
		calls = [];
		await usageAccounts.refresh('devbox');
		expect(calls).toEqual([]);
	});
});

describe('a resting machine’s cached thread', () => {
	it('keeps the queue and the hold', () => {
		localStorage.clear();
		const cache = new WorkspaceThreadCache();
		cache.setDetail(heldThread({ machine: 'frozen-box' }));
		cache.flush();
		const stored = new WorkspaceThreadCache().getDetail('frozen-box', 'thr-1');
		expect(stored?.detail.queue.map((q) => q.id)).toEqual(['q1', 'q2']);
		expect(stored?.detail.hold?.continues_at).toBeTruthy();
	});
});

describe('the event stream', () => {
	it('delivers usage.updated to the page', async () => {
		const api = await import('./api');
		const { workspaceMode } = await import('./mode.svelte');
		workspaceMode.setModeForTest('local');
		const listened: Record<string, (ev: { data: string }) => void> = {};
		class FakeEventSource {
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: { data: string }) => void) | null = null;
			constructor(public url: string) {}
			addEventListener(type: string, fn: (ev: { data: string }) => void) {
				listened[type] = fn;
			}
			close() {}
		}
		const orig = globalThis.EventSource;
		(globalThis as unknown as { EventSource: unknown }).EventSource = FakeEventSource;
		const seen: string[] = [];
		const handle = api.connectEvents({ onEvent: (e) => seen.push(e.type) });
		try {
			await vi.waitFor(() => expect(listened['thread.updated']).toBeTruthy());
			listened['usage.updated']?.({
				data: JSON.stringify({ type: 'usage.updated', machine: 'devbox', payload: { accounts: [] } })
			});
			expect(seen).toEqual(['usage.updated']);
		} finally {
			handle.close();
			(globalThis as unknown as { EventSource: unknown }).EventSource = orig;
		}
	});
});
