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
import type { Project } from '$lib/api/types';
import { createHostedMachine } from './hosted';
import { workspaceMode } from './mode.svelte';

function makeProject(overrides: Partial<Project> = {}): Project {
	return {
		id: '01900000-0000-7000-8000-000000000101',
		name: 'payments-api',
		slug: 'payments-api',
		remote_url: 'github.com/acme/payments-api',
		class: 'small',
		state: 'creating',
		agent_default: 'claude',
		hold_base_updates: false,
		base_version: '2026.12.14',
		config_revision_id: 'rev-1',
		volume_bytes: 20 * 1024 ** 3,
		created_at: '2026-12-14T00:00:00Z',
		cost_today_cents: 0,
		cost_month_cents: 0,
		keep_awake: false,
		checkout: 'payments-api',
		...overrides
	};
}

describe('listGitHubRepos client pagination and refresh', () => {
	const originalFetch = globalThis.fetch;

	beforeEach(() => {
		workspaceMode.setModeForTest('hosted');
	});

	afterEach(() => {
		globalThis.fetch = originalFetch;
		vi.restoreAllMocks();
	});

	it('sends search, pagination, and refresh=1 query params to /connectors/github/repos', async () => {
		const calls: string[] = [];
		globalThis.fetch = vi.fn(async (input) => {
			calls.push(String(input));
			return new Response(
				JSON.stringify({
					connected: true,
					automatic: true,
					mode: 'app',
					accounts: ['acme'],
					repositories: [
						{
							name: 'acme/brand-new',
							owner: 'acme',
							repo: 'brand-new',
							private: true,
							push: true,
							connector: 'gh-acme'
						}
					],
					total: 125,
					page: 2,
					per_page: 50,
					has_more: true,
					refreshed: true
				}),
				{ status: 200, headers: { 'Content-Type': 'application/json' } }
			);
		}) as typeof fetch;

		const res = await apiClient.listGitHubRepos({
			q: 'brand',
			page: 2,
			per_page: 50,
			refresh: true
		});

		expect(calls).toHaveLength(1);
		const u = new URL(calls[0]);
		expect(u.pathname).toBe('/v1/connectors/github/repos');
		expect(u.searchParams.get('q')).toBe('brand');
		expect(u.searchParams.get('page')).toBe('2');
		expect(u.searchParams.get('per_page')).toBe('50');
		expect(u.searchParams.get('refresh')).toBe('1');
		expect(res.total).toBe(125);
		expect(res.has_more).toBe(true);
		expect(res.refreshed).toBe(true);
		expect(res.repositories[0]?.private).toBe(true);
	});
});

describe('createHostedMachine GitHub clone & placement flow', () => {
	const originalFetch = globalThis.fetch;

	beforeEach(() => {
		workspaceMode.setModeForTest('hosted');
	});

	afterEach(() => {
		globalThis.fetch = originalFetch;
		vi.restoreAllMocks();
	});

	it('normalizes GitHub URLs, sets clone: true, and forwards placement/host', async () => {
		let sentBody: Record<string, unknown> | null = null;
		globalThis.fetch = vi.fn(async (_input, init) => {
			sentBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
			return new Response(JSON.stringify(makeProject()), {
				status: 201,
				headers: { 'Content-Type': 'application/json' }
			});
		}) as typeof fetch;

		const { machine } = await createHostedMachine({
			name: 'payments-api',
			size: 'small',
			repo: 'https://github.com/Acme/Payments-API.git',
			placement: 'own',
			host: 'host-mac-1'
		});

		expect(sentBody).toMatchObject({
			name: 'payments-api',
			class: 'small',
			remote_url: 'github.com/acme/payments-api',
			clone: true,
			placement: 'own',
			host: 'host-mac-1'
		});
		expect(machine.slug).toBe('payments-api');
		expect(machine.state).toBe('creating');
		expect(machine.default_repo).toBe('payments-api');
	});

	it('passes non-GitHub remotes without clone: true and omits repo fields when blank', async () => {
		const bodies: Record<string, unknown>[] = [];
		globalThis.fetch = vi.fn(async (_input, init) => {
			bodies.push(JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>);
			return new Response(JSON.stringify(makeProject({ name: 'blank', slug: 'blank' })), {
				status: 201,
				headers: { 'Content-Type': 'application/json' }
			});
		}) as typeof fetch;

		await createHostedMachine({
			name: 'gitlab-app',
			size: 'large',
			repo: 'https://gitlab.com/acme/web.git'
		});
		await createHostedMachine({
			name: 'blank',
			size: 'tiny'
		});

		expect(bodies[0]).toMatchObject({
			name: 'gitlab-app',
			class: 'large',
			remote_url: 'gitlab.com/acme/web'
		});
		expect(bodies[0]?.clone).toBeUndefined();

		expect(bodies[1]).toMatchObject({
			name: 'blank',
			class: 'tiny'
		});
		expect(bodies[1]?.remote_url).toBeUndefined();
		expect(bodies[1]?.clone).toBeUndefined();
	});
});
