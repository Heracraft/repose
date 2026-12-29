import { describe, expect, it } from 'vitest';
import {
	computeDragAutoScrollVelocity,
	createRailDragAutoScroller,
	type DragScrollDirection
} from './dragAutoScroll';

const RAIL_RECT = { top: 0, bottom: 720, left: 0, right: 264 };
const BODY_RECT = { top: 80, bottom: 660, left: 0, right: 264, height: 580 };

describe('computeDragAutoScrollVelocity', () => {
	it('returns null in the middle of the scroll container', () => {
		const vel = computeDragAutoScrollVelocity({
			clientX: 120,
			clientY: 360,
			bodyRect: BODY_RECT,
			railRect: RAIL_RECT,
			scrollTop: 300,
			scrollHeight: 1600,
			clientHeight: 580
		});
		expect(vel.direction).toBeNull();
		expect(vel.speedPxPerSec).toBe(0);
	});

	it('scrolls up near the top edge and accelerates smoothly as pointer scoots past the top edge into the header', () => {
		const gentle = computeDragAutoScrollVelocity({
			clientX: 120,
			clientY: 120, // 40px inside 56px top edge zone
			bodyRect: BODY_RECT,
			railRect: RAIL_RECT,
			scrollTop: 400,
			scrollHeight: 1600,
			clientHeight: 580
		});
		const fast = computeDragAutoScrollVelocity({
			clientX: 120,
			clientY: 40, // scooted up over the rail header
			bodyRect: BODY_RECT,
			railRect: RAIL_RECT,
			scrollTop: 400,
			scrollHeight: 1600,
			clientHeight: 580
		});
		expect(gentle.direction).toBe('up');
		expect(fast.direction).toBe('up');
		expect(fast.intensity).toBe(1);
		expect(fast.speedPxPerSec).toBeGreaterThan(gentle.speedPxPerSec);
	});

	it('scrolls down near the bottom edge and respects floating bulk bar bottomInset', () => {
		// Without inset: y=580 is 80px above bottom (outside 56px zone) -> null
		const withoutInset = computeDragAutoScrollVelocity({
			clientX: 120,
			clientY: 580,
			bodyRect: BODY_RECT,
			railRect: RAIL_RECT,
			scrollTop: 0,
			scrollHeight: 1600,
			clientHeight: 580,
			bottomInset: 0
		});
		expect(withoutInset.direction).toBeNull();

		// With 52px bulk bar inset: effectiveBottom=608, zone starts at 552 -> y=580 scrolls down
		const withInset = computeDragAutoScrollVelocity({
			clientX: 120,
			clientY: 580,
			bodyRect: BODY_RECT,
			railRect: RAIL_RECT,
			scrollTop: 0,
			scrollHeight: 1600,
			clientHeight: 580,
			bottomInset: 52
		});
		expect(withInset.direction).toBe('down');
		expect(withInset.speedPxPerSec).toBeGreaterThan(0);
	});

	it('stops when already at the scroll boundary or when pointer leaves the rail horizontally', () => {
		expect(
			computeDragAutoScrollVelocity({
				clientX: 120,
				clientY: 90,
				bodyRect: BODY_RECT,
				railRect: RAIL_RECT,
				scrollTop: 0,
				scrollHeight: 1600,
				clientHeight: 580
			}).direction
		).toBeNull();

		expect(
			computeDragAutoScrollVelocity({
				clientX: 120,
				clientY: 650,
				bodyRect: BODY_RECT,
				railRect: RAIL_RECT,
				scrollTop: 1020,
				scrollHeight: 1600,
				clientHeight: 580
			}).direction
		).toBeNull();

		expect(
			computeDragAutoScrollVelocity({
				clientX: 450, // far into chat canvas
				clientY: 90,
				bodyRect: BODY_RECT,
				railRect: RAIL_RECT,
				scrollTop: 300,
				scrollHeight: 1600,
				clientHeight: 580
			}).direction
		).toBeNull();
	});
});

describe('createRailDragAutoScroller', () => {
	it('advances scrollTop smoothly across frames and stops automatically at scrollTop=0', () => {
		let scrollTop = 260;
		const body = {
			get scrollTop() {
				return scrollTop;
			},
			set scrollTop(v: number) {
				scrollTop = v;
			},
			scrollHeight: 1600,
			clientHeight: 580,
			getBoundingClientRect: () => BODY_RECT
		} as unknown as HTMLElement;

		const rail = {
			getBoundingClientRect: () => RAIL_RECT
		} as unknown as HTMLElement;

		let dragActive = true;
		let nowMs = 1000;
		let nextFrameId = 1;
		const pendingFrames = new Map<number, FrameRequestCallback>();
		const dirHistory: DragScrollDirection[] = [];

		const scroller = createRailDragAutoScroller({
			getBodyEl: () => body,
			getRailEl: () => rail,
			isDragActive: () => dragActive,
			onDirectionChange: (d) => dirHistory.push(d),
			requestFrame: (cb) => {
				const id = nextFrameId++;
				pendingFrames.set(id, cb);
				return id;
			},
			cancelFrame: (id) => {
				pendingFrames.delete(id);
			},
			now: () => nowMs
		});

		const flushFrame = (dtMs: number) => {
			nowMs += dtMs;
			const entries = Array.from(pendingFrames.entries());
			pendingFrames.clear();
			for (const [, cb] of entries) cb(nowMs);
		};

		// Scoot pointer into top header while scrolled down
		expect(scroller.updatePointer(100, 30)).toBe('up');
		expect(dirHistory).toEqual(['up']);
		expect(pendingFrames.size).toBe(1);

		// Drive several 16ms frames until scrollTop reaches 0
		for (let i = 0; i < 40 && pendingFrames.size > 0; i++) {
			flushFrame(16);
		}
		expect(scrollTop).toBe(0);
		expect(dirHistory[dirHistory.length - 1]).toBeNull();
		expect(pendingFrames.size).toBe(0);

		// Scoot down to bottom edge
		expect(scroller.updatePointer(100, 655)).toBe('down');
		flushFrame(16);
		expect(scrollTop).toBeGreaterThan(0);

		// Ending drag stops cleanly and clears direction
		dragActive = false;
		scroller.stop();
		expect(dirHistory[dirHistory.length - 1]).toBeNull();
		expect(pendingFrames.size).toBe(0);
	});
});
