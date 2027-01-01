import { describe, expect, it } from 'vitest';
import {
	extractVoiceErrorReason,
	formatVoiceFailure,
	hasEnglishLocale
} from './voice';

describe('voiceStatus helpers', () => {
	it('checks navigator.languages for an English entry before preloading', () => {
		expect(hasEnglishLocale(['en-US', 'fr'])).toBe(true);
		expect(hasEnglishLocale(['de-DE', 'en'])).toBe(true);
		expect(hasEnglishLocale(['fr-FR', 'es-ES'])).toBe(false);
		expect(hasEnglishLocale([])).toBe(true);
	});

	it('maps structured API errors to exact user-facing messages', () => {
		const memErr = Object.assign(new Error('busy'), {
			code: 'unavailable',
			detail: { reason: 'memory_short' }
		});
		expect(extractVoiceErrorReason(memErr)).toBe('memory_short');
		expect(formatVoiceFailure(memErr, 'mini')).toBe(
			"You can't dictate while mini is low on memory."
		);

		const roomErr = Object.assign(new Error('disk'), {
			code: 'unavailable',
			detail: { reason: 'voice_no_room' }
		});
		expect(extractVoiceErrorReason(roomErr)).toBe('voice_no_room');
		expect(formatVoiceFailure(roomErr, 'mini')).toBe(
			'To dictate, you need 5 GB free on mini and its disk under 70% full.'
		);

		expect(formatVoiceFailure(null, 'mini', 'offline')).toBe(
			"You can't dictate while mini is offline."
		);
		expect(formatVoiceFailure(null, 'mini', 'error')).toBe(
			"You can't dictate yet. The speech model didn't download to mini."
		);
		expect(formatVoiceFailure(new Error('network'), 'mini')).toBe(
			"Couldn't transcribe your recording."
		);
	});
});
