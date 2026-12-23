<!--
  The strip over a thread that works for a goal (DECISIONS I-2650): the way
  back to the goal's page, the goal's one state in words, and steps done over
  steps. A sibling that asks shows here as "Waiting on you". The lead's own
  thread is the goal's page and has no strip.

  `givesWay`: the goal's steps may stand beside the thread (GoalBeside.svelte).
  Where the centre has the room for them, this strip is not shown.
-->
<script lang="ts">
	import { goalProgress } from '$lib/workspace/goals';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons from '../shell/Icons.svelte';

	let { givesWay = false }: { givesWay?: boolean } = $props();

	let thread = $derived(workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread);
	let goal = $derived.by(() => {
		const g = thread ? workspaceStore.goalFor(thread.id) : undefined;
		return g && thread && g.machine === thread.machine && g.lead_thread_id !== thread.id ? g : undefined;
	});
	let state = $derived(goal ? workspaceStore.goalStateOf(goal) : undefined);
	let progress = $derived(goal ? goalProgress(goal) : undefined);
</script>

{#if goal && state}
	{@const g = goal}
	{@const name = workspaceStore.goalNameOf(g)}
	<button
		type="button"
		class="gst ws-interactive"
		class:gives-way={givesWay}
		data-testid="goal-strip"
		data-state={state.kind}
		data-attention={state.attention ? 'true' : undefined}
		aria-label={`Back to the goal ${name}. ${state.label}${progress?.spoken ? `, ${progress.spoken}` : ''}`}
		onclick={() => workspaceStore.openGoal(g.lead_thread_id, { machine: g.machine })}
	>
		<span class="gst-chev" aria-hidden="true"><Icons name="chevron-left" size={13} /></span>
		<span class="gst-name">{name}</span>
		<span class="gst-state">{state.label}</span>
		{#if progress?.label}
			<span class="gst-count ws-tabular" aria-hidden="true">{progress.label}</span>
		{/if}
	</button>
{/if}

<style>
	.gst {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: none;
		width: 100%;
		min-width: 0;
		height: 32px;
		padding: 0 16px 0 12px;
		border: 0;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	@container centre (min-width: 1080px) {
		.gst.gives-way {
			display: none;
		}
	}
	.gst-chev {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}
	.gst-name {
		flex: 0 1 auto;
		min-width: 0;
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gst-state {
		flex: none;
		white-space: nowrap;
	}
	.gst[data-attention='true'] .gst-state {
		color: var(--ws-status-approval);
	}
	.gst-count {
		flex: none;
		color: var(--ws-ink-3);
	}
	.gst:focus-visible {
		outline: none;
		box-shadow: inset var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gst:hover {
			background: var(--ws-hover-canvas);
		}
	}
	@media (max-width: 767.98px) {
		.gst {
			height: 36px;
			padding: 0 16px 0 10px;
			font-size: 13px;
		}
	}
</style>
