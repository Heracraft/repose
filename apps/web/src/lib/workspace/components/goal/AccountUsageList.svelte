<!--
  How much of the account behind one agent is used, as that agent last said
  (docs/interfaces/workspace-usage-limits.md, "Accounts"), under All goals.
  The agent picker says the same figures in its model rows (I-2648); this is
  the list form the picker had before, kept for All goals, which shows
  accounts and no models.

  One line per set of models that counts together: an agent's one account, or
  each of Antigravity's two. The fullest window speaks, always as "used", the
  ring fills as the context ring beside the composer does. The other windows
  and the exact times wait behind the line.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import { usageAgeMinutes, usageSets, type UsageMeter } from '$lib/workspace/usageLimits';
	import type { AgentKind } from '$lib/workspace/types';

	let {
		machine,
		agent,
		model
	}: {
		machine: string | undefined;
		/** The tab's agent. */
		agent: AgentKind | undefined;
		/** The model under the pointer, or the one that agent would run. */
		model: string | undefined;
	} = $props();

	let accounts = $derived(usageAccounts.list(machine));
	let now = $derived(usageAccounts.now(machine, workspaceStore.nowMs));
	let sets = $derived(usageSets(accounts, agent, model, now));
	let age = $derived.by(() => {
		const mins = usageAgeMinutes(accounts, agent, now);
		if (mins === undefined || mins < 1) return '';
		if (mins < 60) return `${mins} min ago`;
		const hours = Math.floor(mins / 60);
		return hours < 24 ? `${hours} h ago` : `${Math.floor(hours / 24)} d ago`;
	});
	let open = $state(false);

	// Behind the line: every window with its exact time.
	let details = $derived(sets.flatMap((s) => s.meters.map((m) => ({ key: `${s.key}:${m.key}`, text: m.full }))));
	let hasMore = $derived(details.length > sets.length || sets.some((s) => lineReset(s.meters[0]) !== s.meters[0].resetFull));

	/** The exact time in the open only when it matters. */
	function lineReset(m: UsageMeter): string {
		if (m.credits) return '';
		return m.state === 'plenty' ? m.resetShort : m.resetFull;
	}
	function lineSay(m: UsageMeter): string {
		if (m.state === 'stopped') return m.credits ? 'Credits spent' : `${m.name ? `${m.name} limit` : 'Limit'} reached`;
		return `${m.name ? `${m.name} ` : ''}${m.percent}% used`;
	}
	const RING = 2 * Math.PI * 5;
	function ringOffset(m: UsageMeter): number {
		const used = m.state === 'stopped' ? 1 : Math.min(1, (m.percent ?? 0) / 100);
		return RING * (1 - used);
	}

	onMount(() => {
		void usageAccounts.refresh(machine);
	});
</script>

{#if sets.length > 0}
	<div class="aul" data-testid="account-usage">
		<button
			type="button"
			class="aul-lines ws-interactive"
			class:is-static={!hasMore}
			aria-expanded={hasMore ? open : undefined}
			aria-label={`Usage. ${details.map((d) => d.text).join('. ')}`}
			title={details.map((d) => d.text).join('\n')}
			onclick={() => {
				if (hasMore) open = !open;
			}}
			oncontextmenu={(e) => {
				// A long press on a phone: the same as a tap.
				if (!hasMore) return;
				e.preventDefault();
				open = true;
			}}
		>
			{#each sets as set (set.key)}
				{@const m = set.meters[0]}
				{@const reset = lineReset(m)}
				<span class="aul-line" class:is-aside={!set.inPlay} data-state={m.state} data-in-play={set.inPlay}>
					<svg class="aul-ring" viewBox="0 0 14 14" aria-hidden="true">
						<circle class="aul-ring-bg" cx="7" cy="7" r="5" />
						{#if m.state === 'stopped' || (m.percent ?? 0) > 0}
							<circle class="aul-ring-fg" cx="7" cy="7" r="5" stroke-dasharray={RING} stroke-dashoffset={ringOffset(m)} />
						{/if}
					</svg>
					{#if set.name}<span class="aul-set">{set.name}</span>{/if}
					<span class="aul-say ws-tabular">{lineSay(m)}{#if reset}<span class="aul-reset">, resets {m.state === 'plenty' && /^\d/.test(reset) ? `in ${reset}` : reset}</span>{/if}</span>
				</span>
			{/each}
		</button>
		{#if hasMore}
			<ul class="aul-more ws-tabular" class:is-open={open}>
				{#each details as d (d.key)}
					<li>{d.text}</li>
				{/each}
				{#if age}<li>Read {age}</li>{/if}
			</ul>
		{/if}
	</div>
{/if}

<style>
	.aul {
		display: flex;
		flex-direction: column;
		padding: 4px 6px 6px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-3);
		flex: none;
	}
	.aul-lines {
		display: grid;
		grid-template-columns: 14px auto minmax(0, 1fr);
		gap: 2px 7px;
		align-items: center;
		padding: 4px 6px;
		border: 0;
		border-radius: 6px;
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.aul-lines.is-static {
		cursor: default;
	}
	@media (hover: hover) {
		.aul-lines:not(.is-static):hover {
			background: var(--ws-hover-canvas);
		}
	}
	.aul-line {
		display: grid;
		grid-template-columns: subgrid;
		grid-column: 1 / -1;
		align-items: center;
		min-width: 0;
		color: var(--ws-ink-2);
	}
	.aul-line.is-aside {
		color: var(--ws-ink-3);
	}
	.aul-ring {
		width: 14px;
		height: 14px;
		transform: rotate(-90deg);
	}
	.aul-ring-bg {
		fill: none;
		stroke: var(--ws-border-strong);
		stroke-width: 2;
	}
	.aul-ring-fg {
		fill: none;
		stroke: currentColor;
		stroke-width: 2;
	}
	.aul-set {
		white-space: nowrap;
	}
	.aul-say {
		grid-column: -2 / -1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.aul-reset {
		color: var(--ws-ink-3);
	}
	.aul-line[data-state='near'] .aul-say,
	.aul-line[data-state='paying'] .aul-say {
		color: var(--ws-ink);
	}
	.aul-line[data-state='near'] .aul-ring-fg,
	.aul-line[data-state='stopped'] .aul-ring-fg,
	.aul-line[data-state='stopped'] .aul-say,
	.aul-line[data-state='stopped'] .aul-reset {
		color: var(--ws-status-approval);
		stroke: var(--ws-status-approval);
	}
	.aul-more {
		display: none;
		margin: 2px 0 0;
		padding: 0 6px 2px 27px;
		list-style: none;
	}
	.aul-more.is-open,
	.aul-lines:focus-visible + .aul-more {
		display: block;
	}
</style>
