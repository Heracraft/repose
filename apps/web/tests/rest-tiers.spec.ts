// The two tiers of a rest on every surface that shows a machine's state
// (DECISIONS I-1818, I-1820; the owner's ruling of 2026-11-30): paused
// (memory held) reads "paused" with no frost; frozen (memory on disk)
// reads "frozen" with the snowflake and the frost. With REPOSE_SHOTS_DIR
// set, each surface is captured at 1440 and 390 in both schemes.
import { test, expect, type Page } from '@playwright/test';
import {
	signIn,
	createProject,
	apiURLFromEnv,
	destroyProject,
	setResting,
	addQuestion,
	cleanSlate
} from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

async function shots(page: Page, name: string): Promise<void> {
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (!dir) return;
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			await page.screenshot({ path: `${dir}/tiers-${name}-${width}-${scheme}.png` });
		}
	}
	await page.emulateMedia({ colorScheme: null });
	await page.setViewportSize({ width: 1440, height: 900 });
}

for (const tier of ['paused', 'frozen'] as const) {
	test(`a ${tier} machine reads ${tier} on every surface`, async ({ page }) => {
		const api = apiURLFromEnv();
		const p = await createProject(api, {
			name: `${tier}-tier-app`,
			remote_url: `github.com/heracraft/${tier}-tier-app`
		});
		const other = tier === 'paused' ? 'frozen' : 'paused';
		try {
			await setResting(p.id, 25, tier);
			await addQuestion(p.id, { text: 'Ship the release?', options: ['yes', 'no'] });

			// The project list: its state cell and the rail beside it.
			await page.goto('/projects');
			const row = page.locator('table.ptable tbody tr').filter({ hasText: p.name });
			await expect(row.locator('td.c-state')).toContainText(tier);
			await expect(row.locator('td.c-state')).not.toContainText(other);
			await expect(row.locator(tier === 'frozen' ? '[data-frozen]' : '[data-paused]')).toHaveCount(
				1
			);
			if (tier === 'frozen') await expect(row).toHaveAttribute('data-frost-on', 'row');
			else await expect(page.locator('[data-frost-on]')).toHaveCount(0);
			await expect(page.getByRole('link', { name: new RegExp(`${p.name}.*${tier}`) })).toHaveCount(
				1
			);
			await shots(page, `${tier}-list`);

			// The project page's header.
			await page.goto(`/projects/${p.id}`);
			await expect(page.getByTestId('project-state')).toHaveText(tier);
			await shots(page, `${tier}-project`);

			// The Questions page's state beside the project.
			await page.goto('/questions');
			const state = page
				.locator('.waiting-project')
				.filter({ has: page.getByRole('link', { name: p.name, exact: true }) })
				.locator('.waiting-project-state');
			await expect(state).toContainText(tier);
			await shots(page, `${tier}-questions`);

			// The Browser tab: the mint answers that the machine is still
			// resting, and the page says its tier.
			await page.goto(`/projects/${p.id}/browser`);
			await shots(page, `${tier}-browser`);

			// Billing's memory meter: only frozen memory is drawn in ice.
			await page.goto('/billing');
			await shots(page, `${tier}-billing`);
		} finally {
			await destroyProject(api, p.id);
		}
	});
}
