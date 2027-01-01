import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

vi.mock('$lib/auth.svelte', () => ({
	getAccessToken: vi.fn(async () => 'jwt-test-token')
}));

import * as api from './api';
import {
	createGroup,
	findGroupForThread,
	loadSidebarOrgState,
	makeThreadKey,
	saveSidebarOrgState
} from './sidebarOrg';
import { WorkspaceStore } from './store.svelte';

describe('Group "+" new thread flow', () => {
	beforeEach(() => {
		vi.restoreAllMocks();
		localStorage.clear();
	});

	afterEach(() => {
		vi.restoreAllMocks();
	});

	it('assigns a newly created thread into the targeted group and cleans up temp key on reconcile', async () => {
		const store = new WorkspaceStore();
		const created = createGroup(loadSidebarOrgState(), 'Frontend');
		saveSidebarOrgState(created.state);
		const groupId = created.group!.id;

		vi.spyOn(api, 'createThread').mockResolvedValueOnce({
			thread: {
				id: 'thr-real-42',
				machine: 'kanali',
				title: 'Add group plus button',
				agent: 'claude',
				model: 'claude-sonnet-4-6',
				worktree: '/home/dev/kanali',
				branch: 'main',
				access_mode: 'full',
				bucket: 'active',
				status: 'working',
				pinned: false,
				settled: false,
				diff_additions: 0,
				diff_deletions: 0,
				turn_count: 1,
				context_tokens: 0,
				output_tokens: 0,
				updated_at: '2026-12-15T18:00:00Z',
				turns: [],
				queue: [],
				pending_approvals: []
			}
		});

		const beforeNonce = store.sidebarOrgNonce;
		store.startDraftThread('kanali', { groupId });
		expect(store.draftTargetGroupId).toBe(groupId);

		await store.createThread({ machine: 'kanali', prompt: 'Add group plus button' });

		expect(store.draftTargetGroupId).toBeNull();
		expect(store.sidebarOrgNonce).toBeGreaterThan(beforeNonce);

		const finalOrg = loadSidebarOrgState();
		const assigned = findGroupForThread(finalOrg.groups, makeThreadKey('kanali', 'thr-real-42'));
		expect(assigned?.id).toBe(groupId);
		expect(finalOrg.groups[0].threadKeys).toEqual([makeThreadKey('kanali', 'thr-real-42')]);
	});

	it('rolls back optimistic group membership and restores draftTargetGroupId if createThread fails', async () => {
		const store = new WorkspaceStore();
		const created = createGroup(loadSidebarOrgState(), 'Backend');
		saveSidebarOrgState(created.state);
		const groupId = created.group!.id;

		vi.spyOn(api, 'createThread').mockRejectedValueOnce(new Error('network down'));

		store.startDraftThread('kanali', { groupId });
		await expect(
			store.createThread({ machine: 'kanali', prompt: 'Should fail cleanly' })
		).rejects.toThrow('network down');

		const afterOrg = loadSidebarOrgState();
		expect(afterOrg.groups[0].threadKeys).toEqual([]);
		expect(store.draftTargetGroupId).toBe(groupId);
	});

	it('starts in the main checkout, not in the worktree Git was last read for (I-2756)', async () => {
		const store = new WorkspaceStore();
		const side = '/home/dev/app-login';
		vi.spyOn(api, 'getGitBranches').mockRejectedValue(new Error('offline'));
		vi.spyOn(api, 'getGitState').mockResolvedValue({
			active_worktree: side,
			worktrees: [{ path: side, name: '', branch: 'login', is_primary: false, dirty_count: 0 }],
			files: []
		} as unknown as Awaited<ReturnType<typeof api.getGitState>>);
		const create = vi.spyOn(api, 'createThread').mockRejectedValue(new Error('stop here'));

		store.startDraftThread('kanali');
		await store.refreshGit(side);
		expect(store.activeWorktreePath).toBe(side);

		await expect(store.createThread({ machine: 'kanali', prompt: 'Go' })).rejects.toThrow();
		expect(create.mock.calls[0][1].worktree || '').toBe('');

		await expect(
			store.createThread({ machine: 'kanali', prompt: 'Go', worktree: side })
		).rejects.toThrow();
		expect(create.mock.calls[1][1].worktree).toBe(side);
	});
});
