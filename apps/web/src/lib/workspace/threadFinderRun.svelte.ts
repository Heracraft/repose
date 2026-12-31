import { findThreadsByDescription, refreshThreadDigests } from './api';
import { workspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { ThreadSummary } from './types';

/** A description is matched against how threads began, so a first search waits this long for that. */
const DIGESTS_WAIT_MS = 1500;

export interface FoundThread {
	thread: ThreadSummary;
	/** How the thread began, when this device knows it. */
	opening: string;
}

export interface FinderRun {
	query: string;
	looking: boolean;
	found: FoundThread[];
}

/** One "Find by description" at a time, for the surface that owns it. */
export class ThreadFinder {
	run = $state.raw<FinderRun | null>(null);
	#abort: AbortController | null = null;

	async start(query: string): Promise<void> {
		this.cancel();
		const controller = new AbortController();
		this.#abort = controller;
		this.run = { query, looking: true, found: [] };
		try {
			await Promise.race([
				refreshThreadDigests(workspaceStore.machines),
				new Promise((resolve) => setTimeout(resolve, DIGESTS_WAIT_MS))
			]);
			if (controller.signal.aborted) return;
			const res = await findThreadsByDescription(
				query,
				{
					machines: workspaceStore.machines,
					threads: workspaceStore.threads,
					activeMachine: workspaceStore.activeMachineSlug
				},
				controller.signal
			);
			if (controller.signal.aborted) return;
			const found = res.hits.flatMap((hit) => foundThread(hit.machine, hit.id) ?? []);
			this.run = { query, looking: false, found };
		} catch {
			if (!controller.signal.aborted) this.run = { query, looking: false, found: [] };
		}
	}

	cancel(): void {
		this.#abort?.abort();
		this.#abort = null;
		if (this.run) this.run = null;
	}
}

function foundThread(machine: string, id: string): FoundThread | null {
	const same = (t: ThreadSummary): boolean => t.machine === machine && t.id === id;
	const thread =
		workspaceStore.threads.find(same) ??
		workspaceThreadCache.getMachineSummaries(machine, { resting: true }).find(same);
	if (!thread) return null;
	const opening = workspaceThreadCache.getDigest(machine, id)?.opening_prompt ?? '';
	return { thread, opening: opening === thread.title ? '' : opening };
}
