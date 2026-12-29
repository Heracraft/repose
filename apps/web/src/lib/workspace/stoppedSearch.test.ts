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
import type { Project, ProjectWorkspaceThreads } from '$lib/api/types';
import { clearControlPlaneCaches } from './hosted';
import { workspaceMode } from './mode.svelte';
import { searchCachedRestingThreads } from './restingSearch';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { ThreadDetail, ThreadSummary } from './types';

function makeProject(overrides: Partial<Project> = {}): Project {
	return {
		id: '01900000-0000-7000-8000-000000000001',
		name: 'active-box',
		slug: 'active-box',
		remote_url: '',
		class: 'tiny',
		state: 'running',
		agent_default: 'claude',
		hold_base_updates: false,
		base_version: '2026.12.28.1',
		config_revision_id: 'rev-1',
		volume_bytes: 20 * 1024 ** 3,
		disk_used_bytes: 2 * 1024 ** 3,
		mem_used_bytes: 512 * 1024 * 1024,
		created_at: '2026-12-20T00:00:00Z',
		cost_today_cents: 0,
		cost_month_cents: 0,
		keep_awake: false,
		...overrides
	};
}

function makeSummary(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'thr-1',
		machine: 'active-box',
		title: 'Live thread',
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
		updated_at: '2026-12-28T10:00:00Z',
		...overrides
	};
}

function makeDetail(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		...makeSummary(overrides),
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'Investigate stopped search caching',
				created_at: '2026-12-28T10:00:00Z',
				steps: [],
				assistant_md: 'Found the root cause in nebula_migration_plan.',
				streaming: false,
				edited_files: [],
				context_tokens: 1000,
				output_tokens: 200
			}
		],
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

describe('stopped-machine thread search and read-only open (I-2765)', () => {
	const origFetch = globalThis.fetch;

	beforeEach(() => {
		localStorage.clear();
		workspaceThreadCache.clear();
		workspaceMode.clearProjects();
		workspaceMode.setModeForTest('hosted');
		clearControlPlaneCaches();
	});

	afterEach(() => {
		globalThis.fetch = origFetch;
		vi.restoreAllMocks();
		workspaceThreadCache.clear();
		workspaceMode.clearProjects();
		workspaceMode.setModeForTest('detecting');
		clearControlPlaneCaches();
	});

	function setupFleet(opts: {
		projects: Project[];
		threadIndex?: ProjectWorkspaceThreads[];
		liveThreadsBySlug?: Record<string, ThreadSummary[]>;
		detailsByKey?: Record<string, ThreadDetail>;
	}) {
		const projectMap = new Map(opts.projects.map((p) => [p.id, { ...p }]));
		const startCalls: string[] = [];
		const stopCalls: string[] = [];
		const putIndexCalls: { id: string; count: number; order: string }[] = [];
		const lifecycleOrder: string[] = [];
		const getThreadCalls: string[] = [];

		vi.spyOn(apiClient, 'listProjects').mockImplementation(async () =>
			Array.from(projectMap.values())
		);
		vi.spyOn(apiClient, 'getProject').mockImplementation(async (id) => {
			const p = projectMap.get(id);
			if (!p) throw new Error('missing project');
			return { ...p };
		});
		vi.spyOn(apiClient, 'listQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectConnectors').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectGrants').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listWebhooks').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggers').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggerRuns').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listSnapshots').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listWorkspaceThreadIndex').mockResolvedValue(opts.threadIndex ?? []);
		vi.spyOn(apiClient, 'putWorkspaceThreads').mockImplementation(async (id, threads) => {
			lifecycleOrder.push(`putIndex:${id}`);
			putIndexCalls.push({ id, count: threads.length, order: 'putIndex' });
			return {
				project_id: id,
				slug: projectMap.get(id)?.slug ?? id,
				updated_at: '2026-12-28T12:00:00Z',
				threads
			};
		});
		vi.spyOn(apiClient, 'startProject').mockImplementation(async (id) => {
			const p = projectMap.get(id);
			if (!p) throw new Error('missing project');
			startCalls.push(p.slug);
			lifecycleOrder.push(`start:${p.slug}`);
			p.state = 'running';
			p.resting = null;
			return { op_id: 'op-start-1' };
		});
		vi.spyOn(apiClient, 'stopProject').mockImplementation(async (id) => {
			const p = projectMap.get(id);
			if (!p) throw new Error('missing project');
			stopCalls.push(p.slug);
			lifecycleOrder.push(`stop:${p.slug}`);
			p.state = 'stopped';
			p.resting = null;
			return { op_id: 'op-stop-1' };
		});
		vi.spyOn(apiClient, 'getOp').mockResolvedValue({
			id: 'op-1',
			kind: 'start',
			state: 'done',
			created_at: '2026-12-28T12:00:00Z'
		} as never);

		globalThis.fetch = vi.fn(async (input) => {
			const url = String(input);
			if (url.includes('/workspace/stream-ticket')) {
				return jsonResponse({
					ok: true,
					events_path: '/v1/workspace/stream/events',
					pty_path: '/v1/workspace/stream/pty',
					expires_at: '2026-12-29T00:00:00Z'
				});
			}
			const listMatch = url.match(/\/workspace\/threads(?:\?.*machine=([^&]+))?/);
			if (listMatch) {
				const slug = decodeURIComponent(listMatch[1] ?? '');
				return jsonResponse({ threads: opts.liveThreadsBySlug?.[slug] ?? [] });
			}
			const detailMatch = url.match(/\/workspace\/machines\/([^/]+)\/threads\/([^/?]+)/);
			if (detailMatch) {
				const slug = decodeURIComponent(detailMatch[1]);
				const tid = decodeURIComponent(detailMatch[2]);
				getThreadCalls.push(`${slug}::${tid}`);
				const detail = opts.detailsByKey?.[`${slug}::${tid}`];
				if (!detail) return jsonResponse({ error: 'not found', code: 'not_found' }, 404);
				return jsonResponse({ thread: detail });
			}
			if (url.endsWith('/agents')) return jsonResponse({ agents: [] });
			if (url.includes('/commands')) return jsonResponse({ commands: [] });
			if (url.includes('/git'))
				return jsonResponse({ worktrees: [], active_worktree: '', files: [], ahead: 0, behind: 0 });
			if (url.endsWith('/ports')) return jsonResponse({ ports: [] });
			if (url.endsWith('/terminals')) return jsonResponse({ windows: [] });
			if (url.endsWith('/preferences')) return jsonResponse({ notify_when_away: false });
			if (url.endsWith('/governance'))
				return jsonResponse({
					machine: '',
					connectors: [],
					pending_approvals: [],
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: []
				});
			return jsonResponse({});
		}) as unknown as typeof fetch;

		return { startCalls, stopCalls, putIndexCalls, lifecycleOrder, getThreadCalls, projectMap };
	}

	it('seeds stopped machine titles from /me/workspace-threads while keeping them out of the active rail', async () => {
		const activeP = makeProject({ id: 'p-active', slug: 'active-box', name: 'active-box' });
		const stoppedP = makeProject({
			id: 'p-stopped',
			slug: 'old-billing',
			name: 'old-billing',
			state: 'stopped'
		});

		setupFleet({
			projects: [activeP, stoppedP],
			threadIndex: [
				{
					project_id: 'p-stopped',
					slug: 'old-billing',
					updated_at: '2026-12-27T15:00:00Z',
					threads: [
						{
							id: 'thr-old-1',
							title: 'Rotate Stripe webhook secret',
							agent: 'claude',
							pinned: false,
							settled: true,
							updated_at: '2026-12-27T14:55:00Z'
						}
					]
				}
			],
			liveThreadsBySlug: {
				'active-box': [makeSummary({ id: 'thr-live-1', machine: 'active-box', title: 'Live task' })]
			},
			detailsByKey: {
				'active-box::thr-live-1': makeDetail({ id: 'thr-live-1', machine: 'active-box' })
			}
		});

		const store = new WorkspaceStore();
		await store.init();
		// Allow async #pullThreadIndex to settle.
		await new Promise((r) => setTimeout(r, 10));

		// Stopped machine stays out of the active sidebar thread list.
		expect(store.threads.some((t) => t.machine === 'old-billing')).toBe(false);

		// Stopped machine summaries ARE seeded into workspaceThreadCache and searchable.
		const cachedSummaries = workspaceThreadCache.getMachineSummaries('old-billing', { resting: true });
		expect(cachedSummaries.map((t) => t.id)).toEqual(['thr-old-1']);

		const searchRes = searchCachedRestingThreads({
			query: 'Stripe webhook',
			params: { scope: 'all' },
			restingMachines: store.machines.filter((m) => m.state === 'stopped'),
			cachedDetails: [],
			cachedSummaries
		});
		expect(searchRes.results).toHaveLength(1);
		expect(searchRes.results[0].machine_state).toBe('stopped');
		expect(searchRes.results[0].title_match).toBe(true);
		expect(searchRes.restingTitlesOnly).toBe(1);
		store.dispose();
	});

	it('opens a cached stopped-machine thread read-only without starting the VM or firing getThread', async () => {
		const activeP = makeProject({ id: 'p-active', slug: 'active-box', name: 'active-box' });
		const stoppedP = makeProject({
			id: 'p-stopped',
			slug: 'old-billing',
			name: 'old-billing',
			state: 'stopped'
		});
		const stoppedDetail = makeDetail({
			id: 'thr-stopped-cached',
			machine: 'old-billing',
			title: 'Nebula migration plan'
		});
		workspaceThreadCache.replaceMachineSummaries('old-billing', [stoppedDetail]);
		workspaceThreadCache.setDetail(stoppedDetail);

		const { startCalls, getThreadCalls } = setupFleet({
			projects: [activeP, stoppedP],
			liveThreadsBySlug: { 'active-box': [] },
			detailsByKey: {}
		});

		const store = new WorkspaceStore();
		await store.init();
		getThreadCalls.length = 0;

		await store.selectThread('old-billing', 'thr-stopped-cached', { preserveSurface: true });

		expect(startCalls).toEqual([]);
		expect(getThreadCalls).toEqual([]);
		expect(store.activeMachineSlug).toBe('old-billing');
		expect(store.activeThreadId).toBe('thr-stopped-cached');
		expect(store.activeThread?.id).toBe('thr-stopped-cached');
		expect(store.activeThreadFromCache).toBe(true);
		expect(store.error).toBeNull();
		expect(store.wakingState).toBeNull();
		store.dispose();
	});

	it('opens an uncached stopped-machine thread cleanly with synced title and loads live once started', async () => {
		const activeP = makeProject({ id: 'p-active', slug: 'active-box', name: 'active-box' });
		const stoppedP = makeProject({
			id: 'p-stopped',
			slug: 'old-billing',
			name: 'old-billing',
			state: 'stopped'
		});
		const liveAfterStart = makeDetail({
			id: 'thr-old-1',
			machine: 'old-billing',
			title: 'Rotate Stripe webhook secret'
		});

		const { startCalls, getThreadCalls } = setupFleet({
			projects: [activeP, stoppedP],
			threadIndex: [
				{
					project_id: 'p-stopped',
					slug: 'old-billing',
					updated_at: '2026-12-27T15:00:00Z',
					threads: [
						{
							id: 'thr-old-1',
							title: 'Rotate Stripe webhook secret',
							agent: 'claude',
							pinned: false,
							settled: true,
							updated_at: '2026-12-27T14:55:00Z'
						}
					]
				}
			],
			liveThreadsBySlug: {
				'active-box': [],
				'old-billing': [liveAfterStart]
			},
			detailsByKey: {
				'old-billing::thr-old-1': liveAfterStart
			}
		});

		const store = new WorkspaceStore();
		await store.init();
		await new Promise((r) => setTimeout(r, 10));
		getThreadCalls.length = 0;

		// Select uncached stopped thread: no auto-start, no failing 409 request, title resolved via summary.
		await store.selectThread('old-billing', 'thr-old-1');
		expect(startCalls).toEqual([]);
		expect(getThreadCalls).toEqual([]);
		expect(store.activeMachineSlug).toBe('old-billing');
		expect(store.activeThreadId).toBe('thr-old-1');
		expect(store.activeThread).toBeUndefined();
		expect(store.activeThreadSummary?.title).toBe('Rotate Stripe webhook secret');
		expect(store.error).toBeNull();

		// User explicitly clicks Start -> VM starts and automatically loads the selected thread live.
		await store.runLifecycle('old-billing', 'start');
		await new Promise((r) => setTimeout(r, 20));

		expect(startCalls).toEqual(['old-billing']);
		expect(getThreadCalls).toContain('old-billing::thr-old-1');
		expect(store.activeThread?.id).toBe('thr-old-1');
		expect(store.activeThreadFromCache).toBe(false);
		store.dispose();
	});

	it('flushes active thread detail and thread-title index before stopping a running machine', async () => {
		const activeP = makeProject({ id: 'p-active', slug: 'active-box', name: 'active-box' });
		const liveThread = makeDetail({
			id: 'thr-live-1',
			machine: 'active-box',
			title: 'Final work before stop'
		});

		const { lifecycleOrder, stopCalls } = setupFleet({
			projects: [activeP],
			liveThreadsBySlug: { 'active-box': [liveThread] },
			detailsByKey: { 'active-box::thr-live-1': liveThread }
		});

		const store = new WorkspaceStore();
		await store.init();
		await store.selectThread('active-box', 'thr-live-1');

		await store.runLifecycle('active-box', 'stop');

		expect(stopCalls).toEqual(['active-box']);
		const putIdx = lifecycleOrder.indexOf('putIndex:active-box');
		const stopIdx = lifecycleOrder.indexOf('stop:active-box');
		expect(putIdx).toBeGreaterThanOrEqual(0);
		expect(stopIdx).toBeGreaterThan(putIdx);
		// Active thread stays cached after stop.
		expect(workspaceThreadCache.getDetail('active-box', 'thr-live-1')?.detail.title).toBe(
			'Final work before stop'
		);
		store.dispose();
	});

	it('lazily backfills unvisited recent threads on the active awake machine without touching stopped ones', async () => {
		const activeP = makeProject({ id: 'p-active', slug: 'active-box', name: 'active-box' });
		const stoppedP = makeProject({
			id: 'p-stopped',
			slug: 'old-billing',
			name: 'old-billing',
			state: 'stopped'
		});
		const thr1 = makeDetail({
			id: 'thr-1',
			machine: 'active-box',
			title: 'Visited thread',
			updated_at: '2026-12-28T11:00:00Z'
		});
		const thr2 = makeDetail({
			id: 'thr-2',
			machine: 'active-box',
			title: 'Unvisited recent thread',
			updated_at: '2026-12-28T10:30:00Z'
		});

		const { getThreadCalls } = setupFleet({
			projects: [activeP, stoppedP],
			liveThreadsBySlug: { 'active-box': [thr1, thr2] },
			detailsByKey: {
				'active-box::thr-1': thr1,
				'active-box::thr-2': thr2
			}
		});

		const store = new WorkspaceStore();
		await store.init();
		// Wait past the 1500ms warm-cache debounce + sequential fetch.
		await new Promise((r) => setTimeout(r, 1900));

		expect(getThreadCalls).toContain('active-box::thr-2');
		expect(getThreadCalls.some((k) => k.startsWith('old-billing::'))).toBe(false);
		expect(workspaceThreadCache.getDetail('active-box', 'thr-2')?.detail.title).toBe(
			'Unvisited recent thread'
		);
		store.dispose();
	});
});
