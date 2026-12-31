/**
 * Where each thread's timeline was left, so coming back to a thread shows the
 * place you were reading and not its last message (DECISIONS I-2759).
 * A small LRU: the least recently touched thread goes first.
 */
export interface ScrollPlace {
	scrollTop: number;
	pinnedToBottom: boolean;
	/** The oldest turn that was on the page: scrollTop counts from its top. */
	fromTurn?: string;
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
