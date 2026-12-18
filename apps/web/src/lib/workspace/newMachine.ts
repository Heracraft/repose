// Decisions the New machine dialog makes from data alone: which host it
// preselects, whether the selected host is still waiting to join, and whether
// a refused create means the account has no plan.
import type { BillingMode } from '$lib/billingMode';

export interface HostChoice {
	id: string;
	state: string;
}

/** `own` lets the api place the machine on any of the account's hosts. */
export const ANY_OWN_HOST = 'own';
export const REPOSE_SERVERS = 'hosted';

/**
 * The host the dialog starts on. With one host, or with every host ready,
 * `own` stands. With a mix, the first ready host wins over one that has not
 * joined yet.
 */
export function defaultRunsOn(hosts: readonly HostChoice[]): string {
	if (hosts.length < 2) return ANY_OWN_HOST;
	const ready = hosts.find((h) => h.state === 'ready');
	if (!ready || hosts.every((h) => h.state === 'ready')) return ANY_OWN_HOST;
	return ready.id;
}

/** Whether the selection can only land on a host that has not joined yet. */
export function isWaitingForHost(hosts: readonly HostChoice[], runsOn: string): boolean {
	if (runsOn === REPOSE_SERVERS || hosts.length === 0) return false;
	if (runsOn === ANY_OWN_HOST) {
		return !hosts.some((h) => h.state === 'ready') && hosts.some((h) => h.state === 'registering');
	}
	return hosts.find((h) => h.id === runsOn)?.state === 'registering';
}

/** POST /v1/projects answered 402 or `subscription_required`. */
export function isSubscriptionRequired(err: unknown): boolean {
	if (!err || typeof err !== 'object') return false;
	const e = err as { status?: unknown; code?: unknown };
	return e.status === 402 || e.code === 'subscription_required';
}

const NO_PLAN_MODES: ReadonlySet<BillingMode> = new Set(['none', 'waitlist', 'full', 'held']);

/** Whether billing says the account has no plan, pass or trial to run on repose's servers. */
export function lacksCloudPlan(mode: BillingMode): boolean {
	return NO_PLAN_MODES.has(mode);
}

/** Shown when sending a prompt is attempted before any machine exists. */
export const NO_MACHINE_MESSAGE = 'Start a machine first';

/** Whether the empty start canvas should hide the composer because no machine exists yet. */
export function isComposerLocked(input: { initialized: boolean; machineCount: number }): boolean {
	return input.initialized && input.machineCount === 0;
}
