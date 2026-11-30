import { describe, expect, it } from 'vitest';
import type { Project, Question } from '$lib/api/types';
import { promptWaits } from './prompts';

function p(id: string, state: string, agents: { agent: string; window: string; state: string }[]) {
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
});
