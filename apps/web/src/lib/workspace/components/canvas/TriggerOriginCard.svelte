<script lang="ts">
	import { highlightCode } from '$lib/workspace/highlight';
	import type { TriggerOrigin } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import CollapsibleCard from './CollapsibleCard.svelte';

	let {
		origin,
		expanded = $bindable(false)
	}: {
		origin: TriggerOrigin;
		expanded?: boolean;
	} = $props();

	let copied = $state(false);

	let formattedPayload = $derived.by(() => {
		const raw = origin.payload_preview?.trim() ?? '';
		if (!raw) return '';
		try {
			return JSON.stringify(JSON.parse(raw), null, 2);
		} catch {
			return raw;
		}
	});

	let highlightedPayload = $derived(
		expanded && formattedPayload ? highlightCode(formattedPayload, 'json').html : ''
	);

	function formatWake(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
		return `${ms}ms`;
	}

	function formatTime(iso: string): string {
		const d = new Date(iso);
		if (Number.isNaN(d.getTime())) return '';
		return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
	}

	let summaryLine = $derived.by(() => {
		const name = origin.trigger_name || origin.route || (origin.kind === 'webhook' ? 'webhook' : 'schedule');
		const parts = [`Triggered by ${name}`];
		if (origin.wake_ms && origin.wake_ms > 0) {
			parts.push(`Ready in ${formatWake(origin.wake_ms)}`);
		}
		const t = origin.received_at ? formatTime(origin.received_at) : '';
		if (t) parts.push(t);
		return parts.join(' · ');
	});

	function copyPayload(): void {
		if (!formattedPayload || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(formattedPayload).then(() => {
			copied = true;
			setTimeout(() => {
				copied = false;
			}, 1500);
		});
	}
</script>

<article class="origin-wrap" aria-label="Trigger origin">
	<CollapsibleCard bind:open={expanded} chevronPosition="end">
		{#snippet header()}
			<span class="origin-icon" aria-hidden="true">
				<Icons name={origin.kind === 'webhook' ? 'bolt' : 'clock'} size={13} />
			</span>
			<span class="origin-summary ws-tabular">{summaryLine}</span>
			<span class="origin-toggle-label">{expanded ? 'Hide details' : 'View details'}</span>
		{/snippet}

		<div class="origin-details">
			<div class="origin-meta-row">
				<span class="origin-kv">
					<span class="origin-k">{origin.kind === 'webhook' ? 'Route' : 'Schedule'}</span>
					<span class="ws-mono origin-v">{origin.route}</span>
				</span>
				{#if origin.status_code > 0}
					<span class="origin-kv">
						<span class="origin-k">Status</span>
						<span class="ws-mono origin-v">{origin.status_code}</span>
					</span>
				{/if}
				{#if formattedPayload}
					<button type="button" class="origin-copy ws-interactive" onclick={copyPayload}>
						<Icons name={copied ? 'check' : 'copy'} size={12} />
						<span>{copied ? 'Copied' : 'Copy JSON'}</span>
					</button>
				{/if}
			</div>

			{#if formattedPayload}
				<div class="origin-payload ws-code-block">
					<!-- eslint-disable-next-line svelte/no-at-html-tags -- highlightCode returns escaped hljs spans -->
					<pre class="ws-code-scroll"><code class="hljs language-json">{@html highlightedPayload}</code></pre>
				</div>
			{/if}
		</div>
	</CollapsibleCard>
</article>

<style>
	.origin-wrap {
		min-width: 0;
	}

	.origin-icon {
		display: inline-flex;
		align-items: center;
		color: var(--hk-text-3);
		flex: none;
	}

	.origin-summary {
		flex: 1;
		min-width: 0;
		font-size: var(--ws-text-sm);
		font-weight: 400;
		line-height: 18px;
		color: var(--hk-text-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.origin-toggle-label {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--hk-text-2);
		flex: none;
		white-space: nowrap;
	}

	.origin-details {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px 12px;
	}

	.origin-meta-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 12px;
		font-size: var(--ws-text-sm);
	}

	.origin-kv {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.origin-k {
		color: var(--hk-text-3);
	}

	.origin-v {
		color: var(--hk-text);
	}

	.origin-copy {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 26px;
		margin-left: auto;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.origin-copy:hover {
			background: var(--ws-control-hover-bg);
			color: var(--hk-text);
		}
	}

	.origin-payload {
		margin-top: 2px;
	}
</style>
