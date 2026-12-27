<!--
  The mark in front of a goal, step, or worker. Distinct per state so a
  person can scan active, waiting, stalled, blocked, failed, paused, held,
  done, and to-do items at a glance, using the still WorkMark for working.
-->
<script lang="ts">
	import type { GoalMark, StepLook } from '$lib/workspace/goals';
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';

	let { look, label }: { look: StepLook | GoalMark; label?: string } = $props();
</script>

<span
	class="sm"
	data-look={look}
	role={label ? 'img' : undefined}
	aria-label={label}
	aria-hidden={label ? undefined : 'true'}
>
	{#if look === 'failed'}
		<span class="ws-status-dot ws-status-dot--failed"></span>
	{:else if look === 'waiting'}
		<span class="ws-status-dot ws-status-dot--approval"></span>
	{:else if look === 'working'}
		<WorkMark thread size={14} />
	{:else}
		<svg viewBox="0 0 14 14" width="14" height="14" fill="none">
			{#if look === 'done' || look === 'finished'}
				<path d="M3.2 7.4l2.5 2.5 5.1-5.6" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
			{:else if look === 'paused'}
				<path d="M5 3.5v7M9 3.5v7" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
			{:else if look === 'held'}
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" />
				<path d="M7 4.3V7l1.9 1.2" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" />
			{:else if look === 'blocked'}
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" />
				<path d="M4.6 7h4.8" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
			{:else if look === 'stalled'}
				<circle cx="7" cy="7" r="5" stroke="currentColor" stroke-width="1.4" stroke-dasharray="2.5 2" />
				<circle cx="7" cy="7" r="1.4" fill="currentColor" />
			{:else if look === 'doing'}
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
	.sm[data-look='working'] {
		color: var(--ws-accent);
	}
	.sm[data-look='waiting'],
	.sm[data-look='stalled'],
	.sm[data-look='blocked'] {
		color: var(--ws-status-approval);
	}
	.sm[data-look='failed'] {
		color: var(--ws-status-failed);
	}
	.sm[data-look='done'],
	.sm[data-look='finished'],
	.sm[data-look='todo'] {
		color: var(--ws-ink-3);
	}
	.sm[data-look='paused'],
	.sm[data-look='held'] {
		color: var(--ws-ink-2);
	}
	.sm[data-look='none'] {
		visibility: hidden;
	}
</style>
