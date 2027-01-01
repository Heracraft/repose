import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type {
	Machine,
	MachineGovernance,
	MCPListResponse,
	TriggerDef
} from '$lib/workspace/types';
import * as workspaceApi from '$lib/workspace/api';
import {
	hostedDashboardUrl,
	registerWorkspaceHost,
	resetWorkspaceHost,
	webHost,
	type WorkspaceHost
} from '$lib/workspace/host';

if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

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

const storeRef = vi.hoisted(() => ({
	current: null as Record<string, unknown> | null
}));

vi.mock('$lib/workspace/store.svelte', () => ({
	workspaceStore: new Proxy(
		{},
		{
			get(_target, prop) {
				return storeRef.current?.[prop as string];
			},
			set(_target, prop, value) {
				if (storeRef.current) {
					storeRef.current[prop as string] = value;
				}
				return true;
			}
		}
	)
}));

// MachineInspector asks workspaceMode for the project behind a machine (the
// link to its secrets); the mode module reads the public env.
vi.mock('$env/dynamic/public', () => ({ env: {} }));

vi.mock('$app/paths', () => ({
	resolve: (path: string) => path
}));

vi.mock('svelte-sonner', () => {
	const toastFn = Object.assign(vi.fn(), {
		success: vi.fn(),
		error: vi.fn(),
		message: vi.fn()
	});
	return { toast: toastFn };
});

vi.mock('$lib/workspace/api', () => ({
	getMachineMCPs: vi.fn(),
	upsertMachineMCP: vi.fn(),
	deleteMachineMCP: vi.fn()
}));

import MachineInspector from './MachineInspector.svelte';
import MachinePortsSection, { buildForwardExceptions } from './MachinePortsSection.svelte';
import MachineChromeBridgeSection, {
	normalizeAllowedHost,
	type ChromeBridgeSnapshotLike
} from './MachineChromeBridgeSection.svelte';
import McpSetupSection from './McpSetupSection.svelte';

async function settle(): Promise<void> {
	await Promise.resolve();
	await Promise.resolve();
	flushSync();
}

function mountComp<Props extends Record<string, unknown>>(
	Comp: Component<Props>,
	props: Props
) {
	const target = document.createElement('div');
	target.className = 'hk ws-root';
	document.body.appendChild(target);
	const instance = mount(Comp, { target, props });
	flushSync();
	return {
		target,
		cleanup() {
			unmount(instance);
			target.remove();
		}
	};
}

describe('MachinePortsSection (forwards Preview cannot show)', () => {
	afterEach(() => {
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	it('keeps only remapped and non-web forwards, and drops internal and unnamed ones', () => {
		const rows = buildForwardExceptions(
			[
				{ port: 4180, title: 'Vite dev', framework: 'vite', process: 'node' },
				{ port: 5432, process: 'postgres' },
				{ port: 8080, title: 'API', process: 'node' }
			],
			[
				// A web port on its own number is in Preview, not here.
				{ remotePort: 4180, localPort: 4180, label: 'node' },
				{ remotePort: 5432, localPort: 5432, label: 'postgres' },
				{ remotePort: 8080, localPort: 8081 },
				{ remotePort: 8080, localPort: 9090, label: 'dup' },
				{ remotePort: 49123, localPort: 49124 },
				{ remotePort: 9228, localPort: 19228, label: 'repose-proxy' },
				{ remotePort: 9227, localPort: 19227, label: 'webhook' }
			]
		);

		expect(rows).toEqual([
			{ remotePort: 5432, localPort: 5432, label: 'postgres' },
			{ remotePort: 8080, localPort: 8081, label: 'API' }
		]);
	});

	it('copies the laptop address of a row and toggles auto-forward', () => {
		const writeText = vi.fn(async () => {});
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		const onToggleAutoForward = vi.fn();
		const { target, cleanup } = mountComp(MachinePortsSection, {
			listeningPorts: [
				{ port: 4180, title: 'Web app', process: 'node' },
				{ port: 5432, process: 'postgres' }
			],
			tunnels: {
				autoForwardEnabled: true,
				forwards: [
					{ remotePort: 4180, localPort: 4180, label: 'node' },
					{ remotePort: 5432, localPort: 5433, label: 'postgres' }
				],
				reverses: []
			},
			isAwake: true,
			onToggleAutoForward
		});

		try {
			const rows = target.querySelectorAll('.mp-row');
			expect(rows.length).toBe(1);
			rows[0].querySelector<HTMLButtonElement>('button')!.click();
			expect(writeText).toHaveBeenCalledWith('localhost:5433');

			const autoSwitch = target.querySelector<HTMLButtonElement>('button[role="switch"]');
			expect(autoSwitch!.getAttribute('aria-checked')).toBe('true');
			autoSwitch!.click();
			expect(onToggleAutoForward).toHaveBeenCalledTimes(1);
		} finally {
			cleanup();
		}
	});

	it('lists lent ports and calls onRemoveReverse', () => {
		const onRemoveReverse = vi.fn();
		const { target, cleanup } = mountComp(MachinePortsSection, {
			listeningPorts: [],
			tunnels: {
				autoForwardEnabled: true,
				forwards: [],
				reverses: [{ localPort: 5037, remotePort: 5037 }]
			},
			isAwake: true,
			onToggleAutoForward: vi.fn(),
			onRemoveReverse
		});

		try {
			const rows = target.querySelectorAll('.mp-reverses .mp-row');
			expect(rows.length).toBe(1);
			rows[0].querySelector<HTMLButtonElement>('button')!.click();
			expect(onRemoveReverse).toHaveBeenCalledWith(5037);
		} finally {
			cleanup();
		}
	});

	it('renders nothing without tunnel data, as in the browser', () => {
		const { target, cleanup } = mountComp(MachinePortsSection, {
			listeningPorts: [{ port: 4180, title: 'Web app', process: 'node' }],
			isAwake: true
		});
		try {
			expect(target.querySelector('section')).toBeNull();
		} finally {
			cleanup();
		}
	});
});

describe('MachineChromeBridgeSection (single-row Fable Chrome bridge)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
	});

	afterEach(() => {
		document.body.innerHTML = '';
	});

	it('normalizes allowed host patterns cleanly', () => {
		expect(normalizeAllowedHost('  https://GitHub.com/owner/repo  ')).toBe('github.com');
		expect(normalizeAllowedHost('*.vercel.app')).toBe('*.vercel.app');
		expect(normalizeAllowedHost('http://localhost:3000/test')).toBe('localhost');
		expect(normalizeAllowedHost('   ')).toBe('');
	});

	it('hides Allowed sites when OFF with empty allowlist, flips optimistically on click, and cancels while connecting', async () => {
		let resolveStart!: () => void;
		const onStart = vi.fn(
			() =>
				new Promise<void>((res) => {
					resolveStart = res;
				})
		);
		const onStop = vi.fn(async () => {});

		const props = $state<{
			slug: string;
			bridge: ChromeBridgeSnapshotLike;
			onStart: (slug: string, allow: string[]) => Promise<void>;
			onStop: (slug: string) => Promise<void>;
		}>({
			slug: 'kanali',
			bridge: { active: false, state: 'inactive', allow: [] },
			onStart,
			onStop
		});

		const { target, cleanup } = mountComp(MachineChromeBridgeSection, props);
		try {
			const sw = target.querySelector<HTMLButtonElement>(
				'button[role="switch"][aria-label="Chrome bridge"]'
			);
			expect(sw).not.toBeNull();
			expect(sw!.getAttribute('aria-checked')).toBe('false');
			// Allowed sites MUST be hidden when OFF and allowlist is empty
			expect(target.textContent).not.toContain('Allowed sites');

			// Click OFF -> immediately flips ON optimistically with Connecting… and reveals Allowed sites
			sw!.click();
			flushSync();
			expect(sw!.getAttribute('aria-checked')).toBe('true');
			expect(target.textContent).toContain('Connecting…');
			expect(target.textContent).toContain('Allowed sites');
			expect(target.textContent).toContain('All sites');
			expect(onStart).toHaveBeenCalledWith('kanali', []);

			// Clicking again while still connecting cancels via onStop
			sw!.click();
			flushSync();
			expect(sw!.getAttribute('aria-checked')).toBe('false');
			expect(onStop).toHaveBeenCalledWith('kanali');
			resolveStart();
			await settle();
		} finally {
			cleanup();
		}
	});

	it('displays waiting_chrome_approval, Connected site count, and manages Allowed sites via startBridge', async () => {
		const onStart = vi.fn(async (_slug: string, nextAllow: string[]) => {
			props.bridge = { active: true, state: 'active', allow: nextAllow };
		});
		const onStop = vi.fn(async () => {
			props.bridge = { active: false, state: 'inactive', allow: props.bridge.allow };
		});

		const props = $state<{
			slug: string;
			bridge: ChromeBridgeSnapshotLike;
			onStart: (slug: string, allow: string[]) => Promise<void>;
			onStop: (slug: string) => Promise<void>;
		}>({
			slug: 'kanali',
			bridge: { active: false, state: 'waiting_chrome_approval', allow: [] },
			onStart,
			onStop
		});

		const { target, cleanup } = mountComp(MachineChromeBridgeSection, props);
		try {
			const sw = target.querySelector<HTMLButtonElement>(
				'button[role="switch"][aria-label="Chrome bridge"]'
			)!;
			expect(sw.getAttribute('aria-checked')).toBe('true');
			expect(target.textContent).toContain('Approve in Chrome…');

			// Transition to active: status subline stays plain "Connected" while Allowed sites shows count
			props.bridge = { active: true, state: 'active', allow: ['github.com'] };
			flushSync();
			expect(target.querySelector('.cb-sub')?.textContent?.trim()).toBe('Connected');
			expect(target.querySelector('.cb-disc-meta')?.textContent?.trim()).toBe('1 site');

			// Open Allowed sites disclosure
			const discBtn = target.querySelector<HTMLButtonElement>('.cb-disc-btn')!;
			expect(discBtn.getAttribute('aria-expanded')).toBe('false');
			discBtn.click();
			flushSync();
			expect(discBtn.getAttribute('aria-expanded')).toBe('true');
			expect(target.textContent).toContain('github.com');

			// Add a new host
			const input = target.querySelector<HTMLInputElement>('input[aria-label="Allowed site host"]')!;
			input.value = '*.vercel.app';
			input.dispatchEvent(new Event('input', { bubbles: true }));
			flushSync();
			target.querySelector<HTMLFormElement>('.cb-add-form')!.dispatchEvent(
				new Event('submit', { bubbles: true, cancelable: true })
			);
			await settle();

			expect(onStart).toHaveBeenCalledWith('kanali', ['github.com', '*.vercel.app']);
			expect(target.querySelector('.cb-sub')?.textContent?.trim()).toBe('Connected');
			expect(target.querySelector('.cb-disc-meta')?.textContent?.trim()).toBe('2 sites');

			// Remove github.com
			const removeBtn = target.querySelector<HTMLButtonElement>(
				'button[aria-label="Remove github.com"]'
			)!;
			removeBtn.click();
			await settle();
			expect(onStart).toHaveBeenCalledWith('kanali', ['*.vercel.app']);
		} finally {
			cleanup();
		}
	});
});

describe('McpSetupSection (Fable decluttered rows)', () => {
	afterEach(() => {
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	it('collapses 6 per-agent badges into one quiet summary and combines source + transport middot metadata', async () => {
		const resp: MCPListResponse = {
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
					agents: ['claude', 'codex', 'gemini', 'agy']
				},
				{
					name: 'github',
					source: 'connector',
					transport: 'connector',
					status: 'ready',
					enabled: true,
					managed: true,
					editable: false,
					agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi']
				}
			]
		};
		vi.mocked(workspaceApi.getMachineMCPs).mockResolvedValue(resp);

		const { target, cleanup } = mountComp(McpSetupSection, {
			machineSlug: 'kanali',
			isAwake: true,
			refreshKey: 0
		});
		try {
			await settle();
			// Zero per-agent pill soup
			expect(target.querySelectorAll('.mcp-agent-badge').length).toBe(0);
			expect(target.querySelectorAll('.mcp-tag').length).toBe(0);
			// Quiet combined middot metadata
			expect(target.textContent).toContain('User · HTTP');
			expect(target.textContent).toContain('4/6 agents');
			const agentSummary = target.querySelector<HTMLElement>('.mcp-agent-summary');
			expect(agentSummary?.getAttribute('title')).toContain('Claude');

			// Managed disclosure uses Fable chevron-right and shows 6 agents when expanded
			const disc = target.querySelector<HTMLButtonElement>('.mcp-disclosure')!;
			disc.click();
			flushSync();
			expect(target.textContent).toContain('6 agents');
			expect(target.querySelectorAll('.mcp-agent-badge').length).toBe(0);
		} finally {
			cleanup();
		}
	});
});

describe('MachineInspector host extension refresh effect', () => {
	afterEach(() => {
		resetWorkspaceHost();
		storeRef.current = null;
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	it('calls overviewExt.refresh only once per slug even when refresh notifies host subscribers', async () => {
		const now = '2026-12-18T00:00:00Z';
		const makeMachine = (slug: string): Machine => ({
			slug,
			name: slug,
			state: 'running',
			size: 'xl',
			memory_mb: 16384,
			memory_used_mb: 2048,
			disk_gb: 120,
			disk_used_gb: 30,
			default_repo: `/home/dev/${slug}`,
			host_name: 'hosted',
			is_local: false,
			keep_awake: false,
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0
		});

		const kanali = makeMachine('kanali');
		const izma = makeMachine('izma');

		const mockStore = $state({
			nowMs: Date.parse(now),
			machines: [kanali, izma] as Machine[],
			threads: [],
			allPendingApprovals: [],
			activeMachineSlug: 'kanali' as string | undefined,
			activeMachine: kanali as Machine | undefined,
			machineInspectorTab: 'overview' as 'overview' | 'access' | 'automations' | 'snapshots',
			mobileTab: 'project' as 'inbox' | 'chat' | 'preview' | 'project',
			restartingMachine: false,
			ports: [],
			agents: [],
			governance: {
				machine: 'kanali',
				notify_when_away: false,
				notify_channels_configured: true,
				connectors: [],
				pending_approvals: [],
				mcp_servers: [],
				webhooks: [],
				triggers: [],
				trigger_runs: [],
				snapshots: []
			} as MachineGovernance,
			notifyWhenAway: false,
			notifyChannelsConfigured: true,
			wakingTierFor: vi.fn(() => undefined),
			openPortPreview: vi.fn(),
			selectThread: vi.fn(async () => {}),
			runLifecycle: vi.fn(async () => {}),
			restartMachine: vi.fn(async () => {}),
			decideApproval: vi.fn(async () => {}),
			revokeGrant: vi.fn(async () => {}),
			setNotifyWhenAway: vi.fn(async () => {}),
			createTrigger: vi.fn(async () => {}),
			runTrigger: vi.fn(async () => {}),
			toggleTrigger: vi.fn(async () => {}),
			deleteTrigger: vi.fn(async () => {}),
			createSnapshot: vi.fn(async () => {}),
			restoreSnapshot: vi.fn(async () => {}),
			deleteSnapshot: vi.fn(async () => {}),
			refreshGovernance: vi.fn(async () => {})
		});
		storeRef.current = mockStore as unknown as Record<string, unknown>;

		const listeners = new Set<() => void>();
		const notify = () => {
			for (const fn of listeners) fn();
		};

		const refresh = vi.fn<(slug: string) => Promise<void>>(async () => {
			// Mimic desktopHost notifying subscribers twice (tunnels + bridge) on refresh
			notify();
			await Promise.resolve();
			notify();
		});

		const testHost: WorkspaceHost = {
			...webHost,
			kind: 'desktop',
			previewTarget: 'local',
			capabilities: {
				...webHost.capabilities,
				nativeTunnels: true,
				chromeBridge: true
			},
			subscribe(listener) {
				listeners.add(listener);
				return () => listeners.delete(listener);
			},
			// Return a fresh object every time (matching desktopBridge.ts)
			getMachineOverviewExtension() {
				return {
					tunnels: { autoForwardEnabled: true, forwards: [], reverses: [] },
					bridge: { active: false, state: 'inactive', allow: [] },
					refresh
				};
			}
		};
		registerWorkspaceHost(testHost);

		const { cleanup } = mountComp(MachineInspector, {});
		try {
			await settle();
			await settle();
			expect(refresh).toHaveBeenCalledTimes(1);
			expect(refresh).toHaveBeenCalledWith('kanali');

			// External host updates must NOT re-trigger refresh for the same slug
			notify();
			notify();
			await settle();
			expect(refresh).toHaveBeenCalledTimes(1);

			// Switching machines triggers refresh exactly once for the new slug
			mockStore.activeMachineSlug = 'izma';
			mockStore.activeMachine = izma;
			flushSync();
			await settle();
			await settle();
			expect(refresh).toHaveBeenCalledTimes(2);
			expect(refresh).toHaveBeenLastCalledWith('izma');
		} finally {
			cleanup();
		}
	});
});

describe('MachineInspector schedules (I-2771)', () => {
	const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
	const started = '2026-12-18T00:00:00Z';

	afterEach(() => {
		storeRef.current = null;
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	function mountSchedules(
		triggers: TriggerDef[] = [],
		{ agents = ['claude', 'agy'], state = 'running' as Machine['state'] } = {}
	) {
		const machine = {
			slug: 'kanali',
			name: 'kanali',
			state,
			size: 'xl',
			memory_mb: 16384,
			memory_used_mb: 2048,
			disk_gb: 120,
			disk_used_gb: 30,
			default_repo: '/home/dev/kanali',
			host_name: 'hosted',
			is_local: false,
			keep_awake: false,
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0
		} as Machine;
		const store = {
			nowMs: Date.parse(started) + 60_000,
			machines: [machine],
			threads: [],
			allPendingApprovals: [],
			activeMachineSlug: 'kanali',
			activeMachine: machine,
			machineInspectorTab: 'automations',
			ports: [],
			agents: agents.map((kind) => ({ kind, label: kind, installed: true })),
			governance: {
				machine: 'kanali',
				connectors: [],
				pending_approvals: [],
				mcp_servers: [],
				webhooks: [],
				triggers,
				trigger_runs: [],
				snapshots: []
			},
			wakingTierFor: vi.fn(() => undefined),
			createTrigger: vi.fn(async () => {}),
			selectThread: vi.fn(async () => {}),
			openFile: vi.fn()
		};
		storeRef.current = store as unknown as Record<string, unknown>;
		return { store, ...mountComp(MachineInspector, {}) };
	}

	function press(target: HTMLElement, label: string): void {
		const button = [...target.querySelectorAll('button')].find(
			(b) => b.textContent?.trim() === label
		);
		if (!button) throw new Error(`no button ${label}`);
		button.click();
		flushSync();
	}

	function fill(target: HTMLElement, selector: string, value: string): void {
		const el = target.querySelector<HTMLInputElement>(selector)!;
		el.value = value;
		el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }));
		el.dispatchEvent(new Event('blur'));
		flushSync();
	}

	function openForm(target: HTMLElement, name = 'Morning triage'): void {
		press(target, '+ New schedule');
		fill(target, '#mi-sched-name', name);
		fill(target, '#mi-sched-prompt', 'Check failed builds');
	}

	const submit = (target: HTMLElement) =>
		target.querySelector<HTMLButtonElement>('.mi-sched-form button[type="submit"]')!;

	it('creates a background run that starts a stopped machine, in the reader\'s zone', async () => {
		const { target, store, cleanup } = mountSchedules();
		try {
			openForm(target);
			press(target, 'Hourly');
			submit(target).click();
			await settle();
			expect(store.createTrigger).toHaveBeenCalledWith('kanali', {
				name: 'morning-triage',
				kind: 'schedule',
				spec: 'every 1h',
				zone,
				agent: 'claude',
				prompt: 'Check failed builds',
				enabled: true,
				headless: true,
				allow_start: true,
				stop_after: false
			});
		} finally {
			cleanup();
		}
	});

	it('sends the thread and stop choices, and a custom schedule in canonical form', async () => {
		const { target, store, cleanup } = mountSchedules();
		try {
			openForm(target);
			press(target, 'Custom');
			fill(target, 'input[aria-label="Custom schedule"]', 'Thu,Mon 18:30');
			press(target, 'Workspace thread');
			press(target, 'Start, then stop');
			submit(target).click();
			await settle();
			expect(store.createTrigger).toHaveBeenCalledWith(
				'kanali',
				expect.objectContaining({
					spec: 'mon,thu 18:30',
					headless: false,
					allow_start: true,
					stop_after: true
				})
			);
		} finally {
			cleanup();
		}
	});

	it('refuses cron, an interval under 15 minutes, and a name in use', () => {
		const { target, cleanup } = mountSchedules([
			{ id: 't1', name: 'nightly', kind: 'schedule', spec: 'daily 03:00', agent: 'claude', enabled: true }
		]);
		try {
			openForm(target);
			press(target, 'Custom');
			for (const bad of ['0 8 * * *', 'hourly', 'every 5m', 'daily 25:00']) {
				fill(target, 'input[aria-label="Custom schedule"]', bad);
				expect(submit(target).disabled, bad).toBe(true);
				expect(target.querySelector('#mi-sched-custom-note.mi-field-err'), bad).not.toBeNull();
			}
			fill(target, 'input[aria-label="Custom schedule"]', 'weekdays 09:00');
			expect(submit(target).disabled).toBe(false);
			// The api would write over the trigger that has this name.
			fill(target, '#mi-sched-name', 'Nightly');
			expect(submit(target).disabled).toBe(true);
		} finally {
			cleanup();
		}
	});

	it('runs Antigravity CLI in a thread, and gives the pick back with another agent', async () => {
		const { target, store, cleanup } = mountSchedules();
		const checked = () =>
			target.querySelector('[aria-label="Runs as"] [aria-checked="true"]')?.textContent?.trim();
		try {
			openForm(target);
			expect(checked()).toBe('Background');
			fill(target, '#mi-sched-agent', 'agy');
			expect(checked()).toBe('Workspace thread');
			fill(target, '#mi-sched-agent', 'claude');
			expect(checked()).toBe('Background');
			fill(target, '#mi-sched-agent', 'agy');
			submit(target).click();
			await settle();
			expect(store.createTrigger).toHaveBeenCalledWith(
				'kanali',
				expect.objectContaining({ agent: 'agy', headless: false })
			);
		} finally {
			cleanup();
		}
	});

	const run = { trigger_id: 't', trigger_name: 'nightly', started_at: started };
	const base = { kind: 'schedule', spec: 'daily 03:00', agent: 'claude', enabled: true } as const;

	it('opens a run\'s thread, or the output of a background run', () => {
		const { target, store, cleanup } = mountSchedules([
			{
				...base,
				id: 't1',
				name: 'review',
				headless: false,
				last_run: { ...run, id: 'r1', status: 'ok', thread_id: 'th1', window: 'ws:th1' }
			},
			{
				...base,
				id: 't2',
				name: 'nightly',
				headless: true,
				last_run: { ...run, id: 'r2', status: 'ok', window: 'nightly' }
			},
			{
				...base,
				id: 't3',
				name: 'skips',
				headless: true,
				last_run: { ...run, id: 'r3', status: 'running', reason: 'concurrency' }
			}
		]);
		try {
			const opens = target.querySelectorAll<HTMLButtonElement>('.mi-run-open');
			expect(opens).toHaveLength(2);
			opens[0].click();
			expect(store.selectThread).toHaveBeenCalledWith('kanali', 'th1');
			opens[1].click();
			expect(store.openFile).toHaveBeenCalledWith('~/.repose/triggers/nightly/runs/r2/output');
			// A skipped run is not one at work.
			expect(target.querySelector('.mi-auto-status .hk-dot--busy')).toBeNull();
		} finally {
			cleanup();
		}
	});

	it('opens no output while the machine is stopped', () => {
		const { target, cleanup } = mountSchedules(
			[
				{
					...base,
					id: 't2',
					name: 'nightly',
					headless: true,
					last_run: { ...run, id: 'r2', status: 'ok', window: 'nightly' }
				}
			],
			{ state: 'stopped' }
		);
		try {
			expect(target.querySelector('.mi-auto-status')).not.toBeNull();
			expect(target.querySelector('.mi-run-open')).toBeNull();
		} finally {
			cleanup();
		}
	});
});

describe('MachineInspector notifications (I-2753)', () => {
	afterEach(() => {
		resetWorkspaceHost();
		storeRef.current = null;
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	function mountPreferences({ configured = false, on = false, mode = 'hosted' } = {}) {
		const machine = {
			slug: 'kanali',
			name: 'kanali',
			state: 'running',
			size: 'xl',
			memory_mb: 16384,
			memory_used_mb: 2048,
			disk_gb: 120,
			disk_used_gb: 30,
			default_repo: '/home/dev/kanali',
			host_name: 'hosted',
			is_local: false,
			keep_awake: false,
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0
		} as Machine;
		const store = $state({
			nowMs: Date.parse('2026-12-31T00:00:00Z'),
			health: { mode },
			machines: [machine],
			threads: [],
			allPendingApprovals: [],
			activeMachineSlug: 'kanali',
			activeMachine: machine,
			machineInspectorTab: 'overview',
			ports: [],
			agents: [],
			governance: {
				machine: 'kanali',
				connectors: [],
				pending_approvals: [],
				mcp_servers: [],
				webhooks: [],
				triggers: [],
				trigger_runs: [],
				snapshots: []
			},
			notifyWhenAway: on,
			notifyChannelsConfigured: configured,
			wakingTierFor: () => undefined,
			setNotifyWhenAway: vi.fn(async (next: boolean) => {
				store.notifyWhenAway = next;
			})
		});
		storeRef.current = store as unknown as Record<string, unknown>;
		const mounted = mountComp(MachineInspector, {});
		mounted.target.querySelector<HTMLButtonElement>('.mi-prefs-trigger')!.click();
		flushSync();
		return { store, ...mounted };
	}

	const channelsLink = (target: HTMLElement) =>
		target.querySelector<HTMLAnchorElement>('.mi-notify-link');

	/** Clicks the link and says whether the browser would have followed it. */
	function follow(link: HTMLAnchorElement): boolean {
		let followed = false;
		const stop = (e: Event) => {
			followed = !e.defaultPrevented;
			e.preventDefault();
		};
		window.addEventListener('click', stop, { once: true });
		link.click();
		return followed;
	}

	it('turns the machine\'s notifications on and off with the Notifications switch', async () => {
		const { target, store, cleanup } = mountPreferences({ configured: true });
		try {
			const toggle = target.querySelector<HTMLButtonElement>(
				'button[role="switch"][aria-label="Notifications"]'
			)!;
			expect(toggle.getAttribute('aria-checked')).toBe('false');
			toggle.click();
			await settle();
			expect(store.setNotifyWhenAway).toHaveBeenLastCalledWith(true);
			expect(toggle.getAttribute('aria-checked')).toBe('true');
			toggle.click();
			await settle();
			expect(store.setNotifyWhenAway).toHaveBeenLastCalledWith(false);
			expect(toggle.getAttribute('aria-checked')).toBe('false');
			expect(channelsLink(target)).toBeNull();
		} finally {
			cleanup();
		}
	});

	it('links to the notification settings of the same site on the hosted web', () => {
		const openExternal = vi.fn(async () => {});
		registerWorkspaceHost({ ...webHost, openExternal });
		const { target, cleanup } = mountPreferences();
		try {
			const link = channelsLink(target)!;
			expect(link.getAttribute('href')).toBe('/settings/notifications');
			expect(link.target).toBe('_blank');
			expect(follow(link)).toBe(true);
			expect(openExternal).not.toHaveBeenCalled();
		} finally {
			cleanup();
		}
	});

	it.each([
		{ where: 'Desktop', kind: 'desktop' as const, mode: 'hosted' },
		{ where: 'a local daemon', kind: webHost.kind, mode: 'local' }
	])('opens the hosted notification settings from $where', ({ kind, mode }) => {
		const openExternal = vi.fn(async () => {});
		registerWorkspaceHost({ ...webHost, kind, openExternal });
		const { target, cleanup } = mountPreferences({ mode });
		try {
			const link = channelsLink(target)!;
			const url = hostedDashboardUrl('/settings/notifications');
			expect(link.getAttribute('href')).toBe(url);
			expect(follow(link)).toBe(false);
			expect(openExternal).toHaveBeenCalledExactlyOnceWith(url);
		} finally {
			cleanup();
		}
	});
});
