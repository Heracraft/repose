// End-to-end verification of Workspace shallow routing across mobile (390x844)
// and desktop (1440x900) surfaces using real browser Back / Forward navigation.
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');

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
			id: '01970000-0000-7000-8000-000000000010',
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

	const threadA = {
		id: 'th-alpha',
		machine: 'kanali',
		title: 'Alpha routing thread',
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
				id: 'turn-a1',
				index: 0,
				prompt: 'Open design notes',
				created_at: now,
				steps: [],
				assistant_md: 'See [design-notes.md](file:///home/dev/kanali/design-notes.md) for details.',
				streaming: false,
				edited_files: [],
				context_tokens: 1200,
				output_tokens: 80
			}
		],
		queue: [],
		pending_approvals: []
	};

	const threadB = {
		id: 'th-beta',
		machine: 'kanali',
		title: 'Beta follow-up thread',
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
		created_at: now,
		updated_at: new Date(Date.now() - 60_000).toISOString(),
		turns: [
			{
				id: 'turn-b1',
				index: 0,
				prompt: 'Check beta thread',
				created_at: now,
				steps: [],
				assistant_md: 'Beta thread body with [design-notes.md](file:///home/dev/kanali/design-notes.md).',
				streaming: false,
				edited_files: [],
				context_tokens: 900,
				output_tokens: 60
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
		if (pathname === `/v1/projects/${projects[0].id}` && req.method === 'GET') {
			sendJSON(req, res, 200, projects[0]);
			return;
		}
		const govMatch = pathname.match(
			/^\/v1\/projects\/([^/]+)\/(connectors|grants|questions|webhooks|triggers|trigger-runs|snapshots)$/
		);
		if (govMatch && req.method === 'GET') {
			if (govMatch[2] === 'snapshots') {
				sendJSON(req, res, 200, [
					{ id: 'snap-1', label: 'clean-checkpoint', created_at: now, size_bytes: 256 * 1024 * 1024 }
				]);
				return;
			}
			sendJSON(req, res, 200, govMatch[2] === 'questions' ? { questions: [] } : []);
			return;
		}
		if (pathname === `/v1/projects/${projects[0].id}/workspace/stream-ticket` && req.method === 'POST') {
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
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.15.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: [threadA, threadB] });
				return;
			}
			if (sub === 'threads/th-alpha' || sub === 'machines/kanali/threads/th-alpha') {
				sendJSON(req, res, 200, { thread: threadA });
				return;
			}
			if (sub === 'threads/th-beta' || sub === 'machines/kanali/threads/th-beta') {
				sendJSON(req, res, 200, { thread: threadB });
				return;
			}
			if (sub === 'fs') {
				const md = '# Design Notes\n\nShallow routing keeps mobile Back inside Workspace.\n';
				sendJSON(req, res, 200, {
					kind: 'markdown',
					path: '/home/dev/kanali/design-notes.md',
					display_path: '~/kanali/design-notes.md',
					name: 'design-notes.md',
					size_bytes: Buffer.byteLength(md),
					mime: 'text/markdown',
					content: md,
					breadcrumbs: [
						{ name: '~', path: '/home/dev' },
						{ name: 'kanali', path: '/home/dev/kanali' },
						{ name: 'design-notes.md', path: '/home/dev/kanali/design-notes.md' }
					]
				});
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

test.describe('Workspace shallow routing (mobile & desktop Back/Forward)', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness.close();
	});

	test('mobile 390x844: Back closes file preview, closes Machine subviews/panel, closes action sheet, and returns to Inbox instead of exiting Workspace', async ({
		page
	}) => {
		await page.setViewportSize({ width: 390, height: 844 });
		await signIn(page, harness.webURL);

		// Navigate into Workspace from /projects so exiting Workspace would return to /projects
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-alpha`);
		await expect(page.getByRole('heading', { name: 'Alpha routing thread' })).toBeVisible();

		// 1. Tap Back to Workspace inbox -> tap Beta follow-up thread -> open file preview
		await page.getByRole('button', { name: 'Back to Workspace inbox' }).click();
		await expect(page.getByRole('heading', { name: 'Workspace' })).toBeVisible();

		await page.getByText('Beta follow-up thread').first().click();
		await expect(page.getByRole('heading', { name: 'Beta follow-up thread' })).toBeVisible();

		// Open file preview by clicking the markdown file link
		await page.getByRole('button', { name: 'design-notes.md' }).click();
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toBeVisible();

		// Privacy invariant: file path never leaks into URL query string
		expect(page.url()).not.toContain('design-notes');
		expect(page.url()).not.toContain('inspector=file');

		// Browser Back gesture #1 -> closes file preview, stays in Beta thread inside Workspace
		await page.goBack();
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toHaveCount(0);
		await expect(page.getByRole('heading', { name: 'Beta follow-up thread' })).toBeVisible();
		expect(page.url()).toContain('/workspace/kanali');

		// 2. Open Machine inspector -> switch to Access (sibling replace) -> open Snapshots (push)
		await page.getByRole('button', { name: /Open machine/i }).click();
		const inspector = page.locator('section.mi-root');
		await expect(inspector).toBeVisible();

		await page.locator('header.mob-header--detail').getByRole('tab', { name: 'Access' }).click();
		await expect(page.getByRole('heading', { name: 'Connectors' })).toBeVisible();

		// Switch back to Overview and open Snapshots via machine actions menu
		await page.locator('header.mob-header--detail').getByRole('tab', { name: 'Overview' }).click();
		await inspector.getByRole('button', { name: 'Machine actions' }).click();
		await inspector.getByRole('menuitem', { name: /Snapshots/ }).click();
		await expect(page.getByRole('heading', { name: 'Snapshots', exact: true })).toBeVisible();

		// Browser Back -> Snapshots returns to Machine Overview
		await page.goBack();
		await expect(page.locator('header.mob-header--detail').getByRole('tab', { name: 'Overview' })).toBeVisible();

		// Browser Back -> Machine closes back to Beta thread
		await page.goBack();
		await expect(inspector).toHaveCount(0);
		await expect(page.getByRole('heading', { name: 'Beta follow-up thread' })).toBeVisible();

		// 3. Open mobile More actions sheet -> Browser Back dismisses sheet without leaving thread
		await page.getByRole('button', { name: 'More actions' }).click();
		await expect(page.getByRole('menu', { name: 'Workspace actions' })).toBeVisible();
		await page.goBack();
		await expect(page.getByRole('menu', { name: 'Workspace actions' })).toHaveCount(0);
		await expect(page.getByRole('heading', { name: 'Beta follow-up thread' })).toBeVisible();

		// 4. Open file preview -> close with in-app "← Chat" -> Browser Back goes to Inbox (never reopens file!)
		await page.getByRole('button', { name: 'design-notes.md' }).click();
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toBeVisible();
		await page.getByRole('button', { name: 'Return to chat' }).click();
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toHaveCount(0);
		// Wait briefly for programmatic history.back() popstate to settle
		await page.waitForTimeout(80);

		await page.goBack();
		await expect(page.getByRole('heading', { name: 'Workspace' })).toBeVisible();
		expect(page.url()).toContain('/workspace/kanali');

		// 5. Browser Forward returns to Beta thread
		await page.goForward();
		await expect(page.getByRole('heading', { name: 'Beta follow-up thread' })).toBeVisible();
	});

	test('desktop 1440x900: Back/Forward navigates threads, closes file inspector/full-width, and dismisses Command Palette', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-alpha`);
		await expect(page.getByText('See design-notes.md for details.')).toBeVisible();

		// Switch Alpha -> Beta
		await page.locator('.rail-thread', { hasText: 'Beta follow-up thread' }).click();
		await expect(page.getByText('Beta thread body with design-notes.md.')).toBeVisible();

		// Open File Inspector -> Expand Full-Width -> Back (split) -> Back (closed)
		await page.getByRole('button', { name: 'design-notes.md' }).click();
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toBeVisible();
		expect(page.url()).not.toContain('design-notes');

		await page.getByRole('button', { name: 'Expand full width' }).click();
		await expect(page.locator('aside.ws-inspector.is-full')).toBeVisible();

		await page.goBack();
		await expect(page.locator('aside.ws-inspector.is-full')).toHaveCount(0);
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toBeVisible();

		await page.goBack();
		await expect(page.getByRole('heading', { name: 'Design Notes' })).toHaveCount(0);

		// Open Command Palette (Ctrl+K) -> Back closes palette without leaving Beta thread
		await page.keyboard.press('Control+k');
		const palette = page.locator('[role="dialog"]', { hasText: /Threads|Actions/ }).first();
		await expect(palette).toBeVisible();

		await page.goBack();
		await expect(palette).toHaveCount(0);
		await expect(page.getByText('Beta thread body with design-notes.md.')).toBeVisible();

		// Back navigates from Beta -> Alpha, Forward navigates Alpha -> Beta
		await page.goBack();
		await expect(page.getByText('See design-notes.md for details.')).toBeVisible();

		await page.goForward();
		await expect(page.getByText('Beta thread body with design-notes.md.')).toBeVisible();
	});
});
