// The Track B surfaces with the menu mounted: a right-click on the real
// component opens the rows, and a row runs the component's own handler. A row
// that deletes, restores, shuts down or closes a running program must open the
// ConfirmDialog and call nothing yet.
import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type {
	FsEntry,
	FsResponse,
	Machine,
	MachineGovernance,
	MCPListResponse,
	OpenFileTab,
	TerminalWindow
} from './types';

const storeRef = vi.hoisted(() => ({ current: null as Record<string, unknown> | null }));

const apiMocks = vi.hoisted(() => ({
	getMachineMCPs: vi.fn(),
	upsertMachineMCP: vi.fn(),
	deleteMachineMCP: vi.fn(),
	getMachineFS: vi.fn(),
	downloadFsFile: vi.fn(async () => {}),
	fetchFsRawBlob: vi.fn(async () => {
		throw new Error('no thumbnails here');
	}),
	getGitDiff: vi.fn(),
	getScripts: vi.fn(),
	runScript: vi.fn(),
	saveScript: vi.fn(),
	deleteScript: vi.fn(),
	preparePtyWsUrl: vi.fn(async () => 'ws://machine.test/pty'),
	stopPort: vi.fn(async () => {}),
	mintPreview: vi.fn(async () => ({
		url: 'https://preview.repose.test/p/abc/',
		expires_at: '2026-12-16T07:00:00Z'
	})),
	capturePreviewScreenshot: vi.fn()
}));

const xterm = vi.hoisted(() => ({
	last: null as null | {
		modes: { mouseTrackingMode: string };
		selected: boolean;
		selectAll: () => void;
		clear: () => void;
		paste: (text: string) => void;
	}
}));

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$app/paths', () => ({ resolve: (path: string) => path }));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));
vi.mock('$lib/workspace/mode.svelte', () => ({
	workspaceMode: { isHosted: true, isLocal: false, projectIdForSlug: () => undefined }
}));
vi.mock('svelte-sonner', () => ({
	toast: Object.assign(vi.fn(), { success: vi.fn(), error: vi.fn(), message: vi.fn() })
}));
vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get: (_target, prop) => storeRef.current?.[prop as string],
			set: (_target, prop, value) => {
				if (storeRef.current) storeRef.current[prop as string] = value;
				return true;
			}
		}
	),
	formatModelName: (m?: string) => m ?? ''
}));
vi.mock('$lib/workspace/api', () => ({
	...apiMocks,
	WorkspaceApiError: class extends Error {
		status = 500;
	}
}));
vi.mock('@xterm/xterm', () => ({
	Terminal: class {
		cols = 100;
		rows = 30;
		options = {};
		modes = { mouseTrackingMode: 'none' };
		selected = false;
		parser = {
			registerCsiHandler: () => {},
			registerOscHandler: () => {},
			registerDcsHandler: () => {}
		};
		selectAll = vi.fn();
		clear = vi.fn();
		paste = vi.fn();
		constructor() {
			xterm.last = this;
		}
		hasSelection() {
			return this.selected;
		}
		getSelection() {
			return 'picked';
		}
		clearSelection() {}
		loadAddon() {}
		open() {}
		reset() {}
		focus() {}
		dispose() {}
		attachCustomKeyEventHandler() {}
		onData() {}
		onBinary() {}
		onResize() {}
		write() {}
		resize() {}
	}
}));
vi.mock('@xterm/addon-fit', () => ({
	FitAddon: class {
		fit() {}
	}
}));
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }));
vi.mock('@xterm/addon-webgl', () => ({
	WebglAddon: class {
		onContextLoss() {}
	}
}));

import GoalCommit from './components/goal/GoalCommit.svelte';
import FileCodeView from './components/inspector/file/FileCodeView.svelte';
import FileFolderView from './components/inspector/file/FileFolderView.svelte';
import FileStructuredView from './components/inspector/file/FileStructuredView.svelte';
import FileTreeDrawer from './components/inspector/file/FileTreeDrawer.svelte';
import FileInspector from './components/inspector/FileInspector.svelte';
import MachineInspector from './components/inspector/MachineInspector.svelte';
import McpSetupSection from './components/inspector/McpSetupSection.svelte';
import PreviewInspector from './components/inspector/PreviewInspector.svelte';
import ContextMenu from './components/shell/ContextMenu.svelte';
import ScriptsMenu from './components/terminal/ScriptsMenu.svelte';
import TerminalPanel from './components/terminal/TerminalPanel.svelte';
import { changeSize } from './changeSize.svelte';
import { contextMenuStore } from './contextMenu.svelte';
import { terminalPanel } from './terminalPanel.svelte';

function makeMachine(over: Partial<Machine> = {}): Machine {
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
		active_threads: 0,
		...over
	};
}

function makeGovernance(): MachineGovernance {
	return {
		machine: 'kanali',
		pending_approvals: [],
		connectors: [
			{
				id: 'grant-1',
				connector: 'github',
				kind: 'github',
				scope: 'repo:read:acme/app',
				available_scopes: [{ name: 'repo:read:acme/app', description: 'Read repository' }],
				status: 'live',
				health: 'ok',
				standing: false,
				expires_at: '2026-12-16T10:00:00Z'
			}
		],
		mcp_servers: [],
		webhooks: [],
		triggers: [
			{
				id: 'trig-1',
				name: 'Morning triage',
				kind: 'schedule',
				spec: 'daily 08:00 UTC',
				agent: 'claude',
				prompt: 'Review open issues',
				enabled: true
			}
		],
		trigger_runs: [],
		snapshots: [
			{
				id: 'snap-1',
				label: 'before-upgrade',
				kind: 'manual',
				size_mb: 512,
				created_at: '2026-12-16T05:00:00Z'
			}
		]
	};
}

const mockStore = $state({
	nowMs: Date.parse('2026-12-16T06:00:00Z'),
	threads: [] as unknown[],
	machines: [] as Machine[],
	activeThreadId: 'th-1' as string | null,
	activeMachineSlug: 'kanali',
	activeMachine: undefined as Machine | undefined,
	activeWorktreePath: '/home/dev/kanali' as string | undefined,
	draftNewThread: false,
	goalListOpen: false,
	restartingMachine: false,
	machineInspectorTab: 'overview' as 'overview' | 'access' | 'automations' | 'snapshots',
	governance: undefined as MachineGovernance | undefined,
	agents: [] as unknown[],
	ports: [] as unknown[],
	previewTarget: { kind: 'none' } as { kind: string; port?: number; path?: string },
	previewPortUserPicked: false,
	mobileTab: 'chat',
	terminals: [] as TerminalWindow[],
	activeTerminalId: null as string | null,
	sseStatus: 'open',
	health: undefined as { mode?: string; features?: string[] } | undefined,
	notifyWhenAway: false,
	notifyChannelsConfigured: true,
	waitAtLimitKnown: false,
	waitAtLimit: false,
	wakingTierFor: vi.fn(() => undefined),
	formatRemainingTtl: vi.fn(() => '2h'),
	isRemoteMachineReachable: vi.fn(() => true),
	runLifecycle: vi.fn(async () => {}),
	restartMachine: vi.fn(async () => {}),
	restoreSnapshot: vi.fn(async () => {}),
	deleteSnapshot: vi.fn(async () => {}),
	deleteTrigger: vi.fn(async () => {}),
	toggleTrigger: vi.fn(async () => {}),
	fireTrigger: vi.fn(async () => {}),
	revokeGrant: vi.fn(async () => {}),
	openFileTabs: [] as OpenFileTab[],
	activeFileTab: undefined as OpenFileTab | undefined,
	fsGitRefreshNonce: 0,
	pinFileTab: vi.fn(),
	selectFileTab: vi.fn(),
	closeFileTab: vi.fn(),
	closeFileViewer: vi.fn(),
	updateFileTab: vi.fn(),
	openFile: vi.fn(),
	openPortPreview: vi.fn(),
	openBrowser: vi.fn(),
	refreshPorts: vi.fn(async () => {}),
	injectComposerContext: vi.fn(),
	attachToComposer: vi.fn(),
	quoteFileLinesToComposer: vi.fn(),
	createTerminalWindow: vi.fn(async () => undefined),
	closeTerminalWindow: vi.fn(async () => undefined),
	forgetTerminalWindow: vi.fn(),
	showTerminalWindow: vi.fn(),
	refreshTerminals: vi.fn(async () => undefined)
});
storeRef.current = mockStore as unknown as Record<string, unknown>;

const clipboard = { writeText: vi.fn(async () => {}), readText: vi.fn(async () => 'pasted') };

class Socket extends EventTarget {
	static OPEN = 1;
	readyState = 0;
	binaryType = '';
	send() {}
	close() {}
}

let menu: ReturnType<typeof mount>;
const mounted: (() => void)[] = [];

function show<Props extends Record<string, unknown>>(Comp: Component<Props>, props?: Props): HTMLElement {
	const target = document.createElement('div');
	target.className = 'hk ws-root';
	document.body.appendChild(target);
	const instance = mount(Comp, { target, props: (props ?? {}) as Props });
	flushSync();
	mounted.push(() => {
		void unmount(instance);
		target.remove();
	});
	return target;
}

/** A right-click, through the window listener the shell's menu holds. */
function rightClick(target: Element | null | undefined): MouseEvent {
	if (!target) throw new Error('nothing to right-click');
	const event = new MouseEvent('contextmenu', {
		bubbles: true,
		cancelable: true,
		button: 2,
		clientX: 40,
		clientY: 40
	});
	target.dispatchEvent(event);
	flushSync();
	return event;
}

const row = (id: string) => document.querySelector<HTMLElement>(`[data-testid="ctx-${id}"]`);
const rowIds = () =>
	[...document.querySelectorAll<HTMLElement>('[data-testid="ws-context-menu"] [data-testid^="ctx-"]')].map(
		(el) => el.getAttribute('data-testid')!.slice(4)
	);

function choose(id: string): void {
	const el = row(id);
	if (!el) throw new Error(`no row ctx-${id} in ${rowIds().join(', ')}`);
	el.click();
	flushSync();
}

async function settle(): Promise<void> {
	await Promise.resolve();
	await Promise.resolve();
	flushSync();
}

const dialog = (testid: string) =>
	document.querySelector<HTMLDialogElement>(`dialog[data-testid="${testid}"]`);

function entry(over: Partial<FsEntry> = {}): FsEntry {
	return { name: 'app.ts', path: '/home/dev/kanali/app.ts', kind: 'text', size_bytes: 200, ...over };
}

function fsResponse(over: Partial<FsResponse> = {}): FsResponse {
	return {
		kind: 'dir',
		path: '/home/dev/kanali',
		display_path: '~/kanali',
		name: 'kanali',
		parent_path: '/home/dev',
		breadcrumbs: [],
		size_bytes: 0,
		mtime: '2026-12-16T05:00:00Z',
		etag: 'e1',
		mime: '',
		is_symlink: false,
		...over
	};
}

beforeEach(() => {
	vi.clearAllMocks();
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
	Element.prototype.scrollIntoView = vi.fn();
	vi.stubGlobal(
		'ResizeObserver',
		class {
			observe() {}
			unobserve() {}
			disconnect() {}
		}
	);
	vi.stubGlobal('WebSocket', Socket);
	if (typeof window.matchMedia !== 'function') {
		Object.defineProperty(window, 'matchMedia', {
			writable: true,
			value: (query: string) => ({
				matches: false,
				media: query,
				addEventListener() {},
				removeEventListener() {},
				addListener() {},
				removeListener() {}
			})
		});
	}
	Object.defineProperty(navigator, 'clipboard', { configurable: true, value: clipboard });
	mockStore.activeMachine = makeMachine();
	mockStore.machines = [mockStore.activeMachine];
	mockStore.governance = makeGovernance();
	mockStore.machineInspectorTab = 'overview';
	mockStore.terminals = [];
	mockStore.ports = [];
	mockStore.previewTarget = { kind: 'none' };
	mockStore.openFileTabs = [];
	mockStore.activeFileTab = undefined;
	mockStore.health = undefined;
	mockStore.activeTerminalId = null;
	mockStore.restartingMachine = false;
	terminalPanel.hide();
	terminalPanel.closing = null;
	terminalPanel.menuOpen = false;
	menu = mount(ContextMenu, { target: document.body });
	flushSync();
});

afterEach(async () => {
	contextMenuStore.close();
	changeSize.close();
	for (const cleanup of mounted.splice(0)) cleanup();
	await unmount(menu);
	document.body.innerHTML = '';
	vi.unstubAllGlobals();
});

describe('machine inspector', () => {
	it('header: Freeze runs at once, Restart and Shut down ask first', async () => {
		const view = show(MachineInspector);
		const header = view.querySelector('.mi-overview-stack .mi-state-name');

		expect(rightClick(header).defaultPrevented).toBe(true);
		expect(rowIds()).toEqual([
			'freeze',
			'pause',
			'restart',
			'change-size',
			'copy-ssh',
			'snapshots',
			'automations',
			'shut-down'
		]);
		choose('freeze');
		await settle();
		expect(mockStore.runLifecycle).toHaveBeenCalledWith('kanali', 'freeze', undefined);
		expect(document.querySelector('dialog[open]')).toBeNull();

		rightClick(header);
		choose('shut-down');
		expect(dialog('ws-confirm-shutdown-machine')?.open).toBe(true);
		expect(mockStore.runLifecycle).toHaveBeenCalledTimes(1);
	});

	it('header: Restart opens its dialog and restarts nothing', () => {
		const view = show(MachineInspector);
		rightClick(view.querySelector('.mi-overview-stack .mi-state-name'));
		choose('restart');
		expect(dialog('ws-confirm-restart-machine')?.open).toBe(true);
		expect(mockStore.restartMachine).not.toHaveBeenCalled();
	});

	it('header: the "..." menu closes when the context menu opens', () => {
		const view = show(MachineInspector);
		view.querySelector<HTMLButtonElement>('button[aria-label="Machine actions"]')!.click();
		flushSync();
		expect(view.querySelector('.mi-overflow-menu')).not.toBeNull();
		rightClick(view.querySelector('.mi-overview-stack .mi-state-name'));
		expect(view.querySelector('.mi-overflow-menu')).toBeNull();
		expect(row('shut-down')).not.toBeNull();
	});

	it('header menu, Size row and "..." menu: each opens Change size', () => {
		const view = show(MachineInspector);
		const openedBy = (act: () => void) => {
			changeSize.close();
			act();
			flushSync();
			return changeSize.slug;
		};
		rightClick(view.querySelector('.mi-overview-stack .mi-state-name'));
		expect(openedBy(() => choose('change-size'))).toBe('kanali');

		const sizeRow = view.querySelector<HTMLButtonElement>('button[title="Change size"]');
		expect(openedBy(() => sizeRow?.click())).toBe('kanali');

		view.querySelector<HTMLButtonElement>('button[aria-label="Machine actions"]')!.click();
		flushSync();
		const item = [...view.querySelectorAll<HTMLButtonElement>('.mi-overflow-menu button')].find((b) =>
			b.textContent?.includes('Change size…')
		);
		expect(openedBy(() => item?.click())).toBe('kanali');
		expect(view.querySelector('.mi-overflow-menu')).toBeNull();
	});

	it('repository row: its own menu, inside the header', () => {
		const view = show(MachineInspector);
		rightClick(view.querySelector('.mi-kv-link[title^="Browse"]'));
		expect(rowIds()).toEqual(['browse', 'copy-path']);
		choose('browse');
		expect(mockStore.openFile).toHaveBeenCalledWith('/home/dev/kanali', { pin: true });
	});

	it('snapshot row: Restore and Delete open their dialogs', () => {
		mockStore.machineInspectorTab = 'snapshots';
		const view = show(MachineInspector, { activeTab: 'snapshots' });
		const snap = view.querySelector('.mi-flat-row .mi-row-name');

		rightClick(snap);
		expect(rowIds()).toEqual(['restore', 'delete']);
		choose('restore');
		expect(dialog('ws-confirm-restore-snapshot')?.open).toBe(true);
		expect(mockStore.restoreSnapshot).not.toHaveBeenCalled();
	});

	it('snapshot row: Delete asks first', () => {
		mockStore.machineInspectorTab = 'snapshots';
		const view = show(MachineInspector, { activeTab: 'snapshots' });
		rightClick(view.querySelector('.mi-flat-row .mi-row-name'));
		choose('delete');
		expect(dialog('ws-confirm-delete-snapshot')?.open).toBe(true);
		expect(mockStore.deleteSnapshot).not.toHaveBeenCalled();
	});

	it('schedule row: Enabled toggles at once, Delete asks first', async () => {
		mockStore.machineInspectorTab = 'automations';
		const view = show(MachineInspector, { activeTab: 'automations' });
		const schedule = view.querySelector('.mi-auto-row .mi-row-name');

		rightClick(schedule);
		expect(rowIds()).toEqual(['run-now', 'enabled', 'delete']);
		expect(row('enabled')?.getAttribute('aria-checked')).toBe('true');
		choose('enabled');
		await settle();
		expect(mockStore.toggleTrigger).toHaveBeenCalledWith('kanali', 'trig-1', false);

		rightClick(schedule);
		choose('delete');
		expect(dialog('ws-confirm-delete-schedule')?.open).toBe(true);
		expect(mockStore.deleteTrigger).not.toHaveBeenCalled();
	});

	it('connector row: Revoke asks first', () => {
		mockStore.machineInspectorTab = 'access';
		const view = show(MachineInspector, { activeTab: 'access' });
		const connector = [...view.querySelectorAll('.mi-flat-row .mi-row-name')].find(
			(el) => el.textContent?.trim() === 'github'
		);
		rightClick(connector);
		expect(rowIds()).toEqual(['open-connectors', 'revoke']);
		choose('revoke');
		expect(dialog('ws-confirm-revoke-grant')?.open).toBe(true);
		expect(mockStore.revokeGrant).not.toHaveBeenCalled();
	});
});

describe('MCP servers', () => {
	const servers = (): MCPListResponse => ({
		machine: 'kanali',
		agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi'],
		available_secrets: [],
		servers: [
			{
				name: 'linear',
				source: 'user',
				transport: 'http',
				url: 'https://mcp.linear.app/mcp',
				status: 'ready',
				enabled: true,
				managed: false,
				editable: true,
				agents: ['claude']
			}
		]
	});

	it('editable row: Remove opens the dialog and removes nothing', async () => {
		apiMocks.getMachineMCPs.mockResolvedValue(servers());
		const view = show(McpSetupSection, { machineSlug: 'kanali', isAwake: true, refreshKey: 0 });
		await settle();

		rightClick(view.querySelector('.mcp-row .mcp-name'));
		expect(rowIds()).toEqual(['enabled', 'edit', 'remove']);
		choose('remove');
		expect(dialog('ws-confirm-remove-mcp')?.open).toBe(true);
		expect(apiMocks.deleteMachineMCP).not.toHaveBeenCalled();
	});
});

describe('terminal', () => {
	function win(id: string, over: Partial<TerminalWindow> = {}): TerminalWindow {
		return { id, name: 'shell', cwd: '~/kanali', command: 'bash', active: false, ...over };
	}

	async function open(windows: TerminalWindow[]): Promise<HTMLElement> {
		apiMocks.getScripts.mockResolvedValue({ scripts: [], detected: [] });
		await terminalPanel.loadScripts('kanali');
		mockStore.terminals = windows;
		mockStore.activeTerminalId = windows[0].id;
		terminalPanel.show();
		const view = show(TerminalPanel, { mobile: false });
		await vi.waitFor(() => expect(xterm.last).not.toBeNull());
		flushSync();
		return view;
	}

	beforeEach(() => {
		xterm.last = null;
	});

	it('tab: Close on a tab where a program runs asks first', async () => {
		const view = await open([win('@1', { running: true, command: 'node' }), win('@2')]);
		rightClick(view.querySelector('.tp-tab[data-window="@1"] .tp-name'));
		expect(rowIds()).toEqual(['copy-path', 'new-terminal', 'close']);
		choose('close');
		await vi.waitFor(() => expect(terminalPanel.closing?.id).toBe('@1'));
		flushSync();
		expect(dialog('terminal-close-dialog')?.open).toBe(true);
		expect(mockStore.closeTerminalWindow).not.toHaveBeenCalled();
	});

	it('panel head: its own rows, outside a tab', async () => {
		const view = await open([win('@1')]);
		// The panel reads the checkout's scripts a moment after it opens.
		await vi.waitFor(() => expect(terminalPanel.scriptsSupported).toBe(true));
		flushSync();
		rightClick(view.querySelector('.tp-actions'));
		expect(rowIds()).toEqual(['new-terminal', 'scripts', 'toggle-fill', 'hide']);
		choose('toggle-fill');
		expect(terminalPanel.maximized).toBe(true);
	});

	it('canvas: the rows act on the xterm and on the panel', async () => {
		const view = await open([win('@1', { running: true, command: 'node' })]);
		const canvas = view.querySelector('.ws-xterm-host');

		expect(rightClick(canvas).defaultPrevented).toBe(true);
		expect(rowIds()).toEqual([
			'copy',
			'paste',
			'select-all',
			'clear',
			'new-terminal',
			'toggle-fill',
			'hide',
			'close'
		]);
		expect(row('copy')?.getAttribute('aria-disabled')).toBe('true');
		choose('select-all');
		expect(xterm.last!.selectAll).toHaveBeenCalledOnce();

		rightClick(canvas);
		choose('paste');
		await vi.waitFor(() => expect(xterm.last!.paste).toHaveBeenCalledWith('pasted'));

		rightClick(canvas);
		choose('close');
		await vi.waitFor(() => expect(terminalPanel.closing?.id).toBe('@1'));
		expect(mockStore.closeTerminalWindow).not.toHaveBeenCalled();
	});

	it('canvas: a program that has the mouse keeps the right-click', async () => {
		const view = await open([win('@1')]);
		xterm.last!.modes.mouseTrackingMode = 'any';
		const event = rightClick(view.querySelector('.ws-xterm-host'));
		expect(event.defaultPrevented).toBe(false);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('scripts list: a press on a row menu does not close the list', async () => {
		apiMocks.getScripts.mockResolvedValue({
			scripts: [{ id: 'sc-1', name: 'dev', command: 'npm run dev' }],
			detected: []
		});
		await terminalPanel.loadScripts('kanali');
		terminalPanel.show();
		terminalPanel.menuOpen = true;
		const view = show(ScriptsMenu, { mobile: false });

		rightClick(view.querySelector('.sm-row .sm-name'));
		expect(rowIds()).toEqual(['run', 'edit', 'copy-command']);
		row('copy-command')!.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		flushSync();
		expect(terminalPanel.menuOpen).toBe(true);
		choose('copy-command');
		expect(clipboard.writeText).toHaveBeenCalledWith('npm run dev');
		expect(terminalPanel.menuOpen).toBe(true);

		document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		flushSync();
		expect(terminalPanel.menuOpen).toBe(false);
	});
});

describe('preview', () => {
	const port = (n: number, over: Record<string, unknown> = {}) => ({
		port: n,
		host: '127.0.0.1',
		pid: n,
		process: 'node',
		http_ok: true,
		can_stop: true,
		...over
	});

	async function open(): Promise<HTMLElement> {
		mockStore.health = { mode: 'hosted', features: ['stop_port'] };
		mockStore.ports = [port(5173), port(4321, { can_stop: false })];
		mockStore.previewTarget = { kind: 'port', port: 5173 };
		const view = show(PreviewInspector);
		await vi.waitFor(() => expect(view.querySelector('.ws-frame-outer')).not.toBeNull());
		flushSync();
		return view;
	}

	it('pane head: Stop server runs the pane\'s own stop', async () => {
		const view = await open();
		rightClick(view.querySelector('.ws-ih-right'));
		expect(rowIds()).toEqual([
			'reload',
			'open-new-tab',
			'ask-screenshot',
			'viewport',
			'open-browser',
			'stop-server'
		]);
		choose('stop-server');
		await settle();
		expect(apiMocks.stopPort).toHaveBeenCalledWith('kanali', 5173);

		rightClick(view.querySelector('.ws-frame-outer'));
		choose('open-browser');
		expect(mockStore.openBrowser).toHaveBeenCalledOnce();
	});

	it('port picker: a row has its menu, and a press on that menu keeps the picker open', async () => {
		const view = await open();
		view.querySelector<HTMLButtonElement>('.ws-port-trigger')!.click();
		flushSync();
		const rows = [...view.querySelectorAll('.ws-port-row')];
		expect(rows).toHaveLength(2);

		rightClick(rows[0].querySelector('.ws-port-opt'));
		expect(rowIds()).toEqual(['open', 'stop-server']);
		row('stop-server')!.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		flushSync();
		expect(view.querySelector('.ws-port-pop')).not.toBeNull();
		choose('stop-server');
		await settle();
		expect(apiMocks.stopPort).toHaveBeenCalledWith('kanali', 5173);
		expect(view.querySelector('.ws-port-pop')).not.toBeNull();

		// A port that cannot be stopped has Open alone: the browser's menu, not the pane's.
		const plain = rightClick(view.querySelectorAll('.ws-port-row')[1]?.querySelector('.ws-port-opt'));
		expect(plain.defaultPrevented).toBe(false);
		expect(view.querySelector('.ws-port-pop')).not.toBeNull();

		document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		flushSync();
		expect(view.querySelector('.ws-port-pop')).toBeNull();
	});
});

describe('file viewer', () => {
	const entries = [
		entry({ name: 'src', path: '/home/dev/kanali/src', kind: 'dir' }),
		entry(),
		entry({ name: '.env', path: '/home/dev/kanali/.env', blocked: true })
	];

	function folder(): { view: HTMLElement; props: Record<string, ReturnType<typeof vi.fn>> } {
		const props = {
			onToggleHidden: vi.fn(),
			onOpenEntry: vi.fn(),
			onNavigateParent: vi.fn(),
			onRefresh: vi.fn()
		};
		const view = show(FileFolderView, {
			machine: 'kanali',
			data: fsResponse({ entries, total_entries: entries.length }),
			worktree: '/home/dev/kanali-wt',
			...props
		});
		return { view, props };
	}

	const named = (view: HTMLElement, selector: string, name: string) =>
		[...view.querySelectorAll(selector)].find((el) => el.textContent?.trim().startsWith(name));

	it('tabs and breadcrumbs: Close others spares the tab, the last crumb has no menu', async () => {
		const tab = (id: string, over: Partial<OpenFileTab> = {}): OpenFileTab => ({
			id,
			machine: 'kanali',
			path: `/home/dev/kanali/${id}.ts`,
			name: `${id}.ts`,
			isPreview: false,
			nonce: 0,
			...over
		});
		mockStore.openFileTabs = [tab('a', { isPreview: true }), tab('b'), tab('c')];
		mockStore.activeFileTab = mockStore.openFileTabs[0];
		apiMocks.getMachineFS.mockResolvedValue(
			fsResponse({
				kind: 'text',
				path: '/home/dev/kanali/a.ts',
				name: 'a.ts',
				content: 'const a = 1;\n',
				breadcrumbs: [
					{ name: '~', path: '/home/dev' },
					{ name: 'kanali', path: '/home/dev/kanali' },
					{ name: 'a.ts', path: '/home/dev/kanali/a.ts' }
				]
			})
		);
		const view = show(FileInspector);
		await vi.waitFor(() => expect(view.querySelector('.fi-crumb-cur')).not.toBeNull());
		flushSync();
		const tabs = view.querySelectorAll('.fi-tab');

		rightClick(tabs[0].querySelector('.fi-tab-name'));
		expect(rowIds()).toEqual([
			'keep-open',
			'copy-path',
			'show-in-tree',
			'close',
			'close-others',
			'close-all'
		]);
		choose('keep-open');
		expect(mockStore.pinFileTab).toHaveBeenCalledWith('a');

		rightClick(tabs[1].querySelector('.fi-tab-name'));
		expect(row('keep-open')).toBeNull();
		choose('close-others');
		expect(mockStore.closeFileTab.mock.calls.map((call) => call[0])).toEqual(['a', 'c']);

		rightClick(tabs[1].querySelector('.fi-tab-name'));
		choose('show-in-tree');
		expect(mockStore.selectFileTab).toHaveBeenCalledWith('b');
		expect(view.querySelector('.ftd-root')).not.toBeNull();

		rightClick(named(view, '.fi-crumb-btn', 'kanali'));
		expect(rowIds()).toEqual(['open', 'copy-path']);
		choose('open');
		expect(mockStore.updateFileTab).toHaveBeenCalledWith(
			'a',
			expect.objectContaining({ path: '/home/dev/kanali' })
		);

		expect(rightClick(view.querySelector('.fi-crumb-cur')).defaultPrevented).toBe(false);
	});

	it('markdown preview: View code and Copy file come from the viewer', async () => {
		const readme: OpenFileTab = {
			id: 'readme',
			machine: 'kanali',
			path: '/home/dev/kanali/README.md',
			name: 'README.md',
			isPreview: false,
			nonce: 0
		};
		mockStore.openFileTabs = [readme];
		mockStore.activeFileTab = readme;
		apiMocks.getMachineFS.mockResolvedValue(
			fsResponse({
				kind: 'markdown',
				path: readme.path,
				name: readme.name,
				content: '# Notes\n\nA plain paragraph.\n'
			})
		);
		const view = show(FileInspector);
		await vi.waitFor(() => expect(view.querySelector('.fmv-article p')).not.toBeNull());

		rightClick(view.querySelector('.fmv-article p'));
		expect(rowIds()).toEqual(['view-code', 'copy-file']);
		choose('view-code');
		expect(mockStore.updateFileTab).toHaveBeenCalledWith('readme', { viewMode: 'code' });

		rightClick(view.querySelector('.fmv-article p'));
		choose('copy-file');
		expect(clipboard.writeText).toHaveBeenCalledWith('# Notes\n\nA plain paragraph.\n');
	});

	it('folder row: Keep open and Download carry the checkout', async () => {
		const { view, props } = folder();
		const fileRow = named(view, 'button.ffv-row .ffv-name', 'app.ts');

		rightClick(fileRow);
		expect(rowIds()).toEqual(['open', 'keep-open', 'copy-path', 'download']);
		choose('keep-open');
		expect(mockStore.openFile).toHaveBeenCalledWith('/home/dev/kanali/app.ts', {
			pin: true,
			worktree: '/home/dev/kanali-wt'
		});

		rightClick(fileRow);
		choose('download');
		await settle();
		expect(apiMocks.downloadFsFile).toHaveBeenCalledWith(
			'kanali',
			'/home/dev/kanali/app.ts',
			'app.ts',
			'/home/dev/kanali-wt'
		);

		rightClick(named(view, 'button.ffv-row .ffv-name', 'src'));
		expect(rowIds()).toEqual(['open', 'copy-path']);
		choose('open');
		expect(props.onOpenEntry).toHaveBeenCalledWith(entries[0]);
	});

	it('folder: blank space and the table head, and a protected row keeps the browser menu', () => {
		const { view, props } = folder();

		rightClick(view.querySelector('.ffv-thead'));
		expect(rowIds()).toEqual(['open-parent', 'refresh', 'copy-path', 'show-hidden', 'sort-by']);
		choose('refresh');
		expect(props.onRefresh).toHaveBeenCalledOnce();

		rightClick(view.querySelector('.ffv-thead'));
		choose('open-parent');
		expect(props.onNavigateParent).toHaveBeenCalledWith('/home/dev');

		// The folder's menu must not answer for the row it contains.
		const blocked = rightClick(view.querySelector('.ffv-row.is-blocked .ffv-name'));
		expect(blocked.defaultPrevented).toBe(false);
		expect(contextMenuStore.isOpen).toBe(false);
	});

	it('file tree: a folder expands and opens, a protected row keeps the browser menu', async () => {
		apiMocks.getMachineFS.mockResolvedValue(fsResponse({ entries }));
		const onSelectFile = vi.fn();
		const onOpenFolder = vi.fn();
		const view = show(FileTreeDrawer, {
			machine: 'kanali',
			rootPath: '/home/dev/kanali',
			onSelectFile,
			onOpenFolder
		});
		await vi.waitFor(() => expect(view.querySelector('button.ftd-row')).not.toBeNull());

		rightClick(named(view, 'button.ftd-row .ftd-name', 'src'));
		expect(rowIds()).toEqual(['toggle', 'open-folder', 'copy-path']);
		choose('open-folder');
		expect(onOpenFolder).toHaveBeenCalledWith(entries[0]);

		rightClick(named(view, 'button.ftd-row .ftd-name', 'app.ts'));
		expect(rowIds()).toEqual(['open', 'copy-path', 'download']);
		choose('open');
		expect(onSelectFile).toHaveBeenCalledWith(entries[1]);

		const blocked = rightClick(view.querySelector('.ftd-row.is-blocked .ftd-name'));
		expect(blocked.defaultPrevented).toBe(false);

		// Blank drawer space has no menu.
		expect(rightClick(view.querySelector('.ftd-body')).defaultPrevented).toBe(false);
	});

	it('code: the line under the pointer is the one quoted', () => {
		const onToggleWordWrap = vi.fn();
		const view = show(FileCodeView, {
			machine: 'kanali',
			data: fsResponse({
				kind: 'text',
				path: '/home/dev/kanali/app.ts',
				display_path: '~/kanali/app.ts',
				name: 'app.ts',
				size_bytes: 40,
				content: 'const a = 1;\nconst b = 2;\nconst c = 3;\n'
			}),
			onToggleWordWrap,
			onDownload: vi.fn()
		});

		rightClick(view.querySelector('[data-ln="2"] .fcv-line'));
		expect(rowIds()).toEqual(['quote', 'copy-reference', 'wrap', 'download']);
		choose('quote');
		expect(mockStore.quoteFileLinesToComposer).toHaveBeenCalledWith('~/kanali/app.ts', 2, undefined);

		rightClick(view.querySelector('[data-ln="3"] .fcv-line'));
		choose('wrap');
		expect(onToggleWordWrap).toHaveBeenCalledOnce();
	});

	it('CSV: the cell under the pointer, and no menu on the row number', () => {
		const view = show(FileStructuredView, {
			machine: 'kanali',
			variant: 'table',
			delimiter: ',',
			data: fsResponse({
				kind: 'text',
				path: '/home/dev/kanali/people.csv',
				name: 'people.csv',
				content: 'name,age\nAda,36\nGrace,45\n'
			})
		});
		const cells = view.querySelectorAll('tbody tr:nth-child(2) td');

		rightClick(cells[1]);
		expect(rowIds()).toEqual(['copy-cell', 'copy-row']);
		choose('copy-cell');
		expect(clipboard.writeText).toHaveBeenCalledWith('Grace');

		rightClick(cells[2]);
		choose('copy-row');
		expect(clipboard.writeText).toHaveBeenCalledWith('Grace\t45');

		expect(rightClick(cells[0]).defaultPrevented).toBe(false);
	});

	it('JSON: a node copies its value and collapses', () => {
		const view = show(FileStructuredView, {
			machine: 'kanali',
			variant: 'json-tree',
			data: fsResponse({
				kind: 'text',
				path: '/home/dev/kanali/package.json',
				name: 'package.json',
				content: '{"name":"kanali","scripts":{"dev":"vite"}}'
			})
		});
		const scripts = [...view.querySelectorAll('.fsv-jn-key')].find(
			(el) => el.textContent?.trim() === 'scripts'
		);

		rightClick(scripts);
		expect(rowIds()).toEqual(['copy-path', 'copy-value', 'toggle', 'expand-all', 'collapse-all']);
		choose('copy-value');
		expect(clipboard.writeText).toHaveBeenCalledWith(JSON.stringify({ dev: 'vite' }, null, 2));

		rightClick(scripts);
		choose('toggle');
		expect(
			[...view.querySelectorAll('.fsv-jn-key')].some((el) => el.textContent?.trim() === 'dev')
		).toBe(false);
	});
});

describe('commit pane', () => {
	const patch = [
		'diff --git a/src/app.ts b/src/app.ts',
		'--- a/src/app.ts',
		'+++ b/src/app.ts',
		'@@ -1,2 +1,2 @@',
		'-const a = 1;',
		'+const a = 2;',
		' const b = 3;',
		'diff --git a/README.md b/README.md',
		'--- a/README.md',
		'+++ b/README.md',
		'@@ -1 +1 @@',
		'-old',
		'+new'
	].join('\n');

	it('file card head and diff lines each have their menu, the hash has none', async () => {
		const view = show(GoalCommit, {
			sha: 'abc1234def',
			nowMs: mockStore.nowMs,
			load: async () => ({
				sha: 'abc1234def',
				subject: 'Fix the count',
				files: [
					{ path: 'src/app.ts', additions: 1, deletions: 1 },
					{ path: 'README.md', additions: 1, deletions: 1 }
				],
				additions: 2,
				deletions: 2,
				patch
			})
		});
		await vi.waitFor(() => expect(view.querySelector('.gc-card-head')).not.toBeNull());
		flushSync();

		rightClick(view.querySelector('.gc-card-head .gc-card-filename'));
		expect(rowIds()).toEqual(['copy-path', 'toggle', 'toggle-all']);
		choose('toggle');
		expect(view.querySelector('.gc-card-head')?.getAttribute('aria-expanded')).toBe('false');

		rightClick(view.querySelector('.gc-card-body .gc-code'));
		expect(rowIds()).toEqual(['wrap', 'layout']);
		expect(row('wrap')?.getAttribute('aria-checked')).toBe('true');
		choose('wrap');
		expect(view.querySelector('.gc-card-body')?.classList.contains('is-wrap')).toBe(false);

		expect(rightClick(view.querySelector('.gc-sha')).defaultPrevented).toBe(false);
	});
});
