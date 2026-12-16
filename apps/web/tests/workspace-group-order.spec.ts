// End-to-end verification of stable Workspace custom group creation order,
// manual drag-and-drop and menu reordering (desktop & mobile 390x844), reload
// persistence, and zero collision with thread drag-into-group (DECISIONS I-2351).
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { auditWorkspaceVisualHealth } from './helpers/workspaceVisualAudit';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');
const SCREENSHOT_DIR = process.env.WS_GROUP_ORDER_SCREENSHOT_DIR || '';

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
			// wait
		}
		await new Promise((r) => setTimeout(r, 100));
	}
	throw new Error(`timed out waiting for ${url}`);
}

interface Harness {
	webURL: string;
	resetWorkspaceState: () => void;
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

	const projects = [
		{
			id: '01970000-0000-7000-8000-000000000020',
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			class: 'xl',
			volume_bytes: 120 * 1024 ** 3,
			disk_used_bytes: 40 * 1024 ** 3,
			mem_used_bytes: 2 * 1024 ** 3,
			keep_awake: false,
			created_at: now,
			updated_at: now
		}
	];

	const threadOne = {
		id: 'th-one',
		machine: 'kanali',
		title: 'Fix payment webhook',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		status_line: '',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		created_at: new Date(Date.now() - 120_000).toISOString(),
		updated_at: new Date(Date.now() - 10_000).toISOString(),
		turns: [],
		queue: [],
		pending_approvals: []
	};

	const threadTwo = {
		id: 'th-two',
		machine: 'kanali',
		title: 'Polish sidebar rail',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		status_line: '',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		created_at: new Date(Date.now() - 180_000).toISOString(),
		updated_at: now,
		turns: [],
		queue: [],
		pending_approvals: []
	};

	let wsRevision = 0;
	let wsState: unknown = null;
	let wsUpdatedAt: string | null = null;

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
						'Access-Control-Expose-Headers': 'ETag',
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
			let buf = '';
			req.on('data', (chunk: Buffer) => {
				buf += chunk.toString('utf8');
			});
			req.on('end', () => resolve(buf));
		});

	const apiServer = http.createServer(async (req, res) => {
		const origin = req.headers.origin;
		if (req.method === 'OPTIONS') {
			res.writeHead(204, {
				'Access-Control-Allow-Origin': origin || webURL,
				'Access-Control-Allow-Credentials': 'true',
				'Access-Control-Allow-Methods': 'GET,POST,PUT,PATCH,DELETE,OPTIONS',
				'Access-Control-Allow-Headers': 'Authorization,Content-Type,Accept,If-None-Match',
				'Access-Control-Expose-Headers': 'ETag',
				Vary: 'Origin'
			});
			res.end();
			return;
		}

		const parsed = new URL(req.url || '/', `http://127.0.0.1:${apiPort}`);
		const pathname = parsed.pathname;

		if (pathname === '/v1/me') {
			sendJSON(req, res, 200, {
				user_id: 'u-group-order',
				handle: 'heracraft',
				email: 'dev@repose.test',
				plan: 'pro'
			});
			return;
		}

		if (pathname === '/v1/me/workspace-state' && req.method === 'GET') {
			const etag = `"ws-rev-${wsRevision}"`;
			if (req.headers['if-none-match'] === etag) {
				res.writeHead(304, {
					ETag: etag,
					...(origin
						? {
								'Access-Control-Allow-Origin': origin,
								'Access-Control-Allow-Credentials': 'true',
								'Access-Control-Expose-Headers': 'ETag',
								Vary: 'Origin'
							}
						: {})
				});
				res.end();
				return;
			}
			sendJSON(
				req,
				res,
				200,
				{
					user_id: 'u-group-order',
					revision: wsRevision,
					updated_at: wsUpdatedAt,
					state: wsState
				},
				{ ETag: etag }
			);
			return;
		}

		if (pathname === '/v1/me/workspace-state' && req.method === 'PUT') {
			const raw = await readBody(req);
			const body = JSON.parse(raw || '{}') as { base_revision?: number; state?: unknown };
			if (typeof body.base_revision === 'number' && body.base_revision !== wsRevision) {
				sendJSON(req, res, 409, {
					error: {
						code: 'conflict',
						message: 'stale revision',
						detail: {
							user_id: 'u-group-order',
							revision: wsRevision,
							updated_at: wsUpdatedAt,
							state: wsState
						}
					}
				});
				return;
			}
			wsRevision += 1;
			wsState = body.state ?? null;
			wsUpdatedAt = new Date().toISOString();
			sendJSON(
				req,
				res,
				200,
				{
					user_id: 'u-group-order',
					revision: wsRevision,
					updated_at: wsUpdatedAt,
					state: wsState
				},
				{ ETag: `"ws-rev-${wsRevision}"` }
			);
			return;
		}

		if (pathname === '/v1/projects' && req.method === 'GET') {
			sendJSON(req, res, 200, projects);
			return;
		}
		if (pathname === '/v1/questions' && req.method === 'GET') {
			sendJSON(req, res, 200, { questions: [] });
			return;
		}
		if (pathname === '/v1/billing' || pathname === '/v1/hosts' || pathname === '/v1/connectors') {
			sendJSON(req, res, 200, pathname === '/v1/billing' ? { plan: 'pro' } : []);
			return;
		}
		if (pathname === `/v1/projects/${projects[0].id}` && req.method === 'GET') {
			sendJSON(req, res, 200, projects[0]);
			return;
		}
		if (
			pathname === `/v1/projects/${projects[0].id}/workspace/stream-ticket` &&
			req.method === 'POST'
		) {
			sendJSON(
				req,
				res,
				200,
				{
					ok: true,
					events_path: '/v1/workspace/stream/events',
					pty_path: '/v1/workspace/stream/pty',
					expires_at: new Date(Date.now() + 10 * 60_000).toISOString()
				},
				{
					'Set-Cookie': `repose_ws=${projects[0].id}; Path=/v1/workspace/stream; HttpOnly; SameSite=Lax`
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
			const sub = wsProxyMatch[2].replace(/^machines\/[^/]+\//, '');
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.16.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: [threadOne, threadTwo] });
				return;
			}
			if (sub === 'threads/th-one') {
				sendJSON(req, res, 200, { thread: threadOne });
				return;
			}
			if (sub === 'threads/th-two') {
				sendJSON(req, res, 200, { thread: threadTwo });
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{ kind: 'claude', label: 'Claude', installed: true, default_model: 'claude-sonnet-4-6' }
					]
				});
				return;
			}
			if (sub.startsWith('git')) {
				sendJSON(req, res, 200, {
					repo_path: '/home/dev/kanali',
					active_worktree: '/home/dev/kanali',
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
		resetWorkspaceState: () => {
			wsRevision = 0;
			wsState = null;
			wsUpdatedAt = null;
		},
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

async function desktopGroupNames(page: Page): Promise<string[]> {
	return page.locator('.rail-groups .rail-group-name').allTextContents();
}

async function mobileGroupNames(page: Page): Promise<string[]> {
	return page.locator('.mob-section--machines .mob-machine-slug').allTextContents();
}

async function createDesktopGroup(page: Page, name: string): Promise<void> {
	await page.getByRole('button', { name: 'New group', exact: true }).click();
	const input = page.getByLabel('New group name');
	await expect(input).toBeVisible();
	await input.fill(name);
	await input.press('Enter');
	await expect(page.locator('.rail-groups .rail-group-name', { hasText: name })).toBeVisible();
}

async function setColorScheme(page: Page, scheme: 'light' | 'dark'): Promise<void> {
	await page.evaluate((theme) => {
		localStorage.setItem('repose-theme', theme);
		document.documentElement.dataset.theme = theme;
		document.documentElement.classList.toggle('dark', theme === 'dark');
		document.documentElement.classList.toggle('light', theme === 'light');
	}, scheme);
	await page.waitForTimeout(100);
}

async function maybeCapture(page: Page, filename: string): Promise<void> {
	if (!SCREENSHOT_DIR) return;
	fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
	await page.screenshot({ path: path.join(SCREENSHOT_DIR, filename) });
}

test.describe('Workspace stable group order & manual reordering (I-2351)', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness.close();
	});

	test.beforeEach(() => {
		harness.resetWorkspaceState();
	});

	test('desktop 1440x900: creation order stays stable across thread assignment/rename, manual drag & menu reorder persists, and thread drag-into-group stays intact', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-one`);
		await expect(page.locator('.rail-thread-title', { hasText: 'Fix payment webhook' })).toBeVisible();

		// Switch rail to Groups mode
		await page.getByRole('button', { name: 'View and sort options' }).click();
		await page.getByRole('menuitemradio', { name: 'Groups' }).click();
		await expect(page.getByRole('button', { name: 'New group', exact: true })).toBeVisible();

		// 1. Create Alpha, Beta, Gamma -> rendered strictly in creation order.
		await createDesktopGroup(page, 'Alpha');
		await createDesktopGroup(page, 'Beta');
		await createDesktopGroup(page, 'Gamma');
		expect(await desktopGroupNames(page)).toEqual(['Alpha', 'Beta', 'Gamma']);

		// 2. Assign a thread to Gamma via thread actions menu -> Gamma does NOT jump to top!
		const threadRow = page.locator('.rail-thread', { hasText: 'Polish sidebar rail' }).first();
		await threadRow.hover();
		await threadRow.getByRole('button', { name: 'Thread actions' }).click();
		// "Move to group" popover lists groups in exact sidebar order.
		const moveItems = await page
			.locator('.rail-pop [role="menuitemradio"] .rail-pop-ellipsis')
			.allTextContents();
		expect(moveItems).toEqual(['Alpha', 'Beta', 'Gamma']);
		await page.getByRole('menuitemradio', { name: 'Gamma' }).click();
		expect(await desktopGroupNames(page)).toEqual(['Alpha', 'Beta', 'Gamma']);

		// Rename Beta -> Beta Edited -> group order STILL does not change!
		const betaHead = page.locator('.rail-group-head', { hasText: 'Beta' });
		await betaHead.hover();
		await betaHead.getByRole('button', { name: 'Beta actions' }).click();
		await page.getByRole('menuitem', { name: 'Rename group' }).click();
		const renameInput = page.getByLabel('Rename group');
		await renameInput.fill('Beta Edited');
		await renameInput.press('Enter');
		await expect(page.locator('.rail-group-name', { hasText: 'Beta Edited' })).toBeVisible();
		expect(await desktopGroupNames(page)).toEqual(['Alpha', 'Beta Edited', 'Gamma']);

		// 3. Drag Gamma header BEFORE Alpha using HTML5 drag events with dedicated group MIME type.
		const dragResult = await page.evaluate(() => {
			const blocks = Array.from(document.querySelectorAll<HTMLElement>('.rail-group-block'));
			const alphaBlock = blocks.find((b) => b.textContent?.includes('Alpha'));
			const gammaHead = blocks
				.find((b) => b.textContent?.includes('Gamma'))
				?.querySelector<HTMLElement>('.rail-group-head');
			if (!alphaBlock || !gammaHead) return { ok: false, beforeIndicator: false };

			const dt = new DataTransfer();
			gammaHead.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: dt }));
			const rect = alphaBlock.getBoundingClientRect();
			// Hover upper half of Alpha block -> should activate .is-group-drop-before indicator.
			alphaBlock.dispatchEvent(
				new DragEvent('dragover', {
					bubbles: true,
					cancelable: true,
					clientY: rect.top + 4,
					dataTransfer: dt
				})
			);
			return {
				ok: true,
				types: Array.from(dt.types),
				beforeIndicator: alphaBlock.classList.contains('is-group-drop-before')
			};
		});
		expect(dragResult.ok).toBe(true);
		expect(dragResult.types).toContain('application/x-repose-group-id');

		// Wait one frame for Svelte class update & capture desktop light/dark drag indicator screenshots.
		await expect(page.locator('.rail-group-block.is-group-drop-before')).toHaveCount(1);
		await expect(page.locator('.rail-group-block.is-dragging')).toHaveCount(1);
		await setColorScheme(page, 'light');
		await maybeCapture(page, 'desktop-1440-light-drag-indicator.png');
		await setColorScheme(page, 'dark');
		await maybeCapture(page, 'desktop-1440-dark-drag-indicator.png');

		// Complete the drop of Gamma before Alpha.
		await page.evaluate(() => {
			const blocks = Array.from(document.querySelectorAll<HTMLElement>('.rail-group-block'));
			const alphaBlock = blocks.find((b) => b.textContent?.includes('Alpha'));
			const gammaHead = blocks
				.find((b) => b.textContent?.includes('Gamma'))
				?.querySelector<HTMLElement>('.rail-group-head');
			if (!alphaBlock || !gammaHead) return;
			const rect = alphaBlock.getBoundingClientRect();
			const dt = new DataTransfer();
			const gammaId = gammaHead.closest<HTMLElement>('.rail-group-block')?.dataset.groupId || '';
			dt.setData('application/x-repose-group-id', gammaId);
			alphaBlock.dispatchEvent(
				new DragEvent('drop', {
					bubbles: true,
					cancelable: true,
					clientY: rect.top + 4,
					dataTransfer: dt
				})
			);
			gammaHead.dispatchEvent(new DragEvent('dragend', { bubbles: true }));
		});
		expect(await desktopGroupNames(page)).toEqual(['Gamma', 'Alpha', 'Beta Edited']);

		// 4. Use group menu Move down / Move up on desktop.
		const gammaHead = page.locator('.rail-group-head', { hasText: 'Gamma' });
		await gammaHead.hover();
		await gammaHead.getByRole('button', { name: 'Gamma actions' }).click();
		await expect(page.getByRole('menuitem', { name: 'Move up' })).toHaveCount(0);
		await expect(page.getByRole('menuitem', { name: 'Move down' })).toBeVisible();
		await setColorScheme(page, 'light');
		await maybeCapture(page, 'desktop-1440-light-group-menu.png');
		await setColorScheme(page, 'dark');
		await maybeCapture(page, 'desktop-1440-dark-group-menu.png');
		await page.getByRole('menuitem', { name: 'Move down' }).click();
		expect(await desktopGroupNames(page)).toEqual(['Alpha', 'Gamma', 'Beta Edited']);

		// Move Gamma back up using Move up.
		await gammaHead.hover();
		await gammaHead.getByRole('button', { name: 'Gamma actions' }).click();
		await expect(page.getByRole('menuitem', { name: 'Move up' })).toBeVisible();
		await expect(page.getByRole('menuitem', { name: 'Move down' })).toBeVisible();
		await page.getByRole('menuitem', { name: 'Move up' }).click();
		expect(await desktopGroupNames(page)).toEqual(['Gamma', 'Alpha', 'Beta Edited']);

		// 5. Thread drag-into-group still works without colliding with group drag!
		await page.evaluate(() => {
			const threadEl = Array.from(document.querySelectorAll<HTMLElement>('.rail-thread')).find((el) =>
				el.textContent?.includes('Fix payment webhook')
			);
			const alphaBlock = Array.from(document.querySelectorAll<HTMLElement>('.rail-group-block')).find(
				(b) => b.textContent?.includes('Alpha')
			);
			if (!threadEl || !alphaBlock) throw new Error('missing thread or Alpha block');
			const dt = new DataTransfer();
			threadEl.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: dt }));
			alphaBlock.dispatchEvent(new DragEvent('dragover', { bubbles: true, cancelable: true, dataTransfer: dt }));
			alphaBlock.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: dt }));
			threadEl.dispatchEvent(new DragEvent('dragend', { bubbles: true }));
		});
		const alphaBlock = page.locator('.rail-group-block', { hasText: 'Alpha' });
		await expect(alphaBlock.locator('.rail-thread-title', { hasText: 'Fix payment webhook' })).toBeVisible();
		// Dropping a thread into Alpha STILL does not move Alpha ahead of Gamma!
		expect(await desktopGroupNames(page)).toEqual(['Gamma', 'Alpha', 'Beta Edited']);

		// Wait briefly for debounced workspace-state PUT and reload -> order persists!
		await page.waitForTimeout(500);
		await page.reload();
		await expect(page.locator('.rail-groups .rail-group-name').first()).toBeVisible();
		expect(await desktopGroupNames(page)).toEqual(['Gamma', 'Alpha', 'Beta Edited']);

		// Visual health audit in both light and dark modes.
		await setColorScheme(page, 'light');
		expect(await auditWorkspaceVisualHealth(page), 'desktop light visual audit').toEqual([]);
		await setColorScheme(page, 'dark');
		expect(await auditWorkspaceVisualHealth(page), 'desktop dark visual audit').toEqual([]);
	});

	test('mobile 390x844: creation order stays stable and Move up / Move down in group sheet reorders & persists across reload', async ({
		page
	}) => {
		await page.setViewportSize({ width: 390, height: 844 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-one`);
		await expect(page.getByRole('button', { name: 'Back to Workspace inbox' })).toBeVisible();
		await page.getByRole('button', { name: 'Back to Workspace inbox' }).click();
		await expect(page.getByRole('heading', { name: 'Workspace' })).toBeVisible();

		// Switch mobile inbox to Groups mode via TopHeader More actions sheet.
		await page.getByRole('button', { name: 'More actions' }).click();
		await page.getByRole('button', { name: 'Groups', exact: true }).click();
		await expect(page.getByRole('button', { name: 'New group', exact: true })).toBeVisible();

		for (const name of ['Alpha', 'Beta', 'Gamma']) {
			await page.getByRole('button', { name: 'New group', exact: true }).click();
			const input = page.getByLabel('New group name');
			await input.fill(name);
			await input.press('Enter');
			await expect(page.locator('.mob-machine-slug', { hasText: name })).toBeVisible();
		}
		expect(await mobileGroupNames(page)).toEqual(['Alpha', 'Beta', 'Gamma']);

		// Open Beta action sheet -> both Move up and Move down are visible with >= 44px touch targets.
		await page.getByRole('button', { name: 'Group actions for Beta' }).click();
		const moveUpBtn = page.getByRole('button', { name: 'Move up', exact: true });
		const moveDownBtn = page.getByRole('button', { name: 'Move down', exact: true });
		await expect(moveUpBtn).toBeVisible();
		await expect(moveDownBtn).toBeVisible();
		const upBox = await moveUpBtn.boundingBox();
		const downBox = await moveDownBtn.boundingBox();
		expect(upBox?.height ?? 0).toBeGreaterThanOrEqual(44);
		expect(downBox?.height ?? 0).toBeGreaterThanOrEqual(44);

		await setColorScheme(page, 'light');
		await maybeCapture(page, 'mobile-390-light-group-sheet.png');
		await setColorScheme(page, 'dark');
		await maybeCapture(page, 'mobile-390-dark-group-sheet.png');

		// Tap Move up -> Beta moves above Alpha.
		await moveUpBtn.click();
		expect(await mobileGroupNames(page)).toEqual(['Beta', 'Alpha', 'Gamma']);

		// Tap Gamma actions -> Move up visible, Move down hidden; tap Move up -> [Beta, Gamma, Alpha].
		await page.getByRole('button', { name: 'Group actions for Gamma' }).click();
		await expect(page.getByRole('button', { name: 'Move up', exact: true })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Move down', exact: true })).toHaveCount(0);
		await page.getByRole('button', { name: 'Move up', exact: true }).click();
		expect(await mobileGroupNames(page)).toEqual(['Beta', 'Gamma', 'Alpha']);

		// Persist across reload.
		await page.waitForTimeout(500);
		await page.reload();
		const backBtn = page.getByRole('button', { name: 'Back to Workspace inbox' });
		if (await backBtn.isVisible({ timeout: 2000 }).catch(() => false)) {
			await backBtn.click();
		}
		await expect(page.locator('.mob-machine-slug').first()).toBeVisible();
		expect(await mobileGroupNames(page)).toEqual(['Beta', 'Gamma', 'Alpha']);

		await setColorScheme(page, 'light');
		expect(await auditWorkspaceVisualHealth(page), 'mobile light visual audit').toEqual([]);
		await setColorScheme(page, 'dark');
		expect(await auditWorkspaceVisualHealth(page), 'mobile dark visual audit').toEqual([]);
	});
});
