// Old URLs keep working: links in emails, docs, bookmarks and agents'
// notes outlive the pages they named. This is the dashboard's browser
// suite (owner, 2026-12-06, I-2021): everything else a browser test
// checked, an agent changing the UI checks for itself. The table of old
// fragments is tested row by row without a browser (legacyUrls.test.ts);
// here each kind of redirect runs once end to end.
import { test, expect } from '@playwright/test';
import { signIn, createProject, apiURLFromEnv, cleanSlate } from './helpers';
import { MOVED } from '../src/lib/docsMoved';

cleanSlate();

let projectId: string;

test.beforeAll(async () => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'redirects-app',
		remote_url: 'github.com/heracraft/redirects-app'
	});
	projectId = p.id;
});

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

// I-578: the account moved into Settings.
test('/account answers 308 to /settings and keeps a fragment', async ({ page, request }) => {
	for (const method of ['get', 'head'] as const) {
		const res = await request[method]('/account', { maxRedirects: 0 });
		expect(res.status()).toBe(308);
		expect(res.headers()['location']).toBe('/settings');
	}
	await page.goto('/account');
	await expect(page).toHaveURL('/settings');
	await page.goto('/account#machine-nix');
	await expect(page).toHaveURL('/settings/machine-nix');
});

// I-841: Settings sections and a project's sections became tabs.
test('old section fragments land on their tabs', async ({ page }) => {
	await page.goto('/settings#notifications');
	await expect(page).toHaveURL('/settings/notifications');
	await page.goto(`/projects/${projectId}#events`);
	await expect(page).toHaveURL(`/projects/${projectId}/events`);
	await page.goto(`/projects/${projectId}#snapshots`);
	await expect(page).toHaveURL(`/projects/${projectId}/snapshots`);
});

test('a project’s old Secrets page lands on Config', async ({ page }) => {
	await page.goto(`/projects/${projectId}/secrets`);
	await expect(page).toHaveURL(`/projects/${projectId}/config#secrets`);
});

test('every moved docs slug lands on its page', async ({ page }) => {
	for (const [from, to] of Object.entries(MOVED)) {
		await page.goto(`/docs/${from}`);
		await expect(page).toHaveURL(to === 'index' ? '/docs' : `/docs/${to}`);
	}
});

test('the GitHub connect link still opens the connect page', async ({ page }) => {
	const res = await page.goto('/connectors/connect/github');
	expect(res?.status()).toBeLessThan(400);
	await expect(page).toHaveURL('/connectors/connect/github');
});
