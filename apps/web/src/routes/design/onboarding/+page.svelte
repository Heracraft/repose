<script lang="ts">
	// The onboarding overlay over a sample project's Overview, open from the
	// first frame. Dev only (+page.ts). The query fixes what a screenshot
	// shows:
	//   ?mode=walkthrough | workspace-nudge | workspace-first   (default walkthrough)
	//   ?step=0 | 1 | 2                       (default 0)
	//   ?trial=1                              workspace-first with its GitHub trial link too
	//   ?theme=light | dark                   (this view only, not stored)
	//   ?chrome=clean                         (no dev toolbar)
	// The walkthrough is modal and the toolbar sits under it: close it to
	// use the toolbar, and a mode or Reopen opens it again. The nudge is a
	// corner card and leaves the toolbar in reach.
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import PageShell from '$lib/components/PageShell.svelte';
	import ThemeSwitch from '$lib/components/ThemeSwitch.svelte';
	import Segmented from '$lib/hk/Segmented.svelte';
	import CommandList from '$lib/hk/CommandList.svelte';
	import AgentsCard from '$lib/components/project/AgentsCard.svelte';
	import MachineCard from '$lib/components/project/MachineCard.svelte';
	import DetailsList from '$lib/components/project/DetailsList.svelte';
	import OnboardingOverlay from '$lib/components/project/OnboardingOverlay.svelte';
	import { parseDesktopOs } from '$lib/desktopDownload';
	import {
		initialStep,
		parseMode,
		parseStep,
		type OnboardingMode,
		type OnboardingStep
	} from '$lib/components/project/onboarding';
	import { theme } from '$lib/theme.svelte';
	import type { Project } from '$lib/api/types';

	const GIB = 1024 * 1024 * 1024;
	const query = page.url.searchParams;

	let mode = $state<OnboardingMode>(parseMode(query.get('mode')) ?? 'walkthrough');
	let step = $state<OnboardingStep>(parseStep(query.get('step')) ?? 0);
	let said = $state('');
	let open = $state(false);
	const clean = query.get('chrome') === 'clean';

	/** A machine as each mode finds it: untouched, or with a CLI attached and an agent at work. */
	let project = $derived<Project>({
		id: '0190f3a2-7c1e-7b2a-9d4e-acme00000001',
		name: 'acme-api',
		slug: 'acme-api',
		remote_url: 'https://github.com/acme/acme-api',
		class: 'large',
		state: 'running',
		agent_default: 'claude',
		hold_base_updates: false,
		base_version: '2026.12.2',
		config_revision_id: 'rev-1',
		volume_bytes: 40 * GIB,
		root_used_bytes: 9 * GIB,
		root_size_bytes: 40 * GIB,
		mem_used_bytes: 3 * GIB,
		created_at: new Date(Date.now() - 4 * 60_000).toISOString(),
		started_at: new Date(Date.now() - 3 * 60_000).toISOString(),
		cost_today_cents: 0,
		cost_month_cents: 0,
		guest_runtime: 'erofs',
		multiplexer: 'tmux',
		checkout: mode === 'workspace-nudge' ? 'acme-api' : null,
		signals: {
			ssh_sessions: mode === 'workspace-nudge' ? 1 : 0,
			tmux_clients: mode === 'workspace-nudge' ? 1 : 0,
			agents:
				mode === 'workspace-nudge'
					? [
							{
								agent: 'claude',
								window: 'claude',
								state: 'working',
								started_at: new Date(Date.now() - 2 * 60_000).toISOString()
							}
						]
					: []
		}
	});

	function show(next: OnboardingMode) {
		mode = next;
		open = true;
	}

	onMount(() => {
		if (!query.has('step')) step = initialStep();
		open = true;
		const forced = query.get('theme');
		if (forced !== 'light' && forced !== 'dark') return;
		const root = document.documentElement;
		root.dataset.theme = forced;
		return () => {
			if (theme.choice === 'system') delete root.dataset.theme;
			else root.dataset.theme = theme.choice;
		};
	});
</script>

<svelte:head><title>Onboarding · Design · repose</title></svelte:head>

<div class="dash">
	<PageShell title={project.slug} crumbs={[{ label: 'Projects' }]}>
		{#snippet action()}
			<button type="button" class="hk-btn-secondary hk-btn-sm">Stop</button>
		{/snippet}

		<div class="hk-split">
			<div class="main">
				<section class="hk-section lead" aria-labelledby="ob-messages">
					<div class="hk-section-head"><h2 id="ob-messages" class="hk-h2-app">Messages</h2></div>
					<p class="hk-empty-row">You have sent no messages to this machine.</p>
				</section>
				<div class="hk-well">
					<section class="hk-section" aria-labelledby="ob-events">
						<div class="hk-section-head">
							<h2 id="ob-events" class="hk-h2-app">Latest events</h2>
						</div>
						<ul class="events">
							<li><time>12:04</time><span>running</span><span>The machine started.</span></li>
							<li><time>12:03</time><span>starting</span><span>You created acme-api.</span></li>
						</ul>
					</section>
				</div>
			</div>

			<aside class="hk-aside" aria-label="Machine and connection">
				<div class="hk-well">
					{#if project.signals?.agents.length}
						<AgentsCard agents={project.signals.agents} signals={project.signals} />
					{/if}
					<MachineCard
						{project}
						memUsed={project.mem_used_bytes}
						memTotal={16 * GIB}
						egressGb={0.2}
						onresizetoggle={() => {}}
					/>
					<section class="hk-section" aria-labelledby="ob-connect">
						<div class="hk-section-head">
							<h2 id="ob-connect" class="hk-h2-app">Connect</h2>
							<button
								type="button"
								class="hk-link hk-link--solo guide"
								onclick={() => (open = true)}>Guide</button
							>
						</div>
						<CommandList
							label="Connect"
							compact
							commands={[
								{ command: `repose attach ${project.slug}`, what: 'the repose attach command' },
								{ command: `ssh ${project.slug}.repose`, what: 'the ssh command' },
								{ command: `repose code ${project.slug}`, what: 'the repose code command' }
							]}
						/>
					</section>
					<DetailsList {project} />
				</div>
			</aside>
		</div>
	</PageShell>
</div>

<OnboardingOverlay
	bind:open
	{mode}
	bind:step
	slug={project.slug}
	desktopOs={parseDesktopOs(query.get('os'))}
	secondaryLabel={query.has('trial') ? 'Connect GitHub for a free trial' : undefined}
	secondaryHref={query.has('trial') ? '/connectors/connect/github?return=/workspace' : undefined}
	onquickstart={() => (said = 'Open the new machine form')}
	onclose={() => {}}
/>

{#if !clean}
	<div class="toolbar" aria-label="Preview controls">
		<Segmented
			options={[
				{ value: 'walkthrough', label: 'Walkthrough' },
				{ value: 'workspace-nudge', label: 'Post-CLI Nudge' },
				{ value: 'workspace-first', label: 'Workspace first' }
			]}
			value={mode}
			name="ob-mode"
			label="Mode"
			size="sm"
			onchange={show}
		/>
		{#if said}<span class="said">{said}</span>{/if}
		<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={() => (open = true)}
			>Reopen</button
		>
		<ThemeSwitch variant="icons" />
	</div>
{/if}

<style>
	/* The dashboard's own container, so hk-split lays out as it does there. */
	.dash {
		container: dash / inline-size;
	}
	.main {
		display: grid;
		gap: var(--hk-split-gap);
		min-width: 0;
	}
	.lead {
		margin-top: 0;
	}
	@media (min-width: 640px) {
		.lead {
			padding-top: var(--hk-s6);
		}
	}
	.events {
		margin: 0;
		padding: 0;
		list-style: none;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.events li {
		display: grid;
		grid-template-columns: 3rem 5rem minmax(0, 1fr);
		gap: var(--hk-s3);
		padding-block: var(--hk-s3);
	}
	.events li + li {
		border-top: 1px solid var(--hk-hairline);
	}
	.events time {
		font-variant-numeric: tabular-nums;
		color: var(--hk-text-3);
	}
	.guide {
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		font-size: 0.8125rem;
		cursor: pointer;
	}
	.said {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.toolbar {
		position: fixed;
		bottom: var(--hk-s4);
		left: var(--hk-s4);
		z-index: 10;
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
</style>
