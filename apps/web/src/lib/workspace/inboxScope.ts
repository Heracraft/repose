import { findGroupForThread, threadKeyOf, type ThreadGroup } from './sidebarOrg';
import type { ThreadSummary } from './types';

/**
 * What the phone inbox lists: every thread, one custom group, the threads in no group,
 * or one machine. The choice is local to this browser; the desktop rail keeps its own
 * synced view mode.
 */
export type InboxScope =
	| { kind: 'all' }
	| { kind: 'group'; id: string }
	| { kind: 'ungrouped' }
	| { kind: 'machine'; slug: string };

/** Falls back to every thread when the saved group or machine no longer exists. */
export function resolveInboxScope(
	scope: InboxScope,
	groups: readonly ThreadGroup[],
	machineSlugs: readonly string[],
	/** Groups that have left the lists (a finished goal with every thread done). */
	leftGroupIds?: ReadonlySet<string>
): InboxScope {
	if (scope.kind === 'group' && !groups.some((g) => g.id === scope.id)) return { kind: 'all' };
	if (scope.kind === 'group' && leftGroupIds?.has(scope.id)) return { kind: 'all' };
	// An empty fleet means it has not loaded yet, so keep the saved machine.
	if (scope.kind === 'machine' && machineSlugs.length > 0 && !machineSlugs.includes(scope.slug)) {
		return { kind: 'all' };
	}
	return scope;
}

export function threadsInScope(
	scope: InboxScope,
	threads: ThreadSummary[],
	groups: readonly ThreadGroup[]
): ThreadSummary[] {
	if (scope.kind === 'all') return threads;
	if (scope.kind === 'machine') return threads.filter((t) => t.machine === scope.slug);
	if (scope.kind === 'group') {
		const keys = new Set(groups.find((g) => g.id === scope.id)?.threadKeys ?? []);
		return threads.filter((t) => keys.has(threadKeyOf(t)));
	}
	return threads.filter((t) => !findGroupForThread([...groups], threadKeyOf(t)));
}
