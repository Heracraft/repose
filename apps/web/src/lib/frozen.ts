import type { Project } from './api/types';

type Rest = Pick<Project, 'state' | 'resting'>;

/** The time a running machine began to rest while idle, in either tier,
 * or undefined: never for a machine that is not running, since `resting`
 * is a marker on `running` and not a state of its own (I-683, I-826). */
export function restingSince(p: Rest): string | undefined {
	if (p.state !== 'running' || !p.resting) return undefined;
	return p.resting.since;
}

/** A resting machine's tier (I-1818): `paused` while its memory is held,
 * `frozen` once its memory is saved to disk and its RAM given back. An
 * api that sends no tier is read as paused. */
export function restTier(p: Rest): 'paused' | 'frozen' | undefined {
	if (!restingSince(p)) return undefined;
	return p.resting?.tier === 'frozen' ? 'frozen' : 'paused';
}

/** The time a frozen machine began to rest, or undefined: only the
 * frozen tier, which keeps the frost (I-1818). */
export function frozenSince(p: Rest): string | undefined {
	return restTier(p) === 'frozen' ? restingSince(p) : undefined;
}

/** The time a paused machine began to rest, or undefined: the lighter
 * tier, with no frost (I-1818). */
export function pausedSince(p: Rest): string | undefined {
	return restTier(p) === 'paused' ? restingSince(p) : undefined;
}

/**
 * Why a machine resting paused past the freeze line stays paused (I-2022,
 * ENG-448), in the CLI's plain words; '' for a frozen machine or any other.
 */
export function notFrozenText(p: Rest): string {
	if (restTier(p) !== 'paused') return '';
	switch (p.resting?.not_frozen) {
		case 'webhook':
			return 'Paused, not frozen: it has a webhook URL, so repose keeps it paused.';
		case 'no_key':
			return "Paused, not frozen: its host can't encrypt a saved memory, so repose keeps it paused.";
		case 'no_tpm':
			return 'Paused, not frozen: its host has no TPM chip. You decide under Hosts whether it freezes machines.';
		case 'no_tools':
			return "Paused, not frozen: its host lacks a package. Run repose's installer on it again.";
		case 'off':
			return 'Paused, not frozen: you turned freezing off on its host.';
		case 'too_large':
			return 'Paused, not frozen: its memory takes over a minute to save on this host.';
		case 'no_room':
			return "Paused, not frozen: its host's disk has no room to save its memory.";
		case 'failed':
			return 'Paused, not frozen: saving its memory failed. Repose tries again every 10 minutes.';
		default:
			return '';
	}
}

export type WakeTier = 'paused' | 'frozen' | 'stopped';

/** The words for bringing a machine back: a paused one resumes, a frozen
 * one thaws, a stopped one starts (I-2633). Any label, toast or
 * placeholder for a wake takes its verb from here. */
export function wakeWords(tier?: WakeTier): { verb: string; doing: string; done: string } {
	if (tier === 'frozen') return { verb: 'Thaw', doing: 'Thawing', done: 'Thawed' };
	if (tier === 'stopped') return { verb: 'Start', doing: 'Starting', done: 'Started' };
	return { verb: 'Resume', doing: 'Resuming', done: 'Resumed' };
}
