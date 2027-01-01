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
	const btn = Array.from(target.querySelectorAll<HTMLButtonElement>('button')).find(
		(b) => b.textContent?.trim() === 'Create'
	);
	if (!btn) throw new Error('the dialog has no Create button');
	btn.click();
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

		expect(el.querySelector('#nm-agent')).toBeNull();
		expect(el.querySelector('select#nm-life')).not.toBeNull();
		expect(el.querySelectorAll('input[name="nm-size"]')).toHaveLength(4);
		expect(client.listHosts).toHaveBeenCalled();
		expect(client.listGitHubRepos).toHaveBeenCalled();

		await submit();
		expect(client.createProject).toHaveBeenCalledTimes(1);
		const body = client.createProject.mock.calls[0][0];
		expect(body).toMatchObject({ name: 'made' });
		expect(body).not.toHaveProperty('agent_default');
		expect(body).not.toHaveProperty('start_agent');
		expect(onsaved).toHaveBeenCalledWith(made);
	});

	it('does not create a machine when pressing Enter in Name or Repository fields', async () => {
		client.listGitHubRepos.mockResolvedValue({
			connected: true,
			automatic: true,
			mode: 'app',
			accounts: [],
			repositories: [
				{
					name: 'acme/payments-api',
					owner: 'acme',
					repo: 'payments-api',
					private: true,
					push: true
				},
				{
					name: 'acme/billing-web',
					owner: 'acme',
					repo: 'billing-web',
					private: false,
					push: true
				}
			],
			total: 2,
			page: 1,
			per_page: 50,
			has_more: false
		});

		const el = await render({ named: 'made' });
		expect(el.querySelector('form')).toBeNull();

		const nameInput = el.querySelector<HTMLInputElement>('#nm-name');
		if (!nameInput) throw new Error('no name field');
		nameInput.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
		);
		await settle();
		expect(client.createProject).not.toHaveBeenCalled();

		const repoInput = el.querySelector<HTMLInputElement>('#nm-repo');
		if (!repoInput) throw new Error('no repository field');
		const callsBefore = client.listGitHubRepos.mock.calls.length;
		repoInput.value = 'payments';
		repoInput.dispatchEvent(new Event('input', { bubbles: true }));
		repoInput.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
		);
		await settle();

		// Pressing Enter triggers an immediate search and never creates the machine.
		expect(client.createProject).not.toHaveBeenCalled();
		expect(client.listGitHubRepos.mock.calls.length).toBeGreaterThan(callsBefore);
		expect(client.listGitHubRepos.mock.calls.at(-1)?.[0]).toMatchObject({ q: 'payments' });

		// ArrowDown + Enter selects the highlighted repo without submitting the dialog.
		repoInput.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true })
		);
		await settle();
		repoInput.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
		);
		await settle();
		expect(client.createProject).not.toHaveBeenCalled();
		expect(el.querySelector('[data-testid="dash-selected-repo"]')?.textContent).toContain(
			'acme/payments-api'
		);
	});

	it('keeps a size the plan cannot hold as a disabled radio and the rest as choices', async () => {
		// 8 GB plan, 2 GB held: xl is past the plan, large is past what is free now.
		const el = await render({
			named: 'made',
			room: {
				limitGB: 8,
				usedGB: 2,
				holders: [{ id: 'p0', name: 'held', slug: 'held', class: 'tiny' }]
			}
		});

		const group = el.querySelector('[role="radiogroup"]');
		const label = group?.getAttribute('aria-labelledby');
		expect(label && el.querySelector(`#${label}`)).toBeTruthy();
		const radio = (v: string) =>
			group?.querySelector<HTMLInputElement>(`input[name="nm-size"][value="${v}"]`);
		expect(radio('xl')?.disabled).toBe(true);
		for (const v of ['tiny', 'small', 'large']) expect(radio(v)?.disabled).toBe(false);
		expect(radio('small')?.checked).toBe(true);

		// A size past what is free is still a choice; the form then says what it needs.
		radio('large')?.click();
		await settle();
		expect(radio('large')?.checked).toBe(true);
		expect(el.querySelector('[data-testid="nm-room"]')).not.toBeNull();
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

	it('shows the GPU toggle only when an owned macOS 27+ GPU host is targeted', async () => {
		const made = { id: 'p-gpu', slug: 'gpu-box', name: 'gpu-box', gpu: true } as Project;
		client.createProject.mockResolvedValue(made);
		client.listHosts.mockResolvedValue([
			{
				id: 'h-mac',
				name: 'm4-mini',
				state: 'ready',
				provider: 'mac',
				arch: 'arm64',
				mem_bytes: 24 * 1024 ** 3,
				vcpus: 10,
				cores: 10,
				projects: 0,
				running_projects: 0,
				created_at: '2026-12-30T00:00:00Z',
				gpu: true
			}
		]);

		const el = await render({ named: 'gpu-box' });
		const gpuCheck = el.querySelector<HTMLInputElement>('[data-testid="nm-gpu"]');
		expect(gpuCheck).not.toBeNull();
		expect(gpuCheck?.checked).toBe(false);

		// Switching to repose's servers hides and clears the GPU toggle.
		const hostSelect = el.querySelector<HTMLSelectElement>('#nm-host');
		expect(hostSelect).not.toBeNull();
		if (hostSelect) {
			hostSelect.value = 'hosted';
			hostSelect.dispatchEvent(new Event('change', { bubbles: true }));
			await settle();
		}
		expect(el.querySelector('[data-testid="nm-gpu"]')).toBeNull();

		// Switching back to the GPU Mac shows it again; checking it sends gpu: true.
		if (hostSelect) {
			hostSelect.value = 'own';
			hostSelect.dispatchEvent(new Event('change', { bubbles: true }));
			await settle();
		}
		const gpuCheck2 = el.querySelector<HTMLInputElement>('[data-testid="nm-gpu"]');
		expect(gpuCheck2).not.toBeNull();
		gpuCheck2?.click();
		await settle();

		await submit();
		expect(client.createProject).toHaveBeenCalledTimes(1);
		expect(client.createProject.mock.calls[0][0]).toMatchObject({
			name: 'gpu-box',
			gpu: true
		});
	});
});
