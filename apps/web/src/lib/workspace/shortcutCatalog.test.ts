import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const store = vi.hoisted(() => ({
	paletteOpen: false,
	projectSwitcherOpen: false,
	newMachineModalOpen: false,
	railOpen: true,
	draftNewThread: false,
	findInThreadOpen: false,
	threads: [] as unknown[],
	terminals: [],
	ports: [],
	activeThreadId: 't2',
	activeThread: null as Record<string, unknown> | null,
	activeGoal: null,
	activePendingApprovals: [] as unknown[],
	composerAttachments: [],
	activeMachineSlug: 'todo-app',
	activeWorktreePath: '/w',
	agents: [],
	currentModelOption: { effort_levels: ['low', 'high'] },
	closeTopOverlay: vi.fn(),
	cancelTurn: vi.fn(),
	selectThread: vi.fn(),
	recallLatestQueued: vi.fn(),
	startDraftThread: vi.fn(),
	decideApproval: vi.fn(),
	stepFindInThread: vi.fn(),
	cycleEffort: vi.fn(),
	openGlobalSearch: vi.fn(),
	openFindInThread: vi.fn(),
	toggleInspector: vi.fn(),
	adjustChatFontSize: vi.fn(),
	resetChatFontSize: vi.fn(),
	showTerminalWindow: vi.fn()
}));
const api = vi.hoisted(() => ({ getScripts: vi.fn(), runScript: vi.fn() }));
vi.mock('./store.svelte', () => ({ workspaceStore: store }));
vi.mock('./api', () => api);

import ShortcutsDialog from './components/shell/ShortcutsDialog.svelte';
import { matchesShortcut, SHORTCUTS } from './shortcutCatalog';
import { bindWorkspaceShortcuts } from './shortcuts';
import { shortcutsDialog } from './shortcutsDialog.svelte';
import { terminalPanel } from './terminalPanel.svelte';
import { threadHistory } from './threadHistory.svelte';

HTMLDialogElement.prototype.showModal ??= function () {
	this.open = true;
};
HTMLDialogElement.prototype.close ??= function () {
	this.open = false;
};

const terminal = { scripts: [], toggle: vi.fn(), runScript: vi.fn(async () => undefined) };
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
			Esc: 'Escape'
		};
		const codes: Record<string, string> = {
			'+': 'Equal',
			'-': 'Minus',
			'0': 'Digit0',
			'\\': 'Backslash',
			'/': 'Slash'
		};
		last = new KeyboardEvent('keydown', {
			key: named[k] ?? k,
			code: codes[k] ?? (/^[A-Z]$/.test(k) ? `Key${k}` : ''),
			ctrlKey: one.includes('⌘'),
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
	document.body.innerHTML =
		'<textarea class="composer-input"></textarea><div class="xterm" tabindex="0"></div>';
	store.railOpen = true;
	store.paletteOpen = false;
	store.findInThreadOpen = true;
	store.closeTopOverlay.mockReturnValue(false);
	store.threads = ['t1', 't2', 't3'].map((id) => ({ id, machine: 'm', bucket: 'needs_you' }));
	// The centre showed t1, t2, t3 and stepped back to t2: one thread lies each way.
	threadHistory.reset();
	for (const id of ['t1', 't2', 't3']) threadHistory.record('m', id);
	threadHistory.step(-1);
	store.activeThread = { status: 'working', agent: 'claude', model: 'm', queue: [{}] };
	store.activePendingApprovals = [{ id: 'a', machine: 'm', kind: 'command' }];
	api.getScripts.mockResolvedValue({
		scripts: [
			{ id: 's1', name: 'web', command: 'npm run dev', cwd: 'web', hotkey: '1' },
			{ id: 's2', name: 'seed', command: 'make seed' }
		],
		detected: []
	});
	api.runScript.mockResolvedValue({ window: { id: '@1' } });
	await terminalPanel.loadScripts('todo-app');
	unbind = bindWorkspaceShortcuts({ terminal, help: shortcutsDialog });
});
afterEach(() => {
	unbind();
	shortcutsDialog.hide({ restoreFocus: false });
	terminalPanel.hide();
});

describe('the list of shortcuts', () => {
	const did: Record<string, () => void> = {
		palette: () => expect(store.paletteOpen).toBe(true),
		terminal: () => expect(terminal.toggle).toHaveBeenCalled(),
		preview: () => expect(store.toggleInspector).toHaveBeenCalledWith('preview'),
		machine: () => expect(store.toggleInspector).toHaveBeenCalledWith('machine'),
		sidebar: () => expect(store.railOpen).toBe(false),
		shortcuts: () => expect(shortcutsDialog.open).toBe(true),
		close: () => expect(store.closeTopOverlay).toHaveBeenCalled(),
		'new-thread': () => expect(store.startDraftThread).toHaveBeenCalled(),
		'needs-next': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't3'),
		'needs-prev': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't1'),
		'thread-back': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't1'),
		'thread-forward': () => expect(store.selectThread).toHaveBeenCalledWith('m', 't3'),
		find: () => expect(store.openFindInThread).toHaveBeenCalled(),
		'match-next': () => expect(store.stepFindInThread).toHaveBeenCalledWith(1),
		'match-prev': () => expect(store.stepFindInThread).toHaveBeenCalledWith(-1),
		'search-all': () => expect(store.openGlobalSearch).toHaveBeenCalled(),
		allow: () => expect(store.decideApproval.mock.calls[0][2]).not.toBe('deny'),
		deny: () => expect(store.decideApproval.mock.calls[0][2]).toBe('deny'),
		effort: () => expect(store.cycleEffort).toHaveBeenCalled(),
		stop: () => expect(store.cancelTurn).toHaveBeenCalled(),
		recall: () => expect(store.recallLatestQueued).toHaveBeenCalled(),
		'text-larger': () => expect(store.adjustChatFontSize).toHaveBeenCalledWith(1),
		'text-smaller': () => expect(store.adjustChatFontSize).toHaveBeenCalledWith(-1),
		'text-reset': () => expect(store.resetChatFontSize).toHaveBeenCalled()
	};

	it.each(SHORTCUTS.flatMap((s) => s.combos.map((combo) => [s.id, combo] as const)))(
		'%s: %s does what it says',
		(id, combo) => {
			press(combo, id === 'recall' ? document.querySelector('.composer-input')! : document.body);
			did[id]();
		}
	);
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

describe('the dialog', () => {
	let dialog: ReturnType<typeof mount>;
	const root = () => document.querySelector<HTMLElement>('[data-testid="shortcuts-dialog"]')!;
	const rows = () => [...root().querySelectorAll('li')].map((li) => li.textContent ?? '');
	const search = (text: string) => {
		const input = root().querySelector('input')!;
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
		buttons()[0].click();
		expect(shortcutsDialog.open).toBe(false);
		expect(terminalPanel.draft).not.toBeNull();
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
