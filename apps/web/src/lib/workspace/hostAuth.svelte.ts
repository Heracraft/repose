// Whether Repose Desktop is waiting for a sign-in, as one reactive read. A
// host's answers are plain values; `createSubscriber` reruns whoever read this
// when the host says something changed. The canvas, the rail, the header and
// the shell all read it here, so they agree on when the window is signed out.
import { createSubscriber } from 'svelte/reactivity';
import { subscribeWorkspaceHost, workspaceHost } from './host';

const hostChanged = createSubscriber((update) => subscribeWorkspaceHost(update));

export const hostAuth = {
	/** Repose Desktop before sign-in: the daemon answered, and it has no account. */
	get needsSignIn(): boolean {
		hostChanged();
		return (
			workspaceHost.kind === 'desktop' && workspaceHost.transport?.auth?.needsSignIn?.() === true
		);
	},
	/** Whether Workspace can ask the account's control plane, read reactively. */
	get hasAccount(): boolean {
		hostChanged();
		return workspaceHost.transport?.controlPlane?.available() === true;
	}
};
