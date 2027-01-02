import { beforeEach, describe, expect, it, vi } from 'vitest';

const store = vi.hoisted(() => ({
	activeMachineSlug: 'm',
	activeThreadId: 'a' as string | undefined,
	draftNewThread: false,
	settingsOpen: false,
	goalListOpen: false,
	threads: [] as { id: string; machine: string }[],
	selectThread: vi.fn(),
	startDraftThread: vi.fn(),
	closeSettings: vi.fn(),
	closeGoalList: vi.fn()
}));
vi.mock('./store.svelte', () => ({ workspaceStore: store }));

import { deskSession } from './deskSession.svelte';
import { deskTabs } from './deskTabs.svelte';

const a = { machine: 'm', threadId: 'a' };
const b = { machine: 'n', threadId: 'b' };

beforeEach(() => {
	vi.clearAllMocks();
	Object.assign(store, {
		activeMachineSlug: 'm',
		activeThreadId: 'a',
		draftNewThread: false,
		settingsOpen: false,
		goalListOpen: false
	});
	// The store's own behaviour, as far as the session reads it back.
	store.closeSettings.mockImplementation(() => (store.settingsOpen = false));
	store.closeGoalList.mockImplementation(() => (store.goalListOpen = false));
	// A thread that is still being made is the store's early return: it closes nothing itself.
	store.selectThread.mockImplementation(async () => {});
	deskTabs.reset();
	deskTabs.enter('m', 'a', { keep: true });
	deskTabs.enter('n', 'b', { keep: true });
});

describe('a tab leaves the page in the centre', () => {
	it.each(['settingsOpen', 'goalListOpen'] as const)(
		'%s: the thread under the page is not shown, and its own tab brings it back',
		(page) => {
			store[page] = true;
			expect(deskSession.isShown(a)).toBe(false);
			deskSession.show(a);
			expect(store[page]).toBe(false);
			expect(deskSession.isShown(a)).toBe(true);
			expect(store.selectThread).toHaveBeenCalledWith('m', 'a');
		}
	);

	it.each(['settingsOpen', 'goalListOpen'] as const)('%s: another tab does too, by click or by number', (page) => {
		store[page] = true;
		deskSession.show(b);
		expect(store[page]).toBe(false);
		expect(store.selectThread).toHaveBeenCalledWith('n', 'b');

		store[page] = true;
		expect(deskSession.jump(1)).toBe(true);
		expect(store[page]).toBe(false);
		expect(store.selectThread).toHaveBeenLastCalledWith('m', 'a');
	});

	it('leaves a thread not yet sent', () => {
		store.draftNewThread = true;
		store.activeThreadId = undefined;
		deskSession.show(a);
		expect(store.draftNewThread).toBe(false);
		expect(store.selectThread).toHaveBeenCalledWith('m', 'a');
	});
});

describe('closing with a page in the centre', () => {
	it('the close key closes the page, and the thread under it keeps its tab', () => {
		store.settingsOpen = true;
		deskSession.close();
		expect(store.settingsOpen).toBe(false);
		expect(deskTabs.has('m', 'a')).toBe(true);
		expect(store.selectThread).not.toHaveBeenCalled();
	});

	it('the cross on a tab under the page leaves the page up', () => {
		store.settingsOpen = true;
		deskSession.close(a);
		expect(deskTabs.has('m', 'a')).toBe(false);
		expect(store.settingsOpen).toBe(true);
		expect(store.selectThread).not.toHaveBeenCalled();
	});

	it('asks for no rename there', () => {
		store.goalListOpen = true;
		expect(deskSession.requestRename()).toBe(false);
	});
});
