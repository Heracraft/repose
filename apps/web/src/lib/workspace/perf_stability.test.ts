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

import { computeInlineEditDiff } from './diff';
import { workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { CompactMutationResponse, ThreadDetail, ThreadSummary, Turn } from './types';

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
			if (url.endsWith('/threads/thr-perf')) {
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
		const threadGets = fetchedUrls.filter((u) => u.endsWith('/threads/thr-perf'));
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
			if (url.endsWith('/threads/thr-perf')) {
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
			if (url.endsWith('/threads/thr-perf')) {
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
});
