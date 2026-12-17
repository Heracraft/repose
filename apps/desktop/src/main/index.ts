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
	protocol,
	screen,
	session,
	shell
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
import type { UpdateChannel } from './ota/manifest';
import { DesktopUpdater, type OtaUpdateStatus } from './ota/updater';
import { RendererProtocolStore } from './rendererServer';
import {
	reapStaleDaemonSockets,
	SidecarManager,
	type SidecarOptions
} from './sidecar';
import { DesktopTray } from './tray';
import {
	isAllowedExternalUrl,
	isTrustedDaemonUrl,
	parseDeepLink,
	sanitizeLoopbackSubframeHeaders,
	type DeepLinkTarget
} from './urlSafety';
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
const isHeadless =
	process.env.REPOSE_DESKTOP_HEADLESS === '1' || process.argv.includes('--headless');
const traceStartupEnabled =
	process.env.REPOSE_DESKTOP_TRACE === '1' || process.argv.includes('--trace-startup');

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
app.commandLine.appendSwitch(
	'disable-features',
	'AutofillServerCommunication,CertificateTransparencyComponentUpdater,MediaRouter,OptimizationHints,Translate,BackForwardCache,AcceptCHFrame'
);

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
		}
		traceStartup('gpu_mode', {
			ozone: linuxGpuDecision.ozonePlatform ?? 'cli',
			disable_gpu: linuxGpuDecision.disableGpu,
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
const modeArg = getArgValue('--mode') as SidecarOptions['mode'] | undefined;
const sidecarOpts: SidecarOptions = {
	mode: modeArg || (process.env.REPOSE_DESKTOP_MODE as SidecarOptions['mode']) || 'auto',
	workspaceUrl: getArgValue('--workspace-url') || process.env.REPOSE_WORKSPACE_URL,
	localDir: getArgValue('--local-dir') || process.env.REPOSE_LOCAL_DIR,
	apiUrl: getArgValue('--api-url') || process.env.REPOSE_API_URL,
	resourcesPath: process.resourcesPath,
	appRoot
};
const devUrl = process.env.REPOSE_DESKTOP_DEV_URL?.trim();

if (!devUrl) {
	rendererStore.warmSyncIndexAndAsyncAssets();
}

const sidecarReadyPromise = sidecar.start(sidecarOpts).then(() => {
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
let triggerChromeInitRef: (() => void) | null = null;
let quitting = false;
let shutdownPromise: Promise<void> | null = null;
let shutdownDone = false;
let workspaceReadySeen = false;
let relaunchingForGpuFallback = false;
let closeFlushSeq = 1;

function copyDiagnosticInfoToClipboard(): void {
	const gpuMode = linuxGpuDecision
		? `ozone=${linuxGpuDecision.ozonePlatform ?? 'cli'} disableGpu=${linuxGpuDecision.disableGpu} reason=${linuxGpuDecision.reason}`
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
		updateChannel: updStatus?.channel,
		updatePhase: updStatus?.phase,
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
	if (!mainWindow || mainWindow.isDestroyed() || !workspaceReadySeen) {
		pendingDeepLink = target;
		return;
	}
	if (mainWindow.isMinimized()) mainWindow.restore();
	mainWindow.show();
	mainWindow.focus();
	mainWindow.webContents.send('desktop:focus-target', target);
}

function sendMenuAction(action: string): void {
	if (!mainWindow || mainWindow.isDestroyed()) return;
	if (!mainWindow.isVisible()) mainWindow.show();
	mainWindow.focus();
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
		try {
			const parsed = new URL(targetUrl);
			if (parsed.origin === allowedOrigin) return;
			event.preventDefault();
			if (isAllowedExternalUrl(targetUrl)) {
				void shell.openExternal(targetUrl);
			}
		} catch {
			event.preventDefault();
		}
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
			backgroundThrottling: true,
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

	const allowedOrigin = new URL(rendererBaseUrl).origin;
	hardenWebContents(win, allowedOrigin);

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
	// (capped at 500ms) before destroying the window.
	let closeFlushCompleted = false;
	let closeFlushInFlight = false;
	win.on('close', (event) => {
		persistBoundsNow();
		if (closeFlushCompleted || win.isDestroyed() || !workspaceReadySeen || isHeadless) {
			return;
		}
		event.preventDefault();
		if (closeFlushInFlight) return;
		closeFlushInFlight = true;

		const flushId = `close-${closeFlushSeq++}`;
		let settled = false;
		const finishClose = () => {
			if (settled) return;
			settled = true;
			clearTimeout(capTimer);
			ipcMain.removeListener('desktop:flush-complete', onComplete);
			closeFlushCompleted = true;
			closeFlushInFlight = false;
			if (!win.isDestroyed()) {
				win.destroy();
			}
		};
		const onComplete = (_ev: Electron.IpcMainEvent, id: string) => {
			if (id === flushId) finishClose();
		};
		const capTimer = setTimeout(finishClose, 500);
		ipcMain.on('desktop:flush-complete', onComplete);
		try {
			win.webContents.send('desktop:flush-before-close', flushId);
		} catch {
			finishClose();
		}
	});

	win.on('hide', () => {
		win.webContents.setBackgroundThrottling(true);
		watcher?.setBackgrounded(true);
	});

	win.on('minimize', () => {
		win.webContents.setBackgroundThrottling(true);
		watcher?.setBackgrounded(true);
	});

	win.on('show', () => {
		watcher?.setBackgrounded(false);
	});

	win.on('restore', () => {
		watcher?.setBackgrounded(false);
	});

	win.on('closed', () => {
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
			backgroundThrottling: true,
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

	const allowedOrigin = new URL(rendererBaseUrl).origin;
	hardenWebContents(win, allowedOrigin);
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
	ipcMain.on('desktop:request-port', (event) => {
		if (!trustedWebContentsIds.has(event.sender.id)) return;
		const { port1, port2 } = new MessageChannelMain();
		const portControllers = new Map<
			number,
			{ controller: AbortController; preserveOnClose: boolean }
		>();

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
		event.sender.once('destroyed', () => {
			for (const [id, entry] of portControllers.entries()) {
				if (!entry.preserveOnClose) {
					entry.controller.abort();
				}
				portControllers.delete(id);
			}
			// Defer port1.close() briefly so any buffered renderer close/pagehide
			// PUT /desktop/v1/workspace-state frame drains into sidecar.request().
			setTimeout(() => {
				try {
					port1.close();
				} catch {
					// Ignore double-close.
				}
			}, 100);
		});
		event.sender.postMessage('desktop:ipc-port', null, [port2]);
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

	ipcMain.on('desktop:needs-you-count', (_event, count: number) => {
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

	ipcMain.on('desktop:workspace-ready', (_event, meta: Record<string, unknown>) => {
		workspaceReadySeen = true;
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
	});
}

function attachDaemonAuthHeaderHook(): void {
	const ep = sidecar.info;
	const authValue = `Bearer ${ep.token}`;
	const filter = {
		urls: [`http://${ep.addr}/desktop/v1/*`, `ws://${ep.addr}/desktop/v1/*`]
	};
	session.defaultSession.webRequest.onBeforeSendHeaders(filter, (details, callback) => {
		const trusted =
			typeof details.webContentsId === 'number' &&
			trustedWebContentsIds.has(details.webContentsId) &&
			isTrustedDaemonUrl(details.url, ep.addr);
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
	if (quitting) return;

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
			if (quitting) return;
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
	shutdownPromise = (async () => {
		updater?.stop();
		watcher?.stop();
		tray?.destroy();
		rendererStore.releaseWarmCache();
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

// Linux GPU crash-loop watchdog: if the Chromium GPU process crashes before
// workspace_ready, immediately persist a fallback mode and relaunch ONCE rather
// than letting Chromium endure 3x 18-second GPU restarts (55s freeze).
app.on('child-process-gone', (_event, details) => {
	if (
		process.platform !== 'linux' ||
		isHeadless ||
		quitting ||
		workspaceReadySeen ||
		relaunchingForGpuFallback ||
		details.type !== 'GPU' ||
		(details.reason !== 'crashed' && details.exitCode === 0) ||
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
});

app.on('second-instance', (_event, argv) => {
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
	}
});

app.on('open-url', (event, url) => {
	event.preventDefault();
	const target = parseDeepLink(url);
	if (target) dispatchFocusTarget(target);
});

app.on('will-quit', (event) => {
	if (shutdownDone) return;
	event.preventDefault();
	void shutdown().finally(() => {
		shutdownDone = true;
		app.exit(0);
	});
});

app.on('window-all-closed', () => {
	if (process.platform !== 'darwin') {
		app.quit();
	}
});

app.on('activate', () => {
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
	if (process.platform !== 'darwin' || !app.isPackaged) return false;
	if (process.env.REPOSE_DESKTOP_MAC_SIGNED === '1') return true;
	const codeResources = path.resolve(process.execPath, '../../_CodeSignature/CodeResources');
	return fs.existsSync(codeResources);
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
		gpu: linuxGpuDecision?.reason ?? (isHeadless ? 'headless' : 'native')
	});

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
		relaunchApp: (execPath) => {
			void relaunchCleanly(execPath);
		}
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
