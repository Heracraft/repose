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
	import { MAX_GROUP_NAME_CHARS } from '$lib/workspace/sidebarOrg';
	import { leadName } from '$lib/workspace/goals';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import {
		poolEntriesToWorkers,
		sameGoalContext,
		sameGoalWorkers,
		workersToPoolEntries
	} from '$lib/workspace/workerPool';
	import type { GoalContext, GoalPolicy, GoalWorkerPoolEntry } from '$lib/workspace/types';
	import GoalContextComposer from './GoalContextComposer.svelte';
	import WorkerPoolPicker from './WorkerPoolPicker.svelte';

	const request = $derived(workspaceStore.goalAction);
	const goal = $derived(
		request
			? workspaceStore.goals.find(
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
	let context = $state<GoalContext>({});
	let workerPool = $state<GoalWorkerPoolEntry[]>([]);
	let lockSingle = $state(false);
	let restrictToPool = $state(false);
	let blockBrowserBridge = $state(false);
	let blockGitPush = $state(false);
	let worktreesOnly = $state(false);
	let baseBranch = $state('');

	const agents = $derived(workspaceStore.agentsForMachine(goal?.machine).filter((a) => a.installed));
	const accounts = $derived(usageAccounts.list(goal?.machine));

	const draftWorkers = $derived(
		poolEntriesToWorkers(workerPool, {
			lockSingle,
			allowFallback: !restrictToPool
		})
	);
	const draftPolicy = $derived.by<GoalPolicy | null>(() => {
		const trimmedBase = baseBranch.trim();
		if (!blockBrowserBridge && !blockGitPush && !worktreesOnly && !trimmedBase) return null;
		return {
			block_browser_bridge: blockBrowserBridge || undefined,
			block_git_push: blockGitPush || undefined,
			worktrees_only: worktreesOnly || undefined,
			base_branch: trimmedBase || undefined
		};
	});
	const samePolicy = $derived.by(() => {
		const a = draftPolicy;
		const b = goal?.policy ?? null;
		return (
			Boolean(a?.block_browser_bridge) === Boolean(b?.block_browser_bridge) &&
			Boolean(a?.block_git_push) === Boolean(b?.block_git_push) &&
			Boolean(a?.worktrees_only) === Boolean(b?.worktrees_only) &&
			(a?.base_branch?.trim() ?? '') === (b?.base_branch?.trim() ?? '')
		);
	});
	const sameWorkers = $derived(sameGoalWorkers(draftWorkers, goal?.workers));
	const sameContext = $derived(sameGoalContext(context, goal?.context));
	const unchangedEdit = $derived(
		text.trim() === (goal?.text.trim() ?? '') && sameWorkers && sameContext && samePolicy
	);

	function cloneContext(c: GoalContext | undefined): GoalContext {
		if (!c) return {};
		return {
			instructions: c.instructions ?? '',
			skills: c.skills ? [...c.skills] : [],
			files: c.files ? [...c.files] : [],
			attachments: c.attachments ? c.attachments.map((a) => ({ ...a })) : [],
			thread_ids: c.thread_ids ? [...c.thread_ids] : []
		};
	}

	function cleanContextForSave(c: GoalContext): GoalContext | null {
		const instructions = c.instructions?.trim() || undefined;
		const skills = c.skills && c.skills.length > 0 ? [...c.skills] : undefined;
		const files = c.files && c.files.length > 0 ? [...c.files] : undefined;
		const attachments = c.attachments && c.attachments.length > 0 ? [...c.attachments] : undefined;
		const thread_ids = c.thread_ids && c.thread_ids.length > 0 ? [...c.thread_ids] : undefined;
		if (!instructions && !skills && !files && !attachments && !thread_ids) return null;
		return { instructions, skills, files, attachments, thread_ids };
	}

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
			context = cloneContext(goal.context);
			workerPool = workersToPoolEntries(goal.workers, agents);
			lockSingle = Boolean(
				goal.workers?.strict && (!goal.workers.pool || goal.workers.pool.length === 0)
			);
			restrictToPool = Boolean(goal.workers?.pool?.length && goal.workers.allow_fallback === false);
			blockBrowserBridge = Boolean(goal.policy?.block_browser_bridge);
			blockGitPush = Boolean(goal.policy?.block_git_push);
			worktreesOnly = Boolean(goal.policy?.worktrees_only);
			baseBranch = goal.policy?.base_branch ?? '';
			if (goal.machine !== workspaceStore.activeMachineSlug) {
				void workspaceStore.refreshAgents({ machine: goal.machine });
			}
		}
		if (request.kind === 'rename') {
			name = workspaceStore.goalNameOf(goal);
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
		if (sameText && sameWorkers && sameContext && samePolicy) return close();
		const change = {
			text: sameText ? undefined : next,
			workers: sameWorkers ? undefined : draftWorkers,
			context: sameContext ? undefined : cleanContextForSave(context),
			policy: samePolicy ? undefined : draftPolicy,
			steer_active: samePolicy ? undefined : true
		};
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

	const leadOf = $derived(
		goal
			? workspaceStore.threads.find((t) => t.machine === goal.machine && t.id === goal.lead_thread_id)
			: undefined
	);
	const openSteps = $derived(goal ? goal.steps.filter((s) => s.state !== 'done').length : 0);
	// Marking done with work in flight or steps open is said before it is done.
	const doneSays = $derived.by(() => {
		const parts: string[] = [];
		if (workingCount > 0) {
			parts.push(
				workingCount === 1
					? '1 thread is working and stops.'
					: `${workingCount} threads are working and stop.`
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
	description={`${leadName(leadOf, { start: true })} reads the updated goal and context on its next turn.`}
	size="lg"
	onsubmit={saveEdit}
	submitLabel="Save"
	{busy}
	busyLabel="Saving…"
	submitDisabled={!text.trim()}
	backdropCloses={unchangedEdit}
	testid="goal-edit-dialog"
	onclose={close}
>
	<div class="hk-fields">
		<GoalContextComposer
			id="goal-edit"
			machine={goal?.machine}
			threads={workspaceStore.threads}
			allowName={false}
			{error}
			bind:text
			bind:context
		/>

		{#if agents.length > 0}
			<WorkerPoolPicker
				id="goal-edit-workers"
				label="New workers"
				{agents}
				{accounts}
				nowMs={workspaceStore.nowMs}
				bind:entries={workerPool}
				bind:lockSingle
				bind:restrictToPool
			/>
		{/if}

		<div class="hk-field">
			<span class="hk-label">Guardrails</span>
			<div class="gd-guardrails">
				<label class="hk-check">
					<input type="checkbox" bind:checked={blockBrowserBridge} />
					<span>Block personal Chrome bridge</span>
				</label>
				<label class="hk-check">
					<input type="checkbox" bind:checked={blockGitPush} />
					<span>Block git push</span>
				</label>
				<label class="hk-check">
					<input type="checkbox" bind:checked={worktreesOnly} />
					<span>Isolated worktrees only</span>
				</label>
				<input
					type="text"
					class="hk-input gd-branch"
					placeholder="Base branch (optional)"
					bind:value={baseBranch}
				/>
			</div>
		</div>

		{#if error}<p class="hk-field-error" id="goal-edit-error" role="alert">{error}</p>{/if}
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
	.gd-guardrails {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.gd-branch {
		margin-top: 2px;
	}
</style>
