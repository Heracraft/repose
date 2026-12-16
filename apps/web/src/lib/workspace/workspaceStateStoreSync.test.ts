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
import { workspaceMode } from './mode.svelte';
import {
	createGroup,
	loadSidebarOrgState,
	renameGroup,
	saveSidebarOrgState,
	ungroupGroup
} from './sidebarOrg';
import { WorkspaceStore } from './store.svelte';
import {
	normalizeSyncedWorkspaceState,
	syncedStatesEqual,
	type SyncedWorkspaceState
} from './workspaceStateSync';

function createMockServer(userId = 'user-canonical') {
	let revision = 0;
	let state: SyncedWorkspaceState | null = null;
	let updatedAt: string | null = null;

	const getSpy = vi.spyOn(api, 'getWorkspaceState').mockImplementation(async (opts) => {
		const etag = `"ws-rev-${revision}"`;
		if (opts?.ifNoneMatch && opts.ifNoneMatch === etag) {
			return { status: 'not_modified', etag };
		}
		return {
			status: 'ok',
			etag,
			envelope: {
				user_id: userId,
				revision,
				updated_at: updatedAt,
				state: state ? structuredClone(state) : null
			}
		};
	});

	const putSpy = vi.spyOn(api, 'putWorkspaceState').mockImplementation(async (baseRev, raw) => {
		if (baseRev !== revision) {
			return {
				status: 'conflict',
				envelope: {
					user_id: userId,
					revision,
					updated_at: updatedAt,
					state: state ? structuredClone(state) : null
				}
			};
		}
		const normalized = normalizeSyncedWorkspaceState(raw);
		if (state && syncedStatesEqual(state, normalized)) {
			return {
				status: 'ok',
				etag: `"ws-rev-${revision}"`,
				envelope: {
					user_id: userId,
					revision,
					updated_at: updatedAt,
					state: structuredClone(state)
				}
			};
		}
		revision += 1;
		state = normalized;
		updatedAt = new Date().toISOString();
		return {
			status: 'ok',
			etag: `"ws-rev-${revision}"`,
			envelope: {
				user_id: userId,
				revision,
				updated_at: updatedAt,
				state: structuredClone(state)
			}
		};
	});

	return {
		getSpy,
		putSpy,
		snapshot: () => ({ revision, state })
	};
}

describe('WorkspaceStore cross-device state sync', () => {
	beforeEach(() => {
		vi.useFakeTimers();
		vi.restoreAllMocks();
		localStorage.clear();
		workspaceMode.setModeForTest('hosted');
	});

	afterEach(() => {
		vi.useRealTimers();
		vi.restoreAllMocks();
		localStorage.clear();
	});

	it('seeds canonical desktop browser state to server, syncs to phone, and resolves 409 conflicts via 3-way merge', async () => {
		const server = createMockServer();

		// 1. Existing desktop browser already has local groups & preferences before rollout.
		const created = createGroup(loadSidebarOrgState(), 'Frontend', ['kanali:thr-1']);
		saveSidebarOrgState(created.state);
		localStorage.setItem('repose.ws.railGroupMode', 'groups');
		localStorage.setItem('repose.ws.expandThinking', 'true');

		const desktop = new WorkspaceStore();
		await desktop.syncWorkspaceState({ force: true });

		expect(server.snapshot().revision).toBe(1);
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Frontend']);
		expect(server.snapshot().state?.rail_group_mode).toBe('groups');
		expect(server.snapshot().state?.always_expand_thinking).toBe(true);

		// Save desktop's localStorage snapshot and switch to a fresh phone browser.
		const desktopStorage = new Map<string, string>();
		for (let i = 0; i < localStorage.length; i += 1) {
			const k = localStorage.key(i)!;
			desktopStorage.set(k, localStorage.getItem(k)!);
		}
		localStorage.clear();

		// 2. Fresh phone browser pulls canonical state from server.
		const phone = new WorkspaceStore();
		const phoneBeforeNonce = phone.sidebarOrgNonce;
		await phone.syncWorkspaceState({ force: true });

		expect(phone.sidebarOrgNonce).toBeGreaterThan(phoneBeforeNonce);
		expect(phone.railGroupMode).toBe('groups');
		expect(phone.alwaysExpandThinking).toBe(true);
		expect(loadSidebarOrgState().groups.map((g) => g.name)).toEqual(['Frontend']);

		// 3. Phone creates a new group "On The Go" and waits for debounced PUT -> rev 2.
		const phoneOrg = createGroup(loadSidebarOrgState(), 'On The Go', ['kanali:thr-2']);
		phone.commitSidebarOrg(phoneOrg.state, 'structural');
		await vi.advanceTimersByTimeAsync(400);

		expect(server.snapshot().revision).toBe(2);
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Frontend', 'On The Go']);

		// 4. Phone also deletes "On The Go" later -> rev 3, while desktop was still on rev 1.
		const afterDelete = ungroupGroup(loadSidebarOrgState(), phoneOrg.group!.id);
		phone.commitSidebarOrg(afterDelete, 'structural');
		await vi.advanceTimersByTimeAsync(400);
		expect(server.snapshot().revision).toBe(3);

		// Restore desktop's stale localStorage (at rev 1) and rename "Frontend" -> "Core UI".
		localStorage.clear();
		for (const [k, v] of desktopStorage.entries()) {
			localStorage.setItem(k, v);
		}
		const desktop2 = new WorkspaceStore();
		const renamed = renameGroup(loadSidebarOrgState(), created.group!.id, 'Core UI');
		desktop2.commitSidebarOrg(renamed, 'structural');
		await vi.advanceTimersByTimeAsync(400);

		// Desktop's PUT hit 409 (base_revision 1 vs server 3), 3-way merged, and wrote rev 4.
		expect(server.snapshot().revision).toBe(4);
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Core UI']);

		desktop.dispose();
		phone.dispose();
		desktop2.dispose();
	});

	it('performs no remote sync calls in local mode', async () => {
		workspaceMode.setModeForTest('local');
		const getSpy = vi.spyOn(api, 'getWorkspaceState');
		const putSpy = vi.spyOn(api, 'putWorkspaceState');

		const store = new WorkspaceStore();
		await store.syncWorkspaceState({ force: true });
		const created = createGroup(loadSidebarOrgState(), 'Local Only');
		store.commitSidebarOrg(created.state, 'structural');
		await vi.advanceTimersByTimeAsync(2500);

		expect(getSpy).not.toHaveBeenCalled();
		expect(putSpy).not.toHaveBeenCalled();
		store.dispose();
	});
});
