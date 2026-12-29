// Where a context menu and its submenus go. Pure numbers in, numbers out: the
// component measures, this file decides, and the tests beside it need no DOM.

export interface Point {
	x: number;
	y: number;
}

export interface Size {
	width: number;
	height: number;
}

export interface Box {
	left: number;
	top: number;
	right: number;
	bottom: number;
}

/** The gap a menu keeps from every edge of the window. */
export const CONTEXT_MENU_MARGIN = 8;
/** The gap between a menu and the submenu beside it. */
export const SUBMENU_GAP = 2;
/** A submenu rises by its own padding and border, so its first row lines up with the row that opened it. */
export const SUBMENU_RISE = 5;

export interface MenuPlacement {
	left: number;
	top: number;
	/** The most the menu may measure. Past it the menu scrolls. */
	maxHeight: number;
	maxWidth: number;
	/** The menu opens to the left of the pointer. */
	flipX: boolean;
	/** The menu opens above the pointer. */
	flipY: boolean;
}

export interface SubmenuPlacement {
	left: number;
	top: number;
	maxHeight: number;
	maxWidth: number;
	side: 'left' | 'right';
}

function clamp(value: number, min: number, max: number): number {
	return Math.min(Math.max(value, min), Math.max(min, max));
}

/** The room between the margins. Never negative, for a window smaller than two margins. */
export function menuMaxHeight(viewport: Size, margin = CONTEXT_MENU_MARGIN): number {
	return Math.max(0, viewport.height - margin * 2);
}

export function menuMaxWidth(viewport: Size, margin = CONTEXT_MENU_MARGIN): number {
	return Math.max(0, viewport.width - margin * 2);
}

/**
 * A menu at the pointer: its top left corner on the point. Where it would
 * cross the right or bottom edge it opens the other way, and where neither way
 * fits it slides along the edge until it does.
 */
export function placeContextMenu(
	anchor: Point,
	menu: Size,
	viewport: Size,
	margin = CONTEXT_MENU_MARGIN
): MenuPlacement {
	const maxHeight = menuMaxHeight(viewport, margin);
	const maxWidth = menuMaxWidth(viewport, margin);
	const width = Math.min(menu.width, maxWidth);
	const height = Math.min(menu.height, maxHeight);

	const minLeft = margin;
	const maxLeft = viewport.width - margin - width;
	const minTop = margin;
	const maxTop = viewport.height - margin - height;

	let left = anchor.x;
	let flipX = false;
	if (left > maxLeft) {
		if (anchor.x - width >= minLeft) {
			left = anchor.x - width;
			flipX = true;
		} else {
			left = maxLeft;
		}
	}

	let top = anchor.y;
	let flipY = false;
	if (top > maxTop) {
		if (anchor.y - height >= minTop) {
			top = anchor.y - height;
			flipY = true;
		} else {
			top = maxTop;
		}
	}

	return {
		left: Math.round(clamp(left, minLeft, maxLeft)),
		top: Math.round(clamp(top, minTop, maxTop)),
		maxHeight,
		maxWidth,
		flipX,
		flipY
	};
}

/**
 * A submenu beside the row that opened it: to the right, or to the left where
 * the right has no room, or on the wider side where neither has. It never
 * leaves the window, top or bottom.
 */
export function placeSubmenu(
	row: Box,
	submenu: Size,
	viewport: Size,
	opts: { margin?: number; gap?: number; rise?: number; prefer?: 'left' | 'right' } = {}
): SubmenuPlacement {
	const margin = opts.margin ?? CONTEXT_MENU_MARGIN;
	const gap = opts.gap ?? SUBMENU_GAP;
	const rise = opts.rise ?? SUBMENU_RISE;
	const prefer = opts.prefer ?? 'right';

	const maxHeight = menuMaxHeight(viewport, margin);
	const maxWidth = menuMaxWidth(viewport, margin);
	const width = Math.min(submenu.width, maxWidth);
	const height = Math.min(submenu.height, maxHeight);

	const rightLeft = row.right + gap;
	const leftLeft = row.left - gap - width;
	const fitsRight = rightLeft + width <= viewport.width - margin;
	const fitsLeft = leftLeft >= margin;

	let side: 'left' | 'right';
	if (fitsRight && fitsLeft) side = prefer;
	else if (fitsRight) side = 'right';
	else if (fitsLeft) side = 'left';
	else side = viewport.width - margin - row.right >= row.left - margin ? 'right' : 'left';

	const left = clamp(side === 'right' ? rightLeft : leftLeft, margin, viewport.width - margin - width);
	const top = clamp(row.top - rise, margin, viewport.height - margin - height);

	return { left: Math.round(left), top: Math.round(top), maxHeight, maxWidth, side };
}

function cross(a: Point, b: Point, c: Point): number {
	return (b.x - a.x) * (c.y - a.y) - (b.y - a.y) * (c.x - a.x);
}

/** True when `p` is inside the triangle, edges included. */
export function pointInTriangle(p: Point, a: Point, b: Point, c: Point): boolean {
	const d1 = cross(a, b, p);
	const d2 = cross(b, c, p);
	const d3 = cross(c, a, p);
	const neg = d1 < 0 || d2 < 0 || d3 < 0;
	const pos = d1 > 0 || d2 > 0 || d3 > 0;
	return !(neg && pos);
}

/**
 * True while the pointer travels towards an open submenu. The triangle runs
 * from where the pointer was to the two near corners of the submenu: a pointer
 * inside it is on its way there, so the rows it crosses must not take over.
 */
export function isAimingAtSubmenu(from: Point, to: Point, submenu: Box, tolerance = 4): boolean {
	const toRight = submenu.left >= from.x;
	const toLeft = submenu.right <= from.x;
	if (!toRight && !toLeft) return false;
	// The pointer has to move towards the submenu, not away from it or straight along the rows.
	if (toRight ? to.x <= from.x : to.x >= from.x) return false;
	const nearX = toRight ? submenu.left : submenu.right;
	return pointInTriangle(
		to,
		from,
		{ x: nearX, y: submenu.top - tolerance },
		{ x: nearX, y: submenu.bottom + tolerance }
	);
}
