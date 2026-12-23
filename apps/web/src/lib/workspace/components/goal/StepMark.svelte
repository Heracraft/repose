<!--
  The mark in front of a step. It stands still and is ink, a failure aside: the
  rail's row has the one spinner and the one amber dot of a goal, and the line
  under the step says the rest.
-->
<script lang="ts">
	import type { GoalMark, StepLook } from '$lib/workspace/goals';

	let { look, label }: { look: StepLook | GoalMark; label?: string } = $props();
</script>

<span class="sm" data-look={look} role={label ? 'img' : undefined} aria-label={label} aria-hidden={label ? undefined : 'true'}>
	{#if look === 'failed'}
		<span class="ws-status-dot ws-status-dot--failed"></span>
	{:else}
		<svg viewBox="0 0 14 14" width="14" height="14" fill="none">
			{#if look === 'done' || look === 'finished'}
				<path d="M3.2 7.4l2.5 2.5 5.1-5.6" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
			{:else if look === 'paused'}
				<path d="M5 3.5v7M9 3.5v7" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
			{:else if look === 'held'}
				<!-- The clock the rail uses for a held goal: it waits for a time, not for the person. -->
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" />
				<path d="M7 4.3V7l1.9 1.2" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" />
			{:else if look === 'blocked'}
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" />
				<path d="M4.6 7h4.8" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
			{:else if look === 'working' || look === 'waiting' || look === 'doing' || look === 'stalled'}
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" />
				<path d="M7 4a3 3 0 0 1 0 6z" fill="currentColor" />
			{:else if look === 'todo'}
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" />
			{/if}
		</svg>
	{/if}
</span>

<style>
	.sm {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 14px;
		flex: none;
		color: var(--ws-ink-2);
	}
	.sm[data-look='done'],
	.sm[data-look='finished'],
	.sm[data-look='todo'] {
		color: var(--ws-ink-3);
	}
	.sm[data-look='blocked'],
	.sm[data-look='paused'] {
		color: var(--ws-ink);
	}
	.sm[data-look='none'] {
		visibility: hidden;
	}
</style>
