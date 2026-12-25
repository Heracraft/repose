import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';
import { apiURLFromEnv, cleanSlate, signIn } from './helpers';

cleanSlate();

function mockProjects() {
	const now = Date.now();
	const ago = (mins: number) => new Date(now - mins * 60_000).toISOString();
	const inHours = (hours: number) => new Date(now + hours * 3_600_000).toISOString();
	const gib = 1024 ** 3;

	return [
		{
			id: 'prj-macmem-u',
			name: 'macmem-u',
			slug: 'macmem-u',
			state: 'running',
			class: 'large',
			sized: false,
			host_id: 'host-mac-mini',
			host_name: 'mac-mini',
			volume_bytes: 40 * gib,
			root_size_bytes: 40 * gib,
			root_used_bytes: Math.round(2.4 * gib),
			mem_used_bytes: 0,
			vm: { vcpus: 4, mem_bytes: 8 * gib, full_vcpus: 4, full_mem_bytes: 8 * gib },
			created_at: ago(90),
			started_at: ago(88),
			expires_at: inHours(24),
			resting: { since: ago(38), tier: 'frozen', waits_for: 'unlock' },
			signals: { agents: [{ agent: 'claude', window: 'claude', state: 'idle' }] }
		},
		{
			id: 'prj-billing',
			name: 'billing-sync',
			slug: 'billing-sync',
			remote_url: 'github.com/heracraft/billing-sync',
			state: 'running',
			class: 'small',
			sized: true,
			volume_bytes: 40 * gib,
			root_size_bytes: 40 * gib,
			root_used_bytes: Math.round(6.1 * gib),
			created_at: ago(600),
			started_at: ago(300),
			resting: { since: ago(95), tier: 'paused', not_frozen: 'webhook' },
			signals: { agents: [{ agent: 'codex', window: 'codex', state: 'idle' }] }
		},
		{
			id: 'prj-kanali',
			name: 'kanali',
			slug: 'kanali',
			remote_url: 'github.com/heracraft/repose-internal',
			state: 'running',
			class: 'large',
			sized: true,
			volume_bytes: 80 * gib,
			root_size_bytes: 80 * gib,
			root_used_bytes: Math.round(18.2 * gib),
			created_at: ago(1440),
			started_at: ago(132),
			signals: {
				agents: [
					{ agent: 'claude', window: 'claude', state: 'working' },
					{ agent: 'codex', window: 'codex', state: 'idle' }
				]
			}
		},
		{
			id: 'prj-mac-parked',
			name: 'ios-runner',
			slug: 'ios-runner',
			remote_url: 'github.com/heracraft/ios-runner',
			state: 'running',
			class: 'large',
			sized: false,
			host_id: 'host-mac-mini',
			host_name: 'mac-mini',
			volume_bytes: 40 * gib,
			root_size_bytes: 40 * gib,
			root_used_bytes: Math.round(9.8 * gib),
			created_at: ago(400),
			started_at: ago(240),
			parked: { since: ago(12), waits_for: 'login' }
		},
		{
			id: 'prj-stopped',
			name: 'docs-site',
			slug: 'docs-site',
			remote_url: 'github.com/heracraft/docs-site',
			state: 'stopped',
			class: 'tiny',
			sized: true,
			volume_bytes: 20 * gib,
			root_size_bytes: 20 * gib,
			root_used_bytes: Math.round(3.1 * gib),
			created_at: ago(5000),
			started_at: ago(240),
			stopped_at: ago(42)
		}
	];
}

async function interceptProjects(page: Page) {
	const apiURL = apiURLFromEnv();
	const list = mockProjects();
	await page.route(`${apiURL}/projects`, async (route) => {
		if (route.request().method() !== 'GET') return route.continue();
		await route.fulfill({
			status: 200,
			contentType: 'application/json',
			body: JSON.stringify(list)
		});
	});
}

async function setTheme(page: Page, mode: 'dark' | 'light') {
	await page.emulateMedia({ colorScheme: mode });
	await page.evaluate((m) => {
		localStorage.setItem('hk-theme', m);
		document.documentElement.dataset.theme = m;
		document.documentElement.classList.toggle('dark', m === 'dark');
		document.documentElement.classList.toggle('light', m === 'light');
	}, mode);
}

test.describe('Projects state tooltip (I-2743)', () => {
	test('desktop: keeps rows compact, opens unclipped tooltip on hover/focus/click without navigating', async ({
		page
	}) => {
		await signIn(page);
		await page.evaluate(() => {
			localStorage.setItem('repose-onboarding', JSON.stringify({ walkthrough: true, nudge: true }));
		});
		await interceptProjects(page);

		await page.setViewportSize({ width: 1440, height: 900 });
		await page.goto('/projects?state=all');
		await expect(page.locator('.ptable tbody tr.prow')).toHaveCount(5);

		// Long prose lines must not be rendered inline in the state cell at rest.
		const stateCellsText = await page.locator('.ptable td.c-state').allInnerTexts();
		const joined = stateCellsText.join('\n');
		expect(joined).not.toContain('unlock mac-mini');
		expect(joined).not.toContain('webhook URL');
		expect(joined).not.toContain('Parked:');

		// Info triggers appear only on rows that have a resting/parked note (3 of 5).
		const triggers = page.locator('.ptable [data-testid="row-state-note"]');
		await expect(triggers).toHaveCount(3);

		// A paused row with not_frozen matches a normal running row's height.
		const pausedBox = await page
			.locator('.ptable tr.prow', { hasText: 'billing-sync' })
			.boundingBox();
		const runningBox = await page.locator('.ptable tr.prow', { hasText: 'kanali' }).boundingBox();
		expect(pausedBox).not.toBeNull();
		expect(runningBox).not.toBeNull();
		expect(Math.abs(pausedBox!.height - runningBox!.height)).toBeLessThanOrEqual(2);

		// Hover macmem-u's info icon: tooltip appears, is unclipped, and sits on top.
		const macTrigger = page.getByRole('button', { name: 'State details for macmem-u' });
		await macTrigger.hover();
		const tip = page.getByTestId('state-note-tooltip');
		await expect(tip).toBeVisible();
		await expect(tip).toContainText('mac-mini');
		await expect(tip).not.toContainText('Frozen:');

		const tipBox = await tip.boundingBox();
		expect(tipBox).not.toBeNull();
		expect(tipBox!.x).toBeGreaterThanOrEqual(8);
		expect(tipBox!.y).toBeGreaterThanOrEqual(8);
		expect(tipBox!.x + tipBox!.width).toBeLessThanOrEqual(1440 - 8);
		expect(tipBox!.y + tipBox!.height).toBeLessThanOrEqual(900 - 8);

		// Verify tooltip is the topmost painted element at its center (not trapped under another row).
		const topHit = await page.evaluate(
			({ x, y }) => {
				const el = document.elementFromPoint(x, y);
				return !!el?.closest('[data-testid="state-note-tooltip"]');
			},
			{ x: tipBox!.x + tipBox!.width / 2, y: tipBox!.y + tipBox!.height / 2 }
		);
		expect(topHit).toBe(true);

		// Clicking the info icon toggles/pins without navigating away from /projects.
		await macTrigger.click();
		await expect(page).toHaveURL(/\/projects\?state=all$/);
		await expect(tip).toBeVisible();

		// Escape dismisses the tooltip cleanly.
		await page.keyboard.press('Escape');
		await expect(tip).toBeHidden();

		// Keyboard focus opens the tooltip on billing-sync too.
		const pausedTrigger = page.getByRole('button', { name: 'State details for billing-sync' });
		await pausedTrigger.focus();
		await expect(tip).toBeVisible();
		await expect(tip).toContainText('webhook');
		await expect(tip).not.toContainText('Paused,');
		await page.keyboard.press('Escape');
		await expect(tip).toBeHidden();
		await pausedTrigger.blur();

		// Optional 1x screenshot capture for visual review when STATE_TOOLTIP_SHOT_DIR is set.
		const shotDir = process.env.STATE_TOOLTIP_SHOT_DIR;
		if (shotDir) {
			mkdirSync(shotDir, { recursive: true });
			for (const mode of ['dark', 'light'] as const) {
				await setTheme(page, mode);
				await page.mouse.move(10, 10);
				await expect(tip).toBeHidden();
				await page.screenshot({
					path: join(shotDir, `state-tooltip-1440-${mode}-default.png`),
					fullPage: false
				});
				await macTrigger.hover();
				await expect(tip).toBeVisible();
				await page.screenshot({
					path: join(shotDir, `state-tooltip-1440-${mode}-hover.png`),
					fullPage: false
				});
				await page.mouse.move(10, 10);
				await expect(tip).toBeHidden();
			}
		}
	});

	test('mobile 390px: opens clamped tooltip on tap without navigating and dismisses on outside tap', async ({
		page
	}) => {
		await signIn(page);
		await page.evaluate(() => {
			localStorage.setItem('repose-onboarding', JSON.stringify({ walkthrough: true, nudge: true }));
		});
		await interceptProjects(page);

		await page.setViewportSize({ width: 390, height: 844 });
		await page.goto('/projects?state=all');
		await expect(page.locator('.mlist li.mrow')).toHaveCount(5);

		// Inline prose must not appear inside .mrow-sub at rest.
		const subText = (await page.locator('.mlist .mrow-sub').allInnerTexts()).join('\n');
		expect(subText).not.toContain('unlock mac-mini');
		expect(subText).not.toContain('webhook URL');
		expect(subText).not.toContain('Parked:');

		const triggers = page.locator('.mlist [data-testid="mrow-state-note"]');
		await expect(triggers).toHaveCount(3);

		// Tapping the info icon opens the tooltip without navigating.
		const macTrigger = page.locator('.mlist').getByRole('button', {
			name: 'State details for macmem-u'
		});
		await macTrigger.click();
		await expect(page).toHaveURL(/\/projects\?state=all$/);

		const tip = page.getByTestId('state-note-tooltip');
		await expect(tip).toBeVisible();
		await expect(tip).toContainText('mac-mini');

		const tipBox = await tip.boundingBox();
		expect(tipBox).not.toBeNull();
		expect(tipBox!.x).toBeGreaterThanOrEqual(8);
		expect(tipBox!.x + tipBox!.width).toBeLessThanOrEqual(390 - 8);
		expect(tipBox!.y).toBeGreaterThanOrEqual(8);
		expect(tipBox!.y + tipBox!.height).toBeLessThanOrEqual(844 - 8);

		// Optional 1x mobile screenshot capture when STATE_TOOLTIP_SHOT_DIR is set.
		const shotDir = process.env.STATE_TOOLTIP_SHOT_DIR;
		if (shotDir) {
			mkdirSync(shotDir, { recursive: true });
			for (const mode of ['dark', 'light'] as const) {
				await setTheme(page, mode);
				await page.locator('h1').click();
				await expect(tip).toBeHidden();
				await page.screenshot({
					path: join(shotDir, `state-tooltip-390-${mode}-default.png`),
					fullPage: false
				});
				await macTrigger.click();
				await expect(tip).toBeVisible();
				await page.screenshot({
					path: join(shotDir, `state-tooltip-390-${mode}-open.png`),
					fullPage: false
				});
			}
		}

		// Clicking outside closes the tooltip.
		await page.locator('h1').click();
		await expect(tip).toBeHidden();
	});
});
