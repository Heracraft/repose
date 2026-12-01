// Slice D's connectors on the dashboard (DECISIONS I-1856, I-1860):
// GitHub connects through the App's install (the install URL carries a
// state, GitHub's answer comes back to the connect page, a GitHub user
// who cannot see the installation is refused); Cloudflare connects with an
// account id and a token; Azure and GCP connect, then show each scope's
// federated credential or principal and the CLI commands. With
// REPOSE_SHOTS_DIR set, every state is captured at 1440 and 390, light
// and dark, at 1x (CLAUDE.md "Judge visuals at real size").
import { test, expect, type Page, type Locator } from '@playwright/test';
import { signIn, apiURLFromEnv, cleanSlate } from './helpers';

cleanSlate();

const auth = { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' };

async function shots(page: Page, name: string, region?: Locator): Promise<void> {
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (!dir) return;
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			if (region) await region.evaluate((el) => el.scrollIntoView({ block: 'start' }));
			await page.screenshot({ path: `${dir}/connectors-${name}-${width}-${scheme}.png` });
		}
	}
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.emulateMedia({ colorScheme: null });
}

async function api(path: string, init: RequestInit = {}): Promise<Response> {
	return fetch(`${apiURLFromEnv()}${path}`, { ...init, headers: auth });
}

test.afterAll(async () => {
	for (const name of ['github', 'cloudflare', 'azure', 'gcp', 'coolify-nomcp']) {
		await api(`/me/connectors/${name}`, { method: 'DELETE' });
	}
	// Connecting GitHub made the app the account's mode (I-1872).
	await api('/me', { method: 'PATCH', body: JSON.stringify({ github: { mode: 'login' } }) });
});

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

test('GitHub connects through the App install', async ({ page }) => {
	await page.goto('/settings/connectors');
	await page.getByTestId('connect-github').click();
	await expect(page).toHaveURL('/settings/connectors/connect/github');
	await expect(page.getByRole('heading', { name: 'Connect GitHub' })).toBeVisible();
	await expect(page.getByLabel('Token')).toHaveCount(0);
	await shots(page, 'connect-github');

	// The button asks for the install URL and goes to GitHub with a state.
	let installURL = '';
	await page.route('https://github.com/**', async (route) => {
		installURL = route.request().url();
		await route.fulfill({ status: 200, contentType: 'text/html', body: '<p>GitHub</p>' });
	});
	await page.getByTestId('github-install').click();
	await expect.poll(() => installURL).toContain('/apps/repose-test/installations/new?state=');
	const state = new URL(installURL).searchParams.get('state') ?? '';
	expect(state).toMatch(/^[0-9a-f-]{36}$/);

	// GitHub sends another GitHub user's code: refused, nothing kept.
	await page.goto(
		`/settings/connectors/connect/github?installation_id=4242&code=other-user&state=${state}`
	);
	await expect(page.getByTestId('connect-error')).toBeVisible();
	await shots(page, 'connect-github-refused');
	expect((await api('/me/connectors/github')).status).toBe(404);

	// A state from another tab, or none kept here (a link someone sent):
	// refused before the api is asked.
	await page.evaluate(() => sessionStorage.setItem('repose.github.install.state', 'mine'));
	await page.goto('/settings/connectors/connect/github?installation_id=4242&code=c1&state=theirs');
	await expect(page.getByTestId('connect-error')).toBeVisible();
	await page.evaluate(() => sessionStorage.removeItem('repose.github.install.state'));
	await page.goto('/settings/connectors/connect/github?installation_id=4242&code=c1&state=any');
	await expect(page.getByTestId('connect-error')).toBeVisible();
	// Without a code nothing new connects.
	await page.goto('/settings/connectors/connect/github?installation_id=4242&setup_action=update');
	await expect(page.getByTestId('connect-error')).toBeVisible();

	// The installer's own code: connected, on its page, no token anywhere.
	await page.evaluate(() => sessionStorage.setItem('repose.github.install.state', 's1'));
	await page.goto(
		'/settings/connectors/connect/github?installation_id=4242&code=c2&state=s1&setup_action=install'
	);
	await expect(page).toHaveURL('/settings/connectors/github');
	await expect(page.getByRole('heading', { name: 'github', exact: true })).toBeVisible();
	await expect(page.getByText('acme', { exact: true })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Change repositories' })).toBeVisible();
	await expect(page.getByRole('button', { name: 'Change details' })).toHaveCount(0);
	await shots(page, 'github');
	// Back from a change made on GitHub, with no code: refreshed.
	await page.goto('/settings/connectors/connect/github?installation_id=4242&setup_action=update');
	await expect(page).toHaveURL('/settings/connectors/github');
	// Connecting made the app what the machines use (I-1872).
	expect((await (await api('/me')).json()).github.mode).toBe('app');

	// GitHub would not refresh the token (I-1874): the banner sends the
	// user through GitHub again, and a check cannot mend it.
	const broke = await fetch(`${process.env.FAKEAPI_ADMIN_URL}/connector`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ name: 'github', broken: true })
	});
	expect(broke.ok).toBe(true);
	await page.reload();
	const banner = page.getByTestId('connector-broken');
	await expect(banner).toBeVisible();
	await expect(banner.getByTestId('github-signin')).toHaveAttribute(
		'href',
		'/settings/connectors/connect/github'
	);
	await expect(banner.getByRole('button')).toHaveCount(0);
	await shots(page, 'github-signin-needed', banner);
	await banner.getByTestId('github-signin').click();
	await expect(page).toHaveURL('/settings/connectors/connect/github');
	// GitHub sends the sign-in back: mended.
	await page.evaluate(() => sessionStorage.setItem('repose.github.install.state', 's2'));
	await page.goto(
		'/settings/connectors/connect/github?installation_id=4242&code=c3&state=s2&setup_action=update'
	);
	await expect(page).toHaveURL('/settings/connectors/github');
	await expect(page.getByTestId('connector-broken')).toHaveCount(0);

	// A typed installation id never connects (the api refuses it too).
	const r = await api('/me/connectors', {
		method: 'POST',
		body: JSON.stringify({ kind: 'github', name: 'gh2', inputs: { installation_id: '999' } })
	});
	expect(r.status).toBe(400);
});

test('Cloudflare connects with an account id and a token', async ({ page }) => {
	await page.goto('/settings/connectors/connect/cloudflare');
	await expect(page.getByRole('heading', { name: 'Connect Cloudflare' })).toBeVisible();
	await page.getByLabel('Account id').fill('not-an-id');
	await page.getByLabel('Token').fill('cf-tok');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page.getByTestId('connect-error')).toBeVisible();
	await expect(page).toHaveURL('/settings/connectors/connect/cloudflare');
	await shots(page, 'connect-cloudflare-refused');
	await page.getByLabel('Account id').fill('0123456789ABCDEF0123456789abcdef');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/cloudflare');
	await expect(page.getByText('0123456789abcdef0123456789abcdef')).toBeVisible();
	await expect(page.getByText('https://mcp.cloudflare.com/mcp')).toBeVisible();
	expect(await page.content()).not.toContain('cf-tok');
	await shots(page, 'cloudflare');
});

test('Azure shows each scope its federated credential', async ({ page }) => {
	await page.goto('/settings/connectors/connect/azure');
	await expect(page.getByLabel(/Viewer client id/)).toHaveCount(0);
	await page.getByLabel('Tenant id').fill('aaaaaaaa-0000-0000-0000-000000000000');
	await shots(page, 'connect-azure');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/azure');
	await expect(page.getByTestId('connector-broken')).toBeVisible();
	const setup = page.getByTestId('connector-setup');
	await expect(setup).toContainText('az ad app federated-credential create');
	await expect(setup).toContainText('api://AzureADTokenExchange');
	await expect(setup).toContainText('repose:connector:');
	await shots(page, 'azure-setup', setup);
	await page.getByRole('button', { name: 'Change details' }).click();
	await expect(page.getByLabel('viewer client id')).toBeVisible();
	await expect(page.getByLabel('editor client id')).toBeVisible();
});

test('GCP shows each scope its principal', async ({ page }) => {
	await page.goto('/settings/connectors/connect/gcp');
	await expect(page.getByRole('heading', { name: 'Connect Google Cloud' })).toBeVisible();
	await page.getByLabel('Workload identity provider').fill('projects/123/pools');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page.getByTestId('connect-error')).toBeVisible();
	await expect(page).toHaveURL('/settings/connectors/connect/gcp');
	await page
		.getByLabel('Workload identity provider')
		.fill('projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose');
	await shots(page, 'connect-gcp');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/gcp');
	const setup = page.getByTestId('connector-setup');
	await expect(setup).toContainText('gcloud');
	await expect(setup).toContainText(
		'principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/repose/subject/repose:connector:'
	);
	await expect(setup).toContainText('google.subject=assertion.sub');
	await expect(setup).toContainText('--attribute-condition=');
	await shots(page, 'gcp-setup', setup);
	// A scope's service account can be added after connect.
	await page.getByRole('button', { name: 'Change details' }).click();
	await expect(page.getByLabel('editor service account')).toBeVisible();
});

test('Coolify connects with MCP off and says how to get tools', async ({ page }) => {
	await page.goto('/settings/connectors/connect/coolify');
	await page.getByText('More options').click();
	await page.getByLabel('Name').fill('coolify-nomcp');
	await page.getByLabel('Coolify address').fill('https://nomcp.example.com');
	await page.getByLabel('Token').fill('cool-tok-2');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/coolify-nomcp');
	await expect(page.getByTestId('connector-tools').getByRole('code')).toBeVisible();
	await shots(page, 'coolify-nomcp');
	await api('/me/connectors/coolify-nomcp', { method: 'DELETE' });
});
