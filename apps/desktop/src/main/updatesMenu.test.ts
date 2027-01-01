import { afterEach, describe, expect, it, vi } from 'vitest';

interface TemplateItem {
	label?: string;
	role?: string;
	accelerator?: string;
	click?: () => void;
	submenu?: TemplateItem[];
}

const built = vi.hoisted(() => ({ templates: [] as TemplateItem[][] }));

vi.mock('electron', () => {
	class Tray {
		setToolTip(): void {}
		setTitle(): void {}
		setImage(): void {}
		setContextMenu(): void {}
		on(): void {}
	}
	return {
		app: { name: 'Repose', quit: () => {} },
		Menu: {
			buildFromTemplate: (template: TemplateItem[]) => {
				built.templates.push(template);
				return template;
			}
		},
		Tray,
		nativeImage: { createEmpty: () => ({}), createFromPath: () => ({ setTemplateImage: () => {} }) },
		nativeTheme: { shouldUseDarkColors: false, on: () => {}, removeListener: () => {} }
	};
});

import { buildApplicationMenu } from './menu';
import { DesktopTray } from './tray';

function clickEvery(items: TemplateItem[]): void {
	for (const item of items) {
		item.click?.();
		if (item.submenu) clickEvery(item.submenu);
	}
}

const realPlatform = process.platform;

describe('Updates & version entry points', () => {
	afterEach(() => {
		Object.defineProperty(process, 'platform', { value: realPlatform });
		built.templates.length = 0;
		delete process.env.REPOSE_DESKTOP_NO_TRAY;
		delete process.env.REPOSE_DESKTOP_HEADLESS;
	});

	it('gives the macOS app menu one item that opens the dialog', () => {
		Object.defineProperty(process, 'platform', { value: 'darwin' });
		const openUpdates = vi.fn();
		const sendAction = vi.fn();
		buildApplicationMenu({ sendAction, openNewBrowserPopout: () => {}, openUpdates });
		clickEvery(built.templates[0]);
		expect(openUpdates).toHaveBeenCalledTimes(1);
		expect(sendAction).not.toHaveBeenCalledWith('open-updates');
	});

	it('leaves the menu as it was when no handler is given', () => {
		Object.defineProperty(process, 'platform', { value: 'darwin' });
		buildApplicationMenu({ sendAction: () => {}, openNewBrowserPopout: () => {} });
		const withHandler = (() => {
			buildApplicationMenu({
				sendAction: () => {},
				openNewBrowserPopout: () => {},
				openUpdates: () => {}
			});
			return built.templates[1][0].submenu?.length ?? 0;
		})();
		expect(withHandler).toBeGreaterThan(built.templates[0][0].submenu?.length ?? 0);
	});

	it('gives the tray one item that opens the dialog', () => {
		const openUpdates = vi.fn();
		const tray = new DesktopTray('/nonexistent/assets', {
			toggleWindow: () => {},
			focusMachine: () => {},
			openExternal: () => {},
			toggleBridge: () => {},
			checkForUpdates: () => {},
			openUpdates,
			quit: () => {}
		});
		tray.init();
		expect(built.templates.length).toBeGreaterThan(0);
		clickEvery(built.templates[built.templates.length - 1]);
		expect(openUpdates).toHaveBeenCalledTimes(1);
	});

	it('wires macOS Cmd+Q quit role, Cmd+Shift+B App Preview parity, and forceReload in the application menu', () => {
		Object.defineProperty(process, 'platform', { value: 'darwin' });
		const sendAction = vi.fn();
		buildApplicationMenu({ sendAction, openNewBrowserPopout: () => {} });
		const menu = built.templates[0];

		const appSubmenu = menu[0]?.submenu ?? [];
		expect(appSubmenu.some((item) => item.role === 'quit')).toBe(true);

		const viewMenu = menu.find((item) => item.label === 'View')?.submenu ?? [];
		const shiftB = viewMenu.find((item) => item.accelerator === 'CmdOrCtrl+Shift+B');
		expect(shiftB?.label).toBe('Toggle App Preview');
		shiftB?.click?.();
		expect(sendAction).toHaveBeenCalledWith('open-preview');

		const machineBrowser = viewMenu.find((item) => item.label === 'Toggle Machine Browser');
		expect(machineBrowser).toBeDefined();
		expect(machineBrowser?.accelerator).toBeUndefined();
		machineBrowser?.click?.();
		expect(sendAction).toHaveBeenCalledWith('open-browser');

		expect(viewMenu.some((item) => item.role === 'forceReload')).toBe(true);
	});
});
