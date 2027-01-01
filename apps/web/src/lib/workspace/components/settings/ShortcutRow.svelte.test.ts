// A row of the shortcuts table and its recorder: a press sets the key, a taken
// combo waits for Replace or Keep both, and Unbind, Reset and Escape do what
// they say.
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
	needsModifier,
	shortcutRecording,
	whenTag
} from '$lib/components/shortcuts/shortcutView.svelte';
import { formatShortcutCompact, SHORTCUTS, type ShortcutId } from '$lib/workspace/shortcutCatalog';
import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
import ShortcutRowHarness from './ShortcutRowHarness.test.svelte';

let app: ReturnType<typeof mount>;

const row = (id: ShortcutId) =>
	document.querySelector<HTMLElement>(`li[data-shortcut-id="${id}"]`)!;
const recorder = (id: ShortcutId) =>
	row(id).querySelector<HTMLButtonElement>('[data-testid="shortcut-recorder"]');
const act = (id: ShortcutId, action: string) =>
	row(id).querySelector<HTMLButtonElement>(`[data-action="${action}"]`);

/** Opens a row's recorder as a press on the row does. */
async function record(id: ShortcutId): Promise<HTMLButtonElement> {
	row(id).querySelector<HTMLButtonElement>('.kr-edit')!.click();
	await vi.waitFor(() => expect(recorder(id)).not.toBeNull());
	flushSync();
	return recorder(id)!;
}

/** A key press as a keyboard with Ctrl sends it (jsdom is not a Mac). */
function press(
	at: EventTarget,
	key: string,
	code: string,
	mods: { ctrl?: boolean; shift?: boolean; alt?: boolean } = {}
): KeyboardEvent {
	const e = new KeyboardEvent('keydown', {
		key,
		code,
		ctrlKey: !!mods.ctrl,
		shiftKey: !!mods.shift,
		altKey: !!mods.alt,
		bubbles: true,
		cancelable: true
	});
	at.dispatchEvent(e);
	flushSync();
	return e;
}

beforeEach(() => {
	shortcutPrefs._resetForTest();
	shortcutRecording.stop();
	document.body.innerHTML = '';
	app = mount(ShortcutRowHarness, { target: document.body });
	flushSync();
});
afterEach(() => {
	unmount(app);
	shortcutRecording.stop();
	shortcutPrefs._resetForTest();
});

describe('a row', () => {
	it('says Default until its keys change, then User with its own reset', () => {
		const source = () => row('terminal').querySelector('.kr-source-name')?.textContent;
		const before = source();
		expect(act('terminal', 'row-reset')).toBeNull();

		shortcutPrefs.setOverride('terminal', ['⌘⌥T']);
		flushSync();
		expect(source()).not.toBe(before);

		act('terminal', 'row-reset')!.click();
		flushSync();
		expect(source()).toBe(before);
		expect(shortcutPrefs.customizedCount).toBe(0);
	});

	it('shows no keys for a command a person unbound', () => {
		shortcutPrefs.clearBinding('terminal');
		flushSync();
		expect(row('terminal').querySelectorAll('kbd')).toHaveLength(0);
	});
});

describe('recording a key', () => {
	it('takes a free combo at once', async () => {
		const field = await record('terminal');
		expect(row('terminal').dataset.shortcutRecorder).toBe('true');

		const e = press(field, 'u', 'KeyU', { ctrl: true, alt: true });

		expect(e.defaultPrevented).toBe(true);
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘⌥U']);
		expect(recorder('terminal')).toBeNull();
		expect(row('terminal').dataset.shortcutRecorder).toBeUndefined();
	});

	it('records one row at a time', async () => {
		await record('terminal');
		await record('diff');
		expect(recorder('terminal')).toBeNull();
		expect(recorder('diff')).not.toBeNull();
	});

	it('leaves the key alone on Escape and on Cancel', async () => {
		const before = shortcutPrefs.combosFor('terminal');
		const esc = press(await record('terminal'), 'Escape', 'Escape');
		expect(esc.defaultPrevented).toBe(true);
		expect(recorder('terminal')).toBeNull();

		await record('terminal');
		act('terminal', 'cancel')!.click();
		flushSync();
		expect(recorder('terminal')).toBeNull();
		expect(shortcutPrefs.combosFor('terminal')).toEqual(before);
		expect(shortcutPrefs.customizedCount).toBe(0);
	});

	it('waits on modifiers held alone, and lets bare Tab move on', async () => {
		const field = await record('terminal');
		press(field, 'Control', 'ControlLeft', { ctrl: true });
		expect(recorder('terminal')).not.toBeNull();
		expect(shortcutPrefs.customizedCount).toBe(0);

		const tab = press(field, 'Tab', 'Tab');
		expect(tab.defaultPrevented).toBe(false);
		expect(shortcutPrefs.customizedCount).toBe(0);
	});

	it('refuses Enter, Space and arrows with no modifier', async () => {
		const field = await record('terminal');
		for (const [key, code] of [
			['Enter', 'Enter'],
			[' ', 'Space'],
			['ArrowDown', 'ArrowDown']
		]) {
			press(field, key, code);
		}
		expect(recorder('terminal')).not.toBeNull();
		expect(shortcutPrefs.customizedCount).toBe(0);
		expect(row('terminal').querySelector('[data-state="refused"]')).not.toBeNull();
	});

	it('refuses the send key once Cmd+Enter sends', async () => {
		shortcutPrefs.setSendKey('mod-enter');
		flushSync();
		const field = await record('terminal');
		press(field, 'Enter', 'Enter', { ctrl: true });
		expect(shortcutPrefs.customizedCount).toBe(0);
		expect(row('terminal').querySelector('[data-state="refused"]')).not.toBeNull();
	});
});

describe('a combo another command has', () => {
	it('waits, then Replace takes it from the other command', async () => {
		const field = await record('terminal');
		press(field, 'D', 'KeyD', { ctrl: true, shift: true });

		// Nothing changed yet: the row asks first.
		expect(shortcutPrefs.customizedCount).toBe(0);
		expect(row('terminal').querySelector('[data-state="clash"]')).not.toBeNull();
		await vi.waitFor(() => expect(document.activeElement).toBe(act('terminal', 'replace')));

		act('terminal', 'replace')!.click();
		flushSync();
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘⇧D']);
		expect(shortcutPrefs.combosFor('diff')).toEqual([]);
		expect(recorder('terminal')).toBeNull();
	});

	it('Keep both leaves the other command its key and flags the two rows', async () => {
		const field = await record('terminal');
		press(field, 'D', 'KeyD', { ctrl: true, shift: true });
		act('terminal', 'keep-both')!.click();
		flushSync();

		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘⇧D']);
		expect(shortcutPrefs.combosFor('diff')).toEqual(['⌘⇧D']);
		expect(row('terminal').querySelector('[data-note="shared"]')).not.toBeNull();
		expect(row('diff').querySelector('[data-note="shared"]')).not.toBeNull();
	});

	it('Escape on the question keeps both keys as they were', async () => {
		const field = await record('terminal');
		press(field, 'D', 'KeyD', { ctrl: true, shift: true });
		press(act('terminal', 'replace')!, 'Escape', 'Escape');
		expect(recorder('terminal')).toBeNull();
		expect(shortcutPrefs.customizedCount).toBe(0);
	});
});

describe('Unbind and Reset', () => {
	it('removes the key, then brings the default back', async () => {
		const defaults = shortcutPrefs.combosFor('terminal');
		await record('terminal');
		expect(act('terminal', 'reset')).toBeNull();
		act('terminal', 'unbind')!.click();
		flushSync();
		expect(shortcutPrefs.combosFor('terminal')).toEqual([]);

		await record('terminal');
		expect(act('terminal', 'unbind')).toBeNull();
		act('terminal', 'reset')!.click();
		flushSync();
		expect(shortcutPrefs.combosFor('terminal')).toEqual(defaults);
		expect(shortcutPrefs.customizedCount).toBe(0);
	});
});

describe('a key the browser keeps', () => {
	it('saves it and says so on the row', async () => {
		press(await record('terminal'), 'w', 'KeyW', { ctrl: true });
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘W']);
		expect(row('terminal').querySelector('[data-note="reserved"]')).not.toBeNull();
		expect(row('diff').querySelector('[data-note="reserved"]')).toBeNull();
	});
});

describe('needsModifier', () => {
	it('is true for keys that would fire on every button press or scroll', () => {
		for (const combo of ['↵', '⇧↵', 'Space', 'Tab', '⌫', 'Del', '↑', '⇧↓']) {
			expect(needsModifier(combo), combo).toBe(true);
		}
		for (const combo of ['⌘↵', '⌥↑', '⇧Tab', '[', '?', 'F3', 'Esc', '⌃S']) {
			expect(needsModifier(combo), combo).toBe(false);
		}
	});
});

describe('whenTag', () => {
	it('has a short tag for every context in the catalog', () => {
		for (const entry of SHORTCUTS) {
			if (!entry.when) {
				expect(whenTag(entry)).toBe('');
				continue;
			}
			// A context with no tag of its own would fall back to the long sentence.
			expect(whenTag(entry), entry.id).not.toBe(entry.when);
		}
	});
});

describe('formatShortcutCompact', () => {
	it('keeps Mac glyphs, and shortens Enter on other keyboards', () => {
		expect(formatShortcutCompact('⌘↵', true)).toBe('⌘↵');
		expect(formatShortcutCompact('⌘↵', false)).toBe('Ctrl+↵');
		expect(formatShortcutCompact('⌘⌥↵', false)).toBe('Ctrl+Alt+↵');
		expect(formatShortcutCompact('', false)).toBe('');
	});
});
