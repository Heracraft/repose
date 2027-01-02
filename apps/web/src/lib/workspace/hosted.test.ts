import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

const mockGetAccessToken = vi.fn(async () => 'jwt-test-token');
vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: () => mockGetAccessToken()
}));

import * as apiClient from '$lib/api/client';
import { ApiError, isOutage } from '$lib/api/errors';
import type { Project, Question } from '$lib/api/types';
import { parsePlanLimitHolders, pickFreezeSwapOptions } from '$lib/refusal';
import { isPrivatePath, RETURN_PATHS, returnHref, safeReturnPath } from '$lib/signin';
import * as api from './api';
import {
	clearControlPlaneCaches,
	decideHostedControlPlaneQuestion,
	getControlPlaneQuestion,
	isMachineReachable,
	mapApiTriggerRunToWorkspaceRun,
	mapApiTriggerToWorkspaceTrigger,
	mintHostedBrowserViewUrl,
	parseWorkspaceErrorBody,
	pickDefaultHostedSlug,
	projectToMachine,
	questionToPendingApproval,
	rememberControlPlaneQuestions,
	waitForOp
} from './hosted';
import { renderUserPromptHtml } from './markdown';
import { resolveWorkspaceMode, workspaceMode } from './mode.svelte';
import { WorkspaceStore } from './store.svelte';

function makeProject(overrides: Partial<Project> = {}): Project {
	return {
		id: '01900000-0000-7000-8000-000000000001',
		name: 'Kanali',
		slug: 'kanali',
		remote_url: 'github.com/heracraft/kanali',
		class: 'small',
		state: 'running',
		agent_default: 'claude',
		hold_base_updates: false,
		base_version: '2026.12.01',
		config_revision_id: 'rev-1',
		volume_bytes: 20 * 1024 ** 3,
		disk_used_bytes: Math.round(4.2 * 1024 ** 3),
		mem_used_bytes: 1536 * 1024 * 1024,
		created_at: '2026-12-01T00:00:00Z',
		cost_today_cents: 0,
		cost_month_cents: 0,
		keep_awake: true,
		checkout: 'kanali',
		signals: {
			ssh_sessions: 1,
			tmux_clients: 0,
			agents: [
				{ agent: 'claude', window: 'claude', state: 'working' },
				{ agent: 'codex', window: 'codex', state: 'idle' }
			]
		},
		...overrides
	};
}

function makeQuestion(overrides: Partial<Question> = {}): Question {
	return {
		id: '01900000-0000-7000-8000-000000000099',
		project_id: '01900000-0000-7000-8000-000000000001',
		project: 'kanali',
		agent: 'claude',
		text: 'Inspect staging EKS cluster latency metrics',
		options: [],
		state: 'pending',
		answer: null,
		answered_via: null,
		created_at: '2026-12-09T20:00:00Z',
		expires_at: '2026-12-09T22:00:00Z',
		answered_at: null,
		...overrides
	};
}

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

describe('projectToMachine', () => {
	it('maps a running hosted project with signals, memory, disk, and pending approvals', () => {
		const m = projectToMachine(makeProject(), 2);
		expect(m).toEqual({
			slug: 'kanali',
			name: 'Kanali',
			state: 'running',
			resting: undefined,
			size: 'small',
			host_name: undefined,
			is_local: false,
			memory_mb: 4096,
			memory_used_mb: 1536,
			disk_gb: 20,
			disk_used_gb: 4.2,
			keep_awake: true,
			default_repo: 'kanali',
			active_ports: 0,
			pending_approvals: 2,
			active_threads: 1
		});
	});

	it('maps owned host size, vm.mem_bytes override, and frozen/paused resting tiers', () => {
		const frozen = projectToMachine(
			makeProject({
				sized: false,
				host_name: 'mac-mini',
				checkout: '',
				vm: {
					vcpus: 4,
					mem_bytes: 6144 * 1024 * 1024,
					full_vcpus: 8,
					full_mem_bytes: 12288 * 1024 * 1024,
					sized_down: true
				},
				resting: { since: '2026-12-09T18:00:00Z', tier: 'frozen' }
			})
		);
		expect(frozen.size).toBe('owned');
		expect(frozen.host_name).toBe('mac-mini');
		expect(frozen.memory_mb).toBe(6144);
		expect(frozen.default_repo).toBe('github.com/heracraft/kanali');
		expect(frozen.resting).toEqual({ since: '2026-12-09T18:00:00Z', tier: 'frozen' });
		expect(isMachineReachable(frozen)).toBe(false);

		const pausedDefault = projectToMachine(
			makeProject({
				class: 'xl',
				resting: { since: '2026-12-09T19:00:00Z' }
			})
		);
		expect(pausedDefault.memory_mb).toBe(16384);
		expect(pausedDefault.resting).toEqual({ since: '2026-12-09T19:00:00Z', tier: 'paused' });
	});

	it('picks the first running non-resting machine as hosted default', () => {
		const stopped = projectToMachine(makeProject({ slug: 'a', state: 'stopped' }));
		const frozen = projectToMachine(
			makeProject({
				slug: 'b',
				state: 'running',
				resting: { since: '2026-12-09T19:00:00Z', tier: 'frozen' }
			})
		);
		const running = projectToMachine(makeProject({ slug: 'c', state: 'running' }));
		expect(pickDefaultHostedSlug([stopped, frozen, running])).toBe('c');
		expect(pickDefaultHostedSlug([stopped, frozen])).toBe('b');
		expect(pickDefaultHostedSlug([stopped])).toBe('a');
		expect(pickDefaultHostedSlug([])).toBe('');
	});
});

describe('questionToPendingApproval', () => {
	it('maps connector grant questions', () => {
		const q = makeQuestion({
			grant: {
				connector_id: 'conn-1',
				connector: 'aws',
				kind: 'aws',
				scope: 'read-only',
				scope_description: 'Read CloudWatch metrics',
				duration_s: 14400,
				confirm: true,
				repeat: false,
				recent_grants: 0
			}
		});
		const approval = questionToPendingApproval(q, 'kanali');
		expect(approval).toEqual({
			id: q.id,
			machine: 'kanali',
			thread_id: '',
			kind: 'connector_grant',
			connector: 'aws',
			provider_kind: 'aws',
			scope: 'read-only',
			scope_description: 'Read CloudWatch metrics',
			duration_s: 14400,
			fixed_duration: true,
			confirm_web_only: true,
			agent: 'claude',
			reason: 'Inspect staging EKS cluster latency metrics',
			status: 'pending',
			created_at: q.created_at
		});
	});

	it('maps secret, free-text question, choice question, and non-pending statuses', () => {
		const secretApproval = questionToPendingApproval(
			makeQuestion({ secret: 'STRIPE_KEY', state: 'answered', answer: 'should-never-surface' }),
			'billing'
		);
		expect(secretApproval.kind).toBe('secret');
		expect(secretApproval.connector).toBe('STRIPE_KEY');
		expect(secretApproval.status).toBe('granted');
		expect(secretApproval.answer).toBeUndefined();

		const freeTextApproval = questionToPendingApproval(
			makeQuestion({
				window: 'ap-evt_52331',
				text: "DRW essay: ready for your Obsidian notes. Reply 'skip' to continue.",
				options: []
			}),
			'kanali'
		);
		expect(freeTextApproval.kind).toBe('question');
		expect(freeTextApproval.options).toBeUndefined();
		expect(freeTextApproval.agent).toBe('claude');
		expect(freeTextApproval.window).toBe('ap-evt_52331');
		expect(freeTextApproval.status).toBe('pending');

		const choiceApproval = questionToPendingApproval(
			makeQuestion({
				options: ['staging', 'prod', 'skip'],
				text: 'Which environment should I deploy to?'
			}),
			'kanali'
		);
		expect(choiceApproval.kind).toBe('question');
		expect(choiceApproval.options).toEqual(['staging', 'prod', 'skip']);

		const dismissedApproval = questionToPendingApproval(
			makeQuestion({ state: 'cancelled' }),
			'billing'
		);
		expect(dismissedApproval.kind).toBe('question');
		expect(dismissedApproval.status).toBe('denied');
	});
});

describe('workspace_unavailable error parsing & outage-bar protection', () => {
	it('parses flat workspace_unavailable 503 with pending_base_version', () => {
		const parsed = parseWorkspaceErrorBody(503, {
			error: 'Workspace is not running on this machine. Restart the machine to enable Workspace.',
			code: 'workspace_unavailable',
			pending_base_version: '2026.12.10'
		});
		expect(parsed).toEqual({
			message:
				'Workspace is not running on this machine. Restart the machine to enable Workspace.',
			code: 'workspace_unavailable',
			pendingBaseVersion: '2026.12.10'
		});
	});

	it('parses standard nested API error envelope', () => {
		const parsed = parseWorkspaceErrorBody(409, {
			error: {
				code: 'machine_not_running',
				message: 'kanali is not running'
			}
		});
		expect(parsed.code).toBe('machine_not_running');
		expect(parsed.message).toBe('kanali is not running');
	});

	it('parses FS 403/404 display_path, parent_path, and breadcrumbs metadata', () => {
		const parsed = parseWorkspaceErrorBody(403, {
			error: 'Secret and key files stay on the machine and cannot open in Workspace.',
			code: 'sensitive_file_blocked',
			display_path: '~/workspace-demo/shots/.env',
			parent_path: '/home/dev/workspace-demo/shots',
			breadcrumbs: [
				{ name: '~', path: '/home/dev' },
				{ name: 'workspace-demo', path: '/home/dev/workspace-demo' },
				{ name: 'shots', path: '/home/dev/workspace-demo/shots' },
				{ name: '.env', path: '/home/dev/workspace-demo/shots/.env' }
			]
		});
		expect(parsed.code).toBe('sensitive_file_blocked');
		expect(parsed.displayPath).toBe('~/workspace-demo/shots/.env');
		expect(parsed.parentPath).toBe('/home/dev/workspace-demo/shots');
		expect(parsed.breadcrumbs).toEqual([
			{ name: '~', path: '/home/dev' },
			{ name: 'workspace-demo', path: '/home/dev/workspace-demo' },
			{ name: 'shots', path: '/home/dev/workspace-demo/shots' },
			{ name: '.env', path: '/home/dev/workspace-demo/shots/.env' }
		]);
	});

	it('never treats workspace_unavailable, workspace_dial_failed, preview_unconfigured, or workspace_capacity 503s as global API outages', () => {
		expect(isOutage(503, 'workspace_unavailable')).toBe(false);
		expect(isOutage(503, 'workspace_dial_failed')).toBe(false);
		expect(isOutage(503, 'preview_unconfigured')).toBe(false);
		expect(isOutage(503, 'workspace_capacity')).toBe(false);
		expect(isOutage(500, 'workspace_unavailable')).toBe(true);
		expect(isOutage(503, undefined)).toBe(true);
	});
});

describe('PRIVATE_PATH & RETURN_PATHS for /workspace', () => {
	it('matches /workspace and nested machine paths as private', () => {
		expect(isPrivatePath('/workspace')).toBe(true);
		expect(isPrivatePath('/workspace/')).toBe(true);
		expect(isPrivatePath('/workspace/kanali')).toBe(true);
		expect(isPrivatePath('/workspace-public')).toBe(false);
		expect(isPrivatePath('//evil.example/workspace')).toBe(false);
	});

	it('allows /workspace as a sign-in return path while rejecting arbitrary subpaths', () => {
		expect(RETURN_PATHS).toContain('/workspace');
		expect(safeReturnPath('/workspace')).toBe('/workspace');
		expect(returnHref('/workspace')).toBe('/workspace');
		expect(safeReturnPath('/workspace/evil')).toBe('/projects');
	});
});

describe('resolveWorkspaceMode', () => {
	it('honors explicit PUBLIC_WORKSPACE_MODE without probing /api/v1/health', async () => {
		const spy = vi.fn<typeof fetch>();
		expect(await resolveWorkspaceMode('local', spy)).toBe('local');
		expect(await resolveWorkspaceMode('hosted', spy)).toBe('hosted');
		expect(spy).not.toHaveBeenCalled();
	});

	it('detects local when /api/v1/health returns { ok: true, mode: "local" }', async () => {
		const fetchMock = vi.fn<typeof fetch>(async () =>
			jsonResponse({ ok: true, mode: 'local', local_machine: 'kanali' })
		);
		expect(await resolveWorkspaceMode(undefined, fetchMock)).toBe('local');
		expect(fetchMock).toHaveBeenCalledWith(
			'/api/v1/health',
			expect.objectContaining({ credentials: 'same-origin' })
		);
	});

	it('falls back to hosted on 404, network error, or mode: "hosted"', async () => {
		const notFound = vi.fn<typeof fetch>(async () => new Response('not found', { status: 404 }));
		expect(await resolveWorkspaceMode(undefined, notFound)).toBe('hosted');

		const hostedHealth = vi.fn<typeof fetch>(async () =>
			jsonResponse({ ok: true, mode: 'hosted' })
		);
		expect(await resolveWorkspaceMode(undefined, hostedHealth)).toBe('hosted');

		const failed = vi.fn<typeof fetch>(async () => {
			throw new TypeError('offline');
		});
		expect(await resolveWorkspaceMode(undefined, failed)).toBe('hosted');
	});
});

describe('hosted vs local transport routing', () => {
	const origFetch = globalThis.fetch;

	beforeEach(() => {
		mockGetAccessToken.mockClear();
		workspaceMode.clearProjects();
		clearControlPlaneCaches();
	});

	afterEach(() => {
		globalThis.fetch = origFetch;
		workspaceMode.setModeForTest('detecting');
		workspaceMode.clearProjects();
		clearControlPlaneCaches();
	});

	it('routes local mode calls to same-origin /api/v1 without calling getAccessToken', async () => {
		workspaceMode.setModeForTest('local');
		const fetchSpy = vi.fn<typeof fetch>(async () => jsonResponse({ ports: [] }));
		globalThis.fetch = fetchSpy;

		await api.getPorts('kanali');

		expect(mockGetAccessToken).not.toHaveBeenCalled();
		expect(fetchSpy).toHaveBeenCalledWith(
			'/api/v1/machines/kanali/ports',
			expect.objectContaining({ credentials: 'same-origin' })
		);
	});

	it('routes hosted guest calls to /v1/projects/{id}/workspace/... with Bearer token and surfaces workspace_unavailable', async () => {
		const proj = makeProject({ pending_base_version: '2026.12.10' });
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		const fetchSpy = vi.fn<typeof fetch>(async (input) => {
			const url = String(input);
			if (url.endsWith('/ports')) {
				return jsonResponse({ ports: [{ port: 3000, host: '127.0.0.1', pid: 1, process: 'vite', http_ok: true }] });
			}
			if (url.endsWith('/preview/mint')) {
				return jsonResponse({
					url: 'https://preview.repose.run/p/v1.abc.def/',
					token: 'v1.abc.def',
					expires_at: '2026-12-09T22:00:00Z'
				});
			}
			return jsonResponse(
				{
					error: 'Workspace is not running on this machine.',
					code: 'workspace_unavailable',
					pending_base_version: '2026.12.10'
				},
				503
			);
		});
		globalThis.fetch = fetchSpy;

		const portsRes = await api.getPorts('kanali');
		expect(portsRes.ports).toHaveLength(1);
		expect(fetchSpy).toHaveBeenNthCalledWith(
			1,
			`https://api.repose.test/v1/projects/${proj.id}/workspace/machines/kanali/ports`,
			expect.objectContaining({
				headers: expect.any(Headers)
			})
		);
		const firstHeaders = (fetchSpy.mock.calls[0][1] as RequestInit).headers as Headers;
		expect(firstHeaders.get('Authorization')).toBe('Bearer jwt-test-token');

		const preview = await api.mintPreview('kanali', 3000);
		expect(preview.url).toBe('https://preview.repose.run/p/v1.abc.def/');
		expect(fetchSpy).toHaveBeenNthCalledWith(
			2,
			`https://api.repose.test/v1/projects/${proj.id}/preview/mint`,
			expect.objectContaining({ method: 'POST' })
		);

		await expect(api.getAgents('kanali')).rejects.toMatchObject({
			status: 503,
			code: 'workspace_unavailable',
			pendingBaseVersion: '2026.12.10'
		});
	});

	it('routes hosted control-plane question approvals to /questions/:qid/answer and in-guest tool_exec approvals to guest workspace', async () => {
		const proj = makeProject();
		const q = makeQuestion({
			grant: {
				connector_id: 'conn-1',
				connector: 'aws',
				kind: 'aws',
				scope: 'read-only',
				duration_s: 14400,
				repeat: true,
				recent_grants: 1
			}
		});
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);
		rememberControlPlaneQuestions([q], true);

		const fetchSpy = vi.fn<typeof fetch>(async (input) => {
			const url = String(input);
			if (url.includes('/questions/')) {
				return jsonResponse({ ...q, state: 'answered', answer: 'Grant' });
			}
			return jsonResponse({
				approval: {
					id: 'tool-42',
					machine: 'kanali',
					thread_id: 'th-1',
					kind: 'tool_exec',
					reason: 'Run test suite',
					status: 'granted',
					created_at: '2026-12-09T20:00:00Z'
				}
			});
		});
		globalThis.fetch = fetchSpy;

		const cpRes = await api.decideApproval('kanali', q.id, { decision: 'grant', duration_s: 14400 });
		expect(cpRes.approval.status).toBe('granted');
		expect(String(fetchSpy.mock.calls[0][0])).toBe(
			`https://api.repose.test/v1/projects/${proj.id}/questions/${q.id}/answer`
		);
		expect(JSON.parse(String((fetchSpy.mock.calls[0][1] as RequestInit).body))).toEqual({
			answer: 'Grant',
			via: 'dashboard'
		});

		const guestRes = await api.decideApproval('kanali', 'tool-42', { decision: 'allow_once' });
		expect(guestRes.approval.id).toBe('tool-42');
		expect(String(fetchSpy.mock.calls[1][0])).toBe(
			`https://api.repose.test/v1/projects/${proj.id}/workspace/machines/kanali/approvals/tool-42`
		);
	});

	it('P1-2: appends project_id to hosted SSE and PTY stream URLs and mints fresh PTY ticket', async () => {
		const proj = makeProject();
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		expect(apiClient.workspaceStreamUrl('/v1/workspace/stream/events', proj.id)).toBe(
			`https://api.repose.test/v1/workspace/stream/events?project_id=${proj.id}`
		);
		expect(
			apiClient.workspaceStreamUrl(`/v1/workspace/stream/events?project_id=${proj.id}`, proj.id)
		).toBe(`https://api.repose.test/v1/workspace/stream/events?project_id=${proj.id}`);
		expect(
			apiClient.workspacePtyStreamUrl('/v1/workspace/stream/pty?machine=kanali', proj.id)
		).toBe(`wss://api.repose.test/v1/workspace/stream/pty?machine=kanali&project_id=${proj.id}`);

		const fetchSpy = vi.fn<typeof fetch>(async () =>
			jsonResponse({
				ok: true,
				events_path: '/v1/workspace/stream/events',
				pty_path: '/v1/workspace/stream/pty',
				expires_at: '2026-12-09T23:00:00Z'
			})
		);
		globalThis.fetch = fetchSpy;

		const wsUrl = await api.preparePtyWsUrl('kanali', '0', 120, 40);
		expect(fetchSpy).toHaveBeenCalledWith(
			`https://api.repose.test/v1/projects/${proj.id}/workspace/stream-ticket`,
			expect.objectContaining({ method: 'POST', credentials: 'include' })
		);
		const parsed = new URL(wsUrl);
		expect(parsed.protocol).toBe('wss:');
		expect(parsed.pathname).toBe('/v1/workspace/stream/pty');
		expect(parsed.searchParams.get('project_id')).toBe(proj.id);
		expect(parsed.searchParams.get('machine')).toBe('kanali');
		expect(parsed.searchParams.get('window')).toBe('0');
		expect(parsed.searchParams.get('proto')).toBe('pane');

		// The next terminal opens with the same ticket; one after a lost socket does not.
		await api.preparePtyWsUrl('kanali', '1', 120, 40);
		expect(fetchSpy).toHaveBeenCalledTimes(1);
		await api.preparePtyWsUrl('kanali', '1', 120, 40, true);
		expect(fetchSpy).toHaveBeenCalledTimes(2);
	});

	it('P1-3: clears and re-mints repose_view when switching machines A -> B -> A within 15s', async () => {
		const projA = makeProject({ id: '01900000-0000-7000-8000-00000000000a', slug: 'alpha' });
		const projB = makeProject({ id: '01900000-0000-7000-8000-00000000000b', slug: 'beta' });
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([projA, projB]);

		const mints: string[] = [];
		globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
			const url = String(input);
			mints.push(url);
			return jsonResponse({
				expires_at: '2026-12-09T23:00:00Z',
				stream_path: `/v1/browser/stream?n=${mints.length}`,
				resting: false
			});
		});

		const urlA1 = await mintHostedBrowserViewUrl('alpha');
		// Same machine within 15s reuses cached URL.
		expect(await mintHostedBrowserViewUrl('alpha')).toBe(urlA1);
		expect(mints).toHaveLength(1);

		// Switching to beta mints beta and invalidates alpha.
		const urlB = await mintHostedBrowserViewUrl('beta');
		expect(urlB).not.toBe(urlA1);
		expect(mints).toHaveLength(2);

		// Switching back to alpha within 15s must re-mint alpha (never reuse stale alpha entry).
		const urlA2 = await mintHostedBrowserViewUrl('alpha');
		expect(urlA2).not.toBe(urlA1);
		expect(mints).toHaveLength(3);
	});

	it('P1-4: awaits waitForOp on hosted createSnapshot/restoreSnapshot and routes deleteSnapshot to control plane', async () => {
		const proj = makeProject();
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		const calls: { method: string; url: string }[] = [];
		globalThis.fetch = vi.fn<typeof fetch>(async (input, init) => {
			const url = String(input);
			const method = init?.method ?? 'GET';
			calls.push({ method, url });
			if (method === 'POST' && url.endsWith('/snapshots')) {
				return jsonResponse({ op_id: 'op-create-1' });
			}
			if (method === 'POST' && url.endsWith('/snapshots/snap-1/restore')) {
				return jsonResponse({ op_id: 'op-restore-1', project_id: proj.id });
			}
			if (url.includes('/ops/')) {
				return jsonResponse({ state: 'done' });
			}
			if (method === 'GET' && url.endsWith('/snapshots')) {
				return jsonResponse([
					{ id: 'snap-2', created_at: '2026-12-09T22:00:00Z', bytes: 1024 * 1024 * 50, reason: 'manual' }
				]);
			}
			if (method === 'GET' && url.endsWith(`/projects/${proj.id}`)) {
				return jsonResponse(proj);
			}
			if (method === 'DELETE' && url.endsWith('/snapshots/snap-2')) {
				return new Response(null, { status: 204 });
			}
			return jsonResponse({});
		});

		const created = await api.createSnapshot('kanali', 'Before deploy');
		expect(created.snapshot.id).toBe('snap-2');
		expect(calls.map((c) => `${c.method} ${new URL(c.url).pathname}`)).toEqual([
			`POST /v1/projects/${proj.id}/snapshots`,
			`GET /v1/projects/${proj.id}/ops/op-create-1`,
			`GET /v1/projects/${proj.id}/snapshots`
		]);

		calls.length = 0;
		const restored = await api.restoreSnapshot('kanali', 'snap-1');
		expect(restored.ok).toBe(true);
		expect(calls.map((c) => `${c.method} ${new URL(c.url).pathname}`)).toEqual([
			`POST /v1/projects/${proj.id}/snapshots/snap-1/restore`,
			`GET /v1/projects/${proj.id}/ops/op-restore-1`,
			`GET /v1/projects/${proj.id}`
		]);

		calls.length = 0;
		const deleted = await api.deleteSnapshot('kanali', 'snap-2');
		expect(deleted.ok).toBe(true);
		expect(calls.map((c) => `${c.method} ${new URL(c.url).pathname}`)).toEqual([
			`DELETE /v1/projects/${proj.id}/snapshots/snap-2`
		]);
	});

	it('P1-7: refuses empty secret submission, saves base64 secret to control plane, and cancels on dismiss', async () => {
		const q = makeQuestion({ secret: 'STRIPE_KEY', text: 'Need STRIPE_KEY for webhook check' });
		const calls: Array<{ url: string; method: string; body?: unknown }> = [];
		const fetchSpy = vi.fn<typeof fetch>(async (input, init) => {
			const url = String(input);
			const method = (init?.method ?? 'GET').toUpperCase();
			const body = init?.body ? JSON.parse(String(init.body)) : undefined;
			calls.push({ url, method, body });
			if (url.endsWith('/cancel')) {
				return jsonResponse({ ...q, state: 'cancelled' });
			}
			return jsonResponse({ ...q, state: 'answered', answer: null });
		});
		globalThis.fetch = fetchSpy;

		await expect(
			decideHostedControlPlaneQuestion(q, 'kanali', { decision: 'grant' })
		).rejects.toThrow(/secret value/i);
		expect(fetchSpy).not.toHaveBeenCalled();

		const saved = await decideHostedControlPlaneQuestion(q, 'kanali', {
			decision: 'answer',
			secret_value_b64: 'c2tfbGl2ZV90ZXN0',
			kind: 'secret'
		});
		expect(saved.approval.kind).toBe('secret');
		expect(saved.approval.status).toBe('granted');
		expect(saved.approval.answer).toBeUndefined();
		expect(calls[0]).toEqual({
			url: `https://api.repose.test/v1/projects/${q.project_id}/questions/${q.id}/answer`,
			method: 'POST',
			body: { value: 'c2tfbGl2ZV90ZXN0', via: 'dashboard' }
		});

		const dismissed = await decideHostedControlPlaneQuestion(q, 'kanali', {
			decision: 'dismiss',
			kind: 'secret'
		});
		expect(dismissed.approval.status).toBe('denied');
		expect(calls[1].url).toBe(
			`https://api.repose.test/v1/projects/${q.project_id}/questions/${q.id}/cancel`
		);
	});

	it('answers free-text and choice control-plane questions with exact text, dismisses via cancel, and survives cache miss', async () => {
		const proj = makeProject();
		const freeQ = makeQuestion({
			id: '01900000-0000-7000-8000-000000000101',
			window: 'ap-evt_52331',
			text: 'Copy Obsidian notes and reply with the path.',
			options: []
		});
		const choiceQ = makeQuestion({
			id: '01900000-0000-7000-8000-000000000102',
			text: 'Pick target environment',
			options: ['staging', 'prod', 'skip']
		});
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);
		rememberControlPlaneQuestions([freeQ, choiceQ], true);

		const requests: Array<{ url: string; body?: unknown }> = [];
		globalThis.fetch = vi.fn<typeof fetch>(async (input, init) => {
			const url = String(input);
			const body = init?.body ? JSON.parse(String(init.body)) : undefined;
			requests.push({ url, body });
			if (url.endsWith('/cancel')) {
				return jsonResponse({ ...freeQ, state: 'cancelled' });
			}
			const answer = typeof body?.answer === 'string' ? body.answer : null;
			const target = url.includes(choiceQ.id) ? choiceQ : freeQ;
			return jsonResponse({ ...target, state: 'answered', answer });
		});

		// Blank answer rejected without network call
		await expect(
			decideHostedControlPlaneQuestion(freeQ, 'kanali', { decision: 'answer', answer: '   ' })
		).rejects.toThrow(/enter an answer/i);
		expect(requests).toHaveLength(0);

		// Free-text submission sends exact user answer (never hardcoded 'yes')
		const freeRes = await api.decideApproval('kanali', freeQ.id, {
			decision: 'answer',
			answer: '/home/dev/obsidian',
			kind: 'question'
		});
		expect(freeRes.approval.kind).toBe('question');
		expect(freeRes.approval.status).toBe('granted');
		expect(freeRes.approval.answer).toBe('/home/dev/obsidian');
		expect(requests[0]).toEqual({
			url: `https://api.repose.test/v1/projects/${proj.id}/questions/${freeQ.id}/answer`,
			body: { answer: '/home/dev/obsidian', via: 'dashboard' }
		});

		// Choice question sends chosen option ('prod', not options[0] 'staging')
		const choiceRes = await api.decideApproval('kanali', choiceQ.id, {
			decision: 'answer',
			answer: 'prod',
			kind: 'question'
		});
		expect(choiceRes.approval.answer).toBe('prod');
		expect(requests[1]).toEqual({
			url: `https://api.repose.test/v1/projects/${proj.id}/questions/${choiceQ.id}/answer`,
			body: { answer: 'prod', via: 'dashboard' }
		});

		// Cache-miss UUID fallback for dismiss calls /cancel (not /answer with 'Deny')
		clearControlPlaneCaches();
		const missDismiss = await api.decideApproval('kanali', freeQ.id, {
			decision: 'dismiss',
			kind: 'question'
		});
		expect(missDismiss.approval.status).toBe('denied');
		expect(requests[2].url).toBe(
			`https://api.repose.test/v1/projects/${proj.id}/questions/${freeQ.id}/cancel`
		);

		// Never forwards secret_value_b64 to guest daemon on non-UUID ID
		await expect(
			api.decideApproval('kanali', 'not-a-uuid', {
				decision: 'answer',
				secret_value_b64: 'c2VjcmV0',
				kind: 'secret'
			})
		).rejects.toThrow(/control plane/i);
	});

	it('reconciles 409 conflict / 404 / 410 on answer, dismiss, secret, and hold without stranding stale cards', async () => {
		const proj = makeProject({ slug: 'kanali', state: 'running' });
		const qAnswer = makeQuestion({
			id: '01900000-0000-7000-8000-000000000201',
			text: 'Already answered in CLI'
		});
		const qDismiss = makeQuestion({
			id: '01900000-0000-7000-8000-000000000202',
			text: 'Already expired before dismiss'
		});
		const qSecret = makeQuestion({
			id: '01900000-0000-7000-8000-000000000203',
			secret: 'STRIPE_KEY',
			text: 'Closed before secret saved'
		});
		const qHold = makeQuestion({
			id: '01900000-0000-7000-8000-000000000204',
			text: 'Closed while holding'
		});

		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		const closedIds = new Set<string>();
		globalThis.fetch = vi.fn<typeof fetch>(async (input, init) => {
			const url = String(input);
			const method = (init?.method ?? 'GET').toUpperCase();
			if (url.endsWith('/v1/projects') && method === 'GET') {
				return jsonResponse([proj]);
			}
			if (url.includes(`/questions/${qAnswer.id}/answer`)) {
				closedIds.add(qAnswer.id);
				return jsonResponse(
					{
						error: {
							code: 'conflict',
							message: 'Answered from the CLI',
							detail: { question: { ...qAnswer, state: 'answered', answer: 'from-cli' } }
						}
					},
					409
				);
			}
			if (url.includes(`/questions/${qDismiss.id}/cancel`)) {
				closedIds.add(qDismiss.id);
				return jsonResponse(
					{
						error: {
							code: 'conflict',
							message: 'Expired',
							detail: { question: { ...qDismiss, state: 'expired' } }
						}
					},
					409
				);
			}
			if (url.includes(`/questions/${qSecret.id}/answer`)) {
				closedIds.add(qSecret.id);
				return jsonResponse(
					{
						error: {
							code: 'not_found',
							message: 'Question no longer exists'
						}
					},
					404
				);
			}
			if (url.includes(`/questions/${qHold.id}/hold`)) {
				closedIds.add(qHold.id);
				return jsonResponse(
					{
						error: {
							code: 'conflict',
							message: 'Withdrawn by the agent',
							detail: { question: { ...qHold, state: 'cancelled' } }
						}
					},
					409
				);
			}
			if (url.includes('/questions')) {
				const open = [qAnswer, qDismiss, qSecret, qHold].filter((q) => !closedIds.has(q.id));
				return jsonResponse({ questions: open });
			}
			if (url.includes('/workspace/machines/kanali/threads')) return jsonResponse({ threads: [] });
			if (url.includes('/workspace/machines/kanali/agents')) return jsonResponse({ agents: [] });
			if (url.includes('/workspace/machines/kanali/governance')) {
				return jsonResponse({
					machine: 'kanali',
					connectors: [],
					pending_approvals: [],
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: []
				});
			}
			return jsonResponse({});
		});

		const store = new WorkspaceStore();
		await store.init({ machine: 'kanali' });
		expect(store.activePendingApprovals).toHaveLength(4);

		// 1. answerQuestion reconciles stale card AND surfaces ApiError message
		await expect(store.answerQuestion('kanali', qAnswer.id, 'late')).rejects.toThrow(
			/Answered from the CLI/i
		);
		expect(getControlPlaneQuestion(qAnswer.id)).toBeUndefined();
		expect(store.activePendingApprovals.some((a) => a.id === qAnswer.id)).toBe(false);

		// 2. dismissQuestion settles cleanly on 409 without throwing
		await expect(store.dismissQuestion('kanali', qDismiss.id, 'question')).resolves.toBeUndefined();
		expect(getControlPlaneQuestion(qDismiss.id)).toBeUndefined();
		expect(store.activePendingApprovals.some((a) => a.id === qDismiss.id)).toBe(false);

		// 3. submitSecretPrompt reconciles on 404 (no detail.question) AND surfaces error message
		await expect(
			store.submitSecretPrompt('kanali', qSecret.id, 'sk_test_123')
		).rejects.toThrow(/no longer exists/i);
		expect(getControlPlaneQuestion(qSecret.id)).toBeUndefined();
		expect(store.activePendingApprovals.some((a) => a.id === qSecret.id)).toBe(false);

		// 4. holdApprovalQuestion reconciles on 409 so closed card disappears
		store.holdApprovalQuestion('kanali', qHold.id);
		await vi.waitFor(() => {
			expect(store.activePendingApprovals.some((a) => a.id === qHold.id)).toBe(false);
		});
		expect(getControlPlaneQuestion(qHold.id)).toBeUndefined();
		expect(store.activePendingApprovals).toHaveLength(0);

		store.dispose();
	});

	it('P1-8: stops connectEvents immediately on workspace_unavailable after SSE zero-open error without looping', async () => {
		const proj = makeProject({ slug: 'staging-old', pending_base_version: '2026.12.09.1' });
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		const origWindow = globalThis.window;
		const origEventSource = globalThis.EventSource;
		const createdSources: Array<{
			url: string;
			onopen: (() => void) | null;
			onerror: (() => void) | null;
			closed: boolean;
			close: () => void;
			addEventListener: () => void;
		}> = [];

		class FakeEventSource {
			url: string;
			onopen: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			onerror: (() => void) | null = null;
			closed = false;
			constructor(url: string) {
				this.url = url;
				createdSources.push(this);
			}
			addEventListener() {}
			close() {
				this.closed = true;
			}
		}

		// Provide minimal window & EventSource globals for node vitest environment.
		(globalThis as unknown as { window: object }).window = {};
		(globalThis as unknown as { EventSource: typeof EventSource }).EventSource =
			FakeEventSource as unknown as typeof EventSource;

		vi.useFakeTimers();
		try {
			let ticketMints = 0;
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				if (url.endsWith('/stream-ticket')) {
					ticketMints += 1;
					return jsonResponse({
						ok: true,
						events_path: '/v1/workspace/stream/events',
						pty_path: '/v1/workspace/stream/pty',
						expires_at: '2026-12-09T23:00:00Z'
					});
				}
				return jsonResponse(
					{
						error: 'Workspace is not running on this machine.',
						code: 'workspace_unavailable',
						pending_base_version: '2026.12.09.1'
					},
					503
				);
			});

			const statuses: string[] = [];
			const unavailable: api.WorkspaceApiError[] = [];
			const handle = api.connectEvents(
				{
					onEvent: () => {},
					onStatus: (s) => statuses.push(s),
					onUnavailable: (err) => unavailable.push(err)
				},
				{ machine: 'staging-old' }
			);

			await vi.advanceTimersByTimeAsync(10);
			expect(ticketMints).toBe(1);
			expect(createdSources).toHaveLength(1);
			expect(createdSources[0].url).toBe(
				`https://api.repose.test/v1/workspace/stream/events?project_id=${proj.id}`
			);

			// Simulate EventSource receiving 503 on initial connect before ever opening.
			createdSources[0].onerror?.();
			await vi.advanceTimersByTimeAsync(60_000);

			expect(ticketMints).toBe(1);
			expect(unavailable).toHaveLength(1);
			expect(unavailable[0].code).toBe('workspace_unavailable');
			expect(unavailable[0].pendingBaseVersion).toBe('2026.12.09.1');
			expect(statuses[statuses.length - 1]).toBe('offline');
			handle.close();
		} finally {
			vi.useRealTimers();
			if (origWindow === undefined) {
				delete (globalThis as unknown as { window?: object }).window;
			} else {
				(globalThis as unknown as { window: Window }).window = origWindow;
			}
			if (origEventSource === undefined) {
				delete (globalThis as unknown as { EventSource?: typeof EventSource }).EventSource;
			} else {
				(globalThis as unknown as { EventSource: typeof EventSource }).EventSource = origEventSource;
			}
		}
	});

	it('P2-4: hydrateHostedAttachment rejects non-raster SVG/HTML blobs and hydrates PNG blobs', async () => {
		const proj = makeProject();
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		const origFileReader = globalThis.FileReader;
		class FakeFileReader {
			result: string | null = null;
			onload: (() => void) | null = null;
			onerror: (() => void) | null = null;
			readAsDataURL(blob: Blob) {
				this.result = `data:${blob.type};base64,AAAA`;
				this.onload?.();
			}
		}
		(globalThis as unknown as { FileReader: typeof FileReader }).FileReader =
			FakeFileReader as unknown as typeof FileReader;

		try {
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				if (/\/threads\/th-1(\?view=light\S*)?$/.test(url)) {
					return jsonResponse({
						thread: {
							id: 'th-1',
							machine: 'kanali',
							title: 'Images',
							agent: 'claude',
							model: 'claude-sonnet-4-6',
							worktree: '/home/dev/kanali',
							branch: 'main',
							access_mode: 'supervised',
							bucket: 'ready',
							status: 'idle',
							pinned: false,
							settled: false,
							diff_additions: 0,
							diff_deletions: 0,
							turn_count: 1,
							context_tokens: 0,
							output_tokens: 0,
							updated_at: '2026-12-09T20:00:00Z',
							turns: [
								{
									id: 'turn-1',
									index: 0,
									prompt: 'check',
									created_at: '2026-12-09T20:00:00Z',
									steps: [],
									assistant_md: 'ok',
									streaming: false,
									edited_files: [],
									context_tokens: 0,
									output_tokens: 0,
									attachments: [
										{
											id: 'att-svg',
											name: 'spoof.png',
											kind: 'image',
											is_image: true,
											url: '/api/v1/machines/kanali/attachments/att-svg'
										},
										{
											id: 'att-png',
											name: 'real.png',
											kind: 'image',
											is_image: true,
											url: '/api/v1/machines/kanali/attachments/att-png'
										}
									]
								}
							],
							queue: [],
							pending_approvals: []
						}
					});
				}
				if (url.endsWith('/att-svg')) {
					return new Response('<svg onload=alert(1)/>', {
						status: 200,
						headers: { 'Content-Type': 'image/svg+xml' }
					});
				}
				return new Response(new Uint8Array([137, 80, 78, 71]), {
					status: 200,
					headers: { 'Content-Type': 'image/png' }
				});
			});

			const { thread: rawThread } = await api.getThread('kanali', 'th-1');
			const thread = await api.hydrateHostedThreadDetail('kanali', rawThread);
			const atts = thread.turns[0].attachments ?? [];
			expect(atts[0].preview_url).toBe('/api/v1/machines/kanali/attachments/att-svg');
			expect(atts[1].preview_url).toBe('data:image/png;base64,AAAA');
		} finally {
			if (origFileReader === undefined) {
				delete (globalThis as unknown as { FileReader?: typeof FileReader }).FileReader;
			} else {
				(globalThis as unknown as { FileReader: typeof FileReader }).FileReader = origFileReader;
			}
		}
	});

	it('keeps deep-linked /workspace/staging-old on pre-update card and exposes cross-machine orphan approvals', async () => {
		const kanali = makeProject({ id: '01900000-0000-7000-8000-000000000001', slug: 'kanali' });
		const stagingOld = makeProject({
			id: '01900000-0000-7000-8000-000000000002',
			slug: 'staging-old',
			name: 'staging-old',
			pending_base_version: '2026.12.09.1'
		});
		const grantQuestion = makeQuestion({
			id: 'q-coolify-1',
			project_id: kanali.id,
			project: 'kanali',
			text: 'Deploy staging preview',
			grant: {
				connector_id: 'conn-coolify',
				connector: 'coolify-staging',
				kind: 'coolify',
				scope: 'deploy',
				duration_s: 14400,
				repeat: false,
				recent_grants: 0
			}
		});

		workspaceMode.setModeForTest('hosted');
		globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
			const url = String(input);
			if (url.endsWith('/v1/projects')) {
				return jsonResponse([kanali, stagingOld]);
			}
			if (url.includes('/v1/questions?state=pending')) {
				return jsonResponse({ questions: [grantQuestion] });
			}
			if (url.includes(`/projects/${kanali.id}/workspace/threads`)) {
				return jsonResponse({
					threads: [
						{
							id: 'thr-kanali-1',
							machine: 'kanali',
							title: 'Fix gateway latency',
							agent: 'claude',
							model: 'claude-sonnet-4-6',
							worktree: '/home/dev/kanali',
							branch: 'main',
							access_mode: 'supervised',
							bucket: 'ready',
							status: 'idle',
							pinned: false,
							settled: false,
							diff_additions: 0,
							diff_deletions: 0,
							turn_count: 1,
							context_tokens: 0,
							output_tokens: 0,
							updated_at: '2026-12-09T20:00:00Z'
						}
					]
				});
			}
			if (url.includes(`/projects/${stagingOld.id}/workspace/`)) {
				return jsonResponse(
					{
						error: 'Workspace is not running on this machine.',
						code: 'workspace_unavailable',
						pending_base_version: '2026.12.09.1'
					},
					503
				);
			}
			if (url.includes(`/projects/${kanali.id}/workspace/`)) {
				if (url.endsWith('/agents')) return jsonResponse({ agents: [] });
				if (url.endsWith('/ports')) return jsonResponse({ ports: [] });
				if (url.endsWith('/terminals')) return jsonResponse({ windows: [] });
				if (url.includes('/git')) {
					return jsonResponse({ worktrees: [], active_worktree: '', files: [], ahead: 0, behind: 0 });
				}
				return jsonResponse({});
			}
			if (url.includes('/questions')) {
				return jsonResponse({
					questions: url.includes(kanali.id) ? [grantQuestion] : []
				});
			}
			return jsonResponse([]);
		});

		const store = new WorkspaceStore();
		await store.init({ machine: 'staging-old' });

		// Deep link must stay on staging-old's pre-update card, never snapping back to kanali.
		expect(store.activeMachineSlug).toBe('staging-old');
		expect(store.workspaceUnavailable).toEqual({
			slug: 'staging-old',
			pendingBaseVersion: '2026.12.09.1'
		});
		expect(store.draftNewThread).toBe(true);

		// Desktop LeftRail Needs you sees cross-machine unattached control-plane approvals.
		expect(store.orphanApprovals).toHaveLength(1);
		expect(store.orphanApprovals[0]).toMatchObject({
			id: 'q-coolify-1',
			machine: 'kanali',
			thread_id: '',
			kind: 'connector_grant',
			connector: 'coolify-staging',
			scope: 'deploy'
		});

		// Clicking an unattached approval selects its machine and opens Machine > Access.
		await store.openMachineAccess('kanali');
		expect(store.activeMachineSlug).toBe('kanali');
		expect(store.inspectorMode).toBe('machine');
		expect(store.machineInspectorTab).toBe('access');
		store.dispose();
	});

	it('I-2109: hosted connectEvents survives offline/network probe failures instead of stopping permanently', async () => {
		const proj = makeProject({ slug: 'kanali', state: 'running' });
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		const origWindow = globalThis.window;
		const origEventSource = globalThis.EventSource;
		const createdSources: FakeEventSource[] = [];

		class FakeEventSource {
			url: string;
			onopen: (() => void) | null = null;
			onmessage: ((ev: MessageEvent<string>) => void) | null = null;
			onerror: (() => void) | null = null;
			closed = false;
			constructor(url: string) {
				this.url = url;
				createdSources.push(this);
			}
			addEventListener() {}
			close() {
				this.closed = true;
			}
		}

		(globalThis as unknown as { window: object }).window = {};
		(globalThis as unknown as { EventSource: typeof EventSource }).EventSource =
			FakeEventSource as unknown as typeof EventSource;

		vi.useFakeTimers();
		try {
			let networkDown = true;
			let ticketMints = 0;
			globalThis.fetch = vi.fn<typeof fetch>(async (input) => {
				const url = String(input);
				if (url.endsWith('/stream-ticket')) {
					ticketMints += 1;
					return jsonResponse({
						ok: true,
						events_path: '/v1/workspace/stream/events',
						pty_path: '/v1/workspace/stream/pty',
						expires_at: '2026-12-13T00:00:00Z'
					});
				}
				if (networkDown) {
					throw new TypeError('Failed to fetch');
				}
				return jsonResponse({ ok: true });
			});

			const statuses: string[] = [];
			const handle = api.connectEvents(
				{
					onEvent: () => {},
					onStatus: (s) => statuses.push(s)
				},
				{ machine: 'kanali' }
			);

			await vi.advanceTimersByTimeAsync(10);
			expect(createdSources).toHaveLength(1);

			// Simulate 3 consecutive zero-open failures while offline (previously stopPermanent killed at 2).
			createdSources[0].onerror?.();
			await vi.advanceTimersByTimeAsync(2000);
			expect(createdSources).toHaveLength(2);
			createdSources[1].onerror?.();
			await vi.advanceTimersByTimeAsync(4000);
			expect(createdSources).toHaveLength(3);
			createdSources[2].onerror?.();
			await vi.advanceTimersByTimeAsync(6000);
			expect(createdSources).toHaveLength(4);

			// Network recovers and SSE opens cleanly.
			networkDown = false;
			createdSources[3].onopen?.();
			expect(ticketMints).toBe(4);
			expect(statuses[statuses.length - 1]).toBe('connected');
			handle.close();
		} finally {
			vi.useRealTimers();
			if (origWindow === undefined) {
				delete (globalThis as unknown as { window?: object }).window;
			} else {
				(globalThis as unknown as { window: Window }).window = origWindow;
			}
			if (origEventSource === undefined) {
				delete (globalThis as unknown as { EventSource?: typeof EventSource }).EventSource;
			} else {
				(globalThis as unknown as { EventSource: typeof EventSource }).EventSource = origEventSource;
			}
		}
	});

	it('I-2109: waitForOp survives transient network blips and completes when op finishes', async () => {
		vi.useFakeTimers();
		try {
			let calls = 0;
			globalThis.fetch = vi.fn<typeof fetch>(async () => {
				calls += 1;
				if (calls <= 2) {
					throw new TypeError('network down');
				}
				if (calls === 3) {
					return jsonResponse({ state: 'running', phase: 'stop_guest' });
				}
				return jsonResponse({ state: 'done', phase: 'stop_guest' });
			});

			const waitPromise = waitForOp('01970000-0000-7000-8000-000000000001', 'op-stop-1', 30_000);
			await vi.advanceTimersByTimeAsync(5000);
			await expect(waitPromise).resolves.toBeUndefined();
			expect(calls).toBe(4);
		} finally {
			vi.useRealTimers();
		}
	});

	it('grants responsiveness: surfaces control-plane grants in activePendingApprovals, survives cache miss, and settles without blocking on slow refreshes', async () => {
		const proj = makeProject({ slug: 'kanali', state: 'running' });
		const grantId = '01a2729d-6c6c-7194-af75-e794dca1c4a7';
		const grantQuestion: Question = {
			id: grantId,
			project_id: proj.id,
			project: 'kanali',
			agent: 'agy',
			text: 'Push the tester-passes branch and open a queued PR',
			options: ['Grant', 'Deny'],
			secret: '',
			answer: null,
			answered_via: null,
			answered_at: null,
			grant: {
				connector: 'github',
				connector_id: 'conn-gh-1',
				kind: 'github',
				scope: 'repo:edit:Heracraft/repose-internal',
				scope_description: 'Push branches and open PRs on Heracraft/repose-internal',
				duration_s: 3600,
				confirm: true,
				repeat: false,
				recent_grants: 0
			},
			state: 'pending',
			created_at: '2026-12-13T22:34:00Z',
			expires_at: '2026-12-14T00:34:00Z'
		};

		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([proj]);

		let failQuestions = false;
		let answered = false;
		let hangRefresh = false;
		globalThis.fetch = vi.fn<typeof fetch>(async (input, init) => {
			const url = String(input);
			const method = (init?.method ?? 'GET').toUpperCase();
			if (url.endsWith('/v1/projects') && method === 'GET') {
				return jsonResponse([proj]);
			}
			if (url.includes(`/questions/${grantId}/answer`) && method === 'POST') {
				answered = true;
				return jsonResponse({ ...grantQuestion, state: 'answered', answer: 'Grant' });
			}
			if (url.includes('/questions')) {
				if (failQuestions) throw new TypeError('transient network error');
				return jsonResponse({ questions: answered ? [] : [grantQuestion] });
			}
			if (hangRefresh && url.includes('/workspace/machines/kanali/threads')) {
				// Simulate a slow/stalled guest daemon during post-decision reconciliation.
				return await new Promise<Response>(() => {});
			}
			if (url.includes('/workspace/machines/kanali/threads')) {
				return jsonResponse({ threads: [] });
			}
			if (url.includes('/workspace/machines/kanali/agents')) {
				return jsonResponse({ agents: [] });
			}
			if (url.includes('/workspace/machines/kanali/governance')) {
				return jsonResponse({
					machine: 'kanali',
					connectors: [],
					pending_approvals: [],
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: []
				});
			}
			return jsonResponse({});
		});

		const store = new WorkspaceStore();
		await store.init({ machine: 'kanali' });

		// 1. Control-plane grant appears in activePendingApprovals (for the chat dock) with fixed_duration=true.
		expect(store.activePendingApprovals).toHaveLength(1);
		expect(store.activePendingApprovals[0]).toMatchObject({
			id: grantId,
			machine: 'kanali',
			kind: 'connector_grant',
			connector: 'github',
			scope: 'repo:edit:Heracraft/repose-internal',
			duration_s: 3600,
			fixed_duration: true
		});

		// 2. Transient listQuestions failure must NOT wipe the control-plane question cache.
		failQuestions = true;
		await store.refreshFleet({ passive: true });
		expect(getControlPlaneQuestion(grantId)?.id).toBe(grantId);
		failQuestions = false;

		// 3. Even if the question cache is explicitly cleared, UUID grant decisions still fall back to control-plane /answer.
		clearControlPlaneCaches();
		hangRefresh = true;
		await store.decideApproval('kanali', grantId, 'grant', 3600, grantQuestion.grant?.scope);
		expect(answered).toBe(true);
		// Must settle immediately without waiting on the stalled guest thread refresh!
		expect(store.activePendingApprovals).toHaveLength(0);
		expect(store.orphanApprovals).toHaveLength(0);
		expect(store.machines.find((m) => m.slug === 'kanali')?.pending_approvals).toBe(0);
		store.dispose();
	});
});

describe('renderUserPromptHtml', () => {
	it('formats inline bold and code safely while escaping raw HTML', () => {
		expect(renderUserPromptHtml('Review **you (Carbon)** and `git status`')).toBe(
			'Review <strong>you (Carbon)</strong> and <code class="user-inline-code">git status</code>'
		);
		expect(renderUserPromptHtml('`**not bold**` <script>alert(1)</script> **<b>safe</b>**')).toBe(
			'<code class="user-inline-code">**not bold**</code> &lt;script&gt;alert(1)&lt;/script&gt; <strong>&lt;b&gt;safe&lt;/b&gt;</strong>'
		);
	});
});

describe('freeze-on-swap and host_busy (I-2581, I-2582)', () => {
	it('parses plan_limit detail.holders cleanly and drops malformed entries', () => {
		const err = new ApiError(
			{
				code: 'payment_required',
				message: 'Your Solo plan runs 8 GB at once and repo-a is using it.',
				detail: {
					reason: 'plan_limit',
					holders: [
						{
							id: '01900000-0000-7000-8000-00000000000a',
							slug: 'repo-a',
							class: 'large',
							memory_gb: 8,
							state: 'running',
							can_freeze: true
						},
						{
							id: '01900000-0000-7000-8000-00000000000b',
							slug: 'own-box',
							class: 'large',
							memory_gb: 8,
							state: 'running',
							can_freeze: false,
							freeze_reason: 'no_key'
						},
						{ broken: true }
					]
				}
			},
			402,
			null
		);
		expect(parsePlanLimitHolders(err.detail)).toEqual([
			{
				id: '01900000-0000-7000-8000-00000000000a',
				slug: 'repo-a',
				class: 'large',
				memory_gb: 8,
				state: 'running',
				resting_tier: undefined,
				can_freeze: true,
				freeze_reason: undefined
			},
			{
				id: '01900000-0000-7000-8000-00000000000b',
				slug: 'own-box',
				class: 'large',
				memory_gb: 8,
				state: 'running',
				resting_tier: undefined,
				can_freeze: false,
				freeze_reason: 'no_key'
			}
		]);

		// Multi-victim swap: 2x small (4 GB each) on Solo (8 GB) -> opening a large (8 GB) needs both.
		const twoSmalls = [
			{ id: '1', slug: 's1', class: 'small', memory_gb: 4, state: 'running', can_freeze: true },
			{ id: '2', slug: 's2', class: 'small', memory_gb: 4, state: 'running', resting_tier: 'paused', can_freeze: true }
		];
		expect(
			pickFreezeSwapOptions(twoSmalls, 'big-box', { limit_gb: 8, used_gb: 8 }, 'large')
		).toEqual([
			{
				key: '2,1',
				ids: ['2', '1'],
				slugs: ['s2', 's1'],
				label: 'Freeze s2 & s1 & open big-box'
			}
		]);
		// Target larger than entire plan (xl on Solo 8 GB): no swap fits.
		expect(
			pickFreezeSwapOptions(twoSmalls, 'huge', { limit_gb: 8, used_gb: 8 }, 'xl')
		).toEqual([]);
	});

	it('WorkspaceStore offers freeze-on-swap on plan_limit and sends swap_freeze_project_ids on wake', async () => {
		const idA = '01900000-0000-7000-8000-00000000000a';
		const idB = '01900000-0000-7000-8000-00000000000b';
		let bAwake = false;
		let swapBody: Record<string, unknown> | null = null;

		const currentProjects = () => [
			makeProject({
				id: idA,
				name: 'Repo A',
				slug: 'repo-a',
				class: 'large',
				state: 'running',
				resting: bAwake ? { since: '2026-12-16T00:00:00Z', tier: 'frozen' } : undefined
			}),
			makeProject({
				id: idB,
				name: 'Repo B',
				slug: 'repo-b',
				class: 'large',
				state: 'running',
				resting: bAwake ? undefined : { since: '2026-12-16T00:00:00Z', tier: 'frozen' }
			})
		];

		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects(currentProjects());

		const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = typeof input === 'string' ? input : input.toString();
			const method = init?.method ?? 'GET';
			if (url.endsWith('/v1/projects') && method === 'GET') {
				return new Response(JSON.stringify(currentProjects()), {
					status: 200,
					headers: { 'Content-Type': 'application/json' }
				});
			}
			if (url.endsWith('/v1/me/questions?state=pending')) {
				return new Response(JSON.stringify({ questions: [] }), {
					status: 200,
					headers: { 'Content-Type': 'application/json' }
				});
			}
			if (url.endsWith(`/v1/projects/${idB}/wake`) && method === 'POST') {
				const parsed = init?.body ? JSON.parse(String(init.body)) : {};
				if (Array.isArray(parsed.swap_freeze_project_ids) && parsed.swap_freeze_project_ids.includes(idA)) {
					swapBody = parsed;
					bAwake = true;
					return new Response(JSON.stringify({ was_resting: true, wake_ms: 42 }), {
						status: 200,
						headers: { 'Content-Type': 'application/json' }
					});
				}
				return new Response(
					JSON.stringify({
						error: {
							code: 'payment_required',
							message: 'Your Solo plan runs 8 GB at once and repo-a is using it.',
							detail: {
								reason: 'plan_limit',
								projects: ['repo-a'],
								holders: [
									{
										id: idA,
										slug: 'repo-a',
										class: 'large',
										memory_gb: 8,
										can_freeze: true
									}
								]
							}
						}
					}),
					{ status: 402, headers: { 'Content-Type': 'application/json' } }
				);
			}
			if (url.includes('/workspace/api/state') || url.includes('/workspace/api/threads')) {
				return new Response(
					JSON.stringify({
						threads: [],
						pending_approvals: [],
						mcp_servers: [],
						webhooks: [],
						triggers: [],
						trigger_runs: [],
						snapshots: []
					}),
					{ status: 200, headers: { 'Content-Type': 'application/json' } }
				);
			}
			return new Response(JSON.stringify({}), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		vi.stubGlobal('fetch', fetchMock);

		const store = new WorkspaceStore();
		await store.init({ machine: 'repo-a' });

		// Switching to frozen repo-b and clicking Wake hits plan_limit with repo-a as freezable holder.
		await store.selectMachine('repo-b');
		await expect(store.runLifecycle('repo-b', 'wake')).rejects.toBeInstanceOf(ApiError);
		expect(store.wakeError).toMatchObject({
			slug: 'repo-b',
			isMemoryFull: true,
			isHostBusy: false,
			action: 'wake'
		});
		expect(store.wakeError?.holders).toEqual([
			{
				id: idA,
				slug: 'repo-a',
				class: 'large',
				memory_gb: 8,
				state: 'running',
				resting_tier: undefined,
				can_freeze: true,
				freeze_reason: undefined
			}
		]);

		// Clicking "Freeze repo-a & open repo-b" sends swap_freeze_project_ids and clears wakeError.
		await store.swapFreezeAndOpen([idA], ['repo-a']);
		expect(swapBody).toMatchObject({ swap_freeze_project_ids: [idA] });
		expect(store.wakeError).toBeNull();
		store.dispose();
	});

	it('pre-thaws on compose, queues send behind thaw with post-wake dial retry (zero Restart machine flash), and supports mid-thaw Stop', async () => {
		const idA = '01950000-0000-7000-8000-000000000201';
		const idB = '01950000-0000-7000-8000-000000000202';
		let frozenResting: { since: string; tier: 'frozen' } | undefined = {
			since: '2026-12-28T10:00:00Z',
			tier: 'frozen'
		};
		let wakeCalls = 0;
		let releaseWake!: () => void;
		let wakeGate = new Promise<void>((r) => {
			releaseWake = r;
		});
		let postWakeDialBlipsRemaining = 2;
		let createdThreads = 0;

		const currentProjects = () => [
			makeProject({ id: idA, slug: 'repo-a', name: 'repo-a', state: 'running' }),
			makeProject({
				id: idB,
				slug: 'repo-b',
				name: 'repo-b',
				state: 'running',
				resting: frozenResting
			})
		];

		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects(currentProjects());

		const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = typeof input === 'string' ? input : input.toString();
			const method = (init?.method ?? 'GET').toUpperCase();
			if (url.endsWith('/v1/projects')) {
				return jsonResponse(currentProjects());
			}
			if (url.endsWith(`/v1/projects/${idB}`)) {
				return jsonResponse(
					makeProject({
						id: idB,
						slug: 'repo-b',
						name: 'repo-b',
						state: 'running',
						resting: frozenResting
					})
				);
			}
			if (url.includes('/questions')) {
				return jsonResponse({ questions: [] });
			}
			if (url.endsWith(`/v1/projects/${idB}/wake`) && method === 'POST') {
				wakeCalls += 1;
				await wakeGate;
				frozenResting = undefined;
				return jsonResponse({ was_resting: true, wake_ms: 420 });
			}
			if (url.includes(`/v1/projects/${idB}/workspace/`)) {
				if (frozenResting) {
					return jsonResponse(
						{
							error: {
								code: 'machine_not_running',
								message: 'repo-b is not running',
								detail: { state: 'running', resting_tier: 'frozen' }
							}
						},
						409
					);
				}
				if (postWakeDialBlipsRemaining > 0) {
					postWakeDialBlipsRemaining -= 1;
					// Simulate first a new-API 503 workspace_dial_failed, then a legacy-API 503 workspace_unavailable (no pending_base_version)
					if (postWakeDialBlipsRemaining === 1) {
						return jsonResponse(
							{
								error: {
									code: 'workspace_dial_failed',
									message: 'Could not reach Workspace on this machine. Try again shortly.'
								}
							},
							503
						);
					}
					return jsonResponse(
						{
							error: {
								code: 'workspace_unavailable',
								message: 'Workspace is not running on this machine. Restart the machine to enable Workspace.',
								detail: { pending_base_version: null }
							}
						},
						503
					);
				}
				if (url.endsWith('/threads') && method === 'POST') {
					createdThreads += 1;
					const body = JSON.parse(String(init?.body ?? '{}')) as { prompt?: string };
					return jsonResponse({
						thread: {
							id: `thr-created-${createdThreads}`,
							machine: 'repo-b',
							title: body.prompt || 'New thread',
							agent: 'claude',
							model: 'claude-opus-4-6',
							worktree: '/home/dev/repo-b',
							branch: 'main',
							access_mode: 'full',
							bucket: 'active',
							status: 'working',
							pinned: false,
							settled: false,
							diff_additions: 0,
							diff_deletions: 0,
							turn_count: 1,
							context_tokens: 0,
							output_tokens: 0,
							updated_at: '2026-12-28T12:00:00Z',
							turns: [
								{
									id: 'turn-1',
									index: 0,
									prompt: body.prompt || '',
									created_at: '2026-12-28T12:00:00Z',
									steps: [],
									assistant_md: '',
									streaming: true,
									edited_files: [],
									context_tokens: 0,
									output_tokens: 0
								}
							],
							queue: [],
							pending_approvals: []
						}
					});
				}
				if (url.includes('/threads')) {
					return jsonResponse({
						threads: [
							{
								id: 'thr-existing-old',
								machine: 'repo-b',
								title: 'Old thread',
								agent: 'claude',
								model: 'claude-opus-4-6',
								worktree: '/home/dev/repo-b',
								branch: 'main',
								access_mode: 'full',
								bucket: 'ready',
								status: 'idle',
								pinned: false,
								settled: false,
								diff_additions: 0,
								diff_deletions: 0,
								turn_count: 1,
								context_tokens: 100,
								output_tokens: 50,
								updated_at: '2026-12-27T12:00:00Z'
							}
						]
					});
				}
				if (url.endsWith('/agents')) return jsonResponse({ agents: [] });
				if (url.includes('/commands')) return jsonResponse({ commands: [] });
				if (url.includes('/git')) return jsonResponse({ worktrees: [], active_worktree: '', files: [], ahead: 0, behind: 0 });
				if (url.endsWith('/ports')) return jsonResponse({ ports: [] });
				if (url.endsWith('/terminals')) return jsonResponse({ windows: [] });
				if (url.endsWith('/preferences')) return jsonResponse({ notify_when_away: false });
				if (url.endsWith('/governance')) return jsonResponse({ machine: 'repo-b', connectors: [], pending_approvals: [], mcp_servers: [], webhooks: [], triggers: [], trigger_runs: [], snapshots: [] });
			}
			return jsonResponse({});
		});
		vi.stubGlobal('fetch', fetchMock);

		const store = new WorkspaceStore();
		await store.init({ machine: 'repo-a' });

		// 1. Selecting frozen repo-b from the machine switcher in a new thread does NOT wake it.
		await store.selectMachine('repo-b', { preserveDraft: true });
		expect(wakeCalls).toBe(0);
		expect(store.draftNewThread).toBe(true);

		// 2. Typing in composer pre-wakes repo-b once in the background and records wakingTier + startedAt.
		store.composerDraft = 'Ship the billing fix';
		store.prewakeMachineForCompose('repo-b');
		store.prewakeMachineForCompose('repo-b');
		expect(store.wakingTierFor('repo-b')).toBe('frozen');
		expect(typeof store.wakingStartedAtFor('repo-b')).toBe('number');
		await vi.waitFor(() => {
			expect(wakeCalls).toBe(1);
		});

		// 3. Pressing Send BEFORE thaw completes mounts optimistic thread, joins the single-flight wake (still 1 wake call),
		//    and mid-thaw Stop cancels cleanly and restores the prompt to composerDraft without hitting POST /threads!
		store.composerDraft = 'Cancel me mid-thaw';
		const cancelledCreate = store.createThread({ prompt: 'Cancel me mid-thaw' });
		expect(store.activeThreadId).toMatch(/^opt-thr-/);
		expect(wakeCalls).toBe(1);
		await store.cancelTurn();
		await cancelledCreate;
		expect(createdThreads).toBe(0);
		expect(store.draftNewThread).toBe(true);
		expect(store.composerDraft).toBe('Cancel me mid-thaw');

		// 4. Pressing Send again while still thawing queues behind the in-flight wake, survives background refreshThreads()
		//    AND 2 post-thaw SSH dial blips (503 workspace_dial_failed + legacy 503 workspace_unavailable), NEVER sets workspaceUnavailable!
		store.composerDraft = 'Run after thaw';
		const realCreate = store.createThread({ prompt: 'Run after thaw' });
		expect(store.activeThreadId).toMatch(/^opt-thr-/);
		await store.refreshThreads();
		expect(store.threads.some((t) => t.id === store.activeThreadId)).toBe(true);

		releaseWake();
		await realCreate;

		expect(wakeCalls).toBe(1);
		expect(createdThreads).toBe(1);
		expect(store.workspaceUnavailable).toBeNull();
		expect(store.activeThreadId).toBe('thr-created-1');
		expect(store.activeThread?.turns[0]?.prompt).toBe('Run after thaw');

		// 5. Resetting to frozen + plan_limit: sending a prompt records pendingWakeSubmit and dispatches automatically after swap!
		frozenResting = { since: '2026-12-28T13:00:00Z', tier: 'frozen' };
		wakeGate = Promise.resolve();
		await store.refreshFleet();
		store.startDraftThread('repo-b');

		let failPlanLimit = true;
		const origImpl = fetchMock.getMockImplementation()!;
		fetchMock.mockImplementation(async (input, init) => {
			const url = typeof input === 'string' ? input : input.toString();
			const method = (init?.method ?? 'GET').toUpperCase();
			if (url.endsWith(`/v1/projects/${idB}/wake`) && method === 'POST' && failPlanLimit) {
				return jsonResponse(
					{
						error: {
							code: 'payment_required',
							message: 'Your Solo plan runs 8 GB at once and repo-a is using it.',
							detail: {
								reason: 'plan_limit',
								projects: ['repo-a'],
								holders: [
									{ id: idA, slug: 'repo-a', class: 'large', memory_gb: 8, can_freeze: true }
								]
							}
						}
					},
					402
				);
			}
			return origImpl(input, init);
		});

		await expect(store.createThread({ prompt: 'Auto-run after swap' })).rejects.toBeInstanceOf(
			ApiError
		);
		expect(store.wakeError?.slug).toBe('repo-b');
		expect(store.composerDraft).toBe('Auto-run after swap');

		failPlanLimit = false;
		await store.swapFreezeAndOpen([idA], ['repo-a']);
		expect(store.wakeError).toBeNull();
		expect(createdThreads).toBe(2);
		expect(store.activeThreadId).toBe('thr-created-2');
		expect(store.activeThread?.turns[0]?.prompt).toBe('Auto-run after swap');

		store.dispose();
	});

	it('maps control-plane trigger metadata (headless, zone, allow_start, stop_after) and ws: thread_id (I-2771)', () => {
		const mapped = mapApiTriggerToWorkspaceTrigger({
			trigger_id: 't-1',
			name: 'nightly',
			kind: 'schedule',
			spec: 'daily 03:00',
			zone: 'America/New_York',
			next_at: '2026-12-30T08:00:00Z',
			prompt_path: '.repose/triggers/nightly.md',
			workdir: 'checkout',
			agent: 'claude',
			timeout_s: 3600,
			concurrency: 1,
			notify: 'failed',
			enabled: true,
			allow_start: true,
			stop_after: true,
			catch_up: false,
			headless: false,
			created_at: '2026-12-29T00:00:00Z',
			updated_at: '2026-12-29T00:00:00Z'
		});
		expect(mapped).toMatchObject({
			id: 't-1',
			name: 'nightly',
			kind: 'schedule',
			spec: 'daily 03:00',
			zone: 'America/New_York',
			headless: false,
			allow_start: true,
			stop_after: true
		});

		const run = mapApiTriggerRunToWorkspaceRun({
			run_id: 'r-1',
			trigger: 'nightly',
			trigger_id: 't-1',
			source: 'clock',
			state: 'done',
			window: 'ws:thr-abc123',
			summary: 'Checked 4 repos',
			payload_bytes: 0,
			payload_kept: false,
			started_machine: true,
			created_at: '2026-12-29T03:00:00Z',
			started_at: '2026-12-29T03:00:01Z',
			finished_at: '2026-12-29T03:00:11Z'
		});
		expect(run).toMatchObject({
			id: 'r-1',
			status: 'ok',
			thread_id: 'thr-abc123',
			window: 'ws:thr-abc123',
			summary: 'Checked 4 repos',
			duration_ms: 10_000
		});
	});
});

describe('changing the size of a machine', () => {
	const originalFetch = globalThis.fetch;
	let project: Project;
	let calls: string[];
	let fail: { size?: boolean; stopOp?: boolean; startOp?: boolean; start?: boolean; blips?: number };

	const refused = (status: number, code: string, message: string) =>
		jsonResponse({ error: { code, message, detail: { reason: 'plan_limit' } } }, status);

	/** An api that, like repose's, takes a new size only while the machine is stopped. */
	async function api1(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
		const { pathname } = new URL(String(input));
		const method = init?.method ?? 'GET';
		const at = `/v1/projects/${project.id}`;
		const body = init?.body ? JSON.parse(String(init.body)) : undefined;
		switch (`${method} ${pathname}`) {
			case `GET ${at}`:
				return jsonResponse(project);
			case 'GET /v1/projects':
				return jsonResponse([project]);
			case 'GET /v1/questions':
				return jsonResponse({ questions: [] });
			case `POST ${at}/stop`:
				calls.push(`stop ${JSON.stringify(body)}`);
				project = { ...project, state: 'stopping' };
				return jsonResponse({ op_id: 'op-stop' }, 202);
			case `PATCH ${at}`:
				calls.push(`size ${JSON.stringify(body)}`);
				if (project.state !== 'stopped') {
					return refused(409, 'conflict', 'changing the class requires the project to be stopped');
				}
				if (fail.size) {
					return refused(402, 'payment_required', 'Your Solo plan runs 8 GB at once.');
				}
				project = { ...project, class: body.class };
				return jsonResponse(project);
			case `POST ${at}/start`:
				calls.push('start');
				if (fail.start) return refused(503, 'capacity', 'No host has room for it.');
				project = { ...project, state: 'starting' };
				return jsonResponse({ op_id: 'op-start' }, 202);
			case `GET ${at}/ops/op-stop`:
			case `GET ${at}/ops/op-start`: {
				if (fail.blips) {
					fail.blips -= 1;
					throw new TypeError('network down');
				}
				const stop = pathname.endsWith('op-stop');
				if (stop ? fail.stopOp : fail.startOp) {
					project = { ...project, state: 'error' };
					return jsonResponse({
						state: 'error',
						error: { code: 'internal', message: 'The host did not answer.' }
					});
				}
				project = { ...project, state: stop ? 'stopped' : 'running' };
				return jsonResponse({ state: 'done' });
			}
			default:
				return jsonResponse({});
		}
	}

	beforeEach(() => {
		project = makeProject({ class: 'small' });
		calls = [];
		fail = {};
		workspaceMode.setModeForTest('hosted');
		workspaceMode.registerProjects([project]);
		globalThis.fetch = vi.fn<typeof fetch>(api1);
	});

	afterEach(() => {
		vi.useRealTimers();
		globalThis.fetch = originalFetch;
	});

	it('stops a running machine without a snapshot, changes it and starts it again', async () => {
		const { machine } = await api.changeMachineSize('kanali', 'large');
		expect(calls).toEqual(['stop {"snapshot":false}', 'size {"class":"large"}', 'start']);
		expect(machine).toMatchObject({ slug: 'kanali', size: 'large', state: 'running' });
	});

	it('leaves a stopped machine stopped', async () => {
		project = { ...project, state: 'stopped' };
		const { machine } = await api.changeMachineSize('kanali', 'tiny');
		expect(calls).toEqual(['size {"class":"tiny"}']);
		expect(machine).toMatchObject({ size: 'tiny', state: 'stopped' });
	});

	it('touches nothing for the size it has, or while the machine is between two states', async () => {
		await expect(api.changeMachineSize('kanali', 'small')).resolves.toMatchObject({
			machine: { size: 'small' }
		});
		project = { ...project, state: 'starting' };
		await expect(api.changeMachineSize('kanali', 'large')).rejects.toThrow(
			'kanali is starting. Its size can be changed once it is running or stopped.'
		);
		expect(calls).toEqual([]);
	});

	it('starts the machine again at its old size when the api refuses the new one', async () => {
		fail = { size: true };
		const err = await api.changeMachineSize('kanali', 'xl').catch((e: unknown) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err).toMatchObject({
			code: 'payment_required',
			message: 'Your Solo plan runs 8 GB at once.'
		});
		expect(calls.at(-1)).toBe('start');
		expect(project).toMatchObject({ class: 'small', state: 'running' });
	});

	it('says where a change that failed part way left the machine', async () => {
		fail = { stopOp: true };
		await expect(api.changeMachineSize('kanali', 'large')).rejects.toThrow(
			'kanali did not finish stopping, so it is still small. The host did not answer.'
		);
		expect(calls).toEqual(['stop {"snapshot":false}']);

		project = makeProject({ class: 'small' });
		fail = { startOp: true };
		await expect(api.changeMachineSize('kanali', 'large')).rejects.toThrow(
			'kanali is large now, but it did not finish starting. The host did not answer.'
		);

		project = makeProject({ class: 'small' });
		fail = { size: true, start: true };
		await expect(api.changeMachineSize('kanali', 'xl')).rejects.toMatchObject({
			code: 'payment_required',
			message: 'kanali is still small, and it did not start again. Your Solo plan runs 8 GB at once.'
		});
	});

	it('goes on after the api was away for half a minute', async () => {
		vi.useFakeTimers();
		fail = { blips: 24 };
		const change = api.changeMachineSize('kanali', 'large');
		await vi.advanceTimersByTimeAsync(40_000);
		await expect(change).resolves.toMatchObject({ machine: { size: 'large', state: 'running' } });
	});

	it('the store shows the new size, and after a failure the state the machine is in', async () => {
		const store = new WorkspaceStore();
		await store.init({ machine: 'kanali' });
		const change = store.changeMachineSize('kanali', 'large');
		expect(store.restartingMachine).toBe(true);
		await change;
		expect(store.restartingMachine).toBe(false);
		expect(store.machines[0]).toMatchObject({ size: 'large', state: 'running' });

		fail = { stopOp: true };
		await expect(store.changeMachineSize('kanali', 'small')).rejects.toThrow('still large');
		expect(store.restartingMachine).toBe(false);
		await vi.waitFor(() => expect(store.machines[0].state).toBe('error'));
		store.dispose();
	});
});
