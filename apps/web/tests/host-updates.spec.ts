import { expect, test } from '@playwright/test';
import type { Page } from '@playwright/test';
import {
	apiGet,
	apiURLFromEnv,
	cleanSlate,
	createProject,
	ownedHost,
	removeOwnedHosts,
	signIn
} from './helpers';

cleanSlate();

/** A row's actions sit behind its one menu (system.md "Rows"). */
const rowMenu = (page: Page, host: string) =>
	page.getByRole('button', { name: `More actions for ${host}` });

async function rowAction(page: Page, host: string, item: string) {
	await rowMenu(page, host).click();
	await page.getByRole('menuitem', { name: item }).click();
}

test.describe('hostd updates and holds on /hosts', () => {
	test.afterEach(async () => {
		await removeOwnedHosts(apiURLFromEnv());
	});

	test('shows hostd version, refused updates, and holds then resumes updates', async ({ page }) => {
		await signIn(page);

		const macId = await ownedHost({
			name: 'studio-mac',
			arch: 'aarch64',
			hostd_version: '2026.12.11',
			last_update: {
				outcome: 'rolled_back',
				version: '2026.12.12',
				from: '2026.12.11',
				ago_minutes: 15
			}
		});
		await ownedHost({
			name: 'metal-box',
			arch: 'x86_64',
			hostd_version: '2026.12.10',
			last_update: {
				outcome: 'selftest_failed',
				version: '2026.12.14',
				from: '2026.12.10',
				ago_minutes: 5
			}
		});

		await page.goto('/hosts');

		const table = page.getByTestId('own-hosts');
		await expect(table).toBeVisible();

		// Both hosts show their platform word and reported hostd version.
		const metas = table.getByTestId('host-meta');
		await expect(metas.nth(0)).toContainText('Mac');
		await expect(metas.nth(0)).toContainText('2026.12.11');
		await expect(metas.nth(1)).toContainText('x86');
		await expect(metas.nth(1)).toContainText('2026.12.10');

		// Refused updates surface inline with their version numbers.
		const refused = table.getByTestId('host-update-refused');
		await expect(refused).toHaveCount(2);
		await expect(refused.nth(0)).toContainText('2026.12.12');
		await expect(refused.nth(1)).toContainText('2026.12.14');

		// Keyboard: open Hold dialog, Escape closes it and restores focus to the row's menu.
		await rowAction(page, 'studio-mac', 'Hold updates…');
		const dialog = page.getByTestId('host-hold-dialog');
		await expect(dialog).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(dialog).toBeHidden();
		await expect(rowMenu(page, 'studio-mac')).toBeFocused();

		// Open again, pick 48h preset, submit.
		await rowAction(page, 'studio-mac', 'Hold updates…');
		await expect(dialog).toBeVisible();
		const preset48 = dialog.getByRole('button', { name: '48 hours' });
		await preset48.click();
		await expect(preset48).toHaveAttribute('aria-pressed', 'true');
		const hoursInput = dialog.getByLabel('Hours');
		await expect(hoursInput).toHaveValue('48');

		await dialog.getByRole('button', { name: 'Hold updates' }).click();
		await expect(dialog).toBeHidden();
		await expect(table.getByTestId('host-update-hold')).toBeVisible();

		const afterHold = await apiGet<Array<{ id: string; update_hold_until?: string }>>('/hosts');
		const heldRow = afterHold.find((h) => h.id === macId);
		expect(heldRow?.update_hold_until).toBeTruthy();

		// Resume updates clears the hold on the API and UI.
		await rowAction(page, 'studio-mac', 'Resume updates');
		await expect(table.getByTestId('host-update-hold')).toHaveCount(0);
		await rowMenu(page, 'studio-mac').click();
		await expect(page.getByRole('menuitem', { name: 'Hold updates…' })).toBeVisible();
		await page.keyboard.press('Escape');

		const afterResume = await apiGet<Array<{ id: string; update_hold_until?: string }>>('/hosts');
		const resumedRow = afterResume.find((h) => h.id === macId);
		expect(resumedRow?.update_hold_until).toBeFalsy();
	});

	test('shows refusal inside dialog for older hostd and offline notice for unreachable host', async ({
		page
	}) => {
		await signIn(page);

		await ownedHost({
			name: 'legacy-box',
			arch: 'x86_64',
			hostd_version: '2026.11.01',
			no_hold: true
		});
		const offlineId = await ownedHost({
			name: 'home-mac',
			arch: 'aarch64',
			hostd_version: '2026.12.11'
		});
		await ownedHost({ id: offlineId, quiet_minutes: 10 });

		await page.goto('/hosts');

		// Older hostd returns 409 update_hold_unsupported inside the dialog.
		await rowAction(page, 'legacy-box', 'Hold updates…');
		const dialog = page.getByTestId('host-hold-dialog');
		await expect(dialog).toBeVisible();
		await dialog.getByRole('button', { name: 'Hold updates' }).click();
		await expect(dialog.getByTestId('host-hold-error')).toBeVisible();
		await dialog.getByRole('button', { name: 'Cancel' }).click();
		await expect(dialog).toBeHidden();

		// Offline host warns inside dialog and shows an inline status notice on hold and resume.
		await rowAction(page, 'home-mac', 'Hold updates…');
		await expect(dialog.getByTestId('host-hold-offline-note')).toBeVisible();
		await dialog.getByLabel('Hours').fill('72');
		await dialog.getByRole('button', { name: 'Hold updates' }).click();
		await expect(dialog).toBeHidden();
		await expect(page.getByTestId('host-update-hold')).toBeVisible();
		await expect(page.getByTestId('host-hold-notice')).toContainText('home-mac');

		await rowAction(page, 'home-mac', 'Resume updates');
		await expect(page.getByTestId('host-update-hold')).toHaveCount(0);
		await expect(page.getByTestId('host-hold-notice')).toContainText('home-mac');
	});
});

test.describe('removing a host on /hosts (I-2773)', () => {
	test.afterEach(async () => {
		await removeOwnedHosts(apiURLFromEnv());
	});

	test('removes an answering host with its machine in one press, then shows the uninstall line', async ({
		page
	}) => {
		await signIn(page);
		const hostId = await ownedHost({ name: 'desk-mac', arch: 'aarch64' });
		const project = await createProject(apiURLFromEnv(), {
			name: 'on-desk-mac',
			remote_url: 'git@github.com:example/on-desk-mac.git'
		});
		await ownedHost({ project_id: project.id, host_id: hostId });

		await page.goto('/hosts');
		const table = page.getByTestId('own-hosts');
		await expect(table).toBeVisible();

		// The table fits its frame: nothing scrolls sideways.
		const overflow = await page.evaluate(() => {
			const wrap = document.querySelector('.own-hosts-wrap')!;
			return wrap.scrollWidth - wrap.clientWidth;
		});
		expect(overflow).toBeLessThanOrEqual(0);

		await rowAction(page, 'desk-mac', 'Remove…');
		const question = page.getByTestId('confirm-remove-host');
		await expect(question).toBeVisible();
		// The question names the machine that goes with the host, and holds
		// no uninstall line: that belongs to the step after.
		await expect(question).toContainText(project.name);
		await expect(question.locator('.code-copy')).toHaveCount(0);

		await question.getByRole('button', { name: 'Remove' }).click();
		await expect(question).toBeHidden();

		const after = page.getByTestId('host-removed-dialog');
		await expect(after).toBeVisible();
		await expect(after.getByTestId('host-uninstall-mac')).toContainText('repose host rm --local');
		await after.getByRole('button', { name: 'Done' }).click();
		await expect(after).toBeHidden();
		await expect(page.getByTestId('hosts-empty')).toBeVisible();

		const hosts = await apiGet<Array<{ id: string; state: string }>>('/hosts');
		expect(hosts.find((h) => h.id === hostId && h.state !== 'retired')).toBeUndefined();
		const projects = await apiGet<Array<{ id: string }>>('/projects');
		expect(projects.find((p) => p.id === project.id)).toBeUndefined();
	});
});
