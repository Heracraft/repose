// Landing page contract (I-1730): the hero with the dashboard picture, 01
// Always on, 02 Your hardware (I-1674; its Mac figures behind
// MAC_DESIGN2_LIVE), 03 Unlimited agents, 04 No lock-in, 05 Pricing + the
// Your machine row, 06 Start with a Cloud / Your machine toggle; live pricing
// from lib/plans.ts + GET /public/seats, strict honesty rules and zero
// horizontal overflow.
import { test, expect } from '@playwright/test';
import { setBilling, resetBilling, cleanSlate } from './helpers';
import {
	MAC_DESIGN2_LIVE,
	MEASURED,
	REST,
	RESTART,
	SNAPSHOT,
	START,
	figure,
	seconds
} from '../src/lib/data/mac-figures';

cleanSlate();

test.afterAll(async () => {
	await resetBilling();
});

test('the pricing section shows the three plans and what each runs at once', async ({ page }) => {
	await resetBilling();
	await page.goto('/');
	const pricing = page.locator('section#pricing');
	await expect(pricing.getByRole('heading', { level: 2 })).toBeVisible();
	await expect(pricing.locator('[data-testid^="plan-"] h3.p-name')).toHaveText([
		'Solo',
		'Plus',
		'Pro'
	]);
	const solo = pricing.getByTestId('plan-solo');
	await expect(solo.locator('.p-price .was')).toHaveText('$49');
	await expect(solo.locator('.p-price .n')).toHaveText('$39');
	// The founding price's term and places, from lib/plans.ts.
	await expect(solo.locator('.p-then')).toContainText('12');
	await expect(solo.locator('.p-then')).toContainText('30');
	await expect(solo.locator('.p-run')).toContainText('8 GB');
	await expect(solo.locator('.p-specs')).toContainText('100 GB');
	await expect(solo.locator('.p-specs')).toContainText('250 GB');
	await expect(pricing.locator('.plans--public [data-testid^="plan-"] :is(a, button)')).toHaveCount(
		0
	);
	await expect(pricing.getByText('$89')).toBeVisible();
	await expect(pricing.getByText('$169')).toBeVisible();
	const plus = pricing.getByTestId('plan-plus');
	await expect(plus.locator('.p-run')).toContainText('16 GB');
	await expect(plus.locator('.p-specs')).toContainText('250 GB');
	await expect(plus.locator('.p-specs')).toContainText('500 GB');
	const pro = pricing.getByTestId('plan-pro');
	await expect(pro.locator('.p-run')).toContainText('32 GB');
	await expect(pro.locator('.p-specs')).toContainText('500 GB');
	await expect(pro.locator('.p-specs')).toContainText('1 TB');
	await expect(pricing.getByText('per hour')).toHaveCount(0);
	// Each plan's memory drawn as the 4 GB sandboxes it runs at once.
	await expect(pricing.locator('[data-testid="mem-solo"] .mem-bar i.on')).toHaveCount(2);
	await expect(pricing.locator('[data-testid="mem-plus"] .mem-bar i.on')).toHaveCount(4);
	await expect(pricing.locator('[data-testid="mem-pro"] .mem-bar i.on')).toHaveCount(8);
	// The button stays in pricing; the seats-left line is gone (I-1730, amends I-290).
	await expect(page.getByTestId('seats-line')).toHaveCount(0);
	// Signed out, the button signs in and comes back to /billing.
	await expect(pricing.locator('a.hk-btn')).toHaveAttribute('href', /billing/);
	await expect(pricing.locator('.pricing-lead')).toBeVisible();
});

test('the pricing section offers a Mac mini or Linux server as a flush row under the plans', async ({
	page
}) => {
	await resetBilling();
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const pricing = page.locator('#pricing');
	const own = pricing.getByTestId('plan-own');
	await expect(own.getByRole('heading', { level: 3, name: 'Your machine' })).toBeVisible();
	// Own hardware (owner, 2026-11-30): no free tier, $10 a month for any
	// number of hosts, 14 days free with no card.
	await expect(own.locator('.hw-price')).toContainText('$10');
	await expect(own.locator('.hw-what')).toContainText('14');
	await expect(own).not.toContainText(/first host|unlimited/i);
	await expect(own).not.toContainText(/own hardware|box you own/i);
	await expect(own.locator(':is(a, button)')).toHaveCount(0);
	await expect(pricing.locator('[data-testid^="plan-"] h3.p-name')).toHaveCount(3);
	// The plan cells' canvas: no fill of its own, one rule above, no box.
	await expect(own).toHaveCSS('background-color', 'rgba(0, 0, 0, 0)');
	await expect(own).toHaveCSS('border-left-width', '0px');
	const [ownName, ownWhat, plus] = await Promise.all([
		own.locator('.hw-name').boundingBox(),
		own.locator('.hw-what').boundingBox(),
		pricing.getByTestId('plan-plus').locator('.p-name').boundingBox()
	]);
	expect(ownWhat!.x).toBeGreaterThanOrEqual(ownName!.x + ownName!.width);
	expect(Math.abs(ownWhat!.x - plus!.x)).toBeLessThanOrEqual(16);
});

test('with no founding places left, Solo shows $49 and no founding line', async ({ page }) => {
	await setBilling({ founding_left: 0 });
	await page.goto('/');
	const pricing = page.locator('#pricing');
	const solo = pricing.getByTestId('plan-solo');
	await expect(solo.locator('.p-price .n')).toHaveText('$49');
	await expect(solo.locator('.p-then')).toHaveCount(0);
	await expect(solo.locator('.p-price .was')).toHaveCount(0);
	await setBilling({ founding_left: 30 });
});

test('the start section toggles between Cloud and your machine and copies commands cleanly', async ({
	page,
	context
}) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	await page.goto('/');
	const install = page.locator('#install');
	const cloudTab = install.getByRole('tab', { name: 'Cloud' });
	const ownTab = install.getByRole('tab', { name: 'Your machine' });
	await expect(install.getByRole('heading', { level: 2 })).toBeVisible();
	await expect(cloudTab).toHaveAttribute('aria-selected', 'true');
	await expect(ownTab).toHaveAttribute('aria-selected', 'false');

	const step2 = install.locator('.steps li').nth(1);
	await expect(step2.locator('.code-copy')).toContainText('repose login');

	const step3 = install.locator('.steps li').nth(2);
	await expect(step3.locator('.code-copy')).toContainText('repose run');
	await expect(step3).not.toContainText('cd ~/code/your-project');
	await step3.getByRole('button', { name: 'Copy repose run' }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('repose run');

	await ownTab.click();
	await expect(ownTab).toHaveAttribute('aria-selected', 'true');
	await expect(install.getByRole('heading', { level: 2 })).toBeVisible();
	// Adding a machine needs an account first, so sign-in stays the second step.
	await expect(step2.locator('.code-copy')).toContainText('repose login');
	const step3own = install.locator('.steps li').nth(2);
	await expect(step3own.locator('.code-copy')).toContainText('repose host add');
	await step3own.getByRole('button', { name: 'Copy the host add command' }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('repose host add');
});

// The install command shows once, as the first step; the hero has a button
// that copies it (I-843, I-1552 amended by I-1730). Both copy the exact
// command without the `$ ` prompt.
test('the hero copies the install command the first step shows', async ({ page, context }) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	await page.goto('/');
	const install = 'curl -fsSL https://repose.run/install.sh | sh';
	await expect(page.locator('.steps li').first().locator('.code-copy')).toContainText(install);
	expect(
		await page.locator('main').evaluate((m, i) => m.textContent!.split(i).length - 1, install)
	).toBe(1);
	const button = page.locator('.hero').getByRole('button', { name: 'Copy install command' });
	await button.click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(install);
});

test('the headline aligns with the logo edge and the dashboard picture sits under the hero copy', async ({
	page
}) => {
	for (const width of [390, 768, 1024, 1440]) {
		await page.setViewportSize({ width, height: 900 });
		await page.goto('/');
		const logo = (await page
			.getByRole('link', { name: 'repose, home' })
			.locator('svg')
			.filter({ visible: true })
			.first()
			.boundingBox())!;
		const headline = (await page.locator('h1').boundingBox())!;
		expect(Math.abs(logo.x - headline.x), `at ${width}`).toBeLessThanOrEqual(2);
		const shot = (await page.locator('.hero .lh-shot').boundingBox())!;
		const lead = (await page.locator('.hero .hk-lead').boundingBox())!;
		expect(shot.y, `at ${width}`).toBeGreaterThan(lead.y + lead.height);
		expect(shot.y, `at ${width}`).toBeGreaterThan(headline.y + headline.height);
	}
});

test('the page never scrolls sideways', async ({ page }) => {
	for (const width of [320, 390, 768, 1024, 1120, 1240, 1440]) {
		await page.setViewportSize({ width, height: 900 });
		await page.goto('/');
		const over = await page.evaluate(
			() => document.documentElement.scrollWidth - document.documentElement.clientWidth
		);
		expect(over, `at ${width}`).toBeLessThanOrEqual(0);
	}
});

test('one numbering: the chapters and start steps', async ({ page }) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	// Chapter numbers are two digits; a part's own (1.1, 2.1) is not a chapter.
	await expect(page.locator('main .band .num').filter({ hasText: /^\d{2}\D/ })).toHaveText([
		/^01\s*\S/,
		/^02\s*\S/,
		/^03\s*\S/,
		/^04\s*\S/,
		/^05\s*\S/,
		/^06\s*\S/
	]);
	await expect(page.locator('#hardware .num').filter({ hasText: /^\d\.\d/ })).toHaveText(
		MAC_DESIGN2_LIVE ? [/^2\.1/, /^2\.2/, /^2\.3/, /^2\.4/] : []
	);
	// The steps are an ordered list; they carry no numbers of their own.
	await expect(page.locator('.steps .step-title .label')).toHaveCount(0);
	await expect(page.locator('.steps .step-title')).toHaveCount(3);
});

test('the footer links to the refund policy', async ({ page }) => {
	await page.goto('/');
	await expect(page.getByRole('contentinfo')).toHaveCount(1);
	await expect(
		page.getByRole('contentinfo').getByRole('link', { name: 'Refunds' })
	).toHaveAttribute('href', '/refunds');
});

test('the hero and own-hardware copy uphold the product rules and stay honest', async ({
	page
}) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	await expect(page).toHaveTitle(/^repose\b/);
	await expect(page.locator('meta[name="description"]')).toHaveAttribute('content', /.{40,}/);
	await expect(page.locator('.hero .eyebrow')).toHaveCount(0);
	await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
	await expect(page.locator('.hero .hk-lead')).toBeVisible();
	// The two trial lengths and the licence.
	await expect(page.locator('.hero .hero-meta')).toContainText(/\b7\b/);
	await expect(page.locator('.hero .hero-meta')).toContainText(/\b14\b/);
	await expect(page.locator('.hero .hero-meta')).toContainText('Apache 2.0');
	// No start time or Mac memory-sizing claims on own hardware (ENG-70, ENG-91).
	const ownNote = (await page.locator('#parts').textContent())!;
	for (const implied of [/\bseconds\b/, /\bminutes\b/, /\d+\s?GB of memory\b/])
		expect(ownNote).not.toMatch(implied);
	const text = (await page.locator('main').textContent())!;
	for (const gone of [
		'replicated in the cloud',
		'For solo founders',
		'A framework for running',
		'Build it in layers',
		'No token markup',
		'Full permissions',
		'get pinged',
		'—'
	])
		expect(text).not.toContain(gone);
	for (const claim of [
		/burst/i,
		/bare metal/i,
		/repose trigger/i,
		/--size tiny/i,
		/\btiny class\b/i
	])
		expect(text).not.toMatch(claim);
});

test('02 Your hardware says what ships for a box you own, and the Mac figures only behind their switch', async ({
	page
}) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const hw = page.locator('section#hardware');
	await expect(hw.getByRole('heading', { level: 2 })).toBeVisible();
	await expect(hw.getByRole('link', { name: 'What it needs' })).toHaveAttribute(
		'href',
		'/docs/own-hardware'
	);
	await expect(hw.locator('.yh-list strong')).toHaveCount(3);
	await expect(hw.locator('.yh-list')).toContainText('$10');
	await expect(page.locator('main')).not.toContainText(/first host|host free|Free on your own/);
	await expect(hw.locator('.yh-bars')).toBeVisible();
	for (const cut of [/one command/, /every new sandbox/, /1 GB is free/, /hands? back/])
		expect((await hw.locator('.yh').textContent())!).not.toMatch(cut);
	// The Mac figures are off (owner, 2026-11-30); with the switch off nothing of them is on the page.
	await expect(hw.getByTestId('mac-figures')).toHaveCount(MAC_DESIGN2_LIVE ? 1 : 0);
	if (!MAC_DESIGN2_LIVE) {
		const text = (await hw.textContent())!;
		for (const held of ['host restart', 'own VM', 'APFS', /\bseconds?\b/])
			expect(text).not.toMatch(held);
	}
});

test('03 Unlimited agents shows the idle states', async ({ page }) => {
	await page.goto('/');
	const idle = page.getByTestId('idle-tiers');
	await expect(idle.locator('.it-badge')).toHaveText([
		'active',
		'paused',
		'frozen',
		'frozen',
		'stopped'
	]);
});

test('the Mac part draws every figure from lib/data/mac-figures.ts and says where it was measured', async ({
	page
}) => {
	test.skip(!MAC_DESIGN2_LIVE, 'design 2 is not shipped: MAC_DESIGN2_LIVE is off');
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/');
	const mac = page.locator('section#hardware');
	await expect(mac.getByTestId('mac-figures').getByRole('heading', { level: 3 })).toBeVisible();
	await expect(mac.locator('.mf-where')).toContainText(MEASURED.machine);
	await expect(mac.locator('.mf-where')).toContainText(MEASURED.date);
	await expect(mac.locator('ul.mf .item-title')).toHaveCount(4);
	// Each value on the page is the data file's, formatted once.
	const vals = (await mac.locator('.mf-val').allTextContents()).map((t) => t.trim());
	for (const c of [START, SNAPSHOT, REST.chart, RESTART]) {
		for (const r of c.rows) {
			expect(vals).toContain(figure(r.own, c.unit) + (r.ownSays ?? ''));
			expect(vals).toContain(figure(r.nested, c.unit) + (r.nestedSays ?? ''));
		}
	}
	await expect(mac.locator('ul.mf .copy').nth(0)).toContainText(seconds(REST.pauseWake));
	await expect(mac.locator('ul.mf .copy').nth(0)).toContainText(seconds(REST.wake));
	// The conditions travel with the figures (own-hardware.md): memory goes
	// back at rest only after 30 minutes and while the screen is unlocked,
	// and a restart through repose needs the screen unlocked.
	await expect(mac.locator('ul.mf .copy').nth(0)).toContainText('30 minutes');
	await expect(mac.locator('ul.mf .copy').nth(0)).toContainText('unlocked');
	await expect(mac.locator('ul.mf .copy').nth(1)).toContainText('unlocked');
	await expect(mac.locator('.mf-note')).toHaveText(
		[START.note, SNAPSHOT.note, REST.chart.note, RESTART.note].filter((n): n is string => !!n)
	);
	// A bar's length is its figure on its chart's axis.
	const startBar = mac.locator('.mf-chart').first().locator('.mf-own').first();
	const w = await startBar.evaluate((e) => (e as HTMLElement).style.width);
	expect(parseFloat(w)).toBeCloseTo((START.rows[0].own.lo / START.max) * 100, 3);
	// The band at 1x, 1440 and 390, light and dark, cropped to the Mac part
	// (CLAUDE.md "Judge visuals at real size"), with REPOSE_SHOTS_DIR set.
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (dir) {
		for (const width of [1440, 390]) {
			for (const scheme of ['light', 'dark'] as const) {
				await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
				await page.emulateMedia({ colorScheme: scheme });
				for (const [i, li] of (await mac.locator('ul.mf > li').all()).entries()) {
					await li.scrollIntoViewIfNeeded();
					await li.screenshot({ path: `${dir}/mac-band-${i + 1}-${width}-${scheme}.png` });
				}
				await mac
					.locator('.mf-head')
					.screenshot({ path: `${dir}/mac-band-head-${width}-${scheme}.png` });
			}
		}
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.emulateMedia({ colorScheme: null });
	}
	// Screen readers get one sentence per chart; the bars are hidden from them.
	await expect(mac.locator('.mf-chart[role="img"]')).toHaveCount(4);
	await expect(mac.locator('.mf-chart').first()).toHaveAttribute(
		'aria-label',
		new RegExp(seconds(START.rows[0].own).replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
	);
});
