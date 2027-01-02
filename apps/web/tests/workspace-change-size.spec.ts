// Change size in Workspace, in a browser: the page itself stops the machine,
// changes it and starts it again, through the api.
import { expect, test, type Page } from '@playwright/test';
import path from 'node:path';
import {
	apiGet,
	apiURLFromEnv,
	cleanSlate,
	createProject,
	pruneProjects,
	resetBilling,
	setBilling,
	signIn,
	stopProject
} from './helpers';

const CAPTURE_DIR = process.env.CAPTURE_DIR ?? '';

cleanSlate();

async function capture(page: Page, name: string): Promise<void> {
	if (!CAPTURE_DIR) return;
	await page.screenshot({
		path: path.join(CAPTURE_DIR, `change-size-${name}.png`),
		animations: 'disabled'
	});
}

async function machineNow(id: string): Promise<{ class: string; state: string }> {
	const all = await apiGet<Array<{ id: string; class: string; state: string }>>('/projects');
	const { class: size, state } = all.find((p) => p.id === id)!;
	return { class: size, state };
}

test.describe('Change size in Workspace', () => {
	test.afterEach(async () => {
		await resetBilling();
		await pruneProjects(apiURLFromEnv());
	});

	test('a machine gets another size from the sidebar and from its panel', async ({ page }) => {
		const apiURL = apiURLFromEnv();
		await pruneProjects(apiURL);
		await signIn(page);
		await page.evaluate(() => {
			localStorage.setItem('repose-onboarding', JSON.stringify({ walkthrough: true, nudge: true }));
		});
		const app = await createProject(apiURL, {
			name: 'app',
			remote_url: 'github.com/heracraft/app',
			class: 'small'
		});
		const scout = await createProject(apiURL, {
			name: 'scout',
			remote_url: 'github.com/heracraft/scout',
			class: 'large'
		});
		await setBilling({ mode: 'active', plan: 'plus' });

		await page.setViewportSize({ width: 1440, height: 900 });
		await page.goto(`/workspace/${app.slug}`);
		const dialog = page.getByTestId('change-size');
		const size = (name: string) => dialog.locator('label', { hasText: name });
		const submit = dialog.getByTestId('change-size-submit');

		// From the sidebar. An xl has no room beside scout, and says so before anything stops.
		await page.locator(`[data-nav-id="machine:${app.slug}"]`).click({ button: 'right' });
		await capture(page, 'menu');
		await page.getByRole('menuitem', { name: 'Change size…' }).click();
		await expect(dialog).toContainText(`Change size of ${app.name}`);
		await expect(dialog).toContainText('Now small · room for 8 GB on your plan');
		await expect(submit).toBeDisabled();
		await size('xl').click();
		await expect(dialog.getByTestId('change-size-room')).toContainText(
			`Shut down or freeze ${scout.name} first`
		);
		await expect(submit).toBeDisabled();
		await capture(page, 'no-room');

		// A large one fits. The dialog stays until the machine is up again.
		await size('large').click();
		await capture(page, 'picked');
		let goOn!: () => void;
		const held = new Promise<void>((r) => (goOn = r));
		await page.route('**/projects/*/ops/*', async (route) => {
			await held;
			await route.continue();
		});
		await submit.click();
		await expect(submit).toHaveText('Changing size…');
		await page.keyboard.press('Escape');
		await expect(dialog).toBeVisible();
		await capture(page, 'changing');
		goOn();
		await expect(dialog).toBeHidden({ timeout: 15_000 });
		await page.unroute('**/projects/*/ops/*');
		await expect(page.getByText(`${app.name} is large now`)).toBeVisible();
		expect(await machineNow(app.id)).toEqual({ class: 'large', state: 'running' });

		// From the machine's panel, for a stopped machine: it stays stopped.
		await stopProject(apiURL, app.id);
		await page.goto(`/workspace/${app.slug}`);
		await page.locator(`[data-nav-id="machine:${app.slug}"]`).click({ button: 'right' });
		await page.getByRole('menuitem', { name: 'Inspect machine' }).click();
		await page.getByTitle('Change size', { exact: true }).click();
		await expect(dialog).toContainText(`${app.name} is off.`);
		await capture(page, 'stopped');
		await size('tiny').click();
		await submit.click();
		await expect(dialog).toBeHidden({ timeout: 15_000 });
		await expect(page.getByTitle('Change size', { exact: true })).toContainText('tiny');
		expect(await machineNow(app.id)).toEqual({ class: 'tiny', state: 'stopped' });
	});
});
