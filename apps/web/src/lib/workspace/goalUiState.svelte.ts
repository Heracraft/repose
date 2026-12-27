// Per-goal persistent UI state (DECISIONS I-2716).
// Keeps each goal's view mode (page vs log), expanded steps, done-steps fold,
// brief expansion, decision paging/filter, dismissed reply strip, scroll offset,
// beside-panel collapse state, and sidebar worker folds across thread switches
// and page reloads.
import { SvelteMap } from 'svelte/reactivity';
import type { SyncedGoalUiPrefs, SyncedGoalUiState } from './workspaceStateSync';

export type GoalViewMode = 'page' | 'log';
export type GoalDecisionFilter = 'all' | 'you' | 'agent';

export interface GoalUiPrefs {
	view: GoalViewMode;
	openStepIds: string[];
	doneFoldOpen: boolean;
	wordsOpen: boolean;
	decisionPages: number;
	decisionFilter: GoalDecisionFilter;
	dismissedExchangeTurnId?: string;
	/** User explicitly chose a view mode (prevents auto-switching when first steps arrive). */
	userPinnedView?: boolean;
	/** Epoch ms of last syncable preference change (0 if never updated). */
	updatedAt: number;
}

const UI_STORAGE_KEY = 'repose.ws.goalUi.v1';
const BESIDE_STORAGE_KEY = 'repose.ws.goalBesideCollapsed.v1';
const FOLDS_STORAGE_KEY = 'repose.ws.goalFolds.v1';
const MAX_ENTRIES = 200;

export function goalUiKey(machine: string, leadThreadId: string): string {
	return `${machine}:${leadThreadId}`;
}

function defaultPrefs(): GoalUiPrefs {
	return {
		view: 'page',
		openStepIds: [],
		doneFoldOpen: false,
		wordsOpen: false,
		decisionPages: 0,
		decisionFilter: 'all',
		updatedAt: 0
	};
}

function normalizeView(raw: unknown): GoalViewMode {
	return raw === 'log' ? 'log' : 'page';
}

function normalizeFilter(raw: unknown): GoalDecisionFilter {
	return raw === 'you' || raw === 'agent' ? raw : 'all';
}

function normalizeTimestamp(raw: unknown): number {
	return typeof raw === 'number' && Number.isFinite(raw) && raw >= 0 ? Math.trunc(raw) : 0;
}

function normalizePrefs(raw: unknown): GoalUiPrefs | null {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
	const r = raw as Record<string, unknown>;
	const openStepIds = Array.isArray(r.openStepIds)
		? Array.from(new Set(r.openStepIds.filter((x): x is string => typeof x === 'string' && x.length > 0)))
		: [];
	const decisionPages =
		typeof r.decisionPages === 'number' && Number.isFinite(r.decisionPages) && r.decisionPages >= 0
			? Math.floor(r.decisionPages)
			: 0;
	const out: GoalUiPrefs = {
		view: normalizeView(r.view),
		openStepIds,
		doneFoldOpen: r.doneFoldOpen === true,
		wordsOpen: r.wordsOpen === true,
		decisionPages,
		decisionFilter: normalizeFilter(r.decisionFilter),
		updatedAt: normalizeTimestamp(r.updatedAt)
	};
	if (typeof r.dismissedExchangeTurnId === 'string' && r.dismissedExchangeTurnId.length > 0) {
		out.dismissedExchangeTurnId = r.dismissedExchangeTurnId;
	}
	if (typeof r.userPinnedView === 'boolean') {
		out.userPinnedView = r.userPinnedView;
	}
	return out;
}

function safeStorage(): Storage | undefined {
	try {
		if (typeof localStorage === 'undefined') return undefined;
		return localStorage;
	} catch {
		return undefined;
	}
}

function setBoundedMap<K, V>(
	map: Map<K, V>,
	key: K,
	value: V,
	max = MAX_ENTRIES,
	onEvict?: (evictedKey: K) => void
): void {
	if (map.has(key)) map.delete(key);
	map.set(key, value);
	while (map.size > max) {
		const oldest = map.keys().next().value;
		if (oldest === undefined) break;
		map.delete(oldest);
		onEvict?.(oldest);
	}
}

class GoalUiStateStore {
	#prefs = new SvelteMap<string, GoalUiPrefs>();
	// Track which keys have an explicit view stored so getView() returns undefined until set.
	#viewSet = new SvelteMap<string, boolean>();
	// Non-reactive scroll cache avoids reactive churn on every scroll frame.
	#scrollTops = new Map<string, number>();
	#besideCollapsed = $state(false);
	#folds = new SvelteMap<string, boolean>();
	#foldUpdatedAt = new Map<string, number>();
	#listeners = new Set<() => void>();

	constructor() {
		this.hydrate();
	}

	subscribe(listener: () => void): () => void {
		this.#listeners.add(listener);
		return () => {
			this.#listeners.delete(listener);
		};
	}

	#notify(): void {
		for (const listener of this.#listeners) {
			try {
				listener();
			} catch {
				// Keep other subscribers running if one throws.
			}
		}
	}

	hydrate(): void {
		this.#prefs.clear();
		this.#viewSet.clear();
		this.#folds.clear();
		this.#foldUpdatedAt.clear();
		this.#besideCollapsed = false;

		const storage = safeStorage();
		if (!storage) return;

		try {
			const rawUi = storage.getItem(UI_STORAGE_KEY);
			if (rawUi) {
				const parsed: unknown = JSON.parse(rawUi);
				const entries: [string, unknown][] = Array.isArray(parsed)
					? parsed.filter(
							(e): e is [string, unknown] =>
								Array.isArray(e) && e.length >= 2 && typeof e[0] === 'string' && e[0].length > 0
						)
					: parsed && typeof parsed === 'object'
						? Object.entries(parsed as Record<string, unknown>)
						: [];
				for (const [key, val] of entries.slice(-MAX_ENTRIES)) {
					const wrapped =
						val && typeof val === 'object' && !Array.isArray(val) && 'p' in val
							? (val as { p: unknown; v?: unknown })
							: null;
					const rawPrefs = wrapped ? wrapped.p : val;
					const norm = normalizePrefs(rawPrefs);
					if (!norm) continue;
					const hasView = wrapped
						? wrapped.v === true
						: rawPrefs && typeof rawPrefs === 'object' && !Array.isArray(rawPrefs)
							? (rawPrefs as Record<string, unknown>).view === 'log' ||
								typeof (rawPrefs as Record<string, unknown>).userPinnedView === 'boolean'
							: false;
					setBoundedMap(this.#prefs, key, norm);
					if (hasView) setBoundedMap(this.#viewSet, key, true);
				}
			}
		} catch {
			// Ignore malformed storage entries.
		}

		try {
			this.#besideCollapsed = storage.getItem(BESIDE_STORAGE_KEY) === '1';
		} catch {
			this.#besideCollapsed = false;
		}

		try {
			const rawFolds = storage.getItem(FOLDS_STORAGE_KEY);
			if (rawFolds) {
				const parsed: unknown = JSON.parse(rawFolds);
				const entries: [string, unknown][] = Array.isArray(parsed)
					? parsed.filter(
							(e): e is [string, unknown] =>
								Array.isArray(e) && e.length >= 2 && typeof e[0] === 'string' && e[0].length > 0
						)
					: parsed && typeof parsed === 'object'
						? Object.entries(parsed as Record<string, unknown>)
						: [];
				for (const [groupId, val] of entries.slice(-MAX_ENTRIES)) {
					if (typeof val === 'boolean') {
						setBoundedMap(this.#folds, groupId, val, MAX_ENTRIES, (ev) => {
							this.#foldUpdatedAt.delete(ev);
						});
					} else if (val && typeof val === 'object' && !Array.isArray(val)) {
						const rec = val as { open?: unknown; updatedAt?: unknown };
						if (typeof rec.open === 'boolean') {
							setBoundedMap(this.#folds, groupId, rec.open, MAX_ENTRIES, (ev) => {
								this.#foldUpdatedAt.delete(ev);
							});
							const ts = normalizeTimestamp(rec.updatedAt);
							if (ts > 0) this.#foldUpdatedAt.set(groupId, ts);
						}
					}
				}
			}
		} catch {
			// Ignore malformed storage entries.
		}
	}

	#persistUi(): void {
		const storage = safeStorage();
		if (!storage) return;
		try {
			const entries: [string, { p: GoalUiPrefs; v: boolean }][] = [];
			for (const [k, v] of this.#prefs.entries()) {
				entries.push([k, { p: v, v: this.#viewSet.get(k) === true }]);
			}
			storage.setItem(UI_STORAGE_KEY, JSON.stringify(entries));
		} catch {
			// Ignore quota or privacy-mode storage errors.
		}
	}

	#persistBeside(): void {
		const storage = safeStorage();
		if (!storage) return;
		try {
			storage.setItem(BESIDE_STORAGE_KEY, this.#besideCollapsed ? '1' : '0');
		} catch {
			// Ignore storage errors.
		}
	}

	#persistFolds(): void {
		const storage = safeStorage();
		if (!storage) return;
		try {
			const entries: [string, { open: boolean; updatedAt: number }][] = [];
			for (const [k, v] of this.#folds.entries()) {
				entries.push([k, { open: v, updatedAt: this.#foldUpdatedAt.get(k) ?? 0 }]);
			}
			storage.setItem(FOLDS_STORAGE_KEY, JSON.stringify(entries));
		} catch {
			// Ignore storage errors.
		}
	}

	#update(
		machine: string,
		leadThreadId: string,
		updater: (prev: GoalUiPrefs) => GoalUiPrefs,
		markViewSet = false
	): void {
		if (!machine || !leadThreadId) return;
		const key = goalUiKey(machine, leadThreadId);
		const prev = this.#prefs.get(key) ?? defaultPrefs();
		const next = updater({ ...prev, openStepIds: [...prev.openStepIds] });
		setBoundedMap(this.#prefs, key, next, MAX_ENTRIES, (evicted) => {
			this.#viewSet.delete(evicted);
		});
		if (markViewSet || this.#viewSet.has(key)) {
			setBoundedMap(this.#viewSet, key, true);
		}
		this.#persistUi();
	}

	get(machine: string, leadThreadId: string): GoalUiPrefs {
		if (!machine || !leadThreadId) return defaultPrefs();
		const entry = this.#prefs.get(goalUiKey(machine, leadThreadId));
		if (!entry) return defaultPrefs();
		return { ...entry, openStepIds: [...entry.openStepIds] };
	}

	getView(machine: string, leadThreadId: string): GoalViewMode | undefined {
		if (!machine || !leadThreadId) return undefined;
		const key = goalUiKey(machine, leadThreadId);
		if (!this.#viewSet.get(key)) return undefined;
		return this.#prefs.get(key)?.view;
	}

	setView(
		machine: string,
		leadThreadId: string,
		view: GoalViewMode,
		opts?: { userPinned?: boolean }
	): void {
		if (!machine || !leadThreadId) return;
		const key = goalUiKey(machine, leadThreadId);
		const hadView = this.#viewSet.get(key) === true;
		const prev = this.#prefs.get(key) ?? defaultPrefs();
		const syncChanged = !hadView || prev.view !== view;
		const nextTs = syncChanged ? Math.max(Date.now(), prev.updatedAt) : prev.updatedAt;
		this.#update(
			machine,
			leadThreadId,
			(cur) => ({
				...cur,
				view,
				userPinnedView: opts?.userPinned !== undefined ? opts.userPinned : cur.userPinnedView,
				updatedAt: nextTs
			}),
			true
		);
		if (syncChanged) this.#notify();
	}

	toggleStep(machine: string, leadThreadId: string, stepId: string): void {
		if (!stepId) return;
		this.#update(machine, leadThreadId, (prev) => {
			const exists = prev.openStepIds.includes(stepId);
			return {
				...prev,
				openStepIds: exists
					? prev.openStepIds.filter((id) => id !== stepId)
					: [...prev.openStepIds, stepId]
			};
		});
	}

	setDoneFoldOpen(machine: string, leadThreadId: string, open: boolean): void {
		if (!machine || !leadThreadId) return;
		const key = goalUiKey(machine, leadThreadId);
		const prev = this.#prefs.get(key) ?? defaultPrefs();
		const nextOpen = Boolean(open);
		const syncChanged = prev.doneFoldOpen !== nextOpen;
		const nextTs = syncChanged ? Math.max(Date.now(), prev.updatedAt) : prev.updatedAt;
		this.#update(machine, leadThreadId, (cur) => ({
			...cur,
			doneFoldOpen: nextOpen,
			updatedAt: nextTs
		}));
		if (syncChanged) this.#notify();
	}

	setWordsOpen(machine: string, leadThreadId: string, open: boolean): void {
		if (!machine || !leadThreadId) return;
		const key = goalUiKey(machine, leadThreadId);
		const prev = this.#prefs.get(key) ?? defaultPrefs();
		const nextOpen = Boolean(open);
		const syncChanged = prev.wordsOpen !== nextOpen;
		const nextTs = syncChanged ? Math.max(Date.now(), prev.updatedAt) : prev.updatedAt;
		this.#update(machine, leadThreadId, (cur) => ({
			...cur,
			wordsOpen: nextOpen,
			updatedAt: nextTs
		}));
		if (syncChanged) this.#notify();
	}

	setDecisionPages(machine: string, leadThreadId: string, pages: number): void {
		const safePages = Number.isFinite(pages) && pages >= 0 ? Math.floor(pages) : 0;
		this.#update(machine, leadThreadId, (prev) => ({ ...prev, decisionPages: safePages }));
	}

	setDecisionFilter(machine: string, leadThreadId: string, filter: GoalDecisionFilter): void {
		if (!machine || !leadThreadId) return;
		const key = goalUiKey(machine, leadThreadId);
		const prev = this.#prefs.get(key) ?? defaultPrefs();
		const norm = normalizeFilter(filter);
		const syncChanged = prev.decisionFilter !== norm;
		const nextTs = syncChanged ? Math.max(Date.now(), prev.updatedAt) : prev.updatedAt;
		this.#update(machine, leadThreadId, (cur) => ({
			...cur,
			decisionFilter: norm,
			decisionPages: 0,
			updatedAt: nextTs
		}));
		if (syncChanged) this.#notify();
	}

	dismissExchange(machine: string, leadThreadId: string, turnId: string): void {
		if (!turnId) return;
		this.#update(machine, leadThreadId, (prev) => ({
			...prev,
			dismissedExchangeTurnId: turnId
		}));
	}

	getScrollTop(machine: string, leadThreadId: string): number {
		if (!machine || !leadThreadId) return 0;
		return this.#scrollTops.get(goalUiKey(machine, leadThreadId)) ?? 0;
	}

	setScrollTop(machine: string, leadThreadId: string, top: number): void {
		if (!machine || !leadThreadId) return;
		const safeTop = Number.isFinite(top) && top > 0 ? top : 0;
		setBoundedMap(this.#scrollTops, goalUiKey(machine, leadThreadId), safeTop);
	}

	get besideCollapsed(): boolean {
		return this.#besideCollapsed;
	}

	setBesideCollapsed(collapsed: boolean): void {
		const next = Boolean(collapsed);
		if (this.#besideCollapsed === next) return;
		this.#besideCollapsed = next;
		this.#persistBeside();
		this.#notify();
	}

	getGoalFoldOpen(groupId: string): boolean {
		if (!groupId) return false;
		return this.#folds.get(groupId) ?? false;
	}

	setGoalFoldOpen(groupId: string, open: boolean): void {
		if (!groupId) return;
		const next = Boolean(open);
		const prev = this.#folds.get(groupId) ?? false;
		const syncChanged = prev !== next;
		setBoundedMap(this.#folds, groupId, next, MAX_ENTRIES, (ev) => {
			this.#foldUpdatedAt.delete(ev);
		});
		if (syncChanged) {
			const now = Date.now();
			const nextFoldTs = Math.max(now, this.#foldUpdatedAt.get(groupId) ?? 0);
			this.#foldUpdatedAt.set(groupId, nextFoldTs);
			const existingPref = this.#prefs.get(groupId);
			if (existingPref) {
				setBoundedMap(
					this.#prefs,
					groupId,
					{
						...existingPref,
						openStepIds: [...existingPref.openStepIds],
						updatedAt: Math.max(now, existingPref.updatedAt)
					},
					MAX_ENTRIES,
					(evicted) => {
						this.#viewSet.delete(evicted);
					}
				);
				this.#persistUi();
			}
		}
		this.#persistFolds();
		if (syncChanged) this.#notify();
	}

	exportSynced(): SyncedGoalUiState {
		const entries: [string, SyncedGoalUiPrefs][] = [];
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside method
		const keys = new Set<string>();
		for (const [k, p] of this.#prefs.entries()) {
			if (
				this.#viewSet.get(k) ||
				p.wordsOpen ||
				p.doneFoldOpen ||
				p.decisionFilter !== 'all' ||
				p.updatedAt > 0
			) {
				keys.add(k);
			}
		}
		for (const [k, open] of this.#folds.entries()) {
			if (open || (this.#foldUpdatedAt.get(k) ?? 0) > 0) {
				keys.add(k);
			}
		}
		for (const k of keys) {
			const p = this.#prefs.get(k);
			const foldOpen = this.#folds.get(k) === true;
			const foldTs = this.#foldUpdatedAt.get(k) ?? 0;
			const updated_at = Math.max(p?.updatedAt ?? 0, foldTs);
			const item: SyncedGoalUiPrefs = {
				view: p?.view ?? 'page',
				updated_at
			};
			if (p?.wordsOpen) item.words_open = true;
			if (p?.doneFoldOpen) item.done_fold_open = true;
			if (p && p.decisionFilter !== 'all') item.decision_filter = p.decisionFilter;
			if (foldOpen) item.fold_open = true;
			entries.push([k, item]);
		}
		if (entries.length > MAX_ENTRIES) {
			entries.sort((a, b) =>
				b[1].updated_at !== a[1].updated_at
					? b[1].updated_at - a[1].updated_at
					: a[0].localeCompare(b[0])
			);
			entries.length = MAX_ENTRIES;
		}
		entries.sort((a, b) => a[0].localeCompare(b[0]));
		const by_goal = Object.fromEntries(entries);
		return this.#besideCollapsed ? { beside_collapsed: true, by_goal } : { by_goal };
	}

	applySynced(synced: SyncedGoalUiState | undefined): boolean {
		if (!synced || typeof synced !== 'object') return false;
		let changed = false;
		let besideChanged = false;
		let uiChanged = false;
		let foldsChanged = false;

		const nextBeside = synced.beside_collapsed === true;
		if (this.#besideCollapsed !== nextBeside) {
			this.#besideCollapsed = nextBeside;
			besideChanged = true;
			changed = true;
		}

		const byGoal = synced.by_goal && typeof synced.by_goal === 'object' ? synced.by_goal : {};
		for (const [rawKey, raw] of Object.entries(byGoal)) {
			const key = rawKey.trim();
			if (!key || !raw || typeof raw !== 'object') continue;
			const remoteView = normalizeView(raw.view);
			const remoteWords = raw.words_open === true;
			const remoteDoneFold = raw.done_fold_open === true;
			const remoteFilter = normalizeFilter(raw.decision_filter);
			const remoteFold = raw.fold_open === true;
			const remoteUpdatedAt = normalizeTimestamp(raw.updated_at);

			const hasFoldSignal = raw.fold_open !== undefined || this.#folds.has(key);
			if (hasFoldSignal) {
				const localFold = this.#folds.get(key) ?? false;
				const localFoldTs = this.#foldUpdatedAt.get(key) ?? 0;
				if (remoteUpdatedAt >= localFoldTs) {
					if (remoteFold !== localFold || (raw.fold_open !== undefined && !this.#folds.has(key))) {
						setBoundedMap(this.#folds, key, remoteFold, MAX_ENTRIES, (ev) => {
							this.#foldUpdatedAt.delete(ev);
						});
						this.#foldUpdatedAt.set(key, remoteUpdatedAt);
						foldsChanged = true;
						if (remoteFold !== localFold) changed = true;
					} else if (remoteUpdatedAt > localFoldTs && this.#folds.has(key)) {
						this.#foldUpdatedAt.set(key, remoteUpdatedAt);
						foldsChanged = true;
					}
				}
			}

			const hasGoalPrefsSignal =
				key.includes(':') ||
				this.#prefs.has(key) ||
				remoteView === 'log' ||
				remoteWords ||
				remoteDoneFold ||
				remoteFilter !== 'all';
			if (hasGoalPrefsSignal) {
				const prev = this.#prefs.get(key);
				const prevTs = prev?.updatedAt ?? 0;
				if (remoteUpdatedAt >= prevTs) {
					const base = prev ?? defaultPrefs();
					const hadView = this.#viewSet.get(key) === true;
					const shouldMarkView =
						hadView || remoteView === 'log' || (remoteUpdatedAt > 0 && key.includes(':'));
					const next: GoalUiPrefs = {
						...base,
						openStepIds: [...base.openStepIds],
						view: remoteView,
						wordsOpen: remoteWords,
						doneFoldOpen: remoteDoneFold,
						decisionFilter: remoteFilter,
						updatedAt: remoteUpdatedAt
					};
					const visibleDiff =
						!prev ||
						prev.view !== next.view ||
						prev.wordsOpen !== next.wordsOpen ||
						prev.doneFoldOpen !== next.doneFoldOpen ||
						prev.decisionFilter !== next.decisionFilter ||
						(shouldMarkView && !hadView);
					if (visibleDiff || prev.updatedAt !== next.updatedAt) {
						setBoundedMap(this.#prefs, key, next, MAX_ENTRIES, (evicted) => {
							this.#viewSet.delete(evicted);
						});
						if (shouldMarkView) {
							setBoundedMap(this.#viewSet, key, true);
						}
						uiChanged = true;
						if (visibleDiff) changed = true;
					}
				}
			}
		}

		if (besideChanged) this.#persistBeside();
		if (uiChanged) this.#persistUi();
		if (foldsChanged) this.#persistFolds();
		return changed;
	}

	reset(): void {
		this.#prefs.clear();
		this.#viewSet.clear();
		this.#scrollTops.clear();
		this.#folds.clear();
		this.#foldUpdatedAt.clear();
		this.#besideCollapsed = false;
		const storage = safeStorage();
		if (storage) {
			try {
				storage.removeItem(UI_STORAGE_KEY);
				storage.removeItem(BESIDE_STORAGE_KEY);
				storage.removeItem(FOLDS_STORAGE_KEY);
			} catch {
				// Ignore storage errors.
			}
		}
	}
}

export const goalUiState = new GoalUiStateStore();
