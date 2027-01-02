// The rows of each Track B context menu, from fixtures. A test names a row by
// its id (the row's data-testid is `ctx-<id>`) and checks which handler ran.
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { normalizeContextMenu, type ContextMenuEntry, type ContextMenuItem } from './contextMenu.svelte';
import {
	MAX_DOWNLOAD_BYTES,
	codeViewMenu,
	commitDiffMenu,
	commitFileMenu,
	connectorMenu,
	crumbMenu,
	csvCellMenu,
	detectedScriptMenu,
	fileTabMenu,
	fileTreeEntryMenu,
	folderEntryMenu,
	folderMenu,
	galleryCardMenu,
	imageStageMenu,
	jsonNodeMenu,
	lineDetail,
	machineHeaderMenu,
	mcpServerMenu,
	menuOrNull,
	previewMenu,
	previewPortMenu,
	repositoryMenu,
	savedScriptMenu,
	snapshotMenu,
	terminalCanvasMenu,
	terminalHeadMenu,
	terminalTabMenu,
	triggerMenu,
	type MenuRows
} from './inspectorContextMenus';
import type { FsEntry } from './types';

vi.mock('svelte-sonner', () => ({ toast: Object.assign(vi.fn(), { error: vi.fn() }) }));

type Built = MenuRows | 'native' | null;

function entries(built: Built): ContextMenuEntry[] {
	if (!built || built === 'native') throw new Error('no menu');
	return normalizeContextMenu(built);
}

/** Every row with an id, submenus included, in the order the menu draws them. */
function flat(list: readonly ContextMenuEntry[]): ContextMenuItem[] {
	return list.flatMap((entry) =>
		entry.type === 'item' ? [entry] : entry.type === 'submenu' ? flat(entry.items) : []
	);
}

function ids(built: Built): string[] {
	return entries(built).flatMap((entry) =>
		entry.type === 'item' || entry.type === 'submenu' ? [entry.id ?? ''] : []
	);
}

function item(built: Built, id: string): ContextMenuItem {
	const found = flat(entries(built)).find((entry) => entry.id === id);
	if (!found) throw new Error(`no row ${id}`);
	return found;
}

function headerOf(built: Built): string | undefined {
	const first = entries(built)[0];
	return first?.type === 'header' ? first.label : undefined;
}

/** True when no row at the top level, nor in a submenu, draws an icon. */
function plain(built: Built): boolean {
	return entries(built).every(
		(entry) =>
			(entry.type !== 'item' && entry.type !== 'submenu') ||
			(entry.icon === undefined && (entry.type !== 'submenu' || flat(entry.items).every((i) => !i.icon)))
	);
}

/** True when every row at the top level draws an icon or a check. */
function iconed(built: Built): boolean {
	return entries(built).every(
		(entry) => (entry.type !== 'item' && entry.type !== 'submenu') || entry.icon !== undefined
	);
}

function file(over: Partial<FsEntry> = {}): FsEntry {
	return { name: 'app.ts', path: '/home/dev/app/src/app.ts', kind: 'text', size_bytes: 120, ...over };
}

/** One spy per handler name. */
function handlers<K extends string>(...names: K[]): Record<K, Mock<() => void>> {
	return Object.fromEntries(names.map((name) => [name, vi.fn<() => void>()])) as Record<
		K,
		Mock<() => void>
	>;
}

/** A spy for a handler that takes the line, the key or the choice. */
function spy<Args extends unknown[]>(): Mock<(...args: Args) => void> {
	return vi.fn<(...args: Args) => void>();
}

const clipboard = { writeText: vi.fn(async () => {}) };

beforeEach(() => {
	clipboard.writeText.mockClear();
	vi.stubGlobal('navigator', { clipboard });
});
afterEach(() => vi.unstubAllGlobals());

describe('shared rules', () => {
	it('gives no menu to one row alone', () => {
		const one = { type: 'item' as const, id: 'a', label: 'A', run: () => {} };
		expect(menuOrNull([{ type: 'header', label: 'h' }, one, false])).toBeNull();
		expect(menuOrNull([one, { ...one, id: 'b' }])).toHaveLength(2);
	});

	it('writes a line and a range', () => {
		expect(lineDetail(12)).toBe('L12');
		expect(lineDetail(12, 12)).toBe('L12');
		expect(lineDetail(12, 20)).toBe('L12-20');
	});
});

describe('file viewer', () => {
	it('file tab: keep open on a preview tab, and no red row', () => {
		const on = handlers('keepOpen', 'showInTree', 'close', 'closeOthers', 'closeAll');
		const menu = fileTabMenu(
			{ path: '/home/dev/app/a.ts', isPreview: true },
			{ tabCount: 3, canShowTree: true },
			on
		);
		expect(ids(menu)).toEqual([
			'keep-open',
			'copy-path',
			'show-in-tree',
			'close',
			'close-others',
			'close-all'
		]);
		expect(flat(entries(menu)).some((row) => row.danger)).toBe(false);
		expect(iconed(menu)).toBe(true);
		item(menu, 'keep-open').run();
		item(menu, 'close-others').run();
		item(menu, 'close-all').run();
		expect(on.keepOpen).toHaveBeenCalledOnce();
		expect(on.closeOthers).toHaveBeenCalledOnce();
		expect(on.closeAll).toHaveBeenCalledOnce();
		item(menu, 'copy-path').run();
		expect(clipboard.writeText).toHaveBeenCalledWith('/home/dev/app/a.ts');
	});

	it('file tab: a kept tab has no Keep open, and one tab cannot close others', () => {
		const on = handlers('keepOpen', 'showInTree', 'close', 'closeOthers', 'closeAll');
		const menu = fileTabMenu(
			{ path: '/a.ts', isPreview: false },
			{ tabCount: 1, canShowTree: false },
			on
		);
		expect(ids(menu)).toEqual(['copy-path', 'close', 'close-others', 'close-all']);
		expect(item(menu, 'close-others').disabled).toBe(true);
	});

	it('breadcrumb: a parent folder opens and copies its path', () => {
		const on = handlers('open');
		const menu = crumbMenu('/home/dev/app', on);
		expect(ids(menu)).toEqual(['open', 'copy-path']);
		item(menu, 'open').run();
		expect(on.open).toHaveBeenCalledOnce();
	});

	it('file tree: a file, a folder and a protected row', () => {
		const on = handlers('open', 'toggle', 'openFolder', 'download');
		const fileRows = fileTreeEntryMenu(file(), { expanded: false }, on);
		expect(headerOf(fileRows)).toBe('app.ts');
		expect(ids(fileRows)).toEqual(['open', 'copy-path', 'download']);
		item(fileRows, 'open').run();
		item(fileRows, 'download').run();
		expect(on.open).toHaveBeenCalledOnce();
		expect(on.download).toHaveBeenCalledOnce();

		const big = fileTreeEntryMenu(file({ size_bytes: MAX_DOWNLOAD_BYTES + 1 }), { expanded: false }, on);
		expect(item(big, 'download').disabled).toBe(true);

		const dir = file({ name: 'src', path: '/home/dev/app/src', kind: 'dir' });
		const folderRows = fileTreeEntryMenu(dir, { expanded: true }, on);
		expect(ids(folderRows)).toEqual(['toggle', 'open-folder', 'copy-path']);
		item(folderRows, 'toggle').run();
		item(folderRows, 'open-folder').run();
		expect(on.toggle).toHaveBeenCalledOnce();
		expect(on.openFolder).toHaveBeenCalledOnce();

		expect(fileTreeEntryMenu(file({ blocked: true }), { expanded: false }, on)).toBe('native');
	});

	it('folder view: a file row, a folder row and a protected row', () => {
		const on = handlers('open', 'keepOpen', 'download');
		const fileRows = folderEntryMenu(file(), on);
		expect(headerOf(fileRows)).toBe('app.ts');
		expect(ids(fileRows)).toEqual(['open', 'keep-open', 'copy-path', 'download']);
		item(fileRows, 'keep-open').run();
		expect(on.keepOpen).toHaveBeenCalledOnce();

		const folderRows = folderEntryMenu(file({ name: 'src', kind: 'dir' }), on);
		expect(ids(folderRows)).toEqual(['open', 'copy-path']);
		expect(folderEntryMenu(file({ blocked: true }), on)).toBe('native');
	});

	it('gallery card: View needs the thumbnail', () => {
		const on = handlers('open', 'view', 'download');
		const image = file({ name: 'shot.png', kind: 'image' });
		expect(ids(galleryCardMenu(image, { thumbLoaded: false }, on))).toEqual([
			'open',
			'copy-path',
			'download'
		]);
		const menu = galleryCardMenu(image, { thumbLoaded: true }, on);
		expect(ids(menu)).toEqual(['open', 'view', 'copy-path', 'download']);
		item(menu, 'view').run();
		expect(on.view).toHaveBeenCalledOnce();
	});

	it('folder: plain rows, a checked toggle and the sort choices', () => {
		const on = { ...handlers('openParent', 'refresh', 'toggleHidden'), sortBy: spy<[string]>() };
		const menu = folderMenu(
			{ path: '/home/dev/app', hasParent: true, showHidden: true, sortKey: 'size' },
			on
		);
		expect(ids(menu)).toEqual(['open-parent', 'refresh', 'copy-path', 'show-hidden', 'sort-by']);
		expect(plain(menu)).toBe(true);
		expect(item(menu, 'show-hidden').checked).toBe(true);
		expect(item(menu, 'sort-size').checked).toBe(true);
		expect(item(menu, 'sort-name').checked).toBe(false);
		item(menu, 'sort-mtime').run();
		item(menu, 'refresh').run();
		item(menu, 'show-hidden').run();
		expect(on.sortBy).toHaveBeenCalledWith('mtime');
		expect(on.refresh).toHaveBeenCalledOnce();
		expect(on.toggleHidden).toHaveBeenCalledOnce();

		const root = folderMenu(
			{ path: '/', hasParent: false, showHidden: false, sortKey: 'name' },
			on
		);
		expect(ids(root)).not.toContain('open-parent');
	});

	it('code: the line under the pointer, with Copy first for a selection', () => {
		const on = {
			quote: spy<[number, number?]>(),
			copyReference: spy<[number, number?]>(),
			...handlers('clearSelection', 'toggleWrap', 'copyFile', 'download')
		};
		const menu = codeViewMenu(
			{ mode: 'code', selection: 'const a = 1', line: 12, range: null, wrap: true },
			on
		);
		expect(ids(menu)).toEqual(['copy', 'quote', 'copy-reference', 'wrap', 'copy-file', 'download']);
		expect(plain(menu)).toBe(true);
		expect(item(menu, 'quote').detail).toBe('L12');
		expect(item(menu, 'wrap').checked).toBe(true);
		item(menu, 'copy').run();
		expect(clipboard.writeText).toHaveBeenCalledWith('const a = 1');
		item(menu, 'quote').run();
		item(menu, 'copy-reference').run();
		item(menu, 'wrap').run();
		item(menu, 'copy-file').run();
		expect(on.quote).toHaveBeenCalledWith(12, undefined);
		expect(on.copyReference).toHaveBeenCalledWith(12, undefined);
		expect(on.toggleWrap).toHaveBeenCalledOnce();
		expect(on.copyFile).toHaveBeenCalledOnce();
	});

	it('code: the picked range wins over the pointer, and can be cleared', () => {
		const on = { quote: spy<[number, number?]>(), copyReference: spy<[number, number?]>(), ...handlers('clearSelection') };
		const menu = codeViewMenu(
			{ mode: 'code', selection: '', line: 40, range: { start: 12, end: 20 }, wrap: false },
			on
		);
		expect(ids(menu)).toEqual(['quote', 'copy-reference', 'clear-selection']);
		expect(item(menu, 'quote').detail).toBe('L12-20');
		item(menu, 'quote').run();
		item(menu, 'clear-selection').run();
		expect(on.quote).toHaveBeenCalledWith(12, 20);
		expect(on.clearSelection).toHaveBeenCalledOnce();
	});

	it('diff: Copy and Wrap lines, and no menu for Wrap lines alone', () => {
		const on = { quote: spy<[number, number?]>(), copyReference: spy<[number, number?]>(), ...handlers('clearSelection', 'toggleWrap') };
		const state = { mode: 'diff' as const, line: 3, range: null, wrap: false };
		expect(codeViewMenu({ ...state, selection: '' }, on)).toBeNull();
		const menu = codeViewMenu({ ...state, selection: '+ added' }, on);
		expect(ids(menu)).toEqual(['copy', 'wrap']);
		expect(plain(menu)).toBe(true);
	});

	it('image stage: View, Copy path and Download', () => {
		const on = handlers('view', 'download');
		const menu = imageStageMenu({ path: '/a/shot.png', canView: true }, on);
		expect(ids(menu)).toEqual(['view', 'copy-path', 'download']);
		item(menu, 'view').run();
		item(menu, 'download').run();
		expect(on.view).toHaveBeenCalledOnce();
		expect(on.download).toHaveBeenCalledOnce();
		// An image too large to load and to download: Copy path alone.
		expect(imageStageMenu({ path: '/a/shot.png', canView: false }, { view: on.view })).toBeNull();
	});

	it('JSON node: a container expands, a leaf does not', () => {
		const on = handlers('copyPath', 'toggle', 'expandAll', 'collapseAll');
		const node = jsonNodeMenu({ value: { a: 1 }, expandable: true, open: false }, on);
		expect(ids(node)).toEqual(['copy-path', 'copy-value', 'toggle', 'expand-all', 'collapse-all']);
		item(node, 'copy-path').run();
		item(node, 'toggle').run();
		item(node, 'collapse-all').run();
		expect(on.copyPath).toHaveBeenCalledOnce();
		expect(on.toggle).toHaveBeenCalledOnce();
		expect(on.collapseAll).toHaveBeenCalledOnce();
		item(node, 'copy-value').run();
		expect(clipboard.writeText).toHaveBeenCalledWith(JSON.stringify({ a: 1 }, null, 2));

		const leaf = jsonNodeMenu({ value: 'x', expandable: false, open: false }, on);
		expect(ids(leaf)).toEqual(['copy-path', 'copy-value', 'expand-all', 'collapse-all']);
	});

	it('CSV cell: the cell and its row', () => {
		const menu = csvCellMenu({ cell: 'Ada', row: ['Ada', '36', ''] });
		expect(ids(menu)).toEqual(['copy-cell', 'copy-row']);
		item(menu, 'copy-cell').run();
		expect(clipboard.writeText).toHaveBeenCalledWith('Ada');
		item(menu, 'copy-row').run();
		expect(clipboard.writeText).toHaveBeenCalledWith('Ada\t36\t');

		expect(item(csvCellMenu({ cell: '', row: ['Ada', ''] }), 'copy-cell').disabled).toBe(true);
		// The row-number column.
		expect(csvCellMenu({ cell: null, row: ['Ada'] })).toBeNull();
	});
});

describe('commit pane', () => {
	it('file row: base name over the rows, and Expand all with more than one file', () => {
		const on = handlers('toggle', 'toggleAll');
		const menu = commitFileMenu(
			{ path: 'src/lib/app.ts', collapsed: false, fileCount: 2, allCollapsed: false },
			on
		);
		expect(headerOf(menu)).toBe('app.ts');
		expect(ids(menu)).toEqual(['copy-path', 'toggle', 'toggle-all']);
		item(menu, 'toggle').run();
		item(menu, 'toggle-all').run();
		expect(on.toggle).toHaveBeenCalledOnce();
		expect(on.toggleAll).toHaveBeenCalledOnce();

		const single = commitFileMenu(
			{ path: 'a.ts', collapsed: true, fileCount: 1, allCollapsed: true },
			on
		);
		expect(ids(single)).toEqual(['copy-path', 'toggle']);
	});

	it('diff lines: plain rows, Wrap lines checked and the layout choices', () => {
		const on = { ...handlers('toggleWrap'), setLayout: spy<[string]>() };
		const menu = commitDiffMenu({ selection: 'x', wrap: true, layout: 'split' }, on);
		expect(ids(menu)).toEqual(['copy', 'wrap', 'layout']);
		expect(plain(menu)).toBe(true);
		expect(item(menu, 'wrap').checked).toBe(true);
		expect(item(menu, 'layout-split').checked).toBe(true);
		item(menu, 'layout-unified').run();
		item(menu, 'wrap').run();
		expect(on.setLayout).toHaveBeenCalledWith('unified');
		expect(on.toggleWrap).toHaveBeenCalledOnce();
		expect(ids(commitDiffMenu({ selection: '', wrap: false, layout: 'unified' }, on))).toEqual([
			'wrap',
			'layout'
		]);
	});
});

describe('terminal', () => {
	function term(over: { selection?: boolean; mouse?: string } = {}) {
		return {
			hasSelection: () => over.selection ?? false,
			selectAll: vi.fn(),
			clear: vi.fn(),
			modes: { mouseTrackingMode: over.mouse ?? 'none' }
		};
	}
	const canvasOn = () =>
		handlers('copy', 'paste', 'newShell', 'toggleMaximized', 'hide', 'close');
	const state = { canPaste: true, canNewShell: true, maximized: false };

	it('canvas: plain rows that act on the terminal', () => {
		const t = term({ selection: true });
		const on = canvasOn();
		const menu = terminalCanvasMenu(t, state, on);
		expect(ids(menu)).toEqual([
			'copy',
			'paste',
			'select-all',
			'clear',
			'new-terminal',
			'toggle-fill',
			'hide',
			'close'
		]);
		expect(plain(menu)).toBe(true);
		for (const id of ['copy', 'paste', 'select-all', 'clear', 'new-terminal', 'toggle-fill', 'hide', 'close']) {
			item(menu, id).run();
		}
		expect(t.selectAll).toHaveBeenCalledOnce();
		expect(t.clear).toHaveBeenCalledOnce();
		for (const handler of Object.values(on)) expect(handler).toHaveBeenCalledOnce();
	});

	it('canvas: Copy needs a selection, Paste a clipboard that can be read', () => {
		const menu = terminalCanvasMenu(term(), { ...state, canPaste: false }, canvasOn());
		expect(item(menu, 'copy').disabled).toBe(true);
		expect(ids(menu)).not.toContain('paste');
	});

	it('canvas: no menu while the program in the terminal has the mouse', () => {
		for (const mouse of ['x10', 'vt200', 'drag', 'any']) {
			expect(terminalCanvasMenu(term({ mouse }), state, canvasOn())).toBeNull();
		}
		expect(terminalCanvasMenu(undefined, state, canvasOn())).toBeNull();
	});

	it('tab: Restart for a running script, Preview for a served port', () => {
		const on = handlers('restart', 'preview', 'newShell', 'close');
		const menu = terminalTabMenu(
			{ cwd: '~/app', scriptRunning: true, port: 5173, starting: false, canNewShell: true },
			on
		);
		expect(ids(menu)).toEqual(['restart', 'preview', 'copy-path', 'new-terminal', 'close']);
		expect(item(menu, 'preview').detail).toBe(':5173');
		expect(iconed(menu)).toBe(true);
		item(menu, 'restart').run();
		item(menu, 'preview').run();
		item(menu, 'close').run();
		expect(on.restart).toHaveBeenCalledOnce();
		expect(on.preview).toHaveBeenCalledOnce();
		expect(on.close).toHaveBeenCalledOnce();

		const shell = terminalTabMenu(
			{ cwd: '~/app', scriptRunning: false, starting: false, canNewShell: false },
			on
		);
		expect(ids(shell)).toEqual(['copy-path', 'new-terminal', 'close']);
		expect(item(shell, 'new-terminal').disabled).toBe(true);
	});

	it('panel head: Scripts only where the machine has them', () => {
		const on = handlers('newShell', 'openScripts', 'toggleMaximized', 'hide');
		const menu = terminalHeadMenu(
			{ canNewShell: true, scriptsSupported: true, maximized: false },
			on
		);
		expect(ids(menu)).toEqual(['new-terminal', 'scripts', 'toggle-fill', 'hide']);
		item(menu, 'scripts').run();
		item(menu, 'hide').run();
		expect(on.openScripts).toHaveBeenCalledOnce();
		expect(on.hide).toHaveBeenCalledOnce();
		expect(
			ids(terminalHeadMenu({ canNewShell: true, scriptsSupported: false, maximized: true }, on))
		).toEqual(['new-terminal', 'toggle-fill', 'hide']);
	});

	it('scripts: a saved one and a detected one', () => {
		const on = handlers('run', 'restart', 'edit');
		const saved = savedScriptMenu({ name: 'dev', command: 'npm run dev' }, { running: true }, on);
		expect(headerOf(saved)).toBe('dev');
		expect(ids(saved)).toEqual(['run', 'restart', 'edit', 'copy-command']);
		item(saved, 'restart').run();
		item(saved, 'edit').run();
		item(saved, 'copy-command').run();
		expect(on.restart).toHaveBeenCalledOnce();
		expect(on.edit).toHaveBeenCalledOnce();
		expect(clipboard.writeText).toHaveBeenCalledWith('npm run dev');
		expect(
			ids(savedScriptMenu({ name: 'dev', command: 'npm run dev' }, { running: false }, on))
		).toEqual(['run', 'edit', 'copy-command']);

		const found = handlers('run', 'save');
		const detected = detectedScriptMenu({ name: 'test' }, found);
		expect(ids(detected)).toEqual(['run', 'save']);
		item(detected, 'save').run();
		expect(found.save).toHaveBeenCalledOnce();
	});
});

describe('preview', () => {
	const live = {
		live: true,
		canOpenExternal: true,
		capturing: false,
		reloadDisabled: false,
		viewport: 'desktop' as const,
		canStop: true,
		stopping: false
	};
	const on = () => ({
		...handlers('reload', 'openExternal', 'askWithScreenshot', 'openBrowser', 'stop'),
		setViewport: spy<[string]>()
	});

	it('pane: every row with an icon, the sizes in a submenu, Stop server red', () => {
		const h = on();
		const menu = previewMenu(live, h);
		expect(ids(menu)).toEqual([
			'reload',
			'open-new-tab',
			'ask-screenshot',
			'viewport',
			'open-browser',
			'stop-server'
		]);
		expect(iconed(menu)).toBe(true);
		expect(item(menu, 'stop-server').danger).toBe(true);
		expect(item(menu, 'viewport-desktop').checked).toBe(true);
		item(menu, 'viewport-mobile').run();
		item(menu, 'reload').run();
		item(menu, 'ask-screenshot').run();
		item(menu, 'stop-server').run();
		expect(h.setViewport).toHaveBeenCalledWith('mobile');
		expect(h.reload).toHaveBeenCalledOnce();
		expect(h.askWithScreenshot).toHaveBeenCalledOnce();
		expect(h.stop).toHaveBeenCalledOnce();
		expect(flat(entries(menu)).map((row) => row.id)).not.toContain('copy-url');
	});

	it('pane: with no app in the frame, Reload and Open in Browser are left', () => {
		const menu = previewMenu({ ...live, live: false, canStop: false, capturing: true }, on());
		expect(ids(menu)).toEqual(['reload', 'open-browser']);
		expect(item(previewMenu({ ...live, capturing: true }, on()), 'ask-screenshot').disabled).toBe(
			true
		);
	});

	it('port row: Open and Stop server, or no menu for a port that cannot be stopped', () => {
		const h = handlers('open', 'stop');
		const menu = previewPortMenu(5173, { canStop: true, stopping: false }, h);
		expect(headerOf(menu)).toBe(':5173');
		expect(ids(menu)).toEqual(['open', 'stop-server']);
		item(menu, 'open').run();
		item(menu, 'stop-server').run();
		expect(h.open).toHaveBeenCalledOnce();
		expect(h.stop).toHaveBeenCalledOnce();
		expect(previewPortMenu(5173, { canStop: false, stopping: false }, h)).toBeNull();
	});
});

describe('machine inspector', () => {
	const machineOn = () =>
		handlers(
			'freeze',
			'wake',
			'start',
			'pause',
			'restart',
			'changeSize',
			'copySsh',
			'snapshots',
			'automations',
			'shutDown'
		);
	const awake = {
		isLocal: false,
		isAwake: true,
		isResting: false,
		isStopped: false,
		showPower: true,
		canChangeSize: true,
		busy: false,
		wakeVerb: 'Thaw'
	};

	it('header: an awake machine', () => {
		const on = machineOn();
		const menu = machineHeaderMenu(awake, on);
		expect(ids(menu)).toEqual([
			'freeze',
			'pause',
			'restart',
			'change-size',
			'copy-ssh',
			'snapshots',
			'automations',
			'shut-down'
		]);
		expect(iconed(menu)).toBe(true);
		expect(item(menu, 'shut-down').danger).toBe(true);
		item(menu, 'freeze').run();
		item(menu, 'restart').run();
		item(menu, 'change-size').run();
		item(menu, 'shut-down').run();
		item(menu, 'copy-ssh').run();
		expect(on.freeze).toHaveBeenCalledOnce();
		expect(on.restart).toHaveBeenCalledOnce();
		expect(on.changeSize).toHaveBeenCalledOnce();
		expect(on.shutDown).toHaveBeenCalledOnce();
		expect(on.copySsh).toHaveBeenCalledOnce();
	});

	it('header: a frozen, a stopped and a local machine', () => {
		const frozen = machineHeaderMenu(
			{ ...awake, isAwake: false, isResting: true },
			machineOn()
		);
		expect(ids(frozen)).toEqual([
			'wake',
			'restart',
			'change-size',
			'copy-ssh',
			'snapshots',
			'automations',
			'shut-down'
		]);
		expect(item(frozen, 'wake').label).toBe('Thaw');

		const stopped = machineHeaderMenu(
			{ ...awake, isAwake: false, isStopped: true, showPower: false },
			machineOn()
		);
		expect(ids(stopped)).toEqual(['start', 'change-size', 'copy-ssh', 'snapshots', 'automations']);

		const local = machineHeaderMenu(
			{ ...awake, isLocal: true, showPower: false, canChangeSize: false },
			machineOn()
		);
		expect(ids(local)).toEqual(['copy-ssh', 'snapshots', 'automations']);

		const busy = machineHeaderMenu({ ...awake, busy: true }, machineOn());
		expect(item(busy, 'shut-down').disabled).toBe(true);
		expect(item(busy, 'change-size').disabled).toBe(true);
		expect(item(busy, 'copy-ssh').disabled).toBeUndefined();
	});

	it('repository: Browse files and Copy path, for a folder on the machine', () => {
		const on = handlers('browse');
		const menu = repositoryMenu('/home/dev/app', on);
		expect(ids(menu)).toEqual(['browse', 'copy-path']);
		item(menu, 'browse').run();
		expect(on.browse).toHaveBeenCalledOnce();
		expect(repositoryMenu('', on)).toBeNull();
	});

	it('connector: Revoke is red, and a standing grant has no menu', () => {
		const on = handlers('reconnect', 'openConnectors', 'revoke');
		const live = connectorMenu({ broken: false, canRevoke: true, busy: false }, on);
		expect(ids(live)).toEqual(['open-connectors', 'revoke']);
		expect(item(live, 'revoke').danger).toBe(true);
		item(live, 'revoke').run();
		expect(on.revoke).toHaveBeenCalledOnce();

		const broken = connectorMenu({ broken: true, canRevoke: false, busy: false }, on);
		expect(ids(broken)).toEqual(['reconnect', 'open-connectors']);
		item(broken, 'reconnect').run();
		expect(on.reconnect).toHaveBeenCalledOnce();

		expect(connectorMenu({ broken: false, canRevoke: false, busy: false }, on)).toBeNull();
	});

	it('schedule: plain rows with a checked Enabled and a red Delete', () => {
		const on = handlers('runNow', 'toggleEnabled', 'remove');
		const menu = triggerMenu(
			{ name: 'Morning triage', enabled: true },
			{ running: false, toggling: false, deleting: false },
			on
		);
		expect(headerOf(menu)).toBe('Morning triage');
		expect(ids(menu)).toEqual(['run-now', 'enabled', 'delete']);
		expect(plain(menu)).toBe(true);
		expect(item(menu, 'enabled').checked).toBe(true);
		expect(item(menu, 'delete').danger).toBe(true);
		item(menu, 'run-now').run();
		item(menu, 'enabled').run();
		item(menu, 'delete').run();
		expect(on.runNow).toHaveBeenCalledOnce();
		expect(on.toggleEnabled).toHaveBeenCalledOnce();
		expect(on.remove).toHaveBeenCalledOnce();

		const paused = triggerMenu(
			{ name: 'Morning triage', enabled: false },
			{ running: false, toggling: false },
			on
		);
		expect(item(paused, 'run-now').disabled).toBe(true);
		expect(item(paused, 'enabled').checked).toBe(false);
	});

	it('webhook trigger: Run now and Enabled, no Delete', () => {
		const on = handlers('runNow', 'toggleEnabled');
		const menu = triggerMenu(
			{ name: 'On push', enabled: true },
			{ running: false, toggling: false },
			on
		);
		expect(ids(menu)).toEqual(['run-now', 'enabled']);
	});

	it('snapshot: its label over Restore and a red Delete', () => {
		const on = handlers('restore', 'remove');
		const menu = snapshotMenu({ label: 'before-upgrade', busy: false }, on);
		expect(headerOf(menu)).toBe('before-upgrade');
		expect(ids(menu)).toEqual(['restore', 'delete']);
		expect(item(menu, 'delete').danger).toBe(true);
		item(menu, 'restore').run();
		item(menu, 'delete').run();
		expect(on.restore).toHaveBeenCalledOnce();
		expect(on.remove).toHaveBeenCalledOnce();
	});

	it('MCP server: plain rows for an editable one, no menu for a managed one', () => {
		const on = { ...handlers('toggleEnabled', 'edit', 'remove'), copySecretCommand: spy<[string]>() };
		const server = { name: 'linear', enabled: true, editable: true, missing_secrets: ['LINEAR_KEY'] };
		const menu = mcpServerMenu(server, { disabled: false }, on);
		expect(headerOf(menu)).toBe('linear');
		expect(ids(menu)).toEqual(['enabled', 'edit', 'copy-secrets-command', 'remove']);
		expect(plain(menu)).toBe(true);
		expect(item(menu, 'enabled').checked).toBe(true);
		expect(item(menu, 'remove').danger).toBe(true);
		item(menu, 'copy-secrets-command').run();
		item(menu, 'edit').run();
		item(menu, 'remove').run();
		expect(on.copySecretCommand).toHaveBeenCalledWith('LINEAR_KEY');
		expect(on.edit).toHaveBeenCalledOnce();
		expect(on.remove).toHaveBeenCalledOnce();

		const asleep = mcpServerMenu({ ...server, missing_secrets: [] }, { disabled: true }, on);
		expect(ids(asleep)).toEqual(['enabled', 'edit', 'remove']);
		expect(flat(entries(asleep)).every((row) => row.disabled)).toBe(true);

		expect(mcpServerMenu({ ...server, editable: false }, { disabled: false }, on)).toBeNull();
	});
});
