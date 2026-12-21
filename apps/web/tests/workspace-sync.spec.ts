// Real end-to-end browser verification of hosted Workspace fleet sync,
// transitional state labels, offline/visibility recovery, and zero auto-wake
// (DECISIONS I-2109).
//
// Runs the actual built SvelteKit server (`node build`) against a real Node
// HTTP + real text/event-stream SSE control-plane server and real fake-logto
// OIDC login in real Chromium (no mocked WorkspaceStore or stubbed EventSource).
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');

interface TestProject {
	id: string;
	slug: string;
	name: string;
	state: string;
	class: 'tiny' | 'small' | 'large' | 'xl';
	resting?: { since: string; tier: 'paused' | 'frozen' };
	volume_bytes: number;
	disk_used_bytes: number;
	mem_used_bytes: number;
	keep_awake: boolean;
	created_at: string;
	updated_at: string;
}

interface TestThread {
	id: string;
	machine: string;
	title: string;
	agent: string;
	model: string;
	worktree: string;
	branch: string;
	access_mode: string;
	bucket: string;
	status: string;
	pinned: boolean;
	settled: boolean;
	diff_additions: number;
	diff_deletions: number;
	updated_at: string;
	created_at: string;
	turns: unknown[];
	queue: unknown[];
	pending_approvals: unknown[];
}

interface Harness {
	webURL: string;
	projects: TestProject[];
	threadsByMachine: Record<string, TestThread[]>;
	sseClients: Map<string, Set<ServerResponse>>;
	sseConnectCount: Record<string, number>;
	wokenProjectIds: string[];
	startedProjectIds: string[];
	guestRequestsByProject: Record<string, number>;
	broadcastSSE: (projectId: string, eventType: string, payload: unknown) => void;
	dropAllSSE: () => void;
	close: () => Promise<void>;
}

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

function makeProject(overrides: Partial<TestProject> & Pick<TestProject, 'id' | 'slug'>): TestProject {
	const now = new Date().toISOString();
	return {
		name: overrides.slug,
		state: 'running',
		class: 'xl',
		volume_bytes: 80 * 1024 ** 3,
		disk_used_bytes: 12 * 1024 ** 3,
		mem_used_bytes: 2 * 1024 ** 3,
		keep_awake: false,
		created_at: now,
		updated_at: now,
		...overrides
	};
}

function makeThread(machine: string, id: string, title: string): TestThread {
	const now = new Date().toISOString();
	return {
		id,
		machine,
		title,
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: `/home/dev/${machine}`,
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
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
}

async function startWorkspaceHarness(): Promise<Harness> {
	const logtoEndpoint = process.env.PUBLIC_LOGTO_ENDPOINT;
	if (!logtoEndpoint) {
		throw new Error('PUBLIC_LOGTO_ENDPOINT is required (run through Playwright global-setup)');
	}

	const webPort = await freePort();
	const apiPort = await freePort();
	const webURL = `http://127.0.0.1:${webPort}`;

	const projects: TestProject[] = [
		makeProject({ id: '01970000-0000-7000-8000-000000000001', slug: 'kanali', state: 'running' }),
		makeProject({ id: '01970000-0000-7000-8000-000000000002', slug: 'xl-new', state: 'creating' }),
		makeProject({ id: '01970000-0000-7000-8000-000000000003', slug: 'izma', state: 'stopping' }),
		makeProject({
			id: '01970000-0000-7000-8000-000000000004',
			slug: 'sleepy-paused',
			state: 'running',
			resting: { since: new Date().toISOString(), tier: 'paused' }
		}),
		makeProject({
			id: '01970000-0000-7000-8000-000000000005',
			slug: 'sleepy-frozen',
			state: 'running',
			resting: { since: new Date().toISOString(), tier: 'frozen' }
		}),
		makeProject({
			id: '01970000-0000-7000-8000-000000000006',
			slug: 'cold-stopped',
			state: 'stopped'
		})
	];

	const threadsByMachine: Record<string, TestThread[]> = {
		kanali: [makeThread('kanali', 'th-kanali-1', 'Existing kanali thread')],
		'xl-new': [makeThread('xl-new', 'th-xl-1', 'XL boot verified thread')]
	};

	const sseClients = new Map<string, Set<ServerResponse>>();
	const sseConnectCount: Record<string, number> = {};
	const wokenProjectIds: string[] = [];
	const startedProjectIds: string[] = [];
	const guestRequestsByProject: Record<string, number> = {};

	const sendJSON = (req: IncomingMessage, res: ServerResponse, status: number, body: unknown, extraHeaders?: Record<string, string>) => {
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

		const wakeMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/wake$/);
		if (wakeMatch && req.method === 'POST') {
			wokenProjectIds.push(wakeMatch[1]);
			sendJSON(req, res, 200, { ok: true, state: 'running' });
			return;
		}

		const startMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/start$/);
		if (startMatch && req.method === 'POST') {
			startedProjectIds.push(startMatch[1]);
			sendJSON(req, res, 202, { op_id: 'op-start-1' });
			return;
		}

		const projMatch = pathname.match(/^\/v1\/projects\/([^/]+)$/);
		if (projMatch && req.method === 'GET') {
			const proj = projects.find((p) => p.id === projMatch[1]);
			if (!proj) {
				sendJSON(req, res, 404, { error: { code: 'not_found', message: 'not found' } });
				return;
			}
			sendJSON(req, res, 200, proj);
			return;
		}

		const govMatch = pathname.match(
			/^\/v1\/projects\/([^/]+)\/(connectors|grants|questions|webhooks|triggers|trigger-runs|snapshots)$/
		);
		if (govMatch && req.method === 'GET') {
			const kind = govMatch[2];
			if (kind === 'questions') {
				sendJSON(req, res, 200, { questions: [] });
			} else {
				sendJSON(req, res, 200, []);
			}
			return;
		}

		const ticketMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/stream-ticket$/);
		if (ticketMatch && req.method === 'POST') {
			const pid = ticketMatch[1];
			const proj = projects.find((p) => p.id === pid);
			if (!proj || proj.state !== 'running' || proj.resting) {
				sendJSON(req, res, 409, {
					error: { code: 'machine_not_running', message: 'machine is not running' }
				});
				return;
			}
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
					'Set-Cookie': `repose_ws=${pid}; Path=/v1/workspace/stream; HttpOnly; SameSite=Lax`
				}
			);
			return;
		}

		if (pathname === '/v1/workspace/stream/events' && req.method === 'GET') {
			const pid = parsed.searchParams.get('project_id') || '';
			const proj = projects.find((p) => p.id === pid);
			if (!proj || proj.state !== 'running' || proj.resting) {
				sendJSON(req, res, 409, {
					error: { code: 'machine_not_running', message: 'machine is not running' }
				});
				return;
			}
			sseConnectCount[pid] = (sseConnectCount[pid] ?? 0) + 1;
			res.writeHead(200, {
				'Content-Type': 'text/event-stream',
				'Cache-Control': 'no-cache',
				Connection: 'keep-alive',
				'Access-Control-Allow-Origin': origin || webURL,
				'Access-Control-Allow-Credentials': 'true',
				Vary: 'Origin'
			});
			res.write(': connected\n\n');
			let set = sseClients.get(pid);
			if (!set) {
				set = new Set();
				sseClients.set(pid, set);
			}
			set.add(res);
			req.on('close', () => {
				set?.delete(res);
			});
			return;
		}

		const wsProxyMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/(.*)$/);
		if (wsProxyMatch) {
			const pid = wsProxyMatch[1];
			const sub = wsProxyMatch[2];
			guestRequestsByProject[pid] = (guestRequestsByProject[pid] ?? 0) + 1;
			const proj = projects.find((p) => p.id === pid);
			if (!proj || proj.state !== 'running' || proj.resting) {
				sendJSON(req, res, 409, {
					error: { code: 'machine_not_running', message: 'machine is not running' }
				});
				return;
			}
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.12.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: threadsByMachine[proj.slug] ?? [] });
				return;
			}
			const threadMatch = sub.match(/^threads\/([^/]+)$/);
			if (threadMatch) {
				const found = (threadsByMachine[proj.slug] ?? []).find((t) => t.id === threadMatch[1]);
				if (!found) {
					sendJSON(req, res, 404, { error: 'thread not found', code: 'not_found' });
					return;
				}
				sendJSON(req, res, 200, { thread: found });
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{
							kind: 'claude',
							label: 'Claude',
							installed: true,
							default_model: 'claude-sonnet-4-6',
							models: [{ id: 'claude-sonnet-4-6', label: 'Sonnet 4.6' }]
						}
					]
				});
				return;
			}
			if (sub.startsWith('git')) {
				sendJSON(req, res, 200, {
					repo_path: `/home/dev/${proj.slug}`,
					active_worktree: `/home/dev/${proj.slug}`,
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
				sendJSON(req, res, 200, { notify_when_away: true, notify_channels_configured: true });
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
		projects,
		threadsByMachine,
		sseClients,
		sseConnectCount,
		wokenProjectIds,
		startedProjectIds,
		guestRequestsByProject,
		broadcastSSE(projectId, eventType, payload) {
			const set = sseClients.get(projectId);
			if (!set) return;
			const frame = `event: ${eventType}\ndata: ${JSON.stringify({ type: eventType, payload })}\n\n`;
			for (const client of set) {
				client.write(frame);
			}
		},
		dropAllSSE() {
			for (const set of sseClients.values()) {
				for (const client of set) {
					client.socket?.destroy();
				}
				set.clear();
			}
		},
		async close() {
			for (const set of sseClients.values()) {
				for (const client of set) {
					client.end();
				}
				set.clear();
			}
			try {
				if (webChild.pid) process.kill(-webChild.pid, 'SIGTERM');
			} catch {
				// already exited
			}
			await new Promise<void>((resolve) => apiServer.close(() => resolve()));
		}
	};
}

async function signInOnHarness(page: Page, webURL: string): Promise<void> {
	await page.goto(`${webURL}/`);
	await page
		.getByRole('navigation', { name: 'Site' })
		.getByRole('link', { name: 'Sign in', exact: true })
		.click();
	await page.waitForURL(/\/oidc\/auth/);
	await page.getByRole('button', { name: 'Continue as heracraft' }).click();
	await page.waitForURL(/\/projects/);
}

function railMachineRow(page: Page, slug: string) {
	return page.locator('.rail-machine-group').filter({
		has: page.locator('.rail-machine-name', { hasText: new RegExp(`^${slug}$`) })
	});
}

test.describe('Workspace fleet sync, transitional labels, and offline recovery (I-2109)', () => {
	test.setTimeout(60_000);

	test('tracks creating/starting/stopping transitions live, catches up after offline/visibility without auto-waking, and ignores single-machine guest fleet overwrites', async ({
		page,
		context
	}) => {
		const h = await startWorkspaceHarness();
		try {
			await page.setViewportSize({ width: 1440, height: 900 });
			await signInOnHarness(page, h.webURL);
			await page.goto(`${h.webURL}/workspace/xl-new`);

			// 1. Transitional states render accurately (never mislabelled as "Starting").
			const xlRow = railMachineRow(page, 'xl-new');
			const izmaRow = railMachineRow(page, 'izma');
			await expect(xlRow.locator('.rail-machine-state')).toHaveText('Preparing', { timeout: 10_000 });
			await expect(izmaRow.locator('.rail-machine-state')).toHaveText('Stopping');
			await expect(page.locator('.rest-banner--waking')).toContainText('Preparing xl-new…');

			const shotDir = process.env.CAPTURE_SYNC_SHOTS;
			if (shotDir) {
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-light.png') });
				await page.emulateMedia({ colorScheme: 'dark' });
				await page.evaluate(() => document.documentElement.classList.add('dark'));
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-dark.png') });
				await page.emulateMedia({ colorScheme: 'light' });
				await page.evaluate(() => document.documentElement.classList.remove('dark'));
				await page.waitForTimeout(150);
			}

			// ProjectSwitcher popover also labels stopping/creating accurately.
			await page.locator('button.machine-pill[title="Switch machine"]').click();
			const switcherIzma = page
				.locator('.ps-row')
				.filter({ has: page.locator('.ps-slug', { hasText: /^izma$/ }) });
			await expect(switcherIzma).toContainText('Stopping');
			await page.keyboard.press('Escape');

			// 2. Backend transitions xl-new: creating -> starting -> running, and izma: stopping -> stopped.
			// Adaptive 3s transitional poll must catch up automatically with ZERO reload.
			const xlProj = h.projects.find((p) => p.slug === 'xl-new')!;
			const izmaProj = h.projects.find((p) => p.slug === 'izma')!;
			xlProj.state = 'starting';
			await expect(xlRow.locator('.rail-machine-state')).toHaveText('Starting', { timeout: 8_000 });
			await expect(page.locator('.rest-banner--waking')).toContainText('Starting xl-new…');

			xlProj.state = 'running';
			izmaProj.state = 'stopped';

			// xl-new clears transitional badge, banner disappears, SSE connects, and its thread loads automatically.
			await expect(xlRow.locator('.rail-machine-state')).toHaveCount(0, { timeout: 8_000 });
			await expect(page.locator('.rest-banner--waking')).toHaveCount(0);
			await expect(page.getByText('XL boot verified thread')).toBeVisible({ timeout: 8_000 });
			await expect.poll(() => h.sseConnectCount[xlProj.id] ?? 0, { timeout: 8_000 }).toBeGreaterThanOrEqual(1);

			// izma leaves active transitional state (moves into stopped section / shows Stopped, never Starting).
			await expect(page.locator('.rail-machine-state', { hasText: 'Stopping' })).toHaveCount(0, {
				timeout: 8_000
			});

			// 3. Hosted fleet.updated from single-machine guest SSE must NOT wipe other fleet machines.
			h.broadcastSSE(xlProj.id, 'fleet.updated', {
				machines: [{ slug: 'xl-new', name: 'xl-new', state: 'running', size: 'xl', is_local: true }]
			});
			await page.waitForTimeout(400);
			await expect(railMachineRow(page, 'kanali')).toBeVisible();
			await expect(railMachineRow(page, 'sleepy-paused')).toBeVisible();
			await expect(railMachineRow(page, 'sleepy-frozen')).toBeVisible();

			// 4. Steady-state 20s background poll catches external state change even while SSE is connected to xl-new.
			const connectsBeforeOffline = h.sseConnectCount[xlProj.id] ?? 0;
			izmaProj.state = 'starting';
			await expect(railMachineRow(page, 'izma').locator('.rail-machine-state')).toHaveText(
				'Starting',
				{ timeout: 25_000 }
			);

			await context.setOffline(true);
			h.dropAllSSE();

			// While offline, izma finishes starting on the backend.
			izmaProj.state = 'running';
			// Stay offline long enough for multiple EventSource retry errors.
			await page.waitForTimeout(2_500);

			// Return online and trigger visibilitychange (returning to tab after sleep/away).
			const postReconnectThreads = page.waitForResponse(
				(res) =>
					res.url().includes(`/v1/projects/${xlProj.id}/workspace/threads`) && res.status() === 200,
				{ timeout: 8_000 }
			);
			await context.setOffline(false);
			await page.evaluate(() => {
				Object.defineProperty(document, 'visibilityState', {
					configurable: true,
					get: () => 'hidden'
				});
				document.dispatchEvent(new Event('visibilitychange'));
				Object.defineProperty(document, 'visibilityState', {
					configurable: true,
					get: () => 'visible'
				});
				document.dispatchEvent(new Event('visibilitychange'));
				window.dispatchEvent(new Event('online'));
			});

			// izma catches up to running (no badge), and xl-new's catch-up fetch + SSE reconnect settle.
			await expect(railMachineRow(page, 'izma').locator('.rail-machine-state')).toHaveCount(0, {
				timeout: 8_000
			});
			await postReconnectThreads;
			await expect
				.poll(() => h.sseConnectCount[xlProj.id] ?? 0, { timeout: 8_000 })
				.toBeGreaterThan(connectsBeforeOffline);
			// Let any back-to-back online/visibility resume GET settle and EventSource finish opening.
			await page.waitForTimeout(300);

			const liveThread = makeThread('xl-new', 'th-xl-live-2', 'Post-reconnect live SSE thread');
			h.threadsByMachine['xl-new'].push(liveThread);
			h.broadcastSSE(xlProj.id, 'thread.updated', liveThread);
			await expect(page.getByText('Post-reconnect live SSE thread')).toBeVisible({ timeout: 8_000 });

			// 5. Mobile inbox view also renders Stopping accurately (never Starting).
			izmaProj.state = 'stopping';
			await page.setViewportSize({ width: 390, height: 844 });
			await page.goto(`${h.webURL}/workspace`);
			const backToInbox = page.getByRole('button', { name: /Back to Workspace inbox/i });
			const inboxTab = page.getByRole('button', { name: /^Inbox/i });
			const inbox = page.getByRole('region', { name: 'Inbox' });
			await expect(inbox.or(backToInbox).or(inboxTab)).toBeVisible({ timeout: 8_000 });
			if (await backToInbox.isVisible().catch(() => false)) {
				await backToInbox.click();
			} else if (await inboxTab.isVisible().catch(() => false)) {
				await inboxTab.click();
			}
			// The phone lists machines, each with its live state, in the picker under the inbox title.
			await page.locator('header.mob-header--inbox').getByRole('heading').getByRole('button').click();
			const mobileIzma = page
				.getByRole('dialog')
				.locator('.mob-scope-item')
				.filter({ has: page.locator('.mob-scope-name', { hasText: /^izma$/ }) });
			await expect(mobileIzma.locator('.mob-scope-state')).toHaveText('Stopping', {
				timeout: 8_000
			});
			await expect(mobileIzma.locator('.ws-arc-spinner')).toBeVisible();
			if (shotDir) {
				await page.screenshot({ path: path.join(shotDir, 'mobile-390-light.png') });
				await page.emulateMedia({ colorScheme: 'dark' });
				await page.evaluate(() => document.documentElement.classList.add('dark'));
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'mobile-390-dark.png') });
			}

			// 6. HARD INVARIANT: syncing/resuming NEVER wakes or boots resting/stopped machines.
			expect(h.wokenProjectIds).toEqual([]);
			expect(h.startedProjectIds).toEqual([]);
			expect(h.guestRequestsByProject['01970000-0000-7000-8000-000000000004'] ?? 0).toBe(0);
			expect(h.guestRequestsByProject['01970000-0000-7000-8000-000000000005'] ?? 0).toBe(0);
			expect(h.guestRequestsByProject['01970000-0000-7000-8000-000000000006'] ?? 0).toBe(0);
		} finally {
			await h.close();
		}
	});
});
