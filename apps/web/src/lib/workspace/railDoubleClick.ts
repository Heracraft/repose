/**
 * A double-click on a rail row keeps that thread's tab. The first click selects the thread, and
 * the rail can move under the pointer before the second one lands (a row that showed only
 * because it was selected goes, a section grows). So the pair is decided by time and by where
 * the pointer is, never by what the second click happens to hit.
 */
export const RAIL_DOUBLE_MS = 450;
export const RAIL_DOUBLE_PX = 6;

export interface RailClick {
	machine: string;
	threadId: string;
	/** The click's `timeStamp`. */
	at: number;
	x: number;
	y: number;
	/** The pair is complete: a third click in the same place does nothing either. */
	kept?: boolean;
}

/** True when a click at (x, y) is the second of a pair that `first` began. */
export function completesRailDoubleClick(
	first: RailClick | null,
	at: number,
	x: number,
	y: number
): first is RailClick {
	if (!first) return false;
	const dt = at - first.at;
	if (dt < 0 || dt > RAIL_DOUBLE_MS) return false;
	return Math.hypot(x - first.x, y - first.y) <= RAIL_DOUBLE_PX;
}
