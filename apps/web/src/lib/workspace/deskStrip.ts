/**
 * Which desk tabs stand in the header's row and which wait behind `+N`. Pure arithmetic over
 * widths, so the promise "the row never runs over" is a test and not a look.
 */

export interface StripPlan {
	/** How many tabs the row holds while a tab is shown. The model keeps that many in front. */
	capacity: number;
	/** Places, in the set's order, of the tabs in the row. */
	strip: number[];
	/** Places of the tabs behind the count. */
	hidden: number[];
}

/** How many tabs fit from the front, with room kept for the count when one does not. */
function fits(widths: readonly number[], room: number, moreW: number): number {
	let all = 0;
	for (const w of widths) all += w;
	if (all <= room) return widths.length;
	let n = 0;
	let used = 0;
	while (n < widths.length && used + widths[n] <= room - moreW) {
		used += widths[n];
		n += 1;
	}
	return n;
}

/**
 * `shown` is the place of the shown tab, or -1. `pageW` is the width of a title that is no
 * tab's (Workspace settings, Goals, New thread) and stands after the tabs: it takes its room
 * from the end of the row, so no tab moves. `capacity` leaves it out, since a tab you open
 * from a page takes the page's room back.
 */
export function planStrip(
	widths: readonly number[],
	opts: { stripW: number; moreW: number; shown: number; pageW: number }
): StripPlan {
	const { stripW, moreW, shown, pageW } = opts;
	const all = widths.map((_, i) => i);
	// Not measured yet: everything is drawn once, and the first measure sorts it out.
	if (stripW <= 0 || widths.length === 0) return { capacity: widths.length, strip: all, hidden: [] };

	const capacity = Math.max(1, fits(widths, stripW, moreW));
	if (pageW > 0) {
		const n = fits(widths, stripW - pageW, moreW);
		return { capacity, strip: all.slice(0, n), hidden: all.slice(n) };
	}

	let strip = all.slice(0, capacity);
	let hidden = all.slice(capacity);
	if (shown < capacity) return { capacity, strip, hidden };

	// The window got narrower under the shown tab: it takes the row's end for now, and the tabs
	// it needs the room of go behind the count.
	hidden = hidden.filter((i) => i !== shown);
	let used = 0;
	for (const i of strip) used += widths[i];
	const out: number[] = [];
	while (strip.length > 0 && used + widths[shown] > stripW - moreW) {
		const last = strip[strip.length - 1];
		strip = strip.slice(0, -1);
		used -= widths[last];
		out.unshift(last);
	}
	return { capacity, strip: [...strip, shown], hidden: [...out, ...hidden] };
}
