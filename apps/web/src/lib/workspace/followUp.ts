// What a message sent while a turn runs does to that turn
// (docs/interfaces/workspace-follow-ups.md).

import { isCompactionTurn } from './compaction';
import type { AgentKind, ThreadDetail } from './types';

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
 * The follow-up a thread sends. Unless the person picked one, it steers where
 * the agent can take it and waits where it cannot. An interrupt is never the
 * default: it ends work the person did not ask to end.
 */
export function followUpFor(
	agent: AgentKind,
	thread: Pick<ThreadDetail, 'turns'> | null | undefined,
	picked: 'steer' | 'queue' | null = null
): FollowUp {
	const last = thread?.turns[thread.turns.length - 1];
	// A manual compaction takes no steer: a follow-up waits for it, and Stop ends it.
	if (picked === 'queue' || (last?.streaming && isCompactionTurn(last))) return 'queue';
	if (takesSteer(agent)) return 'steer';
	return picked === 'steer' ? 'interrupt' : 'queue';
}
