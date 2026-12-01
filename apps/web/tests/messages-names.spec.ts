// The Messages box and the Agents card with two Claude Desktop sessions,
// and a message that did not go in (DECISIONS I-1784; rv-web P2-1, P2-3,
// P3-7). Two agents with no terminal and one name are told apart by when
// each started, in To, the Agents card, the field and the thread; a
// failed message says why under it after a reload, with the command that
// reaches a dialog as code with a Copy button; the Connect card's attach
// opens on the agent Messages writes to. AR_SHOTS=<dir> writes the
// captures at 1x, 1440 and 390, light and dark.
import { test, expect, type Locator, type Page } from '@playwright/test';
import {
	addEvents,
	apiURLFromEnv,
	cleanSlate,
	createProject,
	dropWaitingSay,
	says,
	setAgents,
	setSay,
	signIn
} from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

// Today, in the browser's (and this process's) zone, so the clock words
// are known.
const today = (h: number, m: number) => {
	const d = new Date();
	d.setHours(h, m, 0, 0);
	return d.toISOString();
};
const d1 = {
	agent: 'claude',
	window: '',
	state: 'idle',
	agent_id: 'a3e81b07c4d29f560',
	terminal: '',
	started_at: today(9, 12)
};
const d2 = {
	agent: 'claude',
	window: '',
	state: 'idle',
	agent_id: 'a7c00b07c4d29f111',
	terminal: '',
	started_at: today(10, 40)
};
const tmux = {
	agent: 'claude',
	window: 'claude',
	state: 'idle',
	agent_id: 'a1110b07c4d29f000',
	terminal: 'tmux:claude'
};

async function project(name: string, agents: Parameters<typeof setAgents>[1]) {
	const p = await createProject(apiURLFromEnv(), {
		name,
		remote_url: `github.com/heracraft/${name}`
	});
	await setAgents(p.id, agents);
	return p;
}

const convo = (page: Page) => page.getByTestId('conversation');
const mine = (page: Page) =>
	convo(page).getByRole('list', { name: 'Messages' }).locator('[data-from="you"]');

async function shoot(page: Page, name: string, target: Locator) {
	const dir = process.env.AR_SHOTS;
	if (!dir) return;
	for (const scheme of ['light', 'dark'] as const) {
		for (const width of [1440, 390]) {
			await page.emulateMedia({ colorScheme: scheme });
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			await target.scrollIntoViewIfNeeded();
			const over = await page.evaluate(
				() => document.documentElement.scrollWidth - window.innerWidth
			);
			expect(over, `${name} ${width} ${scheme} scrolls sideways`).toBeLessThanOrEqual(0);
			await page.screenshot({ path: `${dir}/${name}-${width}-${scheme}.png` });
		}
	}
	await page.emulateMedia({ colorScheme: 'light' });
	await page.setViewportSize({ width: 1280, height: 720 });
}

test('two Desktop sessions are told apart by when they started', async ({ page }) => {
	const p = await project('mn-two-desk', [tmux, d1, d2]);
	await setSay({ agents: ['claude'], reply: 'Reviewed the diff.', replyMs: 300 });
	await page.goto(`/projects/${p.id}`);

	const to = convo(page).getByLabel('To');
	// Each Desktop session is named by the time it started.
	const opts = to.locator('option');
	await expect(opts).toHaveCount(3);
	await expect(opts.nth(0)).not.toContainText(/\d\d:\d\d/);
	await expect(opts.nth(1)).toContainText('09:12');
	await expect(opts.nth(2)).toContainText('10:40');
	const noTerminal = page.getByTestId('agents-card').getByTestId('agent-no-terminal');
	await expect(noTerminal).toHaveCount(2);
	await expect(noTerminal.nth(0)).toContainText('09:12');
	await expect(noTerminal.nth(1)).toContainText('10:40');

	await to.selectOption(d2.agent_id);
	const field = convo(page).locator('textarea');
	await expect(field).toHaveAttribute('placeholder', /10:40/);
	await field.fill('review the diff');
	await field.press('Enter');
	await expect(mine(page).locator('[data-state="delivered"]')).toContainText('10:40');
	// The reply comes from that session, by its agent_id.
	await expect(
		convo(page).locator('[data-from="agent"]').filter({ hasText: 'Reviewed the diff.' })
	).toContainText('10:40', { timeout: 15_000 });
	const sent = (await says()).filter((s) => s.project_id === p.id);
	expect(sent.map((s) => [s.window, s.agent_id])).toEqual([['claude', d2.agent_id]]);
	await expect(page.locator('body')).not.toContainText(d2.agent_id);
	// After a reload the box goes back to the session the thread last spoke with.
	await page.reload();
	await expect(convo(page).getByLabel('To')).toHaveValue(d2.agent_id);
	await shoot(page, 'two-desk', convo(page));
	await shoot(page, 'two-desk-card', page.getByTestId('agents-card'));
	await setSay({ agents: ['claude'] });
});

test('a lone Desktop session is just claude', async ({ page }) => {
	const p = await project('mn-one-desk', [tmux, d1]);
	await page.goto(`/projects/${p.id}`);
	// Alone, it needs no time to tell it apart.
	const opts = convo(page).getByLabel('To').locator('option');
	await expect(opts).toHaveCount(2);
	await expect(opts.nth(1)).toContainText('claude');
	await expect(opts.nth(1)).not.toContainText('09:12');
	const noTerminal = page.getByTestId('agents-card').getByTestId('agent-no-terminal');
	await expect(noTerminal).toHaveCount(1);
	await expect(noTerminal).not.toContainText('09:12');
});

test('a dialog refusal gives the command as code, and Connect attaches to that window', async ({
	page
}) => {
	const p = await project('mn-dialog', [{ agent: 'agy', window: 'agy', state: 'idle' }]);
	await setSay({ agents: ['agy'], dialog: 'trust' });
	await page.goto(`/projects/${p.id}`);
	const connect = page.getByRole('region', { name: 'Connect' });
	await expect(connect).toContainText(`repose attach ${p.slug} -w agy`);

	const field = convo(page).getByLabel('Message for agy');
	await field.fill('hello');
	await field.press('Enter');
	await expect(convo(page).getByTestId('convo-error')).toContainText('agy');
	const copy = convo(page).getByRole('button', { name: 'Copy the repose attach command' });
	await expect(copy).toHaveCount(1);
	await expect(convo(page).locator('.code-copy pre')).toHaveText(`repose attach ${p.slug} -w agy`);
	await expect(field).toHaveValue('hello');
	await shoot(page, 'dialog-refusal', convo(page));

	// After a reload the thread says why under the message, once.
	await page.reload();
	await expect(mine(page).locator('[data-state="failed"]')).toContainText('agy');
	await expect(
		convo(page).getByRole('button', { name: 'Copy the repose attach command' })
	).toHaveCount(1);
	await setSay({ agents: ['claude'] });
});

test('a waiting message dropped at the end of a turn says why in Messages', async ({ page }) => {
	const p = await project('mn-dropped', [{ agent: 'claude', window: 'claude', state: 'working' }]);
	await setSay({ agents: ['claude'], state: 'waiting' });
	await page.goto(`/projects/${p.id}`);
	const field = convo(page).getByLabel('Message for claude');
	await field.fill('then run the tests');
	await field.press('Enter');
	await expect(mine(page).locator('[data-state="waiting"]')).toBeVisible();
	await dropWaitingSay(
		p.id,
		'claude',
		`claude is asking you a question in its terminal, so your message was not typed. Answer it with \`repose attach ${p.slug} -w claude\`, then send the message again`
	);
	await expect(mine(page).locator('[data-state="failed"]')).toContainText('claude', {
		timeout: 15_000
	});
	// The command is a copy block, not text in the sentence.
	await expect(mine(page).locator('[data-state="failed"]')).not.toContainText('`');
	await expect(mine(page).locator('.code-copy pre')).toHaveText(
		`repose attach ${p.slug} -w claude`
	);
	await shoot(page, 'dropped', convo(page));

	await setSay({ agents: ['claude'], state: 'waiting' });
	await field.fill('second');
	await field.press('Enter');
	await dropWaitingSay(p.id, 'claude', 'claude closed before your message went in');
	// The reason the test gave the drop.
	await expect(mine(page).last().locator('[data-state="failed"]')).toContainText(
		'claude closed before your message went in',
		{ timeout: 15_000 }
	);
	await setSay({ agents: ['claude'] });
});

test('replies from two Desktop sessions are named apart in the thread', async ({ page }) => {
	const p = await project('mn-replies', [d1, d2]);
	await addEvents(p.id, 2, {
		kinds: ['completed'],
		agents: ['claude'],
		agentIds: [d1.agent_id, d2.agent_id],
		summaries: ['first session done', 'second session done']
	});
	await page.goto(`/projects/${p.id}`);
	const items = convo(page).locator('[data-from="agent"]');
	await expect(items.filter({ hasText: 'first session done' })).toContainText('09:12');
	await expect(items.filter({ hasText: 'second session done' })).toContainText('10:40');
});

// rv-web pass 2 P3-1: the 10:40 session ends; its turns keep its name,
// and the survivor does not take it. A browser that never saw it run
// calls it "claude (ended)".
test('an ended Desktop session keeps its own name in the thread', async ({ page }) => {
	const p = await project('mn-ended', [tmux, d1, d2]);
	await setSay({ agents: ['claude'], reply: 'Reviewed the diff.', replyMs: 300 });
	await page.goto(`/projects/${p.id}`);
	await convo(page).getByLabel('To').selectOption(d2.agent_id);
	const field = convo(page).locator('textarea');
	await field.fill('review the diff');
	await field.press('Enter');
	const reply = convo(page)
		.locator('[data-from="agent"]')
		.filter({ hasText: 'Reviewed the diff.' });
	await expect(reply).toContainText('10:40', { timeout: 15_000 });

	await setAgents(p.id, [tmux, d1]);
	await page.reload();
	await expect(mine(page).locator('[data-state="delivered"]')).toContainText('10:40');
	await expect(reply).toContainText('10:40');
	// The survivor keeps its own name and does not take the ended one's.
	const opts = convo(page).getByLabel('To').locator('option');
	await expect(opts).toHaveCount(2);
	await expect(opts.nth(1)).toContainText('09:12');
	await expect(convo(page).getByLabel('To')).not.toContainText('10:40');
	await shoot(page, 'ended', convo(page));

	await page.evaluate((key) => localStorage.removeItem(key), `repose.agents.${p.id}`);
	await page.reload();
	await expect(mine(page).locator('[data-state="delivered"]')).toContainText('ended');
	await expect(reply).toContainText('ended');
	await setSay({ agents: ['claude'] });
});

// rv-web pass 2 P3-3: at 390 the To select shows all of its words; Send
// goes under it when the row is too narrow.
test('the To select is not cut at 390', async ({ page }) => {
	const p = await project('mn-narrow', [tmux, d1, { ...d2, state: 'needs_input' }]);
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(`/projects/${p.id}`);
	const to = convo(page).getByLabel('To');
	await to.selectOption(d2.agent_id);
	const cut = await to.evaluate((el: HTMLSelectElement) => {
		const cs = getComputedStyle(el);
		const ctx = document.createElement('canvas').getContext('2d')!;
		ctx.font = `${cs.fontWeight} ${cs.fontSize} ${cs.fontFamily}`;
		const text = el.options[el.selectedIndex].text;
		const room = el.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight) - 20;
		return { text, need: ctx.measureText(text).width, room };
	});
	expect(cut.text).toContain('10:40');
	expect(cut.text).toContain('needs input');
	expect(cut.need, JSON.stringify(cut)).toBeLessThanOrEqual(cut.room);
	await shoot(page, 'narrow-to', convo(page));
});

// rv-web pass 2 P3-4: a refusal is about the agent it came from; picking
// another clears it, and the text stays in view, unsent.
test('a refusal clears when To changes, and nothing is sent', async ({ page }) => {
	const p = await project('mn-switch', [
		{ agent: 'claude', window: 'claude', state: 'idle' },
		{ agent: 'codex', window: 'codex', state: 'idle' }
	]);
	await setSay({ agents: ['claude', 'codex'], dialog: 'trust' });
	await page.goto(`/projects/${p.id}`);
	const to = convo(page).getByLabel('To');
	await to.selectOption('claude');
	const field = convo(page).locator('textarea');
	await field.fill('run the tests');
	await field.press('Enter');
	await expect(convo(page).getByTestId('convo-error')).toContainText('claude');
	const before = (await says()).filter((s) => s.project_id === p.id).length;
	await to.selectOption('codex');
	await expect(convo(page).getByTestId('convo-error')).toHaveCount(0);
	await expect(field).toHaveValue('run the tests');
	await expect(field).toHaveAttribute('placeholder', /codex/);
	expect((await says()).filter((s) => s.project_id === p.id)).toHaveLength(before);
	await shoot(page, 'switch', convo(page));
	await setSay({ agents: ['claude'] });
});

// rv-web pass 2 P3-5: only the latest refusal keeps its instruction and
// copy block; older ones say what was in the way.
test('older refusals say what was in the way, the latest keeps the command', async ({ page }) => {
	const p = await project('mn-many', [{ agent: 'claude', window: 'claude', state: 'idle' }]);
	await page.goto(`/projects/${p.id}`);
	const field = convo(page).locator('textarea');
	for (const d of ['trust', 'mcp', 'question'] as const) {
		await setSay({ agents: ['claude'], dialog: d });
		await field.fill(`message at ${d}`);
		await field.press('Enter');
		await expect(convo(page).getByTestId('convo-error')).toBeVisible();
	}
	await page.reload();
	const items = mine(page);
	await expect(items).toHaveCount(3);
	// Each says what was in the way, and only the latest has the command.
	for (const i of [0, 1, 2]) {
		await expect(items.nth(i).locator('[data-state="failed"]')).toBeVisible();
	}
	await expect(items.nth(1)).toContainText('.mcp.json');
	expect(await items.nth(0).locator('[data-state="failed"]').textContent()).not.toBe(
		await items.nth(1).locator('[data-state="failed"]').textContent()
	);
	await expect(
		convo(page).getByRole('button', { name: 'Copy the repose attach command' })
	).toHaveCount(1);
	await expect(
		items.nth(2).getByRole('button', { name: 'Copy the repose attach command' })
	).toHaveCount(1);
	await shoot(page, 'many-refusals', convo(page));
	await setSay({ agents: ['claude'] });
});
