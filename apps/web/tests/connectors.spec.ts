// Connectors on the dashboard (DECISIONS I-1834..I-1862): Settings →
// Connectors lists them with their status; the connect pages for Coolify,
// Grafana and AWS check before they save and show a refusal; a connector's
// page renames it, replaces its token, sets the env default, narrows the
// projects, sets standing grants, lists and revokes live grants, shows its
// history and its broken state with the fix, shows AWS's setup per scope,
// and disconnects behind a confirm; a project's page grants unasked and
// says "not on this host"; a grant question is answered on /questions.
// With REPOSE_SHOTS_DIR set, every state is captured at 1440 and 390,
// light and dark, at 1x (CLAUDE.md "Judge visuals at real size").
import { test, expect, type Page, type Locator } from '@playwright/test';
import { signIn, apiURLFromEnv, createProject, cleanSlate, addQuestion } from './helpers';

cleanSlate();

const auth = { Authorization: 'Bearer playwright', 'Content-Type': 'application/json' };

async function shots(page: Page, name: string, region?: Locator): Promise<void> {
	const dir = process.env.REPOSE_SHOTS_DIR;
	if (!dir) return;
	for (const width of [1440, 390]) {
		for (const scheme of ['light', 'dark'] as const) {
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await page.emulateMedia({ colorScheme: scheme });
			if (region) await region.evaluate((el) => el.scrollIntoView({ block: 'start' }));
			await page.screenshot({ path: `${dir}/connectors-${name}-${width}-${scheme}.png` });
		}
	}
	await page.setViewportSize({ width: 1280, height: 720 });
	await page.emulateMedia({ colorScheme: null });
}

async function admin(route: string, body: unknown): Promise<void> {
	const res = await fetch(`${process.env.FAKEAPI_ADMIN_URL}${route}`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(body)
	});
	if (!res.ok) throw new Error(`${route}: ${res.status} ${await res.text()}`);
}

async function api(path: string, init: RequestInit = {}): Promise<Response> {
	return fetch(`${apiURLFromEnv()}${path}`, { ...init, headers: auth });
}

const created: string[] = [];
test.afterAll(async () => {
	for (const name of ['coolify-prod', 'grafana', 'aws']) {
		await api(`/me/connectors/${name}`, { method: 'DELETE' });
	}
	for (const id of created) await api(`/projects/${id}`, { method: 'DELETE' });
});

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

test('connect, manage and disconnect connectors, grants and the project card', async ({ page }) => {
	test.setTimeout(240_000);
	const p = await createProject(apiURLFromEnv(), {
		name: 'connectors-app',
		remote_url: 'github.com/heracraft/connectors-app'
	});
	created.push(p.id);
	const p2 = await createProject(apiURLFromEnv(), {
		name: 'connectors-other',
		remote_url: 'github.com/heracraft/connectors-other'
	});
	created.push(p2.id);

	await page.goto('/settings/connectors');
	await expect(page.getByRole('heading', { name: 'Connectors', exact: true })).toBeVisible();
	await expect(page.getByTestId('connectors')).toHaveCount(0);

	// Coolify: a bad token is refused under the form and nothing is kept.
	await page.getByTestId('connect-coolify').click();
	await expect(page.getByRole('heading', { name: 'Connect Coolify' })).toBeVisible();
	await page.getByLabel('Coolify address').fill('https://dash.example.com');
	await page.getByLabel('Token').fill('bad-token');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page.getByTestId('connect-error')).toBeVisible();
	await expect(page).toHaveURL('/settings/connectors/connect/coolify');
	await shots(page, 'connect-coolify-refused');
	await page.getByLabel('Token').fill('cool-tok-1');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/coolify');
	await expect(page.getByRole('heading', { name: 'coolify', exact: true })).toBeVisible();
	expect(await page.content()).not.toContain('cool-tok-1');

	// Grafana, with both service accounts.
	await page.goto('/settings/connectors/connect/grafana');
	await page.getByLabel('Grafana address').fill('https://grafana.example.com');
	await page.getByLabel(/Viewer service account id/).fill('7');
	await page.getByLabel(/Editor service account id/).fill('8');
	await page.getByLabel('Token').fill('graf-tok');
	await shots(page, 'connect-grafana');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/grafana');

	// AWS: no role fields at connect; saved in setup with the template per
	// scope.
	await page.goto('/settings/connectors/connect/aws');
	await expect(page.getByLabel(/Viewer role ARN/)).toHaveCount(0);
	await expect(page.getByRole('listitem').first()).toBeVisible();
	await shots(page, 'connect-aws');
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page).toHaveURL('/settings/connectors/aws');
	await expect(page.getByTestId('connector-broken')).toContainText('Not set up yet');
	const setup = page.getByTestId('connector-setup');
	await expect(setup).toContainText('repose:connector:');
	await expect(setup).toContainText('AssumeRoleWithWebIdentity');
	await shots(page, 'aws-setup', setup);
	await expect(page.getByTestId('template-download')).toHaveAttribute(
		'download',
		'repose-aws.yaml'
	);
	// The steps are numbered on one screen, the ARN fields in the last; a
	// failed check's error clears once the roles are saved and work.
	await expect(page.getByTestId('aws-steps').getByRole('listitem')).toHaveCount(4);
	await page.getByRole('button', { name: 'Check again' }).click();
	await expect(page.getByTestId('check-note')).toBeVisible();
	await admin('/connector', { name: 'aws', check_passes: true });
	const arns = page.getByTestId('arns-form');
	await arns.getByLabel(/viewer role arn/i).fill('arn:aws:iam::123456789012:role/repose-viewer');
	await arns.getByLabel(/editor role arn/i).fill('arn:aws:iam::123456789012:role/repose-editor');
	await arns.getByRole('button').click();
	await expect(page.getByTestId('connector-broken')).toHaveCount(0);
	await expect(page.getByTestId('check-note')).toHaveCount(0);
	await expect(page.getByTestId('arns-ok')).toBeVisible();

	// The list with status.
	await page.goto('/settings/connectors');
	await expect(page.getByTestId('connectors')).toContainText('coolify');
	await expect(page.getByTestId('connectors')).toContainText('grafana');
	await shots(page, 'list');

	// Rename coolify, replace its token, the env default.
	await page.getByTestId('connector-coolify').click();
	await page.getByRole('button', { name: 'Rename' }).click();
	await page.getByLabel('New name').fill('coolify-prod');
	await page.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(page).toHaveURL('/settings/connectors/coolify-prod');
	await page
		.getByRole('region', { name: 'Manage' })
		.getByRole('button', { name: 'Replace token' })
		.click();
	await page.getByLabel('New token').fill('bad-again');
	await page.getByRole('button', { name: 'Replace', exact: true }).click();
	await expect(page.getByRole('alert')).toBeVisible();
	await page.getByLabel('New token').fill('cool-tok-2');
	await page.getByRole('button', { name: 'Replace', exact: true }).click();
	await expect(page.locator('[data-sonner-toast][data-type="success"]')).toBeVisible();
	await expect(page.getByLabel('New token')).toHaveCount(0);
	const envDefault = page.getByTestId('env-default');
	await expect(envDefault).toBeChecked();
	await envDefault.uncheck();
	await expect(envDefault).not.toBeChecked();
	await envDefault.check();

	// The project list and a standing grant: a summary until Change, the
	// list only while changing, closed by Save.
	await expect(page.getByTestId('project-list')).toHaveCount(0);
	const projSummary = page.getByTestId('projects-summary');
	await projSummary.getByRole('button', { name: 'Change' }).click();
	await page.getByLabel('Only some projects may use it').check();
	await page.getByTestId('project-list').getByLabel(p.name).check();
	const savedProjects = page.waitForResponse(
		(r) =>
			r.request().method() === 'PUT' && r.url().endsWith('/me/connectors/coolify-prod/projects')
	);
	await page.getByRole('button', { name: 'Save projects' }).click();
	expect((await savedProjects).ok()).toBe(true);
	await expect(page.getByTestId('project-list')).toHaveCount(0);
	await expect(projSummary).toContainText(p.name);
	await page.getByLabel('Project', { exact: true }).selectOption(p.id);
	await page.getByRole('button', { name: 'Add', exact: true }).click();
	await expect(page.getByTestId('standing')).toContainText(p.name);
	await shots(page, 'manage');
	// Narrowing to no project is refused; leaving the project off asks
	// first, naming the standing grant it pauses (customer review rv-web
	// P2-1, P2-2).
	await projSummary.getByRole('button', { name: 'Change' }).click();
	await page.getByTestId('project-list').getByLabel(p.name).uncheck();
	await page.getByRole('button', { name: 'Save projects' }).click();
	await expect(page.getByRole('alert')).toBeVisible();
	await expect(page.getByTestId('confirm-narrow')).toHaveCount(0);
	await page.getByTestId('project-list').getByLabel(p2.name).check();
	await page.getByRole('button', { name: 'Save projects' }).click();
	await expect(page.getByTestId('confirm-narrow')).toContainText(p.name);
	await shots(page, 'narrow-confirm', page.getByTestId('confirm-narrow'));
	await page.getByRole('button', { name: 'Keep them' }).click();
	await page.getByTestId('project-list').getByLabel(p2.name).uncheck();
	await page.getByTestId('project-list').getByLabel(p.name).check();

	// The project page: grant unasked, then revoke.
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('project-connectors');
	await expect(card).toContainText('coolify-prod');
	await card.getByRole('button', { name: 'Grant…' }).first().click();
	await card.getByRole('button', { name: 'Grant', exact: true }).click();
	await expect(card.getByTestId('project-connector-coolify-prod')).toContainText('Granted');
	await shots(page, 'project-card', card);

	// Live grants on the connector's page, revoke there, the history.
	await page.goto('/settings/connectors/coolify-prod');
	await expect(page.getByTestId('live-grants')).toContainText(p.name);
	await shots(page, 'live-grants', page.getByTestId('live-grants'));
	await page.getByTestId('live-grants').getByRole('button', { name: 'Revoke' }).click();
	await expect(page.getByTestId('grant-history')).toContainText('revoked');

	// Broken, with its fix.
	await admin('/connector', { name: 'coolify-prod', broken: true });
	await page.reload();
	await expect(
		page.getByTestId('connector-broken').getByRole('button', { name: 'Replace token' })
	).toBeVisible();
	await shots(page, 'broken');
	await page.getByTestId('connector-broken').getByRole('button', { name: 'Replace token' }).click();
	await page.getByLabel('New token').fill('cool-tok-3');
	await page.getByRole('button', { name: 'Replace', exact: true }).click();
	await expect(page.getByTestId('connector-broken')).toHaveCount(0);

	// Not on this host.
	await admin('/connector', { project_id: p.id, not_on_this_host: true });
	await page.goto(`/projects/${p.id}`);
	await expect(card.getByTestId('project-connector-coolify-prod')).toHaveAttribute(
		'data-state',
		'not_on_this_host'
	);
	await shots(page, 'not-on-this-host', card);
	await admin('/connector', { project_id: p.id, not_on_this_host: false });

	// A first grant question: no one-tap answer outside, Grant here.
	const q = await addQuestion(p.id, {
		agent: 'claude',
		text: 'Deploy the fix to staging',
		grant: 'grafana',
		scope: 'viewer',
		for_s: 7200
	});
	await page.goto('/questions');
	const row = page.locator(`[data-qid="${q.id}"]`);
	await expect(row.getByTestId('question-grant')).toContainText('grafana');
	await shots(page, 'grant-question', row);
	await row.getByTestId('question-grant-yes').click();
	await expect(page.getByText('Granted grafana').first()).toBeVisible();

	// Disconnect with its confirm; tokens the provider would not revoke are
	// named, and Disconnect anyway goes.
	await admin('/connector', { name: 'grafana', tokens_live: ['repose-c-g-1'] });
	await page.goto('/settings/connectors/grafana');
	await page.getByRole('button', { name: 'Disconnect…' }).click();
	await expect(page.getByTestId('confirm-disconnect')).toBeVisible();
	await shots(page, 'disconnect-confirm', page.getByTestId('confirm-disconnect'));
	await page.getByRole('button', { name: 'Disconnect', exact: true }).click();
	await expect(page.getByTestId('tokens-left')).toContainText('repose-c-g-1');
	await shots(page, 'disconnect-tokens-left', page.getByTestId('confirm-disconnect'));
	await page.getByRole('button', { name: 'Disconnect anyway' }).click();
	await expect(page).toHaveURL('/settings/connectors');
	await expect(page.getByTestId('connectors')).not.toContainText('grafana');
});
