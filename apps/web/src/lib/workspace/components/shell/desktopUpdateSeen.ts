/**
 * The one rail notice the user has already opened the dialog for. One key,
 * one value: a newer notice replaces it, so it never grows.
 */
export const RAIL_SEEN_STORAGE_KEY = 'repose.desktop.updates.seen';

export function readRailSeenKey(): string | null {
	try {
		return localStorage.getItem(RAIL_SEEN_STORAGE_KEY);
	} catch {
		return null;
	}
}
