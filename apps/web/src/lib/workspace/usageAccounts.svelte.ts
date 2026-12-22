// Each machine's account usage as its agents last said
// (docs/interfaces/workspace-usage-limits.md, "Accounts"). One list per
// machine, fed by GET usage and the `usage.updated` event, so every thread,
// the new-thread composer and the picker say the same thing.
import { SvelteMap, SvelteSet } from 'svelte/reactivity';
import * as api from './api';
import type { AccountUsage, WorkspaceEvent } from './types';

/** A list younger than this is not fetched again by a passive load. */
const FRESH_MS = 30_000;
/** The daemon reads at most once a minute; asking more often changes nothing. */
const REFRESH_EVERY_MS = 60_000;

interface MachineUsage {
	/** false once the daemon answered 404: an older daemon. */
	supported: boolean;
	accounts: AccountUsage[];
	fetchedAt: number;
	refreshedAt: number;
}

const NONE: AccountUsage[] = [];

class UsageAccountsState {
	#machines = new SvelteMap<string, MachineUsage>();
	#inflight = new Map<string, Promise<void>>();
	#refreshing = new SvelteSet<string>();
	/** When each machine's last `usage.updated` arrived: an answer asked for before it is older. */
	#eventAt = new Map<string, number>();
	/** The machine's clock minus this browser's, from the `now` the daemon sends. */
	#offset = new SvelteMap<string, number>();

	/**
	 * The time on the machine's clock: a browser ten minutes fast must not say
	 * a limit is over early. The browser's own time until the daemon has said.
	 */
	now(machine: string | undefined, browserNowMs: number): number {
		return browserNowMs + ((machine && this.#offset.get(machine)) || 0);
	}

	#noteNow(machine: string, now: string | undefined): void {
		const ms = now ? Date.parse(now) : NaN;
		if (!Number.isFinite(ms)) return;
		const offset = ms - Date.now();
		// Under two seconds is the trip, not the clock.
		const next = Math.abs(offset) < 2000 ? 0 : offset;
		if (Math.abs((this.#offset.get(machine) ?? 0) - next) >= 1000) this.#offset.set(machine, next);
	}

	/** The machine's accounts: empty until loaded, and on an older daemon. */
	list(machine: string | undefined): AccountUsage[] {
		if (!machine) return NONE;
		return this.#machines.get(machine)?.accounts ?? NONE;
	}

	#set(machine: string, accounts: AccountUsage[] | null, refreshed = false, askedAt?: number): void {
		const prev = this.#machines.get(machine);
		// The event is the daemon's newest word; a GET that left before it carries an older list.
		if (askedAt !== undefined && prev && (this.#eventAt.get(machine) ?? 0) >= askedAt) {
			if (refreshed) this.#machines.set(machine, { ...prev, refreshedAt: Date.now() });
			return;
		}
		const now = Date.now();
		this.#machines.set(machine, {
			supported: accounts !== null,
			accounts: accounts ?? NONE,
			fetchedAt: now,
			refreshedAt: refreshed ? now : (prev?.refreshedAt ?? 0)
		});
	}

	/** Fetches what the daemon already knows. It asks no agent. */
	load(machine: string | undefined, opts?: { force?: boolean }): Promise<void> {
		if (!machine) return Promise.resolve();
		const known = this.#machines.get(machine);
		if (!opts?.force && known && Date.now() - known.fetchedAt < FRESH_MS) return Promise.resolve();
		const running = this.#inflight.get(machine);
		if (running) return running;
		const p = (async () => {
			const askedAt = Date.now();
			try {
				const res = await api.getUsage(machine);
				this.#noteNow(machine, res?.now);
				this.#set(machine, res ? res.accounts : null, false, askedAt);
			} catch {
				// The machine did not answer: keep what was shown.
			} finally {
				this.#inflight.delete(machine);
			}
		})();
		this.#inflight.set(machine, p);
		return p;
	}

	/**
	 * Asks the agents that can say (it sends no prompt and costs no usage).
	 * Call it when the person opens the place that shows usage.
	 */
	async refresh(machine: string | undefined, opts?: { pressed?: boolean }): Promise<void> {
		if (!machine || this.#refreshing.has(machine)) return;
		const known = this.#machines.get(machine);
		if (known && !known.supported) return;
		// Opening the picker asks at most once a minute; a press asks now, and the daemon keeps its own floor.
		if (!opts?.pressed && known && Date.now() - known.refreshedAt < REFRESH_EVERY_MS) return this.load(machine);
		this.#refreshing.add(machine);
		const askedAt = Date.now();
		try {
			const res = await api.refreshUsage(machine);
			this.#noteNow(machine, res?.now);
			this.#set(machine, res ? res.accounts : null, true, askedAt);
		} catch {
			// A resting machine or a slow agent: what was last said stays, with its age.
		} finally {
			this.#refreshing.delete(machine);
		}
	}

	/** True while the agents of a machine are being asked. */
	reading(machine: string | undefined): boolean {
		return Boolean(machine && this.#refreshing.has(machine));
	}

	/** The `usage.updated` event carries the whole list. */
	noteEvent(event: WorkspaceEvent, fallbackMachine: string | undefined): void {
		const machine = event.machine || fallbackMachine;
		const payload = event.payload as { accounts?: unknown; now?: string } | undefined;
		if (!machine || !payload || !Array.isArray(payload.accounts)) return;
		this.#set(machine, api.normalizeAccounts(payload.accounts));
		this.#eventAt.set(machine, Date.now());
		this.#noteNow(machine, payload.now);
	}

	reset(): void {
		this.#machines.clear();
		this.#inflight.clear();
		this.#refreshing.clear();
		this.#eventAt.clear();
		this.#offset.clear();
	}
}

export const usageAccounts = new UsageAccountsState();
