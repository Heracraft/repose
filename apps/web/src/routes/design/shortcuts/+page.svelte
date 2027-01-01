<script lang="ts">
	// Workspace settings inside the real Workspace shell, on a sample host: the
	// rail, the header, the settings in the centre, the shortcuts dialog. Dev
	// only (+page.ts). The keys are the ones in this browser's storage; the
	// machines and threads are samples and nothing syncs.
	//   ?view=settings | composer-settings | dialog | composer   (default settings)
	//   ?theme=light | dark                                      (this view only, not stored)
	// view=composer is the composer's Steer / Send next control alone, with the
	// options ComposerBar gives it while a turn runs and a draft is typed.
	import '$lib/workspace/workspace.css';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import {
		registerWorkspaceHost,
		resetWorkspaceHost,
		webHost,
		type WorkspaceHost
	} from '$lib/workspace/host';
	import SegmentedControl from '$lib/workspace/components/shell/SegmentedControl.svelte';
	import WorkspaceShell from '$lib/workspace/components/shell/WorkspaceShell.svelte';
	import { formatShortcutCompact } from '$lib/workspace/shortcutCatalog';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { bindWorkspaceShortcuts } from '$lib/workspace/shortcuts';
	import { shortcutsDialog } from '$lib/workspace/shortcutsDialog.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import type { Machine, ThreadSummary } from '$lib/workspace/types';
	import { theme } from '$lib/theme.svelte';

	const query = page.url.searchParams;
	const asked = query.get('view');
	const view =
		asked === 'dialog' || asked === 'composer' || asked === 'composer-settings'
			? asked
			: 'settings';
	const forcedTheme = query.get('theme');

	let ready = $state(false);

	// ComposerBar's hint: Enter sends the picked follow-up, the other side names its key.
	let picked = $state<'steer' | 'queue' | null>(null);
	let followUp = $derived(picked ?? shortcutPrefs.defaultFollowUp);
	let altHint = $derived(formatShortcutCompact(shortcutPrefs.primaryCombo('send-alternate') ?? ''));

	// ---- The sample host: two machines and three threads, answered from here. ----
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
		status: ThreadSummary['status']
	): ThreadSummary => ({
		id,
		machine: slug,
		title,
		agent: 'claude',
		model: 'claude-fable-5-2',
		worktree: '',
		branch: 'main',
		access_mode: 'full',
		bucket: status === 'working' ? 'active' : 'ready',
		status,
		pinned: false,
		settled: false,
		diff_additions: 0,
		diff_deletions: 0,
		turn_count: 3,
		context_tokens: 0,
		output_tokens: 0,
		updated_at: now
	});
	const machines = [machine('acme-api', 'running', 2), machine('acme-web', 'running', 1)];
	const threads = [
		thread('t1', 'acme-api', 'Rate limit the webhook route', 'working'),
		thread('t2', 'acme-api', 'Fix flaky invoice test', 'idle'),
		thread('t3', 'acme-web', 'Settings page for teams', 'idle')
	];
	const sampleHost: WorkspaceHost = {
		...webHost,
		previewTarget: 'local',
		transport: {
			initialMode: () => 'local',
			workspaceStateSyncEnabled: () => false,
			usesCloudMachineReachability: () => true,
			api: {
				getHealth: async () => ({ ok: true, mode: 'local', local_machine: '', preview_origin: '' }),
				getFleet: async () => ({ machines, needs_you_count: 0, active_count: 1 }),
				refreshWorkspace: async () => ({ ok: true, machines, threads }),
				listThreads: async () => ({ threads }),
				connectEvents: () => ({ close() {} })
			}
		} as WorkspaceHost['transport'],
		isRemoteMachineReachable: () => false
	};

	onMount(() => {
		const root = document.documentElement;
		if (forcedTheme === 'light' || forcedTheme === 'dark') root.dataset.theme = forcedTheme;
		const restoreTheme = () => {
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
		if (view === 'composer') return restoreTheme;

		registerWorkspaceHost(sampleHost);
		const unbind = bindWorkspaceShortcuts({ terminal: terminalPanel, help: shortcutsDialog });
		void workspaceStore.init().finally(() => {
			ready = true;
			if (view === 'dialog') shortcutsDialog.show();
			else workspaceStore.openSettings(view === 'composer-settings' ? 'composer' : 'shortcuts');
		});
		return () => {
			unbind();
			resetWorkspaceHost();
			restoreTheme();
		};
	});
</script>

<svelte:head><title>Workspace settings · Design · repose</title></svelte:head>

{#if view === 'composer'}
	<div class="hk ws-root pv pv--centre">
		<SegmentedControl
			options={[
				{
					value: 'steer' as const,
					label: 'Steer',
					keys: followUp === 'queue' ? altHint || undefined : undefined
				},
				{
					value: 'queue' as const,
					label: 'Send next',
					keys: followUp === 'queue' ? undefined : altHint || undefined
				}
			]}
			value={followUp}
			ariaLabel="Follow-up mode"
			role="group"
			size="xs"
			onchange={(next) => (picked = next)}
		/>
	</div>
{:else}
	<div class="hk ws-root pv" data-ready={ready}>
		<main id="main" tabindex="-1" class="pv-main">
			{#if ready}
				<WorkspaceShell />
			{/if}
		</main>
	</div>
{/if}

<style>
	/* Over the site header the root layout draws for every route but /workspace. */
	.pv {
		position: fixed;
		inset: 0;
		z-index: 1000;
		background: var(--ws-root-bg);
	}
	.pv--centre {
		display: grid;
		place-items: center;
	}
	.pv-main {
		width: 100%;
		height: 100%;
		overflow: hidden;
	}
</style>
