import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Machine, MachineGovernance, MCPListResponse } from '$lib/workspace/types';
import * as workspaceApi from '$lib/workspace/api';
import {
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
import MachinePortsSection, { buildUnifiedPorts } from './MachinePortsSection.svelte';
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

describe('MachinePortsSection (unified Fable Ports)', () => {
	afterEach(() => {
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	it('deduplicates listeningPorts and tunnel forwards by remotePort and filters unlabelled ephemeral/internal forwards', () => {
		const rows = buildUnifiedPorts(
			[
				{ port: 4180, title: 'Vite dev', framework: 'vite', process: 'node' },
				{ port: 5432, process: 'postgres' },
				{ port: 9227, process: 'repose-webhook' }
			],
			[
				{ remotePort: 4180, localPort: 4180, label: 'node' },
				{ remotePort: 5432, localPort: 15432, label: 'postgres' },
				// Unlabelled ephemeral port should be dropped when listeningPorts is populated
				{ remotePort: 49123, localPort: 49123 },
				// Internal repose process should be dropped
				{ remotePort: 9228, localPort: 9228, label: 'repose-proxy' },
				// Labelled user forward not in listeningPorts should be kept
				{ remotePort: 8080, localPort: 8081, label: 'api-server' },
				// Duplicate remotePort should be ignored
				{ remotePort: 8080, localPort: 9090, label: 'dup' }
			]
		);

		expect(rows).toEqual([
			{ remotePort: 4180, localPort: 4180, label: 'Vite dev', isTcpOnly: false },
			{ remotePort: 5432, localPort: 15432, label: 'postgres', isTcpOnly: true },
			{ remotePort: 8080, localPort: 8081, label: 'api-server', isTcpOnly: false }
		]);
	});

	it('keeps non-internal forwards when listeningPorts is still empty', () => {
		const rows = buildUnifiedPorts([], [
			{ remotePort: 3000, localPort: 3000 },
			{ remotePort: 9227, localPort: 9227, label: 'webhook' },
			{ remotePort: 4000, localPort: 4000, label: 'repose-agent' }
		]);

		expect(rows).toEqual([
			{ remotePort: 3000, localPort: 3000, label: '', isTcpOnly: false }
		]);
	});

	it('renders unified port rows with ghost Preview, TCP label, remapped local port, zero Open locally, and hides reverses when empty', () => {
		const onOpenPort = vi.fn();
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
					{ remotePort: 5432, localPort: 5433, label: 'postgres' },
					{ remotePort: 51234, localPort: 51234 }
				],
				reverses: []
			},
			isAwake: true,
			onOpenPort,
			onToggleAutoForward
		});

		try {
			const rows = target.querySelectorAll('.mp-row');
			expect(rows.length).toBe(2);
			expect(target.textContent).toContain(':4180');
			expect(target.textContent).toContain('Web app');
			// Same-port forwards keep localhost info in the tooltip instead of printing redundant inline text
			expect(target.textContent).not.toContain('localhost');
			expect(rows[0].getAttribute('title')).toBe('Forwarded on localhost:4180');
			expect(rows[0].querySelector('.mp-port-num')?.getAttribute('title')).toBe(
				'Forwarded on localhost:4180'
			);
			expect(rows[0].querySelector('.mp-port-fwd')).toBeNull();

			expect(target.textContent).toContain(':5432');
			const remappedFwd = rows[1].querySelector('.mp-port-fwd');
			expect(remappedFwd).not.toBeNull();
			expect(remappedFwd?.getAttribute('title')).toBe('Forwarded to localhost:5433');
			expect(remappedFwd?.querySelector('.mp-port-arrow')?.textContent).toBe('→');
			expect(remappedFwd?.querySelector('.ws-mono')?.textContent).toBe(':5433');
			expect(target.textContent).toContain('TCP');
			expect(target.textContent).not.toContain(':51234');
			expect(target.textContent).not.toContain('Open locally');
			expect(target.textContent).not.toContain('Lent from laptop');

			// Only HTTP port gets Preview button (never Postgres)
			const previewBtns = target.querySelectorAll<HTMLButtonElement>('.mp-preview-btn');
			expect(previewBtns.length).toBe(1);
			expect(previewBtns[0].getAttribute('aria-label')).toBe('Open preview on port 4180');
			previewBtns[0].click();
			expect(onOpenPort).toHaveBeenCalledWith(4180);

			// Inline Auto-forward switch in header
			const autoSwitch = target.querySelector<HTMLButtonElement>(
				'button[role="switch"][aria-label="Auto-forward ports"]'
			);
			expect(autoSwitch).not.toBeNull();
			expect(autoSwitch!.getAttribute('aria-checked')).toBe('true');
			autoSwitch!.click();
			expect(onToggleAutoForward).toHaveBeenCalledTimes(1);
		} finally {
			cleanup();
		}
	});

	it('reveals Lent from laptop sub-list only when reverses exist and calls onRemoveReverse', () => {
		const onRemoveReverse = vi.fn();
		const { target, cleanup } = mountComp(MachinePortsSection, {
			listeningPorts: [],
			tunnels: {
				autoForwardEnabled: true,
				forwards: [],
				reverses: [{ localPort: 5037, remotePort: 5037 }]
			},
			isAwake: true,
			onOpenPort: vi.fn(),
			onToggleAutoForward: vi.fn(),
			onRemoveReverse
		});

		try {
			expect(target.textContent).toContain('Lent from laptop');
			expect(target.textContent).toContain(':5037');
			const stopBtn = target.querySelector<HTMLButtonElement>(
				'button[aria-label="Stop lending port 5037"]'
			);
			expect(stopBtn).not.toBeNull();
			stopBtn!.click();
			expect(onRemoveReverse).toHaveBeenCalledWith(5037);
		} finally {
			cleanup();
		}
	});

	it('hides Ports section completely on Web when no listening ports exist', () => {
		const { target, cleanup } = mountComp(MachinePortsSection, {
			listeningPorts: [],
			isAwake: true,
			onOpenPort: vi.fn()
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

		const refresh = vi.fn(async (_slug: string) => {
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
