import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { ContextMenuItem } from './contextMenu.svelte';
import { normalizeContextMenu } from './contextMenu.svelte';
import type { Goal, ThreadSummary } from './types';

const { store, toast } = vi.hoisted(() => ({
	store: {
		threads: [] as unknown[],
		groups: [] as unknown[],
		readSidebarOrg: vi.fn(),
		openGoal: vi.fn(),
		openGoalAction: vi.fn(),
		openGoalChanges: vi.fn(),
		openFindInThread: vi.fn(),
		pauseGoal: vi.fn(async () => ({})),
		resumeGoal: vi.fn(async () => ({})),
		stopGoalAll: vi.fn(async () => ({})),
		rotateGoalConductor: vi.fn(async () => ({})),
		reopenGoalThread: vi.fn(async () => {}),
		removeGoal: vi.fn(async () => {}),
		renameGoal: vi.fn(async () => {}),
		markGoalThreadsDone: vi.fn(async () => {})
	},
	toast: Object.assign(vi.fn(), { error: vi.fn(), success: vi.fn() })
}));

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => path }));
vi.mock('svelte-sonner', () => ({ toast }));
vi.mock('./store.svelte', () => ({ workspaceStore: store }));

import { goalMenuItems, goalMenuRows } from './goalMenuRows';

const goal = (over: Partial<Goal> = {}): Goal => ({
	lead_thread_id: 'lead',
	machine: 'm1',
	text: 'Ship it',
	name: 'Ship it',
	now: '',
	steps: [],
	decisions: [],
	thread_ids: ['lead', 'w1'],
	created_at: '2026-12-20T09:00:00Z',
	updated_at: '2026-12-20T09:00:00Z',
	revision: 1,
	...over
});

const thread = (id: string, settled = false) =>
	({ id, machine: 'm1', settled }) as unknown as ThreadSummary;

/** The rows as the menu draws them: ids for items, the type for the rest. */
const shape = (g: Goal, opts?: Parameters<typeof goalMenuRows>[1]) =>
	normalizeContextMenu(goalMenuRows(g, opts)).map((row) =>
		row.type === 'item' ? row.id : row.type
	);

const row = (g: Goal, id: string, opts?: Parameters<typeof goalMenuRows>[1]): ContextMenuItem => {
	const found = goalMenuItems(g, opts).find((item) => item.id === id);
	if (!found) throw new Error(`no row ${id}`);
	return found;
};

beforeEach(() => {
	vi.clearAllMocks();
	store.threads = [thread('lead'), thread('w1')];
	store.groups = [];
	store.readSidebarOrg.mockImplementation(() => ({ groups: store.groups }));
});

describe('goalMenuRows', () => {
	it('lists open, then edits and toggles, then what to look at, then the row that removes', () => {
		expect(shape(goal())).toEqual([
			'open',
			'separator',
			'edit',
			'pause',
			'rotate',
			'done',
			'rename',
			'separator',
			'changes',
			'find',
			'separator',
			'remove'
		]);
	});

	it('offers Stop all now while turns run and disables Reset lead context while lead works', async () => {
		store.threads = [
			{ id: 'lead', machine: 'm1', settled: false, status: 'working' } as unknown as ThreadSummary,
			thread('w1')
		];
		const g = goal();
		expect(shape(g)).toContain('stop-all');
		expect(row(g, 'stop-all').danger).toBe(true);
		expect(row(g, 'rotate').disabled).toBe(true);
		await row(g, 'stop-all').run();
		expect(store.stopGoalAll).toHaveBeenCalledWith('lead', { machine: 'm1' });

		store.threads = [thread('lead'), thread('w1')];
		expect(row(g, 'rotate').disabled).toBe(false);
		await row(g, 'rotate').run();
		expect(store.rotateGoalConductor).toHaveBeenCalledWith('lead', {}, { machine: 'm1' });
	});

	it('leaves Open out where the goal is the open page, with no separator left in front', () => {
		expect(shape(goal(), { omitOpen: true })[0]).toBe('edit');
	});

	it('offers Resume for a paused goal and neither for a finished one', () => {
		expect(shape(goal({ paused_at: '2026-12-20T10:00:00Z' }))).toContain('resume');
		const finished = shape(goal({ finished_at: '2026-12-20T10:00:00Z' }));
		expect(finished).not.toContain('pause');
		expect(finished).not.toContain('resume');
	});

	it('offers Reopen when the lead is done, and disables Mark all done with no open thread', () => {
		store.threads = [thread('lead', true), thread('w1', true)];
		expect(shape(goal())).toContain('reopen');
		expect(shape(goal())).not.toContain('done');

		store.threads = [thread('w1', true)];
		expect(row(goal(), 'done').disabled).toBe(true);
	});

	it('opens the goal, its changes and its log through the store', () => {
		const g = goal();
		void row(g, 'open').run();
		expect(store.openGoal).toHaveBeenCalledWith('lead', { machine: 'm1' });
		void row(g, 'changes').run();
		expect(store.openGoalChanges).toHaveBeenCalledWith(g);
		void row(g, 'find').run();
		expect(store.openGoal).toHaveBeenLastCalledWith('lead', { machine: 'm1', view: 'log' });
		expect(store.openFindInThread).toHaveBeenCalledWith({ mode: 'thread' });
	});

	it('pauses at once and says so when the goal did not pause', async () => {
		store.pauseGoal.mockRejectedValueOnce(new Error('offline'));
		await row(goal(), 'pause').run();
		expect(store.pauseGoal).toHaveBeenCalledWith('lead', { machine: 'm1' });
		expect(toast.error).toHaveBeenCalledTimes(1);
	});

	it('asks through the shell dialogs before it removes, renames or settles', () => {
		const g = goal();
		void row(g, 'remove').run();
		void row(g, 'done').run();
		void row(g, 'edit').run();
		void row(g, 'rename').run();
		expect(store.openGoalAction.mock.calls.map((call) => call[0])).toEqual([
			'remove',
			'done',
			'edit',
			'rename'
		]);
		expect(row(g, 'remove').danger).toBe(true);
		// The dialog runs these, never the menu row.
		expect(store.removeGoal).not.toHaveBeenCalled();
		expect(store.markGoalThreadsDone).not.toHaveBeenCalled();
		expect(store.renameGoal).not.toHaveBeenCalled();
	});

	it('renames in place only where the goal has a group in the rail', () => {
		const onRename = vi.fn();
		void row(goal(), 'rename', { onRename }).run();
		expect(onRename).not.toHaveBeenCalled();
		expect(store.openGoalAction).toHaveBeenCalledWith('rename', expect.anything());

		store.groups = [{ id: 'g1', threadKeys: ['m1:lead'] }];
		void row(goal(), 'rename', { onRename }).run();
		expect(onRename).toHaveBeenCalledTimes(1);
	});
});
