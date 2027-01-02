import { spawn, type ChildProcess } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import readline from 'node:readline';

export interface EndpointInfo {
	addr: string;
	socket?: string;
	token: string;
	pid: number;
	version: string;
	mode: 'cloud' | 'local' | 'demo';
}

export interface SidecarOptions {
	mode?: 'auto' | 'cloud' | 'local' | 'demo';
	workspaceUrl?: string;
	localDir?: string;
	apiUrl?: string;
	allowedOrigins?: string[];
	binaryPath?: string;
	resourcesPath?: string;
	appRoot?: string;
	/** Max unexpected mid-session restarts within restartWindowMs (default: 3). */
	maxRestartsPerWindow?: number;
	/** Sliding window in ms for crash restart rate-limiting (default: 60000). */
	restartWindowMs?: number;
	/** Base backoff delay in ms before respawning after a mid-session crash (default: 250). */
	restartBaseBackoffMs?: number;
}

export interface SidecarRestartEvent {
	attempt: number;
	code: number | null;
	signal: NodeJS.Signals | null;
}

export interface SidecarCrashFatalEvent {
	code: number | null;
	signal: NodeJS.Signals | null;
	restartsInWindow: number;
	stderrSummary: string;
}

const STALE_SOCKET_RE = /^repose-dd-(\d+)-[0-9a-f]+\.sock$/;

function defaultIsPidAlive(pid: number): boolean {
	if (!Number.isInteger(pid) || pid <= 0) return false;
	try {
		process.kill(pid, 0);
		return true;
	} catch (err) {
		const code = (err as NodeJS.ErrnoException)?.code;
		// EPERM means the process exists (owned by another user); ESRCH means dead.
		return code === 'EPERM';
	}
}

/**
 * Reaps orphaned `/tmp/repose-dd-<pid>-<nonce>.sock` files left behind by
 * dead Electron/repose-desktop processes without touching live sessions.
 */
export function reapStaleDaemonSockets(
	tmpDir: string = os.tmpdir(),
	isPidAlive: (pid: number) => boolean = defaultIsPidAlive
): number {
	if (process.platform === 'win32') return 0;
	let removed = 0;
	let entries: string[];
	try {
		entries = fs.readdirSync(tmpDir);
	} catch {
		return 0;
	}
	for (const name of entries) {
		const m = STALE_SOCKET_RE.exec(name);
		if (!m) continue;
		const pid = Number(m[1]);
		if (pid === process.pid || isPidAlive(pid)) continue;
		try {
			fs.unlinkSync(path.join(tmpDir, name));
			removed += 1;
		} catch {
			// Ignore races or permission errors.
		}
	}
	return removed;
}

export interface SidecarRequestInit {
	method?: string;
	headers?: Record<string, string>;
	body?: string;
	timeoutMs?: number;
	signal?: AbortSignal;
}

export interface SidecarRequestResult {
	status: number;
	headers: Record<string, string>;
	bodyText: string;
}

interface PendingIpcCall {
	resolve: (res: SidecarRequestResult) => void;
	reject: (err: Error) => void;
	timer?: ReturnType<typeof setTimeout>;
	cleanup?: () => void;
}

class SidecarTimeoutError extends Error {
	constructor(reqPath: string, timeoutMs: number) {
		super(`Sidecar request timed out after ${timeoutMs}ms: ${reqPath}`);
		this.name = 'SidecarTimeoutError';
	}
}

class SidecarAbortError extends Error {
	constructor(reqPath: string) {
		super(`Sidecar request aborted: ${reqPath}`);
		this.name = 'AbortError';
	}
}

const IPC_V2_METHOD_CANCEL = 0xff;
const IPC_V2_FLAG_HAS_HEADERS = 1;
const IPC_V2_RESP_FLAG_JSON_CT = 1;
const IPC_V2_RESP_FLAG_HEADERS = 2;
const DEFAULT_SAFETY_TIMEOUT_MS = 180_000;
const IPC_V2_JSON_HEADERS: Record<string, string> = Object.freeze({
	'content-type': 'application/json; charset=utf-8'
});
const IPC_V2_EMPTY_HEADERS: Record<string, string> = Object.freeze({});
const HTTP_HANDSHAKE_END = Buffer.from('\r\n\r\n', 'ascii');

function encodeMethodCode(method: string): number {
	switch (method) {
		case 'GET':
			return 0;
		case 'POST':
			return 1;
		case 'PUT':
			return 2;
		case 'PATCH':
			return 3;
		case 'DELETE':
			return 4;
		case 'HEAD':
			return 5;
		default:
			return 0;
	}
}

export function parseEndpointLine(line: string): EndpointInfo | null {
	const trimmed = line.trim();
	if (!trimmed.startsWith('{')) return null;
	try {
		const parsed = JSON.parse(trimmed) as Partial<EndpointInfo>;
		if (
			typeof parsed.addr === 'string' &&
			parsed.addr.length > 0 &&
			typeof parsed.token === 'string' &&
			parsed.token.length > 0 &&
			typeof parsed.mode === 'string'
		) {
			return {
				addr: parsed.addr,
				socket: typeof parsed.socket === 'string' ? parsed.socket : '',
				token: parsed.token,
				pid: typeof parsed.pid === 'number' ? parsed.pid : 0,
				version: typeof parsed.version === 'string' ? parsed.version : '0.1.0-dev',
				mode: parsed.mode as EndpointInfo['mode']
			};
		}
	} catch {
		return null;
	}
	return null;
}

export function resolveSidecarBinary(opts: {
	binaryPath?: string;
	resourcesPath?: string;
	appRoot?: string;
}): string {
	const exe = process.platform === 'win32' ? 'repose-desktopd.exe' : 'repose-desktopd';
	const candidates: string[] = [];

	if (opts.binaryPath) candidates.push(opts.binaryPath);
	if (process.env.REPOSE_DESKTOPD_BIN) candidates.push(process.env.REPOSE_DESKTOPD_BIN);
	if (opts.resourcesPath) {
		candidates.push(path.join(opts.resourcesPath, 'bin', exe));
	}
	if (opts.appRoot) {
		candidates.push(path.join(opts.appRoot, 'dist', 'bin', exe));
		candidates.push(path.resolve(opts.appRoot, '..', '..', exe));
		candidates.push(path.resolve(opts.appRoot, '..', '..', 'bin', exe));
	}

	for (const candidate of candidates) {
		try {
			if (candidate && fs.existsSync(candidate) && fs.statSync(candidate).isFile()) {
				return candidate;
			}
		} catch {
			// Try next candidate.
		}
	}

	// Fall back to PATH resolution.
	return exe;
}

export class SidecarManager {
	private child: ChildProcess | null = null;
	private endpoint: EndpointInfo | null = null;
	private external = false;
	private ownedSocketPath = '';
	private parsedHost = '127.0.0.1';
	private parsedPort = 0;
	private authHeader = '';
	private defaultGetHeaders: Record<string, string> = {};
	private readonly agent = new http.Agent({
		keepAlive: true,
		maxSockets: 16,
		keepAliveMsecs: 60_000,
		scheduling: 'lifo'
	});

	// Persistent authenticated multiplexed binary IPC v2 socket upgraded via `GET /desktop/v1/ipc`.
	private ipcSocket: net.Socket | null = null;
	private ipcReady = false;
	private ipcConnecting = false;
	private ipcReadyWaiters: Array<() => void> = [];
	private ipcNextId = 1;
	private readonly ipcPending = new Map<number, PendingIpcCall>();
	private readonly pendingWrites = new Set<Promise<unknown>>();
	private stopped = false;
	private lastStartOpts: SidecarOptions = {};
	private lastStderrLines: string[] = [];
	private restartTimestamps: number[] = [];
	private restartingPromise: Promise<void> | null = null;
	private restartTimer: ReturnType<typeof setTimeout> | null = null;
	private restartTimerResolve: (() => void) | null = null;
	private readonly restartListeners = new Set<
		(ep: EndpointInfo, meta: SidecarRestartEvent) => void
	>();
	private readonly crashFatalListeners = new Set<(meta: SidecarCrashFatalEvent) => void>();

	onRestarted(cb: (ep: EndpointInfo, meta: SidecarRestartEvent) => void): () => void {
		this.restartListeners.add(cb);
		return () => {
			this.restartListeners.delete(cb);
		};
	}

	onCrashFatal(cb: (meta: SidecarCrashFatalEvent) => void): () => void {
		this.crashFatalListeners.add(cb);
		return () => {
			this.crashFatalListeners.delete(cb);
		};
	}

	getLastStderrSummary(): string {
		return this.lastStderrLines.slice(-8).join('\n');
	}

	/**
	 * Waits up to timeoutMs for any in-flight durable writes (such as
	 * PUT /desktop/v1/workspace-state during window close/quit) to drain before
	 * tearing down IPC and terminating repose-desktopd.
	 */
	async waitForPendingWrites(timeoutMs = 1500): Promise<void> {
		if (this.pendingWrites.size === 0) return;
		const snapshot = [...this.pendingWrites];
		await Promise.race([
			Promise.allSettled(snapshot).then(() => undefined),
			new Promise<void>((resolve) => setTimeout(resolve, timeoutMs))
		]);
	}

	private sendIpcCancel(id: number): void {
		if (!this.ipcReady || !this.ipcSocket || this.ipcSocket.destroyed) return;
		const frame = Buffer.allocUnsafe(12);
		frame.writeUInt32LE(id, 0);
		frame[4] = IPC_V2_METHOD_CANCEL;
		frame[5] = 0;
		frame.writeUInt16LE(0, 6);
		frame.writeUInt32LE(0, 8);
		try {
			this.ipcSocket.write(frame);
		} catch {
			// Ignore write error on closing socket.
		}
	}

	/**
	 * Waits briefly (up to timeoutMs, typically ~1ms on Unix domain sockets) for the
	 * binary IPC v2 upgrade to complete so Wave-1 bootstrap prefetches reuse the single
	 * persistent Unix socket instead of opening throwaway TCP connections.
	 */
	waitForIpc(timeoutMs = 20): Promise<boolean> {
		if (this.ipcReady) return Promise.resolve(true);
		if (!this.ipcConnecting) return Promise.resolve(false);
		return new Promise<boolean>((resolve) => {
			let done = false;
			const finish = (ok: boolean) => {
				if (done) return;
				done = true;
				clearTimeout(timer);
				resolve(ok);
			};
			const onReady = () => finish(this.ipcReady);
			const timer = setTimeout(() => {
				const idx = this.ipcReadyWaiters.indexOf(onReady);
				if (idx >= 0) this.ipcReadyWaiters.splice(idx, 1);
				finish(this.ipcReady);
			}, timeoutMs);
			this.ipcReadyWaiters.push(onReady);
		});
	}

	private flushIpcWaiters(): void {
		if (this.ipcReadyWaiters.length === 0) return;
		const list = this.ipcReadyWaiters.splice(0, this.ipcReadyWaiters.length);
		for (const fn of list) fn();
	}

	get info(): EndpointInfo {
		if (!this.endpoint) {
			throw new Error('repose-desktopd is not started');
		}
		return this.endpoint;
	}

	get isRunning(): boolean {
		return this.endpoint !== null;
	}

	private setEndpoint(ep: EndpointInfo): void {
		this.endpoint = ep;
		const colonIdx = ep.addr.lastIndexOf(':');
		this.parsedHost = colonIdx >= 0 ? ep.addr.slice(0, colonIdx) : '127.0.0.1';
		this.parsedPort = colonIdx >= 0 ? Number(ep.addr.slice(colonIdx + 1)) : 0;
		this.authHeader = `Bearer ${ep.token}`;
		this.defaultGetHeaders = { Authorization: this.authHeader };
		this.openIpcChannel();
	}

	private openIpcChannel(): void {
		if (this.stopped || this.ipcReady || this.ipcConnecting || !this.endpoint) return;
		this.ipcConnecting = true;
		const ep = this.endpoint;

		const sock = ep.socket
			? net.createConnection({ path: ep.socket })
			: net.createConnection({ host: this.parsedHost, port: this.parsedPort });

		if (!ep.socket) {
			sock.setNoDelay(true);
		}

		let upgraded = false;
		let rxBuf: Buffer = Buffer.alloc(0);

		const failAll = (reason: string) => {
			this.ipcConnecting = false;
			if (this.ipcSocket === sock) {
				this.ipcSocket = null;
				this.ipcReady = false;
			}
			this.flushIpcWaiters();
			if (this.ipcPending.size > 0) {
				const err = new Error(reason);
				for (const pending of this.ipcPending.values()) {
					if (pending.timer) clearTimeout(pending.timer);
					pending.cleanup?.();
					pending.reject(err);
				}
				this.ipcPending.clear();
			}
		};

		const processBinaryFrames = (buf: Buffer): Buffer => {
			let off = 0;
			const len = buf.length;
			while (len - off >= 12) {
				const id = buf.readUInt32LE(off);
				const status = buf.readUInt16LE(off + 4);
				const flags = buf.readUInt16LE(off + 6);
				const bodyLen = buf.readUInt32LE(off + 8);
				let cursor = off + 12;

				let hdrLen = 0;
				if ((flags & IPC_V2_RESP_FLAG_HEADERS) !== 0) {
					if (len - cursor < 2) break;
					hdrLen = buf.readUInt16LE(cursor);
					cursor += 2;
				}
				if (len - cursor < hdrLen + bodyLen) break;

				let headers: Record<string, string>;
				if ((flags & IPC_V2_RESP_FLAG_HEADERS) !== 0 && hdrLen > 0) {
					try {
						headers = JSON.parse(buf.toString('utf8', cursor, cursor + hdrLen)) as Record<string, string>;
					} catch {
						headers = IPC_V2_EMPTY_HEADERS;
					}
					cursor += hdrLen;
				} else if ((flags & IPC_V2_RESP_FLAG_JSON_CT) !== 0) {
					headers = IPC_V2_JSON_HEADERS;
				} else {
					headers = IPC_V2_EMPTY_HEADERS;
				}

				const bodyText = bodyLen > 0 ? buf.toString('utf8', cursor, cursor + bodyLen) : '';
				off = cursor + bodyLen;

				const pending = this.ipcPending.get(id);
				if (pending) {
					if (pending.timer) clearTimeout(pending.timer);
					pending.cleanup?.();
					this.ipcPending.delete(id);
					pending.resolve({ status, headers, bodyText });
				}
			}
			if (off === 0) return buf;
			if (off >= len) return Buffer.alloc(0);
			return buf.subarray(off);
		};

		sock.on('connect', () => {
			sock.write(
				`GET /desktop/v1/ipc HTTP/1.1\r\nHost: ${ep.addr}\r\nAuthorization: ${this.authHeader}\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n`
			);
		});

		sock.on('data', (chunk: Buffer) => {
			if (!upgraded) {
				rxBuf = rxBuf.length === 0 ? chunk : Buffer.concat([rxBuf, chunk]);
				const headerEnd = rxBuf.indexOf(HTTP_HANDSHAKE_END);
				if (headerEnd === -1) return;
				const statusPrefix = rxBuf.toString('ascii', 0, Math.min(headerEnd, 16));
				if (!statusPrefix.startsWith('HTTP/1.1 101')) {
					sock.destroy();
					return;
				}
				upgraded = true;
				this.ipcConnecting = false;
				this.ipcSocket = sock;
				this.ipcReady = true;
				this.flushIpcWaiters();
				const rest = rxBuf.subarray(headerEnd + 4);
				rxBuf = rest.length > 0 ? processBinaryFrames(rest) : Buffer.alloc(0);
				return;
			}
			// Fast path: zero-concat when no leftover partial frame exists (99.9% of calls).
			if (rxBuf.length === 0) {
				rxBuf = processBinaryFrames(chunk);
			} else {
				rxBuf = processBinaryFrames(Buffer.concat([rxBuf, chunk]));
			}
		});

		sock.on('error', () => {
			failAll('IPC channel error');
		});
		sock.on('close', () => {
			failAll('IPC channel closed');
		});
	}

	async start(opts: SidecarOptions = {}): Promise<EndpointInfo> {
		if (this.endpoint) return this.endpoint;
		this.stopped = false;
		this.lastStartOpts = { ...opts };
		this.lastStderrLines = [];

		// Support pre-started external daemon (dev / integration tests).
		const envAddr = process.env.REPOSE_DESKTOPD_ADDR?.trim();
		const envToken = process.env.REPOSE_DESKTOPD_TOKEN?.trim();
		if (envAddr && envToken) {
			this.external = true;
			const provisional: EndpointInfo = {
				addr: envAddr,
				socket: process.env.REPOSE_DESKTOPD_SOCKET?.trim() || '',
				token: envToken,
				pid: 0,
				version: '0.1.0-dev',
				mode: (opts.mode && opts.mode !== 'auto' ? opts.mode : 'cloud') as EndpointInfo['mode']
			};
			this.setEndpoint(provisional);
			try {
				const res = await this.request('/desktop/v1/health');
				if (res.status === 200) {
					const health = JSON.parse(res.bodyText) as { version?: string; mode?: EndpointInfo['mode'] };
					this.endpoint = {
						...provisional,
						version: health.version || provisional.version,
						mode: health.mode || provisional.mode
					};
				}
			} catch {
				// Keep provisional metadata if health probe fails transiently.
			}
			return this.endpoint!;
		}

		return this.spawnAndDiscover(this.lastStartOpts);
	}

	private async spawnAndDiscover(opts: SidecarOptions): Promise<EndpointInfo> {
		const bin = resolveSidecarBinary(opts);
		const mode = opts.mode || (process.env.REPOSE_DESKTOP_MODE as SidecarOptions['mode']) || 'auto';

		let sockPath = '';
		if (process.platform !== 'win32') {
			const nonce = crypto.randomBytes(4).toString('hex');
			sockPath = path.join(os.tmpdir(), `repose-dd-${process.pid}-${nonce}.sock`);
			this.ownedSocketPath = sockPath;
		}

		const args = [
			'--print-endpoint',
			'--mode',
			mode,
			'--socket',
			sockPath,
			'--parent-pid',
			String(process.pid),
			'--parent-stdin'
		];
		if (opts.workspaceUrl) args.push('--workspace-url', opts.workspaceUrl);
		if (opts.localDir) args.push('--local-dir', opts.localDir);
		if (opts.apiUrl) args.push('--api-url', opts.apiUrl);
		if (opts.allowedOrigins && opts.allowedOrigins.length > 0) {
			args.push('--allowed-origin', opts.allowedOrigins.join(','));
		}

		const child = spawn(bin, args, {
			stdio: ['pipe', 'pipe', 'pipe'],
			windowsHide: true
		});
		child.stdin?.on('error', () => {});
		this.child = child;

		const stderrLines: string[] = [];
		child.stderr?.on('data', (chunk: Buffer) => {
			const text = chunk.toString('utf8').trim();
			if (text) {
				stderrLines.push(text);
				if (stderrLines.length > 25) stderrLines.shift();
				this.lastStderrLines.push(text);
				if (this.lastStderrLines.length > 25) this.lastStderrLines.shift();
			}
		});

		const discovered = await new Promise<EndpointInfo>((resolve, reject) => {
			let settled = false;
			const timer = setTimeout(() => {
				if (settled) return;
				settled = true;
				reject(
					new Error(
						`Timed out waiting for repose-desktopd (${bin}) to print endpoint. stderr: ${stderrLines.join(' | ')}`
					)
				);
			}, 10_000);

			const rl = readline.createInterface({ input: child.stdout! });
			rl.on('line', (line) => {
				if (settled) return;
				const parsed = parseEndpointLine(line);
				if (parsed) {
					settled = true;
					clearTimeout(timer);
					rl.close();
					resolve(parsed);
				}
			});

			child.once('error', (err) => {
				if (settled) return;
				settled = true;
				clearTimeout(timer);
				rl.close();
				reject(new Error(`Failed to launch repose-desktopd (${bin}): ${err.message}`));
			});

			child.once('exit', (code, signal) => {
				if (settled) return;
				settled = true;
				clearTimeout(timer);
				rl.close();
				reject(
					new Error(
						`repose-desktopd exited before ready (code=${code}, signal=${signal}). stderr: ${stderrLines.join(' | ')}`
					)
				);
			});
		});

		this.setEndpoint(discovered);
		this.attachCrashSupervisor(child, sockPath);
		return discovered;
	}

	private attachCrashSupervisor(child: ChildProcess, sockPath: string): void {
		child.once('exit', (code, signal) => {
			if (this.stopped || this.external || this.child !== child) return;

			// Tear down stale IPC socket and endpoint before attempting restart.
			this.child = null;
			this.endpoint = null;
			this.ipcReady = false;
			this.ipcConnecting = false;
			if (this.ipcSocket) {
				try {
					this.ipcSocket.destroy();
				} catch {
					// Ignore.
				}
				this.ipcSocket = null;
			}
			if (sockPath) {
				try {
					fs.unlinkSync(sockPath);
				} catch {
					// Already removed or absent.
				}
				if (this.ownedSocketPath === sockPath) {
					this.ownedSocketPath = '';
				}
			}

			const maxRestarts = this.lastStartOpts.maxRestartsPerWindow ?? 3;
			const windowMs = this.lastStartOpts.restartWindowMs ?? 60_000;
			const baseBackoff = this.lastStartOpts.restartBaseBackoffMs ?? 250;

			const now = Date.now();
			this.restartTimestamps = this.restartTimestamps.filter((ts) => now - ts < windowMs);
			if (this.restartTimestamps.length >= maxRestarts) {
				const fatalMeta: SidecarCrashFatalEvent = {
					code,
					signal,
					restartsInWindow: this.restartTimestamps.length,
					stderrSummary: this.getLastStderrSummary()
				};
				for (const fn of this.crashFatalListeners) {
					try {
						fn(fatalMeta);
					} catch {
						// Isolate listener errors.
					}
				}
				return;
			}

			this.restartTimestamps.push(now);
			const attempt = this.restartTimestamps.length;
			const delayMs = Math.min(4_000, baseBackoff * Math.pow(2, attempt - 1));

			this.restartingPromise = (async () => {
				await new Promise<void>((resolve) => {
					this.restartTimerResolve = resolve;
					this.restartTimer = setTimeout(() => {
						this.restartTimer = null;
						this.restartTimerResolve = null;
						resolve();
					}, delayMs);
				});
				if (this.stopped) return;
				try {
					const ep = await this.spawnAndDiscover(this.lastStartOpts);
					if (this.stopped) return;
					const meta: SidecarRestartEvent = { attempt, code, signal };
					for (const fn of this.restartListeners) {
						try {
							fn(ep, meta);
						} catch {
							// Isolate listener errors.
						}
					}
				} catch {
					if (this.stopped) return;
					const fatalMeta: SidecarCrashFatalEvent = {
						code,
						signal,
						restartsInWindow: this.restartTimestamps.length,
						stderrSummary: this.getLastStderrSummary()
					};
					for (const fn of this.crashFatalListeners) {
						try {
							fn(fatalMeta);
						} catch {
							// Isolate listener errors.
						}
					}
				}
			})().finally(() => {
				this.restartingPromise = null;
			});
		});
	}

	async request(reqPath: string, init?: SidecarRequestInit): Promise<SidecarRequestResult> {
		if (!this.endpoint && this.restartingPromise) {
			await this.restartingPromise;
		}
		this.info;
		if (!reqPath.startsWith('/desktop/v1/')) {
			return {
				status: 403,
				headers: { 'content-type': 'application/json' },
				bodyText: JSON.stringify({
					error: { code: 'forbidden', message: 'IPC requests must target /desktop/v1/*' }
				})
			};
		}
		if (init?.signal?.aborted) {
			throw new SidecarAbortError(reqPath);
		}

		const method = init?.method ? init.method.toUpperCase() : 'GET';
		const isWorkspaceStateWrite =
			method === 'PUT' && reqPath.split('?')[0] === '/desktop/v1/workspace-state';

		const execute = (): Promise<SidecarRequestResult> => {
			// Fast path: persistent authenticated binary IPC v2 channel (zero double-JSON framing).
			if (this.ipcReady && this.ipcSocket && !this.ipcSocket.destroyed) {
				const id = (this.ipcNextId = (this.ipcNextId + 1) >>> 0 || 1);
				const pathLen = Buffer.byteLength(reqPath, 'utf8');
				const bodyStr = init?.body;
				const bodyLen = bodyStr ? Buffer.byteLength(bodyStr, 'utf8') : 0;

				let hdrJson = '';
				let hdrLen = 0;
				let flags = 0;
				if (init?.headers) {
					// Only transmit headers when non-trivial (skip standard Accept: application/json on GET).
					const keys = Object.keys(init.headers);
					if (keys.length > 0 && !(keys.length === 1 && keys[0] === 'Accept' && init.headers.Accept === 'application/json')) {
						hdrJson = JSON.stringify(init.headers);
						hdrLen = Buffer.byteLength(hdrJson, 'utf8');
						flags = IPC_V2_FLAG_HAS_HEADERS;
					}
				}

				const totalLen = 12 + pathLen + (flags ? 2 + hdrLen : 0) + bodyLen;
				const frame = Buffer.allocUnsafe(totalLen);
				frame.writeUInt32LE(id, 0);
				frame[4] = encodeMethodCode(method);
				frame[5] = flags;
				frame.writeUInt16LE(pathLen, 6);
				frame.writeUInt32LE(bodyLen, 8);
				let off = 12;
				frame.write(reqPath, off, pathLen, 'utf8');
				off += pathLen;
				if (flags) {
					frame.writeUInt16LE(hdrLen, off);
					off += 2;
					frame.write(hdrJson, off, hdrLen, 'utf8');
					off += hdrLen;
				}
				if (bodyLen > 0 && bodyStr) {
					frame.write(bodyStr, off, bodyLen, 'utf8');
				}

				const timeoutMs =
					typeof init?.timeoutMs === 'number' && init.timeoutMs > 0
						? init.timeoutMs
						: DEFAULT_SAFETY_TIMEOUT_MS;
				const signal = init?.signal;
				return new Promise<SidecarRequestResult>((resolve, reject) => {
					const entry: PendingIpcCall = { resolve, reject };
					const onAbort = () => {
						if (this.ipcPending.delete(id)) {
							if (entry.timer) clearTimeout(entry.timer);
							this.sendIpcCancel(id);
							reject(new SidecarAbortError(reqPath));
						}
					};
					if (signal) {
						signal.addEventListener('abort', onAbort, { once: true });
						entry.cleanup = () => signal.removeEventListener('abort', onAbort);
					}
					entry.timer = setTimeout(() => {
						if (this.ipcPending.delete(id)) {
							entry.cleanup?.();
							this.sendIpcCancel(id);
							reject(new SidecarTimeoutError(reqPath, timeoutMs));
						}
					}, timeoutMs);
					this.ipcPending.set(id, entry);
					this.ipcSocket!.write(frame);
				}).catch((err: unknown) => {
					if (
						this.stopped ||
						err instanceof SidecarTimeoutError ||
						err instanceof SidecarAbortError
					) {
						throw err;
					}
					return this.requestViaHttp(reqPath, init);
				});
			}

			if (this.stopped) {
				return Promise.reject(new Error('Sidecar stopped'));
			}
			if (!this.ipcConnecting) {
				this.openIpcChannel();
			}
			return this.requestViaHttp(reqPath, init);
		};

		const promise = execute();
		if (isWorkspaceStateWrite) {
			this.pendingWrites.add(promise);
			const done = () => {
				this.pendingWrites.delete(promise);
			};
			promise.then(done, done);
		}
		return promise;
	}

	private requestViaHttp(reqPath: string, init?: SidecarRequestInit): Promise<SidecarRequestResult> {
		if (this.stopped) {
			return Promise.reject(new Error('Sidecar stopped'));
		}
		if (init?.signal?.aborted) {
			return Promise.reject(new SidecarAbortError(reqPath));
		}
		const method = init?.method ?? 'GET';
		const body = init?.body;
		const bodyBuf = body !== undefined ? Buffer.from(body, 'utf8') : undefined;
		let headers: Record<string, string>;
		if (!init?.headers && bodyBuf === undefined) {
			headers = this.defaultGetHeaders;
		} else {
			headers = init?.headers
				? { ...init.headers, Authorization: this.authHeader }
				: { Authorization: this.authHeader };
			if (bodyBuf !== undefined) {
				headers['Content-Length'] = String(bodyBuf.byteLength);
			}
		}

		const timeoutMs =
			typeof init?.timeoutMs === 'number' && init.timeoutMs > 0
				? init.timeoutMs
				: DEFAULT_SAFETY_TIMEOUT_MS;
		const signal = init?.signal;
		return new Promise<SidecarRequestResult>((resolve, reject) => {
			let settled = false;
			let timer: ReturnType<typeof setTimeout> | undefined;
			const cleanup = () => {
				if (timer) clearTimeout(timer);
				if (signal) signal.removeEventListener('abort', onAbort);
			};
			const finishResolve = (val: SidecarRequestResult) => {
				if (settled) return;
				settled = true;
				cleanup();
				resolve(val);
			};
			const finishReject = (err: Error) => {
				if (settled) return;
				settled = true;
				cleanup();
				reject(err);
			};

			const req = http.request(
				{
					hostname: this.parsedHost,
					port: this.parsedPort,
					path: reqPath,
					method,
					headers,
					agent: this.agent
				},
				(res) => {
					res.setEncoding('utf8');
					let bodyText = '';
					res.on('data', (chunk: string) => {
						bodyText += chunk;
					});
					res.on('end', () => {
						const outHeaders: Record<string, string> = {};
						const rawHeaders = res.headers;
						for (const k in rawHeaders) {
							const v = rawHeaders[k];
							if (typeof v === 'string') outHeaders[k] = v;
							else if (Array.isArray(v)) outHeaders[k] = v.join(', ');
						}
						finishResolve({
							status: res.statusCode ?? 500,
							headers: outHeaders,
							bodyText
						});
					});
					res.on('error', finishReject);
				}
			);
			const onAbort = () => {
				req.destroy();
				finishReject(new SidecarAbortError(reqPath));
			};
			if (signal) {
				signal.addEventListener('abort', onAbort, { once: true });
			}
			req.on('error', finishReject);
			if (typeof timeoutMs === 'number' && timeoutMs > 0) {
				timer = setTimeout(() => {
					req.destroy();
					finishReject(new SidecarTimeoutError(reqPath, timeoutMs));
				}, timeoutMs);
			}
			if (bodyBuf !== undefined) {
				req.write(bodyBuf);
			}
			req.end();
		});
	}

	async stop(): Promise<void> {
		this.stopped = true;
		if (this.restartTimer) {
			clearTimeout(this.restartTimer);
			this.restartTimer = null;
		}
		if (this.restartTimerResolve) {
			const resolve = this.restartTimerResolve;
			this.restartTimerResolve = null;
			resolve();
		}
		this.ipcReady = false;
		this.ipcConnecting = false;
		if (this.ipcSocket) {
			this.ipcSocket.destroy();
			this.ipcSocket = null;
		}
		const stopErr = new Error('Sidecar stopped');
		for (const pending of this.ipcPending.values()) {
			if (pending.timer) clearTimeout(pending.timer);
			pending.cleanup?.();
			pending.reject(stopErr);
		}
		this.ipcPending.clear();
		this.agent.destroy();

		const child = this.child;
		const sockToRemove = this.ownedSocketPath;
		this.child = null;
		this.endpoint = null;
		this.ownedSocketPath = '';

		try {
			child?.stdin?.end();
		} catch {
			// Ignore close error.
		}

		if (child && !this.external && !child.killed && child.exitCode === null) {
			await new Promise<void>((resolve) => {
				const killTimer = setTimeout(() => {
					try {
						child.kill('SIGKILL');
					} catch {
						// Already exited.
					}
					resolve();
				}, 1500);
				child.once('exit', () => {
					clearTimeout(killTimer);
					resolve();
				});
				try {
					child.kill('SIGTERM');
				} catch {
					clearTimeout(killTimer);
					resolve();
				}
			});
		}

		if (sockToRemove) {
			try {
				fs.unlinkSync(sockToRemove);
			} catch {
				// Already removed by repose-desktopd Shutdown.
			}
		}
	}
}
