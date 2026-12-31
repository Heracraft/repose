import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import type { ApiToken } from '$lib/api/types';

beforeAll(() => {
	if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
		window.matchMedia = (query: string) =>
			({
				matches: false,
				media: query,
				onchange: null,
				addEventListener: () => {},
				removeEventListener: () => {},
				addListener: () => {},
				removeListener: () => {},
				dispatchEvent: () => false
			}) as MediaQueryList;
	}
	if (typeof globalThis.ResizeObserver === 'undefined') {
		globalThis.ResizeObserver = class {
			observe() {}
			unobserve() {}
			disconnect() {}
		};
	}
	if (typeof HTMLDialogElement !== 'undefined' && !HTMLDialogElement.prototype.showModal) {
		HTMLDialogElement.prototype.showModal = function () {
			this.setAttribute('open', '');
		};
		HTMLDialogElement.prototype.close = function () {
			this.removeAttribute('open');
		};
	}
});

const { listTokensMock, createTokenMock, deleteTokenMock } = vi.hoisted(() => ({
	listTokensMock: vi.fn<() => Promise<ApiToken[]>>(),
	createTokenMock: vi.fn<(body: unknown) => Promise<ApiToken>>(),
	deleteTokenMock: vi.fn<(name: string) => Promise<void>>()
}));

vi.mock('$app/paths', () => ({
	resolve: (p: string) => p
}));

vi.mock('$lib/api/client', () => ({
	listTokens: listTokensMock,
	createToken: createTokenMock,
	deleteToken: deleteTokenMock
}));

vi.mock('$lib/api/toast', () => ({
	toastApiError: vi.fn()
}));

vi.mock('$lib/projects.svelte', () => ({
	projectsStore: { list: [], refresh: vi.fn().mockResolvedValue(undefined) }
}));

import ApiTokens from './ApiTokens.svelte';

describe('ApiTokens name normalization and dialog error handling', () => {
	let app: ReturnType<typeof mount> | undefined;

	afterEach(() => {
		if (app) unmount(app);
		app = undefined;
		document.body.innerHTML = '';
		vi.clearAllMocks();
	});

	async function settle() {
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
	}

	function typeName(value: string) {
		const input = document.getElementById('tdlg-name') as HTMLInputElement;
		input.value = value;
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		return input;
	}

	it('accepts uppercase and underscore token names verbatim and normalizes spaces', async () => {
		listTokensMock.mockResolvedValue([]);
		createTokenMock.mockResolvedValue({
			id: 'tok-1',
			name: 'NEON_FOUNDER',
			prefix: 'rpt_efpzL7kV',
			token: 'rpt_efpzL7kVETUv7Ud4JsUkDjJZMRAX_vFYQbp0e4geVP4',
			scopes: ['read'],
			project: null,
			expires_at: '2027-01-28T00:00:00Z',
			created_at: '2026-12-29T00:00:00Z',
			last_used_at: null,
			revoked_at: null
		});

		app = mount(ApiTokens, { target: document.body });
		await settle();

		(document.getElementById('token-create-open') as HTMLButtonElement).click();
		flushSync();

		// Uppercase with hyphens or underscores stays verbatim with no Saved as note.
		typeName('NEON-FOUNDER');
		expect(document.getElementById('tdlg-name-saved')).toBeNull();

		// Spaces turn into hyphens while preserving case.
		typeName('Neon Founder');
		expect(document.getElementById('tdlg-name-saved')?.textContent).toContain(
			'Saved as Neon-Founder'
		);

		// Submit an uppercase+underscore name verbatim.
		typeName('NEON_FOUNDER');
		expect(document.getElementById('tdlg-name-saved')).toBeNull();

		const form = document.querySelector('[data-testid="token-dialog"] form') as HTMLFormElement;
		form.dispatchEvent(new Event('submit', { cancelable: true }));
		await settle();

		expect(createTokenMock).toHaveBeenCalledWith(
			expect.objectContaining({ name: 'NEON_FOUNDER', scopes: ['read'], expires_in_days: 30 })
		);
		expect(document.querySelector('[data-testid="token-value"]')?.textContent).toContain(
			'rpt_efpzL7kVETUv7Ud4JsUkDjJZMRAX_vFYQbp0e4geVP4'
		);
	});

	it('clears validation errors on input and refuses names over 32 characters', async () => {
		listTokensMock.mockResolvedValue([]);
		app = mount(ApiTokens, { target: document.body });
		await settle();

		(document.getElementById('token-create-open') as HTMLButtonElement).click();
		flushSync();

		typeName('---');
		const form = document.querySelector('[data-testid="token-dialog"] form') as HTMLFormElement;
		form.dispatchEvent(new Event('submit', { cancelable: true }));
		flushSync();

		expect(document.getElementById('tdlg-name-error')?.textContent).toContain(
			'starting with a letter or digit'
		);
		expect(createTokenMock).not.toHaveBeenCalled();

		// Typing immediately clears the stale error.
		typeName('NEON-FOUNDER');
		expect(document.getElementById('tdlg-name-error')).toBeNull();

		// Over-length name is refused cleanly without silent truncation.
		typeName('A'.repeat(33));
		form.dispatchEvent(new Event('submit', { cancelable: true }));
		flushSync();
		expect(document.getElementById('tdlg-name-error')?.textContent).toContain('at most 32');
	});
});
