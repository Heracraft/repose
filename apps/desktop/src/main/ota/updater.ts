import http from 'node:http';
import https from 'node:https';
import os from 'node:os';
import path from 'node:path';
import type { DiagLogger } from '../diagLog';
import { readRuntimePrefs, updateRuntimePrefs } from '../linuxGpu';
import {
	ALLOWED_DOWNLOAD_PREFIX,
	compareVersion,
	currentPlatformArchKey,
	MAX_OTA_ASSET_BYTES,
	OtaManifestError,
	parseAndVerifyManifest,
	verifyFileSha256,
	type OtaAsset,
	type OtaManifest,
	type PlatformArchKey,
	type UpdateChannel
} from './manifest';
import {
	classifyMacUpdateErrorReason,
	cleanupStaleMacStaging,
	extractAndVerifyMacApp,
	findMacAppBundleRoot,
	inspectMacBundleLocation,
	MacDirectUpdateError,
	spawnMacAppSwapper,
	type MacExecFileFn,
	type MacSwapSpawnerFn
} from './macSwap';
import { fs } from './originalFs';
import { RELEASE_PUBKEY_PEM } from './releaseKey';
import { extractTarGzSafely } from './tarSafe';

export type UpdatePhase =
	| 'idle'
	| 'checking'
	| 'available'
	| 'downloading'
	| 'ready'
	| 'up-to-date'
	| 'error';

export type InstallManagedBy =
	| 'portable'
	| 'pacman'
	| 'apt'
	| 'rpm'
	| 'homebrew'
	| 'dmg'
	| 'unknown';

export interface InstallMetaFile {
	managedBy?: InstallManagedBy;
	installRoot?: string;
	channel?: UpdateChannel;
}

export type MacUpdateStrategy = 'squirrel' | 'direct';

export interface InstallOwnership {
	managedBy: InstallManagedBy;
	selfUpdatable: boolean;
	installRoot?: string;
	macBundlePath?: string;
	macUpdateStrategy?: MacUpdateStrategy;
	channel?: UpdateChannel;
	upgradeHint?: string;
}

export interface PendingUpdateLatch {
	from: string;
	to: string;
	attempts: number;
	installedAt: number;
	installRoot: string;
}

export interface OtaUpdateStatus {
	phase: UpdatePhase;
	channel: UpdateChannel;
	currentVersion: string;
	latestVersion?: string;
	releaseUrl?: string;
	installMode: InstallManagedBy;
	selfUpdatable: boolean;
	upgradeHint?: string;
	progressPct?: number;
	/** `errorCode` and `errorStep` in one string. Never the exception's own text: that can hold a path. */
	error?: string;
	/** Stable reason for the failure, for the words a person reads. */
	errorCode?: UpdateErrorCode;
	/** Where the update stopped. */
	errorStep?: UpdateStep;
	checkedAt?: number;
	/** `publishedAt` of the manifest that named `latestVersion`. */
	publishedAt?: string;
	/** Download size in bytes of this platform's asset for `latestVersion`. */
	assetSize?: number;
	/** Portable Linux: the version the `previous` symlink points to. */
	previousVersion?: string;
	/** Portable Linux: builds under `<installRoot>/versions/`, newest first. */
	installedVersions?: InstalledVersion[];
	/** The version background checks leave alone (`otaSkippedVersion`). */
	skippedVersion?: string;
	/** `crash`: two failed startups rolled it back. `manual`: the user went back from it. */
	skippedReason?: 'crash' | 'manual';
	daemonVersion?: string;
}

/**
 * `install`: the download arrived and this machine could not put it in place.
 * `failed`: anything the other three do not name.
 */
export type UpdateErrorCode = 'network' | 'verification' | 'install' | 'failed';

/**
 * Where an update stopped. `check` reads the manifest, `verify` hashes the
 * download, `extract` unpacks it, `swap` moves the build and the `current`
 * link, and `handoff` gives the zip to Squirrel.Mac.
 */
export type UpdateStep = 'check' | 'download' | 'verify' | 'extract' | 'swap' | 'handoff';

export interface InstalledVersion {
	version: string;
	/** The `current` symlink points here: this build starts next. */
	current: boolean;
	/** The `previous` symlink points here. */
	previous: boolean;
}

export interface BootLatchOutcome {
	rolledBack: boolean;
	fromVersion?: string;
	toVersion?: string;
	skippedVersion?: string;
	pendingActive?: boolean;
}

export interface MacSquirrelBridge {
	setFeedURL(opts: { url: string }): void;
	checkForUpdates(): void;
	quitAndInstall(): void;
	once(event: 'update-downloaded' | 'update-not-available', listener: () => void): void;
	once(event: 'error', listener: (err: Error) => void): void;
	removeListener?(event: string, listener: (...args: any[]) => void): void;
}

export interface DesktopUpdaterOptions {
	currentVersion: string;
	userDataDir: string;
	appRoot: string;
	resourcesPath?: string;
	execPath?: string;
	platform?: NodeJS.Platform;
	arch?: string;
	isPackaged?: boolean;
	isMacCodeSigned?: boolean;
	isMacBundleWritable?: boolean;
	caskroomDirs?: readonly string[];
	env?: NodeJS.ProcessEnv;
	pubKeyPem?: string;
	diagLog?: DiagLogger;
	macAutoUpdater?: MacSquirrelBridge;
	macExecFile?: MacExecFileFn;
	macSwapSpawner?: MacSwapSpawnerFn;
	macSquirrelTimeoutMs?: number;
	runMacSquirrelQuitAndInstall?: (quitAndInstall: () => void) => void;
	runMacDirectSwapAndExit?: (spawnSwapper: () => void) => void;
	relaunchApp?: (execPath?: string) => void;
	getDaemonVersion?: () => string | undefined;
	initialCheckDelayMs?: number;
	pollIntervalMs?: number;
	healthyConfirmDelayMs?: number;
}

const DEFAULT_INITIAL_CHECK_DELAY_MS = 30_000;
const DEFAULT_POLL_INTERVAL_MS = 6 * 60 * 60 * 1000;
const DEFAULT_HEALTHY_CONFIRM_DELAY_MS = 10_000;
const DEFAULT_MAC_SQUIRREL_HANDOFF_TIMEOUT_MS = 120_000;
const RELEASES_PAGE_URL = 'https://github.com/Heracraft/repose-desktop/releases';
/** Builds kept under `<installRoot>/versions/` on portable Linux. */
export const MAX_INSTALLED_VERSIONS = 5;
const VERSION_DIR_RE = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/;
const NETWORK_ERRNO_RE =
	/^(?:ENOTFOUND|ECONNREFUSED|ECONNRESET|ETIMEDOUT|EAI_AGAIN|ENETUNREACH|EHOSTUNREACH|EPIPE)$/;
const ERRNO_NAME_RE = /^E[A-Z0-9_]{2,24}$/;

class OtaTransferError extends Error {
	constructor(
		readonly code: UpdateErrorCode,
		message: string
	) {
		super(message);
		this.name = 'OtaTransferError';
	}
}

/** Carries the step an update stopped at up to `runCheck`, with what was thrown there. */
class OtaStepError extends Error {
	constructor(
		readonly step: UpdateStep,
		readonly reason: unknown
	) {
		super('Update step failed');
		this.name = 'OtaStepError';
	}
}

/** An error's code name (`ENOSPC`, `EACCES`, `ERR_BUFFER_TOO_LARGE`), and nothing else it holds. */
function errnoName(err: unknown): string | undefined {
	const errno = (err as NodeJS.ErrnoException | null)?.code;
	return typeof errno === 'string' && ERRNO_NAME_RE.test(errno) ? errno : undefined;
}

function updateErrorCode(err: unknown, step: UpdateStep): UpdateErrorCode {
	if (err instanceof OtaManifestError) return 'verification';
	if (err instanceof OtaTransferError) return err.code;
	// Once the download is on disk nothing asks the network: what fails is this machine's install.
	if (step !== 'check' && step !== 'download') return 'install';
	const errno = errnoName(err);
	if (errno && NETWORK_ERRNO_RE.test(errno)) return 'network';
	return 'failed';
}

function isVersionDirName(name: string): boolean {
	return name.length <= 64 && VERSION_DIR_RE.test(name);
}

function symlinkVersion(linkPath: string): string | undefined {
	try {
		const name = path.basename(fs.readlinkSync(linkPath));
		return isVersionDirName(name) ? name : undefined;
	} catch {
		return undefined;
	}
}

/**
 * Lists the builds a portable Linux install holds, newest first, and which
 * ones the `current` and `previous` symlinks point to.
 */
export function scanInstalledVersions(installRoot: string): {
	installedVersions: InstalledVersion[];
	previousVersion?: string;
} {
	const current = symlinkVersion(path.join(installRoot, 'current'));
	const previous = symlinkVersion(path.join(installRoot, 'previous'));
	let names: string[] = [];
	try {
		names = fs
			.readdirSync(path.join(installRoot, 'versions'), { withFileTypes: true })
			.filter((entry) => entry.isDirectory() && isVersionDirName(entry.name))
			.map((entry) => entry.name);
	} catch {
		// No versions directory: nothing installed side by side.
	}
	names.sort((a, b) => compareVersion(b, a));
	return {
		installedVersions: names.map((version) => ({
			version,
			current: version === current,
			previous: version === previous
		})),
		...(previous && names.includes(previous) ? { previousVersion: previous } : {})
	};
}

function isDirWritable(dir: string): boolean {
	try {
		fs.accessSync(dir, fs.constants.W_OK);
		return true;
	} catch {
		return false;
	}
}

const DEFAULT_HOMEBREW_CASKROOM_DIRS: readonly string[] = [
	'/opt/homebrew/Caskroom',
	'/usr/local/Caskroom'
];
const HOMEBREW_CASK_TOKEN = 'repose-desktop';

export function upgradeHintFor(managedBy: InstallManagedBy): string | undefined {
	switch (managedBy) {
		case 'pacman':
			return 'yay -Syu repose-desktop-bin';
		case 'apt':
			return 'sudo apt update && sudo apt upgrade repose-desktop';
		case 'rpm':
			return 'sudo dnf upgrade repose-desktop';
		case 'homebrew':
			return `brew upgrade --cask ${HOMEBREW_CASK_TOKEN}`;
		case 'dmg':
			return 'Download the latest release from GitHub Releases';
		default:
			return undefined;
	}
}

function readDirEntries(dir: string) {
	try {
		return fs.readdirSync(dir, { withFileTypes: true });
	} catch {
		return [];
	}
}

function isMacHomebrewCaskInstall(
	probePaths: readonly string[],
	caskroomDirs: readonly string[]
): boolean {
	const runningBundleRealpaths = new Set<string>();
	for (const p of probePaths) {
		const bundleRoot = findMacAppBundleRoot(p);
		if (!bundleRoot) continue;
		try {
			runningBundleRealpaths.add(fs.realpathSync(bundleRoot));
		} catch {
			// Ignore missing or unreadable bundle paths.
		}
	}
	if (runningBundleRealpaths.size === 0) return false;

	for (const caskroomDir of caskroomDirs) {
		const caskDir = path.join(caskroomDir, HOMEBREW_CASK_TOKEN);
		for (const versionEntry of readDirEntries(caskDir)) {
			if (versionEntry.name.startsWith('.')) continue;
			if (!versionEntry.isDirectory() && !versionEntry.isSymbolicLink()) continue;
			const versionDir = path.join(caskDir, versionEntry.name);
			for (const appEntry of readDirEntries(versionDir)) {
				if (!appEntry.name.endsWith('.app')) continue;
				const candidate = path.join(versionDir, appEntry.name);
				try {
					if (runningBundleRealpaths.has(fs.realpathSync(candidate))) {
						return true;
					}
				} catch {
					// Ignore broken symlinks or unreadable entries.
				}
			}
		}
	}
	return false;
}

function readInstallMeta(candidates: string[]): InstallMetaFile | null {
	for (const p of candidates) {
		try {
			if (!fs.existsSync(p)) continue;
			const parsed = JSON.parse(fs.readFileSync(p, 'utf8')) as InstallMetaFile;
			if (parsed && typeof parsed === 'object') {
				return parsed;
			}
		} catch {
			// Ignore malformed or unreadable install-meta.json.
		}
	}
	return null;
}

export function detectInstallMode(opts: {
	platform?: NodeJS.Platform;
	execPath?: string;
	appRoot?: string;
	resourcesPath?: string;
	isPackaged?: boolean;
	isMacCodeSigned?: boolean;
	isMacBundleWritable?: boolean;
	homeDir?: string;
	pacmanLocalDir?: string;
	dpkgInfoDir?: string;
	caskroomDirs?: readonly string[];
}): InstallOwnership {
	const platform = opts.platform ?? process.platform;
	const execPath = opts.execPath ?? process.execPath;
	const appRoot = opts.appRoot ?? '';
	const resourcesPath = opts.resourcesPath ?? '';
	const homeDir = opts.homeDir ?? os.homedir();

	const probePaths = [appRoot, resourcesPath, execPath].filter(Boolean).map((p) => {
		try {
			return fs.realpathSync(p);
		} catch {
			return p;
		}
	});

	const darwinDmgOwnership = (metaChannel?: UpdateChannel): InstallOwnership => {
		const macLoc = inspectMacBundleLocation({
			probePaths,
			isMacBundleWritable: opts.isMacBundleWritable
		});
		const canSelfUpdate = Boolean(
			platform === 'darwin' && opts.isPackaged && macLoc && macLoc.writable
		);
		const macUpdateStrategy: MacUpdateStrategy | undefined = canSelfUpdate
			? opts.isMacCodeSigned
				? 'squirrel'
				: 'direct'
			: undefined;
		return {
			managedBy: 'dmg',
			selfUpdatable: canSelfUpdate,
			...(macLoc ? { macBundlePath: macLoc.bundlePath } : {}),
			...(macUpdateStrategy ? { macUpdateStrategy } : {}),
			...(metaChannel ? { channel: metaChannel } : {}),
			upgradeHint: canSelfUpdate ? undefined : upgradeHintFor('dmg')
		};
	};

	const metaCandidates = [
		...(resourcesPath ? [path.join(resourcesPath, 'install-meta.json')] : []),
		...(appRoot ? [path.join(appRoot, 'install-meta.json')] : []),
		...(execPath ? [path.join(path.dirname(execPath), 'install-meta.json')] : [])
	];

	const meta = readInstallMeta(metaCandidates);
	const metaChannel: UpdateChannel | undefined =
		meta?.channel === 'stable' || meta?.channel === 'nightly' ? meta.channel : undefined;
	if (meta?.managedBy) {
		if (meta.managedBy === 'portable') {
			const root = meta.installRoot || path.join(homeDir, '.local', 'opt', 'repose-desktop');
			const versionsDir = path.join(root, 'versions');
			const writable =
				(fs.existsSync(versionsDir) && isDirWritable(versionsDir)) ||
				(fs.existsSync(root) && isDirWritable(root));
			return {
				managedBy: 'portable',
				selfUpdatable: platform === 'linux' && writable,
				installRoot: root,
				...(metaChannel ? { channel: metaChannel } : {})
			};
		}
		if (meta.managedBy === 'dmg') {
			return darwinDmgOwnership(metaChannel);
		}
		return {
			managedBy: meta.managedBy,
			selfUpdatable: false,
			...(metaChannel ? { channel: metaChannel } : {}),
			upgradeHint: upgradeHintFor(meta.managedBy)
		};
	}

	if (platform === 'darwin') {
		const caskroomDirs = opts.caskroomDirs ?? DEFAULT_HOMEBREW_CASKROOM_DIRS;
		if (
			probePaths.some(
				(p) =>
					p.startsWith('/opt/homebrew/') ||
					p.includes('/Caskroom/') ||
					p.includes('/Cellar/')
			) ||
			isMacHomebrewCaskInstall(probePaths, caskroomDirs)
		) {
			return {
				managedBy: 'homebrew',
				selfUpdatable: false,
				upgradeHint: upgradeHintFor('homebrew')
			};
		}
		return darwinDmgOwnership();
	}

	if (platform === 'linux') {
		// Check portable `~/.local/opt/repose-desktop/versions/<ver>` or any `<root>/versions/<ver>` layout.
		for (const p of probePaths) {
			const m = p.match(/^(.*)\/versions\/[^/]+(?:\/|$)/);
			if (m && m[1]) {
				const root = m[1];
				const versionsDir = path.join(root, 'versions');
				if (isDirWritable(versionsDir)) {
					return {
						managedBy: 'portable',
						selfUpdatable: true,
						installRoot: root
					};
				}
			}
		}

		const defaultPortableRoot = path.join(homeDir, '.local', 'opt', 'repose-desktop');
		if (
			probePaths.some((p) => p.startsWith(`${defaultPortableRoot}/`) || p === defaultPortableRoot) &&
			isDirWritable(defaultPortableRoot)
		) {
			return {
				managedBy: 'portable',
				selfUpdatable: true,
				installRoot: defaultPortableRoot
			};
		}

		const isSystemPath = probePaths.some(
			(p) => p.startsWith('/usr/') || p.startsWith('/opt/')
		);
		if (isSystemPath) {
			const pacmanDir = opts.pacmanLocalDir ?? '/var/lib/pacman/local';
			try {
				if (
					fs.existsSync(pacmanDir) &&
					fs.readdirSync(pacmanDir).some((n) => n.startsWith('repose-desktop'))
				) {
					return {
						managedBy: 'pacman',
						selfUpdatable: false,
						upgradeHint: upgradeHintFor('pacman')
					};
				}
			} catch {
				// Ignore.
			}
			const dpkgDir = opts.dpkgInfoDir ?? '/var/lib/dpkg/info';
			try {
				if (
					fs.existsSync(dpkgDir) &&
					fs.readdirSync(dpkgDir).some((n) => n.startsWith('repose-desktop'))
				) {
					return {
						managedBy: 'apt',
						selfUpdatable: false,
						upgradeHint: upgradeHintFor('apt')
					};
				}
			} catch {
				// Ignore.
			}
			return {
				managedBy: 'rpm',
				selfUpdatable: false,
				upgradeHint: upgradeHintFor('rpm')
			};
		}
	}

	return {
		managedBy: 'unknown',
		selfUpdatable: false,
		upgradeHint: 'Download the latest release from GitHub Releases'
	};
}

/**
 * Atomically replaces a symlink at `linkPath` with a new target via temp symlink + rename.
 */
export function atomicSymlinkReplace(target: string, linkPath: string): void {
	const dir = path.dirname(linkPath);
	fs.mkdirSync(dir, { recursive: true });
	const tmpLink = path.join(dir, `.${path.basename(linkPath)}.${process.pid}.${Date.now()}.tmp`);
	try {
		fs.rmSync(tmpLink, { force: true });
	} catch {
		// Ignore.
	}
	fs.symlinkSync(target, tmpLink);
	fs.renameSync(tmpLink, linkPath);
}

function fetchBuffer(url: string, maxBytes: number, redirectsLeft = 5): Promise<Buffer> {
	return new Promise<Buffer>((resolve, reject) => {
		const parsed = new URL(url);
		const client = parsed.protocol === 'https:' ? https : http;
		const req = client.get(
			parsed,
			{ headers: { 'User-Agent': 'repose-desktop-ota/1' } },
			(res) => {
				const status = res.statusCode ?? 0;
				if (status >= 300 && status < 400 && res.headers.location && redirectsLeft > 0) {
					res.resume();
					const nextUrl = new URL(res.headers.location, parsed).toString();
					fetchBuffer(nextUrl, maxBytes, redirectsLeft - 1).then(resolve, reject);
					return;
				}
				if (status !== 200) {
					res.resume();
					reject(new OtaTransferError('network', `HTTP ${status} fetching ${parsed.pathname}`));
					return;
				}
				const chunks: Buffer[] = [];
				let total = 0;
				res.on('data', (chunk: Buffer) => {
					total += chunk.length;
					if (total > maxBytes) {
						req.destroy();
						reject(new Error(`Response exceeded max size (${maxBytes} bytes)`));
						return;
					}
					chunks.push(chunk);
				});
				res.on('end', () => resolve(Buffer.concat(chunks)));
				res.on('error', reject);
			}
		);
		req.setTimeout(30_000, () => {
			req.destroy(new OtaTransferError('network', 'OTA fetch timed out'));
		});
		req.on('error', reject);
	});
}

function downloadFileWithCap(
	url: string,
	destPath: string,
	maxBytes: number,
	onProgress?: (pct: number) => void,
	redirectsLeft = 5
): Promise<number> {
	return new Promise<number>((resolve, reject) => {
		const parsed = new URL(url);
		const client = parsed.protocol === 'https:' ? https : http;
		const req = client.get(
			parsed,
			{ headers: { 'User-Agent': 'repose-desktop-ota/1' } },
			(res) => {
				const status = res.statusCode ?? 0;
				if (status >= 300 && status < 400 && res.headers.location && redirectsLeft > 0) {
					res.resume();
					const nextUrl = new URL(res.headers.location, parsed).toString();
					downloadFileWithCap(nextUrl, destPath, maxBytes, onProgress, redirectsLeft - 1).then(
						resolve,
						reject
					);
					return;
				}
				if (status !== 200) {
					res.resume();
					reject(new OtaTransferError('network', `HTTP ${status} downloading update asset`));
					return;
				}
				const contentLen = Number(res.headers['content-length'] || 0);
				if (contentLen > maxBytes) {
					res.resume();
					reject(new Error(`Update asset size ${contentLen} exceeds ${maxBytes} byte cap`));
					return;
				}
				fs.mkdirSync(path.dirname(destPath), { recursive: true });
				const ws = fs.createWriteStream(destPath, { mode: 0o600 });
				let downloaded = 0;
				let failed = false;
				const fail = (err: Error) => {
					if (failed) return;
					failed = true;
					req.destroy();
					ws.destroy();
					try {
						fs.rmSync(destPath, { force: true });
					} catch {
						// Ignore.
					}
					reject(err);
				};

				res.on('data', (chunk: Buffer) => {
					downloaded += chunk.length;
					if (downloaded > maxBytes) {
						fail(new Error(`Update asset exceeded ${maxBytes} byte cap`));
						return;
					}
					if (contentLen > 0 && onProgress) {
						onProgress(Math.min(100, Math.round((downloaded / contentLen) * 100)));
					}
				});
				res.on('error', fail);
				ws.on('error', fail);
				ws.on('finish', () => {
					if (!failed) resolve(downloaded);
				});
				res.pipe(ws);
			}
		);
		req.setTimeout(120_000, () => {
			req.destroy(new OtaTransferError('network', 'Update asset download timed out'));
		});
		req.on('error', reject);
	});
}

export class DesktopUpdater {
	private readonly platform: NodeJS.Platform;
	private readonly arch: string;
	private readonly env: NodeJS.ProcessEnv;
	private readonly pubKeyPem: string;
	private readonly ownership: InstallOwnership;
	private readonly listeners = new Set<(status: OtaUpdateStatus) => void>();
	private status: OtaUpdateStatus;
	private checkingPromise: Promise<OtaUpdateStatus> | null = null;
	private initialTimer: ReturnType<typeof setTimeout> | null = null;
	private pollTimer: ReturnType<typeof setInterval> | null = null;
	private healthyTimer: ReturnType<typeof setTimeout> | null = null;
	private macFeedServer: http.Server | null = null;
	private stagedVersion: string | null = null;
	private stagedMacAppPath: string | null = null;
	private stopped = false;
	/** Set once switchVersion has moved `current`; no download may move it again before the relaunch. */
	private switchingVersion = false;
	/** The channel the running build came from, which a channel change is measured against. */
	private readonly runningChannel: UpdateChannel;

	constructor(private readonly opts: DesktopUpdaterOptions) {
		this.platform = opts.platform ?? process.platform;
		this.arch = opts.arch ?? process.arch;
		this.env = opts.env ?? process.env;
		this.pubKeyPem = opts.pubKeyPem ?? RELEASE_PUBKEY_PEM;

		this.ownership = detectInstallMode({
			platform: this.platform,
			execPath: opts.execPath,
			appRoot: opts.appRoot,
			resourcesPath: opts.resourcesPath,
			isPackaged: opts.isPackaged,
			isMacCodeSigned: opts.isMacCodeSigned,
			isMacBundleWritable: opts.isMacBundleWritable,
			caskroomDirs: opts.caskroomDirs
		});

		this.runningChannel =
			this.ownership.channel ?? (opts.currentVersion.includes('-') ? 'nightly' : 'stable');

		const initialChannel = this.resolveInitialChannel();
		this.status = {
			phase: 'idle',
			channel: initialChannel,
			currentVersion: opts.currentVersion,
			installMode: this.ownership.managedBy,
			selfUpdatable: this.ownership.selfUpdatable,
			...(this.ownership.upgradeHint ? { upgradeHint: this.ownership.upgradeHint } : {}),
			...this.localFacts()
		};
	}

	private get isPortableLinux(): boolean {
		return (
			this.platform === 'linux' &&
			this.ownership.managedBy === 'portable' &&
			Boolean(this.ownership.installRoot)
		);
	}

	/**
	 * What this machine holds, read from disk: the installed builds and the
	 * version background checks leave alone. Every key is present so a merge
	 * into the status clears what no longer holds.
	 */
	private localFacts(): Pick<
		OtaUpdateStatus,
		'installedVersions' | 'previousVersion' | 'skippedVersion' | 'skippedReason'
	> {
		const prefs = readRuntimePrefs(this.opts.userDataDir);
		const skipped =
			prefs.otaSkippedVersion && prefs.otaSkippedVersion !== this.opts.currentVersion
				? prefs.otaSkippedVersion
				: undefined;
		const installed =
			this.isPortableLinux && this.ownership.installRoot
				? scanInstalledVersions(this.ownership.installRoot)
				: undefined;
		return {
			installedVersions: installed?.installedVersions,
			previousVersion: installed?.previousVersion,
			skippedVersion: skipped,
			skippedReason: skipped ? (prefs.otaSkippedReason ?? 'crash') : undefined
		};
	}

	private lastSeqFor(channel: UpdateChannel): number {
		const prefs = readRuntimePrefs(this.opts.userDataDir);
		if (prefs.otaLastSeqByChannel) return prefs.otaLastSeqByChannel[channel] ?? 0;
		// Before the first channel change the one recorded seq belongs to the channel in use.
		return prefs.otaLastSeq ?? 0;
	}

	private recordSeq(channel: UpdateChannel, seq: number): void {
		const prefs = readRuntimePrefs(this.opts.userDataDir);
		updateRuntimePrefs(
			{
				// Kept for one release: a build from before per-channel seqs reads this.
				otaLastSeq: seq,
				otaLastSeqByChannel: { ...prefs.otaLastSeqByChannel, [channel]: seq }
			},
			this.opts.userDataDir
		);
	}

	private resolveInitialChannel(): UpdateChannel {
		const envChan = (this.env.REPOSE_DESKTOP_UPDATE_CHANNEL || '').trim().toLowerCase();
		if (envChan === 'stable' || envChan === 'nightly') {
			return envChan;
		}
		const saved = readRuntimePrefs(this.opts.userDataDir).updateChannel;
		if (saved === 'stable' || saved === 'nightly') {
			return saved;
		}
		if (this.ownership.channel === 'stable' || this.ownership.channel === 'nightly') {
			return this.ownership.channel;
		}
		return 'stable';
	}

	private get otaDir(): string {
		return path.join(this.opts.userDataDir, 'ota');
	}

	private get stagingDir(): string {
		return path.join(this.otaDir, 'staging');
	}

	private get pendingLatchPath(): string {
		return path.join(this.otaDir, 'pending-update.json');
	}

	private get skippedVersionPath(): string {
		return path.join(this.otaDir, 'skipped-version');
	}

	getStatus(): OtaUpdateStatus {
		const daemonVersion = this.opts.getDaemonVersion?.();
		return { ...this.status, ...(daemonVersion ? { daemonVersion } : {}) };
	}

	getInstallOwnership(): InstallOwnership {
		return { ...this.ownership };
	}

	onStatus(listener: (status: OtaUpdateStatus) => void): () => void {
		this.listeners.add(listener);
		return () => {
			this.listeners.delete(listener);
		};
	}

	private emitStatus(patch: Partial<OtaUpdateStatus>): OtaUpdateStatus {
		this.status = { ...this.status, ...patch };
		const snap = this.getStatus();
		for (const fn of this.listeners) {
			try {
				fn(snap);
			} catch {
				// Isolate listener errors.
			}
		}
		return snap;
	}

	setChannel(channel: UpdateChannel): OtaUpdateStatus {
		if (channel !== 'stable' && channel !== 'nightly') {
			return this.getStatus();
		}
		const previousChannel = this.status.channel;
		if (channel === previousChannel) {
			return this.getStatus();
		}
		const prefs = readRuntimePrefs(this.opts.userDataDir);
		updateRuntimePrefs(
			{
				updateChannel: channel,
				// The one seq recorded so far was the old channel's; the new channel starts its own.
				...(prefs.otaLastSeqByChannel
					? {}
					: { otaLastSeqByChannel: { [previousChannel]: prefs.otaLastSeq ?? 0 } })
			},
			this.opts.userDataDir
		);
		this.opts.diagLog?.log('ota_channel_changed', { channel });
		// A build downloaded from the old channel must not start on the next launch.
		if (this.stagedVersion && !this.unstagePortableUpdate()) {
			// Squirrel.Mac installs what it holds when the app quits; say so.
			return this.emitStatus({ channel });
		}
		return this.emitStatus({
			channel,
			phase: 'idle',
			latestVersion: undefined,
			releaseUrl: undefined,
			publishedAt: undefined,
			assetSize: undefined,
			progressPct: undefined,
			error: undefined,
			errorCode: undefined,
			errorStep: undefined,
			...this.localFacts()
		});
	}

	/**
	 * Points `current` back at the running build (portable Linux) or drops a
	 * staged macOS bundle (direct swap) and forgets the downloaded one. Returns
	 * false where a staged update cannot be taken back (Squirrel.Mac).
	 */
	private unstagePortableUpdate(): boolean {
		if (this.stagedMacAppPath) {
			cleanupStaleMacStaging(this.stagingDir);
			this.opts.diagLog?.log('ota_unstaged', { version: this.stagedVersion ?? '' });
			this.stagedMacAppPath = null;
			this.stagedVersion = null;
			return true;
		}
		const root = this.ownership.installRoot;
		if (!this.isPortableLinux || !root) return false;
		const runningTarget = path.join('versions', this.opts.currentVersion);
		try {
			if (!fs.statSync(path.join(root, runningTarget)).isDirectory()) return false;
			atomicSymlinkReplace(runningTarget, path.join(root, 'current'));
		} catch {
			return false;
		}
		this.clearPendingLatch();
		this.opts.diagLog?.log('ota_unstaged', { version: this.stagedVersion ?? '' });
		this.stagedVersion = null;
		return true;
	}

	shouldAutoCheck(): boolean {
		if (this.env.REPOSE_DESKTOP_FORCE_OTA === '1') return true;
		if (this.env.REPOSE_DESKTOP_DISABLE_OTA === '1') return false;
		if (this.env.REPOSE_DESKTOP_DEV_URL?.trim()) return false;
		if (this.env.REPOSE_DESKTOP_HEADLESS === '1') return false;
		return true;
	}

	private consumeWrapperSkippedVersion(): string | undefined {
		try {
			if (!fs.existsSync(this.skippedVersionPath)) return undefined;
			const ver = fs.readFileSync(this.skippedVersionPath, 'utf8').trim();
			fs.rmSync(this.skippedVersionPath, { force: true });
			if (!ver) return undefined;
			updateRuntimePrefs(
				{ otaSkippedVersion: ver, otaSkippedReason: 'crash' },
				this.opts.userDataDir
			);
			this.status = { ...this.status, ...this.localFacts() };
			this.opts.diagLog?.log('ota_wrapper_rollback_consumed', { skipped: ver });
			return ver;
		} catch {
			return undefined;
		}
	}

	/**
	 * Reads and increments `pending-update.json` on startup.
	 * If a newly installed portable version fails to reach healthy twice (`attempts >= 2`),
	 * atomically flips `current` back to `previous`, records `otaSkippedVersion`, and
	 * signals the caller to relaunch cleanly.
	 */
	checkBootHealthLatch(): BootLatchOutcome {
		const wrapperSkipped = this.consumeWrapperSkippedVersion();
		const latch = this.readPendingLatch();
		if (!latch) {
			return {
				rolledBack: false,
				pendingActive: false,
				...(wrapperSkipped ? { skippedVersion: wrapperSkipped } : {})
			};
		}

		const currentAttempts = Number.isInteger(latch.attempts) ? latch.attempts : 0;
		const wrapperIncremented =
			this.env.REPOSE_DESKTOP_LATCH_INCREMENTED === '1' && currentAttempts >= 1;
		if (this.env.REPOSE_DESKTOP_LATCH_INCREMENTED !== undefined) {
			delete this.env.REPOSE_DESKTOP_LATCH_INCREMENTED;
		}
		const nextAttempts = wrapperIncremented ? currentAttempts : currentAttempts + 1;
		if (nextAttempts >= 2) {
			const rolled = this.rollbackPortableUpdate(latch);
			if (rolled) {
				this.opts.diagLog?.log('ota_auto_rollback', {
					from: latch.to,
					to: latch.from,
					attempts: nextAttempts
				});
				return {
					rolledBack: true,
					fromVersion: latch.to,
					toVersion: latch.from,
					skippedVersion: latch.to
				};
			}
		}

		if (!wrapperIncremented) {
			this.writePendingLatch({ ...latch, attempts: nextAttempts });
		}
		this.opts.diagLog?.log('ota_boot_latch_armed', {
			version: latch.to,
			attempts: nextAttempts
		});
		return { rolledBack: false, pendingActive: true };
	}

	/**
	 * Forces an immediate rollback if a fatal startup error happens while a
	 * pending portable update latch is armed.
	 */
	rollbackIfPendingOnFatalError(): BootLatchOutcome {
		const latch = this.readPendingLatch();
		if (!latch) return { rolledBack: false };
		const ok = this.rollbackPortableUpdate(latch);
		if (!ok) return { rolledBack: false };
		this.opts.diagLog?.log('ota_fatal_rollback', { from: latch.to, to: latch.from });
		return {
			rolledBack: true,
			fromVersion: latch.to,
			toVersion: latch.from,
			skippedVersion: latch.to
		};
	}

	private rollbackPortableUpdate(latch: PendingUpdateLatch): boolean {
		const root = latch.installRoot || this.ownership.installRoot;
		if (!root) return false;
		const previousLink = path.join(root, 'previous');
		const currentLink = path.join(root, 'current');
		try {
			const prevTarget = fs.readlinkSync(previousLink);
			atomicSymlinkReplace(prevTarget, currentLink);
			this.clearPendingLatch();
			updateRuntimePrefs(
				{ otaSkippedVersion: latch.to, otaSkippedReason: 'crash' },
				this.opts.userDataDir
			);
			return true;
		} catch {
			return false;
		}
	}

	private readPendingLatch(): PendingUpdateLatch | null {
		try {
			if (!fs.existsSync(this.pendingLatchPath)) return null;
			const parsed = JSON.parse(
				fs.readFileSync(this.pendingLatchPath, 'utf8')
			) as Partial<PendingUpdateLatch>;
			if (
				typeof parsed.from === 'string' &&
				typeof parsed.to === 'string' &&
				typeof parsed.installRoot === 'string'
			) {
				return {
					from: parsed.from,
					to: parsed.to,
					attempts: typeof parsed.attempts === 'number' ? parsed.attempts : 0,
					installedAt: typeof parsed.installedAt === 'number' ? parsed.installedAt : Date.now(),
					installRoot: parsed.installRoot
				};
			}
		} catch {
			// Ignore malformed latch.
		}
		return null;
	}

	private writePendingLatch(latch: PendingUpdateLatch): void {
		try {
			fs.mkdirSync(path.dirname(this.pendingLatchPath), { recursive: true });
			const tmp = `${this.pendingLatchPath}.${process.pid}.tmp`;
			fs.writeFileSync(tmp, `${JSON.stringify(latch, null, 2)}\n`, { mode: 0o600 });
			fs.renameSync(tmp, this.pendingLatchPath);
		} catch {
			// Ignore.
		}
	}

	private clearPendingLatch(): void {
		try {
			fs.rmSync(this.pendingLatchPath, { force: true });
		} catch {
			// Ignore.
		}
	}

	/**
	 * Called once `desktop:workspace-ready` arrives:
	 * 1. Confirms boot health after 10s (clearing `pending-update.json`).
	 * 2. Defers the first automatic OTA check by 30s and repeats every 6h.
	 */
	onWorkspaceReady(): void {
		if (this.stopped) return;

		if (this.platform === 'darwin' && !this.stagedMacAppPath && !this.checkingPromise) {
			cleanupStaleMacStaging(this.stagingDir);
		}

		if (this.readPendingLatch() && !this.healthyTimer) {
			const confirmMs = this.opts.healthyConfirmDelayMs ?? DEFAULT_HEALTHY_CONFIRM_DELAY_MS;
			this.healthyTimer = setTimeout(() => {
				this.healthyTimer = null;
				if (this.stopped) return;
				const latch = this.readPendingLatch();
				if (latch) {
					this.clearPendingLatch();
					this.opts.diagLog?.log('ota_boot_healthy', { version: latch.to });
				}
			}, confirmMs);
		}

		if (!this.shouldAutoCheck() || this.initialTimer || this.pollTimer) return;
		const initialDelay = this.opts.initialCheckDelayMs ?? DEFAULT_INITIAL_CHECK_DELAY_MS;
		const pollInterval = this.opts.pollIntervalMs ?? DEFAULT_POLL_INTERVAL_MS;

		this.initialTimer = setTimeout(() => {
			this.initialTimer = null;
			if (this.stopped) return;
			void this.checkForUpdates({ background: true });
			this.pollTimer = setInterval(() => {
				if (this.stopped) return;
				void this.checkForUpdates({ background: true });
			}, pollInterval);
		}, initialDelay);
	}

	private resolveFeedUrls(channel: UpdateChannel): {
		manifestUrl: string;
		sigUrl: string;
		allowCustomOrigin: boolean;
	} {
		const override = this.env.REPOSE_DESKTOP_UPDATE_URL?.trim();
		if (override) {
			const clean = override.replace(/\/$/, '');
			const manifestUrl = clean.endsWith('.json') ? clean : `${clean}/manifest.json`;
			return {
				manifestUrl,
				sigUrl: `${manifestUrl}.sig`,
				allowCustomOrigin: true
			};
		}
		const base = `${ALLOWED_DOWNLOAD_PREFIX}desktop-${channel}`;
		return {
			manifestUrl: `${base}/manifest.json`,
			sigUrl: `${base}/manifest.json.sig`,
			allowCustomOrigin: false
		};
	}

	async checkForUpdates(opts?: { background?: boolean }): Promise<OtaUpdateStatus> {
		if (this.checkingPromise) return this.checkingPromise;
		const run = async (): Promise<OtaUpdateStatus> => {
			for (;;) {
				const channel = this.status.channel;
				const result = await this.runCheck(Boolean(opts?.background));
				// The channel changed while this ran: the answer is for the old one, so ask again.
				if (this.status.channel === channel || this.stopped) return result;
			}
		};
		this.checkingPromise = run().finally(() => {
			this.checkingPromise = null;
		});
		return this.checkingPromise;
	}

	private async runCheck(background: boolean): Promise<OtaUpdateStatus> {
		const channel = this.status.channel;
		const platformKey = currentPlatformArchKey(this.platform, this.arch);
		this.emitStatus({
			phase: 'checking',
			error: undefined,
			errorCode: undefined,
			errorStep: undefined,
			...this.localFacts()
		});
		this.opts.diagLog?.log('ota_check_start', { channel, background });

		try {
			const { manifestUrl, sigUrl, allowCustomOrigin } = this.resolveFeedUrls(channel);
			const [manifestBytes, sigBytes] = await Promise.all([
				fetchBuffer(manifestUrl, 256 * 1024),
				fetchBuffer(sigUrl, 4096)
			]);

			this.consumeWrapperSkippedVersion();
			const prefs = readRuntimePrefs(this.opts.userDataDir);
			const manifest = parseAndVerifyManifest(manifestBytes, sigBytes, {
				expectedChannel: channel,
				lastSeq: this.lastSeqFor(channel),
				pubKeyPem: this.pubKeyPem,
				allowCustomUrlOrigin: allowCustomOrigin
			});

			const releaseUrl = manifest.notesUrl || RELEASES_PAGE_URL;
			const asset = platformKey ? manifest.assets[platformKey] : undefined;
			const found = {
				latestVersion: manifest.version,
				releaseUrl,
				publishedAt: manifest.publishedAt,
				assetSize: asset?.size
			};

			// The same build is already downloaded: one download per version, however often we poll.
			if (this.stagedVersion === manifest.version) {
				return this.emitStatus({
					phase: 'ready',
					...found,
					progressPct: 100,
					checkedAt: Date.now(),
					...this.localFacts()
				});
			}

			// A lower version is an update only when the user moved to the channel it
			// comes from: Stable chosen while a Nightly runs. The signature and that
			// channel's own seq still gate it. A package manager decides its own
			// channel, so its installs never cross.
			const cmp = compareVersion(manifest.version, this.opts.currentVersion);
			const packageManaged =
				!this.ownership.selfUpdatable &&
				this.ownership.managedBy !== 'dmg' &&
				this.ownership.managedBy !== 'unknown';
			const crossGrade = cmp < 0 && this.runningChannel !== channel && !packageManaged;
			if (cmp === 0 || (cmp < 0 && !crossGrade)) {
				this.opts.diagLog?.log('ota_up_to_date', {
					current: this.opts.currentVersion,
					latest: manifest.version
				});
				// The channel went back to the running build: drop the download that no longer applies.
				if (this.stagedVersion && !this.unstagePortableUpdate()) {
					return this.emitStatus({ phase: 'ready', checkedAt: Date.now() });
				}
				return this.emitStatus({
					phase: 'up-to-date',
					...found,
					progressPct: undefined,
					checkedAt: Date.now(),
					...this.localFacts()
				});
			}
			if (crossGrade) {
				this.opts.diagLog?.log('ota_channel_cross_grade', {
					channel,
					current: this.opts.currentVersion,
					latest: manifest.version
				});
			}

			// Do not silently reinstall a version that previously crash-rolled-back on background checks.
			if (background && prefs.otaSkippedVersion === manifest.version) {
				this.opts.diagLog?.log('ota_skipped_bad_version', { version: manifest.version });
				return this.emitStatus({
					phase: 'available',
					...found,
					checkedAt: Date.now()
				});
			}

			if (!asset || !this.ownership.selfUpdatable) {
				this.opts.diagLog?.log('ota_available_manual', {
					version: manifest.version,
					install_mode: this.ownership.managedBy
				});
				return this.emitStatus({
					phase: 'available',
					...found,
					upgradeHint: this.ownership.upgradeHint,
					checkedAt: Date.now()
				});
			}

			if (this.platform === 'linux' && this.ownership.managedBy === 'portable') {
				return await this.stagePortableLinuxUpdate(manifest, asset, releaseUrl);
			}

			if (this.platform === 'darwin' && this.ownership.managedBy === 'dmg') {
				return await this.stageMacOsUpdate(manifest, asset, releaseUrl);
			}

			return this.emitStatus({
				phase: 'available',
				...found,
				checkedAt: Date.now()
			});
		} catch (thrown) {
			const step: UpdateStep = thrown instanceof OtaStepError ? thrown.step : 'check';
			const err: unknown = thrown instanceof OtaStepError ? thrown.reason : thrown;
			if (err instanceof OtaManifestError && err.code === 'halted') {
				this.opts.diagLog?.log('ota_halted', { channel });
				return this.emitStatus({
					phase: this.stagedVersion ? 'ready' : 'up-to-date',
					checkedAt: Date.now(),
					error: undefined,
					errorCode: undefined,
					errorStep: undefined
				});
			}
			// Codes and the step, never the exception's text: an `fs` error names a
			// path under the home directory, and people paste this log into chats.
			const errorCode = updateErrorCode(err, step);
			const macReason =
				this.platform === 'darwin' &&
				(step === 'handoff' || step === 'extract' || step === 'swap' || err instanceof MacDirectUpdateError)
					? classifyMacUpdateErrorReason(err)
					: undefined;
			this.opts.diagLog?.log('ota_check_error', {
				channel,
				code: err instanceof OtaManifestError ? err.code : errorCode,
				step,
				errno: errnoName(err),
				reason: macReason
			});
			// A build already downloaded is still ready, whatever this check ran into.
			if (this.stagedVersion) {
				return this.emitStatus({
					phase: 'ready',
					latestVersion: this.stagedVersion,
					progressPct: 100,
					error: undefined,
					errorCode: undefined,
					errorStep: undefined
				});
			}
			return this.emitStatus({
				phase: 'error',
				error: `${errorCode} at ${step}`,
				errorCode,
				errorStep: step,
				progressPct: undefined,
				checkedAt: Date.now(),
				...this.localFacts()
			});
		}
	}

	private async stagePortableLinuxUpdate(
		manifest: OtaManifest,
		asset: OtaAsset,
		releaseUrl: string
	): Promise<OtaUpdateStatus> {
		const installRoot = this.ownership.installRoot;
		if (!installRoot) {
			return this.emitStatus({
				phase: 'available',
				latestVersion: manifest.version,
				releaseUrl,
				checkedAt: Date.now()
			});
		}

		this.emitStatus({
			phase: 'downloading',
			latestVersion: manifest.version,
			releaseUrl,
			publishedAt: manifest.publishedAt,
			assetSize: asset.size,
			progressPct: 0
		});

		const partPath = path.join(this.stagingDir, `${manifest.version}.tar.gz.part`);
		const archivePath = path.join(this.stagingDir, `${manifest.version}.tar.gz`);
		let step: UpdateStep = 'download';
		let tmpExtractDir: string | null = null;

		try {
			fs.mkdirSync(this.stagingDir, { recursive: true });
			await downloadFileWithCap(asset.url, partPath, Math.min(asset.size, MAX_OTA_ASSET_BYTES), (pct) => {
				if (pct !== this.status.progressPct) this.emitStatus({ progressPct: pct });
			});
			step = 'verify';
			const shaOk = await verifyFileSha256(partPath, asset.sha256);
			if (!shaOk) {
				fs.rmSync(partPath, { force: true });
				throw new OtaTransferError(
					'verification',
					'Downloaded update archive failed SHA-256 verification'
				);
			}
			fs.renameSync(partPath, archivePath);

			// The user picked the other channel, or another installed build, during the
			// download: this build is not the one they want, and `current` is theirs.
			if (this.status.channel !== manifest.channel || this.switchingVersion) {
				fs.rmSync(archivePath, { force: true });
				return this.getStatus();
			}

			step = 'extract';
			const versionsDir = path.join(installRoot, 'versions');
			fs.mkdirSync(versionsDir, { recursive: true });
			tmpExtractDir = path.join(versionsDir, `.staging-${manifest.version}-${process.pid}`);
			const finalVersionDir = path.join(versionsDir, manifest.version);
			fs.rmSync(tmpExtractDir, { recursive: true, force: true });

			extractTarGzSafely(archivePath, tmpExtractDir, { stripCommonTopDir: true });

			// Write portable ownership metadata into the newly extracted version directory.
			const metaPayload = `${JSON.stringify({
				managedBy: 'portable',
				installRoot,
				channel: manifest.channel
			})}\n`;
			fs.writeFileSync(path.join(tmpExtractDir, 'install-meta.json'), metaPayload, 'utf8');
			const extractedResourcesDir = path.join(tmpExtractDir, 'resources');
			if (fs.existsSync(extractedResourcesDir) && fs.statSync(extractedResourcesDir).isDirectory()) {
				fs.writeFileSync(path.join(extractedResourcesDir, 'install-meta.json'), metaPayload, 'utf8');
			}

			step = 'swap';
			fs.rmSync(finalVersionDir, { recursive: true, force: true });
			fs.renameSync(tmpExtractDir, finalVersionDir);
			tmpExtractDir = null;

			// Atomically update `previous` -> old `current` target, then `current` -> `versions/<version>`.
			const currentLink = path.join(installRoot, 'current');
			const previousLink = path.join(installRoot, 'previous');
			let oldTarget: string | null = null;
			try {
				oldTarget = fs.readlinkSync(currentLink);
			} catch {
				// First install without an existing `current` symlink.
			}
			const newTarget = path.join('versions', manifest.version);
			if (oldTarget && oldTarget !== newTarget) {
				atomicSymlinkReplace(oldTarget, previousLink);
			}
			atomicSymlinkReplace(newTarget, currentLink);

			this.writePendingLatch({
				from: this.opts.currentVersion,
				to: manifest.version,
				attempts: 0,
				installedAt: Date.now(),
				installRoot
			});

			this.recordSeq(manifest.channel, manifest.seq);
			updateRuntimePrefs(
				{ otaSkippedVersion: undefined, otaSkippedReason: undefined },
				this.opts.userDataDir
			);

			// Clean staging archive after verified atomic swap.
			fs.rmSync(archivePath, { force: true });
			this.stagedVersion = manifest.version;
			this.pruneInstalledVersions(installRoot, [manifest.version, this.opts.currentVersion]);
			this.opts.diagLog?.log('ota_staged_ready', {
				version: manifest.version,
				seq: manifest.seq,
				mode: 'portable'
			});

			return this.emitStatus({
				phase: 'ready',
				latestVersion: manifest.version,
				releaseUrl,
				progressPct: 100,
				checkedAt: Date.now(),
				...this.localFacts()
			});
		} catch (err) {
			// Nothing a failed update wrote stays: the download, and the half-unpacked build.
			for (const leftover of [partPath, archivePath, tmpExtractDir]) {
				if (!leftover) continue;
				try {
					fs.rmSync(leftover, { recursive: true, force: true });
				} catch {
					// The next update's prune removes what would not delete now.
				}
			}
			throw new OtaStepError(step, err);
		}
	}

	/**
	 * Keeps `<installRoot>/versions/` at MAX_INSTALLED_VERSIONS builds: the ones
	 * `current` and `previous` point to and those in `keep` always stay, then the
	 * newest. Extraction leftovers from an interrupted update go too.
	 */
	private pruneInstalledVersions(installRoot: string, keep: readonly string[]): void {
		const versionsDir = path.join(installRoot, 'versions');
		let removed = 0;
		try {
			const protectedNames = new Set<string>(keep);
			for (const link of ['current', 'previous']) {
				const name = symlinkVersion(path.join(installRoot, link));
				if (name) protectedNames.add(name);
			}
			const entries = fs.readdirSync(versionsDir, { withFileTypes: true });
			const installed = entries
				.filter((entry) => entry.isDirectory() && isVersionDirName(entry.name))
				.map((entry) => entry.name)
				.sort((a, b) => compareVersion(b, a));
			const kept = new Set(installed.filter((name) => protectedNames.has(name)));
			for (const name of installed) {
				if (kept.size >= MAX_INSTALLED_VERSIONS) break;
				kept.add(name);
			}
			for (const name of installed) {
				if (kept.has(name)) continue;
				fs.rmSync(path.join(versionsDir, name), { recursive: true, force: true });
				removed += 1;
			}
			for (const entry of entries) {
				if (entry.isDirectory() && entry.name.startsWith('.staging-')) {
					fs.rmSync(path.join(versionsDir, entry.name), { recursive: true, force: true });
				}
			}
		} catch {
			// A build that would not delete stays for the next update to remove.
		}
		if (removed > 0) {
			this.opts.diagLog?.log('ota_versions_pruned', { removed });
		}
	}

	/**
	 * Portable Linux: restarts on another build already under
	 * `<installRoot>/versions/`. `previous` becomes the build being left, so the
	 * way back stays one step away.
	 */
	switchVersion(version: string): { ok: boolean; error?: string } {
		const root = this.ownership.installRoot;
		if (!this.isPortableLinux || !this.ownership.selfUpdatable || !root) {
			return { ok: false, error: 'This install holds one version' };
		}
		if (typeof version !== 'string' || !isVersionDirName(version)) {
			return { ok: false, error: 'Unknown version' };
		}
		if (version === this.opts.currentVersion) {
			return { ok: false, error: 'Already running this version' };
		}
		const versionsDir = path.join(root, 'versions');
		const targetDir = path.join(versionsDir, version);
		try {
			// A real directory of that exact name, directly under versions/, and not a link out of it.
			if (
				!fs.lstatSync(targetDir).isDirectory() ||
				fs.realpathSync(targetDir) !== path.join(fs.realpathSync(versionsDir), version)
			) {
				return { ok: false, error: 'Unknown version' };
			}
		} catch {
			return { ok: false, error: 'Unknown version' };
		}

		try {
			const runningTarget = path.join('versions', this.opts.currentVersion);
			if (fs.existsSync(path.join(root, runningTarget))) {
				atomicSymlinkReplace(runningTarget, path.join(root, 'previous'));
			}
			atomicSymlinkReplace(path.join('versions', version), path.join(root, 'current'));
		} catch {
			return { ok: false, error: 'Could not switch versions' };
		}

		// The latch guards the update being left; it must not roll this choice back.
		this.clearPendingLatch();
		this.stagedVersion = null;
		this.switchingVersion = true;

		const prefs = readRuntimePrefs(this.opts.userDataDir);
		if (prefs.otaSkippedVersion === version) {
			// Trying the skipped build again by hand.
			updateRuntimePrefs(
				{ otaSkippedVersion: undefined, otaSkippedReason: undefined },
				this.opts.userDataDir
			);
		} else if (
			compareVersion(version, this.opts.currentVersion) < 0 &&
			(!prefs.otaSkippedVersion ||
				compareVersion(prefs.otaSkippedVersion, this.opts.currentVersion) < 0)
		) {
			// Going back: without this the next background check reinstalls the build just left.
			updateRuntimePrefs(
				{ otaSkippedVersion: this.opts.currentVersion, otaSkippedReason: 'manual' },
				this.opts.userDataDir
			);
		}

		this.opts.diagLog?.log('ota_switch_version', {
			from: this.opts.currentVersion,
			to: version
		});
		const wrapper = path.join(root, 'current', 'repose-desktop');
		this.opts.relaunchApp?.(fs.existsSync(wrapper) ? wrapper : undefined);
		return { ok: true };
	}

	private async stageMacOsUpdate(
		manifest: OtaManifest,
		asset: OtaAsset,
		releaseUrl: string
	): Promise<OtaUpdateStatus> {
		const strategy = this.ownership.macUpdateStrategy;
		if (strategy === 'squirrel' && !this.opts.macAutoUpdater) {
			return this.emitStatus({
				phase: 'available',
				latestVersion: manifest.version,
				releaseUrl,
				checkedAt: Date.now()
			});
		}
		if (strategy !== 'squirrel' && strategy !== 'direct') {
			return this.emitStatus({
				phase: 'available',
				latestVersion: manifest.version,
				releaseUrl,
				checkedAt: Date.now()
			});
		}

		this.emitStatus({
			phase: 'downloading',
			latestVersion: manifest.version,
			releaseUrl,
			publishedAt: manifest.publishedAt,
			assetSize: asset.size,
			progressPct: 0
		});

		const partPath = path.join(this.stagingDir, `${manifest.version}.zip.part`);
		const zipPath = path.join(this.stagingDir, `${manifest.version}.zip`);
		let step: UpdateStep = 'download';

		try {
			fs.mkdirSync(this.stagingDir, { recursive: true });
			await downloadFileWithCap(asset.url, partPath, Math.min(asset.size, MAX_OTA_ASSET_BYTES), (pct) => {
				if (pct !== this.status.progressPct) this.emitStatus({ progressPct: pct });
			});
			step = 'verify';
			const shaOk = await verifyFileSha256(partPath, asset.sha256);
			if (!shaOk) {
				fs.rmSync(partPath, { force: true });
				throw new OtaTransferError(
					'verification',
					'Downloaded macOS update zip failed SHA-256 verification'
				);
			}
			fs.renameSync(partPath, zipPath);

			if (this.status.channel !== manifest.channel) {
				fs.rmSync(zipPath, { force: true });
				return this.getStatus();
			}

			if (strategy === 'direct') {
				step = 'extract';
				const staged = await extractAndVerifyMacApp({
					zipPath,
					stagingDir: this.stagingDir,
					expectedVersion: manifest.version,
					execFileFn: this.opts.macExecFile
				});
				fs.rmSync(zipPath, { force: true });

				if (this.status.channel !== manifest.channel) {
					cleanupStaleMacStaging(this.stagingDir);
					return this.getStatus();
				}

				this.recordSeq(manifest.channel, manifest.seq);
				this.stagedVersion = manifest.version;
				this.stagedMacAppPath = staged.stagedAppPath;
				this.opts.diagLog?.log('ota_staged_ready', {
					version: manifest.version,
					seq: manifest.seq,
					mode: 'macos-direct'
				});
				return this.emitStatus({
					phase: 'ready',
					latestVersion: manifest.version,
					releaseUrl,
					progressPct: 100,
					checkedAt: Date.now()
				});
			}

			// Spin up a 1-shot loopback feed on 127.0.0.1 for Squirrel.Mac. From here
			// Squirrel unzips and swaps the bundle natively: no `fs` call of ours
			// names a path inside `Repose.app`, so the `.asar` it holds never meets
			// Electron's patched `fs`.
			step = 'handoff';
			this.closeMacFeedServer();
			const zipSize = fs.statSync(zipPath).size;
			const server = http.createServer((req, res) => {
				const pathname = new URL(req.url ?? '/', 'http://127.0.0.1').pathname;
				if (pathname === '/feed.json') {
					const addr = server.address();
					const port = typeof addr === 'object' && addr ? addr.port : 0;
					const body = JSON.stringify({
						url: `http://127.0.0.1:${port}/update.zip`,
						name: manifest.version,
						notes: '',
						pub_date: manifest.publishedAt
					});
					res.writeHead(200, { 'Content-Type': 'application/json' });
					res.end(body);
					return;
				}
				if (pathname === '/update.zip') {
					res.writeHead(200, {
						'Content-Type': 'application/zip',
						'Content-Length': String(zipSize)
					});
					fs.createReadStream(zipPath).pipe(res);
					return;
				}
				res.writeHead(404);
				res.end();
			});
			this.macFeedServer = server;

			const port = await new Promise<number>((resolve, reject) => {
				server.once('error', reject);
				server.listen(0, '127.0.0.1', () => {
					const addr = server.address();
					resolve(typeof addr === 'object' && addr ? addr.port : 0);
				});
			});

			const squirrel = this.opts.macAutoUpdater!;
			const handoffTimeoutMs =
				this.opts.macSquirrelTimeoutMs ?? DEFAULT_MAC_SQUIRREL_HANDOFF_TIMEOUT_MS;
			await new Promise<void>((resolve, reject) => {
				let settled = false;
				const onDownloaded = () => done();
				const onNotAvailable = () => done(new Error('Squirrel reported update not available'));
				const onError = (err: Error) => done(err);
				const timer = setTimeout(() => {
					done(new Error('Squirrel handoff timed out'));
				}, handoffTimeoutMs);
				const done = (err?: Error) => {
					if (settled) return;
					settled = true;
					clearTimeout(timer);
					squirrel.removeListener?.('update-downloaded', onDownloaded);
					squirrel.removeListener?.('update-not-available', onNotAvailable);
					squirrel.removeListener?.('error', onError);
					this.closeMacFeedServer();
					fs.rmSync(zipPath, { force: true });
					if (err) reject(err);
					else resolve();
				};
				squirrel.once('update-downloaded', onDownloaded);
				squirrel.once('update-not-available', onNotAvailable);
				squirrel.once('error', onError);
				squirrel.setFeedURL({ url: `http://127.0.0.1:${port}/feed.json` });
				squirrel.checkForUpdates();
			});

			this.recordSeq(manifest.channel, manifest.seq);
			this.stagedVersion = manifest.version;
			this.opts.diagLog?.log('ota_staged_ready', {
				version: manifest.version,
				seq: manifest.seq,
				mode: 'macos-squirrel'
			});
			return this.emitStatus({
				phase: 'ready',
				latestVersion: manifest.version,
				releaseUrl,
				progressPct: 100,
				checkedAt: Date.now()
			});
		} catch (err) {
			this.closeMacFeedServer();
			for (const leftover of [partPath, zipPath]) {
				try {
					fs.rmSync(leftover, { force: true });
				} catch {
					// Ignore.
				}
			}
			throw new OtaStepError(step, err);
		}
	}

	applyUpdate(): { ok: boolean; error?: string } {
		if (this.status.phase !== 'ready' || !this.stagedVersion) {
			return { ok: false, error: 'No staged update ready to apply' };
		}

		if (
			this.platform === 'darwin' &&
			this.ownership.macUpdateStrategy === 'direct' &&
			this.stagedMacAppPath &&
			this.ownership.macBundlePath
		) {
			const stagedAppPath = this.stagedMacAppPath;
			const targetAppPath = this.ownership.macBundlePath;
			if (!fs.existsSync(stagedAppPath) || !fs.existsSync(targetAppPath)) {
				this.stagedVersion = null;
				this.stagedMacAppPath = null;
				return { ok: false, error: 'Staged update is no longer on disk' };
			}
			const spawner = this.opts.macSwapSpawner ?? spawnMacAppSwapper;
			const spawnSwapper = () => {
				spawner({
					parentPid: process.pid,
					targetAppPath,
					stagedAppPath,
					stagingRoot: this.stagingDir
				});
			};
			this.opts.diagLog?.log('ota_apply_relaunch', {
				version: this.stagedVersion,
				mode: 'macos-direct'
			});
			if (this.opts.runMacDirectSwapAndExit) {
				this.opts.runMacDirectSwapAndExit(spawnSwapper);
			} else {
				spawnSwapper();
			}
			return { ok: true };
		}

		if (this.platform === 'darwin' && this.opts.macAutoUpdater) {
			const squirrel = this.opts.macAutoUpdater;
			this.opts.diagLog?.log('ota_apply_relaunch', {
				version: this.stagedVersion,
				mode: 'macos-squirrel'
			});
			if (this.opts.runMacSquirrelQuitAndInstall) {
				this.opts.runMacSquirrelQuitAndInstall(() => squirrel.quitAndInstall());
			} else {
				squirrel.quitAndInstall();
			}
			return { ok: true };
		}

		if (this.platform === 'linux' && this.ownership.installRoot) {
			const currentWrapper = path.join(this.ownership.installRoot, 'current', 'repose-desktop');
			const execTarget = fs.existsSync(currentWrapper) ? currentWrapper : undefined;
			this.opts.diagLog?.log('ota_apply_relaunch', {
				version: this.stagedVersion,
				mode: 'portable'
			});
			this.opts.relaunchApp?.(execTarget);
			return { ok: true };
		}

		return { ok: false, error: 'Install mode does not support in-place restart' };
	}

	private closeMacFeedServer(): void {
		if (this.macFeedServer) {
			try {
				this.macFeedServer.close();
			} catch {
				// Ignore.
			}
			this.macFeedServer = null;
		}
	}

	stop(): void {
		this.stopped = true;
		if (this.initialTimer) {
			clearTimeout(this.initialTimer);
			this.initialTimer = null;
		}
		if (this.pollTimer) {
			clearInterval(this.pollTimer);
			this.pollTimer = null;
		}
		if (this.healthyTimer) {
			clearTimeout(this.healthyTimer);
			this.healthyTimer = null;
		}
		this.closeMacFeedServer();
	}
}
