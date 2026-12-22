/* eslint-disable svelte/prefer-svelte-reactivity -- the selection is $state.raw and replaced whole; the other sets are local */
// Select mode for the thread lists (DECISIONS I-2632): the rail and the phone inbox each
// hold one ThreadBulkSelect, which owns the selection and runs the bulk actions.
import { toast } from 'svelte-sonner';
import {
	assignThreadToGroup,
	createGroup,
	findGroupForThread,
	makeThreadKey,
	setGroupCollapsed,
	threadKeyOf,
	type SidebarOrgState,
	type ThreadGroup
} from './sidebarOrg';
import { workspaceStore } from './store.svelte';
import {
	computeDoneSweepKeys,
	computeIdleSweepKeys,
	pruneSelection,
	selectRange,
	summarizeSelectedThreads,
	toggleSelection,
	type SelectionSummary,
	type SelectionTarget
} from './threadSelection';
import type { BatchThreadAction, ThreadSummary } from './types';

export interface BulkSelectHost {
	/** Every thread the list offers for selection: it matches the filter and its machine runs. */
	selectable: () => readonly ThreadSummary[];
	/** Keys of the selectable rows on screen, top to bottom. Shift-click walks this list. */
	orderedKeys: () => readonly string[];
	activeThreadKey: () => string | undefined;
	readOrg: () => SidebarOrgState;
	commitOrg: (next: SidebarOrgState) => void;
	/** Opens whatever hides the swept rows, so you see them before you act. */
	reveal?: (keys: readonly string[], kind: SweepKind) => void;
	/** Runs after New group made a group from the selection. */
	onGroupCreated?: (group: ThreadGroup) => void;
	/** Runs when Select mode starts, to close menus and hover cards. */
	onEnter?: () => void;
}

export type SweepKind = 'idle' | 'done';

interface BatchOutcome {
	succeeded: SelectionTarget[];
	failed: Array<SelectionTarget & { error: string }>;
}

function threadsNoun(count: number): string {
	return count === 1 ? '1 thread' : `${count} threads`;
}

function settleVerb(action: 'settle' | 'reopen', count: number): string {
	return action === 'settle' ? `Marked ${threadsNoun(count)} done` : `Reopened ${threadsNoun(count)}`;
}

function firstError(outcome: BatchOutcome): string {
	return outcome.failed[0]?.error || 'Request failed';
}

async function undoSettle(targets: SelectionTarget[], action: 'settle' | 'reopen'): Promise<void> {
	const inverse = action === 'settle' ? 'reopen' : 'settle';
	const res = await workspaceStore.batchThreads(targets, inverse);
	if (res.failed.length > 0) {
		toast.error(`Could not undo ${threadsNoun(res.failed.length)}: ${firstError(res)}`);
	}
}

/**
 * Marks threads done or reopens them in one request per machine, then says what happened.
 * The toast carries Undo for the threads that changed.
 */
export async function settleThreadsInBulk(
	targets: SelectionTarget[],
	action: 'settle' | 'reopen' = 'settle'
): Promise<BatchOutcome> {
	if (targets.length === 0) return { succeeded: [], failed: [] };
	const res = await workspaceStore.batchThreads(targets, action);
	const done = res.succeeded.length;
	if (done > 0) {
		const undo = {
			label: 'Undo',
			onClick: () => {
				void undoSettle(res.succeeded, action);
			}
		};
		if (res.failed.length === 0) {
			toast(settleVerb(action, done), { action: undo });
		} else {
			toast.error(`${settleVerb(action, done)}. ${res.failed.length} failed: ${firstError(res)}`, {
				action: undo
			});
		}
	} else if (res.failed.length > 0) {
		toast.error(
			`Could not ${action === 'settle' ? 'mark' : 'reopen'} ${threadsNoun(res.failed.length)}${
				action === 'settle' ? ' done' : ''
			}: ${firstError(res)}`
		);
	}
	return res;
}

/** A name for a group made from several threads: the branch or machine they share. */
function sharedGroupName(threads: readonly ThreadSummary[]): string {
	const first = threads[0];
	if (!first) return 'New group';
	const branch = first.branch;
	if (
		branch &&
		branch !== 'main' &&
		branch !== 'master' &&
		threads.every((t) => t.branch === branch)
	) {
		return branch;
	}
	if (threads.every((t) => t.machine === first.machine)) return first.machine;
	return 'New group';
}

export class ThreadBulkSelect {
	#host: BulkSelectHost;

	active = $state(false);
	selected = $state.raw<ReadonlySet<string>>(new Set());
	/** The bulk action in flight; rows and buttons hold still until it answers. */
	busy = $state<BatchThreadAction | null>(null);
	confirmingDelete = $state(false);
	groupMenuOpen = $state(false);
	/** The counts the delete dialog shows, held still while the delete runs. */
	#deleteCounts = $state.raw<SelectionSummary | null>(null);
	#anchor: string | null = null;

	summary = $derived.by(() => summarizeSelectedThreads(this.#host.selectable(), this.selected));
	idleKeys = $derived.by(() =>
		this.active
			? computeIdleSweepKeys(this.#host.selectable(), {
					nowMs: workspaceStore.nowMs,
					activeThreadKey: this.#host.activeThreadKey()
				})
			: []
	);
	doneKeys = $derived.by(() => (this.active ? computeDoneSweepKeys(this.#host.selectable()) : []));

	constructor(host: BulkSelectHost) {
		this.#host = host;
	}

	get count(): number {
		return this.summary.total;
	}

	/** Mark done while any selected thread is open; Reopen when all of them are Done. */
	get settleAction(): 'settle' | 'reopen' {
		return this.summary.total > 0 && this.summary.openCount === 0 ? 'reopen' : 'settle';
	}

	get deleteCounts(): SelectionSummary {
		return this.#deleteCounts ?? this.summary;
	}

	get anyGrouped(): boolean {
		const groups = this.#host.readOrg().groups;
		for (const key of this.selected) {
			if (findGroupForThread(groups, key)) return true;
		}
		return false;
	}

	isSelected(key: string): boolean {
		return this.selected.has(key);
	}

	sweepPressed(kind: SweepKind): boolean {
		const keys = kind === 'idle' ? this.idleKeys : this.doneKeys;
		return keys.length > 0 && keys.every((k) => this.selected.has(k));
	}

	#isSelectableKey(key: string): boolean {
		return this.#host.selectable().some((t) => threadKeyOf(t) === key);
	}

	enter(key?: string): void {
		if (!this.active) {
			this.active = true;
			this.#anchor = null;
			this.#host.onEnter?.();
		}
		if (key && this.#isSelectableKey(key) && !this.selected.has(key)) {
			this.selected = toggleSelection(this.selected, key);
			this.#anchor = key;
		}
	}

	exit(): void {
		if (this.busy) return;
		this.active = false;
		this.selected = new Set();
		this.#anchor = null;
		this.groupMenuOpen = false;
		this.confirmingDelete = false;
		this.#deleteCounts = null;
	}

	toggle(key: string): void {
		if (this.busy || !this.#isSelectableKey(key)) return;
		if (!this.active) this.enter();
		this.selected = toggleSelection(this.selected, key);
		this.#anchor = key;
	}

	/** Selects from the anchor to this row. The open thread stands in for a missing anchor. */
	rangeTo(key: string): void {
		if (this.busy || !this.#isSelectableKey(key)) return;
		const wasActive = this.active;
		if (!wasActive) this.enter();
		const ordered = this.#host.orderedKeys();
		let anchor = this.#anchor;
		if (!anchor && !wasActive) anchor = this.#host.activeThreadKey() ?? null;
		if (anchor && !ordered.includes(anchor)) anchor = null;
		this.selected = selectRange(this.selected, ordered, anchor, key);
		if (!anchor) this.#anchor = key;
		else this.#anchor = anchor;
	}

	/**
	 * A click on a thread row. Returns true when Select mode took the click, so the caller
	 * leaves the thread closed.
	 */
	handleRowClick(e: MouseEvent, key: string, selectable: boolean): boolean {
		const modifier = e.metaKey || e.ctrlKey;
		if (!this.active && !modifier && !e.shiftKey) return false;
		if (!this.active && !selectable) return false;
		e.preventDefault();
		if (!selectable) return true;
		if (e.shiftKey) this.rangeTo(key);
		else this.toggle(key);
		return true;
	}

	/** Checks the rows a sweep matches; a second press on a full sweep unchecks them. */
	sweep(kind: SweepKind): void {
		if (this.busy) return;
		const keys = kind === 'idle' ? this.idleKeys : this.doneKeys;
		if (keys.length === 0) return;
		const next = new Set(this.selected);
		if (this.sweepPressed(kind)) {
			for (const key of keys) next.delete(key);
		} else {
			for (const key of keys) next.add(key);
			this.#host.reveal?.(keys, kind);
		}
		this.selected = next;
		this.#anchor = null;
	}

	clear(): void {
		if (this.busy) return;
		this.selected = new Set();
		this.#anchor = null;
		this.groupMenuOpen = false;
	}

	/** Drops selected threads that left the list. The component runs this in an effect. */
	prune(): void {
		if (!this.active || this.busy) return;
		const keys = new Set(this.#host.selectable().map(threadKeyOf));
		const next = pruneSelection(this.selected, keys);
		if (next !== this.selected) this.selected = next;
		if (this.#anchor && !keys.has(this.#anchor)) this.#anchor = null;
		if (next.size === 0) {
			this.groupMenuOpen = false;
			this.confirmingDelete = false;
		}
	}

	/** Escape closes the group menu first, then Select mode. False leaves the key to others. */
	handleEscape(): boolean {
		if (!this.active) return false;
		if (this.confirmingDelete) return false;
		if (this.busy) return true;
		if (this.groupMenuOpen) {
			this.groupMenuOpen = false;
			return true;
		}
		this.exit();
		return true;
	}

	#selectedThreads(): ThreadSummary[] {
		return this.#host.selectable().filter((t) => this.selected.has(threadKeyOf(t)));
	}

	#keepOnlyFailed(outcome: BatchOutcome): void {
		if (outcome.failed.length === 0) {
			this.exit();
			return;
		}
		this.selected = new Set(outcome.failed.map((t) => makeThreadKey(t.machine, t.id)));
		this.#anchor = null;
	}

	async settleSelected(): Promise<void> {
		if (this.busy || this.count === 0) return;
		const action = this.settleAction;
		const wantDone = action === 'reopen';
		const targets = this.#selectedThreads()
			.filter((t) => (t.settled || t.bucket === 'settled') === wantDone)
			.map((t) => ({ machine: t.machine, id: t.id }));
		if (targets.length === 0) return;
		this.groupMenuOpen = false;
		this.busy = action;
		let outcome: BatchOutcome;
		try {
			outcome = await settleThreadsInBulk(targets, action);
		} finally {
			this.busy = null;
		}
		this.#keepOnlyFailed(outcome);
	}

	requestDelete(): void {
		if (this.busy || this.count === 0) return;
		this.groupMenuOpen = false;
		this.#deleteCounts = null;
		this.confirmingDelete = true;
	}

	cancelDelete(): void {
		if (this.busy) return;
		this.confirmingDelete = false;
	}

	async confirmDelete(): Promise<void> {
		if (this.busy) return;
		const counts = this.summary;
		if (counts.total === 0) {
			this.confirmingDelete = false;
			return;
		}
		this.#deleteCounts = counts;
		this.busy = 'delete';
		let outcome: BatchOutcome;
		try {
			outcome = await workspaceStore.batchThreads(counts.targets, 'delete');
		} finally {
			this.busy = null;
			this.confirmingDelete = false;
			this.#deleteCounts = null;
		}

		if (outcome.succeeded.length > 0) {
			const org = this.#host.readOrg();
			let next = org;
			for (const t of outcome.succeeded) {
				next = assignThreadToGroup(next, makeThreadKey(t.machine, t.id), null);
			}
			if (next !== org) this.#host.commitOrg(next);
		}

		const deleted = outcome.succeeded.length;
		if (outcome.failed.length === 0) {
			toast(`Deleted ${threadsNoun(deleted)}`);
		} else if (deleted > 0) {
			toast.error(
				`Deleted ${threadsNoun(deleted)}. ${outcome.failed.length} failed: ${firstError(outcome)}`
			);
		} else {
			toast.error(`Could not delete ${threadsNoun(outcome.failed.length)}: ${firstError(outcome)}`);
		}
		this.#keepOnlyFailed(outcome);
	}

	/** Moves every selected thread into one group, or out of its group, in one commit. */
	moveToGroup(groupId: string | null): void {
		if (this.busy) return;
		const keys = this.#selectedThreads().map(threadKeyOf);
		this.groupMenuOpen = false;
		if (keys.length === 0) return;
		const org = this.#host.readOrg();
		const target = groupId ? org.groups.find((g) => g.id === groupId) : undefined;
		if (groupId && !target) {
			toast.error('That group no longer exists');
			return;
		}
		let next = org;
		for (const key of keys) next = assignThreadToGroup(next, key, groupId);
		if (target?.collapsed && next !== org) next = setGroupCollapsed(next, target.id, false);
		if (next !== org) this.#host.commitOrg(next);

		if (target) {
			const members = new Set(next.groups.find((g) => g.id === target.id)?.threadKeys ?? []);
			const left = keys.filter((k) => !members.has(k)).length;
			if (left > 0) {
				toast.error(
					`${target.name} is full. ${threadsNoun(left)} stayed where ${left === 1 ? 'it was' : 'they were'}.`
				);
			} else {
				toast(`Moved ${threadsNoun(keys.length)} to ${target.name}`);
			}
		} else if (next !== org) {
			toast(`Removed ${threadsNoun(keys.length)} from ${keys.length === 1 ? 'its group' : 'groups'}`);
		}
		this.exit();
	}

	createGroupFromSelection(): void {
		if (this.busy) return;
		const threads = this.#selectedThreads();
		this.groupMenuOpen = false;
		if (threads.length === 0) return;
		const res = createGroup(this.#host.readOrg(), sharedGroupName(threads), threads.map(threadKeyOf));
		if (!res.group) {
			toast.error('Group limit reached');
			return;
		}
		this.#host.commitOrg(res.state);
		const group = res.group;
		this.exit();
		if (this.#host.onGroupCreated) this.#host.onGroupCreated(group);
		else toast(`Added ${threadsNoun(group.threadKeys.length)} to ${group.name}`);
	}
}

/** The phone inbox's Select mode, set while the inbox is mounted so its header can toggle it. */
export const inboxBulkSelect = $state<{ current: ThreadBulkSelect | null }>({ current: null });
