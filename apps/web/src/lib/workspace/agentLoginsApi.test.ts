// The agent login client functions against a stubbed fetch: the routes and
// bodies of docs/interfaces/workspace-agent-logins.md, and where the pasted
// code travels.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: '', PUBLIC_WORKSPACE_MODE: 'local' }
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'test-jwt-token')
}));

import * as api from './api';
import { workspaceMode } from './mode.svelte';
import { forgetDaemon } from './daemonFeatures';

const CODE = 'canary-code-0123456789';

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});
}

const entry = {
	agent: 'claude',
	label: 'Claude Code',
	installed: true,
	flow: 'paste_code',
	login: 'not_logged_in',
	attempt: null
};

describe('agent login client', () => {
	const origFetch = globalThis.fetch;
	let calls: { url: string; init: RequestInit | undefined }[] = [];
	let respond: (url: string, init: RequestInit | undefined) => Response;

	beforeEach(() => {
		calls = [];
		respond = () => jsonResponse({ agent: entry });
		workspaceMode.setModeForTest('local');
		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/health')) return jsonResponse({ ok: true });
			calls.push({ url, init });
			return respond(url, init);
		}) as typeof fetch;
	});

	afterEach(() => {
		forgetDaemon();
		globalThis.fetch = origFetch;
	});

	it('lists a machine and defaults what the daemon left out', async () => {
		respond = () => jsonResponse({ agents: [{ ...entry, attempt: undefined, methods: null }] });
		const res = await api.getAgentLogins('kanali');
		expect(calls[0].url).toBe('/api/v1/machines/kanali/agent-logins');
		expect((calls[0].init?.method ?? 'GET').toUpperCase()).toBe('GET');
		expect(res?.agents).toHaveLength(1);
		expect(res?.agents[0].attempt).toBeNull();
		expect(res?.agents[0].methods).toEqual([]);
		expect(res?.agents[0].secret_names).toEqual([]);
	});

	it('answers null for a machine with no agent logins (404)', async () => {
		respond = () => jsonResponse({ error: 'not found' }, 404);
		await expect(api.getAgentLogins('kanali')).resolves.toBeNull();
	});

	it('still throws what is not a 404', async () => {
		respond = () => jsonResponse({ error: 'boom' }, 500);
		await expect(api.getAgentLogins('kanali')).rejects.toBeInstanceOf(api.WorkspaceApiError);
	});

	it('reads one agent', async () => {
		const res = await api.getAgentLogin('kanali', 'claude');
		expect(calls[0].url).toBe('/api/v1/machines/kanali/agent-logins/claude');
		expect(res.agent).toBe('claude');
	});

	it('starts an attempt with an empty body, or a method when given', async () => {
		respond = () => jsonResponse({ agent: entry, joined: true });
		const res = await api.startAgentLogin('kanali', 'codex');
		expect(calls[0].url).toBe('/api/v1/machines/kanali/agent-logins/codex/attempt');
		expect(calls[0].init?.method).toBe('POST');
		expect(JSON.parse(String(calls[0].init?.body))).toEqual({});
		expect(res.joined).toBe(true);

		await api.startAgentLogin('kanali', 'claude', 'subscription');
		expect(JSON.parse(String(calls[1].init?.body))).toEqual({ method: 'subscription' });
	});

	it('reports joined false unless the daemon says true', async () => {
		respond = () => jsonResponse({ agent: entry });
		expect((await api.startAgentLogin('kanali', 'codex')).joined).toBe(false);
	});

	it('sends the code in the request body and nowhere else', async () => {
		await api.submitAgentLoginCode('kanali', 'claude', 'a1', CODE);
		const call = calls[0];
		expect(call.url).toBe('/api/v1/machines/kanali/agent-logins/claude/attempt/code');
		expect(call.url).not.toContain(CODE);
		expect(call.init?.method).toBe('POST');
		expect(JSON.parse(String(call.init?.body))).toEqual({ attempt_id: 'a1', code: CODE });
		const headers = new Headers(call.init?.headers);
		headers.forEach((value) => expect(value).not.toContain(CODE));
	});

	it('carries the daemon code on a refused code, never the code itself', async () => {
		respond = () => jsonResponse({ error: 'attempt is not awaiting a code', code: 'not_awaiting_code' }, 409);
		const err = await api.submitAgentLoginCode('kanali', 'claude', 'a1', CODE).catch((e) => e);
		expect(err).toBeInstanceOf(api.WorkspaceApiError);
		expect(err.code).toBe('not_awaiting_code');
		expect(String(err.message)).not.toContain(CODE);
	});

	it('cancels with DELETE', async () => {
		await api.cancelAgentLogin('kanali', 'agy');
		expect(calls[0].url).toBe('/api/v1/machines/kanali/agent-logins/agy/attempt');
		expect(calls[0].init?.method).toBe('DELETE');
	});

	it('subscribes to agent_login.updated on the event stream', () => {
		expect(api.WORKSPACE_SSE_TYPES).toContain('agent_login.updated');
	});
});
