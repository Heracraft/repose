<script lang="ts">
	// Hosts (DECISIONS I-1366), a place of the dashboard: the machines of your own that
	// run your projects, with the same add, list and remove `repose host`
	// has.
	import OwnHosts from '$lib/components/OwnHosts.svelte';
	import { title } from '$lib/title';
	import PageShell from '$lib/components/PageShell.svelte';
</script>

<svelte:head><title>{title('Hosts')}</title></svelte:head>

<PageShell title="Hosts">
	<OwnHosts />
</PageShell>
