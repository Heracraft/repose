import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: '',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import * as apiClient from '$lib/api/client';
import { ApiError } from '$lib/api/errors';
import { VIEW_RETRIES } from '$lib/browserView';
import * as api from '$lib/workspace/api';
import { resetWorkspaceHost } from '$lib/workspace/host';
import { workspaceMode } from '$lib/workspace/mode.svelte';
import { RECONNECT_DELAYS_MS } from '$lib/workspace/reconnect';
import type { Machine } from '$lib/workspace/types';

class FakeWebSocket extends EventTarget {
	static readonly CONNECTING = 0;
	static readonly OPEN = 1;
	static readonly CLOSING = 2;
	static readonly CLOSED = 3;
	static instances: FakeWebSocket[] = [];

	readonly url: string;
	readyState = FakeWebSocket.OPEN;
	closeCalls = 0;

	constructor(url: string) {
		super();
		this.url = url;
		FakeWebSocket.instances.push(this);
	}

	close(): void {
		this.closeCalls += 1;
		this.readyState = FakeWebSocket.CLOSED;
	}

	serverClose(reason: string, code = 1000): void {
		this.readyState = FakeWebSocket.CLOSED;
		this.dispatchEvent(new CloseEvent('close', { code, reason }));
	}
}

class FakeRFB extends EventTarget {
	static instances: FakeRFB[] = [];
	static autoConnect = true;

	readonly target: HTMLElement;
	readonly ws: FakeWebSocket;
	readonly screenNode: HTMLDivElement;
	scaleViewport = false;
	resizeSession = false;
	clipViewport = false;
	qualityLevel = 6;
	compressionLevel = 2;
	showDotCursor = false;
	focusOnClick = false;
	viewOnly = false;
	background = '';
	disconnectCalls = 0;

	constructor(target: HTMLElement, ws: FakeWebSocket) {
		super();
		this.target = target;
		this.ws = ws;
		this.screenNode = document.createElement('div');
		target.append(this.screenNode);
		FakeRFB.instances.push(this);
		if (FakeRFB.autoConnect) {
			queueMicrotask(() => {
				if (this.disconnectCalls === 0) {
					this.dispatchEvent(new Event('connect'));
				}
			});
		}
	}

	disconnect(): void {
		this.disconnectCalls += 1;
		this.screenNode.remove();
	}

	dropFromServer(reason: string, code = 1000): void {
		this.ws.serverClose(reason, code);
		this.screenNode.remove();
		this.dispatchEvent(new CustomEvent('disconnect', { detail: { clean: code === 1000 } }));
	}

	clipboardPasteFrom(): void {}
	sendKey(): void {}
}

vi.mock('@novnc/novnc', () => ({
	default: FakeRFB
}));

function makeMachine(slug: string, overrides: Partial<Machine> = {}): Machine {
	return {
		slug,
		name: slug,
		state: 'running',
		size: 'small',
		is_local: false,
		memory_mb: 4096,
		memory_used_mb: 512,
		disk_gb: 40,
		disk_used_gb: 8,
		keep_awake: false,
		default_repo: `/home/dev/${slug}`,
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 1,
		...overrides
	};
}

function createReactiveStore() {
	let machines = $state<Machine[]>([makeMachine('kanali'), makeMachine('izma')]);
	let activeMachineSlug = $state<string>('kanali');
	let health = $state<
		{ ok: boolean; mode: 'local' | 'hosted'; local_machine: string; preview_origin: string } | undefined
	>({
		ok: true,
		mode: 'hosted',
		local_machine: '',
		preview_origin: ''
	});
	let mobileTab = $state<string>('preview');

	return {
		get machines() {
			return machines;
		},
		set machines(next: Machine[]) {
			machines = next;
		},
		get activeMachineSlug() {
			return activeMachineSlug;
		},
		set activeMachineSlug(next: string) {
			activeMachineSlug = next;
		},
		get activeMachine(): Machine | undefined {
			return machines.find((m) => m.slug === activeMachineSlug);
		},
		get health() {
			return health;
		},
		set health(
			next:
				| { ok: boolean; mode: 'local' | 'hosted'; local_machine: string; preview_origin: string }
				| undefined
		) {
			health = next;
		},
		get mobileTab() {
			return mobileTab;
		},
		set mobileTab(next: string) {
			mobileTab = next;
		},
		runLifecycle: vi.fn(async () => {}),
		attachToComposer: vi.fn(),
		injectComposerContext: vi.fn()
	};
}

let mockStore!: ReturnType<typeof createReactiveStore>;

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get(_target, prop) {
				return mockStore[prop as keyof typeof mockStore];
			},
			set(_target, prop, value) {
				(mockStore as unknown as Record<PropertyKey, unknown>)[prop] = value;
				return true;
			}
		}
	)
}));

import MachineBrowserView from './MachineBrowserView.svelte';

async function settle(): Promise<void> {
	flushSync();
	for (let i = 0; i < 6; i += 1) {
		await new Promise((r) => setTimeout(r, 0));
		flushSync();
	}
}

describe('MachineBrowserView connection stability', () => {
	let target: HTMLDivElement;
	let instance: Record<string, unknown> | null = null;
	const origWebSocket = globalThis.WebSocket;

	beforeEach(() => {
		FakeWebSocket.instances = [];
		FakeRFB.instances = [];
		FakeRFB.autoConnect = true;
		api.clearHostedBrowserViewCache();
		workspaceMode.setModeForTest('detecting');
		mockStore = createReactiveStore();
		Object.defineProperty(globalThis, 'WebSocket', {
			writable: true,
			configurable: true,
			value: FakeWebSocket
		});
		Object.defineProperty(window, 'matchMedia', {
			writable: true,
			configurable: true,
			value: vi.fn((query: string) => ({
				matches: false,
				media: query,
				onchange: null,
				addEventListener: vi.fn(),
				removeEventListener: vi.fn(),
				addListener: vi.fn(),
				removeListener: vi.fn(),
				dispatchEvent: vi.fn(() => false)
			}))
		});
		target = document.createElement('div');
		document.body.appendChild(target);
		resetWorkspaceHost();
	});

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target.remove();
		resetWorkspaceHost();
		api.clearHostedBrowserViewCache();
		workspaceMode.setModeForTest('detecting');
		FakeRFB.autoConnect = true;
		vi.useRealTimers();
		vi.restoreAllMocks();
		Object.defineProperty(globalThis, 'WebSocket', {
			writable: true,
			configurable: true,
			value: origWebSocket
		});
	});

	it('does not disconnect or reconnect when fleet polling replaces activeMachine with a new object reference', async () => {
		const prepSpy = vi
			.spyOn(api, 'prepareBrowserStream')
			.mockResolvedValue({ available: true, bridge_active: false });
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(api, 'browserWsUrl').mockImplementation((m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`);

		instance = mount(MachineBrowserView, { target });
		await settle();

		expect(FakeRFB.instances).toHaveLength(1);
		expect(FakeWebSocket.instances).toHaveLength(1);
		expect(prepSpy).toHaveBeenCalledTimes(1);

		// Simulate periodic fleet polls / SSE machine snapshots replacing the machines array
		// with fresh object instances while the machine remains running and reachable.
		for (let i = 0; i < 4; i += 1) {
			mockStore.machines = [
				makeMachine('kanali', { memory_used_mb: 512 + i * 16, active_ports: i }),
				makeMachine('izma')
			];
			await settle();
		}

		expect(FakeRFB.instances).toHaveLength(1);
		expect(FakeRFB.instances[0].disconnectCalls).toBe(0);
		expect(FakeWebSocket.instances).toHaveLength(1);
		expect(FakeWebSocket.instances[0].closeCalls).toBe(0);
		expect(prepSpy).toHaveBeenCalledTimes(1);
	});

	it('reconnects when switching machines and disconnects when a machine rests or becomes remote-unreachable', async () => {
		const prepSpy = vi
			.spyOn(api, 'prepareBrowserStream')
			.mockResolvedValue({ available: true, bridge_active: false });
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(api, 'browserWsUrl').mockImplementation((m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`);

		instance = mount(MachineBrowserView, { target });
		await settle();

		expect(FakeRFB.instances).toHaveLength(1);
		expect(FakeWebSocket.instances[0].url).toContain('machine=kanali');

		// Switch active machine -> tears down kanali and connects to izma.
		mockStore.activeMachineSlug = 'izma';
		await settle();

		expect(FakeRFB.instances).toHaveLength(2);
		expect(FakeRFB.instances[0].disconnectCalls).toBe(1);
		expect(FakeWebSocket.instances[1].url).toContain('machine=izma');

		// Machine goes resting -> disconnects and does not reconnect.
		mockStore.machines = [
			makeMachine('kanali'),
			makeMachine('izma', { resting: { tier: 'paused', since: '2026-12-18T19:00:00Z' } })
		];
		await settle();

		expect(FakeRFB.instances).toHaveLength(2);
		expect(FakeRFB.instances[1].disconnectCalls).toBe(1);

		// Machine wakes back up -> reconnects once.
		mockStore.machines = [makeMachine('kanali'), makeMachine('izma')];
		await settle();

		expect(FakeRFB.instances).toHaveLength(3);
		expect(prepSpy).toHaveBeenCalledTimes(3);

		// Health switches to local mode while viewing a remote machine -> disconnects cleanly.
		mockStore.health = { ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' };
		await settle();

		expect(FakeRFB.instances).toHaveLength(3);
		expect(FakeRFB.instances[2].disconnectCalls).toBe(1);
		expect(target.textContent).toContain('Browser unavailable on izma');
	});

	it('manual reload reconnects once with a single browser status check', async () => {
		const prepSpy = vi
			.spyOn(api, 'prepareBrowserStream')
			.mockResolvedValue({ available: true, bridge_active: false });
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(api, 'browserWsUrl').mockImplementation((m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`);

		instance = mount(MachineBrowserView, { target });
		await settle();

		expect(FakeRFB.instances).toHaveLength(1);
		expect(prepSpy).toHaveBeenCalledTimes(1);

		const reloadBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Reload browser stream"]');
		expect(reloadBtn).not.toBeNull();
		reloadBtn!.click();
		await settle();

		expect(FakeRFB.instances).toHaveLength(2);
		expect(FakeRFB.instances[0].disconnectCalls).toBe(1);
		expect(prepSpy).toHaveBeenCalledTimes(2);
	});
});

describe('MachineBrowserView hosted and local reconnect policy', () => {
	let target: HTMLDivElement;
	let instance: Record<string, unknown> | null = null;
	const origWebSocket = globalThis.WebSocket;
	const origFetch = globalThis.fetch;

	beforeEach(() => {
		vi.useFakeTimers({
			toFake: ['setTimeout', 'clearTimeout', 'Date', 'setInterval', 'clearInterval', 'requestAnimationFrame']
		});
		FakeWebSocket.instances = [];
		FakeRFB.instances = [];
		FakeRFB.autoConnect = true;
		api.clearHostedBrowserViewCache();
		workspaceMode.setModeForTest('detecting');
		mockStore = createReactiveStore();
		Object.defineProperty(globalThis, 'WebSocket', {
			writable: true,
			configurable: true,
			value: FakeWebSocket
		});
		Object.defineProperty(window, 'matchMedia', {
			writable: true,
			configurable: true,
			value: vi.fn((query: string) => ({
				matches: false,
				media: query,
				onchange: null,
				addEventListener: vi.fn(),
				removeEventListener: vi.fn(),
				addListener: vi.fn(),
				removeListener: vi.fn(),
				dispatchEvent: vi.fn(() => false)
			}))
		});
		target = document.createElement('div');
		document.body.appendChild(target);
		resetWorkspaceHost();
	});

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target.remove();
		resetWorkspaceHost();
		api.clearHostedBrowserViewCache();
		workspaceMode.setModeForTest('detecting');
		FakeRFB.autoConnect = true;
		globalThis.fetch = origFetch;
		vi.useRealTimers();
		vi.restoreAllMocks();
		Object.defineProperty(globalThis, 'WebSocket', {
			writable: true,
			configurable: true,
			value: origWebSocket
		});
	});

	function findOverlayButton(): HTMLButtonElement | null {
		return target.querySelector<HTMLButtonElement>('.ws-browser-overlay button');
	}

	async function flushFake(): Promise<void> {
		for (let i = 0; i < 6; i += 1) {
			await vi.advanceTimersByTimeAsync(0);
			flushSync();
		}
	}

	it('stops without reconnecting or re-minting after deliberate API closes (idle, cap, budget, too_large) and resumes on click', async () => {
		workspaceMode.setModeForTest('hosted');
		vi.spyOn(workspaceMode, 'projectIdForSlug').mockReturnValue('proj-1');
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(apiClient, 'viewStreamUrl').mockImplementation((p) => `wss://api.test${p}`);
		const mintSpy = vi.spyOn(apiClient, 'mintBrowserView').mockResolvedValue({
			expires_at: '2027-01-01T00:15:00Z',
			stream_path: '/v1/browser/stream',
			resting: false
		});

		for (const reason of ['idle', 'cap', 'budget', 'too_large'] as const) {
			mintSpy.mockClear();
			FakeRFB.instances = [];
			FakeWebSocket.instances = [];
			api.clearHostedBrowserViewCache();

			instance = mount(MachineBrowserView, { target });
			await flushFake();
			expect(mintSpy, reason).toHaveBeenCalledTimes(1);
			expect(FakeRFB.instances, reason).toHaveLength(1);

			FakeRFB.instances[0].dropFromServer(reason);
			await vi.advanceTimersByTimeAsync(60 * 60_000);
			flushSync();

			expect(mintSpy, `${reason} must not re-mint`).toHaveBeenCalledTimes(1);
			expect(FakeRFB.instances, `${reason} must not reopen stream`).toHaveLength(1);
			expect(target.querySelector('.ws-browser-state-card'), reason).toBeNull();
			const resumeBtn = findOverlayButton();
			expect(resumeBtn?.textContent?.trim(), reason).toBe('Resume view');

			// Clicking Resume view mints a fresh ticket even inside the 15s cache window.
			resumeBtn!.click();
			await flushFake();
			expect(mintSpy, `${reason} resume`).toHaveBeenCalledTimes(2);
			expect(FakeRFB.instances, `${reason} resume stream`).toHaveLength(2);

			unmount(instance);
			instance = null;
		}
	});

	it('retries hosted transport breaks only VIEW_RETRIES times with fresh mints and then stops with Resume view', async () => {
		workspaceMode.setModeForTest('hosted');
		vi.spyOn(workspaceMode, 'projectIdForSlug').mockReturnValue('proj-1');
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(apiClient, 'viewStreamUrl').mockImplementation((p) => `wss://api.test${p}`);
		const mintSpy = vi.spyOn(apiClient, 'mintBrowserView').mockResolvedValue({
			expires_at: '2027-01-01T00:15:00Z',
			stream_path: '/v1/browser/stream',
			resting: false
		});

		instance = mount(MachineBrowserView, { target });
		await flushFake();
		expect(mintSpy).toHaveBeenCalledTimes(1);

		// Subsequent connections drop before connecting (simulating an unreachable stream).
		FakeRFB.autoConnect = false;
		for (const [idx, waitMs] of VIEW_RETRIES.entries()) {
			FakeRFB.instances[FakeRFB.instances.length - 1].dropFromServer('', 1006);
			flushSync();
			expect(mintSpy, `before retry ${idx + 1}`).toHaveBeenCalledTimes(idx + 1);
			await vi.advanceTimersByTimeAsync(waitMs);
			flushSync();
			expect(mintSpy, `after retry ${idx + 1}`).toHaveBeenCalledTimes(idx + 2);
		}

		// The 4th failure stops permanently instead of burning the hourly mint cap.
		FakeRFB.instances[FakeRFB.instances.length - 1].dropFromServer('', 1006);
		await vi.advanceTimersByTimeAsync(60_000);
		flushSync();

		expect(mintSpy).toHaveBeenCalledTimes(1 + VIEW_RETRIES.length);
		expect(findOverlayButton()?.textContent?.trim()).toBe('Resume view');
	});

	it('stops without retrying when hosted mint is refused or reports the machine resting', async () => {
		workspaceMode.setModeForTest('hosted');
		vi.spyOn(workspaceMode, 'projectIdForSlug').mockReturnValue('proj-1');
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(apiClient, 'viewStreamUrl').mockImplementation((p) => `wss://api.test${p}`);
		const msg = 'You opened the browser view 10 times this hour. Try again in 30 minutes.';
		const mintSpy = vi
			.spyOn(apiClient, 'mintBrowserView')
			.mockRejectedValueOnce(new ApiError({ code: 'rate_limited', message: msg }, 429, null));

		instance = mount(MachineBrowserView, { target });
		await flushFake();
		await vi.advanceTimersByTimeAsync(60_000);
		flushSync();

		expect(mintSpy).toHaveBeenCalledTimes(1);
		expect(FakeWebSocket.instances).toHaveLength(0);
		expect(target.querySelector('.ws-browser-state-card')).toBeNull();
		expect(target.querySelector('.ws-browser-status')?.textContent).toBe(msg);
		expect(findOverlayButton()?.textContent?.trim()).toBe('Resume view');

		// Resting ticket stops without opening a WebSocket or retrying.
		mintSpy.mockResolvedValueOnce({
			expires_at: '2027-01-01T00:15:00Z',
			stream_path: '/v1/browser/stream',
			resting: true
		});
		findOverlayButton()!.click();
		await flushFake();
		await vi.advanceTimersByTimeAsync(60_000);
		flushSync();

		expect(mintSpy).toHaveBeenCalledTimes(2);
		expect(FakeWebSocket.instances).toHaveLength(0);
		expect(findOverlayButton()?.textContent?.trim()).toBe('Resume view');
	});

	it('in local mode, keeps retrying across RECONNECT_DELAYS_MS when the daemon refuses /browser/tabs and reconnects once it returns', async () => {
		workspaceMode.setModeForTest('local');
		mockStore.machines = [makeMachine('kanali', { is_local: true })];
		mockStore.health = { ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' };
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		let daemonUp = true;
		let tabsCalls = 0;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
			const url = String(input);
			if (url.includes('/browser/tabs')) {
				tabsCalls += 1;
				if (!daemonUp) return new Response('bad gateway', { status: 502 });
				return new Response(JSON.stringify({ available: true, bridge_active: false, tabs: [] }), {
					status: 200,
					headers: { 'Content-Type': 'application/json' }
				});
			}
			return new Response('{}', { status: 200 });
		}) as typeof fetch;

		instance = mount(MachineBrowserView, { target });
		await flushFake();
		expect(FakeRFB.instances).toHaveLength(1);
		expect(tabsCalls).toBe(1);

		// Daemon goes away (restart / crash): first tries get 502.
		daemonUp = false;
		FakeRFB.instances[0].dropFromServer('', 1006);
		flushSync();

		// After 1.2s of refused tries, the pane must still hold its picture and keep retrying (not give up at 0.25s).
		await vi.advanceTimersByTimeAsync(1_200);
		flushSync();
		expect(tabsCalls).toBeGreaterThanOrEqual(4);
		expect(target.querySelector('.ws-browser-still')).not.toBeNull();
		expect(target.querySelector('.ws-browser-state-card')).toBeNull();
		expect(target.querySelector('.ws-browser-overlay')).toBeNull();

		// Daemon comes back: the next retry opens a fresh stream automatically.
		daemonUp = true;
		await vi.advanceTimersByTimeAsync(2_000);
		flushSync();
		expect(FakeRFB.instances).toHaveLength(2);
		expect(target.querySelector('.ws-browser-overlay')).toBeNull();

		// If the daemon stays down past the full ~15 s window, the pane disconnects cleanly.
		daemonUp = false;
		FakeRFB.instances[1].dropFromServer('', 1006);
		const totalBackoff = RECONNECT_DELAYS_MS.reduce((a, b) => a + b, 0);
		await vi.advanceTimersByTimeAsync(totalBackoff - 500);
		flushSync();
		expect(target.querySelector('.ws-browser-overlay')).toBeNull();

		await vi.advanceTimersByTimeAsync(1_000);
		flushSync();
		expect(target.querySelector('.ws-browser-overlay')).not.toBeNull();
		expect(target.querySelector('.ws-browser-still')).toBeNull();
		expect(findOverlayButton()?.textContent?.trim()).toBe('Reconnect browser');
	});

	it('in local mode, stops immediately when the daemon explicitly answers available: false', async () => {
		workspaceMode.setModeForTest('local');
		mockStore.machines = [makeMachine('kanali', { is_local: true })];
		mockStore.health = { ok: true, mode: 'local', local_machine: 'kanali', preview_origin: '' };
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		let available = true;
		let tabsCalls = 0;
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
			const url = String(input);
			if (url.includes('/browser/tabs')) {
				tabsCalls += 1;
				return new Response(JSON.stringify({ available, bridge_active: false, tabs: [] }), {
					status: 200,
					headers: { 'Content-Type': 'application/json' }
				});
			}
			return new Response('{}', { status: 200 });
		}) as typeof fetch;

		instance = mount(MachineBrowserView, { target });
		await flushFake();
		expect(FakeRFB.instances).toHaveLength(1);
		expect(tabsCalls).toBe(1);

		available = false;
		FakeRFB.instances[0].dropFromServer('', 1006);
		await vi.advanceTimersByTimeAsync(500);
		flushSync();
		expect(tabsCalls).toBe(2);
		expect(target.querySelector('.ws-browser-state-card')).not.toBeNull();

		// Must not keep polling once the daemon answered available: false.
		await vi.advanceTimersByTimeAsync(20_000);
		flushSync();
		expect(tabsCalls).toBe(2);
	});
});
