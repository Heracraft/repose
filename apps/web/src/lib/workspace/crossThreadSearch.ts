import * as api from './api';
import { workspaceHost } from './host';
import { workspaceMode } from './mode.svelte';
import {
	classifyRestingState,
	proseMatchOf,
	restingHitLabel,
	restingSearchNote,
	searchCachedRestingThreads,
	type RestingHitLabel,
	type RestingMachineState
} from './restingSearch';
import { workspaceStore } from './store.svelte';
import { workspaceThreadCache } from './threadCache';
import type { ThreadSearchResponse, ThreadSearchResult, ThreadSummary } from './types';

export {
	classifyRestingState,
	proseMatchOf,
	restingHitLabel,
	restingSearchNote,
	searchCachedRestingThreads,
	type RestingHitLabel,
	type RestingMachineState
};

const MAX_MACHINES = 6;

/**
 * Searches message contents across every live running machine (via backend
 * full-text search) AND every resting/stopped machine from the browser's local
 * cache (memory + localStorage + IndexedDB) without waking any resting VM.
 */
export async function searchAllThreads(
	params: Omit<api.SearchThreadsParams, 'machine'>,
	signal?: AbortSignal
): Promise<ThreadSearchResponse> {
	const q = params.q.trim();
	if (!q) {
		return {
			query: '',
			total_threads: 0,
			total_matches: 0,
			results: [],
			resting_searched: 0,
			resting_uncached: 0,
			resting_total: 0
		};
	}

	const allMachines = workspaceStore.machines;
	const restingMachines = allMachines.filter((m) => classifyRestingState(m) !== null);
	const restingSlugs = restingMachines.map((m) => m.slug);

	// On Desktop, repose-desktopd is the single source of truth for unified live +
	// bbolt archive search (DECISIONS I-2766). For any resting/stopped machines not
	// yet in the local archive, merge synced title matches from workspaceThreadCache.
	const hostSearch = workspaceHost.transport?.api?.searchAllThreads;
	if (hostSearch) {
		const hostRes = await hostSearch({ ...params, q }, signal);
		if (signal?.aborted) {
			throw new DOMException('Aborted', 'AbortError');
		}
		if (hostRes !== null) {
			const uncachedSlugs = hostRes.uncached_resting_machines ?? [];
			if (uncachedSlugs.length === 0 || (params.scope && params.scope !== 'all')) {
				return hostRes;
			}
			const uncachedSet = new Set(uncachedSlugs);
			const uncachedMachines = restingMachines.filter((m) => uncachedSet.has(m.slug));
			const titleSummaries: ThreadSummary[] = [];
			for (const slug of uncachedSlugs) {
				titleSummaries.push(...workspaceThreadCache.getMachineSummaries(slug, { resting: true }));
			}
			if (titleSummaries.length === 0 || uncachedMachines.length === 0) {
				return hostRes;
			}
			const titleOnly = searchCachedRestingThreads({
				query: q,
				params,
				restingMachines: uncachedMachines,
				cachedDetails: [],
				cachedSummaries: titleSummaries
			});
			const byKey = new Map<string, ThreadSearchResult>();
			for (const r of hostRes.results) {
				byKey.set(`${r.thread.machine}::${r.thread.id}`, r);
			}
			let addedThreads = 0;
			let addedMatches = 0;
			for (const r of titleOnly.results) {
				const k = `${r.thread.machine}::${r.thread.id}`;
				if (!byKey.has(k)) {
					byKey.set(k, r);
					addedThreads += 1;
					addedMatches += r.match_count;
				}
			}
			const merged = Array.from(byKey.values());
			merged.sort((a, b) => {
				if (Boolean(a.title_match) !== Boolean(b.title_match)) return a.title_match ? -1 : 1;
				if (Boolean(a.cached) !== Boolean(b.cached)) return a.cached ? 1 : -1;
				if (a.thread.settled !== b.thread.settled) return a.thread.settled ? 1 : -1;
				return b.thread.updated_at.localeCompare(a.thread.updated_at);
			});
			const limit = params.limit && params.limit > 0 ? params.limit : 25;
			return {
				...hostRes,
				total_threads: hostRes.total_threads + addedThreads,
				total_matches: hostRes.total_matches + addedMatches,
				results: merged.slice(0, limit),
				resting_searched: (hostRes.resting_searched ?? 0) + titleOnly.restingTitlesOnly,
				resting_titles_only: (hostRes.resting_titles_only ?? 0) + titleOnly.restingTitlesOnly,
				resting_uncached: Math.max(0, (hostRes.resting_uncached ?? 0) - titleOnly.restingTitlesOnly)
			};
		}
	}

	const allLiveMachines = allMachines.filter((m) => m.state === 'running' && !m.resting);
	const liveMachines = allLiveMachines.slice(0, MAX_MACHINES);
	const skippedRunning = Math.max(0, allLiveMachines.length - liveMachines.length);

	const livePromise: Promise<{
		results: ThreadSearchResult[];
		totalThreads: number;
		totalMatches: number;
		firstError: unknown;
		unanswered: string[];
	}> = (async () => {
		if (workspaceMode.isHosted) {
			if (liveMachines.length === 0) {
				return { results: [], totalThreads: 0, totalMatches: 0, firstError: null, unanswered: [] };
			}
			try {
				const res = await api.searchThreads({ ...params, q }, signal);
				return {
					results: res.results.map((r) => ({ ...r, machine_state: 'running' as const })),
					totalThreads: res.total_threads,
					totalMatches: res.total_matches,
					firstError: null,
					unanswered: res.unanswered_machines ?? []
				};
			} catch (err) {
				return { results: [], totalThreads: 0, totalMatches: 0, firstError: err, unanswered: [] };
			}
		}

		if (liveMachines.length === 0) {
			return { results: [], totalThreads: 0, totalMatches: 0, firstError: null, unanswered: [] };
		}
		const settled = await Promise.allSettled(
			liveMachines.map((m) => api.searchThreads({ ...params, q, machine: m.slug }, signal))
		);
		const results: ThreadSearchResult[] = [];
		let totalThreads = 0;
		let totalMatches = 0;
		let firstError: unknown = null;
		const unanswered: string[] = [];
		for (const [i, item] of settled.entries()) {
			if (item.status === 'rejected' && !isInvalidQuery(item.reason)) {
				unanswered.push(liveMachines[i].slug);
			}
			if (item.status === 'fulfilled') {
				totalThreads += item.value.total_threads;
				totalMatches += item.value.total_matches;
				for (const r of item.value.results) {
					results.push({ ...r, machine_state: 'running' });
				}
			} else if (firstError === null) {
				firstError = item.reason;
			}
		}
		return { results, totalThreads, totalMatches, firstError, unanswered };
	})();

	const restingPromise = (async () => {
		if (restingSlugs.length === 0) {
			return {
				results: [] as ThreadSearchResult[],
				totalMatches: 0,
				restingSearched: 0,
				restingTitlesOnly: 0,
				restingUncached: 0,
				restingTotal: 0,
				error: null as string | null
			};
		}
		const cachedDetails = await workspaceThreadCache.getSearchableDetailsForMachines(restingSlugs);
		const cachedSummaries: ThreadSummary[] = [];
		for (const slug of restingSlugs) {
			cachedSummaries.push(...workspaceThreadCache.getMachineSummaries(slug, { resting: true }));
		}
		// Include any resting thread summaries currently held in store (e.g. demo fleet).
		const seenSum = new Set(cachedSummaries.map((s) => `${s.machine}::${s.id}`));
		const restingSet = new Set(restingSlugs);
		for (const t of workspaceStore.threads) {
			if (!restingSet.has(t.machine)) continue;
			const k = `${t.machine}::${t.id}`;
			if (!seenSum.has(k)) {
				seenSum.add(k);
				cachedSummaries.push(t);
			}
		}
		return searchCachedRestingThreads({
			query: q,
			params,
			restingMachines,
			cachedDetails,
			cachedSummaries
		});
	})();

	const [live, resting] = await Promise.all([livePromise, restingPromise]);

	if (signal?.aborted) {
		throw new DOMException('Aborted', 'AbortError');
	}
	if (resting.error) {
		throw new Error(resting.error);
	}

	// A running machine that did not answer (an older base without the route, a
	// relay timeout) is searched from the threads saved on this device.
	const unansweredSet = new Set(live.unanswered);
	const unansweredMachines = liveMachines.filter((m) => unansweredSet.has(m.slug));
	let fallback: ThreadSearchResult[] = [];
	if (unansweredMachines.length > 0) {
		const slugs = unansweredMachines.map((m) => m.slug);
		const details = await workspaceThreadCache.getSearchableDetailsForMachines(slugs);
		if (signal?.aborted) {
			throw new DOMException('Aborted', 'AbortError');
		}
		fallback = searchCachedRestingThreads({
			query: q,
			params,
			restingMachines: [],
			unansweredMachines,
			cachedDetails: details,
			cachedSummaries: workspaceStore.threads.filter((t) => unansweredSet.has(t.machine))
		}).results;
	}

	if (
		live.results.length === 0 &&
		resting.results.length === 0 &&
		fallback.length === 0 &&
		live.firstError !== null &&
		(unansweredMachines.length === 0 || isInvalidQuery(live.firstError))
	) {
		throw live.firstError;
	}

	const mergedByKey = new Map<string, ThreadSearchResult>();
	for (const r of live.results) {
		mergedByKey.set(`${r.thread.machine}::${r.thread.id}`, r);
	}
	let addedRestingThreads = 0;
	let addedRestingMatches = 0;
	for (const r of [...resting.results, ...fallback]) {
		const key = `${r.thread.machine}::${r.thread.id}`;
		if (!mergedByKey.has(key)) {
			mergedByKey.set(key, r);
			addedRestingThreads += 1;
			addedRestingMatches += r.match_count;
		}
	}

	const merged = Array.from(mergedByKey.values());
	merged.sort((a, b) => {
		if (Boolean(a.title_match) !== Boolean(b.title_match)) return a.title_match ? -1 : 1;
		if (Boolean(a.cached) !== Boolean(b.cached)) return a.cached ? 1 : -1;
		if (a.thread.settled !== b.thread.settled) return a.thread.settled ? 1 : -1;
		return b.thread.updated_at.localeCompare(a.thread.updated_at);
	});

	const limit = params.limit && params.limit > 0 ? params.limit : 25;
	return {
		query: q,
		total_threads: live.totalThreads + addedRestingThreads,
		total_matches: live.totalMatches + addedRestingMatches,
		results: merged.slice(0, limit),
		resting_searched: resting.restingSearched,
		resting_titles_only: resting.restingTitlesOnly,
		resting_uncached: resting.restingUncached,
		resting_total: resting.restingTotal,
		skipped_running: skippedRunning > 0 ? skippedRunning : undefined,
		unanswered_machines: unansweredMachines.map((m) => m.slug)
	};
}

/** A 400 is the guest refusing the query (an invalid regex), not a machine that failed to answer. */
function isInvalidQuery(reason: unknown): boolean {
	return (reason as { status?: unknown } | null)?.status === 400;
}
