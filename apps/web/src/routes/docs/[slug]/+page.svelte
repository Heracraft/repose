<script lang="ts">
	import { page } from '$app/state';
	import { docBySlug } from '$lib/docs';
	import DocPage from '$lib/components/DocPage.svelte';

	let doc = $derived(docBySlug(page.params.slug ?? ''));
</script>

{#if doc}
	{#key doc.slug}
		<DocPage {doc} />
	{/key}
{/if}
