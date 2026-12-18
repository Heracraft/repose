// End-to-end verification of quiet healthy machine chrome and flattened
// MachineInspector single-row header on desktop (1440x900) and mobile (390x844).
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
			id: '01970000-0000-7000-8000-000000000001',
			slug: 'job',
			name: 'job',
			state: 'running',
			class: 'small',
			volume_bytes: 40 * 1024 ** 3,
			disk_used_bytes: 11 * 1024 ** 3,
			mem_used_bytes: 1 * 1024 ** 3,
			keep_awake: false,
			created_at: now,
			updated_at: now
		},
		{
			id: '01970000-0000-7000-8000-000000000002',
			slug: 'izma',
			name: 'izma',
			state: 'running',
			class: 'large',
			volume_bytes: 60 * 1024 ** 3,
			disk_used_bytes: 19 * 1024 ** 3,
			mem_used_bytes: 2 * 1024 ** 3,
			keep_awake: false,
			created_at: now,
			updated_at: now
		},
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
			resting: { tier: 'frozen' },
			class: 'small',
			volume_bytes: 40 * 1024 ** 3,
			disk_used_bytes: 14 * 1024 ** 3,
			mem_used_bytes: 0,
			keep_awake: false,
			created_at: now,
			updated_at: now
		}
	];

	const byId = new Map(projects.map((p) => [p.id, p]));

	const izmaThread = {
		id: 'th-izma-1',
		machine: 'izma',
		title: 'Staging vs. production changes',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/izma',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		status_line: '',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		created_at: now,
		updated_at: now,
		turns: [],
		queue: [],
		pending_approvals: []
	};

	const kanaliThread = {
		id: 'th-kanali-1',
		machine: 'kanali',
		title: 'Clean Workspace machine chrome',
		agent: 'agy',
		model: 'gemini-4-carbon',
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
		created_at: now,
		updated_at: now,
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'Remove healthy white dots and flatten the Machine inspector header.',
				created_at: now,
				steps: [
					{
						id: 'step-think-1',
						kind: 'think',
						label: 'Thought',
						output: 'Auditing Workspace chrome and subagent fold behavior.',
						status: 'ok',
						duration_ms: 1400
					},
					{
						id: 'step-read-1',
						kind: 'read',
						label: 'Read WorkLogFold.svelte',
						file_path: 'apps/web/src/lib/workspace/components/canvas/WorkLogFold.svelte',
						status: 'ok',
						duration_ms: 120
					},
					{
						id: 'step-sub-1',
						kind: 'subagent',
						label: 'Workspace State Sync Integrator',
						subagent_role: 'self',
						subagent_status: 'ok',
						status: 'ok',
						duration_ms: 8200,
						substeps: [
							{
								id: 'sub-1',
								kind: 'read',
								label: 'Read store.svelte.ts',
								status: 'ok'
							},
							{
								id: 'sub-2',
								kind: 'edit',
								label: 'Edit WorkLogFold.svelte',
								status: 'ok'
							}
						]
					}
				],
				assistant_md:
					'Done. Healthy running machines now stay quiet without status dots, and Machine inspector tabs live directly in the single 48px header.',
				streaming: false,
				edited_files: [],
				context_tokens: 9200,
				output_tokens: 180
			}
		],
		queue: [],
		pending_approvals: []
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

	const apiServer = http.createServer((req, res) => {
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
			if (govMatch[2] === 'snapshots') {
				sendJSON(req, res, 200, [
					{
						id: 'snap-1',
						label: 'before-refactor',
						created_at: now,
						size_bytes: 512 * 1024 * 1024
					}
				]);
				return;
			}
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
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.15.1' });
				return;
			}
			if (sub === 'threads') {
				const list = slug === 'kanali' ? [kanaliThread] : slug === 'izma' ? [izmaThread] : [];
				sendJSON(req, res, 200, { threads: list });
				return;
			}
			if (sub === 'threads/th-kanali-1' || sub === 'machines/kanali/threads/th-kanali-1') {
				sendJSON(req, res, 200, { thread: kanaliThread });
				return;
			}
			if (sub === 'threads/th-izma-1' || sub === 'machines/izma/threads/th-izma-1') {
				sendJSON(req, res, 200, { thread: izmaThread });
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{ kind: 'agy', label: 'Antigravity', installed: true, default_model: 'gemini-4-carbon' },
						{ kind: 'claude', label: 'Claude', installed: true, default_model: 'claude-sonnet-4-6' }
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
		document.documentElement.classList.toggle('dark', s === 'dark');
		document.documentElement.dataset.theme = s;
	}, scheme);
	await page.waitForTimeout(120);
}

async function maybeCapture(page: Page, filename: string): Promise<void> {
	if (!CAPTURE_DIR) return;
	fs.mkdirSync(CAPTURE_DIR, { recursive: true });
	await page.screenshot({ path: path.join(CAPTURE_DIR, filename) });
}

test.describe('Workspace clean chrome & flattened MachineInspector', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness.close();
	});

	test('desktop 1440x900 (dark & light): zero healthy white dots, single 48px MachineInspector header, no duplicate Running', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-kanali-1`);

		await expect(page.getByText('Clean Workspace machine chrome').first()).toBeVisible();

		// Subagent duplication check: no separate SubagentActivityStrip; non-subagent steps collapse while subagent stays visible
		await expect(page.locator('[data-testid="subagent-activity-strip"]')).toHaveCount(0);
		const worklog = page.locator('.worklog').first();
		await expect(worklog).toBeVisible();
		await expect(worklog.locator('.worklog-head')).toContainText('Read WorkLogFold.svelte');
		await expect(worklog.locator('.worklog-card .step-row')).toHaveCount(1);
		await expect(worklog.locator('.worklog-card .step-row.is-subagent')).toContainText(
			'Workspace State Sync Integrator'
		);

		// Expanding the fold reveals all 3 steps; collapsing returns to pinned subagent only
		await worklog.locator('.worklog-head').click();
		await expect(worklog.locator('.worklog-card .step-row')).toHaveCount(3);
		await worklog.locator('.worklog-head').click();
		await expect(worklog.locator('.worklog-card .step-row')).toHaveCount(1);

		// Open Machine inspector on desktop
		const machineBtn = page.getByRole('button', { name: /^Machine/ }).first();
		await machineBtn.click();

		const inspector = page.locator('section.mi-root');
		await expect(inspector).toBeVisible();

		// 1. Zero healthy white dots anywhere in the Workspace
		await expect(page.locator('.ws-dot-ok')).toHaveCount(0);

		// Healthy running machines in LeftRail render no leading glyph; frozen machine still renders Snowflake
		const kanaliHead = page.locator('.rail-machine-head', { hasText: 'kanali' });
		await expect(kanaliHead.locator('.rail-machine-glyph')).toHaveCount(0);
		const stagingHead = page.locator('.rail-machine-head', { hasText: 'staging' });
		await expect(stagingHead.locator('.rail-machine-glyph .rail-ice')).toHaveCount(1);

		// 2. Single 48px header with inline Overview / Access tabs — zero nested .mi-tabs bar
		await expect(inspector.locator('.mi-tabs')).toHaveCount(0);
		const header = inspector.locator('header.mi-header');
		await expect(header).toBeVisible();
		const headerBox = await header.boundingBox();
		expect(headerBox).not.toBeNull();
		expect(Math.round(headerBox!.height)).toBe(48);

		const overviewTab = header.getByRole('tab', { name: 'Overview' });
		const accessTab = header.getByRole('tab', { name: 'Access' });
		await expect(overviewTab).toHaveAttribute('aria-selected', 'true');
		await expect(accessTab).toHaveAttribute('aria-selected', 'false');

		// 3. "Running" appears exactly once inside MachineInspector (never duplicated)
		const runningMatches = await inspector.getByText('Running', { exact: true }).count();
		expect(runningMatches).toBe(1);
		await expect(inspector.locator('.mi-state-name')).toHaveText('kanali');

		// Expand Preferences & details: Notify when away stays, Keep awake toggle is removed (I-2354)
		await inspector.getByRole('button', { name: 'Preferences & details' }).click();
		await expect(inspector.getByRole('switch', { name: 'Notify when away' })).toBeVisible();
		await expect(inspector.getByText(/keep awake/i)).toHaveCount(0);

		for (const scheme of ['dark', 'light'] as const) {
			await setTheme(page, scheme);
			const findings = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(findings).toEqual([]);
			await maybeCapture(page, `desktop-${scheme}-overview.png`);
		}

		// Switch to Access tab inside the same single 48px header
		await setTheme(page, 'dark');
		await accessTab.click();
		await expect(accessTab).toHaveAttribute('aria-selected', 'true');
		await maybeCapture(page, `desktop-dark-access.png`);

		// Switch back to Overview and navigate to secondary view (Snapshots) inside same single 48px header
		await overviewTab.click();
		await inspector.getByRole('button', { name: 'Machine actions' }).click();
		await inspector.getByRole('menuitem', { name: /Snapshots/ }).click();
		await expect(header.locator('.mi-subview-title')).toHaveText('Snapshots');
		await expect(inspector.locator('.mi-subview-bar')).toHaveCount(0);
		const subHeaderBox = await header.boundingBox();
		expect(Math.round(subHeaderBox!.height)).toBe(48);
	});

	test('mobile 390x844 (dark & light): zero healthy white dots and single header on Machine view', async ({
		page
	}) => {
		await page.setViewportSize({ width: 390, height: 844 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-kanali-1`);

		await expect(page.getByText('Clean Workspace machine chrome').first()).toBeVisible();
		await expect(page.locator('.ws-dot-ok')).toHaveCount(0);

		// Go back to Mobile Inbox and verify zero white dots across all machine headers
		await page.getByRole('button', { name: 'Back to Workspace inbox' }).click();
		await expect(page.getByRole('heading', { name: 'Workspace' })).toBeVisible();
		await expect(page.locator('.ws-dot-ok')).toHaveCount(0);

		// System dark mode (no data-theme attribute, like Android Chrome default):
		// html & body must both paint obsidian #08080b so Chrome's edge-to-edge bottom chin stays dark.
		await page.emulateMedia({ colorScheme: 'dark' });
		await page.evaluate(() => {
			delete document.documentElement.dataset.theme;
			document.documentElement.classList.remove('dark', 'light');
		});
		const sysDarkRoots = await page.evaluate(() => ({
			html: getComputedStyle(document.documentElement).backgroundColor,
			body: getComputedStyle(document.body).backgroundColor
		}));
		expect(sysDarkRoots).toEqual({ html: 'rgb(8, 8, 11)', body: 'rgb(8, 8, 11)' });

		for (const scheme of ['dark', 'light'] as const) {
			await setTheme(page, scheme);
			const wantBg = scheme === 'dark' ? 'rgb(8, 8, 11)' : 'rgb(247, 248, 250)';
			const roots = await page.evaluate(() => ({
				html: getComputedStyle(document.documentElement).backgroundColor,
				body: getComputedStyle(document.body).backgroundColor
			}));
			expect(roots).toEqual({ html: wantBg, body: wantBg });
			await maybeCapture(page, `mobile-${scheme}-inbox.png`);
		}

		// Open thread -> Machine view
		await page.getByText('Clean Workspace machine chrome').first().click();
		await page.getByRole('button', { name: /Open machine/i }).click();

		const inspector = page.locator('section.mi-root');
		await expect(inspector).toBeVisible();
		await expect(page.locator('.ws-mob-tabs')).toHaveCount(0);
		await expect(page.locator('.ws-dot-ok')).toHaveCount(0);

		// Overview | Access live directly inside the mobile TopHeader
		const topHeader = page.locator('header.mob-header--detail');
		await expect(topHeader.getByRole('tab', { name: 'Overview' })).toBeVisible();
		await expect(topHeader.getByRole('tab', { name: 'Access' })).toBeVisible();

		// "Running" appears once
		expect(await inspector.getByText('Running', { exact: true }).count()).toBe(1);

		await inspector.getByRole('button', { name: 'Preferences & details' }).click();
		await expect(inspector.getByRole('switch', { name: 'Notify when away' })).toBeVisible();
		await expect(inspector.getByText(/keep awake/i)).toHaveCount(0);

		for (const scheme of ['dark', 'light'] as const) {
			await setTheme(page, scheme);
			const findings = await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' });
			expect(findings).toEqual([]);
			await maybeCapture(page, `mobile-${scheme}-machine.png`);
		}
	});
});
