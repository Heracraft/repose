#!/usr/bin/env node
import { createRequire } from 'node:module';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const desktopRoot = path.resolve(__dirname, '..');
const webRoot = path.resolve(desktopRoot, '../web');

// Load Playwright from apps/web (keeps apps/desktop zero-bloat).
const webRequire = createRequire(path.join(webRoot, 'package.json'));
const { _electron: electron } = webRequire('@playwright/test');

const electronBin = path.join(desktopRoot, 'node_modules/electron/dist/electron');

function dirSizeBytes(targetPath) {
	if (!fs.existsSync(targetPath)) return 0;
	const st = fs.statSync(targetPath);
	if (st.isFile()) return st.size;
	let total = 0;
	for (const entry of fs.readdirSync(targetPath, { withFileTypes: true })) {
		total += dirSizeBytes(path.join(targetPath, entry.name));
	}
	return total;
}

function readProcessTreeRss(rootPid, appMetrics = []) {
	const procEntries = fs
		.readdirSync('/proc')
		.filter((name) => /^\d+$/.test(name))
		.map(Number);

	const childrenByParent = new Map();
	const metaByPid = new Map();
	const typeByPid = new Map();
	for (const m of appMetrics) {
		if (m && typeof m.pid === 'number') {
			typeByPid.set(m.pid, String(m.type || ''));
		}
	}

	for (const pid of procEntries) {
		try {
			const statusText = fs.readFileSync(`/proc/${pid}/status`, 'utf8');
			const ppidMatch = statusText.match(/^PPid:\s+(\d+)/m);
			const rssMatch = statusText.match(/^VmRSS:\s+(\d+)\s+kB/m);
			const nameMatch = statusText.match(/^Name:\s+(.+)/m);
			const cmdline = fs
				.readFileSync(`/proc/${pid}/cmdline`, 'utf8')
				.replace(/\0/g, ' ')
				.trim();
			const ppid = ppidMatch ? Number(ppidMatch[1]) : 0;
			const rssKb = rssMatch ? Number(rssMatch[1]) : 0;
			const name = nameMatch ? nameMatch[1].trim() : '';
			metaByPid.set(pid, { pid, ppid, rssKb, name, cmdline });
			if (!childrenByParent.has(ppid)) childrenByParent.set(ppid, []);
			childrenByParent.get(ppid).push(pid);
		} catch {
			// Process exited mid-scan.
		}
	}

	const visited = new Set();
	const queue = [rootPid, ...typeByPid.keys()];
	while (queue.length > 0) {
		const cur = queue.shift();
		if (visited.has(cur)) continue;
		visited.add(cur);
		for (const child of childrenByParent.get(cur) ?? []) {
			queue.push(child);
		}
	}

	let mainKb = 0;
	let rendererKb = 0;
	let otherElectronKb = 0;
	let desktopdKb = 0;

	for (const pid of visited) {
		const info = metaByPid.get(pid);
		if (!info) continue;
		const metricType = typeByPid.get(pid) || '';
		if (info.name.includes('repose-desktopd') || info.cmdline.includes('repose-desktopd')) {
			desktopdKb += info.rssKb;
		} else if (pid === rootPid || metricType === 'Browser') {
			mainKb += info.rssKb;
		} else if (metricType === 'Tab' || info.cmdline.includes('--type=renderer')) {
			rendererKb += info.rssKb;
		} else {
			otherElectronKb += info.rssKb;
		}
	}

	const toMb = (kb) => Number((kb / 1024).toFixed(2));
	const totalKb = mainKb + rendererKb + otherElectronKb + desktopdKb;
	return {
		rss_total_mb: toMb(totalKb),
		rss_breakdown_mb: {
			main: toMb(mainKb),
			renderer: toMb(rendererKb),
			other_electron: toMb(otherElectronKb),
			desktopd: toMb(desktopdKb)
		}
	};
}

function median(values) {
	if (values.length === 0) return 0;
	const sorted = [...values].sort((a, b) => a - b);
	const mid = Math.floor(sorted.length / 2);
	const val = sorted.length % 2 === 0 ? (sorted[mid - 1] + sorted[mid]) / 2 : sorted[mid];
	return Number(val.toFixed(3));
}

async function run() {
	const benchLog = path.join(os.tmpdir(), `repose-desktop-bench-${Date.now()}.jsonl`);
	const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-desktop-bench-ud-'));

	const launchStart = Date.now();
	const electronApp = await electron.launch({
		executablePath: electronBin,
		args: [
			desktopRoot,
			'--no-sandbox',
			'--disable-gpu-sandbox',
			`--user-data-dir=${userDataDir}`,
			'--mode',
			'demo',
			'--allow-multiple'
		],
		env: {
			...process.env,
			REPOSE_DESKTOP_MODE: 'demo',
			REPOSE_DESKTOP_HEADLESS: '1',
			REPOSE_DESKTOP_NO_TRAY: '1',
			REPOSE_DESKTOP_ALLOW_MULTIPLE: '1',
			REPOSE_DESKTOP_BENCH_LOG: benchLog
		}
	});

	try {
		const page = await electronApp.firstWindow();
		await page.waitForLoadState('domcontentloaded');
		const domReadyWallMs = Date.now() - launchStart;

		// Wait for full Svelte hydration with seeded demo machine and active thread.
		await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 20_000 });
		await page.locator('text=Build native desktop sidecar daemon').first().waitFor({
			state: 'visible',
			timeout: 20_000
		});
		const ttiWallMs = Date.now() - launchStart;

		// Measure 50 real IPC roundtrips (alternating health & fleet).
		const ipcSamples = await page.evaluate(async () => {
			const bridge = window.__REPOSE_DESKTOP__;
			if (!bridge) throw new Error('__REPOSE_DESKTOP__ missing');
			// Warmup 3 calls
			await bridge.request('/desktop/v1/health');
			await bridge.request('/desktop/v1/fleet');
			await bridge.request('/desktop/v1/health');

			const times = [];
			for (let i = 0; i < 50; i += 1) {
				const endpoint = i % 2 === 0 ? '/desktop/v1/health' : '/desktop/v1/fleet';
				const t0 = performance.now();
				const res = await bridge.request(endpoint);
				const dt = performance.now() - t0;
				if (res.status !== 200) throw new Error(`IPC failed: ${res.status}`);
				times.push(dt);
			}
			return times;
		});

		// Let idle settle for 3 seconds before measuring RSS.
		await new Promise((r) => setTimeout(r, 3000));

		const mainPid = electronApp.process().pid;
		const appMetrics = await electronApp.evaluate(({ app }) => app.getAppMetrics());
		const rss = readProcessTreeRss(mainPid, appMetrics);

		// Parse main-process telemetry if available.
		let coldStartMs = domReadyWallMs;
		let ttiMs = ttiWallMs;
		let daemonReadyMs = null;
		if (fs.existsSync(benchLog)) {
			const lines = fs
				.readFileSync(benchLog, 'utf8')
				.trim()
				.split('\n')
				.filter(Boolean)
				.map((l) => JSON.parse(l));
			const domEvt = lines.find((e) => e.event === 'dom_ready');
			const wsEvt = lines.find((e) => e.event === 'workspace_ready');
			const daemonEvt = lines.find((e) => e.event === 'daemon_ready');
			if (domEvt?.elapsed_ms) coldStartMs = domEvt.elapsed_ms;
			if (wsEvt?.elapsed_ms) ttiMs = wsEvt.elapsed_ms;
			if (daemonEvt?.elapsed_ms) daemonReadyMs = daemonEvt.elapsed_ms;
		}

		const rendererBytes = dirSizeBytes(path.join(desktopRoot, 'dist/renderer'));
		const mainBytes =
			dirSizeBytes(path.join(desktopRoot, 'dist/main')) +
			dirSizeBytes(path.join(desktopRoot, 'dist/preload'));
		const desktopdBytes = dirSizeBytes(path.join(desktopRoot, 'dist/bin/repose-desktopd'));
		const toMb = (b) => Number((b / (1024 * 1024)).toFixed(2));

		const report = {
			timestamp: new Date().toISOString(),
			cold_start_ms: coldStartMs,
			daemon_ready_ms: daemonReadyMs,
			tti_ms: ttiMs,
			ipc_roundtrip_ms: median(ipcSamples),
			ipc_p95_ms: Number(
				[...ipcSamples].sort((a, b) => a - b)[Math.floor(ipcSamples.length * 0.95)].toFixed(3)
			),
			rss_total_mb: rss.rss_total_mb,
			rss_breakdown_mb: rss.rss_breakdown_mb,
			bundle_size_mb: toMb(rendererBytes + mainBytes + desktopdBytes),
			bundle_breakdown_mb: {
				renderer: toMb(rendererBytes),
				main_preload: toMb(mainBytes),
				desktopd: toMb(desktopdBytes)
			}
		};

		const outFlagIdx = process.argv.indexOf('--out');
		if (outFlagIdx >= 0 && process.argv[outFlagIdx + 1]) {
			fs.writeFileSync(process.argv[outFlagIdx + 1], JSON.stringify(report, null, 2) + '\n');
		}
		console.log(JSON.stringify(report, null, 2));
	} finally {
		await electronApp.close();
		fs.rmSync(benchLog, { force: true });
		fs.rmSync(userDataDir, { recursive: true, force: true });
	}
}

run().catch((err) => {
	console.error(err);
	process.exit(1);
});
