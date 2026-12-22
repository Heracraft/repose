<!--
  How much each agent's account has left, as the agents last said
  (docs/interfaces/workspace-usage-limits.md, "Accounts"). It sits in the
  agent picker, where the choice of agent is made, and asks for a fresh read
  each time it opens. Agents that have said nothing have no row.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import { usageAge, usageRows } from '$lib/workspace/usageLimits';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';

	let { machine }: { machine: string | undefined } = $props();

	let accounts = $derived(usageAccounts.list(machine));
	let now = $derived(usageAccounts.now(machine, workspaceStore.nowMs));
	let rows = $derived(usageRows(accounts, now));
	let shown = $derived(accounts.filter((a) => rows.some((r) => r.agent === a.agent)));
	let age = $derived(usageAge(shown, now));

	onMount(() => {
		void usageAccounts.refresh(machine);
	});
</script>

{#if rows.length > 0}
	<div class="aul" role="group" aria-label="Usage limits" data-testid="account-usage">
		{#each rows as row (row.key)}
			<div class="aul-acct">
				<span class="aul-name">
					<AgentBrandIcon kind={row.agent} size={13} />
					<span class="aul-name-text" title={row.name}>{row.name}</span>
				</span>
				<ul class="aul-lines">
					{#each row.lines as line (line.label)}
						<li class="aul-line" class:is-stopped={line.stopped}>
							<span class="aul-label">{line.label}</span>
							<span class="aul-used ws-tabular">{line.used}</span>
							<span class="aul-note ws-tabular">{line.note}</span>
						</li>
					{/each}
				</ul>
			</div>
		{/each}
		{#if age}
			<!-- The age moves when the read that opening started comes back: nothing else to say. -->
			<p class="aul-age ws-tabular">Last read {age}</p>
		{/if}
	</div>
{/if}

<style>
	.aul {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px;
		border-top: 1px solid var(--ws-border);
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		flex: none;
	}
	.aul-acct {
		display: grid;
		grid-template-columns: minmax(0, 104px) minmax(0, 1fr);
		gap: 0 10px;
		align-items: start;
	}
	.aul-name {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		color: var(--ws-ink);
	}
	.aul-name :global(svg) {
		flex: none;
	}
	.aul-name-text {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.aul-lines {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin: 0;
		padding: 0;
		list-style: none;
		min-width: 0;
	}
	.aul-line {
		display: grid;
		grid-template-columns: minmax(0, 84px) 36px minmax(0, 1fr);
		gap: 0 8px;
		min-width: 0;
	}
	.aul-label {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.aul-used {
		text-align: right;
		color: var(--ws-ink);
	}
	.aul-note {
		color: var(--ws-ink-3);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.aul-line.is-stopped .aul-note {
		color: var(--ws-status-approval);
	}
	.aul-age {
		margin: 0;
		color: var(--ws-ink-3);
		text-align: right;
	}
</style>
