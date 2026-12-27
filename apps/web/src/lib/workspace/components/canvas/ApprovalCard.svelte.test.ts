import { flushSync, mount, unmount } from 'svelte';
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

function makeApproval(overrides: Partial<PendingApproval> = {}): PendingApproval {
	return {
		id: '01900000-0000-7000-8000-000000000501',
		machine: 'kanali',
		thread_id: '',
		kind: 'question',
		agent: 'claude',
		window: 'ap-evt_52331',
		reason:
			"DRW essay (repeat; my last ask dropped): ready for your Obsidian notes. Copy them here, e.g. 'repose cp -r <vault> <project>:/home/dev/obsidian' on your laptop, then reply with the path. Reply 'skip' and I'll draft the 250-word 'why Discover DRW' from your records.",
		status: 'pending',
		created_at: '2026-12-14T17:00:00Z',
		...overrides
	};
}

function mountCard(approval: PendingApproval, showShortcuts = true) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(ApprovalCard, {
		target,
		props: { approval, showShortcuts }
	});
	flushSync();
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

describe('ApprovalCard', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		mockStore.activePendingApprovals = [];
	});

	afterEach(() => {
		document.body.innerHTML = '';
	});

	it('renders free-text repose-ask question with Your answer input, Send, and Dismiss (never Allow/Deny)', async () => {
		const approval = makeApproval({ options: [] });
		const { target, unmount: cleanup } = mountCard(approval);

		expect(target.textContent).toContain('claude asks');
		expect(target.textContent).toContain('ap-evt_52331');
		expect(target.textContent).toContain('DRW essay');
		expect(target.querySelector('.approval-pair')).toBeNull();
		expect(target.textContent).not.toContain('Deny');

		const textarea = target.querySelector<HTMLTextAreaElement>('textarea[aria-label="Your answer"]');
		expect(textarea).not.toBeNull();
		expect(textarea!.placeholder).toBe('Your answer');

		const buttons = Array.from(target.querySelectorAll('button'));
		const sendBtn = buttons.find((b) => b.textContent?.trim() === 'Send')!;
		const dismissBtn = buttons.find((b) => b.textContent?.trim() === 'Dismiss')!;
		expect(sendBtn).toBeDefined();
		expect(dismissBtn).toBeDefined();
		expect(sendBtn.disabled).toBe(true);

		// Focusing triggers holdApprovalQuestion so the question stays open while typing.
		textarea!.dispatchEvent(new FocusEvent('focus'));
		flushSync();
		expect(mockStore.holdApprovalQuestion).toHaveBeenCalledWith('kanali', approval.id);

		// Shift+Enter must NOT submit.
		textarea!.value = '/home/dev/obsidian';
		textarea!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		expect(sendBtn.disabled).toBe(false);

		textarea!.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', shiftKey: true, bubbles: true, cancelable: true })
		);
		await Promise.resolve();
		expect(mockStore.answerQuestion).not.toHaveBeenCalled();

		// Plain Enter submits custom text cleanly.
		textarea!.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
		);
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(mockStore.answerQuestion).toHaveBeenCalledWith('kanali', approval.id, '/home/dev/obsidian');

		// Dismiss cancels the question.
		dismissBtn.click();
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(mockStore.dismissQuestion).toHaveBeenCalledWith('kanali', approval.id, 'question');

		cleanup();
	});

	it('renders multi-option choice questions and submits the clicked option', async () => {
		const yesNo = makeApproval({
			id: 'q-yes-no',
			reason: 'Proceed with database migration?',
			options: ['yes', 'no']
		});
		const c1 = mountCard(yesNo);
		expect(c1.target.querySelector('textarea')).toBeNull();
		expect(c1.target.querySelector('.approval-pair')).toBeNull();
		expect(c1.target.textContent).not.toContain('Deny');

		const btns1 = Array.from(c1.target.querySelectorAll('button')).map((b) => b.textContent?.trim());
		expect(btns1).toEqual(['yes', 'no', 'Dismiss']);
		c1.target.querySelectorAll('button')[1].click();
		await Promise.resolve();
		expect(mockStore.answerQuestion).toHaveBeenCalledWith('kanali', 'q-yes-no', 'no');
		c1.unmount();

		const envChoice = makeApproval({
			id: 'q-env',
			reason: 'Which environment should I deploy to?',
			options: ['staging', 'prod', 'skip']
		});
		const c2 = mountCard(envChoice);
		const btns2 = Array.from(c2.target.querySelectorAll('button'));
		expect(btns2.map((b) => b.textContent?.trim())).toEqual(['staging', 'prod', 'skip', 'Dismiss']);
		btns2[1].click();
		await Promise.resolve();
		expect(mockStore.answerQuestion).toHaveBeenCalledWith('kanali', 'q-env', 'prod');
		c2.unmount();
	});

	it('renders secret prompt with masked password input, Save, and Dismiss (never Allow/Deny)', async () => {
		const secretApproval = makeApproval({
			id: 'q-secret-1',
			kind: 'secret',
			connector: 'OPENAI_API_KEY',
			reason: 'Need OPENAI_API_KEY to run evals'
		});
		const { target, unmount: cleanup } = mountCard(secretApproval);

		expect(target.textContent).toContain('Secret OPENAI_API_KEY');
		expect(target.textContent).not.toContain('Allow');
		expect(target.textContent).not.toContain('Deny');

		const input = target.querySelector<HTMLInputElement>('input[type="password"]');
		expect(input).not.toBeNull();
		expect(input!.autocomplete).toBe('off');

		const toggleBtn = target.querySelector<HTMLButtonElement>('.secret-toggle-btn')!;
		expect(toggleBtn.textContent?.trim()).toBe('Show');
		toggleBtn.click();
		flushSync();
		expect(input!.type).toBe('text');
		toggleBtn.click();
		flushSync();
		expect(input!.type).toBe('password');

		const buttons = Array.from(target.querySelectorAll('button'));
		const saveBtn = buttons.find((b) => b.textContent?.trim() === 'Save')!;
		const dismissBtn = buttons.find((b) => b.textContent?.trim() === 'Dismiss')!;
		expect(saveBtn.disabled).toBe(true);

		input!.value = 'sk-test-secret-value';
		input!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		expect(saveBtn.disabled).toBe(false);

		saveBtn.click();
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(mockStore.submitSecretPrompt).toHaveBeenCalledWith(
			'kanali',
			'q-secret-1',
			'sk-test-secret-value'
		);
		expect(input!.value).toBe('');

		dismissBtn.click();
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(mockStore.dismissQuestion).toHaveBeenCalledWith('kanali', 'q-secret-1', 'secret');

		cleanup();
	});

	it('grants a connector for the duration picked in the segmented control', async () => {
		const grantApproval = makeApproval({
			id: 'g-1',
			kind: 'connector_grant',
			connector: 'github',
			scope: 'repo:edit:Heracraft/repose-internal',
			duration_s: 3600,
			fixed_duration: false,
			reason: 'Push branch and open PR'
		});
		const c1 = mountCard(grantApproval, true);
		const radios = Array.from(c1.target.querySelectorAll<HTMLButtonElement>('[role="radio"]'));
		expect(radios.filter((r) => r.getAttribute('aria-checked') === 'true')).toHaveLength(1);
		const pair = Array.from(c1.target.querySelectorAll<HTMLButtonElement>('.approval-pair button'));
		expect(pair).toHaveLength(2);
		// The duration lives in the segmented control only.
		for (const btn of pair) {
			expect(btn.querySelector('span')?.textContent).not.toMatch(/\d/);
		}

		radios[radios.length - 1].click();
		flushSync();
		expect(radios[radios.length - 1].getAttribute('aria-checked')).toBe('true');
		pair[1].click();
		await Promise.resolve();
		expect(mockStore.decideApproval).toHaveBeenCalledWith(
			'kanali',
			'g-1',
			'grant',
			28800,
			'repo:edit:Heracraft/repose-internal'
		);
		c1.unmount();

		const fixed = mountCard(
			makeApproval({ id: 'g-2', kind: 'connector_grant', connector: 'aws', duration_s: 7200, fixed_duration: true })
		);
		expect(fixed.target.querySelector('[role="radiogroup"]')).toBeNull();
		fixed.target.querySelectorAll<HTMLButtonElement>('.approval-pair button')[0].click();
		await Promise.resolve();
		expect(mockStore.decideApproval).toHaveBeenLastCalledWith('kanali', 'g-2', 'deny', undefined, undefined);
		fixed.unmount();
	});

	it('allows a tool once by default and for the session when picked, from the button and from Option+Y', async () => {
		const toolApproval = makeApproval({
			id: 't-1',
			kind: 'tool_exec',
			tool_name: 'bash',
			command: 'rm -rf dist',
			reason: 'Clean build output'
		});
		const c2 = mountCard(toolApproval, true);
		expect(c2.target.textContent).toContain('rm -rf dist');
		const radios = Array.from(c2.target.querySelectorAll<HTMLButtonElement>('[role="radio"]'));
		expect(radios).toHaveLength(2);
		const allow = c2.target.querySelectorAll<HTMLButtonElement>('.approval-pair button')[1];
		allow.click();
		await Promise.resolve();
		expect(mockStore.decideApproval).toHaveBeenLastCalledWith('kanali', 't-1', 'allow_once', undefined, undefined);
		await Promise.resolve();
		flushSync();

		radios[1].click();
		flushSync();
		mockStore.activePendingApprovals = [toolApproval];
		const unbind = bindWorkspaceShortcuts();
		window.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'y', code: 'KeyY', altKey: true, bubbles: true })
		);
		expect(mockStore.decideApproval).toHaveBeenLastCalledWith('kanali', 't-1', 'allow_session', undefined, undefined);
		unbind();
		c2.unmount();
	});

	it('does not let Option+Y or Option+N steal keystrokes or fire Allow/Deny on question/secret cards', () => {
		const question = makeApproval({ id: 'q-kb-1', kind: 'question', options: [] });
		mockStore.activePendingApprovals = [question];
		const unbind = bindWorkspaceShortcuts();
		const { target, unmount: cleanup } = mountCard(question);

		const textarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
		textarea.focus();

		// Empty textarea + Option+N (macOS tilde dead key) or Option+Y must never fire decideApproval.
		textarea.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'n', code: 'KeyN', altKey: true, bubbles: true })
		);
		textarea.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'y', code: 'KeyY', altKey: true, bubbles: true })
		);
		window.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'y', code: 'KeyY', altKey: true, bubbles: true })
		);
		window.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'n', code: 'KeyN', altKey: true, bubbles: true })
		);
		expect(mockStore.decideApproval).not.toHaveBeenCalled();

		// Secret prompt also ignores Option+Y / Option+N.
		mockStore.activePendingApprovals = [
			makeApproval({ id: 'q-kb-2', kind: 'secret', connector: 'API_KEY' })
		];
		window.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'n', code: 'KeyN', altKey: true, bubbles: true })
		);
		expect(mockStore.decideApproval).not.toHaveBeenCalled();

		// Connector grant still responds to Option+Y when not inside an approval input.
		mockStore.activePendingApprovals = [
			makeApproval({
				id: 'g-kb-3',
				kind: 'connector_grant',
				connector: 'aws',
				scope: 'read-only',
				duration_s: 3600
			})
		];
		window.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'y', code: 'KeyY', altKey: true, bubbles: true })
		);
		expect(mockStore.decideApproval).toHaveBeenCalledWith('kanali', 'g-kb-3', 'grant', 3600, 'read-only');

		cleanup();
		unbind();
	});

	it('preserves multi-line PEM secret paste in textarea, submits with Cmd/Ctrl+Enter, and clears secret on dismiss failure', async () => {
		const pem = '-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw\n-----END PRIVATE KEY-----\n';
		const secretApproval = makeApproval({
			id: 'q-secret-pem',
			kind: 'secret',
			connector: 'TLS_PRIVATE_KEY',
			reason: 'Need PEM key for webhook signing'
		});
		const { target, unmount: cleanup } = mountCard(secretApproval);

		const input = target.querySelector<HTMLInputElement>('input[type="password"]');
		expect(input).not.toBeNull();

		const pasteEv = new Event('paste', { bubbles: true, cancelable: true }) as ClipboardEvent;
		Object.defineProperty(pasteEv, 'clipboardData', {
			value: { getData: (type: string) => (type === 'text/plain' ? pem : '') }
		});
		input!.dispatchEvent(pasteEv);
		expect(pasteEv.defaultPrevented).toBe(true);
		await Promise.resolve();
		flushSync();

		// Upgraded to multiline textarea with full PEM preserved verbatim
		const area = target.querySelector<HTMLTextAreaElement>('textarea.secret-area');
		expect(area).not.toBeNull();
		expect(area!.value).toBe(pem);

		// Ctrl+Enter submits the exact multi-line PEM (minus at most one trailing newline)
		area!.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, bubbles: true, cancelable: true })
		);
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(mockStore.submitSecretPrompt).toHaveBeenCalledWith(
			'kanali',
			'q-secret-pem',
			pem.replace(/\n$/, '')
		);

		// Even when dismissQuestion rejects, pasted secret is wiped immediately
		mockStore.dismissQuestion.mockRejectedValueOnce(new Error('network timeout'));
		const freshInput = target.querySelector<HTMLInputElement>('input[type="password"]');
		expect(freshInput).not.toBeNull();
		freshInput!.value = 'sk-should-clear-on-fail';
		freshInput!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		const dismissBtn = Array.from(target.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Dismiss'
		)!;
		dismissBtn.click();
		flushSync();
		expect(freshInput!.value).toBe('');
		await Promise.resolve();
		await Promise.resolve();
		flushSync();
		expect(freshInput!.value).toBe('');

		cleanup();
	});

	it('does not re-fire holdApprovalQuestion when poll replaces approval object with same machine and id, and blurs on id change', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const props = $state({
			approval: makeApproval({ id: 'q-hold-1', machine: 'kanali', options: [] }),
			showShortcuts: false
		});
		const instance = mount(ApprovalCard, { target, props });
		flushSync();

		const textarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
		textarea.focus();
		textarea.dispatchEvent(new FocusEvent('focus'));
		flushSync();
		expect(mockStore.holdApprovalQuestion).toHaveBeenCalledTimes(1);

		// Poll allocates a brand-new PendingApproval object with identical machine and id
		props.approval = { ...props.approval };
		flushSync();
		props.approval = { ...props.approval };
		flushSync();
		expect(mockStore.holdApprovalQuestion).toHaveBeenCalledTimes(1);

		// When approval.id changes, focus is released so keystrokes aren't hijacked
		const blurSpy = vi.spyOn(textarea, 'blur');
		props.approval = makeApproval({ id: 'q-hold-2', machine: 'kanali', options: [] });
		flushSync();
		expect(blurSpy).toHaveBeenCalled();

		unmount(instance);
		target.remove();
	});

	it('renders duplicate options without each_key_duplicate error', () => {
		const dup = makeApproval({
			id: 'q-dup-opts',
			reason: 'Duplicate options test',
			options: ['yes', 'yes', 'no']
		});
		const { target, unmount: cleanup } = mountCard(dup);
		const labels = Array.from(target.querySelectorAll('button')).map((b) => b.textContent?.trim());
		expect(labels).toEqual(['yes', 'no', 'Dismiss']);
		cleanup();
	});

	it('renders settled repose-ask questions with expandable question & answer and calm Dismissed state', () => {
		const settledAsk = makeApproval({
			id: 'q-settled-ask',
			status: 'granted',
			reason: 'Which environment should I deploy to?',
			answer: 'staging'
		});
		const { target, unmount: cleanup } = mountCard(settledAsk);
		const wrap = target.querySelector('[data-approval-kind="question"]');
		expect(wrap).not.toBeNull();
		const toggle = target.querySelector<HTMLButtonElement>('.q-settled-toggle')!;
		expect(toggle).not.toBeNull();
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		expect(toggle.textContent).toContain('Answered');
		expect(toggle.textContent).toContain('staging');
		expect(toggle.textContent).not.toContain('Which environment should I deploy to?');

		toggle.click();
		flushSync();
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		const list = target.querySelector('dl.q-settled-list')!;
		expect(list).not.toBeNull();
		expect(list.textContent).toContain('Which environment should I deploy to?');
		expect(list.textContent).toContain('staging');
		cleanup();

		const dismissedAsk = makeApproval({
			id: 'q-dismissed-ask',
			status: 'denied'
		});
		const { target: t2, unmount: cleanup2 } = mountCard(dismissedAsk);
		expect(t2.textContent).toContain('Dismissed');
		expect(t2.querySelector('.q-settled-toggle')).toBeNull();
		cleanup2();
	});

	it('snapshots secret connector before await when dock approval clears or shifts on submit', async () => {
		// 1. Clearing the last pending dock approval makes the reactive getter return undefined
		let current: PendingApproval | undefined = makeApproval({
			id: 'q-secret-clear',
			kind: 'secret',
			connector: 'STRIPE_KEY',
			reason: 'Need STRIPE_KEY'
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

		mockStore.submitSecretPrompt.mockImplementationOnce(async () => {
			current = undefined;
			unmount(instance);
		});

		const input = target.querySelector<HTMLInputElement>('input[type="password"]')!;
		input.value = 'sk_live_test';
		input.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		const saveBtn = Array.from(target.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Save'
		)!;
		saveBtn.click();
		await Promise.resolve();
		await Promise.resolve();

		expect(toast.error).not.toHaveBeenCalled();
		expect(toast.success).toHaveBeenCalledWith('Saved STRIPE_KEY');

		target.remove();

		// 2. Shifting to a second pending secret toasts the submitted secret name, not the next one
		vi.clearAllMocks();
		let shifted: PendingApproval = makeApproval({
			id: 'q-secret-first',
			kind: 'secret',
			connector: 'FIRST_SECRET',
			reason: 'Need FIRST_SECRET'
		});
		const nextSecret = makeApproval({
			id: 'q-secret-second',
			kind: 'secret',
			connector: 'SECOND_SECRET',
			reason: 'Need SECOND_SECRET'
		});
		const target2 = document.createElement('div');
		document.body.appendChild(target2);
		const instance2 = mount(ApprovalCard, {
			target: target2,
			props: {
				get approval() {
					return shifted;
				},
				showShortcuts: false
			}
		});
		flushSync();

		mockStore.submitSecretPrompt.mockImplementationOnce(async () => {
			shifted = nextSecret;
		});

		const input2 = target2.querySelector<HTMLInputElement>('input[type="password"]')!;
		input2.value = 'secret-val-1';
		input2.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		const saveBtn2 = Array.from(target2.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Save'
		)!;
		saveBtn2.click();
		await Promise.resolve();
		await Promise.resolve();

		expect(toast.error).not.toHaveBeenCalled();
		expect(toast.success).toHaveBeenCalledWith('Saved FIRST_SECRET');

		unmount(instance2);
		target2.remove();
	});

	it('does not throw when dock question clears on free-text submit or dismiss', async () => {
		let current: PendingApproval | undefined = makeApproval({
			id: 'q-free-clear',
			kind: 'question',
			options: [],
			reason: 'Continue?'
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

		mockStore.answerQuestion.mockImplementationOnce(async () => {
			current = undefined;
			unmount(instance);
		});

		const textarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
		textarea.value = 'go ahead';
		textarea.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		const sendBtn = Array.from(target.querySelectorAll('button')).find(
			(b) => b.textContent?.trim() === 'Send'
		)!;
		sendBtn.click();
		await Promise.resolve();
		await Promise.resolve();

		expect(toast.error).not.toHaveBeenCalled();
		target.remove();

		// Dismissing when approval clears to undefined
		vi.clearAllMocks();
		let dismissTarget: PendingApproval | undefined = makeApproval({
			id: 'q-dismiss-clear',
			kind: 'question',
			options: [],
			reason: 'Dismiss me?'
		});
		const target2 = document.createElement('div');
		document.body.appendChild(target2);
		const instance2 = mount(ApprovalCard, {
			target: target2,
			props: {
				get approval() {
					return dismissTarget as PendingApproval;
				},
				showShortcuts: false
			}
		});
		flushSync();

		mockStore.dismissQuestion.mockImplementationOnce(async () => {
			dismissTarget = undefined;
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
