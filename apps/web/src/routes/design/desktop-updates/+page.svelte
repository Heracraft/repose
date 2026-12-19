<script lang="ts">
	// The real Updates & version dialog and rail trigger, inside the real
	// Workspace rail, driven by a sample desktop host. Dev only (+page.ts).
	// The query fixes what a screenshot shows:
	//   ?view=dialog | shell      (default dialog: the dialog is open)
	//   ?state=<scenario>         (scenarios.ts; default up-to-date)
	//   ?theme=light | dark       (this view only, not stored)
	//   ?chrome=clean             (no dev toolbar)
	// The dialog is modal and the toolbar sits under it: close it to use the
	// toolbar, or press [ and ] to step through the states while it is open.
	import '$lib/workspace/workspace.css';
	import { onMount } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { page } from '$app/state';
	import Segmented from '$lib/hk/Segmented.svelte';
	import {
		registerWorkspaceHost,
		resetWorkspaceHost,
		webHost,
		type HostDesktopUpdateStatus,
		type WorkspaceDesktopUpdatesExtension,
		type WorkspaceHost
	} from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Machine, ThreadSummary } from '$lib/workspace/types';
	import DesktopUpdatesDialog from '$lib/workspace/components/shell/DesktopUpdatesDialog.svelte';
	import LeftRail from '$lib/workspace/components/shell/LeftRail.svelte';
	import { theme } from '$lib/theme.svelte';
	import { parseScenario, SCENARIOS, scenarioStatus, type Scenario } from './scenarios';

	const query = page.url.searchParams;
	const clean = query.get('chrome') === 'clean';
	const forcedTheme = query.get('theme');

	let view = $state<'dialog' | 'shell'>(query.get('view') === 'shell' ? 'shell' : 'dialog');
	let scenario = $state<Scenario>(parseScenario(query.get('state')) ?? 'up-to-date');
	let shade = $state<'light' | 'dark'>(
		forcedTheme === 'light' || forcedTheme === 'dark' ? forcedTheme : theme.resolved
	);
	let ready = $state(false);

	// ---- The sample host: a desktop shell that answers from the scenario. ----
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- the sample host's subscriber list, never rendered
	const listeners = new Set<() => void>();
	let status: HostDesktopUpdateStatus = scenarioStatus(
		parseScenario(query.get('state')) ?? 'up-to-date',
		Date.now()
	);
	let dialogOpen = false;

	function emit(): void {
		for (const listener of listeners) listener();
	}
	function setStatus(next: HostDesktopUpdateStatus): void {
		status = next;
		emit();
	}
	function setDialogOpen(open: boolean): void {
		dialogOpen = open;
		emit();
	}

	const updates: WorkspaceDesktopUpdatesExtension = {
		get status() {
			return status;
		},
		get dialogOpen() {
			return dialogOpen;
		},
		openDialog: () => setDialogOpen(true),
		closeDialog: () => setDialogOpen(false),
		async check() {
			const settled = { ...status, error: undefined, errorCode: undefined };
			setStatus({ ...settled, phase: 'checking' });
			await new Promise((resolve) => setTimeout(resolve, 900));
			setStatus({
				...settled,
				phase: settled.phase === 'error' || settled.phase === 'idle' ? 'up-to-date' : settled.phase,
				checkedAt: Date.now()
			});
		},
		async apply() {
			toast('The app restarts here.');
		},
		async setChannel(channel) {
			setStatus({ ...status, channel });
		},
		async switchVersion(version) {
			toast(`The app restarts on ${version} here.`);
		},
		async copyDiagnostics() {
			return true;
		},
		openReleaseNotes() {
			toast(`Opens ${status.releaseUrl ?? 'GitHub Releases'} in the browser.`);
		}
	};

	const now = new Date().toISOString();
	const machine = (slug: string, state: Machine['state'], threads: number): Machine => ({
		slug,
		name: slug,
		state,
		size: 'large',
		is_local: false,
		memory_mb: 16384,
		memory_used_mb: 5200,
		disk_gb: 40,
		disk_used_gb: 12,
		keep_awake: false,
		default_repo: `acme/${slug}`,
		active_ports: 0,
		pending_approvals: 0,
		active_threads: threads
	});
	const thread = (
		id: string,
		slug: string,
		title: string,
		threadStatus: ThreadSummary['status']
	): ThreadSummary => ({
		id,
		machine: slug,
		title,
		agent: 'claude',
		model: 'claude-fable-5-2',
		worktree: '',
		branch: 'main',
		access_mode: 'full',
		bucket: threadStatus === 'working' ? 'active' : 'ready',
		status: threadStatus,
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 3,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: now
	});
	const machines = [
		machine('acme-api', 'running', 2),
		machine('acme-web', 'running', 1),
		machine('billing-jobs', 'stopped', 0)
	];
	const threads = [
		thread('t1', 'acme-api', 'Rate limit the webhook route', 'working'),
		thread('t2', 'acme-api', 'Fix flaky invoice test', 'idle'),
		thread('t3', 'acme-web', 'Settings page for teams', 'idle')
	];

	const sampleHost: WorkspaceHost = {
		...webHost,
		kind: 'desktop',
		previewTarget: 'local',
		transport: {
			initialMode: () => 'local',
			workspaceStateSyncEnabled: () => false,
			usesCloudMachineReachability: () => true,
			api: {
				getHealth: async () => ({
					ok: true,
					mode: 'local',
					local_machine: '',
					preview_origin: ''
				}),
				getFleet: async () => ({ machines, needs_you_count: 0, active_count: 1 }),
				refreshWorkspace: async () => ({ ok: true, machines, threads }),
				listThreads: async () => ({ threads }),
				connectEvents: () => ({ close() {} })
			}
		} as WorkspaceHost['transport'],
		isRemoteMachineReachable: () => false,
		getDesktopUpdates: () => updates,
		subscribe(listener) {
			listeners.add(listener);
			return () => listeners.delete(listener);
		}
	};

	function show(next: Scenario): void {
		scenario = next;
		setStatus(scenarioStatus(next, Date.now()));
		if (view === 'dialog') setDialogOpen(true);
	}

	function setView(next: 'dialog' | 'shell'): void {
		view = next;
		setDialogOpen(next === 'dialog');
	}

	function step(delta: number): void {
		const at = SCENARIOS.indexOf(scenario);
		show(SCENARIOS[(at + delta + SCENARIOS.length) % SCENARIOS.length]);
	}

	function onKeydown(event: KeyboardEvent): void {
		if (event.key === ']') step(1);
		else if (event.key === '[') step(-1);
	}

	$effect(() => {
		document.documentElement.dataset.theme = shade;
	});

	onMount(() => {
		registerWorkspaceHost(sampleHost);
		workspaceStore.railOpen = true;
		void workspaceStore.init().finally(() => {
			ready = true;
			setDialogOpen(view === 'dialog');
		});
		const root = document.documentElement;
		return () => {
			resetWorkspaceHost();
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});
</script>

<svelte:head><title>Desktop updates · Design · repose</title></svelte:head>
<svelte:window onkeydown={onKeydown} />

<div class="hk ws-root pv" data-scenario={scenario} data-ready={ready}>
	{#if ready}
		<div class="pv-rail">
			<LeftRail />
		</div>
	{/if}
	<main id="main" tabindex="-1" class="pv-canvas"></main>
	{#if ready}
		<DesktopUpdatesDialog />
	{/if}

	{#if !clean}
		<div class="pv-toolbar" aria-label="Preview controls">
			<Segmented
				options={[
					{ value: 'dialog', label: 'Dialog' },
					{ value: 'shell', label: 'Shell' }
				]}
				value={view}
				name="du-view"
				label="View"
				size="sm"
				onchange={setView}
			/>
			<select
				class="hk-input pv-select"
				aria-label="State"
				value={scenario}
				onchange={(e) => show(e.currentTarget.value as Scenario)}
			>
				{#each SCENARIOS as name (name)}
					<option value={name}>{name}</option>
				{/each}
			</select>
			<Segmented
				options={[
					{ value: 'light', label: 'Light' },
					{ value: 'dark', label: 'Dark' }
				]}
				value={shade}
				name="du-theme"
				label="Theme"
				size="sm"
				onchange={(next: 'light' | 'dark') => (shade = next)}
			/>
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
	.pv-rail {
		display: flex;
		flex: none;
		width: var(--ws-rail-w);
		min-height: 0;
	}
	.pv-canvas {
		flex: 1 1 auto;
		min-width: 0;
		background: var(--ws-canvas-bg);
	}
	.pv-toolbar {
		position: fixed;
		bottom: var(--hk-s4);
		left: calc(var(--ws-rail-w) + var(--hk-s4));
		z-index: 10;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
		max-width: calc(100vw - var(--ws-rail-w) - 2 * var(--hk-s4));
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
	/* Below 768px the Workspace draws no rail, so neither does this. */
	@media (max-width: 767.98px) {
		.pv-rail {
			display: none;
		}
		.pv-toolbar {
			left: var(--hk-s4);
			max-width: calc(100vw - 2 * var(--hk-s4));
		}
	}
</style>
