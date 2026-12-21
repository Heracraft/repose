import { describe, expect, it, vi } from 'vitest';
import { createRawSnippet, flushSync, mount, unmount } from 'svelte';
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

// I-2615: the field is for agents it can reach. A machine that runs only
// Workspace threads gets their notices and no line about what it cannot do.
describe('Conversation on a machine of Workspace threads', () => {
	const threads: Project = {
		...project,
		signals: {
			ssh_sessions: 0,
			tmux_clients: 0,
			agents: [{ agent: 'claude', window: '', state: 'working', agent_id: 'a9', inbox: false }]
		}
	};
	const from = (id: string, kind: string, more: Partial<ProjectEvent> = {}): ProjectEvent => ({
		id,
		ts: `2026-11-24T10:0${id.length}:00Z`,
		kind,
		agent: 'claude',
		// As the machine sends it for an agent with no terminal (I-1784).
		window: 'claude',
		agent_id: 'a9',
		summary: id,
		...more
	});
	function draw(p: Project, events: ProjectEvent[]) {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const comp = mount(Conversation, {
			target,
			props: { project: p, initial: { says: [], events }, questions: [] }
		});
		flushSync();
		return {
			target,
			done: () => {
				unmount(comp);
				target.remove();
			}
		};
	}

	it("keeps a thread's notice, drops its turn output, and draws no field and no refusal", () => {
		const { target, done } = draw(threads, [
			from('turn', 'completed'),
			from('notice', 'agent_message')
		]);
		expect(target.querySelectorAll('ol.thread > li')).toHaveLength(1);
		expect(target.querySelector('textarea')).toBeNull();
		expect(target.querySelector('[data-testid="convo-off"]')).toBeNull();
		done();
	});

	it('draws nothing while the lead shows Threads, and its heading gives way to the control', () => {
		const events = [from('notice', 'agent_message')];
		const hidden = document.createElement('div');
		const off = mount(Conversation, {
			target: hidden,
			props: { project: threads, initial: { says: [], events }, questions: [], shown: false }
		});
		flushSync();
		expect(hidden.querySelector('[data-testid="conversation"]')).toBeNull();
		unmount(off);

		const target = document.createElement('div');
		const sides = createRawSnippet(() => ({ render: () => '<div data-testid="sides"></div>' }));
		const on = mount(Conversation, {
			target,
			props: { project: threads, initial: { says: [], events }, questions: [], sides }
		});
		flushSync();
		const head = target.querySelector('.hk-section-head');
		expect(head?.querySelector('[data-testid="sides"]')).not.toBeNull();
		expect(head?.querySelector('h2.hk-h2-app')).toBeNull();
		expect(head?.querySelectorAll('h2')).toHaveLength(1);
		unmount(on);
	});

	it('draws nothing when the threads said nothing to you', () => {
		const { target, done } = draw(threads, [from('turn', 'completed')]);
		expect(target.querySelector('[data-testid="conversation"]')).toBeNull();
		done();
	});

	it('offers a start only after an agent in a terminal, on a stopped machine', () => {
		const stopped: Project = { ...threads, state: 'stopped' };
		const afterThread = draw(stopped, [from('notice', 'agent_message')]);
		expect(afterThread.target.querySelector('[data-testid="convo-off"]')).toBeNull();
		afterThread.done();
		const afterTerminal = draw(stopped, [
			from('reply', 'completed', { window: 'main', agent_id: undefined })
		]);
		expect(afterTerminal.target.querySelector('[data-testid="convo-off"]')).not.toBeNull();
		afterTerminal.done();
	});
});
