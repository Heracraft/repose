import { expect, test } from '@playwright/test';
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import {
	apiURLFromEnv,
	createProject,
	pruneProjects,
	resetBilling,
	setBilling,
	signIn
} from './helpers';

const SHOT_DIR = process.env.BILLING_SWITCH_SHOT_DIR || '';

async function maybeShot(
	page: import('@playwright/test').Page,
	name: string,
	scheme: 'light' | 'dark' = 'light',
	viewport: { width: number; height: number } = { width: 1440, height: 900 }
) {
	if (!SHOT_DIR) return;
	mkdirSync(SHOT_DIR, { recursive: true });
	await page.emulateMedia({ colorScheme: scheme });
	await page.evaluate((s) => {
		document.documentElement.dataset.theme = s;
		document.documentElement.style.colorScheme = s;
	}, scheme);
	await page.setViewportSize(viewport);
	await page.waitForTimeout(120);
	await page.screenshot({
		path: join(SHOT_DIR, `${name}-${viewport.width}x${viewport.height}-${scheme}.png`)
	});
}

test.describe('direct switching between Own hardware and hosted plans', () => {
	test.afterEach(async () => {
		await resetBilling();
		await pruneProjects(apiURLFromEnv());
	});

	test('upgrades Own hardware to Solo, schedules Solo monthly and annual downgrades to Own hardware, and undoes', async ({
		page
	}) => {
		await setBilling({
			mode: 'active',
			plan: 'own',
			own_for_sale: true,
			seats: { total: 30, held: 10, waiting: 0 }
		});

		await signIn(page);
		await page.goto('/billing');

		// 1. On Own hardware, Change plan button is visible and opens Solo/Plus/Pro + Own (Current).
		await expect(page.getByTestId('plan')).toContainText('Own hardware');
		const toggle = page.locator('#change-plan-toggle');
		await expect(toggle).toBeVisible();
		await toggle.click();

		const drawer = page.getByTestId('change-plan');
		await expect(drawer).toBeVisible();
		await expect(drawer.getByTestId('change-to-solo')).toHaveText('Upgrade to Solo');
		await expect(drawer.getByTestId('change-to-plus')).toHaveText('Upgrade to Plus');
		await expect(drawer.getByTestId('change-to-pro')).toHaveText('Upgrade to Pro');
		await expect(drawer.getByTestId('plan-own')).toContainText('Current');
		await expect(drawer.getByTestId('change-to-own')).toHaveCount(0);

		await maybeShot(page, 'own-change-plan', 'light', { width: 1440, height: 900 });
		await maybeShot(page, 'own-change-plan', 'dark', { width: 1440, height: 900 });
		await maybeShot(page, 'own-change-plan', 'light', { width: 390, height: 844 });
		await maybeShot(page, 'own-change-plan', 'dark', { width: 390, height: 844 });

		await page.emulateMedia({ colorScheme: 'light' });
		await page.setViewportSize({ width: 1440, height: 900 });

		// Upgrade Own -> Solo immediately.
		await drawer.getByTestId('change-to-solo').click();
		await expect(drawer).toHaveCount(0);
		await expect(page.getByTestId('plan')).toContainText('Solo');
		await expect(page.getByTestId('current-price')).toContainText('$29');

		// 2. With a running cloud machine, Solo -> Own schedules at renewal without blocking.
		await createProject(apiURLFromEnv(), {
			name: 'cloud-switch-e2e',
			remote_url: 'https://github.com/heracraft/cloud-switch-e2e',
			class: 'large'
		});
		await page.reload();
		await page.locator('#change-plan-toggle').click();
		await expect(drawer).toBeVisible();
		await expect(drawer.getByTestId('own-note')).toContainText(
			"Machines on repose's servers stop at renewal with a snapshot. Your own hosts keep running."
		);
		await expect(drawer.getByTestId('change-to-own')).toHaveText('Downgrade to Own hardware');

		await maybeShot(page, 'hosted-change-plan', 'light', { width: 1440, height: 900 });
		await maybeShot(page, 'hosted-change-plan', 'dark', { width: 1440, height: 900 });
		await maybeShot(page, 'hosted-change-plan', 'light', { width: 390, height: 844 });
		await maybeShot(page, 'hosted-change-plan', 'dark', { width: 390, height: 844 });

		await page.emulateMedia({ colorScheme: 'light' });
		await page.setViewportSize({ width: 1440, height: 900 });

		await drawer.getByTestId('change-to-own').click();
		await expect(drawer).toHaveCount(0);
		await expect(page.getByTestId('plan-status')).toContainText('Changes to Own hardware on');
		await expect(page.getByTestId('next-charge')).toContainText('$10.00');
		await expect(page.getByTestId('change-keep')).toHaveText('Keep Solo');

		// Re-opening Change plan shows "From <date>" on Own hardware instead of a duplicate button.
		await page.locator('#change-plan-toggle').click();
		await expect(drawer.getByTestId('plan-own')).toContainText('From');
		await expect(drawer.getByTestId('change-to-own')).toHaveCount(0);

		// Undo scheduled Own hardware downgrade.
		await page.getByTestId('change-keep').click();
		await expect(page.getByTestId('plan-status')).not.toContainText('Changes to Own hardware');
		await expect(page.getByTestId('change-keep')).toHaveCount(0);

		// 3. Switch Solo to annual, then schedule Solo Annual -> Own hardware (monthly).
		await page.locator('#change-plan-toggle').click();
		await drawer.getByTestId('interval-year').click();
		await drawer.getByTestId('change-to-solo').click();
		await expect(page.getByTestId('current-price')).toContainText('$276');

		await page.locator('#change-plan-toggle').click();
		await drawer.getByTestId('change-to-own').click();
		await expect(page.getByTestId('plan-status')).toContainText(
			'Changes to Own hardware (monthly) on'
		);
		await expect(page.getByTestId('next-charge')).toContainText('$10.00');
	});
});
