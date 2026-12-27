import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: '',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import * as api from './api';
import {
	appendPreviewPath,
	getWorkspaceHost,
	hostedDashboardUrl,
	normalizePreviewPath,
	parseLocalhostPreviewUrl,
	registerWorkspaceHost,
	resetWorkspaceHost,
	subscribeWorkspaceHost,
	webHost,
	workspaceHost,
	type WorkspaceHost
} from './host';
import { handleMarkdownClick, renderMarkdown } from './markdown';
import { workspaceStore } from './store.svelte';

function makeDesktopHost(overrides: Partial<WorkspaceHost> = {}): WorkspaceHost {
	return {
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
		async resolvePreview(_machine, port, path) {
			return {
				url: appendPreviewPath(`http://localhost:${port}`, path),
				expires: false
			};
		},
		openExternal: vi.fn(),
		...overrides
	};
}

describe('WorkspaceHost abstraction', () => {
	afterEach(() => {
		resetWorkspaceHost();
		vi.restoreAllMocks();
	});

	it('exposes conservative webHost defaults with zero desktop capabilities', () => {
		expect(getWorkspaceHost()).toBe(webHost);
		expect(workspaceHost.kind).toBe('web');
		expect(workspaceHost.previewTarget).toBe('token');
		expect(workspaceHost.transport).toBeNull();
		expect(workspaceHost.capabilities).toEqual({
			localPreview: false,
			browserPopout: false,
			nativeTunnels: false,
			chromeBridge: false,
			externalLinks: false,
			macTitlebar: false
		});
		expect(
			workspaceHost.getPaletteActions({
				activeMachineSlug: 'kanali',
				openMachineTab: () => {},
				openPortPreview: () => {}
			})
		).toEqual([]);
		expect(workspaceHost.getMachineOverviewExtension('kanali')).toBeNull();
		expect(workspaceHost.getPopoutTarget()).toBeNull();
		expect(workspaceHost.getDesktopUpdates?.()).toBeNull();
		expect(() => workspaceHost.popOutBrowser('kanali')).not.toThrow();
	});

	it('registers and resets custom hosts while notifying subscribers', () => {
		const listener = vi.fn();
		const unsub = subscribeWorkspaceHost(listener);

		const desktop = makeDesktopHost();
		registerWorkspaceHost(desktop);
		expect(getWorkspaceHost()).toBe(desktop);
		expect(workspaceHost.kind).toBe('desktop');
		expect(workspaceHost.capabilities.localPreview).toBe(true);
		expect(listener).toHaveBeenCalledTimes(1);

		resetWorkspaceHost();
		expect(getWorkspaceHost()).toBe(webHost);
		expect(workspaceHost.kind).toBe('web');
		expect(listener).toHaveBeenCalledTimes(2);

		unsub();
	});

	it('computes remote machine reachability consistently across web and desktop hosts', () => {
		const localMachine = { is_local: true };
		const remoteMachine = { is_local: false };

		// webHost: local mode cannot reach remote machines; hosted mode can.
		expect(workspaceHost.isRemoteMachineReachable(localMachine, 'local')).toBe(true);
		expect(workspaceHost.isRemoteMachineReachable(remoteMachine, 'local')).toBe(false);
		expect(workspaceHost.isRemoteMachineReachable(remoteMachine, 'hosted')).toBe(true);
		expect(workspaceHost.isRemoteMachineReachable(remoteMachine, undefined)).toBe(true);

		// Desktop host: remote machines stay reachable even when daemon health reports local.
		registerWorkspaceHost(makeDesktopHost());
		expect(workspaceHost.isRemoteMachineReachable(remoteMachine, 'local')).toBe(true);
		expect(workspaceHost.isRemoteMachineReachable(localMachine, 'local')).toBe(true);
	});

	it('sanitizes and appends optional preview paths without escaping the preview origin', () => {
		expect(normalizePreviewPath(undefined)).toBe('');
		expect(normalizePreviewPath('/')).toBe('');
		expect(normalizePreviewPath('/settings?tab=keys#top')).toBe('/settings?tab=keys#top');
		expect(normalizePreviewPath('settings')).toBe('/settings');
		expect(normalizePreviewPath('//evil.com/phish')).toBe('');
		expect(normalizePreviewPath('https://evil.com/phish')).toBe('');

		expect(appendPreviewPath('https://preview.repose.run/p/tok/', undefined)).toBe(
			'https://preview.repose.run/p/tok/'
		);
		expect(appendPreviewPath('https://preview.repose.run/p/tok/', '/settings?tab=1')).toBe(
			'https://preview.repose.run/p/tok/settings?tab=1'
		);
		expect(appendPreviewPath('http://localhost:3000', '/settings?tab=1')).toBe(
			'http://localhost:3000/settings?tab=1'
		);
		expect(appendPreviewPath('http://localhost:3000/', '?q=1')).toBe(
			'http://localhost:3000/?q=1'
		);
	});

	it('resolves web previews via api.mintPreview with expiry and desktop previews via localhost without expiry', async () => {
		const mintSpy = vi.spyOn(api, 'mintPreview').mockResolvedValue({
			url: 'https://preview.repose.run/p/v1.abc.def/',
			token: 'v1.abc.def',
			expires_at: '2026-12-16T05:00:00Z'
		});

		const webRes = await workspaceHost.resolvePreview('kanali', 3000, '/settings');
		expect(mintSpy).toHaveBeenCalledWith('kanali', 3000);
		expect(webRes).toEqual({
			url: 'https://preview.repose.run/p/v1.abc.def/settings',
			expires: true,
			expiresAt: '2026-12-16T05:00:00Z'
		});

		mintSpy.mockClear();
		registerWorkspaceHost(
			makeDesktopHost({
				async resolvePreview(_machine, port, path) {
					return {
						url: appendPreviewPath(`http://localhost:${port + 1000}`, path),
						expires: false
					};
				}
			})
		);

		const desktopRes = await workspaceHost.resolvePreview('kanali', 3000, '/settings?tab=keys');
		expect(mintSpy).not.toHaveBeenCalled();
		expect(desktopRes).toEqual({
			url: 'http://localhost:4000/settings?tab=keys',
			expires: false
		});
	});

	it('routes openExternal to window.open on webHost and custom handler on desktop host', () => {
		const openSpy = vi.spyOn(window, 'open').mockImplementation(() => null);
		workspaceHost.openExternal('https://repose.run/docs');
		expect(openSpy).toHaveBeenCalledWith(
			'https://repose.run/docs',
			'_blank',
			'noopener,noreferrer'
		);

		openSpy.mockClear();
		const nativeOpen = vi.fn();
		registerWorkspaceHost(makeDesktopHost({ openExternal: nativeOpen }));
		workspaceHost.openExternal('http://localhost:3000/settings');
		expect(nativeOpen).toHaveBeenCalledWith('http://localhost:3000/settings');
		expect(openSpy).not.toHaveBeenCalled();
	});

	it('parses localhost preview URLs and routes markdown link clicks per host', () => {
		expect(parseLocalhostPreviewUrl('http://localhost:3000/settings?tab=1#top')).toEqual({
			port: 3000,
			path: '/settings?tab=1#top'
		});
		expect(parseLocalhostPreviewUrl('http://127.0.0.1:5173/')).toEqual({
			port: 5173,
			path: ''
		});
		expect(parseLocalhostPreviewUrl('https://docs.repose.run/workspace')).toBeNull();
		expect(parseLocalhostPreviewUrl('http://localhost/no-port')).toBeNull();

		const container = document.createElement('div');
		container.className = 'ws-md';
		container.innerHTML = renderMarkdown(
			'[Local App](http://localhost:3000/settings?tab=keys) and [Docs](https://docs.repose.run)'
		);
		document.body.appendChild(container);
		const [localAnchor, docsAnchor] = Array.from(container.querySelectorAll('a'));

		const openPreviewSpy = vi.fn();
		container.addEventListener('click', (ev) =>
			handleMarkdownClick(ev, undefined, openPreviewSpy)
		);

		try {
			// webHost opens plain localhost clicks in split PreviewInspector and leaves Cmd/Ctrl+click and external links to the browser.
			const webLocalEv = new MouseEvent('click', { bubbles: true, cancelable: true });
			localAnchor.dispatchEvent(webLocalEv);
			expect(webLocalEv.defaultPrevented).toBe(true);
			expect(openPreviewSpy).toHaveBeenCalledWith(3000, {
				path: '/settings?tab=keys',
				userPicked: true
			});

			openPreviewSpy.mockClear();
			const webCmdLocalEv = new MouseEvent('click', {
				bubbles: true,
				cancelable: true,
				metaKey: true
			});
			localAnchor.dispatchEvent(webCmdLocalEv);
			expect(webCmdLocalEv.defaultPrevented).toBe(false);
			expect(openPreviewSpy).not.toHaveBeenCalled();

			const webDocsEv = new MouseEvent('click', { bubbles: true, cancelable: true });
			docsAnchor.dispatchEvent(webDocsEv);
			expect(webDocsEv.defaultPrevented).toBe(false);

			// Desktop host (previewTarget === 'local') opens localhost links in split PreviewInspector.
			const nativeOpen = vi.fn();
			registerWorkspaceHost(makeDesktopHost({ openExternal: nativeOpen }));

			const deskLocalEv = new MouseEvent('click', { bubbles: true, cancelable: true });
			localAnchor.dispatchEvent(deskLocalEv);
			expect(deskLocalEv.defaultPrevented).toBe(true);
			expect(openPreviewSpy).toHaveBeenCalledWith(3000, {
				path: '/settings?tab=keys',
				userPicked: true
			});
			expect(nativeOpen).not.toHaveBeenCalled();

			// Cmd/Ctrl+click on localhost link escapes to OS browser via openExternal.
			openPreviewSpy.mockClear();
			const cmdClickEv = new MouseEvent('click', {
				bubbles: true,
				cancelable: true,
				metaKey: true
			});
			localAnchor.dispatchEvent(cmdClickEv);
			expect(cmdClickEv.defaultPrevented).toBe(true);
			expect(openPreviewSpy).not.toHaveBeenCalled();
			expect(nativeOpen).toHaveBeenCalledWith('http://localhost:3000/settings?tab=keys');

			// Non-localhost external link opens via openExternal.
			nativeOpen.mockClear();
			const docsEv = new MouseEvent('click', { bubbles: true, cancelable: true });
			docsAnchor.dispatchEvent(docsEv);
			expect(docsEv.defaultPrevented).toBe(true);
			expect(nativeOpen).toHaveBeenCalledWith('https://docs.repose.run');
		} finally {
			container.remove();
		}
	});

	it('stores optional path suffix in workspaceStore.openPortPreview and clears it on plain port switch', () => {
		workspaceStore.openPortPreview(3000, { path: '/settings?tab=1', userPicked: true });
		expect(workspaceStore.inspectorMode).toBe('preview');
		expect(workspaceStore.previewPortUserPicked).toBe(true);
		expect(workspaceStore.previewTarget).toEqual({
			kind: 'port',
			port: 3000,
			path: '/settings?tab=1'
		});

		workspaceStore.openPortPreview(5173, { userPicked: true });
		expect(workspaceStore.previewTarget).toEqual({
			kind: 'port',
			port: 5173
		});
	});

	it('resolves hosted dashboard URLs cleanly for desktop external links', () => {
		expect(hostedDashboardUrl('/projects')).toBe('https://repose.run/projects');
		expect(hostedDashboardUrl('connectors')).toBe('https://repose.run/connectors');
		expect(hostedDashboardUrl('/projects', 'https://api.staging.repose.run/v1')).toBe(
			'https://staging.repose.run/projects'
		);
		expect(hostedDashboardUrl('/projects', 'http://127.0.0.1:4180')).toBe(
			'https://repose.run/projects'
		);
	});
});
