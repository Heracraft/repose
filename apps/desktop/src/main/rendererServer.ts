import fs from 'node:fs';
import http from 'node:http';
import type { AddressInfo } from 'node:net';
import path from 'node:path';

const MIME_TYPES: Record<string, string> = {
	'.html': 'text/html; charset=utf-8',
	'.js': 'application/javascript; charset=utf-8',
	'.mjs': 'application/javascript; charset=utf-8',
	'.css': 'text/css; charset=utf-8',
	'.json': 'application/json; charset=utf-8',
	'.webmanifest': 'application/manifest+json; charset=utf-8',
	'.svg': 'image/svg+xml',
	'.png': 'image/png',
	'.jpg': 'image/jpeg',
	'.jpeg': 'image/jpeg',
	'.webp': 'image/webp',
	'.ico': 'image/x-icon',
	'.woff2': 'font/woff2',
	'.woff': 'font/woff',
	'.wasm': 'application/wasm',
	'.txt': 'text/plain; charset=utf-8'
};

interface CachedAsset {
	body: Buffer;
	headers: Record<string, string>;
}

const MAX_PRELOAD_FILE_BYTES = 2 * 1024 * 1024;
const MAX_PRELOAD_TOTAL_BYTES = 16 * 1024 * 1024;

export function resolveSafeStaticPath(rootDir: string, rawPathname: string): string | null {
	let decoded: string;
	try {
		decoded = decodeURIComponent(rawPathname);
	} catch {
		return null;
	}
	const clean = decoded.replace(/^\/+/, '');
	const absRoot = path.resolve(rootDir);
	const candidate = path.resolve(absRoot, clean);
	if (candidate !== absRoot && !candidate.startsWith(absRoot + path.sep)) {
		return null;
	}
	return candidate;
}

function buildAssetHeaders(filePath: string, pathname: string, isFallback: boolean, byteLength: number): Record<string, string> {
	const ext = path.extname(filePath).toLowerCase();
	const mime = MIME_TYPES[ext] || 'application/octet-stream';
	const immutable =
		!isFallback &&
		(pathname.startsWith('/_app/desktop/') ||
			pathname.startsWith('/_app/immutable/') ||
			pathname.startsWith('/fonts/'));

	return {
		'Content-Type': mime,
		'Content-Length': String(byteLength),
		'X-Content-Type-Options': 'nosniff',
		'Cache-Control': immutable ? 'public, max-age=31536000, immutable' : 'no-store'
	};
}

export class RendererServer {
	private server: http.Server | null = null;
	private origin = '';
	private readonly cache = new Map<string, CachedAsset>();
	private fallbackAsset: CachedAsset | null = null;

	constructor(private readonly rootDir: string) {}

	get url(): string {
		return this.origin;
	}

	private async preloadAssetsAsync(absRoot: string): Promise<void> {
		let totalBytes = this.fallbackAsset ? this.fallbackAsset.body.byteLength : 0;

		const walk = async (dir: string, urlPrefix: string): Promise<void> => {
			if (!this.server) return;
			let entries: fs.Dirent[];
			try {
				entries = await fs.promises.readdir(dir, { withFileTypes: true });
			} catch {
				return;
			}
			await Promise.all(
				entries.map(async (entry) => {
					if (!this.server) return;
					const fullPath = path.join(dir, entry.name);
					const urlPath = `${urlPrefix}/${entry.name}`;
					if (entry.isDirectory()) {
						await walk(fullPath, urlPath);
					} else if (entry.isFile() && !this.cache.has(urlPath)) {
						try {
							const st = await fs.promises.stat(fullPath);
							if (st.size > MAX_PRELOAD_FILE_BYTES || totalBytes + st.size > MAX_PRELOAD_TOTAL_BYTES) {
								return;
							}
							const body = await fs.promises.readFile(fullPath);
							if (!this.server) return;
							totalBytes += body.byteLength;
							this.cache.set(urlPath, {
								body,
								headers: buildAssetHeaders(fullPath, urlPath, false, body.byteLength)
							});
						} catch {
							// Ignore unreadable files; disk fallback will handle if requested.
						}
					}
				})
			);
		};

		await walk(absRoot, '');
	}

	async start(): Promise<string> {
		if (this.server) return this.origin;
		const absRoot = path.resolve(this.rootDir);
		const fallbackHtml = path.join(absRoot, 'index.html');
		if (!fs.existsSync(fallbackHtml)) {
			throw new Error(`Renderer bundle missing index.html at ${fallbackHtml}`);
		}

		// Read only index.html synchronously (<10 KB) so we never block the event loop
		// while repose-desktopd boots; warm the remaining assets asynchronously.
		this.cache.clear();
		const indexBody = fs.readFileSync(fallbackHtml);
		this.cache.set('/index.html', {
			body: indexBody,
			headers: buildAssetHeaders(fallbackHtml, '/index.html', false, indexBody.byteLength)
		});
		this.fallbackAsset = {
			body: indexBody,
			headers: buildAssetHeaders(fallbackHtml, '/index.html', true, indexBody.byteLength)
		};

		const srv = http.createServer((req, res) => {
			if (req.method !== 'GET' && req.method !== 'HEAD') {
				res.writeHead(405, { 'Content-Type': 'text/plain; charset=utf-8' });
				res.end('Method Not Allowed');
				return;
			}

			const rawUrl = req.url || '/';
			const qIdx = rawUrl.indexOf('?');
			const rawPathname = qIdx >= 0 ? rawUrl.slice(0, qIdx) : rawUrl;

			// Fast path: serve preloaded immutable & static files directly from memory.
			const cached = this.cache.get(rawPathname);
			if (cached) {
				res.writeHead(200, cached.headers);
				res.end(req.method === 'HEAD' ? undefined : cached.body);
				return;
			}

			// Fast SPA fallback for extensionless paths (e.g. /workspace, /workspace/kanali).
			if (
				this.fallbackAsset &&
				!rawPathname.includes('..') &&
				!rawPathname.includes('%') &&
				path.extname(rawPathname) === ''
			) {
				const dirIndex = this.cache.get(rawPathname.replace(/\/+$/, '') + '/index.html');
				const asset = dirIndex ?? this.fallbackAsset;
				res.writeHead(200, asset.headers);
				res.end(req.method === 'HEAD' ? undefined : asset.body);
				return;
			}

			// Safe disk fallback for URL-encoded or uncached files.
			const candidate = resolveSafeStaticPath(absRoot, rawPathname);
			if (!candidate) {
				res.writeHead(400, { 'Content-Type': 'text/plain; charset=utf-8' });
				res.end('Bad Request');
				return;
			}

			let filePath = candidate;
			let isFallback = false;
			try {
				const st = fs.statSync(filePath);
				if (st.isDirectory()) {
					const idx = path.join(filePath, 'index.html');
					if (fs.existsSync(idx)) {
						filePath = idx;
					} else {
						filePath = fallbackHtml;
						isFallback = true;
					}
				}
			} catch {
				if (path.extname(rawPathname)) {
					res.writeHead(404, { 'Content-Type': 'text/plain; charset=utf-8' });
					res.end('Not Found');
					return;
				}
				filePath = fallbackHtml;
				isFallback = true;
			}

			const ext = path.extname(filePath).toLowerCase();
			const mime = MIME_TYPES[ext] || 'application/octet-stream';
			const immutable =
				!isFallback &&
				(rawPathname.startsWith('/_app/desktop/') ||
					rawPathname.startsWith('/_app/immutable/') ||
					rawPathname.startsWith('/fonts/'));

			const headers: Record<string, string> = {
				'Content-Type': mime,
				'X-Content-Type-Options': 'nosniff',
				'Cache-Control': immutable ? 'public, max-age=31536000, immutable' : 'no-store'
			};

			if (req.method === 'HEAD') {
				res.writeHead(200, headers);
				res.end();
				return;
			}

			res.writeHead(200, headers);
			const stream = fs.createReadStream(filePath);
			stream.on('error', () => {
				if (!res.headersSent) res.writeHead(500);
				res.end();
			});
			stream.pipe(res);
		});

		srv.keepAliveTimeout = 30_000;
		srv.on('connection', (socket) => {
			socket.setNoDelay(true);
		});

		await new Promise<void>((resolve, reject) => {
			srv.once('error', reject);
			srv.listen(0, '127.0.0.1', () => {
				srv.off('error', reject);
				resolve();
			});
		});

		const addr = srv.address() as AddressInfo;
		this.server = srv;
		this.origin = `http://127.0.0.1:${addr.port}`;
		void this.preloadAssetsAsync(absRoot);
		return this.origin;
	}

	async stop(): Promise<void> {
		this.cache.clear();
		this.fallbackAsset = null;
		if (!this.server) return;
		const srv = this.server;
		this.server = null;
		await new Promise<void>((resolve) => {
			srv.close(() => resolve());
		});
	}
}

/**
 * In-process static asset handler for Electron's `protocol.handle('repose-app', ...)`
 * scheme. Serves preloaded dist/renderer assets directly from main-process memory
 * without binding a loopback TCP socket or round-tripping through HTTP/1.1 framing.
 */
export class RendererProtocolStore {
	private readonly cache = new Map<string, CachedAsset>();
	private fallbackAsset: CachedAsset | null = null;
	private readonly absRoot: string;
	private readonly fallbackHtml: string;

	constructor(rootDir: string) {
		this.absRoot = path.resolve(rootDir);
		this.fallbackHtml = path.join(this.absRoot, 'index.html');
	}

	warmSyncIndexAndAsyncAssets(): void {
		if (!fs.existsSync(this.fallbackHtml)) {
			throw new Error(`Renderer bundle missing index.html at ${this.fallbackHtml}`);
		}
		this.cache.clear();
		const indexBody = fs.readFileSync(this.fallbackHtml);
		this.cache.set('/index.html', {
			body: indexBody,
			headers: buildAssetHeaders(this.fallbackHtml, '/index.html', false, indexBody.byteLength)
		});
		this.fallbackAsset = {
			body: indexBody,
			headers: buildAssetHeaders(this.fallbackHtml, '/index.html', true, indexBody.byteLength)
		};
		// Eagerly read critical startup assets asynchronously in parallel with Chromium init.
		void this.preloadCriticalAsync();
	}

	private async preloadCriticalAsync(): Promise<void> {
		const critical = [
			'/_app/desktop/boot.js',
			'/_app/desktop/workspace.css',
			'/fonts/inter-latin-opsz-normal.woff2',
			'/fonts/geist-mono-latin-400-normal.woff2',
			'/fonts/geist-mono-latin-500-normal.woff2'
		];
		// Also preload small boot-referenced split chunks (<32 KB) while keeping
		// heavy lazy chunks (e.g. @novnc/novnc RFB viewer) strictly on-demand.
		const chunksDir = path.join(this.absRoot, '_app/desktop/chunks');
		try {
			const entries = await fs.promises.readdir(chunksDir);
			for (const name of entries) {
				if (!name.endsWith('.js')) continue;
				const st = await fs.promises.stat(path.join(chunksDir, name));
				if (st.size < 32 * 1024) {
					critical.push(`/_app/desktop/chunks/${name}`);
				}
			}
		} catch {
			// No chunks directory.
		}
		await Promise.all(
			critical.map(async (urlPath) => {
				const fullPath = resolveSafeStaticPath(this.absRoot, urlPath);
				if (!fullPath) return;
				try {
					const body = await fs.promises.readFile(fullPath);
					this.cache.set(urlPath, {
						body,
						headers: buildAssetHeaders(fullPath, urlPath, false, body.byteLength)
					});
				} catch {
					// Ignore if absent; handleRequest falls back to disk.
				}
			})
		);
	}

	/**
	 * Release cached static asset buffers once initial workspace hydration finishes;
	 * subsequent rare requests (lazy chunks / popout windows) load directly from disk.
	 */
	releaseWarmCache(): void {
		for (const key of Array.from(this.cache.keys())) {
			if (key !== '/index.html') {
				this.cache.delete(key);
			}
		}
	}

	handleRequest(req: Request): Response | Promise<Response> {
		if (req.method !== 'GET' && req.method !== 'HEAD') {
			return new Response('Method Not Allowed', {
				status: 405,
				headers: { 'Content-Type': 'text/plain; charset=utf-8' }
			});
		}

		if (/(?:^|\/)(?:\.\.|%2e%2e)(?:\/|$|\?|#)/i.test(req.url)) {
			return new Response('Bad Request', {
				status: 400,
				headers: { 'Content-Type': 'text/plain; charset=utf-8' }
			});
		}

		let rawPathname = '/';
		try {
			const parsed = new URL(req.url);
			if (parsed.host !== 'desktop') {
				return new Response('Bad Request', { status: 400 });
			}
			rawPathname = parsed.pathname || '/';
		} catch {
			return new Response('Bad Request', { status: 400 });
		}

		const toZeroCopyView = (buf: Buffer): Uint8Array<ArrayBuffer> =>
			new Uint8Array(buf.buffer as ArrayBuffer, buf.byteOffset, buf.byteLength);

		const cached = this.cache.get(rawPathname);
		if (cached) {
			return new Response(req.method === 'HEAD' ? null : toZeroCopyView(cached.body), {
				status: 200,
				headers: cached.headers
			});
		}

		if (
			this.fallbackAsset &&
			!rawPathname.includes('..') &&
			!rawPathname.includes('%') &&
			path.extname(rawPathname) === ''
		) {
			return new Response(req.method === 'HEAD' ? null : toZeroCopyView(this.fallbackAsset.body), {
				status: 200,
				headers: this.fallbackAsset.headers
			});
		}

		return this.handleDiskFallback(req.method, rawPathname, toZeroCopyView);
	}

	private async handleDiskFallback(
		method: string,
		rawPathname: string,
		toZeroCopyView: (buf: Buffer) => Uint8Array<ArrayBuffer>
	): Promise<Response> {
		const candidate = resolveSafeStaticPath(this.absRoot, rawPathname);
		if (!candidate) {
			return new Response('Bad Request', {
				status: 400,
				headers: { 'Content-Type': 'text/plain; charset=utf-8' }
			});
		}

		let filePath = candidate;
		let isFallback = false;
		try {
			const st = await fs.promises.stat(filePath);
			if (st.isDirectory()) {
				const idx = path.join(filePath, 'index.html');
				if (fs.existsSync(idx)) {
					filePath = idx;
				} else {
					filePath = this.fallbackHtml;
					isFallback = true;
				}
			}
		} catch {
			if (path.extname(rawPathname)) {
				return new Response('Not Found', {
					status: 404,
					headers: { 'Content-Type': 'text/plain; charset=utf-8' }
				});
			}
			filePath = this.fallbackHtml;
			isFallback = true;
		}

		const body = await fs.promises.readFile(filePath);
		const headers = buildAssetHeaders(filePath, rawPathname, isFallback, body.byteLength);
		return new Response(method === 'HEAD' ? null : toZeroCopyView(body), {
			status: 200,
			headers
		});
	}
}
