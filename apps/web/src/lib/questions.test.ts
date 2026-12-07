import { describe, expect, it, beforeEach, vi } from 'vitest';
import type { Project, Question } from './api/types';

vi.mock('$lib/api/client', () => ({
	listQuestions: vi.fn().mockResolvedValue([]),
	listProjects: vi.fn().mockResolvedValue([])
}));

import { pendingQuestions } from './questions.svelte';
import { projectsStore } from './projects.svelte';

const makeProject = (id: string, over: Partial<Project> = {}): Project => ({
	id,
	name: `proj-${id}`,
	slug: `proj-${id}`,
	remote_url: `github.com/heracraft/proj-${id}`,
	class: 'small',
	state: 'running',
	agent_default: 'claude',
	hold_base_updates: false,
	base_version: 'v1',
	config_revision_id: 'r1',
	volume_bytes: 10 * 1024 * 1024 * 1024,
	created_at: '2026-11-24T09:00:00Z',
	cost_today_cents: 0,
	cost_month_cents: 0,
	...over
});

const makeQuestion = (id: string, project_id: string, over: Partial<Question> = {}): Question => ({
	id,
	project_id,
	project: `proj-${project_id}`,
	agent: 'claude',
	window: 'claude',
	text: `Question ${id}?`,
	options: ['yes', 'no'],
	state: 'pending',
	answer: null,
	answered_via: null,
	created_at: '2026-11-24T10:00:00Z',
	expires_at: '2026-11-24T10:30:00Z',
	answered_at: null,
	...over
});

describe('pendingQuestions and projectsStore reactivity (ENG-384)', () => {
	beforeEach(() => {
		projectsStore.set([]);
		pendingQuestions.set([]);
	});

	it('merges a single project question list without dropping other projects', () => {
		pendingQuestions.set([makeQuestion('q1', 'p1'), makeQuestion('q2', 'p2')]);
		expect(pendingQuestions.count).toBe(2);
		expect(pendingQuestions.waiting('p1')).toBe(true);
		expect(pendingQuestions.waiting('p2')).toBe(true);

		pendingQuestions.setForProject('p1', [makeQuestion('q1', 'p1'), makeQuestion('q3', 'p1')]);
		expect(pendingQuestions.count).toBe(3);
		expect(pendingQuestions.byProject.get('p1')).toBe(2);
		expect(pendingQuestions.byProject.get('p2')).toBe(1);

		pendingQuestions.setForProject('p1', []);
		expect(pendingQuestions.count).toBe(1);
		expect(pendingQuestions.waiting('p1')).toBe(false);
		expect(pendingQuestions.waiting('p2')).toBe(true);
	});

	it('removes an answered question immediately from count and waiting()', () => {
		pendingQuestions.set([makeQuestion('q1', 'p1'), makeQuestion('q2', 'p2')]);
		pendingQuestions.remove('q1');
		expect(pendingQuestions.count).toBe(1);
		expect(pendingQuestions.waiting('p1')).toBe(false);
		expect(pendingQuestions.waiting('p2')).toBe(true);
	});

	it('patches project signals so terminal prompt waits update reactively', () => {
		const p1 = makeProject('p1', {
			signals: {
				ssh_sessions: 0,
				tmux_clients: 0,
				agents: [{ agent: 'claude', window: 'claude', state: 'working' }]
			}
		});
		projectsStore.set([p1]);
		expect(pendingQuestions.count).toBe(0);
		expect(pendingQuestions.waiting('p1')).toBe(false);

		// Same state/name/resting, but signals changed to needs_input.
		projectsStore.patch({
			...p1,
			signals: {
				ssh_sessions: 0,
				tmux_clients: 0,
				agents: [{ agent: 'claude', window: 'claude', state: 'needs_input' }]
			}
		});
		expect(pendingQuestions.count).toBe(1);
		expect(pendingQuestions.waiting('p1')).toBe(true);
	});
});
