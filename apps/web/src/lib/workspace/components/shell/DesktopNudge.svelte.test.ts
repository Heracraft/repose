import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
	DESKTOP_NUDGE_COPY,
	DESKTOP_NUDGE_KEY,
	DESKTOP_NUDGE_TITLE
} from '$lib/workspace/desktopNudge';
import {
	registerWorkspaceHost,
	resetWorkspaceHost,
	webHost,
	type WorkspaceHost
} from '$lib/workspace/host';
import DesktopNudge from './DesktopNudge.svelte';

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
	delete (window as { __REPOSE_DESKTOP__?: unknown }).__REPOSE_DESKTOP__;
	resetWorkspaceHost();
});

describe('DesktopNudge.svelte', () => {
	it('renders accessible <aside> with macOS CTA and machine query link without stealing focus', () => {
		const focusBtn = document.createElement('button');
		document.body.appendChild(focusBtn);
		focusBtn.focus();

		const target = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'macos-arm64',
			machineSlug: 'acme-api'
		});

		const aside = target.querySelector<HTMLElement>('aside[data-testid="ws-desktop-nudge"]');
		expect(aside).not.toBeNull();
		const titleId = aside!.getAttribute('aria-labelledby');
		expect(titleId).toBeTruthy();
		expect(target.querySelector(`#${titleId}`)?.textContent).toBe(DESKTOP_NUDGE_TITLE);

		const cta = target.querySelector<HTMLAnchorElement>('[data-testid="ws-desktop-nudge-cta"]');
		expect(cta?.textContent).toBe('Download for Mac');
		expect(cta?.getAttribute('href')).toBe('/download?machine=acme-api');
		expect(DESKTOP_NUDGE_COPY).toBe(
			'Open localhost ports, let agents use your Chrome, and get native alerts.'
		);
		expect(target.querySelector('.dn-say')?.textContent).toBe(DESKTOP_NUDGE_COPY);
		expect(target.querySelector('[data-testid="ws-desktop-nudge-dots"]')).not.toBeNull();
		expect(target.querySelector('[data-testid="ws-desktop-nudge-linux-controls"]')).toBeNull();
		expect(target.querySelector('[data-testid="ws-desktop-nudge-linux-icon"]')).toBeNull();
		expect(target.querySelector('.dn-tray-ico')).toBeNull();
		expect(target.querySelector('.dn-ext-ico')).toBeNull();
		expect(aside!.textContent).not.toContain('↗');
		expect(target.querySelectorAll('.dn-readout .dn-status-dot')).toHaveLength(2);

		// Non-blocking: never steals focus from the active Workspace control.
		expect(document.activeElement).toBe(focusBtn);
	});

	it('switches CTA label to Install for Linux on linux-x64, renders Linux window controls, and hides on unsupported OS', () => {
		const linuxTarget = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'linux-x64'
		});
		const linuxCta = linuxTarget.querySelector<HTMLAnchorElement>(
			'[data-testid="ws-desktop-nudge-cta"]'
		);
		expect(linuxCta?.textContent).toBe('Install for Linux');
		expect(linuxCta?.getAttribute('href')).toBe('/download');
		expect(linuxTarget.querySelector('[data-testid="ws-desktop-nudge-dots"]')).toBeNull();
		expect(linuxTarget.querySelector('[data-testid="ws-desktop-nudge-linux-icon"]')).toBeNull();
		expect(linuxTarget.querySelector('.dn-win-ico')).toBeNull();
		expect(linuxTarget.querySelector('.dn-tray-ico')).toBeNull();
		expect(linuxTarget.querySelector('.dn-ext-ico')).toBeNull();
		expect(linuxTarget.textContent).not.toContain('↗');
		const linuxControls = linuxTarget.querySelector<HTMLElement>(
			'[data-testid="ws-desktop-nudge-linux-controls"]'
		);
		expect(linuxControls).not.toBeNull();
		expect(linuxControls!.querySelectorAll('svg')).toHaveLength(3);
		expect(linuxTarget.querySelector('.dn-winbar')?.lastElementChild).toBe(linuxControls);

		const otherTarget = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'other'
		});
		expect(otherTarget.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
	});

	it('synchronizes bindable visible state across open, pause, and dismiss transitions', () => {
		const props = $state({
			previewOpen: true,
			paused: false,
			visible: false,
			desktopOs: 'macos-arm64' as const
		});
		const target = render(DesktopNudge, props);
		expect(props.visible).toBe(true);

		props.paused = true;
		flushSync();
		expect(props.visible).toBe(false);
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBeNull();

		props.paused = false;
		flushSync();
		expect(props.visible).toBe(true);

		target.querySelector<HTMLButtonElement>('[data-testid="ws-desktop-nudge-dismiss"]')!.click();
		flushSync();
		expect(props.visible).toBe(false);
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBe('1');
	});

	it('hides immediately when WorkspaceHost switches to desktop or __REPOSE_DESKTOP__ is present', () => {
		const target = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'macos-arm64'
		});
		expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).not.toBeNull();

		const desktopHost: WorkspaceHost = {
			...webHost,
			kind: 'desktop'
		};
		registerWorkspaceHost(desktopHost);
		flushSync();
		expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
	});

	it('pauses cleanly without writing dismissal to localStorage', () => {
		const pausedTarget = render(DesktopNudge, {
			previewOpen: true,
			paused: true,
			desktopOs: 'macos-arm64'
		});
		expect(pausedTarget.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBeNull();
	});

	it('dismisses via × close button, persists to localStorage, and calls onDismiss', () => {
		const onDismiss = vi.fn();
		const target = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'macos-arm64',
			onDismiss
		});
		const closeBtn = target.querySelector<HTMLButtonElement>(
			'[data-testid="ws-desktop-nudge-dismiss"]'
		);
		expect(closeBtn?.getAttribute('aria-label')).toBe('Dismiss');
		closeBtn!.click();
		flushSync();

		expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBe('1');
		expect(onDismiss).toHaveBeenCalledTimes(1);
	});

	it('persists dismissal when clicking the primary download CTA', () => {
		const onDismiss = vi.fn();
		const target = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'macos-x64',
			machineSlug: 'billing-worker',
			onDismiss
		});
		const cta = target.querySelector<HTMLAnchorElement>('[data-testid="ws-desktop-nudge-cta"]')!;
		cta.addEventListener('click', (e) => e.preventDefault());
		cta.click();
		flushSync();

		expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBe('1');
		expect(onDismiss).toHaveBeenCalledTimes(1);
	});

	it('dismisses on Escape only when no dialog[open] is open in the document', () => {
		const onDismiss = vi.fn();
		const target = render(DesktopNudge, {
			previewOpen: true,
			desktopOs: 'macos-arm64',
			onDismiss
		});

		const openDialog = document.createElement('dialog');
		openDialog.setAttribute('open', '');
		document.body.appendChild(openDialog);

		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		flushSync();
		expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).not.toBeNull();
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBeNull();
		expect(onDismiss).not.toHaveBeenCalled();

		openDialog.remove();
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		flushSync();
		expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
		expect(localStorage.getItem(DESKTOP_NUDGE_KEY)).toBe('1');
		expect(onDismiss).toHaveBeenCalledTimes(1);
	});

	it('gates visibility from live Workspace props and respects pre-stored localStorage dismissal', () => {
		const hiddenZeroMachines = render(DesktopNudge, {
			isHosted: true,
			initialized: true,
			machineCount: 0,
			desktopOs: 'macos-arm64'
		});
		expect(hiddenZeroMachines.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();

		const hiddenLocalMode = render(DesktopNudge, {
			isHosted: false,
			initialized: true,
			machineCount: 2,
			desktopOs: 'macos-arm64'
		});
		expect(hiddenLocalMode.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();

		const shownHosted = render(DesktopNudge, {
			isHosted: true,
			initialized: true,
			machineCount: 2,
			desktopOs: 'macos-arm64',
			machineSlug: 'acme-api'
		});
		expect(shownHosted.querySelector('[data-testid="ws-desktop-nudge"]')).not.toBeNull();

		localStorage.setItem(DESKTOP_NUDGE_KEY, '1');
		const alreadyDismissed = render(DesktopNudge, {
			isHosted: true,
			initialized: true,
			machineCount: 2,
			desktopOs: 'macos-arm64'
		});
		expect(alreadyDismissed.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
	});

	it('never shows or flashes on Android tablets in Desktop Site mode when high-entropy hints resolve to tablet', async () => {
		const origUa = Object.getOwnPropertyDescriptor(navigator, 'userAgent');
		const origPlatform = Object.getOwnPropertyDescriptor(navigator, 'platform');
		const origUaData = Object.getOwnPropertyDescriptor(navigator, 'userAgentData');
		let resolveHints!: (value: {
			platform: string;
			architecture: string;
			model: string;
			formFactors: string[];
		}) => void;
		const hintsPromise = new Promise<{
			platform: string;
			architecture: string;
			model: string;
			formFactors: string[];
		}>((resolve) => {
			resolveHints = resolve;
		});

		Object.defineProperty(navigator, 'userAgent', {
			configurable: true,
			value:
				'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36'
		});
		Object.defineProperty(navigator, 'platform', {
			configurable: true,
			value: 'Linux x86_64'
		});
		Object.defineProperty(navigator, 'userAgentData', {
			configurable: true,
			value: {
				platform: 'Linux',
				mobile: false,
				getHighEntropyValues: () => hintsPromise
			}
		});

		try {
			const target = render(DesktopNudge, {
				isHosted: true,
				initialized: true,
				machineCount: 2,
				machineSlug: 'acme-api'
			});

			// Fail closed while high-entropy refinement is in flight (zero flash).
			expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();

			resolveHints({
				platform: 'Android',
				architecture: 'arm',
				model: 'SM-X910',
				formFactors: ['Tablet']
			});
			await Promise.resolve();
			await Promise.resolve();
			flushSync();

			expect(target.querySelector('[data-testid="ws-desktop-nudge"]')).toBeNull();
		} finally {
			if (origUa) Object.defineProperty(navigator, 'userAgent', origUa);
			else delete (navigator as unknown as Record<string, unknown>).userAgent;
			if (origPlatform) Object.defineProperty(navigator, 'platform', origPlatform);
			else delete (navigator as unknown as Record<string, unknown>).platform;
			if (origUaData) Object.defineProperty(navigator, 'userAgentData', origUaData);
			else delete (navigator as unknown as Record<string, unknown>).userAgentData;
		}
	});
});
