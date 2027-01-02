import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
	DESK_TABS_KEY,
	DeskTabs,
	MAX_DESK_FILES,
	MAX_DESK_TABS,
	sanitizeDesk,
	type Desk
} from './deskTabs.svelte';

function memory(): { getItem(k: string): string | null; setItem(k: string, v: string): void; data: Record<string, string> } {
	const data: Record<string, string> = {};
	return {
		data,
		getItem: (k) => data[k] ?? null,
		setItem: (k, v) => {
			data[k] = v;
		}
	};
}

function desk(over: Partial<Desk> = {}): Desk {
	return {
		dock: null,
		dockPct: 40,
		machinePx: 360,
		side: null,
		commit: null,
		files: [],
		shownFile: -1,
		preview: { kind: 'browser' },
		previewPicked: false,
		terminalId: null,
		terminalOpen: false,
		...over
	};
}

const ids = (tabs: DeskTabs) => tabs.tabs.map((t) => t.threadId);

describe('the tab set', () => {
	let tabs: DeskTabs;
	beforeEach(() => {
		tabs = new DeskTabs(null);
	});

	it('holds one italic tab, which the next thread you open replaces in place', () => {
		tabs.enter('m', 'a', { keep: true });
		tabs.enter('m', 'b');
		tabs.enter('m', 'c', { keep: true });
		tabs.enter('m', 'd');
		expect(ids(tabs)).toEqual(['a', 'd', 'c']);
		expect(tabs.tabs.filter((t) => !t.kept)).toHaveLength(1);
	});

	it('keeps a tab once, and showing it again does not make it italic', () => {
		tabs.enter('m', 'a');
		tabs.keep('m', 'a');
		tabs.enter('m', 'a');
		tabs.enter('m', 'b');
		expect(ids(tabs)).toEqual(['a', 'b']);
		expect(tabs.find('m', 'a')?.kept).toBe(true);
	});

	it('gives the centre to the right neighbour on close, then the left, then nothing', () => {
		for (const id of ['a', 'b', 'c']) tabs.enter('m', id, { keep: true });
		expect(tabs.close('m', 'b')?.threadId).toBe('c');
		expect(tabs.close('m', 'c')?.threadId).toBe('a');
		expect(tabs.close('m', 'a')).toBeUndefined();
		expect(tabs.tabs).toHaveLength(0);
	});

	it('reopens what was closed last, skipping a thread that is gone or open again', () => {
		for (const id of ['a', 'b', 'c']) tabs.enter('m', id, { keep: true });
		tabs.close('m', 'a');
		tabs.close('m', 'b');
		tabs.close('m', 'c');
		tabs.enter('m', 'c', { keep: true });
		expect(tabs.reopen((r) => r.threadId !== 'b')?.threadId).toBe('a');
		expect(tabs.reopen()).toBeUndefined();
		expect(tabs.canReopen).toBe(false);
	});

	it('reopens a closed tab in the place it had, with its desk', () => {
		for (const id of ['a', 'b', 'c', 'd']) tabs.enter('m', id, { keep: true });
		tabs.capture('m', 'b', desk({ dock: 'file', files: [{ path: 'src/a.ts' }], shownFile: 0 }));
		tabs.close('m', 'b');
		expect(ids(tabs)).toEqual(['a', 'c', 'd']);
		expect(tabs.reopen()?.threadId).toBe('b');
		expect(ids(tabs)).toEqual(['a', 'b', 'c', 'd']);
		expect(tabs.find('m', 'b')?.desk?.files.map((f) => f.path)).toEqual(['src/a.ts']);
	});

	it('brings a tab from behind the count into the place of the one used longest ago, and moves no other', () => {
		for (const [i, id] of ['a', 'b', 'c', 'd', 'e', 'f'].entries()) {
			tabs.enter('m', id, { keep: true, now: 100 + i });
		}
		tabs.capacity = 3;
		// b is the tab in the strip you used longest ago once a and c are fresher.
		tabs.enter('m', 'a', { now: 300 });
		tabs.enter('m', 'c', { now: 301 });
		tabs.enter('m', 'f', { now: 302 });
		expect(ids(tabs)).toEqual(['a', 'f', 'c', 'd', 'e', 'b']);
		expect(tabs.strip.map((t) => t.threadId)).toEqual(['a', 'f', 'c']);
		// A new thread goes the same way: the strip holds the three used last.
		tabs.enter('m', 'g', { keep: true, now: 303 });
		expect(tabs.strip.map((t) => t.threadId)).toEqual(['g', 'f', 'c']);
		// A resize moves nothing.
		tabs.capacity = 2;
		expect(ids(tabs).slice(0, 3)).toEqual(['g', 'f', 'c']);
	});

	it('steps and counts places within the strip only', () => {
		for (const [i, id] of ['a', 'b', 'c', 'd'].entries()) tabs.enter('m', id, { keep: true, now: 10 + i });
		tabs.capacity = 2;
		expect(tabs.step('m', 'b', 1)?.threadId).toBe('a');
		expect(tabs.at(9)?.threadId).toBe('b');
		expect(tabs.at(3)).toBeUndefined();
	});

	it('keeps shared records for 32 machines, and drops the oldest past that', () => {
		for (let i = 0; i < 34; i += 1) {
			tabs.noteShared(`m${i}`, { surface: null, at: i, preview: { kind: 'browser' }, previewPicked: false });
		}
		expect(tabs.shared('m0')).toBeUndefined();
		expect(tabs.shared('m1')).toBeUndefined();
		expect(tabs.shared('m2')).toBeDefined();
		expect(tabs.shared('m33')).toBeDefined();
	});

	it('remembers what a machine shares apart from any tab', () => {
		expect(tabs.shared('m')).toBeUndefined();
		tabs.noteShared('m', { surface: 'preview', at: 5, preview: { kind: 'port', port: 4313 }, previewPicked: true });
		expect(tabs.shared('m')).toMatchObject({ surface: 'preview', at: 5 });
		expect(tabs.shared('n')).toBeUndefined();
	});

	it('never holds more than the cap: the tab shown longest ago leaves', () => {
		for (let i = 0; i < MAX_DESK_TABS; i += 1) tabs.enter('m', `t${i}`, { keep: true, now: 100 + i });
		tabs.enter('m', 't0', { now: 5000 });
		tabs.enter('m', 'new', { keep: true, now: 6000 });
		expect(tabs.tabs).toHaveLength(MAX_DESK_TABS);
		expect(tabs.has('m', 't1')).toBe(false);
		expect(tabs.has('m', 't0')).toBe(true);
		expect(tabs.reopen()?.threadId).toBe('t1');
	});

	it('moves a dragged tab before another, and the drag keeps it', () => {
		for (const id of ['a', 'b']) tabs.enter('m', id, { keep: true });
		tabs.enter('m', 'c');
		tabs.move({ machine: 'm', threadId: 'c' }, { machine: 'm', threadId: 'a' });
		expect(ids(tabs)).toEqual(['c', 'a', 'b']);
		expect(tabs.find('m', 'c')?.kept).toBe(true);
		tabs.move({ machine: 'm', threadId: 'c' }, null);
		expect(ids(tabs)).toEqual(['a', 'b', 'c']);
	});

	it('steps round the ends and counts places from one, nine being the last', () => {
		for (const id of ['a', 'b', 'c']) tabs.enter('m', id, { keep: true });
		expect(tabs.step('m', 'c', 1)?.threadId).toBe('a');
		expect(tabs.step('m', 'a', -1)?.threadId).toBe('c');
		expect(tabs.step(undefined, undefined, 1)?.threadId).toBe('a');
		expect(tabs.at(2)?.threadId).toBe('b');
		expect(tabs.at(9)?.threadId).toBe('c');
		expect(tabs.at(7)).toBeUndefined();
	});

	it('gives a thread sent from a draft its real id and keeps its desk', () => {
		tabs.enter('m', 'opt-thr-1');
		tabs.capture('m', 'opt-thr-1', desk({ dock: 'preview' }));
		tabs.rename('m', 'opt-thr-1', 'thr-9');
		expect(ids(tabs)).toEqual(['thr-9']);
		expect(tabs.find('m', 'thr-9')?.desk?.dock).toBe('preview');
	});

	it('forgets a deleted thread: its tab, its way back, and any desk that held it beside', () => {
		tabs.enter('m', 'a', { keep: true });
		tabs.enter('m', 'b', { keep: true });
		tabs.capture('m', 'a', desk({ dock: 'thread', side: { machine: 'm', threadId: 'b', kept: true } }));
		tabs.close('m', 'b');
		tabs.forget('m', 'b');
		expect(tabs.reopen()).toBeUndefined();
		expect(tabs.find('m', 'a')?.desk).toMatchObject({ side: null, dock: null });
	});

	it('counts what an agent put beside a thread, and drops the count at zero', () => {
		const before = tabs.stagedNonce;
		tabs.noteStaged('m', 'a', 3);
		expect(tabs.staged('m', 'a')).toBe(3);
		tabs.noteStaged('m', 'a', 0);
		expect(tabs.staged('m', 'a')).toBe(0);
		expect(tabs.stagedNonce).toBeGreaterThan(before);
	});
});

describe('desk memory', () => {
	it('keeps a tab with its desk across a reload', () => {
		vi.useFakeTimers();
		const storage = memory();
		const first = new DeskTabs(storage);
		first.enter('m', 'a', { keep: true });
		first.enter('n', 'b');
		first.capture('m', 'a', desk({
			dock: 'file',
			dockPct: 46,
			side: { machine: 'm', threadId: 's', kept: true },
			files: [{ path: 'src/ledger.mjs', worktree: '/w', startLine: 12, endLine: 40 }, { path: 'docs/A.md' }],
			shownFile: 1,
			preview: { kind: 'port', port: 4310, path: '/api/summary' },
			previewPicked: true,
			terminalId: '@3',
			terminalOpen: true
		}), { title: 'Fix fee rounding', agent: 'claude' });
		first.close('n', 'b');
		vi.runAllTimers();
		vi.useRealTimers();

		const second = new DeskTabs(storage);
		expect(second.tabs).toHaveLength(1);
		const tab = second.find('m', 'a');
		expect(tab).toMatchObject({ kept: true, title: 'Fix fee rounding', agent: 'claude' });
		expect(tab?.desk).toMatchObject({
			dock: 'file',
			dockPct: 46,
			side: { machine: 'm', threadId: 's', kept: true },
			shownFile: 1,
			preview: { kind: 'port', port: 4310, path: '/api/summary' },
			terminalId: '@3',
			terminalOpen: true
		});
		expect(tab?.desk?.files.map((f) => f.path)).toEqual(['src/ledger.mjs', 'docs/A.md']);
		expect(second.reopen()?.threadId).toBe('b');
	});

	it('keeps what a machine shares across a reload, and trusts none of it', () => {
		const storage = memory();
		const first = new DeskTabs(storage);
		first.noteShared('m', { surface: 'preview', at: 9, preview: { kind: 'port', port: 4313, path: '/x' }, previewPicked: true });
		first.flush();
		expect(new DeskTabs(storage).shared('m')).toEqual({
			surface: 'preview',
			at: 9,
			preview: { kind: 'port', port: 4313, path: '/x' },
			previewPicked: true
		});
		storage.data[DESK_TABS_KEY] = JSON.stringify({ tabs: [], shared: { m: { surface: 'file', preview: { kind: 'port', port: -1 } } } });
		expect(new DeskTabs(storage).shared('m')).toEqual({
			surface: null,
			at: 0,
			preview: { kind: 'browser' },
			previewPicked: false
		});
	});

	it('writes at once when the page is closing', () => {
		const storage = memory();
		const tabs = new DeskTabs(storage);
		tabs.enter('m', 'a', { keep: true });
		expect(storage.data[DESK_TABS_KEY]).toBeUndefined();
		tabs.flush();
		expect(JSON.parse(storage.data[DESK_TABS_KEY]).tabs).toHaveLength(1);
	});

	it('holds no more files than the cap for one desk', () => {
		const tabs = new DeskTabs(null);
		tabs.enter('m', 'a');
		const files = Array.from({ length: MAX_DESK_FILES + 5 }, (_, i) => ({ path: `f${i}` }));
		tabs.capture('m', 'a', desk({ files }));
		expect(tabs.find('m', 'a')?.desk?.files).toHaveLength(MAX_DESK_FILES);
	});

	it('reads storage another version or a broken write left, and trusts none of it', () => {
		const storage = memory();
		storage.data[DESK_TABS_KEY] = JSON.stringify({
			tabs: [
				{ machine: 'm', threadId: 'a', kept: false },
				{ machine: 'm', threadId: 'a' },
				{ machine: 'm', threadId: 'b', kept: false, desk: { dock: 'nonsense', dockPct: 900, files: 'x' } },
				{ machine: '', threadId: 'c' },
				null,
				...Array.from({ length: 40 }, (_, i) => ({ machine: 'm', threadId: `x${i}` }))
			],
			closed: [{ machine: 'm' }, { machine: 'm', threadId: 'z' }]
		});
		const tabs = new DeskTabs(storage);
		expect(tabs.tabs).toHaveLength(MAX_DESK_TABS);
		expect(tabs.tabs.filter((t) => !t.kept)).toHaveLength(1);
		expect(tabs.find('m', 'b')?.desk).toMatchObject({ dock: null, dockPct: 60, files: [], shownFile: -1 });
		expect(tabs.reopen()?.threadId).toBe('z');

		storage.data[DESK_TABS_KEY] = '{not json';
		expect(new DeskTabs(storage).tabs).toHaveLength(0);
		expect(sanitizeDesk(7)).toBeNull();
		expect(sanitizeDesk({ preview: { kind: 'port', port: 99999 } })?.preview).toEqual({ kind: 'browser' });
	});
});
