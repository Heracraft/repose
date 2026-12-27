// Real end-to-end browser verification of Workspace structured interactive
// questionnaires (`kind: "questionnaire"`, DECISIONS I-2343).
//
// Runs the actual built SvelteKit server (`node build`) against a real Node
// HTTP + SSE backend in real Chromium at desktop (1440x900) and mobile (390x844).
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { auditWorkspaceVisualHealth } from './helpers/workspaceVisualAudit';

const WEB_ROOT = path.resolve(import.meta.dirname, '..');

interface QuestionnaireApproval {
	id: string;
	machine: string;
	thread_id: string;
	kind: 'questionnaire' | 'tool_exec';
	agent?: string;
	tool_name?: string;
	command?: string;
	reason: string;
	status: 'pending' | 'granted' | 'denied';
	created_at: string;
	answer?: string;
	questions?: {
		id: string;
		header?: string;
		question: string;
		multi_select?: boolean;
		allow_other?: boolean;
		required?: boolean;
		options?: {
			value: string;
			label: string;
			description?: string;
			recommended?: boolean;
		}[];
	}[];
	answers?: Record<string, { selected?: string[]; other_text?: string }>;
}

interface Harness {
	webURL: string;
	submittedBodies: Record<string, unknown>[];
	resetQuestionnaire: () => void;
	broadcastSSE: (eventType: string, payload: unknown) => void;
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

function makePendingQuestionnaire(now: string): QuestionnaireApproval {
	return {
		id: 'apr-q-e2e-1',
		machine: 'kanali',
		thread_id: 'th-q-1',
		kind: 'questionnaire',
		agent: 'agy',
		reason: 'The agent has 2 questions.',
		status: 'pending',
		created_at: now,
		questions: [
			{
				id: 'q1',
				header: 'Database',
				question: 'Which database engine should the migration target?',
				multi_select: false,
				allow_other: true,
				required: true,
				options: [
					{
						value: '1',
						label: 'PostgreSQL 17',
						description: 'Primary multi-tenant cluster with logical replication',
						recommended: true
					},
					{
						value: '2',
						label: 'SQLite WAL',
						description: 'Embedded per-machine store with zero external dependencies'
					},
					{
						value: '3',
						label: 'DuckDB',
						description: 'Columnar analytics store for read-heavy reports'
					}
				]
			},
			{
				id: 'q2',
				header: 'Verification',
				question: 'Which verification checks should run before queueing the PR?',
				multi_select: true,
				allow_other: true,
				required: false,
				options: [
					{
						value: 'unit',
						label: 'Unit & race tests',
						description: 'go test -race and Vitest component suites',
						recommended: true
					},
					{
						value: 'e2e',
						label: 'Playwright browser checks',
						description: 'Desktop and mobile 1x viewport inspection'
					}
				]
			}
		]
	};
}

async function readBody(req: IncomingMessage): Promise<string> {
	const chunks: Buffer[] = [];
	for await (const chunk of req) {
		chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
	}
	return Buffer.concat(chunks).toString('utf8');
}

async function startQuestionnaireHarness(): Promise<Harness> {
	const logtoEndpoint = process.env.PUBLIC_LOGTO_ENDPOINT;
	if (!logtoEndpoint) {
		throw new Error('PUBLIC_LOGTO_ENDPOINT is required (run through Playwright global-setup)');
	}

	const webPort = await freePort();
	const apiPort = await freePort();
	const webURL = `http://127.0.0.1:${webPort}`;
	const now = new Date().toISOString();
	const projectId = '01970000-0000-7000-8000-000000000011';

	const project = {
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
	};

	let currentApproval: QuestionnaireApproval = makePendingQuestionnaire(now);
	const submittedBodies: Record<string, unknown>[] = [];
	const sseClients = new Set<ServerResponse>();

	const buildThread = () => ({
		id: 'th-q-1',
		machine: 'kanali',
		title: 'Design migration rollout plan',
		agent: 'agy',
		model: 'gemini-4-carbon',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'full',
		bucket: currentApproval.status === 'pending' ? 'needs_you' : 'ready',
		status: currentApproval.status === 'pending' ? 'needs_you' : 'idle',
		status_line:
			currentApproval.status === 'pending' ? 'Waiting for your answers' : '',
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
				prompt: 'Plan the storage migration and confirm target choices first.',
				created_at: now,
				steps: [
					{
						id: 'step-1',
						kind: 'read',
						label: 'Read internal/db/schema.sql',
						status: 'ok'
					}
				],
				assistant_md:
					currentApproval.status === 'granted'
						? 'Received your answers. Proceeding with PostgreSQL 17 and the selected verification checks.'
						: 'I reviewed the current schema and need two quick decisions before writing the migration.',
				streaming: currentApproval.status === 'pending',
				edited_files: [],
				context_tokens: 18400,
				output_tokens: 420,
				approval: currentApproval
			}
		],
		queue: [],
		pending_approvals: [currentApproval]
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
		if (pathname === `/v1/projects/${projectId}` && req.method === 'GET') {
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
		if (pathname === `/v1/projects/${projectId}/workspace/stream-ticket` && req.method === 'POST') {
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
					'Set-Cookie': `repose_ws=${projectId}; Path=/v1/workspace/stream; HttpOnly; SameSite=Lax`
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
			sseClients.add(res);
			req.on('close', () => sseClients.delete(res));
			return;
		}

		const wsProxyMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/(.*)$/);
		if (wsProxyMatch) {
			const sub = wsProxyMatch[2];
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.15.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads: [buildThread()] });
				return;
			}
			if (sub === 'threads/th-q-1' || sub === 'machines/kanali/threads/th-q-1') {
				sendJSON(req, res, 200, { thread: buildThread() });
				return;
			}
			if (sub === 'machines/kanali/governance') {
				sendJSON(req, res, 200, {
					machine: 'kanali',
					connectors: [],
					pending_approvals: [currentApproval],
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: [],
					notify_when_away: false
				});
				return;
			}
			if (sub === `machines/kanali/approvals/${currentApproval.id}` && req.method === 'POST') {
				const raw = await readBody(req);
				const body = JSON.parse(raw || '{}') as {
					decision?: string;
					answers?: Record<string, { selected?: string[]; other_text?: string }>;
				};
				submittedBodies.push(body);
				if (currentApproval.status !== 'pending') {
					sendJSON(req, res, 409, {
						error: 'approval already resolved',
						code: 'conflict',
						approval: currentApproval
					});
					return;
				}
				if (body.decision === 'cancel' || body.decision === 'dismiss') {
					currentApproval = { ...currentApproval, status: 'denied' };
				} else {
					currentApproval = {
						...currentApproval,
						status: 'granted',
						answers: body.answers ?? {}
					};
				}
				sendJSON(req, res, 200, { approval: currentApproval });
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{
							kind: 'agy',
							label: 'Antigravity',
							installed: true,
							default_model: 'gemini-4-carbon',
							models: [{ id: 'gemini-4-carbon', label: 'Gemini 4 Carbon' }]
						}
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
		submittedBodies,
		resetQuestionnaire() {
			currentApproval = makePendingQuestionnaire(new Date().toISOString());
		},
		broadcastSSE(eventType, payload) {
			const frame = `event: ${eventType}\ndata: ${JSON.stringify({ type: eventType, machine: 'kanali', thread_id: 'th-q-1', payload })}\n\n`;
			for (const client of sseClients) {
				client.write(frame);
			}
		},
		async close() {
			for (const client of sseClients) {
				client.end();
			}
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

async function captureThemePair(page: Page, shotDir: string | undefined, baseName: string): Promise<void> {
	if (shotDir) fs.mkdirSync(shotDir, { recursive: true });
	await page.emulateMedia({ colorScheme: 'light' });
	await page.evaluate(() => {
		document.documentElement.classList.remove('dark');
		document.documentElement.dataset.theme = 'light';
	});
	await page.waitForTimeout(120);
	const lightFindings = await auditWorkspaceVisualHealth(page, {
		rootSelector: '[data-approval-kind="questionnaire"]'
	});
	expect(lightFindings, `${baseName} light visual audit`).toEqual([]);
	if (shotDir) {
		await page.screenshot({ path: path.join(shotDir, `${baseName}-light.png`) });
	}

	await page.emulateMedia({ colorScheme: 'dark' });
	await page.evaluate(() => {
		document.documentElement.classList.add('dark');
		document.documentElement.dataset.theme = 'dark';
	});
	await page.waitForTimeout(120);
	const darkFindings = await auditWorkspaceVisualHealth(page, {
		rootSelector: '[data-approval-kind="questionnaire"]'
	});
	expect(darkFindings, `${baseName} dark visual audit`).toEqual([]);
	if (shotDir) {
		await page.screenshot({ path: path.join(shotDir, `${baseName}-dark.png`) });
	}

	// Restore light for subsequent interactions
	await page.emulateMedia({ colorScheme: 'light' });
	await page.evaluate(() => {
		document.documentElement.classList.remove('dark');
		document.documentElement.dataset.theme = 'light';
	});
}

test.describe('Workspace structured questionnaire UI (I-2343)', () => {
	test.setTimeout(90_000);

	test('desktop 1440x900 & mobile 390x844 full interactive flow, draft persistence, touch targets, and 1x visual capture', async ({
		page
	}) => {
		const h = await startQuestionnaireHarness();
		const shotDir = process.env.CAPTURE_Q_SHOTS;
		try {
			// --- Desktop 1440x900 ---
			await page.setViewportSize({ width: 1440, height: 900 });
			await signIn(page, h.webURL);
			await page.goto(`${h.webURL}/workspace/kanali?thread=th-q-1`);

			const card = page.locator('[data-approval-kind="questionnaire"]').first();
			await expect(card).toBeVisible({ timeout: 15_000 });
			await expect(card).toContainText('Antigravity asks');
			await expect(card).toContainText('Question 1 of 2');
			await expect(card).toContainText('Recommended');
			await expect(card).toContainText('PostgreSQL 17');

			// 1x Desktop Unanswered Multi-Question (Light + Dark)
			await expect(card.getByRole('button', { name: 'Next', exact: true })).toBeVisible();
			await expect(card.getByRole('button', { name: 'Submit answers' })).toHaveCount(0);
			await captureThemePair(page, shotDir, 'desktop-1440-unanswered');

			// Select Q1 option 1 ("PostgreSQL 17") -> primary CTA stays "Next", never premature Submit.
			await card.getByRole('radio', { name: /PostgreSQL 17/ }).click();
			await expect(card.getByRole('button', { name: 'Next', exact: true })).toHaveClass(
				/q-btn--primary/
			);
			await expect(card.getByRole('button', { name: 'Submit answers' })).toHaveCount(0);
			await captureThemePair(page, shotDir, 'desktop-1440-q1-answered-next');

			// Clicking Next steps to Q2 instead of submitting.
			await card.getByRole('button', { name: 'Next', exact: true }).click();
			expect(h.submittedBodies.length).toBe(0);
			await expect(card).toContainText('Question 2 of 2');
			await expect(card).toContainText('Select one or more');
			await expect(card.getByRole('button', { name: 'Back', exact: true })).toBeVisible();
			await expect(card.getByRole('button', { name: 'Skip & submit', exact: true })).toBeVisible();
			await captureThemePair(page, shotDir, 'desktop-1440-q2-unanswered');

			await card.getByRole('checkbox', { name: /Unit & race tests/ }).click();
			await card.getByRole('checkbox', { name: /Other/ }).click();
			const otherInput = card.getByRole('textbox', { name: 'Other answer' });
			await expect(otherInput).toBeFocused();
			await otherInput.fill('Canary smoke check');

			// Background SSE event must NOT wipe draft!
			h.broadcastSSE('fleet.updated', {});
			await page.waitForTimeout(150);
			await expect(otherInput).toHaveValue('Canary smoke check');

			// 1x Desktop Multi-select + Other Active (Light + Dark)
			await captureThemePair(page, shotDir, 'desktop-1440-multiselect-other');

			// Submit answers and verify exact wire payload + collapsed Answered summary.
			await card.getByRole('button', { name: 'Submit answers' }).click();
			await expect(card).toContainText('Answered', { timeout: 10_000 });
			await expect(card).toContainText('Database: PostgreSQL 17');
			await expect(card).toContainText('Verification: Unit & race tests, Canary smoke check');

			expect(h.submittedBodies.length).toBe(1);
			expect(h.submittedBodies[0]).toEqual({
				decision: 'submit',
				kind: 'questionnaire',
				answers: {
					q1: { selected: ['1'] },
					q2: { selected: ['unit'], other_text: 'Canary smoke check' }
				}
			});

			// Expand settled multi-question details and capture 1x Light + Dark.
			await card.locator('.q-settled-toggle').click();
			await expect(card.locator('dl.q-settled-list')).toBeVisible();
			await captureThemePair(page, shotDir, 'desktop-1440-answered');

			// --- Mobile 390x844 (Inbox + Inline Thread) ---
			h.resetQuestionnaire();
			await page.setViewportSize({ width: 390, height: 844 });
			await page.goto(`${h.webURL}/workspace/kanali`);

			const mobileCard = page.locator('[data-approval-kind="questionnaire"]').first();
			await expect(mobileCard).toBeVisible({ timeout: 15_000 });
			await mobileCard.scrollIntoViewIfNeeded();

			// Assert zero horizontal overflow at 390x844
			const overflow = await page.evaluate(
				() => document.documentElement.scrollWidth - window.innerWidth
			);
			expect(overflow).toBeLessThanOrEqual(0);

			// Assert every interactive control inside QuestionCard has height >= 44px on mobile
			const minHeight = await mobileCard.evaluate((el) => {
				const buttons = Array.from(el.querySelectorAll('button, input, textarea'));
				let min = Infinity;
				for (const b of buttons) {
					const rect = b.getBoundingClientRect();
					if (rect.width === 0 && rect.height === 0) continue;
					if (rect.height < min) min = rect.height;
				}
				return min;
			});
			expect(minHeight).toBeGreaterThanOrEqual(44);

			await captureThemePair(page, shotDir, 'mobile-390-inbox-unanswered');

			// Complete multi-select + Other on mobile via Next -> Back -> Submit answers
			await mobileCard.getByRole('radio', { name: /PostgreSQL 17/ }).click();
			await expect(mobileCard.getByRole('button', { name: 'Next', exact: true })).toHaveClass(
				/q-btn--primary/
			);
			await mobileCard.getByRole('button', { name: 'Next', exact: true }).click();
			await expect(mobileCard).toContainText('Question 2 of 2');
			await expect(mobileCard.getByRole('button', { name: 'Back', exact: true })).toBeVisible();
			await mobileCard.getByRole('checkbox', { name: /Unit & race tests/ }).click();
			await mobileCard.getByRole('checkbox', { name: /Other/ }).click();
			const mobOther = mobileCard.getByRole('textbox', { name: 'Other answer' });
			await mobOther.fill('Mobile canary');
			await captureThemePair(page, shotDir, 'mobile-390-multiselect-other');

			await mobileCard.getByRole('button', { name: 'Submit answers' }).click();
			await page.goto(`${h.webURL}/workspace/kanali?thread=th-q-1`);
			const mobAnswered = page.locator('[data-approval-kind="questionnaire"]').first();
			await expect(mobAnswered).toContainText('Answered', { timeout: 10_000 });
			await captureThemePair(page, shotDir, 'mobile-390-answered');
		} finally {
			await h.close();
		}
	});
});
