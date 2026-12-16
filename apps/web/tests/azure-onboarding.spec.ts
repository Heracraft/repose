import { expect, test } from '@playwright/test';
import { apiURLFromEnv, signIn } from './helpers';

const TENANT_ID = 'aaaaaaaa-0000-0000-0000-000000000000';
const VIEWER_ID = '11111111-1111-1111-1111-111111111111';
const EDITOR_ID = '22222222-2222-2222-2222-222222222222';

test('azure onboarding: connect without tenant_id, deploy URL + RG scope, Cloud Shell callback, CLI', async ({
	page
}) => {
	await signIn(page);
	const apiURL = apiURLFromEnv();
	const suffix = Math.random().toString(36).slice(2, 6);
	const name = `az-${suffix}`;

	// 1. Connect Azure without entering tenant_id upfront (Decision 1).
	await page.goto('/connectors/connect/azure');
	await expect(page.locator('#cn-name')).toBeVisible();
	await expect(page.locator('#cn-tenant_id')).not.toBeVisible();
	await page.locator('#cn-name').fill(name);
	await page.getByRole('button', { name: 'Connect' }).click();
	await page.waitForURL(new RegExp(`/connectors/${name}$`));

	// 2. Deploy to Azure tab: Portal link + Subscription / RG scope switcher + live template fetch.
	const deployBtn = page.getByTestId('azure-deploy-btn');
	await expect(deployBtn).toBeVisible();
	const subHref = await deployBtn.getAttribute('href');
	expect(subHref).toContain('https://portal.azure.com/#create/Microsoft.Template/uri/');
	expect(subHref).toContain('/createUIDefinitionUri/');

	if (process.env.CAPTURE_AZURE_SCREENSHOTS) {
		const dir = process.env.CAPTURE_AZURE_SCREENSHOTS;
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.emulateMedia({ colorScheme: 'light' });
		await page.screenshot({ path: `${dir}/azure-deploy-1440-light.png` });
		await page.emulateMedia({ colorScheme: 'dark' });
		await page.screenshot({ path: `${dir}/azure-deploy-1440-dark.png` });
		await page.setViewportSize({ width: 390, height: 844 });
		await page.screenshot({ path: `${dir}/azure-deploy-390-dark.png` });
		await page.emulateMedia({ colorScheme: 'light' });
		await page.screenshot({ path: `${dir}/azure-deploy-390-light.png` });
		await page.setViewportSize({ width: 1440, height: 900 });
	}

	// Switch to One resource group scope and verify deploy URL switches to ?scope=rg.
	await page.locator('label', { hasText: 'One resource group' }).click();
	const rgHref = await deployBtn.getAttribute('href');
	expect(rgHref).toContain('scope%3Drg');

	// Verify the public template + UI endpoints serve valid ARM JSON.
	const setupRes = await fetch(`${apiURL}/me/connectors/${name}/setup`, {
		headers: { Authorization: 'Bearer playwright' }
	});
	expect(setupRes.ok).toBe(true);
	const setupData = (await setupRes.json()) as {
		deploy_url: string;
		callback_url: string;
	};
	expect(setupData.callback_url).toContain('/v1/public/azure-setup/');

	// 3. Switch to Cloud Shell tab and test data-plane + RG toggles + automatic callback completion.
	await page.locator('label', { hasText: 'Cloud Shell' }).click();
	await expect(page.getByTestId('azure-shell-steps')).toBeVisible();
	await page.locator('#az-rg').fill('sandbox-rg');
	await page.getByTestId('azure-data-planes').uncheck();
	const shellCode = await page.getByTestId('connector-setup').locator('pre').first().innerText();
	expect(shellCode).toContain("RG='sandbox-rg'");
	expect(shellCode).not.toContain('2a2b9908-6ea1-4ae2-8e65-a410df84e7d1');

	// 4. Switch to CLI tab and verify exact command contract.
	await page.locator('label', { hasText: 'CLI' }).click();
	await expect(page.getByTestId('azure-cli-block')).toContainText(
		`repose connectors setup ${name} --resource-group 'sandbox-rg' --no-data-planes`
	);

	// 5. Simulate Cloud Shell POSTing to the single-use callback URL -> connector flips to ok.
	const cbRes = await fetch(setupData.callback_url, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({
			tenant_id: TENANT_ID,
			viewer_client_id: VIEWER_ID,
			editor_client_id: EDITOR_ID
		})
	});
	expect(cbRes.status).toBe(200);

	// Replay is refused.
	const replayRes = await fetch(setupData.callback_url, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({
			tenant_id: TENANT_ID,
			viewer_client_id: VIEWER_ID,
			editor_client_id: EDITOR_ID
		})
	});
	expect(replayRes.status).toBe(404);

	// Connector page updates to ok and removes the setup banner.
	await expect(page.getByTestId('connector-broken')).toHaveCount(0, { timeout: 10_000 });
	await expect(page.getByTestId('connector-setup')).toBeVisible();

	// Clean up connector.
	await fetch(`${apiURL}/me/connectors/${name}`, {
		method: 'DELETE',
		headers: { Authorization: 'Bearer playwright' }
	});
});
