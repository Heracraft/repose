import { describe, expect, it } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';

import ScopeValue from './ScopeValue.svelte';

const NINE_PART_AZURE =
	'acr:edit:rag-prod,containerapps:edit:rag-prod,keyvault:edit:rag-prod,logs:read:rag-prod,monitor:read:rag-prod,openai:edit:rag-prod,postgres:edit:rag-prod,resources:edit:rag-prod,storage:edit:rag-prod';

describe('ScopeValue', () => {
	it('collapses a 9-part grant to +6 more and toggles full text on click', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const c = mount(ScopeValue, { target, props: { scope: NINE_PART_AZURE } });
		flushSync();

		expect(target.textContent).toContain('Edit acr, containerapps, keyvault in rag-prod');
		expect(target.textContent).not.toContain('storage');
		const btn = target.querySelector<HTMLButtonElement>('[data-testid="scope-more"]');
		expect(btn?.textContent?.trim()).toBe('+6 more');
		expect(btn?.getAttribute('aria-expanded')).toBe('false');

		btn?.click();
		flushSync();
		expect(target.textContent).toContain('storage');
		expect(target.textContent).toContain('read logs, monitor in rag-prod');
		expect(btn?.textContent?.trim()).toBe('Show less');
		expect(btn?.getAttribute('aria-expanded')).toBe('true');

		btn?.click();
		flushSync();
		expect(btn?.textContent?.trim()).toBe('+6 more');

		unmount(c);
		target.remove();
	});

	it('renders named presets in mono with no expand button', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const c = mount(ScopeValue, { target, props: { scope: 'editor' } });
		flushSync();

		const el = target.querySelector('[data-testid="scope-value"]');
		expect(el?.classList.contains('hk-mono')).toBe(true);
		expect(el?.textContent?.trim()).toBe('editor');
		expect(target.querySelector('[data-testid="scope-more"]')).toBeNull();

		unmount(c);
		target.remove();
	});
});
