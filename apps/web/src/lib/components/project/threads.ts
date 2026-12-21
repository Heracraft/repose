// The Workspace threads a project's Overview lists (DECISIONS I-2615): the
// guest's own list cut to the rows a person acts on first, and the same
// cut of this browser's cache for a machine that does not answer. A leaf
// module, so the order and the cut are tested without a page.
import type { ThreadSummary } from '$lib/workspace/types';

/** Rows drawn before "All threads". */
export const THREADS_SHOWN = 5;

export interface ThreadRow {
	id: string;
	title: string;
	agent: string;
	/** The guest's word for the thread now. Absent on a row from the cache, which is not live. */
	status?: ThreadSummary['status'];
	updatedAt: string;
}

export interface ThreadRows {
	rows: ThreadRow[];
	/** Threads not marked done, shown or not. */
	open: number;
}

const RANK: Record<string, number> = { needs_you: 3, error: 2, working: 1 };
const at = (t: ThreadSummary) => Date.parse(t.updated_at) || 0;

function cut(threads: readonly ThreadSummary[], live: boolean): ThreadRows {
	const open = threads.filter((t) => t && typeof t.id === 'string' && !t.settled);
	const rank = (t: ThreadSummary) => (live ? (RANK[t.status] ?? 0) : 0);
	const sorted = [...open].sort((a, b) => rank(b) - rank(a) || at(b) - at(a));
	return {
		open: open.length,
		rows: sorted.slice(0, THREADS_SHOWN).map((t) => ({
			id: t.id,
			title: typeof t.title === 'string' ? t.title.trim() : '',
			agent: t.agent,
			status: live ? t.status : undefined,
			updatedAt: t.updated_at
		}))
	};
}

/** The guest's list: what needs you first, then errors, then work under way, then the newest. */
export function liveThreadRows(threads: readonly ThreadSummary[]): ThreadRows {
	return cut(threads, true);
}

/** The browser's cached list: the newest first, with no state, since nothing says it still holds. */
export function cachedThreadRows(threads: readonly ThreadSummary[]): ThreadRows {
	return cut(threads, false);
}
