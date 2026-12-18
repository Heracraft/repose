import { describe, expect, it } from 'vitest';
import {
	ANY_OWN_HOST,
	REPOSE_SERVERS,
	defaultRunsOn,
	isComposerLocked,
	isSubscriptionRequired,
	isWaitingForHost,
	lacksCloudPlan
} from './newMachine';

const waiting = { id: 'h-wait', state: 'registering' };
const ready = { id: 'h-ready', state: 'ready' };

describe('new machine host choice', () => {
	it('prefers a ready host over a registering one', () => {
		expect(defaultRunsOn([waiting, ready])).toBe('h-ready');
	});

	it('keeps any-host when every host is ready or there is one host', () => {
		expect(defaultRunsOn([ready, { id: 'h2', state: 'ready' }])).toBe(ANY_OWN_HOST);
		expect(defaultRunsOn([waiting])).toBe(ANY_OWN_HOST);
		expect(defaultRunsOn([])).toBe(ANY_OWN_HOST);
	});

	it('reports a waiting host for the selection that lands on it', () => {
		expect(isWaitingForHost([waiting], ANY_OWN_HOST)).toBe(true);
		expect(isWaitingForHost([waiting, ready], 'h-wait')).toBe(true);
		expect(isWaitingForHost([waiting, ready], 'h-ready')).toBe(false);
		expect(isWaitingForHost([waiting, ready], ANY_OWN_HOST)).toBe(false);
		expect(isWaitingForHost([waiting], REPOSE_SERVERS)).toBe(false);
	});
});

describe('new machine plan refusal', () => {
	it('recognises 402 and subscription_required', () => {
		expect(isSubscriptionRequired({ status: 402 })).toBe(true);
		expect(isSubscriptionRequired({ status: 403, code: 'subscription_required' })).toBe(true);
		expect(isSubscriptionRequired({ status: 409, code: 'name_taken' })).toBe(false);
		expect(isSubscriptionRequired(new Error('boom'))).toBe(false);
		expect(isSubscriptionRequired(null)).toBe(false);
	});

	it('treats no-plan billing modes as lacking a cloud plan', () => {
		expect(lacksCloudPlan('none')).toBe(true);
		expect(lacksCloudPlan('active')).toBe(false);
		expect(lacksCloudPlan('trial')).toBe(false);
		expect(lacksCloudPlan('pass')).toBe(false);
		expect(lacksCloudPlan('unknown')).toBe(false);
	});

	it('locks the empty workspace composer once initialized with zero machines', () => {
		expect(isComposerLocked({ initialized: true, machineCount: 0 })).toBe(true);
		expect(isComposerLocked({ initialized: false, machineCount: 0 })).toBe(false);
		expect(isComposerLocked({ initialized: true, machineCount: 2 })).toBe(false);
	});
});
