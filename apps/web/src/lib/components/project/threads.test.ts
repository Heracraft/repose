import { describe, expect, it } from 'vitest';
import type { ThreadSummary } from '$lib/workspace/types';
import { THREADS_SHOWN, cachedThreadRows, liveThreadRows } from './threads';

const t = (id: string, status: ThreadSummary['status'], minutesAgo: number, more = {}) =>
	({
		id,
		machine: 'kanali',
		title: `thread ${id}`,
		agent: 'claude',
		status,
		settled: false,
		pinned: false,
		updated_at: new Date(Date.UTC(2026, 11, 21, 12, 0) - minutesAgo * 60_000).toISOString(),
		...more
	}) as ThreadSummary;

describe('the threads a project page lists (I-2615)', () => {
	const list = [
		t('idle-old', 'idle', 90),
		t('working', 'working', 30),
		t('idle-new', 'idle', 1),
		t('error', 'error', 50),
		t('needs', 'needs_you', 70),
		t('done', 'idle', 0, { settled: true }),
		t('idle-mid', 'idle', 10),
		t('idle-older', 'idle', 200)
	];

	it('leads with what needs you, then errors, work under way, then the newest', () => {
		const { rows, open } = liveThreadRows(list);
		expect(rows.map((r) => r.id)).toEqual(['needs', 'error', 'working', 'idle-new', 'idle-mid']);
		expect(rows).toHaveLength(THREADS_SHOWN);
		// Threads marked done are neither listed nor counted.
		expect(open).toBe(7);
	});

	it('gives a cached row no state and orders by time alone', () => {
		const { rows, open } = cachedThreadRows(list);
		expect(rows.map((r) => r.id)).toEqual(['idle-new', 'idle-mid', 'working', 'error', 'needs']);
		expect(rows.every((r) => r.status === undefined)).toBe(true);
		expect(open).toBe(7);
	});

	it('survives a list with a missing title, a bad time and a row that is not one', () => {
		const odd = [
			t('a', 'idle', 5, { title: undefined }),
			t('b', 'idle', 0, { updated_at: 'never' }),
			null as unknown as ThreadSummary
		];
		const { rows } = liveThreadRows(odd);
		expect(rows.map((r) => r.id)).toEqual(['a', 'b']);
		expect(rows[0].title).toBe('');
	});
});
