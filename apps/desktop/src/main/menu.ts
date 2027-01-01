import { app, Menu, type BrowserWindow, type Input, type MenuItemConstructorOptions } from 'electron';
import type { UpdateChannel } from './ota/manifest';
import type { OtaUpdateStatus } from './ota/updater';

export interface AppMenuHandlers {
	sendAction: (action: string) => void;
	openNewBrowserPopout: () => void;
	checkForUpdates?: () => void;
	applyUpdate?: () => void;
	setUpdateChannel?: (channel: UpdateChannel) => void;
	copyDiagnosticInfo?: () => void;
	/** Opens the in-app Updates & version dialog. */
	openUpdates?: () => void;
	updateStatus?: OtaUpdateStatus | null;
}

export type NonMacShortcutCommand =
	| { kind: 'action'; action: string }
	| { kind: 'popout-browser' }
	| { kind: 'reload'; ignoreCache: boolean }
	| { kind: 'toggle-devtools' }
	| { kind: 'toggle-fullscreen' }
	| { kind: 'zoom'; delta: 'in' | 'out' | 'reset' }
	| { kind: 'quit' };

/**
 * Matches desktop shortcuts that would otherwise live in the application menu
 * on Linux/Windows where the menu bar is completely removed (`Menu.setApplicationMenu(null)`).
 * Renderer-owned shortcuts (`Ctrl+K`, `Ctrl+B`, `Ctrl+Shift+B`, `Ctrl+Shift+I`, `Ctrl+F`)
 * remain in `shortcuts.ts` so they never double-fire and properly respect terminal focus.
 */
export function matchNonMacShortcut(
	input: Pick<Input, 'type' | 'key' | 'control' | 'meta' | 'alt' | 'shift'>
): NonMacShortcutCommand | null {
	if (input.type !== 'keyDown') return null;

	if (!input.control && !input.meta && !input.alt && !input.shift) {
		if (input.key === 'F11') return { kind: 'toggle-fullscreen' };
		if (input.key === 'F12') return { kind: 'toggle-devtools' };
		return null;
	}

	if (!input.control || input.alt || input.meta) return null;

	const key = input.key.toLowerCase();
	if (!input.shift) {
		switch (key) {
			case 'n':
				return { kind: 'action', action: 'new-thread' };
			case 't':
				return { kind: 'popout-browser' };
			case '1':
				return { kind: 'action', action: 'switch-machine-1' };
			case '2':
				return { kind: 'action', action: 'switch-machine-2' };
			case '3':
				return { kind: 'action', action: 'switch-machine-3' };
			case '4':
				return { kind: 'action', action: 'switch-machine-4' };
			case 'r':
				return { kind: 'reload', ignoreCache: false };
			case 'q':
				return { kind: 'quit' };
			case '=':
			case '+':
				return { kind: 'zoom', delta: 'in' };
			case '-':
				return { kind: 'zoom', delta: 'out' };
			case '0':
				return { kind: 'zoom', delta: 'reset' };
		}
	} else if (key === 'r') {
		return { kind: 'reload', ignoreCache: true };
	}

	return null;
}

export function installNonMacShortcuts(win: BrowserWindow, handlers: AppMenuHandlers): void {
	win.webContents.on('before-input-event', (event, input) => {
		const cmd = matchNonMacShortcut(input);
		if (!cmd) return;
		event.preventDefault();
		switch (cmd.kind) {
			case 'action':
				handlers.sendAction(cmd.action);
				break;
			case 'popout-browser':
				handlers.openNewBrowserPopout();
				break;
			case 'reload':
				if (cmd.ignoreCache) {
					win.webContents.reloadIgnoringCache();
				} else {
					win.webContents.reload();
				}
				break;
			case 'toggle-devtools':
				win.webContents.toggleDevTools();
				break;
			case 'toggle-fullscreen':
				win.setFullScreen(!win.isFullScreen());
				break;
			case 'zoom': {
				const cur = win.webContents.getZoomLevel();
				if (cmd.delta === 'reset') win.webContents.setZoomLevel(0);
				else if (cmd.delta === 'in') win.webContents.setZoomLevel(Math.min(cur + 0.5, 4));
				else win.webContents.setZoomLevel(Math.max(cur - 0.5, -4));
				break;
			}
			case 'quit':
				app.quit();
				break;
		}
	});
}

export function buildApplicationMenu(handlers: AppMenuHandlers): Menu {
	const isMac = process.platform === 'darwin';

	const upd = handlers.updateStatus;
	const macUpdateItems: MenuItemConstructorOptions[] = [];
	if (handlers.openUpdates) {
		macUpdateItems.push({
			label: 'Updates & Version…',
			click: () => handlers.openUpdates?.()
		});
	}
	if (handlers.checkForUpdates || handlers.applyUpdate) {
		if (upd?.phase === 'ready' && handlers.applyUpdate) {
			macUpdateItems.push({
				label: `Update Ready (${upd.latestVersion ?? ''}) · Restart`,
				click: () => handlers.applyUpdate?.()
			});
		} else if (handlers.checkForUpdates) {
			macUpdateItems.push({
				label: upd?.phase === 'checking' ? 'Checking for Updates…' : 'Check for Updates…',
				enabled: upd?.phase !== 'checking' && upd?.phase !== 'downloading',
				click: () => handlers.checkForUpdates?.()
			});
		}
		if (handlers.setUpdateChannel) {
			const curChan = upd?.channel ?? 'stable';
			macUpdateItems.push({
				label: 'Update Channel',
				submenu: [
					{
						label: 'Stable',
						type: 'radio',
						checked: curChan === 'stable',
						click: () => handlers.setUpdateChannel?.('stable')
					},
					{
						label: 'Nightly',
						type: 'radio',
						checked: curChan === 'nightly',
						click: () => handlers.setUpdateChannel?.('nightly')
					}
				]
			});
		}
	}
	if (handlers.copyDiagnosticInfo) {
		macUpdateItems.push({
			label: 'Copy Diagnostic Info',
			click: () => handlers.copyDiagnosticInfo?.()
		});
	}

	const template: MenuItemConstructorOptions[] = [
		...(isMac
			? [
					{
						label: app.name,
						submenu: [
							{ role: 'about' as const },
							...(macUpdateItems.length > 0
								? [{ type: 'separator' as const }, ...macUpdateItems]
								: []),
							{ type: 'separator' as const },
							{ role: 'services' as const },
							{ type: 'separator' as const },
							{ role: 'hide' as const },
							{ role: 'hideOthers' as const },
							{ role: 'unhide' as const },
							{ type: 'separator' as const },
							{ role: 'quit' as const }
						]
					}
				]
			: []),
		{
			label: 'File',
			submenu: [
				{
					label: 'New Thread',
					accelerator: 'CmdOrCtrl+N',
					click: () => handlers.sendAction('new-thread')
				},
				{
					label: 'Command Palette',
					accelerator: 'CmdOrCtrl+K',
					click: () => handlers.sendAction('open-palette')
				},
				{ type: 'separator' },
				{
					label: 'Pop Out Internal Browser',
					accelerator: 'CmdOrCtrl+T',
					click: () => handlers.openNewBrowserPopout()
				},
				{ type: 'separator' },
				isMac ? { role: 'close' } : { role: 'quit' }
			]
		},
		{
			label: 'Edit',
			submenu: [
				{ role: 'undo' },
				{ role: 'redo' },
				{ type: 'separator' },
				{ role: 'cut' },
				{ role: 'copy' },
				{ role: 'paste' },
				{ role: 'selectAll' }
			]
		},
		{
			label: 'View',
			submenu: [
				{
					label: 'Toggle Sidebar',
					accelerator: 'CmdOrCtrl+B',
					click: () => handlers.sendAction('toggle-rail')
				},
				{
					label: 'Toggle App Preview',
					accelerator: 'CmdOrCtrl+Shift+B',
					click: () => handlers.sendAction('open-preview')
				},
				{
					label: 'Toggle Machine Browser',
					click: () => handlers.sendAction('open-browser')
				},
				{
					label: 'Toggle Machine Inspector',
					accelerator: 'CmdOrCtrl+Shift+I',
					click: () => handlers.sendAction('open-machine')
				},
				{
					label: 'Toggle Theme',
					click: () => handlers.sendAction('toggle-theme')
				},
				{ type: 'separator' },
				{ role: 'reload' },
				{ role: 'forceReload' },
				{ role: 'toggleDevTools' },
				{ type: 'separator' },
				{ role: 'resetZoom' },
				{ role: 'zoomIn' },
				{ role: 'zoomOut' },
				{ type: 'separator' },
				{ role: 'togglefullscreen' }
			]
		},
		{
			label: 'Machines',
			submenu: [
				{
					label: 'Machine 1',
					accelerator: 'CmdOrCtrl+1',
					click: () => handlers.sendAction('switch-machine-1')
				},
				{
					label: 'Machine 2',
					accelerator: 'CmdOrCtrl+2',
					click: () => handlers.sendAction('switch-machine-2')
				},
				{
					label: 'Machine 3',
					accelerator: 'CmdOrCtrl+3',
					click: () => handlers.sendAction('switch-machine-3')
				},
				{
					label: 'Machine 4',
					accelerator: 'CmdOrCtrl+4',
					click: () => handlers.sendAction('switch-machine-4')
				}
			]
		},
		{
			label: 'Window',
			submenu: [
				{ role: 'minimize' },
				{ role: 'zoom' },
				...(isMac
					? [{ type: 'separator' as const }, { role: 'front' as const }]
					: [{ role: 'close' as const }])
			]
		}
	];

	return Menu.buildFromTemplate(template);
}
