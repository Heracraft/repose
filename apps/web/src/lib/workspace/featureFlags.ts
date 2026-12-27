export const WORKSPACE_FEATURE_FLAG_PREFIX = 'repose:ws:flag:';

export const DEFAULT_FEATURE_FLAGS = Object.freeze({
	nestedThreadSplit: true
});

export type WorkspaceFeatureFlag = keyof typeof DEFAULT_FEATURE_FLAGS;

function hasLocalStorage(): boolean {
	return typeof localStorage !== 'undefined';
}

export function isWorkspaceFeatureEnabled(flag: WorkspaceFeatureFlag): boolean {
	if (!hasLocalStorage()) return DEFAULT_FEATURE_FLAGS[flag];
	try {
		const raw = localStorage.getItem(`${WORKSPACE_FEATURE_FLAG_PREFIX}${flag}`);
		if (raw !== null) {
			const normalized = raw.trim().toLowerCase();
			if (normalized === '1' || normalized === 'true') return true;
			if (normalized === '0' || normalized === 'false') return false;
		}
	} catch {
		// Ignore storage access errors (SSR / privacy mode / restricted contexts).
	}
	return DEFAULT_FEATURE_FLAGS[flag];
}

export function setWorkspaceFeatureOverride(
	flag: WorkspaceFeatureFlag,
	value: boolean | null
): void {
	if (!hasLocalStorage()) return;
	try {
		const key = `${WORKSPACE_FEATURE_FLAG_PREFIX}${flag}`;
		if (value === null) {
			localStorage.removeItem(key);
		} else {
			localStorage.setItem(key, value ? 'true' : 'false');
		}
	} catch {
		// Ignore storage access errors.
	}
}
