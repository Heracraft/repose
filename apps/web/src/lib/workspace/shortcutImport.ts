// Auto-detecting keybindings importer & exporter for Claude Code
// (~/.claude/keybindings.json), T3 Code (~/.t3/userdata/keybindings.json),
// Orca (~/.orca/keybindings.json), and Repose JSON (DECISIONS I-2815).

import {
	parseCombo,
	serializePress,
	SHORTCUT_BY_ID,
	type ParsedPress,
	type ShortcutId
} from './shortcutCatalog';
import type {
	ComposerSendKey,
	FollowUpDefault,
	KeymapPresetId,
	SyncedShortcutsPrefs
} from './workspaceStateSync';

export type ImportSourceFormat = 'repose' | 'claude' | 't3code' | 'orca';

export interface ImportedBinding {
	id: ShortcutId;
	sourceCommand: string;
	combos: string[];
}

export interface ShortcutImportResult {
	ok: boolean;
	error?: string;
	format?: ImportSourceFormat;
	suggestedPreset?: KeymapPresetId;
	defaultFollowUp?: FollowUpDefault;
	sendKey?: ComposerSendKey;
	mapped: ImportedBinding[];
	overrides: Record<string, string[]>;
	unmappedCommands: string[];
}

const TOKEN_KEY_ALIASES: Record<string, string> = {
	enter: '↵',
	return: '↵',
	esc: 'Esc',
	escape: 'Esc',
	tab: 'Tab',
	backspace: '⌫',
	del: 'Del',
	delete: 'Del',
	space: 'Space',
	up: '↑',
	arrowup: '↑',
	down: '↓',
	arrowdown: '↓',
	left: '←',
	arrowleft: '←',
	right: '→',
	arrowright: '→',
	bracketleft: '[',
	bracketright: ']',
	backslash: '\\',
	slash: '/',
	semicolon: ';',
	backquote: '`',
	comma: ',',
	period: '.',
	quote: "'",
	equal: '=',
	plus: '+',
	minus: '-',
	numpadadd: '+',
	numpadsubtract: '-'
};

/**
 * Translates external shortcut notation ("mod+shift+m", "Cmd+Enter", "ctrl+o",
 * "Mod+BracketLeft", "shift+tab", "escape escape", or already-canonical "⌘⇧M")
 * into Repose canonical format. Returns null if unparseable.
 */
export function parseExternalCombo(raw: string): string | null {
	const trimmed = raw.trim();
	if (!trimmed) return null;
	// Already canonical?
	if (/[⌘⌃⌥⇧↵↑↓←→]/.test(trimmed) && !trimmed.includes('+')) {
		const parsed = parseCombo(trimmed);
		return parsed.length > 0 ? parsed.map(serializePress).join(' ') : null;
	}

	const presses = trimmed.split(/\s+/).filter(Boolean);
	if (presses.length === 0 || presses.length > 2) return null;

	const out: string[] = [];
	for (const press of presses) {
		// Split on '+' while preserving literal '+' key (e.g. "mod++" or "mod+shift++").
		const tokens: string[] = [];
		let cur = '';
		for (let i = 0; i < press.length; i += 1) {
			const ch = press[i];
			if (ch === '+' && cur.length > 0) {
				tokens.push(cur);
				cur = '';
			} else {
				cur += ch;
			}
		}
		if (cur.length > 0) tokens.push(cur);

		let ctrl = false;
		let mod = false;
		let alt = false;
		let shift = false;
		let key: string | null = null;

		for (const rawTok of tokens) {
			const tok = rawTok.trim().toLowerCase();
			if (!tok) continue;
			if (tok === 'mod' || tok === 'cmd' || tok === 'command' || tok === 'meta' || tok === 'cmdorctrl') {
				mod = true;
			} else if (tok === 'ctrl' || tok === 'control') {
				ctrl = true;
			} else if (tok === 'alt' || tok === 'opt' || tok === 'option') {
				alt = true;
			} else if (tok === 'shift') {
				shift = true;
			} else if (TOKEN_KEY_ALIASES[tok]) {
				key = TOKEN_KEY_ALIASES[tok];
			} else if (/^f([1-9]|1[0-2])$/.test(tok)) {
				key = tok.toUpperCase();
			} else if (rawTok.length === 1) {
				key = rawTok.toUpperCase();
			} else {
				return null;
			}
		}
		if (!key) return null;
		const parsed: ParsedPress = { ctrl, mod, alt, shift, key };
		out.push(serializePress(parsed));
	}
	return out.join(' ');
}

const CLAUDE_COMMAND_MAP: Record<string, ShortcutId> = {
	'chat:cycleMode': 'cycle-mode',
	'chat:cyclePermissionMode': 'cycle-mode',
	'chat:modelPicker': 'model-picker',
	'chat:switchModel': 'model-picker',
	'chat:thinkingToggle': 'toggle-thinking',
	'app:toggleTranscript': 'toggle-thinking',
	'chat:stash': 'stash-draft',
	'chat:cancel': 'stop',
	'app:interrupt': 'stop',
	'chat:queueSendNow': 'steer-queued',
	'chat:sendAlternate': 'send-alternate',
	'chat:queueNext': 'send-alternate',
	'chat:recallQueued': 'recall',
	'chat:sideChat': 'aside',
	'app:toggleTerminal': 'terminal',
	'app:toggleDiff': 'diff',
	'app:togglePreview': 'preview',
	'app:toggleSidebar': 'sidebar',
	'app:newSession': 'new-thread',
	'app:nextSession': 'thread-next',
	'app:previousSession': 'thread-prev',
	'app:shortcuts': 'shortcuts',
	'help:shortcuts': 'shortcuts'
};

const T3_COMMAND_MAP: Record<string, ShortcutId> = {
	'sidebar.toggle': 'sidebar',
	'terminal.toggle': 'terminal',
	'diff.toggle': 'diff',
	'preview.toggle': 'preview',
	'filePicker.toggle': 'files',
	'commandPalette.toggle': 'palette',
	'projectSearch.toggle': 'search-all',
	'chat.find': 'find',
	'chat.new': 'new-thread',
	'navigation.back': 'thread-back',
	'navigation.forward': 'thread-forward',
	'thread.previous': 'thread-prev',
	'thread.next': 'thread-next',
	'thread.settle': 'settle-thread',
	'thread.pin': 'pin-thread',
	'thread.stop': 'stop',
	'thread.steerQueuedMessage': 'steer-queued',
	'thread.editQueuedMessage': 'recall',
	'composer.sendAlternate': 'send-alternate',
	'composer.stash': 'stash-draft',
	'composer.mode': 'cycle-mode',
	'composer.effort': 'effort',
	'modelPicker.toggle': 'model-picker',
	'rightPanel.toggleMaximized': 'inspector-expand'
};

const ORCA_COMMAND_MAP: Record<string, ShortcutId> = {
	'worktree.palette': 'palette',
	'worktree.quickOpen': 'files',
	'sidebar.left.toggle': 'sidebar',
	'sidebar.search.toggle': 'search-all',
	'sidebar.sourceControl.toggle': 'diff',
	'sidebar.ports.toggle': 'machine',
	'floatingTerminal.toggle': 'terminal',
	'tab.newBrowser': 'preview',
	'workspace.create': 'new-thread',
	'worktree.navigateUp': 'thread-prev',
	'worktree.navigateDown': 'thread-next',
	'worktree.history.back': 'thread-back',
	'worktree.history.forward': 'thread-forward',
	'chat.find': 'find',
	'zoom.in': 'text-larger',
	'zoom.out': 'text-smaller',
	'zoom.reset': 'text-reset'
};

function pushOverride(
	byId: Map<ShortcutId, { sourceCommand: string; combos: string[] }>,
	id: ShortcutId,
	sourceCommand: string,
	combo: string | null,
	explicitUnbind = false
): void {
	const existing = byId.get(id);
	if (explicitUnbind) {
		byId.set(id, { sourceCommand, combos: [] });
		return;
	}
	if (!combo) return;
	if (!existing) {
		byId.set(id, { sourceCommand, combos: [combo] });
		return;
	}
	if (!existing.combos.includes(combo) && existing.combos.length < 4) {
		existing.combos.push(combo);
	}
}

function finalizeImport(
	format: ImportSourceFormat,
	suggestedPreset: KeymapPresetId,
	byId: Map<ShortcutId, { sourceCommand: string; combos: string[] }>,
	unmappedCommands: string[],
	extra?: { defaultFollowUp?: FollowUpDefault; sendKey?: ComposerSendKey }
): ShortcutImportResult {
	const mapped: ImportedBinding[] = [];
	const overrides: Record<string, string[]> = {};
	for (const [id, info] of byId.entries()) {
		mapped.push({ id, sourceCommand: info.sourceCommand, combos: [...info.combos] });
		overrides[id] = [...info.combos];
	}
	return {
		ok: true,
		format,
		suggestedPreset,
		...(extra?.defaultFollowUp ? { defaultFollowUp: extra.defaultFollowUp } : {}),
		...(extra?.sendKey ? { sendKey: extra.sendKey } : {}),
		mapped,
		overrides,
		unmappedCommands: Array.from(new Set(unmappedCommands))
	};
}

/**
 * Strips single-line // comments and trailing commas so JSONC keybinding files
 * from T3 Code, Claude Code, or VS Code-style configs parse cleanly.
 */
function parseLenientJson(raw: string): unknown {
	const stripped = raw
		.replace(/^\uFEFF/, '')
		.replace(/(^|[^:\\])\/\/.*$/gm, '$1')
		.replace(/,\s*([}\]])/g, '$1');
	return JSON.parse(stripped);
}

export function importKeybindingsJson(
	rawText: string,
	platform: 'darwin' | 'linux' | 'win32' = 'darwin'
): ShortcutImportResult {
	const text = rawText.trim();
	if (!text) {
		return { ok: false, error: 'Paste JSON or pick a keybindings file first.', mapped: [], overrides: {}, unmappedCommands: [] };
	}

	let parsed: unknown;
	try {
		parsed = parseLenientJson(text);
	} catch {
		return { ok: false, error: 'That JSON has a syntax error. Check the file and try again.', mapped: [], overrides: {}, unmappedCommands: [] };
	}

	const byId = new Map<ShortcutId, { sourceCommand: string; combos: string[] }>();
	const unmapped: string[] = [];

	// 1. T3 Code format: Array<{ key: string, command: string, when?: string }>
	if (Array.isArray(parsed)) {
		for (const item of parsed) {
			if (!item || typeof item !== 'object') continue;
			const rec = item as Record<string, unknown>;
			const cmd = typeof rec.command === 'string' ? rec.command.trim() : '';
			const key = typeof rec.key === 'string' ? rec.key.trim() : '';
			if (!cmd) continue;
			const targetId = T3_COMMAND_MAP[cmd] ?? (SHORTCUT_BY_ID.has(cmd as ShortcutId) ? (cmd as ShortcutId) : undefined);
			if (!targetId) {
				unmapped.push(cmd);
				continue;
			}
			if (key === '') {
				pushOverride(byId, targetId, cmd, null, true);
			} else {
				pushOverride(byId, targetId, cmd, parseExternalCombo(key));
			}
		}
		return finalizeImport('t3code', 't3code', byId, unmapped);
	}

	if (!parsed || typeof parsed !== 'object') {
		return { ok: false, error: 'Expected a JSON object or array of keybinding rules.', mapped: [], overrides: {}, unmappedCommands: [] };
	}

	const obj = parsed as Record<string, unknown>;

	// 2. Repose export format: { version: 1, preset, overrides, default_follow_up?, send_key? }
	if (
		typeof obj.preset === 'string' ||
		(obj.overrides && typeof obj.overrides === 'object' && !Array.isArray(obj.overrides))
	) {
		const rawPreset = typeof obj.preset === 'string' ? obj.preset.trim() : 'claude';
		const preset: KeymapPresetId =
			rawPreset === 't3code' || rawPreset === 'orca' || rawPreset === 'repose' ? rawPreset : 'claude';
		const defaultFollowUp: FollowUpDefault | undefined =
			obj.default_follow_up === 'queue' ? 'queue' : obj.default_follow_up === 'steer' ? 'steer' : undefined;
		const sendKey: ComposerSendKey | undefined =
			obj.send_key === 'mod-enter' ? 'mod-enter' : obj.send_key === 'enter' ? 'enter' : undefined;
		const rawOv = (obj.overrides ?? {}) as Record<string, unknown>;
		for (const [k, v] of Object.entries(rawOv)) {
			if (!SHORTCUT_BY_ID.has(k as ShortcutId)) {
				unmapped.push(k);
				continue;
			}
			const id = k as ShortcutId;
			if (Array.isArray(v)) {
				if (v.length === 0) {
					pushOverride(byId, id, k, null, true);
				} else {
					for (const item of v) {
						if (typeof item === 'string') {
							pushOverride(byId, id, k, parseExternalCombo(item));
						}
					}
				}
			}
		}
		return finalizeImport('repose', preset, byId, unmapped, { defaultFollowUp, sendKey });
	}

	// 3. Orca format: { version: 1, keybindings: { actionId: string[] }, platforms?: { darwin, linux, win32 } }
	if (
		(obj.keybindings && typeof obj.keybindings === 'object' && !Array.isArray(obj.keybindings)) ||
		(obj.platforms && typeof obj.platforms === 'object' && !Array.isArray(obj.platforms))
	) {
		const merged: Record<string, unknown> = {
			...((obj.keybindings as Record<string, unknown>) ?? {})
		};
		const platforms = obj.platforms as Record<string, unknown> | undefined;
		if (platforms && platforms[platform] && typeof platforms[platform] === 'object') {
			Object.assign(merged, platforms[platform] as Record<string, unknown>);
		}
		for (const [cmd, rawList] of Object.entries(merged)) {
			const targetId = ORCA_COMMAND_MAP[cmd] ?? (SHORTCUT_BY_ID.has(cmd as ShortcutId) ? (cmd as ShortcutId) : undefined);
			if (!targetId) {
				unmapped.push(cmd);
				continue;
			}
			if (Array.isArray(rawList)) {
				if (rawList.length === 0) {
					pushOverride(byId, targetId, cmd, null, true);
				} else {
					for (const item of rawList) {
						if (typeof item === 'string') {
							pushOverride(byId, targetId, cmd, parseExternalCombo(item));
						}
					}
				}
			}
		}
		return finalizeImport('orca', 'orca', byId, unmapped);
	}

	// 4. Claude Code format: { bindings: [{ context: "Chat", bindings: { "shift+tab": "chat:cycleMode" } }] }
	if (Array.isArray(obj.bindings)) {
		for (const block of obj.bindings) {
			if (!block || typeof block !== 'object') continue;
			const rec = block as Record<string, unknown>;
			const map = rec.bindings;
			if (!map || typeof map !== 'object' || Array.isArray(map)) continue;
			for (const [rawKey, rawCmd] of Object.entries(map as Record<string, unknown>)) {
				if (rawCmd === null) continue;
				if (typeof rawCmd !== 'string') continue;
				const cmd = rawCmd.trim();
				const targetId = CLAUDE_COMMAND_MAP[cmd] ?? (SHORTCUT_BY_ID.has(cmd as ShortcutId) ? (cmd as ShortcutId) : undefined);
				if (!targetId) {
					unmapped.push(cmd);
					continue;
				}
				pushOverride(byId, targetId, cmd, parseExternalCombo(rawKey));
			}
		}
		return finalizeImport('claude', 'claude', byId, unmapped);
	}

	return {
		ok: false,
		error: 'Repose does not recognize that format. Import a Claude Code, T3 Code, Orca, or Repose JSON file.',
		mapped: [],
		overrides: {},
		unmappedCommands: []
	};
}

export function exportKeybindingsJson(prefs: SyncedShortcutsPrefs): string {
	const payload = {
		version: 1,
		preset: prefs.preset,
		default_follow_up: prefs.default_follow_up ?? 'steer',
		send_key: prefs.send_key ?? 'enter',
		overrides: prefs.overrides ?? {}
	};
	return `${JSON.stringify(payload, null, 2)}\n`;
}
