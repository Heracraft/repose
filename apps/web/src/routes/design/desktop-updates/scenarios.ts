// Sample update statuses, one per state the desktop shell can report
// (apps/desktop/src/main/ota/updater.ts). Each is a shape the updater emits.
import type { HostDesktopUpdateStatus } from '$lib/workspace/host';

export const SCENARIOS = [
	'up-to-date',
	'checking',
	'downloading',
	'ready',
	'available-pacman',
	'available-homebrew',
	'available-dmg',
	'rollback',
	'error',
	'nightly-versions'
] as const;

export type Scenario = (typeof SCENARIOS)[number];

export function parseScenario(raw: string | null): Scenario | null {
	return (SCENARIOS as readonly string[]).includes(raw ?? '') ? (raw as Scenario) : null;
}

const NOTES = 'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.9.3';
const MB = 1024 * 1024;

const portable = {
	channel: 'stable',
	currentVersion: '0.9.2',
	installMode: 'portable',
	selfUpdatable: true,
	daemonVersion: '0.9.2',
	previousVersion: '0.9.1',
	installedVersions: [
		{ version: '0.9.2', current: true, previous: false },
		{ version: '0.9.1', current: false, previous: true },
		{ version: '0.9.0', current: false, previous: false }
	]
} satisfies Partial<HostDesktopUpdateStatus>;

const next = {
	latestVersion: '0.9.3',
	releaseUrl: NOTES,
	publishedAt: '2026-12-16T20:00:00Z',
	assetSize: 96 * MB
} satisfies Partial<HostDesktopUpdateStatus>;

export function scenarioStatus(scenario: Scenario, now: number): HostDesktopUpdateStatus {
	const checkedAt = now - 3 * 60_000;
	switch (scenario) {
		case 'up-to-date':
			return {
				...portable,
				phase: 'up-to-date',
				latestVersion: '0.9.2',
				releaseUrl: NOTES.replace('0.9.3', '0.9.2'),
				publishedAt: '2026-12-09T18:30:00Z',
				checkedAt
			};
		case 'checking':
			return { ...portable, phase: 'checking' };
		case 'downloading':
			return { ...portable, ...next, phase: 'downloading', progressPct: 42 };
		case 'ready':
			return {
				...portable,
				...next,
				phase: 'ready',
				progressPct: 100,
				checkedAt,
				previousVersion: '0.9.2',
				installedVersions: [
					{ version: '0.9.3', current: true, previous: false },
					{ version: '0.9.2', current: false, previous: true },
					{ version: '0.9.1', current: false, previous: false },
					{ version: '0.9.0', current: false, previous: false }
				]
			};
		case 'available-pacman':
			return {
				...next,
				phase: 'available',
				channel: 'stable',
				currentVersion: '0.9.2',
				installMode: 'pacman',
				selfUpdatable: false,
				upgradeHint: 'yay -Syu repose-desktop-bin',
				checkedAt
			};
		case 'available-homebrew':
			return {
				...next,
				phase: 'available',
				channel: 'stable',
				currentVersion: '0.9.2',
				installMode: 'homebrew',
				selfUpdatable: false,
				upgradeHint: 'brew upgrade --cask repose-desktop',
				checkedAt
			};
		case 'available-dmg':
			return {
				...next,
				phase: 'available',
				channel: 'stable',
				currentVersion: '0.9.2',
				installMode: 'dmg',
				selfUpdatable: false,
				upgradeHint: 'Download the latest release from GitHub Releases',
				checkedAt
			};
		case 'rollback':
			return {
				...portable,
				...next,
				phase: 'available',
				checkedAt,
				skippedVersion: '0.9.3',
				skippedReason: 'crash',
				installedVersions: [
					{ version: '0.9.3', current: false, previous: false },
					{ version: '0.9.2', current: true, previous: false },
					{ version: '0.9.1', current: false, previous: true },
					{ version: '0.9.0', current: false, previous: false }
				]
			};
		case 'error':
			return {
				...portable,
				phase: 'error',
				error:
					'HTTP 503 fetching /Heracraft/repose-desktop/releases/download/desktop-stable/manifest.json',
				errorCode: 'network',
				checkedAt: now
			};
		case 'nightly-versions':
			return {
				phase: 'up-to-date',
				channel: 'nightly',
				currentVersion: '0.10.0-nightly.20261217',
				latestVersion: '0.10.0-nightly.20261217',
				releaseUrl: 'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-nightly',
				publishedAt: '2026-12-17T03:10:00Z',
				installMode: 'portable',
				selfUpdatable: true,
				daemonVersion: '0.10.0-nightly.20261217',
				checkedAt,
				previousVersion: '0.10.0-nightly.20261216',
				installedVersions: [
					{ version: '0.10.0-nightly.20261217', current: true, previous: false },
					{ version: '0.10.0-nightly.20261216', current: false, previous: true },
					{ version: '0.10.0-nightly.20261215', current: false, previous: false },
					{ version: '0.10.0-nightly.20261214', current: false, previous: false },
					{ version: '0.9.2', current: false, previous: false }
				]
			};
	}
}
