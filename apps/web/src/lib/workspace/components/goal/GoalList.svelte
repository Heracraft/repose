<!--
  Every goal, sorted attention-first: waiting, failed, blocked, stalled,
  working, held, paused, then finished under their own heading.
  Direction 3 — Focus-First prioritization:
  - Open goals stand out at full contrast on elevated cards with live state and
    outcome summary.
  - Finished goals recede into sleek compact single-line summary rows with
    zero repetitive checkmarks or 4/4 fractions.
-->
<script lang="ts">
	import {
		goalAgents,
		goalMark,
		goalProgress,
		goalSortRank,
		goalState,
		goalTitle,
		shortAge
	} from '$lib/workspace/goals';
	import type { Goal, PendingApproval, ThreadSummary } from '$lib/workspace/types';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import { agentName, usageSets } from '$lib/workspace/usageLimits';
	import Icons from '../shell/Icons.svelte';
	import AccountUsageList from './AccountUsageList.svelte';
	import KeepForMe from './KeepForMe.svelte';
	import StepMark from './StepMark.svelte';

	let {
		goals,
		threads,
		approvals,
		nowMs,
		reserve = 0,
		titles = {},
		machineNames = {},
		onOpenGoal,
		onNewGoal,
		onReserve
	}: {
		goals: readonly Goal[];
		threads: readonly ThreadSummary[];
		approvals: readonly PendingApproval[];
		nowMs: number;
		reserve?: number;
		/** "machine/lead" to the one name the rail and the goal's page use for that goal. */
		titles?: Record<string, string>;
		/** slug to the name the person sees. */
		machineNames?: Record<string, string>;
		onOpenGoal: (goal: Goal) => void;
		onNewGoal?: () => void;
		onReserve: (percent: number) => Promise<unknown>;
	} = $props();

	let rows = $derived(
		goals.map((goal, idx) => {
			const key = `${goal.machine}/${goal.lead_thread_id}`;
			const state = goalState(goal, threads, usageAccounts.list(goal.machine), { approvals, reserve });
			return {
				idx,
				key,
				goal,
				state,
				mark: goalMark(state),
				progress: goalProgress(goal),
				title: titles[key]?.trim() || goalTitle(goal, 80)
			};
		})
	);
	const over = (kind: string) => kind === 'finished' || kind === 'closed';
	let open = $derived(
		rows
			.filter((r) => !over(r.state.kind))
			.sort((a, b) => goalSortRank(a.state) - goalSortRank(b.state) || a.idx - b.idx)
	);
	let finished = $derived(rows.filter((r) => over(r.state.kind)));
	let machines = $derived(Array.from(new Set(goals.map((g) => g.machine))));
	let manyMachines = $derived(machines.length > 1);

	/** Per machine, the agents whose account has said something. */
	let accounts = $derived(
		machines
			.map((machine) => {
				const now = usageAccounts.now(machine, nowMs);
				const list = usageAccounts.list(machine);
				const agents = goalAgents(
					goals.filter((g) => g.machine === machine),
					threads
				).filter((a) => usageSets(list, a.agent, a.model, now).length > 0);
				return { machine, agents };
			})
			.filter((m) => m.agents.length > 0)
	);

	function stalePrefix(row: (typeof rows)[number]): string {
		if (row.state.kind === 'working') return '';
		const age = shortAge(row.goal.now_at, nowMs);
		if (!age) return '';
		return age === 'now' ? 'Just now · ' : `${age} ago · `;
	}

	function finishedAge(row: (typeof rows)[number]): string {
		return shortAge(row.goal.finished_at || row.goal.now_at || row.goal.updated_at, nowMs);
	}
</script>

<section class="gl" aria-label="Goals" data-testid="goal-list">
	<!-- The shell's header says "Goals". -->
	<h2 class="hk-sr">Goals</h2>

	<div class="gl-scroll ws-scroll">
		<div class="gl-frame">
			<div class="gl-main">
				{#if rows.length === 0}
					<div class="gl-empty-wrap">
						<p class="gl-empty">You have no goals.</p>
						{#if onNewGoal}
							<button
								type="button"
								class="gl-new-btn ws-btn-sm ws-interactive"
								data-testid="goals-new-btn"
								onclick={onNewGoal}
							>
								<Icons name="plus" size={12} />
								<span>New goal</span>
							</button>
						{/if}
					</div>
				{:else}
					{#if onNewGoal}
						<div class="gl-head-row">
							<span class="gl-head-meta ws-tabular">
								{#if open.length > 0}
									{open.length} {open.length === 1 ? 'active goal' : 'active goals'}
								{:else}
									All goals finished
								{/if}
							</span>
							<button
								type="button"
								class="gl-new-btn ws-btn-sm ws-interactive"
								data-testid="goals-new-btn"
								onclick={onNewGoal}
							>
								<Icons name="plus" size={12} />
								<span>New goal</span>
							</button>
						</div>
					{/if}

					{#if open.length > 0}
						<ul class="gl-open-cards">
							{#each open as row (row.key)}
								<li>
									<button
										type="button"
										class="gl-card ws-interactive"
										data-testid="goal-row"
										data-state={row.state.kind}
										data-attention={row.state.attention ? 'true' : undefined}
										onclick={() => onOpenGoal(row.goal)}
									>
										<span class="gl-mark">
											{#if row.mark !== 'none'}
												<StepMark look={row.mark} />
											{:else}
												<StepMark look="doing" />
											{/if}
										</span>
										<span class="gl-text">
											<span class="gl-name">
												<span class="gl-name-text">{row.title}</span>
												{#if manyMachines}<span class="gl-machine">{machineNames[row.goal.machine] ?? row.goal.machine}</span>{/if}
											</span>
											<span class="gl-state" data-testid="goal-row-state">{row.state.label}</span>
											{#if row.goal.now.trim()}
												{@const prefix = stalePrefix(row)}
												<span class="gl-now">
													{#if prefix}<span class="gl-now-age">{prefix}</span>{/if}{row.goal.now}
												</span>
											{/if}
										</span>
										{#if row.progress.label}
											<span class="gl-progress ws-tabular" aria-label={row.progress.spoken}>{row.progress.label}</span>
										{/if}
									</button>
								</li>
							{/each}
						</ul>
					{/if}

					{#if finished.length > 0}
						<h3 class="gl-h gl-h-rows" id="gl-finished-h">
							<span>Finished</span>
							<span class="gl-h-count ws-tabular">{finished.length}</span>
						</h3>
						<ul class="gl-finished-rows" aria-labelledby="gl-finished-h">
							{#each finished as row (row.key)}
								{@const age = finishedAge(row)}
								<li>
									<button
										type="button"
										class="gl-row-done ws-interactive"
										data-testid="goal-row"
										data-state={row.state.kind}
										onclick={() => onOpenGoal(row.goal)}
									>
										<span class="gl-done-dot" aria-hidden="true"></span>
										<span class="gl-done-title">{row.title}</span>
										{#if manyMachines}
											<span class="gl-machine">{machineNames[row.goal.machine] ?? row.goal.machine}</span>
										{/if}
										{#if row.state.kind === 'closed'}
											<span class="gl-done-meta" data-testid="goal-row-state">{row.state.label}</span>
										{:else}
											<span class="hk-sr">{row.state.label}</span>
											{#if age}
												<span class="gl-done-meta ws-tabular">{age}</span>
											{/if}
										{/if}
									</button>
								</li>
							{/each}
						</ul>
					{/if}
				{/if}
			</div>

			<div class="gl-side">
				{#if accounts.length > 0}
					<section class="gl-sec" aria-labelledby="gl-accounts-h">
						<h3 class="gl-h" id="gl-accounts-h">Accounts</h3>
						{#each accounts as group (group.machine)}
							{#if manyMachines}<p class="gl-group">{machineNames[group.machine] ?? group.machine}</p>{/if}
							<ul class="gl-accounts">
								{#each group.agents as a (a.agent)}
									<li class="gl-account">
										<span class="gl-account-name">{agentName(a.agent)}</span>
										<AccountUsageList machine={group.machine} agent={a.agent} model={a.model} />
									</li>
								{/each}
							</ul>
						{/each}
					</section>
				{/if}

				<section class="gl-sec" aria-labelledby="gl-keep-h">
					<KeepForMe {reserve} headingId="gl-keep-h" {onReserve} />
				</section>
			</div>
		</div>
	</div>
</section>

<style>
	.gl {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-height: 0;
		min-width: 0;
		height: 100%;
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}
	.gl-scroll {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		container-type: inline-size;
		container-name: goals;
	}
	.gl-frame {
		box-sizing: border-box;
		width: 100%;
		max-width: 760px;
		margin: 0 auto;
		padding: 0 20px 48px;
	}
	.gl-main,
	.gl-side {
		min-width: 0;
	}
	.gl-main {
		padding: 18px 0;
	}
	.gl-head-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding-bottom: 14px;
		margin-bottom: 12px;
		border-bottom: 1px solid var(--ws-hairline);
	}
	.gl-head-meta {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.gl-empty-wrap {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 12px;
		padding: 20px 0;
	}
	.gl-empty {
		margin: 0;
		color: var(--ws-ink-2);
		line-height: 20px;
	}
	.gl-new-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font-weight: 500;
	}
	.gl-new-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	/* ---- Elevated open/active goal cards */
	.gl-open-cards {
		display: flex;
		flex-direction: column;
		gap: 10px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gl-card {
		position: relative;
		display: grid;
		grid-template-columns: 14px minmax(0, 1fr) auto;
		column-gap: 12px;
		align-items: start;
		width: 100%;
		padding: 14px 16px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md, 10px);
		background: var(--ws-panel-card-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink);
		font: inherit;
		line-height: 20px;
		text-align: left;
		cursor: pointer;
		overflow: hidden;
		box-sizing: border-box;
		transition: border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gl-card[data-attention='true']:not([data-state='failed'])::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: 2px;
		background: var(--ws-status-approval);
	}
	.gl-card[data-state='failed']::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: 2px;
		background: var(--ws-status-failed);
	}
	.gl-card[data-state='working']::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: 2px;
		background: var(--ws-status-working);
	}
	.gl-card:focus-visible,
	.gl-row-done:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gl-mark {
		display: inline-flex;
		align-items: center;
		height: 21px;
	}
	.gl-text {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.gl-name {
		display: flex;
		align-items: baseline;
		gap: 8px;
		min-width: 0;
	}
	.gl-name-text {
		min-width: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		letter-spacing: -0.01em;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gl-machine {
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.gl-state {
		margin-top: 1px;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 18px;
		color: var(--ws-ink-2);
	}
	.gl-card[data-state='working'] .gl-state {
		color: var(--ws-ink);
	}
	.gl-card[data-attention='true']:not([data-state='failed']) .gl-state {
		color: var(--ws-status-approval);
	}
	.gl-card[data-state='failed'] .gl-state {
		color: var(--ws-status-failed);
	}
	.gl-now {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		margin-top: 4px;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.gl-now-age {
		color: var(--ws-ink-3);
	}
	.gl-progress {
		display: inline-flex;
		align-items: center;
		height: 20px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm, 6px);
		background: var(--ws-surface-subtle);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
		white-space: nowrap;
	}

	/* ---- Receded single-line finished goals */
	.gl-h-rows {
		display: flex;
		align-items: baseline;
		gap: 7px;
		margin-top: 22px;
		padding: 16px 0 6px;
		border-top: 1px solid var(--ws-hairline);
	}
	.gl-open-cards + .gl-h-rows {
		margin-top: 24px;
	}
	.gl-h-count {
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.gl-finished-rows {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gl-row-done {
		display: flex;
		align-items: center;
		gap: 10px;
		width: calc(100% + 16px);
		margin: 0 -8px;
		padding: 7px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-md);
		line-height: 20px;
		text-align: left;
		cursor: pointer;
	}
	.gl-done-dot {
		display: inline-block;
		width: 4px;
		height: 4px;
		margin: 0 5px;
		border-radius: var(--ws-radius-pill, 999px);
		background: var(--ws-border-hover);
		flex: none;
	}
	.gl-done-title {
		flex: 1 1 auto;
		min-width: 0;
		font-weight: 400;
		color: var(--ws-ink-2);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gl-done-meta {
		flex: none;
		margin-left: auto;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.gl-sec {
		padding: 18px 0;
		border-top: 1px solid var(--ws-hairline);
	}
	.gl-h {
		margin: 0;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		letter-spacing: 0.01em;
		line-height: 18px;
		color: var(--ws-ink-3);
	}
	.gl-group {
		margin: 10px 0 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.gl-accounts {
		display: flex;
		flex-direction: column;
		gap: 8px;
		margin: 10px 0 0;
		padding: 0;
		list-style: none;
	}
	.gl-account {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		padding: 6px 0;
	}
	.gl-account + .gl-account {
		border-top: 1px solid var(--ws-hairline);
	}
	.gl-account-name {
		font-size: var(--ws-text-sm);
		font-weight: 600;
		line-height: 18px;
		color: var(--ws-ink);
	}
	.gl-account :global(.aul) {
		padding: 0;
		border-top: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
	}
	.gl-account :global(.aul-lines) {
		padding: 4px 6px;
		margin: 0 -6px;
	}
	.gl-account :global(.aul-say) {
		white-space: normal;
		overflow-wrap: anywhere;
	}

	@media (hover: hover) and (pointer: fine) {
		.gl-card:hover {
			border-color: var(--ws-border-strong);
		}
		.gl-row-done:hover {
			background: var(--ws-hover-canvas);
		}
		.gl-row-done:hover .gl-done-title {
			color: var(--ws-ink);
		}
		.gl-new-btn:hover {
			opacity: 0.9;
		}
	}

	/* With width: the list on a reading measure, the accounts beside it. */
	@container goals (min-width: 880px) {
		.gl-frame {
			display: grid;
			grid-template-columns: minmax(0, 620px) minmax(0, 380px);
			column-gap: 48px;
			justify-content: space-between;
			max-width: 1104px;
			padding: 0 32px 48px;
		}
		.gl-main {
			padding: 20px 0;
		}
		.gl-side {
			padding-top: 8px;
		}
		.gl-side > .gl-sec:first-child {
			border-top: 0;
		}
		.gl-sec {
			padding: 20px 0;
		}
	}
</style>
