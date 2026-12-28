// The overlay's quick-start mention: where it shows, what its one action
// does, and that the CLI walkthrough around it is whole. Roles and structure
// only; the sentences are free to change.
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import OnboardingOverlay from './OnboardingOverlay.svelte';

if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

// jsdom has no matchMedia and no ResizeObserver; CommandList uses both.
window.matchMedia ??= ((query: string) => ({
	matches: false,
	media: query,
	onchange: null,
	addEventListener: () => {},
	removeEventListener: () => {},
	addListener: () => {},
	removeListener: () => {},
	dispatchEvent: () => false
})) as typeof window.matchMedia;

globalThis.ResizeObserver ??= class {
	observe() {}
	unobserve() {}
	disconnect() {}
} as typeof ResizeObserver;

let comp: ReturnType<typeof mount> | undefined;
let target: HTMLElement | undefined;

function render(props: Record<string, unknown>) {
	target = document.createElement('div');
	document.body.appendChild(target);
	comp = mount(OnboardingOverlay, {
		target,
		props: { open: true, slug: 'acme-api', onclose: () => {}, ...props } as never
	});
	flushSync();
	return target;
}

afterEach(() => {
	if (comp) unmount(comp);
	target?.remove();
	comp = undefined;
});

const pips = (el: HTMLElement) => el.querySelectorAll('.pip').length;
const quick = (el: HTMLElement) =>
	el.querySelector<HTMLElement>('[data-testid="onboarding-quick-start"]');

describe('OnboardingOverlay quick start', () => {
	it('the walkthrough is the three CLI steps, with no choice between starts', () => {
		const el = render({ mode: 'walkthrough', step: 0 });
		expect(pips(el)).toBe(3);
		expect(el.querySelector('.cl')).not.toBeNull();
		expect(el.querySelectorAll('input[type="radio"]')).toHaveLength(0);
	});

	it('walkthrough step 1 mentions it once, as a footer link to Workspace on the machine', () => {
		const el = render({ mode: 'walkthrough', step: 0 });
		expect(el.querySelectorAll('[data-testid="onboarding-quick-start"]')).toHaveLength(1);
		const link = quick(el)!;
		expect(link.tagName).toBe('A');
		expect(link.closest('footer')).not.toBeNull();
		expect(link.getAttribute('href')).toContain('/workspace/acme-api');
	});

	it('the later walkthrough steps do not mention it', () => {
		for (const step of [1, 2]) {
			const el = render({ mode: 'walkthrough', step });
			expect(quick(el)).toBeNull();
			unmount(comp!);
			target?.remove();
			comp = undefined;
		}
	});

	it('workspace-first: its action asks for the new machine form and dismisses', () => {
		const onquickstart = vi.fn();
		const onclose = vi.fn();
		const el = render({ mode: 'workspace-first', onquickstart, onclose });
		const button = quick(el)!;
		expect(button.tagName).toBe('BUTTON');
		expect(button.closest('footer')).not.toBeNull();
		button.click();
		flushSync();
		expect(onquickstart).toHaveBeenCalledTimes(1);
		expect(onclose).toHaveBeenCalledTimes(1);
	});

	it('workspace-first with no action to offer mentions nothing', () => {
		const el = render({ mode: 'workspace-first' });
		expect(quick(el)).toBeNull();
	});

	it('stays below the primary action: it is never a primary button', () => {
		const el = render({ mode: 'walkthrough', step: 0 });
		expect(quick(el)!.classList.contains('hk-btn')).toBe(false);
		expect(el.querySelectorAll('.hk-btn')).toHaveLength(1);
	});

	it('the nudge does not mention it', () => {
		const el = render({ mode: 'workspace-nudge' });
		expect(quick(el)).toBeNull();
	});
});

describe('OnboardingOverlay Desktop CTAs', () => {
	it('walkthrough step 3 makes OS-specific Desktop download primary and Open in browser secondary', () => {
		const onclose = vi.fn();
		const el = render({
			mode: 'walkthrough',
			step: 2,
			slug: 'acme-api',
			desktopOs: 'macos-arm64',
			onclose
		});

		expect(el.querySelector('[data-scene="workspace"]')).not.toBeNull();
		expect(el.querySelector('.winbar')).not.toBeNull();

		const download = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-download-desktop"]'
		)!;
		const openBrowser = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-open-workspace"]'
		)!;
		expect(download).not.toBeNull();
		expect(openBrowser).not.toBeNull();
		expect(download.textContent?.trim()).toBe('Download for Mac');
		expect(download.classList.contains('hk-btn')).toBe(true);
		expect(openBrowser.classList.contains('hk-btn-ghost')).toBe(true);
		expect(download.getAttribute('href')).toBe('/download?machine=acme-api');
		expect(openBrowser.getAttribute('href')).toContain('/workspace/acme-api');

		const buttons = [...el.querySelectorAll('footer button')].map((b) => b.textContent?.trim());
		expect(buttons).toContain('Back');

		download.addEventListener('click', (e) => e.preventDefault());
		download.click();
		flushSync();
		expect(onclose).toHaveBeenCalledTimes(1);
	});

	it('adapts the primary CTA label on Linux desktop', () => {
		const el = render({
			mode: 'walkthrough',
			step: 2,
			slug: 'acme-api',
			desktopOs: 'linux-x64'
		});
		const download = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-download-desktop"]'
		)!;
		expect(download.textContent?.trim()).toBe('Install for Linux');
	});

	it('omits ?machine= query parameter when slug is empty', () => {
		const el = render({ mode: 'walkthrough', step: 2, slug: '', desktopOs: 'macos-arm64' });
		const download = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-download-desktop"]'
		)!;
		const openBrowser = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-open-workspace"]'
		)!;
		expect(download.getAttribute('href')).toBe('/download');
		expect(openBrowser.getAttribute('href')).toBe('/workspace');
	});

	it('post-CLI corner nudge offers OS-specific Desktop download primary and Open in browser secondary', () => {
		const onclose = vi.fn();
		const el = render({
			mode: 'workspace-nudge',
			slug: 'acme-api',
			desktopOs: 'macos-arm64',
			onclose
		});

		expect(el.querySelector('.nudge-title')?.textContent?.trim()).toBe('Get Repose Desktop');
		expect(el.querySelector('.winbar')).toBeNull();

		const download = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-download-desktop"]'
		)!;
		const openBrowser = el.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-open-workspace"]'
		)!;
		expect(download).not.toBeNull();
		expect(openBrowser).not.toBeNull();
		expect(download.textContent?.trim()).toBe('Download for Mac');
		expect(download.classList.contains('hk-btn')).toBe(true);
		expect(openBrowser.classList.contains('hk-btn-ghost')).toBe(true);
		expect(download.getAttribute('href')).toBe('/download?machine=acme-api');
		expect(openBrowser.getAttribute('href')).toContain('/workspace/acme-api');

		openBrowser.addEventListener('click', (e) => e.preventDefault());
		openBrowser.click();
		flushSync();
		expect(onclose).toHaveBeenCalledTimes(1);
	});

	it('falls back to web Workspace without a dead-end Desktop CTA on mobile or unsupported OS', () => {
		const step3 = render({
			mode: 'walkthrough',
			step: 2,
			slug: 'acme-api',
			desktopOs: 'other'
		});
		expect(step3.querySelector('[data-testid="onboarding-download-desktop"]')).toBeNull();
		expect(step3.querySelector('[data-testid="onboarding-done"]')).not.toBeNull();
		expect(step3.querySelector('.winbar')).toBeNull();
		unmount(comp!);
		target?.remove();
		comp = undefined;

		const nudge = render({
			mode: 'workspace-nudge',
			slug: 'acme-api',
			desktopOs: 'other'
		});
		expect(nudge.querySelector('.nudge-title')?.textContent?.trim()).toBe('Try Workspace');
		expect(nudge.querySelector('[data-testid="onboarding-download-desktop"]')).toBeNull();
		const openWs = nudge.querySelector<HTMLAnchorElement>(
			'[data-testid="onboarding-open-workspace"]'
		)!;
		expect(openWs).not.toBeNull();
		expect(openWs.classList.contains('hk-btn')).toBe(true);
		expect(openWs.textContent?.trim()).toBe('Open Workspace');
	});

	it('fails closed without flashing the Desktop nudge on Android tablets in Desktop Site mode', async () => {
		const origUa = Object.getOwnPropertyDescriptor(navigator, 'userAgent');
		const origPlatform = Object.getOwnPropertyDescriptor(navigator, 'platform');
		const origUaData = Object.getOwnPropertyDescriptor(navigator, 'userAgentData');
		let resolveHints!: (value: { platform: string; formFactors: string[] }) => void;
		const hintsPromise = new Promise<{ platform: string; formFactors: string[] }>((resolve) => {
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
			const el = render({ mode: 'workspace-nudge', slug: 'acme-api' });

			// Stays on the web Workspace copy while async OS refinement is pending (no Desktop flash).
			expect(el.querySelector('.nudge-title')?.textContent?.trim()).toBe('Try Workspace');
			expect(el.querySelector('[data-testid="onboarding-download-desktop"]')).toBeNull();

			resolveHints({ platform: 'Android', formFactors: ['Tablet'] });
			await Promise.resolve();
			await Promise.resolve();
			flushSync();

			expect(el.querySelector('.nudge-title')?.textContent?.trim()).toBe('Try Workspace');
			expect(el.querySelector('[data-testid="onboarding-download-desktop"]')).toBeNull();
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
