// A page and a machine's daemon are updated apart from each other, so each half here
// meets the other half's older version (docs/interfaces/workspace-terminal.md).
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({ env: { PUBLIC_API_URL: 'https://api.repose.test/v1' } }));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));

const xterm = vi.hoisted(() => ({
	last: null as null | {
		type(data: string): void;
		resizeTo(cols: number, rows: number): void;
		asks: ((data: string) => boolean)[];
	}
}));
vi.mock('@xterm/xterm', () => ({
	Terminal: class {
		cols = 100;
		rows = 30;
		options = {};
		modes = {};
		asks: (() => boolean)[] = [];
		#data: (data: string) => void = () => {};
		#resize: (size: { cols: number; rows: number }) => void = () => {};
		parser = {
			registerCsiHandler: (_: unknown, f: () => boolean) => this.asks.push(f),
			registerOscHandler: () => {},
			registerDcsHandler: () => {}
		};
		constructor() {
			xterm.last = this;
		}
		loadAddon() {}
		open() {}
		reset() {}
		focus() {}
		dispose() {}
		attachCustomKeyEventHandler() {}
		onData(f: (data: string) => void) {
			this.#data = f;
		}
		onBinary() {}
		onResize(f: (size: { cols: number; rows: number }) => void) {
			this.#resize = f;
		}
		write(_: Uint8Array, drawn: () => void) {
			setTimeout(drawn, 1);
		}
		resize() {}
		type(data: string) {
			this.#data(data);
		}
		resizeTo(cols: number, rows: number) {
			this.#resize({ cols, rows });
		}
	}
}));
vi.mock('@xterm/addon-fit', () => ({
	FitAddon: class {
		fit() {}
	}
}));
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }));
vi.mock('@xterm/addon-webgl', () => ({
	WebglAddon: class {
		onContextLoss() {}
	}
}));

import * as api from './api';
import { desktopPtyWsUrl } from './desktopBridge';
import { workspaceMode } from './mode.svelte';
import TerminalView from './components/terminal/TerminalView.svelte';

class Socket extends EventTarget {
	static OPEN = 1;
	static all: Socket[] = [];
	readyState = 0;
	binaryType = '';
	sent: (string | Uint8Array)[] = [];
	constructor(readonly url: string) {
		super();
		Socket.all.push(this);
	}
	send(data: string | Uint8Array) {
		this.sent.push(data);
	}
	close() {
		this.readyState = 3;
	}
	opens() {
		this.readyState = 1;
		this.dispatchEvent(new Event('open'));
	}
	says(data: string | ArrayBuffer) {
		this.dispatchEvent(new MessageEvent('message', { data }));
	}
	drops() {
		this.readyState = 3;
		this.dispatchEvent(new CloseEvent('close', { code: 1006 }));
	}
	texts(): { type: string; bytes?: number }[] {
		return this.sent.filter((d) => typeof d === 'string').map((d) => JSON.parse(d as string));
	}
	acks() {
		return this.texts().filter((m) => m.type === 'ack');
	}
}

describe('the terminal socket', () => {
	let view: ReturnType<typeof mount>;
	const socket = async (n: number) => {
		await vi.waitFor(() => expect(Socket.all).toHaveLength(n));
		return Socket.all[n - 1];
	};
	const prints = async (s: Socket, chunks: number, size: number) => {
		for (let i = 0; i < chunks; i += 1) s.says(new ArrayBuffer(size));
		await vi.advanceTimersByTimeAsync(400);
	};

	beforeEach(() => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		Socket.all = [];
		vi.stubGlobal('WebSocket', Socket);
		vi.stubGlobal(
			'ResizeObserver',
			class {
				observe() {}
				disconnect() {}
			}
		);
		view = mount(TerminalView, {
			target: document.body,
			props: { machine: 'm', windowId: 'main:0' }
		});
		flushSync();
	});
	afterEach(async () => {
		await unmount(view);
		vi.useRealTimers();
		vi.unstubAllGlobals();
	});

	it('sends an older daemon keys and resize, and nothing it would type into the shell', async () => {
		const s = await socket(1);
		s.opens();
		await prints(s, 5, 40_000);
		xterm.last!.type('ls\r');
		xterm.last!.resizeTo(90, 20);
		await vi.advanceTimersByTimeAsync(1000);
		expect(s.texts().map((m) => m.type)).toEqual(['resize', 'resize']);
		const typed = s.sent.filter((d) => typeof d !== 'string') as Uint8Array[];
		expect(typed.map((b) => new TextDecoder().decode(b))).toEqual(['ls\r']);
		// Its tmux is a plain client, whose questions this page answers.
		expect(xterm.last!.asks.some((asked) => asked(''))).toBe(false);
	});

	it('tells a daemon that said pane what it drew, and starts anew on the next socket', async () => {
		const s = await socket(1);
		s.opens();
		s.says('{"type":"pane"}');
		await prints(s, 5, 40_000);
		expect(s.acks().reduce((n, m) => n + m.bytes!, 0)).toBe(200_000);
		expect(xterm.last!.asks.every((asked) => asked(''))).toBe(true);

		// Drawn and not told yet when the socket goes: the next one hears nothing of it.
		s.says(new ArrayBuffer(500));
		s.drops();
		const next = await socket(2);
		next.opens();
		await prints(next, 5, 40_000);
		expect(next.texts().map((m) => m.type)).toEqual(['resize']);
		expect(xterm.last!.asks.some((asked) => asked(''))).toBe(false);
	});
});

describe('a terminal beside a list that changes', () => {
	it('keeps its socket when the machine sends the same windows again', async () => {
		Socket.all = [];
		vi.stubGlobal('WebSocket', Socket);
		vi.stubGlobal(
			'ResizeObserver',
			class {
				observe() {}
				disconnect() {}
			}
		);
		let win = $state.raw({ id: '@1' });
		const view = mount(TerminalView, {
			target: document.body,
			props: {
				machine: 'm',
				get windowId() {
					return win.id;
				}
			}
		});
		flushSync();
		await vi.waitFor(() => expect(Socket.all).toHaveLength(1));
		Socket.all[0].opens();

		win = { id: '@1' };
		flushSync();
		expect(Socket.all[0].readyState).toBe(Socket.OPEN);
		xterm.last!.type('x');
		expect(Socket.all[0].sent.at(-1)).toEqual(new TextEncoder().encode('x'));
		expect(Socket.all).toHaveLength(1);

		await unmount(view);
		vi.unstubAllGlobals();
	});
});

describe('the address of the terminal socket', () => {
	afterEach(() => {
		workspaceMode.setModeForTest('local');
		vi.unstubAllGlobals();
	});

	it('asks for the pane protocol everywhere', async () => {
		workspaceMode.setModeForTest('local');
		const urls = [
			api.ptyWsUrl('m', '@1', 100, 30),
			await api.preparePtyWsUrl('m', '@1', 100, 30),
			desktopPtyWsUrl('m', '@1', 100, 30)
		];
		for (const url of urls) {
			const q = new URL(url).searchParams;
			expect(Object.fromEntries(q)).toMatchObject({
				machine: 'm',
				window: '@1',
				cols: '100',
				rows: '30',
				proto: 'pane'
			});
		}
	});
});
