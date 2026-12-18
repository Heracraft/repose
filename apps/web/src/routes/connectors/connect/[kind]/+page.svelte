<script lang="ts">
	// Connect one provider, a page of its own (round 3; DECISIONS I-1834,
	// I-1856). GitHub is the kind `github`: GitHub sends the installation
	// back to /connectors/connect/github, this route.
	//
	// A page that sends you here to connect and come back adds
	// `?return=/billing` (a dashboard path, returnPath.ts). GitHub's round
	// trip drops the query, so the path waits in this tab's storage until
	// the connect finishes; then your plan is read again and you land
	// directly where you came from without flashing /connectors/[name].
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { title } from '$lib/title';
	import { HOW } from '$lib/connectorCopy';
	import PageShell from '$lib/components/PageShell.svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import ConnectProvider from '$lib/components/connectors/ConnectProvider.svelte';
	import { billingStore } from '$lib/billing.svelte';
	import type { ConnectorKind } from '$lib/api/types';
	import { forgetReturn, keepReturn, keptReturn, safeReturnPath } from '../returnPath';

	let kindId = $derived(page.params.kind ?? '');
	let kind = $state<ConnectorKind | undefined>(undefined);
	let pageTitle = $derived(kind ? `Connect ${kind.title}` : 'Connect');
	let returnPath = $state<string | undefined>(undefined);

	onMount(() => {
		const q = page.url.searchParams;
		const asked = safeReturnPath(q.get('return'));
		if (asked) {
			keepReturn(kindId, asked);
			returnPath = asked;
		} else if (q.has('installation_id') || q.has('setup_action') || q.has('code')) {
			returnPath = keptReturn(kindId);
		} else {
			// A visit that is neither a return request nor GitHub coming back
			// starts clean: an abandoned connect never redirects a later one.
			forgetReturn();
			returnPath = undefined;
		}
	});

	async function handleConnected(name: string) {
		const back = keptReturn(kindId);
		if (back) {
			forgetReturn();
			returnPath = undefined;
			await billingStore.refresh({ maxAge: 0 }).catch(() => {});
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- a validated dashboard path (returnPath.ts)
			await goto(back, { replaceState: true });
			return;
		}
		await goto(resolve('/connectors/[name]', { name }), { replaceState: true });
	}

	function handleCancel() {
		// Clear stored return path without resetting cancelHref mid-click,
		// so SvelteKit navigates to the return path rather than /connectors.
		forgetReturn();
	}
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
		<ConnectProvider
			{kindId}
			bind:kind
			onconnected={handleConnected}
			cancelHref={returnPath}
			oncancel={handleCancel}
		/>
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
