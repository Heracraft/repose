/**
 * Reusable Perceptual UX Feel Telemetry & Live Friction Scanner for Repose Desktop.
 *
 * Works identically with Playwright `_electron.launch` pages AND `chromium.connectOverCDP` pages,
 * installing zero production code changes.
 *
 * Capabilities:
 * 1. Layout Shift (CLS) & Unexpected Scroll-Jump Monitor (`attachFeelTelemetry`)
 * 2. Temporal Flash Detector for broken/flickering `<img>` elements (`TRANSIENT_BROKEN_FLASH`)
 * 3. Interaction Filmstrip + Click-to-Visual-Change Tracer (`traceAction`)
 * 4. Live DOM UX Clutter, Ergonomics & WCAG AA Contrast Scanner (`scanUxFriction`)
 */
import fs from 'node:fs';
import path from 'node:path';

function slugify(label) {
	return (
		String(label || 'action')
			.toLowerCase()
			.replace(/[^a-z0-9]+/g, '-')
			.replace(/^-+|-+$/g, '')
			.slice(0, 64) || 'action'
	);
}

/**
 * Self-contained in-page observer installer.
 * Executed via both `page.addInitScript` (survives reloads) and `page.evaluate`
 * (works immediately on already-loaded CDP pages). Idempotent per document.
 */
function installInPageFeelObservers() {
	if (window.__reposeFeelTelemetryInstalled) return;
	window.__reposeFeelTelemetryInstalled = true;

	const state = {
		installedAt: Date.now(),
		clsTotal: 0,
		clsSpikes: [],
		scrollJumps: [],
		transientBrokenFlashes: []
	};
	window.__reposeFeelTelemetry = state;

	const describeNode = (node) => {
		if (!node || !(node instanceof Element)) return String(node?.nodeName || 'unknown');
		const tag = node.tagName.toLowerCase();
		const id = node.id ? `#${node.id}` : '';
		const cls =
			typeof node.className === 'string' && node.className.trim()
				? `.${node.className.trim().split(/\s+/).slice(0, 3).join('.')}`
				: '';
		const aria = node.getAttribute('aria-label');
		return `${tag}${id}${cls}${aria ? `[aria-label="${aria.slice(0, 40)}"]` : ''}`;
	};

	// 1. Cumulative Layout Shift (CLS) observer
	if (typeof PerformanceObserver !== 'undefined') {
		try {
			const po = new PerformanceObserver((list) => {
				for (const entry of list.getEntries()) {
					if (entry.hadRecentInput) continue;
					const val = Number(entry.value || 0);
					if (!(val > 0)) continue;
					state.clsTotal = Number((state.clsTotal + val).toFixed(5));
					if (val >= 0.02) {
						const sources = Array.isArray(entry.sources)
							? entry.sources.slice(0, 4).map((s) => describeNode(s.node))
							: [];
						state.clsSpikes.push({
							code: 'CLS_SPIKE',
							ts: Date.now(),
							startTimeMs: Math.round(entry.startTime || 0),
							value: Number(val.toFixed(4)),
							cumulative: state.clsTotal,
							sources
						});
					}
				}
			});
			po.observe({ type: 'layout-shift', buffered: true });
		} catch {
			// Layout shift entries unavailable in this runtime.
		}
	}

	// 2. Unexpected Scroll-Jump Monitor on chat/canvas containers
	let lastUserScrollIntentPerf = -1e9;
	const markUserScrollIntent = (ev) => {
		if (ev.type === 'pointermove' && !(ev.buttons > 0)) return;
		lastUserScrollIntentPerf = performance.now();
	};
	for (const evtName of ['wheel', 'touchstart', 'touchmove', 'pointerdown', 'pointermove', 'keydown']) {
		window.addEventListener(evtName, markUserScrollIntent, { capture: true, passive: true });
	}

	const scrollTrack = new WeakMap();
	const WATCHED_SCROLL_SELECTORS =
		'.ws-canvas, .thread-scroll, .timeline-scroll, [data-scroll-container], .ws-canvas-slot .ws-scroll';

	const isWatchedScrollContainer = (el) => {
		if (!el || !(el instanceof Element)) return false;
		if (el.matches(WATCHED_SCROLL_SELECTORS)) return true;
		const cs = window.getComputedStyle(el);
		const oy = cs.overflowY;
		if (oy !== 'auto' && oy !== 'scroll') return false;
		if (el.scrollHeight <= el.clientHeight + 24) return false;
		const rect = el.getBoundingClientRect();
		// Watch large primary scrollable panes (>= 240px wide, >= 200px tall), excluding left rail
		if (rect.width < 240 || rect.height < 200) return false;
		if (el.closest('.left-rail, .ws-rail, nav')) return false;
		return true;
	};

	const snapshotScrollable = (el) => {
		if (!isWatchedScrollContainer(el)) return;
		const nowPerf = performance.now();
		const prev = scrollTrack.get(el);
		const curTop = el.scrollTop;
		const curHeight = el.scrollHeight;
		const curClient = el.clientHeight;
		if (!prev) {
			scrollTrack.set(el, {
				scrollTop: curTop,
				scrollHeight: curHeight,
				clientHeight: curClient,
				mountedAtPerf: nowPerf
			});
			return;
		}
		const distFromBottomBefore = prev.scrollHeight - (prev.scrollTop + prev.clientHeight);
		const deltaPx = curTop - prev.scrollTop;
		const msSinceUserInput = nowPerf - lastUserScrollIntentPerf;
		const containerAgeMs = nowPerf - prev.mountedAtPerf;

		if (
			containerAgeMs >= 250 &&
			distFromBottomBefore > 120 &&
			Math.abs(deltaPx) >= 24 &&
			msSinceUserInput > 250
		) {
			state.scrollJumps.push({
				code: 'UNEXPECTED_SCROLL_JUMP',
				ts: Date.now(),
				container: describeNode(el),
				prevScrollTop: Math.round(prev.scrollTop),
				nextScrollTop: Math.round(curTop),
				deltaPx: Math.round(deltaPx),
				distFromBottomBefore: Math.round(distFromBottomBefore),
				msSinceUserInput: Math.round(msSinceUserInput)
			});
		}

		prev.scrollTop = curTop;
		prev.scrollHeight = curHeight;
		prev.clientHeight = curClient;
	};

	document.addEventListener(
		'scroll',
		(ev) => {
			const target = ev.target === document ? document.scrollingElement : ev.target;
			if (target instanceof Element) {
				snapshotScrollable(target);
			}
		},
		{ capture: true, passive: true }
	);

	// Seed baseline scroll states for mounted chat containers periodically so first jump is never missed
	const seedScrollContainers = () => {
		for (const el of document.querySelectorAll(WATCHED_SCROLL_SELECTORS)) {
			if (!scrollTrack.has(el) && isWatchedScrollContainer(el)) {
				scrollTrack.set(el, {
					scrollTop: el.scrollTop,
					scrollHeight: el.scrollHeight,
					clientHeight: el.clientHeight,
					mountedAtPerf: performance.now()
				});
			}
		}
	};
	seedScrollContainers();

	// 3. Temporal Flash Detector for broken <img> elements (even if they heal 200ms later)
	const flashDedupe = new WeakMap();
	const recordImgFlash = (img, reason) => {
		if (!(img instanceof HTMLImageElement)) return;
		const src = img.currentSrc || img.getAttribute('src') || '';
		const now = Date.now();
		const last = flashDedupe.get(img);
		if (last && last.reason === reason && last.src === src && now - last.ts < 150) {
			return;
		}
		flashDedupe.set(img, { reason, src, ts: now });
		const rect = img.getBoundingClientRect();
		state.transientBrokenFlashes.push({
			code: 'TRANSIENT_BROKEN_FLASH',
			ts: now,
			reason,
			src: src.slice(0, 160),
			alt: (img.alt || '').slice(0, 80),
			selector: describeNode(img),
			width: Math.round(rect.width),
			height: Math.round(rect.height)
		});
	};

	const inspectImgNode = (img) => {
		if (!(img instanceof HTMLImageElement)) return;
		const src = img.getAttribute('src') || '';
		if (img.classList.contains('ws-md-img--broken')) {
			recordImgFlash(img, 'broken-class');
			return;
		}
		if (src && !img.classList.contains('ws-md-img--pending') && img.complete && img.naturalWidth === 0) {
			const cs = window.getComputedStyle(img);
			if (cs.display !== 'none' && cs.visibility !== 'hidden' && !img.hidden) {
				recordImgFlash(img, 'complete-zero-natural-width');
			}
		}
	};

	document.addEventListener(
		'error',
		(ev) => {
			if (ev.target instanceof HTMLImageElement) {
				recordImgFlash(ev.target, 'img-error-event');
			}
		},
		true
	);

	const mo = new MutationObserver((mutations) => {
		let shouldSeedScroll = false;
		for (const m of mutations) {
			if (m.type === 'childList') {
				shouldSeedScroll = true;
				for (const node of m.addedNodes) {
					if (node instanceof HTMLImageElement) {
						inspectImgNode(node);
					} else if (node instanceof Element) {
						for (const img of node.querySelectorAll('img')) {
							inspectImgNode(img);
						}
					}
				}
			} else if (m.type === 'attributes' && m.target instanceof HTMLImageElement) {
				inspectImgNode(m.target);
			}
		}
		if (shouldSeedScroll) seedScrollContainers();
	});

	if (document.documentElement) {
		mo.observe(document.documentElement, {
			subtree: true,
			childList: true,
			attributes: true,
			attributeFilter: ['src', 'class']
		});
	}
}

/**
 * Attach perceptual feel telemetry observers to a Playwright Page (Electron or CDP).
 * Installs observers immediately AND via `addInitScript` so they survive reloads.
 */
export async function attachFeelTelemetry(page) {
	await page.addInitScript(installInPageFeelObservers);
	try {
		await page.evaluate(installInPageFeelObservers);
	} catch {
		// Page may still be navigating; `load` handler + addInitScript will install it.
	}

	const onLoad = () => {
		page.evaluate(installInPageFeelObservers).catch(() => {});
	};
	page.on('load', onLoad);

	const traces = [];
	const scans = [];
	const archivedInPage = {
		clsTotal: 0,
		clsSpikes: [],
		scrollJumps: [],
		transientBrokenFlashes: []
	};

	// Snapshot in-page counters before a navigation wipes window state
	const onFrameNavigated = async (frame) => {
		if (frame !== page.mainFrame()) return;
		try {
			await page.evaluate(installInPageFeelObservers);
		} catch {
			// Ignore mid-navigation races.
		}
	};
	page.on('framenavigated', onFrameNavigated);

	async function readInPageState() {
		try {
			const snap = await page.evaluate(() => {
				const s = window.__reposeFeelTelemetry;
				if (!s) return null;
				return {
					clsTotal: s.clsTotal,
					clsSpikes: s.clsSpikes.slice(),
					scrollJumps: s.scrollJumps.slice(),
					transientBrokenFlashes: s.transientBrokenFlashes.slice()
				};
			});
			if (snap) return snap;
		} catch {
			// Page may be closed or navigating.
		}
		return {
			clsTotal: 0,
			clsSpikes: [],
			scrollJumps: [],
			transientBrokenFlashes: []
		};
	}

	async function flushBeforeReload() {
		const snap = await readInPageState();
		archivedInPage.clsTotal = Number((archivedInPage.clsTotal + snap.clsTotal).toFixed(5));
		archivedInPage.clsSpikes.push(...snap.clsSpikes);
		archivedInPage.scrollJumps.push(...snap.scrollJumps);
		archivedInPage.transientBrokenFlashes.push(...snap.transientBrokenFlashes);
	}

	async function getSummary() {
		const current = await readInPageState();
		const clsTotal = Number((archivedInPage.clsTotal + current.clsTotal).toFixed(5));
		const clsSpikes = [...archivedInPage.clsSpikes, ...current.clsSpikes];
		const scrollJumps = [...archivedInPage.scrollJumps, ...current.scrollJumps];
		const transientBrokenFlashes = [
			...archivedInPage.transientBrokenFlashes,
			...current.transientBrokenFlashes
		];

		const findings = [];
		for (const spike of clsSpikes) {
			findings.push({
				severity: spike.value >= 0.1 ? 'P1' : 'P2',
				code: 'CLS_SPIKE',
				source: 'feel-observer',
				detail: `Layout shift spike ${spike.value} (cumulative ${spike.cumulative}) at ${spike.startTimeMs}ms`,
				meta: spike
			});
		}
		for (const jump of scrollJumps) {
			findings.push({
				severity: 'P1',
				code: 'UNEXPECTED_SCROLL_JUMP',
				source: 'feel-observer',
				detail: `Scroll container ${jump.container} jumped ${jump.deltaPx}px while user was ${jump.distFromBottomBefore}px above bottom (${jump.msSinceUserInput}ms after user input)`,
				meta: jump
			});
		}
		for (const flash of transientBrokenFlashes) {
			findings.push({
				severity: 'P1',
				code: 'TRANSIENT_BROKEN_FLASH',
				source: 'feel-observer',
				detail: `Image flashed broken (${flash.reason}): ${flash.alt || flash.src || flash.selector}`,
				meta: flash
			});
		}
		for (const tr of traces) {
			for (const flag of tr.flags || []) {
				findings.push({
					severity: flag === 'SILENT_EATEN_INPUT' ? 'P1' : 'P2',
					code: flag,
					source: `trace:${tr.label}`,
					detail:
						flag === 'SILENT_EATEN_INPUT'
							? `Action "${tr.label}" produced zero DOM mutation, focus move, scroll change, network request, or alert within ${tr.silentThresholdMs}ms`
							: `Action "${tr.label}" first visual change took ${tr.firstVisualChangeMs ?? 'none'}ms (threshold ${tr.deadThresholdMs}ms)`,
					meta: {
						label: tr.label,
						firstVisualChangeMs: tr.firstVisualChangeMs,
						firstChangeKind: tr.firstChangeKind,
						networkRequests: tr.networkRequests,
						frames: tr.frames
					}
				});
			}
		}
		for (const sc of scans) {
			for (const f of sc.findings || []) {
				findings.push({
					severity: f.severity,
					code: f.code,
					source: `scan:${sc.label}`,
					detail: f.detail,
					meta: f.meta
				});
			}
		}

		return {
			clsTotal,
			clsSpikes,
			scrollJumps,
			transientBrokenFlashes,
			traces: traces.slice(),
			scans: scans.slice(),
			findings
		};
	}

	function detach() {
		page.off('load', onLoad);
		page.off('framenavigated', onFrameNavigated);
	}

	return {
		traces,
		scans,
		flushBeforeReload,
		readInPageState,
		getSummary,
		traceAction: (label, actionFn, options = {}) =>
			traceAction(page, label, actionFn, { ...options, _collector: traces }),
		scanUxFriction: (label, options = {}) =>
			scanUxFriction(page, label, { ...options, _collector: scans }),
		detach
	};
}

/**
 * Interaction Filmstrip + Click-to-Visual-Change Tracer.
 *
 * Captures 1x `before` screenshot, installs an in-page DOM/style/focus/scroll probe,
 * runs `actionFn()`, measures exact `firstVisualChangeMs` on `requestAnimationFrame`,
 * captures 1x filmstrip frames at t=100ms, t=400ms, t=1200ms (skipping trailing shot
 * if settled early), and flags `DEAD_CONTROL` or `SILENT_EATEN_INPUT`.
 */
export async function traceAction(page, label, actionFn, options = {}) {
	const {
		outDir = null,
		deadThresholdMs = 120,
		silentThresholdMs = 300,
		_collector = null
	} = options;

	const slug = slugify(label);
	const filmstripDir = outDir ? path.join(outDir, 'filmstrips', slug) : null;
	if (filmstripDir) {
		fs.mkdirSync(filmstripDir, { recursive: true });
	}

	const frames = [];
	if (filmstripDir) {
		const beforePath = path.join(filmstripDir, 't0-before.png');
		await page.screenshot({ path: beforePath });
		frames.push({ name: 't0-before', targetMs: 0, actualMs: 0, path: beforePath });
	}

	const probeId = `probe_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`;

	// Track HTTP network calls initiated during the action window
	let networkRequests = 0;
	let firstNetworkMs = null;
	let actionStartNodeMs = performance.now();
	const onReq = (req) => {
		const u = req.url();
		if (!u.startsWith('http://') && !u.startsWith('https://')) return;
		networkRequests += 1;
		if (firstNetworkMs === null) {
			firstNetworkMs = Number((performance.now() - actionStartNodeMs).toFixed(1));
		}
	};
	page.on('request', onReq);

	// Install in-page visual-change probe
	await page.evaluate(
		({ id, maxWatchMs }) => {
			const startPerf = performance.now();
			const snapAlerts = () =>
				Array.from(
					document.querySelectorAll('[role="alert"], [role="status"], .hk-banner, .ws-toast, .toast')
				)
					.filter((el) => {
						const r = el.getBoundingClientRect();
						return r.width > 0 && r.height > 0;
					})
					.map((el) => (el.textContent || '').trim().slice(0, 120))
					.filter(Boolean);

			const captureStyleSignature = () => {
				const parts = [];
				const active = document.activeElement;
				parts.push(active ? `${active.tagName}:${active.getAttribute('aria-label') || active.className || ''}` : 'none');
				for (const el of document.querySelectorAll(
					'[role="switch"], [role="tab"], [role="dialog"], [aria-expanded], [aria-checked], [aria-pressed], .ws-palette, .mi-root'
				)) {
					const r = el.getBoundingClientRect();
					if (r.width === 0 && r.height === 0) continue;
					const cs = window.getComputedStyle(el);
					parts.push(
						`${el.tagName}|${el.getAttribute('aria-checked')}|${el.getAttribute('aria-expanded')}|${el.getAttribute('aria-selected')}|${cs.backgroundColor}|${cs.opacity}|${cs.transform}`
					);
				}
				return parts.join(';');
			};

			const baselineAlerts = snapAlerts();
			const baselineStyleSig = captureStyleSignature();

			const probe = {
				startPerf,
				firstVisualChangeMs: null,
				firstChangeKind: null,
				lastChangeMs: null,
				mutationCount: 0,
				focusChanged: false,
				scrollChanged: false,
				styleChanged: false,
				inputChanged: false,
				baselineAlerts,
				paused: false,
				stopped: false,
				rafId: 0,
				cleanup: null
			};

			const markChange = (kind) => {
				if (probe.stopped || probe.paused) return;
				const now = performance.now();
				probe.lastChangeMs = Number((now - startPerf).toFixed(1));
				if (probe.firstVisualChangeMs === null) {
					// Wait for the painted rAF tick to measure true perceptual change latency
					probe.firstChangeKind = kind;
					probe.firstVisualChangeMs = Number((now - startPerf).toFixed(1));
					requestAnimationFrame(() => {
						if (probe.firstVisualChangeMs !== null) {
							probe.firstVisualChangeMs = Number((performance.now() - startPerf).toFixed(1));
						}
					});
				}
			};

			const isNonVisualHeadMutation = (m) => {
				if (m.target instanceof Element && /^(STYLE|LINK|META|SCRIPT|HEAD)$/.test(m.target.tagName)) {
					return true;
				}
				if (m.type === 'childList') {
					const nodes = [...Array.from(m.addedNodes), ...Array.from(m.removedNodes)];
					if (
						nodes.length > 0 &&
						nodes.every((n) => n instanceof Element && /^(STYLE|LINK|META|SCRIPT)$/.test(n.tagName))
					) {
						return true;
					}
				}
				return false;
			};

			const mo = new MutationObserver((records) => {
				if (probe.stopped || probe.paused) return;
				const visualRecords = records.filter((r) => !isNonVisualHeadMutation(r));
				if (visualRecords.length === 0) return;
				probe.mutationCount += visualRecords.length;
				markChange('dom-mutation');
			});
			const observeTarget = document.body || document.documentElement;
			if (observeTarget) {
				mo.observe(observeTarget, {
					childList: true,
					subtree: true,
					attributes: true,
					characterData: true
				});
			}

			const onFocus = () => {
				if (probe.paused) return;
				probe.focusChanged = true;
				markChange('focus');
			};
			const onScroll = () => {
				if (probe.paused) return;
				probe.scrollChanged = true;
				markChange('scroll');
			};
			const onInput = () => {
				if (probe.paused) return;
				probe.inputChanged = true;
				markChange('input');
			};

			document.addEventListener('focusin', onFocus, true);
			document.addEventListener('focusout', onFocus, true);
			document.addEventListener('scroll', onScroll, { capture: true, passive: true });
			document.addEventListener('input', onInput, true);

			const tick = () => {
				if (probe.stopped) return;
				if (!probe.paused && !probe.styleChanged && captureStyleSignature() !== baselineStyleSig) {
					probe.styleChanged = true;
					markChange('style-change');
				}
				if (performance.now() - startPerf < maxWatchMs) {
					probe.rafId = requestAnimationFrame(tick);
				}
			};
			probe.rafId = requestAnimationFrame(tick);

			probe.cleanup = () => {
				probe.stopped = true;
				cancelAnimationFrame(probe.rafId);
				mo.disconnect();
				document.removeEventListener('focusin', onFocus, true);
				document.removeEventListener('focusout', onFocus, true);
				document.removeEventListener('scroll', onScroll, true);
				document.removeEventListener('input', onInput, true);
				const finalAlerts = snapAlerts();
				const newAlerts = finalAlerts.filter((a) => !baselineAlerts.includes(a));
				return {
					firstVisualChangeMs: probe.firstVisualChangeMs,
					firstChangeKind: probe.firstChangeKind,
					settledAtMs: probe.lastChangeMs,
					mutationCount: probe.mutationCount,
					focusChanged: probe.focusChanged,
					scrollChanged: probe.scrollChanged,
					styleChanged: probe.styleChanged,
					inputChanged: probe.inputChanged,
					visibleAlerts: finalAlerts,
					newAlerts
				};
			};

			window.__reposeTraceProbes = window.__reposeTraceProbes || {};
			window.__reposeTraceProbes[id] = probe;
		},
		{ id: probeId, maxWatchMs: Math.max(silentThresholdMs + 300, 1400) }
	);

	actionStartNodeMs = performance.now();
	let actionError = null;
	try {
		await actionFn();
	} catch (err) {
		actionError = err instanceof Error ? err.message : String(err);
	}
	const actionDurationMs = Number((performance.now() - actionStartNodeMs).toFixed(1));

	// Helper to sleep until target ms from actionStartNodeMs
	const waitUntilMs = async (targetMs) => {
		const remain = targetMs - (performance.now() - actionStartNodeMs);
		if (remain > 4) {
			await new Promise((r) => setTimeout(r, Math.ceil(remain)));
		}
	};

	const readProbeStatus = async () => {
		try {
			return await page.evaluate((id) => {
				const p = window.__reposeTraceProbes?.[id];
				if (!p) return null;
				return {
					firstVisualChangeMs: p.firstVisualChangeMs,
					lastChangeMs: p.lastChangeMs,
					mutationCount: p.mutationCount
				};
			}, probeId);
		} catch {
			return null;
		}
	};

	const captureFilmstripFrame = async (name, targetMs) => {
		if (!filmstripDir) return;
		const actualMs = Math.round(performance.now() - actionStartNodeMs);
		const filePath = path.join(filmstripDir, `${name}.png`);
		await page
			.evaluate((id) => {
				if (window.__reposeTraceProbes?.[id]) window.__reposeTraceProbes[id].paused = true;
			}, probeId)
			.catch(() => {});
		try {
			await page.screenshot({ path: filePath });
		} finally {
			await page
				.evaluate((id) => {
					if (window.__reposeTraceProbes?.[id]) window.__reposeTraceProbes[id].paused = false;
				}, probeId)
				.catch(() => {});
		}
		frames.push({ name, targetMs, actualMs, path: filePath });
	};

	// Capture t=100ms frame
	await waitUntilMs(100);
	await captureFilmstripFrame('t100ms', 100);

	// Capture t=400ms frame (always past silentThresholdMs=300ms)
	await waitUntilMs(Math.max(400, silentThresholdMs + 40));
	const statusAt400 = await readProbeStatus();
	await captureFilmstripFrame('t400ms', 400);

	// Capture t=1200ms frame unless UI settled cleanly well before 350ms
	const settledEarly =
		statusAt400 &&
		((statusAt400.lastChangeMs !== null && statusAt400.lastChangeMs < 260) ||
			(statusAt400.firstVisualChangeMs === null && networkRequests === 0));

	if (!settledEarly) {
		await waitUntilMs(1200);
		await captureFilmstripFrame('t1200ms', 1200);
	} else {
		frames.push({ name: 't1200ms', targetMs: 1200, actualMs: null, skipped: true, reason: 'settled_early' });
	}

	page.off('request', onReq);

	const probeResult = await page
		.evaluate((id) => {
			const p = window.__reposeTraceProbes?.[id];
			if (!p) return null;
			const res = p.cleanup();
			delete window.__reposeTraceProbes[id];
			return res;
		}, probeId)
		.catch(() => null);

	const firstVisualChangeMs = probeResult?.firstVisualChangeMs ?? null;
	const newAlerts = probeResult?.newAlerts || [];
	const hasAnySignal =
		firstVisualChangeMs !== null ||
		Boolean(probeResult?.focusChanged) ||
		Boolean(probeResult?.scrollChanged) ||
		Boolean(probeResult?.styleChanged) ||
		Boolean(probeResult?.inputChanged) ||
		networkRequests > 0 ||
		newAlerts.length > 0;

	const flags = [];
	if (!hasAnySignal) {
		flags.push('SILENT_EATEN_INPUT');
	} else if (firstVisualChangeMs === null || firstVisualChangeMs > deadThresholdMs) {
		flags.push('DEAD_CONTROL');
	}

	const record = {
		label,
		slug,
		deadThresholdMs,
		silentThresholdMs,
		actionDurationMs,
		firstVisualChangeMs,
		firstChangeKind: probeResult?.firstChangeKind ?? null,
		settledAtMs: probeResult?.settledAtMs ?? null,
		mutationCount: probeResult?.mutationCount ?? 0,
		focusChanged: Boolean(probeResult?.focusChanged),
		scrollChanged: Boolean(probeResult?.scrollChanged),
		styleChanged: Boolean(probeResult?.styleChanged),
		inputChanged: Boolean(probeResult?.inputChanged),
		networkRequests,
		firstNetworkMs,
		newAlerts,
		flags,
		...(actionError ? { actionError } : {}),
		frames
	};

	if (Array.isArray(_collector)) {
		_collector.push(record);
	}
	return record;
}

/**
 * Live DOM UX Clutter, Ergonomics & WCAG AA Contrast Scanner.
 *
 * Detects:
 * - HORIZONTAL_OVERFLOW
 * - CRUSHED_MAIN_CANVAS (< 340px remaining chat/main pane width with sidebar/inspector open)
 * - INTERACTIVE_OVERLAP (accidental bounding-rect overlap > 12px^2 on visible controls)
 * - DUPLICATE_INFO (identical :PORT tokens or duplicate section headings across right-inspector sections)
 * - SEVERE_TRUNCATION (visible labels/headings/titles cut off to < 12 chars)
 * - UNLABELED_CONTROL (visible interactive controls missing accessible name)
 * - LOW_CONTRAST (effective WCAG 2.1 contrast ratio < 4.5:1 on visible buttons/switches/tags)
 * - BLANK_VIEW (empty or collapsed root view)
 */
export async function scanUxFriction(page, label = 'scan', options = {}) {
	const {
		minCanvasWidthPx = 340,
		minContrastRatio = 4.5,
		overlapAreaThresholdPx2 = 12,
		_collector = null
	} = options;

	const raw = await page.evaluate(
		({ minCanvasW, minContrast, overlapThreshold }) => {
			const vw = window.innerWidth;
			const vh = window.innerHeight;
			const theme = document.documentElement.dataset.theme || 'dark';
			const findings = [];

			const describe = (el) => {
				if (!el || !(el instanceof Element)) return 'unknown';
				const tag = el.tagName.toLowerCase();
				const id = el.id ? `#${el.id}` : '';
				const cls =
					typeof el.className === 'string' && el.className.trim()
						? `.${el.className.trim().split(/\s+/).slice(0, 3).join('.')}`
						: '';
				const aria = el.getAttribute('aria-label');
				return `${tag}${id}${cls}${aria ? `[aria-label="${aria.slice(0, 40)}"]` : ''}`;
			};

			const isElementVisible = (el) => {
				if (!el || !(el instanceof Element)) return false;
				const cs = window.getComputedStyle(el);
				if (cs.display === 'none' || cs.visibility === 'hidden' || Number.parseFloat(cs.opacity) <= 0.02) {
					return false;
				}
				const rect = el.getBoundingClientRect();
				if (rect.width < 1 || rect.height < 1) return false;
				if (rect.right <= 0 || rect.bottom <= 0 || rect.left >= vw || rect.top >= vh) return false;
				return true;
			};

			// Compute visible rect intersected with viewport and clipping ancestors
			const getClippedVisibleRect = (el) => {
				const r = el.getBoundingClientRect();
				let left = Math.max(0, r.left);
				let top = Math.max(0, r.top);
				let right = Math.min(vw, r.right);
				let bottom = Math.min(vh, r.bottom);
				let cur = el.parentElement;
				while (cur && cur !== document.documentElement) {
					const cs = window.getComputedStyle(cur);
					if (
						cs.overflow === 'hidden' ||
						cs.overflow === 'clip' ||
						cs.overflow === 'auto' ||
						cs.overflow === 'scroll' ||
						cs.overflowX === 'hidden' ||
						cs.overflowY === 'hidden'
					) {
						const pr = cur.getBoundingClientRect();
						left = Math.max(left, pr.left);
						top = Math.max(top, pr.top);
						right = Math.min(right, pr.right);
						bottom = Math.min(bottom, pr.bottom);
					}
					cur = cur.parentElement;
				}
				const width = Math.max(0, right - left);
				const height = Math.max(0, bottom - top);
				return { left, top, right, bottom, width, height };
			};

			// 1. Blank-screen detector
			const rootEl = document.querySelector('.ws-shell') || document.body;
			const visibleText = (rootEl?.innerText || '').trim();
			let visibleElCount = 0;
			for (const el of Array.from(rootEl?.querySelectorAll('*') || []).slice(0, 400)) {
				const r = el.getBoundingClientRect();
				if (r.width >= 4 && r.height >= 4) visibleElCount += 1;
				if (visibleElCount >= 12) break;
			}
			if (visibleText.length < 20 || visibleElCount < 5) {
				findings.push({
					severity: 'P0',
					code: 'BLANK_VIEW',
					detail: `Visible root appears blank (textLen=${visibleText.length}, visibleEls=${visibleElCount})`,
					meta: { textLen: visibleText.length, visibleElCount, vw, vh }
				});
			}

			// 2. Horizontal overflow detector (viewport + non-scrollable panels)
			const docOverflow = document.documentElement.scrollWidth - vw;
			if (docOverflow > 1) {
				findings.push({
					severity: 'P1',
					code: 'HORIZONTAL_OVERFLOW',
					detail: `Viewport horizontal overflow of ${docOverflow}px (scrollWidth=${document.documentElement.scrollWidth}, innerWidth=${vw})`,
					meta: { scope: 'viewport', overflowPx: docOverflow, scrollWidth: document.documentElement.scrollWidth, clientWidth: vw }
				});
			}

			const panelCandidates = document.querySelectorAll(
				'.ws-shell, .ws-canvas-slot, aside[aria-label="Inspector"], .mi-root, .left-rail, .ws-rail, header.top-header, .top-bar'
			);
			for (const panel of panelCandidates) {
				if (!isElementVisible(panel)) continue;
				const cs = window.getComputedStyle(panel);
				if (cs.overflowX === 'auto' || cs.overflowX === 'scroll') continue;
				const diff = panel.scrollWidth - panel.clientWidth;
				if (diff > 1 && panel.clientWidth > 0) {
					findings.push({
						severity: 'P2',
						code: 'HORIZONTAL_OVERFLOW',
						detail: `Panel ${describe(panel)} overflows horizontally by ${diff}px (scrollWidth=${panel.scrollWidth}, clientWidth=${panel.clientWidth})`,
						meta: {
							scope: 'panel',
							selector: describe(panel),
							overflowPx: diff,
							scrollWidth: panel.scrollWidth,
							clientWidth: panel.clientWidth
						}
					});
				}
			}

			// 3. Chat canvas squeeze detector
			const canvasEl =
				document.querySelector('.ws-canvas-slot') ||
				document.querySelector('section[aria-label="Agent conversation"]') ||
				document.querySelector('main');
			const railEl =
				document.querySelector('.ws-rail-slot') ||
				document.querySelector('.ws-rail-drawer') ||
				document.querySelector('.ws-rail') ||
				document.querySelector('.left-rail') ||
				document.querySelector('aside[aria-label="Sidebar"]') ||
				document.querySelector('.ws-shell > aside:first-of-type');
			const inspectorEl =
				document.querySelector('aside[aria-label="Inspector"]') ||
				document.querySelector('.mi-root');

			const canvasWidth = canvasEl && isElementVisible(canvasEl) ? Math.round(canvasEl.getBoundingClientRect().width) : 0;
			const railWidth = railEl && isElementVisible(railEl) ? Math.round(railEl.getBoundingClientRect().width) : 0;
			const inspectorWidth =
				inspectorEl && isElementVisible(inspectorEl) ? Math.round(inspectorEl.getBoundingClientRect().width) : 0;

			const hasSidePaneOpen = railWidth > 20 || inspectorWidth > 20;
			if (canvasEl && isElementVisible(canvasEl) && hasSidePaneOpen && canvasWidth > 0 && canvasWidth < minCanvasW) {
				findings.push({
					severity: 'P1',
					code: 'CRUSHED_MAIN_CANVAS',
					detail: `Main chat canvas squeezed to ${canvasWidth}px (< ${minCanvasW}px) at ${vw}x${vh} (rail=${railWidth}px, inspector=${inspectorWidth}px)`,
					meta: { canvasWidth, minCanvasW, viewportWidth: vw, viewportHeight: vh, railWidth, inspectorWidth }
				});
			}

			// 4. Interactive element overlap/collision detector
			const activeModal = Array.from(
				document.querySelectorAll('[role="dialog"], .ws-palette, .hk-dialog')
			)
				.filter((el) => isElementVisible(el))
				.pop();

			const interactiveScope = activeModal || document;
			const interactiveSelector =
				'button, a[href], input:not([type="hidden"]), textarea, select, [role="switch"], [role="tab"], [role="radio"], [role="checkbox"]';
			const controls = [];
			for (const el of interactiveScope.querySelectorAll(interactiveSelector)) {
				if (!isElementVisible(el)) continue;
				if (el.classList.contains('ws-scrim') || el.classList.contains('hk-dialog-backdrop')) continue;
				const rect = getClippedVisibleRect(el);
				if (rect.width < 4 || rect.height < 4) continue;
				controls.push({
					el,
					rect,
					desc: describe(el),
					label: (el.getAttribute('aria-label') || el.innerText || el.getAttribute('title') || '').trim().slice(0, 40)
				});
			}

			const reportedOverlaps = new Set();
			for (let i = 0; i < controls.length; i += 1) {
				for (let j = i + 1; j < controls.length; j += 1) {
					const a = controls[i];
					const b = controls[j];
					if (a.el.contains(b.el) || b.el.contains(a.el)) continue;
					const ix = Math.min(a.rect.right, b.rect.right) - Math.max(a.rect.left, b.rect.left);
					const iy = Math.min(a.rect.bottom, b.rect.bottom) - Math.max(a.rect.top, b.rect.top);
					if (ix <= 2 || iy <= 2) continue;
					const area = ix * iy;
					if (area <= overlapThreshold) continue;
					// Ignore intentional fixed/sticky overlay over scrolled content underneath
					const aFixed = Boolean(a.el.closest('[role="dialog"], [role="menu"], .jump-wrap, .popover, .dropdown'));
					const bFixed = Boolean(b.el.closest('[role="dialog"], [role="menu"], .jump-wrap, .popover, .dropdown'));
					if (aFixed !== bFixed) continue;
					const key = `${a.desc}||${b.desc}`;
					if (reportedOverlaps.has(key)) continue;
					reportedOverlaps.add(key);
					findings.push({
						severity: 'P1',
						code: 'INTERACTIVE_OVERLAP',
						detail: `Interactive controls overlap (${Math.round(area)}px^2): "${a.label || a.desc}" and "${b.label || b.desc}"`,
						meta: {
							overlapAreaPx2: Math.round(area),
							overlapWidth: Math.round(ix),
							overlapHeight: Math.round(iy),
							a: { desc: a.desc, label: a.label, rect: a.rect },
							b: { desc: b.desc, label: b.label, rect: b.rect }
						}
					});
				}
			}

			// 5. Duplicate port / section item detection in right inspector
			const inspectorRoot =
				document.querySelector('aside[aria-label="Inspector"]') ||
				document.querySelector('.mi-root');
			if (inspectorRoot && isElementVisible(inspectorRoot)) {
				const sections = Array.from(inspectorRoot.querySelectorAll('section')).filter((s) =>
					isElementVisible(s)
				);
				const headingCounts = new Map();
				const portToSections = new Map();
				for (const sec of sections) {
					const secName = (
						sec.getAttribute('aria-label') ||
						sec.querySelector('h1, h2, h3, h4, .mp-title, .mi-sec-title')?.textContent ||
						describe(sec)
					)
						.trim()
						.slice(0, 60);
					// Exclude nested sections from double-counting against their own parent section
					if (sections.some((other) => other !== sec && other.contains(sec))) continue;

					headingCounts.set(secName, (headingCounts.get(secName) || 0) + 1);

					const text = sec.innerText || '';
					const portMatches = new Set();
					const re = /(?:^|[^0-9a-zA-Z]):([1-9]\d{2,4})\b/g;
					let m;
					while ((m = re.exec(text)) !== null) {
						const num = Number(m[1]);
						if (num >= 80 && num <= 65535) {
							portMatches.add(`:${m[1]}`);
						}
					}
					for (const tok of portMatches) {
						if (!portToSections.has(tok)) portToSections.set(tok, []);
						portToSections.get(tok).push(secName);
					}
				}
				for (const [secName, count] of headingCounts.entries()) {
					if (count > 1 && secName) {
						findings.push({
							severity: 'P1',
							code: 'DUPLICATE_INFO',
							detail: `Inspector renders ${count} duplicate "${secName}" sections`,
							meta: { kind: 'duplicate-section', section: secName, count }
						});
					}
				}
				for (const [portTok, secList] of portToSections.entries()) {
					if (secList.length > 1) {
						findings.push({
							severity: 'P2',
							code: 'DUPLICATE_INFO',
							detail: `Port token ${portTok} appears in multiple inspector sections: ${secList.join(', ')}`,
							meta: { kind: 'duplicate-port', port: portTok, sections: secList }
						});
					}
				}
			}

			// 6. Premature truncation casualties (< 12 visible chars on clipped text >= 12 chars)
			const truncCandidates = document.querySelectorAll(
				'h1, h2, h3, h4, .rail-thread-title, .mp-port-title, .mp-port-name, .mp-row-title, .thread-title, .top-title, [class*="title"], [class*="label"], [role="tab"], button'
			);
			const seenTrunc = new Set();
			for (const el of truncCandidates) {
				if (!isElementVisible(el)) continue;
				if (el.children.length > 2) continue; // skip container wrappers
				const fullText = (el.innerText || '').replace(/\s+/g, ' ').trim();
				if (fullText.length < 12) continue;
				const cs = window.getComputedStyle(el);
				const clips =
					cs.overflowX === 'hidden' ||
					cs.overflowX === 'clip' ||
					cs.overflow === 'hidden' ||
					cs.overflow === 'clip' ||
					cs.textOverflow === 'ellipsis';
				if (!clips) continue;
				if (el.clientWidth <= 0 || el.scrollWidth <= el.clientWidth + 2) continue;
				const ratio = el.clientWidth / el.scrollWidth;
				const estimatedVisibleChars = Math.floor(fullText.length * ratio);
				if (estimatedVisibleChars < 12) {
					const key = `${describe(el)}:${fullText.slice(0, 32)}`;
					if (seenTrunc.has(key)) continue;
					seenTrunc.add(key);
					findings.push({
						severity: 'P2',
						code: 'SEVERE_TRUNCATION',
						detail: `Text "${fullText.slice(0, 48)}" clipped to ~${estimatedVisibleChars} chars (clientWidth=${el.clientWidth}px, scrollWidth=${el.scrollWidth}px)`,
						meta: {
							selector: describe(el),
							text: fullText.slice(0, 80),
							estimatedVisibleChars,
							clientWidth: el.clientWidth,
							scrollWidth: el.scrollWidth
						}
					});
				}
			}

			// 7. Missing accessible names on visible interactive controls
			const unlabeledSeen = new Set();
			for (const c of controls) {
				const el = c.el;
				let name = (el.getAttribute('aria-label') || '').trim();
				if (!name) {
					const labelledBy = el.getAttribute('aria-labelledby');
					if (labelledBy) {
						name = labelledBy
							.split(/\s+/)
							.map((id) => document.getElementById(id)?.textContent || '')
							.join(' ')
							.trim();
					}
				}
				if (!name) name = (el.getAttribute('title') || '').trim();
				if (!name) name = (el.innerText || '').trim();
				if (!name && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA')) {
					name = (el.getAttribute('placeholder') || '').trim();
					if (!name && el.id) {
						name = (document.querySelector(`label[for="${CSS.escape(el.id)}"]`)?.textContent || '').trim();
					}
				}
				if (!name) {
					const key = `${c.desc}@${Math.round(c.rect.left)},${Math.round(c.rect.top)}`;
					if (unlabeledSeen.has(key)) continue;
					unlabeledSeen.add(key);
					findings.push({
						severity: 'P2',
						code: 'UNLABELED_CONTROL',
						detail: `Visible interactive control missing accessible name: ${c.desc}`,
						meta: { selector: c.desc, rect: c.rect }
					});
				}
			}

			// 8. WCAG AA button/switch/tag contrast check (< 4.5:1)
			const canvas = document.createElement('canvas');
			canvas.width = 1;
			canvas.height = 1;
			const ctx = canvas.getContext('2d', { willReadFrequently: true });

			const parseColorToRgba = (cssColor) => {
				if (!cssColor || cssColor === 'transparent') return { r: 0, g: 0, b: 0, a: 0 };
				const m = cssColor
					.trim()
					.match(/^rgba?\(\s*([0-9.]+)\s*[,\s]\s*([0-9.]+)\s*[,\s]\s*([0-9.]+)(?:\s*[,/]\s*([0-9.]+%?))?\s*\)$/i);
				if (m) {
					let a = 1;
					if (m[4] !== undefined) {
						a = m[4].endsWith('%') ? Number.parseFloat(m[4]) / 100 : Number.parseFloat(m[4]);
					}
					return {
						r: Number.parseFloat(m[1]),
						g: Number.parseFloat(m[2]),
						b: Number.parseFloat(m[3]),
						a: Number.isFinite(a) ? Math.max(0, Math.min(1, a)) : 1
					};
				}
				if (!ctx) return null;
				ctx.clearRect(0, 0, 1, 1);
				ctx.fillStyle = 'rgba(0,0,0,0)';
				ctx.fillStyle = cssColor;
				ctx.fillRect(0, 0, 1, 1);
				const data = ctx.getImageData(0, 0, 1, 1).data;
				return { r: data[0], g: data[1], b: data[2], a: data[3] / 255 };
			};

			const composite = (fg, bg) => {
				const a = fg.a;
				return {
					r: fg.r * a + bg.r * (1 - a),
					g: fg.g * a + bg.g * (1 - a),
					b: fg.b * a + bg.b * (1 - a),
					a: 1
				};
			};

			const luminance = (c) => {
				const lin = (ch) => {
					const v = ch / 255;
					return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
				};
				return 0.2126 * lin(c.r) + 0.7152 * lin(c.g) + 0.0722 * lin(c.b);
			};

			const contrastRatio = (a, b) => {
				const la = luminance(a);
				const lb = luminance(b);
				return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
			};

			const resolveEffectiveBg = (el) => {
				const stack = [];
				let cur = el;
				while (cur) {
					const bg = parseColorToRgba(window.getComputedStyle(cur).backgroundColor);
					if (bg && bg.a > 0.01) {
						stack.push(bg);
						if (bg.a >= 0.99) break;
					}
					cur = cur.parentElement;
				}
				let acc =
					theme === 'light' ? { r: 255, g: 255, b: 255, a: 1 } : { r: 13, g: 13, b: 17, a: 1 };
				for (let i = stack.length - 1; i >= 0; i -= 1) {
					acc = stack[i].a >= 0.99 ? { ...stack[i], a: 1 } : composite(stack[i], acc);
				}
				return acc;
			};

			const effectiveOpacity = (el) => {
				let op = 1;
				let cur = el;
				while (cur && cur !== document.documentElement) {
					op *= Number.parseFloat(window.getComputedStyle(cur).opacity) || 1;
					cur = cur.parentElement;
				}
				return op;
			};

			const contrastTargets = interactiveScope.querySelectorAll(
				'button, [role="switch"], [role="tab"], [role="radio"], .mp-port-kind, .badge, .pill, [class*="badge"], [class*="tag"], [class*="chip"]'
			);
			const contrastSeen = new Set();
			for (const el of contrastTargets) {
				if (!isElementVisible(el)) continue;
				if (el.hasAttribute('disabled') || el.getAttribute('aria-disabled') === 'true') continue;
				const op = effectiveOpacity(el);
				if (op < 0.65) continue;
				const text = (el.innerText || '').replace(/\s+/g, ' ').trim();
				if (!text) continue;
				// Use innermost text-bearing element if button wraps a styled span with distinct color
				const cs = window.getComputedStyle(el);
				const fgRaw = parseColorToRgba(cs.color);
				if (!fgRaw) continue;
				const bg = resolveEffectiveBg(el);
				const fg = composite({ ...fgRaw, a: fgRaw.a * op }, bg);
				const ratio = contrastRatio(fg, bg);
				if (ratio < minContrast) {
					const key = `${describe(el)}:${text.slice(0, 24)}`;
					if (contrastSeen.has(key)) continue;
					contrastSeen.add(key);
					findings.push({
						severity: ratio < 3.0 ? 'P1' : 'P2',
						code: 'LOW_CONTRAST',
						detail: `Control "${text.slice(0, 40)}" contrast ${ratio.toFixed(2)}:1 < ${minContrast}:1 (fg=rgb(${Math.round(fg.r)},${Math.round(fg.g)},${Math.round(fg.b)}) on bg=rgb(${Math.round(bg.r)},${Math.round(bg.g)},${Math.round(bg.b)}))`,
						meta: {
							selector: describe(el),
							text: text.slice(0, 60),
							ratio: Number(ratio.toFixed(2)),
							threshold: minContrast,
							fontSize: cs.fontSize,
							fg: `rgb(${Math.round(fg.r)}, ${Math.round(fg.g)}, ${Math.round(fg.b)})`,
							bg: `rgb(${Math.round(bg.r)}, ${Math.round(bg.g)}, ${Math.round(bg.b)})`
						}
					});
				}
			}

			return {
				viewport: { width: vw, height: vh },
				theme,
				layoutMetrics: {
					viewportWidth: vw,
					viewportHeight: vh,
					railWidth,
					canvasWidth,
					inspectorWidth,
					docOverflowPx: Math.max(0, docOverflow),
					visibleInteractiveControls: controls.length
				},
				findings
			};
		},
		{
			minCanvasW: minCanvasWidthPx,
			minContrast: minContrastRatio,
			overlapThreshold: overlapAreaThresholdPx2
		}
	);

	const scanRecord = {
		label,
		ts: new Date().toISOString(),
		...raw
	};

	if (Array.isArray(_collector)) {
		_collector.push(scanRecord);
	}
	return scanRecord;
}
