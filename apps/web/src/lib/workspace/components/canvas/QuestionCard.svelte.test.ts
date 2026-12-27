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

import { toast } from 'svelte-sonner';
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
		clearQuestionDraft('apr-q-optional');
		clearQuestionDraft('apr-q-skip-req');
		clearQuestionDraft('apr-q-partial');
	});

	afterEach(() => {
		document.body.innerHTML = '';
	});

	it('defaults multi-question primary action to Next, promotes to Submit answers once complete, and submits structured answers', async () => {
		const approval = makeQuestionnaire();
		const { target, unmount: cleanup } = mountApproval(approval);

		expect(target.querySelector('[data-approval-kind="questionnaire"]')).not.toBeNull();
		expect(target.textContent).toContain('Antigravity asks');
		expect(target.textContent).toContain('Question 1 of 2');
		expect(target.textContent).toContain('Which database should we target?');
		expect(target.textContent).toContain('Recommended');
		expect(target.textContent).toContain('Primary relational store');

		// On Q1, footer shows Next (quiet secondary until Q1 is answered) and never Submit answers.
		const findBtn = (label: string) =>
			Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === label);
		expect(findBtn('Submit answers')).toBeUndefined();
		expect(findBtn('Back')).toBeUndefined();
		const nextBtn = findBtn('Next')!;
		expect(nextBtn).toBeDefined();
		expect(nextBtn.disabled).toBe(false);
		expect(nextBtn.classList.contains('q-btn--secondary')).toBe(true);

		// Pick option 1 (Postgres) on Q1: Next lights up as solid primary (still does not submit).
		const radios = target.querySelectorAll<HTMLButtonElement>('[role="radio"]');
		expect(radios.length).toBe(3); // Postgres, SQLite, Other…
		radios[0].click();
		flushSync();
		expect(radios[0].getAttribute('aria-checked')).toBe('true');
		expect(findBtn('Submit answers')).toBeUndefined();
		expect(nextBtn.classList.contains('q-btn--primary')).toBe(true);

		// Click Next to step to Q2 without submitting.
		nextBtn.click();
		flushSync();
		expect(mockStore.submitQuestionnaire).not.toHaveBeenCalled();
		expect(target.textContent).toContain('Question 2 of 2');
		expect(target.textContent).toContain('Select one or more');
		expect(findBtn('Back')).toBeDefined();

		// On optional unanswered Q2, footer shows quiet "Skip & submit" until Q2 is answered.
		const partialSubmit = findBtn('Skip & submit')!;
		expect(partialSubmit).toBeDefined();
		expect(partialSubmit.classList.contains('q-btn--secondary')).toBe(true);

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

		const submitBtn = findBtn('Submit answers')!;
		expect(submitBtn).toBeDefined();
		expect(submitBtn.classList.contains('q-btn--primary')).toBe(true);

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

	it('prevents premature submit on optional ACP questions, labels headerless tabs clearly, and guards double-Enter on unanswered Q2', async () => {
		const approval = makeQuestionnaire({
			id: 'apr-q-optional',
			questions: [
				{
					id: 'q1',
					question: 'First optional question?',
					required: false,
					options: [{ value: 'a', label: 'Option A' }]
				},
				{
					id: 'q2',
					question: 'Second optional question?',
					required: false,
					options: [{ value: 'b', label: 'Option B' }]
				}
			]
		});
		const { target, unmount: cleanup } = mountApproval(approval, true);
		const card = target.querySelector<HTMLElement>('[data-approval-kind="questionnaire"]')!;

		// Headerless ACP tabs show "Question 1" and "Question 2" rather than duplicate "1 Q1".
		const tabs = Array.from(target.querySelectorAll<HTMLButtonElement>('[role="tab"]'));
		expect(tabs.map((t) => t.textContent?.trim())).toEqual(['Question 1', 'Question 2']);

		// Select Option A on Q1, press Cmd+Enter -> advances to Q2 instead of submitting.
		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();
		card.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', metaKey: true, bubbles: true }));
		flushSync();
		expect(mockStore.submitQuestionnaire).not.toHaveBeenCalled();
		expect(target.textContent).toContain('Question 2 of 2');

		// Pressing Enter on unanswered optional Q2 does NOT accidentally submit partial answers.
		card.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
		await Promise.resolve();
		flushSync();
		expect(mockStore.submitQuestionnaire).not.toHaveBeenCalled();

		// Answer Q2, go Back to Q1 -> all questions answered, so Submit answers stays available on Q1.
		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();
		const backBtn = Array.from(target.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Back'
		)!;
		backBtn.click();
		flushSync();
		expect(target.textContent).toContain('Question 1 of 2');

		const submitBtn = Array.from(target.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Submit answers'
		)!;
		expect(submitBtn).toBeDefined();
		expect(submitBtn.classList.contains('q-btn--primary')).toBe(true);
		submitBtn.click();
		await Promise.resolve();
		expect(mockStore.submitQuestionnaire).toHaveBeenCalledWith('kanali', 'apr-q-optional', {
			q1: { selected: ['a'] },
			q2: { selected: ['b'] }
		});
		cleanup();
	});

	it('guides user back to an earlier unanswered required question instead of showing a dead Submit button', async () => {
		const approval = makeQuestionnaire({
			id: 'apr-q-skip-req',
			questions: [
				{
					id: 'q1',
					header: 'Database',
					question: 'Database?',
					required: true,
					options: [{ value: 'pg', label: 'Postgres' }]
				},
				{
					id: 'q2',
					header: 'Region',
					question: 'Region?',
					required: true,
					options: [{ value: 'us', label: 'US East' }]
				}
			]
		});
		const { target, unmount: cleanup } = mountApproval(approval);
		const findBtn = (label: string) =>
			Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === label);

		// Jump to Q2 without answering Q1, then answer Q2.
		target.querySelectorAll<HTMLButtonElement>('[role="tab"]')[1].click();
		flushSync();
		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();

		const jumpBtn = findBtn('Answer Q1')!;
		expect(jumpBtn).toBeDefined();
		expect(jumpBtn.disabled).toBe(false);
		expect(jumpBtn.classList.contains('q-btn--primary')).toBe(true);

		jumpBtn.click();
		flushSync();
		expect(target.textContent).toContain('Question 1 of 2');

		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();
		const submitBtn = findBtn('Submit answers')!;
		expect(submitBtn).toBeDefined();
		expect(submitBtn.disabled).toBe(false);
		cleanup();
	});

	it('allows explicitly submitting partial answers on the final optional question', async () => {
		const approval = makeQuestionnaire({ id: 'apr-q-partial' });
		const { target, unmount: cleanup } = mountApproval(approval);
		const findBtn = (label: string) =>
			Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === label);

		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();
		findBtn('Next')!.click();
		flushSync();

		const partialBtn = findBtn('Skip & submit')!;
		expect(partialBtn).toBeDefined();
		partialBtn.click();
		await Promise.resolve();
		expect(mockStore.submitQuestionnaire).toHaveBeenCalledWith('kanali', 'apr-q-partial', {
			q1: { selected: ['1'] }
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

	it('renders compact collapsed Answered summary (expandable for single and multi-question) and Dismissed state', () => {
		const answered = makeQuestionnaire({
			status: 'granted',
			answers: {
				q1: { selected: ['1'] },
				q2: { selected: ['unit'], other_text: 'Lint' }
			}
		});
		const { target, unmount: cleanup } = mountApproval(answered);

		expect(target.textContent).toContain('Answered');
		expect(target.textContent).toContain('Database: Postgres · Checks: Unit tests, Lint');

		const toggle = target.querySelector<HTMLButtonElement>('.q-settled-toggle')!;
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		toggle.click();
		flushSync();
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		expect(toggle.textContent).toContain('2 questions');
		const list = target.querySelector('dl.q-settled-list')!;
		expect(list).not.toBeNull();
		expect(list.textContent).toContain('Which database should we target?');
		expect(list.textContent).toContain('Postgres');
		expect(list.textContent).toContain('Which verification checks should run?');
		expect(list.textContent).toContain('Unit tests, Lint');
		cleanup();

		// Single-question settled card leads with the answer and expands to reveal the full question.
		const singleAnswered = makeQuestionnaire({
			id: 'apr-q-single-settled',
			status: 'granted',
			questions: [
				{
					id: 'q1',
					question: "How should /download position Repose's surfaces after the research?",
					options: [{ value: 'lean', label: 'Lean surface hub' }]
				}
			],
			answers: {
				q1: { selected: ['lean'] }
			}
		});
		const { target: tSingle, unmount: cleanupSingle } = mountApproval(singleAnswered);
		const singleToggle = tSingle.querySelector<HTMLButtonElement>('.q-settled-toggle')!;
		expect(singleToggle).not.toBeNull();
		expect(singleToggle.getAttribute('aria-expanded')).toBe('false');
		expect(singleToggle.textContent).toContain('Lean surface hub');
		expect(singleToggle.textContent).not.toContain('How should /download position');
		singleToggle.click();
		flushSync();
		expect(singleToggle.getAttribute('aria-expanded')).toBe('true');
		expect(tSingle.querySelector('dl.q-settled-list')?.textContent).toContain(
			"How should /download position Repose's surfaces after the research?"
		);
		cleanupSingle();

		// Headerless multi-question settled card leads with answers instead of 60-char question prefixes.
		const headerlessMulti = makeQuestionnaire({
			id: 'apr-q-headerless-settled',
			status: 'granted',
			questions: [
				{
					id: 'q1',
					question: "How should /download position Repose's surfaces after the research?",
					allow_other: true,
					options: []
				},
				{
					id: 'q2',
					question: 'How should we treat the hero visual on the lean /download page?',
					allow_other: true,
					options: []
				}
			],
			answers: {
				q1: { other_text: 'Build both variants' },
				q2: { other_text: 'Build both variants' }
			}
		});
		const { target: tHeaderless, unmount: cleanupHeaderless } = mountApproval(headerlessMulti);
		const hToggle = tHeaderless.querySelector<HTMLButtonElement>('.q-settled-toggle')!;
		expect(hToggle.textContent).toContain('Build both variants');
		expect(hToggle.textContent).toContain('2 questions');
		expect(hToggle.textContent).not.toContain('How should /download position');
		cleanupHeaderless();

		const dismissed = makeQuestionnaire({ status: 'denied' });
		const { target: t2, unmount: cleanup2 } = mountApproval(dismissed);
		expect(t2.textContent).toContain('Dismissed');
		expect(t2.querySelector('.q-settled-toggle')).toBeNull();
		cleanup2();
	});

	it('does not throw when dock questionnaire clears on submit or cancel', async () => {
		let current: PendingApproval | undefined = makeQuestionnaire({
			id: 'apr-q-clear-submit',
			questions: [
				{
					id: 'only',
					header: 'Mode',
					question: 'Pick one',
					multi_select: false,
					allow_other: false,
					required: true,
					options: [{ value: 'a', label: 'Alpha' }]
				}
			]
		});
		const target = document.createElement('div');
		document.body.appendChild(target);
		const instance = mount(ApprovalCard, {
			target,
			props: {
				get approval() {
					return current as PendingApproval;
				},
				showShortcuts: false
			}
		});
		flushSync();

		mockStore.submitQuestionnaire.mockImplementationOnce(async () => {
			current = undefined;
			unmount(instance);
		});

		target.querySelector<HTMLButtonElement>('[role="radio"]')!.click();
		flushSync();
		const submitBtn = Array.from(target.querySelectorAll('button')).find((b) =>
			b.textContent?.includes('Submit answer')
		)!;
		submitBtn.click();
		await Promise.resolve();
		await Promise.resolve();

		expect(toast.error).not.toHaveBeenCalled();
		target.remove();

		vi.clearAllMocks();
		let cancelCurrent: PendingApproval | undefined = makeQuestionnaire({
			id: 'apr-q-clear-cancel'
		});
		const target2 = document.createElement('div');
		document.body.appendChild(target2);
		const instance2 = mount(ApprovalCard, {
			target: target2,
			props: {
				get approval() {
					return cancelCurrent as PendingApproval;
				},
				showShortcuts: false
			}
		});
		flushSync();

		mockStore.cancelQuestionnaire.mockImplementationOnce(async () => {
			cancelCurrent = undefined;
			unmount(instance2);
		});

		const dismissBtn = Array.from(target2.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Dismiss'
		)!;
		dismissBtn.click();
		await Promise.resolve();
		await Promise.resolve();

		expect(toast.error).not.toHaveBeenCalled();
		target2.remove();
	});
});
