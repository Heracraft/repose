// Shortcut catalog, Repose defaults, importable starter keymaps (T3 Code, Orca,
// Claude Code), canonical combo parsing, live key-event matching, and
// key-recorder capture (DECISIONS I-2815).

import type { WorkspaceScript } from './types';
import type { ComposerSendKey, KeymapPresetId } from './workspaceStateSync';

export type ShortcutSection =
	| 'Composer and approvals'
	| 'Panels and navigation'
	| 'Threads and search'
	| 'Saved scripts'
	| 'View';

export type ShortcutScope = 'global' | 'composer' | 'find' | 'approval';

export type ShortcutId =
	| 'send-alternate'
	| 'toggle-follow-up'
	| 'steer-queued'
	| 'recall'
	| 'cycle-mode'
	| 'model-picker'
	| 'effort'
	| 'dictate'
	| 'aside'
	| 'stash-draft'
	| 'toggle-thinking'
	| 'focus-composer'
	| 'stop'
	| 'allow'
	| 'deny'
	| 'palette'
	| 'terminal'
	| 'diff'
	| 'preview'
	| 'files'
	| 'machine'
	| 'inspector-expand'
	| 'sidebar'
	| 'open-settings'
	| 'shortcuts'
	| 'close'
	| 'new-thread'
	| 'thread-prev'
	| 'thread-next'
	| 'needs-next'
	| 'needs-prev'
	| 'thread-back'
	| 'thread-forward'
	| 'settle-thread'
	| 'pin-thread'
	| 'rename-thread'
	| 'tab-prev'
	| 'tab-next'
	| 'tab-close'
	| 'tab-reopen'
	| 'desk-prev'
	| 'desk-next'
	| 'find'
	| 'match-next'
	| 'match-prev'
	| 'search-all'
	| 'text-larger'
	| 'text-smaller'
	| 'text-reset';

export interface ShortcutEntry {
	id: ShortcutId;
	section: Exclude<ShortcutSection, 'Saved scripts'>;
	scope: ShortcutScope;
	title: string;
	/** Any one of them does it. A space separates keys pressed one after the other. */
	combos: string[];
	/** Where it works, when that is not everywhere. */
	when?: string;
	/** Search keywords beyond title, section, and keys. */
	keywords?: string[];
}

export interface KeymapPresetMeta {
	id: KeymapPresetId;
	label: string;
	tagline: string;
	/** The keys a preset card shows: the ones that tell this keymap from the others. */
	highlights: readonly { label: string; id: ShortcutId }[];
	/** Reference config path for importing user overrides from that tool, if any. */
	importPathHint?: string;
}

export const SHORTCUT_SECTIONS: readonly ShortcutSection[] = [
	'Composer and approvals',
	'Panels and navigation',
	'Threads and search',
	'Saved scripts',
	'View'
];

export const KEYMAP_PRESETS: readonly KeymapPresetMeta[] = [
	{
		id: 'repose',
		label: 'Repose',
		tagline: 'Default Workspace shortcuts, including Send next, access mode, diff, files, and transcript controls.',
		highlights: [
			{ label: 'Send next', id: 'send-alternate' },
			{ label: 'Access mode', id: 'cycle-mode' },
			{ label: 'Sidebar', id: 'sidebar' },
			{ label: 'Terminal', id: 'terminal' }
		]
	},
	{
		id: 't3code',
		label: 'T3 Code',
		tagline: 'Matches T3 Code defaults for panels, navigation history, quick pickers, and follow-up keys.',
		importPathHint: '~/.t3/userdata/keybindings.json',
		highlights: [
			{ label: 'Sidebar', id: 'sidebar' },
			{ label: 'Changes', id: 'diff' },
			{ label: 'New thread', id: 'new-thread' },
			{ label: 'Back', id: 'thread-back' }
		]
	},
	{
		id: 'orca',
		label: 'Orca',
		tagline: 'Matches Orca defaults for sidebar, worktree stepping, source control, and floating terminal.',
		importPathHint: '~/.orca/keybindings.json',
		highlights: [
			{ label: 'Sidebar', id: 'sidebar' },
			{ label: 'Terminal', id: 'terminal' },
			{ label: 'Changes', id: 'diff' },
			{ label: 'Next thread', id: 'thread-next' }
		]
	},
	{
		id: 'claude',
		label: 'Claude Code',
		tagline: 'Matches Claude Code CLI and Desktop defaults.',
		importPathHint: '~/.claude/keybindings.json',
		highlights: [
			{ label: 'Send next', id: 'send-alternate' },
			{ label: 'Access mode', id: 'cycle-mode' },
			{ label: 'Thinking', id: 'toggle-thinking' },
			{ label: 'Stash draft', id: 'stash-draft' }
		]
	}
];

/** Default Repose Workspace catalog. */
export const SHORTCUTS: readonly ShortcutEntry[] = [
	// Composer and approvals
	{
		id: 'send-alternate',
		section: 'Composer and approvals',
		scope: 'composer',
		title: 'Queue next / switch follow-up',
		combos: ['⌘↵'],
		when: 'while a turn runs',
		keywords: ['queue', 'send next', 'steer', 'alternate', 'follow-up', 'return', 'enter']
	},
	{
		id: 'toggle-follow-up',
		section: 'Composer and approvals',
		scope: 'composer',
		title: 'Toggle Steer / Send next',
		combos: ['⌥⇧Q'],
		when: 'in composer while a turn runs',
		keywords: ['queue', 'steer', 'follow-up', 'switch', 'mode']
	},
	{
		id: 'dictate',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Voice dictation (tap or hold)',
		combos: ['⌥⇧D'],
		keywords: ['voice', 'dictate', 'mic', 'microphone', 'speech', 'transcribe']
	},
	{
		id: 'steer-queued',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Send queued message now',
		combos: ['⌘⇧↵'],
		when: 'when a message is queued',
		keywords: ['queue', 'steer', 'promote', 'send now', 'flush']
	},
	{
		id: 'recall',
		section: 'Composer and approvals',
		scope: 'composer',
		title: 'Recall queued follow-up',
		combos: ['⌥↑'],
		when: 'in an empty composer',
		keywords: ['queue', 'edit', 'pop', 'history']
	},
	{
		id: 'cycle-mode',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Cycle access mode (YOLO / Ask / Plan)',
		combos: ['⇧Tab'],
		when: 'in composer',
		keywords: ['permission', 'plan', 'yolo', 'ask', 'supervised', 'full']
	},
	{
		id: 'model-picker',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Switch agent or model',
		combos: ['⌘⇧M'],
		keywords: ['model', 'agent', 'claude', 'codex', 'picker']
	},
	{
		id: 'effort',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Cycle reasoning effort',
		combos: ['⌘⇧E'],
		keywords: ['thinking', 'effort', 'low', 'medium', 'high', 'max']
	},
	{
		id: 'aside',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Ask side question (/btw)',
		combos: ['⌘;'],
		keywords: ['btw', 'side', 'aside', 'ephemeral', 'quick question']
	},
	{
		id: 'stash-draft',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Stash or restore draft',
		combos: ['⌃S'],
		keywords: ['draft', 'stash', 'save', 'restore', 'composer']
	},
	{
		id: 'toggle-thinking',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Toggle expanded thinking',
		combos: ['⌃O'],
		keywords: ['transcript', 'thinking', 'reasoning', 'expand', 'collapse']
	},
	{
		id: 'focus-composer',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Focus composer',
		combos: ['⇧Esc'],
		keywords: ['prompt', 'input', 'type', 'chat']
	},
	{
		id: 'stop',
		section: 'Composer and approvals',
		scope: 'global',
		title: 'Stop running turn',
		combos: ['Esc Esc'],
		keywords: ['cancel', 'abort', 'interrupt', 'halt']
	},
	{
		id: 'allow',
		section: 'Composer and approvals',
		scope: 'approval',
		title: 'Allow pending approval',
		combos: ['⌥Y'],
		keywords: ['approve', 'grant', 'yes', 'accept']
	},
	{
		id: 'deny',
		section: 'Composer and approvals',
		scope: 'approval',
		title: 'Deny pending approval',
		combos: ['⌥N'],
		keywords: ['reject', 'decline', 'no']
	},

	// Panels and navigation
	{
		id: 'palette',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Command palette',
		combos: ['⌘K'],
		keywords: ['commands', 'quick open', 'jump', 'switcher']
	},
	{
		id: 'terminal',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Toggle terminal',
		combos: ['⌘J', '⌃`'],
		keywords: ['shell', 'console', 'pty', 'tmux']
	},
	{
		id: 'diff',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Toggle changes (Diff)',
		combos: ['⌘⇧D'],
		keywords: ['git', 'diff', 'changes', 'source control']
	},
	{
		id: 'preview',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'App preview',
		combos: ['⌘⇧B'],
		keywords: ['browser', 'port', 'localhost', 'preview']
	},
	{
		id: 'files',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Browse files',
		combos: ['⌘P'],
		keywords: ['file', 'explorer', 'open', 'viewer']
	},
	{
		id: 'machine',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Machine',
		combos: ['⌘⇧I'],
		keywords: ['inspector', 'access', 'mcp', 'ports', 'schedules']
	},
	{
		id: 'inspector-expand',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Expand or restore side pane',
		combos: ['⌘⌥E'],
		when: 'when a side pane is open',
		keywords: ['maximize', 'full width', 'inspector', 'panel']
	},
	{
		id: 'sidebar',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Toggle sidebar',
		combos: ['⌘\\', '['],
		keywords: ['rail', 'left', 'threads', 'panel']
	},
	{
		id: 'open-settings',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Workspace settings',
		combos: ['⌘,'],
		keywords: ['settings', 'preferences', 'keybindings', 'shortcuts', 'configure']
	},
	{
		id: 'shortcuts',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Keyboard shortcuts',
		combos: ['?', '⌘/'],
		keywords: ['keys', 'help', 'keybindings', 'keymap']
	},
	{
		id: 'close',
		section: 'Panels and navigation',
		scope: 'global',
		title: 'Close overlay',
		combos: ['Esc'],
		keywords: ['dismiss', 'back', 'panel']
	},

	// Threads and search
	{
		id: 'new-thread',
		section: 'Threads and search',
		scope: 'global',
		title: 'New thread',
		combos: ['⌥⇧N'],
		keywords: ['chat', 'session', 'draft', 'task', 'create']
	},
	{
		id: 'thread-prev',
		section: 'Threads and search',
		scope: 'global',
		title: 'Previous thread',
		combos: ['⌘⇧['],
		keywords: ['session', 'switch', 'up', 'tab']
	},
	{
		id: 'thread-next',
		section: 'Threads and search',
		scope: 'global',
		title: 'Next thread',
		combos: ['⌘⇧]'],
		keywords: ['session', 'switch', 'down', 'tab']
	},
	{
		id: 'needs-next',
		section: 'Threads and search',
		scope: 'global',
		title: 'Next thread that needs you',
		combos: ['⌥↓'],
		keywords: ['approval', 'waiting', 'inbox', 'attention']
	},
	{
		id: 'needs-prev',
		section: 'Threads and search',
		scope: 'global',
		title: 'Previous thread that needs you',
		combos: ['⌥↑'],
		keywords: ['approval', 'waiting', 'inbox', 'attention']
	},
	{
		id: 'thread-back',
		section: 'Threads and search',
		scope: 'global',
		title: 'Back to the thread you left',
		combos: ['⌥←'],
		keywords: ['history', 'previous', 'navigate']
	},
	{
		id: 'thread-forward',
		section: 'Threads and search',
		scope: 'global',
		title: 'Forward again',
		combos: ['⌥→'],
		keywords: ['history', 'next', 'navigate']
	},
	{
		id: 'settle-thread',
		section: 'Threads and search',
		scope: 'global',
		title: 'Mark thread done or reopen',
		combos: ['⌘⇧S'],
		keywords: ['settle', 'done', 'archive', 'complete']
	},
	{
		id: 'pin-thread',
		section: 'Threads and search',
		scope: 'global',
		title: 'Pin or unpin thread',
		combos: ['⌘⇧P'],
		keywords: ['pin', 'star', 'favorite']
	},
	{
		id: 'rename-thread',
		section: 'Threads and search',
		scope: 'global',
		title: 'Rename thread',
		combos: ['F2'],
		keywords: ['title', 'name', 'edit']
	},
	{
		id: 'tab-prev',
		section: 'Threads and search',
		scope: 'global',
		title: 'Previous open tab',
		combos: ['⌥['],
		keywords: ['left', 'switch', 'header']
	},
	{
		id: 'tab-next',
		section: 'Threads and search',
		scope: 'global',
		title: 'Next open tab',
		combos: ['⌥]'],
		keywords: ['right', 'switch', 'header']
	},
	{
		id: 'tab-close',
		section: 'Threads and search',
		scope: 'global',
		title: 'Close open tab',
		combos: ['⌥W'],
		keywords: ['dismiss', 'header']
	},
	{
		id: 'tab-reopen',
		section: 'Threads and search',
		scope: 'global',
		title: 'Reopen closed tab',
		combos: ['⌥⇧T'],
		keywords: ['undo', 'restore', 'header']
	},
	{
		id: 'desk-prev',
		section: 'Threads and search',
		scope: 'global',
		title: 'Previous item from agent',
		combos: ['⌥⇧['],
		when: 'when the agent staged items',
		keywords: ['review', 'files', 'desk']
	},
	{
		id: 'desk-next',
		section: 'Threads and search',
		scope: 'global',
		title: 'Next item from agent',
		combos: ['⌥⇧]'],
		when: 'when the agent staged items',
		keywords: ['review', 'files', 'desk']
	},
	{
		id: 'find',
		section: 'Threads and search',
		scope: 'global',
		title: 'Find in thread',
		combos: ['⌘F'],
		keywords: ['search', 'grep']
	},
	{
		id: 'match-next',
		section: 'Threads and search',
		scope: 'find',
		title: 'Next match',
		combos: ['⌘G', 'F3'],
		when: 'while finding in thread',
		keywords: ['find', 'search']
	},
	{
		id: 'match-prev',
		section: 'Threads and search',
		scope: 'find',
		title: 'Previous match',
		combos: ['⌘⇧G', '⇧F3'],
		when: 'while finding in thread',
		keywords: ['find', 'search']
	},
	{
		id: 'search-all',
		section: 'Threads and search',
		scope: 'global',
		title: 'Search all threads',
		combos: ['⌘⇧F'],
		keywords: ['global search', 'transcript', 'find']
	},

	// View
	{
		id: 'text-larger',
		section: 'View',
		scope: 'global',
		title: 'Larger text',
		combos: ['⌘⇧+'],
		keywords: ['zoom', 'font', 'bigger']
	},
	{
		id: 'text-smaller',
		section: 'View',
		scope: 'global',
		title: 'Smaller text',
		combos: ['⌘⇧-'],
		keywords: ['zoom', 'font']
	},
	{
		id: 'text-reset',
		section: 'View',
		scope: 'global',
		title: 'Reset text size',
		combos: ['⌘⇧0'],
		keywords: ['zoom', 'font', 'default']
	}
];

export const SHORTCUT_BY_ID: ReadonlyMap<ShortcutId, ShortcutEntry> = new Map(
	SHORTCUTS.map((entry) => [entry.id, entry])
);

/**
 * Per-keymap overrides on top of the Repose default catalog.
 * Every keymap is tested to have zero conflicting bindings within the same scope.
 */
export const PRESET_DELTAS: Record<KeymapPresetId, Partial<Record<ShortcutId, string[]>>> = {
	repose: {},
	claude: {
		terminal: ['⌃`', '⌘J'],
		'cycle-mode': ['⇧Tab']
	},
	t3code: {
		sidebar: ['⌘B', '['],
		terminal: ['⌘J'],
		diff: ['⌘D'],
		preview: ['⌘⇧J'],
		'new-thread': ['⌘⇧O', '⌥⇧N'],
		'thread-back': ['⌘['],
		'thread-forward': ['⌘]'],
		'cycle-mode': ['⌘⇧A'],
		'stash-draft': ['⌘S']
	},
	orca: {
		sidebar: ['⌘B', '['],
		terminal: ['⌘⌥A', '⌘J'],
		diff: ['⌘⇧G'],
		'match-prev': ['⇧F3', '⌘⌥G'],
		'new-thread': ['⌘⇧N', '⌥⇧N'],
		'thread-prev': ['⌘⇧↑'],
		'thread-next': ['⌘⇧↓'],
		'thread-back': ['⌘⌥←'],
		'thread-forward': ['⌘⌥→']
	}
};

/** Effective default combos for an action under a given preset and composer send key. */
export function presetCombosFor(
	preset: KeymapPresetId,
	id: ShortcutId,
	sendKey: ComposerSendKey = 'enter'
): string[] {
	if (id === 'send-alternate' && sendKey === 'mod-enter') {
		return ['⌘⌥↵'];
	}
	const delta = PRESET_DELTAS[preset]?.[id];
	if (delta !== undefined) return [...delta];
	return [...(SHORTCUT_BY_ID.get(id)?.combos ?? [])];
}

/** Platform check (safe in SSR/Node). */
export function isApplePlatform(): boolean {
	if (typeof navigator === 'undefined') return false;
	const uaDataPlatform = (navigator as Navigator & { userAgentData?: { platform?: string } })
		.userAgentData?.platform;
	const platform = (uaDataPlatform || navigator.platform || navigator.userAgent || '').toLowerCase();
	return /mac|iphone|ipad|ipod/.test(platform);
}

/** The keys of a single press, one cap each: "⌘⇧B" -> ['⌘','⇧','B'] or ['Ctrl','Shift','B']. */
export function shortcutKeys(combo: string, apple = isApplePlatform()): string[] {
	const rest = combo.replace(/[⌃⌘⌥⇧]/g, '');
	const mods = ['⌃', '⌘', '⌥', '⇧'].filter((mod) => combo.includes(mod));
	const names: Record<string, string> = { '⌃': 'Ctrl', '⌘': 'Ctrl', '⌥': 'Alt', '⇧': 'Shift' };
	const outMods: string[] = [];
	for (const m of mods) {
		const rendered = apple ? m : names[m];
		if (!outMods.includes(rendered)) outMods.push(rendered);
	}
	const label = rest === '↵' && !apple ? 'Enter' : rest;
	return [...outMods, ...(label ? [label] : [])];
}

/** Formats a canonical shortcut string (single press or space-separated chord) for the active OS. */
export function formatShortcut(combo: string, apple = isApplePlatform()): string {
	if (!combo) return '';
	if (combo.includes(' ')) {
		return combo
			.split(' ')
			.filter(Boolean)
			.map((press) => (apple ? press : shortcutKeys(press, false).join('+')))
			.join(' ');
	}
	return apple ? combo : shortcutKeys(combo, false).join('+');
}

/**
 * A combo short enough to sit inside a control: "⌘↵" on a Mac, "Ctrl+↵" elsewhere.
 * Enter keeps its glyph on every keyboard.
 */
export function formatShortcutCompact(combo: string, apple = isApplePlatform()): string {
	if (!combo) return '';
	if (apple) return combo;
	return combo
		.split(' ')
		.filter(Boolean)
		.map((press) =>
			shortcutKeys(press, false)
				.map((key) => (key === 'Enter' ? '↵' : key))
				.join('+')
		)
		.join(' ');
}

/** The caps of a combo: one list for each press. */
export function comboPresses(combo: string, apple = isApplePlatform()): string[][] {
	return combo
		.split(' ')
		.filter(Boolean)
		.map((press) => shortcutKeys(press, apple));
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
		...comboPresses(c, true).map((p) => p.join('+')),
		...(c.includes('⌘') ? ['cmd', 'command', 'ctrl'] : []),
		...(c.includes('⌃') ? ['ctrl', 'control'] : []),
		...(c.includes('⌥') ? ['opt', 'option', 'alt'] : []),
		...(c.includes('↵') ? ['enter', 'return'] : [])
	]);
	const hay = [...texts, ...keys].filter(Boolean).join('\n').toLowerCase();
	return words.every((w) => hay.includes(w));
}

export interface ParsedPress {
	/** Physical Control required on all platforms. */
	ctrl: boolean;
	/** Mod: Cmd on macOS, Ctrl on Linux/Windows. */
	mod: boolean;
	alt: boolean;
	shift: boolean;
	/** Canonical key label (e.g. 'K', '↵', 'Tab', 'Esc', '↑', '/', '[', '+', '0', 'F3'). */
	key: string;
}

/** Parse one press token like "⌘⇧B", "⌃O", "Esc", "⇧Tab", "⌘↵". */
export function parsePress(press: string): ParsedPress | null {
	const trimmed = press.trim();
	if (!trimmed) return null;
	const ctrl = trimmed.includes('⌃');
	const mod = trimmed.includes('⌘');
	const alt = trimmed.includes('⌥');
	const shift = trimmed.includes('⇧');
	const key = trimmed.replace(/[⌃⌘⌥⇧]/g, '');
	if (!key) return null;
	return { ctrl, mod, alt, shift, key };
}

/** Parse a full combo (1 or 2 presses separated by a space). */
export function parseCombo(combo: string): ParsedPress[] {
	return combo
		.trim()
		.split(/\s+/)
		.filter(Boolean)
		.map((part) => parsePress(part))
		.filter((p): p is ParsedPress => p !== null);
}

/** Format a ParsedPress back to canonical string ("⌃⌘⌥⇧<key>"). */
export function serializePress(p: ParsedPress): string {
	return `${p.ctrl ? '⌃' : ''}${p.mod ? '⌘' : ''}${p.alt ? '⌥' : ''}${p.shift ? '⇧' : ''}${p.key}`;
}

const KEY_FROM_EVENT: Record<string, string> = {
	Enter: '↵',
	Escape: 'Esc',
	Tab: 'Tab',
	Backspace: '⌫',
	Delete: 'Del',
	ArrowUp: '↑',
	ArrowDown: '↓',
	ArrowLeft: '←',
	ArrowRight: '→',
	' ': 'Space'
};

const CODE_TO_KEY: Record<string, string> = {
	Backquote: '`',
	Minus: '-',
	Equal: '=',
	BracketLeft: '[',
	BracketRight: ']',
	Backslash: '\\',
	Semicolon: ';',
	Quote: "'",
	Comma: ',',
	Period: '.',
	Slash: '/'
};

const MODIFIER_ONLY_KEYS = new Set(['Meta', 'Control', 'Alt', 'Shift', 'OS', 'CapsLock', 'Dead']);

/**
 * Converts a live KeyboardEvent into a canonical Repose combo string for the
 * key recorder. Returns null when only modifier keys are held.
 */
export function eventToCombo(e: KeyboardEvent, apple = isApplePlatform()): string | null {
	if (MODIFIER_ONLY_KEYS.has(e.key)) return null;
	let key = KEY_FROM_EVENT[e.key];
	if (!key) {
		if (/^F([1-9]|1[0-2])$/.test(e.key)) {
			key = e.key;
		} else if (/^Key([A-Z])$/.test(e.code)) {
			key = e.code.slice(3);
		} else if (/^Digit([0-9])$/.test(e.code)) {
			key = e.code.slice(5);
		} else if (e.code === 'Equal' && e.shiftKey) {
			key = '+';
		} else if (CODE_TO_KEY[e.code]) {
			key = CODE_TO_KEY[e.code];
		} else if (e.key.length === 1) {
			key = e.key.toUpperCase();
		} else {
			return null;
		}
	}

	// On macOS, metaKey is ⌘ (mod) and ctrlKey is ⌃.
	// On Linux/Windows, ctrlKey is ⌘ (mod); metaKey is ignored unless alone.
	const mod = apple ? e.metaKey : e.ctrlKey;
	const ctrl = apple ? e.ctrlKey : false;
	const alt = e.altKey;
	// '?' already implies Shift on US layouts; don't emit '⇧?'
	const shift = e.key === '?' && !mod && !ctrl && !alt ? false : e.shiftKey;
	if (e.key === '?' && !mod && !ctrl && !alt) {
		key = '?';
	}

	return serializePress({ ctrl, mod, alt, shift, key });
}

function keyMatchesEvent(e: KeyboardEvent, canonicalKey: string, shiftExpected: boolean): boolean {
	const evKey = e.key;
	const evCode = e.code;

	switch (canonicalKey) {
		case '↵':
			return evKey === 'Enter' || evCode === 'Enter' || evCode === 'NumpadEnter';
		case 'Esc':
			return evKey === 'Escape' || evCode === 'Escape';
		case 'Tab':
			return evKey === 'Tab' || evCode === 'Tab';
		case '⌫':
			return evKey === 'Backspace' || evCode === 'Backspace';
		case 'Del':
			return evKey === 'Delete' || evCode === 'Delete';
		case 'Space':
			return evKey === ' ' || evCode === 'Space';
		case '↑':
			return evKey === 'ArrowUp' || evCode === 'ArrowUp';
		case '↓':
			return evKey === 'ArrowDown' || evCode === 'ArrowDown';
		case '←':
			return evKey === 'ArrowLeft' || evCode === 'ArrowLeft';
		case '→':
			return evKey === 'ArrowRight' || evCode === 'ArrowRight';
		case '+':
			return evKey === '+' || evCode === 'Equal' || evCode === 'NumpadAdd';
		case '=':
			return evKey === '=' || (!shiftExpected && evCode === 'Equal');
		case '-':
			return evKey === '-' || evKey === '_' || evCode === 'Minus' || evCode === 'NumpadSubtract';
		case '/':
			// Some layouts have "-" on physical Slash key (browser zoom); guard against it.
			return evKey === '/' || (evCode === 'Slash' && evKey !== '-');
		case '?':
			return evKey === '?';
		case '\\':
			return evKey === '\\' || evKey === '|' || evCode === 'Backslash';
		case '[':
			return evKey === '[' || evKey === '{' || evCode === 'BracketLeft';
		case ']':
			return evKey === ']' || evKey === '}' || evCode === 'BracketRight';
		case ';':
			return evKey === ';' || evKey === ':' || evCode === 'Semicolon';
		case '`':
			return evKey === '`' || evKey === '~' || evCode === 'Backquote';
		case ',':
			return evKey === ',' || evKey === '<' || evCode === 'Comma';
		case '.':
			return evKey === '.' || evKey === '>' || evCode === 'Period';
		case "'":
			return evKey === "'" || evKey === '"' || evCode === 'Quote';
		default:
			if (/^[A-Z]$/.test(canonicalKey)) {
				return evCode === `Key${canonicalKey}` || evKey.toUpperCase() === canonicalKey;
			}
			if (/^[0-9]$/.test(canonicalKey)) {
				return evCode === `Digit${canonicalKey}` || evKey === canonicalKey;
			}
			if (/^F([1-9]|1[0-2])$/.test(canonicalKey)) {
				return evKey === canonicalKey || evCode === canonicalKey;
			}
			return evKey.toLowerCase() === canonicalKey.toLowerCase();
	}
}

/**
 * Tests whether a KeyboardEvent matches a single canonical press (e.g. "⌘⇧B", "⌃O", "⌥↑", "?").
 * In browsers/jsdom tests, either metaKey or ctrlKey satisfies `⌘` (mod) so tests dispatching
 * ctrlKey on macOS or metaKey on Linux stay consistent with existing Workspace bindings, while
 * `⌃` strictly requires `e.ctrlKey && !e.metaKey`.
 */
export function matchesPress(
	e: KeyboardEvent,
	press: string | ParsedPress,
	apple = isApplePlatform()
): boolean {
	const parsed = typeof press === 'string' ? parsePress(press) : press;
	if (!parsed) return false;

	if (parsed.key === '?' && !parsed.mod && !parsed.ctrl && !parsed.alt) {
		return e.key === '?' && !e.metaKey && !e.ctrlKey && !e.altKey;
	}

	if (parsed.ctrl && parsed.mod) {
		if (!e.ctrlKey || !e.metaKey) return false;
	} else if (parsed.ctrl) {
		if (!e.ctrlKey || e.metaKey) return false;
	} else if (parsed.mod) {
		const modHeld = apple ? e.metaKey || e.ctrlKey : e.ctrlKey || e.metaKey;
		if (!modHeld) return false;
		// When both ctrl and meta are held together, only match explicit ⌃⌘ bindings.
		if (e.ctrlKey && e.metaKey) return false;
	} else {
		if (e.metaKey || e.ctrlKey) return false;
	}

	if (Boolean(e.altKey) !== parsed.alt) return false;
	if (Boolean(e.shiftKey) !== parsed.shift) return false;

	return keyMatchesEvent(e, parsed.key, parsed.shift);
}

/** Normalize a combo key for cross-platform conflict comparison. */
export function conflictKey(combo: string, apple = isApplePlatform()): string {
	return comboPresses(combo, apple)
		.map((caps) => caps.join('+').toLowerCase())
		.join(' ');
}

/**
 * Browser-reserved shortcuts that cannot be intercepted in a regular web tab
 * (they still work inside Repose Desktop / Electron).
 */
const BROWSER_RESERVED_WEB: ReadonlyMap<string, string> = new Map([
	['⌘W', 'You close the browser tab with these keys, except in Repose Desktop.'],
	['⌘T', 'You open a browser tab with these keys, except in Repose Desktop.'],
	['⌘N', 'You open a browser window with these keys, except in Repose Desktop.'],
	['⌘Q', 'You quit the browser with these keys.'],
	['⌘R', 'You reload the page with these keys.'],
	['⌘L', "You jump to the browser's address bar with these keys."]
]);

export function browserReservedWarning(combo: string): string | null {
	return BROWSER_RESERVED_WEB.get(combo) ?? null;
}

/** True when two scopes can fire at the same time (so sharing a combo is a real conflict). */
export function scopesOverlap(a: ShortcutScope, b: ShortcutScope): boolean {
	if (a === b) return true;
	if (a === 'global' || b === 'global') {
		// Global non-editable shortcuts (e.g. ⌥↑ Needs You) don't collide with composer-only ⌥↑.
		return false;
	}
	return false;
}
