import { describe, expect, it } from 'vitest';
import { alternateFollowUpFor, followUpFor } from './followUp';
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

	it('respects a queue default preference on steerable agents while allowing per-thread steer', () => {
		for (const agent of ['claude', 'codex', 'agy', 'opencode', 'pi'] as AgentKind[]) {
			expect(followUpFor(agent, working, null, 'queue')).toBe('queue');
			expect(followUpFor(agent, working, 'steer', 'queue')).toBe('steer');
		}
	});

	it('interrupts an agent that takes none only when the person picks it', () => {
		expect(followUpFor('gemini', working)).toBe('queue');
		expect(followUpFor('gemini', working, 'steer')).toBe('interrupt');
		expect(followUpFor('gemini', working, null, 'queue')).toBe('queue');
	});

	it('waits for a manual compaction', () => {
		expect(followUpFor('claude', compacting)).toBe('queue');
		expect(followUpFor('claude', compacting, 'steer')).toBe('queue');
	});
});

describe('alternateFollowUpFor', () => {
	it('queues next when the active mode steers, and steers when the active mode queues', () => {
		expect(alternateFollowUpFor('claude', working, 'steer')).toBe('queue');
		expect(alternateFollowUpFor('claude', working, 'queue')).toBe('steer');
		expect(alternateFollowUpFor('codex', working, 'steer')).toBe('queue');
	});

	it('interrupts non-steerable agents when active mode queues, and queues when active mode interrupts', () => {
		expect(alternateFollowUpFor('gemini', working, 'queue')).toBe('interrupt');
		expect(alternateFollowUpFor('gemini', working, 'interrupt')).toBe('queue');
	});

	it('always queues during manual compaction', () => {
		expect(alternateFollowUpFor('claude', compacting, 'queue')).toBe('queue');
		expect(alternateFollowUpFor('claude', compacting, 'steer')).toBe('queue');
	});
});
