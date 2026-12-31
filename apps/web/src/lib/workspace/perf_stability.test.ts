import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'jwt-test-token')
}));

import * as api from './api';
import { computeInlineEditDiff } from './diff';
import { workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { CompactMutationResponse, ThreadDetail, ThreadSummary, Turn, WorkspaceEvent } from './types';

function makeSummary(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'thr-perf',
		machine: 'local-box',
		title: 'Long thread',
		agent: 'claude',
		model: 'sonnet',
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
		context_tokens: 1000,
		output_tokens: 200,
		updated_at: '2026-12-13T12:00:00Z',
		...overrides
	};
}

function makeTurn(overrides: Partial<Turn> = {}): Turn {
	return {
		id: 'turn-0',
		index: 0,
		prompt: 'Initial prompt',
		created_at: '2026-12-13T12:00:00Z',
		steps: [],
		assistant_md: 'Initial reply.',
		streaming: false,
		edited_files: [],
		context_tokens: 1000,
		output_tokens: 200,
		...overrides
	};
}

function makeDetail(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		...makeSummary(overrides),
		turns: [makeTurn()],
		queue: [],
		pending_approvals: [],
		...overrides
	};
}

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

describe('computeInlineEditDiff memoization', () => {
	it('returns cached reference for repeated identical edit inputs', () => {
		const a = computeInlineEditDiff('const x = 1;\n', 'const x = 2;\n', {
			context: 2,
			filePath: 'src/a.ts'
		});
		const b = computeInlineEditDiff('const x = 1;\n', 'const x = 2;\n', {
			context: 2,
			filePath: 'src/a.ts'
		});
		expect(b).toBe(a);
		expect(a.additions).toBe(1);
		expect(a.deletions).toBe(1);
	});
});

describe('WorkspaceStore optimistic mutations and compact delta protocol', () => {
	beforeEach(() => {
		localStorage.clear();
		workspaceThreadCache.clear();
		workspaceMode.setModeForTest('local');
	});

	afterEach(() => {
		vi.restoreAllMocks();
	});

	it('clears composer and renders user bubble synchronously before POST /messages?view=delta resolves', async () => {
		const initial = makeDetail();
		let resolvePost!: (res: Response) => void;
		const postPromise = new Promise<Response>((resolve) => {
			resolvePost = resolve;
		});
		const fetchedUrls: string[] = [];

		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			fetchedUrls.push(url);
			if (url.endsWith('/api/v1/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
			}
			if (url.endsWith('/api/v1/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
				});
			}
			if (url.endsWith('/api/v1/threads')) {
				return jsonResponse({ threads: [makeSummary()] });
			}
			if (url.includes('/threads/thr-perf/messages?view=delta')) {
				return postPromise;
			}
			if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread: initial });
			}
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(store.activeThread?.turns).toHaveLength(1);

		store.composerDraft = 'Run fast check';
		const sendPromise = store.sendMessage('Run fast check');

		// Synchronously BEFORE fetch resolves: draft is cleared and optimistic turn is visible.
		expect(store.composerDraft).toBe('');
		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[1].prompt).toBe('Run fast check');
		expect(store.activeThread?.turns[1].streaming).toBe(true);
		expect(store.activeThread?.status).toBe('working');

		// Resolve with compact O(1) mutation payload.
		const compact: CompactMutationResponse = {
			summary: makeSummary({ status: 'working', bucket: 'active', turn_count: 2 }),
			turn: makeTurn({
				id: 'turn-real-1',
				index: 1,
				prompt: 'Run fast check',
				assistant_md: '',
				streaming: true
			}),
			queue: [],
			pending_approvals: []
		};
		resolvePost(jsonResponse(compact));
		await sendPromise;

		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[1].id).toBe('turn-real-1');
		// Must NOT trigger a full GET /threads/thr-perf refetch after compact mutation.
		const threadGets = fetchedUrls.filter((u) => /\/threads\/thr-perf(\?view=light\S*)?$/.test(u));
		expect(threadGets).toHaveLength(1);
		store.dispose();
	});

	it('rolls back optimistic turn and restores composer draft if POST /messages fails', async () => {
		const initial = makeDetail();
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
			}
			if (url.endsWith('/api/v1/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
				});
			}
			if (url.endsWith('/api/v1/threads')) {
				return jsonResponse({ threads: [makeSummary()] });
			}
			if (url.includes('/threads/thr-perf/messages?view=delta')) {
				return jsonResponse({ error: 'backend error' }, 500);
			}
			if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread: initial });
			}
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		store.composerDraft = 'Should restore on failure';

		await expect(store.sendMessage('Should restore on failure')).rejects.toThrow();

		expect(store.composerDraft).toBe('Should restore on failure');
		expect(store.activeThread?.turns).toHaveLength(1);
		expect(store.activeThread?.status).toBe('idle');
		store.dispose();
	});

	it('optimistically marks active turn stopped on cancelTurn and reconciles compact response', async () => {
		const workingDetail = makeDetail({
			status: 'working',
			bucket: 'active',
			turns: [makeTurn({ id: 'turn-0', streaming: true, assistant_md: 'Halfway' })]
		});
		let resolveCancel!: (res: Response) => void;
		const cancelPromise = new Promise<Response>((resolve) => {
			resolveCancel = resolve;
		});

		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
			}
			if (url.endsWith('/api/v1/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
				});
			}
			if (url.endsWith('/api/v1/threads')) {
				return jsonResponse({ threads: [makeSummary({ status: 'working', bucket: 'active' })] });
			}
			if (url.includes('/threads/thr-perf/cancel?view=delta')) {
				return cancelPromise;
			}
			if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread: workingDetail });
			}
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(store.activeThread?.status).toBe('working');

		const p = store.cancelTurn();
		// Optimistic stop before HTTP finishes.
		expect(store.activeThread?.status).toBe('idle');
		expect(store.activeThread?.turns[0].streaming).toBe(false);

		resolveCancel(
			jsonResponse({
				summary: makeSummary({ status: 'idle', bucket: 'ready', turn_count: 1 }),
				turn: makeTurn({ id: 'turn-0', streaming: false, assistant_md: 'Halfway' }),
				queue: [],
				pending_approvals: []
			} satisfies CompactMutationResponse)
		);
		await p;
		expect(store.activeThread?.status).toBe('idle');
		expect(store.activeThread?.turns[0].streaming).toBe(false);
		store.dispose();
	});

	it('drops optimistic turn without ghost duplication or refresh loop when GET /threads/{id} returns real turn before POST resolves', async () => {
		const initial = makeDetail({
			queue: [
				{
					id: 'q-1',
					text: 'Queued follow-up',
					created_at: '2026-12-13T12:00:01Z',
					attachments: [
						{
							id: 'att-q1',
							name: 'shot.png',
							kind: 'image',
							mime: 'image/png',
							size: 128,
							preview_url: 'data:image/png;base64,iVBORw0KGgo='
						}
					]
				}
			]
		});
		const refreshed = makeDetail({
			status: 'working',
			bucket: 'active',
			turn_count: 2,
			turns: [
				makeTurn({ id: 'turn-0', index: 0 }),
				makeTurn({
					id: 'turn-real-1',
					index: 1,
					prompt: 'Run check',
					assistant_md: '',
					streaming: true
				})
			],
			queue: [
				{
					id: 'q-1',
					text: 'Queued follow-up',
					created_at: '2026-12-13T12:00:01Z',
					attachments: [
						{
							id: 'att-q1',
							name: 'shot.png',
							kind: 'image',
							mime: 'image/png',
							size: 128
						}
					]
				}
			]
		});

		let resolvePost!: (res: Response) => void;
		const postPromise = new Promise<Response>((resolve) => {
			resolvePost = resolve;
		});
		let getDetailCalls = 0;

		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
			}
			if (url.endsWith('/api/v1/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
				});
			}
			if (url.endsWith('/api/v1/threads')) {
				return jsonResponse({ threads: [makeSummary()] });
			}
			if (url.includes('/threads/thr-perf/messages?view=delta')) {
				return postPromise;
			}
			if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
				getDetailCalls++;
				return jsonResponse({ thread: getDetailCalls === 1 ? initial : refreshed });
			}
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(store.activeThread?.turns).toHaveLength(1);
		expect(getDetailCalls).toBe(1);

		const sendPromise = store.sendMessage('Run check');
		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[1].id).toMatch(/^opt-turn-/);

		// GET /threads/{id} returns the materialized real turn while POST /messages is still in flight.
		await store.refreshActiveThread();
		expect(getDetailCalls).toBe(2);
		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[1].id).toBe('turn-real-1');
		expect(store.activeThread?.turns.some((t) => t.id.startsWith('opt-turn-'))).toBe(false);
		// Queued attachment preview_url must survive refresh merge.
		expect(store.activeThread?.queue[0]?.attachments?.[0]?.preview_url).toBe(
			'data:image/png;base64,iVBORw0KGgo='
		);

		// Now resolve POST /messages?view=delta: must not duplicate turns or trigger a refresh loop.
		resolvePost(
			jsonResponse({
				summary: makeSummary({ status: 'working', bucket: 'active', turn_count: 2 }),
				turn: makeTurn({
					id: 'turn-real-1',
					index: 1,
					prompt: 'Run check',
					assistant_md: '',
					streaming: true
				}),
				queue: refreshed.queue,
				pending_approvals: []
			} satisfies CompactMutationResponse)
		);
		await sendPromise;

		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[1].id).toBe('turn-real-1');
		expect(getDetailCalls).toBe(2);
		store.dispose();
	});

	it('ignores late SSE thread.delta for a steered-away turn even while thread.status is working', async () => {
		const workingDetail = makeDetail({
			status: 'working',
			bucket: 'active',
			turns: [makeTurn({ id: 'turn-0', index: 0, streaming: true, assistant_md: 'Working on A' })]
		});
		let capturedOnEvent: ((ev: WorkspaceEvent) => void) | undefined;
		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			capturedOnEvent = handlers.onEvent;
			return { close: vi.fn() };
		});

		let resolveSteer!: (res: Response) => void;
		const steerPromise = new Promise<Response>((resolve) => {
			resolveSteer = resolve;
		});

		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
			}
			if (url.endsWith('/api/v1/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
				});
			}
			if (url.endsWith('/api/v1/threads')) {
				return jsonResponse({ threads: [makeSummary({ status: 'working', bucket: 'active' })] });
			}
			if (url.includes('/threads/thr-perf/messages?view=delta')) {
				return steerPromise;
			}
			if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread: workingDetail });
			}
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(capturedOnEvent).toBeDefined();

		// Optimistic steer marks turn-0 streaming: false and appends opt-turn-* while keeping status working.
		const p = store.sendMessage('Pivot to B', { mode: 'steer' });
		expect(store.activeThread?.status).toBe('working');
		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[0].streaming).toBe(false);

		// Late delta for the superseded turn-0 arrives while thread.status === 'working'.
		capturedOnEvent!({
			type: 'thread.delta',
			machine: 'local-box',
			thread_id: 'thr-perf',
			turn_id: 'turn-0',
			delta: ' STALE_TURN0_TAIL'
		});

		expect(store.activeThread?.turns[0].streaming).toBe(false);
		expect(store.activeThread?.turns[0].assistant_md).toBe('Working on A');
		expect(store.activeThread?.turns[1].streaming).toBe(true);

		resolveSteer(
			jsonResponse({
				summary: makeSummary({ status: 'working', bucket: 'active', turn_count: 2 }),
				turn: makeTurn({
					id: 'turn-1',
					index: 1,
					prompt: 'Pivot to B',
					assistant_md: '',
					streaming: true
				}),
				queue: [],
				pending_approvals: []
			} satisfies CompactMutationResponse)
		);
		await p;
		store.dispose();
	});

	it('cancels pending delta RAF and clears queued deltas on dispose()', async () => {
		const workingDetail = makeDetail({
			status: 'working',
			bucket: 'active',
			turns: [makeTurn({ id: 'turn-0', index: 0, streaming: true, assistant_md: 'Start' })]
		});
		let capturedOnEvent: ((ev: WorkspaceEvent) => void) | undefined;
		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			capturedOnEvent = handlers.onEvent;
			return { close: vi.fn() };
		});

		let scheduledCb: FrameRequestCallback | null = null;
		const rafSpy = vi.fn((cb: FrameRequestCallback) => {
			scheduledCb = cb;
			return 42;
		});
		const cafSpy = vi.fn();
		vi.stubGlobal('requestAnimationFrame', rafSpy);
		vi.stubGlobal('cancelAnimationFrame', cafSpy);

		try {
			vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
				const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
				if (url.endsWith('/api/v1/health')) {
					return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
				}
				if (url.endsWith('/api/v1/fleet')) {
					return jsonResponse({
						machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
					});
				}
				if (url.endsWith('/api/v1/threads')) {
					return jsonResponse({ threads: [makeSummary({ status: 'working', bucket: 'active' })] });
				}
				if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
					return jsonResponse({ thread: workingDetail });
				}
				return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
			});

			const store = new WorkspaceStore();
			await store.init();
			expect(capturedOnEvent).toBeDefined();

			capturedOnEvent!({
				type: 'thread.delta',
				machine: 'local-box',
				thread_id: 'thr-perf',
				turn_id: 'turn-0',
				delta: ' queued-delta'
			});
			expect(rafSpy).toHaveBeenCalledTimes(1);
			expect(store.activeThread?.turns[0].assistant_md).toBe('Start');

			store.dispose();
			expect(cafSpy).toHaveBeenCalledWith(42);

			// Even if the previously captured RAF callback runs late, the queue was cleared.
			if (scheduledCb) {
				(scheduledCb as FrameRequestCallback)(performance.now());
			}
			expect(store.activeThread?.turns[0].assistant_md).toBe('Start');
		} finally {
			vi.unstubAllGlobals();
		}
	});

	it('sends immediately when waiting_background is true and preserves prior-turn background subagent step deltas', async () => {
		const waitingDetail = makeDetail({
			status: 'working',
			bucket: 'active',
			status_line: 'Waiting on background subagent',
			waiting_background: true,
			turns: [
				makeTurn({
					id: 'turn-0',
					index: 0,
					prompt: 'Launch background worker',
					assistant_md: 'Waiting on worker.',
					streaming: true,
					steps: [
						{
							id: 'step-sub-1',
							kind: 'subagent',
							label: 'Run slow checks',
							status: 'running',
							subagent_role: 'explore',
							subagent_status: 'running',
							substeps: []
						}
					]
				})
			]
		});
		let capturedOnEvent: ((ev: WorkspaceEvent) => void) | undefined;
		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			capturedOnEvent = handlers.onEvent;
			return { close: vi.fn() };
		});

		let sentPayload: Record<string, unknown> | undefined;
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'local-box', preview_origin: '' });
			}
			if (url.endsWith('/api/v1/fleet')) {
				return jsonResponse({
					machines: [{ slug: 'local-box', name: 'local-box', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }]
				});
			}
			if (url.endsWith('/api/v1/threads')) {
				return jsonResponse({
					threads: [
						makeSummary({
							status: 'working',
							bucket: 'active',
							status_line: 'Waiting on background subagent',
							waiting_background: true
						})
					]
				});
			}
			if (url.includes('/threads/thr-perf/messages?view=delta')) {
				sentPayload = JSON.parse(String(init?.body ?? '{}'));
				return jsonResponse({
					summary: makeSummary({
						status: 'working',
						bucket: 'active',
						status_line: 'Responding',
						turn_count: 2
					}),
					turn: makeTurn({
						id: 'turn-1',
						index: 1,
						prompt: 'Quick check while waiting',
						assistant_md: '',
						streaming: true
					}),
					queue: [],
					pending_approvals: []
				} satisfies CompactMutationResponse);
			}
			if (/\/threads\/thr-perf(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread: waitingDetail });
			}
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(store.activeThread?.waiting_background).toBe(true);

		// Default sendMessage (no explicit mode) sends with mode:'send' (not 'queue')
		// and clears waiting_background even when server summary omits the false bool.
		await store.sendMessage('Quick check while waiting');
		expect(sentPayload?.mode).toBe('send');
		expect(store.activeThread?.waiting_background).toBe(false);
		expect(store.activeThread?.turns).toHaveLength(2);
		expect(store.activeThread?.turns[0].streaming).toBe(false);
		expect(store.activeThread?.turns[1].streaming).toBe(true);

		// Background subagent substep + completion updates on Turn 0 MUST still apply!
		capturedOnEvent!({
			type: 'thread.delta',
			machine: 'local-box',
			thread_id: 'thr-perf',
			turn_id: 'turn-0',
			parent_step_id: 'step-sub-1',
			step: {
				id: 'subcall-1',
				kind: 'bash',
				label: 'Run check',
				status: 'ok',
				output: 'ok'
			}
		});
		capturedOnEvent!({
			type: 'thread.delta',
			machine: 'local-box',
			thread_id: 'thr-perf',
			turn_id: 'turn-0',
			step: {
				id: 'step-sub-1',
				kind: 'subagent',
				label: 'Run slow checks',
				status: 'ok',
				subagent_role: 'explore',
				subagent_status: 'ok',
				output: 'BG_DONE'
			}
		});
		// Stale text delta on Turn 0 must STILL be ignored.
		capturedOnEvent!({
			type: 'thread.delta',
			machine: 'local-box',
			thread_id: 'thr-perf',
			turn_id: 'turn-0',
			delta: ' STALE_TAIL'
		});

		// Wait one frame for WorkspaceStore's RAF delta batch to flush.
		await new Promise((resolve) => setTimeout(resolve, 40));

		expect(store.activeThread?.turns[0].streaming).toBe(false);
		expect(store.activeThread?.turns[0].assistant_md).toBe('Waiting on worker.');
		expect(store.activeThread?.turns[0].steps[0].status).toBe('ok');
		expect(store.activeThread?.turns[0].steps[0].output).toBe('BG_DONE');
		expect(store.activeThread?.turns[0].steps[0].substeps).toHaveLength(1);
		store.dispose();
	});
});
