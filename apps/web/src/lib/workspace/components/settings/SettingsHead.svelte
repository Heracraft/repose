<!--
  The head of a Workspace settings section: its name, the section's own
  actions, and the way back to the thread. A narrow view drops the name (its
  tab says it) and the close button (the phone's header has Back).
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons from '../shell/Icons.svelte';

	let { title, actions }: { title: string; actions?: Snippet } = $props();

	let closeKeys = $derived(shortcutPrefs.formatPrimary('close'));
</script>

<header class="sh">
	<h2 class="sh-title">{title}</h2>
	<div class="sh-actions">
		{#if actions}{@render actions()}{/if}
		<button
			type="button"
			class="sh-close ws-btn-icon ws-interactive"
			title={closeKeys ? `Close settings (${closeKeys})` : 'Close settings'}
			aria-label="Close settings"
			data-testid="settings-close"
			onclick={() => workspaceStore.closeSettings()}
		>
			<Icons name="x" size={15} />
		</button>
	</div>
</header>

<style>
	.sh {
		display: flex;
		flex: none;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-height: 32px;
	}
	.sh-title {
		margin: 0;
		color: var(--ws-ink);
		font-family: var(--hk-font-sans);
		font-size: 0.9375rem;
		font-weight: 600;
		line-height: 20px;
		letter-spacing: -0.005em;
	}
	.sh-actions {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		margin-left: auto;
	}
	.sh-close {
		width: 28px;
		height: 28px;
		margin-left: 6px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
	}
	.sh-close:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.sh-close:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	@container settings (max-width: 719.98px) {
		.sh-title,
		.sh-close {
			display: none;
		}
		.sh:not(:has(.sh-actions > :not(.sh-close))) {
			display: none;
		}
		.sh-actions {
			margin-left: 0;
		}
	}
</style>
