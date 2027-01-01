import { beforeEach, describe, expect, it } from 'vitest';
import {
	captureScrollAnchor,
	computePrependScrollTop,
	firstDomTurnId,
	forgetScroll,
	measurePrependAnchor,
	recallScroll,
	rememberScroll,
	resolveScrollRestoreTop,
	scrollKey,
	shouldUnpinOnScroll
} from './scrollMemory';

function makeRect(top: number, height: number, width = 720): DOMRect {
	return {
		x: 0,
		y: top,
		top,
		left: 0,
		right: width,
		bottom: top + height,
		width,
		height,
		toJSON: () => ({})
	} as DOMRect;
}

function makeMockTimeline(
	turns: Array<{ id: string; height: number }>,
	opts?: { clientHeight?: number; scrollTop?: number; topPadding?: number }
): {
	el: HTMLDivElement;
	setScrollTop: (v: number) => void;
	prependTurns: (older: Array<{ id: string; height: number }>, browserAnchored?: boolean) => void;
	resizeTurn: (id: string, nextHeight: number) => void;
} {
	const clientHeight = opts?.clientHeight ?? 800;
	const topPadding = opts?.topPadding ?? 0;
	let currentScrollTop = opts?.scrollTop ?? 0;
	let items = turns.map((t) => ({ ...t }));

	const el = document.createElement('div');
	Object.defineProperty(el, 'clientHeight', { get: () => clientHeight, configurable: true });
	Object.defineProperty(el, 'scrollHeight', {
		get: () => topPadding + items.reduce((sum, t) => sum + t.height, 0),
		configurable: true
	});
	Object.defineProperty(el, 'scrollTop', {
		get: () => currentScrollTop,
		set: (v: number) => {
			const max = Math.max(0, el.scrollHeight - clientHeight);
			currentScrollTop = Math.max(0, Math.min(max, v));
		},
		configurable: true
	});
	el.getBoundingClientRect = () => makeRect(0, clientHeight);

	const rebuild = () => {
		el.innerHTML = '';
		for (const item of items) {
			const node = document.createElement('article');
			node.dataset.turnId = item.id;
			node.getBoundingClientRect = () => {
				let offset = topPadding;
				for (const cur of items) {
					if (cur.id === item.id) break;
					offset += cur.height;
				}
				return makeRect(offset - currentScrollTop, item.height);
			};
			el.appendChild(node);
		}
	};
	rebuild();

	return {
		el,
		setScrollTop: (v: number) => {
			el.scrollTop = v;
		},
		prependTurns: (older, browserAnchored = false) => {
			const added = older.reduce((sum, t) => sum + t.height, 0);
			items = [...older.map((t) => ({ ...t })), ...items];
			if (browserAnchored) {
				currentScrollTop += added;
			}
			rebuild();
		},
		resizeTurn: (id, nextHeight) => {
			items = items.map((t) => (t.id === id ? { ...t, height: nextHeight } : t));
			rebuild();
		}
	};
}

describe('scrollMemory', () => {
	beforeEach(() => forgetScroll());

	it('recalls the place a thread was left', () => {
		const key = scrollKey('tally', 't1');
		rememberScroll(key, { scrollTop: 420, pinnedToBottom: false });
		expect(recallScroll(key)).toEqual({ scrollTop: 420, pinnedToBottom: false });
		expect(recallScroll(scrollKey('tally', 't2'))).toBeUndefined();
	});

	it('has no key without a machine and a thread', () => {
		expect(scrollKey(undefined, 't1')).toBeNull();
		rememberScroll(null, { scrollTop: 1, pinnedToBottom: false });
		expect(recallScroll(null)).toBeUndefined();
	});

	it('drops the least recently touched thread past 64', () => {
		for (let i = 0; i < 64; i += 1) {
			rememberScroll(`m::t${i}`, { scrollTop: i, pinnedToBottom: false });
		}
		// Touch the oldest, so the second oldest goes when one more arrives.
		expect(recallScroll('m::t0')?.scrollTop).toBe(0);
		rememberScroll('m::t64', { scrollTop: 64, pinnedToBottom: true });
		expect(recallScroll('m::t0')).toBeDefined();
		expect(recallScroll('m::t1')).toBeUndefined();
	});

	it('captures the topmost visible turn and restores it accurately even after turns prepend or folds collapse', () => {
		const mock = makeMockTimeline(
			[
				{ id: 't10', height: 600 },
				{ id: 't11', height: 500 },
				{ id: 't12', height: 500 },
				{ id: 't13', height: 500 }
			],
			{ clientHeight: 800, scrollTop: 720 }
		);

		// At scrollTop=720: t10 is [0..600], t11 starts at 600 -> 120px into t11.
		expect(firstDomTurnId(mock.el)).toBe('t10');
		const anchor = captureScrollAnchor(mock.el);
		expect(anchor).toEqual({ anchorTurnId: 't11', anchorOffset: 120 });

		const saved = {
			scrollTop: mock.el.scrollTop,
			pinnedToBottom: false,
			fromTurn: 't10',
			...anchor
		};

		// Prepend 3 older turns (+1500px) and collapse t10 (-400px): raw scrollTop=720 would land 1100px too high!
		mock.prependTurns([
			{ id: 't7', height: 500 },
			{ id: 't8', height: 500 },
			{ id: 't9', height: 500 }
		]);
		mock.resizeTurn('t10', 200);
		mock.setScrollTop(0);

		const resolved = resolveScrollRestoreTop(mock.el, saved);
		// New top of t11 is 500+500+500+200 = 1700; + 120 offset = 1820.
		expect(resolved).toEqual({ top: 1820, anchored: true, waitingForAnchor: false });
	});

	it('handles negative anchorOffset when a turn starts below viewport top (e.g. TriggerOriginCard)', () => {
		const mock = makeMockTimeline(
			[
				{ id: 't0', height: 400 },
				{ id: 't1', height: 600 }
			],
			{ clientHeight: 800, scrollTop: 0, topPadding: 120 }
		);

		const anchor = captureScrollAnchor(mock.el);
		expect(anchor).toEqual({ anchorTurnId: 't0', anchorOffset: -120 });

		mock.setScrollTop(200);
		const resolved = resolveScrollRestoreTop(mock.el, {
			scrollTop: 0,
			pinnedToBottom: false,
			...anchor
		});
		expect(resolved).toEqual({ top: 0, anchored: true, waitingForAnchor: false });
	});

	it('reports waitingForAnchor when the saved anchor turn is still a stub not yet in the DOM', () => {
		const mock = makeMockTimeline(
			[
				{ id: 't17', height: 400 },
				{ id: 't18', height: 400 },
				{ id: 't19', height: 400 }
			],
			{ clientHeight: 800, scrollTop: 0 }
		);

		const resolved = resolveScrollRestoreTop(mock.el, {
			scrollTop: 3200,
			pinnedToBottom: false,
			fromTurn: 't4',
			anchorTurnId: 't5',
			anchorOffset: 80
		});
		expect(resolved.waitingForAnchor).toBe(true);
		expect(resolved.anchored).toBe(false);
	});

	it('compensates prepend scroll without double-shifting when browser scroll anchoring already ran', () => {
		// Case 1: browser did NOT anchor (Safari, Firefox, or scrollTop === 0)
		const unanchored = makeMockTimeline(
			[
				{ id: 't10', height: 500 },
				{ id: 't11', height: 500 },
				{ id: 't12', height: 500 }
			],
			{ clientHeight: 800, scrollTop: 150 }
		);
		const snap1 = measurePrependAnchor(unanchored.el);
		unanchored.prependTurns(
			[
				{ id: 't8', height: 400 },
				{ id: 't9', height: 600 }
			],
			false
		);
		expect(computePrependScrollTop(unanchored.el, snap1)).toBe(1150);

		// Case 2: browser scroll anchoring ALREADY shifted scrollTop by +1000
		const anchored = makeMockTimeline(
			[
				{ id: 't10', height: 500 },
				{ id: 't11', height: 500 },
				{ id: 't12', height: 500 }
			],
			{ clientHeight: 800, scrollTop: 150 }
		);
		const snap2 = measurePrependAnchor(anchored.el);
		anchored.prependTurns(
			[
				{ id: 't8', height: 400 },
				{ id: 't9', height: 600 }
			],
			true
		);
		// Must stay at 1150, NOT double-shift to 2150!
		expect(computePrependScrollTop(anchored.el, snap2)).toBe(1150);
	});

	it('never unpins on content growth or viewport shrink, but unpins immediately on upward scroll', () => {
		// Content grew (+200px) while pinned: scrollTop stayed at 1000, dist became 200 -> stay pinned!
		expect(
			shouldUnpinOnScroll({
				wasPinned: true,
				dist: 200,
				maxScroll: 1200,
				drawnFrom: 0,
				scrollTop: 1000,
				lastPinnedScrollTop: 1000,
				recentUserScrollUp: false,
				editing: false
			})
		).toBe(false);

		// User scrolled up from 1000 to 900 -> unpin immediately!
		expect(
			shouldUnpinOnScroll({
				wasPinned: true,
				dist: 100,
				maxScroll: 1000,
				drawnFrom: 0,
				scrollTop: 900,
				lastPinnedScrollTop: 1000,
				recentUserScrollUp: false,
				editing: false
			})
		).toBe(true);

		// Short tail (maxScroll < 220) with older turns still above (drawnFrom > 0): user scrolls up -> unpin!
		expect(
			shouldUnpinOnScroll({
				wasPinned: true,
				dist: 150,
				maxScroll: 150,
				drawnFrom: 12,
				scrollTop: 0,
				lastPinnedScrollTop: 150,
				recentUserScrollUp: true,
				editing: false
			})
		).toBe(true);

		// Short thread with ALL turns drawn (drawnFrom === 0, maxScroll < 220) -> stay pinned.
		expect(
			shouldUnpinOnScroll({
				wasPinned: true,
				dist: 150,
				maxScroll: 150,
				drawnFrom: 0,
				scrollTop: 0,
				lastPinnedScrollTop: 150,
				recentUserScrollUp: true,
				editing: false
			})
		).toBe(false);
	});
});
