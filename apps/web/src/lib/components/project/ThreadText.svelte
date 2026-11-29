<!--
  One message's text in Messages (ENG-280): two lines, and "Show all"
  under a text that runs longer, which opens the rest in place.
-->
<script lang="ts">
	import { onMount, tick } from 'svelte';

	let { id, text, you = false }: { id: string; text: string; you?: boolean } = $props();

	let open = $state(false);
	let clamped = $state(false);
	let el = $state<HTMLElement | undefined>(undefined);

	function measure() {
		if (el && !open) clamped = el.scrollHeight > el.clientHeight + 1;
	}

	onMount(() => {
		measure();
		const ro = new ResizeObserver(() => measure());
		if (el) ro.observe(el);
		void document.fonts?.ready.then(measure);
		return () => ro.disconnect();
	});

	async function toggle() {
		open = !open;
		await tick();
		if (!open) measure();
	}

	let textId = $derived(`msg-text-${id}`);
</script>

<p
	id={textId}
	class="text"
	class:text--you={you}
	class:text--clamped={!open}
	data-testid="thread-text"
	bind:this={el}
>
	{text}
</p>
{#if clamped || open}
	<button
		type="button"
		class="hk-btn-ghost hk-btn-sm more"
		aria-expanded={open}
		aria-controls={textId}
		onclick={toggle}>{open ? 'Show less' : 'Show all'}</button
	>
{/if}

<style>
	.text {
		margin: 0.25rem 0 0;
		max-width: 44rem;
		font-size: 0.9375rem;
		line-height: 1.5;
		color: var(--hk-text);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	/* The owner's own words sit on the surface the field has, so the two
	   voices read apart without bubbles. */
	.text--you {
		width: fit-content;
		padding: 0.5rem 0.75rem;
		border-radius: var(--hk-radius-sm);
		background: var(--hk-surface-2);
	}
	.text--clamped {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
	}
	.more {
		display: block;
		margin: 0.125rem 0 0 -0.625rem;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.more {
			margin-inline: 0;
		}
	}
</style>
