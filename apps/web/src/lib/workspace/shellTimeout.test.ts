import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: { PUBLIC_API_URL: 'https://api.repose.test/v1', PUBLIC_WORKSPACE_MODE: 'local' }
}));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));

import { runThreadShell, SHELL_REQUEST_TIMEOUT_MS } from './api';

/** inlineShellCommandTimeout in internal/workspace/commands.go. */
const DAEMON_LIMIT_MS = 50_000;

describe('an inline ! command', () => {
	beforeEach(() => vi.useFakeTimers());
	afterEach(() => {
		vi.useRealTimers();
		vi.unstubAllGlobals();
	});

	it("waits for the daemon's own timeout, and takes its answer", async () => {
		expect(SHELL_REQUEST_TIMEOUT_MS).toBeGreaterThan(DAEMON_LIMIT_MS);
		vi.stubGlobal(
			'fetch',
			vi.fn(
				(_url: string, init: RequestInit) =>
					new Promise<Response>((resolve, reject) => {
						init.signal?.addEventListener('abort', () =>
							reject(new DOMException('aborted', 'AbortError'))
						);
						setTimeout(
							() =>
								resolve(
									new Response(
										JSON.stringify({
											summary: { id: 't', machine: 'm' },
											turn: { id: 'x', index: 0, steps: [{ id: 's', exit_code: 124 }] }
										})
									)
								),
							DAEMON_LIMIT_MS + 500
						);
					})
			)
		);
		const res = runThreadShell('m', 't', 'npm run dev');
		await vi.advanceTimersByTimeAsync(DAEMON_LIMIT_MS + 600);
		expect((await res).compact?.turn?.steps[0].exit_code).toBe(124);
	});

	it('gives up on a daemon that never answers', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(
				(_url: string, init: RequestInit) =>
					new Promise((_, reject) =>
						init.signal?.addEventListener('abort', () =>
							reject(new DOMException('aborted', 'AbortError'))
						)
					)
			)
		);
		const res = runThreadShell('m', 't', 'x').catch((e) => e);
		await vi.advanceTimersByTimeAsync(SHELL_REQUEST_TIMEOUT_MS + 10);
		expect((await res).code).toBe('timeout');
	});
});
