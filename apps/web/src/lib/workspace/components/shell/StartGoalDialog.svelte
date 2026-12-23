<!--
  Starts a goal (docs/interfaces/workspace-goals.md, DECISIONS I-2650): the
  person's words, the agent and model that lead it, Start. Opened from the
  rail, the command palette, a group's menu and a thread's "Give it a goal";
  the store holds what it was opened for.

  The lead starts from the composer's agent, model and effort. The workers take
  after the lead until the person picks another; that pick is remembered in
  this browser (DECISIONS I-2653).
-->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { setInboxScope } from '$lib/workspace/inboxScope.svelte';
	import { findGoalGroup } from '$lib/workspace/sidebarOrg';
	import type { Goal, GoalWorkers } from '$lib/workspace/types';
	import AgentPick from './AgentPick.svelte';

	const MAX_GOAL_CHARS = 4000;
	const WORKERS_KEY = 'repose.ws.goalWorkers.v1';

	function rememberedWorkers(): GoalWorkers | null {
		try {
			const w = JSON.parse(localStorage.getItem(WORKERS_KEY) ?? 'null') as GoalWorkers | null;
			// An agent or a model that is gone since is no pick.
			const a = agents.find((x) => x.kind === w?.agent);
			return w && a && (!w.model || a.models.some((m) => m.id === w.model)) ? w : null;
		} catch {
			return null;
		}
	}
	function rememberWorkers(w: GoalWorkers | null): void {
		try {
			if (w) localStorage.setItem(WORKERS_KEY, JSON.stringify(w));
			else localStorage.removeItem(WORKERS_KEY);
		} catch {
			// A browser that stores nothing asks again next time.
		}
	}

	const request = $derived(workspaceStore.startGoalDialog);
	const open = $derived(request !== null);

	const leadThread = $derived(
		request?.threadId
			? workspaceStore.threads.find(
					(t) => t.id === request.threadId && (!request.machine || t.machine === request.machine)
				)
			: undefined
	);
	const group = $derived.by(() => {
		if (!request?.groupId) return undefined;
		void workspaceStore.sidebarOrgNonce;
		return workspaceStore.readSidebarOrg().groups.find((g) => g.id === request.groupId);
	});

	const agents = $derived(workspaceStore.agents.filter((a) => a.installed));

	let text = $state('');
	let lead = $state<GoalWorkers | null>(null);
	let workers = $state<GoalWorkers | null>(null);
	let busy = $state(false);
	let error = $state('');

	// What the person typed stays through Escape and Cancel until a goal starts with it.
	// Each opening picks up the agent and model the composer would use.
	let wasOpen = false;
	$effect(() => {
		if (!open) {
			wasOpen = false;
			return;
		}
		if (wasOpen) return;
		wasOpen = true;
		error = '';
		busy = false;
		const draft = agents.find((a) => a.kind === workspaceStore.draftAgent) ?? agents[0];
		const own = draft && draft.kind === workspaceStore.draftAgent && !!workspaceStore.draftModel;
		const model = own ? workspaceStore.draftModel : draft?.default_model;
		const option = draft?.models.find((m) => m.id === model);
		const levels = option?.effort_levels ?? [];
		const drafted = own ? workspaceStore.draftEffort : undefined;
		const effort = drafted && levels.includes(drafted) ? drafted : (option?.default_effort ?? levels[0]);
		lead = draft ? { agent: draft.kind, model, effort } : null;
		workers = rememberedWorkers();
		if (request?.text) text = request.text;
	});

	const trimmed = $derived(text.trim());
	const title = $derived(
		leadThread ? 'Give it a goal' : group ? `New goal in ${group.name}` : 'New goal'
	);
	const description = $derived(
		leadThread ? `You hand the goal to "${leadThread.title || 'Untitled thread'}".` : undefined
	);

	// The phone has no rail: its inbox shows one group at a time, so it turns to the goal's.
	function showGroupOnPhone(goal: Goal): void {
		const group = findGoalGroup(workspaceStore.readSidebarOrg().groups, goal);
		if (group) setInboxScope({ kind: 'group', id: group.id });
	}

	function close(): void {
		if (busy) return;
		workspaceStore.closeStartGoalDialog();
	}

	async function start(e: SubmitEvent): Promise<void> {
		e.preventDefault();
		if (!trimmed || busy || !request) return;
		busy = true;
		error = '';
		try {
			let made: Goal;
			if (leadThread) {
				made = await workspaceStore.startGoal(
					{ text: trimmed, thread_id: leadThread.id, workers: workers ?? undefined },
					{ machine: leadThread.machine }
				);
			} else {
				made = await workspaceStore.startGoal(
					{ text: trimmed, agent: lead?.agent, model: lead?.model, effort: lead?.effort, workers: workers ?? undefined },
					{ machine: request.machine, groupId: request.groupId }
				);
			}
			rememberWorkers(workers);
			busy = false;
			text = '';
			workspaceStore.closeStartGoalDialog();
			showGroupOnPhone(made);
		} catch (err) {
			busy = false;
			error = formatWorkspaceError(err, 'The goal did not start. Try again.');
		}
	}
</script>

<Dialog
	{open}
	{title}
	{description}
	size="md"
	onsubmit={start}
	submitLabel="Start"
	{busy}
	busyLabel="Starting…"
	submitDisabled={!trimmed}
	submitTestId="start-goal-submit"
	testid="start-goal-dialog"
	onclose={close}
>
	<div class="hk-fields">
		<div class="sg-field">
			<label for="start-goal-text" class="hk-field-label">What should get done?</label>
			<textarea
				id="start-goal-text"
				class="hk-textarea sg-text"
				rows="5"
				maxlength={MAX_GOAL_CHARS}
				data-autofocus
				aria-invalid={error ? 'true' : undefined}
				aria-describedby={error ? 'start-goal-error' : undefined}
				bind:value={text}
				onkeydown={(e) => {
					if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
						e.preventDefault();
						e.currentTarget.form?.requestSubmit();
					}
				}}
			></textarea>
		</div>

		{#if agents.length > 0}
			{#if !leadThread}<AgentPick id="start-goal" label="Lead" {agents} bind:value={lead} />{/if}
			<AgentPick id="start-goal-workers" label="Workers" inherit={leadThread ? 'Same as this thread' : 'Same as the lead'} {agents} bind:value={workers} />
		{/if}

		{#if error}
			<p id="start-goal-error" class="hk-field-error" role="alert">{error}</p>
		{/if}
	</div>
</Dialog>

<style>
	.sg-field {
		display: flex;
		flex-direction: column;
		min-width: 0;
		flex: 1 1 0;
	}
	.sg-text {
		min-height: 7.5rem;
		resize: vertical;
	}
</style>
