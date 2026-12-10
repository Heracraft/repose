import { describe, expect, it } from 'vitest';
import { grantPendingWord, isGrantRefused, stateWord } from './connectorState';

describe('stateWord', () => {
	it('says one word per state, and no token for a federated connector', () => {
		const words = [
			stateWord('ok'),
			stateWord('broken', 'setup', 'federate'),
			stateWord('broken', 'check_failed', 'federate'),
			stateWord('broken', 'auth_failed', 'relay'),
			stateWord('broken', 'signin_needed', 'mint')
		];
		expect(new Set(words).size).toBe(words.length);
		for (const reason of ['setup', 'check_failed', 'auth_failed']) {
			expect(stateWord('broken', reason, 'federate'), reason).not.toMatch(/token/i);
		}
	});
});

describe('grantPendingWord', () => {
	it('names refusals instead of hiding them behind Setting up', () => {
		expect(grantPendingWord(undefined)).toBe('Setting up');
		expect(grantPendingWord('creating')).toBe('Setting up');
		expect(grantPendingWord('provider_refused')).toBe('Refused by provider');
		expect(grantPendingWord('no_repositories')).toBe('No matching repositories');
		expect(grantPendingWord('connector_broken')).toBe('Connector broken');
		expect(isGrantRefused('creating')).toBe(false);
		expect(isGrantRefused('provider_refused')).toBe(true);
		expect(isGrantRefused('no_repositories')).toBe(true);
		expect(isGrantRefused('connector_broken')).toBe(true);
	});
});
