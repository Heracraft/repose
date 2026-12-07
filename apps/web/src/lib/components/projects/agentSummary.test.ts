import { describe, expect, it } from 'vitest';
import { agentSummary, agentWord } from './agentSummary';

describe('agentSummary', () => {
	it('names each agent once with its busiest state', () => {
		expect(
			agentSummary([
				{ agent: 'claude', state: 'idle', window: 'a' },
				{ agent: 'claude', state: 'working', window: 'b' },
				{ agent: 'pi', state: 'idle', window: 'pi' }
			] as never)
		).toEqual([
			{ agent: 'claude', state: 'working', sessions: 2 },
			{ agent: 'pi', state: 'idle', sessions: 1 }
		]);
	});
	it('says asks for a question and nothing for a plain run', () => {
		expect(agentWord('idle', true)).toBe('asks');
		expect(agentWord('running')).toBe('');
		expect(agentWord('stopped')).toBe('idle');
	});
});
