<!--
  The canvas with an account and no machine. One button opens the New machine
  dialog, which starts a free trial, clones a repository or makes a blank
  machine with no terminal. Bringing a folder from a terminal is the second
  path, closed until asked for: its commands name no `cd`, the run command's
  note says where it runs (onboarding.ts). Repose Desktop is already signed in
  for the CLI (they share the keychain), so it leaves `repose login` out.
-->
<script lang="ts">
	import Disclosure from '$lib/components/Disclosure.svelte';
	import type { TrialOffer } from '$lib/components/projects/startOptions';
	import { cliStartCommands } from '$lib/components/project/onboarding';
	import CommandList from '$lib/hk/CommandList.svelte';
	import { workspaceDashboardLink } from '$lib/workspace/dashboardLink';
	import { workspaceStore } from '$lib/workspace/store.svelte';

	let {
		trial = 'none',
		trialDays = 7,
		signedInCli = false,
		loadError = null,
		onOpenSetupGuide
	}: {
		/** What the free trial offers this account (startOptions.ts). */
		trial?: TrialOffer;
		trialDays?: number;
		/** The host signed the CLI in already: the commands skip `repose login`. */
		signedInCli?: boolean;
		/** The machines did not load: the screen says that, and claims nothing about how many there are. */
		loadError?: string | null;
		onOpenSetupGuide?: () => void;
	} = $props();

	let open = $state(false);

	// A retry clears the store's error before it knows the answer: the screen holds
	// the last one until then, and never says "no machines" on a guess.
	let retrying = $state(false);
	let heldError = $state<string | null>(null);

	async function retry(): Promise<void> {
		if (retrying) return;
		heldError = loadError;
		retrying = true;
		try {
			await workspaceStore.init();
		} finally {
			retrying = false;
		}
	}

	let commands = $derived(cliStartCommands(signedInCli));
</script>

{#if loadError || retrying}
	<div class="ws-onb" data-testid="ws-start-load-error">
		<div class="ws-onb-col">
			<h2 class="ws-onb-title">We could not load your machines</h2>
			<p class="ws-onb-say" role="alert">{loadError ?? heldError}</p>
			<div class="ws-onb-actions">
				<button
					type="button"
					class="hk-btn-secondary"
					aria-disabled={retrying ? 'true' : undefined}
					onclick={() => void retry()}>{retrying ? 'Trying…' : 'Try again'}</button
				>
			</div>
		</div>
	</div>
{:else}
	<div class="ws-onb" data-testid="ws-locked-composer">
		<div class="ws-onb-col">
			<h2 class="ws-onb-title">You have no machines yet</h2>
			<p class="ws-onb-say">
				Run your agents on a Linux computer that stays on after you close your laptop.
			</p>
			<div class="ws-onb-actions">
				<button
					type="button"
					class="hk-btn"
					data-testid="ws-start-create-machine"
					onclick={() => (workspaceStore.newMachineModalOpen = true)}>New machine</button
				>
			</div>
			{#if trial === 'start'}
				<p class="ws-onb-note" data-testid="ws-setup-trial-ready">
					You get {trialDays} days free, no card.
				</p>
			{:else if trial === 'github'}
				<a
					class="ws-onb-note"
					data-testid="ws-setup-github-trial"
					{...workspaceDashboardLink('/connectors/connect/github', '?return=/workspace')}
					>No card? Connect GitHub for a free trial</a
				>
			{/if}

			<div class="smv-cli">
				<Disclosure
					bind:open
					label="Or bring a project from your terminal"
					testid="ws-start-cli-toggle"
				>
					<div class="smv-cli-body" data-testid="ws-start-cli">
						<CommandList label="Bring a project from your terminal" compact {commands} />
						{#if onOpenSetupGuide}
							<button
								type="button"
								class="smv-guide ws-interactive"
								data-testid="ws-start-walkthrough"
								onclick={onOpenSetupGuide}>Show walkthrough</button
							>
						{/if}
					</div>
				</Disclosure>
			</div>
		</div>
	</div>
{/if}

<style>
	.smv-cli {
		width: 100%;
		margin-top: 36px;
	}
	.smv-cli-body {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		gap: 8px;
		text-align: left;
	}
	.smv-guide {
		align-self: flex-start;
		margin-top: 4px;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.smv-guide:hover {
		color: var(--ws-ink);
	}
</style>
