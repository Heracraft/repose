import { describe, expect, it } from 'vitest';
import { threadBranch } from './threadBranch';
import type { GitBranchesResponse } from './types';

const MAIN = '/home/dev/app';
const SIDE = '/home/dev/app-login';
const PR = { number: 12, title: 'Login', url: 'https://github.com/o/r/pull/12', state: 'OPEN' };

function wt(path: string, branch: string) {
	return { path, name: '', branch, is_primary: path === MAIN, dirty_count: 0 };
}

function answer(over: Partial<GitBranchesResponse> = {}): GitBranchesResponse {
	return {
		is_git_repo: true,
		worktree: SIDE,
		current_branch: 'login',
		default_branch: 'main',
		has_remote: true,
		ahead: 0,
		behind: 0,
		ahead_of_default: 0,
		branches: [],
		worktrees: [wt(MAIN, 'main'), wt(SIDE, 'login')],
		...over
	};
}

const thread = { machine: 'app', branch: 'main', worktree: SIDE };
const centreOnMain = answer({ worktree: MAIN, current_branch: 'main', pr: { ...PR, number: 99 } });

describe('threadBranch', () => {
	it('prefers the branch the checkout is on now to the one the thread began on', () => {
		const known = { machine: 'app', worktrees: [wt(SIDE, 'login')] };
		expect(threadBranch(thread, known)).toMatchObject({ branch: 'login', path: SIDE });
	});

	it('never gives a thread the pull request of the checkout in the centre', () => {
		const known = { machine: 'app', branches: centreOnMain };
		expect(threadBranch(thread, known)?.pr).toBeUndefined();
		expect(threadBranch(thread, known, answer({ pr: PR }))?.pr?.number).toBe(12);
	});

	it('ignores what is known about the same path on another machine', () => {
		const known = { machine: 'other', branches: answer({ pr: PR }), worktrees: [wt(SIDE, 'login')] };
		expect(threadBranch(thread, known)).toEqual({ branch: 'main', path: SIDE, pr: undefined });
	});

	it('drops the path, the pull request and the fallback branch of a removed worktree', () => {
		const gone = answer({
			worktree: MAIN,
			current_branch: 'main',
			worktrees: [wt(MAIN, 'main')],
			pr: PR
		});
		const was = { ...thread, branch: 'login' };
		expect(threadBranch(was, { machine: 'app' }, gone)).toEqual({
			branch: 'login',
			path: '',
			pr: undefined
		});
	});

	it('uses the main checkout for a thread with no worktree', () => {
		const known = { machine: 'app', branches: centreOnMain };
		expect(threadBranch({ ...thread, worktree: '' }, known)).toMatchObject({
			branch: 'main',
			path: MAIN
		});
	});

	it('is null only when this checkout is outside Git', () => {
		const plain = answer({ is_git_repo: false, worktrees: [] });
		expect(threadBranch(thread, { machine: 'app', branches: plain })).toBeNull();
		const centrePlain = answer({ is_git_repo: false, worktree: '/tmp/notes', worktrees: [] });
		expect(threadBranch(thread, { machine: 'app', branches: centrePlain })).not.toBeNull();
	});

	it.each(['HEAD', 'HEAD (no branch)'])('has no branch name on a detached %s', (head) => {
		const detached = answer({ current_branch: head });
		expect(threadBranch(thread, { machine: 'app' }, detached)?.branch).toBe('');
	});

	it.each([
		[{ state: 'OPEN' }, 'open'],
		[{ state: 'OPEN', is_draft: true }, 'draft'],
		[{ state: 'MERGED', is_draft: true }, 'merged'],
		[{ state: 'CLOSED' }, 'closed']
	])('reads the pull request state %o as %s', (over, state) => {
		const res = answer({ pr: { ...PR, ...over } });
		expect(threadBranch(thread, { machine: 'app' }, res)?.pr?.state).toBe(state);
	});

	it('refuses a pull request link that is not http', () => {
		const res = answer({ pr: { ...PR, url: 'javascript:alert(1)' } });
		expect(threadBranch(thread, { machine: 'app' }, res)?.pr).toBeUndefined();
	});
});
