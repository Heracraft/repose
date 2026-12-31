import { rankBySharedWords } from './threadMatch';
import type { FindThreadCandidate, Machine, ThreadDigest, ThreadSummary } from './types';

const MAX_CANDIDATES = 300;

/** What the finder may look through; the caller reads it from the store. */
export interface FinderFleet {
	machines: readonly Machine[];
	threads: readonly ThreadSummary[];
	activeMachine?: string;
}

interface FinderCache {
	getMachineSummaries(machine: string, opts?: { resting?: boolean }): ThreadSummary[];
	getDigest(machine: string, threadId: string): ThreadDigest | undefined;
}

export function isAwakeMachine(machine: Machine): boolean {
	return machine.state === 'running' && !machine.resting;
}

/** The machine that reads the description: the active one when it is awake, else the first that is. */
export function pickFinderMachine(
	machines: readonly Machine[],
	activeMachine: string | undefined,
	excluded: ReadonlySet<string>
): string | undefined {
	const awake = machines.filter((m) => isAwakeMachine(m) && !excluded.has(m.slug));
	return (awake.find((m) => m.slug === activeMachine) ?? awake[0])?.slug;
}

/**
 * Every thread the user could mean, open and Done, with the saved ones of
 * machines that are not running. Subagents stay out: their parent is the answer.
 */
export function buildFinderCandidates(
	query: string,
	fleet: FinderFleet,
	cache: FinderCache,
	excluded: ReadonlySet<string>
): FindThreadCandidate[] {
	const byKey = new Map<string, FindThreadCandidate>();
	const add = (t: ThreadSummary): void => {
		const key = `${t.machine}::${t.id}`;
		if (byKey.has(key) || excluded.has(t.machine)) return;
		if (t.is_subagent || t.parent_thread_id || t.id.startsWith('opt-thr-')) return;
		const digest = cache.getDigest(t.machine, t.id);
		byKey.set(key, {
			key,
			machine: t.machine,
			id: t.id,
			title: t.title,
			settled: Boolean(t.settled),
			updated_at: t.updated_at,
			opening_prompt: digest?.opening_prompt || undefined,
			last_prompt: digest?.last_prompt || undefined,
			edited_files: digest?.edited_files.length ? digest.edited_files : undefined
		});
	};
	for (const t of fleet.threads) add(t);
	for (const m of fleet.machines) {
		if (isAwakeMachine(m) || m.state === 'destroyed') continue;
		for (const t of cache.getMachineSummaries(m.slug, { resting: true })) add(t);
	}
	const all = Array.from(byKey.values()).sort((a, b) => {
		if (a.settled !== b.settled) return a.settled ? 1 : -1;
		return (Date.parse(b.updated_at) || 0) - (Date.parse(a.updated_at) || 0);
	});
	if (all.length <= MAX_CANDIDATES) return all;
	// Over the limit, a thread that shares words with the description goes before a newer one that does not.
	const likely = new Set(rankBySharedWords(query, all, MAX_CANDIDATES / 2));
	return [...likely, ...all.filter((c) => !likely.has(c))].slice(0, MAX_CANDIDATES);
}
