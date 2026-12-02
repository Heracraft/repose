import { describe, expect, it } from 'vitest';
import { stateWord } from './connectorState';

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
