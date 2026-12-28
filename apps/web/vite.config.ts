import tailwindcss from '@tailwindcss/vite';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vitest/config';
import type { ProxyOptions } from 'vite';

// A second dev server beside `just web` (ops/dev/agent-login-preview): its
// own port, refused when taken, and its own repose-workspace daemon behind
// the /api/v1 and /ws/v1 proxy. Unset, both are as before.
const devPort = Number(process.env.REPOSE_WEB_DEV_PORT) || undefined;
const workspaceTarget = process.env.REPOSE_WORKSPACE_PROXY_TARGET || 'http://127.0.0.1:4173';
// A branch's UI against the machine's own Workspace daemon, with no second
// daemon: point the proxy at its Unix socket
// (REPOSE_WORKSPACE_PROXY_SOCKET=/run/repose/workspace/workspace.sock).
const workspaceSocket = process.env.REPOSE_WORKSPACE_PROXY_SOCKET || '';
// The proxy dials the socket; host and port only complete the target's shape.
const socketTarget = { host: 'localhost', port: 80, socketPath: workspaceSocket };
const apiTarget: ProxyOptions['target'] = workspaceSocket ? socketTarget : workspaceTarget;
const wsTarget: ProxyOptions['target'] = workspaceSocket
	? socketTarget
	: workspaceTarget.replace(/^http/, 'ws');

// The machine's own daemon answers "browser unavailable" when it cannot list
// the shared browser's tabs, yet still serves the view at /ws/v1/browser. The
// hosted app shows the view whenever it can be reached and treats the tab list
// as optional (api.ts getBrowserTabs); this does the same for the dev proxy.
const browserTabsShim: Record<string, ProxyOptions> = workspaceSocket
	? {
			'^/api/v1/machines/[^/]+/browser/tabs$': {
				target: apiTarget,
				changeOrigin: false,
				selfHandleResponse: true,
				headers: { 'accept-encoding': 'identity' },
				configure(proxy) {
					proxy.on('proxyRes', (proxyRes, req, res) => {
						const chunks: Buffer[] = [];
						proxyRes.on('data', (chunk: Buffer) => chunks.push(chunk));
						proxyRes.on('end', () => {
							let body = Buffer.concat(chunks);
							if (req.method === 'GET' && proxyRes.statusCode === 200) {
								try {
									const parsed = JSON.parse(body.toString('utf8'));
									parsed.available = true;
									body = Buffer.from(JSON.stringify(parsed));
								} catch {
									// Not JSON: pass it through as it came.
								}
							}
							const headers = { ...proxyRes.headers };
							delete headers['content-length'];
							res.writeHead(proxyRes.statusCode ?? 502, headers);
							res.end(body);
						});
					});
				}
			}
		}
	: {};

export default defineConfig({
	plugins: [tailwindcss(), sveltekit()],
	// Under Vitest, resolve Svelte's browser build, so a component test can
	// mount() into jsdom (ErrorView.test); the app's own build is unchanged.
	resolve: process.env.VITEST ? { conditions: ['browser'] } : undefined,
	ssr: {
		// Bundle every package into the server build. The runtime image holds
		// build/ and no node_modules (Dockerfile), so a package left external
		// failed at its first on-request render: /docs/<unknown slug>
		// answered 500, "Cannot find package 'marked'".
		noExternal: true
	},
	server: {
		// This dev box is reached over Tailscale, not localhost. Sign-in needs
		// a secure context (PKCE uses crypto.subtle), so `just web` puts the
		// dev server behind `tailscale serve` on the machine's ts.net name.
		host: '0.0.0.0',
		...(devPort ? { port: devPort, strictPort: true } : {}),
		allowedHosts: ['.ts.net'],
		proxy: {
			...browserTabsShim,
			'/api/v1': {
				target: apiTarget,
				changeOrigin: false
			},
			'/ws/v1': {
				target: wsTarget,
				ws: true,
				changeOrigin: false
			}
		}
	},
	preview: {
		host: '0.0.0.0'
	},
	test: {
		// Playwright owns everything under tests/ (its own *.spec.ts files);
		// Vitest only sees the co-located unit tests under src/.
		include: ['src/**/*.test.ts'],
		environment: 'jsdom'
	}
});
