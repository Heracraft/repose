import { afterEach, describe, expect, it } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import InfoTooltip from './InfoTooltip.svelte';

describe('InfoTooltip (I-2743)', () => {
	let host: HTMLDivElement | undefined;
	let app: ReturnType<typeof mount> | undefined;

	afterEach(() => {
		if (app) {
			unmount(app);
			app = undefined;
		}
		host?.remove();
		host = undefined;
		document.querySelectorAll('[data-testid="state-note-tooltip"]').forEach((n) => n.remove());
	});

	function renderTip(lines = ['Thaws once you unlock mac-mini; its memory is kept.']) {
		host = document.createElement('div');
		host.className = 'hk';
		const cell = document.createElement('div');
		cell.style.overflow = 'hidden';
		host.appendChild(cell);
		document.body.appendChild(host);
		app = mount(InfoTooltip, {
			target: cell,
			props: {
				lines,
				label: 'State details for macmem-u',
				testid: 'row-state-note',
				waits: 'unlock'
			}
		});
		flushSync();
		const btn = cell.querySelector<HTMLButtonElement>('[data-testid="row-state-note"]')!;
		return { host, cell, btn };
	}

	it('opens on focus, portals outside overflow container, and closes on Escape', () => {
		const { host: hk, cell, btn } = renderTip();
		expect(btn.getAttribute('aria-label')).toBe('State details for macmem-u');
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		expect(btn.getAttribute('data-waits')).toBe('unlock');
		expect(document.querySelector('[role="tooltip"]')).toBeNull();

		btn.dispatchEvent(new FocusEvent('focus'));
		flushSync();

		const tip = document.querySelector<HTMLElement>('[role="tooltip"]');
		expect(tip).not.toBeNull();
		expect(tip?.textContent).toContain('Thaws once you unlock mac-mini; its memory is kept.');
		expect(tip?.parentElement).toBe(hk);
		expect(cell.contains(tip)).toBe(false);
		expect(btn.getAttribute('aria-describedby')).toBe(tip?.id);
		expect(btn.getAttribute('aria-expanded')).toBe('true');

		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).toBeNull();
		expect(btn.getAttribute('aria-expanded')).toBe('false');
	});

	it('toggles on click without bubbling to a parent row click handler, and closes on outside click', () => {
		const { cell, btn } = renderTip();
		let parentClicks = 0;
		cell.addEventListener('click', () => {
			parentClicks += 1;
		});

		btn.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		btn.dispatchEvent(new FocusEvent('focus'));
		btn.click();
		flushSync();

		expect(parentClicks).toBe(0);
		expect(document.querySelector('[role="tooltip"]')).not.toBeNull();

		// Clicking outside dismisses it.
		document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).toBeNull();

		// Clicking open then clicking again toggles closed.
		btn.click();
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).not.toBeNull();
		btn.click();
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).toBeNull();
	});

	it('removes portaled tooltip cleanly on unmount', () => {
		const { btn } = renderTip();
		btn.click();
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).not.toBeNull();

		unmount(app!);
		app = undefined;
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).toBeNull();
	});

	it('still opens on keyboard focus after an aborted pointerdown drag-off', () => {
		const { btn } = renderTip();
		btn.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		window.dispatchEvent(new Event('pointerup', { bubbles: true }));
		flushSync();

		btn.dispatchEvent(new FocusEvent('focus'));
		flushSync();
		expect(document.querySelector('[role="tooltip"]')).not.toBeNull();
	});
});
