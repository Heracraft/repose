<!--
  New project on an account with no plan, no trial and no online host of
  its own: the ways to start, before any field is filled in. POST /projects
  would answer 402 after the whole form (user feedback, 2026-12).

  The free trial leads when the account can take it: start it here, or
  connect GitHub first when the api has no GitHub identity to check. A
  Cloud plan and your own hardware follow. The dialog has no footer: each
  row carries its own action.
-->
<script lang="ts">
	import { resolve } from '$app/paths';
	import { billingActivateCloudTrial } from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { billingStore } from '$lib/billing.svelte';
	import type { CloudTrialStatus } from '$lib/api/types';
	import Dialog from '$lib/components/Dialog.svelte';
	import { trialOffer } from './startOptions';

	let {
		open = false,
		cloudTrial,
		ownTrialDays = 0,
		waitingHost,
		returnPath = '/projects',
		onstarted,
		onclose
	}: {
		open: boolean;
		/** GET /me's billing.cloud_trial. */
		cloudTrial?: CloudTrialStatus | null;
		/** The Own hardware trial's days while it is unused; 0 leaves the figure out. */
		ownTrialDays?: number;
		/** A host of yours that has not joined yet, by name: the row says so. */
		waitingHost?: string;
		/** Where GitHub connector auth returns after completing. */
		returnPath?: string;
		/** The trial started and the plan was read again: open the form. */
		onstarted: () => void;
		onclose: () => void;
	} = $props();

	let offer = $derived(trialOffer(cloudTrial));
	let starting = $state(false);

	async function start() {
		if (starting) return;
		starting = true;
		try {
			await billingActivateCloudTrial();
			await billingStore.refresh({ maxAge: 0 });
			onstarted();
		} catch (err) {
			toastApiError(err, 'Could not start the free trial.');
			// The refusal may have changed what the account can take.
			await billingStore.refresh({ maxAge: 0 }).catch(() => {});
		} finally {
			starting = false;
		}
	}
</script>

<Dialog {open} title="Choose how to start" size="md" testid="no-plan-start-dialog" {onclose}>
	<ul class="opts">
		{#if offer === 'start' && cloudTrial}
			<li class="opt" data-testid="start-option-trial">
				<span class="what">
					<span class="name">Free trial</span>
					<span class="note">{cloudTrial.days} days free, no card.</span>
				</span>
				<button
					type="button"
					class="hk-btn hk-btn-sm"
					data-autofocus
					data-testid="no-plan-start-trial"
					aria-disabled={starting ? 'true' : undefined}
					onclick={start}
					>{starting ? 'Starting trial…' : `Start ${cloudTrial.days}-day free trial`}</button
				>
			</li>
		{:else if offer === 'github'}
			<li class="opt" data-testid="start-option-github">
				<span class="what">
					<span class="name">Free trial</span>
					<span class="note">No card when your GitHub account qualifies.</span>
				</span>
				<!-- eslint-disable svelte/no-navigation-without-resolve -- starts with resolve() -->
				<a
					class="hk-btn hk-btn-sm"
					data-autofocus
					data-testid="no-plan-connect-github"
					href={`${resolve('/connectors/connect/[kind]', { kind: 'github' })}?return=${encodeURIComponent(returnPath)}`}
					>Connect GitHub for a free trial</a
				>
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			</li>
		{/if}
		<li class="opt" data-testid="start-option-plan">
			<span class="what">
				<span class="name">repose's servers</span>
				<span class="note">Pick a plan and pay by card.</span>
			</span>
			<a
				class={offer === 'start' || offer === 'github'
					? 'hk-btn-secondary hk-btn-sm'
					: 'hk-btn hk-btn-sm'}
				data-testid="no-plan-choose-plan"
				href={resolve('/billing')}>Choose a Cloud plan</a
			>
		</li>
		<li class="opt" data-testid="start-option-own">
			<span class="what">
				<span class="name">Your own hardware</span>
				<span class="note"
					>{#if waitingHost}Your host {waitingHost} has not joined yet. Run the join command on that machine.{:else}Linux
						x86 box or Mac mini you own{ownTrialDays > 0 ? `, ${ownTrialDays} days free` : ''}.{/if}</span
				>
			</span>
			<a class="hk-btn-secondary hk-btn-sm" data-testid="no-plan-add-host" href={resolve('/hosts')}
				>{waitingHost ? 'Open Hosts' : 'Add your own hardware'}</a
			>
		</li>
	</ul>
</Dialog>

<style>
	.opts {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.opt {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s4);
		padding-block: var(--hk-s3);
	}
	.opt + .opt {
		border-top: 1px solid var(--hk-hairline);
	}
	.opt:first-child {
		padding-top: 0;
	}
	.opt:last-child {
		padding-bottom: 0;
	}
	.what {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s1);
		min-width: 0;
	}
	.name {
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.note {
		font-size: 0.8125rem;
		line-height: 1.45;
		color: var(--hk-text-3);
	}
	.opt > a,
	.opt > button {
		flex: none;
	}
	@media (max-width: 479.98px) {
		.opt {
			flex-direction: column;
			align-items: flex-start;
			gap: var(--hk-s2);
		}
	}
</style>
