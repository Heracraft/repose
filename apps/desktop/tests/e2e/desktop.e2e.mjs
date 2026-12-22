#!/usr/bin/env node
/**
 * Hermetic Real-Electron + repose-desktopd E2E test suite.
 *
 * Runs the real compiled repose-desktopd Go binary, real Electron main/preload,
 * and real Svelte 5 SPA renderer (repose-app://desktop) against the strict
 * production-faithful fakeCloudServer under Xvfb on Linux (or native display).
 */
import assert from 'node:assert/strict';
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
const outDir = path.join(desktopRoot, 'out/e2e');

// Auto-wrap under xvfb-run on headless Linux when $DISPLAY is unset.
if (process.platform === 'linux' && !process.env.DISPLAY && process.env.REPOSE_E2E_IN_XVFB !== '1') {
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
			env: { ...process.env, REPOSE_E2E_IN_XVFB: '1' }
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

async function waitForBenchEvent(benchLogPath, eventName, timeoutMs = 15_000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (fs.existsSync(benchLogPath)) {
			const lines = fs
				.readFileSync(benchLogPath, 'utf8')
				.trim()
				.split('\n')
				.filter(Boolean);
			for (const line of lines) {
				try {
					const parsed = JSON.parse(line);
					if (parsed.event === eventName) return parsed;
				} catch {
					// Partial write; retry next tick.
				}
			}
		}
		await new Promise((r) => setTimeout(r, 80));
	}
	throw new Error(`Timed out waiting for bench event "${eventName}" in ${benchLogPath}`);
}

async function waitForFonts(page) {
	await page.evaluate(async () => {
		if (document.fonts?.ready) {
			await document.fonts.ready;
		}
	});
}

async function waitForMarkdownImgDimensions(page, expectedWidth, expectedHeight, timeoutMs = 10_000) {
	const deadline = Date.now() + timeoutMs;
	let lastSeen = [];
	while (Date.now() < deadline) {
		const imgs = await page.evaluate(() =>
			Array.from(document.querySelectorAll('img.ws-md-img[data-ws-rel-img]')).map((el) => ({
				rel: el.getAttribute('data-ws-rel-img'),
				src: (el.getAttribute('src') || '').slice(0, 80),
				complete: el.complete,
				naturalWidth: el.naturalWidth,
				naturalHeight: el.naturalHeight,
				classes: el.className
			}))
		);
		lastSeen = imgs;
		if (
			imgs.some(
				(i) =>
					i.complete &&
					i.naturalWidth === expectedWidth &&
					i.naturalHeight === expectedHeight &&
					!i.classes.includes('ws-md-img--broken')
			)
		) {
			return imgs;
		}
		await new Promise((r) => setTimeout(r, 120));
	}
	throw new Error(
		`Timed out waiting for markdown image ${expectedWidth}x${expectedHeight}; last seen: ${JSON.stringify(lastSeen)}`
	);
}

async function runStep(name, scenarios, fn) {
	const t0 = performance.now();
	process.stdout.write(`  [RUN]  ${name} ... `);
	try {
		const detail = await fn();
		const dt = Math.round(performance.now() - t0);
		process.stdout.write(`PASS (${dt}ms)${detail ? ` — ${detail}` : ''}\n`);
		return { name, scenarios, ok: true, durationMs: dt, detail: detail || '' };
	} catch (err) {
		const dt = Math.round(performance.now() - t0);
		process.stdout.write(`FAIL (${dt}ms)\n`);
		throw err;
	}
}

async function main() {
	assertBuiltArtifacts();
	const validMatrixIds = loadMatrixScenarioIds();
	fs.mkdirSync(outDir, { recursive: true });

	const realHome = os.homedir();
	const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-desktop-e2e-'));
	const userDataDir = path.join(tmpRoot, 'userdata');
	const xdgConfigHome = path.join(tmpRoot, '.config');
	const xdgDataHome = path.join(tmpRoot, '.local/share');
	const xdgStateHome = path.join(tmpRoot, '.local/state');
	const xdgCacheHome = path.join(tmpRoot, '.cache');
	const benchLog = path.join(tmpRoot, 'bench.jsonl');
	const uploadPngPath = path.join(tmpRoot, 'dogfood-upload.png');
	for (const dir of [userDataDir, xdgConfigHome, xdgDataHome, xdgStateHome, xdgCacheHome]) {
		fs.mkdirSync(dir, { recursive: true });
	}
	fs.writeFileSync(uploadPngPath, createSolidPng(48, 48, [16, 185, 129, 255]));

	const fakeCloud = await startFakeCloudServer();
	console.log(
		`Fake cloud server listening on ${fakeCloud.apiUrl} (strict Origin=${fakeCloud.origin}, workspaceBin=${fakeCloud.workspaceBin}, fixturePorts=${fakeCloud.fixturePorts.http}/${fakeCloud.fixturePorts.tcp})`
	);

	// Pre-flight check: prove fakeCloudServer strictly enforces Origin on stream endpoints (403).
	const badOriginRes = await fetch(`${fakeCloud.url}/v1/workspace/stream/events`, {
		headers: { Origin: 'https://evil.example' }
	});
	assert.equal(
		badOriginRes.status,
		403,
		`Expected strict 403 on bad Origin for /v1/workspace/stream/events, got ${badOriginRes.status}`
	);
	const missingOriginRes = await fetch(`${fakeCloud.url}/v1/workspace/stream/events`);
	assert.equal(
		missingOriginRes.status,
		403,
		`Expected strict 403 on missing Origin for /v1/workspace/stream/events, got ${missingOriginRes.status}`
	);

	let electronApp = null;
	let watchdog = null;
	const results = [];
	const screenshots = [];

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
			HOME: tmpRoot,
			XDG_CONFIG_HOME: xdgConfigHome,
			XDG_DATA_HOME: xdgDataHome,
			XDG_STATE_HOME: xdgStateHome,
			XDG_CACHE_HOME: xdgCacheHome,
			REPOSE_DESKTOP_MODE: 'cloud',
			REPOSE_API_URL: fakeCloud.apiUrl,
			REPOSE_TOKEN: fakeCloud.token,
			REPOSE_DESKTOP_DATA_DIR: userDataDir,
			REPOSE_DESKTOP_ALLOW_MULTIPLE: '1',
			REPOSE_DESKTOP_NO_TRAY: '1',
			REPOSE_DESKTOP_E2E_METRICS: '1',
			REPOSE_DESKTOP_BENCH_LOG: benchLog,
			REPOSE_DESKTOP_WIDTH: '1440',
			REPOSE_DESKTOP_HEIGHT: '900',
			REPOSE_DESKTOPD_BIN: daemonBin
		};
		delete childEnv.REPOSE_WORKSPACE_URL;
		delete childEnv.REPOSE_LOCAL_DIR;

		const launchStart = performance.now();
		electronApp = await electron.launch({
			executablePath: electronBin,
			args: [
				desktopRoot,
				'--no-sandbox',
				'--disable-gpu',
				'--disable-gpu-compositing',
				'--disable-gpu-sandbox',
				`--user-data-dir=${userDataDir}`,
				'--mode',
				'cloud',
				'--api-url',
				fakeCloud.apiUrl,
				'--allow-multiple'
			],
			env: childEnv
		});

		const page = await electronApp.firstWindow();
		watchdog = attachInvariants(page);

		// 1. Cold start & protocol integrity
		results.push(
			await runStep('1. Cold start & protocol integrity', ['DF-001', 'DF-005'], async () => {
				await page.waitForLoadState('domcontentloaded');
				const coldStartMs = performance.now() - launchStart;
				watchdog.recordMetric('coldStartMs', coldStartMs);

				const url = page.url();
				assert.ok(
					url.startsWith('repose-app://desktop/'),
					`Expected repose-app://desktop origin, got ${url}`
				);

				await page.setViewportSize({ width: 1440, height: 900 });
				await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 25_000 });

				const readyEvt = await waitForBenchEvent(benchLog, 'workspace_ready', 20_000);
				watchdog.recordMetric('workspaceReadyMs', readyEvt.elapsed_ms ?? performance.now() - launchStart);

				// Ensure dark theme deterministically for screenshots & contrast
				await page.evaluate(() => {
					localStorage.setItem('hk-theme', 'dark');
					document.documentElement.dataset.theme = 'dark';
				});
				await waitForFonts(page);

				await watchdog.assertClean('cold_start', electronApp);
				return `origin=repose-app://desktop, workspaceReady=${Math.round(watchdog.timings.workspaceReadyMs)}ms`;
			})
		);

		// 2. Live SSE thread updates over strict cloud fallback
		results.push(
			await runStep(
				'2. Live SSE thread updates over strict cloud fallback',
				['DF-007', 'DF-029'],
				async () => {
				const tOpen = performance.now();
				// Open dogfood-a's first thread
				const threadRow = page.getByText('Dogfood live SSE & image checks').first();
				await threadRow.waitFor({ state: 'visible', timeout: 15_000 });
				await threadRow.click();

				await page
					.getByText('Ready on dogfood-a. Latest capture:', { exact: false })
					.or(page.getByText('Latest capture:', { exact: false }))
					.first()
					.waitFor({ state: 'visible', timeout: 15_000 });
				watchdog.recordMetric('threadOpenMs', performance.now() - tOpen);

				// Wait for repose-desktopd to establish the strict-Origin cloud SSE stream
				await fakeCloud.waitForSSEClient('dogfood-a', 15_000);

				// Push live thread.delta + thread.updated from real repose-workspace (no reload or tab switch!)
				const marker = `LIVE_SSE_TOKEN_${Date.now()}`;
				const tPush = performance.now();
				const pushed = await fakeCloud.pushLiveThreadUpdate(
					'dogfood-a',
					fakeCloud.ids.threadA1Id,
					`Live SSE verified without clicking away: \`${marker}\`.`,
					{ finish: true }
				);
				assert.ok(pushed.deliveredDelta >= 1, 'Expected SSE thread.delta to deliver to connected client');
				assert.ok(pushed.deliveredUpdate >= 1, 'Expected SSE thread.updated to deliver to connected client');

				await page.getByText(marker).first().waitFor({ state: 'visible', timeout: 10_000 });
				watchdog.recordMetric('sseLiveUpdateMs', performance.now() - tPush);

				// Verify real repose-workspace POST /threads/:id/fork + DELETE /threads/:id through repose-desktopd
				const forkRes = await page.evaluate(async (tid) => {
					const res = await window.__REPOSE_DESKTOP__?.request(
						`/desktop/v1/machines/dogfood-a/workspace/api/v1/machines/dogfood-a/threads/${tid}/fork`,
						{ method: 'POST', body: JSON.stringify({ turn_index: 0 }) }
					);
					return res ? { status: res.status, body: JSON.parse(res.bodyText || '{}') } : null;
				}, fakeCloud.ids.threadA1Id);
				assert.equal(
					forkRes?.status,
					200,
					`Expected real repose-workspace POST /threads/:id/fork 200, got ${forkRes?.status}`
				);
				const forkedId = forkRes?.body?.thread?.id || '';
				assert.ok(
					forkedId && forkedId !== fakeCloud.ids.threadA1Id,
					`Expected new forked thread id from real repose-workspace, got ${JSON.stringify(forkRes?.body)}`
				);
				const delRes = await page.evaluate(async (fid) => {
					const res = await window.__REPOSE_DESKTOP__?.request(
						`/desktop/v1/machines/dogfood-a/workspace/api/v1/machines/dogfood-a/threads/${fid}`,
						{ method: 'DELETE' }
					);
					return res?.status ?? 0;
				}, forkedId);
				assert.equal(delRes, 200, `Expected DELETE forked thread 200, got ${delRes}`);

				// Ensure working spinner/state cleared once thread.updated arrived
				await page.waitForTimeout(250);
				await watchdog.assertClean('live_sse', electronApp);
				return `delivered=${marker}, forked=${forkedId.slice(0, 12)}, sseLiveUpdate=${Math.round(watchdog.timings.sseLiveUpdateMs)}ms`;
			})
		);

		// 3. Attachment upload + render + markdown image + overwrite refresh
		results.push(
			await runStep(
				'3. Attachment upload + chat image + markdown image + overwrite refresh',
				['DF-067', 'DF-080'],
				async () => {
				// Verify initial markdown image (48x48) loaded cleanly
				const tImg = performance.now();
				await waitForMarkdownImgDimensions(page, 48, 48, 12_000);
				watchdog.recordMetric('imageRenderMs', performance.now() - tImg);

				// Attach real PNG via ComposerBar hidden <input type="file">
				const fileInput = page.locator('input[type="file"]').first();
				await fileInput.setInputFiles(uploadPngPath);

				// Wait for thumbnail chip to render with naturalWidth > 0 (FormData POST through repose-desktopd!)
				const composerThumb = page.locator('.att-strip img.att-thumb').first();
				await composerThumb.waitFor({ state: 'visible', timeout: 10_000 });
				await page.waitForFunction(
					() => {
						const el = document.querySelector('.att-strip img.att-thumb');
						return Boolean(el && el.complete && el.naturalWidth > 0);
					},
					undefined,
					{ timeout: 10_000 }
				);

				// Ensure upload finished (not uploading, not error)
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

				const statsAfterUpload = fakeCloud.getStats();
				assert.ok(
					statsAfterUpload.attachmentsUploaded >= 1,
					'Expected multipart POST /attachments to hit fakeCloudServer'
				);
				assert.ok(
					statsAfterUpload.corsHeadersEmitted > 0,
					'Expected upstream Access-Control-Allow-Origin: * headers to be emitted and stripped cleanly'
				);

				// Send message with attachment
				const textarea = page.locator('textarea').first();
				await textarea.click();
				const promptText = 'Please verify uploaded screenshot attachment';
				await textarea.fill(promptText);
				const tSend = performance.now();
				await page.keyboard.press('Enter');

				await page
					.getByText('Received your attachment and verified the upload', { exact: false })
					.first()
					.waitFor({ state: 'visible', timeout: 15_000 });
				watchdog.recordMetric('sendToUpdateMs', performance.now() - tSend);

				// Verify ALL visible images (chat bubble attachment + markdown images) have naturalWidth > 0
				const visibleImgs = await watchdog.assertVisibleImagesHealthy(page, { timeoutMs: 10_000 });
				assert.ok(
					visibleImgs.length >= 2,
					`Expected at least 2 healthy visible images (chat attachment + markdown), got ${visibleImgs.length}`
				);

				// Capture main 1440x900 1x screenshot while chat attachment + markdown image are visible
				const mainShotPath = path.join(outDir, 'desktop-e2e-main-1440.png');
				await page.screenshot({ path: mainShotPath });
				screenshots.push(mainShotPath);

				// Overwrite real shot.png on disk with a new 96x64 blue PNG & trigger live refresh via git.updated SSE
				fakeCloud.setFsRawFile(
					'dogfood-a',
					'shot.png',
					createSolidPng(96, 64, [59, 130, 246, 255])
				);
				fakeCloud.pushSSEEvent('dogfood-a', 'git.updated', {});

				await waitForMarkdownImgDimensions(page, 96, 64, 12_000);
				await watchdog.assertVisibleImagesHealthy(page, { timeoutMs: 8_000 });

				// Verify real repose-workspace /fs/raw ETag + If-None-Match -> 304 Not Modified
				const fsRawCheck = await page.evaluate(async (shotPath) => {
					const qs = encodeURIComponent(shotPath);
					const first = await window.__REPOSE_DESKTOP__?.request(
						`/desktop/v1/machines/dogfood-a/workspace/api/v1/machines/dogfood-a/fs/raw?path=${qs}`
					);
					const etag = first?.headers?.etag || first?.headers?.ETag || '';
					const second = etag
						? await window.__REPOSE_DESKTOP__?.request(
								`/desktop/v1/machines/dogfood-a/workspace/api/v1/machines/dogfood-a/fs/raw?path=${qs}`,
								{ headers: { 'If-None-Match': etag } }
							)
						: null;
					return { firstStatus: first?.status, etag, secondStatus: second?.status };
				}, path.join(fakeCloud.repos['dogfood-a'], 'shot.png'));
				assert.equal(fsRawCheck.firstStatus, 200, `Expected real /fs/raw 200, got ${fsRawCheck.firstStatus}`);
				assert.ok(fsRawCheck.etag, 'Expected real /fs/raw ETag header');
				assert.equal(
					fsRawCheck.secondStatus,
					304,
					`Expected real /fs/raw If-None-Match -> 304, got ${fsRawCheck.secondStatus}`
				);

				await watchdog.assertClean('attachments_and_images', electronApp);
				return `uploaded=1, visibleImgs=${visibleImgs.length}, refreshedImg=96x64, fsRaw304=ok`;
			})
		);

		// 4. Composer never sticks + narrow window Enter (< 768px)
		results.push(
			await runStep(
				'4. Composer never sticks + narrow window Enter (500x800)',
				['DF-062'],
				async () => {
					const win = await electronApp.browserWindow(page);
					await win.evaluate((w) => w.setContentSize(500, 800));
					await page.setViewportSize({ width: 500, height: 800 });
					await page.waitForFunction(() => window.innerWidth <= 520, undefined, { timeout: 5_000 });

				const textarea = page.locator('textarea').first();
				await textarea.waitFor({ state: 'visible', timeout: 8_000 });
				await textarea.click();
				const narrowPrompt = `Narrow window submit ${Date.now()}`;
				await textarea.fill(narrowPrompt);
				await page.keyboard.press('Enter');

				// Composer draft must clear immediately and never stick
				await page.waitForFunction(
					() => {
						const ta = document.querySelector('textarea');
						return Boolean(ta && ta.value === '');
					},
					undefined,
					{ timeout: 8_000 }
				);

				await page
					.getByText(narrowPrompt, { exact: false })
					.first()
					.waitFor({ state: 'visible', timeout: 12_000 });
				await page
					.getByText(`Processed on dogfood-a: "${narrowPrompt}"`, { exact: false })
					.or(page.getByText('All live SSE frames delivered over strict cloud fallback.', { exact: false }))
					.first()
					.waitFor({ state: 'visible', timeout: 12_000 });

				const narrowShotPath = path.join(outDir, 'desktop-e2e-narrow-500.png');
				await page.screenshot({ path: narrowShotPath });
				screenshots.push(narrowShotPath);

				// Restore 1440x900 window
				await win.evaluate((w) => w.setContentSize(1440, 900));
				await page.setViewportSize({ width: 1440, height: 900 });
				await page.waitForFunction(() => window.innerWidth >= 1400, undefined, { timeout: 5_000 });

				await watchdog.assertClean('narrow_composer_enter', electronApp);
				return '500x800 Enter submitted cleanly and cleared draft';
			})
		);

		// 5. MachineInspector deduplicated ports + Chrome Bridge + zero storm
		results.push(
			await runStep(
				'5. MachineInspector deduplicated ports + Chrome Bridge + zero storm',
				['DF-040', 'DF-044', 'DF-047', 'DF-100'],
				async () => {
					const machineBtn = page.locator('.inspector-seg button[aria-label="Machine"]').first();
					await machineBtn.waitFor({ state: 'visible', timeout: 10_000 });
					await machineBtn.click();

					const portsSections = page.locator('section[aria-label="Ports"]');
					await portsSections.first().waitFor({ state: 'visible', timeout: 10_000 });

				// Assert 0 duplicate Ports sections
				assert.equal(
					await portsSections.count(),
					1,
					`Expected exactly 1 Ports section, found ${await portsSections.count()}`
				);

				// The sheet lists only forwards Preview cannot show, so no row offers
				// Preview and no row carries the old TCP tag.
				assert.equal(
					await portsSections.first().locator('button:has-text("Preview")').count(),
					0,
					'Expected no Preview button in the Ports section'
				);
				assert.equal(
					await portsSections.first().locator('.mp-port-kind').count(),
					0,
					'Expected no TCP tag in the Ports section'
				);

				assert.equal(
					await page.locator('.mp-row', { hasText: ':9227' }).count(),
					0,
					'Expected platform noise port :9227 to be filtered out'
				);

				// Toggle Auto-forward switch off and back on
				const autoFwdSwitch = page.locator('button[role="switch"][aria-label="Auto-forward ports"]');
				await autoFwdSwitch.waitFor({ state: 'visible', timeout: 5_000 });
				const initialAuto = await autoFwdSwitch.getAttribute('aria-checked');
				await autoFwdSwitch.click();
				await page.waitForFunction(
					(prev) =>
						document
							.querySelector('button[role="switch"][aria-label="Auto-forward ports"]')
							?.getAttribute('aria-checked') !== prev,
					initialAuto,
					{ timeout: 6_000 }
				);
				await autoFwdSwitch.click();
				await page.waitForFunction(
					(prev) =>
						document
							.querySelector('button[role="switch"][aria-label="Auto-forward ports"]')
							?.getAttribute('aria-checked') === prev,
					initialAuto,
					{ timeout: 6_000 }
				);

				// Chrome bridge: Allowed sites hidden while OFF
				const bridgeSwitch = page.locator('button[role="switch"][aria-label="Chrome bridge"]');
				await bridgeSwitch.waitFor({ state: 'visible', timeout: 8_000 });
				assert.equal(await bridgeSwitch.getAttribute('aria-checked'), 'false');
				assert.equal(
					await page.locator('section[aria-label="Chrome bridge"] button', { hasText: 'Allowed sites' }).count(),
					0,
					'Expected Allowed sites to be hidden while Chrome Bridge is OFF'
				);

				// Click Chrome Bridge -> flips optimistically without stalling
				// Observe aria-checked via MutationObserver before clicking so fast stub-mode error
				// settlements cannot race past the optimistic 'true' transition.
				await page.evaluate(() => {
					const sw = document.querySelector('button[role="switch"][aria-label="Chrome bridge"]');
					window.__e2eBridgeFlipStart = performance.now();
					window.__e2eBridgeFlippedMs = null;
					if (sw) {
						const mo = new MutationObserver(() => {
							if (sw.getAttribute('aria-checked') === 'true') {
								window.__e2eBridgeFlippedMs = Math.round(
									performance.now() - window.__e2eBridgeFlipStart
								);
								mo.disconnect();
							}
						});
						mo.observe(sw, { attributes: true, attributeFilter: ['aria-checked'] });
						window.__e2eBridgeMo = mo;
					}
				});
				const tBridgeClick = performance.now();
				await bridgeSwitch.click();
				await page.waitForFunction(
					() =>
						window.__e2eBridgeFlippedMs !== null ||
						document
							.querySelector('button[role="switch"][aria-label="Chrome bridge"]')
							?.getAttribute('aria-checked') === 'true',
					undefined,
					{ timeout: 2_000 }
				);
				const observedFlipMs = await page.evaluate(() => {
					window.__e2eBridgeMo?.disconnect();
					delete window.__e2eBridgeMo;
					return window.__e2eBridgeFlippedMs;
				});
				const flipMs = observedFlipMs ?? Math.round(performance.now() - tBridgeClick);
				assert.ok(flipMs < 1500, `Chrome bridge toggle stalled (${flipMs}ms)`);

				// Capture inspector screenshot while Ports + Chrome Bridge are visible
				const inspectorShotPath = path.join(outDir, 'desktop-e2e-inspector-1440.png');
				await page.screenshot({ path: inspectorShotPath });
				screenshots.push(inspectorShotPath);

				// Turn bridge back off if still checked (or let it settle cleanly)
				if ((await bridgeSwitch.getAttribute('aria-checked')) === 'true') {
					await bridgeSwitch.click();
					await page.waitForFunction(
						() =>
							document
								.querySelector('button[role="switch"][aria-label="Chrome bridge"]')
								?.getAttribute('aria-checked') === 'false',
						undefined,
						{ timeout: 4_000 }
					);
				}

				// Verify zero request storms on tunnels / bridge IPC endpoints
				const ipcSnap = await watchdog.checkIpcStorms(electronApp);
				const tunnelHits = ipcSnap.counts['GET /desktop/v1/tunnels'] || 0;
				const bridgeHits = ipcSnap.counts['GET /desktop/v1/machines/dogfood-a/bridge'] || 0;
				assert.ok(tunnelHits <= 20, `Too many /tunnels calls: ${tunnelHits}`);
				assert.ok(bridgeHits <= 20, `Too many /bridge calls: ${bridgeHits}`);

				// Close inspector
				const closeBtn = page.locator('.mi-header button[aria-label="Close panel"]').first();
				if (await closeBtn.isVisible()) {
					await closeBtn.click();
				}

				await watchdog.assertClean('machine_inspector', electronApp);
				return `ports=[${fakeCloud.fixturePorts.http}:Preview, ${fakeCloud.fixturePorts.tcp}:TCP], bridgeFlip=${flipMs}ms, tunnelHits=${tunnelHits}, bridgeHits=${bridgeHits}`;
			})
		);

		// 6. Freeze / Pause / Wake lifecycle + Group preservation
		results.push(
			await runStep(
				'6. Freeze / Pause / Wake lifecycle + Group preservation',
				['DF-019', 'DF-020', 'DF-074'],
				async () => {
				// Confirm sidebar Groups view shows "Dogfood Core" custom group
				const groupBlock = page.locator('.rail-group-block', { hasText: 'Dogfood Core' }).first();
				await groupBlock.waitFor({ state: 'visible', timeout: 10_000 });

				// Pause dogfood-a on server and trigger fleet refresh; verify custom group preserves BOTH keys
				fakeCloud.setMachineResting('dogfood-a', 'paused');
				await page.evaluate(async () => {
					await window.__REPOSE_DESKTOP__?.request('/desktop/v1/fleet');
				});
				await page.waitForTimeout(350);

				// Restore dogfood-a to awake
				fakeCloud.setMachineResting('dogfood-a', null);

				// Check synced workspace state still preserves BOTH thread keys (dogfood-a + frozen dogfood-b)
				const wsState = fakeCloud.getWorkspaceState();
				const coreGroup = wsState.state?.groups?.find((g) => g.id === 'grp-dogfood-core');
				assert.ok(coreGroup, 'Expected grp-dogfood-core to exist in synced workspace state');
				assert.ok(
					coreGroup.thread_keys.includes(`dogfood-a:${fakeCloud.ids.threadA1Id}`),
					`Group lost dogfood-a key: ${JSON.stringify(coreGroup.thread_keys)}`
				);
				assert.ok(
					coreGroup.thread_keys.includes(`dogfood-b:${fakeCloud.ids.threadB1Id}`),
					`Group lost frozen dogfood-b key: ${JSON.stringify(coreGroup.thread_keys)}`
				);

				// Switch sidebar to Machines view (or wake frozen dogfood-b directly via desktop daemon / UI)
				const machinesTab = page.locator('button[role="radio"], button', { hasText: /^Machines$/ }).first();
				if (await machinesTab.isVisible().catch(() => false)) {
					await machinesTab.click();
					await page.waitForTimeout(250);
				}

				// Click dogfood-b or wake it via UI button / machine menu
				const wakeBtn = page
					.locator('button:has-text("Resume"), button:has-text("Thaw")')
					.first();
				if (await wakeBtn.isVisible().catch(() => false)) {
					await wakeBtn.click();
				} else {
					// Open dogfood-b machine actions menu -> Resume or Thaw, or trigger wake via bridge if collapsed
					const dogfoodBNode = page.getByText('dogfood-b').first();
					if (await dogfoodBNode.isVisible().catch(() => false)) {
						await dogfoodBNode.hover();
						await page.waitForTimeout(150);
					}
					const wakeBtnHover = page.locator('button:has-text("Resume"), button:has-text("Thaw")').first();
					if (await wakeBtnHover.isVisible().catch(() => false)) {
						await wakeBtnHover.click();
					} else {
						const wakeRes = await page.evaluate(async () => {
							return window.__REPOSE_DESKTOP__?.request('/desktop/v1/machines/dogfood-b/wake', {
								method: 'POST',
								body: '{}'
							});
						});
						assert.equal(wakeRes?.status, 200, `Expected wake status 200, got ${wakeRes?.status}`);
					}
				}

				// Wait for fakeCloudServer to record wake on dogfood-b
				const wakeDeadline = Date.now() + 10_000;
				while (Date.now() < wakeDeadline && fakeCloud.getStats().wakes < 1) {
					await new Promise((r) => setTimeout(r, 100));
				}
				assert.ok(fakeCloud.getStats().wakes >= 1, 'Expected POST /v1/projects/:id/wake to run for dogfood-b');

				// Open dogfood-b's thread and verify live thread access after wake!
				const groupsTab = page.locator('button[role="radio"], button', { hasText: /^Groups$/ }).first();
				if (await groupsTab.isVisible().catch(() => false)) {
					await groupsTab.click();
					await page.waitForTimeout(250);
				}
				const bThreadRow = page.getByText('Frozen worker queue audit').first();
				await bThreadRow.waitFor({ state: 'visible', timeout: 15_000 });
				await bThreadRow.click();

				await page
					.getByText('Worker dogfood-b is awake and healthy.', { exact: false })
					.or(page.getByText('is awake and healthy.', { exact: false }))
					.first()
					.waitFor({ state: 'visible', timeout: 15_000 });

				// Verify custom group STILL contains both keys after wake
				const wsStateAfter = fakeCloud.getWorkspaceState();
				const coreGroupAfter = wsStateAfter.state?.groups?.find((g) => g.id === 'grp-dogfood-core');
				assert.equal(coreGroupAfter?.thread_keys.length, 2, 'Expected both group keys preserved after wake');

				await watchdog.assertClean('freeze_wake_groups', electronApp);
				return `wakes=${fakeCloud.getStats().wakes}, groupKeysPreserved=${coreGroupAfter.thread_keys.length}`;
			})
		);

		// 7. Renderer reload recovery (Ctrl+R / crash recovery path)
		results.push(
			await runStep('7. Renderer reload recovery (IPC v2 rebind)', ['DF-095'], async () => {
				await page.reload({ waitUntil: 'domcontentloaded' });
				await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 20_000 });

				// Verify IPC v2 bridge works cleanly after reload
				const healthAfterReload = await page.evaluate(async () => {
					const res = await window.__REPOSE_DESKTOP__?.request('/desktop/v1/health');
					return res ? { status: res.status, body: JSON.parse(res.bodyText) } : null;
				});
				assert.equal(healthAfterReload?.status, 200, 'Expected IPC /health 200 after reload');
				assert.equal(healthAfterReload?.body?.ok, true, 'Expected healthy daemon after reload');

				await page.getByText('Dogfood live SSE & image checks').first().waitFor({
					state: 'visible',
					timeout: 15_000
				});
				await page.getByText('Dogfood live SSE & image checks').first().click();

				// Verify persisted chat attachment is re-fetched via GET /attachments/:id after reload
				await page
					.getByText('Please verify uploaded screenshot attachment', { exact: false })
					.first()
					.waitFor({ state: 'visible', timeout: 15_000 });
				const attDeadline = Date.now() + 10_000;
				while (Date.now() < attDeadline && fakeCloud.getStats().attachmentsServed < 1) {
					await new Promise((r) => setTimeout(r, 100));
				}
				assert.ok(
					fakeCloud.getStats().attachmentsServed >= 1,
					'Expected cold GET /attachments/:id fetch after reload'
				);
				await watchdog.assertVisibleImagesHealthy(page, { timeoutMs: 10_000 });
				await watchdog.assertClean('renderer_reload', electronApp);
				return `IPC v2 rebound cleanly + cold GET /attachments served (${fakeCloud.getStats().attachmentsServed})`;
			})
		);

		// 8. New machine: the dashboard's form over the daemon's control relay (I-2624)
		results.push(
			await runStep('8. New machine dialog is the dashboard form', ['DF-024'], async () => {
				fakeCloud.resetStats();
				await page.getByRole('button', { name: /new machine/i }).first().click();
				const form = page.getByTestId('new-machine-form');
				await form.waitFor({ state: 'visible', timeout: 8_000 });

				// Every field of /projects?new, each filled from the account through the relay.
				for (const sel of ['#nm-name', 'select#nm-life', '#nm-repo']) {
					assert.equal(await form.locator(sel).count(), 1, `Expected one ${sel} in the dialog`);
				}
				assert.equal(await form.locator('#nm-agent').count(), 0, 'Agent dropdown must be removed');
				assert.equal(await form.locator('input[name="nm-size"]').count(), 4, 'Expected four sizes');
				await form
					.getByTestId('dash-github-repo-list')
					.getByRole('option')
					.first()
					.waitFor({ state: 'visible', timeout: 8_000 });
				assert.equal(
					await page.getByTestId('new-machine-modal').count(),
					0,
					'The compact Workspace-only dialog must not come back'
				);

				// Pressing Enter inside the repository search field must search, never create.
				await form.locator('#nm-repo').fill('repose');
				await form.locator('#nm-repo').press('Enter');
				assert.equal(
					fakeCloud.getStats().projectCreates.length,
					0,
					'Pressing Enter in the repository search box must not submit the dialog'
				);
				await form.locator('#nm-repo').fill('');

				const shot = path.join(outDir, 'e2e-08-new-machine-dialog.png');
				await page.screenshot({ path: shot });
				screenshots.push(shot);

				await form.locator('#nm-name').fill('e2e-made');
				await form.locator('input[name="nm-size"][value="small"]').check({ force: true });
				await form.getByRole('button', { name: 'Create' }).click();
				await form.waitFor({ state: 'hidden', timeout: 10_000 });

				const creates = fakeCloud.getStats().projectCreates;
				assert.equal(creates.length, 1, 'Expected one POST /v1/projects through the relay');
				assert.equal(creates[0].name, 'e2e-made');
				assert.equal(creates[0].class, 'small');
				assert.ok(!('agent_default' in creates[0]), 'The form sends no agent_default');
				assert.ok(!('start_agent' in creates[0]), 'The form sends no start_agent');
				assert.ok(!('remote_control' in creates[0]), 'The form sends no remote_control');

				// The daemon's own fleet has the machine, and Workspace selected it.
				const fleet = await page.evaluate(async () => {
					const res = await window.__REPOSE_DESKTOP__?.request('/desktop/v1/fleet');
					return res ? JSON.parse(res.bodyText) : null;
				});
				assert.ok(
					fleet?.machines?.some((m) => m.slug === 'e2e-made'),
					'Expected the new machine in /desktop/v1/fleet'
				);
				await page.getByText('e2e-made').first().waitFor({ state: 'visible', timeout: 10_000 });

				// A route off the relay's list never leaves the daemon.
				const refused = await page.evaluate(async () => {
					const res = await window.__REPOSE_DESKTOP__?.request('/desktop/v1/control/secrets');
					return res ? res.status : 0;
				});
				assert.equal(refused, 404, 'Expected the relay to refuse an unlisted route');
				assert.ok(
					!Object.keys(fakeCloud.getStats().byRoute).some((k) => k.includes('/v1/secrets')),
					'An unlisted route reached the api'
				);

				await watchdog.assertClean('new_machine_dialog', electronApp);
				return `fields=name,size,keep,repository; created=${creates[0].name} (${creates[0].class})`;
			})
		);

		// 9. Final telemetry & screenshot verification
		const procMetrics = await sampleProcessMetrics(electronApp);
		const summary = watchdog.getSummary();
		const serverStats = fakeCloud.getStats();

		for (const shot of screenshots) {
			assert.ok(fs.existsSync(shot), `Missing screenshot: ${shot}`);
			assert.ok(fs.statSync(shot).size > 2000, `Screenshot too small: ${shot}`);
		}

		const coveredScenarios = Array.from(new Set(results.flatMap((r) => r.scenarios || []))).sort();
		for (const id of coveredScenarios) {
			assert.ok(validMatrixIds.has(id), `Reported scenario ID "${id}" missing from matrix.json`);
		}

		const report = {
			ok: true,
			timestamp: new Date().toISOString(),
			coveredScenarios,
			steps: results,
			timings: summary.timings,
			memory: procMetrics,
			fakeCloudStats: {
				totalRequests: serverStats.totalRequests,
				originRejections: serverStats.originRejections,
				corsHeadersEmitted: serverStats.corsHeadersEmitted,
				sseConnections: serverStats.sseConnections,
				attachmentsUploaded: serverStats.attachmentsUploaded,
				attachmentsServed: serverStats.attachmentsServed,
				fsRawServed: serverStats.fsRawServed,
				fsRawNotModified: serverStats.fsRawNotModified,
				wakes: serverStats.wakes
			},
			screenshots
		};

		const reportPath = path.join(outDir, 'e2e-report.json');
		fs.writeFileSync(reportPath, JSON.stringify(report, null, 2) + '\n');

		console.log('\nReal-Electron E2E Summary:');
		console.log(JSON.stringify(report, null, 2));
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
		await fakeCloud.close();
		fs.rmSync(tmpRoot, { recursive: true, force: true });
	}
}

main().catch((err) => {
	console.error('\n[E2E FAILED]', err?.stack || err);
	process.exit(1);
});
