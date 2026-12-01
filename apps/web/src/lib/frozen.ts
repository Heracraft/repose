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
