/**
 * The rules of a desk, with no page around them: what a tab puts on screen when you come to
 * it, and what counts as work beside a thread. deskSession.svelte.ts runs them.
 */
import { isSharedSurface, type Desk, type MachineSurface } from './deskTabs.svelte';
import type { PreviewTarget } from './types';

/** A file's whole path: the file viewer names files from the root, an agent from its checkout. */
export function deskFilePath(path: string | undefined, worktree: string | undefined): string {
	const p = path ?? '';
	if (p.startsWith('/') || !worktree) return p;
	return `${worktree.replace(/\/+$/, '')}/${p}`;
}

const NO_PREVIEW: PreviewTarget = { kind: 'browser' };

/**
 * What a tab puts on screen (`screen`) and what it keeps as its own (`own`), given the desk it
 * had, what the machine's threads share, and what is on screen now.
 *
 * - Files, side thread and commit come from the tab alone. A tab with no desk has none: it
 *   never takes another thread's.
 * - A shared surface left up on the machine stays, unless the tab holds a surface of its own
 *   that you chose after it.
 * - Preview shows what it showed, unless you picked a target while this tab was shown.
 */
export function planDesk(
	tabDesk: Desk | null,
	shared: MachineSurface | undefined,
	onScreen: Desk,
	sameMachine: boolean
): { screen: Desk; own: Desk } {
	const ownDock = tabDesk && !isSharedSurface(tabDesk.dock) ? tabDesk.dock : null;
	const ownAt = tabDesk?.dockAt ?? 0;
	const ambient = shared?.surface ?? null;
	const dock = ambient && (ownDock === null || ownAt < (shared?.at ?? 0)) ? ambient : ownDock;

	const ownsPreview = Boolean(tabDesk?.previewOwn && tabDesk.preview.kind === 'port');
	const preview = ownsPreview
		? tabDesk!.preview
		: sameMachine
			? onScreen.preview
			: (shared?.preview ?? NO_PREVIEW);
	const previewPicked = ownsPreview
		? true
		: sameMachine
			? onScreen.previewPicked
			: Boolean(shared?.previewPicked);

	const own: Desk = {
		dock: ownDock,
		dockAt: tabDesk?.dockAt,
		// The dock's width is how you like the window, not a thing of one thread.
		dockPct: onScreen.dockPct,
		machinePx: onScreen.machinePx,
		side: tabDesk?.side ?? null,
		commit: tabDesk?.commit ?? null,
		files: tabDesk?.files ?? [],
		shownFile: tabDesk?.shownFile ?? -1,
		preview,
		previewPicked,
		previewOwn: ownsPreview ? true : undefined,
		terminalId: tabDesk?.terminalId ?? onScreen.terminalId,
		terminalOpen: tabDesk ? tabDesk.terminalOpen : onScreen.terminalOpen,
		phonePanel: tabDesk?.phonePanel
	};
	return { screen: { ...own, dock }, own };
}

/** You opened a file, a thread, a commit or the terminal beside this thread: that is work. */
export function isDeskWork(before: Desk, after: Desk): boolean {
	const had: Record<string, boolean> = {};
	for (const f of before.files) had[deskFilePath(f.path, f.worktree)] = true;
	if (after.files.some((f) => f.path && !had[deskFilePath(f.path, f.worktree)])) return true;
	if (after.side && after.side.threadId !== before.side?.threadId) return true;
	if (after.commit && after.commit.sha !== before.commit?.sha) return true;
	return after.terminalOpen && !before.terminalOpen;
}

