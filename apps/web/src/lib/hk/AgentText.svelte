<!--
  An agent's words (council r1), read by lib/agentText.ts: bold, inline
  code and lists drawn as elements, never the asterisks and backticks.
  `full` draws the message's paragraphs and lists in a block; `preview`
  draws one line of inline parts with no box of its own, so it goes inside
  the caller's own clamped line (a Recent activity row, an event, a
  message before Show all). Nothing is parsed as HTML.
-->
<script lang="ts">
	import { blocks, preview, type Inline } from '$lib/agentText';

	let {
		text,
		mode = 'full',
		class: klass = ''
	}: {
		text: string;
		/** full: paragraphs and lists; preview: one line, list items joined with " · ". */
		mode?: 'full' | 'preview';
		class?: string;
	} = $props();

	let parts = $derived(mode === 'preview' ? preview(text) : []);
	let body = $derived(mode === 'full' ? blocks(text) : []);
</script>

{#snippet line(items: Inline[])}{#each items as p, i (i)}{#if p.kind === 'code'}<code
				class="hk-at-code">{p.text}</code
			>{:else if p.kind === 'strong'}<strong class="hk-at-strong">{p.text}</strong
			>{:else}{p.text}{/if}{/each}{/snippet}

{#if mode === 'preview'}{@render line(parts)}{:else}
	<div class="hk-at {klass}">
		{#each body as b, i (i)}
			{#if b.kind === 'p'}
				<p>{@render line(b.parts)}</p>
			{:else if b.kind === 'ul'}
				<ul>
					{#each b.items as item, j (j)}<li>{@render line(item)}</li>{/each}
				</ul>
			{:else}
				<ol>
					{#each b.items as item, j (j)}<li>{@render line(item)}</li>{/each}
				</ol>
			{/if}
		{/each}
	</div>
{/if}

<style>
	.hk-at {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.hk-at p {
		margin: 0;
		white-space: pre-line;
	}
	.hk-at :is(ul, ol) {
		display: flex;
		flex-direction: column;
		gap: 0.25rem;
		margin: 0;
		padding-left: 1.25rem;
	}
	.hk-at ul {
		list-style: disc;
	}
	.hk-at ol {
		list-style: decimal;
	}
	.hk-at li::marker {
		color: var(--hk-text-3);
	}
	/* Inline code: crisp tight padding so adjacent punctuation sits flush. */
	:global(.hk) .hk-at-code {
		padding: 0.0625rem 0.2rem;
		margin: 0;
		border: 0;
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface-2);
		font-family: var(--hk-font-mono);
		font-size: 0.85em;
		color: var(--hk-text);
		overflow-wrap: anywhere;
	}
	/* Weight stops at 500 in prose (DESIGN-LANGUAGE type scale). */
	.hk-at-strong {
		font-weight: 500;
		color: var(--hk-text);
	}
</style>
