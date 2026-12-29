#!/usr/bin/env node
/**
 * Perceptual UX Feel & Exploratory Off-Script Probe Runner for Repose Desktop.
 *
 * Launches the real Electron app + repose-desktopd via `scripts/dogfood.mjs`,
 * attaches Playwright over CDP (`chromium.connectOverCDP`), wires BOTH
 * `invariants.mjs` and `feelTelemetry.mjs`, executes a multi-viewport,
 * multi-theme, off-script ergonomics probe battery, writes `ux-telemetry.json`,
 * `ux-summary.md`, 1x viewport screenshots, and interaction filmstrips, and
 * shuts down cleanly with zero orphaned processes.
 *
 * Usage:
 *   node apps/desktop/tests/e2e/uxSession.mjs --mode <stub|cloud> \
 *     [--cdp-port 9241] [--out <dir>] [--profile <dir>] [--strict]
 */
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import readline from 'node:readline';
import { fileURLToPath } from 'node:url';
import { createSolidPng } from './fakeCloudServer.mjs';
import { attachFeelTelemetry } from './feelTelemetry.mjs';
import { attachInvariants } from './invariants.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const desktopRoot = path.resolve(__dirname, '../..');
const webRoot = path.resolve(desktopRoot, '../web');
const dogfoodScript = path.join(desktopRoot, 'scripts/dogfood.mjs');
const defaultOutDir = path.join(desktopRoot, 'out/ux-dogfood');

const webRequire = createRequire(path.join(webRoot, 'package.json'));
const { chromium } = webRequire('@playwright/test');

// Deterministic IDs from fakeCloudServer.mjs for stub-mode SSE & history setup
const STUB_TOKEN = 'repose-dogfood-token-v1';
const STUB_PROJ_A_ID = '0194e000-0000-7000-8000-000000000001';
const STUB_THREAD_A1_ID = '0194e100-0000-7000-8000-000000000001';

function parseArgs(argv) {
	const opts = {
		mode: 'stub',
		cdpPort: 9241,
		out: defaultOutDir,
		profile: '',
		apiUrl: '',
		token: '',
		strict: false
	};

	for (let i = 0; i < argv.length; i += 1) {
		const arg = argv[i];
		const next = () => {
			if (i + 1 >= argv.length) throw new Error(`Missing value for ${arg}`);
			i += 1;
			return argv[i];
		};
		if (arg === '--help' || arg === '-h') {
			console.error(
				[
					'Usage: node apps/desktop/tests/e2e/uxSession.mjs [options]',
					'',
					'Options:',
					'  --mode <stub|cloud>   Backend mode (default: stub)',
					'  --cdp-port <port>     Loopback CDP port for dogfood.mjs (default: 9241)',
					'  --out <dir>           Output directory (default: apps/desktop/out/ux-dogfood)',
					'  --profile <dir>       Isolated profile directory (passed to dogfood.mjs)',
					'  --api-url <url>       Optional control-plane API URL override (--mode cloud)',
					'  --token <token>       Optional bearer token override (--mode cloud)',
					'  --strict              Exit non-zero if P0 UX findings or baseline invariant errors occur'
				].join('\n')
			);
			process.exit(0);
		} else if (arg === '--mode') {
			opts.mode = next();
		} else if (arg.startsWith('--mode=')) {
			opts.mode = arg.slice('--mode='.length);
		} else if (arg === '--cdp-port') {
			opts.cdpPort = Number(next());
		} else if (arg.startsWith('--cdp-port=')) {
			opts.cdpPort = Number(arg.slice('--cdp-port='.length));
		} else if (arg === '--out') {
			opts.out = path.resolve(next());
		} else if (arg.startsWith('--out=')) {
			opts.out = path.resolve(arg.slice('--out='.length));
		} else if (arg === '--profile') {
			opts.profile = next();
		} else if (arg.startsWith('--profile=')) {
			opts.profile = arg.slice('--profile='.length);
		} else if (arg === '--api-url') {
			opts.apiUrl = next();
		} else if (arg.startsWith('--api-url=')) {
			opts.apiUrl = arg.slice('--api-url='.length);
		} else if (arg === '--token') {
			opts.token = next();
		} else if (arg.startsWith('--token=')) {
			opts.token = arg.slice('--token='.length);
		} else if (arg === '--strict') {
			opts.strict = true;
		} else {
			throw new Error(`Unknown argument: ${arg}`);
		}
	}

	if (!['stub', 'cloud'].includes(opts.mode)) {
		throw new Error(`Invalid --mode "${opts.mode}". Expected stub or cloud.`);
	}
	if (!Number.isInteger(opts.cdpPort) || opts.cdpPort < 1024 || opts.cdpPort > 65535) {
		throw new Error(`Invalid --cdp-port "${opts.cdpPort}". Expected integer 1024-65535.`);
	}
	return opts;
}

async function launchDogfood(opts) {
	const args = [
		dogfoodScript,
		'--mode',
		opts.mode,
		'--cdp-port',
		String(opts.cdpPort),
		'--window-size',
		'1440x900'
	];
	if (opts.profile) args.push('--profile', opts.profile);
	if (opts.apiUrl) args.push('--api-url', opts.apiUrl);
	if (opts.token) args.push('--token', opts.token);

	const proc = spawn(process.execPath, args, {
		cwd: desktopRoot,
		env: { ...process.env },
		stdio: ['ignore', 'pipe', 'pipe']
	});

	let stderrBuf = '';
	proc.stderr?.on('data', (chunk) => {
		stderrBuf += chunk.toString('utf8');
	});

	const ready = await new Promise((resolve, reject) => {
		const timer = setTimeout(() => {
			reject(new Error(`Timed out waiting for dogfood.mjs ready payload. stderr:\n${stderrBuf}`));
		}, 35_000);

		const rl = readline.createInterface({ input: proc.stdout });
		rl.on('line', (line) => {
			const trimmed = line.trim();
			if (!trimmed.startsWith('{')) return;
			try {
				const parsed = JSON.parse(trimmed);
				if (parsed.cdpUrl) {
					clearTimeout(timer);
					rl.close();
					resolve(parsed);
				}
			} catch {
				// Ignore non-JSON log lines.
			}
		});

		proc.once('exit', (code) => {
			clearTimeout(timer);
			rl.close();
			reject(new Error(`dogfood.mjs exited early (code=${code}). stderr:\n${stderrBuf}`));
		});
	});

	return { proc, ready };
}

async function stopDogfood(proc) {
	if (!proc || !proc.pid) return;
	if (proc.exitCode === null && !proc.killed) {
		try {
			proc.kill('SIGTERM');
		} catch {
			// Ignore.
		}
		const deadline = Date.now() + 6_000;
		while (Date.now() < deadline && proc.exitCode === null) {
			await new Promise((r) => setTimeout(r, 80));
		}
		if (proc.exitCode === null) {
			try {
				proc.kill('SIGKILL');
			} catch {
				// Ignore.
			}
		}
	}
}

async function waitForDesktopPage(browser, timeoutMs = 20_000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		for (const ctx of browser.contexts()) {
			for (const p of ctx.pages()) {
				const u = p.url();
				if (u.startsWith('repose-app://') || u.startsWith('http://') || u.startsWith('https://')) {
					return p;
				}
			}
		}
		await new Promise((r) => setTimeout(r, 120));
	}
	throw new Error('Timed out waiting for Electron BrowserWindow page over CDP');
}

async function waitForFonts(page) {
	await page
		.evaluate(async () => {
			if (document.fonts?.ready) {
				await document.fonts.ready;
			}
		})
		.catch(() => {});
}

async function setTheme(page, theme) {
	await page.evaluate((t) => {
		localStorage.setItem('hk-theme', t);
		document.documentElement.dataset.theme = t;
		document.documentElement.style.colorScheme = t;
	}, theme);
	await page.waitForTimeout(220);
}

async function resizeViewport(page, width, height) {
	// Set CDP device metrics override so media queries, layout, and 1x screenshots match exact dimensions.
	await page.setViewportSize({ width, height });
	try {
		const cdp = await page.context().newCDPSession(page);
		try {
			const win = await cdp.send('Browser.getWindowForTarget');
			if (win?.windowId) {
				await cdp.send('Browser.setWindowBounds', {
					windowId: win.windowId,
					bounds: { width, height, windowState: 'normal' }
				});
			}
		} finally {
			await cdp.detach().catch(() => {});
		}
	} catch {
		// CDP Browser.setWindowBounds is optional; setViewportSize already updates layout and screenshots.
	}
	await page.waitForTimeout(220);
}

async function ensureSidebarOpen(page) {
	const showBtn = page.locator('button[aria-label="Show sidebar"]').first();
	if (await showBtn.isVisible().catch(() => false)) {
		await showBtn.click();
		await page.waitForTimeout(200);
	}
}

async function dismissSidebarScrimIfPresent(page) {
	const scrim = page.locator('button.ws-scrim[aria-label="Close sidebar"]').first();
	if (await scrim.isVisible().catch(() => false)) {
		await scrim.click();
		await page.waitForTimeout(200);
		return true;
	}
	return false;
}

async function postStubMessage(apiUrl, text) {
	const url = `${apiUrl}/projects/${STUB_PROJ_A_ID}/workspace/machines/dogfood-a/threads/${STUB_THREAD_A1_ID}/messages?view=delta`;
	const res = await fetch(url, {
		method: 'POST',
		headers: {
			Authorization: `Bearer ${STUB_TOKEN}`,
			'Content-Type': 'application/json'
		},
		body: JSON.stringify({ text })
	});
	return res.status;
}

function summarizeFindingsByCode(findings) {
	const byCode = {};
	const bySeverity = { P0: 0, P1: 0, P2: 0 };
	for (const f of findings) {
		byCode[f.code] = (byCode[f.code] || 0) + 1;
		if (bySeverity[f.severity] !== undefined) {
			bySeverity[f.severity] += 1;
		}
	}
	return { byCode, bySeverity };
}

function buildMarkdownSummary(report) {
	const lines = [
		'# Repose Desktop UX Feel & Ergonomics Telemetry Summary',
		'',
		`- **Mode:** \`${report.mode}\``,
		`- **Timestamp:** ${report.timestamp}`,
		`- **Duration:** ${(report.elapsedMs / 1000).toFixed(1)}s`,
		`- **CLS Total:** ${report.feel.clsTotal} (spikes >= 0.02: ${report.feel.clsSpikes.length})`,
		`- **Unexpected Scroll Jumps:** ${report.feel.scrollJumps.length}`,
		`- **Transient Broken Image Flashes:** ${report.feel.transientBrokenFlashes.length}`,
		`- **Findings:** ${report.feel.findings.length} total (P0: ${report.findingCounts.bySeverity.P0}, P1: ${report.findingCounts.bySeverity.P1}, P2: ${report.findingCounts.bySeverity.P2})`,
		''
	];

	lines.push('## Captured 1x Viewport Screenshots', '');
	for (const shot of report.screenshots) {
		lines.push(`- \`${shot.name}\` (${shot.viewport}, ${shot.theme}): \`${shot.path}\``);
	}
	lines.push('');

	lines.push(
		'## Viewport & Ergonomics Scans',
		'',
		'| Scan | Viewport | Theme | Rail | Canvas | Inspector | Overflow | Findings |',
		'| --- | --- | --- | ---: | ---: | ---: | ---: | ---: |'
	);
	for (const sc of report.feel.scans) {
		const m = sc.layoutMetrics || {};
		lines.push(
			`| \`${sc.label}\` | ${m.viewportWidth ?? '?'}x${m.viewportHeight ?? '?'} | ${sc.theme} | ${m.railWidth ?? 0}px | ${m.canvasWidth ?? 0}px | ${m.inspectorWidth ?? 0}px | ${m.docOverflowPx ?? 0}px | ${(sc.findings || []).length} |`
		);
	}
	lines.push('');

	lines.push(
		'## Interaction Filmstrip & Latency Traces',
		'',
		'| Action | First Visual Change | Change Kind | Settled | Net Reqs | Flags |',
		'| --- | ---: | --- | ---: | ---: | --- |'
	);
	for (const tr of report.feel.traces) {
		const fvc = tr.firstVisualChangeMs === null ? 'none' : `${tr.firstVisualChangeMs}ms`;
		const settled = tr.settledAtMs === null ? 'none' : `${tr.settledAtMs}ms`;
		const flags = (tr.flags || []).length > 0 ? tr.flags.join(', ') : 'ok';
		lines.push(
			`| \`${tr.label}\` | ${fvc} | ${tr.firstChangeKind || '-'} | ${settled} | ${tr.networkRequests} | ${flags} |`
		);
	}
	lines.push('');

	if (report.scrollProbe) {
		lines.push(
			'## Scroll-Up Under Live SSE Probe',
			'',
			`- **Container:** \`${report.scrollProbe.container || 'none'}\``,
			`- **Scrollable Height / Client Height:** ${report.scrollProbe.scrollHeight}px / ${report.scrollProbe.clientHeight}px`,
			`- **ScrollTop Before SSE:** ${report.scrollProbe.scrollTopBefore}px (${report.scrollProbe.distFromBottomBefore}px above bottom)`,
			`- **ScrollTop After SSE:** ${report.scrollProbe.scrollTopAfter}px`,
			`- **Unexpected Scroll Jumps Recorded:** ${report.scrollProbe.jumpsRecorded}`,
			''
		);
	}

	lines.push('## Raw UX Friction Findings (Unfiltered)', '');
	if (report.feel.findings.length === 0) {
		lines.push('No automated UX friction flags fired.');
	} else {
		for (const f of report.feel.findings) {
			lines.push(`- **[${f.severity}] \`${f.code}\`** (\`${f.source}\`): ${f.detail}`);
		}
	}
	lines.push('');

	const inv = report.invariants.violations;
	const baselineInvCount = Object.values(report.baselineInvariantViolations || {}).reduce(
		(acc, n) => acc + Number(n || 0),
		0
	);
	lines.push(
		'## Invariant Watchdog Summary',
		'',
		`- **Baseline violations (before intentional rejected-upload test):** ${baselineInvCount}`,
		`- **Console errors (total):** ${inv.consoleErrors.length}`,
		`- **Page errors:** ${inv.pageErrors.length}`,
		`- **CORS errors:** ${inv.corsErrors.length}`,
		`- **Request failures:** ${inv.requestFailures.length}`,
		`- **HTTP 5xx:** ${inv.http5xx.length}`,
		`- **HTML images:** ${inv.htmlImages.length}`,
		`- **Request storms:** ${inv.requestStorms.length}`,
		''
	);

	return lines.join('\n');
}

async function main() {
	const opts = parseArgs(process.argv.slice(2));
	fs.mkdirSync(opts.out, { recursive: true });

	const startedAt = Date.now();
	const tempUploadDir = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ux-uploads-'));
	const rejectedExePath = path.join(tempUploadDir, 'empty-rejected.exe');
	const validPngPath = path.join(tempUploadDir, 'ux-probe-valid.png');
	fs.writeFileSync(rejectedExePath, Buffer.alloc(0));
	fs.writeFileSync(validPngPath, createSolidPng(48, 48, [16, 185, 129, 255]));

	let dogfood = null;
	let browser = null;
	let watchdog = null;
	let feel = null;
	const screenshots = [];
	let scrollProbe = null;
	let baselineInvariantViolations = null;
	const probeNotes = [];

	const cleanup = async () => {
		if (feel) feel.detach();
		if (watchdog) watchdog.detach();
		if (browser) {
			await browser.close().catch(() => {});
			browser = null;
		}
		if (dogfood?.proc) {
			await stopDogfood(dogfood.proc);
			dogfood = null;
		}
		fs.rmSync(tempUploadDir, { recursive: true, force: true });
	};

	const onSig = () => {
		void cleanup().finally(() => process.exit(130));
	};
	process.on('SIGINT', onSig);
	process.on('SIGTERM', onSig);

	try {
		console.log(`[ux-probe] Launching real Electron via dogfood.mjs (mode=${opts.mode}, cdpPort=${opts.cdpPort})...`);
		dogfood = await launchDogfood(opts);
		console.log(`[ux-probe] CDP ready at ${dogfood.ready.cdpUrl} (pid=${dogfood.ready.pid})`);

		browser = await chromium.connectOverCDP(dogfood.ready.cdpUrl);
		const page = await waitForDesktopPage(browser, 25_000);

		watchdog = attachInvariants(page);
		feel = await attachFeelTelemetry(page);

		await page.waitForLoadState('domcontentloaded').catch(() => {});
		await resizeViewport(page, 1440, 900);
		await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 25_000 });
		await waitForFonts(page);

		// Open a populated thread so chat + markdown image + sidebar groups are live
		if (opts.mode === 'stub') {
			const firstThread = page.getByText('Dogfood live SSE & image checks').first();
			await firstThread.waitFor({ state: 'visible', timeout: 15_000 });
			await firstThread.click();
			await page
				.getByText('Latest capture:', { exact: false })
				.first()
				.waitFor({ state: 'visible', timeout: 15_000 })
				.catch(() => {});
			await page.waitForTimeout(450);
		} else {
			const firstRow = page.locator('.rail-thread-row, [data-thread-id]').first();
			if (await firstRow.isVisible().catch(() => false)) {
				await firstRow.click();
				await page.waitForTimeout(450);
			}
		}

		// ----- 1. Cold-open 1x captures + scans (Dark & Light) -----
		console.log('[ux-probe] 1/7 Cold-open 1440x900 dark & light captures + friction scans...');
		await setTheme(page, 'dark');
		const darkShot = path.join(opts.out, 'ux-01-dark-1440.png');
		await page.screenshot({ path: darkShot });
		screenshots.push({ name: 'ux-01-dark-1440', viewport: '1440x900', theme: 'dark', path: darkShot });
		await feel.scanUxFriction('dark-1440');

		await setTheme(page, 'light');
		const lightShot = path.join(opts.out, 'ux-02-light-1440.png');
		await page.screenshot({ path: lightShot });
		screenshots.push({ name: 'ux-02-light-1440', viewport: '1440x900', theme: 'light', path: lightShot });
		await feel.scanUxFriction('light-1440');

		await setTheme(page, 'dark');

		// ----- 2. Multi-pane squeeze stress (1040x700 3-pane docked + 960x700 tablet/tiled) -----
		console.log('[ux-probe] 2/7 Multi-pane squeeze stress (1040x700 3-pane docked + 960x700)...');
		await ensureSidebarOpen(page);
		const machineBtn = page
			.locator('[data-testid="surface-machine"], .inspector-seg button[aria-label="Machine"]')
			.first();
		if (await machineBtn.isVisible().catch(() => false)) {
			await machineBtn.click();
			await page
				.locator('section[aria-label="Ports"], .mi-root')
				.first()
				.waitFor({ state: 'visible', timeout: 8_000 })
				.catch(() => {});
			await page.waitForTimeout(250);
		}

		// 3-pane docked squeeze just above the 1024px tablet breakpoint (Left Rail + Chat + Machine Inspector)
		await resizeViewport(page, 1040, 700);
		await feel.scanUxFriction('multipane-1040-docked');

		// Squeeze further to 960x700 (below tablet breakpoint: check if drawer scrim blocks canvas on resize)
		await resizeViewport(page, 960, 700);
		const scrimBlockedOnResize = await page
			.locator('button.ws-scrim[aria-label="Close sidebar"]')
			.first()
			.isVisible()
			.catch(() => false);
		if (scrimBlockedOnResize) {
			probeNotes.push(
				'Resizing from 1040px to 960px kept left sidebar open as an overlay drawer (.ws-scrim) blocking pointer clicks on the header and canvas'
			);
			await dismissSidebarScrimIfPresent(page);
		}
		const multipaneShot = path.join(opts.out, 'ux-03-multipane-960.png');
		await page.screenshot({ path: multipaneShot });
		screenshots.push({ name: 'ux-03-multipane-960', viewport: '960x700', theme: 'dark', path: multipaneShot });
		await feel.scanUxFriction('multipane-960-machine');

		// Also probe Preview inspector at 960x700
		const previewBtn = page
			.locator('[data-testid="surface-preview"], .inspector-seg button[aria-label^="Preview"]')
			.first();
		if (await previewBtn.isVisible().catch(() => false)) {
			await previewBtn.click();
			await page.waitForTimeout(280);
			await feel.scanUxFriction('multipane-960-preview');
		}

		// Close inspector and restore 1440x900
		const closeInspector = async () => {
			const btn = page
				.locator(
					'section.mi-root header.ws-ih button[aria-label="Close"], .mi-header button[aria-label="Close panel"], aside[aria-label="Inspector"] button[aria-label*="Close"]'
				)
				.first();
			if (await btn.isVisible().catch(() => false)) {
				await btn.click();
				await page.waitForTimeout(160);
			}
		};
		await closeInspector();
		await resizeViewport(page, 1440, 900);

		// ----- 3. Off-script interaction filmstrips: Machine Inspector controls -----
		console.log('[ux-probe] 3/7 Interaction filmstrips (Chrome bridge, Auto-forward, Preferences)...');
		if (await machineBtn.isVisible().catch(() => false)) {
			await machineBtn.click();
			await page
				.locator('section[aria-label="Ports"]')
				.first()
				.waitFor({ state: 'visible', timeout: 8_000 })
				.catch(() => {});
			await page.waitForTimeout(200);

			const bridgeSwitch = page.locator('button[role="switch"][aria-label="Chrome bridge"]').first();
			if (await bridgeSwitch.isVisible().catch(() => false)) {
				await feel.traceAction('chrome-bridge-toggle', () => bridgeSwitch.click(), { outDir: opts.out });
				// Reset Chrome bridge switch back to OFF
				if ((await bridgeSwitch.getAttribute('aria-checked')) === 'true') {
					await bridgeSwitch.click();
					await page.waitForTimeout(200);
				}
			} else {
				probeNotes.push('Chrome bridge switch not visible in current mode');
			}

			const autoFwdSwitch = page.locator('button[role="switch"][aria-label="Auto-forward ports"]').first();
			if (await autoFwdSwitch.isVisible().catch(() => false)) {
				const initialAuto = await autoFwdSwitch.getAttribute('aria-checked');
				await feel.traceAction('auto-forward-toggle', () => autoFwdSwitch.click(), { outDir: opts.out });
				if ((await autoFwdSwitch.getAttribute('aria-checked')) !== initialAuto) {
					await autoFwdSwitch.click();
					await page.waitForTimeout(180);
				}
			}

			const prefDisclosure = page
				.locator('button:has-text("Preferences & details"), summary:has-text("Preferences & details")')
				.first();
			if (await prefDisclosure.isVisible().catch(() => false)) {
				await feel.traceAction('preferences-disclosure', () => prefDisclosure.click(), { outDir: opts.out });
				await feel.scanUxFriction('inspector-preferences-open');
			}
			await closeInspector();
		}

		// ----- 4. Command Palette (Control+K -> type -> Escape) -----
		console.log('[ux-probe] 4/7 Command palette (Ctrl+K -> type -> Escape)...');
		await feel.traceAction('command-palette-open', () => page.keyboard.press('Control+k'), {
			outDir: opts.out
		});
		const paletteInput = page.locator('input[aria-label="Search workspace"], .ws-palette input').first();
		if (await paletteInput.isVisible().catch(() => false)) {
			await paletteInput.fill('dogfood');
			await page.waitForTimeout(200);
			await feel.scanUxFriction('command-palette-open');
			await feel.traceAction('command-palette-escape', () => page.keyboard.press('Escape'), {
				outDir: opts.out
			});
		} else {
			probeNotes.push('Command palette did not open on Control+k');
		}

		// ----- 5. Empty composer Enter + Narrow window (500x800) composer Enter -----
		console.log('[ux-probe] 5/7 Empty composer Enter + narrow 500x800 ergonomics & Enter...');
		const textarea = page.locator('textarea').first();
		if (await textarea.isVisible().catch(() => false)) {
			await textarea.click();
			await textarea.fill('');
			await page.waitForTimeout(100);
			await feel.traceAction('empty-composer-enter', () => page.keyboard.press('Enter'), {
				outDir: opts.out
			});
		}

		await resizeViewport(page, 500, 800);
		await dismissSidebarScrimIfPresent(page);
		await page.waitForTimeout(260);
		const narrowShot = path.join(opts.out, 'ux-04-narrow-500.png');
		await page.screenshot({ path: narrowShot });
		screenshots.push({ name: 'ux-04-narrow-500', viewport: '500x800', theme: 'dark', path: narrowShot });
		await feel.scanUxFriction('narrow-500');

		if (opts.mode === 'stub') {
			const narrowTa = page.locator('textarea').first();
			if (await narrowTa.isVisible().catch(() => false)) {
				await narrowTa.click();
				await narrowTa.fill('Narrow 500px ergonomics submit probe');
				await page.waitForTimeout(80);
				await feel.traceAction('narrow-composer-submit', () => page.keyboard.press('Enter'), {
					outDir: opts.out
				});
				await page.waitForTimeout(300);
			}
		}

		await resizeViewport(page, 1440, 900);
		await ensureSidebarOpen(page);

		// ----- 6. Rapid thread switching (A -> B -> A) + Frozen machine click -----
		console.log('[ux-probe] 6/7 Rapid thread switch (A->B->A), frozen machine, and SSE scroll-jump probe...');
		if (opts.mode === 'stub') {
			const threadA = page.getByText('Dogfood live SSE & image checks').first();
			const threadB = page.getByText('Investigate port forwarding rules').first();
			if ((await threadB.isVisible().catch(() => false)) && (await threadA.isVisible().catch(() => false))) {
				await feel.traceAction('rapid-thread-switch-a-to-b', () => threadB.click(), { outDir: opts.out });
				await feel.traceAction('rapid-thread-switch-b-to-a', () => threadA.click(), { outDir: opts.out });
			}

			// Click frozen machine dogfood-b via TopHeader machine switcher (or sidebar)
			const machineSwitcher = page.locator('button[title="Switch machine"]').first();
			if (await machineSwitcher.isVisible().catch(() => false)) {
				await machineSwitcher.click();
				await page.waitForTimeout(180);
				const frozenOption = page.getByText('dogfood-b', { exact: false }).first();
				if (await frozenOption.isVisible().catch(() => false)) {
					await feel.traceAction('frozen-machine-click', () => frozenOption.click(), { outDir: opts.out });
					await page.waitForTimeout(250);
					await feel.scanUxFriction('frozen-machine-state');
				}
				// Switch back to dogfood-a via TopHeader machine switcher
				if (await machineSwitcher.isVisible().catch(() => false)) {
					await machineSwitcher.click();
					await page.waitForTimeout(160);
					const awakeOption = page.getByText('dogfood-a', { exact: false }).first();
					if (await awakeOption.isVisible().catch(() => false)) {
						await awakeOption.click();
						await page.waitForTimeout(220);
					}
				}
			}
			if (await threadA.isVisible().catch(() => false)) {
				await threadA.click();
				await page.waitForTimeout(300);
			}

			// Scroll-up while SSE deltas arrive -> test UNEXPECTED_SCROLL_JUMP
			if (dogfood.ready.apiUrl) {
				// Populate enough turns so the conversation pane has deep scroll height
				for (let n = 1; n <= 5; n += 1) {
					await postStubMessage(
						dogfood.ready.apiUrl,
						`Scroll history filler turn ${n}: verifying that reading earlier conversation messages does not jump when live SSE frames stream in at the bottom.`
					);
					await page.waitForTimeout(260);
				}
				await page.waitForTimeout(450);

				const scrollBox = await page.evaluate(() => {
					const el =
						document.querySelector('.timeline-scroll') ||
						document.querySelector('.ws-canvas-slot .ws-scroll') ||
						document.querySelector('.ws-canvas');
					if (!el) return null;
					const r = el.getBoundingClientRect();
					return {
						selector: el.className,
						cx: Math.round(r.left + r.width / 2),
						cy: Math.round(r.top + r.height / 2),
						scrollHeight: el.scrollHeight,
						clientHeight: el.clientHeight,
						scrollTop: el.scrollTop
					};
				});

				if (scrollBox && scrollBox.scrollHeight > scrollBox.clientHeight + 160) {
					// Scroll up using real mouse wheel events so user-intent timer updates naturally
					await page.mouse.move(scrollBox.cx, scrollBox.cy);
					for (let step = 0; step < 6; step += 1) {
						await page.mouse.wheel(0, -450);
						await page.waitForTimeout(40);
					}
					await page.waitForTimeout(380); // Past the 250ms user-intent window

					const beforeSse = await page.evaluate(() => {
						const el =
							document.querySelector('.timeline-scroll') ||
							document.querySelector('.ws-canvas-slot .ws-scroll') ||
							document.querySelector('.ws-canvas');
						if (!el) return null;
						return {
							scrollTop: Math.round(el.scrollTop),
							scrollHeight: el.scrollHeight,
							clientHeight: el.clientHeight,
							distFromBottom: Math.round(el.scrollHeight - (el.scrollTop + el.clientHeight))
						};
					});
					const jumpsBefore = (await feel.readInPageState()).scrollJumps.length;

					// Trigger live SSE deltas from server while user is scrolled up and hands-off!
					await postStubMessage(
						dogfood.ready.apiUrl,
						'Live SSE streaming delta probe while user is scrolled up reading earlier turns.'
					);
					await page.waitForTimeout(750);

					const afterSse = await page.evaluate(() => {
						const el =
							document.querySelector('.timeline-scroll') ||
							document.querySelector('.ws-canvas-slot .ws-scroll') ||
							document.querySelector('.ws-canvas');
						if (!el) return null;
						return {
							scrollTop: Math.round(el.scrollTop),
							scrollHeight: el.scrollHeight,
							clientHeight: el.clientHeight
						};
					});
					const jumpsAfter = (await feel.readInPageState()).scrollJumps.length;

					scrollProbe = {
						container: scrollBox.selector,
						scrollHeight: afterSse?.scrollHeight ?? scrollBox.scrollHeight,
						clientHeight: afterSse?.clientHeight ?? scrollBox.clientHeight,
						scrollTopBefore: beforeSse?.scrollTop ?? 0,
						distFromBottomBefore: beforeSse?.distFromBottom ?? 0,
						scrollTopAfter: afterSse?.scrollTop ?? 0,
						jumpsRecorded: jumpsAfter - jumpsBefore
					};
				} else {
					probeNotes.push('Conversation container did not exceed viewport height enough for scroll-jump probe');
				}
			}
		} else {
			// Cloud mode: non-destructive switch between up to 2 visible threads
			const rows = page.locator('.rail-thread-row, [data-thread-id]');
			const cnt = await rows.count();
			if (cnt >= 2) {
				await feel.traceAction('rapid-thread-switch-a-to-b', () => rows.nth(1).click(), { outDir: opts.out });
				await feel.traceAction('rapid-thread-switch-b-to-a', () => rows.nth(0).click(), { outDir: opts.out });
			}
		}

		// Snapshot baseline invariant violations BEFORE intentional rejected-file upload probe
		const baselineSnap = watchdog.getSummary().violations;
		baselineInvariantViolations = {
			consoleErrors: baselineSnap.consoleErrors.length,
			pageErrors: baselineSnap.pageErrors.length,
			corsErrors: baselineSnap.corsErrors.length,
			requestFailures: baselineSnap.requestFailures.length,
			http5xx: baselineSnap.http5xx.length,
			htmlImages: baselineSnap.htmlImages.length,
			requestStorms: baselineSnap.requestStorms.length
		};

		// ----- 7. Weird/rejected file upload + normal PNG recovery -----
		console.log('[ux-probe] 7/7 Rejected file upload (0-byte .exe) + valid PNG recovery...');
		if (opts.mode === 'stub') {
			const fileInput = page.locator('input[type="file"]').first();
			if ((await fileInput.count()) > 0) {
				await feel.traceAction(
					'upload-rejected-empty-exe',
					() => fileInput.setInputFiles(rejectedExePath),
					{ outDir: opts.out }
				);
				await page.waitForTimeout(300);
				await feel.scanUxFriction('after-rejected-upload');

				// Clear any errored attachment chip before recovery test
				const removeChip = page.locator('.att-strip button[aria-label^="Remove"], .att-chip button').first();
				if (await removeChip.isVisible().catch(() => false)) {
					await removeChip.click();
					await page.waitForTimeout(150);
				}

				await feel.traceAction(
					'upload-valid-png-recovery',
					() => fileInput.setInputFiles(validPngPath),
					{ outDir: opts.out }
				);
				await page
					.waitForFunction(
						() => {
							const img = document.querySelector('.att-strip img.att-thumb');
							return Boolean(img && img.complete && img.naturalWidth > 0);
						},
						undefined,
						{ timeout: 8_000 }
					)
					.catch(() => {
						probeNotes.push('Valid PNG thumbnail did not reach naturalWidth > 0 within 8s');
					});
				await feel.scanUxFriction('after-valid-png-upload');
			} else {
				probeNotes.push('No <input type="file"> found for upload probe');
			}
		}

		const feelSummary = await feel.getSummary();
		const invariantsSummary = watchdog.getSummary();
		const findingCounts = summarizeFindingsByCode(feelSummary.findings);

		const report = {
			mode: opts.mode,
			timestamp: new Date().toISOString(),
			elapsedMs: Date.now() - startedAt,
			cdpUrl: dogfood.ready.cdpUrl,
			outDir: opts.out,
			screenshots,
			scrollProbe,
			probeNotes,
			findingCounts,
			baselineInvariantViolations,
			invariants: invariantsSummary,
			feel: feelSummary
		};

		const telemetryPath = path.join(opts.out, 'ux-telemetry.json');
		const summaryMdPath = path.join(opts.out, 'ux-summary.md');
		fs.writeFileSync(telemetryPath, JSON.stringify(report, null, 2) + '\n');
		fs.writeFileSync(summaryMdPath, buildMarkdownSummary(report));

		console.log('\n[ux-probe] Complete:');
		console.log(
			JSON.stringify(
				{
					telemetryJson: telemetryPath,
					summaryMd: summaryMdPath,
					elapsedSec: Number((report.elapsedMs / 1000).toFixed(2)),
					clsTotal: feelSummary.clsTotal,
					clsSpikes: feelSummary.clsSpikes.length,
					scrollJumps: feelSummary.scrollJumps.length,
					transientBrokenFlashes: feelSummary.transientBrokenFlashes.length,
					findingCounts,
					baselineInvariantViolations,
					screenshots: screenshots.map((s) => s.path)
				},
				null,
				2
			)
		);

		const hasBaselineInvariantError = Object.values(baselineInvariantViolations).some((n) => n > 0);
		if (opts.strict && (findingCounts.bySeverity.P0 > 0 || hasBaselineInvariantError)) {
			process.exitCode = 1;
		}
	} finally {
		await cleanup();
	}
}

main().catch((err) => {
	console.error('\n[UX PROBE FAILED]', err?.stack || err);
	process.exit(1);
});
