import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('$env/dynamic/public', () => ({
	env: {
		PUBLIC_API_URL: 'https://api.repose.test/v1',
		PUBLIC_WORKSPACE_MODE: ''
	}
}));

const ROOT = '/home/dev/kestrel';

const mockStore = vi.hoisted(() => ({
	runningShellCommand: () => undefined,
	initialized: true,
	machines: [{ slug: 'kanali', name: 'kanali', state: 'running', is_local: true }],
	activeMachineSlug: 'kanali',
	activeMachine: { slug: 'kanali', name: 'kanali', state: 'running', is_local: true },
	agents: [],
	slashCommands: [],
	threads: [],
	activeThread: undefined as unknown,
	activeThreadId: undefined as string | undefined,
	draftNewThread: true,
	draftAgent: 'claude',
	draftModel: 'claude-opus-5-5',
	draftEffort: undefined as unknown,
	activeEffort: undefined as unknown,
	currentModelOption: undefined as unknown,
	composerAttachments: [] as unknown[],
	composerDraft: '',
	composerFocusNonce: 0,
	gitState: undefined as unknown,
	gitBranches: undefined as unknown,
	activeWorktreePath: undefined as string | undefined,
	activeAside: null,
	canReopenLastAside: false,
	freshSessionArmed: false,
	wakingState: null,
	workspaceUnavailable: null,
	restartingMachine: false,
	inspectorMode: null as string | null,
	activeFileTab: undefined as unknown,
	previewTarget: { kind: 'browser' } as unknown,
	refreshAgents: vi.fn(async () => {}),
	refreshCommandsForAgent: vi.fn(async () => {}),
	setDraftAgentModel: vi.fn(() => {}),
	setEffort: vi.fn(async () => {}),
	setThreadAgentModel: vi.fn(async () => {}),
	sendMessage: vi.fn(async () => {}),
	isMachineWaking: vi.fn(() => false),
	wakingTierFor: vi.fn(() => undefined)
}));

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: mockStore,
	formatEffortLabel: (lvl: string) => lvl,
	formatModelName: (id: string) => id
}));

vi.mock('svelte-sonner', () => ({
	toast: { success: vi.fn(), error: vi.fn() }
}));

import ComposerBar from './ComposerBar.svelte';

function key(el: Element, k: string): KeyboardEvent {
	const e = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true });
	el.dispatchEvent(e);
	return e;
}

describe('"this file" in the composer', () => {
	let target: HTMLDivElement;
	let comp: ReturnType<typeof mount> | null = null;
	const chip = () => target.querySelector<HTMLButtonElement>('[data-testid="composer-desk-pointer"]');
	const input = () => target.querySelector<HTMLTextAreaElement>('textarea.composer-input')!;

	beforeEach(() => {
		target = document.createElement('div');
		document.body.appendChild(target);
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
		mockStore.composerDraft = 'Summarise this file.';
		mockStore.inspectorMode = 'file';
		mockStore.activeFileTab = {
			id: 'ft-1',
			machine: 'kanali',
			path: `${ROOT}/docs/ARCHITECTURE.md`,
			worktree: ROOT
		};
		mockStore.previewTarget = { kind: 'browser' };
		mockStore.activeWorktreePath = ROOT;
		mockStore.gitState = { active_worktree: ROOT, worktrees: [{ path: ROOT, branch: 'main' }] };
	});

	afterEach(() => {
		if (comp) unmount(comp);
		comp = null;
		target.remove();
	});

	it('offers the shown file, and Tab puts it in the draft as a mention', () => {
		comp = mount(ComposerBar, { target });
		flushSync();
		expect(chip()?.dataset.kind).toBe('file');
		expect(chip()?.querySelector('.composer-point-what')?.textContent).toBe('@docs/ARCHITECTURE.md');
		// Nothing is in the draft until you take it.
		expect(mockStore.composerDraft).toBe('Summarise this file.');

		const e = key(input(), 'Tab');
		expect(e.defaultPrevented).toBe(true);
		expect(mockStore.composerDraft).toBe('Summarise this file @docs/ARCHITECTURE.md.');
	});

	it('takes a click the same way and keeps the keyboard in the composer', () => {
		comp = mount(ComposerBar, { target });
		flushSync();
		const down = new Event('pointerdown', { bubbles: true, cancelable: true });
		chip()!.dispatchEvent(down);
		expect(down.defaultPrevented).toBe(true);
		chip()!.click();
		expect(mockStore.composerDraft).toBe('Summarise this file @docs/ARCHITECTURE.md.');
	});

	it('goes on Esc and leaves the draft alone', () => {
		comp = mount(ComposerBar, { target });
		flushSync();
		const e = key(input(), 'Escape');
		expect(e.defaultPrevented).toBe(true);
		flushSync();
		expect(chip()).toBeNull();
		expect(mockStore.composerDraft).toBe('Summarise this file.');
		// Tab is the browser's again.
		expect(key(input(), 'Tab').defaultPrevented).toBe(false);
	});

	it('offers the previewed address for "this page"', () => {
		mockStore.composerDraft = 'Does this page load?';
		mockStore.inspectorMode = 'preview';
		mockStore.previewTarget = { kind: 'port', port: 4311, path: '/api/summary' };
		comp = mount(ComposerBar, { target });
		flushSync();
		expect(chip()?.dataset.kind).toBe('page');
		key(input(), 'Tab');
		expect(mockStore.composerDraft).toBe('Does this page http://localhost:4311/api/summary load?');
	});

	it('offers nothing without the phrase, without the file, or beside a closed dock', () => {
		for (const set of [
			() => (mockStore.composerDraft = 'Summarise the ledger'),
			() => (mockStore.inspectorMode = null),
			() => (mockStore.inspectorMode = 'preview'),
			() => (mockStore.activeFileTab = undefined),
			() => (mockStore.composerDraft = 'Summarise this file @docs/ARCHITECTURE.md')
		]) {
			mockStore.composerDraft = 'Summarise this file.';
			mockStore.inspectorMode = 'file';
			mockStore.activeFileTab = { id: 'ft-1', machine: 'kanali', path: `${ROOT}/docs/ARCHITECTURE.md`, worktree: ROOT };
			set();
			const c = mount(ComposerBar, { target });
			flushSync();
			expect(chip()).toBeNull();
			expect(key(input(), 'Tab').defaultPrevented).toBe(false);
			unmount(c);
		}
	});
});
