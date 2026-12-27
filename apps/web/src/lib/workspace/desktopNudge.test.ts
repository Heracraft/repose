import { describe, expect, it } from 'vitest';
import {
	DESKTOP_NUDGE_COPY,
	DESKTOP_NUDGE_KEY,
	DESKTOP_NUDGE_TITLE,
	desktopNudgeCtaLabel,
	desktopNudgeHref,
	hasDesktopBridgeGlobal,
	readDesktopNudgeDismissed,
	shouldShowDesktopNudge,
	writeDesktopNudgeDismissed,
	type DesktopNudgeContext
} from './desktopNudge';

function baseContext(overrides: Partial<DesktopNudgeContext> = {}): DesktopNudgeContext {
	return {
		isHosted: true,
		hostKind: 'web',
		hasDesktopBridge: false,
		os: 'macos-arm64',
		initialized: true,
		machineCount: 1,
		dismissed: false,
		paused: false,
		...overrides
	};
}

describe('desktopNudge pure logic', () => {
	describe('constants & copy', () => {
		it('uses an independent storage key and plain human copy free of em dashes', () => {
			expect(DESKTOP_NUDGE_KEY).toBe('repose-workspace-desktop-nudge');
			expect(DESKTOP_NUDGE_TITLE).toBe('Get Repose Desktop');
			expect(DESKTOP_NUDGE_COPY).toBe(
				'Open localhost ports, let agents use your Chrome, and get native alerts.'
			);
			expect(DESKTOP_NUDGE_COPY).not.toContain('—');
			expect(DESKTOP_NUDGE_COPY).toContain('localhost');
			expect(DESKTOP_NUDGE_COPY).toContain('Chrome');
		});
	});

	describe('readDesktopNudgeDismissed / writeDesktopNudgeDismissed', () => {
		it('round-trips dismissal in standard storage', () => {
			const map = new Map<string, string>();
			const storage = {
				getItem: (k: string) => map.get(k) ?? null,
				setItem: (k: string, v: string) => {
					map.set(k, v);
				}
			};
			expect(readDesktopNudgeDismissed(storage)).toBe(false);
			writeDesktopNudgeDismissed(storage);
			expect(map.get(DESKTOP_NUDGE_KEY)).toBe('1');
			expect(readDesktopNudgeDismissed(storage)).toBe(true);
		});

		it('accepts boolean true and JSON object representations and rejects garbage', () => {
			expect(readDesktopNudgeDismissed({ getItem: () => 'true' })).toBe(true);
			expect(readDesktopNudgeDismissed({ getItem: () => '{"dismissed":true}' })).toBe(true);
			expect(readDesktopNudgeDismissed({ getItem: () => '{"dismissed":false}' })).toBe(false);
			expect(readDesktopNudgeDismissed({ getItem: () => '0' })).toBe(false);
			expect(readDesktopNudgeDismissed({ getItem: () => 'not-json' })).toBe(false);
			expect(readDesktopNudgeDismissed(undefined)).toBe(false);
		});

		it('handles throwing storage gracefully without crashing', () => {
			const blocked = {
				getItem: (): string | null => {
					throw new DOMException('Blocked', 'SecurityError');
				},
				setItem: (): void => {
					throw new DOMException('Quota exceeded', 'QuotaExceededError');
				}
			};
			expect(readDesktopNudgeDismissed(blocked)).toBe(false);
			expect(() => writeDesktopNudgeDismissed(blocked)).not.toThrow();
			expect(() => writeDesktopNudgeDismissed(undefined)).not.toThrow();
		});
	});

	describe('desktopNudgeCtaLabel', () => {
		it('returns OS-specific labels matching Dashboard onboarding', () => {
			expect(desktopNudgeCtaLabel('macos-arm64')).toBe('Download for Mac');
			expect(desktopNudgeCtaLabel('macos-x64')).toBe('Download for Mac');
			expect(desktopNudgeCtaLabel('linux-x64')).toBe('Install for Linux');
			expect(desktopNudgeCtaLabel('other')).toBe('Download Desktop');
		});
	});

	describe('desktopNudgeHref', () => {
		it('appends ?machine=<slug> when given a valid machine slug', () => {
			expect(desktopNudgeHref('acme-api')).toBe('/download?machine=acme-api');
			expect(desktopNudgeHref('  billing-worker  ', '/app/download')).toBe(
				'/app/download?machine=billing-worker'
			);
		});

		it('omits query parameter when slug is empty or invalid', () => {
			expect(desktopNudgeHref()).toBe('/download');
			expect(desktopNudgeHref('')).toBe('/download');
			expect(desktopNudgeHref('   ')).toBe('/download');
			expect(desktopNudgeHref('../evil')).toBe('/download');
			expect(desktopNudgeHref('UPPERCASE')).toBe('/download');
		});
	});

	describe('hasDesktopBridgeGlobal', () => {
		it('detects __REPOSE_DESKTOP__ safely', () => {
			expect(hasDesktopBridgeGlobal(undefined)).toBe(false);
			expect(hasDesktopBridgeGlobal({})).toBe(false);
			expect(hasDesktopBridgeGlobal({ __REPOSE_DESKTOP__: null })).toBe(false);
			expect(hasDesktopBridgeGlobal({ __REPOSE_DESKTOP__: { info: {} } })).toBe(true);
		});
	});

	describe('shouldShowDesktopNudge', () => {
		it('shows on hosted web Workspace for macOS and Linux x64 once initialized with machines', () => {
			expect(shouldShowDesktopNudge(baseContext({ os: 'macos-arm64' }))).toBe(true);
			expect(shouldShowDesktopNudge(baseContext({ os: 'macos-x64' }))).toBe(true);
			expect(shouldShowDesktopNudge(baseContext({ os: 'linux-x64' }))).toBe(true);
		});

		it('hides when not hosted (local daemon mode)', () => {
			expect(shouldShowDesktopNudge(baseContext({ isHosted: false }))).toBe(false);
		});

		it('hides inside Electron Desktop host or when desktop bridge is present', () => {
			expect(shouldShowDesktopNudge(baseContext({ hostKind: 'desktop' }))).toBe(false);
			expect(shouldShowDesktopNudge(baseContext({ hasDesktopBridge: true }))).toBe(false);
		});

		it('hides on unsupported platforms (mobile, Windows, ARM Linux) and before OS detection', () => {
			expect(shouldShowDesktopNudge(baseContext({ os: 'other' }))).toBe(false);
			expect(shouldShowDesktopNudge(baseContext({ os: undefined }))).toBe(false);
		});

		it('hides before Workspace initialization or when user has zero machines', () => {
			expect(shouldShowDesktopNudge(baseContext({ initialized: false }))).toBe(false);
			expect(shouldShowDesktopNudge(baseContext({ machineCount: 0 }))).toBe(false);
			expect(shouldShowDesktopNudge(baseContext({ machineCount: -1 }))).toBe(false);
		});

		it('hides when dismissed or paused by an open inspector, beside pane, or modal', () => {
			expect(shouldShowDesktopNudge(baseContext({ dismissed: true }))).toBe(false);
			expect(shouldShowDesktopNudge(baseContext({ paused: true }))).toBe(false);
		});
	});
});
