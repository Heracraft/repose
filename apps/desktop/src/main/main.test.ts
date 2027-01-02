import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import { BootstrapPrefetcher } from './bootstrapPrefetch';
import {
	buildGpuFallbackRelaunchArgs,
	hasHybridIntelNvidia,
	isRunningUnderX11,
	readRuntimePrefs,
	resolveLinuxOzoneAndGpu,
	shouldRegisterLinuxProtocolClient,
	stripWrapperRelaunchArgs,
	writeRuntimePrefs
} from './linuxGpu';
import { matchNonMacShortcut } from './menu';
import { RendererProtocolStore, RendererServer, resolveSafeStaticPath } from './rendererServer';
import { parseEndpointLine, resolveSidecarBinary, SidecarManager } from './sidecar';
import {
	extractRendererOrigin,
	isAllowedExternalUrl,
	isLoopbackPreviewUrl,
	isTrustedDaemonUrl,
	parseDeepLink,
	sanitizeLoopbackSubframeHeaders,
	shouldAttachDaemonAuthHeader,
	stripCspFrameAncestors
} from './urlSafety';

describe('urlSafety', () => {
	it('allows http, https, and claude schemes and rejects dangerous schemes', () => {
		expect(isAllowedExternalUrl('http://localhost:5173')).toBe(true);
		expect(isAllowedExternalUrl('https://repose.run/docs')).toBe(true);
		expect(isAllowedExternalUrl('claude://code/new?ssh_host=kanali.repose')).toBe(true);

		expect(isAllowedExternalUrl('file:///etc/passwd')).toBe(false);
		expect(isAllowedExternalUrl('javascript:alert(1)')).toBe(false);
		expect(isAllowedExternalUrl('data:text/html,<h1>hi</h1>')).toBe(false);
		expect(isAllowedExternalUrl('')).toBe(false);
	});

	it('restricts daemon auth header injection strictly to daemon loopback /desktop/v1/ URLs', () => {
		expect(isTrustedDaemonUrl('http://127.0.0.1:49152/desktop/v1/health', '127.0.0.1:49152')).toBe(true);
		expect(
			isTrustedDaemonUrl('ws://127.0.0.1:49152/desktop/v1/machines/kanali/browser/rfb', '127.0.0.1:49152')
		).toBe(true);
		expect(isTrustedDaemonUrl('https://evil.example/desktop/v1/health', '127.0.0.1:49152')).toBe(false);
		expect(isTrustedDaemonUrl('http://127.0.0.1:49152/other', '127.0.0.1:49152')).toBe(false);
	});

	it('extracts canonical renderer origins including custom repose-app:// scheme', () => {
		expect(extractRendererOrigin('repose-app://desktop/workspace/kanali')).toBe('repose-app://desktop');
		expect(extractRendererOrigin('repose-app://desktop')).toBe('repose-app://desktop');
		expect(extractRendererOrigin('http://127.0.0.1:5173/workspace')).toBe('http://127.0.0.1:5173');
		expect(extractRendererOrigin('http://localhost:3000/')).toBe('http://localhost:3000');
		expect(extractRendererOrigin('about:blank')).toBeNull();
		expect(extractRendererOrigin('javascript:alert(1)')).toBeNull();
	});

	it('attaches daemon bearer token ONLY for trusted top-level renderer frames, never preview iframes', () => {
		const daemonAddr = '127.0.0.1:49152';
		const trustedWc = new Set([7]);
		const prodOrigins = new Set(['repose-app://desktop']);
		const devOrigins = new Set(['http://127.0.0.1:5173']);

		// Main frame on repose-app://desktop -> ALLOWED (XHR + WebSocket).
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'repose-app://desktop', url: 'repose-app://desktop/workspace' },
					requestHeaders: { Origin: 'repose-app://desktop' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(true);
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `ws://${daemonAddr}/desktop/v1/machines/kanali/workspace/ws/v1/pty`,
					webContentsId: 7,
					resourceType: 'webSocket',
					frame: { parent: null, origin: 'repose-app://desktop', url: 'repose-app://desktop/workspace' },
					requestHeaders: { Origin: 'repose-app://desktop' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(true);

		// Explicit dev renderer origin on top-level frame -> ALLOWED when configured.
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/health`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'http://127.0.0.1:5173', url: 'http://127.0.0.1:5173/workspace' },
					requestHeaders: { Origin: 'http://127.0.0.1:5173' }
				},
				daemonAddr,
				trustedWc,
				devOrigins
			)
		).toBe(true);

		// Preview iframe on http://localhost:3000 inside the trusted main window -> DENIED!
		const mainFrameStub = { parent: null, origin: 'repose-app://desktop' };
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: mainFrameStub, origin: 'http://localhost:3000', url: 'http://localhost:3000/' },
					requestHeaders: { Origin: 'http://localhost:3000' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// Preview iframe opening a WebSocket to PTY -> DENIED!
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `ws://${daemonAddr}/desktop/v1/machines/kanali/workspace/ws/v1/pty`,
					webContentsId: 7,
					resourceType: 'webSocket',
					frame: { parent: mainFrameStub, origin: 'http://localhost:3000', url: 'http://localhost:3000/app' },
					requestHeaders: { Origin: 'http://localhost:3000' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// Subframe that claims repose-app://desktop origin (e.g. nested about:blank iframe) -> DENIED because parent !== null!
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: mainFrameStub, origin: 'repose-app://desktop', url: '' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// Missing frame / null frame / throwing frame getter -> DENIED!
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: null
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr'
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					get frame(): never {
						throw new Error('frame destroyed');
					}
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// Sandboxed opaque origin ("null") or wrong origin -> DENIED!
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'null', url: 'repose-app://desktop/workspace' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'http://localhost:3000', url: 'http://localhost:3000/' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'repose-app://evil', url: 'repose-app://evil/' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// subFrame resourceType -> DENIED even if frame looks top-level.
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'subFrame',
					frame: { parent: null, origin: 'repose-app://desktop', url: 'repose-app://desktop/' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// Untrusted webContentsId -> DENIED.
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 99,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'repose-app://desktop', url: 'repose-app://desktop/' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);

		// Mismatched Origin request header -> DENIED.
		expect(
			shouldAttachDaemonAuthHeader(
				{
					url: `http://${daemonAddr}/desktop/v1/fleet`,
					webContentsId: 7,
					resourceType: 'xhr',
					frame: { parent: null, origin: 'repose-app://desktop', url: 'repose-app://desktop/' },
					requestHeaders: { Origin: 'http://localhost:3000' }
				},
				daemonAddr,
				trustedWc,
				prodOrigins
			)
		).toBe(false);
	});

	it('parses repose:// deep links', () => {
		expect(parseDeepLink('repose://machine/kanali')).toEqual({ machine: 'kanali' });
		expect(parseDeepLink('repose://browser/kanali')).toEqual({ machine: 'kanali', inspector: 'browser' });
		expect(parseDeepLink('repose://ask/ask-1?machine=kanali')).toEqual({
			askId: 'ask-1',
			machine: 'kanali'
		});
		expect(parseDeepLink('repose://thread/t-1?machine=kanali')).toEqual({
			threadId: 't-1',
			machine: 'kanali'
		});
		expect(parseDeepLink('https://repose.run')).toBeNull();
	});

	it('detects loopback preview URLs and strips only frame-ancestors from CSP', () => {
		expect(isLoopbackPreviewUrl('http://localhost:5173/dashboard')).toBe(true);
		expect(isLoopbackPreviewUrl('https://127.0.0.1:8443/app')).toBe(true);
		expect(isLoopbackPreviewUrl('http://[::1]:3000/')).toBe(true);
		expect(isLoopbackPreviewUrl('https://example.com/')).toBe(false);
		expect(isLoopbackPreviewUrl('file:///etc/passwd')).toBe(false);

		expect(stripCspFrameAncestors("default-src 'self'; frame-ancestors 'none'; script-src 'self'")).toBe(
			"default-src 'self'; script-src 'self'"
		);
		expect(stripCspFrameAncestors("FRAME-ANCESTORS 'self' https://a.test")).toBeNull();
		expect(stripCspFrameAncestors("default-src 'self'")).toBe("default-src 'self'");
	});

	it('strips X-Frame-Options and CSP frame-ancestors strictly for trusted loopback subFrames', () => {
		const trusted = new Set([42]);
		const baseHeaders = {
			'Content-Type': ['text/html; charset=utf-8'],
			'X-Frame-Options': ['DENY'],
			'Content-Security-Policy': ["default-src 'self'; frame-ancestors 'none'; img-src data:"]
		};

		// Trusted loopback subFrame: strips X-Frame-Options + frame-ancestors only.
		const sanitized = sanitizeLoopbackSubframeHeaders(
			{
				url: 'http://localhost:5173/settings',
				resourceType: 'subFrame',
				webContentsId: 42,
				responseHeaders: baseHeaders
			},
			trusted
		);
		expect(sanitized.modified).toBe(true);
		expect(sanitized.responseHeaders['X-Frame-Options']).toBeUndefined();
		expect(sanitized.responseHeaders['Content-Type']).toEqual(['text/html; charset=utf-8']);
		expect(sanitized.responseHeaders['Content-Security-Policy']).toEqual([
			"default-src 'self'; img-src data:"
		]);

		// CSP containing ONLY frame-ancestors is removed cleanly.
		const cspOnly = sanitizeLoopbackSubframeHeaders(
			{
				url: 'http://127.0.0.1:3000/',
				resourceType: 'subFrame',
				webContentsId: 42,
				responseHeaders: { 'content-security-policy': ["frame-ancestors 'none'"] }
			},
			trusted
		);
		expect(cspOnly.modified).toBe(true);
		expect(cspOnly.responseHeaders['content-security-policy']).toBeUndefined();

		// Non-loopback subFrame: untouched.
		const remote = sanitizeLoopbackSubframeHeaders(
			{
				url: 'https://example.com/embed',
				resourceType: 'subFrame',
				webContentsId: 42,
				responseHeaders: baseHeaders
			},
			trusted
		);
		expect(remote.modified).toBe(false);
		expect(remote.responseHeaders['X-Frame-Options']).toEqual(['DENY']);

		// Top-level mainFrame on loopback: untouched.
		const topLevel = sanitizeLoopbackSubframeHeaders(
			{
				url: 'http://localhost:5173/settings',
				resourceType: 'mainFrame',
				webContentsId: 42,
				responseHeaders: baseHeaders
			},
			trusted
		);
		expect(topLevel.modified).toBe(false);
		expect(topLevel.responseHeaders['X-Frame-Options']).toEqual(['DENY']);

		// Untrusted webContentsId: untouched.
		const untrusted = sanitizeLoopbackSubframeHeaders(
			{
				url: 'http://localhost:5173/settings',
				resourceType: 'subFrame',
				webContentsId: 99,
				responseHeaders: baseHeaders
			},
			trusted
		);
		expect(untrusted.modified).toBe(false);
		expect(untrusted.responseHeaders['X-Frame-Options']).toEqual(['DENY']);
	});
});

describe('RendererServer', () => {
	it('blocks path traversal outside rootDir', () => {
		const root = '/tmp/repose-renderer-root';
		expect(resolveSafeStaticPath(root, '/../../etc/passwd')).toBeNull();
		expect(resolveSafeStaticPath(root, '/%2e%2e/%2e%2e/etc/passwd')).toBeNull();
		expect(resolveSafeStaticPath(root, '/fonts/inter.woff2')).toBe(
			path.resolve(root, 'fonts/inter.woff2')
		);
	});

	it('serves static files and SPA fallback index.html on loopback', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-renderer-test-'));
		fs.mkdirSync(path.join(tmp, 'fonts'), { recursive: true });
		fs.writeFileSync(path.join(tmp, 'index.html'), '<!doctype html><div id="app">ok</div>');
		fs.writeFileSync(path.join(tmp, 'fonts/test.woff2'), 'FONTBYTES');

		const srv = new RendererServer(tmp);
		try {
			const origin = await srv.start();
			expect(origin).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);

			const spaRes = await fetch(`${origin}/workspace/kanali`);
			expect(spaRes.status).toBe(200);
			expect(await spaRes.text()).toContain('id="app"');
			expect(spaRes.headers.get('cache-control')).toBe('no-store');

			const fontRes = await fetch(`${origin}/fonts/test.woff2`);
			expect(fontRes.status).toBe(200);
			expect(fontRes.headers.get('content-type')).toBe('font/woff2');
			expect(fontRes.headers.get('cache-control')).toContain('immutable');

			const missingRes = await fetch(`${origin}/missing.js`);
			expect(missingRes.status).toBe(404);
		} finally {
			await srv.stop();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('serves preloaded assets and SPA fallback via RendererProtocolStore without TCP loopback', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-proto-test-'));
		fs.mkdirSync(path.join(tmp, '_app/desktop'), { recursive: true });
		fs.writeFileSync(path.join(tmp, 'index.html'), '<!doctype html><div id="app">proto</div>');
		fs.writeFileSync(path.join(tmp, '_app/desktop/boot.js'), 'console.log("ok");');

		const store = new RendererProtocolStore(tmp);
		try {
			store.warmSyncIndexAndAsyncAssets();
			const spaRes = await store.handleRequest(new Request('repose-app://desktop/workspace/kanali'));
			expect(spaRes.status).toBe(200);
			expect(await spaRes.text()).toContain('proto');

			const jsRes = await store.handleRequest(new Request('repose-app://desktop/_app/desktop/boot.js'));
			expect(jsRes.status).toBe(200);
			expect(jsRes.headers.get('content-type')).toContain('javascript');
			expect(jsRes.headers.get('cache-control')).toContain('immutable');

			store.releaseWarmCache();
			// Still serves cleanly from disk after warm cache release.
			const jsResAfter = await store.handleRequest(
				new Request('repose-app://desktop/_app/desktop/boot.js')
			);
			expect(jsResAfter.status).toBe(200);

			const traversalRes = await store.handleRequest(
				new Request('repose-app://desktop/%2e%2e/%2e%2e/etc/passwd')
			);
			// Fetch Request normalizes dot segments; SPA fallback returns index.html, never host files.
			expect(await traversalRes.text()).toContain('proto');

			const wrongHostRes = await store.handleRequest(
				new Request('repose-app://evil/_app/desktop/boot.js')
			);
			expect(wrongHostRes.status).toBe(400);

			const missingRes = await store.handleRequest(
				new Request('repose-app://desktop/missing.js')
			);
			expect(missingRes.status).toBe(404);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('SidecarManager', () => {
	it('parses --print-endpoint discovery JSON lines', () => {
		const ep = parseEndpointLine(
			'{"addr":"127.0.0.1:49152","socket":"","token":"abcdef","pid":99,"version":"0.1.0","mode":"demo"}'
		);
		expect(ep).toEqual({
			addr: '127.0.0.1:49152',
			socket: '',
			token: 'abcdef',
			pid: 99,
			version: '0.1.0',
			mode: 'demo'
		});
		expect(parseEndpointLine('not json')).toBeNull();
	});

	it('spawns repose-desktopd --mode demo, authenticates requests, and stops cleanly', async () => {
		const appRoot = path.resolve(__dirname, '../..');
		const bin = resolveSidecarBinary({ appRoot });
		if (!fs.existsSync(bin)) {
			// Skip only if binary has not been built yet.
			return;
		}

		const mgr = new SidecarManager();
		try {
			const ep = await mgr.start({ mode: 'demo', appRoot });
			expect(ep.mode).toBe('demo');
			expect(ep.addr).toMatch(/^127\.0\.0\.1:\d+$/);
			expect(ep.token.length).toBeGreaterThanOrEqual(32);

			const health = await mgr.request('/desktop/v1/health');
			expect(health.status).toBe(200);
			const parsed = JSON.parse(health.bodyText) as { ok: boolean; mode: string };
			expect(parsed.ok).toBe(true);
			expect(parsed.mode).toBe('demo');

			// Concurrent multiplexed requests over the upgraded persistent IPC channel.
			const batch = await Promise.all([
				mgr.request('/desktop/v1/health'),
				mgr.request('/desktop/v1/fleet'),
				mgr.request('/desktop/v1/tunnels'),
				mgr.request('/desktop/v1/asks')
			]);
			for (const res of batch) {
				expect(res.status).toBe(200);
			}
			expect(JSON.parse(batch[1].bodyText).machines.length).toBeGreaterThan(0);

			const blocked = await mgr.request('/not-desktop');
			expect(blocked.status).toBe(403);

			// Verify workspace-state GET/ETag/304/PUT/409 over Binary IPC v2.
			await mgr.waitForIpc(200);
			const wsInit = await mgr.request('/desktop/v1/workspace-state');
			expect(wsInit.status).toBe(200);
			expect(wsInit.headers.etag).toBe('"ws-rev-0"');
			expect(wsInit.headers['cache-control']).toBe('no-store');

			const ws304 = await mgr.request('/desktop/v1/workspace-state', {
				headers: { 'If-None-Match': '"ws-rev-0"' }
			});
			expect(ws304.status).toBe(304);
			expect(ws304.headers.etag).toBe('"ws-rev-0"');
			expect(ws304.bodyText).toBe('');

			const wsPut = await mgr.request('/desktop/v1/workspace-state', {
				method: 'PUT',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					base_revision: 0,
					state: { version: 1, rail_group_mode: 'groups', chat_font_size: 16 }
				})
			});
			expect(wsPut.status).toBe(200);
			expect(wsPut.headers.etag).toBe('"ws-rev-1"');
			expect(JSON.parse(wsPut.bodyText).revision).toBe(1);

			const wsConflict = await mgr.request('/desktop/v1/workspace-state', {
				method: 'PUT',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					base_revision: 0,
					state: { version: 1, rail_group_mode: 'recent' }
				})
			});
			expect(wsConflict.status).toBe(409);
			const conflictBody = JSON.parse(wsConflict.bodyText) as {
				error?: { code?: string; detail?: { revision?: number } };
			};
			expect(conflictBody.error?.code).toBe('conflict');
			expect(conflictBody.error?.detail?.revision).toBe(1);

			// Verify speculative bootstrap prefetcher populates health, fleet, asks, tunnels, threads & detail.
			const prefetcher = new BootstrapPrefetcher(mgr);
			prefetcher.start();
			await new Promise((r) => setTimeout(r, 120));
			const snap = prefetcher.takePreloadSnapshot();
			expect(snap).not.toBeNull();
			expect(snap!.entries['/desktop/v1/health']?.status).toBe(200);
			expect(snap!.entries['/desktop/v1/fleet']?.status).toBe(200);
			expect(snap!.entries['/desktop/v1/asks?state=pending']?.status).toBe(200);
			expect(snap!.entries['/desktop/v1/tunnels']?.status).toBe(200);
			expect(snap!.entries['/desktop/v1/machines/kanali/workspace/api/v1/threads']?.status).toBe(200);

			prefetcher.invalidate();
			expect(prefetcher.takePreloadSnapshot()).toBeNull();
		} finally {
			await mgr.stop();
		}
	});
});

describe('BootstrapPrefetcher cloud mode', () => {
	it('only prefetches lightweight Wave 1 calls in cloud mode and never fans out heavy VM endpoints', async () => {
		const requested: string[] = [];
		const fakeSidecar = {
			info: {
				addr: '127.0.0.1:49152',
				token: 'tok',
				pid: 1,
				version: '0.1.0',
				mode: 'cloud' as const
			},
			request: async (reqPath: string, init?: { timeoutMs?: number }) => {
				requested.push(reqPath);
				expect(init?.timeoutMs).toBeGreaterThan(0);
				if (reqPath === '/desktop/v1/fleet') {
					return {
						status: 200,
						headers: {},
						bodyText: JSON.stringify({
							machines: [{ slug: 'kanali', state: 'running' }]
						})
					};
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			}
		};

		const prefetcher = new BootstrapPrefetcher(fakeSidecar as unknown as SidecarManager);
		prefetcher.start();
		await new Promise((r) => setTimeout(r, 30));

		expect(requested.sort()).toEqual([
			'/desktop/v1/asks?state=pending',
			'/desktop/v1/fleet',
			'/desktop/v1/health',
			'/desktop/v1/tunnels',
			'/desktop/v1/workspace-state'
		]);

		const snap = prefetcher.takePreloadSnapshot();
		expect(snap).not.toBeNull();
		expect(snap!.entries['/desktop/v1/fleet']?.status).toBe(200);
		expect(snap!.entries['/desktop/v1/workspace-state']?.status).toBe(200);
		// Transferred entries cleared from main resolved map, while tray peek remains available.
		expect(prefetcher.takePreloadSnapshot()).toBeNull();
		expect(prefetcher.peek('/desktop/v1/fleet')?.status).toBe(200);
	});

	it('caches /desktop/v1/workspace-state ONLY on HTTP 200', async () => {
		const fakeSidecar = {
			info: {
				addr: '127.0.0.1:49152',
				token: 'tok',
				pid: 1,
				version: '0.1.0',
				mode: 'cloud' as const
			},
			request: async (reqPath: string) => {
				if (reqPath === '/desktop/v1/workspace-state') {
					return { status: 403, headers: {}, bodyText: '{"error":{"code":"forbidden"}}' };
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			}
		};

		const prefetcher = new BootstrapPrefetcher(fakeSidecar as unknown as SidecarManager);
		prefetcher.start();
		await new Promise((r) => setTimeout(r, 30));
		const snap = prefetcher.takePreloadSnapshot();
		expect(snap).not.toBeNull();
		expect(snap!.entries['/desktop/v1/workspace-state']).toBeUndefined();
		expect(snap!.entries['/desktop/v1/health']?.status).toBe(200);
	});

	it('does not re-insert a usesLeft=1 entry into resolved after consumeInflight serves it', async () => {
		let resolveWS!: (res: { status: number; headers: Record<string, string>; bodyText: string }) => void;
		const fakeSidecar = {
			info: {
				addr: '127.0.0.1:49152',
				token: 'tok',
				pid: 1,
				version: '0.1.0',
				mode: 'cloud' as const
			},
			request: async (reqPath: string) => {
				if (reqPath === '/desktop/v1/workspace-state') {
					return new Promise<{ status: number; headers: Record<string, string>; bodyText: string }>((r) => {
						resolveWS = r;
					});
				}
				return { status: 200, headers: {}, bodyText: '{}' };
			}
		};

		const prefetcher = new BootstrapPrefetcher(fakeSidecar as unknown as SidecarManager);
		prefetcher.start();
		const joined = prefetcher.consumeInflight('/desktop/v1/workspace-state');
		resolveWS({ status: 200, headers: {}, bodyText: '{"revision":5}' });
		const first = await joined;
		expect(first?.status).toBe(200);
		expect(first?.bodyText).toBe('{"revision":5}');
		// Must NOT be served a second time via consumeResolved or takePreloadSnapshot.
		expect(prefetcher.consumeResolved('/desktop/v1/workspace-state')).toBeNull();
		const snap = prefetcher.takePreloadSnapshot();
		expect(snap?.entries['/desktop/v1/workspace-state']).toBeUndefined();
	});
});

describe('linuxGpu & startup hardening', () => {
	it('detects hybrid Intel+NVIDIA display controllers from sysfs without false positives on Intel bridges', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-sysfs-test-'));
		try {
			const pciDir = path.join(tmp, 'pci');
			const nvidiaMod = path.join(tmp, 'nvidia_drm');
			// Intel host bridge (class 0x060000) + NVIDIA GPU (0x030000): NOT hybrid!
			fs.mkdirSync(path.join(pciDir, '0000:00:00.0'), { recursive: true });
			fs.writeFileSync(path.join(pciDir, '0000:00:00.0', 'class'), '0x060000\n');
			fs.writeFileSync(path.join(pciDir, '0000:00:00.0', 'vendor'), '0x8086\n');
			fs.mkdirSync(path.join(pciDir, '0000:01:00.0'), { recursive: true });
			fs.writeFileSync(path.join(pciDir, '0000:01:00.0', 'class'), '0x030000\n');
			fs.writeFileSync(path.join(pciDir, '0000:01:00.0', 'vendor'), '0x10de\n');
			expect(hasHybridIntelNvidia(pciDir, nvidiaMod)).toBe(false);

			// Add Intel iGPU (class 0x030000, vendor 0x8086): now hybrid!
			fs.mkdirSync(path.join(pciDir, '0000:00:02.0'), { recursive: true });
			fs.writeFileSync(path.join(pciDir, '0000:00:02.0', 'class'), '0x030000\n');
			fs.writeFileSync(path.join(pciDir, '0000:00:02.0', 'vendor'), '0x8086\n');
			expect(hasHybridIntelNvidia(pciDir, nvidiaMod)).toBe(true);

			// Intel iGPU + nvidia_drm kernel module without separate PCI 0x10de entry: also hybrid!
			fs.rmSync(path.join(pciDir, '0000:01:00.0'), { recursive: true, force: true });
			expect(hasHybridIntelNvidia(pciDir, nvidiaMod)).toBe(false);
			fs.mkdirSync(nvidiaMod, { recursive: true });
			expect(hasHybridIntelNvidia(pciDir, nvidiaMod)).toBe(true);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('selects explicit x11/wayland/software modes safely without ozone-platform-hint=auto', () => {
		// Hybrid Intel+NVIDIA on Wayland + XWayland DISPLAY -> explicit x11 + disableGpuCompositing.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0', XDG_SESSION_TYPE: 'wayland' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'x11',
			disableGpu: false,
			disableGpuCompositing: true,
			reason: 'hybrid_intel_nvidia_xwayland'
		});

		// Wrapper-injected --ozone-platform=x11 --disable-gpu-compositing does NOT escalate to full disableGpu.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: [
					'repose-desktop-bin',
					'--ozone-platform=x11',
					'--disable-gpu-compositing',
					'--password-store=basic'
				],
				env: {
					WAYLAND_DISPLAY: 'wayland-0',
					DISPLAY: ':0',
					REPOSE_DESKTOP_WRAPPER_OZONE: '1'
				},
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'x11',
			disableGpu: false,
			disableGpuCompositing: true,
			reason: 'hybrid_intel_nvidia_xwayland'
		});

		// Explicit --enable-gpu-compositing overrides hybrid default disableGpuCompositing.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron', '--enable-gpu-compositing'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'x11',
			disableGpu: false,
			disableGpuCompositing: false,
			reason: 'hybrid_intel_nvidia_xwayland'
		});

		// Hybrid Intel+NVIDIA on pure Wayland (no DISPLAY) -> wayland + disableGpu + disableGpuCompositing.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { WAYLAND_DISPLAY: 'wayland-0' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'wayland',
			disableGpu: true,
			disableGpuCompositing: true,
			reason: 'hybrid_intel_nvidia_pure_wayland_software'
		});

		// WAYLAND_DISPLAY unset with XDG_SESSION_TYPE=wayland -> explicit x11 (never crashes Wayland init).
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { DISPLAY: ':0', XDG_SESSION_TYPE: 'wayland' },
				isHeadless: false,
				isHybridIntelNvidia: false
			})
		).toMatchObject({
			ozonePlatform: 'x11',
			disableGpu: false,
			disableGpuCompositing: false,
			reason: 'x11'
		});

		// Non-hybrid Wayland -> explicit wayland with GPU compositing enabled by default.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
				isHeadless: false,
				isHybridIntelNvidia: false
			})
		).toMatchObject({
			ozonePlatform: 'wayland',
			disableGpu: false,
			disableGpuCompositing: false,
			enableWaylandFeatures: true,
			reason: 'wayland'
		});

		// Explicit --disable-gpu-compositing on non-hybrid disables compositing without full disableGpu.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron', '--disable-gpu-compositing'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
				isHeadless: false,
				isHybridIntelNvidia: false
			})
		).toMatchObject({
			ozonePlatform: 'wayland',
			disableGpu: false,
			disableGpuCompositing: true,
			reason: 'wayland'
		});

		// REPOSE_DESKTOP_GPU=wayland / x11 / software override hybrid auto-fallback cleanly.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0', REPOSE_DESKTOP_GPU: 'wayland' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'wayland',
			disableGpu: false,
			disableGpuCompositing: false,
			reason: 'env_wayland'
		});

		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0', REPOSE_DESKTOP_GPU: 'x11' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'x11',
			disableGpu: false,
			disableGpuCompositing: false,
			reason: 'env_x11'
		});

		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0', REPOSE_DESKTOP_GPU: 'software' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: 'wayland',
			disableGpu: true,
			disableGpuCompositing: true,
			reason: 'env_software'
		});

		// User explicit --ozone-platform=wayland CLI flag is respected.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron', '--ozone-platform=wayland'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: null,
			disableGpu: false,
			disableGpuCompositing: false,
			userExplicitOzone: true,
			reason: 'cli_explicit_ozone'
		});

		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron', '--ozone-platform=x11', '--disable-gpu-compositing'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({
			ozonePlatform: null,
			disableGpu: false,
			disableGpuCompositing: true,
			userExplicitOzone: true,
			reason: 'cli_explicit_ozone'
		});

		// Persisted runtime-prefs gpuFallback overrides auto-detection.
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-prefs-test-'));
		try {
			writeRuntimePrefs({ gpuFallback: 'x11', at: 12345 }, tmp);
			expect(readRuntimePrefs(tmp)).toEqual({ gpuFallback: 'x11', at: 12345 });
			expect(
				resolveLinuxOzoneAndGpu({
					argv: ['electron'],
					env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
					isHeadless: false,
					savedFallback: readRuntimePrefs(tmp).gpuFallback,
					isHybridIntelNvidia: false
				})
			).toMatchObject({
				ozonePlatform: 'x11',
				disableGpu: false,
				disableGpuCompositing: false,
				reason: 'saved_fallback_x11'
			});

			// Saved x11 fallback on hybrid Intel+NVIDIA still disables GPU compositing unless overridden.
			expect(
				resolveLinuxOzoneAndGpu({
					argv: ['electron'],
					env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
					isHeadless: false,
					savedFallback: readRuntimePrefs(tmp).gpuFallback,
					isHybridIntelNvidia: true
				})
			).toMatchObject({
				ozonePlatform: 'x11',
				disableGpu: false,
				disableGpuCompositing: true,
				reason: 'saved_fallback_x11'
			});

			expect(
				resolveLinuxOzoneAndGpu({
					argv: ['electron', '--enable-gpu-compositing'],
					env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0' },
					isHeadless: false,
					savedFallback: readRuntimePrefs(tmp).gpuFallback,
					isHybridIntelNvidia: true
				})
			).toMatchObject({
				ozonePlatform: 'x11',
				disableGpu: false,
				disableGpuCompositing: false,
				reason: 'saved_fallback_x11'
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}

		// Relaunch arg builder strips old ozone and GPU flags cleanly.
		expect(
			buildGpuFallbackRelaunchArgs(
				['repose-desktop-bin', '--ozone-platform=wayland', '--ozone-platform-hint', 'auto', '--trace-startup'],
				'x11'
			)
		).toEqual(['--trace-startup', '--repose-gpu-fallback', '--ozone-platform=x11']);
		expect(
			buildGpuFallbackRelaunchArgs(
				['repose-desktop-bin', '--ozone-platform', 'x11', '--disable-gpu-compositing', '--enable-gpu-compositing'],
				'software'
			)
		).toEqual(['--repose-gpu-fallback', '--disable-gpu']);

		// Portable wrapper relaunch arg cleaner strips wrapper-injected flags while keeping user args.
		expect(
			stripWrapperRelaunchArgs([
				'repose-desktop-bin',
				'--ozone-platform=x11',
				'--ozone-platform-hint',
				'auto',
				'--password-store=basic',
				'--no-proxy-server',
				'--disable-gpu',
				'--mode=cloud',
				'--trace-startup',
				'repose://machine/kanali'
			])
		).toEqual(['--mode=cloud', '--trace-startup', 'repose://machine/kanali']);

		// Explicit --ozone-platform=x11 is detected as already running under X11 (so crash falls back to software).
		expect(isRunningUnderX11(['repose-desktop-bin', '--ozone-platform=x11'], null)).toBe(true);
		expect(isRunningUnderX11(['repose-desktop-bin', '--ozone-platform', 'x11'], null)).toBe(true);
		expect(isRunningUnderX11(['repose-desktop-bin', '--ozone-platform=wayland'], null)).toBe(false);

		// --repose-gpu-fallback is authoritative even if REPOSE_DESKTOP_GPU or hybrid detection disagrees.
		expect(
			resolveLinuxOzoneAndGpu({
				argv: ['electron', '--repose-gpu-fallback', '--disable-gpu'],
				env: { WAYLAND_DISPLAY: 'wayland-0', DISPLAY: ':0', REPOSE_DESKTOP_GPU: 'wayland' },
				isHeadless: false,
				isHybridIntelNvidia: true
			})
		).toMatchObject({ disableGpu: true, reason: 'relaunch_fallback_software' });
	});

	it('guards Linux protocol registration on installed .desktop file existence and strips IPv6 CSP wildcard', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-desktopfile-test-'));
		try {
			const candidate = path.join(tmp, 'repose-desktop.desktop');
			expect(shouldRegisterLinuxProtocolClient({}, [candidate])).toBe(false);
			fs.writeFileSync(candidate, '[Desktop Entry]\nName=Repose\n');
			expect(shouldRegisterLinuxProtocolClient({}, [candidate])).toBe(true);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}

		const optScript = fs.readFileSync(
			path.resolve(__dirname, '../../scripts/optimize-renderer.mjs'),
			'utf8'
		);
		expect(optScript).toContain("'http://localhost:*'");
		expect(optScript).toContain("'http://127.0.0.1:*'");
		expect(optScript).not.toMatch(/for\s*\(const src of \[[\s\S]*?'http:\/\/\[::1\]:\*'/);
	});

	it('sends Binary IPC v2 cancel frame (0xff) when SidecarManager request aborts or times out', async () => {
		const receivedCancelIds: number[] = [];
		const srv = net.createServer((sock) => {
			let upgraded = false;
			let rx: Buffer = Buffer.alloc(0);
			sock.on('data', (chunk: Buffer) => {
				rx = Buffer.concat([rx, chunk]);
				if (!upgraded) {
					const idx = rx.indexOf('\r\n\r\n');
					if (idx === -1) return;
					const head = rx.toString('utf8', 0, idx);
					if (head.startsWith('GET /desktop/v1/health ')) {
						sock.end(
							'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 27\r\nConnection: close\r\n\r\n{"ok":true,"mode":"cloud"}'
						);
						return;
					}
					upgraded = true;
					rx = rx.subarray(idx + 4);
					sock.write(
						'HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n'
					);
				}
				while (rx.length >= 12) {
					const id = rx.readUInt32LE(0);
					const methodCode = rx[4];
					const pathLen = rx.readUInt16LE(6);
					const bodyLen = rx.readUInt32LE(8);
					if (rx.length < 12 + pathLen + bodyLen) break;
					rx = rx.subarray(12 + pathLen + bodyLen);
					if (methodCode === 0xff) {
						receivedCancelIds.push(id);
					}
				}
			});
		});

		await new Promise<void>((resolve) => srv.listen(0, '127.0.0.1', resolve));
		const addr = srv.address() as net.AddressInfo;

		const prevAddr = process.env.REPOSE_DESKTOPD_ADDR;
		const prevTok = process.env.REPOSE_DESKTOPD_TOKEN;
		process.env.REPOSE_DESKTOPD_ADDR = `127.0.0.1:${addr.port}`;
		process.env.REPOSE_DESKTOPD_TOKEN = 'test-ipc-cancel-token';

		const mgr = new SidecarManager();
		try {
			// Inject endpoint directly via start() (health probe will fail transiently on raw mock server, which start() tolerates).
			const startPromise = mgr.start({ mode: 'cloud' });
			// Give IPC upgrade a moment to connect.
			await new Promise((r) => setTimeout(r, 40));
			// Send abortable + timed-out requests once IPC is ready.
			await mgr.waitForIpc(500);

			const ac = new AbortController();
			const pAbort = mgr.request('/desktop/v1/machines/kanali/workspace/api/v1/threads', {
				signal: ac.signal
			});
			setTimeout(() => ac.abort(), 15);
			await expect(pAbort).rejects.toThrow(/aborted/i);

			const pTimeout = mgr.request('/desktop/v1/machines/kanali/workspace/api/v1/threads', {
				timeoutMs: 25
			});
			await expect(pTimeout).rejects.toThrow(/timed out/i);

			await new Promise((r) => setTimeout(r, 30));
			expect(receivedCancelIds.length).toBeGreaterThanOrEqual(2);

			// Verify a rejected tracked PUT /desktop/v1/workspace-state produces ZERO unhandledRejection.
			const unhandled: unknown[] = [];
			const onUnhandled = (reason: unknown) => unhandled.push(reason);
			process.on('unhandledRejection', onUnhandled);
			try {
				const putFail = mgr.request('/desktop/v1/workspace-state', {
					method: 'PUT',
					body: '{}',
					timeoutMs: 20
				});
				await expect(putFail).rejects.toThrow(/timed out/i);
				await mgr.waitForPendingWrites(200);
				await new Promise((r) => setTimeout(r, 25));
				expect(unhandled).toEqual([]);
			} finally {
				process.off('unhandledRejection', onUnhandled);
			}

			await startPromise.catch(() => {});
		} finally {
			await mgr.stop();
			srv.close();
			if (prevAddr === undefined) delete process.env.REPOSE_DESKTOPD_ADDR;
			else process.env.REPOSE_DESKTOPD_ADDR = prevAddr;
			if (prevTok === undefined) delete process.env.REPOSE_DESKTOPD_TOKEN;
			else process.env.REPOSE_DESKTOPD_TOKEN = prevTok;
		}
	});
});

describe('runtime prefs for updates', () => {
	it('reads a per-channel seq and a skip reason, and drops values of the wrong shape', () => {
		const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-prefs-'));
		try {
			writeRuntimePrefs(
				{
					otaLastSeq: 12,
					otaLastSeqByChannel: { stable: 12, nightly: 340 },
					otaSkippedVersion: '0.9.3',
					otaSkippedReason: 'manual'
				},
				dir
			);
			expect(readRuntimePrefs(dir)).toEqual({
				otaLastSeq: 12,
				otaLastSeqByChannel: { stable: 12, nightly: 340 },
				otaSkippedVersion: '0.9.3',
				otaSkippedReason: 'manual'
			});

			fs.writeFileSync(
				path.join(dir, 'runtime-prefs.json'),
				JSON.stringify({
					otaLastSeqByChannel: { stable: -1, nightly: '7', beta: 3 },
					otaSkippedReason: 'because'
				})
			);
			expect(readRuntimePrefs(dir)).toEqual({ otaLastSeqByChannel: {} });

			// A file from before per-channel seqs still reads.
			fs.writeFileSync(path.join(dir, 'runtime-prefs.json'), JSON.stringify({ otaLastSeq: 5 }));
			expect(readRuntimePrefs(dir)).toEqual({ otaLastSeq: 5 });
		} finally {
			fs.rmSync(dir, { recursive: true, force: true });
		}
	});
});

describe('matchNonMacShortcut', () => {
	it('matches Linux/Windows desktop menu actions without duplicating renderer shortcuts', () => {
		const base = { type: 'keyDown', control: true, meta: false, alt: false, shift: false };
		expect(matchNonMacShortcut({ ...base, key: 'n' })).toEqual({ kind: 'action', action: 'new-thread' });
		expect(matchNonMacShortcut({ ...base, key: 't' })).toEqual({ kind: 'popout-browser' });
		expect(matchNonMacShortcut({ ...base, key: '1' })).toEqual({ kind: 'action', action: 'switch-machine-1' });
		expect(matchNonMacShortcut({ ...base, key: 'q' })).toEqual({ kind: 'quit' });
		expect(matchNonMacShortcut({ ...base, control: false, key: 'F11' })).toEqual({ kind: 'toggle-fullscreen' });
		expect(matchNonMacShortcut({ ...base, control: false, key: 'F12' })).toEqual({ kind: 'toggle-devtools' });

		// Renderer-owned shortcuts stay in shortcuts.ts (no double-toggle).
		expect(matchNonMacShortcut({ ...base, key: 'k' })).toBeNull();
		expect(matchNonMacShortcut({ ...base, key: 'b' })).toBeNull();
		expect(matchNonMacShortcut({ ...base, shift: true, key: 'I' })).toBeNull();
	});
});
