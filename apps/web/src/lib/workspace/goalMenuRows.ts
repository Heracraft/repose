// The rows of a goal's menu, one list for every place a goal has one: the
// "..." button in the rail (GoalMenu.svelte), a right-click on a goal in the
// rail, on the Goals page and on the goal's own header.
//
// Every row that edits, renames, settles or removes asks the store
// (`openGoalAction`), and the one set of dialogs in the shell answers
// (GoalDialogs.svelte). No row here changes a goal without that dialog.
import { toast } from 'svelte-sonner';
import { SEPARATOR, type ContextMenuInput, type ContextMenuItem } from './contextMenu.svelte';
import { formatWorkspaceError } from './errorCopy';
import { findGoalGroup } from './sidebarOrg';
import { workspaceStore } from './store.svelte';
import type { Goal } from './types';

export interface GoalMenuRowsOptions {
	/** The rail renames a goal's group in place. Without this, Rename opens the dialog. */
	onRename?: () => void;
	/** Leave out "Open": the goal is the open page, or the row itself opens it. */
	omitOpen?: boolean;
}

async function setGoalPaused(goal: Goal, paused: boolean): Promise<void> {
	try {
		if (paused) await workspaceStore.pauseGoal(goal.lead_thread_id, { machine: goal.machine });
		else await workspaceStore.resumeGoal(goal.lead_thread_id, { machine: goal.machine });
	} catch (err) {
		toast.error(
			formatWorkspaceError(err, paused ? 'The goal did not pause.' : 'The goal did not resume.')
		);
	}
}

async function stopGoalAllNow(goal: Goal): Promise<void> {
	try {
		await workspaceStore.stopGoalAll(goal.lead_thread_id, { machine: goal.machine });
	} catch (err) {
		toast.error(formatWorkspaceError(err, 'Could not stop running turns.'));
	}
}

async function resetGoalLeadContext(goal: Goal): Promise<void> {
	try {
		await workspaceStore.rotateGoalConductor(goal.lead_thread_id, {}, { machine: goal.machine });
		toast.success('Lead context reset. Next turn reads a fresh Blackboard.');
	} catch (err) {
		toast.error(formatWorkspaceError(err, 'Could not reset lead context.'));
	}
}

function findInGoalLog(goal: Goal): void {
	workspaceStore.openGoal(goal.lead_thread_id, { machine: goal.machine, view: 'log' });
	workspaceStore.openFindInThread({ mode: 'thread' });
}

/**
 * Open, then edit and toggles, then what to look at, then destructive rows.
 * The rows read the store when they are built, so call this at the click.
 */
export function goalMenuRows(goal: Goal, opts: GoalMenuRowsOptions = {}): ContextMenuInput[] {
	const ids = new Set(goal.thread_ids);
	const openThreads = workspaceStore.threads.filter(
		(t) => t.machine === goal.machine && ids.has(t.id) && !t.settled
	).length;
	const lead = workspaceStore.threads.find(
		(t) => t.machine === goal.machine && t.id === goal.lead_thread_id
	);
	const hasRunningTurns =
		(goal.runtime?.working_count ?? 0) > 0 ||
		workspaceStore.threads.some(
			(t) => t.machine === goal.machine && ids.has(t.id) && !t.settled && t.status === 'working'
		);
	const hasGroup = Boolean(findGoalGroup(workspaceStore.readSidebarOrg().groups, goal));
	const onRename = opts.onRename;

	return [
		!opts.omitOpen && {
			type: 'item',
			id: 'open',
			label: 'Open',
			icon: 'flag',
			run: () => workspaceStore.openGoal(goal.lead_thread_id, { machine: goal.machine })
		},
		SEPARATOR,
		{
			type: 'item',
			id: 'edit',
			label: 'Edit goal',
			icon: 'edit',
			run: () => workspaceStore.openGoalAction('edit', goal)
		},
		!goal.finished_at &&
			(goal.paused_at
				? {
						type: 'item',
						id: 'resume',
						label: 'Resume',
						icon: 'play',
						run: () => setGoalPaused(goal, false)
					}
				: {
						type: 'item',
						id: 'pause',
						label: 'Pause',
						icon: 'pause',
						run: () => setGoalPaused(goal, true)
					}),
		{
			type: 'item',
			id: 'rotate',
			label: 'Reset lead context',
			icon: 'refresh',
			disabled: lead?.status === 'working',
			run: () => resetGoalLeadContext(goal)
		},
		lead?.settled
			? {
					type: 'item',
					id: 'reopen',
					label: 'Reopen',
					icon: 'undo',
					run: () => workspaceStore.reopenGoalThread(goal)
				}
			: {
					type: 'item',
					id: 'done',
					label: 'Mark all done',
					icon: 'check-check',
					disabled: openThreads === 0,
					run: () => workspaceStore.openGoalAction('done', goal)
				},
		{
			type: 'item',
			id: 'rename',
			label: 'Rename',
			icon: 'rename',
			run: () => (onRename && hasGroup ? onRename() : workspaceStore.openGoalAction('rename', goal))
		},
		SEPARATOR,
		{
			type: 'item',
			id: 'changes',
			label: 'All changes',
			icon: 'diff',
			run: () => workspaceStore.openGoalChanges(goal)
		},
		{
			type: 'item',
			id: 'find',
			label: 'Find in log',
			icon: 'search',
			run: () => findInGoalLog(goal)
		},
		!goal.finished_at &&
			hasRunningTurns && {
				type: 'item',
				id: 'stop-all',
				label: 'Stop all now',
				icon: 'stop',
				danger: true,
				run: () => stopGoalAllNow(goal)
			},
		{
			type: 'item',
			id: 'remove',
			label: 'Remove goal',
			icon: 'trash',
			danger: true,
			run: () => workspaceStore.openGoalAction('remove', goal)
		}
	];
}

/** The action rows alone, for a menu that draws no separators (GoalMenu.svelte). */
export function goalMenuItems(goal: Goal, opts: GoalMenuRowsOptions = {}): ContextMenuItem[] {
	return goalMenuRows(goal, opts).filter(
		(row): row is ContextMenuItem => Boolean(row) && (row as ContextMenuItem).type === 'item'
	);
}
