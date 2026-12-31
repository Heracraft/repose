import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: 'local'
	}
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'jwt-test-token')
}));

import { toast } from 'svelte-sonner';
import { WorkspaceStore } from './store.svelte';
import type { AsideQuestionResponse, ThreadDetail } from './types';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

function sampleWorkingThread(): ThreadDetail {
	return {
		id: 'thr-1',
		machine: 'devbox',
		title: 'Fix auth middleware',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'supervised',
		bucket: 'active',
		status: 'working',
		pinned: false,
		settled: false,
		diff_additions: 12,
		diff_deletions: 3,
		turn_count: 1,
		context_tokens: 1200,
		output_tokens: 340,
		updated_at: '2026-12-11T12:00:00Z',
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'Refactor auth middleware',
				created_at: '2026-12-11T12:00:00Z',
				steps: [],
				assistant_md: 'Updating middleware...',
				streaming: true,
				edited_files: ['internal/auth/middleware.go'],
				context_tokens: 1200,
				output_tokens: 340
			}
		],
		queue: [],
		pending_approvals: []
	};
}

describe('workspaceStore ephemeral aside (/btw, /aside, /side)', () => {
	const originalFetch = globalThis.fetch;
	let store: WorkspaceStore;

	beforeEach(async () => {
		store = new WorkspaceStore();
		const thread = sampleWorkingThread();
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/health')) {
				return jsonResponse({ ok: true, mode: 'local', local_machine: 'devbox', preview_origin: '' });
			}
			if (url.endsWith('/fleet')) {
				return jsonResponse({
					machines: [
						{
							slug: 'devbox',
							name: 'devbox',
							state: 'running',
							size: 'small',
							is_local: true,
							memory_mb: 4096,
							memory_used_mb: 1024,
							disk_gb: 20,
							disk_used_gb: 5,
							keep_awake: false,
							default_repo: '/home/dev/app',
							active_ports: 0,
							pending_approvals: 0,
							active_threads: 1
						}
					],
					needs_you_count: 0,
					active_count: 1
				});
			}
			if (url.includes('/threads') && !url.includes('/thr-1')) {
				return jsonResponse({ threads: [thread] });
			}
			if (/\/threads\/thr-1(\?view=light\S*)?$/.test(url)) {
				return jsonResponse({ thread });
			}
			if (url.includes('/agents')) {
				return jsonResponse({
					agents: [
						{
							kind: 'claude',
							label: 'Claude',
							installed: true,
							default_model: 'claude-sonnet-4-6',
							models: [{ id: 'claude-sonnet-4-6', label: 'Sonnet 4.6' }]
						}
					]
				});
			}
			if (url.includes('/commands')) return jsonResponse({ commands: [] });
			if (url.includes('/git')) {
				return jsonResponse({ worktrees: [], active_worktree: '/home/dev/app', files: [], ahead: 0, behind: 0 });
			}
			if (url.includes('/ports')) return jsonResponse({ ports: [] });
			if (url.includes('/governance')) {
				return jsonResponse({
					machine: 'devbox',
					connectors: [],
					pending_approvals: [],
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: []
				});
			}
			if (url.includes('/terminals')) return jsonResponse({ terminals: [] });
			return jsonResponse({});
		}) as typeof fetch;

		await store.selectMachine('devbox');
		await store.selectThread('devbox', 'thr-1');
	});

	afterEach(() => {
		store.dismissAside();
		globalThis.fetch = originalFetch;
		vi.restoreAllMocks();
	});

	it('answers side questions while thread is working without mutating turns or creating threads', async () => {
		const asideCalls: string[] = [];
		const forkCalls: string[] = [];
		const prevFetch = globalThis.fetch;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/threads/thr-1/aside')) {
				asideCalls.push(String(init?.body ?? ''));
				const res: AsideQuestionResponse = {
					question: 'What file is being edited?',
					answer_md: 'It is editing `internal/auth/middleware.go`.',
					agent: 'claude',
					model: 'claude-sonnet-4-6',
					duration_ms: 420
				};
				return jsonResponse(res);
			}
			if (url.includes('/fork')) {
				forkCalls.push(url);
			}
			return prevFetch(input, init);
		}) as typeof fetch;

		const turnsBefore = store.activeThread?.turns.length ?? 0;
		const threadsBefore = store.threads.length;

		await store.askAside('What file is being edited?');

		expect(asideCalls).toHaveLength(1);
		expect(forkCalls).toHaveLength(0);
		expect(store.threads.length).toBe(threadsBefore);
		expect(store.activeThread?.turns.length).toBe(turnsBefore);
		expect(store.activeAside?.status).toBe('ready');
		expect(store.activeAside?.answerMd).toContain('internal/auth/middleware.go');

		// Escape via closeTopOverlay dismisses aside, and bare /btw can reopen it.
		expect(store.closeTopOverlay()).toBe(true);
		expect(store.activeAside).toBeNull();
		expect(store.canReopenLastAside).toBe(true);
		expect(store.reopenLastAside()).toBe(true);
		expect(store.activeAside?.status).toBe('ready');
	});

	it('shows actionable error on 404 from older daemon without forking a thread or duplicating a toast', async () => {
		const toastErrorSpy = vi.spyOn(toast, 'error').mockImplementation(() => '');
		const forkCalls: string[] = [];
		const prevFetch = globalThis.fetch;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/threads/thr-1/aside')) {
				return jsonResponse({ error: '404 page not found' }, 404);
			}
			if (url.includes('/fork')) {
				forkCalls.push(url);
			}
			return prevFetch(input, init);
		}) as typeof fetch;

		await store.askAside('Does this work on older daemons?');

		expect(forkCalls).toHaveLength(0);
		expect(store.activeAside?.status).toBe('error');
		expect(store.activeAside?.errorMessage).toContain('Workspace service');
		expect(toastErrorSpy).not.toHaveBeenCalled();
	});

	it('cancels an in-flight aside request when dismissed', async () => {
		let aborted = false;
		let fetchStarted!: () => void;
		const startedPromise = new Promise<void>((resolve) => {
			fetchStarted = resolve;
		});
		const prevFetch = globalThis.fetch;
		globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/threads/thr-1/aside')) {
				fetchStarted();
				return new Promise<Response>((_, reject) => {
					init?.signal?.addEventListener('abort', () => {
						aborted = true;
						const err = new Error('Aborted');
						err.name = 'AbortError';
						reject(err);
					});
				});
			}
			return prevFetch(input, init);
		}) as typeof fetch;

		const pending = store.askAside('Slow question');
		expect(store.activeAside?.status).toBe('loading');
		await startedPromise;

		store.dismissAside();
		await pending;

		expect(aborted).toBe(true);
		expect(store.activeAside).toBeNull();
	});

	it('uses machine-level aside endpoint when composing a new draft thread', async () => {
		const calledUrls: string[] = [];
		const prevFetch = globalThis.fetch;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/machines/devbox/aside')) {
				calledUrls.push(url);
				return jsonResponse({
					question: 'What port is the app on?',
					answer_md: 'Port 5173.',
					agent: 'claude',
					model: 'claude-sonnet-4-6',
					duration_ms: 150
				});
			}
			return prevFetch(input, init);
		}) as typeof fetch;

		store.startDraftThread('devbox');
		await store.askAside('What port is the app on?');

		expect(calledUrls).toHaveLength(1);
		expect(store.activeAside?.status).toBe('ready');
		expect(store.activeAside?.answerMd).toBe('Port 5173.');
	});
});
