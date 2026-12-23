<!--
  A goal's page, in the centre, on its lead's thread (DECISIONS I-2650). The
  canvas mounts it above the thread's own composer and gives it the last
  exchange with the lead. This file reads the store; GoalPanel takes what it
  shows as props.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { readGoalSeen, writeGoalSeen, type Proof, type StepView } from '$lib/workspace/goals';
	import { getWorkspacePortPreviewOpener, handleLocalhostMarkdownLink, workspaceHost } from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Goal } from '$lib/workspace/types';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import GoalPanel from './GoalPanel.svelte';

	let {
		goal,
		view,
		exchange
	}: {
		goal: Goal;
		/** `log` while the canvas shows the lead's thread under the goal's top. */
		view: 'page' | 'log';
		exchange?: Snippet;
	} = $props();

	let threads = $derived(workspaceStore.threads);

	// When the person last looked at this goal. Read once as the goal opens, so
	// the "new" line holds still while they read; written as it opens and
	// again as they leave, so what they saw is not new next time.
	let seenAt = $state<string | undefined>(undefined);
	let goalKey = $derived(`${goal.machine}/${goal.lead_thread_id}`);
	$effect(() => {
		if (typeof localStorage === 'undefined') return;
		const at = goalKey.indexOf('/');
		const id = { machine: goalKey.slice(0, at), lead_thread_id: goalKey.slice(at + 1) };
		seenAt = readGoalSeen(localStorage, id);
		writeGoalSeen(localStorage, id, new Date().toISOString());
		return () => writeGoalSeen(localStorage, id, new Date().toISOString());
	});

	function openProof(g: Goal, proof: Proof, step: StepView): void {
		const threadId = step.thread?.id ?? g.lead_thread_id;
		const worktree = threads.find((t) => t.machine === g.machine && t.id === threadId)?.worktree;
		if (proof.kind === 'commit') {
			workspaceStore.openCommit({ machine: g.machine, sha: proof.sha, worktree, threadId });
		} else if (proof.kind === 'file') {
			// In the worktree of the thread that made it.
			workspaceStore.openFile(proof.path, {
				startLine: proof.startLine,
				endLine: proof.endLine,
				worktree: proof.path.startsWith('/') ? undefined : worktree
			});
		}
	}

	/** A search in the lead's log shows the log too, so it closes with it. */
	function toggleLog(): void {
		if (view === 'log') workspaceStore.findInThreadOpen = false;
		workspaceStore.setGoalLog(view !== 'log');
	}

	function outsideLink(href: string, event: MouseEvent): boolean {
		return workspaceHost.handleMarkdownLink(href, event, { openPortPreview: getWorkspacePortPreviewOpener() });
	}

	/** A page the machine serves opens in Preview, in the browser as on the desktop: this laptop may not have the port. */
	function openLink(href: string, event: MouseEvent): boolean {
		return handleLocalhostMarkdownLink(workspaceHost, href, event, { openPortPreview: getWorkspacePortPreviewOpener() });
	}
</script>

<GoalPanel
	{goal}
	title={workspaceStore.goalNameOf(goal)}
	{threads}
	approvals={workspaceStore.allPendingApprovals}
	leadQueue={workspaceStore.activeThread?.queue}
	accounts={usageAccounts.list(goal.machine)}
	nowMs={workspaceStore.nowMs}
	{seenAt}
	reserve={workspaceStore.usageReserve}
	{view}
	{exchange}
	onToggleLog={goal.steps.length > 0 ? toggleLog : undefined}
	onPause={() => workspaceStore.pauseGoal(goal.lead_thread_id, { machine: goal.machine })}
	onResume={() => workspaceStore.resumeGoal(goal.lead_thread_id, { machine: goal.machine })}
	onMarkAllDone={() => workspaceStore.openGoalAction('done', goal)}
	onContinue={() => workspaceStore.messageLead(goal.lead_thread_id, 'Continue with the goal.', { machine: goal.machine })}
	onReserve={(percent) => workspaceStore.setUsageReserve(percent)}
	onOpenThread={(id) => void workspaceStore.selectThread(goal.machine, id)}
	onOpenProof={(proof, step) => openProof(goal, proof, step)}
	onOutsideLink={outsideLink}
	onOpenLink={openLink}
/>
