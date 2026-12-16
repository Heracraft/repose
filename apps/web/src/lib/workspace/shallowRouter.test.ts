import { describe, expect, it, vi } from 'vitest';
import {
	canonicalizeSnapshot,
	classifyHistoryTransition,
	isWorkspaceHistoryEntry,
	MAX_SHALLOW_HISTORY_ENTRIES,
	ShallowHistoryStack,
	type WorkspaceHistorySnapshot
} from './shallowRouter';
import { transientOverlayRegistry } from './transientOverlay.svelte';

function snap(overrides: Partial<WorkspaceHistorySnapshot> = {}): WorkspaceHistorySnapshot {
	return {
		machine: 'kanali',
		threadId: 'th-1',
		draft: false,
		mobileTab: 'chat',
		mobileFileOpen: false,
		inspectorMode: null,
		machineTab: 'overview',
		fileTabId: null,
		inspectorFullWidth: false,
		overlay: null,
		transientId: null,
		...overrides
	};
}

describe('Workspace shallow routing classifier', () => {
	it('pushes mobile Inbox -> Chat -> File Preview and pops cleanly on in-app Back', () => {
		const inbox = snap({ mobileTab: 'inbox' });
		const chat = snap({ mobileTab: 'chat', threadId: 'th-2' });
		const file = snap({ mobileTab: 'chat', threadId: 'th-2', mobileFileOpen: true, fileTabId: 'ft-1' });

		expect(classifyHistoryTransition(inbox, chat, null, true)).toBe('push');
		expect(classifyHistoryTransition(chat, file, inbox, true)).toBe('push');
		// Tapping in-app "← Chat" returns to parent snapshot -> pop via history.back()
		expect(classifyHistoryTransition(file, chat, chat, true)).toBe('back');
		// Tapping in-app "← Inbox" returns to parent snapshot -> pop via history.back()
		expect(classifyHistoryTransition(chat, inbox, inbox, true)).toBe('back');
	});

	it('treats mobile Machine Overview <-> Access as replace, and Snapshots/Automations as push', () => {
		const chat = snap({ mobileTab: 'chat' });
		const machineOverview = snap({
			mobileTab: 'project',
			inspectorMode: 'machine',
			machineTab: 'overview'
		});
		const machineAccess = snap({
			mobileTab: 'project',
			inspectorMode: 'machine',
			machineTab: 'access'
		});
		const snapshots = snap({
			mobileTab: 'project',
			inspectorMode: 'machine',
			machineTab: 'snapshots'
		});

		expect(classifyHistoryTransition(chat, machineOverview, null, true)).toBe('push');
		expect(classifyHistoryTransition(machineOverview, machineAccess, chat, true)).toBe('replace');
		expect(classifyHistoryTransition(machineAccess, snapshots, chat, true)).toBe('push');
		// Leaving Machine inspector after switching to Access still matches parent Chat (stale machineTab/inspectorMode ignored)
		const chatWithStaleDesktopState = snap({
			mobileTab: 'chat',
			inspectorMode: 'machine',
			machineTab: 'access'
		});
		expect(classifyHistoryTransition(machineAccess, chatWithStaleDesktopState, chat, true)).toBe(
			'back'
		);
	});

	it('pushes thread/machine switches and replaces draft-to-created thread promotion', () => {
		const th1 = snap({ machine: 'kanali', threadId: 'th-1' });
		const th2 = snap({ machine: 'kanali', threadId: 'th-2' });
		const izma = snap({ machine: 'izma', threadId: 'th-9' });
		const draft = snap({ machine: 'kanali', threadId: null, draft: true });
		const created = snap({ machine: 'kanali', threadId: 'th-new', draft: false });

		expect(classifyHistoryTransition(th1, th2, null, false)).toBe('push');
		expect(classifyHistoryTransition(th2, izma, th1, false)).toBe('push');
		expect(classifyHistoryTransition(th1, draft, null, false)).toBe('push');
		// Sending first message in a draft replaces so Back never reopens the empty draft
		expect(classifyHistoryTransition(draft, created, th1, false)).toBe('replace');
	});

	it('handles desktop inspector open, full-width expand, file tab switch, and close', () => {
		const chat = snap({ inspectorMode: null });
		const file1 = snap({ inspectorMode: 'file', fileTabId: 'ft-1' });
		const file2 = snap({ inspectorMode: 'file', fileTabId: 'ft-2' });
		const fileFull = snap({ inspectorMode: 'file', fileTabId: 'ft-2', inspectorFullWidth: true });

		expect(classifyHistoryTransition(chat, file1, null, false)).toBe('push');
		expect(classifyHistoryTransition(file1, file2, chat, false)).toBe('replace');
		expect(classifyHistoryTransition(file2, fileFull, chat, false)).toBe('push');
		expect(classifyHistoryTransition(fileFull, file2, file2, false)).toBe('back');
		expect(classifyHistoryTransition(file2, chat, chat, false)).toBe('back');
	});

	it('pushes overlays on open, pops on dismiss, and replaces when navigating out of an overlay', () => {
		const th1 = snap({ threadId: 'th-1' });
		const palette = snap({ threadId: 'th-1', overlay: 'palette' });
		const th2 = snap({ threadId: 'th-2', overlay: null });

		expect(classifyHistoryTransition(th1, palette, null, false)).toBe('push');
		// Escape / dismiss returns to th1 -> pop
		expect(classifyHistoryTransition(palette, th1, th1, false)).toBe('back');
		// Selecting Thread 2 from palette replaces the ephemeral palette entry
		expect(classifyHistoryTransition(palette, th2, th1, false)).toBe('replace');
	});

	it('replaces on same-depth transient swap (sheet -> ConfirmDialog) and pushes only when depth increases', () => {
		const chat = snap({ mobileTab: 'chat', overlay: null, transientId: null, transientDepth: 0 });
		const sheet = snap({ mobileTab: 'chat', overlay: 'transient', transientId: 1, transientDepth: 1 });
		const confirm = snap({ mobileTab: 'chat', overlay: 'transient', transientId: 2, transientDepth: 1 });
		const nested = snap({ mobileTab: 'chat', overlay: 'transient', transientId: 3, transientDepth: 2 });

		// Opening the action sheet pushes once.
		expect(classifyHistoryTransition(chat, sheet, null, true)).toBe('push');
		// Swapping the closed action sheet for ConfirmDialog at depth 1 replaces (no ghost Back step).
		expect(classifyHistoryTransition(sheet, confirm, chat, true)).toBe('replace');
		// Dismissing ConfirmDialog returns directly to chat -> pops the single overlay entry.
		expect(classifyHistoryTransition(confirm, chat, chat, true)).toBe('back');
		// Opening a nested overlay on top of an open one (depth 1 -> 2) still pushes.
		expect(classifyHistoryTransition(confirm, nested, chat, true)).toBe('push');
	});

	it('tracks transientOverlayRegistry depth across register, swap, nested, and dismissAbove', () => {
		transientOverlayRegistry.reset();
		expect(transientOverlayRegistry.depth).toBe(0);
		expect(transientOverlayRegistry.topId).toBeNull();

		const d1 = vi.fn();
		const d2 = vi.fn();
		const unreg1 = transientOverlayRegistry.register(d1);
		const id1 = transientOverlayRegistry.topId!;
		expect(transientOverlayRegistry.depth).toBe(1);

		// Nested overlay increases depth to 2.
		const unreg2 = transientOverlayRegistry.register(d2);
		expect(transientOverlayRegistry.depth).toBe(2);

		// Unregistering the lower entry (sheet closing as dialog opens) drops depth back to 1.
		unreg1();
		expect(transientOverlayRegistry.depth).toBe(1);
		expect(transientOverlayRegistry.topId).toBeGreaterThan(id1);

		// dismissAbove(null) clears the remaining overlay and calls its dismiss handler.
		transientOverlayRegistry.dismissAbove(null);
		expect(d2).toHaveBeenCalledTimes(1);
		expect(transientOverlayRegistry.depth).toBe(0);
		expect(transientOverlayRegistry.topId).toBeNull();

		unreg2();
		transientOverlayRegistry.reset();
	});

	it('canonicalizes viewport-irrelevant fields cleanly', () => {
		const c = canonicalizeSnapshot(
			snap({
				mobileTab: 'chat',
				inspectorMode: 'machine',
				machineTab: 'access',
				fileTabId: 'ft-stale',
				inspectorFullWidth: true
			}),
			true
		);
		expect(c.inspectorMode).toBeNull();
		expect(c.machineTab).toBe('overview');
		expect(c.fileTabId).toBeNull();
		expect(c.inspectorFullWidth).toBe(false);
	});
});

describe('ShallowHistoryStack', () => {
	it('caps stack length at MAX_SHALLOW_HISTORY_ENTRIES and syncs popstate cursor', () => {
		const stack = new ShallowHistoryStack();
		const first = stack.reset(snap({ threadId: 'th-0' }), undefined, false);
		expect(isWorkspaceHistoryEntry(first)).toBe(true);

		let lastEntry = first;
		for (let i = 1; i <= MAX_SHALLOW_HISTORY_ENTRIES + 20; i += 1) {
			lastEntry = stack.push(snap({ threadId: `th-${i}` }), false);
		}
		expect(stack.length).toBe(MAX_SHALLOW_HISTORY_ENTRIES);
		expect(stack.current?.id).toBe(lastEntry.id);

		const parent = stack.parent;
		expect(parent).not.toBeNull();
		const stepped = stack.stepBack();
		expect(stepped?.id).toBe(parent?.id);

		// Forward popstate restores lastEntry cleanly
		expect(stack.syncToPopped(lastEntry, false)).toBe(true);
		expect(stack.current?.id).toBe(lastEntry.id);
	});
});
