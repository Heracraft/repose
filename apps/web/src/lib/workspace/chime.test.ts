import { describe, expect, it } from 'vitest';
import { subscribedThreadStopped } from './chime';

describe('subscribedThreadStopped', () => {
	it('is true only when a subscribed thread leaves working', () => {
		const working = { status: 'working', subscribed: true } as const;
		expect(subscribedThreadStopped(working, { status: 'idle', subscribed: true })).toBe(true);
		expect(subscribedThreadStopped(working, { status: 'needs_you', subscribed: true })).toBe(true);
		expect(subscribedThreadStopped(working, { status: 'working', subscribed: true })).toBe(false);
		expect(subscribedThreadStopped(working, { status: 'idle', subscribed: false })).toBe(false);
		expect(subscribedThreadStopped(working, { status: 'idle' })).toBe(false);
		expect(subscribedThreadStopped({ status: 'idle', subscribed: true }, { status: 'idle', subscribed: true })).toBe(false);
		expect(subscribedThreadStopped(undefined, { status: 'idle', subscribed: true })).toBe(false);
	});
});
