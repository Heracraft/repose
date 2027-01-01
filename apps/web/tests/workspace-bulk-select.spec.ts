// End-to-end browser and visual audit for Workspace bulk thread selection
// (DECISIONS I-2632) at 1440x900 desktop and 390x844 mobile in dark and light.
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
		if (exited) throw new Error(`web server exited early with code ${exitCode}`);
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

interface BatchCall {
	slug: string;
	action: string;
	thread_ids: string[];
}

interface SuggestCall {
	slug: string;
	active_thread_id?: string;
	candidate_ids: string[];
}

interface Harness {
	webURL: string;
	batchCalls: BatchCall[];
	suggestCalls: SuggestCall[];
	/** Holds the next Suggest done answers until the returned function runs. */
	holdSuggest: () => () => void;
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
	const nowMs = Date.now();
	const day = 24 * 60 * 60 * 1000;
	const iso = (deltaMs: number) => new Date(nowMs - deltaMs).toISOString();

	const projects = [
		{
			id: '01970000-0000-7000-8000-000000000010',
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			class: 'xl',
			volume_bytes: 120 * 1024 ** 3,
			disk_used_bytes: 48 * 1024 ** 3,
			mem_used_bytes: Math.round(2.6 * 1024 ** 3),
			keep_awake: false,
			created_at: iso(10 * day),
			updated_at: iso(0)
		},
		{
			id: '01970000-0000-7000-8000-000000000011',
			slug: 'staging',
			name: 'staging',
			state: 'running',
			resting: { tier: 'frozen', since: iso(2 * day) },
			class: 'small',
			volume_bytes: 40 * 1024 ** 3,
			disk_used_bytes: 14 * 1024 ** 3,
			mem_used_bytes: 0,
			keep_awake: false,
			created_at: iso(10 * day),
			updated_at: iso(2 * day)
		}
	];
	const byId = new Map(projects.map((p) => [p.id, p]));

	const mkThread = (id: string, title: string, overrides: Record<string, unknown> = {}) => ({
		id,
		machine: 'kanali',
		title,
		agent: 'claude',
		model: 'claude-fable-5-2',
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
		turn_count: 2,
		created_at: iso(8 * day),
		updated_at: iso(5 * day),
		turns: [],
		queue: [],
		pending_approvals: [],
		...overrides
	});

	let kanaliThreads = [
		mkThread('thr-active-1', 'Refactor auth session rotation', {
			status: 'working',
			bucket: 'active',
			updated_at: iso(30_000)
		}),
		mkThread('thr-pin-2', 'Local conductor', {
			agent: 'agy',
			pinned: true,
			updated_at: iso(5 * day)
		}),
		mkThread('thr-recent-3', 'Workspace bulk thread triage', {
			agent: 'agy',
			updated_at: iso(20 * 60_000)
		}),
		mkThread('thr-old-4', 'Buy cheapest Mac mini shipped to New England', {
			updated_at: iso(4 * day)
		}),
		mkThread('thr-old-5', 'Overhaul Repose SEO metadata', {
			agent: 'agy',
			updated_at: iso(5 * day)
		}),
		mkThread('thr-old-6', 'Preview ports responsiveness', {
			agent: 'codex',
			updated_at: iso(6 * day)
		}),
		mkThread('thr-old-7', 'Dark mode input background shade', {
			updated_at: iso(7 * day)
		}),
		mkThread('thr-done-8', 'Fix browser view blink on resize', {
			agent: 'agy',
			settled: true,
			bucket: 'settled',
			updated_at: iso(2 * day)
		}),
		mkThread('thr-done-9', 'Trim lessons doc for rewrite', {
			settled: true,
			bucket: 'settled',
			updated_at: iso(4 * day)
		}),
		mkThread('thr-fresh-10', 'Landing hero copy pass', {
			updated_at: iso(1 * day)
		}),
		mkThread('thr-fresh-11', 'Rotate staging TLS certificate', {
			agent: 'codex',
			updated_at: iso(2 * 60 * 60_000)
		})
	];

	const batchCalls: BatchCall[] = [];
	const suggestCalls: SuggestCall[] = [];
	let suggestGate: Promise<void> | null = null;
	const suggestReasons: Record<string, string> = {
		'thr-old-5': 'The metadata PR merged and the last turn says the audit is complete.',
		'thr-fresh-10': 'You approved the copy and nothing is left to change.'
	};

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
				'Access-Control-Allow-Headers': 'Authorization,Content-Type,Accept',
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
		if (pathname === '/v1/workspace/state') {
			sendJSON(req, res, 200, { version: 1, groups: [], updated_at: iso(0) });
			return;
		}
		if (pathname === '/v1/workspace/threads') {
			sendJSON(req, res, 200, { machines: {} });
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
			const sub = wsProxyMatch[2];
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.21.1' });
				return;
			}
			if (sub === 'threads' && req.method === 'GET') {
				sendJSON(req, res, 200, { threads: slug === 'kanali' ? kanaliThreads : [] });
				return;
			}
			if ((sub === 'threads/batch' || sub === `machines/${slug}/threads/batch`) && req.method === 'POST') {
				const raw = await readBody(req);
				const payload = JSON.parse(raw || '{}') as { action?: string; thread_ids?: string[] };
				const ids = Array.isArray(payload.thread_ids) ? payload.thread_ids : [];
				const action = payload.action ?? '';
				batchCalls.push({ slug, action, thread_ids: ids });
				const succeeded: string[] = [];
				for (const id of ids) {
					const found = kanaliThreads.find((t) => t.id === id);
					if (!found) continue;
					succeeded.push(id);
					if (action === 'settle') {
						found.settled = true;
						found.bucket = 'settled';
					} else if (action === 'reopen') {
						found.settled = false;
						found.bucket = found.status === 'working' ? 'active' : 'ready';
					}
				}
				if (action === 'delete') {
					const gone = new Set(succeeded);
					kanaliThreads = kanaliThreads.filter((t) => !gone.has(t.id));
				}
				sendJSON(req, res, 200, { succeeded });
				return;
			}
			if (sub === `machines/${slug}/threads/suggest-done` && req.method === 'POST') {
				const raw = await readBody(req);
				const payload = JSON.parse(raw || '{}') as {
					active_thread_id?: string;
					candidate_ids?: string[];
				};
				const ids = Array.isArray(payload.candidate_ids) ? payload.candidate_ids : [];
				suggestCalls.push({ slug, active_thread_id: payload.active_thread_id, candidate_ids: ids });
				if (suggestGate) await suggestGate;
				const suggestions = ids
					.filter((id) => suggestReasons[id])
					.map((id) => ({ id, reason: suggestReasons[id] }));
				sendJSON(req, res, 200, { suggestions, scanned: ids.length, duration_ms: 1800 });
				return;
			}
			const thMatch = sub.match(/^(?:machines\/[^/]+\/)?threads\/([^/]+)$/);
			if (thMatch && req.method === 'GET') {
				const found = kanaliThreads.find((t) => t.id === thMatch[1]);
				if (found) {
					sendJSON(req, res, 200, { thread: found });
					return;
				}
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{ kind: 'agy', label: 'Antigravity', installed: true, default_model: 'gemini-4-carbon' },
						{ kind: 'claude', label: 'Claude', installed: true, default_model: 'claude-fable-5-2' }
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
		batchCalls,
		suggestCalls,
		holdSuggest: () => {
			let release: () => void = () => {};
			suggestGate = new Promise<void>((resolve) => (release = resolve));
			return () => {
				suggestGate = null;
				release();
			};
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

async function setTheme(page: Page, theme: 'dark' | 'light'): Promise<void> {
	await page.evaluate((t) => {
		localStorage.setItem('hk-theme', t);
		document.documentElement.dataset.theme = t;
		document.documentElement.classList.toggle('dark', t === 'dark');
		document.documentElement.classList.toggle('light', t === 'light');
	}, theme);
	await page.waitForTimeout(120);
}

test('Workspace bulk thread selection passes interactions, batch API, and visual audits across themes and viewports', async ({
	browser
}) => {
	test.setTimeout(180_000);
	const harness = await startHarness();
	if (CAPTURE_DIR) fs.mkdirSync(CAPTURE_DIR, { recursive: true });

	try {
		// Desktop 1440x900 (dark + light)
		const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
		const page = await ctx.newPage();
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali`);
		await page.waitForSelector('.rail-thread', { timeout: 15_000 });
		await page.waitForTimeout(250);

		// Outside Select mode: zero selection strip visible.
		await expect(page.getByTestId('ws-bulk-strip')).toHaveCount(0);

		for (const theme of ['dark', 'light'] as const) {
			await setTheme(page, theme);

			// Enter Select mode via rail options menu.
			await page.getByRole('button', { name: 'View options' }).click();
			await page.getByRole('menuitemcheckbox', { name: 'Select threads' }).click();
			await expect(page.getByTestId('ws-bulk-strip')).toBeVisible();

			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-strip.png`) });
			}

			// Pick opens one menu under the button; the strip stays one row.
			await page.getByTestId('ws-bulk-pick').click();
			await expect(page.getByTestId('ws-context-menu')).toBeVisible();
			await expect(page.getByTestId('ctx-pick-suggest')).toBeVisible();
			await page.waitForTimeout(160);
			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-pick-menu.png`) });
			}
			const auditMenu = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(auditMenu, `desktop ${theme} pick menu visual audit`).toEqual([]);

			// Idle > 3d sweep checks only the 4 old unpinned non-working non-active threads.
			await page.getByTestId('ctx-pick-idle').click();
			await page.waitForTimeout(220);
			await expect(page.getByTestId('ws-bulk-strip')).toContainText('4 selected');
			await expect(page.getByTestId('ws-bulk-bar')).toBeVisible();
			// Selection shows on the row itself: no checkbox anywhere.
			await expect(page.locator('.ws-bulk-check, .ws-bulk-box, input[type="checkbox"]')).toHaveCount(0);
			await expect(page.locator('.rail-thread[aria-pressed="true"]')).toHaveCount(4);

			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-select-idle.png`) });
			}
			const auditSelect = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(auditSelect, `desktop ${theme} select visual audit`).toEqual([]);

			// Open Group popover and capture.
			await page.locator('[data-bulk-action="group"]').click();
			await page.waitForTimeout(180);
			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-group-pop.png`) });
			}
			await page.keyboard.press('Escape');
			await page.waitForTimeout(140);

			// Open Delete ConfirmDialog and capture.
			await page.locator('[data-bulk-action="delete"]').click();
			await expect(page.getByTestId('ws-confirm-delete-threads')).toBeVisible();
			await page.waitForTimeout(180);
			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-delete-dialog.png`) });
			}
			const auditDialog = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(auditDialog, `desktop ${theme} delete dialog visual audit`).toEqual([]);

			// Cancel dialog and exit Select mode with Escape.
			await page.keyboard.press('Escape');
			await expect(page.getByTestId('ws-confirm-delete-threads')).toBeHidden();
			await page.keyboard.press('Escape');
			await expect(page.getByTestId('ws-bulk-strip')).toHaveCount(0);

			// Suggest done: Checking while it waits, then the named rows checked with reasons.
			await page.getByRole('button', { name: 'View options' }).click();
			await page.getByRole('menuitemcheckbox', { name: 'Select threads' }).click();
			const release = harness.holdSuggest();
			await page.getByTestId('ws-bulk-pick').click();
			await page.getByTestId('ctx-pick-suggest').click();
			await expect(page.getByTestId('ws-bulk-pick')).toHaveAttribute('aria-busy', 'true');
			await page.mouse.move(800, 760);
			await page.waitForTimeout(400);
			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-checking.png`) });
			}
			await page.getByTestId('ws-bulk-pick').click();
			await expect(page.getByTestId('ctx-pick-stop')).toBeVisible();
			await page.keyboard.press('Escape');
			await expect(page.getByTestId('ws-context-menu')).toHaveCount(0);
			release();
			await expect(page.locator('[data-testid="ws-bulk-reason"]')).toHaveCount(2);
			await expect(page.locator('.rail-thread[aria-pressed="true"]')).toHaveCount(2);
			const asked = harness.suggestCalls.at(-1)!;
			expect(asked.slug).toBe('kanali');
			expect(asked.candidate_ids).not.toContain('thr-active-1');
			expect(asked.candidate_ids).not.toContain('thr-pin-2');
			expect(asked.candidate_ids).not.toContain('thr-done-8');
			await page.waitForTimeout(200);
			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-reasons.png`) });
			}
			const auditReasons = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(auditReasons, `desktop ${theme} suggest done visual audit`).toEqual([]);
			await page.keyboard.press('Escape');
			await expect(page.getByTestId('ws-bulk-strip')).toHaveCount(0);
			await expect(page.locator('[data-testid="ws-bulk-reason"]')).toHaveCount(0);
		}

		// End-to-end batch Mark done + Undo + Delete via real POST /threads/batch.
		await page.locator('[data-nav-id="thread:kanali:thr-old-4"]').click({ modifiers: ['Control'] });
		await page.locator('[data-nav-id="thread:kanali:thr-old-6"]').click({ modifiers: ['Shift'] });
		await expect(page.getByTestId('ws-bulk-strip')).toContainText('3 selected');

		await page.locator('[data-bulk-action="settle"]').click();
		await expect(page.getByTestId('ws-bulk-strip')).toHaveCount(0);
		expect(harness.batchCalls.at(-1)).toMatchObject({
			slug: 'kanali',
			action: 'settle'
		});
		expect(harness.batchCalls.at(-1)?.thread_ids.sort()).toEqual(['thr-old-4', 'thr-old-5', 'thr-old-6']);

		// Undo toast reopens the 3 threads.
		await page.getByRole('button', { name: 'Undo' }).click();
		await expect.poll(() => harness.batchCalls.at(-1)?.action).toBe('reopen');

		// Enter Select mode, sweep All Done, delete via single ConfirmDialog.
		await page.getByRole('button', { name: 'View options' }).click();
		await page.getByRole('menuitemcheckbox', { name: 'Select threads' }).click();
		await page.getByTestId('ws-bulk-pick').click();
		await page.getByTestId('ctx-pick-done').click();
		await expect(page.getByTestId('ws-bulk-strip')).toContainText('2 selected');
		await page.locator('[data-bulk-action="delete"]').click();
		await page.getByTestId('ws-confirm-delete-threads').getByRole('button', { name: 'Delete' }).click();
		await expect.poll(() => harness.batchCalls.at(-1)?.action).toBe('delete');
		expect(harness.batchCalls.at(-1)?.thread_ids.sort()).toEqual(['thr-done-8', 'thr-done-9']);

		// Drag a selection onto a group: make a group from one thread, then drag two more in.
		await page.locator('[data-nav-id="thread:kanali:thr-old-7"]').click({ modifiers: ['Control'] });
		await page.locator('[data-bulk-action="group"]').click();
		await page.getByRole('menuitem', { name: /New group/ }).click();
		await page.keyboard.press('Enter');
		const groupBlock = page.locator('.rail-group-block').first();
		await expect(groupBlock.locator('.rail-thread')).toHaveCount(1);

		await page.locator('[data-nav-id="thread:kanali:thr-old-4"]').click({ modifiers: ['Control'] });
		await page.locator('[data-nav-id="thread:kanali:thr-old-5"]').click();
		await expect(page.getByTestId('ws-bulk-strip')).toContainText('2 selected');

		const grabbed = (await page.locator('[data-nav-id="thread:kanali:thr-old-4"]').boundingBox())!;
		const head = (await groupBlock.locator('.rail-group-head').boundingBox())!;
		await page.mouse.move(grabbed.x + 40, grabbed.y + grabbed.height / 2);
		await page.mouse.down();
		await page.mouse.move(grabbed.x + 48, grabbed.y + grabbed.height / 2 - 6, { steps: 4 });
		await page.mouse.move(head.x + 60, head.y + head.height / 2, { steps: 8 });
		// The browser sends dragover on the next move inside the header.
		await page.mouse.move(head.x + 72, head.y + head.height / 2, { steps: 3 });
		await expect(groupBlock).toHaveClass(/is-drop-target/);
		await expect(page.getByTestId('ws-bulk-drop-badge')).toHaveText('+2');
		await expect(page.locator('.rail-thread.is-dragging')).toHaveCount(2);
		for (const theme of ['dark', 'light'] as const) {
			await setTheme(page, theme);
			await page.waitForTimeout(200);
			if (CAPTURE_DIR) {
				await page.screenshot({ path: path.join(CAPTURE_DIR, `desktop-1440-${theme}-drag-over-group.png`) });
			}
			const auditDrag = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(auditDrag, `desktop ${theme} drag over group visual audit`).toEqual([]);
		}
		await page.mouse.up();
		await expect(page.getByTestId('ws-bulk-strip')).toHaveCount(0);
		await expect(groupBlock.locator('.rail-thread')).toHaveCount(3);
		await expect(page.locator('.rail-thread.is-dragging')).toHaveCount(0);

		await ctx.close();

		// Mobile 390x844 (dark + light)
		const mCtx = await browser.newContext({
			viewport: { width: 390, height: 844 },
			deviceScaleFactor: 1,
			hasTouch: true,
			isMobile: true
		});
		const mPage = await mCtx.newPage();
		await signIn(mPage, harness.webURL);
		await mPage.goto(`${harness.webURL}/workspace`);
		const backBtn = mPage.getByRole('button', { name: 'Back to Workspace inbox' });
		const scopeBtn = mPage.locator('header.mob-header--inbox button.mob-view-btn');
		await Promise.race([
			backBtn.waitFor({ state: 'visible', timeout: 15_000 }),
			scopeBtn.waitFor({ state: 'visible', timeout: 15_000 })
		]);
		if (await backBtn.isVisible().catch(() => false)) {
			await backBtn.click();
		}
		await scopeBtn.waitFor({ state: 'visible', timeout: 15_000 });
		await mPage.waitForTimeout(250);

		for (const theme of ['dark', 'light'] as const) {
			await setTheme(mPage, theme);
			// /workspace may reopen the last thread after the inbox first shows.
			if (await backBtn.isVisible().catch(() => false)) await backBtn.click();
			await scopeBtn.click();
			await mPage.getByTestId('mob-menu-select').click();
			await expect(mPage.getByTestId('ws-bulk-strip')).toBeVisible();
			await mPage.getByTestId('ws-bulk-pick').click();
			await expect(mPage.getByTestId('ctx-pick-idle')).toBeVisible();
			await mPage.waitForTimeout(160);
			if (CAPTURE_DIR) {
				await mPage.screenshot({ path: path.join(CAPTURE_DIR, `mobile-390-${theme}-pick-menu.png`) });
			}
			await mPage.getByTestId('ctx-pick-idle').click();
			await mPage.waitForTimeout(220);
			await expect(mPage.getByTestId('ws-bulk-bar')).toBeVisible();
			await expect(mPage.locator('.ws-bulk-check, .ws-bulk-box, input[type="checkbox"]')).toHaveCount(0);

			if (CAPTURE_DIR) {
				await mPage.screenshot({ path: path.join(CAPTURE_DIR, `mobile-390-${theme}-select-idle.png`) });
			}
			const auditMobile = await auditWorkspaceVisualHealth(mPage, { rootSelector: '.ws-root' });
			expect(auditMobile, `mobile ${theme} select visual audit`).toEqual([]);

			// Suggest done on a phone: the reason takes the line under the title.
			await mPage.getByTestId('ws-bulk-pick').click();
			await mPage.getByTestId('ctx-pick-clear').click();
			const mRelease = harness.holdSuggest();
			await mPage.getByTestId('ws-bulk-pick').click();
			await mPage.getByTestId('ctx-pick-suggest').click();
			await expect(mPage.getByTestId('ws-bulk-pick')).toHaveAttribute('aria-busy', 'true');
			await mPage.waitForTimeout(400);
			if (CAPTURE_DIR) {
				await mPage.screenshot({ path: path.join(CAPTURE_DIR, `mobile-390-${theme}-checking.png`) });
			}
			mRelease();
			await expect(mPage.locator('[data-testid="ws-bulk-reason"]')).toHaveCount(2);
			await mPage.waitForTimeout(200);
			if (CAPTURE_DIR) {
				await mPage.screenshot({ path: path.join(CAPTURE_DIR, `mobile-390-${theme}-reasons.png`) });
			}
			const auditMobileReasons = await auditWorkspaceVisualHealth(mPage, { rootSelector: '.ws-root' });
			expect(auditMobileReasons, `mobile ${theme} suggest done visual audit`).toEqual([]);

			await mPage.getByRole('button', { name: 'Cancel', exact: true }).click();
			await expect(mPage.getByTestId('ws-bulk-strip')).toHaveCount(0);
		}

		await mCtx.close();
	} finally {
		await harness.close();
	}
});
