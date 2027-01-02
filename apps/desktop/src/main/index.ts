import './earlyEnv';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {
	app,
	autoUpdater,
	BrowserWindow,
	clipboard,
	dialog,
	ipcMain,
	Menu,
	MessageChannelMain,
	nativeTheme,
	powerMonitor,
	protocol,
	screen,
	session,
	shell,
	type MessagePortMain
} from 'electron';
import { BootstrapPrefetcher } from './bootstrapPrefetch';
import {
	DiagLogger,
	formatDiagnosticInfo,
	resolveDiagLogPath,
	sanitizeLogText
} from './diagLog';
import {
	buildGpuFallbackRelaunchArgs,
	hasHybridIntelNvidia,
	isRunningUnderX11,
	readRuntimePrefs,
	resolveLinuxOzoneAndGpu,
	shouldRegisterLinuxProtocolClient,
	stripWrapperRelaunchArgs,
	updateRuntimePrefs,
	type LinuxGpuDecision
} from './linuxGpu';
import { buildApplicationMenu, installNonMacShortcuts } from './menu';
import { DaemonEventWatcher, type NotificationTarget } from './notifications';
import { detectMacBundleCodeSigned } from './ota/macSigning';
import type { UpdateChannel } from './ota/manifest';
import { DesktopUpdater, type OtaUpdateStatus } from './ota/updater';
import { QuitLifecycleController, type ClosableMainWindow } from './quitLifecycle';
import { RendererProtocolStore } from './rendererServer';
import {
	reapStaleDaemonSockets,
	SidecarManager,
	type SidecarOptions
} from './sidecar';
import { DesktopTray } from './tray';
import {
	extractRendererOrigin,
	isAllowedExternalUrl,
	parseDeepLink,
	sanitizeLoopbackSubframeHeaders,
	shouldAttachDaemonAuthHeader,
	type DeepLinkTarget
} from './urlSafety';
import {
	DISABLED_CHROMIUM_FEATURES,
	MidSessionGpuCrashTracker,
	ReloadRateLimiter
} from './windowRecovery';
import {
	clampWindowBounds,
	readWindowState,
	writeWindowState,
	type WindowBoundsState
} from './windowState';

const RENDERER_SCHEME = 'repose-app';
const RENDERER_PROTOCOL_ORIGIN = `${RENDERER_SCHEME}://desktop`;

// Register custom privileged scheme before app.ready so SvelteKit routing,
// localStorage, Fetch, ES modules, and CSP 'self' work identically to HTTPS
// without binding a loopback HTTP server or paying TCP/HTTP1.1 roundtrips.
protocol.registerSchemesAsPrivileged([
	{
		scheme: RENDERER_SCHEME,
		privileges: {
			standard: true,
			secure: true,
			supportFetchAPI: true,
			corsEnabled: true,
			bypassCSP: false,
			codeCache: true
		}
	}
]);

const processStartEpochMs = Date.now();
const customDataDir = process.env.REPOSE_DESKTOP_DATA_DIR?.trim();
if (customDataDir) {
	try {
		app.setPath('userData', path.resolve(customDataDir));
	} catch {
		// Non-fatal if userData path cannot be overridden.
	}
}
const isHeadless =
	process.env.REPOSE_DESKTOP_HEADLESS === '1' || process.argv.includes('--headless');
const traceStartupEnabled =
	process.env.REPOSE_DESKTOP_TRACE === '1' || process.argv.includes('--trace-startup');
const e2eMetricsEnabled = process.env.REPOSE_DESKTOP_E2E_METRICS === '1';

interface E2eEndpointMetrics {
	counts: Record<string, number>;
	events: Array<{ path: string; method: string; ts: number }>;
	daemonPid: number;
}

const e2eMetrics: E2eEndpointMetrics | null = e2eMetricsEnabled
	? { counts: {}, events: [], daemonPid: 0 }
	: null;

if (e2eMetrics) {
	(globalThis as Record<string, unknown>).__reposeE2eMetrics = e2eMetrics;
}

function recordE2eIpcRequest(reqPath: string, method?: string): void {
	if (!e2eMetrics) return;
	const cleanPath = reqPath.split('?')[0];
	const normMethod = (method || 'GET').toUpperCase();
	const key = `${normMethod} ${cleanPath}`;
	if (key in e2eMetrics.counts || Object.keys(e2eMetrics.counts).length < 1000) {
		e2eMetrics.counts[key] = (e2eMetrics.counts[key] || 0) + 1;
	}
	e2eMetrics.events.push({ path: cleanPath, method: normMethod, ts: Date.now() });
	if (e2eMetrics.events.length > 4000) {
		e2eMetrics.events.splice(0, e2eMetrics.events.length - 4000);
	}
}

function traceStartup(event: string, data?: Record<string, unknown>): void {
	if (!traceStartupEnabled) return;
	const elapsed = Date.now() - processStartEpochMs;
	const suffix =
		data && Object.keys(data).length > 0 ? ` ${JSON.stringify(data)}` : '';
	process.stderr.write(`[repose-desktop +${elapsed}ms] ${event}${suffix}\n`);
}

function safeUserDataDir(): string | undefined {
	try {
		return app.getPath('userData');
	} catch {
		return undefined;
	}
}

const diagLog = new DiagLogger(resolveDiagLogPath(safeUserDataDir()));

// Trim unused Chromium subsystems for desktop memory and startup efficiency.
app.commandLine.appendSwitch('disable-background-networking');
app.commandLine.appendSwitch('disable-component-update');
app.commandLine.appendSwitch('disable-default-apps');
app.commandLine.appendSwitch('disable-extensions');
app.commandLine.appendSwitch('disable-plugins-discovery');
app.commandLine.appendSwitch('disable-print-preview');
app.commandLine.appendSwitch('disable-speech-api');
app.commandLine.appendSwitch('disable-sync');
app.commandLine.appendSwitch('disable-translate');
app.commandLine.appendSwitch('disable-domain-reliability');
app.commandLine.appendSwitch('no-first-run');
// Renderer only loads repose-app://desktop and loopback 127.0.0.1 (repose-desktopd
// handles all remote cloud HTTPS); skip Chromium system proxy / WPAD D-Bus probes.
app.commandLine.appendSwitch('no-proxy-server');
app.commandLine.appendSwitch('disk-cache-size', '16777216');
app.commandLine.appendSwitch('disable-features', DISABLED_CHROMIUM_FEATURES);

// Arch Linux / KDE / Wayland first-class support:
// - Never touch KWallet/libsecret D-Bus password stores (all credentials live in
//   repose-desktopd / CLI keyring; avoids 25-50s D-Bus unlock stalls on Arch/KDE).
// - Proactively avoid Chromium 134 Wayland GBM SCANOUT + Intel ENOMEM crash loops
//   on hybrid Intel+NVIDIA laptops by selecting explicit x11 (XWayland) or software,
//   and never passing --ozone-platform-hint=auto (which fails when WAYLAND_DISPLAY is unset).
let linuxGpuDecision: LinuxGpuDecision | null = null;
if (process.platform === 'linux') {
	app.commandLine.appendSwitch('password-store', 'basic');
	if (!isHeadless) {
		const savedPrefs = readRuntimePrefs(safeUserDataDir());
		linuxGpuDecision = resolveLinuxOzoneAndGpu({
			argv: process.argv,
			env: process.env,
			isHeadless,
			savedFallback: savedPrefs.gpuFallback ?? null,
			isHybridIntelNvidia: hasHybridIntelNvidia()
		});
		if (
			linuxGpuDecision.ozonePlatform &&
			app.commandLine.getSwitchValue('ozone-platform') !== linuxGpuDecision.ozonePlatform
		) {
			app.commandLine.appendSwitch('ozone-platform', linuxGpuDecision.ozonePlatform);
		}
		if (linuxGpuDecision.enableWaylandFeatures) {
			app.commandLine.appendSwitch('enable-features', 'UseOzonePlatform,WaylandWindowDecorations');
		}
		if (linuxGpuDecision.disableGpu) {
			app.disableHardwareAcceleration();
			app.commandLine.appendSwitch('disable-gpu');
			app.commandLine.appendSwitch('disable-gpu-compositing');
		} else if (
			linuxGpuDecision.disableGpuCompositing &&
			!app.commandLine.hasSwitch('enable-gpu-compositing')
		) {
			app.commandLine.appendSwitch('disable-gpu-compositing');
		}
		traceStartup('gpu_mode', {
			ozone: linuxGpuDecision.ozonePlatform ?? 'cli',
			disable_gpu: linuxGpuDecision.disableGpu,
			disable_gpu_compositing: linuxGpuDecision.disableGpuCompositing,
			reason: linuxGpuDecision.reason
		});
	}
}

if (isHeadless) {
	// Avoid spawning a ~90 MB SwiftShader software-GL process in headless environments.
	app.disableHardwareAcceleration();
	app.commandLine.appendSwitch('disable-gpu');
	app.commandLine.appendSwitch('disable-gpu-compositing');
	app.commandLine.appendSwitch('disable-software-rasterizer');
	app.commandLine.appendSwitch('in-process-gpu');
	app.commandLine.appendSwitch('disable-gpu-sandbox');
}

function getArgValue(flag: string): string | undefined {
	const idx = process.argv.indexOf(flag);
	if (idx >= 0 && idx + 1 < process.argv.length) {
		return process.argv[idx + 1];
	}
	const prefix = `${flag}=`;
	const found = process.argv.find((a) => a.startsWith(prefix));
	return found ? found.slice(prefix.length) : undefined;
}

function writeBenchEvent(event: string, data: Record<string, unknown> = {}): void {
	traceStartup(event, data);
	const logPath = process.env.REPOSE_DESKTOP_BENCH_LOG;
	if (!logPath) return;
	const line = JSON.stringify({
		event,
		elapsed_ms: Date.now() - processStartEpochMs,
		ts: Date.now(),
		...data
	});
	try {
		fs.appendFileSync(logPath, `${line}\n`, 'utf8');
	} catch {
		// Non-fatal bench telemetry error.
	}
}

const allowMultiple =
	process.env.REPOSE_DESKTOP_ALLOW_MULTIPLE === '1' ||
	process.argv.includes('--allow-multiple');

if (!allowMultiple) {
	const gotLock = app.requestSingleInstanceLock();
	if (!gotLock) {
		app.quit();
		process.exit(0);
	}
}

const appRoot = path.resolve(__dirname, '../..');
const preloadPath = path.resolve(__dirname, '../preload/index.js');
const rendererDir = path.resolve(appRoot, 'dist/renderer');
const assetsDir = path.resolve(appRoot, 'assets');
const iconPath = path.resolve(assetsDir, 'icon.png');
const resolvedIconPath = fs.existsSync(iconPath) ? iconPath : undefined;

const sidecar = new SidecarManager();
const bootstrapPrefetch = new BootstrapPrefetcher(sidecar);
const rendererStore = new RendererProtocolStore(rendererDir);
const trustedWebContentsIds = new Set<number>();
const popoutWindows = new Map<string, BrowserWindow>();
let bootstrapSnapshotSent = false;

// Kick off sidecar spawn + in-memory static renderer asset preload immediately,
// overlapping with Electron's Chromium initialization (~55ms) so both are
// already ready by the time app.whenReady() resolves.
const devUrl = process.env.REPOSE_DESKTOP_DEV_URL?.trim();
const devRendererOrigin = devUrl ? extractRendererOrigin(devUrl) : null;

const modeArg = getArgValue('--mode') as SidecarOptions['mode'] | undefined;
const sidecarOpts: SidecarOptions = {
	mode: modeArg || (process.env.REPOSE_DESKTOP_MODE as SidecarOptions['mode']) || 'auto',
	workspaceUrl: getArgValue('--workspace-url') || process.env.REPOSE_WORKSPACE_URL,
	localDir: getArgValue('--local-dir') || process.env.REPOSE_LOCAL_DIR,
	apiUrl: getArgValue('--api-url') || process.env.REPOSE_API_URL,
	allowedOrigins: devRendererOrigin ? [devRendererOrigin] : undefined,
	resourcesPath: process.resourcesPath,
	appRoot
};

if (!devUrl) {
	rendererStore.warmSyncIndexAndAsyncAssets();
}

const sidecarReadyPromise = sidecar.start(sidecarOpts).then(() => {
	if (e2eMetrics) {
		e2eMetrics.daemonPid = sidecar.info.pid;
	}
	writeBenchEvent('daemon_ready', { mode: sidecar.info.mode, pid: sidecar.info.pid });
	diagLog.log('daemon_ready', { mode: sidecar.info.mode, version: sidecar.info.version });
	// Wait ~1ms for Unix binary IPC v2 upgrade, then prefetch initial workspace state
	// over the single persistent Unix socket (zero throwaway TCP connections).
	void sidecar.waitForIpc(20).then(() => {
		bootstrapPrefetch.start();
	});
});
// Prevent unhandledRejection if Electron exits before app.whenReady() attaches.
sidecarReadyPromise.catch(() => {});

let mainWindow: BrowserWindow | null = null;
let tray: DesktopTray | null = null;
let watcher: DaemonEventWatcher | null = null;
let updater: DesktopUpdater | null = null;
let rendererBaseUrl = '';
let pendingDeepLink: DeepLinkTarget | null = null;
let pendingMenuAction: string | null = null;
let triggerChromeInitRef: (() => void) | null = null;
let quitting = false;
let shutdownPromise: Promise<void> | null = null;
let workspaceReadySeen = false;
let relaunchingForGpuFallback = false;
const pendingRepaintTimers = new Map<BrowserWindow, ReturnType<typeof setTimeout>>();
const midSessionGpuCrashTracker = new MidSessionGpuCrashTracker();
let postGpuCrashRepaintTimer: ReturnType<typeof setTimeout> | null = null;
let displayRecoveryListenersRegistered = false;

const quitLifecycle = new QuitLifecycleController({
	platform: process.platform,
	isHeadless,
	registerFlushCompleteListener: (cb) => {
		const listener = (ev: Electron.IpcMainEvent, id: string) => {
			if (!trustedWebContentsIds.has(ev.sender.id)) return;
			cb(id);
		};
		ipcMain.on('desktop:flush-complete', listener);
		return () => {
			ipcMain.removeListener('desktop:flush-complete', listener);
		};
	},
	runShutdown: () => shutdown(),
	requestAppQuit: () => app.quit(),
	exitApp: (code) => app.exit(code)
});

const onPowerResume = (): void => {
	diagLog.log('power_resume');
	repaintAllOpenWindows();
};

const onPowerUnlock = (): void => {
	diagLog.log('power_unlock');
	repaintAllOpenWindows();
};

const onDisplayMetricsChanged = (): void => {
	repaintAllOpenWindows();
};

function copyDiagnosticInfoToClipboard(): void {
	const gpuMode = linuxGpuDecision
		? `ozone=${linuxGpuDecision.ozonePlatform ?? 'cli'} disableGpu=${linuxGpuDecision.disableGpu} disableGpuCompositing=${linuxGpuDecision.disableGpuCompositing} reason=${linuxGpuDecision.reason}`
		: isHeadless
			? 'headless'
			: 'native';
	const updStatus = updater?.getStatus();
	const summary = formatDiagnosticInfo({
		appVersion: app.getVersion(),
		electronVersion: process.versions.electron || 'unknown',
		chromeVersion: process.versions.chrome || 'unknown',
		nodeVersion: process.versions.node || 'unknown',
		platform: process.platform,
		arch: process.arch,
		osRelease: os.release(),
		gpuMode,
		daemonMode: sidecar.isRunning ? sidecar.info.mode : 'stopped',
		daemonVersion: sidecar.isRunning ? sidecar.info.version : 'unknown',
		installMode: updStatus?.installMode,
		selfUpdatable: updStatus?.selfUpdatable,
		updateChannel: updStatus?.channel,
		updatePhase: updStatus?.phase,
		updateErrorCode: updStatus?.errorCode,
		updateErrorStep: updStatus?.errorStep,
		recentLogLines: diagLog.readRecentLines(30)
	});
	clipboard.writeText(summary);
	diagLog.log('diagnostic_info_copied');
}

function rebuildMacApplicationMenu(): void {
	if (process.platform !== 'darwin') return;
	const appMenu = buildApplicationMenu({
		sendAction: (action) => sendMenuAction(action),
		openNewBrowserPopout: () => sendMenuAction('popout-browser'),
		checkForUpdates: () => {
			void updater?.checkForUpdates();
		},
		applyUpdate: () => {
			updater?.applyUpdate();
		},
		setUpdateChannel: (channel: UpdateChannel) => {
			updater?.setChannel(channel);
		},
		copyDiagnosticInfo: () => copyDiagnosticInfoToClipboard(),
		openUpdates: () => sendMenuAction('open-updates'),
		updateStatus: updater?.getStatus() ?? null
	});
	Menu.setApplicationMenu(appMenu);
}

function broadcastUpdateStatus(status: OtaUpdateStatus): void {
	tray?.update({ updateStatus: status });
	if (process.platform === 'darwin') {
		rebuildMacApplicationMenu();
	}
	if (mainWindow && !mainWindow.isDestroyed()) {
		mainWindow.webContents.send('desktop:update-status', status);
	}
}

function dispatchFocusTarget(target: NotificationTarget | DeepLinkTarget): void {
	if (quitLifecycle.isQuitRequested()) return;
	if (!mainWindow || mainWindow.isDestroyed()) {
		pendingDeepLink = target;
		if (rendererBaseUrl) createMainWindow();
		return;
	}
	if (!quitLifecycle.isMainWindowWorkspaceReady()) {
		pendingDeepLink = target;
		return;
	}
	if (mainWindow.isMinimized()) mainWindow.restore();
	mainWindow.show();
	mainWindow.focus();
	mainWindow.webContents.send('desktop:focus-target', target);
}

function sendMenuAction(action: string): void {
	if (quitLifecycle.isQuitRequested()) return;
	if (!mainWindow || mainWindow.isDestroyed()) {
		if (!rendererBaseUrl) return;
		pendingMenuAction = action;
		createMainWindow();
		return;
	}
	if (!mainWindow.isVisible()) mainWindow.show();
	mainWindow.focus();
	if (!quitLifecycle.isMainWindowWorkspaceReady()) {
		pendingMenuAction = action;
		return;
	}
	mainWindow.webContents.send('desktop:menu-action', action);
}

function initialBgColor(): string {
	return nativeTheme.shouldUseDarkColors ? '#09090b' : '#fafafa';
}

function hardenWebContents(win: BrowserWindow, allowedOrigin: string): void {
	const wc = win.webContents;
	trustedWebContentsIds.add(wc.id);
	win.on('closed', () => {
		trustedWebContentsIds.delete(wc.id);
	});

	wc.setWindowOpenHandler(({ url }) => {
		if (isAllowedExternalUrl(url)) {
			void shell.openExternal(url);
		}
		return { action: 'deny' };
	});

	wc.on('will-navigate', (event, targetUrl) => {
		const targetOrigin = extractRendererOrigin(targetUrl);
		if (targetOrigin && targetOrigin === allowedOrigin) return;
		event.preventDefault();
		if (isAllowedExternalUrl(targetUrl)) {
			void shell.openExternal(targetUrl);
		}
	});
}

function cancelScheduledRepaint(win: BrowserWindow): void {
	const existing = pendingRepaintTimers.get(win);
	if (existing) {
		clearTimeout(existing);
		pendingRepaintTimers.delete(win);
	}
}

function scheduleRepaint(win: BrowserWindow): void {
	if (quitting || win.isDestroyed() || win.webContents.isDestroyed()) return;
	cancelScheduledRepaint(win);
	try {
		win.webContents.invalidate();
	} catch {
		// Ignore if webContents is tearing down.
	}
	if (process.platform === 'linux') {
		const timer = setTimeout(() => {
			pendingRepaintTimers.delete(win);
			if (quitting || win.isDestroyed() || win.webContents.isDestroyed()) return;
			try {
				win.webContents.invalidate();
			} catch {
				// Ignore if webContents is tearing down.
			}
		}, 60);
		pendingRepaintTimers.set(win, timer);
	}
}

function repaintAllOpenWindows(): void {
	if (quitting) return;
	for (const win of BrowserWindow.getAllWindows()) {
		if (!win.isDestroyed()) {
			scheduleRepaint(win);
		}
	}
}

function attachWindowRecovery(win: BrowserWindow, isMain: boolean): void {
	const wc = win.webContents;
	const crashReloadLimiter = new ReloadRateLimiter(3, 60_000);
	const failLoadRetryLimiter = new ReloadRateLimiter(1, 60_000);
	let failLoadRetryTimer: ReturnType<typeof setTimeout> | null = null;
	let crashDialogOpen = false;

	const clearFailLoadRetry = () => {
		if (failLoadRetryTimer) {
			clearTimeout(failLoadRetryTimer);
			failLoadRetryTimer = null;
		}
	};

	win.on('show', () => {
		if (isMain) watcher?.setBackgrounded(false);
		scheduleRepaint(win);
	});

	win.on('restore', () => {
		if (isMain) watcher?.setBackgrounded(false);
		scheduleRepaint(win);
	});

	win.on('focus', () => {
		watcher?.setBackgrounded(false);
		scheduleRepaint(win);
	});

	wc.on('did-finish-load', () => {
		clearFailLoadRetry();
	});

	wc.on('render-process-gone', (_ev, details) => {
		diagLog.log('render_process_gone', {
			reason: details.reason,
			exit_code: details.exitCode,
			is_main: isMain
		});
		if (quitting || details.reason === 'clean-exit' || win.isDestroyed() || wc.isDestroyed()) {
			return;
		}
		const attempt = crashReloadLimiter.tryConsume();
		if (attempt.allowed) {
			diagLog.log('render_process_reload', {
				attempt: attempt.attemptsInWindow,
				is_main: isMain
			});
			try {
				wc.reload();
			} catch {
				// Ignore if webContents tore down concurrently.
			}
			return;
		}
		diagLog.log('render_process_reload_exhausted', {
			attempts: attempt.attemptsInWindow,
			is_main: isMain
		});
		if (isHeadless || crashDialogOpen) return;
		crashDialogOpen = true;
		void dialog
			.showMessageBox(win, {
				type: 'error',
				title: 'Repose window stopped',
				message: 'The workspace view crashed 3 times.',
				detail: `Last exit: ${details.reason} (code ${details.exitCode}).`,
				buttons: ['Reload', 'Copy Diagnostic Info'],
				defaultId: 0
			})
			.then(({ response }) => {
				if (response === 0) {
					crashReloadLimiter.reset();
					if (!win.isDestroyed() && !wc.isDestroyed()) {
						wc.reload();
					}
				} else if (response === 1) {
					copyDiagnosticInfoToClipboard();
				}
			})
			.catch(() => {})
			.finally(() => {
				crashDialogOpen = false;
			});
	});

	wc.on('unresponsive', () => {
		diagLog.log('renderer_unresponsive', { is_main: isMain });
	});

	wc.on('responsive', () => {
		diagLog.log('renderer_responsive', { is_main: isMain });
	});

	wc.on('did-fail-load', (_ev, errorCode, errorDescription, validatedURL, isMainFrame) => {
		if (errorCode === -3 || !isMainFrame) return;
		const isAppUrl = validatedURL.startsWith(`${RENDERER_SCHEME}://`);
		diagLog.log('did_fail_load', {
			error_code: errorCode,
			error_desc: errorDescription,
			is_main: isMain,
			is_app_url: isAppUrl
		});
		if (!isAppUrl || quitting || win.isDestroyed() || wc.isDestroyed()) return;
		const retry = failLoadRetryLimiter.tryConsume();
		if (!retry.allowed) return;
		clearFailLoadRetry();
		failLoadRetryTimer = setTimeout(() => {
			failLoadRetryTimer = null;
			if (quitting || win.isDestroyed() || wc.isDestroyed()) return;
			try {
				wc.reload();
			} catch {
				// Ignore teardown races.
			}
		}, 500);
	});

	win.on('closed', () => {
		cancelScheduledRepaint(win);
		clearFailLoadRetry();
	});
}

function resolveInitialMainWindowBounds(): WindowBoundsState {
	const hasEnvOverride =
		Boolean(process.env.REPOSE_DESKTOP_WIDTH) || Boolean(process.env.REPOSE_DESKTOP_HEIGHT);
	const defaultWidth = Number(process.env.REPOSE_DESKTOP_WIDTH || 1440);
	const defaultHeight = Number(process.env.REPOSE_DESKTOP_HEIGHT || 900);
	if (hasEnvOverride || isHeadless) {
		return { width: defaultWidth, height: defaultHeight, maximized: false };
	}

	const saved = readWindowState(safeUserDataDir());
	try {
		const probeRect =
			saved && typeof saved.x === 'number' && typeof saved.y === 'number'
				? { x: saved.x, y: saved.y, width: saved.width, height: saved.height }
				: null;
		const display = probeRect
			? screen.getDisplayMatching(probeRect)
			: screen.getPrimaryDisplay();
		return clampWindowBounds(saved, display.workArea, {
			width: defaultWidth,
			height: defaultHeight,
			minWidth: 380,
			minHeight: 540
		});
	} catch {
		return saved ?? { width: defaultWidth, height: defaultHeight };
	}
}

function createMainWindow(): BrowserWindow {
	const isMac = process.platform === 'darwin';
	const bounds = resolveInitialMainWindowBounds();

	const win = new BrowserWindow({
		width: bounds.width,
		height: bounds.height,
		...(typeof bounds.x === 'number' && typeof bounds.y === 'number'
			? { x: bounds.x, y: bounds.y }
			: {}),
		minWidth: 380,
		minHeight: 540,
		show: false,
		backgroundColor: initialBgColor(),
		icon: resolvedIconPath,
		title: 'Repose',
		...(isMac
			? {
					titleBarStyle: 'hiddenInset' as const,
					trafficLightPosition: { x: 14, y: 14 }
				}
			: {
					autoHideMenuBar: true
				}),
		webPreferences: {
			preload: preloadPath,
			contextIsolation: true,
			nodeIntegration: false,
			sandbox: true,
			webSecurity: true,
			spellcheck: false,
			backgroundThrottling: false,
			// A subscribed thread's chime plays in a window nobody has clicked yet (I-2617).
			autoplayPolicy: 'no-user-gesture-required',
			v8CacheOptions: 'bypassHeatCheck'
		}
	});

	if (!isMac) {
		win.setMenuBarVisibility(false);
		win.removeMenu();
		installNonMacShortcuts(win, {
			sendAction: (action) => sendMenuAction(action),
			openNewBrowserPopout: () => sendMenuAction('popout-browser')
		});
	}

	const allowedOrigin = extractRendererOrigin(rendererBaseUrl) ?? RENDERER_PROTOCOL_ORIGIN;
	hardenWebContents(win, allowedOrigin);
	attachWindowRecovery(win, true);

	// Persist window bounds (debounced on resize/move, immediate on close).
	let saveBoundsTimer: ReturnType<typeof setTimeout> | null = null;
	const persistBoundsNow = () => {
		if (isHeadless || win.isDestroyed()) return;
		if (saveBoundsTimer) {
			clearTimeout(saveBoundsTimer);
			saveBoundsTimer = null;
		}
		const maximized = win.isMaximized();
		const rect = maximized ? win.getNormalBounds() : win.getBounds();
		writeWindowState(
			{
				x: rect.x,
				y: rect.y,
				width: rect.width,
				height: rect.height,
				maximized
			},
			safeUserDataDir()
		);
	};
	const schedulePersistBounds = () => {
		if (isHeadless || win.isDestroyed()) return;
		if (saveBoundsTimer) clearTimeout(saveBoundsTimer);
		saveBoundsTimer = setTimeout(persistBoundsNow, 300);
	};
	win.on('resize', schedulePersistBounds);
	win.on('move', schedulePersistBounds);
	win.on('maximize', schedulePersistBounds);
	win.on('unmaximize', schedulePersistBounds);

	let shown = false;
	const showOnce = (reason: 'ready_to_show' | 'fallback_show') => {
		if (shown || win.isDestroyed()) return;
		shown = true;
		clearTimeout(showFallbackTimer);
		writeBenchEvent(reason);
		if (bounds.maximized && !isHeadless) {
			win.maximize();
		}
		win.show();
	};
	// Guarantee the window appears within < 300ms even on Wayland/KWin compositors
	// that occasionally defer ready-to-show until the window is mapped.
	const showFallbackTimer = setTimeout(() => showOnce('fallback_show'), 250);

	win.once('ready-to-show', () => {
		showOnce('ready_to_show');
	});

	win.webContents.once('dom-ready', () => {
		writeBenchEvent('dom_ready');
	});

	win.webContents.once('did-finish-load', () => {
		writeBenchEvent('did_finish_load');
	});

	// Explicit close handshake: ask renderer to drain PUT /desktop/v1/workspace-state
	// (capped at 500ms) before closing the window or finishing app.quit().
	const closableMainWin: ClosableMainWindow = {
		id: win.webContents.id,
		isDestroyed: () => win.isDestroyed(),
		isWebContentsDestroyed: () => win.webContents.isDestroyed(),
		isWebContentsCrashed: () => win.webContents.isCrashed(),
		sendFlushBeforeClose: (flushId) => {
			win.webContents.send('desktop:flush-before-close', flushId);
		},
		persistBounds: persistBoundsNow,
		close: () => win.close()
	};
	quitLifecycle.attachMainWindow(closableMainWin);

	win.on('close', (event) => {
		quitLifecycle.onMainWindowClose(closableMainWin, event);
	});

	win.on('hide', () => {
		watcher?.setBackgrounded(true);
	});

	win.on('minimize', () => {
		watcher?.setBackgrounded(true);
	});

	win.on('closed', () => {
		quitLifecycle.onMainWindowClosed(closableMainWin);
		if (saveBoundsTimer) {
			clearTimeout(saveBoundsTimer);
			saveBoundsTimer = null;
		}
		if (mainWindow === win) {
			mainWindow = null;
		}
	});

	const targetUrl = `${rendererBaseUrl.replace(/\/$/, '')}/workspace`;
	void win.loadURL(targetUrl);
	mainWindow = win;
	return win;
}

function openPopOutBrowserWindow(machine: string): BrowserWindow {
	const existing = popoutWindows.get(machine);
	if (existing && !existing.isDestroyed()) {
		if (existing.isMinimized()) existing.restore();
		existing.show();
		existing.focus();
		return existing;
	}

	const isMac = process.platform === 'darwin';
	const win = new BrowserWindow({
		width: 1180,
		height: 780,
		minWidth: 480,
		minHeight: 360,
		backgroundColor: initialBgColor(),
		icon: resolvedIconPath,
		title: `${machine} · Browser · Repose`,
		...(isMac
			? { titleBarStyle: 'hiddenInset' as const }
			: { autoHideMenuBar: true }),
		webPreferences: {
			preload: preloadPath,
			contextIsolation: true,
			nodeIntegration: false,
			sandbox: true,
			webSecurity: true,
			spellcheck: false,
			backgroundThrottling: false,
			v8CacheOptions: 'bypassHeatCheck'
		}
	});

	if (!isMac) {
		win.setMenuBarVisibility(false);
		win.removeMenu();
		installNonMacShortcuts(win, {
			sendAction: (action) => sendMenuAction(action),
			openNewBrowserPopout: () => sendMenuAction('popout-browser')
		});
	}

	const allowedOrigin = extractRendererOrigin(rendererBaseUrl) ?? RENDERER_PROTOCOL_ORIGIN;
	hardenWebContents(win, allowedOrigin);
	attachWindowRecovery(win, false);
	popoutWindows.set(machine, win);
	win.on('closed', () => {
		popoutWindows.delete(machine);
	});

	const targetUrl = `${rendererBaseUrl.replace(/\/$/, '')}/workspace/${encodeURIComponent(machine)}?popout=browser&machine=${encodeURIComponent(machine)}`;
	void win.loadURL(targetUrl);
	return win;
}

function registerIPC(): void {
	ipcMain.on('desktop:get-info', (event) => {
		if (!trustedWebContentsIds.has(event.sender.id)) {
			event.returnValue = null;
			return;
		}
		const ep = sidecar.info;
		let popout: { kind: 'browser'; machine: string } | null = null;
		try {
			const pageUrl = event.sender.getURL();
			if (pageUrl) {
				const u = new URL(pageUrl);
				if (u.searchParams.get('popout') === 'browser') {
					const m = u.searchParams.get('machine') || '';
					if (m) popout = { kind: 'browser', machine: m };
				}
			}
		} catch {
			// Ignore URL parse error.
		}
		let bootstrap = null;
		if (!popout && !bootstrapSnapshotSent) {
			bootstrapSnapshotSent = true;
			bootstrap = bootstrapPrefetch.takePreloadSnapshot();
		}
		event.returnValue = {
			version: app.getVersion(),
			platform: process.platform,
			mode: ep.mode,
			daemonAddr: ep.addr,
			isMac: process.platform === 'darwin',
			popout,
			bootstrap
		};
	});

	interface WireRequestInit {
		method?: string;
		headers?: Record<string, string>;
		body?: string;
		timeoutMs?: number;
		requestId?: string;
	}

	const invokeControllers = new Map<string, AbortController>();

	const isWorkspaceStateWrite = (reqPath: string, method?: string): boolean =>
		Boolean(
			method &&
				method.toUpperCase() === 'PUT' &&
				reqPath.split('?')[0] === '/desktop/v1/workspace-state'
		);

	const executeDaemonRequest = (
		reqPath: string,
		init?: WireRequestInit,
		signal?: AbortSignal
	) => {
		recordE2eIpcRequest(reqPath, init?.method);
		const sidecarInit = init
			? {
					method: init.method,
					headers: init.headers,
					body: init.body,
					timeoutMs: init.timeoutMs,
					signal
				}
			: signal
				? { signal }
				: undefined;
		if (init?.method && init.method !== 'GET' && init.method !== 'get') {
			bootstrapPrefetch.invalidate();
			return sidecar.request(reqPath, sidecarInit);
		}
		const hasConditionalHeader = Boolean(
			init?.headers &&
				Object.keys(init.headers).some((k) => k.toLowerCase() === 'if-none-match')
		);
		if (hasConditionalHeader) {
			return sidecar.request(reqPath, sidecarInit);
		}
		const lateResolved = bootstrapPrefetch.consumeResolved(reqPath);
		if (lateResolved) {
			return Promise.resolve(lateResolved);
		}
		if (bootstrapPrefetch.hasActiveInflight) {
			return bootstrapPrefetch
				.consumeInflight(reqPath)
				.then((inflight) => inflight ?? sidecar.request(reqPath, sidecarInit));
		}
		return sidecar.request(reqPath, sidecarInit);
	};

	// Dedicated MessagePort fast-path per trusted WebContents (~20% faster than ipcRenderer.invoke).
	const activePorts = new Map<number, { port: MessagePortMain; cleanup: () => void }>();
	ipcMain.on('desktop:request-port', (event) => {
		const sender = event.sender;
		const senderId = sender.id;
		if (!trustedWebContentsIds.has(senderId)) return;

		// On renderer reload (recovery or Cmd/Ctrl+R), clean up the old port and abort
		// stale read requests while preserving any outgoing pagehide workspace-state write.
		const existingPort = activePorts.get(senderId);
		if (existingPort) {
			existingPort.cleanup();
		}

		const { port1, port2 } = new MessageChannelMain();
		const portControllers = new Map<
			number,
			{ controller: AbortController; preserveOnClose: boolean }
		>();
		let cleaned = false;
		let deferredCloseTimer: ReturnType<typeof setTimeout> | null = null;

		const cleanupPort = (opts: { deferClose: boolean; preserveWrites: boolean }) => {
			if (cleaned) return;
			cleaned = true;
			if (!sender.isDestroyed()) {
				sender.removeListener('destroyed', onDestroyed);
			}
			if (activePorts.get(senderId)?.port === port1) {
				activePorts.delete(senderId);
			}
			for (const [id, entry] of portControllers.entries()) {
				if (!opts.preserveWrites || !entry.preserveOnClose) {
					entry.controller.abort();
				}
				portControllers.delete(id);
			}
			if (deferredCloseTimer) {
				clearTimeout(deferredCloseTimer);
				deferredCloseTimer = null;
			}
			if (opts.deferClose) {
				// Defer port1.close() briefly so any buffered renderer close/pagehide
				// PUT /desktop/v1/workspace-state frame drains into sidecar.request().
				deferredCloseTimer = setTimeout(() => {
					deferredCloseTimer = null;
					try {
						port1.close();
					} catch {
						// Ignore double-close.
					}
				}, 100);
			} else {
				port1.removeAllListeners('message');
				try {
					port1.close();
				} catch {
					// Ignore double-close.
				}
			}
		};

		const onDestroyed = () => {
			cleanupPort({ deferClose: true, preserveWrites: true });
		};

		activePorts.set(senderId, {
			port: port1,
			cleanup: () => cleanupPort({ deferClose: false, preserveWrites: true })
		});

		port1.on('message', (msgEvent) => {
			const data = msgEvent.data as unknown[];
			if (!Array.isArray(data)) return;
			if (data[0] === 'cancel' && typeof data[1] === 'number') {
				const active = portControllers.get(data[1]);
				if (active) {
					portControllers.delete(data[1]);
					active.controller.abort();
				}
				return;
			}
			if (typeof data[0] !== 'number' || typeof data[1] !== 'string') {
				return;
			}
			const [id, reqPath, init] = data as [number, string, WireRequestInit | undefined];
			const controller = new AbortController();
			const preserveOnClose = isWorkspaceStateWrite(reqPath, init?.method);
			portControllers.set(id, { controller, preserveOnClose });
			void executeDaemonRequest(reqPath, init, controller.signal)
				.then(
					(res) => {
						try {
							port1.postMessage([id, res]);
						} catch {
							// Port already closed during window teardown.
						}
					},
					(err: unknown) => {
						try {
							const isTimeout = err instanceof Error && err.name === 'SidecarTimeoutError';
							const isAbort = err instanceof Error && err.name === 'AbortError';
							const msg = err instanceof Error ? err.message : 'Request failed';
							port1.postMessage([
								id,
								{
									status: isTimeout ? 504 : isAbort ? 499 : 500,
									headers: { 'content-type': 'application/json' },
									bodyText: JSON.stringify({
										error: {
											code: isTimeout ? 'timeout' : isAbort ? 'aborted' : 'internal',
											message: msg
										}
									})
								}
							]);
						} catch {
							// Port closed.
						}
					}
				)
				.finally(() => {
					portControllers.delete(id);
				});
		});
		port1.start();
		sender.once('destroyed', onDestroyed);
		try {
			if (!sender.isDestroyed()) {
				sender.postMessage('desktop:ipc-port', null, [port2]);
			} else {
				cleanupPort({ deferClose: false, preserveWrites: false });
			}
		} catch {
			cleanupPort({ deferClose: false, preserveWrites: false });
		}
	});

	ipcMain.on('desktop:cancel-request', (event, requestId: string) => {
		if (!trustedWebContentsIds.has(event.sender.id) || typeof requestId !== 'string') return;
		const key = `${event.sender.id}:${requestId}`;
		const ac = invokeControllers.get(key);
		if (ac) {
			invokeControllers.delete(key);
			ac.abort();
		}
	});

	ipcMain.handle(
		'desktop:request',
		async (event, reqPath: string, init?: WireRequestInit) => {
			if (!trustedWebContentsIds.has(event.sender.id)) {
				return {
					status: 403,
					headers: {},
					bodyText: JSON.stringify({ error: { code: 'forbidden', message: 'Untrusted caller' } })
				};
			}
			let controller: AbortController | undefined;
			const key = init?.requestId ? `${event.sender.id}:${init.requestId}` : '';
			if (key) {
				controller = new AbortController();
				invokeControllers.set(key, controller);
			}
			try {
				return await executeDaemonRequest(reqPath, init, controller?.signal);
			} catch (err) {
				const isTimeout = err instanceof Error && err.name === 'SidecarTimeoutError';
				const isAbort = err instanceof Error && err.name === 'AbortError';
				const msg = err instanceof Error ? err.message : 'Request failed';
				return {
					status: isTimeout ? 504 : isAbort ? 499 : 500,
					headers: { 'content-type': 'application/json' },
					bodyText: JSON.stringify({
						error: {
							code: isTimeout ? 'timeout' : isAbort ? 'aborted' : 'internal',
							message: msg
						}
					})
				};
			} finally {
				if (key) invokeControllers.delete(key);
			}
		}
	);

	ipcMain.handle('desktop:open-external', async (event, rawUrl: string) => {
		if (!trustedWebContentsIds.has(event.sender.id)) {
			return { ok: false, error: 'Untrusted caller' };
		}
		if (!isAllowedExternalUrl(rawUrl)) {
			return { ok: false, error: 'Disallowed URL scheme' };
		}
		await shell.openExternal(rawUrl);
		return { ok: true };
	});

	ipcMain.handle('desktop:popout-browser', async (event, machine: string) => {
		if (!trustedWebContentsIds.has(event.sender.id)) {
			return { ok: false };
		}
		const clean = String(machine || '').trim();
		if (!clean) return { ok: false };
		openPopOutBrowserWindow(clean);
		return { ok: true };
	});

	ipcMain.handle('desktop:update-status', (event) => {
		if (!trustedWebContentsIds.has(event.sender.id) || !updater) {
			return null;
		}
		return updater.getStatus();
	});

	ipcMain.handle('desktop:update-check', async (event) => {
		if (!trustedWebContentsIds.has(event.sender.id) || !updater) {
			return null;
		}
		return updater.checkForUpdates();
	});

	ipcMain.handle('desktop:update-apply', (event) => {
		if (!trustedWebContentsIds.has(event.sender.id) || !updater) {
			return { ok: false, error: 'Updater unavailable' };
		}
		return updater.applyUpdate();
	});

	ipcMain.handle('desktop:update-channel', (event, channel: UpdateChannel) => {
		if (!trustedWebContentsIds.has(event.sender.id) || !updater) {
			return null;
		}
		if (channel !== 'stable' && channel !== 'nightly') {
			return updater.getStatus();
		}
		return updater.setChannel(channel);
	});

	ipcMain.handle('desktop:update-switch-version', (event, version: string) => {
		if (!trustedWebContentsIds.has(event.sender.id) || !updater) {
			return { ok: false, error: 'Updater unavailable' };
		}
		if (typeof version !== 'string') {
			return { ok: false, error: 'Unknown version' };
		}
		return updater.switchVersion(version);
	});

	ipcMain.handle('desktop:copy-diagnostics', (event) => {
		if (!trustedWebContentsIds.has(event.sender.id)) {
			return { ok: false };
		}
		copyDiagnosticInfoToClipboard();
		return { ok: true };
	});

	ipcMain.on('desktop:needs-you-count', (event, count: number) => {
		if (!trustedWebContentsIds.has(event.sender.id)) return;
		const n = typeof count === 'number' && Number.isFinite(count) ? Math.max(0, Math.floor(count)) : 0;
		if (typeof app.setBadgeCount === 'function') {
			try {
				app.setBadgeCount(n);
			} catch {
				// Ignore badge unsupported on some Linux desktops.
			}
		}
		tray?.update({ needsYouCount: n });
	});

	ipcMain.on('desktop:workspace-ready', (event, meta: Record<string, unknown>) => {
		if (!trustedWebContentsIds.has(event.sender.id)) return;
		workspaceReadySeen = true;
		quitLifecycle.markMainWindowWorkspaceReady(event.sender.id);
		writeBenchEvent('workspace_ready', meta);
		// Release transient bootstrap prefetch + cold-start static asset memory once hydrated.
		bootstrapPrefetch.invalidate();
		rendererStore.releaseWarmCache();
		triggerChromeInitRef?.();
		updater?.onWorkspaceReady();
		if (pendingDeepLink) {
			const target = pendingDeepLink;
			pendingDeepLink = null;
			dispatchFocusTarget(target);
		}
		if (pendingMenuAction) {
			const action = pendingMenuAction;
			pendingMenuAction = null;
			sendMenuAction(action);
		}
	});
}

function getAllowedRendererOrigins(): Set<string> {
	const origins = new Set<string>();
	if (devRendererOrigin) {
		origins.add(devRendererOrigin);
	} else {
		origins.add(RENDERER_PROTOCOL_ORIGIN);
	}
	return origins;
}

function attachDaemonAuthHeaderHook(): void {
	const ep = sidecar.info;
	const authValue = `Bearer ${ep.token}`;
	const allowedOrigins = getAllowedRendererOrigins();
	const filter = {
		urls: [`http://${ep.addr}/desktop/v1/*`, `ws://${ep.addr}/desktop/v1/*`]
	};
	session.defaultSession.webRequest.onBeforeSendHeaders(filter, (details, callback) => {
		const trusted = shouldAttachDaemonAuthHeader(
			details,
			ep.addr,
			trustedWebContentsIds,
			allowedOrigins
		);
		if (trusted) {
			details.requestHeaders['Authorization'] = authValue;
		}
		callback({ requestHeaders: details.requestHeaders });
	});
}

function attachLoopbackPreviewHeaderHook(): void {
	const filter = {
		urls: ['http://*/*', 'https://*/*']
	};
	session.defaultSession.webRequest.onHeadersReceived(filter, (details, callback) => {
		if (details.resourceType !== 'subFrame' || !mainWindow || mainWindow.isDestroyed()) {
			callback({ cancel: false });
			return;
		}
		const allowedIds = new Set<number>([mainWindow.webContents.id]);
		const result = sanitizeLoopbackSubframeHeaders(details, allowedIds);
		if (result.modified) {
			callback({ responseHeaders: result.responseHeaders });
		} else {
			callback({ cancel: false });
		}
	});
}

function initDeferredChrome(): void {
	if (quitLifecycle.isQuitRequested()) return;

	// Reap orphaned stale `/tmp/repose-dd-*.sock` files from dead PIDs (deferred off cold start).
	const reaped = reapStaleDaemonSockets();
	if (reaped > 0) {
		diagLog.log('reaped_stale_sockets', { count: reaped });
	}

	if (process.platform === 'darwin') {
		rebuildMacApplicationMenu();
	} else {
		Menu.setApplicationMenu(null);
	}

	tray = new DesktopTray(assetsDir, {
		toggleWindow: () => {
			if (quitLifecycle.isQuitRequested()) return;
			if (!mainWindow || mainWindow.isDestroyed()) {
				createMainWindow();
				return;
			}
			if (mainWindow.isVisible() && mainWindow.isFocused()) {
				mainWindow.hide();
			} else {
				mainWindow.show();
				mainWindow.focus();
			}
		},
		focusMachine: (slug) => dispatchFocusTarget({ machine: slug }),
		openExternal: (url) => {
			if (isAllowedExternalUrl(url)) void shell.openExternal(url);
		},
		toggleBridge: (slug, active) => {
			const endpoint = active
				? `/desktop/v1/machines/${encodeURIComponent(slug)}/bridge/stop`
				: `/desktop/v1/machines/${encodeURIComponent(slug)}/bridge/start`;
			void sidecar.request(endpoint, { method: 'POST', body: '{}' }).catch(() => {});
		},
		checkForUpdates: () => {
			void updater?.checkForUpdates();
		},
		applyUpdate: () => {
			updater?.applyUpdate();
		},
		setUpdateChannel: (channel) => {
			updater?.setChannel(channel);
		},
		copyDiagnosticInfo: () => copyDiagnosticInfoToClipboard(),
		openUpdates: () => sendMenuAction('open-updates'),
		quit: () => app.quit()
	});
	tray.init();
	if (updater) {
		tray.update({ updateStatus: updater.getStatus() });
	}

	watcher = new DaemonEventWatcher(
		sidecar,
		tray,
		(target) => dispatchFocusTarget(target),
		bootstrapPrefetch
	);
	watcher.start();

	// Register repose:// deep link handler only in packaged non-headless builds,
	// deferred well past initial paint/IPC so synchronous xdg-settings on Linux
	// never contends with startup. On Linux, only invoke when a repose-desktop.desktop
	// file is actually installed (prevents xdg-mime stderr spam on portable tarballs).
	if (app.isPackaged && !isHeadless) {
		setTimeout(() => {
			if (quitLifecycle.isQuitRequested()) return;
			if (process.platform === 'linux' && !shouldRegisterLinuxProtocolClient()) {
				return;
			}
			try {
				app.setAsDefaultProtocolClient('repose');
			} catch {
				// Ignore if OS refuses protocol registration.
			}
		}, 2500);
	}
}

function shutdown(): Promise<void> {
	if (shutdownPromise) return shutdownPromise;
	quitting = true;
	quitLifecycle.markQuitting();
	for (const timer of pendingRepaintTimers.values()) {
		clearTimeout(timer);
	}
	pendingRepaintTimers.clear();
	if (postGpuCrashRepaintTimer) {
		clearTimeout(postGpuCrashRepaintTimer);
		postGpuCrashRepaintTimer = null;
	}
	if (displayRecoveryListenersRegistered) {
		displayRecoveryListenersRegistered = false;
		powerMonitor.removeListener('resume', onPowerResume);
		powerMonitor.removeListener('unlock-screen', onPowerUnlock);
		screen.removeListener('display-metrics-changed', onDisplayMetricsChanged);
	}
	shutdownPromise = (async () => {
		updater?.stop();
		watcher?.stop();
		tray?.destroy();
		rendererStore.releaseWarmCache();
		try {
			session.defaultSession.flushStorageData();
		} catch {
			// Best-effort DOMStorage flush before app.exit(0).
		}
		// Give renderer close/pagehide workspace-state PUT (and deferred port1.close) a brief
		// tick to arrive over IPC, then wait up to 1.5s for any in-flight PUT to finish
		// before closing the IPC socket and sending SIGTERM to repose-desktopd.
		if (sidecar.isRunning) {
			await new Promise<void>((resolve) => setTimeout(resolve, 120));
			await sidecar.waitForPendingWrites(1500);
		}
		await Promise.allSettled([sidecar.stop()]);
	})();
	return shutdownPromise;
}

// Mid-session repose-desktopd crash recovery: refresh bearer auth hook,
// reconnect SSE event watcher, and notify trusted renderer windows.
sidecar.onRestarted((ep, meta) => {
	if (e2eMetrics) {
		e2eMetrics.daemonPid = ep.pid;
	}
	diagLog.log('daemon_restarted', {
		attempt: meta.attempt,
		code: meta.code ?? 'null',
		signal: meta.signal ?? 'none',
		mode: ep.mode
	});
	attachDaemonAuthHeaderHook();
	watcher?.reconnect();
	const payload = { daemonAddr: ep.addr, mode: ep.mode };
	if (mainWindow && !mainWindow.isDestroyed()) {
		mainWindow.webContents.send('desktop:daemon-restarted', payload);
	}
	for (const win of popoutWindows.values()) {
		if (!win.isDestroyed()) {
			win.webContents.send('desktop:daemon-restarted', payload);
		}
	}
});

sidecar.onCrashFatal((meta) => {
	diagLog.log('daemon_crash_fatal', {
		restarts: meta.restartsInWindow,
		code: meta.code ?? 'null',
		signal: meta.signal ?? 'none'
	});
	if (!isHeadless && !quitting) {
		const detail = meta.stderrSummary
			? `\n\nLast daemon output:\n${sanitizeLogText(meta.stderrSummary, 500)}`
			: '';
		dialog.showErrorBox(
			'Repose background service stopped',
			`repose-desktopd exited repeatedly (${meta.restartsInWindow} restarts in 60s) and could not recover.${detail}`
		);
	}
});

// GPU & child-process crash handler:
// - Always log child_process_gone across all platforms for diagnostics.
// - Pre-workspace_ready on Linux: persist a fallback mode and relaunch ONCE rather
//   than letting Chromium endure 3x 18-second GPU restarts (55s freeze).
// - Post-workspace_ready on GPU crashes: repaint all open windows immediately,
//   and escalate to persistent software rendering if crashes recur within 5 minutes.
app.on('child-process-gone', (_event, details) => {
	const gpuMode = linuxGpuDecision?.reason ?? (isHeadless ? 'headless' : 'native');
	diagLog.log('child_process_gone', {
		type: details.type,
		reason: details.reason,
		exit_code: details.exitCode,
		workspace_ready: workspaceReadySeen,
		gpu_mode: gpuMode
	});

	if (quitting || details.type !== 'GPU') {
		return;
	}

	const isCrash = details.reason !== 'clean-exit' || details.exitCode !== 0;

	if (!workspaceReadySeen) {
		if (
			process.platform !== 'linux' ||
			isHeadless ||
			relaunchingForGpuFallback ||
			!isCrash ||
			process.argv.includes('--repose-gpu-fallback')
		) {
			return;
		}
		relaunchingForGpuFallback = true;
		const alreadyX11 = isRunningUnderX11(process.argv, linuxGpuDecision);
		const fallback: 'x11' | 'software' =
			process.env.DISPLAY && !alreadyX11 ? 'x11' : 'software';
		updateRuntimePrefs({ gpuFallback: fallback, at: Date.now() }, safeUserDataDir());
		diagLog.log('gpu_crash_relaunch', {
			fallback,
			reason: details.reason,
			exit_code: details.exitCode
		});
		traceStartup('gpu_crash_relaunch', {
			fallback,
			reason: details.reason,
			exit_code: details.exitCode
		});
		delete process.env.REPOSE_DESKTOP_WRAPPER_OZONE;
		app.relaunch({ args: buildGpuFallbackRelaunchArgs(process.argv, fallback) });
		app.exit(0);
		return;
	}

	repaintAllOpenWindows();
	if (!isCrash) {
		return;
	}

	const isSoftwareMode = Boolean(
		linuxGpuDecision?.disableGpu || isHeadless || process.argv.includes('--disable-gpu')
	);
	const outcome = midSessionGpuCrashTracker.recordCrash({
		platform: process.platform,
		isSoftwareMode,
		isHeadless
	});

	if (outcome.action === 'relaunch-software' && !relaunchingForGpuFallback) {
		relaunchingForGpuFallback = true;
		updateRuntimePrefs({ gpuFallback: 'software', at: Date.now() }, safeUserDataDir());
		diagLog.log('gpu_mid_session_relaunch_software', {
			crashes_in_window: outcome.crashesInWindow,
			reason: details.reason,
			exit_code: details.exitCode
		});
		delete process.env.REPOSE_DESKTOP_WRAPPER_OZONE;
		delete process.env.REPOSE_DESKTOP_LATCH_INCREMENTED;
		void shutdown().finally(() => {
			app.relaunch({ args: buildGpuFallbackRelaunchArgs(process.argv, 'software') });
			app.exit(0);
		});
		return;
	}

	if (
		details.reason === 'crashed' ||
		details.reason === 'oom' ||
		details.reason === 'killed'
	) {
		if (postGpuCrashRepaintTimer) {
			clearTimeout(postGpuCrashRepaintTimer);
		}
		postGpuCrashRepaintTimer = setTimeout(() => {
			postGpuCrashRepaintTimer = null;
			if (!quitting) {
				repaintAllOpenWindows();
			}
		}, 350);
	}
});

app.on('second-instance', (_event, argv) => {
	if (quitLifecycle.isQuitRequested()) return;
	const deepArg = argv.find((a) => a.startsWith('repose://'));
	if (deepArg) {
		const target = parseDeepLink(deepArg);
		if (target) {
			dispatchFocusTarget(target);
			return;
		}
	}
	if (mainWindow && !mainWindow.isDestroyed()) {
		if (mainWindow.isMinimized()) mainWindow.restore();
		mainWindow.show();
		mainWindow.focus();
	} else if (rendererBaseUrl) {
		createMainWindow();
	}
});

app.on('open-url', (event, url) => {
	event.preventDefault();
	if (quitLifecycle.isQuitRequested()) return;
	const target = parseDeepLink(url);
	if (target) dispatchFocusTarget(target);
});

app.on('before-quit', (event) => {
	quitLifecycle.onBeforeQuit(event);
});

app.on('will-quit', (event) => {
	quitLifecycle.onWillQuit(event);
});

app.on('window-all-closed', () => {
	if (process.platform !== 'darwin') {
		app.quit();
	}
});

app.on('activate', () => {
	if (quitLifecycle.isQuitRequested()) return;
	if (!mainWindow || mainWindow.isDestroyed()) {
		if (rendererBaseUrl) createMainWindow();
	} else {
		mainWindow.show();
		mainWindow.focus();
	}
});

for (const sig of ['SIGINT', 'SIGTERM'] as const) {
	process.on(sig, () => {
		void shutdown().finally(() => process.exit(0));
	});
}

function isMacBundleSigned(): boolean {
	return detectMacBundleCodeSigned({
		platform: process.platform,
		isPackaged: app.isPackaged,
		execPath: process.execPath,
		env: process.env
	});
}

async function relaunchCleanly(execPath?: string): Promise<void> {
	delete process.env.REPOSE_DESKTOP_WRAPPER_OZONE;
	delete process.env.REPOSE_DESKTOP_LATCH_INCREMENTED;
	await shutdown();
	if (execPath) {
		app.relaunch({ execPath, args: stripWrapperRelaunchArgs(process.argv) });
	} else {
		app.relaunch();
	}
	app.exit(0);
}

void app.whenReady().then(async () => {
	writeBenchEvent('app_ready');
	const userDataDir = safeUserDataDir() || path.join(os.tmpdir(), 'repose-desktop');

	diagLog.log('app_start', {
		version: app.getVersion(),
		platform: process.platform,
		arch: process.arch,
		gpu: linuxGpuDecision?.reason ?? (isHeadless ? 'headless' : 'native'),
		disable_gpu_compositing: linuxGpuDecision?.disableGpuCompositing ?? isHeadless
	});

	powerMonitor.on('resume', onPowerResume);
	powerMonitor.on('unlock-screen', onPowerUnlock);
	screen.on('display-metrics-changed', onDisplayMetricsChanged);
	displayRecoveryListenersRegistered = true;

	updater = new DesktopUpdater({
		currentVersion: app.getVersion(),
		userDataDir,
		appRoot,
		resourcesPath: process.resourcesPath,
		execPath: process.execPath,
		isPackaged: app.isPackaged,
		isMacCodeSigned: isMacBundleSigned(),
		diagLog,
		macAutoUpdater: process.platform === 'darwin' ? autoUpdater : undefined,
		runMacSquirrelQuitAndInstall: (quitAndInstall) => {
			void shutdown().finally(() => {
				quitLifecycle.markShutdownDone();
				for (const w of BrowserWindow.getAllWindows()) {
					if (!w.isDestroyed()) w.destroy();
				}
				quitAndInstall();
			});
		},
		runMacDirectSwapAndExit: (spawnSwapper) => {
			void shutdown().finally(() => {
				quitLifecycle.markShutdownDone();
				for (const w of BrowserWindow.getAllWindows()) {
					if (!w.isDestroyed()) w.destroy();
				}
				spawnSwapper();
				app.exit(0);
			});
		},
		relaunchApp: (execPath) => {
			void relaunchCleanly(execPath);
		},
		getDaemonVersion: () => (sidecar.isRunning ? sidecar.info.version : undefined)
	});
	updater.onStatus((st) => broadcastUpdateStatus(st));

	// Boot health latch: auto-rollback if a newly updated portable build crashed twice before healthy.
	const bootOutcome = updater.checkBootHealthLatch();
	if (bootOutcome.rolledBack) {
		const ownership = updater.getInstallOwnership();
		const wrapper = ownership.installRoot
			? path.join(ownership.installRoot, 'current', 'repose-desktop')
			: undefined;
		await relaunchCleanly(wrapper && fs.existsSync(wrapper) ? wrapper : undefined);
		return;
	}

	if (devUrl) {
		rendererBaseUrl = devUrl.replace(/\/$/, '');
	} else {
		protocol.handle(RENDERER_SCHEME, (req) => rendererStore.handleRequest(req));
		rendererBaseUrl = RENDERER_PROTOCOL_ORIGIN;
	}

	await sidecarReadyPromise;
	if (quitLifecycle.isQuitRequested()) return;

	attachDaemonAuthHeaderHook();
	attachLoopbackPreviewHeaderHook();
	registerIPC();

	const initialDeep = process.argv.find((a) => a.startsWith('repose://'));
	if (initialDeep) {
		pendingDeepLink = parseDeepLink(initialDeep);
	}

	// On Linux/Windows, clear Electron's built-in default menu bar before creating
	// any window so File | Edit | View | Window | Help never appears even for a frame.
	if (process.platform !== 'darwin') {
		Menu.setApplicationMenu(null);
	}

	// Open and navigate the main window immediately before setting up menus/tray/SSE watcher.
	createMainWindow();

	let chromeInited = false;
	const triggerChromeInit = () => {
		if (chromeInited) return;
		chromeInited = true;
		initDeferredChrome();
	};
	triggerChromeInitRef = triggerChromeInit;
	setTimeout(triggerChromeInit, 600);
}).catch(async (err) => {
	const rawMsg = err instanceof Error ? err.message : String(err);
	diagLog.log('startup_fatal', { error: rawMsg });
	console.error('Repose Desktop failed to start:', err);

	// If a freshly applied portable OTA failed fatally on startup, roll back immediately.
	const rollback = updater?.rollbackIfPendingOnFatalError();
	if (rollback?.rolledBack) {
		const ownership = updater?.getInstallOwnership();
		const wrapper = ownership?.installRoot
			? path.join(ownership.installRoot, 'current', 'repose-desktop')
			: undefined;
		await relaunchCleanly(wrapper && fs.existsSync(wrapper) ? wrapper : undefined);
		return;
	}

	if (!isHeadless) {
		const stderrSummary = sidecar.getLastStderrSummary();
		const detail = stderrSummary
			? `\n\nLast daemon output:\n${sanitizeLogText(stderrSummary, 500)}`
			: '';
		dialog.showErrorBox(
			'Repose failed to start',
			`${sanitizeLogText(rawMsg, 400)}${detail}`
		);
	}
	await shutdown();
	app.exit(1);
});
