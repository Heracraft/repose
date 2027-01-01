import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { GitBranchesResponse } from '$lib/workspace/types';

const mocks = vi.hoisted(() => ({
	getGitBranches: vi.fn(),
	openExternal: vi.fn(),
	other: { slug: 'other', state: 'running', resting: undefined as unknown }
}));

vi.mock('$env/dynamic/public', () => ({ env: { PUBLIC_API_URL: 'https://api.repose.test/v1' } }));
vi.mock('$lib/workspace/api', () => ({ getGitBranches: mocks.getGitBranches }));
vi.mock('$lib/workspace/host', () => ({ workspaceHost: { openExternal: mocks.openExternal } }));
vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: {
		activeMachineSlug: 'app',
		machines: [mocks.other],
		gitBranches: undefined,
		gitState: undefined,
		isRemoteMachineReachable: () => true
	}
}));

import BranchCue from './BranchCue.svelte';

const PATH = '/home/dev/app-login';
const PR_URL = 'https://github.com/o/r/pull/12';

function answer(worktree: string, branch: string, number?: number): GitBranchesResponse {
	return {
		is_git_repo: true,
		worktree,
		current_branch: branch,
		default_branch: 'main',
		has_remote: true,
		ahead: 0,
		behind: 0,
		ahead_of_default: 0,
		branches: [],
		worktrees: [],
		pr: number ? { number, title: '', url: PR_URL, state: 'OPEN' } : undefined
	};
}

const props = $state({
	thread: { id: 't1', machine: 'other', branch: 'login', worktree: PATH }
});
let component: Record<string, unknown> | undefined;
const writeText = vi.fn(() => Promise.resolve());

const find = (id: string) => document.querySelector<HTMLElement>(`[data-testid="${id}"]`);
function click(id: string): void {
	find(id)?.click();
	flushSync();
}
async function settle(): Promise<void> {
	await Promise.resolve();
	await Promise.resolve();
	flushSync();
}

beforeEach(() => {
	vi.clearAllMocks();
	mocks.other.resting = undefined;
	mocks.getGitBranches.mockResolvedValue(answer(PATH, 'login', 12));
	Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
	props.thread = { id: 't1', machine: 'other', branch: 'login', worktree: PATH };
	component = mount(BranchCue, { target: document.body, props });
	flushSync();
});

afterEach(async () => {
	if (component) await unmount(component);
	component = undefined;
	document.body.innerHTML = '';
});

describe('BranchCue', () => {
	it('shows no text and asks Git nothing until somebody clicks', () => {
		expect(find('branch-cue')?.textContent?.trim()).toBe('');
		expect(mocks.getGitBranches).not.toHaveBeenCalled();
	});

	it('asks about its own thread, on another machine too, and opens that pull request', async () => {
		click('branch-cue');
		expect(find('branch-menu-branch')?.textContent).toContain('login');
		expect(mocks.getGitBranches.mock.calls[0].slice(0, 2)).toEqual(['other', PATH]);
		await settle();
		click('branch-menu-pr');
		expect(mocks.openExternal).toHaveBeenCalledWith(PR_URL);
		expect(find('branch-menu')).toBeNull();
	});

	it('leaves a resting machine alone and still names the branch', () => {
		mocks.other.resting = { tier: 'frozen' };
		click('branch-cue');
		expect(mocks.getGitBranches).not.toHaveBeenCalled();
		expect(find('branch-menu-branch')?.textContent).toContain('login');
	});

	it('asks once per click when a poll replaces the thread object', () => {
		click('branch-cue');
		props.thread = { ...props.thread };
		flushSync();
		expect(find('branch-menu')).not.toBeNull();
		expect(mocks.getGitBranches).toHaveBeenCalledTimes(1);
	});

	it('closes on a thread switch and drops the answer that comes after it', async () => {
		let reply: (res: GitBranchesResponse) => void = () => {};
		mocks.getGitBranches.mockReturnValueOnce(new Promise((resolve) => (reply = resolve)));
		click('branch-cue');
		props.thread = { ...props.thread, id: 't2', branch: 'search' };
		flushSync();
		expect(find('branch-menu')).toBeNull();

		mocks.getGitBranches.mockReturnValueOnce(new Promise(() => {}));
		reply(answer(PATH, 'login', 12));
		await settle();
		click('branch-cue');
		expect(find('branch-menu-branch')?.textContent).toContain('search');
		expect(find('branch-menu-pr')).toBeNull();
	});

	it('copies the full path, not the shortened one on screen', () => {
		click('branch-cue');
		click('branch-menu-path');
		expect(writeText).toHaveBeenCalledWith(PATH);
	});

	it('takes Escape before the pane under it, and gives focus back', () => {
		const pane = vi.fn();
		window.addEventListener('keydown', pane);
		click('branch-cue');
		document.body.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })
		);
		flushSync();
		window.removeEventListener('keydown', pane);
		expect(find('branch-menu')).toBeNull();
		expect(pane).not.toHaveBeenCalled();
		expect(document.activeElement).toBe(find('branch-cue'));
	});

	it('keeps the branch Git answered with after the menu closes', async () => {
		props.thread = { ...props.thread, branch: 'main' };
		flushSync();
		click('branch-cue');
		await settle();
		click('branch-cue');
		expect(find('branch-menu')).toBeNull();
		expect(find('branch-cue')?.getAttribute('aria-label')).toContain('login');
	});

	it('goes away, menu included, when the folder is outside Git', async () => {
		mocks.getGitBranches.mockResolvedValue({ ...answer(PATH, 'main'), is_git_repo: false });
		const pane = vi.fn();
		click('branch-cue');
		await settle();
		expect(find('branch-cue')).toBeNull();
		window.addEventListener('keydown', pane);
		document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		window.removeEventListener('keydown', pane);
		expect(pane).toHaveBeenCalled();
	});

	it('closes when the keyboard moves on to another control', () => {
		const next = document.body.appendChild(document.createElement('button'));
		find('branch-cue')?.focus();
		click('branch-cue');
		next.focus();
		flushSync();
		expect(find('branch-menu')).toBeNull();
	});
});
