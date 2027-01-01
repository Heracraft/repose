import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import {
	parseMachO,
	verifyMacAppBundle,
	verifyMacAppZip
} from '../../scripts/check-macos-bundle.mjs';
import { parseRpmHeader } from '../../scripts/check-linux-packages.mjs';
import { detectMacBundleCodeSigned, parseMacCodesignInfo } from './ota/macSigning';

const tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
	tempDirs.push(dir);
	return dir;
}

afterEach(() => {
	while (tempDirs.length > 0) {
		const dir = tempDirs.pop();
		if (dir) fs.rmSync(dir, { recursive: true, force: true });
	}
});

/**
 * Builds a minimal valid 64-bit little-endian Mach-O header with the requested
 * CPU arch, LC_RPATH entries, and LC_LOAD_DYLIB entries.
 */
function buildMachO64(opts: {
	arch: 'arm64' | 'x64';
	rpaths?: string[];
	loadDylibs?: string[];
}): Buffer {
	const CPU_TYPE_ARM64 = 0x0100000c;
	const CPU_TYPE_X86_64 = 0x01000007;
	const LC_LOAD_DYLIB = 0x0c;
	const LC_RPATH = 0x8000001c;

	const cmds: Buffer[] = [];
	const align8 = (n: number) => Math.ceil(n / 8) * 8;

	for (const rp of opts.rpaths ?? []) {
		const strBuf = Buffer.from(`${rp}\0`, 'utf8');
		const cmdSize = align8(12 + strBuf.length);
		const buf = Buffer.alloc(cmdSize);
		buf.writeUInt32LE(LC_RPATH, 0);
		buf.writeUInt32LE(cmdSize, 4);
		buf.writeUInt32LE(12, 8);
		strBuf.copy(buf, 12);
		cmds.push(buf);
	}

	for (const dylib of opts.loadDylibs ?? []) {
		const strBuf = Buffer.from(`${dylib}\0`, 'utf8');
		const cmdSize = align8(24 + strBuf.length);
		const buf = Buffer.alloc(cmdSize);
		buf.writeUInt32LE(LC_LOAD_DYLIB, 0);
		buf.writeUInt32LE(cmdSize, 4);
		buf.writeUInt32LE(24, 8);
		strBuf.copy(buf, 24);
		cmds.push(buf);
	}

	const cmdsBuf = Buffer.concat(cmds);
	const header = Buffer.alloc(32);
	header.writeUInt32LE(0xfeedfacf, 0);
	header.writeUInt32LE(opts.arch === 'arm64' ? CPU_TYPE_ARM64 : CPU_TYPE_X86_64, 4);
	header.writeUInt32LE(0, 8);
	header.writeUInt32LE(2, 12); // MH_EXECUTE
	header.writeUInt32LE(cmds.length, 16);
	header.writeUInt32LE(cmdsBuf.length, 20);
	header.writeUInt32LE(0, 24);
	header.writeUInt32LE(0, 28);
	return Buffer.concat([header, cmdsBuf]);
}

/**
 * Builds a minimal valid Repose.app fixture mirroring Electron 35's macOS layout.
 */
function buildMockMacAppBundle(
	parentDir: string,
	opts: { arch?: 'arm64' | 'x64'; version?: string; sidecarArch?: 'arm64' | 'x64' } = {}
): string {
	const arch = opts.arch ?? 'arm64';
	const sidecarArch = opts.sidecarArch ?? arch;
	const version = opts.version ?? '0.1.15';
	const appDir = path.join(parentDir, 'Repose.app');
	const contents = path.join(appDir, 'Contents');

	const writeFile = (rel: string, data: string | Buffer, mode = 0o644) => {
		const full = path.join(contents, rel);
		fs.mkdirSync(path.dirname(full), { recursive: true });
		fs.writeFileSync(full, data);
		fs.chmodSync(full, mode);
	};

	const mainMachO = buildMachO64({
		arch,
		rpaths: ['@executable_path/../Frameworks'],
		loadDylibs: [
			'@rpath/Electron Framework.framework/Electron Framework',
			'/usr/lib/libSystem.B.dylib'
		]
	});
	const helperMachO = buildMachO64({
		arch,
		rpaths: ['@executable_path/../../..'],
		loadDylibs: ['@rpath/Electron Framework.framework/Electron Framework']
	});
	const frameworkMachO = buildMachO64({
		arch,
		loadDylibs: ['/usr/lib/libSystem.B.dylib']
	});
	const sidecarMachO = buildMachO64({
		arch: sidecarArch,
		loadDylibs: ['/usr/lib/libSystem.B.dylib']
	});

	writeFile('MacOS/Repose', mainMachO, 0o755);
	writeFile(
		'Info.plist',
		`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>run.repose.desktop</string>
  <key>CFBundleExecutable</key><string>Repose</string>
  <key>CFBundleShortVersionString</key><string>${version}</string>
  <key>CFBundleVersion</key><string>${version}</string>
</dict></plist>`
	);
	writeFile('Resources/app/package.json', JSON.stringify({ name: 'repose-desktop', version }));
	writeFile('Resources/app/dist/main/index.js', 'module.exports = {};\n');
	writeFile('Resources/app/dist/preload/index.js', 'module.exports = {};\n');
	writeFile('Resources/app/dist/renderer/index.html', '<!doctype html>\n');
	writeFile('Resources/bin/repose-desktopd', sidecarMachO, 0o755);

	for (const fw of ['Electron Framework', 'Mantle', 'ReactiveObjC', 'Squirrel']) {
		const fwBase = path.join(contents, 'Frameworks', `${fw}.framework`);
		fs.mkdirSync(path.join(fwBase, 'Versions/A/Resources'), { recursive: true });
		fs.writeFileSync(path.join(fwBase, 'Versions/A', fw), frameworkMachO);
		fs.chmodSync(path.join(fwBase, 'Versions/A', fw), 0o755);
		fs.symlinkSync('A', path.join(fwBase, 'Versions/Current'));
		fs.symlinkSync(`Versions/Current/${fw}`, path.join(fwBase, fw));
		fs.symlinkSync('Versions/Current/Resources', path.join(fwBase, 'Resources'));
	}

	writeFile(
		'Frameworks/Electron Framework.framework/Versions/A/Helpers/chrome_crashpad_handler',
		frameworkMachO,
		0o755
	);
	fs.symlinkSync(
		'Versions/Current/Helpers',
		path.join(contents, 'Frameworks/Electron Framework.framework/Helpers')
	);
	writeFile(
		'Frameworks/Squirrel.framework/Versions/A/Resources/ShipIt',
		frameworkMachO,
		0o755
	);

	for (const helper of [
		'Electron Helper',
		'Electron Helper (GPU)',
		'Electron Helper (Plugin)',
		'Electron Helper (Renderer)'
	]) {
		writeFile(`Frameworks/${helper}.app/Contents/Info.plist`, '<plist/>');
		writeFile(`Frameworks/${helper}.app/Contents/MacOS/${helper}`, helperMachO, 0o755);
	}

	return appDir;
}

/**
 * Minimal pure-Node stored-mode ZIP writer that writes Unix mode bits (including symlinks)
 * so we can test verifyMacAppZip without shelling out to zip.
 */
function writeStoredZip(
	zipPath: string,
	entries: Array<{ name: string; data: Buffer; unixMode: number }>
): void {
	const localChunks: Buffer[] = [];
	const cdChunks: Buffer[] = [];
	let offset = 0;

	const crcTable = new Uint32Array(256);
	for (let i = 0; i < 256; i += 1) {
		let c = i;
		for (let k = 0; k < 8; k += 1) {
			c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
		}
		crcTable[i] = c >>> 0;
	}
	const crc32 = (buf: Buffer) => {
		let c = 0xffffffff;
		for (let i = 0; i < buf.length; i += 1) {
			c = crcTable[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
		}
		return (c ^ 0xffffffff) >>> 0;
	};

	for (const entry of entries) {
		const nameBuf = Buffer.from(entry.name, 'utf8');
		const crc = crc32(entry.data);
		const local = Buffer.alloc(30);
		local.writeUInt32LE(0x04034b50, 0);
		local.writeUInt16LE(20, 4);
		local.writeUInt16LE(0, 8); // store
		local.writeUInt32LE(crc, 14);
		local.writeUInt32LE(entry.data.length, 18);
		local.writeUInt32LE(entry.data.length, 22);
		local.writeUInt16LE(nameBuf.length, 26);
		localChunks.push(local, nameBuf, entry.data);

		const cd = Buffer.alloc(46);
		cd.writeUInt32LE(0x02014b50, 0);
		cd.writeUInt16LE((3 << 8) | 20, 4); // Unix creator
		cd.writeUInt16LE(20, 6);
		cd.writeUInt16LE(0, 10);
		cd.writeUInt32LE(crc, 16);
		cd.writeUInt32LE(entry.data.length, 20);
		cd.writeUInt32LE(entry.data.length, 24);
		cd.writeUInt16LE(nameBuf.length, 28);
		cd.writeUInt32LE(((entry.unixMode & 0xffff) << 16) >>> 0, 38);
		cd.writeUInt32LE(offset, 42);
		cdChunks.push(cd, nameBuf);

		offset += local.length + nameBuf.length + entry.data.length;
	}

	const cdBuf = Buffer.concat(cdChunks);
	const eocd = Buffer.alloc(22);
	eocd.writeUInt32LE(0x06054b50, 0);
	eocd.writeUInt16LE(entries.length, 8);
	eocd.writeUInt16LE(entries.length, 10);
	eocd.writeUInt32LE(cdBuf.length, 12);
	eocd.writeUInt32LE(offset, 16);

	fs.writeFileSync(zipPath, Buffer.concat([...localChunks, cdBuf, eocd]));
}

function zipAppDirectory(appDir: string, zipPath: string): void {
	const entries: Array<{ name: string; data: Buffer; unixMode: number }> = [];
	const parentDir = path.dirname(appDir);

	const walk = (dir: string) => {
		const relDir = path.relative(parentDir, dir).split(path.sep).join('/');
		entries.push({ name: `${relDir}/`, data: Buffer.alloc(0), unixMode: 0o040755 });
		for (const item of fs.readdirSync(dir, { withFileTypes: true })) {
			const full = path.join(dir, item.name);
			const rel = path.relative(parentDir, full).split(path.sep).join('/');
			if (item.isSymbolicLink()) {
				entries.push({
					name: rel,
					data: Buffer.from(fs.readlinkSync(full), 'utf8'),
					unixMode: 0o120755
				});
			} else if (item.isDirectory()) {
				walk(full);
			} else {
				const st = fs.statSync(full);
				entries.push({
					name: rel,
					data: fs.readFileSync(full),
					unixMode: 0o100000 | (st.mode & 0o777)
				});
			}
		}
	};
	walk(appDir);
	writeStoredZip(zipPath, entries);
}

describe('check-macos-bundle', () => {
	it('parses arm64 and x64 Mach-O headers with LC_RPATH and LC_LOAD_DYLIB', () => {
		const buf = buildMachO64({
			arch: 'arm64',
			rpaths: ['@executable_path/../Frameworks'],
			loadDylibs: ['@rpath/Electron Framework.framework/Electron Framework']
		});
		const parsed = parseMachO(buf);
		expect(parsed).not.toBeNull();
		expect(parsed?.arches).toEqual(['arm64']);
		expect(parsed?.slices[0]?.rpaths).toEqual(['@executable_path/../Frameworks']);
		expect(parsed?.slices[0]?.loadDylibs).toEqual([
			'@rpath/Electron Framework.framework/Electron Framework'
		]);
	});

	it('passes on a complete arm64 Repose.app bundle and matching zip', () => {
		const tmp = makeTempDir('repose-mac-ok-');
		const appDir = buildMockMacAppBundle(tmp, { arch: 'arm64', version: '0.1.15' });
		const res = verifyMacAppBundle(appDir, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(res.ok).toBe(true);
		expect(res.errors).toEqual([]);
		expect(res.checkedMachO).toBeGreaterThanOrEqual(12);
		expect(res.checkedSymlinks).toBeGreaterThanOrEqual(13);

		const zipPath = path.join(tmp, 'Repose-0.1.15-macos-arm64.zip');
		zipAppDirectory(appDir, zipPath);
		const zipRes = verifyMacAppZip(zipPath, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(zipRes.ok).toBe(true);
		expect(zipRes.errors).toEqual([]);
	});

	it('rejects leftover Electron default_app.asar and electron.icns in bundle and zip', () => {
		const tmp = makeTempDir('repose-mac-leftover-');
		const appDir = buildMockMacAppBundle(tmp, { arch: 'arm64', version: '0.1.15' });
		fs.writeFileSync(path.join(appDir, 'Contents/Resources/default_app.asar'), 'leftover');
		fs.writeFileSync(path.join(appDir, 'Contents/Resources/electron.icns'), 'leftover');

		const res = verifyMacAppBundle(appDir, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(res.ok).toBe(false);
		expect(res.errors.join('\n')).toContain('Contents/Resources/default_app.asar');
		expect(res.errors.join('\n')).toContain('Contents/Resources/electron.icns');

		const zipPath = path.join(tmp, 'Repose-0.1.15-macos-arm64.zip');
		zipAppDirectory(appDir, zipPath);
		const zipRes = verifyMacAppZip(zipPath, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(zipRes.ok).toBe(false);
		expect(zipRes.errors.join('\n')).toContain('Repose.app/Contents/Resources/default_app.asar');
		expect(zipRes.errors.join('\n')).toContain('Repose.app/Contents/Resources/electron.icns');
	});

	it('catches missing Electron Framework symlink (the Mac mini DYLD crash)', () => {
		const tmp = makeTempDir('repose-mac-missing-fw-');
		const appDir = buildMockMacAppBundle(tmp, { arch: 'arm64', version: '0.1.15' });
		fs.unlinkSync(
			path.join(appDir, 'Contents/Frameworks/Electron Framework.framework/Electron Framework')
		);
		const res = verifyMacAppBundle(appDir, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(res.ok).toBe(false);
		expect(
			res.errors.some((e: string) =>
				e.includes('Contents/Frameworks/Electron Framework.framework/Electron Framework')
			)
		).toBe(true);
		expect(
			res.errors.some(
				(e: string) =>
					e.includes('Unresolved dylib dependency in Contents/MacOS/Repose') &&
					e.includes('@rpath/Electron Framework.framework/Electron Framework')
			)
		).toBe(true);
	});

	it('catches dangling Versions/Current symlink inside a framework', () => {
		const tmp = makeTempDir('repose-mac-dangling-');
		const appDir = buildMockMacAppBundle(tmp, { arch: 'arm64', version: '0.1.15' });
		const curLink = path.join(
			appDir,
			'Contents/Frameworks/Electron Framework.framework/Versions/Current'
		);
		fs.unlinkSync(curLink);
		fs.symlinkSync('B', curLink);
		const res = verifyMacAppBundle(appDir, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(res.ok).toBe(false);
		expect(res.errors.some((e: string) => e.includes('Versions/Current'))).toBe(true);
	});

	it('catches plain text file masquerading as a framework symlink in a zip', () => {
		const tmp = makeTempDir('repose-mac-zip-nonsymlink-');
		const appDir = buildMockMacAppBundle(tmp, { arch: 'arm64', version: '0.1.15' });
		const fwLink = path.join(
			appDir,
			'Contents/Frameworks/Electron Framework.framework/Electron Framework'
		);
		fs.unlinkSync(fwLink);
		fs.writeFileSync(fwLink, 'Versions/Current/Electron Framework');
		const zipPath = path.join(tmp, 'broken.zip');
		zipAppDirectory(appDir, zipPath);
		const zipRes = verifyMacAppZip(zipPath, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(zipRes.ok).toBe(false);
		expect(
			zipRes.errors.some((e: string) =>
				e.includes('Repose.app/Contents/Frameworks/Electron Framework.framework/Electron Framework')
			)
		).toBe(true);
	});

	it('catches architecture mismatch between Electron and repose-desktopd', () => {
		const tmp = makeTempDir('repose-mac-arch-');
		const appDir = buildMockMacAppBundle(tmp, {
			arch: 'arm64',
			sidecarArch: 'x64',
			version: '0.1.15'
		});
		const res = verifyMacAppBundle(appDir, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(res.ok).toBe(false);
		expect(
			res.errors.some(
				(e: string) =>
					e.includes('Architecture mismatch in Contents/Resources/bin/repose-desktopd') &&
					e.includes('found [x64], expected arm64')
			)
		).toBe(true);
	});

	it('catches missing nested ShipIt executable and Info.plist version drift', () => {
		const tmp = makeTempDir('repose-mac-shipit-');
		const appDir = buildMockMacAppBundle(tmp, { arch: 'arm64', version: '0.1.0' });
		fs.unlinkSync(path.join(appDir, 'Contents/Frameworks/Squirrel.framework/Versions/A/Resources/ShipIt'));
		const res = verifyMacAppBundle(appDir, { expectedArch: 'arm64', expectedVersion: '0.1.15' });
		expect(res.ok).toBe(false);
		expect(res.errors.some((e: string) => e.includes('ShipIt'))).toBe(true);
		expect(res.errors.some((e: string) => e.includes('CFBundleShortVersionString'))).toBe(true);
	});
});

describe('macSigning', () => {
	it('rejects ad-hoc signatures and accepts Developer ID signatures', () => {
		const adhoc = [
			'Executable=/Applications/Repose.app/Contents/MacOS/Repose',
			'Identifier=run.repose.desktop',
			'Format=app bundle with Mach-O thin (arm64)',
			'Signature=adhoc',
			'TeamIdentifier=not set'
		].join('\n');
		expect(parseMacCodesignInfo(adhoc)).toBe(false);

		const devId = [
			'Executable=/Applications/Repose.app/Contents/MacOS/Repose',
			'Identifier=run.repose.desktop',
			'Format=app bundle with Mach-O thin (arm64)',
			'Authority=Developer ID Application: Heracraft Inc. (ABCDE12345)',
			'Authority=Developer ID Certification Authority',
			'Authority=Apple Root CA',
			'TeamIdentifier=ABCDE12345'
		].join('\n');
		expect(parseMacCodesignInfo(devId)).toBe(true);
	});

	it('fails closed on ad-hoc bundles even when _CodeSignature/CodeResources exists', () => {
		const tmp = makeTempDir('repose-codesign-');
		const execPath = path.join(tmp, 'Repose.app/Contents/MacOS/Repose');
		const codeRes = path.join(tmp, 'Repose.app/Contents/_CodeSignature/CodeResources');
		fs.mkdirSync(path.dirname(execPath), { recursive: true });
		fs.mkdirSync(path.dirname(codeRes), { recursive: true });
		fs.writeFileSync(execPath, '');
		fs.writeFileSync(codeRes, '<plist/>');

		expect(
			detectMacBundleCodeSigned({
				platform: 'darwin',
				isPackaged: true,
				execPath,
				env: {},
				runCodesign: () => 'Signature=adhoc\nTeamIdentifier=not set\n'
			})
		).toBe(false);

		expect(
			detectMacBundleCodeSigned({
				platform: 'darwin',
				isPackaged: true,
				execPath,
				env: {},
				runCodesign: () =>
					'Authority=Developer ID Application: Heracraft (ABCDE12345)\nTeamIdentifier=ABCDE12345\n'
			})
		).toBe(true);

		expect(
			detectMacBundleCodeSigned({
				platform: 'darwin',
				isPackaged: true,
				execPath,
				env: { REPOSE_DESKTOP_MAC_SIGNED: '1' }
			})
		).toBe(true);

		expect(
			detectMacBundleCodeSigned({
				platform: 'darwin',
				isPackaged: true,
				execPath,
				env: {},
				runCodesign: () => {
					throw new Error('codesign missing');
				}
			})
		).toBe(false);
	});
});

describe('packaging config regression guards', () => {
	const desktopRoot = path.resolve(__dirname, '../..');

	it('nfpm.yaml uses plain Go ExpandEnv vars and never overrides contents', () => {
		const raw = fs.readFileSync(path.join(desktopRoot, 'packaging/nfpm/nfpm.yaml'), 'utf8');
		expect(raw).not.toMatch(/\$\{[^}]+:-[^}]*\}/);
		const overridesSection = raw.split(/^overrides:/m)[1] ?? '';
		expect(overridesSection).not.toMatch(/^\s+contents:/m);
		expect(raw).toContain('packager: deb');
		expect(raw).toContain('packager: rpm');
	});

	it('build-macos.sh uses ditto, portable BSD sort, and check-macos-bundle.mjs', () => {
		const raw = fs.readFileSync(path.join(desktopRoot, 'scripts/build-macos.sh'), 'utf8');
		expect(raw).toContain('ditto "${src}" "${dst}"');
		expect(raw).toContain('check-macos-bundle.mjs');
		expect(raw).toContain('codesign --verify --deep --strict');
		expect(raw).not.toContain('sort -z');
	});

	it('the disk image picture is the size of the window build-macos.sh lays out, at 1x and 2x', async () => {
		const { DMG_WINDOW, DMG_ICONS } = (await import(
			path.join(desktopRoot, 'scripts/gen-dmg-bg.mjs')
		)) as {
			DMG_WINDOW: { width: number; height: number; iconSize: number };
			DMG_ICONS: Record<'app' | 'applications', { x: number; y: number }>;
		};
		const pngSize = (name: string) => {
			const png = fs.readFileSync(path.join(desktopRoot, 'assets/dmg', name));
			return { width: png.readUInt32BE(16), height: png.readUInt32BE(20) };
		};
		expect(pngSize('dmg-bg.png')).toEqual({ width: DMG_WINDOW.width, height: DMG_WINDOW.height });
		expect(pngSize('dmg-bg@2x.png')).toEqual({
			width: DMG_WINDOW.width * 2,
			height: DMG_WINDOW.height * 2
		});

		const raw = fs.readFileSync(path.join(desktopRoot, 'scripts/build-macos.sh'), 'utf8');
		expect(raw).toContain(`DMG_WINDOW_W=${DMG_WINDOW.width}`);
		expect(raw).toContain(`DMG_WINDOW_H=${DMG_WINDOW.height}`);
		expect(raw).toContain(`set icon size of viewOptions to ${DMG_WINDOW.iconSize}`);
		expect(raw).toContain(
			`set position of item "Repose.app" of container window to {${DMG_ICONS.app.x}, ${DMG_ICONS.app.y}}`
		);
		expect(raw).toContain(
			`set position of item "Applications" of container window to {${DMG_ICONS.applications.x}, ${DMG_ICONS.applications.y}}`
		);
	});

	it('parseRpmHeader rejects non-RPM buffers cleanly', () => {
		expect(() => parseRpmHeader(Buffer.from('not an rpm'))).toThrow();
	});
});
