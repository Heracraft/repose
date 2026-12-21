import { describe, expect, it } from 'vitest';
import { agentSummary, agentWord, agentsFact } from './agentSummary';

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
	// I-2615: the row that shows one or two kinds shows the ones that
	// matter, whatever order the machine listed them in.
	it('puts asking first, then working, a plain run, and idle', () => {
		const order = agentSummary([
			{ agent: 'agy', state: 'idle', window: '' },
			{ agent: 'pi', state: 'running', window: 'pi' },
			{ agent: 'codex', state: 'working', window: 'codex' },
			{ agent: 'claude', state: 'needs_input', window: 'claude' }
		] as never).map((l) => l.agent);
		expect(order).toEqual(['claude', 'codex', 'pi', 'agy']);
	});
	it('says ten sessions of one agent once on a phone row, and counts the other kinds', () => {
		const ten = Array.from({ length: 10 }, () => ({ agent: 'agy', state: 'idle', window: '' }));
		expect(agentsFact(ten as never)).toBe('agy');
		const mixed = [...ten, { agent: 'claude', state: 'working', window: '' }];
		const fact = agentsFact(mixed as never);
		expect(fact.startsWith('claude')).toBe(true);
		expect(fact.endsWith('+1')).toBe(true);
		expect(agentsFact([])).toBe('');
	});
	it('says asks for a question and nothing for a plain run', () => {
		expect(agentWord('idle', true)).toBe('asks');
		expect(agentWord('running')).toBe('');
		expect(agentWord('stopped')).toBe('idle');
	});
});
