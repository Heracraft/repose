// Small helpers the surfaces share when they build a context menu
// (contextMenu.svelte.ts is the engine; these only shape its input).
import { toast } from 'svelte-sonner';
import type { ContextMenuInput } from './contextMenu.svelte';

/** How many rows the user could choose from at the top level (a submenu counts once). */
export function countMenuChoices(rows: readonly ContextMenuInput[]): number {
	let n = 0;
	for (const row of rows) {
		if (row && (row.type === 'item' || row.type === 'submenu')) n += 1;
	}
	return n;
}

/**
 * The rows, or null when fewer than two would show. One row alone is no menu:
 * the surface around it, or the browser, answers.
 */
export function menuOrNull(rows: readonly ContextMenuInput[]): ContextMenuInput[] | null {
	return countMenuChoices(rows) >= 2 ? [...rows] : null;
}

/** Writes to the clipboard and says so. Call it inside the click. */
export function copyToClipboard(text: string, done?: string): void {
	if (!text || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) return;
	void navigator.clipboard.writeText(text).then(
		() => {
			if (done) toast(done);
		},
		() => toast.error('Could not copy')
	);
}
