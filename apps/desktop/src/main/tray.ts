import fs from 'node:fs';
import path from 'node:path';
import {
	Menu,
	nativeImage,
	nativeTheme,
	Tray,
	type MenuItemConstructorOptions
} from 'electron';
import type { UpdateChannel } from './ota/manifest';
import type { OtaUpdateStatus } from './ota/updater';

export interface TrayMachineSummary {
	slug: string;
	name: string;
	state: string;
	resting?: { tier?: string } | null;
	bridge_active?: boolean;
	pending_asks?: number;
}

export interface TrayForwardSummary {
	id: string;
	machine: string;
	guest_port: number;
	laptop_port: number;
	process?: string;
	url: string;
}

export interface TrayState {
	needsYouCount: number;
	machines: TrayMachineSummary[];
	forwards: TrayForwardSummary[];
	updateStatus?: OtaUpdateStatus | null;
}

export interface TrayCallbacks {
	toggleWindow: () => void;
	focusMachine: (slug: string) => void;
	openExternal: (url: string) => void;
	toggleBridge: (slug: string, active: boolean) => void;
	checkForUpdates?: () => void;
	applyUpdate?: () => void;
	setUpdateChannel?: (channel: UpdateChannel) => void;
	copyDiagnosticInfo?: () => void;
	/** Opens the in-app Updates & version dialog. */
	openUpdates?: () => void;
	quit: () => void;
}

export interface ResolvedTrayIcon {
	path: string;
	isTemplate: boolean;
}

/**
 * Selects the adaptive tray icon asset for the current OS & panel theme:
 * - macOS: monochrome alpha-only `trayTemplate.png` (Electron auto-loads `@2x`)
 *   with `setTemplateImage(true)`.
 * - Linux: `tray-light.png` (`#f3f3f1`) on dark panels (`shouldUseDarkColors=true`)
 *   and `tray-dark.png` (`#181817`) on light panels (`shouldUseDarkColors=false`).
 */
export function resolveTrayIconSpec(
	assetsDir: string,
	platform: NodeJS.Platform = process.platform,
	shouldUseDarkColors = true
): ResolvedTrayIcon {
	if (platform === 'darwin') {
		const tpl = path.join(assetsDir, 'trayTemplate.png');
		if (fs.existsSync(tpl)) {
			return { path: tpl, isTemplate: true };
		}
	} else {
		const preferred = path.join(
			assetsDir,
			shouldUseDarkColors ? 'tray-light.png' : 'tray-dark.png'
		);
		if (fs.existsSync(preferred)) {
			return { path: preferred, isTemplate: false };
		}
	}
	return {
		path: path.join(assetsDir, 'icon.png'),
		isTemplate: platform === 'darwin'
	};
}

export class DesktopTray {
	private tray: Tray | null = null;
	private state: TrayState = {
		needsYouCount: 0,
		machines: [],
		forwards: [],
		updateStatus: null
	};
	private readonly assetsDir: string;
	private themeListenerAttached = false;
	private readonly onNativeThemeUpdated = () => {
		this.applyTrayIcon();
	};

	constructor(
		iconOrAssetsPath: string,
		private readonly callbacks: TrayCallbacks
	) {
		// Accept either the assets directory or a file path inside assets/ (e.g. assets/icon.png).
		this.assetsDir = iconOrAssetsPath.endsWith('.png') || iconOrAssetsPath.endsWith('.svg')
			? path.dirname(iconOrAssetsPath)
			: iconOrAssetsPath;
	}

	private loadTrayImage(): Electron.NativeImage {
		const spec = resolveTrayIconSpec(
			this.assetsDir,
			process.platform,
			nativeTheme.shouldUseDarkColors
		);
		if (!fs.existsSync(spec.path)) {
			return nativeImage.createEmpty();
		}
		const img = nativeImage.createFromPath(spec.path);
		if (spec.isTemplate) {
			img.setTemplateImage(true);
		}
		return img;
	}

	private applyTrayIcon(): void {
		if (!this.tray) return;
		try {
			this.tray.setImage(this.loadTrayImage());
		} catch {
			// Ignore icon swap errors on minimal window managers.
		}
	}

	init(): void {
		if (process.env.REPOSE_DESKTOP_NO_TRAY === '1' || process.env.REPOSE_DESKTOP_HEADLESS === '1') {
			return;
		}
		try {
			const img = this.loadTrayImage();
			this.tray = new Tray(img);
			this.tray.setToolTip('Repose');
			this.tray.on('click', () => this.callbacks.toggleWindow());
			if (process.platform !== 'darwin' && !this.themeListenerAttached) {
				nativeTheme.on('updated', this.onNativeThemeUpdated);
				this.themeListenerAttached = true;
			}
			this.rebuildMenu();
		} catch {
			// Tray is optional on minimal Linux window managers / headless environments.
			this.tray = null;
		}
	}

	update(patch: Partial<TrayState>): void {
		this.state = { ...this.state, ...patch };
		if (this.tray) {
			const badge = this.state.needsYouCount > 0 ? ` (${this.state.needsYouCount})` : '';
			this.tray.setToolTip(`Repose${badge}`);
			if (process.platform === 'darwin') {
				this.tray.setTitle(this.state.needsYouCount > 0 ? String(this.state.needsYouCount) : '');
			}
			this.rebuildMenu();
		}
	}

	private rebuildMenu(): void {
		if (!this.tray) return;
		const running = this.state.machines.filter((m) => m.state === 'running' && !m.resting);
		const primary = running[0] ?? this.state.machines[0];

		const items: MenuItemConstructorOptions[] = [
			{
				label:
					this.state.needsYouCount > 0
						? `Repose · ${this.state.needsYouCount} needs you`
						: `Repose · ${running.length} running`,
				enabled: false
			},
			{ type: 'separator' }
		];

		if (this.state.machines.length > 0) {
			for (const m of this.state.machines.slice(0, 6)) {
				const tag = m.resting?.tier
					? ` (${m.resting.tier})`
					: m.state !== 'running'
						? ` (${m.state})`
						: '';
				items.push({
					label: `${m.name}${tag}`,
					click: () => this.callbacks.focusMachine(m.slug)
				});
			}
			items.push({ type: 'separator' });
		}

		if (this.state.forwards.length > 0) {
			items.push({ label: 'Forwarded ports', enabled: false });
			for (const fwd of this.state.forwards.slice(0, 8)) {
				const proc = fwd.process ? ` · ${fwd.process}` : '';
				items.push({
					label: `Open ${fwd.url}${proc}`,
					click: () => this.callbacks.openExternal(fwd.url)
				});
			}
			items.push({ type: 'separator' });
		}

		if (primary && primary.state === 'running' && !primary.resting) {
			const active = Boolean(primary.bridge_active);
			items.push({
				label: active
					? `Stop Chrome bridge (${primary.slug})`
					: `Bridge my Chrome (${primary.slug})`,
				click: () => this.callbacks.toggleBridge(primary.slug, active)
			});
			items.push({ type: 'separator' });
		}

		const upd = this.state.updateStatus;
		if (this.callbacks.checkForUpdates || this.callbacks.applyUpdate) {
			if (upd?.phase === 'ready' && this.callbacks.applyUpdate) {
				const ver = upd.latestVersion ? ` (${upd.latestVersion})` : '';
				items.push({
					label: `Update ready${ver} · Restart`,
					click: () => this.callbacks.applyUpdate?.()
				});
			} else if (upd?.phase === 'available') {
				const ver = upd.latestVersion ? ` (${upd.latestVersion})` : '';
				const hint = upd.upgradeHint ? ` · ${upd.upgradeHint}` : '';
				items.push({
					label: `Update available${ver}${hint}`,
					click: () => {
						if (upd.releaseUrl) {
							this.callbacks.openExternal(upd.releaseUrl);
						} else {
							this.callbacks.checkForUpdates?.();
						}
					}
				});
			} else if (upd?.phase === 'checking' || upd?.phase === 'downloading') {
				const pct =
					upd.phase === 'downloading' && typeof upd.progressPct === 'number'
						? ` (${upd.progressPct}%)`
						: '';
				items.push({
					label: upd.phase === 'downloading' ? `Downloading Update${pct}…` : 'Checking for Updates…',
					enabled: false
				});
			} else if (this.callbacks.checkForUpdates) {
				items.push({
					label: 'Check for Updates',
					click: () => this.callbacks.checkForUpdates?.()
				});
			}

			if (this.callbacks.setUpdateChannel) {
				const curChannel = upd?.channel ?? 'stable';
				items.push({
					label: `Channel: ${curChannel === 'nightly' ? 'Nightly' : 'Stable'}`,
					submenu: [
						{
							label: 'Stable',
							type: 'radio',
							checked: curChannel === 'stable',
							click: () => this.callbacks.setUpdateChannel?.('stable')
						},
						{
							label: 'Nightly',
							type: 'radio',
							checked: curChannel === 'nightly',
							click: () => this.callbacks.setUpdateChannel?.('nightly')
						}
					]
				});
			}
			if (this.callbacks.openUpdates) {
				items.push({
					label: 'Updates & Version…',
					click: () => this.callbacks.openUpdates?.()
				});
			}
			items.push({ type: 'separator' });
		}

		if (this.callbacks.copyDiagnosticInfo) {
			items.push({
				label: 'Copy Diagnostic Info',
				click: () => this.callbacks.copyDiagnosticInfo?.()
			});
		}

		items.push(
			{ label: 'Show / Hide Repose', click: () => this.callbacks.toggleWindow() },
			{ label: 'Quit Repose', click: () => this.callbacks.quit() }
		);

		this.tray.setContextMenu(Menu.buildFromTemplate(items));
	}

	destroy(): void {
		if (this.themeListenerAttached) {
			nativeTheme.removeListener('updated', this.onNativeThemeUpdated);
			this.themeListenerAttached = false;
		}
		if (this.tray) {
			this.tray.destroy();
			this.tray = null;
		}
	}
}
