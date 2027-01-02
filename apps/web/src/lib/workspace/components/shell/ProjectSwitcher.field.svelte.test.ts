// @vitest-environment jsdom
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Machine } from '$lib/workspace/types';

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: {
		machines: [],
		activeMachineSlug: '',
		mobileTab: 'chat',
		newMachineModalOpen: false,
		wakingTierFor: () => null,
		isMachineWaking: () => false,
		selectMachine: vi.fn(),
		runLifecycle: vi.fn()
	}
}));

import ProjectSwitcher from './ProjectSwitcher.svelte';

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

describe('ProjectSwitcher (mode="field")', () => {
	let target: HTMLDivElement;

	beforeEach(() => {
		target = document.createElement('div');
		document.body.appendChild(target);
		Element.prototype.scrollIntoView = vi.fn();
	});

	afterEach(() => {
		target.remove();
	});

	it('opens listbox, switches machine, and calls onChange', () => {
		const onChange = vi.fn();
		const machines = [
			makeMachine('kanali', 'running', { default_repo: 'https://github.com/heracraft/repose-internal' }),
			makeMachine('billing-api', 'running', { default_repo: 'https://github.com/heracraft/billing-api' })
		];

		const comp = mount(ProjectSwitcher, {
			target,
			props: {
				mode: 'field',
				id: 'test-mp',
				machines,
				value: 'kanali',
				onChange
			}
		});

		const trigger = target.querySelector<HTMLButtonElement>('[data-testid="test-mp-trigger"]')!;
		expect(trigger.textContent).toContain('kanali');

		trigger.click();
		flushSync();

		const opt = target.querySelector<HTMLButtonElement>('[data-testid="test-mp-opt-billing-api"]')!;
		expect(opt).toBeTruthy();
		opt.click();
		flushSync();

		expect(onChange).toHaveBeenCalledWith('billing-api', 'kanali');
		expect(target.querySelector('[data-testid="test-mp-menu"]')).toBeNull();

		unmount(comp);
	});

	it('shows inline Start machine button when selected machine is stopped', () => {
		const onStartMachine = vi.fn();
		const machines = [
			makeMachine('kanali', 'running'),
			makeMachine('legacy-importer', 'stopped')
		];

		const comp = mount(ProjectSwitcher, {
			target,
			props: {
				mode: 'field',
				id: 'test-mp',
				machines,
				value: 'legacy-importer',
				onStartMachine
			}
		});

		const startBtn = target.querySelector<HTMLButtonElement>('[data-testid="test-mp-start-btn"]')!;
		expect(startBtn).toBeTruthy();
		expect(startBtn.textContent?.trim()).toBe('Start machine');
		startBtn.click();
		expect(onStartMachine).toHaveBeenCalledWith('legacy-importer');

		unmount(comp);
	});

	it('shows search filter and folds stopped machines for large accounts', () => {
		const machines = [
			makeMachine('kanali', 'running'),
			makeMachine('billing-api', 'running'),
			makeMachine('docs-site', 'running'),
			makeMachine('stopped-1', 'stopped'),
			makeMachine('stopped-2', 'stopped'),
			makeMachine('stopped-3', 'stopped')
		];

		const comp = mount(ProjectSwitcher, {
			target,
			props: {
				mode: 'field',
				id: 'test-mp',
				machines,
				value: 'kanali'
			}
		});

		target.querySelector<HTMLButtonElement>('[data-testid="test-mp-trigger"]')!.click();
		flushSync();

		expect(target.querySelector('[data-testid="test-mp-search"]')).toBeTruthy();
		expect(target.querySelector('[data-testid="test-mp-opt-stopped-1"]')).toBeNull();

		const toggle = target.querySelector<HTMLButtonElement>('[data-testid="test-mp-stopped-toggle"]')!;
		expect(toggle.textContent).toContain('Stopped (3)');
		toggle.click();
		flushSync();

		expect(target.querySelector('[data-testid="test-mp-opt-stopped-1"]')).toBeTruthy();

		unmount(comp);
	});
});
