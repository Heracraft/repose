import { describe, expect, it } from 'vitest';
import { defaultClass, exceedsPlan, fits, freeGB, planRoom } from './planRoom';

const usage = (memory_gb: number) => ({ usage: { memory_gb } }) as never;
const p = (name: string, cls: string, state = 'running') =>
	({ id: name, name, slug: name, class: cls, state }) as never;

describe('planRoom', () => {
	it('is the plan and what holds it, for a metered plan only', () => {
		const r = planRoom('active', usage(8), [p('a', 'large'), p('b', 'small', 'stopped')]);
		expect(r).toMatchObject({ limitGB: 8, usedGB: 8 });
		expect(r!.holders.map((h) => h.name)).toEqual(['a']);
		const passRoom = planRoom('pass', usage(16), [p('a', 'large')]);
		expect(passRoom).toMatchObject({ limitGB: 16, usedGB: 8 });
		for (const mode of ['off', 'exempt', 'none', 'unknown', 'past_due'] as const) {
			expect(planRoom(mode, usage(8), [])).toBeUndefined();
		}
		// Own hardware sells no fleet memory: nothing to meter.
		expect(planRoom('active', usage(0), [])).toBeUndefined();
	});

	it('leaves a frozen machine out, as the api does (I-1934)', () => {
		const since = '2026-12-07T10:00:00Z';
		const rest = (name: string, tier: string) =>
			({
				id: name,
				name,
				slug: name,
				class: 'large',
				state: 'running',
				resting: { since, tier }
			}) as never;
		const frozen = rest('f', 'frozen');
		const paused = rest('q', 'paused');
		const r = planRoom('active', usage(32), [p('a', 'xl'), frozen, paused]);
		expect(r!.holders.map((h) => h.name)).toEqual(['a', 'q']);
		expect(r!.usedGB).toBe(24);
	});
});

describe('defaultClass', () => {
	it("is the api's default when it fits, and never larger", () => {
		expect(defaultClass(undefined)).toBe('large');
		expect(defaultClass(planRoom('active', usage(32), []))).toBe('large');
	});
	it('steps down to what the plan has room for', () => {
		const room = planRoom('active', usage(8), [p('a', 'small')]);
		expect(freeGB(room)).toBe(4);
		expect(defaultClass(room)).toBe('small');
		expect(defaultClass(planRoom('trial', usage(8), [p('a', 'small'), p('b', 'tiny')]))).toBe(
			'tiny'
		);
	});
	it('stays on the default when nothing fits, for the form to say so', () => {
		const room = planRoom('active', usage(8), [p('a', 'large')]);
		expect(defaultClass(room)).toBe('large');
		expect(fits(room, 'tiny')).toBe(false);
	});
});

describe('exceedsPlan', () => {
	it('is about the whole plan, whatever runs on it', () => {
		const full = planRoom('active', usage(8), [p('a', 'large')]);
		expect(exceedsPlan(full, 'large')).toBe(false);
		expect(exceedsPlan(full, 'xl')).toBe(true);
		expect(exceedsPlan(undefined, 'xl')).toBe(false);
	});
});
