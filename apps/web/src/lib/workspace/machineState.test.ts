import { describe, expect, it } from 'vitest';
import {
	isMachineTransitional,
	isTransitionalStateLabel,
	machineStateLabel,
	transitionalBannerText
} from './machineState';
import type { Machine } from './types';

function makeMachine(overrides: Partial<Machine> = {}): Machine {
	return {
		slug: 'izma',
		name: 'izma',
		state: 'running',
		size: 'xl',
		is_local: false,
		memory_mb: 16384,
		memory_used_mb: 1024,
		disk_gb: 80,
		disk_used_gb: 10,
		keep_awake: false,
		default_repo: '',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 0,
		...overrides
	};
}

describe('machineStateLabel', () => {
	it('labels every transitional state accurately instead of falling back to Starting', () => {
		expect(machineStateLabel(makeMachine({ state: 'creating' }))).toBe('Preparing');
		expect(machineStateLabel(makeMachine({ state: 'building' }))).toBe('Preparing');
		expect(machineStateLabel(makeMachine({ state: 'starting' }))).toBe('Starting');
		expect(machineStateLabel(makeMachine({ state: 'stopping' }))).toBe('Stopping');
		expect(machineStateLabel(makeMachine({ state: 'restoring' }))).toBe('Restoring');
		expect(machineStateLabel(makeMachine({ state: 'destroying' }))).toBe('Destroying');
	});

	it('handles resting, stopped, error, running, and explicit waking tiers', () => {
		expect(machineStateLabel(makeMachine({ state: 'running' }))).toBe('');
		expect(machineStateLabel(makeMachine({ state: 'running' }), null, { includeRunning: true })).toBe(
			'Running'
		);
		expect(
			machineStateLabel(
				makeMachine({ state: 'running', resting: { since: '2026-12-12T00:00:00Z', tier: 'paused' } })
			)
		).toBe('Paused');
		expect(
			machineStateLabel(
				makeMachine({ state: 'running', resting: { since: '2026-12-12T00:00:00Z', tier: 'frozen' } })
			)
		).toBe('Frozen');
		expect(machineStateLabel(makeMachine({ state: 'stopped' }))).toBe('Stopped');
		expect(machineStateLabel(makeMachine({ state: 'destroyed' }))).toBe('Stopped');
		expect(machineStateLabel(makeMachine({ state: 'error' }))).toBe('Error');

		expect(machineStateLabel(makeMachine({ state: 'stopped' }), 'stopped')).toBe('Starting');
		expect(
			machineStateLabel(
				makeMachine({ state: 'running', resting: { since: '2026-12-12T00:00:00Z', tier: 'paused' } }),
				'paused'
			)
		).toBe('Resuming');
		expect(
			machineStateLabel(
				makeMachine({ state: 'running', resting: { since: '2026-12-12T00:00:00Z', tier: 'frozen' } }),
				'frozen'
			)
		).toBe('Thawing');
	});

	it('identifies transitional states, shimmer labels, and canvas banner text', () => {
		for (const state of [
			'creating',
			'building',
			'starting',
			'stopping',
			'restoring',
			'destroying'
		] as const) {
			const m = makeMachine({ state });
			expect(isMachineTransitional(m)).toBe(true);
			expect(isTransitionalStateLabel(machineStateLabel(m))).toBe(true);
			expect(transitionalBannerText(m)).toContain('izma');
		}
		for (const state of ['running', 'stopped', 'destroyed', 'error'] as const) {
			const m = makeMachine({ state });
			expect(isMachineTransitional(m)).toBe(false);
			expect(isTransitionalStateLabel(machineStateLabel(m))).toBe(false);
			expect(transitionalBannerText(m)).toBe('');
		}
	});
});
