<!--
  A goal's steps standing full-height beside one of its workers' threads
  (DECISIONS I-2651). Aligns with the 48px top header, carries a 2px monochrome
  progress hairline along the header bottom, elevates the active worker step,
  and collapses to the strip above the thread when dismissed.
-->
<script lang="ts">
	import {
		goalMark,
		goalProgress,
		goalThreads,
		inferGoalRepo,
		reportsWaiting,
		stepView
	} from '$lib/workspace/goals';
	import { goalUiState } from '$lib/workspace/goalUiState.svelte';
	import {
		getWorkspacePortPreviewOpener,
		handleLocalhostMarkdownLink,
		workspaceHost
	} from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { workspaceThreadCache } from '$lib/workspace/threadCache';
	import Icons from '../shell/Icons.svelte';
	import GoalSteps from './GoalSteps.svelte';
	import StepMark from './StepMark.svelte';

	let thread = $derived(workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread);
	let goal = $derived.by(() => {
		const g = thread ? workspaceStore.goalFor(thread.id) : undefined;
		return g && thread && g.machine === thread.machine && g.lead_thread_id !== thread.id ? g : undefined;
	});
	let state = $derived(goal ? workspaceStore.goalStateOf(goal) : undefined);
	let progress = $derived(goal ? goalProgress(goal) : undefined);
	let progressPct = $derived(
		progress && progress.total > 0
			? Math.min(100, Math.max(0, Math.round((progress.done / progress.total) * 100)))
			: 0
	);
	let mine = $derived(goal ? goalThreads(goal, workspaceStore.threads) : []);
	let leadThread = $derived(goal ? mine.find((t) => t.id === goal.lead_thread_id) : undefined);
	let leadQueue = $derived.by(() => {
		if (!goal) return undefined;
		void goal.revision;
		void leadThread?.updated_at;
		void leadThread?.status;
		return workspaceThreadCache.getDetail(goal.machine, goal.lead_thread_id)?.detail.queue;
	});
	let repo = $derived.by(() => {
		if (!goal) return undefined;
		const storeExt = workspaceStore as typeof workspaceStore & { activeRepoSlug?: string };
		const machine = workspaceStore.machines.find((m) => m.slug === goal.machine);
		return inferGoalRepo(goal, workspaceStore.threads, {
			repo: storeExt.activeRepoSlug,
			defaultRepo: machine?.default_repo
		});
	});
	let views = $derived(
		goal
			? goal.steps.map((s) =>
					stepView(s, mine, workspaceStore.allPendingApprovals, goal.machine, {
						reportsFrom: reportsWaiting(leadQueue),
						repo
					})
				)
			: []
	);
	let mark = $derived(state ? goalMark(state) : 'none');
	let showAlertRow = $derived(
		Boolean(
			state &&
				state.kind !== 'finished' &&
				state.kind !== 'working' &&
				(state.attention || state.kind === 'paused' || state.kind === 'held' || state.kind === 'closed')
		)
	);
	function syncOverflowTitle(el: HTMLElement, text: string): void {
		const target = el.querySelector<HTMLElement>('.gb-name') ?? el;
		el.title = target.scrollWidth > target.clientWidth + 1 ? text : '';
	}
</script>

{#if goal && state && !goalUiState.besideCollapsed}
	{@const g = goal}
	{@const name = workspaceStore.goalNameOf(g)}
	<aside class="gb" aria-label={`Goal: ${name}`} data-testid="goal-beside">
		<header class="gb-head-row">
			<button
				type="button"
				class="gb-head ws-interactive"
				aria-label={`Back to the goal ${name}`}
				onmouseenter={(e) => syncOverflowTitle(e.currentTarget, name)}
				onclick={() => workspaceStore.openGoal(g.lead_thread_id, { machine: g.machine })}
			>
				<span class="gb-chev" aria-hidden="true"><Icons name="chevron-left" size={14} /></span>
				<span class="gb-name">{name}</span>
			</button>
			<button
				type="button"
				class="gb-collapse ws-interactive"
				title="Hide goal sidebar"
				aria-label="Hide goal sidebar"
				data-testid="goal-beside-collapse"
				onclick={() => goalUiState.setBesideCollapsed(true)}
			>
				<Icons name="sidebar-right" size={14} />
			</button>
			{#if progress && progress.total > 0}
				<div
					class="gb-progress"
					role="progressbar"
					aria-label={progress.spoken}
					aria-valuemin={0}
					aria-valuemax={progress.total}
					aria-valuenow={progress.done}
				>
					<span
						class="gb-progress-fill"
						data-kind={state.kind}
						data-attention={state.attention ? 'true' : undefined}
						style:width="{progressPct}%"
					></span>
				</div>
			{/if}
		</header>
		{#if showAlertRow}
			<p
				class="gb-state"
				data-kind={state.kind}
				data-attention={state.attention ? 'true' : undefined}
			>
				{#if mark !== 'none'}<StepMark look={mark} />{/if}
				<span class="gb-state-word">{state.label}</span>
			</p>
		{/if}
		<div class="gb-steps ws-scroll">
			<GoalSteps
				{views}
				goalKind={state.kind}
				nowMs={workspaceStore.nowMs}
				compact
				activeThreadId={thread?.id}
				onOpenThread={(id) => void workspaceStore.selectThread(g.machine, id)}
				onOutsideLink={(href, event) =>
					handleLocalhostMarkdownLink(workspaceHost, href, event, {
						openPortPreview: getWorkspacePortPreviewOpener()
					}) ||
					workspaceHost.handleMarkdownLink(href, event, {
						openPortPreview: getWorkspacePortPreviewOpener()
					})}
			/>
		</div>
	</aside>
{/if}

<style>
	.gb {
		display: flex;
		flex-direction: column;
		flex: none;
		width: 264px;
		height: 100%;
		min-height: 0;
		box-sizing: border-box;
		border-left: 1px solid var(--ws-hairline);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}
	.gb-head-row {
		position: relative;
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
		height: var(--ws-header-h, 48px);
		min-height: var(--ws-header-h, 48px);
		min-width: 0;
		padding: 0 10px 0 8px;
		box-sizing: border-box;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gb-head {
		display: flex;
		align-items: center;
		gap: 5px;
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 6px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 600;
		letter-spacing: -0.01em;
		text-align: left;
		cursor: pointer;
	}
	.gb-collapse {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		flex: none;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink-3);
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
	.gb-progress {
		position: absolute;
		left: 0;
		right: 0;
		bottom: -1px;
		height: 2px;
		background: transparent;
		overflow: hidden;
		pointer-events: none;
	}
	.gb-progress-fill {
		display: block;
		height: 100%;
		background: var(--ws-ink-2);
		transition: width var(--ws-dur-pane, 200ms) var(--ws-ease-out, ease-out);
	}
	.gb-progress-fill[data-kind='finished'],
	.gb-progress-fill[data-kind='closed'] {
		background: var(--ws-border-strong);
	}
	.gb-progress-fill[data-attention='true']:not([data-kind='failed']) {
		background: var(--ws-status-approval);
	}
	.gb-progress-fill[data-kind='failed'] {
		background: var(--ws-status-failed);
	}
	.gb-state {
		display: flex;
		align-items: center;
		gap: 6px;
		flex: none;
		margin: 0;
		padding: 7px 14px;
		border-bottom: 1px solid var(--ws-hairline);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 16px;
		color: var(--ws-ink-2);
	}
	.gb-state-word {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gb-state[data-attention='true']:not([data-kind='failed']) .gb-state-word {
		color: var(--ws-status-approval);
	}
	.gb-state[data-kind='failed'] .gb-state-word {
		color: var(--ws-status-failed);
	}
	.gb-steps {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 12px 10px 20px;
	}
	.gb-head:focus-visible,
	.gb-collapse:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.gb-head:hover,
		.gb-collapse:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.gb-head:hover .gb-chev {
			color: var(--ws-ink-2);
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.gb-progress-fill {
			transition: none;
		}
	}
</style>
