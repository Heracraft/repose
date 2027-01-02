<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';
	import { hostedDashboardUrl, workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import MachineStatusGlyph from './MachineStatusGlyph.svelte';
	import { deleteThreadDescription } from '$lib/workspace/confirmCopy';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		isTransitionalStateLabel,
		machineStateLabel as sharedMachineStateLabel,
		machineWakeWords
	} from '$lib/workspace/machineState';
	import {
		assignThreadToGroup,
		buildGroupsView,
		buildInboxShelves,
		createGroup,
		findGroupForThread,
		INBOX_IDLE_INITIAL_PAGE,
		loadSidebarOrgState,
		makeThreadKey,
		markThreadVisited,
		moveGroupByStep,
		orderedGroups,
		paginateThreads,
		renameGroup,
		resolveCollapsedAttention,
		resolveThreadDetailLine,
		resolveThreadStatus,
		setGroupCollapsed,
		SETTLED_INITIAL_PAGE,
		SETTLED_PAGE_STEP,
		sortThreadsForRail,
		syncInboxThreadMemory,
		threadKeyOf,
		toggleGroupPinned,
		ungroupGroup,
		type SidebarOrgState,
		type StatusContext,
		type CollapsedAttention,
		type ThreadGroup
	} from '$lib/workspace/sidebarOrg';
	import {
		inboxScope,
		resolveInboxScope,
		setInboxScope,
		startThreadInScope,
		threadsInScope,
		type InboxScope
	} from '$lib/workspace/inboxScope.svelte';
	import {
		inboxBulkSelect,
		settleThreadsInBulk,
		ThreadBulkSelect
	} from '$lib/workspace/bulkSelect.svelte';
	import {
		partitionSubthreads,
		railChildThreads,
		threadsWithoutSubagents,
		type SubthreadPartition
	} from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { deskTabs } from '$lib/workspace/deskTabs.svelte';
	import { lineRestatesTitle } from '$lib/workspace/tabLabel';
	import { goalProgress } from '$lib/workspace/goals';
	import { finishedGoalGroupIds, goalForGroup } from '$lib/workspace/sidebarOrg';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type {
		Machine,
		ThreadSummary
	} from '$lib/workspace/types';
	import ApprovalCard from '../canvas/ApprovalCard.svelte';
	import BulkActionBar from './BulkActionBar.svelte';
	import BulkSelectStrip from './BulkSelectStrip.svelte';
	import Icons from './Icons.svelte';
	import ThreadMarks from './ThreadMarks.svelte';

	let orgState = $state<SidebarOrgState>(loadSidebarOrgState());
	let creatingGroup = $state(false);
	let newGroupDraft = $state('');
	let startingSlug = $state<string | null>(null);
	let settledExpanded = $state(false);
	let settledLimit = $state(SETTLED_INITIAL_PAGE);
	let idleLimit = $state(INBOX_IDLE_INITIAL_PAGE);
	let stoppedExpanded = $state(false);
	let subthreadFoldRevealed = $state<Record<string, boolean>>({});
	let scrollEl = $state<HTMLElement | null>(null);
	let hasBottomOverflow = $state(false);

	// Mobile action sheet state for threads and custom groups
	let actionThreadKey = $state<string | null>(null);
	let actionGroupId = $state<string | null>(null);
	let sheetRenaming = $state(false);
	let sheetRenameDraft = $state('');
	let pendingDeleteThread = $state<ThreadSummary | null>(null);
	let busyDeleteThread = $state(false);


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

	// The inbox replaces the thread on a phone, so nothing is open while it shows. The
	// thread the reader just left counts as seen once, on arrival; whatever it does
	// after that is unread, like any other thread.
	let arrivalVisitRecorded = false;
	$effect(() => {
		const threads = workspaceStore.threads;
		const leftKey = arrivalVisitRecorded ? undefined : untrack(() => activeThreadKey);
		arrivalVisitRecorded = true;
		const nowMs = Date.now();
		const current = untrack(() => freshOrg());

		const next = syncInboxThreadMemory(
			current,
			threads,
			nowMs,
			leftKey,
			(t) => workspaceStore.isThreadCachedResting(t),
			untrack(() => childrenByParent)
		);
		if (next !== current) {
			const shouldSync =
				next.completedUnseenAt !== current.completedUnseenAt ||
				next.visitedAt !== current.visitedAt;
			commitOrg(next, shouldSync ? 'passive' : 'local_only');
		}
	});

	let statusCtx = $derived<StatusContext>({
		nowMs: workspaceStore.nowMs,
		wakingThreadKey,
		wakingTier: workspaceStore.wakingState?.tier,
		pendingApprovals: workspaceStore.allPendingApprovals,
		isThreadResting: (t) => workspaceStore.isThreadCachedResting(t),
		machineNowMs: (t) => usageAccounts.now(t.machine, workspaceStore.nowMs),
		isThreadStopped: (t) => {
			const state = workspaceStore.machines.find((m) => m.slug === t.machine)?.state;
			return state === 'stopped' || state === 'destroyed';
		},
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

	let orphanApprovals = $derived(workspaceStore.orphanApprovals);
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

	let rawThreadByKey = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local lookup map inside derived
		const map = new Map<string, ThreadSummary>();
		for (const t of workspaceStore.threads) map.set(threadKeyOf(t), t);
		return map;
	});
	let inboxThreads = $derived(threadsWithoutSubagents(workspaceStore.threads));
	let childrenByParent: Record<string, ThreadSummary[]> = $derived(
		railChildThreads(workspaceStore.threads, makeThreadKey, activeThreadKey)
	);

	function isMobLiveSubagent(sub: ThreadSummary): boolean {
		const kind = resolveThreadStatus(sub, statusCtx).kind;
		return kind === 'approval' || kind === 'input' || kind === 'failed' || kind === 'working';
	}

	function mobSubthreadPartitionFor(parentKey: string): SubthreadPartition {
		const subs = childrenByParent[parentKey] ?? [];
		return partitionSubthreads(subs, {
			isParentEngaged: false,
			isLive: isMobLiveSubagent,
			foldedRevealed: Boolean(subthreadFoldRevealed[parentKey]),
			allowChipCollapse: false
		});
	}

	function revealMobFoldedSubthreads(parentKey: string): void {
		subthreadFoldRevealed = { ...subthreadFoldRevealed, [parentKey]: true };
	}

	function idleSubagentsOf(parentKey: string): ThreadSummary[] {
		return (childrenByParent[parentKey] ?? []).filter(
			(sub) =>
				!sub.settled &&
				sub.bucket !== 'settled' &&
				sub.status !== 'working' &&
				sub.bucket !== 'active'
		);
	}

	async function handleSheetClearSubagents(parent: ThreadSummary): Promise<void> {
		closeActionSheet();
		const idle = idleSubagentsOf(threadKeyOf(parent)).filter(
			(sub) => !workspaceStore.isThreadCachedResting(sub)
		);
		if (idle.length === 0) return;
		await settleThreadsInBulk(idle.map((sub) => ({ machine: sub.machine, id: sub.id })));
	}

	function openParentFromSheet(sub: ThreadSummary): void {
		if (!sub.parent_thread_id) return;
		const parent = workspaceStore.threads.find(
			(t) => t.machine === sub.machine && t.id === sub.parent_thread_id
		);
		closeActionSheet();
		if (parent) {
			openThread(parent);
		} else {
			void workspaceStore.selectThread(sub.machine, sub.parent_thread_id);
			workspaceStore.mobileTab = 'chat';
		}
	}

	function threadsForMachine(slug: string): ThreadSummary[] {
		const raw = inboxThreads.filter(
			(t) => t.machine === slug && !t.settled && t.bucket !== 'settled'
		);
		return sortThreadsForRail(raw);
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
		inboxThreads.filter((t) => !t.settled && t.bucket !== 'settled')
	);
	let groupsView = $derived(
		buildGroupsView(orgState.groups, allOpenThreads, '', statusCtx)
	);
	let menuGroups = $derived(orderedGroups(orgState.groups));

	function canMoveGroup(groupId: string, delta: -1 | 1): boolean {
		const idx = menuGroups.findIndex((g) => g.id === groupId);
		if (idx < 0) return false;
		const targetIdx = idx + delta;
		if (targetIdx < 0 || targetIdx >= menuGroups.length) return false;
		return menuGroups[targetIdx].pinned === menuGroups[idx].pinned;
	}
	// One attention-first list, narrowed from the header's title menu.
	// A finished goal whose threads are all done has left the lists, as in the rail.
	let leftGroups = $derived(
		finishedGoalGroupIds(
			orgState.groups,
			workspaceStore.goals,
			allOpenThreads,
			(g) => workspaceStore.goalStateOf(g).kind === 'closed'
		)
	);
	let scope = $derived(
		resolveInboxScope(
			inboxScope.scope,
			orgState.groups,
			workspaceStore.machines.map((m) => m.slug),
			leftGroups
		)
	);
	// The inbox was on that group: it turns to All threads, and the title says so.
	$effect(() => {
		const saved = inboxScope.scope;
		if (saved.kind === 'group' && leftGroups.has(saved.id)) setInboxScope({ kind: 'all' });
	});

	let listThreads = $derived(threadsInScope(scope, inboxThreads, orgState.groups));
	// A group that holds a goal's lead carries the goal: one row above the list is the lead, and opens the goal.
	let scopedGoal = $derived(
		scope.kind === 'group'
			? goalForGroup(
					orgState.groups.find((g) => g.id === scope.id),
					workspaceStore.goals
				)
			: undefined
	);
	let scopedLeadKey = $derived(
		scopedGoal ? makeThreadKey(scopedGoal.machine, scopedGoal.lead_thread_id) : ''
	);
	let scopedGoalProgress = $derived(scopedGoal ? goalProgress(scopedGoal) : undefined);
	let scopedGoalState = $derived(scopedGoal ? workspaceStore.goalStateOf(scopedGoal) : undefined);
	// Compact active goals surfaced at the top of All threads and in the scope menu (UX-19).
	let activeMobileGoals = $derived.by(() => {
		const openKeys = new Set(allOpenThreads.map(threadKeyOf));
		return workspaceStore.goals
			.map((goal) => {
				const state = workspaceStore.goalStateOf(goal);
				const hasOpen = goal.thread_ids.some((id) => openKeys.has(makeThreadKey(goal.machine, id)));
				return {
					goal,
					leadKey: makeThreadKey(goal.machine, goal.lead_thread_id),
					name: workspaceStore.goalNameOf(goal),
					state,
					progress: goalProgress(goal),
					hasOpen
				};
			})
			.filter((item) => item.hasOpen || (!item.goal.finished_at && item.state.kind !== 'closed'));
	});
	let activeMobileGoalLeadKeys = $derived(new Set(activeMobileGoals.map((item) => item.leadKey)));
	let actionGroupGoal = $derived(
		actionGroupId
			? goalForGroup(
					orgState.groups.find((g) => g.id === actionGroupId),
					workspaceStore.goals
				)
			: undefined
	);
	let scopedMachine = $derived(scope.kind === 'machine' ? machineBySlug(scope.slug) : undefined);
	let inboxAttention = $derived(
		resolveCollapsedAttention(allOpenThreads, statusCtx, orphanApprovals.length)
	);
	// In its goal's scope (or All threads with the active Goals section above), the lead is shown as the goal row.
	let inboxShelves = $derived(
		buildInboxShelves(
			scopedLeadKey
				? listThreads.filter((t) => threadKeyOf(t) !== scopedLeadKey)
				: scope.kind === 'all' && activeMobileGoalLeadKeys.size > 0
					? listThreads.filter((t) => !activeMobileGoalLeadKeys.has(threadKeyOf(t)))
					: listThreads,
			statusCtx,
			childrenByParent
		)
	);
	// What waits on the reader leads the inbox: an approval, a question or a failure, on
	// the thread or on a subagent under it. Pinned threads join it while they wait.
	function needsPerson(thread: ThreadSummary): boolean {
		const kind = resolveThreadStatus(thread, statusCtx).kind;
		if (kind === 'approval' || kind === 'input' || kind === 'failed') return true;
		if (kind !== 'idle') return false;
		const children = childrenByParent[threadKeyOf(thread)];
		if (!children || children.length === 0) return false;
		const attn = resolveCollapsedAttention(children, statusCtx)?.kind;
		return attn === 'approval' || attn === 'input' || attn === 'failed';
	}
	// Open: the tabs you kept, in their order. On a phone the inbox is the tab bar, so a detail
	// view gains no row. A thread has one row: one that waits is in Needs you, and an open one
	// is in Open and in no shelf below it.
	let openTabs = $derived.by(() => {
		const inScope: Record<string, ThreadSummary> = {};
		for (const t of listThreads) inScope[threadKeyOf(t)] = t;
		const out: { thread: ThreadSummary }[] = [];
		for (const tab of deskTabs.kept) {
			const thread = inScope[makeThreadKey(tab.machine, tab.threadId)];
			if (!thread || thread.settled) continue;
			out.push({ thread });
		}
		return out;
	});
	let shelves = $derived.by(() => {
		const needs: ThreadSummary[] = [];
		const open: Record<string, true> = {};
		for (const entry of openTabs) open[threadKeyOf(entry.thread)] = true;
		const keep = (list: ThreadSummary[]): ThreadSummary[] =>
			list.filter((t) => {
				if (!needsPerson(t)) return !open[threadKeyOf(t)];
				needs.push(t);
				return false;
			});
		const unread = keep(inboxShelves.unread);
		const pinned = keep(inboxShelves.pinned);
		const below = (list: ThreadSummary[]) => list.filter((t) => !open[threadKeyOf(t)]);
		return {
			needs,
			pinned,
			working: below(inboxShelves.working),
			unread,
			idle: below(inboxShelves.idle),
			settled: inboxShelves.settled
		};
	});
	let openShelf = $derived.by(() => {
		const waiting: Record<string, true> = {};
		for (const t of shelves.needs) waiting[threadKeyOf(t)] = true;
		return openTabs.filter((entry) => !waiting[threadKeyOf(entry.thread)]);
	});
	let waitingGoals = $derived(activeMobileGoals.filter((item) => item.state.attention).length);
	let narrowed = $derived(scope.kind !== 'all');
	// An approval with no thread belongs to a machine, so no group can claim it. All
	// threads shows every card and a machine scope shows its own; any other scope keeps
	// the list to itself and shows one row that leads back to them.
	let cardApprovals = $derived(
		!narrowed
			? orphanApprovals
			: scope.kind === 'machine'
				? orphanApprovals.filter((a) => a.machine === scope.slug)
				: []
	);
	let approvalsElsewhere = $derived(orphanApprovals.length - cardApprovals.length);
	let idlePage = $derived(paginateThreads(shelves.idle, idleLimit));
	let settledPage = $derived(paginateThreads(inboxShelves.settled, settledLimit));
	// A machine name on a row is news only when threads live on more than one machine.
	let multiMachine = $derived(new Set(workspaceStore.threads.map((t) => t.machine)).size > 1);

	function machineStateLabel(m: Machine): string {
		return sharedMachineStateLabel(m, workspaceStore.wakingTierFor(m.slug));
	}

	// ---------- Select mode (DECISIONS I-2632) ----------

	// Every thread in the current scope whose machine runs; a daemon that is not
	// running cannot mark done or delete.
	let bulkSelectable = $derived(
		listThreads.filter((t) => !workspaceStore.isThreadCachedResting(t))
	);
	let bulkOrderedKeys = $derived.by<string[]>(() => {
		const allowed: Record<string, true> = {};
		for (const t of bulkSelectable) allowed[threadKeyOf(t)] = true;
		const rows = [
			...shelves.needs,
			...openShelf.map((entry) => entry.thread),
			...shelves.pinned,
			...shelves.working,
			...shelves.unread,
			...idlePage.visible,
			...(settledExpanded ? settledPage.visible : [])
		];
		return rows.map(threadKeyOf).filter((key) => allowed[key]);
	});

	const bulk = new ThreadBulkSelect({
		selectable: () => bulkSelectable,
		orderedKeys: () => bulkOrderedKeys,
		// The inbox replaces the thread on a phone, so no thread is open to protect.
		activeThreadKey: () => undefined,
		readOrg: () => freshOrg(),
		commitOrg: (next) => commitOrg(next),
		reveal: (_keys, kind) => {
			if (kind === 'done') {
				settledExpanded = true;
				settledLimit = Math.max(settledLimit, inboxShelves.settled.length);
			} else {
				idleLimit = Math.max(idleLimit, inboxShelves.idle.length);
			}
		},
		onEnter: () => {
			actionThreadKey = null;
			actionGroupId = null;
			sheetRenaming = false;
			closeScopeMenu();
		}
	});

	// The inbox header holds the Select and Cancel button.
	$effect(() => {
		inboxBulkSelect.current = bulk;
		return () => {
			bulk.exit();
			if (inboxBulkSelect.current === bulk) inboxBulkSelect.current = null;
		};
	});

	$effect(() => {
		bulk.prune();
	});

	// The phone's back gesture leaves Select mode.
	$effect(() => {
		if (!bulk.active) return;
		return transientOverlayRegistry.register(() => bulk.exit());
	});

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

	function openThreadSheet(e: Event, thread: ThreadSummary): void {
		e.stopPropagation();
		showThreadSheet(thread);
	}

	function showThreadSheet(thread: ThreadSummary): void {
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
		const goal = goalForGroup(group, workspaceStore.goals);
		sheetRenameDraft = goal ? workspaceStore.goalNameOf(goal) : group.name;
	}

	// A held row opens its actions; the tap that ends the hold must not also open the thread.
	const LONG_PRESS_MS = 460;
	const LONG_PRESS_SLOP_PX = 10;
	let longPressAt = 0;

	function consumeLongPress(): boolean {
		const fired = longPressAt !== 0 && Date.now() - longPressAt < 900;
		longPressAt = 0;
		return fired;
	}

	function rowActions(node: HTMLElement, getThread: () => ThreadSummary) {
		let timer: ReturnType<typeof setTimeout> | null = null;
		let startX = 0;
		let startY = 0;

		const clear = (): void => {
			if (timer) clearTimeout(timer);
			timer = null;
		};
		const open = (): void => {
			if (bulk.active) return;
			showThreadSheet(getThread());
		};
		const onDown = (e: PointerEvent): void => {
			clear();
			if (bulk.active || (e.pointerType === 'mouse' && e.button !== 0)) return;
			startX = e.clientX;
			startY = e.clientY;
			timer = setTimeout(() => {
				timer = null;
				longPressAt = Date.now();
				open();
			}, LONG_PRESS_MS);
		};
		const onMove = (e: PointerEvent): void => {
			if (!timer) return;
			if (
				Math.abs(e.clientX - startX) > LONG_PRESS_SLOP_PX ||
				Math.abs(e.clientY - startY) > LONG_PRESS_SLOP_PX
			) {
				clear();
			}
		};
		const onContext = (e: MouseEvent): void => {
			if (bulk.active) return;
			e.preventDefault();
			clear();
			// A touch browser sends this at the end of a hold; a keyboard sends it alone.
			if ((e as PointerEvent).pointerType === 'touch') longPressAt = Date.now();
			open();
		};

		node.addEventListener('pointerdown', onDown);
		node.addEventListener('pointermove', onMove);
		node.addEventListener('pointerup', clear);
		node.addEventListener('pointercancel', clear);
		node.addEventListener('pointerleave', clear);
		node.addEventListener('contextmenu', onContext);
		return {
			destroy(): void {
				clear();
				node.removeEventListener('pointerdown', onDown);
				node.removeEventListener('pointermove', onMove);
				node.removeEventListener('pointerup', clear);
				node.removeEventListener('pointercancel', clear);
				node.removeEventListener('pointerleave', clear);
				node.removeEventListener('contextmenu', onContext);
			}
		};
	}

	function closeActionSheet(): void {
		// A group's actions open from the picker, so closing them returns there: the
		// reader sees the renamed, moved or removed group without opening it again.
		if (actionGroupId) inboxScope.menuOpen = true;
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

	function sameScope(a: InboxScope, b: InboxScope): boolean {
		if (a.kind !== b.kind) return false;
		if (a.kind === 'group' && b.kind === 'group') return a.id === b.id;
		if (a.kind === 'machine' && b.kind === 'machine') return a.slug === b.slug;
		return true;
	}

	function closeScopeMenu(): void {
		inboxScope.menuOpen = false;
		creatingGroup = false;
		newGroupDraft = '';
	}

	// The picker is the inbox's one menu: what it lists, then what the app does.
	let themeLabel = $derived(
		theme.choice === 'light' ? 'Light' : theme.choice === 'dark' ? 'Dark' : 'System'
	);
	let canStartGoal = $derived(
		workspaceStore.goalsSupported ||
			workspaceStore.goalsSupportedOn(workspaceStore.activeMachineSlug)
	);
	let hostedWeb = $derived(workspaceMode.isHosted && workspaceHost.kind !== 'desktop');

	function cycleTheme(): void {
		const order: readonly ThemeChoice[] = ['system', 'light', 'dark'];
		setTheme(order[(order.indexOf(theme.choice) + 1) % order.length]);
	}

	function pickScope(target: InboxScope): void {
		setInboxScope(target);
		closeScopeMenu();
		idleLimit = INBOX_IDLE_INITIAL_PAGE;
		settledExpanded = false;
		scrollEl?.scrollTo({ top: 0 });
	}

	// The phone's back gesture closes the menu, and leaving the inbox never leaves it open.
	$effect(() => {
		if (!inboxScope.menuOpen) return;
		return transientOverlayRegistry.register(closeScopeMenu);
	});
	$effect(() => () => {
		inboxScope.menuOpen = false;
	});

	function handleWindowKey(e: KeyboardEvent): void {
		if (
			e.key === 'Escape' &&
			bulk.active &&
			!inboxScope.menuOpen &&
			!actionThreadKey &&
			!actionGroupId &&
			!pendingDeleteThread
		) {
			if (bulk.handleEscape()) e.preventDefault();
			return;
		}
		if (e.key === 'Escape' && inboxScope.menuOpen && !actionThreadKey && !actionGroupId) {
			e.preventDefault();
			closeScopeMenu();
			return;
		}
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
		if (!trimmed) return;
		const goal = goalForGroup(group, workspaceStore.goals);
		if (goal) {
			if (trimmed === workspaceStore.goalNameOf(goal) && trimmed === group.name) {
				closeActionSheet();
				return;
			}
			void workspaceStore
				.renameGoal(goal.lead_thread_id, trimmed, { machine: goal.machine })
				.catch((err) => toast.error(formatWorkspaceError(err, 'The goal was not renamed. Try again.')));
			closeActionSheet();
			return;
		}
		if (trimmed === group.name) return;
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

	function handleSheetToggleSubscribed(thread: ThreadSummary): void {
		closeActionSheet();
		void workspaceStore.toggleThreadSubscribed(thread);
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
		toast(`Added to ${res.group.name}`);
	}

	async function handleSheetSettleGroup(group: ThreadGroup): Promise<void> {
		closeActionSheet();
		const members = allOpenThreads.filter(
			(t) => group.threadKeys.includes(threadKeyOf(t)) && !workspaceStore.isThreadCachedResting(t)
		);
		await settleThreadsInBulk(members.map((t) => ({ machine: t.machine, id: t.id })));
	}

	function autofocusInput(node: HTMLInputElement): void {
		requestAnimationFrame(() => {
			node.focus();
			node.select();
		});
	}

	$effect(() => {
		const el = scrollEl;
		const _scope = scope;
		const _len = workspaceStore.threads.length + workspaceStore.machines.length;
		const _stopped = stoppedExpanded;
		const _done = settledExpanded;
		void _scope;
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

	function handleRowClick(e: MouseEvent, thread: ThreadSummary): void {
		if (consumeLongPress()) return;
		if (bulk.active) {
			bulk.handleRowClick(e, threadKeyOf(thread), !workspaceStore.isThreadCachedResting(thread));
			return;
		}
		openThread(thread);
	}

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
		startThreadInScope();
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
</script>

<svelte:window onkeydown={handleWindowKey} />

{#snippet machineGlyph(m?: Machine)}
	{#if m}
		<MachineStatusGlyph machine={m} snowflakeSize={11} class="mob-m-glyph" />
	{/if}
{/snippet}

{#snippet threadStatusGlyph(
	thread: ThreadSummary,
	hidePromotedWork = false,
	collapsedSubAttn: CollapsedAttention | null = null
)}
	{@const st = resolveThreadStatus(thread, statusCtx)}
	{#if st.held}
		{#if st.held.needsPerson}
			<span class="mob-trig-icon" aria-hidden="true"><Icons name="pause" size={13} /></span>
		{/if}
	{:else if st.kind === 'approval'}
		<span class="ws-status-dot ws-status-dot--approval" aria-hidden="true"></span>
	{:else if st.kind === 'input'}
		<span class="ws-status-dot ws-status-dot--input" aria-hidden="true"></span>
	{:else if st.kind === 'failed'}
		<span class="ws-status-dot ws-status-dot--failed" aria-hidden="true"></span>
	{:else if st.kind === 'working'}
		{#if !hidePromotedWork}
			<WorkMark thread />
		{/if}
	{:else if st.kind === 'unread_done'}
		<span class="ws-status-check" aria-hidden="true"><Icons name="check" size={12} /></span>
	{:else if collapsedSubAttn}
		{#if collapsedSubAttn.kind === 'working'}
			<WorkMark thread />
		{:else if collapsedSubAttn.kind === 'unread_done'}
			<span class="ws-status-check" aria-hidden="true"><Icons name="check" size={12} /></span>
		{:else}
			<span class="ws-status-dot ws-status-dot--{collapsedSubAttn.kind}" aria-hidden="true"></span>
		{/if}
	{:else if thread.is_subagent}
		<span class="mob-trig-icon" aria-hidden="true"><Icons name="fork" size={12} /></span>
	{:else if thread.trigger_origin}
		<span class="mob-trig-icon" aria-hidden="true">
			<Icons name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'} size={13} />
		</span>
	{/if}
{/snippet}

{#snippet mobSubagentRow(sub: ThreadSummary, isLast = false)}
	{@const status = resolveThreadStatus(sub, statusCtx)}
	{@const detail = resolveThreadDetailLine(sub, status)}
	<div
		class="mob-sub-item"
		class:is-last={isLast}
		class:mob-sub-item--done={sub.settled}
		data-testid="mob-subagent-row"
	>
		<div class="mob-sub-row-wrap">
			<button
				type="button"
				class="mob-sub-row ws-interactive"
				class:is-recede-muted={status.recede === 'muted'}
				use:rowActions={() => sub}
				onclick={() => {
					if (!consumeLongPress()) openThread(sub);
				}}
			>
				<span class="mob-row-main">
					<span class="mob-sub-status-slot" aria-hidden="true">
						{#if status.kind === 'approval'}
							<span class="ws-status-dot ws-status-dot--approval"></span>
						{:else if status.kind === 'input'}
							<span class="ws-status-dot ws-status-dot--input"></span>
						{:else if status.kind === 'failed'}
							<span class="ws-status-dot ws-status-dot--failed"></span>
						{:else if status.kind === 'working'}
							<WorkMark thread size={12} />
						{:else if status.kind === 'unread_done'}
							<span class="ws-status-check"><Icons name="check" size={11} /></span>
						{:else if (sub.turn_count ?? 0) > 0}
							<span class="mob-sub-done-mark"><Icons name="check" size={11} /></span>
						{:else}
							<span class="mob-sub-fork-mark"><Icons name="fork" size={11} /></span>
						{/if}
					</span>
					<span class="mob-sub-title">{sub.title || 'Untitled subagent'}</span>
					{#if status.kind !== 'idle'}
						<span class="mob-vh">{status.label}</span>
					{/if}
					<span class="mob-row-trail">
						{#if sub.subagent_role}
							<span class="mob-sub-role">{sub.subagent_role}</span>
						{/if}
						{#if status.kind === 'working' && status.elapsedLabel}
							<span class="mob-card-elapsed ws-tabular">{status.elapsedLabel}</span>
						{:else}
							<span class="mob-card-age ws-tabular">{status.relativeLabel}</span>
						{/if}
					</span>
				</span>
				{#if detail}
					<span class="mob-sub-detail">{detail}</span>
				{/if}
			</button>
			<button
				type="button"
				class="mob-row-more ws-interactive"
				aria-haspopup="menu"
				aria-label={`Subagent actions for ${sub.title || 'Untitled subagent'}`}
				onclick={(e) => openThreadSheet(e, sub)}
			>
				<Icons name="more" size={14} />
			</button>
		</div>
	</div>
{/snippet}

{#snippet mobThreadRow(
	thread: ThreadSummary,
	opts: {
		indent?: boolean;
		showMachine?: boolean;
		underPinnedHeader?: boolean;
		/** In Open: the thread's one line on where it stands, when no status line has the place. */
		standing?: boolean;
	}
)}
	{@const key = threadKeyOf(thread)}
	{@const status = resolveThreadStatus(thread, statusCtx)}
	{@const detail = resolveThreadDetailLine(thread, status)}
	{@const m = machineBySlug(thread.machine)}
	{@const machineTag = Boolean(opts.showMachine) && multiMachine && !scopedMachine}
	{@const showPin = thread.pinned && status.kind !== 'working' && !opts.underPinnedHeader}
	{@const branch =
		thread.branch && thread.branch !== 'main' && thread.branch !== 'master' ? thread.branch : ''}
	{@const selecting = bulk.active}
	{@const resting = selecting && workspaceStore.isThreadCachedResting(thread)}
	{@const bulkSelected = selecting && bulk.isSelected(key)}
	{@const bulkReason = selecting && !resting ? bulk.reasonFor(key) : undefined}
	{@const subs = selecting ? [] : (childrenByParent[key] ?? [])}
	{@const subPartition = subs.length > 0 ? mobSubthreadPartitionFor(key) : null}
	{@const subShowTray = Boolean(subPartition?.showTray)}
	{@const rawThread = rawThreadByKey.get(key)}
	{@const promotedBySubagent =
		subShowTray && rawThread?.status !== 'working' && thread.status === 'working'}
	{@const displayDetail = promotedBySubagent ? '' : detail}
	{@const standing =
		opts.standing &&
		!displayDetail &&
		thread.status !== 'working' &&
		!lineRestatesTitle(thread.handoff?.line ?? '', thread.title ?? '')
			? (thread.handoff?.line ?? '')
			: ''}
	<div class="mob-thread-group">
		<div
			class="mob-row-wrap"
			class:mob-row-wrap--done={thread.settled}
			class:mob-row-wrap--has-subs={subShowTray}
			class:is-selecting={selecting}
			class:is-bulk-selected={bulkSelected}
			class:is-unselectable={resting}
		>
			<button
				type="button"
				class="mob-row ws-interactive"
				class:mob-row--indent={opts.indent}
				class:is-recede-muted={status.recede === 'muted'}
				aria-pressed={selecting && !resting ? bulkSelected : undefined}
				aria-disabled={resting ? true : undefined}
				title={resting ? `${machineWakeWords(machineBySlug(thread.machine)).verb} the machine to manage its threads` : undefined}
				use:rowActions={() => thread}
				onclick={(e) => handleRowClick(e, thread)}
			>
				<span class="mob-row-main">
					<span class="mob-status-slot" aria-hidden="true">
						{@render threadStatusGlyph(thread, promotedBySubagent)}
					</span>
					<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
					{#if status.kind !== 'idle'}
						<span class="mob-vh">{status.label}</span>
					{/if}
					<span class="mob-row-trail">
						{#if showPin || thread.subscribed}
							<span class="mob-pin-mark">
								<ThreadMarks pinned={showPin} subscribed={thread.subscribed} size={11} />
							</span>
						{/if}
						{#if status.compacting}
							<!-- The line under the title says it; the thread keeps the clock. -->
						{:else if status.kind === 'working' && status.elapsedLabel && !promotedBySubagent}
							<span class="mob-card-elapsed ws-tabular">{status.elapsedLabel}</span>
						{:else}
							<span class="mob-card-age ws-tabular">{status.relativeLabel}</span>
						{/if}
					</span>
				</span>
				{#if bulkReason}
					<span class="mob-row-sub">
						<span class="ws-bulk-reason" data-testid="ws-bulk-reason">{bulkReason}</span>
					</span>
				{:else if machineTag || branch || displayDetail || standing}
					<!-- Status first: it is the part that changes, so the branch is the part that clips. -->
					<span class="mob-row-sub">
						{#if displayDetail}
							<span class="mob-row-detail">{displayDetail}</span>
						{:else if standing}
							<span class="mob-row-detail" data-testid="mob-open-line">
								{thread.outcome === 'failed' ? 'Last command failed · ' : ''}{standing}
							</span>
						{/if}
						{#if machineTag}
							<span class="mob-machine-tag">
								{@render machineGlyph(m)}
								<span>{thread.machine}</span>
							</span>
						{/if}
						{#if branch}
							<span class="mob-branch ws-mono">{branch}</span>
						{/if}
					</span>
				{/if}
			</button>
			<button
				type="button"
				class="mob-row-more ws-interactive"
				class:mob-row-more--off={selecting}
				aria-haspopup="menu"
				aria-label={`Thread actions for ${thread.title || 'Untitled thread'}`}
				aria-hidden={selecting ? true : undefined}
				disabled={selecting}
				onclick={(e) => openThreadSheet(e, thread)}
			>
				<Icons name="more" size={15} />
			</button>
		</div>
		{#if subPartition && subPartition.showTray}
			<div class="mob-subthreads" role="group" aria-label="Subagents" data-testid="mob-subagents">
				{#each subPartition.visible as sub, idx (threadKeyOf(sub))}
					{@render mobSubagentRow(sub, idx === subPartition.visible.length - 1)}
				{/each}
				{#if subPartition.folded.length > 0 && subPartition.foldLabel}
					<button
						type="button"
						class="mob-sub-fold ws-interactive"
						data-testid="mob-sub-fold"
						aria-expanded="false"
						onclick={(e) => {
							e.stopPropagation();
							revealMobFoldedSubthreads(key);
						}}
					>
						<span class="mob-sub-fold-chev" aria-hidden="true">
							<Icons name="chevron-right" size={11} />
						</span>
						<span class="ws-tabular">{subPartition.foldLabel}</span>
					</button>
				{/if}
			</div>
		{/if}
	</div>
{/snippet}

{#snippet stoppedMachineRow(m: Machine, onpick: () => void)}
	<div
		class="mob-row mob-row--machine ws-interactive"
		role="button"
		tabindex="0"
		onclick={onpick}
		onkeydown={(e) => {
			if (e.key === 'Enter' || e.key === ' ') {
				e.preventDefault();
				onpick();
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
{/snippet}

{#snippet attentionGlyph(attention: CollapsedAttention)}
	<span class="mob-scope-attn" role="img" aria-label={attention.label}>
		{#if attention.kind === 'working'}
			<WorkMark thread />
		{:else if attention.kind === 'unread_done'}
			<span class="ws-status-check"><Icons name="check" size={12} /></span>
		{:else}
			<span class="ws-status-dot ws-status-dot--{attention.kind}"></span>
		{/if}
	</span>
{/snippet}

{#snippet scopeRow(
	target: InboxScope,
	label: string,
	count: number,
	attention: CollapsedAttention | null,
	opts: { machine?: Machine; hasActions?: boolean; bare?: boolean }
)}
	{@const current = sameScope(scope, target)}
	{@const stateLabel = opts.machine && !opts.bare ? machineStateLabel(opts.machine) : ''}
	<button
		type="button"
		class="mob-scope-item ws-interactive"
		class:mob-scope-item--solo={!opts.hasActions}
		class:is-current={current}
		aria-current={current ? 'true' : undefined}
		onclick={() => pickScope(target)}
	>
		<!-- Same slot as a thread row's status mark: a resting machine's glyph, else the most urgent mark inside. -->
		<span class="mob-scope-slot">
			{#if opts.machine && (isFrozen(opts.machine) || isPaused(opts.machine) || opts.machine.state !== 'running')}
				{@render machineGlyph(opts.machine)}
			{:else if attention}
				{@render attentionGlyph(attention)}
			{/if}
		</span>
		<span class="mob-scope-name">{label}</span>
		{#if stateLabel}
			<span
				class="mob-scope-state"
				class:is-err={opts.machine?.state === 'error'}
				class:ws-text-shimmer={isTransitionalStateLabel(stateLabel)}
			>
				{stateLabel}
			</span>
		{/if}
		{#if !opts.bare}
			<span class="mob-sec-count ws-tabular">{count}</span>
		{/if}
	</button>
{/snippet}

{#snippet threadShelf(label: string, threads: ThreadSummary[], total: number)}
	<section class="mob-section" aria-label={label}>
		<div class="mob-sec-head mob-sec-head--flush">
			<span class="mob-sec-label">{label}</span>
			<span class="mob-sec-count ws-tabular">{total}</span>
		</div>
		<div class="mob-list">
			{#each threads as thread (threadKeyOf(thread))}
				{@render mobThreadRow(thread, { showMachine: true, underPinnedHeader: label === 'Pinned' })}
			{/each}
		</div>
	</section>
{/snippet}

<div class="mob-inbox-wrap" class:has-bottom-overflow={hasBottomOverflow}>
	{#if bulk.active}
		<BulkSelectStrip {bulk} variant="inbox" showCancel={false} />
	{/if}
	<section
		class="mob-inbox ws-scroll"
		aria-label="Inbox"
		bind:this={scrollEl}
		onscroll={syncOverflow}
	>
		<div class="mob-inbox-body" class:has-bulk-bar={bulk.active && bulk.count > 0}>
			{#if scopedGoal}
				<button
					type="button"
					class="mob-goal-row ws-interactive"
					data-testid="mob-goal-row"
					aria-label={`Open goal ${workspaceStore.goalNameOf(scopedGoal)}`}
					onclick={() =>
						workspaceStore.openGoal(scopedGoal.lead_thread_id, { machine: scopedGoal.machine })}
				>
					<span class="mob-goal-glyph" aria-hidden="true"><Icons name="flag" size={14} /></span>
					<span class="mob-goal-main">
						<span class="mob-goal-state" data-attention={scopedGoalState?.attention ? 'true' : undefined}
							>{scopedGoalState?.label}</span
						>
						{#if scopedGoal.now}
							<span class="mob-goal-now">{scopedGoal.now}</span>
						{/if}
					</span>
					{#if scopedGoalProgress?.label}
						<span class="mob-goal-meta ws-tabular" data-testid="mob-goal-progress">
							<span aria-hidden="true">{scopedGoalProgress.label}</span>
							<span class="mob-vh">{scopedGoalProgress.spoken}</span>
						</span>
					{/if}
					<span class="mob-m-chev" aria-hidden="true"><Icons name="chevron-right" size={12} /></span>
				</button>
			{/if}
			{#if shelves.needs.length + cardApprovals.length > 0}
				<section class="mob-section" aria-label="Needs you" data-testid="mob-needs-you">
					<div class="mob-sec-head mob-sec-head--flush">
						<span class="mob-sec-label">Needs you</span>
						<span class="mob-sec-count ws-tabular">{shelves.needs.length + cardApprovals.length}</span>
					</div>
					{#if cardApprovals.length > 0}
						<div class="mob-cards mob-cards--inset">
							{#each cardApprovals as apr (apr.id)}
								<ApprovalCard approval={apr} showShortcuts={false} showMachine />
							{/each}
						</div>
					{/if}
					{#if shelves.needs.length > 0}
						<div class="mob-list">
							{#each shelves.needs as thread (threadKeyOf(thread))}
								{@render mobThreadRow(thread, { showMachine: true })}
							{/each}
						</div>
					{/if}
				</section>
			{/if}
			{#if openShelf.length > 0}
				<section class="mob-section" aria-label="Kept open" data-testid="mob-open">
					<div class="mob-sec-head mob-sec-head--flush">
						<span class="mob-sec-label">Kept open</span>
						<span class="mob-sec-count ws-tabular">{openShelf.length}</span>
					</div>
					<div class="mob-list">
						{#each openShelf as entry (threadKeyOf(entry.thread))}
							{@render mobThreadRow(entry.thread, {
								showMachine: true,
								standing: true
							})}
						{/each}
					</div>
				</section>
			{/if}
			{#if approvalsElsewhere > 0}
				<button
					type="button"
					class="mob-elsewhere ws-interactive"
					onclick={() => pickScope({ kind: 'all' })}
				>
					<span class="ws-status-dot ws-status-dot--approval" aria-hidden="true"></span>
					<span class="mob-elsewhere-label">{approvalsElsewhere} waiting in All threads</span>
					<span class="mob-m-chev" aria-hidden="true"><Icons name="chevron-right" size={12} /></span>
				</button>
			{/if}
			{#if !scopedGoal && scope.kind === 'all' && activeMobileGoals.length > 0}
				<!-- Every goal behind one row: how many there are, and how many wait on the reader. -->
				<button
					type="button"
					class="mob-goals-row ws-interactive"
					data-testid="mob-goals-row"
					onclick={() => workspaceStore.openGoalList()}
				>
					<span class="mob-status-slot mob-goals-glyph" aria-hidden="true">
						<Icons name="flag" size={13} />
					</span>
					<span class="mob-goals-line">
						<span class="mob-goals-label">Goals</span>
						<span class="mob-goals-count ws-tabular">{activeMobileGoals.length}</span>
						{#if waitingGoals > 0}
							<span class="mob-goals-wait ws-tabular">{waitingGoals} waiting</span>
						{/if}
					</span>
					<span class="mob-m-chev" aria-hidden="true"><Icons name="chevron-right" size={12} /></span>
				</button>
			{/if}

			{#if scopedMachine && isStopped(scopedMachine)}
					<div class="mob-list">
						{@render stoppedMachineRow(scopedMachine, () => openMachine(scopedMachine.slug))}
					</div>
				{/if}
				{#if shelves.pinned.length > 0}
					{@render threadShelf('Pinned', shelves.pinned, shelves.pinned.length)}
				{/if}
				{#if shelves.working.length > 0}
					{@render threadShelf('Working', shelves.working, shelves.working.length)}
				{/if}
				{#if shelves.unread.length > 0}
					{@render threadShelf('Unread', shelves.unread, shelves.unread.length)}
				{/if}
				{#if shelves.idle.length > 0}
					{@render threadShelf('Idle', idlePage.visible, shelves.idle.length)}
					{#if idlePage.remaining > 0}
						<button
							type="button"
							class="mob-more ws-interactive"
							onclick={() => {
								idleLimit += SETTLED_PAGE_STEP;
							}}
						>
							Show {idlePage.nextIncrement} more
						</button>
					{/if}
				{/if}

				{#if shelves.needs.length + shelves.pinned.length + shelves.working.length + shelves.unread.length + shelves.idle.length === 0 && cardApprovals.length === 0 && !scopedGoal && !(scope.kind === 'all' && activeMobileGoals.length > 0)}
					<div class="mob-empty">
						<p>{narrowed ? 'No open threads.' : 'Nothing waiting on you.'}</p>
						<button type="button" class="mob-new-btn ws-interactive" onclick={startNewTask}>
							<Icons name="plus" size={15} />
							<span>New thread</span>
						</button>
					</div>
				{/if}

			{#if inboxShelves.settled.length > 0}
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
						<span class="mob-sec-count ws-tabular">{inboxShelves.settled.length}</span>
					</button>
					{#if settledExpanded}
						<div class="mob-list">
							{#each settledPage.visible as thread (threadKeyOf(thread))}
								{@render mobThreadRow(thread, { showMachine: true })}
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
					{/if}
				</section>
			{/if}

		</div>
	</section>

	{#if inboxScope.menuOpen && !actionThread && !actionGroup}
		<button
			type="button"
			class="mob-sheet-scrim"
			aria-label="Close list picker"
			onclick={closeScopeMenu}
		></button>
		<div
			class="mob-action-sheet"
			role="dialog"
			aria-modal="true"
			aria-label="Choose what the inbox lists"
		>
			<div class="ws-sheet-handle"></div>
			<div class="mob-sheet-list">
				{@render scopeRow({ kind: 'all' }, 'All threads', allOpenThreads.length, inboxAttention, {})}
				{#if workspaceStore.goalsSupported || workspaceStore.goals.length > 0}
					<button
						type="button"
						class="mob-scope-item mob-scope-item--solo ws-interactive"
						data-testid="mob-scope-goals"
						onclick={() => {
							closeScopeMenu();
							workspaceStore.openGoalList();
						}}
					>
						<span class="mob-scope-slot" aria-hidden="true">
							<Icons name="flag" size={14} />
						</span>
						<span class="mob-scope-name">Goals</span>
						{#if activeMobileGoals.length > 0}
							<span class="mob-sec-count ws-tabular">{activeMobileGoals.length}</span>
						{/if}
					</button>
				{/if}

				<div class="mob-scope-sec">
					<span>Groups</span>
					<button
						type="button"
						class="mob-machine-add ws-interactive"
						aria-label="New group"
						onclick={() => {
							creatingGroup = true;
							newGroupDraft = '';
						}}
					>
						<Icons name="plus" size={15} />
					</button>
				</div>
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
									e.stopPropagation();
									creatingGroup = false;
									newGroupDraft = '';
								}
							}}
							onblur={commitCreateGroup}
						/>
					</form>
				{/if}
				{#each groupsView.sections.filter((s) => !leftGroups.has(s.group.id)) as sec (sec.group.id)}
					{@const secGoal = goalForGroup(sec.group, workspaceStore.goals)}
					{@const secName = secGoal ? workspaceStore.goalNameOf(secGoal) : sec.group.name}
					<div
						class="mob-scope-line"
						class:is-current={sameScope(scope, { kind: 'group', id: sec.group.id })}
					>
						{@render scopeRow(
							{ kind: 'group', id: sec.group.id },
							secName,
							sec.threads.length,
							sec.attention,
							{ hasActions: true }
						)}
						<button
							type="button"
							class="mob-machine-add ws-interactive"
							aria-label={`Group actions for ${secName}`}
							onclick={(e) => {
								closeScopeMenu();
								openGroupSheet(e, sec.group);
							}}
						>
							<Icons name="more" size={15} />
						</button>
					</div>
				{/each}
				{#if groupsView.sections.length > 0 && groupsView.ungrouped.length > 0}
					{@render scopeRow(
						{ kind: 'ungrouped' },
						'Ungrouped',
						groupsView.ungrouped.length,
						resolveCollapsedAttention(groupsView.ungrouped, statusCtx),
						{}
					)}
				{/if}
				<div class="mob-scope-sec">
					<span>Machines</span>
					<button
						type="button"
						class="mob-machine-add ws-interactive"
						aria-label="New machine"
						onclick={() => {
							closeScopeMenu();
							openNewMachine();
						}}
					>
						<Icons name="plus" size={15} />
					</button>
				</div>
				{#each activeMachines as m (m.slug)}
					{@const mThreads = threadsForMachine(m.slug)}
					{@render scopeRow(
						{ kind: 'machine', slug: m.slug },
						m.slug,
						mThreads.length,
						resolveCollapsedAttention(mThreads, statusCtx),
						{ machine: m }
					)}
				{/each}
				{#if stoppedMachines.length > 0}
					<button
						type="button"
						class="mob-scope-item mob-scope-item--solo mob-scope-item--quiet ws-interactive"
						aria-expanded={stoppedExpanded}
						onclick={() => {
							stoppedExpanded = !stoppedExpanded;
						}}
					>
						<span class="mob-scope-slot" aria-hidden="true">
							<Icons name={stoppedExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
						</span>
						<span class="mob-scope-name">Stopped</span>
						<span class="mob-sec-count ws-tabular">{stoppedMachines.length}</span>
					</button>
					{#if stoppedExpanded}
						{#each stoppedMachines as m (m.slug)}
							<div
								class="mob-scope-line"
								class:is-current={sameScope(scope, { kind: 'machine', slug: m.slug })}
							>
								{@render scopeRow({ kind: 'machine', slug: m.slug }, m.slug, 0, null, {
									machine: m,
									hasActions: true,
									bare: true
								})}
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
					{/if}
				{/if}

				<div class="mob-sheet-div" role="separator"></div>
				{#if workspaceStore.threads.length > 0}
					<button
						type="button"
						class="mob-scope-item mob-scope-item--solo ws-interactive"
						data-testid="mob-menu-select"
						onclick={() => {
							closeScopeMenu();
							inboxBulkSelect.current?.enter();
						}}
					>
						<span class="mob-scope-slot" aria-hidden="true"><Icons name="check" size={14} /></span>
						<span class="mob-scope-name">Select threads</span>
					</button>
				{/if}
				{#if canStartGoal}
					<button
						type="button"
						class="mob-scope-item mob-scope-item--solo ws-interactive"
						data-testid="mob-new-goal"
						onclick={() => {
							closeScopeMenu();
							workspaceStore.openStartGoalDialog();
						}}
					>
						<span class="mob-scope-slot" aria-hidden="true"><Icons name="flag" size={14} /></span>
						<span class="mob-scope-name">New goal</span>
					</button>
				{/if}
				<button
					type="button"
					class="mob-scope-item mob-scope-item--solo ws-interactive"
					onclick={() => {
						closeScopeMenu();
						void workspaceStore.refreshAll(true);
					}}
				>
					<span class="mob-scope-slot" aria-hidden="true"><Icons name="refresh" size={14} /></span>
					<span class="mob-scope-name">Refresh</span>
				</button>

				<div class="mob-sheet-div" role="separator"></div>
				<button
					type="button"
					class="mob-scope-item mob-scope-item--solo ws-interactive"
					data-testid="mob-menu-theme"
					onclick={cycleTheme}
				>
					<span class="mob-scope-slot" aria-hidden="true">
						<Icons
							name={theme.choice === 'light' ? 'sun' : theme.choice === 'dark' ? 'moon' : 'monitor'}
							size={14}
						/>
					</span>
					<span class="mob-scope-name">Theme: {themeLabel}</span>
				</button>
				{#if hostedWeb}
					<a
						href={resolve('/download')}
						class="mob-scope-item mob-scope-item--solo ws-interactive"
						onclick={closeScopeMenu}
					>
						<span class="mob-scope-slot" aria-hidden="true"><Icons name="download" size={14} /></span>
						<span class="mob-scope-name">Desktop app</span>
					</a>
					<a
						href={resolve('/projects')}
						class="mob-scope-item mob-scope-item--solo ws-interactive"
						data-testid="mob-menu-account"
						onclick={closeScopeMenu}
					>
						<span class="mob-scope-slot" aria-hidden="true"><Icons name="grid" size={14} /></span>
						<span class="mob-scope-name">Projects</span>
						<span class="mob-beta">Beta</span>
					</a>
				{:else}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
					<a
						href={hostedDashboardUrl('/projects')}
						target="_blank"
						rel="noopener noreferrer"
						class="mob-scope-item mob-scope-item--solo ws-interactive"
						data-testid="mob-menu-account"
						onclick={(e) => {
							e.preventDefault();
							closeScopeMenu();
							void workspaceHost.openExternal(hostedDashboardUrl('/projects'));
						}}
					>
						<span class="mob-scope-slot" aria-hidden="true"><Icons name="external" size={14} /></span>
						<span class="mob-scope-name">Account &amp; Billing</span>
						<span class="mob-beta">Beta</span>
					</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
			</div>
		</div>
	{/if}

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
				{@const isSubagentSheet = Boolean(actionThread.is_subagent && actionThread.parent_thread_id)}
				{@const sheetParentTitle = isSubagentSheet
					? workspaceStore.threads.find(
							(p) => p.machine === actionThread.machine && p.id === actionThread.parent_thread_id
						)?.title || 'Parent thread'
					: ''}
				{@const sheetIdleSubCount = isSubagentSheet ? 0 : idleSubagentsOf(tKey).length}
				{@const currentGroup = findGroupForThread(orgState.groups, tKey)}
				<div class="mob-sheet-head">
					<span class="mob-sheet-title">{actionThread.title || 'Untitled thread'}</span>
					<span class="mob-sheet-sub ws-mono">
						{isSubagentSheet
							? `Subagent of ${sheetParentTitle}`
							: actionThread.machine}
					</span>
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
							<span>{machineWakeWords(machineBySlug(actionThread.machine)).verb} &amp; open</span>
						</button>
						{#if isSubagentSheet && actionThread.parent_thread_id}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => openParentFromSheet(actionThread)}
							>
								<Icons name="arrow-left" size={15} />
								<span>Open parent thread</span>
							</button>
						{/if}

						{#if !isSubagentSheet}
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
						{/if}
					</div>
				{:else}
					<div class="mob-sheet-list">
						{#if isSubagentSheet && actionThread.parent_thread_id}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => openParentFromSheet(actionThread)}
							>
								<Icons name="arrow-left" size={15} />
								<span>Open parent thread</span>
							</button>
						{/if}
						{#if !isSubagentSheet}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => handleSheetTogglePin(actionThread)}
							>
								<Icons name="pin" size={15} />
								<span>{actionThread.pinned ? 'Unpin' : 'Pin'}</span>
							</button>
						{/if}
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => handleSheetToggleSubscribed(actionThread)}
						>
							<Icons name="bell" size={15} />
							<span>{actionThread.subscribed ? 'Unsubscribe' : 'Subscribe'}</span>
						</button>
						<button
							type="button"
							class="mob-sheet-item ws-interactive"
							onclick={() => handleSheetToggleSettle(actionThread)}
						>
							<Icons name={actionThread.settled ? 'refresh' : 'check'} size={15} />
							<span>{actionThread.settled ? 'Reopen' : 'Mark done'}</span>
						</button>
						{#if !isSubagentSheet && sheetIdleSubCount > 0}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => void handleSheetClearSubagents(actionThread)}
							>
								<Icons name="check-square" size={15} />
								<span>
									Clear {sheetIdleSubCount === 1 ? 'finished subagent' : `${sheetIdleSubCount} finished subagents`}
								</span>
							</button>
						{/if}
						{#if !isSubagentSheet && !actionThread.settled && workspaceStore.goalsSupportedOn(actionThread.machine) && !workspaceStore.goalFor(actionThread.id)}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => {
									const t = actionThread;
									closeActionSheet();
									workspaceStore.openStartGoalDialog({ threadId: t.id, machine: t.machine });
								}}
							>
								<Icons name="flag" size={15} />
								<span>Give it a goal</span>
							</button>
						{/if}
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
						{#if deskTabs.find(actionThread.machine, actionThread.id)?.kept}
							<!-- A list's word for closing a tab. It stops nothing, so it stands with Rename, far from Delete. -->
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								data-testid="mob-remove-from-open"
								onclick={() => {
									deskTabs.close(actionThread.machine, actionThread.id);
									closeActionSheet();
								}}
							>
								<Icons name="x" size={15} />
								<span>Remove from Kept open</span>
							</button>
						{/if}

						{#if !isSubagentSheet}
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
						{/if}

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
						{#if actionGroupGoal}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => {
									const goal = actionGroupGoal;
									actionGroupId = null;
									inboxScope.menuOpen = false;
									workspaceStore.openGoal(goal.lead_thread_id, { machine: goal.machine });
								}}
							>
								<Icons name="flag" size={15} />
								<span>Open goal</span>
							</button>
						{:else if canStartGoal}
							<button
								type="button"
								class="mob-sheet-item ws-interactive"
								onclick={() => {
									const groupId = actionGroup.id;
									actionGroupId = null;
									inboxScope.menuOpen = false;
									workspaceStore.openStartGoalDialog({ groupId });
								}}
							>
								<Icons name="flag" size={15} />
								<span>Give this group a goal</span>
							</button>
						{/if}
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

	<BulkActionBar {bulk} groups={menuGroups} variant="inbox" />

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

	.mob-section--disclosure {
		gap: 4px;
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

	.mob-group-form {
		width: 100%;
	}

	.mob-group-input {
		width: 100%;
		height: 44px;
		padding: 0 12px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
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
		padding: 0;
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

	.mob-elsewhere {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 44px;
		padding: 0 16px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		text-align: left;
		cursor: pointer;
	}
	.mob-elsewhere-label {
		flex: 1 1 auto;
	}

	/* The goal of the group the inbox shows: where it stands, and the way to its page. */
	.mob-goal-row {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 48px;
		padding: 8px 16px;
		border: 0;
		border-bottom: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 14px;
		line-height: 1.35;
		text-align: left;
		cursor: pointer;
	}
	.mob-goal-glyph,
	.mob-goal-meta {
		display: inline-flex;
		align-items: center;
		flex: none;
		color: var(--ws-ink-3);
	}
	.mob-goal-meta {
		font-size: 12px;
	}
	.mob-goal-main {
		flex: 1 1 auto;
		min-width: 0;
		display: flex;
		flex-direction: column;
		gap: 1px;
	}
	.mob-goal-state {
		font-weight: 600;
	}
	.mob-goal-state[data-attention='true'] {
		color: var(--ws-status-approval);
	}
	/* All goals behind one row, on the thread rows' columns: glyph slot, then the line. */
	.mob-goals-row {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 44px;
		padding: 0 16px;
		border: 0;
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-goals-row:active {
		background: var(--ws-hover-canvas);
	}
	.mob-goals-glyph {
		color: var(--ws-ink-3);
	}
	.mob-goals-line {
		display: flex;
		align-items: baseline;
		gap: 6px;
		flex: 1 1 auto;
		min-width: 0;
		font-size: 15px;
		line-height: 20px;
	}
	.mob-goals-line > * + *::before {
		content: '·';
		margin-right: 6px;
		color: var(--ws-ink-3);
		font-weight: 400;
	}
	.mob-goals-label {
		font-weight: 500;
	}
	.mob-goals-count {
		color: var(--ws-ink-3);
	}
	.mob-goals-wait {
		color: var(--ws-ink-2);
		font-weight: 500;
	}
	.mob-goal-now {
		color: var(--ws-ink-2);
		font-size: 13px;
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
	}

	.mob-cards {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.mob-cards--inset {
		padding: 0 16px;
	}

	.mob-list {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.mob-thread-group {
		display: flex;
		flex-direction: column;
		border-bottom: 1px solid var(--ws-border-soft);
	}
	.mob-thread-group:last-child {
		border-bottom: 0;
	}

	.mob-row-wrap {
		position: relative;
		display: flex;
		align-items: flex-start;
		width: 100%;
		box-sizing: border-box;
	}
	.mob-row-wrap--done {
		opacity: 0.72;
	}

	.mob-subthreads {
		display: flex;
		flex-direction: column;
		margin: 0 10px 8px 26px;
		padding: 0;
	}
	.mob-sub-item {
		position: relative;
		padding-left: 11px;
	}
	/* Vertical continuation starts at y=13px (where the 6px elbow radius leaves x=0) so it never double-draws. */
	.mob-sub-item::before {
		content: '';
		position: absolute;
		left: 0;
		top: 13px;
		bottom: 0;
		width: 1.5px;
		background: var(--ws-subthread-rail);
	}
	.mob-sub-item.is-last::before,
	.mob-sub-item:last-of-type::before {
		display: none;
	}
	.mob-sub-item::after {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		width: 10px;
		height: 19px;
		border-left: 1.5px solid var(--ws-subthread-rail);
		border-bottom: 1.5px solid var(--ws-subthread-rail);
		border-bottom-left-radius: 6px;
		box-sizing: border-box;
		pointer-events: none;
	}
	.mob-subthreads > .mob-sub-item:first-child::after {
		top: 6px;
		height: 13px;
	}
	.mob-sub-item--done {
		opacity: 0.72;
	}
	.mob-sub-row-wrap {
		position: relative;
		display: flex;
		align-items: flex-start;
		width: 100%;
		min-width: 0;
	}
	.mob-sub-row {
		display: flex;
		flex-direction: column;
		justify-content: flex-start;
		gap: 2px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 38px;
		padding: 10px 16px 10px 6px;
		-webkit-touch-callout: none;
		user-select: none;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-sub-row-wrap > .mob-row-more {
		top: 0;
		height: 38px;
		min-height: 38px;
	}
	.mob-sub-row:active {
		background: var(--ws-hover-canvas);
	}
	.mob-sub-status-slot {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 13px;
		height: 13px;
		flex: none;
	}
	.mob-sub-done-mark,
	.mob-sub-fork-mark {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		opacity: 0.55;
	}
	.mob-sub-row .ws-status-check {
		color: var(--ws-ink);
	}
	.mob-sub-title {
		flex: 1 1 auto;
		min-width: 0;
		font-size: 13.5px;
		line-height: 18px;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.mob-sub-row.is-recede-muted .mob-sub-title {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.mob-sub-row .mob-row-trail {
		padding-left: 8px;
	}
	.mob-sub-role {
		flex: none;
		max-width: 72px;
		padding: 1px 5px;
		border-radius: 4px;
		background: var(--ws-subthread-badge-bg);
		color: var(--ws-ink-3);
		font-size: 11px;
		line-height: 14px;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.mob-sub-detail {
		padding-left: 21px;
		font-size: 12px;
		line-height: 16px;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.mob-sub-fold {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 34px;
		padding: 4px 8px 4px 17px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: 12.5px;
		text-align: left;
		cursor: pointer;
	}
	.mob-sub-fold-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 13px;
		height: 13px;
		color: var(--ws-ink-3);
		flex: none;
	}
	.mob-sub-fold:active {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink-2);
	}

	.mob-row {
		display: flex;
		flex-direction: column;
		justify-content: flex-start;
		gap: 2px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 44px;
		padding: 10px 16px;
		-webkit-touch-callout: none;
		user-select: none;
		border: 0;
		border-radius: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-row--indent {
		padding-left: 28px;
	}

	/* Select mode: the row is the toggle. A selected row takes the neutral fill, an ink bar
	   on its left edge and a full-ink title. */
	.mob-inbox-body.has-bulk-bar {
		padding-bottom: 96px;
	}
	.mob-row-wrap {
		transition:
			background-color 120ms var(--ws-ease-crisp),
			box-shadow 120ms var(--ws-ease-crisp);
	}
	.mob-row-wrap.is-bulk-selected {
		background: var(--ws-bulk-row-bg);
	}
	.mob-row-wrap.is-selecting .mob-card-title {
		transition: color 120ms var(--ws-ease-crisp);
	}
	.mob-row-wrap.is-bulk-selected .mob-row .mob-card-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.mob-row-wrap.is-selecting.mob-row-wrap--done {
		opacity: 1;
	}
	.mob-row-wrap.is-unselectable {
		opacity: 0.45;
	}
	.mob-row-wrap.is-unselectable .mob-row {
		cursor: not-allowed;
	}
	.mob-row-more--off {
		visibility: hidden;
	}
	@media (prefers-reduced-motion: reduce) {
		.mob-row-wrap,
		.mob-row-wrap.is-selecting .mob-card-title {
			transition: none;
		}
	}

	.mob-row-main {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
	}
	.mob-row-main .mob-card-title {
		flex: 1 1 auto;
		min-width: 0;
	}

	.mob-row-sub {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		padding-left: 22px;
		font-size: 12.5px;
		line-height: 17px;
		color: var(--ws-ink-3);
	}
	.mob-row-sub > .ws-bulk-reason {
		font-size: inherit;
		line-height: inherit;
	}
	.mob-row-sub > * + *::before {
		content: '·';
		margin-right: 6px;
	}

	.mob-row-detail {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mob-row-sub > .mob-machine-tag {
		flex: none;
	}

	.mob-vh {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
	.mob-row.is-recede-muted .mob-card-title {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-row:hover {
			background: var(--ws-hover-canvas);
		}
	}
	.mob-row:active {
		background: var(--ws-hover-canvas);
	}

	/* A held row opens its actions, so the button takes no room. It stays in the tab
	   order for a keyboard and a screen reader, and shows while it has focus. */
	.mob-row-more {
		position: absolute;
		top: 2px;
		right: 8px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 40px;
		padding: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-pop-bg);
		color: var(--ws-ink);
		cursor: pointer;
		opacity: 0;
		pointer-events: none;
	}
	.mob-row-more:focus-visible {
		opacity: 1;
		pointer-events: auto;
		outline: none;
		box-shadow: var(--ws-focus-ring);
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
		font-size: 15px;
		line-height: 20px;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-card-age,
	.mob-card-elapsed {
		font-size: 12px;
		font-weight: 400;
		font-variant-numeric: tabular-nums;
		color: var(--ws-ink-3);
		flex: none;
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

	/* The branch gives way before the status does. */
	.mob-branch {
		flex: 0 1000 auto;
		min-width: 3ch;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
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
	.mob-done-toggle .mob-sec-count {
		margin-left: auto;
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

	.mob-scope-line {
		display: flex;
		align-items: center;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
	}
	/* The highlight covers the whole row, its trailing button included. */
	.mob-scope-line.is-current {
		background: var(--ws-selected-row-bg);
	}
	.mob-scope-line.is-current .mob-scope-item.is-current {
		background: transparent;
	}

	.mob-scope-item {
		display: flex;
		align-items: center;
		gap: 8px;
		flex: 1 1 auto;
		width: 100%;
		min-width: 0;
		min-height: 44px;
		padding: 0 10px 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 15px;
		font-weight: 400;
		text-align: left;
		cursor: pointer;
	}
	/* Rows without a trailing "..." keep its column, so the counts line up. */
	.mob-scope-item--solo {
		padding-right: 44px;
	}
	.mob-scope-item:active {
		background: var(--ws-hover-canvas);
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-scope-item:hover {
			background: var(--ws-hover-canvas);
		}
	}
	.mob-scope-item.is-current {
		background: var(--ws-selected-row-bg);
		font-weight: 600;
	}
	.mob-scope-item--quiet {
		color: var(--ws-ink-2);
	}

	.mob-scope-sec {
		display: flex;
		align-items: center;
		justify-content: space-between;
		min-height: 44px;
		margin-top: 6px;
		padding-left: 8px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
	}

	.mob-scope-slot {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		flex: none;
		color: var(--ws-ink-3);
	}

	.mob-scope-name {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mob-scope-state {
		flex: none;
		font-size: 12px;
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.mob-scope-state.is-err {
		color: var(--hk-err);
	}

	.mob-scope-attn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 14px;
		flex: none;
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
		flex: none;
		height: 1px;
		margin: 6px 0;
		background: var(--ws-border-soft);
	}

	a.mob-scope-item {
		box-sizing: border-box;
		text-decoration: none;
	}
	.mob-beta {
		flex: none;
		font-size: 11px;
		font-weight: 500;
		color: var(--ws-ink-3);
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
