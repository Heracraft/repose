import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({ env: {} }));

import { findThreadsByDescription, refreshThreadDigests, searchThreads } from './api';
import { registerWorkspaceHost, resetWorkspaceHost, webHost } from './host';
import { setFinderMachineExcluded, workspaceThreadCache } from './threadCache';
import type { FindThreadsRequest, Machine, ThreadSummary } from './types';

function makeMachine(slug: string, overrides: Partial<Machine> = {}): Machine {
	return {
		slug,
		name: slug,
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

function makeThread(machine: string, id: string, overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id,
		machine,
		title: `Thread ${id}`,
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

const FROZEN: Partial<Machine> = { resting: { since: '2026-12-20T10:00:00Z', tier: 'frozen' } };

describe('findThreadsByDescription', () => {
	const request = vi.fn<(machine: string, path: string, init?: RequestInit) => Promise<unknown>>();

	beforeEach(() => {
		localStorage.clear();
		workspaceThreadCache.clear();
		request.mockReset();
		registerWorkspaceHost({
			...webHost,
			transport: { api: { machineRequest: request as never } }
		} as never);
	});

	afterEach(() => {
		resetWorkspaceHost();
		workspaceThreadCache.clear();
	});

	function sentRequest(): FindThreadsRequest {
		return JSON.parse(String(request.mock.calls[0][2]?.body)) as FindThreadsRequest;
	}

	it('asks the active awake machine about open, Done and saved threads', async () => {
		workspaceThreadCache.replaceMachineSummaries('old', [makeThread('old', 'saved')]);
		workspaceThreadCache.saveDigests([
			{
				machine: 'b',
				id: 'open',
				title: 'Thread open',
				settled: false,
				updated_at: '2026-12-27T12:00:00Z',
				opening_prompt: 'Fix the login page',
				last_prompt: 'Ship it',
				edited_files: ['login.ts']
			}
		]);
		request.mockResolvedValue({
			query: 'x',
			hits: [
				{ key: 'old::saved', machine: 'old', id: 'saved' },
				{ key: 'made::up', machine: 'made', id: 'up' }
			],
			model: 'haiku'
		});
		const res = await findThreadsByDescription('the login one', {
			machines: [makeMachine('a'), makeMachine('b'), makeMachine('old', { state: 'stopped' })],
			activeMachine: 'b',
			threads: [
				makeThread('b', 'open'),
				makeThread('b', 'done', { settled: true }),
				makeThread('b', 'sub', { parent_thread_id: 'open', is_subagent: true })
			]
		});
		expect(request).toHaveBeenCalledTimes(1);
		expect(request.mock.calls[0][0]).toBe('b');
		expect(request.mock.calls[0][1]).toBe('/machines/b/threads/find');
		const { candidates } = sentRequest();
		expect(candidates.map((c) => c.key).sort()).toEqual(['b::done', 'b::open', 'old::saved']);
		expect(candidates.find((c) => c.id === 'open')).toMatchObject({
			opening_prompt: 'Fix the login page',
			last_prompt: 'Ship it',
			edited_files: ['login.ts']
		});
		expect(res.hits).toEqual([{ key: 'old::saved', machine: 'old', id: 'saved' }]);
		expect(res.fallback).toBeUndefined();
	});

	it('wakes nothing: with no awake machine it answers from shared words', async () => {
		const res = await findThreadsByDescription('webhook secret rotation', {
			machines: [makeMachine('a', FROZEN), makeMachine('b', { state: 'stopped' })],
			activeMachine: 'a',
			threads: [
				makeThread('a', 'x', { title: 'Rotate the webhook secret' }),
				makeThread('a', 'y', { title: 'Landing copy' })
			]
		});
		expect(request).not.toHaveBeenCalled();
		expect(res).toMatchObject({ fallback: true, hits: [{ key: 'a::x' }] });
	});

	it('answers from shared words when the machine has no such route', async () => {
		request.mockRejectedValue(Object.assign(new Error('not found'), { status: 404 }));
		const res = await findThreadsByDescription('webhook secret', {
			machines: [makeMachine('a')],
			threads: [makeThread('a', 'x', { title: 'Rotate the webhook secret' })]
		});
		expect(res).toMatchObject({ fallback: true, hits: [{ key: 'a::x' }] });
	});

	it('throws, and gives no fallback, once the caller cancels', async () => {
		const controller = new AbortController();
		request.mockImplementation(async () => {
			controller.abort();
			throw new DOMException('Aborted', 'AbortError');
		});
		await expect(
			findThreadsByDescription(
				'webhook secret',
				{ machines: [makeMachine('a')], threads: [makeThread('a', 'x')] },
				controller.signal
			)
		).rejects.toMatchObject({ name: 'AbortError' });
	});

	it('keeps an excluded machine out of the candidates and never sends to it', async () => {
		setFinderMachineExcluded('a', true);
		request.mockResolvedValue({ query: 'x', hits: [] });
		await findThreadsByDescription('anything here', {
			machines: [makeMachine('a'), makeMachine('b')],
			activeMachine: 'a',
			threads: [makeThread('a', 'private'), makeThread('b', 'open')]
		});
		expect(request.mock.calls[0][0]).toBe('b');
		expect(sentRequest().candidates.map((c) => c.key)).toEqual(['b::open']);
	});

	it('sends at most 300 candidates and keeps an old one that shares words', async () => {
		request.mockResolvedValue({ query: 'x', hits: [] });
		const threads = Array.from({ length: 400 }, (_, i) =>
			makeThread('a', `t${i}`, { updated_at: new Date(1_790_000_000_000 - i * 1000).toISOString() })
		);
		threads[399].title = 'Rotate the webhook secret';
		await findThreadsByDescription('webhook secret', { machines: [makeMachine('a')], threads });
		const { candidates } = sentRequest();
		expect(candidates).toHaveLength(300);
		expect(candidates.some((c) => c.id === 't399')).toBe(true);
	});

	it('saves digests from awake machines, once in a while', async () => {
		request.mockResolvedValue({
			digests: [{ id: 'x', title: 'T', settled: false, updated_at: '2026-12-27T12:00:00Z', edited_files: null }]
		});
		const fleet = [makeMachine('digest-box'), makeMachine('cold', FROZEN)];
		await refreshThreadDigests(fleet);
		await refreshThreadDigests(fleet);
		expect(request.mock.calls.map((c) => c[1])).toEqual(['/machines/digest-box/threads/digests']);
		expect(workspaceThreadCache.getDigest('digest-box', 'x')).toMatchObject({
			title: 'T',
			opening_prompt: '',
			edited_files: []
		});
	});

	describe('on a host with its own finder', () => {
		const hostFind = vi.fn();
		const hostDigests = vi.fn();
		const fleet = () => ({
			machines: [makeMachine('a'), makeMachine('b')],
			activeMachine: 'b',
			threads: [makeThread('a', 'x'), makeThread('b', 'y')]
		});

		beforeEach(() => {
			hostFind.mockReset();
			hostDigests.mockReset();
			registerWorkspaceHost({
				...webHost,
				transport: {
					api: {
						machineRequest: request as never,
						findThreadsByDescription: hostFind,
						fetchThreadDigests: hostDigests
					}
				}
			} as never);
		});

		it('asks the host, with the active machine first', async () => {
			hostFind.mockResolvedValue({ query: 'x', hits: [{ key: 'a::x', machine: 'a', id: 'x' }] });
			const res = await findThreadsByDescription('some thread', fleet());
			expect(hostFind.mock.calls[0][1]).toMatchObject({ machine: 'b' });
			expect(request).not.toHaveBeenCalled();
			expect(res.hits).toEqual([{ key: 'a::x', machine: 'a', id: 'x' }]);
		});

		it('asks the machine when the host has no route, or when one is excluded', async () => {
			request.mockResolvedValue({ query: 'x', hits: [] });
			hostFind.mockResolvedValue(null);
			await findThreadsByDescription('some thread', fleet());
			expect(request).toHaveBeenCalledTimes(1);

			setFinderMachineExcluded('a', true);
			await findThreadsByDescription('some thread', fleet());
			expect(hostFind).toHaveBeenCalledTimes(1);
			expect(request.mock.calls.map((c) => c[0])).toEqual(['b', 'b']);
		});

		it('saves the digests of the whole fleet from one request', async () => {
			hostDigests.mockResolvedValue({
				digests: [{ machine: 'cold', id: 'x', title: 'T', settled: true, updated_at: '', opening_prompt: 'Hi' }]
			});
			await refreshThreadDigests([makeMachine('host-a'), makeMachine('host-b')]);
			expect(hostDigests).toHaveBeenCalledTimes(1);
			expect(request).not.toHaveBeenCalled();
			expect(workspaceThreadCache.getDigest('cold', 'x')?.opening_prompt).toBe('Hi');
		});
	});

	it('asks for a search without snippets only when told to', async () => {
		request.mockResolvedValue({ query: 'x', results: [] });
		await searchThreads({ q: 'x', machine: 'a' });
		await searchThreads({ q: 'x', machine: 'a', snippets: false });
		expect(request.mock.calls[0][1]).not.toContain('snippets');
		expect(request.mock.calls[1][1]).toContain('snippets=0');
	});
});
