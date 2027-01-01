import { describe, expect, it } from 'vitest';
import {
	applySyncedStateToSidebarOrg,
	buildSyncedWorkspaceState,
	defaultSyncedWorkspaceState,
	defaultWorkspaceSyncMeta,
	hasNonDefaultWorkspaceState,
	loadWorkspaceSyncMeta,
	mergeFirstSyncState,
	mergeWorkspaceSyncMeta,
	normalizeSyncedWorkspaceState,
	reconcileRemoteWorkspaceState,
	saveWorkspaceSyncMeta,
	syncedStatesEqual,
	threeWayMergeWorkspaceState,
	WORKSPACE_SYNC_META_KEY,
	type SyncedThreadGroup,
	type SyncedWorkspaceState
} from './workspaceStateSync';
import { defaultSidebarOrgState } from './sidebarOrg';

function makeGroup(
	id: string,
	name: string,
	threadKeys: string[] = [],
	opts?: Partial<SyncedThreadGroup>
): SyncedThreadGroup {
	return {
		id,
		name,
		pinned: false,
		collapsed: false,
		thread_keys: threadKeys,
		created_at: '2026-12-15T10:00:00.000Z',
		updated_at: '2026-12-15T10:00:00.000Z',
		...opts
	};
}

function makeMemoryStorage(): Storage {
	const map = new Map<string, string>();
	return {
		get length() {
			return map.size;
		},
		clear() {
			map.clear();
		},
		getItem(key: string) {
			return map.has(key) ? (map.get(key) ?? null) : null;
		},
		key(index: number) {
			return Array.from(map.keys())[index] ?? null;
		},
		removeItem(key: string) {
			map.delete(key);
		},
		setItem(key: string, value: string) {
			map.set(key, value);
		}
	};
}

describe('workspaceStateSync', () => {
	it('bootstraps canonical browser state when server is uninitialized (rev 0)', () => {
		const local: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			sort_mode: 'created_at',
			groups: [makeGroup('grp-1', 'Core', ['m1:t1', 'm2:t2'], { pinned: true })],
			collapsed_machines: { m3: true },
			always_expand_thinking: true,
			chat_font_size: 16
		};
		const res = reconcileRemoteWorkspaceState(
			local,
			defaultWorkspaceSyncMeta(),
			{ user_id: 'user-a', revision: 0, updated_at: null, state: null },
			'"ws-rev-0"'
		);

		expect(res.needsPush).toBe(true);
		expect(res.changedLocal).toBe(false);
		expect(res.baseRevision).toBe(0);
		expect(res.nextMeta.userId).toBe('user-a');
		expect(res.nextMeta.dirty).toBe(true);
		expect(res.state.groups).toHaveLength(1);
		expect(res.state.groups[0].name).toBe('Core');
	});

	it('does NOT seed empty default state from a fresh device (e.g. phone opening first)', () => {
		const local = defaultSyncedWorkspaceState();
		const res = reconcileRemoteWorkspaceState(
			local,
			defaultWorkspaceSyncMeta(),
			{ user_id: 'user-a', revision: 0, updated_at: null, state: null },
			'"ws-rev-0"'
		);

		expect(hasNonDefaultWorkspaceState(local)).toBe(false);
		expect(res.needsPush).toBe(false);
		expect(res.changedLocal).toBe(false);
		expect(res.nextMeta.revision).toBe(0);
		expect(res.nextMeta.dirty).toBe(false);
	});

	it('preserves canonical desktop groups on first sync even if phone bumped rev 1 first', () => {
		const phoneServerState: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [],
			visited_at: { 'm1:t1': 5000 }
		};
		const desktopLocalState: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			groups: [
				makeGroup('grp-front', 'Frontend', ['m1:t1', 'm1:t2'], { pinned: true }),
				makeGroup('grp-ops', 'Ops', ['m2:t9'])
			],
			visited_at: { 'm1:t1': 2000, 'm2:t9': 3000 }
		};

		const res = reconcileRemoteWorkspaceState(
			desktopLocalState,
			defaultWorkspaceSyncMeta(), // never synced before (revision: 0)
			{
				user_id: 'user-a',
				revision: 1,
				updated_at: '2026-12-15T21:00:00Z',
				state: phoneServerState
			},
			'"ws-rev-1"'
		);

		expect(res.needsPush).toBe(true);
		expect(res.baseRevision).toBe(1);
		expect(res.state.groups.map((g) => g.id)).toEqual(['grp-front', 'grp-ops']);
		expect(res.state.rail_group_mode).toBe('groups');
		expect(res.state.visited_at['m1:t1']).toBe(5000);
		expect(res.state.visited_at['m2:t9']).toBe(3000);
	});

	it('fresh phone adopts canonical server state cleanly with no push', () => {
		const canonical: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			groups: [makeGroup('grp-1', 'Mobile & Web', ['m1:t1'])],
			always_expand_thinking: true,
			default_model: {
				global: { agent: 'claude', model: 'claude-sonnet-4-6', effort: 'high' },
				by_machine: { m1: { agent: 'codex', model: 'gpt-5.3-codex', effort: 'medium' } }
			}
		};

		const res = reconcileRemoteWorkspaceState(
			defaultSyncedWorkspaceState(),
			defaultWorkspaceSyncMeta(),
			{
				user_id: 'user-a',
				revision: 1,
				updated_at: '2026-12-15T21:10:00Z',
				state: canonical
			},
			'"ws-rev-1"'
		);

		expect(res.changedLocal).toBe(true);
		expect(res.needsPush).toBe(false);
		expect(res.nextMeta.revision).toBe(1);
		expect(res.nextMeta.dirty).toBe(false);
		expect(syncedStatesEqual(res.state, canonical)).toBe(true);
	});

	it('does not leak groups across accounts when user_id changes in the same browser', () => {
		const userALocal: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [makeGroup('grp-a', 'User A Secret Group', ['m1:t1'])]
		};
		const meta = {
			...defaultWorkspaceSyncMeta(),
			userId: 'user-a',
			revision: 3,
			dirty: true,
			baseState: userALocal
		};
		const userBServer: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [makeGroup('grp-b', 'User B Group', ['m9:t9'])]
		};

		const res = reconcileRemoteWorkspaceState(
			userALocal,
			meta,
			{
				user_id: 'user-b',
				revision: 2,
				updated_at: '2026-12-15T21:20:00Z',
				state: userBServer
			},
			'"ws-rev-2"'
		);

		expect(res.needsPush).toBe(false);
		expect(res.changedLocal).toBe(true);
		expect(res.nextMeta.userId).toBe('user-b');
		expect(res.state.groups.map((g) => g.id)).toEqual(['grp-b']);
	});

	it('three-way merge honors remote group deletion without zombie resurrection while keeping local edits', () => {
		const base: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [
				makeGroup('grp-del', 'To Delete', ['m1:t1']),
				makeGroup('grp-keep', 'Keep', ['m1:t2'])
			]
		};
		// Phone deletes grp-del and creates grp-phone.
		const server: SyncedWorkspaceState = {
			...base,
			groups: [
				makeGroup('grp-phone', 'From Phone', ['m2:t5'], { updated_at: '2026-12-15T11:00:00.000Z' }),
				makeGroup('grp-keep', 'Keep', ['m1:t2'])
			]
		};
		// Desktop renames grp-keep and creates grp-desk while stale.
		const local: SyncedWorkspaceState = {
			...base,
			groups: [
				makeGroup('grp-desk', 'From Desktop', ['m3:t6'], { updated_at: '2026-12-15T11:05:00.000Z' }),
				makeGroup('grp-del', 'To Delete', ['m1:t1']),
				makeGroup('grp-keep', 'Keep Renamed', ['m1:t2'], { updated_at: '2026-12-15T11:02:00.000Z' })
			]
		};

		const merged = threeWayMergeWorkspaceState(base, local, server);

		expect(merged.groups.find((g) => g.id === 'grp-del')).toBeUndefined();
		expect(merged.groups.find((g) => g.id === 'grp-phone')?.thread_keys).toEqual(['m2:t5']);
		expect(merged.groups.find((g) => g.id === 'grp-desk')?.thread_keys).toEqual(['m3:t6']);
		expect(merged.groups.find((g) => g.id === 'grp-keep')?.name).toBe('Keep Renamed');
	});

	it('three-way merge honors thread move exclusively and clears unseen completions once visited on any device', () => {
		const base: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [
				makeGroup('grp-a', 'Group A', ['m1:t1', 'm1:t2']),
				makeGroup('grp-b', 'Group B', ['m1:t3'])
			],
			visited_at: { 'm1:t1': 1000 },
			completed_unseen_at: { 'm1:t1': 2000 }
		};
		// Phone visits m1:t1 (clearing unseen badge) and adds m1:t4 to Group B.
		const server: SyncedWorkspaceState = {
			...base,
			groups: [
				makeGroup('grp-a', 'Group A', ['m1:t1', 'm1:t2']),
				makeGroup('grp-b', 'Group B', ['m1:t3', 'm1:t4'], {
					updated_at: '2026-12-15T12:00:00.000Z'
				})
			],
			visited_at: { 'm1:t1': 3000 },
			completed_unseen_at: {}
		};
		// Desktop moves m1:t2 from Group A into Group B.
		const local: SyncedWorkspaceState = {
			...base,
			groups: [
				makeGroup('grp-a', 'Group A', ['m1:t1'], { updated_at: '2026-12-15T12:01:00.000Z' }),
				makeGroup('grp-b', 'Group B', ['m1:t3', 'm1:t2'], {
					updated_at: '2026-12-15T12:01:00.000Z'
				})
			],
			visited_at: { 'm1:t1': 1000 },
			completed_unseen_at: { 'm1:t1': 2000 }
		};

		const merged = threeWayMergeWorkspaceState(base, local, server);

		expect(merged.groups.find((g) => g.id === 'grp-a')?.thread_keys).toEqual(['m1:t1']);
		expect(merged.groups.find((g) => g.id === 'grp-b')?.thread_keys).toEqual([
			'm1:t3',
			'm1:t4',
			'm1:t2'
		]);
		expect(merged.visited_at['m1:t1']).toBe(3000);
		expect(merged.completed_unseen_at['m1:t1']).toBeUndefined();
	});

	it('preserves local workingSince when applying synced state to SidebarOrgState', () => {
		const org = buildSyncedWorkspaceState({
			org: {
				...defaultSidebarOrgState(),
				sortMode: 'created_at',
				visitedAt: { 'm1:t1': 1234 },
				workingSince: { 'm1:t2': 9999 }
			},
			railGroupMode: 'groups',
			collapsedMachines: { m1: true },
			alwaysExpandThinking: false,
			chatFontSize: 14,
			defaultModel: { byMachine: {} }
		});
		const applied = applySyncedStateToSidebarOrg(org, { 'm1:t2': 9999 });
		expect(applied.sortMode).toBe('created_at');
		expect(applied.workingSince).toEqual({ 'm1:t2': 9999 });
	});

	it('persists and reloads WorkspaceSyncMeta safely and tolerates corrupt storage', () => {
		const storage = makeMemoryStorage();
		const state = normalizeSyncedWorkspaceState({
			rail_group_mode: 'groups',
			groups: [makeGroup('g1', 'Focus', ['m1:t1'])]
		});
		saveWorkspaceSyncMeta(
			{
				version: 1,
				userId: 'u1',
				revision: 4,
				etag: '"ws-rev-4"',
				syncedAt: '2026-12-15T22:00:00Z',
				dirty: false,
				baseState: state
			},
			storage
		);

		const loaded = loadWorkspaceSyncMeta(storage);
		expect(loaded.userId).toBe('u1');
		expect(loaded.revision).toBe(4);
		expect(loaded.etag).toBe('"ws-rev-4"');
		expect(loaded.baseState?.groups[0].id).toBe('g1');

		storage.setItem(WORKSPACE_SYNC_META_KEY, '{not-json');
		expect(loadWorkspaceSyncMeta(storage)).toEqual(defaultWorkspaceSyncMeta());
	});

	it('mergeFirstSyncState unions groups from both devices and deduplicates contested threads', () => {
		const local = normalizeSyncedWorkspaceState({
			groups: [
				makeGroup('g-local', 'Local Group', ['m1:t1', 'm1:t2'], {
					updated_at: '2026-12-15T15:00:00.000Z'
				})
			]
		});
		const server = normalizeSyncedWorkspaceState({
			groups: [
				makeGroup('g-server', 'Server Group', ['m1:t2', 'm1:t3'], {
					updated_at: '2026-12-15T14:00:00.000Z'
				})
			]
		});
		const merged = mergeFirstSyncState(local, server);
		expect(merged.groups.map((g) => g.id)).toEqual(['g-server', 'g-local']);
		// g-local has newer updated_at so it owns contested m1:t2.
		expect(merged.groups.find((g) => g.id === 'g-local')?.thread_keys).toEqual(['m1:t1', 'm1:t2']);
		expect(merged.groups.find((g) => g.id === 'g-server')?.thread_keys).toEqual(['m1:t3']);
	});

	it('treats group reordering as unequal so manual reorder triggers a sync push', () => {
		const a: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [makeGroup('grp-1', 'Alpha'), makeGroup('grp-2', 'Beta')]
		};
		const b: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [makeGroup('grp-2', 'Beta'), makeGroup('grp-1', 'Alpha')]
		};
		expect(syncedStatesEqual(a, b)).toBe(false);

		const res = reconcileRemoteWorkspaceState(
			b,
			{ ...defaultWorkspaceSyncMeta(), userId: 'u1', revision: 2, dirty: false, baseState: a },
			{ user_id: 'u1', revision: 2, updated_at: '2026-12-15T12:00:00Z', state: a }
		);
		expect(res.needsPush).toBe(true);
		expect(res.nextMeta.dirty).toBe(true);
		expect(res.state.groups.map((g) => g.id)).toEqual(['grp-2', 'grp-1']);
	});

	it('three-way merge preserves local manual group reorder when server did not reorder and appends new groups', () => {
		const base: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			groups: [
				makeGroup('grp-a', 'Alpha', ['m1:t1']),
				makeGroup('grp-b', 'Beta', ['m1:t2']),
				makeGroup('grp-c', 'Gamma', ['m1:t3'])
			]
		};
		// Server renames Beta and creates Delta at the end without reordering Alpha/Beta/Gamma.
		const server: SyncedWorkspaceState = {
			...base,
			groups: [
				makeGroup('grp-a', 'Alpha', ['m1:t1']),
				makeGroup('grp-b', 'Beta Server', ['m1:t2'], { updated_at: '2026-12-15T11:00:00.000Z' }),
				makeGroup('grp-c', 'Gamma', ['m1:t3']),
				makeGroup('grp-d', 'Delta', ['m1:t4'], {
					created_at: '2026-12-15T11:05:00.000Z',
					updated_at: '2026-12-15T11:05:00.000Z'
				})
			]
		};
		// Local manually reorders Gamma before Alpha.
		const local: SyncedWorkspaceState = {
			...base,
			groups: [
				makeGroup('grp-c', 'Gamma', ['m1:t3']),
				makeGroup('grp-a', 'Alpha', ['m1:t1']),
				makeGroup('grp-b', 'Beta', ['m1:t2'])
			]
		};

		const merged = threeWayMergeWorkspaceState(base, local, server);
		expect(merged.groups.map((g) => g.id)).toEqual(['grp-c', 'grp-a', 'grp-b', 'grp-d']);
		expect(merged.groups.find((g) => g.id === 'grp-b')?.name).toBe('Beta Server');

		// When neither side reorders, newly created local groups append at the end (matching creation order).
		const localNewOnly: SyncedWorkspaceState = {
			...base,
			groups: [
				...base.groups,
				makeGroup('grp-e', 'Echo', ['m1:t5'], {
					created_at: '2026-12-15T11:10:00.000Z',
					updated_at: '2026-12-15T11:10:00.000Z'
				})
			]
		};
		const mergedAppend = threeWayMergeWorkspaceState(base, localNewOnly, server);
		expect(mergedAppend.groups.map((g) => g.id)).toEqual([
			'grp-a',
			'grp-b',
			'grp-c',
			'grp-d',
			'grp-e'
		]);
	});

	it('ignores stale GET responses with remoteRev < meta.revision instead of overwriting newer local state', () => {
		const newerLocal: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			groups: [
				makeGroup('grp-1', 'Existing', ['m1:t1']),
				makeGroup('grp-2', 'Newly Created', [])
			]
		};
		const olderServer: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			groups: [makeGroup('grp-1', 'Existing', ['m1:t1'])]
		};
		const meta = {
			...defaultWorkspaceSyncMeta(),
			userId: 'user-a',
			revision: 6,
			etag: '"ws-rev-6"',
			dirty: false,
			baseState: newerLocal
		};

		const res = reconcileRemoteWorkspaceState(
			newerLocal,
			meta,
			{
				user_id: 'user-a',
				revision: 5,
				updated_at: '2026-12-16T01:00:00Z',
				state: olderServer
			},
			'"ws-rev-5"'
		);

		expect(res.changedLocal).toBe(false);
		expect(res.needsPush).toBe(false);
		expect(res.nextMeta.revision).toBe(6);
		expect(res.nextMeta.etag).toBe('"ws-rev-6"');
		expect(res.state.groups.map((g) => g.id)).toEqual(['grp-1', 'grp-2']);
	});

	it('preserves local groups via union merge when dirty and baseState is absent', () => {
		const local: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			groups: [makeGroup('grp-local', 'Created Offline', ['m1:t1'])]
		};
		const server: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			rail_group_mode: 'groups',
			groups: [makeGroup('grp-remote', 'From Phone', ['m2:t2'])]
		};
		const meta = {
			...defaultWorkspaceSyncMeta(),
			userId: 'user-a',
			revision: 3,
			dirty: true
		};

		const res = reconcileRemoteWorkspaceState(
			local,
			meta,
			{
				user_id: 'user-a',
				revision: 4,
				updated_at: '2026-12-16T01:05:00Z',
				state: server
			},
			'"ws-rev-4"'
		);

		expect(res.needsPush).toBe(true);
		expect(res.nextMeta.revision).toBe(4);
		expect(res.state.groups.map((g) => g.id)).toEqual(['grp-remote', 'grp-local']);
	});

	it('mergeWorkspaceSyncMeta preserves higher revision and dirty flag across tabs', () => {
		const baseA = defaultSyncedWorkspaceState();
		const mergedHigher = mergeWorkspaceSyncMeta(
			{ version: 1, userId: 'u1', revision: 4, etag: '"ws-rev-4"', dirty: false, baseState: baseA },
			{ version: 1, userId: 'u1', revision: 5, etag: '"ws-rev-5"', dirty: false, baseState: baseA }
		);
		expect(mergedHigher.revision).toBe(5);
		expect(mergedHigher.dirty).toBe(false);

		const mergedSameRevDirty = mergeWorkspaceSyncMeta(
			{ version: 1, userId: 'u1', revision: 5, etag: '"ws-rev-5"', dirty: false, baseState: baseA },
			{ version: 1, userId: 'u1', revision: 5, etag: '"ws-rev-5"', dirty: true, baseState: baseA }
		);
		expect(mergedSameRevDirty.revision).toBe(5);
		expect(mergedSameRevDirty.dirty).toBe(true);

		const mergedNoDowngrade = mergeWorkspaceSyncMeta(
			{ version: 1, userId: 'u1', revision: 6, etag: '"ws-rev-6"', dirty: false, baseState: baseA },
			{ version: 1, userId: 'u1', revision: 5, etag: '"ws-rev-5"', dirty: true, baseState: baseA }
		);
		expect(mergedNoDowngrade.revision).toBe(6);
	});

	it('normalizes goal_ui with deterministic key order, 200-entry cap, and backwards compatibility', () => {
		// Legacy payloads without goal_ui remain valid and default.
		const legacy = normalizeSyncedWorkspaceState({ version: 1 });
		expect(legacy.goal_ui).toBeUndefined();
		expect(hasNonDefaultWorkspaceState(legacy)).toBe(false);

		// Non-default goal_ui marks state as non-default.
		const withBeside = normalizeSyncedWorkspaceState({
			version: 1,
			goal_ui: { beside_collapsed: true, by_goal: {} }
		});
		expect(withBeside.goal_ui).toEqual({ beside_collapsed: true, by_goal: {} });
		expect(hasNonDefaultWorkspaceState(withBeside)).toBe(true);

		// 205 entries cap to 200 highest updated_at entries with sorted keys.
		const many: Record<string, { view: 'page' | 'log'; words_open?: boolean; updated_at: number }> = {};
		for (let i = 0; i < 205; i += 1) {
			many[`m1:goal-${String(i).padStart(3, '0')}`] = {
				view: i % 2 === 0 ? 'log' : 'page',
				words_open: i % 3 === 0,
				updated_at: 1000 + i
			};
		}
		const normalized = normalizeSyncedWorkspaceState({
			version: 1,
			goal_ui: { by_goal: many }
		});
		const keys = Object.keys(normalized.goal_ui?.by_goal ?? {});
		expect(keys).toHaveLength(200);
		expect(keys[0]).toBe('m1:goal-005');
		expect(keys[199]).toBe('m1:goal-204');
		expect(normalized.goal_ui?.by_goal['m1:goal-000']).toBeUndefined();
		expect(normalized.goal_ui?.by_goal['m1:goal-004']).toBeUndefined();
		expect(normalized.goal_ui?.by_goal['m1:goal-204']?.updated_at).toBe(1204);
	});

	it('merges goal_ui cleanly across mergeFirstSyncState and threeWayMergeWorkspaceState', () => {
		const firstLocal: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			goal_ui: {
				beside_collapsed: true,
				by_goal: {
					'm1:g1': { view: 'log', words_open: true, updated_at: 500 },
					'm1:g2': { view: 'page', decision_filter: 'you', updated_at: 200 }
				}
			}
		};
		const firstServer: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			goal_ui: {
				by_goal: {
					'm1:g1': { view: 'page', updated_at: 300 },
					'm1:g2': { view: 'log', done_fold_open: true, updated_at: 800 },
					'm1:g3': { view: 'log', fold_open: true, updated_at: 400 }
				}
			}
		};
		const firstMerged = mergeFirstSyncState(firstLocal, firstServer);
		expect(firstMerged.goal_ui?.beside_collapsed).toBe(true);
		expect(firstMerged.goal_ui?.by_goal['m1:g1']).toEqual({
			view: 'log',
			words_open: true,
			updated_at: 500
		});
		expect(firstMerged.goal_ui?.by_goal['m1:g2']).toEqual({
			view: 'log',
			done_fold_open: true,
			updated_at: 800
		});
		expect(firstMerged.goal_ui?.by_goal['m1:g3']).toEqual({
			view: 'log',
			fold_open: true,
			updated_at: 400
		});

		// 3-way merge: pickScalar on beside_collapsed + per-goal LWW on by_goal.
		const base: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			goal_ui: {
				beside_collapsed: true,
				by_goal: {
					'm1:g1': { view: 'page', updated_at: 100 },
					'm1:g2': { view: 'page', updated_at: 100 }
				}
			}
		};
		const local: SyncedWorkspaceState = {
			...base,
			goal_ui: {
				// Local uncollapsed beside panel while server kept it collapsed.
				by_goal: {
					'm1:g1': { view: 'log', words_open: true, updated_at: 300 },
					'm1:g2': { view: 'page', decision_filter: 'agent', updated_at: 150 },
					'm1:g-local': { view: 'log', updated_at: 250 }
				}
			}
		};
		const server: SyncedWorkspaceState = {
			...base,
			goal_ui: {
				beside_collapsed: true,
				by_goal: {
					'm1:g1': { view: 'page', done_fold_open: true, updated_at: 200 },
					'm1:g2': { view: 'log', updated_at: 400 },
					'm1:g-remote': { view: 'page', fold_open: true, updated_at: 350 }
				}
			}
		};

		const merged = threeWayMergeWorkspaceState(base, local, server);
		// Local changed beside_collapsed true -> false, server didn't -> false wins.
		expect(merged.goal_ui?.beside_collapsed).toBeUndefined();
		// g1: local updated_at 300 > server 200 -> local wins.
		expect(merged.goal_ui?.by_goal['m1:g1']).toEqual({
			view: 'log',
			words_open: true,
			updated_at: 300
		});
		// g2: server updated_at 400 > local 150 -> server wins.
		expect(merged.goal_ui?.by_goal['m1:g2']).toEqual({
			view: 'log',
			updated_at: 400
		});
		// Newly added entries from both devices survive.
		expect(merged.goal_ui?.by_goal['m1:g-local']?.view).toBe('log');
		expect(merged.goal_ui?.by_goal['m1:g-remote']?.fold_open).toBe(true);
	});

	it('normalizes and three-way merges shortcuts preferences across devices', () => {
		const base: SyncedWorkspaceState = {
			...defaultSyncedWorkspaceState(),
			shortcuts: {
				preset: 'claude',
				updated_at: 100
			}
		};
		const local: SyncedWorkspaceState = {
			...base,
			shortcuts: {
				preset: 't3code',
				default_follow_up: 'queue',
				overrides: { terminal: ['⌘G'] },
				updated_at: 250
			}
		};
		const server: SyncedWorkspaceState = {
			...base,
			shortcuts: {
				preset: 'orca',
				updated_at: 200
			}
		};

		const merged = threeWayMergeWorkspaceState(base, local, server);
		expect(merged.shortcuts?.preset).toBe('t3code');
		expect(merged.shortcuts?.default_follow_up).toBe('queue');
		expect(merged.shortcuts?.overrides).toEqual({ terminal: ['⌘G'] });

		const firstMerged = mergeFirstSyncState(local, server);
		expect(firstMerged.shortcuts?.preset).toBe('t3code');
	});
});
