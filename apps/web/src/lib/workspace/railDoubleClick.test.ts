import { describe, expect, it } from 'vitest';
import { completesRailDoubleClick, type RailClick } from './railDoubleClick';

const first: RailClick = { machine: 'kanali', threadId: 'thr-a', at: 1000, x: 140, y: 412 };

describe('a double-click in the rail', () => {
	it('is two clicks in one place, whatever row is under the second', () => {
		// The rail moved 31px between the clicks: the pointer did not.
		expect(completesRailDoubleClick(first, 1180, 140, 412)).toBe(true);
		expect(completesRailDoubleClick(first, 1450, 143, 416)).toBe(true);
	});

	it('is not a slow second click', () => {
		expect(completesRailDoubleClick(first, 1451, 140, 412)).toBe(false);
	});

	it('is not a click on another row', () => {
		expect(completesRailDoubleClick(first, 1100, 140, 419)).toBe(false);
		expect(completesRailDoubleClick(first, 1100, 147, 412)).toBe(false);
	});

	it('needs a first click', () => {
		expect(completesRailDoubleClick(null, 1100, 140, 412)).toBe(false);
		expect(completesRailDoubleClick(first, 900, 140, 412)).toBe(false);
	});
});
