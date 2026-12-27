<!--
  All goals, in the centre (DECISIONS I-2650). The rail's "Goals" entry opens it;
  a row opens that goal's page. This file reads the store; GoalList takes
  what it shows as props.
-->
<script lang="ts">
	import { goalTitle } from '$lib/workspace/goals';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import GoalList from './GoalList.svelte';

	let machineNames = $derived(Object.fromEntries(workspaceStore.machines.map((m) => [m.slug, m.name || m.slug])));
	// One name per goal on every surface: its group's, else the goal's own.
	let titles = $derived(
		Object.fromEntries(
			workspaceStore.goals.map((g) => [
				`${g.machine}/${g.lead_thread_id}`,
				workspaceStore.goalNameOf(g) || goalTitle(g, 80)
			])
		)
	);
</script>

<GoalList
	goals={workspaceStore.goals}
	threads={workspaceStore.threads}
	approvals={workspaceStore.allPendingApprovals}
	nowMs={workspaceStore.nowMs}
	reserve={workspaceStore.usageReserve}
	{titles}
	{machineNames}
	onOpenGoal={(g) => workspaceStore.openGoal(g.lead_thread_id, { machine: g.machine })}
	onNewGoal={workspaceStore.goalsSupported ? () => workspaceStore.openStartGoalDialog() : undefined}
	onReserve={(percent) => workspaceStore.setUsageReserve(percent)}
/>
