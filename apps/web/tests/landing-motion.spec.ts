// Landing motion (I-1730): under reduced motion nothing animates at all.
import { test, expect } from '@playwright/test';
import { cleanSlate } from './helpers';

cleanSlate();

test('reduced motion leaves zero running animations anywhere on the page', async ({ browser }) => {
	const context = await browser.newContext({
		reducedMotion: 'reduce',
		viewport: { width: 1440, height: 900 }
	});
	const page = await context.newPage();
	await page.goto('/');
	for (const band of ['#agents', '#hardware', '#idle', '#attach', '#pricing']) {
		await page.locator(band).scrollIntoViewIfNeeded();
		await page.waitForTimeout(300);
		expect(await page.evaluate(() => document.getAnimations().length), band).toBe(0);
	}
	await context.close();
});
