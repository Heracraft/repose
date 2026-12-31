import { describe, expect, it } from 'vitest';
import { matchesThreadSearch } from './sidebarOrg';
import {
	compareThreadMatches,
	effectiveQueryWords,
	matchThreadQuery,
	mergeFrozenOrder,
	pickWithDoneReserve,
	rankBySharedWords,
	withinOneEdit,
	type RankedThread
} from './threadMatch';
import type { ThreadSummary } from './types';

function makeThread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'thr-1',
		machine: 'kanali',
		title: 'Freeze on the Mac mini',
		agent: 'claude',
		model: 'sonnet',
		worktree: '/home/dev/kanali',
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
		updated_at: '2026-12-20T10:00:00Z',
		...overrides
	};
}

function ranked(threads: ThreadSummary[], query: string): string[] {
	return threads
		.map((thread): RankedThread | null => {
			const hit = matchThreadQuery(thread, query);
			return hit.matched ? { thread, score: hit.score } : null;
		})
		.filter((r): r is RankedThread => r !== null)
		.sort(compareThreadMatches)
		.map((r) => r.thread.id);
}

describe('matchThreadQuery', () => {
	it('matches words in any order, everywhere the sidebar filters', () => {
		expect(matchThreadQuery(makeThread(), 'mac freeze').matched).toBe(true);
		expect(matchesThreadSearch(makeThread(), 'mac freeze')).toBe(true);
		expect(matchThreadQuery(makeThread(), 'mac billing').matched).toBe(false);
	});

	it('matches everything on an empty query', () => {
		expect(matchThreadQuery(makeThread(), '   ')).toEqual({ matched: true, score: 0 });
	});

	it('drops filler words, unless the query is only filler', () => {
		expect(effectiveQueryWords('the thing about "freeze" when')).toEqual(['freeze']);
		expect(effectiveQueryWords('where was the')).toEqual(['where', 'was', 'the']);
		expect(matchThreadQuery(makeThread(), 'that thing with the freeze').matched).toBe(true);
		expect(matchThreadQuery(makeThread({ title: 'Mac' }), 'where').matched).toBe(false);
	});

	it.each([
		['machine', 'kanali'],
		['branch', 'feat/webhooks'],
		['worktree', 'side-tree'],
		['agent', 'codex'],
		['model', 'haiku'],
		['subagent_role', 'reviewer'],
		['status_line', 'compiling']
	] as const)('matches a word in %s', (field, value) => {
		const thread = makeThread({ title: 'Untouched', [field]: value });
		expect(matchThreadQuery(thread, value).matched).toBe(true);
	});

	it('matches a group name and mixes fields across words', () => {
		expect(matchThreadQuery(makeThread(), 'launch freeze', { groupName: 'Launch week' }).matched).toBe(
			true
		);
	});

	it('takes a short word as a whole part of a file name only', () => {
		const thread = makeThread({ title: 'State labels', worktree: '', machine: 'web' });
		const files = ['apps/web/src/lib/machineState.ts'];
		expect(matchThreadQuery(thread, 'mac', { editedFiles: files }).matched).toBe(false);
		expect(matchThreadQuery(thread, 'machine', { editedFiles: files })).toMatchObject({
			matched: true,
			fileHint: 'machineState.ts'
		});
		expect(matchThreadQuery(thread, 'machinestate.ts', { editedFiles: files }).matched).toBe(true);
		expect(matchThreadQuery(thread, 'lib/machineState', { editedFiles: files }).matched).toBe(true);
		expect(matchThreadQuery(thread, 'chine', { editedFiles: files }).matched).toBe(false);
		expect(matchThreadQuery(thread, 'mac', { editedFiles: ['ops/dev/mac/run.sh'] }).fileHint).toBe(
			'run.sh'
		);
	});

	it('gives no file hint when the title already matches', () => {
		const hit = matchThreadQuery(makeThread(), 'freeze', { editedFiles: ['freeze.go'] });
		expect(hit.fileHint).toBeUndefined();
	});

	it('forgives one edit in words of five letters or more', () => {
		expect(matchThreadQuery(makeThread(), 'freexe').matched).toBe(true);
		expect(matchThreadQuery(makeThread(), 'freze').matched).toBe(true);
		expect(matchThreadQuery(makeThread(), 'frexxe').matched).toBe(false);
		expect(matchThreadQuery(makeThread(), 'mqc').matched).toBe(false);
		expect(matchThreadQuery(makeThread({ title: 'Ticket 10234' }), '10235').matched).toBe(false);
		expect(withinOneEdit('abc', 'abcd')).toBe(true);
		expect(withinOneEdit('abc', 'acb')).toBe(false);
	});

	it('finds text in scripts without spaces', () => {
		expect(matchThreadQuery(makeThread({ title: '修复登录错误' }), '登录').matched).toBe(true);
	});

	it('ranks title above metadata, then open above Done, then newest', () => {
		const threads = [
			makeThread({ id: 'meta', title: 'Other', branch: 'billing' }),
			makeThread({ id: 'done', title: 'Billing page', settled: true, updated_at: '2026-12-29T10:00:00Z' }),
			makeThread({ id: 'old', title: 'Billing retries', updated_at: '2026-12-01T10:00:00Z' }),
			makeThread({ id: 'new', title: 'Fix billing', updated_at: '2026-12-19T10:00:00Z' }),
			makeThread({ id: 'mid', title: 'Rebilling job', updated_at: '2026-12-29T10:00:00Z' })
		];
		expect(ranked(threads, 'billing')).toEqual(['new', 'old', 'done', 'mid', 'meta']);
	});
});

describe('list helpers', () => {
	it('keeps places for Done threads and fills the rest', () => {
		const row = (id: string, settled: boolean): RankedThread => ({
			thread: makeThread({ id, settled }),
			score: 1
		});
		const open = Array.from({ length: 10 }, (_, i) => row(`o${i}`, false));
		const done = [row('d0', true), row('d1', true)];
		const ids = (rows: RankedThread[]) => rows.map((r) => r.thread.id);
		expect(ids(pickWithDoneReserve([...open, ...done], 8, 3))).toEqual([
			...ids(open.slice(0, 6)),
			'd0',
			'd1'
		]);
		expect(pickWithDoneReserve(open, 8, 3)).toHaveLength(8);
		expect(ids(pickWithDoneReserve([open[0], ...done], 8, 1))).toEqual(['o0', 'd0', 'd1']);
	});

	it('holds shown rows in place, drops deleted ones and appends new ones', () => {
		expect(mergeFrozenOrder(['a', 'b', 'c'], ['d', 'c', 'a'], (k) => k !== 'b')).toEqual([
			'a',
			'c',
			'd'
		]);
	});
});

describe('rankBySharedWords', () => {
	const candidate = (id: string, title: string, opening = '', updated = '2026-12-20T10:00:00Z') => ({
		id,
		title,
		machine: 'kanali',
		updated_at: updated,
		opening_prompt: opening
	});

	it('finds a thread by its opening prompt and ignores word endings', () => {
		const rows = [
			candidate('a', 'Pricing page copy'),
			candidate('b', 'Lab notes', 'The guest crashes after a freeze on the Mac mini'),
			candidate('c', 'Mac icon sizes')
		];
		const hits = rankBySharedWords('the one where freezing crashed the mac', rows, 3);
		expect(hits.map((h) => h.id)).toEqual(['b']);
	});

	it('gives no answer when nothing is shared', () => {
		expect(rankBySharedWords('stripe refund emails', [candidate('a', 'Mac icon')], 3)).toEqual([]);
	});
});
