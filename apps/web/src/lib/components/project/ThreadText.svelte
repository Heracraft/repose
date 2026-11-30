<!--
  One message's text in Messages (ENG-280): two lines, and "Show all"
  under a text that runs longer, which opens the rest in place. It is
  measured again when the text changes as well as when its box does.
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

	// A message's text can grow in place: the api's 60-second dedupe
	// folds a repeat into the event already drawn.
	$effect(() => {
		void text;
		void tick().then(measure);
	});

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
	/* Two whole lines and no ellipsis: line-clamp draws one after the
	   last word shown, so a line ending in a full stop read "green.…"
	   (cr-customer P3-8). Show all says there is more. */
	.text--clamped {
		max-height: 2lh;
		overflow: hidden;
	}
	.text--you.text--clamped {
		max-height: calc(2lh + 1rem);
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
