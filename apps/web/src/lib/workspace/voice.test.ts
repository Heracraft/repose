import { describe, expect, it } from 'vitest';
import {
	encodeWav16kMono,
	formatVoiceElapsed,
	insertTranscriptAtCursor,
	trimSilencePcm,
	VOICE_TARGET_SAMPLE_RATE
} from './voice';

describe('voice WAV encoder, VAD trimming, and cursor helpers', () => {
	it('encodes 48 kHz input down to a valid 16 kHz mono 16-bit PCM WAV', async () => {
		const samples = new Float32Array(48_000);
		for (let i = 0; i < samples.length; i++) {
			samples[i] = Math.sin((2 * Math.PI * 440 * i) / 48_000) * 0.5;
		}
		const wav = encodeWav16kMono([samples], 48_000);
		expect(wav.type).toBe('audio/wav');

		const buf = await wav.arrayBuffer();
		const view = new DataView(buf);
		const riff = String.fromCharCode(
			view.getUint8(0),
			view.getUint8(1),
			view.getUint8(2),
			view.getUint8(3)
		);
		const wave = String.fromCharCode(
			view.getUint8(8),
			view.getUint8(9),
			view.getUint8(10),
			view.getUint8(11)
		);
		expect(riff).toBe('RIFF');
		expect(wave).toBe('WAVE');
		expect(view.getUint16(20, true)).toBe(1);
		expect(view.getUint16(22, true)).toBe(1);
		expect(view.getUint32(24, true)).toBe(VOICE_TARGET_SAMPLE_RATE);
		expect(view.getUint16(34, true)).toBe(16);
		expect(view.getUint32(40, true)).toBe(VOICE_TARGET_SAMPLE_RATE * 2);
		expect(buf.byteLength).toBe(44 + VOICE_TARGET_SAMPLE_RATE * 2);
	});

	it('trims leading/trailing dead air and detects pure silence', () => {
		const rate = 16_000;
		const silence = new Float32Array(rate * 2); // 2s silence
		expect(trimSilencePcm([silence], rate)).toEqual({
			samples: new Float32Array(0),
			hasSpeech: false
		});

		// 1.5s silence + 0.5s tone + 1.5s silence -> should trim substantially below 3.5s
		const speech = new Float32Array(rate * 0.5);
		for (let i = 0; i < speech.length; i++) {
			speech[i] = Math.sin((2 * Math.PI * 300 * i) / rate) * 0.25;
		}
		const trimmed = trimSilencePcm(
			[new Float32Array(rate * 1.5), speech, new Float32Array(rate * 1.5)],
			rate
		);
		expect(trimmed.hasSpeech).toBe(true);
		expect(trimmed.samples.length).toBeGreaterThan(rate * 0.45);
		expect(trimmed.samples.length).toBeLessThan(rate * 1.4);
	});

	it('inserts transcripts at the cursor with clean spacing', () => {
		expect(insertTranscriptAtCursor('', 0, 0, '  check hostd logs  ')).toEqual({
			nextDraft: 'check hostd logs',
			nextCursor: 16
		});

		expect(insertTranscriptAtCursor('Please', 6, 6, 'run go test')).toEqual({
			nextDraft: 'Please run go test',
			nextCursor: 18
		});

		expect(insertTranscriptAtCursor('Fix  soon.', 4, 4, 'ComposerBar')).toEqual({
			nextDraft: 'Fix ComposerBar soon.',
			nextCursor: 15
		});

		expect(insertTranscriptAtCursor('old text here', 0, 8, 'new prompt')).toEqual({
			nextDraft: 'new prompt here',
			nextCursor: 10
		});
	});

	it('formats recording durations as m:ss', () => {
		expect(formatVoiceElapsed(0)).toBe('0:00');
		expect(formatVoiceElapsed(4_900)).toBe('0:04');
		expect(formatVoiceElapsed(72_000)).toBe('1:12');
	});
});
