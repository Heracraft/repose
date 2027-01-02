// The rows of the context menus on the file viewer, the commit pane, the
// terminal, the preview and the machine inspector.
//
// Each function takes the state of the right-click and the handlers the
// component already has, and returns the rows. A row runs the function today's
// button runs, so a row that deletes, restores or shuts down opens the same
// ConfirmDialog. Nothing here holds a DOM node.
import { toast } from 'svelte-sonner';
import {
	SEPARATOR,
	type ContextMenuHeader,
	type ContextMenuInput,
	type ContextMenuItem
} from './contextMenu.svelte';
import { fileBaseName } from './fs';
import type { FsEntry } from './types';

export type MenuRows = ContextMenuInput[];
type Run = () => void | Promise<void>;

/** A file over this size has no Download: the machine refuses it. */
export const MAX_DOWNLOAD_BYTES = 50 * 1024 * 1024;

function row(id: string, label: string, run: Run, extra: Partial<ContextMenuItem> = {}): ContextMenuItem {
	return { type: 'item', id, label, run, ...extra };
}

function header(label: string): ContextMenuHeader {
	return { type: 'header', label };
}

/** Null for a menu of one row: that row is the button the user already has. */
export function menuOrNull(rows: MenuRows): MenuRows | null {
	const count = rows.filter(
		(entry) => entry && (entry.type === 'item' || entry.type === 'submenu')
	).length;
	return count >= 2 ? rows : null;
}

/** Writes to the clipboard and says so. Without a clipboard it does nothing. */
export function copyText(text: string, message?: string): void {
	if (!text || typeof navigator === 'undefined' || !navigator.clipboard?.writeText) return;
	void navigator.clipboard
		.writeText(text)
		.then(() => {
			if (message) toast(message);
		})
		.catch(() => {});
}

function copyPathRow(path: string, icon = true): ContextMenuItem | false {
	return (
		Boolean(path) &&
		row('copy-path', 'Copy path', () => copyText(path, `Copied ${path}`), icon ? { icon: 'copy' } : {})
	);
}

/** "L12", or "L12-20" for a range. */
export function lineDetail(start: number, end?: number): string {
	return end !== undefined && end > start ? `L${start}-${end}` : `L${start}`;
}

// File viewer

export function fileTabMenu(
	tab: { path: string; isPreview: boolean },
	state: { tabCount: number; canShowTree: boolean },
	on: { keepOpen: Run; showInTree: Run; close: Run; closeOthers: Run; closeAll: Run }
): MenuRows {
	return [
		tab.isPreview && row('keep-open', 'Keep open', on.keepOpen, { icon: 'pin' }),
		copyPathRow(tab.path),
		state.canShowTree &&
			row('show-in-tree', 'Show in file tree', on.showInTree, { icon: 'list-tree' }),
		SEPARATOR,
		row('close', 'Close', on.close, { icon: 'x' }),
		row('close-others', 'Close others', on.closeOthers, {
			icon: 'x',
			disabled: state.tabCount < 2
		}),
		row('close-all', 'Close all', on.closeAll, { icon: 'x' })
	];
}

/** A parent folder in the path bar. The last crumb has no menu: Copy path would stand alone. */
export function crumbMenu(path: string, on: { open: Run }): MenuRows | null {
	return menuOrNull([row('open', 'Open', on.open, { icon: 'folder-open' }), copyPathRow(path)]);
}

export function fileTreeEntryMenu(
	entry: FsEntry,
	state: { expanded: boolean },
	on: { open: Run; toggle: Run; openFolder: Run; download: Run }
): MenuRows | 'native' {
	if (entry.blocked) return 'native';
	if (entry.kind === 'dir') {
		return [
			header(entry.name),
			row('toggle', state.expanded ? 'Collapse' : 'Expand', on.toggle, {
				icon: state.expanded ? 'chevron-up' : 'chevron-down'
			}),
			row('open-folder', 'Open folder', on.openFolder, { icon: 'folder-open' }),
			copyPathRow(entry.path)
		];
	}
	return [
		header(entry.name),
		row('open', 'Open', on.open, { icon: 'file' }),
		copyPathRow(entry.path),
		row('download', 'Download', on.download, {
			icon: 'download',
			disabled: entry.size_bytes > MAX_DOWNLOAD_BYTES
		})
	];
}

export function folderEntryMenu(
	entry: FsEntry,
	on: { open: Run; keepOpen: Run; download: Run }
): MenuRows | 'native' {
	if (entry.blocked) return 'native';
	if (entry.kind === 'dir') {
		return [
			header(entry.name),
			row('open', 'Open', on.open, { icon: 'folder-open' }),
			copyPathRow(entry.path)
		];
	}
	return [
		header(entry.name),
		row('open', 'Open', on.open, { icon: 'file' }),
		row('keep-open', 'Keep open', on.keepOpen, { icon: 'pin' }),
		copyPathRow(entry.path),
		row('download', 'Download', on.download, {
			icon: 'download',
			disabled: entry.size_bytes > MAX_DOWNLOAD_BYTES
		})
	];
}

export function galleryCardMenu(
	entry: FsEntry,
	state: { thumbLoaded: boolean },
	on: { open: Run; view: Run; download: Run }
): MenuRows {
	return [
		header(entry.name),
		row('open', 'Open', on.open, { icon: 'image' }),
		state.thumbLoaded && row('view', 'View', on.view, { icon: 'maximize' }),
		copyPathRow(entry.path),
		row('download', 'Download', on.download, {
			icon: 'download',
			disabled: entry.size_bytes > MAX_DOWNLOAD_BYTES
		})
	];
}

export type FolderSortKey = 'name' | 'size' | 'mtime';

/** The folder itself: blank space and the table head. A checked row is here, so no row has an icon. */
export function folderMenu(
	state: { path: string; hasParent: boolean; showHidden: boolean; sortKey: FolderSortKey },
	on: { openParent: Run; refresh?: Run; toggleHidden: Run; sortBy: (key: FolderSortKey) => void }
): MenuRows {
	const sort = (key: FolderSortKey, label: string): ContextMenuItem =>
		row(`sort-${key}`, label, () => on.sortBy(key), { checked: state.sortKey === key });
	return [
		state.hasParent && row('open-parent', 'Open parent folder', on.openParent),
		on.refresh && row('refresh', 'Refresh', on.refresh),
		copyPathRow(state.path, false),
		SEPARATOR,
		row('show-hidden', 'Show hidden files', on.toggleHidden, { checked: state.showHidden }),
		{
			type: 'submenu',
			id: 'sort-by',
			label: 'Sort by',
			items: [sort('name', 'Name'), sort('size', 'Size'), sort('mtime', 'Modified')]
		}
	];
}

/** A menu on text: no icons. In a diff with nothing selected one row is left, so no menu. */
export function codeViewMenu(
	state: {
		mode: 'code' | 'diff';
		selection: string;
		/** The line under the pointer. */
		line: number | null;
		/** The lines picked in the gutter, or the ones the link asked for. */
		range: { start: number; end: number } | null;
		wrap: boolean;
	},
	on: {
		quote: (start: number, end?: number) => void;
		copyReference: (start: number, end?: number) => void;
		clearSelection: Run;
		toggleWrap?: Run;
		copyFile?: Run;
		download?: Run;
	}
): MenuRows | null {
	const copy =
		Boolean(state.selection) &&
		row('copy', 'Copy', () => copyText(state.selection), { shortcut: '⌘C' });
	const wrap =
		on.toggleWrap && row('wrap', 'Wrap lines', on.toggleWrap, { checked: state.wrap });
	if (state.mode === 'diff') return menuOrNull([copy, wrap]);

	const start = state.range?.start ?? state.line;
	const end = state.range && state.range.end > state.range.start ? state.range.end : undefined;
	const lines: MenuRows =
		start === null
			? []
			: [
					row('quote', 'Quote in message', () => on.quote(start, end), {
						detail: lineDetail(start, end)
					}),
					row('copy-reference', 'Copy reference', () => on.copyReference(start, end), {
						detail: lineDetail(start, end)
					})
				];
	return menuOrNull([
		copy,
		...lines,
		state.range && row('clear-selection', 'Clear selection', on.clearSelection),
		SEPARATOR,
		wrap,
		on.copyFile && row('copy-file', 'Copy file', on.copyFile),
		on.download && row('download', 'Download', on.download)
	]);
}

export function imageStageMenu(
	state: { path: string; canView: boolean },
	on: { view: Run; download?: Run }
): MenuRows | null {
	return menuOrNull([
		state.canView && row('view', 'View', on.view, { icon: 'maximize' }),
		copyPathRow(state.path),
		on.download && row('download', 'Download', on.download, { icon: 'download' })
	]);
}

export function jsonNodeMenu(
	state: { value: unknown; expandable: boolean; open: boolean },
	on: { copyPath: Run; toggle: Run; expandAll: Run; collapseAll: Run }
): MenuRows {
	return [
		row('copy-path', 'Copy path', on.copyPath, { icon: 'copy' }),
		row('copy-value', 'Copy value', () => copyText(jsonText(state.value), 'Copied'), {
			icon: 'copy'
		}),
		state.expandable &&
			row('toggle', state.open ? 'Collapse' : 'Expand', on.toggle, {
				icon: state.open ? 'chevron-up' : 'chevron-down'
			}),
		SEPARATOR,
		row('expand-all', 'Expand all', on.expandAll, { icon: 'chevrons-up-down' }),
		row('collapse-all', 'Collapse all', on.collapseAll, { icon: 'chevrons-down-up' })
	];
}

function jsonText(value: unknown): string {
	return JSON.stringify(value, null, 2) ?? String(value);
}

/** `cell` is null on the row-number column, which leaves one row and so no menu. */
export function csvCellMenu(state: { cell: string | null; row: readonly string[] }): MenuRows | null {
	const cell = state.cell;
	const line = state.row.join('\t');
	return menuOrNull([
		cell !== null &&
			row('copy-cell', 'Copy cell', () => copyText(cell, 'Copied'), {
				icon: 'copy',
				disabled: cell === ''
			}),
		row('copy-row', 'Copy row', () => copyText(line, 'Copied'), {
			icon: 'copy',
			disabled: line.trim() === ''
		})
	]);
}

// Commit pane

export function commitFileMenu(
	state: { path: string; collapsed: boolean; fileCount: number; allCollapsed: boolean },
	on: { toggle: Run; toggleAll: Run }
): MenuRows {
	return [
		header(fileBaseName(state.path)),
		copyPathRow(state.path),
		row('toggle', state.collapsed ? 'Expand' : 'Collapse', on.toggle, {
			icon: state.collapsed ? 'chevron-down' : 'chevron-up'
		}),
		SEPARATOR,
		state.fileCount > 1 &&
			row('toggle-all', state.allCollapsed ? 'Expand all' : 'Collapse all', on.toggleAll, {
				icon: state.allCollapsed ? 'chevrons-up-down' : 'chevrons-down-up'
			})
	];
}

export type DiffLayout = 'unified' | 'split';

export function commitDiffMenu(
	state: { selection: string; wrap: boolean; layout: DiffLayout },
	on: { toggleWrap: Run; setLayout: (layout: DiffLayout) => void }
): MenuRows {
	const layout = (value: DiffLayout, label: string): ContextMenuItem =>
		row(`layout-${value}`, label, () => on.setLayout(value), { checked: state.layout === value });
	return [
		Boolean(state.selection) &&
			row('copy', 'Copy', () => copyText(state.selection), { shortcut: '⌘C' }),
		row('wrap', 'Wrap lines', on.toggleWrap, { checked: state.wrap }),
		{
			type: 'submenu',
			id: 'layout',
			label: 'Layout',
			items: [layout('unified', 'Unified'), layout('split', 'Split')]
		}
	];
}

// Terminal

/** What the menu reads of an xterm. */
export interface TerminalMenuTarget {
	hasSelection(): boolean;
	selectAll(): void;
	clear(): void;
	modes: { readonly mouseTrackingMode: string };
}

/**
 * A menu on text: no icons. Null while the program in the terminal has the
 * mouse (tmux, vim, htop): the click is theirs.
 */
export function terminalCanvasMenu(
	term: TerminalMenuTarget | undefined,
	state: { canPaste: boolean; canNewShell: boolean; maximized: boolean },
	on: { copy: Run; paste: Run; newShell: Run; toggleMaximized: Run; hide: Run; close: Run }
): MenuRows | null {
	if (!term || term.modes.mouseTrackingMode !== 'none') return null;
	return [
		row('copy', 'Copy', on.copy, { shortcut: '⌘C', disabled: !term.hasSelection() }),
		state.canPaste && row('paste', 'Paste', on.paste, { shortcut: '⌘V' }),
		row('select-all', 'Select all', () => term.selectAll()),
		SEPARATOR,
		row('clear', 'Clear', () => term.clear()),
		SEPARATOR,
		row('new-terminal', 'New terminal', on.newShell, { disabled: !state.canNewShell }),
		row(
			'toggle-fill',
			state.maximized ? 'Restore the panel' : 'Fill the window',
			on.toggleMaximized
		),
		row('hide', 'Hide terminal', on.hide, { shortcut: '⌘J' }),
		row('close', 'Close terminal', on.close)
	];
}

export function terminalTabMenu(
	state: {
		cwd: string;
		/** The tab runs a saved script. */
		scriptRunning: boolean;
		port?: number;
		starting: boolean;
		canNewShell: boolean;
	},
	on: { restart: Run; preview: Run; newShell: Run; close: Run }
): MenuRows {
	return [
		state.scriptRunning &&
			row('restart', 'Restart', on.restart, { icon: 'refresh', disabled: state.starting }),
		state.port !== undefined &&
			row('preview', 'Preview', on.preview, { icon: 'globe', detail: `:${state.port}` }),
		copyPathRow(state.cwd),
		SEPARATOR,
		row('new-terminal', 'New terminal', on.newShell, {
			icon: 'plus',
			disabled: !state.canNewShell
		}),
		row('close', 'Close', on.close, { icon: 'x' })
	];
}

export function terminalHeadMenu(
	state: { canNewShell: boolean; scriptsSupported: boolean; maximized: boolean },
	on: { newShell: Run; openScripts: Run; toggleMaximized: Run; hide: Run }
): MenuRows {
	return [
		row('new-terminal', 'New terminal', on.newShell, {
			icon: 'plus',
			disabled: !state.canNewShell
		}),
		state.scriptsSupported && row('scripts', 'Scripts', on.openScripts, { icon: 'scripts' }),
		row(
			'toggle-fill',
			state.maximized ? 'Restore the panel' : 'Fill the window',
			on.toggleMaximized,
			{ icon: state.maximized ? 'minimize' : 'maximize' }
		),
		row('hide', 'Hide terminal', on.hide, { icon: 'x', shortcut: '⌘J' })
	];
}

export function savedScriptMenu(
	script: { name: string; command: string },
	state: { running: boolean },
	on: { run: Run; restart: Run; edit: Run }
): MenuRows {
	return [
		header(script.name),
		row('run', state.running ? 'Show' : 'Run', on.run, { icon: 'play' }),
		state.running && row('restart', 'Restart', on.restart, { icon: 'refresh' }),
		row('edit', 'Edit', on.edit, { icon: 'edit' }),
		row('copy-command', 'Copy command', () => copyText(script.command, 'Copied'), {
			icon: 'copy'
		})
	];
}

export function detectedScriptMenu(
	script: { name: string },
	on: { run: Run; save: Run }
): MenuRows {
	return [
		header(script.name),
		row('run', 'Run', on.run, { icon: 'play' }),
		row('save', 'Save as script', on.save, { icon: 'plus' })
	];
}

// Preview

export type PreviewViewport = 'fill' | 'desktop' | 'mobile';

/** No Copy URL: the preview address is signed and stops working. */
export function previewMenu(
	state: {
		/** An app shows in the frame. */
		live: boolean;
		canOpenExternal: boolean;
		capturing: boolean;
		reloadDisabled: boolean;
		viewport: PreviewViewport;
		canStop: boolean;
		stopping: boolean;
	},
	on: {
		reload: Run;
		openExternal: Run;
		askWithScreenshot: Run;
		setViewport: (viewport: PreviewViewport) => void;
		openBrowser: Run;
		stop: Run;
	}
): MenuRows {
	const size = (value: PreviewViewport, label: string): ContextMenuItem =>
		row(`viewport-${value}`, label, () => on.setViewport(value), {
			checked: state.viewport === value
		});
	return [
		row('reload', 'Reload', on.reload, { icon: 'refresh', disabled: state.reloadDisabled }),
		state.live &&
			state.canOpenExternal &&
			row('open-new-tab', 'Open in new tab', on.openExternal, { icon: 'external' }),
		state.live &&
			row('ask-screenshot', 'Ask with screenshot', on.askWithScreenshot, {
				icon: 'camera',
				disabled: state.capturing
			}),
		SEPARATOR,
		state.live && {
			type: 'submenu',
			id: 'viewport',
			label: 'Viewport',
			icon: 'monitor',
			items: [
				size('fill', 'Fit width'),
				size('desktop', 'Desktop 1440px'),
				size('mobile', 'Mobile 390px')
			]
		},
		row('open-browser', 'Open in Browser', on.openBrowser, { icon: 'compass' }),
		state.canStop &&
			row('stop-server', 'Stop server', on.stop, {
				icon: 'stop',
				danger: true,
				disabled: state.stopping
			})
	];
}

/** A port that cannot be stopped has Open alone, which is the row itself: no menu. */
export function previewPortMenu(
	port: number,
	state: { canStop: boolean; stopping: boolean },
	on: { open: Run; stop: Run }
): MenuRows | null {
	return menuOrNull([
		header(`:${port}`),
		row('open', 'Open', on.open, { icon: 'globe' }),
		state.canStop &&
			row('stop-server', 'Stop server', on.stop, {
				icon: 'stop',
				danger: true,
				disabled: state.stopping
			})
	]);
}

// Machine inspector

export function machineHeaderMenu(
	state: {
		isLocal: boolean;
		isAwake: boolean;
		isResting: boolean;
		isStopped: boolean;
		/** Today's overflow menu shows Pause, Restart and Shut down. */
		showPower: boolean;
		/** It has a size, and one that can be changed now. */
		canChangeSize: boolean;
		busy: boolean;
		/** "Thaw" or "Resume". */
		wakeVerb: string;
	},
	on: {
		freeze: Run;
		wake: Run;
		start: Run;
		pause: Run;
		restart: Run;
		changeSize: Run;
		copySsh: Run;
		snapshots: Run;
		automations: Run;
		shutDown: Run;
	}
): MenuRows {
	const power = !state.isLocal;
	const busy = { disabled: state.busy };
	return [
		power && state.isAwake && row('freeze', 'Freeze', on.freeze, { icon: 'snowflake', ...busy }),
		power &&
			!state.isAwake &&
			state.isResting &&
			row('wake', state.wakeVerb, on.wake, { icon: 'play', ...busy }),
		power &&
			!state.isAwake &&
			!state.isResting &&
			state.isStopped &&
			row('start', 'Start', on.start, { icon: 'play', ...busy }),
		state.showPower && state.isAwake && row('pause', 'Pause', on.pause, { icon: 'pause', ...busy }),
		state.showPower && row('restart', 'Restart', on.restart, { icon: 'refresh', ...busy }),
		state.canChangeSize &&
			row('change-size', 'Change size…', on.changeSize, { icon: 'sliders', ...busy }),
		SEPARATOR,
		row('copy-ssh', 'Copy SSH command', on.copySsh, { icon: 'copy' }),
		row('snapshots', 'Snapshots', on.snapshots, { icon: 'camera' }),
		row('automations', 'Automations', on.automations, { icon: 'bolt' }),
		state.showPower &&
			(state.isAwake || state.isResting) &&
			row('shut-down', 'Shut down', on.shutDown, { icon: 'power', danger: true, ...busy })
	];
}

/** `path` is empty for a repository that is not a folder on the machine: Browse files alone, so no menu. */
export function repositoryMenu(path: string, on: { browse: Run }): MenuRows | null {
	return menuOrNull([
		row('browse', 'Browse files', on.browse, { icon: 'folder-open' }),
		copyPathRow(path)
	]);
}

export function connectorMenu(
	state: { broken: boolean; canRevoke: boolean; busy: boolean },
	on: { reconnect: Run; openConnectors: Run; revoke: Run }
): MenuRows | null {
	return menuOrNull([
		state.broken && row('reconnect', 'Reconnect', on.reconnect, { icon: 'refresh' }),
		row('open-connectors', 'Open connectors', on.openConnectors, { icon: 'external' }),
		state.canRevoke &&
			row('revoke', 'Revoke', on.revoke, { icon: 'ban', danger: true, disabled: state.busy })
	]);
}

/**
 * A schedule, or a webhook trigger (no `remove`). Enabled is a checked row, so
 * no row has an icon.
 */
export function triggerMenu(
	trigger: { name: string; enabled: boolean },
	state: { running: boolean; toggling: boolean; deleting?: boolean },
	on: { runNow: Run; toggleEnabled: Run; remove?: Run }
): MenuRows {
	return [
		header(trigger.name),
		row('run-now', 'Run now', on.runNow, { disabled: state.running || !trigger.enabled }),
		row('enabled', 'Enabled', on.toggleEnabled, {
			checked: trigger.enabled,
			disabled: state.toggling
		}),
		on.remove &&
			row('delete', 'Delete', on.remove, { danger: true, disabled: state.deleting === true })
	];
}

export function snapshotMenu(
	state: { label: string; busy: boolean },
	on: { restore: Run; remove: Run }
): MenuRows {
	return [
		header(state.label),
		row('restore', 'Restore', on.restore, { icon: 'history', disabled: state.busy }),
		row('delete', 'Delete', on.remove, { icon: 'trash', danger: true, disabled: state.busy })
	];
}

/** Null for a server Repose manages. Enabled is a checked row, so no row has an icon. */
export function mcpServerMenu(
	server: { name: string; enabled: boolean; editable: boolean; missing_secrets?: string[] },
	state: { disabled: boolean },
	on: { toggleEnabled: Run; edit: Run; copySecretCommand: (secret: string) => void; remove: Run }
): MenuRows | null {
	if (!server.editable) return null;
	const missing = server.missing_secrets?.[0];
	const off = { disabled: state.disabled };
	return [
		header(server.name),
		row('enabled', 'Enabled', on.toggleEnabled, { checked: server.enabled, ...off }),
		row('edit', 'Edit', on.edit, off),
		missing !== undefined &&
			row('copy-secrets-command', 'Copy secrets command', () => on.copySecretCommand(missing), off),
		row('remove', 'Remove', on.remove, { danger: true, ...off })
	];
}
