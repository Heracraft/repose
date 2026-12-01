// New project on /projects: the dashboard makes a machine (DECISIONS
// I-1354), in one action (I-1602): the name is offered and selected, so
// Enter makes it with the defaults `repose run` gives, and Options holds
// the rest. A project made here is an empty machine; Repository is the
// remote the laptop's `repose run` looks the project up by, in the CLI's
// normalized form, and never a clone.
import { test, expect, type Page } from '@playwright/test';
import {
	signIn,
	apiURLFromEnv,
	destroyProject,
	ownedHost,
	pruneProjects,
	refuseNextCreate,
	setNoRuntimeHost,
	removeOwnedHosts,
	resetBilling,
	setBilling,
	cleanSlate
} from './helpers';

cleanSlate();

/**
 * The viewport at 1440 and 390 in both schemes, at 1x, for the review
 * CLAUDE.md asks for ("Judge visuals at real size"). Written only with
 * REPOSE_SHOTS_DIR set, as own-hardware.spec.ts does.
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

const litter: string[] = [];

// The account is shared with every other file: start from no project, so
// a list left long by an earlier one cannot push a row of this file's own
// past the 25 the table draws.
test.beforeAll(async () => {
	await pruneProjects(apiURLFromEnv());
});

test.beforeEach(async ({ page }) => {
	await resetBilling();
	await signIn(page);
});

test.afterAll(async () => {
	const api = apiURLFromEnv();
	while (litter.length) await destroyProject(api, litter.pop()!);
	await resetBilling();
});

/** A name no other run of this file has used (the suite shares one account). */
const unique = (stem: string) => `${stem}-${Math.random().toString(36).slice(2, 8)}`;

/**
 * The create form's own locator. Every field is read through it: on a
 * page whose list is not empty, a bare getByLabel('Size') also matches a
 * row's "Stop resize-app" button, because getByLabel matches a substring.
 */
const form = (page: Page) => page.getByTestId('new-machine-form');

/** The form, opened by its button on a list that is not empty. */
async function openForm(page: Page) {
	await page.goto('/projects');
	await expect(page.getByRole('heading', { name: 'Projects', level: 1 })).toBeVisible();
	const open = page.getByRole('button', { name: 'New project' });
	// An account with no machine opens on the form; wait for whichever
	// comes, then act, rather than check once and act on a page still
	// rendering (ENG-231).
	await expect(form(page).or(open)).toBeVisible();
	if (!(await form(page).isVisible())) await open.click();
	await expect(form(page)).toBeVisible();
}

/** Opens Options, where size, lifetime, place and repository are. Size
 * is there only for repose's servers (I-1632), so Keep it says it opened. */
async function options(page: Page) {
	const t = form(page).getByRole('button', { name: 'Options' });
	if (await t.isVisible()) await t.click();
	await expect(form(page).getByLabel('Keep it')).toBeVisible();
}

/** A running project made straight on the fake, of this class. */
async function createProjectAs(api: string, name: string, cls: string) {
	const res = await fetch(`${api}/projects`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({ name, class: cls })
	});
	expect(res.status).toBe(201);
	return (await res.json()) as { id: string; name: string };
}

/** The project the fake api holds under this name, read straight from it. */
async function fromApi(name: string) {
	const res = await fetch(`${apiURLFromEnv()}/projects`, {
		headers: { Authorization: 'Bearer playwright' }
	});
	expect(res.ok).toBe(true);
	const list = (await res.json()) as {
		id: string;
		name: string;
		slug: string;
		class: string;
		remote_url: string;
		expires_at?: string;
		placement?: string;
		state?: string;
		host_id?: string;
		host_name?: string;
	}[];
	return list.find((p) => p.name === name);
}

// An account with no machine opens on the form: making one is the first
// thing to do there. This runs first, while beforeAll's prune holds.
test('an account with no machine opens on the form, the name offered and selected', async ({
	page
}) => {
	await page.goto('/projects');
	await expect(form(page)).toBeVisible();
	await expect(page.getByRole('button', { name: 'New project' })).toHaveCount(0);
	const field = form(page).getByLabel('Name');
	await expect(field).toBeFocused();
	await expect(field).toHaveValue(/^[a-z]+-[a-z]+$/);
	const offered = await field.inputValue();
	// Selected: typing replaces it.
	expect(
		await field.evaluate((el: HTMLInputElement) => [el.selectionStart, el.selectionEnd])
	).toEqual([0, offered.length]);
	const summary = form(page).getByTestId('nm-summary');
	await expect(summary).toContainText('large');
	await expect(summary).toContainText('8 GB');
});

// The fastest path (I-1602): New project, then Enter. The machine has the
// offered name and what `repose run` gives: the api's default size, kept,
// no remote.
test('New project then Enter makes a machine with the defaults', async ({ page }) => {
	await openForm(page);
	const name = await form(page).getByLabel('Name').inputValue();
	await form(page).getByLabel('Name').press('Enter');
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	expect(made!.class).toBe('large');
	expect(made!.remote_url).toBe('');
	expect(made!.expires_at ?? null).toBeNull();
	await expect(page.locator('main h1')).toHaveText(name);
});

test('n opens the form from the list, and not while a field has the keys', async ({ page }) => {
	await openForm(page);
	await form(page).getByLabel('Name').press('Escape');
	await expect(form(page)).toHaveCount(0);
	await page.locator('body').press('n');
	await expect(form(page)).toBeVisible();
	await expect(form(page).getByLabel('Name')).toBeFocused();
	await form(page).getByLabel('Name').press('Escape');
	// Typed into the search, n is a letter.
	const search = page.getByRole('searchbox', { name: 'Search projects' });
	if (await search.isVisible()) {
		await search.press('n');
		await expect(form(page)).toHaveCount(0);
	}
});

// A link can start one: /projects?new, with the size and the name filled in.
test('/projects?new opens the form with what the link fills in', async ({ page }) => {
	const name = unique('linked');
	await page.goto(`/projects?new&size=small&name=${name}`);
	await expect(form(page).getByLabel('Name')).toHaveValue(name);
	await expect(form(page).getByTestId('nm-summary')).toContainText('small');
	await expect(form(page).getByTestId('nm-summary')).toContainText('4 GB');
	await form(page).getByRole('button', { name: 'Create' }).click();
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	expect(made!.class).toBe('small');
});

test('a repository names the machine while the name is the one offered', async ({ page }) => {
	await openForm(page);
	await options(page);
	const repo = unique('Repo-Named');
	await form(page).getByLabel('Repository').fill(`https://github.com/heracraft/${repo}.git`);
	await expect(form(page).getByLabel('Name')).toHaveValue(repo.toLowerCase());
	await expect(form(page).getByTestId('nm-summary')).toContainText(`github.com/heracraft/${repo}`);
	// A name the user typed is theirs: the repository leaves it alone.
	await form(page).getByLabel('Name').fill('mine');
	await form(page).getByLabel('Repository').fill('github.com/heracraft/other');
	await expect(form(page).getByLabel('Name')).toHaveValue('mine');
});

// On a plan that meters memory, the fast path never defaults into a
// refusal (I-1612, ENG-227): the size starts on what fits beside the
// running machines, the line says what is free, and when nothing fits
// the form says so before Enter with a Stop for each machine. The fake's
// billing refuses as the api's gate does, so Enter here proves the api
// would take it.
test('on a full Solo plan New project starts on the size that fits, and says when none does', async ({
	page
}) => {
	const api = apiURLFromEnv();
	await pruneProjects(api);
	await setBilling({ mode: 'active', plan: 'solo' });
	const first = await createProjectAs(api, unique('solo-one'), 'small');
	litter.push(first.id);

	await openForm(page);
	const summary = form(page).getByTestId('nm-summary');
	// Small, and the plan's 4 GB free of 8.
	await expect(summary).toContainText('small');
	await expect(summary).toContainText(/4 GB\D+8 GB/);
	await expect(form(page).getByTestId('nm-room')).toHaveCount(0);
	const name = await form(page).getByLabel('Name').inputValue();
	await form(page).getByLabel('Name').press('Enter');
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	expect(made!.class).toBe('small');

	// Now the plan's 8 GB is in use: the form says so before Enter, with
	// the way out.
	await openForm(page);
	const room = form(page).getByTestId('nm-room');
	await expect(room).toBeVisible();
	await expect(room).toContainText('8 GB');
	// Create is not the primary action while the plan would refuse it
	// (ENG-233).
	await expect(form(page).getByRole('button', { name: 'Create' })).toHaveClass(/hk-btn-secondary/);
	await expect(room.getByRole('button', { name: /^Stop / })).toHaveCount(2);
	await shots(page, 'new-project-plan-full');
	await room.getByRole('button', { name: `Stop ${first.name}` }).click();
	// Stopped, the room is back and so is the size that fits.
	await expect(form(page).getByTestId('nm-room')).toHaveCount(0);
	await expect(summary).toContainText('small');
	await expect(summary).toContainText(/4 GB\D+8 GB/);

	// A size picked in Options that does not fit says what it needs.
	await options(page);
	await form(page).getByLabel('Size').selectOption('large');
	await expect(form(page).getByTestId('nm-room')).toContainText('8 GB');
	await expect(form(page).getByTestId('nm-room')).toContainText('4 GB');
	await form(page).getByLabel('Size').selectOption('xl');
	await expect(form(page).getByTestId('nm-room')).toContainText('16 GB');
	await expect(form(page).getByTestId('nm-room')).toContainText('4 GB');
});

test('Options make a machine of the size and repository asked for, which opens on its page and is in the list', async ({
	page
}) => {
	const name = unique('dash-made');
	await openForm(page);
	await form(page).getByLabel('Name').fill(name);
	await options(page);
	await form(page).getByLabel('Size').selectOption('small');
	// Typed as a user has it in their browser's address bar; what is stored
	// has to be the form `repose run` looks a project up by.
	await form(page).getByLabel('Repository').fill('https://GitHub.com/heracraft/Dash-Made.git');
	await form(page).getByRole('button', { name: 'Create' }).click();

	// The machine's own page, where Connect says how to reach it (I-1350).
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	expect(page.url()).toContain(`/projects/${made!.id}`);
	await expect(page.locator('main h1')).toHaveText(name);
	await expect(
		page.getByRole('list', { name: 'Connect' }).getByRole('listitem').nth(0)
	).toContainText(`repose attach ${made!.slug}`);

	// The size asked for, and the remote in the CLI's normalized form:
	// host lowercased, scheme, `.git` and the trailing slash gone.
	expect(made!.class).toBe('small');
	expect(made!.remote_url).toBe('github.com/heracraft/Dash-Made');
	expect(made!.expires_at ?? null).toBeNull();

	// And in the list it came from, with the size it was made at.
	await page.goto('/projects');
	const row = page
		.locator('.hk-table-wrap')
		.locator('tr')
		.filter({ has: page.getByRole('link', { name, exact: true }) });
	await expect(row).toBeVisible();
	await expect(row).toContainText('small');
	await expect(row).toContainText('4 GB');
});

test('the api refuses the name and the form keeps what was typed', async ({ page }) => {
	await openForm(page);
	// A space is not in the api's name rule; the api holds that rule, so
	// its refusal is what the field shows.
	await form(page).getByLabel('Name').fill('not a name');
	await form(page).getByRole('button', { name: 'Create' }).click();
	const error = form(page).getByTestId('new-machine-error');
	await expect(error).toBeVisible();
	const refused = (await error.textContent()) ?? '';
	expect(page.url()).toContain('/projects');
	await expect(form(page)).toBeVisible();
	await expect(form(page).getByLabel('Name')).toHaveValue('not a name');

	// An empty name never reaches the api.
	await form(page).getByLabel('Name').fill('  ');
	await form(page).getByRole('button', { name: 'Create' }).click();
	// The form's own refusal, not the api's.
	await expect(error).toBeVisible();
	await expect(error).not.toHaveText(refused);

	// The same form goes through once the name is one the api takes.
	const name = unique('refused-then');
	await form(page).getByLabel('Name').fill(name);
	await form(page).getByRole('button', { name: 'Create' }).click();
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	// No repository typed: the machine is the empty one, with no remote.
	expect(made!.remote_url).toBe('');
	// The api's default class, which is what `repose run` gets.
	expect(made!.class).toBe('large');
});

test('a name the account already has is refused in the api’s words', async ({ page }) => {
	const name = unique('twice');
	await openForm(page);
	await form(page).getByLabel('Name').fill(name);
	await form(page).getByRole('button', { name: 'Create' }).click();
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	litter.push(made!.id);

	await openForm(page);
	await form(page).getByLabel('Name').fill(name);
	await form(page).getByRole('button', { name: 'Create' }).click();
	await expect(form(page).getByTestId('new-machine-error')).toContainText(name);
});

// `repose run --temp` is the only other door to a temporary machine, and
// the api refuses a remote beside a lifetime, so the field gives way.
test('Keep it makes a temporary machine and takes the repository away', async ({ page }) => {
	const name = unique('dash-temp');
	await openForm(page);
	await form(page).getByLabel('Name').fill(name);
	await options(page);
	await expect(form(page).getByLabel('Repository')).toBeVisible();
	await form(page).getByLabel('Keep it').selectOption('3600');
	await expect(form(page).getByLabel('Repository')).toHaveCount(0);
	await expect(form(page).getByTestId('nm-temp-note')).toBeVisible();
	await form(page).getByRole('button', { name: 'Create' }).click();

	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	expect(made!.expires_at).toBeTruthy();
	expect(made!.remote_url).toBe('');

	await page.goto('/projects');
	const row = page
		.locator('.hk-table-wrap')
		.locator('tr')
		.filter({ has: page.getByRole('link', { name, exact: true }) });
	await expect(row).toContainText('temporary');
});

// A plan refusal is the api's sentence with this page's own link, as a
// row's Start draws it, not a toast that takes the sentence away.
test('an account with no plan is refused in place, with a link to the plan', async ({ page }) => {
	await setBilling({ mode: 'none' });
	await openForm(page);
	await form(page).getByLabel('Name').fill(unique('no-plan'));
	await form(page).getByRole('button', { name: 'Create' }).click();
	const error = form(page).getByTestId('new-machine-error');
	await expect(error).toBeVisible();
	await expect(error.getByRole('link', { name: 'See your plan' })).toBeVisible();
	// The api's sentence, without the raw URL it ends with (refusal.ts).
	await expect(error).not.toContainText('http');
	expect(page.url()).toContain('/projects');
});

// A billing-exempt account past every plan's disk: the Billing page says
// nothing is refused, and Create makes the machine, so the page and the
// next action agree (ENG-34, I-1396). Before this the page said creating
// was refused, in red, and the dashboard created anyway.
test("a billing-exempt account past every plan's disk is told nothing is refused, and Create makes the machine", async ({
	page
}) => {
	await setBilling({ mode: 'exempt', disk_held_gb: 612.3 });
	await page.goto('/billing');
	await expect(page.getByTestId('billing-exempt')).toBeVisible();
	await expect(page.getByTestId('own-usage')).toContainText('612.3 GB');
	await expect(page.getByTestId('disk-over')).toHaveCount(0);
	const name = unique('exempt-made');
	await openForm(page);
	await form(page).getByLabel('Name').fill(name);
	await form(page).getByRole('button', { name: 'Create' }).click();
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
	await expect(page.locator('main h1')).toHaveText(name);
});

// The form and the machine it made, at the two widths and both schemes,
// at 1x, to be read at that size (CLAUDE.md "Judge visuals at real
// size"). As tokens.spec's "API tokens shots" does.
test('New project shots', async ({ page }, testInfo) => {
	const shot = (name: string) =>
		page.screenshot({ path: testInfo.outputPath(`${name}.png`), animations: 'disabled' });
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			const name = `shot-${width}-${scheme}`;
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			await openForm(page);
			await shot(`nm-offered-${width}-${scheme}`);
			await form(page).getByLabel('Name').fill(name);
			await options(page);
			await form(page).getByLabel('Repository').fill('github.com/heracraft/todo-app');
			await shot(`nm-options-${width}-${scheme}`);
			// An account holds one project per remote, and this test makes
			// four machines: the field is emptied after the shot so each
			// shot can show the same URL.
			await form(page).getByLabel('Repository').fill('');
			await form(page).getByRole('button', { name: 'Create' }).click();
			await page.waitForURL(/\/projects\/[^/]+$/);
			const made = await fromApi(name);
			litter.push(made!.id);
			await expect(page.getByRole('list', { name: 'Connect' })).toBeVisible();
			await shot(`nm-made-${width}-${scheme}`);
			await page.goto('/projects');
			await expect(page.getByRole('link', { name, exact: true })).toBeVisible();
			await shot(`nm-list-${width}-${scheme}`);
		}
	}
	await page.emulateMedia({ colorScheme: null });
});

test('Cancel and Escape close the form and put focus back on New project', async ({ page }) => {
	await openForm(page);
	await form(page).getByRole('button', { name: 'Cancel' }).click();
	await expect(form(page)).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'New project' })).toBeFocused();
	await page.getByRole('button', { name: 'New project' }).click();
	await form(page).getByLabel('Name').press('Escape');
	await expect(form(page)).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'New project' })).toBeFocused();
});

// Runs on (DECISIONS I-1390): the dashboard's `repose run --host`. The
// control shows only when the account owns a host; a host that is still
// waiting refuses the create in the api's own words and strands nothing,
// and repose's servers is the way out. The 2026-11-19 dashboard review
// measured the shape this replaces: 201, then `error` 8.0 s later, with
// Restart as the only control.
test('Runs on lets a customer whose host is waiting make the machine on repose instead', async ({
	page
}) => {
	const api = apiURLFromEnv();
	// Without a host there is nothing to choose, so no control.
	await openForm(page);
	await options(page);
	await expect(form(page).getByLabel('Runs on')).toHaveCount(0);

	// The default plan: any number of hosts, and memory on repose's
	// servers too, so repose's servers is a way out. Other files set a
	// limit of their own, which the fake reads as the Own hardware plan, and the files
	// run in name order whatever the command line says. Those files
	// leave hosts behind, so the account starts with none: one waiting
	// host is what this test is about.
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await ownedHost({ name: 'mac-mini' });
	await ownedHost({ state_host: 'mac-mini', state: 'registering' });
	const name = unique('on-mac');
	try {
		await openForm(page);
		// The summary says where it runs before Options is opened.
		await expect(form(page).getByTestId('nm-summary')).toContainText('mac-mini');
		await expect(form(page).getByTestId('nm-summary')).toContainText('waiting');
		await options(page);
		const runsOn = form(page).getByLabel('Runs on');
		await expect(runsOn).toBeVisible();
		// Your host is the default, and its state is on the option.
		await expect(runsOn).toHaveValue('own');
		await expect(runsOn.locator('option[value="own"]')).toContainText('mac-mini');
		await expect(runsOn.locator('option[value="own"]')).toContainText('waiting');
		await form(page).getByLabel('Name').fill(name);
		await form(page).getByRole('button', { name: 'Create' }).click();
		// The Mac is still installing: the project is made and waits for
		// it (I-1700); the plan runs machines on repose's servers, so the
		// form offers them instead of the wait (I-1740).
		const offer = form(page).getByTestId('nm-waiting');
		await expect(offer).toBeVisible();
		await expect(offer).toContainText('mac-mini');
		await shots(page, 'new-project-waiting-offer');
		await offer.getByRole('button', { name: 'Wait for it' }).click();
		// Its page says it waits for that host.
		await page.waitForURL(/\/projects\/[^/]+$/);
		const waiting = await fromApi(name);
		expect(waiting).toBeTruthy();
		litter.push(waiting!.id);
		expect(waiting!.state).toBe('creating');
		await expect(page.getByTestId('waiting-for-host')).toContainText('mac-mini');
		await shots(page, 'new-project-waits-for-host');

		// It registers: the machine starts there and the line goes.
		await ownedHost({ state_host: 'mac-mini', state: 'ready' });
		await expect(page.getByTestId('waiting-for-host')).toHaveCount(0, { timeout: 15_000 });
		const made = await fromApi(name);
		expect(made!.state).toBe('running');
		expect(made!.host_name).toBe('mac-mini');
	} finally {
		// The host would refuse every other file's creates, and a host
		// with a machine on it is not removed, so the machine goes first.
		// A throw here would hide the failure that sent us here.
		while (litter.length) await destroyProject(api, litter.pop()!).catch(() => {});
		await removeOwnedHosts(api).catch(() => {});
	}
});

// DECISIONS I-1740: a create the account's own host cannot take offers
// repose's servers. Still installing: the wait line, with Make it on
// repose's servers, which takes the waiting machine back and makes it
// there. Offline: the api's sentence, with the same button. On the Own
// hardware plan the offline sentence carries its one action and no offer.
test("a create your host cannot take offers repose's servers", async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	const hostId = await ownedHost({ name: 'mac-mini' });
	await ownedHost({ state_host: 'mac-mini', state: 'registering' });
	try {
		const name = unique('offer');
		await openForm(page);
		await form(page).getByLabel('Name').fill(name);
		await form(page).getByRole('button', { name: 'Create' }).click();
		const offer = form(page).getByTestId('nm-waiting');
		await offer.getByRole('button', { name: "Make it on repose's servers" }).click();
		await page.waitForURL(/\/projects\/[^/]+$/, { timeout: 20_000 });
		const made = await fromApi(name);
		expect(made).toBeTruthy();
		litter.push(made!.id);
		expect(made!.placement).toBe('hosted');
		expect(made!.host_name ?? '').toBe('');

		// Offline: the sentence, and the same offer.
		await ownedHost({ state_host: 'mac-mini', state: 'ready' });
		await ownedHost({ id: hostId, quiet_minutes: 14 });
		const second = unique('offer-off');
		await openForm(page);
		await form(page).getByLabel('Name').fill(second);
		await form(page).getByRole('button', { name: 'Create' }).click();
		const error = form(page).getByTestId('new-machine-error');
		// The api's refusal names the host and how long it has been quiet
		// (I-1742); the offer is the way out.
		await expect(error).toContainText('mac-mini');
		await expect(error).toContainText('14m');
		const hostedRefusal = (await error.textContent()) ?? '';
		await shots(page, 'new-project-offline-offer');
		await form(page)
			.getByTestId('nm-offer-hosted')
			.getByRole('button', { name: "Make it on repose's servers" })
			.click();
		await page.waitForURL(/\/projects\/[^/]+$/);
		const there = await fromApi(second);
		expect(there).toBeTruthy();
		litter.push(there!.id);
		expect(there!.placement).toBe('hosted');

		// The Own hardware plan (the fake's SetPlan("own"), as the api's
		// FleetAllowed reads the plan): the state and its one action, and
		// no button the api would refuse.
		await setBilling({ mode: 'active', plan: 'own' });
		await openForm(page);
		await form(page).getByLabel('Name').fill(unique('offer-own'));
		await form(page).getByRole('button', { name: 'Create' }).click();
		await expect(error).toContainText('mac-mini');
		await expect(error).toContainText('14m');
		// The host's one action is added to the refusal.
		await expect(error).not.toHaveText(hostedRefusal);
		await expect(form(page).getByTestId('nm-offer-hosted')).toHaveCount(0);
		await shots(page, 'new-project-offline-own');
	} finally {
		while (litter.length) await destroyProject(api, litter.pop()!).catch(() => {});
		await removeOwnedHosts(api).catch(() => {});
		await ownedHost({ limit: -1 }).catch(() => {});
		await resetBilling().catch(() => {});
	}
});

// Runs on with several hosts (DECISIONS I-1584): every host the account
// owns is an option with its state, after "Any of your hosts", which is
// the default and lets the api pick. Naming the online one puts the
// machine there; naming a host that is waiting waits for that host, not
// the other (I-1700; until it, refused as that host). The x86 pass of
// 2026-11-23 found the select held one of two hosts.
test('Runs on lists every host and the one chosen is the one used', async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await ownedHost({ name: 'box-a' });
	await ownedHost({ name: 'box-b' });
	await ownedHost({ state_host: 'box-b', state: 'registering' });
	const name = unique('on-box');
	let madeId: string | undefined;
	try {
		await openForm(page);
		await options(page);
		const runsOn = form(page).getByLabel('Runs on');
		await expect(runsOn).toHaveValue('own');
		const opts = runsOn.locator('option');
		await expect(opts).toHaveCount(4);
		await expect(opts.nth(0)).toHaveAttribute('value', 'own');
		await expect(opts.nth(1)).toHaveText('box-a');
		await expect(opts.nth(2)).toContainText('box-b');
		await expect(opts.nth(2)).toContainText('waiting');
		await expect(opts.nth(3)).toHaveAttribute('value', 'hosted');
		await form(page).getByLabel('Name').fill(name);
		await runsOn.selectOption({ label: 'box-a' });
		await form(page).getByRole('button', { name: 'Create' }).click();
		await page.waitForURL(/\/projects\/[^/]+$/);
		const made = await fromApi(name);
		expect(made).toBeTruthy();
		madeId = made!.id;
		expect(made!.host_name).toBe('box-a');

		const second = unique('on-box-b');
		await openForm(page);
		await options(page);
		await form(page).getByLabel('Name').fill(second);
		await form(page).getByLabel('Runs on').selectOption({ index: 2 });
		await form(page).getByRole('button', { name: 'Create' }).click();
		await page.waitForURL(/\/projects\/[^/]+$/);
		const waiting = await fromApi(second);
		expect(waiting).toBeTruthy();
		litter.push(waiting!.id);
		expect(waiting!.host_id ?? '').toBe('');
		await expect(page.getByTestId('waiting-for-host')).toContainText('box-b');
		await shots(page, 'new-project-runs-on-several');
	} finally {
		// A host with a machine on it is not removed, so the machine goes
		// first; the hosts would refuse every other file's creates.
		while (litter.length) await destroyProject(api, litter.pop()!);
		if (madeId) await destroyProject(api, madeId);
		await removeOwnedHosts(api).catch(() => {});
	}
});

// A host of the customer's own that is full says which host and what it
// has, as the CLI does (I-1586). The x86 pass measured "repose has no
// room for this machine" here, which named neither. Since I-1630 full
// is the host reporting less than the gigabyte a machine needs to start,
// whatever the classes already there, and no class is named.
test('a full host of your own names itself and the memory it has', async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await ownedHost({ name: 'mac-full' });
	try {
		// Two xl on a 24 GB Mac: sharing, not a refusal.
		for (const big of ['big-a', 'big-b']) {
			const res = await fetch(`${api}/projects`, {
				method: 'POST',
				headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
				body: JSON.stringify({ name: unique(big), class: 'xl', placement: 'own' })
			});
			expect(res.status).toBe(201);
			litter.push(((await res.json()) as { id: string }).id);
		}
		await ownedHost({ state_host: 'mac-full', free_bytes: Math.round(0.8 * 2 ** 30) });

		const name = unique('no-room');
		await openForm(page);
		await form(page).getByLabel('Name').fill(name);
		// The form says so before Create, and Create waits (I-1654, I-1658).
		await expect(form(page).getByTestId('nm-host-full')).toContainText('mac-full');
		await form(page).getByRole('button', { name: 'Create' }).click({ force: true });
		expect(await fromApi(name)).toBeUndefined();
	} finally {
		while (litter.length) await destroyProject(api, litter.pop()!);
		await removeOwnedHosts(api).catch(() => {});
	}
});

// A machine that runs on a host of your own has no size (I-1630): the
// form asks no size and its summary names none while Runs on is your
// host, and asks it again for repose's servers; the list's column is
// Memory and says what the machine uses, and so does its page (I-1632).
test('a machine on your own host shows what it uses, not a size', async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await ownedHost({ name: 'mac-mini' });
	const name = unique('shared');
	let madeId: string | undefined;
	try {
		await openForm(page);
		const summary = form(page).getByTestId('nm-summary');
		await expect(summary).toContainText('mac-mini');
		// The host's room, not a size (I-1654).
		await expect(summary).toContainText('12 GB');
		await expect(summary).toContainText('0 of 3');
		await expect(summary).not.toContainText('8 GB');
		await options(page);
		await expect(form(page).getByLabel('Size')).toHaveCount(0);
		await shots(page, 'new-project-own-host-no-size');
		await form(page).getByLabel('Runs on').selectOption('hosted');
		await expect(form(page).getByLabel('Size')).toBeVisible();
		await expect(summary).toContainText('large');
		await expect(summary).toContainText('8 GB');
		await form(page).getByLabel('Runs on').selectOption('own');

		await form(page).getByLabel('Name').fill(name);
		await form(page).getByRole('button', { name: 'Create' }).click();
		await page.waitForURL(/\/projects\/[^/]+$/);
		const made = await fromApi(name);
		expect(made).toBeTruthy();
		madeId = made!.id;
		await expect(page.getByTestId('project-used')).toContainText('1.4 GB');
		await expect(page.getByTestId('project-class')).toHaveCount(0);
		await shots(page, 'project-own-host-used');

		await page.goto('/projects');
		const row = page.locator('tr', { has: page.getByRole('link', { name, exact: true }) });
		await expect(page.getByRole('columnheader', { name: 'Memory' })).toBeVisible();
		await expect(row.getByTestId('row-size')).toContainText('1.4 GB');
		await shots(page, 'projects-own-host-memory');
	} finally {
		if (madeId) await destroyProject(api, madeId);
		await removeOwnedHosts(api).catch(() => {});
	}
});

// A create the host refuses for room leaves nothing (I-1648): the page
// the form opens says the machine was not created and why, with the api's
// reason, the list has no row for it, and the name works again.
test('a create the host refuses says why and leaves no row', async ({ page }) => {
	const why = 'its host is running as many machines as it can. Stop a machine there';
	await openForm(page);
	const name = unique('refused');
	await form(page).getByLabel('Name').fill(name);
	await refuseNextCreate(why);
	await form(page).getByLabel('Name').press('Enter');
	await page.waitForURL(/\/projects\/[^/]+$/);
	await expect(page.getByRole('heading', { name: 'Not created', level: 1 })).toBeVisible();
	// The name and the reason the test gave the host.
	await expect(page.getByTestId('not-created')).toContainText(name);
	await expect(page.getByTestId('not-created')).toContainText(why);
	await expect(page.getByText('Destroyed')).toHaveCount(0);
	await shots(page, 'create-refused');
	expect(await fromApi(name)).toBeFalsy();
	await page.getByRole('link', { name: 'Back to Projects' }).click();
	await expect(page.getByRole('heading', { name: 'Projects', level: 1 })).toBeVisible();
	await expect(page.getByRole('link', { name, exact: true })).toHaveCount(0);
	// The name is free: the same name makes a machine.
	await openForm(page);
	await form(page).getByLabel('Name').fill(name);
	await form(page).getByLabel('Name').press('Enter');
	await page.waitForURL(/\/projects\/[^/]+$/);
	const made = await fromApi(name);
	expect(made).toBeTruthy();
	litter.push(made!.id);
});

// No host runs the kind of machine the account makes (no_runtime_host,
// I-1464): the form says so in the CLI's words (I-1538), never "no
// capacity", which would send the user to stop machines for nothing, and
// nothing is created.
test('a create no host can run says why', async ({ page }) => {
	const name = unique('noruntime');
	await setNoRuntimeHost('nix');
	try {
		await openForm(page);
		await form(page).getByLabel('Name').fill(name);
		await form(page).getByLabel('Name').press('Enter');
		// No host of the account's own: repose's servers refused it, so
		// they are not offered, and telling us is what is left (P2-3).
		const error = page.getByTestId('new-machine-error');
		await expect(error).toBeVisible();
		await expect(error.getByRole('link')).toHaveAttribute('href', 'https://repose.fider.io');
		await expect(form(page).getByTestId('nm-offer-hosted')).toHaveCount(0);
		await shots(page, 'create-no-runtime-host');
		expect(await fromApi(name)).toBeFalsy();
	} finally {
		await setNoRuntimeHost('');
	}
});

// The same refusal from a host of the account's own, on a plan that runs
// machines on repose's servers: the one offer every refusal has
// (cr-customer P3-1), with no feedback link.
test("a create your host cannot run offers repose's servers", async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await ownedHost({ name: 'mac-mini' });
	await setNoRuntimeHost('nix');
	try {
		await openForm(page);
		await form(page).getByLabel('Name').fill(unique('noruntime-own'));
		await form(page).getByRole('button', { name: 'Create' }).click();
		await expect(page.getByTestId('new-machine-error')).toBeVisible();
		await expect(page.getByTestId('new-machine-error').getByRole('link')).toHaveCount(0);
		await expect(
			form(page)
				.getByTestId('nm-offer-hosted')
				.getByRole('button', { name: "Make it on repose's servers" })
		).toBeVisible();
		await shots(page, 'create-no-runtime-host-own');
	} finally {
		await setNoRuntimeHost('');
		await removeOwnedHosts(api).catch(() => {});
	}
});

// The Own hardware plan runs machines on hosts of the account's own and
// nowhere else, so New project never offers repose's servers there, as
// the CLI never asks (cr-customer P2-1): no host yet says so with the
// one way to add one and asks no size (P3-3); a full host with no machine
// on it says what it has and what a machine needs (P3-4), with no button
// the api would refuse; Runs on never lists repose's servers.
test("on the Own hardware plan New project never offers repose's servers", async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await setBilling({ mode: 'active', plan: 'own' });
	try {
		// No host.
		await openForm(page);
		const none = form(page).getByTestId('nm-no-host');
		await expect(none).toBeVisible();
		await expect(none.getByRole('link')).toHaveAttribute('href', '/settings/hosts');
		await expect(form(page).getByRole('button', { name: 'Create' })).toHaveAttribute(
			'aria-disabled',
			'true'
		);
		await expect(form(page).getByTestId('nm-summary')).not.toContainText('large');
		await options(page);
		await expect(form(page).getByLabel('Size')).toHaveCount(0);
		await expect(form(page)).not.toContainText('`');
		await shots(page, 'new-project-own-no-host');

		// One host, full, with no machine on it.
		await ownedHost({ name: 'mac-mini' });
		await ownedHost({ state_host: 'mac-mini', free_bytes: 500_000_000 });
		await openForm(page);
		const full = form(page).getByTestId('nm-host-full');
		await expect(full).toContainText('mac-mini');
		await expect(full).toContainText('477 MB');
		await expect(full).toContainText('1 GB');
		await expect(
			form(page).getByRole('button', { name: "Make it on repose's servers" })
		).toHaveCount(0);
		await options(page);
		await expect(form(page).getByLabel('Runs on')).toHaveCount(0);
		await shots(page, 'new-project-own-full');

		// Two hosts: Runs on lists them, and not repose's servers.
		await ownedHost({ name: 'box-b' });
		await openForm(page);
		await options(page);
		const opts = form(page).getByLabel('Runs on').locator('option');
		await expect(opts).toHaveCount(3);
		await expect(opts.nth(0)).toHaveAttribute('value', 'own');
		await expect(opts.nth(1)).toHaveText('mac-mini');
		await expect(opts.nth(2)).toHaveText('box-b');
		await expect(form(page).getByLabel('Runs on').locator('option[value="hosted"]')).toHaveCount(0);
	} finally {
		await removeOwnedHosts(api).catch(() => {});
		await resetBilling().catch(() => {});
	}
});

// A Mac runs three machines at once on eight cores (I-1640): with three
// running there, the form says so before Create, names the machines with
// a Stop each, and offers repose's servers (I-1654, review-dash P1-2).
test('New project on a full Mac says so before Create, with both ways out', async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	await ownedHost({ name: 'mac-mini' });
	const made: string[] = [];
	try {
		for (const stem of ['alpha', 'beta', 'gamma']) {
			made.push((await createProjectAs(api, unique(stem), 'large')).id);
		}
		await openForm(page);
		await expect(form(page).getByTestId('nm-summary')).toContainText('3 of 3 running');
		const full = form(page).getByTestId('nm-host-full');
		await expect(full).toContainText('mac-mini');
		await expect(full.getByRole('button', { name: /^Stop alpha-/ })).toBeVisible();
		// Create waits for room: Enter and the button make nothing, so no
		// page says "starting" for a create the host will refuse
		// (pass2-dash N2, I-1658).
		const create = form(page).getByRole('button', { name: 'Create' });
		await expect(create).toHaveAttribute('aria-disabled', 'true');
		await form(page).getByLabel('Name').press('Enter');
		await create.click({ force: true });
		await expect(page).toHaveURL(/\/projects(\?.*)?$/);
		await shots(page, 'new-project-host-full');
		// The one button every offer has (cr-customer P3-1): it makes the
		// machine on repose's servers, as it does after a refusal.
		const name = await form(page).getByLabel('Name').inputValue();
		await full.getByRole('button', { name: "Make it on repose's servers" }).click();
		await page.waitForURL(/\/projects\/[^/]+$/);
		const there = await fromApi(name);
		expect(there).toBeTruthy();
		made.push(there!.id);
		expect(there!.placement).toBe('hosted');
	} finally {
		for (const id of made) await destroyProject(api, id);
		await removeOwnedHosts(api).catch(() => {});
	}
});

// A Mac without the appliance starts a machine against the room its
// running machines leave, not macOS's free memory: the summary says the
// room, and a full Mac holds Create (review-dash-2 P3 8, I-1690 amendment).
test('on a Mac the form counts the room its running machines leave', async ({ page }) => {
	const api = apiURLFromEnv();
	await removeOwnedHosts(api);
	await ownedHost({ limit: -1 });
	const hostID = await ownedHost({ name: 'mac-mini' });
	await ownedHost({ state_host: 'mac-mini', restart: true });
	const G = 1024 * 1024 * 1024;
	const made: string[] = [];
	const vm = async (id: string, mem: number) => {
		const res = await fetch(`${process.env.FAKEAPI_ADMIN_URL}/vm`, {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({
				project_id: id,
				vcpus: 5,
				mem_bytes: mem,
				full_vcpus: 5,
				full_mem_bytes: mem
			})
		});
		if (!res.ok) throw new Error(`/vm: ${res.status}`);
	};
	try {
		const a = await createProjectAs(api, unique('room-a'), 'large');
		made.push(a.id);
		await ownedHost({ project_id: a.id, host_id: hostID });
		await vm(a.id, 8 * G);
		await openForm(page);
		const summary = form(page).getByTestId('nm-summary');
		// 24 GB less macOS's 4 less the 8 GB machine.
		await expect(summary).toContainText('12 GB');
		await expect(summary).toContainText('1 running');
		await shots(page, 'new-project-mac-room');
		const b = await createProjectAs(api, unique('room-b'), 'large');
		made.push(b.id);
		await ownedHost({ project_id: b.id, host_id: hostID });
		await vm(b.id, 8 * G);
		const c = await createProjectAs(api, unique('room-c'), 'large');
		made.push(c.id);
		await ownedHost({ project_id: c.id, host_id: hostID });
		await vm(c.id, 4 * G);
		await openForm(page);
		const full = form(page).getByTestId('nm-host-full');
		await expect(full).toBeVisible();
		await expect(full).toContainText('mac-mini');
	} finally {
		while (made.length) await destroyProject(api, made.pop()!);
		await removeOwnedHosts(api).catch(() => {});
	}
});
