// A question an agent asked with repose-ask (DECISIONS I-245) shows in
// the "Waiting on you" card on the project page and on /questions, and is
// answered there: an option button, free text, or Dismiss (I-693). A
// question closed anywhere else leaves one line saying how. The rail's
// Questions place carries the count and each project's row turns amber
// (I-841). The fake api records what the dashboard sent.
import { test, expect, type Page } from '@playwright/test';
import {
	signIn,
	createProject,
	apiURLFromEnv,
	addQuestion,
	closeQuestion,
	setAgents,
	cleanSlate
} from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

async function questionsOf(projectId: string) {
	const res = await fetch(`${apiURLFromEnv()}/projects/${projectId}/questions`, {
		headers: { Authorization: 'Bearer playwright' }
	});
	expect(res.ok).toBe(true);
	return (await res.json()).questions as Array<{
		id: string;
		state: string;
		answer: string | null;
		answered_via: string | null;
		expires_at: string;
	}>;
}

test('no card without a pending question; an option button answers', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-app',
		remote_url: 'github.com/heracraft/ask-app'
	});
	await page.goto(`/projects/${p.id}`);
	await expect(page.getByRole('heading', { name: 'Connect' })).toBeVisible();
	await expect(page.getByTestId('questions')).toHaveCount(0);

	const q = await addQuestion(p.id, {
		agent: 'claude',
		text: 'Drop the legacy sessions table?',
		options: ['yes', 'no']
	});
	await page.reload();
	const card = page.getByRole('region', { name: 'Waiting on you' });
	await expect(card).toHaveAttribute('data-testid', 'questions');
	// The count is the rail's, once a screen; the card's head has none.
	await expect(card.locator('.hk-badge')).toHaveCount(0);
	const row = card.getByTestId('question');
	await expect(row).toContainText('claude');
	await expect(row).toContainText('just now');
	await expect(row.getByText('Drop the legacy sessions table?')).toBeVisible();
	// Short enough for 3 lines: no Show all.
	await expect(row.getByRole('button', { name: 'Show all' })).toHaveCount(0);
	await expect(row.getByRole('button', { name: 'no', exact: true })).toBeVisible();
	await row.getByRole('button', { name: 'yes', exact: true }).click();

	// The row collapses to one line: the question, muted, and the answer.
	// An answer from the dashboard does not say so (review r1 dash-r1-8).
	await expect(row.getByTestId('question-outcome')).toHaveText('Answered yes');
	await expect(row).toContainText('Drop the legacy sessions table?');
	await expect(card.getByRole('status')).toHaveText('Answered yes');
	await expect(row.getByRole('button')).toHaveCount(0);
	// The keyboard goes to the card's title, the last question gone.
	await expect(card.getByRole('heading', { name: 'Waiting on you' })).toBeFocused();
	const got = (await questionsOf(p.id)).find((x) => x.id === q.id);
	expect(got).toMatchObject({ state: 'answered', answer: 'yes', answered_via: 'dashboard' });
	// Then it leaves, and the card with it.
	await expect(page.getByTestId('questions')).toHaveCount(0, { timeout: 12_000 });
});

test('a free-text question takes a typed answer; Dismiss dismisses', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-text-app',
		remote_url: 'github.com/heracraft/ask-text-app'
	});
	const q1 = await addQuestion(p.id, {
		agent: 'codex',
		text: 'Which port should the dev server use?',
		timeout_s: 120
	});
	const q2 = await addQuestion(p.id, { agent: 'pi', text: 'Anything else before I push?' });
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	await expect(card.getByTestId('question')).toHaveCount(2);

	const first = card.locator(`[data-qid="${q1.id}"]`);
	const field = first.getByLabel('Your answer');
	await expect(first.getByRole('button', { name: 'Send' })).toBeDisabled();
	// Two minutes left: the row says so. Typing holds the question open
	// (I-1242): the api moves its expiry five minutes out, and the row
	// follows the api's answer.
	await expect(first.getByTestId('question-expiry')).toContainText(/\b[12]m\b/);
	// Shift+Enter breaks a line; Enter sends.
	await field.fill('4173');
	// Exactly 5m, on a fast machine or a slow one: the row reads the clock
	// when the api's new deadline arrives, rather than measuring it against
	// a tick up to 30 s old, which rounded up to "6m" (CI 44459107926).
	await expect(first.getByTestId('question-expiry')).toContainText(/\b5m\b/);
	// And the deadline the row is drawing is the api's own.
	const held = (await questionsOf(p.id)).find((x) => x.id === q1.id);
	expect(new Date(held!.expires_at).getTime() - Date.now()).toBeGreaterThan(4 * 60_000);
	await field.press('Shift+Enter');
	await expect(field).toHaveValue('4173\n');
	await field.press('Backspace');
	await field.press('Enter');
	await expect(first.getByTestId('question-outcome')).toHaveText('Answered 4173');
	await expect(first).toContainText('Which port should the dev server use?');
	// The keyboard goes on to the next question.
	const second = card.locator(`[data-qid="${q2.id}"]`);
	await expect(second.getByLabel('Your answer')).toBeFocused();

	const dismiss = second.getByRole('button', { name: 'Dismiss the question from pi' });
	await expect(dismiss).toHaveText('Dismiss');
	await dismiss.click();
	await expect(second.getByTestId('question-outcome')).toHaveText('Dismissed');

	const all = await questionsOf(p.id);
	expect(all.find((x) => x.id === q1.id)).toMatchObject({
		state: 'answered',
		answer: '4173',
		answered_via: 'dashboard'
	});
	expect(all.find((x) => x.id === q2.id)?.state).toBe('cancelled');
});

test('a question answered in the terminal says so, then leaves', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-term-app',
		remote_url: 'github.com/heracraft/ask-term-app'
	});
	const q1 = await addQuestion(p.id, { agent: 'claude', text: 'Which branch?' });
	const q2 = await addQuestion(p.id, {
		agent: 'codex',
		text: 'Keep the cache?',
		options: ['yes', 'no']
	});
	await page.clock.install();
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	await expect(card.getByTestId('question')).toHaveCount(2);

	await closeQuestion(q1.id, 'terminal');
	await closeQuestion(q2.id, 'withdrawn');
	// The card's poll finds both gone and asks the api how they closed.
	await page.clock.runFor(10_500);
	const viaTerminal = card.locator(`[data-qid="${q1.id}"]`);
	await expect(viaTerminal).toHaveAttribute('data-state', 'answered');
	await expect(viaTerminal.getByTestId('question-outcome')).toContainText('terminal');
	const withdrawn = card.locator(`[data-qid="${q2.id}"]`);
	await expect(withdrawn).toHaveAttribute('data-state', 'cancelled');
	await expect(withdrawn.getByTestId('question-outcome')).toBeVisible();
	await expect(withdrawn.getByTestId('question-outcome')).not.toHaveText('Dismissed');
	await page.clock.runFor(8_500);
	await expect(page.getByTestId('questions')).toHaveCount(0);
});

test('a question the api closed with no source does not say you dismissed it', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-gone-app',
		remote_url: 'github.com/heracraft/ask-gone-app'
	});
	const q = await addQuestion(p.id, { agent: 'claude', text: 'Still there?' });
	await page.clock.install();
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	await expect(card.getByTestId('question')).toHaveCount(1);
	// asker_gone, interrupted and a machine stop are a plain cancel (I-690).
	await closeQuestion(q.id, 'asker_gone');
	await page.clock.runFor(10_500);
	await expect(card.getByTestId('question')).toHaveAttribute('data-state', 'cancelled');
	await expect(card.getByTestId('question').getByTestId('question-outcome')).toBeVisible();
	await expect(card.getByTestId('question').getByTestId('question-outcome')).not.toHaveText(
		'Dismissed'
	);
});

test('a row closed elsewhere holds its place and focus until its line arrives', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-hold-app',
		remote_url: 'github.com/heracraft/ask-hold-app'
	});
	const q1 = await addQuestion(p.id, { agent: 'claude', text: 'Which port?' });
	const q2 = await addQuestion(p.id, { agent: 'codex', text: 'Which branch?' });
	await page.clock.install();
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	await expect(card.getByTestId('question')).toHaveCount(2);
	const field = card.locator(`[data-qid="${q2.id}"] textarea`);
	await field.fill('main');
	await expect(field).toBeFocused();

	// Hold the card's lookup of how the question closed.
	let release!: () => void;
	const held = new Promise<void>((r) => (release = r));
	let asked = false;
	await page.route(
		(u) => u.pathname.endsWith(`/projects/${p.id}/questions`) && !u.search,
		async (route) => {
			asked = true;
			await held;
			await route.continue();
		}
	);
	await closeQuestion(q2.id, 'terminal');
	await page.clock.runFor(10_500);
	await expect.poll(() => asked).toBe(true);
	// Still drawn as it was, the draft and the focus with it.
	await expect(card.getByTestId('question')).toHaveCount(2);
	await expect(card.locator(`[data-qid="${q2.id}"]`)).toHaveAttribute('data-state', 'pending');
	await expect(field).toHaveValue('main');
	await expect(field).toBeFocused();

	release();
	await expect(card.locator(`[data-qid="${q2.id}"]`).getByTestId('question-outcome')).toContainText(
		'terminal'
	);
	await expect(card.locator(`[data-qid="${q1.id}"] textarea`)).toBeFocused();
});

test('a long question is clamped with Show all; older ones from one window fold', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-long-app',
		remote_url: 'github.com/heracraft/ask-long-app'
	});
	await addQuestion(p.id, { agent: 'claude', text: 'An older question?' });
	const long = Array.from({ length: 12 }, (_, i) => `Sentence ${i + 1} of a long question.`).join(
		' '
	);
	await addQuestion(p.id, { agent: 'claude', text: long, options: ['go', 'wait'] });
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	// Two waiting, one row: the older is folded under the newer.
	await expect(card.getByRole('heading', { name: 'Waiting on you' })).toBeVisible();
	await expect(card.getByTestId('question')).toHaveCount(1);
	const fold = card.getByTestId('question-fold');
	await expect(fold).toContainText('1');
	await expect(fold).toContainText('claude');

	const row = card.getByTestId('question');
	const text = row.getByText(/^Sentence 1 /);
	const clampedHeight = (await text.boundingBox())?.height ?? 0;
	expect(clampedHeight).toBeLessThanOrEqual(3 * 24 + 1);
	await row.getByRole('button', { name: 'Show all' }).click();
	expect((await text.boundingBox())?.height ?? 0).toBeGreaterThan(clampedHeight);
	await expect(row.getByRole('button', { name: 'Show less' })).toHaveAttribute(
		'aria-expanded',
		'true'
	);

	await card.getByRole('button', { name: 'Show', exact: true }).click();
	await expect(card.getByTestId('question')).toHaveCount(2);
	await expect(card.getByTestId('question').nth(1)).toContainText('An older question?');
});

test('the fold names the window only where its row does', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-fold-app',
		remote_url: 'github.com/heracraft/ask-fold-app'
	});
	await addQuestion(p.id, { agent: 'claude', text: 'First?' });
	await addQuestion(p.id, { agent: 'claude', text: 'Second?' });
	// The fake names the window after the agent; give these one of their own.
	await page.route(
		(u) => u.pathname.endsWith(`/projects/${p.id}/questions`),
		async (route) => {
			const res = await route.fetch();
			const body = await res.json();
			for (const q of body.questions) q.window = 'shell';
			await route.fulfill({ response: res, json: body });
		}
	);
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	const row = card.getByTestId('question');
	const fold = card.getByTestId('question-fold');
	await expect(row).toContainText('shell');
	await expect(fold).toContainText('1');
	await expect(fold).toContainText('claude');
	await expect(fold).toContainText('shell');

	await page.setViewportSize({ width: 390, height: 844 });
	await expect(row.getByText('shell')).toBeHidden();
	await expect(fold.getByText(/shell/)).toBeHidden();
});

test('the expiry shows only in its last 10 minutes, in its own words', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'ask-expiry-app',
		remote_url: 'github.com/heracraft/ask-expiry-app'
	});
	await addQuestion(p.id, { agent: 'claude', text: 'Soon?', timeout_s: 9 * 60 });
	await addQuestion(p.id, { agent: 'codex', text: 'Later?', timeout_s: 3600 });
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	await expect(
		card.getByTestId('question').filter({ hasText: 'Soon?' }).getByTestId('question-expiry')
	).toContainText(/\b9m\b/);
	await expect(
		card.getByTestId('question').filter({ hasText: 'Later?' }).getByTestId('question-expiry')
	).toHaveCount(0);
});

test('the Agents card shows running for a heuristic-only agent and tolerates an unknown state', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'agents-running-app',
		remote_url: 'github.com/heracraft/agents-running-app'
	});
	await setAgents(p.id, [
		{ agent: 'aider', window: 'aider', state: 'running' },
		{ agent: 'claude', window: 'main', state: 'working' },
		{ agent: 'newagent', window: 'x', state: 'thinking_hard' }
	]);
	await page.goto(`/projects/${p.id}`);
	const agents = page.getByTestId('agents-card');
	const running = agents.getByRole('listitem').filter({ hasText: 'aider' });
	await expect(running.getByText('running', { exact: true })).toBeVisible();
	// A turn under way is marked as working (its pulsing dot); an agent
	// that is only running is not.
	await expect(running.locator('[data-agent-state="working"]')).toHaveCount(0);
	await expect(
		agents
			.getByRole('listitem')
			.filter({ hasText: 'claude' })
			.locator('[data-agent-state="working"]')
	).toHaveText('working');
	await expect(
		agents.getByRole('listitem').filter({ hasText: 'claude' }).locator('.hk-dot--busy')
	).toHaveCount(1);
	await expect(agents.getByRole('listitem').filter({ hasText: 'newagent' })).toContainText(
		'thinking hard'
	);
});

// Two lines a question (I-837): the question, then the agent and its age
// with the answer on the same line from 768px; options that fit sit at the
// end of the question's own line.
test('a short question with options answers on its own line at 1440', async ({ page }) => {
	await page.setViewportSize({ width: 1440, height: 900 });
	const p = await createProject(apiURLFromEnv(), {
		name: 'q-line-app',
		remote_url: 'github.com/heracraft/q-line-app'
	});
	await addQuestion(p.id, { agent: 'claude', text: 'Ship it?', options: ['yes', 'no'] });
	await addQuestion(p.id, { agent: 'codex', text: 'Which branch?' });
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('questions');
	const short = card.getByTestId('question').filter({ hasText: 'Ship it?' });
	const text = await short.getByText('Ship it?').boundingBox();
	const yes = await short.getByRole('button', { name: 'yes', exact: true }).boundingBox();
	if (!text || !yes) throw new Error('no question parts');
	expect(Math.abs(yes.y + yes.height / 2 - (text.y + text.height / 2))).toBeLessThan(8);
	expect(yes.x).toBeGreaterThan(text.x + text.width);

	const free = card.getByTestId('question').filter({ hasText: 'Which branch?' });
	const meta = await free.getByText('codex', { exact: true }).boundingBox();
	const field = await free.getByLabel('Your answer').boundingBox();
	if (!meta || !field) throw new Error('no free-text parts');
	expect(Math.abs(field.y + field.height / 2 - (meta.y + meta.height / 2))).toBeLessThan(8);
	// Two rows take at most 180px at 1440 (spec 2.4).
	const rows = await card
		.getByTestId('question')
		.evaluateAll((els) => els.reduce((n, el) => n + el.getBoundingClientRect().height, 0));
	expect(rows).toBeLessThanOrEqual(180);
});

/** Narrows the account's pending list to these questions; the suite shares one account. */
// onlyPending's handlers outlive a test's assertions; a request in flight
// as the context closes made route.fetch() throw before isClosed() was
// true (CI 46555648817, main 2dd7bd369). Unrouting before teardown drops
// those, and a route failure during a live test still fails.
test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

async function onlyPending(page: Page, ids: string[]) {
	// Agents at a terminal prompt count with the questions (I-1744); other
	// files' machines may have some, so the list shows none here.
	await page.route(/\/v1\/projects(\?[^/]*)?$/, async (route) => {
		if (page.isClosed() || route.request().method() !== 'GET') return route.fallback();
		try {
			const res = await route.fetch();
			const body = await res.json();
			const list = Array.isArray(body) ? body : body.projects;
			for (const pr of list ?? [])
				for (const a of pr.signals?.agents ?? []) if (a.state === 'needs_input') a.state = 'idle';
			await route.fulfill({ response: res, json: body });
		} catch (err) {
			if (page.isClosed()) return;
			throw err;
		}
	});
	await page.route(/\/questions\?state=pending$/, async (route) => {
		// The handler outlives the assertions. A pending-list request still
		// in flight as the test ends arrives here after the page has closed,
		// and route.fetch() then throws `Target page, context or browser has
		// been closed`, which reds the whole run from a fixture rather than
		// an assertion (CI 41534860432 on main at b55d17dd, this line).
		// Nothing is asserted here -- the handler only narrows a shared
		// account's pending list -- so a closed page means there is nothing
		// left to narrow. The rethrow matters: the error is swallowed ONLY
		// when the page is actually gone, so a genuine route failure during
		// a live test still fails (DECISIONS I-1016).
		if (page.isClosed()) return;
		try {
			const res = await route.fetch();
			const body = (await res.json()) as { questions: { id: string }[] };
			body.questions = body.questions.filter((q) => ids.includes(q.id));
			await route.fulfill({ response: res, json: body });
		} catch (err) {
			if (page.isClosed()) return;
			throw err;
		}
	});
}

// The count is on Questions, not Projects; the title says it to a
// background tab; the asking project's rail row turns amber (I-841).
test('the rail counts questions on Questions and marks the asking project', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'rail-ask-app',
		remote_url: 'github.com/heracraft/rail-ask-app'
	});
	const q1 = await addQuestion(p.id, {
		agent: 'claude',
		text: 'Rail one?',
		options: ['yes', 'no']
	});
	const q2 = await addQuestion(p.id, { agent: 'codex', text: 'Rail two?' });
	await onlyPending(page, [q1.id, q2.id]);
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.goto('/projects');
	const nav = page.getByRole('navigation', { name: 'Dashboard' });
	const questions = nav.getByRole('link', { name: 'Questions, 2 waiting' });
	await expect(questions).toHaveAttribute('href', '/questions');
	await expect(questions.getByTestId('pending-questions')).toHaveText('2');
	await expect(nav.getByRole('link', { name: 'Projects', exact: true })).toBeVisible();
	await expect(page).toHaveTitle('(2) Projects · repose');
	const rowLink = nav.getByRole('link', { name: `${p.name}, running, waiting on you` });
	// The rail lists 8 projects; an asking one sorts to the top.
	await expect(rowLink).toBeVisible();
	await expect(rowLink.locator('[data-tone="warn"]')).toHaveCount(1);

	await questions.click();
	await expect(page).toHaveURL('/questions');
	await expect(page.getByRole('heading', { level: 1, name: 'Questions' })).toBeVisible();
	await expect(page).toHaveTitle('(2) Questions · repose');
	await expect(questions).toHaveAttribute('aria-current', 'page');
	await closeQuestion(q1.id);
	await closeQuestion(q2.id);
});

// /questions: every waiting question under its project's name, count and
// state, answered in place; the answer then shows under Answered (I-841).
test('/questions groups by project and answers in place', async ({ page }) => {
	const api = apiURLFromEnv();
	const a = await createProject(api, { name: 'qpage-a', remote_url: 'github.com/h/qpage-a' });
	const b = await createProject(api, { name: 'qpage-b', remote_url: 'github.com/h/qpage-b' });
	const qa1 = await addQuestion(a.id, {
		agent: 'claude',
		text: 'Merge the docs PR?',
		options: ['yes', 'no']
	});
	const qa2 = await addQuestion(a.id, { agent: 'codex', text: 'Which test runner?' });
	const qb = await addQuestion(b.id, {
		agent: 'pi',
		text: 'Keep the cache dir?',
		options: ['keep', 'drop']
	});
	await onlyPending(page, [qa1.id, qa2.id, qb.id]);
	await page.goto('/questions');
	const card = page.getByTestId('questions');
	await expect(card.getByRole('heading', { name: 'Waiting on you' })).toBeVisible();
	await expect(card.getByTestId('question')).toHaveCount(3);
	// One head a project: its link, its count and its machine's state.
	// (Which leads is layoutQuestions', unit-tested in question-view.test.ts.)
	const heads = card.locator('.waiting-project');
	await expect(heads).toHaveCount(2);
	const headA = heads.filter({ has: page.getByRole('link', { name: a.name, exact: true }) });
	await expect(headA).toContainText('2 questions');
	await expect(headA).toContainText('running');
	await expect(headA.getByRole('link')).toHaveAttribute('href', `/projects/${a.id}`);
	const headB = heads.filter({ has: page.getByRole('link', { name: b.name, exact: true }) });
	await expect(headB).toContainText('1 question');

	const row = card.locator(`[data-qid="${qb.id}"]`);
	await row.getByRole('button', { name: 'keep', exact: true }).click();
	await expect(row.getByTestId('question-outcome')).toHaveText('Answered keep');
	const answered = page.getByRole('region', { name: 'Answered' });
	const done = answered.locator(`[data-qid="${qb.id}"]`);
	await expect(done.getByTestId('answered-outcome')).toHaveText('keep');
	await expect(done).toContainText('Keep the cache dir?');
	await expect(done.getByRole('link', { name: b.name })).toHaveAttribute(
		'href',
		`/projects/${b.id}`
	);
	await closeQuestion(qa1.id);
	await closeQuestion(qa2.id);
});

// Answered words each outcome as the closing line does, with where the
// answer came from, for the last 7 days only.
test('Answered names each outcome and where it came from', async ({ page }) => {
	const now = Date.now();
	const mk = (i: number, over: Record<string, unknown>) => ({
		id: `00000000-0000-4000-8000-${String(i).padStart(12, '0')}`,
		project_id: '00000000-0000-4000-9000-000000000001',
		project: 'alpha',
		agent: 'claude',
		window: 'claude',
		text: `Closed question ${i}?`,
		options: ['yes', 'no'],
		state: 'answered',
		answer: 'yes',
		answered_via: 'email',
		created_at: new Date(now - (i + 5) * 60_000).toISOString(),
		expires_at: new Date(now + 3600_000).toISOString(),
		answered_at: new Date(now - i * 60_000).toISOString(),
		...over
	});
	const all = [
		mk(1, {}),
		mk(2, { answered_via: 'terminal', answer: null }),
		mk(3, { state: 'cancelled', answer: null, answered_via: 'dashboard' }),
		mk(4, { answered_at: new Date(now - 8 * 86_400_000).toISOString() })
	];
	await page.route(/\/questions\?state=pending$/, (route) =>
		route.fulfill({ json: { questions: [] } })
	);
	await page.route(/\/questions\?state=all$/, (route) =>
		route.fulfill({ json: { questions: all } })
	);
	await page.goto('/questions');
	await expect(page.getByTestId('questions-empty')).toBeVisible();
	await expect(page).toHaveTitle('Questions · repose');
	const outcomes = page.getByRole('region', { name: 'Answered' }).getByTestId('answered-outcome');
	// The 8-day-old one is past the last 7 days.
	await expect(outcomes).toHaveCount(3);
	await expect(outcomes.nth(0)).toContainText('yes');
	await expect(outcomes.nth(0)).toContainText('email');
	await expect(outcomes.nth(1)).toContainText('terminal');
	await expect(outcomes.nth(2)).toHaveText('Dismissed');
	// A project not in the account's list keeps its name, unlinked.
	await expect(
		page.getByRole('region', { name: 'Answered' }).getByRole('link', { name: 'alpha' })
	).toHaveCount(0);
});

// ENG-54: on /questions, long questions wrap and expand cleanly on mobile
// (390px) and desktop without relying on hover-only title tooltips, and
// project names are not prematurely truncated.
test('long questions on /questions wrap and expand on mobile and desktop without clipping project names', async ({
	page
}) => {
	const now = Date.now();
	const longText =
		'Airbnb Software Engineering Intern (BS/MS), SF: the database migration adds a NOT NULL column on candidate_reviews without a default value, and 14 existing fixtures in test/integration omit it. Should I backfill the fixtures with an empty summary string, make the column nullable until the second release, or pause and wait for your schema review before continuing the branch? Final sentence to confirm full readability.';
	expect(longText.length).toBeGreaterThan(400);

	const pending = [
		{
			id: '00000000-0000-4000-8000-000000000201',
			project_id: '00000000-0000-4000-9000-000000000201',
			project: 'recruiting-platform',
			agent: 'claude',
			window: 'claude',
			text: longText,
			options: ['backfill', 'nullable'],
			state: 'pending',
			answer: null,
			answered_via: null,
			created_at: new Date(now - 3 * 60_000).toISOString(),
			expires_at: new Date(now + 3600_000).toISOString(),
			answered_at: null
		}
	];
	const all = [
		...pending,
		{
			id: '00000000-0000-4000-8000-000000000202',
			project_id: '00000000-0000-4000-9000-000000000201',
			project: 'recruiting-platform',
			agent: 'claude',
			window: 'claude',
			text: longText,
			options: ['backfill', 'nullable'],
			state: 'answered',
			answer: 'backfill',
			answered_via: 'dashboard',
			created_at: new Date(now - 26 * 3600_000).toISOString(),
			expires_at: new Date(now - 25 * 3600_000).toISOString(),
			answered_at: new Date(now - 25 * 3600_000).toISOString()
		},
		{
			id: '00000000-0000-4000-8000-000000000203',
			project_id: '00000000-0000-4000-9000-000000000202',
			project: 'notebook-workspace',
			agent: 'codex',
			window: 'codex',
			text: 'Keep the local SQLite fixture after running the migration tests?',
			options: ['yes', 'no'],
			state: 'answered',
			answer: 'yes',
			answered_via: 'cli',
			created_at: new Date(now - 4 * 3600_000).toISOString(),
			expires_at: new Date(now - 3 * 3600_000).toISOString(),
			answered_at: new Date(now - 3 * 3600_000).toISOString()
		}
	];

	await page.route(/\/questions\?state=pending$/, (route) =>
		route.fulfill({ json: { questions: pending } })
	);
	await page.route(/\/questions\?state=all$/, (route) =>
		route.fulfill({ json: { questions: all } })
	);

	const shotsDir = process.env.REPOSE_SHOTS_DIR;

	for (const width of [390, 1440]) {
		await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
		await page.goto('/questions');

		// Waiting on you: wraps cleanly and expands via Show all.
		const waitingRow = page.getByTestId('questions').getByTestId('question').first();
		const waitingText = waitingRow.locator('.qrow-text');
		await expect(waitingText).toBeVisible();
		const waitingClip = await waitingText.evaluate((el) => ({
			scrollW: el.scrollWidth,
			clientW: el.clientWidth,
			h: el.getBoundingClientRect().height
		}));
		expect(waitingClip.scrollW).toBeLessThanOrEqual(waitingClip.clientW + 1);
		await waitingRow.getByRole('button', { name: 'Show all' }).click();
		const waitingExpanded = (await waitingText.boundingBox())?.height ?? 0;
		expect(waitingExpanded).toBeGreaterThan(waitingClip.h);

		// Answered: no hover-only title, no horizontal clipping, expands via Show all.
		const ansRow = page
			.getByTestId('answered')
			.locator('[data-qid="00000000-0000-4000-8000-000000000202"]');
		const ansText = ansRow.getByTestId('answered-text');
		await expect(ansText).toBeVisible();
		await expect(ansText).not.toHaveAttribute('title', /.*/);
		const ansClip = await ansText.evaluate((el) => ({
			scrollW: el.scrollWidth,
			clientW: el.clientWidth,
			h: el.getBoundingClientRect().height
		}));
		expect(ansClip.scrollW).toBeLessThanOrEqual(ansClip.clientW + 1);
		const showAll = ansRow.getByRole('button', { name: 'Show all' });
		await expect(showAll).toBeVisible();
		await showAll.click();
		await expect(ansRow.getByRole('button', { name: 'Show less' })).toHaveAttribute(
			'aria-expanded',
			'true'
		);
		const ansExpanded = (await ansText.boundingBox())?.height ?? 0;
		expect(ansExpanded).toBeGreaterThan(ansClip.h);

		// Project name is not truncated to "recrui…".
		const projectEl = ansRow.locator('.arow-project');
		const projClip = await projectEl.evaluate((el) => ({
			text: el.textContent,
			scrollW: el.scrollWidth,
			clientW: el.clientWidth
		}));
		expect(projClip.text).toBe('recruiting-platform');
		expect(projClip.scrollW).toBeLessThanOrEqual(projClip.clientW + 1);

		// No horizontal page overflow.
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
			width
		);

		if (shotsDir) {
			for (const scheme of ['light', 'dark'] as const) {
				await page.emulateMedia({ colorScheme: scheme });
				await page.screenshot({ path: `${shotsDir}/questions-${width}-${scheme}.png` });
			}
			await page.emulateMedia({ colorScheme: null });
		}
	}
});

// I-1744: a permission prompt notifies nobody, so /questions lists the
// agents waiting at a prompt in their terminal under "Waiting on you",
// as `repose questions` does, each with a way to the project's Messages;
// the rail's count and the page title count them too.
test('agents at a terminal prompt wait on you on /questions, in the count and the title', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'prompt-app',
		remote_url: 'github.com/heracraft/prompt-app'
	});
	// The suite shares one account: other files may leave questions or
	// prompts, so the count is read before and compared after.
	await page.goto('/questions');
	await expect(page.getByTestId('questions')).toBeVisible();
	const before = Number(/^\((\d+)\)/.exec(await page.title())?.[1] ?? 0);
	await setAgents(p.id, [
		{ agent: 'claude', window: 'claude-2', state: 'needs_input' },
		{ agent: 'codex', window: 'codex', state: 'working' }
	]);
	await page.reload();
	const card = page.getByTestId('questions');
	await expect(card.getByRole('heading', { name: 'Waiting on you' })).toBeVisible();
	await expect(card.getByTestId('questions-empty')).toHaveCount(0);
	const section = card.getByTestId('at-prompt');
	await expect(section).toBeVisible();
	const row = section.getByRole('listitem').filter({ hasText: 'prompt-app' });
	await expect(row).toHaveCount(1);
	await expect(row).toContainText('claude-2');
	await expect(row.getByRole('link', { name: 'Answer in Messages' })).toHaveAttribute(
		'href',
		`/projects/${p.id}?to=claude-2#messages`
	);
	await expect(
		page.getByRole('link', { name: `Questions, ${before + 1} waiting` }).first()
	).toBeVisible();
	await expect(page).toHaveTitle(new RegExp(`^\\(${before + 1}\\) Questions`));
	await setAgents(p.id, [{ agent: 'claude', window: 'claude-2', state: 'idle' }]);
	await page.reload();
	await expect(page.getByTestId('questions')).toBeVisible();
	await expect(row).toHaveCount(0);
	await expect(page).toHaveTitle(
		before > 0 ? new RegExp(`^\\(${before}\\) Questions`) : /^Questions/
	);
});

// Review F4 (ENG-259, I-1766, I-1784): an agent at a prompt outside any
// terminal is answered in Messages only when a message can reach it (a
// Claude Code with an inbox), and the link opens the box on that agent;
// one a message cannot reach says where to answer instead.
test('an agent outside any terminal at a prompt is answered where a message reaches it', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'prompt-desk',
		remote_url: 'github.com/heracraft/prompt-desk'
	});
	await setAgents(p.id, [
		// A window's agent first, so the box would pick it unless told; a
		// window named claude at a prompt too, which once shared the
		// windowless claude's row key and failed the page.
		{ agent: 'codex', window: 'codex', state: 'idle' },
		{ agent: 'claude', window: 'claude', state: 'needs_input' },
		{
			agent: 'claude',
			window: '',
			agent_id: 'a5d1e2f3a4b5c6d7e',
			inbox: true,
			state: 'needs_input',
			started_at: '2026-11-30T08:00:00Z'
		},
		{
			agent: 'gemini',
			window: '',
			agent_id: 'a6e2f3a4b5c6d7e8f',
			state: 'needs_input',
			started_at: '2026-11-30T08:01:00Z'
		}
	]);
	await page.goto('/questions');
	const section = page.getByTestId('questions').getByTestId('at-prompt');
	const desk = section
		.getByRole('listitem')
		.filter({ has: page.locator('a[href*="to=a5d1e2f3a4b5c6d7e"]') });
	await expect(desk).toHaveCount(1);
	await expect(desk).toContainText('prompt-desk');
	await expect(desk.getByRole('link', { name: 'Answer in Messages' })).toHaveAttribute(
		'href',
		`/projects/${p.id}?to=a5d1e2f3a4b5c6d7e#messages`
	);
	const gem = section
		.getByRole('listitem')
		.filter({ hasText: 'gemini' })
		.filter({ hasText: 'prompt-desk' });
	await expect(gem).toHaveCount(1);
	await expect(gem.getByRole('link')).toHaveCount(0);

	await desk.getByRole('link', { name: 'Answer in Messages' }).click();
	await expect(page).toHaveURL(new RegExp(`/projects/${p.id}\\?to=a5d1e2f3a4b5c6d7e#messages$`));
	await expect(page.locator('#convo-to')).toHaveValue('a5d1e2f3a4b5c6d7e');
	await setAgents(p.id, []);
});
