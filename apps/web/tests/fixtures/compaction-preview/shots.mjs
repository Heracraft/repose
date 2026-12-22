// 1x captures of every compaction state from the running preview, at
// 1440x900 and 390x844, light and dark, each one passed through the
// Workspace visual audit (contrast, fills, overflow).
//
//   node shots.mjs OUT_DIR [name-filter] [--web PORT]
import { chromium } from '@playwright/test';
import fs from 'node:fs';
import path from 'node:path';
import { auditWorkspaceVisualHealth } from '../../helpers/workspaceVisualAudit.ts';

const args = process.argv.slice(2);
const webIdx = args.indexOf('--web');
const web = webIdx >= 0 ? args.splice(webIdx, 2)[1] : '5750';
const out = args[0] || 'shots';
const filter = args[1] || '';
const base = `http://127.0.0.1:${web}`;
fs.mkdirSync(out, { recursive: true });

const { threads } = await (await fetch(`${base}/api/v1/threads`)).json();
const idOf = (title) => {
	const t = threads.find((x) => x.title === title);
	if (!t) throw new Error(`no fixture thread titled ${title}`);
	return t.id;
};

const openRow = async (page) => page.locator('.cmp-toggle').first().click();
const openMeter = async (page) => page.locator('.ctx-meter').click();
const openMore = async (page) => page.locator('[data-testid="usage-limit-card"] .am-trigger').click();
const openUsage = async (page) => {
	await page.locator('[data-testid="usage-note"] .usage-note-btn').click();
	// The picker asks for a fresh read when it opens; wait for its answer.
	await page.waitForTimeout(1800);
};
// On a phone the thread list is one step back; at 1440 the rail is already there.
const backToList = async (page) => {
	const back = page.locator('.mob-back-btn');
	if (await back.isVisible().catch(() => false)) await back.click();
};
const setScene = (name) =>
	fetch(`${base}/api/v1/__scene`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name }) });

/** name, thread title, what to do before the capture, and the accounts scene (daemon.mjs). */
const SCENES = [
	['running-manual', 'Compacting, by hand'],
	['running-auto', 'Compacting, in the middle of a turn'],
	['done', 'Compacted by hand, with a focus'],
	['done-open', 'Compacted by hand, with a focus', openRow],
	['done-midturn', 'Compacted in the middle of a turn'],
	['done-sizes-unknown', 'Compacted, size after unknown'],
	['failed', 'Compaction failed'],
	['stopped', 'Compaction stopped'],
	['summary-64k-open', 'A summary of 64 KiB', openRow],
	['hundred', '100 compactions in one thread'],
	['meter', 'Compacted by hand, with a focus', openMeter],
	['meter-near-auto', 'Meter close to the automatic compaction', openMeter],
	['meter-cannot-compact', 'Agent that cannot compact', openMeter],
	['meter-no-focus', 'Agent that takes no focus', openMeter],
	[
		'slash-compact-no-focus',
		'Agent that takes no focus',
		async (page) => {
			await page.locator('textarea').first().fill('/comp');
			await page.waitForTimeout(250);
		}
	],
	['meter-no-window', 'Agent that reports no window', openMeter],
	['meter-while-compacting', 'Compacting, by hand', openMeter],
	['plan-mode', 'Plan mode, compaction last'],
	['after-approval', 'Compaction after an approval'],
	['old-daemon-compacted', 'Older daemon, compacted'],
	['old-daemon-compacting', 'Older daemon, compacting'],
	[
		'slash-compact',
		'Compacted by hand, with a focus',
		async (page) => {
			await page.locator('textarea').first().fill('/comp');
			await page.waitForTimeout(250);
		}
	],
	['hold-continues', 'Held: continues by itself'],
	['hold-continues-menu', 'Held: continues by itself', openMore],
	['hold-menu-only', 'Held: continues by itself', undefined, 'alone'],
	['hold-waits', 'Held: waits for you, weekly limit'],
	['hold-no-reset', 'Held: no reset time'],
	['hold-credits', 'Held: credits spent'],
	['hold-lifted', 'Held: the limit lifted'],
	['hold-tries', 'Held: went on four times, now it waits'],
	['hold-moved', 'Held: moved to Codex, not started'],
	['hold-long-names', 'Held: one model, in a thread whose own title also runs long enough to need cutting'],
	['hold-three-limits', 'Held: three limits in one thread'],
	['hold-raw-model-id', 'Held: a model named by its id'],
	['hold-old-daemon', 'Older daemon: a limit, no hold'],
	['hold-raw-sentence', 'Older daemon: the raw sentence'],
	[
		'hold-queue-draft',
		'Held: continues by itself',
		async (page) => page.locator('textarea').first().fill('Also bump the changelog.')
	],
	[
		'hold-inbox',
		'Held: continues by itself',
		async (page) => {
			await backToList(page);
			const more = page.getByText(/^Show \d+ more$/).first();
			if (await more.isVisible().catch(() => false)) await more.click();
			await page.getByText('Docs: session storage').first().scrollIntoViewIfNeeded();
		}
	],
	[
		'hold-preference',
		'Held: continues by itself',
		async (page) => {
			const desktop = page.locator('button[aria-label="Machine"]:visible').first();
			if (await desktop.isVisible().catch(() => false)) await desktop.click();
			else await page.locator('button[aria-label^="Open machine"]:visible').first().click();
			await page.getByText('Preferences & details').click();
			await page.getByText('Continue after a usage limit').scrollIntoViewIfNeeded();
		}
	],
	[
		'note-limit-new-thread',
		'Compacted by hand, with a focus',
		async (page) => {
			await backToList(page);
			await page.locator('button[aria-label^="New thread"]:visible').first().click();
		}
	],
	['note-near', 'Usage: Codex, 5-hour window nearly used'],
	['note-near-picker', 'Usage: Codex, 5-hour window nearly used', openUsage],
	['note-paying', 'Compacted by hand, with a focus', undefined, 'paying'],
	['note-paying-picker', 'Compacted by hand, with a focus', openUsage, 'paying'],
	['note-plenty', 'Compacted by hand, with a focus', undefined, 'plenty'],
	[
		'inbox',
		'Compacted by hand, with a focus',
		// On a phone the thread list is one step back; at 1440 the rail is already there.
		async (page) => {
			const back = page.locator('.mob-back-btn');
			if (await back.isVisible().catch(() => false)) await back.click();
		}
	]
].filter(([name]) => !filter || name.includes(filter));

const SIZES = [
	['1440', { width: 1440, height: 900 }],
	['390', { width: 390, height: 844 }]
];

const findings = [];
const browser = await chromium.launch();
for (const [sizeName, viewport] of SIZES) {
	for (const scheme of ['light', 'dark']) {
		const ctx = await browser.newContext({
			viewport,
			deviceScaleFactor: 1,
			colorScheme: scheme,
			hasTouch: sizeName === '390',
			isMobile: sizeName === '390'
		});
		await ctx.addInitScript((s) => {
			try {
				localStorage.setItem('hk-theme', s);
			} catch {
				/* private mode */
			}
		}, scheme);
		const page = await ctx.newPage();
		for (const [name, title, act, scene] of SCENES) {
			await setScene(scene || 'limit');
			const url = title
				? `${base}/workspace/preview?thread=${idOf(title)}`
				: `${base}/workspace`;
			await page.goto(url, { waitUntil: 'load' });
			if (title) await page.locator('[data-turn-id]').first().waitFor({ timeout: 15_000 });
			else await page.locator('textarea').first().waitFor({ timeout: 15_000 });
			await page.waitForTimeout(900);
			if (act) {
				await act(page);
				await page.waitForTimeout(400);
			}
			await page.screenshot({ path: path.join(out, `${name}-${sizeName}-${scheme}.png`) });
			for (const f of await auditWorkspaceVisualHealth(page)) {
				findings.push(`${name}-${sizeName}-${scheme}: ${JSON.stringify(f)}`);
			}
		}
		await ctx.close();
	}
}
await browser.close();
console.log(`wrote ${SCENES.length * 4} captures to ${out}`);
console.log(`visual audit: ${findings.length} finding(s)`);
for (const f of findings) console.log(f);
if (findings.length > 0) process.exitCode = 1;
