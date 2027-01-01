import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import DesktopSignInView from './DesktopSignInView.svelte';
import StartMachineView from './StartMachineView.svelte';
import { workspaceStore } from '$lib/workspace/store.svelte';

beforeEach(() => {
	if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
		Object.defineProperty(window, 'matchMedia', {
			configurable: true,
			writable: true,
			value: (query: string) => ({
				matches: false,
				media: query,
				onchange: null,
				addEventListener: () => {},
				removeEventListener: () => {},
				addListener: () => {},
				removeListener: () => {},
				dispatchEvent: () => false
			})
		});
	}
	if (typeof globalThis.ResizeObserver !== 'function') {
		globalThis.ResizeObserver = class {
			observe() {}
			unobserve() {}
			disconnect() {}
		};
	}
});

describe('DesktopSignInView', () => {
	let target: HTMLDivElement | null = null;
	let instance: Record<string, unknown> | null = null;

	afterEach(() => {
		if (instance) unmount(instance);
		instance = null;
		target?.remove();
		target = null;
		vi.restoreAllMocks();
	});

	it('triggers signInWithHost, shows Cancel while waiting, and aborts cleanly on cancel', async () => {
		let capturedSignal: AbortSignal | undefined;
		vi.spyOn(workspaceStore, 'signInWithHost').mockImplementation(
			(opts?: { signal?: AbortSignal }) => {
				capturedSignal = opts?.signal;
				return new Promise<boolean>((_resolve, reject) => {
					opts?.signal?.addEventListener('abort', () => {
						reject(new DOMException('The operation was aborted.', 'AbortError'));
					});
				});
			}
		);

		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(DesktopSignInView, { target });

		const signInBtn = target.querySelector('[data-testid="ws-desktop-signin-btn"]') as HTMLButtonElement;
		expect(signInBtn).not.toBeNull();
		expect(signInBtn.textContent?.trim()).toBe('Sign in with browser');

		signInBtn.click();
		flushSync();

		const cancelBtn = target.querySelector('[data-testid="ws-desktop-signin-cancel"]') as HTMLButtonElement;
		expect(cancelBtn).not.toBeNull();
		expect(capturedSignal?.aborted).toBe(false);

		cancelBtn.click();
		flushSync();

		expect(capturedSignal?.aborted).toBe(true);
		expect(target.querySelector('[data-testid="ws-desktop-signin-btn"]')).not.toBeNull();
		expect(target.querySelector('[data-testid="ws-desktop-signin-error"]')?.textContent?.trim()).toBe('');
	});

	it('renders plain error copy without moving layout when sign-in fails', async () => {
		vi.spyOn(workspaceStore, 'signInWithHost').mockRejectedValue(new Error('network down'));

		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(DesktopSignInView, { target });

		const signInBtn = target.querySelector('[data-testid="ws-desktop-signin-btn"]') as HTMLButtonElement;
		signInBtn.click();
		await new Promise((r) => setTimeout(r, 0));
		flushSync();

		const err = target.querySelector('[data-testid="ws-desktop-signin-error"]');
		expect(err?.textContent?.trim()).toBe('We could not sign you in. Try again.');
		expect(target.querySelector('[data-testid="ws-desktop-signin-btn"]')).not.toBeNull();
	});
});

describe('StartMachineView', () => {
	let target: HTMLDivElement | null = null;
	let instance: Record<string, unknown> | null = null;

	afterEach(() => {
		if (instance) unmount(instance);
		instance = null;
		target?.remove();
		target = null;
		workspaceStore.newMachineModalOpen = false;
		vi.restoreAllMocks();
	});

	it('leads with one-click New machine and keeps terminal CLI commands behind a closed disclosure without cd', () => {
		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(StartMachineView, {
			target,
			props: { trial: 'start', trialDays: 7, signedInCli: true }
		});

		const createBtn = target.querySelector('[data-testid="ws-start-create-machine"]') as HTMLButtonElement;
		expect(createBtn).not.toBeNull();
		expect(createBtn.textContent?.trim()).toBe('New machine');
		expect(target.textContent).toContain('You get 7 days free, no card.');
		expect(target.querySelector('[data-testid="ws-start-cli"]')).toBeNull();

		createBtn.click();
		flushSync();
		expect(workspaceStore.newMachineModalOpen).toBe(true);

		const cliToggle = target.querySelector('[data-testid="ws-start-cli-toggle"]') as HTMLButtonElement;
		expect(cliToggle).not.toBeNull();
		cliToggle.click();
		flushSync();

		const cliBody = target.querySelector('[data-testid="ws-start-cli"]');
		expect(cliBody).not.toBeNull();
		expect(cliBody?.textContent).not.toContain('cd <your-project>');
		expect(cliBody?.textContent).toContain('repose run');
		expect(cliBody?.textContent).not.toContain('repose login');
	});

	it('shows a load-error retry view instead of claiming no machines on fleet failure', () => {
		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(StartMachineView, {
			target,
			props: { loadError: 'Request timed out' }
		});

		expect(target.querySelector('[data-testid="ws-start-load-error"]')).not.toBeNull();
		expect(target.querySelector('[data-testid="ws-locked-composer"]')).toBeNull();
		expect(target.textContent).toContain('We could not load your machines');
		expect(target.textContent).toContain('Try again');
	});
});
