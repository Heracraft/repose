import { flushSync, mount, tick, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { PendingApproval } from '$lib/workspace/types';

const mockStore = vi.hoisted(() => ({
	activePendingApprovals: [] as PendingApproval[],
	activeThread: undefined as { status?: string; queue: unknown[] } | undefined,
	activeThreadId: undefined as string | undefined,
	threads: [] as unknown[],
	composerAttachments: [] as unknown[],
	paletteOpen: false,
	projectSwitcherOpen: false,
	newMachineModalOpen: false,
	draftNewThread: false,
	railOpen: true,
	currentModelOption: undefined as { effort_levels?: string[] } | undefined,
	decideApproval: vi.fn(async () => {}),
	answerQuestion: vi.fn(async () => {}),
	dismissQuestion: vi.fn(async () => {}),
	submitSecretPrompt: vi.fn(async () => {}),
	submitQuestionnaire: vi.fn(async () => {}),
	cancelQuestionnaire: vi.fn(async () => {}),
	holdApprovalQuestion: vi.fn(() => {}),
	closeTopOverlay: vi.fn(() => false),
	cancelTurn: vi.fn(async () => {}),
	recallLatestQueued: vi.fn(async () => false),
	selectThread: vi.fn(async () => {}),
	startDraftThread: vi.fn(() => {}),
	cycleEffort: vi.fn(async () => null),
	openFindInThread: vi.fn(() => {}),
	toggleInspector: vi.fn(() => {}),
	adjustChatFontSize: vi.fn(() => 14),
	resetChatFontSize: vi.fn(() => 14)
}));

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: mockStore
}));

vi.mock('svelte-sonner', () => ({
	toast: {
		success: vi.fn(),
		error: vi.fn()
	}
}));

import { bindWorkspaceShortcuts } from '$lib/workspace/shortcuts';
import ApprovalCard from './ApprovalCard.svelte';
import { clearQuestionDraft } from './QuestionCard.svelte';

function makeQuestionnaire(overrides: Partial<PendingApproval> = {}): PendingApproval {
	return {
		id: 'apr-q-test-1',
		machine: 'kanali',
		thread_id: 'thr-1',
		kind: 'questionnaire',
		agent: 'agy',
		reason: 'The agent has 2 questions.',
		status: 'pending',
		created_at: '2026-12-15T16:00:00Z',
		questions: [
			{
				id: 'q1',
				header: 'Database',
				question: 'Which database should we target?',
				multi_select: false,
				allow_other: true,
				required: true,
				options: [
					{
						value: '1',
						label: 'Postgres',
						description: 'Primary relational store',
						recommended: true
					},
					{
						value: '2',
						label: 'SQLite',
						description: 'Single-file embedded store'
					}
				]
			},
			{
				id: 'q2',
				header: 'Checks',
				question: 'Which verification checks should run?',
				multi_select: true,
				allow_other: true,
				required: false,
				options: [
					{ value: 'unit', label: 'Unit tests', description: 'Fast Vitest & Go suites' },
					{ value: 'e2e', label: 'Playwright e2e', description: 'Real browser flows' }
				]
			}
		],
		...overrides
	};
}

function mountApproval(approval: PendingApproval, showShortcuts = true) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const props = $state({ approval, showShortcuts });
	const instance = mount(ApprovalCard, {
		target,
		props
	});
	flushSync();
	return {
		target,
		props,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

describe('QuestionCard (via ApprovalCard delegation)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		mockStore.activePendingApprovals = [];
		clearQuestionDraft('apr-q-test-1');
		clearQuestionDraft('apr-q-single');
		clearQuestionDraft('apr-q-draft');
		clearQuestionDraft('apr-q-kb');
		clearQuestionDraft('apr-q-inflight');
	});

	afterEach(() => {
		document.body.innerHTML = '';
	});

	it('renders multi-question stepper, recommended badge, descriptions, multi-select + Other auto-focus, and submits structured answers', async () => {
		const approval = makeQuestionnaire();
		const { target, unmount: cleanup } = mountApproval(approval);

		expect(target.querySelector('[data-approval-kind="questionnaire"]')).not.toBeNull();
		expect(target.textContent).toContain('agy asks');
		expect(target.textContent).toContain('Question 1 of 2');
		expect(target.textContent).toContain('Which database should we target?');
		expect(target.textContent).toContain('Recommended');
		expect(target.textContent).toContain('Primary relational store');

		const submitBtn = Array.from(target.querySelectorAll('button')).find((b) =>
			b.textContent?.includes('Submit answers')
		)!;
		expect(submitBtn.disabled).toBe(true);

		// Pick option 1 (Postgres) on Q1.
		const radios = target.querySelectorAll<HTMLButtonElement>('[role="radio"]');
		expect(radios.length).toBe(3); // Postgres, SQLite, Other…
		radios[0].click();
		flushSync();
		expect(radios[0].getAttribute('aria-checked')).toBe('true');
		expect(submitBtn.disabled).toBe(false); // q1 is required, q2 is optional

		// Switch to Q2 via tablist.
		const tabs = target.querySelectorAll<HTMLButtonElement>('[role="tab"]');
		expect(tabs.length).toBe(2);
		tabs[1].click();
		flushSync();
		expect(target.textContent).toContain('Question 2 of 2');
		expect(target.textContent).toContain('Select one or more');

		// Select checkbox 1 ("Unit tests") AND activate "Other…" with auto-focus.
		const checkboxes = target.querySelectorAll<HTMLButtonElement>('[role="checkbox"]');
		expect(checkboxes.length).toBe(3); // Unit tests, Playwright e2e, Other…
		checkboxes[0].click();
		flushSync();
		expect(checkboxes[0].getAttribute('aria-checked')).toBe('true');

		checkboxes[2].click();
		flushSync();
		await tick();

		const otherInput = target.querySelector<HTMLInputElement>('input[aria-label="Other answer"]');
		expect(otherInput).not.toBeNull();
		expect(document.activeElement).toBe(otherInput);

		otherInput!.value = 'Load test';
		otherInput!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		submitBtn.click();
		await Promise.resolve();
		flushSync();

		expect(mockStore.submitQuestionnaire).toHaveBeenCalledTimes(1);
		expect(mockStore.submitQuestionnaire).toHaveBeenCalledWith('kanali', 'apr-q-test-1', {
			q1: { selected: ['1'] },
			q2: { selected: ['unit'], other_text: 'Load test' }
		});

		cleanup();
	});

	it('preserves draft selections and Other text across identical-ID poll updates', async () => {
		const approval = makeQuestionnaire({ id: 'apr-q-draft' });
		const { target, props, unmount: cleanup } = mountApproval(approval);

		// Activate "Other…" on single-select Q1 and type custom text.
		const radios = target.querySelectorAll<HTMLButtonElement>('[role="radio"]');
		radios[2].click();
		flushSync();
		await tick();

		const otherInput = target.querySelector<HTMLInputElement>('input[aria-label="Other answer"]')!;
		otherInput.value = 'DuckDB';
		otherInput.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		// Simulate a background SSE/fleet poll replacing approval with a cloned object of the same ID.
		props.approval = makeQuestionnaire({ id: 'apr-q-draft' });
		flushSync();

		const stillInput = target.querySelector<HTMLInputElement>('input[aria-label="Other answer"]');
		expect(stillInput).not.toBeNull();
		expect(stillInput!.value).toBe('DuckDB');

		cleanup();
	});

	it('supports keyboard navigation (1-9 quick pick, ArrowRight/Left, Enter advance/submit, Escape blur then cancel)', async () => {
		const approval = makeQuestionnaire({ id: 'apr-q-kb' });
		const { target, unmount: cleanup } = mountApproval(approval, true);
		const card = target.querySelector<HTMLElement>('[data-approval-kind="questionnaire"]')!;

		// Press '2' on window to pick SQLite on Q1.
		window.dispatchEvent(new KeyboardEvent('keydown', { key: '2', bubbles: true }));
		flushSync();
		expect(target.querySelectorAll('[role="radio"]')[1].getAttribute('aria-checked')).toBe('true');

		// Press ArrowRight to advance to Q2.
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
		flushSync();
		expect(target.textContent).toContain('Question 2 of 2');

		// Press '1' to check Unit tests, then Enter inside card to submit.
		window.dispatchEvent(new KeyboardEvent('keydown', { key: '1', bubbles: true }));
		flushSync();
		card.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
		await Promise.resolve();
		flushSync();

		expect(mockStore.submitQuestionnaire).toHaveBeenCalledWith('kanali', 'apr-q-kb', {
			q1: { selected: ['2'] },
			q2: { selected: ['unit'] }
		});

		// Escape inside card cancels when not in a text input.
		card.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		await Promise.resolve();
		flushSync();
		expect(mockStore.cancelQuestionnaire).toHaveBeenCalledWith('kanali', 'apr-q-kb');

		cleanup();
	});

	it('a digit moves focus to the option it picks, and Enter there submits that option', async () => {
		const approval = makeQuestionnaire({
			id: 'apr-q-single',
			questions: [makeQuestionnaire().questions![0]]
		});
		const { target, unmount: cleanup } = mountApproval(approval, true);
		const options = () => Array.from(target.querySelectorAll<HTMLButtonElement>('[role="radio"]'));

		// Focus rests on the first option, as after tabbing into the card.
		options()[0].focus();
		options()[0].dispatchEvent(new KeyboardEvent('keydown', { key: '2', bubbles: true }));
		flushSync();
		expect(options()[1].getAttribute('aria-checked')).toBe('true');
		expect(document.activeElement).toBe(options()[1]);

		const enter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
		options()[1].dispatchEvent(enter);
		await Promise.resolve();
		flushSync();
		// The key was taken: it is not also a click that would pick again.
		expect(enter.defaultPrevented).toBe(true);
		expect(mockStore.submitQuestionnaire).toHaveBeenCalledWith('kanali', 'apr-q-single', {
			q1: { selected: ['2'] }
		});
		cleanup();
	});

	it('leaves Enter on an option that is not chosen to pick it', () => {
		const approval = makeQuestionnaire({
			id: 'apr-q-single',
			questions: [makeQuestionnaire().questions![0]]
		});
		const { target, unmount: cleanup } = mountApproval(approval, true);
		const first = target.querySelector<HTMLButtonElement>('[role="radio"]')!;
		first.focus();
		const enter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
		first.dispatchEvent(enter);
		flushSync();
		expect(enter.defaultPrevented).toBe(false);
		expect(mockStore.submitQuestionnaire).not.toHaveBeenCalled();
		cleanup();
	});

	it('ignores global Option+Y / Option+N workspace shortcuts for pending questionnaires', () => {
		const approval = makeQuestionnaire({ id: 'apr-q-single' });
		mockStore.activePendingApprovals = [approval];
		const unbind = bindWorkspaceShortcuts();

		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'y', code: 'KeyY', altKey: true }));
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'n', code: 'KeyN', altKey: true }));

		expect(mockStore.decideApproval).not.toHaveBeenCalled();
		expect(mockStore.submitQuestionnaire).not.toHaveBeenCalled();
		expect(mockStore.cancelQuestionnaire).not.toHaveBeenCalled();

		unbind();
	});

	it('prevents double submission while request is in flight', async () => {
		let resolveSubmit!: () => void;
		mockStore.submitQuestionnaire.mockImplementationOnce(
			() =>
				new Promise<void>((res) => {
					resolveSubmit = res;
				})
		);

		const approval = makeQuestionnaire({
			id: 'apr-q-inflight',
			questions: [
				{
					id: 'q1',
					question: 'Pick one',
					options: [{ value: 'a', label: 'Alpha' }],
					required: true
				}
			]
		});
		const { target, unmount: cleanup } = mountApproval(approval);

		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();

		const submitBtn = Array.from(target.querySelectorAll('button')).find((b) =>
			b.textContent?.includes('Submit answer')
		)!;
		submitBtn.click();
		flushSync();
		expect(submitBtn.disabled).toBe(true);
		expect(submitBtn.getAttribute('aria-busy')).toBe('true');

		submitBtn.click();
		expect(mockStore.submitQuestionnaire).toHaveBeenCalledTimes(1);

		resolveSubmit();
		await Promise.resolve();
		cleanup();
	});

	it('renders compact collapsed Answered summary (expandable for multi-question) and Dismissed state', () => {
		const answered = makeQuestionnaire({
			status: 'granted',
			answers: {
				q1: { selected: ['1'] },
				q2: { selected: ['unit'], other_text: 'Lint' }
			}
		});
		const { target, unmount: cleanup } = mountApproval(answered);

		expect(target.textContent).toContain('Answered');
		expect(target.textContent).toContain('Database: Postgres');
		expect(target.textContent).toContain('Checks: Unit tests, Lint');

		const toggle = target.querySelector<HTMLButtonElement>('.q-settled-toggle')!;
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		toggle.click();
		flushSync();
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		expect(target.querySelector('dl.q-settled-list')).not.toBeNull();
		cleanup();

		const dismissed = makeQuestionnaire({ status: 'denied' });
		const { target: t2, unmount: cleanup2 } = mountApproval(dismissed);
		expect(t2.textContent).toContain('Dismissed');
		cleanup2();
	});
});
