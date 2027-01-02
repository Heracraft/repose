import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import type { HostStorage, OwnedHost } from '$lib/api/types';
import { freezeNote, freezeTo, freezeWarning } from '$lib/hostFreeze';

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
	// CodeCopy reads a media query for its Copy label.
	if (typeof window.matchMedia !== 'function') {
		window.matchMedia = ((query: string) => ({
			matches: false,
			media: query,
			onchange: null,
			addEventListener() {},
			removeEventListener() {},
			addListener() {},
			removeListener() {},
			dispatchEvent: () => false
		})) as unknown as typeof window.matchMedia;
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

const {
	listHostsMock,
	createHostMock,
	setHostFreezeMock,
	deleteHostMock,
	getHostStorageMock,
	putHostStorageMock,
	testHostStorageMock,
	deleteHostStorageMock,
	projects
} = vi.hoisted(() => ({
	listHostsMock: vi.fn<() => Promise<OwnedHost[]>>(),
	createHostMock: vi.fn<(body: unknown) => Promise<OwnedHost>>(),
	setHostFreezeMock:
		vi.fn<(id: string, freeze: 'on' | 'off') => Promise<{ freeze: OwnedHost['freeze'] }>>(),
	deleteHostMock: vi.fn<(id: string, opts?: { force?: boolean }) => Promise<void>>(),
	getHostStorageMock: vi.fn<() => Promise<HostStorage>>(async () => ({ configured: false })),
	putHostStorageMock: vi.fn<(body: unknown) => Promise<HostStorage>>(),
	testHostStorageMock: vi.fn<() => Promise<{ ok: boolean }>>(),
	deleteHostStorageMock: vi.fn<() => Promise<HostStorage>>(),
	projects: {
		list: [] as { id: string; name: string; host_id: string; state: string }[],
		refresh: vi.fn<(maxAge?: number) => Promise<void>>(async () => {})
	}
}));

vi.mock('$app/paths', () => ({
	resolve: (p: string) => p
}));

vi.mock('$lib/api/client', () => ({
	listHosts: listHostsMock,
	createHost: createHostMock,
	deleteHost: deleteHostMock,
	restartHost: vi.fn(),
	getHostOp: vi.fn(),
	setHostFreeze: setHostFreezeMock,
	setHostVoice: vi.fn(),
	setHostUpdateHold: vi.fn(),
	clearHostUpdateHold: vi.fn(),
	getHostStorage: getHostStorageMock,
	putHostStorage: putHostStorageMock,
	testHostStorage: testHostStorageMock,
	deleteHostStorage: deleteHostStorageMock
}));

vi.mock('$lib/projects.svelte', () => ({
	projectsStore: projects
}));

import OwnHosts from './OwnHosts.svelte';

/** Opens a row's menu and presses the item with that id. */
function pickAction(hostId: string, itemId: string) {
	document.getElementById(`host-actions-${hostId}`)!.click();
	flushSync();
	const item = document.getElementById(itemId) as HTMLButtonElement;
	item.click();
	flushSync();
}

async function settle() {
	for (let i = 0; i < 6; i++) await Promise.resolve();
	flushSync();
}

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

	it('shows the no-TPM disk-exposure warning when turning a non-TPM host back on after off', async () => {
		const host = makeHost({ freeze: { state: 'off', choice: 'off', tpm: false } });
		listHostsMock.mockResolvedValue([host]);

		app = mount(OwnHosts, { target: document.body });
		await settle();

		pickAction('host-1', 'host-freeze-host-1');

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

		pickAction('host-1', 'host-freeze-host-1');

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

		document.getElementById('host-actions-host-1')!.click();
		flushSync();
		const item = document.getElementById('host-freeze-host-1') as HTMLButtonElement;
		expect(item.textContent?.trim()).toBe('Turn on freezing…');
		item.click();
		flushSync();

		const confirmBtn = Array.from(
			document.querySelectorAll<HTMLButtonElement>('[data-testid="confirm-freeze-host"] button')
		).find((b) => b.textContent?.trim() === 'Turn on');
		expect(confirmBtn).toBeTruthy();
		confirmBtn!.click();
		await settle();

		expect(setHostFreezeMock).toHaveBeenCalledWith('host-1', 'on');
		document.getElementById('host-actions-host-1')!.click();
		flushSync();
		const updated = document.getElementById('host-freeze-host-1') as HTMLButtonElement;
		expect(updated.textContent?.trim()).toBe('Turn off freezing…');
	});
});

describe('OwnHosts row actions and removal (I-2773)', () => {
	let app: ReturnType<typeof mount> | undefined;

	afterEach(() => {
		if (app) unmount(app);
		app = undefined;
		document.body.innerHTML = '';
		projects.list = [];
		vi.clearAllMocks();
	});

	const mac = (overrides: Partial<OwnedHost> = {}) =>
		makeHost({
			id: 'mac-1',
			name: 'mac-mini',
			provider: 'mac',
			arch: 'aarch64',
			can_restart: true,
			registered_at: '2026-12-25T00:00:00Z',
			...overrides
		});

	const confirmRemove = () =>
		document.querySelector<HTMLElement>('[data-testid="confirm-remove-host"]')!;
	const pressRemove = () =>
		Array.from(confirmRemove().querySelectorAll<HTMLButtonElement>('button'))
			.find((b) => b.textContent?.trim() === 'Remove')!
			.click();

	it('puts a row with several actions behind one menu, Remove last', async () => {
		listHostsMock.mockResolvedValue([mac()]);
		app = mount(OwnHosts, { target: document.body });
		await settle();

		const cell = document.querySelector('td.hk-cell-act')!;
		expect(cell.querySelectorAll('button')).toHaveLength(1);
		const trigger = document.getElementById('host-actions-mac-1')!;
		expect(trigger.getAttribute('aria-haspopup')).toBe('menu');
		trigger.click();
		flushSync();
		const items = Array.from(document.querySelectorAll('[role="menuitem"]'));
		expect(items.length).toBeGreaterThan(1);
		expect(items[items.length - 1].id).toBe('host-remove-mac-1');
	});

	it('gives a row with one action its button, with no menu', async () => {
		listHostsMock.mockResolvedValue([makeHost({ state: 'draining' })]);
		app = mount(OwnHosts, { target: document.body });
		await settle();

		const only = document.getElementById('host-actions-host-1')!;
		expect(only.getAttribute('aria-haspopup')).toBe('dialog');
		only.click();
		flushSync();
		expect(confirmRemove()).toBeTruthy();
	});

	it('names the machines, removes an answering host in one press, then shows the uninstall line', async () => {
		projects.list = [
			{ id: 'p1', name: 'nuru', host_id: 'mac-1', state: 'running' },
			{ id: 'p2', name: 'velox', host_id: 'mac-1', state: 'stopped' },
			{ id: 'p3', name: 'elsewhere', host_id: 'other', state: 'running' }
		];
		listHostsMock.mockResolvedValue([mac({ projects: 2, running_projects: 1, snapshots: 3 })]);
		deleteHostMock.mockResolvedValue();
		app = mount(OwnHosts, { target: document.body });
		await settle();

		pickAction('mac-1', 'host-remove-mac-1');
		await settle();
		// Opening the question reads the hosts and the projects again.
		expect(listHostsMock.mock.calls.length).toBeGreaterThan(1);
		expect(projects.refresh).toHaveBeenCalled();

		const question = confirmRemove().textContent ?? '';
		expect(question).toContain('nuru');
		expect(question).toContain('velox');
		expect(question).not.toContain('elsewhere');
		// The uninstall line belongs to the step after the removal.
		expect(confirmRemove().querySelector('.code-copy')).toBeNull();
		expect(document.querySelector('[data-testid="host-uninstall-mac"]')).toBeNull();

		listHostsMock.mockResolvedValue([]);
		projects.refresh.mockClear();
		pressRemove();
		await settle();

		expect(deleteHostMock).toHaveBeenCalledWith('mac-1', { force: true });
		expect(projects.refresh).toHaveBeenCalledWith(0);
		expect(document.querySelector('[data-testid="confirm-remove-host"]')).toBeNull();
		const after = document.querySelector('[data-testid="host-removed-dialog"]')!;
		expect(after.querySelector('[data-testid="host-uninstall-mac"] .code-copy')).toBeTruthy();
		expect(after.querySelector('[data-testid="host-uninstall-x86"]')).toBeNull();
	});

	it('does not force a host with no machines, and gives a Linux host its own line', async () => {
		listHostsMock.mockResolvedValue([makeHost({ registered_at: '2026-12-25T00:00:00Z' })]);
		deleteHostMock.mockResolvedValue();
		app = mount(OwnHosts, { target: document.body });
		await settle();

		pickAction('host-1', 'host-remove-host-1');
		await settle();
		listHostsMock.mockResolvedValue([]);
		pressRemove();
		await settle();

		expect(deleteHostMock).toHaveBeenCalledWith('host-1', { force: false });
		expect(document.querySelector('[data-testid="host-uninstall-x86"] .code-copy')).toBeTruthy();
	});

	it('closes without an uninstall line for a host that never joined', async () => {
		listHostsMock.mockResolvedValue([
			makeHost({ state: 'registering', arch: undefined, mem_bytes: 0 })
		]);
		deleteHostMock.mockResolvedValue();
		app = mount(OwnHosts, { target: document.body });
		await settle();

		pickAction('host-1', 'host-remove-host-1');
		await settle();
		listHostsMock.mockResolvedValue([]);
		pressRemove();
		await settle();

		expect(deleteHostMock).toHaveBeenCalledWith('host-1', { force: false });
		expect(document.querySelector('[data-testid="confirm-remove-host"]')).toBeNull();
		expect(document.querySelector('[data-testid="host-removed-dialog"]')).toBeNull();
	});

	it('shows a failed removal inside the question and keeps it open', async () => {
		listHostsMock.mockResolvedValue([mac()]);
		deleteHostMock.mockRejectedValue(new Error('offline'));
		app = mount(OwnHosts, { target: document.body });
		await settle();

		pickAction('mac-1', 'host-remove-mac-1');
		await settle();
		pressRemove();
		await settle();

		const alert = confirmRemove().querySelector('[role="alert"]');
		expect(alert?.textContent?.trim()).toBeTruthy();
		expect(document.querySelector('[data-testid="host-removed-dialog"]')).toBeNull();
	});

	it('reads the list again when the window regains focus, unless the account has no host', async () => {
		listHostsMock.mockResolvedValue([]);
		app = mount(OwnHosts, { target: document.body });
		await settle();
		window.dispatchEvent(new Event('focus'));
		await settle();
		expect(listHostsMock).toHaveBeenCalledTimes(1);
		expect(projects.refresh).not.toHaveBeenCalled();

		unmount(app);
		document.body.innerHTML = '';
		vi.clearAllMocks();
		listHostsMock.mockResolvedValue([mac()]);
		app = mount(OwnHosts, { target: document.body });
		await settle();
		window.dispatchEvent(new Event('focus'));
		await settle();
		expect(listHostsMock).toHaveBeenCalledTimes(2);
		expect(projects.refresh).toHaveBeenCalledWith(0);
	});

	it('normalizes uppercase and spaced host names for Linux submit and Mac install command', async () => {
		listHostsMock.mockResolvedValue([]);
		createHostMock.mockResolvedValue(
			makeHost({ id: 'host-2', name: 'home-server', state: 'registering', join_token: 'tok-123' })
		);

		app = mount(OwnHosts, { target: document.body, props: { open: true } });
		await settle();

		const input = document.getElementById('hdlg-name') as HTMLInputElement;
		input.value = 'Home Server';
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		expect(document.getElementById('hdlg-name-saved')?.textContent).toContain(
			'Saved as home-server'
		);

		// Switch to Mac mini: the normalized name is embedded in the install command.
		const macRadio = document.querySelector<HTMLInputElement>('input[name="host-kind"][value="mac"]');
		macRadio!.click();
		flushSync();
		expect(document.querySelector('[data-testid="host-install-mac"]')?.textContent).toContain(
			'repose host add home-server'
		);

		// Switch back to Linux and submit normalized name.
		const linuxRadio = document.querySelector<HTMLInputElement>(
			'input[name="host-kind"][value="linux"]'
		);
		linuxRadio!.click();
		flushSync();

		const form = document.querySelector('[data-testid="host-dialog"] form') as HTMLFormElement;
		form.dispatchEvent(new Event('submit', { cancelable: true }));
		await settle();

		expect(createHostMock).toHaveBeenCalledWith({ name: 'home-server' });
	});
});

describe('OwnHosts off-host snapshot storage UI (I-3048)', () => {
	let app: ReturnType<typeof mount> | undefined;

	afterEach(() => {
		if (app) unmount(app);
		app = undefined;
		document.body.innerHTML = '';
		vi.clearAllMocks();
		getHostStorageMock.mockResolvedValue({ configured: false });
	});

	function setInput(id: string, value: string) {
		const el = document.getElementById(id) as HTMLInputElement;
		el.value = value;
		el.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
	}

	it('shows unconfigured state and lets the user configure a bucket', async () => {
		listHostsMock.mockResolvedValue([makeHost()]);
		getHostStorageMock.mockResolvedValue({ configured: false });
		putHostStorageMock.mockResolvedValue({
			configured: true,
			bucket: 'repose-snaps',
			region: 'auto',
			endpoint: 'https://acct.r2.cloudflarestorage.com',
			prefix: 'prod/',
			disable_sse: true,
			access_key_hint: '...ABCD',
			updated_at: '2027-01-01T12:00:00Z'
		});

		app = mount(OwnHosts, { target: document.body });
		await settle();

		expect(document.querySelector('[data-testid="host-storage-summary"]')?.textContent).toContain(
			"Snapshots stay on each host's disk."
		);

		document.getElementById('host-storage-open')!.click();
		flushSync();

		setInput('hs-bucket', 'repose-snaps');
		setInput('hs-region', 'auto');
		setInput('hs-endpoint', 'https://acct.r2.cloudflarestorage.com');
		setInput('hs-prefix', 'prod/');
		setInput('hs-access-key', 'AKIA12345678ABCD');
		setInput('hs-secret-key', 'secret-value');
		const sse = document.getElementById('hs-disable-sse') as HTMLInputElement;
		sse.click();
		flushSync();

		const form = document.querySelector(
			'[data-testid="host-storage-dialog"] form'
		) as HTMLFormElement;
		form.dispatchEvent(new Event('submit', { cancelable: true }));
		await settle();

		expect(putHostStorageMock).toHaveBeenCalledWith({
			bucket: 'repose-snaps',
			region: 'auto',
			endpoint: 'https://acct.r2.cloudflarestorage.com',
			prefix: 'prod/',
			access_key_id: 'AKIA12345678ABCD',
			secret_access_key: 'secret-value',
			disable_sse: true
		});
		const summary = document.querySelector('[data-testid="host-storage-summary"]')?.textContent;
		expect(summary).toContain('repose-snaps');
		expect(summary).toContain('auto');
		expect(summary).toContain('...ABCD');
	});

	it('tests and removes configured snapshot storage', async () => {
		listHostsMock.mockResolvedValue([makeHost({ has_remote_storage: true })]);
		getHostStorageMock.mockResolvedValue({
			configured: true,
			bucket: 'my-bucket',
			region: 'us-east-1',
			access_key_hint: '...WXYZ',
			updated_at: '2027-01-01T12:00:00Z'
		});
		testHostStorageMock.mockResolvedValue({ ok: true });
		deleteHostStorageMock.mockResolvedValue({ configured: false });

		app = mount(OwnHosts, { target: document.body });
		await settle();

		document.getElementById('host-storage-test')!.click();
		await settle();
		expect(testHostStorageMock).toHaveBeenCalledTimes(1);
		expect(
			document.querySelector('[data-testid="host-storage-test-result"]')?.textContent
		).toContain('Bucket check passed.');

		document.getElementById('host-storage-remove')!.click();
		flushSync();
		const confirmDialog = document.querySelector('[data-testid="confirm-remove-host-storage"]')!;
		const removeBtn = Array.from(confirmDialog.querySelectorAll<HTMLButtonElement>('button')).find(
			(b) => b.textContent?.trim() === 'Remove'
		)!;
		removeBtn.click();
		await settle();

		expect(deleteHostStorageMock).toHaveBeenCalledTimes(1);
		expect(document.querySelector('[data-testid="host-storage-summary"]')?.textContent).toContain(
			"Snapshots stay on each host's disk."
		);
	});
});
