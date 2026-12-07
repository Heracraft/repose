<!--
  One message's text in Messages (ENG-280): two lines, and "Show all"
  under a text that runs longer, which opens the rest in place. Agents
  write markdown (council r1): the two lines are its words on one line,
  bold as plain words and code as code, cut with an ellipsis; Show all
  draws its paragraphs and lists. Show all appears only when the two
  lines leave something out: a cut, or a list or second paragraph the
  one line folds away. It is measured again when the text changes as
  well as when its box does.
-->
<script lang="ts">
	import { onMount, tick } from 'svelte';
	import AgentText from '$lib/hk/AgentText.svelte';
	import { blocks } from '$lib/agentText';

	let { id, text, you = false }: { id: string; text: string; you?: boolean } = $props();

	let open = $state(false);
	let cut = $state(false);
	let el = $state<HTMLElement | undefined>(undefined);

	/** Lists or paragraphs that the one-line form folds together. */
	let shaped = $derived.by(() => {
		const b = blocks(text);
		return b.length > 1 || b.some((x) => x.kind !== 'p');
	});
	let more = $derived(cut || shaped);

	function measure() {
		if (el && !open) cut = el.scrollHeight > el.clientHeight + 1;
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

<div
	id={textId}
	class="text"
	class:text--you={you}
	data-testid="thread-text"
	bind:this={el}
	class:text--clamped={!open}
>
	{#if open}
		<AgentText {text} />
	{:else}
		<AgentText {text} mode="preview" />
	{/if}
</div>
{#if more || open}
	<button
		type="button"
		class="more"
		aria-expanded={open}
		aria-controls={textId}
		onclick={toggle}>{open ? 'Show less' : 'Show all'}</button
	>
{/if}

<style>
	.text {
		margin: 0.25rem 0 0;
		max-width: 44rem;
		font-size: 0.875rem;
		line-height: 1.5;
		color: var(--hk-text);
		overflow-wrap: anywhere;
	}
	/* The owner's own words sit on a subtle surface tint so both voices read
	   apart without heavy chat bubbles. */
	.text--you {
		width: fit-content;
		padding: 0.4375rem 0.6875rem;
		border-radius: var(--hk-radius-6);
		background: var(--hk-surface-2);
		border: 1px solid var(--hk-hairline);
	}
	/* Two lines, and an ellipsis where the cut falls. */
	.text--clamped {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
	}
	.more {
		position: relative;
		display: inline-flex;
		align-items: center;
		margin: 0.25rem 0 0;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		font-size: 0.75rem;
		font-weight: 500;
		color: var(--hk-text-3);
		cursor: pointer;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.more:hover {
		color: var(--hk-text);
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.more::after {
			content: '';
			position: absolute;
			inset: -0.625rem -0.5rem;
		}
	}
</style>
