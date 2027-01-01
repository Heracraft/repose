import { browser } from '$app/environment';
import { getVoiceStatus, warmVoice, type VoiceStatus } from '$lib/workspace/api';
import {
	extractVoiceErrorReason,
	formatVoiceFailure,
	hasEnglishLocale
} from '$lib/workspace/voice';

export { extractVoiceErrorReason, formatVoiceFailure, hasEnglishLocale };

const TAB_REFRESH_STALE_MS = 60_000;

class VoiceStatusStore {
	status = $state<VoiceStatus | null>(null);
	#lastFetchedAt = 0;
	#inFlight: Promise<VoiceStatus> | null = null;
	#preloadSent = false;
	#listenersBound = false;

	init(): void {
		if (!browser) return;
		if (!this.#listenersBound) {
			this.#listenersBound = true;
			document.addEventListener('visibilitychange', () => {
				if (document.visibilityState === 'visible') {
					void this.refresh(false);
				}
			});
		}
		if (this.#lastFetchedAt === 0) {
			void this.refresh(true);
		}
	}

	async refresh(force = false): Promise<VoiceStatus> {
		if (!force && this.#lastFetchedAt > 0 && Date.now() - this.#lastFetchedAt < TAB_REFRESH_STALE_MS) {
			return this.status ?? { available: false, ready: false };
		}
		if (this.#inFlight) return this.#inFlight;
		const req = getVoiceStatus()
			.then((st) => {
				this.status = st;
				this.#lastFetchedAt = Date.now();
				this.#maybePreload(st);
				return st;
			})
			.finally(() => {
				if (this.#inFlight === req) this.#inFlight = null;
			});
		this.#inFlight = req;
		return req;
	}

	markActivated(): void {
		if (this.status && this.status.state === 'preloaded') {
			this.status = { ...this.status, state: 'on' };
		}
	}

	#maybePreload(st: VoiceStatus): void {
		if (this.#preloadSent || !st.preload_eligible) return;
		if (typeof navigator !== 'undefined' && !hasEnglishLocale(navigator.languages)) {
			return;
		}
		this.#preloadSent = true;
		void warmVoice();
	}
}

export const voiceStatusStore = new VoiceStatusStore();
