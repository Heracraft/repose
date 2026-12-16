import { expect, test } from '@playwright/test';
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { createProject, pruneProjects, resetBilling, setBilling, signIn, apiURLFromEnv } from './helpers';

const SHOT_DIR = process.env.CLOUD_TRIAL_SHOT_DIR || '';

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

test.describe('cardless 7-day Cloud Solo trial end-to-end', () => {
	test.afterEach(async () => {
		await resetBilling();
		await pruneProjects(apiURLFromEnv());
	});

	test('eligible GitHub developer starts cardless trial, sees caps & Day 6/7 banners in Dashboard and Workspace, and subscribes', async ({
		page
	}) => {
		await setBilling({
			mode: 'none',
			own_for_sale: true,
			seats: { total: 30, held: 12, waiting: 0 },
			pass: { plan: '' },
			cloud_trial: {
				eligible: true,
				reason: 'eligible',
				plan: 'solo',
				days: 7,
				memory_gb: 8,
				disk_gb: 50,
				egress_gb: 25,
				seats_available: true,
				card_available: true
			}
		});

		await signIn(page);

		// 1. /billing shows the cardless 7-day Solo trial banner with direct start button.
		await page.goto('/billing');
		const offer = page.getByTestId('cloud-trial-offer');
		await expect(offer).toBeVisible();
		await expect(offer).toContainText('7 days free with no card');
		await expect(offer).toContainText('50 GB disk');
		await expect(offer).toContainText('25 GB egress');

		await maybeShot(page, 'billing-offer', 'light', { width: 1440, height: 900 });
		await maybeShot(page, 'billing-offer', 'dark', { width: 1440, height: 900 });
		await maybeShot(page, 'billing-offer', 'light', { width: 390, height: 844 });
		await maybeShot(page, 'billing-offer', 'dark', { width: 390, height: 844 });

		// Reset viewport/scheme before interacting.
		await page.emulateMedia({ colorScheme: 'light' });
		await page.setViewportSize({ width: 1440, height: 900 });

		// Start the cardless trial directly without any card or Polar redirect!
		await page.getByTestId('start-cloud-trial').click();
		await expect(page.getByTestId('active-pass')).toBeVisible();
		await expect(page.getByTestId('active-pass')).toContainText('Free trial');
		await expect(page.getByTestId('active-pass')).toContainText('Solo');
		await expect(page.getByTestId('active-pass')).toContainText('No card');
		// Verify 50 GB disk and 25 GB egress caps render on the meters under "This trial".
		const usageSection = page.locator('section[aria-labelledby="month-h"]');
		await expect(usageSection).toContainText('This trial');
		await expect(usageSection).toContainText('50 GB');
		await expect(usageSection).toContainText('25 GB');

		// 2. Create a cloud machine on the active cardless trial.
		const proj = await createProject(apiURLFromEnv(), {
			name: 'trial-e2e',
			remote_url: 'https://github.com/heracraft/trial-e2e',
			class: 'large'
		});

		// 3. Simulate Day 6 (18h remaining): both /billing and /workspace show amber expiry reminder!
		await setBilling({
			mode: 'none',
			own_for_sale: true,
			pass: {
				plan: 'solo',
				kind: 'cloud_trial',
				days: 7,
				disk_gb: 50,
				egress_gb: 25,
				ends_in_hours: 18
			}
		});

		await page.goto('/billing');
		await expect(page.getByTestId('cloud-trial-ending')).toBeVisible();
		await expect(page.getByTestId('cloud-trial-ending')).toContainText('Solo free trial ends');

		await maybeShot(page, 'billing-day6', 'light', { width: 1440, height: 900 });
		await maybeShot(page, 'billing-day6', 'dark', { width: 1440, height: 900 });

		await page.goto(`/workspace/${proj.slug}`);
		const wsBanner = page.getByTestId('ws-trial-banner');
		await expect(wsBanner).toBeVisible();
		await expect(wsBanner).toContainText('Solo free trial ends');

		await maybeShot(page, 'workspace-day6', 'light', { width: 1440, height: 900 });
		await maybeShot(page, 'workspace-day6', 'dark', { width: 1440, height: 900 });
		await maybeShot(page, 'workspace-day6', 'light', { width: 390, height: 844 });
		await maybeShot(page, 'workspace-day6', 'dark', { width: 390, height: 844 });

		// 4. Simulate Day 7 expiry: /billing shows ended trial notice and offers Solo checkout.
		await page.emulateMedia({ colorScheme: 'light' });
		await page.setViewportSize({ width: 1440, height: 900 });
		await setBilling({
			mode: 'none',
			own_for_sale: true,
			pass: {
				plan: 'solo',
				kind: 'cloud_trial',
				days: 7,
				ended: true
			}
		});
		await page.goto('/billing');
		await expect(page.getByTestId('pass-ended')).toBeVisible();
		await expect(page.getByTestId('pass-ended')).toContainText('Solo free trial ended');
		await expect(page.getByTestId('pass-ended')).toContainText('Snapshots stay 30 days');

		// 5. Subscribe via Solo checkout (fakeapi /polar/checkout/{id} completes & 303-redirects to /billing?checkout=done).
		await page.locator('#choose-solo').click();
		await page.waitForURL(/\/billing\?checkout=done/);
		await expect(page.getByTestId('plan')).toBeVisible();
		await expect(page.getByTestId('plan')).toContainText('Solo');
	});

	test('ineligible fresh GitHub account and trial-seats-full fall back cleanly to card-backed trial and Own hardware', async ({
		page
	}) => {
		// 1. Fresh GitHub account (<90d old): no cardless banner, NOT blocked from card-backed plans or Own hardware.
		await setBilling({
			mode: 'none',
			own_for_sale: true,
			seats: { total: 30, held: 12, waiting: 0 },
			pass: { plan: '' },
			cloud_trial: {
				eligible: false,
				reason: 'github_too_new',
				plan: 'solo',
				days: 7,
				memory_gb: 8,
				disk_gb: 50,
				egress_gb: 25,
				seats_available: true,
				card_available: true
			}
		});

		await signIn(page);
		await page.goto('/billing');
		await expect(page.getByTestId('cloud-trial-offer')).toHaveCount(0);
		await expect(page.getByTestId('own-trial')).toBeVisible();
		await expect(page.locator('#choose-solo')).toBeEnabled();

		// 2. Trial seat budget full while paying seats remain free: shows clear notice + card-backed Solo available.
		await setBilling({
			mode: 'none',
			own_for_sale: true,
			seats: { total: 30, held: 12, waiting: 0 },
			pass: { plan: '' },
			cloud_trial: {
				eligible: false,
				reason: 'trial_seats_full',
				plan: 'solo',
				days: 7,
				memory_gb: 8,
				disk_gb: 50,
				egress_gb: 25,
				seats_available: false,
				card_available: true
			}
		});

		await page.goto('/billing');
		await expect(page.getByTestId('cloud-trial-seats-full')).toBeVisible();
		await expect(page.getByTestId('cloud-trial-seats-full')).toContainText(
			'Free cloud trial spots are full'
		);
		await expect(page.locator('#choose-solo')).toBeEnabled();
	});
});
