// What a message sent while a turn runs does to that turn
// (docs/interfaces/workspace-follow-ups.md, DECISIONS I-2656, I-2815).

import { isCompactionTurn } from './compaction';
import type { AgentKind, ThreadDetail } from './types';
import type { FollowUpDefault } from './workspaceStateSync';

export type FollowUp = 'steer' | 'queue' | 'interrupt';

/** The agents that take a message while they work. The rest can only be interrupted. */
const STEERABLE: ReadonlySet<AgentKind> = new Set<AgentKind>([
	'claude',
	'codex',
	'agy',
	'opencode',
	'pi'
]);

export function takesSteer(agent: AgentKind): boolean {
	return STEERABLE.has(agent);
}

/**
 * The follow-up a thread sends. Unless the person picked one on the thread,
 * steerable agents follow the user's default preference ('steer' or 'queue'),
 * and non-steerable agents wait in the queue. An interrupt is never the default:
 * it ends work the person did not ask to end.
 */
export function followUpFor(
	agent: AgentKind,
	thread: Pick<ThreadDetail, 'turns'> | null | undefined,
	picked: 'steer' | 'queue' | null = null,
	defaultFollowUp: FollowUpDefault = 'steer'
): FollowUp {
	const last = thread?.turns[thread.turns.length - 1];
	// A manual compaction takes no steer: a follow-up waits for it, and Stop ends it.
	if (last?.streaming && isCompactionTurn(last)) return 'queue';
	if (picked === 'queue') return 'queue';
	if (picked === 'steer') return takesSteer(agent) ? 'steer' : 'interrupt';
	if (!takesSteer(agent)) return 'queue';
	return defaultFollowUp === 'queue' ? 'queue' : 'steer';
}

/**
 * The opposite follow-up action for Cmd/Ctrl+Enter while a turn runs:
 * when the current follow-up would steer (or interrupt), this queues next;
 * when the current follow-up would queue, this steers (or interrupts on
 * non-steerable agents). Manual compaction always queues.
 */
export function alternateFollowUpFor(
	agent: AgentKind,
	thread: Pick<ThreadDetail, 'turns'> | null | undefined,
	current: FollowUp
): FollowUp {
	const last = thread?.turns[thread.turns.length - 1];
	if (last?.streaming && isCompactionTurn(last)) return 'queue';
	if (current === 'queue') {
		return takesSteer(agent) ? 'steer' : 'interrupt';
	}
	return 'queue';
}
