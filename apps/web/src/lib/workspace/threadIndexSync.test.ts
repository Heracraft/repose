import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ProjectWorkspaceThreads, WorkspaceThreadIndexEntry } from '$lib/api/types';
import {
	INDEX_PUSH_DELAY_MS,
	INDEX_RETRY_BASE_MS,
	INDEX_TIME_PUSH_DELAY_MS,
	MAX_INDEX_THREADS,
	mergeIndexIntoSummaries,
	parseThreadIndexes,
	summaryFromIndexEntry,
	ThreadIndexPusher,
	toIndexEntries
} from './threadIndexSync';
import type { ThreadSummary } from './types';

function summary(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'thr-1',
		machine: 'box',
		title: 'Fix the sidebar',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 3,
		diff_deletions: 1,
		turn_count: 4,
		context_tokens: 1000,
		output_tokens: 200,
		updated_at: '2026-12-20T10:00:00Z',
		...overrides
	};
}

function entry(overrides: Partial<WorkspaceThreadIndexEntry> = {}): WorkspaceThreadIndexEntry {
	return {
		id: 'thr-1',
		title: 'Fix the sidebar',
		agent: 'claude',
		pinned: false,
		settled: false,
		updated_at: '2026-12-20T10:00:00Z',
		...overrides
	};
}

describe('thread index rows', () => {
	it('carries what a sidebar row shows and leaves out optimistic threads', () => {
		const rows = toIndexEntries([
			summary({ title: '  Fix   the\n\u0000sidebar\u0007 ' }),
			summary({ id: 'opt-thr-9' }),
			summary({ id: 'thr-2', bucket: 'settled', created_at: '2026-12-19T09:00:00Z' })
		]);
		expect(rows).toEqual([
			entry(),
			entry({ id: 'thr-2', settled: true, created_at: '2026-12-19T09:00:00Z' })
		]);
		expect(Object.keys(rows[0]).sort()).toEqual(
			['agent', 'id', 'pinned', 'settled', 'title', 'updated_at'].sort()
		);
	});

	it('keeps at most the cap', () => {
		const many = Array.from({ length: MAX_INDEX_THREADS + 10 }, (_, i) => summary({ id: `thr-${i}` }));
		expect(toIndexEntries(many)).toHaveLength(MAX_INDEX_THREADS);
	});

	it('reads an answer and drops rows it cannot draw', () => {
		const projects = [
			{
				project_id: 'p1',
				slug: 'box',
				updated_at: '2026-12-20T10:05:00Z',
				threads: [
					entry(),
					entry({ id: 'thr-1', title: 'repeat' }),
					entry({ id: 'thr-agent', agent: 'some-new-agent' }),
					entry({ id: 'thr-time', updated_at: 'yesterday' }),
					null
				]
			},
			{ project_id: 'p2', slug: 'no-time', updated_at: '', threads: [entry()] }
		] as unknown as ProjectWorkspaceThreads[];
		const indexes = parseThreadIndexes(projects);
		expect(indexes).toHaveLength(1);
		expect(indexes[0].slug).toBe('box');
		expect(indexes[0].updatedAtMs).toBe(Date.parse('2026-12-20T10:05:00Z'));
		expect(indexes[0].threads.map((t) => t.id)).toEqual(['thr-1']);
		expect(parseThreadIndexes(null)).toEqual([]);
	});

	it('builds an idle summary on the row`s machine', () => {
		const s = summaryFromIndexEntry('box', entry({ settled: true, pinned: true }));
		expect(s.machine).toBe('box');
		expect(s.status).toBe('idle');
		expect(s.bucket).toBe('settled');
		expect(s.pinned).toBe(true);
		expect(s.title).toBe('Fix the sidebar');
	});
});

describe('mergeIndexIntoSummaries', () => {
	it('adds the index`s threads, keeps the richer local copy, and drops nothing the device holds', () => {
		const merged = mergeIndexIntoSummaries(
			'box',
			[summary(), summary({ id: 'thr-only-here' }), summary({ id: 'thr-1', machine: 'other' })],
			[entry(), entry({ id: 'thr-new', title: 'Made on another device' })]
		);
		expect(merged.map((t) => t.id)).toEqual(['thr-1', 'thr-only-here', 'thr-new']);
		expect(merged.every((t) => t.machine === 'box')).toBe(true);
		expect(merged[0].model).toBe('sonnet');
		expect(merged[0].branch).toBe('main');
		expect(merged[2].title).toBe('Made on another device');
	});

	it('takes a later row`s title, flags and time, and nothing from an earlier one', () => {
		const later = mergeIndexIntoSummaries(
			'box',
			[summary()],
			[entry({ title: 'Renamed', pinned: true, settled: true, updated_at: '2026-12-20T11:00:00Z' })]
		)[0];
		expect(later.title).toBe('Renamed');
		expect(later.pinned).toBe(true);
		expect(later.bucket).toBe('settled');
		expect(later.updated_at).toBe('2026-12-20T11:00:00Z');
		expect(later.diff_additions).toBe(3);

		const earlier = mergeIndexIntoSummaries(
			'box',
			[summary()],
			[entry({ title: 'Stale name', updated_at: '2026-12-20T09:00:00Z' })]
		)[0];
		expect(earlier.title).toBe('Fix the sidebar');
	});
});

describe('ThreadIndexPusher', () => {
	beforeEach(() => {
		vi.useFakeTimers();
	});
	afterEach(() => {
		vi.useRealTimers();
	});

	it('saves a changed list once, soon, and not again while it stays the same', async () => {
		const push = vi.fn<(machine: string, entries: WorkspaceThreadIndexEntry[]) => Promise<unknown>>(async () => undefined);
		const pusher = new ThreadIndexPusher(push);
		pusher.note('box', [summary()]);
		pusher.note('box', [summary(), summary({ id: 'thr-2' })]);
		expect(push).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(INDEX_PUSH_DELAY_MS);
		expect(push).toHaveBeenCalledTimes(1);
		expect(push.mock.calls[0][0]).toBe('box');
		expect(push.mock.calls[0][1].map((e) => e.id)).toEqual([
			'thr-1',
			'thr-2'
		]);
		pusher.note('box', [summary({ id: 'thr-2' }), summary()]);
		await vi.advanceTimersByTimeAsync(INDEX_TIME_PUSH_DELAY_MS * 2);
		expect(push).toHaveBeenCalledTimes(1);
	});

	it('waits a minute when only a time moved', async () => {
		const push = vi.fn<(machine: string, entries: WorkspaceThreadIndexEntry[]) => Promise<unknown>>(async () => undefined);
		const pusher = new ThreadIndexPusher(push);
		pusher.prime('box', [entry()]);
		pusher.note('box', [summary()]);
		await vi.advanceTimersByTimeAsync(INDEX_TIME_PUSH_DELAY_MS);
		expect(push).not.toHaveBeenCalled();

		pusher.note('box', [summary({ updated_at: '2026-12-20T10:01:00Z' })]);
		await vi.advanceTimersByTimeAsync(INDEX_PUSH_DELAY_MS);
		expect(push).not.toHaveBeenCalled();
		pusher.note('box', [summary({ updated_at: '2026-12-20T10:02:00Z' })]);
		await vi.advanceTimersByTimeAsync(INDEX_TIME_PUSH_DELAY_MS);
		expect(push).toHaveBeenCalledTimes(1);
		expect(push.mock.calls[0][1][0].updated_at).toBe(
			'2026-12-20T10:02:00Z'
		);
	});

	it('waits a minute after a failed save, then longer, and saves at once again after a success', async () => {
		const push = vi
			.fn<(machine: string, entries: WorkspaceThreadIndexEntry[]) => Promise<unknown>>()
			.mockRejectedValueOnce(new Error('forbidden'))
			.mockRejectedValueOnce(new Error('forbidden'))
			.mockResolvedValue(undefined);
		const pusher = new ThreadIndexPusher(push);
		pusher.note('box', [summary()]);
		await vi.advanceTimersByTimeAsync(INDEX_PUSH_DELAY_MS);
		expect(push).toHaveBeenCalledTimes(1);

		// The list keeps changing; nothing goes out before the wait ends, flush included.
		pusher.note('box', [summary({ title: 'Renamed' })]);
		await vi.advanceTimersByTimeAsync(INDEX_PUSH_DELAY_MS * 3);
		await pusher.flush();
		expect(push).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(INDEX_RETRY_BASE_MS);
		expect(push).toHaveBeenCalledTimes(2);

		// A second failure doubles the wait.
		pusher.note('box', [summary({ title: 'Renamed again' })]);
		await vi.advanceTimersByTimeAsync(INDEX_RETRY_BASE_MS);
		expect(push).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(INDEX_RETRY_BASE_MS);
		expect(push).toHaveBeenCalledTimes(3);

		pusher.note('box', [summary({ title: 'Third name' })]);
		await vi.advanceTimersByTimeAsync(INDEX_PUSH_DELAY_MS);
		expect(push).toHaveBeenCalledTimes(4);
	});

	it('flush sends what waits with keepalive, and dispose sends nothing', async () => {
		const push = vi.fn<
			(machine: string, entries: WorkspaceThreadIndexEntry[], opts?: { keepalive?: boolean }) => Promise<unknown>
		>(async () => undefined);
		const pusher = new ThreadIndexPusher(push);
		pusher.note('box', [summary()]);
		await pusher.flush({ keepalive: true });
		expect(push).toHaveBeenCalledTimes(1);
		expect(push.mock.calls[0][2]).toEqual({ keepalive: true });

		pusher.note('box', [summary({ title: 'Renamed' })]);
		pusher.dispose();
		await vi.advanceTimersByTimeAsync(INDEX_TIME_PUSH_DELAY_MS);
		expect(push).toHaveBeenCalledTimes(1);
	});
});
