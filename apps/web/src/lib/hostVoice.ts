import type { OwnedHost } from '$lib/api/types';

/** What the voice menu item would set, undefined where the host has no voice setting (I-2819, I-2822). */
export function voiceTo(h: OwnedHost): 'on' | 'off' | undefined {
	if (!h.voice || (h.state !== 'ready' && h.state !== 'unreachable')) return undefined;
	if (h.voice.choice === 'on') return 'off';
	if (h.voice.choice === 'off') return 'on';
	if (h.voice.state === 'on' || h.voice.state === 'installing' || h.voice.ready) return 'off';
	return 'on';
}

/** Inline host table note shown only after the user turned voice on (I-2822). */
export function voiceNote(h: OwnedHost): string | undefined {
	if (!h.voice || h.voice.choice !== 'on') return undefined;
	if (h.voice.state === 'installing') {
		return 'Downloading the speech model.';
	}
	if (h.voice.state === 'no_room') {
		return `To dictate, you need 5 GB free on ${h.name} and its disk under 70% full.`;
	}
	if (h.voice.state === 'error') {
		return "You can't dictate yet. The speech model didn't download, and repose is trying again.";
	}
	return undefined;
}
