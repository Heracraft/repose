// Landing geometry: the 01 cards, four separate ones with a picture over
// each title, two across on desktop and stacked on phones, whose pictures
// take turns on the motion controller (I-1730, I-1920); and flush PlanCells
// on thirds (I-1730).
import { test, expect } from '@playwright/test';
import { cleanSlate } from './helpers';

cleanSlate();

const CARDS = 4;

test('01 Always on: four cards, two across at 1440, each picture over its title', async ({
	page
}) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const cards = page.getByTestId('use-cases-stack').locator('.uc-card');
	await expect(cards).toHaveCount(CARDS);
	// The number's space is its span's width (landing.css .label .n), not text.
	await expect(cards.locator('.uc-head .label')).toHaveText(
		Array.from({ length: CARDS }, (_, i) => new RegExp(`^1\\.${i + 1}\\s*\\S`))
	);
	const boxes = await cards.evaluateAll((els) =>
		els.map((e) => {
			const r = e.getBoundingClientRect();
			const stage = e.querySelector('.stage')!.getBoundingClientRect();
			const title = e.querySelector('h3')!.getBoundingClientRect();
			return { x: r.x, y: r.y, stageBottom: stage.bottom, titleTop: title.top };
		})
	);
	expect(Math.round(boxes[1].y)).toBe(Math.round(boxes[0].y));
	expect(boxes[1].x).toBeGreaterThan(boxes[0].x);
	expect(boxes[2].y).toBeGreaterThan(boxes[0].y);
	expect(Math.round(boxes[3].y)).toBe(Math.round(boxes[2].y));
	for (const b of boxes) expect(b.stageBottom).toBeLessThanOrEqual(b.titleTop);
});

test('01 Always on: the pictures take turns, one playing at a time', async ({ page }) => {
	await page.setViewportSize({ width: 1440, height: 1000 });
	await page.goto('/');
	await page.locator('#agents').scrollIntoViewIfNeeded();
	const stages = page.getByTestId('use-cases-stack').locator('.stage');
	await expect(stages.and(page.locator('[data-motion="play"]'))).toHaveCount(1, {
		timeout: 5000
	});
	await expect(stages.and(page.locator('[data-motion="rest"]'))).toHaveCount(CARDS - 1);
});

test('01 Always on: the cards stack on phones, one above the next', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto('/');
	const cards = page.getByTestId('use-cases-stack').locator('.uc-card');
	await expect(cards).toHaveCount(CARDS);
	const tops: number[] = [];
	for (let i = 0; i < CARDS; i++) {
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
