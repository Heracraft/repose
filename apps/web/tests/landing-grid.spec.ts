// Landing geometry & interactive showcase tests: the 01 use-case cards that
// widen one at a time on desktop (and stack open on phones), and flush
// PlanCells on thirds (I-1730).
import { test, expect } from '@playwright/test';
import { cleanSlate } from './helpers';

cleanSlate();

const CARDS = ['Development', 'Scheduled', 'Webhooks'];

test('01 Always on: one card open at a time on desktop, the wheel opens the next, a click opens any', async ({
	page
}) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const stack = page.getByTestId('use-cases-stack');
	const cards = stack.locator('.uc-card');
	// The number's space is its span's width (landing.css .label .n), not text.
	await expect(cards.locator('.uc-head .label')).toHaveText(
		CARDS.map((c, i) => new RegExp(`^1\\.${i + 1}\\s*${c}$`))
	);
	await expect(stack.locator('.uc-card.is-open')).toHaveCount(1);
	await expect(cards.nth(0)).toHaveClass(/is-open/);
	await expect(cards.nth(1).locator('.uc-body')).toBeHidden();
	const [open, shut] = await Promise.all([cards.nth(0).boundingBox(), cards.nth(1).boundingBox()]);
	expect(open!.width).toBeGreaterThan(shut!.width * 2);

	// Wheeling down onto the band holds the page there and opens the next card.
	await page.evaluate(() => window.scrollTo(0, 0));
	await page.mouse.move(720, 600);
	for (let i = 0; i < 30; i++) {
		if (await cards.nth(1).evaluate((e) => e.classList.contains('is-open'))) break;
		await page.mouse.wheel(0, 100);
		await page.waitForTimeout(250);
	}
	await expect(cards.nth(1)).toHaveClass(/is-open/);
	const header = await page.evaluate(
		() => document.querySelector('.site-header')!.getBoundingClientRect().bottom
	);
	const top = (await page.locator('.uc-band').boundingBox())!.y;
	expect(Math.abs(top - header - 16)).toBeLessThanOrEqual(2);
	await expect(stack.locator('.uc-card.is-open')).toHaveCount(1);

	await cards.nth(2).click();
	await expect(cards.nth(2)).toHaveClass(/is-open/);
	await expect(cards.nth(2).locator('.uc-body')).toBeVisible();
	await expect(stack.locator('.uc-card.is-open')).toHaveCount(1);
});

test('01 Always on: the cards stack open on phones, one above the next', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto('/');
	const cards = page.getByTestId('use-cases-stack').locator('.uc-card');
	await expect(cards).toHaveCount(3);
	const tops: number[] = [];
	for (let i = 0; i < 3; i++) {
		await expect(cards.nth(i).locator('.uc-head .copy')).toBeVisible();
		tops.push((await cards.nth(i).boundingBox())!.y);
	}
	for (let i = 1; i < tops.length; i++) expect(tops[i]).toBeGreaterThan(tops[i - 1]);
});

test('the plans stand on the thirds at 1440', async ({ page }) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const m = await page.evaluate(() => {
		const x = (s: string, i = 0) => document.querySelectorAll(s)[i].getBoundingClientRect().x;
		return {
			plans: [0, 1, 2].map((i) => x('.plans--public .plan', i)),
			names: [0, 1, 2].map((i) => x('.plans--public .p-name', i)),
			content: x('#pricing-h')
		};
	});
	const third = (m.names[2] - m.names[0]) / 2;
	expect(Math.round(m.names[1] - m.names[0])).toBe(Math.round(third));
	expect(Math.round(m.names[0])).toBe(Math.round(m.content));
	for (const i of [1, 2]) expect(Math.round(m.names[i] - m.plans[i])).toBe(16);
});

for (const width of [768, 390]) {
	test(`the plans stack on the steps' line at ${width}`, async ({ page }) => {
		await page.setViewportSize({ width, height: 900 });
		await page.goto('/');
		const plans = await page
			.locator('.plans--public .plan')
			.evaluateAll((els) => els.map((e) => e.getBoundingClientRect().toJSON()));
		const step = (await page.locator('.steps > li').first().boundingBox())!;
		expect(plans).toHaveLength(3);
		for (const p of plans) {
			expect(Math.round(p.x)).toBe(Math.round(step.x));
			expect(Math.round(p.width)).toBe(Math.round(step.width));
		}
		expect(plans[1].y).toBeGreaterThan(plans[0].y);
		expect(plans[2].y).toBeGreaterThan(plans[1].y);
		const name = (await page.locator('.plans--public .plan .p-name').first().boundingBox())!;
		// The step label's text, not its padded box, stands on the plans' line.
		const label = await page
			.locator('.steps .step-title')
			.first()
			.evaluate((e) => {
				const r = document.createRange();
				r.selectNodeContents(e);
				return r.getBoundingClientRect().x;
			});
		expect(Math.round(name.x)).toBe(Math.round(label));
	});
}
