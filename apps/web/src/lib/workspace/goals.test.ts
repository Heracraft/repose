// What the Goal panel reads from a goal and its threads: states, counts and
// links, never the sentences (docs/interfaces/workspace-goals.md).
import { describe, expect, it } from 'vitest';
import {
	decisionWindow,
	foldSteps,
	goalAgents,
	goalMark,
	goalOpens,
	goalProgress,
	goalSortRank,
	goalState,
	goalThreads,
	goalTitle,
	goalWaiting,
	inferGoalRepo,
	inlineParts,
	isNewDecision,
	isNewlyDone,
	isPromptDerivedGoalTitle,
	isUsableGoalLeadTitle,
	newSinceSeen,
	normalizeReserve,
	parseProof,
	patchLines,
	proofOpensOutside,
	readGoalSeen,
	reportsWaiting,
	shortAge,
	spokenAge,
	stepView,
	threadFact,
	writeGoalSeen
} from './goals';
import type { Goal, GoalDecision, GoalStep, PendingApproval, ThreadSummary } from './types';

const NOW = Date.parse('2026-12-22T15:00:00Z');
const ago = (min: number) => new Date(NOW - min * 60_000).toISOString();

function thread(id: string, overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id,
		machine: 'kanali',
		title: `Thread ${id}`,
		agent: 'claude',
		model: 'claude-opus-5',
		worktree: '/home/dev/app',
		branch: 'main',
		access_mode: 'full',
		bucket: 'active',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: ago(5),
		...overrides
	};
}

function step(id: string, state: GoalStep['state'], overrides: Partial<GoalStep> = {}): GoalStep {
	return { id, title: `Step ${id}`, state, changed_at: ago(10), ...overrides };
}

function goal(overrides: Partial<Goal> = {}): Goal {
	return {
		lead_thread_id: 'lead',
		machine: 'kanali',
		text: 'Move sessions to the sessions table.',
		name: 'Sessions migration',
		now: 'Backfill is running.',
		now_at: ago(4),
		steps: [],
		decisions: [],
		thread_ids: ['lead', 'w1', 'w2'],
		created_at: ago(600),
		updated_at: ago(4),
		revision: 3,
		...overrides
	};
}

function approval(id: string, threadId: string, overrides: Partial<PendingApproval> = {}): PendingApproval {
	return {
		id,
		machine: 'kanali',
		thread_id: threadId,
		kind: 'tool_exec',
		reason: '',
		status: 'pending',
		created_at: ago(3),
		...overrides
	};
}

describe('goalTitle', () => {
	it('uses the name the lead gave', () => {
		expect(goalTitle({ name: 'Sessions migration', text: 'anything' })).toBe('Sessions migration');
	});
	it('falls back to the first words of the goal, cut at a word', () => {
		const title = goalTitle({ name: '', text: 'Move every session out of cookies and into the sessions table\nwithout logging anyone out' });
		expect(title.length).toBeLessThanOrEqual(41);
		expect(title.endsWith('…')).toBe(true);
		expect(title.startsWith('Move every session')).toBe(true);
		expect('Move every session out of cookies and into the sessions table').toContain(title.slice(0, -1));
	});
	it('keeps a short goal whole', () => {
		expect(goalTitle({ name: '  ', text: 'Fix the login bug' })).toBe('Fix the login bug');
	});
	it('uses a generated lead title and ignores raw or ASCII-ellipsis prompt excerpts', () => {
		const prompt =
			'Investigate why the left sidebar keeps the old prompt text after the lead thread generates a much cleaner summary title';
		const rawExcerpt =
			'Investigate why the left sidebar keeps the old prompt text after the lead...';
		expect(isPromptDerivedGoalTitle(rawExcerpt, prompt)).toBe(true);
		expect(isUsableGoalLeadTitle(rawExcerpt, prompt)).toBe(false);
		expect(isUsableGoalLeadTitle('New thread', prompt)).toBe(false);
		expect(isUsableGoalLeadTitle('Untitled thread', prompt)).toBe(false);
		expect(goalTitle({ name: '', text: prompt }, 48, rawExcerpt)).toBe(
			'Investigate why the left sidebar keeps the old…'
		);
		expect(goalTitle({ name: '', text: prompt }, 48, 'Fix left sidebar goal titles')).toBe(
			'Fix left sidebar goal titles'
		);
	});
	it('recognizes prompt-derived titles with collapsed whitespace or stripped markdown', () => {
		const spaced = 'Fix   the   sidebar   title\nwith extra details';
		expect(isPromptDerivedGoalTitle('Fix the sidebar title', spaced)).toBe(true);
		expect(isPromptDerivedGoalTitle('Fix the sidebar…', spaced)).toBe(true);
		expect(isPromptDerivedGoalTitle('Refactor auth middleware', '# Refactor auth middleware')).toBe(true);
		expect(isPromptDerivedGoalTitle('Sidebar goal titles', spaced)).toBe(false);
		// A concise generated title that shares opening words with a longer prompt is still usable.
		expect(
			isUsableGoalLeadTitle(
				'Card payments',
				'Card payments are failing on Safari when 3DS redirects back'
			)
		).toBe(true);
	});
});

describe('goalProgress', () => {
	it('counts done steps over all steps', () => {
		const p = goalProgress({ steps: [step('a', 'done'), step('b', 'doing'), step('c', 'todo'), step('d', 'blocked')] });
		expect(p).toMatchObject({ done: 1, total: 4, label: '1/4' });
	});
	it('says nothing before the lead writes steps', () => {
		expect(goalProgress({ steps: [] })).toMatchObject({ total: 0, label: '', spoken: '' });
	});
});

describe('shortAge', () => {
	it('steps through minutes, hours, days and weeks', () => {
		expect(shortAge(ago(0.5), NOW)).toBe('now');
		expect(shortAge(ago(4), NOW)).toBe('4m');
		expect(shortAge(ago(60 * 3), NOW)).toBe('3h');
		expect(shortAge(ago(60 * 24 * 2), NOW)).toBe('2d');
		expect(shortAge(ago(60 * 24 * 21), NOW)).toBe('3w');
	});
	it('turns to a date after ten weeks', () => {
		const out = shortAge('2026-08-03T12:00:00Z', NOW, { locale: 'en-US', timeZone: 'UTC' });
		expect(out).toBe('Aug 3');
		expect(shortAge('2025-08-03T12:00:00Z', NOW, { locale: 'en-US', timeZone: 'UTC' })).toContain('2025');
	});
	it('is empty for a missing or broken time, and never negative', () => {
		expect(shortAge(undefined, NOW)).toBe('');
		expect(shortAge('soon', NOW)).toBe('');
		expect(shortAge(new Date(NOW + 60_000).toISOString(), NOW)).toBe('now');
	});
	it('has a spoken form with the unit in full', () => {
		expect(spokenAge(ago(1), NOW)).toMatch(/^1 minute\b/);
		expect(spokenAge(ago(120), NOW)).toMatch(/^2 hours\b/);
		expect(spokenAge(undefined, NOW)).toBe('');
	});
});

describe('goalThreads', () => {
	it('keeps the goal order, lead first, and skips deleted threads and other machines', () => {
		const threads = [thread('w2'), thread('lead'), thread('w1', { machine: 'other' }), thread('stray')];
		expect(goalThreads(goal(), threads).map((t) => t.id)).toEqual(['lead', 'w2']);
	});
	it('includes the lead when thread_ids leaves it out', () => {
		expect(goalThreads(goal({ thread_ids: ['w1'] }), [thread('w1'), thread('lead')]).map((t) => t.id)).toEqual(['lead', 'w1']);
	});
});

describe('threadFact', () => {
	it('reads each state from the thread', () => {
		expect(threadFact(undefined, []).kind).toBe('gone');
		expect(threadFact(thread('a'), []).kind).toBe('idle');
		expect(threadFact(thread('a', { settled: true, status: 'working' }), []).kind).toBe('settled');
		expect(threadFact(thread('a', { status: 'needs_you' }), []).kind).toBe('waiting');
		expect(threadFact(thread('a', { status: 'error' }), []).kind).toBe('failed');
		expect(threadFact(thread('a', { goal_hold: 'paused' }), []).kind).toBe('paused');
		expect(threadFact(thread('a', { goal_hold: 'reserve' }), []).kind).toBe('kept');
	});
	it('counts an open approval as waiting, and ignores a closed one or another thread', () => {
		expect(threadFact(thread('a', { status: 'working' }), [approval('p', 'a')]).kind).toBe('waiting');
		expect(threadFact(thread('a', { status: 'working' }), [approval('p', 'a', { status: 'granted' })]).kind).toBe('working');
		expect(threadFact(thread('a'), [approval('p', 'b')]).kind).toBe('idle');
	});
	it('says working while a turn that started before a pause still runs', () => {
		const fact = threadFact(thread('a', { status: 'working', goal_hold: 'paused', status_line: ' Running the tests ' }), []);
		expect(fact).toMatchObject({ kind: 'working', line: 'Running the tests' });
	});
});

describe('goalWaiting', () => {
	it('lists open approvals of the goal threads, oldest first', () => {
		const threads = [thread('lead'), thread('w1'), thread('w2'), thread('stray')];
		const approvals = [
			approval('new', 'w2', { created_at: ago(1) }),
			approval('old', 'w1', { created_at: ago(9) }),
			approval('closed', 'w1', { status: 'denied' }),
			approval('elsewhere', 'stray'),
			approval('other-machine', 'w1', { machine: 'other' })
		];
		const w = goalWaiting(goal(), threads, approvals);
		expect(w.approvals.map((a) => a.id)).toEqual(['old', 'new']);
		expect(w.count).toBe(2);
	});
	it('names a thread that asks with no card, and a failed one, once each', () => {
		const threads = [thread('lead'), thread('w1', { status: 'needs_you' }), thread('w2', { status: 'error' })];
		const w = goalWaiting(goal(), threads, [approval('p', 'w1')]);
		expect(w.asking).toEqual([]);
		expect(w.failed.map((t) => t.id)).toEqual(['w2']);
		const bare = goalWaiting(goal(), threads, []);
		expect(bare.asking.map((t) => t.id)).toEqual(['w1']);
		expect(bare.count).toBe(2);
	});
	it('leaves out settled threads', () => {
		const threads = [thread('lead'), thread('w1', { status: 'error', settled: true })];
		expect(goalWaiting(goal(), threads, []).count).toBe(0);
	});
});

describe('goalState', () => {
	const acct = [{ agent: 'claude' as const, windows: [{ window: 'five_hour' as const, used_percent: 81.4, resets_at: '2026-12-22T18:00:00Z' }, { window: 'weekly' as const, used_percent: 40 }] }];
	it('is waiting first, over finished, paused and working', () => {
		const threads = [thread('lead', { status: 'working' }), thread('w1', { status: 'needs_you' })];
		expect(goalState(goal(), threads)).toMatchObject({ kind: 'waiting', label: 'Waiting on you', waiting: 1, working: 1 });
		expect(goalState(goal({ finished_at: ago(1) }), threads).kind).toBe('waiting');
		expect(goalState(goal({ paused_at: ago(1) }), threads).kind).toBe('waiting');
	});
	it('counts an open approval as waiting when it is given', () => {
		const threads = [thread('lead', { status: 'working' })];
		expect(goalState(goal(), threads, [], { approvals: [approval('p', 'lead')] }).kind).toBe('waiting');
		expect(goalState(goal(), threads, [], { approvals: [approval('p', 'elsewhere')] }).kind).toBe('working');
	});
	it('is finished when the lead said so, whatever else runs', () => {
		expect(goalState(goal({ finished_at: ago(1) }), [thread('lead', { status: 'working' })])).toMatchObject({ kind: 'finished', label: 'Finished' });
	});
	it('is paused, and says how many turns still finish', () => {
		const threads = [thread('lead', { goal_hold: 'paused' }), thread('w1', { status: 'working' }), thread('w2', { status: 'working', goal_hold: 'paused' })];
		expect(goalState(goal({ paused_at: ago(1) }), threads)).toMatchObject({ kind: 'paused', finishing: 2, label: 'Paused, 2 turns finishing' });
		expect(goalState(goal({ paused_at: ago(1) }), [thread('lead'), thread('w1', { status: 'working' })]).label).toBe('Paused, 1 turn finishing');
		expect(goalState(goal({ paused_at: ago(1) }), [thread('lead')])).toMatchObject({ label: 'Paused', finishing: 0 });
	});
	it('is held only when nothing runs, and names the line and the account', () => {
		const threads = [thread('lead', { goal_hold: 'reserve' }), thread('w1')];
		const s = goalState(goal(), threads, acct, { reserve: 20 });
		expect(s).toMatchObject({ kind: 'held', label: 'Held at 80%', held: 1 });
		expect(s.heldBy).toMatchObject({ by: 'reserve', agent: 'claude', usedPercent: 81, opensAt: '2026-12-22T18:00:00Z' });
		expect(goalState(goal(), threads, acct).label).toBe('Held');
		const running = goalState(goal(), [...threads, thread('w2', { status: 'working' })], acct, { reserve: 20 });
		expect(running).toMatchObject({ kind: 'working', held: 1 });
		expect(running.heldBy?.by).toBe('reserve');
	});
	it('reads the limit that covers the held model, and not another model\'s', () => {
		const own = [{ agent: 'claude' as const, windows: [{ window: 'model' as const, model: 'fable', used_percent: 99 }, { window: 'weekly' as const, used_percent: 72 }] }];
		const held = (model: string) => goalState(goal(), [thread('lead', { goal_hold: 'reserve', model })], own, { reserve: 30 }).heldBy?.usedPercent;
		expect(held('claude-sonnet-5-6')).toBe(72);
		expect(held('claude-fable-5-2')).toBe(99);
	});
	it('is held at a usage limit too, with the time the limit gives', () => {
		const hold = { resets_at: '2026-12-23T01:00:00Z' } as ThreadSummary['hold'];
		const s = goalState(goal(), [thread('lead', { hold })], acct);
		expect(s).toMatchObject({ kind: 'held', label: 'Held at a usage limit' });
		expect(s.heldBy).toMatchObject({ by: 'limit', opensAt: '2026-12-23T01:00:00Z' });
	});
	it('says how many threads work', () => {
		expect(goalState(goal(), [thread('lead', { status: 'working' })]).label).toBe('Working');
		expect(goalState(goal(), [thread('lead', { status: 'working' }), thread('w1', { status: 'working' })]).label).toBe('2 threads working');
	});
	it('is failed only when nothing runs', () => {
		const threads = [thread('lead'), thread('w1', { status: 'error' })];
		expect(goalState(goal(), threads)).toMatchObject({ kind: 'failed', label: 'Stopped on an error' });
		expect(goalState(goal(), [...threads, thread('w2', { status: 'working' })])).toMatchObject({ kind: 'working', failed: 1 });
	});
	it('is idle when nothing runs and nothing waits', () => {
		expect(goalState(goal(), [thread('lead'), thread('w1')])).toMatchObject({ kind: 'idle', label: 'Nothing is running' });
		expect(goalState(goal(), [])).toMatchObject({ kind: 'idle', attention: false });
	});
	it('ignores threads marked done', () => {
		expect(goalState(goal(), [thread('lead'), thread('w1', { status: 'error', settled: true })]).kind).toBe('idle');
	});
});

describe('goalState, fix round 2', () => {
	const open = [step('a', 'done', { proof: 'a.md' }), step('b', 'doing'), step('c', 'todo')];
	it('tells paused and waiting together, and stays waiting', () => {
		const s = goalState(goal({ paused_at: ago(1), steps: open }), [thread('lead'), thread('w1', { status: 'needs_you' })]);
		expect(s).toMatchObject({ kind: 'waiting', label: 'Paused, waiting on you', paused: true, attention: true });
		expect(goalState(goal({ steps: open }), [thread('lead'), thread('w1', { status: 'needs_you' })])).toMatchObject({ label: 'Waiting on you', paused: false });
		expect(goalState(goal({ paused_at: ago(1), steps: open }), [thread('lead')])).toMatchObject({ kind: 'paused', paused: true, attention: false });
	});
	it('calls a goal with work left and nothing running stalled: idle, and needing the person', () => {
		expect(goalState(goal({ steps: open }), [thread('lead'), thread('w1')])).toMatchObject({ kind: 'idle', label: 'Nothing is running', attention: true });
		expect(goalState(goal({ steps: [] }), [thread('lead')])).toMatchObject({ kind: 'idle', attention: true });
		const allDone = [step('a', 'done', { proof: 'a.md' })];
		expect(goalState(goal({ steps: allDone }), [thread('lead')])).toMatchObject({ kind: 'idle', attention: false });
	});
	it('tells a blocked step: beside working, and alone when nothing runs', () => {
		const steps = [...open, step('d', 'blocked'), step('e', 'blocked')];
		expect(goalState(goal({ steps }), [thread('lead', { status: 'working' })])).toMatchObject({
			kind: 'working',
			label: 'Working, 2 steps blocked',
			blocked: 2,
			attention: false
		});
		expect(goalState(goal({ steps: [...open, step('d', 'blocked')] }), [thread('lead', { status: 'working' }), thread('w1', { status: 'working' })]).label).toBe(
			'2 threads working, 1 step blocked'
		);
		expect(goalState(goal({ steps: [...open, step('d', 'blocked')] }), [thread('lead')])).toMatchObject({ kind: 'blocked', label: '1 step blocked', attention: true });
		expect(goalState(goal({ steps }), [thread('lead'), thread('w1', { status: 'error' })]).kind).toBe('failed');
	});
	it('closes a goal whose lead is done before it finished', () => {
		const threads = [thread('lead', { settled: true }), thread('w1', { status: 'working' })];
		expect(goalState(goal({ steps: open }), threads)).toMatchObject({ kind: 'closed', label: 'Closed at 1/3', leadOpen: false, attention: false });
		expect(goalState(goal({ steps: [] }), threads).label).toBe('Closed');
		expect(goalState(goal({ steps: open, finished_at: ago(1) }), threads).kind).toBe('finished');
		expect(goalState(goal({ steps: open, paused_at: ago(1) }), threads).kind).toBe('closed');
		expect(goalState(goal({ steps: open }), [thread('w1')]).kind).not.toBe('closed');
	});
	it('marks what needs the person in the waiting colour, and a closed goal not at all', () => {
		expect(goalMark(goalState(goal({ steps: open }), [thread('lead')]))).toBe('waiting');
		expect(goalMark(goalState(goal({ steps: [...open, step('d', 'blocked')] }), [thread('lead')]))).toBe('waiting');
		expect(goalMark(goalState(goal({ steps: open }), [thread('lead', { settled: true })]))).toBe('none');
		expect(goalMark(goalState(goal({ steps: open }), [thread('lead'), thread('w1', { status: 'error' })]))).toBe('failed');
	});
});

describe('goalMark', () => {
	it('follows the state, and marks nothing on an idle goal', () => {
		expect(goalMark(goalState(goal({ paused_at: ago(1) }), [thread('lead'), thread('w1', { status: 'needs_you' })]))).toBe('waiting');
		expect(goalMark(goalState(goal({ paused_at: ago(1) }), [thread('lead')]))).toBe('paused');
		expect(goalMark(goalState(goal({ steps: [step('a', 'done', { proof: 'a.md' })] }), [thread('lead')]))).toBe('none');
	});
});

describe('stepView', () => {
	const threads = [thread('lead'), thread('w1', { status: 'working' }), thread('w2'), thread('w3', { status: 'error' })];
	it('shows a step as working while its thread runs, whatever the lead says', () => {
		expect(stepView(step('a', 'doing', { thread_id: 'w1' }), threads, [], 'kanali').look).toBe('working');
		expect(stepView(step('a', 'todo', { thread_id: 'w1' }), threads, [], 'kanali').look).toBe('working');
		expect(stepView(step('a', 'blocked', { thread_id: 'w1' }), threads, [], 'kanali').look).toBe('working');
	});
	it('shows the fact when the lead says doing and the thread is idle', () => {
		const v = stepView(step('a', 'doing', { thread_id: 'w2' }), threads, [], 'kanali');
		expect(v.look).toBe('stalled');
		expect(v.fact?.kind).toBe('idle');
	});
	it('shows a deleted thread as stalled and gone', () => {
		const v = stepView(step('a', 'doing', { thread_id: 'nope' }), threads, [], 'kanali');
		expect(v).toMatchObject({ look: 'stalled', fact: { kind: 'gone' } });
	});
	it('lets a waiting or failed thread speak over todo, doing and blocked', () => {
		expect(stepView(step('a', 'blocked', { thread_id: 'w3' }), threads, [], 'kanali').look).toBe('failed');
		expect(stepView(step('a', 'todo', { thread_id: 'w2' }), threads, [approval('p', 'w2')], 'kanali').look).toBe('waiting');
	});
	it('keeps the lead word when a step names no thread', () => {
		const v = stepView(step('a', 'doing'), threads, [], 'kanali');
		expect(v.look).toBe('doing');
		expect(v.fact).toBeUndefined();
		expect(stepView(step('a', 'blocked'), threads, [], 'kanali').look).toBe('blocked');
		expect(stepView(step('a', 'todo'), threads, [], 'kanali').look).toBe('todo');
	});
	it('leaves a done step done, with its proof parsed', () => {
		const v = stepView(step('a', 'done', { thread_id: 'w3', proof: '3f7670f0a1' }), threads, [], 'kanali');
		expect(v.look).toBe('done');
		expect(v.proof?.kind).toBe('commit');
	});
	it('does not match a thread of the same id on another machine', () => {
		const v = stepView(step('a', 'doing', { thread_id: 'w1' }), [thread('w1', { status: 'working', machine: 'other' })], [], 'kanali');
		expect(v.fact?.kind).toBe('gone');
	});
});

describe('a report that waits for the lead', () => {
	const queue = [
		{ peer_origin: { from_thread_id: 'w2', from_id: 'x' } },
		{ peer_origin: { from_id: 'w1' } },
		{ peer_origin: { from_thread_id: 'w2' } },
		{}
	];
	it('names each sending thread once, and skips what the person typed', () => {
		expect(reportsWaiting(queue)).toEqual(['w2', 'w1']);
		expect(reportsWaiting(undefined)).toEqual([]);
	});
	it('marks the idle step whose thread sent it, and no other', () => {
		const threads = [thread('lead'), thread('w1', { status: 'working' }), thread('w2'), thread('w3')];
		const from = reportsWaiting(queue);
		expect(stepView(step('a', 'doing', { thread_id: 'w2' }), threads, [], 'kanali', { reportsFrom: from }).reportWaits).toBe(true);
		expect(stepView(step('a', 'doing', { thread_id: 'w1' }), threads, [], 'kanali', { reportsFrom: from }).reportWaits).toBe(false);
		expect(stepView(step('a', 'doing', { thread_id: 'w3' }), threads, [], 'kanali', { reportsFrom: from }).reportWaits).toBe(false);
		expect(stepView(step('a', 'done', { thread_id: 'w2', proof: 'a.md' }), threads, [], 'kanali', { reportsFrom: from }).reportWaits).toBe(false);
	});
});

describe('foldSteps', () => {
	const views = (states: GoalStep['state'][]) => states.map((s, i) => stepView(step(String(i), s), [], [], 'kanali'));
	it('shows a short list whole', () => {
		const rows = foldSteps(views(['done', 'done', 'done', 'done', 'doing']));
		expect(rows.every((r) => r.kind === 'step')).toBe(true);
	});
	it('folds the done steps a long list opens with, and keeps later done steps in place', () => {
		const rows = foldSteps(views(['done', 'done', 'done', 'done', 'done', 'doing', 'done', 'todo', 'todo']));
		expect(rows[0]).toMatchObject({ kind: 'fold' });
		expect(rows[0].kind === 'fold' && rows[0].views.length).toBe(5);
		expect(rows.length).toBe(5);
	});
	it('leaves a step done since the person looked out of the fold', () => {
		const done = (id: string, min: number) => stepView(step(id, 'done', { changed_at: ago(min) }), [], [], 'kanali');
		const list = [...['a', 'b', 'c', 'd'].map((id) => done(id, 600)), done('e', 20), ...views(['doing', 'todo', 'todo'])];
		const rows = foldSteps(list, { seenAt: ago(60) });
		expect(rows[0].kind === 'fold' && rows[0].views.length).toBe(4);
		expect(rows[1].kind === 'step' && rows[1].view.step.id).toBe('e');
	});
	it('opens when asked, and never folds a list that is all done', () => {
		const long = views(['done', 'done', 'done', 'done', 'done', 'doing', 'todo', 'todo', 'todo']);
		expect(foldSteps(long, { open: true }).length).toBe(9);
		const allDone = views(Array.from({ length: 20 }, () => 'done' as const));
		expect(foldSteps(allDone).length).toBe(20);
	});
});

describe('goalOpens', () => {
	const PR = 'https://github.com/acme/app/pull/412';
	it('puts what the lead named first, then the pull requests its done steps carry', () => {
		const steps = [step('a', 'done', { proof: '3f7670f' }), step('b', 'done', { proof: PR }), step('c', 'doing', { proof: `${PR}9` })];
		const opens = goalOpens({ steps, links: [{ label: 'Invoice page', url: 'http://localhost:5173/invoices/1042' }] });
		expect(opens.map((o) => [o.kind, o.href])).toEqual([
			['page', 'http://localhost:5173/invoices/1042'],
			['pr', PR]
		]);
	});
	it('names one address once, and drops what cannot open', () => {
		const links = [
			{ label: 'The pull request', url: PR },
			{ label: 'A script', url: 'javascript:alert(1)' },
			{ label: '', url: 'https://example.com' },
			{ label: 'Nothing', url: 'not a link' }
		];
		const opens = goalOpens({ steps: [step('a', 'done', { proof: PR })], links });
		expect(opens).toEqual([{ kind: 'pr', label: 'The pull request', href: PR }]);
	});
	it('holds three, and keeps the newest pull requests', () => {
		const steps = [1, 2, 3, 4].map((n) => step(String(n), 'done', { proof: `https://github.com/acme/app/pull/${n}` }));
		expect(goalOpens({ steps }).map((o) => o.href.split('/').pop())).toEqual(['2', '3', '4']);
	});
});

describe('isNewlyDone', () => {
	it('is a step done after the person last looked, and nothing on a first look', () => {
		expect(isNewlyDone(step('a', 'done'), ago(30))).toBe(true);
		expect(isNewlyDone(step('a', 'done'), ago(5))).toBe(false);
		expect(isNewlyDone(step('a', 'doing'), ago(30))).toBe(false);
		expect(isNewlyDone(step('a', 'done'), undefined)).toBe(false);
	});
});

describe('parseProof', () => {
	it('reads a bare commit hash', () => {
		expect(parseProof('3f7670f0a1b2')).toMatchObject({ kind: 'commit', label: '3f7670f', sha: '3f7670f0a1b2' });
		expect(parseProof('commit ea20efd90')).toMatchObject({ kind: 'commit', label: 'ea20efd' });
		expect(parseProof('3f7670f').kind).toBe('commit');
	});
	it('opens a commit id that has no digit in it', () => {
		// The daemon keeps a bare id only when the project has that commit.
		expect(parseProof('fdddbfe').kind).toBe('commit');
		expect(parseProof('3f767').kind).toBe('text');
		expect(parseProof('defaced the page').kind).toBe('text');
	});
	it('reads a commit link', () => {
		const p = parseProof('https://github.com/acme/app/commit/3f7670f0a1b2c3d4');
		expect(p).toMatchObject({ kind: 'commit', label: '3f7670f', href: 'https://github.com/acme/app/commit/3f7670f0a1b2c3d4' });
	});
	it('reads a pull request link, and a merge request', () => {
		expect(parseProof('https://github.com/acme/app/pull/412')).toMatchObject({ kind: 'pr', label: '#412', number: 412 });
		expect(parseProof('https://github.com/acme/app/pull/412/files').kind).toBe('pr');
		expect(parseProof('https://gitlab.com/acme/app/-/merge_requests/9')).toMatchObject({ kind: 'pr', label: '!9' });
	});
	it('reads a short pull request, with a link only when the repository is known', () => {
		expect(parseProof('#412')).toMatchObject({ kind: 'pr', label: '#412', href: undefined });
		expect(parseProof('PR #412', { repo: 'acme/app' })).toMatchObject({ kind: 'pr', href: 'https://github.com/acme/app/pull/412' });
		expect(parseProof('acme/app#7')).toMatchObject({ kind: 'pr', href: 'https://github.com/acme/app/pull/7' });
		expect(parseProof('3f7670f0', { repo: 'acme/app' })).toMatchObject({ kind: 'commit', href: 'https://github.com/acme/app/commit/3f7670f0' });
		expect(parseProof('#412', { repo: 'not a repo' }).kind === 'pr' && parseProof('#412', { repo: 'not a repo' })).toMatchObject({ href: undefined });
	});
	it('reads any other address as a URL with a short label', () => {
		const p = parseProof('https://www.staging.example.com/sessions/');
		expect(p).toMatchObject({ kind: 'url', label: 'staging.example.com/sessions', href: 'https://www.staging.example.com/sessions/' });
		const long = parseProof(`https://example.com/${'a'.repeat(120)}`);
		expect(long.label.length).toBeLessThanOrEqual(48);
	});
	it('reads a path, with its lines', () => {
		expect(parseProof('internal/api/sessions.go')).toMatchObject({ kind: 'file', label: 'sessions.go', path: 'internal/api/sessions.go' });
		expect(parseProof('/home/dev/app/README.md:12')).toMatchObject({ kind: 'file', label: 'README.md:12', startLine: 12 });
		expect(parseProof('src/a.ts:10-20')).toMatchObject({ kind: 'file', label: 'a.ts:10-20', startLine: 10, endLine: 20 });
		expect(parseProof('src/a.ts#L10-L20')).toMatchObject({ kind: 'file', path: 'src/a.ts', startLine: 10, endLine: 20 });
		expect(parseProof('migrations/')).toMatchObject({ kind: 'file', label: 'migrations' });
		expect(parseProof('report.md')).toMatchObject({ kind: 'file', path: 'report.md' });
	});
	it('leaves a sentence as text', () => {
		expect(parseProof('Landed on main after review')).toMatchObject({ kind: 'text', label: 'Landed on main after review' });
		expect(parseProof('see https://example.com for more').kind).toBe('text');
		expect(parseProof('http://[bad').kind).toBe('text');
	});
	it('knows which proofs leave the app', () => {
		expect(proofOpensOutside(parseProof('https://example.com/x'))).toBe(true);
		expect(proofOpensOutside(parseProof('https://github.com/acme/app/pull/1'))).toBe(true);
		expect(proofOpensOutside(parseProof('src/a.ts'))).toBe(false);
		expect(proofOpensOutside(parseProof('3f7670f0'))).toBe(false);
	});
});

describe('decisions', () => {
	const decisions: GoalDecision[] = Array.from({ length: 200 }, (_, i) => ({
		id: `d${i}`,
		at: ago(i * 10 + 1),
		what: `Decision ${i}`,
		why: 'Because.'
	}));

	it('counts the ones after the last look, and none on a first look', () => {
		expect(newSinceSeen(decisions, ago(25))).toBe(3);
		expect(newSinceSeen(decisions, undefined)).toBe(0);
		expect(newSinceSeen(decisions, 'broken')).toBe(0);
		expect(newSinceSeen(decisions, ago(0))).toBe(0);
	});
	it('opens on a few, newest first', () => {
		const w = decisionWindow(decisions, undefined);
		expect(w.shown.map((d) => d.id)).toEqual(['d0', 'd1', 'd2', 'd3', 'd4']);
		expect(w).toMatchObject({ fresh: 0, more: 195 });
	});
	it('shows every new one up to a cap', () => {
		expect(decisionWindow(decisions, ago(75))).toMatchObject({ fresh: 8, more: 192 });
		const flood = decisionWindow(decisions, ago(100_000));
		expect(flood.shown.length).toBe(20);
		expect(flood.fresh).toBe(20);
	});
	it('shows more a page at a time, to the end', () => {
		expect(decisionWindow(decisions, undefined, { pages: 1 }).shown.length).toBe(55);
		expect(decisionWindow(decisions, undefined, { pages: 9 })).toMatchObject({ more: 0 });
	});
	it('never counts the person\'s own answer as new', () => {
		const mine = { id: 'y', at: ago(2), what: 'Full balance only', why: 'Part payments?', by: 'you' as const };
		const list = [mine, ...decisions.slice(0, 6)];
		expect(newSinceSeen(list, ago(25))).toBe(3);
		const w = decisionWindow(list, ago(25));
		expect(w.fresh).toBe(3);
		expect(w.shown.filter((d) => isNewDecision(d, ago(25))).map((d) => d.id)).toEqual(['d0', 'd1', 'd2']);
		expect(decisionWindow([mine], ago(25)).fresh).toBe(0);
	});
	it('sorts what arrives out of order', () => {
		const w = decisionWindow([decisions[3], decisions[0], decisions[1]], undefined);
		expect(w.shown.map((d) => d.id)).toEqual(['d0', 'd1', 'd3']);
	});
});

describe('goal seen', () => {
	function memory(): Storage {
		const data = new Map<string, string>();
		return {
			getItem: (k: string) => data.get(k) ?? null,
			setItem: (k: string, v: string) => void data.set(k, v),
			removeItem: (k: string) => void data.delete(k),
			clear: () => data.clear(),
			key: () => null,
			length: 0
		};
	}
	it('remembers one time per goal', () => {
		const s = memory();
		expect(readGoalSeen(s, goal())).toBeUndefined();
		writeGoalSeen(s, goal(), ago(5));
		writeGoalSeen(s, goal({ lead_thread_id: 'other' }), ago(1));
		expect(readGoalSeen(s, goal())).toBe(ago(5));
		expect(readGoalSeen(s, goal({ machine: 'elsewhere' }))).toBeUndefined();
	});
	it('survives a broken store and no store', () => {
		const s = memory();
		s.setItem('repose.ws.goalSeen.v1', '[1,2');
		expect(readGoalSeen(s, goal())).toBeUndefined();
		writeGoalSeen(s, goal(), ago(2));
		expect(readGoalSeen(s, goal())).toBe(ago(2));
		expect(readGoalSeen(undefined, goal())).toBeUndefined();
		expect(() => writeGoalSeen(undefined, goal(), ago(1))).not.toThrow();
	});
	it('drops the oldest entries past its cap', () => {
		const s = memory();
		for (let i = 0; i < 210; i++) writeGoalSeen(s, goal({ lead_thread_id: `g${i}` }), ago(1000 - i));
		expect(readGoalSeen(s, goal({ lead_thread_id: 'g0' }))).toBeUndefined();
		expect(readGoalSeen(s, goal({ lead_thread_id: 'g209' }))).toBeDefined();
	});
});

describe('reserve and accounts', () => {
	it('reads an unknown reserve as off', () => {
		expect(normalizeReserve(20)).toBe(20);
		expect(normalizeReserve(undefined)).toBe(0);
		expect(normalizeReserve(25)).toBe(0);
	});
	it('lists each agent once across goals', () => {
		const threads = [thread('lead'), thread('w1', { agent: 'codex', model: 'gpt-5' }), thread('w2'), thread('x', { agent: 'gemini' })];
		expect(goalAgents([goal()], threads)).toEqual([
			{ agent: 'claude', model: 'claude-opus-5' },
			{ agent: 'codex', model: 'gpt-5' }
		]);
	});
});

describe('inlineParts', () => {
	it('leaves a plain sentence as one run of text', () => {
		expect(inlineParts('Two workers started.')).toEqual([{ kind: 'text', text: 'Two workers started.' }]);
		expect(inlineParts('')).toEqual([]);
	});
	it('reads inline code', () => {
		expect(inlineParts('`e2e` runs in 6m41s')).toEqual([
			{ kind: 'code', text: 'e2e' },
			{ kind: 'text', text: ' runs in 6m41s' }
		]);
	});
	it('links a bare address and keeps the closing punctuation in the sentence', () => {
		const parts = inlineParts('The pull request is open: https://github.com/acme/app/pull/402.');
		expect(parts[1]).toEqual({ kind: 'link', text: '#402', href: 'https://github.com/acme/app/pull/402' });
		expect(parts[2]).toEqual({ kind: 'text', text: '.' });
		const bracket = inlineParts('(see https://example.com/a)');
		expect(bracket[1]).toMatchObject({ kind: 'link', href: 'https://example.com/a' });
		expect(bracket[2]).toEqual({ kind: 'text', text: ')' });
	});
	it('reads a labelled link, and only over http', () => {
		expect(inlineParts('See [the runbook](https://example.com/run).')[1]).toEqual({
			kind: 'link',
			text: 'the runbook',
			href: 'https://example.com/run'
		});
		expect(inlineParts('[x](javascript:alert(1))').every((p) => p.kind === 'text')).toBe(true);
		expect(inlineParts('javascript:alert(1) file:///etc/passwd').every((p) => p.kind === 'text')).toBe(true);
	});
	it('does not read code inside as a link', () => {
		expect(inlineParts('run `curl https://example.com`')).toEqual([
			{ kind: 'text', text: 'run ' },
			{ kind: 'code', text: 'curl https://example.com' }
		]);
	});
});

describe('patchLines', () => {
	const patch = [
		'diff --git a/internal/pay/pay.go b/internal/pay/pay.go',
		'index 1a2b3c4..5d6e7f8 100644',
		'--- a/internal/pay/pay.go',
		'+++ b/internal/pay/pay.go',
		'@@ -1,3 +1,4 @@',
		' package pay',
		'-var cents = 1.0',
		'+var cents int64 = 1',
		'+// integer cents',
		'diff --git a/logo.png b/logo.png',
		'Binary files a/logo.png and b/logo.png differ',
		''
	].join('\n');
	it('names each file once and drops the plumbing lines', () => {
		const { lines, cut } = patchLines(patch);
		expect(cut).toBe(false);
		expect(lines.map((l) => l.kind)).toEqual(['file', 'hunk', 'context', 'del', 'add', 'add', 'file', 'meta']);
		expect(lines[0].text).toBe('internal/pay/pay.go');
		expect(lines[6].text).toBe('logo.png');
	});
	it('says when it cut a long patch', () => {
		const long = patchLines(Array.from({ length: 50 }, (_, i) => `+line ${i}`).join('\n'), 10);
		expect(long.lines.length).toBe(10);
		expect(long.cut).toBe(true);
	});
	it('reads an empty patch as no lines', () => {
		expect(patchLines('')).toEqual({ lines: [], cut: false });
	});
});

describe('a delegated child of a goal’s thread (I-2645)', () => {
	// The child is hidden from the rail and its approval reaches the app under its own
	// id (the machine's list), its parent's id (the parent's thread), or both.
	const child = (over: Partial<ThreadSummary> = {}) =>
		thread('kid', { is_subagent: true, parent_thread_id: 'w1', ...over });
	const g = () => goal({ thread_ids: ['lead', 'w1', 'kid'] });

	it('counts for the goal’s state while it works or waits', () => {
		expect(goalState(g(), [thread('lead'), thread('w1'), child({ status: 'working' })]).kind).toBe('working');
		expect(goalState(g(), [thread('lead'), thread('w1'), child({ status: 'needs_you' })]).kind).toBe('waiting');
	});

	it('is one thing waiting, however its question arrives', () => {
		const threads = [thread('lead'), thread('w1', { status: 'needs_you' }), child({ status: 'needs_you' })];
		const own = approval('a1', 'kid');
		const bubbled = approval('a1', 'w1', { subagent_thread_id: 'kid' });
		for (const approvals of [[own], [bubbled], [own, bubbled], []]) {
			expect(goalState(g(), threads, [], { approvals }).waiting).toBe(1);
			expect(goalWaiting(g(), threads, approvals).count).toBe(1);
		}
		expect(goalWaiting(g(), threads, [own, bubbled]).approvals).toHaveLength(1);
		// A parent that asks something of its own still counts beside a child that works.
		const busy = [thread('lead'), thread('w1', { status: 'needs_you' }), child({ status: 'working' })];
		expect(goalState(g(), busy).waiting).toBe(1);
		expect(goalWaiting(g(), busy, []).asking.map((t) => t.id)).toEqual(['w1']);
	});

	it('ignores parent-managed subagent tool approvals (I-3050)', () => {
		const threads = [thread('lead'), thread('w1', { status: 'working' }), child({ status: 'working' })];
		const parentOwned = approval('a-pm', 'kid', {
			kind: 'tool_exec',
			parent_managed: true,
			approver_thread_id: 'w1'
		});
		expect(goalState(g(), threads, [], { approvals: [parentOwned] }).kind).toBe('working');
		expect(goalWaiting(g(), threads, [parentOwned]).count).toBe(0);
	});
});

describe('non-code verification proofs, repo inference, and attention sort', () => {
	it('parses verified, report, and decision proofs without treating them as files', () => {
		expect(parseProof('verified: all 42 tests passed')).toEqual({
			kind: 'verified',
			tag: 'verified',
			label: 'Verified',
			detail: 'all 42 tests passed'
		});
		expect(parseProof('report: benchmark summary in notes')).toMatchObject({
			kind: 'verified',
			tag: 'report',
			label: 'Report',
			detail: 'benchmark summary in notes'
		});
		expect(parseProof('decision: keep SQLite for local mode')).toMatchObject({
			kind: 'verified',
			tag: 'decision',
			label: 'Decision',
			detail: 'keep SQLite for local mode'
		});
		expect(proofOpensOutside(parseProof('verified: checked'))).toBe(false);
	});

	it('resolves bare PR proofs in stepView and goalOpens when repo is supplied', () => {
		const prStep = step('p', 'done', { proof: '#412' });
		const view = stepView(prStep, [], [], 'kanali', { repo: 'acme/app' });
		expect(view.proof).toEqual({
			kind: 'pr',
			label: '#412',
			number: 412,
			href: 'https://github.com/acme/app/pull/412'
		});
		const opens = goalOpens({ steps: [prStep] }, 3, { repo: 'acme/app' });
		expect(opens).toEqual([
			{ kind: 'pr', label: 'Pull request #412', href: 'https://github.com/acme/app/pull/412' }
		]);
	});

	it('infers GitHub repo slug from explicit option, PR URLs, or default_repo', () => {
		const g = goal({ steps: [step('a', 'done', { proof: '#412' })] });
		expect(inferGoalRepo(g, [], { repo: 'Heracraft/repose' })).toBe('Heracraft/repose');
		expect(
			inferGoalRepo(g, [thread('w1', { pr_url: 'https://github.com/acme/web/pull/9' })])
		).toBe('acme/web');
		expect(inferGoalRepo(g, [], { defaultRepo: '/home/dev/kanali' })).toBeUndefined();
		expect(inferGoalRepo(g, [], { defaultRepo: 'acme/api' })).toBe('acme/api');
	});

	it('ranks open goals attention-first', () => {
		const waiting = goalState(goal(), [thread('lead', { status: 'needs_you' })]);
		const failed = goalState(goal(), [thread('lead', { status: 'error' })]);
		const blocked = goalState(goal({ steps: [step('b', 'blocked')] }), [thread('lead')]);
		const stalled = goalState(goal({ steps: [step('a', 'doing')] }), [thread('lead')]);
		const working = goalState(goal(), [thread('lead', { status: 'working' })]);
		const paused = goalState(goal({ paused_at: ago(1) }), [thread('lead')]);
		const ranks = [waiting, failed, blocked, stalled, working, paused].map(goalSortRank);
		expect(ranks).toEqual([...ranks].sort((a, b) => a - b));
		expect(new Set(ranks).size).toBe(6);
	});

	it('trusts daemon GoalRuntime over stale or missing client worker summaries (I-2768)', () => {
		const splitBrainGoal = goal({
			thread_ids: ['lead', 'w1', 'w2'],
			steps: [
				step('Build menus', 'doing', { thread_id: 'w1' }),
				step('Verify keyboard nav', 'doing', { thread_id: 'w2' })
			],
			runtime: {
				phase: 'running',
				working_count: 2,
				waiting_count: 0,
				failed_count: 0,
				held_count: 0,
				queued_count: 0,
				blocked_count: 0,
				draining_count: 0,
				lead_open: true,
				leases: [
					{ thread_id: 'w1', title: 'Menu builder', kind: 'execution', status_line: 'Editing LeftRail' },
					{ thread_id: 'w2', title: 'Keynav builder', kind: 'execution', status_line: 'Running tests' }
				],
				wave: {
					id: 'wv-1',
					label: 'Builders',
					wait_for: ['w1', 'w2'],
					done_ids: ['w1'],
					created_at: ago(1)
				},
				state_rev: 4
			}
		});
		// Client only knows about the idle lead — both workers are missing from threads[]!
		const st = goalState(splitBrainGoal, [thread('lead', { status: 'idle' })]);
		expect(st.kind).toBe('working');
		expect(st.attention).toBe(false);
		expect(st.label).toBe('Working · Wave 1/2');
		expect(goalMark(st)).toBe('working');

		// Step view falls back to runtime leases so neither step flashes amber stalled.
		const v1 = stepView(splitBrainGoal.steps[0], [thread('lead')], [], 'kanali', {
			runtime: splitBrainGoal.runtime
		});
		expect(v1.look).toBe('working');
		expect(v1.fact?.line).toBe('Editing LeftRail');
	});

	it('models draining distinctly from paused and stalled via GoalRuntime (I-2768)', () => {
		const drainingGoal = goal({
			paused_at: ago(1),
			runtime: {
				phase: 'draining',
				working_count: 2,
				waiting_count: 0,
				failed_count: 0,
				held_count: 0,
				queued_count: 0,
				blocked_count: 0,
				draining_count: 2,
				held_by: 'paused',
				lead_open: true,
				leases: [],
				state_rev: 2
			}
		});
		const draining = goalState(drainingGoal, []);
		expect(draining).toMatchObject({
			kind: 'draining',
			label: 'Draining, 2 turns finishing',
			finishing: 2,
			paused: true,
			attention: false
		});
		expect(goalMark(draining)).toBe('paused');

		const stalledGoal = goal({
			steps: [step('Finish tests', 'doing')],
			runtime: {
				phase: 'needs_attention',
				attention_reason: 'stalled',
				working_count: 0,
				waiting_count: 0,
				failed_count: 0,
				held_count: 0,
				queued_count: 0,
				blocked_count: 0,
				draining_count: 0,
				lead_open: true,
				leases: [],
				state_rev: 3
			}
		});
		const stalled = goalState(stalledGoal, [thread('lead')]);
		expect(stalled).toMatchObject({ kind: 'idle', label: 'Stalled', attention: true });
		expect(goalMark(stalled)).toBe('waiting');
	});
});
