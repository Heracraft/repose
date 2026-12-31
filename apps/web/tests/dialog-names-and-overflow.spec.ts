import { expect, test } from '@playwright/test';
import { apiURLFromEnv, cleanSlate, ownedHost, removeOwnedHosts, signIn } from './helpers';

cleanSlate();

test.describe('dialog name normalization and CodeCopy containment', () => {
	test.afterEach(async () => {
		await removeOwnedHosts(apiURLFromEnv());
	});

	test('API token dialog accepts uppercase names and keeps created token CodeCopy inside the dialog with no horizontal scrollbar', async ({
		page
	}) => {
		await signIn(page);
		await page.goto('/settings/tokens');

		await page.locator('#token-create-open').click();
		const dialog = page.getByTestId('token-dialog');
		await expect(dialog).toBeVisible();

		await dialog.locator('#tdlg-name').fill('NEON_FOUNDER-1');
		await expect(dialog.locator('#tdlg-name-saved')).toHaveCount(0);

		for (const label of ['projects', 'config', 'secrets', 'triggers', 'agents']) {
			await dialog.getByRole('checkbox', { name: new RegExp(`^${label}\\b`) }).check();
		}

		await dialog.getByRole('button', { name: 'Create' }).click();

		await expect(dialog.getByRole('heading', { name: 'NEON_FOUNDER-1' })).toBeVisible();
		const tokenBox = dialog.getByTestId('token-value');
		await expect(tokenBox).toBeVisible();
		await expect(tokenBox).toContainText('rpt_');

		for (const scheme of ['dark', 'light'] as const) {
			await page.emulateMedia({ colorScheme: scheme });
			for (const vp of [
				{ width: 1440, height: 900 },
				{ width: 390, height: 844 }
			]) {
				await page.setViewportSize(vp);
				const metrics = await dialog.evaluate((dlg) => {
					const scroller = dlg.querySelector<HTMLElement>('.hk-dialog-scroll')!;
					const codeCopy = dlg.querySelector<HTMLElement>('.code-copy')!;
					const copyBtn = codeCopy.querySelector<HTMLElement>('.hk-copy')!;
					const dlgRect = dlg.getBoundingClientRect();
					const boxRect = codeCopy.getBoundingClientRect();
					const btnRect = copyBtn.getBoundingClientRect();
					return {
						scrollWidth: scroller.scrollWidth,
						clientWidth: scroller.clientWidth,
						boxRight: boxRect.right,
						dlgRight: dlgRect.right,
						btnRight: btnRect.right,
						btnLeft: btnRect.left
					};
				});
				expect(
					metrics.scrollWidth,
					`${scheme} ${vp.width}: dialog scrollWidth`
				).toBeLessThanOrEqual(metrics.clientWidth + 1);
				expect(metrics.boxRight, `${scheme} ${vp.width}: codeCopy right edge`).toBeLessThanOrEqual(
					metrics.dlgRight
				);
				expect(
					metrics.btnRight,
					`${scheme} ${vp.width}: Copy button right edge`
				).toBeLessThanOrEqual(metrics.dlgRight);
				expect(metrics.btnLeft).toBeGreaterThan(0);
			}
		}
	});

	test('OwnHosts dialog normalizes uppercase host names and keeps install/uninstall CodeCopy inside the dialog', async ({
		page
	}) => {
		await signIn(page);
		await page.goto('/hosts');

		// Open Add host dialog and verify Mac install command + Linux submit normalization.
		await page.locator('#host-add-open').click();
		const dialog = page.getByTestId('host-dialog');
		await expect(dialog).toBeVisible();

		await dialog.locator('#hdlg-name').fill('Home Server');
		await expect(dialog.locator('#hdlg-name-saved')).toContainText('Saved as home-server');

		await dialog.getByText('Mac mini', { exact: true }).click();
		await expect(dialog.getByTestId('host-install-mac')).toContainText(
			'repose host add home-server'
		);

		const macMetrics = await dialog.evaluate((dlg) => {
			const scroller = dlg.querySelector<HTMLElement>('.hk-dialog-scroll')!;
			const copyBtn = dlg.querySelector<HTMLElement>('.code-copy .hk-copy')!;
			return {
				scrollWidth: scroller.scrollWidth,
				clientWidth: scroller.clientWidth,
				btnRight: copyBtn.getBoundingClientRect().right,
				dlgRight: dlg.getBoundingClientRect().right
			};
		});
		expect(macMetrics.scrollWidth).toBeLessThanOrEqual(macMetrics.clientWidth + 1);
		expect(macMetrics.btnRight).toBeLessThanOrEqual(macMetrics.dlgRight);

		await dialog.getByRole('button', { name: 'Done' }).click();
		await expect(dialog).toBeHidden();

		// Also verify Remove host follow-up dialog (I-2773) keeps the long x86 uninstall CodeCopy contained.
		await ownedHost({ name: 'metal-box', arch: 'x86_64' });
		await page.reload();
		await page.getByRole('button', { name: 'More actions for metal-box' }).click();
		await page.getByRole('menuitem', { name: 'Remove…' }).click();
		const confirmDlg = page.getByTestId('confirm-remove-host');
		await expect(confirmDlg).toBeVisible();
		await confirmDlg.getByRole('button', { name: 'Remove' }).click();
		await expect(confirmDlg).toBeHidden();

		const removedDlg = page.getByTestId('host-removed-dialog');
		await expect(removedDlg).toBeVisible();

		const rmMetrics = await removedDlg.evaluate((dlg) => {
			const scroller = dlg.querySelector<HTMLElement>('.hk-dialog-scroll')!;
			const copyBtn = dlg.querySelector<HTMLElement>('.code-copy .hk-copy')!;
			return {
				scrollWidth: scroller.scrollWidth,
				clientWidth: scroller.clientWidth,
				btnRight: copyBtn.getBoundingClientRect().right,
				dlgRight: dlg.getBoundingClientRect().right
			};
		});
		expect(rmMetrics.scrollWidth).toBeLessThanOrEqual(rmMetrics.clientWidth + 1);
		expect(rmMetrics.btnRight).toBeLessThanOrEqual(rmMetrics.dlgRight);
	});
});
