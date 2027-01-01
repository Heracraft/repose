<!--
  Keys as caps, written for this keyboard: "⌘⇧D" is ⌘ ⇧ D on a Mac and
  Ctrl Shift D elsewhere. Any one combo does it ("or" between them); a space
  inside a combo is two presses, one after the other. Drawn from --hk tokens,
  so it reads the same on a dashboard page and in a Workspace dialog.
-->
<script lang="ts">
	import { comboPresses, isApplePlatform } from '$lib/workspace/shortcutCatalog';

	let {
		combos,
		apple = isApplePlatform(),
		size = 'md'
	}: {
		combos: readonly string[];
		apple?: boolean;
		/** md 20px caps (a list row), sm 18px (inside a sentence or a card). */
		size?: 'sm' | 'md';
	} = $props();
</script>

<span class="kc" class:kc--sm={size === 'sm'}>
	{#each combos as combo, i (combo)}
		{#if i > 0}<span class="kc-or">or</span>{/if}
		{#each comboPresses(combo, apple) as press, at (at)}
			<span class="kc-press">
				{#each press as key, k (k)}<kbd>{key}</kbd>{/each}
			</span>
		{/each}
	{/each}
</span>

<style>
	.kc,
	.kc-press {
		display: inline-flex;
		align-items: center;
		gap: 3px;
	}
	.kc {
		gap: 6px;
		vertical-align: middle;
		white-space: nowrap;
	}
	.kc kbd {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		box-sizing: border-box;
		min-width: 20px;
		height: 20px;
		padding: 0 5px;
		border: 1px solid var(--hk-border);
		border-bottom-color: var(--hk-border-strong);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-field);
		color: var(--hk-text-2);
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		font-weight: 400;
		line-height: 1;
	}
	.kc--sm kbd {
		min-width: 18px;
		height: 18px;
		padding: 0 4px;
	}
	.kc-or {
		color: var(--hk-text-3);
		font-size: 0.75rem;
	}
</style>
