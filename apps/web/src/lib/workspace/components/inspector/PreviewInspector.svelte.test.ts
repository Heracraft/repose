import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: '',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import * as api from '$lib/workspace/api';
import {
	appendPreviewPath,
	registerWorkspaceHost,
	resetWorkspaceHost,
	webHost,
	type WorkspaceHost
} from '$lib/workspace/host';
import type { ListeningPort, Machine, PreviewTarget } from '$lib/workspace/types';

const mockStore = vi.hoisted(() => ({
	activeMachineSlug: 'kanali',
	activeMachine: {
		slug: 'kanali',
		name: 'kanali',
		state: 'running',
		size: 'small',
		is_local: false,
		memory_mb: 4096,
		memory_used_mb: 512,
		disk_gb: 40,
		disk_used_gb: 8,
		keep_awake: false,
		default_repo: '/home/dev/kanali',
		active_ports: 1,
		pending_approvals: 0,
		active_threads: 1
	} as Machine | undefined,
	health: { ok: true, mode: 'hosted', local_machine: '', preview_origin: '', features: [] as string[] } as
		| { ok: boolean; mode: 'local' | 'hosted'; local_machine: string; preview_origin: string; features?: string[] }
		| undefined,
	ports: [
		{ port: 5173, host: '127.0.0.1', pid: 1234, process: 'vite', title: 'App', http_ok: true }
	] as ListeningPort[],
	previewTarget: { kind: 'port', port: 5173 } as PreviewTarget,
	previewPortUserPicked: false,
	sseStatus: 'connected' as const,
	mobileTab: 'chat' as string,
	openPortPreview: vi.fn((port: number, opts?: { userPicked?: boolean; path?: string }) => {
		mockStore.previewTarget = opts?.path
			? { kind: 'port', port, path: opts.path }
			: { kind: 'port', port };
		if (opts?.userPicked !== undefined) {
			mockStore.previewPortUserPicked = opts.userPicked;
		}
	}),
	openBrowser: vi.fn(),
	refreshPorts: vi.fn(async () => {}),
	runLifecycle: vi.fn(async () => {}),
	injectComposerContext: vi.fn(),
	attachToComposer: vi.fn()
}));

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: mockStore
}));

import PreviewInspector from './PreviewInspector.svelte';

async function settleMicrotasks(): Promise<void> {
	flushSync();
	for (let i = 0; i < 6; i += 1) {
		await new Promise((r) => setTimeout(r, 0));
		flushSync();
	}
}

describe('PreviewInspector host preview resolution', () => {
	let target: HTMLDivElement;
	let instance: Record<string, unknown> | null = null;

	beforeEach(() => {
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
		mockStore.activeMachineSlug = 'kanali';
		mockStore.activeMachine = {
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			size: 'small',
			is_local: false,
			memory_mb: 4096,
			memory_used_mb: 512,
			disk_gb: 40,
			disk_used_gb: 8,
			keep_awake: false,
			default_repo: '/home/dev/kanali',
			active_ports: 1,
			pending_approvals: 0,
			active_threads: 1
		};
		mockStore.health = { ok: true, mode: 'hosted', local_machine: '', preview_origin: '' };
		mockStore.ports = [
			{ port: 5173, host: '127.0.0.1', pid: 1234, process: 'vite', title: 'App', http_ok: true }
		];
		mockStore.previewTarget = { kind: 'port', port: 5173 };
		mockStore.previewPortUserPicked = false;
	});

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target.remove();
		resetWorkspaceHost();
		vi.restoreAllMocks();
	});

	it('resolves webHost previews through api.mintPreview and opens external links via window.open', async () => {
		const mintSpy = vi.spyOn(api, 'mintPreview').mockResolvedValue({
			url: 'https://preview.repose.run/p/v1.tok/',
			token: 'v1.tok',
			expires_at: new Date(Date.now() + 900_000).toISOString()
		});
		const openSpy = vi.spyOn(window, 'open').mockImplementation(() => null);

		instance = mount(PreviewInspector, { target });
		await settleMicrotasks();

		expect(mintSpy).toHaveBeenCalledWith('kanali', 5173);
		const iframe = target.querySelector<HTMLIFrameElement>('iframe.ws-preview-iframe');
		expect(iframe?.getAttribute('src')).toBe('https://preview.repose.run/p/v1.tok/');

		const externalLink = target.querySelector<HTMLAnchorElement>(
			'a[aria-label="Open preview in new tab"]'
		);
		expect(externalLink).not.toBeNull();
		externalLink!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
		expect(openSpy).toHaveBeenCalledWith(
			'https://preview.repose.run/p/v1.tok/',
			'_blank',
			'noopener,noreferrer'
		);
	});

	it('loads local localhost:PORT/path on desktop host without token minting and stays reachable when health.mode is local', async () => {
		const mintSpy = vi.spyOn(api, 'mintPreview');
		const nativeOpen = vi.fn();
		const resolvePreview = vi.fn(async (_machine: string, port: number, path?: string) => ({
			url: appendPreviewPath(`http://localhost:${port}`, path),
			expires: false
		}));
		const desktopHost: WorkspaceHost = {
			...webHost,
			kind: 'desktop',
			previewTarget: 'local',
			capabilities: {
				localPreview: true,
				browserPopout: true,
				nativeTunnels: true,
				chromeBridge: true,
				externalLinks: true,
				macTitlebar: true
			},
			isRemoteMachineReachable: () => true,
			resolvePreview,
			openExternal: nativeOpen
		};
		registerWorkspaceHost(desktopHost);

		mockStore.health = { ok: true, mode: 'local', local_machine: '', preview_origin: '' };
		mockStore.previewTarget = { kind: 'port', port: 3000, path: '/settings?tab=keys' };
		mockStore.previewPortUserPicked = true;

		instance = mount(PreviewInspector, { target });
		await settleMicrotasks();

		expect(mintSpy).not.toHaveBeenCalled();
		expect(resolvePreview).toHaveBeenCalledWith('kanali', 3000, '/settings?tab=keys');
		const iframe = target.querySelector<HTMLIFrameElement>('iframe.ws-preview-iframe');
		expect(iframe?.getAttribute('src')).toBe('http://localhost:3000/settings?tab=keys');
		expect(target.querySelector('.ws-source-name')?.textContent).toBe('/settings?tab=keys');

		const externalLink = target.querySelector<HTMLAnchorElement>(
			'a[aria-label="Open preview in new tab"]'
		);
		externalLink!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
		expect(nativeOpen).toHaveBeenCalledWith('http://localhost:3000/settings?tab=keys');
	});

	it('renders thread title and Stop button only when stop_port feature and can_stop are present', async () => {
		const stopSpy = vi.spyOn(api, 'stopPort').mockResolvedValue({ ok: true, port: 5173 });
		vi.spyOn(api, 'mintPreview').mockResolvedValue({
			url: 'https://preview.repose.run/p/v1.tok/',
			token: 'v1.tok',
			expires_at: new Date(Date.now() + 900_000).toISOString()
		});
		mockStore.health = {
			ok: true,
			mode: 'hosted',
			local_machine: '',
			preview_origin: '',
			features: ['stop_port']
		};
		mockStore.ports = [
			{
				port: 5173,
				host: '127.0.0.1',
				pid: 1234,
				process: 'vite',
				title: 'App',
				thread_id: 'thr-1',
				thread_title: 'Landing polish',
				can_stop: true,
				http_ok: true
			}
		];

		instance = mount(PreviewInspector, { target });
		await settleMicrotasks();

		const trigger = target.querySelector<HTMLButtonElement>('button.ws-port-trigger');
		expect(trigger).not.toBeNull();
		trigger!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
		await settleMicrotasks();

		expect(target.querySelector('.ws-port-opt-thread')?.textContent).toBe('Landing polish');
		const stopBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Stop server on :5173"]');
		expect(stopBtn).not.toBeNull();
		stopBtn!.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
		await settleMicrotasks();

		expect(stopSpy).toHaveBeenCalledWith('kanali', 5173);
		expect(mockStore.refreshPorts).toHaveBeenCalledWith({ fresh: true });
	});
});
