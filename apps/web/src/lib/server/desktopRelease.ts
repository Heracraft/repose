// Server-side resolver for the current stable Repose Desktop release
// (`Heracraft/repose-desktop`). Never imports from `apps/desktop/` because
// `.dockerignore` excludes `apps/desktop` from the web container build.
import type { DesktopTarget } from '$lib/desktopDownload';
import { DESKTOP_LATEST_RELEASE_URL } from '$lib/links';

export const DESKTOP_RELEASE_REPO_BASE = 'https://github.com/Heracraft/repose-desktop';
export const DESKTOP_STABLE_MANIFEST_URL = `${DESKTOP_RELEASE_REPO_BASE}/releases/download/desktop-stable/manifest.json`;
export const DESKTOP_STABLE_INSTALLER_URL = `${DESKTOP_RELEASE_REPO_BASE}/releases/download/desktop-stable/install-desktop.sh`;

export const DESKTOP_CACHE_TTL_MS = 5 * 60 * 1000;
export const DESKTOP_FETCH_TIMEOUT_MS = 3500;

const VERSION_RE = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$/;
const MAX_VERSION_LEN = 64;

export interface DesktopReleaseInfo {
	readonly version: string | null;
	readonly publishedAt: string | null;
	readonly releaseUrl: string;
	readonly assets: Readonly<Record<DesktopTarget, string>>;
}

export interface DesktopFetchOptions {
	fetchFn?: typeof fetch;
	now?: number;
	timeoutMs?: number;
	bypassCache?: boolean;
}

const FALLBACK_ASSETS: Readonly<Record<DesktopTarget, string>> = {
	'macos-arm64': DESKTOP_LATEST_RELEASE_URL,
	'macos-x64': DESKTOP_LATEST_RELEASE_URL,
	'linux-deb': DESKTOP_LATEST_RELEASE_URL,
	'linux-rpm': DESKTOP_LATEST_RELEASE_URL,
	'linux-tarball': DESKTOP_LATEST_RELEASE_URL
};

const FALLBACK_RELEASE: DesktopReleaseInfo = {
	version: null,
	publishedAt: null,
	releaseUrl: DESKTOP_LATEST_RELEASE_URL,
	assets: FALLBACK_ASSETS
};

/** Validates a semantic version string from the upstream manifest. */
export function isValidDesktopVersion(raw: unknown): raw is string {
	return (
		typeof raw === 'string' &&
		raw.length > 0 &&
		raw.length <= MAX_VERSION_LEN &&
		!raw.includes('..') &&
		VERSION_RE.test(raw)
	);
}

/** Builds deterministic asset URLs for a verified Repose Desktop version. */
export function buildDesktopReleaseAssets(version: string): Readonly<Record<DesktopTarget, string>> {
	const base = `${DESKTOP_RELEASE_REPO_BASE}/releases/download/desktop-v${version}`;
	return {
		'macos-arm64': `${base}/Repose-${version}-macos-arm64.dmg`,
		'macos-x64': `${base}/Repose-${version}-macos-x64.dmg`,
		'linux-deb': `${base}/repose-desktop_${version}_amd64.deb`,
		'linux-rpm': `${base}/repose-desktop-${version}-1.x86_64.rpm`,
		'linux-tarball': `${base}/repose-desktop-linux-x86_64.tar.gz`
	};
}

let releaseCache: { value: DesktopReleaseInfo; expiresAt: number } | null = null;
let releaseInflight: Promise<DesktopReleaseInfo> | null = null;

let installerCache: { script: string; expiresAt: number } | null = null;
let installerInflight: Promise<string | null> | null = null;

/** Clears in-memory release and installer caches (for deterministic unit tests). */
export function resetDesktopReleaseCache(): void {
	releaseCache = null;
	releaseInflight = null;
	installerCache = null;
	installerInflight = null;
}

async function fetchWithTimeout(
	url: string,
	fetchFn: typeof fetch,
	timeoutMs: number,
	accept: string
): Promise<Response> {
	const controller = new AbortController();
	const timer = setTimeout(() => controller.abort(), timeoutMs);
	try {
		return await fetchFn(url, {
			method: 'GET',
			headers: { accept },
			signal: controller.signal
		});
	} finally {
		clearTimeout(timer);
	}
}

function parsePublishedAt(raw: unknown): string | null {
	if (typeof raw !== 'string') return null;
	const trimmed = raw.trim();
	if (!trimmed || trimmed.length > 64 || /\s/.test(trimmed)) return null;
	return Number.isFinite(Date.parse(trimmed)) ? trimmed : null;
}

async function loadReleaseUncached(
	fetchFn: typeof fetch,
	timeoutMs: number
): Promise<DesktopReleaseInfo | null> {
	try {
		const res = await fetchWithTimeout(
			DESKTOP_STABLE_MANIFEST_URL,
			fetchFn,
			timeoutMs,
			'application/json'
		);
		if (!res.ok) return null;
		const body: unknown = await res.json();
		if (!body || typeof body !== 'object') return null;
		const record = body as Record<string, unknown>;
		if (!isValidDesktopVersion(record.version)) return null;
		const version = record.version;
		const publishedAt = parsePublishedAt(record.publishedAt ?? record.published_at);
		return {
			version,
			publishedAt,
			releaseUrl: `${DESKTOP_RELEASE_REPO_BASE}/releases/tag/desktop-v${version}`,
			assets: buildDesktopReleaseAssets(version)
		};
	} catch {
		return null;
	}
}

/**
 * Resolves the latest stable Repose Desktop release with a 5-minute TTL cache
 * and 3.5s fetch timeout. Falls back gracefully to `DESKTOP_LATEST_RELEASE_URL`
 * without throwing when GitHub is unreachable or invalid.
 */
export async function getDesktopRelease(
	options: DesktopFetchOptions = {}
): Promise<DesktopReleaseInfo> {
	const now = options.now ?? Date.now();
	if (!options.bypassCache && releaseCache && now < releaseCache.expiresAt) {
		return releaseCache.value;
	}
	if (!options.bypassCache && releaseInflight) {
		return releaseInflight;
	}

	const fetchFn = options.fetchFn ?? globalThis.fetch;
	const timeoutMs = options.timeoutMs ?? DESKTOP_FETCH_TIMEOUT_MS;

	const run = (async (): Promise<DesktopReleaseInfo> => {
		const resolved = await loadReleaseUncached(fetchFn, timeoutMs);
		if (resolved) {
			const settledAt = options.now ?? Date.now();
			releaseCache = {
				value: resolved,
				expiresAt: settledAt + DESKTOP_CACHE_TTL_MS
			};
			return resolved;
		}
		return FALLBACK_RELEASE;
	})();

	if (!options.bypassCache) {
		releaseInflight = run;
		try {
			return await run;
		} finally {
			if (releaseInflight === run) releaseInflight = null;
		}
	}

	return run;
}

/** Resolves the direct redirect URL for a supported download target. */
export async function resolveDesktopDownloadUrl(
	target: DesktopTarget,
	options: DesktopFetchOptions = {}
): Promise<string> {
	const release = await getDesktopRelease(options);
	return release.assets[target] ?? DESKTOP_LATEST_RELEASE_URL;
}

async function loadInstallerUncached(
	fetchFn: typeof fetch,
	timeoutMs: number
): Promise<string | null> {
	try {
		const res = await fetchWithTimeout(
			DESKTOP_STABLE_INSTALLER_URL,
			fetchFn,
			timeoutMs,
			'text/plain'
		);
		if (!res.ok) return null;
		const text = await res.text();
		if (!text.startsWith('#!') || text.length > 512 * 1024) return null;
		return text;
	} catch {
		return null;
	}
}

/**
 * Fetches and caches `desktop-stable/install-desktop.sh` for 5 minutes.
 * Returns `null` on timeout, network failure, or non-shell payload so callers
 * can redirect to the GitHub Release asset URL instead.
 */
export async function getDesktopInstallScript(
	options: DesktopFetchOptions = {}
): Promise<string | null> {
	const now = options.now ?? Date.now();
	if (!options.bypassCache && installerCache && now < installerCache.expiresAt) {
		return installerCache.script;
	}
	if (!options.bypassCache && installerInflight) {
		return installerInflight;
	}

	const fetchFn = options.fetchFn ?? globalThis.fetch;
	const timeoutMs = options.timeoutMs ?? DESKTOP_FETCH_TIMEOUT_MS;

	const run = (async (): Promise<string | null> => {
		const script = await loadInstallerUncached(fetchFn, timeoutMs);
		if (script !== null) {
			const settledAt = options.now ?? Date.now();
			installerCache = {
				script,
				expiresAt: settledAt + DESKTOP_CACHE_TTL_MS
			};
			return script;
		}
		return null;
	})();

	if (!options.bypassCache) {
		installerInflight = run;
		try {
			return await run;
		} finally {
			if (installerInflight === run) installerInflight = null;
		}
	}

	return run;
}
