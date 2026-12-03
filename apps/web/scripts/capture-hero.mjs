// Captures the landing hero's pictures of the dashboard: the real /projects
// page, built and served the way the Playwright suite serves it, signed in to
// the fake api with a made-up account (DECISIONS I-1730). It writes the four
// files under static/landing/hero/linear/: projects-{light,dark}.webp at
// 1200x723 CSS px and projects-phone-{light,dark}.webp at 390x704, both at
// device scale 2, cropped where the site header ends.
//
//   pnpm build
//   mkdir -p /tmp/hero
//   TMPDIR=/tmp/hero REPOSE_WEB_TEST_PORT=<free port> \
//     PLAYWRIGHT_CHROMIUM_PATH=<chromium> CWEBP=<cwebp> \
//     node scripts/capture-hero.mjs [png-dir]
//
// Run it from apps/web. It starts cmd/fakeapi, cmd/fake-logto and `node build`
// through tests/fixtures.ts (Node strips that file's types), so the port rules
// there apply. Chromium refuses a long TMPDIR ("Socket path too long"), hence
// the short one. The PNGs go to png-dir, or to a new directory under TMPDIR;
// with no cwebp (CWEBP, or cwebp on PATH) the script stops there.
//
// The projects come from ACCOUNT below, served to the page in place of GET
// /v1/projects: the fake api cannot set a machine's start time, so the list
// is the one part of the account that is not the fake's own. The plan (Plus,
// active) is the fake's own. The browser's clock is held at the moment the
// list is made, so each duration reads the same in all four pictures.
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, statSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { chromium } from '@playwright/test';
import { BASE_URL, startAll, stopAll } from '../tests/fixtures.ts';

const OUT = path.resolve(import.meta.dirname, '../static/landing/hero/linear');
const PNG_DIR = process.argv[2]
	? path.resolve(process.argv[2])
	: mkdtempSync(path.join(os.tmpdir(), 'repose-hero-'));

/**
 * The two frames. `top` is where the crop starts: the wide one right under
 * the site header (57px, layout.css --header-h), the phone one on the
 * header's 1px rule, as the pictures of I-1730 were cut. The wide window is
 * 780 tall, so the rail's foot, which sits at the window's foot, is in it.
 * `quality` is cwebp's, set so each file stays near the size of the one it
 * replaced: about 95 to 100 KB wide, 50 KB phone.
 */
const WIDE = { width: 1200, height: 780, top: 57, crop: 723, quality: 91 };
const PHONE = { width: 390, height: 844, top: 56, crop: 704, quality: 84 };
const SHOTS = [
	{ file: 'projects-light', scheme: 'light', rows: 'table.ptable tbody tr.prow', ...WIDE },
	{ file: 'projects-dark', scheme: 'dark', rows: 'table.ptable tbody tr.prow', ...WIDE },
	{ file: 'projects-phone-light', scheme: 'light', rows: '.mlist li.mrow', ...PHONE },
	{ file: 'projects-phone-dark', scheme: 'dark', rows: '.mlist li.mrow', ...PHONE }
];

/**
 * The made-up account, one entry per machine. The list draws the machines
 * that are up by their last start, newest first, so `up` (minutes since the
 * start) sets the order even where the row shows the rest instead. `rest` is
 * [tier, minutes since the rest began] for a machine resting while idle
 * (I-1818): paused for the rest's first hour (hostd --freeze-after), frozen
 * after. `host` names a host of the account's own: `mac-mini` is a Mac (its
 * memory is what macOS gives up, "held"), `x86-box` a Linux box (memory
 * "used"); no host is repose cloud, sized by `size`. `mem` and `disk` are in
 * GiB, as the dashboard prints them.
 *
 * The landing's frame shows the top of each picture and fades out its last
 * 30% (landing.css, .lh-shot): on a 390px phone only rows 1 and 2 read. So
 * the paused machine is row 1 and the frozen one row 2. A frozen machine has
 * rested over an hour, so it sorts below mobile-app, up 47 minutes: the
 * paused machine has to be mobile-app.
 */
const ACCOUNT = [
	{
		name: 'mobile-app',
		host: 'mac-mini',
		up: 47,
		rest: ['paused', 18],
		mem: 6.2,
		agent: ['codex', 'idle'],
		disk: 21.3
	},
	{
		name: 'docs-site',
		size: 'small',
		up: 125,
		rest: ['frozen', 83],
		agent: ['claude', 'idle'],
		disk: 3.9
	},
	{
		name: 'cve-triage',
		host: 'x86-box',
		up: 161,
		mem: 3.4,
		agent: ['opencode', 'working'],
		disk: 11.6
	},
	{ name: 'payments-api', size: 'large', up: 372, agent: ['claude', 'working'], disk: 14.2 },
	{
		name: 'data-pipeline',
		host: 'x86-box',
		up: 423,
		mem: 5.8,
		agent: ['gemini', 'working'],
		disk: 18.4
	},
	{ name: 'web-app', host: 'mac-mini', up: 500, mem: 4.6, agent: ['pi', 'working'], disk: 9.8 },
	{
		name: 'search-index',
		host: 'mac-mini',
		up: 600,
		rest: ['frozen', 190],
		mem: 0,
		agent: ['codex', 'idle'],
		disk: 17.8
	}
];

const MIN = 60_000;
const DAY = 24 * 60 * MIN;
const GIB = 1024 ** 3;
const gib = (n) => Math.round(n * GIB);

/** GET /v1/projects as the api answers it, at `now`. Half a minute is added
 * to every age, so a clock a few seconds out never moves a figure. */
function projects(now) {
	const ago = (minutes) => new Date(now - minutes * MIN - 30_000).toISOString();
	return ACCOUNT.map((m, i) => {
		const mac = m.host === 'mac-mini';
		const own = !!m.host;
		const [agent, agentState] = m.agent;
		return {
			id: `01900000-0000-7000-8000-${String(900001 + i).padStart(12, '0')}`,
			name: m.name,
			slug: m.name,
			remote_url: '',
			class: m.size ?? 'small',
			state: 'running',
			host_id: own ? `host-${m.host}` : 'host-cloud',
			...(own ? { host_name: m.host } : {}),
			sized: !own,
			...(own ? { mem_used_bytes: gib(m.mem) } : {}),
			vm: mac
				? {
						vcpus: 4,
						mem_bytes: 8 * GIB,
						full_vcpus: 4,
						full_mem_bytes: 8 * GIB,
						sized_down: false
					}
				: null,
			agent_default: agent,
			hold_base_updates: false,
			base_version: '2026.11.29',
			config_revision_id: 'r1',
			volume_bytes: 64 * GIB,
			root_used_bytes: gib(m.disk),
			root_size_bytes: 64 * GIB,
			created_at: new Date(now - (20 + 3 * i) * DAY).toISOString(),
			started_at: ago(m.up),
			signals: {
				ssh_sessions: 0,
				tmux_clients: 0,
				agents: [{ agent, window: agent, state: agentState }],
				guestd_ok: true
			},
			cost_today_cents: 0,
			cost_month_cents: 0,
			last_snapshot_at: null,
			last_error: null,
			host_unreachable: false,
			idle: null,
			resting: m.rest ? { since: ago(m.rest[1]), tier: m.rest[0] } : null,
			not_answering: null,
			parked: null,
			keep_awake: false,
			placement: own ? 'own' : 'hosted',
			guest_runtime: 'erofs',
			pending_base_version: null,
			checkout: null
		};
	});
}

async function admin(route, body) {
	const res = await fetch(`${process.env.FAKEAPI_ADMIN_URL}${route}`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(body)
	});
	if (!res.ok) throw new Error(`${route}: ${res.status} ${await res.text()}`);
}

/** The fake Logto's round trip, as tests/helpers.ts signIn drives it. */
async function signIn(browser) {
	const context = await browser.newContext({ viewport: { width: 1200, height: 780 } });
	const page = await context.newPage();
	await page.goto(`${BASE_URL}/`);
	await page
		.getByRole('navigation', { name: 'Site' })
		.getByRole('link', { name: 'Sign in', exact: true })
		.click();
	await page.waitForURL(/\/oidc\/auth/);
	await page.getByRole('button', { name: 'Continue as heracraft' }).click();
	await page.waitForURL(/\/projects/);
	const state = await context.storageState();
	await context.close();
	return state;
}

/** One picture, in a context of its own, so no pointer has hovered a row. */
async function shoot(browser, storageState, shot, now) {
	const context = await browser.newContext({
		storageState,
		viewport: { width: shot.width, height: shot.height },
		deviceScaleFactor: 2,
		colorScheme: shot.scheme
	});
	const page = await context.newPage();
	await page.clock.setFixedTime(now);
	const list = projects(now);
	await page.route(/\/v1\/projects(\?.*)?$/, (route) =>
		route.request().method() === 'GET' ? route.fulfill({ json: list }) : route.fallback()
	);
	await page.route(/\/v1\/projects\/destroyed/, (route) => route.fulfill({ json: [] }));
	await page.route(/\/v1\/projects\/[^/]+\/events/, (route) => route.fulfill({ json: [] }));
	await page.goto(`${BASE_URL}/projects`);
	const rows = page.locator(shot.rows);
	await rows.nth(ACCOUNT.length - 1).waitFor({ state: 'visible' });
	if ((await rows.count()) !== ACCOUNT.length) {
		throw new Error(`${shot.file}: ${await rows.count()} rows, want ${ACCOUNT.length}`);
	}
	if (shot.width >= 1024) {
		await page.getByTestId('plan-strip').getByText('running').waitFor();
	}
	await page.waitForLoadState('networkidle');
	await page.evaluate(() => document.fonts.ready);
	await page.waitForTimeout(800);
	const png = path.join(PNG_DIR, `${shot.file}.png`);
	await page.screenshot({
		path: png,
		clip: { x: 0, y: shot.top, width: shot.width, height: shot.crop },
		animations: 'disabled',
		caret: 'hide'
	});
	await context.close();
	return png;
}

function findCwebp() {
	if (process.env.CWEBP) return process.env.CWEBP;
	try {
		return execFileSync('sh', ['-c', 'command -v cwebp'], { encoding: 'utf8' }).trim() || undefined;
	} catch {
		return undefined;
	}
}

mkdirSync(PNG_DIR, { recursive: true });
await startAll();
let browser;
try {
	await admin('/billing', { mode: 'active', plan: 'plus' });
	// Scrollbars drawn over the page, as on a Mac or a phone. The page keeps
	// a stable gutter (layout.css), which a Linux Chromium's own scrollbars
	// leave as 15px of blank at the right edge.
	const args = ['--enable-features=OverlayScrollbar'];
	browser = await chromium.launch(
		process.env.PLAYWRIGHT_CHROMIUM_PATH
			? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_PATH, args: ['--no-sandbox', ...args] }
			: { args }
	);
	const storageState = await signIn(browser);
	const now = Date.now();
	const pngs = [];
	for (const shot of SHOTS) pngs.push([shot, await shoot(browser, storageState, shot, now)]);

	const cwebp = findCwebp();
	if (!cwebp) {
		console.log(`No cwebp; the PNGs are in ${PNG_DIR}`);
	} else {
		for (const [shot, png] of pngs) {
			const webp = path.join(OUT, `${shot.file}.webp`);
			execFileSync(cwebp, ['-quiet', '-q', String(shot.quality), '-m', '6', png, '-o', webp]);
			console.log(`${webp} ${statSync(webp).size} bytes`);
		}
	}
} finally {
	await browser?.close();
	await stopAll();
}
