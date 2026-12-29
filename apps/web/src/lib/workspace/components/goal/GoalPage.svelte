<!--
  A goal's page, in the centre, on its lead's thread (DECISIONS I-2650, I-2716).
  The canvas mounts it above the thread's own composer and gives it the last
  exchange with the lead. This file reads workspaceStore + goalUiState;
  GoalPanel takes everything it shows as props.
-->
<script lang="ts" module>
	// Keep the "since you looked" baseline stable during quick Goal -> Worker -> Goal
	// round-trips within 15 seconds so auditing a worker doesn't wipe fresh markers.
	const SESSION_WINDOW_MS = 15_000;
	const MAX_SESSION_ENTRIES = 200;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- plain module memo cache, never rendered directly
	const sessionSeenBaseline = new Map<string, { seenAt: string | undefined; lastTouchMs: number }>();

	function recordSessionBaseline(key: string, seenAt: string | undefined): void {
		if (sessionSeenBaseline.has(key)) sessionSeenBaseline.delete(key);
		sessionSeenBaseline.set(key, { seenAt, lastTouchMs: Date.now() });
		while (sessionSeenBaseline.size > MAX_SESSION_ENTRIES) {
			const oldest = sessionSeenBaseline.keys().next().value;
			if (!oldest) break;
			sessionSeenBaseline.delete(oldest);
		}
	}
</script>

<script lang="ts">
	import type { Snippet } from 'svelte';
	import {
		inferGoalRepo,
		readGoalSeen,
		writeGoalSeen,
		type Proof,
		type StepView
	} from '$lib/workspace/goals';
	import { isWorkspaceFeatureEnabled } from '$lib/workspace/featureFlags';
	import { goalUiKey, goalUiState, type GoalViewMode } from '$lib/workspace/goalUiState.svelte';
	import { getWorkspacePortPreviewOpener, handleLocalhostMarkdownLink, workspaceHost } from '$lib/workspace/host';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Goal } from '$lib/workspace/types';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import GoalPanel from './GoalPanel.svelte';

	let {
		goal,
		view,
		exchange,
		exchangeTurnId
	}: {
		goal: Goal;
		/** `log` while the canvas shows the lead's thread under the compact goal bar. */
		view: GoalViewMode;
		exchange?: Snippet;
		exchangeTurnId?: string;
	} = $props();

	let threads = $derived(workspaceStore.threads);
	let uiKey = $derived(goalUiKey(goal.machine, goal.lead_thread_id));
	let prefs = $derived(goalUiState.get(goal.machine, goal.lead_thread_id));
	let exchangeDismissed = $derived(
		Boolean(exchangeTurnId && prefs.dismissedExchangeTurnId === exchangeTurnId)
	);
	let initialScrollTop = $derived(goalUiState.getScrollTop(goal.machine, goal.lead_thread_id));

	let repo = $derived.by(() => {
		const storeExt = workspaceStore as typeof workspaceStore & { activeRepoSlug?: string };
		const machine = workspaceStore.machines.find((m) => m.slug === goal.machine);
		return inferGoalRepo(goal, threads, {
			repo: storeExt.activeRepoSlug,
			defaultRepo: machine?.default_repo
		});
	});

	// Read seenAt once when entering a goal; only advance seenAt in localStorage after
	// view === 'page' has been visible for >= 1.5s (never while in 'log' view!).
	const SEEN_DWELL_MS = 1500;
	let seenAt = $state<string | undefined>(undefined);
	let loadedSeenFor = '';

	$effect(() => {
		const key = uiKey;
		if (key === loadedSeenFor) return;
		loadedSeenFor = key;
		if (typeof localStorage === 'undefined') {
			seenAt = undefined;
			return;
		}
		const cached = sessionSeenBaseline.get(key);
		if (cached && Date.now() - cached.lastTouchMs <= SESSION_WINDOW_MS) {
			seenAt = cached.seenAt;
		} else {
			seenAt = readGoalSeen(localStorage, { machine: goal.machine, lead_thread_id: goal.lead_thread_id });
		}
	});

	$effect(() => {
		if (view !== 'page' || typeof localStorage === 'undefined') return;
		const key = uiKey;
		const id = { machine: goal.machine, lead_thread_id: goal.lead_thread_id };
		const baseline = seenAt;
		let viewedLongEnough = false;
		let timer: ReturnType<typeof setTimeout> | undefined;

		const scheduleDwell = () => {
			if (viewedLongEnough || timer !== undefined) return;
			if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
			timer = setTimeout(() => {
				timer = undefined;
				if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
				viewedLongEnough = true;
				writeGoalSeen(localStorage, id, new Date().toISOString());
			}, SEEN_DWELL_MS);
		};

		const onVisChange = () => {
			if (typeof document !== 'undefined' && document.visibilityState === 'hidden') {
				if (timer !== undefined) {
					clearTimeout(timer);
					timer = undefined;
				}
			} else {
				scheduleDwell();
			}
		};

		scheduleDwell();
		if (typeof document !== 'undefined') {
			document.addEventListener('visibilitychange', onVisChange);
		}

		return () => {
			if (timer !== undefined) clearTimeout(timer);
			if (typeof document !== 'undefined') {
				document.removeEventListener('visibilitychange', onVisChange);
			}
			recordSessionBaseline(key, baseline);
			if (viewedLongEnough) {
				writeGoalSeen(localStorage, id, new Date().toISOString());
			}
		};
	});

	function openProof(g: Goal, proof: Proof, step: StepView): void {
		const threadId = step.thread?.id ?? g.lead_thread_id;
		const stepWorktree = threads.find((t) => t.machine === g.machine && t.id === threadId)?.worktree;
		const leadWorktree = threads.find((t) => t.machine === g.machine && t.id === g.lead_thread_id)?.worktree;
		const liveWorktrees =
			workspaceStore.activeMachineSlug === g.machine ? (workspaceStore.gitState?.worktrees ?? []) : [];
		const worktreeStillLive =
			!stepWorktree ||
			liveWorktrees.length === 0 ||
			liveWorktrees.some((w) => w.path === stepWorktree);
		const resolvedWorktree = worktreeStillLive
			? stepWorktree
			: liveWorktrees.find((w) => w.is_primary)?.path ?? leadWorktree ?? undefined;

		if (proof.kind === 'commit') {
			workspaceStore.openCommit({ machine: g.machine, sha: proof.sha, worktree: resolvedWorktree, threadId });
		} else if (proof.kind === 'file') {
			workspaceStore.openFile(proof.path, {
				startLine: proof.startLine,
				endLine: proof.endLine,
				worktree: proof.path.startsWith('/') ? undefined : resolvedWorktree
			});
		}
	}

	function selectView(next: GoalViewMode): void {
		if (next === 'page') workspaceStore.findInThreadOpen = false;
		goalUiState.setView(goal.machine, goal.lead_thread_id, next, { userPinned: true });
		const storeExt = workspaceStore as typeof workspaceStore & {
			setGoalLog: (open: boolean, opts?: { userPinned?: boolean }) => void;
		};
		storeExt.setGoalLog(next === 'log', { userPinned: true });
	}

	function openChanges(): void {
		const storeExt = workspaceStore as typeof workspaceStore & {
			openGoalChanges?: (g: Pick<Goal, 'machine' | 'lead_thread_id' | 'revision'>) => void;
		};
		if (storeExt.openGoalChanges) {
			storeExt.openGoalChanges(goal);
		} else {
			workspaceStore.openCommit({
				machine: goal.machine,
				sha: `r${goal.revision}`,
				threadId: goal.lead_thread_id,
				goalLead: goal.lead_thread_id
			});
		}
	}

	function outsideLink(href: string, event: MouseEvent): boolean {
		return (
			handleLocalhostMarkdownLink(workspaceHost, href, event, {
				openPortPreview: getWorkspacePortPreviewOpener()
			}) ||
			workspaceHost.handleMarkdownLink(href, event, {
				openPortPreview: getWorkspacePortPreviewOpener()
			})
		);
	}

	function openLink(href: string, event: MouseEvent): boolean {
		return handleLocalhostMarkdownLink(workspaceHost, href, event, {
			openPortPreview: getWorkspacePortPreviewOpener()
		});
	}

	let sideThreadId = $derived(
		workspaceStore.inspectorMode === 'thread' && workspaceStore.sideThread?.machine === goal.machine
			? workspaceStore.sideThread.threadId
			: undefined
	);
</script>

<GoalPanel
	{goal}
	title={workspaceStore.goalNameOf(goal)}
	{threads}
	approvals={workspaceStore.allPendingApprovals}
	leadQueue={workspaceStore.activeThread?.queue}
	accounts={usageAccounts.list(goal.machine)}
	agents={workspaceStore.agentsForMachine(goal.machine)}
	nowMs={workspaceStore.nowMs}
	{seenAt}
	reserve={workspaceStore.usageReserve}
	{repo}
	{view}
	{exchange}
	{exchangeDismissed}
	openStepIds={prefs.openStepIds}
	doneFoldOpen={prefs.doneFoldOpen}
	wordsOpen={prefs.wordsOpen}
	decisionPages={prefs.decisionPages}
	decisionFilter={prefs.decisionFilter}
	{initialScrollTop}
	onSelectView={selectView}
	onDismissExchange={exchangeTurnId
		? () => goalUiState.dismissExchange(goal.machine, goal.lead_thread_id, exchangeTurnId)
		: undefined}
	onToggleStep={(stepId) => goalUiState.toggleStep(goal.machine, goal.lead_thread_id, stepId)}
	onToggleDoneFold={(open) => goalUiState.setDoneFoldOpen(goal.machine, goal.lead_thread_id, open)}
	onSetWordsOpen={(open) => goalUiState.setWordsOpen(goal.machine, goal.lead_thread_id, open)}
	onSetDecisionPages={(pages) => goalUiState.setDecisionPages(goal.machine, goal.lead_thread_id, pages)}
	onSetDecisionFilter={(filter) => goalUiState.setDecisionFilter(goal.machine, goal.lead_thread_id, filter)}
	onScrollTopChange={(top) => goalUiState.setScrollTop(goal.machine, goal.lead_thread_id, top)}
	onPause={() => workspaceStore.pauseGoal(goal.lead_thread_id, { machine: goal.machine })}
	onStopAll={() => workspaceStore.stopGoalAll(goal.lead_thread_id, { machine: goal.machine })}
	onResume={() => workspaceStore.resumeGoal(goal.lead_thread_id, { machine: goal.machine })}
	onMarkAllDone={() => workspaceStore.openGoalAction('done', goal)}
	onContinue={() => workspaceStore.wakeGoal(goal.lead_thread_id, { machine: goal.machine })}
	onUpdatePolicy={(policy) =>
		workspaceStore.editGoal(goal.lead_thread_id, { policy, steer_active: true }, { machine: goal.machine })}
	onRunCheck={(chk) =>
		workspaceStore.runGoalCheck(
			goal.lead_thread_id,
			{ name: chk.name, command: chk.command, worktree: chk.worktree },
			{ machine: goal.machine }
		)}
	onReserve={(percent) => workspaceStore.setUsageReserve(percent)}
	onOpenThread={(id) => void workspaceStore.selectThread(goal.machine, id)}
	onOpenThreadSide={isWorkspaceFeatureEnabled('nestedThreadSplit')
		? (id) => workspaceStore.openSideThread(goal.machine, id)
		: undefined}
	{sideThreadId}
	onOpenLeadLog={() => selectView('log')}
	onOpenProof={(proof, step) => openProof(goal, proof, step)}
	onOpenChanges={openChanges}
	onEditGoal={() => workspaceStore.openGoalAction('edit', goal)}
	onOpenFile={(path) => workspaceStore.openFile(path)}
	onOutsideLink={outsideLink}
	onOpenLink={openLink}
/>
