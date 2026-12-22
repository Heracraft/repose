/**
 * What the Updates & version dialog and the rail row say for a host update
 * status. Pure: no host, no DOM, no clock of its own, so every state has a
 * test. The words here are the only place update copy lives.
 */
import type { HostDesktopUpdateStatus, HostInstalledVersion } from './host';

export type UpdateActionKind = 'check' | 'apply' | 'retry-skipped' | 'open-release';

export interface UpdateButton {
	label: string;
	/** Absent while the button only reports work in flight. */
	action?: UpdateActionKind;
	primary: boolean;
	busy: boolean;
}

export interface UpdateView {
	line: string | null;
	tone: 'none' | 'warn' | 'err';
	button: UpdateButton | null;
	/** The package manager command to copy. */
	command: string | null;
	progress: { pct: number; detail: string } | null;
}

export interface RailNotice {
	kind: 'downloading' | 'ready' | 'available' | 'rolled-back' | 'failed';
	label: string;
	/** The version or percentage at the row's end. */
	meta: string | null;
	tone: 'none' | 'warn' | 'err';
	pct: number | null;
	/** `apply` restarts into the update; `open` opens the dialog. */
	action: 'apply' | 'open';
	/** What opening the dialog marks as seen, so the row does not come back for it. */
	seenKey: string | null;
}

const PACKAGE_MANAGERS = new Set(['pacman', 'apt', 'rpm', 'homebrew']);

function parseVersion(raw: string): { core: number[]; pre: string[] } | null {
	const [core, ...rest] = raw.trim().replace(/^v/, '').split('-');
	const nums = core.split('.').map(Number);
	if (nums.length < 2 || nums.length > 3 || nums.some((n) => !Number.isInteger(n))) return null;
	while (nums.length < 3) nums.push(0);
	return { core: nums, pre: rest.length > 0 ? rest.join('-').split('.') : [] };
}

/** Semver order with prerelease tags, matching the host's own comparison. */
export function compareVersions(a: string, b: string): number {
	const pa = parseVersion(a);
	const pb = parseVersion(b);
	if (!pa || !pb) return a.localeCompare(b);
	for (let i = 0; i < 3; i += 1) {
		if (pa.core[i] !== pb.core[i]) return pa.core[i] > pb.core[i] ? 1 : -1;
	}
	if (pa.pre.length === 0 || pb.pre.length === 0) {
		return pa.pre.length === pb.pre.length ? 0 : pa.pre.length === 0 ? 1 : -1;
	}
	for (let i = 0; i < Math.max(pa.pre.length, pb.pre.length); i += 1) {
		const x = pa.pre[i];
		const y = pb.pre[i];
		if (x === undefined) return -1;
		if (y === undefined) return 1;
		if (x === y) continue;
		const xNum = /^\d+$/.test(x);
		const yNum = /^\d+$/.test(y);
		if (xNum && yNum) return Number(x) > Number(y) ? 1 : -1;
		if (xNum !== yNum) return xNum ? -1 : 1;
		return x < y ? -1 : 1;
	}
	return 0;
}

export function formatBytes(bytes: number): string {
	const mb = bytes / (1024 * 1024);
	if (mb >= 1024) return `${(mb / 1024).toFixed(1)} GB`;
	if (mb >= 1) return `${Math.round(mb)} MB`;
	return `${Math.max(1, Math.round(bytes / 1024))} KB`;
}

export function formatChecked(checkedAt: number, now: number): string {
	const minutes = Math.floor(Math.max(0, now - checkedAt) / 60_000);
	if (minutes < 1) return 'just now';
	if (minutes < 60) return minutes === 1 ? '1 minute ago' : `${minutes} minutes ago`;
	const hours = Math.floor(minutes / 60);
	if (hours < 24) return hours === 1 ? '1 hour ago' : `${hours} hours ago`;
	const days = Math.floor(hours / 24);
	return days === 1 ? 'yesterday' : `${days} days ago`;
}

export function isPackageManaged(status: HostDesktopUpdateStatus): boolean {
	return !status.selfUpdatable && PACKAGE_MANAGERS.has(status.installMode);
}

/** A package tracks its own channel, so the choice is offered everywhere else. */
export function showsChannel(status: HostDesktopUpdateStatus): boolean {
	return !isPackageManaged(status);
}

function isLower(status: HostDesktopUpdateStatus): boolean {
	return Boolean(
		status.latestVersion && compareVersions(status.latestVersion, status.currentVersion) < 0
	);
}

function errorLine(status: HostDesktopUpdateStatus): string {
	switch (status.errorCode) {
		case 'network':
			return "Couldn't get the update from GitHub.";
		case 'verification':
			return "This update failed its security check and wasn't installed.";
		case 'install':
			return "Couldn't install the update after downloading it.";
		default:
			return "The update didn't finish.";
	}
}

const CHECK: UpdateButton = {
	label: 'Check for updates',
	action: 'check',
	primary: false,
	busy: false
};

export function updateView(status: HostDesktopUpdateStatus, now: number): UpdateView {
	const base: UpdateView = {
		line: null,
		tone: 'none',
		button: null,
		command: null,
		progress: null
	};
	const latest = status.latestVersion;
	const lower = isLower(status);

	if (status.phase === 'downloading' && latest) {
		const pct = Math.min(100, Math.max(0, Math.round(status.progressPct ?? 0)));
		return {
			...base,
			line: `Downloading ${latest}`,
			progress: {
				pct,
				detail: status.assetSize ? `${pct}% of ${formatBytes(status.assetSize)}` : `${pct}%`
			}
		};
	}

	if (status.phase === 'ready' && latest) {
		return {
			...base,
			line: lower ? `You can switch to ${latest}.` : `You can update to ${latest}.`,
			button: {
				label: lower ? 'Restart to switch' : 'Restart to update',
				action: 'apply',
				primary: true,
				busy: false
			}
		};
	}

	if (status.phase === 'checking') {
		return { ...base, button: { label: 'Checking…', primary: false, busy: true } };
	}

	if (status.phase === 'error') {
		return {
			...base,
			line: errorLine(status),
			tone: 'err',
			button: { label: 'Try again', action: 'check', primary: false, busy: false }
		};
	}

	if (status.phase === 'available' && latest && !status.selfUpdatable) {
		if (isPackageManaged(status) && status.upgradeHint) {
			return { ...base, line: `Run this to get ${latest}:`, command: status.upgradeHint };
		}
		return {
			...base,
			line: lower ? `You can switch to ${latest}.` : `You can update to ${latest}.`,
			button: { label: 'Download from GitHub', action: 'open-release', primary: false, busy: false }
		};
	}

	const skipped = status.skippedVersion;
	if (skipped) {
		if (status.skippedReason === 'manual') {
			return {
				...base,
				line: `You went back from ${skipped}. The next release installs as usual.`,
				button: {
					label: `Update to ${skipped}`,
					action: 'retry-skipped',
					primary: false,
					busy: false
				}
			};
		}
		return {
			...base,
			line: `${skipped} failed to start twice, so you're back on ${status.currentVersion}.`,
			tone: 'warn',
			button: {
				label: `Try ${skipped} again`,
				action: 'retry-skipped',
				primary: false,
				busy: false
			}
		};
	}

	if (status.phase === 'available' && latest) {
		return {
			...base,
			line: `You can update to ${latest}.`,
			button: { label: 'Download from GitHub', action: 'open-release', primary: false, busy: false }
		};
	}

	if (status.phase === 'up-to-date') {
		return {
			...base,
			line: status.checkedAt
				? `You're up to date. Checked ${formatChecked(status.checkedAt, now)}.`
				: "You're up to date.",
			button: CHECK
		};
	}

	return { ...base, button: CHECK };
}

/**
 * The one line the rail shows, or `null` when nothing wants the user. A failed
 * check says nothing here: a laptop without a network is not news.
 */
export function railNotice(
	status: HostDesktopUpdateStatus | null,
	seenKey: string | null
): RailNotice | null {
	if (!status) return null;
	const latest = status.latestVersion ?? null;
	const base = { meta: latest, tone: 'none' as const, pct: null, seenKey: null };

	if (status.phase === 'downloading' && latest) {
		const pct = Math.min(100, Math.max(0, Math.round(status.progressPct ?? 0)));
		return {
			...base,
			kind: 'downloading',
			label: `Downloading ${latest}`,
			meta: `${pct}%`,
			pct,
			action: 'open'
		};
	}
	if (status.phase === 'ready' && latest) {
		return {
			...base,
			kind: 'ready',
			label: isLower(status) ? 'Restart to switch' : 'Restart to update',
			action: 'apply'
		};
	}
	if (
		status.phase === 'error' &&
		status.selfUpdatable &&
		latest &&
		latest !== status.currentVersion
	) {
		return {
			...base,
			kind: 'failed',
			label: 'Update failed',
			meta: null,
			tone: 'err',
			action: 'open'
		};
	}
	if (status.phase === 'available' && latest && !status.selfUpdatable) {
		const key = `available:${latest}`;
		if (key === seenKey) return null;
		return { ...base, kind: 'available', label: 'Update available', action: 'open', seenKey: key };
	}
	if (status.skippedVersion && status.skippedReason !== 'manual') {
		const key = `rolled-back:${status.skippedVersion}`;
		if (key === seenKey) return null;
		return {
			...base,
			kind: 'rolled-back',
			label: `Back on ${status.currentVersion}`,
			meta: null,
			tone: 'warn',
			action: 'open',
			seenKey: key
		};
	}
	return null;
}

/** The key `railNotice` would attach for this status, whether or not it is already seen. */
export function railSeenKey(status: HostDesktopUpdateStatus | null): string | null {
	return railNotice(status, null)?.seenKey ?? null;
}

/**
 * The other builds a portable install holds, newest first: each one the user
 * can restart on in one click. The running build is the dialog's heading, and
 * the build waiting for a restart and the build that crash-rolled back are
 * the status block's, so every version and every action appears once.
 */
export function otherVersions(status: HostDesktopUpdateStatus): string[] {
	const installed: readonly HostInstalledVersion[] = status.installedVersions ?? [];
	const waiting = status.phase === 'ready' ? status.latestVersion : undefined;
	const failed = status.skippedReason !== 'manual' ? status.skippedVersion : undefined;
	return installed
		.map((build) => build.version)
		.filter(
			(version) => version !== status.currentVersion && version !== waiting && version !== failed
		);
}

/**
 * How the status block's retry reaches the skipped build: a restart when it
 * is still on disk, a fresh download when it is not.
 */
export function skippedIsInstalled(status: HostDesktopUpdateStatus): boolean {
	return Boolean(
		status.skippedVersion &&
		status.installedVersions?.some((build) => build.version === status.skippedVersion)
	);
}
