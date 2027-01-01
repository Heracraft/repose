import { beforeEach, describe, expect, it } from 'vitest';
import {
	conflictKey,
	eventToCombo,
	KEYMAP_PRESETS,
	presetCombosFor,
	scopesOverlap,
	SHORTCUTS
} from './shortcutCatalog';
import { importKeybindingsJson } from './shortcutImport';
import { shortcutPrefs } from './shortcutPrefs.svelte';

beforeEach(() => {
	shortcutPrefs._resetForTest();
});

describe('preset integrity', () => {
	for (const preset of KEYMAP_PRESETS) {
		for (const apple of [true, false]) {
			it(`has zero conflicting bindings in ${preset.id} preset (${apple ? 'macOS' : 'Linux/Win'})`, () => {
				const collisions: string[] = [];
				for (let i = 0; i < SHORTCUTS.length; i += 1) {
					const a = SHORTCUTS[i];
					const aCombos = presetCombosFor(preset.id, a.id, 'enter');
					for (let j = i + 1; j < SHORTCUTS.length; j += 1) {
						const b = SHORTCUTS[j];
						if (!scopesOverlap(a.scope, b.scope)) continue;
						const bCombos = presetCombosFor(preset.id, b.id, 'enter');
						for (const ac of aCombos) {
							for (const bc of bCombos) {
								if (conflictKey(ac, apple) === conflictKey(bc, apple)) {
									collisions.push(`${a.id} (${ac}) vs ${b.id} (${bc})`);
								}
							}
						}
					}
				}
				expect(collisions).toEqual([]);
			});
		}
	}
});

describe('shortcutPrefs', () => {
	it('defaults to Repose keymap with Cmd+Enter for Send next', () => {
		expect(shortcutPrefs.preset).toBe('repose');
		expect(shortcutPrefs.defaultFollowUp).toBe('steer');
		expect(shortcutPrefs.sendKey).toBe('enter');
		expect(shortcutPrefs.combosFor('send-alternate')).toEqual(['⌘↵']);
		expect(shortcutPrefs.combosFor('cycle-mode')).toEqual(['⇧Tab']);
		expect(shortcutPrefs.combosFor('diff')).toEqual(['⌘⇧D']);
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘J', '⌃`']);
		expect(shortcutPrefs.combosFor('open-settings')).toEqual(['⌘,']);
	});

	it('shifts send-alternate to Cmd+Alt+Enter when sendKey switches to mod-enter', () => {
		shortcutPrefs.setSendKey('mod-enter');
		expect(shortcutPrefs.combosFor('send-alternate')).toEqual(['⌘⌥↵']);
	});

	it('imports starter keymaps as visible overrides and finds commands by recorded combo', () => {
		const changed = shortcutPrefs.importStarter('t3code');
		expect(changed).toBeGreaterThan(0);
		expect(shortcutPrefs.preset).toBe('repose');
		expect(shortcutPrefs.combosFor('diff')).toEqual(['⌘D']);
		expect(shortcutPrefs.combosFor('sidebar')).toEqual(['⌘B', '[']);
		expect(shortcutPrefs.combosFor('thread-back')).toEqual(['⌘[']);
		expect(shortcutPrefs.findByCombo('⌘D').map((e) => e.id)).toContain('diff');

		const conflicts = shortcutPrefs.conflictsFor('diff', '⌘K');
		expect(conflicts.map((c) => c.id)).toEqual(['palette']);

		shortcutPrefs.assignCombo('diff', '⌘K', { stealConflicts: true });
		expect(shortcutPrefs.combosFor('diff')).toEqual(['⌘K']);
		expect(shortcutPrefs.combosFor('palette')).toEqual([]);
	});

	it('applies imported T3 Code keybindings onto Repose and resets cleanly', () => {
		const res = importKeybindingsJson(
			JSON.stringify([{ key: 'mod+shift+x', command: 'terminal.toggle' }])
		);
		shortcutPrefs.applyImport(res);
		expect(shortcutPrefs.preset).toBe('repose');
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘⇧X']);
		expect(shortcutPrefs.customizedCount).toBe(1);

		shortcutPrefs.resetAction('terminal');
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘J', '⌃`']);
		expect(shortcutPrefs.customizedCount).toBe(0);
	});

	it('exports undefined for pure default state and round-trips synced state', () => {
		expect(shortcutPrefs.exportSynced()).toBeUndefined();
		shortcutPrefs.setPreset('orca');
		shortcutPrefs.setDefaultFollowUp('queue');
		shortcutPrefs.setOverride('palette', ['⌘⇧K']);
		const exported = shortcutPrefs.exportSynced();
		expect(exported).toBeDefined();
		expect(exported?.preset).toBe('orca');
		expect(exported?.default_follow_up).toBe('queue');
		expect(exported?.overrides).toEqual({ palette: ['⌘⇧K'] });

		shortcutPrefs._resetForTest();
		expect(shortcutPrefs.preset).toBe('repose');
		shortcutPrefs.applySynced(exported);
		expect(shortcutPrefs.preset).toBe('orca');
		expect(shortcutPrefs.defaultFollowUp).toBe('queue');
		expect(shortcutPrefs.combosFor('palette')).toEqual(['⌘⇧K']);
	});
});

describe('eventToCombo', () => {
	it('records Mac and Linux/Windows key events into canonical combos', () => {
		expect(
			eventToCombo(new KeyboardEvent('keydown', { key: 'Enter', metaKey: true }), true)
		).toBe('⌘↵');
		expect(
			eventToCombo(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true }), false)
		).toBe('⌘↵');
		expect(
			eventToCombo(new KeyboardEvent('keydown', { key: 'o', code: 'KeyO', ctrlKey: true }), true)
		).toBe('⌃O');
		expect(
			eventToCombo(new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true }), true)
		).toBe('⇧Tab');
		expect(eventToCombo(new KeyboardEvent('keydown', { key: 'Meta', metaKey: true }), true)).toBeNull();
	});
});
