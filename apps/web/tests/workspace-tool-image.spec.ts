// End-to-end & visual verification that expanding an image read tool call in
// WorkLogFold renders the guest image inline (with lightbox + clean fallback)
// instead of showing "Showing binary file of type image/png" as code lines.
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import zlib from 'node:zlib';
import { auditWorkspaceVisualHealth } from './helpers/workspaceVisualAudit';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');
const CAPTURE_DIR = process.env.CAPTURE_DIR ?? '';

function crc32(buf: Buffer): number {
	let crc = 0xffffffff;
	for (let i = 0; i < buf.length; i++) {
		crc ^= buf[i];
		for (let bit = 0; bit < 8; bit++) {
			crc = (crc >>> 1) ^ (crc & 1 ? 0xedb88320 : 0);
		}
	}
	return (crc ^ 0xffffffff) >>> 0;
}

function pngChunk(type: string, data: Buffer): Buffer {
	const len = Buffer.alloc(4);
	len.writeUInt32BE(data.length, 0);
	const typeBuf = Buffer.from(type, 'ascii');
	const crcBuf = Buffer.alloc(4);
	crcBuf.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])), 0);
	return Buffer.concat([len, typeBuf, data, crcBuf]);
}

/** Synthesizes a valid crisp PNG preview card (320x180) with clean geometric bars. */
function makeSamplePng(width = 320, height = 180): Buffer {
	const stride = width * 4;
	const raw = Buffer.alloc((stride + 1) * height);
	for (let y = 0; y < height; y++) {
		const rowOffset = y * (stride + 1);
		raw[rowOffset] = 0; // filter None
		for (let x = 0; x < width; x++) {
			const px = rowOffset + 1 + x * 4;
			const isHeader = y < 34;
			const isCard = x >= 24 && x < width - 24 && y >= 52 && y < height - 24;
			const isAccentBar = x >= 40 && x < 148 && y >= 72 && y < 86;
			const isSubBar = x >= 40 && x < 240 && y >= 98 && y < 108;
			const isSubBar2 = x >= 40 && x < 200 && y >= 118 && y < 128;
			let r = 24;
			let g = 26;
			let b = 32;
			if (isHeader) {
				r = 34;
				g = 37;
				b = 46;
			} else if (isAccentBar) {
				r = 96;
				g = 165;
				b = 250;
			} else if (isSubBar || isSubBar2) {
				r = 148;
				g = 163;
				b = 184;
			} else if (isCard) {
				r = 39;
				g = 42;
				b = 52;
			}
			raw[px] = r;
			raw[px + 1] = g;
			raw[px + 2] = b;
			raw[px + 3] = 255;
		}
	}
	const ihdr = Buffer.alloc(13);
	ihdr.writeUInt32BE(width, 0);
	ihdr.writeUInt32BE(height, 4);
	ihdr[8] = 8; // bit depth
	ihdr[9] = 6; // RGBA
	ihdr[10] = 0;
	ihdr[11] = 0;
	ihdr[12] = 0;
	const idat = zlib.deflateSync(raw);
	return Buffer.concat([
		Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
		pngChunk('IHDR', ihdr),
		pngChunk('IDAT', idat),
		pngChunk('IEND', Buffer.alloc(0))
	]);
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
	const samplePng = makeSamplePng();

	const project = {
		id: '01970000-0000-7000-8000-000000000011',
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
	};

	const thread = {
		id: 'th-img-1',
		machine: 'kanali',
		title: 'Inspect dashboard screenshot',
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
				prompt: 'Check the latest dashboard capture and verify the card spacing.',
				created_at: now,
				steps: [
					{
						id: 'step-img-read',
						kind: 'read',
						label: 'Read docs/captures/dashboard.png',
						file_path: 'docs/captures/dashboard.png',
						output: 'Showing binary file of type image/png',
						status: 'ok',
						duration_ms: 85
					},
					{
						id: 'step-missing-img',
						kind: 'read',
						label: 'Read /tmp/deleted-shot.png',
						file_path: '/tmp/deleted-shot.png',
						output: 'Showing binary file of type image/png',
						status: 'ok',
						duration_ms: 40
					}
				],
				assistant_md: 'Checked the capture. The header and card spacing align with the grid.',
				streaming: false,
				edited_files: [],
				context_tokens: 4100,
				output_tokens: 92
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
			...(extraHeaders ?? {})
		};
		res.writeHead(status, headers);
		res.end(JSON.stringify(body));
	};

	const apiServer = http.createServer((req, res) => {
		const url = new URL(req.url ?? '/', `http://127.0.0.1:${apiPort}`);
		const pathname = url.pathname;
		const origin = req.headers.origin;

		if (req.method === 'OPTIONS') {
			res.writeHead(204, {
				'Access-Control-Allow-Origin': origin || webURL,
				'Access-Control-Allow-Credentials': 'true',
				'Access-Control-Allow-Methods': 'GET,POST,PATCH,PUT,DELETE,OPTIONS',
				'Access-Control-Allow-Headers': 'Authorization,Content-Type,Accept,If-None-Match',
				Vary: 'Origin'
			});
			res.end();
			return;
		}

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
			sendJSON(req, res, 200, [project]);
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
		if (pathname === `/v1/projects/${project.id}` && req.method === 'GET') {
			sendJSON(req, res, 200, project);
			return;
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

		const wsMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/(.*)$/);
		if (wsMatch) {
			const sub = wsMatch[2];
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.27.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: [thread] });
				return;
			}
			if (sub === 'threads/th-img-1' || sub === 'machines/kanali/threads/th-img-1') {
				sendJSON(req, res, 200, { thread });
				return;
			}
			if (sub === 'machines/kanali/fs/raw' || sub === 'fs/raw') {
				const requested = url.searchParams.get('path') ?? '';
				if (requested === 'docs/captures/dashboard.png') {
					res.writeHead(200, {
						'Content-Type': 'image/png',
						ETag: '"raw-dashboard-1"',
						...(origin
							? {
									'Access-Control-Allow-Origin': origin,
									'Access-Control-Allow-Credentials': 'true',
									Vary: 'Origin'
								}
							: {})
					});
					res.end(samplePng);
					return;
				}
				sendJSON(req, res, 404, { error: { code: 'not_found', message: 'File not found.' } });
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{ kind: 'agy', label: 'Antigravity', installed: true, default_model: 'gemini-4-carbon' }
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

test.describe('Workspace tool-call inline image preview', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness.close();
	});

	test('desktop 1440x900 & mobile 390x844 (dark & light): renders image inline, opens lightbox, and passes visual audit', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-img-1`);

		await expect(page.getByText('Inspect dashboard screenshot').first()).toBeVisible();

		const worklog = page.locator('.worklog').first();
		await worklog.locator('.worklog-head').click();

		// Expand both image read steps.
		const stepTriggers = worklog.locator('.step-trigger');
		await expect(stepTriggers).toHaveCount(2);
		await stepTriggers.nth(0).click();
		await stepTriggers.nth(1).click();

		// First step renders the real PNG inline and never shows the raw binary placeholder.
		const img = worklog.locator('[data-testid="tool-read-image"] img');
		await expect(img).toBeVisible();
		await expect
			.poll(async () => img.evaluate((el: HTMLImageElement) => el.naturalWidth))
			.toBe(320);
		await expect(worklog).not.toContainText('Showing binary file of type image/png');

		// Second step (deleted image) renders a clean unavailable fallback instead of raw binary text.
		const fallback = worklog.locator('[data-testid="tool-read-image-fallback"]');
		await expect(fallback).toBeVisible();
		await expect(fallback).toContainText('Image unavailable');

		// Audit dark and light desktop at 1x 1440x900.
		await setTheme(page, 'dark');
		expect(await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' })).toEqual([]);
		await maybeCapture(page, 'desktop-1440-dark.png');

		await setTheme(page, 'light');
		expect(await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' })).toEqual([]);
		await maybeCapture(page, 'desktop-1440-light.png');

		// Clicking the inline image opens the shared lightbox.
		await worklog.locator('[data-testid="tool-read-image"]').click();
		const lightboxImg = page.locator('.ws-lb-img, [role="dialog"] img').first();
		await expect(lightboxImg).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(lightboxImg).toHaveCount(0);

		// Audit mobile 390x844 in dark and light.
		await page.setViewportSize({ width: 390, height: 844 });
		await setTheme(page, 'dark');
		const dismissNudge = page.getByRole('button', { name: 'Dismiss' });
		if (await dismissNudge.isVisible().catch(() => false)) {
			await dismissNudge.click();
		}
		const mobileWorklog = page.locator('.worklog').first();
		await mobileWorklog.locator('.worklog-head').click();
		await mobileWorklog.locator('.step-trigger').nth(0).click();
		await mobileWorklog.locator('.step-trigger').nth(1).click();
		await expect(mobileWorklog.locator('[data-testid="tool-read-image"] img')).toBeVisible();
		await expect(mobileWorklog).not.toContainText('Showing binary file of type image/png');
		expect(await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' })).toEqual([]);
		await maybeCapture(page, 'mobile-390-dark.png');

		await setTheme(page, 'light');
		expect(await auditWorkspaceVisualHealth(page, { rootSelector: '.ws-root' })).toEqual([]);
		await maybeCapture(page, 'mobile-390-light.png');
	});
});
