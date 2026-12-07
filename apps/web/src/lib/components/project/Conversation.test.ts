import { describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import Conversation from './Conversation.svelte';
import type { Project, ProjectEvent, Question } from '$lib/api/types';

vi.mock('$app/environment', () => ({ browser: false }));
vi.mock('$lib/api/client', () => ({
	listEventsPage: vi.fn().mockResolvedValue({ events: [] }),
	listSays: vi.fn().mockResolvedValue([]),
	listQuestions: vi.fn().mockResolvedValue([]),
	sayToAgent: vi.fn()
}));
vi.stubGlobal(
	'ResizeObserver',
	class {
		observe() {}
		disconnect() {}
	}
);

const project: Project = {
	id: 'p1',
	name: 'demo',
	slug: 'demo',
	remote_url: 'github.com/heracraft/demo',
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
	signals: {
		ssh_sessions: 0,
		tmux_clients: 0,
		agents: [{ agent: 'claude', window: 'claude', state: 'idle' }]
	}
};

const ev = (id: string, ts: string, summary: string, agent = 'shell'): ProjectEvent => ({
	id,
	ts,
	kind: 'agent_question',
	agent,
	window: agent,
	summary
});

const q = (id: string, created_at: string, text: string, agent = 'shell'): Question => ({
	id,
	project_id: 'p1',
	project: 'demo',
	agent,
	window: agent,
	text,
	options: ['yes', 'no'],
	state: 'pending',
	answer: null,
	answered_via: null,
	created_at,
	expires_at: '2026-11-24T11:00:00Z',
	answered_at: null
});

describe('Conversation question links', () => {
	it('links only a still-open question to Waiting on you, not an answered one', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const comp = mount(Conversation, {
			target,
			props: {
				project,
				initial: {
					says: [],
					events: [
						ev('e1', '2026-11-24T10:00:00Z', 'Already answered question?'),
						ev('e2', '2026-11-24T10:05:00Z', 'Still open question?')
					]
				},
				questions: [q('q2', '2026-11-24T10:05:00Z', 'Still open question?')]
			}
		});
		flushSync();

		const items = [...target.querySelectorAll('ol.thread > li')];
		expect(items).toHaveLength(2);

		// An answered question has no link to Waiting on you and no open marker.
		expect(items[0].textContent).toContain('Already answered question?');
		expect(items[0].querySelector('a[href="#questions"]')).toBeNull();
		expect(items[0].querySelector('.verb')?.getAttribute('data-open')).not.toBe('true');

		// An open question links to Waiting on you and carries the open marker.
		expect(items[1].textContent).toContain('Still open question?');
		expect(items[1].querySelector('a[href="#questions"]')).not.toBeNull();
		expect(items[1].querySelector('.verb')?.getAttribute('data-open')).toBe('true');

		unmount(comp);
		target.remove();
	});

	it('links nothing to Waiting on you when no question is open', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const comp = mount(Conversation, {
			target,
			props: {
				project,
				initial: {
					says: [],
					events: [ev('e1', '2026-11-24T10:00:00Z', 'Finished question?')]
				},
				questions: []
			}
		});
		flushSync();

		expect(target.querySelector('a[href="#questions"]')).toBeNull();

		unmount(comp);
		target.remove();
	});
});
