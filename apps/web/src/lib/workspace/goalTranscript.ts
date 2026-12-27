// How a goal shows inside a thread (DECISIONS I-2650): the turn that carried
// the goal to its lead, the lead's own `repose-workspace goal` commands, and
// the messages agents sent that wait in a thread's queue.
import type { QueuedMessage, Turn } from './types';
import { CONTINUED_NOTE } from './usageLimits';

/** The daemon's notes on the turn that carried its words to the lead. The turn's `prompt` holds only the person's. */
export const GOAL_STARTED_NOTE = 'Goal started';
export const GOAL_CHANGED_NOTE = 'Goal changed';
/** Synthetic prompt sent when the user clicks Continue on a stalled goal; omitted from the latest reply strip. */
export const GOAL_CONTINUE_PROMPT = 'Continue with the goal.';

/** True for a turn whose prompt is the person's own goal: it shows as theirs, with the note beside it. */
export function isGoalNoteTurn(turn: Pick<Turn, 'system_note'> | undefined): boolean {
	const note = (turn?.system_note ?? '').trim();
	return note === GOAL_STARTED_NOTE || note === GOAL_CHANGED_NOTE;
}

/** The value of `--name` in a shell command, with its quotes taken off. */
function flagValue(command: string, name: string): string {
	const m = command.match(new RegExp(`--${name}(?:=|\\s+)("((?:[^"\\\\]|\\\\.)*)"|'([^']*)'|(\\S+))`));
	if (!m) return '';
	const raw = m[2] ?? m[3] ?? m[4] ?? '';
	return raw.replace(/\\(["\\$`])/g, '$1').replace(/\s+/g, ' ').trim();
}

/**
 * What a `repose-workspace goal ...` command did, in the words the goal's page
 * uses. Undefined for any other command. The page shows the steps and the
 * decision itself, so the transcript needs one short line and no flags.
 */
export function goalCommandLine(command: string | undefined, running = false): string | undefined {
	if (!command) return undefined;
	const m = command.match(
		/(?:^|[\s;&|/(])repose-workspace\s+goal(?:\s+(?:--(?:socket|addr|thread)(?:=|\s+)\S+))*\s+(show|steps|step|now|decide|finish|settle-worker)\b/
	);
	if (!m) return undefined;
	switch (m[1]) {
		case 'steps':
			return running ? 'Updating the steps' : 'Updated the steps';
		case 'step':
			return running ? 'Updating a step' : 'Updated a step';
		case 'now':
			return running ? 'Updating status' : 'Updated status';
		case 'decide': {
			const what = flagValue(command, 'what');
			if (running) return 'Writing down a decision';
			return what ? `Decided: ${what}` : 'Wrote down a decision';
		}
		case 'finish':
			return running ? 'Finishing the goal' : 'Finished the goal';
		case 'settle-worker':
			return running ? 'Closing a worker thread' : 'Closed a worker thread';
		default:
			return running ? 'Reading the goal' : 'Read the goal';
	}
}

/**
 * A thread's queue in two parts. `mine` is what the person queued: theirs to
 * send now, edit or remove. `fromAgents` is what agents sent while a goal's
 * gate was shut: it keeps its sender and its order, and the person can only
 * remove it.
 */
export function splitQueue(queue: readonly QueuedMessage[]): {
	mine: QueuedMessage[];
	fromAgents: QueuedMessage[];
} {
	const mine: QueuedMessage[] = [];
	const fromAgents: QueuedMessage[] = [];
	for (const item of queue) (item.peer_origin ? fromAgents : mine).push(item);
	return { mine, fromAgents };
}

/** Who sent a held message: the name the relay gave the sender. */
export function queuedSender(item: Pick<QueuedMessage, 'peer_origin'>): string {
	const from = item.peer_origin;
	return (from?.from_label || from?.from_name || 'An agent').trim();
}

/** The one line that stands for several held messages. A lead's are its workers' reports: `lead` is its name. */
export function heldMessagesLine(count: number, lead?: string): string {
	if (lead) return count === 1 ? `1 report waits for ${lead}` : `${count} reports wait for ${lead}`;
	return count === 1 ? '1 message from an agent waits' : `${count} messages from agents wait`;
}

/**
 * The last turn the person started in a goal's lead thread: what they said, and
 * with it the lead's answer. The goal's page shows it above the composer. The
 * turn that started the goal is not one: its words are the goal. Turns an agent
 * or the relay started are not the person's.
 */
export function lastExchange<T extends Pick<Turn, 'prompt' | 'system_note' | 'peer_origin'>>(
	turns: readonly T[],
	fromAgent: (turn: T) => boolean = () => false
): T | undefined {
	const syntheticContinue = GOAL_CONTINUE_PROMPT.toLowerCase().replace(/\.$/, '');
	for (let i = turns.length - 1; i >= 0; i -= 1) {
		const turn = turns[i];
		const prompt = turn.prompt.trim();
		if (!prompt || turn.peer_origin || fromAgent(turn)) continue;
		if (prompt.toLowerCase().replace(/\.$/, '') === syntheticContinue) continue;
		const note = (turn.system_note ?? '').trim();
		if (note === GOAL_STARTED_NOTE) return undefined;
		// A note with no words of the person's (a compaction, a continue) is the daemon's turn.
		if (note && note !== GOAL_CHANGED_NOTE && note !== CONTINUED_NOTE) continue;
		return turn;
	}
	return undefined;
}
