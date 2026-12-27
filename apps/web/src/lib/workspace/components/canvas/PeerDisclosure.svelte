<script lang="ts">
	import type { Snippet } from 'svelte';
	import { isWorkspaceFeatureEnabled } from '$lib/workspace/featureFlags';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons, { type IconName } from '../shell/Icons.svelte';

	let {
		icon,
		verb = '',
		peerName = '',
		peerThreadId = '',
		machine,
		suffixVerb = '',
		meta = '',
		metaError = false,
		expandable = true,
		testId,
		dataId,
		ariaLabel,
		children
	}: {
		icon: IconName;
		verb?: string;
		peerName?: string;
		peerThreadId?: string;
		machine?: string;
		suffixVerb?: string;
		meta?: string;
		metaError?: boolean;
		expandable?: boolean;
		testId?: string;
		dataId?: string;
		ariaLabel: string;
		children?: Snippet;
	} = $props();

	let expanded = $state(false);
	let targetMachine = $derived(machine || workspaceStore.activeMachineSlug);
	let canJumpToPeer = $derived(Boolean(peerThreadId && targetMachine && peerName));
	let canExpand = $derived(Boolean(expandable && children));

	function toggle(): void {
		if (!canExpand) return;
		expanded = !expanded;
	}

	function openPeerThread(): void {
		if (!peerThreadId || !targetMachine) return;
		if (
			isWorkspaceFeatureEnabled('nestedThreadSplit') &&
			typeof workspaceStore.openSideThread === 'function'
		) {
			workspaceStore.openSideThread(targetMachine, peerThreadId);
		} else {
			void workspaceStore.selectThread(targetMachine, peerThreadId);
		}
	}

	function openPeerThreadFull(): void {
		if (!peerThreadId || !targetMachine) return;
		void workspaceStore.selectThread(targetMachine, peerThreadId);
	}
</script>

<div
	class="peer-fold"
	class:is-open={expanded}
	data-testid={testId}
	data-peer-id={dataId || undefined}
>
	<div class="peer-fold-row" class:is-expandable={canExpand}>
		{#if canJumpToPeer}
			<button
				type="button"
				class="peer-fold-btn peer-fold-btn--lead ws-interactive"
				disabled={!canExpand}
				aria-expanded={canExpand ? expanded : undefined}
				aria-label={ariaLabel}
				data-testid="peer-fold-toggle"
				onclick={toggle}
			>
				<span class="peer-fold-icon" class:is-error={metaError} aria-hidden="true">
					<Icons name={icon} size={13} />
				</span>
				{#if verb}
					<span class="peer-fold-verb">{verb}</span>
				{/if}
			</button>

			<button
				type="button"
				class="peer-fold-peer-link ws-interactive"
				title={`Open ${peerName} thread`}
				data-testid="peer-thread-link"
				onclick={openPeerThread}
				ondblclick={openPeerThreadFull}
			>
				{peerName}
			</button>

			{#if canExpand}
				<button
					type="button"
					class="peer-fold-btn peer-fold-btn--tail ws-interactive"
					tabindex="-1"
					aria-label={expanded ? `Collapse ${ariaLabel}` : `Expand ${ariaLabel}`}
					onclick={toggle}
				>
					{#if suffixVerb}
						<span class="peer-fold-verb">{suffixVerb}</span>
					{/if}
					{#if meta}
						<span class="peer-fold-meta" class:is-error={metaError}>· {meta}</span>
					{/if}
					<span class="peer-fold-chev" aria-hidden="true">
						<Icons name={expanded ? 'chevron-down' : 'chevron-right'} size={12} />
					</span>
				</button>
			{:else}
				{#if suffixVerb}
					<span class="peer-fold-verb">{suffixVerb}</span>
				{/if}
				{#if meta}
					<span class="peer-fold-meta" class:is-error={metaError}>· {meta}</span>
				{/if}
			{/if}
		{:else}
			<button
				type="button"
				class="peer-fold-btn peer-fold-btn--full ws-interactive"
				disabled={!canExpand}
				aria-expanded={canExpand ? expanded : undefined}
				aria-label={ariaLabel}
				data-testid="peer-fold-toggle"
				onclick={toggle}
			>
				<span class="peer-fold-icon" class:is-error={metaError} aria-hidden="true">
					<Icons name={icon} size={13} />
				</span>
				{#if verb}
					<span class="peer-fold-verb">{verb}</span>
				{/if}
				{#if peerName}
					<span class="peer-fold-name">{peerName}</span>
				{/if}
				{#if suffixVerb}
					<span class="peer-fold-verb">{suffixVerb}</span>
				{/if}
				{#if meta}
					<span class="peer-fold-meta" class:is-error={metaError}>· {meta}</span>
				{/if}
				{#if canExpand}
					<span class="peer-fold-chev" aria-hidden="true">
						<Icons name={expanded ? 'chevron-down' : 'chevron-right'} size={12} />
					</span>
				{/if}
			</button>
		{/if}
	</div>

	{#if expanded && canExpand && children}
		<div class="peer-fold-body ws-scroll" data-testid="peer-fold-body">
			{@render children()}
		</div>
	{/if}
</div>

<style>
	.peer-fold {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 2px;
		width: 100%;
		min-width: 0;
	}

	.peer-fold-row {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-height: 26px;
		max-width: 100%;
		min-width: 0;
		padding: 1px 6px 1px 4px;
		margin-left: -4px;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		line-height: 1.35;
		transition: background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}

	.peer-fold-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-height: 24px;
		min-width: 0;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 1.35;
		cursor: pointer;
		text-align: left;
	}

	.peer-fold-btn:disabled {
		cursor: default;
	}

	.peer-fold-btn--lead {
		flex: none;
	}

	.peer-fold-btn--tail {
		flex: 0 1 auto;
		min-width: 0;
	}

	.peer-fold-btn--full {
		flex: 0 1 auto;
		max-width: 100%;
	}

	.peer-fold-btn:focus-visible,
	.peer-fold-peer-link:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.peer-fold-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		flex: none;
		color: var(--ws-ink-3);
	}

	.peer-fold-icon.is-error {
		color: var(--hk-err);
	}

	.peer-fold-verb {
		flex: none;
		font-weight: 450;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.peer-fold-name,
	.peer-fold-peer-link {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.peer-fold-peer-link {
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 1.35;
		cursor: pointer;
		text-decoration: none;
	}

	.peer-fold-meta {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
	}

	.peer-fold-meta.is-error {
		color: var(--hk-err);
		font-weight: 500;
	}

	.peer-fold-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-muted);
		flex: none;
		margin-left: 1px;
	}

	.peer-fold-body {
		margin: 2px 0 4px 20px;
		padding: 2px 0;
		width: calc(100% - 20px);
		max-height: 280px;
		overflow-y: auto;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
		word-break: break-word;
	}

	.peer-fold-body :global(.ws-md) {
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
	}

	.peer-fold-body :global(.ws-md p) {
		margin: 0 0 6px;
		font-size: inherit;
		line-height: inherit;
		color: inherit;
	}

	.peer-fold-body :global(.ws-md p:last-child) {
		margin-bottom: 0;
	}

	.peer-fold-body :global(.ws-md code) {
		font-size: var(--ws-text-xs);
	}

	@media (hover: hover) and (pointer: fine) {
		.peer-fold-row.is-expandable:hover {
			background: var(--ws-hover-canvas);
		}
		.peer-fold-row.is-expandable:hover .peer-fold-verb,
		.peer-fold-row.is-expandable:hover .peer-fold-chev {
			color: var(--ws-ink-2);
		}
		.peer-fold-peer-link:hover {
			color: var(--ws-ink);
			text-decoration: underline;
			text-underline-offset: 2px;
		}
	}

	@media (max-width: 640px) {
		.peer-fold-row {
			min-height: 34px;
			padding: 3px 6px 3px 4px;
		}
		.peer-fold-btn,
		.peer-fold-peer-link {
			min-height: 28px;
		}
	}
</style>
