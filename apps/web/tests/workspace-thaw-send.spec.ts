// End-to-end & 1x visual verification (1440x900 and 390x844, dark & light) of
// thaw-on-type and queued thaw-on-send UX on resting machines (DECISIONS I-2764).
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { auditWorkspaceVisualHealth } from './helpers/workspaceVisualAudit';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');
const CAPTURE_DIR = process.env.CAPTURE_DIR ?? '';

async function freePort(): Promise<number> {
	return new Promise((resolve, reject) => {
		const srv = net.createServer();
		srv.once('error', reject);
		srv.listen(0, '127.0.0.1', () => {
			const addr = srv.address();
			const port = typeof addr === 'object' && addr ? addr.port : 0;
			srv.close((err) => (err ? reject(err) : resolve(port)));
		});
	});
}

async function waitForHealthz(url: string, child: ChildProcessWithoutNullStreams): Promise<void> {
	let exited = false;
	let exitCode: number | null = null;
	child.once('exit', (code) => {
		exited = true;
		exitCode = code;
	});
	const deadline = Date.now() + 20_000;
	while (Date.now() < deadline) {
		if (exited) {
			throw new Error(`web server exited early with code ${exitCode}`);
		}
		try {
			const res = await fetch(url);
			if (res.ok) return;
		} catch {
			// not ready yet
		}
		await new Promise((r) => setTimeout(r, 100));
	}
	throw new Error(`timed out waiting for ${url}`);
}

interface Harness {
	webURL: string;
	resetStagingFrozen: () => void;
	releaseWake: () => void;
	getWakeCount: () => number;
	close: () => Promise<void>;
}

async function startHarness(): Promise<Harness> {
	const logtoEndpoint = process.env.PUBLIC_LOGTO_ENDPOINT;
	if (!logtoEndpoint) {
		throw new Error('PUBLIC_LOGTO_ENDPOINT is required (run through Playwright global-setup)');
	}

	const webPort = await freePort();
	const apiPort = await freePort();
	const webURL = `http://127.0.0.1:${webPort}`;
	const now = new Date().toISOString();

	let stagingResting: { since: string; tier: 'frozen' } | undefined = {
		since: now,
		tier: 'frozen'
	};
	let wakeCount = 0;
	let postWakeDialBlips = 0;
	let wakeReleaseFn: (() => void) | null = null;
	let wakeGate = new Promise<void>((resolve) => {
		wakeReleaseFn = resolve;
	});
	let createdThreads: Array<Record<string, unknown>> = [];

	const resetStagingFrozen = () => {
		stagingResting = { since: new Date().toISOString(), tier: 'frozen' };
		wakeCount = 0;
		postWakeDialBlips = 0;
		createdThreads = [];
		wakeGate = new Promise<void>((resolve) => {
			wakeReleaseFn = resolve;
		});
	};

	const releaseWake = () => {
		wakeReleaseFn?.();
	};

	const getProjects = () => [
		{
			id: '01970000-0000-7000-8000-000000000003',
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			class: 'xl',
			volume_bytes: 120 * 1024 ** 3,
			disk_used_bytes: 48 * 1024 ** 3,
			mem_used_bytes: Math.round(2.6 * 1024 ** 3),
			keep_awake: false,
			created_at: now,
			updated_at: now
		},
		{
			id: '01970000-0000-7000-8000-000000000004',
			slug: 'staging',
			name: 'staging',
			state: 'running',
			resting: stagingResting,
			class: 'small',
			volume_bytes: 40 * 1024 ** 3,
			disk_used_bytes: 14 * 1024 ** 3,
			mem_used_bytes: stagingResting ? 0 : 1024 ** 3,
			keep_awake: false,
			created_at: now,
			updated_at: now
		}
	];

	const sendJSON = (
		req: IncomingMessage,
		res: ServerResponse,
		status: number,
		body: unknown,
		extraHeaders?: Record<string, string>
	) => {
		const origin = req.headers.origin;
		const headers: Record<string, string> = {
			'Content-Type': 'application/json',
			...(origin
				? {
						'Access-Control-Allow-Origin': origin,
						'Access-Control-Allow-Credentials': 'true',
						Vary: 'Origin'
					}
				: {}),
			...extraHeaders
		};
		res.writeHead(status, headers);
		res.end(JSON.stringify(body));
	};

	const readBody = (req: IncomingMessage): Promise<string> =>
		new Promise((resolve) => {
			let data = '';
			req.setEncoding('utf8');
			req.on('data', (chunk) => {
				data += chunk;
			});
			req.on('end', () => resolve(data));
		});

	const apiServer = http.createServer(async (req, res) => {
		const origin = req.headers.origin;
		if (req.method === 'OPTIONS') {
			res.writeHead(204, {
				'Access-Control-Allow-Origin': origin || webURL,
				'Access-Control-Allow-Credentials': 'true',
				'Access-Control-Allow-Methods': 'GET,POST,PUT,PATCH,DELETE,OPTIONS',
				'Access-Control-Allow-Headers': 'Authorization,Content-Type,Accept,If-None-Match',
				Vary: 'Origin'
			});
			res.end();
			return;
		}

		const parsed = new URL(req.url || '/', `http://127.0.0.1:${apiPort}`);
		const pathname = parsed.pathname;

		if (pathname === '/v1/me') {
			sendJSON(req, res, 200, {
				user_id: 'u-test',
				handle: 'heracraft',
				email: 'dev@repose.test',
				plan: 'pro'
			});
			return;
		}
		if (pathname === '/v1/me/workspace-state') {
			sendJSON(req, res, 200, {
				user_id: 'u-test',
				revision: 1,
				updated_at: now,
				state: { version: 1, groups: [], ungrouped_order: [], settled_keys: [] }
			});
			return;
		}
		if (pathname === '/v1/me/workspace-threads') {
			sendJSON(req, res, 200, { projects: [] });
			return;
		}
		if (pathname === '/v1/projects' && req.method === 'GET') {
			sendJSON(req, res, 200, getProjects());
			return;
		}
		if (
			(pathname === '/v1/questions' || pathname === '/v1/me/questions') &&
			req.method === 'GET'
		) {
			sendJSON(req, res, 200, { questions: [] });
			return;
		}
		if (pathname === '/v1/billing' || pathname === '/v1/hosts' || pathname === '/v1/connectors') {
			sendJSON(req, res, 200, pathname === '/v1/billing' ? { plan: 'pro' } : []);
			return;
		}

		const projList = getProjects();
		const byId = new Map(projList.map((p) => [p.id, p]));

		const wakeMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/wake$/);
		if (wakeMatch && req.method === 'POST') {
			wakeCount += 1;
			await wakeGate;
			stagingResting = undefined;
			postWakeDialBlips = 2;
			sendJSON(req, res, 200, { was_resting: true, wake_ms: 480 });
			return;
		}

		const threadIdxMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace-threads$/);
		if (threadIdxMatch && req.method === 'PUT') {
			sendJSON(req, res, 200, {
				project_id: threadIdxMatch[1],
				slug: 'staging',
				updated_at: now,
				threads: []
			});
			return;
		}

		const projMatch = pathname.match(/^\/v1\/projects\/([^/]+)$/);
		if (projMatch && req.method === 'GET') {
			const proj = byId.get(projMatch[1]);
			if (proj) {
				sendJSON(req, res, 200, proj);
				return;
			}
		}

		const govMatch = pathname.match(
			/^\/v1\/projects\/([^/]+)\/(connectors|grants|questions|webhooks|triggers|trigger-runs|snapshots)$/
		);
		if (govMatch && req.method === 'GET') {
			sendJSON(req, res, 200, govMatch[2] === 'questions' ? { questions: [] } : []);
			return;
		}

		const ticketMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/stream-ticket$/);
		if (ticketMatch && req.method === 'POST') {
			const proj = byId.get(ticketMatch[1]);
			if (proj?.resting) {
				sendJSON(req, res, 409, {
					error: {
						code: 'machine_not_running',
						message: `${proj.slug} is not running`,
						detail: { state: proj.state, resting_tier: proj.resting.tier }
					}
				});
				return;
			}
			sendJSON(
				req,
				res,
				200,
				{
					ok: true,
					events_path: `/v1/workspace/stream/events?project_id=${encodeURIComponent(ticketMatch[1])}`,
					pty_path: `/v1/workspace/stream/pty?project_id=${encodeURIComponent(ticketMatch[1])}`,
					expires_at: new Date(Date.now() + 10 * 60_000).toISOString()
				},
				{
					'Set-Cookie': `repose_ws=${ticketMatch[1]}; Path=/v1/workspace/stream; HttpOnly; SameSite=Lax`
				}
			);
			return;
		}

		if (pathname === '/v1/workspace/stream/events' && req.method === 'GET') {
			res.writeHead(200, {
				'Content-Type': 'text/event-stream',
				'Cache-Control': 'no-cache',
				Connection: 'keep-alive',
				'Access-Control-Allow-Origin': origin || webURL,
				'Access-Control-Allow-Credentials': 'true',
				Vary: 'Origin'
			});
			res.write(': connected\n\n');
			return;
		}

		const wsProxyMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/(.*)$/);
		if (wsProxyMatch) {
			const proj = byId.get(wsProxyMatch[1]);
			const slug = proj?.slug ?? 'kanali';
			const sub = wsProxyMatch[2].replace(/^(?:api\/v1\/)?(?:machines\/[^/]+\/)?/, '');

			if (proj?.resting) {
				sendJSON(req, res, 409, {
					error: {
						code: 'machine_not_running',
						message: `${slug} is not running`,
						detail: { state: proj.state, resting_tier: proj.resting.tier }
					}
				});
				return;
			}

			if (slug === 'staging' && postWakeDialBlips > 0) {
				postWakeDialBlips -= 1;
				sendJSON(req, res, 503, {
					error: {
						code: 'workspace_dial_failed',
						message: 'Could not reach Workspace on this machine. Try again shortly.'
					}
				});
				return;
			}

			if (sub === 'threads' && req.method === 'POST') {
				const raw = await readBody(req);
				const body = raw ? (JSON.parse(raw) as { prompt?: string }) : {};
				const promptText = body.prompt ?? 'Inspect staging logs';
				const created = {
					id: `th-staging-${createdThreads.length + 1}`,
					machine: 'staging',
					title: promptText,
					agent: 'claude',
					model: 'claude-sonnet-4-6',
					worktree: '/home/dev/staging',
					branch: 'main',
					access_mode: 'full',
					bucket: 'ready',
					status: 'idle',
					pinned: false,
					settled: false,
					diff_additions: 0,
					diff_deletions: 0,
					turn_count: 1,
					context_tokens: 1200,
					output_tokens: 64,
					created_at: now,
					updated_at: now,
					turns: [
						{
							id: 'turn-1',
							index: 0,
							prompt: promptText,
							created_at: now,
							steps: [],
							assistant_md: 'Staging thawed and answered without flashing a restart screen.',
							streaming: false,
							edited_files: [],
							context_tokens: 1200,
							output_tokens: 64
						}
					],
					queue: [],
					pending_approvals: []
				};
				createdThreads.push(created);
				sendJSON(req, res, 200, { thread: created });
				return;
			}

			if (sub === 'threads' && req.method === 'GET') {
				sendJSON(req, res, 200, { threads: slug === 'staging' ? createdThreads : [] });
				return;
			}

			const threadGetMatch = sub.match(/^threads\/([^/]+)$/);
			if (threadGetMatch && req.method === 'GET') {
				const found = createdThreads.find((t) => t.id === threadGetMatch[1]);
				if (found) {
					sendJSON(req, res, 200, { thread: found });
					return;
				}
			}

			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{
							kind: 'claude',
							label: 'Claude',
							installed: true,
							default_model: 'claude-sonnet-4-6'
						}
					]
				});
				return;
			}
			if (sub.startsWith('git')) {
				sendJSON(req, res, 200, {
					repo_path: `/home/dev/${slug}`,
					active_worktree: `/home/dev/${slug}`,
					branch: 'main',
					files: [],
					worktrees: []
				});
				return;
			}
			if (sub === 'ports') {
				sendJSON(req, res, 200, { ports: [] });
				return;
			}
			if (sub === 'terminals') {
				sendJSON(req, res, 200, { windows: [] });
				return;
			}
			if (sub === 'commands') {
				sendJSON(req, res, 200, { commands: [] });
				return;
			}
			if (sub === 'preferences') {
				sendJSON(req, res, 200, { notify_when_away: false, notify_channels_configured: false });
				return;
			}
			sendJSON(req, res, 200, { ok: true });
			return;
		}

		sendJSON(req, res, 404, { error: { code: 'not_found', message: pathname } });
	});

	await new Promise<void>((resolve) => apiServer.listen(apiPort, '127.0.0.1', resolve));

	const webChild = spawn('node', ['build'], {
		cwd: WEB_ROOT,
		detached: true,
		env: {
			...process.env,
			PORT: String(webPort),
			HOST: '127.0.0.1',
			ORIGIN: webURL,
			PUBLIC_API_URL: `http://127.0.0.1:${apiPort}/v1`,
			PUBLIC_LOGTO_ENDPOINT: logtoEndpoint,
			PUBLIC_LOGTO_APP_ID: 'dashboard-test',
			PUBLIC_WORKSPACE_MODE: 'hosted'
		}
	});
	await waitForHealthz(`${webURL}/healthz`, webChild);

	return {
		webURL,
		resetStagingFrozen,
		releaseWake,
		getWakeCount: () => wakeCount,
		close: async () => {
			try {
				if (webChild.pid) process.kill(-webChild.pid, 'SIGTERM');
			} catch {
				// already exited
			}
			await new Promise<void>((resolve) => apiServer.close(() => resolve()));
		}
	};
}

async function signIn(page: Page, webURL: string): Promise<void> {
	await page.goto(`${webURL}/`);
	await page
		.getByRole('navigation', { name: 'Site' })
		.getByRole('link', { name: 'Sign in', exact: true })
		.click();
	await page.waitForURL(/\/oidc\/auth/);
	await page.getByRole('button', { name: 'Continue as heracraft' }).click();
	await page.waitForURL(/\/projects/);
}

async function setTheme(page: Page, scheme: 'dark' | 'light'): Promise<void> {
	await page.emulateMedia({ colorScheme: scheme });
	await page.evaluate((s) => {
		localStorage.setItem('repose-theme', s);
		localStorage.setItem('hk-theme', s);
		document.documentElement.classList.toggle('dark', s === 'dark');
		document.documentElement.dataset.theme = s;
	}, scheme);
	await page.waitForTimeout(140);
}

async function maybeCapture(page: Page, filename: string): Promise<void> {
	if (!CAPTURE_DIR) return;
	fs.mkdirSync(CAPTURE_DIR, { recursive: true });
	await page.screenshot({ path: path.join(CAPTURE_DIR, filename) });
}

test.describe('Workspace thaw-on-type and queued thaw-on-send UX (I-2764)', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness.close();
	});

	for (const vp of [
		{ label: 'desktop-1440', width: 1440, height: 900 },
		{ label: 'mobile-390', width: 390, height: 844 }
	] as const) {
		test(`${vp.label} (${vp.width}x${vp.height}, dark & light): pre-thaws on typing, shows Thawing instead of Working on send, and never flashes Restart machine`, async ({
			page
		}) => {
			harness.resetStagingFrozen();
			await page.setViewportSize({ width: vp.width, height: vp.height });
			await signIn(page, harness.webURL);
			await page.goto(`${harness.webURL}/workspace/kanali`);

			await expect(page.getByText('What would you like to work on?').first()).toBeVisible();

			// Watch every DOM mutation to guarantee "Restart machine to enable Workspace" never flashes.
			await page.evaluate(() => {
				const w = window as unknown as {
					__sawRestartFlash?: boolean;
					__restartObs?: MutationObserver;
				};
				w.__sawRestartFlash = false;
				const check = () => {
					if (document.body?.textContent?.includes('Restart machine to enable Workspace')) {
						w.__sawRestartFlash = true;
					}
				};
				check();
				const obs = new MutationObserver(check);
				obs.observe(document.body, { childList: true, subtree: true, characterData: true });
				w.__restartObs = obs;
			});

			// Pick frozen `staging` WITHOUT clicking Thaw: from the palette on desktop, whose header
			// has no machine dropdown (I-2769), and from the phone header's sheet.
			if (vp.width < 768) {
				await page.locator('button[aria-label^="Switch machine"]').first().click();
				await page.locator('[role="menuitemradio"]', { hasText: 'staging' }).first().click();
			} else {
				await page.keyboard.press('Control+k');
				await page.locator('input[aria-label="Search workspace"]').fill('staging');
				await page.locator('.ws-palette-row', { hasText: /^\s*staging/ }).first().click();
			}

			await page.waitForTimeout(150);
			expect(harness.getWakeCount()).toBe(0);

			// Typing in the composer triggers background pre-thaw while keeping Start Canvas mounted.
			const textarea = page.locator('textarea').first();
			await textarea.click();
			await textarea.fill('Audit the staging payment webhook latency');

			await expect.poll(() => harness.getWakeCount()).toBe(1);
			await expect(page.getByText('What would you like to work on?').first()).toBeVisible();
			await expect(
				page.getByText('Thawing staging from saved memory…', { exact: false }).first()
			).toBeVisible();

			for (const scheme of ['dark', 'light'] as const) {
				await setTheme(page, scheme);
				const findings = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
				expect(findings).toEqual([]);
				await maybeCapture(page, `${vp.label}-${scheme}-start-thawing.png`);
			}

			// Press Enter (or Send button) while still thawing: turn queues behind thaw showing "Thawing staging…" (never "Working").
			await setTheme(page, 'dark');
			await textarea.focus();
			await page.keyboard.press('Enter');

			const turnWaking = page.getByTestId('turn-waking-status');
			await expect(turnWaking).toBeVisible();
			await expect(turnWaking).toContainText('Thawing staging…');
			await expect(page.locator('.stream-wait:not(.stream-wait--waking)')).toHaveCount(0);
			await expect(page.locator('.rest-banner')).toHaveCount(0);

			for (const scheme of ['dark', 'light'] as const) {
				await setTheme(page, scheme);
				const findings = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
				expect(findings).toEqual([]);
				await maybeCapture(page, `${vp.label}-${scheme}-turn-thawing.png`);
			}

			// Release thaw: even with 2 post-thaw 503 workspace_dial_failed blips, zero Restart card flashes and the reply lands.
			harness.releaseWake();
			await expect(
				page.getByText('Staging thawed and answered without flashing a restart screen.')
			).toBeVisible({ timeout: 15_000 });

			expect(harness.getWakeCount()).toBe(1);
			const sawRestartFlash = await page.evaluate(() => {
				const w = window as unknown as {
					__sawRestartFlash?: boolean;
					__restartObs?: MutationObserver;
				};
				w.__restartObs?.disconnect();
				return Boolean(w.__sawRestartFlash);
			});
			expect(sawRestartFlash).toBe(false);
		});
	}
});
