<script lang="ts">
	// One trigger's page (DECISIONS I-1906): its URL, what the agent gets,
	// its settings and its runs, with every action on it. The frame above
	// holds the project; this page fetches the trigger and its runs.
	import { page } from '$app/state';
	import TriggerDetail from '$lib/components/project/TriggerDetail.svelte';
	import { useProject } from '$lib/components/project/context.svelte';

	const ctx = useProject();
	const name = $derived(page.params.name as string);
</script>

{#if ctx.project}
	{#key name}
		<TriggerDetail project={ctx.project} {name} />
	{/key}
{/if}
