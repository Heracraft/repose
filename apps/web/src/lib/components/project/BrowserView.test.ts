import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import type { Project, ViewTicket } from '$lib/api/types';

// The api client reads PUBLIC_API_URL at request time, which no Vitest
// run serves; the test drives the mint itself.
const mintBrowserView = vi.fn<(id: string) => Promise<ViewTicket>>();
vi.mock('$lib/api/client', () => ({
	mintBrowserView: (id: string) => mintBrowserView(id),
	viewStreamUrl: (path: string) => `wss://api.test${path}`
}));

/** The sockets the component opened, newest last. */
const sockets: FakeSocket[] = [];

class FakeSocket extends EventTarget {
	closed = false;
	constructor(readonly url: string) {
		super();
		sockets.push(this);
	}
	close() {
		this.closed = true;
	}
	/** The api's close frame: status 1000 and an outcome word as its reason. */
	end(reason: string) {
		this.dispatchEvent(new CloseEvent('close', { code: 1000, reason }));
	}
}

/** The RFB objects the component made, newest last. */
const views: FakeRFB[] = [];

class FakeRFB extends EventTarget {
	/** Every event type the component listened for. */
	readonly listening: string[] = [];
	disconnected = false;
	constructor(
		readonly target: HTMLElement,
		readonly channel: WebSocket,
		readonly options: Record<string, unknown>
	) {
		super();
		views.push(this);
	}
	addEventListener(type: string, cb: EventListenerOrEventListenerObject | null): void {
		this.listening.push(type);
		super.addEventListener(type, cb);
	}
	/** What the panel's Send handed the machine, in order. */
	readonly pasted: string[] = [];
	disconnect() {
		this.disconnected = true;
	}
	/** How often the view handed the keyboard to the machine's screen. */
	focused = 0;
	focus() {
		this.focused += 1;
	}
	/** The key events sent to the machine: "code:down" or "code:up". */
	readonly keys: string[] = [];
	sendKey(_keysym: number, code: string, down: boolean) {
		this.keys.push(`${code}:${down ? 'down' : 'up'}`);
	}
	clipboardPasteFrom(text: string) {
		this.pasted.push(text);
	}
}

vi.mock('@novnc/novnc', () => ({ default: FakeRFB }));

const { default: BrowserView } = await import('./BrowserView.svelte');

const project = { id: 'p1', slug: 'todo-app', state: 'running' } as Project;

const ticket: ViewTicket = {
	expires_at: new Date(Date.now() + 900_000).toISOString(),
	stream_path: '/v1/browser/stream',
	resting: false
};

let target: HTMLDivElement;
let view: Record<string, unknown> | undefined;

/** Mounts the tab's view and lets the mint and the import settle. */
async function open(p: Project = project) {
	target = document.createElement('div');
	document.body.appendChild(target);
	view = mount(BrowserView, {
		target,
		props: { project: p, openSocket: (url: string) => new FakeSocket(url) as unknown as WebSocket }
	});
	flushSync();
	await vi.advanceTimersByTimeAsync(0);
}

const line = () => target.querySelector('.line')?.textContent ?? '';
const resume = () => target.querySelector<HTMLButtonElement>('button');

beforeEach(() => {
	vi.useFakeTimers();
	sockets.length = 0;
	views.length = 0;
	mintBrowserView.mockReset();
	mintBrowserView.mockResolvedValue({ ...ticket });
});

afterEach(() => {
	if (view) unmount(view);
	view = undefined;
	target?.remove();
	vi.useRealTimers();
});

// The Browser tab mints once per connect and draws noVNC itself; a close
// the api explained is not reconnected to, because a reconnect mints and
// a mint is where a frozen machine wakes (DECISIONS I-1216).
describe('BrowserView', () => {
	it('mints once, opens the stream at the api, and draws frames', async () => {
		await open();
		expect(mintBrowserView).toHaveBeenCalledTimes(1);
		expect(sockets[0].url).toBe('wss://api.test/v1/browser/stream');
		// No credential of any kind goes with the connection: the stream
		// arrives past SecurityResult.
		expect(views[0].options).toEqual({ credentials: {}, shared: true });
		expect(views[0].channel).toBe(sockets[0]);
		expect(line()).toBe('Connecting…');

		views[0].dispatchEvent(new CustomEvent('connect', { detail: {} }));
		flushSync();
		expect(target.querySelector('.over')).toBeNull();
	});

	it('reconnects three times after a transport error, minting each time', async () => {
		await open();
		views[0].dispatchEvent(new CustomEvent('connect', { detail: {} }));

		for (const [n, wait] of [1000, 2000, 4000].entries()) {
			const v = views[views.length - 1];
			// A transport error closes with no reason word of the api's.
			sockets[sockets.length - 1].end('');
			v.dispatchEvent(new CustomEvent('disconnect', { detail: { clean: false } }));
			flushSync();
			expect(line(), `after error ${n + 1}`).toBe('Connecting…');
			expect(mintBrowserView, `before wait ${n + 1}`).toHaveBeenCalledTimes(n + 1);
			await vi.advanceTimersByTimeAsync(wait);
			expect(mintBrowserView, `after wait ${n + 1}`).toHaveBeenCalledTimes(n + 2);
		}

		// The fourth failure stops: four mints, and the button is the way back.
		sockets[sockets.length - 1].end('');
		views[views.length - 1].dispatchEvent(new CustomEvent('disconnect', { detail: {} }));
		flushSync();
		await vi.advanceTimersByTimeAsync(10_000);
		expect(mintBrowserView).toHaveBeenCalledTimes(4);
		expect(line()).toBeTruthy();
		expect(resume()?.textContent?.trim()).toBe('Resume view');
	});

	it('does not reconnect after an idle close, and resumes on the button', async () => {
		await open();
		views[0].dispatchEvent(new CustomEvent('connect', { detail: {} }));
		sockets[0].end('idle');
		views[0].dispatchEvent(new CustomEvent('disconnect', { detail: { clean: true } }));
		flushSync();
		await vi.advanceTimersByTimeAsync(60_000);
		expect(mintBrowserView).toHaveBeenCalledTimes(1);
		expect(line()).toContain('two minutes');

		resume()!.click();
		await vi.advanceTimersByTimeAsync(0);
		expect(mintBrowserView).toHaveBeenCalledTimes(2);
		expect(line()).toBe('Connecting…');
	});

	it('does not reconnect after the byte budget or the four-hour cap', async () => {
		for (const reason of ['budget', 'cap']) {
			await open();
			views[0].dispatchEvent(new CustomEvent('connect', { detail: {} }));
			sockets[0].end(reason);
			views[0].dispatchEvent(new CustomEvent('disconnect', { detail: {} }));
			flushSync();
			await vi.advanceTimersByTimeAsync(60_000);
			expect(mintBrowserView, reason).toHaveBeenCalledTimes(1);
			expect(resume()?.textContent?.trim(), reason).toBe('Resume view');
			unmount(view!);
			view = undefined;
			target.remove();
			mintBrowserView.mockClear();
			sockets.length = 0;
			views.length = 0;
		}
	});

	it('shows the desktop-off state for a machine the mint did not wake', async () => {
		mintBrowserView.mockResolvedValue({ ...ticket, resting: true });
		await open();
		expect(sockets).toHaveLength(0);
		expect(line()).toContain('todo-app');
		expect(line()).toContain('paused');
		expect(resume()?.textContent?.trim()).toBe('Resume view');
	});

	it('says it is waking a paused machine, then shows its screen', async () => {
		let answer!: (t: ViewTicket) => void;
		mintBrowserView.mockReturnValue(new Promise((r) => (answer = r)));
		await open({ ...project, resting: { since: new Date().toISOString() } });
		expect(line()).toBe('Resuming todo-app…');
		answer({ ...ticket });
		await vi.advanceTimersByTimeAsync(0);
		expect(line()).toBe('Connecting…');
		views[0].dispatchEvent(new CustomEvent('connect', { detail: {} }));
		flushSync();
		expect(target.querySelector('.over')).toBeNull();
	});

	it('says it is thawing a frozen machine, then shows its screen', async () => {
		let answer!: (t: ViewTicket) => void;
		mintBrowserView.mockReturnValue(new Promise((r) => (answer = r)));
		await open({ ...project, resting: { since: new Date().toISOString(), tier: 'frozen' } });
		expect(line()).toBe('Thawing todo-app…');
		answer({ ...ticket });
		await vi.advanceTimersByTimeAsync(0);
		expect(line()).toBe('Connecting…');
		views[0].dispatchEvent(new CustomEvent('connect', { detail: {} }));
		flushSync();
		expect(target.querySelector('.over')).toBeNull();
	});

	it('says in words why a frozen machine did not wake', async () => {
		const { ApiError } = await import('$lib/api/errors');
		const message = 'todo-app is frozen and cannot be woken now: its host is not connected';
		mintBrowserView.mockRejectedValue(
			new ApiError({ code: 'unavailable', message, detail: { reason: 'wake_failed' } }, 503, null)
		);
		await open({ ...project, resting: { since: new Date().toISOString() } });
		expect(line()).toBe(message);
		expect(resume()?.textContent?.trim()).toBe('Resume view');
	});

	it("shows the api's own sentence when the mint is refused", async () => {
		const { ApiError } = await import('$lib/api/errors');
		const message = 'todo-app already has a view open.';
		mintBrowserView.mockRejectedValue(new ApiError({ code: 'view_busy', message }, 409, null));
		await open();
		expect(sockets).toHaveLength(0);
		expect(line()).toBe(message);
	});

	// The clipboard is a panel and not a bridge (I-1216): the guest's own
	// viewer page moves both directions automatically, and a guest the
	// tenant has root on is what this path does not trust, so nothing here
	// moves without a click.
	describe('the clipboard panel', () => {
		/** Reaches frames, which is the only state the panel is drawn in. */
		async function watching() {
			await open();
			views[0].dispatchEvent(new Event('connect'));
			flushSync();
		}

		const field = () => target.querySelector<HTMLTextAreaElement>('[data-testid="view-paste"]');
		const out = () => target.querySelector('[data-testid="view-copied"]')?.textContent ?? '';
		/** Paste: one click sends the watcher's clipboard (I-2618). */
		const pasteNow = () =>
			target.querySelector<HTMLButtonElement>('[data-testid="view-paste-now"]');
		/** The control joined to it, which opens the box. */
		const box = () => target.querySelector<HTMLButtonElement>('[data-testid="view-paste-box"]');
		/** Gives the page a clipboard whose read answers as `read` does. */
		function clipboard(read: (() => Promise<string>) | undefined) {
			const readText = read ? vi.fn(read) : undefined;
			Object.defineProperty(navigator, 'clipboard', {
				configurable: true,
				value: readText ? { readText } : undefined
			});
			return readText;
		}
		const CTRL_V = ['ControlLeft:down', 'KeyV:down', 'KeyV:up', 'ControlLeft:up'];
		const button = (name: string) =>
			[...target.querySelectorAll<HTMLButtonElement>('button')].find(
				(b) => b.textContent?.trim() === name
			);

		it('is drawn only once frames are coming', async () => {
			await open();
			expect(pasteNow()).toBe(null);
			expect(box()).toBe(null);
			expect(field()).toBe(null);
			views[0].dispatchEvent(new Event('connect'));
			flushSync();
			expect(pasteNow()).not.toBe(null);
			box()!.click();
			flushSync();
			expect(field()).not.toBe(null);
			expect(box()!.getAttribute('aria-expanded')).toBe('true');
		});

		it('hands the machine the field text on Send, and nothing before', async () => {
			await watching();
			box()!.click();
			flushSync();
			const ta = field()!;
			ta.value = 'https://example.test/login';
			ta.dispatchEvent(new Event('input'));
			flushSync();
			// Typing alone moves nothing: the gesture is the whole rule.
			expect(views[0].pasted).toEqual([]);
			button('Send')!.click();
			flushSync();
			expect(views[0].pasted).toEqual(['https://example.test/login']);
		});

		it('an empty field sends nothing', async () => {
			await watching();
			box()!.click();
			flushSync();
			expect(button('Send')!.getAttribute('aria-disabled')).toBe('true');
			button('Send')!.click();
			flushSync();
			expect(views[0].pasted).toEqual([]);
		});

		it('what the machine copied lands in the page and not in the watcher clipboard', async () => {
			const writeText = vi.fn().mockResolvedValue(undefined);
			Object.defineProperty(navigator, 'clipboard', {
				configurable: true,
				value: { writeText }
			});
			await watching();
			expect(out()).toBe('');
			views[0].dispatchEvent(new CustomEvent('clipboard', { detail: { text: 'sk-secret' } }));
			flushSync();
			expect(out()).toBe('sk-secret');
			// The guest's own page would have written it by now; this one
			// waits for the Copy beside it (CopyButton, its own suite).
			expect(writeText).not.toHaveBeenCalled();
		});

		// I-2618: Paste is one click. The read happens inside it; a browser
		// that refuses the read, or has no text, opens the box instead.
		it('pastes the clipboard once on a click, where the machine cursor is, and hands it the keys', async () => {
			const readText = clipboard(async () => 'from the laptop');
			await watching();
			expect(readText).not.toHaveBeenCalled();
			pasteNow()!.click();
			await vi.advanceTimersByTimeAsync(0);
			flushSync();
			expect(readText).toHaveBeenCalledTimes(1);
			expect(views[0].pasted).toEqual(['from the laptop']);
			expect(views[0].keys).toEqual(CTRL_V);
			expect(views[0].focused).toBe(1);
			expect(field()).toBe(null);
		});

		it('opens the box, with nothing sent, when the read is refused, empty or missing', async () => {
			for (const read of [
				async () => Promise.reject(new DOMException('denied', 'NotAllowedError')),
				async () => '',
				undefined
			]) {
				clipboard(read);
				await watching();
				pasteNow()!.click();
				await vi.advanceTimersByTimeAsync(0);
				flushSync();
				expect(field()).not.toBe(null);
				expect(box()!.getAttribute('aria-expanded')).toBe('true');
				expect(views[0].pasted).toEqual([]);
				expect(views[0].keys).toEqual([]);
				unmount(view!);
				view = undefined;
				target.remove();
				views.length = 0;
			}
		});

		it('drops a second click while a read is out, and a read that answers after the view left', async () => {
			let answer: (text: string) => void = () => {};
			const readText = clipboard(() => new Promise<string>((r) => (answer = r)));
			await watching();
			pasteNow()!.click();
			pasteNow()!.click();
			expect(readText).toHaveBeenCalledTimes(1);
			const left = views[0];
			unmount(view!);
			view = undefined;
			answer('too late');
			await vi.advanceTimersByTimeAsync(0);
			expect(left.pasted).toEqual([]);
			expect(left.keys).toEqual([]);
		});

		it('closes an open box when the click pastes', async () => {
			clipboard(async () => 'text');
			await watching();
			box()!.click();
			flushSync();
			expect(field()).not.toBe(null);
			pasteNow()!.click();
			await vi.advanceTimersByTimeAsync(0);
			flushSync();
			expect(field()).toBe(null);
			expect(views[0].pasted).toEqual(['text']);
		});

		it('listens for the three events it handles, and no focus or visibility', async () => {
			await watching();
			expect(views[0].listening).toEqual(['connect', 'clipboard', 'disconnect']);
			// The two listeners the guest's page has and this one refuses,
			// pinned against the source: automatic either way is the attack.
			const code = readFileSync(join(__dirname, 'BrowserView.svelte'), 'utf8')
				.replace(/<!--[\s\S]*?-->/g, '')
				.replace(/^\s*\/\/.*$/gm, '');
			expect(code).not.toContain('visibilitychange');
			expect(code).not.toContain("addEventListener('focus'");
			// The page reaches the watcher's clipboard in one place, the read
			// inside Paste's click (I-2618), and never writes it: the one Copy
			// on screen is the site's CopyButton, on a click.
			expect(code.match(/navigator\.clipboard/g)).toHaveLength(1);
			expect(code).toContain('navigator.clipboard?.readText');
			expect(code).not.toContain('writeText');
			expect(code).toContain('CopyButton');
			// One paste call, reached from Paste, from Send and from the
			// watcher's own paste on the view (ENG-241), all gestures.
			expect(code.match(/clipboardPasteFrom/g)).toHaveLength(1);
			expect(code).toContain('onclick={() => void pasteClipboard()}');
			expect(code).toContain('onclick={send}');
			expect(code).toContain('onpaste={onPaste}');
		});
	});
});
