import { describe, expect, it } from 'vitest';
import { followUpFor } from './followUp';
import type { AgentKind, Turn } from './types';

const working = { turns: [{ id: 't', streaming: true, steps: [] } as unknown as Turn] };
const compacting = {
	turns: [{ id: 't', streaming: true, steps: [{ kind: 'compaction' }] } as unknown as Turn]
};

describe('followUpFor', () => {
	it('steers by default on each agent that takes a message while it works', () => {
		for (const agent of ['claude', 'codex', 'agy', 'opencode', 'pi'] as AgentKind[]) {
			expect(followUpFor(agent, working)).toBe('steer');
			expect(followUpFor(agent, working, 'queue')).toBe('queue');
		}
	});

	it('interrupts an agent that takes none only when the person picks it', () => {
		expect(followUpFor('gemini', working)).toBe('queue');
		expect(followUpFor('gemini', working, 'steer')).toBe('interrupt');
	});

	it('waits for a manual compaction', () => {
		expect(followUpFor('claude', compacting)).toBe('queue');
		expect(followUpFor('claude', compacting, 'steer')).toBe('queue');
	});
});
