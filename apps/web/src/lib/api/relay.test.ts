import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({ env: { PUBLIC_API_URL: 'https://api.example.test/v1' } }));

const auth = vi.hoisted(() => ({ getAccessToken: vi.fn(async () => 'page-token') }));
vi.mock('$lib/auth.svelte', () => auth);

import { ApiError } from './errors';
import { createProject, listHosts } from './client';
import { registerWorkspaceHost, resetWorkspaceHost, webHost } from '$lib/workspace/host';

// A host that holds the login (Repose Desktop) sends the dashboard client's
// requests itself (I-2624): the page asks for no token and calls no fetch.

afterEach(() => {
	resetWorkspaceHost();
	vi.unstubAllGlobals();
	auth.getAccessToken.mockClear();
});

function hostWith(request: (path: string, init: { method: string; body?: string }) => Promise<Response>) {
	registerWorkspaceHost({
		...webHost,
		kind: 'desktop',
		transport: { controlPlane: { available: () => true, request } }
	});
}

describe('api relay', () => {
	it("sends the client's requests through the host, with no token and no fetch", async () => {
		const fetchSpy = vi.fn();
		vi.stubGlobal('fetch', fetchSpy);
		const request = vi.fn(async (path: string) =>
			path === '/hosts'
				? new Response(JSON.stringify([{ id: 'h1', name: 'mini', state: 'ready' }]), { status: 200 })
				: new Response(JSON.stringify({ id: 'p1', slug: 'made' }), { status: 201 })
		);
		hostWith(request);

		expect(await listHosts()).toEqual([{ id: 'h1', name: 'mini', state: 'ready' }]);
		await createProject({ name: 'made', class: 'small' });

		expect(request).toHaveBeenNthCalledWith(1, '/hosts', { method: 'GET', body: undefined });
		expect(request).toHaveBeenNthCalledWith(2, '/projects', {
			method: 'POST',
			body: JSON.stringify({ name: 'made', class: 'small' })
		});
		expect(fetchSpy).not.toHaveBeenCalled();
		expect(auth.getAccessToken).not.toHaveBeenCalled();
	});

	it("turns the api's refusal into the same ApiError the browser path throws", async () => {
		hostWith(
			async () =>
				new Response(
					JSON.stringify({
						error: {
							code: 'payment_required',
							message: 'Choose a plan.',
							detail: { reason: 'plan_limit' }
						}
					}),
					{ status: 402 }
				)
		);
		const err = await createProject({ name: 'made', class: 'xl' }).catch((e: unknown) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err).toMatchObject({ code: 'payment_required', status: 402 });
		expect((err as ApiError).detail?.reason).toBe('plan_limit');
	});

	it('goes back to the page token and fetch when the web host returns', async () => {
		hostWith(async () => new Response('[]', { status: 200 }));
		resetWorkspaceHost();
		const fetchSpy = vi.fn(async () => new Response('[]', { status: 200 }));
		vi.stubGlobal('fetch', fetchSpy);

		await listHosts();
		expect(auth.getAccessToken).toHaveBeenCalledTimes(1);
		expect(fetchSpy).toHaveBeenCalledWith(
			'https://api.example.test/v1/hosts',
			expect.objectContaining({ headers: { Authorization: 'Bearer page-token' } })
		);
	});
});
