<script lang="ts">
	// Connect one provider, a page of its own (round 3; DECISIONS I-1834,
	// I-1856). GitHub is the kind `github`: GitHub sends the installation
	// back to /connectors/connect/github, this route.
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { title } from '$lib/title';
	import { HOW } from '$lib/connectorCopy';
	import PageShell from '$lib/components/PageShell.svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import ConnectProvider from '$lib/components/connectors/ConnectProvider.svelte';
	import type { ConnectorKind } from '$lib/api/types';

	let kindId = $derived(page.params.kind ?? '');
	let kind = $state<ConnectorKind | undefined>(undefined);
	let pageTitle = $derived(kind ? `Connect ${kind.title}` : 'Connect');
</script>

<svelte:head><title>{title(`${pageTitle} · Connectors`)}</title></svelte:head>

<!-- The head's line: the provider's mark and how its access works. -->
{#snippet how()}
	{#if kind}<span class="how"
			><ProviderIcon kind={kind.kind} size={16} /><span>{HOW[kind.kind] ?? kind.title}</span></span
		>{/if}
{/snippet}

<PageShell
	title={pageTitle}
	crumbs={[{ label: 'Connectors', href: resolve('/connectors') }]}
	lede={kind ? how : undefined}
	width="list"
>
	{#key kindId}
		<ConnectProvider {kindId} bind:kind />
	{/key}
</PageShell>

<style>
	.how {
		display: inline-flex;
		align-items: flex-start;
		gap: var(--hk-s2);
	}
	.how :global(svg) {
		flex: none;
		margin-top: 0.125rem;
	}
</style>
