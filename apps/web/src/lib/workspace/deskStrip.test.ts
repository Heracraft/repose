import { describe, expect, it } from 'vitest';
import { planStrip } from './deskStrip';

const MORE = 44;
const plan = (widths: number[], stripW: number, opts: { shown?: number; pageW?: number } = {}) =>
	planStrip(widths, { stripW, moreW: MORE, shown: opts.shown ?? 0, pageW: opts.pageW ?? 0 });

describe('planStrip', () => {
	it('shows every tab while they fit, with no count', () => {
		expect(plan([200, 200, 200], 600)).toEqual({ capacity: 3, strip: [0, 1, 2], hidden: [] });
	});

	it('hides from the end and keeps room for the count', () => {
		expect(plan([200, 200, 200], 599)).toEqual({ capacity: 2, strip: [0, 1], hidden: [2] });
	});

	it('puts a page title after the tabs and hides only tabs from the end', () => {
		const before = plan([200, 200, 200], 620);
		const page = plan([200, 200, 200], 620, { shown: -1, pageW: 150 });
		expect(before.strip).toEqual([0, 1, 2]);
		expect(page).toEqual({ capacity: 3, strip: [0, 1], hidden: [2] });
	});

	it('gives the whole row to a page title when no tab fits beside it', () => {
		expect(plan([240, 240], 300, { shown: -1, pageW: 150 })).toMatchObject({ strip: [], hidden: [0, 1] });
	});

	it('keeps the shown tab in the row when the window gets narrower', () => {
		expect(plan([200, 200, 200, 200], 650, { shown: 3 })).toEqual({
			capacity: 3,
			strip: [0, 1, 3],
			hidden: [2]
		});
	});

	it('never runs over, for any width, shown tab or page title', () => {
		const sets = [[120], [240, 120, 180], [240, 240, 240, 240, 240], [120, 130, 140, 150, 160, 170, 180]];
		for (const widths of sets) {
			for (let stripW = 300; stripW <= 1400; stripW += 7) {
				const cases = [
					...widths.map((_, shown) => ({ shown, pageW: 0 })),
					{ shown: -1, pageW: 120 },
					{ shown: -1, pageW: 240 }
				];
				for (const c of cases) {
					const { strip, hidden } = plan(widths, stripW, c);
					let used = c.pageW + (hidden.length > 0 ? MORE : 0);
					for (const i of strip) used += widths[i];
					expect(used).toBeLessThanOrEqual(stripW);
					expect([...strip, ...hidden].sort((a, b) => a - b)).toEqual(widths.map((_, i) => i));
					if (c.shown >= 0) expect(strip).toContain(c.shown);
				}
			}
		}
	});
});
