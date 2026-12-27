import { beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: 'https://api.repose.test/v1', PUBLIC_WORKSPACE_MODE: 'local' }
}));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt-test-token') }));

import {
	assignThreadToGroup,
	createGroup,
	defaultSidebarOrgState,
	findGoalGroup,
	finishedGoalGroupIds,
	foldGoalRows,
	goalForGroup,
	goalGroupId,
	goalGroupName,
	MAX_GROUPS,
	makeThreadKey,
	MAX_GROUP_NAME_CHARS,
	renameGroup,
	resolveThreadStatus,
	syncGoalsIntoGroups,
	ungroupGroup,
	type GoalRailMemory
} from './sidebarOrg';
import { goalsClient, goalSupersedes } from './goalsClient.svelte';
import * as api from './api';
import type { Goal, ThreadSummary } from './types';

function goal(over: Partial<Goal> = {}): Goal {
	return {
		lead_thread_id: 'lead',
		machine: 'm1',
		text: 'Move session storage to the sessions table without logging anyone out',
		name: '',
		now: '',
		steps: [],
		decisions: [],
		thread_ids: ['lead'],
		created_at: '2026-12-22T10:00:00Z',
		updated_at: '2026-12-22T10:00:00Z',
		revision: 1,
		...over
	};
}

function thread(id: string, over: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id,
		machine: 'm1',
		title: id,
		status: 'idle',
		pinned: false,
		settled: false,
		updated_at: '2026-12-22T10:00:00Z',
		...over
	} as ThreadSummary;
}

const key = (id: string) => makeThreadKey('m1', id);

describe('a goal and its group', () => {
	it('names a new group from the goal, within the group name limit', () => {
		const name = goalGroupName(goal().text);
		expect(name.length).toBeGreaterThan(0);
		expect(name.length).toBeLessThanOrEqual(MAX_GROUP_NAME_CHARS);
		expect(goal().text.startsWith(name.replace(/…$/, ''))).toBe(true);
		expect(goalGroupName('Fix it.\nSecond line')).toBe('Fix it');
	});

	it('makes one group for a goal and never a second', () => {
		const first = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		expect(first.state.groups).toHaveLength(1);
		expect(first.createdGroupIds).toEqual([first.state.groups[0].id]);
		expect(findGoalGroup(first.state.groups, goal())?.threadKeys).toEqual([key('lead')]);

		// The person ungroups it: the goal stays, and no group comes back.
		const ungrouped = ungroupGroup(first.state, first.state.groups[0].id);
		const again = syncGoalsIntoGroups(ungrouped, [goal()], first.memory);
		expect(again.state.groups).toHaveLength(0);
	});

	it('makes no group while the caller says the lead is not an open thread', () => {
		const out = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {}, { canCreate: () => false });
		expect(out.state.groups).toHaveLength(0);
		expect(out.memory).toEqual({});
	});

	it('puts a new worker in the group once, and leaves it out after the person moved it', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const withWorker = goal({ thread_ids: ['lead', 'w1'], revision: 2 });
		const joined = syncGoalsIntoGroups(start.state, [withWorker], start.memory);
		const group = joined.state.groups[0];
		expect(group.threadKeys).toEqual([key('lead'), key('w1')]);

		const movedOut = assignThreadToGroup(joined.state, key('w1'), null);
		const later = syncGoalsIntoGroups(
			movedOut,
			[goal({ thread_ids: ['lead', 'w1', 'w2'], revision: 3 })],
			joined.memory
		);
		expect(later.state.groups[0].threadKeys).toEqual([key('lead'), key('w2')]);
	});

	it('leaves a worker in the group the person put it in', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const other = createGroup(start.state, 'Mine', [key('w1')]);
		const out = syncGoalsIntoGroups(
			other.state,
			[goal({ thread_ids: ['lead', 'w1'] })],
			start.memory
		);
		expect(findGoalGroup(out.state.groups, goal())?.threadKeys).toEqual([key('lead')]);
		expect(out.state.groups.find((g) => g.name === 'Mine')?.threadKeys).toEqual([key('w1')]);
	});

	it('waits for a worker the rail does not hold yet', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const g = goal({ thread_ids: ['lead', 'w1'] });
		const before = syncGoalsIntoGroups(start.state, [g], start.memory, { threadCreatedMs: () => undefined });
		expect(before.state.groups[0].threadKeys).toEqual([key('lead')]);
		const after = syncGoalsIntoGroups(before.state, [g], before.memory, { threadCreatedMs: () => Date.now() });
		expect(after.state.groups[0].threadKeys).toEqual([key('lead'), key('w1')]);
	});

	it('joins only a new thread: young, or made after the group last changed', () => {
		const t0 = Date.parse('2026-12-22T10:00:00Z');
		const hour = 3_600_000;
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {}, { nowMs: t0 });
		const g = goal({ thread_ids: ['lead', 'night', 'old'] });
		// The browser slept. `night` was made after the group's last change; nobody can have moved it.
		// `old` was made before another browser last touched the group: it may have been moved out there.
		const touched = {
			...start.state,
			groups: start.state.groups.map((x) => ({ ...x, updatedAt: new Date(t0 + 2 * hour).toISOString() }))
		};
		const created: Record<string, number> = {
			[key('lead')]: t0,
			[key('night')]: t0 + 3 * hour,
			[key('old')]: t0 + hour
		};
		const woke = syncGoalsIntoGroups(touched, [g], start.memory, {
			nowMs: t0 + 9 * hour,
			threadCreatedMs: (k) => created[k]
		});
		expect(woke.state.groups[0].threadKeys).toEqual([key('lead'), key('night')]);
		// `old` is not asked about again.
		const again = syncGoalsIntoGroups(woke.state, [g], woke.memory, {
			nowMs: t0 + 9 * hour,
			threadCreatedMs: (k) => created[k]
		});
		expect(again.state.groups[0].threadKeys).toEqual([key('lead'), key('night')]);
	});

	it('gives two browsers one group for one goal', () => {
		const a = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const b = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		expect(a.state.groups[0].id).toBe(b.state.groups[0].id);
		expect(a.state.groups[0].id).toBe(goalGroupId('m1', 'lead'));
		expect(goalGroupId('m1', 'lead')).not.toBe(goalGroupId('m1', 'lead2'));
		expect(goalGroupId('m1', 'a-very-long-thread-id-0123456789-0123456789-0123456789').length).toBeLessThanOrEqual(64);
	});

	it('puts the lead back in the group another browser made for it', () => {
		const made = createGroup(defaultSidebarOrgState(), 'Theirs', [], Date.now(), goalGroupId('m1', 'lead'));
		const out = syncGoalsIntoGroups(made.state, [goal()], {});
		expect(out.state.groups).toHaveLength(1);
		expect(out.state.groups[0].threadKeys).toEqual([key('lead')]);
		expect(out.noGroupFor).toEqual([]);
	});

	it('exempts auto-managed goal groups from the MAX_GROUPS user budget (UX-24)', () => {
		let state = defaultSidebarOrgState();
		for (let i = 0; i < MAX_GROUPS; i += 1) state = createGroup(state, `g${i}`).state;
		const out = syncGoalsIntoGroups(state, [goal()], {});
		expect(out.state.groups).toHaveLength(MAX_GROUPS + 1);
		expect(out.noGroupFor).toEqual([]);
		expect(findGoalGroup(out.state.groups, goal())?.id).toBe(goalGroupId('m1', 'lead'));

		// Goal groups do not consume user MAX_GROUPS slots either.
		const goalsOnly = defaultSidebarOrgState();
		const manyGoals = Array.from({ length: MAX_GROUPS + 5 }, (_, i) =>
			goal({ lead_thread_id: `lead-${i}`, thread_ids: [`lead-${i}`] })
		);
		const syncedMany = syncGoalsIntoGroups(goalsOnly, manyGoals, {});
		expect(syncedMany.state.groups).toHaveLength(MAX_GROUPS + 5);
		const userGroup = createGroup(syncedMany.state, 'My personal group');
		expect(userGroup.group?.name).toBe('My personal group');
	});

	it('prunes settled finished auto-named goal groups and recreates on reopen while keeping renamed ones (UX-24)', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		expect(start.state.groups).toHaveLength(1);

		// While an open thread remains, keep the finished goal's group.
		const finished = goal({ finished_at: '2026-12-22T12:00:00Z' });
		const stillOpen = syncGoalsIntoGroups(start.state, [finished], start.memory, {
			isOpenThread: (k) => k === key('lead')
		});
		expect(stillOpen.state.groups).toHaveLength(1);

		// Once all threads are settled, prune the auto-named goal group.
		const pruned = syncGoalsIntoGroups(stillOpen.state, [finished], stillOpen.memory, {
			isOpenThread: () => false
		});
		expect(pruned.state.groups).toHaveLength(0);

		// If the lead thread is reopened later, recreate the group on demand.
		const reopened = syncGoalsIntoGroups(pruned.state, [finished], pruned.memory, {
			isOpenThread: (k) => k === key('lead')
		});
		expect(reopened.state.groups).toHaveLength(1);

		// A user-renamed group is never auto-pruned even when finished and settled.
		const custom = renameGroup(reopened.state, reopened.state.groups[0].id, 'Keep forever');
		const kept = syncGoalsIntoGroups(custom, [finished], reopened.memory, {
			isOpenThread: () => false
		});
		expect(kept.state.groups).toHaveLength(1);
		expect(kept.state.groups[0].name).toBe('Keep forever');
	});

	it('marks a name that was cut', () => {
		const name = goalGroupName('Move invoice PDF generation off the request path into a background queue');
		expect(name.endsWith('…')).toBe(true);
		expect(goalGroupName('Fix the importer').endsWith('…')).toBe(false);
	});

	it('takes the lead’s name until the person renames the group', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const named = syncGoalsIntoGroups(start.state, [goal({ name: 'Sessions migration' })], start.memory);
		expect(named.state.groups[0].name).toBe('Sessions migration');

		const again = syncGoalsIntoGroups(named.state, [goal({ name: 'Sessions table' })], named.memory);
		expect(again.state.groups[0].name).toBe('Sessions table');

		const renamed = renameGroup(again.state, again.state.groups[0].id, 'My name for it');
		const kept = syncGoalsIntoGroups(renamed, [goal({ name: 'Another name' })], again.memory);
		expect(kept.state.groups[0].name).toBe('My name for it');
	});

	it('renames a group another browser made, from the goal’s first words alone', () => {
		const made = createGroup(defaultSidebarOrgState(), goalGroupName(goal().text), [key('lead')]);
		const out = syncGoalsIntoGroups(made.state, [goal({ name: 'Sessions migration' })], {});
		expect(out.state.groups[0].name).toBe('Sessions migration');
	});

	it('keeps the name of a group the person gave a goal', () => {
		const made = createGroup(defaultSidebarOrgState(), 'Billing', [key('lead')]);
		const memory: GoalRailMemory = { [key('lead')]: { grouped: true, joined: [key('lead')] } };
		const out = syncGoalsIntoGroups(made.state, [goal({ name: 'Invoices' })], memory);
		expect(out.state.groups[0].name).toBe('Billing');
	});

	it('updates an auto-named group when the lead thread generates a title, then follows goal.name', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		expect(start.state.groups[0].name).toBe(goalGroupName(goal().text));

		const generated = syncGoalsIntoGroups(start.state, [goal()], start.memory, {
			leadTitle: () => 'Sessions table migration'
		});
		expect(generated.state.groups[0].name).toBe('Sessions table migration');

		const named = syncGoalsIntoGroups(
			generated.state,
			[goal({ name: 'Zero-downtime sessions' })],
			generated.memory,
			{ leadTitle: () => 'Sessions table migration' }
		);
		expect(named.state.groups[0].name).toBe('Zero-downtime sessions');

		// A fresh browser with no local memory still recognizes a synced auto-name and keeps following updates.
		const freshBrowser = syncGoalsIntoGroups(
			named.state,
			[goal({ name: 'Zero-downtime sessions' })],
			{},
			{ leadTitle: () => 'Sessions table migration' }
		);
		expect(freshBrowser.memory[key('lead')]?.userNamed).toBeUndefined();
		const later = syncGoalsIntoGroups(
			freshBrowser.state,
			[goal({ name: 'Sessions migration v2' })],
			freshBrowser.memory,
			{ leadTitle: () => 'Sessions table migration' }
		);
		expect(later.state.groups[0].name).toBe('Sessions migration v2');
	});

	it('forgets a goal that is gone, on machines whose list was read', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const away = syncGoalsIntoGroups(start.state, [], start.memory, { liveMachines: new Set(['m2']) });
		expect(Object.keys(away.memory)).toHaveLength(1);
		// Its threads stay, so the group it was given stays with them.
		const gone = syncGoalsIntoGroups(start.state, [], start.memory, { liveMachines: new Set(['m1']) });
		expect(gone.state.groups).toHaveLength(1);
		// Once the threads are gone too, the group this browser made and named goes.
		const empty = {
			...gone.state,
			groups: gone.state.groups.map((x) => ({ ...x, threadKeys: [] }))
		};
		const cleared = syncGoalsIntoGroups(empty, [], gone.memory, { liveMachines: new Set(['m1']) });
		expect(cleared.state.groups).toHaveLength(0);
		expect(cleared.memory).toEqual({});
	});

	it('keeps an empty group the person renamed', () => {
		const start = syncGoalsIntoGroups(defaultSidebarOrgState(), [goal()], {});
		const renamed = renameGroup(start.state, start.state.groups[0].id, 'Mine now');
		const empty = { ...renamed, groups: renamed.groups.map((x) => ({ ...x, threadKeys: [] })) };
		const out = syncGoalsIntoGroups(empty, [], start.memory, { liveMachines: new Set(['m1']) });
		expect(out.state.groups).toHaveLength(1);
		expect(out.memory).toEqual({});
	});

	it('gives a group with two leads the goal of the lead listed first', () => {
		const made = createGroup(defaultSidebarOrgState(), 'Two', [key('b'), key('a')]);
		const a = goal({ lead_thread_id: 'a' });
		const b = goal({ lead_thread_id: 'b' });
		expect(goalForGroup(made.group!, [a, b])).toBe(b);
		expect(goalForGroup(made.group!, [])).toBeUndefined();
	});
});

describe('a goal group’s rows', () => {
	const quiet = (t: ThreadSummary) => t.status === 'idle';

	it('puts the lead first and folds the workers with nothing going on', () => {
		const rows = [
			thread('w1'),
			thread('w2', { status: 'working' }),
			thread('lead'),
			thread('w3'),
			thread('w4')
		];
		const out = foldGoalRows(rows, key('lead'), { isQuiet: quiet });
		expect(out.rows.map((t) => t.id)).toEqual(['w2']);
		expect(out.folded.map((t) => t.id)).toEqual(['w1', 'w3', 'w4']);
	});

	it('never folds the open thread, a pinned one or a held one, and gives the lead no row', () => {
		const rows = [
			thread('lead'),
			thread('open'),
			thread('pin', { pinned: true }),
			thread('held', { goal_hold: 'paused' }),
			thread('w1'),
			thread('w2')
		];
		const out = foldGoalRows(rows, key('lead'), { isQuiet: quiet, activeThreadKey: key('open') });
		expect(out.rows.map((t) => t.id)).toEqual(['open', 'pin', 'held']);
		expect(out.folded.map((t) => t.id)).toEqual(['w1', 'w2']);
	});

	it('leaves a single quiet worker as a row', () => {
		const out = foldGoalRows([thread('lead'), thread('w1')], key('lead'), { isQuiet: quiet });
		expect(out.rows.map((t) => t.id)).toEqual(['w1']);
		expect(out.folded).toEqual([]);
	});
});

describe('the goals a machine sends', () => {
	beforeEach(() => {
		goalsClient.reset();
		vi.restoreAllMocks();
	});

	it('drops an older revision and takes a newer one', () => {
		expect(goalSupersedes(goal({ revision: 4 }), goal({ revision: 3 }))).toBe(false);
		expect(goalsClient.apply(goal({ revision: 4, now: 'four' }))).toBe(true);
		expect(goalsClient.apply(goal({ revision: 3, now: 'three' }))).toBe(false);
		expect(goalsClient.get('m1', 'lead')?.now).toBe('four');
		expect(goalsClient.apply(goal({ revision: 5, now: 'five' }))).toBe(true);
		expect(goalsClient.get('m1', 'lead')?.now).toBe('five');
	});

	it('takes a new goal on the same lead whatever its revision', () => {
		goalsClient.apply(goal({ revision: 9 }));
		expect(goalsClient.apply(goal({ revision: 1, created_at: '2026-12-23T00:00:00Z', now: 'new' }))).toBe(true);
		expect(goalsClient.get('m1', 'lead')?.now).toBe('new');
	});

	it('finds a goal by its lead and by any of its threads', () => {
		goalsClient.apply(goal({ thread_ids: ['lead', 'w1'] }));
		expect(goalsClient.byThread('w1')?.lead_thread_id).toBe('lead');
		expect(goalsClient.byThread('lead', 'm1')?.lead_thread_id).toBe('lead');
		expect(goalsClient.byThread('w1', 'm2')).toBeUndefined();
		expect(goalsClient.byThread('other')).toBeUndefined();
	});

	it('offers no goals on a daemon that answers 404', async () => {
		vi.spyOn(api, 'listGoals').mockResolvedValue(null);
		await goalsClient.load('old');
		expect(goalsClient.supported('old')).toBe(false);
		expect(goalsClient.anySupported).toBe(false);
	});

	it('loads a machine’s list and drops what the list no longer has', async () => {
		const list = vi.spyOn(api, 'listGoals');
		list.mockResolvedValueOnce([goal(), goal({ lead_thread_id: 'b' })]);
		await goalsClient.load('m1');
		expect(goalsClient.supported('m1')).toBe(true);
		expect(goalsClient.all()).toHaveLength(2);
		list.mockResolvedValueOnce([goal({ revision: 2 })]);
		await goalsClient.load('m1', { force: true });
		expect(goalsClient.all().map((g) => g.lead_thread_id)).toEqual(['lead']);
	});

	it('keeps an event that arrived while the list was on its way', async () => {
		let answer: (v: Goal[]) => void = () => {};
		vi.spyOn(api, 'listGoals').mockReturnValue(new Promise<Goal[]>((r) => (answer = r)));
		const loading = goalsClient.load('m1');
		goalsClient.apply(goal({ revision: 7, now: 'from the event' }));
		goalsClient.remove('m1', 'gone');
		answer([goal({ revision: 6, now: 'from the list' }), goal({ lead_thread_id: 'gone' })]);
		await loading;
		expect(goalsClient.get('m1', 'lead')?.now).toBe('from the event');
		expect(goalsClient.get('m1', 'gone')).toBeUndefined();
	});

	it('keeps what it has when the machine does not answer', async () => {
		goalsClient.apply(goal());
		vi.spyOn(api, 'listGoals').mockRejectedValue(new Error('down'));
		await goalsClient.load('m1', { force: true });
		expect(goalsClient.all()).toHaveLength(1);
		expect(goalsClient.supported('m1')).toBe(true);
	});
});

describe('a thread held at its goal’s gate', () => {
	const ctx = { nowMs: Date.parse('2026-12-22T10:05:00Z'), pendingApprovals: [], visitedAt: {}, workingSince: {} };

	it('says so in the row, each gate in its own words, and waits for nobody', () => {
		const paused = resolveThreadStatus(thread('w1', { goal_hold: 'paused' }), ctx).held;
		const kept = resolveThreadStatus(thread('w1', { goal_hold: 'reserve' }), ctx).held;
		expect(paused?.needsPerson).toBe(false);
		expect(kept?.needsPerson).toBe(false);
		expect(paused?.short).toBeTruthy();
		expect(kept?.short).toBeTruthy();
		expect(paused?.short).not.toBe(kept?.short);
		expect(resolveThreadStatus(thread('w1'), ctx).held).toBeUndefined();
	});

	it('lets a usage limit speak first, and says nothing while the thread works', () => {
		const limited = thread('w1', {
			goal_hold: 'paused',
			agent: 'claude',
			status: 'error',
			hold: { agent: 'claude', window: 'weekly', resets_at: '2099-01-01T00:00:00Z', since: '2026-12-22T10:00:00Z' }
		});
		const paused = resolveThreadStatus(thread('w2', { goal_hold: 'paused' }), ctx).held;
		expect(resolveThreadStatus(limited, ctx).held?.short).not.toBe(paused?.short);
		expect(resolveThreadStatus(thread('w3', { goal_hold: 'paused', status: 'working' }), ctx).held).toBeUndefined();
	});
});

describe('a finished goal’s group', () => {
	it('has left the lists once every thread in it is done, and not before', () => {
		const made = createGroup(defaultSidebarOrgState(), 'Dark mode', [key('lead'), key('w1')]);
		const groups = made.state.groups;
		const finished = goal({ finished_at: '2026-12-22T11:00:00Z' });
		expect(finishedGoalGroupIds(groups, [finished], []).has(groups[0].id)).toBe(true);
		expect(finishedGoalGroupIds(groups, [finished], [thread('w1')]).size).toBe(0);
		expect(finishedGoalGroupIds(groups, [goal()], []).size).toBe(0);
		expect(finishedGoalGroupIds(groups, [], []).size).toBe(0);
	});

	it('has left the lists too when the goal was closed by marking its lead done', () => {
		const made = createGroup(defaultSidebarOrgState(), 'Search', [key('lead'), key('w1')]);
		const groups = made.state.groups;
		expect(finishedGoalGroupIds(groups, [goal()], [], () => true).has(groups[0].id)).toBe(true);
		// A worker still open keeps the group, so the thread stays reachable.
		expect(finishedGoalGroupIds(groups, [goal()], [thread('w1')], () => true).size).toBe(0);
		expect(finishedGoalGroupIds(groups, [goal()], [], () => false).size).toBe(0);
	});
});

describe('a thread that asks the person something', () => {
	const ctx = (kind: 'question' | 'tool_exec') => ({
		nowMs: Date.parse('2026-12-22T10:05:00Z'),
		visitedAt: {},
		workingSince: {},
		pendingApprovals: [
			{ id: 'a', machine: 'm1', thread_id: 'w1', kind, reason: '', status: 'pending' as const, created_at: '2026-12-22T10:00:00Z' }
		]
	});

	it('reads as a question, not as an approval', () => {
		const asks = resolveThreadStatus(thread('w1'), ctx('question'));
		const needsLeave = resolveThreadStatus(thread('w1'), ctx('tool_exec'));
		expect(asks.kind).toBe('input');
		expect(needsLeave.kind).toBe('approval');
		expect(asks.label).not.toBe(needsLeave.label);
		// A thread that says it needs the person, with no card, uses the same words as a question.
		const noCard = resolveThreadStatus(thread('w2', { status: 'needs_you' }), ctx('question'));
		expect(noCard.label).toBe(asks.label);
	});
});
