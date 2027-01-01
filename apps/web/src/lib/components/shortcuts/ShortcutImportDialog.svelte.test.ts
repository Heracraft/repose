// Import keybindings: another tool's defaults or a file. The dialog shows what
// it sets, and changes nothing until Import.
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { exportKeybindingsJson } from '$lib/workspace/shortcutImport';
import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
import ShortcutImportDialog from './ShortcutImportDialog.svelte';
import { starterChanges, starterSources } from './shortcutView.svelte';

HTMLDialogElement.prototype.showModal ??= function () {
	this.open = true;
};
HTMLDialogElement.prototype.close ??= function () {
	this.open = false;
};

const T3 = JSON.stringify([
	{ key: 'mod+alt+t', command: 'terminal.toggle' },
	{ key: 'mod+shift+x', command: 'not.a.repose.command' }
]);
const CLAUDE = JSON.stringify({
	bindings: [{ context: 'Chat', bindings: { 'ctrl+y': 'chat:cycleMode' } }]
});

let app: ReturnType<typeof mount>;
let closed = 0;
let imported = 0;

const root = () => document.querySelector<HTMLElement>('[data-testid="shortcut-import-dialog"]')!;
const apply = () =>
	root().querySelector<HTMLButtonElement>('[data-testid="shortcut-import-apply"]')!;
const sourceBadge = () =>
	root().querySelector('[data-testid="shortcut-import-source"]')?.textContent;
const found = () => root().querySelector('[data-testid="shortcut-import-found"]');
const previewRows = () => found()?.querySelectorAll('ul > li').length ?? 0;
const defaultsBox = () => root().querySelector<HTMLInputElement>('input[type="checkbox"]');

function pick(source: string): void {
	const input = root().querySelector<HTMLInputElement>(`[data-source="${source}"] input`)!;
	input.click();
	flushSync();
}

function paste(text: string): void {
	const area = root().querySelector<HTMLTextAreaElement>('textarea')!;
	area.value = text;
	area.dispatchEvent(new Event('input', { bubbles: true }));
	flushSync();
}

function submit(): void {
	root()
		.querySelector('form')!
		.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
	flushSync();
}

beforeEach(() => {
	shortcutPrefs._resetForTest();
	document.body.innerHTML = '';
	closed = 0;
	imported = 0;
	app = mount(ShortcutImportDialog, {
		target: document.body,
		props: { open: true, onclose: () => (closed += 1), onimported: () => (imported += 1) }
	});
	flushSync();
});
afterEach(() => {
	unmount(app);
	shortcutPrefs._resetForTest();
});

describe('before a choice', () => {
	it('offers each tool whose defaults change a key, and a file, with nothing to import yet', () => {
		const offered = [...root().querySelectorAll<HTMLElement>('[data-source]')].map(
			(el) => el.dataset.source
		);
		expect(offered).toEqual([...starterSources().map((s) => s.id), 'file']);
		expect(apply().disabled).toBe(true);
		expect(found()).toBeNull();
		expect(root().querySelector('textarea')).toBeNull();
	});
});

describe("another tool's defaults", () => {
	it('lists the shortcuts they change, then sets exactly those', () => {
		const changes = starterChanges('t3code');
		pick('t3code');
		expect(previewRows()).toBe(changes.length);
		// Nothing changed yet.
		expect(shortcutPrefs.customizedCount).toBe(0);
		expect(apply().disabled).toBe(false);

		submit();
		expect(shortcutPrefs.preset).toBe('repose');
		expect(Object.keys(shortcutPrefs.overrides).sort()).toEqual(changes.map((c) => c.id).sort());
		expect(shortcutPrefs.combosFor('diff')).toEqual(['⌘D']);
		expect(closed).toBe(1);
		expect(imported).toBe(1);
	});

	it('follows the choice from one tool to the next', () => {
		pick('t3code');
		pick('orca');
		expect(previewRows()).toBe(starterChanges('orca').length);
	});
});

describe('a keybindings file', () => {
	beforeEach(() => pick('file'));

	it('says where each tool keeps its file until there is text', () => {
		expect(root().querySelectorAll('dl > div').length).toBeGreaterThanOrEqual(3);
		expect(apply().disabled).toBe(true);
	});

	it('names the source and lists the tool’s defaults with the file’s own keys on top', () => {
		paste(T3);
		expect(sourceBadge()).toBe('T3 Code');
		expect(defaultsBox()!.checked).toBe(true);
		// T3 Code's defaults change the terminal key too; the file's key wins the row.
		expect(previewRows()).toBe(starterChanges('t3code').length);
		expect(found()!.querySelector('details')?.textContent).toContain('not.a.repose.command');

		submit();
		expect(shortcutPrefs.combosFor('terminal')).toEqual(['⌘⌥T']);
		expect(shortcutPrefs.combosFor('diff')).toEqual(['⌘D']);
		expect(imported).toBe(1);
	});

	it('imports the file’s keys alone when the defaults box is cleared', () => {
		paste(T3);
		defaultsBox()!.click();
		flushSync();
		expect(previewRows()).toBe(1);
		submit();
		expect(shortcutPrefs.overrides).toEqual({ terminal: ['⌘⌥T'] });
	});

	it('reads a Claude Code file', () => {
		paste(CLAUDE);
		expect(sourceBadge()).toBe('Claude Code');
		submit();
		expect(shortcutPrefs.combosFor('cycle-mode')).toEqual(['⌃Y']);
	});

	it('takes back a Repose export, settings and all', () => {
		paste(
			exportKeybindingsJson({ preset: 'repose', default_follow_up: 'queue', send_key: 'mod-enter' })
		);
		expect(sourceBadge()).toBe('Repose');
		expect(defaultsBox()).toBeNull();
		// No changed key in it, and still worth importing.
		expect(apply().disabled).toBe(false);
		submit();
		expect(shortcutPrefs.defaultFollowUp).toBe('queue');
		expect(shortcutPrefs.sendKey).toBe('mod-enter');
	});

	it('says so under the field when the text is no keybindings file', () => {
		for (const text of ['{ nope', '{"hello": 1}']) {
			paste(text);
			expect(root().querySelector('[role="alert"]')).not.toBeNull();
			expect(found()).toBeNull();
			expect(apply().disabled).toBe(true);
		}
		submit();
		expect(shortcutPrefs.customizedCount).toBe(0);
		expect(closed).toBe(0);
	});
});

describe('changed keys already set', () => {
	it('says how many the import replaces', () => {
		shortcutPrefs.setOverride('files', ['⌘⌥P']);
		flushSync();
		pick('orca');
		expect(root().querySelector('.si-replaces')?.textContent).toContain('1');
		submit();
		expect(shortcutPrefs.overrides.files).toBeUndefined();
	});
});
