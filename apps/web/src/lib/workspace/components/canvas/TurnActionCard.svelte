<!--
  Shared turn-recovery card for turns interrupted by a usage limit or a logged-out
  agent. Older turns render a quiet inline line; the active last turn renders an
  elevated action bar with brand mark, optional attention dot, and action slot.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { AgentKind } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';

	let {
		agent,
		last = false,
		attention = false,
		compactActions = false,
		testId,
		state: dataState,
		pastText,
		onMarkClick,
		markAriaLabel,
		message,
		actions
	}: {
		agent: AgentKind;
		last?: boolean;
		attention?: boolean;
		compactActions?: boolean;
		testId?: string;
		state?: string;
		pastText: string;
		onMarkClick?: () => void;
		markAriaLabel?: string;
		message: Snippet;
		actions?: Snippet;
	} = $props();
</script>

{#if !last}
	<p class="tac-past" data-testid={testId} data-state="past">
		<AgentBrandIcon kind={agent} size={14} />
		<span>{pastText}</span>
	</p>
{:else}
	<div
		class="tac"
		class:tac--compact={compactActions}
		data-testid={testId}
		data-state={dataState}
	>
		<span class="tac-lead">
			{#if onMarkClick}
				<button
					type="button"
					class="tac-mark ws-interactive"
					aria-label={markAriaLabel}
					title={markAriaLabel}
					onclick={onMarkClick}
				>
					<AgentBrandIcon kind={agent} size={15} />
				</button>
			{:else}
				<AgentBrandIcon kind={agent} size={15} />
			{/if}
			<span class="tac-say" role="status">
				{#if attention}
					<span class="tac-dot" aria-hidden="true"></span>
				{/if}
				{@render message()}
			</span>
		</span>
		{#if actions}
			<span class="tac-actions">
				{@render actions()}
			</span>
		{/if}
	</div>
{/if}

<style>
	.tac {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px 12px;
		padding: 10px 12px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		min-width: 0;
	}
	.tac--compact {
		flex-wrap: nowrap;
		align-items: flex-start;
	}
	.tac--compact .tac-actions {
		flex: none;
	}
	.tac--compact .tac-lead {
		padding-block: 5px;
	}
	.tac-mark {
		position: relative;
		display: inline-flex;
		flex: none;
		margin: 0;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
	.tac-mark::after {
		content: '';
		position: absolute;
		inset: -8px;
	}
	.tac-past {
		display: flex;
		align-items: center;
		gap: 8px;
		margin: 0;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-3);
	}
	.tac-lead {
		display: inline-flex;
		align-items: flex-start;
		gap: 8px;
		min-width: 0;
		color: var(--ws-ink);
	}
	.tac-lead :global(svg) {
		flex: none;
		margin-top: 2.5px;
	}
	.tac-say {
		display: inline-flex;
		align-items: baseline;
		gap: 6px;
		min-width: 0;
		font-size: var(--ws-text-md);
		line-height: 20px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.tac-dot {
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
		transform: translateY(-2px);
	}
	.tac-actions {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 6px;
		margin-left: auto;
		min-width: 0;
	}
	.tac-actions :global(.tac-btn) {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		max-width: 100%;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 11px;
		border: 1px solid var(--ws-approval-primary-border);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		cursor: pointer;
		flex: none;
	}
	.tac-actions :global(.tac-btn--quiet) {
		border-color: var(--ws-approval-border);
		background: var(--ws-control-bg);
		box-shadow: none;
		color: var(--ws-ink-2);
	}
	.tac-actions :global(.tac-btn:disabled) {
		opacity: 0.55;
		cursor: progress;
	}
	@media (hover: hover) and (pointer: fine) {
		.tac-actions :global(.tac-btn:hover:not(:disabled)) {
			background: var(--ws-approval-primary-bg-hover);
		}
		.tac-actions :global(.tac-btn--quiet:hover:not(:disabled)) {
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
	}
	@media (pointer: coarse) {
		.tac-actions :global(.tac-btn::after) {
			content: '';
			position: absolute;
			inset: -8px -4px;
		}
	}
</style>
