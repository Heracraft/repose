import { flushSync, mount, tick, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Project } from '$lib/api/types';

// One form serves the dashboard and every Workspace host (I-2624). These
// tests hold the one switch between them: with an account the form asks the
// api and makes the machine there; with `standalone` it asks the api nothing,
// leaves out the fields only an account has, and hands the host the request.

const client = vi.hoisted(() => ({
	createProject: vi.fn(),
	destroyProject: vi.fn(),
	listHosts: vi.fn(),
	listGitHubRepos: vi.fn(),
	billingActivateCloudTrial: vi.fn(),
	getMe: vi.fn(),
	getBilling: vi.fn()
}));

vi.mock('$lib/api/client', () => client);
vi.mock('svelte-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import NewMachineForm from './NewMachineForm.svelte';

// jsdom does not implement HTMLDialogElement.prototype.showModal / close.
if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

let target: HTMLElement;
let app: Record<string, unknown> | undefined;

async function settle(): Promise<void> {
	for (let i = 0; i < 6; i += 1) {
		await tick();
		await Promise.resolve();
		flushSync();
	}
}

async function render(props: Record<string, unknown>): Promise<HTMLElement> {
	app = mount(NewMachineForm, {
		target,
		props: { open: true, title: 'New machine', onsaved: vi.fn(), oncancel: vi.fn(), ...props }
	});
	await settle();
	return target;
}

async function submit(): Promise<void> {
	const form = target.querySelector('form');
	if (!form) throw new Error('the dialog has no form');
	form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
	await settle();
}

beforeEach(() => {
	target = document.createElement('div');
	document.body.appendChild(target);
	for (const fn of Object.values(client)) fn.mockReset();
	client.listHosts.mockResolvedValue([]);
	client.listGitHubRepos.mockResolvedValue({
		connected: false,
		automatic: true,
		mode: '',
		accounts: [],
		repositories: [],
		total: 0,
		page: 1,
		per_page: 50,
		has_more: false
	});
});

afterEach(() => {
	if (app) void unmount(app);
	app = undefined;
	target.remove();
});

describe('NewMachineForm', () => {
	it('with an account reads hosts and repositories and makes the machine through the api', async () => {
		const made = { id: 'p1', slug: 'made', name: 'made' } as Project;
		client.createProject.mockResolvedValue(made);
		const onsaved = vi.fn();
		const el = await render({ named: 'made', onsaved });

		expect(el.querySelector('select#nm-agent')).not.toBeNull();
		expect(el.querySelector('select#nm-life')).not.toBeNull();
		expect(el.querySelectorAll('input[name="nm-size"]')).toHaveLength(4);
		expect(client.listHosts).toHaveBeenCalled();
		expect(client.listGitHubRepos).toHaveBeenCalled();

		await submit();
		expect(client.createProject).toHaveBeenCalledTimes(1);
		const body = client.createProject.mock.calls[0][0];
		expect(body).toMatchObject({ name: 'made', agent_default: 'claude', start_agent: true });
		expect(onsaved).toHaveBeenCalledWith(made);
	});

	it('standalone asks the api nothing, drops the account fields and hands the host the request', async () => {
		const standalone = vi.fn(async () => {});
		const onsaved = vi.fn();
		const el = await render({ named: 'local-one', size: 'small', standalone, onsaved });

		expect(el.querySelector('#nm-name')).not.toBeNull();
		expect(el.querySelectorAll('input[name="nm-size"]')).toHaveLength(4);
		expect(el.querySelector('#nm-repo')).not.toBeNull();
		expect(el.querySelector('#nm-agent')).toBeNull();
		expect(el.querySelector('#nm-life')).toBeNull();
		expect(el.querySelector('#nm-host')).toBeNull();
		expect(el.querySelector('[data-testid="nm-clone-repo"]')).toBeNull();
		expect(el.querySelector('a[href]')).toBeNull();

		const repo = el.querySelector<HTMLInputElement>('#nm-repo');
		if (!repo) throw new Error('no repository field');
		repo.value = 'acme/payments-api';
		repo.dispatchEvent(new Event('input', { bubbles: true }));
		await settle();
		expect(el.querySelector('[data-testid="nm-clone-repo"]')).toBeNull();

		await submit();
		expect(standalone).toHaveBeenCalledWith({
			name: 'local-one',
			class: 'small',
			repo: 'acme/payments-api'
		});
		for (const fn of Object.values(client)) expect(fn).not.toHaveBeenCalled();
		expect(onsaved).not.toHaveBeenCalled();
	});

	it("standalone shows the host's refusal in the form", async () => {
		const standalone = vi.fn(async () => {
			throw new Error('machine already exists');
		});
		const el = await render({ named: 'taken', standalone });
		await submit();
		expect(el.querySelector('#nm-error')).not.toBeNull();
		expect(el.querySelector('#nm-name')?.getAttribute('aria-invalid')).toBe('true');
	});
});
