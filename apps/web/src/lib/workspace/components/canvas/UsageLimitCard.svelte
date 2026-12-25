<!--
  A turn that a usage limit ended: which limit and what comes next, in place
  of the agent's raw error (docs/interfaces/workspace-usage-limits.md).
-->
<script lang="ts">
	import ActionMenu from '$lib/components/ActionMenu.svelte';
	import type { HoldAction, HoldView } from '$lib/workspace/usageLimits';
	import type { AgentKind } from '$lib/workspace/types';
	import TurnActionCard from './TurnActionCard.svelte';

	let {
		view,
		agent,
		last = false,
		busy = false,
		onAction,
		onShowUsage
	}: {
		view: HoldView;
		agent: AgentKind;
		last?: boolean;
		busy?: boolean;
		onAction: (action: HoldAction) => void;
		onShowUsage?: () => void;
	} = $props();

	let waitsForPerson = $derived(view.state !== 'continues');
	let menuItems = $derived(view.menu.map((a) => ({ label: a.label, onclick: () => onAction(a) })));
</script>

<TurnActionCard
	{agent}
	{last}
	attention={waitsForPerson}
	compactActions={view.inline.length === 0}
	testId="usage-limit-card"
	state={view.state}
	pastText={view.say}
	onMarkClick={onShowUsage}
	markAriaLabel="Show usage limits"
>
	{#snippet message()}
		<span class="ws-tabular">{view.say}</span>
	{/snippet}
	{#snippet actions()}
		{#if view.inline.length > 0 || view.menu.length > 0}
			{#each view.inline as action (action.id + (action.agent ?? ''))}
				<button
					type="button"
					class="tac-btn ws-interactive"
					class:tac-btn--quiet={!action.primary}
					data-action={action.id}
					disabled={busy}
					aria-busy={busy ? 'true' : undefined}
					onclick={() => onAction(action)}>{action.label}</button
				>
			{/each}
			{#if menuItems.length > 0}
				<span class="ulc-more" class:is-busy={busy}>
					<ActionMenu label="More ways to continue" items={menuItems} />
				</span>
			{/if}
		{/if}
	{/snippet}
</TurnActionCard>

<style>
	.ulc-more.is-busy {
		opacity: 0.55;
		pointer-events: none;
	}
</style>
