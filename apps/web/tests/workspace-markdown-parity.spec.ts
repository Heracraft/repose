// End-to-end verification of Workspace Markdown parity across Chat Canvas and
// File Inspector Preview (DECISIONS I-2345): interactive carousels, hosted
// Bearer-auth guest image hydration into Blob URLs, GitHub alerts, task lists,
// collapsible <details>, clickable file:// links, Mermaid/Pele diagrams, and
// dark/light code-block surface separation & Copy button contrast.
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import zlib from 'node:zlib';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');
const FIXTURE_MD_PATH = path.join(import.meta.dirname, 'fixtures/agent-artifact-kitchen-sink.md');
const FIXTURE_MD = fs.readFileSync(FIXTURE_MD_PATH, 'utf8');
const DOC_GUEST_PATH = '/home/dev/kanali/agent-artifact-kitchen-sink.md';

// Minimal deterministic PNG encoder (RGBA, non-interlaced) for crisp visual fixtures.
function crc32(buf: Buffer): number {
	let c = 0xffffffff;
	for (let i = 0; i < buf.length; i += 1) {
		c ^= buf[i];
		for (let k = 0; k < 8; k += 1) {
			c = (c >>> 1) ^ (0xedb88320 & -(c & 1));
		}
	}
	return (c ^ 0xffffffff) >>> 0;
}

function pngChunk(type: string, data: Buffer): Buffer {
	const typeBuf = Buffer.from(type, 'ascii');
	const len = Buffer.alloc(4);
	len.writeUInt32BE(data.length, 0);
	const crcBuf = Buffer.alloc(4);
	crcBuf.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])), 0);
	return Buffer.concat([len, typeBuf, data, crcBuf]);
}

function makeMockCardPng(
	width: number,
	height: number,
	palette: { bg: [number, number, number]; card: [number, number, number]; header: [number, number, number]; accent: [number, number, number] }
): Buffer {
	const raw = Buffer.alloc((width * 4 + 1) * height);
	for (let y = 0; y < height; y += 1) {
		const rowOff = y * (width * 4 + 1);
		raw[rowOff] = 0;
		for (let x = 0; x < width; x += 1) {
			const inCard = x >= 24 && x < width - 24 && y >= 24 && y < height - 24;
			const inHeader = inCard && y < 68;
			const inBar1 = inCard && x >= 44 && x < Math.floor(width * 0.62) && y >= 92 && y < 108;
			const inBar2 = inCard && x >= 44 && x < Math.floor(width * 0.44) && y >= 122 && y < 134;
			const inPill = inCard && x >= 44 && x < 140 && y >= height - 68 && y < height - 42;
			const rgb = inPill
				? palette.accent
				: inBar1 || inBar2
					? palette.header
					: inHeader
						? palette.header
						: inCard
							? palette.card
							: palette.bg;
			const px = rowOff + 1 + x * 4;
			raw[px] = rgb[0];
			raw[px + 1] = rgb[1];
			raw[px + 2] = rgb[2];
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

const PNG_LIGHT = makeMockCardPng(640, 320, {
	bg: [247, 248, 250],
	card: [255, 255, 255],
	header: [232, 236, 242],
	accent: [24, 24, 27]
});

const PNG_DARK = makeMockCardPng(640, 320, {
	bg: [13, 13, 17],
	card: [22, 23, 30],
	header: [34, 36, 46],
	accent: [228, 228, 231]
});

const PNG_ARCH = makeMockCardPng(560, 220, {
	bg: [242, 244, 247],
	card: [255, 255, 255],
	header: [215, 220, 228],
	accent: [82, 85, 94]
});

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

interface MarkdownHarness {
	webURL: string;
	rawImageRequests: Array<{ path: string; hasBearer: boolean }>;
	close: () => Promise<void>;
}

async function startMarkdownHarness(): Promise<MarkdownHarness> {
	const logtoEndpoint = process.env.PUBLIC_LOGTO_ENDPOINT;
	if (!logtoEndpoint) {
		throw new Error('PUBLIC_LOGTO_ENDPOINT is required (run through Playwright global-setup)');
	}

	const webPort = await freePort();
	const apiPort = await freePort();
	const webURL = `http://127.0.0.1:${webPort}`;
	const now = new Date().toISOString();
	const projectId = '01970000-0000-7000-8000-000000000099';
	const rawImageRequests: Array<{ path: string; hasBearer: boolean }> = [];

	const projects = [
		{
			id: projectId,
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			class: 'xl',
			volume_bytes: 80 * 1024 ** 3,
			disk_used_bytes: 12 * 1024 ** 3,
			mem_used_bytes: 2 * 1024 ** 3,
			keep_awake: false,
			created_at: now,
			updated_at: now
		}
	];

	const chatReplyMd = [
		`Opened the full report at [agent-artifact-kitchen-sink.md](file://${DOC_GUEST_PATH}).`,
		'',
		FIXTURE_MD.replace(/^---[\s\S]*?---\n+/, '')
	].join('\n');

	const thread = {
		id: 'th-md-parity',
		machine: 'kanali',
		title: 'Markdown parity verification',
		agent: 'claude',
		model: 'claude-sonnet-4-6',
		worktree: '/home/dev/kanali',
		branch: 'md-viewer-parity',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: true,
		diff_additions: 0,
		diff_deletions: 0,
		created_at: now,
		updated_at: now,
		turns: [
			{
				id: 'turn-1',
				prompt: 'Show the screenshot carousels, alerts, code blocks, and architecture diagram.',
				assistant_md: chatReplyMd,
				streaming: false,
				created_at: now,
				steps: [],
				blocks: []
			}
		],
		queue: [],
		pending_approvals: []
	};

	const sseClients = new Set<ServerResponse>();

	const corsHeaders = (req: IncomingMessage): Record<string, string> => {
		const origin = req.headers.origin;
		return origin
			? {
					'Access-Control-Allow-Origin': origin,
					'Access-Control-Allow-Credentials': 'true',
					Vary: 'Origin'
				}
			: {};
	};

	const sendJSON = (
		req: IncomingMessage,
		res: ServerResponse,
		status: number,
		body: unknown,
		extraHeaders?: Record<string, string>
	) => {
		res.writeHead(status, {
			'Content-Type': 'application/json',
			...corsHeaders(req),
			...extraHeaders
		});
		res.end(JSON.stringify(body));
	};

	const apiServer = http.createServer((req, res) => {
		if (req.method === 'OPTIONS') {
			res.writeHead(204, {
				...corsHeaders(req),
				'Access-Control-Allow-Methods': 'GET,POST,PUT,PATCH,DELETE,OPTIONS',
				'Access-Control-Allow-Headers': 'Authorization,Content-Type,Accept'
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
		if (pathname === '/v1/projects') {
			sendJSON(req, res, 200, projects);
			return;
		}
		if (pathname === '/v1/questions') {
			sendJSON(req, res, 200, { questions: [] });
			return;
		}
		if (pathname === '/v1/billing' || pathname === '/v1/hosts' || pathname === '/v1/connectors') {
			sendJSON(req, res, 200, pathname === '/v1/billing' ? { plan: 'pro' } : []);
			return;
		}
		if (pathname === `/v1/projects/${projectId}`) {
			sendJSON(req, res, 200, projects[0]);
			return;
		}
		if (/^\/v1\/projects\/[^/]+\/(connectors|grants|questions|webhooks|triggers|trigger-runs|snapshots)$/.test(pathname)) {
			sendJSON(req, res, 200, pathname.endsWith('/questions') ? { questions: [] } : []);
			return;
		}
		if (pathname === `/v1/projects/${projectId}/workspace/stream-ticket` && req.method === 'POST') {
			sendJSON(req, res, 200, {
				ok: true,
				events_path: '/v1/workspace/stream/events',
				pty_path: '/v1/workspace/stream/pty',
				expires_at: new Date(Date.now() + 10 * 60_000).toISOString()
			});
			return;
		}
		if (pathname === '/v1/workspace/stream/events') {
			res.writeHead(200, {
				'Content-Type': 'text/event-stream',
				'Cache-Control': 'no-cache',
				Connection: 'keep-alive',
				...corsHeaders(req)
			});
			res.write(': connected\n\n');
			sseClients.add(res);
			req.on('close', () => sseClients.delete(res));
			return;
		}

		const wsPrefix = `/v1/projects/${projectId}/workspace/`;
		if (pathname.startsWith(wsPrefix)) {
			const sub = pathname.slice(wsPrefix.length).replace(/^machines\/[^/]+\//, '');
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.15.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: [thread] });
				return;
			}
			if (sub === `threads/${thread.id}`) {
				sendJSON(req, res, 200, { thread });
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
					repo_path: '/home/dev/kanali',
					active_worktree: '/home/dev/kanali',
					branch: 'md-viewer-parity',
					files: [],
					worktrees: []
				});
				return;
			}
			if (sub === 'fs/raw') {
				const reqPath = parsed.searchParams.get('path') || '';
				const auth = req.headers.authorization || '';
				const hasBearer = auth.startsWith('Bearer ') && auth.length > 10;
				rawImageRequests.push({ path: reqPath, hasBearer });
				if (!hasBearer) {
					sendJSON(req, res, 401, { error: 'missing bearer token', code: 'unauthorized' });
					return;
				}
				const buf = reqPath.includes('desktop-dark.png')
					? PNG_DARK
					: reqPath.includes('arch-preview.png')
						? PNG_ARCH
						: PNG_LIGHT;
				res.writeHead(200, {
					'Content-Type': 'image/png',
					ETag: `"${path.basename(reqPath)}"`,
					...corsHeaders(req)
				});
				res.end(buf);
				return;
			}
			if (sub === 'fs') {
				const reqPath = parsed.searchParams.get('path') || DOC_GUEST_PATH;
				if (reqPath.endsWith('markdown.ts')) {
					const lines = Array.from({ length: 30 }, (_, i) => `export const line${i + 1} = ${i + 1};`).join('\n');
					sendJSON(req, res, 200, {
						kind: 'text',
						path: reqPath,
						display_path: '~/kanali/apps/web/src/lib/workspace/markdown.ts',
						name: 'markdown.ts',
						size_bytes: lines.length,
						mime: 'text/typescript',
						language: 'typescript',
						content: lines,
						breadcrumbs: [
							{ name: '~', path: '/home/dev' },
							{ name: 'kanali', path: '/home/dev/kanali' },
							{ name: 'markdown.ts', path: reqPath }
						]
					});
					return;
				}
				sendJSON(req, res, 200, {
					kind: 'markdown',
					path: DOC_GUEST_PATH,
					display_path: '~/kanali/agent-artifact-kitchen-sink.md',
					name: 'agent-artifact-kitchen-sink.md',
					size_bytes: Buffer.byteLength(FIXTURE_MD),
					mime: 'text/markdown',
					content: FIXTURE_MD,
					breadcrumbs: [
						{ name: '~', path: '/home/dev' },
						{ name: 'kanali', path: '/home/dev/kanali' },
						{ name: 'agent-artifact-kitchen-sink.md', path: DOC_GUEST_PATH }
					]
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
		rawImageRequests,
		async close() {
			for (const client of sseClients) client.end();
			sseClients.clear();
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

async function setTheme(page: Page, theme: 'light' | 'dark'): Promise<void> {
	await page.emulateMedia({ colorScheme: theme });
	await page.evaluate((t) => {
		document.documentElement.dataset.theme = t;
		document.documentElement.classList.toggle('dark', t === 'dark');
		document.documentElement.classList.toggle('light', t === 'light');
	}, theme);
}

interface ContrastAudit {
	pageLum: number;
	codeLum: number;
	headLum: number;
	copyBgLum: number;
	copyInkLum: number;
	copyContrast: number;
	codeTextContrast: number;
	codeHeadDiff: number;
	copyHeadDiff: number;
}

async function auditCodeBlockContrast(
	page: Page,
	surfaceSelector: string,
	mdRootSelector: string
): Promise<ContrastAudit> {
	return page.evaluate(
		({ surfaceSel, mdSel }) => {
			function parseRgb(str: string): [number, number, number] {
				const m = /rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/.exec(str);
				if (!m) throw new Error(`Could not parse color: ${str}`);
				return [Number(m[1]), Number(m[2]), Number(m[3])];
			}
			function relLum([r, g, b]: [number, number, number]): number {
				const lin = [r, g, b].map((v) => {
					const s = v / 255;
					return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
				});
				return 0.2126 * lin[0] + 0.7152 * lin[1] + 0.0722 * lin[2];
			}
			function contrast(a: number, b: number): number {
				const hi = Math.max(a, b);
				const lo = Math.min(a, b);
				return (hi + 0.05) / (lo + 0.05);
			}

			const surface = document.querySelector<HTMLElement>(surfaceSel);
			const mdRoot = document.querySelector<HTMLElement>(mdSel);
			if (!surface || !mdRoot) {
				throw new Error(`Missing container: ${surfaceSel} or ${mdSel}`);
			}
			const codeBlock = mdRoot.querySelector<HTMLElement>('.ws-code-block');
			const pre = codeBlock?.querySelector<HTMLElement>('pre');
			const head = codeBlock?.querySelector<HTMLElement>('.ws-code-head');
			const copy = codeBlock?.querySelector<HTMLElement>('.ws-code-copy');
			if (!codeBlock || !pre || !head || !copy) {
				throw new Error(`Missing code block parts inside ${mdSel}`);
			}

			const pageLum = relLum(parseRgb(getComputedStyle(surface).backgroundColor));
			const codeLum = relLum(parseRgb(getComputedStyle(pre).backgroundColor));
			const codeInkLum = relLum(parseRgb(getComputedStyle(pre).color));
			const headLum = relLum(parseRgb(getComputedStyle(head).backgroundColor));
			const copyBgLum = relLum(parseRgb(getComputedStyle(copy).backgroundColor));
			const copyInkLum = relLum(parseRgb(getComputedStyle(copy).color));

			return {
				pageLum,
				codeLum,
				headLum,
				copyBgLum,
				copyInkLum,
				copyContrast: contrast(copyInkLum, copyBgLum),
				codeTextContrast: contrast(codeInkLum, codeLum),
				codeHeadDiff: Math.abs(codeLum - headLum),
				copyHeadDiff: Math.abs(copyBgLum - headLum)
			};
		},
		{ surfaceSel: surfaceSelector, mdSel: mdRootSelector }
	);
}

test.describe('Workspace Markdown viewer parity & contrast (I-2345)', () => {
	test.setTimeout(90_000);

	test('renders carousels, hosted guest images, alerts, task lists, details, file links, and verified code contrast across File Preview and Chat', async ({
		page
	}) => {
		const h = await startMarkdownHarness();
		const shotDir = process.env.MD_PARITY_SHOT_DIR || '';
		if (shotDir) {
			fs.mkdirSync(shotDir, { recursive: true });
		}

		try {
			await page.setViewportSize({ width: 1440, height: 900 });
			await signInOnHarness(page, h.webURL);
			await setTheme(page, 'dark');
			await page.goto(`${h.webURL}/workspace/kanali?thread=th-md-parity`);

			// 1. Wait for Chat Canvas markdown + hydrated carousel image.
			const chatCarousel = page.locator('.timeline-scroll [data-ws-carousel]').first();
			await expect(chatCarousel).toBeVisible({ timeout: 15_000 });

			const chatImg0 = chatCarousel.locator('[data-ws-carousel-slide="0"] img.ws-md-img');
			await expect(chatImg0).toHaveAttribute('data-ws-img-ready', '1', { timeout: 10_000 });
			const chatImg0Meta = await chatImg0.evaluate((el: HTMLImageElement) => ({
				src: el.src,
				naturalWidth: el.naturalWidth,
				naturalHeight: el.naturalHeight
			}));
			expect(chatImg0Meta.src.startsWith('blob:')).toBe(true);
			expect(chatImg0Meta.naturalWidth).toBeGreaterThan(0);

			// Verify every raw image request used Bearer auth (hosted mode CSP-safe Blob hydration).
			expect(h.rawImageRequests.length).toBeGreaterThan(0);
			for (const req of h.rawImageRequests) {
				expect(req.hasBearer).toBe(true);
			}

			// 2. Open the kitchen-sink markdown file in File Inspector Preview via file:// link.
			await page
				.locator('.timeline-scroll [data-ws-file-path]')
				.filter({ hasText: 'agent-artifact-kitchen-sink.md' })
				.first()
				.click();

			const fmv = page.locator('.fmv-root');
			await expect(fmv).toBeVisible({ timeout: 10_000 });
			const fmvCarousel = fmv.locator('[data-ws-carousel]').first();
			await expect(fmvCarousel).toBeVisible();

			// Wait for all visible images in File Inspector Preview to finish hydrating.
			const fmvImg0 = fmvCarousel.locator('[data-ws-carousel-slide="0"] img.ws-md-img');
			await expect(fmvImg0).toHaveAttribute('data-ws-img-ready', '1', { timeout: 10_000 });
			const standaloneImg = fmv.locator('img[data-ws-rel-img="/home/dev/kanali/assets/arch-preview.png"]');
			await expect(standaloneImg).toHaveAttribute('data-ws-img-ready', '1', { timeout: 10_000 });

			// 3. Zero raw `carousel` code blocks, zero literal [!NOTE] text, zero leaked comments.
			for (const root of [page.locator('.timeline-scroll'), fmv]) {
				const codeLangs = await root.locator('.ws-code-lang').allTextContents();
				expect(codeLangs.map((s) => s.trim().toLowerCase())).not.toContain('carousel');

				const bodyText = await root.innerText();
				expect(bodyText).not.toContain('[!NOTE]');
				expect(bodyText).not.toContain('[!TIP]');
				expect(bodyText).not.toContain('[!IMPORTANT]');
				expect(bodyText).not.toContain('[!WARNING]');
				expect(bodyText).not.toContain('[!CAUTION]');
				expect(bodyText).not.toContain('Internal draft note');

				await expect(root.locator('.ws-md-alert--note')).toHaveCount(1);
				await expect(root.locator('.ws-md-alert--warning')).toHaveCount(1);
				await expect(root.locator('.ws-md-alert--caution')).toHaveCount(1);
				await expect(root.locator('.ws-md-task-item')).toHaveCount(3);
				await expect(root.locator('.ws-md-details')).toHaveCount(1);
				await expect(root.locator('.ws-diagram-block svg.pele')).toHaveCount(1);
			}

			// 4. Programmatic Dark-mode surface separation & Copy button contrast (File Preview & Chat).
			const fmvDark = await auditCodeBlockContrast(page, '.fmv-root', '.fmv-md');
			expect(fmvDark.codeLum).toBeGreaterThan(fmvDark.pageLum); // Lifted above dark canvas, never pitch-black sink!
			expect(fmvDark.codeLum - fmvDark.pageLum).toBeGreaterThan(0.004);
			expect(fmvDark.headLum).toBeGreaterThanOrEqual(fmvDark.codeLum); // Header steps up cleanly above code body in dark mode (I-2623).
			expect(fmvDark.copyContrast).toBeGreaterThanOrEqual(4.5);
			expect(fmvDark.codeTextContrast).toBeGreaterThanOrEqual(7.0);
			expect(fmvDark.copyHeadDiff).toBeGreaterThan(0.004);

			const chatDark = await auditCodeBlockContrast(page, '.canvas', '.timeline-scroll .ws-md');
			expect(chatDark.codeLum).toBeGreaterThan(chatDark.pageLum);
			expect(chatDark.headLum).toBeGreaterThanOrEqual(chatDark.codeLum);
			expect(chatDark.copyContrast).toBeGreaterThanOrEqual(4.5);
			expect(chatDark.codeTextContrast).toBeGreaterThanOrEqual(7.0);

			// Capture 1440x900 dark screenshots (top: carousel; alerts+tasks+details; code+diagram+table).
			if (shotDir) {
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-dark-top.png') });
				await fmv.evaluate((el) => {
					const heading = el.querySelector('#ws-md-h-alerts-and-admonitions');
					heading?.scrollIntoView({ block: 'start' });
				});
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-dark-alerts.png') });
				await fmv.evaluate((el) => {
					const heading = el.querySelector('#ws-md-h-code-block-contrast-typescript');
					heading?.scrollIntoView({ block: 'start' });
				});
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-dark-code.png') });
				await fmv.evaluate((el) => {
					const heading = el.querySelector('#ws-md-h-verification-checklist');
					heading?.scrollIntoView({ block: 'start' });
				});
				await fmv.locator('.ws-md-details .ws-md-summary').first().click();
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-dark-tasks-details.png') });
				// Collapse details again before subsequent checks.
				await fmv.locator('.ws-md-details .ws-md-summary').first().click();
				await fmv.evaluate((el) => {
					el.scrollTop = 0;
				});
			}

			// 5. Interactive carousel controls: Next -> Slide 2 (hydrated dark image) -> Slide 3 (code block) -> ArrowLeft.
			await fmvCarousel.locator('[data-ws-carousel-next]').click();
			await expect(fmvCarousel.locator('.ws-carousel-count')).toHaveText('2 / 3');
			const fmvImg1 = fmvCarousel.locator('[data-ws-carousel-slide="1"] img.ws-md-img');
			await expect(fmvImg1).toBeVisible();
			await expect(fmvImg1).toHaveAttribute('data-ws-img-ready', '1', { timeout: 10_000 });
			expect(await fmvImg1.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThan(0);

			// Click hydrated slide image -> opens AttachmentLightbox dialog.
			await fmvImg1.click();
			const lightbox = page.locator('.lb-dialog[role="dialog"]');
			await expect(lightbox).toBeVisible();
			await page.keyboard.press('Escape');
			await expect(lightbox).toBeHidden();

			// Step to Slide 3 (nested TypeScript code fence) and verify zero broken images across File Preview.
			await fmvCarousel.locator('[data-ws-carousel-next]').click();
			await expect(fmvCarousel.locator('.ws-carousel-count')).toHaveText('3 / 3');
			await expect(fmvCarousel.locator('[data-ws-carousel-slide="2"] .ws-code-block')).toBeVisible();
			await fmvCarousel.focus();
			await page.keyboard.press('ArrowLeft');
			await expect(fmvCarousel.locator('.ws-carousel-count')).toHaveText('2 / 3');
			await fmvCarousel.locator('[data-ws-carousel-dot="0"]').click();
			await expect(fmvCarousel.locator('.ws-carousel-count')).toHaveText('1 / 3');

			const brokenCount = await fmv.locator('.ws-md-img-error, img.ws-md-img--broken').count();
			expect(brokenCount).toBe(0);

			// 6. Switch to Light Mode & run programmatic Light-mode contrast assertions + 1440 light screenshots.
			await setTheme(page, 'light');
			await page.waitForTimeout(150);

			const fmvLight = await auditCodeBlockContrast(page, '.fmv-root', '.fmv-md');
			expect(Math.abs(fmvLight.pageLum - fmvLight.codeLum)).toBeGreaterThan(0.03);
			expect(fmvLight.copyContrast).toBeGreaterThanOrEqual(4.5);
			expect(fmvLight.codeTextContrast).toBeGreaterThanOrEqual(7.0);
			expect(fmvLight.copyHeadDiff).toBeGreaterThan(0.04);

			const chatLight = await auditCodeBlockContrast(page, '.canvas', '.timeline-scroll .ws-md');
			expect(Math.abs(chatLight.pageLum - chatLight.codeLum)).toBeGreaterThan(0.03);
			expect(chatLight.copyContrast).toBeGreaterThanOrEqual(4.5);
			expect(chatLight.codeTextContrast).toBeGreaterThanOrEqual(7.0);

			if (shotDir) {
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-light-top.png') });
				await fmv.evaluate((el) => {
					const heading = el.querySelector('#ws-md-h-alerts-and-admonitions');
					heading?.scrollIntoView({ block: 'start' });
				});
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-light-alerts.png') });
				await fmv.evaluate((el) => {
					const heading = el.querySelector('#ws-md-h-code-block-contrast-typescript');
					heading?.scrollIntoView({ block: 'start' });
				});
				await page.waitForTimeout(150);
				await page.screenshot({ path: path.join(shotDir, 'desktop-1440-light-code.png') });
			}

			// 7. Expand <details> disclosure cleanly.
			const detailsEl = fmv.locator('.ws-md-details').first();
			await detailsEl.locator('.ws-md-summary').click();
			await expect(detailsEl).toHaveAttribute('open', '');

			// 8. Click file:///.../markdown.ts#L10-L20 link -> opens markdown.ts in File Inspector!
			await fmv.evaluate((el) => {
				el.scrollTop = 0;
			});
			await fmv
				.locator('[data-ws-file-path="/home/dev/kanali/apps/web/src/lib/workspace/markdown.ts"]')
				.first()
				.click();
			await expect(page.locator('.fi-crumb-cur', { hasText: 'markdown.ts' })).toBeVisible({
				timeout: 10_000
			});

			// 9. Mobile 390x844 light & dark visual captures (zero horizontal overflow in Chat & File Preview).
			await page.setViewportSize({ width: 390, height: 844 });
			await setTheme(page, 'dark');
			await page.waitForTimeout(200);
			const mobOverflowDark = await page.evaluate(
				() => document.documentElement.scrollWidth <= window.innerWidth + 1
			);
			expect(mobOverflowDark).toBe(true);
			if (shotDir) {
				await page.screenshot({ path: path.join(shotDir, 'mobile-390-dark.png') });
			}

			await setTheme(page, 'light');
			await page.waitForTimeout(200);
			const mobOverflowLight = await page.evaluate(
				() => document.documentElement.scrollWidth <= window.innerWidth + 1
			);
			expect(mobOverflowLight).toBe(true);
			if (shotDir) {
				await page.screenshot({ path: path.join(shotDir, 'mobile-390-light.png') });
			}
		} finally {
			await h.close();
		}
	});
});
