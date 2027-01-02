import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const store = vi.hoisted(() => ({
	paletteOpen: false,
	projectSwitcherOpen: false,
	newMachineModalOpen: false,
	railOpen: true,
	settingsOpen: false,
	draftNewThread: false,
	findInThreadOpen: false,
	threads: [] as unknown[],
	terminals: [],
	ports: [],
	activeThreadId: 't2',
	activeThread: null as Record<string, unknown> | null,
	activeGoal: null,
	activePendingApprovals: [] as unknown[],
	allPendingApprovals: [] as unknown[],
	composerAttachments: [],
	activeMachineSlug: 'todo-app',
	activeWorktreePath: '/w',
	agents: [],
	currentModelOption: { effort_levels: ['low', 'high'] },
	closeTopOverlay: vi.fn(),
	openSettings: vi.fn(),
	closeSettings: vi.fn(),
	closeGoalList: vi.fn(),
	cancelTurn: vi.fn(),
	selectThread: vi.fn(),
	recallLatestQueued: vi.fn(),
	steerFirstQueued: vi.fn(),
	cycleAccessMode: vi.fn(),
	openModelPicker: vi.fn(),
	armAsideDraft: vi.fn(),
	stashOrPopDraft: vi.fn(),
	toggleAlwaysExpandThinking: vi.fn(),
	focusComposer: vi.fn(),
	startDraftThread: vi.fn(),
	decideApproval: vi.fn(),
	stepFindInThread: vi.fn(),
	cycleEffort: vi.fn(),
	openGlobalSearch: vi.fn(),
	openFindInThread: vi.fn(),
	toggleInspector: vi.fn(),
	toggleInspectorFullWidth: vi.fn(),
	openFile: vi.fn(),
	stepAdjacentThread: vi.fn(),
	togglePinActiveThread: vi.fn(),
	toggleSettleActiveThread: vi.fn(),
	adjustChatFontSize: vi.fn(),
	resetChatFontSize: vi.fn(),
	showTerminalWindow: vi.fn(),
	goalListOpen: false
}));
const api = vi.hoisted(() => ({ getScripts: vi.fn(), runScript: vi.fn() }));
vi.mock('./store.svelte', () => ({ workspaceStore: store }));
vi.mock('./api', () => api);
// The dialog asks whether Workspace has an account before it links to Settings.
vi.mock('$env/dynamic/public', () => ({ env: {} }));

import ShortcutsDialog from './components/shell/ShortcutsDialog.svelte';
import { deskSession } from './deskSession.svelte';
import { deskTabs } from './deskTabs.svelte';
import { matchesShortcut, SHORTCUTS } from './shortcutCatalog';
import { shortcutPrefs } from './shortcutPrefs.svelte';
import { bindWorkspaceShortcuts } from './shortcuts';
import { shortcutsDialog } from './shortcutsDialog.svelte';
import { terminalPanel } from './terminalPanel.svelte';
import { threadHistory } from './threadHistory.svelte';
import { VOICE_SHORTCUT_EVENT } from './voice';

HTMLDialogElement.prototype.showModal ??= function () {
	this.open = true;
};
HTMLDialogElement.prototype.close ??= function () {
	this.open = false;
};

const terminal = { scripts: [], toggle: vi.fn(), runScript: vi.fn(async () => undefined) };
const onVoiceShortcut = vi.fn();
let unbind: () => void;

/** Presses a combo of the catalog as a keyboard with Ctrl does. */
function press(combo: string, at: EventTarget = document.body): KeyboardEvent {
	let last!: KeyboardEvent;
	for (const one of combo.split(' ')) {
		const k = one.replace(/[⌘⌥⇧⌃]/g, '');
		const named: Record<string, string> = {
			'↓': 'ArrowDown',
			'↑': 'ArrowUp',
			'←': 'ArrowLeft',
			'→': 'ArrowRight',
			'↵': 'Enter',
			Esc: 'Escape',
			Tab: 'Tab'
		};
		const codes: Record<string, string> = {
			'+': 'Equal',
			'-': 'Minus',
			'0': 'Digit0',
			'\\': 'Backslash',
			'/': 'Slash',
			'[': 'BracketLeft',
			']': 'BracketRight',
			';': 'Semicolon',
			'`': 'Backquote',
			',': 'Comma'
		};
		last = new KeyboardEvent('keydown', {
			key: named[k] ?? k,
			code: codes[k] ?? (/^[A-Z]$/.test(k) ? `Key${k}` : ''),
			ctrlKey: one.includes('⌘') || one.includes('⌃'),
			altKey: one.includes('⌥'),
			shiftKey: one.includes('⇧') || k === '?',
			bubbles: true,
			cancelable: true
		});
		at.dispatchEvent(last);
	}
	return last;
}

beforeEach(async () => {
	vi.clearAllMocks();
	shortcutPrefs._resetForTest();
	document.body.innerHTML =
		'<textarea class="composer-input"></textarea><div class="xterm" tabindex="0"></div>';
	store.railOpen = true;
	store.paletteOpen = false;
	store.findInThreadOpen = true;
	store.closeTopOverlay.mockReturnValue(false);
	store.threads = ['t1', 't2', 't3'].map((id) => ({ id, machine: 'm', bucket: 'needs_you' }));
	threadHistory.reset();
	for (const id of ['t1', 't2', 't3']) threadHistory.record('m', id);
	threadHistory.step(-1);
	// Nine tabs, the centre on the second, and one closed to open again.
	store.activeMachineSlug = 'todo-app';
	deskTabs.reset();
	for (let i = 1; i <= 9; i += 1) deskTabs.enter('m', `t${i}`, { keep: true });
	deskTabs.enter('m', 'gone', { keep: true });
	deskTabs.close('m', 'gone');
	store.threads.push({ id: 'gone', machine: 'm', bucket: 'active' });
	store.activeThread = { status: 'working', agent: 'claude', model: 'm', queue: [{}] };
	store.activePendingApprovals = [
		{ id: 'a', machine: 'm', thread_id: 't2', kind: 'tool_exec', status: 'pending', created_at: '2026-01-01T00:00:00Z' }
	];
	store.allPendingApprovals = [];
	api.getScripts.mockResolvedValue({
		scripts: [
			{ id: 's1', name: 'web', command: 'npm run dev', cwd: 'web', hotkey: '1' },
			{ id: 's2', name: 'seed', command: 'make seed' }
		],
		detected: []
	});
	api.runScript.mockResolvedValue({ window: { id: '@1' } });
	await terminalPanel.loadScripts('todo-app');
	window.addEventListener(VOICE_SHORTCUT_EVENT, onVoiceShortcut);
	unbind = bindWorkspaceShortcuts({ terminal, help: shortcutsDialog });
});
afterEach(() => {
	unbind();
	window.removeEventListener(VOICE_SHORTCUT_EVENT, onVoiceShortcut);
	shortcutsDialog.hide({ restoreFocus: false });
	terminalPanel.hide();
	shortcutPrefs._resetForTest();
});

// Composer-only bindings handled directly inside ComposerBar.svelte.
const COMPOSER_LOCAL_IDS = new Set(['send-alternate', 'toggle-follow-up']);

describe('the list of shortcuts', () => {
	let renamesBefore = 0;
	const walk = vi.spyOn(deskSession, 'walk').mockReturnValue(true);
	beforeEach(() => {
		renamesBefore = deskSession.renameNonce;
		// The tabs are on machine m, and the centre shows its second one.
		store.activeMachineSlug = 'm';
	});
	afterEach(() => {
		store.activeMachineSlug = 'todo-app';
	});
	const did: Record<string, () => void> = {
		palette: () => expect(store.paletteOpen).toBe(true),
		terminal: () => expect(terminal.toggle).toHaveBeenCalled(),
		diff: () => expect(store.toggleInspector).toHaveBeenCalledWith('diff'),
		preview: () => expect(store.toggleInspector).toHaveBeenCalledWith('preview'),
		files: () => expect(store.openFile).toHaveBeenCalledWith('', { pin: true }),
		machine: () => expect(store.toggleInspector).toHaveBeenCalledWith('machine'),
		'inspector-expand': () => expect(store.toggleInspectorFullWidth).toHaveBeenCalled(),
		sidebar: () => expect(store.railOpen).toBe(false),
		'open-settings': () => expect(store.openSettings).toHaveBeenCalledWith('shortcuts'),
		shortcuts: () => expect(shortcutsDialog.open).toBe(true),
		close: () => expect(store.closeTopOverlay).toHaveBeenCalled(),
		'new-thread': () => expect(store.startDraftThread).toHaveBeenCalled(),
		'thread-prev': () => expect(store.stepAdjacentThread).toHaveBeenCalledWith(-1),
		'thread-next': () => expect(store.stepAdjacentThread).toHaveBeenCalledWith(1),
		'needs-next': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't3'),
		'needs-prev': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't1'),
		'thread-back': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't1'),
		'thread-forward': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't3'),
		'settle-thread': () => expect(store.toggleSettleActiveThread).toHaveBeenCalled(),
		'pin-thread': () => expect(store.togglePinActiveThread).toHaveBeenCalled(),
		'tab-prev': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't1'),
		'tab-next': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't3'),
		'desk-next': () => expect(walk).toHaveBeenCalledWith(1),
		'desk-prev': () => expect(walk).toHaveBeenCalledWith(-1),
		'tab-close': () => {
			expect(deskTabs.has('m', 't2')).toBe(false);
			expect(store.selectThread).toHaveBeenCalledWith('m', 't3');
			expect(store.cancelTurn).not.toHaveBeenCalled();
		},
		'tab-reopen': () => expect(store.selectThread).toHaveBeenCalledWith('m', 'gone'),
		'rename-thread': () => expect(deskSession.renameNonce).toBeGreaterThan(renamesBefore),
		find: () => expect(store.openFindInThread).toHaveBeenCalled(),
		'match-next': () => expect(store.stepFindInThread).toHaveBeenCalledWith(1),
		'match-prev': () => expect(store.stepFindInThread).toHaveBeenCalledWith(-1),
		'search-all': () => expect(store.openGlobalSearch).toHaveBeenCalled(),
		allow: () => expect(store.decideApproval.mock.calls[0][2]).not.toBe('deny'),
		deny: () => expect(store.decideApproval.mock.calls[0][2]).toBe('deny'),
		effort: () => expect(store.cycleEffort).toHaveBeenCalled(),
		'cycle-mode': () => expect(store.cycleAccessMode).toHaveBeenCalled(),
		'model-picker': () => expect(store.openModelPicker).toHaveBeenCalled(),
		aside: () => expect(store.armAsideDraft).toHaveBeenCalled(),
		'stash-draft': () => expect(store.stashOrPopDraft).toHaveBeenCalled(),
		'toggle-thinking': () => expect(store.toggleAlwaysExpandThinking).toHaveBeenCalled(),
		'focus-composer': () => expect(store.focusComposer).toHaveBeenCalled(),
		'steer-queued': () => expect(store.steerFirstQueued).toHaveBeenCalled(),
		dictate: () => expect(onVoiceShortcut).toHaveBeenCalled(),
		stop: () => expect(store.cancelTurn).toHaveBeenCalled(),
		recall: () => expect(store.recallLatestQueued).toHaveBeenCalled(),
		'text-larger': () => expect(store.adjustChatFontSize).toHaveBeenCalledWith(1),
		'text-smaller': () => expect(store.adjustChatFontSize).toHaveBeenCalledWith(-1),
		'text-reset': () => expect(store.resetChatFontSize).toHaveBeenCalled()
	};

	it.each(
		SHORTCUTS.filter((s) => !COMPOSER_LOCAL_IDS.has(s.id)).flatMap((s) =>
			s.combos.map((combo) => [s.id, combo] as const)
		)
	)('%s: %s does what it says', (id, combo) => {
		const target =
			id === 'recall' || id === 'cycle-mode'
				? document.querySelector('.composer-input')!
				: document.body;
		press(combo, target);
		did[id]();
	});

	it('honors live preset switches (e.g. T3 Code Diff = Cmd+D, Back = Cmd+[)', () => {
		shortcutPrefs.setPreset('t3code');
		press('⌘D');
		expect(store.toggleInspector).toHaveBeenCalledWith('diff');
		press('⌘[');
		expect(store.selectThread).toHaveBeenCalledWith('m', 't1');
	});
});

describe('tabs by their place, and keys you bound yourself', () => {
	const composer = () => document.querySelector<HTMLTextAreaElement>('.composer-input')!;
	const option = (code: string, key: string, at: EventTarget = document.body) => {
		const e = new KeyboardEvent('keydown', { key, code, altKey: true, bubbles: true, cancelable: true });
		at.dispatchEvent(e);
		return e;
	};
	beforeEach(() => {
		store.activeMachineSlug = 'm';
	});
	afterEach(() => {
		store.activeMachineSlug = 'todo-app';
		vi.restoreAllMocks();
	});

	it('goes to the first eight by number, and to the last with nine', () => {
		option('Digit4', '4');
		expect(store.selectThread).toHaveBeenLastCalledWith('m', 't4');
		option('Digit9', '9');
		expect(store.selectThread).toHaveBeenLastCalledWith('m', 't9');
		store.selectThread.mockClear();
		// The centre shows the second one already.
		option('Digit2', '2');
		expect(store.selectThread).not.toHaveBeenCalled();
	});

	it('leaves a number you gave to another action', () => {
		shortcutPrefs.setOverride('diff', ['⌥4']);
		option('Digit4', '4');
		expect(store.selectThread).not.toHaveBeenCalled();
		expect(store.toggleInspector).toHaveBeenCalledWith('diff');
	});

	it('closes a tab with your own key, and the old one does nothing', () => {
		shortcutPrefs.setOverride('tab-close', ['⌘⇧X']);
		option('KeyW', 'w');
		expect(deskTabs.has('m', 't2')).toBe(true);
		press('⌘⇧X');
		expect(deskTabs.has('m', 't2')).toBe(false);
	});

	it('renames the shown thread, and leaves the key to a rail row that took it', () => {
		const before = deskSession.renameNonce;
		const row = document.body.appendChild(document.createElement('div'));
		row.addEventListener('keydown', (e) => e.preventDefault());
		press('F2', row);
		expect(deskSession.renameNonce).toBe(before);
		press('F2', composer());
		expect(deskSession.renameNonce).toBe(before + 1);
	});

	it('lets a German Mac type [ and ] in the composer', () => {
		vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel');
		expect(option('Digit5', '[', composer()).defaultPrevented).toBe(false);
		expect(option('Digit6', ']', composer()).defaultPrevented).toBe(false);
		expect(store.selectThread).not.toHaveBeenCalled();
		// A US Mac prints no such letter with Option: the tab moves.
		option('BracketRight', '\u2018', composer());
		expect(store.selectThread).toHaveBeenCalledWith('m', 't3');
	});
});

describe('the keys that decide a request', () => {
	const key = (k: 'Y' | 'N', repeat = false) => {
		const e = new KeyboardEvent('keydown', {
			key: k.toLowerCase(),
			code: `Key${k}`,
			altKey: true,
			repeat,
			bubbles: true,
			cancelable: true
		});
		document.body.dispatchEvent(e);
		return e;
	};

	it('decides nothing while a key is held, however long', () => {
		for (let i = 0; i < 40; i += 1) expect(key('Y', true).defaultPrevented).toBe(true);
		for (let i = 0; i < 40; i += 1) key('N', true);
		expect(store.decideApproval).not.toHaveBeenCalled();
	});

	it('decides once for a press that is then held', () => {
		key('Y');
		for (let i = 0; i < 40; i += 1) key('Y', true);
		expect(store.decideApproval).toHaveBeenCalledTimes(1);
	});
});

describe('opening the list', () => {
	const composer = () => document.querySelector<HTMLTextAreaElement>('.composer-input')!;
	const xterm = () => document.querySelector<HTMLElement>('.xterm')!;

	it('leaves ? to a field and a terminal, and mod+/ to a terminal', () => {
		for (const [combo, at] of [
			['?', composer()],
			['?', xterm()],
			['⌘/', xterm()]
		] as const) {
			expect(press(combo, at).defaultPrevented).toBe(false);
			expect(shortcutsDialog.open).toBe(false);
		}
		press('⌘/', composer());
		expect(shortcutsDialog.open).toBe(true);
	});

	it('does not open over another dialog, and mod+/ closes its own', () => {
		const other = document.body.appendChild(document.createElement('dialog'));
		other.open = true;
		press('?');
		press('⌘/');
		expect(shortcutsDialog.open).toBe(false);
		other.remove();
		press('⌘/');
		document.body.appendChild(document.createElement('dialog')).open = true;
		press('⌘/');
		expect(shortcutsDialog.open).toBe(false);
	});

	it('leaves mod+- to the browser where - is on the / key', () => {
		const zoom = new KeyboardEvent('keydown', {
			key: '-',
			code: 'Slash',
			ctrlKey: true,
			bubbles: true,
			cancelable: true
		});
		document.body.dispatchEvent(zoom);
		expect(zoom.defaultPrevented).toBe(false);
		expect(shortcutsDialog.open).toBe(false);
	});

	it('gives the keyboard back', async () => {
		composer().focus();
		press('⌘/', composer());
		composer().blur();
		press('⌘/');
		await vi.waitFor(() => expect(document.activeElement).toBe(composer()));
	});
});

describe('the next thread that needs you, from a field', () => {
	const composer = () => document.querySelector<HTMLTextAreaElement>('.composer-input')!;

	it('goes from the composer with a draft in it', () => {
		store.activeThread = { status: 'idle', agent: 'claude', model: 'm', queue: [] };
		composer().value = 'half a sentence';
		expect(press('⌥↓', composer()).defaultPrevented).toBe(true);
		expect(store.selectThread).toHaveBeenCalledWith('m', 't3');
		press('⌥↑', composer());
		expect(store.selectThread).toHaveBeenCalledWith('m', 't1');
		expect(store.recallLatestQueued).not.toHaveBeenCalled();
	});

	it('stays put in any other field', () => {
		const field = document.body.appendChild(document.createElement('input'));
		expect(press('⌥↓', field).defaultPrevented).toBe(false);
		const inCard = document.body.appendChild(document.createElement('div'));
		inCard.className = 'approval-card';
		inCard.innerHTML = '<textarea class="composer-input"></textarea>';
		press('⌥↓', inCard.querySelector('textarea')!);
		expect(store.selectThread).not.toHaveBeenCalled();
	});
});

describe('the dialog', () => {
	let dialog: ReturnType<typeof mount>;
	const root = () => document.querySelector<HTMLElement>('[data-testid="shortcuts-dialog"]')!;
	const rows = () => [...root().querySelectorAll('li')].map((li) => li.textContent ?? '');
	const search = (text: string) => {
		const input = root().querySelector<HTMLInputElement>('input[type="search"]')!;
		input.value = text;
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
	};

	beforeEach(() => {
		dialog = mount(ShortcutsDialog, { target: document.body });
		shortcutsDialog.show();
		flushSync();
	});
	afterEach(() => unmount(dialog));

	it('lists each shortcut and each saved script', () => {
		expect(rows()).toHaveLength(SHORTCUTS.length + 2);
	});

	it('filters by title, section, keys and a script’s command', () => {
		search('sidebar');
		expect(rows()).toHaveLength(1);
		search('ctrl+shift+b');
		expect(rows()).toHaveLength(1);
		search('view');
		expect(rows().length).toBeGreaterThanOrEqual(3);
		search('make se');
		expect(rows()).toHaveLength(1);
		search('zzz');
		expect(rows()).toHaveLength(0);
		expect(root().querySelector('[role="status"]')?.textContent).toContain('zzz');
	});

	it('runs a script from its row, and adds one', async () => {
		const buttons = () => [...root().querySelectorAll<HTMLButtonElement>('.sk button')];
		buttons()
			.find((b) => b.textContent?.includes('make seed'))!
			.click();
		expect(shortcutsDialog.open).toBe(false);
		await vi.waitFor(() =>
			expect(api.runScript).toHaveBeenCalledWith('todo-app', 's2', expect.anything())
		);

		shortcutsDialog.show();
		flushSync();
		buttons()
			.find((b) => b.textContent?.includes('Add script'))!
			.click();
		expect(shortcutsDialog.open).toBe(false);
		expect(terminalPanel.draft).not.toBeNull();
	});
});

describe('the dialog and settings', () => {
	let dialog: ReturnType<typeof mount>;
	const root = () => document.querySelector<HTMLElement>('[data-testid="shortcuts-dialog"]')!;
	const row = (id: string) => root().querySelector<HTMLElement>(`li[data-shortcut-id="${id}"]`)!;

	beforeEach(() => {
		dialog = mount(ShortcutsDialog, { target: document.body });
		shortcutsDialog.show();
		flushSync();
	});
	afterEach(() => unmount(dialog));

	it('shows the keys as they are now, a changed one included', () => {
		shortcutPrefs.setOverride('diff', ['⌘D']);
		shortcutPrefs.clearBinding('preview');
		flushSync();
		expect([...row('diff').querySelectorAll('kbd')].map((k) => k.textContent)).toEqual([
			'Ctrl',
			'D'
		]);
		expect(row('preview').querySelectorAll('kbd')).toHaveLength(0);
	});

	it('is a sheet to read: a row records nothing', () => {
		expect(root().querySelector('[data-testid="shortcut-recorder"]')).toBeNull();
		expect(row('terminal').querySelector('button')).toBeNull();
	});

	it('hands changing a key to Workspace settings', () => {
		root().querySelector<HTMLButtonElement>('[data-testid="shortcuts-customize"]')!.click();
		flushSync();
		expect(shortcutsDialog.open).toBe(false);
		expect(store.openSettings).toHaveBeenCalledWith('shortcuts');
	});
});

describe('matchesShortcut', () => {
	it('takes the words of either kind of keyboard', () => {
		for (const q of ['⌘⇧B', 'ctrl shift b', 'cmd b', 'app prev', '']) {
			expect(matchesShortcut(q, ['App preview'], ['⌘⇧B'])).toBe(true);
		}
		expect(matchesShortcut('alt b', ['App preview'], ['⌘⇧B'])).toBe(false);
	});
});
