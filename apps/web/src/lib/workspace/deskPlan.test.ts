import { describe, expect, it } from 'vitest';
import { isDeskWork, planDesk } from './deskPlan';
import type { Desk, MachineSurface } from './deskTabs.svelte';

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

const previewUp = (at: number, port = 4311): MachineSurface => ({
	surface: 'preview',
	at,
	preview: { kind: 'port', port },
	previewPicked: true
});

describe('what a tab puts on screen', () => {
	it('gives a new tab none of the files, side thread or commit that were on screen', () => {
		const onScreen = desk({
			dock: 'file',
			files: [{ path: 'config/limits.json' }, { path: 'docs/ARCHITECTURE.md' }],
			shownFile: 1,
			side: { machine: 'm', threadId: 's', kept: true },
			commit: { machine: 'm', sha: 'abc1234', threadId: 't' }
		});
		const { screen, own } = planDesk(null, undefined, onScreen, true);
		expect(screen.files).toEqual([]);
		expect(screen.side).toBeNull();
		expect(screen.commit).toBeNull();
		expect(screen.dock).toBeNull();
		expect(own.files).toEqual([]);
	});

	it('leaves Preview up across the threads of one machine', () => {
		const onScreen = desk({ dock: 'preview', preview: { kind: 'port', port: 4311 }, previewPicked: true });
		// One thread had files up before Preview came up, one had the dock closed.
		const withFiles = desk({ dock: 'file', dockAt: 10, files: [{ path: 'a.ts' }], shownFile: 0 });
		const closed = desk({ dock: null, dockAt: 20 });
		for (const tab of [withFiles, closed, null]) {
			const { screen } = planDesk(tab, previewUp(30), onScreen, true);
			expect(screen.dock).toBe('preview');
			expect(screen.preview).toEqual({ kind: 'port', port: 4311 });
		}
		// The thread keeps its own files and its own surface under Preview.
		const { own, screen } = planDesk(withFiles, previewUp(30), onScreen, true);
		expect(own.dock).toBe('file');
		expect(screen.files.map((f) => f.path)).toEqual(['a.ts']);
	});

	it('shows a surface the thread holds when you chose it after Preview came up', () => {
		const onScreen = desk({ dock: 'preview', preview: { kind: 'port', port: 4311 }, previewPicked: true });
		const later = desk({ dock: 'file', dockAt: 40, files: [{ path: 'a.ts' }], shownFile: 0 });
		expect(planDesk(later, previewUp(30), onScreen, true).screen.dock).toBe('file');
	});

	it('closes Preview for every thread once you close it', () => {
		const closedShared: MachineSurface = { ...previewUp(50), surface: null };
		const tab = desk({ dock: 'preview' });
		expect(planDesk(tab, closedShared, desk(), true).screen.dock).toBeNull();
	});

	it('keeps the Preview target on screen, unless you picked one in this thread', () => {
		const onScreen = desk({ dock: 'preview', preview: { kind: 'port', port: 4311 }, previewPicked: true });
		const plain = desk({ preview: { kind: 'port', port: 4999 }, previewPicked: true });
		expect(planDesk(plain, previewUp(30), onScreen, true).screen.preview).toEqual({ kind: 'port', port: 4311 });
		const picked = desk({ preview: { kind: 'port', port: 4313 }, previewPicked: true, previewOwn: true });
		expect(planDesk(picked, previewUp(30), onScreen, true).screen.preview).toEqual({ kind: 'port', port: 4313 });
	});

	it('takes the target the machine had when you come from another machine or a reload', () => {
		const onScreen = desk({ preview: { kind: 'port', port: 9000 }, previewPicked: true });
		const { screen } = planDesk(desk(), previewUp(30, 4313), onScreen, false);
		expect(screen.preview).toEqual({ kind: 'port', port: 4313 });
		expect(screen.dock).toBe('preview');
	});

	it('does not carry a dock width from one thread to the next', () => {
		const tab = desk({ dockPct: 55, machinePx: 420 });
		const { screen } = planDesk(tab, undefined, desk({ dockPct: 33, machinePx: 350 }), true);
		expect(screen.dockPct).toBe(33);
		expect(screen.machinePx).toBe(350);
	});
});

describe('work beside a thread', () => {
	it('is a file, a side thread, a commit or the terminal you opened', () => {
		const before = desk({ files: [{ path: 'a.ts', worktree: '/w' }] });
		expect(isDeskWork(before, desk({ files: [{ path: 'a.ts', worktree: '/w' }, { path: 'b.ts' }] }))).toBe(true);
		expect(isDeskWork(before, desk({ ...before, side: { machine: 'm', threadId: 's', kept: false } }))).toBe(true);
		expect(isDeskWork(before, desk({ ...before, commit: { machine: 'm', sha: 'abc1234', threadId: 't' } }))).toBe(true);
		expect(isDeskWork(before, desk({ ...before, terminalOpen: true }))).toBe(true);
	});

	it('is not Preview, a closed file, a resize or the same file named another way', () => {
		const before = desk({ files: [{ path: 'a.ts', worktree: '/w' }, { path: 'b.ts' }], terminalOpen: true });
		expect(isDeskWork(before, desk({ ...before, dock: 'preview', preview: { kind: 'port', port: 1 } }))).toBe(false);
		expect(isDeskWork(before, desk({ ...before, files: [{ path: 'b.ts' }] }))).toBe(false);
		expect(isDeskWork(before, desk({ ...before, dockPct: 50 }))).toBe(false);
		expect(isDeskWork(before, desk({ ...before, files: [{ path: '/w/a.ts' }, { path: 'b.ts' }] }))).toBe(false);
	});
});
