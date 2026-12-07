import { describe, expect, it } from 'vitest';
import { questionAt } from './questionOutcome';
import type { Question } from '$lib/api/types';

const q = (over: Partial<Question>): Question =>
	({
		id: 'q1',
		project_id: 'p1',
		project: 'kanali',
		agent: 'claude',
		window: 'shell',
		text: 'Grant?',
		options: [],
		state: 'answered',
		answer: 'granted',
		answered_via: 'dashboard',
		created_at: '2026-12-05T21:13:00Z',
		expires_at: '2026-12-05T22:13:00Z',
		answered_at: '2026-12-05T21:14:00Z',
		...over
	}) as Question;

describe('questionAt', () => {
	it('matches the window within a minute', () => {
		const list = [q({})];
		expect(questionAt(list, 'shell', '2026-12-05T21:13:30Z')).toBe(list[0]);
		expect(questionAt(list, 'other', '2026-12-05T21:13:30Z')).toBeUndefined();
		expect(questionAt(list, 'shell', '2026-12-05T21:15:30Z')).toBeUndefined();
	});
});
