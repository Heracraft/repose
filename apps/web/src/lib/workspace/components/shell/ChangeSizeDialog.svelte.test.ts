import { flushSync, mount, tick, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Project } from '$lib/api/types';
import type { Machine, ThreadSummary } from '$lib/workspace/types';

// What Change size asks and when: a running machine restarts for its new size,
// so whatever would refuse its start has to be said before it stops.

const refs = vi.hoisted(() => ({
	store: null as Record<string, unknown> | null,
	billing: null as Record<string, unknown> | null,
	projects: null as Record<string, unknown> | null,
	mode: { isHosted: true, hasAccount: true }
}));
const through = vi.hoisted(
	() => (name: 'store' | 'billing' | 'projects') =>
		new Proxy({}, { get: (_target, prop) => refs[name]?.[prop as string] })
);

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p }));
vi.mock('$lib/workspace/mode.svelte', () => ({ workspaceMode: refs.mode }));
vi.mock('$lib/workspace/store.svelte', () => ({ workspaceStore: through('store') }));
vi.mock('$lib/billing.svelte', () => ({ billingStore: through('billing') }));
vi.mock('$lib/projects.svelte', () => ({ projectsStore: through('projects') }));

import { WorkspaceApiError } from '$lib/workspace/api';
import { canChangeSize, changeSize } from '$lib/workspace/changeSize.svelte';
import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
import ChangeSizeDialog from './ChangeSizeDialog.svelte';

// jsdom has no modal dialogs.
HTMLDialogElement.prototype.showModal ??= function () {
	this.open = true;
};
HTMLDialogElement.prototype.close ??= function () {
	this.open = false;
};

function machine(over: Partial<Machine> = {}): Machine {
	return {
		slug: 'kanali',
		name: 'kanali',
		state: 'running',
		size: 'small',
		memory_mb: 4096,
		memory_used_mb: 1024,
		disk_gb: 40,
		disk_used_gb: 10,
		keep_awake: false,
		is_local: false,
		default_repo: '/home/dev/kanali',
		active_ports: 0,
		pending_approvals: 0,
		active_threads: 0,
		...over
	};
}
const project = (slug: string, cls: string, over: Partial<Project> = {}) =>
	({ id: slug, slug, name: slug, class: cls, state: 'running', ...over }) as Project;

const store = $state({
	machines: [] as Machine[],
	threads: [] as ThreadSummary[],
	restartingMachine: false,
	changeMachineSize: vi.fn<(slug: string, size: string) => Promise<void>>(async () => {})
});
const billing = $state({
	mode: 'active',
	info: { usage: { memory_gb: 16 } },
	refresh: vi.fn(async () => {})
});
const projects = $state({
	list: [] as Project[],
	refresh: vi.fn(async () => {})
});

let target: HTMLElement;
let app: Record<string, unknown>;

const dialog = () => target.querySelector<HTMLDialogElement>('dialog[data-testid="change-size"]')!;
const submit = () => target.querySelector<HTMLButtonElement>('[data-testid="change-size-submit"]')!;
const said = (id: string) =>
	target.querySelector(`[data-testid="${id}"]`)?.textContent?.replace(/\s+/g, ' ').trim();
const size = (value: string) => target.querySelector<HTMLInputElement>(`input[value="${value}"]`)!;
const picked = () => target.querySelector<HTMLInputElement>('input[name="cs-size"]:checked')?.value;

async function settle(): Promise<void> {
	for (let i = 0; i < 6; i += 1) {
		await tick();
		flushSync();
	}
}
async function openFor(m: Machine): Promise<void> {
	store.machines = [m];
	changeSize.open(m.slug);
	await settle();
}
async function pick(value: string): Promise<void> {
	size(value).click();
	await settle();
}

beforeEach(() => {
	vi.clearAllMocks();
	store.threads = [];
	store.restartingMachine = false;
	store.changeMachineSize.mockImplementation(async () => {});
	billing.mode = 'active';
	billing.info = { usage: { memory_gb: 16 } };
	projects.list = [project('kanali', 'small')];
	projects.refresh.mockImplementation(async () => {});
	refs.store = store;
	refs.billing = billing;
	refs.projects = projects;
	refs.mode.isHosted = true;
	refs.mode.hasAccount = true;
	target = document.createElement('div');
	document.body.appendChild(target);
	app = mount(ChangeSizeDialog, { target });
	flushSync();
});

afterEach(() => {
	changeSize.close();
	unmount(app);
	target.remove();
});

describe('Change size', () => {
	it('says what a running machine loses, and restarts it at the size picked', async () => {
		store.threads = [
			{ id: 't1', machine: 'kanali', status: 'working', settled: false } as ThreadSummary
		];
		expect(dialog().open).toBe(false);
		await openFor(machine());
		expect(dialog().open).toBe(true);
		expect(dialog().textContent).toContain('Change size of kanali');
		expect(dialog().textContent).toContain('1 active thread and running processes on it will stop.');
		expect(picked()).toBe('small');
		expect(submit().disabled).toBe(true);
		expect(submit().className).not.toContain('danger');

		await pick('large');
		expect(submit().disabled).toBe(false);
		expect(submit().className).toContain('danger');
		expect(submit().textContent?.trim()).toBe('Change and restart');
		submit().click();
		await settle();
		expect(store.changeMachineSize).toHaveBeenCalledExactlyOnceWith('kanali', 'large');
		expect(dialog().open).toBe(false);
		expect(changeSize.slug).toBeNull();

		// The next machine starts from its own size, not the last pick.
		await openFor(machine({ slug: 'scout', name: 'scout', size: 'tiny' }));
		expect(picked()).toBe('tiny');
	});

	it('stays open and still until the change ends', async () => {
		let fail!: (err: Error) => void;
		store.changeMachineSize.mockImplementation(() => new Promise<void>((_, r) => (fail = r)));
		await openFor(machine());
		await pick('large');
		submit().click();
		await settle();
		expect(submit().textContent?.trim()).toBe('Changing size…');
		// It keeps the focus, and not the red, which a busy button's grey label is lost on.
		expect(submit().disabled).toBe(false);
		expect(submit().className).not.toContain('danger');
		expect(size('xl').disabled).toBe(true);

		// The fleet reads the machine on its way down and up.
		store.restartingMachine = true;
		store.machines = [machine({ state: 'stopping' })];
		await settle();
		expect(dialog().textContent).toContain('kanali restarts at its new size.');
		submit().click();
		target.querySelector<HTMLButtonElement>('.hk-dialog-close')!.click();
		transientOverlayRegistry.dismissAbove(null);
		await settle();
		expect(dialog().open).toBe(true);
		expect(store.changeMachineSize).toHaveBeenCalledOnce();

		// Closing it meanwhile did not put away how the change ended.
		fail(new Error('kanali is large now, but it did not finish starting.'));
		await settle();
		expect(dialog().open).toBe(true);
		expect(said('change-size-error')).toBe('kanali is large now, but it did not finish starting.');
	});

	it('keeps the pick and says why when the change fails', async () => {
		store.changeMachineSize.mockRejectedValue(
			new WorkspaceApiError(
				402,
				'kanali is still small, and it did not start again. Your Plus plan runs 16 GB at once and scout is using it. Stop it, or upgrade at https://repose.run/billing.',
				'payment_required'
			)
		);
		await openFor(machine());
		await pick('xl');
		submit().click();
		await settle();
		expect(dialog().open).toBe(true);
		expect(said('change-size-error')).toBe(
			'kanali is still small, and it did not start again. Your Plus plan runs 16 GB at once and scout is using it. Stop it. Open billing'
		);
		expect(picked()).toBe('xl');
		expect(submit().disabled).toBe(false);

		await pick('large');
		expect(said('change-size-error')).toBeUndefined();
	});

	it('names what is in the way of a size the plan has no room for now', async () => {
		projects.list = [project('kanali', 'small'), project('scout', 'large')];
		await openFor(machine());
		expect(dialog().textContent).toContain('room for 8 GB on your plan');
		await pick('xl');
		expect(said('change-size-room')).toBe(
			'An xl machine needs 16 GB and your plan has room for 8 GB. Shut down or freeze scout first, or choose a bigger plan.'
		);
		expect(submit().disabled).toBe(true);
		await pick('large');
		expect(said('change-size-room')).toBeUndefined();
		expect(submit().disabled).toBe(false);
	});

	it('asks the plan again on the press, before anything stops', async () => {
		await openFor(machine());
		await pick('xl');
		expect(submit().disabled).toBe(false);
		projects.refresh.mockImplementation(async () => {
			projects.list = [project('kanali', 'small'), project('scout', 'large')];
		});
		submit().click();
		await settle();
		expect(store.changeMachineSize).not.toHaveBeenCalled();
		expect(said('change-size-room')).toContain('freeze scout first');
	});

	it('drops a pick the plan turns out not to hold at all', async () => {
		await openFor(machine());
		await pick('xl');
		billing.info = { usage: { memory_gb: 8 } };
		await settle();
		expect(size('xl').disabled).toBe(true);
		expect(picked()).toBe('small');
		expect(said('change-size-room')).toBeUndefined();
		expect(submit().disabled).toBe(true);
	});

	it('needs room for the whole size to restart a frozen machine, and none to shrink a stopped one', async () => {
		const resting = { since: '2026-12-20T09:00:00Z', tier: 'frozen' as const };
		projects.list = [project('kanali', 'small', { resting }), project('scout', 'xl')];
		await openFor(machine({ resting }));
		await pick('tiny');
		expect(said('change-size-room')).toContain('A tiny machine needs 2 GB');
		expect(submit().disabled).toBe(true);
		changeSize.close();
		await settle();

		await openFor(machine({ state: 'stopped' }));
		expect(dialog().textContent).toContain('kanali is off.');
		await pick('tiny');
		expect(submit().disabled).toBe(false);
		expect(submit().textContent?.trim()).toBe('Change size');
		await pick('large');
		expect(submit().disabled).toBe(true);
	});

	it('restarts nothing after a failed payment: it could not start again', async () => {
		billing.mode = 'past_due';
		await openFor(machine());
		await pick('tiny');
		expect(said('change-size-unpaid')).toBe(
			'Your last payment failed, so kanali could not start again after the change. Update your card first.'
		);
		expect(submit().disabled).toBe(true);
	});

	it('asks no plan about a machine on a host of the account’s own, or with no account', async () => {
		billing.info = { usage: { memory_gb: 8 } };
		await openFor(machine({ host_name: 'mini' }));
		await pick('xl');
		expect(submit().disabled).toBe(false);
		changeSize.close();
		await settle();

		refs.mode.hasAccount = false;
		billing.refresh.mockClear();
		await openFor(machine());
		await pick('xl');
		expect(submit().disabled).toBe(false);
		submit().click();
		await settle();
		expect(billing.refresh).not.toHaveBeenCalled();
		expect(store.changeMachineSize).toHaveBeenCalledWith('kanali', 'xl');
	});

	it('closes on Back, and when its machine is gone', async () => {
		await openFor(machine());
		transientOverlayRegistry.dismissAbove(null);
		await settle();
		expect(dialog().open).toBe(false);

		await openFor(machine());
		store.machines = [];
		await settle();
		expect(changeSize.slug).toBeNull();
	});
});

describe('canChangeSize', () => {
	it('is for a settled machine that has a size, where something can change it', () => {
		expect(canChangeSize(machine())).toBe(true);
		expect(canChangeSize(machine({ state: 'stopped' }))).toBe(true);
		expect(canChangeSize(machine({ state: 'starting' }))).toBe(false);
		expect(canChangeSize(machine({ state: 'error' }))).toBe(false);
		expect(canChangeSize(machine({ size: 'owned' }))).toBe(false);
		expect(canChangeSize(machine({ is_local: true }))).toBe(false);
		expect(canChangeSize(undefined)).toBe(false);
		// A standalone repose-workspace: no account's api, and no host that does it.
		refs.mode.isHosted = false;
		expect(canChangeSize(machine())).toBe(false);
	});
});
