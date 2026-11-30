// Landing motion (I-1730): the No lock-in picture is the page's one loop and
// has its own pause control (WCAG 2.2.2, I-666); under reduced motion nothing
// animates at all.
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

test('the No lock-in picture loops behind its own pause control, which holds it', async ({
	page
}) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const hub = page.getByTestId('attach-mix');
	await hub.scrollIntoViewIfNeeded();
	const button = page.getByRole('button', { name: 'Pause the attach picture' });
	await expect(button).toHaveCount(1);
	await expect(button).toHaveAttribute('aria-pressed', 'false');
	await page.mouse.move(0, 0);
	await button.focus();
	await page.keyboard.press('Space');
	await expect(button).toHaveAttribute('aria-pressed', 'true');
	await button.blur();
	const before = await hub.innerHTML();
	await page.waitForTimeout(3500);
	expect(await hub.innerHTML()).toBe(before);
	await button.click();
	await expect(button).toHaveAttribute('aria-pressed', 'false');
});
