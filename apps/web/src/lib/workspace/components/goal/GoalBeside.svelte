<!--
  A goal's steps beside one of its workers' threads (DECISIONS I-2651), so
  the goal stays in sight while the person reads a worker: the goal's name,
  which goes back to its page, its one state in words, steps done over
  steps, and the steps with the open thread's own marked. Each step opens
  its worker. Nothing else of the page is here.

  It shows when the centre has the room (1080px) and no right pane is open.
  With less room the thread carries the strip instead (GoalStrip.svelte).
-->
<script lang="ts">
	import { goalProgress, goalThreads, stepView, leadName } from '$lib/workspace/goals';
	import { getWorkspacePortPreviewOpener, workspaceHost } from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons from '../shell/Icons.svelte';
	import GoalSteps from './GoalSteps.svelte';

	let thread = $derived(workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread);
	let goal = $derived.by(() => {
		const g = thread ? workspaceStore.goalFor(thread.id) : undefined;
		return g && thread && g.machine === thread.machine && g.lead_thread_id !== thread.id ? g : undefined;
	});
	let state = $derived(goal ? workspaceStore.goalStateOf(goal) : undefined);
	let progress = $derived(goal ? goalProgress(goal) : undefined);
	let mine = $derived(goal ? goalThreads(goal, workspaceStore.threads) : []);
	let views = $derived(
		goal ? goal.steps.map((s) => stepView(s, mine, workspaceStore.allPendingApprovals, goal.machine)) : []
	);
</script>

{#if goal && state}
	{@const g = goal}
	{@const name = workspaceStore.goalNameOf(g)}
	<aside class="gb" aria-label={`Goal: ${name}`} data-testid="goal-beside">
		<button
			type="button"
			class="gb-head ws-interactive"
			aria-label={`Back to the goal ${name}`}
			onclick={() => workspaceStore.openGoal(g.lead_thread_id, { machine: g.machine })}
		>
			<span class="gb-chev" aria-hidden="true"><Icons name="chevron-left" size={13} /></span>
			<span class="gb-name">{name}</span>
		</button>
		<p class="gb-state" data-attention={state.attention ? 'true' : undefined}>
			<span class="gb-state-word">{state.label}</span>
			{#if progress?.label}
				<span class="gb-count ws-tabular" aria-label={progress.spoken}>{progress.label}</span>
			{/if}
		</p>
		<div class="gb-steps ws-scroll">
			<GoalSteps
				{views}
				goalKind={state.kind}
				nowMs={workspaceStore.nowMs}
				compact
				lead={leadName(mine.find((t) => t.id === g.lead_thread_id))}
				activeThreadId={thread?.id}
				onOpenThread={(id) => void workspaceStore.selectThread(g.machine, id)}
				onOutsideLink={(href, event) =>
					workspaceHost.handleMarkdownLink(href, event, { openPortPreview: getWorkspacePortPreviewOpener() })}
			/>
		</div>
	</aside>
{/if}

<style>
	.gb {
		display: none;
		flex-direction: column;
		flex: none;
		width: 300px;
		min-height: 0;
		box-sizing: border-box;
		border-left: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}
	@container centre (min-width: 1080px) {
		.gb {
			display: flex;
		}
	}
	.gb-head {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
		min-width: 0;
		margin: 8px 8px 0;
		padding: 5px 8px 5px 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink);
		font: inherit;
		font-weight: 600;
		text-align: left;
		cursor: pointer;
	}
	.gb-chev {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-3);
	}
	.gb-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gb-state {
		display: flex;
		align-items: baseline;
		gap: 8px;
		flex: none;
		margin: 0;
		padding: 2px 16px 10px 33px;
		border-bottom: 1px solid var(--ws-hairline);
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
	}
	.gb-state[data-attention='true'] .gb-state-word {
		color: var(--ws-status-approval);
	}
	.gb-count {
		color: var(--ws-ink-3);
	}
	.gb-steps {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 10px 16px 16px;
	}
	.gb-head:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gb-head:hover {
			background: var(--ws-hover-canvas);
		}
	}
</style>
