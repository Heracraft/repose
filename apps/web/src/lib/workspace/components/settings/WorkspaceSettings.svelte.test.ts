// Workspace settings: its sections, the shortcuts table with its search, key
// filter and category filter, the composer's two settings, and the way back.
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const api = vi.hoisted(() => ({ getScripts: vi.fn(), runScript: vi.fn() }));
vi.mock('../../api', () => api);
vi.mock('../../store.svelte', async () => ({
	workspaceStore: (await import('./settingsStoreFake.svelte')).settingsStoreFake
}));

import { EXPORT_FILE_NAME, shortcutRecording } from '$lib/components/shortcuts/shortcutView.svelte';
import { SHORTCUTS } from '$lib/workspace/shortcutCatalog';
import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
import { settingsStoreFake as store } from './settingsStoreFake.svelte';
import WorkspaceSettings from './WorkspaceSettings.svelte';

HTMLDialogElement.prototype.showModal ??= function () {
	this.open = true;
};
HTMLDialogElement.prototype.close ??= function () {
	this.open = false;
};

let app: ReturnType<typeof mount>;

const root = () => document.querySelector<HTMLElement>('[data-testid="workspace-settings"]')!;
const rows = () => [...root().querySelectorAll<HTMLElement>('li[data-shortcut-id]')];
const rowIds = () => rows().map((li) => li.dataset.shortcutId);
const scriptRows = () => [...root().querySelectorAll<HTMLElement>('li[data-script-id]')];
const tab = (id: string) => root().querySelector<HTMLButtonElement>(`[data-section="${id}"]`)!;
const filter = (label: string) =>
	[
		...root().querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="Show"] button')
	].find((b) => b.querySelector('.ws-sc-label')?.textContent === label);
const byTest = <T extends HTMLElement>(id: string) =>
	document.querySelector<T>(`[data-testid="${id}"]`);

function click(el: HTMLElement | null | undefined): void {
	el!.click();
	flushSync();
}

function search(text: string): void {
	const input = root().querySelector<HTMLInputElement>('input[type="search"]')!;
	input.value = text;
	input.dispatchEvent(new Event('input', { bubbles: true }));
	flushSync();
}

function press(
	at: EventTarget,
	key: string,
	code: string,
	mods: { ctrl?: boolean; shift?: boolean } = {}
) {
	const e = new KeyboardEvent('keydown', {
		key,
		code,
		ctrlKey: !!mods.ctrl,
		shiftKey: !!mods.shift,
		bubbles: true,
		cancelable: true
	});
	at.dispatchEvent(e);
	flushSync();
	return e;
}

beforeEach(async () => {
	vi.clearAllMocks();
	shortcutPrefs._resetForTest();
	shortcutRecording.stop();
	store.reset();
	document.body.innerHTML = '';
	api.getScripts.mockResolvedValue({
		scripts: [
			{ id: 's1', name: 'web', command: 'npm run dev', cwd: 'web', hotkey: '1' },
			{ id: 's2', name: 'seed', command: 'make seed' }
		],
		detected: []
	});
	api.runScript.mockResolvedValue({ window: { id: '@1' } });
	await terminalPanel.loadScripts('todo-app');
	app = mount(WorkspaceSettings, { target: document.body });
	flushSync();
});
afterEach(() => {
	unmount(app);
	terminalPanel.hide();
	shortcutPrefs._resetForTest();
	vi.restoreAllMocks();
});

describe('the sections', () => {
	it('opens on keyboard shortcuts and switches to the composer', () => {
		expect(tab('shortcuts').getAttribute('aria-selected')).toBe('true');
		expect(byTest('keyboard-shortcuts')).not.toBeNull();

		click(tab('composer'));
		expect(store.settingsSection).toBe('composer');
		expect(byTest('composer-settings')).not.toBeNull();
		expect(byTest('keyboard-shortcuts')).toBeNull();
	});

	it('closes from its close button', () => {
		click(byTest('settings-close'));
		expect(store.settingsOpen).toBe(false);
	});
});

describe('the shortcuts table', () => {
	it('has a row for every command and every saved script', () => {
		expect(rowIds()).toEqual(SHORTCUTS.map((s) => s.id));
		expect(scriptRows()).toHaveLength(2);
	});

	it('finds by title, keyword, keys, context and a script’s command', () => {
		search('sidebar');
		expect(rowIds()).toEqual(['sidebar']);
		search('ctrl+shift+b');
		expect(rowIds()).toEqual(['preview']);
		search('git');
		expect(rowIds()).toContain('diff');
		search('find open');
		expect(rowIds()).toEqual(['match-next', 'match-prev']);
		search('make se');
		expect(rows()).toHaveLength(0);
		expect(scriptRows()).toHaveLength(1);
		search('zzz');
		expect(rows()).toHaveLength(0);
		expect(root().querySelector('[role="status"]')?.textContent).toContain('zzz');
	});

	it('cuts to one category, and to scripts alone', () => {
		click(filter('View'));
		expect(rowIds()).toEqual(SHORTCUTS.filter((s) => s.section === 'View').map((s) => s.id));
		expect(scriptRows()).toHaveLength(0);

		click(filter('Scripts'));
		expect(rows()).toHaveLength(0);
		expect(scriptRows()).toHaveLength(2);
		expect(byTest('shortcuts-add-script')).not.toBeNull();
	});

	it('offers Modified only once a key changed, and falls back to All when none is left', () => {
		expect(filter('Modified')).toBeUndefined();
		expect(byTest('shortcuts-reset-open')).toBeNull();

		shortcutPrefs.setOverride('terminal', ['⌘⌥T']);
		flushSync();
		click(filter('Modified'));
		expect(rowIds()).toEqual(['terminal']);

		shortcutPrefs.resetAction('terminal');
		flushSync();
		expect(filter('Modified')).toBeUndefined();
		expect(rows()).toHaveLength(SHORTCUTS.length);
	});

	it('runs a script and leaves settings', async () => {
		click(scriptRows()[1].querySelector('button'));
		expect(store.settingsOpen).toBe(false);
		await vi.waitFor(() =>
			expect(api.runScript).toHaveBeenCalledWith('todo-app', 's2', expect.anything())
		);
	});
});

describe('Record keys', () => {
	it('finds the command on the keys you press, and words come back when it is off', () => {
		click(byTest('shortcut-record-toggle'));
		const capture = byTest<HTMLButtonElement>('shortcut-key-filter')!;
		expect(root().querySelector('input[type="search"]')).toBeNull();
		// Nothing pressed yet: the table is whole.
		expect(rows()).toHaveLength(SHORTCUTS.length);

		const e = press(capture, 'D', 'KeyD', { ctrl: true, shift: true });
		expect(e.defaultPrevented).toBe(true);
		expect(rowIds()).toEqual(['diff']);
		// Finding is not changing.
		expect(shortcutPrefs.customizedCount).toBe(0);

		press(capture, 'U', 'KeyU', { ctrl: true, shift: true });
		expect(rows()).toHaveLength(0);
		expect(root().querySelector('[role="status"]')).not.toBeNull();

		click(byTest('shortcut-key-filter-clear'));
		expect(rows()).toHaveLength(SHORTCUTS.length);

		click(byTest('shortcut-record-toggle'));
		expect(root().querySelector('input[type="search"]')).not.toBeNull();
	});

	it('finds a saved script by its keys', () => {
		click(byTest('shortcut-record-toggle'));
		press(byTest('shortcut-key-filter')!, '1', 'Digit1', { ctrl: true, shift: true });
		expect(scriptRows().map((li) => li.dataset.scriptId)).toEqual(['s1']);
	});

	it('Escape clears the keys first, then leaves the mode, and never settings', () => {
		click(byTest('shortcut-record-toggle'));
		press(byTest('shortcut-key-filter')!, 'D', 'KeyD', { ctrl: true, shift: true });
		const first = press(byTest('shortcut-key-filter')!, 'Escape', 'Escape');
		expect(first.defaultPrevented).toBe(true);
		expect(rows()).toHaveLength(SHORTCUTS.length);
		expect(byTest('shortcut-key-filter')).not.toBeNull();

		press(byTest('shortcut-key-filter')!, 'Escape', 'Escape');
		expect(byTest('shortcut-key-filter')).toBeNull();
		expect(store.settingsOpen).toBe(true);
	});
});

describe('Import, Export and Reset all', () => {
	it('shows what an import changed', () => {
		click(byTest('shortcuts-import-open'));
		const dialog = byTest<HTMLDialogElement>('shortcut-import-dialog')!;
		expect(dialog.open).toBe(true);
		click(dialog.querySelector<HTMLElement>('[data-source="t3code"] input'));
		dialog
			.querySelector('form')!
			.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
		flushSync();

		expect(shortcutPrefs.customizedCount).toBeGreaterThan(0);
		// The table is on Modified: every row is one the import set.
		expect(rows()).toHaveLength(shortcutPrefs.customizedCount);
		expect(rows().every((li) => li.classList.contains('is-user'))).toBe(true);
	});

	it('downloads the settings as a JSON file', () => {
		const made: Blob[] = [];
		URL.createObjectURL = vi.fn((blob: Blob) => {
			made.push(blob);
			return 'blob:shortcuts';
		});
		URL.revokeObjectURL = vi.fn();
		let name = '';
		vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
			this: HTMLAnchorElement
		) {
			name = this.download;
		});

		click(byTest('shortcuts-export'));
		expect(name).toBe(EXPORT_FILE_NAME);
		expect(made[0].type).toBe('application/json');
	});

	it('asks first, then resets the keys and leaves the composer settings', () => {
		shortcutPrefs.setDefaultFollowUp('queue');
		shortcutPrefs.setOverride('terminal', ['⌘⌥T']);
		flushSync();

		click(byTest('shortcuts-reset-open'));
		const confirm = byTest<HTMLDialogElement>('shortcuts-reset-confirm')!;
		expect(confirm.open).toBe(true);
		expect(shortcutPrefs.customizedCount).toBe(1);

		click(confirm.querySelector<HTMLButtonElement>('.hk-btn-danger'));
		expect(shortcutPrefs.customizedCount).toBe(0);
		expect(shortcutPrefs.defaultFollowUp).toBe('queue');
	});
});

describe('the composer section', () => {
	const option = (group: string, label: string) =>
		[
			...root().querySelectorAll<HTMLButtonElement>(
				`[role="radiogroup"][aria-label="${group}"] button`
			)
		].find((b) => b.querySelector('.ws-sc-label')?.textContent === label)!;
	const keys = () =>
		[...root().querySelectorAll('[data-testid="composer-keys"] > div')].map((item) => ({
			keys: [...item.querySelectorAll('kbd')].map((k) => k.textContent),
			does: item.querySelector('dd')?.textContent
		}));

	beforeEach(() => click(tab('composer')));

	it('names the keys as the two settings leave them', () => {
		expect(keys()).toEqual([
			{ keys: ['Enter'], does: 'Steer' },
			{ keys: ['Ctrl', 'Enter'], does: 'Send next' },
			{ keys: ['Shift', 'Enter'], does: 'New line' }
		]);

		click(option('While an agent works', 'Send next'));
		expect(shortcutPrefs.defaultFollowUp).toBe('queue');
		expect(keys().map((k) => k.does)).toEqual(['Send next', 'Steer', 'New line']);

		click(option('Send with', 'Ctrl+Enter'));
		expect(shortcutPrefs.sendKey).toBe('mod-enter');
		expect(keys().map((k) => k.keys)).toEqual([
			['Ctrl', 'Enter'],
			['Ctrl', 'Alt', 'Enter'],
			['Enter']
		]);
	});
});
