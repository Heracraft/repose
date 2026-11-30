import { describe, expect, it } from 'vitest';
import type { Project, Question } from '$lib/api/types';
import { promptWaits } from './prompts';

function p(
	id: string,
	state: string,
	agents: { agent: string; window: string; state: string; agent_id?: string; inbox?: boolean }[]
) {
	return { id, name: id, state, signals: { agents } } as unknown as Project;
}
function q(project_id: string, agent: string, window = ''): Question {
	return { id: `q-${agent}`, project_id, agent, window, state: 'pending' } as unknown as Question;
}

describe('promptWaits', () => {
	it('lists agents at a terminal prompt on running machines, by window else agent', () => {
		const waits = promptWaits(
			[
				p('a', 'running', [
					{ agent: 'claude', window: 'claude-2', state: 'needs_input' },
					{ agent: 'codex', window: 'codex', state: 'working' },
					{ agent: 'opencode', window: '', state: 'needs_input' }
				]),
				p('b', 'stopped', [{ agent: 'claude', window: 'claude', state: 'needs_input' }])
			],
			[]
		);
		expect(waits.map((w) => `${w.name}@${w.project.id}`)).toEqual(['claude-2@a', 'opencode@a']);
	});

	it('leaves out an agent whose question is pending on that project', () => {
		const projects = [
			p('a', 'running', [{ agent: 'claude', window: 'claude', state: 'needs_input' }])
		];
		expect(promptWaits(projects, [q('a', 'claude')])).toEqual([]);
		expect(promptWaits(projects, [q('b', 'claude')])).toHaveLength(1);
	});

	// Review F4 (ENG-259, I-1766): an agent outside any terminal is
	// answered in Messages only when a message can reach it, and the way
	// there names it, so the box opens on that agent.
	it('says which agents a message reaches, and names the one to send to', () => {
		const waits = promptWaits(
			[
				p('a', 'running', [
					{ agent: 'claude', window: 'claude-2', state: 'needs_input' },
					{ agent: 'claude', window: '', agent_id: 'a1', inbox: true, state: 'needs_input' },
					{ agent: 'claude', window: '', agent_id: 'a2', inbox: false, state: 'needs_input' },
					{ agent: 'gemini', window: '', agent_id: 'a3', state: 'needs_input' }
				])
			],
			[]
		);
		expect(waits.map((w) => [w.name, w.outside, w.to, w.reachable])).toEqual([
			['claude-2', false, 'claude-2', true],
			['claude', true, 'a1', true],
			['claude', true, 'a2', false],
			['gemini', true, 'a3', false]
		]);
	});
});
