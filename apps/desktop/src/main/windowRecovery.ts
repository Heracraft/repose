/**
 * Pure helpers for Chromium feature flags, mid-session GPU crash escalation,
 * and renderer reload rate limiting so Electron main process recovery logic
 * stays deterministic and 100% unit-tested without spinning up Chromium.
 */

export const DISABLED_CHROMIUM_FEATURES = [
	'AutofillServerCommunication',
	'CertificateTransparencyComponentUpdater',
	'MediaRouter',
	'OptimizationHints',
	'Translate',
	'BackForwardCache',
	'AcceptCHFrame',
	'CalculateNativeWinOcclusion'
].join(',');

export type MidSessionGpuCrashAction = 'repaint' | 'relaunch-software';

export interface MidSessionGpuCrashOptions {
	platform: NodeJS.Platform;
	isSoftwareMode: boolean;
	isHeadless?: boolean;
	nowMs?: number;
}

export interface MidSessionGpuCrashResult {
	action: MidSessionGpuCrashAction;
	crashesInWindow: number;
}

const DEFAULT_GPU_CRASH_WINDOW_MS = 5 * 60 * 1000;
const DEFAULT_GPU_RELAUNCH_THRESHOLD = 2;
const MAX_STORED_CRASH_TIMESTAMPS = 16;

export class MidSessionGpuCrashTracker {
	private crashTimestamps: number[] = [];
	private relaunchTriggered = false;

	constructor(
		private readonly windowMs = DEFAULT_GPU_CRASH_WINDOW_MS,
		private readonly relaunchThreshold = DEFAULT_GPU_RELAUNCH_THRESHOLD
	) {}

	recordCrash(opts: MidSessionGpuCrashOptions): MidSessionGpuCrashResult {
		const now = opts.nowMs ?? Date.now();
		this.crashTimestamps = this.crashTimestamps.filter((ts) => now - ts <= this.windowMs);
		this.crashTimestamps.push(now);
		if (this.crashTimestamps.length > MAX_STORED_CRASH_TIMESTAMPS) {
			this.crashTimestamps = this.crashTimestamps.slice(-MAX_STORED_CRASH_TIMESTAMPS);
		}
		const crashesInWindow = this.crashTimestamps.length;

		if (
			crashesInWindow >= this.relaunchThreshold &&
			opts.platform === 'linux' &&
			!opts.isSoftwareMode &&
			!opts.isHeadless &&
			!this.relaunchTriggered
		) {
			this.relaunchTriggered = true;
			return { action: 'relaunch-software', crashesInWindow };
		}

		return { action: 'repaint', crashesInWindow };
	}

	reset(): void {
		this.crashTimestamps = [];
		this.relaunchTriggered = false;
	}
}

export interface RateLimitAttemptResult {
	allowed: boolean;
	attemptsInWindow: number;
}

export class ReloadRateLimiter {
	private timestamps: number[] = [];

	constructor(
		private readonly maxAttempts = 3,
		private readonly windowMs = 60_000
	) {}

	tryConsume(nowMs = Date.now()): RateLimitAttemptResult {
		this.timestamps = this.timestamps.filter((ts) => nowMs - ts <= this.windowMs);
		if (this.timestamps.length >= this.maxAttempts) {
			return { allowed: false, attemptsInWindow: this.timestamps.length };
		}
		this.timestamps.push(nowMs);
		return { allowed: true, attemptsInWindow: this.timestamps.length };
	}

	reset(): void {
		this.timestamps = [];
	}
}
