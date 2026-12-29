// Each machine's goals as its daemon last said (docs/interfaces/workspace-goals.md,
// DECISIONS I-2650). One list per machine, fed by GET goals and the
// `goal.updated` / `goal.removed` events. The store reads it; nothing else writes it.
import { SvelteMap } from 'svelte/reactivity';
import * as api from './api';
import type { Goal } from './types';

/** A list younger than this is not fetched again by a passive load. */
const FRESH_MS = 30_000;

export function goalKey(machine: string, lead: string): string {
	return `${machine}:${lead}`;
}

/**
 * True when `next` may replace `prev`. A goal's revision goes up on every
 * persisted change, and `runtime.state_rev` goes up on reactive lease/runtime
 * updates between revisions. A goal with another `created_at` replaces whatever
 * was there.
 */
export function goalSupersedes(prev: Goal | undefined, next: Goal): boolean {
	if (!prev) return true;
	if (prev.created_at !== next.created_at) return true;
	if (next.revision !== prev.revision) return next.revision > prev.revision;
	const prevRev = prev.runtime?.state_rev ?? 0;
	const nextRev = next.runtime?.state_rev ?? 0;
	return nextRev >= prevRev;
}

class GoalsClientState {
	#goals = new SvelteMap<string, Goal>();
	/** machine -> true once its daemon answered with a list, false once it answered 404. */
	#supported = new SvelteMap<string, boolean>();
	#fetchedAt = new Map<string, number>();
	#inflight = new Map<string, Promise<void>>();
	/** When each goal last changed by an event or a write: a GET that left before it is older. */
	#touchedAt = new Map<string, number>();

	/** Every known goal, in no order. */
	all(): Goal[] {
		return Array.from(this.#goals.values());
	}

	get(machine: string | undefined, lead: string | undefined): Goal | undefined {
		if (!machine || !lead) return undefined;
		return this.#goals.get(goalKey(machine, lead));
	}

	/** The goal a thread leads, on any machine when none is named. */
	byLead(lead: string | undefined, machine?: string): Goal | undefined {
		if (!lead) return undefined;
		if (machine) return this.get(machine, lead);
		for (const g of this.#goals.values()) {
			if (g.lead_thread_id === lead) return g;
		}
		return undefined;
	}

	/** The goal a thread belongs to, as its lead or as one of its threads. */
	byThread(threadId: string | undefined, machine?: string): Goal | undefined {
		if (!threadId) return undefined;
		const led = this.byLead(threadId, machine);
		if (led) return led;
		for (const g of this.#goals.values()) {
			if (machine && g.machine !== machine) continue;
			if (g.thread_ids.includes(threadId)) return g;
		}
		return undefined;
	}

	/** False until the machine's daemon has answered, and on an older daemon. */
	supported(machine: string | undefined): boolean {
		return !!machine && this.#supported.get(machine) === true;
	}

	/** True once the machine has said whether it has goals, and which. */
	answered(machine: string | undefined): boolean {
		return !!machine && this.#supported.has(machine);
	}

	/** True when any machine that answered has goals. */
	get anySupported(): boolean {
		for (const ok of this.#supported.values()) if (ok) return true;
		return false;
	}

	/** Machines whose whole list has been read. An event alone names one goal, not the list. */
	listedMachines(): string[] {
		return Array.from(this.#fetchedAt.keys()).filter((slug) => this.#supported.get(slug) === true);
	}

	supportedMachines(): string[] {
		const out: string[] = [];
		for (const [slug, ok] of this.#supported) if (ok) out.push(slug);
		return out;
	}

	/** Applies one goal from a write or an event. Returns false when it was older than what is held. */
	apply(goal: Goal): boolean {
		if (!goal.machine || !goal.lead_thread_id) return false;
		const key = goalKey(goal.machine, goal.lead_thread_id);
		if (!goalSupersedes(this.#goals.get(key), goal)) return false;
		this.#goals.set(key, goal);
		this.#touchedAt.set(key, Date.now());
		if (this.#supported.get(goal.machine) !== true) this.#supported.set(goal.machine, true);
		return true;
	}

	remove(machine: string, lead: string): void {
		const key = goalKey(machine, lead);
		this.#goals.delete(key);
		this.#touchedAt.set(key, Date.now());
	}

	#setList(machine: string, list: Goal[] | null, askedAt: number): void {
		if (list === null) {
			this.#supported.set(machine, false);
			for (const [key, g] of this.#goals) if (g.machine === machine) this.#goals.delete(key);
			return;
		}
		this.#supported.set(machine, true);
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- ephemeral lookup set
		const seen = new Set<string>();
		for (const goal of list) {
			const key = goalKey(machine, goal.lead_thread_id);
			seen.add(key);
			// An event or a write that landed after this GET left is the newer word.
			if ((this.#touchedAt.get(key) ?? 0) >= askedAt) continue;
			if (goalSupersedes(this.#goals.get(key), goal)) this.#goals.set(key, goal);
		}
		for (const [key, g] of this.#goals) {
			if (g.machine !== machine || seen.has(key)) continue;
			if ((this.#touchedAt.get(key) ?? 0) >= askedAt) continue;
			this.#goals.delete(key);
		}
		// Tombstones older than this answer have done their work.
		for (const [key, at] of this.#touchedAt) {
			if (at < askedAt && key.startsWith(`${machine}:`) && !this.#goals.has(key)) {
				this.#touchedAt.delete(key);
			}
		}
	}

	/** Fetches the machine's goals. An older daemon answers 404 and is marked as without goals. */
	load(machine: string | undefined, opts?: { force?: boolean }): Promise<void> {
		if (!machine) return Promise.resolve();
		const at = this.#fetchedAt.get(machine);
		if (!opts?.force && at !== undefined && Date.now() - at < FRESH_MS) return Promise.resolve();
		const running = this.#inflight.get(machine);
		if (running) return running;
		const p = (async () => {
			const askedAt = Date.now();
			try {
				const list = await api.listGoals(machine);
				this.#setList(machine, list, askedAt);
				this.#fetchedAt.set(machine, Date.now());
			} catch {
				// The machine did not answer: keep what was shown and ask again next time.
			} finally {
				this.#inflight.delete(machine);
			}
		})();
		this.#inflight.set(machine, p);
		return p;
	}

	/** Forgets a machine that is gone from the fleet. */
	dropMachine(machine: string): void {
		this.#supported.delete(machine);
		this.#fetchedAt.delete(machine);
		for (const [key, g] of this.#goals) if (g.machine === machine) this.#goals.delete(key);
	}

	reset(): void {
		this.#goals.clear();
		this.#supported.clear();
		this.#fetchedAt.clear();
		this.#inflight.clear();
		this.#touchedAt.clear();
	}
}

export const goalsClient = new GoalsClientState();
