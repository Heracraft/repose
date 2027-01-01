import type { InspectorMode, MachineInspectorTab, MobileTab } from './types';

export type WorkspaceOverlayKind =
	| 'palette'
	| 'switcher'
	| 'new_machine'
	| 'find'
	| 'transient'
	| null;

export interface WorkspaceHistorySnapshot {
	machine: string;
	threadId: string | null;
	draft: boolean;
	mobileTab: MobileTab;
	mobileFileOpen: boolean;
	inspectorMode: InspectorMode | null;
	machineTab: MachineInspectorTab;
	fileTabId: string | null;
	inspectorFullWidth: boolean;
	overlay: WorkspaceOverlayKind;
	transientId: number | null;
	transientDepth?: number;
	/**
	 * What the centre shows in the thread's place: GOAL_LIST for the list of all
	 * goals, GOAL_LOG for the lead's log on a goal's page. Null or absent for the
	 * thread itself, which is the goal's page when the thread leads one.
	 */
	goal?: string | null;
	/** Non-null when Workspace settings fills the centre ('shortcuts' | 'composer'). */
	settings?: 'shortcuts' | 'composer' | null;
}

/** `goal` in a snapshot when the centre shows the list of all goals. */
export const GOAL_LIST = '*';
/** `goal` in a snapshot when a goal's page shows its lead's log. */
export const GOAL_LOG = 'log';

/** What a link says about goals, beyond the thread it names. */
export interface GoalLink {
	/** `goal=*`: the list of all goals. */
	list?: boolean;
	/** `log=1`: the lead's log, on the goal's page. */
	log?: boolean;
	/** `inspector=goal` with no goal named: the goal of the thread the link names. */
	panel?: boolean;
}

/**
 * Reads a link's goal. Today's shape is `?thread=<lead>` for a goal's page, with `log=1`
 * for the lead's log, and `goal=*` for the list. A link from when a goal was a panel
 * (`inspector=goal&goal=<lead>`) names its page's thread in `goal`, so the answer carries
 * the thread to open in place of the link's own.
 */
export function readGoalLink(params: URLSearchParams): { threadId?: string; goal?: GoalLink } {
	const goal = params.get('goal') || '';
	const panel = params.get('inspector') === 'goal';
	if (goal === GOAL_LIST) return { goal: { list: true } };
	if (panel && goal) return { threadId: goal };
	if (panel) return { goal: { panel: true } };
	if (params.get('log') === '1' && params.get('thread')) return { goal: { log: true } };
	return {};
}

export interface WorkspaceHistoryEntry extends WorkspaceHistorySnapshot {
	v: 1;
	id: number;
}

export type ShallowTransitionKind = 'noop' | 'back' | 'push' | 'replace';

/** Bounded cap on the in-memory shadow history stack (Day-2 accumulation guard). */
export const MAX_SHALLOW_HISTORY_ENTRIES = 64;

const VALID_MOBILE_TABS = new Set<string>(['inbox', 'chat', 'preview', 'project']);
// `goal` was the Goal panel's mode: an entry written then is still read, and lands on the goal's page.
const VALID_INSPECTOR_MODES = new Set<string>(['machine', 'preview', 'browser', 'file', 'commit', 'goal']);
const VALID_MACHINE_TABS = new Set<string>(['overview', 'access', 'automations', 'snapshots']);
const VALID_OVERLAYS = new Set<string>(['palette', 'switcher', 'new_machine', 'find', 'transient']);

export function normalizeMobileTab(raw: unknown): MobileTab {
	if (typeof raw === 'string' && VALID_MOBILE_TABS.has(raw)) {
		return raw as MobileTab;
	}
	return 'chat';
}

export function normalizeMachineTab(raw: unknown): MachineInspectorTab {
	if (typeof raw === 'string' && VALID_MACHINE_TABS.has(raw)) {
		return raw as MachineInspectorTab;
	}
	return 'overview';
}

export function isSecondaryMachineTab(tab: MachineInspectorTab): boolean {
	return tab === 'snapshots' || tab === 'automations';
}

export function isWorkspaceHistoryEntry(raw: unknown): raw is WorkspaceHistoryEntry {
	if (!raw || typeof raw !== 'object') return false;
	const o = raw as Record<string, unknown>;
	if (o.v !== 1 || typeof o.id !== 'number' || !Number.isFinite(o.id)) return false;
	if (typeof o.machine !== 'string') return false;
	if (o.threadId !== null && typeof o.threadId !== 'string') return false;
	if (typeof o.draft !== 'boolean') return false;
	if (typeof o.mobileTab !== 'string' || !VALID_MOBILE_TABS.has(o.mobileTab)) return false;
	if (typeof o.mobileFileOpen !== 'boolean') return false;
	if (
		o.inspectorMode !== null &&
		(typeof o.inspectorMode !== 'string' || !VALID_INSPECTOR_MODES.has(o.inspectorMode))
	) {
		return false;
	}
	if (typeof o.machineTab !== 'string' || !VALID_MACHINE_TABS.has(o.machineTab)) return false;
	if (o.fileTabId !== null && typeof o.fileTabId !== 'string') return false;
	if (typeof o.inspectorFullWidth !== 'boolean') return false;
	if (o.overlay !== null && (typeof o.overlay !== 'string' || !VALID_OVERLAYS.has(o.overlay))) {
		return false;
	}
	if (o.transientId !== null && typeof o.transientId !== 'number') return false;
	if (o.transientDepth !== undefined && typeof o.transientDepth !== 'number') return false;
	if (o.goal !== undefined && o.goal !== null && typeof o.goal !== 'string') return false;
	if (o.settings !== undefined && o.settings !== null && o.settings !== 'shortcuts' && o.settings !== 'composer') {
		return false;
	}
	return true;
}

export function snapshotsEqual(a: WorkspaceHistorySnapshot, b: WorkspaceHistorySnapshot): boolean {
	return (
		a.machine === b.machine &&
		a.threadId === b.threadId &&
		a.draft === b.draft &&
		a.mobileTab === b.mobileTab &&
		a.mobileFileOpen === b.mobileFileOpen &&
		a.inspectorMode === b.inspectorMode &&
		a.machineTab === b.machineTab &&
		a.fileTabId === b.fileTabId &&
		a.inspectorFullWidth === b.inspectorFullWidth &&
		a.overlay === b.overlay &&
		a.transientId === b.transientId &&
		(a.goal ?? null) === (b.goal ?? null) &&
		(a.settings ?? null) === (b.settings ?? null) &&
		(a.transientDepth ?? (a.overlay === 'transient' ? 1 : 0)) ===
			(b.transientDepth ?? (b.overlay === 'transient' ? 1 : 0))
	);
}

/**
 * Normalizes viewport-irrelevant fields so equality & parent-match checks stay exact
 * (e.g. closing Machine inspector after switching Overview -> Access still matches the
 * parent Chat snapshot, and mobile Chat ignores stale desktop inspectorMode values).
 */
export function canonicalizeSnapshot(
	s: WorkspaceHistorySnapshot,
	isMobile = false
): WorkspaceHistorySnapshot {
	s = upgradeGoalPanelEntry(s);
	const mobileTab = isMobile ? normalizeMobileTab(s.mobileTab) : 'chat';
	const mobileFileOpen = isMobile ? Boolean(s.mobileFileOpen) : false;
	let inspectorMode: InspectorMode | null;
	if (isMobile) {
		if (mobileTab === 'project') {
			// A commit's diff is a pane on a phone, in the place the Machine panel has.
			inspectorMode = s.inspectorMode === 'commit' ? 'commit' : 'machine';
		} else if (mobileTab === 'preview') {
			inspectorMode = s.inspectorMode === 'browser' ? 'browser' : 'preview';
		} else {
			inspectorMode = null;
		}
	} else {
		inspectorMode = s.inspectorMode;
	}
	const fileOpen = isMobile ? mobileFileOpen : inspectorMode === 'file';
	const inMachine = inspectorMode === 'machine';
	const threadId = s.draft ? null : s.threadId;
	return {
		machine: s.machine,
		threadId,
		draft: s.draft,
		mobileTab,
		mobileFileOpen,
		inspectorMode,
		machineTab: inMachine ? normalizeMachineTab(s.machineTab) : 'overview',
		fileTabId: fileOpen ? s.fileTabId : null,
		inspectorFullWidth: !isMobile && inspectorMode !== null ? s.inspectorFullWidth : false,
		overlay: s.overlay,
		transientId: s.overlay === 'transient' ? s.transientId : null,
		transientDepth: s.overlay === 'transient' ? (s.transientDepth ?? 1) : 0,
		goal: s.goal === GOAL_LIST ? GOAL_LIST : s.goal === GOAL_LOG && threadId ? GOAL_LOG : null,
		settings: s.settings === 'shortcuts' || s.settings === 'composer' ? s.settings : null
	};
}

/**
 * An entry from when a goal was a panel beside the thread (`inspectorMode: 'goal'`,
 * `goal` a `machine:lead` key or GOAL_LIST). Its goal is now the lead's own thread
 * in the centre, so the entry becomes that thread, or the list.
 */
export function upgradeGoalPanelEntry(s: WorkspaceHistorySnapshot): WorkspaceHistorySnapshot {
	if ((s.inspectorMode as string | null) !== 'goal') return s;
	const key = s.goal ?? '';
	const at = key.indexOf(':');
	if (at <= 0 || at === key.length - 1) {
		return { ...s, inspectorMode: null, inspectorFullWidth: false, mobileTab: 'chat', goal: GOAL_LIST };
	}
	return {
		...s,
		machine: key.slice(0, at),
		threadId: key.slice(at + 1),
		draft: false,
		inspectorMode: null,
		inspectorFullWidth: false,
		mobileTab: 'chat',
		goal: null
	};
}

function isFileOpen(s: WorkspaceHistorySnapshot, isMobile: boolean): boolean {
	return isMobile ? s.mobileFileOpen : s.inspectorMode === 'file';
}

/**
 * Classifies a Workspace UI transition into shallow history operations:
 * - 'noop': identical snapshot
 * - 'back': in-app close/back returned directly to the parent snapshot on our stack
 * - 'push': hierarchical drill-down, thread/machine switch, file open, or overlay open
 * - 'replace': sibling tab switch, draft->created promotion, or navigating out of an overlay
 */
export function classifyHistoryTransition(
	rawPrev: WorkspaceHistorySnapshot,
	rawNext: WorkspaceHistorySnapshot,
	rawParent: WorkspaceHistorySnapshot | null,
	isMobile: boolean
): ShallowTransitionKind {
	const prev = canonicalizeSnapshot(rawPrev, isMobile);
	const next = canonicalizeSnapshot(rawNext, isMobile);
	const parent = rawParent ? canonicalizeSnapshot(rawParent, isMobile) : null;

	if (snapshotsEqual(prev, next)) return 'noop';

	// Initial hydration before a machine was resolved should replace the base entry.
	if (!prev.machine && next.machine) return 'replace';

	// Returning via an in-app Back/Close/Escape button to the exact snapshot immediately
	// beneath us pops history instead of duplicating the parent on top.
	if (parent && snapshotsEqual(next, parent)) {
		return 'back';
	}

	// Overlay transitions (command palette, machine switcher, new machine modal, find, lightboxes).
	if (
		prev.overlay !== next.overlay ||
		prev.transientId !== next.transientId ||
		(prev.transientDepth ?? 0) !== (next.transientDepth ?? 0)
	) {
		if (prev.overlay === null && next.overlay !== null) {
			return 'push';
		}
		if (prev.overlay !== null && next.overlay === null) {
			// Dismissed an overlay while navigating somewhere else (e.g. picking a thread from
			// Command Palette): replace the ephemeral overlay entry so Back skips the palette.
			return 'replace';
		}
		// Nested transient overlay (stack depth increased) pushes; swapping one transient
		// overlay for another at the same depth (e.g. mobile action sheet -> ConfirmDialog) replaces.
		if (
			prev.overlay === 'transient' &&
			next.overlay === 'transient' &&
			(next.transientDepth ?? 1) > (prev.transientDepth ?? 1) &&
			(next.transientId ?? 0) > (prev.transientId ?? 0)
		) {
			return 'push';
		}
		return 'replace';
	}

	// File viewer open/close (both mobile full-screen file preview and desktop file inspector).
	const prevFile = isFileOpen(prev, isMobile);
	const nextFile = isFileOpen(next, isMobile);
	if (!prevFile && nextFile) return 'push';
	if (prevFile && nextFile && prev.fileTabId !== next.fileTabId) {
		// Switching sibling file tabs stays a single Back step away from closing the viewer.
		return 'replace';
	}
	if (prevFile && !nextFile && prev.machine === next.machine && prev.threadId === next.threadId) {
		return 'replace';
	}

	// Desktop inspector full-width expand pushes so Back restores split view first.
	if (!isMobile && !prev.inspectorFullWidth && next.inspectorFullWidth) {
		return 'push';
	}

	// Machine secondary sub-views (Overview/Access -> Snapshots/Automations) push so Back returns to Overview.
	const inMachineView = next.inspectorMode === 'machine';
	const wasInMachineView = prev.inspectorMode === 'machine';
	if (inMachineView && wasInMachineView && prev.machineTab !== next.machineTab) {
		if (!isSecondaryMachineTab(prev.machineTab) && isSecondaryMachineTab(next.machineTab)) {
			return 'push';
		}
		// Peer sibling tab switches (Overview <-> Access) never trap the Back button.
		return 'replace';
	}

	// All goals, and a goal's log, each sit one step above what the centre showed: Back
	// returns there. Leaving one for the thread under it by another path replaces.
	if (
		prev.goal !== next.goal &&
		prev.machine === next.machine &&
		prev.threadId === next.threadId &&
		prev.draft === next.draft &&
		prev.mobileTab === next.mobileTab
	) {
		return prev.goal === null ? 'push' : 'replace';
	}

	// Workspace settings sits one step above what the centre showed; switching sections replaces so Back closes settings in one step.
	if (
		(prev.settings ?? null) !== (next.settings ?? null) &&
		prev.machine === next.machine &&
		prev.threadId === next.threadId &&
		prev.draft === next.draft &&
		prev.mobileTab === next.mobileTab
	) {
		return (prev.settings ?? null) === null ? 'push' : 'replace';
	}

	// Mobile surface drill-downs (Inbox -> Chat/Preview/Machine, Chat -> Preview/Machine).
	if (isMobile && prev.mobileTab !== next.mobileTab) {
		if (prev.mobileTab === 'inbox' && next.mobileTab !== 'inbox') return 'push';
		if (prev.mobileTab === 'chat' && (next.mobileTab === 'preview' || next.mobileTab === 'project')) {
			return 'push';
		}
		if (prev.mobileTab === 'chat' && next.mobileTab === 'inbox') {
			// Deep-linked directly to Chat and tapped `<` to Inbox: push so Back returns cleanly.
			return 'push';
		}
		if (
			(prev.mobileTab === 'preview' && next.mobileTab === 'project') ||
			(prev.mobileTab === 'project' && next.mobileTab === 'preview')
		) {
			return 'push';
		}
		return 'replace';
	}

	// Thread / machine / draft navigation.
	const threadOrMachineChanged =
		prev.machine !== next.machine || prev.threadId !== next.threadId || prev.draft !== next.draft;
	if (threadOrMachineChanged) {
		// Submitting a draft turns it into a concrete thread: replace so Back never reopens an empty draft.
		if (prev.draft && !next.draft && next.threadId !== null && prev.machine === next.machine) {
			return 'replace';
		}
		// Resolving an unloaded thread id for the first time without user draft intent.
		if (!prev.draft && prev.threadId === null && next.threadId !== null && prev.machine === next.machine) {
			return 'replace';
		}
		return 'push';
	}

	// Desktop inspector open/close/switch.
	if (!isMobile && prev.inspectorMode !== next.inspectorMode) {
		if (prev.inspectorMode === null && next.inspectorMode !== null) {
			return 'push';
		}
		// Switching sibling inspector modes (Machine <-> Preview <-> Browser) replaces.
		return 'replace';
	}

	return 'replace';
}

export class ShallowHistoryStack {
	#entries: WorkspaceHistoryEntry[] = [];
	#index = -1;
	#nextId = 1;

	get current(): WorkspaceHistoryEntry | null {
		return this.#index >= 0 && this.#index < this.#entries.length
			? this.#entries[this.#index]
			: null;
	}

	get parent(): WorkspaceHistoryEntry | null {
		return this.#index > 0 ? this.#entries[this.#index - 1] : null;
	}

	get length(): number {
		return this.#entries.length;
	}

	get index(): number {
		return this.#index;
	}

	reset(
		snapshot: WorkspaceHistorySnapshot,
		existingId?: number,
		isMobile = false
	): WorkspaceHistoryEntry {
		const id = existingId !== undefined ? existingId : this.#nextId++;
		if (existingId !== undefined && existingId >= this.#nextId) {
			this.#nextId = existingId + 1;
		}
		const entry: WorkspaceHistoryEntry = {
			...canonicalizeSnapshot(snapshot, isMobile),
			v: 1,
			id
		};
		this.#entries = [entry];
		this.#index = 0;
		return entry;
	}

	push(snapshot: WorkspaceHistorySnapshot, isMobile = false): WorkspaceHistoryEntry {
		const entry: WorkspaceHistoryEntry = {
			...canonicalizeSnapshot(snapshot, isMobile),
			v: 1,
			id: this.#nextId++
		};
		// Discard forward entries on new branch navigation, matching browser history semantics.
		if (this.#index < this.#entries.length - 1) {
			this.#entries = this.#entries.slice(0, this.#index + 1);
		}
		this.#entries.push(entry);
		if (this.#entries.length > MAX_SHALLOW_HISTORY_ENTRIES) {
			const overflow = this.#entries.length - MAX_SHALLOW_HISTORY_ENTRIES;
			this.#entries.splice(0, overflow);
		}
		this.#index = this.#entries.length - 1;
		return entry;
	}

	replace(snapshot: WorkspaceHistorySnapshot, isMobile = false): WorkspaceHistoryEntry {
		if (this.#index < 0 || this.#entries.length === 0) {
			return this.reset(snapshot, undefined, isMobile);
		}
		const entry: WorkspaceHistoryEntry = {
			...canonicalizeSnapshot(snapshot, isMobile),
			v: 1,
			id: this.#nextId++
		};
		this.#entries[this.#index] = entry;
		return entry;
	}

	stepBack(): WorkspaceHistoryEntry | null {
		if (this.#index <= 0) return null;
		this.#index -= 1;
		return this.#entries[this.#index];
	}

	/**
	 * Synchronizes the shadow stack cursor when the browser fires popstate (Back or Forward).
	 * Returns true if the popped entry was already known on the stack.
	 */
	syncToPopped(entry: WorkspaceHistoryEntry, isMobile = false): boolean {
		if (entry.id >= this.#nextId) {
			this.#nextId = entry.id + 1;
		}
		const foundIdx = this.#entries.findIndex((e) => e.id === entry.id);
		if (foundIdx >= 0) {
			this.#index = foundIdx;
			this.#entries[foundIdx] = { ...canonicalizeSnapshot(entry, isMobile), v: 1, id: entry.id };
			return true;
		}
		// Entry came from before a reload or outside our capped window: re-anchor cleanly.
		this.reset(entry, entry.id, isMobile);
		return false;
	}
}
