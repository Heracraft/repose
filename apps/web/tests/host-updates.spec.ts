import { expect, test } from '@playwright/test';
import { apiGet, apiURLFromEnv, cleanSlate, ownedHost, removeOwnedHosts, signIn } from './helpers';

cleanSlate();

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

		// Keyboard: open Hold dialog, Escape closes it and restores focus.
		const holdBtn = page.getByRole('button', { name: 'Hold updates on studio-mac…' });
		await holdBtn.click();
		const dialog = page.getByTestId('host-hold-dialog');
		await expect(dialog).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(dialog).toBeHidden();
		await expect(holdBtn).toBeFocused();

		// Open again, pick 48h preset, submit.
		await holdBtn.click();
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
		const resumeBtn = page.getByRole('button', { name: 'Resume updates on studio-mac' });
		await expect(resumeBtn).toBeVisible();
		await resumeBtn.click();
		await expect(table.getByTestId('host-update-hold')).toHaveCount(0);
		await expect(holdBtn).toBeVisible();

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
		await page.getByRole('button', { name: 'Hold updates on legacy-box…' }).click();
		const dialog = page.getByTestId('host-hold-dialog');
		await expect(dialog).toBeVisible();
		await dialog.getByRole('button', { name: 'Hold updates' }).click();
		await expect(dialog.getByTestId('host-hold-error')).toBeVisible();
		await dialog.getByRole('button', { name: 'Cancel' }).click();
		await expect(dialog).toBeHidden();

		// Offline host warns inside dialog and shows an inline status notice on hold and resume.
		await page.getByRole('button', { name: 'Hold updates on home-mac…' }).click();
		await expect(dialog.getByTestId('host-hold-offline-note')).toBeVisible();
		await dialog.getByLabel('Hours').fill('72');
		await dialog.getByRole('button', { name: 'Hold updates' }).click();
		await expect(dialog).toBeHidden();
		await expect(page.getByTestId('host-update-hold')).toBeVisible();
		await expect(page.getByTestId('host-hold-notice')).toContainText('home-mac');

		await page.getByRole('button', { name: 'Resume updates on home-mac' }).click();
		await expect(page.getByTestId('host-update-hold')).toHaveCount(0);
		await expect(page.getByTestId('host-hold-notice')).toContainText('home-mac');
	});
});
