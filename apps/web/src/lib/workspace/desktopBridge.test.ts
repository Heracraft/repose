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
	desktopFetchJson,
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
import { getWorkspaceHost, resetWorkspaceHost, workspaceHost } from './host';
import { handleMarkdownClick } from './markdown';
import { workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { Machine, ThreadSummary } from './types';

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

		// Web mode: does NOT preventDefault
		const webEvent = new MouseEvent('click', { bubbles: true, cancelable: true });
		Object.defineProperty(webEvent, 'target', { value: localAnchor });
		handleMarkdownClick(webEvent);
		expect(webEvent.defaultPrevented).toBe(false);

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
		const selectMachine = vi.fn(async () => {});
		const host = createDesktopHost();
		const unbind = host.bindLifecycle!({
			startDraftThread: vi.fn(),
			toggleRail: vi.fn(),
			togglePalette: vi.fn(),
			toggleInspector,
			openInspector,
			selectMachine,
			selectThread: vi.fn(async () => {}),
			openMachineAccess: vi.fn(async () => {}),
			openPortPreview: vi.fn(),
			getMachines: () => [],
			getActiveMachineSlug: () => 'kanali'
		});
		menuCb?.('popout-browser');
		expect(popOutBrowser).toHaveBeenCalledWith('kanali');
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
});
