// The Change size dialog: the machine it is open for, and which machines have a
// size to change. The machine panel and the sidebar's machine menu open it.
import { workspaceHost } from './host';
import { workspaceMode } from './mode.svelte';
import type { Machine } from './types';

class ChangeSizeState {
	#slug = $state<string | null>(null);

	/** The machine the dialog is open for, or null. */
	get slug(): string | null {
		return this.#slug;
	}

	open(slug: string): void {
		this.#slug = slug;
	}

	close(): void {
		this.#slug = null;
	}
}

export const changeSize = new ChangeSizeState();

/**
 * Whether a machine can be given another size now. This computer and a machine on a host of
 * the account's own have none, a standalone repose-workspace cannot change one, and a machine
 * between two states has to settle first.
 */
export function canChangeSize(machine: Machine | undefined): boolean {
	if (!machine || machine.is_local || machine.size === 'owned') return false;
	if (machine.state !== 'running' && machine.state !== 'stopped') return false;
	return Boolean(workspaceHost.transport?.api?.changeMachineSize) || workspaceMode.isHosted;
}
