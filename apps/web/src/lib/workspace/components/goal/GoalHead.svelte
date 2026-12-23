<!--
  The 48px head every right pane has: what it shows on the left, then Full
  width and Close. On a phone the shell's own header holds the title.
-->
<script lang="ts">
	import Icons from '../shell/Icons.svelte';

	let {
		title,
		fullWidth = false,
		onToggleFullWidth,
		onClose
	}: {
		title: string;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
	} = $props();
</script>

<header class="gh">
	<h2 class="gh-title" {title}>{title}</h2>
	<div class="gh-right">
		{#if onToggleFullWidth}
			<button
				type="button"
				class="gh-icon ws-interactive"
				class:is-on={fullWidth}
				aria-pressed={fullWidth}
				onclick={onToggleFullWidth}
				title={fullWidth ? 'Restore split view (Esc)' : 'Expand panel width'}
				aria-label={fullWidth ? 'Restore split view' : 'Expand panel width'}
			>
				<Icons name={fullWidth ? 'split' : 'panel-expand'} size={14} />
			</button>
		{/if}
		{#if onClose}
			<button type="button" class="gh-icon ws-interactive" onclick={onClose} title="Close panel (Esc)" aria-label="Close panel">
				<Icons name="x" size={14} />
			</button>
		{/if}
	</div>
</header>

<style>
	.gh {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		min-height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		flex: none;
		padding: 0 12px 0 16px;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gh-title {
		flex: 1 1 auto;
		margin: 0;
		min-width: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gh-right {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}
	.gh-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--ws-btn-icon-size, 32px);
		height: var(--ws-btn-icon-size, 32px);
		flex: none;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	.gh-icon.is-on {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.gh-icon:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gh-icon:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
</style>
