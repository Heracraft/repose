import { describe, expect, it } from 'vitest';
import { deleteThreadsDescription, deleteThreadsTitle } from './confirmCopy';
import {
	computeDoneSweepKeys,
	computeIdleSweepKeys,
	computeSuggestDoneCandidates,
	groupSuggestDoneCandidates,
	IDLE_SWEEP_THRESHOLD_MS,
	pruneSelection,
	selectRange,
	summarizeSelectedThreads,
	toggleSelection
} from './threadSelection';
import type { ThreadSummary } from './types';

const NOW = Date.parse('2026-12-21T12:00:00Z');
const DAY = 24 * 60 * 60 * 1000;

function thread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 't1',
		machine: 'kanali',
		title: 'Thread',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'supervised',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: new Date(NOW - 5 * DAY).toISOString(),
		...overrides
	};
}

describe('toggleSelection', () => {
	it('adds a missing key, removes a present one, and leaves the input alone', () => {
		const start: ReadonlySet<string> = new Set(['kanali:a']);
		const added = toggleSelection(start, 'kanali:b');
		expect([...added]).toEqual(['kanali:a', 'kanali:b']);
		expect([...toggleSelection(added, 'kanali:a')]).toEqual(['kanali:b']);
		expect([...start]).toEqual(['kanali:a']);
	});
});

describe('selectRange', () => {
	const order = ['m:a', 'm:b', 'm:c', 'm:d', 'm:e'];

	it('adds every row between the anchor and the target, in either direction', () => {
		expect([...selectRange(new Set(), order, 'm:b', 'm:d')]).toEqual(['m:b', 'm:c', 'm:d']);
		expect([...selectRange(new Set(), order, 'm:d', 'm:b')].sort()).toEqual(['m:b', 'm:c', 'm:d']);
	});

	it('keeps what was selected before the range', () => {
		const next = selectRange(new Set(['m:e']), order, 'm:a', 'm:b');
		expect([...next].sort()).toEqual(['m:a', 'm:b', 'm:e']);
	});

	it('adds only the target when the anchor is missing or off the list', () => {
		expect([...selectRange(new Set(), order, null, 'm:c')]).toEqual(['m:c']);
		expect([...selectRange(new Set(), order, 'm:zz', 'm:c')]).toEqual(['m:c']);
	});

	it('changes nothing for a target that is not on the list', () => {
		expect([...selectRange(new Set(['m:a']), order, 'm:a', 'm:zz')]).toEqual(['m:a']);
	});
});

describe('pruneSelection', () => {
	it('drops keys that left the list and returns the same set when none did', () => {
		const selected: ReadonlySet<string> = new Set(['m:a', 'm:b']);
		expect(pruneSelection(selected, ['m:a', 'm:b', 'm:c'])).toBe(selected);
		expect([...pruneSelection(selected, new Set(['m:b']))]).toEqual(['m:b']);
		const empty: ReadonlySet<string> = new Set();
		expect(pruneSelection(empty, [])).toBe(empty);
	});
});

describe('computeIdleSweepKeys', () => {
	it('picks open threads untouched for three days and skips every protected kind', () => {
		const threads = [
			thread({ id: 'old' }),
			thread({ id: 'fresh', updated_at: new Date(NOW - 2 * DAY).toISOString() }),
			thread({ id: 'pinned', pinned: true }),
			thread({ id: 'working', status: 'working' }),
			thread({ id: 'needs', status: 'needs_you' }),
			thread({ id: 'done', settled: true, bucket: 'settled' }),
			thread({ id: 'done-bucket', bucket: 'settled' }),
			thread({ id: 'resting', machine: 'frozen' }),
			thread({ id: 'active' }),
			thread({ id: 'bad-date', updated_at: 'not a date' }),
			thread({ id: 'failed', status: 'error' })
		];
		const keys = computeIdleSweepKeys(threads, {
			nowMs: NOW,
			activeThreadKey: 'kanali:active',
			isResting: (t) => t.machine === 'frozen'
		});
		expect(keys).toEqual(['kanali:old', 'kanali:failed']);
	});

	it('counts a thread exactly at the threshold as idle and honours a custom threshold', () => {
		const edge = thread({ id: 'edge', updated_at: new Date(NOW - IDLE_SWEEP_THRESHOLD_MS).toISOString() });
		expect(computeIdleSweepKeys([edge], { nowMs: NOW })).toEqual(['kanali:edge']);
		expect(computeIdleSweepKeys([edge], { nowMs: NOW, thresholdMs: 7 * DAY })).toEqual([]);
	});
});

describe('computeDoneSweepKeys', () => {
	it('picks every Done thread on a running machine', () => {
		const threads = [
			thread({ id: 'open' }),
			thread({ id: 'done', settled: true }),
			thread({ id: 'done-bucket', bucket: 'settled' }),
			thread({ id: 'done-resting', machine: 'frozen', settled: true })
		];
		expect(computeDoneSweepKeys(threads, { isResting: (t) => t.machine === 'frozen' })).toEqual([
			'kanali:done',
			'kanali:done-bucket'
		]);
		expect(computeDoneSweepKeys(threads)).toHaveLength(3);
	});
});

describe('summarizeSelectedThreads', () => {
	it('counts open, done, working and pinned threads and lists each target once', () => {
		const threads = [
			thread({ id: 'a', status: 'working' }),
			thread({ id: 'b', pinned: true }),
			thread({ id: 'c', settled: true, bucket: 'settled', pinned: true }),
			thread({ id: 'd' }),
			thread({ id: 'a', status: 'working' }),
			thread({ id: 'a', machine: 'other' })
		];
		const summary = summarizeSelectedThreads(
			threads,
			new Set(['kanali:a', 'kanali:b', 'kanali:c', 'kanali:gone'])
		);
		expect(summary).toEqual({
			total: 3,
			openCount: 2,
			doneCount: 1,
			workingCount: 1,
			pinnedCount: 2,
			targets: [
				{ machine: 'kanali', id: 'a' },
				{ machine: 'kanali', id: 'b' },
				{ machine: 'kanali', id: 'c' }
			]
		});
	});

	it('returns zeros for an empty selection', () => {
		expect(summarizeSelectedThreads([thread()], new Set()).total).toBe(0);
	});
});

describe('Suggest done candidates', () => {
	it('keeps open threads at rest and drops the rest, as the machine does', () => {
		const threads = [
			thread({ id: 'open' }),
			thread({ id: 'done', settled: true, bucket: 'settled' }),
			thread({ id: 'shelved', bucket: 'settled' }),
			thread({ id: 'pinned', pinned: true }),
			thread({ id: 'working', status: 'working', bucket: 'active' }),
			thread({ id: 'asks', status: 'needs_you', bucket: 'needs_you' }),
			thread({ id: 'bg', waiting_background: true }),
			thread({ id: 'running', bucket: 'active' }),
			thread({ id: 'active' }),
			thread({ id: 'cold', machine: 'frozen' }),
			thread({ id: 'open' })
		];
		const ids = computeSuggestDoneCandidates(threads, {
			activeThreadKey: 'kanali:active',
			isResting: (t) => t.machine === 'frozen'
		}).map((t) => t.id);
		expect(ids).toEqual(['open']);
	});

	it('groups by machine and keeps only machines with enough candidates', () => {
		const threads = [
			...['a', 'b', 'c'].map((id) => thread({ id })),
			...['x', 'y'].map((id) => thread({ id, machine: 'other' }))
		];
		const groups = groupSuggestDoneCandidates(threads, 3);
		expect([...groups.keys()]).toEqual(['kanali']);
		expect(groups.get('kanali')?.map((t) => t.id)).toEqual(['a', 'b', 'c']);
		expect(groupSuggestDoneCandidates(threads, 4).size).toBe(0);
	});
});

describe('bulk delete copy', () => {
	it('names the count in the title, singular and plural', () => {
		expect(deleteThreadsTitle(1)).toContain('1 thread?');
		expect(deleteThreadsTitle(12)).toContain('12 threads?');
	});

	it('warns about working and pinned threads only when there are some', () => {
		const plain = deleteThreadsDescription(4);
		expect(plain).not.toMatch(/working|pinned/);
		const both = deleteThreadsDescription(4, { workingCount: 2, pinnedCount: 1 });
		expect(both).toMatch(/2 are working/);
		expect(both).toMatch(/1 is pinned/);
		expect(deleteThreadsDescription(4, { pinnedCount: 3 })).not.toMatch(/working/);
		expect(deleteThreadsDescription(1, { workingCount: 1 })).toMatch(/working/);
	});
});
