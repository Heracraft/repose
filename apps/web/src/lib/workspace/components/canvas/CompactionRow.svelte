<script lang="ts">
	// One context compaction, at the place in the thread where it ran
	// (docs/interfaces/workspace-compaction.md, DECISIONS I-2646).
	import { untrack, type Snippet } from 'svelte';
	import {
		compactionDetail,
		compactionElapsedMs,
		compactionHeadline,
		compactionOf,
		compactionOpens,
		compactionSizes,
		formatElapsedClock
	} from '$lib/workspace/compaction';
	import type { ToolStep } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		step,
		live = true,
		focusRequest = null,
		summary
	}: {
		step: ToolStep;
		/** False once the turn has ended: a step still marked running then has no clock. */
		live?: boolean;
		/** Find-in-thread asks the row to open when the word is in its summary. */
		focusRequest?: { stepId: string; nonce: number } | null;
		/** Draws the summary Markdown; called only while the row is open. */
		summary?: Snippet<[string]>;
	} = $props();

	let c = $derived(compactionOf(step));
	let opens = $derived(c ? compactionOpens(c) : false);
	let sizes = $derived(c ? compactionSizes(c) : '');
	let detail = $derived(c ? compactionDetail(c) : '');

	let open = $state(false);
	let lastNonce = 0;
	$effect(() => {
		const req = focusRequest;
		if (!req || req.stepId !== step.id || req.nonce === lastNonce) return;
		lastNonce = req.nonce;
		if (untrack(() => opens)) open = true;
	});

	let running = $derived(c?.state === 'running' && live);
	let seenAt = $state(0);
	let now = $state(0);
	$effect(() => {
		if (!running) return;
		seenAt = Date.now();
		now = seenAt;
		const timer = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(timer);
	});
	// A row that ran while this page watched says once how it ended; rows read from history say nothing aloud.
	let watched = $state(false);
	$effect(() => {
		if (running) watched = true;
	});
	const bodyId = $derived(`cmp-body-${step.id}`);
	let clock = $derived(
		c && running && seenAt > 0 ? formatElapsedClock(compactionElapsedMs(c, now, seenAt)) : ''
	);
</script>

{#if c}
	<div class="step-item cmp" class:is-open={open && opens} data-step-id={step.id} data-state={c.state}>
		{#if running}
			<div class="cmp-line cmp-live">
				<span class="ws-work-bars" aria-hidden="true">
					<span></span><span></span><span></span>
				</span>
				<span class="ws-text-shimmer">{compactionHeadline(c)}</span>
				{#if clock}
					<span class="cmp-num ws-tabular" data-find-ignore aria-hidden="true">{clock}</span>
				{/if}
			</div>
		{:else if opens}
			<button
				type="button"
				class="cmp-line cmp-toggle ws-interactive"
				aria-expanded={open}
				aria-controls={open ? bodyId : undefined}
				onclick={() => (open = !open)}
			>
				<span>{compactionHeadline(c)}</span>
				{#if sizes}
					<span class="cmp-num ws-tabular">{sizes}</span>
				{/if}
				<span class="cmp-chev" aria-hidden="true">
					<Icons name={open ? 'chevron-down' : 'chevron-right'} size={12} />
				</span>
			</button>
		{:else}
			<div class="cmp-line">
				{#if c.state === 'failed'}
					<span class="cmp-alert" aria-hidden="true"><Icons name="alert" size={12} /></span>
				{/if}
				<span>{compactionHeadline(c)}</span>
				{#if sizes}
					<span class="cmp-num ws-tabular">{sizes}</span>
				{/if}
			</div>
		{/if}

		{#if watched}
			<span class="cmp-say" role="status" data-find-ignore>
				{compactionHeadline(c)}{c.state === 'failed' && c.error ? ` ${c.error}` : ''}
			</span>
		{/if}

		{#if c.state === 'failed' && c.error}
			<p class="cmp-error">{c.error}</p>
		{/if}

		{#if open && opens}
			<div class="cmp-body" id={bodyId}>
				{#if detail}
					<p class="cmp-detail ws-tabular">{detail}</p>
				{/if}
				{#if c.summary && summary}
					<div class="cmp-summary ws-scroll" role="region" aria-label="Summary">
						{@render summary(c.summary)}
					</div>
				{/if}
			</div>
		{/if}
	</div>
{/if}

<style>
	.cmp {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 6px;
		width: 100%;
		min-width: 0;
		position: relative;
	}

	.cmp-line {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 26px;
		max-width: 100%;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-3);
		text-align: left;
	}

	/* Heard, not seen: the one announcement of a compaction that ran while the page watched. */
	.cmp-say {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.cmp-live {
		gap: 8px;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-2);
	}

	.cmp-toggle {
		padding: 1px 6px 1px 4px;
		margin-left: -4px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}

	.cmp-num {
		color: var(--ws-ink-muted);
		white-space: nowrap;
	}

	.cmp-chev {
		display: inline-flex;
		color: var(--ws-ink-muted);
		flex: none;
	}

	.cmp-alert {
		display: inline-flex;
		color: var(--hk-err);
		flex: none;
	}

	.cmp-error {
		margin: -4px 0 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-3);
		overflow-wrap: anywhere;
	}
	.cmp[data-state='failed'] .cmp-line {
		color: var(--ws-ink-2);
	}

	.cmp-body {
		display: flex;
		flex-direction: column;
		gap: 8px;
		width: 100%;
		min-width: 0;
		padding: 10px 12px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.cmp-detail {
		margin: 0;
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-3);
		overflow-wrap: anywhere;
	}

	/* A summary shows whole. Only a long one (up to 64 KiB) scrolls, inside the row. */
	.cmp-summary {
		max-height: min(640px, 70vh);
		min-width: 0;
		overflow: auto;
		overscroll-behavior: contain;
	}
	/* The agent's notes never speak louder than the conversation around them. */
	.cmp-summary :global(:is(h1, h2, h3, h4, h5, h6)) {
		margin: 12px 0 4px;
		font-size: inherit;
		line-height: inherit;
		font-weight: 600;
	}

	@media (pointer: coarse) {
		.cmp-toggle {
			position: relative;
		}
		.cmp-toggle::after {
			content: '';
			position: absolute;
			inset: -9px 0;
		}
	}

	@media (hover: hover) {
		.cmp-toggle:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.cmp-toggle:hover .cmp-chev,
		.cmp-toggle:hover .cmp-num {
			color: var(--ws-ink-2);
		}
	}
</style>
