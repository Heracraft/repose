// The store against a stubbed daemon: goals as a person and the event stream
// change them (docs/interfaces/workspace-goals.md, DECISIONS I-2650).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: 'https://api.repose.test/v1', PUBLIC_WORKSPACE_MODE: 'local' }
}));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt-test-token') }));

import { WorkspaceStore } from './store.svelte';
import { goalsClient } from './goalsClient.svelte';
import { GOAL_LIST, GOAL_LOG } from './shallowRouter';
import { createGroup, GOAL_RAIL_STORAGE_KEY, makeThreadKey, SIDEBAR_ORG_STORAGE_KEY } from './sidebarOrg';
import type { Goal, ThreadDetail } from './types';
import { forgetDaemon } from './daemonFeatures';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(status === 204 ? null : JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

function thread(id: string, over: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		id,
		machine: 'devbox',
		title: id,
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-22T10:00:00Z',
		turns: [],
		queue: [],
		pending_approvals: [],
		...over
	};
}

function goal(over: Partial<Goal> = {}): Goal {
	return {
		lead_thread_id: 'lead',
		machine: 'devbox',
		text: 'Let customers pay invoices by card',
		name: '',
		now: '',
		steps: [],
		decisions: [],
		thread_ids: ['lead'],
		created_at: '2026-12-22T10:00:00Z',
		updated_at: '2026-12-22T10:00:00Z',
		revision: 1,
		...over
	};
}

describe('goals in the store', () => {
	const originalFetch = globalThis.fetch;
	const originalEventSource = globalThis.EventSource;
	let store: WorkspaceStore;
	let threads: ThreadDetail[];
	let goals: Goal[];
	let goalsStatus: number;
	let pauseStatus: number;
	let calls: { url: string; method: string; body: Record<string, unknown> }[];
	let listened: Record<string, (ev: { data: string }) => void>;

	const emit = (type: string, payload: unknown) =>
		listened[type]?.({ data: JSON.stringify({ type, machine: 'devbox', payload }) });
	const groups = () => store.readSidebarOrg().groups;

	beforeEach(async () => {
		localStorage.clear();
		goalsClient.reset();
		const { workspaceMode } = await import('./mode.svelte');
		workspaceMode.setModeForTest('local');
		threads = [thread('lead'), thread('other')];
		goals = [];
		goalsStatus = 200;
		pauseStatus = 200;
		calls = [];
		listened = {};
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
		(globalThis as unknown as { EventSource: unknown }).EventSource = FakeEventSource;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input).split('?')[0];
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
			if (url.endsWith('/goals')) {
				if (goalsStatus !== 200) return jsonResponse({ error: 'not found' }, goalsStatus);
				if (method === 'POST') {
					const lead = typeof body.thread_id === 'string' ? body.thread_id : 'new-lead';
					const made = goal({ lead_thread_id: lead, thread_ids: [lead], text: String(body.text) });
					goals.push(made);
					if (!threads.some((t) => t.id === lead)) threads.push(thread(lead, { status: 'working' }));
					return jsonResponse({ goal: made, thread: threads.find((t) => t.id === lead) });
				}
				return jsonResponse({ goals });
			}
			const g = url.match(/\/goals\/([^/]+)(?:\/(pause|resume))?$/);
			if (g) {
				const held = goals.find((x) => x.lead_thread_id === g[1]);
				if (!held) return jsonResponse({ error: 'no such goal' }, 404);
				if (method === 'DELETE') {
					goals = goals.filter((x) => x !== held);
					return jsonResponse(null, 204);
				}
				if (g[2] && pauseStatus !== 200) return jsonResponse({ error: 'busy' }, pauseStatus);
				const next = {
					...held,
					revision: held.revision + 1,
					text: method === 'PATCH' ? String(body.text) : held.text,
					paused_at: g[2] === 'pause' ? '2026-12-22T11:00:00Z' : g[2] === 'resume' ? undefined : held.paused_at
				};
				goals = goals.map((x) => (x === held ? next : x));
				return jsonResponse({ goal: next });
			}
			if (url.endsWith('/threads/batch')) {
				const ids = (body.thread_ids ?? body.ids ?? []) as string[];
				threads = threads.map((t) => (ids.includes(t.id) ? { ...t, settled: true, bucket: 'settled' } : t));
				return jsonResponse({ succeeded: ids, failed: [] });
			}
			if (url.includes('/messages')) {
				const id = url.match(/threads\/([^/]+)\/messages/)?.[1];
				return jsonResponse({ thread: { ...threads.find((t) => t.id === id), status: 'working' } });
			}
			if (url.endsWith('/preferences')) return jsonResponse({ usage_reserve: body.usage_reserve ?? 0 });
			const one = url.match(/\/threads\/([^/]+)$/);
			if (one) return jsonResponse({ thread: threads.find((t) => t.id === one[1]) ?? thread(one[1]) });
			if (url.includes('/threads')) return jsonResponse({ threads, queried_machines: ['devbox'] });
			if (url.includes('/agents')) return jsonResponse({ agents: [] });
			if (url.includes('/commands')) return jsonResponse({ commands: [] });
			if (url.includes('/ports')) return jsonResponse({ ports: [] });
			if (url.includes('/terminals')) return jsonResponse({ terminals: [] });
			return jsonResponse({});
		}) as typeof fetch;
		store = new WorkspaceStore();
	});

	afterEach(() => {
		forgetDaemon();
		store.dispose();
		globalThis.fetch = originalFetch;
		(globalThis as unknown as { EventSource: unknown }).EventSource = originalEventSource;
		vi.restoreAllMocks();
	});

	async function boot(): Promise<void> {
		await store.init({ machine: 'devbox', threadId: 'other' });
		await vi.waitFor(() => expect(store.goalsSupportedOn('devbox') || goalsStatus !== 200).toBe(true));
		await vi.waitFor(() => expect(listened['goal.updated']).toBeTruthy());
	}

	it('loads each connected machine’s goals and gives a goal its group', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		await boot();
		expect(store.goals.map((g) => g.lead_thread_id)).toEqual(['lead']);
		await vi.waitFor(() => expect(groups()).toHaveLength(1));
		expect(groups()[0].threadKeys).toEqual([makeThreadKey('devbox', 'lead'), makeThreadKey('devbox', 'other')]);
		expect(store.goalFor(groups()[0].id)?.lead_thread_id).toBe('lead');
		expect(store.goalFor('other')?.lead_thread_id).toBe('lead');
		expect(store.goalFor('nobody')).toBeUndefined();
	});

	it('offers no goals on a daemon that answers 404', async () => {
		goalsStatus = 404;
		await boot();
		expect(store.goalsSupported).toBe(false);
		expect(store.goalsSupportedOn('devbox')).toBe(false);
		expect(store.goals).toEqual([]);
	});

	it('starts a goal: a group named from its words, the Groups view, the lead open', async () => {
		await boot();
		store.railGroupMode = 'recent';
		const made = await store.startGoal({ text: 'Let customers pay invoices by card' });
		expect(calls.find((c) => c.url.endsWith('/goals'))?.body).toEqual({ text: 'Let customers pay invoices by card' });
		expect(store.railGroupMode).toBe('groups');
		expect(store.activeThreadId).toBe(made.lead_thread_id);
		// The goal's page is its lead's thread, in the centre: no panel opens beside it.
		expect(store.inspectorMode).toBeNull();
		expect(store.activeGoal?.lead_thread_id).toBe(made.lead_thread_id);
		const group = groups().find((g) => g.threadKeys.includes(makeThreadKey('devbox', 'new-lead')));
		expect(group?.collapsed).toBe(false);
		expect('Let customers pay invoices by card'.startsWith((group?.name ?? '?').replace(/…$/, ''))).toBe(true);
		expect(store.goalFor(group?.id)?.lead_thread_id).toBe('new-lead');
	});

	it('makes one group when the goal’s event arrives before the answer to Start', async () => {
		await boot();
		const realFetch = globalThis.fetch;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const res = await realFetch(input, init);
			if (String(input).endsWith('/goals') && init?.method === 'POST') {
				// The stream is faster than the POST: the store hears of the goal first.
				emit('thread.updated', thread('new-lead', { status: 'working' }));
				emit('goal.updated', goals[goals.length - 1]);
			}
			return res;
		}) as typeof fetch;
		const mine = createGroup(store.readSidebarOrg(), 'Importer');
		store.commitSidebarOrg(mine.state);
		await store.startGoal({ text: 'Fix the importer' }, { groupId: mine.group?.id });
		expect(groups()).toHaveLength(1);
		expect(groups()[0].threadKeys).toEqual([makeThreadKey('devbox', 'new-lead')]);
	});

	it('gives back only the person’s own queued message, never an agent’s', async () => {
		threads = [
			thread('lead', {
				queue: [
					{ id: 'q-mine', text: 'mine', created_at: '2026-12-22T10:00:00Z' },
					{
						id: 'q-agent',
						text: 'a report',
						created_at: '2026-12-22T10:01:00Z',
						peer_origin: { from_id: 'w', from_name: 'worker' }
					}
				]
			})
		];
		await store.init({ machine: 'devbox', threadId: 'lead' });
		await vi.waitFor(() => expect(store.activeThread?.queue).toHaveLength(2));
		await store.recallLatestQueued();
		const deleted = calls.filter((c) => c.method === 'DELETE').map((c) => c.url);
		expect(deleted.some((u) => u.endsWith('q-mine'))).toBe(true);
		expect(deleted.some((u) => u.endsWith('q-agent'))).toBe(false);
	});

	it('makes an existing thread the lead, in the group that was asked for', async () => {
		await boot();
		const mine = createGroup(store.readSidebarOrg(), 'Importer');
		store.commitSidebarOrg(mine.state);
		const made = await store.startGoal(
			{ text: 'Fix the importer', thread_id: 'lead' },
			{ groupId: mine.group?.id }
		);
		expect(made.lead_thread_id).toBe('lead');
		expect(calls.find((c) => c.url.endsWith('/goals'))?.body.thread_id).toBe('lead');
		expect(groups()).toHaveLength(1);
		expect(groups()[0].threadKeys).toEqual([makeThreadKey('devbox', 'lead')]);
		// The person named this group: the lead's name for the goal does not replace it.
		emit('goal.updated', goal({ revision: 2, text: 'Fix the importer', name: 'Importer fix' }));
		expect(groups()[0].name).toBe('Importer');
	});

	it('applies goal.updated in revision order, and lets the group follow the lead’s name', async () => {
		goals = [goal()];
		await boot();
		await vi.waitFor(() => expect(groups()).toHaveLength(1));
		emit('goal.updated', goal({ revision: 5, name: 'Card payments', now: 'five' }));
		expect(store.goals[0].now).toBe('five');
		expect(groups()[0].name).toBe('Card payments');
		emit('goal.updated', goal({ revision: 4, name: 'Older', now: 'four' }));
		expect(store.goals[0].now).toBe('five');
		expect(groups()[0].name).toBe('Card payments');
	});

	it('puts a new worker in the goal’s group when the event names it', async () => {
		goals = [goal()];
		threads = [thread('lead'), thread('other', { created_at: new Date().toISOString() })];
		await boot();
		await vi.waitFor(() => expect(groups()).toHaveLength(1));
		emit('goal.updated', goal({ revision: 2, thread_ids: ['lead', 'other'] }));
		expect(groups()[0].threadKeys).toContain(makeThreadKey('devbox', 'other'));
		expect(JSON.parse(localStorage.getItem(GOAL_RAIL_STORAGE_KEY) ?? '{}')).toHaveProperty(
			makeThreadKey('devbox', 'lead')
		);
	});

	it('opens a goal as its lead’s thread, and leaves the thread when the goal is removed', async () => {
		goals = [goal()];
		await boot();
		store.openGoal('lead');
		await vi.waitFor(() => expect(store.activeGoal?.lead_thread_id).toBe('lead'));
		expect(store.activeThreadId).toBe('lead');
		expect(store.inspectorMode).toBeNull();
		expect(store.goalListOpen).toBe(false);
		expect(store.goalHistoryKey).toBeNull();
		expect(store.buildUrlQuery()).toBe('?thread=lead');
		emit('goal.removed', { machine: 'devbox', lead_thread_id: 'lead' });
		expect(store.goals).toEqual([]);
		expect(store.activeGoal).toBeUndefined();
		expect(store.activeThreadId).toBe('lead');
		// The group stays: it is the person's.
		expect(JSON.parse(localStorage.getItem(SIDEBAR_ORG_STORAGE_KEY) ?? '{}').groups).toHaveLength(1);
	});

	it('shows a pause at once and takes it back when the daemon refuses', async () => {
		goals = [goal()];
		await boot();
		const paused = store.pauseGoal('lead');
		expect(store.goals[0].paused_at).toBeTruthy();
		await paused;
		expect(store.goals[0].revision).toBe(2);
		expect(store.goals[0].paused_at).toBeTruthy();
		await store.resumeGoal('lead');
		expect(store.goals[0].paused_at).toBeUndefined();

		pauseStatus = 500;
		await expect(store.pauseGoal('lead')).rejects.toThrow();
		expect(store.goals[0].paused_at).toBeUndefined();
	});

	it('edits the words, removes the goal, and messages the lead', async () => {
		goals = [goal()];
		await boot();
		expect((await store.editGoal('lead', { text: 'New words' })).text).toBe('New words');
		await store.messageLead('lead', '  check the webhook first ');
		const sent = calls.find((c) => c.url.includes('/threads/lead/messages'));
		expect(sent?.body).toMatchObject({ text: 'check the webhook first', mode: 'send' });
		await store.removeGoal('lead');
		expect(calls.some((c) => c.method === 'DELETE' && c.url.endsWith('/goals/lead'))).toBe(true);
		expect(store.goals).toEqual([]);
	});

	it('marks a goal’s threads done in one batch and stays on the open thread', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		threads = [thread('lead'), thread('other'), thread('unrelated')];
		await boot();
		expect(store.activeThreadId).toBe('other');
		await store.markGoalThreadsDone('lead');
		const batches = calls.filter((c) => c.url.endsWith('/threads/batch'));
		expect(batches).toHaveLength(1);
		expect(store.threads.filter((t) => t.settled).map((t) => t.id).sort()).toEqual(['lead', 'other']);
		// The person did not ask to go anywhere.
		expect(store.activeThreadId).toBe('other');
	});

	it('renames a goal in one go: its group and its lead’s thread', async () => {
		goals = [goal()];
		await boot();
		await vi.waitFor(() => expect(groups()).toHaveLength(1));
		await store.renameGoal('lead', '  Card payments ');
		expect(groups()[0].name).toBe('Card payments');
		const patch = calls.find((c) => c.method === 'PATCH' && c.url.endsWith('/threads/lead'));
		expect(patch?.body).toEqual({ title: 'Card payments' });
		expect(store.goalNameOf(store.goals[0])).toBe('Card payments');
		// The person named it: the lead's later name for the goal does not replace theirs.
		emit('goal.updated', goal({ revision: 2, name: 'Stripe checkout' }));
		expect(groups()[0].name).toBe('Card payments');
	});

	it('shows the list of all goals in the centre until a thread is chosen', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		await boot();
		store.openGoalList();
		expect(store.goalListOpen).toBe(true);
		expect(store.activeGoal).toBeUndefined();
		expect(store.goalHistoryKey).toBe(GOAL_LIST);
		expect(store.buildUrlQuery()).toContain('goal=*');
		await store.selectThread('devbox', 'lead');
		expect(store.goalListOpen).toBe(false);
		expect(store.activeGoal?.lead_thread_id).toBe('lead');
	});

	it('keeps the lead’s log as a flag on the goal’s address, and drops it on another thread', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		await boot();
		await store.selectThread('devbox', 'lead');
		store.setGoalLog(true);
		expect(store.goalLogOpen).toBe(true);
		expect(store.goalHistoryKey).toBe(GOAL_LOG);
		expect(store.buildUrlQuery()).toBe('?thread=lead&log=1');
		// The goal's name leads back from the log to the page.
		store.openGoal('lead');
		expect(store.goalLogOpen).toBe(false);
		store.setGoalLog(true);
		await store.selectThread('devbox', 'other');
		expect(store.goalLogOpen).toBe(false);
		expect(store.goalHistoryKey).toBeNull();
	});

	it('lands a link from the Goal panel on the goal’s page', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		await boot();
		// `inspector=goal&goal=lead`: the layout reads the lead as the thread to open.
		await store.syncFromUrl({ machine: 'devbox', threadId: 'lead' });
		expect(store.activeGoal?.lead_thread_id).toBe('lead');
		// `thread=other&inspector=goal`: the worker's thread gives way to its goal's page.
		await store.syncFromUrl({ machine: 'devbox', threadId: 'other', goal: { panel: true } });
		await vi.waitFor(() => expect(store.activeThreadId).toBe('lead'));
		// `inspector=goal&goal=*`: the list.
		await store.syncFromUrl({ machine: 'devbox', goal: { list: true } });
		expect(store.goalListOpen).toBe(true);
	});

	it('opens a commit as a step’s proof in the right pane, and never writes it to the address', async () => {
		goals = [goal()];
		await boot();
		await store.selectThread('devbox', 'lead');
		store.openCommit({ machine: 'devbox', sha: '4c1e9a7', threadId: 'lead' });
		expect(store.inspectorMode).toBe('commit');
		expect(store.commitProof?.sha).toBe('4c1e9a7');
		expect(store.buildUrlQuery()).toBe('?thread=lead');
	});

	it('keeps the reserve to 0, 10, 20 or 30 and writes it to the machine', async () => {
		goals = [goal()];
		await boot();
		expect(store.usageReserve).toBe(0);
		await store.setUsageReserve(20);
		expect(calls.find((c) => c.url.endsWith('/preferences'))?.body).toEqual({ usage_reserve: 20 });
		expect(store.usageReserve).toBe(20);
		await store.setUsageReserve(55);
		expect(store.usageReserve).toBe(0);
	});
});

