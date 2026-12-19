<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { formatApprovalScopeInline, parseApprovalScopes } from '$lib/workspace/approvalFormat';
	import { deleteThreadDescription } from '$lib/workspace/confirmCopy';
	import {
		isTransitionalStateLabel,
		machineStateLabel as sharedMachineStateLabel
	} from '$lib/workspace/machineState';
	import {
		assignThreadToGroup,
		buildGroupsView,
		buildRecentShelves,
		createGroup,
		findGroupForThread,
		formatRelativeShort,
		loadSidebarOrgState,
		makeThreadKey,
		markThreadVisited,
		moveGroupByStep,
		orderedGroups,
		paginateThreads,
		renameGroup,
		resolveCollapsedAttention,
		resolveMachinePath,
		resolveThreadStatus,
		setGroupCollapsed,
		SETTLED_INITIAL_PAGE,
		SETTLED_PAGE_STEP,
		sortThreadsForMode,
		syncActiveThreadVisited,
		syncThreadStatusMemory,
		threadKeyOf,
		toggleGroupCollapsed,
		toggleGroupPinned,
		ungroupGroup,
		type SidebarOrgState,
		type StatusContext,
		type ThreadGroup
	} from '$lib/workspace/sidebarOrg';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type {
		Machine,
		PendingApproval,
		RailGroupMode,
		ThreadSummary
	} from '$lib/workspace/types';
	import ApprovalCard from '../canvas/ApprovalCard.svelte';
	import Icons from './Icons.svelte';
	import SegmentedControl from './SegmentedControl.svelte';

	let orgState = $state<SidebarOrgState>(loadSidebarOrgState());
	let searchQuery = $state('');
	let searchOpen = $state(false);
	let searchInputEl = $state<HTMLInputElement | null>(null);
	let showSearchBar = $derived(searchOpen || searchQuery.length > 0);
	let creatingGroup = $state(false);
	let newGroupDraft = $state('');
	let busyApproval = $state<{ id: string; decision: 'grant' | 'deny' } | null>(null);
	let startingSlug = $state<string | null>(null);
	let settledExpanded = $state(false);
	let settledLimit = $state(SETTLED_INITIAL_PAGE);
	let workingExpanded = $state(true);
	let stoppedExpanded = $state(false);
	let showMoreMachines = $state<Record<string, boolean>>({});
	let scrollEl = $state<HTMLElement | null>(null);
	let hasBottomOverflow = $state(false);

	// Mobile action sheet state for threads and custom groups
	let actionThreadKey = $state<string | null>(null);
	let actionGroupId = $state<string | null>(null);
	let sheetRenaming = $state(false);
	let sheetRenameDraft = $state('');
	let pendingDeleteThread = $state<ThreadSummary | null>(null);
	let busyDeleteThread = $state(false);

	let prevActiveThreadKey: string | undefined = undefined;

	const MACHINE_THREAD_CAP = 3;

	function freshOrg(): SidebarOrgState {
		return workspaceStore.readSidebarOrg(orgState);
	}

	function commitOrg(
		next: SidebarOrgState,
		urgency: 'structural' | 'passive' | 'local_only' = 'structural'
	): void {
		if (next === orgState) return;
		orgState = next;
		workspaceStore.commitSidebarOrg(next, urgency);
		lastSidebarOrgNonce = workspaceStore.sidebarOrgNonce;
	}

	let lastSidebarOrgNonce = workspaceStore.sidebarOrgNonce;
	$effect(() => {
		const nonce = workspaceStore.sidebarOrgNonce;
		if (nonce !== lastSidebarOrgNonce) {
			lastSidebarOrgNonce = nonce;
			orgState = workspaceStore.readSidebarOrg(orgState);
		}
	});

	let activeThreadKey = $derived(
		workspaceStore.draftNewThread || !workspaceStore.activeThreadId || !workspaceStore.activeMachineSlug
			? undefined
			: makeThreadKey(workspaceStore.activeMachineSlug, workspaceStore.activeThreadId)
	);

	let wakingThreadKey = $derived(
		workspaceStore.wakingState?.slug && workspaceStore.wakingState?.threadId
			? makeThreadKey(workspaceStore.wakingState.slug, workspaceStore.wakingState.threadId)
			: undefined
	);

	let actionThread = $derived(
		actionThreadKey
			? (workspaceStore.threads.find((t) => threadKeyOf(t) === actionThreadKey) ?? null)
			: null
	);

	let actionGroup = $derived(
		actionGroupId ? (orgState.groups.find((g) => g.id === actionGroupId) ?? null) : null
	);

	// Sync working-since, unread completions, and visited state without 1s tick localStorage writes.
	$effect(() => {
		const threads = workspaceStore.threads;
		const activeKey = activeThreadKey;
		const activeKeyChanged = activeKey !== prevActiveThreadKey;
		prevActiveThreadKey = activeKey;
		const nowMs = Date.now();
		const current = untrack(() => freshOrg());

		let next = syncThreadStatusMemory(
			current,
			threads,
			nowMs,
			activeKey,
			(t) => workspaceStore.isThreadCachedResting(t)
		);
		const activeSummary = activeKey
			? threads.find((t) => threadKeyOf(t) === activeKey)
			: undefined;
		next = syncActiveThreadVisited(
			next,
			activeKey,
			activeSummary?.updated_at,
			activeKeyChanged,
			nowMs
		);
		if (next !== current) {
			const unseenChanged = next.completedUnseenAt !== current.completedUnseenAt;
			const visitedChanged = next.visitedAt !== current.visitedAt;
			const activeStreaming =
				Boolean(activeSummary) &&
				!activeKeyChanged &&
				activeSummary!.status === 'working' &&
				!workspaceStore.isThreadCachedResting(activeSummary!);
			const shouldSync = unseenChanged || (visitedChanged && !activeStreaming);
			commitOrg(next, shouldSync ? 'passive' : 'local_only');
		}
	});

	let statusCtx = $derived<StatusContext>({
		nowMs: workspaceStore.nowMs,
		activeThreadKey,
		wakingThreadKey,
		pendingApprovals: workspaceStore.allPendingApprovals,
		isThreadResting: (t) => workspaceStore.isThreadCachedResting(t),
		visitedAt: orgState.visitedAt,
		workingSince: orgState.workingSince,
		completedUnseenAt: orgState.completedUnseenAt
	});

	function syncOverflow(): void {
		const el = scrollEl;
		if (!el) {
			hasBottomOverflow = false;
			return;
		}
		hasBottomOverflow = el.scrollHeight - el.clientHeight - el.scrollTop > 4;
	}

	let trimmedQuery = $derived(searchQuery.trim().toLowerCase());
	let pendingApprovals = $derived(workspaceStore.allPendingApprovals);
	let orphanApprovals = $derived(workspaceStore.orphanApprovals);
	let needsYouThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket === 'needs_you')
	);

	function approvalForThread(thread: ThreadSummary): PendingApproval | undefined {
		return pendingApprovals.find(
			(a) => a.thread_id === thread.id && a.machine === thread.machine && a.status === 'pending'
		);
	}

	function machineBySlug(slug: string): Machine | undefined {
		return workspaceStore.machines.find((m) => m.slug === slug);
	}

	function isFrozen(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'frozen');
	}

	function isPaused(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'paused');
	}

	function isStopped(m?: Machine): boolean {
		return Boolean(m && (m.state === 'stopped' || m.state === 'destroyed'));
	}

	function machineSortRank(m: Machine): number {
		if (m.state === 'running' && !m.resting) return 0;
		if (m.state === 'error') return 1;
		if (!isStopped(m) && !isPaused(m) && !isFrozen(m)) return 2;
		if (isPaused(m) || isFrozen(m)) return 3;
		return 4;
	}

	function threadsForMachine(slug: string): ThreadSummary[] {
		const raw = workspaceStore.threads.filter((t) => {
			if (t.machine !== slug || t.settled || t.bucket === 'settled') return false;
			if (!trimmedQuery) return true;
			const hay = [t.title, t.machine, t.branch, t.worktree, t.agent, t.model, t.status_line]
				.filter(Boolean)
				.join(' ')
				.toLowerCase();
			return hay.includes(trimmedQuery);
		});
		return sortThreadsForMode(raw, orgState.sortMode);
	}

	function visibleThreadsForMachine(slug: string): {
		all: ThreadSummary[];
		visible: ThreadSummary[];
		hiddenCount: number;
		totalCount: number;
	} {
		const all = threadsForMachine(slug);
		if (trimmedQuery || showMoreMachines[slug] || all.length <= MACHINE_THREAD_CAP) {
			return { all, visible: all, hiddenCount: 0, totalCount: all.length };
		}
		const page = paginateThreads(all, MACHINE_THREAD_CAP, activeThreadKey);
		return {
			all,
			visible: page.visible,
			hiddenCount: page.remaining,
			totalCount: all.length
		};
	}

	function machineHasPendingApproval(m: Machine): boolean {
		return (
			m.pending_approvals > 0 ||
			orphanApprovals.some((a) => a.machine === m.slug && a.status === 'pending')
		);
	}

	let splitMachines = $derived.by(() => {
		const active: Machine[] = [];
		const stopped: Machine[] = [];
		for (const m of workspaceStore.machines) {
			const mThreads = threadsForMachine(m.slug);
			if (trimmedQuery) {
				const matches =
					m.slug.toLowerCase().includes(trimmedQuery) ||
					(m.default_repo || '').toLowerCase().includes(trimmedQuery);
				if (mThreads.length === 0 && !matches) continue;
			}
			const isSelected = m.slug === workspaceStore.activeMachineSlug;
			if (!isStopped(m) || isSelected || machineHasPendingApproval(m) || mThreads.length > 0) {
				active.push(m);
			} else {
				stopped.push(m);
			}
		}
		active.sort((a, b) => machineSortRank(a) - machineSortRank(b));
		return { active, stopped };
	});

	let activeMachines = $derived(splitMachines.active);
	let stoppedMachines = $derived(splitMachines.stopped);

	let allOpenThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket !== 'settled')
	);
	let groupsView = $derived(
		buildGroupsView(orgState.groups, allOpenThreads, orgState.sortMode, searchQuery, statusCtx)
	);
	let menuGroups = $derived(orderedGroups(orgState.groups));

	function canMoveGroup(groupId: string, delta: -1 | 1): boolean {
		const idx = menuGroups.findIndex((g) => g.id === groupId);
		if (idx < 0) return false;
		const targetIdx = idx + delta;
		if (targetIdx < 0 || targetIdx >= menuGroups.length) return false;
		return menuGroups[targetIdx].pinned === menuGroups[idx].pinned;
	}
	let recentShelves = $derived(
		buildRecentShelves(
			workspaceStore.threads,
			orgState.sortMode,
			orgState.showWorkingShelf,
			searchQuery,
			statusCtx
		)
	);
	let settledPage = $derived(
		paginateThreads(recentShelves.settled, settledLimit, activeThreadKey)
	);
	let activeSettledThread = $derived(
		!settledExpanded && activeThreadKey
			? recentShelves.settled.find((t) => threadKeyOf(t) === activeThreadKey)
			: undefined
	);

	function machineStateLabel(m: Machine): string {
		return sharedMachineStateLabel(m, workspaceStore.wakingTierFor(m.slug));
	}

	function setOrgMode(mode: RailGroupMode): void {
		closeActionSheet();
		workspaceStore.railGroupMode = mode;
	}

	function toggleSortMode(): void {
		const current = freshOrg();
		const nextMode = current.sortMode === 'updated_at' ? 'created_at' : 'updated_at';
		commitOrg({ ...current, sortMode: nextMode });
	}

	function toggleSearch(): void {
		if (showSearchBar) {
			searchQuery = '';
			searchOpen = false;
		} else {
			searchOpen = true;
			requestAnimationFrame(() => {
				searchInputEl?.focus();
			});
		}
	}

	function commitCreateGroup(): void {
		const trimmed = newGroupDraft.trim();
		creatingGroup = false;
		newGroupDraft = '';
		if (!trimmed) return;
		const current = freshOrg();
		const res = createGroup(current, trimmed);
		if (!res.group) {
			toast.error('Group limit reached');
			return;
		}
		commitOrg(res.state);
	}

	function openThreadSheet(e: MouseEvent, thread: ThreadSummary): void {
		e.stopPropagation();
		actionGroupId = null;
		actionThreadKey = threadKeyOf(thread);
		sheetRenaming = false;
		sheetRenameDraft = thread.title || '';
	}

	function openGroupSheet(e: MouseEvent, group: ThreadGroup): void {
		e.stopPropagation();
		actionThreadKey = null;
		actionGroupId = group.id;
		sheetRenaming = false;
		sheetRenameDraft = group.name;
	}

	function closeActionSheet(): void {
		actionThreadKey = null;
		actionGroupId = null;
		sheetRenaming = false;
	}

	$effect(() => {
		if (!pendingDeleteThread) return;
		return transientOverlayRegistry.register(() => {
			if (!busyDeleteThread) pendingDeleteThread = null;
		});
	});

	$effect(() => {
		const target = pendingDeleteThread;
		if (!target || busyDeleteThread) return;
		const exists = workspaceStore.threads.some(
			(t) => t.machine === target.machine && t.id === target.id
		);
		if (!exists) {
			pendingDeleteThread = null;
		}
	});

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape' && (actionThreadKey || actionGroupId)) {
			e.preventDefault();
			closeActionSheet();
		}
	}

	async function commitSheetThreadRename(thread: ThreadSummary): Promise<void> {
		const trimmed = sheetRenameDraft.trim();
		sheetRenaming = false;
		if (!trimmed || trimmed === thread.title) return;
		try {
			await workspaceStore.renameThread(trimmed, thread.machine, thread.id);
			closeActionSheet();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Rename failed');
		}
	}

	function commitSheetGroupRename(group: ThreadGroup): void {
		const trimmed = sheetRenameDraft.trim();
		sheetRenaming = false;
		if (!trimmed || trimmed === group.name) return;
		const current = freshOrg();
		const next = renameGroup(current, group.id, trimmed);
		if (next !== current) commitOrg(next);
		closeActionSheet();
	}

	function handleSheetTogglePin(thread: ThreadSummary): void {
		closeActionSheet();
		void workspaceStore.updateThreadSettings(
			{ pinned: !thread.pinned },
			thread.machine,
			thread.id
		);
	}

	function handleSheetToggleSettle(thread: ThreadSummary): void {
		closeActionSheet();
		void workspaceStore.settleThread(thread.machine, thread.id, !thread.settled);
	}

	function requestSheetDeleteThread(thread: ThreadSummary): void {
		pendingDeleteThread = thread;
		closeActionSheet();
	}

	async function executeSheetDeleteThread(): Promise<void> {
		const target = pendingDeleteThread;
		if (!target || busyDeleteThread) return;
		busyDeleteThread = true;
		try {
			await workspaceStore.deleteThread(target.machine, target.id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Delete failed');
		} finally {
			busyDeleteThread = false;
			pendingDeleteThread = null;
		}
	}

	function handleSheetMoveThreadToGroup(threadKey: string, targetGroupId: string | null): void {
		const current = freshOrg();
		const currentGroup = findGroupForThread(current.groups, threadKey);
		const next = assignThreadToGroup(current, threadKey, targetGroupId);
		closeActionSheet();
		if (next === current) return;
		if (targetGroupId === null) {
			commitOrg(next);
			if (currentGroup) toast('Removed from group');
			return;
		}
		const targetGroup = current.groups.find((g) => g.id === targetGroupId);
		const finalState = targetGroup?.collapsed
			? setGroupCollapsed(next, targetGroupId, false)
			: next;
		commitOrg(finalState);
		if (targetGroup) toast(`Moved to ${targetGroup.name}`);
	}

	function handleSheetCreateGroupWithThread(thread: ThreadSummary): void {
		const baseName =
			thread.branch && thread.branch !== 'main' && thread.branch !== 'master'
				? thread.branch
				: thread.machine;
		const current = freshOrg();
		const res = createGroup(current, baseName, [threadKeyOf(thread)]);
		if (!res.group) {
			toast.error('Group limit reached');
			return;
		}
		commitOrg(res.state);
		closeActionSheet();
		workspaceStore.railGroupMode = 'groups';
		toast(`Added to ${res.group.name}`);
	}

	async function handleSheetSettleGroup(group: ThreadGroup): Promise<void> {
		closeActionSheet();
		const members = allOpenThreads.filter(
			(t) => group.threadKeys.includes(threadKeyOf(t)) && !workspaceStore.isThreadCachedResting(t)
		);
		if (members.length === 0) return;
		let settledCount = 0;
		let failedCount = 0;
		for (const t of members) {
			try {
				await workspaceStore.updateThreadSettings({ settled: true }, t.machine, t.id);
				settledCount += 1;
			} catch {
				failedCount += 1;
			}
		}
		if (settledCount > 0 && failedCount === 0) {
			toast(`Marked ${settledCount} ${settledCount === 1 ? 'thread' : 'threads'} done`);
		} else if (settledCount > 0 && failedCount > 0) {
			toast.error(`Marked ${settledCount} done; ${failedCount} failed`);
		} else if (failedCount > 0) {
			toast.error('Could not mark group threads done');
		}
	}

	function autofocusInput(node: HTMLInputElement): void {
		requestAnimationFrame(() => {
			node.focus();
			node.select();
		});
	}

	function handleMachineHeaderTap(m: Machine, threadCount: number): void {
		if (threadCount === 0) {
			openMachine(m.slug);
			return;
		}
		workspaceStore.toggleMachineCollapsed(m.slug);
	}

	$effect(() => {
		const el = scrollEl;
		const _mode = workspaceStore.railGroupMode;
		const _len = workspaceStore.threads.length + workspaceStore.machines.length;
		const _stopped = stoppedExpanded;
		const _done = settledExpanded;
		void _mode;
		void _len;
		void _stopped;
		void _done;
		if (!el) return;
		requestAnimationFrame(syncOverflow);
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(syncOverflow);
		ro.observe(el);
		return () => ro.disconnect();
	});

	function openThread(thread: ThreadSummary): void {
		closeActionSheet();
		if (workspaceStore.inspectorMode === 'diff') {
			workspaceStore.inspectorMode = null;
		}
		const current = freshOrg();
		const key = threadKeyOf(thread);
		const prevVisited = current.visitedAt[key];
		const updatedMs = thread.updated_at ? Date.parse(thread.updated_at) : NaN;
		const needsRemoteSync =
			key in current.completedUnseenAt ||
			prevVisited === undefined ||
			(Number.isFinite(updatedMs) && updatedMs > prevVisited);
		const next = markThreadVisited(current, key, Date.now(), thread.updated_at);
		if (next !== current) {
			commitOrg(next, needsRemoteSync ? 'passive' : 'local_only');
		}
		void workspaceStore.selectThread(thread.machine, thread.id);
		workspaceStore.mobileTab = 'chat';
	}

	function openMachine(slug: string): void {
		closeActionSheet();
		if (workspaceStore.inspectorMode === 'diff') {
			workspaceStore.inspectorMode = null;
		}
		void workspaceStore.selectMachine(slug);
		workspaceStore.mobileTab = 'chat';
	}

	function startNewTask(): void {
		closeActionSheet();
		if (workspaceStore.inspectorMode === 'diff') {
			workspaceStore.inspectorMode = null;
		}
		workspaceStore.startDraftThread();
		workspaceStore.mobileTab = 'chat';
	}

	function startNewTaskInGroup(e: MouseEvent, group: ThreadGroup, groupThreads: ThreadSummary[]): void {
		e.stopPropagation();
		closeActionSheet();
		if (workspaceStore.inspectorMode === 'diff') {
			workspaceStore.inspectorMode = null;
		}
		if (group.collapsed) {
			const current = freshOrg();
			const next = setGroupCollapsed(current, group.id, false);
			if (next !== current) commitOrg(next);
		}
		const targetMachine =
			groupThreads.find((t) => workspaceStore.machines.some((m) => m.slug === t.machine))?.machine ||
			workspaceStore.activeMachineSlug ||
			workspaceStore.machines[0]?.slug;
		workspaceStore.startDraftThread(targetMachine, { groupId: group.id });
		workspaceStore.mobileTab = 'chat';
	}

	function openNewMachine(): void {
		closeActionSheet();
		workspaceStore.newMachineModalOpen = true;
	}

	async function startStoppedMachine(e: MouseEvent, m: Machine): Promise<void> {
		e.stopPropagation();
		if (startingSlug) return;
		startingSlug = m.slug;
		try {
			await workspaceStore.runLifecycle(m.slug, 'start');
			toast.success(`${m.slug} started`);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : `Could not start ${m.slug}`);
		} finally {
			startingSlug = null;
		}
	}

	function formatDuration(sec?: number): string {
		if (!sec || sec <= 0) return '4h';
		const h = Math.round(sec / 3600);
		if (h >= 1) return `${h}h`;
		return `${Math.max(1, Math.round(sec / 60))}m`;
	}

	async function quickDecide(
		e: MouseEvent,
		approval: PendingApproval,
		decision: 'grant' | 'deny'
	): Promise<void> {
		e.stopPropagation();
		if (busyApproval) return;
		busyApproval = { id: approval.id, decision };
		try {
			await workspaceStore.decideApproval(
				approval.machine,
				approval.id,
				decision,
				approval.kind === 'connector_grant' ? (approval.duration_s ?? 14400) : undefined,
				approval.scope
			);
			toast.success(decision === 'grant' ? 'Allowed' : 'Denied');
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Approval request failed');
		} finally {
			busyApproval = null;
		}
	}
</script>

<svelte:window onkeydown={handleWindowKey} />

{#snippet workingSpinner()}
	<span class="ws-working-spinner" aria-hidden="true">
		<svg viewBox="0 0 14 14" width="12" height="12" fill="none">
			<circle
				cx="7"
				cy="7"
				r="5"
				stroke="currentColor"
				stroke-width="1.85"
				stroke-dasharray="4 3"
				stroke-linecap="round"
			/>
		</svg>
	</span>
{/snippet}

{#snippet machineGlyph(m?: Machine)}
	{#if isFrozen(m) || isPaused(m) || isStopped(m) || m?.state === 'error' || (m && m.state !== 'running')}
		<span class="mob-m-glyph" aria-hidden="true">
			{#if isFrozen(m)}
				<span class="mob-m-ice"><Snowflake size={11} /></span>
			{:else if isPaused(m)}
				<span class="ws-dot-paused"></span>
			{:else if isStopped(m)}
				<span class="ws-dot-stopped"></span>
			{:else if m?.state === 'error'}
				<span class="ws-dot-err"></span>
			{:else}
				<span class="ws-arc-spinner"></span>
			{/if}
		</span>
	{/if}
{/snippet}

{#snippet threadStatusGlyph(thread: ThreadSummary)}
	{@const st = resolveThreadStatus(thread, statusCtx)}
	{#if st.kind === 'approval'}
		<span class="ws-status-dot ws-status-dot--approval" aria-hidden="true"></span>
	{:else if st.kind === 'input'}
		<span class="ws-status-dot ws-status-dot--input" aria-hidden="true"></span>
	{:else if st.kind === 'failed'}
		<span class="ws-status-dot ws-status-dot--failed" aria-hidden="true"></span>
	{:else if st.kind === 'working'}
		{@render workingSpinner()}
	{:else if st.kind === 'unread_done'}
		<span class="ws-status-check" aria-hidden="true"><Icons name="check" size={12} /></span>
	{:else if thread.trigger_origin}
		<span class="mob-trig-icon" aria-hidden="true">
			<Icons name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'} size={13} />
		</span>
	{/if}
{/snippet}

{#snippet mobThreadRow(thread: ThreadSummary, opts: { compact?: boolean; showMachine?: boolean })}
	{@const key = threadKeyOf(thread)}
	{@const isSelected = activeThreadKey === key}
	{@const isResting = workspaceStore.isThreadCachedResting(thread)}
	{@const status = resolveThreadStatus(thread, statusCtx)}
	{@const m = machineBySlug(thread.machine)}
	<div
		class="mob-row-wrap"
		class:is-selected={isSelected}
		class:is-recede-subtle={status.recede === 'subtle' && !isSelected}
		class:mob-row-wrap--done={thread.settled}
	>
		<button
			type="button"
			class="mob-row ws-interactive"
			class:mob-row--compact={opts.compact}
			class:is-selected={isSelected}
			class:is-resting={isResting}
			class:is-recede-muted={status.recede === 'muted' && !isSelected}
			onclick={() => openThread(thread)}
		>
			{#if opts.compact}
				<span class="mob-row-title-wrap">
					<span class="mob-status-slot" aria-hidden="true">
						{@render threadStatusGlyph(thread)}
					</span>
					<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
				</span>
				<span class="mob-row-trail">
					{#if thread.pinned && status.kind !== 'working'}
						<span class="mob-pin-mark" aria-label="Pinned"><Icons name="pin" size={11} /></span>
					{/if}
					{#if status.kind === 'working' && status.elapsedLabel}
						<span class="mob-card-elapsed ws-tabular">{status.elapsedLabel}</span>
					{:else}
						<span class="mob-card-age ws-tabular">{status.relativeLabel}</span>
					{/if}
				</span>
			{:else}
				<div class="mob-card-row">
					<span class="mob-row-title-wrap">
						<span class="mob-status-slot" aria-hidden="true">
							{@render threadStatusGlyph(thread)}
						</span>
						<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
					</span>
					<span class="mob-row-trail">
						{#if thread.pinned && status.kind !== 'working'}
							<span class="mob-pin-mark" aria-label="Pinned"><Icons name="pin" size={11} /></span>
						{/if}
						{#if status.kind === 'working' && status.elapsedLabel}
							<span class="mob-card-elapsed ws-tabular">{status.elapsedLabel}</span>
						{:else}
							<span class="mob-card-age ws-tabular">{status.relativeLabel}</span>
						{/if}
					</span>
				</div>
				{#if opts.showMachine}
					<div class="mob-card-sub">
						<span class="mob-machine-tag">
							{@render machineGlyph(m)}
							<span>{thread.machine}</span>
						</span>
						{#if isFrozen(m)}
							<span aria-hidden="true">·</span>
							<span class="mob-asleep">Frozen</span>
						{:else if isPaused(m)}
							<span aria-hidden="true">·</span>
							<span class="mob-asleep">Paused</span>
						{:else if thread.branch && thread.branch !== 'main' && thread.branch !== 'master'}
							<span aria-hidden="true">·</span>
							<span class="mob-branch ws-mono">{thread.branch}</span>
						{/if}
					</div>
				{/if}
			{/if}
		</button>
		<button
			type="button"
			class="mob-row-more ws-interactive"
			aria-label={`Thread actions for ${thread.title || 'Untitled thread'}`}
			onclick={(e) => openThreadSheet(e, thread)}
		>
			<Icons name="more" size={15} />
		</button>
	</div>
{/snippet}

<div class="mob-inbox-wrap" class:has-bottom-overflow={hasBottomOverflow}>
	<section
		class="mob-inbox ws-scroll"
		aria-label="Inbox"
		bind:this={scrollEl}
		onscroll={syncOverflow}
	>
		{#if workspaceStore.railGroupMode !== 'machine' || showSearchBar}
		<div class="mob-controls">
			<div class="mob-mode-bar">
				<button
					type="button"
					class="mob-search-toggle ws-interactive"
					class:is-active={showSearchBar}
					title={showSearchBar ? 'Hide thread filter' : 'Filter threads'}
					aria-label={showSearchBar ? 'Hide thread filter' : 'Filter threads'}
					aria-pressed={showSearchBar}
					onclick={toggleSearch}
				>
					<Icons name="filter" size={14} />
				</button>

				<SegmentedControl
					options={[
						{ value: 'machine', label: 'Machine', title: 'Organize by machine' },
						{ value: 'groups', label: 'Groups', title: 'Organize by custom groups' },
						{ value: 'recent', label: 'Recent', title: 'Organize by most recent' }
					]}
					value={workspaceStore.railGroupMode}
					ariaLabel="Organize threads"
					role="group"
					size="md"
					fullWidth={true}
					onchange={(mode) => setOrgMode(mode)}
				/>

				<button
					type="button"
					class="mob-sort-btn ws-interactive"
					aria-label={orgState.sortMode === 'updated_at'
						? 'Sorted by latest activity; tap to sort by created date'
						: 'Sorted by created date; tap to sort by latest activity'}
					onclick={toggleSortMode}
				>
					<span class="mob-sort-pill">
						<Icons name="chevrons-up-down" size={12} />
						<span class="mob-sort-label-stack">
							<span
								class="mob-sort-label"
								class:is-hidden={orgState.sortMode !== 'updated_at'}
								aria-hidden={orgState.sortMode !== 'updated_at' || undefined}
							>
								Latest
							</span>
							<span
								class="mob-sort-label"
								class:is-hidden={orgState.sortMode !== 'created_at'}
								aria-hidden={orgState.sortMode !== 'created_at' || undefined}
							>
								Created
							</span>
						</span>
					</span>
				</button>
			</div>

			{#if showSearchBar}
				<div class="mob-inbox-bar">
					<div class="mob-search-wrap">
						<span class="mob-search-icon" aria-hidden="true">
							<Icons name="filter" size={13} />
						</span>
						<input
							bind:this={searchInputEl}
							type="search"
							class="mob-search-input"
							placeholder="Filter threads…"
							aria-label="Filter threads"
							bind:value={searchQuery}
							onkeydown={(e) => {
								if (e.key === 'Escape') {
									e.preventDefault();
									if (searchQuery) {
										searchQuery = '';
									} else {
										searchOpen = false;
									}
								}
							}}
						/>
						<button
							type="button"
							class="mob-search-clear ws-interactive"
							aria-label={searchQuery ? 'Clear filter' : 'Close filter'}
							onclick={() => {
								if (searchQuery) {
									searchQuery = '';
									searchInputEl?.focus();
								} else {
									searchOpen = false;
								}
							}}
						>
							<Icons name="x" size={13} />
						</button>
					</div>
				</div>
			{/if}
		</div>
		{/if}

		<div class="mob-inbox-body">
			{#if needsYouThreads.length > 0 || orphanApprovals.length > 0}
				<section class="mob-section mob-section--inset">
					<div class="mob-sec-head">
						<span class="mob-sec-label">Needs you</span>
						<span class="mob-sec-count mob-sec-count--warn ws-tabular">
							{needsYouThreads.length + orphanApprovals.length}
						</span>
					</div>

					<div class="mob-cards">
						{#each needsYouThreads as thread (threadKeyOf(thread))}
							{@const apr = approvalForThread(thread)}
							<div
								class="mob-card mob-card--warn ws-interactive"
								role="button"
								tabindex="0"
								onclick={() => openThread(thread)}
								onkeydown={(e) => {
									if (e.key === 'Enter' || e.key === ' ') {
										e.preventDefault();
										openThread(thread);
									}
								}}
							>
								<div class="mob-card-row">
									<span class="mob-row-title-wrap">
										{@render threadStatusGlyph(thread)}
										<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
									</span>
									<span class="mob-card-age ws-tabular">
										{formatRelativeShort(thread.updated_at, workspaceStore.nowMs)}
									</span>
								</div>
								<div class="mob-card-sub">
									<span class="mob-needs-slug">{thread.machine}</span>
									{#if apr && apr.kind !== 'question' && apr.kind !== 'secret' && apr.kind !== 'questionnaire'}
										<span aria-hidden="true">·</span>
										<span class="mob-card-reason">
											{#if apr.connector}
												Allow {apr.connector}{apr.scope
													? ` (${formatApprovalScopeInline(apr.scope, apr.kind)})`
													: ''}
											{:else}
												{apr.reason}
											{/if}
										</span>
									{:else if !apr && thread.status_line}
										<span aria-hidden="true">·</span>
										<span>{thread.status_line}</span>
									{/if}
								</div>
								{#if apr}
									{#if apr.kind === 'question' || apr.kind === 'secret' || apr.kind === 'questionnaire'}
										<!-- svelte-ignore a11y_no_static_element_interactions -->
										<div
											class="mob-inline-approval"
											onclick={(e) => e.stopPropagation()}
											onkeydown={(e) => e.stopPropagation()}
										>
											<ApprovalCard approval={apr} showShortcuts={false} />
										</div>
									{:else}
										<div class="mob-approve-bar">
											<button
												type="button"
												class="mob-act-btn mob-act-btn--ghost ws-interactive"
												disabled={busyApproval?.id === apr.id}
												aria-busy={busyApproval?.id === apr.id && busyApproval.decision === 'deny'}
												onclick={(e) => void quickDecide(e, apr, 'deny')}
											>
												{busyApproval?.id === apr.id && busyApproval.decision === 'deny'
													? 'Denying…'
													: 'Deny'}
											</button>
											<button
												type="button"
												class="mob-act-btn mob-act-btn--primary ws-interactive"
												disabled={busyApproval?.id === apr.id}
												aria-busy={busyApproval?.id === apr.id && busyApproval.decision === 'grant'}
												onclick={(e) => void quickDecide(e, apr, 'grant')}
											>
												{busyApproval?.id === apr.id && busyApproval.decision === 'grant'
													? 'Allowing…'
													: apr.kind === 'connector_grant'
														? `Allow ${formatDuration(apr.duration_s)}`
														: 'Approve'}
											</button>
										</div>
									{/if}
								{/if}
							</div>
						{/each}

						{#each orphanApprovals as apr (apr.id)}
							{#if apr.kind === 'question' || apr.kind === 'secret' || apr.kind === 'questionnaire'}
								<ApprovalCard approval={apr} showShortcuts={false} showMachine />
							{:else}
							{@const scopes = parseApprovalScopes(apr.scope, apr.kind)}
							<div class="mob-card mob-card--warn">
								<div class="mob-card-row">
									<span class="mob-row-title-wrap">
										<span class="ws-status-dot ws-status-dot--approval" aria-hidden="true"></span>
										<span class="mob-card-title">
											{apr.connector ? `Allow ${apr.connector}` : 'Approval needed'}
										</span>
									</span>
									<span class="ws-mono mob-card-age">{apr.machine}</span>
								</div>
								{#if scopes.length > 0}
									<div class="mob-scope-list">
										{#each scopes as scopeItem (scopeItem)}
											<span class="mob-scope-chip ws-mono">{scopeItem}</span>
										{/each}
									</div>
								{/if}
								{#if apr.reason}
									<div class="mob-card-sub mob-card-sub--wrap">
										<span>{apr.reason}</span>
									</div>
								{/if}
								<div class="mob-approve-bar">
									<button
										type="button"
										class="mob-act-btn mob-act-btn--ghost ws-interactive"
										disabled={busyApproval?.id === apr.id}
										aria-busy={busyApproval?.id === apr.id && busyApproval.decision === 'deny'}
										onclick={(e) => void quickDecide(e, apr, 'deny')}
									>
										{busyApproval?.id === apr.id && busyApproval.decision === 'deny'
											? 'Denying…'
											: 'Deny'}
									</button>
									<button
										type="button"
										class="mob-act-btn mob-act-btn--primary ws-interactive"
										disabled={busyApproval?.id === apr.id}
										aria-busy={busyApproval?.id === apr.id && busyApproval.decision === 'grant'}
										onclick={(e) => void quickDecide(e, apr, 'grant')}
									>
										{busyApproval?.id === apr.id && busyApproval.decision === 'grant'
											? 'Allowing…'
											: apr.kind === 'connector_grant'
												? `Allow ${formatDuration(apr.duration_s)}`
												: 'Approve'}
									</button>
								</div>
							</div>
							{/if}
						{/each}
					</div>
				</section>
			{/if}

			{#if workspaceStore.railGroupMode === 'machine'}
				{#if activeMachines.length > 0}
					<section class="mob-section mob-section--machines">
						{#each activeMachines as m (m.slug)}
							{@const collapsed = trimmedQuery ? false : workspaceStore.isMachineCollapsed(m.slug)}
							{@const mSlice = visibleThreadsForMachine(m.slug)}
							{@const stateLabel = machineStateLabel(m)}
							{@const muted = isFrozen(m) || isPaused(m) || isStopped(m)}
							{@const collapsedAttn = collapsed
								? resolveCollapsedAttention(mSlice.all, statusCtx)
								: null}
							{@const repoPath = resolveMachinePath(m, mSlice.all)}
							<div class="mob-machine-group">
								<div class="mob-machine-head">
									<button
										type="button"
										class="mob-machine-head-btn ws-interactive"
										aria-expanded={mSlice.totalCount > 0 ? !collapsed : undefined}
										title={repoPath ? `${m.slug} · ${repoPath}` : m.slug}
										onclick={() => handleMachineHeaderTap(m, mSlice.totalCount)}
									>
										{@render machineGlyph(m)}
										<span class="mob-machine-name-stack">
											<span class="mob-machine-slug" class:is-muted={muted}>{m.slug}</span>
											{#if repoPath && repoPath.toLowerCase() !== m.slug.toLowerCase()}
												<span class="mob-machine-path ws-mono">{repoPath}</span>
											{/if}
										</span>
										{#if collapsedAttn}
											<span
												class="ws-status-dot ws-status-dot--{collapsedAttn.kind}"
												aria-label={collapsedAttn.label}
											></span>
										{/if}
										{#if stateLabel}
											<span
												class="mob-machine-state"
												class:is-err={m.state === 'error'}
												class:ws-text-shimmer={isTransitionalStateLabel(stateLabel)}
											>
												{stateLabel}
											</span>
										{/if}
										{#if mSlice.totalCount > 0}
											<span class="mob-head-trail">
												{#if collapsed}
													<span class="mob-sec-count ws-tabular">{mSlice.totalCount}</span>
												{/if}
												<span class="mob-m-chev" aria-hidden="true">
													<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={12} />
												</span>
											</span>
										{/if}
									</button>
								</div>

								{#if !collapsed && mSlice.totalCount > 0}
									<div class="mob-machine-threads">
										{#each mSlice.visible as thread (thread.id)}
											{@render mobThreadRow(thread, { compact: true, showMachine: false })}
										{/each}
										{#if mSlice.hiddenCount > 0 || (showMoreMachines[m.slug] && mSlice.totalCount > MACHINE_THREAD_CAP)}
											<button
												type="button"
												class="mob-more mob-more--indented ws-interactive"
												onclick={() => {
													showMoreMachines = {
														...showMoreMachines,
														[m.slug]: !showMoreMachines[m.slug]
													};
												}}
											>
												{showMoreMachines[m.slug]
													? 'Show fewer'
													: `Show ${mSlice.hiddenCount} more`}
											</button>
										{/if}
									</div>
								{/if}
							</div>
						{/each}
					</section>
				{:else if needsYouThreads.length === 0 && orphanApprovals.length === 0}
					<div class="mob-empty">
						<p>{trimmedQuery ? 'No matching threads.' : 'Nothing waiting on you.'}</p>
						<button type="button" class="mob-new-btn ws-interactive" onclick={startNewTask}>
							<Icons name="plus" size={15} />
							<span>New thread</span>
						</button>
					</div>
				{/if}
			{:else if workspaceStore.railGroupMode === 'groups'}
				<div class="mob-section mob-section--inset">
					{#if creatingGroup}
						<form
							class="mob-group-form"
							onsubmit={(e) => {
								e.preventDefault();
								commitCreateGroup();
							}}
						>
							<input
								type="text"
								class="mob-group-input"
								placeholder="Group name…"
								aria-label="New group name"
								use:autofocusInput
								bind:value={newGroupDraft}
								onkeydown={(e) => {
									if (e.key === 'Escape') {
										e.preventDefault();
										creatingGroup = false;
										newGroupDraft = '';
									}
								}}
								onblur={commitCreateGroup}
							/>
						</form>
					{:else}
						<button
							type="button"
							class="mob-new-group-btn ws-interactive"
							onclick={() => {
								creatingGroup = true;
								newGroupDraft = '';
							}}
						>
							<Icons name="plus" size={14} />
							<span>New group</span>
						</button>
					{/if}
				</div>

				{#if groupsView.sections.length > 0}
					<section class="mob-section mob-section--machines">
						{#each groupsView.sections as sec (sec.group.id)}
							{@const collapsed = trimmedQuery ? false : sec.group.collapsed}
							<div class="mob-machine-group">
								<div class="mob-machine-head">
									<button
										type="button"
										class="mob-machine-head-btn ws-interactive"
										aria-expanded={sec.threads.length > 0 ? !collapsed : undefined}
										onclick={() => {
											const current = freshOrg();
											const next = toggleGroupCollapsed(current, sec.group.id);
											if (next !== current) commitOrg(next);
										}}
									>
										<span class="mob-m-glyph" aria-hidden="true">
											<Icons name="layers" size={13} />
										</span>
										<span class="mob-machine-slug">{sec.group.name}</span>
										{#if sec.group.pinned}
											<span class="mob-pin-mark" aria-label="Pinned group">
												<Icons name="pin" size={11} />
											</span>
										{/if}
										{#if collapsed && sec.attention}
											<span
												class="ws-status-dot ws-status-dot--{sec.attention.kind}"
												aria-label={sec.attention.label}
											></span>
										{/if}
										<span class="mob-head-trail">
											<span class="mob-sec-count ws-tabular">{sec.threads.length}</span>
											{#if sec.threads.length > 0}
												<span class="mob-m-chev" aria-hidden="true">
													<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={12} />
												</span>
											{/if}
										</span>
									</button>
									<button
										type="button"
										class="mob-machine-add ws-interactive"
										aria-label={`New thread in ${sec.group.name}`}
										onclick={(e) => startNewTaskInGroup(e, sec.group, sec.threads)}
									>
										<Icons name="plus" size={15} />
									</button>
									<button
										type="button"
										class="mob-machine-add ws-interactive"
										aria-label={`Group actions for ${sec.group.name}`}
										onclick={(e) => openGroupSheet(e, sec.group)}
									>
										<Icons name="more" size={15} />
									</button>
								</div>

								{#if !collapsed && sec.threads.length > 0}
									<div class="mob-tree-list">
										{#each sec.threads as thread (threadKeyOf(thread))}
											<div class="mob-tree-item">
												{@render mobThreadRow(thread, { compact: false, showMachine: true })}
											</div>
										{/each}
									</div>
								{/if}
							</div>
						{/each}
					</section>
				{/if}

				{#if groupsView.ungrouped.length > 0}
					<section class="mob-section">
						<div class="mob-sec-head mob-sec-head--flush">
							<span class="mob-sec-label">Ungrouped</span>
							<span class="mob-sec-count ws-tabular">{groupsView.ungrouped.length}</span>
						</div>
						<div class="mob-list">
							{#each groupsView.ungrouped as thread (threadKeyOf(thread))}
								{@render mobThreadRow(thread, { compact: false, showMachine: true })}
							{/each}
						</div>
					</section>
				{:else if groupsView.sections.length === 0}
					<div class="mob-empty">
						<p>{trimmedQuery ? 'No matching threads.' : 'No active threads.'}</p>
					</div>
				{/if}
			{:else}
				{#if recentShelves.pinned.length > 0}
					<section class="mob-section">
						<div class="mob-sec-head mob-sec-head--flush">
							<span class="mob-sec-label">Pinned</span>
							<span class="mob-sec-count ws-tabular">{recentShelves.pinned.length}</span>
						</div>
						<div class="mob-list">
							{#each recentShelves.pinned as thread (threadKeyOf(thread))}
								{@render mobThreadRow(thread, { compact: false, showMachine: true })}
							{/each}
						</div>
					</section>
				{/if}

				{#if recentShelves.active.length > 0}
					<section class="mob-section">
						<div class="mob-sec-head mob-sec-head--flush">
							<span class="mob-sec-label">Active</span>
							<span class="mob-sec-count ws-tabular">{recentShelves.active.length}</span>
						</div>
						<div class="mob-list">
							{#each recentShelves.active as thread (threadKeyOf(thread))}
								{@render mobThreadRow(thread, { compact: false, showMachine: true })}
							{/each}
						</div>
					</section>
				{/if}

				{#if orgState.showWorkingShelf && recentShelves.working.length > 0}
					<section class="mob-section mob-section--disclosure">
						<button
							type="button"
							class="mob-done-toggle ws-interactive"
							aria-expanded={workingExpanded}
							onclick={() => {
								workingExpanded = !workingExpanded;
							}}
						>
							<span class="mob-m-chev" aria-hidden="true">
								<Icons name={workingExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
							</span>
							{@render workingSpinner()}
							<span>Working</span>
							<span class="mob-sec-count ws-tabular">{recentShelves.working.length}</span>
						</button>
						{#if workingExpanded}
							<div class="mob-list">
								{#each recentShelves.working as thread (threadKeyOf(thread))}
									{@render mobThreadRow(thread, { compact: false, showMachine: true })}
								{/each}
							</div>
						{/if}
					</section>
				{/if}

				{#if recentShelves.pinned.length === 0 && recentShelves.active.length === 0 && recentShelves.working.length === 0 && orphanApprovals.length === 0}
					<div class="mob-empty">
						<p>{trimmedQuery ? 'No matching threads.' : 'Nothing waiting on you.'}</p>
						<button type="button" class="mob-new-btn ws-interactive" onclick={startNewTask}>
							<Icons name="plus" size={15} />
							<span>New thread</span>
						</button>
					</div>
				{/if}
			{/if}

			{#if stoppedMachines.length > 0 && workspaceStore.railGroupMode === 'machine'}
				<section class="mob-section mob-section--disclosure">
					<button
						type="button"
						class="mob-done-toggle ws-interactive"
						aria-expanded={stoppedExpanded}
						onclick={() => {
							stoppedExpanded = !stoppedExpanded;
						}}
					>
						<span class="mob-m-chev" aria-hidden="true">
							<Icons name={stoppedExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
						</span>
						<span>Stopped</span>
						<span class="mob-sec-count ws-tabular">{stoppedMachines.length}</span>
					</button>
					{#if stoppedExpanded}
						<div class="mob-list">
							{#each stoppedMachines as m (m.slug)}
								<div
									class="mob-row mob-row--machine ws-interactive"
									role="button"
									tabindex="0"
									onclick={() => openMachine(m.slug)}
									onkeydown={(e) => {
										if (e.key === 'Enter' || e.key === ' ') {
											e.preventDefault();
											openMachine(m.slug);
										}
									}}
								>
									<div class="mob-machine-left">
										<div class="mob-machine-head-row">
											{@render machineGlyph(m)}
											<span class="mob-card-title">{m.slug}</span>
										</div>
										<div class="mob-card-sub">
											<span>Stopped</span>
											{#if m.size}
												<span aria-hidden="true">·</span>
												<span class="ws-mono">{m.size}</span>
											{/if}
										</div>
									</div>
									<button
										type="button"
										class="mob-start-btn ws-interactive"
										disabled={startingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)}
										onclick={(e) => void startStoppedMachine(e, m)}
									>
										<span class="mob-start-pill">
											{startingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)
												? 'Starting…'
												: 'Start'}
										</span>
									</button>
								</div>
							{/each}
						</div>
					{/if}
				</section>
			{/if}

			{#if recentShelves.settled.length > 0}
				<section class="mob-section mob-section--disclosure">
					<button
						type="button"
						class="mob-done-toggle ws-interactive"
						aria-expanded={settledExpanded}
						onclick={() => {
							settledExpanded = !settledExpanded;
						}}
					>
						<span class="mob-m-chev" aria-hidden="true">
							<Icons name={settledExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
						</span>
						<span>Done</span>
						<span class="mob-sec-count ws-tabular">{recentShelves.settled.length}</span>
					</button>
					{#if settledExpanded}
						<div class="mob-list">
							{#each settledPage.visible as thread (threadKeyOf(thread))}
								{@render mobThreadRow(thread, { compact: false, showMachine: true })}
							{/each}
						</div>
						{#if settledPage.remaining > 0}
							<button
								type="button"
								class="mob-more ws-interactive"
								onclick={() => {
									settledLimit += SETTLED_PAGE_STEP;
								}}
							>
								Show {settledPage.nextIncrement} more
							</button>
						{/if}
					{:else if activeSettledThread}
						<div class="mob-list">
							{@render mobThreadRow(activeSettledThread, { compact: false, showMachine: true })}
						</div>
					{/if}
				</section>
			{/if}

			<div class="mob-footer-action">
				<button type="button" class="mob-new-machine ws-interactive" onclick={openNewMachine}>
					<span class="mob-new-machine-pill">
						<Icons name="plus" size={14} />
						<span>New machine</span>
					</span>
				</button>
			</div>
		</div>
	</section>

	{#if actionThread || actionGroup}
		<button
			type="button"
			class="mob-sheet-scrim"
			aria-label="Close actions"
			onclick={closeActionSheet}
		></button>
		<div
			class="mob-action-sheet"
			role="dialog"
			aria-modal="true"
			aria-label={actionThread ? 'Thread actions' : 'Group actions'}
		>
			<div class="ws-sheet-handle"></div>

			{#if actionThread}
				{@const tKey = threadKeyOf(actionThread)}
				{@const isResting = workspaceStore.isThreadCachedResting(actionThread)}
				{@const currentGroup = findGroupForThread(orgState.groups, tKey)}
				<div class="mob-sheet-head">
					<span class="mob-sheet-title">{actionThread.title || 'Untitled thread'}</span>
					<span class="mob-sheet-sub ws-mono">{actionThread.machine}</span>
				</div>

				{#if sheetRenaming}
					<form
						class="mob-sheet-rename"
						onsubmit={(e) => {
							e.preventDefault();
							void commitSheetThreadRename(actionThread);
						}}
					>
						<input
							type="text"
							class="mob-group-input"
							aria-label="Rename thread"
							use:autofocusInput
							bind:value={sheetRenameDraft}
						/>
						<div class="mob-sheet-rename-row">
							<button
								type="button"
								class="mob-sheet-pill ws-interactive"
								onclick={() => {
									sheetRenaming = false;
								}}
							>
								Cancel
							</button>
							<button type="submit" class="mob-sheet-pill mob-sheet-pill--primary ws-interactive">
								Save
							</button>
						</div>
					</form>
				{:else if isResting}
					<div class="mob-sheet-list">
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => openThread(actionThread)}
						>
							<Icons name="play" size={15} />
							<span>Wake &amp; open</span>
						</button>

						<div class="mob-sheet-div"></div>
						<div class="mob-sheet-sec">Move to group</div>
						{#each menuGroups as grp (grp.id)}
							{@const inGroup = currentGroup?.id === grp.id}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => handleSheetMoveThreadToGroup(tKey, inGroup ? null : grp.id)}
							>
								<Icons name="layers" size={15} />
								<span class="mob-sheet-ellipsis">{grp.name}</span>
								{#if inGroup}
									<span class="mob-sheet-check"><Icons name="check" size={15} /></span>
								{/if}
							</button>
						{/each}
						{#if currentGroup}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => handleSheetMoveThreadToGroup(tKey, null)}
							>
								<Icons name="x" size={15} />
								<span>Remove from group</span>
							</button>
						{/if}
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => handleSheetCreateGroupWithThread(actionThread)}
						>
							<Icons name="plus" size={15} />
							<span>New group…</span>
						</button>
					</div>
				{:else}
					<div class="mob-sheet-list">
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => handleSheetTogglePin(actionThread)}
						>
							<Icons name="pin" size={15} />
							<span>{actionThread.pinned ? 'Unpin' : 'Pin'}</span>
						</button>
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => handleSheetToggleSettle(actionThread)}
						>
							<Icons name={actionThread.settled ? 'refresh' : 'check'} size={15} />
							<span>{actionThread.settled ? 'Reopen' : 'Mark done'}</span>
						</button>
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => {
								sheetRenameDraft = actionThread.title || '';
								sheetRenaming = true;
							}}
						>
							<Icons name="edit" size={15} />
							<span>Rename</span>
						</button>

						<div class="mob-sheet-div"></div>
						<div class="mob-sheet-sec">Move to group</div>
						{#each menuGroups as grp (grp.id)}
							{@const inGroup = currentGroup?.id === grp.id}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => handleSheetMoveThreadToGroup(tKey, inGroup ? null : grp.id)}
							>
								<Icons name="layers" size={15} />
								<span class="mob-sheet-ellipsis">{grp.name}</span>
								{#if inGroup}
									<span class="mob-sheet-check"><Icons name="check" size={15} /></span>
								{/if}
							</button>
						{/each}
						{#if currentGroup}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => handleSheetMoveThreadToGroup(tKey, null)}
							>
								<Icons name="x" size={15} />
								<span>Remove from group</span>
							</button>
						{/if}
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => handleSheetCreateGroupWithThread(actionThread)}
						>
							<Icons name="plus" size={15} />
							<span>New group…</span>
						</button>

						<div class="mob-sheet-div"></div>
						<button
							type="button"
							class="mob-sheet-item mob-sheet-item--danger ws-interactive"
							onclick={() => requestSheetDeleteThread(actionThread)}
						>
							<Icons name="trash" size={15} />
							<span>Delete</span>
						</button>
					</div>
				{/if}
			{:else if actionGroup}
				<div class="mob-sheet-head">
					<span class="mob-sheet-title">{actionGroup.name}</span>
					<span class="mob-sheet-sub ws-tabular"
						>{actionGroup.threadKeys.length}
						{actionGroup.threadKeys.length === 1 ? 'thread' : 'threads'}</span
					>
				</div>

				{#if sheetRenaming}
					<form
						class="mob-sheet-rename"
						onsubmit={(e) => {
							e.preventDefault();
							commitSheetGroupRename(actionGroup);
						}}
					>
						<input
							type="text"
							class="mob-group-input"
							aria-label="Rename group"
							use:autofocusInput
							bind:value={sheetRenameDraft}
						/>
						<div class="mob-sheet-rename-row">
							<button
								type="button"
								class="mob-sheet-pill ws-interactive"
								onclick={() => {
									sheetRenaming = false;
								}}
							>
								Cancel
							</button>
							<button type="submit" class="mob-sheet-pill mob-sheet-pill--primary ws-interactive">
								Save
							</button>
						</div>
					</form>
				{:else}
					<div class="mob-sheet-list">
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => {
								sheetRenameDraft = actionGroup.name;
								sheetRenaming = true;
							}}
						>
							<Icons name="edit" size={15} />
							<span>Rename group</span>
						</button>
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => {
								const current = freshOrg();
								const next = toggleGroupPinned(current, actionGroup.id);
								if (next !== current) commitOrg(next);
								closeActionSheet();
							}}
						>
							<Icons name="pin" size={15} />
							<span>{actionGroup.pinned ? 'Unpin group' : 'Pin group'}</span>
						</button>
						{#if canMoveGroup(actionGroup.id, -1)}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => {
									const current = freshOrg();
									const next = moveGroupByStep(current, actionGroup.id, -1);
									if (next !== current) commitOrg(next);
									closeActionSheet();
								}}
							>
								<Icons name="arrow-up" size={15} />
								<span>Move up</span>
							</button>
						{/if}
						{#if canMoveGroup(actionGroup.id, 1)}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => {
									const current = freshOrg();
									const next = moveGroupByStep(current, actionGroup.id, 1);
									if (next !== current) commitOrg(next);
									closeActionSheet();
								}}
							>
								<Icons name="arrow-down" size={15} />
								<span>Move down</span>
							</button>
						{/if}
						{#if actionGroup.threadKeys.length > 0}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => void handleSheetSettleGroup(actionGroup)}
							>
								<Icons name="check" size={15} />
								<span>Mark all done</span>
							</button>
						{/if}
						<div class="mob-sheet-div"></div>
						<button
							type="button"
							class="mob-sheet-item mob-sheet-item--danger ws-interactive"
							onclick={() => {
								const current = freshOrg();
								const next = ungroupGroup(current, actionGroup.id);
								if (next !== current) commitOrg(next);
								closeActionSheet();
							}}
						>
							<Icons name="trash" size={15} />
							<span>Ungroup</span>
						</button>
					</div>
				{/if}
			{/if}
		</div>
	{/if}

	<ConfirmDialog
		open={pendingDeleteThread !== null}
		title="Delete thread?"
		description={pendingDeleteThread ? deleteThreadDescription(pendingDeleteThread.title) : undefined}
		confirmLabel="Delete"
		busyLabel="Deleting…"
		tone="danger"
		busy={busyDeleteThread}
		testid="ws-confirm-delete-thread"
		onconfirm={() => void executeSheetDeleteThread()}
		onclose={() => {
			if (!busyDeleteThread) pendingDeleteThread = null;
		}}
	/>
</div>

<style>
	.mob-inbox-wrap {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	.mob-inbox-wrap.has-bottom-overflow::after {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 16px;
		pointer-events: none;
		background: linear-gradient(to top, var(--ws-canvas-bg), transparent);
		z-index: 4;
	}

	.mob-inbox {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
		background: var(--ws-canvas-bg);
	}

	.mob-controls {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 8px 16px;
		border-bottom: 1px solid var(--ws-hairline, var(--ws-border-soft));
		background: var(--ws-canvas-bg);
	}

	.mob-inbox-bar {
		display: flex;
		align-items: center;
		gap: 8px;
	}

	.mob-search-toggle {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 34px;
		height: 34px;
		box-sizing: border-box;
		padding: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: 0 0 34px;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-search-toggle::after {
		content: '';
		position: absolute;
		inset: -5px;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-search-toggle:hover {
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
	}
	.mob-search-toggle:active {
		transform: scale(0.97);
	}
	.mob-search-toggle.is-active {
		background: var(--ws-surface-muted);
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}

	.mob-search-wrap {
		position: relative;
		display: flex;
		align-items: center;
		flex: 1;
		min-width: 0;
		height: 34px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-elevated-bg);
	}
	.mob-search-wrap:focus-within {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.mob-search-icon {
		display: inline-flex;
		align-items: center;
		padding-left: 10px;
		color: var(--ws-ink-3);
		pointer-events: none;
		flex: none;
	}

	.mob-search-input {
		flex: 1;
		min-width: 0;
		height: 100%;
		padding: 0 8px;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 16px;
		outline: none;
	}
	.mob-search-input::placeholder {
		color: var(--ws-ink-3);
		font-size: 13px;
	}
	.mob-search-input::-webkit-search-cancel-button {
		display: none;
	}

	.mob-search-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	.mob-mode-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
	}

	/* Fixed-width + CSS grid-stacked sort button: guaranteed 0.00px layout shift on Latest <-> Created */
	.mob-sort-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 84px;
		min-width: 84px;
		max-width: 84px;
		height: 34px;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		cursor: pointer;
		flex: 0 0 84px;
		transition: transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-sort-btn::after {
		content: '';
		position: absolute;
		inset: -5px 0;
	}
	.mob-sort-btn:active {
		transform: scale(0.97);
	}

	.mob-sort-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 4px;
		width: 100%;
		height: 34px;
		box-sizing: border-box;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font-size: 11.5px;
		font-weight: 500;
		white-space: nowrap;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-sort-btn:hover .mob-sort-pill {
			border-color: var(--ws-border-strong);
			color: var(--ws-ink);
		}
	}

	.mob-sort-label-stack {
		display: inline-grid;
		align-items: center;
		justify-items: start;
	}

	.mob-sort-label {
		grid-area: 1 / 1;
	}
	.mob-sort-label.is-hidden {
		visibility: hidden;
	}

	.mob-inbox-body {
		display: flex;
		flex-direction: column;
		gap: 14px;
		padding: 12px 0 28px;
	}

	.mob-section {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.mob-section--inset {
		padding: 0 16px;
	}

	.mob-section--machines {
		gap: 0;
		border-top: 1px solid var(--ws-border-soft);
	}

	.mob-section--disclosure {
		gap: 4px;
	}

	.mob-machine-group {
		display: flex;
		flex-direction: column;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.mob-machine-head {
		display: flex;
		align-items: center;
		min-height: 46px;
		padding: 3px 10px 3px 16px;
		box-sizing: border-box;
		background: var(--ws-canvas-bg);
	}

	.mob-machine-head-btn {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 44px;
		padding: 4px 4px 4px 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}

	.mob-machine-name-stack {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 1px;
		min-width: 0;
		flex: 1;
	}

	.mob-machine-path {
		font-size: 11.5px;
		line-height: 15px;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-m-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		min-width: 16px;
		color: var(--ws-ink-muted);
		flex: none;
	}

	.mob-head-trail {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		margin-left: auto;
		flex: none;
	}
	.mob-machine-state + .mob-head-trail {
		margin-left: 0;
	}

	.mob-machine-slug {
		flex: 0 1 auto;
		min-width: 0;
		font-size: 13.5px;
		line-height: 18px;
		font-weight: 600;
		letter-spacing: -0.01em;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.mob-machine-slug.is-muted {
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.mob-machine-state {
		flex: none;
		margin-left: auto;
		font-size: 11.5px;
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.mob-machine-state.is-err {
		color: var(--hk-err);
	}

	.mob-machine-add {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 44px;
		min-width: 32px;
		min-height: 44px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-machine-add::after {
		content: '';
		position: absolute;
		inset: 0 -6px;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-machine-add:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.mob-machine-add:active {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
		transform: scale(0.97);
	}

	.mob-machine-threads {
		display: flex;
		flex-direction: column;
		gap: 1px;
		padding-bottom: 6px;
	}
	.mob-machine-threads .mob-row-wrap {
		border-bottom: 0;
	}

	/* 1px tree connector rail + elbow on mobile Groups */
	.mob-tree-list {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--ws-border-soft);
		padding-left: 22px;
	}

	.mob-tree-item {
		position: relative;
		padding-left: 10px;
	}
	.mob-tree-item::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: 1px;
		background: var(--ws-tree-rail);
	}
	.mob-tree-item:last-child::before {
		display: none;
	}
	.mob-tree-item::after {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		width: 9px;
		height: 22px;
		border-left: 1px solid var(--ws-tree-rail);
		border-bottom: 1px solid var(--ws-tree-rail);
		border-bottom-left-radius: 6px;
		box-sizing: border-box;
		pointer-events: none;
	}

	.mob-new-group-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		width: 100%;
		min-height: 44px;
		border: 1px dashed var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.mob-group-form {
		width: 100%;
	}

	.mob-group-input {
		width: 100%;
		height: 44px;
		padding: 0 12px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 16px;
		box-sizing: border-box;
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.mob-sec-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 0 2px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.mob-sec-head--flush {
		padding: 0 16px;
	}

	.mob-sec-label {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.mob-sec-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	.mob-sec-count--warn {
		color: var(--hk-warn);
		font-weight: 600;
	}

	.mob-cards {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.mob-list {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.mob-card {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 12px 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		cursor: pointer;
	}

	.mob-card--warn {
		padding: 12px 14px;
		border-color: var(--ws-approval-border);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
	}

	.mob-needs-slug {
		color: var(--ws-ink-2);
		flex: none;
	}

	.mob-row-wrap {
		display: flex;
		align-items: center;
		width: 100%;
		padding-right: 10px;
		box-sizing: border-box;
		border-bottom: 1px solid var(--ws-border-soft);
	}
	.mob-row-wrap:last-child,
	.mob-tree-item:last-child .mob-row-wrap {
		border-bottom: 0;
	}
	.mob-row-wrap.is-selected {
		background: var(--ws-selected-row-bg);
	}
	.mob-row-wrap.is-recede-subtle {
		opacity: 1;
	}
	.mob-row-wrap--done {
		opacity: 0.72;
	}

	.mob-row {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 4px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 54px;
		padding: 10px 4px 10px 16px;
		border: 0;
		border-radius: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-row--compact {
		flex-direction: row;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-height: 44px;
		padding: 0 4px 0 28px;
	}
	.mob-row.is-recede-muted .mob-card-title {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.mob-row.is-selected .mob-card-title,
	.mob-row:active .mob-card-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-row:hover {
			background: var(--ws-hover-canvas);
		}
	}
	.mob-row:active {
		background: var(--ws-hover-canvas);
	}

	.mob-row-more {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 44px;
		min-width: 32px;
		min-height: 44px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}
	.mob-row-more::after {
		content: '';
		position: absolute;
		inset: 0 -6px;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-row-more:hover {
			color: var(--ws-ink);
			background: var(--ws-hover-canvas);
		}
	}
	.mob-row-more:active {
		color: var(--ws-ink);
		background: var(--ws-hover-canvas);
	}

	.mob-row--machine {
		flex-direction: row;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 10px 16px;
		border-bottom: 1px solid var(--ws-border-soft);
	}
	.mob-row--machine:last-child {
		border-bottom: 0;
	}

	.mob-machine-left {
		display: flex;
		flex-direction: column;
		gap: 3px;
		min-width: 0;
		flex: 1;
	}

	.mob-machine-head-row {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
	}

	.mob-start-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		min-width: 44px;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		cursor: pointer;
		flex: none;
	}
	.mob-start-btn:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.mob-start-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
	}

	.mob-card-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-width: 0;
	}

	.mob-row-title-wrap {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		flex: 1;
	}

	.mob-status-slot {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 14px;
		flex: none;
	}

	.mob-row-trail {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: none;
	}

	.mob-pin-mark {
		display: inline-flex;
		color: var(--ws-ink-3);
	}

	.mob-trig-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}

	.mob-card-title {
		font-size: 13.5px;
		line-height: 1.35;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-card-age,
	.mob-card-elapsed {
		font-size: 11.5px;
		font-weight: 400;
		font-variant-numeric: tabular-nums;
		color: var(--ws-ink-3);
		flex: none;
	}
	.mob-row-wrap.is-selected .mob-card-age,
	.mob-row-wrap.is-selected .mob-card-elapsed,
	.mob-row-wrap.is-selected .mob-pin-mark {
		color: var(--ws-ink-2);
	}

	.mob-card-sub {
		display: flex;
		align-items: center;
		gap: 6px;
		font-size: 12px;
		color: var(--ws-ink-3);
		min-width: 0;
	}

	.mob-machine-tag {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: none;
	}

	.mob-m-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		flex: none;
	}

	.mob-m-ice {
		display: inline-flex;
		color: var(--hk-ice-ink);
	}

	.mob-branch {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mob-card-reason {
		color: var(--ws-ink-2);
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-asleep {
		color: var(--ws-ink-3);
	}

	.mob-scope-list {
		display: flex;
		flex-wrap: wrap;
		gap: 5px;
		min-width: 0;
		max-width: 100%;
	}

	.mob-scope-chip {
		display: inline-flex;
		align-items: center;
		min-height: 22px;
		max-width: 100%;
		padding: 3px 7px;
		border: 1px solid var(--ws-approval-chip-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-chip-bg);
		color: var(--ws-approval-chip-ink);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1.35;
		overflow-wrap: anywhere;
		word-break: break-word;
		box-sizing: border-box;
	}

	.mob-card-sub--wrap {
		white-space: normal;
		overflow-wrap: anywhere;
		word-break: break-word;
		color: var(--ws-ink-2);
	}

	.mob-inline-approval {
		padding-top: 4px;
		min-width: 0;
	}

	.mob-approve-bar {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		gap: 8px;
		padding-top: 4px;
	}

	.mob-act-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 32px;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}
	.mob-act-btn::after {
		content: '';
		position: absolute;
		inset: -6px 0;
	}

	.mob-act-btn--ghost {
		border: 1px solid var(--ws-approval-secondary-border);
		background: var(--ws-approval-secondary-bg);
		color: var(--ws-approval-secondary-ink);
		font-weight: 500;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-act-btn--ghost:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
			background: var(--ws-approval-secondary-bg-hover);
			color: var(--ws-ink);
		}
		.mob-act-btn--primary:hover:not(:disabled) {
			background: var(--ws-approval-primary-bg-hover);
		}
	}
	.mob-act-btn--ghost:active:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-approval-secondary-bg-hover);
		color: var(--ws-ink);
	}

	.mob-act-btn--primary {
		border: 1px solid var(--ws-approval-primary-border);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
	}
	.mob-act-btn--primary:active:not(:disabled) {
		background: var(--ws-approval-primary-bg-hover);
	}
	.mob-act-btn:disabled {
		opacity: 0.6;
		cursor: progress;
	}

	.mob-more,
	.mob-done-toggle {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 44px;
		height: 44px;
		padding: 0 16px;
		border: 0;
		border-radius: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		text-align: left;
	}
	.mob-more--indented {
		padding-left: 50px;
		border-top: 0;
		font-size: var(--ws-text-sm);
	}
	.mob-done-toggle .mob-sec-count {
		margin-left: auto;
	}

	.mob-footer-action {
		display: flex;
		padding: 4px 16px 0;
	}

	.mob-new-machine {
		display: flex;
		align-items: center;
		width: 100%;
		min-height: 44px;
		height: 44px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		cursor: pointer;
	}

	.mob-new-machine-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		width: 100%;
		height: var(--ws-btn-md-h, 40px);
		padding: 0 14px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
		font-weight: 500;
		white-space: nowrap;
	}

	.mob-new-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 44px;
		padding: 0 14px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}

	.mob-empty {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 12px;
		padding: 40px 16px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-base);
	}
	.mob-empty p {
		margin: 0;
	}

	/* Mobile Bottom Action Sheet (44px touch targets) */
	.mob-sheet-scrim {
		position: fixed;
		inset: 0;
		z-index: 70;
		border: 0;
		background: var(--ws-modal-scrim);
		cursor: default;
	}

	.mob-action-sheet {
		position: fixed;
		left: 0;
		right: 0;
		bottom: 0;
		z-index: 80;
		display: flex;
		flex-direction: column;
		max-height: 78dvh;
		padding: 0 14px calc(16px + env(safe-area-inset-bottom, 0px));
		border-top: 1px solid var(--ws-border-soft);
		border-radius: 14px 14px 0 0;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.mob-sheet-head {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 10px 4px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.mob-sheet-title {
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
	}

	.mob-sheet-sub {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.mob-sheet-list {
		display: flex;
		flex-direction: column;
		padding-top: 6px;
	}

	.mob-sheet-sec {
		padding: 6px 8px 4px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
	}

	.mob-sheet-item {
		display: flex;
		align-items: center;
		gap: 10px;
		width: 100%;
		min-height: 44px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-base);
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-sheet-item:hover {
			background: var(--ws-hover-canvas);
		}
		.mob-sheet-item--danger:hover {
			background: var(--hk-err-wash);
		}
	}
	.mob-sheet-item:active {
		background: var(--ws-hover-canvas);
	}
	.mob-sheet-item--danger {
		color: var(--hk-err);
	}
	.mob-sheet-item--danger:active {
		background: var(--hk-err-wash);
	}

	.mob-sheet-ellipsis {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mob-sheet-check {
		margin-left: auto;
		display: inline-flex;
		color: var(--ws-accent);
	}

	.mob-sheet-div {
		height: 1px;
		margin: 6px 0;
		background: var(--ws-border-soft);
	}

	.mob-sheet-rename {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 12px 2px 4px;
	}

	.mob-sheet-rename-row {
		display: flex;
		justify-content: flex-end;
		gap: 8px;
	}

	.mob-sheet-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		padding: 0 16px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.mob-sheet-pill--primary {
		border-color: transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
</style>
