import { beforeEach, describe, expect, it } from 'vitest';
import { readSide, writeSide } from './leadSide';

describe('the side a person last chose (I-2615)', () => {
	beforeEach(() => localStorage.clear());

	it('is kept per project and survives a bad value', () => {
		expect(readSide('p1')).toBeUndefined();
		writeSide('p1', 'messages');
		writeSide('p2', 'threads');
		expect(readSide('p1')).toBe('messages');
		expect(readSide('p2')).toBe('threads');
		localStorage.setItem('repose.lead', '{"p1":"sideways"}');
		expect(readSide('p1')).toBeUndefined();
		localStorage.setItem('repose.lead', 'not json');
		expect(readSide('p1')).toBeUndefined();
	});

	it('keeps the newest 50 projects in one key', () => {
		for (let i = 0; i < 60; i++) writeSide(`p${i}`, 'messages');
		expect(localStorage.length).toBe(1);
		expect(readSide('p0')).toBeUndefined();
		expect(readSide('p59')).toBe('messages');
		expect(Object.keys(JSON.parse(localStorage.getItem('repose.lead')!))).toHaveLength(50);
	});
});
