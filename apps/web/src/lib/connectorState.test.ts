import { describe, expect, it } from 'vitest';
import { stateWord } from './connectorState';

describe('stateWord', () => {
	it('says one word per state, and no token for a federated connector', () => {
		expect(stateWord('ok')).toBe('Working');
		expect(stateWord('broken', 'setup', 'federate')).toBe('Not set up yet');
		expect(stateWord('broken', 'check_failed', 'federate')).toBe('Roles refused');
		expect(stateWord('broken', 'auth_failed', 'relay')).toBe('Token stopped working');
		expect(stateWord('broken', 'signin_needed', 'mint')).toBe('Sign-in needed');
	});
});
