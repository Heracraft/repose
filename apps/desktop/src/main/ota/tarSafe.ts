import path from 'node:path';
import zlib from 'node:zlib';
import { fs } from './originalFs';

export interface SafeExtractOptions {
	maxTotalBytes?: number;
	maxEntries?: number;
	/** Strip a single common top-level wrapper folder (e.g. `repose-desktop/`). */
	stripCommonTopDir?: boolean;
}

const DEFAULT_MAX_TOTAL_BYTES = 512 * 1024 * 1024; // 512 MiB
const DEFAULT_MAX_ENTRIES = 20_000;

interface TarEntry {
	name: string;
	type: 'file' | 'dir' | 'symlink';
	mode: number;
	data?: Buffer;
	linkname?: string;
}

function readCString(buf: Buffer, start: number, length: number): string {
	const slice = buf.subarray(start, start + length);
	const nul = slice.indexOf(0);
	return (nul >= 0 ? slice.subarray(0, nul) : slice).toString('utf8');
}

function parseOctal(buf: Buffer, start: number, length: number): number {
	const raw = readCString(buf, start, length).trim();
	if (!raw) return 0;
	const parsed = parseInt(raw, 8);
	return Number.isFinite(parsed) && parsed >= 0 ? parsed : 0;
}

function parsePaxRecords(data: Buffer): Record<string, string> {
	const out: Record<string, string> = {};
	const text = data.toString('utf8');
	let pos = 0;
	while (pos < text.length) {
		const space = text.indexOf(' ', pos);
		if (space === -1) break;
		const len = parseInt(text.slice(pos, space), 10);
		if (!Number.isInteger(len) || len <= 0) break;
		const record = text.slice(space + 1, pos + len).replace(/\n$/, '');
		const eq = record.indexOf('=');
		if (eq > 0) {
			out[record.slice(0, eq)] = record.slice(eq + 1);
		}
		pos += len;
	}
	return out;
}

function normalizeAndValidateEntryPath(rawPath: string): string {
	if (rawPath.includes('\0')) {
		throw new Error('Tar entry contains NUL byte');
	}
	const posix = rawPath.replace(/\\/g, '/');
	if (posix.startsWith('/')) {
		throw new Error(`Tar entry has absolute path: ${rawPath}`);
	}
	const parts = posix.split('/').filter((seg) => seg.length > 0 && seg !== '.');
	for (const seg of parts) {
		if (seg === '..') {
			throw new Error(`Tar entry contains path traversal: ${rawPath}`);
		}
	}
	return parts.join('/');
}

function parseTarBuffer(tarBuf: Buffer, opts: SafeExtractOptions): TarEntry[] {
	const maxTotalBytes = opts.maxTotalBytes ?? DEFAULT_MAX_TOTAL_BYTES;
	const maxEntries = opts.maxEntries ?? DEFAULT_MAX_ENTRIES;
	const entries: TarEntry[] = [];
	let totalBytes = 0;
	let offset = 0;
	let nextLongName: string | null = null;
	let nextLongLink: string | null = null;
	let nextPax: Record<string, string> | null = null;

	while (offset + 512 <= tarBuf.length) {
		const header = tarBuf.subarray(offset, offset + 512);
		offset += 512;

		// Two consecutive zero blocks mark end-of-archive.
		let allZero = true;
		for (let i = 0; i < 512; i += 1) {
			if (header[i] !== 0) {
				allZero = false;
				break;
			}
		}
		if (allZero) break;

		const rawName = readCString(header, 0, 100);
		const mode = parseOctal(header, 100, 8);
		const size = parseOctal(header, 124, 12);
		const typeFlag = String.fromCharCode(header[156]);
		const rawLink = readCString(header, 157, 100);
		const prefix = readCString(header, 345, 155);

		const dataBlocks = Math.ceil(size / 512) * 512;
		if (offset + size > tarBuf.length) {
			throw new Error('Truncated tar archive');
		}
		const payload = tarBuf.subarray(offset, offset + size);
		offset += dataBlocks;

		if (typeFlag === 'L') {
			nextLongName = readCString(payload, 0, payload.length);
			continue;
		}
		if (typeFlag === 'K') {
			nextLongLink = readCString(payload, 0, payload.length);
			continue;
		}
		if (typeFlag === 'x') {
			nextPax = parsePaxRecords(payload);
			continue;
		}
		if (typeFlag === 'g') {
			// Global PAX metadata; skip safely.
			continue;
		}

		const fullName =
			nextPax?.path ??
			nextLongName ??
			(prefix ? `${prefix}/${rawName}` : rawName);
		const fullLink = nextPax?.linkpath ?? nextLongLink ?? rawLink;
		nextLongName = null;
		nextLongLink = null;
		nextPax = null;

		const normalized = normalizeAndValidateEntryPath(fullName);
		if (!normalized) continue;

		entries.push((() => {
			if (entries.length >= maxEntries) {
				throw new Error(`Tar archive exceeds max entry limit (${maxEntries})`);
			}
			if (typeFlag === '5') {
				return { name: normalized, type: 'dir', mode: mode || 0o755 };
			}
			if (typeFlag === '0' || typeFlag === '\0') {
				totalBytes += size;
				if (totalBytes > maxTotalBytes) {
					throw new Error(`Tar archive exceeds max extracted bytes (${maxTotalBytes})`);
				}
				return {
					name: normalized,
					type: 'file',
					mode: mode || 0o644,
					data: Buffer.from(payload)
				};
			}
			if (typeFlag === '2') {
				return {
					name: normalized,
					type: 'symlink',
					mode: mode || 0o777,
					linkname: fullLink
				};
			}
			throw new Error(`Unsupported or unsafe tar entry type '${typeFlag}' for ${normalized}`);
		})());
	}

	return entries;
}

/**
 * Safely extracts a `.tar.gz` archive into `destDir`.
 * Rejects path traversal (`..`), absolute paths, hardlinks/device nodes,
 * symlinks escaping `destDir`, and archive size bombs.
 */
export function extractTarGzSafely(
	archivePath: string,
	destDir: string,
	opts: SafeExtractOptions = {}
): void {
	const maxTotalBytes = opts.maxTotalBytes ?? DEFAULT_MAX_TOTAL_BYTES;
	const compressed = fs.readFileSync(archivePath);
	const tarBuf = zlib.gunzipSync(compressed, { maxOutputLength: maxTotalBytes + 16 * 1024 * 1024 });
	const entries = parseTarBuffer(tarBuf, opts);

	let commonPrefix = '';
	if (opts.stripCommonTopDir && entries.length > 0) {
		const firstTop = entries[0].name.split('/')[0];
		if (
			firstTop &&
			entries.every((e) => e.name === firstTop || e.name.startsWith(`${firstTop}/`))
		) {
			commonPrefix = `${firstTop}/`;
		}
	}

	const resolvedDest = path.resolve(destDir);
	fs.mkdirSync(resolvedDest, { recursive: true });
	const realDest = fs.realpathSync(resolvedDest);

	const assertInsideRoot = (root: string, candidate: string, label: string): string => {
		const resolved = path.resolve(candidate);
		if (resolved !== root && !resolved.startsWith(`${root}${path.sep}`)) {
			throw new Error(`Tar entry escapes extraction root: ${label}`);
		}
		return resolved;
	};
	const assertInsideDest = (candidate: string, label: string): string =>
		assertInsideRoot(resolvedDest, candidate, label);

	const strippedEntries = entries
		.map((e) => {
			if (!commonPrefix) return e;
			if (`${e.name}/` === commonPrefix) return null;
			return { ...e, name: e.name.slice(commonPrefix.length) };
		})
		.filter((e): e is TarEntry => Boolean(e && e.name.length > 0));

	// First pass: validate every target path & symlink target before writing anything.
	for (const e of strippedEntries) {
		const target = assertInsideDest(path.join(resolvedDest, e.name), e.name);
		if (e.type === 'symlink') {
			const linkTarget = e.linkname ?? '';
			if (!linkTarget || linkTarget.includes('\0') || path.isAbsolute(linkTarget)) {
				throw new Error(`Unsafe symlink target in tar archive: ${e.name} -> ${linkTarget}`);
			}
			const resolvedLink = path.resolve(path.dirname(target), linkTarget);
			assertInsideDest(resolvedLink, `${e.name} -> ${linkTarget}`);
		}
	}

	// Second pass: create directories and files, then symlinks.
	for (const e of strippedEntries) {
		const target = path.join(resolvedDest, e.name);
		if (e.type === 'dir') {
			fs.mkdirSync(target, { recursive: true });
		} else if (e.type === 'file') {
			fs.mkdirSync(path.dirname(target), { recursive: true });
			fs.writeFileSync(target, e.data ?? Buffer.alloc(0));
			const perm = e.mode & 0o777;
			if (perm > 0) {
				fs.chmodSync(target, perm);
			}
		}
	}

	for (const e of strippedEntries) {
		if (e.type !== 'symlink') continue;
		const target = path.join(resolvedDest, e.name);
		const parentDir = path.dirname(target);
		fs.mkdirSync(parentDir, { recursive: true });
		const realParent = fs.realpathSync(parentDir);
		assertInsideRoot(realDest, realParent, e.name);
		assertInsideRoot(realDest, path.resolve(realParent, e.linkname!), `${e.name} -> ${e.linkname}`);
		try {
			fs.rmSync(target, { force: true });
		} catch {
			// Ignore if absent.
		}
		fs.symlinkSync(e.linkname!, target);
	}
}
