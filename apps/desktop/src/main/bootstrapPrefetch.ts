import type { SidecarManager, SidecarRequestResult } from './sidecar';

export interface BootstrapCacheEntry {
	status: number;
	headers: Record<string, string>;
	bodyText: string;
	usesLeft: number;
}

export interface BootstrapSnapshot {
	expiresAt: number;
	entries: Record<string, BootstrapCacheEntry>;
}

const BOOTSTRAP_TTL_MS = 10_000;
const LOCAL_PREFETCH_TIMEOUT_MS = 3_000;
const CLOUD_PREFETCH_TIMEOUT_MS = 6_000;
const MAX_CACHED_BODY_BYTES = 512 * 1024;
const MAX_RUNNING_MACHINES = 6;

function enc(seg: string): string {
	return encodeURIComponent(seg);
}

/**
 * Speculatively prefetches the initial workspace bootstrap payload from
 * repose-desktopd as soon as the daemon is ready, overlapping with Chromium's
 * renderer process launch + HTML/CSS/JS parsing (~150-200ms).
 *
 * Every entry is strictly one-shot (except /desktop/v1/health which both
 * auth.svelte.ts and store.init() fetch once on mount), capped at a short 5s
 * TTL, and invalidated immediately on any non-GET mutation so stale state is
 * impossible.
 */
export class BootstrapPrefetcher {
	private readonly resolved = new Map<string, BootstrapCacheEntry>();
	private readonly trayPeek = new Map<string, SidecarRequestResult>();
	private readonly inflight = new Map<string, Promise<SidecarRequestResult | null>>();
	private readonly consumedInflight = new Set<string>();
	private expiresAt = 0;
	private invalidated = false;
	private started = false;

	constructor(private readonly sidecar: SidecarManager) {}

	start(): void {
		if (this.started || this.invalidated) return;
		this.started = true;
		this.expiresAt = Date.now() + BOOTSTRAP_TTL_MS;

		const isCloud = this.isCloudMode();
		const timeoutMs = isCloud ? CLOUD_PREFETCH_TIMEOUT_MS : LOCAL_PREFETCH_TIMEOUT_MS;

		// Wave 1: lightweight global daemon state (health, fleet, pending asks, tunnels, workspace-state).
		void this.prefetch('/desktop/v1/health', 2, timeoutMs);
		void this.prefetch('/desktop/v1/asks?state=pending', 1, timeoutMs);
		void this.prefetch('/desktop/v1/tunnels', 1, timeoutMs);
		void this.prefetch('/desktop/v1/workspace-state', 1, timeoutMs);

		const fleetPromise = this.prefetch('/desktop/v1/fleet', 1, timeoutMs);
		// In cloud mode, never speculatively fan out remote guest VM calls (threads across
		// multiple VMs, git/diff, agents, governance, terminals, ports) during startup; let
		// the renderer load only what the active view needs asynchronously after first paint.
		if (!isCloud) {
			void fleetPromise.then((fleetRes) => {
				if (!fleetRes || fleetRes.status !== 200 || this.invalidated) return;
				this.prefetchFleetWave(fleetRes.bodyText, timeoutMs);
			});
		}
	}

	private isCloudMode(): boolean {
		try {
			return this.sidecar.info.mode === 'cloud';
		} catch {
			return false;
		}
	}

	invalidate(): void {
		this.invalidated = true;
		this.resolved.clear();
		this.trayPeek.clear();
		this.inflight.clear();
		this.consumedInflight.clear();
	}

	/**
	 * Returns a read-only peek of a prefetched response for main-process
	 * consumers (e.g. tray initial hydration) without consuming renderer uses.
	 */
	peek(reqPath: string): SidecarRequestResult | null {
		if (this.invalidated || Date.now() >= this.expiresAt) return null;
		const hit = this.trayPeek.get(reqPath) ?? this.resolved.get(reqPath);
		if (!hit) return null;
		return { status: hit.status, headers: hit.headers, bodyText: hit.bodyText };
	}

	/**
	 * Hands all already-completed bootstrap entries to preload during synchronous
	 * desktop:get-info so the renderer hydrates in 0ms without IPC round-trips.
	 * Never waits on still-in-flight requests (0ms synchronous return).
	 * Clears transferred entries from main memory immediately to avoid duplication.
	 */
	takePreloadSnapshot(): BootstrapSnapshot | null {
		if (this.invalidated || Date.now() >= this.expiresAt || this.resolved.size === 0) {
			return null;
		}
		const entries: Record<string, BootstrapCacheEntry> = {};
		for (const [k, v] of this.resolved.entries()) {
			entries[k] = v;
		}
		this.resolved.clear();
		return {
			expiresAt: this.expiresAt,
			entries
		};
	}

	/**
	 * Consumes an entry that finished resolving after takePreloadSnapshot() ran,
	 * avoiding duplicate network calls during renderer mount.
	 */
	consumeResolved(reqPath: string): SidecarRequestResult | null {
		if (this.invalidated || Date.now() >= this.expiresAt || this.resolved.size === 0) {
			return null;
		}
		const hit = this.resolved.get(reqPath);
		if (!hit) return null;
		hit.usesLeft -= 1;
		if (hit.usesLeft <= 0) {
			this.resolved.delete(reqPath);
		}
		return { status: hit.status, headers: hit.headers, bodyText: hit.bodyText };
	}

	get hasActiveInflight(): boolean {
		return !this.invalidated && (this.inflight.size > 0 || this.resolved.size > 0);
	}

	/**
	 * If a prefetch is still in-flight (e.g. remote cloud latency), let
	 * desktop:request join it instead of issuing a duplicate network request.
	 */
	async consumeInflight(reqPath: string): Promise<SidecarRequestResult | null> {
		if (this.invalidated || Date.now() >= this.expiresAt) return null;
		const p = this.inflight.get(reqPath);
		if (!p) return null;
		this.consumedInflight.add(reqPath);
		this.inflight.delete(reqPath);
		const res = await p;
		if (!res || this.invalidated || Date.now() >= this.expiresAt) return null;
		return res;
	}

	private prefetch(
		reqPath: string,
		usesLeft: number,
		timeoutMs: number
	): Promise<SidecarRequestResult | null> {
		if (this.invalidated) return Promise.resolve(null);
		const existing = this.inflight.get(reqPath);
		if (existing) return existing;

		const promise = this.sidecar
			.request(reqPath, { timeoutMs })
			.then((res) => {
				this.inflight.delete(reqPath);
				const consumedWhileInflight = this.consumedInflight.delete(reqPath);
				if (
					!this.invalidated &&
					Date.now() < this.expiresAt &&
					res.status === 200 &&
					res.bodyText.length <= MAX_CACHED_BODY_BYTES
				) {
					const remainingUses = consumedWhileInflight ? usesLeft - 1 : usesLeft;
					if (remainingUses > 0) {
						this.resolved.set(reqPath, {
							status: res.status,
							headers: res.headers,
							bodyText: res.bodyText,
							usesLeft: remainingUses
						});
					}
					if (reqPath === '/desktop/v1/fleet' || reqPath === '/desktop/v1/tunnels') {
						this.trayPeek.set(reqPath, {
							status: res.status,
							headers: res.headers,
							bodyText: res.bodyText
						});
					}
					return res;
				}
				return null;
			})
			.catch(() => {
				this.inflight.delete(reqPath);
				this.consumedInflight.delete(reqPath);
				return null;
			});

		this.inflight.set(reqPath, promise);
		return promise;
	}

	private prefetchFleetWave(fleetBody: string, timeoutMs: number): void {
		let machines: Array<{ slug?: string; state?: string; resting?: boolean }> = [];
		try {
			const parsed = JSON.parse(fleetBody) as {
				machines?: Array<{ slug?: string; state?: string; resting?: boolean }>;
			};
			if (Array.isArray(parsed.machines)) {
				machines = parsed.machines;
			}
		} catch {
			return;
		}

		const running = machines
			.filter((m) => typeof m.slug === 'string' && m.slug.length > 0 && m.state === 'running' && !m.resting)
			.slice(0, MAX_RUNNING_MACHINES);

		if (running.length === 0) return;

		// Wave 2: parallel threads list for all running machines (matches desktopListThreads).
		const primary = running[0].slug!;
		const primaryEnc = enc(primary);

		for (const m of running) {
			const slug = m.slug!;
			const threadsPath = `/desktop/v1/machines/${enc(slug)}/workspace/api/v1/threads`;
			const tp = this.prefetch(threadsPath, 1, timeoutMs);
			if (slug === primary) {
				void tp.then((threadsRes) => {
					if (!threadsRes || threadsRes.status !== 200 || this.invalidated) return;
					this.prefetchThreadWave(primary, threadsRes.bodyText, timeoutMs);
				});
			}
		}

		// Primary machine resources in parallel (matches #loadMachineResources + desktopRefreshBridge).
		const wsBase = `/desktop/v1/machines/${primaryEnc}/workspace/api/v1/machines/${primaryEnc}`;
		void this.prefetch(`/desktop/v1/machines/${primaryEnc}/bridge`, 1, timeoutMs);
		void this.prefetch(`/desktop/v1/asks?machine=${primaryEnc}&state=pending`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/agents`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/governance`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/terminals`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/preferences`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/ports`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/git/diff`, 1, timeoutMs);
	}

	private prefetchThreadWave(machine: string, threadsBody: string, timeoutMs: number): void {
		let threads: Array<{ id?: string; machine?: string; settled?: boolean }> = [];
		try {
			const parsed = JSON.parse(threadsBody) as {
				threads?: Array<{ id?: string; machine?: string; settled?: boolean }>;
			};
			if (Array.isArray(parsed.threads)) {
				threads = parsed.threads;
			}
		} catch {
			return;
		}

		const target =
			threads.find((t) => typeof t.id === 'string' && t.id && !t.settled) ??
			threads.find((t) => typeof t.id === 'string' && t.id);
		if (!target?.id) return;

		const mEnc = enc(machine);
		const tEnc = enc(target.id);
		const wsBase = `/desktop/v1/machines/${mEnc}/workspace/api/v1/machines/${mEnc}`;
		void this.prefetch(`${wsBase}/threads/${tEnc}`, 1, timeoutMs);
		void this.prefetch(`${wsBase}/threads/${tEnc}/checkpoints`, 1, timeoutMs);
	}
}
