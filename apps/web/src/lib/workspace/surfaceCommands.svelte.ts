/**
 * Commands a shell header sends to the pane under it. On a phone the Preview
 * and Browser panes have no bar of their own: the detail header's menu holds
 * Reload, and the pane listens here.
 */
class SurfaceCommands {
	/** Bumped to reload the visible Preview or Browser pane. */
	reloadNonce = $state(0);

	reload(): void {
		this.reloadNonce += 1;
	}
}

export const surfaceCommands = new SurfaceCommands();
