import { afterEach, describe, expect, it, vi } from 'vitest';
import { DESKTOP_LATEST_RELEASE_URL } from '$lib/links';
import {
	buildDesktopReleaseAssets,
	DESKTOP_CACHE_TTL_MS,
	DESKTOP_STABLE_INSTALLER_URL,
	DESKTOP_STABLE_MANIFEST_URL,
	getDesktopInstallScript,
	getDesktopRelease,
	isValidDesktopVersion,
	resetDesktopReleaseCache,
	resolveDesktopDownloadUrl
} from './desktopRelease';

afterEach(() => {
	resetDesktopReleaseCache();
	vi.restoreAllMocks();
});

describe('desktopRelease', () => {
	it('validates semver versions strictly and rejects traversal or shell characters', () => {
		expect(isValidDesktopVersion('0.1.8')).toBe(true);
		expect(isValidDesktopVersion('1.2.3-rc.1+build.4')).toBe(true);
		expect(isValidDesktopVersion('v0.1.8')).toBe(false);
		expect(isValidDesktopVersion('1.2.3-..')).toBe(false);
		expect(isValidDesktopVersion('../0.1.8')).toBe(false);
		expect(isValidDesktopVersion('0.1.8; rm -rf /')).toBe(false);
		expect(isValidDesktopVersion('')).toBe(false);
		expect(isValidDesktopVersion(null)).toBe(false);
	});

	it('builds verified GitHub Release asset URLs for all five targets', () => {
		const assets = buildDesktopReleaseAssets('0.1.8');
		expect(assets).toEqual({
			'macos-arm64':
				'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.1.8/Repose-0.1.8-macos-arm64.dmg',
			'macos-x64':
				'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.1.8/Repose-0.1.8-macos-x64.dmg',
			'linux-deb':
				'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.1.8/repose-desktop_0.1.8_amd64.deb',
			'linux-rpm':
				'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.1.8/repose-desktop-0.1.8-1.x86_64.rpm',
			'linux-tarball':
				'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.1.8/repose-desktop-linux-x86_64.tar.gz'
		});
	});

	it('fetches manifest.json, caches for 5 minutes, and re-fetches after TTL expiry', async () => {
		const fetchFn = vi.fn(async (input: RequestInfo | URL) => {
			expect(String(input)).toBe(DESKTOP_STABLE_MANIFEST_URL);
			return new Response(
				JSON.stringify({
					schema: 1,
					channel: 'stable',
					version: '0.1.8',
					publishedAt: '2026-12-25T20:00:00Z'
				}),
				{ status: 200, headers: { 'content-type': 'application/json' } }
			);
		}) as unknown as typeof fetch;

		const t0 = 1_700_000_000_000;
		const first = await getDesktopRelease({ fetchFn, now: t0 });
		expect(first.version).toBe('0.1.8');
		expect(first.publishedAt).toBe('2026-12-25T20:00:00Z');
		expect(first.releaseUrl).toBe(
			'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.1.8'
		);
		expect(fetchFn).toHaveBeenCalledTimes(1);

		const cached = await getDesktopRelease({ fetchFn, now: t0 + DESKTOP_CACHE_TTL_MS - 1 });
		expect(cached.version).toBe('0.1.8');
		expect(fetchFn).toHaveBeenCalledTimes(1);

		const expired = await getDesktopRelease({ fetchFn, now: t0 + DESKTOP_CACHE_TTL_MS + 1 });
		expect(expired.version).toBe('0.1.8');
		expect(fetchFn).toHaveBeenCalledTimes(2);
	});

	it('falls back gracefully to DESKTOP_LATEST_RELEASE_URL on network error, timeout, or invalid manifest', async () => {
		const failFetch = vi.fn(async () => {
			throw new Error('network unreachable');
		}) as unknown as typeof fetch;

		const fallback = await getDesktopRelease({ fetchFn: failFetch });
		expect(fallback.version).toBeNull();
		expect(fallback.publishedAt).toBeNull();
		expect(fallback.releaseUrl).toBe(DESKTOP_LATEST_RELEASE_URL);
		expect(await resolveDesktopDownloadUrl('macos-arm64', { fetchFn: failFetch })).toBe(
			DESKTOP_LATEST_RELEASE_URL
		);

		const badManifestFetch = vi.fn(async () => {
			return new Response(JSON.stringify({ version: 'not-a-semver' }), { status: 200 });
		}) as unknown as typeof fetch;

		const badFallback = await getDesktopRelease({ fetchFn: badManifestFetch });
		expect(badFallback.version).toBeNull();
		expect(badFallback.assets['linux-deb']).toBe(DESKTOP_LATEST_RELEASE_URL);

		const slowFetch = vi.fn(
			(_url: RequestInfo | URL, init?: RequestInit) =>
				new Promise<Response>((_resolve, reject) => {
					init?.signal?.addEventListener('abort', () => reject(new Error('aborted')));
				})
		) as unknown as typeof fetch;

		const timedOut = await getDesktopRelease({ fetchFn: slowFetch, timeoutMs: 25 });
		expect(timedOut.version).toBeNull();
		expect(timedOut.releaseUrl).toBe(DESKTOP_LATEST_RELEASE_URL);
	});

	it('fetches and caches install-desktop.sh and rejects non-shell responses', async () => {
		const scriptBody = '#!/usr/bin/env bash\nset -euo pipefail\necho "Installing Repose Desktop"\n';
		const fetchFn = vi.fn(async (input: RequestInfo | URL) => {
			expect(String(input)).toBe(DESKTOP_STABLE_INSTALLER_URL);
			return new Response(scriptBody, { status: 200 });
		}) as unknown as typeof fetch;

		const t0 = 1_700_000_000_000;
		expect(await getDesktopInstallScript({ fetchFn, now: t0 })).toBe(scriptBody);
		expect(await getDesktopInstallScript({ fetchFn, now: t0 + 1000 })).toBe(scriptBody);
		expect(fetchFn).toHaveBeenCalledTimes(1);

		resetDesktopReleaseCache();
		const htmlErrorFetch = vi.fn(async () => {
			return new Response('<html>Upstream gateway error</html>', { status: 200 });
		}) as unknown as typeof fetch;
		expect(await getDesktopInstallScript({ fetchFn: htmlErrorFetch })).toBeNull();
	});
});
