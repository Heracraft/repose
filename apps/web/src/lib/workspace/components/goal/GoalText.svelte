<!--
  A sentence the lead or the person wrote: inline code and web links read as
  GitHub would read them, and nothing else. A link opens outside the app
  unless the host takes it (a localhost preview on the desktop).
-->
<script lang="ts">
	import { inlineParts } from '$lib/workspace/goals';

	let { text, onOutsideLink }: { text: string; onOutsideLink?: (href: string, event: MouseEvent) => boolean } = $props();

	let parts = $derived(inlineParts(text));
</script>

<!-- eslint-disable svelte/no-navigation-without-resolve -- links in the text lead outside the app -->
{#each parts as part, i (i)}{#if part.kind === 'code'}<code class="gt-code">{part.text}</code>{:else if part.kind === 'link'}<a
			class="gt-link"
			href={part.href}
			target="_blank"
			rel="noopener noreferrer"
			title={part.href}
			onclick={(e) => {
				if (onOutsideLink?.(part.href, e)) e.preventDefault();
			}}>{part.text}</a
		>{:else}{part.text}{/if}{/each}
<!-- eslint-enable svelte/no-navigation-without-resolve -->

<style>
	.gt-code {
		padding: 1px 4px;
		border-radius: 4px;
		background: var(--ws-surface-subtle);
		font-family: var(--hk-font-mono);
		font-size: 0.92em;
		font-variant-ligatures: no-contextual;
		overflow-wrap: anywhere;
	}
	.gt-link {
		color: inherit;
		text-decoration: underline;
		text-decoration-color: var(--ws-border-hover);
		text-underline-offset: 3px;
		overflow-wrap: anywhere;
	}
	.gt-link:focus-visible {
		outline: none;
		border-radius: 3px;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gt-link:hover {
			text-decoration-color: currentColor;
		}
	}
</style>
