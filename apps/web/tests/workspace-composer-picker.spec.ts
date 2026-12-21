// End-to-end verification of the Workspace composer model picker:
// 1. Degraded 1-model Antigravity catalog heals automatically when opening the picker.
// 2. Gemini CLI is omitted from the composer harness strip.
// 3. Desktop popover fits all 5 harnesses cleanly on a single non-wrapping line.
// 4. Official Google Antigravity arch mark renders crisply in light & dark themes.
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { brandMarks } from '../src/lib/components/illustrations/brandMarks';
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

const FULL_AGY_MODELS = [
	{ id: 'gemini-pro-orchestrator-neon', label: 'Orchestrator (Neon)', provider: 'google', section: 'main' },
	{ id: 'gemini-pro-orchestrator', label: 'Orchestrator (Carbon)', provider: 'google', section: 'main' },
	{ id: 'gemini-4-neon-high', label: 'Gemini Neon (High)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'high' },
	{ id: 'gemini-4-neon-xhigh', label: 'Gemini Neon (XHigh)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'max' },
	{ id: 'gemini-4-neon-medium', label: 'Gemini Neon (Medium)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'medium' },
	{ id: 'gemini-4-neon-low', label: 'Gemini Neon (Low)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'low' },
	{ id: 'gemini-4-carbon-high', label: 'Gemini Carbon (High)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'high' },
	{ id: 'gemini-4-carbon-medium', label: 'Gemini Carbon (Medium)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'medium' },
	{ id: 'gemini-4-carbon-low', label: 'Gemini Carbon (Low)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'low' },
	{ id: 'gemini-helium-high', label: 'Gemini Helium (High)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'high' },
	{ id: 'gemini-helium-low', label: 'Gemini Helium (Low)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'low' },
	{ id: 'gemini-4-hydrogen-high', label: 'Gemini Hydrogen (High)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'high' },
	{ id: 'gemini-4-hydrogen-low', label: 'Gemini Hydrogen (Low)', provider: 'google', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'low' },
	{ id: 'claude-opus-5-5-high', label: 'Claude Opus 5.5 (High)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'high' },
	{ id: 'claude-opus-5-5-low', label: 'Claude Opus 5.5 (Low)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'low' },
	{ id: 'claude-sonnet-5-5-high', label: 'Claude Sonnet 5.5 (High)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'high' },
	{ id: 'claude-sonnet-5-5-low', label: 'Claude Sonnet 5.5 (Low)', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'low' }
];

function buildAgentsPayload(degradedAgy: boolean) {
	return [
		{
			kind: 'claude',
			label: 'Claude Code',
			installed: true,
			default_model: 'claude-opus-5-5',
			models: [
				{ id: 'claude-opus-5-5', label: 'Opus 5.5', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'high' },
				{ id: 'claude-sonnet-5-5', label: 'Sonnet 5.5', provider: 'anthropic', section: 'main', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'high' }
			]
		},
		{
			kind: 'codex',
			label: 'Codex',
			installed: true,
			default_model: 'gpt-6.2-sol',
			models: [
				{ id: 'gpt-6.2-sol', label: 'GPT-6.2-Sol', provider: 'openai', section: 'main', effort_levels: ['low', 'medium', 'high'], default_effort: 'medium' }
			]
		},
		{
			kind: 'agy',
			label: 'Antigravity',
			installed: true,
			degraded: degradedAgy,
			default_model: 'gemini-4-neon-high',
			models: degradedAgy
				? [{ id: 'gemini-4-neon-high', label: 'gemini-4-neon-high', provider: 'google', section: 'main' }]
				: FULL_AGY_MODELS
		},
		{
			kind: 'gemini',
			label: 'Gemini CLI',
			installed: true,
			default_model: 'auto',
			models: [{ id: 'auto', label: 'Auto', provider: 'google', section: 'main' }]
		},
		{
			kind: 'opencode',
			label: 'opencode',
			installed: true,
			default_model: 'openai/gpt-6.2-sol',
			models: [{ id: 'openai/gpt-6.2-sol', label: 'gpt-6.2-sol', provider: 'openai' }]
		},
		{
			kind: 'pi',
			label: 'pi',
			installed: true,
			default_model: 'openai/gpt-6.2-sol',
			models: [{ id: 'openai/gpt-6.2-sol', label: 'gpt-6.2-sol', provider: 'openai' }]
		}
	];
}

interface Harness {
	webURL: string;
	resetAgentCalls: () => void;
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
	let agentsCalls = 0;

	const project = {
		id: '01970000-0000-7000-8000-000000000010',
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
		id: 'th-picker-1',
		machine: 'kanali',
		title: 'Verify Antigravity picker',
		agent: 'agy',
		model: 'gemini-4-neon-high',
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
				prompt: 'Check available Antigravity models.',
				created_at: now,
				steps: [],
				assistant_md: 'Ready to test the updated composer model picker.',
				finished_at: now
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
		extraHeaders: Record<string, string> = {}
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
		if (pathname.startsWith(`/v1/projects/${project.id}/workspace/stream-ticket`) && req.method === 'POST') {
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
					'Set-Cookie': `repose_ws=${project.id}; Path=/v1/workspace/stream; HttpOnly; SameSite=Lax`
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
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.20.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: [thread] });
				return;
			}
			if (sub === 'threads/th-picker-1' || sub === 'machines/kanali/threads/th-picker-1') {
				sendJSON(req, res, 200, { thread });
				return;
			}
			if (sub === 'agents' || sub === 'machines/kanali/agents') {
				agentsCalls += 1;
				// First call simulates cold-start degraded 1-model Antigravity fallback;
				// subsequent refresh calls return the full 17-model catalog.
				sendJSON(req, res, 200, { agents: buildAgentsPayload(agentsCalls === 1) });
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
			if (sub === 'agents/relay') {
				sendJSON(req, res, 200, { peers: [], messages: [] });
				return;
			}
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
		resetAgentCalls: () => {
			agentsCalls = 0;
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

async function setTheme(page: Page, scheme: 'dark' | 'light'): Promise<void> {
	await page.emulateMedia({ colorScheme: scheme });
	await page.evaluate((s) => {
		localStorage.setItem('repose-theme', s);
		document.documentElement.classList.toggle('dark', s === 'dark');
		document.documentElement.dataset.theme = s;
	}, scheme);
	await page.waitForTimeout(120);
}

async function maybeCapture(page: Page, filename: string, clipSelector?: string): Promise<void> {
	if (!CAPTURE_DIR) return;
	fs.mkdirSync(CAPTURE_DIR, { recursive: true });
	const outPath = path.join(CAPTURE_DIR, filename);
	if (clipSelector) {
		await page.locator(clipSelector).screenshot({ path: outPath });
		return;
	}
	await page.screenshot({ path: outPath });
}

test.describe('Workspace composer model picker', () => {
	let harness: Harness;

	test.beforeAll(async () => {
		harness = await startHarness();
	});

	test.afterAll(async () => {
		await harness.close();
	});

	test('desktop 1440x900 (dark & light): single-line 5-harness picker, healed Antigravity catalog, real Antigravity icon', async ({
		page
	}) => {
		harness.resetAgentCalls();
		await page.setViewportSize({ width: 1440, height: 900 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-picker-1`);
		await expect(page.getByText('Ready to test the updated composer model picker.')).toBeVisible();

		await setTheme(page, 'dark');

		// Open model picker — triggers background refreshAgents() to heal the degraded 1-model agy response.
		const modelBtn = page.locator('button.ctrl-pill--model');
		await expect(modelBtn).toBeVisible();
		await modelBtn.click();

		const popover = page.locator('.mp-popover');
		await expect(popover).toBeVisible();

		// Wait for healed Antigravity catalog (8 grouped model families).
		await expect(popover.locator('.mp-row')).toHaveCount(8, { timeout: 5000 });
		await expect(popover.locator('.mp-row', { hasText: 'Orchestrator (Neon)' })).toBeVisible();
		await expect(popover.locator('.mp-row', { hasText: 'Gemini Neon' })).toBeVisible();
		await expect(popover.locator('.mp-row', { hasText: 'Claude Opus 5.5' })).toBeVisible();

		// Verify 5 single-line tabs with no Gemini CLI, no wrapping, no overflow, and no truncation.
		const layout = await popover.evaluate((popEl) => {
			const strip = popEl.querySelector<HTMLElement>('.mp-agents')!;
			const tabs = Array.from(strip.querySelectorAll<HTMLButtonElement>('.mp-agent-tab'));
			const rects = tabs.map((t) => t.getBoundingClientRect());
			const labels = tabs.map((t) => {
				const lbl = t.querySelector<HTMLElement>('.mp-agent-tab-label');
				return {
					text: (lbl?.textContent ?? t.textContent ?? '').trim(),
					truncated: lbl ? lbl.scrollWidth > lbl.clientWidth + 1 : false
				};
			});
			const agyPath =
				popEl.querySelector('.mp-agent-tab.is-active svg.is-antigravity path')?.getAttribute('d') ??
				'';
			return {
				popWidth: Math.round(popEl.getBoundingClientRect().width),
				stripOverflow: strip.scrollWidth - strip.clientWidth,
				tops: rects.map((r) => Math.round(r.top)),
				labels,
				agyPath
			};
		});

		expect(layout.labels.map((l) => l.text)).toEqual([
			'Claude',
			'Codex',
			'Antigravity',
			'opencode',
			'pi'
		]);
		expect(layout.labels.some((l) => l.truncated)).toBe(false);
		expect(layout.stripOverflow).toBeLessThanOrEqual(1);
		expect(Math.max(...layout.tops) - Math.min(...layout.tops)).toBeLessThanOrEqual(2);
		expect(layout.agyPath).toBe(brandMarks.antigravity.d);

		await maybeCapture(page, 'desktop-1440-dark.png');
		await maybeCapture(page, 'desktop-1440-dark-popover.png', '.mp-popover');
		await auditWorkspaceVisualHealth(page);

		await setTheme(page, 'light');
		await maybeCapture(page, 'desktop-1440-light.png');
		await maybeCapture(page, 'desktop-1440-light-popover.png', '.mp-popover');
		await auditWorkspaceVisualHealth(page);
	});

	test('mobile 390x844 (dark & light): 5 harnesses without Gemini CLI, full Antigravity list, real icon', async ({
		page
	}) => {
		harness.resetAgentCalls();
		await page.setViewportSize({ width: 390, height: 844 });
		await signIn(page, harness.webURL);
		await page.goto(`${harness.webURL}/workspace/kanali?thread=th-picker-1`);
		await expect(page.getByText('Ready to test the updated composer model picker.')).toBeVisible();

		await setTheme(page, 'dark');
		const mobChip = page.locator('button.mob-settings-chip');
		await expect(mobChip).toBeVisible();
		await mobChip.click();

		const sheet = page.getByRole('dialog', { name: 'Switch model' });
		await expect(sheet).toBeVisible();

		const tabs = sheet.locator('.mp-agents--mob .mp-agent-tab');
		await expect(tabs).toHaveCount(5);
		await expect(tabs.nth(0)).toContainText('Claude');
		await expect(tabs.nth(2)).toContainText('Antigravity');
		await expect(sheet.locator('.mp-agents--mob')).not.toContainText('Gemini');
		await expect(sheet.locator('.mp-row', { hasText: 'Orchestrator (Neon)' })).toBeVisible({
			timeout: 5000
		});
		// Wait for the 260ms mobile sheet slide-up transition to settle before capturing.
		await page.waitForTimeout(320);

		await maybeCapture(page, 'mobile-390-dark.png');
		await auditWorkspaceVisualHealth(page);

		await setTheme(page, 'light');
		await maybeCapture(page, 'mobile-390-light.png');
		await auditWorkspaceVisualHealth(page);
	});
});
