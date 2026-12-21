import { describe, expect, it } from 'vitest';
import type { ProjectEvent, Question, Say } from '$lib/api/types';
import {
	agentVerb,
	isQuestionOpen,
	keepNotices,
	mergeThread,
	pickWindow,
	readAgentEvents,
	sayKey,
	sayLine,
	sayable,
	splitAgents,
	withoutUnreachable
} from './thread';

const say = (id: string, at: string, s: Partial<Say> = {}): Say => ({
	id,
	project_id: 'p',
	window: 'claude',
	text: `said ${id}`,
	state: 'delivered',
	created_at: at,
	...s
});
const ev = (id: string, ts: string, e: Partial<ProjectEvent> = {}): ProjectEvent =>
	({
		id,
		ts,
		kind: 'completed',
		agent: 'claude',
		window: 'claude',
		summary: `reply ${id}`,
		...e
	}) as ProjectEvent;

describe('mergeThread', () => {
	it('puts both halves in one list, oldest first', () => {
		const t = mergeThread(
			[say('s2', '2026-11-24T10:02:00Z'), say('s1', '2026-11-24T10:00:00Z')],
			[ev('e1', '2026-11-24T10:01:00Z'), ev('e2', '2026-11-24T10:03:00Z')]
		);
		expect(t.map((i) => i.id)).toEqual(['s1', 'e1', 's2', 'e2']);
		expect(t[0]).toMatchObject({ from: 'you', text: 'said s1', state: 'delivered' });
		expect(t[1]).toMatchObject({ from: 'agent', who: 'claude', text: 'reply e1' });
	});

	it("leaves out the machine's own events and kinds that are not an agent speaking", () => {
		const t = mergeThread(
			[],
			[
				ev('e1', '2026-11-24T10:00:00Z', { kind: 'started', agent: undefined, window: undefined }),
				ev('e2', '2026-11-24T10:01:00Z', { kind: 'agent_prompted' }),
				ev('e3', '2026-11-24T10:02:00Z', { kind: 'error', agent: undefined, window: undefined }),
				ev('e4', '2026-11-24T10:03:00Z', { kind: 'agent_question' })
			]
		);
		expect(t.map((i) => i.id)).toEqual(['e4']);
	});

	it('keeps the newest of a long history', () => {
		const says = Array.from({ length: 10 }, (_, i) => say(`s${i}`, `2026-11-24T10:0${i}:00Z`));
		expect(mergeThread(says, [], 3).map((i) => i.id)).toEqual(['s7', 's8', 's9']);
	});
});

describe('sayLine', () => {
	it('says what became of the message, in every state', () => {
		const states = ['sending', 'waiting', 'replaced', 'failed', 'delivered'] as const;
		const lines = states.map((state) => sayLine({ state, window: 'claude' }));
		expect(new Set(lines).size).toBe(states.length);
		expect(sayLine({ state: 'delivered', window: 'claude' })).toContain('claude');
		expect(sayLine({ state: 'waiting', window: 'codex-2' })).toContain('codex-2');
		// With no window it names no one, and leaves no gap where the name goes.
		for (const state of ['delivered', 'waiting'] as const) {
			expect(sayLine({ state, window: '' }).split(' ')).not.toContain('');
		}
	});
});

describe('agentVerb', () => {
	it('marks the kinds that ask for the owner, and nothing on a plain reply', () => {
		expect(agentVerb('completed')).toBe('');
		expect(agentVerb('agent_message')).toBe('');
		expect(agentVerb('agent_question')).toBe('asks');
		expect(agentVerb('needs_input')).toBe('needs input');
	});
});

describe('pickWindow', () => {
	const agents = [
		{ agent: 'claude', window: 'claude', state: 'idle' },
		{ agent: 'codex', window: 'codex-2', state: 'working' }
	];
	it('is undefined with no agent running', () => {
		expect(pickWindow([], [])).toBeUndefined();
	});
	it("takes the owner's pick while that agent still runs", () => {
		expect(pickWindow(agents, [], 'codex-2')).toBe('codex-2');
		expect(pickWindow(agents, [], 'gone')).toBe('claude');
	});
	it('else the agent that spoke last', () => {
		const t = mergeThread(
			[],
			[ev('e1', '2026-11-24T10:00:00Z', { agent: 'codex', window: 'codex-2' })]
		);
		expect(pickWindow(agents, t)).toBe('codex-2');
	});
});

// I-1766: a Claude Code with no terminal takes a message through its
// inbox, addressed by its agent_id; any other agent outside a terminal
// takes none.
describe('a windowless agent', () => {
	const tmux = {
		agent: 'claude',
		window: 'claude',
		state: 'idle',
		agent_id: 'a5f0c2e19b7d4a630',
		terminal: 'tmux:claude'
	};
	const desktop = {
		agent: 'claude',
		window: '',
		state: 'idle',
		agent_id: 'a3e81b07c4d29f560',
		terminal: ''
	};
	it('is addressed by its agent_id', () => {
		expect(sayKey(desktop)).toBe('a3e81b07c4d29f560');
		expect(sayKey(tmux)).toBe('claude');
		expect(sayKey({ agent: 'claude', window: '', state: 'idle' })).toBe('claude');
	});
	it('takes a message only when it is Claude Code', () => {
		expect(sayable(desktop)).toBe(true);
		expect(sayable({ ...desktop, agent: 'codex' })).toBe(false);
		expect(sayable(tmux)).toBe(true);
	});
	it('is the pick when it spoke last, and a window of that name wins', () => {
		const t = mergeThread(
			[],
			[ev('e1', '2026-11-24T10:00:00Z', { agent: 'claude', window: 'claude' })]
		);
		expect(pickWindow([desktop], t)).toBe('a3e81b07c4d29f560');
		expect(pickWindow([desktop, tmux], t)).toBe('claude');
		expect(pickWindow([desktop, tmux], [], 'a3e81b07c4d29f560')).toBe('a3e81b07c4d29f560');
	});
	// rv-web P3-3, I-1784: one whose machine has no inbox for it is not a target.
	it('is not offered when the machine has no inbox for it', () => {
		expect(sayable({ ...desktop, inbox: false })).toBe(false);
		expect(sayable({ ...desktop, inbox: true })).toBe(true);
	});
	// rv-web P2-1, I-1764: two sessions of one name; the one the thread
	// last spoke with, by agent_id, is the pick.
	it('is picked by the agent_id the thread names', () => {
		const other = { ...desktop, agent_id: 'a7c00b07c4d29f111' };
		const t = mergeThread(
			[
				{
					id: 's1',
					project_id: 'p',
					window: 'claude',
					text: 'hi',
					state: 'delivered',
					agent_id: 'a7c00b07c4d29f111',
					created_at: '2026-11-24T10:00:00Z'
				}
			],
			[]
		);
		expect(pickWindow([desktop, other], t)).toBe('a7c00b07c4d29f111');
		expect(t[0]).toMatchObject({ from: 'you', agentId: 'a7c00b07c4d29f111' });
	});
});

describe('isQuestionOpen', () => {
	const q = (over: Partial<Question> = {}): Question => ({
		id: 'q1',
		project_id: 'p',
		project: 'demo',
		agent: 'shell',
		window: 'shell',
		text: 'Ship the release?',
		options: ['yes', 'no'],
		state: 'pending',
		answer: null,
		answered_via: null,
		created_at: '2026-11-24T10:00:00Z',
		expires_at: '2026-11-24T10:30:00Z',
		answered_at: null,
		...over
	});

	it('is true only when an agent_question matches a still-pending question', () => {
		const [openItem] = mergeThread(
			[],
			[
				ev('e1', '2026-11-24T10:00:00Z', {
					kind: 'agent_question',
					agent: 'shell',
					window: 'shell',
					summary: 'Ship the release?'
				})
			]
		);
		expect(openItem.from).toBe('agent');
		if (openItem.from !== 'agent') return;

		expect(isQuestionOpen(openItem, [q()])).toBe(true);
		expect(isQuestionOpen(openItem, [])).toBe(false);
		expect(isQuestionOpen(openItem, [q({ state: 'answered', answer: 'yes' })])).toBe(false);
		expect(isQuestionOpen(openItem, [q({ state: 'cancelled' })])).toBe(false);
	});

	it('distinguishes an earlier answered question from a newer open one with the same text', () => {
		const items = mergeThread(
			[],
			[
				ev('e-old', '2026-11-24T10:00:00Z', {
					kind: 'agent_question',
					agent: 'claude',
					window: 'claude',
					summary: 'Proceed?'
				}),
				ev('e-new', '2026-11-24T10:15:00Z', {
					kind: 'agent_question',
					agent: 'claude',
					window: 'claude',
					summary: 'Proceed?'
				})
			]
		);
		const open = [q({ id: 'q2', agent: 'claude', window: 'claude', text: 'Proceed?', created_at: '2026-11-24T10:15:00Z' })];
		expect(items[0].from === 'agent' && isQuestionOpen(items[0], open)).toBe(false);
		expect(items[1].from === 'agent' && isQuestionOpen(items[1], open)).toBe(true);
	});

	it('matches grant questions whose event summary prefixes grant facts before the reason', () => {
		const [item] = mergeThread(
			[],
			[
				ev('e-grant', '2026-11-24T10:00:00Z', {
					kind: 'agent_question',
					agent: 'claude',
					window: 'claude',
					summary: 'Grant github push to demo for 1 hour?\n\nPush the hotfix branch.'
				})
			]
		);
		const openGrant = q({
			agent: 'claude',
			window: 'claude',
			text: 'Push the hotfix branch.',
			grant: {
				connector_id: 'c1',
				connector: 'github',
				kind: 'github',
				scope: 'push',
				duration_s: 3600,
				repeat: false,
				recent_grants: 0
			}
		});
		expect(item.from === 'agent' && isQuestionOpen(item, [openGrant])).toBe(true);
		expect(item.from === 'agent' && isQuestionOpen(item, [])).toBe(false);
	});
});

// I-2615: the project page lists the agents it can reach and leaves a
// Workspace thread's turn output out of Messages.
describe('agents the page can and cannot reach', () => {
	const tmux = {
		agent: 'claude',
		window: 'main',
		state: 'idle',
		agent_id: 'a1',
		terminal: 'tmux:main'
	};
	const inbox = { agent: 'claude', window: '', state: 'idle', agent_id: 'a2', inbox: true };
	const thread = { agent: 'claude', window: '', state: 'working', agent_id: 'a3', inbox: false };
	const agy = { agent: 'agy', window: '', state: 'idle', agent_id: 'a4' };

	it('splits them by sayable', () => {
		const { listed, outside } = splitAgents([tmux, inbox, thread, agy]);
		expect(listed).toEqual([tmux, inbox]);
		expect(outside).toEqual([thread, agy]);
		expect(splitAgents()).toEqual({ listed: [], outside: [] });
	});

	// An event from an agent with no terminal carries its agent_id and its
	// agent's name as the window, as the machine sends it (I-1784).
	const turn = (id: string, kind: string, agent_id?: string, window = 'claude'): ProjectEvent => ({
		id,
		ts: `2026-12-21T10:00:0${id.length}Z`,
		kind,
		agent: 'claude',
		window,
		agent_id,
		summary: id
	});
	const ids = (events: ProjectEvent[], says: Say[] = [], agents = [tmux, inbox, thread, agy]) =>
		withoutUnreachable(mergeThread(says, events), agents).map((it) => it.id);

	it("drops a thread's turn output and keeps what it chose to send", () => {
		expect(
			ids([
				turn('turn', 'completed', 'a3'),
				turn('prompt', 'needs_input', 'a3'),
				turn('failed', 'error', 'a3'),
				turn('notify', 'agent_message', 'a3'),
				turn('done', 'agent_done', 'a3'),
				turn('ask', 'agent_question', 'a3')
			]).sort()
		).toEqual(['ask', 'done', 'notify']);
	});
	it('keeps the turns of an agent in a terminal and of one with an inbox', () => {
		expect(
			ids([turn('t', 'completed', undefined, 'main'), turn('i', 'completed', 'a2')]).sort()
		).toEqual(['i', 't']);
	});
	it('keeps the turns of an ended agent the owner messaged from the page', () => {
		const sent = {
			id: 's',
			text: 'go',
			window: 'claude',
			state: 'delivered',
			agent_id: 'gone',
			created_at: '2026-12-21T09:00:00Z'
		} as Say;
		expect(ids([turn('reply', 'completed', 'gone')], [sent], [])).toContain('reply');
		expect(ids([turn('reply', 'completed', 'gone')], [], [])).toEqual([]);
	});
});

// I-2615: a page of a thread's turn ends cannot push the notices off it.
describe('readAgentEvents', () => {
	const e = (id: string, kind: string, agent_id?: string): ProjectEvent => ({
		id,
		ts: '2026-12-21T10:00:00Z',
		kind,
		agent: 'claude',
		window: 'claude',
		agent_id,
		summary: id
	});
	it('reads once on a machine of terminal agents', async () => {
		const asked: number[] = [];
		const got = await readAgentEvents(async (kinds) => {
			asked.push(kinds.length);
			return [e('a', 'completed'), e('b', 'agent_message')];
		});
		expect(asked).toHaveLength(1);
		expect(got.map((x) => x.id)).toEqual(['a', 'b']);
	});
	it("reads the notices again when a thread's turn output is on the page, each event once", async () => {
		const pages = [
			[e('turn', 'completed', 'a3'), e('new', 'agent_done', 'a3')],
			[e('new', 'agent_done', 'a3'), e('old', 'agent_message', 'a3')]
		];
		const asked: (readonly string[])[] = [];
		const got = await readAgentEvents(async (kinds) => {
			asked.push(kinds);
			return pages[asked.length - 1];
		});
		expect(asked).toHaveLength(2);
		expect(asked[1]).not.toContain('completed');
		expect(got.map((x) => x.id).sort()).toEqual(['new', 'old', 'turn']);
	});
	it('leaves the notices read out when asked, and keeps the notices already read', async () => {
		let reads = 0;
		const fresh = await readAgentEvents(async () => {
			reads += 1;
			return [e('turn', 'completed', 'a3'), e('new', 'agent_done', 'a3')];
		}, false);
		expect(reads).toBe(1);
		const had = [e('old', 'agent_message', 'a3'), e('new', 'agent_done', 'a3'), e('gone', 'completed', 'a3')];
		expect(
			keepNotices(fresh, had)
				.map((x) => x.id)
				.sort()
		).toEqual(['new', 'old', 'turn']);
	});
	it('keeps the first page when the second read fails', async () => {
		let n = 0;
		const got = await readAgentEvents(async () => {
			if (n++ > 0) throw new Error('down');
			return [e('turn', 'completed', 'a3')];
		});
		expect(got.map((x) => x.id)).toEqual(['turn']);
	});
});
