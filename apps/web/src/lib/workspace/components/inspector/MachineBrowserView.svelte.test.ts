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
import { registerWorkspaceHost, resetWorkspaceHost, webHost } from '$lib/workspace/host';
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

	clipboardPasted: string[] = [];

	clipboardPasteFrom(text: string): void {
		this.clipboardPasted.push(text);
	}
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

	it('closes the side panel without re-minting when Chromium exits on a clean stream close (I-2770)', async () => {
		workspaceMode.setModeForTest('hosted');
		vi.spyOn(workspaceMode, 'projectIdForSlug').mockReturnValue('proj-1');
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(apiClient, 'viewStreamUrl').mockImplementation((p) => `wss://api.test${p}`);
		const mintSpy = vi.spyOn(apiClient, 'mintBrowserView').mockResolvedValue({
			expires_at: '2027-01-01T00:15:00Z',
			stream_path: '/v1/browser/stream',
			resting: false
		});
		const statusSpy = vi.spyOn(api, 'fetchBrowserRunningStatus').mockResolvedValue(false);
		const onClose = vi.fn();

		instance = mount(MachineBrowserView, { target, props: { onClose } });
		await flushFake();
		expect(mintSpy).toHaveBeenCalledTimes(1);
		expect(FakeRFB.instances).toHaveLength(1);

		// Xvnc stops after user closes the last Chrome window -> clean close 1000 ("closed").
		FakeRFB.instances[0].dropFromServer('closed', 1000);
		await flushFake();
		await vi.advanceTimersByTimeAsync(60_000);
		flushSync();

		expect(statusSpy).toHaveBeenCalledTimes(1);
		expect(statusSpy).toHaveBeenCalledWith('kanali', expect.any(AbortSignal));
		expect(onClose).toHaveBeenCalledTimes(1);
		expect(mintSpy).toHaveBeenCalledTimes(1);
		expect(FakeRFB.instances).toHaveLength(1);
	});

	it('reconnects normally on a clean stream close when Chromium is still running or probe is unsupported (I-2770)', async () => {
		workspaceMode.setModeForTest('hosted');
		vi.spyOn(workspaceMode, 'projectIdForSlug').mockReturnValue('proj-1');
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(apiClient, 'viewStreamUrl').mockImplementation((p) => `wss://api.test${p}`);
		const mintSpy = vi.spyOn(apiClient, 'mintBrowserView').mockResolvedValue({
			expires_at: '2027-01-01T00:15:00Z',
			stream_path: '/v1/browser/stream',
			resting: false
		});
		const statusSpy = vi.spyOn(api, 'fetchBrowserRunningStatus').mockResolvedValueOnce(true).mockResolvedValueOnce(null);
		const onClose = vi.fn();

		instance = mount(MachineBrowserView, { target, props: { onClose } });
		await flushFake();
		expect(mintSpy).toHaveBeenCalledTimes(1);

		// 1. Clean close while Chromium is still running -> reconnects, does not close panel.
		FakeRFB.instances[0].dropFromServer('closed', 1000);
		await flushFake();
		expect(statusSpy).toHaveBeenCalledTimes(1);
		expect(onClose).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(VIEW_RETRIES[0]);
		await flushFake();
		expect(mintSpy).toHaveBeenCalledTimes(2);
		expect(FakeRFB.instances).toHaveLength(2);

		// 2. Clean close against an older daemon (probe returns null) -> reconnects, does not close panel.
		FakeRFB.instances[1].dropFromServer('closed', 1000);
		await flushFake();
		expect(statusSpy).toHaveBeenCalledTimes(2);
		expect(onClose).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(VIEW_RETRIES[0]);
		await flushFake();
		expect(mintSpy).toHaveBeenCalledTimes(3);
		expect(FakeRFB.instances).toHaveLength(3);
	});

	it('closes pop-out browser window and returns mobile tab to chat when Chromium exits (I-2770)', async () => {
		vi.spyOn(api, 'prepareBrowserStream').mockResolvedValue({
			available: true,
			bridge_active: false
		});
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(api, 'browserWsUrl').mockImplementation(
			(m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`
		);
		vi.spyOn(api, 'fetchBrowserRunningStatus').mockResolvedValue(false);

		// 1. Pop-out browser window closes itself cleanly via window.close().
		const closeSpy = vi.spyOn(window, 'close').mockImplementation(() => {});
		registerWorkspaceHost({
			...webHost,
			kind: 'desktop',
			capabilities: { ...webHost.capabilities, browserPopout: true },
			getPopoutTarget: () => ({ kind: 'browser', machine: 'kanali' })
		});
		instance = mount(MachineBrowserView, { target });
		await flushFake();
		FakeRFB.instances[0].dropFromServer('', 1000);
		await flushFake();
		expect(closeSpy).toHaveBeenCalledTimes(1);
		unmount(instance);
		instance = null;
		resetWorkspaceHost();

		// 2. Mobile viewport returns to chat tab instead of stranding a black screen.
		Object.defineProperty(window, 'matchMedia', {
			writable: true,
			configurable: true,
			value: vi.fn((query: string) => ({
				matches: query === 'max-width: 767.98px' || query === '(max-width: 767.98px)',
				media: query,
				onchange: null,
				addEventListener: vi.fn(),
				removeEventListener: vi.fn(),
				addListener: vi.fn(),
				removeListener: vi.fn(),
				dispatchEvent: vi.fn(() => false)
			}))
		});
		mockStore.mobileTab = 'preview';
		instance = mount(MachineBrowserView, { target });
		await flushFake();
		FakeRFB.instances[FakeRFB.instances.length - 1].dropFromServer('', 1000);
		await flushFake();
		expect(mockStore.mobileTab).toBe('chat');
	});

	it('fetchBrowserRunningStatus returns running boolean passively and null on 404 or missing field', async () => {
		workspaceMode.setModeForTest('local');
		let nextResp: Response = new Response(
			JSON.stringify({ available: true, running: false, bridge_active: false }),
			{ status: 200, headers: { 'Content-Type': 'application/json' } }
		);
		const fetchSpy = vi.fn(async () => nextResp);
		globalThis.fetch = fetchSpy as typeof fetch;

		expect(await api.fetchBrowserRunningStatus('kanali')).toBe(false);
		expect(String((fetchSpy.mock.calls[0] as unknown[])[0])).toContain('/machines/kanali/browser/status');

		nextResp = new Response(
			JSON.stringify({ available: true, running: true, bridge_active: false }),
			{ status: 200, headers: { 'Content-Type': 'application/json' } }
		);
		expect(await api.fetchBrowserRunningStatus('kanali')).toBe(true);

		// Older daemon (404) or missing running field returns null so callers do not falsely close the panel.
		nextResp = new Response('not found', { status: 404 });
		expect(await api.fetchBrowserRunningStatus('kanali')).toBeNull();

		nextResp = new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
		expect(await api.fetchBrowserRunningStatus('kanali')).toBeNull();
	});
});

describe('MachineBrowserView headerless floating controls', () => {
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
		vi.restoreAllMocks();
		Object.defineProperty(globalThis, 'WebSocket', {
			writable: true,
			configurable: true,
			value: origWebSocket
		});
	});

	it('renders headerless with always-interactive RFB (viewOnly = false) and compact icon-only controls', async () => {
		vi.spyOn(api, 'prepareBrowserStream').mockResolvedValue({
			available: true,
			bridge_active: true
		});
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(true);
		vi.spyOn(api, 'browserWsUrl').mockImplementation(
			(m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`
		);
		const onClose = vi.fn();
		const onToggleFullWidth = vi.fn();

		instance = mount(MachineBrowserView, {
			target,
			props: { onClose, onToggleFullWidth, fullWidth: false }
		});
		await settle();

		// Truly headerless: no slab header, no "Browser" title, no "Take control" / "You're controlling" toggle.
		expect(target.querySelector('.ws-browser-header')).toBeNull();
		expect(target.querySelector('.ws-browser-title')).toBeNull();
		expect(target.querySelector('.ws-control-pill')).toBeNull();
		expect(target.textContent).not.toContain('Take control');
		expect(target.textContent).not.toContain("You're controlling");

		// RFB is always interactive.
		expect(FakeRFB.instances).toHaveLength(1);
		expect(FakeRFB.instances[0].viewOnly).toBe(false);

		// Floating group renders compact icon-only controls + subtle Bridge badge.
		const dock = target.querySelector('[role="group"][aria-label="Browser controls"]');
		expect(dock).not.toBeNull();
		expect(target.querySelector('.ws-bridge-badge')?.textContent?.trim()).toBe('Bridge');

		const screenshotBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label="Capture screenshot and ask agent"]'
		);
		const clipboardBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Clipboard"]');
		const reloadBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label="Reload browser stream"]'
		);
		const fullscreenBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label="Fullscreen browser"]'
		);
		const tuckBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label="Minimize browser controls"]'
		);
		const expandBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label="Expand panel width"]'
		);
		const closeBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Close panel"]');

		expect(screenshotBtn).not.toBeNull();
		expect(screenshotBtn?.textContent?.trim()).toBe('');
		expect(clipboardBtn).not.toBeNull();
		expect(clipboardBtn?.textContent?.trim()).toBe('');
		expect(reloadBtn).not.toBeNull();
		expect(fullscreenBtn).not.toBeNull();
		expect(tuckBtn).not.toBeNull();
		expect(expandBtn).not.toBeNull();
		expect(closeBtn).not.toBeNull();
		expect(expandBtn?.getAttribute('title')).toBe('Expand panel width');
		expect(closeBtn?.getAttribute('title')).toBe('Close panel');

		expandBtn!.click();
		expect(onToggleFullWidth).toHaveBeenCalledTimes(1);
		closeBtn!.click();
		expect(onClose).toHaveBeenCalledTimes(1);
	});

	it('tucks dock to bottom-right corner pill clearing bottom-center and keeps Close 1 click away', async () => {
		vi.spyOn(api, 'prepareBrowserStream').mockResolvedValue({
			available: true,
			bridge_active: true
		});
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(true);
		vi.spyOn(api, 'browserWsUrl').mockImplementation(
			(m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`
		);
		const onClose = vi.fn();

		instance = mount(MachineBrowserView, {
			target,
			props: { onClose, onToggleFullWidth: vi.fn(), fullWidth: false }
		});
		await settle();

		// Open clipboard first to verify tucking also dismisses the popover cleanly.
		target.querySelector<HTMLButtonElement>('button[aria-label="Clipboard"]')!.click();
		flushSync();
		expect(target.querySelector('[role="dialog"][aria-label="Machine clipboard"]')).not.toBeNull();

		const tuckBtn = target.querySelector<HTMLButtonElement>(
			'button[aria-label="Minimize browser controls"]'
		)!;
		tuckBtn.click();
		flushSync();

		expect(target.querySelector('[role="dialog"][aria-label="Machine clipboard"]')).toBeNull();
		const wrap = target.querySelector('.ws-browser-dock-wrap');
		expect(wrap?.classList.contains('is-tucked')).toBe(true);

		// Only Restore + Close remain inside the tucked inline pill.
		const dockButtons = Array.from(target.querySelectorAll('.ws-browser-dock button'));
		expect(dockButtons.map((b) => b.getAttribute('aria-label'))).toEqual([
			'Restore browser controls',
			'Close panel'
		]);
		expect(target.querySelector('.ws-bridge-badge')).toBeNull();

		// Close stays 1 click away while tucked.
		dockButtons[1].dispatchEvent(new MouseEvent('click', { bubbles: true }));
		expect(onClose).toHaveBeenCalledTimes(1);

		// Clicking Restore brings back the full bottom-center dock.
		dockButtons[0].dispatchEvent(new MouseEvent('click', { bubbles: true }));
		flushSync();
		expect(wrap?.classList.contains('is-tucked')).toBe(false);
		expect(target.querySelector('button[aria-label="Capture screenshot and ask agent"]')).not.toBeNull();
		expect(target.querySelector('.ws-bridge-badge')).not.toBeNull();
	});

	it('renders quiet top-right Close instead of stranded bottom dock when paused, unavailable, or disconnected', async () => {
		mockStore.machines = [
			makeMachine('kanali', { resting: { tier: 'paused', since: '2026-12-27T01:00:00Z' } })
		];
		const onClose = vi.fn();
		const onToggleFullWidth = vi.fn();

		instance = mount(MachineBrowserView, {
			target,
			props: { onClose, onToggleFullWidth, fullWidth: false }
		});
		await settle();

		expect(target.querySelector('.ws-browser-state-card')).not.toBeNull();
		expect(target.querySelector('.ws-browser-dock')).toBeNull();
		expect(target.querySelector('button[aria-label="Expand panel width"]')).toBeNull();

		const stageCloseBtn = target.querySelector<HTMLButtonElement>(
			'.ws-stage-close[aria-label="Close panel"]'
		);
		expect(stageCloseBtn).not.toBeNull();
		expect(stageCloseBtn?.getAttribute('title')).toBe('Close panel');
		stageCloseBtn!.click();
		expect(onClose).toHaveBeenCalledTimes(1);

		// In pop-out / mobile without onClose, neither bottom dock nor top-right Close renders when paused.
		unmount(instance);
		instance = mount(MachineBrowserView, { target });
		await settle();
		expect(target.querySelector('.ws-browser-dock')).toBeNull();
		expect(target.querySelector('.ws-stage-close')).toBeNull();
	});

	it('auto-focuses Clipboard textarea, submits on Cmd/Ctrl+Enter, blocks canvas click-through via backdrop, and restores trigger focus on close/Escape', async () => {
		vi.spyOn(api, 'prepareBrowserStream').mockResolvedValue({
			available: true,
			bridge_active: false
		});
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(api, 'browserWsUrl').mockImplementation(
			(m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`
		);

		instance = mount(MachineBrowserView, {
			target,
			props: { onClose: vi.fn() }
		});
		await settle();

		const clipboardBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Clipboard"]')!;
		expect(target.querySelector('[role="dialog"][aria-label="Machine clipboard"]')).toBeNull();

		// Incoming machine clipboard marks unread dot (aria-hidden) and updates button aria-label.
		FakeRFB.instances[0].dispatchEvent(
			new CustomEvent('clipboard', { detail: { text: 'copied-from-vm' } })
		);
		flushSync();
		const dot = clipboardBtn.querySelector('.ws-clip-dot');
		expect(dot).not.toBeNull();
		expect(dot?.getAttribute('aria-hidden')).toBe('true');
		expect(clipboardBtn.getAttribute('aria-label')).toBe('Clipboard (text copied from machine)');

		// Opening clears unread notice and auto-focuses #ws-browser-send-clip.
		clipboardBtn.click();
		flushSync();
		expect(clipboardBtn.querySelector('.ws-clip-dot')).toBeNull();
		expect(clipboardBtn.getAttribute('aria-label')).toBe('Clipboard');

		const dialog = target.querySelector('[role="dialog"][aria-label="Machine clipboard"]');
		expect(dialog).not.toBeNull();
		expect(dialog?.textContent).toContain('copied-from-vm');

		const textarea = target.querySelector<HTMLTextAreaElement>('#ws-browser-send-clip')!;
		expect(document.activeElement).toBe(textarea);

		// Cmd/Ctrl+Enter submits clipboard text to machine.
		textarea.value = 'hello-machine';
		textarea.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		const sendBtn = target.querySelector<HTMLButtonElement>('.ws-clip-send-btn')!;
		expect(sendBtn.textContent?.trim()).toBe('Send');

		textarea.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', metaKey: true, bubbles: true })
		);
		flushSync();
		expect(FakeRFB.instances[0].clipboardPasted).toEqual(['hello-machine']);
		expect(sendBtn.textContent?.trim()).toBe('Sent');

		// Escape dismisses and returns focus to Clipboard button.
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		flushSync();
		expect(target.querySelector('[role="dialog"][aria-label="Machine clipboard"]')).toBeNull();
		expect(document.activeElement).toBe(clipboardBtn);

		// Reopen and verify × button returns focus to Clipboard button.
		clipboardBtn.click();
		flushSync();
		target.querySelector<HTMLButtonElement>('.ws-clip-close')!.click();
		flushSync();
		expect(target.querySelector('[role="dialog"][aria-label="Machine clipboard"]')).toBeNull();
		expect(document.activeElement).toBe(clipboardBtn);

		// Reopen and verify clicking the transparent backdrop dismisses without bubbling to stage.
		const stageClicks = vi.fn();
		target.querySelector('.ws-browser-stage')!.addEventListener('click', stageClicks);
		clipboardBtn.click();
		flushSync();
		const backdrop = target.querySelector<HTMLDivElement>('[data-testid="ws-clip-backdrop"]');
		expect(backdrop).not.toBeNull();
		backdrop!.click();
		flushSync();
		expect(target.querySelector('[role="dialog"][aria-label="Machine clipboard"]')).toBeNull();
		expect(stageClicks).not.toHaveBeenCalled();
	});

	it('renders 28px macOS frameless drag strip ONLY in macOS pop-out browser windows', async () => {
		vi.spyOn(api, 'prepareBrowserStream').mockResolvedValue({
			available: true,
			bridge_active: false
		});
		vi.spyOn(api, 'fetchBrowserBridgeActive').mockResolvedValue(false);
		vi.spyOn(api, 'browserWsUrl').mockImplementation(
			(m) => `ws://127.0.0.1:4173/ws/v1/browser?machine=${m}`
		);

		instance = mount(MachineBrowserView, { target });
		await settle();

		// 1. Default web host: headerless.
		expect(target.querySelector('[data-testid="ws-browser-mac-drag"]')).toBeNull();

		// 2. macOS inline Workspace pane (macTitlebar: true, popout: null): headerless.
		registerWorkspaceHost({
			...webHost,
			kind: 'desktop',
			capabilities: { ...webHost.capabilities, browserPopout: true, macTitlebar: true },
			getPopoutTarget: () => null
		});
		flushSync();
		expect(target.querySelector('[data-testid="ws-browser-mac-drag"]')).toBeNull();

		// 3. Linux/Windows pop-out window (macTitlebar: false, popout set): headerless.
		registerWorkspaceHost({
			...webHost,
			kind: 'desktop',
			capabilities: { ...webHost.capabilities, browserPopout: true, macTitlebar: false },
			getPopoutTarget: () => ({ kind: 'browser', machine: 'kanali' })
		});
		flushSync();
		expect(target.querySelector('[data-testid="ws-browser-mac-drag"]')).toBeNull();

		// 4. macOS pop-out window (macTitlebar: true, popout set): renders 28px drag strip with zero text.
		registerWorkspaceHost({
			...webHost,
			kind: 'desktop',
			capabilities: { ...webHost.capabilities, browserPopout: true, macTitlebar: true },
			getPopoutTarget: () => ({ kind: 'browser', machine: 'kanali' })
		});
		flushSync();
		const strip = target.querySelector<HTMLElement>('[data-testid="ws-browser-mac-drag"]');
		expect(strip).not.toBeNull();
		expect(strip?.textContent).toBe('');
	});
});
