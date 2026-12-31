import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: 'https://api.repose.test/v1', PUBLIC_WORKSPACE_MODE: '' }
}));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));

import * as api from './api';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { ThreadDetail, ToolStep, Turn, WorkspaceEvent } from './types';

const json = (body: unknown) =>
	new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } });
const frame = () => new Promise((r) => setTimeout(r, 40));

const mine: ToolStep = {
	id: 'step-sh-1',
	kind: 'bash',
	label: 'Run npm test',
	command: 'npm test',
	output: '2 failed',
	exit_code: 1,
	status: 'error',
	by_user: true
};
const agent = (id: string): ToolStep => ({
	id,
	kind: 'bash',
	label: id,
	command: id,
	status: 'ok'
});

const summary = {
	id: 't1',
	machine: 'kanali',
	title: 'Thread',
	agent: 'claude' as const,
	model: 'm',
	worktree: '/w',
	branch: 'main',
	access_mode: 'full' as const,
	bucket: 'active' as const,
	status: 'working' as const,
	pinned: false,
	settled: false,
	diff_additions: 0,
	diff_deletions: 0,
	turn_count: 1,
	context_tokens: 0,
	output_tokens: 0,
	updated_at: '2026-12-27T00:00:00Z'
};
const turn = (over: Partial<Turn> = {}): Turn => ({
	id: 'turn-0',
	index: 0,
	prompt: 'work',
	created_at: '2026-12-27T00:00:00Z',
	steps: [],
	blocks: [],
	assistant_md: '',
	streaming: true,
	edited_files: [],
	context_tokens: 0,
	output_tokens: 0,
	...over
});

/** Every order of items that keeps each list's own order. */
function interleavings<T>(a: T[], b: T[]): T[][] {
	if (a.length === 0) return [b];
	if (b.length === 0) return [a];
	return [
		...interleavings(a.slice(1), b).map((r) => [a[0], ...r]),
		...interleavings(a, b.slice(1)).map((r) => [b[0], ...r])
	];
}

describe('a ! command beside a turn that streams', () => {
	let store: WorkspaceStore;
	let onEvent: (ev: WorkspaceEvent) => void;
	let answer: () => void;

	beforeEach(async () => {
		workspaceThreadCache.clear();
		localStorage.clear();
		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			onEvent = handlers.onEvent;
			return { close: () => {} };
		});
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = String(input instanceof Request ? input.url : input);
			if (url.includes('/shell')) {
				return new Promise<Response>((resolve) => {
					answer = () =>
						resolve(
							json({ summary, turn_id: 'turn-0', step: mine, queue: [], pending_approvals: [] })
						);
				});
			}
			if (url.endsWith('/health'))
				return json({ ok: true, mode: 'local', local_machine: 'kanali' });
			if (url.endsWith('/fleet')) {
				return json({
					machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true }]
				});
			}
			if (url.endsWith('/threads')) return json({ threads: [summary] });
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url)) {
				const thread: ThreadDetail = {
					...summary,
					turns: [turn()],
					queue: [],
					pending_approvals: []
				};
				return json({ thread });
			}
			return json({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [] });
		});
		store = new WorkspaceStore();
		await store.init();
	});
	afterEach(() => {
		store.dispose();
		vi.restoreAllMocks();
	});

	const delta =
		(over: Partial<WorkspaceEvent>): (() => void) =>
		() =>
			onEvent({
				type: 'thread.delta',
				machine: 'kanali',
				thread_id: 't1',
				turn_id: 'turn-0',
				...over
			});

	it('is there once, and no word of the agent is lost or doubled, in every order of arrival', async () => {
		const words = [
			delta({ delta: 'one ' }),
			delta({ step: agent('a1') }),
			delta({ delta: 'two ' }),
			delta({ step: agent('a2') }),
			delta({ delta: 'three' })
		];
		// The event and the answer to the request bring the same step.
		const orders = interleavings(words, [delta({ step: mine }), () => answer()]);
		expect(orders).toHaveLength(21);
		for (const order of orders) {
			store.dispose();
			workspaceThreadCache.clear(); // the last order's words are in it
			localStorage.clear();
			store = new WorkspaceStore();
			await store.init();
			const run = store.runShellCommand('npm test');
			await vi.waitFor(() => expect(answer).toBeTypeOf('function'));
			await frame();
			for (const arrive of order) {
				arrive();
				await Promise.resolve();
			}
			await run;
			await frame();
			const got = store.activeThread!.turns[0];
			expect(got.assistant_md).toBe('one two three');
			expect(got.steps.map((s) => s.id).sort()).toEqual(['a1', 'a2', 'step-sh-1']);
			expect(got.blocks!.filter((b) => b.step_id === 'step-sh-1')).toHaveLength(1);
			expect(
				got
					.blocks!.filter((b) => b.kind === 'text')
					.map((b) => b.text)
					.join('')
			).toBe('one two three');
			expect(got.streaming).toBe(true);
		}
	}, 20_000);

	it('survives a whole turn that comes behind the words this page has', async () => {
		delta({ delta: 'a long answer that this page has read already' })();
		await frame();
		onEvent({
			type: 'thread.updated',
			machine: 'kanali',
			thread_id: 't1',
			payload: {
				...summary,
				patch: {
					turn: turn({
						assistant_md: 'a long',
						steps: [mine],
						blocks: [
							{ kind: 'text', text: 'a long' },
							{ kind: 'step', step_id: mine.id }
						]
					}),
					queue: [],
					pending_approvals: []
				}
			}
		});
		const got = store.activeThread!.turns[0];
		expect(got.assistant_md).toBe('a long answer that this page has read already');
		expect(got.steps.map((s) => s.id)).toEqual([mine.id]);
		expect(got.blocks!.map((b) => b.kind)).toEqual(['text', 'step']);
	});
});

describe('a ! command on a daemon from before by_user', () => {
	let store: WorkspaceStore;
	let shell: () => Response;

	beforeEach(async () => {
		workspaceThreadCache.clear();
		localStorage.clear();
		vi.spyOn(api, 'connectEvents').mockImplementation(() => ({ close: () => {} }));
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = String(input instanceof Request ? input.url : input);
			if (url.includes('/shell')) return shell();
			if (url.endsWith('/health'))
				return json({ ok: true, mode: 'local', local_machine: 'kanali' });
			if (url.endsWith('/fleet')) {
				return json({
					machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true }]
				});
			}
			if (url.endsWith('/threads')) return json({ threads: [summary] });
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url)) {
				return json({ thread: { ...summary, turns: [turn()], queue: [], pending_approvals: [] } });
			}
			return json({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [] });
		});
		store = new WorkspaceStore();
		await store.init();
	});
	afterEach(() => {
		store.dispose();
		vi.restoreAllMocks();
	});

	it('takes the turn of its own that such a daemon answers with', async () => {
		const own = turn({
			id: 'turn-1',
			index: 1,
			system_note: 'Shell command',
			streaming: false,
			steps: [{ ...mine, by_user: undefined }],
			blocks: [{ kind: 'step', step_id: mine.id }]
		});
		shell = () => json({ summary, turn: own, queue: [], pending_approvals: [] });
		await store.runShellCommand('npm test');
		expect(store.activeThread!.turns.map((t) => t.id)).toEqual(['turn-0', 'turn-1']);
		expect(store.activeThread!.turns[1].steps).toHaveLength(1);
	});

	it('hands on its refusal beside a turn, and takes the next command', async () => {
		shell = () =>
			new Response(JSON.stringify({ error: 'wait for the current turn to finish' }), {
				status: 400,
				headers: { 'Content-Type': 'application/json' }
			});
		await expect(store.runShellCommand('npm test')).rejects.toThrow('wait for the current turn');
		expect(store.runningShellCommand()).toBeUndefined();
		expect(store.activeThread!.turns[0].steps).toEqual([]);
	});
});
