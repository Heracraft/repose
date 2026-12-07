import { describe, it, expect } from 'vitest';
import {
	closedLine,
	askedLine,
	expiryLine,
	layoutQuestions,
	answeredRows,
	EXPIRY_SHOWN_MS
} from './question-view';
import type { Question } from './api/types';

const NOW = new Date(2026, 9, 12, 12, 0, 0).getTime();

function q(over: Partial<Question> & { id: string }): Question {
	return {
		project_id: 'p1',
		project: 'mailflare',
		agent: 'claude',
		window: 'shell',
		text: 'Ship it?',
		options: [],
		state: 'pending',
		answer: null,
		answered_via: null,
		created_at: new Date(NOW - 60_000).toISOString(),
		expires_at: new Date(NOW + 30 * 60_000).toISOString(),
		answered_at: null,
		...over
	};
}

const ago = (min: number) => new Date(NOW - min * 60_000).toISOString();

describe('closedLine', () => {
	it('names the answer and where it came from', () => {
		const a = (answered_via: Question['answered_via'], answer = 'yes') =>
			closedLine(q({ id: 'a', state: 'answered', answer, answered_via }));
		expect(a('dashboard')).toEqual({
			answer: 'yes',
			text: 'Answered yes',
			tone: 'answered'
		});
		// Each source by its name; from the dashboard, none.
		const sources = {
			cli: 'CLI',
			email: 'email',
			ntfy: 'ntfy',
			gchat: 'Google Chat',
			slack: 'Slack'
		};
		for (const [via, name] of Object.entries(sources)) {
			const line = a(via as Question['answered_via']);
			expect(line, via).toMatchObject({ answer: 'yes', tone: 'answered' });
			expect(line.text, via).toContain('yes');
			expect(line.text, via).toContain(name);
			expect(a('dashboard').text).not.toContain(name);
		}
	});
	it('says answered in the terminal, with no answer to name', () => {
		const line = closedLine(q({ id: 'a', state: 'answered', answered_via: 'terminal' }));
		expect(line.tone).toBe('answered');
		expect(line.answer).toBeUndefined();
		expect(line.text).toContain('terminal');
	});
	it('says a withdrawal is the agent’s and a dismissal is yours', () => {
		const by = (answered_via: Question['answered_via']) =>
			closedLine(q({ id: 'a', state: 'cancelled', answered_via }));
		expect(by('agent').tone).toBe('closed');
		expect(by('agent').text).toContain('agent');
		expect(by('agent').text).not.toBe(by('dashboard').text);
		expect(by('dashboard').text).toBe('Dismissed');
		expect(by('cli').text).toBe('Dismissed');
	});
	it('does not say you dismissed a question the api closed with no source', () => {
		// asker_gone, interrupted, a machine stop and an older hostd's
		// reasonless close are stored as cancelled with answered_via null.
		const none = closedLine(q({ id: 'a', state: 'cancelled', answered_via: null }));
		const by = (answered_via: Question['answered_via']) =>
			closedLine(q({ id: 'a', state: 'cancelled', answered_via })).text;
		expect(none.tone).toBe('closed');
		expect(none.text).not.toBe(by('dashboard'));
		expect(none.text).not.toBe(by('agent'));
		expect(closedLine(q({ id: 'a', state: 'cancelled' })).text).toBe(none.text);
		expect(closedLine(q({ id: 'a', state: 'expired' }))).toEqual({
			text: 'Expired',
			tone: 'closed'
		});
	});
	it('does not crash on a source it has not heard of', () => {
		const line = closedLine(
			q({
				id: 'a',
				state: 'answered',
				answer: 'no',
				answered_via: 'pager' as Question['answered_via']
			})
		);
		expect(line.text).toBe('Answered no');
	});
});

describe('askedLine and expiryLine', () => {
	it('gives the age on the shared formatter', () => {
		expect(askedLine(q({ id: 'a', created_at: ago(3) }), NOW)).toBe('asked 3m ago');
		expect(askedLine(q({ id: 'a', created_at: ago(0) }), NOW)).toBe('asked just now');
	});
	it('shows the expiry only in its last 10 minutes', () => {
		const at = (ms: number) => q({ id: 'a', expires_at: new Date(NOW + ms).toISOString() });
		expect(expiryLine(at(EXPIRY_SHOWN_MS + 60_000), NOW)).toBe('');
		expect(expiryLine(at(EXPIRY_SHOWN_MS), NOW)).toBe('expires in 10m');
		expect(expiryLine(at(4 * 60_000), NOW)).toBe('expires in 4m');
		expect(expiryLine(at(-1), NOW)).toBe('');
	});
});

describe('layoutQuestions', () => {
	it('keeps one order for questions asked in the same millisecond, whatever order they come in', () => {
		const at = ago(5);
		const a = q({ id: 'q-a', agent: 'claude', created_at: at });
		const b = q({ id: 'q-b', agent: 'codex', created_at: at });
		const ids = (qs: Question[]) => layoutQuestions(qs)[0].rows.map((r) => r.question.id);
		expect(ids([a, b])).toEqual(ids([b, a]));
	});
	it('puts the newest first and folds older ones from the same agent window', () => {
		const groups = layoutQuestions([
			q({ id: 'old', created_at: ago(40) }),
			q({ id: 'new', created_at: ago(3) }),
			q({ id: 'other', agent: 'codex', window: 'api', created_at: ago(10) })
		]);
		expect(groups).toHaveLength(1);
		expect(groups[0].rows.map((r) => [r.question.id, r.folded.map((f) => f.id)])).toEqual([
			['new', ['old']],
			['other', []]
		]);
	});
	it('keeps a closed row in its place and folds nothing under it', () => {
		const groups = layoutQuestions([
			q({ id: 'new', created_at: ago(3), state: 'answered', answer: 'yes', answered_via: 'cli' }),
			q({ id: 'old', created_at: ago(40) })
		]);
		expect(groups[0].rows.map((r) => [r.question.id, r.folded.length])).toEqual([
			['new', 0],
			['old', 0]
		]);
	});
	it('groups by project, the one that has waited longest first', () => {
		const groups = layoutQuestions([
			q({ id: 'm1', created_at: ago(3) }),
			q({ id: 'k1', project_id: 'p2', project: 'kanali', agent: 'codex', created_at: ago(120) }),
			q({ id: 'm2', agent: 'pi', window: 'pi', created_at: ago(41) })
		]);
		expect(groups.map((g) => [g.project, g.pending])).toEqual([
			['kanali', 1],
			['mailflare', 2]
		]);
		expect(groups[1].rows.map((r) => r.question.id)).toEqual(['m1', 'm2']);
	});
	it('separates windows when an agent runs in two', () => {
		const groups = layoutQuestions([
			q({ id: 'a', window: 'one', created_at: ago(3) }),
			q({ id: 'b', window: 'two', created_at: ago(5) })
		]);
		expect(groups[0].rows.map((r) => r.folded.length)).toEqual([0, 0]);
	});
});

describe('answeredRows', () => {
	const closed = (id: string, min: number, over: Partial<Question> = {}) =>
		q({
			id,
			state: 'answered',
			answer: 'yes',
			answered_via: 'email',
			answered_at: ago(min),
			...over
		});

	it('lists the last 7 days of closed questions, newest first, without the pending ones', () => {
		const rows = answeredRows(
			[
				closed('old', 8 * 24 * 60),
				closed('a', 30),
				q({ id: 'open' }),
				closed('b', 5),
				closed('c', 6 * 24 * 60)
			],
			NOW
		);
		expect(rows.map((r) => r.question.id)).toEqual(['b', 'a', 'c']);
	});

	it('words each outcome as the closing line does, the answer apart', () => {
		const [email, dash, term, dismissed, withdrawn, cli] = answeredRows(
			[
				closed('1', 1),
				closed('2', 2, { answered_via: 'dashboard', answer: 'no' }),
				closed('3', 3, { answered_via: 'terminal', answer: null }),
				closed('4', 4, { state: 'cancelled', answer: null, answered_via: 'dashboard' }),
				closed('5', 5, { state: 'cancelled', answer: null, answered_via: 'agent' }),
				closed('6', 6, { answered_via: 'cli', answer: 'main' })
			],
			NOW
		);
		// The answer apart; the rest as closedLine words the outcome.
		const words = (question: Question) => closedLine(question).text;
		expect(email).toMatchObject({ answer: 'yes' });
		expect(email.rest).toContain('email');
		expect(email.rest).not.toContain('yes');
		expect(dash).toMatchObject({ answer: 'no', rest: '' });
		expect(term.rest).toBe(words(term.question));
		expect(term.answer).toBeUndefined();
		expect(dismissed).toMatchObject({ rest: 'Dismissed' });
		expect(withdrawn.rest).toBe(words(withdrawn.question));
		expect(withdrawn.answer).toBeUndefined();
		expect(cli).toMatchObject({ answer: 'main' });
		expect(cli.rest).toContain('CLI');
		expect(cli.rest).not.toContain('main');
	});

	it('says the time today and the day before that', () => {
		const [today, yesterday] = answeredRows([closed('t', 60), closed('y', 24 * 60)], NOW);
		expect(today.when).toBe('11:00');
		expect(yesterday.when).toBe('Yesterday 12:00');
	});

	it('falls back to when it was asked when the api has no close time', () => {
		const [r] = answeredRows([closed('x', 0, { answered_at: null, created_at: ago(90) })], NOW);
		expect(r.when).toBe('10:30');
	});
});

describe('grant questions (customer review rv-web P3-8, P3-9)', () => {
	const grant = {
		connector_id: 'c',
		connector: 'aws',
		kind: 'aws',
		scope: 'viewer',
		duration_s: 3600,
		repeat: false,
		recent_grants: 0
	};
	it('a Dismiss is a dismissal, a Deny is a denial', () => {
		expect(
			closedLine(q({ id: 'a', grant, state: 'cancelled', answered_via: 'dashboard' })).text
		).toBe('Dismissed');
		expect(
			closedLine(
				q({ id: 'b', grant, state: 'cancelled', answered_via: 'dashboard', answer: 'denied' })
			).text
		).toBe('Denied aws');
		const token = closedLine(q({ id: 'c', state: 'cancelled', answered_via: 'token' }));
		expect(token.tone).toBe('closed');
		expect(token.text).toContain('token');
	});
	it("never folds a grant question under the agent's other question", () => {
		const rows = layoutQuestions([
			q({ id: 'a', created_at: ago(2) }),
			q({ id: 'b', created_at: ago(1), grant })
		])[0].rows;
		expect(rows.map((r) => r.question.id)).toEqual(['b', 'a']);
		expect(rows.every((r) => r.folded.length === 0)).toBe(true);
	});
});
