import { contextBridge, ipcRenderer } from 'electron';

interface BootstrapCacheEntry {
	status: number;
	headers: Record<string, string>;
	bodyText: string;
	usesLeft: number;
}

interface BootstrapSnapshot {
	expiresAt: number;
	entries: Record<string, BootstrapCacheEntry>;
}

interface DesktopInfoWire {
	version: string;
	platform: string;
	mode: 'cloud' | 'local' | 'demo';
	daemonAddr: string;
	isMac: boolean;
	popout?: { kind: 'browser'; machine: string } | null;
	bootstrap?: BootstrapSnapshot | null;
}

interface RequestInitWire {
	method?: string;
	headers?: Record<string, string>;
	body?: string;
	timeoutMs?: number;
	requestId?: string;
}

interface RequestResult {
	status: number;
	headers: Record<string, string>;
	bodyText: string;
}

interface UpdateStatusWire {
	phase: 'idle' | 'checking' | 'available' | 'downloading' | 'ready' | 'up-to-date' | 'error';
	channel: 'stable' | 'nightly';
	currentVersion: string;
	latestVersion?: string;
	releaseUrl?: string;
	installMode: string;
	selfUpdatable: boolean;
	upgradeHint?: string;
	progressPct?: number;
	error?: string;
	errorCode?: 'network' | 'verification' | 'install' | 'failed';
	errorStep?: 'check' | 'download' | 'verify' | 'extract' | 'swap' | 'handoff';
	checkedAt?: number;
	publishedAt?: string;
	assetSize?: number;
	previousVersion?: string;
	installedVersions?: Array<{ version: string; current: boolean; previous: boolean }>;
	skippedVersion?: string;
	skippedReason?: 'crash' | 'manual';
	daemonVersion?: string;
}

const rawInfo = ipcRenderer.sendSync('desktop:get-info') as DesktopInfoWire;
const { bootstrap: initialBootstrap, ...publicInfo } = rawInfo;
let currentDaemonAddr = publicInfo.daemonAddr;

let bootstrapExpiresAt = initialBootstrap?.expiresAt ?? 0;
const bootstrapCache = new Map<string, BootstrapCacheEntry>();
if (initialBootstrap && Date.now() < bootstrapExpiresAt) {
	for (const [k, v] of Object.entries(initialBootstrap.entries)) {
		bootstrapCache.set(k, v);
	}
}

function clearBootstrapCache(): void {
	if (bootstrapCache.size > 0) {
		bootstrapCache.clear();
	}
	bootstrapExpiresAt = 0;
}

// Track mid-session sidecar restarts so direct WebSocket/FormData URLs pick up the new loopback addr.
const daemonRestartListeners = new Set<(info: { daemonAddr: string; mode: string }) => void>();
ipcRenderer.on(
	'desktop:daemon-restarted',
	(_ev, payload: { daemonAddr?: string; mode?: string }) => {
		clearBootstrapCache();
		if (payload && typeof payload.daemonAddr === 'string' && payload.daemonAddr) {
			currentDaemonAddr = payload.daemonAddr;
		}
		const snap = {
			daemonAddr: currentDaemonAddr,
			mode: payload?.mode || publicInfo.mode
		};
		for (const cb of daemonRestartListeners) {
			try {
				cb(snap);
			} catch {
				// Isolate listener errors.
			}
		}
	}
);

// Explicit close-flush handshake: main sends desktop:flush-before-close with a flushId,
// preload runs registered flush handlers (e.g. draining PUT /desktop/v1/workspace-state)
// and replies desktop:flush-complete immediately once settled.
const beforeCloseHandlers = new Set<() => Promise<void> | void>();
ipcRenderer.on('desktop:flush-before-close', (_ev, flushId: string) => {
	const handlers = [...beforeCloseHandlers];
	if (handlers.length === 0) {
		ipcRenderer.send('desktop:flush-complete', flushId);
		return;
	}
	void Promise.allSettled(
		handlers.map((fn) => {
			try {
				return Promise.resolve(fn());
			} catch {
				return Promise.resolve();
			}
		})
	).finally(() => {
		ipcRenderer.send('desktop:flush-complete', flushId);
	});
});

// Establish a dedicated MessagePort to Electron main for ultra-low-latency request IPC.
let ipcPort: MessagePort | null = null;
let ipcPortSeq = 1;
const ipcPortPending = new Map<number, { resolve: (res: RequestResult) => void; requestId?: string }>();
const portIdByRequestId = new Map<string, number>();

function failAllPortPending(message: string): void {
	if (ipcPortPending.size === 0) return;
	const entries = Array.from(ipcPortPending.values());
	ipcPortPending.clear();
	portIdByRequestId.clear();
	const synthetic: RequestResult = {
		status: 503,
		headers: { 'content-type': 'application/json' },
		bodyText: JSON.stringify({
			error: { code: 'ipc_unavailable', message }
		})
	};
	for (const entry of entries) {
		entry.resolve(synthetic);
	}
}

function resetIpcPort(port: MessagePort | null, reason: string, requestFreshPort: boolean): void {
	const wasActive = ipcPort === port;
	if (port) {
		port.onmessage = null;
		port.onmessageerror = null;
		try {
			port.close();
		} catch {
			// Ignore close errors on already-closed ports.
		}
	}
	if (wasActive) {
		ipcPort = null;
		failAllPortPending(reason);
	}
	if (requestFreshPort) {
		ipcRenderer.send('desktop:request-port');
	}
}

ipcRenderer.on('desktop:ipc-port', (event) => {
	const port = event.ports?.[0];
	if (!port) return;
	if (ipcPort && ipcPort !== port) {
		resetIpcPort(ipcPort, 'Desktop IPC channel reset', false);
	}
	port.onmessage = (msgEvent) => {
		const pair = msgEvent.data as [number, RequestResult];
		if (!Array.isArray(pair)) return;
		const entry = ipcPortPending.get(pair[0]);
		if (entry) {
			ipcPortPending.delete(pair[0]);
			if (entry.requestId) {
				portIdByRequestId.delete(entry.requestId);
			}
			entry.resolve(pair[1]);
		}
	};
	port.onmessageerror = () => {
		if (ipcPort === port) {
			resetIpcPort(port, 'Desktop IPC message error', true);
		}
	};
	port.start();
	ipcPort = port;
});
ipcRenderer.send('desktop:request-port');

function sendRequest(reqPath: string, init?: RequestInitWire): Promise<RequestResult> {
	if (ipcPort) {
		const port = ipcPort;
		const id = ipcPortSeq++;
		const reqId = init?.requestId;
		return new Promise<RequestResult>((resolve) => {
			ipcPortPending.set(id, { resolve, requestId: reqId });
			if (reqId) {
				portIdByRequestId.set(reqId, id);
			}
			try {
				port.postMessage([id, reqPath, init]);
			} catch {
				ipcPortPending.delete(id);
				if (reqId) {
					portIdByRequestId.delete(reqId);
				}
				resetIpcPort(port, 'Desktop IPC channel closed', true);
				void ipcRenderer.invoke('desktop:request', reqPath, init).then(resolve, () => {
					resolve({
						status: 503,
						headers: { 'content-type': 'application/json' },
						bodyText: JSON.stringify({
							error: { code: 'ipc_unavailable', message: 'Desktop IPC request failed' }
						})
					});
				});
			}
		});
	}
	return ipcRenderer.invoke('desktop:request', reqPath, init);
}

const infoProxy = Object.freeze({
	version: publicInfo.version,
	platform: publicInfo.platform,
	mode: publicInfo.mode,
	get daemonAddr() {
		return currentDaemonAddr;
	},
	isMac: publicInfo.isMac,
	popout: publicInfo.popout ?? null
});

const bridge = {
	info: infoProxy,

	request(reqPath: string, init?: RequestInitWire): Promise<RequestResult> {
		const method = init?.method ? init.method.toUpperCase() : 'GET';
		if (method !== 'GET') {
			clearBootstrapCache();
			return sendRequest(reqPath, init);
		}
		const hasConditionalHeader = Boolean(
			init?.headers &&
				Object.keys(init.headers).some((k) => k.toLowerCase() === 'if-none-match')
		);
		if (!hasConditionalHeader && bootstrapCache.size > 0) {
			if (Date.now() >= bootstrapExpiresAt) {
				clearBootstrapCache();
			} else {
				const hit = bootstrapCache.get(reqPath);
				if (hit) {
					hit.usesLeft -= 1;
					if (hit.usesLeft <= 0) {
						bootstrapCache.delete(reqPath);
					}
					return Promise.resolve({
						status: hit.status,
						headers: hit.headers,
						bodyText: hit.bodyText
					});
				}
			}
		}
		return sendRequest(reqPath, init);
	},

	cancelRequest(requestId: string): void {
		if (!requestId) return;
		const portId = portIdByRequestId.get(requestId);
		if (portId !== undefined && ipcPort) {
			const port = ipcPort;
			portIdByRequestId.delete(requestId);
			const pending = ipcPortPending.get(portId);
			ipcPortPending.delete(portId);
			pending?.resolve({ status: 499, headers: {}, bodyText: '' });
			try {
				port.postMessage(['cancel', portId]);
			} catch {
				resetIpcPort(port, 'Desktop IPC channel closed', true);
			}
			return;
		}
		ipcRenderer.send('desktop:cancel-request', requestId);
	},

	openExternal(url: string): Promise<{ ok: boolean; error?: string }> {
		return ipcRenderer.invoke('desktop:open-external', url);
	},

	popOutBrowser(machine: string): Promise<{ ok: boolean }> {
		return ipcRenderer.invoke('desktop:popout-browser', machine);
	},

	onMenuAction(cb: (action: string) => void): () => void {
		const listener = (_ev: Electron.IpcRendererEvent, action: string) => cb(action);
		ipcRenderer.on('desktop:menu-action', listener);
		return () => {
			ipcRenderer.removeListener('desktop:menu-action', listener);
		};
	},

	onFocusTarget(
		cb: (target: { machine?: string; askId?: string; threadId?: string; inspector?: string }) => void
	): () => void {
		const listener = (
			_ev: Electron.IpcRendererEvent,
			target: { machine?: string; askId?: string; threadId?: string; inspector?: string }
		) => cb(target);
		ipcRenderer.on('desktop:focus-target', listener);
		return () => {
			ipcRenderer.removeListener('desktop:focus-target', listener);
		};
	},

	onBeforeClose(cb: () => Promise<void> | void): () => void {
		beforeCloseHandlers.add(cb);
		return () => {
			beforeCloseHandlers.delete(cb);
		};
	},

	onDaemonRestarted(cb: (info: { daemonAddr: string; mode: string }) => void): () => void {
		daemonRestartListeners.add(cb);
		return () => {
			daemonRestartListeners.delete(cb);
		};
	},

	getUpdateStatus(): Promise<UpdateStatusWire> {
		return ipcRenderer.invoke('desktop:update-status');
	},

	checkForUpdates(): Promise<UpdateStatusWire> {
		return ipcRenderer.invoke('desktop:update-check');
	},

	applyUpdate(): Promise<{ ok: boolean; error?: string }> {
		return ipcRenderer.invoke('desktop:update-apply');
	},

	setUpdateChannel(channel: 'stable' | 'nightly'): Promise<UpdateStatusWire> {
		return ipcRenderer.invoke('desktop:update-channel', channel);
	},

	switchUpdateVersion(version: string): Promise<{ ok: boolean; error?: string }> {
		return ipcRenderer.invoke('desktop:update-switch-version', version);
	},

	copyDiagnostics(): Promise<{ ok: boolean }> {
		return ipcRenderer.invoke('desktop:copy-diagnostics');
	},

	onUpdateStatus(cb: (status: UpdateStatusWire) => void): () => void {
		const listener = (_ev: Electron.IpcRendererEvent, status: UpdateStatusWire) => cb(status);
		ipcRenderer.on('desktop:update-status', listener);
		return () => {
			ipcRenderer.removeListener('desktop:update-status', listener);
		};
	},

	reportNeedsYouCount(count: number): void {
		ipcRenderer.send('desktop:needs-you-count', count);
	},

	markWorkspaceReady(meta?: { machines: number; threads: number }): void {
		clearBootstrapCache();
		ipcRenderer.send('desktop:workspace-ready', meta ?? {});
	}
};

contextBridge.exposeInMainWorld('__REPOSE_DESKTOP__', Object.freeze(bridge));
