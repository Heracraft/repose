import { describe, expect, it } from 'vitest';
import { agentName, historyNames, namesById, startedTag, startedWords } from './agentNames';
import type { AgentSignal } from '$lib/api/types';

// Local times, so the clock words read the same in any test zone.
const at = (h: number, m: number, s = 0, day = 30) =>
	new Date(2026, 10, day, h, m, s).toISOString();
const now = new Date(2026, 10, 30, 12, 0, 0);
const tmux: AgentSignal = {
	agent: 'claude',
	window: 'claude',
	state: 'idle',
	agent_id: 'tmux:claude',
	terminal: 'tmux:claude'
};
const d1: AgentSignal = {
	agent: 'claude',
	window: '',
	state: 'idle',
	agent_id: 'a0000000000000001',
	started_at: at(9, 12)
};
const d2: AgentSignal = {
	agent: 'claude',
	window: '',
	state: 'working',
	agent_id: 'a0000000000000002',
	started_at: at(10, 40)
};

describe('agentName (I-1784, rv-web P2-1)', () => {
	it('names a lone agent with no terminal by its agent, and a window by itself', () => {
		expect(agentName(d1, [tmux, d1], now)).toBe('claude');
		expect(agentName(tmux, [tmux, d1, d2], now)).toBe('claude');
	});

	it('tells two agents with no terminal apart by when they started', () => {
		expect(agentName(d1, [tmux, d1, d2], now)).toBe('claude (started 09:12)');
		expect(agentName(d2, [tmux, d1, d2], now)).toBe('claude (started 10:40)');
	});

	it('adds the day when it is not today, and seconds when two share a minute', () => {
		const y = { ...d1, started_at: at(23, 5, 0, 29) };
		expect(startedTag(y, [y, d2], now)).toBe('started yesterday 23:05');
		const a = { ...d1, started_at: at(9, 12, 3) };
		const b = { ...d2, started_at: at(9, 12, 41) };
		expect(startedTag(a, [a, b], now)).toBe('started 09:12:03');
		expect(startedTag(b, [a, b], now)).toBe('started 09:12:41');
	});

	it('numbers them in the machine order when no start is known', () => {
		const a = { ...d1, started_at: undefined };
		const b = { ...d2, started_at: undefined };
		expect(agentName(a, [a, b], now)).toBe('claude (1)');
		expect(agentName(b, [a, b], now)).toBe('claude (2)');
	});

	it('never uses the agent_id as a name', () => {
		for (const n of namesById([tmux, d1, d2], now).values()) expect(n).not.toMatch(/a0{15}/);
		expect([...namesById([tmux, d1, d2], now).keys()]).toEqual([
			'a0000000000000001',
			'a0000000000000002'
		]);
	});

	it('words a start on another day as dayLabel does', () => {
		expect(startedWords(at(8, 0, 0, 27), now)).toBe('started Fri 27 Nov 08:00');
	});
});

// rv-web pass 2 P3-1: the 10:40 session ends; its turns keep its name,
// and the survivor keeps its own.
describe('historyNames', () => {
	it('names an ended session by its own start, and the survivor by its own', () => {
		const known = new Map([
			[d1.agent_id!, { agent: 'claude', started_at: d1.started_at }],
			[d2.agent_id!, { agent: 'claude', started_at: d2.started_at }]
		]);
		const { list, names } = historyNames([tmux, d1], known, [d1.agent_id!, d2.agent_id!], now);
		expect(names.get(d2.agent_id!)).toBe('claude (started 10:40)');
		expect(names.get(d1.agent_id!)).toBe('claude (started 09:12)');
		expect(agentName(d1, list, now)).toBe('claude (started 09:12)');
	});

	it('marks an ended session whose start it never saw, only where a running one has its name', () => {
		const known = new Map([['a0000000000000009', { agent: 'claude' }]]);
		expect(
			historyNames([d1], known, ['a0000000000000009'], now).names.get('a0000000000000009')
		).toBe('claude (ended)');
		expect(historyNames([], known, ['a0000000000000009'], now).names.get('a0000000000000009')).toBe(
			'claude'
		);
	});

	it('changes nothing while every session runs', () => {
		const { names } = historyNames([tmux, d1, d2], new Map(), [d2.agent_id!], now);
		expect(names.get(d2.agent_id!)).toBe('claude (started 10:40)');
	});
});
