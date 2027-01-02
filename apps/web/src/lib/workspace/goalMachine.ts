import {
	isMachineFrozen,
	isMachinePaused,
	isMachineStopped,
	isMachineTransitional,
	machineStateLabel,
	type WakingTier
} from './machineState';
import type { GoalContext, Machine } from './types';

export interface GoalMachineCapability {
	goalsSupportedOn?: (slug: string) => boolean;
	goalsAnsweredOn?: (slug: string) => boolean;
}

export type GoalMachineBlockReason = 'stopped' | 'error' | 'transitional' | 'unsupported';

export interface GoalMachineSubmitState {
	label: string;
	busyLabel: string;
	blocked: boolean;
	reason?: GoalMachineBlockReason;
	notice?: string;
}

/** True only when a machine's daemon answered and explicitly does not support goals. */
export function isGoalMachineUnsupported(
	slug: string | undefined,
	cap?: GoalMachineCapability
): boolean {
	if (!slug || !cap?.goalsAnsweredOn || !cap?.goalsSupportedOn) return false;
	return cap.goalsAnsweredOn(slug) && !cap.goalsSupportedOn(slug);
}

/** Rank machines for goal targeting: awake running first, then transitional, resting, stopped, error, unsupported. */
export function goalMachineRank(m: Machine, cap?: GoalMachineCapability): number {
	if (isGoalMachineUnsupported(m.slug, cap)) return 6;
	if (m.state === 'running' && !m.resting) return 0;
	if (isMachineTransitional(m)) return 1;
	if (isMachinePaused(m)) return 2;
	if (isMachineFrozen(m)) return 3;
	if (isMachineStopped(m)) return 4;
	if (m.state === 'error') return 5;
	return 5;
}

export function rankGoalMachines(
	machines: readonly Machine[],
	cap?: GoalMachineCapability
): Machine[] {
	return [...machines].sort((a, b) => {
		const diff = goalMachineRank(a, cap) - goalMachineRank(b, cap);
		if (diff !== 0) return diff;
		return (a.name || a.slug).localeCompare(b.name || b.slug);
	});
}

export interface PickDefaultGoalMachineOptions extends GoalMachineCapability {
	requestedMachine?: string;
	groupMachine?: string;
	activeMachineSlug?: string;
}

/**
 * Picks the opening machine for the New goal dialog:
 * 1. Explicit `requestedMachine` (for example from a machine's rail menu).
 * 2. The target group's machine (`Give this group a goal`).
 * 3. `activeMachineSlug` when it is running or resting and not known unsupported.
 * 4. Highest-ranked capable running/resting machine.
 * 5. Fallback to `activeMachineSlug` or the first machine in ranked order.
 */
export function pickDefaultGoalMachine(
	machines: readonly Machine[],
	opts: PickDefaultGoalMachineOptions = {}
): string | undefined {
	if (machines.length === 0) return opts.requestedMachine ?? opts.activeMachineSlug;

	const bySlug = (slug: string | undefined) =>
		slug ? machines.find((m) => m.slug === slug) : undefined;

	const requested = bySlug(opts.requestedMachine);
	if (requested) return requested.slug;

	const grouped = bySlug(opts.groupMachine);
	if (grouped && !isGoalMachineUnsupported(grouped.slug, opts)) return grouped.slug;

	const active = bySlug(opts.activeMachineSlug);
	if (
		active &&
		!isGoalMachineUnsupported(active.slug, opts) &&
		!isMachineStopped(active) &&
		active.state !== 'error'
	) {
		return active.slug;
	}

	const ranked = rankGoalMachines(machines, opts);
	const bestReady = ranked.find(
		(m) =>
			!isGoalMachineUnsupported(m.slug, opts) &&
			!isMachineStopped(m) &&
			m.state !== 'error'
	);
	if (bestReady) return bestReady.slug;

	return active?.slug ?? ranked[0]?.slug;
}

/** Submit label, busy label, and whether starting a goal on `machine` is currently blocked. */
export function goalMachineSubmitState(
	machine: Machine | undefined,
	opts: GoalMachineCapability & { wakingTier?: WakingTier | null } = {}
): GoalMachineSubmitState {
	if (!machine) {
		return { label: 'Start', busyLabel: 'Starting…', blocked: false };
	}
	const name = machine.name || machine.slug;
	if (isGoalMachineUnsupported(machine.slug, opts)) {
		return {
			label: 'Start',
			busyLabel: 'Starting…',
			blocked: true,
			reason: 'unsupported',
			notice: `${name} needs an update before it can run goals.`
		};
	}
	if (opts.wakingTier) {
		const doing = machineStateLabel(machine, opts.wakingTier).toLowerCase();
		return {
			label: 'Start',
			busyLabel: 'Starting…',
			blocked: true,
			reason: 'transitional',
			notice: `${name} is ${doing}. You can start as soon as it is ready.`
		};
	}
	if (isMachineStopped(machine)) {
		return {
			label: 'Start',
			busyLabel: 'Starting…',
			blocked: true,
			reason: 'stopped',
			notice: `${name} is stopped. Start it first or pick another machine.`
		};
	}
	if (machine.state === 'error') {
		return {
			label: 'Start',
			busyLabel: 'Starting…',
			blocked: true,
			reason: 'error',
			notice: `${name} is in an error state. Pick another machine.`
		};
	}
	if (isMachineTransitional(machine)) {
		const label = machineStateLabel(machine).toLowerCase() || 'starting';
		return {
			label: 'Start',
			busyLabel: 'Starting…',
			blocked: true,
			reason: 'transitional',
			notice: `${name} is ${label}. You can start as soon as it is ready.`
		};
	}
	if (isMachineFrozen(machine)) {
		return { label: 'Thaw & start', busyLabel: 'Thawing…', blocked: false };
	}
	if (isMachinePaused(machine)) {
		return { label: 'Resume & start', busyLabel: 'Resuming…', blocked: false };
	}
	return { label: 'Start', busyLabel: 'Starting…', blocked: false };
}

/** Strips machine-bound context items when switching machines while keeping standing instructions. */
export function clearMachineBoundContext(context: GoalContext): {
	next: GoalContext;
	clearedCount: number;
} {
	const clearedCount =
		(context.skills?.length ?? 0) +
		(context.files?.length ?? 0) +
		(context.attachments?.length ?? 0) +
		(context.thread_ids?.length ?? 0);
	if (clearedCount === 0) {
		return { next: context, clearedCount: 0 };
	}
	const instructions = context.instructions;
	return {
		next: instructions ? { instructions } : {},
		clearedCount
	};
}

/** Short display repo label for a machine row (omitted when empty or redundant with the machine name). */
export function machineOptionRepo(m: Pick<Machine, 'name' | 'slug' | 'default_repo'>): string {
	const raw = (m.default_repo || '').trim();
	if (!raw) return '';
	const cleaned = raw
		.replace(/^https?:\/\/[^/]+\//i, '')
		.replace(/^git@[^:]+:/i, '')
		.replace(/\.git$/i, '')
		.replace(/^\/+|\/+$/g, '');
	if (!cleaned) return '';
	const label = (m.name || m.slug).trim().toLowerCase();
	if (cleaned.toLowerCase() === label || cleaned.toLowerCase() === m.slug.toLowerCase()) {
		return '';
	}
	return cleaned;
}
