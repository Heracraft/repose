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
import { resetWorkspaceHost } from './host';
import { workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { EventStreamHandlers, EventStreamHandle } from './api';
import type { Machine, ThreadDetail, ThreadSummary } from './types';

function makeMachine(slug: string, overrides: Partial<Machine> = {}): Machine {
	return {
		slug,
		name: slug,
		state: 'running',
		region: 'us-east',
		size: 'small',
		...overrides
	} as Machine;
}

function makeSummary(
	machine: string,
	id: string,
	overrides: Partial<ThreadSummary> = {}
): ThreadSummary {
	return {
		id,
		machine,
		title: `Thread ${id}`,
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/kanali',
		branch: 'main',
		status: 'idle',
		bucket: 'ready',
		access_mode: 'supervised',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		context_tokens: 0,
		output_tokens: 0,
		created_at: '2026-12-30T10:00:00Z',
		updated_at: '2026-12-30T10:05:00Z',
		turn_count: 1,
		...overrides
	};
}

function makeDetail(
	machine: string,
	id: string,
	overrides: Partial<ThreadDetail> = {}
): ThreadDetail {
	return {
		...makeSummary(machine, id, overrides),
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'hello',
				created_at: '2026-12-30T10:00:00Z',
				steps: [],
				assistant_md: 'done',
				streaming: false,
				edited_files: [],
				context_tokens: 0,
				output_tokens: 0
			}
		],
		queue: [],
		pending_approvals: [],
		...overrides
	};
}

describe('WorkspaceStore reactive thread state & sibling safeguards', () => {
	let store: WorkspaceStore | null = null;
	let sseHandlers: EventStreamHandlers | null = null;
	let sseMachine: string | undefined;

	beforeEach(() => {
		vi.useFakeTimers();
		vi.setSystemTime(new Date('2026-12-31T06:00:00Z'));
		store = null;
		sseHandlers = null;
		sseMachine = undefined;
		workspaceThreadCache.clear();
		resetWorkspaceHost();
		workspaceMode.clearProjects();
		workspaceMode.setModeForTest('hosted');
		vi.spyOn(api, 'connectEvents').mockImplementation(
			(handlers: EventStreamHandlers, opts?: { machine?: string }): EventStreamHandle => {
				sseHandlers = handlers;
				sseMachine = opts?.machine;
				queueMicrotask(() => handlers.onStatus?.('connected'));
				return { close: () => {} };
			}
		);
		vi.spyOn(api, 'getWorkspaceState').mockResolvedValue({ status: 'not_modified' } as never);
		vi.spyOn(api, 'getAgents').mockResolvedValue({ agents: [] });
		vi.spyOn(api, 'getGitDiff').mockResolvedValue({
			machine: 'm1',
			branch: 'main',
			files: [],
			total_additions: 0,
			total_deletions: 0
		} as unknown as Awaited<ReturnType<typeof api.getGitDiff>>);
		vi.spyOn(api, 'getPorts').mockResolvedValue({ ports: [] });
		vi.spyOn(api, 'getTerminals').mockResolvedValue({ windows: [] });
		vi.spyOn(api, 'getGovernance').mockResolvedValue({
			machine: 'm1',
			connectors: [],
			secrets: [],
			webhooks: [],
			triggers: [],
			trigger_runs: [],
			pending_approvals: [],
			snapshots: []
		} as unknown as Awaited<ReturnType<typeof api.getGovernance>>);
		vi.spyOn(api, 'listGoals').mockResolvedValue([]);
		vi.spyOn(api, 'getUsage').mockResolvedValue({ accounts: [], fetched_at: '' } as never);
		vi.spyOn(globalThis, 'fetch').mockResolvedValue(
			new Response(JSON.stringify({}), { status: 200, headers: { 'content-type': 'application/json' } })
		);
	});

	afterEach(() => {
		store?.dispose();
		store = null;
		vi.restoreAllMocks();
		vi.useRealTimers();
		resetWorkspaceHost();
		workspaceMode.clearProjects();
		workspaceMode.setModeForTest('local');
	});

	it('does not let a late thread.delta flip a finished or needs_you background thread back to working', async () => {
		const m1 = makeMachine('proj-alpha');
		const active = makeSummary('proj-alpha', 'thr-active', { status: 'idle' });
		const bg = makeSummary('proj-alpha', 'thr-bg', { status: 'working', bucket: 'active' });
		const waiting = makeSummary('proj-alpha', 'thr-wait', {
			status: 'needs_you',
			bucket: 'needs_you'
		});

		vi.spyOn(api, 'getFleet').mockResolvedValue({
			machines: [m1],
			pending_approvals: [],
			needs_you_count: 0,
			active_count: 0
		});
		vi.spyOn(api, 'listThreads').mockResolvedValue({
			threads: [active, bg, waiting],
			queried_machines: ['proj-alpha']
		});
		vi.spyOn(api, 'openThread').mockImplementation(async (machine, id) => ({
			thread: makeDetail(machine, id)
		}));

		store = new WorkspaceStore();
		await store.init({ machine: 'proj-alpha', threadId: 'thr-active' });
		await vi.advanceTimersByTimeAsync(10);
		expect(sseHandlers).not.toBeNull();

		// 1. Daemon sends thread.updated transitioning thr-bg from working -> idle on turn-7.
		sseHandlers!.onEvent({
			type: 'thread.updated',
			machine: 'internal-guest-slug',
			thread_id: 'thr-bg',
			payload: {
				...bg,
				machine: 'internal-guest-slug',
				status: 'idle',
				bucket: 'ready',
				patch: {
					turn: {
						id: 'turn-7',
						index: 0,
						prompt: 'run checks',
						created_at: '2026-12-31T05:59:00Z',
						steps: [],
						assistant_md: 'all green',
						streaming: false,
						edited_files: []
					},
					queue: [],
					pending_approvals: []
				}
			}
		});
		expect(store.threads.find((t) => t.id === 'thr-bg')?.status).toBe('idle');

		// 2. Late buffered thread.delta arrives for the same already-finished turn-7.
		sseHandlers!.onEvent({
			type: 'thread.delta',
			machine: 'internal-guest-slug',
			thread_id: 'thr-bg',
			turn_id: 'turn-7',
			delta: 'late flush'
		});
		await vi.advanceTimersByTimeAsync(50);

		// Must stay idle — never stuck back on working until clicked!
		expect(store.threads.find((t) => t.id === 'thr-bg')?.status).toBe('idle');

		// 3. A thread.delta for a needs_you background thread must not clobber needs_you to working.
		sseHandlers!.onEvent({
			type: 'thread.delta',
			machine: 'internal-guest-slug',
			thread_id: 'thr-wait',
			turn_id: 'turn-99',
			delta: 'substep'
		});
		await vi.advanceTimersByTimeAsync(50);
		expect(store.threads.find((t) => t.id === 'thr-wait')?.status).toBe('needs_you');
	});

	it('normalizes cloud machine slug on thread.deleted and approval.updated SSE events', async () => {
		const m1 = makeMachine('cloud-proj');
		const active = makeSummary('cloud-proj', 'thr-1');
		const victim = makeSummary('cloud-proj', 'thr-2');

		vi.spyOn(api, 'getFleet').mockResolvedValue({
			machines: [m1],
			pending_approvals: [],
			needs_you_count: 0,
			active_count: 0
		});
		vi.spyOn(api, 'listThreads').mockResolvedValue({
			threads: [active, victim],
			queried_machines: ['cloud-proj']
		});
		vi.spyOn(api, 'openThread').mockImplementation(async (machine, id) => ({
			thread: makeDetail(machine, id)
		}));

		store = new WorkspaceStore();
		await store.init({ machine: 'cloud-proj', threadId: 'thr-1' });
		await vi.advanceTimersByTimeAsync(10);
		expect(sseMachine).toBe('cloud-proj');

		// Guest daemon sends internal folder name instead of cloud slug on thread.deleted.
		sseHandlers!.onEvent({
			type: 'thread.deleted',
			machine: 'local-folder-name',
			thread_id: 'thr-2'
		});
		expect(store.threads.some((t) => t.id === 'thr-2')).toBe(false);

		// Guest daemon sends internal folder name on approval.updated.
		sseHandlers!.onEvent({
			type: 'approval.updated',
			machine: 'local-folder-name',
			thread_id: 'thr-1',
			payload: {
				id: 'ap-1',
				machine: 'local-folder-name',
				thread_id: 'thr-1',
				kind: 'tool_exec',
				status: 'pending',
				summary: 'Run tests'
			}
		});
		expect(
			store.allPendingApprovals.some((a) => a.id === 'ap-1' && a.machine === 'cloud-proj')
		).toBe(true);
	});

	it('reconciles non-active awake machines on fleet poll and refreshes switched-to machine threads', async () => {
		const m1 = makeMachine('machine-a');
		const m2 = makeMachine('machine-b');
		let m2Working = true;

		vi.spyOn(api, 'getFleet').mockResolvedValue({
			machines: [m1, m2],
			pending_approvals: [],
			needs_you_count: 0,
			active_count: 0
		});
		const listSpy = vi.spyOn(api, 'listThreads').mockImplementation(async (params) => {
			if (params?.machine === 'machine-b') {
				return {
					threads: [
						makeSummary('machine-b', 'thr-b1', {
							status: m2Working ? 'working' : 'idle',
							bucket: m2Working ? 'active' : 'ready'
						}),
						makeSummary('machine-b', 'thr-b2', {
							status: m2Working ? 'working' : 'idle',
							bucket: m2Working ? 'active' : 'ready'
						})
					],
					queried_machines: ['machine-b']
				};
			}
			if (params?.machine === 'machine-a') {
				return {
					threads: [makeSummary('machine-a', 'thr-a1', { status: 'idle' })],
					queried_machines: ['machine-a']
				};
			}
			return {
				threads: [
					makeSummary('machine-a', 'thr-a1', { status: 'idle' }),
					makeSummary('machine-b', 'thr-b1', {
						status: m2Working ? 'working' : 'idle',
						bucket: m2Working ? 'active' : 'ready'
					}),
					makeSummary('machine-b', 'thr-b2', {
						status: m2Working ? 'working' : 'idle',
						bucket: m2Working ? 'active' : 'ready'
					})
				],
				queried_machines: ['machine-a', 'machine-b']
			};
		});
		vi.spyOn(api, 'openThread').mockImplementation(async (machine, id) => ({
			thread: makeDetail(machine, id)
		}));

		store = new WorkspaceStore();
		await store.init({ machine: 'machine-a', threadId: 'thr-a1' });
		await vi.advanceTimersByTimeAsync(10);
		expect(store.threads.find((t) => t.id === 'thr-b1')?.status).toBe('working');

		// Machine B finishes its turn while user stays on Machine A (which owns SSE).
		m2Working = false;

		// Advance 2 active fleet poll ticks (8s): non-active machine with working thread reconciles without clicking!
		await vi.advanceTimersByTimeAsync(8_100);
		expect(listSpy).toHaveBeenCalledWith({ machine: 'machine-b' });
		expect(store.threads.find((t) => t.id === 'thr-b1')?.status).toBe('idle');
		expect(store.threads.find((t) => t.id === 'thr-b2')?.status).toBe('idle');
	});

	it('reconciles a working thread on the active machine if SSE goes silent for 25s', async () => {
		const m1 = makeMachine('machine-a');
		let stillWorking = true;

		vi.spyOn(api, 'getFleet').mockResolvedValue({
			machines: [m1],
			pending_approvals: [],
			needs_you_count: 0,
			active_count: 0
		});
		const listSpy = vi.spyOn(api, 'listThreads').mockImplementation(async (params) => {
			const status = stillWorking ? 'working' : 'idle';
			const bucket = stillWorking ? 'active' : 'ready';
			return {
				threads: [
					makeSummary('machine-a', 'thr-a1', { status: 'idle' }),
					makeSummary('machine-a', 'thr-a2', { status, bucket })
				],
				queried_machines: [params?.machine ?? 'machine-a']
			};
		});
		vi.spyOn(api, 'openThread').mockImplementation(async (machine, id) => ({
			thread: makeDetail(machine, id)
		}));

		store = new WorkspaceStore();
		await store.init({ machine: 'machine-a', threadId: 'thr-a1' });
		await vi.advanceTimersByTimeAsync(100);
		expect(store.threads.find((t) => t.id === 'thr-a2')?.status).toBe('working');

		// Upstream finishes but its SSE frame was lost/dropped silently.
		stillWorking = false;

		// After 28s of zero SSE thread events, the silence watchdog reconciles machine-a.
		await vi.advanceTimersByTimeAsync(28_000);
		expect(listSpy).toHaveBeenCalledWith({ machine: 'machine-a' });
		expect(store.threads.find((t) => t.id === 'thr-a2')?.status).toBe('idle');
	});

	it('does not poll completely idle non-active awake machines in the background (I-3045)', async () => {
		const m1 = makeMachine('machine-a', { active_threads: 0, pending_approvals: 0 });
		let m2FleetActive = 0;

		vi.spyOn(api, 'getFleet').mockImplementation(async () => ({
			machines: [
				m1,
				makeMachine('machine-b', { active_threads: m2FleetActive, pending_approvals: 0 })
			],
			pending_approvals: [],
			needs_you_count: 0,
			active_count: m2FleetActive
		}));
		const listSpy = vi.spyOn(api, 'listThreads').mockImplementation(async (params) => {
			if (params?.machine === 'machine-b') {
				return {
					threads: [
						makeSummary('machine-b', 'thr-b1', {
							status: m2FleetActive > 0 ? 'working' : 'idle',
							bucket: m2FleetActive > 0 ? 'active' : 'ready'
						})
					],
					queried_machines: ['machine-b']
				};
			}
			return {
				threads: [
					makeSummary('machine-a', 'thr-a1', { status: 'idle' }),
					makeSummary('machine-b', 'thr-b1', { status: 'idle' })
				],
				queried_machines: ['machine-a', 'machine-b']
			};
		});
		vi.spyOn(api, 'openThread').mockImplementation(async (machine, id) => ({
			thread: makeDetail(machine, id)
		}));

		store = new WorkspaceStore();
		await store.init({ machine: 'machine-a', threadId: 'thr-a1' });
		await vi.advanceTimersByTimeAsync(100);
		listSpy.mockClear();

		// Advance 5 minutes in steady state: completely idle machine-b must never be polled.
		await vi.advanceTimersByTimeAsync(5 * 60_000);
		expect(listSpy).not.toHaveBeenCalledWith({ machine: 'machine-b' });

		// Once control-plane fleet signals report a working agent on machine-b,
		// the next steady fleet poll reconciles machine-b automatically.
		m2FleetActive = 1;
		await vi.advanceTimersByTimeAsync(20_100);
		expect(listSpy).toHaveBeenCalledWith({ machine: 'machine-b' });
		expect(store.threads.find((t) => t.id === 'thr-b1')?.status).toBe('working');
	});
});
