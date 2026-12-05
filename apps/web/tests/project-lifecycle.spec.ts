// Checklist: "Start, Stop, Destroy, Resize call the right routes and show
// op progress." Start and Stop are in the project's header on every tab,
// Resize, Keep and Destroy on its Overview, Restore on its Snapshots tab
// (DECISIONS I-841).
import { test, expect } from '@playwright/test';
import { signIn, createProject, apiURLFromEnv, setAgents, cleanSlate } from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

test('stop and start round trip', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'lifecycle-app',
		remote_url: 'github.com/heracraft/lifecycle-app'
	});
	await page.goto(`/projects/${p.id}`);
	await expect(page.getByTestId('project-state')).toHaveText('running');

	await page.getByRole('button', { name: 'Stop' }).click();
	await expect(page.getByTestId('project-state')).toHaveText('stopped', { timeout: 10_000 });

	await page.getByRole('button', { name: 'Start', exact: true }).click();
	await expect(page.getByTestId('project-state')).toHaveText('running', { timeout: 10_000 });
});

test('resize grows the volume', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'resize-app',
		remote_url: 'github.com/heracraft/resize-app',
		class: 'small'
	});
	await page.goto(`/projects/${p.id}`);
	const volume = page.getByTestId('disk-volume');
	await expect(volume).toHaveText(/\b20 GB\b/);

	await page.getByRole('button', { name: 'Resize…' }).click();
	await page.getByLabel('Grow to').selectOption('40');
	await page.getByRole('button', { name: 'Grow' }).click();
	await expect(volume).toHaveText(/\b40 GB\b/, { timeout: 10_000 });
	// The panel closed and gave focus back to Resize….
	await expect(page.getByRole('button', { name: 'Resize…' })).toBeVisible();
});

// The select once opened blank on a value it did not offer (20 GB), and
// Grow untouched asked the api to shrink a 40 GB disk to 20. It must open
// on the smallest size larger than the disk and offer only grows.
test('resize opens on the next size up and offers only grows', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'resize-default-app',
		remote_url: 'github.com/heracraft/resize-default-app',
		class: 'small'
	});
	const asked: number[] = [];
	page.on('request', (r) => {
		if (r.method() === 'POST' && r.url().endsWith('/resize')) {
			asked.push((r.postDataJSON() as { volume_bytes: number }).volume_bytes);
		}
	});
	await page.goto(`/projects/${p.id}`);
	await expect(page.getByTestId('disk-volume')).toHaveText(/\b20 GB\b/);

	await page.getByRole('button', { name: 'Resize…' }).click();
	const select = page.getByLabel('Grow to');
	await expect(select).toHaveValue('40');
	await expect(select.locator('option')).toHaveText(['40 GB', '80 GB', '160 GB', '320 GB']);
	await page.getByRole('button', { name: 'Grow' }).click();
	await expect(page.getByTestId('disk-volume')).toHaveText(/\b40 GB\b/, { timeout: 10_000 });
	expect(asked).toEqual([40 * 2 ** 30]);
});

test('a disk at the largest size has no Grow to offer', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'resize-max-app',
		remote_url: 'github.com/heracraft/resize-max-app'
	});
	await page.route(`**/v1/projects/${p.id}`, async (route) => {
		if (route.request().method() !== 'GET') return route.fallback();
		const res = await route.fetch();
		const json = await res.json();
		await route.fulfill({ response: res, json: { ...json, volume_bytes: 320 * 2 ** 30 } });
	});
	await page.goto(`/projects/${p.id}`);
	await expect(page.getByTestId('disk-volume')).toHaveText(/\b320 GB\b/);
	// Resize… stays for the size class (I-1518); the disk has nothing to grow to.
	await page.getByRole('button', { name: 'Resize…' }).click();
	await expect(page.getByLabel('Grow to')).toHaveCount(0);
	await expect(page.getByTestId('disk-largest')).toContainText('320 GB');
});

// The disk meter is the guest's root filesystem, used of its size, and a
// disk 90% full or more says so above Resize (I-567). The
// allocated disk_used_bytes, near full on kanali with 6 GB free, is not
// shown.
test('a nearly full disk says how full it is', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'disk-full-app',
		remote_url: 'github.com/heracraft/disk-full-app'
	});
	await page.goto(`/projects/${p.id}`);
	const disk = page.getByRole('meter', { name: 'Disk' });
	await expect(disk).toHaveAttribute('aria-valuetext', /^1 GB of [\d.]+ GB$/);
	await expect(page.getByTestId('disk-full')).toHaveCount(0);

	await page.route(`**/v1/projects/${p.id}`, async (route) => {
		if (route.request().method() !== 'GET') return route.fallback();
		const res = await route.fetch();
		const json = await res.json();
		await route.fulfill({
			response: res,
			json: {
				...json,
				volume_bytes: 40 * 2 ** 30,
				disk_used_bytes: 39.5 * 2 ** 30,
				root_used_bytes: 37 * 2 ** 30,
				root_size_bytes: 39 * 2 ** 30
			}
		});
	});
	await page.reload();
	await expect(disk).toHaveAttribute('aria-valuetext', '37 GB of 39 GB');
	await expect(page.getByTestId('disk-volume')).toHaveText(/\b40 GB\b/);
	await expect(page.getByTestId('disk-full')).toContainText('94%');
	await expect(page.getByText('39.5 GB')).toHaveCount(0);
});

/** Serves one snapshot for the project, so the list has a row to act on. */
async function oneSnapshot(page: import('@playwright/test').Page, projectId: string) {
	await page.route(`**/v1/projects/${projectId}/snapshots`, (route) =>
		route.request().method() === 'GET'
			? route.fulfill({
					json: [
						{
							id: '0199a1c2-3f40-7b8e-9d21-4c5e6f7a8b90',
							created_at: new Date(Date.now() - 3_600_000).toISOString(),
							bytes: 2 * 2 ** 30,
							reason: 'stop'
						}
					]
				})
			: route.fallback()
	);
}

// Restoring over the disk is as final as Destroy, so it takes the same
// typed confirm instead of the browser's confirm(), and a running project
// has to be stopped first (features/snapshots.md).
test('restoring a snapshot over the disk asks for the slug, like Destroy', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'snap-restore-app',
		remote_url: 'github.com/heracraft/snap-restore-app'
	});
	await oneSnapshot(page, p.id);
	let dialogs = 0;
	page.on('dialog', (d) => {
		dialogs++;
		void d.dismiss();
	});
	let restores = 0;
	page.on('request', (r) => {
		if (r.url().endsWith('/restore')) restores++;
	});
	await page.goto(`/projects/${p.id}/snapshots`);
	await expect(page.getByTestId('project-state')).toHaveText('running');

	const row = page.getByTestId('snapshot-row');
	await row.getByRole('button', { name: 'Restore…' }).click();
	const panel = row.getByTestId('restore-confirm');
	await expect(panel).toBeVisible();
	// Running: no typed confirm to fill in vain. The line says to stop
	// it, and focus goes to the outcome that works now, with a name to
	// start from.
	await expect(panel).toContainText(p.slug);
	await expect(panel.getByLabel(/to confirm/)).toHaveCount(0);
	await expect(panel.getByRole('button', { name: 'Restore', exact: true })).toHaveCount(0);
	const name = panel.getByLabel('Name for the restored project');
	await expect(name).toBeFocused();
	await expect(name).toHaveValue(`${p.slug}-restored`);

	await panel.getByRole('button', { name: 'Cancel' }).click();
	await expect(panel).toHaveCount(0);
	// Cancel gives focus back to the button that opened the panel (I-391).
	await expect(row.getByRole('button', { name: 'Restore…' })).toBeFocused();
	expect(dialogs).toBe(0);
	expect(restores).toBe(0);
});

test('restore as new has a labelled name field and fits a phone screen', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const p = await createProject(apiURLFromEnv(), {
		name: 'snap-new-app',
		remote_url: 'github.com/heracraft/snap-new-app'
	});
	await oneSnapshot(page, p.id);
	await page.goto(`/projects/${p.id}/snapshots`);

	const row = page.getByTestId('snapshot-row');
	await row.getByRole('button', { name: 'Restore…' }).click();
	const name = row.getByLabel('Name for the restored project');
	await expect(name).toBeVisible();
	// An empty name is refused under the field, never by a grey button.
	await name.fill('');
	await row.getByRole('button', { name: 'Restore as new' }).click();
	await expect(name).toBeFocused();
	await expect(name).toHaveAttribute('aria-invalid', 'true');
	const describedBy = await name.getAttribute('aria-describedby');
	expect(describedBy).toBeTruthy();
	await expect(page.locator(`[id="${describedBy}"]`)).toBeVisible();
	await name.fill('snap-new-copy');
	await expect(name).not.toHaveAttribute('aria-invalid', 'true');
	const overflow = await page.evaluate(
		() => document.documentElement.scrollWidth - document.documentElement.clientWidth
	);
	expect(overflow).toBeLessThanOrEqual(0);
});

test('destroy requires the exact slug and redirects to the projects list', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'destroy-app',
		remote_url: 'github.com/heracraft/destroy-app'
	});
	await page.goto(`/projects/${p.id}`);

	await page.getByRole('button', { name: `Destroy ${p.slug}…` }).click();
	const destroyBtn = page.getByRole('button', { name: 'Destroy', exact: true });
	await expect(destroyBtn).toBeDisabled();

	await page.getByLabel(/to confirm/).fill('wrong-slug');
	await expect(destroyBtn).toBeDisabled();

	await page.getByLabel(/to confirm/).fill(p.slug);
	await expect(destroyBtn).toBeEnabled();
	await destroyBtn.click();

	await expect(page).toHaveURL('/projects', { timeout: 10_000 });
});

// DECISIONS I-167: a destroyed project is listed under "Recently destroyed"
// with its snapshot and expiry, and Restore brings it back as a new
// project under the same name.
test('a destroyed project can be restored from the projects list', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'restore-app',
		remote_url: 'github.com/heracraft/restore-app'
	});
	await page.goto(`/projects/${p.id}`);
	await page.getByRole('button', { name: `Destroy ${p.slug}…` }).click();
	await page.getByLabel(/to confirm/).fill(p.slug);
	await page.getByRole('button', { name: 'Destroy', exact: true }).click();
	await expect(page).toHaveURL('/projects', { timeout: 10_000 });

	const section = page.getByRole('region', { name: 'Recently destroyed' });
	await expect(section).toBeVisible({ timeout: 15_000 });
	const row = section.getByTestId('destroyed-row').filter({ hasText: p.name });
	await expect(row).toContainText(/\d{4}-\d{2}-\d{2}/);
	await expect(row).toContainText(/\b\d+ days?\b/);

	await row.getByRole('button', { name: 'Restore…' }).click();
	await expect(row.getByLabel('Name for the restored project')).toHaveValue(p.name);
	await row.getByRole('button', { name: 'Restore', exact: true }).click();

	await expect(page).toHaveURL(/\/projects\/[0-9a-f-]+$/, { timeout: 10_000 });
	await expect(page).not.toHaveURL(`/projects/${p.id}`);
	await expect(page.getByRole('heading', { name: p.name })).toBeVisible();
});

// DECISIONS I-333: the api sends up to 100 destroyed rows at once; the page
// shows the newest 10 and reveals the rest 20 at a time.
test('recently destroyed shows ten rows and reveals the rest on request', async ({ page }) => {
	const now = Date.now();
	const rows = Array.from({ length: 35 }, (_, i) => ({
		id: `00000000-0000-4000-8000-${String(i).padStart(12, '0')}`,
		name: `gone-${String(i + 1).padStart(2, '0')}`,
		slug: `gone-${String(i + 1).padStart(2, '0')}`,
		class: 'small',
		volume_bytes: 20 * 2 ** 30,
		destroyed_at: new Date(now - (i + 1) * 3_600_000).toISOString(),
		name_free: true,
		restorable_until: new Date(now + 29 * 86_400_000).toISOString(),
		snapshot: {
			id: `s${i}`,
			created_at: new Date(now - (i + 1) * 3_600_000).toISOString(),
			bytes: 300 * 2 ** 20,
			reason: 'destroy'
		}
	}));
	await page.route('**/v1/projects/destroyed', (route) => route.fulfill({ json: rows }));
	await page.goto('/projects');

	const section = page.getByRole('region', { name: 'Recently destroyed' });
	await expect(section.getByTestId('destroyed-row')).toHaveCount(10);
	await expect(section.getByTestId('destroyed-row').first()).toContainText('gone-01');
	await expect(section.getByTestId('destroyed-count')).toHaveText(/\b10\D+35\b/);

	await section.getByRole('button', { name: 'Show 20 more' }).click();
	await expect(section.getByTestId('destroyed-row')).toHaveCount(30);
	await section.getByRole('button', { name: 'Show 5 more' }).click();
	await expect(section.getByTestId('destroyed-row')).toHaveCount(35);
	await expect(section.getByRole('button', { name: /Show \d+ more/ })).toHaveCount(0);
});

// DECISIONS I-420: past the api's first 100, Show more asks for the page
// before the oldest row held, until every destroyed project is listed.
test('recently destroyed pages past the first hundred', async ({ page }) => {
	const now = Date.now();
	const rows = Array.from({ length: 130 }, (_, i) => ({
		id: `00000000-0000-4000-8000-${String(i).padStart(12, '0')}`,
		name: `old-${String(i + 1).padStart(3, '0')}`,
		slug: `old-${String(i + 1).padStart(3, '0')}`,
		class: 'small',
		volume_bytes: 20 * 2 ** 30,
		destroyed_at: new Date(now - (i + 1) * 3_600_000).toISOString(),
		name_free: true,
		restorable_until: new Date(now + 29 * 86_400_000).toISOString(),
		snapshot: {
			id: `snap-${i}`,
			created_at: new Date(now - (i + 1) * 3_600_000).toISOString(),
			bytes: 2 ** 30,
			reason: 'stop',
			expires_at: new Date(now + 29 * 86_400_000).toISOString()
		}
	}));
	const asked: string[] = [];
	await page.route(/\/v1\/projects\/destroyed(\?.*)?$/, (route) => {
		const u = new URL(route.request().url());
		asked.push(u.search);
		const limit = Number(u.searchParams.get('limit') ?? 100);
		const before = u.searchParams.get('before');
		const from = before ? rows.findIndex((r) => r.id === before) + 1 : 0;
		return route.fulfill({ json: rows.slice(from, from + limit) });
	});
	await page.goto('/projects');
	const section = page.getByRole('region', { name: 'Recently destroyed' });
	const shown = section.getByTestId('destroyed-row');
	await expect(shown).toHaveCount(10);
	// The api may hold more, so no total is given: one number.
	await expect(section.getByTestId('destroyed-count')).toHaveText(/^\D*10\D*$/);
	// "Show more" while the api may hold more; "Show N more" once it has
	// sent its last page.
	const more = section.getByRole('button', { name: /^Show (\d+ )?more$/ });
	for (const n of [30, 50, 70, 90, 110, 130]) {
		await more.click();
		await expect(shown).toHaveCount(n);
	}
	await expect(shown.last()).toContainText('old-130');
	await expect(section.getByRole('button', { name: /Show/ })).toHaveCount(0);
	expect(asked.some((q) => q.includes('before=00000000-0000-4000-8000-000000000099'))).toBe(true);
});

// The five the audit found, each a loss or a dead end the CLI does not
// have. Parity with the CLI is the specification where one exists.

test('Keep takes a temporary machine off its timer, as `repose keep` does', async ({ page }) => {
	const res = await fetch(`${apiURLFromEnv()}/projects`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({
			name: `keep-me-${Math.random().toString(36).slice(2, 8)}`,
			remote_url: '',
			class: 'small',
			expires_in_s: 7200
		})
	});
	expect(res.ok).toBe(true);
	const p = await res.json();

	await page.goto(`/projects/${p.id}`);
	const expires = page.getByTestId('details-expires');
	await expect(expires).toBeVisible();
	await expires.getByRole('button', { name: 'Keep' }).click();

	// A success toast names it, and the row goes with the timer.
	await expect(
		page.locator('[data-sonner-toast][data-type="success"]').filter({ hasText: p.slug })
	).toBeVisible();
	await expect(page.getByTestId('details-expires')).toHaveCount(0);
});

test('Destroy does not promise a snapshot a temporary machine never gets', async ({ page }) => {
	const api = apiURLFromEnv();
	const temp = await fetch(`${api}/projects`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({
			name: `temp-destroy-${Math.random().toString(36).slice(2, 8)}`,
			remote_url: '',
			class: 'small',
			expires_in_s: 7200
		})
	}).then((r) => r.json());

	await page.goto(`/projects/${temp.id}`);
	const panel = page.getByTestId('destroy-card');
	await expect(panel).toBeVisible();
	await expect(panel).not.toContainText('30 days');

	// An ordinary project keeps the usual words.
	const normal = await createProject(api, {
		name: 'normal-destroy',
		remote_url: 'github.com/h/normal-destroy'
	});
	await page.goto(`/projects/${normal.id}`);
	await expect(page.getByTestId('destroy-card')).toContainText('30 days');
});

test('Stop asks before it ends an agent’s turn, in the CLI’s words', async ({ page }) => {
	const api = apiURLFromEnv();
	const p = await createProject(api, {
		name: 'stop-busy',
		remote_url: 'github.com/h/stop-busy'
	});
	await setAgents(p.id, [{ agent: 'claude', window: '', state: 'working' }]);

	await page.goto(`/projects/${p.id}`);
	await page.getByRole('button', { name: 'Stop', exact: true }).click();
	const ask = page.getByTestId('confirm-stop');
	await expect(ask).toContainText(p.slug);
	await expect(ask).toContainText('claude');
	await expect(ask).toContainText('working');

	// Keep it running closes the question and stops nothing.
	await ask.getByRole('button', { name: 'Keep it running' }).click();
	await expect(page.getByTestId('confirm-stop')).toHaveCount(0);
	await expect(page.getByTestId('project-state')).toContainText('running');

	// Stop anyway goes through.
	await page.getByRole('button', { name: 'Stop', exact: true }).click();
	await page.getByTestId('confirm-stop').getByRole('button', { name: 'Stop anyway' }).click();
	await expect(page.getByTestId('project-state')).toContainText('stopped', { timeout: 15_000 });
});

test('Stop with no busy agent does not ask', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'stop-idle',
		remote_url: 'github.com/h/stop-idle'
	});
	await setAgents(p.id, [{ agent: 'claude', window: '', state: 'idle' }]);
	await page.goto(`/projects/${p.id}`);
	await page.getByRole('button', { name: 'Stop', exact: true }).click();
	await expect(page.getByTestId('confirm-stop')).toHaveCount(0);
	await expect(page.getByTestId('project-state')).toContainText('stopped', { timeout: 15_000 });
});

test('Restore as new opens the project it made', async ({ page }) => {
	const api = apiURLFromEnv();
	const p = await createProject(api, {
		name: 'restore-src',
		remote_url: 'github.com/h/restore-src'
	});
	await fetch(`${api}/projects/${p.id}/snapshots`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: '{}'
	});
	await page.goto(`/projects/${p.id}/snapshots`);
	await page.getByRole('button', { name: 'Restore…' }).first().click();
	const name = `restored-${Math.random().toString(36).slice(2, 8)}`;
	await page.getByLabel('Name for the restored project').fill(name);
	await page.getByRole('button', { name: 'Restore as new', exact: true }).click();

	// Not left on the source with a toast and no link: the page is the
	// project the restore made.
	await expect(page).toHaveURL(/\/projects\/[0-9a-f-]{36}$/, { timeout: 20_000 });
	await expect(page).not.toHaveURL(new RegExp(`/projects/${p.id}$`));
	await expect(page.getByText(name).first()).toBeVisible({ timeout: 20_000 });
});

// Start from any tab: the header and its op stay mounted while the tabs
// switch, so the state the op reaches shows on the tab you moved to.
test('Start on one tab, watch it finish on another', async ({ page }) => {
	const api = apiURLFromEnv();
	const p = await createProject(api, {
		name: 'start-elsewhere',
		remote_url: 'github.com/h/start-elsewhere'
	});
	await fetch(`${api}/projects/${p.id}/stop`, {
		method: 'POST',
		headers: { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' },
		body: JSON.stringify({ snapshot: false })
	});
	await page.goto(`/projects/${p.id}/snapshots`);
	await expect(page.getByTestId('project-state')).toHaveText('stopped', { timeout: 10_000 });
	await page.getByRole('button', { name: 'Start', exact: true }).click();
	await page
		.getByRole('navigation', { name: 'Project' })
		.getByRole('link', { name: 'Events' })
		.click();
	await expect(page.getByTestId('project-state')).toHaveText('running', { timeout: 15_000 });
});

// ENG-52: a 409 conflict on Destroy while an operation is in progress stays
// inline in the destroy panel naming what is happening, instead of flashing
// by in a 4-second toast far from the button.
test('a 409 conflict on Destroy stays inline in the destroy panel until dismissed or retried', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'destroy-conflict-app',
		remote_url: 'github.com/heracraft/destroy-conflict-app'
	});
	let blockDestroy = true;
	await page.route(`**/v1/projects/${p.id}`, async (route) => {
		const method = route.request().method();
		if (method === 'GET' && blockDestroy) {
			const res = await route.fetch();
			const json = await res.json();
			await route.fulfill({ response: res, json: { ...json, state: 'starting' } });
			return;
		}
		if (method === 'DELETE' && blockDestroy) {
			await route.fulfill({
				status: 409,
				contentType: 'application/json',
				json: { error: { code: 'conflict', message: 'an operation is in progress' } }
			});
			return;
		}
		await route.fallback();
	});

	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('destroy-card');
	await card.getByRole('button', { name: `Destroy ${p.slug}…` }).click();
	await card.getByLabel(/to confirm/).fill(p.slug);
	await card.getByRole('button', { name: 'Destroy', exact: true }).click();

	const err = card.getByTestId('destroy-error');
	await expect(err).toBeVisible();
	await expect(err).toContainText('starting');

	// Capture real-size shots if requested for visual inspection.
	const shotsDir = process.env.REPOSE_SHOTS_DIR;
	if (shotsDir) {
		for (const width of [1440, 390]) {
			for (const scheme of ['light', 'dark'] as const) {
				await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
				await page.emulateMedia({ colorScheme: scheme });
				await card.scrollIntoViewIfNeeded();
				await page.screenshot({ path: `${shotsDir}/destroy-conflict-${width}-${scheme}.png` });
			}
		}
		await page.emulateMedia({ colorScheme: null });
	}

	// Persists past the old 4.1s toast window without vanishing.
	await page.waitForTimeout(4500);
	await expect(err).toBeVisible();

	// Dismiss clears the banner; retrying when clear succeeds.
	await err.getByRole('button', { name: 'Dismiss' }).click();
	await expect(err).toHaveCount(0);

	blockDestroy = false;
	await card.getByRole('button', { name: 'Destroy', exact: true }).click();
	await expect(page).toHaveURL('/projects', { timeout: 10_000 });
});

// ENG-69, ENG-50: a temporary machine's snapshots go with it, so Stop does
// not take one unless asked, and the Snapshots tab says when they go
// rather than "kept".
test('a temporary machine stops without a snapshot by default and its snapshots go with it', async ({
	page
}) => {
	const api = apiURLFromEnv();
	const auth = { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' };
	const temp = await fetch(`${api}/projects`, {
		method: 'POST',
		headers: auth,
		body: JSON.stringify({
			name: `temp-snap-${Math.random().toString(36).slice(2, 8)}`,
			remote_url: '',
			class: 'small',
			expires_in_s: 7200
		})
	}).then((r) => r.json());
	await fetch(`${api}/projects/${temp.id}/snapshots`, {
		method: 'POST',
		headers: auth,
		body: '{}'
	});

	await page.goto(`/projects/${temp.id}/snapshots`);
	await expect(page.getByRole('checkbox', { name: 'Snapshot on stop' })).not.toBeChecked();
	const row = page.getByTestId('snapshot-row').first();
	await expect(row).toContainText(/\d+ (hours?|minutes)/);
	await expect(row).not.toContainText('kept');

	// An ordinary machine keeps both.
	const normal = await createProject(api, {
		name: 'normal-snap',
		remote_url: 'github.com/h/normal-snap'
	});
	await page.goto(`/projects/${normal.id}`);
	await expect(page.getByRole('checkbox', { name: 'Snapshot on stop' })).toBeChecked();
});
