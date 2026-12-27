// End-to-end browser verification of Workspace inline thought-style peer message
// disclosures (incoming peer turns, outgoing agent_send & @all broadcasts with
// live SSE delivery updates, mid-turn agent_wait replies & turn_ended notices)
// and removal of standalone Agent Comms & Inspector Agents chrome (DECISIONS I-2347).
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import type { AgentRelayResponse, RelayMessage, RelayMessageStatus } from '../src/lib/workspace/types';
import { auditWorkspaceVisualHealth } from './helpers/workspaceVisualAudit';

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

interface InlinePeerHarness {
	webURL: string;
	projectId: string;
	broadcastSSE: (eventType: string, payload: unknown) => void;
	close: () => Promise<void>;
}

async function startInlinePeerHarness(): Promise<InlinePeerHarness> {
	const logtoEndpoint = process.env.PUBLIC_LOGTO_ENDPOINT;
	if (!logtoEndpoint) {
		throw new Error('PUBLIC_LOGTO_ENDPOINT is required (run through Playwright global-setup)');
	}

	const webPort = await freePort();
	const apiPort = await freePort();
	const webURL = `http://127.0.0.1:${webPort}`;
	const projectId = '01970000-0000-7000-8000-000000000099';
	const slug = 'kanali';
	const now = Date.now();
	const iso = (offsetSec: number) => new Date(now + offsetSec * 1000).toISOString();

	const project = {
		id: projectId,
		slug,
		name: slug,
		state: 'running',
		class: 'xl',
		volume_bytes: 80 * 1024 ** 3,
		disk_used_bytes: 14 * 1024 ** 3,
		mem_used_bytes: 3 * 1024 ** 3,
		keep_awake: false,
		created_at: iso(-3600),
		updated_at: iso(-5)
	};

	const threads = [
		{
			id: 'thr-conductor',
			machine: slug,
			title: 'Coordinate OAuth token refresh fix',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '/home/dev/kanali',
			branch: 'main',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: true,
			settled: false,
			diff_additions: 24,
			diff_deletions: 7,
			turn_count: 1,
			context_tokens: 28400,
			output_tokens: 1120,
			created_at: iso(-600),
			updated_at: iso(-15),
			turns: [
				{
					id: 'turn-cond-1',
					index: 0,
					prompt:
						'Found a lock-ordering race in `RefreshToken` when two requests renew simultaneously. Should I serialize behind a per-session `singleflight.Group` before touching the cache invalidation path?',
					peer_origin: {
						msg_id: 'msg-200',
						from_id: 'ws-auth01',
						from_name: 'auth-builder',
						from_agent: 'claude',
						from_thread_id: 'thr-auth-builder',
						from_branch: 'fix/oauth-refresh',
						received_at: iso(-180)
					},
					created_at: iso(-180),
					duration_ms: 8640,
					steps: [
						{
							id: 'step-think-1',
							kind: 'think',
							label: 'Thought',
							output:
								'Using singleflight keyed by session ID avoids holding the global token-store mutex across network round trips. Let auth-builder land the singleflight guard first, broadcast the contract freeze to all peers so perf-profiler and docs-writer stay aligned, then wait for auth-builder to confirm tests are green.',
							status: 'ok',
							duration_ms: 4000
						},
						{
							id: 'step-send-direct',
							kind: 'other',
							label: 'repose-agents: agent_send',
							detail: JSON.stringify({
								to: 'auth-builder',
								reply_to: 'msg-200',
								text: 'Yes, use singleflight keyed by session ID so we never hold the store mutex during token exchange. Run `go test -race ./internal/auth/...` and reply when green.'
							}),
							output: JSON.stringify({
								msg_id: 'msg-201',
								to: 'ws-auth01',
								to_name: 'auth-builder',
								state: 'queued',
								queue_position: 1
							}),
							status: 'ok',
							duration_ms: 18
						},
						{
							id: 'step-send-bcast',
							kind: 'other',
							label: 'repose-agents: agent_send',
							detail: JSON.stringify({
								to: '@all',
								text: 'Contract freeze: `RefreshToken` stays idempotent behind per-session singleflight. Hold benchmarks and docs updates until `auth-builder` reports green.'
							}),
							output: JSON.stringify({
								msg_id: 'bcast-200',
								to: '@all',
								broadcast: true,
								recipients: [
									{ to: 'ws-auth01', to_name: 'auth-builder', state: 'replied' },
									{ to: 'ws-perf02', to_name: 'perf-profiler', state: 'queued' },
									{ to: 'ws-docs03', to_name: 'docs-writer', state: 'delivered' }
								]
							}),
							status: 'ok',
							duration_ms: 24
						},
						{
							id: 'step-wait-reply',
							kind: 'other',
							label: 'repose-agents: agent_wait',
							detail: JSON.stringify({ from: 'auth-builder', timeout_s: 45 }),
							output: JSON.stringify({
								kind: 'message',
								from: 'ws-auth01',
								from_name: 'auth-builder',
								msg_id: 'msg-202',
								reply_to: 'msg-201',
								text: 'Singleflight guard is in place on `fix/oauth-refresh`. All 28 `go test -race ./internal/auth/...` tests passed with zero contention.'
							}),
							status: 'ok',
							duration_ms: 4120
						}
					],
					blocks: [
						{ kind: 'step', step_id: 'step-think-1' },
						{ kind: 'step', step_id: 'step-send-direct' },
						{ kind: 'step', step_id: 'step-send-bcast' },
						{ kind: 'step', step_id: 'step-wait-reply' },
						{
							kind: 'text',
							text: 'Confirmed with `auth-builder`: the per-session `singleflight.Group` fix is green across all 28 race tests on `fix/oauth-refresh`. Ready to run the benchmark pass next.'
						}
					],
					assistant_md:
						'Confirmed with `auth-builder`: the per-session `singleflight.Group` fix is green across all 28 race tests on `fix/oauth-refresh`. Ready to run the benchmark pass next.',
					streaming: false,
					edited_files: [],
					context_tokens: 28400,
					output_tokens: 1120
				}
			],
			queue: [],
			pending_approvals: []
		},
		{
			id: 'thr-auth-builder',
			machine: slug,
			title: 'Fix OAuth token refresh race',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '/home/dev/kanali-auth',
			branch: 'fix/oauth-refresh',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 48,
			diff_deletions: 12,
			turn_count: 1,
			context_tokens: 19200,
			output_tokens: 680,
			created_at: iso(-500),
			updated_at: iso(-20),
			turns: [
				{
					id: 'turn-auth-1',
					index: 0,
					prompt:
						'Yes—use singleflight keyed by session ID so we never hold the store mutex during token exchange. Run `go test -race ./internal/auth/...` and reply when green.',
					peer_origin: {
						msg_id: 'msg-201',
						from_id: 'ws-conductor01',
						from_name: 'conductor',
						from_agent: 'claude',
						from_thread_id: 'thr-conductor',
						from_branch: 'main',
						reply_to: 'msg-200',
						received_at: iso(-120)
					},
					created_at: iso(-120),
					duration_ms: 5210,
					steps: [
						{
							id: 'step-auth-wait-timeout',
							kind: 'other',
							label: 'repose-agents: agent_wait',
							detail: JSON.stringify({ block: false }),
							output: JSON.stringify({ kind: 'timeout', hint: 'no unread messages' }),
							status: 'ok',
							duration_ms: 8
						},
						{
							id: 'step-auth-wait-ended',
							kind: 'other',
							label: 'repose-agents: agent_wait',
							detail: JSON.stringify({ from: 'perf-profiler' }),
							output: JSON.stringify({
								kind: 'turn_ended',
								from: 'ws-perf02',
								from_name: 'perf-profiler'
							}),
							status: 'ok',
							duration_ms: 110
						}
					],
					blocks: [
						{ kind: 'step', step_id: 'step-auth-wait-timeout' },
						{ kind: 'step', step_id: 'step-auth-wait-ended' },
						{
							kind: 'text',
							text: 'Landed the per-session `singleflight.Group` wrapper and verified all 28 race tests pass.'
						}
					],
					assistant_md:
						'Landed the per-session `singleflight.Group` wrapper and verified all 28 race tests pass.',
					streaming: false,
					edited_files: [],
					context_tokens: 19200,
					output_tokens: 680
				}
			],
			queue: [],
			pending_approvals: []
		},
		{
			id: 'thr-perf-profiler',
			machine: slug,
			title: 'Profile refresh lock contention',
			agent: 'codex',
			model: 'gpt-5.4',
			worktree: '/home/dev/kanali-perf',
			branch: 'perf/auth-bench',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 8200,
			output_tokens: 310,
			created_at: iso(-420),
			updated_at: iso(-40),
			turns: [
				{
					id: 'turn-perf-1',
					index: 0,
					prompt: 'Standing by for the singleflight patch.',
					created_at: iso(-420),
					steps: [],
					assistant_md: 'Ready to run the refresh contention benchmarks.',
					streaming: false,
					edited_files: [],
					context_tokens: 8200,
					output_tokens: 310
				}
			],
			queue: [],
			pending_approvals: []
		}
	];

	const relayState: AgentRelayResponse = {
		machine: slug,
		relay_available: true,
		relay_enabled: true,
		peers: [
			{
				id: 'ws-conductor01',
				agent: 'claude',
				name: 'conductor',
				title: 'Coordinate OAuth token refresh fix',
				dir: 'kanali',
				branch: 'main',
				terminal: 'workspace',
				state: 'idle',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-conductor'
			},
			{
				id: 'ws-auth01',
				agent: 'claude',
				name: 'auth-builder',
				title: 'Fix OAuth token refresh race',
				dir: 'kanali-auth',
				branch: 'fix/oauth-refresh',
				terminal: 'workspace',
				state: 'idle',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-auth-builder'
			},
			{
				id: 'ws-perf02',
				agent: 'codex',
				name: 'perf-profiler',
				title: 'Profile refresh lock contention',
				dir: 'kanali-perf',
				branch: 'perf/auth-bench',
				terminal: 'workspace',
				state: 'working',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-perf-profiler'
			},
			{
				id: 'tmux-docs03',
				agent: 'opencode',
				name: 'docs-writer',
				dir: 'kanali',
				branch: 'docs/oauth',
				pane: '%2',
				terminal: 'tmux',
				state: 'idle',
				reach: 'typed',
				can_send: true
			}
		],
		messages: [
			{
				id: 'msg-201',
				from: 'ws-conductor01',
				from_name: 'conductor',
				from_agent: 'claude',
				from_thread_id: 'thr-conductor',
				from_branch: 'main',
				to: 'ws-auth01',
				to_name: 'auth-builder',
				to_agent: 'claude',
				to_thread_id: 'thr-auth-builder',
				to_branch: 'fix/oauth-refresh',
				timestamp: iso(-140),
				preview: 'Use singleflight keyed by session ID',
				body: 'Yes—use singleflight keyed by session ID so we never hold the store mutex during token exchange.',
				reply_to: 'msg-200',
				status: 'queued',
				thread_id: 'thr-conductor'
			},
			{
				id: 'bcast-200',
				broadcast_id: 'bcast-200',
				is_broadcast: true,
				to_all: true,
				from: 'ws-conductor01',
				from_name: 'conductor',
				from_agent: 'claude',
				from_thread_id: 'thr-conductor',
				from_branch: 'main',
				to: '@all',
				to_name: '3 peers',
				recipients: [
					{
						id: 'ws-auth01',
						name: 'auth-builder',
						agent: 'claude',
						thread_id: 'thr-auth-builder',
						status: 'replied'
					},
					{
						id: 'ws-perf02',
						name: 'perf-profiler',
						agent: 'codex',
						thread_id: 'thr-perf-profiler',
						status: 'queued'
					},
					{
						id: 'tmux-docs03',
						name: 'docs-writer',
						agent: 'opencode',
						status: 'delivered'
					}
				],
				timestamp: iso(-130),
				preview: 'Contract freeze: RefreshToken stays idempotent behind per-session singleflight.',
				body: 'Contract freeze: `RefreshToken` stays idempotent behind per-session singleflight. Hold benchmarks and docs updates until `auth-builder` reports green.',
				status: 'delivered',
				thread_id: 'thr-conductor'
			}
		],
		subagents: []
	};

	const sseClients = new Set<ServerResponse>();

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

	const broadcastSSE = (eventType: string, payload: unknown) => {
		if (eventType === 'relay.message' && payload && typeof payload === 'object') {
			const incoming = payload as RelayMessage;
			if (!relayState.messages.some((m) => m.id === incoming.id)) {
				relayState.messages.push(incoming);
			}
		}
		if (eventType === 'relay.delivery' && payload && typeof payload === 'object') {
			const upd = payload as { id?: string; status?: RelayMessageStatus };
			const found = relayState.messages.find((m) => m.id === upd.id);
			if (found && upd.status) {
				found.status = upd.status;
			}
		}
		const frame = `event: ${eventType}\ndata: ${JSON.stringify({ type: eventType, machine: slug, payload })}\n\n`;
		for (const client of sseClients) {
			client.write(frame);
		}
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
				plan: 'pro',
				billing: { status: 'active' }
			});
			return;
		}
		if (pathname === '/v1/projects' && req.method === 'GET') {
			sendJSON(req, res, 200, [project]);
			return;
		}
		if (pathname === `/v1/projects/${projectId}` && req.method === 'GET') {
			sendJSON(req, res, 200, project);
			return;
		}
		if (pathname === '/v1/questions' || pathname === `/v1/projects/${projectId}/questions`) {
			sendJSON(req, res, 200, { questions: [] });
			return;
		}
		if (pathname === '/v1/billing') {
			sendJSON(req, res, 200, {
				subscription: {
					plan: 'pro',
					status: 'active',
					seats: 4,
					period_start: iso(-86400),
					period_end: iso(86400 * 29),
					next_billed_at: iso(86400 * 29),
					trial_end: null,
					cancel_at: null,
					scheduled_plan: null
				},
				usage: { running_gb: 2, memory_gb: 32 },
				plans: [{ id: 'pro', name: 'Pro', available: true }],
				seats: { total: 30, held: 4, free: 26, waiting: 0 },
				waitlist: null
			});
			return;
		}
		if (
			pathname === '/v1/hosts' ||
			pathname === '/v1/connectors' ||
			/^\/v1\/projects\/[^/]+\/(connectors|grants|webhooks|triggers|trigger-runs|snapshots)$/.test(
				pathname
			)
		) {
			sendJSON(req, res, 200, []);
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
					expires_at: iso(600)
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
			req.on('close', () => {
				sseClients.delete(res);
			});
			return;
		}

		const wsMatch = pathname.match(/^\/v1\/projects\/([^/]+)\/workspace\/(.*)$/);
		if (wsMatch) {
			const sub = wsMatch[2].replace(/^machines\/[^/]+\//, '');
			if (sub === 'health') {
				sendJSON(req, res, 200, { ok: true, mode: 'hosted', version: '2026.12.15.1' });
				return;
			}
			if (sub === 'threads') {
				sendJSON(req, res, 200, { threads });
				return;
			}
			const tMatch = sub.match(/^threads\/([^/]+)$/);
			if (tMatch) {
				const found = threads.find((t) => t.id === tMatch[1]);
				if (!found) {
					sendJSON(req, res, 404, { error: 'thread not found', code: 'not_found' });
					return;
				}
				sendJSON(req, res, 200, { thread: found });
				return;
			}
			if (sub === 'agents/relay' && req.method === 'GET') {
				sendJSON(req, res, 200, relayState);
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{
							kind: 'claude',
							label: 'Claude Code',
							installed: true,
							default_model: 'claude-sonnet-4-6',
							models: [{ id: 'claude-sonnet-4-6', label: 'Claude Sonnet 4.6' }]
						},
						{
							kind: 'codex',
							label: 'Codex',
							installed: true,
							default_model: 'gpt-5.4',
							models: [{ id: 'gpt-5.4', label: 'GPT-5.4' }]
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
		projectId,
		broadcastSSE,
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
			apiServer.closeAllConnections();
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

async function setColorTheme(page: Page, mode: 'light' | 'dark'): Promise<void> {
	await page.evaluate((m) => {
		localStorage.setItem('repose.theme', m);
		document.documentElement.dataset.theme = m;
		document.documentElement.style.colorScheme = m;
	}, mode);
	await page.waitForTimeout(150);
}

test.describe('Workspace inline thought-style peer disclosures (I-2347)', () => {
	test.setTimeout(90_000);

	test('renders collapsed-by-default inline peer disclosures, live SSE delivery status, thread jump, and zero Comms/Inspector Agents chrome', async ({
		page
	}) => {
		const h = await startInlinePeerHarness();
		const shotDir = process.env.COMMS_SCREENSHOT_DIR || '';
		if (shotDir) {
			fs.mkdirSync(shotDir, { recursive: true });
		}
		const snap = async (name: string) => {
			if (!shotDir) return;
			const vp = page.viewportSize();
			if (vp) {
				await page.mouse.move(vp.width - 8, 8);
				await page.waitForTimeout(120);
			}
			await page.screenshot({ path: path.join(shotDir, `${name}.png`), fullPage: false });
		};

		const pageErrors: string[] = [];
		page.on('pageerror', (err) => pageErrors.push(err.message));

		try {
			await page.setViewportSize({ width: 1440, height: 900 });
			await signInOnHarness(page, h.webURL);
			await page.goto(`${h.webURL}/workspace/kanali`);

			// 1. Verify standalone Agent Comms & Inspector Agents chrome are completely gone.
			const msgDisclosure = page.getByTestId('peer-message-card');
			await expect(msgDisclosure).toBeVisible({ timeout: 10_000 });
			await expect(page.locator('.rail-comms-btn')).toHaveCount(0);
			await expect(page.locator('.comms-hdr-btn')).toHaveCount(0);
			await expect(page.getByTestId('agent-comms-view')).toHaveCount(0);
			await expect(page.getByTestId('agent-relay-panel')).toHaveCount(0);
			await expect(page.getByRole('button', { name: /Agent Comms|Comms/i })).toHaveCount(0);

			// 2. Verify all four inline peer disclosures render alongside the thinking block and start COLLAPSED by default.
			const sendCards = page.getByTestId('peer-send-card');
			const waitCard = page.getByTestId('peer-wait-card');
			await expect(sendCards).toHaveCount(2);
			await expect(waitCard).toHaveCount(1);
			await expect(page.getByTestId('peer-fold-body')).toHaveCount(0);

			await expect(msgDisclosure).toContainText('Message from');
			// The sender's thread is called by its title, as in the rail (I-2655).
			await expect(msgDisclosure).toContainText('Fix OAuth token refresh race');
			await expect(sendCards.nth(0)).toContainText('Sent to');
			await expect(sendCards.nth(0)).toContainText('auth-builder');
			await expect(sendCards.nth(0)).toContainText('Queued');
			await expect(sendCards.nth(1)).toContainText('Broadcast to');
			await expect(sendCards.nth(1)).toContainText('3 peers');
			await expect(sendCards.nth(1)).toContainText('Delivered');
			await expect(waitCard).toContainText('Reply from');
			await expect(waitCard).toContainText('auth-builder');

			// 3. Stream live SSE relay.delivery upgrade (queued -> replied) without reload.
			h.broadcastSSE('relay.delivery', { id: 'msg-201', status: 'replied' });
			await expect(sendCards.nth(0)).toContainText('Replied', { timeout: 5_000 });

			// Capture desktop 1x collapsed screenshots (light + dark) and run visual audit.
			await setColorTheme(page, 'light');
			expect(await auditWorkspaceVisualHealth(page)).toEqual([]);
			await snap('desktop-1440-light-collapsed');

			await setColorTheme(page, 'dark');
			expect(await auditWorkspaceVisualHealth(page)).toEqual([]);
			await snap('desktop-1440-dark-collapsed');

			// 4. Expand all inline peer disclosures AND the thinking block to verify clean borderless prose.
			await msgDisclosure.getByTestId('peer-fold-toggle').click();
			await page.locator('.step-trigger').first().click();
			await sendCards.nth(0).getByTestId('peer-fold-toggle').click();
			await sendCards.nth(1).getByTestId('peer-fold-toggle').click();
			await waitCard.getByTestId('peer-fold-toggle').click();

			await expect(page.getByTestId('peer-fold-body')).toHaveCount(4);
			await expect(msgDisclosure).toContainText('Found a lock-ordering race in RefreshToken');
			await expect(sendCards.nth(0)).toContainText('use singleflight keyed by session ID');
			await expect(sendCards.nth(1)).toContainText('Recipients:');
			await expect(sendCards.nth(1)).toContainText('auth-builder (replied)');
			await expect(sendCards.nth(1)).toContainText('perf-profiler (queued)');
			await expect(sendCards.nth(1)).toContainText('docs-writer (delivered)');
			await expect(waitCard).toContainText('All 28 go test -race ./internal/auth/... tests passed');
			// Ensure raw JSON is never shown for agent_wait replies.
			await expect(waitCard).not.toContainText('"kind"');
			await expect(waitCard).not.toContainText('"reply_to"');

			// Capture desktop 1x expanded screenshots (light + dark).
			await setColorTheme(page, 'light');
			await snap('desktop-1440-light-expanded');
			await setColorTheme(page, 'dark');
			await snap('desktop-1440-dark-expanded');

			// 5. Verify mobile 390x844 (collapsed light + expanded dark) with zero horizontal overflow.
			// Switching into the mobile shell remounts AgentCanvas, starting all disclosures collapsed.
			await page.setViewportSize({ width: 390, height: 844 });
			await page.waitForTimeout(200);
			await expect(page.getByTestId('peer-fold-body')).toHaveCount(0);
			await setColorTheme(page, 'light');
			const mobCollapsedOverflow = await page.evaluate(
				() => document.documentElement.scrollWidth - window.innerWidth
			);
			expect(mobCollapsedOverflow).toBeLessThanOrEqual(2);
			await snap('mobile-390-light-collapsed');

			// Expand all peer disclosures + thinking block on mobile for the dark expanded capture.
			await msgDisclosure.getByTestId('peer-fold-toggle').click();
			await page.locator('.step-trigger').first().click();
			await sendCards.nth(0).getByTestId('peer-fold-toggle').click();
			await sendCards.nth(1).getByTestId('peer-fold-toggle').click();
			await waitCard.getByTestId('peer-fold-toggle').click();
			await expect(page.getByTestId('peer-fold-body')).toHaveCount(4);
			await setColorTheme(page, 'dark');
			const mobExpandedOverflow = await page.evaluate(
				() => document.documentElement.scrollWidth - window.innerWidth
			);
			expect(mobExpandedOverflow).toBeLessThanOrEqual(2);
			await snap('mobile-390-dark-expanded');

			// 6. Back to desktop: verify Machine Inspector overflow menu has NO Agents item.
			await page.setViewportSize({ width: 1440, height: 900 });
			await page.waitForTimeout(150);
			await page.getByRole('button', { name: 'Machine', exact: true }).click();
			await page.getByRole('button', { name: 'Machine actions' }).click();
			await expect(page.getByRole('menuitem', { name: 'Snapshots' })).toBeVisible();
			await expect(page.getByRole('menuitem', { name: 'Automations' })).toBeVisible();
			await expect(page.getByRole('menuitem', { name: 'Agents' })).toHaveCount(0);
			await page.keyboard.press('Escape');

			// 7. Click peer name link (`auth-builder`) to open their Workspace thread in the 50/50 split pane.
			await msgDisclosure.getByTestId('peer-thread-link').click();
			const splitCanvas = page.getByTestId('split-thread-canvas');
			await expect(splitCanvas.getByTestId('peer-message-card')).toContainText('Reply from', {
				timeout: 10_000
			});
			await expect(splitCanvas.getByTestId('peer-message-card')).toContainText('Coordinate OAuth token refresh fix');
			// Verify turn_ended agent_wait renders as quiet 1-line muted row, while timeout stays in WorkLogFold.
			await expect(splitCanvas.getByTestId('peer-wait-card')).toHaveCount(1);
			await expect(splitCanvas.getByTestId('peer-wait-card')).toContainText('perf-profiler');
			await expect(splitCanvas.getByTestId('peer-wait-card')).toContainText('finished turn');

			expect(pageErrors).toEqual([]);
		} finally {
			await h.close();
		}
	});
});
