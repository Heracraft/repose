<!--
  The connector grant ask as Workspace's ApprovalCard draws it
  (workspace/components/canvas/ApprovalCard.svelte): the connector, the
  scopes the agent asks for, its reason, how long, Deny and Allow. It
  works: pick a length, allow or deny, and the card settles into the
  thread's one-line record ("Allowed cloudflare (pages:edit · 1h)").
  The state is the caller's, so the same ask on the desktop thread and on
  the phone settles in both at once.
-->
<script lang="ts" module>
	export type GrantStatus = 'pending' | 'granted' | 'denied';
</script>

<script lang="ts">
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import Ico from './Ico.svelte';

	let {
		connector,
		scopes,
		reason,
		status = $bindable('pending'),
		hours = $bindable(1),
		keys = true,
		stacked = false
	}: {
		connector: string;
		scopes: string[];
		reason?: string;
		status?: GrantStatus;
		hours?: number;
		/** Show the keyboard hints beside Deny and Allow. */
		keys?: boolean;
		/** The phone's layout: the buttons under the length, full width. */
		stacked?: boolean;
	} = $props();

	const LENGTHS = [1, 4, 8];
</script>

{#if status === 'pending'}
	<div class="gc us-card" class:stacked role="group" aria-label="Access request for {connector}">
		<p class="gc-head">
			<span class="gc-mark"><ProviderIcon kind={connector} size={14} /></span>
			<b>{connector}</b>
		</p>
		<p class="gc-scopes">
			{#each scopes as s (s)}<span class="us-chip">{s}</span>{/each}
		</p>
		{#if reason}<p class="gc-reason">{reason}</p>{/if}
		<div class="gc-foot">
			<div class="us-seg" role="group" aria-label="How long the grant lasts">
				{#each LENGTHS as h (h)}
					<button type="button" aria-pressed={hours === h} onclick={() => (hours = h)}>{h}h</button>
				{/each}
			</div>
			<span class="gc-acts">
				<button type="button" class="us-btn" onclick={() => (status = 'denied')}
					>Deny{#if keys}<span class="us-kbd">Alt+N</span>{/if}</button
				>
				<button type="button" class="us-btn us-btn--primary" onclick={() => (status = 'granted')}
					>Allow{#if keys}<span class="us-kbd">Alt+Y</span>{/if}</button
				>
			</span>
		</div>
	</div>
{:else}
	<p class="gc-settled" class:denied={status === 'denied'}>
		<Ico name={status === 'granted' ? 'check' : 'x'} size={13} />
		<span
			>{status === 'granted' ? 'Allowed' : 'Denied'}
			<span class="us-mono">{connector}</span>
			<span class="us-mono us-dim"
				>({scopes.join(', ')}{status === 'granted' ? ` · ${hours}h` : ''})</span
			></span
		>
	</p>
{/if}

<style>
	.gc {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
		min-width: 0;
		padding: 0.75rem;
	}
	.gc-head {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		font-size: 0.8125rem;
	}
	.gc-head b {
		font-weight: 600;
	}
	.gc-mark {
		display: grid;
		place-items: center;
		color: var(--us-ink-2);
	}
	.gc-scopes {
		display: flex;
		flex-wrap: wrap;
		gap: 0.3rem;
	}
	.gc-reason {
		color: var(--us-ink-2);
		text-wrap: pretty;
	}
	.gc-foot {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		margin-top: 0.125rem;
	}
	.gc-acts {
		display: flex;
		gap: 0.375rem;
	}
	.stacked .gc-foot {
		flex-direction: column;
		align-items: stretch;
	}
	.stacked .gc-foot :global(.us-seg) {
		align-self: flex-start;
	}
	.stacked .gc-acts > :global(.us-btn) {
		flex: 1;
		height: 2rem;
	}
	.gc-settled {
		display: flex;
		align-items: flex-start;
		gap: 0.4rem;
		margin: 0;
		font-size: 0.78125rem;
		line-height: 1.25rem;
		color: var(--us-ink-2);
	}
	.gc-settled :global(.ico) {
		margin-top: 0.22rem;
		color: var(--us-ink);
	}
	.gc-settled.denied :global(.ico) {
		color: var(--us-ink-3);
	}
	.gc-settled :global(.us-mono) {
		overflow-wrap: anywhere;
	}
</style>
