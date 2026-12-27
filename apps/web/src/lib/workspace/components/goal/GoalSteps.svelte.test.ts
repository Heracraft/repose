import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { stepView } from '$lib/workspace/goals';
import type { GoalStep, ThreadSummary } from '$lib/workspace/types';
import GoalSteps from './GoalSteps.svelte';

const NOW = Date.parse('2026-12-22T15:00:00Z');
const SHA = '4c1e9a7';
const worker = {
	id: 'w1',
	machine: 'm',
	title: 'Worker',
	agent: 'claude',
	model: 'x',
	status: 'idle',
	settled: false
} as ThreadSummary;
const activeWorker = {
	id: 'w2',
	machine: 'm',
	title: 'Active worker',
	agent: 'claude',
	model: 'x',
	status: 'working',
	settled: false
} as ThreadSummary;

function views() {
	const steps: GoalStep[] = [
		{
			id: 's1',
			title: 'Table',
			state: 'done',
			thread_id: 'w1',
			proof: SHA,
			note: 'Payments are stored.',
			changed_at: '2026-12-22T06:00:00Z'
		},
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
		vi.restoreAllMocks();
	});

	it('renders done steps as compact single-line rows with 1-click SHA, Thread, and on-demand note toggle', () => {
		const onOpenThread = vi.fn();
		const onOpenProof = vi.fn();
		app = mount(GoalSteps, {
			target: document.body,
			props: { views: views(), nowMs: NOW, onOpenThread, onOpenProof }
		});
		flushSync();

		// Default view keeps done steps compact (single-line title + SHA + Thread) and hides long notes until expanded.
		expect(document.body.textContent).toContain('Table');
		expect(document.body.textContent).toContain(SHA);
		expect(document.body.textContent).not.toContain('Payments are stored.');

		// Clicking the note toggle reveals the full step note without triggering thread navigation.
		const noteToggle = document.querySelector<HTMLButtonElement>('[data-testid="goal-step-note-toggle"]')!;
		expect(noteToggle.getAttribute('aria-expanded')).toBe('false');
		noteToggle.click();
		flushSync();
		expect(noteToggle.getAttribute('aria-expanded')).toBe('true');
		expect(document.body.textContent).toContain('Payments are stored.');
		expect(onOpenThread).not.toHaveBeenCalled();

		// Clicking the step title navigates straight to its worker thread.
		const primaryBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-step-primary"]')!;
		primaryBtn.click();
		expect(onOpenThread).toHaveBeenCalledTimes(1);
		expect(onOpenThread).toHaveBeenCalledWith('w1');
		expect(onOpenProof).not.toHaveBeenCalled();

		// Clicking the inline proof SHA opens the proof without triggering thread navigation.
		onOpenThread.mockClear();
		const proofBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-step-proof"]')!;
		proofBtn.click();
		expect(onOpenProof).toHaveBeenCalledTimes(1);
		expect(onOpenThread).not.toHaveBeenCalled();

		// Clicking the inline Thread link opens the thread without triggering proof open.
		onOpenProof.mockClear();
		const threadBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-step-thread"]')!;
		threadBtn.click();
		expect(onOpenThread).toHaveBeenCalledTimes(1);
		expect(onOpenThread).toHaveBeenCalledWith('w1');
		expect(onOpenProof).not.toHaveBeenCalled();
	});

	it('renders active steps with the same sleek single-line row anatomy, on-demand note chevron, and direct navigation', () => {
		const onOpenThread = vi.fn();
		const onOpenLeadLog = vi.fn();
		const steps: GoalStep[] = [
			{
				id: 's-lead',
				title: 'Drafting migration',
				state: 'doing',
				note: 'Writing SQL migration.',
				changed_at: '2026-12-22T14:55:00Z'
			},
			{
				id: 's-worker',
				title: 'Run integration tests',
				state: 'doing',
				thread_id: 'w2',
				changed_at: '2026-12-22T14:55:00Z'
			},
			{ id: 's-todo', title: 'Clean up', state: 'todo', changed_at: '2026-12-22T14:55:00Z' }
		];
		const list = steps.map((s) => stepView(s, [activeWorker], [], 'm'));
		app = mount(GoalSteps, {
			target: document.body,
			props: {
				views: list,
				defaultModelBadge: 'x',
				nowMs: NOW,
				onOpenThread,
				onOpenLeadLog
			}
		});
		flushSync();

		const rows = [...document.querySelectorAll<HTMLLIElement>('[data-testid="goal-step"]')];
		expect(rows).toHaveLength(3);

		// Active steps share the sleek single-line row silhouette without card chrome, generic "Working", or "Open thread" / "View log" spam.
		expect(rows[0].textContent).not.toContain('Writing SQL migration.');
		expect(rows[0].textContent).not.toContain('View log');
		expect(rows[1].textContent).not.toContain('Open thread');
		expect(rows[1].textContent).not.toContain('Working');
		// Worker matching the goal's default model does not repeat the model badge inline.
		expect(rows[1].querySelector('[data-testid="goal-step-model"]')).toBeNull();

		// Expanding the chevron reveals the active step's note on demand without navigating.
		const noteToggle = rows[0].querySelector<HTMLButtonElement>('[data-testid="goal-step-note-toggle"]')!;
		noteToggle.click();
		flushSync();
		expect(rows[0].textContent).toContain('Writing SQL migration.');
		expect(onOpenLeadLog).not.toHaveBeenCalled();

		// Clicking the active lead step opens the lead log directly.
		rows[0].querySelector<HTMLButtonElement>('[data-testid="goal-step-primary"]')!.click();
		expect(onOpenLeadLog).toHaveBeenCalledTimes(1);
		expect(onOpenThread).not.toHaveBeenCalled();

		// Clicking the active worker step opens its worker thread directly.
		rows[1].querySelector<HTMLButtonElement>('[data-testid="goal-step-primary"]')!.click();
		expect(onOpenThread).toHaveBeenCalledWith('w2');

		// Plain todo step with no thread or proof is non-interactive.
		expect(rows[2].querySelector('button')).toBeNull();
	});

	it('opens commit proofs in-app even when a GitHub repo href exists, and omits external link icon', () => {
		const onOpenProof = vi.fn();
		const steps: GoalStep[] = [
			{
				id: 's-commit',
				title: 'Publish walkthrough',
				state: 'done',
				proof: SHA,
				changed_at: '2026-12-22T06:00:00Z'
			}
		];
		const list = steps.map((s) => stepView(s, [], [], 'm', { repo: 'Heracraft/repose' }));
		app = mount(GoalSteps, {
			target: document.body,
			props: { views: list, nowMs: NOW, onOpenProof }
		});
		flushSync();

		const proofEl = document.querySelector<HTMLElement>('[data-testid="goal-step-proof"]')!;
		expect(proofEl.tagName).toBe('BUTTON');
		expect(proofEl.textContent?.trim()).toBe(SHA);
		proofEl.click();
		expect(onOpenProof).toHaveBeenCalledTimes(1);
	});

	it('opens proof directly on primary click when a step has a proof and no thread', () => {
		const onOpenProof = vi.fn();
		const steps: GoalStep[] = [
			{ id: 's1', title: 'Schema', state: 'done', proof: 'db/schema.sql:12', changed_at: '2026-12-22T06:00:00Z' }
		];
		const list = steps.map((s) => stepView(s, [], [], 'm'));
		app = mount(GoalSteps, {
			target: document.body,
			props: { views: list, nowMs: NOW, onOpenProof }
		});
		flushSync();

		document.querySelector<HTMLButtonElement>('[data-testid="goal-step-primary"]')!.click();
		expect(onOpenProof).toHaveBeenCalledTimes(1);
		expect(document.querySelector('[data-testid="goal-step-thread"]')).toBeNull();
	});

	it('does not navigate when text is actively selected', () => {
		const onOpenThread = vi.fn();
		vi.spyOn(window, 'getSelection').mockReturnValue({
			isCollapsed: false,
			toString: () => 'Table'
		} as unknown as Selection);
		app = mount(GoalSteps, {
			target: document.body,
			props: { views: views(), nowMs: NOW, onOpenThread }
		});
		flushSync();

		document.querySelector<HTMLButtonElement>('[data-testid="goal-step-primary"]')!.click();
		expect(onOpenThread).not.toHaveBeenCalled();
	});

	it('beside a thread, marks active worker step with aria-current and navigates without inline actions', () => {
		const onOpenThread = vi.fn();
		app = mount(GoalSteps, {
			target: document.body,
			props: { views: views(), nowMs: NOW, compact: true, activeThreadId: 'w1', onOpenThread }
		});
		flushSync();
		expect(document.querySelector('[data-testid="goal-step-actions"]')).toBeNull();
		const btn = document.querySelector<HTMLButtonElement>('button[aria-current="true"]')!;
		expect(btn).not.toBeNull();
		btn.click();
		expect(onOpenThread).toHaveBeenCalledWith('w1');
	});

	it('renders verified non-code proofs cleanly on compact rows and expands detail', () => {
		const steps: GoalStep[] = [
			{
				id: 's1',
				title: 'Audit',
				state: 'done',
				proof: 'verified: all 14 checks passed',
				note: 'Checked every route.',
				changed_at: '2026-12-22T06:00:00Z'
			}
		];
		const list = steps.map((s) => stepView(s, [], [], 'm'));
		app = mount(GoalSteps, {
			target: document.body,
			props: { views: list, nowMs: NOW, onOpenThread: vi.fn(), onOpenProof: vi.fn() }
		});
		flushSync();
		expect(document.querySelector('[data-testid="goal-step-verified"]')?.textContent).toContain('Verified');
		expect(document.querySelector('[data-testid="goal-step-verified"]')?.textContent).toContain(
			'all 14 checks passed'
		);
	});
});
