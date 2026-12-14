import { describe, expect, it } from 'vitest';
import { parseGitHubRepo, suggestMachineSlug } from './githubRepo';

describe('parseGitHubRepo', () => {
	it('normalizes bare owner/repo, HTTPS, SSH, and github.com forms', () => {
		expect(parseGitHubRepo('Heracraft/repose')).toEqual({
			owner: 'Heracraft',
			repo: 'repose',
			fullName: 'Heracraft/repose',
			remoteUrl: 'github.com/heracraft/repose'
		});
		expect(parseGitHubRepo('https://github.com/Acme/Payments.API.git')).toEqual({
			owner: 'Acme',
			repo: 'Payments.API',
			fullName: 'Acme/Payments.API',
			remoteUrl: 'github.com/acme/payments.api'
		});
		expect(parseGitHubRepo('https://www.github.com/org-1/web_app/?tab=readme#top')).toEqual({
			owner: 'org-1',
			repo: 'web_app',
			fullName: 'org-1/web_app',
			remoteUrl: 'github.com/org-1/web_app'
		});
		expect(parseGitHubRepo('git@github.com:acme/billing-service.git')).toEqual({
			owner: 'acme',
			repo: 'billing-service',
			fullName: 'acme/billing-service',
			remoteUrl: 'github.com/acme/billing-service'
		});
		expect(parseGitHubRepo('ssh://git@github.com/acme/infra.git')).toEqual({
			owner: 'acme',
			repo: 'infra',
			fullName: 'acme/infra',
			remoteUrl: 'github.com/acme/infra'
		});
		expect(parseGitHubRepo('github.com/sveltejs/kit/')).toEqual({
			owner: 'sveltejs/kit'.split('/')[0],
			repo: 'kit',
			fullName: 'sveltejs/kit',
			remoteUrl: 'github.com/sveltejs/kit'
		});
	});

	it('rejects non-GitHub hosts, extra path segments, spaces, and invalid names', () => {
		expect(parseGitHubRepo('')).toBeNull();
		expect(parseGitHubRepo('   ')).toBeNull();
		expect(parseGitHubRepo('only-one-segment')).toBeNull();
		expect(parseGitHubRepo('https://gitlab.com/acme/web')).toBeNull();
		expect(parseGitHubRepo('git@gitlab.com:acme/web.git')).toBeNull();
		expect(parseGitHubRepo('github.com/acme/web/tree/main')).toBeNull();
		expect(parseGitHubRepo('acme/..')).toBeNull();
		expect(parseGitHubRepo('acme/.')).toBeNull();
		expect(parseGitHubRepo('ac me/web')).toBeNull();
		expect(parseGitHubRepo('owner_bad/web')).toBeNull();
	});
});

describe('suggestMachineSlug', () => {
	it('derives clean slugs from GitHub repositories and avoids collisions', () => {
		expect(suggestMachineSlug('https://github.com/Acme/Payments.API.git')).toBe('payments-api');
		expect(suggestMachineSlug('acme/my_repo', ['my-repo'])).toBe('my-repo-2');
		expect(suggestMachineSlug('acme/my_repo', ['my-repo', 'MY-REPO-2'])).toBe('my-repo-3');
		expect(suggestMachineSlug('')).toBe('');
	});

	it('caps long repository names at 40 characters without trailing dashes', () => {
		const slug = suggestMachineSlug(
			'acme/super-long-repository-name-that-exceeds-forty-characters-cleanly'
		);
		expect(slug.length).toBeLessThanOrEqual(40);
		expect(slug.endsWith('-')).toBe(false);
	});
});
