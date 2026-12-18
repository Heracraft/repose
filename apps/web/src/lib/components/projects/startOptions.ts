// What New project and the billing page offer an account that has no
// plan, and which of your hosts a new machine can run on. Pure, so each
// branch is tested without a browser.
import type { CloudTrialStatus, Me, OwnedHost } from '$lib/api/types';

type Trial = Pick<CloudTrialStatus, 'eligible' | 'reason' | 'seats_available'> | null | undefined;

/**
 * The free trial's state as the dashboard acts on it:
 * - `start`: the account can start the trial now.
 * - `github`: the trial has room and the account has no GitHub identity yet.
 * - `ineligible`: the GitHub account is too new or has no public activity.
 * - `none`: nothing to offer (used, subscribed, seats full, switched off).
 */
export type TrialOffer = 'start' | 'github' | 'ineligible' | 'none';

export function trialOffer(trial: Trial): TrialOffer {
	if (!trial) return 'none';
	if (trial.eligible) return 'start';
	if (trial.reason === 'no_github') return trial.seats_available ? 'github' : 'none';
	if (trial.reason === 'github_too_new' || trial.reason === 'github_no_activity')
		return 'ineligible';
	return 'none';
}

/**
 * Whether POST /projects would answer 402: no subscription, no active
 * pass or trial, and no host of your own that is online. An unknown
 * account (`me` not read yet) is not gated.
 */
export function needsPlan(
	me: Pick<Me, 'billing'> | undefined,
	hosts: Pick<OwnedHost, 'state'>[],
	now = Date.now()
): boolean {
	if (!me) return false;
	if (me.billing.status !== 'none') return false;
	const pass = me.billing.pass;
	if (pass?.active && new Date(pass.ends_at).getTime() > now) return false;
	return !hosts.some((h) => h.state === 'ready');
}

/** Your hosts with the online ones first, each group in the order given. */
export function readyFirst<H extends Pick<OwnedHost, 'state'>>(hosts: H[]): H[] {
	return [...hosts.filter((h) => h.state === 'ready'), ...hosts.filter((h) => h.state !== 'ready')];
}

/**
 * The host a new machine waits on: one that has not joined yet
 * (`registering`). `runsOn` is the form's choice: a host's id, `own` for
 * any of your hosts, or `hosted`. Under `own` a machine waits only when
 * no host has joined at all.
 */
export function waitingHost<H extends Pick<OwnedHost, 'id' | 'state'>>(
	hosts: H[],
	runsOn: string
): H | undefined {
	if (runsOn === 'hosted' || hosts.length === 0) return undefined;
	if (runsOn === 'own') return hosts.every((h) => h.state === 'registering') ? hosts[0] : undefined;
	const h = hosts.find((x) => x.id === runsOn);
	return h?.state === 'registering' ? h : undefined;
}

/**
 * The form's Runs on when it opens or its hosts change: a choice that
 * names a host still waiting to join moves to `own` when another host is
 * online; every other choice stays.
 */
export function preferReady<H extends Pick<OwnedHost, 'id' | 'state'>>(
	hosts: H[],
	runsOn: string
): string {
	if (runsOn === 'own' || runsOn === 'hosted') return runsOn;
	const h = hosts.find((x) => x.id === runsOn);
	if (!h) return 'own';
	if (h.state === 'registering' && hosts.some((x) => x.state === 'ready')) return 'own';
	return runsOn;
}

/** Whether an api message names the billing page by its address. */
export function namesBillingURL(message: string): boolean {
	return /https?:\/\/\S+\/billing\b/.test(message);
}

/**
 * An api sentence with every billing-page address taken out, for a line
 * that carries its own link to Billing. `withoutBillingURL` handles the
 * "at <address>" endings; this removes an address written any other way.
 */
export function withoutBillingAddress(message: string): string {
	return message
		.replace(/\s*\(?https?:\/\/[^\s)]+\/billing[^\s.,;)]*\)?/g, '')
		.replace(/\s*[:,]\s*(?=\.|$)/g, '')
		.replace(/\s{2,}/g, ' ')
		.trim();
}
