import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import { DiagLogger, formatDiagnosticInfo } from '../diagLog';
import { readRuntimePrefs, writeRuntimePrefs } from '../linuxGpu';
import {
	classifyMacUpdateErrorReason,
	inspectMacBundleLocation,
	MAC_APP_SWAP_SCRIPT,
	type MacExecFileFn
} from './macSwap';
import {
	compareVersion,
	formatSignedText,
	MAX_OTA_ASSET_BYTES,
	OtaManifestError,
	parseAndVerifyManifest,
	sha256HexBuffer,
	type OtaManifest
} from './manifest';
import { RELEASE_PUBKEY_PEM } from './releaseKey';
import { extractTarGzSafely } from './tarSafe';
import { buildTarGz, makeTestKeyPair, signManifest, withPortableFeed } from './testFixtures';
import {
	DesktopUpdater,
	detectInstallMode,
	MAX_INSTALLED_VERSIONS,
	scanInstalledVersions,
	upgradeHintFor,
	type MacSquirrelBridge
} from './updater';

describe('OTA release key pinning', () => {
	it('matches internal/cli/versionupdate.go releasePubKeyPEM byte-for-byte', () => {
		const repoRoot = path.resolve(__dirname, '../../../../..');
		const cliGo = fs.readFileSync(path.join(repoRoot, 'internal/cli/versionupdate.go'), 'utf8');
		const match = cliGo.match(
			/releasePubKeyPEM = `(-----BEGIN PUBLIC KEY-----[\s\S]*?-----END PUBLIC KEY-----)`/
		);
		expect(match).not.toBeNull();
		expect(RELEASE_PUBKEY_PEM.trim()).toBe(match![1].trim());
	});
});

describe('OTA manifest verification', () => {
	const { publicKey, privateKey } = makeTestKeyPair();
	const sampleSha = 'a'.repeat(64);
	const baseManifest: OtaManifest = {
		schema: 1,
		channel: 'stable',
		version: '0.2.0',
		seq: 5,
		publishedAt: '2026-12-16T20:00:00Z',
		assets: {
			'linux-x64': {
				url: 'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.2.0/repose-desktop-linux-x64.tar.gz',
				sha256: sampleSha,
				size: 12_345_678
			}
		}
	};

	it('accepts a valid ECDSA P-256 signed manifest (DER Buffer and base64)', () => {
		const sig = signManifest(baseManifest, privateKey);
		const verifiedDer = parseAndVerifyManifest(JSON.stringify(baseManifest), sig, {
			expectedChannel: 'stable',
			lastSeq: 4,
			pubKeyPem: publicKey
		});
		expect(verifiedDer.version).toBe('0.2.0');
		expect(verifiedDer.seq).toBe(5);

		const verifiedB64 = parseAndVerifyManifest(
			JSON.stringify(baseManifest),
			sig.toString('base64'),
			{ expectedChannel: 'stable', lastSeq: 5, pubKeyPem: publicKey }
		);
		expect(verifiedB64.version).toBe('0.2.0');
	});

	it('rejects tampered manifest fields and wrong signing keys', () => {
		const sig = signManifest(baseManifest, privateKey);
		const tampered = { ...baseManifest, version: '0.2.1' };
		expect(() =>
			parseAndVerifyManifest(JSON.stringify(tampered), sig, { pubKeyPem: publicKey })
		).toThrow(OtaManifestError);

		const otherKey = makeTestKeyPair();
		expect(() =>
			parseAndVerifyManifest(JSON.stringify(baseManifest), sig, { pubKeyPem: otherKey.publicKey })
		).toThrow(/signature/i);
	});

	it('enforces anti-rollback sequence numbers and halt kill-switch', () => {
		const sig = signManifest(baseManifest, privateKey);
		expect(() =>
			parseAndVerifyManifest(JSON.stringify(baseManifest), sig, {
				lastSeq: 6,
				pubKeyPem: publicKey
			})
		).toThrow(/older than persisted seq/i);

		const halted: OtaManifest = { ...baseManifest, halt: true };
		const haltedSig = signManifest(halted, privateKey);
		try {
			parseAndVerifyManifest(JSON.stringify(halted), haltedSig, { pubKeyPem: publicKey });
			expect.unreachable('expected halt error');
		} catch (err) {
			expect(err).toBeInstanceOf(OtaManifestError);
			expect((err as OtaManifestError).code).toBe('halted');
		}
	});

	it('rejects untrusted asset download URLs (including Heracraft/repose) and >256 MiB payloads', () => {
		for (const badAssetUrl of [
			'https://evil.example/repose-desktop.tar.gz',
			'https://github.com/Heracraft/repose/releases/download/desktop-v0.2.0/repose-desktop-linux-x64.tar.gz',
			'https://github.com/Heracraft/repose-desktop/releases/download/../../repose/releases/download/v0.1.0/x.tar.gz'
		]) {
			const badUrlManifest: OtaManifest = {
				...baseManifest,
				assets: {
					'linux-x64': {
						url: badAssetUrl,
						sha256: sampleSha,
						size: 1024
					}
				}
			};
			const badUrlSig = signManifest(badUrlManifest, privateKey);
			expect(() =>
				parseAndVerifyManifest(JSON.stringify(badUrlManifest), badUrlSig, { pubKeyPem: publicKey })
			).toThrow(/must start with/i);
		}

		const hugeManifest: OtaManifest = {
			...baseManifest,
			assets: {
				'linux-x64': {
					url: 'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.2.0/huge.tar.gz',
					sha256: sampleSha,
					size: MAX_OTA_ASSET_BYTES + 1
				}
			}
		};
		const hugeSig = signManifest(hugeManifest, privateKey);
		expect(() =>
			parseAndVerifyManifest(JSON.stringify(hugeManifest), hugeSig, { pubKeyPem: publicKey })
		).toThrow(/out of bounds/i);
	});

	it('restricts notesUrl strictly to https://github.com/Heracraft/repose-desktop/releases/', () => {
		const validNotes: OtaManifest = {
			...baseManifest,
			notesUrl: 'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.2.0'
		};
		const validSig = signManifest(validNotes, privateKey);
		const verified = parseAndVerifyManifest(JSON.stringify(validNotes), validSig, {
			pubKeyPem: publicKey
		});
		expect(verified.notesUrl).toBe('https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.2.0');

		// Even with a valid signature, a tampered phishing, CLI repo, or path-traversal notesUrl must be rejected.
		for (const badNotesUrl of [
			'https://evil.example/phish',
			'https://github.com/Heracraft/repose/releases/tag/desktop-v0.2.0',
			'https://github.com/Heracraft/repose-desktop/releases/../../other/repo',
			'javascript:alert(1)'
		]) {
			const tampered: OtaManifest = { ...baseManifest, notesUrl: badNotesUrl };
			expect(() =>
				parseAndVerifyManifest(JSON.stringify(tampered), validSig, { pubKeyPem: publicKey })
			).toThrow(OtaManifestError);
		}
	});

	it('compares semver and nightly versions accurately', () => {
		expect(compareVersion('0.2.0', '0.1.9')).toBeGreaterThan(0);
		expect(compareVersion('0.10.0', '0.2.0')).toBeGreaterThan(0);
		expect(compareVersion('v0.2.0', '0.2.0')).toBe(0);
		expect(compareVersion('0.2.0', '0.2.0-nightly.20261216')).toBeGreaterThan(0);
		expect(compareVersion('0.2.0-nightly.2', '0.2.0-nightly.1')).toBeGreaterThan(0);
		expect(compareVersion('0.1.0', '0.2.0')).toBeLessThan(0);
	});
});

describe('OTA safe tar.gz extraction', () => {
	it('extracts valid archives with common top-dir stripping and internal relative symlinks', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-tarsafe-ok-'));
		try {
			const tgz = buildTarGz([
				{ name: 'repose-desktop/', type: '5' },
				{ name: 'repose-desktop/repose-desktop', type: '0', content: '#!/bin/sh\necho ok\n', mode: 0o755 },
				{ name: 'repose-desktop/bin/', type: '5' },
				{ name: 'repose-desktop/bin/link', type: '2', linkname: '../repose-desktop' }
			]);
			const archivePath = path.join(tmp, 'release.tar.gz');
			const outDir = path.join(tmp, 'out');
			fs.writeFileSync(archivePath, tgz);

			extractTarGzSafely(archivePath, outDir, { stripCommonTopDir: true });
			expect(fs.readFileSync(path.join(outDir, 'repose-desktop'), 'utf8')).toContain('echo ok');
			expect(fs.readlinkSync(path.join(outDir, 'bin/link'))).toBe('../repose-desktop');
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('rejects path traversal, absolute paths, and escaping symlinks', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-tarsafe-bad-'));
		try {
			const cases = [
				buildTarGz([{ name: '../evil.txt', content: 'pwn' }]),
				buildTarGz([{ name: '/etc/evil.txt', content: 'pwn' }]),
				buildTarGz([{ name: 'repose-desktop/escape', type: '2', linkname: '../../etc/passwd' }]),
				buildTarGz([{ name: 'repose-desktop/abslink', type: '2', linkname: '/etc/passwd' }]),
				// Symlink-chain escape: a/b -> .. resolves to dest root, so a/b/c -> ../escape escapes dest root!
				buildTarGz([
					{ name: 'repose-desktop/a/', type: '5' },
					{ name: 'repose-desktop/a/b', type: '2', linkname: '..' },
					{ name: 'repose-desktop/a/b/c', type: '2', linkname: '../escape' }
				])
			];
			for (let i = 0; i < cases.length; i += 1) {
				const archive = path.join(tmp, `bad-${i}.tar.gz`);
				fs.writeFileSync(archive, cases[i]);
				expect(() =>
					extractTarGzSafely(archive, path.join(tmp, `out-${i}`), { stripCommonTopDir: true })
				).toThrow();
			}
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('DesktopUpdater', () => {
	it('stages portable Linux update atomically, flips current/previous symlinks, and auto-rolls back after 2 failed boots', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-portable-'));
		const { publicKey, privateKey } = makeTestKeyPair();
		const userDataDir = path.join(tmp, 'userData');
		const installRoot = path.join(tmp, 'install');
		const v1Dir = path.join(installRoot, 'versions', '0.1.0');
		fs.mkdirSync(v1Dir, { recursive: true });
		fs.writeFileSync(path.join(v1Dir, 'repose-desktop'), '#!/bin/sh\necho v1\n', { mode: 0o755 });
		fs.symlinkSync('versions/0.1.0', path.join(installRoot, 'current'));

		// Pre-seed runtime-prefs with gpuFallback to verify OTA updates preserve it.
		writeRuntimePrefs({ gpuFallback: 'x11', at: 12345 }, userDataDir);

		const archiveBuf = buildTarGz([
			{ name: 'repose-desktop/', type: '5' },
			{ name: 'repose-desktop/repose-desktop', type: '0', content: '#!/bin/sh\necho v2\n', mode: 0o755 },
			{ name: 'repose-desktop/version.txt', type: '0', content: '0.2.0' }
		]);
		const archiveSha = sha256HexBuffer(archiveBuf);

		let feedBaseUrl = '';
		const server = http.createServer((req, res) => {
			const manifest: OtaManifest = {
				schema: 1,
				channel: 'stable',
				version: '0.2.0',
				seq: 10,
				publishedAt: '2026-12-16T20:00:00Z',
				assets: {
					'linux-x64': {
						url: `${feedBaseUrl}/repose-desktop-linux-x64.tar.gz`,
						sha256: archiveSha,
						size: archiveBuf.length
					}
				}
			};
			if (req.url === '/manifest.json') {
				res.writeHead(200, { 'Content-Type': 'application/json' });
				res.end(JSON.stringify(manifest));
				return;
			}
			if (req.url === '/manifest.json.sig') {
				res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
				res.end(signManifest(manifest, privateKey));
				return;
			}
			if (req.url === '/repose-desktop-linux-x64.tar.gz') {
				res.writeHead(200, {
					'Content-Type': 'application/gzip',
					'Content-Length': String(archiveBuf.length)
				});
				res.end(archiveBuf);
				return;
			}
			res.writeHead(404);
			res.end();
		});

		await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
		const addr = server.address() as { port: number };
		feedBaseUrl = `http://127.0.0.1:${addr.port}`;

		try {
			let relaunchedExec: string | undefined;
			const updater = new DesktopUpdater({
				currentVersion: '0.1.0',
				userDataDir,
				appRoot: path.join(v1Dir, 'resources', 'app'),
				execPath: path.join(v1Dir, 'repose-desktop-bin'),
				platform: 'linux',
				arch: 'x64',
				env: { REPOSE_DESKTOP_UPDATE_URL: feedBaseUrl },
				pubKeyPem: publicKey,
				relaunchApp: (execPath) => {
					relaunchedExec = execPath;
				}
			});

			expect(updater.getInstallOwnership()).toEqual({
				managedBy: 'portable',
				selfUpdatable: true,
				installRoot
			});

			const status = await updater.checkForUpdates();
			expect(status.phase).toBe('ready');
			expect(status.latestVersion).toBe('0.2.0');
			expect(fs.readlinkSync(path.join(installRoot, 'current'))).toBe('versions/0.2.0');
			expect(fs.readlinkSync(path.join(installRoot, 'previous'))).toBe('versions/0.1.0');
			expect(fs.readFileSync(path.join(installRoot, 'versions/0.2.0/version.txt'), 'utf8')).toBe('0.2.0');
			expect(
				JSON.parse(fs.readFileSync(path.join(installRoot, 'versions/0.2.0/install-meta.json'), 'utf8'))
			).toEqual({
				managedBy: 'portable',
				installRoot,
				channel: 'stable'
			});

			// Preserved existing GPU fallback preference while updating otaLastSeq.
			const prefs = readRuntimePrefs(userDataDir);
			expect(prefs.gpuFallback).toBe('x11');
			expect(prefs.otaLastSeq).toBe(10);

			// applyUpdate points relaunch at current/repose-desktop wrapper.
			const applied = updater.applyUpdate();
			expect(applied.ok).toBe(true);
			expect(relaunchedExec).toBe(path.join(installRoot, 'current', 'repose-desktop'));

			// Simulate boot #1 of 0.2.0 (crashes before workspace_ready healthy confirm).
			const boot1 = new DesktopUpdater({
				currentVersion: '0.2.0',
				userDataDir,
				appRoot: path.join(installRoot, 'versions', '0.2.0', 'resources', 'app'),
				execPath: path.join(installRoot, 'versions', '0.2.0', 'repose-desktop-bin'),
				platform: 'linux',
				arch: 'x64',
				env: { REPOSE_DESKTOP_UPDATE_URL: feedBaseUrl },
				pubKeyPem: publicKey
			});
			const outcome1 = boot1.checkBootHealthLatch();
			expect(outcome1.rolledBack).toBe(false);
			expect(outcome1.pendingActive).toBe(true);
			expect(fs.readlinkSync(path.join(installRoot, 'current'))).toBe('versions/0.2.0');

			// Simulate boot #2 (attempts hits 2 -> automatic rollback to 0.1.0!).
			const boot2 = new DesktopUpdater({
				currentVersion: '0.2.0',
				userDataDir,
				appRoot: path.join(installRoot, 'versions', '0.2.0', 'resources', 'app'),
				execPath: path.join(installRoot, 'versions', '0.2.0', 'repose-desktop-bin'),
				platform: 'linux',
				arch: 'x64',
				env: { REPOSE_DESKTOP_UPDATE_URL: feedBaseUrl },
				pubKeyPem: publicKey
			});
			const outcome2 = boot2.checkBootHealthLatch();
			expect(outcome2.rolledBack).toBe(true);
			expect(outcome2.toVersion).toBe('0.1.0');
			expect(outcome2.skippedVersion).toBe('0.2.0');
			expect(fs.readlinkSync(path.join(installRoot, 'current'))).toBe('versions/0.1.0');
			expect(readRuntimePrefs(userDataDir).otaSkippedVersion).toBe('0.2.0');
		} finally {
			server.close();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('detects pacman read-only installs and never overwrites system files', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-pacman-'));
		const { publicKey, privateKey } = makeTestKeyPair();
		const appDir = path.join(tmp, 'usr-lib-repose-desktop');
		const userDataDir = path.join(tmp, 'userData');
		fs.mkdirSync(appDir, { recursive: true });
		fs.writeFileSync(path.join(appDir, 'install-meta.json'), JSON.stringify({ managedBy: 'pacman' }));

		const ownership = detectInstallMode({
			platform: 'linux',
			appRoot: appDir,
			execPath: '/usr/bin/electron35'
		});
		expect(ownership.managedBy).toBe('pacman');
		expect(ownership.selfUpdatable).toBe(false);
		expect(ownership.upgradeHint).toContain('yay -Syu repose-desktop-bin');

		let feedBaseUrl = '';
		let assetRequested = false;
		const server = http.createServer((req, res) => {
			const manifest: OtaManifest = {
				schema: 1,
				channel: 'stable',
				version: '0.3.0',
				seq: 12,
				publishedAt: '2026-12-16T20:00:00Z',
				assets: {
					'linux-x64': {
						url: `${feedBaseUrl}/repose-desktop-linux-x64.tar.gz`,
						sha256: 'b'.repeat(64),
						size: 4096
					}
				}
			};
			if (req.url === '/manifest.json') {
				res.writeHead(200, { 'Content-Type': 'application/json' });
				res.end(JSON.stringify(manifest));
				return;
			}
			if (req.url === '/manifest.json.sig') {
				res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
				res.end(signManifest(manifest, privateKey));
				return;
			}
			assetRequested = true;
			res.writeHead(404);
			res.end();
		});
		await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
		const addr = server.address() as { port: number };
		feedBaseUrl = `http://127.0.0.1:${addr.port}`;

		try {
			const updater = new DesktopUpdater({
				currentVersion: '0.1.0',
				userDataDir,
				appRoot: appDir,
				platform: 'linux',
				arch: 'x64',
				env: { REPOSE_DESKTOP_UPDATE_URL: feedBaseUrl },
				pubKeyPem: publicKey
			});

			const status = await updater.checkForUpdates();
			expect(status.phase).toBe('available');
			expect(status.latestVersion).toBe('0.3.0');
			expect(status.installMode).toBe('pacman');
			expect(status.selfUpdatable).toBe(false);
			expect(status.upgradeHint).toBe('yay -Syu repose-desktop-bin');
			expect(assetRequested).toBe(false);

			// Channel switching persists cleanly.
			const switched = updater.setChannel('nightly');
			expect(switched.channel).toBe('nightly');
			expect(readRuntimePrefs(userDataDir).updateChannel).toBe('nightly');
		} finally {
			server.close();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('serves a verified 1-shot loopback feed to Squirrel.Mac on signed packaged macOS builds', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-mac-'));
		const { publicKey, privateKey } = makeTestKeyPair();
		const userDataDir = path.join(tmp, 'userData');
		const zipPayload = Buffer.from('PK\x03\x04dummy-macos-zip-bytes');
		const zipSha = sha256HexBuffer(zipPayload);

		let feedBaseUrl = '';
		const server = http.createServer((req, res) => {
			const manifest: OtaManifest = {
				schema: 1,
				channel: 'stable',
				version: '0.4.0',
				seq: 20,
				publishedAt: '2026-12-16T20:00:00Z',
				assets: {
					'darwin-arm64': {
						url: `${feedBaseUrl}/repose-darwin-arm64.zip`,
						sha256: zipSha,
						size: zipPayload.length
					}
				}
			};
			if (req.url === '/manifest.json') {
				res.writeHead(200, { 'Content-Type': 'application/json' });
				res.end(JSON.stringify(manifest));
				return;
			}
			if (req.url === '/manifest.json.sig') {
				res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
				res.end(signManifest(manifest, privateKey));
				return;
			}
			if (req.url === '/repose-darwin-arm64.zip') {
				res.writeHead(200, { 'Content-Type': 'application/zip' });
				res.end(zipPayload);
				return;
			}
			res.writeHead(404);
			res.end();
		});
		await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
		const addr = server.address() as { port: number };
		feedBaseUrl = `http://127.0.0.1:${addr.port}`;

		try {
			let feedUrlSeen = '';
			let quitCalled = false;
			let onDownloaded: (() => void) | null = null;
			const fakeSquirrel: MacSquirrelBridge = {
				setFeedURL({ url }) {
					feedUrlSeen = url;
				},
				once(event, listener) {
					if (event === 'update-downloaded') onDownloaded = listener as () => void;
				},
				checkForUpdates() {
					// Fetch the 1-shot loopback feed + zip just like Squirrel.Mac does.
					void fetch(feedUrlSeen)
						.then((r) => r.json() as Promise<{ url: string; name: string }>)
						.then(async (feed) => {
							expect(feed.name).toBe('0.4.0');
							const zipRes = await fetch(feed.url);
							const bytes = Buffer.from(await zipRes.arrayBuffer());
							expect(bytes.equals(zipPayload)).toBe(true);
							onDownloaded?.();
						});
				},
				quitAndInstall() {
					quitCalled = true;
				}
			};

			const updater = new DesktopUpdater({
				currentVersion: '0.1.0',
				userDataDir,
				appRoot: '/Applications/Repose.app/Contents/Resources/app',
				execPath: '/Applications/Repose.app/Contents/MacOS/Repose',
				platform: 'darwin',
				arch: 'arm64',
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [],
				env: { REPOSE_DESKTOP_UPDATE_URL: feedBaseUrl },
				pubKeyPem: publicKey,
				macAutoUpdater: fakeSquirrel
			});

			const status = await updater.checkForUpdates();
			expect(status.phase).toBe('ready');
			expect(feedUrlSeen).toMatch(/^http:\/\/127\.0\.0\.1:\d+\/feed\.json$/);
			expect(updater.applyUpdate().ok).toBe(true);
			expect(quitCalled).toBe(true);
		} finally {
			server.close();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('resolves initial channel from install-meta.json when no runtime preference is saved', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-meta-chan-'));
		try {
			const installRoot = path.join(tmp, 'install');
			const vDir = path.join(installRoot, 'versions', '0.2.0-nightly.1');
			const userDataDir = path.join(tmp, 'userData');
			fs.mkdirSync(vDir, { recursive: true });
			fs.writeFileSync(
				path.join(vDir, 'install-meta.json'),
				JSON.stringify({ managedBy: 'portable', installRoot, channel: 'nightly' })
			);
			const updater = new DesktopUpdater({
				currentVersion: '0.2.0-nightly.1',
				userDataDir,
				appRoot: path.join(vDir, 'resources', 'app'),
				execPath: path.join(vDir, 'repose-desktop-bin'),
				platform: 'linux',
				arch: 'x64',
				env: {}
			});
			expect(updater.getStatus().channel).toBe('nightly');
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('handles install-desktop.sh early-crash wrapper rollback, non-double-counting, and skip-version persistence', () => {
		if (process.platform !== 'linux') return;
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-install-sh-latch-'));
		try {
			const fakeHome = path.join(tmp, 'home');
			const xdgConfig = path.join(fakeHome, '.config');
			const xdgData = path.join(fakeHome, '.local', 'share');
			const installRoot = path.join(fakeHome, '.local', 'opt', 'repose-desktop');
			fs.mkdirSync(fakeHome, { recursive: true });

			const v1Tar = path.join(tmp, 'v1.tar.gz');
			const v2Tar = path.join(tmp, 'v2.tar.gz');
			fs.writeFileSync(
				v1Tar,
				buildTarGz([
					{ name: 'repose-desktop/', type: '5' },
					{
						name: 'repose-desktop/repose-desktop',
						type: '0',
						content: '#!/usr/bin/env bash\necho "ran:v1:inc=${REPOSE_DESKTOP_LATCH_INCREMENTED:-0}"\n',
						mode: 0o755
					}
				])
			);
			fs.writeFileSync(
				v2Tar,
				buildTarGz([
					{ name: 'repose-desktop/', type: '5' },
					{
						name: 'repose-desktop/repose-desktop',
						type: '0',
						content: '#!/usr/bin/env bash\necho "ran:v2:inc=${REPOSE_DESKTOP_LATCH_INCREMENTED:-0}"\n',
						mode: 0o755
					}
				])
			);

			const installScript = path.resolve(__dirname, '../../../scripts/install-desktop.sh');
			const env = {
				...process.env,
				HOME: fakeHome,
				XDG_CONFIG_HOME: xdgConfig,
				XDG_DATA_HOME: xdgData
			};

			execFileSync('bash', [installScript, '--local-tarball', v1Tar, '--version', '0.1.0'], {
				env,
				stdio: 'pipe'
			});
			execFileSync('bash', [installScript, '--local-tarball', v2Tar, '--version', '0.2.0'], {
				env,
				stdio: 'pipe'
			});

			const launcher = path.join(fakeHome, '.local', 'bin', 'repose-desktop');
			const userDataDir = path.join(xdgConfig, 'repose-desktop');
			const otaDir = path.join(userDataDir, 'ota');
			const latchPath = path.join(otaDir, 'pending-update.json');
			fs.mkdirSync(otaDir, { recursive: true });
			fs.writeFileSync(
				latchPath,
				JSON.stringify({
					from: '0.1.0',
					to: '0.2.0',
					attempts: 0,
					installedAt: Date.now(),
					installRoot
				}),
				{ mode: 0o600 }
			);

			// Boot #1 via wrapper: increments attempts 0 -> 1 and exports REPOSE_DESKTOP_LATCH_INCREMENTED=1.
			const out1 = execFileSync(launcher, [], { env, encoding: 'utf8' }).trim();
			expect(out1).toBe('ran:v2:inc=1');
			expect(JSON.parse(fs.readFileSync(latchPath, 'utf8')).attempts).toBe(1);

			// Updater seeing REPOSE_DESKTOP_LATCH_INCREMENTED=1 must NOT double-count boot #1 into a rollback.
			const boot1Env: NodeJS.ProcessEnv = { REPOSE_DESKTOP_LATCH_INCREMENTED: '1' };
			const boot1Updater = new DesktopUpdater({
				currentVersion: '0.2.0',
				userDataDir,
				appRoot: path.join(installRoot, 'versions', '0.2.0', 'resources', 'app'),
				execPath: path.join(installRoot, 'versions', '0.2.0', 'repose-desktop-bin'),
				platform: 'linux',
				arch: 'x64',
				env: boot1Env
			});
			const boot1Res = boot1Updater.checkBootHealthLatch();
			expect(boot1Res).toEqual({ rolledBack: false, pendingActive: true });
			expect(JSON.parse(fs.readFileSync(latchPath, 'utf8')).attempts).toBe(1);
			expect(boot1Env.REPOSE_DESKTOP_LATCH_INCREMENTED).toBeUndefined();

			// Boot #2 via wrapper (early crash before JS): increments attempts 1 -> 2.
			const out2 = execFileSync(launcher, [], { env, encoding: 'utf8' }).trim();
			expect(out2).toBe('ran:v2:inc=1');
			expect(JSON.parse(fs.readFileSync(latchPath, 'utf8')).attempts).toBe(2);

			// Boot #3 via wrapper: sees attempts >= 2 -> flips current -> versions/0.1.0, writes skipped-version, runs v1!
			const out3 = execFileSync(launcher, [], { env, encoding: 'utf8' }).trim();
			expect(out3).toBe('ran:v1:inc=0');
			expect(fs.readlinkSync(path.join(installRoot, 'current'))).toBe('versions/0.1.0');
			expect(fs.existsSync(latchPath)).toBe(false);
			expect(fs.readFileSync(path.join(otaDir, 'skipped-version'), 'utf8').trim()).toBe('0.2.0');

			// Recovered v0.1.0 consumes skipped-version into runtime-prefs.json so 0.2.0 is never silently re-downloaded.
			const recoveredUpdater = new DesktopUpdater({
				currentVersion: '0.1.0',
				userDataDir,
				appRoot: path.join(installRoot, 'versions', '0.1.0', 'resources', 'app'),
				execPath: path.join(installRoot, 'versions', '0.1.0', 'repose-desktop-bin'),
				platform: 'linux',
				arch: 'x64',
				env: {}
			});
			const recoveredOutcome = recoveredUpdater.checkBootHealthLatch();
			expect(recoveredOutcome).toEqual({
				rolledBack: false,
				pendingActive: false,
				skippedVersion: '0.2.0'
			});
			expect(fs.existsSync(path.join(otaDir, 'skipped-version'))).toBe(false);
			expect(readRuntimePrefs(userDataDir).otaSkippedVersion).toBe('0.2.0');
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('DesktopUpdater version management', () => {
	it('reports what is installed, keeps 5 builds after an update, and downloads a version once', async () => {
		const builds = ['0.1.0', '0.2.0', '0.3.0', '0.4.0', '0.5.0', '0.6.0', '0.7.0'].map(
			(version) => ({ version })
		);
		await withPortableFeed(builds, { current: '0.3.0', previous: '0.1.0' }, async (ctx) => {
			fs.mkdirSync(path.join(ctx.installRoot, 'versions', '.staging-0.7.5-999'));
			fs.mkdirSync(path.join(ctx.installRoot, 'versions', 'not-a-version'));
			const updater = ctx.updaterFor('0.3.0');

			const before = updater.getStatus();
			expect(before.installedVersions?.map((v) => v.version)).toEqual([
				'0.7.0',
				'0.6.0',
				'0.5.0',
				'0.4.0',
				'0.3.0',
				'0.2.0',
				'0.1.0'
			]);
			expect(before.installedVersions?.find((v) => v.current)?.version).toBe('0.3.0');
			expect(before.previousVersion).toBe('0.1.0');
			expect(before.daemonVersion).toBe('0.3.1');
			expect(before.skippedVersion).toBeUndefined();

			Object.assign(ctx.feed, { version: '0.8.0', seq: 20 });
			const staged = await updater.checkForUpdates();
			expect(staged.phase).toBe('ready');
			expect(staged.publishedAt).toBe('2026-12-16T20:00:00Z');
			expect(staged.assetSize).toBeGreaterThan(0);
			expect(staged.previousVersion).toBe('0.3.0');

			// The new build and the running one always stay; the newest fill the rest.
			const kept = staged.installedVersions?.map((v) => v.version);
			expect(kept).toHaveLength(MAX_INSTALLED_VERSIONS);
			expect(kept).toEqual(['0.8.0', '0.7.0', '0.6.0', '0.5.0', '0.3.0']);
			expect(staged.installedVersions?.find((v) => v.current)?.version).toBe('0.8.0');
			expect(staged.installedVersions?.find((v) => v.previous)?.version).toBe('0.3.0');
			const onDisk = fs.readdirSync(path.join(ctx.installRoot, 'versions')).sort();
			expect(onDisk).toEqual(['0.3.0', '0.5.0', '0.6.0', '0.7.0', '0.8.0', 'not-a-version']);

			// A later poll finds the same version: no second download.
			expect((await updater.checkForUpdates({ background: true })).phase).toBe('ready');
			expect(ctx.assetRequests()).toBe(1);

			// A poll that cannot reach the feed leaves the downloaded build ready to apply.
			ctx.feed.manifestStatus = 503;
			const offline = await updater.checkForUpdates({ background: true });
			expect(offline.phase).toBe('ready');
			expect(offline.error).toBeUndefined();
			expect(updater.applyUpdate().ok).toBe(true);
		});
	});

	it('classifies a failed check so the UI can say it in plain words', async () => {
		await withPortableFeed([{ version: '0.3.0' }], { current: '0.3.0' }, async (ctx) => {
			const updater = ctx.updaterFor('0.3.0');
			ctx.feed.manifestStatus = 503;
			const offline = await updater.checkForUpdates();
			expect(offline.phase).toBe('error');
			expect(offline.errorCode).toBe('network');

			// Signed for the other channel: refused before anything is downloaded.
			Object.assign(ctx.feed, { manifestStatus: 200, channel: 'nightly', version: '0.9.0' });
			const wrongChannel = await updater.checkForUpdates();
			expect(wrongChannel.phase).toBe('error');
			expect(wrongChannel.errorCode).toBe('verification');
			expect(wrongChannel.errorStep).toBe('check');
			expect(ctx.assetRequests()).toBe(0);

			// The download arrives and stops halfway through unpacking (a file where a
			// directory has to go). That is this machine's failure, not the network's, and
			// the status and the log name the step without a path in them.
			Object.assign(ctx.feed, {
				channel: 'stable',
				version: '0.4.0',
				seq: 5,
				archive: buildTarGz([
					{ name: 'repose-desktop/', type: '5' },
					{ name: 'repose-desktop/repose-desktop', type: '0', content: '#!/bin/sh\n' },
					{ name: 'repose-desktop/repose-desktop/child', type: '0', content: 'x' }
				])
			});
			const unpacked = await updater.checkForUpdates();
			expect(unpacked).toMatchObject({
				phase: 'error',
				errorCode: 'install',
				errorStep: 'extract',
				error: 'install at extract'
			});
			expect(ctx.logText()).toContain('ota_check_error channel=stable code=install step=extract');
			expect(ctx.logText()).not.toContain(ctx.tmp);
			// Nothing half-unpacked stays behind for the next attempt to trip on.
			expect(fs.readdirSync(path.join(ctx.installRoot, 'versions'))).toEqual(['0.3.0']);
			expect(fs.readdirSync(path.join(ctx.userDataDir, 'ota', 'staging'))).toEqual([]);
		});
	});

	it('switches to an installed build, refuses anything that is not one, and stays off the build left behind', async () => {
		const builds = [{ version: '0.1.0' }, { version: '0.2.0' }, { version: '0.3.0' }];
		await withPortableFeed(builds, { current: '0.3.0', previous: '0.2.0' }, async (ctx) => {
			const currentLink = path.join(ctx.installRoot, 'current');
			const latchPath = path.join(ctx.userDataDir, 'ota', 'pending-update.json');
			fs.mkdirSync(path.dirname(latchPath), { recursive: true });
			fs.writeFileSync(
				latchPath,
				JSON.stringify({ from: '0.2.0', to: '0.3.0', attempts: 1, installRoot: ctx.installRoot })
			);
			// A directory outside versions/ reachable through a link with a version-shaped name.
			const outside = path.join(ctx.tmp, 'outside');
			fs.mkdirSync(outside);
			fs.symlinkSync(outside, path.join(ctx.installRoot, 'versions', '9.9.9'));

			const updater = ctx.updaterFor('0.3.0');
			for (const bad of ['../outside', 'versions/0.1.0', '0.1.0/..', '', '0.4.0', '9.9.9', '0.3.0']) {
				expect(updater.switchVersion(bad).ok, bad).toBe(false);
			}
			expect(updater.switchVersion(undefined as unknown as string).ok).toBe(false);
			expect(fs.readlinkSync(currentLink)).toBe('versions/0.3.0');
			expect(fs.existsSync(latchPath)).toBe(true);
			expect(ctx.relaunches).toEqual([]);

			expect(updater.switchVersion('0.1.0')).toEqual({ ok: true });
			expect(fs.readlinkSync(currentLink)).toBe('versions/0.1.0');
			expect(fs.readlinkSync(path.join(ctx.installRoot, 'previous'))).toBe('versions/0.3.0');
			expect(fs.existsSync(latchPath)).toBe(false);
			expect(ctx.relaunches).toEqual([path.join(ctx.installRoot, 'current', 'repose-desktop')]);

			// Back on 0.1.0: the build left by hand is reported, and a background check leaves it alone.
			const older = ctx.updaterFor('0.1.0');
			expect(older.getStatus().skippedVersion).toBe('0.3.0');
			expect(older.getStatus().skippedReason).toBe('manual');
			Object.assign(ctx.feed, { version: '0.3.0', seq: 30 });
			expect((await older.checkForUpdates({ background: true })).phase).toBe('available');
			expect(ctx.assetRequests()).toBe(0);
			expect(fs.readlinkSync(currentLink)).toBe('versions/0.1.0');

			// Choosing that build again clears the skip.
			expect(older.switchVersion('0.3.0').ok).toBe(true);
			expect(readRuntimePrefs(ctx.userDataDir).otaSkippedVersion).toBeUndefined();
			expect(readRuntimePrefs(ctx.userDataDir).otaSkippedReason).toBeUndefined();
			expect(fs.readlinkSync(currentLink)).toBe('versions/0.3.0');
		});
	});

	it('keeps a crash skip when the user goes further back', async () => {
		const builds = [{ version: '0.1.0' }, { version: '0.2.0' }, { version: '0.3.0' }];
		await withPortableFeed(builds, { current: '0.2.0', previous: '0.1.0' }, async (ctx) => {
			writeRuntimePrefs({ otaSkippedVersion: '0.3.0' }, ctx.userDataDir);
			const updater = ctx.updaterFor('0.2.0');
			expect(updater.getStatus().skippedReason).toBe('crash');
			expect(updater.switchVersion('0.1.0').ok).toBe(true);
			expect(readRuntimePrefs(ctx.userDataDir).otaSkippedVersion).toBe('0.3.0');
		});
	});

	it('moves a Nightly install to a lower Stable version, with a separate anti-rollback seq per channel', async () => {
		const nightly = '0.4.0-nightly.5';
		const builds = [{ version: nightly, channel: 'nightly' as const }];
		await withPortableFeed(builds, { current: nightly }, async (ctx) => {
			writeRuntimePrefs({ updateChannel: 'nightly', otaLastSeq: 500 }, ctx.userDataDir);
			Object.assign(ctx.feed, { channel: 'stable', version: '0.3.0', seq: 10 });

			const updater = ctx.updaterFor(nightly);
			expect(updater.getStatus().channel).toBe('nightly');

			const switched = updater.setChannel('stable');
			expect(switched.channel).toBe('stable');
			expect(readRuntimePrefs(ctx.userDataDir).otaLastSeqByChannel).toEqual({ nightly: 500 });

			// Stable's seq 10 is below Nightly's 500 and its version is lower: both are fine across channels.
			const staged = await updater.checkForUpdates();
			expect(staged.phase).toBe('ready');
			expect(staged.latestVersion).toBe('0.3.0');
			expect(fs.readlinkSync(path.join(ctx.installRoot, 'current'))).toBe('versions/0.3.0');
			expect(readRuntimePrefs(ctx.userDataDir).otaLastSeqByChannel).toEqual({
				nightly: 500,
				stable: 10
			});

			// Changing back before restarting takes the downloaded Stable build out of the way.
			const back = updater.setChannel('nightly');
			expect(back.phase).toBe('idle');
			expect(back.latestVersion).toBeUndefined();
			expect(fs.readlinkSync(path.join(ctx.installRoot, 'current'))).toBe(`versions/${nightly}`);
			expect(updater.applyUpdate().ok).toBe(false);

			// Within Stable the seq still only goes up: a replayed older manifest is refused.
			const fresh = ctx.updaterFor(nightly, { REPOSE_DESKTOP_UPDATE_CHANNEL: 'stable' });
			Object.assign(ctx.feed, { version: '0.2.9', seq: 9 });
			const replayed = await fresh.checkForUpdates();
			expect(replayed.phase).toBe('error');
			expect(replayed.errorCode).toBe('verification');
			expect(fs.readlinkSync(path.join(ctx.installRoot, 'current'))).toBe(`versions/${nightly}`);
		});
	});

	it('treats a lower version on the same channel as up to date', async () => {
		await withPortableFeed([{ version: '0.3.0' }], { current: '0.3.0' }, async (ctx) => {
			Object.assign(ctx.feed, { version: '0.2.0', seq: 4 });
			const status = await ctx.updaterFor('0.3.0').checkForUpdates();
			expect(status.phase).toBe('up-to-date');
			expect(ctx.assetRequests()).toBe(0);
		});
	});

	it('scanInstalledVersions ignores links and names that are not versions', () => {
		const root = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-scan-'));
		try {
			fs.mkdirSync(path.join(root, 'versions', '1.2.0'), { recursive: true });
			fs.mkdirSync(path.join(root, 'versions', '1.10.0'));
			fs.mkdirSync(path.join(root, 'versions', '.staging-1.11.0-1'));
			fs.writeFileSync(path.join(root, 'versions', '1.3.0'), 'a file, not a build');
			fs.symlinkSync('../../etc', path.join(root, 'current'));
			expect(scanInstalledVersions(root)).toEqual({
				installedVersions: [
					{ version: '1.10.0', current: false, previous: false },
					{ version: '1.2.0', current: false, previous: false }
				]
			});
			expect(scanInstalledVersions(path.join(root, 'missing'))).toEqual({ installedVersions: [] });
		} finally {
			fs.rmSync(root, { recursive: true, force: true });
		}
	});
});

describe('check-linux-tarball.sh', () => {
	it('passes the shipped layout and refuses a .asar path or a missing app', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-check-tarball-'));
		const script = path.resolve(__dirname, '../../../scripts/check-linux-tarball.sh');
		const shipped = [
			{ name: 'repose-desktop/', type: '5' as const },
			{ name: 'repose-desktop/repose-desktop', content: '#!/bin/sh\n' },
			{ name: 'repose-desktop/repose-desktop-bin', content: 'elf' },
			{ name: 'repose-desktop/libffmpeg.so', content: 'so' },
			{ name: 'repose-desktop/icudtl.dat', content: 'icu' },
			{ name: 'repose-desktop/resources.pak', content: 'pak' },
			{ name: 'repose-desktop/resources/app/package.json', content: '{}' },
			{ name: 'repose-desktop/resources/app/dist/main/index.js', content: '' },
			{ name: 'repose-desktop/resources/app/dist/preload/index.js', content: '' },
			{ name: 'repose-desktop/resources/app/dist/renderer/index.html', content: '' },
			{ name: 'repose-desktop/resources/bin/repose-desktopd', content: 'elf' }
		];
		const check = (entries: Parameters<typeof buildTarGz>[0]) => {
			const tarball = path.join(tmp, 'bundle.tar.gz');
			fs.writeFileSync(tarball, buildTarGz(entries));
			return spawnSync('bash', [script, tarball], { encoding: 'utf8' });
		};
		try {
			expect(check(shipped).status).toBe(0);
			// Electron tests the whole path, in any case, so a directory name counts too.
			for (const bad of [
				'repose-desktop/resources/default_app.asar',
				'repose-desktop/resources/App.ASAR.unpacked/addon.node'
			]) {
				const refused = check([...shipped, { name: bad, content: 'x' }]);
				expect(refused.status).toBe(1);
				expect(refused.stderr).toContain(bad);
			}
			// Dropping a required runtime library or sidecar must fail.
			for (const missing of ['repose-desktop/libffmpeg.so', 'repose-desktop/resources/bin/repose-desktopd']) {
				const refused = check(shipped.filter((e) => e.name !== missing));
				expect(refused.status).toBe(1);
				expect(refused.stderr).toContain(missing);
			}
			expect(check([{ name: 'repose-desktop/', type: '5' }]).status).toBe(1);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('sign-manifest.mjs round-trip verification', () => {
	it('produces manifest.json + manifest.json.sig accepted by parseAndVerifyManifest', () => {
		const { publicKey, privateKey } = makeTestKeyPair();
		const { publicKey: wrongPublicKey } = makeTestKeyPair();
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-sign-manifest-'));
		try {
			const keyPath = path.join(tmp, 'release.key.pem');
			const pubPath = path.join(tmp, 'release.pub.pem');
			const outDir = path.join(tmp, 'out');
			const linuxTar = path.join(tmp, 'repose-desktop-linux-x86_64.tar.gz');
			const macZip = path.join(tmp, 'Repose-0.2.0-macos-arm64.zip');
			const linuxPayload = Buffer.from('synthetic-linux-tarball-bytes');
			const macPayload = Buffer.from('synthetic-macos-zip-bytes');

			fs.writeFileSync(keyPath, privateKey, { mode: 0o600 });
			fs.writeFileSync(pubPath, publicKey, { mode: 0o644 });
			fs.writeFileSync(linuxTar, linuxPayload);
			fs.writeFileSync(macZip, macPayload);

			const scriptPath = path.resolve(__dirname, '../../../scripts/sign-manifest.mjs');
			execFileSync(
				process.execPath,
				[
					scriptPath,
					'--channel',
					'stable',
					'--version',
					'v0.2.0',
					'--seq',
					'7',
					'--published-at',
					'2026-12-16T21:00:00Z',
					'--notes-url',
					'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.2.0',
					'--base-url',
					'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.2.0',
					'--asset',
					`linux-x64=${linuxTar}`,
					'--asset',
					`darwin-arm64=${macZip}`,
					'--key',
					keyPath,
					'--pubkey',
					pubPath,
					'--out-dir',
					outDir
				],
				{ stdio: 'pipe' }
			);

			const rawManifest = fs.readFileSync(path.join(outDir, 'manifest.json'));
			const rawSig = fs.readFileSync(path.join(outDir, 'manifest.json.sig'));
			expect(rawSig[0]).toBe(0x30); // DER SEQUENCE

			const verified = parseAndVerifyManifest(rawManifest, rawSig, {
				expectedChannel: 'stable',
				lastSeq: 6,
				pubKeyPem: publicKey
			});
			expect(verified.version).toBe('0.2.0');
			expect(verified.channel).toBe('stable');
			expect(verified.seq).toBe(7);
			expect(verified.assets['linux-x64']).toEqual({
				url: 'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.2.0/repose-desktop-linux-x86_64.tar.gz',
				sha256: sha256HexBuffer(linuxPayload),
				size: linuxPayload.length
			});
			expect(verified.assets['darwin-arm64']).toEqual({
				url: 'https://github.com/Heracraft/repose-desktop/releases/download/desktop-v0.2.0/Repose-0.2.0-macos-arm64.zip',
				sha256: sha256HexBuffer(macPayload),
				size: macPayload.length
			});

			// Rejects signature against an untrusted public key.
			expect(() =>
				parseAndVerifyManifest(rawManifest, rawSig, {
					expectedChannel: 'stable',
					pubKeyPem: wrongPublicKey
				})
			).toThrow(OtaManifestError);

			// Rejects tampered manifest bytes.
			const tampered = rawManifest.toString('utf8').replace('"seq": 7', '"seq": 8');
			expect(() =>
				parseAndVerifyManifest(tampered, rawSig, {
					expectedChannel: 'stable',
					pubKeyPem: publicKey
				})
			).toThrow(OtaManifestError);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});
});

describe('macOS Homebrew Cask detection and template contract', () => {
	it('detects Homebrew Cask installs when Caskroom symlinks to the running .app bundle', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-brew-real-'));
		try {
			const installedApp = path.join(tmp, 'Applications', 'Repose.app');
			const appRoot = path.join(installedApp, 'Contents', 'Resources', 'app');
			const resourcesPath = path.join(installedApp, 'Contents', 'Resources');
			const execPath = path.join(installedApp, 'Contents', 'MacOS', 'Repose');
			fs.mkdirSync(appRoot, { recursive: true });
			fs.mkdirSync(path.dirname(execPath), { recursive: true });
			fs.writeFileSync(execPath, '#!/bin/sh\n', { mode: 0o755 });

			const missingArmCaskroom = path.join(tmp, 'opt-homebrew', 'Caskroom');
			const intelCaskroom = path.join(tmp, 'usr-local', 'Caskroom');
			const caskVerDir = path.join(intelCaskroom, 'repose-desktop', '0.2.0');
			fs.mkdirSync(path.join(intelCaskroom, 'repose-desktop', '.metadata', '0.2.0'), {
				recursive: true
			});
			fs.mkdirSync(caskVerDir, { recursive: true });
			fs.symlinkSync(installedApp, path.join(caskVerDir, 'Repose.app'));

			const ownership = detectInstallMode({
				platform: 'darwin',
				appRoot,
				resourcesPath,
				execPath,
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [missingArmCaskroom, intelCaskroom]
			});
			expect(ownership).toEqual({
				managedBy: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop'
			});

			const updater = new DesktopUpdater({
				currentVersion: '0.2.0',
				userDataDir: path.join(tmp, 'userData'),
				appRoot,
				resourcesPath,
				execPath,
				platform: 'darwin',
				arch: 'arm64',
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [missingArmCaskroom, intelCaskroom],
				env: {}
			});
			expect(updater.getStatus()).toMatchObject({
				installMode: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop'
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('does not misclassify a separate DMG copy of Repose.app when Homebrew also installed the cask', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-brew-dmg-copy-'));
		try {
			const brewApp = path.join(tmp, 'Applications', 'Repose.app');
			const downloadsApp = path.join(tmp, 'Downloads', 'Repose.app');
			const downloadsAppRoot = path.join(downloadsApp, 'Contents', 'Resources', 'app');
			const downloadsExec = path.join(downloadsApp, 'Contents', 'MacOS', 'Repose');
			fs.mkdirSync(path.join(brewApp, 'Contents', 'MacOS'), { recursive: true });
			fs.mkdirSync(downloadsAppRoot, { recursive: true });
			fs.mkdirSync(path.dirname(downloadsExec), { recursive: true });
			fs.writeFileSync(downloadsExec, '#!/bin/sh\n', { mode: 0o755 });

			const caskroom = path.join(tmp, 'Caskroom');
			const caskVerDir = path.join(caskroom, 'repose-desktop', '0.2.0');
			fs.mkdirSync(caskVerDir, { recursive: true });
			fs.symlinkSync(brewApp, path.join(caskVerDir, 'Repose.app'));

			const signed = detectInstallMode({
				platform: 'darwin',
				appRoot: downloadsAppRoot,
				execPath: downloadsExec,
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [caskroom]
			});
			expect(signed).toEqual({
				managedBy: 'dmg',
				selfUpdatable: true,
				macBundlePath: fs.realpathSync(downloadsApp),
				macUpdateStrategy: 'squirrel',
				upgradeHint: undefined
			});

			const adhocWritable = detectInstallMode({
				platform: 'darwin',
				appRoot: downloadsAppRoot,
				execPath: downloadsExec,
				isPackaged: true,
				isMacCodeSigned: false,
				caskroomDirs: [caskroom]
			});
			expect(adhocWritable).toEqual({
				managedBy: 'dmg',
				selfUpdatable: true,
				macBundlePath: fs.realpathSync(downloadsApp),
				macUpdateStrategy: 'direct',
				upgradeHint: undefined
			});

			const readOnly = detectInstallMode({
				platform: 'darwin',
				appRoot: downloadsAppRoot,
				execPath: downloadsExec,
				isPackaged: true,
				isMacCodeSigned: false,
				isMacBundleWritable: false,
				caskroomDirs: [caskroom]
			});
			expect(readOnly).toEqual({
				managedBy: 'dmg',
				selfUpdatable: false,
				macBundlePath: fs.realpathSync(downloadsApp),
				upgradeHint: 'Download the latest release from GitHub Releases'
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('ignores .metadata, broken symlinks, missing Caskroom dirs, and unreadable dirs without throwing', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-brew-edge-'));
		const unreadableDir = path.join(tmp, 'Caskroom', 'repose-desktop', '0.1.9');
		try {
			const runningApp = path.join(tmp, 'Applications', 'Repose.app');
			const appRoot = path.join(runningApp, 'Contents', 'Resources', 'app');
			const execPath = path.join(runningApp, 'Contents', 'MacOS', 'Repose');
			fs.mkdirSync(appRoot, { recursive: true });
			fs.mkdirSync(path.dirname(execPath), { recursive: true });
			fs.writeFileSync(execPath, '#!/bin/sh\n', { mode: 0o755 });

			const caskroom = path.join(tmp, 'Caskroom');
			const metadataDir = path.join(caskroom, 'repose-desktop', '.metadata');
			const brokenVerDir = path.join(caskroom, 'repose-desktop', '0.2.0');
			fs.mkdirSync(metadataDir, { recursive: true });
			fs.mkdirSync(brokenVerDir, { recursive: true });
			fs.mkdirSync(unreadableDir, { recursive: true });

			// Even if .metadata contained a .app symlink to the running bundle, it must be ignored.
			fs.symlinkSync(runningApp, path.join(metadataDir, 'Repose.app'));
			// Broken symlink inside a real version directory.
			fs.symlinkSync(path.join(tmp, 'nonexistent', 'Repose.app'), path.join(brokenVerDir, 'Repose.app'));
			// Unreadable version directory (skip chmod assertion when running as root).
			if (process.getuid?.() !== 0) {
				fs.chmodSync(unreadableDir, 0o000);
			}

			const ownership = detectInstallMode({
				platform: 'darwin',
				appRoot,
				execPath,
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [path.join(tmp, 'missing-caskroom'), caskroom]
			});
			expect(ownership).toEqual({
				managedBy: 'dmg',
				selfUpdatable: true,
				macBundlePath: fs.realpathSync(runningApp),
				macUpdateStrategy: 'squirrel',
				upgradeHint: undefined
			});
		} finally {
			try {
				fs.chmodSync(unreadableDir, 0o755);
			} catch {
				// Ignore cleanup errors.
			}
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('keeps direct /opt/homebrew, /Caskroom, and /Cellar path fallback detection', () => {
		for (const execPath of [
			'/opt/homebrew/Caskroom/repose-desktop/0.2.0/Repose.app/Contents/MacOS/Repose',
			'/usr/local/Caskroom/repose-desktop/0.2.0/Repose.app/Contents/MacOS/Repose',
			'/usr/local/Cellar/repose-desktop/0.2.0/Repose.app/Contents/MacOS/Repose'
		]) {
			const ownership = detectInstallMode({
				platform: 'darwin',
				execPath,
				caskroomDirs: []
			});
			expect(ownership).toEqual({
				managedBy: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop'
			});
		}
	});

	it('resolves nested helper .app paths to the outer Repose.app bundle', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-brew-helper-'));
		try {
			const installedApp = path.join(tmp, 'Applications', 'Repose.app');
			const helperExec = path.join(
				installedApp,
				'Contents',
				'Frameworks',
				'Repose Helper.app',
				'Contents',
				'MacOS',
				'Repose Helper'
			);
			fs.mkdirSync(path.dirname(helperExec), { recursive: true });
			fs.writeFileSync(helperExec, '#!/bin/sh\n', { mode: 0o755 });

			const caskroom = path.join(tmp, 'Caskroom');
			const caskVerDir = path.join(caskroom, 'repose-desktop', '0.2.0');
			fs.mkdirSync(caskVerDir, { recursive: true });
			fs.symlinkSync(installedApp, path.join(caskVerDir, 'Repose.app'));

			const ownership = detectInstallMode({
				platform: 'darwin',
				execPath: helperExec,
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [caskroom]
			});
			expect(ownership).toEqual({
				managedBy: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop'
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('handles symlinked parent dirs, chained symlinks, non-.app files, and multiple version dirs', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-brew-chain-'));
		try {
			const realAppsDir = path.join(tmp, 'real-apps');
			const aliasAppsDir = path.join(tmp, 'alias-apps');
			const installedApp = path.join(realAppsDir, 'Repose.app');
			const unrelatedApp = path.join(tmp, 'Other', 'Repose.app');
			const execPath = path.join(aliasAppsDir, 'Repose.app', 'Contents', 'MacOS', 'Repose');
			fs.mkdirSync(path.join(installedApp, 'Contents', 'MacOS'), { recursive: true });
			fs.writeFileSync(path.join(installedApp, 'Contents', 'MacOS', 'Repose'), '#!/bin/sh\n', {
				mode: 0o755
			});
			fs.mkdirSync(unrelatedApp, { recursive: true });
			fs.symlinkSync(realAppsDir, aliasAppsDir);

			// Chained symlink target: Caskroom/0.2.0/Repose.app -> hopLink -> installedApp
			const hopLink = path.join(tmp, 'hop-repose.app');
			fs.symlinkSync(installedApp, hopLink);

			const caskroom = path.join(tmp, 'Caskroom');
			const vOldBroken = path.join(caskroom, 'repose-desktop', '0.1.0');
			const vMidMismatch = path.join(caskroom, 'repose-desktop', '0.1.5');
			const vNewMatch = path.join(caskroom, 'repose-desktop', '0.2.0');
			fs.mkdirSync(vOldBroken, { recursive: true });
			fs.mkdirSync(vMidMismatch, { recursive: true });
			fs.mkdirSync(vNewMatch, { recursive: true });

			fs.symlinkSync(path.join(tmp, 'deleted', 'Repose.app'), path.join(vOldBroken, 'Repose.app'));
			fs.writeFileSync(path.join(vMidMismatch, 'README.txt'), 'not an app');
			fs.symlinkSync(unrelatedApp, path.join(vMidMismatch, 'Repose.app'));
			fs.writeFileSync(path.join(vNewMatch, 'notes.txt'), 'non-.app file');
			fs.symlinkSync(hopLink, path.join(vNewMatch, 'Repose.app'));

			const ownership = detectInstallMode({
				platform: 'darwin',
				execPath,
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: [caskroom]
			});
			expect(ownership).toEqual({
				managedBy: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop'
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('respects install-meta.json precedence on darwin for both homebrew and dmg overrides', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-brew-meta-'));
		try {
			const brewMetaApp = path.join(tmp, 'MetaBrew', 'Repose.app');
			const brewResources = path.join(brewMetaApp, 'Contents', 'Resources');
			fs.mkdirSync(brewResources, { recursive: true });
			fs.writeFileSync(
				path.join(brewResources, 'install-meta.json'),
				JSON.stringify({ managedBy: 'homebrew' })
			);

			expect(
				detectInstallMode({
					platform: 'darwin',
					resourcesPath: brewResources,
					execPath: path.join(brewMetaApp, 'Contents', 'MacOS', 'Repose'),
					caskroomDirs: []
				})
			).toEqual({
				managedBy: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop'
			});

			const dmgMetaApp = path.join(tmp, 'Applications', 'Repose.app');
			const dmgResources = path.join(dmgMetaApp, 'Contents', 'Resources');
			fs.mkdirSync(dmgResources, { recursive: true });
			fs.writeFileSync(
				path.join(dmgResources, 'install-meta.json'),
				JSON.stringify({ managedBy: 'dmg' })
			);

			const caskroom = path.join(tmp, 'Caskroom');
			const caskVerDir = path.join(caskroom, 'repose-desktop', '0.2.0');
			fs.mkdirSync(caskVerDir, { recursive: true });
			fs.symlinkSync(dmgMetaApp, path.join(caskVerDir, 'Repose.app'));

			expect(
				detectInstallMode({
					platform: 'darwin',
					resourcesPath: dmgResources,
					execPath: path.join(dmgMetaApp, 'Contents', 'MacOS', 'Repose'),
					isPackaged: true,
					isMacCodeSigned: true,
					caskroomDirs: [caskroom]
				})
			).toEqual({
				managedBy: 'dmg',
				selfUpdatable: true,
				macBundlePath: fs.realpathSync(dmgMetaApp),
				macUpdateStrategy: 'squirrel',
				upgradeHint: undefined
			});
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('keeps packaging/homebrew/repose-desktop.rb aligned with upgradeHintFor(homebrew)', () => {
		const caskFile = path.resolve(__dirname, '../../../packaging/homebrew/repose-desktop.rb');
		const caskFileName = path.basename(caskFile, '.rb');
		const content = fs.readFileSync(caskFile, 'utf8');

		const tokenMatch = content.match(/^cask\s+"([^"]+)"\s+do\b/m);
		expect(tokenMatch).not.toBeNull();
		const token = tokenMatch![1];

		expect(token).toBe('repose-desktop');
		expect(token).toBe(caskFileName);
		expect(content).toMatch(/^\s*name\s+"Repose"\s*$/m);
		expect(content).toMatch(/^\s*app\s+"Repose\.app"\s*$/m);

		const hint = upgradeHintFor('homebrew');
		expect(hint).toBe(`brew upgrade --cask ${token}`);
	});
});

describe('macOS direct OTA swap and Squirrel hardening (I-2816)', () => {
	function writeFakeMacApp(root: string, opts: { version: string; bundleId?: string; omitSidecar?: boolean }): string {
		const appDir = path.join(root, 'Repose.app');
		const contents = path.join(appDir, 'Contents');
		fs.mkdirSync(path.join(contents, 'MacOS'), { recursive: true });
		fs.mkdirSync(path.join(contents, 'Resources', 'app'), { recursive: true });
		fs.mkdirSync(path.join(contents, 'Resources', 'bin'), { recursive: true });
		fs.mkdirSync(path.join(contents, 'Frameworks', 'Electron Framework.framework'), {
			recursive: true
		});
		fs.writeFileSync(path.join(contents, 'MacOS', 'Repose'), '#!/bin/sh\n', { mode: 0o755 });
		fs.writeFileSync(
			path.join(contents, 'Info.plist'),
			`<?xml version="1.0"?><plist><dict><key>CFBundleIdentifier</key><string>${opts.bundleId ?? 'run.repose.desktop'}</string><key>CFBundleShortVersionString</key><string>${opts.version}</string></dict></plist>\n`
		);
		fs.writeFileSync(
			path.join(contents, 'Resources', 'app', 'package.json'),
			JSON.stringify({ name: 'repose-desktop', version: opts.version })
		);
		if (!opts.omitSidecar) {
			fs.writeFileSync(path.join(contents, 'Resources', 'bin', 'repose-desktopd'), '#!/bin/sh\n', {
				mode: 0o755
			});
		}
		fs.writeFileSync(
			path.join(contents, 'Frameworks', 'Electron Framework.framework', 'Electron Framework'),
			'macho'
		);
		return appDir;
	}

	async function startMacFeedServer(
		privateKey: string,
		version: string,
		zipBytes: Buffer,
		seq = 20
	): Promise<{ url: string; close: () => void }> {
		let baseUrl = '';
		const server = http.createServer((req, res) => {
			const manifest: OtaManifest = {
				schema: 1,
				channel: 'stable',
				version,
				seq,
				publishedAt: '2026-12-31T00:00:00Z',
				assets: {
					'darwin-arm64': {
						url: `${baseUrl}/Repose-${version}-macos-arm64.zip`,
						sha256: sha256HexBuffer(zipBytes),
						size: zipBytes.length
					}
				}
			};
			if (req.url === '/manifest.json') {
				res.writeHead(200, { 'Content-Type': 'application/json' });
				res.end(JSON.stringify(manifest));
				return;
			}
			if (req.url === '/manifest.json.sig') {
				res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
				res.end(signManifest(manifest, privateKey));
				return;
			}
			if (req.url === `/Repose-${version}-macos-arm64.zip`) {
				res.writeHead(200, { 'Content-Type': 'application/zip' });
				res.end(zipBytes);
				return;
			}
			res.writeHead(404);
			res.end();
		});
		await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
		const addr = server.address() as { port: number };
		baseUrl = `http://127.0.0.1:${addr.port}`;
		return { url: baseUrl, close: () => server.close() };
	}

	it('disables self-update for mounted DMG /Volumes and Gatekeeper AppTranslocation paths even when signed', () => {
		for (const execPath of [
			'/Volumes/Repose/Repose.app/Contents/MacOS/Repose',
			'/private/var/folders/ab/cd/T/AppTranslocation/1234-5678/d/Repose.app/Contents/MacOS/Repose'
		]) {
			const loc = inspectMacBundleLocation({ probePaths: [execPath] });
			expect(loc?.writable).toBe(false);
			const ownership = detectInstallMode({
				platform: 'darwin',
				execPath,
				isPackaged: true,
				isMacCodeSigned: true,
				caskroomDirs: []
			});
			expect(ownership.managedBy).toBe('dmg');
			expect(ownership.selfUpdatable).toBe(false);
			expect(ownership.macUpdateStrategy).toBeUndefined();
		}
	});

	it('stages, verifies, unstages on channel switch, and applies direct macOS bundle updates on ad-hoc installs', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-mac-direct-'));
		const { publicKey, privateKey } = makeTestKeyPair();
		const zipPayload = Buffer.from('PK\x03\x04verified-macos-direct-zip');
		const feed = await startMacFeedServer(privateKey, '0.1.16', zipPayload, 15);
		const userDataDir = path.join(tmp, 'userData');
		const diagLog = new DiagLogger(path.join(userDataDir, 'logs', 'desktop.log'));

		try {
			const appsDir = path.join(tmp, 'Applications');
			const installedApp = writeFakeMacApp(appsDir, { version: '0.1.15' });
			const commands: Array<{ file: string; args: readonly string[] }> = [];
			const fakeExec: MacExecFileFn = async (file, args) => {
				commands.push({ file, args });
				if (file === '/usr/bin/ditto') {
					const destDir = args[3];
					writeFakeMacApp(destDir, { version: '0.1.16' });
				}
				return { stdout: '', stderr: '' };
			};

			const spawnedCalls: Array<{
				parentPid: number;
				targetAppPath: string;
				stagedAppPath: string;
				stagingRoot: string;
			}> = [];
			let directExitHookCalled = false;

			const updater = new DesktopUpdater({
				currentVersion: '0.1.15',
				userDataDir,
				appRoot: path.join(installedApp, 'Contents', 'Resources', 'app'),
				execPath: path.join(installedApp, 'Contents', 'MacOS', 'Repose'),
				platform: 'darwin',
				arch: 'arm64',
				isPackaged: true,
				isMacCodeSigned: false,
				caskroomDirs: [],
				env: { REPOSE_DESKTOP_UPDATE_URL: feed.url },
				pubKeyPem: publicKey,
				diagLog,
				macExecFile: fakeExec,
				macSwapSpawner: (opts) => {
					spawnedCalls.push(opts);
				},
				runMacDirectSwapAndExit: (spawnSwapper) => {
					directExitHookCalled = true;
					spawnSwapper();
				}
			});

			expect(updater.getInstallOwnership()).toMatchObject({
				managedBy: 'dmg',
				selfUpdatable: true,
				macUpdateStrategy: 'direct'
			});

			const status = await updater.checkForUpdates();
			expect(status.phase).toBe('ready');
			expect(status.latestVersion).toBe('0.1.16');
			expect(commands.map((c) => c.file)).toEqual(['/usr/bin/ditto', '/usr/bin/codesign']);
			expect(commands[1].args.slice(0, 3)).toEqual(['--verify', '--deep', '--strict']);

			const applyRes = updater.applyUpdate();
			expect(applyRes).toEqual({ ok: true });
			expect(directExitHookCalled).toBe(true);
			expect(spawnedCalls).toHaveLength(1);
			const spawnedOpts = spawnedCalls[0];
			expect(spawnedOpts.targetAppPath).toBe(fs.realpathSync(installedApp));
			expect(spawnedOpts.stagedAppPath).toMatch(/ready-0\.1\.16\/Repose\.app$/);
			expect(fs.existsSync(spawnedOpts.stagedAppPath)).toBe(true);

			// Channel change unstages a direct macOS bundle cleanly.
			const switched = updater.setChannel('nightly');
			expect(switched.phase).toBe('idle');
			expect(fs.existsSync(spawnedOpts.stagedAppPath)).toBe(false);
		} finally {
			feed.close();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('rejects bad macOS bundles (wrong bundle ID, version drift, failed codesign) with path-free reason logs', async () => {
		const cases: Array<{
			name: string;
			expectedReason: string;
			makeExec: () => MacExecFileFn;
		}> = [
			{
				name: 'wrong CFBundleIdentifier',
				expectedReason: 'bundle_id_mismatch',
				makeExec: () => async (file, args) => {
					if (file === '/usr/bin/ditto') {
						writeFakeMacApp(args[3], { version: '0.1.16', bundleId: 'com.evil.spoof' });
					}
					return { stdout: '', stderr: '' };
				}
			},
			{
				name: 'version mismatch',
				expectedReason: 'bundle_version_mismatch',
				makeExec: () => async (file, args) => {
					if (file === '/usr/bin/ditto') {
						writeFakeMacApp(args[3], { version: '0.1.12' });
					}
					return { stdout: '', stderr: '' };
				}
			},
			{
				name: 'missing sidecar',
				expectedReason: 'bundle_incomplete',
				makeExec: () => async (file, args) => {
					if (file === '/usr/bin/ditto') {
						writeFakeMacApp(args[3], { version: '0.1.16', omitSidecar: true });
					}
					return { stdout: '', stderr: '' };
				}
			},
			{
				name: 'codesign verify failure',
				expectedReason: 'codesign_verify',
				makeExec: () => async (file, args) => {
					if (file === '/usr/bin/ditto') {
						writeFakeMacApp(args[3], { version: '0.1.16' });
						return { stdout: '', stderr: '' };
					}
					throw new Error('/Users/secret/Repose.app: a sealed resource is missing or invalid');
				}
			}
		];

		for (const tc of cases) {
			const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-mac-bad-'));
			const { publicKey, privateKey } = makeTestKeyPair();
			const zipPayload = Buffer.from(`PK\x03\x04bad-${tc.name}`);
			const feed = await startMacFeedServer(privateKey, '0.1.16', zipPayload, 16);
			const userDataDir = path.join(tmp, 'userData');
			const logPath = path.join(userDataDir, 'logs', 'desktop.log');
			const diagLog = new DiagLogger(logPath);

			try {
				const installedApp = writeFakeMacApp(path.join(tmp, 'Applications'), { version: '0.1.15' });
				const updater = new DesktopUpdater({
					currentVersion: '0.1.15',
					userDataDir,
					appRoot: path.join(installedApp, 'Contents', 'Resources', 'app'),
					execPath: path.join(installedApp, 'Contents', 'MacOS', 'Repose'),
					platform: 'darwin',
					arch: 'arm64',
					isPackaged: true,
					isMacCodeSigned: false,
					caskroomDirs: [],
					env: { REPOSE_DESKTOP_UPDATE_URL: feed.url },
					pubKeyPem: publicKey,
					diagLog,
					macExecFile: tc.makeExec()
				});

				const status = await updater.checkForUpdates();
				expect(status.phase, tc.name).toBe('error');
				expect(status.errorCode, tc.name).toBe('install');
				expect(status.errorStep, tc.name).toBe('extract');
				const logText = fs.readFileSync(logPath, 'utf8');
				expect(logText, tc.name).toContain(`reason=${tc.expectedReason}`);
				expect(logText, tc.name).not.toContain('/Users/secret');
				expect(logText, tc.name).not.toContain(tmp);
			} finally {
				feed.close();
				fs.rmSync(tmp, { recursive: true, force: true });
			}
		}
	});

	it('handles Squirrel update-not-available, handoff timeout, signature classification, and clean quitAndInstall hook', async () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-mac-sq-'));
		const { publicKey, privateKey } = makeTestKeyPair();
		const zipPayload = Buffer.from('PK\x03\x04signed-macos-zip');
		const feed = await startMacFeedServer(privateKey, '0.2.0', zipPayload, 21);

		try {
			// 1. update-not-available settles cleanly instead of hanging forever.
			{
				const userDataDir = path.join(tmp, 'u1');
				const logPath = path.join(userDataDir, 'logs', 'desktop.log');
				const diagLog = new DiagLogger(logPath);
				const removed: string[] = [];
				const listeners = new Map<string, (...args: unknown[]) => void>();
				const fakeSquirrel: MacSquirrelBridge = {
					setFeedURL() {},
					once(event, listener) {
						listeners.set(event, listener as (...args: unknown[]) => void);
					},
					removeListener(event) {
						removed.push(event);
					},
					checkForUpdates() {
						queueMicrotask(() => listeners.get('update-not-available')?.());
					},
					quitAndInstall() {}
				};
				const updater = new DesktopUpdater({
					currentVersion: '0.1.15',
					userDataDir,
					appRoot: '/Applications/Repose.app/Contents/Resources/app',
					execPath: '/Applications/Repose.app/Contents/MacOS/Repose',
					platform: 'darwin',
					arch: 'arm64',
					isPackaged: true,
					isMacCodeSigned: true,
					caskroomDirs: [],
					env: { REPOSE_DESKTOP_UPDATE_URL: feed.url },
					pubKeyPem: publicKey,
					diagLog,
					macAutoUpdater: fakeSquirrel
				});
				const status = await updater.checkForUpdates();
				expect(status.phase).toBe('error');
				expect(status.errorCode).toBe('install');
				expect(status.errorStep).toBe('handoff');
				expect(removed).toContain('update-downloaded');
				expect(removed).toContain('error');
				expect(fs.readFileSync(logPath, 'utf8')).toContain('reason=update_not_available');
			}

			// 2. Squirrel signature failure logs safe path-free reason=code_signature.
			{
				const userDataDir = path.join(tmp, 'u2');
				const logPath = path.join(userDataDir, 'logs', 'desktop.log');
				const diagLog = new DiagLogger(logPath);
				const listeners = new Map<string, (...args: unknown[]) => void>();
				const fakeSquirrel: MacSquirrelBridge = {
					setFeedURL() {},
					once(event, listener) {
						listeners.set(event, listener as (...args: unknown[]) => void);
					},
					checkForUpdates() {
						queueMicrotask(() =>
							listeners.get('error')?.(
								new Error(
									'Code signature at URL file:///Users/alice/Library/Caches/run.repose.desktop.ShipIt/update.x/Repose.app/ did not pass validation: code failed to satisfy specified code requirement(s)'
								)
							)
						);
					},
					quitAndInstall() {}
				};
				const updater = new DesktopUpdater({
					currentVersion: '0.1.15',
					userDataDir,
					appRoot: '/Applications/Repose.app/Contents/Resources/app',
					execPath: '/Applications/Repose.app/Contents/MacOS/Repose',
					platform: 'darwin',
					arch: 'arm64',
					isPackaged: true,
					isMacCodeSigned: true,
					caskroomDirs: [],
					env: { REPOSE_DESKTOP_UPDATE_URL: feed.url },
					pubKeyPem: publicKey,
					diagLog,
					macAutoUpdater: fakeSquirrel
				});
				const status = await updater.checkForUpdates();
				expect(status.phase).toBe('error');
				const logText = fs.readFileSync(logPath, 'utf8');
				expect(logText).toContain('reason=code_signature');
				expect(logText).not.toContain('alice');
			}

			// 3. Squirrel handoff timeout settles cleanly and routes applyUpdate through runMacSquirrelQuitAndInstall.
			{
				const userDataDir = path.join(tmp, 'u3');
				const logPath = path.join(userDataDir, 'logs', 'desktop.log');
				const diagLog = new DiagLogger(logPath);
				const fakeHangingSquirrel: MacSquirrelBridge = {
					setFeedURL() {},
					once() {},
					checkForUpdates() {},
					quitAndInstall() {}
				};
				const updater = new DesktopUpdater({
					currentVersion: '0.1.15',
					userDataDir,
					appRoot: '/Applications/Repose.app/Contents/Resources/app',
					execPath: '/Applications/Repose.app/Contents/MacOS/Repose',
					platform: 'darwin',
					arch: 'arm64',
					isPackaged: true,
					isMacCodeSigned: true,
					caskroomDirs: [],
					env: { REPOSE_DESKTOP_UPDATE_URL: feed.url },
					pubKeyPem: publicKey,
					diagLog,
					macAutoUpdater: fakeHangingSquirrel,
					macSquirrelTimeoutMs: 50
				});
				const status = await updater.checkForUpdates();
				expect(status.phase).toBe('error');
				expect(fs.readFileSync(logPath, 'utf8')).toContain('reason=handoff_timeout');
			}

			// 4. Successful Squirrel handoff sends Content-Length and invokes runMacSquirrelQuitAndInstall.
			{
				const userDataDir = path.join(tmp, 'u4');
				let feedUrl = '';
				let zipContentLength = '';
				let quitHookUsed = false;
				let quitCalled = false;
				const listeners = new Map<string, (...args: unknown[]) => void>();
				const fakeSquirrel: MacSquirrelBridge = {
					setFeedURL({ url }) {
						feedUrl = url;
					},
					once(event, listener) {
						listeners.set(event, listener as (...args: unknown[]) => void);
					},
					checkForUpdates() {
						void fetch(`${feedUrl}?cb=1`)
							.then((r) => r.json() as Promise<{ url: string }>)
							.then(async (f) => {
								const z = await fetch(f.url);
								zipContentLength = z.headers.get('content-length') ?? '';
								await z.arrayBuffer();
								listeners.get('update-downloaded')?.();
							});
					},
					quitAndInstall() {
						quitCalled = true;
					}
				};
				const updater = new DesktopUpdater({
					currentVersion: '0.1.15',
					userDataDir,
					appRoot: '/Applications/Repose.app/Contents/Resources/app',
					execPath: '/Applications/Repose.app/Contents/MacOS/Repose',
					platform: 'darwin',
					arch: 'arm64',
					isPackaged: true,
					isMacCodeSigned: true,
					caskroomDirs: [],
					env: { REPOSE_DESKTOP_UPDATE_URL: feed.url },
					pubKeyPem: publicKey,
					macAutoUpdater: fakeSquirrel,
					runMacSquirrelQuitAndInstall: (fn) => {
						quitHookUsed = true;
						fn();
					}
				});
				const status = await updater.checkForUpdates();
				expect(status.phase).toBe('ready');
				expect(zipContentLength).toBe(String(zipPayload.length));
				expect(updater.applyUpdate()).toEqual({ ok: true });
				expect(quitHookUsed).toBe(true);
				expect(quitCalled).toBe(true);
			}
		} finally {
			feed.close();
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('executes MAC_APP_SWAP_SCRIPT atomically with spaces in paths and cleans staging + backup', () => {
		const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-ota-swap-script-'));
		try {
			const appsDir = path.join(tmp, 'My Apps');
			const stagingRoot = path.join(tmp, 'user data', 'ota', 'staging');
			const targetApp = writeFakeMacApp(appsDir, { version: '0.1.15' });
			const stagedApp = writeFakeMacApp(path.join(stagingRoot, 'ready-0.1.16'), { version: '0.1.16' });

			// Pass an already-exited PID (999999999 is not running) and relaunchMode=none.
			const res = spawnSync(
				'/bin/sh',
				['-c', MAC_APP_SWAP_SCRIPT, 'repose-ota-swap', '999999999', targetApp, stagedApp, stagingRoot, 'none'],
				{ encoding: 'utf8', timeout: 15_000 }
			);
			expect(res.status, res.stderr).toBe(0);
			const pkg = JSON.parse(
				fs.readFileSync(path.join(targetApp, 'Contents', 'Resources', 'app', 'package.json'), 'utf8')
			) as { version: string };
			expect(pkg.version).toBe('0.1.16');
			expect(fs.existsSync(stagingRoot)).toBe(false);
			expect(fs.readdirSync(appsDir)).toEqual(['Repose.app']);
		} finally {
			fs.rmSync(tmp, { recursive: true, force: true });
		}
	});

	it('classifies macOS error reasons and formats self_updatable in diagnostics without leaking paths', () => {
		expect(classifyMacUpdateErrorReason(new Error('Cannot update while running on a read-only volume'))).toBe(
			'read_only_volume'
		);
		expect(classifyMacUpdateErrorReason(new Error('AppTranslocation prevented write'))).toBe(
			'app_translocated'
		);
		const summary = formatDiagnosticInfo({
			appVersion: '0.1.16',
			electronVersion: '35.7.5',
			chromeVersion: '134.0.0',
			nodeVersion: '22.0.0',
			platform: 'darwin',
			arch: 'arm64',
			osRelease: '27.3.0',
			installMode: 'dmg',
			selfUpdatable: true,
			updateChannel: 'stable',
			updatePhase: 'ready'
		});
		expect(summary).toContain('Updater: install=dmg self_updatable=true channel=stable status=ready');
	});
});
