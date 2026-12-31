#!/usr/bin/env node
/**
 * check-linux-packages.mjs: validates built Linux .deb and .rpm packages without
 * requiring rpm CLI tools (parses RPM v3/v4 headers directly in Node.js).
 *
 * Catches empty/corrupt packages (e.g. nfpm overrides.contents wiping out
 * top-level contents), bad version expansion (0.0.0~rc0), missing Electron/sidecar
 * runtime binaries, and stray .asar entries (DECISIONS I-2772).
 *
 * Usage:
 *   node apps/desktop/scripts/check-linux-packages.mjs [--deb <file.deb>] [--rpm <file.rpm>] [--version <ver>] [--deb-arch amd64|arm64] [--rpm-arch x86_64|aarch64]
 */
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const RPM_LEAD_LEN = 96;
const RPM_HEADER_MAGIC = 0x8eade801;
const RPM_TYPE_INT32 = 4;
const RPM_TYPE_STRING = 6;
const RPM_TYPE_STRING_ARRAY = 8;
const RPM_TYPE_I18NSTRING = 9;

const RPMTAG_NAME = 1000;
const RPMTAG_VERSION = 1001;
const RPMTAG_ARCH = 1022;
const RPMTAG_DIRINDEXES = 1116;
const RPMTAG_BASENAMES = 1117;
const RPMTAG_DIRNAMES = 1118;

const COMMON_REQUIRED_PATHS = [
	'/opt/repose-desktop/repose-desktop',
	'/opt/repose-desktop/repose-desktop-bin',
	'/opt/repose-desktop/libffmpeg.so',
	'/opt/repose-desktop/icudtl.dat',
	'/opt/repose-desktop/resources.pak',
	'/opt/repose-desktop/resources/app/package.json',
	'/opt/repose-desktop/resources/app/dist/main/index.js',
	'/opt/repose-desktop/resources/app/dist/preload/index.js',
	'/opt/repose-desktop/resources/app/dist/renderer/index.html',
	'/opt/repose-desktop/resources/bin/repose-desktopd',
	'/opt/repose-desktop/install-meta.json',
	'/opt/repose-desktop/resources/install-meta.json',
	'/usr/bin/repose-desktop',
	'/usr/share/applications/repose-desktop.desktop',
	'/usr/share/icons/hicolor/scalable/apps/repose-desktop.svg'
];

const DEB_ONLY_REQUIRED_PATHS = ['/etc/apparmor.d/repose-desktop'];

function readCString(buf, start) {
	const nul = buf.indexOf(0, start);
	const end = nul >= 0 ? nul : buf.length;
	return buf.subarray(start, end).toString('utf8');
}

function readHeaderSection(buf, offset) {
	if (offset + 16 > buf.length) {
		throw new Error(`Truncated RPM header at offset ${offset}`);
	}
	const magic = buf.readUInt32BE(offset);
	if (magic !== RPM_HEADER_MAGIC) {
		throw new Error(`Invalid RPM header magic 0x${magic.toString(16)} at offset ${offset}`);
	}
	const numEntries = buf.readUInt32BE(offset + 8);
	const dataSize = buf.readUInt32BE(offset + 12);
	const indexStart = offset + 16;
	const storeStart = indexStart + numEntries * 16;
	const sectionEnd = storeStart + dataSize;
	if (sectionEnd > buf.length) {
		throw new Error('RPM header section extends past end of buffer');
	}

	const tags = new Map();
	for (let i = 0; i < numEntries; i += 1) {
		const eOff = indexStart + i * 16;
		const tag = buf.readUInt32BE(eOff);
		const type = buf.readUInt32BE(eOff + 4);
		const relOffset = buf.readUInt32BE(eOff + 8);
		const count = buf.readUInt32BE(eOff + 12);
		const absOffset = storeStart + relOffset;

		if (type === RPM_TYPE_STRING || type === RPM_TYPE_I18NSTRING) {
			tags.set(tag, readCString(buf, absOffset));
		} else if (type === RPM_TYPE_STRING_ARRAY) {
			const values = [];
			let cursor = absOffset;
			for (let j = 0; j < count && cursor < sectionEnd; j += 1) {
				const nul = buf.indexOf(0, cursor);
				const stop = nul >= 0 && nul < sectionEnd ? nul : sectionEnd;
				values.push(buf.subarray(cursor, stop).toString('utf8'));
				cursor = stop + 1;
			}
			tags.set(tag, values);
		} else if (type === RPM_TYPE_INT32) {
			const values = [];
			for (let j = 0; j < count; j += 1) {
				values.push(buf.readUInt32BE(absOffset + j * 4));
			}
			tags.set(tag, values);
		}
	}

	return { tags, endOffset: sectionEnd };
}

/**
 * Parses an RPM package's metadata and file list directly from its binary header.
 */
export function parseRpmHeader(buf) {
	if (!Buffer.isBuffer(buf) || buf.length < RPM_LEAD_LEN + 16) {
		throw new Error('RPM file is too small to contain lead and header');
	}
	// RPM lead magic: 0xed 0xab 0xee 0xdb
	if (buf.readUInt32BE(0) !== 0xedabeedb) {
		throw new Error('File does not start with RPM lead magic');
	}

	// Signature header starts right after the 96-byte lead and is 8-byte aligned.
	const sig = readHeaderSection(buf, RPM_LEAD_LEN);
	const mainOffset = Math.ceil(sig.endOffset / 8) * 8;
	const main = readHeaderSection(buf, mainOffset);

	const name = String(main.tags.get(RPMTAG_NAME) ?? '');
	const version = String(main.tags.get(RPMTAG_VERSION) ?? '');
	const arch = String(main.tags.get(RPMTAG_ARCH) ?? '');
	const dirIndexes = main.tags.get(RPMTAG_DIRINDEXES) ?? [];
	const baseNames = main.tags.get(RPMTAG_BASENAMES) ?? [];
	const dirNames = main.tags.get(RPMTAG_DIRNAMES) ?? [];

	const files = [];
	const count = Math.min(dirIndexes.length, baseNames.length);
	for (let i = 0; i < count; i += 1) {
		const dir = dirNames[dirIndexes[i]] ?? '';
		files.push(`${dir}${baseNames[i]}`);
	}

	return { name, version, arch, files };
}

function normalizeDebListingPath(rawPath) {
	const cleaned = rawPath.replace(/^\.\//, '/').replace(/\/+$/, '');
	return cleaned.startsWith('/') ? cleaned : `/${cleaned}`;
}

function parseDebContentsListing(stdout) {
	const paths = [];
	for (const line of stdout.split('\n')) {
		const trimmed = line.trim();
		if (!trimmed) continue;
		// dpkg-deb -c lines look like:
		//   -rwxr-xr-x root/root 12345 2026-12-29 12:00 ./opt/repose-desktop/repose-desktop
		//   lrwxrwxrwx root/root     0 2026-12-29 12:00 ./usr/bin/repose-desktop -> /opt/repose-desktop/repose-desktop
		const parts = trimmed.split(/\s+/);
		if (parts.length < 6) continue;
		const rawPath = parts[5];
		paths.push(normalizeDebListingPath(rawPath));
	}
	return paths;
}

function checkRequiredPathsAndAsar(label, paths, requiredPaths) {
	const errors = [];
	const pathSet = new Set(paths);
	for (const req of requiredPaths) {
		if (!pathSet.has(req)) {
			errors.push(`${label} is missing required path: ${req}`);
		}
	}
	for (const p of paths) {
		if (/\.asar/i.test(p)) {
			errors.push(`${label} holds a forbidden ".asar" path: ${p}`);
		}
	}
	return errors;
}

/**
 * Validates a built .deb package via dpkg-deb.
 */
export function verifyLinuxDeb(debPath, opts = {}) {
	const errors = [];
	const expectedVersion = opts.expectedVersion ? String(opts.expectedVersion).replace(/^v/, '') : '';
	const expectedArch = opts.expectedArch || '';

	if (!fs.existsSync(debPath)) {
		return { ok: false, errors: [`.deb package not found: ${debPath}`], fileCount: 0 };
	}

	const pkgName = execFileSync('dpkg-deb', ['-f', debPath, 'Package'], { encoding: 'utf8' }).trim();
	const pkgVersion = execFileSync('dpkg-deb', ['-f', debPath, 'Version'], { encoding: 'utf8' }).trim();
	const pkgArch = execFileSync('dpkg-deb', ['-f', debPath, 'Architecture'], { encoding: 'utf8' }).trim();

	if (pkgName !== 'repose-desktop') {
		errors.push(`.deb Package is "${pkgName}", expected "repose-desktop"`);
	}
	if (!pkgVersion || pkgVersion.startsWith('0.0.0')) {
		errors.push(`.deb Version is invalid ("${pkgVersion}")`);
	} else if (expectedVersion) {
		// Debian version may include "-1" release suffix and replaces "-" prerelease with "~" in some builds.
		const baseVer = pkgVersion.replace(/-[^-]+$/, '');
		const debExpected = expectedVersion.replace(/-/g, '~');
		if (baseVer !== expectedVersion && baseVer !== debExpected) {
			errors.push(`.deb Version is "${pkgVersion}", expected version "${expectedVersion}"`);
		}
	}
	if (expectedArch && pkgArch !== expectedArch) {
		errors.push(`.deb Architecture is "${pkgArch}", expected "${expectedArch}"`);
	}

	const listing = execFileSync('dpkg-deb', ['-c', debPath], { encoding: 'utf8' });
	const paths = parseDebContentsListing(listing);
	errors.push(
		...checkRequiredPathsAndAsar('.deb', paths, [
			...COMMON_REQUIRED_PATHS,
			...DEB_ONLY_REQUIRED_PATHS
		])
	);

	return { ok: errors.length === 0, errors, fileCount: paths.length, version: pkgVersion, arch: pkgArch };
}

/**
 * Validates a built .rpm package by parsing its binary RPM header directly.
 */
export function verifyLinuxRpm(rpmPath, opts = {}) {
	const errors = [];
	const expectedVersion = opts.expectedVersion ? String(opts.expectedVersion).replace(/^v/, '') : '';
	const expectedArch = opts.expectedArch || '';

	if (!fs.existsSync(rpmPath)) {
		return { ok: false, errors: [`.rpm package not found: ${rpmPath}`], fileCount: 0 };
	}

	let parsed;
	try {
		parsed = parseRpmHeader(fs.readFileSync(rpmPath));
	} catch (err) {
		return { ok: false, errors: [`.rpm header parse failed: ${err.message}`], fileCount: 0 };
	}

	if (parsed.name !== 'repose-desktop') {
		errors.push(`.rpm Name is "${parsed.name}", expected "repose-desktop"`);
	}
	if (!parsed.version || parsed.version.startsWith('0.0.0')) {
		errors.push(`.rpm Version is invalid ("${parsed.version}")`);
	} else if (expectedVersion) {
		// RPM strips/replaces '-' in prerelease versions (e.g. nfpm maps '-' to '~').
		const rpmExpected = expectedVersion.replace(/-/g, '~');
		if (parsed.version !== expectedVersion && parsed.version !== rpmExpected) {
			errors.push(`.rpm Version is "${parsed.version}", expected "${expectedVersion}"`);
		}
	}
	if (expectedArch && parsed.arch !== expectedArch) {
		errors.push(`.rpm Arch is "${parsed.arch}", expected "${expectedArch}"`);
	}

	errors.push(...checkRequiredPathsAndAsar('.rpm', parsed.files, COMMON_REQUIRED_PATHS));

	return {
		ok: errors.length === 0,
		errors,
		fileCount: parsed.files.length,
		version: parsed.version,
		arch: parsed.arch
	};
}

function parseCliArgs(argv) {
	const out = { deb: '', rpm: '', version: '', debArch: '', rpmArch: '' };
	for (let i = 0; i < argv.length; i += 1) {
		const arg = argv[i];
		const next = argv[i + 1];
		if (arg === '--deb' && next) {
			out.deb = next;
			i += 1;
		} else if (arg === '--rpm' && next) {
			out.rpm = next;
			i += 1;
		} else if (arg === '--version' && next) {
			out.version = next;
			i += 1;
		} else if (arg === '--deb-arch' && next) {
			out.debArch = next;
			i += 1;
		} else if (arg === '--rpm-arch' && next) {
			out.rpmArch = next;
			i += 1;
		} else {
			throw new Error(`Unknown or incomplete argument: ${arg}`);
		}
	}
	return out;
}

function main() {
	const args = parseCliArgs(process.argv.slice(2));
	if (!args.deb && !args.rpm) {
		throw new Error(
			'Usage: check-linux-packages.mjs [--deb <file.deb>] [--rpm <file.rpm>] [--version <ver>] [--deb-arch <arch>] [--rpm-arch <arch>]'
		);
	}
	const allErrors = [];
	if (args.deb) {
		const res = verifyLinuxDeb(args.deb, {
			expectedVersion: args.version,
			expectedArch: args.debArch
		});
		if (!res.ok) {
			allErrors.push(...res.errors);
		} else {
			process.stdout.write(
				`check-linux-packages: OK ${args.deb} (version ${res.version}, arch ${res.arch}, ${res.fileCount} entries)\n`
			);
		}
	}
	if (args.rpm) {
		const res = verifyLinuxRpm(args.rpm, {
			expectedVersion: args.version,
			expectedArch: args.rpmArch
		});
		if (!res.ok) {
			allErrors.push(...res.errors);
		} else {
			process.stdout.write(
				`check-linux-packages: OK ${args.rpm} (version ${res.version}, arch ${res.arch}, ${res.fileCount} entries)\n`
			);
		}
	}
	if (allErrors.length > 0) {
		process.stderr.write(`check-linux-packages: FAILED (${allErrors.length} issue(s)):\n`);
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
		process.stderr.write(`check-linux-packages: ${err instanceof Error ? err.message : String(err)}\n`);
		process.exit(1);
	}
}
