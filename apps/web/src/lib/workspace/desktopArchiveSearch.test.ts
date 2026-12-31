import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({ env: {} }));

import {
	desktopFetchThreadDigests,
	desktopFindThreadsByDescription,
	desktopGetArchivedThread,
	desktopGetArchiveIndex,
	desktopLogout,
	desktopSearchAllThreads
} from './desktopBridge';
import { registerWorkspaceHost, resetWorkspaceHost, webHost } from './host';
import { searchAllThreads } from './crossThreadSearch';
import { workspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { Machine, ThreadDetail, ThreadSearchResponse, ThreadSummary } from './types';

function makeMachine(overrides: Partial<Machine>): Machine {
	return {
		slug: 'box',
		name: 'box',
		state: 'running',
		size: 'small',
		is_local: false,
		memory_mb: 4096,
		memory_used_mb: 512,
		disk_gb: 20,
		disk_used_gb: 4,
		keep_awake: false,
		default_repo: '',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 0,
		...overrides
	};
}

function makeSummary(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'thr-1',
		machine: 'stopped-uncached',
		title: 'Rotate Stripe webhook secret',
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
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-27T12:00:00Z',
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
				prompt: 'Check webhook secret',
				created_at: '2026-12-27T12:00:00Z',
				steps: [],
				assistant_md: 'Done.',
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

describe('Desktop archive search & bridge hooks (I-2766)', () => {
	const origDesktop = (window as unknown as { __REPOSE_DESKTOP__?: unknown }).__REPOSE_DESKTOP__;

	beforeEach(() => {
		localStorage.clear();
		workspaceThreadCache.clear();
		resetWorkspaceHost();
	});

	afterEach(() => {
		(window as unknown as { __REPOSE_DESKTOP__?: unknown }).__REPOSE_DESKTOP__ = origDesktop;
		resetWorkspaceHost();
		workspaceThreadCache.clear();
		vi.restoreAllMocks();
	});

	it('calls the digests and find routes, and gives null when the daemon has neither', async () => {
		let status = 200;
		const request = vi.fn(async (path: string, init?: { method?: string; body?: string }) => ({
			status,
			headers: {},
			bodyText: path.includes('/digests')
				? '{"digests":[]}'
				: JSON.stringify({ query: init?.body, hits: [] })
		}));
		(window as unknown as { __REPOSE_DESKTOP__: unknown }).__REPOSE_DESKTOP__ = { request };
		const req = { query: 'webhook secret', candidates: [], limit: 3 };

		expect(await desktopFetchThreadDigests()).toEqual({ digests: [] });
		await desktopFetchThreadDigests('stop box');
		await desktopFindThreadsByDescription(req, { machine: 'live-box' });
		await desktopSearchAllThreads({ q: 'nebula', snippets: false });
		expect(request.mock.calls.map((c) => c[0])).toEqual([
			'/desktop/v1/search/digests',
			'/desktop/v1/search/digests?machine=stop%20box',
			'/desktop/v1/search/find?machine=live-box',
			'/desktop/v1/search/threads?q=nebula&snippets=0'
		]);
		expect(request.mock.calls[2][1]).toMatchObject({ method: 'POST', body: JSON.stringify(req) });

		status = 404;
		expect(await desktopFetchThreadDigests()).toBeNull();
		expect(await desktopFindThreadsByDescription(req)).toBeNull();
		status = 500;
		await expect(desktopFindThreadsByDescription(req)).rejects.toMatchObject({ status: 500 });
	});

	it('calls /desktop/v1/search/threads, /archive/.../threads/:id, and /archive/.../index over desktop bridge', async () => {
		const reqMock = vi.fn(async (path: string) => {
			if (path.startsWith('/desktop/v1/search/threads')) {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						query: 'nebula',
						total_threads: 1,
						total_matches: 1,
						resting_searched: 1,
						resting_uncached: 0,
						resting_total: 1,
						results: [
							{
								thread: makeSummary({ machine: 'stop-box', id: 'thr-s1', title: 'Nebula audit' }),
								match_count: 1,
								cached: true,
								machine_state: 'stopped',
								matches: [
									{
										turn_id: 'turn-1',
										turn_idx: 0,
										source: 'reply',
										snippet: 'Verified nebula handshake',
										match_start: 9,
										match_end: 15
									}
								]
							}
						]
					})
				};
			}
			if (path === '/desktop/v1/archive/machines/stop-box/threads/thr-s1') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						thread: makeDetail({ machine: 'stop-box', id: 'thr-s1', title: 'Nebula audit' }),
						cached: true
					})
				};
			}
			if (path === '/desktop/v1/archive/machines/stop-box/index') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({ threads: { 'thr-s1': 1735300800000 } })
				};
			}
			if (path === '/desktop/v1/auth/logout') {
				return { status: 200, headers: {}, bodyText: '{"ok":true}' };
			}
			if (path === '/desktop/v1/health') {
				return { status: 200, headers: {}, bodyText: '{"ok":true,"mode":"cloud","authenticated":false}' };
			}
			return { status: 404, headers: {}, bodyText: '{}' };
		});
		(window as unknown as { __REPOSE_DESKTOP__: unknown }).__REPOSE_DESKTOP__ = {
			request: reqMock
		};

		const sRes = await desktopSearchAllThreads({ q: 'nebula', scope: 'replies', caseSensitive: true, limit: 15 });
		expect(sRes?.results).toHaveLength(1);
		expect(sRes?.results[0].machine_state).toBe('stopped');
		expect(reqMock).toHaveBeenCalledWith(
			'/desktop/v1/search/threads?q=nebula&scope=replies&case=1&limit=15',
			expect.objectContaining({ method: 'GET' })
		);

		const archived = await desktopGetArchivedThread('stop-box', 'thr-s1');
		expect(archived?.thread.title).toBe('Nebula audit');

		const idx = await desktopGetArchiveIndex('stop-box');
		expect(idx).toEqual({ 'thr-s1': 1735300800000 });

		// desktopLogout clears local renderer thread cache too.
		workspaceThreadCache.replaceMachineSummaries('stop-box', [makeSummary({ machine: 'stop-box' })]);
		expect(workspaceThreadCache.getMachineSummaries('stop-box')).toHaveLength(1);
		await desktopLogout();
		expect(workspaceThreadCache.getMachineSummaries('stop-box')).toHaveLength(0);
	});

	it('delegates searchAllThreads to Desktop host and merges synced titles only for uncached stopped machines', async () => {
		const hostSearchMock = vi.fn(async (): Promise<ThreadSearchResponse> => ({
			query: 'stripe',
			total_threads: 1,
			total_matches: 1,
			resting_searched: 1,
			resting_uncached: 1,
			resting_total: 2,
			uncached_resting_machines: ['stopped-uncached'],
			results: [
				{
					thread: makeSummary({ machine: 'stopped-archived', id: 'thr-arch', title: 'Archived body hit' }),
					match_count: 1,
					cached: true,
					machine_state: 'stopped',
					matches: [
						{
							turn_id: 'turn-1',
							turn_idx: 0,
							source: 'reply',
							snippet: 'Handled stripe retry cleanly',
							match_start: 8,
							match_end: 14
						}
					]
				}
			]
		}));

		vi.spyOn(workspaceStore, 'machines', 'get').mockReturnValue([
			makeMachine({ slug: 'stopped-archived', state: 'stopped' }),
			makeMachine({ slug: 'stopped-uncached', state: 'stopped' })
		]);

		workspaceThreadCache.seedMachineSummaries(
			'stopped-uncached',
			[makeSummary({ machine: 'stopped-uncached', id: 'thr-title', title: 'Rotate Stripe webhook secret' })],
			Date.now()
		);

		registerWorkspaceHost({
			...webHost,
			kind: 'desktop',
			transport: {
				api: {
					searchAllThreads: hostSearchMock
				}
			}
		});

		const merged = await searchAllThreads({ q: 'stripe', scope: 'all', limit: 25 });
		expect(hostSearchMock).toHaveBeenCalledTimes(1);
		expect(merged.results).toHaveLength(2);
		expect(merged.results.some((r) => r.thread.id === 'thr-arch' && r.machine_state === 'stopped')).toBe(true);
		expect(merged.results.some((r) => r.thread.id === 'thr-title' && r.title_match === true)).toBe(true);
		expect(merged.resting_searched).toBe(2);
		expect(merged.resting_titles_only).toBe(1);
		expect(merged.resting_uncached).toBe(0);
	});
});
