/**
 * Where each thread's timeline was left, so coming back to a thread shows the
 * place you were reading and not its last message (DECISIONS I-2759).
 * A small LRU: the least recently touched thread goes first.
 */
export interface ScrollPlace {
	scrollTop: number;
	pinnedToBottom: boolean;
	/** The oldest turn that was on the page: scrollTop counts from its top (fallback). */
	fromTurn?: string;
	/** The topmost visible turn in the viewport, immune to prepending older turns above it. */
	anchorTurnId?: string;
	/** Viewport top minus anchorTurn's top inside the scroller (px). */
	anchorOffset?: number;
}

export interface ScrollAnchor {
	anchorTurnId: string;
	anchorOffset: number;
}

export interface PrependSnapshot {
	anchorTurnId?: string;
	beforeViewportTop: number;
	scrollTop: number;
	scrollHeight: number;
}

export interface ResolvedRestore {
	top: number;
	anchored: boolean;
	waitingForAnchor: boolean;
}

export interface UnpinDecisionInput {
	wasPinned: boolean;
	dist: number;
	maxScroll: number;
	drawnFrom: number;
	scrollTop: number;
	lastPinnedScrollTop: number;
	recentUserScrollUp: boolean;
	editing: boolean;
}

const CAP = 64;
const places = new Map<string, ScrollPlace>();

export function scrollKey(machine: string | undefined, threadId: string | undefined): string | null {
	return machine && threadId ? `${machine}::${threadId}` : null;
}

export function rememberScroll(key: string | null, place: ScrollPlace): void {
	if (!key) return;
	places.delete(key);
	places.set(key, place);
	if (places.size > CAP) {
		const oldest = places.keys().next().value;
		if (oldest !== undefined) places.delete(oldest);
	}
}

export function recallScroll(key: string | null): ScrollPlace | undefined {
	if (!key) return undefined;
	const place = places.get(key);
	if (place) {
		places.delete(key);
		places.set(key, place);
	}
	return place;
}

export function forgetScroll(key?: string | null): void {
	if (key) places.delete(key);
	else if (key === undefined) places.clear();
}

export function findTurnElement(container: HTMLElement, turnId: string): HTMLElement | null {
	if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
		return container.querySelector<HTMLElement>(`[data-turn-id="${CSS.escape(turnId)}"]`);
	}
	for (const el of container.querySelectorAll<HTMLElement>('[data-turn-id]')) {
		if (el.dataset.turnId === turnId) return el;
	}
	return null;
}

export function firstDomTurnId(container: HTMLElement): string | undefined {
	return container.querySelector<HTMLElement>('[data-turn-id]')?.dataset.turnId || undefined;
}

/**
 * Captures the topmost visible turn relative to the scroll container's top edge.
 * Returns undefined when layout geometry is unavailable (e.g. hidden or unlaid-out container).
 */
export function captureScrollAnchor(container: HTMLElement): ScrollAnchor | undefined {
	const containerRect = container.getBoundingClientRect();
	if (containerRect.height <= 0) return undefined;
	const turnEls = container.querySelectorAll<HTMLElement>('[data-turn-id]');
	let lastVisible: { id: string; rect: DOMRect } | undefined;
	for (const el of turnEls) {
		const id = el.dataset.turnId;
		if (!id) continue;
		const rect = el.getBoundingClientRect();
		if (rect.height === 0 && rect.width === 0) continue;
		lastVisible = { id, rect };
		if (rect.bottom > containerRect.top + 1) {
			return {
				anchorTurnId: id,
				anchorOffset: Math.round(containerRect.top - rect.top)
			};
		}
	}
	if (lastVisible) {
		return {
			anchorTurnId: lastVisible.id,
			anchorOffset: Math.round(containerRect.top - lastVisible.rect.top)
		};
	}
	return undefined;
}

/**
 * Resolves the target scrollTop to restore `place` inside `container`.
 * Prefers the anchored turn element so prepended turns, collapsed folds, or
 * pane width changes never shift the restored reading position.
 */
export function resolveScrollRestoreTop(container: HTMLElement, place: ScrollPlace): ResolvedRestore {
	const maxScroll = Math.max(0, container.scrollHeight - container.clientHeight);
	const fallbackTop = Math.max(0, Math.min(maxScroll, place.scrollTop));
	if (!place.anchorTurnId) {
		return { top: fallbackTop, anchored: false, waitingForAnchor: false };
	}
	const turnEl = findTurnElement(container, place.anchorTurnId);
	if (!turnEl) {
		return { top: fallbackTop, anchored: false, waitingForAnchor: true };
	}
	const containerRect = container.getBoundingClientRect();
	const turnRect = turnEl.getBoundingClientRect();
	if (containerRect.height > 0 && (turnRect.height > 0 || turnRect.width > 0)) {
		const turnTop = turnRect.top - containerRect.top + container.scrollTop;
		const rawTop = turnTop + (place.anchorOffset ?? 0);
		return {
			top: Math.max(0, Math.min(maxScroll, rawTop)),
			anchored: true,
			waitingForAnchor: false
		};
	}
	return { top: fallbackTop, anchored: true, waitingForAnchor: false };
}

/**
 * Records the visible turn position immediately before older turns prepend above the viewport.
 */
export function measurePrependAnchor(container: HTMLElement): PrependSnapshot {
	const anchor = captureScrollAnchor(container);
	const turnEl = anchor ? findTurnElement(container, anchor.anchorTurnId) : null;
	return {
		anchorTurnId: anchor?.anchorTurnId,
		beforeViewportTop: turnEl ? turnEl.getBoundingClientRect().top : 0,
		scrollTop: container.scrollTop,
		scrollHeight: container.scrollHeight
	};
}

/**
 * Computes the scrollTop that keeps the anchored turn at the exact same viewport y after
 * older turns prepend above it. Automatically avoids double-compensation if the browser's
 * native scroll anchoring already shifted scrollTop.
 */
export function computePrependScrollTop(container: HTMLElement, snapshot: PrependSnapshot): number {
	const maxScroll = Math.max(0, container.scrollHeight - container.clientHeight);
	if (snapshot.anchorTurnId) {
		const turnEl = findTurnElement(container, snapshot.anchorTurnId);
		if (turnEl) {
			const containerRect = container.getBoundingClientRect();
			const turnRect = turnEl.getBoundingClientRect();
			if (containerRect.height > 0 && (turnRect.height > 0 || turnRect.width > 0)) {
				const delta = turnRect.top - snapshot.beforeViewportTop;
				return Math.max(0, Math.min(maxScroll, container.scrollTop + delta));
			}
		}
	}
	return Math.max(0, Math.min(maxScroll, snapshot.scrollTop + (container.scrollHeight - snapshot.scrollHeight)));
}

/**
 * Decides whether a scroll event should unpin the timeline from the bottom.
 * Content growth or viewport shrink (composer/terminal/streaming/diagrams) never
 * decreases scrollTop, so it must not falsely unpin a user who did not scroll up.
 */
export function shouldUnpinOnScroll(input: UnpinDecisionInput): boolean {
	if (input.editing) return true;
	if (input.drawnFrom === 0 && input.maxScroll < 220) return false;
	if (input.dist <= 48) return false;
	if (!input.wasPinned) return true;
	return input.recentUserScrollUp || input.scrollTop < input.lastPinnedScrollTop - 2;
}
