import { beforeEach, describe, expect, it } from 'vitest';
import { forgetScroll, recallScroll, rememberScroll, scrollKey } from './scrollMemory';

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
});
