<script lang="ts">
	// Hosts (DECISIONS I-1366, round 2): your own hardware that runs your
	// projects. Add a host opens in the shared Dialog from the title row.
	import OwnHosts from '$lib/components/OwnHosts.svelte';
	import { title } from '$lib/title';
	import PageShell from '$lib/components/PageShell.svelte';

	let adding = $state(false);
</script>

<svelte:head><title>{title('Hosts')}</title></svelte:head>

{#snippet addHost()}
	<button
		type="button"
		id="host-add-open"
		class="hk-btn hk-btn-sm"
		aria-haspopup="dialog"
		onclick={() => (adding = true)}>Add a host</button
	>
{/snippet}

<div id="hosts">
	<PageShell title="Hosts" width="list" action={addHost}>
		<OwnHosts bind:open={adding} />
	</PageShell>
</div>
