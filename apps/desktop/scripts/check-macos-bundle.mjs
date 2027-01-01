#!/usr/bin/env node
/**
 * check-macos-bundle.mjs: validates a built Repose.app bundle and/or its OTA
 * .zip archive on macOS or Linux without requiring Apple developer tools.
 *
 * Catches:
 *   - Missing or dangling Electron/Squirrel/Mantle/ReactiveObjC framework symlinks
 *     (the exact DYLD `Library not loaded: @rpath/Electron Framework.framework/Electron Framework` crash)
 *   - Missing helper .app bundles or nested Mach-O executables (chrome_crashpad_handler, ShipIt)
 *   - Unresolved @rpath / @executable_path / @loader_path Mach-O dynamic library dependencies
 *   - CPU architecture mismatches across Repose, Electron Framework, helpers, and repose-desktopd
 *   - Missing renderer/main/preload/package.json files or Info.plist version drift
 *   - Broken or dereferenced symlinks inside Repose-*.zip
 *
 * Usage:
 *   node apps/desktop/scripts/check-macos-bundle.mjs --app <Repose.app> [--zip <Repose.zip>] [--arch arm64|x64] [--version <ver>]
 */
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import zlib from 'node:zlib';

const MH_MAGIC_64 = 0xfeedfacf;
const MH_CIGAM_64 = 0xcffaedfe;
const FAT_MAGIC = 0xcafebabe;
const FAT_CIGAM = 0xbebafeca;
const FAT_MAGIC_64 = 0xcafebabf;
const FAT_CIGAM_64 = 0xbfbafeca;

const CPU_TYPE_X86_64 = 0x01000007;
const CPU_TYPE_ARM64 = 0x0100000c;

const LC_LOAD_DYLIB = 0x0c;
const LC_LOAD_WEAK_DYLIB = 0x80000018;
const LC_RPATH = 0x8000001c;
const LC_REEXPORT_DYLIB = 0x8000001f;
const LC_LOAD_UPWARD_DYLIB = 0x80000023;

const REQUIRED_FRAMEWORKS = [
	'Electron Framework',
	'Mantle',
	'ReactiveObjC',
	'Squirrel'
];

const REQUIRED_HELPERS = [
	'Electron Helper',
	'Electron Helper (GPU)',
	'Electron Helper (Plugin)',
	'Electron Helper (Renderer)'
];

const REQUIRED_NESTED_EXECUTABLES = [
	'Contents/Frameworks/Electron Framework.framework/Versions/Current/Helpers/chrome_crashpad_handler',
	'Contents/Frameworks/Squirrel.framework/Versions/Current/Resources/ShipIt'
];

const REQUIRED_APP_FILES = [
	'Contents/Info.plist',
	'Contents/MacOS/Repose',
	'Contents/Resources/app/package.json',
	'Contents/Resources/app/dist/main/index.js',
	'Contents/Resources/app/dist/preload/index.js',
	'Contents/Resources/app/dist/renderer/index.html',
	'Contents/Resources/bin/repose-desktopd'
];

const FORBIDDEN_APP_FILES = [
	'Contents/Resources/default_app.asar',
	'Contents/Resources/electron.icns'
];

const S_IFMT = 0o170000;
const S_IFLNK = 0o120000;
const S_IFDIR = 0o040000;

function normalizeArch(raw) {
	if (!raw) return '';
	switch (String(raw).toLowerCase()) {
		case 'arm64':
		case 'aarch64':
			return 'arm64';
		case 'x64':
		case 'x86_64':
		case 'amd64':
			return 'x64';
		default:
			throw new Error(`Unsupported macOS architecture "${raw}" (expected arm64 or x64)`);
	}
}

function cpuTypeToArch(cpuType) {
	if (cpuType === CPU_TYPE_ARM64) return 'arm64';
	if (cpuType === CPU_TYPE_X86_64) return 'x64';
	return `0x${(cpuType >>> 0).toString(16)}`;
}

function readCString(buf, start, end) {
	const limit = Math.min(end, buf.length);
	if (start >= limit || start < 0) return '';
	const nul = buf.indexOf(0, start);
	const stop = nul >= 0 && nul < limit ? nul : limit;
	return buf.subarray(start, stop).toString('utf8');
}

function parseSingleMachO64(buf, baseOffset, sliceSize) {
	if (baseOffset + 32 > buf.length || sliceSize < 32) {
		throw new Error('Truncated 64-bit Mach-O header');
	}
	const magicLE = buf.readUInt32LE(baseOffset);
	const isLE = magicLE === MH_MAGIC_64;
	const isBE = magicLE === MH_CIGAM_64;
	if (!isLE && !isBE) {
		throw new Error(`Unsupported Mach-O magic 0x${magicLE.toString(16)}`);
	}
	const readU32 = isLE
		? (off) => buf.readUInt32LE(off)
		: (off) => buf.readUInt32BE(off);

	const cpuType = readU32(baseOffset + 4);
	const fileType = readU32(baseOffset + 12);
	const ncmds = readU32(baseOffset + 16);
	const sizeofcmds = readU32(baseOffset + 20);

	const cmdsEnd = baseOffset + 32 + sizeofcmds;
	if (cmdsEnd > baseOffset + sliceSize || cmdsEnd > buf.length) {
		throw new Error('Mach-O load commands extend past slice bounds');
	}

	const rpaths = [];
	const loadDylibs = [];
	const weakDylibs = [];
	let off = baseOffset + 32;
	for (let i = 0; i < ncmds; i += 1) {
		if (off + 8 > cmdsEnd) {
			throw new Error('Truncated Mach-O load command');
		}
		const cmd = readU32(off);
		const cmdsize = readU32(off + 4);
		if (cmdsize < 8 || off + cmdsize > cmdsEnd) {
			throw new Error(`Invalid Mach-O load command size ${cmdsize}`);
		}
		if (cmd === LC_RPATH && cmdsize >= 12) {
			const strOff = readU32(off + 8);
			const val = readCString(buf, off + strOff, off + cmdsize);
			if (val) rpaths.push(val);
		} else if (
			(cmd === LC_LOAD_DYLIB ||
				cmd === LC_REEXPORT_DYLIB ||
				cmd === LC_LOAD_UPWARD_DYLIB ||
				cmd === LC_LOAD_WEAK_DYLIB) &&
			cmdsize >= 16
		) {
			const strOff = readU32(off + 8);
			const val = readCString(buf, off + strOff, off + cmdsize);
			if (val) {
				if (cmd === LC_LOAD_WEAK_DYLIB) {
					weakDylibs.push(val);
				} else {
					loadDylibs.push(val);
				}
			}
		}
		off += cmdsize;
	}

	return {
		arch: cpuTypeToArch(cpuType),
		cpuType,
		fileType,
		rpaths,
		loadDylibs,
		weakDylibs
	};
}

/**
 * Parses a 64-bit thin or universal (fat) Mach-O binary buffer.
 * Returns null when the buffer is not a Mach-O binary.
 */
export function parseMachO(buf) {
	if (!Buffer.isBuffer(buf) || buf.length < 4) return null;
	const magicLE = buf.readUInt32LE(0);
	if (magicLE === MH_MAGIC_64 || magicLE === MH_CIGAM_64) {
		const slice = parseSingleMachO64(buf, 0, buf.length);
		return {
			fat: false,
			arches: [slice.arch],
			slices: [slice]
		};
	}

	const magicBE = buf.readUInt32BE(0);
	if (magicBE === FAT_MAGIC || magicBE === FAT_MAGIC_64) {
		if (buf.length < 8) throw new Error('Truncated universal Mach-O header');
		const nfat = buf.readUInt32BE(4);
		const is64 = magicBE === FAT_MAGIC_64;
		const entrySize = is64 ? 32 : 20;
		if (8 + nfat * entrySize > buf.length) {
			throw new Error('Truncated universal Mach-O arch table');
		}
		const slices = [];
		for (let i = 0; i < nfat; i += 1) {
			const entryOff = 8 + i * entrySize;
			const offset = is64
				? Number(buf.readBigUInt64BE(entryOff + 8))
				: buf.readUInt32BE(entryOff + 8);
			const size = is64
				? Number(buf.readBigUInt64BE(entryOff + 16))
				: buf.readUInt32BE(entryOff + 16);
			if (offset + size > buf.length) {
				throw new Error('Universal Mach-O slice extends past end of file');
			}
			slices.push(parseSingleMachO64(buf, offset, size));
		}
		return {
			fat: true,
			arches: slices.map((s) => s.arch),
			slices
		};
	}
	if (magicLE === FAT_CIGAM || magicLE === FAT_CIGAM_64) {
		throw new Error('Unsupported little-endian fat Mach-O header');
	}
	return null;
}

function readMachOHeaderFromFile(filePath) {
	// Load commands sit near the start of the Mach-O header (typically < 64 KiB).
	// Read up to 256 KiB for thin binaries; if universal (fat), read the slice headers.
	const fd = fs.openSync(filePath, 'r');
	try {
		const stat = fs.fstatSync(fd);
		const initialLen = Math.min(stat.size, 256 * 1024);
		if (initialLen < 4) return null;
		const head = Buffer.allocUnsafe(initialLen);
		fs.readSync(fd, head, 0, initialLen, 0);
		const magicBE = head.readUInt32BE(0);
		if (magicBE === FAT_MAGIC || magicBE === FAT_MAGIC_64) {
			// Universal binary: read each slice header at its file offset.
			if (initialLen < 8) throw new Error(`Truncated universal Mach-O: ${filePath}`);
			const nfat = head.readUInt32BE(4);
			const is64 = magicBE === FAT_MAGIC_64;
			const entrySize = is64 ? 32 : 20;
			const slices = [];
			for (let i = 0; i < nfat; i += 1) {
				const entryOff = 8 + i * entrySize;
				const offset = is64
					? Number(head.readBigUInt64BE(entryOff + 8))
					: head.readUInt32BE(entryOff + 8);
				const size = is64
					? Number(head.readBigUInt64BE(entryOff + 16))
					: head.readUInt32BE(entryOff + 16);
				const readLen = Math.min(size, 256 * 1024);
				const sliceBuf = Buffer.allocUnsafe(readLen);
				fs.readSync(fd, sliceBuf, 0, readLen, offset);
				slices.push(parseSingleMachO64(sliceBuf, 0, readLen));
			}
			return {
				fat: true,
				arches: slices.map((s) => s.arch),
				slices
			};
		}
		return parseMachO(head);
	} finally {
		fs.closeSync(fd);
	}
}

function isExecutableBitSet(mode) {
	return (mode & 0o111) !== 0;
}

function extractPlistString(plistXml, key) {
	const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
	const re = new RegExp(`<key>${escaped}</key>\\s*<string>([^<]*)</string>`);
	const match = plistXml.match(re);
	return match ? match[1] : null;
}

function isPathInsideRoot(rootReal, candidateReal) {
	return candidateReal === rootReal || candidateReal.startsWith(`${rootReal}${path.sep}`);
}

function walkDir(dir, visitor) {
	const entries = fs.readdirSync(dir, { withFileTypes: true });
	for (const entry of entries) {
		const full = path.join(dir, entry.name);
		visitor(full, entry);
		if (entry.isDirectory()) {
			walkDir(full, visitor);
		}
	}
}

function resolveMachOTokenPath(rawRef, loaderDir, execDir) {
	if (rawRef.startsWith('@loader_path/')) {
		return path.resolve(loaderDir, rawRef.slice('@loader_path/'.length));
	}
	if (rawRef === '@loader_path') {
		return loaderDir;
	}
	if (rawRef.startsWith('@executable_path/')) {
		return path.resolve(execDir, rawRef.slice('@executable_path/'.length));
	}
	if (rawRef === '@executable_path') {
		return execDir;
	}
	return rawRef;
}

function resolveDylibReference(dep, loaderDir, execDir, rpaths) {
	if (dep.startsWith('@rpath/')) {
		const suffix = dep.slice('@rpath/'.length);
		const candidates = [];
		for (const rp of rpaths) {
			const base = resolveMachOTokenPath(rp, loaderDir, execDir);
			candidates.push(path.resolve(base, suffix));
		}
		return candidates;
	}
	if (dep.startsWith('@loader_path/') || dep.startsWith('@executable_path/')) {
		return [resolveMachOTokenPath(dep, loaderDir, execDir)];
	}
	return null;
}

function selectSlice(macho, expectedArch) {
	if (!macho || macho.slices.length === 0) return null;
	if (expectedArch) {
		return macho.slices.find((s) => s.arch === expectedArch) ?? null;
	}
	return macho.slices[0];
}

/**
 * Verifies an assembled Repose.app bundle on disk.
 * Returns { ok: boolean, errors: string[], checkedMachO: number, checkedSymlinks: number }.
 */
export function verifyMacAppBundle(appDir, opts = {}) {
	const errors = [];
	const expectedArch = normalizeArch(opts.expectedArch || '');
	const expectedVersion = opts.expectedVersion ? String(opts.expectedVersion).replace(/^v/, '') : '';

	const absApp = path.resolve(appDir);
	if (!fs.existsSync(absApp) || !fs.statSync(absApp).isDirectory()) {
		return {
			ok: false,
			errors: [`macOS app bundle directory not found: ${absApp}`],
			checkedMachO: 0,
			checkedSymlinks: 0
		};
	}
	const realApp = fs.realpathSync(absApp);

	// 1. Verify required top-level files exist as regular files, and leftover Electron files were stripped.
	for (const rel of REQUIRED_APP_FILES) {
		const full = path.join(absApp, rel);
		try {
			const st = fs.statSync(full);
			if (!st.isFile()) {
				errors.push(`Required file is not a regular file: ${rel}`);
			}
		} catch {
			errors.push(`Missing required bundle file: ${rel}`);
		}
	}
	for (const rel of FORBIDDEN_APP_FILES) {
		if (fs.existsSync(path.join(absApp, rel))) {
			errors.push(`Leftover Electron file must be stripped from bundle: ${rel}`);
		}
	}

	// 2. Validate Info.plist fields.
	const infoPlistPath = path.join(absApp, 'Contents/Info.plist');
	if (fs.existsSync(infoPlistPath)) {
		const plist = fs.readFileSync(infoPlistPath, 'utf8');
		const bundleExec = extractPlistString(plist, 'CFBundleExecutable');
		const bundleId = extractPlistString(plist, 'CFBundleIdentifier');
		const shortVer = extractPlistString(plist, 'CFBundleShortVersionString');
		const bundleVer = extractPlistString(plist, 'CFBundleVersion');
		if (bundleExec !== 'Repose') {
			errors.push(`Contents/Info.plist CFBundleExecutable is "${bundleExec ?? ''}", expected "Repose"`);
		}
		if (bundleId !== 'run.repose.desktop') {
			errors.push(`Contents/Info.plist CFBundleIdentifier is "${bundleId ?? ''}", expected "run.repose.desktop"`);
		}
		if (expectedVersion) {
			if (shortVer !== expectedVersion) {
				errors.push(`Contents/Info.plist CFBundleShortVersionString is "${shortVer ?? ''}", expected "${expectedVersion}"`);
			}
			if (bundleVer !== expectedVersion) {
				errors.push(`Contents/Info.plist CFBundleVersion is "${bundleVer ?? ''}", expected "${expectedVersion}"`);
			}
		}
	}

	// 3. Validate Resources/app/package.json version.
	const appPkgPath = path.join(absApp, 'Contents/Resources/app/package.json');
	if (fs.existsSync(appPkgPath)) {
		try {
			const pkg = JSON.parse(fs.readFileSync(appPkgPath, 'utf8'));
			if (expectedVersion && pkg.version !== expectedVersion) {
				errors.push(`Contents/Resources/app/package.json version is "${pkg.version ?? ''}", expected "${expectedVersion}"`);
			}
		} catch (err) {
			errors.push(`Contents/Resources/app/package.json is invalid JSON: ${err.message}`);
		}
	}

	// 4. Verify every required framework has intact Versions/Current and binary symlinks.
	for (const fwName of REQUIRED_FRAMEWORKS) {
		const fwRel = `Contents/Frameworks/${fwName}.framework`;
		const fwDir = path.join(absApp, fwRel);
		if (!fs.existsSync(fwDir) || !fs.statSync(fwDir).isDirectory()) {
			errors.push(`Missing required framework: ${fwRel}`);
			continue;
		}
		const currentLink = path.join(fwDir, 'Versions/Current');
		try {
			const lst = fs.lstatSync(currentLink);
			if (!lst.isSymbolicLink()) {
				errors.push(`Framework symlink is not a symbolic link: ${fwRel}/Versions/Current`);
			}
			const st = fs.statSync(currentLink);
			if (!st.isDirectory()) {
				errors.push(`Framework Versions/Current does not resolve to a directory: ${fwRel}/Versions/Current`);
			}
		} catch {
			errors.push(`Missing or dangling framework symlink: ${fwRel}/Versions/Current`);
		}

		const topBin = path.join(fwDir, fwName);
		try {
			const lst = fs.lstatSync(topBin);
			if (!lst.isSymbolicLink()) {
				errors.push(`Framework entry must be a symbolic link: ${fwRel}/${fwName}`);
			}
			const st = fs.statSync(topBin);
			if (!st.isFile()) {
				errors.push(`Framework binary symlink does not resolve to a file: ${fwRel}/${fwName}`);
			}
		} catch {
			errors.push(`Missing or dangling framework binary symlink: ${fwRel}/${fwName}`);
		}
	}

	// 5. Verify required helper .app bundles.
	for (const helperName of REQUIRED_HELPERS) {
		const helperExecRel = `Contents/Frameworks/${helperName}.app/Contents/MacOS/${helperName}`;
		const helperPlistRel = `Contents/Frameworks/${helperName}.app/Contents/Info.plist`;
		if (!fs.existsSync(path.join(absApp, helperPlistRel))) {
			errors.push(`Missing helper Info.plist: ${helperPlistRel}`);
		}
		try {
			const st = fs.statSync(path.join(absApp, helperExecRel));
			if (!st.isFile()) {
				errors.push(`Helper executable is not a regular file: ${helperExecRel}`);
			} else if (!isExecutableBitSet(st.mode)) {
				errors.push(`Helper executable is not marked executable: ${helperExecRel}`);
			}
		} catch {
			errors.push(`Missing required helper executable: ${helperExecRel}`);
		}
	}

	// 6. Verify nested framework executables (chrome_crashpad_handler, ShipIt).
	for (const rel of REQUIRED_NESTED_EXECUTABLES) {
		const full = path.join(absApp, rel);
		try {
			const st = fs.statSync(full);
			if (!st.isFile()) {
				errors.push(`Nested executable is not a regular file: ${rel}`);
			} else if (!isExecutableBitSet(st.mode)) {
				errors.push(`Nested executable is not marked executable: ${rel}`);
			}
		} catch {
			errors.push(`Missing required nested framework executable: ${rel}`);
		}
	}

	// 7. Walk every symlink in the bundle to ensure zero dangling or escaping links,
	// and collect all Mach-O binaries for arch + @rpath/@loader_path/@executable_path checks.
	let checkedSymlinks = 0;
	const machoFiles = [];
	const mainExecDir = path.join(absApp, 'Contents/MacOS');

	walkDir(absApp, (full, entry) => {
		const rel = path.relative(absApp, full);
		if (entry.isSymbolicLink()) {
			checkedSymlinks += 1;
			try {
				const resolved = fs.realpathSync(full);
				if (!isPathInsideRoot(realApp, resolved)) {
					errors.push(`Symlink escapes app bundle: ${rel} -> ${fs.readlinkSync(full)}`);
				}
			} catch {
				const target = (() => {
					try {
						return fs.readlinkSync(full);
					} catch {
						return '?';
					}
				})();
				errors.push(`Dangling symlink in bundle: ${rel} -> ${target}`);
			}
			return;
		}
		if (!entry.isFile()) return;

		// Inspect Mach-O headers for binaries in Contents/MacOS, Contents/Resources/bin,
		// and Contents/Frameworks (executables, framework dylibs, .dylib, .so, .node).
		const inBinaryZone =
			rel.startsWith('Contents/MacOS/') ||
			rel.startsWith('Contents/Resources/bin/') ||
			rel.startsWith('Contents/Frameworks/');
		if (!inBinaryZone) return;

		// Skip obvious non-binary assets for speed.
		if (/\.(pak|dat|bin|json|plist|nib|icns|png|svg|txt|js|css|html|lproj)$/i.test(rel) || rel.endsWith('CodeResources') || rel.endsWith('PkgInfo')) {
			return;
		}

		try {
			const macho = readMachOHeaderFromFile(full);
			if (macho) {
				machoFiles.push({ full, rel, macho });
			}
		} catch (err) {
			errors.push(`Corrupt Mach-O binary ${rel}: ${err.message}`);
		}
	});

	// Require main executable and sidecar to be executable Mach-O binaries.
	const requiredMachO = [
		'Contents/MacOS/Repose',
		'Contents/Resources/bin/repose-desktopd',
		...REQUIRED_HELPERS.map((h) => `Contents/Frameworks/${h}.app/Contents/MacOS/${h}`),
		...REQUIRED_NESTED_EXECUTABLES.map((rel) => {
			try {
				return path.relative(realApp, fs.realpathSync(path.join(absApp, rel)));
			} catch {
				return rel;
			}
		})
	];
	const machoByRel = new Map(machoFiles.map((m) => [m.rel, m]));
	for (const rel of requiredMachO) {
		const full = path.join(absApp, rel);
		if (fs.existsSync(full) && !machoByRel.has(rel)) {
			errors.push(`Expected Mach-O binary is not a valid Mach-O file: ${rel}`);
		}
	}

	const mainBinPath = path.join(absApp, 'Contents/MacOS/Repose');
	if (fs.existsSync(mainBinPath)) {
		const st = fs.statSync(mainBinPath);
		if (!isExecutableBitSet(st.mode)) {
			errors.push('Contents/MacOS/Repose is not marked executable');
		}
	}
	const sidecarPath = path.join(absApp, 'Contents/Resources/bin/repose-desktopd');
	if (fs.existsSync(sidecarPath)) {
		const st = fs.statSync(sidecarPath);
		if (!isExecutableBitSet(st.mode)) {
			errors.push('Contents/Resources/bin/repose-desktopd is not marked executable');
		}
	}

	// Collect main executable rpaths so framework dylibs referencing @rpath/ resolve
	// under the host executable's rpath list just as dyld does.
	const mainMachO = machoByRel.get('Contents/MacOS/Repose')?.macho;
	const mainSlice = selectSlice(mainMachO, expectedArch);
	const mainRpaths = mainSlice?.rpaths ?? [];

	for (const { full, rel, macho } of machoFiles) {
		if (expectedArch && !macho.arches.includes(expectedArch)) {
			errors.push(
				`Architecture mismatch in ${rel}: found [${macho.arches.join(', ')}], expected ${expectedArch}`
			);
			continue;
		}
		const slice = selectSlice(macho, expectedArch);
		if (!slice) continue;

		// Determine @executable_path directory: for a helper .app executable, its own
		// Contents/MacOS; otherwise the main app's Contents/MacOS.
		const helperMatch = rel.match(/^(Contents\/Frameworks\/[^/]+\.app\/Contents\/MacOS)\//);
		const execDir = helperMatch ? path.join(absApp, helperMatch[1]) : mainExecDir;
		const loaderDir = path.dirname(full);
		const effectiveRpaths = [...slice.rpaths];
		if (!rel.startsWith('Contents/MacOS/') && !helperMatch) {
			for (const rp of mainRpaths) {
				if (!effectiveRpaths.includes(rp)) effectiveRpaths.push(rp);
			}
		}

		for (const dep of slice.loadDylibs) {
			const candidates = resolveDylibReference(dep, loaderDir, execDir, effectiveRpaths);
			if (!candidates) continue; // System library like /usr/lib/libSystem.B.dylib.
			if (candidates.length === 0) {
				errors.push(`Unresolved dylib dependency in ${rel}: ${dep} (binary has no LC_RPATH)`);
				continue;
			}
			let resolvedTarget = null;
			for (const candidate of candidates) {
				try {
					const st = fs.statSync(candidate);
					if (st.isFile()) {
						resolvedTarget = candidate;
						break;
					}
				} catch {
					// Try next rpath candidate.
				}
			}
			if (!resolvedTarget) {
				const tried = candidates.map((c) => path.relative(absApp, c)).join(', ');
				errors.push(`Unresolved dylib dependency in ${rel}: ${dep} (tried: ${tried})`);
				continue;
			}
			try {
				const targetMachO = readMachOHeaderFromFile(resolvedTarget);
				if (!targetMachO) {
					errors.push(`Resolved dylib for ${rel} (${dep}) is not a Mach-O file: ${path.relative(absApp, resolvedTarget)}`);
				} else if (expectedArch && !targetMachO.arches.includes(expectedArch)) {
					errors.push(
						`Resolved dylib for ${rel} (${dep}) has arch [${targetMachO.arches.join(', ')}], expected ${expectedArch}`
					);
				}
			} catch (err) {
				errors.push(`Failed reading resolved dylib for ${rel} (${dep}): ${err.message}`);
			}
		}
	}

	return {
		ok: errors.length === 0,
		errors,
		checkedMachO: machoFiles.length,
		checkedSymlinks
	};
}

/**
 * Minimal pure-Node ZIP Central Directory reader (supports standard ZIP & ZIP64 EOCD).
 */
function readZipEntries(zipPath) {
	const buf = fs.readFileSync(zipPath);
	const minEocd = 22;
	if (buf.length < minEocd) {
		throw new Error(`Zip file too small: ${zipPath}`);
	}
	const searchStart = Math.max(0, buf.length - 65557);
	let eocdOff = -1;
	for (let i = buf.length - minEocd; i >= searchStart; i -= 1) {
		if (buf.readUInt32LE(i) === 0x06054b50) {
			eocdOff = i;
			break;
		}
	}
	if (eocdOff < 0) {
		throw new Error(`Missing ZIP end-of-central-directory record: ${zipPath}`);
	}

	let cdCount = buf.readUInt16LE(eocdOff + 10);
	let cdSize = buf.readUInt32LE(eocdOff + 12);
	let cdOffset = buf.readUInt32LE(eocdOff + 16);

	if (cdOffset === 0xffffffff || cdSize === 0xffffffff || cdCount === 0xffff) {
		const locOff = eocdOff - 20;
		if (locOff >= 0 && buf.readUInt32LE(locOff) === 0x07064b50) {
			const eocd64Off = Number(buf.readBigUInt64LE(locOff + 8));
			if (eocd64Off >= 0 && eocd64Off + 56 <= buf.length && buf.readUInt32LE(eocd64Off) === 0x06064b50) {
				cdCount = Number(buf.readBigUInt64LE(eocd64Off + 32));
				cdSize = Number(buf.readBigUInt64LE(eocd64Off + 40));
				cdOffset = Number(buf.readBigUInt64LE(eocd64Off + 48));
			}
		}
	}

	const entries = new Map();
	let off = cdOffset;
	const cdEnd = cdOffset + cdSize;
	for (let i = 0; i < cdCount && off < cdEnd; i += 1) {
		if (off + 46 > buf.length || buf.readUInt32LE(off) !== 0x02014b50) {
			throw new Error(`Corrupt ZIP central directory header at offset ${off}`);
		}
		const method = buf.readUInt16LE(off + 10);
		let compSize = buf.readUInt32LE(off + 20);
		let uncompSize = buf.readUInt32LE(off + 24);
		const nameLen = buf.readUInt16LE(off + 28);
		const extraLen = buf.readUInt16LE(off + 30);
		const commentLen = buf.readUInt16LE(off + 32);
		const extAttr = buf.readUInt32LE(off + 38);
		let localHeaderOff = buf.readUInt32LE(off + 42);

		const name = buf.subarray(off + 46, off + 46 + nameLen).toString('utf8');
		const extra = buf.subarray(off + 46 + nameLen, off + 46 + nameLen + extraLen);

		if (uncompSize === 0xffffffff || compSize === 0xffffffff || localHeaderOff === 0xffffffff) {
			let eOff = 0;
			while (eOff + 4 <= extra.length) {
				const tag = extra.readUInt16LE(eOff);
				const sz = extra.readUInt16LE(eOff + 2);
				eOff += 4;
				if (tag === 0x0001) {
					let fOff = eOff;
					if (uncompSize === 0xffffffff && fOff + 8 <= eOff + sz) {
						uncompSize = Number(extra.readBigUInt64LE(fOff));
						fOff += 8;
					}
					if (compSize === 0xffffffff && fOff + 8 <= eOff + sz) {
						compSize = Number(extra.readBigUInt64LE(fOff));
						fOff += 8;
					}
					if (localHeaderOff === 0xffffffff && fOff + 8 <= eOff + sz) {
						localHeaderOff = Number(extra.readBigUInt64LE(fOff));
					}
				}
				eOff += sz;
			}
		}

		const unixMode = (extAttr >>> 16) & 0xffff;
		const fileType = unixMode & S_IFMT;
		const isSymlink = fileType === S_IFLNK;
		const isDir = fileType === S_IFDIR || name.endsWith('/');
		const normalizedName = name.replace(/\/+$/, '');

		const readData = () => {
			if (localHeaderOff + 30 > buf.length || buf.readUInt32LE(localHeaderOff) !== 0x04034b50) {
				throw new Error(`Corrupt ZIP local file header for ${name}`);
			}
			const lNameLen = buf.readUInt16LE(localHeaderOff + 26);
			const lExtraLen = buf.readUInt16LE(localHeaderOff + 28);
			const dataStart = localHeaderOff + 30 + lNameLen + lExtraLen;
			const raw = buf.subarray(dataStart, dataStart + compSize);
			if (method === 0) return Buffer.from(raw);
			if (method === 8) return zlib.inflateRawSync(raw);
			throw new Error(`Unsupported ZIP compression method ${method} for ${name}`);
		};

		entries.set(normalizedName, {
			name: normalizedName,
			rawName: name,
			unixMode,
			isSymlink,
			isDir,
			uncompSize,
			readData
		});

		off += 46 + nameLen + extraLen + commentLen;
	}

	return entries;
}

function resolveZipSymlink(entries, entryName, maxHops = 16) {
	let current = entryName;
	const seen = new Set();
	for (let hop = 0; hop < maxHops; hop += 1) {
		if (seen.has(current)) return { ok: false, reason: `symlink loop at ${current}` };
		seen.add(current);
		const entry = entries.get(current);
		if (!entry) return { ok: false, reason: `missing target ${current}` };
		if (!entry.isSymlink) return { ok: true, target: current, entry };

		const linkText = entry.readData().toString('utf8');
		if (!linkText || linkText.startsWith('/')) {
			return { ok: false, reason: `unsafe symlink target "${linkText}"` };
		}
		const joined = path.posix.normalize(path.posix.join(path.posix.dirname(current), linkText));
		if (joined === '..' || joined.startsWith('../') || !joined.startsWith('Repose.app/')) {
			return { ok: false, reason: `symlink escapes Repose.app: "${linkText}"` };
		}

		// Also expand any intermediate directory symlinks along `joined` (e.g. Versions/Current/...).
		const parts = joined.split('/');
		let prefix = parts[0];
		let expanded = false;
		for (let i = 1; i < parts.length; i += 1) {
			prefix = `${prefix}/${parts[i]}`;
			const mid = entries.get(prefix);
			if (mid && mid.isSymlink && i < parts.length - 1) {
				const midTarget = mid.readData().toString('utf8');
				const rest = parts.slice(i + 1).join('/');
				const next = path.posix.normalize(
					path.posix.join(path.posix.dirname(prefix), midTarget, rest)
				);
				if (next === '..' || next.startsWith('../') || !next.startsWith('Repose.app/')) {
					return { ok: false, reason: `chained symlink escapes Repose.app: ${prefix} -> ${midTarget}` };
				}
				current = next;
				expanded = true;
				break;
			}
		}
		if (!expanded) {
			current = joined;
		}
	}
	return { ok: false, reason: `too many symlink hops from ${entryName}` };
}

/**
 * Verifies a macOS Repose-*.zip OTA archive for intact framework symlinks,
 * required files, and Mach-O CPU architecture.
 */
export function verifyMacAppZip(zipPath, opts = {}) {
	const errors = [];
	const expectedArch = normalizeArch(opts.expectedArch || '');
	const expectedVersion = opts.expectedVersion ? String(opts.expectedVersion).replace(/^v/, '') : '';

	if (!fs.existsSync(zipPath)) {
		return { ok: false, errors: [`macOS zip archive not found: ${zipPath}`], checkedSymlinks: 0 };
	}

	let entries;
	try {
		entries = readZipEntries(zipPath);
	} catch (err) {
		return { ok: false, errors: [err.message], checkedSymlinks: 0 };
	}

	// 1. Required app files inside Repose.app/, and zero leftover Electron files.
	for (const rel of REQUIRED_APP_FILES) {
		const key = `Repose.app/${rel}`;
		const entry = entries.get(key);
		if (!entry || entry.isDir || entry.isSymlink) {
			errors.push(`Zip missing required file: ${key}`);
		}
	}
	for (const rel of FORBIDDEN_APP_FILES) {
		const key = `Repose.app/${rel}`;
		if (entries.has(key)) {
			errors.push(`Zip contains leftover Electron file: ${key}`);
		}
	}

	// 2. Check Info.plist & package.json version inside the zip.
	if (expectedVersion) {
		const infoEntry = entries.get('Repose.app/Contents/Info.plist');
		if (infoEntry && !infoEntry.isDir && !infoEntry.isSymlink) {
			const plist = infoEntry.readData().toString('utf8');
			const shortVer = extractPlistString(plist, 'CFBundleShortVersionString');
			if (shortVer !== expectedVersion) {
				errors.push(`Zip Info.plist CFBundleShortVersionString is "${shortVer ?? ''}", expected "${expectedVersion}"`);
			}
		}
		const pkgEntry = entries.get('Repose.app/Contents/Resources/app/package.json');
		if (pkgEntry && !pkgEntry.isDir && !pkgEntry.isSymlink) {
			try {
				const pkg = JSON.parse(pkgEntry.readData().toString('utf8'));
				if (pkg.version !== expectedVersion) {
					errors.push(`Zip package.json version is "${pkg.version ?? ''}", expected "${expectedVersion}"`);
				}
			} catch (err) {
				errors.push(`Zip package.json is invalid JSON: ${err.message}`);
			}
		}
	}

	// 3. Required framework symlinks MUST be stored as Unix symlinks and resolve to real files/dirs.
	for (const fwName of REQUIRED_FRAMEWORKS) {
		const fwPrefix = `Repose.app/Contents/Frameworks/${fwName}.framework`;
		const currentKey = `${fwPrefix}/Versions/Current`;
		const currentEntry = entries.get(currentKey);
		if (!currentEntry || !currentEntry.isSymlink) {
			errors.push(`Zip missing framework symlink (or not stored as symlink): ${currentKey}`);
		} else {
			const resolved = resolveZipSymlink(entries, currentKey);
			if (!resolved.ok || !resolved.entry.isDir) {
				errors.push(`Zip framework symlink broken: ${currentKey} (${resolved.reason ?? 'not a directory'})`);
			}
		}

		const topBinKey = `${fwPrefix}/${fwName}`;
		const topBinEntry = entries.get(topBinKey);
		if (!topBinEntry || !topBinEntry.isSymlink) {
			errors.push(`Zip missing framework binary symlink (or not stored as symlink): ${topBinKey}`);
		} else {
			const resolved = resolveZipSymlink(entries, topBinKey);
			if (!resolved.ok || resolved.entry.isDir) {
				errors.push(`Zip framework binary symlink broken: ${topBinKey} (${resolved.reason ?? 'not a file'})`);
			}
		}
	}

	// 4. Required helper apps inside the zip.
	for (const helperName of REQUIRED_HELPERS) {
		const helperExecKey = `Repose.app/Contents/Frameworks/${helperName}.app/Contents/MacOS/${helperName}`;
		const helperEntry = entries.get(helperExecKey);
		if (!helperEntry || helperEntry.isDir || helperEntry.isSymlink) {
			errors.push(`Zip missing helper executable: ${helperExecKey}`);
		}
	}

	// 5. Verify every symlink stored in the zip resolves cleanly inside Repose.app/.
	let checkedSymlinks = 0;
	for (const [name, entry] of entries.entries()) {
		if (!entry.isSymlink) continue;
		checkedSymlinks += 1;
		const resolved = resolveZipSymlink(entries, name);
		if (!resolved.ok) {
			errors.push(`Zip contains broken symlink: ${name} (${resolved.reason})`);
		}
	}

	// 6. Verify Mach-O architecture of Repose binary and repose-desktopd inside the zip.
	for (const key of ['Repose.app/Contents/MacOS/Repose', 'Repose.app/Contents/Resources/bin/repose-desktopd']) {
		const entry = entries.get(key);
		if (!entry || entry.isDir || entry.isSymlink) continue;
		try {
			const data = entry.readData();
			const macho = parseMachO(data);
			if (!macho) {
				errors.push(`Zip entry is not a valid Mach-O binary: ${key}`);
			} else if (expectedArch && !macho.arches.includes(expectedArch)) {
				errors.push(`Zip binary ${key} has arch [${macho.arches.join(', ')}], expected ${expectedArch}`);
			}
		} catch (err) {
			errors.push(`Failed inspecting zip binary ${key}: ${err.message}`);
		}
	}

	return {
		ok: errors.length === 0,
		errors,
		checkedSymlinks
	};
}

function parseCliArgs(argv) {
	const out = { app: '', zip: '', arch: '', version: '' };
	for (let i = 0; i < argv.length; i += 1) {
		const arg = argv[i];
		if ((arg === '--app' || arg === '--zip' || arg === '--arch' || arg === '--version') && i + 1 < argv.length) {
			out[arg.slice(2)] = argv[i + 1];
			i += 1;
		} else {
			throw new Error(`Unknown or incomplete argument: ${arg}`);
		}
	}
	return out;
}

function main() {
	const args = parseCliArgs(process.argv.slice(2));
	if (!args.app && !args.zip) {
		throw new Error('Usage: check-macos-bundle.mjs --app <Repose.app> [--zip <Repose.zip>] [--arch arm64|x64] [--version <ver>]');
	}
	const allErrors = [];
	if (args.app) {
		const res = verifyMacAppBundle(args.app, {
			expectedArch: args.arch,
			expectedVersion: args.version
		});
		if (!res.ok) {
			allErrors.push(...res.errors);
		} else {
			process.stdout.write(
				`check-macos-bundle: OK ${args.app} (${res.checkedMachO} Mach-O binaries, ${res.checkedSymlinks} symlinks verified)\n`
			);
		}
	}
	if (args.zip) {
		const res = verifyMacAppZip(args.zip, {
			expectedArch: args.arch,
			expectedVersion: args.version
		});
		if (!res.ok) {
			allErrors.push(...res.errors);
		} else {
			process.stdout.write(
				`check-macos-bundle: OK ${args.zip} (${res.checkedSymlinks} zip symlinks verified)\n`
			);
		}
	}
	if (allErrors.length > 0) {
		process.stderr.write(`check-macos-bundle: FAILED (${allErrors.length} issue(s)):\n`);
		for (const err of allErrors) {
			process.stderr.write(`  - ${err}\n`);
		}
		process.exit(1);
	}
}

const isMain =
	process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href;
if (isMain) {
	try {
		main();
	} catch (err) {
		process.stderr.write(`check-macos-bundle: ${err instanceof Error ? err.message : String(err)}\n`);
		process.exit(1);
	}
}
