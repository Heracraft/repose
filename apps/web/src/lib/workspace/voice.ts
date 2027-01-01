// Browser-side 16 kHz mono 16-bit PCM WAV recorder, client-side energy VAD
// silence trimmer, and cursor insertion for local / host-GPU speech-to-text.
//
// Why raw 16 kHz mono WAV instead of MediaRecorder WebM/Opus?
// - Works identically across iOS Safari/PWA, Android Chrome, Desktop browsers,
//   and Electron without container fragmentation.
// - Matches Hex's native `audio/wav` local API directly (no server transcoding).
// - Client-side silence trimming drops dead air before upload, reducing bytes
//   and preventing silence hallucinations while keeping Hex unmodified.

export const VOICE_TARGET_SAMPLE_RATE = 16_000;
export const VOICE_MAX_DURATION_MS = 180_000; // 3 minutes safety cap
export const VOICE_HOLD_THRESHOLD_MS = 300; // Auto tap-vs-hold threshold (matches T3 Code)

export const VOICE_SHORTCUT_EVENT = 'repose:voice-shortcut';

export type VoiceShortcutAction = 'press' | 'release' | 'cancel';

export interface VoiceShortcutDetail {
	action: VoiceShortcutAction;
	handled: boolean;
}

/**
 * Dispatches a global Workspace voice dictation shortcut event to the focused
 * or active ComposerBar. Returns true when an active composer consumed it.
 */
export function dispatchVoiceShortcut(action: VoiceShortcutAction): boolean {
	if (typeof window === 'undefined') return false;
	const detail: VoiceShortcutDetail = { action, handled: false };
	window.dispatchEvent(new CustomEvent<VoiceShortcutDetail>(VOICE_SHORTCUT_EVENT, { detail }));
	return detail.handled;
}

export interface VoiceRecorderCallbacks {
	onLevel?: (level: number) => void;
	onElapsedMs?: (ms: number) => void;
	onAutoStop?: (wav: Blob, durationMs: number) => void;
}

export interface VoiceRecorderHandle {
	/** Stops microphone capture and returns the trimmed recording WAV. */
	stop(): Promise<{ wav: Blob; durationMs: number; hasSpeech: boolean }>;
	cancel(): Promise<void>;
}

// Energy VAD parameters (16 kHz / 48 kHz mono conversational mic speech).
const VAD_FRAME_MS = 30;
const VAD_SPEECH_RMS = 0.004;
const VAD_PAD_MS = 220; // keep 220ms before/after speech so initial plosives (p/t/k) never clip
const VAD_MAX_INTERNAL_PAUSE_MS = 650; // collapse dead pauses longer than 650ms down to 300ms
const VAD_KEEP_PAUSE_MS = 300;

/**
 * Trims leading/trailing dead silence and collapses long internal pauses on raw
 * mono Float32 PCM samples. Keeps a short safety pad around speech so consonant
 * onsets are never clipped.
 */
export function trimSilencePcm(
	chunks: Float32Array[],
	sourceSampleRate: number,
	opts?: { speechRmsThreshold?: number }
): { samples: Float32Array; hasSpeech: boolean } {
	let total = 0;
	for (const c of chunks) total += c.length;
	if (total === 0) return { samples: new Float32Array(0), hasSpeech: false };

	const merged = new Float32Array(total);
	let off = 0;
	for (const c of chunks) {
		merged.set(c, off);
		off += c.length;
	}

	const rate = sourceSampleRate > 0 ? sourceSampleRate : VOICE_TARGET_SAMPLE_RATE;
	const frameLen = Math.max(1, Math.floor((rate * VAD_FRAME_MS) / 1000));
	const frameCount = Math.ceil(total / frameLen);
	const threshold = opts?.speechRmsThreshold ?? VAD_SPEECH_RMS;

	const active = new Uint8Array(frameCount);
	let anySpeech = false;
	for (let f = 0; f < frameCount; f++) {
		const start = f * frameLen;
		const end = Math.min(total, start + frameLen);
		let sumSq = 0;
		for (let i = start; i < end; i++) {
			const s = merged[i] ?? 0;
			sumSq += s * s;
		}
		const rms = Math.sqrt(sumSq / Math.max(1, end - start));
		if (rms >= threshold) {
			active[f] = 1;
			anySpeech = true;
		}
	}

	if (!anySpeech) {
		return { samples: new Float32Array(0), hasSpeech: false };
	}

	// Dilate active mask by VAD_PAD_MS on both sides.
	const padFrames = Math.ceil(VAD_PAD_MS / VAD_FRAME_MS);
	const keep = new Uint8Array(frameCount);
	for (let f = 0; f < frameCount; f++) {
		if (!active[f]) continue;
		const lo = Math.max(0, f - padFrames);
		const hi = Math.min(frameCount - 1, f + padFrames);
		for (let k = lo; k <= hi; k++) keep[k] = 1;
	}

	// Trim leading & trailing silence and collapse long internal dead-air gaps.
	let first = 0;
	while (first < frameCount && !keep[first]) first++;
	let last = frameCount - 1;
	while (last > first && !keep[last]) last--;

	const maxGapFrames = Math.ceil(VAD_MAX_INTERNAL_PAUSE_MS / VAD_FRAME_MS);
	const keepGapFrames = Math.ceil(VAD_KEEP_PAUSE_MS / VAD_FRAME_MS);

	const keptRanges: Array<[number, number]> = [];
	let f = first;
	while (f <= last) {
		if (keep[f]) {
			const startF = f;
			while (f <= last && keep[f]) f++;
			keptRanges.push([startF * frameLen, Math.min(total, f * frameLen)]);
		} else {
			const gapStart = f;
			while (f <= last && !keep[f]) f++;
			const gapLen = f - gapStart;
			const takeFrames = gapLen > maxGapFrames ? keepGapFrames : gapLen;
			keptRanges.push([gapStart * frameLen, Math.min(total, (gapStart + takeFrames) * frameLen)]);
		}
	}

	let outLen = 0;
	for (const [s, e] of keptRanges) outLen += e - s;
	const out = new Float32Array(outLen);
	let write = 0;
	for (const [s, e] of keptRanges) {
		out.set(merged.subarray(s, e), write);
		write += e - s;
	}
	return { samples: out, hasSpeech: true };
}

/**
 * Downsamples Float32 PCM chunks from `sourceSampleRate` to 16 kHz mono 16-bit
 * signed little-endian PCM wrapped in a standard 44-byte RIFF/WAVE header.
 */
export function encodeWav16kMono(chunks: Float32Array[], sourceSampleRate: number): Blob {
	let totalInput = 0;
	for (const c of chunks) totalInput += c.length;

	const safeRate = sourceSampleRate > 0 ? sourceSampleRate : VOICE_TARGET_SAMPLE_RATE;
	const ratio = safeRate / VOICE_TARGET_SAMPLE_RATE;
	const outputLength = Math.max(0, Math.floor(totalInput / ratio));

	const merged = new Float32Array(totalInput);
	let offset = 0;
	for (const c of chunks) {
		merged.set(c, offset);
		offset += c.length;
	}

	const dataBytes = outputLength * 2;
	const buffer = new ArrayBuffer(44 + dataBytes);
	const view = new DataView(buffer);

	writeAscii(view, 0, 'RIFF');
	view.setUint32(4, 36 + dataBytes, true);
	writeAscii(view, 8, 'WAVE');
	writeAscii(view, 12, 'fmt ');
	view.setUint32(16, 16, true); // PCM format chunk size
	view.setUint16(20, 1, true); // PCM linear quantization
	view.setUint16(22, 1, true); // mono
	view.setUint32(24, VOICE_TARGET_SAMPLE_RATE, true);
	view.setUint32(28, VOICE_TARGET_SAMPLE_RATE * 2, true); // byte rate
	view.setUint16(32, 2, true); // block align
	view.setUint16(34, 16, true); // bits per sample
	writeAscii(view, 36, 'data');
	view.setUint32(40, dataBytes, true);

	let writePos = 44;
	if (ratio === 1) {
		for (let i = 0; i < outputLength; i++) {
			view.setInt16(writePos, floatToInt16(merged[i] ?? 0), true);
			writePos += 2;
		}
	} else {
		for (let i = 0; i < outputLength; i++) {
			const srcIdx = i * ratio;
			const lo = Math.floor(srcIdx);
			const hi = Math.min(lo + 1, totalInput - 1);
			const frac = srcIdx - lo;
			const s0 = merged[lo] ?? 0;
			const s1 = merged[hi] ?? s0;
			const sample = s0 + (s1 - s0) * frac;
			view.setInt16(writePos, floatToInt16(sample), true);
			writePos += 2;
		}
	}

	return new Blob([buffer], { type: 'audio/wav' });
}

function writeAscii(view: DataView, offset: number, str: string): void {
	for (let i = 0; i < str.length; i++) {
		view.setUint8(offset + i, str.charCodeAt(i));
	}
}

function floatToInt16(sample: number): number {
	const clamped = Math.max(-1, Math.min(1, Number.isFinite(sample) ? sample : 0));
	return clamped < 0 ? Math.round(clamped * 0x8000) : Math.round(clamped * 0x7fff);
}

/**
 * Inserts a finished dictation transcript at the user's cursor selection with
 * clean boundary spacing. Never submits the prompt automatically.
 */
export function insertTranscriptAtCursor(
	draft: string,
	selStart: number,
	selEnd: number,
	transcript: string
): { nextDraft: string; nextCursor: number } {
	const clean = transcript.trim();
	const start = Math.max(0, Math.min(draft.length, selStart));
	const end = Math.max(start, Math.min(draft.length, selEnd));
	if (!clean) {
		return { nextDraft: draft, nextCursor: end };
	}
	const before = draft.slice(0, start);
	const after = draft.slice(end);
	const needsLeadingSpace = before.length > 0 && !/[\s([{'"`]$/.test(before);
	const needsTrailingSpace = after.length > 0 && !/^[\s.,!?;:)\]}'"`]/.test(after);
	const inserted = (needsLeadingSpace ? ' ' : '') + clean + (needsTrailingSpace ? ' ' : '');
	return {
		nextDraft: before + inserted + after,
		nextCursor: before.length + inserted.length
	};
}

/** Formats elapsed recording duration in mm:ss (e.g. "0:04", "1:12"). */
export function formatVoiceElapsed(ms: number): string {
	const totalSec = Math.max(0, Math.floor(ms / 1000));
	const mins = Math.floor(totalSec / 60);
	const secs = totalSec % 60;
	return `${mins}:${secs.toString().padStart(2, '0')}`;
}

/** Reports whether the current browser context can access a microphone. */
export function browserSupportsVoiceCapture(): boolean {
	if (typeof navigator === 'undefined' || typeof window === 'undefined') return false;
	return Boolean(navigator.mediaDevices?.getUserMedia);
}

/**
 * Starts capturing microphone audio into rolling 16 kHz mono WAV chunks with
 * client-side energy VAD silence trimming and live pause detection.
 * Must be invoked directly from a user gesture so iOS Safari unlocks AudioContext.
 */
export async function startVoiceRecorder(
	callbacks: VoiceRecorderCallbacks = {}
): Promise<VoiceRecorderHandle> {
	if (!browserSupportsVoiceCapture()) {
		throw new Error('Microphone access requires a secure browser context (HTTPS or localhost).');
	}

	const AudioCtx =
		window.AudioContext ||
		(window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
	if (!AudioCtx) {
		throw new Error('This browser does not support audio recording.');
	}

	const audioCtx = new AudioCtx();
	if (audioCtx.state === 'suspended') {
		void audioCtx.resume().catch(() => {});
	}

	let stream: MediaStream;
	try {
		stream = await navigator.mediaDevices.getUserMedia({
			audio: {
				channelCount: 1,
				echoCancellation: true,
				noiseSuppression: true,
				autoGainControl: true
			}
		});
	} catch (err) {
		await audioCtx.close().catch(() => {});
		if (
			err instanceof DOMException &&
			(err.name === 'NotAllowedError' || err.name === 'PermissionDeniedError')
		) {
			throw new Error('Allow the microphone in your browser settings.');
		}
		if (err instanceof DOMException && (err.name === 'NotFoundError' || err.name === 'DevicesNotFoundError')) {
			throw new Error('No microphone found.');
		}
		throw new Error('Could not open the microphone.');
	}

	if (audioCtx.state === 'suspended') {
		await audioCtx.resume().catch(() => {});
	}

	const source = audioCtx.createMediaStreamSource(stream);
	const processor = audioCtx.createScriptProcessor(4096, 1, 1);
	const silentGain = audioCtx.createGain();
	silentGain.gain.value = 0;

	const clauseChunks: Float32Array[] = [];
	const startedAt = Date.now();
	let settled = false;

	const cleanup = async (): Promise<void> => {
		if (tickTimer !== null) {
			clearInterval(tickTimer);
			tickTimer = null;
		}
		try {
			processor.disconnect();
		} catch {
			// ignore
		}
		try {
			source.disconnect();
		} catch {
			// ignore
		}
		try {
			silentGain.disconnect();
		} catch {
			// ignore
		}
		for (const track of stream.getTracks()) {
			try {
				track.stop();
			} catch {
				// ignore
			}
		}
		await audioCtx.close().catch(() => {});
	};

	const buildClauseWav = (): { wav: Blob; durationMs: number; hasSpeech: boolean } => {
		const sampleRate = audioCtx.sampleRate || VOICE_TARGET_SAMPLE_RATE;
		const { samples, hasSpeech } = trimSilencePcm(clauseChunks, sampleRate);
		if (!hasSpeech || samples.length === 0) {
			return {
				wav: encodeWav16kMono([], VOICE_TARGET_SAMPLE_RATE),
				durationMs: 0,
				hasSpeech: false
			};
		}
		const durationMs = Math.round((samples.length / sampleRate) * 1000);
		return {
			wav: encodeWav16kMono([samples], sampleRate),
			durationMs,
			hasSpeech: true
		};
	};

	const finish = async (): Promise<{ wav: Blob; durationMs: number; hasSpeech: boolean }> => {
		const elapsedMs = Math.max(0, Date.now() - startedAt);
		const sampleRate = audioCtx.sampleRate || VOICE_TARGET_SAMPLE_RATE;
		const snap = buildClauseWav();
		// Never silently discard an intentional recording from a quiet mic: fall back to raw PCM.
		let wav = snap.wav;
		let durationMs = snap.durationMs;
		let hasSpeech = snap.hasSpeech;
		if (!hasSpeech && elapsedMs >= 400 && clauseChunks.length > 0) {
			wav = encodeWav16kMono(clauseChunks, sampleRate);
			durationMs = elapsedMs;
			hasSpeech = true;
		}
		await cleanup();
		clauseChunks.length = 0;
		return { wav, durationMs, hasSpeech };
	};

	processor.onaudioprocess = (ev) => {
		if (settled) return;
		const input = ev.inputBuffer.getChannelData(0);
		if (!input || input.length === 0) return;

		let sumSq = 0;
		for (let i = 0; i < input.length; i++) {
			const v = input[i] ?? 0;
			sumSq += v * v;
		}
		const rms = Math.sqrt(sumSq / input.length);

		const copy = new Float32Array(input.length);
		copy.set(input);
		clauseChunks.push(copy);

		// Keep at most VOICE_MAX_DURATION_MS (3 minutes) in memory so long single-shot
		// dictations are never truncated while memory stays strictly bounded.
		const sampleRate = audioCtx.sampleRate || VOICE_TARGET_SAMPLE_RATE;
		const maxChunks = Math.ceil(
			(sampleRate * (VOICE_MAX_DURATION_MS / 1000)) / Math.max(1, input.length)
		);
		if (clauseChunks.length > maxChunks) {
			clauseChunks.splice(0, clauseChunks.length - maxChunks);
		}

		if (callbacks.onLevel) {
			const normalized = Math.max(0, Math.min(1, rms * 5.5));
			callbacks.onLevel(normalized);
		}
	};

	source.connect(processor);
	processor.connect(silentGain);
	silentGain.connect(audioCtx.destination);

	let tickTimer: ReturnType<typeof setInterval> | null = setInterval(() => {
		if (settled) return;
		const now = Date.now();
		const elapsed = now - startedAt;
		callbacks.onElapsedMs?.(elapsed);
		if (elapsed >= VOICE_MAX_DURATION_MS) {
			settled = true;
			void finish().then(({ wav, durationMs }) => {
				callbacks.onAutoStop?.(wav, durationMs);
			});
		}
	}, 180);

	return {
		async stop() {
			if (settled) {
				return {
					wav: encodeWav16kMono([], VOICE_TARGET_SAMPLE_RATE),
					durationMs: 0,
					hasSpeech: false
				};
			}
			settled = true;
			return finish();
		},
		async cancel() {
			if (settled) return;
			settled = true;
			clauseChunks.length = 0;
			await cleanup();
		}
	};
}

export function hasEnglishLocale(languages?: readonly string[] | null): boolean {
	if (!languages || languages.length === 0) return true;
	return languages.some((l) => /^en(?:$|[-_])/i.test(l.trim()));
}

export function extractVoiceErrorReason(err: unknown): string {
	if (!err || typeof err !== 'object') return '';
	const obj = err as { detail?: Record<string, unknown>; reason?: unknown; code?: unknown };
	if (obj.detail && typeof obj.detail.reason === 'string') return obj.detail.reason;
	if (typeof obj.reason === 'string') return obj.reason;
	if (typeof obj.code === 'string') return obj.code;
	return '';
}

export function formatVoiceFailure(err: unknown, hostName: string, state?: string): string {
	const host = hostName || 'your Mac';
	const reason = extractVoiceErrorReason(err);
	if (reason === 'memory_short') {
		return `You can't dictate while ${host} is low on memory.`;
	}
	if (reason === 'voice_no_room') {
		return `To dictate, you need 5 GB free on ${host} and its disk under 70% full.`;
	}
	if (reason === 'host_not_connected' || state === 'offline') {
		return `You can't dictate while ${host} is offline.`;
	}
	if (state === 'error' || reason === 'voice_download_failed') {
		return `You can't dictate yet. The speech model didn't download to ${host}.`;
	}
	return "Couldn't transcribe your recording.";
}
