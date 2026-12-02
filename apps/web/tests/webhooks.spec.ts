// A webhook route that forwards to the app, on a project's Triggers tab
// (DECISIONS I-1110, I-1360, I-1906): the form's Then answer that
// forwards to the app, the row beside the triggers, and the route's own
// page with its URL, Copy, Rotate…, Edit, Remove… and its deliveries.
// I-1110 put these under Webhooks on Config; I-1360 moved them here,
// because a route and a webhook trigger are one door with two receivers.
//
// As in triggers.spec.ts, no sentence of the page's is asserted: roles
// and names, labels, test ids, state words and what the api holds.
import { test, expect, type Page } from '@playwright/test';
import {
	signIn,
	createProject,
	apiURLFromEnv,
	apiGet,
	apiPost,
	triggerChoice,
	triggerPage,
	fact,
	urlToken,
	cleanSlate
} from './helpers';

cleanSlate();

/** The viewport at 1440 and 390 in both schemes, as triggers.spec.ts shoots. */
async function shots(page: Page, name: string): Promise<void> {
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (!dir) return;
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			await page.screenshot({ path: `${dir}/${name}-${width}-${scheme}.png` });
		}
	}
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.emulateMedia({ colorScheme: null });
}

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

interface ApiRoute {
	name: string;
	port: number;
	path: string;
	url: string;
	trigger?: string;
}

const routes = (id: string) => apiGet<ApiRoute[]>(`/projects/${id}/webhooks`);

async function route(id: string, name: string): Promise<ApiRoute> {
	const r = (await routes(id)).find((x) => x.name === name);
	if (!r) throw new Error(`no route ${name}`);
	return r;
}

/** A route of the app's own, as `repose webhooks add NAME TARGET` makes it. */
async function forward(id: string, name: string, target: string): Promise<ApiRoute> {
	const res = await apiPost(`/projects/${id}/webhooks`, { name, target, allow_start: false });
	if (!res.ok) throw new Error(`forward ${name}: ${res.status}`);
	return (await res.json()) as ApiRoute;
}

const listURL = (id: string) => new RegExp(`/projects/${id}/triggers$`);
const pageURL = (id: string, name: string) => new RegExp(`/projects/${id}/triggers/${name}$`);

test('Config has no Webhooks section; the Triggers tab makes a forwarding route and opens its page', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'hooks-app',
		remote_url: 'github.com/heracraft/hooks-app'
	});
	await page.goto(`/projects/${p.id}/config`);
	await expect(page.getByRole('heading', { name: 'Webhooks' })).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Add route' })).toHaveCount(0);

	await page.goto(`/projects/${p.id}/triggers`);
	const section = page.locator('#triggers');
	await section.getByRole('button', { name: 'Add trigger' }).click();
	const form = section.getByTestId('trigger-form');
	await form.getByLabel('Name', { exact: true }).fill('stripe');
	await triggerChoice(form, 'then', 'forward').check();
	// The agent's half of the form goes away: no prompt, no options.
	await expect(form.getByLabel('Prompt', { exact: true })).toHaveCount(0);
	await expect(form.getByRole('button', { name: 'More options' })).toHaveCount(0);
	await form.locator('#trigger-target').fill('3000/api/webhooks/stripe');
	await shots(page, 'triggers-forward-form');
	await form.getByRole('button', { name: 'Add trigger' }).click();

	await expect(page).toHaveURL(pageURL(p.id, 'stripe'));
	await expect(triggerPage(page)).toContainText(':3000/api/webhooks/stripe');
	// The api holds a route with no trigger, as `repose webhooks add` makes.
	const all = await routes(p.id);
	expect(all.map((r) => [r.name, r.port, r.path, r.trigger])).toEqual([
		['stripe', 3000, '/api/webhooks/stripe', undefined]
	]);
	expect(await apiGet<unknown[]>(`/projects/${p.id}/triggers`)).toEqual([]);
});

test('a bad name or target is refused in the form, before anything is sent', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'hooks-bad-app',
		remote_url: 'github.com/heracraft/hooks-bad-app'
	});
	await page.goto(`/projects/${p.id}/triggers`);
	const section = page.locator('#triggers');
	await section.getByRole('button', { name: 'Add trigger' }).click();
	const form = section.getByTestId('trigger-form');
	const sent: string[] = [];
	page.on('request', (r) => {
		if (r.method() !== 'GET' && r.url().includes('/webhooks')) sent.push(r.url());
	});
	await triggerChoice(form, 'then', 'forward').check();
	await form.getByLabel('Name', { exact: true }).fill('Stripe');
	await form.locator('#trigger-target').fill('3000');
	await form.getByRole('button', { name: 'Add trigger' }).click();
	await expect(form.getByTestId('trigger-form-error')).toBeVisible();

	await form.getByLabel('Name', { exact: true }).fill('ok');
	await form.locator('#trigger-target').fill('nope');
	await form.getByRole('button', { name: 'Add trigger' }).click();
	await expect(form.getByTestId('trigger-form-error')).toBeVisible();
	expect(sent).toEqual([]);
});

test('a forwarding route’s page: its URL with the token hidden, Copy, Rotate… and its deliveries', async ({
	page,
	context
}) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	const p = await createProject(apiURLFromEnv(), {
		name: 'hooks-page',
		remote_url: 'github.com/heracraft/hooks-page'
	});
	const made = await forward(p.id, 'stripe', '4242');
	// 22 deliveries, the newest a 502: the page lists the last 20, as
	// `repose webhooks url --json` does (ENG-56).
	const admin = process.env.FAKEAPI_ADMIN_URL!;
	await fetch(`${admin}/webhook-deliveries`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({
			project_id: p.id,
			name: 'stripe',
			deliveries: Array.from({ length: 22 }, (_, i) => ({
				status: i === 21 ? 502 : 200,
				outcome: i === 21 ? 'upstream_error' : 'delivered',
				minutes_ago: 60 - i
			}))
		})
	});
	await page.goto(`/projects/${p.id}/triggers`);
	await page.locator('#triggers').getByRole('link', { name: 'stripe', exact: true }).click();
	await expect(page).toHaveURL(pageURL(p.id, 'stripe'));
	const detail = triggerPage(page);
	await expect(detail.getByRole('heading', { name: 'stripe', exact: true })).toBeVisible();
	// A provider delivers or it does not: no Start a run, no test event of
	// the agent's, no Pause.
	for (const name of ['Start a run', 'Send test event', 'Pause']) {
		await expect(detail.getByRole('button', { name, exact: true })).toHaveCount(0);
	}
	await expect(detail).toContainText(':4242/');

	// The URL says which URL it is, and never shows its token; Copy takes
	// the real one.
	const token = urlToken(made.url);
	await expect(fact(detail, 'URL')).toContainText(
		made.url.slice(0, made.url.length - token.length)
	);
	expect(await page.content()).not.toContain(token);
	await fact(detail, 'URL').getByRole('button', { name: /^Copy/ }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(made.url);

	// The last delivery, and the last 20, newest first.
	await expect(fact(detail, 'Last delivery')).toContainText('502');
	const deliveries = page.getByRole('region', { name: 'Deliveries' }).getByTestId('deliveries');
	await expect(deliveries.locator('tbody tr')).toHaveCount(20);
	await expect(deliveries.locator('tbody tr').first()).toContainText('502');
	await expect(deliveries.locator('tbody tr').first()).toContainText('upstream_error');
	await shots(page, 'forward-page');

	// Rotate… asks first, and says what the old URL answers.
	await detail.getByRole('button', { name: 'Rotate…' }).click();
	const confirm = detail.getByTestId('confirm-rotate');
	await expect(confirm).toContainText('410');
	await shots(page, 'forward-rotate');
	await confirm.getByRole('button', { name: 'Keep' }).click();
	await expect(confirm).toHaveCount(0);
	expect((await route(p.id, 'stripe')).url).toBe(made.url);

	// Rotate makes a new token and puts the new URL on the clipboard;
	// neither token is ever in the page.
	await detail.getByRole('button', { name: 'Rotate…' }).click();
	await confirm.getByRole('button', { name: 'Rotate', exact: true }).click();
	await expect(confirm).toHaveCount(0);
	const rotated = (await route(p.id, 'stripe')).url;
	expect(rotated).not.toBe(made.url);
	await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(rotated);
	const html = await page.content();
	expect(html).not.toContain(token);
	expect(html).not.toContain(urlToken(rotated));
});

test('Edit changes a forwarding route’s target and keeps its URL; Remove asks, then goes back to the list', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'hooks-edit',
		remote_url: 'github.com/heracraft/hooks-edit'
	});
	const made = await forward(p.id, 'github', '3000');
	await page.goto(`/projects/${p.id}/triggers/github`);
	const detail = triggerPage(page);

	// Edit opens on the target, without the name or the door, and the
	// token is kept, so the URL in a provider's dashboard goes on working.
	await detail.getByRole('button', { name: 'Edit', exact: true }).click();
	const form = detail.getByTestId('trigger-form');
	await expect(form.getByLabel('Name', { exact: true })).toHaveCount(0);
	await expect(triggerChoice(form, 'then', 'forward')).toHaveCount(0);
	await expect(form.locator('#trigger-target')).toHaveValue('3000');
	await shots(page, 'forward-edit');
	await form.locator('#trigger-target').fill('3000/api/webhooks/github');
	await form.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(form).toHaveCount(0);
	await expect(detail).toContainText(':3000/api/webhooks/github');
	const r = await route(p.id, 'github');
	expect([r.port, r.path, r.url]).toEqual([3000, '/api/webhooks/github', made.url]);

	// Remove asks first, and says what the URL answers after.
	await detail.getByRole('button', { name: 'Remove…' }).click();
	const confirm = detail.getByTestId('confirm-remove');
	await expect(confirm).toContainText('410');
	await confirm.getByRole('button', { name: 'Remove', exact: true }).click();
	await expect(page).toHaveURL(listURL(p.id));
	await expect(page.locator('#triggers').locator('.hk-empty-title')).toBeVisible();
	expect(await routes(p.id)).toEqual([]);
});

test('a trigger and a forwarding route share the list, and each row opens its own page', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'hooks-mixed-app',
		remote_url: 'github.com/heracraft/hooks-mixed-app'
	});
	const res = await apiPost(`/projects/${p.id}/triggers`, {
		name: 'apply',
		kind: 'route',
		route: 'apply'
	});
	expect(res.ok).toBe(true);
	await forward(p.id, 'stripe', '3000/api/webhooks/stripe');
	await page.goto(`/projects/${p.id}/triggers`);
	const section = page.locator('#triggers');
	// The route a trigger owns is the trigger's row, not a second one.
	await expect(section.locator('tbody tr')).toHaveCount(2);
	await expect(section.getByRole('link', { name: 'apply', exact: true })).toHaveCount(1);
	await expect(section.getByRole('link', { name: 'stripe', exact: true })).toHaveCount(1);
	// A forwarding route has no pause, so it reads Active.
	await expect(
		section.getByTestId('trigger-row-stripe').getByRole('cell', { name: 'Active', exact: true })
	).toBeVisible();
	await shots(page, 'triggers-mixed');

	// The route's page lists deliveries; the trigger's lists runs.
	await section.getByRole('link', { name: 'stripe', exact: true }).click();
	await expect(page).toHaveURL(pageURL(p.id, 'stripe'));
	await expect(page.getByRole('region', { name: 'Deliveries' })).toBeVisible();
	await expect(page.getByRole('region', { name: 'Runs' })).toHaveCount(0);
	await triggerPage(page).getByRole('link', { name: 'Triggers' }).click();
	await section.getByRole('link', { name: 'apply', exact: true }).click();
	await expect(page).toHaveURL(pageURL(p.id, 'apply'));
	await expect(page.getByRole('region', { name: 'Runs' })).toBeVisible();
	await expect(page.getByRole('region', { name: 'Deliveries' })).toHaveCount(0);
});
