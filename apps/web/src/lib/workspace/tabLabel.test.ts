import { describe, expect, it } from 'vitest';
import { lineRestatesTitle, tabLabel } from './tabLabel';

describe('a tab label', () => {
	it('keeps the number at the end when another open title starts the same', () => {
		const a = 'Verify narrow postgres:read connector grant expiry recovery (#105)';
		const b = 'Verify narrow postgres:read connector grant expiry recovery (#120)';
		expect(tabLabel(b, [a, 'Unrelated'])).toEqual({
			head: 'Verify narrow postgres:read connector grant expiry recovery',
			tail: '(#120)'
		});
		expect(tabLabel('Retry policy for webhooks v2', ['Retry policy for webhooks v3']).tail).toBe('v2');
	});

	it('gives a numbered title all its room when no open title is like it', () => {
		expect(tabLabel('Tighten webhook HMAC timestamp replay window (#101)', ['Remove stale retry loop (#102)'])).toEqual({
			head: 'Tighten webhook HMAC timestamp replay window (#101)',
			tail: ''
		});
		expect(tabLabel('Fix flaky test #7').tail).toBe('');
	});

	it('keeps the last word when another open title starts the same and ends otherwise', () => {
		const others = ['Tighten ledger rounding for refunds', 'Unrelated'];
		expect(tabLabel('Tighten ledger rounding for disputes', others)).toEqual({
			head: 'Tighten ledger rounding for',
			tail: 'disputes'
		});
	});

	it('leaves a title alone when nothing near it is alike', () => {
		expect(tabLabel('Investigate staging gateway latency', ['Verify retry tests'])).toEqual({
			head: 'Investigate staging gateway latency',
			tail: ''
		});
		// The same last word tells nothing apart.
		expect(tabLabel('Tighten ledger rounding now', ['Tighten ledger rounding again now']).tail).toBe('');
	});

	it('does not split a title that is one word or all number', () => {
		expect(tabLabel('Untitled')).toEqual({ head: 'Untitled', tail: '' });
		expect(tabLabel('42')).toEqual({ head: '42', tail: '' });
	});
});

describe('lineRestatesTitle', () => {
	const title = 'Remove stale retry loop on 409 idempotency conflict (#102)';

	it('calls a line that says the title again', () => {
		expect(lineRestatesTitle('Updated implementation for remove stale retry loop on 40', title)).toBe(true);
		expect(lineRestatesTitle('Remove stale retry loop on 409 idempotency conflict.', title)).toBe(true);
		expect(lineRestatesTitle('Fix auth', 'Fix auth')).toBe(true);
		// What it adds lies past what one row shows.
		expect(
			lineRestatesTitle(
				'Updated implementation for fix csv parser trailing newline handling in recon import and verified node --test passes.',
				'Fix CSV parser trailing newline handling in recon import (#104)'
			)
		).toBe(true);
	});

	it('keeps a line that says more than the title', () => {
		expect(lineRestatesTitle('The retry loop is gone and 9 of 9 tests pass. Merge it?', title)).toBe(false);
		expect(lineRestatesTitle('Fix auth is done, two tests still fail in ledger.test.mjs', 'Fix auth')).toBe(false);
		expect(lineRestatesTitle('Waiting on your answer about the fee cap', 'Triage duplicate charges')).toBe(false);
		expect(lineRestatesTitle('', title)).toBe(false);
	});
});
