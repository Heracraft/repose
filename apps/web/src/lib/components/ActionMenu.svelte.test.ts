// The overflow menu by keyboard: focus moves in when it opens, the arrows
// move through the items, and Escape or a choice puts focus back on the trigger.
import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ActionMenu from './ActionMenu.svelte';

describe('ActionMenu by keyboard', () => {
	let app: ReturnType<typeof mount> | undefined;
	afterEach(() => {
		if (app) unmount(app);
		app = undefined;
		document.body.innerHTML = '';
	});

	function open(items: { label: string; onclick: () => void; disabled?: boolean }[]) {
		app = mount(ActionMenu, { target: document.body, props: { label: 'More', items } });
		const trigger = document.querySelector<HTMLButtonElement>('.am-trigger')!;
		trigger.focus();
		trigger.click();
		flushSync();
		return trigger;
	}
	const press = (key: string) => {
		document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));
		flushSync();
	};
	const focused = () => document.activeElement?.textContent?.trim();

	it('moves focus in, through the items, and back out', () => {
		const second = vi.fn();
		const trigger = open([
			{ label: 'One', onclick: () => {} },
			{ label: 'Off', onclick: () => {}, disabled: true },
			{ label: 'Two', onclick: second }
		]);
		expect(focused()).toBe('One');
		press('ArrowDown');
		expect(focused()).toBe('Two');
		press('ArrowDown');
		expect(focused()).toBe('One');
		press('ArrowUp');
		expect(focused()).toBe('Two');
		press('Escape');
		expect(document.querySelector('.am-menu')).toBeNull();
		expect(document.activeElement).toBe(trigger);

		trigger.click();
		flushSync();
		press('End');
		(document.activeElement as HTMLButtonElement).click();
		flushSync();
		expect(second).toHaveBeenCalledOnce();
		expect(document.activeElement).toBe(trigger);
	});
});
