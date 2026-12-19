import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: '',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import * as api from '$lib/workspace/api';
import { resetWorkspaceHost } from '$lib/workspace/host';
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
}

class FakeRFB extends EventTarget {
	static instances: FakeRFB[] = [];

	readonly target: HTMLElement;
	readonly ws: FakeWebSocket;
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
		FakeRFB.instances.push(this);
		queueMicrotask(() => {
			if (this.disconnectCalls === 0) {
				this.dispatchEvent(new Event('connect'));
			}
		});
	}

	disconnect(): void {
		this.disconnectCalls += 1;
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
