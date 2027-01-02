import { describe, expect, it } from 'vitest';
import {
	clearMachineBoundContext,
	goalMachineSubmitState,
	isGoalMachineUnsupported,
	machineOptionRepo,
	pickDefaultGoalMachine,
	rankGoalMachines
} from './goalMachine';
import type { Machine } from './types';

function makeMachine(slug: string, state: Machine['state'], extra: Partial<Machine> = {}): Machine {
	return {
		slug,
		name: extra.name ?? slug,
		state,
		resting: extra.resting,
		size: 'large',
		is_local: false,
		memory_mb: 16384,
		memory_used_mb: 2048,
		disk_gb: 80,
		disk_used_gb: 10,
		keep_awake: false,
		default_repo: extra.default_repo ?? '',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 0
	};
}

describe('goalMachine helpers', () => {
	it('ranks awake running machines first, then transitional, paused, frozen, stopped, error, and unsupported', () => {
		const machines = [
			makeMachine('old-box', 'running'),
			makeMachine('broken', 'error'),
			makeMachine('stopped-a', 'stopped'),
			makeMachine('frozen-a', 'running', { resting: { since: '2027-01-01T00:00:00Z', tier: 'frozen' } }),
			makeMachine('paused-a', 'running', { resting: { since: '2027-01-01T00:00:00Z', tier: 'paused' } }),
			makeMachine('booting', 'starting'),
			makeMachine('alpha', 'running')
		];

		const cap = {
			goalsAnsweredOn: (slug: string) => slug === 'old-box' || slug === 'alpha',
			goalsSupportedOn: (slug: string) => slug === 'alpha'
		};

		expect(rankGoalMachines(machines, cap).map((m) => m.slug)).toEqual([
			'alpha',
			'booting',
			'paused-a',
			'frozen-a',
			'stopped-a',
			'broken',
			'old-box'
		]);
		expect(isGoalMachineUnsupported('old-box', cap)).toBe(true);
		expect(isGoalMachineUnsupported('frozen-a', cap)).toBe(false);
	});

	it('picks default machine respecting explicit request, group machine, active capable machine, then best ready machine', () => {
		const machines = [
			makeMachine('stopped-box', 'stopped'),
			makeMachine('kanali', 'running'),
			makeMachine('billing', 'running')
		];

		expect(
			pickDefaultGoalMachine(machines, {
				requestedMachine: 'billing',
				activeMachineSlug: 'kanali'
			})
		).toBe('billing');

		expect(
			pickDefaultGoalMachine(machines, {
				groupMachine: 'billing',
				activeMachineSlug: 'kanali'
			})
		).toBe('billing');

		expect(
			pickDefaultGoalMachine(machines, {
				activeMachineSlug: 'kanali'
			})
		).toBe('kanali');

		// When active machine is stopped, default to the best running capable machine.
		expect(
			pickDefaultGoalMachine(machines, {
				activeMachineSlug: 'stopped-box'
			})
		).toBe('billing');
	});

	it('returns honest submit labels and block states for every machine state', () => {
		expect(goalMachineSubmitState(makeMachine('kanali', 'running'))).toEqual({
			label: 'Start',
			busyLabel: 'Starting…',
			blocked: false
		});

		expect(
			goalMachineSubmitState(
				makeMachine('ml', 'running', { resting: { since: '2027-01-01T00:00:00Z', tier: 'frozen' } })
			)
		).toEqual({
			label: 'Thaw & start',
			busyLabel: 'Thawing…',
			blocked: false
		});

		expect(
			goalMachineSubmitState(
				makeMachine('docs', 'running', { resting: { since: '2027-01-01T00:00:00Z', tier: 'paused' } })
			)
		).toEqual({
			label: 'Resume & start',
			busyLabel: 'Resuming…',
			blocked: false
		});

		expect(goalMachineSubmitState(makeMachine('old', 'stopped')).reason).toBe('stopped');
		expect(goalMachineSubmitState(makeMachine('old', 'stopped')).blocked).toBe(true);
		expect(goalMachineSubmitState(makeMachine('bad', 'error')).reason).toBe('error');
		expect(goalMachineSubmitState(makeMachine('boot', 'starting')).reason).toBe('transitional');
		expect(
			goalMachineSubmitState(makeMachine('legacy', 'running'), {
				goalsAnsweredOn: () => true,
				goalsSupportedOn: () => false
			}).reason
		).toBe('unsupported');
	});

	it('clears machine-bound context items while preserving standing instructions', () => {
		const res = clearMachineBoundContext({
			instructions: 'Keep tests green',
			skills: ['stop-slop'],
			files: ['src/app.ts', 'src/index.ts'],
			thread_ids: ['thr-1'],
			attachments: [{ id: 'a1', name: 'shot.png', mime: 'image/png', size: 100, is_image: true }]
		});
		expect(res.clearedCount).toBe(5);
		expect(res.next).toEqual({ instructions: 'Keep tests green' });

		const clean = clearMachineBoundContext({ instructions: 'Only instructions' });
		expect(clean.clearedCount).toBe(0);
		expect(clean.next).toEqual({ instructions: 'Only instructions' });
	});

	it('formats short repo labels and hides redundant ones', () => {
		expect(
			machineOptionRepo(
				makeMachine('kanali', 'running', { default_repo: 'https://github.com/heracraft/repose-internal.git' })
			)
		).toBe('heracraft/repose-internal');
		expect(
			machineOptionRepo(makeMachine('kanali', 'running', { default_repo: 'kanali' }))
		).toBe('');
	});
});
