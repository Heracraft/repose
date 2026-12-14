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
		if (exited) throw new Error(`web server exited early with code ${exitCode}`);
		try {
			const res = await fetch(url);
			if (res.ok) return;
		} catch {
			// wait for startup
		}
		await new Promise((r) => setTimeout(r, 100));
	}
	throw new Error(`timed out waiting for ${url}`);
}

interface RepoRecord {
	name: string;
	owner: string;
	repo: string;
	private: boolean;
	push: boolean;
	connector: string;
}

async function startHarness() {
	const logtoEndpoint = process.env.PUBLIC_LOGTO_ENDPOINT;
	if (!logtoEndpoint) {
		throw new Error('PUBLIC_LOGTO_ENDPOINT is required');
	}
	const webPort = await freePort();
	const apiPort = await freePort();
	const webURL = `http://127.0.0.1:${webPort}`;

	let connected = true;
	const repos: RepoRecord[] = [
		{ name: 'heracraft/repose-internal', owner: 'heracraft', repo: 'repose-internal', private: true, push: true, connector: 'gh-heracraft' },
		{ name: 'heracraft/repose', owner: 'heracraft', repo: 'repose', private: false, push: true, connector: 'gh-heracraft' },
		{ name: 'acme/payments-api', owner: 'acme', repo: 'payments-api', private: true, push: true, connector: 'gh-heracraft' },
		{ name: 'acme/docs-archive', owner: 'acme', repo: 'docs-archive', private: false, push: false, connector: 'gh-heracraft' }
	];
	for (let i = 1; i <= 116; i++) {
		const pad = String(i).padStart(3, '0');
		repos.push({
			name: `acme/service-${pad}`,
			owner: 'acme',
			repo: `service-${pad}`,
			private: i % 2 === 0,
			push: true,
			connector: 'gh-heracraft'
		});
	}

	const createdBodies: Record<string, unknown>[] = [];
	const projects: Array<Record<string, unknown>> = [
		{
			id: '01970000-0000-7000-8000-000000000001',
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			class: 'small',
			volume_bytes: 40 * 1024 ** 3,
			disk_used_bytes: 8 * 1024 ** 3,
			mem_used_bytes: 1024 ** 3,
			keep_awake: false,
			created_at: new Date().toISOString(),
			updated_at: new Date().toISOString()
		}
	];

	const sendJSON = (req: IncomingMessage, res: ServerResponse, status: number, body: unknown) => {
		const origin = req.headers.origin;
		res.writeHead(status, {
			'Content-Type': 'application/json',
			...(origin
				? {
						'Access-Control-Allow-Origin': origin,
						'Access-Control-Allow-Credentials': 'true',
						Vary: 'Origin'
					}
				: {})
		});
		res.end(JSON.stringify(body));
	};

	const readBody = (req: IncomingMessage): Promise<string> =>
		new Promise((resolve) => {
			let data = '';
			req.on('data', (chunk) => (data += chunk));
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

		if (req.method === 'GET' && pathname === '/v1/me') {
			sendJSON(req, res, 200, {
				id: 'user-1',
				handle: 'heracraft',
				email: 'owner@repose.run',
				billing: { plan: 'pro', status: 'active' },
				limits: { projects: 20, hosts: 10, memory_gb: 32, disk_gb: 200 }
			});
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/billing') {
			sendJSON(req, res, 200, {
				billing: { plan: 'pro', status: 'active' },
				plans: [],
				usage: { running_gb: 4, memory_gb: 32, disk_allocated_gb: 40, disk_gb: 200, egress_gb: 1, egress_included_gb: 1000, overage_cents: 0, projects: projects.length }
			});
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/hosts') {
			sendJSON(req, res, 200, []);
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/questions') {
			sendJSON(req, res, 200, { questions: [] });
			return;
		}
		if (req.method === 'GET' && /^\/v1\/projects\/[^/]+\/questions$/.test(pathname)) {
			sendJSON(req, res, 200, { questions: [] });
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/projects/destroyed') {
			sendJSON(req, res, 200, []);
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/projects') {
			sendJSON(req, res, 200, projects);
			return;
		}
		if (req.method === 'POST' && pathname === '/v1/projects') {
			const raw = await readBody(req);
			const body = JSON.parse(raw || '{}') as Record<string, unknown>;
			createdBodies.push(body);
			const slug = String(body.name || 'new-machine').toLowerCase();
			const created = {
				id: `01970000-0000-7000-8000-0000000000${projects.length + 10}`,
				slug,
				name: String(body.name || slug),
				remote_url: body.remote_url ?? null,
				clone_repository: body.clone ? String(body.remote_url || '').replace(/^github\.com\//, '') : null,
				checkout: slug,
				state: 'creating',
				class: String(body.class || 'small'),
				volume_bytes: 40 * 1024 ** 3,
				keep_awake: false,
				created_at: new Date().toISOString(),
				updated_at: new Date().toISOString()
			};
			projects.push(created);
			sendJSON(req, res, 201, created);
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/connectors/github/repos') {
			const q = (parsed.searchParams.get('q') || '').trim().toLowerCase();
			const page = Math.max(1, Number(parsed.searchParams.get('page') || '1'));
			const perPage = Math.min(100, Math.max(1, Number(parsed.searchParams.get('per_page') || '50')));
			const refresh = parsed.searchParams.get('refresh') === '1';

			if (refresh && !repos.some((r) => r.name === 'heracraft/brand-new-repo')) {
				repos.unshift({
					name: 'heracraft/brand-new-repo',
					owner: 'heracraft',
					repo: 'brand-new-repo',
					private: true,
					push: true,
					connector: 'gh-heracraft'
				});
			}

			if (!connected) {
				sendJSON(req, res, 200, {
					connected: false,
					automatic: true,
					mode: 'login',
					accounts: [],
					repositories: [],
					total: 0,
					page,
					per_page: perPage,
					has_more: false
				});
				return;
			}

			const filtered = q ? repos.filter((r) => r.name.toLowerCase().includes(q)) : repos;
			const start = (page - 1) * perPage;
			const slice = filtered.slice(start, start + perPage);
			sendJSON(req, res, 200, {
				connected: true,
				automatic: true,
				mode: 'app',
				accounts: ['heracraft', 'acme'],
				repositories: slice,
				total: filtered.length,
				page,
				per_page: perPage,
				has_more: start + slice.length < filtered.length,
				refreshed: refresh
			});
			return;
		}
		if (req.method === 'POST' && pathname.endsWith('/workspace/stream-ticket')) {
			sendJSON(req, res, 200, {
				ok: true,
				events_path: '/v1/workspace/stream/events',
				pty_path: '/v1/workspace/stream/pty',
				expires_at: new Date(Date.now() + 300_000).toISOString()
			});
			return;
		}
		if (req.method === 'GET' && pathname === '/v1/workspace/stream/events') {
			res.writeHead(200, {
				'Content-Type': 'text/event-stream',
				'Cache-Control': 'no-cache',
				Connection: 'keep-alive',
				...(origin
					? {
							'Access-Control-Allow-Origin': origin,
							'Access-Control-Allow-Credentials': 'true'
						}
					: {})
			});
			res.write(': ok\n\n');
			return;
		}
		const wsMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/(.*)$/);
		if (wsMatch) {
			const sub = wsMatch[2];
			if (sub === 'threads') sendJSON(req, res, 200, { threads: [] });
			else if (sub === 'agents') sendJSON(req, res, 200, { agents: [{ kind: 'claude', label: 'Claude', installed: true, default_model: 'claude-sonnet-4-6', models: [{ id: 'claude-sonnet-4-6', label: 'Sonnet 4.6' }] }] });
			else if (sub.startsWith('git')) sendJSON(req, res, 200, { repo_path: '/home/dev/kanali', active_worktree: '/home/dev/kanali', branch: 'main', files: [], worktrees: [] });
			else if (sub === 'ports') sendJSON(req, res, 200, { ports: [] });
			else if (sub === 'terminals') sendJSON(req, res, 200, { windows: [] });
			else if (sub === 'commands') sendJSON(req, res, 200, { commands: [] });
			else if (sub === 'preferences') sendJSON(req, res, 200, { notify_when_away: true });
			else sendJSON(req, res, 200, { ok: true });
			return;
		}
		sendJSON(req, res, 200, []);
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
		projects,
		createdBodies,
		setConnected(v: boolean) {
			connected = v;
		},
		async close() {
			try {
				if (webChild.pid) process.kill(-webChild.pid, 'SIGTERM');
			} catch {
				// already stopped
			}
			apiServer.closeAllConnections();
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

test.describe('GitHub repo picker pagination, refresh, and Workspace create flow (I-2334)', () => {
	test.setTimeout(60_000);

	test('paginates >100 repos, refreshes new repos, auto-suggests slug, clones on start, and blocks premature Enter while booting', async ({
		page
	}) => {
		const h = await startHarness();
		try {
			await page.setViewportSize({ width: 1440, height: 900 });
			await signIn(page, h.webURL);
			await page.goto(`${h.webURL}/workspace`);

			// Open New machine modal from left rail.
			const newBtn = page.getByRole('button', { name: /New machine/i });
			await expect(newBtn).toBeVisible();
			await newBtn.click();

			const dialog = page.getByRole('dialog', { name: 'New machine' });
			await expect(dialog).toBeVisible();
			await expect(dialog.getByRole('option')).toHaveCount(50);

			// Pagination: Load more fetches page 2 (100 options).
			await dialog.getByRole('button', { name: 'Load more' }).click();
			await expect(dialog.getByRole('option')).toHaveCount(100);

			// Refresh fetches a brand-new repo created after setup.
			await dialog.getByRole('button', { name: 'Refresh GitHub repositories' }).click();
			await expect(dialog.getByRole('option', { name: /brand-new-repo/i })).toBeVisible();

			// Picking the repository auto-suggests the machine slug.
			await dialog.getByRole('option', { name: /brand-new-repo/i }).click();
			await expect(dialog.getByTestId('ws-selected-repo')).toContainText('heracraft/brand-new-repo');
			await expect(dialog.getByLabel('Name')).toHaveValue('brand-new-repo');

			// Submitting creates with clone: true and normalized remote_url.
			await dialog.getByRole('button', { name: 'Create machine' }).click();
			await expect(dialog).toBeHidden();
			expect(h.createdBodies).toHaveLength(1);
			expect(h.createdBodies[0]).toMatchObject({
				name: 'brand-new-repo',
				class: 'small',
				remote_url: 'github.com/heracraft/brand-new-repo',
				clone: true
			});

			// Transitional banner is visible while creating; pressing Enter or Cmd+Enter keeps draft intact.
			const bootingBanner = page.locator('.rest-banner--waking[aria-busy="true"]');
			await expect(bootingBanner).toBeVisible();
			const composer = page.locator('textarea.composer-input');
			await composer.fill('!git status');
			await composer.press('Enter');
			await expect(composer).toHaveValue('!git status');
			await composer.press('Control+Enter');
			await expect(composer).toHaveValue('!git status');

			// Simulate machine reaching running state on next fleet poll.
			h.projects[h.projects.length - 1].state = 'running';
			await expect(bootingBanner).toBeHidden({ timeout: 10_000 });

			// Verify unconnected state shows Connect GitHub CTA + public URL paste fallback.
			h.setConnected(false);
			await newBtn.click();
			await expect(dialog).toBeVisible();
			await expect(dialog.getByTestId('ws-github-connect-cta')).toBeVisible();
			await dialog.locator('#nm-repo').fill('https://github.com/sveltejs/svelte');
			await expect(dialog.getByTestId('ws-use-custom-repo')).toContainText('sveltejs/svelte');
			await expect(dialog.getByLabel('Name')).toHaveValue('svelte');
		} finally {
			await h.close();
		}
	});
});
