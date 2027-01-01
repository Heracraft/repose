import { threadKeyOf } from './sidebarOrg';
import type { ThreadSummary } from './types';

/** How long an open thread sits untouched before the Idle sweep offers it. */
export const IDLE_SWEEP_THRESHOLD_MS = 3 * 24 * 60 * 60 * 1000;

/** Suggest done shows once a machine has this many threads it may ask about. */
export const SUGGEST_DONE_MIN_CANDIDATES = 5;

export interface SweepOptions {
	nowMs: number;
	/** The open thread stays out of the Idle sweep. */
	activeThreadKey?: string;
	/** True for a thread on a machine that is not running; those rows cannot be selected. */
	isResting?: (thread: ThreadSummary) => boolean;
	thresholdMs?: number;
}

export interface SelectionTarget {
	machine: string;
	id: string;
}

export interface SelectionSummary {
	total: number;
	openCount: number;
	doneCount: number;
	workingCount: number;
	pinnedCount: number;
	targets: SelectionTarget[];
}

function isDone(thread: ThreadSummary): boolean {
	return thread.settled || thread.bucket === 'settled';
}

/** Adds the key when it is missing and removes it when it is there. */
export function toggleSelection(selected: ReadonlySet<string>, key: string): Set<string> {
	const next = new Set(selected);
	if (next.has(key)) next.delete(key);
	else next.add(key);
	return next;
}

/**
 * Adds every row from the anchor to the target, both ends included, in list order.
 * Without an anchor in the list, only the target is added.
 */
export function selectRange(
	selected: ReadonlySet<string>,
	orderedKeys: readonly string[],
	anchorKey: string | null | undefined,
	targetKey: string
): Set<string> {
	const next = new Set(selected);
	const to = orderedKeys.indexOf(targetKey);
	if (to < 0) return next;
	const from = anchorKey ? orderedKeys.indexOf(anchorKey) : -1;
	if (from < 0) {
		next.add(targetKey);
		return next;
	}
	const lo = Math.min(from, to);
	const hi = Math.max(from, to);
	for (let i = lo; i <= hi; i += 1) next.add(orderedKeys[i]);
	return next;
}

/** Drops keys that no selectable thread carries. Returns the same set when nothing changed. */
export function pruneSelection(
	selected: ReadonlySet<string>,
	selectableKeys: Iterable<string>
): ReadonlySet<string> {
	if (selected.size === 0) return selected;
	const allowed = selectableKeys instanceof Set ? selectableKeys : new Set(selectableKeys);
	let dropped = false;
	const next = new Set<string>();
	for (const key of selected) {
		if (allowed.has(key)) next.add(key);
		else dropped = true;
	}
	return dropped ? next : selected;
}

/** Open threads nobody touched for three days: not pinned, not working, not waiting on you. */
export function computeIdleSweepKeys(
	threads: readonly ThreadSummary[],
	opts: SweepOptions
): string[] {
	const threshold = opts.thresholdMs ?? IDLE_SWEEP_THRESHOLD_MS;
	const keys: string[] = [];
	for (const thread of threads) {
		if (isDone(thread) || thread.pinned) continue;
		if (thread.status === 'working' || thread.status === 'needs_you') continue;
		if (opts.isResting?.(thread)) continue;
		const key = threadKeyOf(thread);
		if (key === opts.activeThreadKey) continue;
		const updatedMs = Date.parse(thread.updated_at);
		if (!Number.isFinite(updatedMs)) continue;
		if (opts.nowMs - updatedMs < threshold) continue;
		keys.push(key);
	}
	return keys;
}

/** Every Done thread you can select. */
export function computeDoneSweepKeys(
	threads: readonly ThreadSummary[],
	opts?: Pick<SweepOptions, 'isResting'>
): string[] {
	const keys: string[] = [];
	for (const thread of threads) {
		if (!isDone(thread)) continue;
		if (opts?.isResting?.(thread)) continue;
		keys.push(threadKeyOf(thread));
	}
	return keys;
}

/**
 * The threads Suggest done may ask about, as the machine decides them: open, not pinned, not
 * working, not waiting on you or on a background task, and not the thread you have open.
 */
export function computeSuggestDoneCandidates(
	threads: readonly ThreadSummary[],
	opts?: Pick<SweepOptions, 'activeThreadKey' | 'isResting'>
): ThreadSummary[] {
	const out: ThreadSummary[] = [];
	const seen = new Set<string>();
	for (const thread of threads) {
		if (isDone(thread) || thread.pinned) continue;
		if (thread.status === 'working' || thread.status === 'needs_you') continue;
		if (thread.bucket === 'active' || thread.bucket === 'needs_you') continue;
		if (thread.waiting_background) continue;
		if (opts?.isResting?.(thread)) continue;
		const key = threadKeyOf(thread);
		if (key === opts?.activeThreadKey || seen.has(key)) continue;
		seen.add(key);
		out.push(thread);
	}
	return out;
}

/** The candidates of each machine that has enough of them for Suggest done to be worth a run. */
export function groupSuggestDoneCandidates(
	candidates: readonly ThreadSummary[],
	min: number = SUGGEST_DONE_MIN_CANDIDATES
): Map<string, ThreadSummary[]> {
	const byMachine = new Map<string, ThreadSummary[]>();
	for (const thread of candidates) {
		const list = byMachine.get(thread.machine);
		if (list) list.push(thread);
		else byMachine.set(thread.machine, [thread]);
	}
	for (const [machine, list] of byMachine) {
		if (list.length < min) byMachine.delete(machine);
	}
	return byMachine;
}

export function summarizeSelectedThreads(
	threads: readonly ThreadSummary[],
	selectedKeys: ReadonlySet<string>
): SelectionSummary {
	const summary: SelectionSummary = {
		total: 0,
		openCount: 0,
		doneCount: 0,
		workingCount: 0,
		pinnedCount: 0,
		targets: []
	};
	if (selectedKeys.size === 0) return summary;
	const seen = new Set<string>();
	for (const thread of threads) {
		const key = threadKeyOf(thread);
		if (!selectedKeys.has(key) || seen.has(key)) continue;
		seen.add(key);
		summary.total += 1;
		if (isDone(thread)) summary.doneCount += 1;
		else summary.openCount += 1;
		if (thread.status === 'working') summary.workingCount += 1;
		if (thread.pinned) summary.pinnedCount += 1;
		summary.targets.push({ machine: thread.machine, id: thread.id });
	}
	return summary;
}
