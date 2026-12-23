// Drives the whole journey in a headless browser and keeps a 1x capture of
// every chapter, and of what a person does in it, at 1440x900, 1920x1080 and
// 390x844, light and dark. It clicks the strip and the app the way a person would:
// nothing is set from outside but the viewport and the colour scheme.
//
//   node shots.mjs OUT_DIR [--web PORT] [--only 1440-light] [--chapter N]
//
// A goal is its lead's thread, in the centre: every chapter with a goal lands
// on the goal's page, at 390 as at 1440.
//
// It ends with the strip's own checks: a jump, a step back, and a reload
// each land on the chapter they name.
import { chromium } from '@playwright/test';
import fs from 'node:fs';
import path from 'node:path';

const args = process.argv.slice(2);
const flag = (name, fallback) => {
	const i = args.indexOf(name);
	return i >= 0 ? args.splice(i, 2)[1] : fallback;
};
const web = flag('--web', '5790');
const only = flag('--only', '');
const onlyChapter = Number(flag('--chapter', '0'));
const out = args[0] || 'shots';
const base = `http://127.0.0.1:${web}`;
fs.mkdirSync(out, { recursive: true });

const VIEWS = [
	{ name: '1440', width: 1440, height: 900 },
	{ name: '1920', width: 1920, height: 1080 },
	{ name: '390', width: 390, height: 844 }
];
const SCHEMES = ['light', 'dark'];
const STORY_GOAL = (await (await fetch(`${base}/api/v1/__journey`)).json()).goal;

const problems = [];
const note = (what) => {
	problems.push(what);
	console.log(`  ! ${what}`);
};

async function run(view, scheme) {
	const tag = `${view.name}-${scheme}`;
	const phone = view.width < 720;
	const browser = await chromium.launch();
	const ctx = await browser.newContext({ viewport: { width: view.width, height: view.height }, colorScheme: scheme, deviceScaleFactor: 1 });
	const page = await ctx.newPage();
	page.on('pageerror', (e) => note(`${tag}: page error: ${String(e).slice(0, 200)}`));
	const app = page.frameLocator('iframe');
	const shot = async (name) => {
		await page.screenshot({ path: path.join(out, `${name}-${tag}.png`) });
		console.log(`  ${name}-${tag}.png`);
	};
	/** A step a person would take; a miss is written down and the journey goes on. */
	const act = async (what, fn) => {
		try {
			await fn();
			return true;
		} catch (e) {
			note(`${tag}: ${what}: ${String(e.message || e).split('\n')[0].slice(0, 180)}`);
			return false;
		}
	};
	const settle = (ms) => page.waitForTimeout(ms);
	const chapter = async (n) => {
		const started = Date.now();
		if (page.url().startsWith(base) && (await page.locator(`a[data-n="${n}"]`).count())) {
			// On a phone the strip shows the current chapter alone; the arrows move.
			if (await page.locator(`a[data-n="${n}"]`).isVisible()) await page.locator(`a[data-n="${n}"]`).click();
			else await page.evaluate((to) => document.querySelector(`a[data-n="${to}"]`).click(), n);
		} else {
			await page.goto(`${base}/#${n}`);
		}
		await page.locator(`a[data-n="${n}"][aria-current="step"]`).waitFor({ timeout: 15_000 });
		// The app has painted once its composer or its inbox is there.
		await app.locator('textarea, .mob-thread-row, [data-testid="mob-goal-row"], .mob-inbox, nav, main').first().waitFor({ timeout: 30_000 }).catch(() => note(`${tag}: chapter ${n}: the app did not paint`));
		return started;
	};
	const want = (n) => !onlyChapter || onlyChapter === n;
	/** Asks this browser's own story whether a thread's last turn answered what the person wrote. */
	const answered = async (threadId, said, what) => {
		for (let i = 0; i < 40; i += 1) {
			const last = await page.evaluate(async (tid) => {
				const { thread } = await (await fetch(`/api/v1/machines/tally/threads/${tid}`)).json();
				const t = thread.turns[thread.turns.length - 1];
				return { prompt: t.prompt, reply: t.assistant_md, streaming: t.streaming };
			}, threadId);
			if (last.prompt === said && last.reply) return true;
			await settle(200);
		}
		note(`${tag}: ${what}`);
		return false;
	};
	const panel = app.locator('[data-testid="goal-panel"]');
	const list = app.locator('[data-testid="goal-list"]');
	const composer = app.locator('textarea.composer-input, .composer-wrap textarea').first();
	/** On a phone the goal is one step from the inbox: the row at the top of its group. */
	const toInbox = async () => {
		await app.locator('.mob-back-btn').first().click({ timeout: 5000 });
		await app.locator('[data-testid="mob-goal-row"]').waitFor({ timeout: 5000 });
	};
	/** The goal's page: where a chapter lands. From anywhere else, the goal's name leads there. */
	const toGoal = async () => {
		if (await panel.isVisible().catch(() => false)) return;
		if (phone) {
			if (!(await app.locator('[data-testid="mob-goal-row"]').isVisible().catch(() => false))) await toInbox();
			await app.locator('[data-testid="mob-goal-row"]').click({ timeout: 5000 });
		} else {
			await app.locator('.rail-group-goal-link', { hasText: 'Pay invoices by card' }).first().click({ timeout: 5000 });
		}
		await panel.waitFor({ timeout: 5000 });
	};
	/** A step of the goal, opened in place: its thread and its proof are behind the press. */
	const openStep = async (title) => {
		const row = panel.locator('[data-testid="goal-step"]', { hasText: title }).first();
		const press = row.locator('button[aria-expanded]').first();
		if ((await press.getAttribute('aria-expanded')) !== 'true') await press.click({ timeout: 5000 });
		return row;
	};
	/** The goal's one menu: the header's on a desk, the sheet on a phone. */
	const goalMenu = async (item) => {
		await app.getByRole('button', { name: phone ? 'More actions' : 'Goal actions' }).first().click({ timeout: 5000 });
		if (item) await app.getByRole('menuitem', { name: item, exact: true }).click({ timeout: 5000 });
	};
	/** All goals: the header's crumb, and on a phone the header's menu. */
	const toAllGoals = async () => {
		if (phone) {
			await app.getByRole('button', { name: 'More actions' }).first().click({ timeout: 5000 });
			await app.getByRole('menuitem', { name: 'All goals' }).click({ timeout: 5000 });
		} else {
			await app.locator('[data-testid="goals-crumb"]').click({ timeout: 5000 });
		}
		await list.waitFor({ timeout: 5000 });
	};
	/** What the page shows without scrolling: the brief's "ordinary chapter" rule at 1440. */
	const inView = async (what, locator) => {
		if (view.width !== 1440) return;
		const n = await locator.count();
		for (let i = 0; i < n; i += 1) {
			const box = await locator.nth(i).boundingBox();
			if (!box || box.y + box.height > view.height || box.y < 0) {
				note(`${tag}: ${what} ${i + 1} of ${n} is not in view without scrolling`);
				return;
			}
		}
	};

	console.log(`${tag}`);

	if (want(1)) {
		await chapter(1);
		await settle(800);
		await shot('01-morning');
		if (phone) {
			await act('go to the inbox', () => app.locator('.mob-back-btn').first().click({ timeout: 5000 }));
			await settle(500);
			await shot('01b-morning-inbox');
		}
	}

	if (want(2)) {
		await chapter(2);
		await settle(500);
		await act('open New goal', async () => {
			if (phone) {
				// A phone has no rail: New goal is in the command palette.
				await app.locator('.mob-back-btn').first().click({ timeout: 5000 });
				await settle(400);
				await app.locator('button[aria-label*="earch" i], button[title*="earch" i]').first().click({ timeout: 5000 });
				await app.locator('input:visible').first().fill('new goal');
				await settle(300);
			} else {
				await app.getByRole('button', { name: 'View options' }).click({ timeout: 5000 });
			}
			await app.getByText(/^new goal$/i).first().click({ timeout: 5000 });
			await app.locator('#start-goal-text').waitFor({ timeout: 5000 });
		});
		await settle(400);
		await shot('02a-new-goal');
		const started = await act('type the goal and start it', async () => {
			await app.locator('#start-goal-text').fill(STORY_GOAL, { timeout: 5000 });
			await shot('02b-goal-typed');
			await app.getByRole('dialog').getByRole('button', { name: /^start/i }).click({ timeout: 5000 });
		});
		if (started) {
			// No steps yet: the page shows the lead's live work where the steps will be.
			await settle(1200);
			await shot('02c-just-started');
			await page.locator('a[data-n="3"][aria-current="step"]').waitFor({ timeout: 5000 }).catch(() => note(`${tag}: the strip did not move to chapter 3 when the goal started`));
			await settle(2600);
			await shot('02d-it-plays-on');
		}
	}

	if (want(3)) {
		const t0 = await chapter(3);
		await shot('03a-the-lead-reads');
		await panel.getByText('Checkout session endpoint').first().waitFor({ timeout: 12_000 }).catch(() => note(`${tag}: chapter 3: the steps never appeared on the page`));
		console.log(`  chapter 3: the steps show ${Date.now() - t0} ms after the click`);
		await settle(2200);
		await shot('03-steps-and-workers');
		await inView('chapter 3: step', panel.locator('[data-testid="goal-step"]'));
		if (phone) {
			await act('go to the inbox', toInbox);
			await settle(400);
			await shot('03b-inbox');
		} else {
			// With room, the goal's steps stand beside the worker's thread, and the strip gives way.
			const beside = app.locator('[data-testid="goal-beside"]');
			await act('open a worker from its step', async () => {
				await (await openStep('Payments table and migration')).getByRole('button', { name: 'Open thread' }).click({ timeout: 5000 });
				await beside.waitFor({ timeout: 5000 });
				if (await app.locator('[data-testid="goal-strip"]').isVisible()) throw new Error('the strip and the steps beside the thread both show');
				if ((await beside.locator('[aria-current="true"]').count()) !== 1) throw new Error('the open thread\'s step is not the one marked');
			});
			await settle(500);
			await shot('03b-a-worker-with-its-goal-beside');
			await act('open Machine: the steps give way to the strip', async () => {
				await app.getByRole('button', { name: /^Machine|Open machine/ }).first().click({ timeout: 5000 });
				await app.locator('[data-testid="goal-strip"]').waitFor({ state: 'visible', timeout: 5000 });
				await settle(400);
				await shot('03c-a-worker-under-its-strip');
				await app.getByRole('button', { name: /^Machine|Open machine/ }).first().click({ timeout: 5000 });
				await beside.waitFor({ timeout: 5000 });
			});
			await act('go back by the goal\'s name', async () => {
				await beside.getByRole('button', { name: /back to the goal/i }).click({ timeout: 5000 });
				await panel.waitFor({ timeout: 5000 });
			});
		}
	}

	if (want(4)) {
		const t0 = await chapter(4);
		await panel.getByText(/part of an invoice/i).first().waitFor({ timeout: 12_000 }).catch(() => note(`${tag}: chapter 4: the question is not on the goal's page`));
		console.log(`  chapter 4: the question shows ${Date.now() - t0} ms after the click`);
		await settle(600);
		await shot('04a-waits-on-you');
		await inView('chapter 4: the question', panel.locator('[data-goal-card]'));
		await inView('chapter 4: step', panel.locator('[data-testid="goal-step"]'));
		await inView('chapter 4: decision', panel.locator('.gp-dec'));
		if (await app.locator('textarea').count() > 1) note(`${tag}: chapter 4: more than one field to type in`);
		const answered = await act('answer the question on the page', async () => {
			await panel.getByText('Full balance only').first().click({ timeout: 5000 });
			await panel.getByRole('button', { name: /submit/i }).first().click({ timeout: 5000 });
		});
		if (answered) {
			await settle(4200);
			await shot('04b-answered');
		}
	}

	if (want(5)) {
		await chapter(5);
		await settle(1200);
		await shot('05a-after-a-night');
		await inView('chapter 5: step', panel.locator('[data-testid="goal-step"]'));
		await inView('chapter 5: new decision', panel.locator('[data-testid="goal-new"] + .gp-decs .gp-dec'));
		if (phone) {
			await act('scroll to what was decided', async () => {
				await panel.getByText('Amounts stay integer cents').first().scrollIntoViewIfNeeded({ timeout: 5000 });
			});
			await settle(300);
			await shot('05b-decided');
		}
		const stepY = async () => (await panel.locator('[data-testid="goal-step"]').first().boundingBox())?.y ?? 0;
		const yBefore = await stepY();
		await act('open a commit proof beside the page', async () => {
			await (await openStep('Payments table and migration')).getByRole('button', { name: /4c1e9a7/ }).click({ timeout: 5000 });
			await app.getByText('CREATE TABLE payments').first().waitFor({ timeout: 5000 });
			// Beside the page on a desk; a pane of its own on a phone.
			if (!phone) await panel.getByText('Open the pull request').first().waitFor({ timeout: 2000 });
		});
		await settle(500);
		await shot('05c-commit-open');
		if (!phone && Math.abs((await stepY()) - yBefore) > 1) note(`${tag}: chapter 5: the steps moved ${Math.round((await stepY()) - yBefore)}px down when the right pane opened`);
		await act('close the commit', async () => {
			if (phone) await app.locator('.mob-back-btn').first().click({ timeout: 5000 });
			else await app.getByRole('button', { name: 'Close panel' }).first().click({ timeout: 5000 });
			await panel.getByText('Receipt email').first().waitFor({ timeout: 5000 });
		});
		await act('open a file proof beside the page', async () => {
			await (await openStep('Receipt email')).getByRole('button', { name: /receipt\.html/ }).click({ timeout: 5000 });
		});
		await settle(1200);
		await shot('05d-file-open');
		await act('close the file', async () => {
			if (phone) await app.locator('.fi-mob-back').first().click({ timeout: 5000 });
			else await app.getByRole('button', { name: /close/i }).last().click({ timeout: 5000 });
			await panel.getByText('Steps').first().waitFor({ timeout: 5000 });
		});
		if (!phone) {
			await act('open Preview beside the page', async () => {
				await app.getByRole('button', { name: /^Preview/ }).first().click({ timeout: 5000 });
				await panel.getByText('Open the pull request').first().waitFor({ timeout: 2000 });
			});
			await settle(900);
			await shot('05e-preview-beside');
			await act('close Preview', () => app.getByRole('button', { name: /^Preview/ }).first().click({ timeout: 5000 }));
		}
		await act('open the page the lead names, in Preview', async () => {
			await panel.locator('[data-testid="goal-open"]:visible').first().click({ timeout: 5000 });
			await app.frameLocator('.ws-preview-iframe').getByRole('button', { name: 'Pay by card' }).waitFor({ timeout: 8000 });
			await settle(300);
			await shot('05g-the-page-it-made');
			if (phone) await app.locator('.mob-back-btn').first().click({ timeout: 5000 });
			else await app.getByRole('button', { name: /^Preview/ }).first().click({ timeout: 5000 });
		});
		await act('open the goal\'s menu', async () => {
			await goalMenu();
			await settle(300);
			await shot('05h-menu');
			await page.keyboard.press('Escape');
		});
		await act('open the lead’s log and go back', async () => {
			await panel.getByRole('button', { name: 'Log', exact: true }).click({ timeout: 5000 });
			await app.getByText(/Step 5 is done/).first().waitFor({ timeout: 5000 });
			await settle(500);
			await shot('05f-the-leads-log');
			await panel.getByRole('button', { name: 'Back to the goal' }).click({ timeout: 5000 });
			await panel.getByText('Steps').first().waitFor({ timeout: 5000 });
		});
	}

	if (want(6)) {
		await chapter(6);
		await settle(800);
		const paused = await act('pause the goal', async () => {
			await panel.getByRole('button', { name: /^pause/i }).first().click({ timeout: 5000 });
		});
		if (paused) {
			await settle(2600);
			await shot('06a-paused');
			await act('write to the paused lead', async () => {
				// One field, the thread's own, and it goes to the lead.
				await composer.fill('Is the receipt in English only?', { timeout: 5000 });
				await composer.press('Enter');
			});
			await answered('g1-lead', 'Is the receipt in English only?', 'chapter 6: the paused lead did not answer');
			await settle(300);
			await panel.locator('[data-testid="goal-exchange"]').getByText('Is the receipt in English only?').waitFor({ timeout: 5000 }).catch(() => note(`${tag}: chapter 6: what you said is not on the page`));
			await shot('06b-the-paused-lead-answers');
			await act('resume the goal', async () => {
				await panel.getByRole('button', { name: /^resume/i }).first().click({ timeout: 5000 });
			});
			await settle(3200);
			await shot('06c-resumed');
			// The other way out of a pause: remove the report, resume into a goal where nothing runs, and say Continue.
			await chapter(6);
			await act('pause, then remove the report that waits', async () => {
				await panel.getByRole('button', { name: /^pause/i }).first().click({ timeout: 5000 });
				await settle(2400);
				await app.getByRole('button', { name: /remove/i }).first().click({ timeout: 5000 });
				await settle(300);
				await shot('06d-remove-asks-first');
				await app.getByRole('dialog').getByRole('button', { name: /remove/i }).last().click({ timeout: 5000 });
			});
			await act('resume into a goal where nothing runs', async () => {
				await panel.getByRole('button', { name: /^resume/i }).first().click({ timeout: 5000 });
				await panel.getByText('Nothing is running').first().waitFor({ timeout: 6000 });
			});
			await settle(400);
			await shot('06e-nothing-is-running');
			await act('press Continue', async () => {
				await panel.getByRole('button', { name: 'Continue' }).click({ timeout: 5000 });
			});
			await answered('g1-lead', 'Continue with the goal.', 'chapter 6: Continue did not move the goal on').catch(() => {});
			await settle(3200);
			await shot('06f-continued');
		} else {
			await shot('06-pause');
		}
	}

	if (want(7)) {
		await chapter(7);
		await settle(3600);
		await shot('07a-held-at-80');
		await act('open Change on the state line', async () => {
			await panel.getByRole('button', { name: 'Change', exact: true }).click({ timeout: 5000 });
		});
		await settle(500);
		await shot('07b-change');
		await act('send a message of your own', async () => {
			// On a phone, to the lead from its page; on a desk, in a thread outside the goal.
			if (!phone) await app.getByText('CSV export times out').first().click({ timeout: 5000 });
			await settle(900);
			await composer.fill(phone ? 'Before the pull request, run the whole suite once more.' : 'Add a test for an export of 50,000 rows.', { timeout: 5000 });
			await composer.press('Enter');
		});
		await settle(1000);
		await shot('07c-your-own-message-runs');
		await answered(phone ? 'g1-lead' : 't-export', phone ? 'Before the pull request, run the whole suite once more.' : 'Add a test for an export of 50,000 rows.', 'chapter 7: your own message got no answer');
		await settle(300);
		await shot('07d-and-is-answered');
		await act('keep 10% and watch the held threads start', async () => {
			await toGoal();
			if (!(await panel.getByRole('radio', { name: '10%' }).isVisible().catch(() => false))) await panel.getByRole('button', { name: 'Change', exact: true }).click({ timeout: 5000 });
			await panel.getByRole('radio', { name: '10%' }).click({ timeout: 5000 });
		});
		await settle(1300);
		await shot('07e-starting-one-by-one');
		await settle(3000);
		await shot('07f-running-again');
	}

	if (want(8)) {
		await chapter(8);
		await list.waitFor({ timeout: 8000 }).catch(() => note(`${tag}: chapter 8 did not land on All goals`));
		await settle(1500);
		await shot('08-all-goals');
		await act('open another goal from the list', async () => {
			await list.getByText('Search over invoices').first().click({ timeout: 5000 });
			await panel.waitFor({ timeout: 5000 });
		});
		await settle(900);
		await shot('08b-another-goal');
		await act('go back to the list with Back', async () => {
			await page.evaluate(() => document.querySelector('iframe').contentWindow.history.back());
			await list.waitFor({ timeout: 5000 });
		});
	}

	if (want(9)) {
		await chapter(9);
		await settle(phone ? 1500 : 3600);
		await shot('09a-finished');
		await act('mark all done', async () => {
			await panel.getByRole('button', { name: 'Mark all done' }).first().click({ timeout: 5000 });
			await app.getByRole('dialog').getByRole('button', { name: /mark/i }).last().click({ timeout: 5000 });
		});
		await settle(1500);
		await shot('09b-off-the-rail');
		await act('find it in All goals', async () => {
			await toAllGoals();
			await list.getByText('Pay invoices by card').first().waitFor({ timeout: 5000 });
		});
		await settle(500);
		await shot('09c-all-goals-keeps-it');
	}

	if (want(10)) {
		await chapter(10);
		await settle(1600);
		await shot('10a-phone-goal');
		await act('go to the inbox', toInbox);
		await settle(600);
		await shot('10b-phone-inbox');
		await act('open the asking worker, under its strip', async () => {
			await app.getByText('Pay button on the invoice page').first().click({ timeout: 5000 });
			await app.locator('[data-testid="goal-strip"]').waitFor({ timeout: 5000 });
		});
		await settle(600);
		await shot('10c-phone-worker');
		await act('go back to the goal by the strip', async () => {
			await app.locator('[data-testid="goal-strip"]').click({ timeout: 5000 });
			await panel.waitFor({ timeout: 5000 });
		});
		await act('answer on the phone', async () => {
			await panel.getByText('Full balance only').first().click({ timeout: 5000 });
			await panel.getByRole('button', { name: /submit/i }).first().click({ timeout: 5000 });
		});
		await settle(4200);
		await shot('10d-phone-answered');
	}

	if (!onlyChapter) {
		// The strip: a jump, a step back and a reload each land where they say.
		await chapter(4);
		await page.locator('#back').click();
		await page.locator('a[data-n="3"][aria-current="step"]').waitFor({ timeout: 10_000 }).catch(() => note(`${tag}: back from 4 did not land on 3`));
		await chapter(8);
		await page.reload();
		await page.locator('a[data-n="8"][aria-current="step"]').waitFor({ timeout: 15_000 }).catch(() => note(`${tag}: a reload on 8 did not stay on 8`));
		// Asked from the page: the story is this browser's own.
		const goals = await page.evaluate(async () => (await (await fetch('/api/v1/machines/tally/goals')).json()).goals.length);
		if (goals !== 6) note(`${tag}: after the reload on 8 the stand-in holds ${goals} goals, not 6`);
	}
	// A goal route that found no goal during the drive (C23).
	const misses = await page.evaluate(async () => (await (await fetch('/api/v1/__journey')).json()).misses);
	for (const m of misses) note(`${tag}: ${m.method} ${m.path} found no goal in chapter ${m.chapter}`);
	await browser.close();
}

for (const view of VIEWS) {
	for (const scheme of SCHEMES) {
		if (only && only !== `${view.name}-${scheme}`) continue;
		await run(view, scheme);
	}
}
console.log(problems.length ? `\n${problems.length} problems:\n${problems.map((p) => `- ${p}`).join('\n')}` : '\nno problems');
