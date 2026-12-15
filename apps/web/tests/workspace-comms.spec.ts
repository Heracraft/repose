// End-to-end browser verification of Workspace inter-agent messaging, live SSE
// relay events, in-thread PeerMessageCard + PeerSendCard, full-canvas Agent Comms
// view (All activity, Broadcasts, 1-to-1 pair conversations, human composer),
// and compact Inspector AgentRelayPanel (DECISIONS I-2340, I-2341, I-2342).
import { expect, test, type Page } from '@playwright/test';
import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import fs from 'node:fs';
import http, { type IncomingMessage, type ServerResponse } from 'node:http';
import net from 'node:net';
import path from 'node:path';
import type { AgentRelayResponse, RelayMessage, RelayMessageStatus } from '../src/lib/workspace/types';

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

async function readBody(req: IncomingMessage): Promise<string> {
	const chunks: Buffer[] = [];
	for await (const chunk of req) {
		chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
	}
	return Buffer.concat(chunks).toString('utf8');
}

interface CommsHarness {
	webURL: string;
	projectId: string;
	sendRequests: Array<{ to?: string; targets?: string[]; text: string; reply_to?: string }>;
	broadcastSSE: (eventType: string, payload: unknown) => void;
	setRelayEnabled: (enabled: boolean) => void;
	close: () => Promise<void>;
}

async function startCommsHarness(): Promise<CommsHarness> {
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
			title: 'Coordinate gateway latency investigation',
			agent: 'agy',
			model: 'gemini-3-pro',
			worktree: '/home/dev/kanali',
			branch: 'main',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: true,
			settled: false,
			diff_additions: 14,
			diff_deletions: 3,
			turn_count: 1,
			context_tokens: 24100,
			output_tokens: 940,
			created_at: iso(-600),
			updated_at: iso(-30),
			turns: [
				{
					id: 'turn-cond-1',
					index: 0,
					prompt: 'Ask codex-tests to run the retry-backoff race suite and report back.',
					created_at: iso(-300),
					duration_ms: 3420,
					steps: [
						{
							id: 'step-read-1',
							kind: 'read',
							label: 'Read internal/gateway/transport.go',
							file_path: 'internal/gateway/transport.go',
							status: 'ok',
							duration_ms: 110
						},
						{
							id: 'step-send-1',
							kind: 'other',
							label: 'repose-agents: agent_send',
							detail: JSON.stringify({
								to: 'codex-tests',
								text: 'Run go test -race ./internal/retry/... on fix/retry-backoff and report any failures.'
							}),
							output: JSON.stringify({
								msg_id: 'msg-101',
								to: 'ws-codex002',
								to_name: 'codex-tests',
								state: 'queued',
								queue_position: 1
							}),
							status: 'ok',
							duration_ms: 22
						}
					],
					blocks: [
						{ kind: 'step', step_id: 'step-read-1' },
						{ kind: 'step', step_id: 'step-send-1' },
						{
							kind: 'text',
							text: 'Dispatched the race test run to `codex-tests`. Waiting for results before adjusting the gateway idle timeout.'
						}
					],
					assistant_md:
						'Dispatched the race test run to `codex-tests`. Waiting for results before adjusting the gateway idle timeout.',
					streaming: false,
					edited_files: [],
					context_tokens: 24100,
					output_tokens: 940
				}
			],
			queue: [],
			pending_approvals: []
		},
		{
			id: 'thr-codex-tests',
			machine: slug,
			title: 'Verify retry-backoff race tests',
			agent: 'codex',
			model: 'gpt-5.4',
			worktree: '/home/dev/kanali-retry',
			branch: 'fix/retry-backoff',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 4,
			diff_deletions: 1,
			turn_count: 1,
			context_tokens: 15800,
			output_tokens: 510,
			created_at: iso(-500),
			updated_at: iso(-20),
			turns: [
				{
					id: 'turn-codex-1',
					index: 0,
					prompt: 'Run go test -race ./internal/retry/... on fix/retry-backoff and report any failures.',
					peer_origin: {
						msg_id: 'msg-101',
						from_id: 'ws-conductor01',
						from_name: 'conductor',
						from_agent: 'agy',
						from_thread_id: 'thr-conductor',
						from_branch: 'main',
						received_at: iso(-280)
					},
					created_at: iso(-280),
					duration_ms: 4820,
					steps: [
						{
							id: 'step-codex-bash',
							kind: 'bash',
							label: 'Run go test -race ./internal/retry/...',
							detail: 'go test -race -count=1 ./internal/retry/...',
							output: 'ok  \tgithub.com/heracraft/repose/internal/retry\t1.92s',
							status: 'ok',
							duration_ms: 1920
						},
						{
							id: 'step-codex-reply',
							kind: 'other',
							label: 'repose-agents: agent_send',
							detail: JSON.stringify({
								to: 'conductor',
								reply_to: 'msg-101',
								text: 'All 42 race tests passed on fix/retry-backoff with zero contention.'
							}),
							output: JSON.stringify({
								msg_id: 'msg-102',
								to: 'ws-conductor01',
								to_name: 'conductor',
								state: 'woke'
							}),
							status: 'ok',
							duration_ms: 19
						}
					],
					blocks: [
						{ kind: 'step', step_id: 'step-codex-bash' },
						{ kind: 'step', step_id: 'step-codex-reply' },
						{
							kind: 'text',
							text: 'Completed `go test -race ./internal/retry/...` across 42 tests with zero data races and sent the summary back to `conductor`.'
						}
					],
					assistant_md:
						'Completed `go test -race ./internal/retry/...` across 42 tests with zero data races and sent the summary back to `conductor`.',
					streaming: false,
					edited_files: [],
					context_tokens: 15800,
					output_tokens: 510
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
				agent: 'agy',
				name: 'conductor',
				title: 'Coordinate gateway latency investigation',
				dir: 'kanali',
				branch: 'main',
				terminal: 'workspace',
				state: 'working',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-conductor'
			},
			{
				id: 'ws-codex002',
				agent: 'codex',
				name: 'codex-tests',
				title: 'Verify retry-backoff race tests',
				dir: 'kanali-retry',
				branch: 'fix/retry-backoff',
				terminal: 'workspace',
				state: 'idle',
				reach: 'workspace',
				can_send: true,
				thread_id: 'thr-codex-tests'
			},
			{
				id: 'tmux-claude03',
				agent: 'claude',
				name: 'claude-ops',
				dir: 'kanali',
				branch: 'ops/deploy',
				pane: '%2',
				terminal: 'tmux',
				state: 'idle',
				reach: 'typed',
				can_send: true
			}
		],
		messages: [
			{
				id: 'bcast-100',
				broadcast_id: 'bcast-100',
				is_broadcast: true,
				to_all: true,
				from: 'ws-conductor01',
				from_name: 'conductor',
				from_agent: 'agy',
				from_thread_id: 'thr-conductor',
				from_branch: 'main',
				to: '@all',
				to_name: 'All peers (2)',
				recipients: [
					{
						id: 'ws-codex002',
						name: 'codex-tests',
						agent: 'codex',
						thread_id: 'thr-codex-tests',
						status: 'delivered'
					},
					{
						id: 'tmux-claude03',
						name: 'claude-ops',
						agent: 'claude',
						status: 'delivered'
					}
				],
				timestamp: iso(-360),
				preview: 'Schema freeze on relay SSE events. codex-tests owns retry race checks; claude-ops holds staging deploy.',
				body: 'Schema freeze on relay SSE events. codex-tests owns retry race checks; claude-ops holds staging deploy.',
				status: 'delivered',
				thread_id: 'thr-conductor'
			},
			{
				id: 'msg-101',
				from: 'ws-conductor01',
				from_name: 'conductor',
				from_agent: 'agy',
				from_thread_id: 'thr-conductor',
				from_branch: 'main',
				to: 'ws-codex002',
				to_name: 'codex-tests',
				to_agent: 'codex',
				to_thread_id: 'thr-codex-tests',
				to_branch: 'fix/retry-backoff',
				timestamp: iso(-280),
				preview: 'Run go test -race ./internal/retry/... on fix/retry-backoff and report any failures.',
				body: 'Run go test -race ./internal/retry/... on fix/retry-backoff and report any failures.',
				status: 'queued',
				thread_id: 'thr-conductor'
			},
			{
				id: 'msg-102',
				from: 'ws-codex002',
				from_name: 'codex-tests',
				from_agent: 'codex',
				from_thread_id: 'thr-codex-tests',
				from_branch: 'fix/retry-backoff',
				to: 'ws-conductor01',
				to_name: 'conductor',
				to_agent: 'agy',
				to_thread_id: 'thr-conductor',
				to_branch: 'main',
				timestamp: iso(-210),
				preview: 'All 42 race tests passed on fix/retry-backoff with zero contention.',
				body: 'All 42 race tests passed on fix/retry-backoff with zero contention.',
				reply_to: 'msg-101',
				status: 'woke',
				thread_id: 'thr-conductor'
			}
		],
		subagents: []
	};

	const sseClients = new Set<ServerResponse>();
	const sendRequests: CommsHarness['sendRequests'] = [];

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

	let msgSeq = 200;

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
		if (
			pathname === '/v1/billing' ||
			pathname === '/v1/hosts' ||
			pathname === '/v1/connectors' ||
			/^\/v1\/projects\/[^/]+\/(connectors|grants|webhooks|triggers|trigger-runs|snapshots)$/.test(
				pathname
			)
		) {
			sendJSON(req, res, 200, pathname === '/v1/billing' ? { plan: 'pro' } : []);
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
			if (sub === 'agents/relay/send' && req.method === 'POST') {
				const body = JSON.parse((await readBody(req)) || '{}') as {
					to?: string;
					targets?: string[];
					text: string;
					reply_to?: string;
				};
				sendRequests.push(body);
				const id = `msg-${++msgSeq}`;
				const isBcast = body.to === '@all' || (Array.isArray(body.targets) && body.targets.length > 1);
				if (isBcast) {
					const recipients = relayState.peers.map((p) => ({
						id: p.id,
						name: p.name,
						agent: p.agent,
						thread_id: p.thread_id,
						status: 'delivered' as const
					}));
					const msg = {
						id,
						broadcast_id: id,
						is_broadcast: true,
						to_all: true,
						from: 'workspace',
						from_name: 'You',
						to: '@all',
						to_name: `All peers (${recipients.length})`,
						recipients,
						timestamp: new Date().toISOString(),
						preview: body.text,
						body: body.text,
						reply_to: body.reply_to,
						status: 'delivered' as const
					};
					relayState.messages.push(msg);
					broadcastSSE('relay.message', msg);
					sendJSON(req, res, 200, {
						ok: true,
						msg_id: id,
						to: '@all',
						to_name: msg.to_name,
						status: 'delivered',
						broadcast: true,
						recipients,
						message: msg
					});
					return;
				}

				const target = relayState.peers.find((p) => p.id === body.to || p.name === body.to);
				const msg = {
					id,
					from: 'workspace',
					from_name: 'You',
					to: target?.id || body.to || '',
					to_name: target?.name || body.to || '',
					to_agent: target?.agent,
					to_thread_id: target?.thread_id,
					to_branch: target?.branch,
					timestamp: new Date().toISOString(),
					preview: body.text,
					body: body.text,
					reply_to: body.reply_to,
					status: 'delivered' as const,
					thread_id: target?.thread_id
				};
				relayState.messages.push(msg);
				broadcastSSE('relay.message', msg);
				sendJSON(req, res, 200, {
					ok: true,
					msg_id: id,
					to: msg.to,
					to_name: msg.to_name,
					status: 'delivered',
					thread_id: msg.to_thread_id,
					message: msg
				});
				return;
			}
			if (sub === 'agents') {
				sendJSON(req, res, 200, {
					agents: [
						{
							kind: 'agy',
							label: 'Antigravity',
							installed: true,
							default_model: 'gemini-3-pro',
							models: [{ id: 'gemini-3-pro', label: 'Gemini 3 Pro' }]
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
		sendRequests,
		broadcastSSE,
		setRelayEnabled(enabled: boolean) {
			relayState.relay_enabled = enabled;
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

test.describe('Workspace Agent Comms UI & live SSE relay delivery (I-2340..I-2342)', () => {
	test.setTimeout(90_000);

	test('renders in-thread PeerMessageCard + PeerSendCard, full-canvas Agent Comms with live SSE & broadcast, and compact Inspector summary', async ({
		page
	}) => {
		const h = await startCommsHarness();
		const shotDir = process.env.COMMS_SCREENSHOT_DIR || '';
		if (shotDir) {
			fs.mkdirSync(shotDir, { recursive: true });
		}
		const snap = async (name: string) => {
			if (!shotDir) return;
			await page.screenshot({ path: path.join(shotDir, `${name}.png`), fullPage: false });
		};

		const pageErrors: string[] = [];
		page.on('pageerror', (err) => pageErrors.push(err.message));

		try {
			await page.setViewportSize({ width: 1440, height: 900 });
			await signInOnHarness(page, h.webURL);
			await page.goto(`${h.webURL}/workspace/kanali`);

			// 1. In-thread outgoing PeerSendCard on thr-conductor with live SSE delivery upgrade.
			const sendCard = page.getByTestId('peer-send-card');
			await expect(sendCard).toBeVisible({ timeout: 10_000 });
			await expect(sendCard).toContainText('codex-tests');
			await expect(sendCard).toContainText('Queued');

			// Stream a live SSE relay.delivery upgrade (queued -> woke) without reload.
			h.broadcastSSE('relay.delivery', { id: 'msg-101', status: 'woke' });
			await expect(sendCard).toContainText('Woke', { timeout: 5_000 });

			// 2. Click "Open thread" on PeerSendCard -> jumps to thr-codex-tests showing PeerMessageCard + outgoing reply PeerSendCard.
			await sendCard.getByRole('button', { name: 'Open thread' }).click();
			const msgCard = page.getByTestId('peer-message-card');
			await expect(msgCard).toBeVisible({ timeout: 10_000 });
			await expect(msgCard).toContainText('conductor');
			await expect(msgCard).toContainText('Run go test -race ./internal/retry/...');
			await expect(page.getByTestId('peer-send-card')).toContainText('conductor');

			// Capture desktop 1x screenshots of in-thread PeerMessageCard + PeerSendCard (light + dark).
			await setColorTheme(page, 'light');
			await snap('desktop-1440-light-thread-cards');
			await setColorTheme(page, 'dark');
			await snap('desktop-1440-dark-thread-cards');

			// 3. Stream an own-origin (workspace) message first -> must NOT increment unread badge.
			h.broadcastSSE('relay.message', {
				id: 'msg-own-check',
				from: 'workspace',
				from_name: 'You',
				to: 'ws-conductor01',
				to_name: 'conductor',
				to_agent: 'agy',
				to_thread_id: 'thr-conductor',
				timestamp: new Date().toISOString(),
				preview: 'Own steering note should not trigger unread badge.',
				body: 'Own steering note should not trigger unread badge.',
				status: 'delivered'
			});
			await page.waitForTimeout(200);
			await expect(page.locator('.rail-comms-badge.is-unread')).toHaveCount(0);

			// Now stream a peer SSE relay.message while viewing a thread -> increments LeftRail unread badge.
			h.broadcastSSE('relay.message', {
				id: 'msg-103',
				from: 'tmux-claude03',
				from_name: 'claude-ops',
				from_agent: 'claude',
				from_branch: 'ops/deploy',
				to: 'ws-conductor01',
				to_name: 'conductor',
				to_agent: 'agy',
				to_thread_id: 'thr-conductor',
				timestamp: new Date().toISOString(),
				preview: 'Staging ALB idle timeout confirmed at 60s. Holding deploy until keepalive patch lands.',
				body: 'Staging ALB idle timeout confirmed at 60s. Holding deploy until keepalive patch lands.',
				status: 'delivered'
			});
			await expect(page.locator('.rail-comms-badge.is-unread')).toHaveText('1', { timeout: 5_000 });

			// 4. Open dedicated full-canvas Agent Comms view from LeftRail.
			await page.locator('.rail-comms-btn').click();
			const commsView = page.getByTestId('agent-comms-view');
			await expect(commsView).toBeVisible({ timeout: 5_000 });
			await expect(commsView).toContainText('All activity');
			await expect(commsView).toContainText('Staging ALB idle timeout confirmed at 60s.');
			await expect(commsView).toContainText('conductor is working');

			// Capture desktop 1x screenshots of Agent Comms (All activity, light + dark).
			await setColorTheme(page, 'light');
			await snap('desktop-1440-light-comms-all');
			await setColorTheme(page, 'dark');
			await snap('desktop-1440-dark-comms-all');

			// 5. Switch to 1-to-1 pair conversation (codex-tests <-> conductor).
			await commsView.getByRole('button', { name: /codex-tests ↔ conductor/i }).first().click();
			await expect(commsView.locator('.comms-channel-title')).toHaveText('codex-tests ↔ conductor');
			await expect(commsView).toContainText('All 42 race tests passed');
			await expect(commsView).not.toContainText('Schema freeze on relay SSE events.');
			await setColorTheme(page, 'light');
			await snap('desktop-1440-light-comms-pair');

			// 6. From the pair conversation, choose @all in composer and send a broadcast:
			// verifies workspaceStore.commsChannel cleanly switches to Broadcasts (Svelte 5 $derived fix)
			// and persists across close/reopen.
			await commsView.locator('.comms-target-select').selectOption('@all');
			await commsView.locator('.comms-textarea').fill('Proceed with staging rollout once CI finishes.');
			await commsView.getByRole('button', { name: 'Send', exact: true }).click();
			await expect(commsView.locator('.comms-channel-title')).toHaveText('Broadcasts', {
				timeout: 5_000
			});
			await expect(commsView).toContainText('Schema freeze on relay SSE events.');
			await expect(commsView).toContainText('Proceed with staging rollout once CI finishes.', {
				timeout: 5_000
			});
			expect(h.sendRequests.at(-1)?.to).toBe('@all');
			await setColorTheme(page, 'dark');
			await snap('desktop-1440-dark-comms-broadcasts');

			// 7. Return to thread and open compact Inspector AgentRelayPanel -> click Open Comms.
			await commsView.getByRole('button', { name: 'Back to thread' }).click();
			await expect(page.getByTestId('peer-message-card')).toBeVisible();
			await page.getByRole('button', { name: 'Machine', exact: true }).click();
			await page.getByRole('button', { name: 'Machine actions' }).click();
			await page.getByRole('menuitem', { name: 'Agents' }).click();
			const relayPanel = page.getByTestId('agent-relay-panel');
			await expect(relayPanel).toBeVisible({ timeout: 5_000 });
			await expect(relayPanel).toContainText('conductor');
			await expect(relayPanel).toContainText('Workspace');
			await expect(relayPanel).toContainText('tmux');
			await setColorTheme(page, 'light');
			await snap('desktop-1440-light-inspector-relay');
			await setColorTheme(page, 'dark');
			await snap('desktop-1440-dark-inspector-relay');

			await relayPanel.getByRole('button', { name: 'Open Comms' }).first().click();
			await expect(page.getByTestId('agent-comms-view')).toBeVisible();
			// Confirm Broadcasts channel persisted in workspaceStore across close/reopen.
			await expect(page.getByTestId('agent-comms-view').locator('.comms-channel-title')).toHaveText(
				'Broadcasts'
			);

			// 8. Verify responsive 390x844 mobile viewport in both light and dark themes.
			await page.setViewportSize({ width: 390, height: 844 });
			await page.waitForTimeout(200);
			const mobComms = page.getByTestId('agent-comms-view');
			await expect(mobComms).toBeVisible();
			const overflowX = await page.evaluate(
				() => document.documentElement.scrollWidth - window.innerWidth
			);
			expect(overflowX).toBeLessThanOrEqual(2);
			// Open mobile Peers drawer and exit cleanly via its Close button (P1-7 regression).
			await mobComms.getByRole('button', { name: /Peers \(3\)/ }).click();
			const closePeersBtn = mobComms.getByRole('button', { name: 'Back to messages' });
			await expect(closePeersBtn).toBeVisible();
			await closePeersBtn.click();
			await expect(closePeersBtn).toBeHidden();

			// Capture mobile Comms in light and dark themes.
			await setColorTheme(page, 'light');
			await snap('mobile-390-light-comms');
			await setColorTheme(page, 'dark');
			await snap('mobile-390-dark-comms');

			// Back to thread on mobile via TopHeader Comms toggle (single header back affordance).
			await page.getByRole('button', { name: 'Back to thread' }).click();
			await expect(page.getByTestId('peer-message-card')).toBeVisible();
			await setColorTheme(page, 'light');
			await snap('mobile-390-light-thread-cards');
			await setColorTheme(page, 'dark');
			await snap('mobile-390-dark-thread-cards');

			// 9. Verify relay_enabled: false consistently disables composers in both Comms and Inspector.
			await page.setViewportSize({ width: 1440, height: 900 });
			h.setRelayEnabled(false);
			await page.locator('.rail-comms-btn').click();
			const commsOff = page.getByTestId('agent-comms-view');
			await commsOff.getByRole('button', { name: 'Refresh peer messages' }).click();
			await expect(commsOff).toContainText('Relay off', { timeout: 5_000 });
			await expect(commsOff.locator('.comms-textarea')).toBeDisabled();
			await expect(commsOff.locator('.comms-textarea')).toHaveAttribute(
				'placeholder',
				'Agent relay is turned off on this machine'
			);
			await expect(commsOff.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
			await expect(commsOff.locator('.comms-target-select')).toBeDisabled();
			await commsOff.getByRole('button', { name: 'Back to thread' }).click();
			const inspectorOff = page.getByTestId('agent-relay-panel');
			await expect(inspectorOff).toBeVisible({ timeout: 5_000 });
			await expect(inspectorOff.locator('.ar-textarea')).toBeDisabled();
			await expect(inspectorOff.locator('.ar-textarea')).toHaveAttribute(
				'placeholder',
				'Agent relay is turned off on this machine'
			);
			await expect(inspectorOff.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
			await expect(inspectorOff.locator('.ar-select')).toBeDisabled();

			expect(pageErrors).toEqual([]);
		} finally {
			await h.close();
		}
	});
});
