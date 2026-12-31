import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Project, Trigger } from '$lib/api/types';

const putTrigger = vi.hoisted(() => vi.fn(async (_id: string, body: unknown) => body));
const putWebhook = vi.hoisted(() => vi.fn(async (_id: string, name: string) => ({ name })));
vi.mock('$lib/api/client', () => ({ putTrigger, putWebhook }));
vi.mock('$lib/api/toast', () => ({ toastApiError: vi.fn() }));

import TriggerForm from './TriggerForm.svelte';

const project = (agent_default = 'claude') =>
	({
		id: 'p1',
		slug: 'kanali',
		state: 'running',
		agent_default,
		guest_runtime: 'erofs'
	}) as Project;

const saved = (more: Partial<Trigger> = {}) =>
	({
		trigger_id: 't1',
		name: 'triage',
		kind: 'schedule',
		spec: 'daily 03:00',
		zone: 'UTC',
		prompt_path: '.repose/triggers/triage.md',
		workdir: 'checkout',
		timeout_s: 3600,
		concurrency: 1,
		notify: 'failed',
		enabled: true,
		...more
	}) as Trigger;

let done: (() => void) | undefined;
afterEach(() => {
	done?.();
	vi.clearAllMocks();
});

function draw(p: Project, trigger?: Trigger) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const comp = mount(TriggerForm, {
		target,
		props: { project: p, trigger, onsaved: vi.fn(), oncancel: vi.fn() }
	});
	flushSync();
	done = () => {
		unmount(comp);
		target.remove();
	};
	const mode = (value: string) =>
		target.querySelector<HTMLInputElement>(`input[name="trigger-mode"][value="${value}"]`)!;
	return {
		target,
		mode,
		async save() {
			target.querySelector('form')!.dispatchEvent(new Event('submit', { cancelable: true }));
			await Promise.resolve();
			return putTrigger.mock.calls.at(-1)?.[1] as Record<string, unknown>;
		}
	};
}

function type(target: HTMLElement, id: string, value: string) {
	const el = target.querySelector<HTMLInputElement>(`#${id}`)!;
	el.value = value;
	el.dispatchEvent(
		new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true })
	);
	flushSync();
}

describe('how a trigger runs (I-2771)', () => {
	it('makes a new trigger a background one', async () => {
		const { target, mode, save } = draw(project());
		expect(mode('background').checked).toBe(true);
		type(target, 'trigger-name', 'triage');
		type(target, 'trigger-prompt', 'Look at it');
		expect(await save()).toMatchObject({ name: 'triage', headless: true });
	});

	it('sends false for a thread, on a trigger that ran in the background', async () => {
		const { mode, save } = draw(project(), saved({ headless: true }));
		mode('thread').click();
		flushSync();
		expect(await save()).toMatchObject({ headless: false });
	});

	it('keeps an interactive trigger interactive when you edit it', async () => {
		const { mode, save } = draw(project(), saved({ headless: false }));
		expect(mode('thread').checked).toBe(true);
		expect(await save()).toMatchObject({ headless: false });
	});

	it('takes only a thread for agy as the project default, until you pick another agent', () => {
		const { target, mode } = draw(project('agy'));
		expect(mode('background').disabled).toBe(true);
		expect(mode('thread').checked).toBe(true);
		target.querySelector<HTMLButtonElement>('.tmore')!.click();
		flushSync();
		type(target, 'trigger-agent', 'claude');
		expect(mode('background').disabled).toBe(false);
		expect(mode('background').checked).toBe(true);
		type(target, 'trigger-agent', 'agy');
		expect(mode('thread').checked).toBe(true);
	});

	it('normalizes uppercase and spaced trigger and forwarding route names', async () => {
		const { target, save } = draw(project());
		type(target, 'trigger-name', 'GitHub PR');
		expect(target.querySelector('#trigger-name-note')?.textContent).toContain('Saved as github-pr');
		type(target, 'trigger-prompt', 'Review it');
		expect(await save()).toMatchObject({ name: 'github-pr', route: 'github-pr' });

		// Switch to forwarding webhook mode and verify normalized name is sent there too.
		target.querySelector<HTMLInputElement>('input[name="trigger-then"][value="forward"]')!.click();
		flushSync();
		type(target, 'trigger-name', 'STRIPE_HOOKS');
		type(target, 'trigger-target', '3000/webhooks');
		target.querySelector('form')!.dispatchEvent(new Event('submit', { cancelable: true }));
		await Promise.resolve();
		expect(putWebhook).toHaveBeenCalledWith('p1', 'stripe-hooks', '3000/webhooks', false);
	});
});
