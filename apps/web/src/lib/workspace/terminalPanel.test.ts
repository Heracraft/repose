import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const store = vi.hoisted(() => ({
	terminals: [] as unknown[],
	ports: [] as unknown[],
	activeMachineSlug: 'todo-app',
	activeMachine: undefined,
	sseStatus: 'open',
	activeWorktreePath: '/home/dev/todo-app-wt',
	activeTerminalId: null as string | null,
	createTerminalWindow: vi.fn(async () => undefined),
	closeTerminalWindow: vi.fn(async () => undefined),
	forgetTerminalWindow: vi.fn(),
	showTerminalWindow: vi.fn(),
	refreshTerminals: vi.fn(async () => undefined),
	threads: [],
	paletteOpen: false,
	projectSwitcherOpen: false,
	closeTopOverlay: vi.fn(() => false),
	cancelTurn: vi.fn(),
	activeThread: { status: 'working' }
}));
const api = vi.hoisted(() => ({
	getScripts: vi.fn(),
	runScript: vi.fn(),
	saveScript: vi.fn(),
	deleteScript: vi.fn()
}));
vi.mock('./store.svelte', () => ({ workspaceStore: store }));
vi.mock('./api', () => api);
vi.mock('./components/terminal/TerminalView.svelte', () => ({ default: () => ({}) }));

import { flushSync, mount, unmount } from 'svelte';
import TerminalPanel from './components/terminal/TerminalPanel.svelte';
import {
	bindWorkspaceShortcuts,
	formatScriptHotkey,
	isWorkspaceChordInTerminal,
	scriptHotkey
} from './shortcuts';
import {
	CANVAS_MIN_PX,
	clampTerminalHeight,
	TERMINAL_MIN_PX,
	terminalPanel
} from './terminalPanel.svelte';
import { KEPT_TERMINALS, keptTerminals, terminalTabs } from './terminalTabs';
import type { TerminalWindow } from './types';

function win(id: string, over: Partial<TerminalWindow> = {}): TerminalWindow {
	return { id, name: 'shell', cwd: '~/todo-app', command: 'bash', active: false, ...over };
}
function key(k: string, over: KeyboardEventInit = {}): KeyboardEvent {
	return new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...over });
}

const script = { id: 'sc-1', name: 'dev', command: 'npm run dev', hotkey: '1' };

beforeEach(async () => {
	vi.clearAllMocks();
	localStorage.clear();
	store.terminals = [];
	store.ports = [];
	terminalPanel.hide();
	terminalPanel.closing = null;
	api.getScripts.mockResolvedValue({ scripts: [script], detected: [] });
	api.runScript.mockResolvedValue({ window: win('@9', { script_id: 'sc-1' }) });
	await terminalPanel.loadScripts('todo-app');
});

describe('the terminal panel', () => {
	it('leaves room for the thread, and never gets too small to read', () => {
		expect(clampTerminalHeight(5000, 700)).toBe(700 - CANVAS_MIN_PX);
		expect(clampTerminalHeight(10, 900)).toBe(TERMINAL_MIN_PX);
		expect(clampTerminalHeight(300, 200)).toBe(TERMINAL_MIN_PX);
	});

	it('remembers its height', () => {
		terminalPanel.heightPx = 412;
		expect(localStorage.getItem('repose.ws.terminalHeightPx')).toBe('412');
	});

	it('closes no window when it hides', () => {
		store.terminals = [win('@1', { running: true, command: 'node' })];
		terminalPanel.show();
		terminalPanel.hide();
		expect(terminalPanel.open).toBe(false);
		expect(store.closeTerminalWindow).not.toHaveBeenCalled();
		expect(terminalPanel.runningCount).toBe(1);
	});

	it('asks before it closes a program on a daemon that never says one runs', async () => {
		api.getScripts.mockResolvedValue(null);
		await terminalPanel.loadScripts('todo-app');
		store.terminals = [win('main:1', { command: 'tmux' })];
		store.refreshTerminals.mockImplementationOnce(async () => {
			store.terminals = [win('main:1', { command: 'node' })];
			return undefined;
		});
		await terminalPanel.requestClose(win('main:1', { command: 'tmux' }));
		expect(terminalPanel.closing?.id).toBe('main:1');
		expect(store.closeTerminalWindow).not.toHaveBeenCalled();
		terminalPanel.closing = null;
		await terminalPanel.requestClose(win('main:0', { command: '-zsh' }));
		expect(store.closeTerminalWindow).toHaveBeenCalledWith('main:0');
	});

	it('sends no command to a daemon that would leave it out', async () => {
		api.getScripts.mockResolvedValue(null);
		await terminalPanel.loadScripts('todo-app');
		await terminalPanel.runCommand('npm test');
		expect(store.createTerminalWindow).not.toHaveBeenCalled();
	});

	it('asks before it closes a window where a program runs or serves', async () => {
		const idle = win('@1');
		const busy = win('@2', { running: true, command: 'node' });
		const serving = win('@3');
		store.terminals = [idle, busy, serving];
		store.ports = [{ port: 3001, http_ok: true, terminal_id: '@3' }];

		await terminalPanel.requestClose(idle);
		expect(store.closeTerminalWindow).toHaveBeenCalledWith('@1');

		for (const w of [busy, serving]) {
			await terminalPanel.requestClose(w);
			expect(terminalPanel.closing?.id).toBe(w.id);
		}
		expect(store.closeTerminalWindow).toHaveBeenCalledTimes(1);
	});

	it('finds the app of a terminal by the process that serves it', () => {
		store.ports = [
			{ port: 5432, http_ok: true, terminal_id: '@1' },
			{ port: 4000, http_ok: false, terminal_id: '@1' },
			{ port: 4321, http_ok: true, terminal_id: '@1' },
			{ port: 8080, http_ok: true, terminal_id: '@2' }
		];
		expect(terminalPanel.portOf(win('@1', { running: true }))?.port).toBe(4321);
		expect(terminalPanel.portOf(win('@7'))).toBeUndefined();
	});

	it("falls back to the script's own port only while the script runs", async () => {
		api.getScripts.mockResolvedValue({
			scripts: [{ ...script, preview_port: 8080 }],
			detected: []
		});
		await terminalPanel.loadScripts('todo-app');
		store.ports = [{ port: 8080, http_ok: true }];
		expect(terminalPanel.portOf(win('@1', { script_id: 'sc-1', running: true }))?.port).toBe(8080);
		expect(terminalPanel.portOf(win('@1', { script_id: 'sc-1' }))).toBeUndefined();
	});

	it("opens a command in a window of the thread's checkout", async () => {
		await terminalPanel.runCommand('npm run dev', { name: 'dev', cwd: 'web' });
		expect(store.createTerminalWindow).toHaveBeenCalledWith({
			cwd: '/home/dev/todo-app-wt/web',
			name: 'dev',
			command: 'npm run dev'
		});
		expect(terminalPanel.open).toBe(true);
	});

	it('hides scripts on a machine that has none of the routes', async () => {
		api.getScripts.mockResolvedValue(null);
		await terminalPanel.loadScripts('todo-app');
		expect(terminalPanel.scriptsSupported).toBe(false);
		expect(terminalPanel.scripts).toEqual([]);
	});

	it('drops the scripts of a machine that answers late', async () => {
		let answer: (v: unknown) => void = () => {};
		api.getScripts.mockReturnValueOnce(new Promise((r) => (answer = r)));
		const late = terminalPanel.loadScripts('old');
		await terminalPanel.loadScripts('todo-app');
		answer({ scripts: [], detected: [] });
		await late;
		expect(terminalPanel.scripts).toHaveLength(1);
	});
});

describe('terminal tabs', () => {
	it('says what tells the terminals apart', () => {
		const tabs = terminalTabs(
			[
				win('@1'),
				win('@2'),
				win('@3', { running: true, command: 'vim' }),
				win('@4', { name: 'dev', running: true, command: 'node' }),
				win('@5', { name: 'vim', running: true, command: 'vim' })
			],
			(w) => (w.id === '@4' ? 4321 : undefined),
			'todo-app'
		);
		expect(tabs.map((t) => `${t.name}|${t.detail}`)).toEqual([
			'shell 1|',
			'shell 2|',
			'shell|vim',
			'dev|:4321',
			'vim|'
		]);
	});

	it('names the folder only of a terminal outside the open checkout, and never relies on it', () => {
		const tabs = terminalTabs([win('@1'), win('@2', { cwd: '~/other' })], undefined, 'todo-app');
		expect(tabs.map((t) => `${t.name}|${t.detail}|${t.kind}`)).toEqual([
			'shell 1||none',
			'shell 2|other|folder'
		]);
	});
});

describe('keys and the terminal', () => {
	let unbind: () => void;
	let xterm: HTMLTextAreaElement;
	beforeEach(() => {
		document.body.innerHTML =
			'<textarea class="composer-input"></textarea><div class="xterm"><textarea></textarea></div>';
		xterm = document.querySelector('.xterm textarea')!;
		unbind = bindWorkspaceShortcuts({ terminal: terminalPanel });
	});
	afterEach(() => unbind());

	it('toggles with Ctrl+J and ⌘J, from the terminal too', () => {
		for (const mod of [{ ctrlKey: true }, { metaKey: true }]) {
			const e = key('j', mod);
			xterm.dispatchEvent(e);
			expect(terminalPanel.open).toBe(true);
			expect(e.defaultPrevented).toBe(true);
			document.dispatchEvent(key('j', mod));
			expect(terminalPanel.open).toBe(false);
		}
	});

	it('leaves Escape in the terminal to the program', () => {
		terminalPanel.show();
		for (let i = 0; i < 2; i++) {
			const e = key('Escape');
			xterm.dispatchEvent(e);
			expect(e.defaultPrevented).toBe(false);
		}
		expect(terminalPanel.open).toBe(true);
		expect(store.closeTopOverlay).not.toHaveBeenCalled();
		expect(store.cancelTurn).not.toHaveBeenCalled();
	});

	it('gives the focus back to the composer', async () => {
		terminalPanel.show();
		terminalPanel.hide();
		await vi.waitFor(() =>
			expect(document.activeElement?.classList.contains('composer-input')).toBe(true)
		);
	});

	it('leaves the composer alone when a shell ends by itself', async () => {
		terminalPanel.show();
		terminalPanel.ended('@1');
		await new Promise((r) => requestAnimationFrame(r));
		expect(terminalPanel.open).toBe(false);
		expect(document.activeElement?.classList.contains('composer-input')).toBe(false);
	});

	it('runs a script by its digit, and leaves digits with no script alone', async () => {
		const run = key('!', { code: 'Digit1', ctrlKey: true, shiftKey: true });
		document.querySelector('.composer-input')!.dispatchEvent(run);
		expect(run.defaultPrevented).toBe(true);
		await vi.waitFor(() => expect(store.showTerminalWindow).toHaveBeenCalled());
		expect(api.runScript).toHaveBeenCalledWith('todo-app', 'sc-1', {
			worktree: '/home/dev/todo-app-wt',
			restart: undefined
		});
		const none = key('@', { code: 'Digit2', ctrlKey: true, shiftKey: true });
		document.dispatchEvent(none);
		expect(none.defaultPrevented).toBe(false);
	});

	it('runs no script in the middle of typing', () => {
		const composer = document.querySelector<HTMLTextAreaElement>('.composer-input')!;
		composer.value = 'half a mess';
		const other = document.body.appendChild(document.createElement('input'));
		for (const at of [composer, xterm, other]) {
			const e = key('!', { code: 'Digit1', ctrlKey: true, shiftKey: true });
			at.dispatchEvent(e);
			expect(e.defaultPrevented).toBe(false);
		}
		expect(api.runScript).not.toHaveBeenCalled();
		expect(
			isWorkspaceChordInTerminal(key('!', { code: 'Digit1', ctrlKey: true, shiftKey: true }), false)
		).toBe(false);
	});

	it('takes few chords from the shell', () => {
		const takes = (e: KeyboardEvent, apple: boolean) => isWorkspaceChordInTerminal(e, apple);
		expect(takes(key('j', { ctrlKey: true }), false)).toBe(true);
		expect(takes(key('k', { ctrlKey: true }), false)).toBe(true);
		expect(takes(key('k', { metaKey: true }), true)).toBe(true);
		expect(takes(key('k', { ctrlKey: true }), true)).toBe(false);
		for (const k of ['c', 'd', 'r', 'a', 'b', 'n', 'Escape']) {
			expect(takes(key(k, { ctrlKey: true }), false)).toBe(false);
		}
		expect(takes(key('Escape'), false)).toBe(false);
	});

	it('uses Ctrl for scripts on a Mac, where ⌘⇧3 is a screenshot', () => {
		expect(scriptHotkey(key('#', { code: 'Digit3', metaKey: true, shiftKey: true }))).toBeNull();
		expect(scriptHotkey(key('#', { code: 'Digit3', ctrlKey: true, shiftKey: true }))).toBe('3');
		expect(formatScriptHotkey('3', true)).toBe('⌃⇧3');
		expect(formatScriptHotkey('3', false)).toBe('Ctrl+Shift+3');
	});
});

describe('the tabs', () => {
	let panel: ReturnType<typeof mount>;
	const tab = (id: string) => document.querySelector<HTMLElement>(`[data-window="${id}"]`)!;

	function open(mobile: boolean): void {
		store.terminals = [
			win('@1', { name: 'web', running: true }),
			win('@2'),
			win('@3', { name: 'server', running: true, script_id: 'sc-1' })
		];
		store.ports = [{ port: 3001, http_ok: true, terminal_id: '@3' }];
		store.activeTerminalId = '@1';
		terminalPanel.show();
		panel = mount(TerminalPanel, { target: document.body, props: { mobile } });
		flushSync();
	}

	beforeEach(() => {
		vi.stubGlobal(
			'ResizeObserver',
			class {
				observe() {}
				disconnect() {}
			}
		);
		Element.prototype.scrollIntoView = vi.fn();
		HTMLDialogElement.prototype.showModal ??= function () {
			this.open = true;
		};
		HTMLDialogElement.prototype.close ??= function () {
			this.open = false;
		};
	});
	afterEach(async () => {
		await unmount(panel);
		document.body.innerHTML = '';
		vi.unstubAllGlobals();
	});

	it('has a close button on the shown tab alone', () => {
		open(false);
		expect(tab('@1').querySelectorAll('button')).toHaveLength(2);
		for (const id of ['@2', '@3']) {
			const buttons = tab(id).querySelectorAll('button');
			expect(buttons).toHaveLength(1);
			expect(buttons[0].getAttribute('role')).toBe('tab');
		}
	});

	it('closes a tab from a middle click', async () => {
		open(false);
		tab('@2')
			.querySelector('button')!
			.dispatchEvent(new MouseEvent('auxclick', { button: 1, bubbles: true }));
		await vi.waitFor(() => expect(store.closeTerminalWindow).toHaveBeenCalledWith('@2'));
	});

	it('has a switcher on a phone, where each terminal can be shown or closed', async () => {
		open(true);
		expect(document.querySelector('[role="tablist"]')).toBeNull();
		const switcher = document.querySelector<HTMLElement>('[data-testid="terminal-switcher"]')!;
		switcher.click();
		flushSync();
		expect(document.querySelectorAll('[data-window]')).toHaveLength(3);
		tab('@2').querySelectorAll('button')[1].click();
		await vi.waitFor(() => expect(store.closeTerminalWindow).toHaveBeenCalledWith('@2'));
		tab('@3').querySelectorAll('button')[1].click();
		await vi.waitFor(() => expect(terminalPanel.closing?.id).toBe('@3'));
		tab('@3').querySelectorAll('button')[0].click();
		flushSync();
		expect(store.activeTerminalId).toBe('@3');
		expect(document.querySelector('[data-window]')).toBeNull();
	});

	it('shows a tab from a click on any part of it, and closes nothing', () => {
		open(false);
		for (const id of ['@2', '@3']) {
			for (const part of tab(id).querySelectorAll('*')) {
				store.activeTerminalId = '@1';
				part.dispatchEvent(new MouseEvent('click', { bubbles: true }));
				expect(store.activeTerminalId).toBe(id);
			}
		}
		expect(tab('@3').textContent).toContain(':3001');
		expect(store.closeTerminalWindow).not.toHaveBeenCalled();
		expect(terminalPanel.closing).toBeNull();
	});

	it('closes the shown tab from its button', async () => {
		open(false);
		tab('@1').querySelectorAll('button')[1].click();
		await vi.waitFor(() => expect(terminalPanel.closing).not.toBeNull());
	});
});

describe('the terminals that stay connected', () => {
	const all = ['@0', '@1', '@2', '@3', '@4'].map((id) => win(id));

	it('are the last ones shown, up to the cap', () => {
		let kept: string[] = [];
		for (const id of ['@0', '@1', '@2', '@3', '@1']) kept = keptTerminals(kept, id, all);
		expect(kept).toEqual(['@2', '@3', '@1']);
		expect(kept).toHaveLength(KEPT_TERMINALS);
	});

	it('leave when their window closes', () => {
		expect(keptTerminals(['@0', '@1'], '@1', [win('@1')])).toEqual(['@1']);
		expect(keptTerminals(['@0'], undefined, [])).toEqual([]);
	});
});
