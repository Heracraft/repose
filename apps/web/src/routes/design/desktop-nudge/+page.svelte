<script lang="ts">
	// Dev-only preview of DesktopNudge inside the real WorkspaceShell.
	// Query controls:
	//   ?os=macos-arm64 | macos-x64 | linux-x64 | other   (default macos-arm64)
	//   ?view=thread | draft | inspector                  (default thread)
	//   ?theme=light | dark                               (this view only, not stored)
	//   ?chrome=clean                                     (hides dev toolbar for 1x captures)
	import '$lib/workspace/workspace.css';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import ThemeSwitch from '$lib/components/ThemeSwitch.svelte';
	import { DESKTOP_OS_VALUES, parseDesktopOs, type DesktopOs } from '$lib/desktopDownload';
	import Segmented from '$lib/hk/Segmented.svelte';
	import { theme } from '$lib/theme.svelte';
	import WorkspaceShell from '$lib/workspace/components/shell/WorkspaceShell.svelte';
	import {
		registerWorkspaceHost,
		resetWorkspaceHost,
		webHost,
		type WorkspaceHost
	} from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type {
		AgentLogin,
		AgentOption,
		GitState,
		ListeningPort,
		Machine,
		MachineGovernance,
		ThreadDetail,
		ThreadSummary
	} from '$lib/workspace/types';

	type PreviewView = 'thread' | 'draft' | 'inspector';

	function parsePreviewView(raw: string | null): PreviewView {
		if (raw === 'draft' || raw === 'inspector') return raw;
		return 'thread';
	}

	const query = page.url.searchParams;
	const clean = $derived(page.url.searchParams.get('chrome') === 'clean');

	let selectedOs = $state<DesktopOs>(parseDesktopOs(query.get('os')) ?? 'macos-arm64');
	let view = $state<PreviewView>(parsePreviewView(query.get('view')));
	let nudgeOpen = $state(true);
	let ready = $state(false);

	const now = Date.now();
	const iso = (deltaMs = 0) => new Date(now + deltaMs).toISOString();

	const machines: Machine[] = [
		{
			slug: 'acme-api',
			name: 'acme-api',
			state: 'running',
			size: 'large',
			is_local: false,
			memory_mb: 16384,
			memory_used_mb: 4820,
			disk_gb: 40,
			disk_used_gb: 11,
			keep_awake: false,
			notify_when_away: true,
			default_repo: 'acme/acme-api',
			active_ports: 1,
			pending_approvals: 0,
			active_threads: 1
		},
		{
			slug: 'billing-worker',
			name: 'billing-worker',
			state: 'running',
			resting: { since: iso(-42 * 60_000), tier: 'frozen' },
			size: 'small',
			is_local: false,
			memory_mb: 8192,
			memory_used_mb: 2100,
			disk_gb: 40,
			disk_used_gb: 8,
			keep_awake: false,
			notify_when_away: true,
			default_repo: 'acme/billing-worker',
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0
		}
	];

	const threads: ThreadSummary[] = [
		{
			id: 't-webhook',
			machine: 'acme-api',
			title: 'Verify Stripe webhook signature headers',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			effort: 'high',
			worktree: '/home/dev/acme-api',
			branch: 'fix/stripe-webhooks',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 38,
			diff_deletions: 6,
			turn_count: 2,
			context_tokens: 18420,
			output_tokens: 940,
			updated_at: iso(-3 * 60_000),
			created_at: iso(-18 * 60_000)
		},
		{
			id: 't-rate-limit',
			machine: 'acme-api',
			title: 'Tighten token refresh backoff',
			agent: 'codex',
			model: 'gpt-5.3-codex',
			worktree: '/home/dev/acme-api',
			branch: 'main',
			access_mode: 'full',
			bucket: 'active',
			status: 'working',
			status_line: 'Running vitest suite',
			pinned: false,
			settled: false,
			diff_additions: 24,
			diff_deletions: 9,
			turn_count: 3,
			context_tokens: 24100,
			output_tokens: 1280,
			updated_at: iso(-35_000),
			created_at: iso(-45 * 60_000)
		},
		{
			id: 't-invoices',
			machine: 'billing-worker',
			title: 'Backfill December invoice PDFs',
			agent: 'claude',
			model: 'claude-sonnet-4-6',
			worktree: '/home/dev/billing-worker',
			branch: 'main',
			access_mode: 'supervised',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 14,
			diff_deletions: 2,
			turn_count: 1,
			context_tokens: 9200,
			output_tokens: 410,
			updated_at: iso(-90 * 60_000),
			created_at: iso(-120 * 60_000)
		}
	];

	const webhookDetail: ThreadDetail = {
		...threads[0],
		queue: [],
		pending_approvals: [],
		turns: [
			{
				id: 'turn-1',
				index: 0,
				prompt:
					'Check why `POST /webhooks/stripe` rejects valid tolerance windows when multiple `v1` signatures are attached during secret rotation.',
				created_at: iso(-15 * 60_000),
				duration_ms: 14200,
				steps: [
					{
						id: 's1',
						kind: 'read',
						label: 'Read src/routes/webhooks/stripe.ts',
						file_path: 'src/routes/webhooks/stripe.ts',
						start_line: 1,
						end_line: 92,
						status: 'ok',
						duration_ms: 210
					},
					{
						id: 's2',
						kind: 'edit',
						label: 'Edit src/routes/webhooks/stripe.ts',
						file_path: 'src/routes/webhooks/stripe.ts',
						status: 'ok',
						duration_ms: 640
					},
					{
						id: 's3',
						kind: 'bash',
						label: 'pnpm test src/routes/webhooks/stripe.test.ts',
						command: 'pnpm test src/routes/webhooks/stripe.test.ts',
						exit_code: 0,
						status: 'ok',
						duration_ms: 1840
					}
				],
				assistant_md:
					'`parseStripeHeader` split on `,` and kept only the first `v1=` digest, so requests signed with both the active and rolled secret failed whenever the new secret appeared second.\n\nUpdated signature verification to collect every `v1` candidate and compare each with `timingSafeEqual` inside the 300-second timestamp window. All 18 webhook tests pass, and the dev server is listening on `http://localhost:3000`.',
				streaming: false,
				edited_files: ['src/routes/webhooks/stripe.ts', 'src/routes/webhooks/stripe.test.ts'],
				executed_model: 'claude-sonnet-4-6',
				agent: 'claude',
				context_tokens: 18420,
				output_tokens: 940
			}
		]
	};

	const threadDetails: Record<string, ThreadDetail> = {
		't-webhook': webhookDetail,
		't-rate-limit': {
			...threads[1],
			queue: [],
			pending_approvals: [],
			turns: []
		},
		't-invoices': {
			...threads[2],
			queue: [],
			pending_approvals: [],
			turns: []
		}
	};

	const sampleAgents: AgentOption[] = [
		{
			kind: 'claude',
			label: 'Claude Code',
			installed: true,
			default_model: 'claude-sonnet-4-6',
			models: [
				{
					id: 'claude-sonnet-4-6',
					label: 'Claude Sonnet 4.6',
					effort_levels: ['low', 'medium', 'high'],
					default_effort: 'high',
					supports_images: true
				}
			]
		},
		{
			kind: 'codex',
			label: 'Codex',
			installed: true,
			default_model: 'gpt-5.3-codex',
			models: [
				{
					id: 'gpt-5.3-codex',
					label: 'GPT-5.3 Codex',
					effort_levels: ['low', 'medium', 'high'],
					default_effort: 'medium',
					supports_images: true
				}
			]
		}
	];

	const sampleLogins: AgentLogin[] = [
		{
			agent: 'claude',
			label: 'Claude Code',
			installed: true,
			flow: 'paste_code',
			login: 'logged_in',
			attempt: null
		},
		{
			agent: 'codex',
			label: 'Codex',
			installed: true,
			flow: 'device_code',
			login: 'logged_in',
			attempt: null
		}
	];

	const sampleGit: GitState = {
		worktrees: [
			{
				path: '/home/dev/acme-api',
				name: 'acme-api',
				branch: 'fix/stripe-webhooks',
				is_primary: true,
				dirty_count: 2
			}
		],
		active_worktree: '/home/dev/acme-api',
		files: [
			{
				path: 'src/routes/webhooks/stripe.ts',
				status: 'M',
				staged: false,
				additions: 24,
				deletions: 6
			},
			{
				path: 'src/routes/webhooks/stripe.test.ts',
				status: 'M',
				staged: false,
				additions: 14,
				deletions: 0
			}
		],
		tracked_count: 2,
		untracked_count: 0,
		ahead: 1,
		behind: 0
	};

	const samplePorts: ListeningPort[] = [
		{
			port: 3000,
			host: '0.0.0.0',
			pid: 4120,
			process: 'node',
			title: 'acme-api',
			framework: 'Hono',
			http_ok: true
		}
	];

	const sampleGovernance = (machineSlug: string): MachineGovernance => ({
		machine: machineSlug,
		notify_when_away: true,
		notify_channels_configured: true,
		connectors: [],
		pending_approvals: [],
		mcp_servers: [],
		webhooks: [],
		triggers: [],
		trigger_runs: [],
		snapshots: []
	});

	async function sampleMachineRequest<T>(_machine: string, path: string): Promise<T> {
		if (path.startsWith('/health')) {
			return {
				ok: true,
				mode: 'hosted',
				local_machine: 'acme-api',
				preview_origin: '',
				features: ['goals', 'agent_logins', 'usage']
			} as T;
		}
		if (path.startsWith('/git/branches')) {
			return {
				current: 'fix/stripe-webhooks',
				branches: ['main', 'fix/stripe-webhooks']
			} as T;
		}
		if (path.startsWith('/git')) return sampleGit as T;
		if (path.startsWith('/ports')) return { ports: samplePorts } as T;
		if (path.startsWith('/goals')) return { goals: [] } as T;
		if (path.startsWith('/agent-logins')) return { agents: sampleLogins } as T;
		if (path.startsWith('/usage')) return { accounts: [] } as T;
		if (path.startsWith('/skills')) return { skills: [] } as T;
		return {} as T;
	}

	const sampleHost: WorkspaceHost = {
		...webHost,
		kind: 'web',
		previewTarget: 'token',
		transport: {
			initialMode: () => 'hosted',
			workspaceStateSyncEnabled: () => false,
			usesCloudMachineReachability: () => true,
			controlPlane: {
				available: () => true,
				request: async (path) => {
					if (path.includes('/billing')) {
						return new Response(
							JSON.stringify({ subscription: { plan: 'plus', status: 'active' } }),
							{ status: 200, headers: { 'content-type': 'application/json' } }
						);
					}
					if (path.includes('/me')) {
						return new Response(
							JSON.stringify({
								id: 'u-preview',
								email: 'alex@acme.dev',
								billing: { plan: 'plus' }
							}),
							{ status: 200, headers: { 'content-type': 'application/json' } }
						);
					}
					return new Response('{}', {
						status: 200,
						headers: { 'content-type': 'application/json' }
					});
				}
			},
			api: {
				getHealth: async () => ({
					ok: true,
					mode: 'hosted',
					local_machine: '',
					preview_origin: '',
					features: ['goals', 'agent_logins', 'usage']
				}),
				getFleet: async () => ({
					machines,
					needs_you_count: 0,
					active_count: 1,
					pending_approvals: []
				}),
				refreshWorkspace: async () => ({ ok: true, machines, threads }),
				listThreads: async () => ({
					threads: threads.filter((t) => t.machine === 'acme-api'),
					queried_machines: ['acme-api']
				}),
				getThread: async (_machine, threadId) => ({
					thread: threadDetails[threadId] ?? webhookDetail
				}),
				getAgents: async () => ({ agents: sampleAgents }),
				getCommands: async () => ({ commands: [] }),
				getTerminals: async () => ({ windows: [] }),
				getGovernance: async (m) => sampleGovernance(m),
				getPreferences: async () => ({
					notify_when_away: true,
					notify_channels_configured: true
				}),
				getBrowserTabs: async () => ({ available: true, bridge_active: false, tabs: [] }),
				getAgentRelay: async (m) => ({
					machine: m,
					relay_available: true,
					relay_enabled: true,
					peers: [],
					messages: [],
					subagents: []
				}),
				listWorkspaceThreadIndex: async () => [
					{
						project_id: 'proj-billing',
						slug: 'billing-worker',
						updated_at: iso(-90 * 60_000),
						threads: [
							{
								id: 't-invoices',
								title: 'Backfill December invoice PDFs',
								agent: 'claude',
								model: 'claude-sonnet-4-6',
								branch: 'main',
								worktree: '/home/dev/billing-worker',
								pinned: false,
								settled: false,
								turn_count: 1,
								updated_at: iso(-90 * 60_000),
								created_at: iso(-120 * 60_000)
							}
						]
					}
				],
				connectEvents: () => ({ close() {} }),
				machineRequest: sampleMachineRequest
			}
		}
	};

	async function applyView(next: PreviewView): Promise<void> {
		view = next;
		if (next === 'draft') {
			workspaceStore.inspectorMode = null;
			workspaceStore.startDraftThread('acme-api');
			workspaceStore.mobileTab = 'chat';
			return;
		}
		await workspaceStore.selectThread('acme-api', 't-webhook', {
			skipMachineResources: true,
			preserveSurface: true
		});
		if (next === 'inspector') {
			workspaceStore.openInspector('machine');
		} else {
			workspaceStore.inspectorMode = null;
			workspaceStore.mobileTab = 'chat';
		}
	}

	function setOs(next: DesktopOs): void {
		selectedOs = next;
		if (next !== 'other') {
			nudgeOpen = true;
		}
	}

	function reopen(): void {
		if (selectedOs === 'other') {
			selectedOs = 'macos-arm64';
		}
		if (view === 'inspector') {
			void applyView('thread');
		}
		nudgeOpen = false;
		queueMicrotask(() => {
			nudgeOpen = true;
		});
	}

	const osLabels: Readonly<Record<DesktopOs, string>> = {
		'macos-arm64': 'macOS (Apple Silicon)',
		'macos-x64': 'macOS (Intel)',
		'linux-x64': 'Linux x64',
		other: 'Other / Mobile'
	};

	onMount(() => {
		registerWorkspaceHost(sampleHost);
		workspaceMode.setModeForTest('hosted');
		workspaceStore.railOpen = window.innerWidth >= 1024;

		const forcedTheme = query.get('theme');
		const root = document.documentElement;
		if (forcedTheme === 'light' || forcedTheme === 'dark') {
			root.dataset.theme = forcedTheme;
		}

		void workspaceStore
			.init({
				machine: 'acme-api',
				threadId: view === 'draft' ? undefined : 't-webhook',
				inspector: view === 'inspector' ? 'machine' : null
			})
			.then(() => applyView(view))
			.finally(() => {
				ready = true;
			});

		return () => {
			workspaceStore.dispose();
			resetWorkspaceHost();
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});
</script>

<svelte:head><title>Desktop nudge · Design · repose</title></svelte:head>

<div class="hk ws-root pv" data-ready={ready} data-view={view} data-os={selectedOs}>
	<main id="main" tabindex="-1" class="pv-main">
		{#if ready}
			<WorkspaceShell
				desktopNudgePreviewOpen={nudgeOpen}
				desktopNudgeOs={selectedOs}
				onDesktopNudgeDismiss={() => {
					nudgeOpen = false;
				}}
			/>
		{/if}
	</main>

	{#if !clean}
		<div class="pv-toolbar" aria-label="Preview controls">
			<select
				class="hk-input pv-select"
				aria-label="Desktop OS"
				value={selectedOs}
				onchange={(e) => setOs(e.currentTarget.value as DesktopOs)}
			>
				{#each DESKTOP_OS_VALUES as os (os)}
					<option value={os}>{osLabels[os]}</option>
				{/each}
			</select>

			<Segmented
				options={[
					{ value: 'thread', label: 'Thread' },
					{ value: 'draft', label: 'Draft' },
					{ value: 'inspector', label: 'Inspector' }
				]}
				value={view}
				name="dn-view"
				label="View"
				size="sm"
				onchange={(next) => void applyView(next)}
			/>

			<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={reopen}>Reopen</button>

			<ThemeSwitch variant="icons" />
		</div>
	{/if}
</div>

<style>
	/* Covers the marketing SiteHeader rendered by root +layout.svelte on /design/* routes. */
	.pv {
		position: fixed;
		inset: 0;
		z-index: 1000;
		display: flex;
		background: var(--ws-root-bg);
	}

	.pv-main {
		width: 100%;
		height: 100%;
		overflow: hidden;
	}

	.pv-toolbar {
		position: fixed;
		bottom: var(--hk-s4);
		left: var(--hk-s4);
		z-index: 1100;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
		max-width: calc(100vw - 2 * var(--hk-s4));
		padding: var(--hk-s2);
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-lg);
		background: var(--hk-surface);
		box-shadow: var(--hk-shadow-dialog);
	}

	.pv-select {
		width: auto;
		height: 1.875rem;
	}
</style>
