<!--
  The strip above a thread list in Select mode (DECISIONS I-2632): how many
  threads you picked, the way out, and the sweeps that pick rows for you to
  review. Styles live in workspace.css (.ws-bulk-*); the rail and the phone
  inbox share them.
-->
<script lang="ts">
	import type { ThreadBulkSelect } from '$lib/workspace/bulkSelect.svelte';

	let {
		bulk,
		variant = 'rail',
		showCancel = true
	}: {
		bulk: ThreadBulkSelect;
		variant?: 'rail' | 'inbox';
		/** The phone inbox puts Cancel in its header instead. */
		showCancel?: boolean;
	} = $props();

	let idleCount = $derived(bulk.idleKeys.length);
	let doneCount = $derived(bulk.doneKeys.length);
</script>

<div
	class="ws-bulk-strip"
	class:ws-bulk-strip--inbox={variant === 'inbox'}
	role="toolbar"
	aria-label="Select threads"
	data-testid="ws-bulk-strip"
>
	<div class="ws-bulk-strip-row">
		<span class="ws-bulk-count ws-tabular" role="status">
			{bulk.count > 0 ? `${bulk.count} selected` : 'Select threads'}
		</span>
		{#if showCancel}
			<button
				type="button"
				class="ws-bulk-cancel ws-interactive"
				disabled={bulk.busy !== null}
				onclick={() => bulk.exit()}
			>
				Cancel
			</button>
		{/if}
	</div>
	<div class="ws-bulk-pills">
		{#if idleCount > 0}
			<button
				type="button"
				class="ws-bulk-pill ws-interactive"
				aria-pressed={bulk.sweepPressed('idle')}
				title="Select open unpinned idle threads untouched for 3+ days"
				data-sweep="idle"
				onclick={() => bulk.sweep('idle')}
			>
				<span>Idle 3d+</span>
				<span class="ws-bulk-pill-count">({idleCount})</span>
			</button>
		{/if}
		{#if doneCount > 0}
			<button
				type="button"
				class="ws-bulk-pill ws-interactive"
				aria-pressed={bulk.sweepPressed('done')}
				title="Select every thread under Done"
				data-sweep="done"
				onclick={() => bulk.sweep('done')}
			>
				<span>Done</span>
				<span class="ws-bulk-pill-count">({doneCount})</span>
			</button>
		{/if}
		{#if bulk.count > 0}
			<button
				type="button"
				class="ws-bulk-pill ws-bulk-pill--plain ws-interactive"
				data-sweep="clear"
				onclick={() => bulk.clear()}
			>
				Deselect
			</button>
		{/if}
	</div>
</div>
