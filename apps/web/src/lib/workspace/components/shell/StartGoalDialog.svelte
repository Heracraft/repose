<!--
  Starts a goal (docs/interfaces/workspace-goals.md, DECISIONS I-2650, I-2742):
  1. Unified prompt + progressive Repose-native Context (paste/drop images &
     files, skills, repo files, prior threads, standing instructions, optional name).
  2. Quota-aware Lead picker (defaults to a healthy installed agent when the
     composer's draft agent hit its usage limit).
  3. Multi-select Workers tag picker (defaults to "Any available" dynamic
     routing across healthy families, models, and effort levels).
-->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { workspaceStore, type StartGoalDialogState } from '$lib/workspace/store.svelte';
	import { setInboxScope } from '$lib/workspace/inboxScope.svelte';
	import { findGoalGroup } from '$lib/workspace/sidebarOrg';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import {
		accountHealthFor,
		countGoalContextItems,
		pickHealthyDefaultLead,
		poolEntriesToWorkers
	} from '$lib/workspace/workerPool';
	import type {
		Goal,
		GoalContext,
		GoalPolicy,
		GoalWorkerPoolEntry,
		GoalWorkers
	} from '$lib/workspace/types';
	import AgentPick from './AgentPick.svelte';
	import GoalContextComposer from './GoalContextComposer.svelte';
	import WorkerPoolPicker from './WorkerPoolPicker.svelte';

	const MAX_DRAFT_KEYS = 50;

	const draftsByTarget: Record<string, string> = {};

	function draftTargetKey(req: StartGoalDialogState | null): string {
		if (!req) return 'new';
		if (req.threadId) return `thread:${req.machine ?? workspaceStore.activeMachineSlug ?? ''}:${req.threadId}`;
		if (req.groupId) return `group:${req.groupId}`;
		return 'new';
	}

	function saveDraft(key: string, value: string): void {
		if (!value) {
			delete draftsByTarget[key];
			return;
		}
		draftsByTarget[key] = value;
		const keys = Object.keys(draftsByTarget);
		if (keys.length > MAX_DRAFT_KEYS) {
			delete draftsByTarget[keys[0]];
		}
	}

	function cleanContext(c: GoalContext): GoalContext | undefined {
		const instructions = c.instructions?.trim() || undefined;
		const skills = c.skills && c.skills.length > 0 ? [...c.skills] : undefined;
		const files = c.files && c.files.length > 0 ? [...c.files] : undefined;
		const attachments = c.attachments && c.attachments.length > 0 ? [...c.attachments] : undefined;
		const thread_ids = c.thread_ids && c.thread_ids.length > 0 ? [...c.thread_ids] : undefined;
		if (!instructions && !skills && !files && !attachments && !thread_ids) return undefined;
		return { instructions, skills, files, attachments, thread_ids };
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
	const targetMachine = $derived(
		leadThread?.machine ?? request?.machine ?? workspaceStore.activeMachineSlug
	);
	const group = $derived.by(() => {
		if (!request?.groupId) return undefined;
		void workspaceStore.sidebarOrgNonce;
		return workspaceStore.readSidebarOrg().groups.find((g) => g.id === request.groupId);
	});

	const agents = $derived(workspaceStore.agentsForMachine(targetMachine).filter((a) => a.installed));
	const accounts = $derived(usageAccounts.list(targetMachine));

	let text = $state('');
	let goalName = $state('');
	let context = $state<GoalContext>({});
	let lead = $state<GoalWorkers | null>(null);
	let autoLeadAgent = $state<string | null>(null);
	let workerPool = $state<GoalWorkerPoolEntry[]>([]);
	let lockSingle = $state(false);
	let restrictToPool = $state(false);
	let blockBrowserBridge = $state(false);
	let blockGitPush = $state(false);
	let worktreesOnly = $state(false);
	let baseBranch = $state('');
	let busy = $state(false);
	let error = $state('');
	let activeTargetKey = $state('new');

	function pickInitialLead(): GoalWorkers | null {
		const picked = pickHealthyDefaultLead(
			agents,
			accounts,
			workspaceStore.draftAgent,
			workspaceStore.draftModel,
			workspaceStore.draftEffort,
			workspaceStore.nowMs
		);
		autoLeadAgent = picked?.agent ?? null;
		return picked;
	}

	// Draft text is keyed per target (new, group, or thread) so cancelling one target never leaks into another.
	let openedKey: string | null = null;
	$effect(() => {
		if (!open) {
			openedKey = null;
			return;
		}
		const key = draftTargetKey(request);
		if (openedKey === key) return;
		openedKey = key;
		activeTargetKey = key;
		error = '';
		busy = false;
		if (targetMachine && targetMachine !== workspaceStore.activeMachineSlug) {
			void workspaceStore.refreshAgents({ machine: targetMachine });
		}
		if (targetMachine && accounts.length === 0) {
			void usageAccounts.refresh(targetMachine);
		}
		lead = pickInitialLead();
		workerPool = [];
		lockSingle = false;
		restrictToPool = false;
		goalName = '';
		context = {};
		text = request?.text ?? draftsByTarget[key] ?? '';
	});

	// Populate default lead once target machine agents finish loading asynchronously,
	// or auto-switch away from an untouched auto-picked lead when fresh usage shows it hit a limit.
	$effect(() => {
		if (!open || leadThread || agents.length === 0) return;
		if (!lead) {
			lead = pickInitialLead();
			return;
		}
		if (
			autoLeadAgent &&
			lead.agent === autoLeadAgent &&
			accounts.length > 0 &&
			accountHealthFor(accounts, lead.agent, undefined, workspaceStore.nowMs).limited
		) {
			lead = pickInitialLead();
		}
	});

	const trimmed = $derived(text.trim());
	const hasDraftContent = $derived(
		Boolean(trimmed || goalName.trim() || countGoalContextItems(context) > 0 || workerPool.length > 0)
	);
	const title = $derived(
		leadThread ? 'Give it a goal' : group ? `New goal in ${group.name}` : 'New goal'
	);
	const description = $derived(
		leadThread ? `You hand the goal to "${leadThread.title || 'Untitled thread'}".` : undefined
	);

	// The phone has no rail: its inbox shows one group at a time, so it turns to the goal's.
	function showGroupOnPhone(goal: Goal): void {
		const g = findGoalGroup(workspaceStore.readSidebarOrg().groups, goal);
		if (g) setInboxScope({ kind: 'group', id: g.id });
	}

	function close(): void {
		if (busy) return;
		saveDraft(activeTargetKey, text);
		workspaceStore.closeStartGoalDialog();
	}

	async function start(e: SubmitEvent): Promise<void> {
		e.preventDefault();
		if (!trimmed || busy || !request) return;
		busy = true;
		error = '';
		const workersPayload =
			poolEntriesToWorkers(workerPool, {
				lockSingle,
				allowFallback: !restrictToPool
			}) ?? undefined;
		const contextPayload = cleanContext(context);
		const trimmedBase = baseBranch.trim();
		const policyPayload: GoalPolicy | undefined =
			blockBrowserBridge || blockGitPush || worktreesOnly || trimmedBase
				? {
						block_browser_bridge: blockBrowserBridge || undefined,
						block_git_push: blockGitPush || undefined,
						worktrees_only: worktreesOnly || undefined,
						base_branch: trimmedBase || undefined
					}
				: undefined;
		const trimmedName = goalName.trim() || undefined;
		try {
			let made: Goal;
			if (leadThread) {
				made = await workspaceStore.startGoal(
					{
						text: trimmed,
						name: trimmedName,
						thread_id: leadThread.id,
						workers: workersPayload,
						context: contextPayload,
						policy: policyPayload
					},
					{ machine: leadThread.machine }
				);
			} else {
				made = await workspaceStore.startGoal(
					{
						text: trimmed,
						name: trimmedName,
						agent: lead?.agent,
						model: lead?.model,
						effort: lead?.effort,
						workers: workersPayload,
						context: contextPayload,
						policy: policyPayload
					},
					{ machine: request.machine, groupId: request.groupId }
				);
			}
			busy = false;
			text = '';
			goalName = '';
			context = {};
			workerPool = [];
			blockBrowserBridge = false;
			blockGitPush = false;
			worktreesOnly = false;
			baseBranch = '';
			saveDraft(activeTargetKey, '');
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
	size="lg"
	onsubmit={start}
	submitLabel="Start"
	{busy}
	busyLabel="Starting…"
	submitDisabled={!trimmed}
	backdropCloses={!hasDraftContent}
	submitTestId="start-goal-submit"
	testid="start-goal-dialog"
	onclose={close}
>
	<div class="hk-fields">
		<GoalContextComposer
			id="start-goal"
			machine={targetMachine}
			threads={workspaceStore.threads}
			allowName={!leadThread}
			{error}
			bind:text
			bind:name={goalName}
			bind:context
			onInputText={(val) => saveDraft(activeTargetKey, val)}
		/>

		{#if agents.length > 0}
			{#if !leadThread}
				<AgentPick
					id="start-goal"
					label="Lead"
					{agents}
					{accounts}
					nowMs={workspaceStore.nowMs}
					bind:value={lead}
				/>
			{/if}
			<WorkerPoolPicker
				id="start-goal-workers"
				label="Workers"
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
			<div class="sgd-guardrails">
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
					class="hk-input sgd-branch"
					placeholder="Base branch (optional)"
					bind:value={baseBranch}
				/>
			</div>
		</div>

		{#if error}
			<p id="start-goal-error" class="hk-field-error" role="alert">{error}</p>
		{/if}
	</div>
</Dialog>

<style>
	.sgd-guardrails {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.sgd-branch {
		margin-top: 2px;
	}
</style>
