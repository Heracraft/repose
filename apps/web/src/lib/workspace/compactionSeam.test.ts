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

import { flushSync, mount, unmount } from 'svelte';
import * as api from './api';
import { contextMeter, offersCompact, takesCompactFocus } from './compaction';
import { isThreadDetailEquivalent } from './threadCache';
import { searchTurns } from './threadSearch';
import { collectDomSearchRanges } from './domHighlight';
import { desktopWorkspaceRequest, DesktopRequestError, resetDesktopStateForTest } from './desktopBridge';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import CompactionRow from './components/canvas/CompactionRow.svelte';
import type { CompactMutationResponse, ThreadDetail, ThreadSummary, ToolStep, Turn, WorkspaceEvent } from './types';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

function makeSummary(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 't1',
		machine: 'kanali',
		title: 'Thread',
		agent: 'claude',
		model: 'claude-opus-5',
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
		context_tokens: 120_000,
		output_tokens: 500,
		updated_at: '2026-12-22T01:00:00Z',
		...overrides
	};
}

function makeTurn(overrides: Partial<Turn> = {}): Turn {
	return {
		id: 'turn-0',
		index: 0,
		prompt: 'Initial prompt',
		created_at: '2026-12-22T01:00:00Z',
		steps: [],
		assistant_md: 'Initial reply.',
		streaming: false,
		edited_files: [],
		context_tokens: 120_000,
		output_tokens: 500,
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

// The store and the daemon's answers, where a compaction crosses them
// (docs/interfaces/workspace-compaction.md). Each case feeds the real store
// the shapes the daemon sends and checks the state it ends in.
describe('compaction across the store and the daemon', () => {
	beforeEach(() => {
		resetDesktopStateForTest();
		workspaceThreadCache.clear();
		localStorage.clear();
	});
	afterEach(() => {
		vi.restoreAllMocks();
		delete (window as unknown as Record<string, unknown>).__REPOSE_DESKTOP__;
	});

	it('takes the new agent\'s meter and compaction fields when the thread switches agent', async () => {
		const initial = makeDetail({
			agent: 'claude',
			model: 'claude-opus-5',
			context_tokens: 120_000,
			context_window: 1_000_000,
			auto_compact_at: 835_000,
			can_compact: true,
			compact_focus: true
		});
		// A daemon that knows the contract sends all four fields, zero or false when the agent has not said.
		const geminiPatchWire = {
			id: 't1',
			machine: 'kanali',
			title: 'Thread',
			agent: 'gemini',
			model: 'gemini-3-pro',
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
			context_tokens: 50_000,
			output_tokens: 500,
			context_window: 0,
			auto_compact_at: 0,
			can_compact: false,
			compact_focus: false,
			updated_at: '2026-12-22T01:01:00Z'
		};

		vi.spyOn(api, 'connectEvents').mockReturnValue({ close: () => {} });
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) return jsonResponse({ ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' });
			if (url.endsWith('/api/v1/fleet')) return jsonResponse({ machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }] });
			if (url.endsWith('/api/v1/threads')) return jsonResponse({ threads: [initial] });
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url) && init?.method === 'PATCH') return jsonResponse({ thread: geminiPatchWire });
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url)) return jsonResponse({ thread: initial });
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		await store.updateThreadSettings({ agent: 'gemini', model: 'gemini-3-pro' });

		const t = store.activeThread;
		expect(t?.agent).toBe('gemini');
		expect(t?.can_compact).toBe(false);
		expect(t?.compact_focus).toBe(false);
		expect(offersCompact(t)).toBe(false);
		expect(takesCompactFocus(t)).toBe(false);
		expect(contextMeter(t)?.window).toBeUndefined();
		expect(contextMeter(t)?.autoCompactAt).toBeUndefined();

		// A daemon from before the contract sends none of the four and compacts as it did.
		const older = makeSummary();
		expect(offersCompact(older)).toBe(true);
		expect(takesCompactFocus(older)).toBe(true);
		store.dispose();
	});

	it('queues a steer sent during a manual compaction and still hears the compaction end', async () => {
		const cmpStep: ToolStep = {
			id: 'step-compact-1',
			kind: 'compaction',
			label: 'Compacting context',
			status: 'running',
			compaction: { state: 'running', trigger: 'manual', started_at: '2026-12-22T01:00:00Z', before_tokens: 500_000 }
		};
		const cmpTurn = makeTurn({
			id: 'turn-1',
			index: 1,
			prompt: '/compact',
			system_note: 'Context compaction',
			steps: [cmpStep],
			blocks: [{ kind: 'step', step_id: 'step-compact-1' }],
			assistant_md: '',
			streaming: true
		});
		const serverDetail = makeDetail({
			status: 'working',
			bucket: 'active',
			status_line: 'Compacting context',
			turn_count: 2,
			turns: [makeTurn(), cmpTurn],
			queue: []
		});
		let onEvent!: (ev: WorkspaceEvent) => void;
		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			onEvent = handlers.onEvent;
			return { close: () => {} };
		});
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) return jsonResponse({ ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' });
			if (url.endsWith('/api/v1/fleet')) return jsonResponse({ machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }] });
			if (url.endsWith('/api/v1/threads')) return jsonResponse({ threads: [serverDetail] });
			if (url.includes('/threads/t1/messages?view=delta')) {
				// The daemon holds the steer: no turn, the same turn count, one more queued message.
				serverDetail.queue = [{ id: 'q-1', text: 'steer me', created_at: '2026-12-22T01:00:10Z' }];
				const res: CompactMutationResponse = {
					summary: makeSummary({ status: 'working', bucket: 'active', status_line: 'Compacting context', turn_count: 2 }),
					queue: serverDetail.queue,
					pending_approvals: []
				};
				return jsonResponse(res);
			}
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url)) return jsonResponse({ thread: serverDetail });
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		await store.sendMessage('steer me', { mode: 'steer' });
		// Wait for triggered refreshActiveThread() to complete
		await new Promise((r) => setTimeout(r, 20));

		expect(store.activeThread?.turns.map((t) => t.id)).toEqual(['turn-0', 'turn-1']);
		expect(store.activeThread?.turns[1].streaming).toBe(true);
		expect(store.activeThread?.queue).toHaveLength(1);

		onEvent({
			type: 'thread.delta',
			machine: 'kanali',
			thread_id: 't1',
			turn_id: 'turn-1',
			step: { ...cmpStep, status: 'ok', compaction: { ...cmpStep.compaction!, state: 'done', summary: 'Kept.' } }
		});
		await new Promise((r) => setTimeout(r, 30));
		expect(store.activeThread?.turns[1].steps[0].compaction?.state).toBe('done');
		store.dispose();
	});

	it('keeps a compaction that ended before the answer to its own request arrived', async () => {
		const initial = makeDetail({ can_compact: true, compact_focus: true });
		let onEvent!: (ev: WorkspaceEvent) => void;
		let resolveCompact!: (r: Response) => void;
		const compactPromise = new Promise<Response>((r) => { resolveCompact = r; });

		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			onEvent = handlers.onEvent;
			return { close: () => {} };
		});
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) return jsonResponse({ ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' });
			if (url.endsWith('/api/v1/fleet')) return jsonResponse({ machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }] });
			if (url.endsWith('/api/v1/threads')) return jsonResponse({ threads: [initial] });
			if (url.includes('/threads/t1/compact?view=delta')) return compactPromise;
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url)) return jsonResponse({ thread: initial });
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		const p = store.compactThread('');

		const runningStep: ToolStep = {
			id: 'step-cmp-1',
			kind: 'compaction',
			label: 'Compacting context',
			status: 'running',
			compaction: { state: 'running', trigger: 'manual', started_at: '2026-12-22T01:00:00Z' }
		};
		const failedTurn = makeTurn({
			id: 'turn-cmp',
			index: 1,
			prompt: '/compact',
			system_note: 'Context compaction',
			steps: [{ ...runningStep, status: 'error', compaction: { ...runningStep.compaction!, state: 'failed', error: 'Too little to compact.' } }],
			blocks: [{ kind: 'step', step_id: 'step-cmp-1' }],
			assistant_md: '',
			streaming: false
		});
		// SSE delivers final failed turn BEFORE HTTP response resolves:
		onEvent({
			type: 'thread.updated',
			machine: 'kanali',
			thread_id: 't1',
			payload: {
				...makeSummary({ status: 'idle', bucket: 'ready', turn_count: 2 }),
				patch: { turn: failedTurn, queue: [], pending_approvals: [] }
			}
		});
		expect(store.activeThread?.status).toBe('idle');
		expect(store.activeThread?.turns[1].steps[0].compaction?.state).toBe('failed');

		// Now HTTP response from POST /compact arrives (the running snapshot from runner.go:2881):
		const runningTurn = makeTurn({
			id: 'turn-cmp',
			index: 1,
			prompt: '/compact',
			system_note: 'Context compaction',
			steps: [runningStep],
			blocks: [{ kind: 'step', step_id: 'step-cmp-1' }],
			assistant_md: '',
			streaming: true
		});
		resolveCompact(jsonResponse({
			summary: makeSummary({ status: 'working', bucket: 'active', status_line: 'Compacting context', turn_count: 2 }),
			turn: runningTurn,
			queue: [],
			pending_approvals: []
		}));
		await p;

		expect(store.activeThread?.status).toBe('idle');
		expect(store.activeThread?.turns[1].steps[0].compaction?.state).toBe('failed');
		store.dispose();
	});

	it('removes a compaction the daemon took back while the turn still streams', async () => {
		const liveTurn = makeTurn({ id: 'turn-0', streaming: true, assistant_md: '', steps: [], blocks: [] });
		const working = makeDetail({ status: 'working', bucket: 'active', turns: [liveTurn] });
		let onEvent!: (ev: WorkspaceEvent) => void;
		vi.spyOn(api, 'connectEvents').mockImplementation((handlers) => {
			onEvent = handlers.onEvent;
			return { close: () => {} };
		});
		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			if (url.endsWith('/api/v1/health')) return jsonResponse({ ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' });
			if (url.endsWith('/api/v1/fleet')) return jsonResponse({ machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true, pending_approvals: 0, active_ports: 0 }] });
			if (url.endsWith('/api/v1/threads')) return jsonResponse({ threads: [working] });
			if (/\/threads\/t1(\?view=light\S*)?$/.test(url)) return jsonResponse({ thread: working });
			return jsonResponse({ agents: [], commands: [], ports: [], windows: [], worktrees: [], files: [], connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
		});

		const store = new WorkspaceStore();
		await store.init();
		// 1. startCompaction emits thread.delta with running compaction step
		onEvent({
			type: 'thread.delta',
			machine: 'kanali',
			thread_id: 't1',
			turn_id: 'turn-0',
			step: {
				id: 'step-drop-1',
				kind: 'compaction',
				label: 'Compacting context',
				status: 'running',
				compaction: { state: 'running', trigger: 'auto', started_at: '2026-12-22T01:00:00Z' }
			}
		});
		// 2. dropCompaction (compaction.go:317) sends thread.updated with whole streaming turn minus step-drop-1
		onEvent({
			type: 'thread.updated',
			machine: 'kanali',
			thread_id: 't1',
			payload: {
				...makeSummary({ status: 'working', bucket: 'active', status_line: 'Responding' }),
				patch: { turn: makeTurn({ id: 'turn-0', streaming: true, assistant_md: '', steps: [], blocks: [] }), queue: [], pending_approvals: [] }
			}
		});
		expect(store.activeThread?.turns[0].steps).toHaveLength(0);
		expect(store.activeThread?.turns[0].blocks ?? []).toHaveLength(0);
		store.dispose();
	});

	it('reads the error code from the daemon\'s flat error shape through the desktop bridge', async () => {
		(window as unknown as Record<string, unknown>).__REPOSE_DESKTOP__ = {
			info: { version: '1.0', platform: 'darwin', mode: 'cloud', daemonAddr: '127.0.0.1:1234', isMac: true },
			request: vi.fn(async () => ({
				status: 409,
				headers: { 'content-type': 'application/json' },
				bodyText: JSON.stringify({
					error: "you can't compact here: this agent has no compaction of its own",
					code: 'compact_unsupported'
				})
			})),
			openExternal: vi.fn(),
			popOutBrowser: vi.fn(),
			onMenuAction: vi.fn(() => () => {}),
			onFocusTarget: vi.fn(() => () => {})
		};
		let caught: unknown;
		try {
			await desktopWorkspaceRequest('kanali', '/machines/kanali/threads/t1/compact?view=delta', { method: 'POST', body: '{}' });
		} catch (e) {
			caught = e;
		}
		expect(caught).toBeInstanceOf(DesktopRequestError);
		expect((caught as DesktopRequestError).status).toBe(409);
		expect((caught as DesktopRequestError).code).toBe('compact_unsupported');
	});

	it('does not take a cached copy without the summary for the thread itself', () => {
		const step: ToolStep = {
			id: 'step-cmp-1',
			kind: 'compaction',
			label: 'Context compacted',
			status: 'ok',
			compaction: {
				state: 'done',
				trigger: 'manual',
				started_at: '2026-12-22T01:00:00Z',
				before_tokens: 600_000,
				after_tokens: 30_000,
				summary: '## Goal\nKeep cookie fallback for 30 days.'
			}
		};
		const turn = makeTurn({ steps: [step], assistant_md: '' });
		const full = makeDetail({ turns: [turn], can_compact: true, compact_focus: true });
		const later = makeTurn({ id: 'turn-1', index: 1 });
		const stripped = { ...turn, steps: [{ ...step, compaction: { ...step.compaction!, summary: undefined } }] };
		// The compaction sits in an earlier turn: the last turn alone would not show the difference.
		expect(
			isThreadDetailEquivalent(
				{ ...full, turns: [stripped, later] },
				{ ...full, turns: [turn, later] }
			)
		).toBe(false);
		expect(isThreadDetailEquivalent({ ...full, compact_focus: false }, full)).toBe(false);
		expect(isThreadDetailEquivalent({ ...full, turns: [turn, later] }, { ...full, turns: [turn, later] })).toBe(true);
	});

	it('counts a find hit in a compaction row once, as the row\'s, open or shut', () => {
		const root = document.createElement('div');
		root.innerHTML = `
			<article class="turn" data-turn-id="turn-1">
				<div class="step-item cmp is-open" data-step-id="cmp-1" data-state="done">
					<button class="cmp-line cmp-toggle">
						<span>Context compacted</span>
						<span class="cmp-num">from 965k</span>
					</button>
					<div class="cmp-body">
						<p class="cmp-detail">You asked to keep auth tokens · 48s</p>
						<div class="cmp-summary"><div class="ws-md"><div class="ws-md-block"><p>Keep cookie fallback migrated from v1.</p></div></div></div>
					</div>
				</div>
			</article>
		`;
		expect(collectDomSearchRanges(root, 'cookie fallback', { scope: 'all' }).ranges.map((r) => r.source)).toEqual(['tool']);
		expect(collectDomSearchRanges(root, 'cookie fallback', { scope: 'replies' }).ranges).toHaveLength(0);

		const step: ToolStep = {
			id: 'cmp-1',
			kind: 'compaction',
			label: 'Context compacted',
			status: 'ok',
			compaction: {
				state: 'done',
				trigger: 'manual',
				focus: 'auth tokens',
				duration_ms: 48_000,
				started_at: '2026-12-22T01:00:00Z',
				before_tokens: 965_000,
				summary: 'Keep cookie fallback migrated from v1.'
			}
		};
		const turn = makeTurn({ id: 'turn-1', prompt: '/compact auth tokens', system_note: 'Context compaction', steps: [step], assistant_md: '' });
		// What the page shows and what the search knows agree, field for field.
		for (const q of ['cookie fallback', '48s', 'auth tokens', 'from']) {
			expect(searchTurns([turn], q, { scope: 'tools' }).matches.length, q).toBe(
				collectDomSearchRanges(root, q, { scope: 'tools' }).ranges.length
			);
		}
		expect(searchTurns([turn], 'cookie fallback', { scope: 'replies' }).matches).toHaveLength(0);
		// The prompt of a compaction turn is never drawn.
		expect(searchTurns([turn], 'compact', { scope: 'prompts' }).matches).toHaveLength(0);
	});

	it('announces a compaction once, without the clock, and ties the row to what it opens', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const runningComp = mount(CompactionRow, {
			target,
			props: {
				step: {
					id: 'cmp-run',
					kind: 'compaction',
					label: 'Compacting context',
					status: 'running',
					compaction: { state: 'running', trigger: 'manual', started_at: new Date(Date.now() - 5000).toISOString() }
				},
				live: true
			}
		});
		flushSync();
		const liveRegion = target.querySelector('[role="status"]');
		expect(liveRegion).not.toBeNull();
		expect(liveRegion?.querySelector('.cmp-num')).toBeNull();
		expect(target.querySelector('.cmp-num')?.getAttribute('aria-hidden')).toBe('true');
		unmount(runningComp);

		target.innerHTML = '';
		const doneComp = mount(CompactionRow, {
			target,
			props: {
				step: {
					id: 'cmp-done',
					kind: 'compaction',
					label: 'Context compacted',
					status: 'ok',
					compaction: { state: 'done', trigger: 'manual', focus: 'auth tokens', started_at: '2026-12-22T01:00:00Z', summary: 'Kept.' }
				},
				live: false,
				focusRequest: { stepId: 'cmp-done', nonce: 1 }
			}
		});
		flushSync();
		const btn = target.querySelector<HTMLButtonElement>('button.cmp-toggle');
		expect(btn?.getAttribute('aria-expanded')).toBe('true');
		const controls = btn?.getAttribute('aria-controls');
		expect(controls && target.querySelector(`#${CSS.escape(controls)}`)).toBeTruthy();
		// A row read from history was never watched: it says nothing aloud.
		expect(target.querySelector('[role="status"]')).toBeNull();
		unmount(doneComp);
		target.remove();
	});
});
