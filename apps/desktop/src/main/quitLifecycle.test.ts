import { afterEach, describe, expect, it, vi } from 'vitest';
import {
	QuitLifecycleController,
	type ClosableMainWindow,
	type PreventableEvent
} from './quitLifecycle';

interface SimWindow {
	readonly kind: 'main' | 'popout';
	readonly id: number;
	destroyed: boolean;
	webContentsDestroyed: boolean;
	webContentsCrashed: boolean;
	boundsPersistedCount: number;
	flushesSent: string[];
	close(): boolean;
	destroy(): void;
}

/**
 * Faithful simulator of Electron's C++ `app.quit()` / `BrowserWindow` lifecycle:
 * - `app.quit()` emits `before-quit`; if prevented, aborts (`will-quit` does NOT fire).
 * - Otherwise calls `win.close()` on every open window; if ANY window's `close`
 *   calls `event.preventDefault()`, Electron aborts `app.quit()` (`NSTerminateCancel`
 *   on macOS) and `will-quit` does NOT fire.
 * - When all windows close, `window-all-closed` fires (only calling `app.quit()` on
 *   non-darwin platforms, matching `apps/desktop/src/main/index.ts`).
 * - When `app.quit()` completes closing all windows cleanly, `will-quit` fires;
 *   if not prevented, `terminated` becomes `true`.
 */
function createElectronSim(opts: {
	platform: NodeJS.Platform;
	isHeadless?: boolean;
	flushTimeoutMs?: number;
	shutdownDelayMs?: number;
}) {
	const windows: SimWindow[] = [];
	const flushListeners = new Set<(flushId: string) => void>();
	let nextWinId = 1;

	let terminated = false;
	let exitCode: number | null = null;
	let shutdownCalls = 0;
	let quitCalls = 0;
	let activeQuitDepth = 0;

	const sim = {
		windows,
		flushListeners,
		get terminated() {
			return terminated;
		},
		get exitCode() {
			return exitCode;
		},
		get shutdownCalls() {
			return shutdownCalls;
		},
		get quitCalls() {
			return quitCalls;
		},
		controller: null as unknown as QuitLifecycleController,
		emitFlushComplete(flushId: string) {
			for (const cb of [...flushListeners]) {
				cb(flushId);
			}
		},
		createMainWindow(): { simWin: SimWindow; closable: ClosableMainWindow } {
			const id = nextWinId++;
			const simWin: SimWindow = {
				kind: 'main',
				id,
				destroyed: false,
				webContentsDestroyed: false,
				webContentsCrashed: false,
				boundsPersistedCount: 0,
				flushesSent: [],
				close() {
					if (simWin.destroyed) return true;
					let prevented = false;
					const ev: PreventableEvent = {
						preventDefault() {
							prevented = true;
						}
					};
					sim.controller.onMainWindowClose(closable, ev);
					if (prevented) return false;
					simWin.destroy();
					return true;
				},
				destroy() {
					if (simWin.destroyed) return;
					simWin.destroyed = true;
					simWin.webContentsDestroyed = true;
					const idx = windows.indexOf(simWin);
					if (idx >= 0) windows.splice(idx, 1);
					sim.controller.onMainWindowClosed(closable);
					if (windows.length === 0 && activeQuitDepth === 0) {
						onWindowAllClosed();
					}
				}
			};
			const closable: ClosableMainWindow = {
				id,
				isDestroyed: () => simWin.destroyed,
				isWebContentsDestroyed: () => simWin.webContentsDestroyed,
				isWebContentsCrashed: () => simWin.webContentsCrashed,
				sendFlushBeforeClose: (flushId) => {
					simWin.flushesSent.push(flushId);
				},
				persistBounds: () => {
					simWin.boundsPersistedCount += 1;
				},
				close: () => {
					simWin.close();
				}
			};
			windows.push(simWin);
			sim.controller.attachMainWindow(closable);
			return { simWin, closable };
		},
		createPopoutWindow(): SimWindow {
			const id = nextWinId++;
			const simWin: SimWindow = {
				kind: 'popout',
				id,
				destroyed: false,
				webContentsDestroyed: false,
				webContentsCrashed: false,
				boundsPersistedCount: 0,
				flushesSent: [],
				close() {
					if (simWin.destroyed) return true;
					simWin.destroy();
					return true;
				},
				destroy() {
					if (simWin.destroyed) return;
					simWin.destroyed = true;
					simWin.webContentsDestroyed = true;
					const idx = windows.indexOf(simWin);
					if (idx >= 0) windows.splice(idx, 1);
					if (windows.length === 0 && activeQuitDepth === 0) {
						onWindowAllClosed();
					}
				}
			};
			windows.push(simWin);
			return simWin;
		},
		appQuit(): void {
			if (terminated) return;
			quitCalls += 1;
			let beforePrevented = false;
			sim.controller.onBeforeQuit({
				preventDefault() {
					beforePrevented = true;
				}
			});
			if (beforePrevented) return;

			activeQuitDepth += 1;
			try {
				for (const w of [...windows]) {
					if (w.destroyed) continue;
					const closed = w.close();
					if (!closed) {
						// Electron aborts app.quit() immediately when any window cancels close.
						return;
					}
				}
			} finally {
				activeQuitDepth -= 1;
			}

			if (windows.length > 0) return;

			let willPrevented = false;
			sim.controller.onWillQuit({
				preventDefault() {
					willPrevented = true;
				}
			});
			if (!willPrevented) {
				terminated = true;
				exitCode = 0;
			}
		}
	};

	const onWindowAllClosed = () => {
		if (opts.platform !== 'darwin') {
			sim.appQuit();
		}
	};

	sim.controller = new QuitLifecycleController({
		platform: opts.platform,
		isHeadless: opts.isHeadless ?? false,
		flushTimeoutMs: opts.flushTimeoutMs ?? 500,
		registerFlushCompleteListener: (cb) => {
			flushListeners.add(cb);
			return () => {
				flushListeners.delete(cb);
			};
		},
		runShutdown: () => {
			shutdownCalls += 1;
			sim.controller.markQuitting();
			if (opts.shutdownDelayMs && opts.shutdownDelayMs > 0) {
				return new Promise((resolve) => setTimeout(resolve, opts.shutdownDelayMs));
			}
			return Promise.resolve();
		},
		requestAppQuit: () => sim.appQuit(),
		exitApp: (code) => {
			terminated = true;
			exitCode = code;
		}
	});

	return sim;
}

describe('QuitLifecycleController', () => {
	afterEach(() => {
		vi.useRealTimers();
	});

	it('quits cleanly on macOS Cmd+Q after flushing workspace state and running shutdown', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'darwin', shutdownDelayMs: 25 });
		const { simWin } = sim.createMainWindow();
		sim.controller.markMainWindowWorkspaceReady(simWin.id);

		// Cmd+Q / Dock Quit / Tray Quit triggers app.quit().
		sim.appQuit();
		expect(sim.terminated).toBe(false);
		expect(sim.controller.isQuitRequested()).toBe(true);
		expect(simWin.flushesSent).toHaveLength(1);
		expect(simWin.boundsPersistedCount).toBeGreaterThanOrEqual(1);
		expect(simWin.destroyed).toBe(false);

		// Renderer finishes workspace-state PUT and acknowledges flush.
		sim.emitFlushComplete(simWin.flushesSent[0]);
		await vi.advanceTimersByTimeAsync(0);
		expect(simWin.destroyed).toBe(true);
		expect(sim.shutdownCalls).toBe(1);
		expect(sim.terminated).toBe(false);

		// Shutdown finishes and macOS finishes via app.quit() (not app.exit(0)).
		await vi.advanceTimersByTimeAsync(30);
		expect(sim.terminated).toBe(true);
		expect(sim.exitCode).toBe(0);
		expect(sim.flushListeners.size).toBe(0);
	});

	it('quits cleanly on macOS Cmd+Q when a pop-out browser window is also open', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'darwin', shutdownDelayMs: 10 });
		const { simWin } = sim.createMainWindow();
		const popout = sim.createPopoutWindow();
		sim.controller.markMainWindowWorkspaceReady(simWin.id);

		sim.appQuit();
		expect(simWin.flushesSent).toHaveLength(1);
		expect(popout.destroyed).toBe(false);

		sim.emitFlushComplete(simWin.flushesSent[0]);
		await vi.advanceTimersByTimeAsync(20);
		expect(simWin.destroyed).toBe(true);
		expect(popout.destroyed).toBe(true);
		expect(sim.windows).toHaveLength(0);
		expect(sim.terminated).toBe(true);
		expect(sim.shutdownCalls).toBe(1);
	});

	it('quits cleanly on Linux/Windows Ctrl+Q even when a pop-out browser window is open', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'linux', shutdownDelayMs: 10 });
		const { simWin } = sim.createMainWindow();
		const popout = sim.createPopoutWindow();
		sim.controller.markMainWindowWorkspaceReady(simWin.id);

		sim.appQuit();
		expect(simWin.flushesSent).toHaveLength(1);

		sim.emitFlushComplete(simWin.flushesSent[0]);
		await vi.advanceTimersByTimeAsync(20);
		expect(simWin.destroyed).toBe(true);
		expect(popout.destroyed).toBe(true);
		expect(sim.windows).toHaveLength(0);
		expect(sim.terminated).toBe(true);
		expect(sim.exitCode).toBe(0);
		expect(sim.shutdownCalls).toBe(1);
	});

	it('keeps macOS app running on Cmd+W, resets per-window readiness on reopen, and quits on subsequent Cmd+Q', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'darwin', shutdownDelayMs: 10 });
		const first = sim.createMainWindow();
		sim.controller.markMainWindowWorkspaceReady(first.simWin.id);

		// Cmd+W closes only the window (does not call app.quit()).
		expect(first.simWin.close()).toBe(false);
		expect(first.simWin.flushesSent).toHaveLength(1);
		expect(sim.controller.isQuitRequested()).toBe(false);

		sim.emitFlushComplete(first.simWin.flushesSent[0]);
		await vi.advanceTimersByTimeAsync(0);
		expect(first.simWin.destroyed).toBe(true);
		expect(sim.windows).toHaveLength(0);
		expect(sim.terminated).toBe(false);
		expect(sim.shutdownCalls).toBe(0);

		// Dock activate reopens main window; workspaceReady is reset to false until the new window signals ready.
		const second = sim.createMainWindow();
		expect(sim.controller.isMainWindowWorkspaceReady()).toBe(false);

		// Cmd+Q before the reopened window finishes loading exits immediately without a 500ms flush stall.
		sim.appQuit();
		expect(second.simWin.flushesSent).toHaveLength(0);
		expect(second.simWin.destroyed).toBe(true);
		await vi.advanceTimersByTimeAsync(15);
		expect(sim.terminated).toBe(true);
		expect(sim.shutdownCalls).toBe(1);
	});

	it('handles Cmd+W immediately followed by Cmd+Q while close-flush is still in flight', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'darwin', shutdownDelayMs: 10 });
		const { simWin } = sim.createMainWindow();
		const popout = sim.createPopoutWindow();
		sim.controller.markMainWindowWorkspaceReady(simWin.id);

		// User clicks red close button / Cmd+W first.
		expect(simWin.close()).toBe(false);
		expect(simWin.flushesSent).toHaveLength(1);

		// 20ms later, before flush finishes, user presses Cmd+Q.
		sim.appQuit();
		// Must join the single in-flight flush rather than sending a duplicate flush.
		expect(simWin.flushesSent).toHaveLength(1);
		expect(sim.controller.isQuitRequested()).toBe(true);

		sim.emitFlushComplete(simWin.flushesSent[0]);
		await vi.advanceTimersByTimeAsync(20);
		expect(simWin.destroyed).toBe(true);
		expect(popout.destroyed).toBe(true);
		expect(sim.terminated).toBe(true);
		expect(sim.shutdownCalls).toBe(1);
	});

	it('deduplicates rapid repeated Cmd+Q presses during flush and during async shutdown', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'darwin', shutdownDelayMs: 50 });
		const { simWin } = sim.createMainWindow();
		sim.controller.markMainWindowWorkspaceReady(simWin.id);

		// Three rapid Cmd+Q presses while flush is in flight.
		sim.appQuit();
		sim.appQuit();
		sim.appQuit();
		expect(simWin.flushesSent).toHaveLength(1);

		sim.emitFlushComplete(simWin.flushesSent[0]);
		await vi.advanceTimersByTimeAsync(0);
		expect(sim.shutdownCalls).toBe(1);

		// Extra Cmd+Q presses while shutdown() is still running must not re-run shutdown.
		sim.appQuit();
		sim.appQuit();
		await vi.advanceTimersByTimeAsync(60);
		expect(sim.shutdownCalls).toBe(1);
		expect(sim.terminated).toBe(true);
	});

	it('still quits on macOS when the close-flush hits the 500ms timeout cap', async () => {
		vi.useFakeTimers();
		const sim = createElectronSim({ platform: 'darwin', flushTimeoutMs: 500, shutdownDelayMs: 10 });
		const { simWin } = sim.createMainWindow();
		sim.controller.markMainWindowWorkspaceReady(simWin.id);

		sim.appQuit();
		expect(simWin.flushesSent).toHaveLength(1);
		expect(sim.terminated).toBe(false);

		// Renderer never replies; 500ms cap finishes flush and resumes quit.
		await vi.advanceTimersByTimeAsync(520);
		expect(simWin.destroyed).toBe(true);
		expect(sim.terminated).toBe(true);
		expect(sim.shutdownCalls).toBe(1);
		expect(sim.flushListeners.size).toBe(0);
	});

	it('skips flush when the renderer crashed and cleans up listeners when OTA destroys windows mid-flush', async () => {
		vi.useFakeTimers();
		const crashedSim = createElectronSim({ platform: 'darwin' });
		const { simWin: crashedWin } = crashedSim.createMainWindow();
		crashedSim.controller.markMainWindowWorkspaceReady(crashedWin.id);
		crashedWin.webContentsCrashed = true;

		crashedSim.appQuit();
		expect(crashedWin.flushesSent).toHaveLength(0);
		await vi.advanceTimersByTimeAsync(0);
		expect(crashedSim.terminated).toBe(true);

		// External OTA destroy mid-flush cleans up listener immediately and lets Squirrel quitAndInstall exit cleanly.
		const otaSim = createElectronSim({ platform: 'darwin' });
		const { simWin: otaWin } = otaSim.createMainWindow();
		otaSim.controller.markMainWindowWorkspaceReady(otaWin.id);

		otaWin.close();
		expect(otaSim.flushListeners.size).toBe(1);
		otaSim.controller.markShutdownDone();
		otaWin.destroy();
		expect(otaSim.flushListeners.size).toBe(0);

		const quitsBefore = otaSim.quitCalls;
		await vi.advanceTimersByTimeAsync(600);
		expect(otaSim.quitCalls).toBe(quitsBefore);

		// Subsequent Squirrel.Mac quitAndInstall() app.quit() passes straight through without preventDefault.
		otaSim.appQuit();
		expect(otaSim.terminated).toBe(true);
	});
});
