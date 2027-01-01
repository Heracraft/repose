// End-to-end Chromium verification of Workspace thread scroll pinning and turn-anchored restore
// across thread switches, idle drawOlder prepends, light-view stub fetches, and Jump to latest.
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
			// not ready yet
		}
		await new Promise((r) => setTimeout(r, 100));
	}
	throw new Error(`timed out waiting for ${url}`);
}

interface MockTurn {
	id: string;
	index: number;
	prompt: string;
	assistant_md: string;
	steps: unknown[];
	created_at: string;
	streaming: boolean;
	edited_files: string[];
	context_tokens: number;
	output_tokens: number;
	stub?: boolean;
}

function makeTurns(prefix: string, count: number, now: string): MockTurn[] {
	const out: MockTurn[] = [];
	for (let i = 0; i < count; i += 1) {
		out.push({
			id: `${prefix}-turn-${i}`,
			index: i,
			prompt: `User request #${i} for ${prefix}`,
			assistant_md: [
				`### Reply #${i} (${prefix})`,
				'',
				`Paragraph A for turn ${i}: verifying that switching threads keeps the timeline anchored cleanly.`,
				'',
				`Paragraph B for turn ${i}: extra vertical height so every turn spans realistic viewport space.`,
				'',
				`- Item ${i}.1: scroll pinning check`,
				`- Item ${i}.2: prepend anchoring check`,
				`- Item ${i}.3: light view stub fetch check`
			].join('\n'),
			steps: [],
			created_at: now,
			streaming: false,
			edited_files: [],
			context_tokens: 1200 + i * 50,
			output_tokens: 240
		});
	}
	return out;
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
		}
	];
	const byId = new Map(projects.map((p) => [p.id, p]));

	const alphaFullTurns = makeTurns('alpha', 18, now);
	const betaFullTurns = makeTurns('beta', 16, now);
	const shortFullTurns = makeTurns('short', 4, now);

	const makeThreadObj = (id: string, title: string, turns: MockTurn[]) => ({
		id,
		machine: 'kanali',
		title,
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
		updated_at: now,
		turns,
		turn_count: turns.length,
		queue: [],
		pending_approvals: []
	});

	const makeLightThreadObj = (id: string, title: string, turns: MockTurn[], fullTailCount: number) => {
		const stubCutoff = Math.max(0, turns.length - fullTailCount);
		const lightTurns = turns.map((t, i) =>
			i < stubCutoff
				? {
						id: t.id,
						index: t.index,
						prompt: '',
						assistant_md: '',
						steps: [],
						created_at: t.created_at,
						streaming: false,
						edited_files: [],
						context_tokens: 0,
						output_tokens: 0,
						stub: true
					}
				: t
		);
		return {
			...makeThreadObj(id, title, lightTurns),
			light: {
				from: 0,
				total: turns.length,
				stubs: stubCutoff,
				bytes: turns.length * 4096,
				mark: { n: turns.length, h: `mark-${id}` }
			}
		};
	};

	const threadsById = new Map<string, { title: string; turns: MockTurn[]; fullTail: number }>([
		['th-alpha', { title: 'Alpha Long Thread', turns: alphaFullTurns, fullTail: 5 }],
		['th-beta', { title: 'Beta Long Thread', turns: betaFullTurns, fullTail: 5 }],
		['th-short', { title: 'Short Thread', turns: shortFullTurns, fullTail: 4 }]
	]);

	const summaryList = Array.from(threadsById.entries()).map(([id, info]) => {
		const base = makeThreadObj(id, info.title, []);
		return { ...base, turn_count: info.turns.length };
	});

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
			const sub = wsProxyMatch[2];
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.30.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: summaryList });
				return;
			}
			const turnsMatch = sub.match(/^(?:machines\/[^/]+\/)?threads\/([^/]+)\/turns$/);
			if (turnsMatch) {
				const info = threadsById.get(turnsMatch[1]);
				if (info) {
					const from = Math.max(0, Number(parsed.searchParams.get('from') ?? '0'));
					const to = Math.min(info.turns.length, Number(parsed.searchParams.get('to') ?? String(info.turns.length)));
					// Small delay to exercise real async fillStubs!
					setTimeout(() => {
						sendJSON(req, res, 200, {
							from,
							turns: info.turns.slice(from, to),
							total: info.turns.length
						});
					}, 35);
					return;
				}
			}
			const threadMatch = sub.match(/^(?:machines\/[^/]+\/)?threads\/([^/]+)$/);
			if (threadMatch) {
				const id = threadMatch[1];
				const info = threadsById.get(id);
				if (info) {
					const view = parsed.searchParams.get('view');
					const body =
						view === 'light'
							? makeLightThreadObj(id, info.title, info.turns, info.fullTail)
							: makeThreadObj(id, info.title, info.turns);
					sendJSON(req, res, 200, { thread: body });
					return;
				}
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [{ kind: 'claude', label: 'Claude', installed: true, default_model: 'claude-sonnet-4-6' }]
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
			if (sub === 'ports' || sub === 'terminals' || sub === 'commands' || sub === 'goals') {
				const key = sub === 'terminals' ? 'windows' : sub;
				sendJSON(req, res, 200, { [key]: [] });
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

async function getScrollMetrics(page: Page) {
	return page.evaluate(() => {
		const el = document.querySelector<HTMLElement>('.timeline-scroll');
		if (!el) return null;
		const turns = Array.from(el.querySelectorAll<HTMLElement>('[data-turn-id]'));
		const rect = el.getBoundingClientRect();
		const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
		return {
			scrollTop: Math.round(el.scrollTop),
			scrollHeight: Math.round(el.scrollHeight),
			clientHeight: Math.round(el.clientHeight),
			maxScroll: Math.round(maxScroll),
			distFromBottom: Math.round(maxScroll - el.scrollTop),
			drawnCount: turns.length,
			firstTurnId: turns[0]?.dataset.turnId ?? null,
			lastTurnId: turns[turns.length - 1]?.dataset.turnId ?? null,
			containerTop: Math.round(rect.top)
		};
	});
}

test.describe('Workspace thread scroll pinning and restore in Chromium', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness?.close();
	});

	test('rejoining pinned threads stays at the bottom, and scrolled-up threads return to the exact turn', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace`);

		// Wait for Alpha Long Thread to open.
		await expect(page.locator('[data-turn-id="alpha-turn-17"]')).toBeVisible({ timeout: 10_000 });
		// Wait past the 60ms idle drawOlder + 35ms async stub fetch + ResizeObserver settle.
		await page.waitForTimeout(350);

		const alphaInitial = await getScrollMetrics(page);
		expect(alphaInitial).not.toBeNull();
		expect(alphaInitial!.maxScroll).toBeGreaterThan(400);
		expect(alphaInitial!.distFromBottom).toBeLessThanOrEqual(4);

		// Switch to Beta Long Thread, wait for idle drawOlder + stubs -> must stay at bottom!
		await page.getByRole('button', { name: /Beta Long Thread/ }).click();
		await expect(page.locator('[data-turn-id="beta-turn-15"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(350);

		const betaFirst = await getScrollMetrics(page);
		expect(betaFirst!.distFromBottom).toBeLessThanOrEqual(4);

		// Switch to Short Thread (causes scrollTop clamping!), then back to Alpha and Beta:
		// every pinned thread must still land at the bottom, NEVER higher up!
		await page.getByRole('button', { name: /Short Thread/ }).click();
		await expect(page.locator('[data-turn-id="short-turn-3"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(250);

		await page.getByRole('button', { name: /Alpha Long Thread/ }).click();
		await expect(page.locator('[data-turn-id="alpha-turn-17"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(350);
		const alphaReturn = await getScrollMetrics(page);
		expect(alphaReturn!.distFromBottom).toBeLessThanOrEqual(4);

		await page.getByRole('button', { name: /Beta Long Thread/ }).click();
		await expect(page.locator('[data-turn-id="beta-turn-15"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(350);
		const betaReturn = await getScrollMetrics(page);
		expect(betaReturn!.distFromBottom).toBeLessThanOrEqual(4);

		// Now deliberately scroll UP in Beta Long Thread to read an older turn,
		// switch to Alpha, and come back to Beta: must land on the exact same turn!
		const timeline = page.locator('.timeline-scroll');
		const box = await timeline.boundingBox();
		expect(box).not.toBeNull();
		await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
		for (let i = 0; i < 6; i += 1) {
			await page.mouse.wheel(0, -320);
			await page.waitForTimeout(60);
		}
		await page.waitForTimeout(250);

		const beforeLeave = await page.evaluate(() => {
			const el = document.querySelector<HTMLElement>('.timeline-scroll')!;
			const cRect = el.getBoundingClientRect();
			const turns = Array.from(el.querySelectorAll<HTMLElement>('[data-turn-id]'));
			const visible = turns.find((t) => t.getBoundingClientRect().bottom > cRect.top + 1)!;
			return {
				turnId: visible.dataset.turnId!,
				offsetFromTop: Math.round(cRect.top - visible.getBoundingClientRect().top),
				distFromBottom: Math.round(el.scrollHeight - el.clientHeight - el.scrollTop)
			};
		});
		expect(beforeLeave.distFromBottom).toBeGreaterThan(250);

		// Switch to Alpha (must open at bottom!) and back to Beta (must restore exact turn!).
		await page.getByRole('button', { name: /Alpha Long Thread/ }).click();
		await expect(page.locator('[data-turn-id="alpha-turn-17"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(300);
		expect((await getScrollMetrics(page))!.distFromBottom).toBeLessThanOrEqual(4);

		await page.getByRole('button', { name: /Beta Long Thread/ }).click();
		await expect(page.locator(`[data-turn-id="${beforeLeave.turnId}"]`)).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(350);

		const afterReturn = await page.evaluate((turnId) => {
			const el = document.querySelector<HTMLElement>('.timeline-scroll')!;
			const cRect = el.getBoundingClientRect();
			const node = el.querySelector<HTMLElement>(`[data-turn-id="${turnId}"]`);
			return {
				found: Boolean(node),
				offsetFromTop: node ? Math.round(cRect.top - node.getBoundingClientRect().top) : null
			};
		}, beforeLeave.turnId);
		expect(afterReturn.found).toBe(true);
		expect(Math.abs(afterReturn.offsetFromTop! - beforeLeave.offsetFromTop)).toBeLessThanOrEqual(8);

		// Click "Jump to latest" and immediately switch threads mid-animation -> returning must be at bottom!
		const jumpBtn = page.locator('button.jump-pill');
		await expect(jumpBtn).toBeVisible();
		await jumpBtn.click();
		await page.getByRole('button', { name: /Alpha Long Thread/ }).click();
		await expect(page.locator('[data-turn-id="alpha-turn-17"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(150);

		await page.getByRole('button', { name: /Beta Long Thread/ }).click();
		await expect(page.locator('[data-turn-id="beta-turn-15"]')).toBeVisible({ timeout: 10_000 });
		await page.waitForTimeout(350);
		expect((await getScrollMetrics(page))!.distFromBottom).toBeLessThanOrEqual(4);
	});
});
