// What the shortcut surfaces share (Workspace settings, the import dialog and
// the shortcuts dialog): which row records a key, a row's title and context
// tag, the categories the table filters by, the composer's keys as they are
// right now, what another tool's defaults change, and the file a person
// exports (DECISIONS I-2815).

import {
	isApplePlatform,
	KEYMAP_PRESETS,
	matchesShortcut,
	parsePress,
	PRESET_DELTAS,
	presetCombosFor,
	SHORTCUT_BY_ID,
	type ShortcutId,
	type ShortcutSection
} from '$lib/workspace/shortcutCatalog';
import { exportKeybindingsJson } from '$lib/workspace/shortcutImport';
import { shortcutPrefs, type ResolvedShortcutEntry } from '$lib/workspace/shortcutPrefs.svelte';
import type { KeymapPresetId } from '$lib/workspace/workspaceStateSync';

/** One row records at a time, on either surface. */
class ShortcutRecording {
	#id = $state<ShortcutId | null>(null);

	get id(): ShortcutId | null {
		return this.#id;
	}

	start(id: ShortcutId): void {
		this.#id = id;
	}

	stop(id?: ShortcutId): void {
		if (id === undefined || this.#id === id) this.#id = null;
	}
}

export const shortcutRecording = new ShortcutRecording();

/**
 * A row's title. The follow-up key does the opposite of Enter, so its name
 * follows the default the person picked.
 */
export function shortcutTitle(entry: Pick<ResolvedShortcutEntry, 'id' | 'title'>): string {
	if (entry.id === 'send-alternate') {
		return shortcutPrefs.defaultFollowUp === 'queue' ? 'Steer' : 'Send next';
	}
	return entry.title;
}

/**
 * Where a shortcut works, short enough for a table cell: "turn running",
 * "empty composer". Nothing for one that works everywhere.
 */
const WHEN_TAGS: Record<string, string> = {
	'while a turn runs': 'turn running',
	'in composer while a turn runs': 'composer, turn running',
	'when a message is queued': 'message queued',
	'in an empty composer': 'empty composer',
	'in composer': 'composer',
	'when a side pane is open': 'side pane open',
	'while finding in thread': 'find open',
	'when the agent staged items': 'items from agent'
};

export function whenTag(entry: Pick<ResolvedShortcutEntry, 'when'>): string {
	if (!entry.when) return '';
	return WHEN_TAGS[entry.when] ?? entry.when;
}

/** True when the words of query are in the row's title, section, context, keywords or keys. */
export function matchesEntry(query: string, entry: ResolvedShortcutEntry): boolean {
	return matchesShortcut(
		query,
		[
			shortcutTitle(entry),
			entry.title,
			entry.section,
			entry.when,
			whenTag(entry),
			...(entry.keywords ?? [])
		],
		entry.combos
	);
}

/** What the table filters by: every shortcut, one section, or the keys a person changed. */
export type ShortcutCategory =
	| 'all'
	| 'composer'
	| 'panels'
	| 'threads'
	| 'view'
	| 'scripts'
	| 'modified';

export const SECTION_CATEGORY: Record<
	ShortcutSection,
	Exclude<ShortcutCategory, 'all' | 'modified'>
> = {
	'Composer and approvals': 'composer',
	'Panels and navigation': 'panels',
	'Threads and search': 'threads',
	'Saved scripts': 'scripts',
	View: 'view'
};

export const CATEGORY_LABEL: Record<ShortcutCategory, string> = {
	all: 'All',
	composer: 'Composer',
	panels: 'Panels',
	threads: 'Threads',
	view: 'View',
	scripts: 'Scripts',
	modified: 'Modified'
};

export type StarterSource = 't3code' | 'orca' | 'claude';

export interface StarterChange {
	id: ShortcutId;
	combos: string[];
}

/**
 * The shortcuts another tool's defaults change from Repose's, as
 * shortcutPrefs.importStarter() applies them. Shown before a person imports.
 */
export function starterChanges(source: StarterSource): StarterChange[] {
	const changes: StarterChange[] = [];
	for (const [rawId, combos] of Object.entries(PRESET_DELTAS[source] ?? {})) {
		const id = rawId as ShortcutId;
		if (!combos || !SHORTCUT_BY_ID.has(id)) continue;
		const defaults = presetCombosFor('repose', id, shortcutPrefs.sendKey);
		const same = combos.length === defaults.length && combos.every((c, i) => c === defaults[i]);
		if (!same) changes.push({ id, combos: [...combos] });
	}
	return changes;
}

/** The tools whose defaults change at least one Repose shortcut. */
export function starterSources(): { id: StarterSource; label: string; changes: StarterChange[] }[] {
	return (['t3code', 'orca', 'claude'] as const)
		.map((id) => ({ id, label: presetLabel(id), changes: starterChanges(id) }))
		.filter((source) => source.changes.length > 0);
}

export interface ComposerKey {
	/** Canonical combo, or nothing when the person removed the key. */
	combo: string | undefined;
	label: string;
}

/** The composer's three keys while an agent works, as the settings stand. */
export function composerKeys(): ComposerKey[] {
	const modSends = shortcutPrefs.sendKey === 'mod-enter';
	const queues = shortcutPrefs.defaultFollowUp === 'queue';
	return [
		{ combo: modSends ? '⌘↵' : '↵', label: queues ? 'Send next' : 'Steer' },
		{ combo: shortcutPrefs.primaryCombo('send-alternate'), label: queues ? 'Steer' : 'Send next' },
		{ combo: modSends ? '↵' : '⇧↵', label: 'New line' }
	];
}

/** Nothing changed from what a new account starts with. */
export function shortcutsArePristine(): boolean {
	return (
		shortcutPrefs.preset === 'repose' &&
		shortcutPrefs.defaultFollowUp === 'steer' &&
		shortcutPrefs.sendKey === 'enter' &&
		shortcutPrefs.customizedCount === 0
	);
}

export function presetLabel(id: KeymapPresetId): string {
	return KEYMAP_PRESETS.find((p) => p.id === id)?.label ?? id;
}

/**
 * A key the recorder refuses: Enter, Space, Tab, Backspace, Delete or an arrow
 * with no Cmd, Ctrl or Alt. Bound alone, it would fire on every button press
 * and every scroll.
 */
export function needsModifier(combo: string): boolean {
	const press = parsePress(combo);
	if (!press || press.mod || press.ctrl || press.alt) return false;
	if (press.key === 'Tab') return !press.shift;
	return ['↵', 'Space', '⌫', 'Del', '↑', '↓', '←', '→'].includes(press.key);
}

/** The platform an Orca file's per-platform block is read for. */
export function importPlatform(): 'darwin' | 'linux' | 'win32' {
	if (isApplePlatform()) return 'darwin';
	if (typeof navigator !== 'undefined' && /win/i.test(navigator.platform || navigator.userAgent)) {
		return 'win32';
	}
	return 'linux';
}

export const EXPORT_FILE_NAME = 'repose-shortcuts.json';

/** Downloads the person's keymap, follow-up default, send key and custom keys as JSON. */
export function downloadShortcuts(): void {
	if (typeof document === 'undefined') return;
	const blob = new Blob([exportKeybindingsJson(shortcutPrefs.prefs)], {
		type: 'application/json'
	});
	const url = URL.createObjectURL(blob);
	const link = document.createElement('a');
	link.href = url;
	link.download = EXPORT_FILE_NAME;
	document.body.appendChild(link);
	link.click();
	link.remove();
	// The download reads the blob after the click returns.
	setTimeout(() => URL.revokeObjectURL(url), 1000);
}
