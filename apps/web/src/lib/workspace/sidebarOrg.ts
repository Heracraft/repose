import { wakeWords, type WakeTier } from '$lib/frozen';
import { isCompacting } from './compaction';
import { isPromptDerivedGoalTitle, isUsableGoalLeadTitle } from './goals';
import { matchThreadQuery } from './threadMatch';
import { heldRow } from './usageLimits';
import type {
	Goal,
	Machine,
	PendingApproval,
	RailSortMode,
	ThreadSummary
} from './types';

export const SIDEBAR_ORG_STORAGE_KEY = 'repose.ws.sidebarOrg.v1';
export const MAX_GROUPS = 40;
export const MAX_GOAL_GROUPS = 200;
export const MAX_GROUP_NAME_CHARS = 48;
export const MAX_MEMBERS_PER_GROUP = 100;
export const MAX_VISITED_ENTRIES = 500;
export const MAX_WORKING_SINCE_ENTRIES = 200;

export const SETTLED_INITIAL_PAGE = 10;
export const SETTLED_PAGE_STEP = 25;

export interface ThreadGroup {
	id: string;
	name: string;
	pinned: boolean;
	collapsed: boolean;
	threadKeys: string[];
	createdAt: string;
	updatedAt: string;
}

export interface SidebarOrgState {
	version: 1;
	/** Round-trips for older clients; the rail no longer reads it (DECISIONS I-2621). */
	sortMode: RailSortMode;
	groups: ThreadGroup[];
	/** Maps threadKey -> epoch ms when the user last visited/opened the thread. */
	visitedAt: Record<string, number>;
	/** Maps threadKey -> epoch ms when the thread was first observed working in its current run. */
	workingSince: Record<string, number>;
	/** Maps threadKey -> epoch ms when a thread transitioned from working to idle while unread. */
	completedUnseenAt: Record<string, number>;
}

export type ThreadStatusKind =
	| 'approval'
	| 'input'
	| 'failed'
	| 'working'
	| 'unread_done'
	| 'idle';

export type RecedeLevel = 'none' | 'subtle' | 'muted';

export interface ResolvedThreadStatus {
	kind: ThreadStatusKind;
	priority: number;
	recede: RecedeLevel;
	label: string;
	elapsedLabel?: string;
	relativeLabel: string;
	/** The work is a context compaction: the row names it and shows no time. */
	compacting?: boolean;
	/**
	 * A usage limit holds the thread: the row says what it waits for, in a
	 * narrow slot and as one line, for as long as the hold lasts.
	 */
	held?: { short: string; line: string; needsPerson: boolean };
}

export interface CollapsedAttention {
	kind: Exclude<ThreadStatusKind, 'idle'>;
	priority: number;
	count: number;
	label: string;
}

export interface StatusContext {
	nowMs: number;
	activeThreadKey?: string;
	wakingThreadKey?: string;
	/** The tier its machine comes back from; picks Resuming, Thawing or Starting. */
	wakingTier?: WakeTier;
	pendingApprovals: PendingApproval[];
	/** The thread's machine is stopped: it continues nothing until the person starts it. */
	isThreadStopped?: (thread: ThreadSummary) => boolean;
	/** The clock of the thread's machine, when the daemon has said it. */
	machineNowMs?: (thread: ThreadSummary) => number;
	isThreadResting?: (thread: ThreadSummary) => boolean;
	visitedAt: Record<string, number>;
	workingSince: Record<string, number>;
	completedUnseenAt?: Record<string, number>;
}

export const STATUS_PRIORITY: Record<ThreadStatusKind, number> = {
	approval: 6,
	input: 5,
	failed: 4,
	working: 3,
	unread_done: 2,
	idle: 1
};

export function makeThreadKey(machine: string, threadId: string): string {
	return `${machine}:${threadId}`;
}

export function threadKeyOf(thread: Pick<ThreadSummary, 'machine' | 'id'>): string {
	return `${thread.machine}:${thread.id}`;
}

export function defaultSidebarOrgState(): SidebarOrgState {
	return {
		version: 1,
		sortMode: 'updated_at',
		groups: [],
		visitedAt: {},
		workingSince: {},
		completedUnseenAt: {}
	};
}

function getStorage(storage?: Storage | null): Storage | null {
	if (storage !== undefined) return storage;
	try {
		if (typeof window === 'undefined') return null;
		return window.localStorage ?? null;
	} catch {
		return null;
	}
}

function clampTimestampRecord(
	raw: unknown,
	maxEntries: number
): Record<string, number> {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
	const entries: [string, number][] = [];
	for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
		if (typeof k === 'string' && k.length > 0 && typeof v === 'number' && Number.isFinite(v) && v >= 0) {
			entries.push([k, v]);
		}
	}
	if (entries.length <= maxEntries) {
		return Object.fromEntries(entries);
	}
	entries.sort((a, b) => b[1] - a[1]);
	return Object.fromEntries(entries.slice(0, maxEntries));
}

export function sanitizeGroupName(name: string): string {
	return name.replace(/\s+/g, ' ').trim().slice(0, MAX_GROUP_NAME_CHARS);
}

export function isGoalGroupId(id: string): boolean {
	return id.startsWith('goal-');
}

function sanitizeGroups(raw: unknown): ThreadGroup[] {
	if (!Array.isArray(raw)) return [];
	const seenIds = new Set<string>();
	const claimedThreads = new Set<string>();
	const groups: ThreadGroup[] = [];
	let userCount = 0;
	let goalCount = 0;
	for (const item of raw) {
		if (!item || typeof item !== 'object') continue;
		const rec = item as Record<string, unknown>;
		const id = typeof rec.id === 'string' && rec.id.trim() ? rec.id.trim() : '';
		const name = typeof rec.name === 'string' ? sanitizeGroupName(rec.name) : '';
		if (!id || !name || seenIds.has(id)) continue;
		if (isGoalGroupId(id)) {
			if (goalCount >= MAX_GOAL_GROUPS) continue;
			goalCount += 1;
		} else {
			if (userCount >= MAX_GROUPS) continue;
			userCount += 1;
		}
		seenIds.add(id);

		const threadKeys: string[] = [];
		if (Array.isArray(rec.threadKeys)) {
			for (const k of rec.threadKeys) {
				if (threadKeys.length >= MAX_MEMBERS_PER_GROUP) break;
				if (typeof k === 'string' && k.includes(':') && !claimedThreads.has(k)) {
					claimedThreads.add(k);
					threadKeys.push(k);
				}
			}
		}
		const nowIso = new Date().toISOString();
		groups.push({
			id,
			name,
			pinned: Boolean(rec.pinned),
			collapsed: Boolean(rec.collapsed),
			threadKeys,
			createdAt: typeof rec.createdAt === 'string' && rec.createdAt ? rec.createdAt : nowIso,
			updatedAt: typeof rec.updatedAt === 'string' && rec.updatedAt ? rec.updatedAt : nowIso
		});
	}
	return groups;
}

/**
 * Reads the monotonic local writer revision stamped onto `SIDEBAR_ORG_STORAGE_KEY`.
 * Returns `0` when absent or written by a legacy/pre-sync tab that does not stamp `_writerRev`.
 */
export function readSidebarOrgWriterRev(rawOrStorage?: string | Storage | null): number {
	let raw: string | null = null;
	if (typeof rawOrStorage === 'string') {
		raw = rawOrStorage;
	} else {
		const store = getStorage(rawOrStorage);
		if (!store) return 0;
		try {
			raw = store.getItem(SIDEBAR_ORG_STORAGE_KEY);
		} catch {
			return 0;
		}
	}
	if (!raw) return 0;
	try {
		const parsed = JSON.parse(raw) as Record<string, unknown>;
		if (!parsed || typeof parsed !== 'object') return 0;
		const rev = parsed._writerRev;
		return typeof rev === 'number' && Number.isFinite(rev) && rev > 0 ? Math.trunc(rev) : 0;
	} catch {
		return 0;
	}
}

/**
 * Merges a stale/legacy cross-tab write into our trusted structural sidebar org
 * state. Preserves `groups` and `sortMode` from `trusted`
 * so an older unrefreshed browser window cannot wipe newly created groups when
 * it flushes passive `visitedAt` / `workingSince` updates to `localStorage`.
 */
export function mergeLegacySidebarOrgWrite(
	trusted: SidebarOrgState,
	legacyIncoming: SidebarOrgState
): SidebarOrgState {
	const mergedVisited: Record<string, number> = { ...trusted.visitedAt };
	for (const [k, v] of Object.entries(legacyIncoming.visitedAt)) {
		const prev = mergedVisited[k];
		if (prev === undefined || v > prev) {
			mergedVisited[k] = v;
		}
	}
	const visitedAt = clampTimestampRecord(mergedVisited, MAX_VISITED_ENTRIES);

	const mergedWorking: Record<string, number> = { ...trusted.workingSince };
	for (const [k, v] of Object.entries(legacyIncoming.workingSince)) {
		const prev = mergedWorking[k];
		if (prev === undefined || v > prev) {
			mergedWorking[k] = v;
		}
	}
	const workingSince = clampTimestampRecord(mergedWorking, MAX_WORKING_SINCE_ENTRIES);

	const completedUnseenAt: Record<string, number> = {};
	for (const [k, ts] of Object.entries(trusted.completedUnseenAt)) {
		if ((visitedAt[k] ?? -1) < ts) {
			completedUnseenAt[k] = ts;
		}
	}

	return {
		...trusted,
		visitedAt,
		workingSince,
		completedUnseenAt: clampTimestampRecord(completedUnseenAt, MAX_WORKING_SINCE_ENTRIES)
	};
}

export function loadSidebarOrgState(storage?: Storage | null): SidebarOrgState {
	const store = getStorage(storage);
	if (!store) return defaultSidebarOrgState();
	try {
		const raw = store.getItem(SIDEBAR_ORG_STORAGE_KEY);
		if (!raw) return defaultSidebarOrgState();
		const parsed = JSON.parse(raw) as Record<string, unknown>;
		if (!parsed || typeof parsed !== 'object') return defaultSidebarOrgState();
		const sortMode: RailSortMode = parsed.sortMode === 'created_at' ? 'created_at' : 'updated_at';
		return {
			version: 1,
			sortMode,
			groups: sanitizeGroups(parsed.groups),
			visitedAt: clampTimestampRecord(parsed.visitedAt, MAX_VISITED_ENTRIES),
			workingSince: clampTimestampRecord(parsed.workingSince, MAX_WORKING_SINCE_ENTRIES),
			completedUnseenAt: clampTimestampRecord(parsed.completedUnseenAt, MAX_WORKING_SINCE_ENTRIES)
		};
	} catch {
		return defaultSidebarOrgState();
	}
}

export function saveSidebarOrgState(
	state: SidebarOrgState,
	storage?: Storage | null,
	minWriterRev = 0
): void {
	const store = getStorage(storage);
	if (!store) return;
	const prevRev = Math.max(readSidebarOrgWriterRev(store), Math.max(0, Math.trunc(minWriterRev)));
	const bounded: SidebarOrgState & { _writerRev: number } = {
		version: 1,
		sortMode: state.sortMode === 'created_at' ? 'created_at' : 'updated_at',
		groups: sanitizeGroups(state.groups),
		visitedAt: clampTimestampRecord(state.visitedAt, MAX_VISITED_ENTRIES),
		workingSince: clampTimestampRecord(state.workingSince, MAX_WORKING_SINCE_ENTRIES),
		completedUnseenAt: clampTimestampRecord(state.completedUnseenAt, MAX_WORKING_SINCE_ENTRIES),
		_writerRev: prevRev + 1
	};
	try {
		store.setItem(SIDEBAR_ORG_STORAGE_KEY, JSON.stringify(bounded));
	} catch {
		// Ignore storage quota or privacy mode errors.
	}
}

function generateGroupId(existing: ThreadGroup[], nowMs: number): string {
	const ids = new Set(existing.map((g) => g.id));
	let seq = existing.length + 1;
	let candidate = `grp-${nowMs.toString(36)}-${seq}`;
	while (ids.has(candidate)) {
		seq += 1;
		candidate = `grp-${nowMs.toString(36)}-${seq}`;
	}
	return candidate;
}

export function createGroup(
	state: SidebarOrgState,
	rawName: string,
	initialThreadKeys: string[] = [],
	nowMs = Date.now(),
	/** A caller that can name the same group from two browsers passes its id; a taken id makes nothing. */
	id?: string
): { state: SidebarOrgState; group: ThreadGroup | null } {
	const name = sanitizeGroupName(rawName);
	if (!name) {
		return { state, group: null };
	}
	// Auto-managed goal groups (`goal-*`) do not consume the user's MAX_GROUPS budget (UX-24).
	const isGoal = Boolean(id && isGoalGroupId(id));
	const count = state.groups.filter((g) => isGoalGroupId(g.id) === isGoal).length;
	if (count >= (isGoal ? MAX_GOAL_GROUPS : MAX_GROUPS)) {
		return { state, group: null };
	}
	if (id && state.groups.some((g) => g.id === id)) {
		return { state, group: null };
	}
	const uniqueKeys = Array.from(new Set(initialThreadKeys.filter((k) => k.includes(':')))).slice(
		0,
		MAX_MEMBERS_PER_GROUP
	);
	const keySet = new Set(uniqueKeys);
	const nowIso = new Date(nowMs).toISOString();
	const group: ThreadGroup = {
		id: id || generateGroupId(state.groups, nowMs),
		name,
		pinned: false,
		collapsed: false,
		threadKeys: uniqueKeys,
		createdAt: nowIso,
		updatedAt: nowIso
	};
	const updatedExisting =
		keySet.size > 0
			? state.groups.map((g) => {
					const filtered = g.threadKeys.filter((k) => !keySet.has(k));
					return filtered.length === g.threadKeys.length ? g : { ...g, threadKeys: filtered };
				})
			: state.groups;
	return {
		state: {
			...state,
			groups: [...updatedExisting, group]
		},
		group
	};
}

export function renameGroup(
	state: SidebarOrgState,
	groupId: string,
	rawName: string,
	nowMs = Date.now()
): SidebarOrgState {
	const name = sanitizeGroupName(rawName);
	if (!name) return state;
	let changed = false;
	const nowIso = new Date(nowMs).toISOString();
	const groups = state.groups.map((g) => {
		if (g.id !== groupId) return g;
		if (g.name === name) return g;
		changed = true;
		return { ...g, name, updatedAt: nowIso };
	});
	return changed ? { ...state, groups } : state;
}

export function toggleGroupPinned(
	state: SidebarOrgState,
	groupId: string,
	nowMs = Date.now()
): SidebarOrgState {
	let changed = false;
	const nowIso = new Date(nowMs).toISOString();
	const groups = state.groups.map((g) => {
		if (g.id !== groupId) return g;
		changed = true;
		return { ...g, pinned: !g.pinned, updatedAt: nowIso };
	});
	return changed ? { ...state, groups } : state;
}

export function toggleGroupCollapsed(
	state: SidebarOrgState,
	groupId: string
): SidebarOrgState {
	let changed = false;
	const groups = state.groups.map((g) => {
		if (g.id !== groupId) return g;
		changed = true;
		return { ...g, collapsed: !g.collapsed };
	});
	return changed ? { ...state, groups } : state;
}

export function setGroupCollapsed(
	state: SidebarOrgState,
	groupId: string,
	collapsed: boolean
): SidebarOrgState {
	let changed = false;
	const groups = state.groups.map((g) => {
		if (g.id !== groupId || g.collapsed === collapsed) return g;
		changed = true;
		return { ...g, collapsed };
	});
	return changed ? { ...state, groups } : state;
}

export function assignThreadToGroup(
	state: SidebarOrgState,
	threadKey: string,
	targetGroupId: string | null,
	nowMs = Date.now()
): SidebarOrgState {
	if (!threadKey.includes(':')) return state;
	if (targetGroupId !== null) {
		const target = state.groups.find((g) => g.id === targetGroupId);
		if (!target) return state;
		if (target.threadKeys.includes(threadKey)) return state;
		if (target.threadKeys.length >= MAX_MEMBERS_PER_GROUP) return state;
	}
	let changed = false;
	const nowIso = new Date(nowMs).toISOString();
	const groups = state.groups.map((g) => {
		const has = g.threadKeys.includes(threadKey);
		if (g.id === targetGroupId) {
			if (has) return g;
			changed = true;
			return {
				...g,
				threadKeys: [...g.threadKeys, threadKey],
				updatedAt: nowIso
			};
		}
		if (!has) return g;
		changed = true;
		return {
			...g,
			threadKeys: g.threadKeys.filter((k) => k !== threadKey),
			updatedAt: nowIso
		};
	});
	return changed ? { ...state, groups } : state;
}

export function ungroupGroup(state: SidebarOrgState, groupId: string): SidebarOrgState {
	const groups = state.groups.filter((g) => g.id !== groupId);
	if (groups.length === state.groups.length) return state;
	return { ...state, groups };
}

export function orderedGroups(groups: readonly ThreadGroup[]): ThreadGroup[] {
	return [...groups.filter((g) => g.pinned), ...groups.filter((g) => !g.pinned)];
}

export function reorderGroup(
	state: SidebarOrgState,
	sourceGroupId: string,
	targetGroupId: string,
	position: 'before' | 'after'
): SidebarOrgState {
	if (sourceGroupId === targetGroupId) return state;
	const visible = orderedGroups(state.groups);
	const source = visible.find((g) => g.id === sourceGroupId);
	const target = visible.find((g) => g.id === targetGroupId);
	if (!source || !target) return state;

	const movedSource =
		source.pinned === target.pinned ? source : { ...source, pinned: target.pinned };
	const withoutSource = visible.filter((g) => g.id !== sourceGroupId);
	const targetIdx = withoutSource.findIndex((g) => g.id === targetGroupId);
	if (targetIdx < 0) return state;

	const insertIdx = position === 'before' ? targetIdx : targetIdx + 1;
	const next = [
		...withoutSource.slice(0, insertIdx),
		movedSource,
		...withoutSource.slice(insertIdx)
	];

	const unchanged =
		next.length === visible.length &&
		next.every((g, i) => g.id === visible[i].id && g.pinned === visible[i].pinned);
	if (unchanged) return state;
	return { ...state, groups: next };
}

export function moveGroupByStep(
	state: SidebarOrgState,
	groupId: string,
	delta: -1 | 1
): SidebarOrgState {
	const visible = orderedGroups(state.groups);
	const idx = visible.findIndex((g) => g.id === groupId);
	if (idx < 0) return state;
	const targetIdx = idx + delta;
	if (targetIdx < 0 || targetIdx >= visible.length) return state;
	if (visible[targetIdx].pinned !== visible[idx].pinned) return state;

	const next = [...visible];
	const tmp = next[idx];
	next[idx] = next[targetIdx];
	next[targetIdx] = tmp;
	return { ...state, groups: next };
}

export function findGroupForThread(
	groups: ThreadGroup[],
	threadKey: string
): ThreadGroup | undefined {
	return groups.find((g) => g.threadKeys.includes(threadKey));
}

/**
 * Returns the exact set of machine slugs safe for stale thread-key pruning:
 * only machines that both succeeded in the latest live `/threads` fetch
 * (`queriedMachines`) AND are currently awake (`state === 'running' && !resting`)
 * in the fleet list. Stopped, frozen, paused, resting, transitional, error,
 * unknown, and failed/timed-out machines are always excluded.
 */
export function resolvePrunableMachines(
	queriedMachines: readonly string[],
	machines: readonly Pick<Machine, 'slug' | 'state' | 'resting'>[]
): Set<string> {
	if (queriedMachines.length === 0 || machines.length === 0) {
		return new Set();
	}
	const awakeSlugs = new Set<string>();
	for (const m of machines) {
		if (m.state === 'running' && !m.resting) {
			awakeSlugs.add(m.slug);
		}
	}
	const prunable = new Set<string>();
	for (const slug of queriedMachines) {
		if (awakeSlugs.has(slug)) {
			prunable.add(slug);
		}
	}
	return prunable;
}

function machineOfThreadKey(key: string): string {
	const colon = key.indexOf(':');
	return colon > 0 ? key.slice(0, colon) : '';
}

/** Every thread key the sidebar state holds, in a group or a timestamp map. */
export function sidebarOrgThreadKeys(state: SidebarOrgState): Set<string> {
	return new Set([
		...state.groups.flatMap((g) => g.threadKeys),
		...Object.keys(state.visitedAt),
		...Object.keys(state.workingSince),
		...Object.keys(state.completedUnseenAt)
	]);
}

/**
 * The saved keys a machine's thread list proves deleted: held before the list
 * was requested, and absent from it. A key saved after the request may name a
 * thread newer than the list, so its absence proves nothing. Machines outside
 * `listedMachines` keep what `prevGone` said about them.
 */
export function resolveGoneThreadKeys(
	prevGone: ReadonlySet<string>,
	keysBeforeList: ReadonlySet<string>,
	listed: readonly Pick<ThreadSummary, 'machine' | 'id'>[],
	listedMachines: readonly string[]
): Set<string> {
	const machines = new Set(listedMachines);
	const live = new Set(listed.map(threadKeyOf));
	const gone = new Set([...prevGone].filter((k) => !machines.has(machineOfThreadKey(k))));
	for (const key of keysBeforeList) {
		if (machines.has(machineOfThreadKey(key)) && !live.has(key)) gone.add(key);
	}
	return gone;
}

/**
 * Removes the thread keys in `goneThreadKeys` (`resolveGoneThreadKeys`) that
 * belong to `loadedMachines`, so saved references for stopped, resting,
 * unloaded and failed machines stay.
 */
export function pruneGoneThreadKeys(
	state: SidebarOrgState,
	goneThreadKeys: ReadonlySet<string>,
	loadedMachines: ReadonlySet<string>
): SidebarOrgState {
	if (goneThreadKeys.size === 0 || loadedMachines.size === 0) {
		return state;
	}
	const isStale = (key: string): boolean =>
		goneThreadKeys.has(key) && loadedMachines.has(machineOfThreadKey(key));

	let changed = false;
	const groups = state.groups.map((g) => {
		const nextKeys = g.threadKeys.filter((k) => !isStale(k));
		if (nextKeys.length === g.threadKeys.length) return g;
		changed = true;
		return { ...g, threadKeys: nextKeys };
	});

	const filterRecord = (rec: Record<string, number>): Record<string, number> => {
		let recChanged = false;
		const out: Record<string, number> = {};
		for (const [k, v] of Object.entries(rec)) {
			if (isStale(k)) {
				recChanged = true;
				continue;
			}
			out[k] = v;
		}
		if (recChanged) changed = true;
		return recChanged ? out : rec;
	};

	const visitedAt = filterRecord(state.visitedAt);
	const workingSince = filterRecord(state.workingSince);
	const completedUnseenAt = filterRecord(state.completedUnseenAt);

	if (!changed) return state;
	return {
		...state,
		groups,
		visitedAt,
		workingSince,
		completedUnseenAt
	};
}

export function markThreadVisited(
	state: SidebarOrgState,
	threadKey: string,
	nowMs = Date.now(),
	threadUpdatedAt?: string
): SidebarOrgState {
	const updatedMs = threadUpdatedAt ? Date.parse(threadUpdatedAt) : NaN;
	const unseenMs = state.completedUnseenAt[threadKey];
	let stamp = Number.isFinite(updatedMs) ? Math.max(nowMs, updatedMs) : nowMs;
	if (typeof unseenMs === 'number' && Number.isFinite(unseenMs)) {
		stamp = Math.max(stamp, unseenMs);
	}
	const prev = state.visitedAt[threadKey];
	const hadUnseen = threadKey in state.completedUnseenAt;
	if (prev !== undefined && prev >= stamp && !hadUnseen) {
		return state;
	}
	const nextVisited = clampTimestampRecord(
		{ ...state.visitedAt, [threadKey]: stamp },
		MAX_VISITED_ENTRIES
	);
	let nextCompleted = state.completedUnseenAt;
	if (hadUnseen) {
		const copy = { ...state.completedUnseenAt };
		delete copy[threadKey];
		nextCompleted = copy;
	}
	return {
		...state,
		visitedAt: nextVisited,
		completedUnseenAt: nextCompleted
	};
}

/**
 * When a parent thread is opened or actively viewed, mark its non-working,
 * non-waiting child subagents as visited too so folding them back on leave
 * never resurrects a stale completion tick on the parent row.
 * Subagents that are still working or awaiting user input stay unmarked so
 * their later completion still surfaces cleanly.
 */
export function syncVisitedSubagentsForParent(
	state: SidebarOrgState,
	parentKey: string | undefined,
	subagents: readonly ThreadSummary[] | undefined,
	nowMs = Date.now(),
	isThreadResting?: (thread: ThreadSummary) => boolean
): SidebarOrgState {
	if (!parentKey || !subagents || subagents.length === 0) return state;
	let next = state;
	for (const sub of subagents) {
		if (isThreadResting?.(sub)) continue;
		if (sub.status === 'working' || sub.status === 'needs_you' || sub.bucket === 'needs_you') {
			continue;
		}
		const subKey = threadKeyOf(sub);
		const prevVisited = next.visitedAt[subKey];
		const updatedMs = sub.updated_at ? Date.parse(sub.updated_at) : NaN;
		const hasUnseen = subKey in next.completedUnseenAt;
		const needsVisit =
			hasUnseen ||
			prevVisited === undefined ||
			(Number.isFinite(updatedMs) && updatedMs > prevVisited);
		if (!needsVisit) continue;
		next = markThreadVisited(next, subKey, nowMs, sub.updated_at);
	}
	return next;
}

/**
 * Only records a visit when the active thread changed, its `updated_at` moved
 * past the last recorded visit, or it still carries an unseen completion flag.
 * Prevents redundant writes on unrelated updates.
 */
export function syncActiveThreadVisited(
	state: SidebarOrgState,
	activeThreadKey: string | undefined,
	activeThreadUpdatedAt: string | undefined,
	activeKeyChanged: boolean,
	nowMs = Date.now()
): SidebarOrgState {
	if (!activeThreadKey) return state;
	const prevVisited = state.visitedAt[activeThreadKey];
	const updatedMs = activeThreadUpdatedAt ? Date.parse(activeThreadUpdatedAt) : NaN;
	const hasUnseen = activeThreadKey in state.completedUnseenAt;
	const needsVisit =
		activeKeyChanged ||
		prevVisited === undefined ||
		hasUnseen ||
		(Number.isFinite(updatedMs) && updatedMs > prevVisited);
	if (!needsVisit) return state;
	return markThreadVisited(state, activeThreadKey, nowMs, activeThreadUpdatedAt);
}

/**
 * Tracks working start times (for live tabular elapsed timers) and records
 * unread completions when a non-active thread transitions from working -> idle.
 */
export function syncThreadStatusMemory(
	state: SidebarOrgState,
	threads: ThreadSummary[],
	nowMs: number,
	activeThreadKey?: string,
	isThreadResting?: (thread: ThreadSummary) => boolean
): SidebarOrgState {
	let workingChanged = false;
	let completedChanged = false;
	const nextWorking = { ...state.workingSince };
	const nextCompleted = { ...state.completedUnseenAt };

	for (const thread of threads) {
		const key = threadKeyOf(thread);
		const resting = isThreadResting?.(thread) ?? false;
		const isWorking = !resting && !thread.settled && thread.status === 'working';
		if (isWorking) {
			if (nextWorking[key] === undefined) {
				const updatedMs = Date.parse(thread.updated_at);
				// Seed from updated_at if recent (< 6h) so reloads show plausible elapsed time.
				const seed =
					Number.isFinite(updatedMs) && updatedMs <= nowMs && nowMs - updatedMs < 6 * 3600_000
						? updatedMs
						: nowMs;
				nextWorking[key] = seed;
				workingChanged = true;
			}
			if (key in nextCompleted) {
				delete nextCompleted[key];
				completedChanged = true;
			}
		} else if (nextWorking[key] !== undefined) {
			delete nextWorking[key];
			workingChanged = true;
			if (
				!resting &&
				!thread.settled &&
				thread.status === 'idle' &&
				key !== activeThreadKey
			) {
				nextCompleted[key] = nowMs;
				completedChanged = true;
			}
		}
	}

	if (!workingChanged && !completedChanged) return state;
	return {
		...state,
		workingSince: workingChanged
			? clampTimestampRecord(nextWorking, MAX_WORKING_SINCE_ENTRIES)
			: state.workingSince,
		completedUnseenAt: completedChanged
			? clampTimestampRecord(nextCompleted, MAX_WORKING_SINCE_ENTRIES)
			: state.completedUnseenAt
	};
}

export function formatRelativeShort(iso: string, nowMs: number): string {
	const ts = Date.parse(iso);
	if (!Number.isFinite(ts)) return '';
	const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
	if (diffSec < 60) return 'now';
	const mins = Math.floor(diffSec / 60);
	if (mins < 60) return `${mins}m`;
	const hrs = Math.floor(mins / 60);
	if (hrs < 24) return `${hrs}h`;
	const days = Math.floor(hrs / 24);
	return `${days}d`;
}

export function formatElapsedShort(startedAtMs: number, nowMs: number): string {
	const sec = Math.max(0, Math.floor((nowMs - startedAtMs) / 1000));
	if (sec < 60) return `${sec}s`;
	const mins = Math.floor(sec / 60);
	if (mins < 60) return `${mins}m`;
	const hrs = Math.floor(mins / 60);
	return `${hrs}h`;
}

/**
 * Strict single-status winner per thread row:
 * 1. Approval needed (amber) / Awaiting input (indigo) -- never recedes
 * 2. Failed / unseen error (red, clears once visited) -- never recedes
 * 3. Working / Preparing (blue half-full ring, still + elapsed timer) -- subtle recede (opacity-75)
 * 4. Unread completion (emerald check when completed after last visit) -- never recedes
 * 5. Ready / idle & read (compact relative time) -- muted recede
 */
export function resolveThreadStatus(
	thread: ThreadSummary,
	ctx: StatusContext
): ResolvedThreadStatus {
	const key = threadKeyOf(thread);
	const isResting = ctx.isThreadResting?.(thread) ?? false;
	const isWaking = ctx.wakingThreadKey === key;
	const relativeLabel = formatRelativeShort(thread.updated_at, ctx.nowMs);
	const updatedMs = Date.parse(thread.updated_at);
	const visitedMs = ctx.visitedAt[key];
	const isActive = ctx.activeThreadKey === key;

	const pendingHere = ctx.pendingApprovals.filter(
		(a) => a.thread_id === thread.id && a.machine === thread.machine && a.status === 'pending'
	);
	const hasPendingApproval = pendingHere.length > 0;
	// A question asks for an answer, not for leave to act: the row says which it is.
	const onlyQuestions =
		hasPendingApproval && pendingHere.every((a) => a.kind === 'question' || a.kind === 'questionnaire');

	// 1. Approval needed (amber) or Awaiting input (indigo) -- never recedes
	if (!isResting && !thread.settled) {
		if (onlyQuestions) {
			return {
				kind: 'input',
				priority: STATUS_PRIORITY.input,
				recede: 'none',
				label: 'Asks you something',
				relativeLabel
			};
		}
		if (hasPendingApproval) {
			return {
				kind: 'approval',
				priority: STATUS_PRIORITY.approval,
				recede: 'none',
				label: 'Approval needed',
				relativeLabel
			};
		}
		if (thread.status === 'needs_you' || thread.bucket === 'needs_you') {
			const looksLikeApproval = Boolean(
				thread.status_line && /\b(approv|grant|allow|permission|secret)\b/i.test(thread.status_line)
			);
			if (looksLikeApproval) {
				return {
					kind: 'approval',
					priority: STATUS_PRIORITY.approval,
					recede: 'none',
					label: 'Approval needed',
					relativeLabel
				};
			}
			return {
				kind: 'input',
				priority: STATUS_PRIORITY.input,
				recede: 'none',
				label: 'Asks you something',
				relativeLabel
			};
		}
	}

	// 2a. Held by a usage limit: neither failed nor finished. The row keeps
	// saying what it waits for after a visit, and on a resting machine too,
	// where the daemon's timer still continues it. Calm: many threads can
	// share one account's limit.
	if (!thread.settled && !isWaking) {
		const held = heldRow(thread, ctx.machineNowMs?.(thread) ?? ctx.nowMs, {
			machineStopped: ctx.isThreadStopped?.(thread)
		});
		if (held) {
			return {
				kind: 'idle',
				priority: STATUS_PRIORITY.idle,
				recede: 'subtle',
				label: held.line,
				relativeLabel,
				held
			};
		}
	}

	// 2b. Failed / unseen error (red, clears once visited) -- never recedes
	if (!isResting && !thread.settled && thread.status === 'error') {
		const seenAfterError =
			visitedMs !== undefined && Number.isFinite(updatedMs) && visitedMs >= updatedMs;
		if (!seenAfterError) {
			return {
				kind: 'failed',
				priority: STATUS_PRIORITY.failed,
				recede: 'none',
				label: 'Failed',
				relativeLabel
			};
		}
	}

	// 3. Working / Preparing (blue half-full ring, still + elapsed timer) -- subtle recede
	if (isWaking || (!isResting && !thread.settled && thread.status === 'working')) {
		const startedAt =
			ctx.workingSince[key] ??
			(Number.isFinite(updatedMs) && updatedMs <= ctx.nowMs ? updatedMs : ctx.nowMs);
		// The thread keeps the compaction's clock; a row says only that one runs.
		if (!isWaking && isCompacting(thread)) {
			return {
				kind: 'working',
				priority: STATUS_PRIORITY.working,
				recede: 'subtle',
				label: 'Compacting',
				relativeLabel,
				compacting: true
			};
		}
		return {
			kind: 'working',
			priority: STATUS_PRIORITY.working,
			recede: 'subtle',
			label: isWaking ? wakeWords(ctx.wakingTier).doing : 'Working',
			elapsedLabel: formatElapsedShort(startedAt, ctx.nowMs),
			relativeLabel
		};
	}

	// 4. Unread completion (emerald check when completed after last visit) -- never recedes
	if (!isResting && !thread.settled && !isActive && (thread.turn_count ?? 0) > 0) {
		const unseenTransition = (ctx.completedUnseenAt?.[key] ?? 0) > (visitedMs ?? 0);
		const completedAfterVisit =
			visitedMs !== undefined && Number.isFinite(updatedMs) && updatedMs > visitedMs;
		if (unseenTransition || completedAfterVisit) {
			return {
				kind: 'unread_done',
				priority: STATUS_PRIORITY.unread_done,
				recede: 'none',
				label: 'Completed',
				relativeLabel
			};
		}
	}

	// 5. Ready / idle & read -- recedes
	return {
		kind: 'idle',
		priority: STATUS_PRIORITY.idle,
		recede: 'muted',
		label: thread.settled ? 'Done' : isResting ? 'Asleep' : 'Idle',
		relativeLabel
	};
}

export function resolveCollapsedAttention(
	threads: ThreadSummary[],
	ctx: StatusContext,
	extraPendingApprovals = 0
): CollapsedAttention | null {
	let winner: Exclude<ThreadStatusKind, 'idle'> | null = null;
	let winnerPriority = 0;
	let attentionCount = 0;

	for (const thread of threads) {
		const st = resolveThreadStatus(thread, ctx);
		if (st.kind === 'idle') continue;
		attentionCount += 1;
		if (st.priority > winnerPriority) {
			winnerPriority = st.priority;
			winner = st.kind;
		}
	}

	if (extraPendingApprovals > 0) {
		attentionCount += extraPendingApprovals;
		if (STATUS_PRIORITY.approval > winnerPriority) {
			winner = 'approval';
			winnerPriority = STATUS_PRIORITY.approval;
		}
	}

	if (!winner) return null;

	const labelByKind: Record<Exclude<ThreadStatusKind, 'idle'>, string> = {
		approval: attentionCount === 1 ? '1 thread needs approval' : `${attentionCount} items need attention`,
		input: attentionCount === 1 ? '1 thread awaiting input' : `${attentionCount} items need attention`,
		failed: attentionCount === 1 ? '1 failed thread' : `${attentionCount} threads need attention`,
		working: attentionCount === 1 ? '1 thread working' : `${attentionCount} threads working`,
		unread_done:
			attentionCount === 1 ? '1 completed thread' : `${attentionCount} completed threads`
	};

	return {
		kind: winner,
		priority: winnerPriority,
		count: attentionCount,
		label: labelByKind[winner]
	};
}

export function threadCreatedAtIso(thread: ThreadSummary): string {
	return thread.created_at || thread.trigger_origin?.received_at || thread.updated_at;
}

function isoMs(iso: string | undefined): number {
	if (!iso) return Number.NaN;
	return Date.parse(iso);
}

/**
 * A thread's place in the rail, newest first (DECISIONS I-2621). A row stays
 * where it is while its agent works: the place comes from where the owner
 * dropped it, or else from when the thread was created or last came back
 * from settled. updated_at only counts for threads from a server too old to
 * send created_at.
 */
export function threadRailPlace(thread: ThreadSummary): number {
	if (typeof thread.rail_position === 'number' && thread.rail_position > 0) {
		return thread.rail_position;
	}
	const created = isoMs(threadCreatedAtIso(thread));
	const reopened = isoMs(thread.unsettled_at);
	const place = Math.max(
		Number.isFinite(created) ? created : 0,
		Number.isFinite(reopened) ? reopened : 0
	);
	return place;
}

export function compareThreads(a: ThreadSummary, b: ThreadSummary): number {
	const aSettled = a.settled || a.bucket === 'settled';
	const bSettled = b.settled || b.bucket === 'settled';
	if (aSettled !== bSettled) return aSettled ? 1 : -1;

	// Pinned threads always anchor on top among open threads.
	if (!aSettled && a.pinned !== b.pinned) return a.pinned ? -1 : 1;

	const diff = threadRailPlace(b) - threadRailPlace(a);
	if (diff !== 0) return diff;
	const am = a.machine ?? '';
	const bm = b.machine ?? '';
	if (am !== bm) return am.localeCompare(bm);
	return a.id.localeCompare(b.id);
}

export function sortThreadsForRail(threads: ThreadSummary[]): ThreadSummary[] {
	return [...threads].sort(compareThreads);
}

/**
 * The rail_position that puts `draggedKey` just before or after `targetKey`
 * in `list` (a list already in rail order). Returns null when the drop
 * would not move the thread.
 */
export function railPositionForDrop(
	list: ThreadSummary[],
	draggedKey: string,
	targetKey: string,
	where: 'before' | 'after'
): number | null {
	if (draggedKey === targetKey) return null;
	const others = list.filter((t) => threadKeyOf(t) !== draggedKey);
	const targetIdx = others.findIndex((t) => threadKeyOf(t) === targetKey);
	if (targetIdx < 0) return null;
	const insertAt = where === 'before' ? targetIdx : targetIdx + 1;
	const draggedIdx = list.findIndex((t) => threadKeyOf(t) === draggedKey);
	if (draggedIdx >= 0 && draggedIdx === insertAt) return null;
	const above = insertAt > 0 ? threadRailPlace(others[insertAt - 1]) : null;
	const below = insertAt < others.length ? threadRailPlace(others[insertAt]) : null;
	if (above === null && below === null) return null;
	if (above === null) return (below as number) + 1;
	if (below === null) return above > 1 ? above - 1 : above / 2;
	return (above + below) / 2;
}

export function matchesThreadSearch(
	thread: ThreadSummary,
	rawQuery: string,
	groupName?: string,
	editedFiles?: readonly string[]
): boolean {
	return matchThreadQuery(thread, rawQuery, { groupName, editedFiles }).matched;
}

export function formatRepoBreadcrumb(path?: string): string {
	if (!path) return '';
	const normalized = path.replace(/\\/g, '/').replace(/\/+$/, '');
	const homeMatch = normalized.match(/^\/home\/[^/]+(\/.*)?$/);
	if (homeMatch) {
		return `~${homeMatch[1] || ''}`;
	}
	const usersMatch = normalized.match(/^\/Users\/[^/]+(\/.*)?$/);
	if (usersMatch) {
		return `~${usersMatch[1] || ''}`;
	}
	return normalized;
}

export function resolveMachinePath(machine: Machine, machineThreads: ThreadSummary[]): string {
	if (machine.default_repo) return formatRepoBreadcrumb(machine.default_repo);
	const firstWorktree = machineThreads.find((t) => t.worktree)?.worktree;
	return firstWorktree ? formatRepoBreadcrumb(firstWorktree) : '';
}

export function paginateThreads(
	threads: ThreadSummary[],
	limit: number,
	activeThreadKey?: string
): {
	visible: ThreadSummary[];
	remaining: number;
	nextIncrement: number;
} {
	const safeLimit = Math.max(1, limit);
	if (threads.length <= safeLimit) {
		return { visible: threads, remaining: 0, nextIncrement: 0 };
	}
	const slice = threads.slice(0, safeLimit);
	if (activeThreadKey) {
		const activeIdx = threads.findIndex((t) => threadKeyOf(t) === activeThreadKey);
		if (activeIdx >= safeLimit) {
			const visible = [...slice, threads[activeIdx]];
			const remaining = Math.max(0, threads.length - visible.length);
			return {
				visible,
				remaining,
				nextIncrement: Math.min(SETTLED_PAGE_STEP, remaining)
			};
		}
	}
	const remaining = Math.max(0, threads.length - slice.length);
	return {
		visible: slice,
		remaining,
		nextIncrement: Math.min(SETTLED_PAGE_STEP, remaining)
	};
}

export interface GroupSection {
	group: ThreadGroup;
	threads: ThreadSummary[];
	attention: CollapsedAttention | null;
}

export function buildGroupsView(
	groups: ThreadGroup[],
	openThreads: ThreadSummary[],
	query: string,
	statusCtx: StatusContext
): {
	sections: GroupSection[];
	ungrouped: ThreadSummary[];
} {
	const threadByKey = new Map<string, ThreadSummary>();
	for (const t of openThreads) {
		threadByKey.set(threadKeyOf(t), t);
	}

	const assigned = new Set<string>();
	const sortedGroups = orderedGroups(groups);

	const trimmedQuery = query.trim().toLowerCase();
	const sections: GroupSection[] = [];

	for (const group of sortedGroups) {
		const members: ThreadSummary[] = [];
		for (const key of group.threadKeys) {
			const t = threadByKey.get(key);
			if (t) {
				assigned.add(key);
				members.push(t);
			}
		}
		const filteredMembers = trimmedQuery
			? members.filter((t) => matchesThreadSearch(t, trimmedQuery, group.name))
			: members;
		const groupNameMatches = trimmedQuery ? group.name.toLowerCase().includes(trimmedQuery) : true;
		if (trimmedQuery && filteredMembers.length === 0 && !groupNameMatches) {
			continue;
		}
		const sortedMembers = sortThreadsForRail(filteredMembers);
		sections.push({
			group,
			threads: sortedMembers,
			attention: resolveCollapsedAttention(sortedMembers, statusCtx)
		});
	}

	const ungroupedRaw = openThreads.filter((t) => !assigned.has(threadKeyOf(t)));
	const ungroupedFiltered = trimmedQuery
		? ungroupedRaw.filter((t) => matchesThreadSearch(t, trimmedQuery))
		: ungroupedRaw;

	return {
		sections,
		ungrouped: sortThreadsForRail(ungroupedFiltered)
	};
}

export interface RecentShelves {
	pinned: ThreadSummary[];
	active: ThreadSummary[];
	settled: ThreadSummary[];
}

export function buildRecentShelves(
	allThreads: ThreadSummary[],
	query: string
): RecentShelves {
	const trimmedQuery = query.trim();
	const filtered = trimmedQuery
		? allThreads.filter((t) => matchesThreadSearch(t, trimmedQuery))
		: allThreads;

	const pinned: ThreadSummary[] = [];
	const active: ThreadSummary[] = [];
	const settled: ThreadSummary[] = [];

	for (const thread of filtered) {
		if (thread.settled || thread.bucket === 'settled') {
			settled.push(thread);
			continue;
		}
		if (thread.pinned) {
			pinned.push(thread);
			continue;
		}
		active.push(thread);
	}

	return {
		pinned: sortThreadsForRail(pinned),
		active: sortThreadsForRail(active),
		settled: sortThreadsForRail(settled)
	};
}

/**
 * Status memory for the phone inbox, where the list replaces the open thread.
 * Pass `justLeftThreadKey` only on the pass that runs as the reader arrives: that
 * thread counts as seen once. On later passes no thread is open, so a thread that
 * finishes while the reader looks at the list is recorded as unread.
 */
export function syncInboxThreadMemory(
	state: SidebarOrgState,
	threads: ThreadSummary[],
	nowMs: number,
	justLeftThreadKey?: string,
	isThreadResting?: (thread: ThreadSummary) => boolean,
	childThreadsByParent?: Record<string, ThreadSummary[]>
): SidebarOrgState {
	const next = syncThreadStatusMemory(state, threads, nowMs, justLeftThreadKey, isThreadResting);
	if (!justLeftThreadKey) return next;
	const left = threads.find((t) => threadKeyOf(t) === justLeftThreadKey);
	const afterParent = syncActiveThreadVisited(next, justLeftThreadKey, left?.updated_at, true, nowMs);
	return syncVisitedSubagentsForParent(
		afterParent,
		justLeftThreadKey,
		childThreadsByParent?.[justLeftThreadKey],
		nowMs,
		isThreadResting
	);
}

export const INBOX_IDLE_INITIAL_PAGE = 30;

export interface InboxShelves {
	/** Pinned open threads, whatever their status: a pin is the reader's own priority. */
	pinned: ThreadSummary[];
	/** Threads an agent is working in right now. */
	working: ThreadSummary[];
	/** Threads that changed since the reader last opened them: waiting, failed, then finished. */
	unread: ThreadSummary[];
	/** Open threads with nothing new: the agent waits for the reader's next message. */
	idle: ThreadSummary[];
	settled: ThreadSummary[];
}

/**
 * Phone inbox shelves, ordered by what the reader has to act on. A thread changes
 * shelf when it starts, stops or is read. Inside a shelf rows keep their rail place
 * (DECISIONS I-2621), so nothing reorders while an agent works.
 */
export function buildInboxShelves(
	allThreads: ThreadSummary[],
	statusCtx: StatusContext,
	childThreadsByParent?: Record<string, ThreadSummary[]>
): InboxShelves {
	const pinned: ThreadSummary[] = [];
	const working: ThreadSummary[] = [];
	const unread: { thread: ThreadSummary; priority: number }[] = [];
	const idle: ThreadSummary[] = [];
	const settled: ThreadSummary[] = [];

	for (const thread of allThreads) {
		if (thread.settled || thread.bucket === 'settled') {
			settled.push(thread);
			continue;
		}
		if (thread.pinned) {
			pinned.push(thread);
			continue;
		}
		const st = resolveThreadStatus(thread, statusCtx);
		if (st.kind === 'working') {
			working.push(thread);
		} else if (st.kind === 'idle') {
			const children = childThreadsByParent?.[threadKeyOf(thread)];
			const childAttn =
				children && children.length > 0
					? resolveCollapsedAttention(children, statusCtx)
					: null;
			if (childAttn?.kind === 'working') {
				working.push(thread);
			} else if (childAttn) {
				unread.push({ thread, priority: childAttn.priority });
			} else {
				idle.push(thread);
			}
		} else {
			unread.push({ thread, priority: st.priority });
		}
	}

	unread.sort((a, b) => b.priority - a.priority || compareThreads(a.thread, b.thread));

	return {
		pinned: sortThreadsForRail(pinned),
		working: sortThreadsForRail(working),
		unread: unread.map((entry) => entry.thread),
		idle: sortThreadsForRail(idle),
		settled: sortThreadsForRail(settled)
	};
}

/**
 * The one line a phone row shows under its title, or '' when the title says enough.
 * Working rows say what the agent is doing, failed rows say why.
 */
export function resolveThreadDetailLine(
	thread: ThreadSummary,
	status: ResolvedThreadStatus
): string {
	const line = (thread.status_line ?? '').trim();
	if (status.kind === 'working') return line;
	if (status.kind === 'failed') {
		return (thread.last_error ?? '').trim() || line || status.label;
	}
	if (status.held) return status.held.line;
	if (status.kind === 'approval' || status.kind === 'input') return line || status.label;
	return '';
}

// ---------- Keyboard Tree Navigation & Focus Recovery ----------

export type SidebarNodeKind =
	| 'goals-entry'
	| 'goal-header'
	| 'machine-header'
	| 'group-header'
	| 'shelf-header'
	| 'thread'
	| 'search-hit'
	| 'approval';

export interface SidebarNavNode {
	id: string;
	kind: SidebarNodeKind;
	parentId?: string;
	expandable?: boolean;
	expanded?: boolean;
	threadKey?: string;
	groupId?: string;
}

export type SidebarNavAction =
	| { type: 'focus'; nodeId: string }
	| { type: 'expand'; nodeId: string }
	| { type: 'collapse'; nodeId: string }
	| { type: 'open'; nodeId: string }
	| { type: 'rename'; nodeId: string; threadKey?: string; groupId?: string }
	| { type: 'none' };

export function resolveSidebarKeyAction(
	nodes: SidebarNavNode[],
	currentId: string | null,
	key: string
): SidebarNavAction {
	if (nodes.length === 0) return { type: 'none' };
	const idx = currentId ? nodes.findIndex((n) => n.id === currentId) : -1;

	if (key === 'Home') {
		return { type: 'focus', nodeId: nodes[0].id };
	}
	if (key === 'End') {
		return { type: 'focus', nodeId: nodes[nodes.length - 1].id };
	}
	if (key === 'ArrowDown') {
		if (idx < 0) return { type: 'focus', nodeId: nodes[0].id };
		const nextIdx = Math.min(nodes.length - 1, idx + 1);
		return nextIdx === idx ? { type: 'none' } : { type: 'focus', nodeId: nodes[nextIdx].id };
	}
	if (key === 'ArrowUp') {
		if (idx < 0) return { type: 'focus', nodeId: nodes[nodes.length - 1].id };
		const prevIdx = Math.max(0, idx - 1);
		return prevIdx === idx ? { type: 'none' } : { type: 'focus', nodeId: nodes[prevIdx].id };
	}

	if (idx < 0) return { type: 'none' };
	const current = nodes[idx];

	if (key === 'ArrowRight') {
		if (current.expandable && !current.expanded) {
			return { type: 'expand', nodeId: current.id };
		}
		if (current.expandable && current.expanded) {
			const next = nodes[idx + 1];
			if (next && next.parentId === current.id) {
				return { type: 'focus', nodeId: next.id };
			}
		}
		return { type: 'none' };
	}

	if (key === 'ArrowLeft') {
		if (current.expandable && current.expanded) {
			return { type: 'collapse', nodeId: current.id };
		}
		if (current.parentId) {
			const hasParent = nodes.some((n) => n.id === current.parentId);
			if (hasParent) {
				return { type: 'focus', nodeId: current.parentId };
			}
		}
		return { type: 'none' };
	}

	if (key === 'Enter' || key === ' ') {
		return { type: 'open', nodeId: current.id };
	}

	if (key === 'F2') {
		if (current.kind === 'thread') {
			return { type: 'rename', nodeId: current.id, threadKey: current.threadKey };
		}
		if (current.kind === 'group-header') {
			return { type: 'rename', nodeId: current.id, groupId: current.groupId };
		}
		return { type: 'none' };
	}

	return { type: 'none' };
}

/**
 * Recovers focus when a focused row disappears or moves shelves:
 * 1. If the same node ID still exists in the updated list (unless it moved into the Done shelf),
 *    keep focus on it.
 * 2. Otherwise fall back to the nearest sibling under the same parent, the parent header,
 *    or the same index (clamped) without jumping into the Done shelf while other nodes remain.
 */
export function resolveFocusRecovery(
	prevNodes: SidebarNavNode[],
	nextNodes: SidebarNavNode[],
	focusedId: string | null
): string | null {
	if (!focusedId || nextNodes.length === 0) return null;
	const prevIdx = prevNodes.findIndex((n) => n.id === focusedId);
	const prevNode = prevIdx >= 0 ? prevNodes[prevIdx] : undefined;
	const nextSame = nextNodes.find((n) => n.id === focusedId);
	const movedIntoSettled =
		prevNode !== undefined &&
		prevNode.parentId !== 'shelf:settled' &&
		nextSame?.parentId === 'shelf:settled';
	if (nextSame && !movedIntoSettled) {
		return focusedId;
	}
	if (prevIdx >= 0 && prevNode) {
		if (prevNode.parentId) {
			const prevSiblings = prevNodes.filter((n) => n.parentId === prevNode.parentId);
			const prevSiblingIdx = prevSiblings.findIndex((n) => n.id === focusedId);
			const nextSiblings = nextNodes.filter((n) => n.parentId === prevNode.parentId);
			if (nextSiblings.length > 0) {
				const targetSiblingIdx = Math.min(Math.max(prevSiblingIdx, 0), nextSiblings.length - 1);
				return nextSiblings[targetSiblingIdx].id;
			}
			if (nextNodes.some((n) => n.id === prevNode.parentId)) {
				return prevNode.parentId;
			}
		}
		const nonSettledNext =
			prevNode.parentId !== 'shelf:settled'
				? nextNodes.filter((n) => n.id !== 'shelf:settled' && n.parentId !== 'shelf:settled')
				: nextNodes;
		const pool = nonSettledNext.length > 0 ? nonSettledNext : nextNodes;
		const clampedIdx = Math.min(prevIdx, pool.length - 1);
		return pool[clampedIdx].id;
	}
	return nextNodes[0].id;
}

// ---------------------------------------------------------------------------
// Goals in the rail (docs/interfaces/workspace-goals.md, DECISIONS I-2650).
//
// A goal lives in an ordinary group: the group that holds its lead thread.
// The group record carries nothing about the goal, so the account sync and
// older clients see a plain group. What this browser did for a goal (made its
// group, named it, put a worker in it) is remembered beside the groups, so
// each of those happens once and a person's later change stands.

export const GOAL_RAIL_STORAGE_KEY = 'repose.ws.goalRail.v1';
export const MAX_GOAL_RAIL_ENTRIES = 200;
export const MAX_GOAL_RAIL_JOINED = 300;
/** A goal's group takes at most this many of the goal's first characters as its name. */
export const GOAL_GROUP_NAME_CHARS = 32;

/** A worker younger than this joins its goal's group whoever looks first. */
export const GOAL_JOIN_YOUNG_MS = 10 * 60_000;

/**
 * The id of the group a goal gets by itself. It comes from the lead alone, so
 * two browsers that both see a new goal make one group between them: the
 * account's merge is by id.
 */
export function goalGroupId(machine: string, leadThreadId: string): string {
	const text = `${machine}:${leadThreadId}`;
	let a = 0x811c9dc5;
	let b = 5381;
	for (let i = 0; i < text.length; i += 1) {
		const c = text.charCodeAt(i);
		a = Math.imul(a ^ c, 0x01000193);
		b = (Math.imul(b, 33) + c) | 0;
	}
	return `goal-${(a >>> 0).toString(36)}${(b >>> 0).toString(36)}`;
}

export interface GoalRailEntry {
	/** This browser has seen the goal in a group, or made one for it. It makes no second one. */
	grouped: boolean;
	/** The name this browser gave the group. The group follows the lead's name while it still has it. */
	autoName?: string;
	/** True once the person explicitly named the group or placed the goal in their own group. */
	userNamed?: boolean;
	/** Thread keys this browser has placed, or found placed. None joins a second time. */
	joined: string[];
}

/** Keyed by the lead's thread key. */
export type GoalRailMemory = Record<string, GoalRailEntry>;

type RailGoal = Pick<Goal, 'machine' | 'lead_thread_id' | 'text' | 'name' | 'thread_ids' | 'finished_at'>;

/** A goal's first words, cut at a word and marked as cut. */
function firstWords(text: string, max: number): string {
	const line = (text.trim().split(/\s*\n/, 1)[0] ?? '').replace(/\s+/g, ' ');
	const clean = (v: string) => v.replace(/[\s,.;:!?]+$/, '');
	if (line.length <= max) return clean(line);
	const cut = line.slice(0, max + 1);
	const space = cut.lastIndexOf(' ');
	return `${clean(space > max * 0.5 ? cut.slice(0, space) : line.slice(0, max))}…`;
}

export function loadGoalRailMemory(storage?: Storage | null): GoalRailMemory {
	const store = storage ?? (typeof window !== 'undefined' ? window.localStorage : null);
	if (!store) return {};
	try {
		const raw = store.getItem(GOAL_RAIL_STORAGE_KEY);
		const parsed = raw ? (JSON.parse(raw) as unknown) : null;
		if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
		const out: GoalRailMemory = {};
		for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
			if (!key.includes(':') || !value || typeof value !== 'object') continue;
			const v = value as Partial<GoalRailEntry>;
			out[key] = {
				grouped: v.grouped === true,
				autoName: typeof v.autoName === 'string' ? v.autoName : undefined,
				userNamed: v.userNamed === true ? true : undefined,
				joined: Array.isArray(v.joined)
					? v.joined.filter((k): k is string => typeof k === 'string').slice(-MAX_GOAL_RAIL_JOINED)
					: []
			};
		}
		return out;
	} catch {
		return {};
	}
}

export function saveGoalRailMemory(memory: GoalRailMemory, storage?: Storage | null): void {
	const store = storage ?? (typeof window !== 'undefined' ? window.localStorage : null);
	if (!store) return;
	try {
		const entries = Object.entries(memory);
		const kept = entries.length > MAX_GOAL_RAIL_ENTRIES ? entries.slice(-MAX_GOAL_RAIL_ENTRIES) : entries;
		store.setItem(GOAL_RAIL_STORAGE_KEY, JSON.stringify(Object.fromEntries(kept)));
	} catch {
		// A full or blocked storage: the rail still works, and a worker may join once more after a reload.
	}
}

/** The first words of a goal, short enough for a group's row. A name that was cut ends with an ellipsis. */
export function goalGroupName(text: string, max = GOAL_GROUP_NAME_CHARS): string {
	return sanitizeGroupName(firstWords(text, max));
}

/** The group a goal lives in: the one that holds its lead. */
export function findGoalGroup(
	groups: readonly ThreadGroup[],
	goal: Pick<Goal, 'machine' | 'lead_thread_id'>
): ThreadGroup | undefined {
	const leadKey = makeThreadKey(goal.machine, goal.lead_thread_id);
	return groups.find((g) => g.threadKeys.includes(leadKey));
}

/**
 * The goal a group carries: the goal whose lead is in it. With two leads in
 * one group the one listed first in the group wins, so the answer holds still.
 */
export function goalForGroup<G extends Pick<Goal, 'machine' | 'lead_thread_id'>>(
	group: Pick<ThreadGroup, 'threadKeys'> | undefined,
	goals: readonly G[]
): G | undefined {
	if (!group || goals.length === 0) return undefined;
	let best: G | undefined;
	let bestAt = Infinity;
	for (const goal of goals) {
		const at = group.threadKeys.indexOf(makeThreadKey(goal.machine, goal.lead_thread_id));
		if (at >= 0 && at < bestAt) {
			best = goal;
			bestAt = at;
		}
	}
	return best;
}

export interface GoalRailSync {
	state: SidebarOrgState;
	memory: GoalRailMemory;
	/** Groups made in this pass, for the caller to show. */
	createdGroupIds: string[];
	/** Leads (as thread keys) whose goal got no group in this pass: the account holds no more groups. */
	noGroupFor: string[];
}

/**
 * Brings the groups in line with the goals, once per fact:
 *
 * - a goal whose lead is in no group gets a group, the first time this
 *   browser sees it and only while `canCreate` says its lead is an open thread;
 * - each thread in `thread_ids` that is in no group joins the goal's group the
 *   first time it is seen. A thread the person moved out stays out;
 * - the group takes the lead's `name` while it still has the name it was given
 *   here (or the goal's first words, which another browser gives it).
 *
 * Entries of goals that are gone are dropped for the machines in `liveMachines`.
 */
export function syncGoalsIntoGroups(
	state: SidebarOrgState,
	goals: readonly RailGoal[],
	memory: GoalRailMemory,
	opts: {
		canCreate?: (goal: RailGoal) => boolean;
		/**
		 * When a thread was made, in epoch ms; undefined for a thread the rail
		 * does not hold yet, which is asked about again on the next pass.
		 * Without this function every thread counts as new.
		 */
		threadCreatedMs?: (threadKey: string) => number | undefined;
		/** Machines whose whole list of goals has been read: only their gone goals are forgotten. */
		liveMachines?: ReadonlySet<string>;
		/** True while a thread key is open (not settled). Used to prune finished auto-named goal groups (UX-24). */
		isOpenThread?: (threadKey: string) => boolean;
		/** True when a goal is closed/settled even without `finished_at` (e.g., its lead thread was marked done). */
		isSettledGoal?: (goal: RailGoal) => boolean;
		/** The lead thread's current title, so an auto-named goal group follows generated thread titles too. */
		leadTitle?: (goal: RailGoal) => string | undefined;
		nowMs?: number;
	} = {}
): GoalRailSync {
	const nowMs = opts.nowMs ?? Date.now();
	let next = state;
	let mem = memory;
	const createdGroupIds: string[] = [];
	const noGroupFor: string[] = [];
	const setEntry = (key: string, entry: GoalRailEntry) => {
		mem = { ...mem, [key]: entry };
	};
	const deleteEntry = (key: string) => {
		if (!(key in mem)) return;
		const copy = { ...mem };
		delete copy[key];
		mem = copy;
	};

	for (const goal of goals) {
		if (!goal.machine || !goal.lead_thread_id) continue;
		const leadKey = makeThreadKey(goal.machine, goal.lead_thread_id);
		let entry = mem[leadKey];
		const ownId = goalGroupId(goal.machine, goal.lead_thread_id);
		const settledGoal = Boolean(goal.finished_at) || Boolean(opts.isSettledGoal?.(goal));
		const ownGroup = next.groups.find((g) => g.id === ownId);
		const leadName = sanitizeGroupName(goal.name);
		const rawLeadTitle = opts.leadTitle?.(goal);
		const generatedTitle = isUsableGoalLeadTitle(rawLeadTitle, goal.text)
			? sanitizeGroupName(rawLeadTitle!)
			: '';
		const derivedName = leadName || generatedTitle;

		// Day-2 cleanup (UX-24): prune empty/settled auto-named `goal-*` groups for finished or closed
		// goals so historical goals do not accumulate indefinitely. If the goal is reopened later, its
		// group is recreated on demand. User-renamed groups and groups holding open threads stay untouched.
		if (settledGoal && ownGroup) {
			const hasOpen = opts.isOpenThread
				? ownGroup.threadKeys.some((k) => opts.isOpenThread!(k))
				: ownGroup.threadKeys.length > 0;
			const isAutoNamed =
				!entry?.userNamed &&
				(ownGroup.name === entry?.autoName ||
					ownGroup.name === goalGroupName(goal.text) ||
					isPromptDerivedGoalTitle(ownGroup.name, goal.text) ||
					(Boolean(leadName) && ownGroup.name === leadName) ||
					(Boolean(generatedTitle) && ownGroup.name === generatedTitle));
			if (!hasOpen && isAutoNamed) {
				next = ungroupGroup(next, ownGroup.id);
				deleteEntry(leadKey);
				continue;
			}
		}

		let group = findGoalGroup(next.groups, goal);

		if (!group) {
			if (entry?.grouped) continue;
			if (settledGoal && opts.isOpenThread && !opts.isOpenThread(leadKey)) continue;
			if (opts.canCreate && !opts.canCreate(goal)) continue;
			const name = derivedName || goalGroupName(goal.text);
			// Another browser may have made the goal's group and lost its lead to a stale list.
			const theirs = next.groups.find((g) => g.id === ownId);
			if (theirs) {
				next = assignThreadToGroup(next, leadKey, theirs.id, nowMs);
				group = next.groups.find((g) => g.id === theirs.id) ?? theirs;
				entry = { grouped: true, autoName: theirs.name === name ? name : undefined, joined: [leadKey] };
				setEntry(leadKey, entry);
			}
		}
		if (!group) {
			const name = derivedName || goalGroupName(goal.text);
			const made = createGroup(next, name, [leadKey], nowMs, ownId);
			if (!made.group) {
				noGroupFor.push(leadKey);
				continue;
			}
			next = made.state;
			group = made.group;
			createdGroupIds.push(group.id);
			entry = { grouped: true, autoName: group.name, joined: [leadKey] };
			setEntry(leadKey, entry);
		} else if (!entry) {
			entry = { grouped: true, joined: [leadKey] };
			setEntry(leadKey, entry);
		} else if (!entry.grouped) {
			entry = { ...entry, grouped: true };
			setEntry(leadKey, entry);
		}

		const joined = new Set(entry.joined);
		let joinedChanged = false;
		// The group as it stood before this pass: its last change is the account's
		// only trace of what another browser did to it.
		// A group made in this pass was touched by nobody: every thread of the goal is new to it.
		const touchedMs = createdGroupIds.includes(group.id) ? NaN : Date.parse(group.updatedAt);
		for (const threadId of goal.thread_ids) {
			const key = makeThreadKey(goal.machine, threadId);
			if (joined.has(key)) continue;
			const createdMs = opts.threadCreatedMs ? opts.threadCreatedMs(key) : nowMs;
			if (createdMs === undefined) continue;
			if (!findGroupForThread(next.groups, key)) {
				// Only a new thread joins. One that is neither young nor newer than the
				// group's last change may have been moved out in another browser: it stays out.
				const isNew =
					nowMs - createdMs <= GOAL_JOIN_YOUNG_MS ||
					!Number.isFinite(touchedMs) ||
					createdMs > touchedMs;
				if (!isNew) {
					joined.add(key);
					joinedChanged = true;
					continue;
				}
				const after = assignThreadToGroup(next, key, group.id, nowMs);
				// A full group takes no more; the thread stays where it is and is asked about again.
				if (after === next) continue;
				next = after;
			}
			joined.add(key);
			joinedChanged = true;
		}
		if (joinedChanged) {
			entry = { ...entry, joined: Array.from(joined).slice(-MAX_GOAL_RAIL_JOINED) };
			setEntry(leadKey, entry);
		}

		const current = next.groups.find((g) => g.id === group!.id);
		if (current && !entry.userNamed) {
			const isAutoNamed =
				(entry.autoName !== undefined && current.name === entry.autoName) ||
				(entry.autoName === undefined &&
					(current.name === goalGroupName(goal.text) ||
						isPromptDerivedGoalTitle(current.name, goal.text) ||
						(Boolean(leadName) && current.name === leadName) ||
						(Boolean(generatedTitle) && current.name === generatedTitle)));
			if (isAutoNamed) {
				if (derivedName && current.name !== derivedName) {
					next = renameGroup(next, current.id, derivedName, nowMs);
					setEntry(leadKey, { ...entry, autoName: derivedName });
				} else if (entry.autoName === undefined) {
					setEntry(leadKey, { ...entry, autoName: current.name });
				}
			} else if (current.name !== entry.autoName) {
				setEntry(leadKey, { ...entry, autoName: undefined, userNamed: true });
			}
		}
	}

	if (opts.liveMachines && opts.liveMachines.size > 0) {
		const live = new Set(goals.map((g) => makeThreadKey(g.machine, g.lead_thread_id)));
		let pruned: GoalRailMemory | null = null;
		for (const [key, entry] of Object.entries(mem)) {
			const at = key.indexOf(':');
			const machine = key.slice(0, at);
			if (live.has(key) || !opts.liveMachines.has(machine)) continue;
			// The goal is gone. The group this browser made and named for it goes too once
			// it is empty; while it still holds threads it is remembered, so it can go later.
			const own = next.groups.find(
				(g) => g.id === goalGroupId(machine, key.slice(at + 1)) && g.name === entry.autoName
			);
			if (own && own.threadKeys.length > 0) continue;
			if (own) next = ungroupGroup(next, own.id);
			pruned ??= { ...mem };
			delete pruned[key];
		}
		if (pruned) mem = pruned;
	}

	return { state: next, memory: mem, createdGroupIds, noGroupFor };
}

/**
 * A goal group's rows: its workers in the rail's own order, with those that
 * have nothing going on folded behind one row. The lead has no row: the
 * group's own row is the lead, and opens the goal. A row is never folded
 * while it is open, pinned or held.
 */
export function foldGoalRows(
	threads: readonly ThreadSummary[],
	leadKey: string,
	opts: {
		activeThreadKey?: string;
		isQuiet: (thread: ThreadSummary) => boolean;
		/** Fewer quiet workers than this stay as rows: one fold row for one thread saves nothing. */
		minFold?: number;
	}
): { rows: ThreadSummary[]; folded: ThreadSummary[] } {
	const rest = threads.filter((t) => threadKeyOf(t) !== leadKey);
	const folded = rest.filter(
		(t) =>
			!t.pinned &&
			threadKeyOf(t) !== opts.activeThreadKey &&
			!t.hold &&
			!t.goal_hold &&
			opts.isQuiet(t)
	);
	if (folded.length < (opts.minFold ?? 2)) return { rows: rest, folded: [] };
	const hide = new Set(folded);
	return { rows: rest.filter((t) => !hide.has(t)), folded };
}

/**
 * Groups that have left the lists: each holds the lead of a goal that is over
 * (finished, or closed by marking its lead done) and no open thread. All goals
 * still shows the goal.
 */
export function finishedGoalGroupIds<G extends Pick<Goal, 'machine' | 'lead_thread_id' | 'finished_at'>>(
	groups: readonly ThreadGroup[],
	goals: readonly G[],
	openThreads: readonly Pick<ThreadSummary, 'machine' | 'id'>[],
	/** True for a goal that is over without `finished_at`: its lead was marked done. */
	isClosed?: (goal: G) => boolean
): Set<string> {
	const out = new Set<string>();
	if (goals.length === 0) return out;
	const open = new Set(openThreads.map(threadKeyOf));
	for (const group of groups) {
		const goal = goalForGroup(group, goals);
		if (!goal || !(goal.finished_at || isClosed?.(goal))) continue;
		if (!group.threadKeys.some((k) => open.has(k))) out.add(group.id);
	}
	return out;
}
