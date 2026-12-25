import { describe, expect, it } from 'vitest';
import { stateNotes } from './stateNote';

describe('stateNotes (I-2743)', () => {
	const since = '2026-12-25T07:00:00Z';

	it('tightens frozen waiting notes without repeating the Frozen prefix', () => {
		const unlock = stateNotes({
			state: 'running',
			host_name: 'mac-mini',
			resting: { since, tier: 'frozen', waits_for: 'unlock' }
		});
		expect(unlock).toHaveLength(1);
		expect(unlock[0].kind).toBe('resting-waits');
		expect(unlock[0].text).toContain('mac-mini');
		expect(unlock[0].text).not.toMatch(/^Frozen:/i);

		const login = stateNotes({
			state: 'running',
			host_name: 'mac-mini',
			resting: { since, tier: 'frozen', waits_for: 'login' }
		});
		expect(login).toHaveLength(1);
		expect(login[0].text).toContain('mac-mini');
		expect(login[0].text).not.toBe(unlock[0].text);
		expect(login[0].text).not.toMatch(/^Frozen:/i);
	});

	it('tightens every paused not_frozen reason without repeating Paused', () => {
		for (const [why, keyword] of [
			['webhook', 'webhook'],
			['no_key', 'encrypt'],
			['too_large', 'minute'],
			['no_room', 'room'],
			['failed', '10 minutes']
		] as const) {
			const notes = stateNotes({
				state: 'running',
				resting: { since, tier: 'paused', not_frozen: why }
			});
			expect(notes, why).toHaveLength(1);
			expect(notes[0].kind, why).toBe('not-frozen');
			expect(notes[0].text, why).toContain(keyword);
			expect(notes[0].text, why).not.toMatch(/^Paused,/i);
			expect(notes[0].text, why).not.toContain('so repose keeps it paused');
		}
	});

	it('keeps Parked context for running parked machines on a Mac', () => {
		const unlock = stateNotes({
			state: 'running',
			host_name: 'mac-mini',
			parked: { since, waits_for: 'unlock' }
		});
		const restart = stateNotes({
			state: 'running',
			host_name: 'mac-mini',
			parked: { since, waits_for: 'restart' }
		});
		const login = stateNotes({
			state: 'running',
			parked: { since, waits_for: 'login' }
		});

		expect(unlock).toHaveLength(1);
		expect(unlock[0].kind).toBe('parked');
		expect(unlock[0].text).toMatch(/^Parked:/);
		expect(unlock[0].text).toContain('mac-mini');

		expect(restart[0].text).toContain('restarting');
		expect(login[0].text).toContain('its Mac');
		expect(new Set([unlock[0].text, restart[0].text, login[0].text]).size).toBe(3);
	});

	it('returns empty for plain running, frozen, paused, or stopped machines', () => {
		expect(stateNotes({ state: 'running' })).toEqual([]);
		expect(stateNotes({ state: 'running', resting: { since, tier: 'frozen' } })).toEqual([]);
		expect(stateNotes({ state: 'running', resting: { since, tier: 'paused' } })).toEqual([]);
		expect(
			stateNotes({
				state: 'stopped',
				host_name: 'mac-mini',
				resting: { since, tier: 'frozen', waits_for: 'unlock' }
			})
		).toEqual([]);
	});
});
