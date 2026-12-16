// Reactive registry for component-local overlays (lightboxes, action sheets, dialogs)
// so Workspace shallow routing can push a history entry on open and dismiss cleanly on Back.

interface TransientEntry {
	id: number;
	onDismiss: () => void;
}

const MAX_TRANSIENT_OVERLAYS = 16;

class TransientOverlayRegistry {
	#stack: TransientEntry[] = [];
	#seq = 1;
	#topId = $state<number | null>(null);
	#depth = $state<number>(0);

	get topId(): number | null {
		return this.#topId;
	}

	get depth(): number {
		return this.#depth;
	}

	register(onDismiss: () => void): () => void {
		const id = this.#seq++;
		this.#stack.push({ id, onDismiss });
		if (this.#stack.length > MAX_TRANSIENT_OVERLAYS) {
			this.#stack.shift();
		}
		this.#topId = id;
		this.#depth = this.#stack.length;

		let removed = false;
		return () => {
			if (removed) return;
			removed = true;
			const idx = this.#stack.findIndex((entry) => entry.id === id);
			if (idx >= 0) {
				this.#stack.splice(idx, 1);
			}
			this.#topId = this.#stack.length > 0 ? this.#stack[this.#stack.length - 1].id : null;
			this.#depth = this.#stack.length;
		};
	}

	/**
	 * Dismisses any transient overlays registered above `targetId` (or all when `targetId === null`).
	 * Called on browser Back/popstate when restoring a history state beneath the overlay.
	 */
	dismissAbove(targetId: number | null): void {
		const toDismiss: TransientEntry[] = [];
		for (let i = this.#stack.length - 1; i >= 0; i -= 1) {
			const entry = this.#stack[i];
			if (targetId !== null && entry.id <= targetId) break;
			toDismiss.push(entry);
		}
		if (toDismiss.length === 0) return;
		this.#stack = this.#stack.filter((e) => targetId !== null && e.id <= targetId);
		this.#topId = this.#stack.length > 0 ? this.#stack[this.#stack.length - 1].id : null;
		this.#depth = this.#stack.length;
		for (const entry of toDismiss) {
			try {
				entry.onDismiss();
			} catch {
				// Ignore teardown races if the component already unmounted.
			}
		}
	}

	reset(): void {
		this.#stack = [];
		this.#topId = null;
		this.#depth = 0;
	}
}

export const transientOverlayRegistry = new TransientOverlayRegistry();
