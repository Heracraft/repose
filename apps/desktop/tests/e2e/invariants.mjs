/**
 * Reusable Playwright invariant watchdog & telemetry collector for Repose Desktop.
 *
 * Attach to every Electron BrowserWindow / Page to enforce:
 * - Zero console.error / uncaught pageerror / CORS TypeError
 * - Zero unexpected requestfailed or HTTP 5xx responses
 * - Zero visible <img> elements returning text/html or settling with naturalWidth === 0
 * - Zero request storms (> 20 hits to any HTTP or IPC endpoint in a 2-second sliding window)
 * - Timing metrics + Electron / repose-desktopd RSS & FD telemetry
 */
import fs from 'node:fs';

const DEFAULT_STORM_WINDOW_MS = 2000;
const DEFAULT_STORM_MAX_HITS = 20;

function normalizeEndpointKey(method, rawUrl) {
	try {
		const u = new URL(rawUrl);
		return `${method.toUpperCase()} ${u.pathname}`;
	} catch {
		return `${method.toUpperCase()} ${String(rawUrl).split('?')[0]}`;
	}
}

function isImageEndpoint(rawUrl) {
	return /\/attachments\/[^/?#]+/.test(rawUrl) || /\/fs\/raw(?:\?|$)/.test(rawUrl);
}

function isCorsText(text) {
	const lower = String(text || '').toLowerCase();
	return (
		lower.includes('access-control-allow-origin') ||
		lower.includes('has been blocked by cors policy') ||
		lower.includes('failed to fetch') ||
		lower.includes('multiple values')
	);
}

export function attachInvariants(page, options = {}) {
	const stormWindowMs = options.stormWindowMs ?? DEFAULT_STORM_WINDOW_MS;
	const stormMaxHits = options.stormMaxHits ?? DEFAULT_STORM_MAX_HITS;
	const allowRequestFailedPatterns = options.allowRequestFailedPatterns ?? [
		// Intentional browser-side aborts during reload, route switch, or SSE reconnect
		/ERR_ABORTED/i
	];

	const violations = {
		consoleErrors: [],
		pageErrors: [],
		corsErrors: [],
		requestFailures: [],
		http5xx: [],
		htmlImages: [],
		requestStorms: []
	};

	const timings = {};
	const httpHitsByEndpoint = new Map(); // key -> number[] (timestamps)
	const httpTotalByEndpoint = new Map(); // key -> count
	const stormReported = new Set();

	const recordHttpHit = (key, ts) => {
		httpTotalByEndpoint.set(key, (httpTotalByEndpoint.get(key) || 0) + 1);
		let list = httpHitsByEndpoint.get(key);
		if (!list) {
			list = [];
			httpHitsByEndpoint.set(key, list);
		}
		list.push(ts);
		const cutoff = ts - stormWindowMs;
		while (list.length > 0 && list[0] < cutoff) {
			list.shift();
		}
		if (list.length > stormMaxHits && !stormReported.has(key)) {
			stormReported.add(key);
			violations.requestStorms.push({
				transport: 'http',
				endpoint: key,
				hitsInWindow: list.length,
				windowMs: stormWindowMs,
				ts
			});
		}
	};

	const onConsole = (msg) => {
		const type = msg.type();
		const text = msg.text();
		if (type === 'error') {
			violations.consoleErrors.push({ text, ts: Date.now() });
		}
		if ((type === 'error' || type === 'warning') && isCorsText(text)) {
			violations.corsErrors.push({ type, text, ts: Date.now() });
		}
	};

	const onPageError = (err) => {
		const text = err instanceof Error ? err.stack || err.message : String(err);
		violations.pageErrors.push({ text, ts: Date.now() });
		if (isCorsText(text)) {
			violations.corsErrors.push({ type: 'pageerror', text, ts: Date.now() });
		}
	};

	const onRequest = (req) => {
		const url = req.url();
		if (!url.startsWith('http://') && !url.startsWith('https://')) return;
		const key = normalizeEndpointKey(req.method(), url);
		recordHttpHit(key, Date.now());
	};

	const onRequestFailed = (req) => {
		const url = req.url();
		const failureText = req.failure()?.errorText || 'unknown';
		if (allowRequestFailedPatterns.some((re) => re.test(failureText))) {
			return;
		}
		violations.requestFailures.push({
			method: req.method(),
			url,
			errorText: failureText,
			ts: Date.now()
		});
		if (isCorsText(failureText)) {
			violations.corsErrors.push({ type: 'requestfailed', text: `${url}: ${failureText}`, ts: Date.now() });
		}
	};

	const onResponse = (res) => {
		const status = res.status();
		const url = res.url();
		const req = res.request();
		const resourceType = req.resourceType();
		if (status >= 500) {
			violations.http5xx.push({
				method: req.method(),
				url,
				status,
				ts: Date.now()
			});
		}
		if (status === 200 && (resourceType === 'image' || isImageEndpoint(url))) {
			const ct = (res.headers()['content-type'] || '').toLowerCase();
			if (ct.includes('text/html')) {
				violations.htmlImages.push({
					url,
					contentType: ct,
					resourceType,
					ts: Date.now()
				});
			}
		}
	};

	page.on('console', onConsole);
	page.on('pageerror', onPageError);
	page.on('request', onRequest);
	page.on('requestfailed', onRequestFailed);
	page.on('response', onResponse);

	function detach() {
		page.off('console', onConsole);
		page.off('pageerror', onPageError);
		page.off('request', onRequest);
		page.off('requestfailed', onRequestFailed);
		page.off('response', onResponse);
	}

	async function checkIpcStorms(electronApp) {
		if (!electronApp) return { counts: {}, storms: [] };
		let snap = null;
		try {
			snap = await electronApp.evaluate(() => {
				const m = globalThis.__reposeE2eMetrics;
				if (!m) return null;
				return {
					counts: { ...m.counts },
					events: m.events.slice(),
					daemonPid: m.daemonPid || 0
				};
			});
		} catch {
			return { counts: {}, storms: [], daemonPid: 0 };
		}
		if (!snap) return { counts: {}, storms: [], daemonPid: 0 };

		const byEndpoint = new Map();
		for (const ev of snap.events) {
			const key = `${ev.method} ${ev.path}`;
			let arr = byEndpoint.get(key);
			if (!arr) {
				arr = [];
				byEndpoint.set(key, arr);
			}
			arr.push(ev.ts);
		}
		const detected = [];
		for (const [key, timestamps] of byEndpoint.entries()) {
			timestamps.sort((a, b) => a - b);
			let left = 0;
			let maxInWindow = 0;
			for (let right = 0; right < timestamps.length; right += 1) {
				while (timestamps[right] - timestamps[left] > stormWindowMs) {
					left += 1;
				}
				const count = right - left + 1;
				if (count > maxInWindow) maxInWindow = count;
			}
			if (maxInWindow > stormMaxHits) {
				const stormKey = `ipc:${key}`;
				const entry = {
					transport: 'ipc',
					endpoint: key,
					hitsInWindow: maxInWindow,
					windowMs: stormWindowMs
				};
				detected.push(entry);
				if (!stormReported.has(stormKey)) {
					stormReported.add(stormKey);
					violations.requestStorms.push(entry);
				}
			}
		}
		return { counts: snap.counts, storms: detected, daemonPid: snap.daemonPid };
	}

	async function assertVisibleImagesHealthy(targetPage = page, { timeoutMs = 8000 } = {}) {
		const deadline = Date.now() + timeoutMs;
		let lastBroken = [];
		while (Date.now() < deadline) {
			const result = await targetPage.evaluate(() => {
				const imgs = Array.from(document.querySelectorAll('img'));
				const visible = [];
				const broken = [];
				const pending = [];
				for (const img of imgs) {
					const rect = img.getBoundingClientRect();
					const style = window.getComputedStyle(img);
					if (
						rect.width === 0 ||
						rect.height === 0 ||
						style.display === 'none' ||
						style.visibility === 'hidden' ||
						img.hidden
					) {
						continue;
					}
					const src = img.currentSrc || img.getAttribute('src') || '';
					const info = {
						src: src.slice(0, 140),
						alt: img.alt || '',
						className: img.className || '',
						complete: img.complete,
						naturalWidth: img.naturalWidth,
						naturalHeight: img.naturalHeight
					};
					visible.push(info);
					if (img.classList.contains('ws-md-img--pending') || !img.complete) {
						pending.push(info);
					} else if (img.naturalWidth === 0 || img.classList.contains('ws-md-img--broken')) {
						broken.push(info);
					}
				}
				return { visible, broken, pending };
			});

			if (result.pending.length === 0 && result.broken.length === 0) {
				return result.visible;
			}
			lastBroken = result.broken.length > 0 ? result.broken : result.pending;
			await new Promise((r) => setTimeout(r, 120));
		}
		throw new Error(
			`Visible <img> invariant failed (naturalWidth === 0 or stuck pending): ${JSON.stringify(lastBroken, null, 2)}`
		);
	}

	function recordMetric(name, valueMs) {
		timings[name] = Number(Number(valueMs).toFixed(2));
	}

	function getSummary() {
		const httpCounts = {};
		for (const [k, v] of httpTotalByEndpoint.entries()) {
			httpCounts[k] = v;
		}
		return {
			violations: structuredClone(violations),
			timings: { ...timings },
			httpCounts
		};
	}

	function hasViolations() {
		return (
			violations.consoleErrors.length > 0 ||
			violations.pageErrors.length > 0 ||
			violations.corsErrors.length > 0 ||
			violations.requestFailures.length > 0 ||
			violations.http5xx.length > 0 ||
			violations.htmlImages.length > 0 ||
			violations.requestStorms.length > 0
		);
	}

	async function assertClean(label = 'invariants', electronApp = null) {
		if (electronApp) {
			await checkIpcStorms(electronApp);
		}
		if (!hasViolations()) return;
		const lines = [`Invariant violation during "${label}":`];
		for (const [category, items] of Object.entries(violations)) {
			if (items.length > 0) {
				lines.push(`  - ${category} (${items.length}): ${JSON.stringify(items.slice(0, 5))}`);
			}
		}
		throw new Error(lines.join('\n'));
	}

	function clearViolations() {
		for (const arr of Object.values(violations)) {
			arr.length = 0;
		}
		stormReported.clear();
	}

	return {
		violations,
		timings,
		recordMetric,
		checkIpcStorms,
		assertVisibleImagesHealthy,
		assertClean,
		hasViolations,
		clearViolations,
		getSummary,
		detach
	};
}

// ---------- Process RSS & File Descriptor Telemetry ----------

export function readProcPidStats(pid) {
	if (!Number.isInteger(pid) || pid <= 0) return null;
	try {
		const statusText = fs.readFileSync(`/proc/${pid}/status`, 'utf8');
		const rssMatch = statusText.match(/^VmRSS:\s+(\d+)\s+kB/m);
		const nameMatch = statusText.match(/^Name:\s+(.+)/m);
		const ppidMatch = statusText.match(/^PPid:\s+(\d+)/m);
		let fdCount = 0;
		try {
			fdCount = fs.readdirSync(`/proc/${pid}/fd`).length;
		} catch {
			// Ignore permission errors.
		}
		const rssKb = rssMatch ? Number(rssMatch[1]) : 0;
		return {
			pid,
			ppid: ppidMatch ? Number(ppidMatch[1]) : 0,
			name: nameMatch ? nameMatch[1].trim() : '',
			rssMb: Number((rssKb / 1024).toFixed(2)),
			fdCount
		};
	} catch {
		return null;
	}
}

export async function sampleProcessMetrics(electronApp, explicitDaemonPid = 0) {
	const mainPid = electronApp?.process?.()?.pid || 0;
	let appMetrics = [];
	let mainMem = null;
	let daemonPid = explicitDaemonPid;

	if (electronApp) {
		try {
			const snap = await electronApp.evaluate(({ app }) => ({
				metrics: app.getAppMetrics().map((m) => ({
					pid: m.pid,
					type: m.type,
					workingSetSizeKb: m.memory?.workingSetSize || 0,
					privateBytesKb: m.memory?.privateBytes || 0
				})),
				memoryUsage: process.memoryUsage(),
				daemonPid: globalThis.__reposeE2eMetrics?.daemonPid || 0
			}));
			appMetrics = snap.metrics;
			mainMem = snap.memoryUsage;
			if (!daemonPid && snap.daemonPid) daemonPid = snap.daemonPid;
		} catch {
			// App may be closing.
		}
	}

	const electronRssKb = appMetrics.reduce((sum, m) => sum + (m.workingSetSizeKb || 0), 0);
	const mainProc = readProcPidStats(mainPid);
	const daemonProc = readProcPidStats(daemonPid);

	return {
		ts: new Date().toISOString(),
		mainPid,
		daemonPid,
		electronTotalRssMb: Number((electronRssKb / 1024).toFixed(2)),
		mainRssMb: mainProc?.rssMb ?? Number(((mainMem?.rss || 0) / (1024 * 1024)).toFixed(2)),
		mainHeapUsedMb: Number(((mainMem?.heapUsed || 0) / (1024 * 1024)).toFixed(2)),
		mainFdCount: mainProc?.fdCount ?? 0,
		daemonRssMb: daemonProc?.rssMb ?? 0,
		daemonFdCount: daemonProc?.fdCount ?? 0,
		processCount: appMetrics.length
	};
}
