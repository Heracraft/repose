// Whether the list of shortcuts is open, and where the keyboard was before it.
import { restoreOverlayFocus } from './shortcuts';
import { workspaceStore } from './store.svelte';

class ShortcutsDialogState {
	#open = $state(false);
	#from: HTMLElement | null = null;

	get open(): boolean {
		return this.#open;
	}

	show(): void {
		if (this.#open) return;
		const at = document.activeElement;
		this.#from = at instanceof HTMLElement ? at : null;
		workspaceStore.paletteOpen = false;
		this.#open = true;
	}

	/** restoreFocus is false when what comes next takes the keyboard. */
	hide(opts?: { restoreFocus?: boolean }): void {
		if (!this.#open) return;
		this.#open = false;
		const from = this.#from;
		this.#from = null;
		if (opts?.restoreFocus === false) return;
		// A menu row that opened the list is gone by now; then the composer takes it.
		requestAnimationFrame(() => {
			// The closing <dialog> gave a field its focus back without its caret, and Chromium
			// then drops what is typed. Focus on a field that has it already does nothing.
			const at = document.activeElement;
			if (at instanceof HTMLElement && at !== document.body) at.blur();
			restoreOverlayFocus(from);
		});
	}

	toggle(): void {
		if (this.#open) this.hide();
		else this.show();
	}
}

export const shortcutsDialog = new ShortcutsDialogState();
