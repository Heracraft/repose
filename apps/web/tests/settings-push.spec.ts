// Browser notifications (DECISIONS I-1926): Settings → Notifications turns
// them on in this browser, lists the account's other browsers, and turns
// any of them off. Playwright's context cannot subscribe to a real push
// service (it is off the record), so the browser's PushManager is stood
// in for here; the real subscription and a push that arrives are proved
// against the api in the PR, with a persistent Chromium profile.
import { test, expect, type Page } from '@playwright/test';
import { apiURLFromEnv, signIn, cleanSlate } from './helpers';

cleanSlate();

/** A PushManager that hands out one fixed subscription, kept across reloads. */
async function standInPush(page: Page, permission: 'granted' | 'denied') {
	await page.addInitScript((permission) => {
		const KEY = 'test-push-sub';
		const make = (endpoint: string) => ({
			endpoint,
			options: { applicationServerKey: null },
			toJSON: () => ({ endpoint, keys: { p256dh: 'BPfake', auth: 'fakeauth' } }),
			unsubscribe: async () => {
				localStorage.removeItem(KEY);
				return true;
			}
		});
		Object.defineProperty(Notification, 'permission', {
			get: () => (permission === 'denied' ? 'denied' : 'default')
		});
		Notification.requestPermission = async () => permission as NotificationPermission;
		PushManager.prototype.getSubscription = async function () {
			const e = localStorage.getItem(KEY);
			return (e ? make(e) : null) as unknown as PushSubscription;
		};
		PushManager.prototype.subscribe = async function () {
			const e = 'https://push.example.test/' + Math.random().toString(36).slice(2);
			localStorage.setItem(KEY, e);
			return make(e) as unknown as PushSubscription;
		};
	}, permission);
}

/** The section at 1440 and 390 in both schemes, at 1x, with REPOSE_SHOTS_DIR set (CLAUDE.md "Judge visuals at real size"). */
async function shots(page: Page, name: string) {
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (!dir) return;
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			await page.locator('#browser').scrollIntoViewIfNeeded();
			await page.screenshot({ path: `${dir}/${name}-${width}-${scheme}.png` });
		}
	}
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.emulateMedia({ colorScheme: null });
}

async function removeAllDevices() {
	const me = await (
		await fetch(`${apiURLFromEnv()}/me`, { headers: { Authorization: 'Bearer playwright' } })
	).json();
	for (const d of me.notify?.push?.devices ?? []) {
		await fetch(`${apiURLFromEnv()}/me/push-subscriptions/${d.id}`, {
			method: 'DELETE',
			headers: { Authorization: 'Bearer playwright' }
		});
	}
}

test.beforeEach(async ({ page }) => {
	await removeAllDevices();
	await signIn(page);
});
test.afterAll(removeAllDevices);

test('browser notifications turn on here, reach the test, and turn off', async ({ page }) => {
	await standInPush(page, 'granted');
	await page.goto('/settings/notifications');
	await page.getByTestId('push-on').click();
	await expect(page.getByTestId('push-off-here')).toBeVisible();

	// After a reload the page finds this browser's row by its endpoint.
	await page.reload();
	await expect(page.getByTestId('push-off-here')).toBeVisible();
	await expect(page.getByTestId('push-device')).toHaveCount(0);
	await shots(page, 'push-here');

	const answer = page.waitForResponse((r) => r.url().endsWith('/me/notify-test'));
	await page.getByRole('button', { name: 'Send test' }).click();
	expect((await (await answer).json()).webpush).toBe('ok');
	await expect(page.getByTestId('test-report')).toBeVisible();

	await page.getByTestId('push-off-here').click();
	await expect(page.getByTestId('push-on')).toBeVisible();
});

test('another browser of the account is listed and can be turned off from here', async ({
	page
}) => {
	await standInPush(page, 'granted');
	const res = await fetch(`${apiURLFromEnv()}/me/push-subscriptions`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({
			endpoint: 'https://push.example.test/phone',
			keys: { p256dh: 'BPphone', auth: 'phoneauth' }
		})
	});
	expect(res.status).toBe(201);
	await page.goto('/settings/notifications');
	await expect(page.getByTestId('push-on')).toBeVisible();
	const row = page.getByTestId('push-device');
	await expect(row).toHaveCount(1);
	await shots(page, 'push-other');
	await row.getByRole('button').click();
	await expect(row).toHaveCount(0);
});

test('a browser that blocks notifications says where to allow them', async ({ page }) => {
	await standInPush(page, 'denied');
	await page.goto('/settings/notifications');
	await expect(page.getByTestId('push-blocked')).toBeVisible();
	await expect(page.getByTestId('push-on')).toHaveCount(0);
});
