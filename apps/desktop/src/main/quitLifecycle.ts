export interface ClosableMainWindow {
	readonly id: number;
	isDestroyed(): boolean;
	isWebContentsDestroyed(): boolean;
	isWebContentsCrashed(): boolean;
	sendFlushBeforeClose(flushId: string): void;
	persistBounds(): void;
	close(): void;
}

export interface PreventableEvent {
	preventDefault(): void;
}

export interface QuitLifecycleDeps {
	platform: NodeJS.Platform;
	isHeadless: boolean;
	flushTimeoutMs?: number;
	registerFlushCompleteListener: (cb: (flushId: string) => void) => () => void;
	runShutdown: () => Promise<void>;
	requestAppQuit: () => void;
	exitApp: (code: number) => void;
}

/**
 * Coordinates Electron's `before-quit`, main-window close-flush handshake, and
 * `will-quit` shutdown across macOS, Linux, and Windows.
 *
 * Why this exists:
 * Calling `event.preventDefault()` inside `BrowserWindow`'s `close` listener
 * aborts an in-progress `app.quit()` (`NSTerminateCancel` on macOS). On Linux
 * and Windows with a single window, `window-all-closed` accidentally masked
 * that abort by calling `app.quit()` a second time; on macOS (where
 * `window-all-closed` intentionally keeps the app running in the Dock) and on
 * every platform when a pop-out browser window was open, `Cmd+Q` / `Ctrl+Q` /
 * Dock Quit / Tray Quit never terminated the app.
 *
 * Handling the close-flush inside `before-quit` (and resuming `app.quit()`
 * once the flush settles) drains pending `workspace-state` writes while
 * guaranteeing every quit entrypoint closes all windows and exits cleanly.
 */
export class QuitLifecycleController {
	private quitRequested = false;
	private quitting = false;
	private shutdownDone = false;
	private willQuitAttached = false;

	private mainWin: ClosableMainWindow | null = null;
	private mainWinWorkspaceReady = false;
	private mainWinFlushCompleted = false;
	private mainWinFlushInFlight: Promise<void> | null = null;
	private mainWinFlushCancel: (() => void) | null = null;
	private quitResumeScheduled = false;
	private flushSeq = 1;

	constructor(private readonly deps: QuitLifecycleDeps) {}

	isQuitting(): boolean {
		return this.quitting;
	}

	isQuitRequested(): boolean {
		return this.quitRequested || this.quitting;
	}

	isShutdownDone(): boolean {
		return this.shutdownDone;
	}

	isMainWindowWorkspaceReady(): boolean {
		return Boolean(this.mainWin && !this.mainWin.isDestroyed() && this.mainWinWorkspaceReady);
	}

	markQuitting(): void {
		this.quitting = true;
		this.quitRequested = true;
	}

	markShutdownDone(): void {
		this.shutdownDone = true;
		this.quitting = true;
		this.quitRequested = true;
	}

	attachMainWindow(win: ClosableMainWindow): void {
		if (this.mainWin && this.mainWin !== win) {
			this.mainWinFlushCancel?.();
		}
		this.mainWin = win;
		this.mainWinWorkspaceReady = false;
		this.mainWinFlushCompleted = false;
		this.mainWinFlushInFlight = null;
		this.mainWinFlushCancel = null;
		this.quitResumeScheduled = false;
	}

	markMainWindowWorkspaceReady(senderId: number): void {
		if (this.mainWin && !this.mainWin.isDestroyed() && this.mainWin.id === senderId) {
			this.mainWinWorkspaceReady = true;
		}
	}

	onMainWindowClosed(win: ClosableMainWindow): void {
		if (this.mainWin !== win) return;
		const cancel = this.mainWinFlushCancel;
		this.mainWin = null;
		this.mainWinWorkspaceReady = false;
		this.mainWinFlushCompleted = false;
		this.mainWinFlushInFlight = null;
		this.mainWinFlushCancel = null;
		cancel?.();
	}

	private needsMainWindowFlush(): boolean {
		const win = this.mainWin;
		return Boolean(
			win &&
				!this.quitting &&
				!this.shutdownDone &&
				!this.mainWinFlushCompleted &&
				this.mainWinWorkspaceReady &&
				!this.deps.isHeadless &&
				!win.isDestroyed() &&
				!win.isWebContentsDestroyed() &&
				!win.isWebContentsCrashed()
		);
	}

	private ensureMainWindowFlush(): Promise<void> {
		if (this.mainWinFlushInFlight) {
			return this.mainWinFlushInFlight;
		}
		if (!this.needsMainWindowFlush()) {
			if (this.mainWin) {
				this.mainWinFlushCompleted = true;
			}
			return Promise.resolve();
		}

		const win = this.mainWin!;
		win.persistBounds();
		const flushId = `close-${this.flushSeq++}`;
		const timeoutMs = this.deps.flushTimeoutMs ?? 500;

		const promise = new Promise<void>((resolve) => {
			let settled = false;
			let unsubscribe: (() => void) | null = null;
			let capTimer: ReturnType<typeof setTimeout> | null = null;

			const settle = () => {
				if (settled) return;
				settled = true;
				if (capTimer) {
					clearTimeout(capTimer);
					capTimer = null;
				}
				unsubscribe?.();
				unsubscribe = null;
				if (this.mainWin === win) {
					this.mainWinFlushCompleted = true;
					this.mainWinFlushInFlight = null;
					this.mainWinFlushCancel = null;
				}
				resolve();
			};

			unsubscribe = this.deps.registerFlushCompleteListener((id) => {
				if (id === flushId) settle();
			});
			capTimer = setTimeout(settle, timeoutMs);
			this.mainWinFlushCancel = settle;

			try {
				win.sendFlushBeforeClose(flushId);
			} catch {
				settle();
			}
		});

		if (!this.mainWinFlushCompleted && this.mainWin === win) {
			this.mainWinFlushInFlight = promise;
		}
		return promise;
	}

	onBeforeQuit(event: PreventableEvent): void {
		this.quitRequested = true;
		if (this.quitting || this.shutdownDone) {
			return;
		}
		if (!this.needsMainWindowFlush()) {
			if (this.mainWin && !this.mainWin.isDestroyed()) {
				this.mainWin.persistBounds();
			}
			return;
		}
		event.preventDefault();
		const flushPromise = this.ensureMainWindowFlush();
		if (!this.quitResumeScheduled) {
			this.quitResumeScheduled = true;
			void flushPromise.finally(() => {
				this.quitResumeScheduled = false;
				if (!this.quitting && !this.shutdownDone) {
					this.deps.requestAppQuit();
				}
			});
		}
	}

	onMainWindowClose(win: ClosableMainWindow, event: PreventableEvent): void {
		if (this.mainWin !== win) return;
		win.persistBounds();
		if (!this.needsMainWindowFlush()) {
			return;
		}
		event.preventDefault();
		if (this.mainWinFlushInFlight) {
			return;
		}
		const flushPromise = this.ensureMainWindowFlush();
		void flushPromise.finally(() => {
			if (this.quitting || this.shutdownDone) return;
			if (this.quitRequested) {
				if (!this.quitResumeScheduled) {
					this.deps.requestAppQuit();
				}
				return;
			}
			if (!win.isDestroyed()) {
				win.close();
			}
		});
	}

	onWillQuit(event: PreventableEvent): void {
		if (this.shutdownDone) return;
		event.preventDefault();
		this.quitting = true;
		this.quitRequested = true;
		if (this.willQuitAttached) return;
		this.willQuitAttached = true;
		void this.deps.runShutdown().finally(() => {
			this.shutdownDone = true;
			if (this.deps.platform === 'darwin') {
				this.deps.requestAppQuit();
			} else {
				this.deps.exitApp(0);
			}
		});
	}
}
