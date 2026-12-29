import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import type { Machine, ThreadDetail } from '$lib/workspace/types';

const FROZEN_MACHINE: Machine = {
	slug: 'frozen-box',
	name: 'frozen-box',
	state: 'running',
	resting: { since: '2026-12-28T10:00:00Z', tier: 'frozen' },
	size: 'small',
	is_local: false,
	memory_mb: 4096,
	memory_used_mb: 0,
	disk_gb: 20,
	disk_used_gb: 2,
	keep_awake: false,
	default_repo: 'owner/frozen-box',
	active_ports: 0,
	pending_approvals: 0,
	active_threads: 0
};

const AWAKE_MACHINE: Machine = {
	...FROZEN_MACHINE,
	resting: undefined
};

const hoisted = vi.hoisted(() => ({
	target: null as Record<string, unknown> | null
}));

const storeProxy = vi.hoisted(
	() =>
		new Proxy({} as Record<string, unknown>, {
			get(_, prop) {
				return hoisted.target?.[prop as string];
			},
			set(_, prop, value) {
				if (hoisted.target) {
					hoisted.target[prop as string] = value;
				}
				return true;
			}
		})
);

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: storeProxy,
	formatEffortLabel: (lvl: string) => lvl,
	formatModelName: (id: string) => id
}));

vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), {
		success: vi.fn(),
		error: vi.fn()
	})
}));

const reactiveWake = $state({
	isWaking: false,
	tier: undefined as 'paused' | 'frozen' | 'stopped' | undefined,
	startedAt: undefined as number | undefined
});

const mockStore = $state({
	runningShellCommand: () => undefined,
	initialized: true,
	machines: [] as Machine[],
	activeMachineSlug: 'frozen-box',
	activeMachine: undefined as Machine | undefined,
	agents: [],
	slashCommands: [],
	threads: [],
	activeThread: undefined as ThreadDetail | undefined,
	activeThreadId: undefined as string | undefined,
	activeThreadSummary: undefined,
	activePendingApprovals: [],
	draftNewThread: true,
	draftAgent: 'claude' as const,
	draftModel: 'claude-opus-5-5',
	draftEffort: undefined,
	activeEffort: undefined,
	currentModelOption: undefined,
	composerAttachments: [],
	composerDraft: '',
	composerFocusNonce: 0,
	sendingMessage: false,
	gitState: undefined,
	gitBranches: undefined,
	activeWorktreePath: undefined,
	activeAside: null,
	canReopenLastAside: false,
	freshSessionArmed: false,
	wakingState: null as {
		slug: string;
		tier: 'paused' | 'frozen' | 'stopped';
		startedAt: number;
		threadId?: string;
		threadTitle?: string;
	} | null,
	wakeError: null,
	workspaceUnavailable: null,
	restartingMachine: false,
	error: null,
	loadingThread: false,
	nowMs: Date.now(),
	chatFontSize: 14,
	alwaysExpandThinking: false,
	findInThreadOpen: false,
	findMode: 'thread' as const,
	findFocusNonce: 0,
	findStepRequest: { direction: 1 as const, nonce: 0 },
	findJumpTarget: null,
	focusedPane: 'main' as const,
	goals: [],
	goalsSupported: false,
	goalLog: false,
	goalReveal: null,
	goalsSupportedOn: () => false,
	goalsAnsweredOn: () => true,
	goalFor: () => undefined,
	goalNameOf: () => '',
	isMachineWaking: () => reactiveWake.isWaking,
	wakingTierFor: () => reactiveWake.tier,
	wakingStartedAtFor: () => reactiveWake.startedAt,
	prewakeMachineForCompose: vi.fn(),
	ensureMachineAwakeForComposer: vi.fn(async () => {}),
	noteComposerUserEdit: vi.fn(),
	createThread: vi.fn(async () => {}),
	sendMessage: vi.fn(async () => {}),
	cancelTurn: vi.fn(async () => {}),
	setFocusedPane: vi.fn(),
	focusComposer: vi.fn(),
	refreshAgents: vi.fn(async () => {}),
	refreshCommandsForAgent: vi.fn(async () => {})
});

hoisted.target = mockStore as unknown as Record<string, unknown>;

import AgentCanvas from './AgentCanvas.svelte';
import ComposerBar from './ComposerBar.svelte';

describe('Thaw-on-type and queued thaw-on-send UX (I-2764)', () => {
	let target: HTMLDivElement;
	let mounted: ReturnType<typeof mount> | null = null;

	beforeEach(() => {
		target = document.createElement('div');
		document.body.appendChild(target);
		mockStore.machines = [FROZEN_MACHINE];
		mockStore.activeMachine = FROZEN_MACHINE;
		mockStore.activeMachineSlug = 'frozen-box';
		mockStore.draftNewThread = true;
		mockStore.activeThread = undefined;
		mockStore.activeThreadId = undefined;
		mockStore.composerDraft = '';
		mockStore.wakingState = null;
		mockStore.wakeError = null;
		mockStore.workspaceUnavailable = null;
		mockStore.nowMs = 1_700_000_005_000;
		reactiveWake.isWaking = false;
		reactiveWake.tier = undefined;
		reactiveWake.startedAt = undefined;
		mockStore.prewakeMachineForCompose.mockClear();
		mockStore.noteComposerUserEdit.mockClear();
		mockStore.createThread.mockClear();
		Object.defineProperty(window, 'matchMedia', {
			writable: true,
			value: vi.fn().mockImplementation((query: string) => ({
				matches: false,
				media: query,
				onchange: null,
				addEventListener: vi.fn(),
				removeEventListener: vi.fn(),
				addListener: vi.fn(),
				removeListener: vi.fn(),
				dispatchEvent: vi.fn()
			}))
		});
	});

	afterEach(() => {
		if (mounted) {
			unmount(mounted);
			mounted = null;
		}
		target.remove();
	});

	it('pre-thaws on non-empty user typing in ComposerBar and allows Enter submit while machine is thawing', () => {
		mounted = mount(ComposerBar, { target });
		const textarea = target.querySelector('textarea')!;
		expect(textarea).toBeTruthy();

		// Whitespace alone does not trigger background pre-thaw.
		textarea.value = '   ';
		textarea.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		expect(mockStore.prewakeMachineForCompose).not.toHaveBeenCalled();

		// First real character triggers pre-thaw on frozen-box.
		textarea.value = 'Fix flaky login';
		textarea.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		expect(mockStore.prewakeMachineForCompose).toHaveBeenCalledWith('frozen-box');

		// Even while thawing is in progress (wakingState + wakingTierFor active), Enter submits instead of eating input.
		reactiveWake.isWaking = true;
		reactiveWake.tier = 'frozen';
		mockStore.wakingState = {
			slug: 'frozen-box',
			tier: 'frozen',
			startedAt: 1_700_000_000_000
		};
		flushSync();

		const sendBtn = target.querySelector('button.send-btn') as HTMLButtonElement | null;
		expect(sendBtn?.disabled).toBe(false);

		textarea.dispatchEvent(
			new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
		);
		flushSync();
		expect(mockStore.createThread).toHaveBeenCalledWith(
			expect.objectContaining({ prompt: 'Fix flaky login' })
		);
	});

	it('keeps Start Canvas mounted during background thaw and renders Thawing instead of Working on queued turns', () => {
		// 1. Start Canvas during background pre-thaw stays mounted with inline Thawing banner + elapsed seconds.
		mockStore.draftNewThread = true;
		reactiveWake.isWaking = true;
		reactiveWake.tier = 'frozen';
		reactiveWake.startedAt = 1_700_000_000_000; // 5s ago
		mounted = mount(AgentCanvas, { target });
		flushSync();

		expect(target.textContent).toContain('What would you like to work on?');
		expect(target.textContent).toContain('Thawing frozen-box from saved memory…');
		expect(target.textContent).toContain('5s');

		unmount(mounted);
		mounted = null;

		// 2. Once user presses Enter while frozen-box is thawing, the optimistic turn shows Thawing frozen-box… (NOT Working)
		//    and suppresses the duplicate bottom rest banner.
		mockStore.draftNewThread = false;
		mockStore.activeThreadId = 'opt-thr-1';
		mockStore.activeThread = {
			id: 'opt-thr-1',
			machine: 'frozen-box',
			title: 'Fix flaky login',
			agent: 'claude',
			model: 'claude-opus-5-5',
			worktree: '',
			branch: '',
			access_mode: 'full',
			bucket: 'active',
			status: 'working',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 0,
			output_tokens: 0,
			updated_at: '2026-12-28T12:00:00Z',
			turns: [
				{
					id: 'opt-turn-1',
					index: 0,
					prompt: 'Fix flaky login',
					created_at: '2026-12-28T12:00:00Z',
					steps: [],
					blocks: [],
					assistant_md: '',
					streaming: true,
					edited_files: [],
					context_tokens: 0,
					output_tokens: 0
				}
			],
			queue: [],
			pending_approvals: []
		};

		mounted = mount(AgentCanvas, { target });
		flushSync();

		const turnWaking = target.querySelector('[data-testid="turn-waking-status"]');
		expect(turnWaking).toBeTruthy();
		expect(turnWaking?.textContent).toContain('Thawing frozen-box…');
		expect(turnWaking?.textContent).toContain('5s');
		expect(target.querySelector('.stream-wait:not(.stream-wait--waking)')).toBeNull();
		expect(target.querySelector('.rest-banner')).toBeNull();

		// 3. As soon as thaw completes, Thawing frozen-box… transitions seamlessly to Working!
		mockStore.activeMachine = AWAKE_MACHINE;
		mockStore.machines = [AWAKE_MACHINE];
		reactiveWake.isWaking = false;
		reactiveWake.tier = undefined;
		reactiveWake.startedAt = undefined;
		flushSync();

		expect(target.querySelector('[data-testid="turn-waking-status"]')).toBeNull();
		const workingEl = target.querySelector('.stream-wait');
		expect(workingEl?.textContent).toContain('Working');
	});
});
