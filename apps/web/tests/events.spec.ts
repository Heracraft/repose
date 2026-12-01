// A project's Events tab shows pages of 10, newest first, with Newest,
// Newer and Older, the position from the api's count, and a filter by
// kind; the page lives in the URL, so Back and a reload keep it
// (DECISIONS I-662, which replaced I-414's Show older; the tab is I-841).
import { test, expect, type Page } from '@playwright/test';
import {
	signIn,
	createProject,
	apiURLFromEnv,
	addEvents,
	addQuestion,
	cleanSlate
} from './helpers';

cleanSlate();

/**
 * The viewport at 1440 and 390 in both schemes, at 1x ("Judge visuals at
 * real size"). Written only with REPOSE_SHOTS_DIR set.
 */
/** The pager's position: page n of 3, whatever the words around the numbers. */
const pageOf = (n: number) => new RegExp(`\\b${n}\\D+3\\b`);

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

function eventsCard(page: Page) {
	const card = page.getByTestId('events-card');
	const top = card.getByRole('navigation', { name: 'Event pages' });
	return {
		card,
		pager: top,
		rows: card.getByTestId('event-row'),
		position: card.getByTestId('events-position'),
		newest: top.getByRole('button', { name: 'Newest' }),
		newer: top.getByRole('button', { name: 'Newer' }),
		older: top.getByRole('button', { name: 'Older' })
	};
}

test('pages of 10 with Older, Newer and Newest, kept in the URL', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'busy-app',
		remote_url: 'github.com/heracraft/busy-app'
	});
	// 25 events and the project's own two (created, running), the oldest.
	await addEvents(p.id, 25);
	await page.goto(`/projects/${p.id}/events`);
	const ev = eventsCard(page);
	await expect(ev.rows).toHaveCount(10);
	await expect(ev.pager).toBeVisible();
	await expect(ev.position).toHaveText(pageOf(1));
	await expect(ev.card.getByTestId('events-total')).toHaveText(/\b27\b/);
	await expect(ev.rows.first()).toContainText('e024');
	await expect(ev.rows.last()).toContainText('e015');
	await expect(ev.newer).toHaveAttribute('aria-disabled', 'true');

	await ev.older.click();
	await expect(ev.position).toHaveText(pageOf(2));
	await expect(ev.rows.first()).toContainText('e014');
	await ev.older.click();
	await expect(ev.position).toHaveText(pageOf(3));
	await expect(ev.rows.first()).toContainText('e004');
	await expect(ev.rows).toHaveCount(7);
	// The list takes focus, named for its page.
	await expect(page.getByRole('list', { name: 'Events, page 3' })).toBeFocused();

	await ev.newer.click();
	await expect(ev.position).toHaveText(pageOf(2));
	await expect(ev.rows.first()).toContainText('e014');
	// Newer goes by the after cursor.
	await expect(page).toHaveURL(/events_after=.*events_page=2/);
	await page.reload();
	await expect(ev.position).toHaveText(pageOf(2));
	await expect(ev.rows.first()).toContainText('e014');

	// Back steps to the page before.
	await ev.older.click();
	await expect(ev.position).toHaveText(pageOf(3));
	await page.goBack();
	await expect(ev.position).toHaveText(pageOf(2));

	await ev.newest.click();
	await expect(ev.position).toHaveText(pageOf(1));
	await expect(ev.rows.first()).toContainText('e024');
	await expect(page).not.toHaveURL(/events_/);
	await expect(page).toHaveURL(`/projects/${p.id}/events`);
});

test('the last page ends with the project created and has no Older', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'deep-app',
		remote_url: 'github.com/heracraft/deep-app'
	});
	await addEvents(p.id, 25);
	await page.goto(`/projects/${p.id}/events`);
	const ev = eventsCard(page);
	for (const n of [2, 3]) {
		await ev.older.click();
		await expect(ev.position).toHaveText(pageOf(n));
	}
	await expect(ev.rows).toHaveCount(7);
	await expect(ev.rows.last()).toHaveAttribute('data-kind', 'project.created');
	await expect(ev.older).toHaveAttribute('aria-disabled', 'true');
	// Newer from the last page goes by the after cursor.
	await ev.newer.click();
	await expect(ev.position).toHaveText(pageOf(2));
	await expect(page).toHaveURL(/events_after=/);
	await expect(ev.rows.first()).toContainText('e014');
});

test('the Errors filter shows only errors', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'mixed-app',
		remote_url: 'github.com/heracraft/mixed-app'
	});
	await addEvents(p.id, 30, {
		kinds: ['agent_message', 'error', 'completed'],
		agents: ['claude', 'codex'],
		summaries: ['working', 'tests failed', 'done']
	});
	await page.goto(`/projects/${p.id}/events`);
	const ev = eventsCard(page);
	await ev.card.getByRole('link', { name: 'Errors' }).click();
	await expect(ev.card.getByRole('link', { name: 'Errors' })).toHaveAttribute(
		'aria-current',
		'page'
	);
	await expect(page).toHaveURL(/events_kind=errors/);
	await expect(ev.rows).toHaveCount(10);
	for (const kind of await ev.rows.evaluateAll((els) => els.map((e) => e.dataset.kind))) {
		expect(kind).toBe('error');
	}
	// One page of errors: no pager, the count says it (I-680).
	await expect(ev.pager).toHaveCount(0);
	await expect(ev.card.getByTestId('events-total')).toHaveText(/\b10\b/);
});

// A stop that failed reaches the user by itself since `repose stop`
// returns early (I-710): it is an error, and the Errors filter finds it.
test('a failed stop is an error', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'stop-app',
		remote_url: 'github.com/heracraft/stop-app'
	});
	await addEvents(p.id, 4, {
		kinds: ['stop_failed', 'agent_message'],
		agents: ['', 'claude'],
		summaries: ['stopping stop-app failed: the host did not answer', 'working']
	});
	await page.goto(`/projects/${p.id}/events`);
	const ev = eventsCard(page);
	await ev.card.getByRole('link', { name: 'Errors' }).click();
	await expect(page).toHaveURL(/events_kind=errors/);
	await expect(ev.rows).toHaveCount(2);
	for (const kind of await ev.rows.evaluateAll((els) => els.map((e) => e.dataset.kind))) {
		expect(kind).toBe('stop_failed');
	}
	await expect(ev.rows.first()).toContainText('failed');
});

test('a project with few events has one page', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'calm-app',
		remote_url: 'github.com/heracraft/calm-app'
	});
	await addEvents(p.id, 5);
	await page.goto(`/projects/${p.id}/events`);
	const ev = eventsCard(page);
	await expect(ev.rows).toHaveCount(7);
	// One page has no pager; the count beside the title is enough (I-680).
	await expect(ev.card.getByTestId('events-total')).toHaveText(/\b7\b/);
	await expect(ev.pager).toHaveCount(0);
	await expect(ev.card.getByRole('group', { name: /end of list/ })).toHaveCount(0);
});

// The Overview paints its sections from one first load, so nothing lands
// above what is on screen later: the questions card used to mount a few
// hundred ms in and push the page down.
test('the project Overview holds still while it loads, at 390', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const p = await createProject(apiURLFromEnv(), {
		name: 'still-app',
		remote_url: 'github.com/heracraft/still-app'
	});
	await addEvents(p.id, 40);
	await addQuestion(p.id, { agent: 'claude', text: 'Ship it?', options: ['yes', 'no'] });
	await page.addInitScript(() => {
		(window as unknown as { __cls: number }).__cls = 0;
		new PerformanceObserver((list) => {
			for (const e of list.getEntries() as unknown as {
				value: number;
				hadRecentInput: boolean;
			}[]) {
				if (!e.hadRecentInput) (window as unknown as { __cls: number }).__cls += e.value;
			}
		}).observe({ type: 'layout-shift', buffered: true });
	});
	await page.goto(`/projects/${p.id}`);
	await expect(page.getByTestId('questions')).toBeVisible();
	await expect(page.getByTestId('latest-events').getByTestId('event-row')).toHaveCount(5);
	await page.waitForTimeout(1500);
	const cls = await page.evaluate(() => (window as unknown as { __cls: number }).__cls);
	expect(cls).toBeLessThanOrEqual(0.05);
});

// The same on the Events tab: the header and the tabs hold still while
// the page of events arrives under them.
test('the Events tab holds still while it loads, at 390', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const p = await createProject(apiURLFromEnv(), {
		name: 'still-events',
		remote_url: 'github.com/heracraft/still-events'
	});
	await addEvents(p.id, 40);
	await page.addInitScript(() => {
		(window as unknown as { __cls: number }).__cls = 0;
		new PerformanceObserver((list) => {
			for (const e of list.getEntries() as unknown as {
				value: number;
				hadRecentInput: boolean;
			}[]) {
				if (!e.hadRecentInput) (window as unknown as { __cls: number }).__cls += e.value;
			}
		}).observe({ type: 'layout-shift', buffered: true });
	});
	await page.goto(`/projects/${p.id}/events`);
	await expect(eventsCard(page).rows).toHaveCount(10);
	await page.waitForTimeout(1500);
	const cls = await page.evaluate(() => (window as unknown as { __cls: number }).__cls);
	expect(cls).toBeLessThanOrEqual(0.05);
});

// An error's banner on the Overview links to the Errors filter.
test('the last-error banner links to the errors on the Events tab', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'errors-link',
		remote_url: 'github.com/heracraft/errors-link'
	});
	await page.route(`**/v1/projects/${p.id}`, async (route) => {
		if (route.request().method() !== 'GET') return route.fallback();
		const res = await route.fetch();
		const json = await res.json();
		await route.fulfill({
			response: res,
			json: { ...json, state: 'error', last_error: 'boot_failed: the machine did not boot.' }
		});
	});
	// With nothing under Errors, the banner has no link to an empty list
	// (review-dash P1-2, I-1654).
	await page.goto(`/projects/${p.id}`);
	// The error the api gave, its code left out.
	await expect(page.getByTestId('last-error')).toContainText('did not boot');
	await expect(page.getByTestId('last-error')).not.toContainText('boot_failed');
	await expect(page.getByTestId('last-error-link')).toHaveCount(0);
	await addEvents(p.id, 1, { kinds: ['boot_failed'], summaries: ['the machine did not boot'] });
	await page.reload();
	await page.getByTestId('last-error').getByRole('link', { name: 'Errors' }).click();
	await expect(page).toHaveURL(`/projects/${p.id}/events?events_kind=errors`);
	await expect(
		page.getByTestId('events-card').getByRole('link', { name: 'Errors' })
	).toHaveAttribute('aria-current', 'page');
});

// The old project URLs with an events_* key land on the tab, keys kept
// (I-662 links in docs and bookmarks; lib/legacyUrls.ts).
test('an old events link lands on the Events tab at its page', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'old-link',
		remote_url: 'github.com/heracraft/old-link'
	});
	await addEvents(p.id, 25);
	await page.goto(`/projects/${p.id}?events_kind=errors`);
	await expect(page).toHaveURL(`/projects/${p.id}/events?events_kind=errors`);
	await expect(page.getByTestId('events-total')).toBeVisible();
});

// I-1280: a row whose notification went nowhere says why, and a row that
// reached a channel says nothing. This is the owner's "sometimes
// notifications don't come in at all": `delivered` held the answer and
// nothing a user reads showed it.
test('an event says why its notification went nowhere, and only then', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'hold-app',
		remote_url: 'github.com/heracraft/hold-app'
	});
	await addEvents(p.id, 1, {
		kinds: ['agent_done'],
		agents: ['claude'],
		summaries: ['Deployed, the URL is in the link.'],
		delivered: { gchat: 'held' }
	});
	await addEvents(p.id, 1, {
		kinds: ['needs_input'],
		agents: ['codex'],
		summaries: ['Drop the legacy table?'],
		delivered: { gchat: 'dropped: resolved' }
	});
	await addEvents(p.id, 1, {
		kinds: ['agent_message'],
		agents: ['claude'],
		summaries: ['Tests are green.'],
		delivered: { gchat: '2026-11-17T13:40:22Z' }
	});
	await page.goto(`/projects/${p.id}/events`);

	const row = (text: string) => page.getByTestId('event-row').filter({ hasText: text });
	// Held and dropped each say why, and not the same why.
	const held = row('Deployed, the URL is in the link.').getByTestId('event-unsent');
	const dropped = row('Drop the legacy table?').getByTestId('event-unsent');
	await expect(held).toBeVisible();
	await expect(dropped).toBeVisible();
	expect(await held.textContent()).not.toBe(await dropped.textContent());
	await expect(row('Tests are green.').getByTestId('event-unsent')).toHaveCount(0);
	// A machine's own event queues no delivery and says nothing either.
	await expect(
		page.getByTestId('event-row').filter({ hasText: 'created' }).getByTestId('event-unsent')
	).toHaveCount(0);
	await shots(page, 'events-unsent');
});

// rv-web P3-4 (I-1786): a message an agent sent through the relay says
// who it came from, with no opaque id and no name twice; the owner's own
// say says the owner.
test('a delivered message says who sent it', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'relay-events-app',
		remote_url: 'github.com/heracraft/relay-events-app'
	});
	await addEvents(p.id, 3, {
		kinds: ['agent_prompted'],
		agents: ['claude'],
		summaries: ['codex w2 (a1b2c3d4e)', 'claude claude (a1b2c3d4e)', 'heracraft']
	});
	await page.goto(`/projects/${p.id}/events`);
	const ev = eventsCard(page);
	const delivered = ev.card.locator('[data-kind="agent_prompted"]');
	await expect(delivered).toHaveCount(3);
	const text = (await delivered.allInnerTexts()).join('\n');
	expect(text).toContain('codex');
	expect(text).toContain('w2');
	expect(text).toContain('claude');
	expect(text).toContain('heracraft');
	expect(text).not.toContain('(a1b2c3d4e)');
	expect(text).not.toContain('claude claude');
});
