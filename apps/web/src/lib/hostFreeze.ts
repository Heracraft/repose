import type { OwnedHost } from '$lib/api/types';

/** What the freeze button would set, undefined where there is no setting (I-2722). */
export function freezeTo(h: OwnedHost): 'on' | 'off' | undefined {
	if (!h.freeze || (h.state !== 'ready' && h.state !== 'unreachable')) return undefined;
	if (h.freeze.state === 'no_tools' || h.freeze.state === 'no_key') return undefined;
	// Prefer the owner's stored choice when present so an offline host or a
	// delayed heartbeat never leaves the button stuck on its old label.
	if (h.freeze.choice === 'on') return 'off';
	if (h.freeze.choice === 'off') return 'on';
	if (h.freeze.state === 'on') return 'off';
	return h.freeze.state === 'off' || h.freeze.state === 'no_tpm' ? 'on' : undefined;
}

/** The CLI's sentence (`repose host set`), for a host without a TPM-sealed key. */
export function freezeWarning(h: OwnedHost, to: 'on' | 'off'): string {
	if (to === 'off')
		return `Idle machines on ${h.name} stay paused and keep their memory. Machines frozen there still thaw.`;
	if (!h.freeze?.tpm)
		return `${h.name} has no TPM chip, so anyone with its disk can read what a frozen machine had in memory, secrets included.`;
	return `${h.name} saves a machine's memory to its disk, encrypted, after an hour paused.`;
}

/** Why a host freezes nothing, while its owner can change that. */
export function freezeNote(h: OwnedHost): string | undefined {
	if (h.freeze?.state === 'no_tpm' && !h.freeze.choice)
		return `Idle machines stay paused in memory: ${h.name} has no TPM chip, so you decide whether it freezes them.`;
	if (h.freeze?.state === 'no_tools')
		return `Idle machines stay paused in memory: ${h.name} lacks a package. Run repose's installer on it again.`;
	return undefined;
}
