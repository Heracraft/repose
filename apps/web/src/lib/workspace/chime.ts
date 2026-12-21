import type { ThreadSummary } from './types';

/**
 * The chime for a subscribed thread (DECISIONS I-2617): two soft sine notes,
 * made with Web Audio so no sound file ships.
 */

const CHIME_LOCK = 'repose-workspace-chime';
const CHIME_GAP_MS = 1500;
const RESUME_WAIT_MS = 300;

type ThreadState = Pick<ThreadSummary, 'status' | 'subscribed'>;

/** True when a subscribed thread was working and no longer is. */
export function subscribedThreadStopped(
	prev: ThreadState | undefined,
	next: ThreadState | undefined
): boolean {
	return Boolean(
		prev && next && next.subscribed && prev.status === 'working' && next.status !== 'working'
	);
}

let ctx: AudioContext | null = null;
let lastChimeAt = 0;

function audioContext(): AudioContext | null {
	if (typeof window === 'undefined') return null;
	if (ctx && ctx.state !== 'closed') return ctx;
	const Ctor =
		window.AudioContext ??
		(window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
	if (!Ctor) return null;
	try {
		ctx = new Ctor();
	} catch {
		ctx = null;
	}
	return ctx;
}

const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

/**
 * Unlocks audio from inside a click or key press. Browsers that block sound
 * until the person acts on the page (Safari) need this once per page load.
 */
export function primeChime(): void {
	const c = audioContext();
	if (!c || c.state === 'running') return;
	void c
		.resume()
		.then(() => c.suspend())
		.catch(() => {});
}

/**
 * Primes the chime on the first click or key press, once `wanted` says a
 * thread is subscribed. Returns the function that removes the listeners.
 */
export function armChime(wanted: () => boolean): () => void {
	if (typeof window === 'undefined') return () => {};
	const onGesture = () => {
		if (!wanted()) return;
		primeChime();
		disarm();
	};
	const disarm = () => {
		window.removeEventListener('pointerdown', onGesture, true);
		window.removeEventListener('keydown', onGesture, true);
	};
	window.addEventListener('pointerdown', onGesture, { capture: true, passive: true });
	window.addEventListener('keydown', onGesture, { capture: true, passive: true });
	return disarm;
}

async function sound(): Promise<void> {
	const c = audioContext();
	if (!c) return;
	if (c.state !== 'running') {
		// A browser that still blocks sound leaves resume() pending until the next
		// click. Give up instead, so the chime never plays late.
		const running = await Promise.race([
			c.resume().then(
				() => true,
				() => false
			),
			sleep(RESUME_WAIT_MS).then(() => false)
		]);
		if (!running || (c.state as AudioContextState) !== 'running') return;
	}
	const t0 = c.currentTime + 0.02;
	const notes: [number, number][] = [
		[659.25, 0],
		[987.77, 0.14]
	];
	for (const [freq, at] of notes) {
		const osc = c.createOscillator();
		const gain = c.createGain();
		osc.type = 'sine';
		osc.frequency.value = freq;
		gain.gain.setValueAtTime(0.0001, t0 + at);
		gain.gain.exponentialRampToValueAtTime(0.11, t0 + at + 0.015);
		gain.gain.exponentialRampToValueAtTime(0.0001, t0 + at + 0.42);
		osc.connect(gain).connect(c.destination);
		osc.start(t0 + at);
		osc.stop(t0 + at + 0.45);
	}
	await sleep(800);
	// Let the sound device rest until the next chime.
	if (Date.now() - lastChimeAt >= 700) void c.suspend().catch(() => {});
}

/**
 * Plays the chime once. Threads that stop within 1.5 s of each other share one
 * chime, and so do the tabs and windows of one browser.
 */
export function playChime(): void {
	if (typeof window === 'undefined') return;
	const now = Date.now();
	if (now - lastChimeAt < CHIME_GAP_MS) return;
	lastChimeAt = now;
	const locks = typeof navigator !== 'undefined' ? navigator.locks : undefined;
	if (!locks) {
		void sound();
		return;
	}
	void locks
		.request(CHIME_LOCK, { ifAvailable: true }, async (lock) => {
			if (!lock) return;
			await Promise.all([sound(), sleep(CHIME_GAP_MS)]);
		})
		.catch(() => {});
}
