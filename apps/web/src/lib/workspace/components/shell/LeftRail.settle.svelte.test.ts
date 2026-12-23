import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Machine, ThreadSummary } from '$lib/workspace/types';
import { defaultSidebarOrgState } from '$lib/workspace/sidebarOrg';

const { storeRef } = vi.hoisted(() => ({
	storeRef: { current: null as Record<string, unknown> | null }
}));

if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
	Object.defineProperty(window, 'matchMedia', {
		writable: true,
		value: vi.fn((query: string) => ({
			matches: false,
			media: query,
			onchange: null,
			addListener: vi.fn(),
			removeListener: vi.fn(),
			addEventListener: vi.fn(),
			removeEventListener: vi.fn(),
			dispatchEvent: vi.fn()
		}))
	});
}

vi.mock('$env/dynamic/public', () => ({
	env: {}
}));

vi.mock('$app/paths', () => ({
	resolve: (p: string) => p
}));

vi.mock('$lib/workspace/mode.svelte', () => ({
	workspaceMode: { isHosted: true, isLocal: false }
}));

vi.mock('$lib/billing.svelte', () => ({
	billingStore: { info: undefined, me: undefined, mode: 'unknown', refresh: async () => {} }
}));

vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), {
		success: vi.fn(),
		error: vi.fn()
	})
}));

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get(_target, prop) {
				return storeRef.current?.[prop as string];
			},
			set(_target, prop, value) {
				if (storeRef.current) storeRef.current[prop as string] = value;
				return true;
			}
		}
	)
}));

import LeftRail from './LeftRail.svelte';

function makeMachine(overrides: Partial<Machine> = {}): Machine {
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
		active_threads: 3,
		...overrides
	};
}

function makeThread(overrides: Partial<ThreadSummary> = {}): ThreadSummary {
	return {
		id: 'th-1',
		machine: 'kanali',
		title: 'Thread 1',
		agent: 'claude',
		model: 'claude-sonnet-4',
		worktree: '/home/dev/kanali',
		branch: 'main',
		access_mode: 'supervised',
		status: 'idle',
		bucket: 'ready',
		settled: false,
		pinned: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 1,
		context_tokens: 0,
		output_tokens: 0,
		created_at: '2026-12-20T09:00:00Z',
		updated_at: '2026-12-20T10:00:00Z',
		...overrides
	};
}

const mockStore = $state({
	machines: [makeMachine()],
	threads: [] as ThreadSummary[],
	activeMachineSlug: 'kanali' as string | undefined,
	activeThreadId: 'th-1' as string | undefined,
	draftNewThread: false,
	railGroupMode: 'machine' as 'recent' | 'machine' | 'groups',
	goals: [],
	goalsSupported: false,
	goalsSupportedOn: vi.fn(() => false),
	goalFor: vi.fn(() => undefined),
	goalReveal: null,
	railSortMode: 'updated' as 'updated' | 'created' | 'activity',
	sidebarOrg: defaultSidebarOrgState(),
	wakingState: null as { slug: string; threadId?: string } | null,
	orphanApprovals: [] as unknown[],
	approvals: [] as unknown[],
	pendingApprovals: [] as unknown[],
	allPendingApprovals: [] as unknown[],
	terminals: [] as unknown[],
	nowMs: Date.parse('2026-12-20T10:05:00Z'),
	offline: false,
	loading: false,
	inspectorMode: 'none' as string,
	machineInspectorTab: 'overview' as string,
	newMachineModalOpen: false,
	readSidebarOrg: vi.fn((fallback?: unknown) => fallback ?? defaultSidebarOrgState()),
	commitSidebarOrg: vi.fn(),
	isThreadCachedResting: vi.fn(() => false),
	isMachineCollapsed: vi.fn(() => false),
	setMachineCollapsed: vi.fn(),
	toggleMachineCollapsed: vi.fn(),
	isMachineWaking: vi.fn(() => false),
	wakingTierFor: vi.fn(() => undefined),
	isRegeneratingTitle: vi.fn(() => false),
	formatRemainingTtl: vi.fn(() => '2h'),
	selectThread: vi.fn(async () => {}),
	selectMachine: vi.fn(async () => {}),
	startDraftThread: vi.fn(),
	settleThread: vi.fn<(_m: string, id: string, settled: boolean) => Promise<void>>(async () => {}),
	updateThreadSettings: vi.fn(async () => {}),
	toggleThreadSubscribed: vi.fn(async () => {}),
	setThreadRailPosition: vi.fn(async () => {}),
	renameThread: vi.fn(async () => {}),
	regenerateThreadTitle: vi.fn(async () => {}),
	deleteThread: vi.fn(async () => {}),
	openMachineAccess: vi.fn(async () => {}),
	openInspector: vi.fn()
});

storeRef.current = mockStore as unknown as Record<string, unknown>;

async function flushRaf(): Promise<void> {
	await new Promise<void>((resolve) => {
		queueMicrotask(() => {
			setTimeout(() => resolve(), 30);
		});
	});
}

function resetStore(): void {
	mockStore.machines = [makeMachine()];
	mockStore.threads = [
		makeThread({ id: 'th-1', title: 'First thread', updated_at: '2026-12-20T10:03:00Z' }),
		makeThread({ id: 'th-2', title: 'Second thread', updated_at: '2026-12-20T10:02:00Z' }),
		makeThread({ id: 'th-3', title: 'Third thread', updated_at: '2026-12-20T10:01:00Z' }),
		makeThread({
			id: 'th-done',
			title: 'Older settled',
			settled: true,
			bucket: 'settled',
			updated_at: '2026-12-20T08:00:00Z'
		})
	];
	mockStore.activeMachineSlug = 'kanali';
	mockStore.activeThreadId = 'th-1';
	mockStore.railGroupMode = 'machine';
	mockStore.settleThread.mockReset();
}

describe('LeftRail settle focus recovery', () => {
	let target: HTMLDivElement | null = null;
	let instance: Record<string, unknown> | null = null;

	afterEach(() => {
		if (instance) {
			unmount(instance);
			instance = null;
		}
		target?.remove();
		target = null;
		vi.restoreAllMocks();
	});

	it('recovers focus without scrolling and never jumps to Done when settling with Done expanded', async () => {
		resetStore();
		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		// Expand Done shelf first (which also focuses shelf:settled).
		const doneToggle = target.querySelector<HTMLButtonElement>('[data-nav-id="shelf:settled"]')!;
		doneToggle.focus();
		doneToggle.click();
		flushSync();
		expect(doneToggle.getAttribute('aria-expanded')).toBe('true');

		const focusCalls: Array<{ navId: string | undefined; opts: FocusOptions | undefined }> = [];
		const origFocus = HTMLElement.prototype.focus;
		vi.spyOn(HTMLElement.prototype, 'focus').mockImplementation(function (
			this: HTMLElement,
			opts?: FocusOptions
		) {
			focusCalls.push({ navId: this.dataset.navId, opts });
			return origFocus.call(this, opts);
		});

		mockStore.settleThread.mockImplementation(async (_m: string, id: string, settled: boolean) => {
			mockStore.threads = mockStore.threads.map((t) =>
				t.id === id ? { ...t, settled, bucket: settled ? 'settled' : 'ready' } : t
			);
			flushSync();
		});

		// Click "Mark done" directly on the second row without focusing the row div first.
		const row2 = target.querySelector<HTMLElement>('[data-nav-id="thread:kanali:th-2"]')!;
		const doneBtn = row2.querySelector<HTMLButtonElement>('button[aria-label="Mark done"]')!;
		doneBtn.focus();
		focusCalls.length = 0;
		doneBtn.click();
		// The rail moves focus on an animation frame, which a busy machine delays.
		await vi.waitFor(() => expect(focusCalls.length).toBeGreaterThan(0));
		await flushRaf();
		const recovered = focusCalls[focusCalls.length - 1];
		expect(recovered.navId).toBe('thread:kanali:th-3');
		expect(recovered.opts).toEqual({ preventScroll: true });
	});

	it('does not jump focus to shelf:settled across the two-step active-thread settle transition', async () => {
		resetStore();
		target = document.createElement('div');
		document.body.appendChild(target);
		instance = mount(LeftRail, { target });
		flushSync();

		const row1 = target.querySelector<HTMLElement>('[data-nav-id="thread:kanali:th-1"]')!;
		row1.focus();
		flushSync();

		const focusCalls: Array<{ navId: string | undefined; opts: FocusOptions | undefined }> = [];
		const origFocus = HTMLElement.prototype.focus;
		vi.spyOn(HTMLElement.prototype, 'focus').mockImplementation(function (
			this: HTMLElement,
			opts?: FocusOptions
		) {
			focusCalls.push({ navId: this.dataset.navId, opts });
			return origFocus.call(this, opts);
		});

		// Mirror store.settleThread: first thread.settled flips true while still active (mounts activeSettledThread under Done),
		// then activeThreadId switches to the next open thread before the animation frame runs.
		mockStore.settleThread.mockImplementation(async (_m: string, id: string, settled: boolean) => {
			mockStore.threads = mockStore.threads.map((t) =>
				t.id === id ? { ...t, settled, bucket: settled ? 'settled' : 'ready' } : t
			);
			flushSync();
			await Promise.resolve();
			mockStore.activeThreadId = 'th-2';
			flushSync();
		});

		const doneBtn = row1.querySelector<HTMLButtonElement>('button[aria-label="Mark done"]')!;
		doneBtn.focus();
		focusCalls.length = 0;
		doneBtn.click();
		// The rail moves focus on an animation frame, which a busy machine delays.
		await vi.waitFor(() => expect(focusCalls.length).toBeGreaterThan(0));
		await flushRaf();
		const recovered = focusCalls[focusCalls.length - 1];
		expect(recovered.navId).toBe('thread:kanali:th-2');
		expect(recovered.opts).toEqual({ preventScroll: true });
	});
});
