#!/usr/bin/env node
/**
 * Continuous Multi-Hour Soak Runner for Repose Desktop.
 *
 * Drives realistic user workflows inside the real Electron app + repose-desktopd
 * in a loop, enforces invariants.mjs on every cycle, samples Electron and
 * repose-desktopd RSS + FD telemetry, checks bounded memory/FD growth, and
 * writes JSON + Markdown soak reports (plus failure screenshots on breach).
 *
 * Usage:
 *   node apps/desktop/tests/e2e/soak.mjs --mode <stub|cloud> --duration <20s|5m|4h|12h|24h> \
 *     [--profile <dir>] [--report <path>]
 */
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createSolidPng, startFakeCloudServer } from './fakeCloudServer.mjs';
import { attachInvariants, sampleProcessMetrics } from './invariants.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const desktopRoot = path.resolve(__dirname, '../..');
const webRoot = path.resolve(desktopRoot, '../web');
const defaultOutDir = path.join(desktopRoot, 'out/e2e');

// Auto-wrap under xvfb-run on headless Linux when $DISPLAY is unset.
if (process.platform === 'linux' && !process.env.DISPLAY && process.env.REPOSE_SOAK_IN_XVFB !== '1') {
	const xvfbCheck = spawnSync('which', ['xvfb-run'], { encoding: 'utf8' });
	if (xvfbCheck.status !== 0) {
		console.error('xvfb-run is required on headless Linux when DISPLAY is unset.');
		process.exit(1);
	}
	const res = spawnSync(
		'xvfb-run',
		['-a', '-s', '-screen 0 1440x900x24', process.execPath, __filename, ...process.argv.slice(2)],
		{
			stdio: 'inherit',
			env: { ...process.env, REPOSE_SOAK_IN_XVFB: '1' }
		}
	);
	process.exit(res.status ?? 1);
}

const webRequire = createRequire(path.join(webRoot, 'package.json'));
const { _electron: electron } = webRequire('@playwright/test');

const electronBin = path.join(desktopRoot, 'node_modules/electron/dist/electron');
const daemonBin = path.join(desktopRoot, 'dist/bin/repose-desktopd');
const mainEntry = path.join(desktopRoot, 'dist/main/index.js');
const rendererIndex = path.join(desktopRoot, 'dist/renderer/index.html');
const matrixPath = path.join(__dirname, 'matrix.json');

function loadMatrixScenarioIds() {
	const parsed = JSON.parse(fs.readFileSync(matrixPath, 'utf8'));
	return new Set((parsed.scenarios || []).map((s) => s.id));
}

function parseDurationMs(raw) {
	const m = /^(\d+(?:\.\d+)?)\s*(ms|s|m|h)$/i.exec(String(raw || '').trim());
	if (!m) {
		throw new Error(`Invalid --duration "${raw}". Use e.g. 20s, 5m, 4h, 12h, or 24h.`);
	}
	const val = Number(m[1]);
	const unit = m[2].toLowerCase();
	if (unit === 'ms') return Math.max(1000, Math.round(val));
	if (unit === 's') return Math.round(val * 1000);
	if (unit === 'm') return Math.round(val * 60_000);
	return Math.round(val * 3600_000);
}

function parseArgs(argv) {
	const opts = {
		mode: 'stub',
		durationRaw: '5m',
		profile: '',
		report: '',
		sampleEvery: 0,
		maxElectronRssGrowthMb: 250,
		maxDaemonRssGrowthMb: 64,
		maxDaemonFdGrowth: 40,
		maxMainFdGrowth: 80,
		apiUrl: ''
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
				'Usage: node apps/desktop/tests/e2e/soak.mjs --mode <stub|cloud> --duration <20s|5m|4h|12h|24h> [--profile <dir>] [--report <path>]'
			);
			process.exit(0);
		} else if (arg === '--mode') {
			opts.mode = next();
		} else if (arg.startsWith('--mode=')) {
			opts.mode = arg.slice('--mode='.length);
		} else if (arg === '--duration') {
			opts.durationRaw = next();
		} else if (arg.startsWith('--duration=')) {
			opts.durationRaw = arg.slice('--duration='.length);
		} else if (arg === '--profile') {
			opts.profile = next();
		} else if (arg.startsWith('--profile=')) {
			opts.profile = arg.slice('--profile='.length);
		} else if (arg === '--report') {
			opts.report = next();
		} else if (arg.startsWith('--report=')) {
			opts.report = arg.slice('--report='.length);
		} else if (arg === '--sample-every') {
			opts.sampleEvery = Number(next());
		} else if (arg === '--max-electron-rss-growth-mb') {
			opts.maxElectronRssGrowthMb = Number(next());
		} else if (arg === '--max-daemon-rss-growth-mb') {
			opts.maxDaemonRssGrowthMb = Number(next());
		} else if (arg === '--api-url') {
			opts.apiUrl = next();
		} else {
			throw new Error(`Unknown argument: ${arg}`);
		}
	}

	if (!['stub', 'cloud'].includes(opts.mode)) {
		throw new Error(`Invalid --mode "${opts.mode}". Expected stub or cloud.`);
	}
	opts.durationMs = parseDurationMs(opts.durationRaw);
	if (!opts.sampleEvery || opts.sampleEvery < 1) {
		opts.sampleEvery = opts.durationMs <= 120_000 ? 1 : 3;
	}
	return opts;
}

function assertBuiltArtifacts() {
	for (const [label, filePath] of [
		['Electron binary', electronBin],
		['repose-desktopd binary', daemonBin],
		['Electron main bundle', mainEntry],
		['Renderer SPA bundle', rendererIndex]
	]) {
		if (!fs.existsSync(filePath)) {
			throw new Error(
				`${label} missing at ${filePath}. Run "npm --prefix apps/desktop run build:all" first.`
			);
		}
	}
}

function computeLinearSlopePerHour(points, key) {
	if (points.length < 2) return 0;
	const t0 = new Date(points[0].ts).getTime();
	const xs = points.map((p) => (new Date(p.ts).getTime() - t0) / 3600_000);
	const ys = points.map((p) => Number(p[key] || 0));
	const n = xs.length;
	const sumX = xs.reduce((a, b) => a + b, 0);
	const sumY = ys.reduce((a, b) => a + b, 0);
	const sumXY = xs.reduce((acc, x, idx) => acc + x * ys[idx], 0);
	const sumXX = xs.reduce((acc, x) => acc + x * x, 0);
	const denom = n * sumXX - sumX * sumX;
	if (Math.abs(denom) < 1e-12) return 0;
	return Number(((n * sumXY - sumX * sumY) / denom).toFixed(2));
}

function formatMarkdownReport(report) {
	const lines = [
		`# Repose Desktop Soak Report`,
		'',
		`- **Status:** ${report.ok ? 'PASS' : 'FAIL'}`,
		`- **Mode:** \`${report.mode}\``,
		`- **Duration:** ${(report.elapsedMs / 1000).toFixed(1)}s (target ${report.targetDuration})`,
		`- **Completed cycles:** ${report.cyclesCompleted}`,
		`- **Covered scenarios:** ${(report.coveredScenarios || []).map((id) => `\`${id}\``).join(', ') || 'none'}`,
		`- **Started:** ${report.startedAt}`,
		`- **Finished:** ${report.finishedAt}`,
		''
	];
	if (report.failureReason) {
		lines.push(`## Failure`, '', `\`\`\`\n${report.failureReason}\n\`\`\``, '');
	}
	if (report.telemetrySummary) {
		const t = report.telemetrySummary;
		lines.push(
			'## Memory & FD Telemetry',
			'',
			'| Metric | Baseline | Final | Peak | Delta | Slope (/hr) |',
			'| --- | ---: | ---: | ---: | ---: | ---: |',
			`| Electron Total RSS (MB) | ${t.electronRss.baseline} | ${t.electronRss.final} | ${t.electronRss.peak} | ${t.electronRss.delta} | ${t.electronRss.slopePerHour} |`,
			`| Main Process RSS (MB) | ${t.mainRss.baseline} | ${t.mainRss.final} | ${t.mainRss.peak} | ${t.mainRss.delta} | ${t.mainRss.slopePerHour} |`,
			`| repose-desktopd RSS (MB) | ${t.daemonRss.baseline} | ${t.daemonRss.final} | ${t.daemonRss.peak} | ${t.daemonRss.delta} | ${t.daemonRss.slopePerHour} |`,
			`| Main Process FDs | ${t.mainFds.baseline} | ${t.mainFds.final} | ${t.mainFds.peak} | ${t.mainFds.delta} | ${t.mainFds.slopePerHour} |`,
			`| repose-desktopd FDs | ${t.daemonFds.baseline} | ${t.daemonFds.final} | ${t.daemonFds.peak} | ${t.daemonFds.delta} | ${t.daemonFds.slopePerHour} |`,
			''
		);
	}
	if (report.failureScreenshots.length > 0) {
		lines.push('## Failure Screenshots', '');
		for (const s of report.failureScreenshots) {
			lines.push(`- \`${s}\``);
		}
		lines.push('');
	}
	return lines.join('\n');
}

function summarizeSeries(samples, key) {
	if (samples.length === 0) {
		return { baseline: 0, final: 0, peak: 0, delta: 0, slopePerHour: 0 };
	}
	// Use sample index 1 (post-warmup) as baseline when available so cold-start allocation doesn't skew delta
	const baseIdx = samples.length > 1 ? 1 : 0;
	const baseline = Number(samples[baseIdx][key] || 0);
	const finalVal = Number(samples[samples.length - 1][key] || 0);
	const peak = Math.max(...samples.map((s) => Number(s[key] || 0)));
	return {
		baseline: Number(baseline.toFixed(2)),
		final: Number(finalVal.toFixed(2)),
		peak: Number(peak.toFixed(2)),
		delta: Number((finalVal - baseline).toFixed(2)),
		slopePerHour: computeLinearSlopePerHour(samples.slice(baseIdx), key)
	};
}

async function runSoakCycle({ cycle, mode, page, electronApp, fakeCloud, watchdog, uploadPngPath }) {
	const actions = [];

	// 1. Thread switch
	if (mode === 'stub') {
		const targetTitle =
			cycle % 2 === 1 ? 'Dogfood live SSE & image checks' : 'Investigate port forwarding rules';
		const row = page.getByText(targetTitle).first();
		if (await row.isVisible().catch(() => false)) {
			await row.click();
			await page.waitForTimeout(180);
			actions.push(`switch(${targetTitle.slice(0, 18)})`);
		}
	} else {
		// Cloud mode: click visible thread rows without mutating destructive state
		const threadRows = page.locator('.rail-thread-row, [data-thread-id]');
		const count = await threadRows.count();
		if (count > 0) {
			await threadRows.nth((cycle - 1) % count).click();
			await page.waitForTimeout(250);
			actions.push('switch_cloud_thread');
		}
	}

	// 2. Stub-mode realistic send + periodic attachment & screenshot overwrite
	if (mode === 'stub') {
		const textarea = page.locator('textarea').first();
		if (await textarea.isVisible().catch(() => false)) {
			if (cycle % 3 === 1) {
				const fileInput = page.locator('input[type="file"]').first();
				if ((await fileInput.count()) > 0) {
					await fileInput.setInputFiles(uploadPngPath);
					await page.waitForFunction(
						() => {
							const chip = document.querySelector('.att-strip .att-chip');
							return Boolean(
								chip &&
									!chip.classList.contains('is-uploading') &&
									!chip.classList.contains('is-error')
							);
						},
						undefined,
						{ timeout: 10_000 }
					);
					actions.push('attach_png');
				}
			}

			const prompt = `Soak cycle ${cycle} verification`;
			await textarea.click();
			await textarea.fill(prompt);
			await page.keyboard.press('Enter');
			await page.waitForFunction(
				() => {
					const ta = document.querySelector('textarea');
					return Boolean(ta && ta.value === '');
				},
				undefined,
				{ timeout: 8_000 }
			);
			await page.waitForTimeout(260);
			actions.push('send_message');

			if (cycle % 2 === 1 && fakeCloud) {
				const color = cycle % 4 === 1 ? [59, 130, 246, 255] : [168, 85, 247, 255];
				fakeCloud.setFsRawFile('dogfood-a', 'shot.png', createSolidPng(64, 48, color));
				fakeCloud.pushSSEEvent('dogfood-a', 'git.updated', {});
				actions.push('overwrite_fs_raw');
			}
		}
	}

	// 3. Inspector toggle (Machine -> Files/Diff -> Close)
	const machineBtn = page
		.locator('[data-testid="surface-machine"], .inspector-seg button[aria-label="Machine"]')
		.first();
	if (await machineBtn.isVisible().catch(() => false)) {
		await machineBtn.click();
		await page.locator('section[aria-label="Ports"]').first().waitFor({ state: 'visible', timeout: 8_000 }).catch(() => {});
		await page.waitForTimeout(180);
		const closeBtn = page
			.locator(
				'section.mi-root header.ws-ih button[aria-label="Close"], .mi-header button[aria-label="Close panel"]'
			)
			.first();
		if (await closeBtn.isVisible().catch(() => false)) {
			await closeBtn.click();
			await page.waitForTimeout(120);
		}
		actions.push('inspector_toggle');
	}

	// 4. Window resize & hide/show stress
	if (cycle % 2 === 0) {
		const win = await electronApp.browserWindow(page);
		await win.evaluate((w) => w.setContentSize(520, 800));
		await page.setViewportSize({ width: 520, height: 800 });
		await page.waitForTimeout(150);
		await win.evaluate((w) => w.setContentSize(1440, 900));
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.waitForTimeout(150);
		actions.push('resize_cycle');
	}

	// 5. Stub-mode pause/wake lifecycle
	if (mode === 'stub' && fakeCloud && cycle % 3 === 0) {
		fakeCloud.setMachineResting('dogfood-a', 'paused');
		await page.evaluate(async () => {
			await window.__REPOSE_DESKTOP__?.request('/desktop/v1/fleet');
		});
		await page.waitForTimeout(180);
		fakeCloud.setMachineResting('dogfood-a', null);
		await page.evaluate(async () => {
			await window.__REPOSE_DESKTOP__?.request('/desktop/v1/machines/dogfood-a/wake', {
				method: 'POST',
				body: '{}'
			});
		});
		await page.waitForTimeout(180);
		actions.push('pause_wake');
	}

	// 6. Periodic renderer reload recovery
	if (cycle === 2 || cycle % 6 === 0) {
		await page.reload({ waitUntil: 'domcontentloaded' });
		await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 20_000 });
		await page.waitForTimeout(250);
		actions.push('reload');
	}

	await watchdog.assertVisibleImagesHealthy(page, { timeoutMs: 8_000 });
	await watchdog.assertClean(`soak_cycle_${cycle}`, electronApp);
	return actions;
}

async function main() {
	const opts = parseArgs(process.argv.slice(2));
	assertBuiltArtifacts();
	fs.mkdirSync(defaultOutDir, { recursive: true });

	const startedAt = new Date().toISOString();
	const startMs = Date.now();
	const endMs = startMs + opts.durationMs;

	const realHome = os.homedir();
	let ephemeralProfile = false;
	let profileDir = opts.profile ? path.resolve(opts.profile) : '';
	if (!profileDir) {
		if (opts.mode === 'stub') {
			profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-desktop-soak-'));
			ephemeralProfile = true;
		} else {
			profileDir = path.join(realHome, '.local/state/repose-dogfood-profile');
		}
	}

	const userDataDir = path.join(profileDir, 'electron');
	const xdgConfigHome = path.join(profileDir, '.config');
	const xdgDataHome = path.join(profileDir, '.local/share');
	const xdgStateHome = path.join(profileDir, '.local/state');
	const xdgCacheHome = path.join(profileDir, '.cache');
	const uploadPngPath = path.join(profileDir, 'soak-upload.png');
	for (const dir of [userDataDir, xdgConfigHome, xdgDataHome, xdgStateHome, xdgCacheHome]) {
		fs.mkdirSync(dir, { recursive: true });
	}
	fs.writeFileSync(uploadPngPath, createSolidPng(48, 48, [16, 185, 129, 255]));

	const validMatrixIds = loadMatrixScenarioIds();
	const coveredScenarios = (
		opts.mode === 'stub' ? ['DF-019', 'DF-094', 'DF-095', 'DF-096', 'DF-100'] : ['DF-094', 'DF-095', 'DF-100']
	).filter((id) => validMatrixIds.has(id));

	const baseReportPath = opts.report
		? path.resolve(opts.report).replace(/\.(json|md)$/i, '')
		: path.join(defaultOutDir, `soak-report-${opts.mode}-${Date.now()}`);
	const jsonReportPath = `${baseReportPath}.json`;
	const mdReportPath = `${baseReportPath}.md`;

	let fakeCloud = null;
	let electronApp = null;
	let watchdog = null;
	let stopRequested = false;

	const samples = [];
	const failureScreenshots = [];
	let cyclesCompleted = 0;
	let failureReason = '';

	const onSignal = () => {
		stopRequested = true;
	};
	process.on('SIGINT', onSignal);
	process.on('SIGTERM', onSignal);

	try {
		const inheritedXauthority =
			process.platform === 'linux' && process.env.DISPLAY && !process.env.XAUTHORITY
				? path.join(realHome, '.Xauthority')
				: '';

		const childEnv = {
			...process.env,
			...(inheritedXauthority && fs.existsSync(inheritedXauthority)
				? { XAUTHORITY: inheritedXauthority }
				: {}),
			HOME: profileDir,
			XDG_CONFIG_HOME: xdgConfigHome,
			XDG_DATA_HOME: xdgDataHome,
			XDG_STATE_HOME: xdgStateHome,
			XDG_CACHE_HOME: xdgCacheHome,
			REPOSE_DESKTOP_DATA_DIR: userDataDir,
			REPOSE_DESKTOP_ALLOW_MULTIPLE: '1',
			REPOSE_DESKTOP_NO_TRAY: '1',
			REPOSE_DESKTOP_E2E_METRICS: '1',
			REPOSE_DESKTOP_WIDTH: '1440',
			REPOSE_DESKTOP_HEIGHT: '900',
			REPOSE_DESKTOPD_BIN: daemonBin
		};
		delete childEnv.REPOSE_TOKEN;
		delete childEnv.REPOSE_API_URL;
		delete childEnv.REPOSE_WORKSPACE_URL;
		delete childEnv.REPOSE_LOCAL_DIR;

		const electronArgs = [
			desktopRoot,
			'--no-sandbox',
			'--disable-gpu',
			'--disable-gpu-compositing',
			'--disable-gpu-sandbox',
			`--user-data-dir=${userDataDir}`,
			'--mode',
			'cloud',
			'--allow-multiple'
		];

		if (opts.mode === 'stub') {
			fakeCloud = await startFakeCloudServer();
			childEnv.REPOSE_DESKTOP_MODE = 'cloud';
			childEnv.REPOSE_API_URL = fakeCloud.apiUrl;
			childEnv.REPOSE_TOKEN = fakeCloud.token;
			electronArgs.push('--api-url', fakeCloud.apiUrl);
		} else {
			childEnv.REPOSE_DESKTOP_MODE = 'cloud';
			if (opts.apiUrl) {
				childEnv.REPOSE_API_URL = opts.apiUrl;
				electronArgs.push('--api-url', opts.apiUrl);
			}
			if (process.env.REPOSE_DOGFOOD_TOKEN) {
				childEnv.REPOSE_TOKEN = process.env.REPOSE_DOGFOOD_TOKEN;
			}
		}

		console.log(
			`[soak] Starting mode=${opts.mode} duration=${opts.durationRaw} (sampleEvery=${opts.sampleEvery} cycles)`
		);

		electronApp = await electron.launch({
			executablePath: electronBin,
			args: electronArgs,
			env: childEnv
		});

		const page = await electronApp.firstWindow();
		watchdog = attachInvariants(page);

		await page.waitForLoadState('domcontentloaded');
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 25_000 });
		if (opts.mode === 'stub') {
			await fakeCloud.waitForSSEClient('dogfood-a', 15_000);
		}

		// Initial baseline sample (cycle 0)
		samples.push({ cycle: 0, ...(await sampleProcessMetrics(electronApp)) });

		let cycle = 0;
		while (!stopRequested && Date.now() < endMs) {
			cycle += 1;
			try {
				const actions = await runSoakCycle({
					cycle,
					mode: opts.mode,
					page,
					electronApp,
					fakeCloud,
					watchdog,
					uploadPngPath
				});
				cyclesCompleted = cycle;

				if (cycle % opts.sampleEvery === 0) {
					const s = { cycle, ...(await sampleProcessMetrics(electronApp)) };
					samples.push(s);
					console.log(
						`[soak] cycle=${cycle} elapsed=${((Date.now() - startMs) / 1000).toFixed(1)}s electronRss=${s.electronTotalRssMb}MB daemonRss=${s.daemonRssMb}MB daemonFds=${s.daemonFdCount} actions=[${actions.join(',')}]`
					);
				}
			} catch (err) {
				failureReason = err instanceof Error ? err.stack || err.message : String(err);
				const shotPath = path.join(defaultOutDir, `soak-failure-cycle-${cycle}.png`);
				try {
					await page.screenshot({ path: shotPath });
					failureScreenshots.push(shotPath);
				} catch {
					// Ignore screenshot error if page crashed.
				}
				break;
			}

			// Brief pacing pause between cycles so SSE/timers settle naturally
			if (!stopRequested && Date.now() < endMs) {
				await new Promise((r) => setTimeout(r, Math.min(400, Math.max(0, endMs - Date.now()))));
			}
		}

		// Final sample if last cycle wasn't sampled
		if (samples.length === 0 || samples[samples.length - 1].cycle !== cyclesCompleted) {
			samples.push({ cycle: cyclesCompleted, ...(await sampleProcessMetrics(electronApp)) });
		}

		const telemetrySummary = {
			electronRss: summarizeSeries(samples, 'electronTotalRssMb'),
			mainRss: summarizeSeries(samples, 'mainRssMb'),
			daemonRss: summarizeSeries(samples, 'daemonRssMb'),
			mainFds: summarizeSeries(samples, 'mainFdCount'),
			daemonFds: summarizeSeries(samples, 'daemonFdCount')
		};

		// Enforce bounded memory/FD thresholds
		if (!failureReason) {
			const breaches = [];
			if (telemetrySummary.electronRss.delta > opts.maxElectronRssGrowthMb) {
				breaches.push(
					`Electron RSS grew by ${telemetrySummary.electronRss.delta}MB (limit ${opts.maxElectronRssGrowthMb}MB)`
				);
			}
			if (telemetrySummary.daemonRss.delta > opts.maxDaemonRssGrowthMb) {
				breaches.push(
					`repose-desktopd RSS grew by ${telemetrySummary.daemonRss.delta}MB (limit ${opts.maxDaemonRssGrowthMb}MB)`
				);
			}
			if (telemetrySummary.daemonFds.delta > opts.maxDaemonFdGrowth) {
				breaches.push(
					`repose-desktopd FD count grew by ${telemetrySummary.daemonFds.delta} (limit ${opts.maxDaemonFdGrowth})`
				);
			}
			if (telemetrySummary.mainFds.delta > opts.maxMainFdGrowth) {
				breaches.push(
					`Electron main FD count grew by ${telemetrySummary.mainFds.delta} (limit ${opts.maxMainFdGrowth})`
				);
			}
			if (breaches.length > 0) {
				failureReason = `Resource leak threshold exceeded:\n- ${breaches.join('\n- ')}`;
			}
		}

		const report = {
			ok: !failureReason && cyclesCompleted > 0,
			mode: opts.mode,
			targetDuration: opts.durationRaw,
			coveredScenarios,
			startedAt,
			finishedAt: new Date().toISOString(),
			elapsedMs: Date.now() - startMs,
			cyclesCompleted,
			telemetrySummary,
			samples,
			invariants: watchdog.getSummary(),
			failureScreenshots,
			...(failureReason ? { failureReason } : {}),
			reportFiles: { json: jsonReportPath, markdown: mdReportPath }
		};

		fs.mkdirSync(path.dirname(jsonReportPath), { recursive: true });
		fs.writeFileSync(jsonReportPath, JSON.stringify(report, null, 2) + '\n');
		fs.writeFileSync(mdReportPath, formatMarkdownReport(report));

		console.log('\nSoak Run Summary:');
		console.log(
			JSON.stringify(
				{
					ok: report.ok,
					mode: report.mode,
					elapsedSec: Number((report.elapsedMs / 1000).toFixed(2)),
					cyclesCompleted: report.cyclesCompleted,
					telemetrySummary: report.telemetrySummary,
					reportFiles: report.reportFiles,
					...(failureReason ? { failureReason } : {})
				},
				null,
				2
			)
		);

		if (!report.ok) {
			process.exitCode = 1;
		}
	} finally {
		if (watchdog) watchdog.detach();
		if (electronApp) {
			try {
				await electronApp.close();
			} catch {
				try {
					electronApp.process()?.kill('SIGKILL');
				} catch {
					// Ignore.
				}
			}
		}
		if (fakeCloud) {
			await fakeCloud.close().catch(() => {});
		}
		if (ephemeralProfile) {
			fs.rmSync(profileDir, { recursive: true, force: true });
		}
	}
}

main().catch((err) => {
	console.error('\n[SOAK FAILED]', err?.stack || err);
	process.exit(1);
});
