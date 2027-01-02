import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import {
	createDesktopHost,
	desktopAskToPendingApproval,
	desktopConnectEvents,
	desktopCreateMachine,
	desktopDecideApproval,
	desktopFetchAttachmentBlob,
	desktopFetchFsRawBlob,
	desktopFetchJson,
	DesktopRequestError,
	desktopGetAgents,
	desktopGetCommands,
	desktopGetFleet,
	desktopGetGovernance,
	desktopGetPreferences,
	desktopGetTerminals,
	desktopGetThread,
	desktopGetWorkspaceState,
	desktopListThreads,
	desktopOpenPortInBrowser,
	desktopPutWorkspaceState,
	desktopRefreshTunnels,
	desktopRestartMachine,
	desktopRunLifecycle,
	desktopStartBridge,
	desktopStopBridge,
	desktopWorkspaceRequest,
	isDesktop,
	isDesktopCloud,
	isDesktopWorkspaceStateSyncEnabled,
	isLocalhostUrl,
	registerDesktopHostIfPresent,
	resetDesktopStateForTest,
	resolveLocalUrlForPort,
	type DesktopFocusTarget,
	type DesktopMenuAction,
	type DesktopRequestResult,
	type ReposeDesktopBridge
} from './desktopBridge';
import * as workspaceApi from './api';
import ComposerBar from './components/canvas/ComposerBar.svelte';
import { fsBlobCache } from './fs';
import { getWorkspaceHost, registerWorkspaceHost, resetWorkspaceHost, workspaceHost } from './host';
import { handleMarkdownClick } from './markdown';
import { workspaceMode } from './mode.svelte';
import { WorkspaceStore, workspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { Machine, ThreadDetail, ThreadSummary } from './types';

function installMockBridge(overrides: Partial<ReposeDesktopBridge> = {}): ReposeDesktopBridge {
	const bridge: ReposeDesktopBridge = {
		info: {
			version: '0.1.0',
			platform: 'linux',
			mode: 'demo',
			daemonAddr: '127.0.0.1:49152',
			isMac: false,
			popout: null
		},
		request: vi.fn(async () => ({ status: 200, headers: {}, bodyText: '{}' })),
		openExternal: vi.fn(async () => ({ ok: true })),
		popOutBrowser: vi.fn(async () => ({ ok: true })),
		onMenuAction: vi.fn(() => () => {}),
		onFocusTarget: vi.fn(() => () => {}),
		reportNeedsYouCount: vi.fn(),
		markWorkspaceReady: vi.fn(),
		...overrides
	};
	window.__REPOSE_DESKTOP__ = bridge;
	registerDesktopHostIfPresent();
	return bridge;
}

afterEach(() => {
	vi.useRealTimers();
	delete window.__REPOSE_DESKTOP__;
	resetDesktopStateForTest();
	resetWorkspaceHost();
	workspaceMode.clearProjects();
	workspaceMode.setModeForTest('local');
	workspaceThreadCache.clear();
});

describe('desktopBridge', () => {
	it('returns false on normal web browsers when __REPOSE_DESKTOP__ is absent', () => {
		expect(isDesktop()).toBe(false);
	});

	it('detects desktop mode and localhost URLs accurately', () => {
		installMockBridge();
		expect(isDesktop()).toBe(true);
		expect(isLocalhostUrl('http://localhost:5173')).toBe(true);
		expect(isLocalhostUrl('http://127.0.0.1:3000/app')).toBe(true);
		expect(isLocalhostUrl('https://preview.repose.run/p/tok/')).toBe(false);
		expect(isLocalhostUrl('javascript:alert(1)')).toBe(false);
	});

	it('resolves remapped forwarded ports and opens them via openExternal', async () => {
		const openExternal = vi.fn(async () => ({ ok: true }));
		installMockBridge({
			openExternal,
			request: vi.fn(async (path: string) => {
				if (path === '/desktop/v1/tunnels') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: { kanali: { auto_forward_enabled: true, ssh_connected: true, master_pid: 42 } },
							forwards: [
								{
									id: 'kanali:out:3000',
									machine: 'kanali',
									direction: 'guest_to_laptop',
									guest_port: 3000,
									guest_host: '127.0.0.1',
									laptop_port: 3001,
									remapped: true,
									process: 'node',
									url: 'http://localhost:3001',
									status: 'active'
								}
							],
							reverses: []
						})
					};
				}
				return { status: 404, headers: {}, bodyText: '{}' };
			})
		});

		await desktopRefreshTunnels();
		expect(resolveLocalUrlForPort('kanali', 3000)).toBe('http://localhost:3001');
		expect(resolveLocalUrlForPort('kanali', 8080)).toBe('http://localhost:8080');

		await desktopOpenPortInBrowser('kanali', 3000);
		expect(openExternal).toHaveBeenCalledWith('http://localhost:3001');
	});

	it('maps DesktopAsk connector grants and questions to PendingApproval', () => {
		const mapped = desktopAskToPendingApproval({
			id: 'ask-1',
			machine: 'kanali',
			kind: 'connector_grant',
			agent: 'claude',
			text: 'Push branch experimental/native-app',
			state: 'pending',
			grant: {
				connector: 'github',
				kind: 'github',
				scope: 'repo:edit:Heracraft/repose-internal',
				scope_description: 'Read and write repo',
				duration_s: 3600
			},
			created_at: '2026-12-15T19:00:00Z'
		});
		expect(mapped.status).toBe('pending');
		expect(mapped.connector).toBe('github');
		expect(mapped.scope).toBe('repo:edit:Heracraft/repose-internal');
		expect(mapped.reason).toBe('Push branch experimental/native-app');
	});

	it('fetches fleet and pending asks through IPC without exposing tokens', async () => {
		const request = vi.fn(async (path: string) => {
			if (path === '/desktop/v1/fleet') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						machines: [
							{
								slug: 'kanali',
								name: 'kanali',
								state: 'running',
								size: 'large',
								is_local: false,
								memory_mb: 8192,
								memory_used_mb: 2048,
								disk_gb: 50,
								disk_used_gb: 10,
								keep_awake: false,
								default_repo: 'Heracraft/repose-internal',
								active_ports: 1,
								pending_approvals: 1,
								active_threads: 1
							}
						],
						needs_you_count: 1,
						active_count: 1
					})
				};
			}
			if (path === '/desktop/v1/asks?state=pending') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						asks: [
							{
								id: 'ask-1',
								machine: 'kanali',
								kind: 'question',
								text: 'Proceed with release?',
								options: ['Yes', 'No'],
								state: 'pending',
								created_at: '2026-12-15T19:00:00Z'
							}
						]
					})
				};
			}
			return { status: 404, headers: {}, bodyText: '{}' };
		});
		const bridge = installMockBridge({ request });

		const fleet = await desktopGetFleet();
		expect(fleet.machines).toHaveLength(1);
		expect(fleet.pending_approvals).toHaveLength(1);
		expect(bridge.reportNeedsYouCount).toHaveBeenCalledWith(1);
	});

	it('routes markdown localhost links to split PreviewInspector and Cmd/Ctrl or external links to openExternal', () => {
		const localAnchor = document.createElement('a');
		localAnchor.href = 'http://localhost:5173/dashboard';
		document.body.appendChild(localAnchor);

		const extAnchor = document.createElement('a');
		extAnchor.href = 'https://repose.run/docs';
		document.body.appendChild(extAnchor);

		// Web mode: plain localhost click opens split PreviewInspector; external links leave default navigation
		const webOpenPreview = vi.fn();
		const webLocalEvent = new MouseEvent('click', { bubbles: true, cancelable: true });
		Object.defineProperty(webLocalEvent, 'target', { value: localAnchor });
		handleMarkdownClick(webLocalEvent, undefined, webOpenPreview);
		expect(webLocalEvent.defaultPrevented).toBe(true);
		expect(webOpenPreview).toHaveBeenCalledWith(5173, { path: '/dashboard', userPicked: true });

		const webExtEvent = new MouseEvent('click', { bubbles: true, cancelable: true });
		Object.defineProperty(webExtEvent, 'target', { value: extAnchor });
		handleMarkdownClick(webExtEvent, undefined, webOpenPreview);
		expect(webExtEvent.defaultPrevented).toBe(false);

		// Desktop mode: plain click on localhost opens split PreviewInspector on port + path
		const openExternal = vi.fn(async () => ({ ok: true }));
		const openPortPreview = vi.fn();
		installMockBridge({ openExternal });

		const plainClick = new MouseEvent('click', { bubbles: true, cancelable: true });
		Object.defineProperty(plainClick, 'target', { value: localAnchor });
		handleMarkdownClick(plainClick, undefined, openPortPreview);
		expect(plainClick.defaultPrevented).toBe(true);
		expect(openPortPreview).toHaveBeenCalledWith(5173, { path: '/dashboard', userPicked: true });
		expect(openExternal).not.toHaveBeenCalled();

		// Desktop mode: Cmd/Ctrl+click on localhost opens OS browser via openExternal
		const modClick = new MouseEvent('click', { bubbles: true, cancelable: true, metaKey: true });
		Object.defineProperty(modClick, 'target', { value: localAnchor });
		handleMarkdownClick(modClick, undefined, openPortPreview);
		expect(modClick.defaultPrevented).toBe(true);
		expect(openExternal).toHaveBeenCalledWith('http://localhost:5173/dashboard');

		// Desktop mode: plain click on non-localhost https link calls openExternal
		const extClick = new MouseEvent('click', { bubbles: true, cancelable: true });
		Object.defineProperty(extClick, 'target', { value: extAnchor });
		handleMarkdownClick(extClick, undefined, openPortPreview);
		expect(extClick.defaultPrevented).toBe(true);
		expect(openExternal).toHaveBeenCalledWith('https://repose.run/docs');

		localAnchor.remove();
		extAnchor.remove();
	});

	it('surfaces structured daemon error envelopes', async () => {
		installMockBridge({
			request: vi.fn(async () => ({
				status: 403,
				headers: {},
				bodyText: JSON.stringify({
					error: { code: 'port_denied', message: 'Port 9222 is reserved.' }
				})
			}))
		});
		await expect(desktopFetchJson('/desktop/v1/machines/kanali/tunnels/reverse')).rejects.toThrow(
			'Port 9222 is reserved.'
		);
	});

	it('detects desktop cloud mode and enforces per-request timeouts without hanging', async () => {
		expect(isDesktopCloud()).toBe(false);
		installMockBridge({
			info: {
				version: '0.1.0',
				platform: 'linux',
				mode: 'cloud',
				daemonAddr: '127.0.0.1:49152',
				isMac: false,
				popout: null
			},
			request: vi.fn(() => new Promise<DesktopRequestResult>(() => {}))
		});
		expect(isDesktopCloud()).toBe(true);
		await expect(
			desktopFetchJson('/desktop/v1/machines/slow-vm/workspace/api/v1/threads', { timeoutMs: 25 })
		).rejects.toThrow('Request timed out');
	});

	it('preserves structured questionnaire fields in governance and routes answers directly to guest workspace', async () => {
		const calls: Array<{ method: string; path: string; body?: string }> = [];
		const request = vi.fn(async (path: string, opts?: { method?: string; body?: string }) => {
			calls.push({ method: opts?.method ?? 'GET', path, body: opts?.body });
			if (path.includes('/governance')) {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						pending_approvals: [
							{
								id: 'q-struct-1',
								machine: 'kanali',
								thread_id: 'thr_demo_1',
								kind: 'questionnaire',
								status: 'pending',
								questions: [
									{
										id: 'db',
										header: 'Database',
										question: 'Which database?',
										options: [{ label: 'Postgres' }]
									}
								]
							}
						]
					})
				};
			}
			if (path.includes('/desktop/v1/asks')) {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
			}
			if (path.includes('/approvals/q-struct-1')) {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						approval: {
							id: 'q-struct-1',
							machine: 'kanali',
							kind: 'questionnaire',
							status: 'answered',
							answers: { db: { selected: ['Postgres'] } }
						}
					})
				};
			}
			return { status: 404, headers: {}, bodyText: '{}' };
		});
		installMockBridge({ request });

		const gov = await desktopGetGovernance('kanali');
		expect(gov.pending_approvals).toHaveLength(1);
		expect(gov.pending_approvals[0].kind).toBe('questionnaire');
		expect(gov.pending_approvals[0].questions).toHaveLength(1);

		const res = await desktopDecideApproval('kanali', 'q-struct-1', {
			decision: 'submit',
			kind: 'questionnaire',
			answers: { db: { selected: ['Postgres'] } }
		});
		expect(res.approval.status).toBe('answered');
		expect(calls.some((c) => c.path.includes('/desktop/v1/asks/q-struct-1/reply'))).toBe(false);
		const submitCall = calls.find((c) => c.path.includes('/approvals/q-struct-1'));
		expect(submitCall).toBeDefined();
		expect(JSON.parse(submitCall!.body ?? '{}')).toEqual({
			decision: 'submit',
			kind: 'questionnaire',
			answers: { db: { selected: ['Postgres'] } }
		});
	});

	it('handles desktop workspace-state GET (200 + ETag, 304), PUT (200, 409 conflict), and 501 local fallback', async () => {
		expect(isDesktopWorkspaceStateSyncEnabled()).toBe(false);

		let revision = 0;
		let savedState: Record<string, unknown> | null = null;
		const seenHeaders: Array<Record<string, string> | undefined> = [];

		const request = vi.fn(
			async (
				path: string,
				init?: { method?: string; headers?: Record<string, string>; body?: string }
			): Promise<DesktopRequestResult> => {
				if (path !== '/desktop/v1/workspace-state') {
					return { status: 404, headers: {}, bodyText: '{}' };
				}
				seenHeaders.push(init?.headers);
				const method = (init?.method ?? 'GET').toUpperCase();
				const etag = `"ws-rev-${revision}"`;
				if (method === 'GET') {
					if (init?.headers?.['If-None-Match'] === etag) {
						return {
							status: 304,
							headers: { etag, 'cache-control': 'no-store' },
							bodyText: ''
						};
					}
					return {
						status: 200,
						headers: { etag, 'cache-control': 'no-store', 'content-type': 'application/json' },
						bodyText: JSON.stringify({
							user_id: 'user-desktop-1',
							revision,
							updated_at: revision > 0 ? '2026-12-15T22:20:00Z' : null,
							state: savedState
						})
					};
				}
				if (method === 'PUT') {
					const parsed = JSON.parse(init?.body ?? '{}') as {
						base_revision: number;
						state: Record<string, unknown>;
					};
					if (parsed.base_revision !== revision) {
						return {
							status: 409,
							headers: { 'content-type': 'application/json' },
							bodyText: JSON.stringify({
								error: {
									code: 'conflict',
									message: 'workspace state changed on another device',
									detail: {
										user_id: 'user-desktop-1',
										revision,
										updated_at: '2026-12-15T22:20:00Z',
										state: savedState
									}
								}
							})
						};
					}
					revision += 1;
					savedState = parsed.state;
					return {
						status: 200,
						headers: {
							etag: `"ws-rev-${revision}"`,
							'cache-control': 'no-store',
							'content-type': 'application/json'
						},
						bodyText: JSON.stringify({
							user_id: 'user-desktop-1',
							revision,
							updated_at: '2026-12-15T22:20:00Z',
							state: savedState
						})
					};
				}
				return { status: 405, headers: {}, bodyText: '{}' };
			}
		);

		installMockBridge({ request });
		expect(isDesktopWorkspaceStateSyncEnabled()).toBe(true);

		// 1. Initial GET -> 200 + ETag
		const initGet = await workspaceApi.getWorkspaceState<Record<string, unknown>>();
		expect(initGet).toEqual({
			status: 'ok',
			etag: '"ws-rev-0"',
			envelope: {
				user_id: 'user-desktop-1',
				revision: 0,
				updated_at: null,
				state: null
			}
		});

		// 2. Conditional GET with matching If-None-Match -> 304 Not Modified
		const notMod = await workspaceApi.getWorkspaceState<Record<string, unknown>>({
			ifNoneMatch: '"ws-rev-0"'
		});
		expect(notMod).toEqual({ status: 'not_modified', etag: '"ws-rev-0"' });
		expect(seenHeaders[1]?.['If-None-Match']).toBe('"ws-rev-0"');

		// 3. PUT base_revision 0 -> 200 + revision 1 & new ETag
		const putOk = await workspaceApi.putWorkspaceState(0, {
			version: 1,
			rail_group_mode: 'groups'
		});
		expect(putOk).toEqual({
			status: 'ok',
			etag: '"ws-rev-1"',
			envelope: {
				user_id: 'user-desktop-1',
				revision: 1,
				updated_at: '2026-12-15T22:20:00Z',
				state: { version: 1, rail_group_mode: 'groups' }
			}
		});

		// 4. Stale PUT base_revision 0 -> 409 conflict envelope
		const putConflict = await workspaceApi.putWorkspaceState(0, {
			version: 1,
			rail_group_mode: 'recent'
		});
		expect(putConflict).toEqual({
			status: 'conflict',
			envelope: {
				user_id: 'user-desktop-1',
				revision: 1,
				updated_at: '2026-12-15T22:20:00Z',
				state: { version: 1, rail_group_mode: 'groups' }
			}
		});

		// 5. Local mode 501 degrades gracefully to null.
		installMockBridge({
			info: {
				version: '0.1.0',
				platform: 'linux',
				mode: 'local',
				daemonAddr: '127.0.0.1:49152',
				isMac: false,
				popout: null
			},
			request: vi.fn(async () => ({
				status: 501,
				headers: { 'content-type': 'application/json' },
				bodyText: JSON.stringify({
					error: { code: 'not_supported', message: 'workspace state sync requires cloud mode' }
				})
			}))
		});
		expect(isDesktopWorkspaceStateSyncEnabled()).toBe(false);
		expect(await desktopGetWorkspaceState()).toBeNull();
		expect(await desktopPutWorkspaceState(0, { version: 1 })).toBeNull();
	});

	it('creates and registers Desktop WorkspaceHost with local preview resolution, reachability, palette, overview extension, and lifecycle', async () => {
		let menuCb: ((a: DesktopMenuAction) => void) | undefined;
		let focusCb: ((t: DesktopFocusTarget) => void) | undefined;
		const openExternal = vi.fn(async () => ({ ok: true }));
		const popOutBrowser = vi.fn(async () => ({ ok: true }));

		installMockBridge({
			info: {
				version: '0.1.0',
				platform: 'darwin',
				mode: 'demo',
				daemonAddr: '127.0.0.1:49152',
				isMac: true,
				popout: null
			},
			openExternal,
			popOutBrowser,
			onMenuAction: vi.fn((cb) => {
				menuCb = cb;
				return () => {
					menuCb = undefined;
				};
			}),
			onFocusTarget: vi.fn((cb) => {
				focusCb = cb;
				return () => {
					focusCb = undefined;
				};
			}),
			request: vi.fn(async (path: string) => {
				if (path === '/desktop/v1/tunnels') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: {
								kanali: { auto_forward_enabled: true, ssh_connected: true, master_pid: 1 },
								pausedbox: { auto_forward_enabled: false, ssh_connected: false, master_pid: 0 }
							},
							forwards: [
								{
									id: 'kanali:out:3000',
									machine: 'kanali',
									direction: 'guest_to_laptop',
									guest_port: 3000,
									guest_host: '127.0.0.1',
									laptop_port: 3001,
									remapped: true,
									process: 'node',
									url: 'http://localhost:3001',
									status: 'active'
								},
								{
									id: 'pausedbox:out:8080',
									machine: 'pausedbox',
									direction: 'guest_to_laptop',
									guest_port: 8080,
									guest_host: '127.0.0.1',
									laptop_port: 8080,
									remapped: false,
									process: 'go',
									url: 'http://localhost:8080',
									status: 'active'
								}
							],
							reverses: [
								{
									id: 'kanali:in:5037',
									machine: 'kanali',
									direction: 'laptop_to_guest',
									machine_port: 5037,
									laptop_port: 5037,
									process: 'adb',
									status: 'active'
								}
							]
						})
					};
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			})
		});

		expect(getWorkspaceHost().kind).toBe('desktop');
		expect(workspaceHost.previewTarget).toBe('local');
		expect(workspaceHost.capabilities).toEqual({
			localPreview: true,
			browserPopout: true,
			nativeTunnels: true,
			chromeBridge: true,
			externalLinks: true,
			macTitlebar: true
		});

		// Reachability: running remote/cloud machines reachable; stopped/resting not reachable
		expect(
			workspaceHost.isRemoteMachineReachable(
				{ is_local: false, state: 'running' } as never,
				'local'
			)
		).toBe(true);
		expect(
			workspaceHost.isRemoteMachineReachable(
				{ is_local: false, state: 'stopped' } as never,
				'local'
			)
		).toBe(false);
		expect(
			workspaceHost.isRemoteMachineReachable(
				{ is_local: false, state: 'running', resting: { since: '2026-12-16', tier: 'frozen' } } as never,
				'local'
			)
		).toBe(false);

		// resolvePreview maps guest port -> remapped laptop port + path with expires: false
		const resolved = await workspaceHost.resolvePreview('kanali', 3000, '/settings?tab=billing');
		expect(resolved).toEqual({
			url: 'http://localhost:3001/settings?tab=billing',
			expires: false
		});
		const directResolved = await workspaceHost.resolvePreview('kanali', 5173, '/dashboard');
		expect(directResolved).toEqual({
			url: 'http://localhost:5173/dashboard',
			expires: false
		});

		// Machine overview extension keeps stable refresh reference and hides forwards when auto-forward is off
		const extA = workspaceHost.getMachineOverviewExtension('kanali');
		const extB = workspaceHost.getMachineOverviewExtension('kanali');
		expect(extA?.refresh).toBe(extB?.refresh);
		expect(extA?.tunnels?.autoForwardEnabled).toBe(true);
		expect(extA?.tunnels?.forwards).toHaveLength(1);
		expect(extA?.tunnels?.reverses).toHaveLength(1);
		const pausedExt = workspaceHost.getMachineOverviewExtension('pausedbox');
		expect(pausedExt?.tunnels?.autoForwardEnabled).toBe(false);
		expect(pausedExt?.tunnels?.forwards).toEqual([]);

		// Palette actions open forwarded port in split PreviewInspector (or OS browser via secondary item)
		const openPortPreview = vi.fn();
		const actions = workspaceHost.getPaletteActions({
			activeMachineSlug: 'kanali',
			openMachineTab: vi.fn(),
			openPortPreview
		});
		const previewAction = actions.find((a) => a.id === 'desk:fwd-preview:kanali:out:3000');
		expect(previewAction).toBeDefined();
		await previewAction!.run();
		expect(openPortPreview).toHaveBeenCalledWith(3000, { userPicked: true });

		const extAction = actions.find((a) => a.id === 'desk:fwd-ext:kanali:out:3000');
		expect(extAction).toBeDefined();
		await extAction!.run();
		expect(openExternal).toHaveBeenCalledWith('http://localhost:3001');

		// Lifecycle wiring handles menu + focus targets (including preview inspector)
		const openInspector = vi.fn();
		const toggleInspector = vi.fn();
		const closeBrowserInspector = vi.fn();
		const selectMachine = vi.fn(async () => {});
		const host = createDesktopHost();
		const unbind = host.bindLifecycle!({
			startDraftThread: vi.fn(),
			toggleRail: vi.fn(),
			togglePalette: vi.fn(),
			toggleInspector,
			openInspector,
			closeBrowserInspector,
			selectMachine,
			selectThread: vi.fn(async () => {}),
			openMachineAccess: vi.fn(async () => {}),
			openPortPreview: vi.fn(),
			getMachines: () => [],
			getActiveMachineSlug: () => 'kanali'
		});
		menuCb?.('open-preview');
		expect(toggleInspector).toHaveBeenCalledWith('preview');
		menuCb?.('open-browser');
		expect(toggleInspector).toHaveBeenCalledWith('browser');

		menuCb?.('popout-browser');
		expect(popOutBrowser).toHaveBeenCalledWith('kanali');
		await Promise.resolve();
		expect(closeBrowserInspector).toHaveBeenCalledWith('kanali');

		closeBrowserInspector.mockClear();
		popOutBrowser.mockResolvedValueOnce({ ok: false });
		await host.popOutBrowser('kanali');
		expect(closeBrowserInspector).not.toHaveBeenCalled();

		focusCb?.({ machine: 'kanali', inspector: 'preview' });
		expect(selectMachine).toHaveBeenCalledWith('kanali');
		expect(openInspector).toHaveBeenCalledWith('preview');
		unbind();
		expect(menuCb).toBeUndefined();
		expect(focusCb).toBeUndefined();
	});

	it('desktopListThreads only marks machines with successful array /threads responses in queried_machines', async () => {
		vi.useFakeTimers();

		const makeDesktopMachine = (overrides: Partial<Machine> & { slug: string }): Machine => ({
			name: overrides.slug,
			state: 'running',
			size: 'small',
			is_local: false,
			memory_mb: 4096,
			memory_used_mb: 512,
			disk_gb: 20,
			disk_used_gb: 4,
			keep_awake: false,
			default_repo: `Heracraft/${overrides.slug}`,
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 1,
			...overrides
		});

		const otherThread: ThreadSummary = {
			id: 'thr-other-1',
			machine: 'other',
			title: 'Other live thread',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '/home/dev/other',
			branch: 'main',
			access_mode: 'supervised',
			status: 'idle',
			bucket: 'ready',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			created_at: '2026-12-16T01:00:00Z',
			updated_at: '2026-12-16T02:00:00Z',
			turn_count: 1,
			context_tokens: 100,
			output_tokens: 50
		};

		const request = vi.fn(async (path: string): Promise<DesktopRequestResult> => {
			if (path === '/desktop/v1/fleet') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						machines: [
							makeDesktopMachine({ slug: 'kanali', state: 'running' }),
							makeDesktopMachine({ slug: 'other', state: 'running' }),
							makeDesktopMachine({ slug: 'failing', state: 'running' }),
							makeDesktopMachine({ slug: 'malformed', state: 'running' }),
							makeDesktopMachine({ slug: 'stoppedbox', state: 'stopped' }),
							makeDesktopMachine({
								slug: 'restingbox',
								state: 'running',
								resting: { since: '2026-12-16T00:00:00Z', tier: 'frozen' }
							})
						],
						needs_you_count: 0,
						active_count: 4
					})
				};
			}
			if (path === '/desktop/v1/asks?state=pending') {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
			}
			if (path === '/desktop/v1/machines/kanali/workspace/api/v1/threads') {
				// Simulate hung guest that never responds before the 8s cloud timeout.
				return await new Promise<DesktopRequestResult>(() => {});
			}
			if (path === '/desktop/v1/machines/failing/workspace/api/v1/threads') {
				return { status: 502, headers: {}, bodyText: JSON.stringify({ error: 'bad gateway' }) };
			}
			if (path.startsWith('/desktop/v1/machines/malformed/workspace/api/v1/threads')) {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ ok: true }) };
			}
			if (path === '/desktop/v1/machines/other/workspace/api/v1/threads') {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [otherThread] }) };
			}
			return { status: 404, headers: {}, bodyText: '{}' };
		});

		installMockBridge({
			info: {
				version: '0.1.0',
				platform: 'linux',
				mode: 'cloud',
				daemonAddr: '127.0.0.1:49152',
				isMac: false,
				popout: null
			},
			request
		});

		await desktopGetFleet();

		const listPromise = desktopListThreads();
		await vi.advanceTimersByTimeAsync(8_100);
		const res = await listPromise;

		expect(res.queried_machines).toEqual(['other']);
		expect(res.threads.map((t) => `${t.machine}::${t.id}`)).toEqual(['other::thr-other-1']);
		expect(
			request.mock.calls.some(([p]) => String(p).includes('/machines/stoppedbox/workspace/'))
		).toBe(false);
		expect(
			request.mock.calls.some(([p]) => String(p).includes('/machines/restingbox/workspace/'))
		).toBe(false);

		// Single-machine query with non-array payload must also not claim authoritative coverage.
		const malformedSingle = await desktopListThreads({ machine: 'malformed' });
		expect(malformedSingle.threads).toEqual([]);
		expect(malformedSingle.queried_machines).toEqual([]);
	});

	it('Desktop cloud mode uses workspaceThreadCache and skips /threads after stopping a machine', async () => {
		const makeDesktopMachine = (overrides: Partial<Machine> & { slug: string }): Machine => ({
			name: overrides.slug,
			state: 'running',
			size: 'small',
			is_local: false,
			memory_mb: 4096,
			memory_used_mb: 512,
			disk_gb: 20,
			disk_used_gb: 4,
			keep_awake: false,
			default_repo: `Heracraft/${overrides.slug}`,
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 1,
			...overrides
		});

		const kanaliThread: ThreadSummary = {
			id: 'thr-kanali-1',
			machine: 'kanali',
			title: 'Kanali thread',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '/home/dev/kanali',
			branch: 'main',
			access_mode: 'supervised',
			status: 'idle',
			bucket: 'ready',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			created_at: '2026-12-16T01:00:00Z',
			updated_at: '2026-12-16T02:00:00Z',
			turn_count: 1,
			context_tokens: 100,
			output_tokens: 50
		};

		const otherThread: ThreadSummary = {
			...kanaliThread,
			id: 'thr-other-1',
			machine: 'other',
			title: 'Other thread',
			worktree: '/home/dev/other'
		};

		let kanaliState: Machine['state'] = 'running';
		let kanaliResting: Machine['resting'] = undefined;
		let kanaliThreadsCalls = 0;

		const request = vi.fn(async (path: string, init?: { method?: string }): Promise<DesktopRequestResult> => {
			if (path === '/desktop/v1/health') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						ok: true,
						version: '0.1.0',
						mode: 'cloud',
						authenticated: true,
						auth_source: 'keychain',
						active_machines: kanaliState === 'running' ? 2 : 1,
						total_machines: 2,
						active_tunnels: 0,
						pending_asks: 0,
						active_bridges: 0
					})
				};
			}
			if (path === '/desktop/v1/fleet') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						machines: [
							makeDesktopMachine({ slug: 'kanali', state: kanaliState, resting: kanaliResting }),
							makeDesktopMachine({ slug: 'other', state: 'running' })
						],
						needs_you_count: 0,
						active_count: kanaliState === 'running' ? 2 : 1
					})
				};
			}
			if (path === '/desktop/v1/asks?state=pending') {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
			}
			if (path === '/desktop/v1/workspace-state') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({ revision: 1, state: null })
				};
			}
			if (path.startsWith('/desktop/v1/machines/kanali/workspace/api/v1/threads')) {
				kanaliThreadsCalls += 1;
				return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [kanaliThread] }) };
			}
			if (path.startsWith('/desktop/v1/machines/other/workspace/api/v1/threads')) {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [otherThread] }) };
			}
			if (path === '/desktop/v1/machines/kanali/stop' && init?.method === 'POST') {
				kanaliState = 'stopped';
				kanaliResting = undefined;
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						machine: makeDesktopMachine({ slug: 'kanali', state: 'stopped' })
					})
				};
			}
			if (path.includes('/workspace/api/v1/machines/kanali/threads/thr-kanali-1')) {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						thread: { ...kanaliThread, turns: [], queue: [], pending_approvals: [] }
					})
				};
			}
			if (path.includes('/workspace/api/v1/machines/')) {
				return { status: 200, headers: {}, bodyText: JSON.stringify({}) };
			}
			if (path.includes('/asks')) {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
			}
			return { status: 200, headers: {}, bodyText: '{}' };
		});

		installMockBridge({
			info: {
				version: '0.1.0',
				platform: 'linux',
				mode: 'cloud',
				daemonAddr: '127.0.0.1:49152',
				isMac: false,
				popout: null
			},
			request
		});

		const store = new WorkspaceStore();
		await store.init();
		expect(workspaceMode.isHosted).toBe(false);
		expect([...store.queriedMachines].sort()).toEqual(['kanali', 'other']);
		expect(workspaceThreadCache.getMachineSummaries('kanali').map((t) => t.id)).toEqual([
			'thr-kanali-1'
		]);

		// When kanali rests, refreshFleet + refreshThreads keeps kanali's cached thread in sidebar
		// without marking kanali as authoritatively queried.
		kanaliResting = { since: '2026-12-16T03:00:00Z', tier: 'frozen' };
		await store.refreshFleet();
		await store.refreshThreads();
		expect(store.queriedMachines).toEqual(['other']);
		expect(store.threads.map((t) => `${t.machine}::${t.id}`)).toContain('kanali::thr-kanali-1');

		// When kanali is stopped via runLifecycle, Desktop cloud mode drops kanali from queriedMachines
		// and does not fire a /threads request against the stopped machine.
		kanaliResting = undefined;
		await store.refreshFleet();
		const callsBeforeStop = kanaliThreadsCalls;
		await store.runLifecycle('kanali', 'stop');
		expect(kanaliThreadsCalls).toBe(callsBeforeStop);
		expect(store.queriedMachines).not.toContain('kanali');

		store.dispose();
	});

	it('parses 409 workspace-state conflicts even when error.detail omits user_id', async () => {
		installMockBridge({
			request: vi.fn(async () => ({
				status: 409,
				headers: {},
				bodyText: JSON.stringify({
					error: {
						code: 'conflict',
						message: 'workspace state revision conflict',
						detail: {
							revision: 7,
							updated_at: '2026-12-16T12:00:00Z',
							state: { version: 1, rail_group_mode: 'groups' }
						}
					}
				})
			}))
		});

		const res = await desktopPutWorkspaceState(6, { version: 1, rail_group_mode: 'recent' });
		expect(res).toEqual({
			status: 'conflict',
			envelope: {
				user_id: '',
				revision: 7,
				updated_at: '2026-12-16T12:00:00Z',
				state: { version: 1, rail_group_mode: 'groups' }
			}
		});
	});

	it('lists threads across >6 awake machines in bounded concurrency batches with active machine first', async () => {
		const slugs = ['m1', 'm2', 'm3', 'm4', 'm5', 'm6', 'm7', 'm8', 'm9'];
		const startedOrder: string[] = [];
		let inFlight = 0;
		let maxInFlight = 0;

		const request = vi.fn(async (path: string) => {
			if (path === '/desktop/v1/fleet') {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						machines: slugs.map((slug) => ({
							slug,
							name: slug,
							state: 'running',
							size: 'small',
							is_local: false,
							memory_mb: 4096,
							memory_used_mb: 512,
							disk_gb: 50,
							disk_used_gb: 5,
							keep_awake: false,
							default_repo: '',
							active_ports: 0,
							pending_approvals: 0,
							active_threads: 1
						})),
						needs_you_count: 0,
						active_count: slugs.length
					})
				};
			}
			if (path === '/desktop/v1/asks?state=pending') {
				return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
			}
			const threadMatch = path.match(/^\/desktop\/v1\/machines\/([^/]+)\/workspace\/api\/v1\/threads/);
			if (threadMatch) {
				const slug = threadMatch[1];
				startedOrder.push(slug);
				inFlight += 1;
				maxInFlight = Math.max(maxInFlight, inFlight);
				await new Promise((r) => setTimeout(r, 15));
				inFlight -= 1;
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						threads: [
							{
								id: `thr-${slug}`,
								machine: slug,
								title: `Thread ${slug}`,
								agent: 'claude',
								status: 'idle',
								unread: false,
								updated_at: '2026-12-16T00:00:00Z'
							}
						]
					})
				};
			}
			if (path.includes('/threads/thr-m8')) {
				return {
					status: 200,
					headers: {},
					bodyText: JSON.stringify({
						thread: {
							id: 'thr-m8',
							machine: 'm8',
							title: 'Thread m8',
							agent: 'claude',
							status: 'idle',
							unread: false,
							updated_at: '2026-12-16T00:00:00Z',
							turns: [],
							queue: [],
							pending_approvals: []
						}
					})
				};
			}
			return { status: 200, headers: {}, bodyText: '{}' };
		});

		installMockBridge({ request });
		await desktopGetFleet();
		// Hint m8 as active machine before listing all threads.
		await desktopGetThread('m8', 'thr-m8');

		const listed = await desktopListThreads();
		expect(startedOrder[0]).toBe('m8');
		expect(maxInFlight).toBeLessThanOrEqual(6);
		expect(listed.queried_machines?.sort()).toEqual([...slugs].sort());
		expect(listed.threads.map((t) => t.machine).sort()).toEqual([...slugs].sort());
	});

	it('applies 15s timeoutMs to thread and cloud resource fetches and calls cancelRequest on abort/timeout', async () => {
		const seenTimeouts = new Map<string, number | undefined>();
		const cancelRequest = vi.fn();
		const request = vi.fn(
			async (
				path: string,
				init?: { method?: string; timeoutMs?: number; requestId?: string }
			): Promise<DesktopRequestResult> => {
				seenTimeouts.set(path, init?.timeoutMs);
				if (path.includes('/slow-abort')) {
					return new Promise<DesktopRequestResult>(() => {});
				}
				if (path.includes('/threads/t1')) {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							thread: {
								id: 't1',
								machine: 'kanali',
								title: 'T1',
								agent: 'claude',
								status: 'idle',
								unread: false,
								updated_at: '2026-12-16T00:00:00Z',
								turns: [],
								queue: [],
								pending_approvals: []
							}
						})
					};
				}
				if (path.includes('/agents')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ agents: [] }) };
				}
				if (path.includes('/commands')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ commands: [] }) };
				}
				if (path.includes('/terminals')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ windows: [] }) };
				}
				if (path.includes('/preferences')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ notify_when_away: true }) };
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			}
		);

		installMockBridge({
			info: {
				version: '0.1.0',
				platform: 'linux',
				mode: 'cloud',
				daemonAddr: '127.0.0.1:49152',
				isMac: false,
				popout: null
			},
			request,
			cancelRequest
		});

		await desktopGetThread('kanali', 't1');
		await desktopGetAgents('kanali');
		await desktopGetCommands('kanali');
		await desktopGetGovernance('kanali');
		await desktopGetTerminals('kanali');
		await desktopGetPreferences('kanali');
		await desktopWorkspaceRequest('kanali', '/machines/kanali/git/diff');
		await desktopWorkspaceRequest('kanali', '/machines/kanali/ports');
		await desktopWorkspaceRequest('kanali', '/machines/kanali/scripts?worktree=%2Fw');

		for (const [p, ms] of seenTimeouts.entries()) {
			expect(ms, `expected 15000ms timeout on ${p}`).toBe(15_000);
		}

		const ac = new AbortController();
		const pending = desktopFetchJson('/desktop/v1/machines/kanali/workspace/api/v1/slow-abort', {
			signal: ac.signal
		});
		ac.abort();
		await expect(pending).rejects.toThrow(/aborted/i);
		expect(cancelRequest).toHaveBeenCalledTimes(1);
	});

	it('recomputes daemon origin and reconnects SSE streams immediately on onDaemonRestarted', () => {
		const openedUrls: string[] = [];
		const closedUrls: string[] = [];
		class MockEventSource {
			readonly url: string;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			constructor(url: string) {
				this.url = url;
				openedUrls.push(url);
			}
			addEventListener() {}
			close() {
				closedUrls.push(this.url);
			}
		}

		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = MockEventSource as unknown as typeof EventSource;
		try {
			let daemonAddr = '127.0.0.1:49152';
			let restartCb: ((info: { daemonAddr: string; mode: string }) => void) | undefined;
			const unsubMock = vi.fn(() => {
				restartCb = undefined;
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					get daemonAddr() {
						return daemonAddr;
					},
					isMac: false,
					popout: null
				},
				onDaemonRestarted: vi.fn((cb) => {
					restartCb = cb;
					return unsubMock;
				})
			});

			const stream = desktopConnectEvents({ onEvent: vi.fn() }, { machine: 'kanali' });
			expect(openedUrls).toEqual([
				'http://127.0.0.1:49152/desktop/v1/events?machine=kanali',
				'http://127.0.0.1:49152/desktop/v1/machines/kanali/workspace/api/v1/events/stream'
			]);

			// Sidecar restarts on a new ephemeral port: SSE streams must immediately re-open against it.
			daemonAddr = '127.0.0.1:59153';
			restartCb?.({ daemonAddr, mode: 'cloud' });
			expect(closedUrls).toEqual([
				'http://127.0.0.1:49152/desktop/v1/events?machine=kanali',
				'http://127.0.0.1:49152/desktop/v1/machines/kanali/workspace/api/v1/events/stream'
			]);
			expect(openedUrls.slice(2)).toEqual([
				'http://127.0.0.1:59153/desktop/v1/events?machine=kanali',
				'http://127.0.0.1:59153/desktop/v1/machines/kanali/workspace/api/v1/events/stream'
			]);

			stream.close();
			expect(unsubMock).toHaveBeenCalledTimes(1);
			// Subsequent restart events after close must be ignored.
			daemonAddr = '127.0.0.1:60000';
			restartCb?.({ daemonAddr, mode: 'cloud' });
			expect(openedUrls).toHaveLength(4);
		} finally {
			globalThis.EventSource = origEventSource;
		}
	});

	it('tracks wsSource CLOSED errors without daemonSource masking status and reconnects with backoff + onReconnect', async () => {
		vi.useFakeTimers();

		class FakeEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readonly url: string;
			readyState = FakeEventSource.CONNECTING;
			closed = false;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			listeners = new Map<string, Array<(ev: MessageEvent<string>) => void>>();
			constructor(url: string) {
				this.url = url;
				instances.push(this);
			}
			addEventListener(type: string, cb: (ev: MessageEvent<string>) => void) {
				const arr = this.listeners.get(type) ?? [];
				arr.push(cb);
				this.listeners.set(type, arr);
			}
			emit(type: string, data: string) {
				for (const cb of this.listeners.get(type) ?? []) {
					cb({ data } as MessageEvent<string>);
				}
			}
			close() {
				this.closed = true;
				this.readyState = FakeEventSource.CLOSED;
			}
		}

		const instances: FakeEventSource[] = [];
		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				}
			});

			const statuses: string[] = [];
			const onReconnect = vi.fn();
			const stream = desktopConnectEvents(
				{
					onEvent: vi.fn(),
					onStatus: (s) => statuses.push(s),
					onReconnect
				},
				{ machine: 'kanali' }
			);

			expect(instances).toHaveLength(2);
			const daemonEs = instances[0];
			const wsEs1 = instances[1];

			// daemonSource opens first — MUST NOT report 'connected' while wsSource is still connecting.
			daemonEs.readyState = FakeEventSource.OPEN;
			daemonEs.onopen?.();
			expect(statuses).toEqual([]);

			// wsSource fails with HTTP 403/502 (Chromium sets readyState = CLOSED and fires onerror).
			wsEs1.readyState = FakeEventSource.CLOSED;
			wsEs1.onerror?.();
			expect(wsEs1.closed).toBe(true);
			expect(statuses).toEqual(['reconnecting']);

			// Even if daemonSource re-opens, it MUST NOT mask dead wsSource as 'connected'.
			daemonEs.onopen?.();
			expect(statuses).toEqual(['reconnecting']);

			// Backoff timer fires (500ms + <150ms jitter) and opens a fresh wsSource.
			await vi.advanceTimersByTimeAsync(700);
			expect(instances).toHaveLength(3);
			const wsEs2 = instances[2];
			expect(wsEs2.url).toContain('/desktop/v1/machines/kanali/workspace/api/v1/events/stream');

			// Fail 4 more times to cross the >4 consecutive failures threshold -> 'offline'.
			for (let i = 0; i < 4; i++) {
				const cur = instances[instances.length - 1];
				cur.readyState = FakeEventSource.CLOSED;
				cur.onerror?.();
				await vi.advanceTimersByTimeAsync(16_000);
			}
			expect(statuses).toEqual(['reconnecting', 'offline']);

			// Next wsSource succeeds -> reports 'connected' AND triggers onReconnect() to reconcile missed events!
			const wsEsRecovered = instances[instances.length - 1];
			wsEsRecovered.readyState = FakeEventSource.OPEN;
			wsEsRecovered.onopen?.();
			expect(statuses).toEqual(['reconnecting', 'offline', 'connected']);
			expect(onReconnect).toHaveBeenCalledTimes(1);

			// Teardown clears any pending timers and closes sources cleanly.
			wsEsRecovered.readyState = FakeEventSource.CLOSED;
			wsEsRecovered.onerror?.();
			const countBeforeClose = instances.length;
			stream.close();
			await vi.advanceTimersByTimeAsync(20_000);
			expect(instances).toHaveLength(countBeforeClose);
		} finally {
			globalThis.EventSource = origEventSource;
		}
	});

	it('surfaces wsSource transient CONNECTING drops and calls onReconnect when native EventSource recovers', () => {
		class FakeEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readonly url: string;
			readyState = FakeEventSource.CONNECTING;
			closed = false;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			constructor(url: string) {
				this.url = url;
				instances.push(this);
			}
			addEventListener() {}
			close() {
				this.closed = true;
				this.readyState = FakeEventSource.CLOSED;
			}
		}

		const instances: FakeEventSource[] = [];
		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				}
			});

			const statuses: string[] = [];
			const onReconnect = vi.fn();
			const stream = desktopConnectEvents(
				{
					onEvent: vi.fn(),
					onStatus: (s) => statuses.push(s),
					onReconnect
				},
				{ machine: 'kanali' }
			);

			const wsEs = instances[1];
			// Clean initial open: status -> 'connected', no spurious onReconnect.
			wsEs.readyState = FakeEventSource.OPEN;
			wsEs.onopen?.();
			expect(statuses).toEqual(['connected']);
			expect(onReconnect).not.toHaveBeenCalled();

			// Transient drop (readyState = CONNECTING): keep wsEs open so Last-Event-ID is preserved,
			// but report 'reconnecting' immediately so fallback polling can run.
			wsEs.readyState = FakeEventSource.CONNECTING;
			wsEs.onerror?.();
			expect(wsEs.closed).toBe(false);
			expect(statuses).toEqual(['connected', 'reconnecting']);

			// Native EventSource reconnects -> 'connected' + onReconnect().
			wsEs.readyState = FakeEventSource.OPEN;
			wsEs.onopen?.();
			expect(statuses).toEqual(['connected', 'reconnecting', 'connected']);
			expect(onReconnect).toHaveBeenCalledTimes(1);

			stream.close();
		} finally {
			globalThis.EventSource = origEventSource;
		}
	});

	it('updates cachedMachines on wake/create/restart and opens/closes wsSource on fleet_updated transitions', async () => {
		vi.useFakeTimers();

		class FakeEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readonly url: string;
			readyState = FakeEventSource.CONNECTING;
			closed = false;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			listeners = new Map<string, Array<(ev: MessageEvent<string>) => void>>();
			constructor(url: string) {
				this.url = url;
				instances.push(this);
			}
			addEventListener(type: string, cb: (ev: MessageEvent<string>) => void) {
				const arr = this.listeners.get(type) ?? [];
				arr.push(cb);
				this.listeners.set(type, arr);
			}
			emit(type: string, data: string) {
				for (const cb of this.listeners.get(type) ?? []) {
					cb({ data } as MessageEvent<string>);
				}
			}
			close() {
				this.closed = true;
				this.readyState = FakeEventSource.CLOSED;
			}
		}

		const makeMachine = (overrides: Partial<Machine> & { slug: string }): Machine => ({
			name: overrides.slug,
			state: 'running',
			size: 'small',
			is_local: false,
			memory_mb: 4096,
			memory_used_mb: 512,
			disk_gb: 20,
			disk_used_gb: 4,
			keep_awake: false,
			default_repo: `Heracraft/${overrides.slug}`,
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0,
			...overrides
		});

		const instances: FakeEventSource[] = [];
		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		try {
			const request = vi.fn(async (path: string): Promise<DesktopRequestResult> => {
				if (path === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [
								makeMachine({
									slug: 'kanali',
									state: 'running',
									resting: { since: '2026-12-17T00:00:00Z', tier: 'frozen' }
								})
							],
							needs_you_count: 0,
							active_count: 0
						})
					};
				}
				if (path === '/desktop/v1/asks?state=pending') {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
				}
				if (path === '/desktop/v1/machines/kanali/start') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machine: makeMachine({ slug: 'kanali', state: 'running' })
						})
					};
				}
				if (path === '/desktop/v1/machines') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machine: makeMachine({ slug: 'newbox', state: 'running' })
						})
					};
				}
				if (path === '/desktop/v1/machines/kanali/restart') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machine: makeMachine({ slug: 'kanali', state: 'running' })
						})
					};
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				},
				request
			});

			// 1. Seed resting machine in cachedMachines; connecting skips wsSource while resting.
			await desktopGetFleet();
			const stream = desktopConnectEvents({ onEvent: vi.fn() }, { machine: 'kanali' });
			expect(instances.map((i) => i.url)).toEqual([
				'http://127.0.0.1:49152/desktop/v1/events?machine=kanali'
			]);
			const daemonEs = instances[0];

			// 2. fleet_updated wakes kanali -> immediately opens wsSource without waiting.
			daemonEs.emit(
				'fleet_updated',
				JSON.stringify({
					payload: {
						machines: [makeMachine({ slug: 'kanali', state: 'running' })],
						needs_you_count: 0
					}
				})
			);
			expect(instances).toHaveLength(2);
			const wsEs = instances[1];
			expect(wsEs.url).toBe(
				'http://127.0.0.1:49152/desktop/v1/machines/kanali/workspace/api/v1/events/stream'
			);

			// 3. Even if wsSource is backing off on error, fleet_updated marking machine stopped
			// MUST close wsSource and stop retry timers (no tight retry loop against stopped VM).
			wsEs.readyState = FakeEventSource.CLOSED;
			wsEs.onerror?.();
			daemonEs.emit(
				'fleet_updated',
				JSON.stringify({
					payload: {
						machines: [makeMachine({ slug: 'kanali', state: 'stopped' })],
						needs_you_count: 0
					}
				})
			);
			expect(wsEs.closed).toBe(true);
			await vi.advanceTimersByTimeAsync(20_000);
			expect(instances).toHaveLength(2);
			stream.close();

			// 4. desktopRunLifecycle / desktopCreateMachine / desktopRestartMachine upsert cachedMachines
			// immediately so opening desktopConnectEvents right after start sees kanali as awake.
			await desktopRunLifecycle('kanali', 'start');
			const streamAfterStart = desktopConnectEvents({ onEvent: vi.fn() }, { machine: 'kanali' });
			expect(instances.slice(2).map((i) => i.url)).toEqual([
				'http://127.0.0.1:49152/desktop/v1/events?machine=kanali',
				'http://127.0.0.1:49152/desktop/v1/machines/kanali/workspace/api/v1/events/stream'
			]);
			streamAfterStart.close();

			await desktopCreateMachine({ name: 'newbox', size: 'small' });
			const streamAfterCreate = desktopConnectEvents({ onEvent: vi.fn() }, { machine: 'newbox' });
			expect(instances.slice(4).map((i) => i.url)).toEqual([
				'http://127.0.0.1:49152/desktop/v1/events?machine=newbox',
				'http://127.0.0.1:49152/desktop/v1/machines/newbox/workspace/api/v1/events/stream'
			]);
			streamAfterCreate.close();

			await desktopRestartMachine('kanali');
		} finally {
			globalThis.EventSource = origEventSource;
		}
	});

	it('changes a size in one request that outlasts the daemon’s own limit', async () => {
		const request = vi.fn<NonNullable<ReposeDesktopBridge['request']>>(async () => ({
			status: 200,
			headers: {},
			bodyText: JSON.stringify({ machine: { slug: 'kanali', state: 'running', size: 'xl' } })
		}));
		installMockBridge({ request });
		await expect(workspaceApi.changeMachineSize('kanali', 'xl')).resolves.toMatchObject({
			machine: { slug: 'kanali', size: 'xl' }
		});
		expect(request).toHaveBeenCalledExactlyOnceWith(
			'/desktop/v1/machines/kanali/size',
			expect.objectContaining({ method: 'POST', body: '{"size":"xl"}' })
		);
		// internal/desktopd's sizeChangeTimeout: timing out first would hide how it ended.
		expect(request.mock.calls[0][1]?.timeoutMs).toBeGreaterThan(10 * 60_000);
	});

	it('opens wsSource in Desktop local mode even when opts.machine is omitted', () => {
		const openedUrls: string[] = [];
		class FakeEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readonly url: string;
			readyState = FakeEventSource.CONNECTING;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			constructor(url: string) {
				this.url = url;
				openedUrls.push(url);
			}
			addEventListener() {}
			close() {}
		}

		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'local',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				}
			});

			const stream = desktopConnectEvents({ onEvent: vi.fn() });
			expect(openedUrls).toEqual([
				'http://127.0.0.1:49152/desktop/v1/events',
				'http://127.0.0.1:49152/desktop/v1/machines/local/workspace/api/v1/events/stream'
			]);
			stream.close();
		} finally {
			globalThis.EventSource = origEventSource;
		}
	});

	it('subscribes to every canonical WORKSPACE_SSE_TYPES event including relay.message, relay.delivery, relay.peers', () => {
		class FakeEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readonly url: string;
			readyState = FakeEventSource.CONNECTING;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			listeners = new Map<string, Array<(ev: MessageEvent<string>) => void>>();
			constructor(url: string) {
				this.url = url;
				instances.push(this);
			}
			addEventListener(type: string, cb: (ev: MessageEvent<string>) => void) {
				const arr = this.listeners.get(type) ?? [];
				arr.push(cb);
				this.listeners.set(type, arr);
			}
			emit(type: string, data: string) {
				for (const cb of this.listeners.get(type) ?? []) {
					cb({ data } as MessageEvent<string>);
				}
			}
			close() {}
		}

		const instances: FakeEventSource[] = [];
		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				}
			});

			const received: string[] = [];
			const stream = desktopConnectEvents(
				{ onEvent: (ev) => received.push(ev.type) },
				{ machine: 'kanali' }
			);

			const wsEs = instances[1];
			expect(workspaceApi.WORKSPACE_SSE_TYPES).toContain('relay.message');
			expect(workspaceApi.WORKSPACE_SSE_TYPES).toContain('relay.delivery');
			expect(workspaceApi.WORKSPACE_SSE_TYPES).toContain('relay.peers');

			for (const evType of workspaceApi.WORKSPACE_SSE_TYPES) {
				expect(wsEs.listeners.has(evType), `missing SSE listener for ${evType}`).toBe(true);
				wsEs.emit(evType, JSON.stringify({ payload: { ok: true } }));
			}
			expect(received).toEqual([...workspaceApi.WORKSPACE_SSE_TYPES]);
			stream.close();
		} finally {
			globalThis.EventSource = origEventSource;
		}
	});

	it('desktopFetchAttachmentBlob fetches via daemon proxy, validates paths, parses headers, and propagates status', async () => {
		const origFetch = globalThis.fetch;
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				}
			});

			const seenUrls: string[] = [];
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				seenUrls.push(url);
				if (url.endsWith('/attachments/att-quoted')) {
					return new Response(new Uint8Array([137, 80, 78, 71]), {
						status: 200,
						headers: {
							'Content-Type': 'image/png; charset=binary',
							'Content-Disposition': 'attachment; filename="shot 1.png"'
						}
					});
				}
				if (url.endsWith('/attachments/att-rfc5987')) {
					return new Response(new Uint8Array([1, 2, 3]), {
						status: 200,
						headers: {
							'Content-Type': 'application/pdf',
							'Content-Disposition': "attachment; filename*=UTF-8''report%20final.pdf"
						}
					});
				}
				if (url.endsWith('/attachments/att-missing')) {
					return new Response(JSON.stringify({ error: 'not found' }), { status: 404 });
				}
				if (url.endsWith('/attachments/att-503')) {
					return new Response('upstream unavailable', { status: 503 });
				}
				throw new Error(`unexpected fetch: ${url}`);
			});

			const res1 = await desktopFetchAttachmentBlob(
				'kanali',
				'/api/v1/machines/kanali/attachments/att-quoted'
			);
			expect(seenUrls[0]).toBe(
				'http://127.0.0.1:49152/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/attachments/att-quoted'
			);
			expect(res1.contentType).toBe('image/png');
			expect(res1.filename).toBe('shot 1.png');
			expect(res1.blob.size).toBe(4);

			const res2 = await desktopFetchAttachmentBlob(
				'kanali',
				'/api/v1/machines/kanali/attachments/att-rfc5987'
			);
			expect(res2.contentType).toBe('application/pdf');
			expect(res2.filename).toBe('report final.pdf');

			await expect(
				desktopFetchAttachmentBlob('kanali', '/api/v1/machines/kanali/attachments/att-missing')
			).rejects.toMatchObject({ status: 404 });

			await expect(
				desktopFetchAttachmentBlob('kanali', '/api/v1/machines/kanali/attachments/att-503')
			).rejects.toMatchObject({ status: 503 });

			const unsafeUrls = [
				'https://evil.example/api/v1/machines/kanali/attachments/1',
				'http://127.0.0.1:9999/api/v1/machines/kanali/attachments/1',
				'//evil.example/api/v1/machines/kanali/attachments/1',
				'/api/v1/../desktop/v1/secrets',
				'/api/v1/machines/kanali/%2e%2e/secrets',
				'/api/v1/machines/kanali\\attachments/1',
				'/desktop/v1/health',
				''
			];
			for (const bad of unsafeUrls) {
				await expect(desktopFetchAttachmentBlob('kanali', bad)).rejects.toBeInstanceOf(
					DesktopRequestError
				);
			}
		} finally {
			globalThis.fetch = origFetch;
		}
	});

	it('hydrates and downloads attachments end-to-end in Desktop mode (workspaceMode.isHosted === false)', async () => {
		const origFetch = globalThis.fetch;
		const origCreateObjectURL = URL.createObjectURL;
		const origRevokeObjectURL = URL.revokeObjectURL;
		let blobSeq = 0;
		const revoked: string[] = [];

		URL.createObjectURL = vi.fn(() => `blob:repose-app://desktop/att-${++blobSeq}`);
		URL.revokeObjectURL = vi.fn((u: string) => {
			revoked.push(u);
		});

		try {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceMode.setModeForTest('local');
			expect(workspaceApi.needsAttachmentHydration()).toBe(false);

			const att1 = {
				id: 'att-1',
				name: 'screen.png',
				kind: 'image' as const,
				mime: 'image/png',
				is_image: true,
				url: '/api/v1/machines/kanali/attachments/att-1',
				preview_url: '/api/v1/machines/kanali/attachments/att-1'
			};
			const att2 = {
				id: 'att-2',
				name: 'shot2.png',
				kind: 'image' as const,
				mime: 'image/png',
				is_image: true,
				url: '/api/v1/machines/kanali/attachments/att-2',
				preview_url: '/api/v1/machines/kanali/attachments/att-2'
			};
			const docAtt = {
				id: 'att-doc',
				name: 'notes.txt',
				kind: 'file' as const,
				mime: 'text/plain',
				is_image: false,
				url: '/api/v1/machines/kanali/attachments/att-doc'
			};

			const makeDetail = (atts = [att1]) => ({
				id: 'thr-img',
				machine: 'kanali',
				title: 'Images',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				worktree: '/home/dev/kanali',
				branch: 'main',
				access_mode: 'full',
				status: 'idle',
				bucket: 'ready',
				pinned: false,
				settled: false,
				diff_additions: 0,
				diff_deletions: 0,
				turn_count: 1,
				context_tokens: 0,
				output_tokens: 0,
				updated_at: '2026-12-17T00:00:00Z',
				turns: [
					{
						id: 't-1',
						index: 0,
						prompt: 'inspect this',
						created_at: '2026-12-17T00:00:00Z',
						steps: [],
						assistant_md: 'done',
						streaming: false,
						edited_files: [],
						context_tokens: 0,
						output_tokens: 0,
						attachments: atts
					}
				],
				queue: [],
				pending_approvals: []
			});

			const request = vi.fn(async (path: string): Promise<DesktopRequestResult> => {
				if (/\/threads\/thr-img(\?view=light\S*)?$/.test(path)) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ thread: makeDetail([att1]) }) };
				}
				if (path.endsWith('/threads')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ thread: makeDetail([att1]) }) };
				}
				if (path.endsWith('/threads/thr-img/rewind')) {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							thread: makeDetail([att1]),
							prompt: 'inspect this',
							reverted_files: false,
							attachments: [att2]
						})
					};
				}
				if (path.endsWith('/preview/screenshot') || path.endsWith('/browser/screenshot')) {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							attachment: att1,
							width: 1280,
							height: 720
						})
					};
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request
			});

			expect(workspaceMode.isHosted).toBe(false);
			expect(workspaceApi.needsAttachmentHydration()).toBe(true);

			let attachmentBlobFetches = 0;
			globalThis.fetch = vi.fn<typeof fetch>(async (input, init) => {
				const url = String(input);
				if (url.endsWith('/attachments') && init?.method === 'POST') {
					return new Response(JSON.stringify({ attachment: att2 }), {
						status: 200,
						headers: { 'Content-Type': 'application/json' }
					});
				}
				if (url.endsWith('/attachments/att-1') || url.endsWith('/attachments/att-2')) {
					attachmentBlobFetches += 1;
					return new Response(new Uint8Array([137, 80, 78, 71]), {
						status: 200,
						headers: { 'Content-Type': 'image/png' }
					});
				}
				if (url.endsWith('/attachments/att-doc')) {
					return new Response('hello world', {
						status: 200,
						headers: {
							'Content-Type': 'text/plain',
							'Content-Disposition': 'attachment; filename="notes.txt"'
						}
					});
				}
				throw new Error(`unexpected fetch: ${url}`);
			});

			// 1. getThread returns immediately without blocking on blob downloads; hydrateHostedThreadDetail hydrates via host fetchAttachmentBlob
			const got = await workspaceApi.getThread('kanali', 'thr-img');
			expect(attachmentBlobFetches).toBe(0);
			const hydratedGot = await workspaceApi.hydrateHostedThreadDetail('kanali', got.thread);
			expect(hydratedGot.turns[0].attachments?.[0].preview_url).toMatch(/^blob:/);
			expect(attachmentBlobFetches).toBe(1);

			// 2. createThread synchronously reuses cached blob URL without refetching
			const created = await workspaceApi.createThread('kanali', {
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				prompt: 'inspect this',
				attachments: [att1]
			});
			expect(created.thread.turns[0].attachments?.[0].preview_url).toBe(
				hydratedGot.turns[0].attachments?.[0].preview_url
			);
			expect(attachmentBlobFetches).toBe(1);

			// 3. uploadAttachment mints blob URL immediately from File with zero extra fetch
			const pngFile = new File([new Uint8Array([137, 80, 78, 71])], 'shot2.png', {
				type: 'image/png'
			});
			const uploaded = await workspaceApi.uploadAttachment('kanali', pngFile);
			expect(uploaded.attachment.preview_url).toMatch(/^blob:/);
			expect(attachmentBlobFetches).toBe(1);

			// 4. rewindThread synchronously applies cached blob URLs to both thread turns and returned composer attachments
			const rewound = await workspaceApi.rewindThread('kanali', 'thr-img', {
				turn_index: 0,
				revert_files: false
			});
			expect(rewound.thread.turns[0].attachments?.[0].preview_url).toMatch(/^blob:/);
			expect(rewound.attachments?.[0].preview_url).toBe(uploaded.attachment.preview_url);

			// 5. capturePreviewScreenshot & captureBrowserScreenshot hydrate attachments in Desktop mode
			const previewShot = await workspaceApi.capturePreviewScreenshot('kanali', 3000);
			expect(previewShot.attachment.preview_url).toBe(
				hydratedGot.turns[0].attachments?.[0].preview_url
			);
			const browserShot = await workspaceApi.captureBrowserScreenshot('kanali');
			expect(browserShot.attachment.preview_url).toBe(
				hydratedGot.turns[0].attachments?.[0].preview_url
			);

			// 6. downloadHostedAttachment fetches via desktopFetchAttachmentBlob and triggers <a download>
			const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
			await workspaceApi.downloadHostedAttachment('kanali', docAtt);
			expect(clickSpy).toHaveBeenCalledTimes(1);
			clickSpy.mockRestore();
			expect(revoked.length).toBe(0);
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			globalThis.fetch = origFetch;
			URL.createObjectURL = origCreateObjectURL;
			URL.revokeObjectURL = origRevokeObjectURL;
		}
	});

	it('WorkspaceStore hydrates unhydrated SSE thread.updated image attachments in Desktop mode', async () => {
		const origFetch = globalThis.fetch;
		const origCreateObjectURL = URL.createObjectURL;
		const origRevokeObjectURL = URL.revokeObjectURL;
		const origEventSource = globalThis.EventSource;
		let blobSeq = 0;

		class FakeEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readonly url: string;
			readyState = FakeEventSource.OPEN;
			onopen: (() => void) | null = null;
			onerror: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			listeners = new Map<string, Array<(ev: MessageEvent<string>) => void>>();
			constructor(url: string) {
				this.url = url;
				instances.push(this);
			}
			addEventListener(type: string, cb: (ev: MessageEvent<string>) => void) {
				const arr = this.listeners.get(type) ?? [];
				arr.push(cb);
				this.listeners.set(type, arr);
			}
			emit(type: string, data: string) {
				for (const cb of this.listeners.get(type) ?? []) {
					cb({ data } as MessageEvent<string>);
				}
			}
			close() {}
		}

		const instances: FakeEventSource[] = [];
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		URL.createObjectURL = vi.fn(() => `blob:repose-app://desktop/sse-${++blobSeq}`);
		URL.revokeObjectURL = vi.fn();

		try {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceMode.setModeForTest('local');

			const baseThread = {
				id: 'thr-sse',
				machine: 'kanali',
				title: 'Live',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				worktree: '/home/dev/kanali',
				branch: 'main',
				access_mode: 'full',
				status: 'idle',
				bucket: 'ready',
				pinned: false,
				settled: false,
				diff_additions: 0,
				diff_deletions: 0,
				turn_count: 1,
				context_tokens: 0,
				output_tokens: 0,
				updated_at: '2026-12-17T00:00:00Z',
				turns: [
					{
						id: 't-1',
						index: 0,
						prompt: 'hi',
						created_at: '2026-12-17T00:00:00Z',
						steps: [],
						assistant_md: 'ok',
						streaming: false,
						edited_files: [],
						context_tokens: 0,
						output_tokens: 0,
						attachments: []
					}
				],
				queue: [],
				pending_approvals: []
			};

			const request = vi.fn(async (path: string): Promise<DesktopRequestResult> => {
				if (path === '/desktop/v1/health') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
					};
				}
				if (path === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [
								{
									slug: 'kanali',
									name: 'kanali',
									state: 'running',
									size: 'small',
									is_local: false,
									memory_mb: 4096,
									memory_used_mb: 512,
									disk_gb: 20,
									disk_used_gb: 4,
									keep_awake: false,
									default_repo: 'Heracraft/kanali',
									active_ports: 0,
									pending_approvals: 0,
									active_threads: 1
								}
							],
							needs_you_count: 0,
							active_count: 1
						})
					};
				}
				if (path === '/desktop/v1/asks?state=pending') {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
				}
				if (path.endsWith('/threads')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [baseThread] }) };
				}
				if (/\/threads\/thr-sse(\?view=light\S*)?$/.test(path)) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ thread: baseThread }) };
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request
			});

			let blobFetches = 0;
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				if (url.endsWith('/attachments/att-sse-1')) {
					blobFetches += 1;
					return new Response(new Uint8Array([137, 80, 78, 71]), {
						status: 200,
						headers: { 'Content-Type': 'image/png' }
					});
				}
				throw new Error(`unexpected fetch: ${url}`);
			});

			const store = new WorkspaceStore();
			await store.init({ machine: 'kanali', threadId: 'thr-sse' });

			const wsEs = instances.find((es) => es.url.includes('/events/stream'));
			expect(wsEs).toBeDefined();

			wsEs!.emit(
				'thread.updated',
				JSON.stringify({
					type: 'thread.updated',
					machine: 'kanali',
					thread_id: 'thr-sse',
					payload: {
						...baseThread,
						turns: [
							{
								...baseThread.turns[0],
								attachments: [
									{
										id: 'att-sse-1',
										name: 'live.png',
										kind: 'image',
										mime: 'image/png',
										is_image: true,
										url: '/api/v1/machines/kanali/attachments/att-sse-1',
										preview_url: '/api/v1/machines/kanali/attachments/att-sse-1'
									}
								]
							}
						]
					}
				})
			);

			await vi.waitFor(() => {
				expect(store.activeThread?.turns[0].attachments?.[0].preview_url).toBe(
					'blob:repose-app://desktop/sse-1'
				);
			});
			expect(blobFetches).toBe(1);
			store.dispose();
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			globalThis.fetch = origFetch;
			globalThis.EventSource = origEventSource;
			URL.createObjectURL = origCreateObjectURL;
			URL.revokeObjectURL = origRevokeObjectURL;
		}
	});

	it('selectThread on uncached thread with 404 attachment fires exactly 1 fetch and never flashes hydrating twice', async () => {
		const origFetch = globalThis.fetch;
		const origEventSource = globalThis.EventSource;

		class NoopEventSource {
			readyState = 1;
			addEventListener() {}
			close() {}
		}
		globalThis.EventSource = NoopEventSource as unknown as typeof EventSource;

		try {
			localStorage.clear();
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			workspaceMode.setModeForTest('local');

			const missingAtt = {
				id: 'att-404-once',
				name: 'gone.png',
				kind: 'image' as const,
				mime: 'image/png',
				is_image: true,
				url: '/api/v1/machines/kanali/attachments/att-404-once',
				preview_url: '/api/v1/machines/kanali/attachments/att-404-once'
			};
			const threadWith404 = {
				id: 'thr-404',
				machine: 'kanali',
				title: 'Missing Image',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				worktree: '/home/dev/kanali',
				branch: 'main',
				access_mode: 'full',
				status: 'idle',
				bucket: 'ready',
				pinned: false,
				settled: false,
				diff_additions: 0,
				diff_deletions: 0,
				turn_count: 1,
				context_tokens: 0,
				output_tokens: 0,
				updated_at: '2026-12-17T00:00:00Z',
				turns: [
					{
						id: 't-1',
						index: 0,
						prompt: 'check shot',
						created_at: '2026-12-17T00:00:00Z',
						steps: [],
						assistant_md: 'ok',
						streaming: false,
						edited_files: [],
						context_tokens: 0,
						output_tokens: 0,
						attachments: [missingAtt]
					}
				],
				queue: [],
				pending_approvals: []
			};

			const request = vi.fn(async (path: string): Promise<DesktopRequestResult> => {
				if (path === '/desktop/v1/health') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
					};
				}
				if (path === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [
								{
									slug: 'kanali',
									name: 'kanali',
									state: 'running',
									size: 'small',
									is_local: false,
									memory_mb: 4096,
									memory_used_mb: 512,
									disk_gb: 20,
									disk_used_gb: 4,
									keep_awake: false,
									default_repo: 'Heracraft/kanali',
									active_ports: 0,
									pending_approvals: 0,
									active_threads: 1
								}
							],
							needs_you_count: 0,
							active_count: 1
						})
					};
				}
				if (path === '/desktop/v1/asks?state=pending') {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
				}
				if (path.endsWith('/threads')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) };
				}
				if (/\/threads\/thr-404(\?view=light\S*)?$/.test(path)) {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ thread: threadWith404 })
					};
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request
			});

			let attachmentFetches = 0;
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				if (url.endsWith('/attachments/att-404-once')) {
					attachmentFetches += 1;
					return new Response(JSON.stringify({ error: 'attachment not found' }), { status: 404 });
				}
				throw new Error(`unexpected fetch: ${url}`);
			});

			const store = new WorkspaceStore();
			await store.init({ machine: 'kanali' });

			await store.selectThread('kanali', 'thr-404');
			await vi.waitFor(() => {
				expect(workspaceApi.isHostedAttachmentPermanentlyFailed('kanali', missingAtt)).toBe(true);
			});

			expect(attachmentFetches).toBe(1);
			expect(store.isAttachmentHydrating('kanali', 'thr-404', missingAtt)).toBe(false);
			store.dispose();
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			globalThis.fetch = origFetch;
			globalThis.EventSource = origEventSource;
		}
	});

	it('strips revoked blob URL from memory thread cache and re-hydrates cleanly on selectThread', async () => {
		const origFetch = globalThis.fetch;
		const origCreateObjectURL = URL.createObjectURL;
		const origRevokeObjectURL = URL.revokeObjectURL;
		const origEventSource = globalThis.EventSource;
		let blobSeq = 0;

		class NoopEventSource {
			readyState = 1;
			addEventListener() {}
			close() {}
		}
		globalThis.EventSource = NoopEventSource as unknown as typeof EventSource;
		URL.createObjectURL = vi.fn(() => `blob:repose-app://desktop/rehydrated-${++blobSeq}`);
		URL.revokeObjectURL = vi.fn();

		try {
			localStorage.clear();
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			workspaceMode.setModeForTest('local');

			const deadBlobUrl = 'blob:repose-app://desktop/revoked-dead-blob';
			const canonicalUrl = '/api/v1/machines/kanali/attachments/att-rehydrate';
			const cachedThread = {
				id: 'thr-stale-blob',
				machine: 'kanali',
				title: 'Cached Stale Blob',
				agent: 'claude' as const,
				model: 'claude-sonnet-4-6',
				worktree: '/home/dev/kanali',
				branch: 'main',
				access_mode: 'full' as const,
				status: 'idle' as const,
				bucket: 'ready' as const,
				pinned: false,
				settled: false,
				diff_additions: 0,
				diff_deletions: 0,
				turn_count: 1,
				context_tokens: 0,
				output_tokens: 0,
				updated_at: '2026-12-17T00:00:00Z',
				turns: [
					{
						id: 't-1',
						index: 0,
						prompt: 'check image',
						created_at: '2026-12-17T00:00:00Z',
						steps: [],
						assistant_md: 'ok',
						streaming: false,
						edited_files: [],
						context_tokens: 0,
						output_tokens: 0,
						attachments: [
							{
								id: 'att-rehydrate',
								name: 'shot.png',
								kind: 'image' as const,
								mime: 'image/png',
								is_image: true,
								url: canonicalUrl,
								preview_url: deadBlobUrl
							}
						]
					}
				],
				queue: [],
				pending_approvals: []
			};

			// Keep getThread pending so selectThread renders straight from memory LRU cache first.
			let resolveGetThread: ((r: DesktopRequestResult) => void) | undefined;
			const request = vi.fn(async (path: string): Promise<DesktopRequestResult> => {
				if (path === '/desktop/v1/health') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
					};
				}
				if (path === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [
								{
									slug: 'kanali',
									name: 'kanali',
									state: 'running',
									size: 'small',
									is_local: false,
									memory_mb: 4096,
									memory_used_mb: 512,
									disk_gb: 20,
									disk_used_gb: 4,
									keep_awake: false,
									default_repo: 'Heracraft/kanali',
									active_ports: 0,
									pending_approvals: 0,
									active_threads: 1
								}
							],
							needs_you_count: 0,
							active_count: 1
						})
					};
				}
				if (path === '/desktop/v1/asks?state=pending') {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
				}
				if (path.endsWith('/threads')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) };
				}
				if (/\/threads\/thr-stale-blob(\?view=light\S*)?$/.test(path)) {
					return await new Promise<DesktopRequestResult>((resolve) => {
						resolveGetThread = resolve;
					});
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request
			});

			let resolveBlobFetch: ((res: Response) => void) | undefined;
			globalThis.fetch = vi.fn<typeof fetch>((input) => {
				const url = String(input);
				if (url.endsWith('/attachments/att-rehydrate')) {
					return new Promise<Response>((resolve) => {
						resolveBlobFetch = resolve;
					});
				}
				throw new Error(`unexpected fetch: ${url}`);
			});

			const store = new WorkspaceStore();
			await store.init({ machine: 'kanali' });

			// Seed memory LRU cache with a thread containing an already-revoked blob URL.
			workspaceThreadCache.setDetail(cachedThread);
			expect(workspaceThreadCache.getDetail('kanali', 'thr-stale-blob')?.source).toBe('memory');
			expect(workspaceApi.isLiveHostedPreviewUrl(deadBlobUrl)).toBe(false);

			const selectPromise = store.selectThread('kanali', 'thr-stale-blob');

			// Immediately after cache hit, the dead blob URL must be stripped (never rendered dead).
			expect(store.activeThread?.turns[0].attachments?.[0].preview_url).toBe(canonicalUrl);
			expect(store.activeThread?.turns[0].attachments?.[0].preview_url).not.toBe(deadBlobUrl);

			// Background hydration completes with a fresh live blob URL.
			resolveBlobFetch?.(
				new Response(new Uint8Array([137, 80, 78, 71]), {
					status: 200,
					headers: { 'Content-Type': 'image/png' }
				})
			);
			await vi.waitFor(() => {
				expect(store.activeThread?.turns[0].attachments?.[0].preview_url).toBe(
					'blob:repose-app://desktop/rehydrated-1'
				);
			});

			resolveGetThread?.({
				status: 200,
				headers: {},
				bodyText: JSON.stringify({
					thread: {
						...cachedThread,
						turns: [
							{
								...cachedThread.turns[0],
								attachments: [
									{
										...cachedThread.turns[0].attachments[0],
										preview_url: canonicalUrl
									}
								]
							}
						]
					}
				})
			});
			await selectPromise;
			expect(store.activeThread?.turns[0].attachments?.[0].preview_url).toBe(
				'blob:repose-app://desktop/rehydrated-1'
			);
			store.dispose();
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			globalThis.fetch = origFetch;
			globalThis.EventSource = origEventSource;
			URL.createObjectURL = origCreateObjectURL;
			URL.revokeObjectURL = origRevokeObjectURL;
		}
	});

	it('exposes bridge state/error and forward process/url on overview extension and applies optimistic bridge toggles', async () => {
		let resolveStart: ((res: DesktopRequestResult) => void) | undefined;
		let rejectStart: ((err: unknown) => void) | undefined;
		let startCall = 0;
		installMockBridge({
			info: {
				version: '0.1.3',
				platform: 'linux',
				mode: 'cloud',
				daemonAddr: '127.0.0.1:49152',
				isMac: false,
				popout: null
			},
			request: vi.fn((path: string) => {
				if (path === '/desktop/v1/tunnels') {
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: { kanali: { auto_forward_enabled: true, ssh_connected: true, master_pid: 42 } },
							forwards: [
								{
									id: 'kanali:out:5173',
									machine: 'kanali',
									direction: 'guest_to_laptop',
									guest_port: 5173,
									guest_host: '127.0.0.1',
									laptop_port: 5173,
									remapped: false,
									process: 'vite',
									url: 'http://localhost:5173',
									status: 'active'
								}
							],
							reverses: []
						})
					});
				}
				if (path === '/desktop/v1/machines/kanali/bridge/start') {
					startCall += 1;
					return new Promise<DesktopRequestResult>((resolve, reject) => {
						resolveStart = resolve;
						rejectStart = reject;
					});
				}
				if (path === '/desktop/v1/machines/kanali/bridge/stop') {
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machine: 'kanali',
							active: false,
							state: 'inactive',
							allow: [],
							recent_navs: []
						})
					});
				}
				return Promise.resolve({ status: 200, headers: {}, bodyText: '{}' });
			})
		});

		const host = createDesktopHost();
		registerWorkspaceHost(host);

		await desktopRefreshTunnels();
		const extBefore = host.getMachineOverviewExtension('kanali');
		expect(extBefore?.tunnels?.forwards[0]).toMatchObject({
			localPort: 5173,
			remotePort: 5173,
			process: 'vite',
			url: 'http://localhost:5173'
		});
		expect(extBefore?.bridge).toMatchObject({ active: false, state: 'inactive', allow: [] });

		// 1. Optimistic flip to 'starting' BEFORE HTTP finishes.
		const startPromise = desktopStartBridge('kanali', ['github.com']);
		const extStarting = host.getMachineOverviewExtension('kanali');
		expect(extStarting?.bridge).toMatchObject({
			active: false,
			state: 'starting',
			allow: ['github.com']
		});
		expect(startCall).toBe(1);

		resolveStart?.({
			status: 200,
			headers: {},
			bodyText: JSON.stringify({
				machine: 'kanali',
				active: true,
				state: 'active',
				allow: ['github.com'],
				recent_navs: []
			})
		});
		await startPromise;
		expect(host.getMachineOverviewExtension('kanali')?.bridge).toMatchObject({
			active: true,
			state: 'active',
			allow: ['github.com']
		});

		// 1b. Live allowlist update while active stays 'active' optimistically (no 'starting' flash).
		const updatePromise = desktopStartBridge('kanali', ['github.com', 'vercel.com'], {
			updateAllow: true
		});
		expect(host.getMachineOverviewExtension('kanali')?.bridge).toMatchObject({
			active: true,
			state: 'active',
			allow: ['github.com', 'vercel.com']
		});
		resolveStart?.({
			status: 200,
			headers: {},
			bodyText: JSON.stringify({
				machine: 'kanali',
				active: true,
				state: 'active',
				allow: ['github.com', 'vercel.com'],
				recent_navs: []
			})
		});
		await updatePromise;
		expect(host.getMachineOverviewExtension('kanali')?.bridge).toMatchObject({
			active: true,
			state: 'active',
			allow: ['github.com', 'vercel.com']
		});

		// 2. Optimistic stop to 'inactive'.
		const stopPromise = desktopStopBridge('kanali');
		expect(host.getMachineOverviewExtension('kanali')?.bridge).toMatchObject({
			active: false,
			state: 'inactive'
		});
		await stopPromise;

		// 3. Failure transitions to 'error' with surfaced error message.
		const failPromise = desktopStartBridge('kanali', []);
		expect(host.getMachineOverviewExtension('kanali')?.bridge?.state).toBe('starting');
		rejectStart?.(new Error('Chrome not found'));
		await expect(failPromise).rejects.toThrow('Chrome not found');
		expect(host.getMachineOverviewExtension('kanali')?.bridge).toMatchObject({
			active: false,
			state: 'error',
			error: 'Chrome not found'
		});
	});

	it('desktopFetchFsRawBlob sends If-None-Match and returns notModified on 304', async () => {
		const origFetch = globalThis.fetch;
		const seenHeaders: Array<HeadersInit | undefined> = [];
		globalThis.fetch = vi.fn(async (_input, init) => {
			seenHeaders.push(init?.headers);
			return new Response(null, {
				status: 304,
				headers: { ETag: '"raw-1-2-3"' }
			});
		}) as typeof fetch;

		try {
			installMockBridge({
				request: vi.fn(() => Promise.resolve({ status: 200, headers: {}, bodyText: '{}' }))
			});
			const res = await desktopFetchFsRawBlob('kanali', '/tmp/shot.png', {
				ifNoneMatch: '"raw-1-2-3"'
			});
			expect(res.notModified).toBe(true);
			expect(res.etag).toBe('"raw-1-2-3"');
			expect(seenHeaders[0]).toEqual({ 'If-None-Match': '"raw-1-2-3"' });
		} finally {
			globalThis.fetch = origFetch;
		}
	});

	it('WorkspaceStore hydrates unhydrated composer draft attachments and retries transient 5xx hydration failures', async () => {
		const origFetch = globalThis.fetch;
		const origEventSource = globalThis.EventSource;
		const origCreateObjectURL = URL.createObjectURL;
		const origRevokeObjectURL = URL.revokeObjectURL;

		class FakeEventSource {
			onopen: (() => void) | null = null;
			onmessage: ((ev: MessageEvent) => void) | null = null;
			onerror: (() => void) | null = null;
			constructor() {
				queueMicrotask(() => this.onopen?.());
			}
			addEventListener() {}
			close() {}
		}

		let blobFetchCount = 0;
		const canonicalUrl = '/api/v1/machines/kanali/attachments/att-draft-retry';
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
		URL.createObjectURL = vi.fn(() => `blob:repose-app://desktop/hydrated-${blobFetchCount}`);
		URL.revokeObjectURL = vi.fn();
		globalThis.fetch = vi.fn(async (input) => {
			const url = String(input);
			if (url.endsWith('/attachments/att-draft-retry')) {
				blobFetchCount += 1;
				if (blobFetchCount === 1) {
					return new Response(JSON.stringify({ error: 'transient gateway error' }), {
						status: 502,
						headers: { 'Content-Type': 'application/json' }
					});
				}
				return new Response(new Uint8Array([137, 80, 78, 71]), {
					status: 200,
					headers: { 'Content-Type': 'image/png' }
				});
			}
			return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
		}) as typeof fetch;

		try {
			installMockBridge({
				info: {
					version: '0.1.3',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				},
				request: vi.fn((path: string) => {
					if (path === '/desktop/v1/health') {
						return Promise.resolve({
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								ok: true,
								version: '0.1.3',
								mode: 'cloud',
								authenticated: true,
								auth_source: 'oidc',
								active_machines: 1,
								total_machines: 1,
								active_tunnels: 0,
								pending_asks: 0,
								active_bridges: 0
							})
						});
					}
					if (path === '/desktop/v1/fleet') {
						return Promise.resolve({
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: false }],
								needs_you_count: 0,
								active_count: 1
							})
						});
					}
					if (path.startsWith('/desktop/v1/asks')) {
						return Promise.resolve({ status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) });
					}
					if (path.includes('/threads')) {
						return Promise.resolve({ status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) });
					}
					return Promise.resolve({ status: 200, headers: {}, bodyText: '{}' });
				})
			});

			registerWorkspaceHost(createDesktopHost());
			const store = new WorkspaceStore();
			await store.init({ machine: 'kanali' });

			// Add an unhydrated ready image attachment (as restored from localStorage or recalled queue).
			store.addComposerAttachment({
				local_id: 'draft-att-1',
				id: 'att-draft-retry',
				name: 'shot.png',
				kind: 'image',
				is_image: true,
				mime: 'image/png',
				url: canonicalUrl,
				preview_url: canonicalUrl,
				upload_state: 'ready'
			});

			// First hydration attempt hits transient 502; must NOT be permanently failed!
			await vi.waitFor(() => {
				expect(blobFetchCount).toBe(1);
			});
			// Allow the first hydration promise settlement to complete before retrying.
			await new Promise((r) => setTimeout(r, 20));
			expect(
				workspaceApi.isHostedAttachmentPermanentlyFailed('kanali', {
					id: 'att-draft-retry',
					name: 'shot.png',
					url: canonicalUrl
				})
			).toBe(false);

			// Advance past transient 5s backoff and re-focus composer -> retries and hydrates cleanly!
			const origNow = Date.now;
			Date.now = () => origNow() + 6000;
			try {
				store.focusComposer();
				await vi.waitFor(() => {
					expect(store.composerAttachments[0]?.preview_url).toBe(
						'blob:repose-app://desktop/hydrated-2'
					);
				});
				expect(blobFetchCount).toBe(2);
			} finally {
				Date.now = origNow;
			}
			store.dispose();
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			globalThis.fetch = origFetch;
			globalThis.EventSource = origEventSource;
			URL.createObjectURL = origCreateObjectURL;
			URL.revokeObjectURL = origRevokeObjectURL;
		}
	});

	it('getThread & createThread return immediately while background hydration loads newest turns first with bounded concurrency', async () => {
		const origFetch = globalThis.fetch;
		const origCreateObjectURL = URL.createObjectURL;
		const origRevokeObjectURL = URL.revokeObjectURL;
		const origEventSource = globalThis.EventSource;
		let blobSeq = 0;

		class NoopEventSource {
			readyState = 1;
			addEventListener() {}
			close() {}
		}
		globalThis.EventSource = NoopEventSource as unknown as typeof EventSource;
		URL.createObjectURL = vi.fn(() => `blob:repose-app://desktop/order-${++blobSeq}`);
		URL.revokeObjectURL = vi.fn();

		try {
			localStorage.clear();
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();

			const turns = Array.from({ length: 6 }, (_, i) => ({
				id: `turn-${i}`,
				index: i,
				prompt: `turn ${i}`,
				created_at: '2026-12-18T00:00:00Z',
				steps: [],
				assistant_md: 'ok',
				streaming: false,
				edited_files: [],
				context_tokens: 0,
				output_tokens: 0,
				attachments: [
					{
						id: `att-t${i}`,
						name: `img-${i}.png`,
						kind: 'image' as const,
						is_image: true,
						mime: 'image/png',
						url: `/api/v1/machines/kanali/attachments/att-t${i}`
					}
				]
			}));
			const threadDetail: ThreadDetail = {
				id: 'thr-order',
				machine: 'kanali',
				title: 'Many images',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				worktree: '/home/dev/kanali',
				branch: 'main',
				access_mode: 'supervised',
				status: 'idle',
				bucket: 'ready',
				pinned: false,
				settled: false,
				diff_additions: 0,
				diff_deletions: 0,
				turn_count: turns.length,
				context_tokens: 0,
				output_tokens: 0,
				updated_at: '2026-12-18T00:00:00Z',
				turns,
				queue: [
					{
						id: 'q-1',
						text: 'queued',
						created_at: '2026-12-18T00:00:01Z',
						attachments: [
							{
								id: 'att-q0',
								name: 'queued.png',
								kind: 'image' as const,
								is_image: true,
								mime: 'image/png',
								url: '/api/v1/machines/kanali/attachments/att-q0'
							}
						]
					}
				],
				pending_approvals: []
			};

			const request = vi.fn(async (path: string, init?: { method?: string }) => {
				if (path === '/desktop/v1/health') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
					};
				}
				if (path === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: false }],
							needs_you_count: 0,
							active_count: 1
						})
					};
				}
				if (path.startsWith('/desktop/v1/asks')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
				}
				if (/\/threads\/thr-order(\?view=light\S*)?$/.test(path)) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ thread: threadDetail }) };
				}
				if (path.endsWith('/threads') && init?.method === 'POST') {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ thread: threadDetail }) };
				}
				if (path.includes('/threads')) {
					return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) };
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request
			});

			const fetchOrder: string[] = [];
			let activeConcurrent = 0;
			let maxConcurrent = 0;
			const resolvers: Array<() => void> = [];

			globalThis.fetch = vi.fn<typeof fetch>((input) => {
				const url = String(input);
				const m = url.match(/\/attachments\/([^/?#]+)$/);
				const id = m?.[1] ?? url;
				fetchOrder.push(id);
				activeConcurrent += 1;
				maxConcurrent = Math.max(maxConcurrent, activeConcurrent);
				return new Promise<Response>((resolve) => {
					resolvers.push(() => {
						activeConcurrent -= 1;
						resolve(
							new Response(new Uint8Array([137, 80, 78, 71]), {
								status: 200,
								headers: { 'Content-Type': 'image/png' }
							})
						);
					});
				});
			});

			// 1. Direct API getThread & createThread return immediately without triggering or waiting on blob fetches.
			const got = await workspaceApi.getThread('kanali', 'thr-order');
			expect(got.thread.id).toBe('thr-order');
			expect(fetchOrder).toEqual([]);

			const created = await workspaceApi.createThread('kanali', {
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				prompt: 'new'
			});
			expect(created.thread.id).toBe('thr-order');
			expect(fetchOrder).toEqual([]);

			// 2. uploadAttachment with unsupported raster format (.avif) never blocks on hydrateHostedAttachment.
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				if (url.endsWith('/attachments')) {
					return new Response(
						JSON.stringify({
							attachment: {
								id: 'att-avif',
								name: 'photo.avif',
								kind: 'image',
								is_image: true,
								mime: 'image/avif',
								url: '/api/v1/machines/kanali/attachments/att-avif'
							}
						}),
						{ status: 200, headers: { 'Content-Type': 'application/json' } }
					);
				}
				throw new Error(`unexpected hydrate fetch for avif: ${url}`);
			});
			const avifFile = new File([new Uint8Array([1, 2, 3])], 'photo.avif', { type: 'image/avif' });
			const uploadedAvif = await workspaceApi.uploadAttachment('kanali', avifFile);
			expect(uploadedAvif.attachment.id).toBe('att-avif');

			// Restore gated attachment fetch for store background hydration test.
			globalThis.fetch = vi.fn<typeof fetch>((input) => {
				const url = String(input);
				const m = url.match(/\/attachments\/([^/?#]+)$/);
				const id = m?.[1] ?? url;
				fetchOrder.push(id);
				activeConcurrent += 1;
				maxConcurrent = Math.max(maxConcurrent, activeConcurrent);
				return new Promise<Response>((resolve) => {
					resolvers.push(() => {
						activeConcurrent -= 1;
						resolve(
							new Response(new Uint8Array([137, 80, 78, 71]), {
								status: 200,
								headers: { 'Content-Type': 'image/png' }
							})
						);
					});
				});
			});

			const store = new WorkspaceStore();
			await store.init({ machine: 'kanali' });
			// selectThread resolves immediately even while all blob downloads are still hanging!
			await store.selectThread('kanali', 'thr-order');
			expect(store.activeThread?.id).toBe('thr-order');

			// Bounded concurrency pool of 4 starts newest-first: queue first, then turns 5, 4, 3!
			await vi.waitFor(() => {
				expect(fetchOrder.length).toBeGreaterThanOrEqual(4);
			});
			expect(fetchOrder).toEqual(['att-q0', 'att-t5', 'att-t4', 'att-t3']);
			expect(maxConcurrent).toBe(4);

			// Release all downloads in waves and verify remaining older turns hydrate in descending order.
			while (fetchOrder.length < 7 || resolvers.length > 0) {
				const batch = resolvers.splice(0, resolvers.length);
				for (const done of batch) done();
				await new Promise((r) => setTimeout(r, 5));
			}

			expect(maxConcurrent).toBe(4);
			expect(fetchOrder).toEqual([
				'att-q0',
				'att-t5',
				'att-t4',
				'att-t3',
				'att-t2',
				'att-t1',
				'att-t0'
			]);
			await vi.waitFor(() => {
				expect(store.activeThread?.turns[5].attachments?.[0].preview_url).toMatch(/^blob:/);
				expect(store.activeThread?.turns[0].attachments?.[0].preview_url).toMatch(/^blob:/);
			});
			store.dispose();
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			workspaceThreadCache.clear();
			globalThis.fetch = origFetch;
			globalThis.EventSource = origEventSource;
			URL.createObjectURL = origCreateObjectURL;
			URL.revokeObjectURL = origRevokeObjectURL;
		}
	});

	it('desktopFetchJson FormData upload and desktopFetchAttachmentBlob respect timeoutMs and AbortSignal, and mutating workspace requests get bounded timeouts', async () => {
		const origFetch = globalThis.fetch;
		try {
			const seenInits: Array<{ path: string; timeoutMs?: number }> = [];
			installMockBridge({
				request: vi.fn(async (path: string, init?: { timeoutMs?: number }) => {
					seenInits.push({ path, timeoutMs: init?.timeoutMs });
					return { status: 200, headers: {}, bodyText: JSON.stringify({ ok: true }) };
				})
			});

			// Mutating POST through desktopWorkspaceRequest gets a default bounded timeout (45s).
			await desktopWorkspaceRequest('kanali', '/machines/kanali/threads/thr-1/messages', {
				method: 'POST',
				body: JSON.stringify({ text: 'hi' })
			});
			expect(seenInits[0]?.timeoutMs).toBe(45_000);

			// FormData upload honors timeoutMs via AbortSignal.
			let lastUploadSignal: AbortSignal | undefined;
			globalThis.fetch = vi.fn<typeof fetch>((_input, init) => {
				lastUploadSignal = init?.signal ?? undefined;
				return new Promise<Response>((_resolve, reject) => {
					init?.signal?.addEventListener('abort', () => {
						reject(new DOMException('The operation was aborted.', 'AbortError'));
					});
				});
			});

			const form1 = new FormData();
			form1.append('file', new Blob(['abc']), 'a.txt');
			await expect(
				desktopFetchJson('/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/attachments', {
					method: 'POST',
					body: form1,
					timeoutMs: 30
				})
			).rejects.toMatchObject({ name: 'DesktopRequestError', status: 504, code: 'timeout' });
			expect(lastUploadSignal?.aborted).toBe(true);

			// FormData upload honors caller AbortSignal immediately.
			const callerAc = new AbortController();
			const form2 = new FormData();
			form2.append('file', new Blob(['abc']), 'b.txt');
			const uploadPromise = desktopFetchJson(
				'/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/attachments',
				{
					method: 'POST',
					body: form2,
					signal: callerAc.signal,
					timeoutMs: 5000
				}
			);
			callerAc.abort();
			await expect(uploadPromise).rejects.toMatchObject({ name: 'AbortError' });

			// desktopFetchAttachmentBlob enforces timeoutMs and aborts fetch signal.
			let lastBlobSignal: AbortSignal | undefined;
			globalThis.fetch = vi.fn<typeof fetch>((_input, init) => {
				lastBlobSignal = init?.signal ?? undefined;
				return new Promise<Response>((_resolve, reject) => {
					init?.signal?.addEventListener('abort', () => {
						reject(new DOMException('The operation was aborted.', 'AbortError'));
					});
				});
			});
			await expect(
				desktopFetchAttachmentBlob('kanali', '/api/v1/machines/kanali/attachments/slow-1', {
					timeoutMs: 30
				})
			).rejects.toMatchObject({ name: 'DesktopRequestError', status: 504, code: 'timeout' });
			expect(lastBlobSignal?.aborted).toBe(true);

			// hydrateHostedAttachment also enforces its own timeout and clears inflight state cleanly.
			const hungRes = await workspaceApi.hydrateHostedAttachment(
				'kanali',
				{
					id: 'att-hung',
					name: 'hung.png',
					kind: 'image',
					is_image: true,
					mime: 'image/png',
					url: '/api/v1/machines/kanali/attachments/att-hung'
				},
				{ timeoutMs: 30 }
			);
			expect(hungRes.preview_url).toBe('/api/v1/machines/kanali/attachments/att-hung');
		} finally {
			workspaceApi.clearHostedImagePreviewCacheForTest();
			globalThis.fetch = origFetch;
		}
	});

	it('createThread migrates opt-thr-N drafts, scopes sendingMessage per target, keeps runLifecycle wake non-blocking, and preserves fsBlobCache', async () => {
		const origEventSource = globalThis.EventSource;
		const origCreateObjectURL = URL.createObjectURL;
		const origRevokeObjectURL = URL.revokeObjectURL;
		const fakeSse: { emit?: (type: string, data: unknown) => void } = {};

		class ControllableEventSource {
			static readonly CONNECTING = 0;
			static readonly OPEN = 1;
			static readonly CLOSED = 2;
			readyState = 1;
			#listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
			constructor() {
				fakeSse.emit = (type: string, data: unknown) => {
					const ev = { data: JSON.stringify(data) } as MessageEvent;
					for (const fn of this.#listeners.get(type) ?? []) fn(ev);
				};
			}
			addEventListener(type: string, fn: (ev: MessageEvent) => void) {
				const arr = this.#listeners.get(type) ?? [];
				arr.push(fn);
				this.#listeners.set(type, arr);
			}
			close() {
				this.readyState = 2;
			}
		}

		globalThis.EventSource = ControllableEventSource as unknown as typeof EventSource;
		URL.createObjectURL = vi.fn(() => 'blob:http://localhost/fs-cached-1');
		URL.revokeObjectURL = vi.fn();

		try {
			fsBlobCache.clear();
			let resolveCreateThread!: (res: DesktopRequestResult) => void;
			let listThreadsCalls = 0;
			let gitStateCalls = 0;

			const request = vi.fn((path: string, init?: { method?: string }) => {
				if (path === '/desktop/v1/health') {
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
					});
				}
				if (path === '/desktop/v1/fleet') {
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [
								{ slug: 'mach-a', name: 'mach-a', state: 'running', is_local: false },
								{ slug: 'mach-b', name: 'mach-b', state: 'running', resting: 'paused', is_local: false }
							],
							needs_you_count: 0,
							active_count: 1
						})
					});
				}
				if (path.startsWith('/desktop/v1/asks')) {
					return Promise.resolve({ status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) });
				}
				if (path === '/desktop/v1/machines/mach-b/wake' && init?.method === 'POST') {
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machine: { slug: 'mach-b', name: 'mach-b', state: 'running', is_local: false }
						})
					});
				}
				if (path.includes('/machines/mach-a/threads') && init?.method === 'POST') {
					return new Promise<DesktopRequestResult>((resolve) => {
						resolveCreateThread = resolve;
					});
				}
				if (path.includes('/machines/mach-b/workspace/api/v1/threads')) {
					listThreadsCalls += 1;
					// Deliberately hang listThreads on wake to prove runLifecycle does NOT block on it!
					return new Promise<DesktopRequestResult>(() => {});
				}
				if (path.includes('/git')) {
					gitStateCalls += 1;
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							active_worktree: '/home/dev/repo',
							branch: 'main',
							worktrees: [],
							files: [{ path: 'README.md', status: 'M', additions: 1, deletions: 0, staged: false }]
						})
					});
				}
				if (path.includes('/threads')) {
					return Promise.resolve({ status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) });
				}
				return Promise.resolve({ status: 200, headers: {}, bodyText: '{}' });
			});

			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request
			});

			const store = new WorkspaceStore();
			await store.init({ machine: 'mach-a' });

			// 1. closeFileViewer does NOT wipe fsBlobCache shared with chat markdown images.
			const cachedImg = fsBlobCache.set('mach-a:raw:/tmp/chart.png', new Blob(['png']), '"etag-1"');
			expect(cachedImg.stale).toBe(false);
			store.closeFileViewer();
			expect(fsBlobCache.get('mach-a:raw:/tmp/chart.png')?.url).toBe(cachedImg.url);

			// 2. Routine git.updated tick with unchanged gitState does NOT mark fsBlobCache stale.
			await store.refreshGit();
			const callsBeforeTick = gitStateCalls;
			fakeSse.emit?.('git.updated', { type: 'git.updated', machine: 'mach-a' });
			await new Promise((r) => setTimeout(r, 320));
			expect(gitStateCalls).toBeGreaterThan(callsBeforeTick);
			expect(fsBlobCache.get('mach-a:raw:/tmp/chart.png')?.stale).toBe(false);

			// 3. createThread migrates drafts & attachments typed during opt-thr-N onto resolved thread.id,
			//    and sendingMessage is scoped to opt-thr-N (not blocking mach-b).
			const createPromise = store.createThread({ machine: 'mach-a', prompt: 'first prompt' });
			await vi.waitFor(() => {
				expect(store.activeThreadId).toMatch(/^opt-thr-/);
			});
			expect(store.sendingMessage).toBe(true);

			// Type a follow-up draft while opt-thr-N is in flight.
			store.composerDraft = 'follow up while creating';
			store.addComposerAttachment({
				local_id: 'att-mid-flight',
				id: 'att-99',
				name: 'spec.txt',
				kind: 'file',
				is_image: false,
				upload_state: 'ready'
			});

			// Switching to mach-b while mach-a is creating must NOT show sendingMessage = true.
			store.startDraftThread('mach-b');
			expect(store.sendingMessage).toBe(false);

			// Waking mach-b resolves immediately without blocking on hanging listThreads!
			await store.runLifecycle('mach-b', 'wake');
			await vi.waitFor(() => {
				expect(listThreadsCalls).toBeGreaterThanOrEqual(1);
			});
			expect(store.machines.find((m) => m.slug === 'mach-b')?.resting).toBeUndefined();

			// Switch back to mach-a's optimistic thread before resolving createThread.
			const optId = store.threads.find((t) => t.id.startsWith('opt-thr-'))!.id;
			await store.selectMachine('mach-a');
			// Resolve createThread -> migrates draft & attachments from opt-thr-N to thr-real-1!
			resolveCreateThread({
				status: 200,
				headers: {},
				bodyText: JSON.stringify({
					thread: {
						id: 'thr-real-1',
						machine: 'mach-a',
						title: 'first prompt',
						agent: 'claude',
						model: 'claude-sonnet-4-6',
						worktree: '/home/dev/repo',
						branch: 'main',
						access_mode: 'full',
						status: 'working',
						bucket: 'active',
						pinned: false,
						settled: false,
						diff_additions: 0,
						diff_deletions: 0,
						turn_count: 1,
						context_tokens: 0,
						output_tokens: 0,
						updated_at: '2026-12-18T00:00:00Z',
						turns: [
							{
								id: 'turn-real-1',
								index: 0,
								prompt: 'first prompt',
								created_at: '2026-12-18T00:00:00Z',
								steps: [],
								assistant_md: '',
								streaming: true,
								edited_files: [],
								context_tokens: 0,
								output_tokens: 0
							}
						],
						queue: [],
						pending_approvals: []
					}
				})
			});
			await createPromise;

			// Select the resolved thread and verify migrated draft & attachments are intact!
			expect(optId).toMatch(/^opt-thr-/);
			await store.selectThread('mach-a', 'thr-real-1');
			expect(store.composerDraft).toBe('follow up while creating');
			expect(store.composerAttachments.map((a) => a.local_id)).toContain('att-mid-flight');
			expect(store.sendingMessage).toBe(false);

			store.dispose();
		} finally {
			fsBlobCache.clear();
			workspaceThreadCache.clear();
			globalThis.EventSource = origEventSource;
			URL.createObjectURL = origCreateObjectURL;
			URL.revokeObjectURL = origRevokeObjectURL;
		}
	});

	it('ComposerBar Enter submits on narrow non-touch desktop viewports (<768px), scopes wakeError per machine, re-alerts on error attachment, and aborts removed uploads', async () => {
		const origMatchMedia = window.matchMedia;
		const origResizeObserver = globalThis.ResizeObserver;
		const origFetch = globalThis.fetch;
		const origEventSource = globalThis.EventSource;

		class NoopEventSource {
			readyState = 1;
			addEventListener() {}
			close() {}
		}
		globalThis.EventSource = NoopEventSource as unknown as typeof EventSource;
		globalThis.ResizeObserver = class {
			observe() {}
			unobserve() {}
			disconnect() {}
		};

		let coarsePointer = false;
		const setMatchMedia = (isNarrow: boolean, isCoarse: boolean) => {
			coarsePointer = isCoarse;
			Object.defineProperty(window, 'matchMedia', {
				writable: true,
				configurable: true,
				value: vi.fn((query: string) => ({
					matches: query.includes('pointer: coarse')
						? coarsePointer
						: query.includes('max-width: 767.98px')
							? isNarrow
							: false,
					media: query,
					onchange: null,
					addListener: vi.fn(),
					removeListener: vi.fn(),
					addEventListener: vi.fn(),
					removeEventListener: vi.fn(),
					dispatchEvent: vi.fn()
				}))
			});
		};

		const hostEl = document.createElement('div');
		document.body.appendChild(hostEl);
		let mounted: ReturnType<typeof mount> | null = null;

		try {
			// Narrow desktop window (width < 768px) with fine pointer (NOT touch!).
			setMatchMedia(true, false);

			const createdPrompts: Array<{ machine: string; prompt: string }> = [];
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'darwin',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: true,
					popout: null
				},
				request: vi.fn(
				async (
					path: string,
					init?: { method?: string; body?: string }
				): Promise<{ status: number; headers: Record<string, string>; bodyText: string }> => {
					if (path === '/desktop/v1/health') {
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
						};
					}
					if (path === '/desktop/v1/fleet') {
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								machines: [
									{ slug: 'mach-a', name: 'mach-a', state: 'running', resting: 'frozen', is_local: false },
									{ slug: 'mach-b', name: 'mach-b', state: 'running', is_local: false }
								],
								needs_you_count: 0,
								active_count: 1
							})
						};
					}
					if (path.startsWith('/desktop/v1/asks')) {
						return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
					}
					if (
						(path === '/desktop/v1/machines/mach-a/wake' ||
							path === '/desktop/v1/machines/mach-b/wake') &&
						init?.method === 'POST'
					) {
						return {
							status: 409,
							headers: {},
							bodyText: JSON.stringify({
								error: { code: 'plan_limit', message: 'Not enough plan memory' }
							})
						};
					}
					if (path.includes('/machines/mach-b/threads') && init?.method === 'POST') {
						const parsed = JSON.parse(init.body ?? '{}') as { prompt?: string };
						createdPrompts.push({ machine: 'mach-b', prompt: parsed.prompt ?? '' });
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								thread: {
									id: 'thr-b-1',
									machine: 'mach-b',
									title: parsed.prompt ?? 'New',
									agent: 'claude',
									model: 'claude-sonnet-4-6',
									worktree: '',
									branch: '',
									access_mode: 'full',
									status: 'working',
									bucket: 'active',
									pinned: false,
									settled: false,
									diff_additions: 0,
									diff_deletions: 0,
									turn_count: 1,
									context_tokens: 0,
									output_tokens: 0,
									updated_at: '2026-12-18T00:00:00Z',
									turns: [],
									queue: [],
									pending_approvals: []
								}
							})
						};
					}
					if (path.includes('/threads')) {
						return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) };
					}
					return { status: 200, headers: {}, bodyText: '{}' };
				})
			});

			await workspaceStore.init({ machine: 'mach-b' });

			// Simulate wakeError on mach-a while user is active on mach-b: mach-b must NOT be blocked!
			const wakeErrSpy = vi.spyOn(workspaceStore, 'wakeError', 'get').mockReturnValue({
				slug: 'mach-a',
				tier: 'frozen',
				message: 'Not enough plan memory',
				isMemoryFull: true
			});

			mounted = mount(ComposerBar, { target: hostEl, props: {} });
			flushSync();

			const textarea = hostEl.querySelector<HTMLTextAreaElement>('textarea');
			expect(textarea).toBeTruthy();

			// 1. Enter on narrow (<768px) non-touch desktop submits on mach-b even while mach-a has wakeError!
			workspaceStore.composerDraft = 'hello narrow desktop';
			flushSync();
			const sendBtn = hostEl.querySelector<HTMLButtonElement>('.send-btn');
			expect(sendBtn?.disabled).toBe(false);
			const enterEv = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
			textarea!.dispatchEvent(enterEv);
			await vi.waitFor(() => {
				expect(createdPrompts).toEqual([{ machine: 'mach-b', prompt: 'hello narrow desktop' }]);
			});

			// When wakeError IS for mach-b (real reactive store state), send button IS disabled.
			unmount(mounted);
			mounted = null;
			wakeErrSpy.mockRestore();
			mounted = mount(ComposerBar, { target: hostEl, props: {} });
			flushSync();
			await expect(workspaceStore.runLifecycle('mach-b', 'wake')).rejects.toThrow();
			expect(workspaceStore.wakeError?.slug).toBe('mach-b');
			workspaceStore.composerDraft = 'blocked on mach-b';
			flushSync();
			expect(hostEl.querySelector<HTMLButtonElement>('.send-btn')?.disabled).toBe(true);
			workspaceStore.startDraftThread('mach-b');
			workspaceStore.composerDraft = '';
			flushSync();
			const textarea2 = hostEl.querySelector<HTMLTextAreaElement>('textarea')!;

			// 2. Error attachment blocks submit and re-shows alert on Enter instead of failing silently.
			workspaceStore.composerDraft = 'send with broken chip';
			workspaceStore.addComposerAttachment({
				local_id: 'err-att-1',
				name: 'broken.png',
				kind: 'image',
				is_image: true,
				upload_state: 'error',
				error_message: 'Upload failed'
			});
			flushSync();
			textarea2.dispatchEvent(
				new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
			);
			flushSync();
			expect(hostEl.textContent).toContain('Remove the failed attachment to send.');
			workspaceStore.removeComposerAttachment('err-att-1');
			workspaceStore.composerDraft = '';
			flushSync();

			// 3. Removing an uploading attachment aborts its in-flight FormData upload!
			let uploadAborted = false;
			globalThis.fetch = vi.fn<typeof fetch>((_input, init) => {
				return new Promise<Response>((_resolve, reject) => {
					init?.signal?.addEventListener('abort', () => {
						uploadAborted = true;
						reject(new DOMException('The operation was aborted.', 'AbortError'));
					});
				});
			});
			const fileInput = hostEl.querySelector<HTMLInputElement>('input[type="file"]');
			expect(fileInput).toBeTruthy();
			const f = new File(['hello'], 'notes.txt', { type: 'text/plain' });
			Object.defineProperty(fileInput!, 'files', { value: [f], configurable: true });
			fileInput!.dispatchEvent(new Event('change', { bubbles: true }));
			flushSync();

			await vi.waitFor(() => {
				expect(workspaceStore.composerAttachments).toHaveLength(1);
				expect(workspaceStore.composerAttachments[0].upload_state).toBe('uploading');
			});
			const removeBtn = hostEl.querySelector<HTMLButtonElement>('.att-remove');
			expect(removeBtn).toBeTruthy();
			removeBtn!.click();
			flushSync();
			expect(uploadAborted).toBe(true);
			expect(workspaceStore.composerAttachments).toHaveLength(0);

			// 4. Touch device (pointer: coarse) does NOT submit on plain Enter.
			unmount(mounted);
			mounted = null;
			setMatchMedia(true, true);
			mounted = mount(ComposerBar, { target: hostEl, props: {} });
			flushSync();
			workspaceStore.composerDraft = 'touch multiline';
			flushSync();
			const touchTextarea = hostEl.querySelector<HTMLTextAreaElement>('textarea')!;
			const touchEnter = new KeyboardEvent('keydown', {
				key: 'Enter',
				bubbles: true,
				cancelable: true
			});
			touchTextarea.dispatchEvent(touchEnter);
			expect(touchEnter.defaultPrevented).toBe(false);
		} finally {
			if (mounted) unmount(mounted);
			hostEl.remove();
			workspaceStore.composerDraft = '';
			for (const a of [...workspaceStore.composerAttachments]) {
				workspaceStore.removeComposerAttachment(a.local_id);
			}
			workspaceStore.dispose();
			Object.defineProperty(window, 'matchMedia', {
				writable: true,
				configurable: true,
				value: origMatchMedia
			});
			globalThis.ResizeObserver = origResizeObserver;
			globalThis.fetch = origFetch;
			globalThis.EventSource = origEventSource;
		}
	});

	it('preserves threads created right after wake when background listThreads resolves with an older snapshot', async () => {
		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = undefined as unknown as typeof EventSource;

		let resolveBackgroundList: ((res: DesktopRequestResult) => void) | null = null;
		let woke = false;

		const oldThread: ThreadSummary = {
			id: 'thr-old',
			machine: 'mach-wake',
			title: 'Older thread',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '',
			branch: '',
			access_mode: 'full',
			status: 'idle',
			bucket: 'ready',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 0,
			output_tokens: 0,
			updated_at: '2026-12-17T00:00:00Z'
		};

		const store = new WorkspaceStore();
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				},
				request: vi.fn(
				async (
					path: string,
					init?: { method?: string; body?: string }
				): Promise<{ status: number; headers: Record<string, string>; bodyText: string }> => {
					if (path === '/desktop/v1/health') {
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
						};
					}
					if (path === '/desktop/v1/fleet') {
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								machines: [
									{
										slug: 'mach-wake',
										name: 'mach-wake',
										state: 'running',
										resting: 'frozen',
										is_local: false
									}
								],
								needs_you_count: 0,
								active_count: 0
							})
						};
					}
					if (path.startsWith('/desktop/v1/asks')) {
						return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
					}
					if (path === '/desktop/v1/machines/mach-wake/wake' && init?.method === 'POST') {
						woke = true;
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								machine: {
									slug: 'mach-wake',
									name: 'mach-wake',
									state: 'running',
									resting: '',
									is_local: false
								}
							})
						};
					}
					if (path.includes('/machines/mach-wake/threads') && init?.method === 'POST') {
						const nowIso = new Date(Date.now() + 5_000).toISOString();
						return {
							status: 200,
							headers: {},
							bodyText: JSON.stringify({
								thread: {
									id: 'thr-new',
									machine: 'mach-wake',
									title: 'Fresh after wake',
									agent: 'claude',
									model: 'claude-sonnet-4-6',
									worktree: '',
									branch: '',
									access_mode: 'full',
									status: 'working',
									bucket: 'active',
									pinned: false,
									settled: false,
									diff_additions: 0,
									diff_deletions: 0,
									turn_count: 1,
									context_tokens: 0,
									output_tokens: 0,
									created_at: nowIso,
									updated_at: nowIso,
									turns: [],
									queue: [],
									pending_approvals: []
								}
							})
						};
					}
					if (path.includes('/threads')) {
						if (!woke) {
							return {
								status: 200,
								headers: {},
								bodyText: JSON.stringify({ threads: [oldThread] })
							};
						}
						// Hold the post-wake background listThreads open until after createThread completes.
						return new Promise<DesktopRequestResult>((resolve) => {
							resolveBackgroundList = resolve;
						});
					}
					return { status: 200, headers: {}, bodyText: '{}' };
				})
			});

			await store.init({ machine: 'mach-wake' });
			await store.runLifecycle('mach-wake', 'wake');

			await vi.waitFor(() => {
				expect(resolveBackgroundList).not.toBeNull();
			});

			// User sends a prompt right after wake, creating thr-new before background listThreads resolves.
			store.composerDraft = 'Fresh after wake';
			await store.createThread({ machine: 'mach-wake', prompt: 'Fresh after wake' });
			expect(store.activeThreadId).toBe('thr-new');
			expect(store.threads.map((t) => t.id)).toContain('thr-new');

			// Now the stale background listThreads resolves with only thr-old.
			resolveBackgroundList!({
				status: 200,
				headers: {},
				bodyText: JSON.stringify({ threads: [oldThread] })
			});

			// Wait until background listThreads has merged thr-old, and verify thr-new was NOT clobbered!
			await vi.waitFor(() => {
				expect(store.threads.map((t) => t.id)).toEqual(
					expect.arrayContaining(['thr-new', 'thr-old'])
				);
			});
			expect(store.activeThreadId).toBe('thr-new');
			expect(workspaceThreadCache.getMachineSummaries('mach-wake').map((t) => t.id)).toEqual(
				expect.arrayContaining(['thr-new', 'thr-old'])
			);
		} finally {
			store.dispose();
			globalThis.EventSource = origEventSource;
		}
	});

	it('keeps sendingMessage true across createThread + runThreadShell from Start Canvas and sends 65s timeout for aside', async () => {
		const origEventSource = globalThis.EventSource;
		globalThis.EventSource = undefined as unknown as typeof EventSource;

		let resolveShell: ((res: DesktopRequestResult) => void) | null = null;
		const seenTimeouts = new Map<string, number | undefined>();

		const store = new WorkspaceStore();
		try {
			installMockBridge({
				info: {
					version: '0.1.0',
					platform: 'linux',
					mode: 'cloud',
					daemonAddr: '127.0.0.1:49152',
					isMac: false,
					popout: null
				},
				request: vi.fn(
					async (path: string, init?: { method?: string; body?: string; timeoutMs?: number }) => {
						seenTimeouts.set(`${init?.method ?? 'GET'} ${path}`, init?.timeoutMs);
						if (path === '/desktop/v1/health') {
							return {
								status: 200,
								headers: {},
								bodyText: JSON.stringify({ ok: true, mode: 'cloud', authenticated: true })
							};
						}
						if (path === '/desktop/v1/fleet') {
							return {
								status: 200,
								headers: {},
								bodyText: JSON.stringify({
									machines: [{ slug: 'mach-sh', name: 'mach-sh', state: 'running', is_local: false }],
									needs_you_count: 0,
									active_count: 1
								})
							};
						}
						if (path.startsWith('/desktop/v1/asks')) {
							return { status: 200, headers: {}, bodyText: JSON.stringify({ asks: [] }) };
						}
						if (path.endsWith('/threads') && init?.method === 'POST') {
							return {
								status: 200,
								headers: {},
								bodyText: JSON.stringify({
									thread: {
										id: 'thr-sh-1',
										machine: 'mach-sh',
										title: '! ls',
										agent: 'claude',
										model: 'claude-sonnet-4-6',
										worktree: '',
										branch: '',
										access_mode: 'full',
										status: 'idle',
										bucket: 'ready',
										pinned: false,
										settled: false,
										diff_additions: 0,
										diff_deletions: 0,
										turn_count: 0,
										context_tokens: 0,
										output_tokens: 0,
										updated_at: '2026-12-18T00:00:00Z',
										turns: [],
										queue: [],
										pending_approvals: []
									}
								})
							};
						}
						if (path.includes('/threads/thr-sh-1/shell') && init?.method === 'POST') {
							return new Promise<DesktopRequestResult>((resolve) => {
								resolveShell = resolve;
							});
						}
						if (path.endsWith('/aside') && init?.method === 'POST') {
							return {
								status: 200,
								headers: {},
								bodyText: JSON.stringify({ answer: 'ok', agent: 'claude', model: 'haiku' })
							};
						}
						if (path.includes('/threads')) {
							return { status: 200, headers: {}, bodyText: JSON.stringify({ threads: [] }) };
						}
						return { status: 200, headers: {}, bodyText: '{}' };
					}
				)
			});

			await store.init({ machine: 'mach-sh' });
			store.startDraftThread('mach-sh');
			const shellPromise = store.runShellCommand('ls -la');

			await vi.waitFor(() => {
				expect(resolveShell).not.toBeNull();
			});
			// Active thread switched to thr-sh-1, and sendingMessage MUST stay true while shell runs!
			expect(store.activeThreadId).toBe('thr-sh-1');
			expect(store.sendingMessage).toBe(true);

			resolveShell!({
				status: 200,
				headers: {},
				bodyText: JSON.stringify({
					thread: {
						id: 'thr-sh-1',
						machine: 'mach-sh',
						title: '! ls -la',
						agent: 'claude',
						model: 'claude-sonnet-4-6',
						worktree: '',
						branch: '',
						access_mode: 'full',
						status: 'idle',
						bucket: 'ready',
						pinned: false,
						settled: false,
						diff_additions: 0,
						diff_deletions: 0,
						turn_count: 1,
						context_tokens: 0,
						output_tokens: 0,
						updated_at: '2026-12-18T00:00:01Z',
						turns: [],
						queue: [],
						pending_approvals: []
					}
				})
			});
			await shellPromise;
			expect(store.sendingMessage).toBe(false);

			// Aside calls pass explicit 65s timeout through api.ts and desktopBridge.ts.
			await workspaceApi.askThreadAside('mach-sh', 'thr-sh-1', { question: 'why?' });
			await workspaceApi.askMachineAside('mach-sh', { question: 'status?' });
			expect(
				seenTimeouts.get('POST /desktop/v1/machines/mach-sh/workspace/api/v1/machines/mach-sh/threads/thr-sh-1/aside')
			).toBe(65_000);
			expect(
				seenTimeouts.get('POST /desktop/v1/machines/mach-sh/workspace/api/v1/machines/mach-sh/aside')
			).toBe(65_000);
		} finally {
			store.dispose();
			globalThis.EventSource = origEventSource;
		}
	});
});

describe('desktop updates extension', () => {
	const baseStatus = {
		phase: 'up-to-date' as const,
		channel: 'stable' as const,
		currentVersion: '0.9.2',
		installMode: 'portable',
		selfUpdatable: true
	};

	function installUpdateBridge(overrides: Partial<ReposeDesktopBridge> = {}) {
		let push: ((status: typeof baseStatus & Record<string, unknown>) => void) | undefined;
		let menu: ((action: DesktopMenuAction) => void) | undefined;
		const bridge = installMockBridge({
			getUpdateStatus: vi.fn(async () => ({ ...baseStatus })),
			checkForUpdates: vi.fn(async () => ({ ...baseStatus, checkedAt: 5 })),
			applyUpdate: vi.fn(async () => ({ ok: true })),
			setUpdateChannel: vi.fn(async (channel) => ({ ...baseStatus, phase: 'idle' as const, channel })),
			switchUpdateVersion: vi.fn(async () => ({ ok: true })),
			copyDiagnostics: vi.fn(async () => ({ ok: true })),
			onUpdateStatus: vi.fn((cb) => {
				push = cb;
				return () => {
					push = undefined;
				};
			}),
			onMenuAction: vi.fn((cb) => {
				menu = cb;
				return () => {};
			}),
			...overrides
		});
		return {
			bridge,
			push: (status: Record<string, unknown>) => push?.({ ...baseStatus, ...status }),
			menu: (action: DesktopMenuAction) => menu?.(action)
		};
	}

	const paletteCtx = {
		activeMachineSlug: '',
		openMachineTab: () => {},
		openPortPreview: () => {}
	};

	it('is absent on a shell without update status and in a popped-out browser window', () => {
		installMockBridge();
		expect(workspaceHost.getDesktopUpdates?.()).toBeNull();
		expect(workspaceHost.getPaletteActions(paletteCtx)).toEqual([]);

		resetDesktopStateForTest();
		const { bridge } = installUpdateBridge();
		(bridge.info as { popout: unknown }).popout = { kind: 'browser', machine: 'acme' };
		expect(workspaceHost.getDesktopUpdates?.()).toBeNull();
	});

	it('reads the status once, then follows pushes and tells host subscribers', async () => {
		const { bridge, push } = installUpdateBridge();
		const seen = vi.fn();
		const unsubscribe = workspaceHost.subscribe!(seen);

		const updates = workspaceHost.getDesktopUpdates!()!;
		expect(updates.status).toBeNull();
		await Promise.resolve();
		await Promise.resolve();
		expect(updates.status?.currentVersion).toBe('0.9.2');
		expect(seen).toHaveBeenCalled();

		seen.mockClear();
		push({ phase: 'downloading', latestVersion: '0.9.3', progressPct: 40 });
		expect(updates.status).toMatchObject({ phase: 'downloading', progressPct: 40 });
		expect(seen).toHaveBeenCalledTimes(1);

		// Asking again neither re-reads nor re-subscribes.
		workspaceHost.getDesktopUpdates!();
		expect(bridge.getUpdateStatus).toHaveBeenCalledTimes(1);
		expect(bridge.onUpdateStatus).toHaveBeenCalledTimes(1);
		unsubscribe();
	});

	it('keeps a push that arrived before the first read resolved', async () => {
		let resolveRead: (value: typeof baseStatus) => void = () => {};
		const { push } = installUpdateBridge({
			getUpdateStatus: vi.fn(
				() => new Promise<typeof baseStatus>((resolve) => (resolveRead = resolve))
			) as ReposeDesktopBridge['getUpdateStatus']
		});
		const updates = workspaceHost.getDesktopUpdates!()!;
		push({ phase: 'ready', latestVersion: '0.9.3' });
		resolveRead({ ...baseStatus });
		await Promise.resolve();
		await Promise.resolve();
		expect(updates.status?.phase).toBe('ready');
	});

	it('routes each action to the shell and checks after a channel change', async () => {
		const { bridge } = installUpdateBridge();
		const updates = workspaceHost.getDesktopUpdates!()!;

		await updates.check();
		expect(updates.status?.checkedAt).toBe(5);

		await updates.setChannel('nightly');
		expect(bridge.setUpdateChannel).toHaveBeenCalledWith('nightly');
		expect(bridge.checkForUpdates).toHaveBeenCalledTimes(2);

		await updates.apply();
		expect(bridge.applyUpdate).toHaveBeenCalledTimes(1);
		await updates.switchVersion('0.9.1');
		expect(bridge.switchUpdateVersion).toHaveBeenCalledWith('0.9.1');
		expect(await updates.copyDiagnostics()).toBe(true);
	});

	it('reports a copy the shell could not make, and opens release notes outside the app', async () => {
		const { bridge, push } = installUpdateBridge({
			copyDiagnostics: vi.fn(async () => {
				throw new Error('clipboard unavailable');
			})
		});
		const updates = workspaceHost.getDesktopUpdates!()!;
		expect(await updates.copyDiagnostics()).toBe(false);

		push({ releaseUrl: 'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.9.3' });
		updates.openReleaseNotes();
		expect(bridge.openExternal).toHaveBeenCalledWith(
			'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.9.3'
		);
	});

	it('opens the dialog from the native menu and closes it again', () => {
		const { menu } = installUpdateBridge();
		const unbind = workspaceHost.bindLifecycle!({
			startDraftThread: () => {},
			toggleRail: () => {},
			togglePalette: () => {},
			toggleInspector: () => {},
			openInspector: () => {},
			selectMachine: async () => {},
			selectThread: async () => {},
			openMachineAccess: async () => {},
			openPortPreview: () => {},
			getMachines: () => [],
			getActiveMachineSlug: () => ''
		});
		const updates = workspaceHost.getDesktopUpdates!()!;
		expect(updates.dialogOpen).toBe(false);
		menu('open-updates');
		expect(updates.dialogOpen).toBe(true);
		updates.closeDialog();
		expect(updates.dialogOpen).toBe(false);
		unbind();
	});

	it('adds palette actions, with the restart only while a build is ready', async () => {
		const { bridge, push } = installUpdateBridge();
		const ids = () =>
			workspaceHost.getPaletteActions(paletteCtx).map((action) => action.id);
		expect(ids()).toEqual(['desk:updates', 'desk:update-check']);

		push({ phase: 'ready', latestVersion: '0.9.3' });
		expect(ids()).toEqual(['desk:update-apply', 'desk:updates', 'desk:update-check']);

		const actions = workspaceHost.getPaletteActions(paletteCtx);
		await actions.find((action) => action.id === 'desk:update-apply')!.run();
		expect(bridge.applyUpdate).toHaveBeenCalledTimes(1);

		const updates = workspaceHost.getDesktopUpdates!()!;
		await actions.find((action) => action.id === 'desk:updates')!.run();
		expect(updates.dialogOpen).toBe(true);
		updates.closeDialog();
		await actions.find((action) => action.id === 'desk:update-check')!.run();
		expect(updates.dialogOpen).toBe(true);
		expect(bridge.checkForUpdates).toHaveBeenCalledTimes(1);
	});

	it('routes Desktop cloud triggers and webhooks through /desktop/v1/control/ even on resting machines (I-2771)', async () => {
		const pid = '11111111-2222-3333-4444-555555555555';
		const calls: Array<{ method: string; path: string; body?: string }> = [];
		installMockBridge({
			info: {
				version: '0.1.5',
				platform: 'darwin',
				mode: 'cloud',
				daemonAddr: 'http://127.0.0.1:43210',
				isMac: true
			},
			request: vi.fn(
				async (
					path: string,
					init?: { method?: string; body?: string }
				): Promise<{ status: number; headers: Record<string, string>; bodyText: string }> => {
				const method = (init?.method ?? 'GET').toUpperCase();
				calls.push({ method, path, body: init?.body });
				if (path === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify({
							machines: [
								{
									id: pid,
									slug: 'velox',
									state: 'running',
									resting: 'frozen',
									size: 'large',
									active_threads: 0,
									pending_approvals: 0,
									listening_ports: []
								}
							],
							needs_you_count: 0,
							active_count: 0
						})
					};
				}
				if (path.startsWith('/desktop/v1/asks')) {
					return {
						status: 200,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify({ asks: [] })
					};
				}
				if (path === `/desktop/v1/control/projects/${pid}/triggers` && method === 'GET') {
					return {
						status: 200,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify([
							{
								trigger_id: 'trg-cp-1',
								name: 'nightly',
								kind: 'schedule',
								spec: 'daily 03:00',
								zone: 'America/New_York',
								prompt_path: '.repose/triggers/nightly.md',
								workdir: 'checkout',
								agent: 'claude',
								timeout_s: 3600,
								concurrency: 1,
								notify: 'failed',
								enabled: true,
								allow_start: true,
								stop_after: false,
								catch_up: false,
								headless: true,
								created_at: '2026-12-29T00:00:00Z',
								updated_at: '2026-12-29T00:00:00Z'
							}
						])
					};
				}
				if (path.startsWith(`/desktop/v1/control/projects/${pid}/trigger-runs`)) {
					return {
						status: 200,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify([
							{
								run_id: 'run-cp-1',
								trigger: 'nightly',
								trigger_id: 'trg-cp-1',
								source: 'clock',
								state: 'skipped',
								reason: 'stopped',
								payload_bytes: 0,
								payload_kept: false,
								started_machine: false,
								created_at: '2026-12-29T03:00:00Z'
							}
						])
					};
				}
				if (path === `/desktop/v1/control/projects/${pid}/webhooks`) {
					return {
						status: 200,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify([])
					};
				}
				if (path === `/desktop/v1/control/projects/${pid}/triggers` && method === 'POST') {
					return {
						status: 201,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify({
							trigger_id: 'trg-cp-2',
							name: 'triage',
							kind: 'schedule',
							spec: 'every 1h',
							zone: 'America/New_York',
							prompt_path: '.repose/triggers/triage.md',
							workdir: 'checkout',
							agent: 'claude',
							timeout_s: 3600,
							concurrency: 1,
							notify: 'failed',
							enabled: true,
							allow_start: true,
							stop_after: true,
							catch_up: false,
							headless: false,
							created_at: '2026-12-29T00:00:00Z',
							updated_at: '2026-12-29T00:00:00Z'
						})
					};
				}
				if (path === `/desktop/v1/control/projects/${pid}/triggers/triage/fire` && method === 'POST') {
					return {
						status: 200,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify({
							run_id: 'run-cp-2',
							trigger: 'triage',
							trigger_id: 'trg-cp-2',
							source: 'hand',
							state: 'working',
							window: 'ws:thr-live1',
							payload_bytes: 0,
							payload_kept: false,
							started_machine: false,
							created_at: '2026-12-29T04:00:00Z'
						})
					};
				}
				if (path === `/desktop/v1/control/projects/${pid}/triggers/triage` && method === 'DELETE') {
					return { status: 204, headers: {}, bodyText: '' };
				}
				return { status: 404, headers: {}, bodyText: '{}' };
			})
		});

		registerDesktopHostIfPresent();
		await desktopGetFleet();

		// Frozen VM: desktopGetGovernance must NOT poke guest /governance, yet still returns control-plane triggers + skipped run.
		const gov = await desktopGetGovernance('velox');
		expect(calls.some((c) => c.path.includes('/workspace/api/v1/machines/velox/governance'))).toBe(
			false
		);
		expect(gov.triggers).toHaveLength(1);
		expect(gov.triggers[0]).toMatchObject({
			id: 'trg-cp-1',
			name: 'nightly',
			headless: true,
			allow_start: true
		});
		expect(gov.trigger_runs[0]).toMatchObject({
			id: 'run-cp-1',
			status: 'skipped',
			reason: 'stopped'
		});

		// Create, fire, and delete all route through /desktop/v1/control/projects/<pid>/triggers.
		const created = await workspaceApi.createTrigger('velox', {
			name: 'triage',
			kind: 'schedule',
			spec: 'every 1h',
			zone: 'America/New_York',
			agent: 'claude',
			prompt: 'Triage new issues',
			headless: false,
			allow_start: true,
			stop_after: true
		});
		expect(created.trigger).toMatchObject({ id: 'trg-cp-2', headless: false, stop_after: true });

		const fired = await workspaceApi.fireTrigger('velox', 'trg-cp-2');
		expect(fired.thread_id).toBe('thr-live1');

		await workspaceApi.deleteTrigger('velox', 'trg-cp-2');
		expect(
			calls.some(
				(c) => c.method === 'DELETE' && c.path === `/desktop/v1/control/projects/${pid}/triggers/triage`
			)
		).toBe(true);
		expect(calls.some((c) => c.path.includes('/workspace/api/v1/machines/velox/triggers'))).toBe(
			false
		);
	});

	it('suppresses Not logged in errors when desktop health reports authenticated=false and supports cancellable signIn', async () => {
		const cancelledIds: string[] = [];
		let authenticated = false;
		let resolveLogin!: (res: DesktopRequestResult) => void;
		const bridge = installMockBridge({
			info: {
				version: '0.1.16',
				platform: 'darwin',
				mode: 'cloud',
				daemonAddr: '127.0.0.1:49152',
				isMac: true,
				popout: null
			},
			cancelRequest: vi.fn((id: string) => {
				cancelledIds.push(id);
			}),
			request: vi.fn((path: string, init) => {
				if (path === '/desktop/v1/health') {
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							ok: true,
							version: '0.1.16',
							mode: 'cloud',
							authenticated,
							auth_source: authenticated ? 'keychain' : 'none',
							active_machines: 0,
							total_machines: 0,
							active_tunnels: 0,
							pending_asks: 0,
							active_bridges: 0
						})
					});
				}
				if (path === '/desktop/v1/fleet') {
					if (!authenticated) {
						return Promise.resolve({
							status: 401,
							headers: {},
							bodyText: JSON.stringify({
								error: { code: 'unauthenticated', message: 'Not logged in.' }
							})
						});
					}
					return Promise.resolve({
						status: 200,
						headers: {},
						bodyText: JSON.stringify({ machines: [] })
					});
				}
				if (path === '/desktop/v1/workspace-state') {
					return Promise.resolve({
						status: authenticated ? 200 : 401,
						headers: {},
						bodyText: authenticated ? JSON.stringify({ revision: 1, state: {} }) : '{}'
					});
				}
				if (path === '/desktop/v1/auth/login' && init?.method === 'POST') {
					return new Promise<DesktopRequestResult>((resolve) => {
						resolveLogin = resolve;
					});
				}
				return Promise.resolve({ status: 404, headers: {}, bodyText: '{}' });
			})
		});

		const store = new WorkspaceStore();
		try {
			await store.init();
			await new Promise((r) => setTimeout(r, 25));
			expect(workspaceHost.transport?.auth?.needsSignIn?.()).toBe(true);
			expect(store.error).toBeNull();
			expect(store.machines).toEqual([]);
			expect(bridge.markWorkspaceReady).toHaveBeenCalledWith({ machines: 0, threads: 0 });

			// Cancelling an in-flight sign-in aborts cleanly and relays cancelRequest.
			const ac = new AbortController();
			const abortedLogin = store.signInWithHost({ signal: ac.signal });
			ac.abort();
			await expect(abortedLogin).rejects.toThrow();
			expect(cancelledIds.length).toBeGreaterThanOrEqual(1);

			// Completing browser sign-in flips needsSignIn to false and re-initializes cleanly.
			const loginPromise = store.signInWithHost();
			authenticated = true;
			resolveLogin({
				status: 200,
				headers: {},
				bodyText: JSON.stringify({ status: 'authenticated' })
			});
			await expect(loginPromise).resolves.toBe(true);
			expect(workspaceHost.transport?.auth?.needsSignIn?.()).toBe(false);
			expect(store.error).toBeNull();
		} finally {
			store.dispose();
		}
	});
});
