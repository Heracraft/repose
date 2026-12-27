import { beforeEach, describe, expect, it } from 'vitest';
import { goalUiKey, goalUiState } from './goalUiState.svelte';

describe('goalUiState', () => {
	beforeEach(() => {
		goalUiState.reset();
	});

	it('builds canonical machine:lead keys and returns clean defaults', () => {
		expect(goalUiKey('m1', 'lead-1')).toBe('m1:lead-1');
		expect(goalUiState.getView('m1', 'lead-1')).toBeUndefined();
		expect(goalUiState.get('m1', 'lead-1')).toEqual({
			view: 'page',
			openStepIds: [],
			doneFoldOpen: false,
			wordsOpen: false,
			decisionPages: 0,
			decisionFilter: 'all',
			updatedAt: 0
		});
		expect(goalUiState.getScrollTop('m1', 'lead-1')).toBe(0);
		expect(goalUiState.besideCollapsed).toBe(false);
		expect(goalUiState.getGoalFoldOpen('grp-1')).toBe(false);
	});

	it('persists view mode and userPinnedView per goal independently', () => {
		goalUiState.setView('m1', 'g1', 'log', { userPinned: true });
		goalUiState.setView('m1', 'g2', 'page', { userPinned: false });

		expect(goalUiState.getView('m1', 'g1')).toBe('log');
		expect(goalUiState.get('m1', 'g1').userPinnedView).toBe(true);
		expect(goalUiState.getView('m1', 'g2')).toBe('page');
		expect(goalUiState.get('m1', 'g2').userPinnedView).toBe(false);
		expect(goalUiState.getView('m2', 'g1')).toBeUndefined();

		// Survives simulated page reload from localStorage.
		goalUiState.hydrate();
		expect(goalUiState.getView('m1', 'g1')).toBe('log');
		expect(goalUiState.get('m1', 'g1').userPinnedView).toBe(true);
		expect(goalUiState.getView('m1', 'g2')).toBe('page');
	});

	it('keeps getView undefined when only non-view prefs change', () => {
		goalUiState.toggleStep('m1', 'g1', 's1');
		expect(goalUiState.getView('m1', 'g1')).toBeUndefined();
		expect(goalUiState.get('m1', 'g1').openStepIds).toEqual(['s1']);

		goalUiState.toggleStep('m1', 'g1', 's1');
		expect(goalUiState.get('m1', 'g1').openStepIds).toEqual([]);
	});

	it('persists step folds, brief open, decision filter/paging, and dismissed reply', () => {
		goalUiState.toggleStep('m1', 'g1', 'step-a');
		goalUiState.toggleStep('m1', 'g1', 'step-b');
		goalUiState.setDoneFoldOpen('m1', 'g1', true);
		goalUiState.setWordsOpen('m1', 'g1', true);
		goalUiState.setDecisionPages('m1', 'g1', 2);
		goalUiState.setDecisionFilter('m1', 'g1', 'you');
		expect(goalUiState.get('m1', 'g1').decisionPages).toBe(0);
		goalUiState.setDecisionPages('m1', 'g1', 3);
		goalUiState.dismissExchange('m1', 'g1', 'turn-9');

		goalUiState.hydrate();
		expect(goalUiState.get('m1', 'g1')).toMatchObject({
			openStepIds: ['step-a', 'step-b'],
			doneFoldOpen: true,
			wordsOpen: true,
			decisionPages: 3,
			decisionFilter: 'you',
			dismissedExchangeTurnId: 'turn-9'
		});
	});

	it('tracks bounded in-memory scrollTop per goal without persisting across reload', () => {
		goalUiState.setScrollTop('m1', 'g1', 420);
		goalUiState.setScrollTop('m1', 'g2', 110);
		expect(goalUiState.getScrollTop('m1', 'g1')).toBe(420);
		expect(goalUiState.getScrollTop('m1', 'g2')).toBe(110);

		for (let i = 0; i < 210; i++) {
			goalUiState.setScrollTop('m1', `s-${i}`, i + 1);
		}
		expect(goalUiState.getScrollTop('m1', 'g1')).toBe(0);
		expect(goalUiState.getScrollTop('m1', 's-209')).toBe(210);
	});

	it('evicts oldest goal prefs past the 200-entry LRU cap', () => {
		for (let i = 0; i < 205; i++) {
			goalUiState.setView('m1', `g-${i}`, 'log', { userPinned: true });
		}
		expect(goalUiState.getView('m1', 'g-0')).toBeUndefined();
		expect(goalUiState.getView('m1', 'g-4')).toBeUndefined();
		expect(goalUiState.getView('m1', 'g-5')).toBe('log');
		expect(goalUiState.getView('m1', 'g-204')).toBe('log');

		// Touching g-5 moves it to MRU so pushing one more evicts g-6 instead.
		goalUiState.setWordsOpen('m1', 'g-5', true);
		goalUiState.setView('m1', 'g-205', 'page');
		expect(goalUiState.getView('m1', 'g-5')).toBe('log');
		expect(goalUiState.getView('m1', 'g-6')).toBeUndefined();
	});

	it('persists besideCollapsed and goalFolds across reload', () => {
		goalUiState.setBesideCollapsed(true);
		goalUiState.setGoalFoldOpen('grp-a', true);
		goalUiState.setGoalFoldOpen('grp-b', false);

		goalUiState.hydrate();
		expect(goalUiState.besideCollapsed).toBe(true);
		expect(goalUiState.getGoalFoldOpen('grp-a')).toBe(true);
		expect(goalUiState.getGoalFoldOpen('grp-b')).toBe(false);
	});

	it('recovers cleanly from corrupt localStorage payloads', () => {
		localStorage.setItem('repose.ws.goalUi.v1', '{not valid json');
		localStorage.setItem('repose.ws.goalFolds.v1', '12345');
		expect(() => goalUiState.hydrate()).not.toThrow();
		expect(goalUiState.getView('m1', 'g1')).toBeUndefined();
		expect(goalUiState.getGoalFoldOpen('grp-a')).toBe(false);
	});

	it('notifies subscribers and bumps updatedAt only on syncable preference changes', () => {
		let calls = 0;
		const unsub = goalUiState.subscribe(() => {
			calls += 1;
		});
		try {
			// Local-only mutations do not bump updatedAt or notify sync subscribers.
			goalUiState.toggleStep('m1', 'g1', 's1');
			goalUiState.setDecisionPages('m1', 'g1', 2);
			goalUiState.dismissExchange('m1', 'g1', 'turn-1');
			goalUiState.setScrollTop('m1', 'g1', 300);
			expect(calls).toBe(0);
			expect(goalUiState.get('m1', 'g1').updatedAt).toBe(0);

			goalUiState.setView('m1', 'g1', 'log', { userPinned: true });
			expect(calls).toBe(1);
			expect(goalUiState.get('m1', 'g1').updatedAt).toBeGreaterThan(0);

			goalUiState.setWordsOpen('m1', 'g1', true);
			goalUiState.setDoneFoldOpen('m1', 'g1', true);
			goalUiState.setDecisionFilter('m1', 'g1', 'you');
			goalUiState.setBesideCollapsed(true);
			goalUiState.setGoalFoldOpen('grp-1', true);
			expect(calls).toBe(6);

			// Re-setting identical values does not spam notifications.
			goalUiState.setWordsOpen('m1', 'g1', true);
			goalUiState.setBesideCollapsed(true);
			goalUiState.setGoalFoldOpen('grp-1', true);
			expect(calls).toBe(6);
		} finally {
			unsub();
		}
	});

	it('round-trips exportSynced/applySynced without clobbering local-only fields or newer local edits', () => {
		goalUiState.setView('m1', 'g1', 'log', { userPinned: true });
		goalUiState.setWordsOpen('m1', 'g1', true);
		goalUiState.setDoneFoldOpen('m1', 'g1', true);
		goalUiState.setDecisionFilter('m1', 'g1', 'agent');
		goalUiState.setBesideCollapsed(true);
		goalUiState.setGoalFoldOpen('grp-1', true);
		const exported = goalUiState.exportSynced();
		expect(exported.beside_collapsed).toBe(true);
		expect(exported.by_goal['m1:g1']).toMatchObject({
			view: 'log',
			words_open: true,
			done_fold_open: true,
			decision_filter: 'agent'
		});
		expect(exported.by_goal['grp-1']?.fold_open).toBe(true);

		// Simulate another device with local-only fields already populated.
		goalUiState.reset();
		goalUiState.toggleStep('m1', 'g1', 'step-local');
		goalUiState.setDecisionPages('m1', 'g1', 4);
		goalUiState.dismissExchange('m1', 'g1', 'turn-local');
		goalUiState.setScrollTop('m1', 'g1', 512);

		let notified = 0;
		const unsub = goalUiState.subscribe(() => {
			notified += 1;
		});
		try {
			expect(goalUiState.applySynced(exported)).toBe(true);
			expect(notified).toBe(0);
			// Re-applying identical remote state is a no-op.
			expect(goalUiState.applySynced(exported)).toBe(false);
		} finally {
			unsub();
		}

		expect(goalUiState.besideCollapsed).toBe(true);
		expect(goalUiState.getView('m1', 'g1')).toBe('log');
		expect(goalUiState.getGoalFoldOpen('grp-1')).toBe(true);
		expect(goalUiState.get('m1', 'g1')).toMatchObject({
			view: 'log',
			wordsOpen: true,
			doneFoldOpen: true,
			decisionFilter: 'agent',
			openStepIds: ['step-local'],
			decisionPages: 4,
			dismissedExchangeTurnId: 'turn-local'
		});
		expect(goalUiState.getScrollTop('m1', 'g1')).toBe(512);

		// Stale remote payload with older updated_at must not overwrite newer local entry.
		const changed = goalUiState.applySynced({
			beside_collapsed: true,
			by_goal: {
				'm1:g1': {
					view: 'page',
					updated_at: 1
				}
			}
		});
		expect(changed).toBe(false);
		expect(goalUiState.getView('m1', 'g1')).toBe('log');
	});
});
