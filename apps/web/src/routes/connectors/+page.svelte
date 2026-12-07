<script lang="ts">
	// Connectors (DECISIONS I-1834, I-1862): your connectors, then every
	// provider with Connect, or Connect another for one you already use.
	// Connecting is a page of its own, so the head holds no button: the
	// Providers list is the one place to start from.
	import PageShell from '$lib/components/PageShell.svelte';
	import ConnectorsView from '$lib/components/connectors/ConnectorsView.svelte';
</script>

<PageShell title="Connectors" width="list">
	<ConnectorsView />
</PageShell>
