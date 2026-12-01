// Checklist: "Settings: timezone, email toggle, ntfy URL, test button." and
// "Account deletion flow requires typing the handle and explains
// retention." The account is a section of Settings (DECISIONS I-578), and
// Settings is four tabs: General, Notifications, Secrets, machine.nix (I-841).
import { test, expect, type Page } from '@playwright/test';
import { apiURLFromEnv, BASE_URL, fail, failNext, signIn, unfail, cleanSlate } from './helpers';

cleanSlate();

/** machine.nix is a Settings tab only for an account with a Nix project
 *  (I-1490), so the tests that count the tabs make one rather than rely on
 *  a project another spec left behind (alone, they had none). */
const nixProjects: string[] = [];
async function withNixProject(): Promise<void> {
	const res = await fetch(`${apiURLFromEnv()}/projects`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({
			name: `tabs-nix-${Math.random().toString(36).slice(2, 8)}`,
			class: 'large',
			guest_runtime: 'nix'
		})
	});
	if (!res.ok) throw new Error(`create: ${res.status} ${await res.text()}`);
	nixProjects.push((await res.json()).id);
}
test.afterAll(async () => {
	for (const id of nixProjects) {
		await fetch(`${apiURLFromEnv()}/projects/${id}`, {
			method: 'DELETE',
			headers: { Authorization: 'Bearer playwright' }
		});
	}
});

/**
 * The viewport at 1440 and 390 in both schemes, at 1x, for the review
 * CLAUDE.md asks for ("Judge visuals at real size"). Written only with
 * REPOSE_SHOTS_DIR set, as triggers.spec.ts does.
 */
async function shots(page: Page, name: string, into?: string): Promise<void> {
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (!dir) return;
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			// A section further down the page is judged where a visitor
			// sees it, not above the fold it is not on (CLAUDE.md "Judge
			// visuals at real size").
			if (into) await page.locator(into).scrollIntoViewIfNeeded();
			await page.screenshot({ path: `${dir}/${name}-${width}-${scheme}.png` });
		}
	}
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.emulateMedia({ colorScheme: null });
}

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

/** The success toasts, newest included. */
const ok = (page: Page) => page.locator('[data-sonner-toast][data-type="success"]');

/** The Settings tabs, by name. */
const tab = (page: import('@playwright/test').Page, name: string) =>
	page.getByRole('navigation', { name: 'Settings' }).getByRole('link', { name, exact: true });

test('settings round-trips timezone, email toggle and ntfy URL, and the test button fires', async ({
	page
}) => {
	await page.goto('/settings');
	await expect(page).toHaveTitle(/^(\(\d+\) )?Settings · repose$/);

	// DECISIONS I-332: the checkbox and the timezone save on change, with a
	// toast; the ntfy URL has its own Save.
	// The account's own zone shows even when the browser's list lacks it (UTC).
	await expect(page.getByLabel('Timezone')).not.toHaveValue('');
	await page.getByLabel('Timezone').selectOption('Europe/Berlin');
	await expect(ok(page).filter({ hasText: 'Europe/Berlin' })).toBeVisible();

	await tab(page, 'Notifications').click();
	await expect(page).toHaveURL('/settings/notifications');
	await expect(page).toHaveTitle(/^(\(\d+\) )?Notifications · Settings · repose$/);
	await expect(tab(page, 'Notifications')).toHaveAttribute('aria-current', 'page');
	const emailToggle = page.getByRole('checkbox', { name: 'Email notifications' });
	await emailToggle.uncheck();
	await expect(ok(page).first()).toBeVisible();
	await expect(emailToggle).not.toBeChecked();

	const save = page
		.locator('form', { has: page.getByLabel('ntfy URL') })
		.getByRole('button', { name: 'Save', exact: true });
	await expect(save).toBeDisabled();
	await page.getByLabel('ntfy URL').fill('https://ntfy.sh/repose-test');
	await expect(save).toBeEnabled();
	await save.click();
	await expect(save).toBeDisabled();

	await page.reload();
	await expect(page.getByLabel('ntfy URL')).toHaveValue('https://ntfy.sh/repose-test');
	await expect(page.getByRole('checkbox', { name: 'Email notifications' })).not.toBeChecked();

	await page.getByRole('checkbox', { name: 'Email notifications' }).check();
	await expect(page.getByRole('checkbox', { name: 'Email notifications' })).toBeChecked();

	// The outcome stays under the button, naming each channel (I-841).
	await page.getByRole('button', { name: 'Send test' }).click();
	const report = page.getByTestId('test-report');
	await expect(report).toContainText('email');
	await expect(report).toContainText('ntfy');
	await expect(report).not.toContainText('403');
	// A channel that refused it is named with the reason.
	await page.getByLabel('ntfy URL').fill('https://ntfy.sh/repose-fail');
	await save.click();
	await expect(save).toBeDisabled();
	await page.getByRole('button', { name: 'Send test' }).click();
	await expect(report).toContainText('403');

	await tab(page, 'General').click();
	await expect(page).toHaveURL('/settings');
	await expect(page.getByLabel('Timezone')).toHaveValue('Europe/Berlin');

	// Put the fake's account back for later specs.
	await tab(page, 'Notifications').click();
	await page.getByLabel('ntfy URL').fill('');
	await save.click();
	await expect(save).toBeDisabled();
	await page.reload();
	await expect(page.getByLabel('ntfy URL')).toHaveValue('');
});

// I-1282: the hold is a choice on the page, not a CLI-only setting
// (I-1266). It saves on change, like the email toggle, and survives a
// reload; a refused save puts the old choice back.
test('the hold saves on change and comes back after a reload', async ({ page }) => {
	await page.goto('/settings/notifications');
	// The hold's select, by its id: its label is a sentence.
	const hold = page.locator('select#hold-seconds');
	await expect(hold).toHaveValue('120');

	await hold.selectOption('0');
	await expect(ok(page).first()).toBeVisible();
	await page.reload();
	await expect(hold).toHaveValue('0');

	await failNext('PATCH', '/me', 'internal');
	await hold.selectOption('600');
	await expect(page.locator('[data-sonner-toast][data-type="error"]')).toBeVisible();
	await expect(hold).toHaveValue('0');

	// Put the fake's account back for later specs.
	await hold.selectOption('120');
	await expect(ok(page).first()).toBeVisible();
	await page.reload();
	await expect(hold).toHaveValue('120');
	await shots(page, 'settings-notifications');
});

// ENG-291: Slack is added on Slack's own page, which sends the browser
// back with ?slack=<result>. The test browser never reaches slack.com:
// the route below answers for it as Slack would after an Add.
test('Slack is added, posts to a channel, is tested and removed', async ({ page }) => {
	// Three sets of four screenshots on top of the flow.
	test.setTimeout(120_000);
	await page.goto('/settings/notifications');
	const section = page.locator('#slack');
	await expect(section.getByRole('heading', { level: 2, name: 'Slack' })).toBeVisible();
	await expect(section.getByRole('button', { name: 'Add to Slack' })).toBeVisible();
	await shots(page, 'settings-slack-off', '#slack');

	const asked: string[] = [];
	await page.route('https://slack.com/**', async (route) => {
		asked.push(route.request().url());
		await route.fulfill({
			status: 302,
			headers: { location: `${BASE_URL}/settings/notifications?slack=connected` }
		});
	});
	await section.getByRole('button', { name: 'Add to Slack' }).click();
	await expect(ok(page).first()).toBeVisible();
	expect(asked).toHaveLength(1);
	expect(asked[0]).toMatch(/^https:\/\/slack\.com\/oauth\/v2\/authorize\?/);
	// The result is said once: the query is gone, so a reload is quiet.
	await expect(page).toHaveURL('/settings/notifications');
	await expect(section.locator('.workspace')).toHaveText('Repose');

	const channel = page.getByLabel('Messages go to');
	await expect(channel).toHaveValue('');
	await expect(channel.locator('option')).toHaveText(['Direct message', '#general', '#agents']);
	await channel.selectOption('#agents');
	await expect(ok(page).filter({ hasText: '#agents' })).toBeVisible();
	await page.reload();
	await expect(page.getByLabel('Messages go to')).toHaveValue('C0AGENTS01');

	// A refused change shows the api's message and puts the choice back.
	await failNext('PATCH', '/me', 'invalid');
	await page.getByLabel('Messages go to').selectOption('Direct message');
	await expect(page.locator('[data-sonner-toast][data-type="error"]')).toBeVisible();
	await expect(page.getByLabel('Messages go to')).toHaveValue('C0AGENTS01');

	await page.getByRole('button', { name: 'Send test' }).click();
	await expect(page.getByTestId('test-report')).toContainText('Slack');
	await shots(page, 'settings-slack-on', '#slack');

	// Remove asks first, since it uninstalls the app from the workspace.
	await section.getByRole('button', { name: 'Remove…' }).click();
	const confirm = page.getByTestId('confirm-remove-slack');
	// The question names the workspace the app leaves.
	await expect(confirm).toContainText('Repose');
	await expect(confirm.getByRole('button', { name: 'Keep it' })).toBeFocused();
	await shots(page, 'settings-slack-remove', '#slack');
	await confirm.getByRole('button', { name: 'Keep it' }).click();
	await expect(confirm).toBeHidden();
	await expect(section.getByRole('button', { name: 'Remove…' })).toBeFocused();
	await section.getByRole('button', { name: 'Remove…' }).click();
	await confirm.getByRole('button', { name: 'Remove', exact: true }).click();
	await expect(ok(page).first()).toBeVisible();
	await expect(section.getByRole('button', { name: 'Add to Slack' })).toBeVisible();
	await expect(section.locator('.workspace')).toHaveCount(0);
});

test("Slack's answer when it was not added is one line, said once", async ({ page }) => {
	for (const result of ['cancelled', 'expired', 'failed', 'unavailable']) {
		await page.goto(`/settings/notifications?slack=${result}`);
		await expect(page.getByTestId('slack-return')).toBeVisible();
		// One line, not a toast as well.
		await expect(page.getByTestId('slack-return')).toHaveCount(1);
		await expect(ok(page)).toHaveCount(0);
		await expect(page).toHaveURL('/settings/notifications');
	}
	await shots(page, 'settings-slack-unavailable', '#slack');
	await page.reload();
	await expect(page.locator('#slack h2')).toBeVisible();
	await expect(page.getByTestId('slack-return')).toHaveCount(0);
});

test('a Slack install that stopped working offers Add to Slack again', async ({ page }) => {
	await page.route(/\/v1\/me$/, async (route) => {
		if (route.request().method() !== 'GET') return route.fallback();
		const res = await route.fetch();
		const me = await res.json();
		me.notify.slack = {
			workspace: 'Repose',
			team_id: 'T0FAKE',
			channel: { id: 'C0AGENTS01', name: 'agents' },
			broken_at: '2026-11-20T10:00:00Z'
		};
		await route.fulfill({ response: res, json: me });
	});
	await page.goto('/settings/notifications');
	const section = page.locator('#slack');
	await expect(section.locator('.hk-badge--warn')).toContainText('2026-11-20');
	await expect(section.getByRole('button', { name: 'Add to Slack again' })).toBeVisible();
	await expect(section.getByRole('combobox')).toHaveCount(0);
	await expect(section.getByRole('button', { name: 'Remove…' })).toBeVisible();
	await expect(page.getByLabel('Messages go to')).toHaveCount(0);
	await shots(page, 'settings-slack-broken', '#slack');
});

test('a failed email toggle reverts the checkbox', async ({ page }) => {
	await page.goto('/settings/notifications');
	const emailToggle = page.getByRole('checkbox', { name: 'Email notifications' });
	const was = await emailToggle.isChecked();
	await failNext('PATCH', '/me', 'internal');
	await emailToggle.click();
	await expect(page.locator('[data-sonner-toast][data-type="error"]')).toBeVisible();
	await expect(emailToggle).toBeChecked({ checked: was });
});

test('leaving Notifications with an unsaved ntfy URL asks first', async ({ page }) => {
	await page.goto('/settings/notifications');
	await page.getByLabel('ntfy URL').fill('https://ntfy.sh/repose-unsaved');

	// The page asks in place, with the house banner, not a native dialog.
	let dialogs = 0;
	page.on('dialog', (d) => {
		dialogs++;
		void d.dismiss();
	});

	// Other specs can leave questions pending, which the link's name counts.
	const projects = page
		.getByRole('navigation', { name: 'Dashboard' })
		.getByRole('link', { name: /^Projects\b/ });
	await projects.click();
	const ask = page.getByRole('alert').filter({ has: page.getByRole('button', { name: 'Stay' }) });
	await expect(ask).toBeVisible();
	await expect(page.getByRole('button', { name: 'Stay' })).toBeFocused();
	await page.getByRole('button', { name: 'Stay' }).click();
	await expect(ask).toHaveCount(0);
	// Focus goes back to the link that asked to leave, not to <body> (I-393).
	await expect(projects).toBeFocused();
	await expect(page.getByLabel('ntfy URL')).toHaveValue('https://ntfy.sh/repose-unsaved');
	await expect(page).toHaveURL('/settings/notifications');

	// Another Settings tab is a navigation too, and asks the same way.
	await tab(page, 'General').click();
	await expect(ask).toBeVisible();
	await page.getByRole('button', { name: 'Stay' }).click();
	await expect(tab(page, 'General')).toBeFocused();

	await projects.click();
	await page.getByRole('button', { name: 'Leave' }).click();
	await expect(page).toHaveURL('/projects');
	expect(dialogs).toBe(0);
});

// machine.nix is its own tab since I-841: an unsaved edit asks before
// another tab opens, with the same Stay and Leave.
test('leaving machine.nix unsaved for another tab asks first', async ({ page }) => {
	await page.goto('/settings/machine-nix');
	const nix = page.locator('#machine-nix');
	await nix.locator('.cm-content').click();
	await page.keyboard.type('{ }');
	await expect(nix.getByText('Unsaved changes')).toBeVisible();

	await tab(page, 'Secrets').click();
	const nixAsk = nix
		.getByRole('alert')
		.filter({ has: page.getByRole('button', { name: 'Stay', exact: true }) });
	await expect(nixAsk).toBeVisible();
	await expect(nixAsk.getByRole('button', { name: 'Stay', exact: true })).toBeFocused();
	await nixAsk.getByRole('button', { name: 'Leave', exact: true }).click();
	await expect(page).toHaveURL('/settings/secrets');
});

// A failed first load used to leave the page on "Loading…" for good.
test('/settings shows a failed first load and Retry loads it', async ({ page }) => {
	await page.goto('/settings');
	await expect(page.getByRole('heading', { name: 'Timezone' })).toBeVisible();
	// Every read fails until unfail: the rail's own read of /me in the
	// root layout (I-841) would otherwise take a one-shot failure.
	await fail('GET', '/me', 'internal');
	try {
		await page.reload();
		await expect(page.getByRole('alert')).toBeVisible();
	} finally {
		await unfail('GET', '/me');
	}
	const failed = page.getByRole('alert');
	await expect(page.getByText('Loading…')).toHaveCount(0);
	await expect(page.getByRole('heading', { level: 2, name: 'Account', exact: true })).toHaveCount(
		0
	);
	await failed.getByRole('button', { name: 'Retry' }).click();
	for (const heading of ['Account', 'Timezone', 'Delete account']) {
		await expect(page.getByRole('heading', { level: 2, name: heading, exact: true })).toBeVisible();
	}
	await expect(failed).toHaveCount(0);
});

// DECISIONS I-578, I-841: the account is the first section of General,
// under the tabs, and each tab holds its own sections once.
test('each Settings tab holds its own sections, the account first', async ({ page }) => {
	await withNixProject();
	await page.goto('/settings');
	const account = page.locator('#account');
	await expect(account.getByRole('heading', { level: 2, name: 'Account' })).toBeVisible();
	await expect(account.getByText('heracraft').first()).toBeVisible();
	await expect(account.getByText('Email')).toBeVisible();
	await expect(account.getByText('GitHub')).toBeVisible();
	await expect(page.getByRole('heading', { level: 2, name: 'Delete account' })).toBeVisible();
	const h2 = () => page.locator('main h2').allInnerTexts();
	expect(await h2()).toEqual(['Account', 'Timezone', 'Revoke certificates', 'Delete account']);
	const tabs = page.getByRole('navigation', { name: 'Settings' }).getByRole('link');
	await expect(tabs).toHaveText([
		'General',
		'Notifications',
		'Secrets',
		'API tokens',
		'machine.nix'
	]);
	await expect(tab(page, 'General')).toHaveAttribute('aria-current', 'page');

	// Secrets' head is its count ("2 secrets") and API tokens' likewise;
	// machine.nix has no head under its own tab (review IA). Connectors
	// and Hosts are places of the dashboard of their own (I-1880).
	for (const [name, url, headings] of [
		[
			'Notifications',
			'/settings/notifications',
			// Hold sits after Email and before the channels (I-1282): it is
			// about when, and the three below it about where.
			['Email', 'Hold', 'ntfy', 'Google Chat', 'Slack', 'Test']
		],
		['Secrets', '/settings/secrets', [/^(Secrets|\d+ secrets?)$/]],
		// API tokens' head is its count too ("3 tokens"), and "API tokens"
		// while the account has none (I-1322).
		['API tokens', '/settings/tokens', [/^(API tokens|\d+ tokens?)$/]],
		['machine.nix', '/settings/machine-nix', []]
	] as const) {
		await tab(page, name).click();
		await expect(page).toHaveURL(url);
		await expect(tab(page, name)).toHaveAttribute('aria-current', 'page');
		await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible();
		await expect(page.locator('main h2')).toHaveText([...headings]);
	}
});

// The tabs fit at 360 and 390 without sideways scroll, and the title and
// tabs stay at one y from tab to tab. Six labels since I-1366, where
// five were 383px against a 305px column at 360, so below 520 the row
// wraps (I-1322); every tab stays on the screen, which is what this
// asserts, and the last one is the one that would fall off.
test('the Settings tabs fit a phone and hold still between tabs', async ({ page }) => {
	await withNixProject();
	for (const width of [360, 390]) {
		await page.setViewportSize({ width, height: 800 });
		await page.goto('/settings');
		const nav = page.getByRole('navigation', { name: 'Settings' });
		await expect(nav.getByRole('link', { name: 'machine.nix' })).toBeInViewport({ ratio: 1 });
		expect(await nav.evaluate((n) => n.scrollWidth <= n.clientWidth)).toBe(true);
	}
	await page.setViewportSize({ width: 1440, height: 900 });
	const ys: number[] = [];
	for (const url of [
		'/settings',
		'/settings/notifications',
		'/settings/secrets',
		'/settings/tokens',
		'/settings/machine-nix'
	]) {
		await page.goto(url);
		const nav = page.getByRole('navigation', { name: 'Settings' });
		await expect(nav).toBeVisible();
		ys.push(Math.round((await nav.boundingBox())!.y));
	}
	expect(new Set(ys).size).toBe(1);
});

test('account deletion requires typing the exact handle', async ({ page }) => {
	await page.goto('/settings');
	// How long the account is kept before it is deleted.
	await expect(page.locator('#delete-account')).toContainText('30 days');

	// The field opens in place of its button and takes the focus; Keep it
	// closes it and gives the focus back (I-386, I-837).
	const open = page.getByRole('button', { name: 'Delete account…', exact: true });
	await open.click();
	await expect(page.getByLabel(/to confirm/)).toBeFocused();
	await page.locator('#delete-account').getByRole('button', { name: 'Keep it' }).click();
	await expect(open).toBeFocused();
	await open.click();

	const deleteBtn = page.getByRole('button', { name: 'Delete account', exact: true });
	await expect(deleteBtn).toBeDisabled();

	await page.getByLabel(/to confirm/).fill('not-my-handle');
	await expect(deleteBtn).toBeDisabled();

	await page.getByLabel(/to confirm/).fill('heracraft');
	await expect(deleteBtn).toBeEnabled();
	await deleteBtn.click();

	await expect(page).toHaveURL('/', { timeout: 10_000 });
});

// Revoking every SSH certificate (I-1220) is the same typed confirm, and
// it sits before Delete account so the irreversible act stays last.
test('revoking certificates requires typing the exact handle', async ({ page }) => {
	await page.goto('/settings');
	const panel = page.locator('#revoke-certs');
	// How soon open connections close.
	await expect(panel).toContainText('30 seconds');

	const open = panel.getByRole('button', { name: 'Revoke certificates…', exact: true });
	await open.click();
	await expect(panel.getByLabel(/to confirm/)).toBeFocused();
	await panel.getByRole('button', { name: 'Keep them' }).click();
	await expect(open).toBeFocused();
	await open.click();

	const go = panel.getByRole('button', { name: 'Revoke certificates', exact: true });
	await expect(go).toBeDisabled();
	await panel.getByLabel(/to confirm/).fill('not-my-handle');
	await expect(go).toBeDisabled();
	await panel.getByLabel(/to confirm/).fill('heracraft');
	await expect(go).toBeEnabled();
	await go.click();

	// The count is the api's answer; a fresh account holds none.
	await expect(ok(page).filter({ hasText: /\d+/ })).toBeVisible();
	await expect(open).toBeVisible();
	await expect(page).toHaveURL('/settings');
});

test('a failed revoke is one toast and the panel stays open', async ({ page }) => {
	await page.goto('/settings');
	const panel = page.locator('#revoke-certs');
	await panel.getByRole('button', { name: 'Revoke certificates…', exact: true }).click();
	await panel.getByLabel(/to confirm/).fill('heracraft');
	await fail('POST', '/certs/revoke', 'internal');
	try {
		await panel.getByRole('button', { name: 'Revoke certificates', exact: true }).click();
		const failed = page.locator('[data-sonner-toast][data-type="error"]');
		await expect(failed).toBeVisible();
		await expect(failed).toHaveCount(1);
		await expect(panel.getByLabel(/to confirm/)).toBeVisible();
	} finally {
		await unfail('POST', '/certs/revoke');
	}
});

// I-841: every row is two tracks from a 640px column, the h2 in 12rem
// and the controls in at most 40rem, so the account's facts and the
// install line start at one x, and on a phone the row is one column.
test('settings rows share one control column', async ({ page }) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/settings');
	const facts = page.locator('#account dl');
	await expect(facts).toBeVisible();
	const install = page.locator('#revoke-certs .set-body');
	const f = (await facts.boundingBox())!;
	const line = (await install.boundingBox())!;
	expect(Math.abs(line.x - f.x)).toBeLessThan(1);
	expect(Math.round(f.width)).toBeLessThanOrEqual(640);
	// The h2 column is 12rem and the gap 3rem: the controls start 240px in.
	const h2 = (await page
		.getByRole('heading', { level: 2, name: 'Account', exact: true })
		.boundingBox())!;
	expect(Math.round(f.x - h2.x)).toBe(240);
	// The account's key and value sit side by side.
	const k = (await page.locator('#account dt', { hasText: 'Handle' }).boundingBox())!;
	const v = (await page.locator('#account dd').first().boundingBox())!;
	expect(v.x - (k.x + k.width)).toBeLessThan(200);
	expect(Math.abs(v.y - k.y)).toBeLessThan(4);
	// Notifications draws the same rows.
	await tab(page, 'Notifications').click();
	const ntfy = (await page.getByLabel('ntfy URL').boundingBox())!;
	expect(Math.abs(ntfy.x - f.x)).toBeLessThan(1);

	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto('/settings');
	const f2 = (await facts.boundingBox())!;
	const h22 = (await page
		.getByRole('heading', { level: 2, name: 'Account', exact: true })
		.boundingBox())!;
	expect(Math.abs(f2.x - h22.x)).toBeLessThan(1);
	expect(f2.y).toBeGreaterThan(h22.y + h22.height);
});

// The Save buttons are secondary ones: at rest the flat disabled look, and
// once there is a change the enabled .hk-btn-secondary, which must not look
// disabled.
test('a Save with a change to save does not look disabled', async ({ page }) => {
	await page.goto('/settings/notifications');
	const save = page
		.locator('form', { has: page.getByLabel('ntfy URL') })
		.getByRole('button', { name: 'Save', exact: true });
	const colour = () => save.evaluate((b) => getComputedStyle(b).color);
	const resting = await colour();
	await page.getByLabel('ntfy URL').fill('https://ntfy.sh/repose-look');
	await expect(save).toBeEnabled();
	// The colour transitions over 150 ms (the kit's buttons), so one read taken right
	// after the button is enabled can still see the resting colour: this failed
	// once in each full run of the suite on the r20261015-2 tree and never when
	// the file ran alone. The matcher below retries until the colour changes.
	await expect(save).not.toHaveCSS('color', resting);
});

test('Sign out on Settings signs out', async ({ page }) => {
	await page.goto('/settings');
	await page.locator('#account').getByRole('button', { name: 'Sign out' }).click();
	await expect(page).toHaveURL('/', { timeout: 10_000 });
	await page.goto('/settings');
	await expect(page).not.toHaveURL('/settings');
});

// The GitHub section of Settings → General (DECISIONS I-1340, I-1344,
// I-1872): one mode per account (the laptop's gh login, repose's GitHub
// App acting as the user, or neither), and the GH_TOKEN the account holds
// with its expiry.
//
// The fixture's account is shared with every spec after this one, so the
// tests put the account back: login mode, no GitHub connector, no GH_TOKEN.
const api = (path: string, init?: RequestInit) =>
	fetch(apiURLFromEnv() + path, {
		...init,
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' }
	});

test.afterAll(async () => {
	await api('/me/connectors/github', { method: 'DELETE' });
	await api('/me', {
		method: 'PATCH',
		body: JSON.stringify({ github: { mode: 'login', token_expires_at: null } })
	});
	await api('/me/secrets/GH_TOKEN', { method: 'DELETE' });
});

const ghSection = (page: Page) => page.locator('section#github');
const ghModes = (page: Page) => ghSection(page).getByRole('radiogroup');
const ghMode = (page: Page, mode: 'login' | 'app' | 'none') =>
	ghModes(page).locator(`input[type="radio"][value="${mode}"]`);

test('settings shows what the machines use for GitHub and leaves the gh login', async ({
	page
}) => {
	await page.goto('/connectors');
	const github = ghSection(page);
	await expect(github.getByRole('heading', { name: 'GitHub' })).toBeVisible();
	// No token on the account: the token path is not offered (owner, 2026-12-01).
	await expect(github.getByTestId('gh-token')).toHaveCount(0);
	await expect(ghModes(page).getByRole('radio')).toHaveCount(3);
	await expect(ghMode(page, 'login')).toBeChecked();
	await shots(page, 'settings-github', 'section#github');

	await ghMode(page, 'none').check();
	await expect(page.locator('[data-sonner-toast]').first()).toBeVisible();
	await expect(ghModes(page)).toHaveAttribute('data-mode', 'none');
	// It is the account's, so a reload shows it.
	await page.reload();
	await expect(ghMode(page, 'none')).toBeChecked();

	// A failed save puts the choice back and says so.
	await failNext('PATCH', '/me', 'internal');
	await ghMode(page, 'login').click();
	await expect(page.locator('[data-sonner-toast][data-type="error"]').first()).toBeVisible();
	await expect(ghMode(page, 'none')).toBeChecked();
	await unfail('PATCH', '/me');

	// Back to the login, for the specs that follow.
	await ghMode(page, 'login').check();
	await page.reload();
	await expect(ghMode(page, 'login')).toBeChecked();
});

// The app needs a working GitHub connector (I-1872): with none, picking it
// opens the connect page and saves nothing, and the api refuses the mode
// 409 github_not_connected; with one, it is saved; disconnecting the last
// one leaves neither, never the login.
test('settings switches GitHub between the gh login, the app and neither', async ({ page }) => {
	const refused = await api('/me', {
		method: 'PATCH',
		body: JSON.stringify({ github: { mode: 'app' } })
	});
	expect(refused.status).toBe(409);
	expect((await refused.json()).error.code).toBe('github_not_connected');

	await page.goto('/connectors');
	await expect(ghMode(page, 'login')).toBeChecked();
	await expect(ghSection(page).getByTestId('gh-connectors')).toHaveCount(0);
	await ghMode(page, 'app').click();
	await expect(page).toHaveURL('/connectors/connect/github');
	expect((await (await api('/me')).json()).github.mode).toBe('login');

	// Connecting GitHub makes the app the mode.
	const setup = await api('/connectors/github/setup', {
		method: 'POST',
		body: JSON.stringify({ installation_id: '5151', code: 'c-mode' })
	});
	expect(setup.ok).toBe(true);
	await page.goto('/connectors');
	await expect(ghMode(page, 'app')).toBeChecked();
	await expect(ghSection(page).getByTestId('gh-connectors').getByRole('link')).toHaveAttribute(
		'href',
		'/connectors/github'
	);
	await shots(page, 'settings-github-app', 'section#github');

	// Out of the app and back, on the page.
	await ghMode(page, 'login').check();
	await expect(ghModes(page)).toHaveAttribute('data-mode', 'login');
	await ghMode(page, 'app').check();
	await expect(ghModes(page)).toHaveAttribute('data-mode', 'app');
	await page.reload();
	await expect(ghMode(page, 'app')).toBeChecked();

	// The connector broken: the api refuses the app again, and the page
	// puts the choice back.
	await ghMode(page, 'none').check();
	await expect(ghModes(page)).toHaveAttribute('data-mode', 'none');
	await fetch(`${process.env.FAKEAPI_ADMIN_URL}/connector`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ name: 'github', broken: true })
	});
	await page.reload();
	await ghMode(page, 'app').click();
	await expect(page.locator('[data-sonner-toast][data-type="error"]').first()).toBeVisible();
	await expect(ghMode(page, 'none')).toBeChecked();

	// Mended, back in the app; then disconnecting it leaves neither.
	await api('/connectors/github/setup', {
		method: 'POST',
		body: JSON.stringify({ installation_id: '5151', code: 'c-mode-2' })
	});
	expect((await api('/me/connectors/github', { method: 'DELETE' })).status).toBe(204);
	await page.reload();
	await expect(ghMode(page, 'none')).toBeChecked();
	await ghMode(page, 'login').check();
	await expect(ghModes(page)).toHaveAttribute('data-mode', 'login');
});

// The token the account holds and when it expires come from the api; the
// dashboard shows the name and the date and never the value.
test('settings names the account GitHub token and when it expires', async ({ page }) => {
	const at = new Date(Date.now() + 300 * 24 * 3600 * 1000).toISOString();
	const put = await api('/me/secrets/GH_TOKEN', {
		method: 'PUT',
		body: JSON.stringify({ value: btoa('github_pat_11EXAMPLE0000') })
	});
	expect(put.ok).toBe(true);
	const patch = await api('/me', {
		method: 'PATCH',
		body: JSON.stringify({ github: { token_expires_at: at } })
	});
	expect(patch.ok).toBe(true);

	await page.goto('/connectors');
	const github = page.locator('section#github');
	await expect(github.getByTestId('gh-token')).toBeVisible();
	await expect(github).toContainText(/expires/i);
	await expect(github).not.toContainText('github_pat_');
	await shots(page, 'settings-github-token', 'section#github');
});
