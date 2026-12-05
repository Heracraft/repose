<script lang="ts" module>
	export interface FactItem {
		name: string;
		/** A word after the name, in brackets: "read only". */
		note?: string;
	}
</script>

<script lang="ts">
	// A list on a facts row (a connector's tools, a GitHub connector's
	// repositories). A few names show as they are; more show as their
	// count and Show, the names only on demand, and a filter past a dozen,
	// so a 100-repository installation does not make the page a scroll
	// (owner, 2026-12-01).

	let {
		items,
		noun,
		summary,
		mono = false,
		inline = 6,
		onrefresh,
		refreshing = false
	}: {
		items: FactItem[];
		/** The plural, for the count and the filter's label: "repositories". */
		noun: string;
		/** The count line, when it says more than "N noun". */
		summary?: string;
		mono?: boolean;
		/** Up to this many show in place, with no Show. */
		inline?: number;
		/** Optional inline Refresh action beside the summary or list. */
		onrefresh?: () => void;
		refreshing?: boolean;
	} = $props();

	let open = $state(false);
	let q = $state('');
	let shown = $derived(
		q.trim() ? items.filter((i) => i.name.toLowerCase().includes(q.trim().toLowerCase())) : items
	);
</script>

{#if items.length <= inline}
	{#each items as it (it.name)}
		<span class="item"><span class:mono>{it.name}</span>{it.note ? ` (${it.note})` : ''}</span>
	{/each}
	{#if onrefresh}
		<button
			type="button"
			class="hk-btn-ghost hk-btn-sm"
			data-testid="refresh-fact-list"
			aria-disabled={refreshing ? 'true' : undefined}
			onclick={onrefresh}>{refreshing ? 'Refreshing…' : 'Refresh'}</button
		>
	{/if}
{:else}
	<span class="head">
		<span>{summary ?? `${items.length} ${noun}`}</span>
		<button
			type="button"
			class="hk-btn-ghost hk-btn-sm"
			aria-expanded={open}
			onclick={() => {
				open = !open;
				q = '';
			}}>{open ? 'Hide' : 'Show'}</button
		>
		{#if onrefresh}
			<button
				type="button"
				class="hk-btn-ghost hk-btn-sm"
				data-testid="refresh-fact-list"
				aria-disabled={refreshing ? 'true' : undefined}
				onclick={onrefresh}>{refreshing ? 'Refreshing…' : 'Refresh'}</button
			>
		{/if}
	</span>
	{#if open}
		{#if items.length > 12}
			<input
				class="hk-input filter"
				type="search"
				placeholder="Filter"
				aria-label={`Filter ${noun}`}
				bind:value={q}
				autocomplete="off"
				spellcheck="false"
			/>
		{/if}
		<ul class="list" aria-label={noun}>
			{#each shown as it (it.name)}
				<li>
					<span class:mono>{it.name}</span>{#if it.note}<span class="note">{` (${it.note})`}</span
						>{/if}
				</li>
			{/each}
		</ul>
		{#if shown.length === 0}<p class="none">None match.</p>{/if}
	{/if}
{/if}

<style>
	.item {
		display: block;
	}
	.mono {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	.head {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.filter {
		display: block;
		max-width: 20rem;
		margin: 0.5rem 0 0.25rem;
	}
	.list {
		margin: 0.5rem 0 0;
		padding: 0;
		list-style: none;
		columns: 15rem auto;
		column-gap: 2rem;
	}
	.list li {
		break-inside: avoid;
		padding: 0.125rem 0;
		overflow-wrap: anywhere;
	}
	.note,
	.none {
		color: var(--hk-text-3);
	}
	.none {
		margin: 0.5rem 0 0;
		font-size: 0.8125rem;
	}
</style>
