// Landing hero (I-1730), SSR completeness (no-JS), above-the-fold framing at
// 1440x900 and 390x844, and compact reduced-motion page height.
import { test, expect } from '@playwright/test';
import { cleanSlate } from './helpers';

cleanSlate();

// Six bands since I-1730: 5620 px at 1440 under reduced motion on 2026-11-30.
const HEIGHT_LIMIT = 6000;

test.describe('without scripts', () => {
	test.use({ javaScriptEnabled: false });

	test('the server-rendered landing shows the hero picture, every band and Pricing', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.goto('/');
		await expect(page.locator('.hero .lh-shot img.lh-wide').first()).toBeVisible();
		await expect(page.getByTestId('use-cases-stack').locator('.uc-card')).toHaveCount(4);
		await expect(page.getByTestId('your-hardware')).toBeVisible();
		await expect(page.getByTestId('idle-tiers')).toBeVisible();
		await expect(page.getByTestId('attach-mix')).toHaveAttribute('role', 'img');
		await expect(page.locator('#pricing [data-testid="plan-solo"]')).toContainText('$39');
		await expect(page.locator('#pricing [data-testid="plan-own"]')).toContainText('$10');
	});
});

test('the hero headline, CTA and the top of the dashboard picture fit in the first screen at 1440x900', async ({
	page
}) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const m = await page.evaluate(() => {
		const r = (sel: string) => document.querySelector(sel)!.getBoundingClientRect();
		return { cta: r('.hero .hk-btn'), shot: r('.hero .lh-shot') };
	});
	expect(m.cta.bottom).toBeLessThanOrEqual(900);
	// The picture runs past the fold by design; its top is in the first screen.
	expect(m.shot.top).toBeLessThan(900 - 200);
});

test('the hero CTA and the top of the dashboard picture land above the fold on a phone at 390x844', async ({
	page
}) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto('/');
	await expect(page.locator('.hero img.lh-phone.lh-light')).toBeVisible();
	await expect(page.locator('.hero img.lh-wide.lh-light')).toBeHidden();
	const m = await page.evaluate(() => {
		const r = (sel: string) => document.querySelector(sel)!.getBoundingClientRect();
		return { cta: r('.hero .hk-btn'), shot: r('.hero .lh-shot') };
	});
	expect(m.cta.bottom).toBeLessThanOrEqual(844);
	expect(m.shot.top).toBeLessThan(844);
});

test('under reduced motion the desktop page stays compact', async ({ browser }) => {
	const context = await browser.newContext({
		reducedMotion: 'reduce',
		viewport: { width: 1440, height: 900 }
	});
	const page = await context.newPage();
	await page.goto('/');
	const h = await page.evaluate(() => document.documentElement.scrollHeight);
	expect(h).toBeLessThan(HEIGHT_LIMIT);
	await context.close();
});
