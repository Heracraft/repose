import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: 'local'
	}
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'jwt-test-token')
}));

import {
	evaluateRewindAvailability,
	mergeRewoundPrompt,
	middleTruncateBranch,
	needsDefaultBranchGuard,
	promoteDefaultBranchShipAction,
	resolveShipCTA,
	resolveShipMenuActions,
	safeHttpUrl,
	sanitizeBranchInput,
	shipPhaseLabel,
	summarizeGitChanges
} from './checkpoints';
import { parseMultiFileUnifiedDiff } from './diff';
import { WorkspaceStore } from './store.svelte';
import type {
	GitBranchesResponse,
	GitState,
	ThreadCheckpointsResponse,
	ThreadDetail
} from './types';

function makeGitState(overrides: Partial<GitState> = {}): GitState {
	return {
		worktrees: [{ path: '/repo', name: 'repo', branch: 'feat/x', is_primary: true, dirty_count: 0 }],
		active_worktree: '/repo',
		files: [],
		ahead: 0,
		behind: 0,
		...overrides
	};
}

function makeBranches(overrides: Partial<GitBranchesResponse> = {}): GitBranchesResponse {
	return {
		is_git_repo: true,
		worktree: '/repo',
		current_branch: 'feat/x',
		default_branch: 'main',
		has_remote: true,
		ahead: 0,
		behind: 0,
		ahead_of_default: 0,
		branches: [],
		worktrees: [],
		...overrides
	};
}

describe('checkpoints & rewind helpers', () => {
	afterEach(() => {
		vi.restoreAllMocks();
	});

	it('evaluates rewind availability for non-git, missing, shared, and isolated checkouts', () => {
		expect(evaluateRewindAvailability(null, 0).checkpointReady).toBe(false);

		const nonGit: ThreadCheckpointsResponse = {
			thread_id: 'th-1',
			worktree: '/tmp/notes',
			is_git_repo: false,
			is_isolated_worktree: false,
			checkpoints: []
		};
		const nonGitRes = evaluateRewindAvailability(nonGit, 0);
		expect(nonGitRes.checkpointReady).toBe(false);
		expect(nonGitRes.disabledReason).toContain('Git repository');

		const missingOrd: ThreadCheckpointsResponse = {
			thread_id: 'th-1',
			worktree: '/repo',
			is_git_repo: true,
			is_isolated_worktree: false,
			checkpoints: [{ ordinal: 0, turn_index: -1, status: 'missing', files: [], additions: 0, deletions: 0 }]
		};
		expect(evaluateRewindAvailability(missingOrd, 0).checkpointReady).toBe(false);

		const sharedReady: ThreadCheckpointsResponse = {
			thread_id: 'th-1',
			worktree: '/repo',
			is_git_repo: true,
			is_isolated_worktree: false,
			checkpoints: [{ ordinal: 1, turn_index: 0, status: 'ready', files: [], additions: 4, deletions: 1 }]
		};
		const sharedRes = evaluateRewindAvailability(sharedReady, 1);
		expect(sharedRes.checkpointReady).toBe(true);
		expect(sharedRes.sharedCheckoutWarning).toBe(true);

		const isolatedReady: ThreadCheckpointsResponse = {
			...sharedReady,
			is_isolated_worktree: true
		};
		const isoRes = evaluateRewindAvailability(isolatedReady, 1);
		expect(isoRes.checkpointReady).toBe(true);
		expect(isoRes.sharedCheckoutWarning).toBe(false);
	});

	it('merges rewound prompt cleanly into empty or in-progress composer draft', () => {
		expect(mergeRewoundPrompt('', 'Fix the bug')).toBe('Fix the bug');
		expect(mergeRewoundPrompt('Also add tests', 'Fix the bug')).toBe('Fix the bug\n\nAlso add tests');
		expect(mergeRewoundPrompt('Fix the bug', 'Fix the bug')).toBe('Fix the bug');
		expect(mergeRewoundPrompt('Existing draft', '')).toBe('Existing draft');
	});

	it('middle-truncates long branch names and sanitizes new branch input', () => {
		expect(middleTruncateBranch('main', 20)).toBe('main');
		const trunc = middleTruncateBranch('feat/very-long-workspace-branch-name-for-checkpoints', 24);
		expect(trunc.length).toBeLessThanOrEqual(24);
		expect(trunc).toContain('…');
		expect(trunc.startsWith('feat/')).toBe(true);
		expect(trunc.endsWith('checkpoints')).toBe(true);

		expect(sanitizeBranchInput('  My New Feature! ')).toBe('my-new-feature');
		expect(sanitizeBranchInput('--bad..branch.lock')).toBe('bad.branch');
		expect(sanitizeBranchInput('refs/heads/foo')).toBe('heads/foo');
		expect(sanitizeBranchInput('HEAD')).toBe('');
		expect(sanitizeBranchInput('@')).toBe('');
	});
});

describe('1-click Ship / PR contextual CTA state machine', () => {
	const dirtyState = makeGitState({
		files: [{ path: 'a.go', status: 'M', staged: false, additions: 12, deletions: 3 }]
	});

	it('summarizes unique changed files and additions/deletions', () => {
		const summary = summarizeGitChanges(
			makeGitState({
				files: [
					{ path: 'a.go', status: 'M', staged: true, additions: 5, deletions: 1 },
					{ path: 'a.go', status: 'M', staged: false, additions: 2, deletions: 0 },
					{ path: 'b.go', status: 'A', staged: false, additions: 10, deletions: 0 }
				]
			})
		);
		expect(summary).toEqual({ additions: 17, deletions: 1, fileCount: 2, dirty: true });
	});

	it('resolves all contextual primary CTA states', () => {
		expect(resolveShipCTA(makeGitState(), makeBranches({ is_git_repo: false })).action).toBe('init');

		expect(
			resolveShipCTA(dirtyState, makeBranches({ current_branch: 'feat/x', has_remote: true })).label
		).toBe('Commit, push & PR');

		expect(
			resolveShipCTA(
				dirtyState,
				makeBranches({
					current_branch: 'feat/x',
					pr: { number: 12, title: 'Open', url: 'https://example.com/12', state: 'OPEN' }
				})
			).label
		).toBe('Commit & push');

		const dirtyDefault = resolveShipCTA(dirtyState, makeBranches({ current_branch: 'main' }));
		expect(dirtyDefault.label).toBe('Commit & push');
		expect(dirtyDefault.needsDefaultBranchGuard).toBe(true);

		expect(resolveShipCTA(dirtyState, makeBranches({ has_remote: false })).label).toBe('Commit');

		expect(
			resolveShipCTA(makeGitState(), makeBranches({ current_branch: 'feat/x', ahead: 2 })).label
		).toBe('Push & create PR');

		expect(
			resolveShipCTA(makeGitState(), makeBranches({ current_branch: 'main', ahead: 2 })).label
		).toBe('Push');

		expect(
			resolveShipCTA(makeGitState(), makeBranches({ current_branch: 'feat/x', behind: 3 })).label
		).toBe('Pull');

		expect(
			resolveShipCTA(
				makeGitState(),
				makeBranches({ current_branch: 'feat/x', ahead: 0, behind: 0, ahead_of_default: 2 })
			).label
		).toBe('Create PR');

		const synced = resolveShipCTA(makeGitState(), makeBranches({ current_branch: 'main' }));
		expect(synced.label).toBe('Up to date');
		expect(synced.disabled).toBe(true);
	});

	it('produces explicit dropdown actions with disabled reasons and default-branch guard checks', () => {
		const actions = resolveShipMenuActions(makeGitState(), makeBranches({ has_remote: false }));
		expect(actions.find((a) => a.action === 'commit')?.disabled).toBe(true);
		expect(actions.find((a) => a.action === 'push')?.disabledReason).toContain('remote');
		expect(actions.find((a) => a.action === 'create_pr')?.disabledReason).toContain('remote');

		expect(needsDefaultBranchGuard('commit_push', makeBranches({ current_branch: 'main' }))).toBe(true);
		expect(needsDefaultBranchGuard('commit', makeBranches({ current_branch: 'main' }))).toBe(false);
		expect(needsDefaultBranchGuard('commit_push', makeBranches({ current_branch: 'feat/a' }))).toBe(false);

		expect(shipPhaseLabel('commit_push_pr', true)).toBe('branch');
		expect(shipPhaseLabel('commit_push_pr', false)).toBe('commit, push & PR');
	});

	it('validates PR URLs with safeHttpUrl and blocks javascript/data/non-URLs', () => {
		expect(safeHttpUrl('javascript:alert(1)')).toBeNull();
		expect(safeHttpUrl('data:text/html,<script>alert(1)</script>')).toBeNull();
		expect(safeHttpUrl('Created PR successfully')).toBeNull();
		expect(safeHttpUrl('')).toBeNull();
		expect(safeHttpUrl(undefined)).toBeNull();
		expect(safeHttpUrl('https://github.com/Heracraft/repose/pull/83')).toBe(
			'https://github.com/Heracraft/repose/pull/83'
		);
		expect(safeHttpUrl('http://localhost:3000/org/repo/pulls/1')).toBe(
			'http://localhost:3000/org/repo/pulls/1'
		);
	});

	it('disables bare Push when dirty with 0 ahead, disables Create PR on clean main, and promotes default-branch PR actions', () => {
		const dirtyZeroAhead = resolveShipMenuActions(
			dirtyState,
			makeBranches({ current_branch: 'feat/x', ahead: 0, has_remote: true })
		);
		expect(dirtyZeroAhead.find((a) => a.action === 'push')?.disabled).toBe(true);
		expect(dirtyZeroAhead.find((a) => a.action === 'commit')?.disabled).toBe(false);

		const cleanMain = resolveShipMenuActions(
			makeGitState(),
			makeBranches({ current_branch: 'main', default_branch: 'main', ahead: 0, ahead_of_default: 0 })
		);
		expect(cleanMain.find((a) => a.action === 'create_pr')?.disabled).toBe(true);

		expect(promoteDefaultBranchShipAction('create_pr', false)).toBe('push_pr');
		expect(promoteDefaultBranchShipAction('create_pr', true)).toBe('commit_push_pr');
		expect(promoteDefaultBranchShipAction('commit_push', true)).toBe('commit_push');
	});

	it('parses multi-file checkpoint unified patches into per-file sections', () => {
		const patch = [
			'diff --git a/a.go b/a.go',
			'--- a/a.go',
			'+++ b/a.go',
			'@@ -1,2 +1,3 @@',
			' package a',
			'+const X = 1',
			' func f() {}',
			'diff --git a/b.ts b/b.ts',
			'--- a/b.ts',
			'+++ b/b.ts',
			'@@ -1,2 +1,1 @@',
			'-export const oldVal = 1;',
			' export const keep = 2;'
		].join('\n');
		const sections = parseMultiFileUnifiedDiff(patch);
		expect(sections).toHaveLength(2);
		expect(sections[0].path).toBe('a.go');
		expect(sections[0].additions).toBe(1);
		expect(sections[1].path).toBe('b.ts');
		expect(sections[1].deletions).toBe(1);
	});
});

describe('WorkspaceStore.rewindThread composer re-hydration', () => {
	const originalFetch = globalThis.fetch;

	afterEach(() => {
		globalThis.fetch = originalFetch;
		vi.restoreAllMocks();
	});

	it('rewinds thread turns, re-hydrates composer prompt & attachments, focuses composer, and refreshes git', async () => {
		const initialThread: ThreadDetail = {
			id: 'thr-rw',
			machine: 'devbox',
			title: 'Rewind flow',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '/home/dev/app',
			branch: 'feat/rewind',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 10,
			diff_deletions: 2,
			turn_count: 2,
			context_tokens: 1000,
			output_tokens: 200,
			updated_at: '2026-12-14T06:00:00Z',
			turns: [
				{
					id: 't1',
					index: 0,
					prompt: 'First prompt',
					created_at: '2026-12-14T06:00:00Z',
					steps: [],
					assistant_md: 'Done 1',
					streaming: false,
					edited_files: [],
					context_tokens: 500,
					output_tokens: 100
				},
				{
					id: 't2',
					index: 1,
					prompt: 'Second prompt to edit',
					created_at: '2026-12-14T06:01:00Z',
					steps: [],
					assistant_md: 'Done 2',
					streaming: false,
					edited_files: ['app.go'],
					attachments: [{ id: 'att-9', name: 'spec.md', kind: 'file' }],
					context_tokens: 1000,
					output_tokens: 100
				}
			],
			queue: [],
			pending_approvals: []
		};

		let gitRefreshes = 0;
		const jsonRes = (body: unknown) =>
			new Response(JSON.stringify(body), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});

		globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/health')) {
				return jsonRes({ ok: true, mode: 'local', local_machine: 'devbox', preview_origin: '' });
			}
			if (url.endsWith('/fleet')) {
				return jsonRes({
					machines: [
						{
							slug: 'devbox',
							name: 'devbox',
							state: 'running',
							size: 'small',
							is_local: true,
							memory_mb: 4096,
							memory_used_mb: 1024,
							disk_gb: 20,
							disk_used_gb: 5,
							keep_awake: false,
							default_repo: '/home/dev/app',
							active_ports: 0,
							pending_approvals: 0,
							active_threads: 0
						}
					],
					needs_you_count: 0,
					active_count: 0
				});
			}
			if (url.includes('/threads/thr-rw/rewind') && init?.method === 'POST') {
				const parsed = JSON.parse(String(init.body)) as { turn_index: number; revert_files: boolean };
				expect(parsed).toEqual({ turn_index: 1, revert_files: true });
				return jsonRes({
					thread: {
						...initialThread,
						turn_count: 1,
						turns: [initialThread.turns[0]]
					},
					prompt: 'Second prompt to edit',
					attachments: [{ id: 'att-9', name: 'spec.md', kind: 'file' }],
					reverted_files: true,
					pruned_checkpoints: 1
				});
			}
			if (url.includes('/threads/thr-rw')) {
				return jsonRes({ thread: initialThread });
			}
			if (url.includes('/threads')) {
				return jsonRes({ threads: [initialThread] });
			}
			if (url.includes('/git/branches')) {
				return jsonRes(makeBranches());
			}
			if (url.includes('/git')) {
				gitRefreshes += 1;
				return jsonRes(makeGitState());
			}
			if (url.includes('/agents')) return jsonRes({ agents: [] });
			if (url.includes('/commands')) return jsonRes({ commands: [] });
			if (url.includes('/ports')) return jsonRes({ ports: [] });
			if (url.includes('/governance')) {
				return jsonRes({
					machine: 'devbox',
					connectors: [],
					pending_approvals: [],
					mcp_servers: [],
					webhooks: [],
					triggers: [],
					trigger_runs: [],
					snapshots: []
				});
			}
			if (url.includes('/terminals')) return jsonRes({ terminals: [] });
			if (url.includes('/preferences')) return jsonRes({ notify_when_away: false });
			return jsonRes({});
		}) as unknown as typeof fetch;

		const store = new WorkspaceStore();
		await store.init();
		await store.selectThread('devbox', 'thr-rw');

		const focusBefore = store.composerFocusNonce;
		const gitBefore = gitRefreshes;
		store.composerDraft = 'extra note';
		store.selectedCheckpointOrdinal = 2;

		const res = await store.rewindThread(1, true);
		expect(res?.reverted_files).toBe(true);
		expect(store.activeThread?.turns).toHaveLength(1);
		expect(store.selectedCheckpointOrdinal).toBeNull();
		expect(store.composerDraft).toBe('Second prompt to edit\n\nextra note');
		expect(store.composerAttachments.some((a) => a.name === 'spec.md')).toBe(true);
		expect(store.composerFocusNonce).toBeGreaterThan(focusBefore);

		await new Promise((r) => setTimeout(r, 20));
		expect(gitRefreshes).toBeGreaterThan(gitBefore);
		store.dispose();
	});
});
