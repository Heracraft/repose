import { describe, expect, it } from 'vitest';
import { billingMode, footerLines, planLine, type BillingFacts } from './billingMode';
import type { Billing, Me, Subscription } from './api/types';

// The rail footer and the phone's plan line, one row of ia-final 1.2 and
// 1.3 each (DECISIONS I-841).
const NOW = Date.parse('2026-10-21T12:00:00Z');

function me(status: Me['billing']['status']): Me {
	return { billing: { status } } as Me;
}

function sub(over: Partial<Subscription> = {}): Subscription {
	return {
		plan: 'pro',
		status: 'active',
		seats: 4,
		period_start: '2026-10-21T12:00:00Z',
		period_end: '2026-11-21T12:00:00Z',
		next_billed_at: '2026-11-21T12:00:00Z',
		trial_end: null,
		cancel_at: null,
		scheduled_plan: null,
		...over
	};
}

function billing(over: Partial<Billing> = {}): Billing {
	return {
		subscription: null,
		usage: { memory_gb: 32 } as Billing['usage'],
		plans: [
			{ id: 'solo', name: 'Solo', available: true },
			{ id: 'plus', name: 'Plus', available: true },
			{ id: 'pro', name: 'Pro', available: true }
		] as Billing['plans'],
		seats: { total: 30, held: 12, free: 18, waiting: 0 },
		waitlist: null,
		...over
	};
}

const facts = (m: Me, b: Billing): BillingFacts => ({ me: m, billing: b, off: false });

/** The mode, and what the rail's footer and the phone's plan line draw for it. */
function view(f: BillingFacts, running = 28) {
	const mode = billingMode(f, NOW);
	return { mode, foot: footerLines(mode, f, running), line: planLine(mode, f) };
}

describe('billing mode, footer and plan line', () => {
	it('draws nothing while unknown or off', () => {
		expect(view({ off: false })).toEqual({ mode: 'unknown', foot: undefined, line: undefined });
		expect(view({ off: true })).toEqual({ mode: 'off', foot: undefined, line: undefined });
	});

	it('exempt: the memory running, no plan', () => {
		const v = view(facts(me('exempt'), billing()));
		expect(v.mode).toBe('exempt');
		expect(v.foot).toMatchObject({ state: '28 GB', link: false });
		expect(v.foot?.name).toBeUndefined();
		expect(v.line).toBeUndefined();
	});

	it('no plan, on the waitlist, seats full, a held seat: each its own line, each a link', () => {
		const full = billing({
			plans: billing().plans.map((p) => ({ ...p, available: false }))
		});
		const waitlist = billing({ waitlist: { position: 3, joined_at: '2026-10-20T00:00:00Z' } });
		const held = billing({
			waitlist: {
				position: 1,
				joined_at: '2026-10-20T00:00:00Z',
				hold_until: '2026-10-23T12:00:00Z'
			}
		});
		const views = [billing(), waitlist, full, held].map((b) => view(facts(me('none'), b)));
		expect(views.map((v) => v.mode)).toEqual(['none', 'waitlist', 'full', 'held']);
		expect(views[0].foot?.name).toBeUndefined();
		for (const v of views) {
			expect(v.foot, v.mode).toMatchObject({ link: true });
			expect(v.foot?.tone, v.mode).toBeUndefined();
			expect(v.line, v.mode).toBeDefined();
			expect(v.line?.tone, v.mode).toBeUndefined();
		}
		expect(new Set(views.map((v) => v.foot?.state)).size).toBe(views.length);
		const expired = billing({
			waitlist: {
				position: 1,
				joined_at: '2026-10-20T00:00:00Z',
				hold_until: '2026-10-20T12:00:00Z'
			}
		});
		expect(view(facts(me('none'), expired)).mode).toBe('waitlist');
	});

	it('active hosted pass shows Pass label, plan name, end date and no trouble line', () => {
		const v = view(
			facts(
				me('none'),
				billing({
					pass: {
						plan: 'plus',
						seats: 2,
						starts_at: '2026-10-14T12:00:00Z',
						ends_at: '2026-10-28T12:00:00Z',
						active: true
					}
				})
			)
		);
		expect(v.mode).toBe('pass');
		expect(v.foot).toMatchObject({ label: 'Pass', name: 'Plus', link: false });
		expect(v.foot?.state).toBe('Ends 28 Oct');
		expect(v.line).toBeUndefined();
	});

	it('active cardless cloud trial shows Free trial label, Solo name, end date and no trouble line', () => {
		const v = view(
			facts(
				me('none'),
				billing({
					pass: {
						plan: 'solo',
						kind: 'cloud_trial',
						seats: 1,
						disk_gb: 50,
						egress_gb: 25,
						starts_at: '2026-10-14T12:00:00Z',
						ends_at: '2026-10-28T12:00:00Z',
						active: true
					}
				})
			)
		);
		expect(v.mode).toBe('pass');
		expect(v.foot).toMatchObject({ label: 'Free trial', name: 'Solo', link: false });
		expect(v.foot?.state).toBe('Ends 28 Oct');
		expect(v.line).toBeUndefined();
	});

	it('trial, active, over, cancelled, scheduled', () => {
		const trial = view(
			facts(
				me('trial'),
				billing({
					subscription: sub({ plan: 'solo', status: 'trialing', trial_end: '2026-10-28T12:00:00Z' })
				})
			)
		);
		expect(trial.mode).toBe('trial');
		expect(trial.foot).toMatchObject({ name: 'Solo', link: false });
		expect(trial.foot?.state).toContain('2026-10-28');
		expect(trial.line).toBeUndefined();
		const active = billing({ subscription: sub() });
		expect(view(facts(me('active'), active)).foot).toMatchObject({
			name: 'Pro',
			state: '28 GB of 32 GB running',
			link: false
		});
		expect(view(facts(me('active'), active), 36).foot?.state).toBe('36 GB of 32 GB running · over');
		const cancelled = view(
			facts(me('active'), billing({ subscription: sub({ cancel_at: '2026-11-21T12:00:00Z' }) }))
		);
		expect(cancelled.mode).toBe('cancelled');
		expect(cancelled.foot?.state).toContain('2026-11-21');
		const scheduled = view(
			facts(me('active'), billing({ subscription: sub({ scheduled_plan: 'plus' }) }))
		);
		expect(scheduled.mode).toBe('scheduled');
		expect(scheduled.foot?.state).toContain('Plus');
		expect(scheduled.foot?.state).toContain('2026-11-21');
	});

	it('payment failed carries an amber dot, suspended a red one, both a link', () => {
		const pd = billing({ subscription: sub({ status: 'past_due' }) });
		const pastDue = view(facts(me('past_due'), pd));
		expect(pastDue.mode).toBe('past_due');
		expect(pastDue.foot).toMatchObject({ name: 'Pro', link: true, tone: 'warn' });
		expect(pastDue.line?.tone).toBe('warn');
		expect(pastDue.line?.text).toContain('Pro');
		const suspended = view(facts(me('suspended'), pd));
		expect(suspended.mode).toBe('suspended');
		expect(suspended.foot).toMatchObject({ name: 'Pro', link: true, tone: 'err' });
		expect(suspended.line?.tone).toBe('err');
	});

	it('handles partial billing payloads without plans or usage arrays without throwing', () => {
		const partial = { subscription: null } as unknown as Billing;
		expect(view(facts(me('active'), partial)).mode).toBe('none');
		const partialActive = { subscription: sub() } as unknown as Billing;
		expect(view(facts(me('active'), partialActive), 12).foot).toMatchObject({
			name: 'Pro',
			state: '12 GB running'
		});
	});
});
