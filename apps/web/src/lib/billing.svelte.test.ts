import { describe, expect, it, vi } from 'vitest';
import type { Billing, Me } from './api/types';

vi.mock('$app/environment', () => ({ browser: false }));

const getMeMock = vi.fn();
const getBillingMock = vi.fn();
vi.mock('./api/client', () => ({
	getMe: (...args: unknown[]) => getMeMock(...args),
	getBilling: (...args: unknown[]) => getBillingMock(...args)
}));

function makeMe(reason: string, eligible = false): Me {
	return {
		id: 'u1',
		handle: 'tester',
		billing: {
			status: 'none',
			cloud_trial: {
				eligible,
				days: 7,
				plan: 'solo',
				reason,
				seats_available: true,
				card_available: true
			}
		}
	} as unknown as Me;
}

function makeBilling(reason: string, eligible = false): Billing {
	return {
		status: 'none',
		plans: [],
		cloud_trial: {
			eligible,
			days: 7,
			plan: 'solo',
			reason,
			seats_available: true,
			card_available: true
		}
	} as unknown as Billing;
}

function deferred<T>() {
	let resolve!: (v: T) => void;
	const promise = new Promise<T>((r) => {
		resolve = r;
	});
	return { promise, resolve };
}

describe('billingStore.refresh', () => {
	it('runs a fresh read on maxAge: 0 and ignores stale in-flight responses', async () => {
		const { billingStore } = await import('./billing.svelte');

		const staleMe = deferred<Me>();
		const staleBill = deferred<Billing>();
		const freshMe = deferred<Me>();
		const freshBill = deferred<Billing>();

		getMeMock
			.mockReturnValueOnce(staleMe.promise)
			.mockReturnValueOnce(freshMe.promise);
		getBillingMock
			.mockReturnValueOnce(staleBill.promise)
			.mockReturnValueOnce(freshBill.promise);

		// Passive layout fetch starts before GitHub connect finishes.
		const p1 = billingStore.refresh({ maxAge: 30_000 });
		// Forced refresh fires right after GitHub connect completes.
		const p2 = billingStore.refresh({ maxAge: 0 });

		expect(getMeMock).toHaveBeenCalledTimes(2);
		expect(getBillingMock).toHaveBeenCalledTimes(2);

		// Fresh response arrives first.
		freshMe.resolve(makeMe('eligible', true));
		freshBill.resolve(makeBilling('eligible', true));
		await p2;

		expect(billingStore.me?.billing.cloud_trial?.eligible).toBe(true);
		expect(billingStore.info?.cloud_trial?.eligible).toBe(true);

		// Stale pre-connect response arrives late and must NOT overwrite fresh state.
		staleMe.resolve(makeMe('no_github', false));
		staleBill.resolve(makeBilling('no_github', false));
		await p1;

		expect(billingStore.me?.billing.cloud_trial?.eligible).toBe(true);
		expect(billingStore.info?.cloud_trial?.eligible).toBe(true);
	});
});
