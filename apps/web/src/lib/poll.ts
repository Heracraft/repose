// Polling helpers for 08-dashboard.md 5.3: the projects list and project
// detail poll every 10s while the tab is visible (faster while a machine is
// transitioning), 60s when hidden or unreachable, refresh on tab return and
// window focus, and stop when the page/component goes away. Ops poll every
// 2s until done.
import { browser } from '$app/environment';
import { reachability } from './api/reachability.svelte';

export type PollReason = 'initial' | 'interval' | 'visibility' | 'focus';

export interface PollOptions {
	/** Visible-tab interval in ms, or a function returning it. Defaults to 10_000. */
	interval?: number | (() => number);
	/** Hidden-tab or unreachable-API interval in ms. Defaults to 60_000. */
	hiddenInterval?: number;
}

const TRANSITIONAL_STATES = new Set<string>([
	'creating',
	'building',
	'starting',
	'stopping',
	'restoring',
	'destroying'
]);

/** Whether a machine is mid-transition and benefits from faster visible polling. */
export function isTransitionalState(state?: string): boolean {
	return !!state && TRANSITIONAL_STATES.has(state);
}

/**
 * Calls `fn` immediately, then again after `interval` (default 10s while
 * visible and reachable) or `hiddenInterval` (default 60s when hidden or
 * unreachable — 6 "polling continues with backoff to 60s"). Returning to the
 * tab (`visibilitychange` to `visible`) or refocusing the window refreshes
 * immediately without overlapping an in-flight call. Call the returned
 * function to stop and remove listeners.
 */
export function pollWhileVisible(
	fn: (reason: PollReason) => void | Promise<void>,
	opts?: PollOptions
): () => void {
	if (!browser) return () => {};
	let stopped = false;
	let inFlight = false;
	let lastCompletedAt = 0;
	let timer: ReturnType<typeof setTimeout> | undefined;

	const visibleMs = () =>
		typeof opts?.interval === 'function' ? opts.interval() : (opts?.interval ?? 10_000);
	const hiddenMs = opts?.hiddenInterval ?? 60_000;

	const schedule = () => {
		if (stopped || inFlight) return;
		if (timer) clearTimeout(timer);
		const ms = document.visibilityState === 'visible' && reachability.ok ? visibleMs() : hiddenMs;
		timer = setTimeout(() => void tick('interval'), ms);
	};

	const tick = async (reason: PollReason) => {
		if (stopped || inFlight) return;
		if (timer) {
			clearTimeout(timer);
			timer = undefined;
		}
		inFlight = true;
		try {
			await fn(reason);
		} finally {
			inFlight = false;
			lastCompletedAt = Date.now();
			schedule();
		}
	};

	void tick('initial');
	document.addEventListener('visibilitychange', onVisibilityChange);
	window.addEventListener('focus', onFocus);

	// Returning to a visible tab refreshes at once (unless a read just finished);
	// hiding reschedules immediately against the 60s interval.
	function onVisibilityChange() {
		if (stopped) return;
		if (document.visibilityState === 'visible') {
			if (!inFlight && reachability.ok && Date.now() - lastCompletedAt >= 1_000) {
				void tick('visibility');
			} else if (timer) {
				schedule();
			}
			return;
		}
		if (timer) schedule();
	}

	// Returning from another window (e.g. a terminal running CLI commands) on a
	// visible tab refreshes immediately, debounced so focus flickers don't spam.
	function onFocus() {
		if (stopped || inFlight || document.visibilityState !== 'visible' || !reachability.ok) return;
		if (Date.now() - lastCompletedAt < 2_000) return;
		void tick('focus');
	}

	return () => {
		stopped = true;
		if (timer) {
			clearTimeout(timer);
			timer = undefined;
		}
		document.removeEventListener('visibilitychange', onVisibilityChange);
		window.removeEventListener('focus', onFocus);
	};
}

/**
 * Calls `fn` every 2s until it returns true (the op reached a terminal
 * state), per 5.3 "Ops (start, stop, build) poll GET /ops/:op every 2
 * seconds until done."
 */
export function pollUntilDone(fn: () => boolean | Promise<boolean>): () => void {
	if (!browser) return () => {};
	let stopped = false;
	let timer: ReturnType<typeof setTimeout> | undefined;

	const tick = async () => {
		if (stopped) return;
		const done = await fn();
		if (done || stopped) return;
		timer = setTimeout(tick, 2_000);
	};
	void tick();

	return () => {
		stopped = true;
		if (timer) clearTimeout(timer);
	};
}
