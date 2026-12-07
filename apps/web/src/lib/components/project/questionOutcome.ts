// What became of a question an agent asked, where the thread or the
// Events list shows the asking (council r1): the answer, with you as its
// subject ("You granted github"), and the question the asking was, found
// by its window and the minute it was asked.
import { closedLine } from '$lib/question-view';
import type { Question } from '$lib/api/types';
import { agentLabel } from './agentLabel';

/** The question an asking is: the same window, asked within a minute. */
export function questionAt(
	questions: readonly Question[],
	window: string | undefined,
	at: string
): Question | undefined {
	const t = Date.parse(at);
	return questions.find(
		(q) => (q.window ?? '') === (window ?? '') && Math.abs(Date.parse(q.created_at) - t) < 60_000
	);
}

/**
 * A closed question's outcome as one line with a person as its subject:
 * "You granted github", "You answered yes by email", "Claude withdrew it".
 * The Questions page's own words (closedLine) are verb-first, so the
 * person goes in front of them.
 */
export function outcomeLine(q: Question): string {
	const text = closedLine(q).text;
	if (/^(Granted|Denied|Saved|Answered|Dismissed)\b/.test(text))
		return `You ${text[0].toLowerCase()}${text.slice(1)}`;
	const who = agentLabel(q.agent);
	if (text === 'Withdrawn by the agent') return `${who} withdrew it`;
	if (text === 'The agent stopped waiting') return `${who} stopped waiting`;
	if (text === 'Expired') return 'You did not answer in time';
	return text;
}
