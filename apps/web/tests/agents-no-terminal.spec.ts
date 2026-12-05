// An agent outside any terminal repose can see (DECISIONS I-1676, I-1678,
// ENG-255): Claude Desktop's "Open in Claude" session. The Agents card
// lists it with "no terminal" where a window goes and its state. The
// message box sends to a Claude Code outside a terminal through its
// inbox, by its agent_id (I-1766), and leaves any other such agent out of
// its targets, saying why when it is the only agent. AR_SHOTS=<dir> also
// writes the captures the change was judged by, at 1x, 1440 and 390
// wide, light and dark.
import { test, expect, type Page } from '@playwright/test';
import {
	addEvents,
	apiURLFromEnv,
	createProject,
	says,
	setAgents,
	setSay,
	signIn,
	cleanSlate
} from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

async function project(name: string, agents: Parameters<typeof setAgents>[1]) {
	const p = await createProject(apiURLFromEnv(), {
		name,
		remote_url: `github.com/heracraft/${name}`
	});
	await setAgents(p.id, agents);
	return p;
}

const desktop = {
	agent: 'claude',
	window: '',
	state: 'working',
	agent_id: 'a3e81b07c4d29f560',
	terminal: ''
};

async function shoot(page: Page, name: string) {
	const dir = process.env.AR_SHOTS;
	if (!dir) return;
	for (const scheme of ['light', 'dark'] as const) {
		for (const width of [1440, 390]) {
			await page.emulateMedia({ colorScheme: scheme });
			await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
			const card = page.getByTestId('agents-card');
			await card.scrollIntoViewIfNeeded();
			await page.screenshot({ path: `${dir}/${name}-${width}-${scheme}.png` });
		}
	}
	await page.emulateMedia({ colorScheme: 'light' });
	await page.setViewportSize({ width: 1280, height: 720 });
}

test('a Desktop session shows on the Agents card with its state and no terminal', async ({
	page
}) => {
	const p = await project('nt-desktop', [desktop]);
	// Desktop's turn ended once already; guestd relays it under the
	// agent's name, so the thread has something to draw.
	await addEvents(p.id, 1, {
		kinds: ['completed'],
		agents: ['claude'],
		windows: ['claude'],
		summaries: ['Fixed the flaky checkout test.']
	});
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('agents-card');
	await expect(card).toContainText('claude');
	await expect(card.getByTestId('agent-no-terminal')).toBeVisible();
	await expect(card.locator('[data-agent-state="working"]')).toHaveText('working');
	// The box posts to its inbox, by its agent_id, and names it by its
	// agent (I-1766).
	await setSay({ agents: ['claude'] });
	const convo = page.getByTestId('conversation');
	const field = convo.getByLabel('Message for claude');
	await expect(field).toBeEnabled();
	// To is the Desktop session, keyed by its agent_id and named by its agent.
	const to = convo.getByTestId('convo-to');
	await expect(to).toHaveAttribute('data-key', desktop.agent_id);
	await expect(to).toContainText('claude');
	await field.fill('run the tests');
	await field.press('Enter');
	const mine = convo.getByRole('list', { name: 'Messages' }).locator('[data-from="you"]');
	await expect(mine.locator('[data-state="delivered"]')).toContainText('claude');
	const sent = (await says()).filter((s) => s.project_id === p.id);
	expect(sent).toHaveLength(1);
	expect(sent[0].window).toBe('claude');
	await expect(page.locator('body')).not.toContainText(desktop.agent_id);
	await shoot(page, 'desktop-alone');
});

// cr-say second pass P3-d: a Claude Code outside a terminal whose hooks
// gave no inbox socket is refused in the machine's words, not as an agent
// that stopped; the name keeps its lower case (rv-web P3-2).
test('a Claude Code with no inbox is refused in the machine words', async ({ page }) => {
	const p = await project('nt-noinbox', [desktop]);
	await page.goto(`/projects/${p.id}`);
	const field = page.getByTestId('conversation').getByLabel('Message for claude');
	await expect(field).toBeEnabled();
	// The machine lost its inbox after the page read the agents.
	await setSay({ agents: ['claude'], noInbox: [desktop.agent_id] });
	try {
		const refused = page.waitForResponse(
			(r) => r.request().method() === 'POST' && r.url().endsWith(`/projects/${p.id}/say`)
		);
		await field.fill('run the tests');
		await field.press('Enter');
		const { error } = await (await refused).json();
		expect(error.detail?.reason).toBe('no_agent');
		await expect(page.getByTestId('conversation').getByTestId('convo-error')).toContainText(
			error.message
		);
	} finally {
		await setSay({ agents: ['claude'] });
	}
});

// rv-web P3-3, I-1784: the machine says it has no inbox for that session,
// so the box does not offer it; with no other agent the box is off and
// says why.
test('a Claude Code whose machine has no inbox for it is not offered', async ({ page }) => {
	const p = await project('nt-noinbox-off', [
		{
			agent: 'claude',
			window: 'claude',
			state: 'idle',
			agent_id: 'a5f0c2e19b7d4a630',
			terminal: 'tmux:claude'
		},
		{ ...desktop, inbox: false }
	]);
	await page.goto(`/projects/${p.id}`);
	const convo = page.getByTestId('conversation');
	await expect(convo.getByLabel('To')).toHaveCount(0);
	await expect(convo.getByLabel('Message for claude')).toBeEnabled();
	await expect(page.getByTestId('agents-card').locator('li')).toHaveCount(2);
	await setAgents(p.id, [{ ...desktop, inbox: false }]);
	// With nothing in the thread and nobody to write to, Messages is not
	// drawn; one turn makes it draw, with its box off.
	await addEvents(p.id, 1, {
		kinds: ['completed'],
		agents: ['claude'],
		windows: ['claude'],
		summaries: ['Done.']
	});
	await page.reload();
	const field = convo.locator('textarea');
	await expect(field).toBeDisabled();
	await expect(field).toHaveAttribute('placeholder', /\bclaude\b/);
});

test('an agent other than Claude Code outside a terminal cannot take a message', async ({
	page
}) => {
	const p = await project('nt-codex', [{ ...desktop, agent: 'codex' }]);
	// With nothing in the thread and nobody to write to, Messages is not
	// drawn at all; one turn makes it draw, with its box off.
	await addEvents(p.id, 1, {
		kinds: ['completed'],
		agents: ['codex'],
		windows: ['codex'],
		summaries: ['Fixed the flaky checkout test.']
	});
	await page.goto(`/projects/${p.id}`);
	const field = page.getByTestId('conversation').locator('textarea');
	await expect(field).toBeDisabled();
	await expect(field).toHaveAttribute('placeholder', /\bcodex\b/);
});

test('beside a tmux agent, the box starts on the tmux one, and To picks either', async ({
	page
}) => {
	const p = await project('nt-mixed', [
		{
			agent: 'claude',
			window: 'claude',
			state: 'idle',
			agent_id: 'a5f0c2e19b7d4a630',
			terminal: 'tmux:claude'
		},
		{ ...desktop, state: 'idle' }
	]);
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('agents-card');
	await expect(card.locator('li')).toHaveCount(2);
	await expect(card.getByTestId('agent-no-terminal')).toHaveCount(1);
	const convo = page.getByTestId('conversation');
	await expect(convo.getByLabel('Message for claude')).toBeEnabled();
	const to = convo.getByLabel('To');
	// The tmux one by its window, the Desktop one by its agent_id; both named claude, idle.
	const options = to.locator('option');
	await expect(options).toHaveCount(2);
	expect(await options.evaluateAll((os) => os.map((o) => (o as HTMLOptionElement).value))).toEqual([
		'claude',
		desktop.agent_id
	]);
	for (const option of await options.all()) {
		await expect(option).toContainText('claude');
		await expect(option).toContainText('idle');
		await expect(option).not.toContainText(desktop.agent_id);
	}
	await expect(to).toHaveValue('claude');
	await to.selectOption(desktop.agent_id);
	await expect(to).toHaveValue(desktop.agent_id);
	await shoot(page, 'desktop-mixed');
});

test('an api that sends no agent_id reads as before', async ({ page }) => {
	const p = await project('nt-old', [{ agent: 'claude', window: 'claude-2', state: 'working' }]);
	await page.goto(`/projects/${p.id}`);
	const card = page.getByTestId('agents-card');
	await expect(card).toContainText('claude-2');
	await expect(card.getByTestId('agent-no-terminal')).toHaveCount(0);
});
