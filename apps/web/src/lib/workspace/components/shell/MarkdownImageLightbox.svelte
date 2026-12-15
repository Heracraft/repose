<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import {
		closeMarkdownImageLightbox,
		subscribeMarkdownImageLightbox,
		type MarkdownImageLightboxPayload
	} from '$lib/workspace/diagrams';
	import AttachmentLightbox from '../canvas/AttachmentLightbox.svelte';

	let payload = $state<MarkdownImageLightboxPayload | null>(null);
	let activeIndex = $state(0);
	let unsubscribe: (() => void) | null = null;

	onMount(() => {
		unsubscribe = subscribeMarkdownImageLightbox((next) => {
			payload = next;
			if (next) {
				activeIndex = next.index;
			}
		});
	});

	onDestroy(() => {
		unsubscribe?.();
	});
</script>

{#if payload && payload.images.length > 0}
	<AttachmentLightbox
		images={payload.images}
		bind:index={activeIndex}
		onClose={closeMarkdownImageLightbox}
	/>
{/if}
