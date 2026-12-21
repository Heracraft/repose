<script lang="ts">
	// Every agent login surface with sample data, no machine behind it. Dev
	// only (+page.ts). The query fixes what a screenshot shows:
	//   ?dialog=<state>      opens the login dialog in that state (samples.ts)
	//   ?agent=claude|codex|agy   the dialog's agent (default claude)
	//   ?theme=light|dark    this view only, not stored
	//   ?chrome=clean        no dev toolbar
	// The dialog is modal and the page sits under it: close it to reach the
	// rows, the turn cards and the start-screen step.
	import '$lib/workspace/workspace.css';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import ThemeSwitch from '$lib/components/ThemeSwitch.svelte';
	import { theme } from '$lib/theme.svelte';
	import { loginChoices } from '$lib/workspace/agentLogins';
	import type { AgentKind } from '$lib/workspace/types';
	import AgentLoginDialogView from '$lib/workspace/components/logins/AgentLoginDialogView.svelte';
	import AgentLoginsSection from '$lib/workspace/components/logins/AgentLoginsSection.svelte';
	import StartLoginStep from '$lib/workspace/components/logins/StartLoginStep.svelte';
	import TurnLoginCard from '$lib/workspace/components/logins/TurnLoginCard.svelte';
	import {
		DIALOG_AGENTS,
		DIALOG_STATES,
		dialogSample,
		freshAgents,
		mixedAgents,
		parseAgent,
		parseDialogState,
		unknownAgents,
		type DialogState
	} from './samples';

	const query = page.url.searchParams;
	const clean = query.get('chrome') === 'clean';
	const now = Date.now();

	let agent = $state<AgentKind>(parseAgent(query.get('agent')) ?? 'claude');
	let dialogState = $state<DialogState>(parseDialogState(query.get('dialog')) ?? 'awaiting');
	let open = $state(query.has('dialog'));
	let said = $state('');

	let sample = $derived(dialogSample(agent, dialogState, now));
	let label = $derived(dialogSample(agent, 'awaiting', now).entry?.label ?? agent);

	function show(next: DialogState) {
		dialogState = next;
		open = true;
	}

	onMount(() => {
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

<svelte:head><title>Agent login · Design · repose</title></svelte:head>

<div class="hk ws-root al-preview">
	<main id="main" class="al-page" tabindex="-1">
		<section class="al-block" data-shot="rows">
			<h2 class="al-h">Machine inspector, Overview</h2>
			<div class="al-cols">
				<div class="al-inspector" data-shot="rows-mixed">
					<AgentLoginsSection
						agents={mixedAgents(now)}
						secretsHref="/projects/sample/secrets"
						onLogin={(a) => (said = `Log in: ${a}`)}
						onOpenSecrets={() => (said = 'Open secrets')}
					/>
				</div>
				<div class="al-inspector" data-shot="rows-fresh">
					<AgentLoginsSection agents={freshAgents()} onLogin={(a) => (said = `Log in: ${a}`)} />
				</div>
				<div class="al-inspector" data-shot="rows-unknown">
					<AgentLoginsSection agents={unknownAgents()} onLogin={(a) => (said = `Log in: ${a}`)} />
				</div>
			</div>
		</section>

		<section class="al-block" data-shot="turn">
			<h2 class="al-h">Failed turn</h2>
			<div class="al-turn">
				<TurnLoginCard
					agent="claude"
					label="Claude Code"
					last
					loggedIn={false}
					onLogin={() => (said = 'Log in from the turn')}
					onRunAgain={() => {}}
				/>
				<TurnLoginCard
					agent="agy"
					label="Antigravity CLI"
					last
					loggedIn
					canRunAgain
					onLogin={() => {}}
					onRunAgain={() => (said = 'Rerun')}
				/>
				<TurnLoginCard
					agent="codex"
					label="Codex"
					last
					inProgress
					loggedIn={false}
					onLogin={() => (said = 'Continue')}
					onRunAgain={() => {}}
				/>
				<TurnLoginCard
					agent="codex"
					label="Codex"
					loggedIn
					onLogin={() => {}}
					onRunAgain={() => {}}
				/>
			</div>
		</section>

		<section class="al-block" data-shot="start">
			<h2 class="al-h">Start screen</h2>
			<div class="al-turn">
				<StartLoginStep
					choices={loginChoices(freshAgents())}
					onLogin={(a) => (said = `Log in: ${a}`)}
				/>
				<StartLoginStep
					choices={loginChoices(freshAgents()).slice(0, 1)}
					onLogin={(a) => (said = `Log in: ${a}`)}
				/>
			</div>
		</section>

		<p class="al-said" aria-live="polite">{said}</p>
	</main>

	<AgentLoginDialogView
		{open}
		entry={sample.entry}
		{label}
		pending={sample.pending}
		requestError={sample.requestError}
		{now}
		onopenpage={() => (said = 'Open the sign-in page')}
		onsubmitcode={() => show('checking')}
		onretry={() => show('awaiting')}
		oncancel={() => {
			said = 'Cancel the attempt';
			open = false;
		}}
		onclose={() => (open = false)}
	/>

	{#if !clean}
		<div class="al-toolbar" aria-label="Preview controls">
			<label>
				<span>Agent</span>
				<select class="hk-select" bind:value={agent}>
					{#each DIALOG_AGENTS as a (a)}<option value={a}>{a}</option>{/each}
				</select>
			</label>
			<label>
				<span>Dialog</span>
				<select class="hk-select" bind:value={dialogState}>
					{#each DIALOG_STATES as s (s)}<option value={s}>{s}</option>{/each}
				</select>
			</label>
			<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={() => (open = true)}
				>Open dialog</button
			>
			<ThemeSwitch variant="icons" />
		</div>
	{/if}
</div>

<style>
	/* Workspace takes the whole window and never scrolls its page; the
	   preview scrolls inside it. */
	.al-preview {
		height: 100dvh;
		overflow-y: auto;
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
	}
	.al-page {
		outline: none;
		display: flex;
		flex-direction: column;
		gap: 32px;
		max-width: 1180px;
		margin: 0 auto;
		padding: 24px 16px 120px;
	}
	.al-block {
		display: flex;
		flex-direction: column;
		gap: 12px;
		min-width: 0;
	}
	.al-h {
		margin: 0;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.al-cols {
		display: flex;
		flex-wrap: wrap;
		gap: 24px;
	}
	/* The machine inspector's pane: 16px gutters on its rail surface. */
	.al-inspector {
		width: 340px;
		max-width: 100%;
		padding: 12px 16px 16px;
		border-radius: var(--ws-radius-md);
		background: var(--ws-rail-bg);
	}
	/* The chat column's measure. */
	.al-turn {
		display: flex;
		flex-direction: column;
		gap: 12px;
		width: 660px;
		max-width: 100%;
	}
	.al-said {
		min-height: 1.25rem;
		margin: 0;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.al-toolbar {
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
		font-size: 0.8125rem;
	}
	.al-toolbar label {
		display: inline-flex;
		align-items: center;
		gap: var(--hk-s2);
	}
</style>
