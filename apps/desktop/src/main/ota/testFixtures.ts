import crypto from 'node:crypto';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import zlib from 'node:zlib';
import { DiagLogger } from '../diagLog';
import { formatSignedText, sha256HexBuffer, type OtaManifest } from './manifest';
import { fs } from './originalFs';
import { DesktopUpdater } from './updater';

/**
 * What the OTA tests build installs and feeds from. `ota.test.ts` runs it in
 * plain Node and `electronInstall.harness.ts` inside Electron, so every file
 * it touches goes through `originalFs`.
 */

export function makeTestKeyPair() {
	return crypto.generateKeyPairSync('ec', {
		namedCurve: 'prime256v1',
		publicKeyEncoding: { type: 'spki', format: 'pem' },
		privateKeyEncoding: { type: 'pkcs8', format: 'pem' }
	});
}

export function signManifest(manifest: OtaManifest, privateKeyPem: string): Buffer {
	const payload = Buffer.from(formatSignedText(manifest), 'utf8');
	return crypto.sign('sha256', payload, privateKeyPem);
}

/**
 * Minimal deterministic POSIX ustar tar.gz builder for unit tests (allows testing
 * both valid archives and malicious traversal/symlink payloads).
 */
export function buildTarGz(
	entries: Array<{
		name: string;
		type?: '0' | '5' | '2';
		content?: string | Buffer;
		linkname?: string;
		mode?: number;
	}>
): Buffer {
	const blocks: Buffer[] = [];
	for (const e of entries) {
		const header = Buffer.alloc(512, 0);
		const typeFlag = e.type ?? '0';
		const data =
			typeFlag === '0'
				? Buffer.isBuffer(e.content)
					? e.content
					: Buffer.from(e.content ?? '', 'utf8')
				: Buffer.alloc(0);
		header.write(e.name, 0, Math.min(100, Buffer.byteLength(e.name)), 'utf8');
		header.write(`${(e.mode ?? (typeFlag === '5' ? 0o755 : 0o644)).toString(8).padStart(7, '0')}\0`, 100, 8, 'ascii');
		header.write('0000000\0', 108, 8, 'ascii');
		header.write('0000000\0', 116, 8, 'ascii');
		header.write(`${data.length.toString(8).padStart(11, '0')}\0`, 124, 12, 'ascii');
		header.write(`${Math.floor(Date.now() / 1000).toString(8).padStart(11, '0')}\0`, 136, 12, 'ascii');
		header.fill(0x20, 148, 156);
		header[156] = typeFlag.charCodeAt(0);
		if (e.linkname) {
			header.write(e.linkname, 157, Math.min(100, Buffer.byteLength(e.linkname)), 'utf8');
		}
		header.write('ustar\0', 257, 6, 'ascii');
		header.write('00', 263, 2, 'ascii');

		let sum = 0;
		for (let i = 0; i < 512; i += 1) sum += header[i];
		header.write(`${sum.toString(8).padStart(6, '0')}\0 `, 148, 8, 'ascii');

		blocks.push(header);
		if (data.length > 0) {
			blocks.push(data);
			const rem = data.length % 512;
			if (rem !== 0) {
				blocks.push(Buffer.alloc(512 - rem, 0));
			}
		}
	}
	blocks.push(Buffer.alloc(1024, 0));
	return zlib.gzipSync(Buffer.concat(blocks));
}

export interface PortableFeed {
	tmp: string;
	userDataDir: string;
	installRoot: string;
	publicKey: string;
	/** What the feed answers with; a test changes it between checks. */
	feed: {
		channel: 'stable' | 'nightly';
		version: string;
		seq: number;
		manifestStatus: number;
		/** The asset the manifest names and the feed serves. */
		archive: Buffer;
	};
	assetRequests: () => number;
	/** The diagnostics log every updater of this install has written so far. */
	logText: () => string;
	relaunches: Array<string | undefined>;
	updaterFor: (runningVersion: string, env?: NodeJS.ProcessEnv) => DesktopUpdater;
}

/**
 * A portable Linux install with the given builds on disk and a signed local
 * feed. Each build carries the install-meta.json a staged update writes.
 */
export async function withPortableFeed(
	builds: Array<{
		version: string;
		channel?: 'stable' | 'nightly';
		/** More files of the build, by path under its directory. */
		files?: Record<string, Buffer>;
	}>,
	links: { current: string; previous?: string },
	run: (ctx: PortableFeed) => Promise<void>
): Promise<void> {
	const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-versions-'));
	const { publicKey, privateKey } = makeTestKeyPair();
	const userDataDir = path.join(tmp, 'userData');
	const installRoot = path.join(tmp, 'install');
	for (const build of builds) {
		const dir = path.join(installRoot, 'versions', build.version);
		fs.mkdirSync(dir, { recursive: true });
		fs.writeFileSync(path.join(dir, 'repose-desktop'), '#!/bin/sh\n', { mode: 0o755 });
		fs.writeFileSync(
			path.join(dir, 'install-meta.json'),
			JSON.stringify({ managedBy: 'portable', installRoot, channel: build.channel ?? 'stable' })
		);
		for (const [rel, content] of Object.entries(build.files ?? {})) {
			fs.mkdirSync(path.dirname(path.join(dir, rel)), { recursive: true });
			fs.writeFileSync(path.join(dir, rel), content);
		}
	}
	fs.symlinkSync(`versions/${links.current}`, path.join(installRoot, 'current'));
	if (links.previous) {
		fs.symlinkSync(`versions/${links.previous}`, path.join(installRoot, 'previous'));
	}

	const feed: PortableFeed['feed'] = {
		channel: 'stable',
		version: '0.0.0',
		seq: 1,
		manifestStatus: 200,
		archive: buildTarGz([
			{ name: 'repose-desktop/', type: '5' },
			{ name: 'repose-desktop/repose-desktop', type: '0', content: '#!/bin/sh\n', mode: 0o755 }
		])
	};
	const logPath = path.join(tmp, 'desktop.log');
	let feedBaseUrl = '';
	let assetRequests = 0;
	const server = http.createServer((req, res) => {
		const manifest: OtaManifest = {
			schema: 1,
			channel: feed.channel,
			version: feed.version,
			seq: feed.seq,
			publishedAt: '2026-12-16T20:00:00Z',
			assets: {
				'linux-x64': {
					url: `${feedBaseUrl}/asset.tar.gz`,
					sha256: sha256HexBuffer(feed.archive),
					size: feed.archive.length
				}
			}
		};
		if (req.url === '/manifest.json' && feed.manifestStatus === 200) {
			res.writeHead(200);
			res.end(JSON.stringify(manifest));
		} else if (req.url === '/manifest.json.sig') {
			res.writeHead(200);
			res.end(signManifest(manifest, privateKey));
		} else if (req.url === '/asset.tar.gz') {
			assetRequests += 1;
			res.writeHead(200, { 'Content-Length': String(feed.archive.length) });
			res.end(feed.archive);
		} else {
			res.writeHead(feed.manifestStatus === 200 ? 404 : feed.manifestStatus);
			res.end();
		}
	});
	await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
	feedBaseUrl = `http://127.0.0.1:${(server.address() as { port: number }).port}`;

	const relaunches: Array<string | undefined> = [];
	try {
		await run({
			tmp,
			userDataDir,
			installRoot,
			publicKey,
			feed,
			assetRequests: () => assetRequests,
			logText: () => (fs.existsSync(logPath) ? fs.readFileSync(logPath, 'utf8') : ''),
			relaunches,
			updaterFor: (runningVersion, env = {}) =>
				new DesktopUpdater({
					currentVersion: runningVersion,
					userDataDir,
					appRoot: path.join(installRoot, 'versions', runningVersion, 'resources', 'app'),
					execPath: path.join(installRoot, 'versions', runningVersion, 'repose-desktop-bin'),
					platform: 'linux',
					arch: 'x64',
					env: { REPOSE_DESKTOP_UPDATE_URL: feedBaseUrl, ...env },
					pubKeyPem: publicKey,
					diagLog: new DiagLogger(logPath),
					relaunchApp: (execPath) => {
						relaunches.push(execPath);
					},
					getDaemonVersion: () => '0.3.1'
				})
		});
	} finally {
		server.close();
		fs.rmSync(tmp, { recursive: true, force: true });
	}
}
