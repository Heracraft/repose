import { describe, expect, it } from 'vitest';
import type { Me } from '$lib/api/types';
import {
	namesBillingURL,
	withoutBillingAddress,
	needsPlan,
	preferReady,
	readyFirst,
	trialOffer,
	waitingHost
} from './startOptions';

const trial = (eligible: boolean, reason: string, seats_available = true) => ({
	eligible,
	reason,
	seats_available
});

const me = (status: string, pass?: { active: boolean; ends_at: string }) =>
	({ billing: { status, pass } }) as unknown as Me;

const NOW = Date.parse('2026-12-18T00:00:00Z');
const host = (id: string, state: string) => ({ id, state }) as { id: string; state: 'ready' };

describe('trialOffer', () => {
	it('names what the account can do about the free trial', () => {
		expect(trialOffer(undefined)).toBe('none');
		expect(trialOffer(null)).toBe('none');
		expect(trialOffer(trial(true, 'eligible'))).toBe('start');
		expect(trialOffer(trial(false, 'no_github'))).toBe('github');
		expect(trialOffer(trial(false, 'github_too_new'))).toBe('ineligible');
		expect(trialOffer(trial(false, 'github_no_activity'))).toBe('ineligible');
		expect(trialOffer(trial(false, 'trial_seats_full', false))).toBe('none');
		expect(trialOffer(trial(false, 'already_used'))).toBe('none');
	});

	it('offers no GitHub connect while the trial has no seat', () => {
		expect(trialOffer(trial(false, 'no_github', false))).toBe('none');
	});
});

describe('needsPlan', () => {
	it('gates an account with no plan, no pass and no online host', () => {
		expect(needsPlan(me('none'), [])).toBe(true);
		expect(needsPlan(me('none'), [host('a', 'registering')])).toBe(true);
		expect(needsPlan(me('none'), [host('a', 'unreachable')])).toBe(true);
	});

	it('lets a plan, a live pass or an online host through', () => {
		expect(needsPlan(undefined, [])).toBe(false);
		expect(needsPlan(me('active'), [])).toBe(false);
		expect(needsPlan(me('trialing'), [])).toBe(false);
		expect(needsPlan(me('exempt'), [])).toBe(false);
		expect(needsPlan(me('none'), [host('a', 'registering'), host('b', 'ready')])).toBe(false);
		expect(needsPlan(me('none', { active: true, ends_at: '2026-12-20T00:00:00Z' }), [], NOW)).toBe(
			false
		);
	});

	it('gates again once the pass has ended', () => {
		expect(needsPlan(me('none', { active: true, ends_at: '2026-12-17T00:00:00Z' }), [], NOW)).toBe(
			true
		);
		expect(needsPlan(me('none', { active: false, ends_at: '2026-12-20T00:00:00Z' }), [], NOW)).toBe(
			true
		);
	});
});

describe('hosts', () => {
	const waiting = host('w', 'registering');
	const ready = host('r', 'ready');
	const offline = host('o', 'unreachable');

	it('lists online hosts first and keeps each group in order', () => {
		expect(readyFirst([waiting, offline, ready]).map((h) => h.id)).toEqual(['r', 'w', 'o']);
	});

	it('finds the host a machine waits on', () => {
		expect(waitingHost([], 'own')).toBeUndefined();
		expect(waitingHost([waiting], 'own')).toBe(waiting);
		expect(waitingHost([waiting], 'hosted')).toBeUndefined();
		expect(waitingHost([waiting, ready], 'own')).toBeUndefined();
		expect(waitingHost([waiting, ready], 'w')).toBe(waiting);
		expect(waitingHost([waiting, ready], 'r')).toBeUndefined();
		expect(waitingHost([offline], 'own')).toBeUndefined();
	});

	it('moves a choice off a waiting host when another is online', () => {
		expect(preferReady([waiting, ready], 'w')).toBe('own');
		expect(preferReady([waiting], 'w')).toBe('w');
		expect(preferReady([waiting, ready], 'r')).toBe('r');
		expect(preferReady([waiting, ready], 'hosted')).toBe('hosted');
		expect(preferReady([ready], 'gone')).toBe('own');
	});
});

describe('namesBillingURL', () => {
	it('spots the billing page by address', () => {
		expect(namesBillingURL('Choose a plan at https://repose.run/billing.')).toBe(true);
		expect(namesBillingURL('Your plan is full.')).toBe(false);
	});
});

describe('withoutBillingAddress', () => {
	it('leaves no address in the sentence', () => {
		for (const raw of [
			'Choose a plan: https://repose.run/billing.',
			'You have no plan (https://repose.run/billing).',
			'See https://repose.run/billing, then try again.',
			'Your plan is full.'
		]) {
			const out = withoutBillingAddress(raw);
			expect(out).not.toMatch(/https?:/);
			expect(out).toMatch(/\.$/);
		}
	});
});
