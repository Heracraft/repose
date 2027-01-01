import {
	isGoalGroupId,
	MAX_GOAL_GROUPS,
	MAX_GROUPS,
	MAX_MEMBERS_PER_GROUP,
	MAX_VISITED_ENTRIES,
	MAX_WORKING_SINCE_ENTRIES,
	sanitizeGroupName,
	type SidebarOrgState,
	type ThreadGroup
} from './sidebarOrg';
import type { AgentKind, EffortLevel, RailGroupMode, RailSortMode } from './types';

export const WORKSPACE_SYNC_META_KEY = 'repose.ws.syncMeta.v1';

const MAX_COLLAPSED_MACHINES = 200;
const MAX_DEFAULT_MODEL_MACHINES = 64;
const MAX_GOAL_UI_ENTRIES = 200;
const MAX_SHORTCUT_OVERRIDES = 128;
const MAX_SHORTCUT_COMBOS = 4;
const MAX_SHORTCUT_COMBO_RUNES = 32;
const SHORTCUT_ACTION_ID_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/;
const VALID_AGENTS = new Set<string>(['claude', 'codex', 'opencode', 'gemini', 'agy', 'pi']);
const VALID_EFFORTS = new Set<string>(['low', 'medium', 'high', 'xhigh', 'max']);
const VALID_KEYMAP_PRESETS = new Set<string>(['claude', 't3code', 'orca', 'repose']);

export type KeymapPresetId = 'claude' | 't3code' | 'orca' | 'repose';
export type FollowUpDefault = 'steer' | 'queue';
export type ComposerSendKey = 'enter' | 'mod-enter';

export interface SyncedShortcutsPrefs {
	preset: KeymapPresetId;
	default_follow_up?: FollowUpDefault;
	send_key?: ComposerSendKey;
	overrides?: Record<string, string[]>;
	updated_at?: number;
}

export interface SyncedGoalUiPrefs {
	view: 'page' | 'log';
	words_open?: boolean;
	done_fold_open?: boolean;
	decision_filter?: 'all' | 'you' | 'agent';
	fold_open?: boolean;
	updated_at: number;
}

export interface SyncedGoalUiState {
	beside_collapsed?: boolean;
	by_goal: Record<string, SyncedGoalUiPrefs>;
}

export interface SyncedThreadGroup {
	id: string;
	name: string;
	pinned: boolean;
	collapsed: boolean;
	thread_keys: string[];
	created_at: string;
	updated_at: string;
}

export interface SyncedDefaultModelEntry {
	agent: AgentKind;
	model: string;
	effort?: EffortLevel;
}

export interface SyncedDefaultModelStore {
	global?: SyncedDefaultModelEntry;
	by_machine: Record<string, SyncedDefaultModelEntry>;
}

export interface SyncedWorkspaceState {
	version: 1;
	rail_group_mode: RailGroupMode;
	sort_mode: RailSortMode;
	groups: SyncedThreadGroup[];
	collapsed_machines: Record<string, boolean>;
	visited_at: Record<string, number>;
	completed_unseen_at: Record<string, number>;
	always_expand_thinking: boolean;
	chat_font_size: number;
	default_model: SyncedDefaultModelStore;
	goal_ui?: SyncedGoalUiState;
	shortcuts?: SyncedShortcutsPrefs;
}

export interface WorkspaceStateEnvelope {
	user_id: string;
	revision: number;
	updated_at: string | null;
	state: SyncedWorkspaceState | null;
}

export interface WorkspaceSyncMeta {
	version: 1;
	userId?: string;
	revision: number;
	etag?: string;
	syncedAt?: string;
	dirty: boolean;
	baseState?: SyncedWorkspaceState;
}

export interface ReconcileRemoteResult {
	state: SyncedWorkspaceState;
	nextMeta: WorkspaceSyncMeta;
	changedLocal: boolean;
	needsPush: boolean;
	baseRevision: number;
}

export function defaultSyncedWorkspaceState(): SyncedWorkspaceState {
	return {
		version: 1,
		rail_group_mode: 'machine',
		sort_mode: 'updated_at',
		groups: [],
		collapsed_machines: {},
		visited_at: {},
		completed_unseen_at: {},
		always_expand_thinking: false,
		chat_font_size: 14,
		default_model: { by_machine: {} }
	};
}

export function defaultWorkspaceSyncMeta(): WorkspaceSyncMeta {
	return {
		version: 1,
		revision: 0,
		dirty: false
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

function clampTimestamps(raw: unknown, maxEntries: number): Record<string, number> {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
	const entries: [string, number][] = [];
	for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
		const key = k.trim();
		if (key && key.length <= 256 && typeof v === 'number' && Number.isFinite(v) && v >= 0) {
			entries.push([key, Math.trunc(v)]);
		}
	}
	if (entries.length > maxEntries) {
		entries.sort((a, b) => (b[1] !== a[1] ? b[1] - a[1] : a[0].localeCompare(b[0])));
		entries.length = maxEntries;
	}
	entries.sort((a, b) => a[0].localeCompare(b[0]));
	return Object.fromEntries(entries);
}

function normalizeCollapsedMachines(raw: unknown): Record<string, boolean> {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
	const slugs: string[] = [];
	for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
		const key = k.trim();
		if (v === true && key && key.length <= 128) {
			slugs.push(key);
		}
	}
	slugs.sort();
	const out: Record<string, boolean> = {};
	for (const slug of slugs.slice(0, MAX_COLLAPSED_MACHINES)) {
		out[slug] = true;
	}
	return out;
}

function normalizeDefaultModelEntry(raw: unknown): SyncedDefaultModelEntry | undefined {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
	const rec = raw as Record<string, unknown>;
	const agent = typeof rec.agent === 'string' ? rec.agent.trim() : '';
	if (!VALID_AGENTS.has(agent)) return undefined;
	const model = typeof rec.model === 'string' ? rec.model.trim() : '';
	if (!model || model.length > 128) return undefined;
	const effort =
		typeof rec.effort === 'string' && VALID_EFFORTS.has(rec.effort.trim())
			? (rec.effort.trim() as EffortLevel)
			: undefined;
	return effort
		? { agent: agent as AgentKind, model, effort }
		: { agent: agent as AgentKind, model };
}

function normalizeDefaultModelStore(raw: unknown): SyncedDefaultModelStore {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
		return { by_machine: {} };
	}
	const rec = raw as Record<string, unknown>;
	const global = normalizeDefaultModelEntry(rec.global);
	const byMachine: Record<string, SyncedDefaultModelEntry> = {};
	const rawByMachine = rec.by_machine ?? rec.byMachine;
	if (rawByMachine && typeof rawByMachine === 'object' && !Array.isArray(rawByMachine)) {
		const slugs = Object.keys(rawByMachine as Record<string, unknown>)
			.map((s) => s.trim())
			.filter((s) => s.length > 0 && s.length <= 128)
			.sort()
			.slice(0, MAX_DEFAULT_MODEL_MACHINES);
		for (const slug of slugs) {
			const entry = normalizeDefaultModelEntry((rawByMachine as Record<string, unknown>)[slug]);
			if (entry) byMachine[slug] = entry;
		}
	}
	return global ? { global, by_machine: byMachine } : { by_machine: byMachine };
}

function normalizeGroups(raw: unknown): SyncedThreadGroup[] {
	if (!Array.isArray(raw)) return [];
	const seenIds = new Set<string>();
	const claimedThreads = new Set<string>();
	const groups: SyncedThreadGroup[] = [];
	const fallbackIso = '1970-01-01T00:00:00.000Z';
	let userCount = 0;
	let goalCount = 0;

	for (const item of raw) {
		if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
		const rec = item as Record<string, unknown>;
		const id = typeof rec.id === 'string' ? rec.id.trim() : '';
		const name = typeof rec.name === 'string' ? sanitizeGroupName(rec.name) : '';
		if (!id || id.length > 64 || !name || seenIds.has(id)) continue;
		if (isGoalGroupId(id)) {
			if (goalCount >= MAX_GOAL_GROUPS) continue;
			goalCount += 1;
		} else {
			if (userCount >= MAX_GROUPS) continue;
			userCount += 1;
		}
		seenIds.add(id);

		const rawKeys = Array.isArray(rec.thread_keys)
			? rec.thread_keys
			: Array.isArray(rec.threadKeys)
				? rec.threadKeys
				: [];
		const thread_keys: string[] = [];
		for (const k of rawKeys) {
			if (thread_keys.length >= MAX_MEMBERS_PER_GROUP) break;
			if (typeof k !== 'string') continue;
			const key = k.trim();
			if (!key || key.length > 256 || !key.includes(':') || claimedThreads.has(key)) continue;
			claimedThreads.add(key);
			thread_keys.push(key);
		}
		const rawCreated =
			typeof rec.created_at === 'string' && rec.created_at.trim()
				? rec.created_at.trim()
				: typeof rec.createdAt === 'string' && rec.createdAt.trim()
					? rec.createdAt.trim()
					: fallbackIso;
		const rawUpdated =
			typeof rec.updated_at === 'string' && rec.updated_at.trim()
				? rec.updated_at.trim()
				: typeof rec.updatedAt === 'string' && rec.updatedAt.trim()
					? rec.updatedAt.trim()
					: rawCreated;

		groups.push({
			id,
			name,
			pinned: Boolean(rec.pinned),
			collapsed: Boolean(rec.collapsed),
			thread_keys,
			created_at: rawCreated,
			updated_at: rawUpdated
		});
	}
	return groups;
}

function normalizeGoalUiPrefs(raw: unknown): SyncedGoalUiPrefs | undefined {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
	const rec = raw as Record<string, unknown>;
	const view: 'page' | 'log' = rec.view === 'log' ? 'log' : 'page';
	const updated_at =
		typeof rec.updated_at === 'number' && Number.isFinite(rec.updated_at) && rec.updated_at >= 0
			? Math.trunc(rec.updated_at)
			: 0;
	const out: SyncedGoalUiPrefs = { view, updated_at };
	if (rec.words_open === true) out.words_open = true;
	if (rec.done_fold_open === true) out.done_fold_open = true;
	if (rec.decision_filter === 'you' || rec.decision_filter === 'agent') {
		out.decision_filter = rec.decision_filter;
	}
	if (rec.fold_open === true) out.fold_open = true;
	return out;
}

function normalizeGoalUiState(raw: unknown): SyncedGoalUiState | undefined {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
	const rec = raw as Record<string, unknown>;
	const beside_collapsed = rec.beside_collapsed === true;
	const rawByGoal = rec.by_goal;
	const entries: [string, SyncedGoalUiPrefs][] = [];
	if (rawByGoal && typeof rawByGoal === 'object' && !Array.isArray(rawByGoal)) {
		for (const [k, v] of Object.entries(rawByGoal as Record<string, unknown>)) {
			const key = k.trim();
			if (!key || key.length > 256) continue;
			const norm = normalizeGoalUiPrefs(v);
			if (norm) entries.push([key, norm]);
		}
	}
	if (entries.length > MAX_GOAL_UI_ENTRIES) {
		entries.sort((a, b) =>
			b[1].updated_at !== a[1].updated_at
				? b[1].updated_at - a[1].updated_at
				: a[0].localeCompare(b[0])
		);
		entries.length = MAX_GOAL_UI_ENTRIES;
	}
	entries.sort((a, b) => a[0].localeCompare(b[0]));
	if (!beside_collapsed && entries.length === 0) return undefined;
	const by_goal = Object.fromEntries(entries);
	return beside_collapsed ? { beside_collapsed: true, by_goal } : { by_goal };
}

function goalUiPrefsEqual(
	a: SyncedGoalUiPrefs | undefined,
	b: SyncedGoalUiPrefs | undefined
): boolean {
	if (!a && !b) return true;
	if (!a || !b) return false;
	return (
		a.view === b.view &&
		Boolean(a.words_open) === Boolean(b.words_open) &&
		Boolean(a.done_fold_open) === Boolean(b.done_fold_open) &&
		(a.decision_filter ?? 'all') === (b.decision_filter ?? 'all') &&
		Boolean(a.fold_open) === Boolean(b.fold_open) &&
		a.updated_at === b.updated_at
	);
}

function mergeGoalUiFirstSync(
	local: SyncedGoalUiState | undefined,
	server: SyncedGoalUiState | undefined
): SyncedGoalUiState | undefined {
	const beside_collapsed = Boolean(server?.beside_collapsed || local?.beside_collapsed);
	const localMap = local?.by_goal ?? {};
	const serverMap = server?.by_goal ?? {};
	const keys = new Set([...Object.keys(localMap), ...Object.keys(serverMap)]);
	const by_goal: Record<string, SyncedGoalUiPrefs> = {};
	for (const k of keys) {
		const l = localMap[k];
		const s = serverMap[k];
		if (l && s) {
			by_goal[k] = l.updated_at > s.updated_at ? { ...l } : { ...s };
		} else if (l) {
			by_goal[k] = { ...l };
		} else if (s) {
			by_goal[k] = { ...s };
		}
	}
	return normalizeGoalUiState({
		...(beside_collapsed ? { beside_collapsed: true } : {}),
		by_goal
	});
}

function mergeGoalUiThreeWay(
	base: SyncedGoalUiState | undefined,
	local: SyncedGoalUiState | undefined,
	server: SyncedGoalUiState | undefined,
	pickScalar: <T>(b: T, l: T, s: T) => T
): SyncedGoalUiState | undefined {
	const beside_collapsed = pickScalar(
		Boolean(base?.beside_collapsed),
		Boolean(local?.beside_collapsed),
		Boolean(server?.beside_collapsed)
	);
	const baseMap = base?.by_goal ?? {};
	const localMap = local?.by_goal ?? {};
	const serverMap = server?.by_goal ?? {};
	const keys = new Set([
		...Object.keys(baseMap),
		...Object.keys(localMap),
		...Object.keys(serverMap)
	]);
	const by_goal: Record<string, SyncedGoalUiPrefs> = {};
	for (const k of keys) {
		const b = baseMap[k];
		const l = localMap[k];
		const s = serverMap[k];
		if (l && s) {
			if (l.updated_at !== s.updated_at) {
				by_goal[k] = l.updated_at > s.updated_at ? { ...l } : { ...s };
			} else if (b && goalUiPrefsEqual(b, s) && !goalUiPrefsEqual(b, l)) {
				by_goal[k] = { ...l };
			} else {
				by_goal[k] = { ...s };
			}
		} else if (l) {
			if (!b || l.updated_at > b.updated_at || !goalUiPrefsEqual(b, l)) {
				by_goal[k] = { ...l };
			}
		} else if (s) {
			if (!b || s.updated_at > b.updated_at || !goalUiPrefsEqual(b, s)) {
				by_goal[k] = { ...s };
			}
		}
	}
	return normalizeGoalUiState({
		...(beside_collapsed ? { beside_collapsed: true } : {}),
		by_goal
	});
}

export function normalizeShortcutsPrefs(raw: unknown): SyncedShortcutsPrefs | undefined {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
	const rec = raw as Record<string, unknown>;
	const rawPreset = typeof rec.preset === 'string' ? rec.preset.trim() : '';
	const preset: KeymapPresetId = VALID_KEYMAP_PRESETS.has(rawPreset)
		? (rawPreset as KeymapPresetId)
		: 'repose';
	const default_follow_up: FollowUpDefault | undefined =
		typeof rec.default_follow_up === 'string' && rec.default_follow_up.trim() === 'queue'
			? 'queue'
			: undefined;
	const send_key: ComposerSendKey | undefined =
		typeof rec.send_key === 'string' && rec.send_key.trim() === 'mod-enter'
			? 'mod-enter'
			: undefined;
	const updated_at =
		typeof rec.updated_at === 'number' && Number.isFinite(rec.updated_at) && rec.updated_at > 0
			? Math.trunc(rec.updated_at)
			: undefined;

	let overrides: Record<string, string[]> | undefined;
	if (rec.overrides && typeof rec.overrides === 'object' && !Array.isArray(rec.overrides)) {
		const keys = Object.keys(rec.overrides as Record<string, unknown>)
			.map((k) => k.trim())
			.filter((k) => SHORTCUT_ACTION_ID_RE.test(k))
			.sort()
			.slice(0, MAX_SHORTCUT_OVERRIDES);
		const out: Record<string, string[]> = {};
		for (const k of keys) {
			const val = (rec.overrides as Record<string, unknown>)[k];
			if (!Array.isArray(val)) continue;
			const seen = new Set<string>();
			const combos: string[] = [];
			for (const item of val) {
				if (combos.length >= MAX_SHORTCUT_COMBOS) break;
				if (typeof item !== 'string') continue;
				const trimmed = item.trim();
				if (!trimmed || Array.from(trimmed).length > MAX_SHORTCUT_COMBO_RUNES) continue;
				if (seen.has(trimmed)) continue;
				seen.add(trimmed);
				combos.push(trimmed);
			}
			out[k] = combos;
		}
		if (Object.keys(out).length > 0) {
			overrides = out;
		}
	}

	if (
		preset === 'repose' &&
		!default_follow_up &&
		!send_key &&
		!overrides &&
		!updated_at
	) {
		return undefined;
	}
	return {
		preset,
		...(default_follow_up ? { default_follow_up } : {}),
		...(send_key ? { send_key } : {}),
		...(overrides ? { overrides } : {}),
		...(updated_at ? { updated_at } : {})
	};
}

function shortcutsPrefsEqual(
	a: SyncedShortcutsPrefs | undefined,
	b: SyncedShortcutsPrefs | undefined
): boolean {
	return JSON.stringify(normalizeShortcutsPrefs(a) ?? null) === JSON.stringify(normalizeShortcutsPrefs(b) ?? null);
}

function mergeShortcutsFirstSync(
	local: SyncedShortcutsPrefs | undefined,
	server: SyncedShortcutsPrefs | undefined
): SyncedShortcutsPrefs | undefined {
	if (!local && !server) return undefined;
	if (!local) return normalizeShortcutsPrefs(server);
	if (!server) return normalizeShortcutsPrefs(local);
	const lTs = local.updated_at ?? 0;
	const sTs = server.updated_at ?? 0;
	return normalizeShortcutsPrefs(lTs > sTs ? local : server);
}

function mergeShortcutsThreeWay(
	base: SyncedShortcutsPrefs | undefined,
	local: SyncedShortcutsPrefs | undefined,
	server: SyncedShortcutsPrefs | undefined
): SyncedShortcutsPrefs | undefined {
	const localChanged = !shortcutsPrefsEqual(base, local);
	const serverChanged = !shortcutsPrefsEqual(base, server);
	if (localChanged && !serverChanged) return normalizeShortcutsPrefs(local);
	if (!localChanged) return normalizeShortcutsPrefs(server);
	const lTs = local?.updated_at ?? 0;
	const sTs = server?.updated_at ?? 0;
	return normalizeShortcutsPrefs(lTs >= sTs ? local : server);
}

export function normalizeSyncedWorkspaceState(raw: unknown): SyncedWorkspaceState {
	if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
		return defaultSyncedWorkspaceState();
	}
	const rec = raw as Record<string, unknown>;
	const rail_group_mode: RailGroupMode =
		rec.rail_group_mode === 'groups' || rec.rail_group_mode === 'recent'
			? rec.rail_group_mode
			: 'machine';
	const sort_mode: RailSortMode = rec.sort_mode === 'created_at' ? 'created_at' : 'updated_at';
	const rawFont = typeof rec.chat_font_size === 'number' ? Math.trunc(rec.chat_font_size) : 14;
	const chat_font_size = Number.isFinite(rawFont) ? Math.min(22, Math.max(12, rawFont)) : 14;

	const visited_at = clampTimestamps(rec.visited_at, MAX_VISITED_ENTRIES);
	const completed_unseen_at = clampTimestamps(rec.completed_unseen_at, MAX_WORKING_SINCE_ENTRIES);
	for (const [k, unseenTs] of Object.entries(completed_unseen_at)) {
		if ((visited_at[k] ?? -1) >= unseenTs) {
			delete completed_unseen_at[k];
		}
	}
	const goal_ui = normalizeGoalUiState(rec.goal_ui);
	const shortcuts = normalizeShortcutsPrefs(rec.shortcuts);

	return {
		version: 1,
		rail_group_mode,
		sort_mode,
		groups: normalizeGroups(rec.groups),
		collapsed_machines: normalizeCollapsedMachines(rec.collapsed_machines),
		visited_at,
		completed_unseen_at,
		always_expand_thinking: Boolean(rec.always_expand_thinking),
		chat_font_size,
		default_model: normalizeDefaultModelStore(rec.default_model),
		...(goal_ui ? { goal_ui } : {}),
		...(shortcuts ? { shortcuts } : {})
	};
}

export function syncedGroupsToThreadGroups(groups: readonly SyncedThreadGroup[]): ThreadGroup[] {
	return groups.map((g) => ({
		id: g.id,
		name: g.name,
		pinned: g.pinned,
		collapsed: g.collapsed,
		threadKeys: [...g.thread_keys],
		createdAt: g.created_at,
		updatedAt: g.updated_at
	}));
}

export function threadGroupsToSyncedGroups(groups: readonly ThreadGroup[]): SyncedThreadGroup[] {
	return groups.map((g) => ({
		id: g.id,
		name: g.name,
		pinned: g.pinned,
		collapsed: g.collapsed,
		thread_keys: [...g.threadKeys],
		created_at: g.createdAt,
		updated_at: g.updatedAt
	}));
}

export function buildSyncedWorkspaceState(input: {
	org: SidebarOrgState;
	railGroupMode: RailGroupMode;
	collapsedMachines: Record<string, boolean>;
	alwaysExpandThinking: boolean;
	chatFontSize: number;
	defaultModel: {
		global?: SyncedDefaultModelEntry;
		byMachine: Record<string, SyncedDefaultModelEntry>;
	};
	goalUi?: SyncedGoalUiState;
	shortcuts?: SyncedShortcutsPrefs;
}): SyncedWorkspaceState {
	return normalizeSyncedWorkspaceState({
		version: 1,
		rail_group_mode: input.railGroupMode,
		sort_mode: input.org.sortMode,
		groups: threadGroupsToSyncedGroups(input.org.groups),
		collapsed_machines: input.collapsedMachines,
		visited_at: input.org.visitedAt,
		completed_unseen_at: input.org.completedUnseenAt,
		always_expand_thinking: input.alwaysExpandThinking,
		chat_font_size: input.chatFontSize,
		default_model: {
			...(input.defaultModel.global ? { global: input.defaultModel.global } : {}),
			by_machine: input.defaultModel.byMachine
		},
		...(input.goalUi ? { goal_ui: input.goalUi } : {}),
		...(input.shortcuts ? { shortcuts: input.shortcuts } : {})
	});
}

export function applySyncedStateToSidebarOrg(
	synced: SyncedWorkspaceState,
	localWorkingSince: Record<string, number>
): SidebarOrgState {
	return {
		version: 1,
		sortMode: synced.sort_mode,
		groups: syncedGroupsToThreadGroups(synced.groups),
		visitedAt: { ...synced.visited_at },
		workingSince: { ...localWorkingSince },
		completedUnseenAt: { ...synced.completed_unseen_at }
	};
}

export function syncedStatesEqual(a: SyncedWorkspaceState, b: SyncedWorkspaceState): boolean {
	return JSON.stringify(normalizeSyncedWorkspaceState(a)) === JSON.stringify(normalizeSyncedWorkspaceState(b));
}

export function hasNonDefaultWorkspaceState(state: SyncedWorkspaceState): boolean {
	const norm = normalizeSyncedWorkspaceState(state);
	if (norm.groups.length > 0) return true;
	if (norm.rail_group_mode !== 'machine') return true;
	if (norm.sort_mode !== 'updated_at') return true;
	if (norm.always_expand_thinking) return true;
	if (norm.chat_font_size !== 14) return true;
	if (norm.default_model.global) return true;
	if (Object.keys(norm.default_model.by_machine).length > 0) return true;
	if (Object.keys(norm.collapsed_machines).length > 0) return true;
	if (Object.keys(norm.visited_at).length > 0) return true;
	if (Object.keys(norm.completed_unseen_at).length > 0) return true;
	if (norm.goal_ui?.beside_collapsed) return true;
	if (norm.goal_ui && Object.keys(norm.goal_ui.by_goal).length > 0) return true;
	if (norm.shortcuts) return true;
	return false;
}

export function loadWorkspaceSyncMeta(storage?: Storage | null): WorkspaceSyncMeta {
	const store = getStorage(storage);
	if (!store) return defaultWorkspaceSyncMeta();
	try {
		const raw = store.getItem(WORKSPACE_SYNC_META_KEY);
		if (!raw) return defaultWorkspaceSyncMeta();
		const parsed = JSON.parse(raw) as Record<string, unknown>;
		if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
			return defaultWorkspaceSyncMeta();
		}
		const revision =
			typeof parsed.revision === 'number' && Number.isFinite(parsed.revision) && parsed.revision >= 0
				? Math.trunc(parsed.revision)
				: 0;
		const meta: WorkspaceSyncMeta = {
			version: 1,
			revision,
			dirty: Boolean(parsed.dirty)
		};
		if (typeof parsed.userId === 'string' && parsed.userId.trim()) {
			meta.userId = parsed.userId.trim();
		}
		if (typeof parsed.etag === 'string' && parsed.etag.trim()) {
			meta.etag = parsed.etag.trim();
		}
		if (typeof parsed.syncedAt === 'string' && parsed.syncedAt.trim()) {
			meta.syncedAt = parsed.syncedAt.trim();
		}
		if (parsed.baseState && typeof parsed.baseState === 'object') {
			meta.baseState = normalizeSyncedWorkspaceState(parsed.baseState);
		}
		return meta;
	} catch {
		return defaultWorkspaceSyncMeta();
	}
}

export function saveWorkspaceSyncMeta(meta: WorkspaceSyncMeta, storage?: Storage | null): void {
	const store = getStorage(storage);
	if (!store) return;
	const bounded: WorkspaceSyncMeta = {
		version: 1,
		...(meta.userId ? { userId: meta.userId } : {}),
		revision: Math.max(0, Math.trunc(meta.revision)),
		...(meta.etag ? { etag: meta.etag } : {}),
		...(meta.syncedAt ? { syncedAt: meta.syncedAt } : {}),
		dirty: Boolean(meta.dirty),
		...(meta.baseState ? { baseState: normalizeSyncedWorkspaceState(meta.baseState) } : {})
	};
	try {
		store.setItem(WORKSPACE_SYNC_META_KEY, JSON.stringify(bounded));
	} catch {
		// Ignore quota or privacy mode errors.
	}
}

function isoTimeMs(iso: string): number {
	const ts = Date.parse(iso);
	return Number.isFinite(ts) ? ts : 0;
}

function defaultModelEntryEqual(
	a: SyncedDefaultModelEntry | undefined,
	b: SyncedDefaultModelEntry | undefined
): boolean {
	if (!a && !b) return true;
	if (!a || !b) return false;
	return a.agent === b.agent && a.model === b.model && (a.effort ?? '') === (b.effort ?? '');
}

function groupsEqual(a: SyncedThreadGroup, b: SyncedThreadGroup): boolean {
	if (
		a.id !== b.id ||
		a.name !== b.name ||
		a.pinned !== b.pinned ||
		a.collapsed !== b.collapsed ||
		a.thread_keys.length !== b.thread_keys.length
	) {
		return false;
	}
	for (let i = 0; i < a.thread_keys.length; i += 1) {
		if (a.thread_keys[i] !== b.thread_keys[i]) return false;
	}
	return true;
}

function mergeTimestampMax(
	a: Record<string, number>,
	b: Record<string, number>,
	maxEntries: number
): Record<string, number> {
	const out: Record<string, number> = { ...a };
	for (const [k, v] of Object.entries(b)) {
		const prev = out[k];
		if (prev === undefined || v > prev) {
			out[k] = v;
		}
	}
	return clampTimestamps(out, maxEntries);
}

function mergeCompletedUnseen(
	a: Record<string, number>,
	b: Record<string, number>,
	mergedVisited: Record<string, number>
): Record<string, number> {
	const merged = mergeTimestampMax(a, b, MAX_WORKING_SINCE_ENTRIES);
	for (const [k, unseenTs] of Object.entries(merged)) {
		if ((mergedVisited[k] ?? -1) >= unseenTs) {
			delete merged[k];
		}
	}
	return merged;
}

/**
 * Deduplicates thread keys across groups so each thread belongs to at most one
 * group. When two groups claim the same thread key, `preferredOwnerByThread`
 * wins first; otherwise the group with the newer `updated_at` wins.
 */
function enforceExclusiveGroupMembership(
	groups: SyncedThreadGroup[],
	preferredOwnerByThread?: Map<string, string>
): SyncedThreadGroup[] {
	const winnerByThread = new Map<string, { groupId: string; updatedMs: number; idx: number }>();

	for (let idx = 0; idx < groups.length; idx += 1) {
		const g = groups[idx];
		const updatedMs = isoTimeMs(g.updated_at);
		for (const tk of g.thread_keys) {
			const preferred = preferredOwnerByThread?.get(tk);
			if (preferred && preferred === g.id) {
				winnerByThread.set(tk, { groupId: g.id, updatedMs: Number.MAX_SAFE_INTEGER, idx });
				continue;
			}
			const existing = winnerByThread.get(tk);
			if (!existing) {
				winnerByThread.set(tk, { groupId: g.id, updatedMs, idx });
			} else if (
				existing.updatedMs !== Number.MAX_SAFE_INTEGER &&
				updatedMs > existing.updatedMs
			) {
				winnerByThread.set(tk, { groupId: g.id, updatedMs, idx });
			}
		}
	}

	return groups.map((g) => {
		const seen = new Set<string>();
		const nextKeys: string[] = [];
		for (const tk of g.thread_keys) {
			if (seen.has(tk)) continue;
			if (winnerByThread.get(tk)?.groupId !== g.id) continue;
			seen.add(tk);
			nextKeys.push(tk);
		}
		return nextKeys.length === g.thread_keys.length ? g : { ...g, thread_keys: nextKeys };
	});
}

/**
 * Merges an unmigrated browser (`meta.revision === 0`) with an already-seeded
 * server state (`remote.revision > 0`). Protects a canonical browser's existing
 * local groups if another device (such as a phone) happened to sync first.
 */
export function mergeFirstSyncState(
	rawLocal: SyncedWorkspaceState,
	rawServer: SyncedWorkspaceState
): SyncedWorkspaceState {
	const local = normalizeSyncedWorkspaceState(rawLocal);
	const server = normalizeSyncedWorkspaceState(rawServer);
	if (!hasNonDefaultWorkspaceState(local)) {
		return server;
	}

	// Union groups by id: keep server order, append local-only groups (or prefer
	// local's groups when server has none yet).
	const serverById = new Map(server.groups.map((g) => [g.id, g]));
	const mergedGroups: SyncedThreadGroup[] = [];
	const included = new Set<string>();

	for (const sg of server.groups) {
		const lg = local.groups.find((g) => g.id === sg.id);
		included.add(sg.id);
		if (!lg) {
			mergedGroups.push({ ...sg, thread_keys: [...sg.thread_keys] });
			continue;
		}
		const localNewer = isoTimeMs(lg.updated_at) > isoTimeMs(sg.updated_at);
		const unionKeys = Array.from(new Set([...sg.thread_keys, ...lg.thread_keys])).slice(
			0,
			MAX_MEMBERS_PER_GROUP
		);
		mergedGroups.push({
			id: sg.id,
			name: localNewer ? lg.name : sg.name,
			pinned: localNewer ? lg.pinned : sg.pinned,
			collapsed: localNewer ? lg.collapsed : sg.collapsed,
			thread_keys: unionKeys,
			created_at: isoTimeMs(lg.created_at) < isoTimeMs(sg.created_at) ? lg.created_at : sg.created_at,
			updated_at: localNewer ? lg.updated_at : sg.updated_at
		});
	}
	let mergedUserCount = mergedGroups.filter((g) => !isGoalGroupId(g.id)).length;
	let mergedGoalCount = mergedGroups.length - mergedUserCount;
	for (const lg of local.groups) {
		if (included.has(lg.id)) continue;
		const isGoal = isGoalGroupId(lg.id);
		if (isGoal ? mergedGoalCount >= MAX_GOAL_GROUPS : mergedUserCount >= MAX_GROUPS) continue;
		if (!serverById.has(lg.id)) {
			mergedGroups.push({ ...lg, thread_keys: [...lg.thread_keys] });
			if (isGoal) mergedGoalCount += 1;
			else mergedUserCount += 1;
		}
	}

	const visited_at = mergeTimestampMax(local.visited_at, server.visited_at, MAX_VISITED_ENTRIES);
	const completed_unseen_at = mergeCompletedUnseen(
		local.completed_unseen_at,
		server.completed_unseen_at,
		visited_at
	);

	const collapsed_machines: Record<string, boolean> = {
		...local.collapsed_machines,
		...server.collapsed_machines
	};

	const by_machine: Record<string, SyncedDefaultModelEntry> = {
		...local.default_model.by_machine,
		...server.default_model.by_machine
	};
	const globalModel = server.default_model.global ?? local.default_model.global;
	const goal_ui = mergeGoalUiFirstSync(local.goal_ui, server.goal_ui);
	const shortcuts = mergeShortcutsFirstSync(local.shortcuts, server.shortcuts);

	return normalizeSyncedWorkspaceState({
		version: 1,
		rail_group_mode:
			server.rail_group_mode !== 'machine' ? server.rail_group_mode : local.rail_group_mode,
		sort_mode: server.sort_mode !== 'updated_at' ? server.sort_mode : local.sort_mode,
		groups: enforceExclusiveGroupMembership(mergedGroups),
		collapsed_machines,
		visited_at,
		completed_unseen_at,
		always_expand_thinking: server.always_expand_thinking || local.always_expand_thinking,
		chat_font_size: server.chat_font_size !== 14 ? server.chat_font_size : local.chat_font_size,
		default_model: {
			...(globalModel ? { global: globalModel } : {}),
			by_machine
		},
		...(goal_ui ? { goal_ui } : {}),
		...(shortcuts ? { shortcuts } : {})
	});
}

function stringArraysEqual(a: readonly string[], b: readonly string[]): boolean {
	if (a.length !== b.length) return false;
	for (let i = 0; i < a.length; i += 1) {
		if (a[i] !== b[i]) return false;
	}
	return true;
}

function mergeGroupThreeWay(
	base: SyncedThreadGroup,
	local: SyncedThreadGroup,
	server: SyncedThreadGroup
): SyncedThreadGroup {
	const localNewer = isoTimeMs(local.updated_at) >= isoTimeMs(server.updated_at);
	const name =
		local.name !== base.name
			? server.name !== base.name
				? localNewer
					? local.name
					: server.name
				: local.name
			: server.name;
	const pinned =
		local.pinned !== base.pinned
			? server.pinned !== base.pinned
				? localNewer
					? local.pinned
					: server.pinned
				: local.pinned
			: server.pinned;
	const collapsed =
		local.collapsed !== base.collapsed
			? server.collapsed !== base.collapsed
				? localNewer
					? local.collapsed
					: server.collapsed
				: local.collapsed
			: server.collapsed;

	// 3-way set merge on thread_keys: keep additions from either side and honor
	// removals from either side.
	const baseSet = new Set(base.thread_keys);
	const localSet = new Set(local.thread_keys);
	const serverSet = new Set(server.thread_keys);

	const mergedKeys: string[] = [];
	const seen = new Set<string>();
	const pushKey = (k: string) => {
		if (!seen.has(k) && mergedKeys.length < MAX_MEMBERS_PER_GROUP) {
			seen.add(k);
			mergedKeys.push(k);
		}
	};

	// Keep server keys unless explicitly removed by local.
	for (const k of server.thread_keys) {
		const removedLocally = baseSet.has(k) && !localSet.has(k);
		if (!removedLocally) pushKey(k);
	}
	// Add keys newly added by local.
	for (const k of local.thread_keys) {
		const addedLocally = !baseSet.has(k);
		const keptByBoth = baseSet.has(k) && serverSet.has(k);
		if (addedLocally || keptByBoth) pushKey(k);
	}

	const updated_at =
		isoTimeMs(local.updated_at) >= isoTimeMs(server.updated_at)
			? local.updated_at
			: server.updated_at;

	return {
		id: base.id,
		name,
		pinned,
		collapsed,
		thread_keys: mergedKeys,
		created_at: base.created_at,
		updated_at
	};
}

/**
 * Three-way merge between `base` (last synced server snapshot), `local`
 * (current unpushed edits), and `server` (newer remote revision). Prevents
 * zombie group resurrection when one device deletes a group while another
 * edits a different group or preference.
 */
export function threeWayMergeWorkspaceState(
	rawBase: SyncedWorkspaceState,
	rawLocal: SyncedWorkspaceState,
	rawServer: SyncedWorkspaceState
): SyncedWorkspaceState {
	const base = normalizeSyncedWorkspaceState(rawBase);
	const local = normalizeSyncedWorkspaceState(rawLocal);
	const server = normalizeSyncedWorkspaceState(rawServer);

	const pickScalar = <T>(b: T, l: T, s: T): T => (l !== b ? l : s);

	// 3-way merge groups by id.
	const baseGroups = new Map(base.groups.map((g) => [g.id, g]));
	const localGroups = new Map(local.groups.map((g) => [g.id, g]));
	const serverGroups = new Map(server.groups.map((g) => [g.id, g]));

	// Track explicit thread moves on either side so exclusive-membership resolution
	// honors the device that actively moved a thread.
	const baseOwner = new Map<string, string>();
	for (const g of base.groups) {
		for (const tk of g.thread_keys) baseOwner.set(tk, g.id);
	}
	const localOwner = new Map<string, string>();
	for (const g of local.groups) {
		for (const tk of g.thread_keys) localOwner.set(tk, g.id);
	}
	const serverOwner = new Map<string, string>();
	for (const g of server.groups) {
		for (const tk of g.thread_keys) serverOwner.set(tk, g.id);
	}
	const preferredOwner = new Map<string, string>();
	const allThreads = new Set([...baseOwner.keys(), ...localOwner.keys(), ...serverOwner.keys()]);
	for (const tk of allThreads) {
		const bOwn = baseOwner.get(tk);
		const lOwn = localOwner.get(tk);
		const sOwn = serverOwner.get(tk);
		if (lOwn && lOwn !== bOwn && sOwn === bOwn) {
			preferredOwner.set(tk, lOwn);
		} else if (sOwn && sOwn !== bOwn && lOwn === bOwn) {
			preferredOwner.set(tk, sOwn);
		}
	}

	const mergedGroups: SyncedThreadGroup[] = [];
	const handled = new Set<string>();

	const baseCommonOrder = base.groups
		.filter((g) => localGroups.has(g.id) && serverGroups.has(g.id))
		.map((g) => g.id);
	const localCommonOrder = local.groups
		.filter((g) => baseGroups.has(g.id) && serverGroups.has(g.id))
		.map((g) => g.id);
	const serverCommonOrder = server.groups
		.filter((g) => baseGroups.has(g.id) && localGroups.has(g.id))
		.map((g) => g.id);

	const localReordered = !stringArraysEqual(baseCommonOrder, localCommonOrder);
	const serverReordered = !stringArraysEqual(baseCommonOrder, serverCommonOrder);
	const preferLocalOrder = localReordered && !serverReordered;

	const resolveGroup = (id: string): SyncedThreadGroup | null => {
		const bg = baseGroups.get(id);
		const lg = localGroups.get(id);
		const sg = serverGroups.get(id);

		if (!bg) {
			if (lg && sg) return mergeGroupThreeWay(sg, lg, sg);
			if (sg) return { ...sg, thread_keys: [...sg.thread_keys] };
			if (lg) return { ...lg, thread_keys: [...lg.thread_keys] };
			return null;
		}
		if (!lg && !sg) return null;
		if (!lg) {
			// Deleted locally. Keep deleted unless server actively modified it.
			return sg && !groupsEqual(bg, sg) ? { ...sg, thread_keys: [...sg.thread_keys] } : null;
		}
		if (!sg) {
			// Deleted on server. Keep deleted unless local actively modified it.
			return !groupsEqual(bg, lg) ? { ...lg, thread_keys: [...lg.thread_keys] } : null;
		}
		const localChanged = !groupsEqual(bg, lg);
		const serverChanged = !groupsEqual(bg, sg);
		if (localChanged && !serverChanged) {
			return { ...lg, thread_keys: [...lg.thread_keys] };
		}
		if (!localChanged) {
			return { ...sg, thread_keys: [...sg.thread_keys] };
		}
		return mergeGroupThreeWay(bg, lg, sg);
	};

	const primaryList = preferLocalOrder ? local.groups : server.groups;
	const secondaryList = preferLocalOrder ? server.groups : local.groups;

	// 1. Walk existing groups in the winning side's order.
	for (const g of primaryList) {
		if (handled.has(g.id)) continue;
		handled.add(g.id);
		const resolved = resolveGroup(g.id);
		if (resolved) mergedGroups.push(resolved);
	}

	// 2. Append remaining groups from the other side (newly created groups in
	// creation order, or modified groups whose deletion on the winning side was
	// superseded by an active edit).
	for (const g of secondaryList) {
		if (handled.has(g.id)) continue;
		handled.add(g.id);
		const resolved = resolveGroup(g.id);
		if (resolved) mergedGroups.push(resolved);
	}

	// 3-way merge collapsed_machines.
	const allSlugs = new Set([
		...Object.keys(base.collapsed_machines),
		...Object.keys(local.collapsed_machines),
		...Object.keys(server.collapsed_machines)
	]);
	const collapsed_machines: Record<string, boolean> = {};
	for (const slug of allSlugs) {
		const b = Boolean(base.collapsed_machines[slug]);
		const l = Boolean(local.collapsed_machines[slug]);
		const s = Boolean(server.collapsed_machines[slug]);
		if (pickScalar(b, l, s)) {
			collapsed_machines[slug] = true;
		}
	}

	// 3-way merge default_model.
	const globalModel = !defaultModelEntryEqual(base.default_model.global, local.default_model.global)
		? local.default_model.global
		: server.default_model.global;
	const modelSlugs = new Set([
		...Object.keys(base.default_model.by_machine),
		...Object.keys(local.default_model.by_machine),
		...Object.keys(server.default_model.by_machine)
	]);
	const by_machine: Record<string, SyncedDefaultModelEntry> = {};
	for (const slug of modelSlugs) {
		const b = base.default_model.by_machine[slug];
		const l = local.default_model.by_machine[slug];
		const s = server.default_model.by_machine[slug];
		const chosen = !defaultModelEntryEqual(b, l) ? l : s;
		if (chosen) by_machine[slug] = chosen;
	}

	const visited_at = mergeTimestampMax(local.visited_at, server.visited_at, MAX_VISITED_ENTRIES);
	const completed_unseen_at = mergeCompletedUnseen(
		local.completed_unseen_at,
		server.completed_unseen_at,
		visited_at
	);
	const goal_ui = mergeGoalUiThreeWay(base.goal_ui, local.goal_ui, server.goal_ui, pickScalar);
	const shortcuts = mergeShortcutsThreeWay(base.shortcuts, local.shortcuts, server.shortcuts);

	return normalizeSyncedWorkspaceState({
		version: 1,
		rail_group_mode: pickScalar(base.rail_group_mode, local.rail_group_mode, server.rail_group_mode),
		sort_mode: pickScalar(base.sort_mode, local.sort_mode, server.sort_mode),
		groups: enforceExclusiveGroupMembership(mergedGroups, preferredOwner),
		collapsed_machines,
		visited_at,
		completed_unseen_at,
		always_expand_thinking: pickScalar(
			base.always_expand_thinking,
			local.always_expand_thinking,
			server.always_expand_thinking
		),
		chat_font_size: pickScalar(base.chat_font_size, local.chat_font_size, server.chat_font_size),
		default_model: {
			...(globalModel ? { global: globalModel } : {}),
			by_machine
		},
		...(goal_ui ? { goal_ui } : {}),
		...(shortcuts ? { shortcuts } : {})
	});
}

/**
 * Reconciles an in-memory `WorkspaceSyncMeta` against a freshly loaded
 * `localStorage` copy (e.g. written by a sibling browser window/tab). Never
 * downgrades `revision` for the same account, and preserves `dirty: true` when
 * either copy recorded pending edits at the same revision.
 */
export function mergeWorkspaceSyncMeta(
	current: WorkspaceSyncMeta,
	stored: WorkspaceSyncMeta
): WorkspaceSyncMeta {
	// Account switched in a sibling tab: adopt the stored account metadata.
	if (current.userId && stored.userId && current.userId !== stored.userId) {
		return stored;
	}
	if (stored.revision > current.revision) {
		return {
			...stored,
			userId: stored.userId ?? current.userId,
			baseState: stored.baseState ?? current.baseState
		};
	}
	if (current.revision > stored.revision) {
		return {
			...current,
			userId: current.userId ?? stored.userId,
			baseState: current.baseState ?? stored.baseState
		};
	}
	return {
		version: 1,
		userId: stored.userId ?? current.userId,
		revision: current.revision,
		etag: stored.etag ?? current.etag,
		syncedAt: stored.syncedAt ?? current.syncedAt,
		dirty: Boolean(current.dirty || stored.dirty),
		baseState: stored.baseState ?? current.baseState
	};
}

/**
 * Reconciles current local state + sync metadata with a remote GET response
 * from `/v1/me/workspace-state`.
 */
export function reconcileRemoteWorkspaceState(
	rawLocal: SyncedWorkspaceState,
	meta: WorkspaceSyncMeta,
	remote: WorkspaceStateEnvelope,
	etag?: string
): ReconcileRemoteResult {
	const local = normalizeSyncedWorkspaceState(rawLocal);
	const remoteRev = Math.max(0, Math.trunc(remote.revision));
	const remoteState = remote.state ? normalizeSyncedWorkspaceState(remote.state) : null;
	const syncedAt = remote.updated_at ?? new Date().toISOString();

	// Account switched in the same browser: never carry User A's groups into User B.
	if (meta.userId && remote.user_id && meta.userId !== remote.user_id) {
		const adopted = remoteState ?? defaultSyncedWorkspaceState();
		return {
			state: adopted,
			nextMeta: {
				version: 1,
				userId: remote.user_id,
				revision: remoteRev,
				etag,
				syncedAt,
				dirty: false,
				baseState: adopted
			},
			changedLocal: !syncedStatesEqual(local, adopted),
			needsPush: false,
			baseRevision: remoteRev
		};
	}

	// Server has no state yet (revision === 0).
	if (remoteRev === 0 || !remoteState) {
		if (hasNonDefaultWorkspaceState(local)) {
			// Current browser becomes the canonical source going forward.
			return {
				state: local,
				nextMeta: {
					version: 1,
					userId: remote.user_id || meta.userId,
					revision: 0,
					etag,
					syncedAt,
					dirty: true
				},
				changedLocal: false,
				needsPush: true,
				baseRevision: 0
			};
		}
		// Fresh device with empty defaults: do not seed revision 1.
		return {
			state: local,
			nextMeta: {
				version: 1,
				userId: remote.user_id || meta.userId,
				revision: 0,
				etag,
				syncedAt,
				dirty: false,
				baseState: local
			},
			changedLocal: false,
			needsPush: false,
			baseRevision: 0
		};
	}

	// First sync of an unmigrated browser against an already-populated server.
	if (meta.revision === 0) {
		const merged = mergeFirstSyncState(local, remoteState);
		const needsPush = !syncedStatesEqual(merged, remoteState);
		return {
			state: merged,
			nextMeta: {
				version: 1,
				userId: remote.user_id || meta.userId,
				revision: remoteRev,
				etag,
				syncedAt,
				dirty: needsPush,
				baseState: remoteState
			},
			changedLocal: !syncedStatesEqual(local, merged),
			needsPush,
			baseRevision: remoteRev
		};
	}

	// Same revision as our last sync.
	if (remoteRev === meta.revision) {
		const isDirty = meta.dirty || !syncedStatesEqual(local, remoteState);
		return {
			state: local,
			nextMeta: {
				version: 1,
				userId: remote.user_id || meta.userId,
				revision: remoteRev,
				etag,
				syncedAt,
				dirty: isDirty,
				baseState: remoteState
			},
			changedLocal: false,
			needsPush: isDirty,
			baseRevision: remoteRev
		};
	}

	// Stale GET response from an older revision (e.g., an in-flight GET that
	// resolved after a local PUT already advanced revision): never downgrade
	// revision or overwrite newer local state with an older server snapshot.
	if (remoteRev < meta.revision) {
		return {
			state: local,
			nextMeta: {
				...meta,
				userId: remote.user_id || meta.userId
			},
			changedLocal: false,
			needsPush: meta.dirty,
			baseRevision: meta.revision
		};
	}

	// Server moved ahead.
	if (!meta.dirty) {
		return {
			state: remoteState,
			nextMeta: {
				version: 1,
				userId: remote.user_id || meta.userId,
				revision: remoteRev,
				etag,
				syncedAt,
				dirty: false,
				baseState: remoteState
			},
			changedLocal: !syncedStatesEqual(local, remoteState),
			needsPush: false,
			baseRevision: remoteRev
		};
	}

	// Local has unpushed edits AND server moved ahead -> 3-way merge.
	// If baseState is absent, fall back to a union merge instead of treating
	// local as base (which would discard all local groups and edits).
	const merged = meta.baseState
		? threeWayMergeWorkspaceState(meta.baseState, local, remoteState)
		: mergeFirstSyncState(local, remoteState);
	const needsPush = !syncedStatesEqual(merged, remoteState);
	return {
		state: merged,
		nextMeta: {
			version: 1,
			userId: remote.user_id || meta.userId,
			revision: remoteRev,
			etag,
			syncedAt,
			dirty: needsPush,
			baseState: remoteState
		},
		changedLocal: !syncedStatesEqual(local, merged),
		needsPush,
		baseRevision: remoteRev
	};
}
