import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { stepView } from '$lib/workspace/goals';
import type { GoalStep, ThreadSummary } from '$lib/workspace/types';
import GoalSteps from './GoalSteps.svelte';

const NOW = Date.parse('2026-12-22T15:00:00Z');
const SHA = '4c1e9a7';
const worker = { id: 'w1', machine: 'm', title: 'Worker', agent: 'claude', model: 'x', status: 'idle', settled: false } as ThreadSummary;

function views() {
	const steps: GoalStep[] = [
		{ id: 's1', title: 'Table', state: 'done', thread_id: 'w1', proof: SHA, note: 'Payments are stored.', changed_at: '2026-12-22T06:00:00Z' },
		{ id: 's2', title: 'Later', state: 'todo', changed_at: '2026-12-22T06:00:00Z' }
	];
	return steps.map((s) => stepView(s, [worker], [], 'm'));
}

describe('GoalSteps', () => {
	let app: ReturnType<typeof mount> | undefined;
	afterEach(() => {
		if (app) void unmount(app);
		app = undefined;
		document.body.innerHTML = '';
	});

	it('says what a done step gave, and keeps its commit and thread behind a press', () => {
		const onOpenThread = vi.fn();
		const onOpenProof = vi.fn();
		app = mount(GoalSteps, { target: document.body, props: { views: views(), nowMs: NOW, onOpenThread, onOpenProof } });
		flushSync();
		expect(document.body.textContent).toContain('Payments are stored.');
		expect(document.body.textContent).not.toContain(SHA);

		const press = document.querySelector<HTMLButtonElement>('button[aria-expanded="false"]')!;
		press.click();
		flushSync();
		expect(press.getAttribute('aria-expanded')).toBe('true');
		const more = document.getElementById(press.getAttribute('aria-controls')!)!;
		const buttons = [...more.querySelectorAll('button')];
		buttons.find((b) => b.textContent?.includes(SHA))!.click();
		buttons.find((b) => !b.textContent?.includes(SHA))!.click();
		expect(onOpenProof).toHaveBeenCalledOnce();
		expect(onOpenThread).toHaveBeenCalledWith('w1');
	});

	it('gives a step with nothing behind it no press', () => {
		app = mount(GoalSteps, { target: document.body, props: { views: views(), nowMs: NOW, onOpenThread: vi.fn() } });
		flushSync();
		expect(document.querySelectorAll('button[aria-expanded]')).toHaveLength(1);
	});

	it('beside a thread, a title leads straight to its thread', () => {
		const onOpenThread = vi.fn();
		app = mount(GoalSteps, { target: document.body, props: { views: views(), nowMs: NOW, compact: true, onOpenThread } });
		flushSync();
		expect(document.querySelector('button[aria-expanded]')).toBeNull();
		document.querySelector('button')!.click();
		expect(onOpenThread).toHaveBeenCalledWith('w1');
	});
});
