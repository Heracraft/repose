import { describe, expect, it } from 'vitest';
import {
	assignThreadToGroup,
	buildGroupsView,
	buildInboxShelves,
	buildRecentShelves,
	compareThreads,
	createGroup,
	defaultSidebarOrgState,
	findGroupForThread,
	formatElapsedShort,
	formatRepoBreadcrumb,
	loadSidebarOrgState,
	makeThreadKey,
	markThreadVisited,
	MAX_GROUPS,
	MAX_MEMBERS_PER_GROUP,
	MAX_VISITED_ENTRIES,
	mergeLegacySidebarOrgWrite,
	moveGroupByStep,
	orderedGroups,
	paginateThreads,
	pruneGoneThreadKeys,
	resolveGoneThreadKeys,
	sidebarOrgThreadKeys,
	readSidebarOrgWriterRev,
	renameGroup,
	reorderGroup,
	resolveCollapsedAttention,
	resolveFocusRecovery,
	resolvePrunableMachines,
	resolveSidebarKeyAction,
	resolveThreadDetailLine,
	resolveThreadStatus,
	saveSidebarOrgState,
	setGroupCollapsed,
	SETTLED_INITIAL_PAGE,
	SETTLED_PAGE_STEP,
	SIDEBAR_ORG_STORAGE_KEY,
	sortThreadsForRail,
	railPositionForDrop,
	threadKeyOf,
	syncActiveThreadVisited,
	syncInboxThreadMemory,
	syncThreadStatusMemory,
	syncVisitedSubagentsForParent,
	toggleGroupCollapsed,
	toggleGroupPinned,
	ungroupGroup,
	type SidebarNavNode,
	type StatusContext
} from './sidebarOrg';
import type { PendingApproval, ThreadSummary } from './types';

function makeThread(overrides: Partial<ThreadSummary> & Pick<ThreadSummary, 'id'>): ThreadSummary {
	return {
		machine: 'kanali',
		title: `Thread ${overrides.id}`,
		agent: 'claude',
		model: 'claude-sonnet-4-6',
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
		updated_at: '2026-12-14T06:00:00Z',
		created_at: '2026-12-14T05:00:00Z',
		...overrides
	};
}

function makeApproval(overrides: Partial<PendingApproval> = {}): PendingApproval {
	return {
		id: 'apr-1',
		machine: 'kanali',
		thread_id: 't1',
		kind: 'connector_grant',
		connector: 'github',
		scope: 'repo:read:org/repo',
		reason: 'Read repo metadata',
		status: 'pending',
		created_at: '2026-12-14T06:00:00Z',
		...overrides
	};
}

function makeMemoryStorage(): Storage {
	const map = new Map<string, string>();
	return {
		get length() {
			return map.size;
		},
		clear() {
			map.clear();
		},
		getItem(key: string) {
			return map.get(key) ?? null;
		},
		key(index: number) {
			return Array.from(map.keys())[index] ?? null;
		},
		removeItem(key: string) {
			map.delete(key);
		},
		setItem(key: string, value: string) {
			map.set(key, value);
		}
	};
}

describe('sidebarOrg status priority & receding', () => {
	const baseNow = Date.parse('2026-12-14T06:10:00Z');

	function ctx(overrides: Partial<StatusContext> = {}): StatusContext {
		return {
			nowMs: baseNow,
			pendingApprovals: [],
			visitedAt: {},
			workingSince: {},
			completedUnseenAt: {},
			...overrides
		};
	}

	it('ranks approval > input > failed > working > unread_done > idle', () => {
		const t = makeThread({
			id: 't1',
			status: 'error',
			bucket: 'needs_you',
			updated_at: '2026-12-14T06:09:00Z'
		});

		const withApproval = resolveThreadStatus(
			t,
			ctx({ pendingApprovals: [makeApproval({ thread_id: 't1', machine: 'kanali' })] })
		);
		expect(withApproval.kind).toBe('approval');
		expect(withApproval.recede).toBe('none');

		const awaitingInput = resolveThreadStatus(
			makeThread({ id: 't2', status: 'needs_you', bucket: 'needs_you', status_line: 'Plan ready' }),
			ctx()
		);
		expect(awaitingInput.kind).toBe('input');
		expect(awaitingInput.recede).toBe('none');

		const failed = resolveThreadStatus(
			makeThread({ id: 't3', status: 'error', updated_at: '2026-12-14T06:09:00Z' }),
			ctx()
		);
		expect(failed.kind).toBe('failed');
		expect(failed.recede).toBe('none');

		const working = resolveThreadStatus(
			makeThread({ id: 't4', status: 'working', bucket: 'active', updated_at: '2026-12-14T06:09:00Z' }),
			ctx({ workingSince: { 'kanali:t4': baseNow - 75_000 } })
		);
		expect(working.kind).toBe('working');
		expect(working.recede).toBe('subtle');
		expect(working.elapsedLabel).toBe('1m');

		const unreadDone = resolveThreadStatus(
			makeThread({ id: 't5', status: 'idle', turn_count: 2, updated_at: '2026-12-14T06:09:00Z' }),
			ctx({ visitedAt: { 'kanali:t5': Date.parse('2026-12-14T06:05:00Z') } })
		);
		expect(unreadDone.kind).toBe('unread_done');
		expect(unreadDone.recede).toBe('none');

		const idle = resolveThreadStatus(
			makeThread({ id: 't6', status: 'idle', turn_count: 2, updated_at: '2026-12-14T06:05:00Z' }),
			ctx({ visitedAt: { 'kanali:t6': Date.parse('2026-12-14T06:06:00Z') } })
		);
		expect(idle.kind).toBe('idle');
		expect(idle.recede).toBe('muted');
		expect(idle.relativeLabel).toBe('5m');
	});

	it('clears unseen failed and unread_done states once visited', () => {
		const errThread = makeThread({
			id: 'err1',
			status: 'error',
			updated_at: '2026-12-14T06:08:00Z'
		});
		let state = defaultSidebarOrgState();

		expect(
			resolveThreadStatus(errThread, ctx({ visitedAt: state.visitedAt })).kind
		).toBe('failed');

		state = markThreadVisited(state, makeThreadKey('kanali', 'err1'), baseNow, errThread.updated_at);
		expect(
			resolveThreadStatus(errThread, ctx({ visitedAt: state.visitedAt })).kind
		).toBe('idle');

		// Transition working -> idle while not active marks unread_done until visited.
		const workThread = makeThread({ id: 'w1', status: 'working', updated_at: '2026-12-14T06:08:00Z' });
		state = syncThreadStatusMemory(state, [workThread], baseNow - 30_000, 'kanali:other');
		expect(state.workingSince['kanali:w1']).toBeDefined();

		const doneThread = makeThread({ id: 'w1', status: 'idle', updated_at: '2026-12-14T06:09:30Z' });
		state = syncThreadStatusMemory(state, [doneThread], baseNow, 'kanali:other');
		expect(
			resolveThreadStatus(
				doneThread,
				ctx({
					visitedAt: state.visitedAt,
					workingSince: state.workingSince,
					completedUnseenAt: state.completedUnseenAt
				})
			).kind
		).toBe('unread_done');

		state = markThreadVisited(state, 'kanali:w1', baseNow + 1000, doneThread.updated_at);
		expect(
			resolveThreadStatus(
				doneThread,
				ctx({
					visitedAt: state.visitedAt,
					workingSince: state.workingSince,
					completedUnseenAt: state.completedUnseenAt
				})
			).kind
		).toBe('idle');
	});

	it('bubbles highest-priority hidden attention onto collapsed headers', () => {
		const threads = [
			makeThread({ id: 'idle1', status: 'idle' }),
			makeThread({ id: 'work1', status: 'working', bucket: 'active' }),
			makeThread({ id: 'fail1', status: 'error' })
		];
		const attn = resolveCollapsedAttention(threads, ctx());
		expect(attn?.kind).toBe('failed');
		expect(attn?.count).toBe(2);

		const withApproval = resolveCollapsedAttention(
			threads,
			ctx({ pendingApprovals: [makeApproval({ thread_id: 'idle1' })] })
		);
		expect(withApproval?.kind).toBe('approval');
		expect(withApproval?.count).toBe(3);

		const allIdle = resolveCollapsedAttention([makeThread({ id: 'idle2' })], ctx());
		expect(allIdle).toBeNull();
	});

	it('formats elapsed working timers cleanly', () => {
		expect(formatElapsedShort(10_000, 10_000)).toBe('0s');
		expect(formatElapsedShort(10_000, 52_000)).toBe('42s');
		expect(formatElapsedShort(10_000, 10_000 + 185_000)).toBe('3m');
		expect(formatElapsedShort(10_000, 10_000 + 7200_000)).toBe('2h');

		const recent = resolveThreadStatus(
			makeThread({ id: 't-now', status: 'idle', updated_at: '2026-12-14T06:09:12Z' }),
			ctx()
		);
		expect(recent.relativeLabel).toBe('now');
	});
});

describe('sidebarOrg custom groups CRUD, persistence & stale pruning', () => {
	it('creates, renames, pins, collapses, assigns, moves, and ungroups cleanly', () => {
		let state = defaultSidebarOrgState();
		const res1 = createGroup(state, '  Billing   rewrite ', ['kanali:t1', 'kanali:t2'], 1000);
		expect(res1.group?.name).toBe('Billing rewrite');
		expect(res1.group?.threadKeys).toEqual(['kanali:t1', 'kanali:t2']);
		state = res1.state;

		const res2 = createGroup(state, 'Mobile polish', ['kanali:t2'], 2000);
		state = res2.state;
		// Single-group membership: moving t2 on create removes it from the earlier group.
		expect(findGroupForThread(state.groups, 'kanali:t2')?.id).toBe(res2.group!.id);
		expect(findGroupForThread(state.groups, 'kanali:t1')?.id).toBe(res1.group!.id);

		state = renameGroup(state, res1.group!.id, 'Billing v2', 3000);
		expect(state.groups.find((g) => g.id === res1.group!.id)?.name).toBe('Billing v2');

		state = toggleGroupPinned(state, res1.group!.id, 4000);
		expect(state.groups.find((g) => g.id === res1.group!.id)?.pinned).toBe(true);

		state = toggleGroupCollapsed(state, res1.group!.id);
		expect(state.groups.find((g) => g.id === res1.group!.id)?.collapsed).toBe(true);

		state = assignThreadToGroup(state, 'kanali:t1', null, 5000);
		expect(findGroupForThread(state.groups, 'kanali:t1')).toBeUndefined();

		state = ungroupGroup(state, res2.group!.id);
		expect(state.groups.map((g) => g.id)).toEqual([res1.group!.id]);
	});

	it('persists bounded state and recovers safely from corrupt JSON', () => {
		const storage = makeMemoryStorage();
		let state = defaultSidebarOrgState();
		state.sortMode = 'created_at';

		for (let i = 0; i < MAX_GROUPS + 10; i++) {
			state = createGroup(state, `Group ${i}`, [], 1000 + i).state;
		}
		expect(state.groups.length).toBe(MAX_GROUPS);

		for (let i = 0; i < MAX_VISITED_ENTRIES + 50; i++) {
			state.visitedAt[`m:t${i}`] = i;
		}
		saveSidebarOrgState(state, storage);

		const loaded = loadSidebarOrgState(storage);
		expect(loaded.sortMode).toBe('created_at');
		expect(loaded.groups.length).toBe(MAX_GROUPS);
		expect(Object.keys(loaded.visitedAt).length).toBe(MAX_VISITED_ENTRIES);

		storage.setItem(SIDEBAR_ORG_STORAGE_KEY, '{corrupt json');
		expect(loadSidebarOrgState(storage)).toEqual(defaultSidebarOrgState());
	});

	it('prunes stale thread keys while respecting loadedMachines scope', () => {
		let state = defaultSidebarOrgState();
		const { state: next, group } = createGroup(
			state,
			'Mixed',
			['kanali:live', 'kanali:deleted', 'resting-box:cached'],
			1000
		);
		state = next;
		state.visitedAt = {
			'kanali:live': 10,
			'kanali:deleted': 20,
			'resting-box:cached': 30
		};

		// Only kanali is loaded: resting-box key stays intact, kanali:deleted is pruned.
		const gone = new Set(['kanali:deleted', 'resting-box:cached']);
		const scoped = pruneGoneThreadKeys(state, gone, new Set(['kanali']));
		expect(scoped.groups.find((g) => g.id === group!.id)?.threadKeys).toEqual([
			'kanali:live',
			'resting-box:cached'
		]);
		expect(scoped.visitedAt['kanali:deleted']).toBeUndefined();
		expect(scoped.visitedAt['resting-box:cached']).toBe(30);
	});
});

describe('sidebarOrg sorting, grouping modes & pagination', () => {
	const nowMs = Date.parse('2026-12-14T07:00:00Z');
	const statusCtx: StatusContext = {
		nowMs,
		pendingApprovals: [],
		visitedAt: {},
		workingSince: {}
	};

	it('keeps a row in place while its agent works, with pinned threads on top', () => {
		const a = makeThread({
			id: 'a',
			updated_at: '2026-12-14T06:50:00Z',
			created_at: '2026-12-14T01:00:00Z'
		});
		const b = makeThread({
			id: 'b',
			updated_at: '2026-12-14T06:10:00Z',
			created_at: '2026-12-14T06:00:00Z'
		});
		const c = makeThread({
			id: 'c',
			pinned: true,
			updated_at: '2026-12-14T05:00:00Z',
			created_at: '2026-12-14T02:00:00Z'
		});
		expect(sortThreadsForRail([a, b, c]).map((t) => t.id)).toEqual(['c', 'b', 'a']);

		// New agent activity on the older thread does not move it.
		const busyA = { ...a, updated_at: '2026-12-14T07:30:00Z', status: 'working' as const };
		expect(sortThreadsForRail([busyA, b, c]).map((t) => t.id)).toEqual(['c', 'b', 'a']);
		expect(compareThreads(c, a)).toBeLessThan(0);
	});

	it('puts a thread that came back from settled at the top', () => {
		const a = makeThread({ id: 'a', created_at: '2026-12-14T01:00:00Z' });
		const b = makeThread({ id: 'b', created_at: '2026-12-14T06:00:00Z' });
		const reopenedA = { ...a, unsettled_at: '2026-12-14T06:30:00Z' };
		expect(sortThreadsForRail([b, reopenedA]).map((t) => t.id)).toEqual(['a', 'b']);
	});

	it('places a dropped thread between its new neighbours', () => {
		const t1 = makeThread({ id: 't1', created_at: '2026-12-14T06:00:00Z' });
		const t2 = makeThread({ id: 't2', created_at: '2026-12-14T05:00:00Z' });
		const t3 = makeThread({ id: 't3', created_at: '2026-12-14T04:00:00Z' });
		const list = sortThreadsForRail([t1, t2, t3]);
		const key = (t: typeof t1) => threadKeyOf(t);

		const between = railPositionForDrop(list, key(t3), key(t1), 'after');
		expect(between).not.toBeNull();
		const moved = sortThreadsForRail([t1, t2, { ...t3, rail_position: between! }]);
		expect(moved.map((t) => t.id)).toEqual(['t1', 't3', 't2']);

		const top = railPositionForDrop(list, key(t3), key(t1), 'before');
		const onTop = sortThreadsForRail([t1, t2, { ...t3, rail_position: top! }]);
		expect(onTop.map((t) => t.id)).toEqual(['t3', 't1', 't2']);

		const bottom = railPositionForDrop(list, key(t1), key(t3), 'after');
		const atBottom = sortThreadsForRail([{ ...t1, rail_position: bottom! }, t2, t3]);
		expect(atBottom.map((t) => t.id)).toEqual(['t2', 't3', 't1']);

		// Dropping a row where it already sits changes nothing.
		expect(railPositionForDrop(list, key(t2), key(t1), 'after')).toBeNull();
	});

	it('builds Groups mode sections with pinned groups first, attention bubbling, and ungrouped fallback', () => {
		let state = defaultSidebarOrgState();
		const g1 = createGroup(state, 'Payments', ['kanali:t1'], 1000);
		state = g1.state;
		const g2 = createGroup(state, 'Auth', ['kanali:t2'], 2000);
		state = g2.state;
		state = toggleGroupPinned(state, g1.group!.id, 3000);

		const threads = [
			makeThread({ id: 't1', status: 'error', title: 'Fix webhook retries' }),
			makeThread({ id: 't2', status: 'idle', title: 'PKCE callback' }),
			makeThread({ id: 't3', status: 'idle', title: 'Standalone note' })
		];

		const view = buildGroupsView(state.groups, threads, '', statusCtx);
		expect(view.sections.map((s) => s.group.name)).toEqual(['Payments', 'Auth']);
		expect(view.sections[0].attention?.kind).toBe('failed');
		expect(view.sections[1].attention).toBeNull();
		expect(view.ungrouped.map((t) => t.id)).toEqual(['t3']);

		// Filtering by group name keeps matching group members.
		const filtered = buildGroupsView(state.groups, threads, 'payments', statusCtx);
		expect(filtered.sections.map((s) => s.group.name)).toEqual(['Payments']);
		expect(filtered.ungrouped).toEqual([]);
	});

	it('keeps groups in creation order and never reorders on thread activity, assignment, or rename', () => {
		let state = defaultSidebarOrgState();
		const gA = createGroup(state, 'Alpha', ['kanali:t1'], 1000);
		state = gA.state;
		const gB = createGroup(state, 'Beta', ['kanali:t2'], 2000);
		state = gB.state;
		const gC = createGroup(state, 'Gamma', [], 3000);
		state = gC.state;

		expect(state.groups.map((g) => g.name)).toEqual(['Alpha', 'Beta', 'Gamma']);

		// Assign a thread to Gamma, remove from Alpha, rename Beta, and give Gamma's thread the newest updated_at.
		state = assignThreadToGroup(state, 'kanali:t3', gC.group!.id, 9000);
		state = assignThreadToGroup(state, 'kanali:t1', null, 9500);
		state = renameGroup(state, gB.group!.id, 'Beta Renamed', 10_000);
		state = toggleGroupCollapsed(state, gC.group!.id);
		state = toggleGroupCollapsed(state, gC.group!.id);

		const threads = [
			makeThread({ id: 't1', updated_at: '2026-12-14T06:00:00Z' }),
			makeThread({ id: 't2', updated_at: '2026-12-14T06:05:00Z' }),
			makeThread({ id: 't3', updated_at: '2026-12-14T06:59:59Z' })
		];

		const view = buildGroupsView(state.groups, threads, '', statusCtx);
		expect(view.sections.map((s) => s.group.name)).toEqual(['Alpha', 'Beta Renamed', 'Gamma']);
		expect(orderedGroups(state.groups).map((g) => g.name)).toEqual([
			'Alpha',
			'Beta Renamed',
			'Gamma'
		]);
	});

	it('reorders groups manually with reorderGroup (same section and cross-pin boundary) without bumping unrelated updatedAt', () => {
		let state = defaultSidebarOrgState();
		const gA = createGroup(state, 'Alpha', [], 1000);
		state = gA.state;
		const gB = createGroup(state, 'Beta', [], 2000);
		state = gB.state;
		const gC = createGroup(state, 'Gamma', [], 3000);
		state = gC.state;

		const aUpdatedBefore = state.groups[0].updatedAt;
		const bUpdatedBefore = state.groups[1].updatedAt;
		const cUpdatedBefore = state.groups[2].updatedAt;

		// No-ops return exact state reference.
		expect(reorderGroup(state, gA.group!.id, gA.group!.id, 'before')).toBe(state);
		expect(reorderGroup(state, 'missing', gA.group!.id, 'before')).toBe(state);
		expect(reorderGroup(state, gA.group!.id, gB.group!.id, 'before')).toBe(state);

		// Move Gamma before Alpha.
		state = reorderGroup(state, gC.group!.id, gA.group!.id, 'before');
		expect(state.groups.map((g) => g.name)).toEqual(['Gamma', 'Alpha', 'Beta']);
		expect(state.groups.find((g) => g.id === gA.group!.id)?.updatedAt).toBe(aUpdatedBefore);
		expect(state.groups.find((g) => g.id === gB.group!.id)?.updatedAt).toBe(bUpdatedBefore);
		expect(state.groups.find((g) => g.id === gC.group!.id)?.updatedAt).toBe(cUpdatedBefore);

		// Move Gamma after Beta.
		state = reorderGroup(state, gC.group!.id, gB.group!.id, 'after');
		expect(state.groups.map((g) => g.name)).toEqual(['Alpha', 'Beta', 'Gamma']);

		// Pin Alpha; drag unpinned Gamma before pinned Alpha -> Gamma adopts pinned=true and lands before Alpha.
		state = toggleGroupPinned(state, gA.group!.id, 4000);
		state = reorderGroup(state, gC.group!.id, gA.group!.id, 'before');
		expect(state.groups.map((g) => `${g.name}:${g.pinned}`)).toEqual([
			'Gamma:true',
			'Alpha:true',
			'Beta:false'
		]);
		expect(buildGroupsView(state.groups, [], '', statusCtx).sections.map((s) => s.group.name)).toEqual([
			'Gamma',
			'Alpha',
			'Beta'
		]);

		// Drag pinned Gamma after unpinned Beta -> Gamma adopts pinned=false and stays after Beta.
		state = reorderGroup(state, gC.group!.id, gB.group!.id, 'after');
		expect(state.groups.map((g) => `${g.name}:${g.pinned}`)).toEqual([
			'Alpha:true',
			'Beta:false',
			'Gamma:false'
		]);
	});

	it('moves groups step-by-step within their pinned/unpinned section with moveGroupByStep', () => {
		let state = defaultSidebarOrgState();
		const gP1 = createGroup(state, 'Pin 1', [], 1000);
		state = gP1.state;
		const gU1 = createGroup(state, 'Unpin 1', [], 2000);
		state = gU1.state;
		const gP2 = createGroup(state, 'Pin 2', [], 3000);
		state = gP2.state;
		const gU2 = createGroup(state, 'Unpin 2', [], 4000);
		state = gU2.state;
		state = toggleGroupPinned(state, gP1.group!.id, 5000);
		state = toggleGroupPinned(state, gP2.group!.id, 6000);

		// Visible order: Pin 1, Pin 2, Unpin 1, Unpin 2
		expect(orderedGroups(state.groups).map((g) => g.name)).toEqual([
			'Pin 1',
			'Pin 2',
			'Unpin 1',
			'Unpin 2'
		]);

		// Boundaries do not cross pinned/unpinned or list ends.
		expect(moveGroupByStep(state, gP1.group!.id, -1)).toBe(state);
		expect(moveGroupByStep(state, gP2.group!.id, 1)).toBe(state);
		expect(moveGroupByStep(state, gU1.group!.id, -1)).toBe(state);
		expect(moveGroupByStep(state, gU2.group!.id, 1)).toBe(state);
		expect(moveGroupByStep(state, 'missing', 1)).toBe(state);

		// Swap within pinned section.
		state = moveGroupByStep(state, gP2.group!.id, -1);
		expect(orderedGroups(state.groups).map((g) => g.name)).toEqual([
			'Pin 2',
			'Pin 1',
			'Unpin 1',
			'Unpin 2'
		]);

		// Swap within unpinned section.
		state = moveGroupByStep(state, gU1.group!.id, 1);
		expect(orderedGroups(state.groups).map((g) => g.name)).toEqual([
			'Pin 2',
			'Pin 1',
			'Unpin 2',
			'Unpin 1'
		]);
	});

	it('builds Most recent shelves (Pinned, Active, Settled), with a working thread in Active', () => {
		const threads = [
			makeThread({ id: 'pin1', pinned: true, status: 'idle' }),
			makeThread({ id: 'act1', status: 'idle' }),
			makeThread({ id: 'wrk1', status: 'working', bucket: 'active' }),
			makeThread({ id: 'done1', settled: true, bucket: 'settled' })
		];

		const shelves = buildRecentShelves(threads, '');
		expect(shelves.pinned.map((t) => t.id)).toEqual(['pin1']);
		expect(shelves.active.map((t) => t.id)).toEqual(['act1', 'wrk1']);
		expect(shelves.settled.map((t) => t.id)).toEqual(['done1']);
	});

	it('paginates settled shelf 10 + 25 and always renders the active route thread', () => {
		const settled = Array.from({ length: 40 }, (_, i) =>
			makeThread({
				id: `s${i}`,
				settled: true,
				bucket: 'settled',
				updated_at: new Date(nowMs - i * 60_000).toISOString()
			})
		);

		const page1 = paginateThreads(settled, SETTLED_INITIAL_PAGE, 'kanali:s32');
		expect(page1.visible.length).toBe(11);
		expect(page1.visible.some((t) => t.id === 's32')).toBe(true);
		expect(page1.remaining).toBe(29);
		expect(page1.nextIncrement).toBe(SETTLED_PAGE_STEP);

		const page2 = paginateThreads(settled, SETTLED_INITIAL_PAGE + SETTLED_PAGE_STEP, 'kanali:s32');
		expect(page2.visible.length).toBe(35);
		expect(page2.remaining).toBe(5);
		expect(page2.nextIncrement).toBe(5);
	});

	it('formats repo breadcrumbs concisely', () => {
		expect(formatRepoBreadcrumb('/home/dev/kanali-ws-sidebar-ux-9/')).toBe('~/kanali-ws-sidebar-ux-9');
		expect(formatRepoBreadcrumb('/Users/alex/src/app')).toBe('~/src/app');
		expect(formatRepoBreadcrumb('/srv/work/repo')).toBe('/srv/work/repo');
	});
});

describe('sidebarOrg phone inbox shelves', () => {
	const nowMs = Date.parse('2026-12-14T07:00:00Z');
	const visited = Date.parse('2026-12-14T06:30:00Z');

	function ctx(overrides: Partial<StatusContext> = {}): StatusContext {
		return { nowMs, pendingApprovals: [], visitedAt: {}, workingSince: {}, ...overrides };
	}

	it('orders shelves by what needs the reader and keeps every thread in exactly one', () => {
		const threads = [
			makeThread({ id: 'idle-old', updated_at: '2026-12-10T06:00:00Z' }),
			makeThread({ id: 'pinned-working', pinned: true, status: 'working', bucket: 'active' }),
			makeThread({ id: 'working', status: 'working', bucket: 'active' }),
			makeThread({ id: 'finished', updated_at: '2026-12-14T06:50:00Z' }),
			makeThread({ id: 'failed', status: 'error', updated_at: '2026-12-14T06:40:00Z' }),
			makeThread({ id: 'waiting', status: 'needs_you', bucket: 'needs_you' }),
			makeThread({ id: 'done', settled: true, bucket: 'settled' })
		];
		const visitedAt = Object.fromEntries(
			['idle-old', 'finished', 'failed'].map((id) => [makeThreadKey('kanali', id), visited])
		);
		const shelves = buildInboxShelves(threads, ctx({ visitedAt }));

		expect(shelves.pinned.map((t) => t.id)).toEqual(['pinned-working']);
		expect(shelves.working.map((t) => t.id)).toEqual(['working']);
		// Waiting on the reader, then failed, then finished.
		expect(shelves.unread.map((t) => t.id)).toEqual(['waiting', 'failed', 'finished']);
		expect(shelves.idle.map((t) => t.id)).toEqual(['idle-old']);
		expect(shelves.settled.map((t) => t.id)).toEqual(['done']);
		expect(Object.values(shelves).flat()).toHaveLength(threads.length);
	});

	it('keeps rows in their rail place inside a shelf while agents work', () => {
		const older = makeThread({ id: 'older', created_at: '2026-12-14T05:00:00Z' });
		const newer = makeThread({ id: 'newer', created_at: '2026-12-14T05:30:00Z' });
		const visitedAt = {
			[makeThreadKey('kanali', 'older')]: nowMs,
			[makeThreadKey('kanali', 'newer')]: nowMs
		};
		const before = buildInboxShelves([older, newer], ctx({ visitedAt }));
		// The older thread gets fresh activity; its row stays below the newer one.
		const touched = { ...older, updated_at: '2026-12-14T06:59:00Z' };
		const after = buildInboxShelves([touched, newer], ctx({ visitedAt }));
		expect(before.idle.map((t) => t.id)).toEqual(['newer', 'older']);
		expect(after.idle.map((t) => t.id)).toEqual(['newer', 'older']);
	});

	it('moves a thread with a pending approval to the top of Unread', () => {
		const threads = [
			makeThread({ id: 'finished', updated_at: '2026-12-14T06:50:00Z' }),
			makeThread({ id: 'asking' })
		];
		const shelves = buildInboxShelves(
			threads,
			ctx({
				pendingApprovals: [makeApproval({ thread_id: 'asking' })],
				visitedAt: { [makeThreadKey('kanali', 'finished')]: visited }
			})
		);
		expect(shelves.unread.map((t) => t.id)).toEqual(['asking', 'finished']);
		expect(shelves.idle).toEqual([]);
	});

	it('marks the thread the reader just left as seen once, then unread when it finishes', () => {
		const key = makeThreadKey('kanali', 'left');
		const working = makeThread({
			id: 'left',
			status: 'working',
			bucket: 'active',
			updated_at: '2026-12-14T06:59:00Z'
		});

		// Arrival: the reader came back to the list from this thread while it works.
		const arrived = syncInboxThreadMemory(defaultSidebarOrgState(), [working], nowMs, key);
		expect(arrived.visitedAt[key]).toBe(nowMs);

		// Later, with the list still on screen, the agent finishes.
		const finishedAt = nowMs + 120_000;
		const finished = makeThread({ id: 'left', updated_at: '2026-12-14T07:02:00Z' });
		const later = syncInboxThreadMemory(arrived, [finished], finishedAt);
		const status = resolveThreadStatus(
			finished,
			ctx({
				nowMs: finishedAt,
				visitedAt: later.visitedAt,
				workingSince: later.workingSince,
				completedUnseenAt: later.completedUnseenAt
			})
		);
		expect(status.kind).toBe('unread_done');
		expect(
			buildInboxShelves([finished], ctx({ nowMs: finishedAt, ...later })).unread
		).toHaveLength(1);
	});

	it('gives a row a second line only when it has something the title does not say', () => {
		const working = makeThread({
			id: 'w',
			status: 'working',
			bucket: 'active',
			status_line: 'Run go test ./...'
		});
		const failed = makeThread({
			id: 'f',
			status: 'error',
			status_line: 'exit 1',
			last_error: 'Antigravity CLI is not signed in.'
		});
		const idle = makeThread({ id: 'i', status_line: 'stale text' });
		const c = ctx({ visitedAt: { [makeThreadKey('kanali', 'i')]: nowMs } });

		expect(resolveThreadDetailLine(working, resolveThreadStatus(working, c))).toBe(
			'Run go test ./...'
		);
		expect(resolveThreadDetailLine(failed, resolveThreadStatus(failed, c))).toBe(
			'Antigravity CLI is not signed in.'
		);
		expect(resolveThreadDetailLine(idle, resolveThreadStatus(idle, c))).toBe('');
	});
});

describe('sidebarOrg keyboard tree traversal & focus recovery', () => {
	const nodes: SidebarNavNode[] = [
		{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: true },
		{ id: 'thread:a:t1', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t1' },
		{ id: 'thread:a:t2', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t2' },
		{ id: 'machine:b', kind: 'machine-header', expandable: true, expanded: false }
	];

	it('handles ArrowUp, ArrowDown, Home, End, ArrowLeft, ArrowRight, Enter, Space, and F2', () => {
		expect(resolveSidebarKeyAction(nodes, null, 'ArrowDown')).toEqual({
			type: 'focus',
			nodeId: 'machine:a'
		});
		expect(resolveSidebarKeyAction(nodes, 'machine:a', 'ArrowDown')).toEqual({
			type: 'focus',
			nodeId: 'thread:a:t1'
		});
		expect(resolveSidebarKeyAction(nodes, 'thread:a:t1', 'ArrowUp')).toEqual({
			type: 'focus',
			nodeId: 'machine:a'
		});
		expect(resolveSidebarKeyAction(nodes, 'thread:a:t2', 'Home')).toEqual({
			type: 'focus',
			nodeId: 'machine:a'
		});
		expect(resolveSidebarKeyAction(nodes, 'machine:a', 'End')).toEqual({
			type: 'focus',
			nodeId: 'machine:b'
		});

		// Expand / collapse & jump to parent header
		expect(resolveSidebarKeyAction(nodes, 'machine:b', 'ArrowRight')).toEqual({
			type: 'expand',
			nodeId: 'machine:b'
		});
		expect(resolveSidebarKeyAction(nodes, 'machine:a', 'ArrowRight')).toEqual({
			type: 'focus',
			nodeId: 'thread:a:t1'
		});
		expect(resolveSidebarKeyAction(nodes, 'machine:a', 'ArrowLeft')).toEqual({
			type: 'collapse',
			nodeId: 'machine:a'
		});
		expect(resolveSidebarKeyAction(nodes, 'thread:a:t2', 'ArrowLeft')).toEqual({
			type: 'focus',
			nodeId: 'machine:a'
		});

		// Open & inline rename
		expect(resolveSidebarKeyAction(nodes, 'thread:a:t1', 'Enter')).toEqual({
			type: 'open',
			nodeId: 'thread:a:t1'
		});
		expect(resolveSidebarKeyAction(nodes, 'thread:a:t1', ' ')).toEqual({
			type: 'open',
			nodeId: 'thread:a:t1'
		});
		expect(resolveSidebarKeyAction(nodes, 'thread:a:t1', 'F2')).toEqual({
			type: 'rename',
			nodeId: 'thread:a:t1',
			threadKey: 'a:t1'
		});
	});

	it('recovers focus when a focused row moves shelves or disappears', () => {
		const movedNodes: SidebarNavNode[] = [
			{ id: 'thread:a:t1', kind: 'thread', parentId: 'shelf:pinned', threadKey: 'a:t1' },
			{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: true },
			{ id: 'thread:a:t2', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t2' }
		];
		expect(resolveFocusRecovery(nodes, movedNodes, 'thread:a:t1')).toBe('thread:a:t1');

		const removedNodes: SidebarNavNode[] = [
			{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: true },
			{ id: 'thread:a:t2', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t2' }
		];
		expect(resolveFocusRecovery(nodes, removedNodes, 'thread:a:t1')).toBe('thread:a:t2');

		const collapsedParent: SidebarNavNode[] = [
			{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: false }
		];
		expect(resolveFocusRecovery(nodes, collapsedParent, 'thread:a:t2')).toBe('machine:a');
	});

	it('does not follow a settled thread down into shelf:settled and keeps sibling position', () => {
		const prev: SidebarNavNode[] = [
			{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: true },
			{ id: 'thread:a:t1', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t1' },
			{ id: 'thread:a:t2', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t2' },
			{ id: 'thread:a:t3', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t3' },
			{ id: 'shelf:settled', kind: 'shelf-header', expandable: true, expanded: true },
			{ id: 'thread:a:done0', kind: 'thread', parentId: 'shelf:settled', threadKey: 'a:done0' }
		];

		// Settling t2 with Done expanded moves t2 into shelf:settled; focus stays on t3 (same index under machine:a).
		const settledExpandedNext: SidebarNavNode[] = [
			{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: true },
			{ id: 'thread:a:t1', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t1' },
			{ id: 'thread:a:t3', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t3' },
			{ id: 'shelf:settled', kind: 'shelf-header', expandable: true, expanded: true },
			{ id: 'thread:a:t2', kind: 'thread', parentId: 'shelf:settled', threadKey: 'a:t2' },
			{ id: 'thread:a:done0', kind: 'thread', parentId: 'shelf:settled', threadKey: 'a:done0' }
		];
		expect(resolveFocusRecovery(prev, settledExpandedNext, 'thread:a:t2')).toBe('thread:a:t3');

		// Settling the last thread under machine:a stays on t2 (the previous sibling, not t1 at top).
		const settledLastSiblingNext: SidebarNavNode[] = [
			{ id: 'machine:a', kind: 'machine-header', expandable: true, expanded: true },
			{ id: 'thread:a:t1', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t1' },
			{ id: 'thread:a:t2', kind: 'thread', parentId: 'machine:a', threadKey: 'a:t2' },
			{ id: 'shelf:settled', kind: 'shelf-header', expandable: true, expanded: true },
			{ id: 'thread:a:t3', kind: 'thread', parentId: 'shelf:settled', threadKey: 'a:t3' },
			{ id: 'thread:a:done0', kind: 'thread', parentId: 'shelf:settled', threadKey: 'a:done0' }
		];
		expect(resolveFocusRecovery(prev, settledLastSiblingNext, 'thread:a:t3')).toBe('thread:a:t2');

		// In recent mode (no parentId), settling the last active thread stays on remaining non-settled rows, not shelf:settled.
		const recentPrev: SidebarNavNode[] = [
			{ id: 'thread:a:t1', kind: 'thread', threadKey: 'a:t1' },
			{ id: 'thread:a:t2', kind: 'thread', threadKey: 'a:t2' },
			{ id: 'shelf:settled', kind: 'shelf-header', expandable: true, expanded: false }
		];
		const recentNext: SidebarNavNode[] = [
			{ id: 'thread:a:t1', kind: 'thread', threadKey: 'a:t1' },
			{ id: 'shelf:settled', kind: 'shelf-header', expandable: true, expanded: false }
		];
		expect(resolveFocusRecovery(recentPrev, recentNext, 'thread:a:t2')).toBe('thread:a:t1');

		// Focus already inside shelf:settled remains on that settled thread.
		expect(resolveFocusRecovery(prev, settledExpandedNext, 'thread:a:done0')).toBe(
			'thread:a:done0'
		);
	});
});

describe('sidebarOrg adversarial review regressions (P1 & P2)', () => {
	const baseNow = Date.parse('2026-12-14T06:10:00Z');

	it('P1-1: syncActiveThreadVisited is a strict no-op on subsequent ticks with no change', () => {
		let state = defaultSidebarOrgState();
		const updatedAt = '2026-12-14T06:05:00Z';

		// First activation records visit.
		state = syncActiveThreadVisited(state, 'kanali:t1', updatedAt, true, baseNow);
		expect(state.visitedAt['kanali:t1']).toBe(baseNow);

		// Subsequent 1s ticks with same activeKey and no newer updated_at return the exact same object reference.
		const next1 = syncActiveThreadVisited(state, 'kanali:t1', updatedAt, false, baseNow + 1000);
		expect(next1).toBe(state);
		const next2 = syncActiveThreadVisited(state, 'kanali:t1', updatedAt, false, baseNow + 60_000);
		expect(next2).toBe(state);

		// Advancing updated_at past visitedAt records a new visit.
		const newerIso = '2026-12-14T06:12:00Z';
		const next3 = syncActiveThreadVisited(state, 'kanali:t1', newerIso, false, baseNow + 120_000);
		expect(next3).not.toBe(state);
		expect(next3.visitedAt['kanali:t1']).toBe(baseNow + 120_000);

		// Having an unseen completion flag also triggers a visit and clears completedUnseenAt.
		const withUnseen = { ...next3, completedUnseenAt: { 'kanali:t1': baseNow + 121_000 } };
		const cleared = syncActiveThreadVisited(
			withUnseen,
			'kanali:t1',
			newerIso,
			false,
			baseNow + 122_000
		);
		expect(cleared.completedUnseenAt['kanali:t1']).toBeUndefined();
	});

	it('P1-2: pruneGoneThreadKeys scoped to queriedMachines preserves unqueried >6th/unreachable running machines', () => {
		let state = defaultSidebarOrgState();
		const created = createGroup(
			state,
			'Cross-machine',
			['m1:live', 'm1:deleted', 'm7:unqueried-7th', 'm-err:unreachable'],
			1000
		);
		state = created.state;

		// Only m1 succeeded in live /threads fetch; m7 (>6th) and m-err (errored) were not queried.
		const gone = resolveGoneThreadKeys(
			new Set(),
			sidebarOrgThreadKeys(state),
			[{ machine: 'm1', id: 'live' }],
			['m1']
		);
		const pruned = pruneGoneThreadKeys(state, gone, new Set(['m1']));
		expect(pruned.groups[0].threadKeys).toEqual([
			'm1:live',
			'm7:unqueried-7th',
			'm-err:unreachable'
		]);
	});

	it('P2-8: loadSidebarOrgState/saveSidebarOrgState tolerate SecurityError on window.localStorage', () => {
		const originalDesc = Object.getOwnPropertyDescriptor(globalThis, 'window');
		Object.defineProperty(globalThis, 'window', {
			configurable: true,
			value: {
				get localStorage() {
					throw new DOMException('Blocked by privacy policy', 'SecurityError');
				}
			}
		});
		try {
			expect(loadSidebarOrgState()).toEqual(defaultSidebarOrgState());
			expect(() => saveSidebarOrgState(defaultSidebarOrgState())).not.toThrow();
		} finally {
			if (originalDesc) {
				Object.defineProperty(globalThis, 'window', originalDesc);
			} else {
				delete (globalThis as Record<string, unknown>).window;
			}
		}
	});

	it('P2-9: resolveCollapsedAttention counts extraPendingApprovals even when a thread already needs approval', () => {
		const threads = [makeThread({ id: 't1', status: 'needs_you', bucket: 'needs_you' })];
		const attn = resolveCollapsedAttention(
			threads,
			{
				nowMs: baseNow,
				pendingApprovals: [makeApproval({ thread_id: 't1', machine: 'kanali' })],
				visitedAt: {},
				workingSince: {}
			},
			2
		);
		expect(attn?.kind).toBe('approval');
		expect(attn?.count).toBe(3);
	});

	it('P2-10: assignThreadToGroup checks target capacity before removing from previous group', () => {
		let state = defaultSidebarOrgState();
		const fullKeys = Array.from({ length: MAX_MEMBERS_PER_GROUP }, (_, i) => `m:full-${i}`);
		const fullGrp = createGroup(state, 'Full Group', fullKeys, 1000);
		state = fullGrp.state;
		const srcGrp = createGroup(state, 'Source Group', ['m:mover'], 2000);
		state = srcGrp.state;

		const attempted = assignThreadToGroup(state, 'm:mover', fullGrp.group!.id, 3000);
		expect(attempted).toBe(state);
		expect(findGroupForThread(attempted.groups, 'm:mover')?.id).toBe(srcGrp.group!.id);

		// Missing target group also preserves previous membership.
		const missing = assignThreadToGroup(state, 'm:mover', 'grp-does-not-exist', 4000);
		expect(missing).toBe(state);
		expect(findGroupForThread(missing.groups, 'm:mover')?.id).toBe(srcGrp.group!.id);
	});

	it('P2-13: setGroupCollapsed is idempotent for ArrowRight/ArrowLeft', () => {
		let state = defaultSidebarOrgState();
		const grp = createGroup(state, 'Idempotent', ['kanali:t1'], 1000);
		state = grp.state;
		const gid = grp.group!.id;

		const collapsed1 = setGroupCollapsed(state, gid, true);
		expect(collapsed1.groups[0].collapsed).toBe(true);
		expect(setGroupCollapsed(collapsed1, gid, true)).toBe(collapsed1);

		const expanded1 = setGroupCollapsed(collapsed1, gid, false);
		expect(expanded1.groups[0].collapsed).toBe(false);
		expect(setGroupCollapsed(expanded1, gid, false)).toBe(expanded1);
	});

	it('stamps monotonic _writerRev on saveSidebarOrgState and merges legacy writes without wiping groups', () => {
		const storage = makeMemoryStorage();
		const g1 = createGroup(defaultSidebarOrgState(), 'Primary', ['m1:t1'], 1000);
		saveSidebarOrgState(g1.state, storage);
		const rev1 = readSidebarOrgWriterRev(storage);
		expect(rev1).toBe(1);

		const g2 = createGroup(g1.state, 'Secondary', [], 2000);
		saveSidebarOrgState(g2.state, storage);
		const rev2 = readSidebarOrgWriterRev(storage);
		expect(rev2).toBe(2);

		// loadSidebarOrgState returns clean SidebarOrgState without leaking _writerRev.
		const loaded = loadSidebarOrgState(storage);
		expect('_writerRev' in loaded).toBe(false);
		expect(loaded.groups.map((g) => g.name)).toEqual(['Primary', 'Secondary']);

		// Legacy write lacking _writerRev reports rev 0 and cannot wipe trusted groups when merged.
		const legacyRaw = JSON.stringify({
			version: 1,
			sortMode: 'created_at',
			groups: g1.state.groups,
			visitedAt: { 'm1:t1': 5000 },
			workingSince: { 'm1:t2': 6000 },
			completedUnseenAt: {}
		});
		expect(readSidebarOrgWriterRev(legacyRaw)).toBe(0);
		storage.setItem(SIDEBAR_ORG_STORAGE_KEY, legacyRaw);
		const merged = mergeLegacySidebarOrgWrite(
			{
				...g2.state,
				completedUnseenAt: { 'm1:t1': 4000, 'm1:t3': 7000 }
			},
			loadSidebarOrgState(storage)
		);
		expect(merged.groups.map((g) => g.name)).toEqual(['Primary', 'Secondary']);
		expect(merged.sortMode).toBe('updated_at');
		expect(merged.visitedAt['m1:t1']).toBe(5000);
		expect(merged.workingSince['m1:t2']).toBe(6000);
		expect(merged.completedUnseenAt['m1:t1']).toBeUndefined();
		expect(merged.completedUnseenAt['m1:t3']).toBe(7000);
	});

	it('resolvePrunableMachines keeps only queried machines whose fleet entry is running and not resting', () => {
		const prunable = resolvePrunableMachines(
			['awake', 'stopped', 'frozen', 'paused', 'stopping', 'error', 'unknown'],
			[
				{ slug: 'awake', state: 'running' },
				{ slug: 'unqueried-awake', state: 'running' },
				{ slug: 'stopped', state: 'stopped' },
				{ slug: 'frozen', state: 'running', resting: { since: '2026-12-16T00:00:00Z', tier: 'frozen' } },
				{ slug: 'paused', state: 'running', resting: { since: '2026-12-16T00:00:00Z', tier: 'paused' } },
				{ slug: 'stopping', state: 'stopping' },
				{ slug: 'error', state: 'error' }
			]
		);
		expect(Array.from(prunable)).toEqual(['awake']);

		// Passing an empty loadedMachines set to pruneGoneThreadKeys preserves all keys untouched.
		let state = defaultSidebarOrgState();
		state = createGroup(state, 'Saved', ['stopped:t1', 'frozen:t2'], 1000).state;
		expect(pruneGoneThreadKeys(state, new Set(['stopped:t1']), new Set())).toBe(state);
	});

	it('markThreadVisited advances visitedAt past clock-skewed completedUnseenAt so cleared ticks stay gone', () => {
		const skewedFuture = Date.parse('2026-12-31T06:00:10Z');
		const localNow = Date.parse('2026-12-31T06:00:00Z');
		let state = defaultSidebarOrgState();
		state = {
			...state,
			completedUnseenAt: { 'kanali:t1': skewedFuture }
		};
		const visited = markThreadVisited(state, 'kanali:t1', localNow, '2026-12-31T05:59:55Z');
		expect(visited.completedUnseenAt['kanali:t1']).toBeUndefined();
		expect(visited.visitedAt['kanali:t1']).toBeGreaterThanOrEqual(skewedFuture);
	});

	it('syncVisitedSubagentsForParent clears finished subagent ticks when opening parent, while keeping working subagents live', () => {
		const t0 = Date.parse('2026-12-31T06:00:00Z');
		const t1 = Date.parse('2026-12-31T06:01:00Z');
		const t2 = Date.parse('2026-12-31T06:02:00Z');

		const parent = makeThread({ id: 'p1', status: 'idle', updated_at: '2026-12-31T05:59:00Z' });
		const subDone = makeThread({
			id: 's-done',
			parent_thread_id: 'p1',
			is_subagent: true,
			status: 'idle',
			updated_at: '2026-12-31T06:00:30Z'
		});
		const subWorking = makeThread({
			id: 's-work',
			parent_thread_id: 'p1',
			is_subagent: true,
			status: 'working',
			bucket: 'active',
			updated_at: '2026-12-31T06:00:30Z'
		});

		// Both subagents were working at t0; s-done finishes at t1 while user is elsewhere.
		let state = syncThreadStatusMemory(
			defaultSidebarOrgState(),
			[parent, { ...subDone, status: 'working', bucket: 'active' }, subWorking],
			t0,
			'kanali:other'
		);
		state = syncThreadStatusMemory(state, [parent, subDone, subWorking], t1, 'kanali:other');
		expect(state.completedUnseenAt['kanali:s-done']).toBe(t1);

		// Before opening parent, collapsed attention shows unread_done tick on parent.
		const beforeAttn = resolveCollapsedAttention([subDone], {
			nowMs: t1,
			pendingApprovals: [],
			visitedAt: state.visitedAt,
			workingSince: state.workingSince,
			completedUnseenAt: state.completedUnseenAt
		});
		expect(beforeAttn?.kind).toBe('unread_done');

		// User opens parent p1: finished subagent s-done is marked seen, working subagent s-work is NOT.
		state = markThreadVisited(state, 'kanali:p1', t1 + 1000, parent.updated_at);
		state = syncVisitedSubagentsForParent(state, 'kanali:p1', [subDone, subWorking], t1 + 1000);
		expect(state.completedUnseenAt['kanali:s-done']).toBeUndefined();
		expect(state.visitedAt['kanali:s-done']).toBeGreaterThanOrEqual(t1);
		expect(state.visitedAt['kanali:s-work']).toBeUndefined();

		// User leaves parent p1: collapsed attention on s-done must stay null (tick does NOT resurrect!).
		const afterLeaveAttn = resolveCollapsedAttention([subDone], {
			nowMs: t1 + 2000,
			pendingApprovals: [],
			visitedAt: state.visitedAt,
			workingSince: state.workingSince,
			completedUnseenAt: state.completedUnseenAt
		});
		expect(afterLeaveAttn).toBeNull();

		// Later, s-work finishes while user is away: it MUST trigger a fresh unread_done tick!
		const subWorkFinished = {
			...subWorking,
			status: 'idle' as const,
			bucket: 'ready' as const,
			updated_at: '2026-12-31T06:02:00Z'
		};
		state = syncThreadStatusMemory(state, [parent, subDone, subWorkFinished], t2, 'kanali:other');
		const laterAttn = resolveCollapsedAttention([subDone, subWorkFinished], {
			nowMs: t2,
			pendingApprovals: [],
			visitedAt: state.visitedAt,
			workingSince: state.workingSince,
			completedUnseenAt: state.completedUnseenAt
		});
		expect(laterAttn?.kind).toBe('unread_done');
	});

	it('syncInboxThreadMemory marks finished child subagents seen when leaving a parent thread', () => {
		const t0 = Date.parse('2026-12-31T06:00:00Z');
		const t1 = Date.parse('2026-12-31T06:01:00Z');
		const parent = makeThread({ id: 'p1', status: 'idle', updated_at: '2026-12-31T05:59:00Z' });
		const sub = makeThread({
			id: 's1',
			parent_thread_id: 'p1',
			is_subagent: true,
			status: 'idle',
			updated_at: '2026-12-31T06:00:30Z'
		});
		let state: ReturnType<typeof defaultSidebarOrgState> = {
			...defaultSidebarOrgState(),
			completedUnseenAt: { 'kanali:s1': t0 }
		};
		state = syncInboxThreadMemory(
			state,
			[parent, sub],
			t1,
			'kanali:p1',
			undefined,
			{ 'kanali:p1': [sub] }
		);
		expect(state.completedUnseenAt['kanali:s1']).toBeUndefined();
		expect(state.visitedAt['kanali:s1']).toBeGreaterThanOrEqual(t1);
	});
});
