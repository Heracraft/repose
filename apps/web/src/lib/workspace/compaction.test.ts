import { describe, expect, it } from 'vitest';
import {
	COMPACTING_STATUS_LINE,
	compactionElapsedMs,
	compactionOf,
	compactionOpens,
	compactionSearchFields,
	compactionSizes,
	contextMeter,
	formatElapsedClock,
	isCompacting,
	isCompactionTurn,
	offersCompact,
	takesCompactFocus,
	showsSystemNote
} from './compaction';
import { resolveThreadStatus } from './sidebarOrg';
import { isThreadDetailEquivalent } from './threadCache';
import { searchTurns } from './threadSearch';
import type { Compaction, PendingApproval, ThreadDetail, ToolStep, Turn } from './types';

function makeTurn(overrides: Partial<Turn> = {}): Turn {
	return {
		id: 'turn-1',
		index: 0,
		prompt: '',
		created_at: '2026-12-20T14:00:00Z',
		steps: [],
		assistant_md: '',
		streaming: false,
		edited_files: [],
		context_tokens: 0,
		output_tokens: 0,
		...overrides
	};
}

function compaction(overrides: Partial<Compaction> = {}): Compaction {
	return { state: 'done', trigger: 'auto', started_at: '2026-12-20T14:00:00Z', ...overrides };
}

function compactionStep(overrides: Partial<Compaction> = {}, id = 'cmp-1'): ToolStep {
	const c = compaction(overrides);
	return {
		id,
		kind: 'compaction',
		label: 'Context compaction',
		status: c.state === 'running' ? 'running' : c.state === 'done' ? 'ok' : 'error',
		compaction: c
	};
}

function makeThread(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		id: 't1',
		machine: 'kanali',
		title: 'Thread',
		agent: 'claude',
		model: 'claude-opus-5',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 0,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-20T14:00:00Z',
		turns: [],
		queue: [],
		pending_approvals: [],
		...overrides
	};
}

const resolved = { id: 'a1', status: 'granted' } as PendingApproval;

describe('the compaction row', () => {
	it('reports only the sizes the daemon measured, and none for one that did not finish', () => {
		const both = compactionSizes(compaction({ before_tokens: 965_000, after_tokens: 30_000 }));
		expect(both).toContain('965k');
		expect(both).toContain('30k');

		const beforeOnly = compactionSizes(compaction({ before_tokens: 965_000 }));
		expect(beforeOnly).toContain('965k');
		expect(beforeOnly).not.toMatch(/\b0\b/);

		expect(compactionSizes(compaction())).toBe('');
		for (const state of ['failed', 'stopped', 'running'] as const) {
			expect(
				compactionSizes(compaction({ state, before_tokens: 965_000, after_tokens: 30_000 }))
			).toBe('');
		}
	});

	it('opens only when a finished compaction has something to show', () => {
		expect(compactionOpens(compaction({ summary: '## Goal' }))).toBe(true);
		expect(compactionOpens(compaction({ focus: 'the plan' }))).toBe(true);
		expect(compactionOpens(compaction())).toBe(false);
		expect(compactionOpens(compaction({ state: 'failed', summary: 'x' }))).toBe(false);
	});

	it('reads a compaction step with no detail from its status alone', () => {
		const bare: ToolStep = { id: 's', kind: 'compaction', label: 'Context compaction', status: 'error' };
		expect(compactionOf(bare)?.state).toBe('failed');
		expect(compactionOf({ ...bare, status: 'running' })?.state).toBe('running');
		expect(compactionOf({ ...bare, kind: 'bash' })).toBeUndefined();
	});

	it('counts from the start, and from first sight when the daemon clock disagrees', () => {
		const now = Date.parse('2026-12-20T14:01:00Z');
		const c = compaction({ state: 'running', started_at: '2026-12-20T14:00:13Z' });
		expect(compactionElapsedMs(c, now, now)).toBe(47_000);

		const ahead = compaction({ state: 'running', started_at: '2026-12-20T14:05:00Z' });
		expect(compactionElapsedMs(ahead, now, now - 4_000)).toBe(4_000);

		const longAgo = compaction({ state: 'running', started_at: '2026-12-19T01:00:00Z' });
		expect(compactionElapsedMs(longAgo, now, now - 4_000)).toBe(4_000);

		const unset = compaction({ state: 'running', started_at: '' });
		expect(compactionElapsedMs(unset, now, now - 9_000)).toBe(9_000);

		expect(formatElapsedClock(47_000)).toBe('0:47');
		expect(formatElapsedClock(92_000)).toBe('1:32');
		expect(formatElapsedClock(-5)).toBe('0:00');
	});
});

describe('compaction turns and notes', () => {
	it('knows a turn that only compacts, from this daemon or an older one', () => {
		expect(isCompactionTurn(makeTurn({ system_note: 'Context compaction' }))).toBe(true);
		expect(isCompactionTurn(makeTurn({ steps: [compactionStep()] }))).toBe(true);
		expect(isCompactionTurn(makeTurn({ prompt: 'hi', system_note: 'Shell command' }))).toBe(false);
		expect(
			isCompactionTurn(
				makeTurn({ steps: [{ id: 's', kind: 'bash', label: 'ls', status: 'ok' }, compactionStep()] })
			)
		).toBe(false);
	});

	it('keeps a compaction note after a resolved approval, and drops the note for the row', () => {
		const prev = makeTurn({ id: 'p', approval: resolved });
		expect(showsSystemNote(makeTurn({ system_note: 'Continuing' }), prev)).toBe(false);
		expect(showsSystemNote(makeTurn({ system_note: 'Context compaction' }), prev)).toBe(true);
		expect(
			showsSystemNote(makeTurn({ system_note: 'Context compaction', steps: [compactionStep()] }), prev)
		).toBe(false);
	});
});

describe('find-in-thread and compactions', () => {
	it('never matches a note the page does not draw', () => {
		const turns = [
			makeTurn({ id: 'a', approval: resolved }),
			makeTurn({ id: 'b', system_note: 'Continuing after approval' }),
			makeTurn({ id: 'c', system_note: 'Context compaction', steps: [compactionStep()] })
		];
		expect(searchTurns(turns, 'continuing').matches).toEqual([]);
		expect(searchTurns(turns, 'compaction').matches.every((m) => m.source !== 'system')).toBe(true);
	});

	it('finds a word in the summary under the compaction step, and not in fields the row hides', () => {
		const step: ToolStep = {
			...compactionStep({ summary: 'Keep the cookie fallback for 30 days.', focus: 'the plan' }),
			label: 'internal-label-zzz',
			detail: 'raw-detail-zzz'
		};
		const turns = [makeTurn({ steps: [step] })];
		const hit = searchTurns(turns, 'cookie fallback').matches;
		expect(hit).toHaveLength(1);
		expect(hit[0].stepId).toBe(step.id);
		expect(searchTurns(turns, 'zzz').matches).toEqual([]);

		const failed = { ...step, compaction: compaction({ state: 'failed', summary: 'cookie fallback', error: 'Timed out.' }) };
		const failedTurns = [makeTurn({ steps: [failed] })];
		expect(searchTurns(failedTurns, 'cookie fallback').matches).toEqual([]);
		expect(searchTurns(failedTurns, 'timed out').matches).toHaveLength(1);
		expect(compactionSearchFields(failed)).not.toContain('cookie fallback');
	});
});

describe('the context meter', () => {
	it('shows the count alone when the agent has not said its window', () => {
		const m = contextMeter({ context_tokens: 412_000 });
		expect(m?.tokens).toBe(412_000);
		expect(m?.window).toBeUndefined();
		expect(m?.ratio).toBeUndefined();
	});

	it('uses the window and the compaction point the agent reported', () => {
		const m = contextMeter({ context_tokens: 500_000, context_window: 1_000_000, auto_compact_at: 835_000 });
		expect(m?.ratio).toBe(0.5);
		expect(m?.autoCompactAt).toBe(835_000);
		expect(contextMeter({ context_tokens: 300_000, context_window: 200_000 })?.ratio).toBe(1);
	});

	it('is absent with no count, and drops a compaction point past the window', () => {
		expect(contextMeter({ context_tokens: 0, context_window: 200_000 })).toBeNull();
		expect(contextMeter(null)).toBeNull();
		expect(
			contextMeter({ context_tokens: 10, context_window: 200_000, auto_compact_at: 900_000 })
				?.autoCompactAt
		).toBeUndefined();
	});

	it('offers compaction when the agent can, and as before on a daemon that sends no such field', () => {
		expect(offersCompact({ can_compact: true })).toBe(true);
		expect(offersCompact({ can_compact: false })).toBe(false);
		expect(offersCompact({})).toBe(true);
		expect(offersCompact(null)).toBe(false);
	});

	it('asks what to keep only when the agent takes a focus, and as before on an older daemon', () => {
		expect(takesCompactFocus({ can_compact: true, compact_focus: true })).toBe(true);
		expect(takesCompactFocus({ can_compact: true, compact_focus: false })).toBe(false);
		expect(takesCompactFocus({ can_compact: false, compact_focus: false })).toBe(false);
		expect(takesCompactFocus({})).toBe(true);
	});
});

describe('a compacting thread in the rail', () => {
	const ctx = { nowMs: Date.parse('2026-12-20T14:00:00Z'), pendingApprovals: [], visitedAt: {}, workingSince: {} };
	const compacting = makeThread({ status: 'working', bucket: 'active', status_line: COMPACTING_STATUS_LINE });

	it('names the compaction and leaves the clock to the thread', () => {
		const st = resolveThreadStatus(compacting, ctx);
		expect(st.compacting).toBe(true);
		expect(st.elapsedLabel).toBeUndefined();

		const other = resolveThreadStatus({ ...compacting, status_line: 'Running tests' }, ctx);
		expect(other.kind).toBe('working');
		expect(other.compacting).toBeUndefined();
	});

	it('does not call an idle thread compacting on a stale status line', () => {
		expect(isCompacting({ ...compacting, status: 'idle' })).toBe(false);
	});
});

describe('thread refresh', () => {
	it('sees a compaction end and the meter fields change', () => {
		const running = makeThread({ turns: [makeTurn({ steps: [compactionStep({ state: 'running' })] })] });
		const stopped = makeThread({
			turns: [makeTurn({ steps: [{ ...compactionStep({ state: 'stopped' }), status: 'running' }] })]
		});
		expect(isThreadDetailEquivalent(running, stopped)).toBe(false);
		expect(isThreadDetailEquivalent(makeThread(), makeThread({ context_window: 200_000 }))).toBe(false);
		expect(isThreadDetailEquivalent(makeThread(), makeThread({ can_compact: true }))).toBe(false);
	});
});
