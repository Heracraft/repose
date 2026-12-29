import { describe, expect, it } from 'vitest';
import {
	CONTEXT_MENU_MARGIN,
	SUBMENU_GAP,
	SUBMENU_RISE,
	isAimingAtSubmenu,
	menuMaxHeight,
	menuMaxWidth,
	placeContextMenu,
	placeSubmenu,
	pointInTriangle
} from './contextMenuPosition';

const VIEWPORT = { width: 1440, height: 900 };
const MENU = { width: 220, height: 300 };
const M = CONTEXT_MENU_MARGIN;

describe('placeContextMenu', () => {
	it('opens down and right of the pointer where there is room', () => {
		const at = placeContextMenu({ x: 400, y: 200 }, MENU, VIEWPORT);
		expect(at).toMatchObject({ left: 400, top: 200, flipX: false, flipY: false });
	});

	it('opens to the left of the pointer at the right edge', () => {
		const at = placeContextMenu({ x: 1400, y: 200 }, MENU, VIEWPORT);
		expect(at.flipX).toBe(true);
		expect(at.left).toBe(1400 - MENU.width);
		expect(at.top).toBe(200);
	});

	it('opens above the pointer at the bottom edge', () => {
		const at = placeContextMenu({ x: 400, y: 880 }, MENU, VIEWPORT);
		expect(at.flipY).toBe(true);
		expect(at.top).toBe(880 - MENU.height);
	});

	it('opens up and left in the bottom right corner', () => {
		const at = placeContextMenu({ x: 1435, y: 895 }, MENU, VIEWPORT);
		expect(at).toMatchObject({ flipX: true, flipY: true });
		expect(at.left + MENU.width).toBeLessThanOrEqual(VIEWPORT.width - M);
		expect(at.top + MENU.height).toBeLessThanOrEqual(VIEWPORT.height - M);
	});

	it('keeps the margin from the left and top edges', () => {
		const at = placeContextMenu({ x: 0, y: 0 }, MENU, VIEWPORT);
		expect(at.left).toBe(M);
		expect(at.top).toBe(M);
	});

	it('slides along the edge where the menu fits neither above nor below', () => {
		const tall = { width: 220, height: 700 };
		const at = placeContextMenu({ x: 400, y: 450 }, tall, VIEWPORT);
		expect(at.flipY).toBe(false);
		expect(at.top).toBe(VIEWPORT.height - M - tall.height);
	});

	it('slides along the edge where the menu fits neither left nor right', () => {
		const narrow = { width: 320, height: 568 };
		const at = placeContextMenu({ x: 200, y: 100 }, { width: 260, height: 200 }, narrow);
		expect(at.flipX).toBe(false);
		expect(at.left).toBe(narrow.width - M - 260);
	});

	it('caps a menu taller than the window and pins it to the top margin', () => {
		const at = placeContextMenu({ x: 400, y: 600 }, { width: 220, height: 2000 }, VIEWPORT);
		expect(at.maxHeight).toBe(VIEWPORT.height - M * 2);
		expect(at.top).toBe(M);
	});

	it('caps a menu wider than the window', () => {
		const phone = { width: 240, height: 500 };
		const at = placeContextMenu({ x: 100, y: 100 }, { width: 276, height: 200 }, phone);
		expect(at.maxWidth).toBe(phone.width - M * 2);
		expect(at.left).toBe(M);
	});

	it('never places a menu outside the window, for any pointer', () => {
		for (const x of [-50, 0, 7, 720, 1433, 1440, 2000]) {
			for (const y of [-50, 0, 7, 450, 893, 900, 2000]) {
				const at = placeContextMenu({ x, y }, MENU, VIEWPORT);
				expect(at.left).toBeGreaterThanOrEqual(M);
				expect(at.top).toBeGreaterThanOrEqual(M);
				expect(at.left + MENU.width).toBeLessThanOrEqual(VIEWPORT.width - M);
				expect(at.top + MENU.height).toBeLessThanOrEqual(VIEWPORT.height - M);
			}
		}
	});

	it('gives whole pixels', () => {
		const at = placeContextMenu({ x: 400.4, y: 200.6 }, MENU, VIEWPORT);
		expect(Number.isInteger(at.left)).toBe(true);
		expect(Number.isInteger(at.top)).toBe(true);
	});

	it('takes another margin', () => {
		const at = placeContextMenu({ x: 0, y: 0 }, MENU, VIEWPORT, 20);
		expect(at.left).toBe(20);
		expect(at.maxHeight).toBe(VIEWPORT.height - 40);
	});

	it('answers for a window smaller than two margins', () => {
		expect(menuMaxHeight({ width: 10, height: 10 })).toBe(0);
		expect(menuMaxWidth({ width: 10, height: 10 })).toBe(0);
		const at = placeContextMenu({ x: 5, y: 5 }, MENU, { width: 10, height: 10 });
		expect(at.left).toBe(M);
		expect(at.top).toBe(M);
	});
});

describe('placeSubmenu', () => {
	const SUB = { width: 200, height: 240 };
	// The band of a row: as wide as its menu, as tall as the row.
	const row = (left: number, top: number) => ({
		left,
		right: left + 220,
		top,
		bottom: top + 28
	});

	it('stands to the right of the row, raised so the first rows line up', () => {
		const at = placeSubmenu(row(400, 300), SUB, VIEWPORT);
		expect(at.side).toBe('right');
		expect(at.left).toBe(620 + SUBMENU_GAP);
		expect(at.top).toBe(300 - SUBMENU_RISE);
	});

	it('moves to the left where the right has no room', () => {
		const at = placeSubmenu(row(1150, 300), SUB, VIEWPORT);
		expect(at.side).toBe('left');
		expect(at.left).toBe(1150 - SUBMENU_GAP - SUB.width);
	});

	it('keeps to the side its parent took when both sides have room', () => {
		const at = placeSubmenu(row(600, 300), SUB, VIEWPORT, { prefer: 'left' });
		expect(at.side).toBe('left');
	});

	it('leaves the preferred side when it has no room', () => {
		const at = placeSubmenu(row(100, 300), SUB, VIEWPORT, { prefer: 'left' });
		expect(at.side).toBe('right');
	});

	it('takes the wider side and stays in the window when neither side fits', () => {
		const narrow = { width: 360, height: 640 };
		const band = { left: 40, right: 260, top: 200, bottom: 228 };
		const at = placeSubmenu(band, SUB, narrow);
		expect(at.side).toBe('right');
		expect(at.left).toBe(narrow.width - M - SUB.width);
	});

	it('moves up at the bottom edge', () => {
		const at = placeSubmenu(row(400, 860), SUB, VIEWPORT);
		expect(at.top).toBe(VIEWPORT.height - M - SUB.height);
	});

	it('keeps the margin at the top edge', () => {
		const at = placeSubmenu(row(400, 2), SUB, VIEWPORT);
		expect(at.top).toBe(M);
	});

	it('caps a submenu taller than the window', () => {
		const at = placeSubmenu(row(400, 300), { width: 200, height: 3000 }, VIEWPORT);
		expect(at.maxHeight).toBe(VIEWPORT.height - M * 2);
		expect(at.top).toBe(M);
	});
});

describe('the path to a submenu', () => {
	const SUB = { left: 300, right: 500, top: 100, bottom: 340 };

	it('finds a point inside a triangle and on its edge', () => {
		const a = { x: 0, y: 0 };
		const b = { x: 10, y: 0 };
		const c = { x: 0, y: 10 };
		expect(pointInTriangle({ x: 2, y: 2 }, a, b, c)).toBe(true);
		expect(pointInTriangle({ x: 5, y: 0 }, a, b, c)).toBe(true);
		expect(pointInTriangle({ x: 8, y: 8 }, a, b, c)).toBe(false);
	});

	it('holds while the pointer moves diagonally towards the submenu', () => {
		expect(isAimingAtSubmenu({ x: 200, y: 120 }, { x: 230, y: 150 }, SUB)).toBe(true);
	});

	it('lets go when the pointer moves straight down the rows', () => {
		expect(isAimingAtSubmenu({ x: 200, y: 120 }, { x: 200, y: 150 }, SUB)).toBe(false);
	});

	it('lets go when the pointer moves away from the submenu', () => {
		expect(isAimingAtSubmenu({ x: 200, y: 120 }, { x: 180, y: 125 }, SUB)).toBe(false);
	});

	it('lets go when the pointer heads past the end of the submenu', () => {
		expect(isAimingAtSubmenu({ x: 200, y: 330 }, { x: 205, y: 420 }, SUB)).toBe(false);
	});

	it('holds for a submenu on the left', () => {
		const left = { left: 20, right: 180, top: 100, bottom: 340 };
		expect(isAimingAtSubmenu({ x: 260, y: 120 }, { x: 240, y: 140 }, left)).toBe(true);
		expect(isAimingAtSubmenu({ x: 260, y: 120 }, { x: 280, y: 140 }, left)).toBe(false);
	});

	it('does not hold once the pointer is over the submenu', () => {
		expect(isAimingAtSubmenu({ x: 350, y: 120 }, { x: 360, y: 130 }, SUB)).toBe(false);
	});
});
