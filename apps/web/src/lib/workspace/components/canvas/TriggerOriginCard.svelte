<script lang="ts">
	import { highlightCode } from '$lib/workspace/highlight';
	import type { TriggerOrigin } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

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
			parts.push(`Woke in ${formatWake(origin.wake_ms)}`);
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

<article class="origin-card" aria-label="Trigger origin">
	<div class="origin-line">
		<span class="origin-icon" aria-hidden="true">
			<Icons name={origin.kind === 'webhook' ? 'bolt' : 'clock'} size={13} />
		</span>
		<span class="origin-summary ws-tabular">{summaryLine}</span>
		<button
			type="button"
			class="origin-toggle ws-interactive"
			aria-expanded={expanded}
			onclick={() => {
				expanded = !expanded;
			}}
		>
			<span>{expanded ? 'Hide details' : 'View details'}</span>
			<Icons name={expanded ? 'chevron-down' : 'chevron-right'} size={12} />
		</button>
	</div>

	{#if expanded}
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
	{/if}
</article>

<style>
	/* Calm neutral hairline card — zero rainbow borders or competing pills */
	.origin-card {
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.origin-line {
		display: flex;
		align-items: center;
		gap: 8px;
		min-height: 38px;
		padding: 4px 8px 4px 12px;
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
		line-height: 18px;
		color: var(--hk-text-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.origin-toggle {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		flex: none;
		white-space: nowrap;
	}
	.origin-toggle:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.origin-details {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px 12px;
		border-top: 1px solid var(--ws-border-soft);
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
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
	}
	.origin-copy:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.origin-payload {
		margin-top: 2px;
	}

	@media (max-width: 767.98px) {
		.origin-toggle {
			min-height: 44px;
			height: 44px;
		}
	}
</style>
