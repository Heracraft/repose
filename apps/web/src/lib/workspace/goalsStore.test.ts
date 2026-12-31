// The store against a stubbed daemon: goals as a person and the event stream
// change them (docs/interfaces/workspace-goals.md, DECISIONS I-2650).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: 'https://api.repose.test/v1', PUBLIC_WORKSPACE_MODE: 'local' }
}));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt-test-token') }));

import { WorkspaceStore, type ThreadTarget } from './store.svelte';
import { setWorkspaceFeatureOverride } from './featureFlags';
import { goalsClient } from './goalsClient.svelte';
import { goalUiState } from './goalUiState.svelte';
import { GOAL_LIST, GOAL_LOG } from './shallowRouter';
import { createGroup, GOAL_RAIL_STORAGE_KEY, makeThreadKey, SIDEBAR_ORG_STORAGE_KEY } from './sidebarOrg';
import { forgetDaemon } from './daemonFeatures';
import { workspaceThreadCache } from './threadCache';
import type { AgentOption, ComposerAttachment, Goal, PendingApproval, ThreadDetail, Turn } from './types';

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
		goalUiState.reset();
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
					text: method === 'PATCH' && typeof body.text === 'string' ? body.text : held.text,
					name: method === 'PATCH' && typeof body.name === 'string' ? body.name : held.name,
					paused_at: g[2] === 'pause' ? '2026-12-22T11:00:00Z' : g[2] === 'resume' ? undefined : held.paused_at
				};
				goals = goals.map((x) => (x === held ? next : x));
				return jsonResponse({ goal: next });
			}
			if (/\/threads\/batch(\?view=light\S*)?$/.test(url)) {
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

	it('starts a goal: preserves the chosen rail mode, creates a group, and opens the lead', async () => {
		await boot();
		store.railGroupMode = 'recent';
		const made = await store.startGoal({ text: 'Let customers pay invoices by card' });
		expect(calls.find((c) => c.url.endsWith('/goals'))?.body).toEqual({ text: 'Let customers pay invoices by card' });
		// UX-16: starting a goal respects the user's chosen rail mode instead of forcing 'groups'.
		expect(store.railGroupMode).toBe('recent');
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
		const batches = calls.filter((c) => /\/threads\/batch(\?view=light\S*)?$/.test(c.url));
		expect(batches).toHaveLength(1);
		expect(store.threads.filter((t) => t.settled).map((t) => t.id).sort()).toEqual(['lead', 'other']);
		// The person did not ask to go anywhere.
		expect(store.activeThreadId).toBe('other');
	});

	it('renames a goal in one go: its daemon name, group and lead thread', async () => {
		goals = [goal()];
		await boot();
		await vi.waitFor(() => expect(groups()).toHaveLength(1));
		await store.renameGoal('lead', '  Card payments ');
		expect(groups()[0].name).toBe('Card payments');
		const goalPatch = calls.find((c) => c.method === 'PATCH' && c.url.endsWith('/goals/lead'));
		expect(goalPatch?.body).toEqual({ name: 'Card payments' });
		expect(store.goals[0].name).toBe('Card payments');
		const threadPatch = calls.find((c) => c.method === 'PATCH' && /\/threads\/lead(\?view=light\S*)?$/.test(c.url));
		expect(threadPatch?.body).toEqual({ title: 'Card payments' });
		expect(store.goalNameOf(store.goals[0])).toBe('Card payments');
		// The person named it: the lead's later name for the goal does not replace theirs.
		emit('goal.updated', goal({ revision: 3, name: 'Stripe checkout' }));
		expect(groups()[0].name).toBe('Card payments');
		expect(store.goalNameOf(store.goals[0])).toBe('Card payments');
	});

	it('updates both goalNameOf and the sidebar group when the lead thread auto-generates a title', async () => {
		const spacedPrompt = 'Let   customers   pay invoices by card without leaving checkout';
		goals = [goal({ text: spacedPrompt, name: '' })];
		threads = [thread('lead', { title: 'Let customers pay invoices by card without leaving checkout' })];
		await boot();
		await vi.waitFor(() => expect(groups()).toHaveLength(1));
		expect(groups()[0].name).toBe('Let customers pay invoices by…');

		emit('thread.updated', thread('lead', { title: 'Card invoice payments' }));
		expect(store.goalNameOf(store.goals[0])).toBe('Card invoice payments');
		expect(groups()[0].name).toBe('Card invoice payments');

		emit('goal.updated', goal({ revision: 2, text: spacedPrompt, name: 'Card checkout' }));
		expect(store.goalNameOf(store.goals[0])).toBe('Card checkout');
		expect(groups()[0].name).toBe('Card checkout');
	});

	it('shows the list of all goals in the centre until a thread is chosen', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		await boot();
		store.openGoalList();
		expect(store.goalListOpen).toBe(true);
		expect(store.activeGoal).toBeUndefined();
		expect(store.goalHistoryKey).toBe(GOAL_LIST);
		expect(store.buildUrlQuery()).toContain('goal=*');
		store.closeGoalList();
		expect(store.goalListOpen).toBe(false);
		store.openGoalList();
		await store.selectThread('devbox', 'lead');
		expect(store.goalListOpen).toBe(false);
		expect(store.activeGoal?.lead_thread_id).toBe('lead');
	});

	it('persists per-goal log view across worker/thread switches and openGoal re-entry (UX-1)', async () => {
		goals = [goal({ thread_ids: ['lead', 'other'] })];
		await boot();
		await store.selectThread('devbox', 'lead');
		store.setGoalLog(true);
		expect(store.goalLogOpen).toBe(true);
		expect(store.goalHistoryKey).toBe(GOAL_LOG);
		expect(store.buildUrlQuery()).toBe('?thread=lead&log=1');

		// Clicking openGoal without opts.view preserves persisted log view.
		store.openGoal('lead');
		expect(store.goalLogOpen).toBe(true);

		// Visiting a worker clears log while on the worker, and returning restores log on the goal.
		await store.selectThread('devbox', 'other');
		expect(store.goalLogOpen).toBe(false);
		expect(store.goalHistoryKey).toBeNull();

		await store.selectThread('devbox', 'lead');
		expect(store.goalLogOpen).toBe(true);
		expect(store.goalHistoryKey).toBe(GOAL_LOG);
		expect(store.buildUrlQuery()).toBe('?thread=lead&log=1');

		// Explicit opts.view switches back to page.
		store.openGoal('lead', { view: 'page' });
		expect(store.goalLogOpen).toBe(false);
		expect(store.goalHistoryKey).toBeNull();
	});

	it('keeps ?log=1 in buildUrlQuery before goalsClient resolves on cold reload (UX-1)', async () => {
		// Hold GET /goals pending while init finishes so activeGoal is not loaded yet.
		let resolveGoals: () => void = () => {};
		const realFetch = globalThis.fetch;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input).split('?')[0];
			if (url.endsWith('/goals') && (!init?.method || init.method === 'GET')) {
				await new Promise<void>((r) => (resolveGoals = r));
				return jsonResponse({ goals: [goal()] });
			}
			return realFetch(input, init);
		}) as typeof fetch;

		await store.init({ machine: 'devbox', threadId: 'lead', goal: { log: true } });
		expect(store.activeGoal).toBeUndefined();
		expect(store.goalHistoryKey).toBe(GOAL_LOG);
		expect(store.buildUrlQuery()).toBe('?thread=lead&log=1');
		resolveGoals();
		await vi.waitFor(() => expect(store.activeGoal?.lead_thread_id).toBe('lead'));
		expect(store.goalLogOpen).toBe(true);
	});

	it('opens all changes via openGoalChanges, closes stale commit on unrelated thread switch, and defaults inspector width to 40%', async () => {
		goals = [goal({ thread_ids: ['lead', 'worker'], revision: 3 })];
		threads = [thread('lead'), thread('worker'), thread('unrelated')];
		await boot();
		expect(store.inspectorWidthPct).toBe(40);
		store.inspectorWidthPct = 10;
		expect(store.inspectorWidthPct).toBe(28);
		store.inspectorWidthPct = 90;
		expect(store.inspectorWidthPct).toBe(60);

		await store.selectThread('devbox', 'lead');
		store.openGoalChanges(store.goals[0]);
		expect(store.inspectorMode).toBe('commit');
		expect(store.commitProof).toEqual({
			machine: 'devbox',
			sha: 'r3',
			threadId: 'lead',
			goalLead: 'lead'
		});
		// Switching to a worker in the same goal keeps the commit pane open.
		await store.selectThread('devbox', 'worker');
		expect(store.inspectorMode).toBe('commit');
		// Switching to an unrelated thread closes the stale commit pane.
		await store.selectThread('devbox', 'unrelated');
		expect(store.inspectorMode).toBeNull();
		expect(store.commitProof).toBeNull();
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

function makeTurn(id: string, index: number, over: Partial<Turn> = {}): Turn {
	return {
		id,
		index,
		prompt: `Prompt ${index}`,
		created_at: '2026-12-22T10:00:00Z',
		steps: [],
		blocks: [],
		assistant_md: `Answer ${index}`,
		streaming: false,
		edited_files: [],
		context_tokens: 100,
		output_tokens: 50,
		...over
	};
}

describe('split thread live multi-pane state', () => {
	const originalFetch = globalThis.fetch;
	const originalEventSource = globalThis.EventSource;
	const originalInnerWidth = window.innerWidth;
	let store: WorkspaceStore;
	let threads: ThreadDetail[];
	let agentsCatalog: AgentOption[];
	let calls: { url: string; method: string; body: Record<string, unknown> }[];
	let listened: Record<string, (ev: { data: string }) => void>;

	const emitEvent = (ev: Record<string, unknown>) => {
		const type = String(ev.type);
		listened[type]?.({ data: JSON.stringify(ev) });
	};

	beforeEach(async () => {
		localStorage.clear();
		workspaceThreadCache.clear();
		goalsClient.reset();
		goalUiState.reset();
		Object.defineProperty(window, 'innerWidth', { value: 1440, configurable: true });
		const { workspaceMode } = await import('./mode.svelte');
		workspaceMode.setModeForTest('local');

		agentsCatalog = [
			{
				kind: 'claude',
				label: 'Claude',
				installed: true,
				default_model: 'claude-sonnet-4-6',
				models: [
					{
						id: 'claude-sonnet-4-6',
						label: 'Claude Sonnet 4.6',
						effort_levels: ['low', 'medium', 'high'],
						default_effort: 'medium'
					}
				]
			},
			{
				kind: 'codex',
				label: 'Codex',
				installed: true,
				default_model: 'gpt-5-codex',
				models: [
					{
						id: 'gpt-5-codex',
						label: 'GPT-5 Codex',
						effort_levels: ['low', 'medium', 'high', 'max'],
						default_effort: 'high'
					}
				]
			}
		];

		threads = [
			thread('lead', {
				title: 'Goal Lead',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				effort: 'medium',
				turns: [makeTurn('t-lead-0', 0, { assistant_md: 'Lead initial' })],
				turn_count: 1
			}),
			thread('worker-1', {
				title: 'Worker One',
				agent: 'codex',
				model: 'gpt-5-codex',
				effort: 'high',
				turns: [makeTurn('t-w1-0', 0, { assistant_md: 'Worker 1 initial' })],
				turn_count: 1
			}),
			thread('worker-2', {
				title: 'Worker Two',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				effort: 'low',
				turns: [makeTurn('t-w2-0', 0, { assistant_md: 'Worker 2 initial' })],
				turn_count: 1
			})
		];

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
			const body = typeof init?.body === 'string' && init.body ? JSON.parse(init.body) : {};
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
				return jsonResponse({
					goals: [goal({ lead_thread_id: 'lead', thread_ids: ['lead', 'worker-1', 'worker-2'] })]
				});
			}
			const msgMatch = url.match(/\/threads\/([^/]+)\/messages$/);
			if (msgMatch) {
				const id = msgMatch[1];
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const nextTurn = makeTurn(`srv-turn-${found.turns.length}`, found.turns.length, {
					prompt: String(body.text ?? ''),
					assistant_md: '',
					streaming: true
				});
				const updated: ThreadDetail = {
					...found,
					status: 'working',
					bucket: 'active',
					turns: [...found.turns, nextTurn],
					turn_count: found.turns.length + 1
				};
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({ thread: updated });
			}
			const cancelMatch = url.match(/\/threads\/([^/]+)\/cancel$/);
			if (cancelMatch) {
				const id = cancelMatch[1];
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const updated: ThreadDetail = {
					...found,
					status: 'idle',
					bucket: 'ready',
					turns: found.turns.map((t) => ({ ...t, streaming: false }))
				};
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({ thread: updated });
			}
			const queueDelMatch = url.match(/\/threads\/([^/]+)\/queue\/([^/]+)$/);
			if (queueDelMatch && method === 'DELETE') {
				const [, id, qId] = queueDelMatch;
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const updated: ThreadDetail = {
					...found,
					queue: found.queue.filter((q) => q.id !== qId)
				};
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({ thread: updated });
			}
			const compactMatch = url.match(/\/threads\/([^/]+)\/compact$/);
			if (compactMatch) {
				const id = compactMatch[1];
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const updated: ThreadDetail = {
					...found,
					status: 'working',
					bucket: 'active'
				};
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({ thread: updated });
			}
			const rewindMatch = url.match(/\/threads\/([^/]+)\/rewind$/);
			if (rewindMatch) {
				const id = rewindMatch[1];
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const idx = Number(body.turn_index ?? 0);
				const rewoundTurn = found.turns[idx];
				const updated: ThreadDetail = {
					...found,
					turns: found.turns.slice(0, idx),
					turn_count: idx
				};
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({
					thread: updated,
					prompt: rewoundTurn?.prompt ?? 'Rewound text',
					reverted_files: Boolean(body.revert_files)
				});
			}
			const rerunMatch = url.match(/\/threads\/([^/]+)\/turns\/(\d+)\/rerun$/);
			if (rerunMatch) {
				const id = rerunMatch[1];
				const idx = Number(rerunMatch[2]);
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const updated: ThreadDetail = {
					...found,
					status: 'working',
					bucket: 'active',
					turns: [
						...found.turns.slice(0, idx),
						makeTurn(`rerun-${idx}`, idx, { prompt: String(body.text ?? ''), streaming: true })
					],
					turn_count: idx + 1
				};
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({ thread: updated });
			}
			const continueMatch = url.match(/\/threads\/([^/]+)\/continue$/);
			if (continueMatch) {
				const id = continueMatch[1];
				const found = threads.find((t) => t.id === id) ?? thread(id);
				const updated: ThreadDetail = { ...found, status: 'working', bucket: 'active', hold: undefined };
				threads = threads.map((t) => (t.id === id ? updated : t));
				return jsonResponse({ thread: updated });
			}
			const one = url.match(/\/threads\/([^/]+)$/);
			if (one) {
				const id = one[1];
				const found = threads.find((t) => t.id === id) ?? thread(id);
				if (method === 'PATCH') {
					const updated: ThreadDetail = {
						...found,
						...(body as Partial<ThreadDetail>),
						bucket:
							body.settled === true
								? 'settled'
								: body.settled === false
									? 'ready'
									: found.bucket
					};
					threads = threads.map((t) => (t.id === id ? updated : t));
					return jsonResponse({ thread: updated });
				}
				return jsonResponse({ thread: found });
			}
			if (url.includes('/threads')) return jsonResponse({ threads, queried_machines: ['devbox'] });
			if (url.includes('/agents')) return jsonResponse({ agents: agentsCatalog });
			if (url.includes('/commands')) return jsonResponse({ commands: [] });
			if (url.includes('/ports')) return jsonResponse({ ports: [] });
			if (url.includes('/terminals')) return jsonResponse({ terminals: [] });
			return jsonResponse({});
		}) as typeof fetch;

		store = new WorkspaceStore();
		await store.init({ machine: 'devbox', threadId: 'lead' });
		await vi.waitFor(() => expect(store.activeThread?.id).toBe('lead'));
		await vi.waitFor(() => expect(listened['thread.delta']).toBeTruthy());
	});

	afterEach(() => {
		store.dispose();
		Object.defineProperty(window, 'innerWidth', { value: originalInnerWidth, configurable: true });
		globalThis.fetch = originalFetch;
		(globalThis as unknown as { EventSource: unknown }).EventSource = originalEventSource;
		vi.restoreAllMocks();
	});

	it('delegates openSideThread to selectThread when nestedThreadSplit flag is disabled', async () => {
		setWorkspaceFeatureOverride('nestedThreadSplit', false);
		store.openSideThread('devbox', 'worker-1');
		await vi.waitFor(() => expect(store.activeThreadId).toBe('worker-1'));
		expect(store.inspectorMode).toBeNull();
		expect(store.sideThread).toBeNull();
		expect(store.splitThread).toBeUndefined();
	});

	it('hydrates splitThread from cache, guards stale responses with splitNavSeq, and clears cleanly on close/promote', async () => {
		const cachedW1 = thread('worker-1', {
			title: 'Cached Worker 1',
			turns: [makeTurn('cached-turn', 0, { assistant_md: 'From cache' })]
		});
		workspaceThreadCache.setDetail(cachedW1);

		// Delay worker-1 response so worker-2 resolves first (tests stale response guard).
		let resolveW1: () => void = () => {};
		const realFetch = globalThis.fetch;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input).split('?')[0];
			if (/\/threads\/worker-1(\?view=light\S*)?$/.test(url) && (!init?.method || init.method === 'GET')) {
				await new Promise<void>((r) => (resolveW1 = r));
			}
			return realFetch(input, init);
		}) as typeof fetch;

		store.openSideThread('devbox', 'worker-1');
		expect(store.inspectorMode).toBe('thread');
		expect(store.focusedPane).toBe('split');
		expect(store.splitThread?.id).toBe('worker-1');
		expect(store.splitThread?.title).toBe('Cached Worker 1');
		expect(store.loadingSplitThread).toBe(false);

		// Quickly switch split pane to worker-2 before worker-1 fetch resolves.
		store.openSideThread('devbox', 'worker-2');
		expect(store.sideThread).toEqual({ machine: 'devbox', threadId: 'worker-2' });
		await vi.waitFor(() => expect(store.splitThread?.id).toBe('worker-2'));
		expect(store.loadingSplitThread).toBe(false);

		// Now resolve stale worker-1 response: it must NOT overwrite worker-2!
		resolveW1();
		await new Promise((r) => setTimeout(r, 20));
		expect(store.splitThread?.id).toBe('worker-2');
		expect(store.sideThread?.threadId).toBe('worker-2');

		// Another surface in the dock hides the side thread and keeps it held (I-2759).
		store.openInspector('machine');
		expect(store.focusedPane).toBe('main');
		expect(store.sideThread).toEqual({ machine: 'devbox', threadId: 'worker-2' });
		expect(store.splitThread?.id).toBe('worker-2');
		store.showSideThread();
		expect(store.inspectorMode).toBe('thread');
		expect(store.focusedPane).toBe('split');

		// Hiding the dock keeps it too; closing the side thread lets it go.
		store.inspectorMode = null;
		expect(store.sideThread?.threadId).toBe('worker-2');
		store.showSideThread();
		store.closeSideThread();
		expect(store.inspectorMode).toBeNull();
		expect(store.focusedPane).toBe('main');
		expect(store.sideThread).toBeNull();
		expect(store.splitThread).toBeUndefined();
		expect(store.loadingSplitThread).toBe(false);
		expect(store.splitThreadError).toBeNull();

		// Reopen and promote moves thread to main and clears split state.
		store.openSideThread('devbox', 'worker-2');
		await vi.waitFor(() => expect(store.splitThread?.id).toBe('worker-2'));
		store.promoteSideThread();
		expect(store.sideThread).toBeNull();
		expect(store.splitThread).toBeUndefined();
		expect(store.focusedPane).toBe('main');
		expect(store.inspectorMode).toBeNull();
		await vi.waitFor(() => expect(store.activeThreadId).toBe('worker-2'));
	});

	it('keeps a side thread within its family, closes it when the centre leaves, reopens it on return, and keeps a pinned one (I-2759)', async () => {
		store.openSideThread('devbox', 'worker-1');
		expect(store.sideThread?.threadId).toBe('worker-1');

		// Another thread of the same goal in the centre: the side thread stays.
		await store.selectThread('devbox', 'worker-2');
		expect(store.sideThread?.threadId).toBe('worker-1');
		expect(store.inspectorMode).toBe('thread');

		// An unrelated thread in the centre: the side thread closes with its dock.
		await store.selectThread('devbox', 'elsewhere');
		expect(store.sideThread).toBeNull();
		expect(store.inspectorMode).toBeNull();

		// Back at the thread it was opened from: it reopens, and the keyboard stays in the centre.
		await store.selectThread('devbox', 'lead');
		expect(store.sideThread?.threadId).toBe('worker-1');
		expect(store.inspectorMode).toBe('thread');
		expect(store.focusedPane).toBe('main');

		// A thread put beside the centre on purpose stays whatever the centre opens.
		store.closeSideThread();
		store.openSideThread('devbox', 'worker-1', { pin: true });
		await store.selectThread('devbox', 'elsewhere');
		expect(store.sideThread?.threadId).toBe('worker-1');
		expect(store.inspectorMode).toBe('thread');
	});

	it('streams live SSE deltas, thread updates, approvals, and deletions to BOTH activeThread and splitThread', async () => {
		const w1Target: ThreadTarget = { machine: 'devbox', threadId: 'worker-1' };
		store.openSideThread('devbox', 'worker-1');
		await vi.waitFor(() => expect(store.splitThread?.id).toBe('worker-1'));

		// 1. Live SSE thread.delta streams to splitThread while activeThread also streams independently.
		emitEvent({
			type: 'thread.delta',
			machine: 'devbox',
			thread_id: 'worker-1',
			turn_id: 't-w1-live',
			delta: 'Hello from worker'
		});
		emitEvent({
			type: 'thread.delta',
			machine: 'devbox',
			thread_id: 'lead',
			turn_id: 't-lead-live',
			delta: 'Hello from lead'
		});

		await vi.waitFor(() => {
			expect(store.splitThread?.turns.at(-1)?.assistant_md).toBe('Hello from worker');
			expect(store.activeThread?.turns.at(-1)?.assistant_md).toBe('Hello from lead');
		});
		expect(store.splitThread?.status).toBe('working');
		expect(store.activeThread?.status).toBe('working');

		// 1b. Live SSE thread.updated with compact delta patch updates splitThread turn and queue.
		emitEvent({
			type: 'thread.updated',
			machine: 'devbox',
			payload: {
				...store.splitThreadSummary,
				id: 'worker-1',
				machine: 'devbox',
				status: 'working',
				bucket: 'active',
				turn_count: 2,
				patch: {
					turn: makeTurn('t-w1-live', 1, {
						assistant_md: 'Hello from worker (completed)',
						streaming: false
					}),
					queue: [{ id: 'q-live-1', text: 'Next check', created_at: '2026-12-22T10:04:00Z' }],
					pending_approvals: []
				}
			}
		});
		expect(store.splitThread?.turns.at(-1)?.assistant_md).toBe('Hello from worker (completed)');
		expect(store.splitThread?.queue.map((q) => q.id)).toEqual(['q-live-1']);

		// 2. Live SSE approval.updated patches splitThread approvals without polluting main activeThread.
		const splitApproval: PendingApproval = {
			id: 'apr-split-1',
			machine: 'devbox',
			thread_id: 'worker-1',
			kind: 'tool_exec',
			status: 'pending',
			tool_name: 'bash',
			reason: 'Run tests',
			created_at: '2026-12-22T10:05:00Z'
		};
		emitEvent({
			type: 'approval.updated',
			machine: 'devbox',
			payload: splitApproval
		});
		expect(store.splitThread?.pending_approvals).toHaveLength(1);
		expect(store.getPendingApprovals(w1Target).map((a) => a.id)).toEqual(['apr-split-1']);
		expect(store.activeThread?.pending_approvals).toHaveLength(0);

		// 3. Live SSE thread.updated (summary) updates splitThread status/title cleanly.
		emitEvent({
			type: 'thread.updated',
			machine: 'devbox',
			payload: {
				...store.splitThreadSummary,
				id: 'worker-1',
				machine: 'devbox',
				title: 'Worker One Live',
				status: 'idle',
				bucket: 'ready',
				turn_count: store.splitThread?.turns.length
			}
		});
		expect(store.splitThread?.title).toBe('Worker One Live');
		expect(store.splitThread?.status).toBe('idle');

		// 4. Live SSE thread.deleted closes splitThread cleanly without affecting activeThread.
		emitEvent({
			type: 'thread.deleted',
			machine: 'devbox',
			thread_id: 'worker-1'
		});
		expect(store.splitThread).toBeUndefined();
		expect(store.sideThread).toBeNull();
		expect(store.inspectorMode).toBeNull();
		expect(store.focusedPane).toBe('main');
		expect(store.activeThread?.id).toBe('lead');
	});

	it('isolates composer drafts, attachments, model/effort getters, and mutations between main and split panes', async () => {
		const mainTarget: ThreadTarget = { machine: 'devbox', threadId: 'lead' };
		const splitTarget: ThreadTarget = { machine: 'devbox', threadId: 'worker-1' };

		store.openSideThread('devbox', 'worker-1');
		await vi.waitFor(() => expect(store.splitThread?.id).toBe('worker-1'));

		// Per-pane drafts and attachments are completely isolated.
		store.composerDraft = 'Main draft text';
		store.setComposerDraft('Split draft text', splitTarget);
		expect(store.composerDraft).toBe('Main draft text');
		expect(store.getComposerDraft(mainTarget)).toBe('Main draft text');
		expect(store.getComposerDraft(splitTarget)).toBe('Split draft text');

		const splitAtt: ComposerAttachment = {
			local_id: 'att-split-1',
			id: 'a1',
			name: 'spec.md',
			kind: 'file',
			mime: 'text/markdown',
			upload_state: 'ready'
		};
		store.addComposerAttachment(splitAtt, splitTarget);
		expect(store.composerAttachments).toHaveLength(0);
		expect(store.getComposerAttachments(splitTarget)).toHaveLength(1);
		store.updateComposerAttachment('att-split-1', { name: 'updated.md' }, splitTarget);
		expect(store.getComposerAttachments(splitTarget)[0].name).toBe('updated.md');
		store.removeComposerAttachment('att-split-1', splitTarget);
		expect(store.getComposerAttachments(splitTarget)).toHaveLength(0);

		// Model / agent / effort helpers read each pane's own thread.
		expect(store.getAgentFor()).toBe('claude');
		expect(store.getModelFor()).toBe('claude-sonnet-4-6');
		expect(store.getEffortFor()).toBe('medium');
		expect(store.getEffortOptionsFor()).toEqual(['low', 'medium', 'high']);

		expect(store.getAgentFor(splitTarget)).toBe('codex');
		expect(store.getModelFor(splitTarget)).toBe('gpt-5-codex');
		expect(store.getEffortFor(splitTarget)).toBe('high');
		expect(store.getEffortOptionsFor(splitTarget)).toEqual(['low', 'medium', 'high', 'max']);

		// Target-aware sendMessage updates splitThread without touching main activeThread or main draft.
		await store.sendMessage('Run worker check', { mode: 'send' }, splitTarget);
		expect(store.getComposerDraft(splitTarget)).toBe('');
		expect(store.composerDraft).toBe('Main draft text');
		expect(store.splitThread?.turns.at(-1)?.prompt).toBe('Run worker check');
		expect(store.splitThread?.status).toBe('working');
		expect(store.activeThread?.id).toBe('lead');
		expect(store.activeThread?.turns).toHaveLength(1);

		// Target-aware cancelTurn cancels splitThread cleanly.
		await store.cancelTurn(splitTarget);
		expect(store.splitThread?.status).toBe('idle');

		// Target-aware setEffort & updateThreadSettings update splitThread only.
		await store.setEffort('max', splitTarget);
		expect(store.splitThread?.effort).toBe('max');
		expect(store.activeThread?.effort).toBe('medium');

		await store.updateThreadSettings({ access_mode: 'plan' }, splitTarget);
		expect(store.splitThread?.access_mode).toBe('plan');
		expect(store.activeThread?.access_mode).toBe('full');

		// Target-aware compactThread, rerunTurn, rewindThread, continueThread, setContinueAfterLimit.
		await store.compactThread('focus on tests', splitTarget);
		expect(calls.some((c) => c.url.endsWith('/threads/worker-1/compact'))).toBe(true);
		await store.cancelTurn(splitTarget);

		await store.rerunTurn(1, 'Rerun worker check', undefined, splitTarget);
		expect(store.splitThread?.turns[1]?.prompt).toBe('Rerun worker check');
		await store.cancelTurn(splitTarget);

		await store.rewindThread(1, false, splitTarget);
		expect(store.splitThread?.turns).toHaveLength(1);
		expect(store.getComposerDraft(splitTarget)).toContain('Rerun worker check');
		expect(store.composerDraft).toBe('Main draft text');

		await store.setContinueAfterLimit(true, splitTarget);
		expect(
			calls.some(
				(c) =>
					/\/threads\/worker-1(\?view=light\S*)?$/.test(c.url) &&
					c.method === 'PATCH' &&
					c.body.continue_after_limit === true
			)
		).toBe(true);

		await store.continueThread(undefined, splitTarget);
		expect(calls.some((c) => c.url.endsWith('/threads/worker-1/continue'))).toBe(true);

		// Target-aware deleteQueuedMessage.
		store.splitThread!.queue = [
			{ id: 'q-split-1', text: 'Queued in split', created_at: '2026-12-22T10:10:00Z' }
		];
		await store.deleteQueuedMessage('q-split-1', splitTarget);
		expect(store.splitThread?.queue).toHaveLength(0);
		expect(calls.some((c) => c.url.endsWith('/threads/worker-1/queue/q-split-1'))).toBe(true);

		// settleThread on split thread settles & reopens without hijacking the main Goal pane.
		await store.settleThread('devbox', 'worker-1', true);
		expect(store.splitThread?.settled).toBe(true);
		expect(store.activeThreadId).toBe('lead');
		await store.settleThread('devbox', 'worker-1', false);
		expect(store.splitThread?.settled).toBe(false);
		expect(store.activeThreadId).toBe('lead');
		expect(store.sideThread?.threadId).toBe('worker-1');
	});
});
