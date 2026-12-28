<!--
  The one head every right pane has (Preview, Browser, Machine, Files, a goal's
  diff, a split thread): a lead on the left, the pane's own actions, then the
  same two trailing buttons in the same place, Expand and Close.
  Buttons are the shared `.ws-head-btn` (workspace.css).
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
		leadFill = false,
		class: klass = ''
	}: {
		title?: string;
		fullWidth?: boolean;
		onToggleFullWidth?: () => void;
		onClose?: () => void;
		left?: Snippet;
		actions?: Snippet;
		/** The lead spans the head's full height, for tabs that underline its bottom edge. */
		leadFill?: boolean;
		class?: string;
	} = $props();
</script>

<header class="ws-ih {klass}">
	{#if left}
		<div class="ws-ih-left" class:is-fill={leadFill}>{@render left()}</div>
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
				class="ws-head-btn ws-interactive"
				class:is-on={fullWidth}
				aria-pressed={fullWidth}
				onclick={onToggleFullWidth}
				title={fullWidth ? 'Restore' : 'Expand'}
				aria-label={fullWidth ? 'Restore' : 'Expand'}
				data-testid="pane-expand"
			>
				<Icons name={fullWidth ? 'split' : 'panel-expand'} size={14} />
			</button>
		{/if}
		{#if onClose}
			<button
				type="button"
				class="ws-head-btn ws-interactive"
				onclick={onClose}
				title="Close"
				aria-label="Close"
				data-testid="pane-close"
			>
				<Icons name="x" size={14} />
			</button>
		{/if}
	</div>
</header>

<style>
	.ws-ih {
		position: relative;
		z-index: 6;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: var(--ws-header-h, 48px);
		min-height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		flex: none;
		min-width: 0;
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
	.ws-ih-left.is-fill {
		align-self: stretch;
		align-items: stretch;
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
		gap: 2px;
		flex: none;
	}
</style>
