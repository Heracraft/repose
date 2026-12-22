import { wakeWords, type WakeTier } from '$lib/frozen';
import type { Machine } from './types';

export type WakingTier = WakeTier;

export const TRANSITIONAL_MACHINE_STATES: ReadonlySet<Machine['state']> = new Set([
	'creating',
	'building',
	'starting',
	'stopping',
	'restoring',
	'destroying'
]);

const TRANSITIONAL_LABELS: ReadonlySet<string> = new Set([
	'Starting',
	'Stopping',
	'Resuming',
	'Thawing',
	'Preparing',
	'Restoring',
	'Destroying'
]);

export function isMachineFrozen(m?: Machine): boolean {
	return Boolean(m && m.state === 'running' && m.resting?.tier === 'frozen');
}

export function isMachinePaused(m?: Machine): boolean {
	return Boolean(m && m.state === 'running' && m.resting?.tier === 'paused');
}

export function isMachineStopped(m?: Machine): boolean {
	return Boolean(m && (m.state === 'stopped' || m.state === 'destroyed'));
}

export function isMachineTransitional(m?: Machine): boolean {
	return Boolean(m && TRANSITIONAL_MACHINE_STATES.has(m.state));
}

/** The words for bringing this machine back: Resume, Thaw or Start. */
export function machineWakeWords(m?: Machine): ReturnType<typeof wakeWords> {
	if (isMachineStopped(m)) return wakeWords('stopped');
	return wakeWords(isMachineFrozen(m) ? 'frozen' : 'paused');
}

export function isTransitionalStateLabel(label: string): boolean {
	return TRANSITIONAL_LABELS.has(label);
}

/**
 * Shared human-readable machine state label used across LeftRail,
 * MobileInboxView, ProjectSwitcher, and MachineInspector so transitional
 * states (stopping, destroying, restoring, creating, building) are never
 * mislabelled as "Starting".
 */
export function machineStateLabel(
	m: Machine,
	wakingTier?: WakingTier | null,
	opts?: { includeRunning?: boolean }
): string {
	if (wakingTier) return wakeWords(wakingTier).doing;
	if (isMachineFrozen(m)) return 'Frozen';
	if (isMachinePaused(m)) return 'Paused';
	if (m.state === 'error') return 'Error';
	if (isMachineStopped(m)) return 'Stopped';
	if (m.state === 'starting') return 'Starting';
	if (m.state === 'stopping') return 'Stopping';
	if (m.state === 'destroying') return 'Destroying';
	if (m.state === 'restoring') return 'Restoring';
	if (m.state === 'creating' || m.state === 'building') return 'Preparing';
	if (m.state === 'running') return opts?.includeRunning ? 'Running' : '';
	return m.state;
}

/** Calm status banner text shown on the start canvas while a machine transitions. */
export function transitionalBannerText(m: Machine): string {
	switch (m.state) {
		case 'creating':
		case 'building':
			return `Preparing ${m.slug}…`;
		case 'starting':
			return `Starting ${m.slug}…`;
		case 'stopping':
			return `Stopping ${m.slug}…`;
		case 'restoring':
			return `Restoring ${m.slug}…`;
		case 'destroying':
			return `Destroying ${m.slug}…`;
		default:
			return '';
	}
}
