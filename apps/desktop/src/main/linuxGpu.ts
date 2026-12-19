import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

export type GpuFallbackMode = 'x11' | 'software';
export type RuntimeUpdateChannel = 'stable' | 'nightly';

export interface RuntimePrefs {
	gpuFallback?: GpuFallbackMode;
	at?: number;
	updateChannel?: RuntimeUpdateChannel;
	otaLastSeq?: number;
	/** Anti-rollback floor per channel, so a channel change never trips the other channel's seq. */
	otaLastSeqByChannel?: Partial<Record<RuntimeUpdateChannel, number>>;
	otaSkippedVersion?: string;
	/** Why otaSkippedVersion is set. Absent means a startup crash rolled it back. */
	otaSkippedReason?: 'crash' | 'manual';
}

export interface LinuxGpuDecision {
	ozonePlatform: 'x11' | 'wayland' | null;
	disableGpu: boolean;
	disableGpuCompositing: boolean;
	enableWaylandFeatures: boolean;
	reason: string;
	userExplicitOzone: boolean;
	userExplicitGpuEnv: boolean;
}

const DEFAULT_PCI_DEVICES_DIR = '/sys/bus/pci/devices';
const DEFAULT_NVIDIA_DRM_PATH = '/sys/module/nvidia_drm';
const RUNTIME_PREFS_FILE = 'runtime-prefs.json';

function readTrimmedFile(filePath: string): string {
	try {
		return fs.readFileSync(filePath, 'utf8').trim().toLowerCase();
	} catch {
		return '';
	}
}

/**
 * Fast synchronous (<1ms, zero subprocesses) detection of Linux hybrid
 * Intel iGPU + NVIDIA dGPU systems, where Chromium 134 / Electron 35 on
 * Wayland hits a 55s GBM SCANOUT + Intel ENOMEM GPU crash loop.
 */
export function hasHybridIntelNvidia(
	sysPciDevicesDir = DEFAULT_PCI_DEVICES_DIR,
	sysNvidiaDrmPath = DEFAULT_NVIDIA_DRM_PATH
): boolean {
	let hasIntelGpu = false;
	let hasNvidiaGpu = false;

	try {
		if (fs.existsSync(sysNvidiaDrmPath)) {
			hasNvidiaGpu = true;
		}
	} catch {
		// Ignore sysfs permission/existence errors.
	}

	let entries: string[];
	try {
		entries = fs.readdirSync(sysPciDevicesDir);
	} catch {
		return false;
	}

	for (const dev of entries) {
		const devDir = path.join(sysPciDevicesDir, dev);
		// PCI class 0x03xxxx = Display controller (VGA 0x0300, 3D 0x0302, Display 0x0380).
		const cls = readTrimmedFile(path.join(devDir, 'class'));
		if (!cls.startsWith('0x03')) continue;
		const vendor = readTrimmedFile(path.join(devDir, 'vendor'));
		if (vendor === '0x8086') {
			hasIntelGpu = true;
		} else if (vendor === '0x10de') {
			hasNvidiaGpu = true;
		}
		if (hasIntelGpu && hasNvidiaGpu) {
			return true;
		}
	}

	return hasIntelGpu && hasNvidiaGpu;
}

export function resolveRuntimePrefsPath(userDataDir?: string): string {
	const base =
		userDataDir ||
		path.join(
			process.env.XDG_CONFIG_HOME || path.join(os.homedir(), '.config'),
			'repose-desktop'
		);
	return path.join(base, RUNTIME_PREFS_FILE);
}

export function readRuntimePrefs(userDataDir?: string): RuntimePrefs {
	const filePath = resolveRuntimePrefsPath(userDataDir);
	try {
		const raw = fs.readFileSync(filePath, 'utf8');
		const parsed = JSON.parse(raw) as Partial<RuntimePrefs>;
		const out: RuntimePrefs = {};
		if (parsed.gpuFallback === 'x11' || parsed.gpuFallback === 'software') {
			out.gpuFallback = parsed.gpuFallback;
		}
		if (typeof parsed.at === 'number' && Number.isFinite(parsed.at)) {
			out.at = parsed.at;
		}
		if (parsed.updateChannel === 'stable' || parsed.updateChannel === 'nightly') {
			out.updateChannel = parsed.updateChannel;
		}
		if (
			typeof parsed.otaLastSeq === 'number' &&
			Number.isInteger(parsed.otaLastSeq) &&
			parsed.otaLastSeq >= 0
		) {
			out.otaLastSeq = parsed.otaLastSeq;
		}
		if (typeof parsed.otaSkippedVersion === 'string' && parsed.otaSkippedVersion.trim().length > 0) {
			out.otaSkippedVersion = parsed.otaSkippedVersion.trim();
		}
		if (parsed.otaSkippedReason === 'crash' || parsed.otaSkippedReason === 'manual') {
			out.otaSkippedReason = parsed.otaSkippedReason;
		}
		if (parsed.otaLastSeqByChannel && typeof parsed.otaLastSeqByChannel === 'object') {
			const byChannel: Partial<Record<RuntimeUpdateChannel, number>> = {};
			for (const channel of ['stable', 'nightly'] as const) {
				const seq = (parsed.otaLastSeqByChannel as Record<string, unknown>)[channel];
				if (typeof seq === 'number' && Number.isInteger(seq) && seq >= 0) {
					byChannel[channel] = seq;
				}
			}
			out.otaLastSeqByChannel = byChannel;
		}
		return out;
	} catch {
		return {};
	}
}

export function writeRuntimePrefs(prefs: RuntimePrefs, userDataDir?: string): void {
	const filePath = resolveRuntimePrefsPath(userDataDir);
	try {
		fs.mkdirSync(path.dirname(filePath), { recursive: true });
		const tmp = `${filePath}.${process.pid}.tmp`;
		fs.writeFileSync(tmp, JSON.stringify(prefs, null, 2) + '\n', { mode: 0o600 });
		fs.renameSync(tmp, filePath);
	} catch {
		// Non-fatal persistence error.
	}
}

export function updateRuntimePrefs(
	patch: Partial<RuntimePrefs>,
	userDataDir?: string
): RuntimePrefs {
	const current = readRuntimePrefs(userDataDir);
	const merged: RuntimePrefs = { ...current };
	for (const [k, v] of Object.entries(patch) as Array<[keyof RuntimePrefs, unknown]>) {
		if (v === undefined) {
			delete merged[k];
		} else {
			(merged as Record<string, unknown>)[k] = v;
		}
	}
	writeRuntimePrefs(merged, userDataDir);
	return merged;
}

export function getOzoneCliPlatform(argv: readonly string[]): string | null {
	for (let i = 0; i < argv.length; i += 1) {
		const arg = argv[i];
		if (arg === '--ozone-platform' && i + 1 < argv.length) {
			return argv[i + 1].trim().toLowerCase();
		}
		if (arg.startsWith('--ozone-platform=')) {
			return arg.slice('--ozone-platform='.length).trim().toLowerCase();
		}
	}
	return null;
}

export function isRunningUnderX11(
	argv: readonly string[],
	decision: LinuxGpuDecision | null
): boolean {
	if (decision?.ozonePlatform === 'x11') return true;
	return getOzoneCliPlatform(argv) === 'x11';
}

export function hasOzoneCliFlag(argv: readonly string[]): boolean {
	for (const arg of argv) {
		if (
			arg === '--ozone-platform' ||
			arg.startsWith('--ozone-platform=') ||
			arg === '--ozone-platform-hint' ||
			arg.startsWith('--ozone-platform-hint=')
		) {
			return true;
		}
	}
	return false;
}

export function hasDisableGpuCliFlag(argv: readonly string[]): boolean {
	for (const arg of argv) {
		if (arg === '--disable-gpu') {
			return true;
		}
	}
	return false;
}

export function getGpuCompositingCliOverride(argv: readonly string[]): 'enable' | 'disable' | null {
	let override: 'enable' | 'disable' | null = null;
	for (const arg of argv) {
		if (arg === '--enable-gpu-compositing') {
			override = 'enable';
		} else if (arg === '--disable-gpu-compositing') {
			override = 'disable';
		}
	}
	return override;
}

export function resolveLinuxOzoneAndGpu(opts: {
	argv: readonly string[];
	env: NodeJS.ProcessEnv;
	isHeadless: boolean;
	savedFallback?: GpuFallbackMode | null;
	isHybridIntelNvidia: boolean;
}): LinuxGpuDecision {
	const { argv, env, isHeadless, savedFallback, isHybridIntelNvidia } = opts;

	if (isHeadless) {
		return {
			ozonePlatform: null,
			disableGpu: true,
			disableGpuCompositing: true,
			enableWaylandFeatures: false,
			reason: 'headless',
			userExplicitOzone: false,
			userExplicitGpuEnv: false
		};
	}

	const isFallbackRelaunch = argv.includes('--repose-gpu-fallback');
	const wrapperInjectedOzone = env.REPOSE_DESKTOP_WRAPPER_OZONE === '1';
	const userExplicitOzone =
		(isFallbackRelaunch || !wrapperInjectedOzone) && hasOzoneCliFlag(argv);
	const rawGpuEnv = (env.REPOSE_DESKTOP_GPU || '').trim().toLowerCase();
	const userExplicitGpuEnv =
		rawGpuEnv === 'wayland' || rawGpuEnv === 'x11' || rawGpuEnv === 'software';
	const hasWayland = Boolean(env.WAYLAND_DISPLAY);
	const hasDisplay = Boolean(env.DISPLAY);
	const cliDisableGpu = hasDisableGpuCliFlag(argv);
	const cliCompositingOverride = getGpuCompositingCliOverride(argv);
	const resolveCompositing = (disableGpu: boolean, defaultDisableCompositing = false): boolean => {
		if (disableGpu) return true;
		if (cliCompositingOverride === 'enable') return false;
		if (cliCompositingOverride === 'disable') return true;
		return defaultDisableCompositing;
	};

	if (isFallbackRelaunch) {
		const cliPlatform = getOzoneCliPlatform(argv);
		return {
			ozonePlatform:
				cliPlatform === 'x11' || cliPlatform === 'wayland'
					? cliPlatform
					: hasWayland
						? 'wayland'
						: 'x11',
			disableGpu: cliDisableGpu,
			disableGpuCompositing: resolveCompositing(cliDisableGpu),
			enableWaylandFeatures: cliPlatform === 'wayland' || (!cliPlatform && hasWayland),
			reason: cliDisableGpu ? 'relaunch_fallback_software' : 'relaunch_fallback_x11',
			userExplicitOzone: hasOzoneCliFlag(argv),
			userExplicitGpuEnv: false
		};
	}

	if (userExplicitOzone) {
		const disableGpu = cliDisableGpu || rawGpuEnv === 'software';
		return {
			ozonePlatform: null,
			disableGpu,
			disableGpuCompositing: resolveCompositing(disableGpu),
			enableWaylandFeatures: false,
			reason: 'cli_explicit_ozone',
			userExplicitOzone: true,
			userExplicitGpuEnv
		};
	}

	if (rawGpuEnv === 'wayland') {
		return {
			ozonePlatform: 'wayland',
			disableGpu: cliDisableGpu,
			disableGpuCompositing: resolveCompositing(cliDisableGpu),
			enableWaylandFeatures: true,
			reason: 'env_wayland',
			userExplicitOzone: false,
			userExplicitGpuEnv: true
		};
	}

	if (rawGpuEnv === 'x11') {
		return {
			ozonePlatform: 'x11',
			disableGpu: cliDisableGpu,
			disableGpuCompositing: resolveCompositing(cliDisableGpu),
			enableWaylandFeatures: false,
			reason: 'env_x11',
			userExplicitOzone: false,
			userExplicitGpuEnv: true
		};
	}

	if (rawGpuEnv === 'software') {
		const platform = hasWayland ? 'wayland' : 'x11';
		return {
			ozonePlatform: platform,
			disableGpu: true,
			disableGpuCompositing: true,
			enableWaylandFeatures: platform === 'wayland',
			reason: 'env_software',
			userExplicitOzone: false,
			userExplicitGpuEnv: true
		};
	}

	if (savedFallback === 'x11') {
		if (hasDisplay) {
			return {
				ozonePlatform: 'x11',
				disableGpu: cliDisableGpu,
				disableGpuCompositing: resolveCompositing(cliDisableGpu, isHybridIntelNvidia),
				enableWaylandFeatures: false,
				reason: 'saved_fallback_x11',
				userExplicitOzone: false,
				userExplicitGpuEnv: false
			};
		}
		const platform = hasWayland ? 'wayland' : 'x11';
		return {
			ozonePlatform: platform,
			disableGpu: true,
			disableGpuCompositing: true,
			enableWaylandFeatures: platform === 'wayland',
			reason: 'saved_fallback_software',
			userExplicitOzone: false,
			userExplicitGpuEnv: false
		};
	}

	if (savedFallback === 'software') {
		const platform = hasWayland ? 'wayland' : 'x11';
		return {
			ozonePlatform: platform,
			disableGpu: true,
			disableGpuCompositing: true,
			enableWaylandFeatures: platform === 'wayland',
			reason: 'saved_fallback_software',
			userExplicitOzone: false,
			userExplicitGpuEnv: false
		};
	}

	if (hasWayland && isHybridIntelNvidia) {
		if (hasDisplay) {
			return {
				ozonePlatform: 'x11',
				disableGpu: cliDisableGpu,
				disableGpuCompositing: resolveCompositing(cliDisableGpu, true),
				enableWaylandFeatures: false,
				reason: 'hybrid_intel_nvidia_xwayland',
				userExplicitOzone: false,
				userExplicitGpuEnv: false
			};
		}
		return {
			ozonePlatform: 'wayland',
			disableGpu: true,
			disableGpuCompositing: true,
			enableWaylandFeatures: true,
			reason: 'hybrid_intel_nvidia_pure_wayland_software',
			userExplicitOzone: false,
			userExplicitGpuEnv: false
		};
	}

	if (hasWayland) {
		return {
			ozonePlatform: 'wayland',
			disableGpu: cliDisableGpu,
			disableGpuCompositing: resolveCompositing(cliDisableGpu),
			enableWaylandFeatures: true,
			reason: 'wayland',
			userExplicitOzone: false,
			userExplicitGpuEnv: false
		};
	}

	return {
		ozonePlatform: 'x11',
		disableGpu: cliDisableGpu,
		disableGpuCompositing: resolveCompositing(cliDisableGpu),
		enableWaylandFeatures: false,
		reason: 'x11',
		userExplicitOzone: false,
		userExplicitGpuEnv: false
	};
}

/**
 * Strips any existing --ozone-platform* and --disable-gpu* flags and appends
 * the GPU fallback relaunch switches so a single relaunch escapes a broken GPU
 * backend cleanly.
 */
export function buildGpuFallbackRelaunchArgs(
	argv: readonly string[],
	fallback: GpuFallbackMode
): string[] {
	const filtered: string[] = [];
	const rest = argv.slice(1);
	for (let i = 0; i < rest.length; i += 1) {
		const a = rest[i];
		if (a === '--ozone-platform' || a === '--ozone-platform-hint') {
			i += 1;
			continue;
		}
		if (
			a.startsWith('--ozone-platform=') ||
			a.startsWith('--ozone-platform-hint=') ||
			a === '--disable-gpu' ||
			a === '--disable-gpu-compositing' ||
			a === '--enable-gpu-compositing' ||
			a === '--repose-gpu-fallback'
		) {
			continue;
		}
		filtered.push(a);
	}
	filtered.push('--repose-gpu-fallback');
	if (fallback === 'x11') {
		filtered.push('--ozone-platform=x11');
	} else {
		filtered.push('--disable-gpu');
	}
	return filtered;
}

/**
 * Strips flags injected by the portable Linux `repose-desktop` wrapper script
 * (`--password-store=basic`, `--no-proxy-server`, `--ozone-platform*`, `--disable-gpu*`)
 * so relaunching via `current/repose-desktop` does not duplicate or freeze stale flags.
 */
export function stripWrapperRelaunchArgs(argv: readonly string[]): string[] {
	const filtered: string[] = [];
	const rest = argv.slice(1);
	for (let i = 0; i < rest.length; i += 1) {
		const a = rest[i];
		if (a === '--ozone-platform' || a === '--ozone-platform-hint') {
			i += 1;
			continue;
		}
		if (a === '--password-store' && rest[i + 1] === 'basic') {
			i += 1;
			continue;
		}
		if (
			a === '--password-store=basic' ||
			a === '--no-proxy-server' ||
			a === '--disable-gpu' ||
			a === '--disable-gpu-compositing' ||
			a === '--repose-gpu-fallback' ||
			a.startsWith('--ozone-platform=') ||
			a.startsWith('--ozone-platform-hint=')
		) {
			continue;
		}
		filtered.push(a);
	}
	return filtered;
}

/**
 * On Linux, Electron's app.setAsDefaultProtocolClient shells out to xdg-mime
 * which prints "xdg-mime: application argument missing" on portable tarballs
 * without an installed repose-desktop.desktop entry. Only register when a
 * desktop file is actually installed.
 */
export function shouldRegisterLinuxProtocolClient(
	env: NodeJS.ProcessEnv = process.env,
	candidatePaths?: readonly string[]
): boolean {
	const paths = candidatePaths ?? [
		'/usr/share/applications/repose-desktop.desktop',
		'/usr/local/share/applications/repose-desktop.desktop',
		path.join(
			env.XDG_DATA_HOME || path.join(os.homedir(), '.local', 'share'),
			'applications',
			'repose-desktop.desktop'
		)
	];
	for (const p of paths) {
		try {
			if (fs.existsSync(p)) return true;
		} catch {
			// Ignore stat errors.
		}
	}
	return false;
}
