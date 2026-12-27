<!--
  The strip over a thread that works for a goal (DECISIONS I-2650): the way
  back to the goal's page and the goal's one state in words. A sibling that
  asks shows here as "Waiting on you". The lead's own thread is the goal's
  page and has no strip.

  `givesWay`: true when the workspace area has room for GoalBeside and no
  inspector is open. While GoalBeside is visible, this strip hides; when the
  person collapses GoalBeside, this strip appears with an expand toggle.
-->
<script lang="ts">
	import { goalMark, goalProgress } from '$lib/workspace/goals';
	import { goalUiState } from '$lib/workspace/goalUiState.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import Icons from '../shell/Icons.svelte';
	import StepMark from './StepMark.svelte';

	let { givesWay = false }: { givesWay?: boolean } = $props();

	let thread = $derived(workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread);
	let goal = $derived.by(() => {
		const g = thread ? workspaceStore.goalFor(thread.id) : undefined;
		return g && thread && g.machine === thread.machine && g.lead_thread_id !== thread.id ? g : undefined;
	});
	let state = $derived(goal ? workspaceStore.goalStateOf(goal) : undefined);
	let progress = $derived(goal ? goalProgress(goal) : undefined);
	let mark = $derived(state && state.kind !== 'finished' ? goalMark(state) : 'none');
	let shouldGiveWay = $derived(givesWay && !goalUiState.besideCollapsed);
	let canExpandBeside = $derived(givesWay && goalUiState.besideCollapsed);
</script>

{#if goal && state}
	{@const g = goal}
	{@const name = workspaceStore.goalNameOf(g)}
	<div
		class="gst-bar"
		class:gives-way={shouldGiveWay}
		data-state={state.kind}
		data-attention={state.attention ? 'true' : undefined}
	>
		<button
			type="button"
			class="gst ws-interactive"
			data-testid="goal-strip"
			data-state={state.kind}
			data-attention={state.attention ? 'true' : undefined}
			aria-label={`Back to the goal ${name}. ${state.label}${state.kind !== 'finished' && progress?.spoken ? `, ${progress.spoken}` : ''}`}
			onclick={() => workspaceStore.openGoal(g.lead_thread_id, { machine: g.machine })}
		>
			<span class="gst-chev" aria-hidden="true"><Icons name="chevron-left" size={13} /></span>
			<span class="gst-name">{name}</span>
			{#if mark !== 'none'}<StepMark look={mark} />{/if}
			<span class="gst-state">{state.label}</span>
			{#if progress?.label && state.kind !== 'finished' && state.kind !== 'closed'}
				<span class="gst-count ws-tabular" aria-hidden="true">{progress.label}</span>
			{/if}
		</button>
		{#if canExpandBeside}
			<button
				type="button"
				class="gst-expand ws-interactive"
				title="Show goal sidebar"
				aria-label="Show goal sidebar"
				data-testid="goal-beside-expand"
				onclick={() => goalUiState.setBesideCollapsed(false)}
			>
				<Icons name="sidebar-right" size={13} />
			</button>
		{/if}
	</div>
{/if}

<style>
	.gst-bar {
		display: flex;
		align-items: center;
		flex: none;
		width: 100%;
		min-width: 0;
		height: 32px;
		border-bottom: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
	}
	.gst-bar.gives-way {
		display: none;
	}
	.gst {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		height: 100%;
		padding: 0 12px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	.gst-expand {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 24px;
		margin-right: 8px;
		flex: none;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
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
		color: var(--ws-ink-3);
	}
	.gst[data-attention='true']:not([data-state='failed']) .gst-state {
		color: var(--ws-status-approval);
	}
	.gst[data-state='failed'] .gst-state {
		color: var(--ws-status-failed);
	}
	.gst-count {
		flex: none;
		color: var(--ws-ink-3);
	}
	.gst:focus-visible,
	.gst-expand:focus-visible {
		outline: none;
		box-shadow: inset var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gst:hover,
		.gst-expand:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	@media (max-width: 767.98px) {
		.gst-bar {
			height: 36px;
		}
		.gst {
			padding: 0 16px 0 10px;
			font-size: 13px;
		}
	}
</style>
