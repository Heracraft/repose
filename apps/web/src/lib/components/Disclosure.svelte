<!--
  The one disclosure control across the dashboard (round 2): replaces the
  mismatched blue link, native triangle, bold text and up/down chevron toggles.
  13px medium muted label with a 14px chevron-right that rotates 90° when open,
  and a 44px touch hit area on mobile without enlarging the visual trigger.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';

	let {
		open = $bindable(false),
		label,
		openLabel,
		meta,
		testid,
		class: klass = '',
		children
	}: {
		open?: boolean;
		label: string;
		/** Optional alternate label shown while open. */
		openLabel?: string;
		/** Optional muted count or hint shown beside the label. */
		meta?: string;
		/** `data-testid` of the trigger button. */
		testid?: string;
		class?: string;
		children: Snippet;
	} = $props();

	const panelId = $props.id();
</script>

<div class="hk-disc {klass}">
	<button
		type="button"
		class="hk-disc-btn"
		aria-expanded={open}
		aria-controls={panelId}
		data-testid={testid}
		onclick={() => (open = !open)}
	>
		<svg
			class="hk-disc-chev"
			class:hk-disc-chev--open={open}
			viewBox="0 0 16 16"
			width="14"
			height="14"
			fill="none"
			stroke="currentColor"
			stroke-width="1.5"
			stroke-linecap="round"
			stroke-linejoin="round"
			aria-hidden="true"
		>
			<path d="M6 4l4 4-4 4" />
		</svg>
		<span>{open && openLabel ? openLabel : label}</span>
		{#if meta}<span class="hk-disc-meta">{meta}</span>{/if}
	</button>
	{#if open}
		<div id={panelId} class="hk-disc-body">
			{@render children()}
		</div>
	{/if}
</div>

<style>
	.hk-disc-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		padding: 0.25rem 0;
		border: 0;
		border-radius: var(--hk-radius-xs);
		background: transparent;
		font: inherit;
		font-size: 0.8125rem;
		font-weight: 500;
		line-height: 1.25rem;
		color: var(--hk-text-2);
		cursor: pointer;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.hk-disc-btn:hover {
		color: var(--hk-text);
	}
	.hk-disc-btn:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.hk-disc-btn::before {
			content: '';
			position: absolute;
			inset-inline: -0.5rem;
			inset-block: -0.5rem;
		}
	}
	.hk-disc-chev {
		flex: none;
		color: var(--hk-text-3);
		transition: transform var(--hk-dur-fast) var(--hk-ease);
	}
	.hk-disc-chev--open {
		transform: rotate(90deg);
	}
	.hk-disc-meta {
		font-weight: 400;
		color: var(--hk-text-3);
	}
	.hk-disc-body {
		margin-top: 0.875rem;
	}
</style>
