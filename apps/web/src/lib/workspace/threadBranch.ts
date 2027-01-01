import { safeHttpUrl } from './checkpoints';
import type { GitBranchesResponse, ThreadSummary, Worktree } from './types';

export interface ThreadBranch {
	/** Empty when the checkout is on a commit with no branch. */
	branch: string;
	/** The checkout's full path. Empty once somebody removed the worktree. */
	path: string;
	pr?: { number: number; url: string; state: 'open' | 'draft' | 'merged' | 'closed' };
}

/** What the store holds about Git. It follows the centre's thread, so it may be about another checkout. */
export interface KnownGit {
	machine: string;
	branches?: GitBranchesResponse;
	worktrees?: Worktree[];
}

/** Where a thread works. Null outside a Git repository, where the daemon still records "main". */
export function threadBranch(
	thread: Pick<ThreadSummary, 'machine' | 'branch' | 'worktree'> | null | undefined,
	known: KnownGit,
	/** Git's answer about this thread's own checkout, once somebody asked for it. */
	live?: GitBranchesResponse
): ThreadBranch | null {
	if (!thread?.branch) return null;
	// Two machines can hold the same path.
	const here = known.machine === thread.machine ? known : undefined;
	const primary = (live ?? here?.branches)?.worktrees.find((w) => w.is_primary)?.path;
	const path = thread.worktree || primary || '';
	const listed = (list?: Worktree[]) => list?.find((w) => w.path === path)?.branch;

	const own = [live, here?.branches].find((res) => res?.worktree === path);
	if (own && !own.is_git_repo) return null;
	// Asked about a worktree that is gone, the daemon answers for the main checkout.
	const removed = Boolean(live && live.worktree !== path);

	// thread.branch dates from the thread's first turn, and an agent may have switched since.
	const current =
		(own && own === live ? own.current_branch : undefined) ||
		listed(here?.worktrees) ||
		own?.current_branch ||
		thread.branch;

	const url = safeHttpUrl(own?.pr?.url);
	const state = own?.pr?.state.toLowerCase();
	return {
		branch: /^HEAD( |$)/.test(current) ? '' : current,
		path: removed ? '' : path,
		pr:
			own?.pr && url && own.current_branch === current
				? {
						number: own.pr.number,
						url,
						state:
							state === 'merged' || state === 'closed' ? state : own.pr.is_draft ? 'draft' : 'open'
					}
				: undefined
	};
}
