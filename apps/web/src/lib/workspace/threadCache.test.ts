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
import { ApiError } from '$lib/api/errors';
import type { Project } from '$lib/api/types';
import { clearControlPlaneCaches } from './hosted';
import { resolveWorkspaceMode, workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import {
	getFinderExcludedMachines,
	isThreadDetailEquivalent,
	normalizeRestingSummary,
	setFinderMachineExcluded,
	WorkspaceThreadCache,
	workspaceThreadCache
} from './threadCache';
import { buildGroupsView } from './sidebarOrg';
import { workspaceThreadIndexDb } from './threadIndexDb';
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
		base_version: '2026.12.11.1',
		config_revision_id: 'rev-1',
		volume_bytes: 20 * 1024 ** 3,
		disk_used_bytes: 2 * 1024 ** 3,
		mem_used_bytes: 512 * 1024 * 1024,
		created_at: '2026-12-11T00:00:00Z',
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
		title: 'Fix thread latency',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'supervised',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 1000,
		output_tokens: 200,
		updated_at: '2026-12-11T21:00:00Z',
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
				prompt: 'Check health',
				created_at: '2026-12-11T21:00:00Z',
				steps: [],
				assistant_md: 'All green.',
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

describe('WorkspaceThreadCache', () => {
	beforeEach(() => {
		localStorage.clear();
	});

	it('normalizes stale working summaries on resting machines to idle/ready', () => {
		const working = makeSummary({ status: 'working', bucket: 'active', status_line: 'Running tests' });
		const norm = normalizeRestingSummary(working);
		expect(norm.status).toBe('idle');
		expect(norm.bucket).toBe('ready');
		expect(norm.status_line).toBeUndefined();
	});

	it('persists summaries and compact previews across cache instances, stripping data: URLs', () => {
		const cacheA = new WorkspaceThreadCache();
		cacheA.replaceMachineSummaries('frozen-box', [
			makeSummary({ id: 'thr-f1', machine: 'frozen-box', title: 'Cache invariants' })
		]);
		cacheA.setDetail(
			makeDetail({
				id: 'thr-f1',
				machine: 'frozen-box',
				title: 'Cache invariants',
				turns: [
					{
						id: 'turn-1',
						index: 0,
						prompt: 'Look at this screenshot',
						created_at: '2026-12-11T21:00:00Z',
						steps: [],
						assistant_md: 'Looks good.',
						streaming: false,
						edited_files: [],
						context_tokens: 100,
						output_tokens: 50,
						attachments: [
							{
								id: 'att-1',
								name: 'shot.png',
								kind: 'image',
								is_image: true,
								preview_url: 'data:image/png;base64,AAAA',
								url: '/api/v1/attachments/att-1'
							}
						]
					}
				]
			})
		);
		cacheA.flush();

		const cacheB = new WorkspaceThreadCache();
		const sums = cacheB.getMachineSummaries('frozen-box', { resting: true });
		expect(sums).toHaveLength(1);
		expect(sums[0].title).toBe('Cache invariants');

		const stored = cacheB.getDetail('frozen-box', 'thr-f1');
		expect(stored?.source).toBe('storage');
		expect(stored?.detail.turns[0].attachments?.[0].preview_url).toBeUndefined();
		expect(stored?.detail.turns[0].attachments?.[0].url).toBe('/api/v1/attachments/att-1');
	});

	it('reconciles deleted threads and prunes destroyed machines', () => {
		const cache = new WorkspaceThreadCache();
		cache.replaceMachineSummaries('box-a', [
			makeSummary({ id: 'thr-1', machine: 'box-a' }),
			makeSummary({ id: 'thr-2', machine: 'box-a' })
		]);
		cache.setDetail(makeDetail({ id: 'thr-1', machine: 'box-a' }));
		cache.setDetail(makeDetail({ id: 'thr-2', machine: 'box-a' }));

		// Reconcile box-a after thr-2 was deleted on guest.
		cache.replaceMachineSummaries('box-a', [makeSummary({ id: 'thr-1', machine: 'box-a' })]);
		expect(cache.getDetail('box-a', 'thr-1')?.source).toBe('memory');
		expect(cache.getDetail('box-a', 'thr-2')).toBeUndefined();

		// Prune destroyed machine box-a.
		cache.pruneMachines(new Set(['other-box']));
		expect(cache.getMachineSummaries('box-a')).toEqual([]);
		expect(cache.getDetail('box-a', 'thr-1')).toBeUndefined();
	});

	it('drops every saved thread at sign-out and waits for the IndexedDB delete', async () => {
		let idbCleared = false;
		const idbClear = vi.spyOn(workspaceThreadIndexDb, 'clear').mockImplementation(async () => {
			await Promise.resolve();
			idbCleared = true;
		});
		try {
			const cache = new WorkspaceThreadCache();
			cache.replaceMachineSummaries('frozen-box', [makeSummary({ id: 'thr-f1', machine: 'frozen-box' })]);
			cache.setDetail(makeDetail({ id: 'thr-f1', machine: 'frozen-box' }));
			cache.flush();

			await cache.clearForSignOut();
			expect(idbCleared).toBe(true);

			const next = new WorkspaceThreadCache();
			expect(next.getMachineSummaries('frozen-box', { resting: true })).toEqual([]);
			expect(next.getDetail('frozen-box', 'thr-f1')).toBeUndefined();
		} finally {
			idbClear.mockRestore();
		}
	});

	it('keeps a digest of each saved thread, and takes only newer ones from a machine', () => {
		const cache = new WorkspaceThreadCache();
		const turn = makeDetail().turns[0];
		cache.setDetail(
			makeDetail({
				turns: [
					{ ...turn, prompt: 'Fix the\n  login page', edited_files: ['login.ts'] },
					{ ...turn, id: 'turn-2', index: 1, prompt: 'Now the tests', edited_files: ['login.test.ts'] }
				]
			})
		);
		const mine = cache.getDigest('active-box', 'thr-1');
		expect(mine).toMatchObject({
			opening_prompt: 'Fix the login page',
			last_prompt: 'Now the tests',
			edited_files: ['login.test.ts', 'login.ts']
		});
		cache.saveDigests([{ ...mine!, opening_prompt: 'stale', updated_at: '2026-12-01T00:00:00Z' }]);
		expect(cache.getDigest('active-box', 'thr-1')?.opening_prompt).toBe('Fix the login page');

		// A copy clipped to its last turns does not lose how the thread began.
		cache.setDetail(
			makeDetail({
				updated_at: '2026-12-12T21:00:00Z',
				turns: [{ ...turn, id: 'turn-9', index: 8, prompt: 'And ship' }]
			})
		);
		expect(cache.getDigest('active-box', 'thr-1')).toMatchObject({
			opening_prompt: 'Fix the login page',
			last_prompt: 'And ship'
		});

		cache.flush();
		expect(new WorkspaceThreadCache().getDigest('active-box', 'thr-1')?.last_prompt).toBe('And ship');
		cache.removeThread('active-box', 'thr-1');
		expect(cache.getDigest('active-box', 'thr-1')).toBeUndefined();
	});

	it('forgets digests and the finder exclusions at sign-out', async () => {
		const cache = new WorkspaceThreadCache();
		cache.setDetail(makeDetail());
		setFinderMachineExcluded('active-box', true);
		cache.flush();
		expect(getFinderExcludedMachines()).toEqual(['active-box']);

		await cache.clearForSignOut();
		expect(getFinderExcludedMachines()).toEqual([]);
		expect(new WorkspaceThreadCache().getDigest('active-box', 'thr-1')).toBeUndefined();
		expect(localStorage.length).toBe(0);
	});

	it('includes a machine again when its exclusion is removed', () => {
		setFinderMachineExcluded('a', true);
		setFinderMachineExcluded('b', true);
		setFinderMachineExcluded('a', false);
		expect(getFinderExcludedMachines()).toEqual(['b']);
	});

	it('keeps 200 summaries for each machine', () => {
		const cache = new WorkspaceThreadCache();
		cache.replaceMachineSummaries(
			'box',
			Array.from({ length: 230 }, (_, i) => makeSummary({ id: `t${i}`, machine: 'box' }))
		);
		expect(cache.getMachineSummaries('box')).toHaveLength(200);
	});

	it('keeps the newest summaries when the browser has no room for all of them', () => {
		const real = Storage.prototype.setItem;
		const setItem = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
			this: Storage,
			key: string,
			value: string
		) {
			if (value.length > 60_000) throw new DOMException('full', 'QuotaExceededError');
			real.call(this, key, value);
		});
		try {
			const cache = new WorkspaceThreadCache();
			cache.replaceMachineSummaries(
				'box',
				Array.from({ length: 200 }, (_, i) => makeSummary({ id: `t${i}`, machine: 'box' }))
			);
			cache.flush();
			expect(new WorkspaceThreadCache().getMachineSummaries('box')).toHaveLength(50);
		} finally {
			setItem.mockRestore();
		}
	});

	it('compares thread details for silent revalidation equivalence', () => {
		const a = makeDetail();
		const b = makeDetail();
		const c = makeDetail({ updated_at: '2026-12-11T21:05:00Z' });
		expect(isThreadDetailEquivalent(a, b)).toBe(true);
		expect(isThreadDetailEquivalent(a, c)).toBe(false);
	});
});

describe('resolveWorkspaceMode non-local short-circuit', () => {
	it('skips /api/v1/health probe when PUBLIC_API_URL is set on a non-local origin', async () => {
		const fetchSpy = vi.fn<typeof fetch>();
		const mode = await resolveWorkspaceMode(undefined, fetchSpy, {
			publicApiUrl: 'https://api.repose.run/v1',
			localOrigin: false
		});
		expect(mode).toBe('hosted');
		expect(fetchSpy).not.toHaveBeenCalled();
	});
});

describe('WorkspaceStore paused/frozen caching, deep-link wake, and edge cases', () => {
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

	function setupFleetMocks(opts: {
		projects: Project[];
		liveThreadsBySlug: Record<string, ThreadSummary[]>;
		detailsByKey: Record<string, ThreadDetail>;
		wakeHandler?: (slug: string) => Promise<void>;
	}) {
		const projectMap = new Map(opts.projects.map((p) => [p.id, { ...p }]));
		const wakeCalls: string[] = [];
		const guestThreadListCalls: string[] = [];

		vi.spyOn(apiClient, 'listProjects').mockImplementation(async () =>
			Array.from(projectMap.values())
		);
		vi.spyOn(apiClient, 'listQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectConnectors').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectGrants').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listWebhooks').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggers').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggerRuns').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listSnapshots').mockResolvedValue([]);
		vi.spyOn(apiClient, 'getProject').mockImplementation(async (id) => {
			const p = projectMap.get(id);
			if (!p) throw new Error('missing project');
			return { ...p };
		});
		vi.spyOn(apiClient, 'wakeProject').mockImplementation(async (id) => {
			const p = projectMap.get(id);
			if (!p) throw new Error('missing project');
			wakeCalls.push(p.slug);
			if (opts.wakeHandler) {
				await opts.wakeHandler(p.slug);
			}
			p.resting = null;
			return { was_resting: true, wake_ms: 120 };
		});

		globalThis.fetch = vi.fn(async (input) => {
			const url = String(input);
			if (url.includes('/workspace/stream-ticket')) {
				return jsonResponse({ ok: true, events_path: '/v1/workspace/stream/events', pty_path: '/v1/workspace/stream/pty', expires_at: '2026-12-12T00:00:00Z' });
			}
			const listMatch = url.match(/\/workspace\/threads(?:\?.*machine=([^&]+))?/);
			if (listMatch) {
				const slug = decodeURIComponent(listMatch[1] ?? '');
				guestThreadListCalls.push(slug);
				return jsonResponse({ threads: opts.liveThreadsBySlug[slug] ?? [] });
			}
			const detailMatch = url.match(/\/workspace\/machines\/([^/]+)\/threads\/([^/?]+)/);
			if (detailMatch) {
				const slug = decodeURIComponent(detailMatch[1]);
				const tid = decodeURIComponent(detailMatch[2]);
				const detail = opts.detailsByKey[`${slug}::${tid}`];
				if (!detail) {
					return jsonResponse({ error: 'thread not found', code: 'not_found' }, 404);
				}
				return jsonResponse({ thread: detail });
			}
			if (url.endsWith('/agents')) return jsonResponse({ agents: [] });
			if (url.includes('/commands')) return jsonResponse({ commands: [] });
			if (url.includes('/git')) return jsonResponse({ worktrees: [], active_worktree: '', files: [], ahead: 0, behind: 0 });
			if (url.endsWith('/ports')) return jsonResponse({ ports: [] });
			if (url.endsWith('/terminals')) return jsonResponse({ windows: [] });
			if (url.endsWith('/preferences')) return jsonResponse({ notify_when_away: false });
			if (url.endsWith('/governance')) return jsonResponse({ machine: '', connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
			return jsonResponse({});
		}) as unknown as typeof fetch;

		return { wakeCalls, guestThreadListCalls, projectMap };
	}

	it('keeps paused and frozen threads browsable without waking them on /workspace open, then wakes smoothly on click', async () => {
		const activeP = makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'active-box', name: 'active-box' });
		const frozenP = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'frozen-box',
			name: 'frozen-box',
			resting: { since: '2026-12-11T19:00:00Z', tier: 'frozen' }
		});
		const frozenThread = makeSummary({ id: 'thr-frozen-1', machine: 'frozen-box', title: 'Overnight refactor' });
		const frozenDetail = makeDetail({ id: 'thr-frozen-1', machine: 'frozen-box', title: 'Overnight refactor' });
		const activeThread = makeSummary({ id: 'thr-active-1', machine: 'active-box', title: 'Live task' });
		const activeDetail = makeDetail({ id: 'thr-active-1', machine: 'active-box', title: 'Live task' });

		// Pre-seed client cache as if user worked on frozen-box yesterday.
		workspaceThreadCache.replaceMachineSummaries('frozen-box', [frozenThread]);
		workspaceThreadCache.setDetail(frozenDetail);

		const { wakeCalls, guestThreadListCalls } = setupFleetMocks({
			projects: [activeP, frozenP],
			liveThreadsBySlug: {
				'active-box': [activeThread],
				'frozen-box': [frozenThread]
			},
			detailsByKey: {
				'active-box::thr-active-1': activeDetail,
				'frozen-box::thr-frozen-1': frozenDetail
			}
		});

		const store = new WorkspaceStore();
		await store.init();

		// Hard rule: opening /workspace must NEVER wake frozen-box or query its guest daemon.
		expect(wakeCalls).toEqual([]);
		expect(guestThreadListCalls).toEqual(['active-box']);
		expect(store.threads.some((t) => t.machine === 'frozen-box' && t.id === 'thr-frozen-1')).toBe(true);
		expect(store.activeMachineSlug).toBe('active-box');
		expect(store.activeThreadId).toBe('thr-active-1');

		// Explicit click on cached frozen thread wakes ONLY frozen-box and lands directly in the thread.
		await store.selectThread('frozen-box', 'thr-frozen-1');
		expect(wakeCalls).toEqual(['frozen-box']);
		expect(store.activeMachineSlug).toBe('frozen-box');
		expect(store.activeThreadId).toBe('thr-frozen-1');
		expect(store.activeThread?.title).toBe('Overnight refactor');
		expect(store.wakingState).toBeNull();
		expect(store.wakeError).toBeNull();
		store.dispose();
	});

	it('lists a frozen machine`s threads, and the group that holds them, on a device that never saw them', async () => {
		const activeP = makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'active-box', name: 'active-box' });
		const frozenP = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'frozen-box',
			name: 'frozen-box',
			resting: { since: '2026-12-11T19:00:00Z', tier: 'frozen' }
		});
		const activeThread = makeSummary({ id: 'thr-active-1', machine: 'active-box', title: 'Live task' });
		const frozenLive = makeSummary({ id: 'thr-frozen-1', machine: 'frozen-box', title: 'Overnight refactor' });
		const { wakeCalls, guestThreadListCalls } = setupFleetMocks({
			projects: [activeP, frozenP],
			liveThreadsBySlug: { 'active-box': [activeThread], 'frozen-box': [frozenLive] },
			detailsByKey: {
				'active-box::thr-active-1': makeDetail({ id: 'thr-active-1', machine: 'active-box', title: 'Live task' }),
				'frozen-box::thr-frozen-1': makeDetail({ id: 'thr-frozen-1', machine: 'frozen-box', title: 'Overnight refactor' })
			}
		});
		// Another device saved both machines' lists; this one has an empty cache.
		const listIndex = vi.spyOn(apiClient, 'listWorkspaceThreadIndex').mockResolvedValue([
			{
				project_id: frozenP.id,
				slug: 'frozen-box',
				updated_at: '2026-12-11T18:59:00Z',
				threads: [
					{ id: 'thr-frozen-1', title: 'Overnight refactor', agent: 'claude', pinned: false, settled: false, updated_at: '2026-12-11T18:50:00Z' },
					{ id: 'thr-frozen-2', title: 'Second thread', agent: 'codex', pinned: true, settled: false, updated_at: '2026-12-11T18:40:00Z' }
				]
			},
			{
				project_id: activeP.id,
				slug: 'active-box',
				updated_at: '2026-12-11T18:59:00Z',
				threads: [{ id: 'thr-stale', title: 'Gone since', agent: 'claude', pinned: false, settled: false, updated_at: '2026-12-11T18:00:00Z' }]
			}
		]);
		vi.spyOn(apiClient, 'putWorkspaceThreads').mockImplementation(async (id, threads) => ({
			project_id: id,
			slug: id,
			updated_at: '2026-12-11T21:00:00Z',
			threads
		}));

		const store = new WorkspaceStore();
		await store.init();
		await vi.waitFor(() => {
			expect(store.threads.filter((t) => t.machine === 'frozen-box').map((t) => t.id).sort()).toEqual([
				'thr-frozen-1',
				'thr-frozen-2'
			]);
		});
		expect(listIndex).toHaveBeenCalledTimes(1);
		// The index never wakes a machine, and a machine that answers lists itself.
		expect(wakeCalls).toEqual([]);
		expect(guestThreadListCalls).toEqual(['active-box']);
		expect(store.threads.filter((t) => t.machine === 'active-box').map((t) => t.id)).toEqual(['thr-active-1']);
		const second = store.threads.find((t) => t.id === 'thr-frozen-2');
		expect(store.threads.find((t) => t.id === 'thr-frozen-1')?.branch).toBe('');
		expect(second?.agent).toBe('codex');
		expect(second?.pinned).toBe(true);
		expect(store.isThreadCachedResting(second!)).toBe(true);

		// A synced group whose members all sit on the frozen machine is not empty.
		const view = buildGroupsView(
			[
				{
					id: 'g1',
					name: 'Refactors',
					pinned: false,
					collapsed: false,
					threadKeys: ['frozen-box:thr-frozen-1', 'frozen-box:thr-frozen-2'],
					createdAt: '2026-12-10T00:00:00Z',
					updatedAt: '2026-12-10T00:00:00Z'
				}
			],
			store.threads.filter((t) => !t.settled && t.bucket !== 'settled'),
			'',
			{ nowMs: Date.now(), pendingApprovals: [], visitedAt: {}, workingSince: {} }
		);
		expect(view.sections[0].threads.map((t) => t.id).sort()).toEqual(['thr-frozen-1', 'thr-frozen-2']);

		// The seeded list survives a reload of this device while the machine still rests.
		expect(workspaceThreadCache.getMachineSummaries('frozen-box').map((t) => t.id).sort()).toEqual([
			'thr-frozen-1',
			'thr-frozen-2'
		]);

		// A click wakes the machine, and its own list replaces the index.
		await store.selectThread('frozen-box', 'thr-frozen-1');
		expect(wakeCalls).toEqual(['frozen-box']);
		expect(store.threads.filter((t) => t.machine === 'frozen-box').map((t) => t.id)).toEqual(['thr-frozen-1']);
		expect(store.threads.find((t) => t.id === 'thr-frozen-1')?.branch).toBe('main');
		store.dispose();
	});

	it('keeps this device`s newer list over an older index, and saves a live list to the account', async () => {
		const activeP = makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'active-box', name: 'active-box' });
		const frozenP = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'frozen-box',
			name: 'frozen-box',
			resting: { since: '2026-12-11T19:00:00Z', tier: 'frozen' }
		});
		const activeThread = makeSummary({ id: 'thr-active-1', machine: 'active-box', title: 'Live task' });
		// This device listed frozen-box itself, later than the account's index.
		workspaceThreadCache.replaceMachineSummaries('frozen-box', [
			makeSummary({ id: 'thr-mine', machine: 'frozen-box', title: 'Seen here last' })
		]);
		setupFleetMocks({
			projects: [activeP, frozenP],
			liveThreadsBySlug: { 'active-box': [activeThread] },
			detailsByKey: {
				'active-box::thr-active-1': makeDetail({ id: 'thr-active-1', machine: 'active-box', title: 'Live task' })
			}
		});
		const listIndex = vi.spyOn(apiClient, 'listWorkspaceThreadIndex').mockResolvedValue([
			{
				project_id: frozenP.id,
				slug: 'frozen-box',
				updated_at: '2026-12-01T00:00:00Z',
				threads: [{ id: 'thr-older', title: 'From an older save', agent: 'claude', pinned: false, settled: false, updated_at: '2026-12-01T00:00:00Z' }]
			}
		]);
		const putIndex = vi.spyOn(apiClient, 'putWorkspaceThreads').mockImplementation(async (id, threads) => ({
			project_id: id,
			slug: id,
			updated_at: '2026-12-11T21:00:00Z',
			threads
		}));

		const store = new WorkspaceStore();
		await store.init();
		await vi.waitFor(() => expect(listIndex).toHaveBeenCalledTimes(1));
		await Promise.resolve();
		expect(store.threads.filter((t) => t.machine === 'frozen-box').map((t) => t.id)).toEqual(['thr-mine']);

		// The machine that answered is saved; the one that rests is not.
		await store.flushWorkspaceState();
		expect(putIndex).toHaveBeenCalledTimes(1);
		expect(putIndex.mock.calls[0][0]).toBe('active-box');
		expect(putIndex.mock.calls[0][1]).toEqual([
			{ id: 'thr-active-1', title: 'Live task', agent: 'claude', pinned: false, settled: false, updated_at: '2026-12-11T21:00:00Z' }
		]);
		store.dispose();
	});

	it('auto-wakes a frozen machine when navigated directly via deep link and preserves threadId', async () => {
		const frozenP = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'frozen-box',
			name: 'frozen-box',
			resting: { since: '2026-12-11T19:00:00Z', tier: 'frozen' }
		});
		const frozenDetail = makeDetail({ id: 'thr-deep-9', machine: 'frozen-box', title: 'Deep linked thread' });

		const { wakeCalls } = setupFleetMocks({
			projects: [frozenP],
			liveThreadsBySlug: { 'frozen-box': [frozenDetail] },
			detailsByKey: { 'frozen-box::thr-deep-9': frozenDetail }
		});

		const store = new WorkspaceStore();
		await store.init({ machine: 'frozen-box', threadId: 'thr-deep-9' });

		expect(wakeCalls).toEqual(['frozen-box']);
		expect(store.activeMachineSlug).toBe('frozen-box');
		expect(store.activeThreadId).toBe('thr-deep-9');
		expect(store.draftNewThread).toBe(false);
		expect(store.activeThread?.title).toBe('Deep linked thread');
		store.dispose();
	});

	it('handles switched clicks mid-wake without hijacking focus and deduplicates wakes on same machine', async () => {
		const activeP = makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'active-box', name: 'active-box' });
		const frozenP = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'frozen-box',
			name: 'frozen-box',
			resting: { since: '2026-12-11T19:00:00Z', tier: 'frozen' }
		});
		const activeDetail = makeDetail({ id: 'thr-active-1', machine: 'active-box', title: 'Active' });
		const f1 = makeDetail({ id: 'thr-f1', machine: 'frozen-box', title: 'Frozen 1' });
		const f2 = makeDetail({ id: 'thr-f2', machine: 'frozen-box', title: 'Frozen 2' });
		workspaceThreadCache.replaceMachineSummaries('frozen-box', [f1, f2]);

		let releaseWake!: () => void;
		const wakeGate = new Promise<void>((r) => {
			releaseWake = r;
		});

		const { wakeCalls } = setupFleetMocks({
			projects: [activeP, frozenP],
			liveThreadsBySlug: { 'active-box': [activeDetail], 'frozen-box': [f1, f2] },
			detailsByKey: {
				'active-box::thr-active-1': activeDetail,
				'frozen-box::thr-f1': f1,
				'frozen-box::thr-f2': f2
			},
			wakeHandler: () => wakeGate
		});

		const store = new WorkspaceStore();
		await store.init();

		// Click f1, then immediately click f2 on same waking machine -> 1 wake call, lands on f2?
		// Then switch to active-box before wake completes -> must NOT hijack user back to frozen-box!
		const p1 = store.selectThread('frozen-box', 'thr-f1');
		const p2 = store.selectThread('frozen-box', 'thr-f2');
		expect(store.wakingState?.threadId).toBe('thr-f2');
		expect(wakeCalls).toEqual(['frozen-box']);

		await store.selectThread('active-box', 'thr-active-1');
		expect(store.activeMachineSlug).toBe('active-box');
		expect(store.wakingState).toBeNull();
		expect(store.isMachineWaking('frozen-box')).toBe(true);

		releaseWake();
		await Promise.all([p1, p2]);

		// User remains on active-box; frozen-box updated cleanly in the background.
		expect(store.activeMachineSlug).toBe('active-box');
		expect(store.activeThreadId).toBe('thr-active-1');
		expect(store.isMachineWaking('frozen-box')).toBe(false);
		store.dispose();
	});

	it('surfaces plan-memory-full refusal cleanly on thaw and reconciles stale 404 threads after wake', async () => {
		const frozenP = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'frozen-box',
			name: 'frozen-box',
			resting: { since: '2026-12-11T19:00:00Z', tier: 'frozen' }
		});
		const staleSum = makeSummary({ id: 'thr-deleted', machine: 'frozen-box', title: 'Stale thread' });
		const survivor = makeDetail({ id: 'thr-live', machine: 'frozen-box', title: 'Surviving thread' });
		workspaceThreadCache.replaceMachineSummaries('frozen-box', [staleSum]);

		let failMemory = true;
		setupFleetMocks({
			projects: [frozenP],
			liveThreadsBySlug: { 'frozen-box': [survivor] },
			detailsByKey: { 'frozen-box::thr-live': survivor },
			wakeHandler: async () => {
				if (failMemory) {
					throw new ApiError(
						{
							code: 'payment_required',
							message:
								'Plan memory is full (32 GB used by kanali and job). Stop a machine to wake frozen-box.',
							detail: { reason: 'plan_limit' }
						},
						402,
						null
					);
				}
			}
		});

		const store = new WorkspaceStore();
		await store.init({ machine: 'frozen-box', threadId: 'thr-deleted' });

		expect(store.wakeError?.isMemoryFull).toBe(true);
		expect(store.wakeError?.slug).toBe('frozen-box');
		expect(store.activeThreadId).toBe('thr-deleted');

		// User frees memory and retries -> wakes, sees thr-deleted is 404, prunes it, opens thr-live!
		failMemory = false;
		await store.retryWake();
		expect(store.wakeError).toBeNull();
		expect(store.activeThreadId).toBe('thr-live');
		expect(store.threads.some((t) => t.id === 'thr-deleted')).toBe(false);
		store.dispose();
	});
});
