import { describe, expect, it } from 'vitest';
import { exportKeybindingsJson, importKeybindingsJson, parseExternalCombo } from './shortcutImport';

describe('parseExternalCombo', () => {
	it('translates T3 Code, Orca, and Claude Code notations to canonical Repose combos', () => {
		expect(parseExternalCombo('mod+shift+m')).toBe('⌘⇧M');
		expect(parseExternalCombo('Mod+Enter')).toBe('⌘↵');
		expect(parseExternalCombo('Mod+BracketLeft')).toBe('⌘[');
		expect(parseExternalCombo('ctrl+o')).toBe('⌃O');
		expect(parseExternalCombo('shift+tab')).toBe('⇧Tab');
		expect(parseExternalCombo('mod+alt+arrowleft')).toBe('⌘⌥←');
		expect(parseExternalCombo('escape escape')).toBe('Esc Esc');
		expect(parseExternalCombo('mod+shift++')).toBe('⌘⇧+');
		expect(parseExternalCombo('⌘⇧B')).toBe('⌘⇧B');
	});

	it('returns null for empty or unknown tokens', () => {
		expect(parseExternalCombo('')).toBeNull();
		expect(parseExternalCombo('mod+notarealkey')).toBeNull();
	});
});

describe('importKeybindingsJson', () => {
	it('auto-detects and imports T3 Code keybindings.json (including comments and unbind)', () => {
		const raw = `[
			// User customized terminal and sidebar
			{ "key": "mod+g", "command": "terminal.toggle" },
			{ "key": "mod+shift+m", "command": "modelPicker.toggle" },
			{ "key": "", "command": "sidebar.toggle" },
			{ "key": "mod+u", "command": "usage.open" },
		]`;
		const res = importKeybindingsJson(raw);
		expect(res.ok).toBe(true);
		expect(res.format).toBe('t3code');
		expect(res.suggestedPreset).toBe('t3code');
		expect(res.overrides).toEqual({
			terminal: ['⌘G'],
			'model-picker': ['⌘⇧M'],
			sidebar: []
		});
		expect(res.unmappedCommands).toEqual(['usage.open']);
	});

	it('auto-detects and imports Orca keybindings.json with platform overrides', () => {
		const raw = JSON.stringify({
			version: 1,
			keybindings: {
				'sidebar.left.toggle': ['Mod+B'],
				'worktree.palette': ['Mod+K'],
				'workspace.delete': ['Mod+Shift+Backspace']
			},
			platforms: {
				darwin: {
					'floatingTerminal.toggle': ['Mod+Alt+A']
				},
				linux: {
					'floatingTerminal.toggle': ['Alt+T']
				}
			}
		});
		const mac = importKeybindingsJson(raw, 'darwin');
		expect(mac.ok).toBe(true);
		expect(mac.format).toBe('orca');
		expect(mac.suggestedPreset).toBe('orca');
		expect(mac.overrides.sidebar).toEqual(['⌘B']);
		expect(mac.overrides.terminal).toEqual(['⌘⌥A']);
		expect(mac.unmappedCommands).toContain('workspace.delete');

		const linux = importKeybindingsJson(raw, 'linux');
		expect(linux.overrides.terminal).toEqual(['⌥T']);
	});

	it('auto-detects and imports Claude Code keybindings.json', () => {
		const raw = JSON.stringify({
			bindings: [
				{
					context: 'Chat',
					bindings: {
						'shift+tab': 'chat:cycleMode',
						'ctrl+s': 'chat:stash',
						'ctrl+o': 'app:toggleTranscript',
						'mod+enter': 'chat:queueNext',
						'ctrl+x': 'chat:externalEditor'
					}
				}
			]
		});
		const res = importKeybindingsJson(raw);
		expect(res.ok).toBe(true);
		expect(res.format).toBe('claude');
		expect(res.suggestedPreset).toBe('claude');
		expect(res.overrides['cycle-mode']).toEqual(['⇧Tab']);
		expect(res.overrides['stash-draft']).toEqual(['⌃S']);
		expect(res.overrides['toggle-thinking']).toEqual(['⌃O']);
		expect(res.overrides['send-alternate']).toEqual(['⌘↵']);
		expect(res.unmappedCommands).toContain('chat:externalEditor');
	});

	it('round-trips Repose export JSON', () => {
		const exported = exportKeybindingsJson({
			preset: 'orca',
			default_follow_up: 'queue',
			send_key: 'mod-enter',
			overrides: {
				palette: ['⌘⇧P'],
				sidebar: []
			}
		});
		const res = importKeybindingsJson(exported);
		expect(res.ok).toBe(true);
		expect(res.format).toBe('repose');
		expect(res.suggestedPreset).toBe('orca');
		expect(res.defaultFollowUp).toBe('queue');
		expect(res.sendKey).toBe('mod-enter');
		expect(res.overrides).toEqual({
			palette: ['⌘⇧P'],
			sidebar: []
		});
	});

	it('reports clear errors on empty or invalid JSON', () => {
		expect(importKeybindingsJson('').ok).toBe(false);
		expect(importKeybindingsJson('{bad json').ok).toBe(false);
		expect(importKeybindingsJson('{"unrelated": 1}').ok).toBe(false);
	});
});
