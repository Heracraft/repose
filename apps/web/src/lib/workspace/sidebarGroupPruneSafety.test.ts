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
import * as api from './api';
import { workspaceMode } from './mode.svelte';
import {
	createGroup,
	loadSidebarOrgState,
	pruneGoneThreadKeys,
	resolvePrunableMachines,
	saveSidebarOrgState
} from './sidebarOrg';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { ThreadDetail, ThreadSummary } from './types';
import {
	normalizeSyncedWorkspaceState,
	syncedStatesEqual,
	type SyncedWorkspaceState
} from './workspaceStateSync';

function makeProject(overrides: Partial<Project> & { id: string; slug: string }): Project {
	return {
		name: overrides.name ?? overrides.slug,
		remote_url: `https://github.com/acme/${overrides.slug}`,
		class: 'small',
		state: 'running',
		agent_default: 'claude',
		hold_base_updates: false,
		base_version: '2026.12.16.1',
		config_revision_id: 'rev-1',
		volume_bytes: 10 * 1024 ** 3,
		disk_used_bytes: 1 * 1024 ** 3,
		mem_used_bytes: 512 * 1024 * 1024,
		created_at: '2026-12-10T00:00:00Z',
		cost_today_cents: 0,
		cost_month_cents: 0,
		keep_awake: false,
		...overrides
	};
}

function makeThread(machine: string, id: string, title = id): ThreadDetail {
	return {
		id,
		machine,
		title,
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: `/home/dev/${machine}`,
		branch: 'main',
		access_mode: 'supervised',
		status: 'idle',
		bucket: 'ready',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		created_at: '2026-12-16T01:00:00Z',
		updated_at: '2026-12-16T02:00:00Z',
		turn_count: 1,
		context_tokens: 1000,
		output_tokens: 200,
		turns: [],
		queue: [],
		pending_approvals: []
	};
}

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

/**
 * Mirrors LeftRail.svelte's pruning $effect so tests assert the exact store +
 * sidebarOrg + workspace-state sync behavior end to end.
 */
function runLeftRailPruneEffect(store: WorkspaceStore): boolean {
	if (!store.initialized) return false;
	const loadedMachines = resolvePrunableMachines(store.queriedMachines, store.machines);
	if (loadedMachines.size === 0) return false;
	const current = loadSidebarOrgState();
	const pruned = pruneGoneThreadKeys(current, store.goneThreadKeys, loadedMachines);
	if (pruned !== current) {
		const syncedChanged =
			pruned.groups !== current.groups ||
			pruned.visitedAt !== current.visitedAt ||
			pruned.completedUnseenAt !== current.completedUnseenAt;
		store.commitSidebarOrg(pruned, syncedChanged ? 'passive' : 'local_only');
		return true;
	}
	return false;
}

describe('sidebar custom group pruning safety across machine lifecycle & /threads failures', () => {
	let projects: Project[];
	let liveThreadsBySlug: Record<string, ThreadSummary[]>;
	let failingThreadSlugs: Set<string>;
	let malformedThreadSlugs: Set<string>;
	let putStateCalls: SyncedWorkspaceState[];
	let serverRevision: number;
	let serverState: SyncedWorkspaceState | null;

	function installMocks(): void {
		vi.spyOn(apiClient, 'listProjects').mockImplementation(async () =>
			projects.map((p) => structuredClone(p))
		);
		vi.spyOn(apiClient, 'getProject').mockImplementation(async (id) => {
			const found = projects.find((p) => p.id === id);
			if (!found) throw new Error(`project ${id} not found`);
			return structuredClone(found);
		});
		vi.spyOn(apiClient, 'listQuestions').mockImplementation(async () => []);
		vi.spyOn(apiClient, 'stopProject').mockImplementation(async (id) => {
			projects = projects.map((p) =>
				p.id === id ? { ...p, state: 'stopped', resting: undefined } : p
			);
			return { op_id: '' };
		});
		vi.spyOn(apiClient, 'startProject').mockImplementation(async (id) => {
			projects = projects.map((p) =>
				p.id === id ? { ...p, state: 'running', resting: undefined } : p
			);
			return { op_id: '' };
		});
		vi.spyOn(apiClient, 'wakeProject').mockImplementation(async (id) => {
			projects = projects.map((p) =>
				p.id === id ? { ...p, state: 'running', resting: undefined } : p
			);
			return { was_resting: true, wake_ms: 100 };
		});
		vi.spyOn(apiClient, 'listProjectConnectors').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectGrants').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listProjectQuestions').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listWebhooks').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggers').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listTriggerRuns').mockResolvedValue([]);
		vi.spyOn(apiClient, 'listSnapshots').mockResolvedValue([]);

		vi.spyOn(api, 'connectEvents').mockImplementation(() => ({ close: () => {} }));
		vi.spyOn(api, 'getWorkspaceState').mockImplementation(async (opts) => {
			const etag = `"ws-rev-${serverRevision}"`;
			if (opts?.ifNoneMatch && opts.ifNoneMatch === etag) {
				return { status: 'not_modified', etag };
			}
			return {
				status: 'ok',
				etag,
				envelope: {
					user_id: 'user-1',
					revision: serverRevision,
					updated_at: '2026-12-16T02:00:00Z',
					state: serverState ? structuredClone(serverState) : null
				}
			};
		});
		vi.spyOn(api, 'putWorkspaceState').mockImplementation(async (baseRev, raw) => {
			const normalized = normalizeSyncedWorkspaceState(raw);
			putStateCalls.push(structuredClone(normalized));
			if (serverState && syncedStatesEqual(serverState, normalized)) {
				return {
					status: 'ok',
					etag: `"ws-rev-${serverRevision}"`,
					envelope: {
						user_id: 'user-1',
						revision: serverRevision,
						updated_at: '2026-12-16T02:00:00Z',
						state: structuredClone(serverState)
					}
				};
			}
			serverRevision = baseRev + 1;
			serverState = normalized;
			return {
				status: 'ok',
				etag: `"ws-rev-${serverRevision}"`,
				envelope: {
					user_id: 'user-1',
					revision: serverRevision,
					updated_at: '2026-12-16T02:00:00Z',
					state: structuredClone(serverState)
				}
			};
		});

		vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
			const projMatch = url.match(/\/projects\/([^/]+)\/workspace\/(.+)$/);
			if (projMatch) {
				const projId = projMatch[1];
				const rest = projMatch[2];
				const proj = projects.find((p) => p.id === projId);
				const slug = proj?.slug ?? '';
				if (rest.startsWith('threads')) {
					if (failingThreadSlugs.has(slug)) {
						return jsonResponse({ error: 'gateway timeout' }, 504);
					}
					if (malformedThreadSlugs.has(slug)) {
						return jsonResponse({});
					}
					return jsonResponse({ threads: liveThreadsBySlug[slug] ?? [] });
				}
				const detailMatch = rest.match(/^machines\/[^/]+\/threads\/([^/?]+)(?:\?.*)?$/);
				if (detailMatch) {
					const tid = decodeURIComponent(detailMatch[1]);
					const found = (liveThreadsBySlug[slug] ?? []).find((t) => t.id === tid);
					if (found) return jsonResponse({ thread: makeThread(slug, found.id, found.title) });
					return jsonResponse({ error: 'not found' }, 404);
				}
				if (rest.includes('/agents')) return jsonResponse({ agents: [] });
				if (rest.includes('/preferences')) {
					return jsonResponse({ notify_when_away: false });
				}
				if (rest.includes('/ports')) return jsonResponse({ ports: [] });
				if (rest.includes('/git/branches')) return jsonResponse({ branches: [], worktrees: [] });
				if (rest.includes('/git')) {
					return jsonResponse({ branch: 'main', files: [], worktrees: [] });
				}
				if (rest.includes('/terminals')) return jsonResponse({ windows: [] });
				if (rest.includes('/commands')) return jsonResponse({ commands: [] });
			}
			return jsonResponse({});
		});
	}

	beforeEach(() => {
		vi.useFakeTimers();
		vi.restoreAllMocks();
		localStorage.clear();
		workspaceThreadCache.clear();
		workspaceMode.clearProjects();
		workspaceMode.setModeForTest('hosted');
		projects = [
			makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'kanali' }),
			makeProject({ id: '01900000-0000-7000-8000-000000000002', slug: 'other' })
		];
		liveThreadsBySlug = {
			kanali: [makeThread('kanali', 't1'), makeThread('kanali', 't2')],
			other: [makeThread('other', 't3')]
		};
		failingThreadSlugs = new Set();
		malformedThreadSlugs = new Set();
		putStateCalls = [];
		serverRevision = 0;
		serverState = null;
	});

	afterEach(() => {
		vi.useRealTimers();
		vi.restoreAllMocks();
		localStorage.clear();
		workspaceThreadCache.clear();
		workspaceMode.clearProjects();
	});

	it('drops stopped machine from queriedMachines and preserves custom group keys with zero passive sync wipe', async () => {
		const created = createGroup(loadSidebarOrgState(), 'Core Work', [
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		saveSidebarOrgState(created.state);
		installMocks();

		const store = new WorkspaceStore();
		await store.init();
		expect(store.queriedMachines).toEqual(['kanali', 'other']);
		expect(runLeftRailPruneEffect(store)).toBe(false);

		// Reset sync spy count after initial seed.
		putStateCalls = [];

		// Stop kanali via runLifecycle, then refresh fleet and threads.
		await store.runLifecycle('kanali', 'stop');
		expect(store.queriedMachines).not.toContain('kanali');

		await store.refreshFleet();
		await store.refreshThreads();

		// Stopped machine threads are omitted from store.threads, AND kanali is absent from queriedMachines.
		expect(store.threads.some((t) => t.machine === 'kanali')).toBe(false);
		expect(store.queriedMachines).toEqual(['other']);

		// LeftRail prune effect MUST keep kanali:t1 and kanali:t2 and trigger ZERO sync writes.
		expect(runLeftRailPruneEffect(store)).toBe(false);
		await vi.advanceTimersByTimeAsync(5000);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual([
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		expect(putStateCalls).toEqual([]);

		store.dispose();
	});

	it('calls no open thread gone, or the rail would record and prune its visit without end', async () => {
		installMocks();
		const store = new WorkspaceStore();
		await store.init({ machine: 'kanali', threadId: 't1' });
		saveSidebarOrgState({ ...loadSidebarOrgState(), visitedAt: { 'kanali:t1': 1, 'kanali:t2': 1 } });

		// Another device deletes both; t1 is still on this screen.
		liveThreadsBySlug.kanali = [makeThread('kanali', 't4')];
		await store.refreshThreads();
		expect(store.activeThreadId).toBe('t1');
		expect([...store.goneThreadKeys]).toEqual(['kanali:t2']);

		await store.selectThread('kanali', 't4');
		expect(store.goneThreadKeys.has('kanali:t1')).toBe(true);
		store.dispose();
	});

	it('drops frozen/paused machine from queriedMachines on fleet update or lifecycle and preserves group keys even on cache miss', async () => {
		const created = createGroup(loadSidebarOrgState(), 'Active Projects', [
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		saveSidebarOrgState(created.state);
		installMocks();

		const store = new WorkspaceStore();
		await store.init();
		expect(store.queriedMachines).toEqual(['kanali', 'other']);
		putStateCalls = [];

		// Machine transitions to frozen in fleet (e.g. idle freeze on host), and client cache is evicted.
		projects = projects.map((p) =>
			p.slug === 'kanali'
				? { ...p, state: 'running', resting: { since: '2026-12-16T03:00:00Z', tier: 'frozen' } }
				: p
		);
		workspaceThreadCache.clear();

		await store.refreshFleet();
		expect(store.queriedMachines).toEqual(['other']);

		await store.refreshThreads();
		expect(store.threads.some((t) => t.machine === 'kanali')).toBe(false);
		expect(store.queriedMachines).toEqual(['other']);

		expect(runLeftRailPruneEffect(store)).toBe(false);
		await vi.advanceTimersByTimeAsync(5000);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual([
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		expect(putStateCalls).toEqual([]);

		// Same guarantee for paused tier.
		projects = projects.map((p) =>
			p.slug === 'kanali'
				? { ...p, state: 'running', resting: { since: '2026-12-16T03:05:00Z', tier: 'paused' } }
				: p
		);
		await store.refreshFleet();
		await store.refreshThreads();
		expect(store.queriedMachines).toEqual(['other']);
		expect(runLeftRailPruneEffect(store)).toBe(false);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual([
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		expect(putStateCalls).toEqual([]);

		// Direct runLifecycle('other', 'freeze') immediately drops 'other' too.
		await store.runLifecycle('other', 'freeze');
		expect(store.queriedMachines).toEqual([]);

		store.dispose();
	});

	it('excludes a machine whose /threads fails, times out, or returns a malformed payload and preserves its group keys', async () => {
		const created = createGroup(loadSidebarOrgState(), 'Multi-box', [
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		saveSidebarOrgState(created.state);
		installMocks();

		const store = new WorkspaceStore();
		await store.init();
		expect(store.queriedMachines).toEqual(['kanali', 'other']);
		putStateCalls = [];

		// kanali's /threads starts returning 504 timeout and local thread cache is empty.
		failingThreadSlugs.add('kanali');
		workspaceThreadCache.clear();
		await store.refreshThreads();

		// queriedMachines is REPLACED (not append-only), so kanali is dropped.
		expect(store.queriedMachines).toEqual(['other']);
		expect(store.threads.some((t) => t.machine === 'kanali')).toBe(false);

		expect(runLeftRailPruneEffect(store)).toBe(false);
		await vi.advanceTimersByTimeAsync(5000);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual([
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		expect(putStateCalls).toEqual([]);

		// Malformed 200 {} payload without a threads array also excludes the machine.
		failingThreadSlugs.clear();
		malformedThreadSlugs.add('kanali');
		await store.refreshThreads();
		expect(store.queriedMachines).toEqual(['other']);
		expect(runLeftRailPruneEffect(store)).toBe(false);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual([
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		expect(putStateCalls).toEqual([]);

		// Machine removed from fleet is immediately dropped from queriedMachines.
		malformedThreadSlugs.clear();
		projects = projects.filter((p) => p.slug !== 'other');
		await store.refreshFleet();
		expect(store.queriedMachines).toEqual([]);
		expect(runLeftRailPruneEffect(store)).toBe(false);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual([
			'kanali:t1',
			'kanali:t2',
			'other:t3'
		]);
		expect(putStateCalls).toEqual([]);

		store.dispose();
	});

	it('still prunes genuinely deleted threads on an awake machine whose /threads succeeded while preserving stopped-machine keys', async () => {
		projects = [
			makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'kanali', state: 'running' }),
			makeProject({ id: '01900000-0000-7000-8000-000000000002', slug: 'stopped-box', state: 'stopped' })
		];
		liveThreadsBySlug = {
			kanali: [makeThread('kanali', 't1'), makeThread('kanali', 't2')]
		};

		const created = createGroup(loadSidebarOrgState(), 'Mixed', [
			'kanali:t1',
			'kanali:t2',
			'stopped-box:s1'
		]);
		saveSidebarOrgState(created.state);
		installMocks();

		const store = new WorkspaceStore();
		await store.init();
		expect(store.queriedMachines).toEqual(['kanali']);
		expect(runLeftRailPruneEffect(store)).toBe(false);

		// Thread t2 is genuinely deleted on awake machine kanali.
		liveThreadsBySlug.kanali = [makeThread('kanali', 't1')];
		await store.refreshThreads();
		expect(store.queriedMachines).toEqual(['kanali']);

		expect(runLeftRailPruneEffect(store)).toBe(true);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual(['kanali:t1', 'stopped-box:s1']);

		store.dispose();
	});

	it('drops machine on restartMachine and clears queriedMachines if refreshThreads throws', async () => {
		const created = createGroup(loadSidebarOrgState(), 'Restart Safe', [
			'kanali:t1',
			'other:t3'
		]);
		saveSidebarOrgState(created.state);
		installMocks();

		let releaseStop!: () => void;
		const stopGate = new Promise<void>((r) => {
			releaseStop = r;
		});
		vi.spyOn(apiClient, 'stopProject').mockImplementation(async (id) => {
			await stopGate;
			projects = projects.map((p) =>
				p.id === id ? { ...p, state: 'stopped', resting: undefined } : p
			);
			return { op_id: '' };
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(store.queriedMachines).toEqual(['kanali', 'other']);
		putStateCalls = [];

		// Starting restart immediately drops kanali before stop completes.
		const restartPromise = store.restartMachine('kanali');
		expect(store.queriedMachines).toEqual(['other']);
		expect(runLeftRailPruneEffect(store)).toBe(false);
		releaseStop();
		await restartPromise;
		expect(store.queriedMachines).toEqual(['kanali', 'other']);

		// Complete listThreads failure clears queriedMachines so no stale entry can prune.
		vi.spyOn(api, 'listThreads').mockRejectedValueOnce(new Error('network offline'));
		await store.refreshThreads();
		expect(store.queriedMachines).toEqual([]);
		expect(runLeftRailPruneEffect(store)).toBe(false);
		await vi.advanceTimersByTimeAsync(5000);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual(['kanali:t1', 'other:t3']);
		expect(putStateCalls).toEqual([]);

		store.dispose();
	});

	it('keeps a thread created in a group while an older /threads request is in flight', async () => {
		saveSidebarOrgState(createGroup(loadSidebarOrgState(), 'Core', ['kanali:t1']).state);
		installMocks();
		const store = new WorkspaceStore();
		await store.init();

		const before = structuredClone([...liveThreadsBySlug.kanali, ...liveThreadsBySlug.other]);
		let answer!: (v: Awaited<ReturnType<typeof api.listThreads>>) => void;
		vi.spyOn(api, 'listThreads').mockImplementationOnce(
			() => new Promise((resolve) => (answer = resolve))
		);
		const refresh = store.refreshThreads();

		const created = makeThread('kanali', 'new1');
		vi.spyOn(api, 'createThread').mockResolvedValueOnce({ thread: created });
		store.startDraftThread('kanali', { groupId: loadSidebarOrgState().groups[0].id });
		await store.createThread({ machine: 'kanali', prompt: 'hi' });
		liveThreadsBySlug.kanali = [...liveThreadsBySlug.kanali, created];

		answer({ threads: before, queried_machines: ['kanali', 'other'] });
		await refresh;
		runLeftRailPruneEffect(store);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual(['kanali:t1', 'kanali:new1']);

		await store.refreshThreads();
		runLeftRailPruneEffect(store);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual(['kanali:t1', 'kanali:new1']);
		store.dispose();
	});

	it('keeps a thread another window grouped when this window has not listed it yet', async () => {
		saveSidebarOrgState(createGroup(loadSidebarOrgState(), 'Core', ['kanali:t1']).state);
		installMocks();
		const store = new WorkspaceStore();
		await store.init();

		const org = loadSidebarOrgState();
		saveSidebarOrgState({
			...org,
			groups: [{ ...org.groups[0], threadKeys: ['kanali:t1', 'other:n9'] }]
		});
		// Any thread change in this window runs the rail's prune, a new title included.
		vi.spyOn(api, 'regenerateThreadTitle').mockResolvedValueOnce({
			thread: makeThread('kanali', 't1', 'New title')
		});
		await store.regenerateThreadTitle('kanali', 't1');
		expect(runLeftRailPruneEffect(store)).toBe(false);
		expect(loadSidebarOrgState().groups[0].threadKeys).toEqual(['kanali:t1', 'other:n9']);
		store.dispose();
	});
});
