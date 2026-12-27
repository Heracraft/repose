import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import type { OwnedHost } from '$lib/api/types';
import { freezeNote, freezeTo, freezeWarning } from '$lib/hostFreeze';

beforeAll(() => {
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

const { listHostsMock, setHostFreezeMock } = vi.hoisted(() => ({
	listHostsMock: vi.fn<() => Promise<OwnedHost[]>>(),
	setHostFreezeMock: vi.fn<(id: string, freeze: 'on' | 'off') => Promise<{ freeze: OwnedHost['freeze'] }>>()
}));

vi.mock('$app/paths', () => ({
	resolve: (p: string) => p
}));

vi.mock('$lib/api/client', () => ({
	listHosts: listHostsMock,
	createHost: vi.fn(),
	deleteHost: vi.fn(),
	restartHost: vi.fn(),
	getHostOp: vi.fn(),
	setHostFreeze: setHostFreezeMock,
	setHostUpdateHold: vi.fn(),
	clearHostUpdateHold: vi.fn()
}));

vi.mock('$lib/projects.svelte', () => ({
	projectsStore: { list: [] }
}));

import OwnHosts from './OwnHosts.svelte';

function makeHost(overrides: Partial<OwnedHost> = {}): OwnedHost {
	return {
		id: 'host-1',
		name: 'linux-srv',
		state: 'ready',
		provider: 'metal',
		arch: 'x86_64',
		mem_bytes: 32 * 2 ** 30,
		vcpus: 8,
		cores: 4,
		projects: 0,
		running_projects: 0,
		created_at: '2026-12-25T00:00:00Z',
		...overrides
	};
}

describe('hostFreeze helpers (I-2722)', () => {
	it('warns about disk exposure whenever tpm is false (all 3 bypass paths)', () => {
		const expectedWarning =
			'linux-srv has no TPM chip, so anyone with its disk can read what a frozen machine had in memory, secrets included.';

		// Path 1: TPM server lacking tpm2-tools -> state=no_tools, tpm=false
		const tpmNoTools = makeHost({ freeze: { state: 'no_tools', tpm: false } });
		expect(freezeTo(tpmNoTools)).toBeUndefined();
		expect(freezeWarning(tpmNoTools, 'on')).toBe(expectedWarning);
		expect(freezeNote(tpmNoTools)).toContain("Run repose's installer on it again.");

		// Path 2: Non-TPM server lacking cryptsetup/btrfs-progs -> state=no_tools, tpm=false
		const noTpmNoTools = makeHost({ freeze: { state: 'no_tools', tpm: false } });
		expect(freezeTo(noTpmNoTools)).toBeUndefined();
		expect(freezeWarning(noTpmNoTools, 'on')).toBe(expectedWarning);

		// Path 3: Non-TPM server turned off earlier -> state=off, choice=off, tpm=false
		const noTpmOff = makeHost({ freeze: { state: 'off', choice: 'off', tpm: false } });
		expect(freezeTo(noTpmOff)).toBe('on');
		expect(freezeWarning(noTpmOff, 'on')).toBe(expectedWarning);

		// Standard non-TPM server -> state=no_tpm, tpm=false
		const noTpm = makeHost({ freeze: { state: 'no_tpm', tpm: false } });
		expect(freezeTo(noTpm)).toBe('on');
		expect(freezeWarning(noTpm, 'on')).toBe(expectedWarning);
		expect(freezeNote(noTpm)).toContain('no TPM chip');
	});

	it('does not show the disk-exposure warning when key is TPM-sealed', () => {
		const tpmOff = makeHost({ freeze: { state: 'off', choice: 'off', tpm: true } });
		expect(freezeTo(tpmOff)).toBe('on');
		expect(freezeWarning(tpmOff, 'on')).toBe(
			"linux-srv saves a machine's memory to its disk, encrypted, after an hour paused."
		);
	});

	it('flips button target immediately from stored choice even while state is stale', () => {
		// Offline host or delayed heartbeat: choice=on while state is still no_tpm.
		const staleOn = makeHost({
			state: 'unreachable',
			freeze: { state: 'no_tpm', choice: 'on', tpm: false }
		});
		expect(freezeTo(staleOn)).toBe('off');
		expect(freezeNote(staleOn)).toBeUndefined();

		const staleOff = makeHost({
			state: 'unreachable',
			freeze: { state: 'on', choice: 'off', tpm: true }
		});
		expect(freezeTo(staleOff)).toBe('on');
	});
});

describe('OwnHosts freeze UI (I-2722)', () => {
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

	it('shows the no-TPM disk-exposure warning when turning a non-TPM host back on after off', async () => {
		const host = makeHost({ freeze: { state: 'off', choice: 'off', tpm: false } });
		listHostsMock.mockResolvedValue([host]);

		app = mount(OwnHosts, { target: document.body });
		await settle();

		const btn = document.getElementById('host-freeze-host-1') as HTMLButtonElement;
		expect(btn?.textContent?.trim()).toBe('Turn on freezing…');
		btn.click();
		flushSync();

		const dialog = document.querySelector('[data-testid="confirm-freeze-host"]');
		expect(dialog?.textContent).toContain(
			'linux-srv has no TPM chip, so anyone with its disk can read what a frozen machine had in memory, secrets included.'
		);
	});

	it('shows the encrypted-save copy when turning a TPM-sealed host back on after off', async () => {
		const host = makeHost({ freeze: { state: 'off', choice: 'off', tpm: true } });
		listHostsMock.mockResolvedValue([host]);

		app = mount(OwnHosts, { target: document.body });
		await settle();

		const btn = document.getElementById('host-freeze-host-1') as HTMLButtonElement;
		btn.click();
		flushSync();

		const dialog = document.querySelector('[data-testid="confirm-freeze-host"]');
		expect(dialog?.textContent).toContain(
			"linux-srv saves a machine's memory to its disk, encrypted, after an hour paused."
		);
		expect(dialog?.textContent).not.toContain('no TPM chip');
	});

	it('updates the button label immediately after PUT /freeze even if state lags behind choice', async () => {
		const before = makeHost({ freeze: { state: 'no_tpm', tpm: false } });
		const staleAfter = makeHost({ freeze: { state: 'no_tpm', choice: 'on', tpm: false } });
		listHostsMock.mockResolvedValueOnce([before]).mockResolvedValueOnce([staleAfter]);
		setHostFreezeMock.mockResolvedValue({ freeze: { state: 'no_tpm', choice: 'on', tpm: false } });

		app = mount(OwnHosts, { target: document.body });
		await settle();

		const btn = document.getElementById('host-freeze-host-1') as HTMLButtonElement;
		expect(btn.textContent?.trim()).toBe('Turn on freezing…');
		btn.click();
		flushSync();

		const confirmBtn = Array.from(
			document.querySelectorAll<HTMLButtonElement>('[data-testid="confirm-freeze-host"] button')
		).find((b) => b.textContent?.trim() === 'Turn on');
		expect(confirmBtn).toBeTruthy();
		confirmBtn!.click();
		await settle();

		expect(setHostFreezeMock).toHaveBeenCalledWith('host-1', 'on');
		const updatedBtn = document.getElementById('host-freeze-host-1') as HTMLButtonElement;
		expect(updatedBtn.textContent?.trim()).toBe('Turn off freezing…');
	});
});
