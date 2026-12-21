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
