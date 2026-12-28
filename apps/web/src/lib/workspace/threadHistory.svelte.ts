/**
 * The threads the centre showed, in the order they were opened, so Back and
 * Forward in the header return to the thread you left (DECISIONS I-2759).
 * A step along the history does not add to it.
 */
export interface ThreadRef {
	machine: string;
	threadId: string;
}

const CAP = 50;

function same(a: ThreadRef | undefined, b: ThreadRef): boolean {
	return Boolean(a && a.machine === b.machine && a.threadId === b.threadId);
}

class ThreadHistory {
	#entries = $state<ThreadRef[]>([]);
	#index = $state(-1);
	/** The entry a Back or Forward step is opening: its own selectThread call must not record. */
	#stepping: ThreadRef | null = null;

	get canBack(): boolean {
		return this.#index > 0;
	}

	get canForward(): boolean {
		return this.#index >= 0 && this.#index < this.#entries.length - 1;
	}

	/** The thread Back opens, for the button's tooltip. */
	get previous(): ThreadRef | undefined {
		return this.#index > 0 ? this.#entries[this.#index - 1] : undefined;
	}

	get next(): ThreadRef | undefined {
		return this.canForward ? this.#entries[this.#index + 1] : undefined;
	}

	record(machine: string, threadId: string): void {
		if (!machine || !threadId) return;
		const ref = { machine, threadId };
		if (this.#stepping && same(this.#stepping, ref)) {
			this.#stepping = null;
			return;
		}
		this.#stepping = null;
		if (same(this.#entries[this.#index], ref)) return;
		const kept = this.#entries.slice(0, this.#index + 1);
		kept.push(ref);
		const trimmed = kept.length > CAP ? kept.slice(kept.length - CAP) : kept;
		this.#entries = trimmed;
		this.#index = trimmed.length - 1;
	}

	/**
	 * Moves one step and returns the thread to open, skipping entries `exists` rejects
	 * (a deleted thread). Returns undefined at either end.
	 */
	step(delta: 1 | -1, exists?: (ref: ThreadRef) => boolean): ThreadRef | undefined {
		let i = this.#index + delta;
		while (i >= 0 && i < this.#entries.length) {
			const ref = this.#entries[i];
			if (!exists || exists(ref)) {
				this.#index = i;
				this.#stepping = ref;
				return ref;
			}
			i += delta;
		}
		return undefined;
	}

	/** Drops a deleted thread from the history. */
	forget(machine: string, threadId: string): void {
		const ref = { machine, threadId };
		const current = this.#entries[this.#index];
		const next = this.#entries.filter((e) => !same(e, ref));
		if (next.length === this.#entries.length) return;
		this.#entries = next;
		this.#index = current && !same(current, ref) ? next.findIndex((e) => same(e, current)) : next.length - 1;
	}

	reset(): void {
		this.#entries = [];
		this.#index = -1;
		this.#stepping = null;
	}
}

export const threadHistory = new ThreadHistory();
