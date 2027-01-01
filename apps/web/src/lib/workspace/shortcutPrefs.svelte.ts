// Reactive shortcut preferences store: preset selection, composer follow-up
// defaults, per-action overrides, conflict detection, cross-tab storage sync,
// and server workspace-state sync bridge (DECISIONS I-2815).

import {
	conflictKey,
	formatShortcut,
	isApplePlatform,
	PRESET_DELTAS,
	presetCombosFor,
	scopesOverlap,
	SHORTCUT_BY_ID,
	SHORTCUTS,
	type ShortcutEntry,
	type ShortcutId
} from './shortcutCatalog';
import type { ShortcutImportResult } from './shortcutImport';
import {
	normalizeShortcutsPrefs,
	type ComposerSendKey,
	type FollowUpDefault,
	type KeymapPresetId,
	type SyncedShortcutsPrefs
} from './workspaceStateSync';

export const SHORTCUT_PREFS_STORAGE_KEY = 'repose.ws.shortcuts.v1';

export interface ResolvedShortcutEntry extends ShortcutEntry {
	/** Preset default combos (respecting sendKey). */
	defaultCombos: string[];
	/** Active effective combos (empty array means explicitly unbound). */
	combos: string[];
	/** True when overridden away from the active preset default. */
	isCustom: boolean;
	/** IDs of other actions sharing a combo in an overlapping scope. */
	conflictsWith: ShortcutId[];
}

function combosEqual(a: readonly string[], b: readonly string[]): boolean {
	return a.length === b.length && a.every((v, i) => v === b[i]);
}

function readLocalPrefs(): SyncedShortcutsPrefs {
	if (typeof window === 'undefined') return { preset: 'repose' };
	try {
		const raw = window.localStorage?.getItem(SHORTCUT_PREFS_STORAGE_KEY);
		if (!raw) return { preset: 'repose' };
		const parsed = JSON.parse(raw);
		return normalizeShortcutsPrefs(parsed) ?? { preset: 'repose' };
	} catch {
		return { preset: 'repose' };
	}
}

function writeLocalPrefs(prefs: SyncedShortcutsPrefs): void {
	if (typeof window === 'undefined') return;
	try {
		const normalized = normalizeShortcutsPrefs(prefs);
		if (!normalized) {
			window.localStorage?.removeItem(SHORTCUT_PREFS_STORAGE_KEY);
		} else {
			window.localStorage?.setItem(SHORTCUT_PREFS_STORAGE_KEY, JSON.stringify(normalized));
		}
	} catch {
		// Ignore quota / privacy mode errors.
	}
}

class ShortcutPrefsStore {
	#preset = $state<KeymapPresetId>('repose');
	#defaultFollowUp = $state<FollowUpDefault>('steer');
	#sendKey = $state<ComposerSendKey>('enter');
	#overrides = $state<Record<string, string[]>>({});
	#updatedAt = $state<number>(0);
	#listeners = new Set<() => void>();

	constructor() {
		this.#hydrateFromPrefs(readLocalPrefs());
		if (typeof window !== 'undefined') {
			window.addEventListener('storage', (e) => {
				if (e.key !== SHORTCUT_PREFS_STORAGE_KEY) return;
				this.#hydrateFromPrefs(readLocalPrefs());
			});
		}
	}

	#hydrateFromPrefs(prefs: SyncedShortcutsPrefs | undefined): void {
		const norm = normalizeShortcutsPrefs(prefs);
		this.#preset = norm?.preset ?? 'repose';
		this.#defaultFollowUp = norm?.default_follow_up ?? 'steer';
		this.#sendKey = norm?.send_key ?? 'enter';
		this.#overrides = norm?.overrides ? { ...norm.overrides } : {};
		this.#updatedAt = norm?.updated_at ?? 0;
	}

	#commit(): void {
		this.#updatedAt = Date.now();
		writeLocalPrefs(this.prefs);
		for (const fn of this.#listeners) {
			try {
				fn();
			} catch {
				// Ignore subscriber failures.
			}
		}
	}

	get preset(): KeymapPresetId {
		return this.#preset;
	}

	get defaultFollowUp(): FollowUpDefault {
		return this.#defaultFollowUp;
	}

	get sendKey(): ComposerSendKey {
		return this.#sendKey;
	}

	get overrides(): Record<string, string[]> {
		return this.#overrides;
	}

	get updatedAt(): number {
		return this.#updatedAt;
	}

	get prefs(): SyncedShortcutsPrefs {
		return {
			preset: this.#preset,
			...(this.#defaultFollowUp === 'queue' ? { default_follow_up: 'queue' as const } : {}),
			...(this.#sendKey === 'mod-enter' ? { send_key: 'mod-enter' as const } : {}),
			...(Object.keys(this.#overrides).length > 0 ? { overrides: { ...this.#overrides } } : {}),
			...(this.#updatedAt > 0 ? { updated_at: this.#updatedAt } : {})
		};
	}

	get customizedCount(): number {
		return Object.keys(this.#overrides).length;
	}

	/** Effective combos for a single action under the active preset + overrides. */
	combosFor(id: ShortcutId): string[] {
		if (Object.prototype.hasOwnProperty.call(this.#overrides, id)) {
			return [...this.#overrides[id]];
		}
		return presetCombosFor(this.#preset, id, this.#sendKey);
	}

	/** First effective combo, or undefined when unbound. */
	primaryCombo(id: ShortcutId): string | undefined {
		return this.combosFor(id)[0];
	}

	/** Platform-formatted first effective combo, or empty string when unbound. */
	formatPrimary(id: ShortcutId, apple = isApplePlatform()): string {
		const combo = this.primaryCombo(id);
		return combo ? formatShortcut(combo, apple) : '';
	}

	/** Other actions that currently use `combo` in an overlapping scope. */
	conflictsFor(id: ShortcutId, combo: string, apple = isApplePlatform()): ShortcutEntry[] {
		const target = SHORTCUT_BY_ID.get(id);
		if (!target || !combo) return [];
		const needle = conflictKey(combo, apple);
		const hits: ShortcutEntry[] = [];
		for (const entry of SHORTCUTS) {
			if (entry.id === id) continue;
			if (!scopesOverlap(target.scope, entry.scope)) continue;
			const active = this.combosFor(entry.id);
			if (active.some((c) => conflictKey(c, apple) === needle)) {
				hits.push(entry);
			}
		}
		return hits;
	}

	/** Resolved catalog entries with active combos, defaults, custom flag, and conflicts. */
	get entries(): ResolvedShortcutEntry[] {
		const apple = isApplePlatform();
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral per-call lookup
		const activeById = new Map<ShortcutId, string[]>();
		for (const entry of SHORTCUTS) {
			activeById.set(entry.id, this.combosFor(entry.id));
		}
		return SHORTCUTS.map((entry) => {
			const defaultCombos = presetCombosFor(this.#preset, entry.id, this.#sendKey);
			const combos = activeById.get(entry.id) ?? defaultCombos;
			const isCustom = Object.prototype.hasOwnProperty.call(this.#overrides, entry.id);
			const conflictsWith: ShortcutId[] = [];
			for (const c of combos) {
				const ck = conflictKey(c, apple);
				for (const other of SHORTCUTS) {
					if (other.id === entry.id) continue;
					if (!scopesOverlap(entry.scope, other.scope)) continue;
					const otherCombos = activeById.get(other.id) ?? [];
					if (
						otherCombos.some((oc) => conflictKey(oc, apple) === ck) &&
						!conflictsWith.includes(other.id)
					) {
						conflictsWith.push(other.id);
					}
				}
			}
			return {
				...entry,
				defaultCombos,
				combos,
				isCustom,
				conflictsWith
			};
		});
	}

	setPreset(preset: KeymapPresetId, opts?: { keepOverrides?: boolean }): void {
		this.#preset = preset;
		if (!opts?.keepOverrides) {
			this.#overrides = {};
		}
		this.#commit();
	}

	setDefaultFollowUp(mode: FollowUpDefault): void {
		if (this.#defaultFollowUp === mode) return;
		this.#defaultFollowUp = mode;
		this.#commit();
	}

	setSendKey(key: ComposerSendKey): void {
		if (this.#sendKey === key) return;
		this.#sendKey = key;
		this.#commit();
	}

	setOverride(id: ShortcutId, combos: string[]): void {
		const cleaned = Array.from(new Set(combos.map((c) => c.trim()).filter(Boolean))).slice(0, 4);
		const defaults = presetCombosFor(this.#preset, id, this.#sendKey);
		const next = { ...this.#overrides };
		if (combosEqual(cleaned, defaults)) {
			delete next[id];
		} else {
			next[id] = cleaned;
		}
		this.#overrides = next;
		this.#commit();
	}

	/** Assigns a combo to `id`, optionally clearing that combo from conflicting actions. */
	assignCombo(id: ShortcutId, combo: string, opts?: { stealConflicts?: boolean }): void {
		const trimmed = combo.trim();
		if (!trimmed) return;
		const next = { ...this.#overrides };
		if (opts?.stealConflicts) {
			const apple = isApplePlatform();
			const needle = conflictKey(trimmed, apple);
			for (const conflict of this.conflictsFor(id, trimmed, apple)) {
				const remaining = this.combosFor(conflict.id).filter((c) => conflictKey(c, apple) !== needle);
				const def = presetCombosFor(this.#preset, conflict.id, this.#sendKey);
				if (combosEqual(remaining, def)) {
					delete next[conflict.id];
				} else {
					next[conflict.id] = remaining;
				}
			}
		}
		const defaults = presetCombosFor(this.#preset, id, this.#sendKey);
		if (combosEqual([trimmed], defaults)) {
			delete next[id];
		} else {
			next[id] = [trimmed];
		}
		this.#overrides = next;
		this.#commit();
	}

	clearBinding(id: ShortcutId): void {
		const next = { ...this.#overrides };
		next[id] = [];
		this.#overrides = next;
		this.#commit();
	}

	resetAction(id: ShortcutId): void {
		if (!Object.prototype.hasOwnProperty.call(this.#overrides, id)) return;
		const next = { ...this.#overrides };
		delete next[id];
		this.#overrides = next;
		this.#commit();
	}

	resetAll(): void {
		this.#preset = 'repose';
		this.#defaultFollowUp = 'steer';
		this.#sendKey = 'enter';
		this.#overrides = {};
		this.#commit();
	}

	/**
	 * Imports a starter keymap (T3 Code, Orca, or Claude Code) as user overrides
	 * on top of Repose defaults so every changed binding is visible and individually
	 * resettable. Returns the number of bindings changed.
	 */
	importStarter(source: 't3code' | 'orca' | 'claude'): number {
		const delta = PRESET_DELTAS[source] ?? {};
		const next: Record<string, string[]> = {};
		let count = 0;
		for (const [rawId, combos] of Object.entries(delta)) {
			if (!combos || !SHORTCUT_BY_ID.has(rawId as ShortcutId)) continue;
			const id = rawId as ShortcutId;
			const defaults = presetCombosFor('repose', id, this.#sendKey);
			if (!combosEqual(combos, defaults)) {
				next[id] = [...combos];
				count += 1;
			}
		}
		this.#preset = 'repose';
		this.#overrides = next;
		this.#commit();
		return count;
	}

	/** Finds all entries currently bound to a recorded combo (for Record Keys search). */
	findByCombo(combo: string, apple = isApplePlatform()): ResolvedShortcutEntry[] {
		if (!combo) return [];
		const needle = conflictKey(combo, apple);
		return this.entries.filter((entry) => entry.combos.some((c) => conflictKey(c, apple) === needle));
	}

	applyImport(result: ShortcutImportResult, opts?: { switchPreset?: boolean }): void {
		if (!result.ok) return;
		const nextPreset =
			opts?.switchPreset === true && result.suggestedPreset
				? result.suggestedPreset
				: result.format === 'repose' && result.suggestedPreset
					? result.suggestedPreset
					: 'repose';
		this.#preset = nextPreset;
		if (result.defaultFollowUp) this.#defaultFollowUp = result.defaultFollowUp;
		if (result.sendKey) this.#sendKey = result.sendKey;

		// When importing from T3 Code / Orca / Claude Code on top of Repose, start
		// from that tool's starter deltas only if requested; otherwise apply the
		// file's explicit overrides cleanly onto Repose defaults.
		const next: Record<string, string[]> = {};
		for (const [rawId, combos] of Object.entries(result.overrides)) {
			if (!SHORTCUT_BY_ID.has(rawId as ShortcutId)) continue;
			const id = rawId as ShortcutId;
			const defaults = presetCombosFor(nextPreset, id, this.#sendKey);
			if (!combosEqual(combos, defaults)) {
				next[id] = [...combos];
			}
		}
		this.#overrides = next;
		this.#commit();
	}

	exportSynced(): SyncedShortcutsPrefs | undefined {
		return normalizeShortcutsPrefs(this.prefs);
	}

	applySynced(synced: SyncedShortcutsPrefs | undefined): boolean {
		const prev = JSON.stringify(this.exportSynced() ?? null);
		this.#hydrateFromPrefs(synced);
		writeLocalPrefs(this.prefs);
		const next = JSON.stringify(this.exportSynced() ?? null);
		return prev !== next;
	}

	onChange(fn: () => void): () => void {
		this.#listeners.add(fn);
		return () => {
			this.#listeners.delete(fn);
		};
	}

	/** Reset in-memory state cleanly for unit tests. */
	_resetForTest(): void {
		this.#preset = 'repose';
		this.#defaultFollowUp = 'steer';
		this.#sendKey = 'enter';
		this.#overrides = {};
		this.#updatedAt = 0;
		writeLocalPrefs({ preset: 'repose' });
	}
}

export const shortcutPrefs = new ShortcutPrefsStore();
