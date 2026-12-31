import { describe, expect, it } from 'vitest';
import {
	classifyRestingState,
	proseMatchOf,
	restingHitLabel,
	restingSearchNote,
	searchCachedRestingThreads
} from './restingSearch';
import type { Machine, ThreadDetail, ThreadSummary } from './types';

function makeMachine(overrides: Partial<Machine>): Machine {
	return {
		slug: 'box-1',
		name: 'box-1',
		state: 'running',
		size: 'small',
		is_local: false,
		memory_mb: 4096,
		memory_used_mb: 512,
		disk_gb: 20,
		disk_used_gb: 4,
		keep_awake: false,
		default_repo: 'owner/repo',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 0,
		...overrides
	};
}

function makeCachedDetail(overrides: Partial<ThreadDetail> = {}): ThreadDetail {
	return {
		id: 'thr-frozen-1',
		machine: 'billing-api',
		title: 'Triage duplicate Stripe webhook',
		agent: 'claude',
		model: 'claude-opus-5-5',
		worktree: '/home/dev/billing-api',
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-20T12:00:00Z',
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt: 'Check idempotency_key dedupe logic for invoice retries.',
				created_at: '2026-12-20T12:00:00Z',
				steps: [
					{
						id: 'step-1',
						kind: 'bash',
						label: 'Run webhook tests',
						command: 'go test ./internal/billing -run TestIdempotencyKey',
						output: 'PASS idempotency_key dedupe',
						status: 'ok'
					}
				],
				assistant_md: 'Added unique index on idempotency_key in Postgres.',
				streaming: false,
				edited_files: [],
				context_tokens: 0,
				output_tokens: 0
			}
		],
		queue: [],
		pending_approvals: [],
		...overrides
	};
}

describe('crossThreadSearch resting-machine cache search', () => {
	it('classifies running vs frozen, paused, stopped, and destroyed machines', () => {
		expect(classifyRestingState(makeMachine({ state: 'running' }))).toBeNull();
		expect(
			classifyRestingState(
				makeMachine({
					state: 'running',
					resting: { since: '2026-12-20T10:00:00Z', tier: 'frozen' }
				})
			)
		).toBe('frozen');
		expect(
			classifyRestingState(
				makeMachine({
					state: 'running',
					resting: { since: '2026-12-20T10:00:00Z', tier: 'paused' }
				})
			)
		).toBe('paused');
		expect(classifyRestingState(makeMachine({ state: 'stopped' }))).toBe('stopped');
		expect(classifyRestingState(makeMachine({ state: 'destroyed' }))).toBeNull();
	});

	it('searches cached thread content on frozen machines and reports resting coverage accurately', () => {
		const frozenCached = makeMachine({
			slug: 'billing-api',
			state: 'running',
			resting: { since: '2026-12-20T10:00:00Z', tier: 'frozen' }
		});
		const frozenUncached = makeMachine({
			slug: 'analytics-box',
			state: 'running',
			resting: { since: '2026-12-20T09:00:00Z', tier: 'frozen' }
		});
		const stoppedSummaryOnly = makeMachine({
			slug: 'legacy-api',
			state: 'stopped'
		});

		const legacySummary: ThreadSummary = {
			id: 'thr-legacy-1',
			machine: 'legacy-api',
			title: 'Rotate idempotency_key salt',
			agent: 'claude',
			model: 'claude-opus-5-5',
			worktree: '/home/dev/legacy-api',
			branch: 'main',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 0,
			output_tokens: 0,
			updated_at: '2026-12-19T12:00:00Z'
		};

		const res = searchCachedRestingThreads({
			query: 'idempotency_key',
			params: { scope: 'all' },
			restingMachines: [frozenCached, frozenUncached, stoppedSummaryOnly],
			cachedDetails: [makeCachedDetail()],
			cachedSummaries: [legacySummary]
		});

		expect(res.error).toBeNull();
		expect(res.restingTotal).toBe(3);
		expect(res.restingSearched).toBe(2); // billing-api (full cache) + legacy-api (cached summary)
		expect(res.restingTitlesOnly).toBe(1); // legacy-api had synced titles only
		expect(res.restingUncached).toBe(1); // analytics-box has nothing cached on this device
		expect(res.results).toHaveLength(2);

		const billingHit = res.results.find((r) => r.thread.machine === 'billing-api');
		expect(billingHit?.cached).toBe(true);
		expect(billingHit?.machine_state).toBe('frozen');
		expect(billingHit?.match_count).toBe(3); // prompt + step output + reply
		expect(billingHit?.matches.some((m) => m.source === 'tool' && m.step_id === 'step-1')).toBe(
			true
		);

		const legacyHit = res.results.find((r) => r.thread.machine === 'legacy-api');
		expect(legacyHit?.cached).toBe(true);
		expect(legacyHit?.machine_state).toBe('stopped');
		expect(legacyHit?.title_match).toBe(true);
	});

	it('respects scope and case sensitivity on cached resting threads and reports invalid regex', () => {
		const frozen = makeMachine({
			slug: 'billing-api',
			state: 'running',
			resting: { since: '2026-12-20T10:00:00Z', tier: 'frozen' }
		});

		const toolsOnly = searchCachedRestingThreads({
			query: 'TestIdempotencyKey',
			params: { scope: 'tools', caseSensitive: true },
			restingMachines: [frozen],
			cachedDetails: [makeCachedDetail()],
			cachedSummaries: []
		});
		expect(toolsOnly.results).toHaveLength(1);
		expect(toolsOnly.results[0].matches[0].source).toBe('tool');

		const promptsMiss = searchCachedRestingThreads({
			query: 'TestIdempotencyKey',
			params: { scope: 'prompts', caseSensitive: true },
			restingMachines: [frozen],
			cachedDetails: [makeCachedDetail()],
			cachedSummaries: []
		});
		expect(promptsMiss.results).toHaveLength(0);

		const badRegex = searchCachedRestingThreads({
			query: '[unclosed',
			params: { regex: true },
			restingMachines: [frozen],
			cachedDetails: [makeCachedDetail()],
			cachedSummaries: []
		});
		expect(badRegex.error).toBeTruthy();
		expect(badRegex.results).toHaveLength(0);
	});

	it('answers a quiet search with where the conversation matched, and no tool output', () => {
		const stopped = makeMachine({ slug: 'billing-api', state: 'stopped' });
		const search = (query: string) =>
			searchCachedRestingThreads({
				query,
				params: { snippets: false },
				restingMachines: [stopped],
				cachedDetails: [makeCachedDetail()],
				cachedSummaries: []
			}).results;

		const [hit] = search('idempotency_key');
		expect(hit.matches).toEqual([
			expect.objectContaining({ turn_id: 'turn-1', turn_idx: 0, source: 'prompt', snippet: '' })
		]);
		expect(proseMatchOf(hit)?.turn_id).toBe('turn-1');
		expect(search('TestIdempotencyKey')).toEqual([]);

		// The title's words count in any order, as they do for a running machine's threads.
		const [byTitle] = search('webhook stripe');
		expect(byTitle.title_match).toBe(true);
		expect(proseMatchOf(byTitle)).toBeNull();
	});

	it('skips the tool output an older machine still sends', () => {
		const match = { turn_idx: 0, snippet: '', match_start: 0, match_end: 0 };
		expect(proseMatchOf({ matches: [{ ...match, source: 'tool' }] })).toBeNull();
		expect(
			proseMatchOf({ matches: [{ ...match, source: 'tool' }, { ...match, source: 'reply' }] })?.source
		).toBe('reply');
	});

	it('labels only cached hits and writes a coverage note only when a machine was not searched live', () => {
		expect(restingHitLabel({ machine_state: 'running' })).toBeNull();
		expect(restingHitLabel({ cached: false, machine_state: 'frozen' })).toBeNull();
		expect(restingHitLabel({ cached: true, machine_state: 'frozen' })).toBe('Frozen');
		expect(restingHitLabel({ cached: true, machine_state: 'paused' })).toBe('Paused');
		expect(restingHitLabel({ cached: true, machine_state: 'stopped' })).toBe('Stopped');

		expect(restingSearchNote({})).toBe('');
		expect(restingSearchNote({ resting_total: 0, resting_searched: 0, resting_uncached: 0 })).toBe(
			''
		);
		const notes = [
			restingSearchNote({ resting_total: 2, resting_searched: 2, resting_uncached: 0 }),
			restingSearchNote({ resting_total: 3, resting_searched: 2, resting_uncached: 1 }),
			restingSearchNote({ resting_total: 1, resting_searched: 0, resting_uncached: 1 }),
			restingSearchNote({
				resting_total: 1,
				resting_searched: 1,
				resting_titles_only: 1,
				resting_uncached: 0
			}),
			restingSearchNote({
				resting_total: 2,
				resting_searched: 2,
				resting_titles_only: 1,
				resting_uncached: 0
			})
		];
		for (const note of notes) expect(note.length).toBeGreaterThan(0);
		expect(new Set(notes).size).toBe(notes.length);

		const skippedNote = restingSearchNote({ skipped_running: 2 });
		expect(skippedNote).toContain('2 more running machines');
	});

	it('searches the saved threads of a running machine that did not answer, outside the resting counts', () => {
		const running = makeMachine({ slug: 'billing-api', state: 'running' });
		const res = searchCachedRestingThreads({
			query: 'idempotency_key',
			params: {},
			restingMachines: [],
			unansweredMachines: [running],
			cachedDetails: [makeCachedDetail()],
			cachedSummaries: []
		});
		expect(res.error).toBeNull();
		expect(res.results).toHaveLength(1);
		expect(res.results[0].cached).toBe(true);
		expect(res.results[0].machine_state).toBe('running');
		expect(restingHitLabel(res.results[0])).toBeNull();
		expect(res.restingTotal).toBe(0);
		expect(res.restingSearched).toBe(0);
		expect(res.restingUncached).toBe(0);

		expect(restingSearchNote({ unanswered_machines: [] })).toBe('');
		const one = restingSearchNote({ unanswered_machines: ['billing-api'] });
		const both = restingSearchNote({
			resting_total: 1,
			resting_searched: 1,
			resting_uncached: 0,
			unanswered_machines: ['billing-api']
		});
		expect(one.length).toBeGreaterThan(0);
		expect(both.length).toBeGreaterThan(one.length);
	});
});
