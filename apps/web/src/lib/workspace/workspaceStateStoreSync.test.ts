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
	markThreadVisited,
	readSidebarOrgWriterRev,
	renameGroup,
	saveSidebarOrgState,
	SIDEBAR_ORG_STORAGE_KEY,
	ungroupGroup
} from './sidebarOrg';
import { WorkspaceStore } from './store.svelte';
import {
	normalizeSyncedWorkspaceState,
	syncedStatesEqual,
	WORKSPACE_SYNC_META_KEY,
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

	it('blocks a legacy/older sibling browser window from wiping newly created groups via localStorage', async () => {
		const server = createMockServer();

		// 1. Window A starts with one group and syncs to rev 1.
		const initial = createGroup(loadSidebarOrgState(), 'Existing', ['kanali:t1']);
		saveSidebarOrgState(initial.state);
		const winA = new WorkspaceStore();
		// Attach storage listener (mirrors WorkspaceStore.init mounting).
		await winA.syncWorkspaceState({ force: true });
		expect(server.snapshot().revision).toBe(1);

		// Start listeners by invoking init-equivalent storage event through window after mounting.
		// Simulate Window A creating a new group "Release".
		const withNew = createGroup(winA.readSidebarOrg(), 'Release', []);
		winA.commitSidebarOrg(withNew.state, 'structural');
		await vi.advanceTimersByTimeAsync(450);

		expect(server.snapshot().revision).toBe(2);
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Existing', 'Release']);
		const revAfterCreate = readSidebarOrgWriterRev();
		expect(revAfterCreate).toBeGreaterThan(0);

		// 2. Simulate an unrefreshed pre-sync window overwriting localStorage WITHOUT _writerRev
		//    and with its stale in-memory groups (missing "Release") plus a newer visitedAt.
		const legacyPayload = JSON.stringify({
			version: 1,
			sortMode: 'updated_at',
			showWorkingShelf: false,
			groups: initial.state.groups,
			visitedAt: { 'kanali:t1': 999_999 },
			workingSince: {},
			completedUnseenAt: {}
		});
		localStorage.setItem(SIDEBAR_ORG_STORAGE_KEY, legacyPayload);

		// Even before a storage event fires, readSidebarOrg preserves "Release" and keeps newer visitedAt.
		const protectedRead = winA.readSidebarOrg();
		expect(protectedRead.groups.map((g) => g.name)).toEqual(['Existing', 'Release']);
		expect(protectedRead.visitedAt['kanali:t1']).toBe(999_999);

		// A subsequent push or sync NEVER wipes "Release" on the server.
		await winA.syncWorkspaceState({ force: true });
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Existing', 'Release']);

		winA.dispose();
	});

	it('coalesces passive read-state updates to 30s and does not storm PUT on rapid updates or 304 polls', async () => {
		const server = createMockServer();

		const initial = createGroup(loadSidebarOrgState(), 'Core', ['kanali:t1']);
		saveSidebarOrgState(initial.state);
		const store = new WorkspaceStore();
		await store.syncWorkspaceState({ force: true });
		expect(server.putSpy).toHaveBeenCalledTimes(1);

		// Rapid passive visitedAt updates should NOT fire PUT within 2s or 15s.
		let org = store.readSidebarOrg();
		org = markThreadVisited(org, 'kanali:t1', 10_000);
		store.commitSidebarOrg(org, 'passive');
		await vi.advanceTimersByTimeAsync(2_500);

		org = markThreadVisited(store.readSidebarOrg(), 'kanali:t1', 12_500);
		store.commitSidebarOrg(org, 'passive');
		await vi.advanceTimersByTimeAsync(5_000);

		// A passive 304 poll during the 30s debounce window must NOT flush early.
		await store.syncWorkspaceState({ force: true });
		expect(server.putSpy).toHaveBeenCalledTimes(1);

		// After the 30s passive window expires, exactly ONE coalesced PUT fires.
		await vi.advanceTimersByTimeAsync(25_000);
		expect(server.putSpy).toHaveBeenCalledTimes(2);
		expect(server.snapshot().state?.visited_at['kanali:t1']).toBe(12_500);

		// A structural edit (creating a group) still flushes promptly (~400ms), preempting any passive timer.
		org = markThreadVisited(store.readSidebarOrg(), 'kanali:t1', 50_000);
		store.commitSidebarOrg(org, 'passive');
		const created = createGroup(store.readSidebarOrg(), 'Urgent', []);
		store.commitSidebarOrg(created.state, 'structural');
		await vi.advanceTimersByTimeAsync(450);

		expect(server.putSpy).toHaveBeenCalledTimes(3);
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Core', 'Urgent']);

		store.dispose();
	});

	it('does not overwrite a newly created group when an in-flight GET resolves with an older revision', async () => {
		const server = createMockServer();

		// Seed rev 1 with one group.
		const initial = createGroup(loadSidebarOrgState(), 'Alpha', []);
		saveSidebarOrgState(initial.state);
		const store = new WorkspaceStore();
		await store.syncWorkspaceState({ force: true });
		expect(server.snapshot().revision).toBe(1);

		// Intercept the next GET so it hangs and returns stale rev 1 after a local PUT advances to rev 2.
		let resolveStaleGet!: (v: Awaited<ReturnType<typeof api.getWorkspaceState>>) => void;
		server.getSpy.mockImplementationOnce(
			() =>
				new Promise((resolve) => {
					resolveStaleGet = resolve;
				})
		);

		const stalePull = store.syncWorkspaceState({ force: true });
		// While GET is in flight, user creates group "Beta" and PUT commits rev 2.
		const withBeta = createGroup(store.readSidebarOrg(), 'Beta', []);
		store.commitSidebarOrg(withBeta.state, 'structural');
		await vi.advanceTimersByTimeAsync(450);
		expect(server.snapshot().revision).toBe(2);
		expect(server.snapshot().state?.groups.map((g) => g.name)).toEqual(['Alpha', 'Beta']);

		// Now the stale GET resolves with rev 1 (missing "Beta").
		resolveStaleGet({
			status: 'ok',
			etag: '"ws-rev-1"',
			envelope: {
				user_id: 'user-canonical',
				revision: 1,
				updated_at: '2026-12-16T01:00:00Z',
				state: {
					...normalizeSyncedWorkspaceState(server.snapshot().state),
					groups: [normalizeSyncedWorkspaceState(server.snapshot().state).groups[0]]
				}
			}
		});
		await stalePull;

		expect(loadSidebarOrgState().groups.map((g) => g.name)).toEqual(['Alpha', 'Beta']);
		const storedMeta = JSON.parse(localStorage.getItem(WORKSPACE_SYNC_META_KEY) ?? '{}') as {
			revision?: number;
		};
		expect(storedMeta.revision).toBe(2);

		store.dispose();
	});

	it('repairs legacy cross-tab StorageEvent clobbers and cancels redundant push timers when a sibling tab flushes', async () => {
		const server = createMockServer();
		vi.spyOn(api, 'getHealth').mockResolvedValue({
			ok: true,
			mode: 'hosted',
			local_machine: '',
			preview_origin: ''
		});
		vi.spyOn(api, 'getFleet').mockResolvedValue({
			machines: [],
			pending_approvals: [],
			needs_you_count: 0,
			active_count: 0
		});

		const initial = createGroup(loadSidebarOrgState(), 'Alpha', ['kanali:t1']);
		saveSidebarOrgState(initial.state);

		const store = new WorkspaceStore();
		await store.init();
		expect(server.snapshot().revision).toBe(1);

		const withBeta = createGroup(store.readSidebarOrg(), 'Beta', []);
		store.commitSidebarOrg(withBeta.state, 'structural');
		await vi.advanceTimersByTimeAsync(450);
		expect(server.snapshot().revision).toBe(2);
		const revBeforeLegacy = readSidebarOrgWriterRev();

		// Dispatch a real StorageEvent simulating an unrefreshed pre-sync window overwriting localStorage.
		const legacyRaw = JSON.stringify({
			version: 1,
			sortMode: 'updated_at',
			showWorkingShelf: false,
			groups: initial.state.groups,
			visitedAt: { 'kanali:t1': 777_777 },
			workingSince: {},
			completedUnseenAt: {}
		});
		localStorage.setItem(SIDEBAR_ORG_STORAGE_KEY, legacyRaw);
		window.dispatchEvent(
			new StorageEvent('storage', {
				key: SIDEBAR_ORG_STORAGE_KEY,
				newValue: legacyRaw
			})
		);

		// #handleCrossTabStorage immediately repaired localStorage with bumped _writerRev and kept "Beta".
		expect(loadSidebarOrgState().groups.map((g) => g.name)).toEqual(['Alpha', 'Beta']);
		expect(loadSidebarOrgState().visitedAt['kanali:t1']).toBe(777_777);
		expect(readSidebarOrgWriterRev()).toBeGreaterThan(revBeforeLegacy);

		// Now schedule a passive push in this tab, then simulate a sibling tab already flushing rev 3.
		const visited = markThreadVisited(store.readSidebarOrg(), 'kanali:t1', 888_888);
		store.commitSidebarOrg(visited, 'passive');
		const putsBeforeSibling = server.putSpy.mock.calls.length;
		const siblingMeta = JSON.stringify({
			version: 1,
			userId: 'user-canonical',
			revision: 3,
			etag: '"ws-rev-3"',
			syncedAt: new Date().toISOString(),
			dirty: false,
			baseState: server.snapshot().state
		});
		localStorage.setItem(WORKSPACE_SYNC_META_KEY, siblingMeta);
		window.dispatchEvent(
			new StorageEvent('storage', {
				key: WORKSPACE_SYNC_META_KEY,
				newValue: siblingMeta
			})
		);

		// Advancing past the 30s passive window must NOT fire a duplicate PUT.
		await vi.advanceTimersByTimeAsync(35_000);
		expect(server.putSpy.mock.calls.length).toBe(putsBeforeSibling);

		store.dispose();
	});
});
