<!--
  The dialogs behind a goal's menu (GoalMenu.svelte), mounted once in the
  shell: Edit goal, Mark all done, Remove goal and Rename. The menu asks
  through `workspaceStore.openGoalAction`; this answers, so the header and
  the rail say the same thing about the same action.
-->
<script lang="ts">
	import { toast } from 'svelte-sonner';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { findGoalGroup, MAX_GROUP_NAME_CHARS } from '$lib/workspace/sidebarOrg';
	import { leadName } from '$lib/workspace/goals';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { GoalWorkers } from '$lib/workspace/types';
	import AgentPick from './AgentPick.svelte';

	const request = $derived(workspaceStore.goalAction);
	const goal = $derived(
		request ? workspaceStore.goals.find(
					(g) => g.machine === request.machine && g.lead_thread_id === request.lead
				)
			: undefined
	);
	const kind = $derived(goal ? request?.kind : undefined);

	// A goal that goes away while its dialog is open takes the dialog with it.
	$effect(() => {
		if (request && !goal) workspaceStore.closeGoalAction();
	});

	const threads = $derived.by(() => {
		if (!goal) return [];
		const ids = new Set(goal.thread_ids);
		return workspaceStore.threads.filter((t) => t.machine === goal.machine && ids.has(t.id));
	});
	const openCount = $derived(threads.filter((t) => !t.settled).length);
	const workingCount = $derived(threads.filter((t) => !t.settled && t.status === 'working').length);

	let busy = $state(false);
	let error = $state('');
	let text = $state('');
	let name = $state('');
	let workers = $state<GoalWorkers | null>(null);
	const agents = $derived(workspaceStore.agents.filter((a) => a.installed));
	const sameWorkers = $derived(
		workers?.agent === goal?.workers?.agent &&
			(workers?.model ?? '') === (goal?.workers?.model ?? '') &&
			(workers?.effort ?? '') === (goal?.workers?.effort ?? '')
	);

	// Each opening starts from what the goal holds now.
	let shown: string | null = null;
	$effect(() => {
		const key = request && goal ? `${request.kind}:${request.machine}:${request.lead}` : null;
		if (key === shown) return;
		shown = key;
		busy = false;
		error = '';
		if (!goal || !request) return;
		if (request.kind === 'edit') {
			text = goal.text;
			workers = goal.workers ?? null;
		}
		if (request.kind === 'rename') {
			name = findGoalGroup(workspaceStore.readSidebarOrg().groups, goal)?.name ?? '';
		}
	});

	function close(): void {
		if (busy) return;
		workspaceStore.closeGoalAction();
	}

	async function run(fallback: string, inDialog: boolean, fn: () => Promise<unknown>): Promise<void> {
		if (busy) return;
		busy = true;
		error = '';
		try {
			await fn();
			busy = false;
			workspaceStore.closeGoalAction();
		} catch (err) {
			busy = false;
			const said = formatWorkspaceError(err, fallback);
			if (inDialog) error = said;
			else toast.error(said);
		}
	}

	function saveEdit(e: SubmitEvent): void {
		e.preventDefault();
		if (!goal) return;
		const next = text.trim();
		if (!next) return;
		const sameText = next === goal.text.trim();
		if (sameText && sameWorkers) return close();
		const change = { text: sameText ? undefined : next, workers: sameWorkers ? undefined : workers };
		const g = goal;
		void run('The goal did not change. Try again.', true, () =>
			workspaceStore.editGoal(g.lead_thread_id, change, { machine: g.machine })
		);
	}

	function saveName(e: SubmitEvent): void {
		e.preventDefault();
		if (!goal) return;
		const next = name.trim();
		if (!next) return;
		const g = goal;
		void run('The goal was not renamed. Try again.', true, () =>
			workspaceStore.renameGoal(g.lead_thread_id, next, { machine: g.machine })
		);
	}

	const leadOf = $derived(goal ? workspaceStore.threads.find((t) => t.machine === goal.machine && t.id === goal.lead_thread_id) : undefined);
	const openSteps = $derived(goal ? goal.steps.filter((s) => s.state !== 'done').length : 0);
	// Marking done with work in flight or steps open is said before it is done.
	const doneSays = $derived.by(() => {
		const parts: string[] = [];
		if (workingCount > 0) {
			parts.push(
				workingCount === 1 ? '1 thread is working and stops.' : `${workingCount} threads are working and stop.`
			);
		}
		if (openSteps > 0) {
			parts.push(openSteps === 1 ? '1 step is still open.' : `${openSteps} steps are still open.`);
		}
		return parts.length > 0 ? parts.join(' ') : 'Nothing new starts after that.';
	});

	const removeSays = $derived(
		workingCount > 0
			? `${workingCount === 1 ? '1 thread is' : `${workingCount} threads are`} still working and ${workingCount === 1 ? 'goes' : 'go'} on without the goal. Its steps and decisions go.`
			: 'Its threads stay. Its steps and decisions go.'
	);
</script>

<Dialog
	open={kind === 'edit'}
	title="Edit goal"
	description={`${leadName(leadOf, { start: true })} reads the new words on its next turn.`}
	size="md"
	onsubmit={saveEdit}
	submitLabel="Save"
	{busy}
	busyLabel="Saving…"
	submitDisabled={!text.trim()}
	backdropCloses={text.trim() === (goal?.text.trim() ?? '') && sameWorkers}
	testid="goal-edit-dialog"
	onclose={close}
>
	<div class="hk-fields">
		<div class="gd-field">
			<label for="goal-edit-text" class="hk-field-label">What should get done?</label>
			<textarea
				id="goal-edit-text"
				class="hk-textarea gd-text"
				rows="8"
				maxlength="4000"
				data-autofocus
				aria-invalid={error ? 'true' : undefined}
				aria-describedby={error ? 'goal-edit-error' : undefined}
				bind:value={text}
			></textarea>
			{#if error}<p class="hk-field-error" id="goal-edit-error" role="alert">{error}</p>{/if}
		</div>
		{#if agents.length > 0 && goal?.machine === workspaceStore.activeMachineSlug}
			<AgentPick id="goal-edit-workers" label="New workers" inherit="Same as the lead" {agents} bind:value={workers} />
		{/if}
	</div>
</Dialog>

<Dialog
	open={kind === 'rename'}
	title="Rename"
	size="sm"
	onsubmit={saveName}
	submitLabel="Rename"
	{busy}
	busyLabel="Renaming…"
	submitDisabled={!name.trim()}
	testid="goal-rename-dialog"
	onclose={close}
>
	<div class="hk-fields">
		<div class="gd-field">
			<label for="goal-rename-name" class="hk-field-label">Name</label>
			<input
				id="goal-rename-name"
				class="hk-input"
				maxlength={MAX_GROUP_NAME_CHARS}
				autocomplete="off"
				data-autofocus
				aria-invalid={error ? 'true' : undefined}
				bind:value={name}
			/>
			{#if error}<p class="hk-field-error" role="alert">{error}</p>{/if}
		</div>
	</div>
</Dialog>

<ConfirmDialog
	open={kind === 'remove'}
	title="Remove this goal?"
	description={removeSays}
	confirmLabel="Remove"
	{busy}
	busyLabel="Removing…"
	onconfirm={() => {
		const g = goal;
		if (!g) return;
		void run('The goal was not removed. Try again.', false, () =>
			workspaceStore.removeGoal(g.lead_thread_id, { machine: g.machine })
		);
	}}
	onclose={close}
/>

<ConfirmDialog
	open={kind === 'done'}
	title={`Mark ${openCount === 1 ? 'the thread' : `all ${openCount} threads`} done?`}
	description={doneSays}
	confirmLabel="Mark done"
	tone="primary"
	{busy}
	busyLabel="Marking…"
	onconfirm={() => {
		const g = goal;
		if (!g) return;
		void run('Some threads were not marked done. Try again.', false, () =>
			workspaceStore.markGoalThreadsDone(g.lead_thread_id, { machine: g.machine })
		);
	}}
	onclose={close}
/>

<style>
	.gd-field {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.gd-text {
		min-height: 10rem;
		resize: vertical;
	}
</style>
