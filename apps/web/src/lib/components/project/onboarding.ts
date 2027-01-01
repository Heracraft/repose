// The onboarding overlay's state (OnboardingOverlay.svelte, DECISIONS I-2589;
// I-2611 adds the quick-start mention, which has no state of its own):
// which mode a project's Overview opens it in, which step it shows, and what
// this browser has already dismissed. Plain functions, so the page, the dev
// preview (/design/onboarding) and the tests read one set of rules.
import type { Project } from '$lib/api/types';
import type { Command } from '$lib/hk/CommandList.svelte';
import { INSTALL_COMMAND } from '$lib/links';

/**
 * `walkthrough` is the three steps for a machine no CLI has reached;
 * `workspace-nudge` is the Workspace scene alone, once one has;
 * `workspace-first` is the single-step CLI setup dialog that Workspace's start
 * screen opens from "Show walkthrough" while there is no machine.
 */
export type OnboardingMode = 'walkthrough' | 'workspace-nudge' | 'workspace-first';
export type OnboardingStep = 0 | 1 | 2;

export const ONBOARDING_MODES: readonly OnboardingMode[] = [
	'walkthrough',
	'workspace-nudge',
	'workspace-first'
];

/** The walkthrough's steps in order: a pip's name and the dialog's title. */
export const ONBOARDING_STEPS: readonly { key: string; label: string; title: string }[] = [
	{ key: 'cli', label: 'CLI', title: 'Bring your existing setup' },
	{ key: 'connect', label: 'Connect', title: 'Come back with attach' },
	{ key: 'workspace', label: 'Desktop', title: 'Try Repose Desktop after setup' }
];

export const LAST_STEP: OnboardingStep = 2;

/** Step 3 title on devices without a native Desktop build (mobile, Windows). */
export const WEB_LAST_STEP_TITLE = 'Try Workspace after setup';

/** The nudge's title on supported desktop OSes (macOS and Linux). */
export const NUDGE_TITLE = 'Get Repose Desktop';

/** The nudge's title on devices without a native Desktop build. */
export const WEB_NUDGE_TITLE = 'Try Workspace';

/** Title when opening Workspace directly before starting a machine. */
export const WORKSPACE_FIRST_TITLE = 'Bring your existing setup';

/**
 * The commands that bring a project from a terminal, as Workspace's start
 * screen and the walkthrough both list them. No `cd` row: a person who has
 * never typed one read it as a command to copy (owner, 2026-12-31), so the run
 * command carries where it runs as its note. `signedIn` is a host that already
 * signed the CLI in (Repose Desktop shares its keychain), which needs no login.
 */
export function cliStartCommands(signedIn = false): Command[] {
	return [
		{ command: INSTALL_COMMAND, what: 'the install command' },
		signedIn
			? { command: 'repose run', what: 'the run command', note: 'in your project folder' }
			: {
					command: 'repose login && repose run',
					what: 'the login and run commands',
					note: 'in your project folder'
				}
	];
}

/** One key per browser: a dismissal covers every project, not one. */
export const ONBOARDING_KEY = 'repose-onboarding';

/** A machine older than this opens no overlay by itself. */
export const FRESH_MS = 7 * 24 * 60 * 60 * 1000;

/** What this browser has dismissed. */
export interface OnboardingSeen {
	walkthrough?: boolean;
	nudge?: boolean;
	workspaceFirst?: boolean;
}

type Reads = Pick<Storage, 'getItem'>;
type Writes = Pick<Storage, 'setItem'>;

/** `?mode=` of the preview; anything else is undefined. */
export function parseMode(raw: string | null | undefined): OnboardingMode | undefined {
	return ONBOARDING_MODES.find((m) => m === raw);
}

/** `?step=` of the preview: "0", "1" or "2"; anything else is undefined. */
export function parseStep(raw: string | null | undefined): OnboardingStep | undefined {
	return raw === '0' || raw === '1' || raw === '2' ? (Number(raw) as OnboardingStep) : undefined;
}

/** The step `delta` away, held at the first and the last. */
export function stepBy(step: OnboardingStep, delta: number): OnboardingStep {
	return Math.min(LAST_STEP, Math.max(0, step + delta)) as OnboardingStep;
}

/**
 * Where the walkthrough opens: the CLI step, on a phone too. Workspace
 * has nothing to open until `repose run` has reached the machine.
 */
export function initialStep(): OnboardingStep {
	return 0;
}

/**
 * Whether a CLI has reached the machine: a terminal attached now, a
 * checkout the CLI reported ("" counts, it is the CLI saying there is
 * none), or an agent running.
 */
export function connectedByCli(project: Pick<Project, 'signals' | 'checkout'>): boolean {
	const s = project.signals;
	return (s?.tmux_clients ?? 0) > 0 || (s?.agents.length ?? 0) > 0 || project.checkout != null;
}

/**
 * The mode a project's Overview opens by itself, or undefined for none:
 * only a fresh machine, and only what this browser has not dismissed.
 */
export function autoMode(
	project: Pick<Project, 'signals' | 'checkout' | 'created_at'>,
	seen: OnboardingSeen,
	now: number
): OnboardingMode | undefined {
	const age = now - Date.parse(project.created_at);
	if (!(age < FRESH_MS)) return undefined;
	if (connectedByCli(project)) return seen.nudge ? undefined : 'workspace-nudge';
	return seen.walkthrough ? undefined : 'walkthrough';
}

/**
 * `seen` after a dismissal. Each mode settles itself alone: a walkthrough
 * closed on its Workspace step came before any CLI login, so the nudge
 * still opens once a CLI has reached the machine.
 */
export function dismissed(seen: OnboardingSeen, mode: OnboardingMode): OnboardingSeen {
	if (mode === 'workspace-nudge') return { ...seen, nudge: true };
	if (mode === 'workspace-first') return { ...seen, workspaceFirst: true };
	return { ...seen, walkthrough: true };
}

/** The stored dismissals; none when storage is blocked or holds something else. */
export function readSeen(storage: Reads | undefined): OnboardingSeen {
	try {
		const v: unknown = JSON.parse(storage?.getItem(ONBOARDING_KEY) ?? 'null');
		if (!v || typeof v !== 'object') return {};
		const o = v as Record<string, unknown>;
		return {
			walkthrough: o.walkthrough === true,
			nudge: o.nudge === true,
			workspaceFirst: o.workspaceFirst === true
		};
	} catch {
		return {};
	}
}

/** Stores the dismissals. A blocked storage keeps them for this page view only. */
export function writeSeen(storage: Writes | undefined, seen: OnboardingSeen): void {
	try {
		storage?.setItem(ONBOARDING_KEY, JSON.stringify(seen));
	} catch {
		// A private window or a policy: the overlay may open once more.
	}
}

/** The browser's storage, or undefined where reading the property throws. */
export function browserStorage(): Storage | undefined {
	try {
		return globalThis.localStorage;
	} catch {
		return undefined;
	}
}
