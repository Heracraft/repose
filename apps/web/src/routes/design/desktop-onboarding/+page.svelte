<script lang="ts">
	// Repose Desktop's first run inside the real WorkspaceShell, driven by a
	// sample host and a sample account. Dev only (+page.ts). The query fixes
	// what a screenshot shows:
	//   ?state=signed-out | empty-desktop | empty-web | narrow-mac   (default signed-out)
	//   ?phase=idle | waiting | error        signed-out: what the sign-in is doing
	//   ?trial=none | start | github         empty-*: what the free trial offers
	//   ?cli=1                               empty-*: the terminal path is open
	//   ?view=thread | inbox | signed-out | empty   narrow-mac: what the window shows
	//   ?mac=0 | 1                           macOS titlebar inset and traffic lights
	//                                        (default 1 on the desktop states)
	//   ?theme=light | dark                  (this view only, not stored)
	//   ?chrome=clean                        (no dev toolbar)
	// The traffic lights are drawn where Electron puts them (x 15 to 67,
	// centred 22px down): the app's own are not part of the page.
	import '$lib/workspace/workspace.css';
	import { onMount, tick } from 'svelte';
	import { page } from '$app/state';
	import { billingStore } from '$lib/billing.svelte';
	import WorkspaceShell from '$lib/workspace/components/shell/WorkspaceShell.svelte';
	import {
		registerWorkspaceHost,
		resetWorkspaceHost,
		webHost,
		type WorkspaceHost
	} from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { theme } from '$lib/theme.svelte';
	import type {
		AgentOption,
		Machine,
		MachineGovernance,
		ThreadDetail,
		ThreadSummary
	} from '$lib/workspace/types';

	type PreviewState = 'signed-out' | 'empty-desktop' | 'empty-web' | 'narrow-mac';
	type Phase = 'idle' | 'waiting' | 'error';
	type Trial = 'none' | 'start' | 'github';
	type NarrowView = 'thread' | 'inbox' | 'signed-out' | 'empty';

	const STATES: readonly PreviewState[] = ['signed-out', 'empty-desktop', 'empty-web', 'narrow-mac'];
	const PHASES: readonly Phase[] = ['idle', 'waiting', 'error'];
	const TRIALS: readonly Trial[] = ['none', 'start', 'github'];
	const NARROW_VIEWS: readonly NarrowView[] = ['thread', 'inbox', 'signed-out', 'empty'];

	function pick<T extends string>(all: readonly T[], raw: string | null, fallback: T): T {
		return all.find((v) => v === raw) ?? fallback;
	}

	const query = page.url.searchParams;
	const clean = query.get('chrome') === 'clean';
	const scene = pick(STATES, query.get('state'), 'signed-out');
	const phase = pick(PHASES, query.get('phase'), 'idle');
	const trial = pick(TRIALS, query.get('trial'), 'none');
	const cliOpen = query.get('cli') === '1';
	const narrowView = pick(NARROW_VIEWS, query.get('view'), 'thread');
	const desktop = scene !== 'empty-web';
	const mac = desktop && query.get('mac') !== '0';

	const startsSignedOut = scene === 'signed-out' || (scene === 'narrow-mac' && narrowView === 'signed-out');
	const hasMachines = scene === 'narrow-mac' && (narrowView === 'thread' || narrowView === 'inbox');

	let ready = $state(false);
	let signedIn = !startsSignedOut;

	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- the sample host's subscriber list, never rendered
	const listeners = new Set<() => void>();
	function emit(): void {
		for (const listener of listeners) listener();
	}

	const now = Date.now();
	const iso = (deltaMs = 0) => new Date(now + deltaMs).toISOString();

	const machines: Machine[] = hasMachines
		? [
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
					active_ports: 0,
					pending_approvals: 0,
					active_threads: 1
				}
			]
		: [];

	const threads: ThreadSummary[] = hasMachines
		? [
				{
					id: 't-webhook',
					machine: 'acme-api',
					title: 'Verify Stripe webhook signature headers during secret rotation',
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
					turn_count: 1,
					context_tokens: 18420,
					output_tokens: 940,
					updated_at: iso(-3 * 60_000),
					created_at: iso(-18 * 60_000)
				},
				{
					id: 't-backoff',
					machine: 'acme-api',
					title: 'Tighten token refresh backoff',
					agent: 'codex',
					model: 'gpt-5.3-codex',
					worktree: '/home/dev/acme-api',
					branch: 'main',
					access_mode: 'full',
					bucket: 'ready',
					status: 'idle',
					pinned: false,
					settled: false,
					diff_additions: 24,
					diff_deletions: 9,
					turn_count: 3,
					context_tokens: 24100,
					output_tokens: 1280,
					updated_at: iso(-42 * 60_000),
					created_at: iso(-90 * 60_000)
				}
			]
		: [];

	const detail = (t: ThreadSummary): ThreadDetail => ({
		...t,
		queue: [],
		pending_approvals: [],
		turns:
			t.id === 't-webhook'
				? [
						{
							id: 'turn-1',
							index: 0,
							prompt:
								'Check why `POST /webhooks/stripe` rejects valid signatures while two secrets are active.',
							created_at: iso(-15 * 60_000),
							duration_ms: 14200,
							steps: [],
							assistant_md:
								'`parseStripeHeader` kept only the first `v1=` digest, so a request signed with the new secret failed whenever that digest came second. It now checks every `v1` candidate inside the 300-second window. All 18 webhook tests pass.',
							streaming: false,
							edited_files: ['src/routes/webhooks/stripe.ts'],
							executed_model: 'claude-sonnet-4-6',
							agent: 'claude',
							context_tokens: 18420,
							output_tokens: 940
						}
					]
				: []
	});

	const agents: AgentOption[] = [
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
		}
	];

	const governance = (machine: string): MachineGovernance => ({
		machine,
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

	const cloudTrial =
		trial === 'none'
			? null
			: {
					eligible: trial === 'start',
					reason: trial === 'github' ? 'no_github' : '',
					plan: 'solo',
					days: 7,
					memory_gb: 8,
					disk_gb: 40,
					egress_gb: 100,
					seats_available: true,
					card_available: true
				};

	function json(body: unknown): Response {
		return new Response(JSON.stringify(body), {
			status: 200,
			headers: { 'content-type': 'application/json' }
		});
	}

	async function controlPlane(path: string): Promise<Response> {
		if (path.includes('/billing')) return json({ subscription: null, cloud_trial: cloudTrial });
		if (path.includes('/me')) {
			return json({
				id: 'u-preview',
				handle: 'alex',
				email: 'alex@acme.dev',
				github_login: trial === 'github' ? null : 'alex',
				billing: { status: 'none', plan: null, seats: 0, cloud_trial: cloudTrial }
			});
		}
		if (path.includes('/hosts')) return json({ hosts: [] });
		if (path.includes('/projects')) return json({ projects: [] });
		return json({});
	}

	async function sampleMachineRequest<T>(_machine: string, path: string): Promise<T> {
		if (path.startsWith('/git/branches')) return { current: 'main', branches: ['main'] } as T;
		if (path.startsWith('/ports')) return { ports: [] } as T;
		if (path.startsWith('/goals')) return { goals: [] } as T;
		if (path.startsWith('/agent-logins')) return { agents: [] } as T;
		if (path.startsWith('/usage')) return { accounts: [] } as T;
		if (path.startsWith('/skills')) return { skills: [] } as T;
		return {} as T;
	}

	/** The browser sign-in as each phase needs it: done after a moment, never done, or failed. */
	function sampleSignIn(opts?: { signal?: AbortSignal }): Promise<void> {
		return new Promise((resolve, reject) => {
			const abort = () => reject(new DOMException('Aborted', 'AbortError'));
			if (opts?.signal?.aborted) return abort();
			opts?.signal?.addEventListener('abort', abort, { once: true });
			if (phase === 'waiting') return;
			setTimeout(
				() => {
					if (opts?.signal?.aborted) return;
					if (phase === 'error') return reject(new Error('sample failure'));
					signedIn = true;
					emit();
					resolve();
				},
				phase === 'error' ? 150 : 1400
			);
		});
	}

	const sampleHost: WorkspaceHost = {
		...webHost,
		kind: desktop ? 'desktop' : 'web',
		previewTarget: desktop ? 'local' : 'token',
		capabilities: { ...webHost.capabilities, macTitlebar: mac },
		transport: {
			initialMode: () => (desktop ? 'local' : 'hosted'),
			workspaceStateSyncEnabled: () => false,
			usesCloudMachineReachability: () => true,
			// Only the signed-out states carry the host's auth: the site layout around this
			// page reads it too, and would draw the dashboard for a host that is signed in.
			...(startsSignedOut
				? {
						auth: {
							initAuth: async () => signedIn,
							signedInEmail: async () => (signedIn ? 'alex@acme.dev' : undefined),
							signIn: sampleSignIn,
							signOut: async () => {
								signedIn = false;
								emit();
							},
							needsSignIn: () => !signedIn
						}
					}
				: {}),
			controlPlane: {
				available: () => signedIn,
				request: controlPlane
			},
			api: {
				getHealth: async () => ({
					ok: true,
					mode: desktop ? 'local' : 'hosted',
					local_machine: '',
					preview_origin: '',
					features: ['goals', 'agent_logins', 'usage']
				}),
				getFleet: async () => {
					if (!signedIn) throw new Error('Not logged in.');
					return { machines, needs_you_count: 0, active_count: 0, pending_approvals: [] };
				},
				refreshWorkspace: async () => ({ ok: true, machines, threads }),
				listThreads: async () => ({ threads, queried_machines: machines.map((m) => m.slug) }),
				getThread: async (_machine, threadId) => ({
					thread: detail(threads.find((t) => t.id === threadId) ?? threads[0])
				}),
				getAgents: async () => ({ agents }),
				getCommands: async () => ({ commands: [] }),
				getTerminals: async () => ({ windows: [] }),
				getGovernance: async (m) => governance(m),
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
				listWorkspaceThreadIndex: async () => [],
				connectEvents: () => ({ close() {} }),
				machineRequest: sampleMachineRequest
			}
		} as WorkspaceHost['transport'],
		subscribe(listener) {
			listeners.add(listener);
			return () => listeners.delete(listener);
		}
	};

	function go(next: Record<string, string>): void {
		const url = new URL(page.url);
		for (const [key, value] of Object.entries(next)) url.searchParams.set(key, value);
		window.location.assign(url);
	}

	async function settle(): Promise<void> {
		await tick();
		if (startsSignedOut && phase !== 'idle') {
			document.querySelector<HTMLElement>('[data-testid="ws-desktop-signin-btn"]')?.click();
		}
		if (cliOpen) {
			document.querySelector<HTMLElement>('[data-testid="ws-start-cli-toggle"]')?.click();
		}
	}

	onMount(() => {
		registerWorkspaceHost(sampleHost);
		workspaceMode.setModeForTest(desktop ? 'local' : 'hosted');
		workspaceStore.railOpen = window.innerWidth >= 1024;

		const forcedTheme = query.get('theme');
		const root = document.documentElement;
		if (forcedTheme === 'light' || forcedTheme === 'dark') root.dataset.theme = forcedTheme;

		const open =
			hasMachines && narrowView === 'thread'
				? { machine: 'acme-api', threadId: 't-webhook' }
				: undefined;
		void workspaceStore
			.init(open)
			.then(async () => {
				if (signedIn) await billingStore.refresh({ maxAge: 0 }).catch(() => {});
				if (hasMachines) {
					if (narrowView === 'thread') {
						await workspaceStore.selectThread('acme-api', 't-webhook', {
							skipMachineResources: true,
							preserveSurface: true
						});
						workspaceStore.mobileTab = 'chat';
					} else {
						workspaceStore.mobileTab = 'inbox';
					}
				}
			})
			.finally(() => {
				ready = true;
				void settle();
			});

		return () => {
			workspaceStore.dispose();
			resetWorkspaceHost();
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});
</script>

<svelte:head><title>Desktop onboarding · Design · repose</title></svelte:head>

<div
	class="hk ws-root pv"
	class:ws-host-mac-titlebar={mac}
	data-ready={ready}
	data-state={scene}
>
	<main id="main" tabindex="-1" class="pv-main">
		{#if ready}
			<WorkspaceShell />
		{/if}
	</main>

	{#if mac}
		<div class="pv-lights" aria-hidden="true" data-testid="pv-traffic-lights">
			<i class="pv-light pv-light--close"></i>
			<i class="pv-light pv-light--min"></i>
			<i class="pv-light pv-light--zoom"></i>
		</div>
	{/if}

	{#if !clean}
		<div class="pv-toolbar" aria-label="Preview controls">
			<select
				class="hk-input pv-select"
				aria-label="State"
				value={scene}
				onchange={(e) => go({ state: e.currentTarget.value })}
			>
				{#each STATES as name (name)}
					<option value={name}>{name}</option>
				{/each}
			</select>
			{#if scene === 'signed-out'}
				<select
					class="hk-input pv-select"
					aria-label="Sign-in phase"
					value={phase}
					onchange={(e) => go({ phase: e.currentTarget.value })}
				>
					{#each PHASES as name (name)}
						<option value={name}>{name}</option>
					{/each}
				</select>
			{:else if scene === 'narrow-mac'}
				<select
					class="hk-input pv-select"
					aria-label="Narrow view"
					value={narrowView}
					onchange={(e) => go({ view: e.currentTarget.value })}
				>
					{#each NARROW_VIEWS as name (name)}
						<option value={name}>{name}</option>
					{/each}
				</select>
			{:else}
				<select
					class="hk-input pv-select"
					aria-label="Free trial"
					value={trial}
					onchange={(e) => go({ trial: e.currentTarget.value })}
				>
					{#each TRIALS as name (name)}
						<option value={name}>trial: {name}</option>
					{/each}
				</select>
				<button
					type="button"
					class="hk-btn-secondary hk-btn-sm"
					onclick={() => go({ cli: cliOpen ? '0' : '1' })}>{cliOpen ? 'Close CLI' : 'Open CLI'}</button
				>
			{/if}
			<button
				type="button"
				class="hk-btn-secondary hk-btn-sm"
				onclick={() =>
					go({ theme: document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark' })}
				>Theme</button
			>
		</div>
	{/if}
</div>

<style>
	/* Over the site header the root layout draws for every route but /workspace. */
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
		min-width: 0;
	}
	/* macOS draws these over the page: 12px lights, 20px apart, from x 15, centred 22px down. */
	.pv-lights {
		position: fixed;
		top: 16px;
		left: 15px;
		z-index: 2000;
		display: flex;
		gap: 8px;
		pointer-events: none;
	}
	.pv-light {
		width: 12px;
		height: 12px;
		border-radius: 50%;
		box-shadow: inset 0 0 0 0.5px rgba(0, 0, 0, 0.18);
	}
	.pv-light--close {
		background: #ff5f57;
	}
	.pv-light--min {
		background: #febc2e;
	}
	.pv-light--zoom {
		background: #28c840;
	}
	.pv-toolbar {
		position: fixed;
		right: var(--hk-s4);
		bottom: var(--hk-s4);
		z-index: 2000;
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
