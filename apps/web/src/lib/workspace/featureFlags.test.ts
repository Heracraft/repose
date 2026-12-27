import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	DEFAULT_FEATURE_FLAGS,
	WORKSPACE_FEATURE_FLAG_PREFIX,
	isWorkspaceFeatureEnabled,
	setWorkspaceFeatureOverride
} from './featureFlags';

describe('workspace featureFlags', () => {
	beforeEach(() => {
		localStorage.clear();
	});

	afterEach(() => {
		localStorage.clear();
		vi.restoreAllMocks();
	});

	it('defaults nestedThreadSplit to true and freezes defaults', () => {
		expect(DEFAULT_FEATURE_FLAGS.nestedThreadSplit).toBe(true);
		expect(Object.isFrozen(DEFAULT_FEATURE_FLAGS)).toBe(true);
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);
	});

	it('reads truthy and falsy overrides from localStorage', () => {
		const key = `${WORKSPACE_FEATURE_FLAG_PREFIX}nestedThreadSplit`;

		localStorage.setItem(key, '0');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(false);

		localStorage.setItem(key, 'false');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(false);

		localStorage.setItem(key, '1');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);

		localStorage.setItem(key, 'true');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);

		localStorage.setItem(key, ' FALSE ');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(false);

		// Unrecognized values fall back to DEFAULT_FEATURE_FLAGS.
		localStorage.setItem(key, 'maybe');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);
	});

	it('sets and clears overrides via setWorkspaceFeatureOverride', () => {
		const key = `${WORKSPACE_FEATURE_FLAG_PREFIX}nestedThreadSplit`;

		setWorkspaceFeatureOverride('nestedThreadSplit', false);
		expect(localStorage.getItem(key)).toBe('false');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(false);

		setWorkspaceFeatureOverride('nestedThreadSplit', true);
		expect(localStorage.getItem(key)).toBe('true');
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);

		setWorkspaceFeatureOverride('nestedThreadSplit', null);
		expect(localStorage.getItem(key)).toBeNull();
		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);
	});

	it('handles storage exceptions and missing localStorage safely', () => {
		const getSpy = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('SecurityError');
		});
		const setSpy = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('QuotaExceededError');
		});
		const removeSpy = vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
			throw new Error('SecurityError');
		});

		expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);
		expect(() => setWorkspaceFeatureOverride('nestedThreadSplit', false)).not.toThrow();
		expect(() => setWorkspaceFeatureOverride('nestedThreadSplit', null)).not.toThrow();

		getSpy.mockRestore();
		setSpy.mockRestore();
		removeSpy.mockRestore();

		const origStorage = globalThis.localStorage;
		Object.defineProperty(globalThis, 'localStorage', {
			value: undefined,
			configurable: true
		});
		try {
			expect(isWorkspaceFeatureEnabled('nestedThreadSplit')).toBe(true);
			expect(() => setWorkspaceFeatureOverride('nestedThreadSplit', false)).not.toThrow();
			expect(() => setWorkspaceFeatureOverride('nestedThreadSplit', null)).not.toThrow();
		} finally {
			Object.defineProperty(globalThis, 'localStorage', {
				value: origStorage,
				configurable: true
			});
		}
	});
});
