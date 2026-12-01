import { describe, it, expect } from 'vitest';
import { frozenSince, pausedSince, restTier, restingSince } from './frozen';

describe('restingSince', () => {
	it('is the time the api sent, for a running machine, in either tier', () => {
		const since = '2026-10-12T10:00:00Z';
		expect(restingSince({ state: 'running', resting: { since } })).toBe(since);
		expect(restingSince({ state: 'running', resting: { since, tier: 'frozen' } })).toBe(since);
		expect(restingSince({ state: 'running', resting: null })).toBeUndefined();
		expect(restingSince({ state: 'running' })).toBeUndefined();
	});

	// `resting` is a marker on `running` (I-818 S2): a machine in any other
	// state is never drawn resting, whatever the api sends.
	it('is never set for a machine that is not running', () => {
		const since = '2026-10-12T10:00:00Z';
		for (const state of ['stopped', 'starting', 'stopping', 'error'] as const) {
			expect(restingSince({ state, resting: { since, tier: 'frozen' } }), state).toBeUndefined();
			expect(frozenSince({ state, resting: { since, tier: 'frozen' } }), state).toBeUndefined();
		}
	});
});

// The two tiers (I-1818): paused holds memory and has no frost; frozen
// keeps the frost. An api that sends no tier reads as paused.
describe('restTier', () => {
	const since = '2026-10-12T10:00:00Z';
	it('reads the tier, paused when absent', () => {
		expect(restTier({ state: 'running', resting: { since, tier: 'frozen' } })).toBe('frozen');
		expect(restTier({ state: 'running', resting: { since, tier: 'paused' } })).toBe('paused');
		expect(restTier({ state: 'running', resting: { since } })).toBe('paused');
		expect(restTier({ state: 'running' })).toBeUndefined();
	});
	it('gives frozenSince only to the frozen tier and pausedSince only to the paused one', () => {
		expect(frozenSince({ state: 'running', resting: { since, tier: 'frozen' } })).toBe(since);
		expect(frozenSince({ state: 'running', resting: { since, tier: 'paused' } })).toBeUndefined();
		expect(frozenSince({ state: 'running', resting: { since } })).toBeUndefined();
		expect(pausedSince({ state: 'running', resting: { since } })).toBe(since);
		expect(pausedSince({ state: 'running', resting: { since, tier: 'frozen' } })).toBeUndefined();
	});
});
