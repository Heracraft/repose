/**
 * Desk tabs: the small set of threads you are working in, each with what stood beside it
 * (the dock surface and its width, the side thread, the file tabs, the Preview target, the
 * shown terminal). The header strip draws the set, the store applies a desk when its tab is
 * shown, and the set survives a reload in localStorage.
 *
 * A tab holds a view and no process: closing one changes what is on screen and nothing else.
 * This module knows nothing of the store, so the store may call it (as threadHistory).
 */
import type { FileViewMode, InspectorMode, PreviewTarget } from './types';

export const DESK_TABS_KEY = 'repose.ws.tabs.v1';
export const MAX_DESK_TABS = 24;
export const MAX_DESK_FILES = 12;
/** A tab being dragged: onto another tab to move it, onto the dock to open it beside. */
export const DESK_TAB_DRAG_TYPE = 'application/x-repose-desk-tab';
/** The side thread's head being dragged: onto the strip to give it the centre. */
export const DESK_SIDE_DRAG_TYPE = 'application/x-repose-side-thread';
const MAX_CLOSED = 10;
/** Machines whose shared surface is remembered. */
const MAX_SHARED = 32;
const PERSIST_MS = 300;

export interface DeskFile {
	path: string;
	worktree?: string;
	startLine?: number;
	endLine?: number;
	viewMode?: FileViewMode;
	/** The file dock's own italic slot. */
	isPreview?: boolean;
}

export interface DeskCommit {
	machine: string;
	sha: string;
	worktree?: string;
	threadId: string;
	goalLead?: string;
}

/**
 * What stood beside a thread when its tab was last shown. The files, the side thread and the
 * commit belong to the thread. Preview, the machine's browser and its panel belong to the
 * machine (`MachineSurface`), since every thread that edits an app looks at the same app.
 */
export interface Desk {
	dock: InspectorMode | null;
	/** When you last chose this desk's surface, to weigh it against the machine's own. */
	dockAt?: number;
	dockPct: number;
	machinePx: number;
	side: { machine: string; threadId: string; kept: boolean } | null;
	commit: DeskCommit | null;
	files: DeskFile[];
	/** Index into files, or -1. */
	shownFile: number;
	preview: PreviewTarget;
	previewPicked: boolean;
	/** You picked this Preview target while this thread was shown: it comes back with the tab. */
	previewOwn?: boolean;
	terminalId: string | null;
	terminalOpen: boolean;
	/** On a phone: the panel that was up for this thread. */
	phonePanel?: 'chat' | 'preview' | 'project';
}

export interface DeskTab {
	machine: string;
	threadId: string;
	/** False for the one italic tab, which the next thread you open replaces. */
	kept: boolean;
	desk: Desk | null;
	/** The title when last seen, for a tab whose machine has not answered yet. */
	title?: string;
	agent?: string;
	shownAt: number;
}

export interface DeskTabRef {
	machine: string;
	threadId: string;
}

/** A surface every thread of a machine shares: it stays up while you move between them. */
export type SharedSurface = 'preview' | 'browser' | 'machine';

export function isSharedSurface(dock: InspectorMode | null | undefined): dock is SharedSurface {
	return dock === 'preview' || dock === 'browser' || dock === 'machine';
}

export interface MachineSurface {
	/** The shared surface you left up, or null once you closed it. */
	surface: SharedSurface | null;
	at: number;
	preview: PreviewTarget;
	previewPicked: boolean;
}

/** A closed tab, with its place and its desk, so it can come back as it was. */
interface ClosedTab {
	tab: DeskTab;
	index: number;
}

export function deskTabKey(machine: string, threadId: string): string {
	return `${machine}::${threadId}`;
}

function isRef(v: unknown): v is DeskTabRef {
	const r = v as DeskTabRef | null;
	return Boolean(r && typeof r.machine === 'string' && r.machine && typeof r.threadId === 'string' && r.threadId);
}

function num(v: unknown, fallback: number, min: number, max: number): number {
	return typeof v === 'number' && Number.isFinite(v) ? Math.min(max, Math.max(min, v)) : fallback;
}

const DOCKS: readonly string[] = ['preview', 'browser', 'machine', 'file', 'diff', 'commit', 'thread'];

/** A desk as it came out of storage, with nothing trusted. */
export function sanitizeDesk(raw: unknown): Desk | null {
	if (!raw || typeof raw !== 'object') return null;
	const d = raw as Record<string, unknown>;
	const files: DeskFile[] = [];
	if (Array.isArray(d.files)) {
		for (const f of d.files as Record<string, unknown>[]) {
			if (!f || typeof f.path !== 'string') continue;
			files.push({
				path: f.path,
				worktree: typeof f.worktree === 'string' ? f.worktree : undefined,
				startLine: typeof f.startLine === 'number' ? f.startLine : undefined,
				endLine: typeof f.endLine === 'number' ? f.endLine : undefined,
				viewMode: typeof f.viewMode === 'string' ? (f.viewMode as FileViewMode) : undefined,
				isPreview: f.isPreview === true ? true : undefined
			});
			if (files.length >= MAX_DESK_FILES) break;
		}
	}
	const side = d.side as Record<string, unknown> | null;
	const commit = d.commit as Record<string, unknown> | null;
	const preview = d.preview as Record<string, unknown> | null;
	const port = preview && preview.kind === 'port' ? Number(preview.port) : NaN;
	const dock = typeof d.dock === 'string' && DOCKS.includes(d.dock) ? (d.dock as InspectorMode) : null;
	const panel = d.phonePanel;
	return {
		dock,
		dockAt: typeof d.dockAt === 'number' && Number.isFinite(d.dockAt) ? d.dockAt : undefined,
		dockPct: num(d.dockPct, 40, 28, 60),
		machinePx: num(d.machinePx, 360, 340, 460),
		side: isRef(side) ? { machine: side.machine, threadId: side.threadId, kept: side.kept === true } : null,
		commit:
			commit && isRef(commit) && typeof commit.sha === 'string'
				? {
						machine: commit.machine as string,
						threadId: commit.threadId as string,
						sha: commit.sha,
						worktree: typeof commit.worktree === 'string' ? commit.worktree : undefined,
						goalLead: typeof commit.goalLead === 'string' ? commit.goalLead : undefined
					}
				: null,
		files,
		shownFile: files.length > 0 ? Math.round(num(d.shownFile, -1, -1, files.length - 1)) : -1,
		preview:
			Number.isInteger(port) && port > 0 && port < 65536
				? typeof preview?.path === 'string' && preview.path
					? { kind: 'port', port, path: preview.path }
					: { kind: 'port', port }
				: { kind: 'browser' },
		previewPicked: d.previewPicked === true,
		previewOwn: d.previewOwn === true ? true : undefined,
		terminalId: typeof d.terminalId === 'string' ? d.terminalId : null,
		terminalOpen: d.terminalOpen === true,
		phonePanel: panel === 'preview' || panel === 'project' || panel === 'chat' ? panel : undefined
	};
}

function sanitizePreview(raw: unknown): PreviewTarget {
	const p = raw as Record<string, unknown> | null;
	const port = p && p.kind === 'port' ? Number(p.port) : NaN;
	if (!Number.isInteger(port) || port <= 0 || port > 65535) return { kind: 'browser' };
	return typeof p?.path === 'string' && p.path
		? { kind: 'port', port, path: p.path }
		: { kind: 'port', port };
}

function sanitizeShared(raw: unknown): Record<string, MachineSurface> {
	const out: Record<string, MachineSurface> = {};
	if (!raw || typeof raw !== 'object') return out;
	for (const [machine, v] of Object.entries(raw as Record<string, unknown>).slice(0, MAX_SHARED)) {
		const m = v as Record<string, unknown> | null;
		if (!machine || !m || typeof m !== 'object') continue;
		out[machine] = {
			surface: isSharedSurface(m.surface as InspectorMode) ? (m.surface as SharedSurface) : null,
			at: num(m.at, 0, 0, Number.MAX_SAFE_INTEGER),
			preview: sanitizePreview(m.preview),
			previewPicked: m.previewPicked === true
		};
	}
	return out;
}

function sanitizeTabs(raw: unknown): DeskTab[] {
	if (!Array.isArray(raw)) return [];
	const out: DeskTab[] = [];
	const seen: Record<string, boolean> = {};
	let previewTaken = false;
	for (const t of raw as Record<string, unknown>[]) {
		if (!isRef(t)) continue;
		const key = deskTabKey(t.machine, t.threadId);
		if (seen[key]) continue;
		seen[key] = true;
		let kept = t.kept !== false;
		if (!kept) {
			// One italic tab at most.
			if (previewTaken) kept = true;
			previewTaken = true;
		}
		out.push({
			machine: t.machine,
			threadId: t.threadId,
			kept,
			desk: sanitizeDesk(t.desk),
			title: typeof t.title === 'string' ? t.title.slice(0, 200) : undefined,
			agent: typeof t.agent === 'string' ? t.agent.slice(0, 40) : undefined,
			shownAt: num(t.shownAt, 0, 0, Number.MAX_SAFE_INTEGER)
		});
		if (out.length >= MAX_DESK_TABS) break;
	}
	return out;
}

function sanitizeClosed(raw: unknown): ClosedTab[] {
	if (!Array.isArray(raw)) return [];
	const out: ClosedTab[] = [];
	for (const c of raw as Record<string, unknown>[]) {
		// Round 1 kept a bare reference: it comes back at the end, with no desk.
		const tab = sanitizeTabs([c?.tab ?? c])[0];
		if (!tab) continue;
		out.push({
			tab: { ...tab, kept: true },
			index: Math.round(num(c?.index, MAX_DESK_TABS, 0, MAX_DESK_TABS))
		});
	}
	return out.slice(-MAX_CLOSED);
}

function setAt<T>(list: readonly T[], at: number, value: T): T[] {
	const next = [...list];
	next[at] = value;
	return next;
}

function without<T>(list: readonly T[], at: number): T[] {
	const next = [...list];
	next.splice(at, 1);
	return next;
}

function insertAt<T>(list: readonly T[], at: number, value: T): T[] {
	const next = [...list];
	next.splice(at, 0, value);
	return next;
}

interface Storage {
	getItem(key: string): string | null;
	setItem(key: string, value: string): void;
}

function browserStorage(): Storage | null {
	try {
		return typeof localStorage === 'undefined' ? null : localStorage;
	} catch {
		return null;
	}
}

export class DeskTabs {
	#tabs = $state<DeskTab[]>([]);
	#closed: ClosedTab[] = [];
	#shared: Record<string, MachineSurface> = {};
	/** How many tabs the strip has room for; the rest sit behind its count. 0: not measured yet. */
	#capacity = $state(0);
	/** What agents put beside each thread and you have not looked at, by tab key. */
	#staged = $state<Record<string, number>>({});
	/** Counts up when an agent changes a desk, so the shown one is read again. */
	stagedNonce = $state(0);
	/** The tab being dragged, for the drop zone beside the centre. */
	dragging = $state<DeskTabRef | null>(null);
	#storage: Storage | null;
	#timer: ReturnType<typeof setTimeout> | null = null;

	constructor(storage: Storage | null = browserStorage()) {
		this.#storage = storage;
		this.#load();
	}

	#load(): void {
		if (!this.#storage) return;
		try {
			const raw = this.#storage.getItem(DESK_TABS_KEY);
			if (!raw) return;
			const parsed = JSON.parse(raw) as { tabs?: unknown; closed?: unknown; shared?: unknown };
			this.#tabs = sanitizeTabs(parsed.tabs);
			this.#closed = sanitizeClosed(parsed.closed);
			this.#shared = sanitizeShared(parsed.shared);
		} catch {
			this.#tabs = [];
		}
	}

	#persist(): void {
		if (!this.#storage || this.#timer) return;
		this.#timer = setTimeout(() => {
			this.#timer = null;
			this.flush();
		}, PERSIST_MS);
	}

	/** Writes the set now: a page that is closing has no later. */
	flush(): void {
		if (this.#timer) {
			clearTimeout(this.#timer);
			this.#timer = null;
		}
		if (!this.#storage) return;
		try {
			this.#storage.setItem(
				DESK_TABS_KEY,
				JSON.stringify({ tabs: this.#tabs, closed: this.#closed, shared: this.#shared })
			);
		} catch {
			// A browser without storage keeps the set until reload.
		}
	}

	get tabs(): readonly DeskTab[] {
		return this.#tabs;
	}

	/** The tabs you chose to keep, in strip order: the phone's Open section. */
	get kept(): DeskTab[] {
		return this.#tabs.filter((t) => t.kept);
	}

	get canReopen(): boolean {
		return this.#closed.length > 0;
	}

	/** The strip says how many tabs it has room for. A resize moves no tab. */
	set capacity(room: number) {
		this.#capacity = Math.max(0, Math.floor(room) || 0);
	}

	get capacity(): number {
		return this.#capacity;
	}

	/** The tabs in the strip: the first ones, as many as it has room for. */
	get strip(): readonly DeskTab[] {
		return this.#capacity > 0 ? this.#tabs.slice(0, this.#capacity) : this.#tabs;
	}

	#index(machine: string, threadId: string): number {
		return this.#tabs.findIndex((t) => t.machine === machine && t.threadId === threadId);
	}

	find(machine: string, threadId: string): DeskTab | undefined {
		return this.#tabs[this.#index(machine, threadId)];
	}

	has(machine: string, threadId: string): boolean {
		return this.#index(machine, threadId) >= 0;
	}

	/**
	 * A tab from behind the count takes the place of the tab in the strip you used longest ago,
	 * and that one goes behind the count. Every other tab stays where it is.
	 */
	#intoStrip(tabs: DeskTab[], at: number): DeskTab[] {
		const room = this.#capacity;
		if (room <= 0 || at < room || at >= tabs.length) return tabs;
		let oldest = 0;
		for (let i = 1; i < room; i += 1) {
			if (tabs[i].shownAt < tabs[oldest].shownAt) oldest = i;
		}
		const next = [...tabs];
		[next[oldest], next[at]] = [next[at], next[oldest]];
		return next;
	}

	/**
	 * The centre shows this thread: its tab, or the italic one in its place. Returns the tab,
	 * whose desk (when it has one) the caller puts back.
	 */
	enter(machine: string, threadId: string, opts?: { keep?: boolean; now?: number }): DeskTab {
		const now = opts?.now ?? Date.now();
		const at = this.#index(machine, threadId);
		if (at >= 0) {
			const tab = this.#tabs[at];
			const next = { ...tab, shownAt: now, kept: tab.kept || Boolean(opts?.keep) };
			this.#tabs = this.#intoStrip(setAt(this.#tabs, at, next), at);
			this.#persist();
			return next;
		}
		const tab: DeskTab = { machine, threadId, kept: Boolean(opts?.keep), desk: null, shownAt: now };
		const slot = tab.kept ? -1 : this.#tabs.findIndex((t) => !t.kept);
		let next = slot >= 0 ? setAt(this.#tabs, slot, tab) : [...this.#tabs, tab];
		next = this.#intoStrip(next, next.indexOf(tab));
		if (next.length > MAX_DESK_TABS) {
			// The tab you showed longest ago leaves; it stays in the rail.
			let oldest = -1;
			for (let i = 0; i < next.length; i += 1) {
				if (next[i] === tab) continue;
				if (oldest < 0 || next[i].shownAt < next[oldest].shownAt) oldest = i;
			}
			if (oldest >= 0) {
				this.#noteClosed(next[oldest], oldest);
				next = without(next, oldest);
			}
		}
		this.#tabs = next;
		this.#persist();
		return tab;
	}

	/** You sent, answered, opened something beside it, double-clicked or dragged: the tab stays. */
	keep(machine: string, threadId: string): void {
		const at = this.#index(machine, threadId);
		if (at < 0 || this.#tabs[at].kept) return;
		this.#tabs = setAt(this.#tabs, at, { ...this.#tabs[at], kept: true });
		this.#persist();
	}

	/** What stands beside the thread now, kept for when its tab is shown again. */
	capture(machine: string, threadId: string, desk: Desk, seen?: { title?: string; agent?: string }): void {
		const at = this.#index(machine, threadId);
		if (at < 0) return;
		const tab = this.#tabs[at];
		this.#tabs = setAt(this.#tabs, at, {
			...tab,
			desk: { ...desk, files: desk.files.slice(0, MAX_DESK_FILES) },
			title: seen?.title || tab.title,
			agent: seen?.agent || tab.agent
		});
		this.#persist();
	}

	#noteClosed(tab: DeskTab, index: number): void {
		this.#closed = [
			...this.#closed.filter(
				(c) => !(c.tab.machine === tab.machine && c.tab.threadId === tab.threadId)
			),
			{ tab: { ...tab, kept: true }, index }
		].slice(-MAX_CLOSED);
	}

	/**
	 * Closes a tab. Returns the tab that takes the centre when the closed one was shown:
	 * its right neighbour, else its left, else nothing.
	 */
	close(machine: string, threadId: string): DeskTab | undefined {
		const at = this.#index(machine, threadId);
		if (at < 0) return undefined;
		this.#noteClosed(this.#tabs[at], at);
		const next = without(this.#tabs, at);
		this.#tabs = next;
		this.#persist();
		return next[at] ?? next[at - 1];
	}

	/**
	 * The tab closed last comes back in the place it had, with its desk. `exists` drops a
	 * thread deleted since.
	 */
	reopen(exists?: (ref: DeskTabRef) => boolean, now = Date.now()): DeskTabRef | undefined {
		while (this.#closed.length > 0) {
			const { tab, index } = this.#closed[this.#closed.length - 1];
			this.#closed = this.#closed.slice(0, -1);
			if (this.has(tab.machine, tab.threadId)) continue;
			if (exists && !exists(tab)) continue;
			const at = Math.min(index, this.#tabs.length);
			const next = insertAt(this.#tabs, at, { ...tab, kept: true, shownAt: now });
			this.#tabs = this.#intoStrip(next, at).slice(0, MAX_DESK_TABS);
			this.#persist();
			return { machine: tab.machine, threadId: tab.threadId };
		}
		return undefined;
	}

	/** A thread that was deleted or marked done has no tab, and no way back to one. */
	forget(machine: string, threadId: string): void {
		this.#closed = this.#closed.filter(
			(c) => !(c.tab.machine === machine && c.tab.threadId === threadId)
		);
		const key = deskTabKey(machine, threadId);
		if (key in this.#staged) {
			const next = { ...this.#staged };
			delete next[key];
			this.#staged = next;
		}
		const at = this.#index(machine, threadId);
		// A desk that held it beside another thread lets it go.
		let changed = false;
		const tabs = this.#tabs.map((t) => {
			if (t.desk?.side && t.desk.side.machine === machine && t.desk.side.threadId === threadId) {
				changed = true;
				return { ...t, desk: { ...t.desk, side: null, dock: t.desk.dock === 'thread' ? null : t.desk.dock } };
			}
			return t;
		});
		if (at >= 0) tabs.splice(at, 1);
		if (at >= 0 || changed) {
			this.#tabs = tabs;
			this.#persist();
		}
	}

	/** A thread sent from a draft gets its real id once the machine answers. */
	rename(machine: string, fromId: string, toId: string): void {
		const at = this.#index(machine, fromId);
		if (at < 0) return;
		if (this.has(machine, toId)) {
			this.#tabs = without(this.#tabs, at);
		} else {
			this.#tabs = setAt(this.#tabs, at, { ...this.#tabs[at], threadId: toId });
		}
		this.#persist();
	}

	/** Dragging a tab onto another puts it there, and keeps it. */
	move(from: DeskTabRef, before: DeskTabRef | null): void {
		const at = this.#index(from.machine, from.threadId);
		if (at < 0) return;
		const tab = { ...this.#tabs[at], kept: true };
		const rest = without(this.#tabs, at);
		const to = before
			? rest.findIndex((t) => t.machine === before.machine && t.threadId === before.threadId)
			: -1;
		this.#tabs = to >= 0 ? insertAt(rest, to, tab) : [...rest, tab];
		this.#persist();
	}

	/** The tab `delta` places from this one in the strip, round its ends. */
	step(machine: string | undefined, threadId: string | undefined, delta: 1 | -1): DeskTab | undefined {
		const strip = this.strip;
		const n = strip.length;
		if (n === 0) return undefined;
		const at =
			machine && threadId
				? strip.findIndex((t) => t.machine === machine && t.threadId === threadId)
				: -1;
		if (at < 0) return delta > 0 ? strip[0] : strip[n - 1];
		if (n === 1) return undefined;
		return strip[(at + delta + n) % n];
	}

	/** The tab at a place in the strip, from 1. Nine is the strip's last, as browsers have it. */
	at(position: number): DeskTab | undefined {
		const strip = this.strip;
		if (position === 9) return strip[strip.length - 1];
		return strip[position - 1];
	}

	// ---------- What a machine's threads share ----------

	/** The shared surface a machine has up (Preview, its browser, its panel) and its Preview target. */
	shared(machine: string): MachineSurface | undefined {
		return this.#shared[machine];
	}

	noteShared(machine: string, next: MachineSurface): void {
		const had = this.#shared[machine];
		if (
			had &&
			had.surface === next.surface &&
			had.at === next.at &&
			had.previewPicked === next.previewPicked &&
			JSON.stringify(had.preview) === JSON.stringify(next.preview)
		) {
			return;
		}
		const all = { ...this.#shared, [machine]: next };
		// A machine that is gone leaves its record behind: the oldest goes past the cap.
		const names = Object.keys(all);
		if (names.length > MAX_SHARED) {
			const oldest = names
				.filter((m) => m !== machine)
				.sort((a, b) => all[a].at - all[b].at)[0];
			if (oldest) delete all[oldest];
		}
		this.#shared = all;
		this.#persist();
	}

	// ---------- What agents put beside a thread ----------

	/** How many things an agent put beside this thread that you have not opened. */
	staged(machine: string, threadId: string): number {
		return this.#staged[deskTabKey(machine, threadId)] ?? 0;
	}

	noteStaged(machine: string, threadId: string, unseen: number): void {
		const key = deskTabKey(machine, threadId);
		const n = Math.max(0, Math.round(unseen) || 0);
		if ((this.#staged[key] ?? 0) !== n) {
			const next = { ...this.#staged };
			if (n > 0) next[key] = n;
			else delete next[key];
			this.#staged = next;
		}
		this.stagedNonce += 1;
	}

	/** For tests. */
	reset(): void {
		this.#tabs = [];
		this.#closed = [];
		this.#shared = {};
		this.#capacity = 0;
		this.#staged = {};
		this.dragging = null;
	}
}

export const deskTabs = new DeskTabs();
