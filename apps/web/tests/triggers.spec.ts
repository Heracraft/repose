// A project's Triggers tab and a trigger's own page (DECISIONS
// I-1248..I-1262, I-1266, I-1360, I-1896, I-1898, I-1906). The list is
// for reading, and a row is one link to the trigger's page; the page is
// for acting: Run now or Send test event, Pause and Resume, Edit and
// Remove, the URL drawn with its token hidden, and the runs with the
// event each carried. The form that makes a trigger writes its prompt
// into the machine (I-1266). A webhook route that forwards to the app is
// a row here too (webhooks.spec.ts).
//
// Controls are found by role and name, fields by label, choices by the
// api's value; what is asserted is state words, test ids and what the api
// holds. No sentence of the page's is (tests-never-pin-copy).
import { test, expect, type Locator, type Page } from '@playwright/test';
import {
	signIn,
	createProject,
	apiURLFromEnv,
	apiGet,
	apiPost,
	addTriggerRun,
	triggerPrompt,
	triggerChoice,
	triggerPage,
	fact,
	urlToken,
	stopProject,
	cleanSlate
} from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

/**
 * The viewport at 1440 and 390 in both schemes, at 1x, for the review
 * CLAUDE.md asks for ("Judge visuals at real size"). Written only with
 * REPOSE_SHOTS_DIR set, as browser-view.spec.ts does.
 */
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

/** Data the tests supply: what an agent said, a prompt, an agent's link. */
const SUMMARY = 'Applied to Senior Go at Intel';
const PROMPT = 'Apply to the job in the event if it fits';
const LINK = 'https://jobs.example.com/a/1829';

interface ApiTrigger {
	name: string;
	kind: string;
	enabled: boolean;
	spec?: string;
	zone?: string;
	timeout_s: number;
	dedupe?: string;
	allow_start: boolean;
	stop_after: boolean;
	prompt_path: string;
	route?: { name: string; url: string };
}

interface ApiRun {
	run_id: string;
	source: string;
	state: string;
	replay_of?: string;
}

const triggers = (id: string) => apiGet<ApiTrigger[]>(`/projects/${id}/triggers`);
const runs = (id: string, name: string) =>
	apiGet<ApiRun[]>(`/projects/${id}/trigger-runs?trigger=${name}`);

async function trigger(id: string, name: string): Promise<ApiTrigger> {
	const t = (await triggers(id)).find((x) => x.name === name);
	if (!t) throw new Error(`no trigger ${name}`);
	return t;
}

/** The list's own path, or a trigger's page, as a URL to wait for. */
const listURL = (id: string) => new RegExp(`/projects/${id}/triggers$`);
const pageURL = (id: string, name: string) => new RegExp(`/projects/${id}/triggers/${name}$`);

/**
 * A project with a webhook trigger and two schedules, one paused. The
 * webhook's event came twice: the first delivery ran in a window, and the
 * second was skipped as a duplicate of it (I-1898).
 */
async function seeded(name: string) {
	const p = await createProject(apiURLFromEnv(), {
		name,
		remote_url: `github.com/heracraft/${name}`
	});
	const make = async (body: Record<string, unknown>) => {
		const res = await apiPost(`/projects/${p.id}/triggers`, body);
		if (!res.ok) throw new Error(`seed ${JSON.stringify(body)}: ${res.status}`);
	};
	// `--route recruiting`: the CLI can name a trigger's route by hand.
	await make({ name: 'apply', kind: 'route', route: 'recruiting', dedupe: 'header:X-Request-Id' });
	await make({ name: 'triage', kind: 'schedule', spec: 'weekdays 07:00', zone: 'Europe/Berlin' });
	await make({ name: 'sweep', kind: 'schedule', spec: 'daily 03:00', zone: 'Europe/Berlin' });
	await make({ name: 'sweep', enabled: false });
	const first = await addTriggerRun({
		project_id: p.id,
		trigger: 'apply',
		state: 'done',
		summary: SUMMARY,
		source: 'route',
		window: 't-apply',
		payload_bytes: 412,
		dedupe_key: 'evt-1',
		ago_minutes: 14,
		took_seconds: 112,
		link_url: LINK,
		link_label: 'The application'
	});
	const dup = await addTriggerRun({
		project_id: p.id,
		trigger: 'apply',
		state: 'skipped',
		reason: 'duplicate',
		source: 'route',
		dedupe_key: 'evt-1',
		duplicate_of: first,
		ago_minutes: 9
	});
	await addTriggerRun({
		project_id: p.id,
		trigger: 'triage',
		state: 'done',
		source: 'clock',
		ago_minutes: 420,
		took_seconds: 251
	});
	await addTriggerRun({
		project_id: p.id,
		trigger: 'sweep',
		state: 'failed',
		reason: 'not_logged_in',
		source: 'clock',
		ago_minutes: 180,
		took_seconds: 14
	});
	return { ...p, first, dup };
}

/** Opens the add form on a project's Triggers tab. */
async function addForm(page: Page, projectId: string): Promise<Locator> {
	await page.goto(`/projects/${projectId}/triggers`);
	await page.locator('#triggers').getByRole('button', { name: 'Add trigger' }).click();
	return page.locator('#triggers').getByTestId('trigger-form');
}

test('a project with no triggers offers to make one', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'trig-empty',
		remote_url: 'github.com/heracraft/trig-empty'
	});
	await page.goto(`/projects/${p.id}/triggers`);
	const section = page.locator('#triggers');
	await expect(section.getByRole('heading', { name: 'Triggers', exact: true })).toBeVisible();
	await expect(section.locator('.hk-empty-title')).toBeVisible();
	// I-1266: the tab makes a trigger, so the empty state does not send
	// the reader to a terminal.
	await expect(section.getByRole('button', { name: 'Add trigger' })).toBeVisible();
	await expect(section).not.toContainText('repose triggers add');
	await shots(page, 'triggers-empty');
});

test('the list says what fires each trigger, its status, its last run and its next', async ({
	page
}) => {
	const p = await seeded('trig-list');
	await page.goto(`/projects/${p.id}/triggers`);
	const section = page.locator('#triggers');
	const row = (name: string) => section.getByTestId(`trigger-row-${name}`);
	await expect(section.locator('tbody tr')).toHaveCount(3);
	// A row is read, not acted on: its one link is its name, and it has no
	// buttons (I-1906).
	for (const name of ['apply', 'triage', 'sweep']) {
		await expect(row(name).getByRole('link')).toHaveCount(1);
		await expect(row(name).getByRole('link', { name, exact: true })).toBeVisible();
		await expect(row(name).getByRole('button')).toHaveCount(0);
	}
	// A schedule fires on its spec; its next run is read in the
	// trigger's own zone, where 07:00 is 07:00 (I-1252).
	await expect(row('triage').getByRole('cell', { name: /^weekdays 07:00/ })).toBeVisible();
	await expect(row('triage').getByRole('cell', { name: /^07:00 / })).toBeVisible();
	// Status is a state word, the one every surface prints.
	await expect(row('apply').getByRole('cell', { name: 'Active', exact: true })).toBeVisible();
	await expect(row('sweep').getByRole('cell', { name: 'Paused', exact: true })).toBeVisible();
	// The last run, as its state.
	await expect(row('apply').getByRole('cell', { name: /^Skipped/ })).toBeVisible();
	await expect(row('triage').getByRole('cell', { name: /^Done/ })).toBeVisible();
	await expect(row('sweep').getByRole('cell', { name: /^Failed/ })).toBeVisible();
	await shots(page, 'triggers-list');

	// At phone width the columns fold under the name: a list of names
	// alone says neither what fires each nor which one is paused.
	await page.setViewportSize({ width: 390, height: 844 });
	const nameCell = (name: string) => row(name).getByRole('cell').first();
	await expect(nameCell('triage')).toContainText('weekdays 07:00', { useInnerText: true });
	await expect(nameCell('sweep')).toContainText('Paused', { useInnerText: true });
	await page.setViewportSize({ width: 1280, height: 720 });

	// The whole row is the link: the hand anywhere on a row opens that
	// row's page. A middle row, so a link that covered the table and not
	// its row would open the last one.
	const done = row('triage').getByRole('cell', { name: /^Done/ });
	const b = (await done.boundingBox())!;
	await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
	await expect(page).toHaveURL(pageURL(p.id, 'triage'));
	await expect(
		triggerPage(page).getByRole('heading', { name: 'triage', exact: true })
	).toBeVisible();
	await triggerPage(page).getByRole('link', { name: 'Triggers' }).click();
	await expect(page).toHaveURL(listURL(p.id));
	await row('sweep').getByRole('link').click();
	await expect(page).toHaveURL(pageURL(p.id, 'sweep'));
});

test('a webhook trigger’s page draws its URL with the token hidden, and Copy takes the real one', async ({
	page,
	context
}) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	const p = await seeded('trig-url');
	const url = (await trigger(p.id, 'apply')).route!.url;
	const token = urlToken(url);
	await page.goto(`/projects/${p.id}/triggers/apply`);
	const detail = triggerPage(page);
	await expect(detail.getByRole('heading', { name: 'apply', exact: true })).toBeVisible();
	await expect(detail.getByTestId('trigger-status')).toHaveText('Active');
	// The URL says which URL it is; its token, the only secret in it, is
	// never in the page (I-1906).
	await expect(fact(detail, 'URL')).toContainText(url.slice(0, url.length - token.length));
	expect(await page.content()).not.toContain(token);
	await fact(detail, 'URL').getByRole('button', { name: /^Copy/ }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(url);
	// Test it is a curl to the real URL with the test event.
	await fact(detail, 'Test it').getByRole('button', { name: /^Copy/ }).click();
	const curl = await page.evaluate(() => navigator.clipboard.readText());
	expect(curl).toContain(url);
	expect(curl).toContain('{"test": true}');
	expect(await page.content()).not.toContain(token);
	// What the agent gets beside the prompt (I-1896); triggers.test.ts
	// holds what it names.
	await expect(detail.getByTestId('event-note')).toBeVisible();
	// A webhook trigger has no Run now: a run with no event was the run
	// nobody could make sense of. It has Send test event.
	await expect(detail.getByRole('button', { name: 'Run now' })).toHaveCount(0);
	await expect(detail.getByRole('button', { name: 'Send test event' })).toBeVisible();
	await shots(page, 'trigger-page-webhook');
});

test('Send test event posts {"test": true} to the trigger’s own URL, once', async ({ page }) => {
	const p = await seeded('trig-send');
	const url = (await trigger(p.id, 'apply')).route!.url;
	// The browser posts to the door a provider uses (I-1906): the api
	// never carries an event's bytes (I-1248). The door is the edge's, so
	// the test answers for it.
	const posts: { method: string; url: string; body: string | null }[] = [];
	await page.route('https://hooks.repose.test/**', async (route) => {
		const r = route.request();
		posts.push({ method: r.method(), url: r.url(), body: r.postData() });
		await route.fulfill({ status: 202, body: '' });
	});
	await page.goto(`/projects/${p.id}/triggers/apply`);
	const send = triggerPage(page).getByRole('button', { name: 'Send test event' });
	await send.click();
	await expect.poll(() => posts.length).toBe(1);
	await expect(send).toBeEnabled();
	expect(posts).toHaveLength(1);
	expect([posts[0].method, posts[0].url]).toEqual(['POST', url]);
	expect(JSON.parse(posts[0].body ?? '')).toEqual({ test: true });
});

test('Pause shows what paused means, the list says Paused, and Resume undoes it', async ({
	page
}) => {
	const p = await seeded('trig-pause');
	await page.goto(`/projects/${p.id}/triggers/apply`);
	const detail = triggerPage(page);
	const status = detail.getByTestId('trigger-status');
	await expect(status).toHaveText('Active');
	await expect(detail.getByTestId('trigger-paused')).toHaveCount(0);

	await detail.getByRole('button', { name: 'Pause', exact: true }).click();
	await expect(status).toHaveText('Paused');
	// A paused trigger says what paused means for it, in a banner.
	await expect(detail.getByTestId('trigger-paused')).toBeVisible();
	await expect(detail.getByTestId('trigger-paused')).toHaveRole('status');
	await expect(detail.getByRole('button', { name: 'Pause', exact: true })).toHaveCount(0);
	expect((await trigger(p.id, 'apply')).enabled).toBe(false);
	await shots(page, 'trigger-paused');

	await detail.getByRole('link', { name: 'Triggers' }).click();
	await expect(page).toHaveURL(listURL(p.id));
	const row = page.locator('#triggers').getByTestId('trigger-row-apply');
	await expect(row.getByRole('cell', { name: 'Paused', exact: true })).toBeVisible();

	await row.getByRole('link').click();
	await detail.getByRole('button', { name: 'Resume', exact: true }).click();
	await expect(status).toHaveText('Active');
	await expect(detail.getByTestId('trigger-paused')).toHaveCount(0);
	expect((await trigger(p.id, 'apply')).enabled).toBe(true);
});

test('a run’s Details show its event’s files, its window and the command that attaches to it', async ({
	page,
	context
}) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	const p = await seeded('trig-details');
	await page.goto(`/projects/${p.id}/triggers/apply`);
	await expect(page.getByRole('region', { name: 'Runs' })).toBeVisible();
	const row = page.locator(`#run-${p.first}`);
	// The agent's own words, and the door the run came in by.
	await expect(row).toContainText(SUMMARY);
	await expect(row.getByRole('cell', { name: 'Webhook', exact: true })).toBeVisible();

	await row.getByRole('button', { name: 'Details' }).click();
	await expect(row.locator(`[aria-controls="run-detail-${p.first}"]`)).toHaveAttribute(
		'aria-expanded',
		'true'
	);
	const details = page.locator(`#run-detail-${p.first}`);
	// The event's two files in the machine, under this run's id.
	await expect(fact(details, 'Files')).toContainText(`/runs/${p.first}/payload`);
	await expect(fact(details, 'Files')).toContainText(`/runs/${p.first}/headers.json`);
	// The window it ran in, and the command that reaches it.
	const attach = `repose attach ${p.slug} -w t-apply`;
	await expect(fact(details, 'Window')).toContainText(attach);
	await fact(details, 'Window').getByRole('button', { name: /^Copy/ }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(attach);
	// The agent's link, with its host in its name (I-931).
	await expect(details.getByRole('link', { name: /jobs\.example\.com/ })).toHaveAttribute(
		'href',
		LINK
	);
	await expect(details).toContainText(p.first);
	await shots(page, 'trigger-run-details');
});

test('a duplicate names the run it repeats, and Run again replays that run’s event', async ({
	page
}) => {
	const p = await seeded('trig-dup');
	await page.goto(`/projects/${p.id}/triggers/apply`);
	const dup = page.locator(`#run-${p.dup}`);
	await expect(dup.getByRole('cell', { name: /^Skipped/ })).toBeVisible();
	await dup.getByRole('button', { name: 'Details' }).click();
	const dupDetails = page.locator(`#run-detail-${p.dup}`);
	// Its event is the first run's: the files are under that run's id,
	// and the key it matched on is the event's own.
	await expect(fact(dupDetails, 'Files')).toContainText(`/runs/${p.first}/payload`);
	await expect(fact(dupDetails, 'Event')).toContainText('evt-1');
	await shots(page, 'trigger-duplicate');
	// The run it repeats is a link, and it opens that run.
	await fact(dupDetails, 'Event').locator('.linkbtn').click();
	await expect(page.locator(`#run-detail-${p.first}`)).toBeVisible();
	await expect(dupDetails).toHaveCount(0);

	// Run again with this event fires with payload_run = duplicate_of,
	// which dedupe never refuses (I-1898); the fake names it as replay_of.
	await dup.getByRole('button', { name: 'Details' }).click();
	await dupDetails.getByRole('button', { name: /^Run again/ }).click();
	await expect.poll(async () => (await runs(p.id, 'apply'))[0].replay_of).toBe(p.first);
	const [replay] = await runs(p.id, 'apply');
	expect(replay.source).toBe('hand');
	// The new run is the one in view: started by Run again, open on its
	// details, which link to the run whose event it carried.
	const row = page.locator(`#run-${replay.run_id}`);
	await expect(row.getByRole('cell', { name: 'Run again', exact: true })).toBeVisible();
	const details = page.locator(`#run-detail-${replay.run_id}`);
	await expect(details).toBeVisible();
	await details.locator('.linkbtn').click();
	await expect(page.locator(`#run-detail-${p.first}`)).toBeVisible();
});

test('Run now on a schedule starts a run by hand, and Stop stays available', async ({ page }) => {
	const p = await seeded('trig-run');
	await page.goto(`/projects/${p.id}/triggers/triage`);
	const detail = triggerPage(page);
	await expect(detail.getByRole('button', { name: 'Send test event' })).toHaveCount(0);
	await detail.getByRole('button', { name: 'Run now' }).click();
	await expect.poll(async () => (await runs(p.id, 'triage')).length).toBe(2);
	const [run] = await runs(p.id, 'triage');
	expect([run.source, run.state]).toEqual(['hand', 'queued']);
	// The machine has not been asked for it yet (I-1162's hand-off), and
	// it opens on its details, so the run just made is the one in view.
	const row = page.locator(`#run-${run.run_id}`);
	await expect(row.getByRole('cell', { name: /^Starting/ })).toBeVisible();
	await expect(row.getByRole('cell', { name: 'By hand', exact: true })).toBeVisible();
	await expect(page.locator(`#run-detail-${run.run_id}`)).toBeVisible();
	// A fire is not an op: Stop stays available while it runs (I-1258).
	await expect(page.getByRole('button', { name: /^Stop/ })).toBeEnabled();
	await shots(page, 'trigger-page-schedule');
});

test('Remove asks first, then goes back to the list without it', async ({ page }) => {
	const p = await seeded('trig-rm');
	await page.goto(`/projects/${p.id}/triggers/sweep`);
	const detail = triggerPage(page);
	await expect(detail.getByTestId('trigger-paused')).toBeVisible();
	await detail.getByRole('button', { name: 'Remove…' }).click();
	const confirm = detail.getByTestId('confirm-remove');
	await expect(confirm).toBeVisible();
	await shots(page, 'trigger-remove');
	await confirm.getByRole('button', { name: 'Keep' }).click();
	await expect(confirm).toHaveCount(0);

	await detail.getByRole('button', { name: 'Remove…' }).click();
	await confirm.getByRole('button', { name: 'Remove', exact: true }).click();
	await expect(page).toHaveURL(listURL(p.id));
	const section = page.locator('#triggers');
	await expect(section.getByTestId('trigger-row-triage')).toBeVisible();
	await expect(section.getByTestId('trigger-row-sweep')).toHaveCount(0);
	expect((await triggers(p.id)).map((t) => t.name).sort()).toEqual(['apply', 'triage']);
});

test('Edit opens on what the trigger is, without its name or door, and saves', async ({ page }) => {
	const p = await seeded('trig-edit');
	await page.goto(`/projects/${p.id}/triggers/triage`);
	const detail = triggerPage(page);
	await detail.getByRole('button', { name: 'Edit', exact: true }).click();
	const form = detail.getByTestId('trigger-form');
	// The schedule opens in the fields that made it, not as raw text.
	await expect(form.getByLabel('When', { exact: true })).toHaveValue('weekdays');
	await expect(form.getByLabel('At', { exact: true })).toHaveValue('07:00');
	await expect(form.getByLabel('Time zone', { exact: true })).toHaveValue('Europe/Berlin');
	// The name and the door do not change, so Edit shows neither.
	await expect(form.getByLabel('Name', { exact: true })).toHaveCount(0);
	await expect(triggerChoice(form, 'kind', 'route')).toHaveCount(0);
	await shots(page, 'trigger-edit');

	await form.getByLabel('At', { exact: true }).fill('08:30');
	await form.getByRole('button', { name: 'More options' }).click();
	await form.getByLabel(/^Time limit/).fill('30');
	await form.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(form).toHaveCount(0);
	await expect(detail).toContainText('weekdays 08:30');
	const t = await trigger(p.id, 'triage');
	expect([t.spec, t.zone, t.timeout_s]).toEqual(['weekdays 08:30', 'Europe/Berlin', 1800]);
});

test('the form makes a webhook trigger: the prompt reaches the machine and the browser goes to its page', async ({
	page,
	context
}) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	const p = await createProject(apiURLFromEnv(), {
		name: 'trig-new-route',
		remote_url: 'github.com/heracraft/trig-new-route'
	});
	const form = await addForm(page, p.id);
	await form.getByLabel('Name', { exact: true }).fill('apply');
	// A webhook that starts an agent is what the form opens on (I-1360).
	await expect(triggerChoice(form, 'kind', 'route')).toBeChecked();
	await expect(triggerChoice(form, 'then', 'agent')).toBeChecked();
	await form.getByLabel('Prompt', { exact: true }).fill(PROMPT);
	await shots(page, 'triggers-form');
	await form.getByRole('button', { name: 'More options' }).click();
	await expect(form.getByTestId('trigger-more')).toBeVisible();
	await shots(page, 'triggers-form-more');
	await form.getByRole('button', { name: 'Add trigger' }).click();

	await expect(page).toHaveURL(pageURL(p.id, 'apply'));
	const detail = triggerPage(page);
	await expect(detail.getByRole('heading', { name: 'apply', exact: true })).toBeVisible();
	// The route is named after the trigger, so `repose webhooks` and this
	// tab say the same name.
	const routes = await apiGet<{ name: string; trigger?: string; url: string }[]>(
		`/projects/${p.id}/webhooks`
	);
	expect(routes.map((r) => [r.name, r.trigger])).toEqual([['apply', 'apply']]);
	// The prompt reached the machine and the api kept none of it: the row
	// holds a path, and no page draws the text (I-1266).
	expect(await triggerPrompt(p.id, 'apply')).toBe(PROMPT);
	const rows = await triggers(p.id);
	expect(rows[0].prompt_path).toBe('.repose/triggers/apply.md');
	expect(JSON.stringify(rows)).not.toContain(PROMPT);
	// Its URL is drawn with the token hidden, and Copy takes the real one.
	await expect(fact(detail, 'URL')).toBeVisible();
	const html = await page.content();
	expect(html).not.toContain(PROMPT);
	expect(html).not.toContain(urlToken(routes[0].url));
	await fact(detail, 'URL').getByRole('button', { name: /^Copy/ }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(routes[0].url);
	await shots(page, 'triggers-new-route');
});

test('the form builds a schedule from the six shapes and shows the spec and zone before it is made', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'trig-new-sched',
		remote_url: 'github.com/heracraft/trig-new-sched'
	});
	const form = await addForm(page, p.id);
	await form.getByLabel('Name', { exact: true }).fill('triage');
	await triggerChoice(form, 'kind', 'schedule').check();
	const when = form.getByLabel('When', { exact: true });
	await when.selectOption('daily');
	await form.getByLabel('At', { exact: true }).fill('07:00');
	await form.getByLabel('Time zone', { exact: true }).fill('Europe/Berlin');
	// The spec and its zone are shown before it is made, because 07:00
	// means nothing without the zone it is read in (I-1252).
	const spec = form.getByTestId('trigger-spec');
	const shapes: [string, () => Promise<unknown>, string][] = [
		['every', () => form.getByLabel('Minutes apart', { exact: true }).fill('30'), 'every 30m'],
		['daily', async () => {}, 'daily 07:00'],
		['weekdays', async () => {}, 'weekdays 07:00'],
		['weekends', async () => {}, 'weekends 07:00'],
		[
			'days',
			() => form.getByRole('checkbox', { name: 'wed', exact: true }).check(),
			'mon,wed 07:00'
		],
		['monthly', () => form.locator('#trigger-day').fill('15'), 'monthly 15 07:00']
	];
	for (const [shape, fill, text] of shapes) {
		await when.selectOption(shape);
		await fill();
		await expect(spec, shape).toContainText(text);
		await expect(spec, shape).toContainText('Europe/Berlin');
	}
	await when.selectOption('weekdays');
	await form.getByLabel('Prompt', { exact: true }).fill(PROMPT);
	await form.getByRole('button', { name: 'Add trigger' }).click();

	await expect(page).toHaveURL(pageURL(p.id, 'triage'));
	const t = await trigger(p.id, 'triage');
	expect([t.kind, t.spec, t.zone]).toEqual(['schedule', 'weekdays 07:00', 'Europe/Berlin']);
	expect(await triggerPrompt(p.id, 'triage')).toBe(PROMPT);
	await expect(triggerPage(page)).toContainText('weekdays 07:00');
	await expect(triggerPage(page).getByRole('button', { name: 'Run now' })).toBeVisible();
});

test("a written prompt is refused while the machine is stopped, in the api's words, and a file is taken", async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'trig-stopped',
		remote_url: 'github.com/heracraft/trig-stopped'
	});
	await stopProject(apiURLFromEnv(), p.id);
	// What the api answers a written prompt for a stopped machine.
	const probe = await apiPost(`/projects/${p.id}/triggers`, {
		name: 'apply',
		kind: 'route',
		route: 'apply',
		prompt: PROMPT
	});
	expect(probe.status).toBe(409);
	const said = ((await probe.json()) as { error: { message: string } }).error.message;

	const form = await addForm(page, p.id);
	await form.getByLabel('Name', { exact: true }).fill('apply');
	await form.getByLabel('Prompt', { exact: true }).fill(PROMPT);
	await form.getByRole('button', { name: 'Add trigger' }).click();
	await expect(form.getByTestId('trigger-form-error')).toHaveText(said);
	expect(await triggers(p.id)).toEqual([]);

	// The other half of the field works on a stopped machine, as
	// `--prompt-file` does: the file is not read until the first fire.
	await form.locator('.tswap').click();
	await form.getByLabel('Prompt file', { exact: true }).fill('apply.md');
	await form.getByRole('button', { name: 'Add trigger' }).click();
	await expect(page).toHaveURL(pageURL(p.id, 'apply'));
	expect((await trigger(p.id, 'apply')).prompt_path).toBe('apply.md');
	expect(await triggerPrompt(p.id, 'apply')).toBe('');
});

test('the form’s choices are radio lists, and each answer is what the api gets', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'trig-choices',
		remote_url: 'github.com/heracraft/trig-choices'
	});
	const form = await addForm(page, p.id);
	const section = page.locator('#triggers');
	// Cancel goes back to the list, with the hand on Add trigger again.
	await form.getByRole('button', { name: 'Cancel' }).click();
	await expect(form).toHaveCount(0);
	await expect(section.getByRole('button', { name: 'Add trigger' })).toBeFocused();
	await section.getByRole('button', { name: 'Add trigger' }).click();

	// Four choices, each a named list of named radios, opening on the
	// answer `repose triggers add` takes by default.
	const list = (name: string) => form.locator(`input[type="radio"][name="trigger-${name}"]`);
	for (const [name, count, checked] of [
		['kind', 2, 'route'],
		['then', 2, 'agent'],
		['dedupe', 3, 'off'],
		['stopped', 3, 'skip']
	] as const) {
		await expect(list(name), name).toHaveCount(count);
		await expect(triggerChoice(form, name, checked), name).toBeChecked();
		for (const radio of await list(name).all()) await expect(radio).toHaveAccessibleName(/\S/);
		await expect(list(name).first().locator('xpath=ancestor::fieldset[1]')).toHaveAccessibleName(
			/\S/
		);
	}
	// A schedule has no Then and no Duplicates: those are a webhook's.
	await triggerChoice(form, 'kind', 'schedule').check();
	await expect(list('then')).toHaveCount(0);
	await expect(list('dedupe')).toHaveCount(0);
	await expect(list('stopped')).toHaveCount(3);
	// Forwarding to the app has none of the agent's choices.
	await triggerChoice(form, 'kind', 'route').check();
	await triggerChoice(form, 'then', 'forward').check();
	await expect(list('dedupe')).toHaveCount(0);
	await expect(list('stopped')).toHaveCount(0);
	await triggerChoice(form, 'then', 'agent').check();

	await form.getByLabel('Name', { exact: true }).fill('github');
	await form.getByLabel('Prompt', { exact: true }).fill(PROMPT);
	await triggerChoice(form, 'dedupe', 'header').check();
	await form.getByLabel('Header', { exact: true }).fill('X-GitHub-Delivery');
	await triggerChoice(form, 'stopped', 'start-stop').check();
	await shots(page, 'triggers-form-choices');
	await form.getByRole('button', { name: 'Add trigger' }).click();
	await expect(page).toHaveURL(pageURL(p.id, 'github'));
	const t = await trigger(p.id, 'github');
	expect([t.dedupe, t.allow_start, t.stop_after]).toEqual(['header:X-GitHub-Delivery', true, true]);
});

/**
 * A box in the page, not the viewport, so a scroll between two reads is
 * not a move; rounded, so two states compare in one expect.
 */
async function boxOf(l: Locator): Promise<string> {
	if ((await l.count()) === 0) return 'gone';
	return l.evaluate((el) => {
		const r = el.getBoundingClientRect();
		return [r.left + window.scrollX, r.top + window.scrollY, r.width, r.height]
			.map(Math.round)
			.join(',');
	});
}

// The owner, 2026-11-19, on the live form: "a lot of layout shifts as
// you do the different combinations". The control the hand is on does
// not move when it is switched, and nothing above it moves; what the
// switch adds or removes below it still moves what is under it
// (features/triggers.md §3). Each switch is a click where a hand would
// be, the middle of the control, and the hand has to be on the control
// still when the form has changed.
for (const width of [1440, 390]) {
	test(`the control the hand is on does not move when it is switched, at ${width}`, async ({
		page
	}) => {
		const p = await createProject(apiURLFromEnv(), {
			name: `trig-still-${width}`,
			remote_url: `github.com/heracraft/trig-still-${width}`
		});
		await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
		const form = await addForm(page, p.id);
		const name = form.getByLabel('Name', { exact: true });
		await name.fill('triage');
		const dir = process.env.REPOSE_SHOTS_DIR;

		/** Whether the point is on the control: the control or a part of it. */
		const under = (el: Locator, hand: { x: number; y: number }) =>
			el.evaluate((node, h) => {
				const at = document.elementFromPoint(h.x, h.y);
				return at !== null && (node === at || node.contains(at));
			}, hand);

		async function flip(
			step: string,
			control: Locator,
			settled: () => Promise<void>,
			still: Locator[]
		) {
			await control.scrollIntoViewIfNeeded();
			let b = (await control.boundingBox())!;
			let hand = { x: b.x + b.width / 2, y: b.y + b.height / 2 };
			if (!(await under(control, hand))) {
				// Under the sticky header: bring it to the middle of the screen.
				await control.evaluate((el) => el.scrollIntoView({ block: 'center' }));
				b = (await control.boundingBox())!;
				hand = { x: b.x + b.width / 2, y: b.y + b.height / 2 };
			}
			expect(await under(control, hand), `${step}: the control is covered`).toBe(true);
			const node = await control.elementHandle();
			const was = await Promise.all(still.map(boxOf));
			expect(was, `${step}: a control to hold is not drawn`).not.toContain('gone');
			await page.mouse.click(hand.x, hand.y);
			await settled();
			if (dir) await page.screenshot({ path: `${dir}/still-${step}-${width}.png` });
			const onIt = await node!.evaluate((el, h) => {
				const at = document.elementFromPoint(h.x, h.y);
				return at !== null && (el === at || el.contains(at));
			}, hand);
			expect(onIt, `${step}: the hand is no longer on the control`).toBe(true);
			expect(await Promise.all(still.map(boxOf)), `${step}: a control above it moved`).toEqual(was);
		}

		const kind = (v: string) => triggerChoice(form, 'kind', v);
		const top = [name, kind('route'), kind('schedule')];

		// The door becomes a schedule.
		await flip(
			'schedule',
			kind('schedule'),
			() => expect(form.getByLabel('When', { exact: true })).toBeVisible(),
			top
		);
		// The six shapes: the shape stays where it was picked, and at 1440
		// the zone keeps its column.
		const shape = form.getByLabel('When', { exact: true });
		const zone = form.getByLabel('Time zone', { exact: true });
		const shapeAt = await boxOf(shape);
		const zoneAt = await boxOf(zone);
		const topAt = await Promise.all(top.map(boxOf));
		expect([shapeAt, zoneAt, ...topAt]).not.toContain('gone');
		for (const s of ['every', 'daily', 'weekdays', 'weekends', 'days', 'monthly']) {
			await shape.selectOption(s);
			await expect(form.getByTestId('trigger-spec')).toBeVisible();
			if (dir) await page.screenshot({ path: `${dir}/still-schedule-${s}-${width}.png` });
			expect(await boxOf(shape), s).toBe(shapeAt);
			expect(await Promise.all(top.map(boxOf)), s).toEqual(topAt);
			if (width === 1440) expect(await boxOf(zone), s).toBe(zoneAt);
		}
		// And back to a webhook.
		await flip(
			'webhook',
			kind('route'),
			() => expect(triggerChoice(form, 'then', 'agent')).toBeVisible(),
			top
		);

		// Who answers it: the app, then an agent again.
		const door = [
			...top,
			triggerChoice(form, 'then', 'agent'),
			triggerChoice(form, 'then', 'forward')
		];
		await flip(
			'forward',
			triggerChoice(form, 'then', 'forward'),
			() => expect(form.locator('#trigger-target')).toBeVisible(),
			door
		);
		await flip(
			'agent',
			triggerChoice(form, 'then', 'agent'),
			() => expect(form.getByLabel('Prompt', { exact: true })).toBeVisible(),
			door
		);

		// The prompt becomes a file in the machine, and back.
		const swap = form.locator('.tswap');
		await flip(
			'prompt-file',
			swap,
			() => expect(form.getByLabel('Prompt file', { exact: true })).toBeVisible(),
			door
		);
		await flip(
			'prompt-text',
			swap,
			() => expect(form.getByLabel('Prompt', { exact: true })).toBeVisible(),
			door
		);

		// Duplicates: a repeat of a header, of a body field, and every
		// delivery. The field each needs opens under the list.
		const dedupe = ['off', 'header', 'json'].map((v) => triggerChoice(form, 'dedupe', v));
		const field = form.locator('#trigger-dedupe-field');
		const withDedupe = [...door, ...dedupe];
		await flip('dedupe-header', dedupe[1], () => expect(field).toBeVisible(), withDedupe);
		await flip('dedupe-json', dedupe[2], () => expect(dedupe[2]).toBeChecked(), withDedupe);
		await flip('dedupe-off', dedupe[0], () => expect(field).toHaveCount(0), withDedupe);

		// What a stopped machine does.
		const stopped = ['skip', 'start', 'start-stop'].map((v) => triggerChoice(form, 'stopped', v));
		const withStopped = [...withDedupe, ...stopped];
		await flip('stopped', stopped[2], () => expect(stopped[2]).toBeChecked(), withStopped);

		// More options opens under its button, and closes there.
		const more = form.locator('button[aria-expanded]');
		await flip(
			'more',
			more,
			() => expect(form.getByTestId('trigger-more')).toBeVisible(),
			withStopped
		);
		await flip(
			'fewer',
			more,
			() => expect(form.getByTestId('trigger-more')).toHaveCount(0),
			withStopped
		);
	});
}
