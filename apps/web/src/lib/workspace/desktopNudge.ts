// Visibility rules, copy, OS-aware CTA labels, and localStorage persistence
// for the Web Workspace corner nudge toward Repose Desktop. Pure functions
// with no browser globals assumed so WorkspaceShell, /design/desktop-nudge,
// and unit tests share one set of rules.

import { parseMachineSlug, type DesktopOs } from '$lib/desktopDownload';
import type { WorkspaceHostKind } from './host';

/** One key per browser, independent of Dashboard's `repose-onboarding`. */
export const DESKTOP_NUDGE_KEY = 'repose-workspace-desktop-nudge';

export const DESKTOP_NUDGE_TITLE = 'Get Repose Desktop';

export const DESKTOP_NUDGE_COPY =
	'Open localhost ports, let agents use your Chrome, and get native alerts.';

type Reads = Pick<Storage, 'getItem'>;
type Writes = Pick<Storage, 'setItem'>;

export interface DesktopNudgeContext {
	readonly isHosted: boolean;
	readonly hostKind: WorkspaceHostKind;
	readonly hasDesktopBridge?: boolean;
	readonly os: DesktopOs | undefined;
	readonly initialized: boolean;
	readonly machineCount: number;
	readonly dismissed?: boolean;
	readonly paused?: boolean;
}

/** True when Electron's preload bridge is attached to the window object. */
export function hasDesktopBridgeGlobal(
	win: unknown = typeof window !== 'undefined' ? window : undefined
): boolean {
	if (!win || typeof win !== 'object') return false;
	try {
		return Boolean((win as { __REPOSE_DESKTOP__?: unknown }).__REPOSE_DESKTOP__);
	} catch {
		return false;
	}
}

/** Reads whether this browser has dismissed the Web Workspace Desktop nudge. */
export function readDesktopNudgeDismissed(storage: Reads | undefined): boolean {
	try {
		const raw = storage?.getItem(DESKTOP_NUDGE_KEY);
		if (!raw) return false;
		if (raw === '1' || raw === 'true') return true;
		const parsed: unknown = JSON.parse(raw);
		if (parsed === true) return true;
		if (parsed && typeof parsed === 'object') {
			return (parsed as Record<string, unknown>).dismissed === true;
		}
		return false;
	} catch {
		return false;
	}
}

/** Persists dismissal. Blocked storage keeps dismissal in memory for the open tab. */
export function writeDesktopNudgeDismissed(storage: Writes | undefined): void {
	try {
		storage?.setItem(DESKTOP_NUDGE_KEY, '1');
	} catch {
		// Private browsing or blocked storage policy: safe no-op.
	}
}

/** OS-aware primary CTA label matching Dashboard's `workspace-nudge` card. */
export function desktopNudgeCtaLabel(os: DesktopOs): string {
	if (os === 'linux-x64') return 'Install for Linux';
	if (os === 'macos-arm64' || os === 'macos-x64') return 'Download for Mac';
	return 'Download Desktop';
}

/**
 * Builds `/download` href, carrying `?machine=<slug>` when a valid machine slug
 * is active so `/download` can offer a direct return link.
 */
export function desktopNudgeHref(slug?: string | null, basePath = '/download'): string {
	const valid = parseMachineSlug(slug);
	return valid ? `${basePath}?machine=${encodeURIComponent(valid)}` : basePath;
}

/** Pure visibility predicate for the Web Workspace Desktop corner nudge. */
export function shouldShowDesktopNudge(ctx: DesktopNudgeContext): boolean {
	if (ctx.isHosted !== true) return false;
	if (ctx.hostKind === 'desktop') return false;
	if (ctx.hasDesktopBridge === true) return false;
	if (!ctx.os || ctx.os === 'other') return false;
	if (ctx.initialized !== true) return false;
	if (!(ctx.machineCount > 0)) return false;
	if (ctx.dismissed === true) return false;
	if (ctx.paused === true) return false;
	return true;
}
