import { repoName } from './machineName';

export interface ParsedGitHubRepo {
	owner: string;
	repo: string;
	/** Display form preserving user-typed case: owner/repo. */
	fullName: string;
	/** Normalized control-plane remote_url: github.com/owner/repo (lowercased). */
	remoteUrl: string;
}

const OWNER_RE = /^[A-Za-z0-9-]{1,39}$/;
const REPO_RE = /^[A-Za-z0-9._-]{1,100}$/;

/**
 * Parses a GitHub repository reference in any common form:
 * - `owner/repo`
 * - `https://github.com/owner/repo` (with optional `.git`, trailing slash, or query/hash)
 * - `github.com/owner/repo`
 * - `git@github.com:owner/repo.git`
 * - `ssh://git@github.com/owner/repo.git`
 *
 * Returns null when the string is not a valid GitHub `owner/repo` target.
 */
export function parseGitHubRepo(raw: string): ParsedGitHubRepo | null {
	let s = raw.trim();
	if (!s || /\s/.test(s)) return null;

	// Strip URL query/fragment if pasted from a browser address bar.
	s = s.replace(/[?#].*$/, '');

	// Handle SSH SCP-like form: git@github.com:owner/repo(.git)
	if (/^git@github\.com:/i.test(s)) {
		s = s.slice('git@github.com:'.length);
	} else if (/^(?:ssh|https?):\/\//i.test(s)) {
		s = s.replace(/^(?:ssh|https?):\/\//i, '');
		s = s.replace(/^[^/@]+@/, '');
		if (!/^(?:www\.)?github\.com\//i.test(s)) return null;
		s = s.replace(/^(?:www\.)?github\.com\//i, '');
	} else if (/^(?:www\.)?github\.com\//i.test(s)) {
		s = s.replace(/^(?:www\.)?github\.com\//i, '');
	} else if (s.includes('://') || s.includes(':')) {
		return null;
	}

	s = s.replace(/^\/+|\/+$/g, '').replace(/\.git$/i, '');
	const parts = s.split('/');
	if (parts.length !== 2) return null;

	const [owner, repo] = parts;
	if (!owner || !repo || repo === '.' || repo === '..') return null;
	if (!OWNER_RE.test(owner) || !REPO_RE.test(repo)) return null;

	return {
		owner,
		repo,
		fullName: `${owner}/${repo}`,
		remoteUrl: `github.com/${owner.toLowerCase()}/${repo.toLowerCase()}`
	};
}

/**
 * Derives a clean, unique machine slug from a repository name or URL,
 * matching the API's slug rules (`[a-z0-9-]`, max 40 chars) and avoiding
 * collisions with existing machines (`taken`).
 */
export function suggestMachineSlug(repoInput: string, taken: Iterable<string> = []): string {
	const parsed = parseGitHubRepo(repoInput);
	const rawBase = parsed ? parsed.repo : repoName(repoInput);
	const base = rawBase
		.toLowerCase()
		.replace(/[^a-z0-9-]+/g, '-')
		.replace(/-{2,}/g, '-')
		.replace(/^-+|-+$/g, '')
		.slice(0, 40)
		.replace(/-+$/, '');

	if (!base) return '';

	const used = new Set<string>();
	for (const t of taken) {
		const norm = t.trim().toLowerCase();
		if (norm) used.add(norm);
	}

	if (!used.has(base)) return base;

	for (let n = 2; n <= 99; n++) {
		const suffix = `-${n}`;
		const candidate = `${base.slice(0, 40 - suffix.length).replace(/-+$/, '')}${suffix}`;
		if (!used.has(candidate)) return candidate;
	}
	return base;
}
