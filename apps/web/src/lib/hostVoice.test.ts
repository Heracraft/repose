import { describe, expect, it } from 'vitest';
import type { OwnedHost } from '$lib/api/types';
import { voiceNote, voiceTo } from './hostVoice';

function host(overrides: Partial<OwnedHost> = {}): OwnedHost {
	return {
		id: 'h-1',
		name: 'mini',
		state: 'ready',
		provider: 'mac',
		arch: 'aarch64',
		mem_bytes: 24 * 1024 ** 3,
		vcpus: 10,
		cores: 10,
		projects: 0,
		running_projects: 0,
		created_at: '2026-12-31T00:00:00Z',
		...overrides
	} as OwnedHost;
}

describe('hostVoice helpers', () => {
	it('omits voice toggle on hosts without host_voice capability (e.g. x86 Linux)', () => {
		const x86 = host({ provider: 'metal', arch: 'x86_64', voice: undefined });
		expect(voiceTo(x86)).toBeUndefined();
		expect(voiceNote(x86)).toBeUndefined();
	});

	it('offers Turn off when on or preloaded, and Turn on when off or unset without files', () => {
		const macOff = host({ voice: { state: 'off', ready: false } });
		expect(voiceTo(macOff)).toBe('on');

		const macPreloaded = host({ voice: { state: 'off', ready: true } });
		expect(voiceTo(macPreloaded)).toBe('off');
		expect(voiceNote(macPreloaded)).toBeUndefined();

		const macOn = host({ voice: { state: 'on', choice: 'on', ready: true } });
		expect(voiceTo(macOn)).toBe('off');
		expect(voiceNote(macOn)).toBeUndefined();

		const macExplicitOff = host({ voice: { state: 'off', choice: 'off', ready: false } });
		expect(voiceTo(macExplicitOff)).toBe('on');

		const registering = host({ state: 'registering', voice: { state: 'off', ready: false } });
		expect(voiceTo(registering)).toBeUndefined();
	});

	it('shows inline notes only after the user turned voice on', () => {
		expect(
			voiceNote(host({ voice: { state: 'installing', choice: 'on', ready: false } }))
		).toBe('Downloading the speech model.');
		expect(
			voiceNote(host({ voice: { state: 'no_room', choice: 'on', ready: false } }))
		).toBe('To dictate, you need 5 GB free on mini and its disk under 70% full.');
		expect(
			voiceNote(host({ voice: { state: 'error', choice: 'on', ready: false } }))
		).toBe("You can't dictate yet. The speech model didn't download, and repose is trying again.");
		// Unset preloaded or silent states show nothing.
		expect(voiceNote(host({ voice: { state: 'error', ready: false } }))).toBeUndefined();
	});
});
