import http from 'node:http';
import { Notification } from 'electron';
import type { BootstrapPrefetcher } from './bootstrapPrefetch';
import type { SidecarManager } from './sidecar';
import type { DesktopTray, TrayForwardSummary, TrayMachineSummary } from './tray';

export interface NotificationTarget {
	machine?: string;
	askId?: string;
	threadId?: string;
}

interface DaemonNotificationPayload {
	id: string;
	kind: string;
	title: string;
	body: string;
	machine?: string;
	ask_id?: string;
	thread_id?: string;
}

const MAX_SEEN_NOTIFICATIONS = 500;

export class DaemonEventWatcher {
	private req: http.ClientRequest | null = null;
	private retryTimer: ReturnType<typeof setTimeout> | null = null;
	private stopped = false;
	private backgrounded = false;
	private attempt = 0;
	private readonly seenNotifIds = new Set<string>();

	constructor(
		private readonly sidecar: SidecarManager,
		private readonly tray: DesktopTray,
		private readonly onNotificationClick: (target: NotificationTarget) => void,
		private readonly bootstrapPrefetch?: BootstrapPrefetcher
	) {}

	start(): void {
		if (this.stopped) return;
		void this.syncInitialState();
		this.connect();
	}

	stop(): void {
		this.stopped = true;
		if (this.retryTimer) {
			clearTimeout(this.retryTimer);
			this.retryTimer = null;
		}
		if (this.req) {
			this.req.destroy();
			this.req = null;
		}
	}

	/**
	 * Tears down the current SSE stream and immediately reconnects against the
	 * sidecar's refreshed endpoint/token (e.g. after a mid-session daemon restart).
	 */
	reconnect(): void {
		if (this.stopped) return;
		if (this.retryTimer) {
			clearTimeout(this.retryTimer);
			this.retryTimer = null;
		}
		if (this.req) {
			const old = this.req;
			this.req = null;
			try {
				old.destroy();
			} catch {
				// Ignore teardown error.
			}
		}
		this.attempt = 0;
		void this.syncInitialState();
		this.connect();
	}

	private async syncInitialState(): Promise<void> {
		try {
			const cachedFleet = this.bootstrapPrefetch?.peek('/desktop/v1/fleet');
			const cachedTunnels = this.bootstrapPrefetch?.peek('/desktop/v1/tunnels');
			// In cloud mode, if fleet/tunnels are still in-flight or haven't arrived yet,
			// avoid firing a duplicate remote /fleet request on startup — the SSE stream
			// will push fleet_updated/tunnel_updated as soon as the daemon finishes syncing.
			const isCloud = this.sidecar.info.mode === 'cloud';
			const [fleetRes, tunnelsRes] = await Promise.all([
				cachedFleet
					? Promise.resolve(cachedFleet)
					: isCloud
						? Promise.resolve(null)
						: this.sidecar.request('/desktop/v1/fleet', { timeoutMs: 5_000 }).catch(() => null),
				cachedTunnels
					? Promise.resolve(cachedTunnels)
					: isCloud
						? Promise.resolve(null)
						: this.sidecar.request('/desktop/v1/tunnels', { timeoutMs: 5_000 }).catch(() => null)
			]);
			if (fleetRes && fleetRes.status === 200) {
				const fleet = JSON.parse(fleetRes.bodyText) as {
					machines?: TrayMachineSummary[];
					needs_you_count?: number;
				};
				this.tray.update({
					machines: Array.isArray(fleet.machines) ? fleet.machines : [],
					needsYouCount: typeof fleet.needs_you_count === 'number' ? fleet.needs_you_count : 0
				});
			}
			if (tunnelsRes && tunnelsRes.status === 200) {
				const tunnels = JSON.parse(tunnelsRes.bodyText) as {
					forwards?: TrayForwardSummary[];
				};
				this.tray.update({
					forwards: Array.isArray(tunnels.forwards) ? tunnels.forwards : []
				});
			}
		} catch {
			// Best-effort initial tray hydration.
		}
	}

	private connect(): void {
		if (this.stopped || !this.sidecar.isRunning) return;
		const ep = this.sidecar.info;
		const reqOpts: http.RequestOptions = ep.socket
			? {
					socketPath: ep.socket,
					path: '/desktop/v1/events',
					method: 'GET',
					headers: {
						Accept: 'text/event-stream',
						Authorization: `Bearer ${ep.token}`
					}
				}
			: (() => {
					const [host, portStr] = ep.addr.split(':');
					return {
						hostname: host,
						port: Number(portStr),
						path: '/desktop/v1/events',
						method: 'GET',
						headers: {
							Accept: 'text/event-stream',
							Authorization: `Bearer ${ep.token}`
						}
					};
				})();

		const req = http.request(
			reqOpts,
			(res) => {
				if (res.statusCode !== 200) {
					res.resume();
					this.scheduleReconnect();
					return;
				}
				this.attempt = 0;
				let buffer = '';
				let curEvent = '';
				let curData = '';

				const flushFrame = () => {
					if (curData) {
						this.handleFrame(curEvent, curData);
					}
					curEvent = '';
					curData = '';
				};

				res.setEncoding('utf8');
				res.on('data', (chunk: string) => {
					buffer += chunk;
					let idx: number;
					while ((idx = buffer.indexOf('\n')) !== -1) {
						const line = buffer.slice(0, idx).replace(/\r$/, '');
						buffer = buffer.slice(idx + 1);
						if (line === '') {
							flushFrame();
						} else if (line.startsWith('event:')) {
							curEvent = line.slice(6).trim();
						} else if (line.startsWith('data:')) {
							curData += (curData ? '\n' : '') + line.slice(5).trim();
						}
					}
				});

				res.on('end', () => {
					if (!this.stopped) this.scheduleReconnect();
				});
				res.on('error', () => {
					if (!this.stopped) this.scheduleReconnect();
				});
			}
		);

		req.on('error', () => {
			if (!this.stopped) this.scheduleReconnect();
		});
		req.end();
		this.req = req;
	}

	setBackgrounded(bg: boolean): void {
		this.backgrounded = bg;
		// When foregrounded while waiting on a long backoff retry, reconnect promptly.
		if (!bg && !this.stopped && this.retryTimer && !this.req) {
			clearTimeout(this.retryTimer);
			this.retryTimer = null;
			this.attempt = 0;
			this.connect();
		}
	}

	private scheduleReconnect(): void {
		if (this.stopped) return;
		if (this.retryTimer) clearTimeout(this.retryTimer);
		const base = this.backgrounded ? 5_000 : 1_000;
		const cap = this.backgrounded ? 60_000 : 15_000;
		const delay = Math.min(cap, base * Math.pow(2, Math.min(this.attempt, 4)));
		this.attempt += 1;
		this.retryTimer = setTimeout(() => {
			this.retryTimer = null;
			this.connect();
		}, delay);
	}

	private handleFrame(eventName: string, dataText: string): void {
		let frame: { type?: string; machine?: string; payload?: unknown };
		try {
			frame = JSON.parse(dataText) as { type?: string; machine?: string; payload?: unknown };
		} catch {
			return;
		}
		const evType = eventName || frame.type || '';

		if (evType === 'fleet_updated' && frame.payload && typeof frame.payload === 'object') {
			const fleet = frame.payload as {
				machines?: TrayMachineSummary[];
				needs_you_count?: number;
			};
			this.tray.update({
				machines: Array.isArray(fleet.machines) ? fleet.machines : [],
				needsYouCount: typeof fleet.needs_you_count === 'number' ? fleet.needs_you_count : 0
			});
			return;
		}

		if (evType === 'tunnel_updated' && frame.payload && typeof frame.payload === 'object') {
			const tunnels = frame.payload as { forwards?: TrayForwardSummary[] };
			this.tray.update({
				forwards: Array.isArray(tunnels.forwards) ? tunnels.forwards : []
			});
			return;
		}

		if (evType === 'notification' && frame.payload && typeof frame.payload === 'object') {
			const notif = frame.payload as DaemonNotificationPayload;
			this.showOsNotification(notif);
		}
	}

	private showOsNotification(notif: DaemonNotificationPayload): void {
		if (process.env.REPOSE_DESKTOP_HEADLESS === '1') return;
		if (!notif.id || this.seenNotifIds.has(notif.id)) return;
		this.seenNotifIds.add(notif.id);
		if (this.seenNotifIds.size > MAX_SEEN_NOTIFICATIONS) {
			const oldest = this.seenNotifIds.values().next().value;
			if (oldest) this.seenNotifIds.delete(oldest);
		}

		if (!Notification.isSupported()) return;
		const osNotif = new Notification({
			title: notif.title || 'Repose',
			body: notif.body || ''
		});
		osNotif.on('click', () => {
			this.onNotificationClick({
				machine: notif.machine,
				askId: notif.ask_id || undefined,
				threadId: notif.thread_id || undefined
			});
		});
		osNotif.show();
	}
}
