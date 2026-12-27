import { describe, expect, it } from 'vitest';
import type { HostDesktopUpdateStatus } from './host';
import {
	compareVersions,
	formatBytes,
	formatChecked,
	otherVersions,
	railNotice,
	railSeenKey,
	showsChannel,
	skippedIsInstalled,
	updateView
} from './desktopUpdates';

const NOW = Date.UTC(2026, 11, 18, 12, 0, 0);

function status(patch: Partial<HostDesktopUpdateStatus> = {}): HostDesktopUpdateStatus {
	return {
		phase: 'idle',
		channel: 'stable',
		currentVersion: '0.9.2',
		installMode: 'portable',
		selfUpdatable: true,
		...patch
	};
}

const installed = (...versions: string[]) =>
	versions.map((version) => ({ version, current: false, previous: false }));

describe('compareVersions', () => {
	it('orders releases, prereleases and nightly builds like the updater does', () => {
		expect(compareVersions('0.9.3', '0.9.2')).toBeGreaterThan(0);
		expect(compareVersions('0.10.0', '0.9.9')).toBeGreaterThan(0);
		expect(compareVersions('v0.9.2', '0.9.2')).toBe(0);
		expect(compareVersions('0.10.0-nightly.5', '0.10.0')).toBeLessThan(0);
		expect(compareVersions('0.10.0-nightly.20261217', '0.10.0-nightly.20261216')).toBeGreaterThan(
			0
		);
		expect(compareVersions('0.10.0-nightly.5', '0.9.2')).toBeGreaterThan(0);
	});
});

describe('formatters', () => {
	it('gives sizes and check times in the units a person reads', () => {
		expect(formatBytes(96 * 1024 * 1024)).toBe('96 MB');
		expect(formatBytes(1536 * 1024 * 1024)).toBe('1.5 GB');
		expect(formatBytes(2048)).toBe('2 KB');
		expect(formatChecked(NOW - 20_000, NOW)).toBe('just now');
		expect(formatChecked(NOW - 3 * 60_000, NOW)).toBe('3 minutes ago');
		expect(formatChecked(NOW - 60 * 60_000, NOW)).toBe('1 hour ago');
		expect(formatChecked(NOW - 30 * 3_600_000, NOW)).toBe('yesterday');
		expect(formatChecked(NOW + 5_000, NOW)).toBe('just now');
	});
});

describe('updateView', () => {
	it('offers a check and nothing else before the first one and when up to date', () => {
		for (const phase of ['idle', 'up-to-date'] as const) {
			const view = updateView(status({ phase, checkedAt: NOW - 60_000 }), NOW);
			expect(view.button).toMatchObject({ action: 'check', primary: false, busy: false });
			expect(view.tone).toBe('none');
			expect(view.command).toBeNull();
			expect(view.progress).toBeNull();
		}
		expect(updateView(status(), NOW).line).toBeNull();
		expect(updateView(status({ phase: 'up-to-date' }), NOW).line).not.toBeNull();
	});

	it('shows a busy button with no action while checking', () => {
		const view = updateView(status({ phase: 'checking' }), NOW);
		expect(view.button?.busy).toBe(true);
		expect(view.button?.action).toBeUndefined();
	});

	it('shows progress and no button while downloading', () => {
		const view = updateView(
			status({
				phase: 'downloading',
				latestVersion: '0.9.3',
				progressPct: 41.6,
				assetSize: 96 * 1024 * 1024
			}),
			NOW
		);
		expect(view.button).toBeNull();
		expect(view.progress?.pct).toBe(42);
		expect(view.progress?.detail).toContain('96 MB');
		expect(view.line).toContain('0.9.3');
		expect(
			updateView(status({ phase: 'downloading', latestVersion: '0.9.3', progressPct: 140 }), NOW)
				.progress?.pct
		).toBe(100);
	});

	it('makes the restart the one primary action when a build is ready, upward or downward', () => {
		const up = updateView(status({ phase: 'ready', latestVersion: '0.9.3' }), NOW);
		expect(up.button).toMatchObject({ action: 'apply', primary: true });
		const down = updateView(
			status({ phase: 'ready', currentVersion: '0.10.0-nightly.5', latestVersion: '0.9.2' }),
			NOW
		);
		expect(down.button).toMatchObject({ action: 'apply', primary: true });
		expect(down.button?.label).not.toBe(up.button?.label);
	});

	it('gives a package install its exact command and no button', () => {
		for (const [installMode, upgradeHint] of [
			['pacman', 'yay -Syu repose-desktop-bin'],
			['apt', 'sudo apt update && sudo apt upgrade repose-desktop'],
			['rpm', 'sudo dnf upgrade repose-desktop'],
			['homebrew', 'brew upgrade --cask repose-desktop']
		]) {
			const view = updateView(
				status({
					phase: 'available',
					latestVersion: '0.9.3',
					installMode,
					selfUpdatable: false,
					upgradeHint
				}),
				NOW
			);
			expect(view.command).toBe(upgradeHint);
			expect(view.button).toBeNull();
		}
	});

	it('sends an unsigned macOS or unknown install to the release page, never a prose hint as a command', () => {
		for (const installMode of ['dmg', 'unknown']) {
			const view = updateView(
				status({
					phase: 'available',
					latestVersion: '0.9.3',
					installMode,
					selfUpdatable: false,
					upgradeHint: 'Download the latest release from GitHub Releases'
				}),
				NOW
			);
			expect(view.command).toBeNull();
			expect(view.button?.action).toBe('open-release');
		}
	});

	it('explains a crash rollback as attention and a manual step back as plain fact', () => {
		const crash = updateView(
			status({
				phase: 'available',
				latestVersion: '0.9.3',
				skippedVersion: '0.9.3',
				skippedReason: 'crash'
			}),
			NOW
		);
		expect(crash.tone).toBe('warn');
		expect(crash.button?.action).toBe('retry-skipped');
		expect(crash.line).toContain('0.9.3');
		expect(crash.line).toContain('0.9.2');

		const manual = updateView(
			status({ phase: 'idle', skippedVersion: '0.9.3', skippedReason: 'manual' }),
			NOW
		);
		expect(manual.tone).toBe('none');
		expect(manual.button?.action).toBe('retry-skipped');
	});

	it('words each failure from its code and never shows the raw error', () => {
		const raw = 'HTTP 503 fetching /Heracraft/repose-desktop/releases/download/x/manifest.json';
		const codes = ['network', 'verification', 'install', 'failed', undefined] as const;
		const lines = codes.map((errorCode) => {
			const view = updateView(status({ phase: 'error', error: raw, errorCode }), NOW);
			expect(view.tone).toBe('err');
			expect(view.button?.action).toBe('check');
			expect(view.line).not.toContain('HTTP');
			return view.line;
		});
		expect(new Set(lines).size).toBe(4);
	});
});

describe('railNotice', () => {
	it('stays silent when idle, checking, up to date, or when a check failed', () => {
		expect(railNotice(null, null)).toBeNull();
		for (const phase of ['idle', 'checking', 'up-to-date'] as const) {
			expect(railNotice(status({ phase }), null)).toBeNull();
		}
		expect(railNotice(status({ phase: 'error', errorCode: 'network' }), null)).toBeNull();
		expect(
			railNotice(status({ phase: 'error', errorCode: 'network', latestVersion: '0.9.2' }), null)
		).toBeNull();
	});

	it('reports a download, restarts from the ready row, and opens the dialog for the rest', () => {
		const downloading = railNotice(
			status({ phase: 'downloading', latestVersion: '0.9.3', progressPct: 42 }),
			null
		);
		expect(downloading).toMatchObject({
			kind: 'downloading',
			pct: 42,
			action: 'open',
			tone: 'none'
		});

		const ready = railNotice(status({ phase: 'ready', latestVersion: '0.9.3' }), null);
		expect(ready).toMatchObject({ kind: 'ready', action: 'apply', meta: '0.9.3', tone: 'none' });

		const failed = railNotice(
			status({ phase: 'error', errorCode: 'verification', latestVersion: '0.9.3' }),
			null
		);
		expect(failed).toMatchObject({ kind: 'failed', action: 'open', tone: 'err' });
	});

	it('drops the notices a person cannot act on from the rail once the dialog has shown them', () => {
		const available = status({
			phase: 'available',
			latestVersion: '0.9.3',
			installMode: 'pacman',
			selfUpdatable: false
		});
		const key = railSeenKey(available);
		expect(railNotice(available, null)).toMatchObject({ kind: 'available', action: 'open' });
		expect(railNotice(available, key)).toBeNull();
		// A newer version is a new notice.
		expect(railNotice({ ...available, latestVersion: '0.9.4' }, key)?.kind).toBe('available');

		const rolledBack = status({ skippedVersion: '0.9.3', skippedReason: 'crash' });
		expect(railNotice(rolledBack, null)).toMatchObject({ kind: 'rolled-back', tone: 'warn' });
		expect(railNotice(rolledBack, railSeenKey(rolledBack))).toBeNull();
		// Going back by hand was the user's own act: nothing to announce.
		expect(
			railNotice(status({ skippedVersion: '0.9.3', skippedReason: 'manual' }), null)
		).toBeNull();
		// A ready update is never dismissed.
		expect(railSeenKey(status({ phase: 'ready', latestVersion: '0.9.3' }))).toBeNull();
	});
});

describe('otherVersions', () => {
	it('lists nothing when the running build is the only one', () => {
		expect(otherVersions(status())).toEqual([]);
		expect(otherVersions(status({ installedVersions: installed('0.9.2') }))).toEqual([]);
	});

	it('offers every build but the running one, newest first as the host reports them', () => {
		expect(
			otherVersions(status({ installedVersions: installed('0.9.2', '0.9.1', '0.9.0') }))
		).toEqual(['0.9.1', '0.9.0']);
	});

	it('leaves the waiting build and the crashed build to the status block', () => {
		expect(
			otherVersions(
				status({
					phase: 'ready',
					latestVersion: '0.9.3',
					installedVersions: installed('0.9.3', '0.9.2', '0.9.1')
				})
			)
		).toEqual(['0.9.1']);

		const crashed = status({
			skippedVersion: '0.9.3',
			skippedReason: 'crash',
			installedVersions: installed('0.9.3', '0.9.2', '0.9.1')
		});
		expect(otherVersions(crashed)).toEqual(['0.9.1']);
		expect(skippedIsInstalled(crashed)).toBe(true);
		expect(skippedIsInstalled(status({ skippedVersion: '0.9.3' }))).toBe(false);

		// A build the user stepped back from stays a choice.
		expect(
			otherVersions(
				status({
					skippedVersion: '0.9.3',
					skippedReason: 'manual',
					installedVersions: installed('0.9.3', '0.9.2')
				})
			)
		).toEqual(['0.9.3']);
	});
});

describe('showsChannel', () => {
	it('hides the channel only where a package manager owns it', () => {
		expect(showsChannel(status())).toBe(true);
		expect(showsChannel(status({ installMode: 'dmg', selfUpdatable: true }))).toBe(true);
		expect(showsChannel(status({ installMode: 'dmg', selfUpdatable: false }))).toBe(true);
		expect(showsChannel(status({ installMode: 'unknown', selfUpdatable: false }))).toBe(true);
		for (const installMode of ['pacman', 'apt', 'rpm', 'homebrew']) {
			expect(showsChannel(status({ installMode, selfUpdatable: false }))).toBe(false);
		}
	});
});
