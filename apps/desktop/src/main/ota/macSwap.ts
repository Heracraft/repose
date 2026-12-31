import { execFile, spawn } from 'node:child_process';
import path from 'node:path';
import { fs } from './originalFs';

export const EXPECTED_MAC_BUNDLE_ID = 'run.repose.desktop';
const MAC_DITTO_TIMEOUT_MS = 120_000;
const MAC_CODESIGN_VERIFY_TIMEOUT_MS = 30_000;

export interface MacBundleLocation {
	bundlePath: string;
	parentDir: string;
	isTranslocated: boolean;
	isMountedVolume: boolean;
	writable: boolean;
}

export interface MacAppStagingResult {
	stagedAppPath: string;
	stagingContainerDir: string;
}

export type MacExecFileFn = (
	file: string,
	args: readonly string[],
	opts: { timeout: number }
) => Promise<{ stdout: string; stderr: string }>;

export type MacSwapSpawnerFn = (opts: {
	parentPid: number;
	targetAppPath: string;
	stagedAppPath: string;
	stagingRoot: string;
}) => void;

export class MacDirectUpdateError extends Error {
	constructor(
		readonly reason: string,
		message: string
	) {
		super(message);
		this.name = 'MacDirectUpdateError';
	}
}

export function findMacAppBundleRoot(candidatePath: string): string | null {
	const normalized = candidatePath.replace(/\/+$/, '');
	if (!normalized) return null;
	const contentsMatch = normalized.match(/^((?:.*?\/)?[^/]+\.app)\/Contents(?:\/|$)/);
	if (contentsMatch?.[1]) {
		return contentsMatch[1];
	}
	if (/(?:^|\/)[^/]+\.app$/.test(normalized)) {
		return normalized;
	}
	return null;
}

function isDirWritable(dir: string): boolean {
	try {
		fs.accessSync(dir, fs.constants.W_OK);
		return true;
	} catch {
		return false;
	}
}

/**
 * Resolves the running macOS `.app` bundle root and determines whether it can
 * be safely replaced in place (not Gatekeeper-translocated, not on a mounted
 * `/Volumes/` disk image, and writable by the current user).
 */
export function inspectMacBundleLocation(opts: {
	probePaths: readonly string[];
	isMacBundleWritable?: boolean;
	hostPlatform?: NodeJS.Platform;
}): MacBundleLocation | null {
	let bundleRoot: string | null = null;
	for (const p of opts.probePaths) {
		if (!p) continue;
		const found = findMacAppBundleRoot(p);
		if (found) {
			bundleRoot = found;
			break;
		}
	}
	if (!bundleRoot) return null;

	let resolvedBundle = path.resolve(bundleRoot);
	try {
		resolvedBundle = fs.realpathSync(bundleRoot);
	} catch {
		// Fall back to lexical resolution when simulating darwin paths off-macOS.
	}

	const parentDir = path.dirname(resolvedBundle);
	const isTranslocated = /(?:^|\/)AppTranslocation\//.test(resolvedBundle);
	const isMountedVolume =
		resolvedBundle.startsWith('/Volumes/') || parentDir === '/Volumes';

	let writable: boolean;
	if (isTranslocated || isMountedVolume) {
		writable = false;
	} else if (typeof opts.isMacBundleWritable === 'boolean') {
		writable = opts.isMacBundleWritable;
	} else if (fs.existsSync(resolvedBundle)) {
		writable = isDirWritable(resolvedBundle) && isDirWritable(parentDir);
	} else {
		// Fail closed on real macOS; allow synthetic `/Applications/Repose.app`
		// paths in non-macOS unit tests unless the test overrides writability.
		writable = (opts.hostPlatform ?? process.platform) !== 'darwin';
	}

	return {
		bundlePath: resolvedBundle,
		parentDir,
		isTranslocated,
		isMountedVolume,
		writable
	};
}

function defaultExecFile(
	file: string,
	args: readonly string[],
	opts: { timeout: number }
): Promise<{ stdout: string; stderr: string }> {
	return new Promise((resolve, reject) => {
		execFile(
			file,
			[...args],
			{ encoding: 'utf8', timeout: opts.timeout, maxBuffer: 4 * 1024 * 1024 },
			(err, stdout, stderr) => {
				if (err) {
					reject(err);
					return;
				}
				resolve({ stdout: stdout ?? '', stderr: stderr ?? '' });
			}
		);
	});
}

function parseInfoPlistBundleId(plistText: string): string | null {
	const match = plistText.match(
		/<key>\s*CFBundleIdentifier\s*<\/key>\s*<string>\s*([^<\s]+)\s*<\/string>/
	);
	return match?.[1]?.trim() ?? null;
}

/**
 * Extracts a SHA-256-verified macOS `.zip` update via `ditto`, checks bundle
 * structure, `CFBundleIdentifier`, `package.json` version, and `codesign --verify`,
 * and moves it into a clean `ready-<version>` staging directory.
 */
export async function extractAndVerifyMacApp(opts: {
	zipPath: string;
	stagingDir: string;
	expectedVersion: string;
	execFileFn?: MacExecFileFn;
}): Promise<MacAppStagingResult> {
	const run = opts.execFileFn ?? defaultExecFile;
	const expectedVersion = opts.expectedVersion.trim().replace(/^v/, '');
	const extractDir = path.join(opts.stagingDir, `.extract-${expectedVersion}-${process.pid}`);
	const readyDir = path.join(opts.stagingDir, `ready-${expectedVersion}`);

	fs.mkdirSync(opts.stagingDir, { recursive: true });
	fs.rmSync(extractDir, { recursive: true, force: true });
	fs.mkdirSync(extractDir, { recursive: true });

	try {
		try {
			await run('/usr/bin/ditto', ['-x', '-k', opts.zipPath, extractDir], {
				timeout: MAC_DITTO_TIMEOUT_MS
			});
		} catch (err) {
			throw new MacDirectUpdateError(
				'extract_failed',
				`ditto failed to extract macOS update archive: ${err instanceof Error ? err.message : String(err)}`
			);
		}

		const stagedApp = path.join(extractDir, 'Repose.app');
		if (!fs.existsSync(stagedApp) || !fs.statSync(stagedApp).isDirectory()) {
			throw new MacDirectUpdateError('bundle_missing', 'Extracted archive does not contain Repose.app');
		}

		const mainExec = path.join(stagedApp, 'Contents', 'MacOS', 'Repose');
		const infoPlistPath = path.join(stagedApp, 'Contents', 'Info.plist');
		const pkgJsonPath = path.join(stagedApp, 'Contents', 'Resources', 'app', 'package.json');
		const sidecarPath = path.join(stagedApp, 'Contents', 'Resources', 'bin', 'repose-desktopd');
		const frameworkPath = path.join(
			stagedApp,
			'Contents',
			'Frameworks',
			'Electron Framework.framework',
			'Electron Framework'
		);

		for (const required of [mainExec, infoPlistPath, pkgJsonPath, sidecarPath, frameworkPath]) {
			if (!fs.existsSync(required)) {
				throw new MacDirectUpdateError(
					'bundle_incomplete',
					'Extracted Repose.app is missing required runtime files'
				);
			}
		}

		const plistText = fs.readFileSync(infoPlistPath, 'utf8');
		const bundleId = parseInfoPlistBundleId(plistText);
		if (bundleId !== EXPECTED_MAC_BUNDLE_ID) {
			throw new MacDirectUpdateError(
				'bundle_id_mismatch',
				`Unexpected CFBundleIdentifier in extracted Repose.app`
			);
		}

		let pkgVersion = '';
		try {
			const pkg = JSON.parse(fs.readFileSync(pkgJsonPath, 'utf8')) as { version?: unknown };
			pkgVersion = typeof pkg.version === 'string' ? pkg.version.trim().replace(/^v/, '') : '';
		} catch {
			throw new MacDirectUpdateError('bundle_version_mismatch', 'Invalid package.json in Repose.app');
		}
		if (pkgVersion !== expectedVersion) {
			throw new MacDirectUpdateError(
				'bundle_version_mismatch',
				`Extracted Repose.app version ${pkgVersion} does not match manifest ${expectedVersion}`
			);
		}

		try {
			await run('/usr/bin/codesign', ['--verify', '--deep', '--strict', stagedApp], {
				timeout: MAC_CODESIGN_VERIFY_TIMEOUT_MS
			});
		} catch (err) {
			throw new MacDirectUpdateError(
				'codesign_verify',
				`codesign verification failed on extracted Repose.app: ${err instanceof Error ? err.message : String(err)}`
			);
		}

		// Clean any previously staged ready-* directories before moving the verified bundle in.
		cleanupStaleMacStaging(opts.stagingDir, [path.basename(extractDir)]);
		fs.rmSync(readyDir, { recursive: true, force: true });
		fs.renameSync(extractDir, readyDir);

		return {
			stagedAppPath: path.join(readyDir, 'Repose.app'),
			stagingContainerDir: readyDir
		};
	} catch (err) {
		try {
			fs.rmSync(extractDir, { recursive: true, force: true });
		} catch {
			// Best-effort cleanup of failed staging directory.
		}
		throw err;
	}
}

/**
 * Removes leftover `.extract-*`, `ready-*`, and `*.zip*` files from `stagingDir`
 * so failed or superseded macOS updates never accumulate disk space.
 */
export function cleanupStaleMacStaging(
	stagingDir: string,
	keepNames: readonly string[] = []
): void {
	const keep = new Set(keepNames);
	let entries: string[];
	try {
		entries = fs.readdirSync(stagingDir);
	} catch {
		return;
	}
	for (const name of entries) {
		if (keep.has(name)) continue;
		if (
			name.startsWith('.extract-') ||
			name.startsWith('ready-') ||
			name.endsWith('.zip') ||
			name.endsWith('.zip.part')
		) {
			try {
				fs.rmSync(path.join(stagingDir, name), { recursive: true, force: true });
			} catch {
				// Best-effort cleanup.
			}
		}
	}
}

/**
 * Detached POSIX `/bin/sh` helper that waits for the exiting Electron PID,
 * stages the verified `.app` onto the target's filesystem, atomically swaps it
 * into place with automatic rollback on failure, cleans staging leftovers, and
 * relaunches via `/usr/bin/open -n`. All paths are passed as argv `$1..$5`,
 * never interpolated into shell source.
 */
export const MAC_APP_SWAP_SCRIPT = [
	'set -eu',
	'OLD_PID="$1"',
	'TARGET_APP="$2"',
	'STAGED_APP="$3"',
	'STAGING_ROOT="$4"',
	'RELAUNCH_MODE="${5:-open}"',
	'i=0',
	'while [ "$i" -lt 150 ]; do',
	'  if ! kill -0 "$OLD_PID" 2>/dev/null; then',
	'    break',
	'  fi',
	'  sleep 0.1',
	'  i=$((i + 1))',
	'done',
	'[ -d "$TARGET_APP" ] || exit 1',
	'[ -d "$STAGED_APP" ] || exit 1',
	'PARENT_DIR="$(dirname "$TARGET_APP")"',
	'BASE_NAME="$(basename "$TARGET_APP")"',
	'INCOMING="${PARENT_DIR}/.${BASE_NAME}.ota-new.$$"',
	'BACKUP="${PARENT_DIR}/.${BASE_NAME}.ota-prev.$$"',
	'cleanup_incoming() { rm -rf "$INCOMING" 2>/dev/null || true; }',
	'trap cleanup_incoming EXIT',
	'rm -rf "$INCOMING" "$BACKUP"',
	'if ! mv "$STAGED_APP" "$INCOMING" 2>/dev/null; then',
	'  if [ -x /usr/bin/ditto ]; then',
	'    /usr/bin/ditto "$STAGED_APP" "$INCOMING"',
	'  else',
	'    cp -a "$STAGED_APP" "$INCOMING"',
	'  fi',
	'fi',
	'mv "$TARGET_APP" "$BACKUP"',
	'if ! mv "$INCOMING" "$TARGET_APP"; then',
	'  mv "$BACKUP" "$TARGET_APP" 2>/dev/null || true',
	'  exit 1',
	'fi',
	'trap - EXIT',
	'rm -rf "$BACKUP" 2>/dev/null || true',
	'if [ -n "$STAGING_ROOT" ] && [ -d "$STAGING_ROOT" ]; then',
	'  rm -rf "$STAGING_ROOT" 2>/dev/null || true',
	'fi',
	'if [ -x /usr/bin/xattr ]; then',
	'  /usr/bin/xattr -dr com.apple.quarantine "$TARGET_APP" 2>/dev/null || true',
	'fi',
	'if [ "$RELAUNCH_MODE" = "open" ] && [ -x /usr/bin/open ]; then',
	'  /usr/bin/open -n "$TARGET_APP"',
	'fi'
].join('\n');

export function spawnMacAppSwapper(opts: {
	parentPid: number;
	targetAppPath: string;
	stagedAppPath: string;
	stagingRoot: string;
	relaunchMode?: 'open' | 'none';
}): void {
	const child = spawn(
		'/bin/sh',
		[
			'-c',
			MAC_APP_SWAP_SCRIPT,
			'repose-ota-swap',
			String(opts.parentPid),
			opts.targetAppPath,
			opts.stagedAppPath,
			opts.stagingRoot,
			opts.relaunchMode ?? 'open'
		],
		{
			detached: true,
			stdio: 'ignore'
		}
	);
	child.unref();
}

/**
 * Maps Squirrel.Mac and macOS direct-update errors to safe, path-free reason
 * tags for diagnostic logs (docs/ops/OBSERVABILITY.md).
 */
export function classifyMacUpdateErrorReason(err: unknown): string {
	if (err instanceof MacDirectUpdateError) {
		return err.reason;
	}
	const msg = err instanceof Error ? err.message : String(err ?? '');
	if (/code signature|code requirement|satisfy specified code/i.test(msg)) {
		return 'code_signature';
	}
	if (/read-only volume|read only volume/i.test(msg)) {
		return 'read_only_volume';
	}
	if (/translocat/i.test(msg)) {
		return 'app_translocated';
	}
	if (/not available|no update/i.test(msg)) {
		return 'update_not_available';
	}
	if (/timed out|timeout/i.test(msg)) {
		return 'handoff_timeout';
	}
	if (/permission denied|EACCES|EPERM/i.test(msg)) {
		return 'permission_denied';
	}
	if (/zip|unzip|ditto|archive/i.test(msg)) {
		return 'archive_invalid';
	}
	return 'squirrel_error';
}
