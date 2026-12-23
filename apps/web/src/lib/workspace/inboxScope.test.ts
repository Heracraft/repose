import { describe, expect, it } from 'vitest';
import { resolveInboxScope, threadsInScope } from './inboxScope';
import { makeThreadKey, type ThreadGroup } from './sidebarOrg';
import type { ThreadSummary } from './types';

function thread(id: string, machine = 'kanali', settled = false): ThreadSummary {
	return {
		id,
		machine,
		title: id,
		agent: 'claude',
		model: 'm',
		worktree: '/w',
		branch: 'main',
		access_mode: 'full',
		bucket: settled ? 'settled' : 'ready',
		status: 'idle',
		pinned: false,
		settled,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: '2026-12-14T06:00:00Z'
	};
}

function group(id: string, keys: string[]): ThreadGroup {
	return {
		id,
		name: id,
		pinned: false,
		collapsed: false,
		threadKeys: keys,
		createdAt: '2026-12-14T06:00:00Z',
		updatedAt: '2026-12-14T06:00:00Z'
	};
}

describe('phone inbox scope', () => {
	const threads = [thread('a'), thread('b'), thread('c', 'misc'), thread('d', 'kanali', true)];
	const groups = [group('g1', [makeThreadKey('kanali', 'a'), makeThreadKey('kanali', 'd')])];

	it('narrows the list to a group, a machine, or the threads in no group', () => {
		const ids = (list: ThreadSummary[]) => list.map((t) => t.id);
		expect(ids(threadsInScope({ kind: 'all' }, threads, groups))).toEqual(['a', 'b', 'c', 'd']);
		// A group keeps its done threads, so its Done shelf is the group's own.
		expect(ids(threadsInScope({ kind: 'group', id: 'g1' }, threads, groups))).toEqual(['a', 'd']);
		expect(ids(threadsInScope({ kind: 'machine', slug: 'misc' }, threads, groups))).toEqual(['c']);
		expect(ids(threadsInScope({ kind: 'ungrouped' }, threads, groups))).toEqual(['b', 'c']);
	});

	it('falls back to every thread when the saved group or machine is gone', () => {
		expect(resolveInboxScope({ kind: 'group', id: 'deleted' }, groups, ['kanali'])).toEqual({
			kind: 'all'
		});
		expect(resolveInboxScope({ kind: 'machine', slug: 'gone' }, groups, ['kanali'])).toEqual({
			kind: 'all'
		});
		expect(resolveInboxScope({ kind: 'group', id: 'g1' }, groups, ['kanali'])).toEqual({
			kind: 'group',
			id: 'g1'
		});
	});

	it('keeps a saved machine while the fleet has not loaded', () => {
		expect(resolveInboxScope({ kind: 'machine', slug: 'misc' }, groups, [])).toEqual({
			kind: 'machine',
			slug: 'misc'
		});
	});
});

describe('a goal’s group that has left the lists', () => {
	it('turns the inbox to every thread', () => {
		const groups = [group('g1', [makeThreadKey('kanali', 'lead')]), group('g2', [])];
		const scope = { kind: 'group' as const, id: 'g1' };
		expect(resolveInboxScope(scope, groups, ['kanali'], new Set(['g1']))).toEqual({ kind: 'all' });
		expect(resolveInboxScope(scope, groups, ['kanali'], new Set(['g2']))).toEqual(scope);
		expect(resolveInboxScope(scope, groups, ['kanali'])).toEqual(scope);
	});
});
