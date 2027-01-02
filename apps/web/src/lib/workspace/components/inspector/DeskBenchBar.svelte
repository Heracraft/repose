<!--
  The review bench: the dock shows something the thread's agent left for you. One line holds
  the agent's note (or what the thing is), your place among what it left, and a step to the
  next. It is here only while such an item is on screen.
-->
<script lang="ts">
	import { deskSession } from '$lib/workspace/deskSession.svelte';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import Icons from '../shell/Icons.svelte';

	let bench = $derived(deskSession.bench);

	function withKeys(label: string, id: 'desk-prev' | 'desk-next'): string {
		const keys = shortcutPrefs.formatPrimary(id);
		return keys ? `${label} (${keys})` : label;
	}

	/** With no note, the thing names itself. */
	let name = $derived.by(() => {
		const item = bench?.item;
		if (!item) return '';
		if (item.path) return (item.path.split('/').pop() ?? item.path) + (item.lines ? `:${item.lines}` : '');
		if (item.port) return `:${item.port}${item.url_path ?? ''}`;
		if (item.sha) return `Commit ${item.sha.slice(0, 7)}`;
		return '';
	});
</script>

{#if bench}
	<div class="bb" role="group" aria-label="From the agent" data-testid="desk-bench">
		{#if bench.item.source === 'turn'}
			<!-- The daemon put it here when a turn ended, and says why. -->
			<span class="bb-from bb-fill">{bench.item.note || name}</span>
		{:else}
			<span class="bb-note" title={bench.item.note}>{bench.item.note || name}</span>
		{/if}
		{#if bench.total > 1}
			<span class="bb-place ws-tabular" data-testid="desk-bench-place">
				{bench.index + 1} of {bench.total}
			</span>
			<button
				type="button"
				class="ws-head-btn ws-interactive bb-step"
				title={withKeys('Previous', 'desk-prev')}
				aria-label="Previous from the agent"
				data-testid="desk-bench-prev"
				onclick={() => deskSession.walk(-1)}
			>
				<Icons name="chevron-left" size={14} />
			</button>
			<button
				type="button"
				class="ws-head-btn ws-interactive bb-step"
				title={withKeys('Next', 'desk-next')}
				aria-label="Next from the agent"
				data-testid="desk-bench-next"
				onclick={() => deskSession.walk(1)}
			>
				<Icons name="chevron-right" size={14} />
			</button>
		{/if}
	</div>
{/if}

<style>
	.bb {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
		height: 34px;
		box-sizing: border-box;
		padding: 0 6px 0 12px;
		border-top: 1px solid var(--ws-hairline, var(--ws-border-soft));
		font-size: var(--ws-text-sm, 12.5px);
		line-height: 18px;
		min-width: 0;
	}
	.bb-from {
		flex: none;
		color: var(--ws-ink-3);
	}
	.bb-fill {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.bb-note {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
	}
	.bb-place {
		flex: none;
		color: var(--ws-ink-3);
	}
	.bb-step {
		flex: none;
	}
</style>
