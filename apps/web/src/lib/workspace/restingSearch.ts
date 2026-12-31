import { normalizeRestingSummary } from './threadCache';
import { matchThreadQuery } from './threadMatch';
import { buildSnippet, compileSearchPattern, findRegexSpans, searchTurns } from './threadSearch';
import type {
	FindOptions,
	Machine,
	ThreadDetail,
	ThreadSearchMatch,
	ThreadSearchResult,
	ThreadSummary,
	Turn
} from './types';

const MAX_SNIPPETS_PER_THREAD = 3;

const TITLE_MATCH_WITHOUT_SPAN: ThreadSearchMatch = {
	turn_idx: -1,
	source: 'title',
	snippet: '',
	match_start: 0,
	match_end: 0
};

/** The turn without its tool output. A compaction stays: it decides whether the turn's note shows. */
function withoutToolOutput(turn: Turn): Turn {
	return {
		...turn,
		steps: (turn.steps ?? []).filter((step) => step.kind === 'compaction'),
		approval: undefined,
		approvals: undefined
	};
}

/**
 * Where in the conversation a result matched, or null when only its title did.
 * A machine from before `snippets=0` also sends tool output, which this skips.
 */
export function proseMatchOf(result: Pick<ThreadSearchResult, 'matches'>): ThreadSearchMatch | null {
	return result.matches?.find((m) => m.source !== 'title' && m.source !== 'tool') ?? null;
}

export type RestingMachineState = 'paused' | 'frozen' | 'stopped';

export function classifyRestingState(m: Machine): RestingMachineState | null {
	if (m.state === 'destroyed') return null;
	if (m.state === 'running' && !m.resting) return null;
	if (m.state === 'running' && m.resting?.tier === 'frozen') return 'frozen';
	if (m.state === 'running' && m.resting?.tier === 'paused') return 'paused';
	if (m.state === 'stopped') return 'stopped';
	return null;
}

function toThreadSummary(detail: ThreadDetail): ThreadSummary {
	return normalizeRestingSummary({
		id: detail.id,
		machine: detail.machine,
		title: detail.title,
		agent: detail.agent,
		model: detail.model,
		effort: detail.effort,
		worktree: detail.worktree,
		branch: detail.branch,
		access_mode: detail.access_mode,
		bucket: detail.bucket,
		status: detail.status,
		status_line: detail.status_line,
		waiting_background: detail.waiting_background,
		pinned: detail.pinned,
		settled: detail.settled,
		trigger_origin: detail.trigger_origin,
		diff_additions: detail.diff_additions,
		diff_deletions: detail.diff_deletions,
		turn_count: detail.turn_count,
		context_tokens: detail.context_tokens,
		output_tokens: detail.output_tokens,
		updated_at: detail.updated_at
	});
}

/**
 * Pure client-side search over locally cached threads & summaries for resting
 * (frozen / paused / stopped) machines. Never wakes any VM and never sends
 * tenant content to the control plane.
 */
export function searchCachedRestingThreads(input: {
	query: string;
	/** `snippets: false` answers with the first place in the conversation, without excerpts or tool output. */
	params: FindOptions & { snippets?: boolean };
	restingMachines: readonly Machine[];
	/** Running machines whose live search failed; searched here as `running`, outside the resting counts. */
	unansweredMachines?: readonly Machine[];
	cachedDetails: readonly ThreadDetail[];
	cachedSummaries: readonly ThreadSummary[];
}): {
	results: ThreadSearchResult[];
	totalMatches: number;
	restingSearched: number;
	restingTitlesOnly: number;
	restingUncached: number;
	restingTotal: number;
	error: string | null;
} {
	const q = input.query.trim();
	const restingTotal = input.restingMachines.length;
	const unanswered = input.unansweredMachines ?? [];
	if (!q || restingTotal + unanswered.length === 0) {
		return {
			results: [],
			totalMatches: 0,
			restingSearched: 0,
			restingTitlesOnly: 0,
			restingUncached: 0,
			restingTotal,
			error: null
		};
	}

	const opts: FindOptions = {
		scope: input.params.scope ?? 'all',
		caseSensitive: input.params.caseSensitive,
		wholeWord: input.params.wholeWord,
		regex: input.params.regex
	};
	const quiet = input.params.snippets === false;
	// The rail and the palette match a title's words in any order, on every machine.
	const titleHasWords = (thread: ThreadSummary): boolean =>
		quiet &&
		!opts.regex &&
		!opts.caseSensitive &&
		!opts.wholeWord &&
		matchThreadQuery(thread, q).matched;
	const { regex, error } = compileSearchPattern(q, opts);
	if (error) {
		return {
			results: [],
			totalMatches: 0,
			restingSearched: 0,
			restingTitlesOnly: 0,
			restingUncached: 0,
			restingTotal,
			error
		};
	}
	if (!regex) {
		return {
			results: [],
			totalMatches: 0,
			restingSearched: 0,
			restingTitlesOnly: 0,
			restingUncached: 0,
			restingTotal,
			error: null
		};
	}

	const stateBySlug = new Map<string, RestingMachineState | 'running'>();
	for (const m of input.restingMachines) {
		const st = classifyRestingState(m);
		if (st) stateBySlug.set(m.slug, st);
	}
	for (const m of unanswered) {
		if (!stateBySlug.has(m.slug)) stateBySlug.set(m.slug, 'running');
	}

	const bodyCoveredMachines = new Set<string>();
	const coveredMachines = new Set<string>();
	const detailKeys = new Set<string>();
	const results: ThreadSearchResult[] = [];
	let totalMatches = 0;

	for (const detail of input.cachedDetails) {
		const mState = stateBySlug.get(detail.machine);
		if (!mState) continue;
		bodyCoveredMachines.add(detail.machine);
		coveredMachines.add(detail.machine);
		const key = `${detail.machine}::${detail.id}`;
		detailKeys.add(key);

		const matches: ThreadSearchMatch[] = [];
		let count = 0;
		let titleMatch = false;

		if (opts.scope === 'all' && detail.title) {
			const titleSpans = findRegexSpans(detail.title, regex, 20);
			if (titleSpans.length > 0) {
				titleMatch = true;
				count += titleSpans.length;
				const { snippet, matchStart, matchEnd } = buildSnippet(
					detail.title,
					titleSpans[0][0],
					titleSpans[0][1]
				);
				matches.push({
					turn_idx: -1,
					source: 'title',
					snippet,
					match_start: matchStart,
					match_end: matchEnd
				});
			} else if (titleHasWords(detail)) {
				titleMatch = true;
				count += 1;
				matches.push(TITLE_MATCH_WITHOUT_SPAN);
			}
		}

		const turns = detail.turns ?? [];
		const bodyMatches = quiet
			? searchTurns(turns.map(withoutToolOutput), q, opts).matches.filter((m) => m.source !== 'tool')
			: searchTurns(turns, q, opts).matches;
		count += bodyMatches.length;
		if (quiet) {
			if (bodyMatches.length > 0) {
				const [first] = bodyMatches;
				matches.unshift({
					turn_id: first.turnId,
					turn_idx: first.turnIdx,
					source: first.source,
					snippet: '',
					match_start: 0,
					match_end: 0
				});
			}
			matches.length = Math.min(matches.length, 1);
		}
		for (const hit of quiet ? [] : bodyMatches) {
			if (matches.length >= MAX_SNIPPETS_PER_THREAD) break;
			matches.push({
				turn_id: hit.turnId,
				turn_idx: hit.turnIdx,
				source: hit.source,
				step_id: hit.stepId,
				step_kind: hit.stepKind,
				step_label: hit.stepLabel,
				snippet: hit.snippet,
				match_start: hit.matchStart,
				match_end: hit.matchEnd
			});
		}

		if (count > 0) {
			totalMatches += count;
			results.push({
				thread: toThreadSummary(detail),
				match_count: count,
				title_match: titleMatch || undefined,
				matches,
				cached: true,
				machine_state: mState
			});
		}
	}

	// Title-only fallback for cached resting thread summaries whose bodies are
	// not yet cached locally (when searching all scopes).
	if (opts.scope === 'all') {
		for (const summary of input.cachedSummaries) {
			const mState = stateBySlug.get(summary.machine);
			if (!mState) continue;
			coveredMachines.add(summary.machine);
			const key = `${summary.machine}::${summary.id}`;
			if (detailKeys.has(key)) continue;
			if (!summary.title) continue;
			const titleSpans = findRegexSpans(summary.title, regex, 20);
			if (titleSpans.length === 0) {
				if (!titleHasWords(summary)) continue;
				totalMatches += 1;
				results.push({
					thread: normalizeRestingSummary(summary),
					match_count: 1,
					title_match: true,
					matches: [TITLE_MATCH_WITHOUT_SPAN],
					cached: true,
					machine_state: mState
				});
				continue;
			}
			const { snippet, matchStart, matchEnd } = buildSnippet(
				summary.title,
				titleSpans[0][0],
				titleSpans[0][1]
			);
			totalMatches += titleSpans.length;
			results.push({
				thread: normalizeRestingSummary(summary),
				match_count: titleSpans.length,
				title_match: true,
				matches: [
					{
						turn_idx: -1,
						source: 'title',
						snippet,
						match_start: matchStart,
						match_end: matchEnd
					}
				],
				cached: true,
				machine_state: mState
			});
		}
	}

	let restingSearched = 0;
	let restingTitlesOnly = 0;
	for (const slug of coveredMachines) {
		if (stateBySlug.get(slug) !== 'running') {
			restingSearched += 1;
			if (!bodyCoveredMachines.has(slug)) {
				restingTitlesOnly += 1;
			}
		}
	}
	const restingUncached = Math.max(0, restingTotal - restingSearched);
	return {
		results,
		totalMatches,
		restingSearched,
		restingTitlesOnly,
		restingUncached,
		restingTotal,
		error: null
	};
}

export type RestingHitLabel = 'Frozen' | 'Paused' | 'Stopped';

/** The state word shown beside a hit that came from this device's cache, or null for a live hit. */
export function restingHitLabel(
	result: Pick<ThreadSearchResult, 'cached' | 'machine_state'>
): RestingHitLabel | null {
	if (!result.cached) return null;
	if (result.machine_state === 'frozen') return 'Frozen';
	if (result.machine_state === 'paused') return 'Paused';
	if (result.machine_state === 'stopped') return 'Stopped';
	return null;
}

/**
 * One line under cross-thread results saying how the machines that are not
 * running were covered; empty when every machine was searched live.
 */
export function restingSearchNote(res: {
	resting_searched?: number;
	resting_titles_only?: number;
	resting_uncached?: number;
	resting_total?: number;
	skipped_running?: number;
	unanswered_machines?: readonly string[];
}): string {
	const parts: string[] = [];
	const resting = restingNote(res);
	if (resting) parts.push(resting);
	const n = res.unanswered_machines?.length ?? 0;
	if (n > 0) {
		parts.push(
			`You see saved threads for ${n === 1 ? '1 running machine' : `${n} running machines`} that did not answer.`
		);
	}
	const skipped = Math.max(0, res.skipped_running ?? 0);
	if (skipped > 0) {
		parts.push(
			`${skipped === 1 ? '1 more running machine was' : `${skipped} more running machines were`} not searched.`
		);
	}
	return parts.join(' ');
}

function restingNote(res: {
	resting_searched?: number;
	resting_titles_only?: number;
	resting_uncached?: number;
	resting_total?: number;
}): string {
	const total = res.resting_total ?? 0;
	if (total <= 0) return '';
	const searched = Math.max(0, res.resting_searched ?? 0);
	const titlesOnly = Math.min(searched, Math.max(0, res.resting_titles_only ?? 0));
	const withBodies = Math.max(0, searched - titlesOnly);
	const uncached = Math.max(0, res.resting_uncached ?? total - searched);
	const machines = (n: number) => (n === 1 ? '1 machine' : `${n} machines`);
	if (searched === 0) {
		return uncached === 1
			? '1 machine is not running and has no threads saved on this device.'
			: `${uncached} machines are not running and have no threads saved on this device.`;
	}
	let lead: string;
	if (withBodies === 0) {
		lead = `Searched titles for ${machines(titlesOnly)} that ${titlesOnly === 1 ? 'is' : 'are'} not running (no messages saved here).`;
	} else if (titlesOnly === 0) {
		lead = `Searched ${machines(withBodies)} that ${withBodies === 1 ? 'is' : 'are'} not running, from threads saved on this device.`;
	} else {
		lead = `Searched ${machines(withBodies)} that ${withBodies === 1 ? 'is' : 'are'} not running from saved threads, and titles for ${titlesOnly} more.`;
	}
	if (uncached === 0) return lead;
	return `${lead} ${uncached} more ${uncached === 1 ? 'has' : 'have'} none saved here.`;
}
