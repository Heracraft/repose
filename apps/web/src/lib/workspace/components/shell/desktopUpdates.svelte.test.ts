import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
	registerWorkspaceHost,
	resetWorkspaceHost,
	webHost,
	type HostDesktopUpdateStatus,
	type WorkspaceDesktopUpdatesExtension,
	type WorkspaceHost
} from '$lib/workspace/host';
import DesktopUpdatesDialog from './DesktopUpdatesDialog.svelte';
import DesktopUpdateTrigger from './DesktopUpdateTrigger.svelte';
import { RAIL_SEEN_STORAGE_KEY } from './desktopUpdateSeen';

// jsdom does not implement HTMLDialogElement.prototype.showModal / close.
if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

function status(patch: Partial<HostDesktopUpdateStatus> = {}): HostDesktopUpdateStatus {
	return {
		phase: 'up-to-date',
		channel: 'stable',
		currentVersion: '0.9.2',
		installMode: 'portable',
		selfUpdatable: true,
		...patch
	};
}

/** A desktop host whose update state a test sets, as the shell would push it. */
function installHost(initial: HostDesktopUpdateStatus | null, dialogOpen = false) {
	const listeners = new Set<() => void>();
	const state = { status: initial, dialogOpen };
	const emit = () => listeners.forEach((listener) => listener());
	const updates = {
		get status() {
			return state.status;
		},
		get dialogOpen() {
			return state.dialogOpen;
		},
		openDialog: vi.fn(() => {
			state.dialogOpen = true;
			emit();
		}),
		closeDialog: vi.fn(() => {
			state.dialogOpen = false;
			emit();
		}),
		check: vi.fn(async () => {}),
		apply: vi.fn(async () => {}),
		setChannel: vi.fn(async () => {}),
		switchVersion: vi.fn(async () => {}),
		copyDiagnostics: vi.fn(async () => true),
		openReleaseNotes: vi.fn()
	} satisfies WorkspaceDesktopUpdatesExtension;
	const host: WorkspaceHost = {
		...webHost,
		kind: 'desktop',
		getDesktopUpdates: () => updates,
		subscribe(listener) {
			listeners.add(listener);
			return () => listeners.delete(listener);
		}
	};
	registerWorkspaceHost(host);
	return {
		updates,
		push(next: HostDesktopUpdateStatus) {
			state.status = next;
			emit();
			flushSync();
		}
	};
}

const mounted: Array<Record<string, unknown>> = [];

function render<Props extends Record<string, unknown>>(
	component: Component<Props>,
	props?: Props
): HTMLElement {
	const target = document.createElement('div');
	document.body.appendChild(target);
	mounted.push(
		mount(component, { target, props: (props ?? {}) as Props }) as Record<string, unknown>
	);
	flushSync();
	return target;
}

afterEach(() => {
	for (const instance of mounted.splice(0)) unmount(instance);
	document.body.innerHTML = '';
	localStorage.clear();
	resetWorkspaceHost();
});

describe('on the web host', () => {
	it('draws nothing at all', () => {
		const dialog = render(DesktopUpdatesDialog);
		const icon = render(DesktopUpdateTrigger, { part: 'icon' });
		const row = render(DesktopUpdateTrigger, { part: 'row' });
		for (const target of [dialog, icon, row]) {
			expect(target.querySelector('button, dialog, a')).toBeNull();
		}
	});
});

describe('DesktopUpdateTrigger', () => {
	it('opens the dialog from the footer button', () => {
		const { updates } = installHost(status());
		const target = render(DesktopUpdateTrigger, { part: 'icon' });
		const button = target.querySelector<HTMLButtonElement>('button')!;
		expect(button.getAttribute('aria-label')).toBeTruthy();
		button.click();
		expect(updates.openDialog).toHaveBeenCalledTimes(1);
	});

	it('shows no row until an update wants the user, then follows the host', () => {
		const { updates, push } = installHost(status());
		const target = render(DesktopUpdateTrigger, { part: 'row' });
		const row = () =>
			target.querySelector<HTMLButtonElement>('[data-testid="desktop-update-notice"]');
		expect(row()).toBeNull();

		push(status({ phase: 'downloading', latestVersion: '0.9.3', progressPct: 42 }));
		expect(row()?.dataset.kind).toBe('downloading');
		row()!.click();
		expect(updates.openDialog).toHaveBeenCalledTimes(1);
		expect(updates.apply).not.toHaveBeenCalled();

		push(status({ phase: 'ready', latestVersion: '0.9.3' }));
		expect(row()?.dataset.kind).toBe('ready');
		row()!.click();
		expect(updates.apply).toHaveBeenCalledTimes(1);

		push(status());
		expect(row()).toBeNull();
	});
});

describe('DesktopUpdatesDialog', () => {
	const dialogEl = (target: HTMLElement) => target.querySelector('dialog');

	it('stays closed until the host opens it, and closes through the host', () => {
		const { updates } = installHost(status());
		const target = render(DesktopUpdatesDialog);
		expect(dialogEl(target)?.open).toBeFalsy();

		updates.openDialog();
		flushSync();
		expect(dialogEl(target)?.open).toBe(true);
		expect(target.querySelector('[data-testid="du-current"]')?.textContent).toBe('0.9.2');
	});

	it('runs the one status action for each state', () => {
		const { updates, push } = installHost(status(), true);
		const target = render(DesktopUpdatesDialog);
		const action = () => target.querySelector<HTMLButtonElement>('button[data-action]');

		action()!.click();
		expect(updates.check).toHaveBeenCalledTimes(1);

		push(status({ phase: 'ready', latestVersion: '0.9.3' }));
		action()!.click();
		expect(updates.apply).toHaveBeenCalledTimes(1);

		push(status({ phase: 'downloading', latestVersion: '0.9.3', progressPct: 30 }));
		expect(action()).toBeNull();
		expect(target.querySelector('[role="progressbar"]')?.getAttribute('aria-valuenow')).toBe('30');

		push(
			status({
				phase: 'available',
				latestVersion: '0.9.3',
				installMode: 'dmg',
				selfUpdatable: false
			})
		);
		action()!.click();
		expect(updates.openReleaseNotes).toHaveBeenCalledTimes(1);
	});

	it('retries a crashed build by restarting on it when it is still installed, by downloading when not', () => {
		const crashed = status({
			phase: 'available',
			latestVersion: '0.9.3',
			skippedVersion: '0.9.3',
			skippedReason: 'crash'
		});
		const { updates, push } = installHost(
			{
				...crashed,
				installedVersions: [
					{ version: '0.9.3', current: false, previous: false },
					{ version: '0.9.2', current: true, previous: false }
				]
			},
			true
		);
		const target = render(DesktopUpdatesDialog);
		const action = () => target.querySelector<HTMLButtonElement>('button[data-action]')!;
		action().click();
		expect(updates.switchVersion).toHaveBeenCalledWith('0.9.3');

		push(crashed);
		action().click();
		expect(updates.check).toHaveBeenCalledTimes(1);
	});

	it('shows a package install its command and no channel choice', () => {
		installHost(
			status({
				phase: 'available',
				latestVersion: '0.9.3',
				installMode: 'pacman',
				selfUpdatable: false,
				upgradeHint: 'yay -Syu repose-desktop-bin'
			}),
			true
		);
		const target = render(DesktopUpdatesDialog);
		expect(target.querySelector('code')?.textContent).toBe('yay -Syu repose-desktop-bin');
		expect(target.querySelector('[role="radiogroup"]')).toBeNull();
		expect(target.querySelector('button[data-action]')).toBeNull();
	});

	it('changes channel only when another one is picked', () => {
		const { updates } = installHost(status(), true);
		const target = render(DesktopUpdatesDialog);
		const options = target.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] button');
		expect(options).toHaveLength(2);
		const selected = [...options].find((option) => option.getAttribute('aria-checked') === 'true')!;
		const other = [...options].find((option) => option !== selected)!;
		selected.click();
		expect(updates.setChannel).not.toHaveBeenCalled();
		other.click();
		expect(updates.setChannel).toHaveBeenCalledWith('nightly');
	});

	it('restarts on another installed build from its row, and lists the running build nowhere twice', () => {
		const { updates } = installHost(
			status({
				installedVersions: [
					{ version: '0.9.2', current: true, previous: false },
					{ version: '0.9.1', current: false, previous: true }
				]
			}),
			true
		);
		const target = render(DesktopUpdatesDialog);
		expect(target.querySelector('[data-version="0.9.2"]')).toBeNull();
		target.querySelector<HTMLButtonElement>('[data-version="0.9.1"] button')!.click();
		expect(updates.switchVersion).toHaveBeenCalledWith('0.9.1');
	});

	it('opens release notes through the host, never by navigating the app', () => {
		const { updates } = installHost(
			status({
				releaseUrl: 'https://github.com/Heracraft/repose-desktop/releases/tag/desktop-v0.9.2'
			}),
			true
		);
		const target = render(DesktopUpdatesDialog);
		const link = target.querySelector<HTMLAnchorElement>('a')!;
		const click = new MouseEvent('click', { bubbles: true, cancelable: true });
		link.dispatchEvent(click);
		expect(click.defaultPrevented).toBe(true);
		expect(updates.openReleaseNotes).toHaveBeenCalledTimes(1);
	});

	it('marks a notice as seen once the dialog has shown it', () => {
		const rolledBack = status({ skippedVersion: '0.9.3', skippedReason: 'crash' });
		const { updates } = installHost(rolledBack);
		const dialog = render(DesktopUpdatesDialog);
		const rail = render(DesktopUpdateTrigger, { part: 'row' });
		expect(rail.querySelector('[data-testid="desktop-update-notice"]')).not.toBeNull();
		expect(localStorage.getItem(RAIL_SEEN_STORAGE_KEY)).toBeNull();

		updates.openDialog();
		flushSync();
		expect(dialog.querySelector('dialog')?.open).toBe(true);
		expect(localStorage.getItem(RAIL_SEEN_STORAGE_KEY)).toContain('0.9.3');

		updates.closeDialog();
		flushSync();
		expect(rail.querySelector('[data-testid="desktop-update-notice"]')).toBeNull();
	});

	it('copies diagnostics through the host and says so on the button', async () => {
		const { updates } = installHost(status(), true);
		const target = render(DesktopUpdatesDialog);
		const button = target.querySelector<HTMLButtonElement>('[data-testid="du-copy-diagnostics"]')!;
		const before = button.textContent;
		button.click();
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(updates.copyDiagnostics).toHaveBeenCalledTimes(1);
		expect(button.textContent).not.toBe(before);
	});
});
