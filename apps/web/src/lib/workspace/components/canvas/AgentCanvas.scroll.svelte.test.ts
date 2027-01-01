import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

import type { Machine, ThreadDetail, Turn } from '$lib/workspace/types';
import { forgetScroll, recallScroll, rememberScroll, scrollKey } from '$lib/workspace/scrollMemory';

const AWAKE_MACHINE: Machine = {
	slug: 'box-a',
	name: 'box-a',
	state: 'running',
	size: 'small',
	is_local: false,
	memory_mb: 4096,
	memory_used_mb: 512,
	disk_gb: 20,
	disk_used_gb: 4,
	keep_awake: false,
	default_repo: 'owner/box-a',
	active_ports: 0,
	pending_approvals: 0,
	active_threads: 2
};

const SECOND_MACHINE: Machine = {
	...AWAKE_MACHINE,
	slug: 'box-b',
	name: 'box-b',
	default_repo: 'owner/box-b'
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

function makeTurn(index: number, prefix = 'turn', opts?: { stub?: boolean }): Turn {
	if (opts?.stub) {
		return {
			id: `${prefix}-${index}`,
			index,
			prompt: '',
			assistant_md: '',
			steps: [],
			created_at: `2026-12-30T10:${String(index).padStart(2, '0')}:00Z`,
			streaming: false,
			edited_files: [],
			context_tokens: 0,
			output_tokens: 0,
			stub: true
		};
	}
	return {
		id: `${prefix}-${index}`,
		index,
		prompt: `Prompt ${index}`,
		assistant_md: `Answer ${index} with details.`,
		steps: [],
		created_at: `2026-12-30T10:${String(index).padStart(2, '0')}:00Z`,
		streaming: false,
		edited_files: [],
		context_tokens: 100,
		output_tokens: 50
	};
}

function makeThread(
	id: string,
	turnCount: number,
	opts?: { machine?: string; prefix?: string; stubBefore?: number }
): ThreadDetail {
	const machine = opts?.machine ?? 'box-a';
	const prefix = opts?.prefix ?? `${id}-t`;
	const stubBefore = opts?.stubBefore ?? 0;
	const turns: Turn[] = [];
	for (let i = 0; i < turnCount; i += 1) {
		turns.push(makeTurn(i, prefix, { stub: i < stubBefore }));
	}
	return {
		id,
		machine,
		title: `Thread ${id}`,
		agent: 'claude',
		model: 'claude-opus-5-5',
		worktree: `/home/dev/${machine}`,
		branch: 'main',
		access_mode: 'full',
		bucket: 'ready',
		status: 'idle',
		status_line: '',
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turns,
		queue: [],
		pending_approvals: [],
		created_at: '2026-12-30T10:00:00Z',
		updated_at: '2026-12-30T10:30:00Z',
		context_tokens: 1000,
		output_tokens: 500,
		turn_count: turnCount
	};
}

const mockStore = $state({
	runningShellCommand: () => undefined,
	initialized: true,
	machines: [AWAKE_MACHINE, SECOND_MACHINE] as Machine[],
	activeMachineSlug: 'box-a',
	activeMachine: AWAKE_MACHINE as Machine | undefined,
	agents: [],
	slashCommands: [],
	threads: [],
	activeThread: undefined as ThreadDetail | undefined,
	activeThreadId: undefined as string | undefined,
	activeThreadSummary: undefined,
	activePendingApprovals: [],
	draftNewThread: false,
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
	wakingState: null,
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
	isMachineWaking: () => false,
	wakingTierFor: () => undefined,
	wakingStartedAtFor: () => undefined,
	prewakeMachineForCompose: vi.fn(),
	ensureMachineAwakeForComposer: vi.fn(async () => {}),
	noteComposerUserEdit: vi.fn(),
	createThread: vi.fn(async () => {}),
	sendMessage: vi.fn(async () => {}),
	cancelTurn: vi.fn(async () => {}),
	setFocusedPane: vi.fn(),
	focusComposer: vi.fn(),
	refreshAgents: vi.fn(async () => {}),
	refreshCommandsForAgent: vi.fn(async () => {}),
	wantTurnsFrom: vi.fn(),
	loadStepText: vi.fn(async () => true),
	loadFindText: vi.fn(async () => {})
});

hoisted.target = mockStore as unknown as Record<string, unknown>;

import AgentCanvas from './AgentCanvas.svelte';

function makeRect(top: number, height: number, width = 720): DOMRect {
	return {
		x: 0,
		y: top,
		top,
		left: 0,
		right: width,
		bottom: top + height,
		width,
		height,
		toJSON: () => ({})
	} as DOMRect;
}

/**
 * Installs dynamic layout geometry on `.timeline-scroll` and its `[data-turn-id]`
 * children so tests exercise real anchor capture, turn-anchored restore, scroll
 * clamping, prepend shifts, and ResizeObserver behavior deterministically.
 */
function attachGeometry(
	scrollEl: HTMLElement,
	opts?: { clientHeight?: number; defaultTurnHeight?: number; heights?: Map<string, number> }
) {
	const clientHeight = opts?.clientHeight ?? 800;
	const defaultTurnHeight = opts?.defaultTurnHeight ?? 400;
	const heights = opts?.heights ?? new Map<string, number>();
	let currentTop = 0;

	const getTurnEls = () => Array.from(scrollEl.querySelectorAll<HTMLElement>('[data-turn-id]'));
	const heightOf = (el: HTMLElement) => heights.get(el.dataset.turnId ?? '') ?? defaultTurnHeight;
	const totalHeight = () => getTurnEls().reduce((sum, el) => sum + heightOf(el), 0);

	Object.defineProperty(scrollEl, 'clientHeight', { get: () => clientHeight, configurable: true });
	Object.defineProperty(scrollEl, 'scrollHeight', { get: () => totalHeight(), configurable: true });
	Object.defineProperty(scrollEl, 'scrollTop', {
		get: () => currentTop,
		set: (v: number) => {
			const max = Math.max(0, totalHeight() - clientHeight);
			currentTop = Math.max(0, Math.min(max, v));
		},
		configurable: true
	});
	scrollEl.getBoundingClientRect = () => makeRect(0, clientHeight);
	scrollEl.scrollTo = ((arg: ScrollToOptions | number, y?: number) => {
		const next = typeof arg === 'number' ? (y ?? 0) : (arg.top ?? currentTop);
		scrollEl.scrollTop = next;
	}) as typeof scrollEl.scrollTo;

	const patchTurnRects = () => {
		for (const el of getTurnEls()) {
			el.getBoundingClientRect = () => {
				let offset = 0;
				for (const cur of getTurnEls()) {
					if (cur === el) break;
					offset += heightOf(cur);
				}
				return makeRect(offset - currentTop, heightOf(el));
			};
		}
	};
	patchTurnRects();

	const observer = new MutationObserver(patchTurnRects);
	observer.observe(scrollEl, { childList: true, subtree: true });

	return {
		heights,
		patchTurnRects,
		getRawTop: () => currentTop,
		setRawTop: (v: number) => {
			currentTop = v;
		},
		cleanup: () => observer.disconnect()
	};
}

async function flushFrames(count = 3): Promise<void> {
	for (let i = 0; i < count; i += 1) {
		await Promise.resolve();
		vi.advanceTimersByTime(16);
		flushSync();
	}
}

describe('AgentCanvas thread scroll pinning and restore', () => {
	let target: HTMLDivElement;
	let mounted: ReturnType<typeof mount> | null = null;
	let resizeCallbacks: Array<() => void> = [];
	let geomCleanups: Array<() => void> = [];

	beforeEach(() => {
		vi.useFakeTimers();
		forgetScroll();
		resizeCallbacks = [];
		geomCleanups = [];

		target = document.createElement('div');
		document.body.appendChild(target);

		mockStore.machines = [AWAKE_MACHINE, SECOND_MACHINE];
		mockStore.activeMachine = AWAKE_MACHINE;
		mockStore.activeMachineSlug = 'box-a';
		mockStore.draftNewThread = false;
		mockStore.activeThread = undefined;
		mockStore.activeThreadId = undefined;
		mockStore.loadingThread = false;
		mockStore.findInThreadOpen = false;
		mockStore.findJumpTarget = null;
		mockStore.wantTurnsFrom.mockClear();

		vi.stubGlobal(
			'requestAnimationFrame',
			vi.fn((cb: FrameRequestCallback) => {
				return window.setTimeout(() => cb(performance.now()), 16);
			})
		);
		vi.stubGlobal(
			'cancelAnimationFrame',
			vi.fn((id: number) => {
				window.clearTimeout(id);
			})
		);
		vi.stubGlobal(
			'ResizeObserver',
			class {
				#cb: () => void;
				constructor(cb: () => void) {
					this.#cb = cb;
				}
				observe() {
					if (!resizeCallbacks.includes(this.#cb)) resizeCallbacks.push(this.#cb);
				}
				unobserve() {}
				disconnect() {
					resizeCallbacks = resizeCallbacks.filter((c) => c !== this.#cb);
				}
			}
		);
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
		for (const fn of geomCleanups) fn();
		if (mounted) {
			unmount(mounted);
			mounted = null;
		}
		target.remove();
		vi.unstubAllGlobals();
		vi.useRealTimers();
	});

	function mountWithThread(thread: ThreadDetail, opts?: { defaultTurnHeight?: number; clientHeight?: number }) {
		mockStore.activeMachine =
			mockStore.machines.find((m) => m.slug === thread.machine) ?? AWAKE_MACHINE;
		mockStore.activeMachineSlug = thread.machine;
		mockStore.activeThread = thread;
		mockStore.activeThreadId = thread.id;
		mounted = mount(AgentCanvas, { target });
		flushSync();
		const scrollEl = target.querySelector<HTMLElement>('.timeline-scroll')!;
		expect(scrollEl).toBeTruthy();
		const geom = attachGeometry(scrollEl, opts);
		geomCleanups.push(geom.cleanup);
		return { scrollEl, geom };
	}

	function switchThread(thread: ThreadDetail) {
		mockStore.activeMachine =
			mockStore.machines.find((m) => m.slug === thread.machine) ?? AWAKE_MACHINE;
		mockStore.activeMachineSlug = thread.machine;
		mockStore.activeThread = thread;
		mockStore.activeThreadId = thread.id;
		flushSync();
	}

	it('stays pinned at the bottom when the 60ms idle drawOlder prepends older turns on a newly joined thread', async () => {
		// 15 turns * 400px: initial 3 turns = 1200px (maxScroll = 400 < clientHeight 800),
		// so the 60ms idle timer automatically calls drawOlder() to prepend 6 older turns (+2400px).
		const threadA = makeThread('thr-a', 15);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(2);

		// Initially pinned at bottom of last 3 turns (1200 - 800 = 400).
		expect(scrollEl.scrollTop).toBe(400);

		// Advance past 60ms idle timer: drawOlder() prepends 6 older turns (total 9 turns = 3600px, maxScroll = 2800).
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(3);

		expect(scrollEl.querySelectorAll('[data-turn-id]').length).toBe(9);
		expect(scrollEl.scrollHeight).toBe(3600);
		// Must stay pinned at the bottom (2800), NOT stranded at 400!
		expect(scrollEl.scrollTop).toBe(2800);

		// Switching away and back must reopen at the bottom too.
		const threadB = makeThread('thr-b', 5);
		switchThread(threadB);
		await flushFrames(3);
		expect(recallScroll(scrollKey('box-a', 'thr-a'))?.pinnedToBottom).toBe(true);

		switchThread(threadA);
		await flushFrames(3);
		expect(scrollEl.scrollTop).toBe(scrollEl.scrollHeight - scrollEl.clientHeight);
	});

	it('does not let a stale or clamped scroll event during thread switch poison the incoming thread', async () => {
		const threadA = makeThread('thr-a', 10);
		const threadB = makeThread('thr-b', 10);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(3);

		// Switch to threadB while simulating a stale scroll event mid-switch at scrollTop=100 (higher up).
		switchThread(threadB);
		scrollEl.scrollTop = 100;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(4);

		// Thread B must ignore the stale pre-position scroll event and open at its bottom.
		expect(scrollEl.scrollTop).toBe(scrollEl.scrollHeight - scrollEl.clientHeight);
		expect(recallScroll(scrollKey('box-a', 'thr-b'))?.pinnedToBottom ?? true).toBe(true);
	});

	it('restores the exact anchored turn even when earlier folds collapse or older turns prepend', async () => {
		const threadA = makeThread('thr-a', 12);
		const threadB = makeThread('thr-b', 4);
		const { scrollEl, geom } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(3);

		// Let idle drawOlder draw 9 turns (turns 3..11).
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(3);
		expect(scrollEl.querySelectorAll('[data-turn-id]').length).toBe(9);

		// User scrolls up to turn 7 + 120px offset:
		// turns drawn are 3,4,5,6,7,8,9,10,11 -> turn 7 is at index 4 -> top = 4*400 = 1600 -> scrollTop = 1720.
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -120 }));
		scrollEl.scrollTop = 1720;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);

		const saved = recallScroll(scrollKey('box-a', 'thr-a'));
		expect(saved?.pinnedToBottom).toBe(false);
		expect(saved?.anchorTurnId).toBe('thr-a-t-7');
		expect(saved?.anchorOffset).toBe(120);

		// Switch away to Thread B.
		switchThread(threadB);
		await flushFrames(3);

		// Simulate turn 6 (above turn 7) collapsing from 400px to 100px while away!
		geom.heights.set('thr-a-t-6', 100);

		// Return to Thread A: wantedFrom opens at anchorIdx - 1 = turn 6 (turns 6..11).
		switchThread(threadA);
		await flushFrames(4);

		// Turn 6 is 100px tall -> turn 7 starts at 100px -> +120px offset = 220px!
		// Even after idle drawOlder prepends turns 0..5 (+2400px), turn 7 must stay at the exact same pixel!
		const turn7BeforeIdle = scrollEl.querySelector<HTMLElement>('[data-turn-id="thr-a-t-7"]')!;
		expect(turn7BeforeIdle.getBoundingClientRect().top).toBe(-120);

		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(4);

		const turn7AfterIdle = scrollEl.querySelector<HTMLElement>('[data-turn-id="thr-a-t-7"]')!;
		expect(turn7AfterIdle.getBoundingClientRect().top).toBe(-120);
	});

	it('waits for a stubbed anchor turn to fill instead of clamping and overwriting scrollMemory', async () => {
		const stubbedThreadA = makeThread('thr-a', 15, { stubBefore: 12 });
		const keyA = scrollKey('box-a', 'thr-a')!;
		rememberScroll(keyA, {
			scrollTop: 2200,
			pinnedToBottom: false,
			fromTurn: 'thr-a-t-4',
			anchorTurnId: 'thr-a-t-5',
			anchorOffset: 90
		});

		const { scrollEl } = mountWithThread(stubbedThreadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(4);

		// Turns 0..11 are stubs, so thr-a-t-5 is not in DOM yet; restore must wait and preserve scrollMemory.
		expect(scrollEl.querySelector('[data-turn-id="thr-a-t-5"]')).toBeNull();
		expect(recallScroll(keyA)?.anchorTurnId).toBe('thr-a-t-5');

		// Now #fillThread fills turns 4..11!
		const filledTurns = stubbedThreadA.turns.map((t, i) =>
			i >= 4 && i < 12 ? makeTurn(i, 'thr-a-t') : t
		);
		mockStore.activeThread = { ...stubbedThreadA, turns: filledTurns };
		flushSync();
		await flushFrames(4);

		const turn5 = scrollEl.querySelector<HTMLElement>('[data-turn-id="thr-a-t-5"]')!;
		expect(turn5).toBeTruthy();
		expect(turn5.getBoundingClientRect().top).toBe(-90);
	});

	it('keeps viewport steady when async fillStubs prepends older turns while scrolled up', async () => {
		// Start with turns 0..10 stubbed and turns 11..14 full; let idle drawOlder pull turn 11 in.
		const threadA = makeThread('thr-a', 15, { stubBefore: 11 });
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(3);
		vi.advanceTimersByTime(60);
		flushSync();
		await flushFrames(3);

		// Scroll up to turn 12 + 50px (drawn turns 11..14: turn 11=[0..400], turn 12=[400..800] -> scrollTop=450).
		// Note: scrollTop=450 < clientHeight*1.5 calls drawOlder(), which requests wantedFrom=5 while stubs are loading.
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -100 }));
		scrollEl.scrollTop = 450;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);

		const turn12Before = scrollEl.querySelector<HTMLElement>('[data-turn-id="thr-a-t-12"]')!;
		expect(turn12Before.getBoundingClientRect().top).toBe(-50);

		// Async fillStubs fills turns 5..10 (+2400px prepended above turn 11!).
		const filled = threadA.turns.map((t, i) => (i >= 5 && i < 11 ? makeTurn(i, 'thr-a-t') : t));
		mockStore.activeThread = { ...threadA, turns: filled };
		flushSync();
		await flushFrames(3);

		const turn12After = scrollEl.querySelector<HTMLElement>('[data-turn-id="thr-a-t-12"]')!;
		expect(turn12After.getBoundingClientRect().top).toBe(-50);
	});

	it('does not unpin when content grows while pinned and a late scroll event arrives at the old scrollTop', async () => {
		const threadA = makeThread('thr-a', 4);
		// Pinned at bottom: 3 drawn turns = 1200 -> scrollTop = 400.
		const { scrollEl, geom } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(2);
		expect(scrollEl.scrollTop).toBe(400);

		// Wait for idle drawOlder to finish (4 turns = 1600 -> scrollTop = 800).
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(4);
		expect(scrollEl.scrollTop).toBe(800);

		// Simulate a Mermaid diagram or image expanding the last turn by +350px,
		// followed by a stray browser scroll event before ResizeObserver runs!
		geom.heights.set('thr-a-t-3', 750);
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);

		// Must stay pinned at the new bottom (1150) and NOT save pinnedToBottom: false!
		expect(scrollEl.scrollTop).toBe(1150);
		expect(recallScroll(scrollKey('box-a', 'thr-a'))?.pinnedToBottom ?? true).toBe(true);
	});

	it('allows immediate wheel-up breakout even during active streaming programmatic pins', async () => {
		const threadA = makeThread('thr-a', 6);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(4);

		// Stream a chunk on the last turn (triggers pinElementToBottom -> syncScrollDepth > 0).
		const updatedTurns = threadA.turns.slice();
		updatedTurns[5] = { ...updatedTurns[5], assistant_md: 'Streaming chunk 1...', streaming: true };
		mockStore.activeThread = { ...threadA, status: 'working', turns: updatedTurns };
		flushSync();
		await Promise.resolve();

		// Immediately wheel up while syncScrollDepth is still active!
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -120 }));
		scrollEl.scrollTop = 100;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);

		// Must stay at 100 and NOT get yanked back to bottom!
		expect(scrollEl.scrollTop).toBe(100);
		expect(recallScroll(scrollKey('box-a', 'thr-a'))?.pinnedToBottom).toBe(false);
	});

	it('keeps pinnedToBottom true through Jump to latest smooth scroll and when switching threads mid-animation', async () => {
		const threadA = makeThread('thr-a', 6);
		const threadB = makeThread('thr-b', 4);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(4);
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(4);

		// Scroll way up so the "Jump to latest" button appears.
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -400 }));
		scrollEl.scrollTop = 100;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);

		const jumpBtn = target.querySelector<HTMLButtonElement>('button.jump-pill');
		expect(jumpBtn).toBeTruthy();

		// Override scrollTo to simulate smooth animation (does NOT jump instantaneously).
		scrollEl.scrollTo = vi.fn() as unknown as typeof scrollEl.scrollTo;
		jumpBtn!.click();
		flushSync();

		// Mid-animation scroll event at scrollTop=300 (still far from bottom): must NOT unpin!
		scrollEl.scrollTop = 300;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(2);

		// Switch away mid-animation and come back: must open at bottom!
		switchThread(threadB);
		await flushFrames(3);
		expect(recallScroll(scrollKey('box-a', 'thr-a'))?.pinnedToBottom).toBe(true);

		switchThread(threadA);
		await flushFrames(4);
		expect(scrollEl.scrollTop).toBe(scrollEl.scrollHeight - scrollEl.clientHeight);
	});

	it('does not yank back to bottom when scrolling up on a short tail (<220px maxScroll) with older turns above', async () => {
		// 12 turns * 310px -> initial 3 turns = 930px, clientHeight = 800 -> maxScroll = 130 < 220!
		const threadA = makeThread('thr-a', 12);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 310 });
		await flushFrames(2);
		expect(scrollEl.scrollTop).toBe(130);

		// User wheels up to 0 before idle timer fires.
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -130 }));
		scrollEl.scrollTop = 0;
		scrollEl.dispatchEvent(new Event('scroll'));
		flushSync();
		await flushFrames(3);

		// Older turns prepended (+6 * 310 = 1860px), and ResizeObserver fires:
		// must stay anchored on turn 9 (scrollTop=1860, top=0), NOT yank back to bottom (1990)!
		for (const cb of resizeCallbacks) cb();
		await flushFrames(3);
		const turn9 = scrollEl.querySelector<HTMLElement>('[data-turn-id="thr-a-t-9"]')!;
		expect(turn9.getBoundingClientRect().top).toBe(0);
		expect(scrollEl.scrollTop).toBe(1860);
		expect(scrollEl.scrollTop).toBeLessThan(scrollEl.scrollHeight - scrollEl.clientHeight);
	});

	it('pins back to bottom when the user submits a new message while scrolled up', async () => {
		const threadA = makeThread('thr-a', 6);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(3);
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(3);

		// User scrolls up to top.
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -400 }));
		scrollEl.scrollTop = 50;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);
		expect(recallScroll(scrollKey('box-a', 'thr-a'))?.pinnedToBottom).toBe(false);

		// User submits a new message -> store appends an optimistic turn.
		const optTurn: Turn = {
			id: 'opt-turn-1',
			index: 6,
			prompt: 'Follow-up question',
			assistant_md: '',
			steps: [],
			created_at: '2026-12-30T10:50:00Z',
			edited_files: [],
			context_tokens: 0,
			output_tokens: 0,
			streaming: true
		};
		mockStore.activeThread = {
			...threadA,
			status: 'working',
			turns: [...threadA.turns, optTurn]
		};
		flushSync();
		await flushFrames(4);

		expect(scrollEl.scrollTop).toBe(scrollEl.scrollHeight - scrollEl.clientHeight);
		expect(recallScroll(scrollKey('box-a', 'thr-a'))?.pinnedToBottom).toBe(true);
	});

	it('treats identical thread ids on different machines as distinct threads with separate scroll memory', async () => {
		const threadBoxA = makeThread('shared-id', 8, { machine: 'box-a', prefix: 'a-t' });
		const threadBoxB = makeThread('shared-id', 8, { machine: 'box-b', prefix: 'b-t' });
		const { scrollEl } = mountWithThread(threadBoxA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(3);
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(3);

		// Scroll up in box-a::shared-id.
		scrollEl.dispatchEvent(new WheelEvent('wheel', { deltaY: -300 }));
		scrollEl.scrollTop = 200;
		scrollEl.dispatchEvent(new Event('scroll'));
		await flushFrames(3);

		// Switch to box-b::shared-id (never visited) -> must open at bottom!
		switchThread(threadBoxB);
		await flushFrames(4);
		expect(scrollEl.scrollTop).toBe(scrollEl.scrollHeight - scrollEl.clientHeight);

		// Switch back to box-a::shared-id -> restores scrolled-up anchor!
		switchThread(threadBoxA);
		await flushFrames(4);
		expect(scrollEl.scrollTop).toBeLessThan(scrollEl.scrollHeight - scrollEl.clientHeight - 200);
	});

	it('resets drawn turn window when returning to a pinned thread via a short thread', async () => {
		const threadA = makeThread('thr-a', 15);
		const threadB = makeThread('thr-b', 2);
		const { scrollEl } = mountWithThread(threadA, { clientHeight: 800, defaultTurnHeight: 400 });
		await flushFrames(3);

		// Trigger idle drawOlder so Thread A draws 9 turns.
		vi.advanceTimersByTime(80);
		flushSync();
		await flushFrames(3);
		expect(scrollEl.querySelectorAll('[data-turn-id]').length).toBe(9);

		// Switch to short Thread B (never calls drawOlder), then back to Thread A.
		switchThread(threadB);
		await flushFrames(3);
		switchThread(threadA);
		flushSync();

		// Immediately on return (before 60ms idle timer), Thread A must start with FIRST_TURNS = 3!
		expect(scrollEl.querySelectorAll('[data-turn-id]').length).toBe(3);
	});
});
