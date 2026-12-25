import { createRawSnippet, flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import CollapsibleCard from './canvas/CollapsibleCard.svelte';
import TurnActionCard from './canvas/TurnActionCard.svelte';
import MachineStatusGlyph from './shell/MachineStatusGlyph.svelte';
import SegmentedControl from './shell/SegmentedControl.svelte';
import ToggleSwitch from './shell/ToggleSwitch.svelte';

describe('Shared Workspace primitives', () => {
	let target: HTMLDivElement;

	beforeEach(() => {
		target = document.createElement('div');
		document.body.appendChild(target);
	});

	afterEach(() => {
		target.remove();
	});

	it('CollapsibleCard toggles open state and exposes aria-expanded when collapsible', () => {
		const header = createRawSnippet(() => ({
			render: () => '<span>2 messages from agents wait</span>'
		}));
		const children = createRawSnippet(() => ({
			render: () => '<div class="body-item">Held agent reply</div>'
		}));
		const comp = mount(CollapsibleCard, {
			target,
			props: {
				header,
				collapsible: true,
				open: true,
				children
			}
		});
		flushSync();

		const toggle = target.querySelector<HTMLButtonElement>('button.ws-cc-head');
		expect(toggle).not.toBeNull();
		expect(toggle!.getAttribute('aria-expanded')).toBe('true');
		expect(target.querySelector('.body-item')).not.toBeNull();

		toggle!.click();
		flushSync();
		expect(toggle!.getAttribute('aria-expanded')).toBe('false');
		expect(target.querySelector('.body-item')).toBeNull();

		unmount(comp);
	});

	it('ToggleSwitch renders role="switch" and invokes onchange with inverted state', () => {
		const onchange = vi.fn();
		const comp = mount(ToggleSwitch, {
			target,
			props: {
				checked: false,
				ariaLabel: 'Notify when away',
				onchange
			}
		});
		flushSync();

		const btn = target.querySelector<HTMLButtonElement>('button[role="switch"]');
		expect(btn).not.toBeNull();
		expect(btn!.getAttribute('aria-checked')).toBe('false');
		btn!.click();
		expect(onchange).toHaveBeenCalledWith(true);

		unmount(comp);
	});

	it('MachineStatusGlyph stays silent on healthy running machines and renders indicators for non-running states', () => {
		const healthy = mount(MachineStatusGlyph, {
			target,
			props: { machine: { state: 'running' } }
		});
		flushSync();
		expect(target.querySelector('.ws-m-glyph')).toBeNull();
		unmount(healthy);

		const frozen = mount(MachineStatusGlyph, {
			target,
			props: {
				machine: { state: 'running', resting: { since: '2026-12-25T00:00:00Z', tier: 'frozen' } }
			}
		});
		flushSync();
		expect(target.querySelector('.ws-ice-icon svg')).not.toBeNull();
		unmount(frozen);

		const paused = mount(MachineStatusGlyph, {
			target,
			props: {
				machine: { state: 'running', resting: { since: '2026-12-25T00:00:00Z', tier: 'paused' } }
			}
		});
		flushSync();
		expect(target.querySelector('.ws-dot-paused')).not.toBeNull();
		unmount(paused);

		const stopped = mount(MachineStatusGlyph, {
			target,
			props: { machine: { state: 'stopped' } }
		});
		flushSync();
		expect(target.querySelector('.ws-dot-stopped')).not.toBeNull();
		unmount(stopped);
	});

	it('SegmentedControl supports xs size and iconOnly options', () => {
		const onchange = vi.fn();
		const comp = mount(SegmentedControl, {
			target,
			props: {
				size: 'xs',
				ariaLabel: 'Viewport size',
				value: 'fill',
				options: [
					{ value: 'fill', label: 'Fit width', icon: 'fit-width', iconOnly: true },
					{ value: 'desktop', label: 'Desktop 1440px', icon: 'monitor', iconOnly: true }
				],
				onchange
			}
		});
		flushSync();

		const root = target.querySelector('.ws-sc.is-xs');
		expect(root).not.toBeNull();
		const buttons = Array.from(target.querySelectorAll<HTMLButtonElement>('.ws-sc-btn'));
		expect(buttons).toHaveLength(2);
		expect(buttons[0].getAttribute('aria-label')).toBe('Fit width');
		buttons[1].click();
		expect(onchange).toHaveBeenCalledWith('desktop');

		unmount(comp);
	});

	it('TurnActionCard renders live card with actions and quiet past note', () => {
		const message = createRawSnippet(() => ({
			render: () => '<span>Sign in to Claude Code to continue</span>'
		}));
		const actions = createRawSnippet(() => ({
			render: () => '<button type="button" class="hk-btn">Sign in</button>'
		}));
		const live = mount(TurnActionCard, {
			target,
			props: {
				agent: 'claude',
				last: true,
				attention: true,
				pastText: 'Claude Code was not signed in.',
				message,
				actions
			}
		});
		flushSync();
		expect(target.querySelector('.tac')).not.toBeNull();
		expect(target.textContent).toContain('Sign in to Claude Code to continue');
		unmount(live);

		const past = mount(TurnActionCard, {
			target,
			props: {
				agent: 'claude',
				last: false,
				pastText: 'Weekly limit reached',
				message
			}
		});
		flushSync();
		expect(target.querySelector('.tac-past')?.textContent).toContain('Weekly limit reached');
		unmount(past);
	});
});
