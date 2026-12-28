// What the list of shortcuts shows. Each entry is a binding in shortcuts.ts: the test
// beside this file presses every combo here and checks what it does.
import { shortcutKeys } from './shortcuts';
import type { WorkspaceScript } from './types';

export type ShortcutSection =
	| 'Panels and navigation'
	| 'Threads and search'
	| 'Composer and approvals'
	| 'Saved scripts'
	| 'View';

export interface ShortcutEntry {
	id: string;
	section: Exclude<ShortcutSection, 'Saved scripts'>;
	title: string;
	/** Any one of them does it. A space is between keys pressed one after the other. */
	combos: string[];
	/** Where it works, when that is not everywhere. */
	when?: string;
}

export const SHORTCUT_SECTIONS: readonly ShortcutSection[] = [
	'Panels and navigation',
	'Threads and search',
	'Composer and approvals',
	'Saved scripts',
	'View'
];

export const SHORTCUTS: readonly ShortcutEntry[] = [
	{ id: 'palette', section: 'Panels and navigation', title: 'Command palette', combos: ['⌘K'] },
	{ id: 'terminal', section: 'Panels and navigation', title: 'Toggle terminal', combos: ['⌘J'] },
	{ id: 'preview', section: 'Panels and navigation', title: 'App preview', combos: ['⌘⇧B'] },
	{ id: 'machine', section: 'Panels and navigation', title: 'Machine', combos: ['⌘⇧I'] },
	{
		id: 'sidebar',
		section: 'Panels and navigation',
		title: 'Toggle sidebar',
		combos: ['⌘\\', '[']
	},
	{
		id: 'shortcuts',
		section: 'Panels and navigation',
		title: 'Keyboard shortcuts',
		combos: ['?', '⌘/']
	},
	{ id: 'close', section: 'Panels and navigation', title: 'Close overlay', combos: ['Esc'] },

	{ id: 'new-thread', section: 'Threads and search', title: 'New thread', combos: ['⌥⇧N'] },
	{
		id: 'needs-next',
		section: 'Threads and search',
		title: 'Next thread that needs you',
		combos: ['⌥↓']
	},
	{
		id: 'needs-prev',
		section: 'Threads and search',
		title: 'Previous thread that needs you',
		combos: ['⌥↑']
	},
	{
		id: 'thread-back',
		section: 'Threads and search',
		title: 'Back to the thread you left',
		combos: ['⌥←']
	},
	{
		id: 'thread-forward',
		section: 'Threads and search',
		title: 'Forward again',
		combos: ['⌥→']
	},
	{ id: 'find', section: 'Threads and search', title: 'Find in thread', combos: ['⌘F'] },
	{ id: 'match-next', section: 'Threads and search', title: 'Next match', combos: ['⌘G', 'F3'] },
	{
		id: 'match-prev',
		section: 'Threads and search',
		title: 'Previous match',
		combos: ['⌘⇧G', '⇧F3']
	},
	{ id: 'search-all', section: 'Threads and search', title: 'Search all threads', combos: ['⌘⇧F'] },

	{
		id: 'allow',
		section: 'Composer and approvals',
		title: 'Allow pending approval',
		combos: ['⌥Y']
	},
	{ id: 'deny', section: 'Composer and approvals', title: 'Deny pending approval', combos: ['⌥N'] },
	{
		id: 'effort',
		section: 'Composer and approvals',
		title: 'Cycle reasoning effort',
		combos: ['⌘⇧E']
	},
	{
		id: 'stop',
		section: 'Composer and approvals',
		title: 'Stop running turn',
		combos: ['Esc Esc']
	},
	{
		id: 'recall',
		section: 'Composer and approvals',
		title: 'Recall queued follow-up',
		combos: ['⌥↑'],
		when: 'in an empty composer'
	},

	{ id: 'text-larger', section: 'View', title: 'Larger text', combos: ['⌘⇧+'] },
	{ id: 'text-smaller', section: 'View', title: 'Smaller text', combos: ['⌘⇧-'] },
	{ id: 'text-reset', section: 'View', title: 'Reset text size', combos: ['⌘⇧0'] }
];

/** The caps of a combo: one list for each press. */
export function comboPresses(combo: string, apple?: boolean): string[][] {
	return combo.split(' ').map((press) => shortcutKeys(press, apple));
}

/** A script's shortcut, or nothing. */
export function scriptCombos(script: WorkspaceScript): string[] {
	return script.hotkey ? [`⌃⇧${script.hotkey}`] : [];
}

/**
 * True when each word of query is in one of the texts, or in a combo as this keyboard
 * or the other kind writes it: "ctrl shift b", "ctrl+shift+b" and "⌘⇧B".
 */
export function matchesShortcut(
	query: string,
	texts: (string | undefined)[],
	combos: string[]
): boolean {
	const words = query.toLowerCase().split(/\s+/).filter(Boolean);
	const keys = combos.flatMap((c) => [
		c.replaceAll(' ', ''),
		...comboPresses(c, false).map((p) => p.join('+')),
		...(c.includes('⌘') ? ['cmd'] : [])
	]);
	const hay = [...texts, ...keys].filter(Boolean).join('\n').toLowerCase();
	return words.every((w) => hay.includes(w));
}
