<!--
  Every goal, in the rail's order: its name, its one state (goalState, said
  in words when it is anything but working), the lead's `now` line and steps
  done over steps. Finished goals come last, under their own heading. Under
  the list: each account the goals' threads draw on, as its
  agent last said, and how much of every limit goals leave for the person.
-->
<script lang="ts">
	import { goalAgents, goalProgress, goalState, goalTitle } from '$lib/workspace/goals';
	import type { Goal, PendingApproval, ThreadSummary } from '$lib/workspace/types';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import { agentName, usageSets } from '$lib/workspace/usageLimits';
	import AccountUsageList from './AccountUsageList.svelte';
	import KeepForMe from './KeepForMe.svelte';

	let {
		goals,
		threads,
		approvals,
		nowMs,
		reserve = 0,
		titles = {},
		machineNames = {},
		onOpenGoal,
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
		onReserve: (percent: number) => Promise<unknown>;
	} = $props();

	let rows = $derived(
		goals.map((goal) => {
			const key = `${goal.machine}/${goal.lead_thread_id}`;
			const state = goalState(goal, threads, usageAccounts.list(goal.machine), { approvals, reserve });
			return { key, goal, state, progress: goalProgress(goal), title: titles[key]?.trim() || goalTitle(goal, 80) };
		})
	);
	// A closed goal is over too: its lead is done, so it sits with the finished ones and says where it stopped.
	const over = (kind: string) => kind === 'finished' || kind === 'closed';
	let open = $derived(rows.filter((r) => !over(r.state.kind)));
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
</script>

<section class="gl" aria-label="Goals" data-testid="goal-list">
	<!-- The shell's header says "Goals". -->
	<h2 class="hk-sr">Goals</h2>

	<div class="gl-scroll ws-scroll">
		<div class="gl-frame">
			<div class="gl-main">
				{#if rows.length === 0}
					<p class="gl-empty">You have no goals.</p>
				{:else}
					{#snippet goalRow(row: (typeof rows)[number])}
						<li>
							<button type="button" class="gl-row ws-interactive" data-testid="goal-row" data-state={row.state.kind} onclick={() => onOpenGoal(row.goal)}>
								<span class="gl-text">
									<span class="gl-name">
										<span class="gl-name-text">{row.title}</span>
										{#if manyMachines}<span class="gl-machine">{machineNames[row.goal.machine] ?? row.goal.machine}</span>{/if}
									</span>
									{#if row.state.kind !== 'finished'}
										<span class="gl-state" data-testid="goal-row-state">{row.state.label}</span>
									{:else}
										<span class="hk-sr">{row.state.label}</span>
									{/if}
									{#if row.goal.now.trim()}<span class="gl-now">{row.goal.now}</span>{/if}
								</span>
								{#if row.progress.label}
									<span class="gl-progress ws-tabular" aria-label={row.progress.spoken}>{row.progress.label}</span>
								{/if}
							</button>
						</li>
					{/snippet}
					{#if open.length > 0}
						<ul class="gl-rows">
							{#each open as row (row.key)}
								{@render goalRow(row)}
							{/each}
						</ul>
					{/if}
					{#if finished.length > 0}
						<h3 class="gl-h gl-h-rows" id="gl-finished-h">Finished</h3>
						<ul class="gl-rows" aria-labelledby="gl-finished-h">
							{#each finished as row (row.key)}
								{@render goalRow(row)}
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
		max-width: 752px;
		margin: 0 auto;
		padding: 0 16px;
	}
	.gl-main,
	.gl-side {
		min-width: 0;
	}
	.gl-main {
		padding: 8px 0;
	}
	.gl-empty {
		margin: 0;
		padding: 12px 0;
		color: var(--ws-ink-2);
		line-height: 20px;
	}
	.gl-rows {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gl-rows > li + li {
		border-top: 1px solid var(--ws-hairline);
	}
	.gl-row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		column-gap: 10px;
		align-items: start;
		width: calc(100% + 16px);
		margin: 0 -8px;
		padding: 12px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: none;
		color: inherit;
		font: inherit;
		line-height: 20px;
		text-align: left;
		cursor: pointer;
	}
	.gl-row:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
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
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gl-machine {
		flex: none;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.gl-state {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 18px;
		color: var(--ws-ink);
	}
	.gl-h-rows {
		margin-top: 8px;
		padding: 14px 0 2px;
		border-top: 1px solid var(--ws-hairline);
		color: var(--ws-ink-3);
		font-weight: 500;
	}
	.gl-row[data-state='closed'] .gl-name-text,
	.gl-row[data-state='finished'] .gl-name-text {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.gl-row[data-state='closed'] .gl-now,
	.gl-row[data-state='finished'] .gl-now {
		color: var(--ws-ink-3);
	}
	.gl-now {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.gl-progress {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.gl-sec {
		padding: 16px 0;
		border-top: 1px solid var(--ws-hairline);
	}
	.gl-h {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		line-height: 18px;
		color: var(--ws-ink-2);
	}
	.gl-group {
		margin: 10px 0 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.gl-accounts {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin: 8px 0 0;
		padding: 0;
		list-style: none;
	}
	.gl-account {
		display: grid;
		grid-template-columns: 84px minmax(0, 1fr);
		align-items: center;
		column-gap: 8px;
	}
	.gl-account-name {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 24px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	/* The list was drawn for the agent picker's foot; here it is a row's value. */
	.gl-account :global(.aul) {
		padding: 0;
		border-top: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
	}
	.gl-account :global(.aul-lines) {
		padding: 3px 6px;
		margin: 0 -6px;
	}

	@media (hover: hover) and (pointer: fine) {
		.gl-row:hover {
			background: var(--ws-hover-canvas);
		}
	}

	/* With width: the list on a reading measure, the accounts beside it. */
	@container goals (min-width: 880px) {
		.gl-frame {
			display: grid;
			grid-template-columns: minmax(0, 620px) minmax(0, 372px);
			column-gap: 48px;
			justify-content: space-between;
			max-width: 1104px;
			padding: 0 32px;
		}
		.gl-main {
			padding: 16px 0;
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
