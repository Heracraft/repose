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

import * as apiClient from '$lib/api/client';
import type { Project } from '$lib/api/types';
import { clearControlPlaneCaches } from './hosted';
import {
	getLastOpenThreadForMachine,
	LAST_OPEN_THREAD_STORAGE_KEY,
	loadLastOpenThreads,
	MAX_PERSISTED_LAST_THREAD_MACHINES,
	pruneLastOpenMachines,
	pruneLastOpenThread,
	recordLastOpenThread,
	resolveInitialWorkspaceTarget
} from './lastOpenThread';
import { workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { Machine, ThreadDetail, ThreadSummary } from './types';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

function makeMachine(overrides: Partial<Machine> = {}): Machine {
	return {
		slug: 'alpha',
		name: 'alpha',
		state: 'running',
		size: 'small',
		is_local: false,
		memory_mb: 4096,
		memory_used_mb: 512,
		disk_gb: 40,
		disk_used_gb: 5,
		keep_awake: false,
		default_repo: '/home/dev/alpha',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 1,
		...overrides
	};
}

function makeProject(overrides: Partial<Project> = {}): Project {
	return {
		id: '01900000-0000-7000-8000-000000000001',
		slug: 'alpha',
		name: 'alpha',
		class: 'small',
		state: 'running',
		created_at: '2026-12-01T00:00:00Z',
		updated_at: '2026-12-26T00:00:00Z',
		...overrides
	} as Project;
}

function makeSummary(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'thr-1',
		machine: 'alpha',
		title: 'Thread 1',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/alpha',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 100,
		output_tokens: 50,
		updated_at: '2026-12-26T12:00:00Z',
		...overrides
	};
}

function makeDetail(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		...makeSummary(overrides),
		turns: [],
		queue: [],
		pending_approvals: [],
		...overrides
	};
}

describe('lastOpenThread storage helpers', () => {
	beforeEach(() => {
		localStorage.clear();
	});

	it('records global last thread and per-machine last thread, ignoring optimistic IDs', () => {
		recordLastOpenThread('alpha', 'thr-a1');
		recordLastOpenThread('beta', 'thr-b2');
		recordLastOpenThread('beta', 'opt-thr-123');
		recordLastOpenThread('', 'thr-empty');

		expect(loadLastOpenThreads()).toEqual({
			last: { machine: 'beta', threadId: 'thr-b2' },
			byMachine: { alpha: 'thr-a1', beta: 'thr-b2' }
		});
		expect(getLastOpenThreadForMachine('alpha')).toBe('thr-a1');
		expect(getLastOpenThreadForMachine('beta')).toBe('thr-b2');
	});

	it('caps persisted machines at MAX_PERSISTED_LAST_THREAD_MACHINES using LRU order', () => {
		for (let i = 0; i < MAX_PERSISTED_LAST_THREAD_MACHINES + 10; i += 1) {
			recordLastOpenThread(`m-${i}`, `thr-${i}`);
		}
		const loaded = loadLastOpenThreads();
		const keys = Object.keys(loaded.byMachine);
		expect(keys).toHaveLength(MAX_PERSISTED_LAST_THREAD_MACHINES);
		expect(loaded.byMachine['m-0']).toBeUndefined();
		expect(loaded.byMachine[`m-${MAX_PERSISTED_LAST_THREAD_MACHINES + 9}`]).toBe(
			`thr-${MAX_PERSISTED_LAST_THREAD_MACHINES + 9}`
		);
	});

	it('prunes deleted threads and deleted machines cleanly', () => {
		recordLastOpenThread('alpha', 'thr-a1');
		recordLastOpenThread('beta', 'thr-b1');

		pruneLastOpenThread('beta', 'thr-b1');
		expect(loadLastOpenThreads()).toEqual({
			byMachine: { alpha: 'thr-a1' }
		});

		pruneLastOpenMachines(new Set(['gamma']));
		expect(localStorage.getItem(LAST_OPEN_THREAD_STORAGE_KEY)).toBeNull();
	});

	it('handles corrupt JSON and empty live fleet sets safely', () => {
		localStorage.setItem(LAST_OPEN_THREAD_STORAGE_KEY, '{corrupt');
		expect(loadLastOpenThreads()).toEqual({ byMachine: {} });

		recordLastOpenThread('alpha', 'thr-a1');
		pruneLastOpenMachines(new Set());
		expect(getLastOpenThreadForMachine('alpha')).toBe('thr-a1');
	});
});

describe('resolveInitialWorkspaceTarget', () => {
	const alpha = makeMachine({ slug: 'alpha' });
	const beta = makeMachine({ slug: 'beta' });
	const restingBeta = makeMachine({
		slug: 'beta',
		resting: { since: '2026-12-26T00:00:00Z', tier: 'frozen' }
	});

	const pinnedAlpha = makeSummary({
		id: 'thr-a-pinned',
		machine: 'alpha',
		pinned: true,
		updated_at: '2026-12-26T10:00:00Z'
	});
	const workAlpha = makeSummary({
		id: 'thr-a-work',
		machine: 'alpha',
		pinned: false,
		updated_at: '2026-12-26T09:00:00Z'
	});
	const workBeta = makeSummary({
		id: 'thr-b-work',
		machine: 'beta',
		pinned: false,
		updated_at: '2026-12-26T11:00:00Z'
	});

	it('restores saved.last on bare /workspace open even when another thread is pinned at the top', () => {
		const res = resolveInitialWorkspaceTarget({
			defaultMachine: 'alpha',
			machines: [alpha, beta],
			threads: [pinnedAlpha, workAlpha, workBeta],
			reachableSlugs: new Set(['alpha', 'beta']),
			saved: {
				last: { machine: 'beta', threadId: 'thr-b-work' },
				byMachine: { alpha: 'thr-a-work', beta: 'thr-b-work' }
			}
		});
		expect(res.targetMachine).toBe('beta');
		expect(res.targetThread?.id).toBe('thr-b-work');
		expect(res.preservedRestingSaved).toBe(false);
	});

	it('lets explicit requestedThreadId override saved state', () => {
		const res = resolveInitialWorkspaceTarget({
			requestedMachine: 'alpha',
			requestedThreadId: 'thr-a-pinned',
			defaultMachine: 'alpha',
			machines: [alpha, beta],
			threads: [pinnedAlpha, workAlpha, workBeta],
			reachableSlugs: new Set(['alpha', 'beta']),
			saved: {
				last: { machine: 'beta', threadId: 'thr-b-work' },
				byMachine: { alpha: 'thr-a-work', beta: 'thr-b-work' }
			}
		});
		expect(res.targetMachine).toBe('alpha');
		expect(res.targetThread?.id).toBe('thr-a-pinned');
	});

	it('restores per-machine saved thread when requestedMachine is given without threadId', () => {
		const res = resolveInitialWorkspaceTarget({
			requestedMachine: 'alpha',
			defaultMachine: 'alpha',
			machines: [alpha, beta],
			threads: [pinnedAlpha, workAlpha, workBeta],
			reachableSlugs: new Set(['alpha', 'beta']),
			saved: {
				last: { machine: 'beta', threadId: 'thr-b-work' },
				byMachine: { alpha: 'thr-a-work', beta: 'thr-b-work' }
			}
		});
		expect(res.targetMachine).toBe('alpha');
		expect(res.targetThread?.id).toBe('thr-a-work');
	});

	it('falls back without waking a resting saved machine and marks preservedRestingSaved', () => {
		const res = resolveInitialWorkspaceTarget({
			defaultMachine: 'alpha',
			machines: [alpha, restingBeta],
			threads: [pinnedAlpha, workAlpha, workBeta],
			reachableSlugs: new Set(['alpha']),
			saved: {
				last: { machine: 'beta', threadId: 'thr-b-work' },
				byMachine: { alpha: 'thr-a-work', beta: 'thr-b-work' }
			}
		});
		expect(res.targetMachine).toBe('alpha');
		expect(res.targetThread?.id).toBe('thr-a-work');
		expect(res.preservedRestingSaved).toBe(true);
	});

	it('skips settled or deleted saved threads in favor of open threads', () => {
		const settledWork = makeSummary({
			id: 'thr-a-work',
			machine: 'alpha',
			settled: true,
			bucket: 'settled'
		});
		const res = resolveInitialWorkspaceTarget({
			defaultMachine: 'alpha',
			machines: [alpha],
			threads: [pinnedAlpha, settledWork],
			reachableSlugs: new Set(['alpha']),
			saved: {
				last: { machine: 'alpha', threadId: 'thr-a-work' },
				byMachine: { alpha: 'thr-a-work' }
			}
		});
		expect(res.targetMachine).toBe('alpha');
		expect(res.targetThread?.id).toBe('thr-a-pinned');
	});
});

describe('WorkspaceStore last open thread persistence across reloads', () => {
	beforeEach(() => {
		localStorage.clear();
		workspaceThreadCache.clear();
		clearControlPlaneCaches();
		workspaceMode.setModeForTest('hosted');
	});

	afterEach(() => {
		clearControlPlaneCaches();
		vi.restoreAllMocks();
	});

	function setupHostedFleet(opts: {
		projects: Project[];
		threadsBySlug: Record<string, ThreadDetail[]>;
		onCreateThread?: (slug: string) => ThreadDetail;
	}) {
		const wakeCalls: string[] = [];
		const deletedIds = new Set<string>();
		const settledIds = new Set<string>();
		const idBySlug = new Map(opts.projects.map((p) => [p.slug, p.id]));
		const slugById = new Map(opts.projects.map((p) => [p.id, p.slug]));

		workspaceMode.registerProjects(opts.projects);
		vi.spyOn(apiClient, 'listProjects').mockImplementation(async () => opts.projects);
		vi.spyOn(apiClient, 'listWorkspaceThreadIndex').mockResolvedValue([]);
		vi.spyOn(apiClient, 'putWorkspaceThreads').mockImplementation(async (id, threads) => ({
			project_id: id,
			slug: slugById.get(id) ?? id,
			updated_at: '2026-12-26T12:00:00Z',
			threads
		}));
		vi.spyOn(apiClient, 'getWorkspaceState').mockResolvedValue({
			status: 'ok',
			envelope: { user_id: 'u1', revision: 0, updated_at: null, state: null }
		});
		vi.spyOn(apiClient, 'putWorkspaceState').mockResolvedValue({
			status: 'ok',
			envelope: {
				user_id: 'u1',
				revision: 1,
				updated_at: '2026-12-26T12:00:00Z',
				state: null
			}
		});
		vi.spyOn(apiClient, 'listQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectConnectors').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectGrants').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listWebhooks').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggers').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggerRuns').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listSnapshots').mockResolvedValue([]);
		vi.spyOn(apiClient, 'wakeProject').mockImplementation(async (id) => {
			wakeCalls.push(slugById.get(id) ?? id);
			return { was_resting: true, wake_ms: 50 };
		});

		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
			const url =
				typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
			const method = (init?.method ?? 'GET').toUpperCase();

			const match = url.match(/\/projects\/([^/]+)\/workspace\/(.+?)(?:\?|$)/);
			if (!match) return jsonResponse({});

			const projectId = decodeURIComponent(match[1]);
			const slug = slugById.get(projectId) ?? projectId;
			const rest = match[2];

			const liveThreads = (opts.threadsBySlug[slug] ?? [])
				.filter((t) => !deletedIds.has(`${slug}::${t.id}`))
				.map((t) =>
					settledIds.has(`${slug}::${t.id}`)
						? { ...t, settled: true, bucket: 'settled' as const }
						: t
				);

			if (rest === 'stream-ticket') {
				return jsonResponse({
					ok: true,
					events_path: '/v1/workspace/stream/events',
					pty_path: '/v1/workspace/stream/pty',
					expires_at: '2026-12-27T00:00:00Z'
				});
			}
			if (rest === 'threads' && method === 'GET') {
				return jsonResponse({ threads: liveThreads });
			}
			const machinePrefix = `machines/${encodeURIComponent(slug)}/`;
			const sub = rest.startsWith(machinePrefix) ? rest.slice(machinePrefix.length) : rest;

			if (sub === 'threads' && method === 'POST') {
				const created = opts.onCreateThread
					? opts.onCreateThread(slug)
					: makeDetail({ id: 'thr-created', machine: slug, title: 'Created thread' });
				opts.threadsBySlug[slug] = [created, ...(opts.threadsBySlug[slug] ?? [])];
				return jsonResponse({ thread: created }, 201);
			}
			if (sub.startsWith('threads/')) {
				const parts = sub.split('/');
				const tid = decodeURIComponent(parts[1]);
				if (parts.length === 2 && method === 'GET') {
					const found = liveThreads.find((t) => t.id === tid);
					if (!found) return jsonResponse({ error: 'not found' }, 404);
					return jsonResponse({ thread: found });
				}
				if (parts.length === 2 && method === 'DELETE') {
					deletedIds.add(`${slug}::${tid}`);
					return jsonResponse({ ok: true });
				}
				if (parts.length === 2 && method === 'PATCH') {
					const body = JSON.parse(String(init?.body ?? '{}')) as { settled?: boolean };
					if (body.settled === true) settledIds.add(`${slug}::${tid}`);
					if (body.settled === false) settledIds.delete(`${slug}::${tid}`);
					const found = liveThreads.find((t) => t.id === tid);
					if (!found) return jsonResponse({ error: 'not found' }, 404);
					return jsonResponse({
						thread: {
							...found,
							settled: Boolean(body.settled),
							bucket: body.settled ? 'settled' : 'ready'
						}
					});
				}
				if (parts[2] === 'checkpoints') {
					return jsonResponse({ checkpoints: [] });
				}
			}
			if (sub === 'agents') return jsonResponse({ agents: [] });
			if (sub === 'governance') return jsonResponse({ pending_approvals: [], grants: [] });
			if (sub === 'terminals') return jsonResponse({ windows: [] });
			if (sub === 'preferences') return jsonResponse({ notify_when_away: false });
			if (sub === 'ports') return jsonResponse({ ports: [] });
			if (sub.startsWith('git/')) {
				return jsonResponse({
					worktrees: [],
					active_worktree: '',
					files: [],
					ahead: 0,
					behind: 0
				});
			}
			return jsonResponse({});
		});

		return { wakeCalls, idBySlug };
	}

	it('reopens the exact last thread across machines instead of the top pinned thread', async () => {
		const alphaP = makeProject({ id: 'p-alpha', slug: 'alpha', name: 'alpha' });
		const betaP = makeProject({ id: 'p-beta', slug: 'beta', name: 'beta' });
		const aPinned = makeDetail({
			id: 'thr-a-pinned',
			machine: 'alpha',
			title: 'Pinned top',
			pinned: true,
			updated_at: '2026-12-26T12:00:00Z'
		});
		const aWork = makeDetail({
			id: 'thr-a-work',
			machine: 'alpha',
			title: 'Working on alpha',
			pinned: false,
			updated_at: '2026-12-26T10:00:00Z'
		});
		const bPinned = makeDetail({
			id: 'thr-b-pinned',
			machine: 'beta',
			title: 'Beta pinned',
			pinned: true,
			updated_at: '2026-12-26T11:00:00Z'
		});
		const bWork = makeDetail({
			id: 'thr-b-work',
			machine: 'beta',
			title: 'Working on beta',
			pinned: false,
			updated_at: '2026-12-26T09:00:00Z'
		});

		setupHostedFleet({
			projects: [alphaP, betaP],
			threadsBySlug: {
				alpha: [aPinned, aWork],
				beta: [bPinned, bWork]
			}
		});

		const store1 = new WorkspaceStore();
		await store1.init();
		// First launch with no saved state opens top pinned thread on default machine.
		expect(store1.activeMachineSlug).toBe('alpha');
		expect(store1.activeThreadId).toBe('thr-a-pinned');

		// User works on unpinned thread on alpha, then switches to unpinned thread on beta.
		await store1.selectThread('alpha', 'thr-a-work');
		await store1.selectThread('beta', 'thr-b-work');
		store1.dispose();

		// Reopening app (/workspace) lands back on beta / thr-b-work.
		const store2 = new WorkspaceStore();
		await store2.init();
		expect(store2.activeMachineSlug).toBe('beta');
		expect(store2.activeThreadId).toBe('thr-b-work');

		// Switching back to alpha restores alpha's last thread (thr-a-work), not thr-a-pinned.
		await store2.selectMachine('alpha');
		expect(store2.activeMachineSlug).toBe('alpha');
		expect(store2.activeThreadId).toBe('thr-a-work');
		store2.dispose();

		// Opening /workspace/beta explicitly restores beta's last thread (thr-b-work).
		const store3 = new WorkspaceStore();
		await store3.init({ machine: 'beta' });
		expect(store3.activeMachineSlug).toBe('beta');
		expect(store3.activeThreadId).toBe('thr-b-work');
		store3.dispose();

		// Explicit deep link still overrides saved state.
		const store4 = new WorkspaceStore();
		await store4.init({ machine: 'alpha', threadId: 'thr-a-pinned' });
		expect(store4.activeMachineSlug).toBe('alpha');
		expect(store4.activeThreadId).toBe('thr-a-pinned');
		store4.dispose();
	});

	it('never auto-wakes a resting saved machine on reopen and preserves saved.last across fallback', async () => {
		const alphaP = makeProject({ id: 'p-alpha', slug: 'alpha', name: 'alpha' });
		const betaAwake = makeProject({ id: 'p-beta', slug: 'beta', name: 'beta' });
		const betaResting = makeProject({
			id: 'p-beta',
			slug: 'beta',
			name: 'beta',
			resting: { since: '2026-12-26T15:00:00Z', tier: 'frozen' }
		});
		const aPinned = makeDetail({ id: 'thr-a-pinned', machine: 'alpha', pinned: true });
		const aWork = makeDetail({ id: 'thr-a-work', machine: 'alpha', pinned: false });
		const bWork = makeDetail({ id: 'thr-b-work', machine: 'beta', pinned: false });

		recordLastOpenThread('alpha', 'thr-a-work');
		recordLastOpenThread('beta', 'thr-b-work');

		const { wakeCalls } = setupHostedFleet({
			projects: [alphaP, betaResting],
			threadsBySlug: {
				alpha: [aPinned, aWork],
				beta: [bWork]
			}
		});

		const store1 = new WorkspaceStore();
		await store1.init();
		expect(wakeCalls).toEqual([]);
		expect(store1.activeMachineSlug).toBe('alpha');
		expect(store1.activeThreadId).toBe('thr-a-work');
		// Fallback did not clobber saved.last pointing at resting beta.
		expect(loadLastOpenThreads().last).toEqual({ machine: 'beta', threadId: 'thr-b-work' });
		store1.dispose();

		// Once beta is awake again, reopening /workspace returns to beta / thr-b-work.
		vi.restoreAllMocks();
		setupHostedFleet({
			projects: [alphaP, betaAwake],
			threadsBySlug: {
				alpha: [aPinned, aWork],
				beta: [bWork]
			}
		});
		const store2 = new WorkspaceStore();
		await store2.init();
		expect(store2.activeMachineSlug).toBe('beta');
		expect(store2.activeThreadId).toBe('thr-b-work');
		store2.dispose();
	});

	it('records newly created threads and prunes deleted or settled threads cleanly', async () => {
		const alphaP = makeProject({ id: 'p-alpha', slug: 'alpha', name: 'alpha' });
		const aPinned = makeDetail({ id: 'thr-a-pinned', machine: 'alpha', pinned: true });
		const aSecond = makeDetail({ id: 'thr-a-second', machine: 'alpha', pinned: false });

		setupHostedFleet({
			projects: [alphaP],
			threadsBySlug: { alpha: [aPinned, aSecond] },
			onCreateThread: () =>
				makeDetail({
					id: 'thr-new-42',
					machine: 'alpha',
					title: 'Fresh thread',
					pinned: false
				})
		});

		const store1 = new WorkspaceStore();
		await store1.init();
		await store1.createThread({ prompt: 'Hello' });
		expect(store1.activeThreadId).toBe('thr-new-42');
		expect(loadLastOpenThreads().last).toEqual({ machine: 'alpha', threadId: 'thr-new-42' });
		store1.dispose();

		// Reopen lands on the newly created thread.
		const store2 = new WorkspaceStore();
		await store2.init();
		expect(store2.activeThreadId).toBe('thr-new-42');

		// Marking it done moves to the next open thread and updates persistence.
		await store2.settleThread('alpha', 'thr-new-42', true);
		expect(store2.activeThreadId).toBe('thr-a-pinned');
		expect(loadLastOpenThreads().last).toEqual({ machine: 'alpha', threadId: 'thr-a-pinned' });

		// Switching to thr-a-second and deleting it moves back cleanly.
		await store2.selectThread('alpha', 'thr-a-second');
		await store2.deleteThread('alpha', 'thr-a-second');
		expect(store2.activeThreadId).toBe('thr-a-pinned');
		expect(loadLastOpenThreads().last).toEqual({ machine: 'alpha', threadId: 'thr-a-pinned' });
		store2.dispose();
	});
});
