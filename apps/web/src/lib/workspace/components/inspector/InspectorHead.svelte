<!--
  Canonical 48px header shared by every right-pane inspector (Goal, Machine,
  Preview, Browser, Files, Terminal). Keeps active-button hover stepped up in dark mode.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		title = '',
		fullWidth = false,
		onToggleFullWidth,
		onClose,
		left,
		actions,
		class: klass = ''
	}: {
		title?: string;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
		left?: Snippet;
		actions?: Snippet;
		class?: string;
	} = $props();
</script>

<header class="ws-ih {klass}">
	{#if left}
		<div class="ws-ih-left">{@render left()}</div>
	{:else}
		<h2 class="ws-ih-title" {title}>{title}</h2>
	{/if}
	<div class="ws-ih-right">
		{#if actions}
			{@render actions()}
		{/if}
		{#if onToggleFullWidth}
			<button
				type="button"
				class="ws-ih-icon ws-interactive"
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
			<button
				type="button"
				class="ws-ih-icon ws-interactive"
				onclick={onClose}
				title="Close panel (Esc)"
				aria-label="Close panel"
			>
				<Icons name="x" size={14} />
			</button>
		{/if}
	</div>
</header>

<style>
	.ws-ih {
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
	.ws-ih-left {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
	}
	.ws-ih-title {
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
	.ws-ih-right {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}
	.ws-ih-icon {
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
	.ws-ih-icon.is-on {
		background: var(--ws-surface-subtle);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.ws-ih-icon:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.ws-ih-icon:hover:not(.is-on) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ws-ih-icon.is-on:hover {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
	}
</style>
