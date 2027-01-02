<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { onDestroy, tick, untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Logo from '$lib/components/Logo.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import MachineStatusGlyph from './MachineStatusGlyph.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';
	import {
		countActiveThreadsForMachine,
		deleteThreadDescription,
		shutdownMachineDescription
	} from '$lib/workspace/confirmCopy';
	import { canChangeSize, changeSize } from '$lib/workspace/changeSize.svelte';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { isWorkspaceFeatureEnabled } from '$lib/workspace/featureFlags';
	import { hostedDashboardUrl, workspaceHost } from '$lib/workspace/host';
	import { hostAuth } from '$lib/workspace/hostAuth.svelte';
	import {
		isTransitionalStateLabel,
		machineStateLabel,
		machineWakeWords
	} from '$lib/workspace/machineState';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import {
		assignThreadToGroup,
		buildGroupsView,
		buildRecentShelves,
		createGroup,
		findGoalGroup,
		findGroupForThread,
		foldGoalRows,
		formatRelativeShort,
		goalForGroup,
		loadSidebarOrgState,
		makeThreadKey,
		markThreadVisited,
		moveGroupByStep,
		orderedGroups,
		paginateThreads,
		pruneGoneThreadKeys,
		renameGroup,
		reorderGroup,
		resolveCollapsedAttention,
		resolveFocusRecovery,
		resolveMachinePath,
		resolvePrunableMachines,
		resolveSidebarKeyAction,
		resolveThreadStatus,
		setGroupCollapsed,
		SETTLED_INITIAL_PAGE,
		SETTLED_PAGE_STEP,
		sortThreadsForRail,
		railPositionForDrop,
		syncActiveThreadVisited,
		syncThreadStatusMemory,
		syncVisitedSubagentsForParent,
		threadKeyOf,
		toggleGroupCollapsed,
		toggleGroupPinned,
		ungroupGroup,
		type CollapsedAttention,
		type SidebarNavNode,
		type SidebarOrgState,
		type StatusContext,
		type ThreadGroup
	} from '$lib/workspace/sidebarOrg';
	import {
		classifyRestingState,
		proseMatchOf,
		restingHitLabel,
		restingSearchNote,
		searchAllThreads,
		type RestingHitLabel
	} from '$lib/workspace/crossThreadSearch';
	import { refreshThreadDigests } from '$lib/workspace/api';
	import { workspaceThreadCache } from '$lib/workspace/threadCache';
	import { ThreadFinder, type FinderRun } from '$lib/workspace/threadFinderRun.svelte';
	import {
		compareThreadMatches,
		matchThreadQuery,
		mergeFrozenOrder,
		type RankedThread
	} from '$lib/workspace/threadMatch';
	import {
		nestedSubagentKeys,
		partitionSubthreads,
		railChildThreads,
		resolveRootParentThread,
		type SubthreadFoldState,
		type SubthreadPartition
	} from '$lib/workspace/relayUi';
	import { deskTabs } from '$lib/workspace/deskTabs.svelte';
	import {
		completesRailDoubleClick,
		RAIL_DOUBLE_MS,
		type RailClick
	} from '$lib/workspace/railDoubleClick';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { shortcutsDialog } from '$lib/workspace/shortcutsDialog.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { goalUiState } from '$lib/workspace/goalUiState.svelte';
	import { goalMark, goalProgress, type GoalState } from '$lib/workspace/goals';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import {
		settleThreadsInBulk,
		ThreadBulkSelect,
		type SweepKind
	} from '$lib/workspace/bulkSelect.svelte';
	import {
		createRailDragAutoScroller,
		type DragScrollDirection
	} from '$lib/workspace/dragAutoScroll';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import {
		SEPARATOR,
		contextMenuTarget,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { menuOrNull } from '$lib/workspace/contextMenuRows';
	import { goalMenuRows } from '$lib/workspace/goalMenuRows';
	import type {
		Goal,
		LifecycleAction,
		Machine,
		PendingApproval,
		RailGroupMode,
		ThreadSearchMatch,
		ThreadSummary
	} from '$lib/workspace/types';
	import BulkActionBar from './BulkActionBar.svelte';
	import BulkSelectStrip from './BulkSelectStrip.svelte';
	import Icons from './Icons.svelte';
	import GoalMenu from './GoalMenu.svelte';
	import ThreadMarks from './ThreadMarks.svelte';
	import DesktopUpdateTrigger from './DesktopUpdateTrigger.svelte';
	import ThreadHoverCard from './ThreadHoverCard.svelte';

	let { onSelect, onClose }: { onSelect?: () => void; onClose?: () => void } = $props();

	const MACHINE_THREAD_CAP = 6;
	const HOVER_OPEN_DELAY_MS = 320;
	const CONTENT_SEARCH_DEBOUNCE_MS = 80;
	const CONTENT_HITS_SHOWN = 8;
	/** A one-letter filter can match every thread; the rest wait behind a button. */
	const TITLE_HITS_SHOWN = 100;
	const FINDER_ROWS = 3;
	const FILTER_MAX_LINES = 3;
	const UNGROUPED_DROP_ID = '__ungrouped__';
	const GROUP_DRAG_MIME = 'application/x-repose-group-id';

	let orgState = $state<SidebarOrgState>(loadSidebarOrgState());
	let searchQuery = $state('');
	let searchOpen = $state(false);
	let showSearchBar = $derived(searchOpen || searchQuery.length > 0);
	const THREAD_KEYS_DRAG_MIME = 'application/x-repose-thread-keys';
	// One key for a plain drag; every selected open thread when the drag starts on a selected row.
	let draggingThreadKeys = $state<string[]>([]);
	let draggingThreadKey = $derived(draggingThreadKeys.length === 1 ? draggingThreadKeys[0] : null);
	let recentlyLandedGroupId = $state<string | null>(null);
	let landedTimer: ReturnType<typeof setTimeout> | null = null;
	let threadDrop = $state<{ key: string; where: 'before' | 'after' } | null>(null);
	let dragOverGroupId = $state<string | null>(null);
	let draggingGroupId = $state<string | null>(null);
	let dragOverGroupDrop = $state<{ id: string; position: 'before' | 'after' } | null>(null);
	let dragScrollDir = $state<DragScrollDirection>(null);
	let isRailDragging = $derived(draggingThreadKeys.length > 0 || draggingGroupId !== null);
	let settledExpanded = $state(false);
	let settledLimit = $state(SETTLED_INITIAL_PAGE);
	let stoppedExpanded = $state(false);
	let showMoreMachines = $state<Record<string, boolean>>({});
	let subthreadFoldOverride = $state<Record<string, SubthreadFoldState>>({});
	let subthreadFoldRevealed = $state<Record<string, boolean>>({});
	let prevSubActiveKey: string | undefined = undefined;
	let prevSubSideKey: string | undefined = undefined;
	let optionsMenuOpen = $state(false);
	let openMachineMenu = $state<string | null>(null);
	let openThreadMenu = $state<string | null>(null);
	let openGroupMenu = $state<string | null>(null);
	let renamingThreadKey = $state<string | null>(null);
	let renamingGroupId = $state<string | null>(null);
	let renameDraft = $state('');
	let creatingGroup = $state(false);
	let newGroupDraft = $state('');
	let pendingShutdownMachine = $state<Machine | null>(null);
	let busyShutdown = $state(false);
	let pendingDeleteThread = $state<ThreadSummary | null>(null);
	let busyDeleteThread = $state(false);
	let railEl = $state<HTMLElement | null>(null);
	let railBodyEl = $state<HTMLElement | null>(null);
	let searchInputEl = $state<HTMLTextAreaElement | null>(null);
	let filterToggleBtnEl = $state<HTMLButtonElement | null>(null);

	// Shared hover card state (single mounted instance, live-derived from store)
	let hoverTimer: ReturnType<typeof setTimeout> | null = null;
	let hoveredThreadKey = $state<string | null>(null);
	let hoveredAnchorRect = $state<{
		top: number;
		left: number;
		right: number;
		bottom: number;
		height: number;
	} | null>(null);

	// Keyboard focus recovery state (non-reactive snapshots + explicit rail focus tracking)
	let lastFocusedNavId = $state<string | null>(null);
	let railHasFocus = false;
	let prevNavNodesSnapshot: SidebarNavNode[] = [];
	let currentNavNodesSnapshot: SidebarNavNode[] = [];
	let pendingRecoveryPrevNodes: SidebarNavNode[] | null = null;
	let prevActiveThreadKey: string | undefined = undefined;

	onDestroy(() => {
		if (hoverTimer) clearTimeout(hoverTimer);
		if (landedTimer) clearTimeout(landedTimer);
		dragAutoScroller.destroy();
		finder.cancel();
	});

	const dragAutoScroller = createRailDragAutoScroller({
		getBodyEl: () => railBodyEl,
		getRailEl: () => railEl,
		getBottomInset: () => (bulk.active && bulk.count > 0 ? 52 : 0),
		isDragActive: () => isRailDragging,
		onDirectionChange: (dir) => {
			dragScrollDir = dir;
		}
	});

	function isSupportedRailDragEvent(e: DragEvent): boolean {
		if (isRailDragging) return true;
		const types = e.dataTransfer?.types;
		if (!types) return false;
		return (
			types.includes(THREAD_KEYS_DRAG_MIME) ||
			types.includes(GROUP_DRAG_MIME) ||
			types.includes('text/plain')
		);
	}

	function stopDragAutoScroll(): void {
		dragAutoScroller.stop();
	}

	function handleRailDragOver(e: DragEvent): void {
		if (!isRailDragging && !isSupportedRailDragEvent(e)) return;
		// Keep a valid move cursor when scooting past the scroll body into the header/footer.
		if (isRailDragging) {
			e.preventDefault();
			if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
		}
		dragAutoScroller.updatePointer(e.clientX, e.clientY);
	}

	function handleWindowDragOver(e: DragEvent): void {
		if (!isRailDragging) return;
		dragAutoScroller.updatePointer(e.clientX, e.clientY);
	}

	function freshOrg(): SidebarOrgState {
		return workspaceStore.readSidebarOrg(orgState);
	}

	$effect(() => {
		if (!pendingShutdownMachine) return;
		return transientOverlayRegistry.register(() => {
			if (!busyShutdown) pendingShutdownMachine = null;
		});
	});

	$effect(() => {
		const target = pendingShutdownMachine;
		if (!target || busyShutdown) return;
		const live = workspaceStore.machines.find((m) => m.slug === target.slug);
		if (!live || live.is_local || live.state !== 'running' || Boolean(live.resting)) {
			pendingShutdownMachine = null;
		}
	});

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

	let sideThreadKey = $derived(
		workspaceStore.inspectorMode === 'thread' && workspaceStore.sideThread
			? makeThreadKey(workspaceStore.sideThread.machine, workspaceStore.sideThread.threadId)
			: undefined
	);
	let prevSideThreadKey: string | undefined = undefined;

	let wakingThreadKey = $derived(
		workspaceStore.wakingState?.slug && workspaceStore.wakingState?.threadId
			? makeThreadKey(workspaceStore.wakingState.slug, workspaceStore.wakingState.threadId)
			: undefined
	);

	let hoveredThread = $derived(
		hoveredThreadKey
			? (workspaceStore.threads.find((t) => threadKeyOf(t) === hoveredThreadKey) ?? null)
			: null
	);

	// Keep working-since, unread-completion, and active visited tracking in sync without 1s tick writes.
	$effect(() => {
		const threads = workspaceStore.threads;
		const activeKey = activeThreadKey;
		const activeKeyChanged = activeKey !== prevActiveThreadKey;
		prevActiveThreadKey = activeKey;
		const sideKey = sideThreadKey;
		const sideKeyChanged = sideKey !== prevSideThreadKey;
		prevSideThreadKey = sideKey;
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
		if (activeKey) {
			next = syncVisitedSubagentsForParent(
				next,
				activeKey,
				untrack(() => childrenByParent)[activeKey],
				nowMs,
				(t) => workspaceStore.isThreadCachedResting(t)
			);
		}
		const sideSummary = sideKey
			? threads.find((t) => threadKeyOf(t) === sideKey)
			: undefined;
		if (sideKey) {
			next = syncActiveThreadVisited(
				next,
				sideKey,
				sideSummary?.updated_at,
				sideKeyChanged,
				nowMs
			);
			next = syncVisitedSubagentsForParent(
				next,
				sideKey,
				untrack(() => childrenByParent)[sideKey],
				nowMs,
				(t) => workspaceStore.isThreadCachedResting(t)
			);
		}
		if (next !== current) {
			const unseenChanged = next.completedUnseenAt !== current.completedUnseenAt;
			const visitedChanged = next.visitedAt !== current.visitedAt;
			// Do not trigger remote PUTs on streaming ticks while the active thread
			// is actively working; visitedAt stays current locally and syncs once
			// the thread settles, another thread finishes, or the user switches away.
			const activeStreaming =
				Boolean(activeSummary) &&
				!activeKeyChanged &&
				!sideKeyChanged &&
				activeSummary!.status === 'working' &&
				!workspaceStore.isThreadCachedResting(activeSummary!);
			const shouldSync = unseenChanged || (visitedChanged && !activeStreaming);
			commitOrg(next, shouldSync ? 'passive' : 'local_only');
		}
	});

	// Prune deleted threads' keys ONLY for machines that are currently awake (running && !resting)
	// AND whose latest live /threads fetch actually succeeded. A key goes when a list requested
	// after it was saved lacks it, never because this window's rows are older than the thread.
	$effect(() => {
		if (!workspaceStore.initialized) return;
		const loadedMachines = resolvePrunableMachines(
			workspaceStore.queriedMachines,
			workspaceStore.machines
		);
		if (loadedMachines.size === 0) return;
		const goneKeys = workspaceStore.goneThreadKeys;
		const current = untrack(() => freshOrg());
		const pruned = pruneGoneThreadKeys(current, goneKeys, loadedMachines);
		if (pruned !== current) {
			const syncedChanged =
				pruned.groups !== current.groups ||
				pruned.visitedAt !== current.visitedAt ||
				pruned.completedUnseenAt !== current.completedUnseenAt;
			commitOrg(pruned, syncedChanged ? 'passive' : 'local_only');
		}
	});

	// Auto-dismiss hover card on route/filter/mode changes or when the hovered thread disappears.
	$effect(() => {
		const _active = activeThreadKey;
		const _query = searchQuery;
		const _mode = workspaceStore.railGroupMode;
		void _active;
		void _query;
		void _mode;
		clearHoverCard();
	});

	$effect(() => {
		if (hoveredThreadKey && !hoveredThread) {
			clearHoverCard();
		}
	});

	let statusCtx = $derived<StatusContext>({
		nowMs: workspaceStore.nowMs,
		activeThreadKey,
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

	let orphanApprovals = $derived(workspaceStore.orphanApprovals);
	let hasMultipleMachines = $derived(workspaceStore.machines.length > 1);
	/** What was typed, on one line and with its case. */
	let typedQuery = $derived(searchQuery.replace(/\s+/g, ' ').trim());
	let trimmedQuery = $derived(typedQuery.toLowerCase());
	let queryWordCount = $derived(typedQuery ? typedQuery.split(' ').length : 0);

	// Threads whose conversation contains the filter text, and threads of stopped
	// machines, which the sidebar's own list leaves out.
	interface ContentHit {
		thread: ThreadSummary;
		match: ThreadSearchMatch | null;
		/** Set when the hit came from this device's cache of a machine that is not running. */
		resting: RestingHitLabel | null;
	}
	let contentResult = $state.raw<{ query: string; hits: ContentHit[]; note: string } | null>(null);
	let contentSearchLoading = $derived(
		typedQuery.length >= 2 && contentResult?.query !== typedQuery
	);
	let contentNote = $derived(
		typedQuery.length >= 2 && contentResult?.query === typedQuery ? contentResult.note : ''
	);

	$effect(() => {
		const q = typedQuery;
		if (q.length < 2) {
			contentResult = null;
			return;
		}
		const controller = new AbortController();
		const timer = setTimeout(() => {
			searchAllThreads({ q, limit: 12, snippets: false }, controller.signal)
				.then((res) => {
					if (controller.signal.aborted) return;
					const hits: ContentHit[] = [];
					for (const result of res.results) {
						const match = proseMatchOf(result);
						if (!match && !result.title_match) continue;
						hits.push({ thread: result.thread, match, resting: restingHitLabel(result) });
					}
					contentResult = { query: q, hits, note: restingSearchNote(res) };
				})
				.catch(() => {
					if (!controller.signal.aborted) contentResult = { query: q, hits: [], note: '' };
				});
		}, CONTENT_SEARCH_DEBOUNCE_MS);
		return () => {
			clearTimeout(timer);
			controller.abort();
		};
	});

	// The files a thread edited come from saved digests; opening the filter refreshes them.
	$effect(() => {
		if (!showSearchBar) return;
		void refreshThreadDigests(untrack(() => workspaceStore.machines)).catch(() => {});
	});

	const finder = new ThreadFinder();
	let finderRun = $derived(finder.run);
	let finderRowsShown = $derived(
		Boolean(finderRun && (finderRun.looking || finderRun.found.length > 0))
	);

	// Any edit to the description drops the search under way and its answer.
	$effect(() => {
		void searchQuery;
		untrack(() => finder.cancel());
	});

	// One line until the text needs more, then up to three.
	$effect(() => {
		const el = searchInputEl;
		void searchQuery;
		if (!el) return;
		el.style.height = '';
		const line = parseFloat(getComputedStyle(el).lineHeight) || 0;
		if (line > 0 && el.scrollHeight > el.clientHeight) {
			el.style.height = `${Math.min(el.scrollHeight, line * FILTER_MAX_LINES)}px`;
		}
	});

	function openSearchHit(thread: ThreadSummary, match: ThreadSearchMatch | null): void {
		if (!match || match.source === 'title') {
			handleSelectThread(thread);
			return;
		}
		closeMenus();
		clearHoverCard();
		void workspaceStore.jumpToThreadSearchMatch(thread.machine, thread.id, {
			query: typedQuery,
			turnId: match.turn_id,
			stepId: match.step_id
		});
		onSelect?.();
	}

	function findByDescription(): void {
		if (!typedQuery) return;
		closeMenus();
		clearHoverCard();
		void finder.start(typedQuery);
	}

	function searchMessages(): void {
		closeMenus();
		clearHoverCard();
		workspaceStore.openGlobalSearch(typedQuery);
		onSelect?.();
	}

	// Repose Desktop before sign-in: the rail keeps its name, the theme and the app's
	// updates, and offers nothing that needs an account.
	let signedOut = $derived(hostAuth.needsSignIn);

	let themeLabel = $derived(
		theme.choice === 'light' ? 'Light' : theme.choice === 'dark' ? 'Dark' : 'System'
	);

	let browserOffline = $state(typeof navigator !== 'undefined' && navigator.onLine === false);

	let showOfflineBadge = $derived(browserOffline);

	function isMachineFrozen(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'frozen');
	}

	function isMachinePaused(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'paused');
	}

	function isMachineStopped(m?: Machine): boolean {
		return Boolean(m && (m.state === 'stopped' || m.state === 'destroyed'));
	}

	function machineSortRank(m: Machine): number {
		if (m.state === 'running' && !m.resting) return 0;
		if (m.state === 'error') return 1;
		if (!isMachineStopped(m) && !isMachinePaused(m) && !isMachineFrozen(m)) return 2;
		if (isMachinePaused(m) || isMachineFrozen(m)) return 3;
		return 4;
	}

	function machineBySlug(slug: string): Machine | undefined {
		return workspaceStore.machines.find((m) => m.slug === slug);
	}

	function nonRunningLabel(m: Machine): string {
		return machineStateLabel(m, workspaceStore.wakingTierFor(m.slug));
	}

	function approvalRowTitle(apr: PendingApproval): string {
		if (apr.kind === 'connector_grant') {
			if (apr.connector) {
				return apr.scope ? `Allow ${apr.connector} (${apr.scope})` : `Allow ${apr.connector}`;
			}
			return 'Access requested';
		}
		if (apr.kind === 'secret') {
			return apr.connector ? `Secret ${apr.connector}` : 'Secret requested';
		}
		if (apr.kind === 'question' || apr.kind === 'questionnaire') {
			if (apr.agent) {
				return apr.window && apr.window !== apr.agent
					? `${apr.agent} asks · ${apr.window}`
					: `${apr.agent} asks`;
			}
			return apr.kind === 'questionnaire' && (apr.questions?.length ?? 0) > 1
				? 'Questions'
				: 'Question';
		}
		return apr.command || apr.reason || 'Approval needed';
	}

	function approvalSummaryForThread(t: ThreadSummary): string {
		const apr = workspaceStore.allPendingApprovals.find(
			(a) => a.thread_id === t.id && a.machine === t.machine && a.status === 'pending'
		);
		if (apr?.kind === 'question' || apr?.kind === 'questionnaire') {
			const firstPrompt = apr.questions?.[0]?.question;
			return firstPrompt || apr.reason || (apr.agent ? `${apr.agent} asks` : 'Question');
		}
		if (apr?.kind === 'secret') {
			return apr.connector ? `Secret ${apr.connector}` : 'Secret requested';
		}
		if (apr?.connector) {
			return apr.scope ? `Allow ${apr.connector} (${apr.scope})` : `Allow ${apr.connector}`;
		}
		if (apr?.reason) return apr.reason;
		if (t.status_line) return t.status_line;
		return '';
	}

	function machineHasPendingApproval(m: Machine): boolean {
		return (
			m.pending_approvals > 0 ||
			orphanApprovals.some((a) => a.machine === m.slug && a.status === 'pending')
		);
	}

	let threadByKey = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- derived lookup map
		const map = new Map<string, ThreadSummary>();
		for (const t of workspaceStore.threads) map.set(threadKeyOf(t), t);
		return map;
	});

	let nestedSubKeys = $derived(nestedSubagentKeys(workspaceStore.threads, makeThreadKey));

	function isHiddenDelegatedSubagent(t: ThreadSummary): boolean {
		return nestedSubKeys.has(threadKeyOf(t));
	}

	// Subagents sit under their parent's row, wherever that row is. Select mode acts on
	// whole threads, and a parent takes its subagents with it, so they stay out of it.
	let childrenByParent = $derived.by<Record<string, ThreadSummary[]>>(() =>
		bulk.active
			? {}
			: railChildThreads(workspaceStore.threads, makeThreadKey, activeThreadKey, sideThreadKey)
	);

	// Count actively working delegated subagents per root parent thread key so parent
	// rows stay visibly working in the rail even after the parent ends its turn
	// to wait for automatic subagent wakes (DECISIONS I-2645).
	let workingSubagentsByParent = $derived.by(() => {
		const counts: Record<string, number> = {};
		for (const [pk, subs] of Object.entries(childrenByParent)) {
			let n = 0;
			for (const t of subs) {
				if (t.settled || t.bucket === 'settled') continue;
				if (workspaceStore.isThreadCachedResting(t)) continue;
				if (t.status === 'working') n += 1;
			}
			if (n > 0) counts[pk] = n;
		}
		return counts;
	});

	// Parents currently open in the main canvas or split pane (either directly or via a subagent).
	let engagedParentKeys = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local lookup set inside derived
		const set = new Set<string>();
		for (const key of [activeThreadKey, sideThreadKey]) {
			if (!key) continue;
			if ((childrenByParent[key]?.length ?? 0) > 0) set.add(key);
			const t = threadByKey.get(key);
			if (t) {
				const root = resolveRootParentThread(t, threadByKey, makeThreadKey);
				if (root) set.add(threadKeyOf(root));
			}
		}
		return set;
	});

	// When switching away from a parent thread tree, clear transient fold overrides and
	// revealed older/done subagents so completed subthreads fold back cleanly.
	$effect(() => {
		const activeKey = activeThreadKey;
		const sideKey = sideThreadKey;
		const changed = activeKey !== prevSubActiveKey || sideKey !== prevSubSideKey;
		prevSubActiveKey = activeKey;
		prevSubSideKey = sideKey;
		if (!changed) return;

		const engaged = untrack(() => engagedParentKeys);
		const curOverride = untrack(() => subthreadFoldOverride);
		let nextOverride: Record<string, SubthreadFoldState> | null = null;
		for (const [pk, state] of Object.entries(curOverride)) {
			// Drop overrides for parents we clicked away from, and drop manual collapse when
			// switching onto a parent or its subagent so clicking into it opens cleanly.
			if (!engaged.has(pk) || state === 'collapsed') {
				nextOverride ??= { ...curOverride };
				delete nextOverride[pk];
			}
		}
		if (nextOverride) subthreadFoldOverride = nextOverride;

		const curRevealed = untrack(() => subthreadFoldRevealed);
		let nextRevealed: Record<string, boolean> | null = null;
		for (const pk of Object.keys(curRevealed)) {
			if (!engaged.has(pk)) {
				nextRevealed ??= { ...curRevealed };
				delete nextRevealed[pk];
			}
		}
		if (nextRevealed) subthreadFoldRevealed = nextRevealed;
	});

	function isLiveSubagent(sub: ThreadSummary): boolean {
		const key = threadKeyOf(sub);
		if (key === activeThreadKey || key === sideThreadKey) return true;
		const kind = resolveThreadStatus(sub, statusCtx).kind;
		return kind === 'approval' || kind === 'input' || kind === 'failed' || kind === 'working';
	}

	function subthreadPartitionFor(
		parentKey: string,
		allowChipCollapse = true
	): SubthreadPartition {
		const subs = visibleChildrenForParent(parentKey);
		return partitionSubthreads(subs, {
			isParentEngaged: engagedParentKeys.has(parentKey),
			isLive: isLiveSubagent,
			searchActive: Boolean(trimmedQuery),
			manualState: subthreadFoldOverride[parentKey],
			foldedRevealed: Boolean(subthreadFoldRevealed[parentKey]),
			allowChipCollapse
		});
	}

	function setSubthreadsExpanded(parentKey: string, expand: boolean): void {
		subthreadFoldOverride = {
			...subthreadFoldOverride,
			[parentKey]: expand ? 'expanded' : 'collapsed'
		};
		if (!expand && subthreadFoldRevealed[parentKey]) {
			const next = { ...subthreadFoldRevealed };
			delete next[parentKey];
			subthreadFoldRevealed = next;
		}
	}

	function revealFoldedSubthreads(parentKey: string): void {
		subthreadFoldRevealed = { ...subthreadFoldRevealed, [parentKey]: true };
	}

	/** Under a filter, a row shows the subagents that match and no others. */
	function visibleChildrenForParent(parentKey: string): ThreadSummary[] {
		const subs = childrenByParent[parentKey] ?? [];
		if (subs.length === 0 || !trimmedQuery) return subs;
		return subs.filter((sub) => matchThreadQuery(sub, trimmedQuery).matched);
	}

	function idleSubagentsOf(parentKey: string): ThreadSummary[] {
		return (childrenByParent[parentKey] ?? []).filter(
			(sub) => !sub.settled && sub.bucket !== 'settled' && sub.status !== 'working' && sub.bucket !== 'active'
		);
	}

	async function clearFinishedSubagents(parent: ThreadSummary): Promise<void> {
		closeMenus();
		clearHoverCard();
		const idle = idleSubagentsOf(threadKeyOf(parent)).filter(
			(sub) => !workspaceStore.isThreadCachedResting(sub)
		);
		if (idle.length === 0) return;
		await settleThreadsInBulk(idle.map((sub) => ({ machine: sub.machine, id: sub.id })));
	}

	function openParentOfSubagent(sub: ThreadSummary): void {
		if (!sub.parent_thread_id) return;
		const parent = threadByKey.get(makeThreadKey(sub.machine, sub.parent_thread_id));
		closeMenus();
		clearHoverCard();
		if (parent) {
			handleSelectThread(parent);
		} else {
			void workspaceStore.selectThread(sub.machine, sub.parent_thread_id);
			onSelect?.();
		}
	}

	function openThreadsForMachine(slug: string): ThreadSummary[] {
		const raw = workspaceStore.threads.filter((t) => {
			if (isHiddenDelegatedSubagent(t)) return false;
			if (t.machine !== slug || t.settled || t.bucket === 'settled') return false;
			// Goals render in the persistent Goals section in Machine mode; exclude their threads here to avoid duplication (UX-16).
			if (workspaceStore.railGroupMode === 'machine' && activeGoalThreadKeys.has(threadKeyOf(t))) {
				return false;
			}
			return true;
		});
		return sortThreadsForRail(raw);
	}

	let splitMachines = $derived.by(() => {
		const active: Machine[] = [];
		const stopped: Machine[] = [];
		for (const m of workspaceStore.machines) {
			const mThreads = openThreadsForMachine(m.slug);
			const isSelected = m.slug === workspaceStore.activeMachineSlug;
			if (!isMachineStopped(m) || isSelected || machineHasPendingApproval(m) || mThreads.length > 0) {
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
	let stoppedOpen = $derived(stoppedExpanded || activeMachines.length === 0);

	function effectivePaginationKey(): string | undefined {
		const key = activeThreadKey ?? sideThreadKey;
		if (!key) return undefined;
		const t = threadByKey.get(key);
		if (!t) return key;
		const root = resolveRootParentThread(t, threadByKey, makeThreadKey);
		return root ? threadKeyOf(root) : key;
	}

	function visibleThreadsForMachine(slug: string): {
		all: ThreadSummary[];
		visible: ThreadSummary[];
		hiddenCount: number;
		totalCount: number;
	} {
		const all = openThreadsForMachine(slug);
		if (showMoreMachines[slug] || all.length <= MACHINE_THREAD_CAP) {
			return { all, visible: all, hiddenCount: 0, totalCount: all.length };
		}
		const page = paginateThreads(all, MACHINE_THREAD_CAP, effectivePaginationKey());
		return {
			all,
			visible: page.visible,
			hiddenCount: page.remaining,
			totalCount: all.length
		};
	}

	// Open threads for Groups mode; a subagent shows under its parent and in no section of its own
	let allOpenThreads = $derived(
		workspaceStore.threads.filter(
			(t) => !isHiddenDelegatedSubagent(t) && !t.settled && t.bucket !== 'settled'
		)
	);

	let groupsView = $derived(
		buildGroupsView(orgState.groups, allOpenThreads, '', statusCtx)
	);

	let menuGroups = $derived(orderedGroups(orgState.groups));

	function groupDisplayName(group: ThreadGroup): string {
		const goal = goalForGroup(group, workspaceStore.goals);
		return goal ? workspaceStore.goalNameOf(goal) : group.name;
	}

	let bulkMenuGroups = $derived(
		menuGroups.map((grp) => {
			const name = groupDisplayName(grp);
			return name === grp.name ? grp : { ...grp, name };
		})
	);

	// A group that holds a goal's lead carries the goal: the group's row is the lead, and
	// opens the goal. Its workers are the rows, and those with nothing going on fold behind one.
	let collapsedGoalKeys = $state<Record<string, boolean>>({});
	let goalByLeadKey = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- derived lookup map
		const map = new Map<string, Goal>();
		for (const g of workspaceStore.goals) map.set(makeThreadKey(g.machine, g.lead_thread_id), g);
		return map;
	});
	let goalLeadKeys = $derived(new Set(goalByLeadKey.keys()));

	function toggleGoalCollapsed(groupId: string | undefined, leadKey: string): void {
		if (groupId) {
			const current = freshOrg();
			const next = toggleGroupCollapsed(current, groupId);
			if (next !== current) commitOrg(next);
			return;
		}
		collapsedGoalKeys = { ...collapsedGoalKeys, [leadKey]: !collapsedGoalKeys[leadKey] };
	}

	function setGoalCollapsed(groupId: string | undefined, leadKey: string, collapsed: boolean): void {
		if (groupId) {
			const current = freshOrg();
			const next = setGroupCollapsed(current, groupId, collapsed);
			if (next !== current) commitOrg(next);
			return;
		}
		if (Boolean(collapsedGoalKeys[leadKey]) !== collapsed) {
			collapsedGoalKeys = { ...collapsedGoalKeys, [leadKey]: collapsed };
		}
	}

	function isQuietGoalWorker(t: ThreadSummary): boolean {
		if (t.status === 'error') return false;
		const key = threadKeyOf(t);
		// Keep a goal worker visible while any delegated subagent still works or needs attention.
		if ((workingSubagentsByParent[key] ?? 0) > 0) return false;
		if ((childrenByParent[key] ?? []).some((sub) => resolveThreadStatus(sub, statusCtx).kind !== 'idle')) {
			return false;
		}
		const kind = resolveThreadStatus(t, statusCtx).kind;
		return kind === 'idle' || kind === 'unread_done';
	}

	interface RailGoalItem {
		goal: Goal;
		leadKey: string;
		group: ThreadGroup | undefined;
		foldKey: string;
		menuId: string;
		name: string;
		state: GoalState;
		progress: ReturnType<typeof goalProgress>;
		threads: ThreadSummary[];
		rows: ThreadSummary[];
		folded: ThreadSummary[];
		leadChildren: number;
		hasRows: boolean;
		collapsed: boolean;
		isOpen: boolean;
	}

	let showGoalsBar = $derived(workspaceStore.goalsSupported || workspaceStore.goals.length > 0);

	let activeRailGoals = $derived.by<RailGoalItem[]>(() => {
		const out: RailGoalItem[] = [];
		for (const goal of workspaceStore.goals) {
			const leadKey = makeThreadKey(goal.machine, goal.lead_thread_id);
			const state = workspaceStore.goalStateOf(goal);
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local lookup inside derived
			const idSet = new Set(goal.thread_ids);
			idSet.add(goal.lead_thread_id);
			const rawThreads = sortThreadsForRail(
				allOpenThreads.filter((t) => t.machine === goal.machine && idSet.has(t.id))
			);
			if (rawThreads.length === 0 && (goal.finished_at || state.kind === 'closed')) continue;
			const name = workspaceStore.goalNameOf(goal);
			const group = findGoalGroup(orgState.groups, goal);
			const fold = foldGoalRows(rawThreads, leadKey, {
				activeThreadKey,
				isQuiet: isQuietGoalWorker,
				minFold: bulk.active ? Infinity : 4
			});
			const leadChildren = childrenByParent[leadKey]?.length ?? 0;
			const collapsed = group ? group.collapsed : Boolean(collapsedGoalKeys[leadKey]);
			out.push({
				goal,
				leadKey,
				group,
				foldKey: group?.id ?? leadKey,
				menuId: group?.id ?? `goal:${leadKey}`,
				name,
				state,
				progress: goalProgress(goal),
				threads: rawThreads,
				rows: fold.rows,
				folded: fold.folded,
				leadChildren,
				hasRows: fold.rows.length + fold.folded.length + leadChildren > 0,
				collapsed,
				isOpen: activeThreadKey === leadKey && !workspaceStore.goalListOpen
			});
		}
		return out;
	});

	let activeGoalCount = $derived(activeRailGoals.length);

	let activeGoalThreadKeys = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- derived return value, replaced on recompute
		const keys = new Set<string>();
		if (workspaceStore.railGroupMode === 'groups') return keys;
		for (const item of activeRailGoals) {
			keys.add(item.leadKey);
			for (const t of item.threads) keys.add(threadKeyOf(t));
		}
		return keys;
	});

	let goalSections = $derived.by(() => {
		const goals = workspaceStore.goals;
		const sections = groupsView.sections.map((sec) => {
			const goal = goalForGroup(sec.group, goals);
			if (!goal) {
				return {
					...sec,
					displayName: sec.group.name,
					goal: undefined,
					leadKey: undefined,
					leadChildren: 0,
					state: undefined,
					rows: sec.threads,
					folded: [] as ThreadSummary[],
					isOpen: false
				};
			}
			// The lead has no row of its own, so its subagents come first in the goal's.
			const leadKey = makeThreadKey(goal.machine, goal.lead_thread_id);
			const fold = foldGoalRows(sec.threads, leadKey, {
				activeThreadKey,
				isQuiet: isQuietGoalWorker,
				// Select mode reaches every thread.
				minFold: bulk.active ? Infinity : 4
			});
			return {
				...sec,
				displayName: workspaceStore.goalNameOf(goal),
				goal,
				leadKey,
				leadChildren: childrenByParent[leadKey]?.length ?? 0,
				state: workspaceStore.goalStateOf(goal),
				rows: fold.rows,
				folded: fold.folded,
				// The goal's page is in the centre: its row shows selected, as a thread's does.
				isOpen:
					activeThreadKey === makeThreadKey(goal.machine, goal.lead_thread_id) &&
					!workspaceStore.goalListOpen
			};
		});
		// A goal that is over (finished, or closed by marking its lead done) has left the rail
		// once no thread of its group is open. All goals keeps it. While threads are still
		// open the group stays, so they stay reachable.
		return sections.filter(
			(sec) =>
				!(
					sec.goal &&
					sec.threads.length === 0 &&
					(sec.goal.finished_at || sec.state?.kind === 'closed')
				)
		);
	});

	// A new group goes last, which can be below the fold: a start brings it into view.
	let revealedGoal = untrack(() => workspaceStore.goalReveal?.n ?? 0);
	$effect(() => {
		const reveal = workspaceStore.goalReveal;
		if (!reveal || reveal.n === revealedGoal) return;
		revealedGoal = reveal.n;
		void tick().then(() => {
			railBodyEl
				?.querySelector(`[data-goal-lead="${CSS.escape(reveal.lead)}"]`)
				?.scrollIntoView({ block: 'nearest' });
		});
	});

	const canStartGoal = $derived(
		workspaceStore.goalsSupported ||
			workspaceStore.goalsSupportedOn(workspaceStore.activeMachineSlug)
	);

	function canStartGoalOnMachine(slug: string): boolean {
		if (!canStartGoal) return false;
		const answered = workspaceStore.goalsAnsweredOn?.(slug) ?? false;
		return !answered || workspaceStore.goalsSupportedOn(slug);
	}

	function openGoal(goal: Goal): void {
		closeMenus();
		clearHoverCard();
		workspaceStore.openGoal(goal.lead_thread_id, { machine: goal.machine });
		onSelect?.();
	}

	function startGoal(opts?: { groupId?: string; thread?: ThreadSummary; machine?: string }): void {
		closeMenus();
		clearHoverCard();
		workspaceStore.openStartGoalDialog(
			opts?.thread
				? { threadId: opts.thread.id, machine: opts.thread.machine }
				: { groupId: opts?.groupId, machine: opts?.machine }
		);
	}


	function canMoveGroup(groupId: string, delta: -1 | 1): boolean {
		const idx = menuGroups.findIndex((g) => g.id === groupId);
		if (idx < 0) return false;
		const targetIdx = idx + delta;
		if (targetIdx < 0 || targetIdx >= menuGroups.length) return false;
		return menuGroups[targetIdx].pinned === menuGroups[idx].pinned;
	}

	// Shelves for Most recent mode (also provides filtered Settled list across modes).
	// Settled workers of an active goal stay tied to that goal's overview/steps rather
	// than leaking into the machine's global Done shelf (DECISIONS I-2742).
	let activeOpenGoalLeadKeys = $derived.by(() => {
		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- derived return value, replaced on recompute
		const keys = new Set<string>();
		for (const item of activeRailGoals) {
			if (!item.goal.finished_at && item.state.kind !== 'closed') {
				keys.add(item.leadKey);
			}
		}
		return keys;
	});
	function isSettledActiveGoalWorker(t: ThreadSummary): boolean {
		if (!t.settled && t.bucket !== 'settled') return false;
		if (!t.goal_lead || t.goal_lead === t.id) return false;
		if (activeThreadKey && threadKeyOf(t) === activeThreadKey) return false;
		return activeOpenGoalLeadKeys.has(makeThreadKey(t.machine, t.goal_lead));
	}
	let topLevelThreads = $derived(
		workspaceStore.threads.filter(
			(t) => !isHiddenDelegatedSubagent(t) && !isSettledActiveGoalWorker(t)
		)
	);
	let recentShelves = $derived(buildRecentShelves(topLevelThreads, ''));

	// Exclude active goal threads from Recent open shelves since Goals render in the persistent Goals section above.
	let recentOpenShelves = $derived.by(() => {
		if (workspaceStore.railGroupMode !== 'recent' || activeGoalThreadKeys.size === 0) {
			return recentShelves;
		}
		const keep = (t: ThreadSummary) => !activeGoalThreadKeys.has(threadKeyOf(t));
		return {
			...recentShelves,
			pinned: recentShelves.pinned.filter(keep),
			active: recentShelves.active.filter(keep)
		};
	});

	let settledPage = $derived(
		paginateThreads(recentShelves.settled, settledLimit, activeThreadKey)
	);

	let activeSettledThread = $derived(
		!settledExpanded && activeThreadKey
			? recentShelves.settled.find((t) => threadKeyOf(t) === activeThreadKey)
			: undefined
	);

	// ---------- The list under a filter: one flat list, open and Done together ----------

	// A thread is also found by the names of the group and the goal it belongs to.
	let sectionNamesByKey = $derived.by<Record<string, string>>(() => {
		const names: Record<string, string> = {};
		const add = (key: string, name: string) => {
			names[key] = names[key] ? `${names[key]} ${name}` : name;
		};
		for (const group of orgState.groups) {
			for (const key of group.threadKeys) add(key, group.name);
		}
		for (const goal of workspaceStore.goals) {
			const name = workspaceStore.goalNameOf(goal);
			for (const id of goal.thread_ids) add(makeThreadKey(goal.machine, id), name);
		}
		return names;
	});

	function rankThreadForQuery(thread: ThreadSummary, query: string): RankedThread | null {
		const key = threadKeyOf(thread);
		// A goal's lead is listed under the goal's name, so that is its title here.
		const goal = goalByLeadKey.get(key);
		const own = matchThreadQuery(
			goal ? { ...thread, title: workspaceStore.goalNameOf(goal) } : thread,
			query,
			{
				groupName: sectionNamesByKey[key],
				editedFiles: workspaceThreadCache.getDigest(thread.machine, thread.id)?.edited_files
			}
		);
		if (own.matched) return { thread, score: own.score, fileHint: own.fileHint };
		// Found through a subagent, which shows under this row.
		return visibleChildrenForParent(key).length > 0 ? { thread, score: 0 } : null;
	}

	interface TitleHit {
		key: string;
		thread: ThreadSummary;
		fileHint?: string;
	}

	// The order holds for as long as one query is on screen, so a thread that starts or
	// finishes work changes its mark and not its place. Not state: only the list reads it.
	let frozenQuery = '';
	let frozenKeys: string[] = [];
	let flatTitleHits = $derived.by<TitleHit[]>(() => {
		if (!trimmedQuery) {
			frozenQuery = '';
			frozenKeys = [];
			return [];
		}
		const ranked: RankedThread[] = [];
		for (const t of workspaceStore.threads) {
			if (isHiddenDelegatedSubagent(t)) continue;
			const hit = rankThreadForQuery(t, trimmedQuery);
			if (hit) ranked.push(hit);
		}
		ranked.sort(compareThreadMatches);
		frozenKeys = mergeFrozenOrder(
			frozenQuery === trimmedQuery ? frozenKeys : [],
			ranked.map((r) => threadKeyOf(r.thread)),
			(key) => threadByKey.has(key)
		);
		frozenQuery = trimmedQuery;
		const hints: Record<string, string | undefined> = {};
		for (const r of ranked) hints[threadKeyOf(r.thread)] = r.fileHint;
		return frozenKeys.map((key) => ({
			key,
			thread: threadByKey.get(key)!,
			fileHint: hints[key]
		}));
	});

	let allTitleHitsFor = $state('');
	let visibleTitleHits = $derived(
		allTitleHitsFor === trimmedQuery ? flatTitleHits : flatTitleHits.slice(0, TITLE_HITS_SHOWN)
	);

	let quietContentHits = $derived.by<ContentHit[]>(() => {
		if (!contentResult || contentResult.query !== typedQuery) return [];
		const listed: Record<string, true> = {};
		for (const hit of flatTitleHits) {
			listed[hit.key] = true;
			for (const sub of visibleChildrenForParent(hit.key)) listed[threadKeyOf(sub)] = true;
		}
		return contentResult.hits.filter((hit) => !listed[threadKeyOf(hit.thread)]);
	});
	let allContentHitsFor = $state('');
	let visibleContentHits = $derived(
		allContentHitsFor === trimmedQuery
			? quietContentHits
			: quietContentHits.slice(0, CONTENT_HITS_SHOWN)
	);

	let noSearchHits = $derived(
		flatTitleHits.length === 0 && quietContentHits.length === 0 && !contentSearchLoading
	);

	/** What the row under the list offers: the first action is the one Enter runs. */
	let searchFoot = $derived.by<'find' | 'search' | 'answered' | null>(() => {
		if (!trimmedQuery || bulk.active || finderRun?.looking) return null;
		if (finderRun) return 'answered';
		if (queryWordCount >= 4) return 'find';
		if (!noSearchHits || trimmedQuery.length < 2) return null;
		return queryWordCount === 1 ? 'search' : 'find';
	});

	function restingLabelOf(thread: ThreadSummary): RestingHitLabel | null {
		const machine = machineBySlug(thread.machine);
		const state = machine ? classifyRestingState(machine) : null;
		return state === 'frozen'
			? 'Frozen'
			: state === 'paused'
				? 'Paused'
				: state === 'stopped'
					? 'Stopped'
					: null;
	}

	// Ordered list of navigable tree nodes for keyboard traversal & focus recovery
	let navNodes = $derived.by<SidebarNavNode[]>(() => {
		const nodes: SidebarNavNode[] = [];
		const pushChildren = (
			parentKey: string,
			parentId: string,
			allowChipCollapse = true
		) => {
			const part = subthreadPartitionFor(parentKey, allowChipCollapse);
			if (part.collapsed) return;
			for (const t of part.visible) {
				const key = threadKeyOf(t);
				nodes.push({ id: `thread:${key}`, kind: 'thread', parentId, threadKey: key });
			}
		};
		const pushThread = (t: ThreadSummary, parentId?: string) => {
			const key = threadKeyOf(t);
			const subCount = trimmedQuery ? 0 : (childrenByParent[key]?.length ?? 0);
			const expanded = subCount > 0 ? !subthreadPartitionFor(key).collapsed : undefined;
			nodes.push({
				id: `thread:${key}`,
				kind: 'thread',
				parentId,
				threadKey: key,
				expandable: subCount > 0 ? true : undefined,
				expanded
			});
			pushChildren(key, `thread:${key}`);
		};
		if (trimmedQuery) {
			if (finderRowsShown) {
				for (const row of finderRun?.found ?? []) {
					nodes.push({ id: `found:${threadKeyOf(row.thread)}`, kind: 'search-hit' });
				}
			} else {
				for (const hit of visibleTitleHits) pushThread(hit.thread);
				for (const hit of visibleContentHits) {
					nodes.push({ id: `hit:${threadKeyOf(hit.thread)}`, kind: 'search-hit' });
				}
			}
			for (const apr of orphanApprovals) {
				nodes.push({ id: `approval:${apr.id}`, kind: 'approval' });
			}
			return nodes;
		}
		for (const apr of orphanApprovals) {
			nodes.push({ id: `approval:${apr.id}`, kind: 'approval' });
		}

		if (showGoalsBar) {
			nodes.push({ id: 'goals:all', kind: 'goals-entry' });
			if (workspaceStore.railGroupMode !== 'groups') {
				for (const item of activeRailGoals) {
					const headerId = `goal:${item.leadKey}`;
					nodes.push({
						id: headerId,
						kind: 'goal-header',
						expandable: item.hasRows,
						expanded: !item.collapsed,
						groupId: item.group?.id
					});
					if (!item.collapsed) {
						pushChildren(item.leadKey, headerId, false);
						const shown = goalUiState.getGoalFoldOpen(item.foldKey)
							? [...item.rows, ...item.folded]
							: item.rows;
						for (const t of shown) {
							pushThread(t, headerId);
						}
					}
				}
			}
		}

		if (workspaceStore.railGroupMode === 'machine') {
			for (const m of activeMachines) {
				const slice = visibleThreadsForMachine(m.slug);
				const collapsed = workspaceStore.isMachineCollapsed(m.slug);
				const headerId = `machine:${m.slug}`;
				nodes.push({
					id: headerId,
					kind: 'machine-header',
					expandable: slice.totalCount > 0,
					expanded: !collapsed
				});
				if (!collapsed && slice.totalCount > 0) {
					for (const t of slice.visible) {
						pushThread(t, headerId);
					}
				}
			}
			if (stoppedMachines.length > 0) {
				nodes.push({
					id: 'shelf:stopped',
					kind: 'shelf-header',
					expandable: true,
					expanded: stoppedOpen
				});
				if (stoppedOpen) {
					for (const m of stoppedMachines) {
						nodes.push({
							id: `machine:${m.slug}`,
							kind: 'machine-header',
							parentId: 'shelf:stopped',
							expandable: false,
							expanded: false
						});
					}
				}
			}
		} else if (workspaceStore.railGroupMode === 'groups') {
			for (const sec of goalSections) {
				const collapsed = sec.group.collapsed;
				const headerId = `group:${sec.group.id}`;
				nodes.push({
					id: headerId,
					kind: 'group-header',
					expandable: sec.rows.length + sec.folded.length + sec.leadChildren > 0,
					expanded: !collapsed,
					groupId: sec.group.id
				});
				if (!collapsed) {
					if (sec.leadKey) pushChildren(sec.leadKey, headerId, false);
					const shown = goalUiState.getGoalFoldOpen(sec.group.id)
						? [...sec.rows, ...sec.folded]
						: sec.rows;
					for (const t of shown) {
						pushThread(t, headerId);
					}
				}
			}
			for (const t of groupsView.ungrouped) {
				pushThread(t);
			}
		} else {
			for (const t of recentOpenShelves.pinned) {
				pushThread(t);
			}
			for (const t of recentOpenShelves.active) {
				pushThread(t);
			}
		}

		if (recentShelves.settled.length > 0) {
			nodes.push({
				id: 'shelf:settled',
				kind: 'shelf-header',
				expandable: true,
				expanded: settledExpanded
			});
			if (settledExpanded) {
				for (const t of settledPage.visible) {
					pushThread(t, 'shelf:settled');
				}
			} else if (activeSettledThread) {
				pushThread(activeSettledThread, 'shelf:settled');
			}
		}
		return nodes;
	});

	// ---------- Select mode (DECISIONS I-2632) ----------

	// Every thread the rail lists under the current filter, whether its section is open
	// or not. A thread on a machine that is not running stays out: its daemon cannot act.
	let bulkSelectable = $derived.by<ThreadSummary[]>(() => {
		if (trimmedQuery) {
			return flatTitleHits
				.map((hit) => hit.thread)
				.filter((t) => !workspaceStore.isThreadCachedResting(t));
		}
		const mode = workspaceStore.railGroupMode;
		const goalThreads = mode === 'groups' ? [] : activeRailGoals.flatMap((item) => item.threads);
		const open: ThreadSummary[] =
			mode === 'machine'
				? [...goalThreads, ...activeMachines.flatMap((m) => openThreadsForMachine(m.slug))]
				: mode === 'groups'
					? [...groupsView.sections.flatMap((sec) => sec.threads), ...groupsView.ungrouped]
					: [...goalThreads, ...recentOpenShelves.pinned, ...recentOpenShelves.active];
		const seen: Record<string, true> = {};
		const out: ThreadSummary[] = [];
		for (const t of [...open, ...recentShelves.settled]) {
			const key = threadKeyOf(t);
			if (seen[key] || workspaceStore.isThreadCachedResting(t)) continue;
			seen[key] = true;
			out.push(t);
		}
		return out;
	});

	// The selectable rows on screen, top to bottom, for Shift-click ranges.
	let bulkOrderedKeys = $derived.by<string[]>(() => {
		const allowed: Record<string, true> = {};
		for (const t of bulkSelectable) allowed[threadKeyOf(t)] = true;
		const seen: Record<string, true> = {};
		const out: string[] = [];
		for (const node of navNodes) {
			const key = node.threadKey;
			if (node.kind !== 'thread' || !key || !allowed[key] || seen[key]) continue;
			seen[key] = true;
			out.push(key);
		}
		return out;
	});

	const bulk = new ThreadBulkSelect({
		selectable: () => bulkSelectable,
		orderedKeys: () => bulkOrderedKeys,
		activeThreadKey: () => activeThreadKey,
		readOrg: () => freshOrg(),
		commitOrg: (next) => commitOrg(next),
		reveal: revealBulkSelection,
		onGroupCreated: (group) => {
			workspaceStore.railGroupMode = 'groups';
			beginRenameGroup(group);
		},
		onEnter: () => {
			closeMenus();
			clearHoverCard();
			renamingThreadKey = null;
			renamingGroupId = null;
		}
	});

	$effect(() => {
		bulk.prune();
	});

	/** Opens the sections that hide swept rows, so the sweep shows what it checked. */
	function revealBulkSelection(keys: readonly string[], kind: SweepKind): void {
		if (trimmedQuery) {
			allTitleHitsFor = trimmedQuery;
			return;
		}
		if (kind === 'done') {
			settledExpanded = true;
			settledLimit = Math.max(settledLimit, recentShelves.settled.length);
			return;
		}
		const swept: Record<string, true> = {};
		for (const key of keys) swept[key] = true;
		const mode = workspaceStore.railGroupMode;
		if (mode === 'machine') {
			let more = showMoreMachines;
			for (const m of activeMachines) {
				const all = openThreadsForMachine(m.slug);
				if (!all.some((t) => swept[threadKeyOf(t)])) continue;
				if (workspaceStore.isMachineCollapsed(m.slug)) {
					workspaceStore.setMachineCollapsed(m.slug, false);
				}
				if (all.length > MACHINE_THREAD_CAP && !more[m.slug]) {
					more = { ...more, [m.slug]: true };
				}
			}
			if (more !== showMoreMachines) showMoreMachines = more;
		} else if (mode === 'groups') {
			const current = freshOrg();
			let next = current;
			for (const g of current.groups) {
				if (g.collapsed && g.threadKeys.some((k) => swept[k])) {
					next = setGroupCollapsed(next, g.id, false);
				}
			}
			if (next !== current) commitOrg(next);
		}
	}

	// The strip opens above the list. Where the list has room to scroll, it scrolls by the
	// strip's height, so the row under the pointer stays under the pointer.
	let bulkStripWrapEl = $state<HTMLElement | null>(null);
	let bulkStripHeight = 0;
	$effect(() => {
		const on = bulk.active;
		const body = untrack(() => railBodyEl);
		if (on) {
			const h = untrack(() => bulkStripWrapEl)?.offsetHeight ?? 0;
			bulkStripHeight = h;
			if (body && h > 0) body.scrollTop += h;
		} else if (bulkStripHeight > 0) {
			if (body && body.scrollTop >= bulkStripHeight) body.scrollTop -= bulkStripHeight;
			bulkStripHeight = 0;
		}
	});

	function toggleSelectMode(): void {
		closeMenus();
		clearHoverCard();
		if (bulk.active) bulk.exit();
		else bulk.enter();
	}

	function handleThreadRowClick(
		e: MouseEvent,
		thread: ThreadSummary,
		selectable: boolean,
		underGoal = false,
		nested = false
	): void {
		if (renamingThreadKey === threadKeyOf(thread)) return;
		if (bulk.handleRowClick(e, threadKeyOf(thread), selectable)) {
			closeMenus();
			clearHoverCard();
			return;
		}
		// Alt-click opens any thread beside the one in the centre (mod-click selects rows).
		const openInSplit =
			isWorkspaceFeatureEnabled('nestedThreadSplit') &&
			((underGoal && Boolean(workspaceStore.activeGoal)) || nested || (e.altKey && !bulk.active));
		if (openInSplit && typeof workspaceStore.openSideThread === 'function') {
			closeMenus();
			clearHoverCard();
			// Alt-click asks for this thread beside the centre: it stays until closed.
			if (e.altKey) workspaceStore.openSideThread(thread.machine, thread.id, { pin: true });
			else workspaceStore.openSideThread(thread.machine, thread.id);
			return;
		}
		// A plain click on a plain row may be the first of a double-click, which keeps the tab.
		plainRowClick =
			!underGoal &&
			!nested &&
			!bulk.active &&
			e.button === 0 &&
			e.detail > 0 &&
			!e.altKey &&
			!e.metaKey &&
			!e.ctrlKey &&
			!e.shiftKey
				? { machine: thread.machine, threadId: thread.id, at: e.timeStamp, x: e.clientX, y: e.clientY }
				: null;
		handleSelectThread(thread);
	}

	// A double-click on a plain row keeps the thread's tab, as it does on the tab and on a file.
	// The first click selects the thread and the rail may move before the second lands, so the
	// second is told by its time and place, and is swallowed: it cannot open or fold what moved
	// under the pointer.
	let plainRowClick: RailClick | null = null;

	function handleRailClickCapture(e: MouseEvent): void {
		const first = plainRowClick;
		if (!first || e.button !== 0 || e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return;
		if (!railEl || !(e.target instanceof Node) || !railEl.contains(e.target)) return;
		if (!completesRailDoubleClick(first, e.timeStamp, e.clientX, e.clientY)) return;
		e.preventDefault();
		e.stopPropagation();
		if (!first.kept) deskTabs.enter(first.machine, first.threadId, { keep: true });
		plainRowClick = { ...first, at: e.timeStamp, kept: true };
	}

	/** The browser's own double-click follows the second click, on whatever row is there now. */
	function handleRailDblClickCapture(e: MouseEvent): void {
		const pair = plainRowClick;
		if (!pair?.kept || e.timeStamp - pair.at > RAIL_DOUBLE_MS) return;
		if (!railEl || !(e.target instanceof Node) || !railEl.contains(e.target)) return;
		e.preventDefault();
		e.stopPropagation();
	}

	function handleThreadRowDblClick(
		thread: ThreadSummary,
		underGoal = false,
		nested = false
	): void {
		if (
			!isWorkspaceFeatureEnabled('nestedThreadSplit') ||
			(!underGoal && !nested) ||
			bulk.active ||
			renamingThreadKey === threadKeyOf(thread)
		) {
			return;
		}
		handleSelectThread(thread);
	}

	// Keep previous/current nav node snapshots fresh for focus recovery.
	$effect(() => {
		const nextNodes = navNodes;
		if (!pendingRecoveryPrevNodes) {
			prevNavNodesSnapshot = currentNavNodesSnapshot;
		}
		currentNavNodesSnapshot = nextNodes;
	});

	// Single MutationObserver keyed only on railBodyEl; only recovers when the rail explicitly holds focus.
	$effect(() => {
		const container = railBodyEl;
		if (!container || typeof MutationObserver === 'undefined') return;
		let pendingRaf: number | null = null;

		const recoverIfNeeded = () => {
			pendingRaf = null;
			const prevSnapshot = pendingRecoveryPrevNodes ?? prevNavNodesSnapshot;
			pendingRecoveryPrevNodes = null;
			if (!railHasFocus || !lastFocusedNavId || !container) return;
			if (
				renamingThreadKey ||
				renamingGroupId ||
				creatingGroup ||
				pendingShutdownMachine ||
				pendingDeleteThread ||
				bulk.confirmingDelete
			) {
				return;
			}
			const activeEl = document.activeElement;
			if (activeEl instanceof HTMLElement && container.contains(activeEl)) return;
			if (activeEl !== document.body && activeEl !== null) {
				railHasFocus = false;
				return;
			}
			const targetId = resolveFocusRecovery(
				prevSnapshot,
				currentNavNodesSnapshot,
				lastFocusedNavId
			);
			if (targetId) {
				focusNavNode(targetId, { preventScroll: true });
			} else {
				railHasFocus = false;
			}
		};

		const observer = new MutationObserver(() => {
			if (!railHasFocus) return;
			const activeEl = document.activeElement;
			if (activeEl instanceof HTMLElement && container.contains(activeEl)) return;
			if (pendingRaf === null) {
				pendingRecoveryPrevNodes = prevNavNodesSnapshot;
			} else {
				cancelAnimationFrame(pendingRaf);
			}
			pendingRaf = requestAnimationFrame(recoverIfNeeded);
		});
		observer.observe(container, { childList: true, subtree: true });
		return () => {
			observer.disconnect();
			if (pendingRaf !== null) cancelAnimationFrame(pendingRaf);
			pendingRecoveryPrevNodes = null;
		};
	});

	function focusNavNode(nodeId: string, opts?: { preventScroll?: boolean }): void {
		if (!railBodyEl) return;
		const escaped =
			typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
				? CSS.escape(nodeId)
				: nodeId.replace(/"/g, '\\"');
		const target = railBodyEl.querySelector<HTMLElement>(`[data-nav-id="${escaped}"]`);
		if (target) {
			railHasFocus = true;
			lastFocusedNavId = nodeId;
			target.focus(opts?.preventScroll ? { preventScroll: true } : undefined);
		}
	}

	function handleRailBodyKeyDown(e: KeyboardEvent): void {
		if (e.altKey || e.ctrlKey || e.metaKey) return;
		if (
			renamingThreadKey ||
			renamingGroupId ||
			creatingGroup ||
			pendingShutdownMachine ||
			pendingDeleteThread ||
			bulk.confirmingDelete
		) {
			return;
		}
		if (
			e.target instanceof HTMLElement &&
			(e.target.tagName === 'INPUT' || e.target.tagName === 'TEXTAREA')
		) {
			return;
		}
		const targetEl =
			e.target instanceof HTMLElement ? e.target.closest<HTMLElement>('[data-nav-id]') : null;
		if (
			e.target instanceof HTMLElement &&
			e.target !== targetEl &&
			e.target.closest('button, a, input, textarea, select, [role="menu"]')
		) {
			return;
		}
		const currentId = targetEl?.dataset.navId ?? lastFocusedNavId;
		if (e.key === 'ArrowUp' && trimmedQuery && currentId === navNodes[0]?.id) {
			e.preventDefault();
			searchInputEl?.focus();
			return;
		}
		const action = resolveSidebarKeyAction(navNodes, currentId, e.key);
		if (action.type === 'none') return;

		e.preventDefault();
		clearHoverCard();
		if (action.type === 'focus') {
			focusNavNode(action.nodeId);
			return;
		}
		if (action.type === 'expand' || action.type === 'collapse') {
			const expand = action.type === 'expand';
			if (action.nodeId.startsWith('machine:')) {
				workspaceStore.setMachineCollapsed(action.nodeId.slice('machine:'.length), !expand);
			} else if (action.nodeId.startsWith('goal:')) {
				const leadKey = action.nodeId.slice('goal:'.length);
				const item = activeRailGoals.find((g) => g.leadKey === leadKey);
				if (item) setGoalCollapsed(item.group?.id, item.leadKey, !expand);
			} else if (action.nodeId.startsWith('group:')) {
				const gid = action.nodeId.slice('group:'.length);
				const current = freshOrg();
				const next = setGroupCollapsed(current, gid, !expand);
				if (next !== current) commitOrg(next);
			} else if (action.nodeId === 'shelf:settled') {
				settledExpanded = expand;
			} else if (action.nodeId === 'shelf:stopped') {
				stoppedExpanded = expand;
			} else if (action.nodeId.startsWith('thread:')) {
				const key = action.nodeId.slice('thread:'.length);
				if ((childrenByParent[key]?.length ?? 0) > 0) {
					setSubthreadsExpanded(key, expand);
				}
			}
			return;
		}
		if (action.type === 'open') {
			if (action.nodeId === 'goals:all') {
				closeMenus();
				clearHoverCard();
				workspaceStore.openGoalList();
				onSelect?.();
			} else if (action.nodeId.startsWith('hit:')) {
				const key = action.nodeId.slice('hit:'.length);
				const hit = visibleContentHits.find((h) => threadKeyOf(h.thread) === key);
				if (hit) openSearchHit(hit.thread, hit.match);
			} else if (action.nodeId.startsWith('found:')) {
				const key = action.nodeId.slice('found:'.length);
				const row = finderRun?.found.find((r) => threadKeyOf(r.thread) === key);
				if (row) openSearchHit(row.thread, null);
			} else if (action.nodeId.startsWith('goal:')) {
				const leadKey = action.nodeId.slice('goal:'.length);
				const item = activeRailGoals.find((g) => g.leadKey === leadKey);
				if (item) openGoal(item.goal);
			} else if (action.nodeId.startsWith('thread:')) {
				const key = action.nodeId.slice('thread:'.length);
				if (bulk.active) {
					bulk.toggle(key);
					return;
				}
				const t = workspaceStore.threads.find((item) => threadKeyOf(item) === key);
				if (t) handleSelectThread(t);
			} else if (action.nodeId.startsWith('machine:')) {
				const slug = action.nodeId.slice('machine:'.length);
				const m = machineBySlug(slug);
				if (m) handleMachineHeaderClick(m, visibleThreadsForMachine(slug).totalCount);
			} else if (action.nodeId.startsWith('group:')) {
				const gid = action.nodeId.slice('group:'.length);
				// On a goal row, Enter/Space opens the goal; ArrowRight/ArrowLeft fold workers (UX-13).
				const goalSec = goalSections.find((s) => s.group.id === gid);
				if (goalSec?.goal) {
					openGoal(goalSec.goal);
					return;
				}
				const current = freshOrg();
				const next = toggleGroupCollapsed(current, gid);
				if (next !== current) commitOrg(next);
			} else if (action.nodeId === 'shelf:settled') {
				settledExpanded = !settledExpanded;
			} else if (action.nodeId === 'shelf:stopped') {
				stoppedExpanded = !stoppedExpanded;
			} else if (action.nodeId.startsWith('approval:')) {
				const id = action.nodeId.slice('approval:'.length);
				const apr = orphanApprovals.find((a) => a.id === id);
				if (apr) handleOpenApproval(apr);
			}
			return;
		}
		if (action.type === 'rename') {
			if (bulk.active) return;
			if (action.threadKey) {
				const t = workspaceStore.threads.find((item) => threadKeyOf(item) === action.threadKey);
				if (t && !workspaceStore.isThreadCachedResting(t)) {
					beginRename(t);
				}
			} else if (action.groupId) {
				const g = orgState.groups.find((item) => item.id === action.groupId);
				if (g) beginRenameGroup(g);
			}
		}
	}

	function toggleSearch(): void {
		closeMenus();
		clearHoverCard();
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

	function handleSearchKeyDown(e: KeyboardEvent): void {
		// An input method uses these keys to choose a word.
		if (e.isComposing) return;
		const mod = e.metaKey || e.ctrlKey;
		if (e.key === 'ArrowDown' && navNodes.length > 0) {
			// In a description of more than one line, the caret goes down through it first.
			const el = searchInputEl;
			if (el && el.style.height && el.selectionEnd < el.value.length) return;
			e.preventDefault();
			focusNavNode(navNodes[0].id);
		} else if (e.key === 'Enter') {
			e.preventDefault();
			if (searchFoot === 'find') findByDescription();
			else if (searchFoot === 'search') {
				if (mod) findByDescription();
				else searchMessages();
			} else if (searchFoot === 'answered' && finderRowsShown) {
				focusNavNode(navNodes[0].id);
			}
		} else if (typedQuery && mod && e.shiftKey && e.key.toLowerCase() === 'f') {
			// The shortcut for searching every message takes the text along.
			e.preventDefault();
			e.stopPropagation();
			searchMessages();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			searchQuery = '';
			searchOpen = false;
			requestAnimationFrame(() => {
				filterToggleBtnEl?.focus({ preventScroll: true });
			});
		}
	}

	function handleThreadDragStart(e: DragEvent, key: string): void {
		e.stopPropagation();
		clearHoverCard();
		closeMenus();
		draggingGroupId = null;
		dragOverGroupDrop = null;
		const keys = bulk.active && bulk.isSelected(key) ? selectedOpenKeys(key) : [key];
		draggingThreadKeys = keys;
		dragOverGroupId = null;
		threadDrop = null;
		if (e.dataTransfer) {
			e.dataTransfer.effectAllowed = 'move';
			e.dataTransfer.setData('text/plain', key);
			e.dataTransfer.setData(THREAD_KEYS_DRAG_MIME, JSON.stringify(keys));
			if (keys.length > 1) setBundleDragImage(e, key, keys.length);
		}
	}

	/** The selected open threads in list order. The grabbed row is always among them. */
	function selectedOpenKeys(grabbedKey: string): string[] {
		const open: Record<string, true> = {};
		for (const t of bulkSelectable) {
			if (!t.settled) open[threadKeyOf(t)] = true;
		}
		const keys = bulkOrderedKeys.filter((k) => open[k] && bulk.isSelected(k));
		for (const t of bulkSelectable) {
			const k = threadKeyOf(t);
			if (open[k] && bulk.isSelected(k) && !keys.includes(k)) keys.push(k);
		}
		return keys.includes(grabbedKey) ? keys : [grabbedKey, ...keys];
	}

	// The picture under the pointer for a bundle: the grabbed row's title on a card, a second
	// card behind it, and the count. It sits inside .ws-root for one frame so it takes the theme.
	function setBundleDragImage(e: DragEvent, key: string, count: number): void {
		const transfer = e.dataTransfer;
		if (!transfer || typeof transfer.setDragImage !== 'function') return;
		const origin = e.currentTarget instanceof Element ? e.currentTarget : null;
		const host = origin?.closest('.ws-root') ?? document.body;
		const thread = workspaceStore.threads.find((t) => threadKeyOf(t) === key);

		const ghost = document.createElement('div');
		ghost.className = 'ws-bulk-drag-ghost';
		ghost.setAttribute('aria-hidden', 'true');
		const back = document.createElement('div');
		back.className = 'ws-bulk-drag-ghost-card ws-bulk-drag-ghost-card--back';
		const front = document.createElement('div');
		front.className = 'ws-bulk-drag-ghost-card';
		const title = document.createElement('span');
		title.className = 'ws-bulk-drag-ghost-title';
		title.textContent = thread?.title || 'Untitled thread';
		front.appendChild(title);
		const badge = document.createElement('span');
		badge.className = 'ws-bulk-drag-ghost-badge';
		badge.textContent = String(count);
		ghost.append(back, front, badge);

		host.appendChild(ghost);
		transfer.setDragImage(ghost, 20, 18);
		requestAnimationFrame(() => ghost.remove());
	}

	function handleThreadDragEnd(): void {
		draggingThreadKeys = [];
		dragOverGroupId = null;
		threadDrop = null;
		stopDragAutoScroll();
	}

	/** The keys a drop carries: the drag this rail started, else what the event holds. */
	function droppedThreadKeys(e: DragEvent): string[] {
		let keys: string[] = draggingThreadKeys;
		if (keys.length === 0) {
			const raw = e.dataTransfer?.getData(THREAD_KEYS_DRAG_MIME) ?? '';
			if (raw) {
				try {
					const parsed: unknown = JSON.parse(raw);
					if (Array.isArray(parsed)) keys = parsed.filter((k) => typeof k === 'string');
				} catch {
					keys = [];
				}
			}
		}
		if (keys.length === 0) {
			const plain = e.dataTransfer?.getData('text/plain')?.trim() ?? '';
			if (plain) keys = [plain];
		}
		return [...new Set(keys.filter((k) => k.includes(':')))];
	}

	function markGroupLanded(groupId: string): void {
		if (landedTimer) clearTimeout(landedTimer);
		recentlyLandedGroupId = groupId;
		landedTimer = setTimeout(() => {
			landedTimer = null;
			recentlyLandedGroupId = null;
		}, 450);
	}

	/** A row accepts a dropped thread when they share a list, or when the drop also moves it into a group. */
	function acceptsThreadDrop(list: ThreadSummary[] | undefined, targetKey: string): boolean {
		// A bundle has no place between rows; it lands on a group.
		if (!list || !draggingThreadKey || draggingThreadKey === targetKey) return false;
		if (workspaceStore.railGroupMode === 'groups') return true;
		return list.some((t) => threadKeyOf(t) === draggingThreadKey);
	}

	function handleThreadRowDragOver(
		e: DragEvent,
		targetKey: string,
		list: ThreadSummary[] | undefined
	): void {
		if (isGroupDragEvent(e) || !acceptsThreadDrop(list, targetKey)) return;
		e.preventDefault();
		if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
		const where = computeGroupDropPosition(e, e.currentTarget);
		if (threadDrop?.key !== targetKey || threadDrop.where !== where) {
			threadDrop = { key: targetKey, where };
		}
	}

	function handleThreadRowDragLeave(e: DragEvent, targetKey: string): void {
		const related = e.relatedTarget;
		if (related instanceof Node && e.currentTarget instanceof Node && e.currentTarget.contains(related)) {
			return;
		}
		if (threadDrop?.key === targetKey) threadDrop = null;
	}

	// Saves the dropped place (DECISIONS I-2621). The event still bubbles, so a
	// drop into another group's list also moves the thread into that group.
	function handleThreadRowDrop(
		e: DragEvent,
		targetKey: string,
		list: ThreadSummary[] | undefined
	): void {
		stopDragAutoScroll();
		const draggedKey = draggingThreadKey;
		const where =
			threadDrop?.key === targetKey ? threadDrop.where : computeGroupDropPosition(e, e.currentTarget);
		threadDrop = null;
		if (isGroupDragEvent(e) || !draggedKey || !acceptsThreadDrop(list, targetKey) || !list) return;
		e.preventDefault();
		const dragged = workspaceStore.threads.find((t) => threadKeyOf(t) === draggedKey);
		if (!dragged) return;
		const position = railPositionForDrop(list, draggedKey, targetKey, where);
		if (position === null) return;
		void workspaceStore.setThreadRailPosition(dragged, position);
	}

	function isGroupDragEvent(e: DragEvent): boolean {
		return Boolean(draggingGroupId || e.dataTransfer?.types.includes(GROUP_DRAG_MIME));
	}

	function computeGroupDropPosition(e: DragEvent, target: EventTarget | null): 'before' | 'after' {
		if (!(target instanceof Element)) return 'after';
		const rect = target.getBoundingClientRect();
		return e.clientY < rect.top + rect.height / 2 ? 'before' : 'after';
	}

	function handleGroupHeaderDragStart(e: DragEvent, groupId: string): void {
		if (e.target instanceof HTMLElement && e.target.closest('button, input, [role="menu"]')) {
			e.preventDefault();
			return;
		}
		e.stopPropagation();
		clearHoverCard();
		closeMenus();
		draggingThreadKeys = [];
		dragOverGroupId = null;
		draggingGroupId = groupId;
		dragOverGroupDrop = null;
		if (e.dataTransfer) {
			e.dataTransfer.effectAllowed = 'move';
			e.dataTransfer.setData(GROUP_DRAG_MIME, groupId);
		}
	}

	function handleGroupHeaderDragEnd(): void {
		draggingGroupId = null;
		dragOverGroupDrop = null;
		stopDragAutoScroll();
	}

	function handleGroupHeaderDrop(e: DragEvent, targetId: string): void {
		e.preventDefault();
		stopDragAutoScroll();
		const sourceId =
			draggingGroupId || e.dataTransfer?.getData(GROUP_DRAG_MIME)?.trim() || '';
		const position =
			dragOverGroupDrop?.id === targetId
				? dragOverGroupDrop.position
				: computeGroupDropPosition(e, e.currentTarget);
		draggingGroupId = null;
		dragOverGroupDrop = null;
		dragOverGroupId = null;
		if (!sourceId || sourceId === targetId || targetId === UNGROUPED_DROP_ID) return;
		const current = freshOrg();
		const next = reorderGroup(current, sourceId, targetId, position);
		if (next !== current) {
			commitOrg(next);
		}
	}

	function handleGroupDragOver(e: DragEvent, targetId: string): void {
		if (isGroupDragEvent(e)) {
			if (targetId === UNGROUPED_DROP_ID) return;
			if (draggingGroupId === targetId) {
				if (dragOverGroupDrop) dragOverGroupDrop = null;
				return;
			}
			e.preventDefault();
			if (e.dataTransfer) {
				e.dataTransfer.dropEffect = 'move';
			}
			if (dragOverGroupId) dragOverGroupId = null;
			const position = computeGroupDropPosition(e, e.currentTarget);
			if (dragOverGroupDrop?.id !== targetId || dragOverGroupDrop.position !== position) {
				dragOverGroupDrop = { id: targetId, position };
			}
			return;
		}
		const types = e.dataTransfer?.types;
		if (
			draggingThreadKeys.length === 0 &&
			!types?.includes(THREAD_KEYS_DRAG_MIME) &&
			!types?.includes('text/plain')
		) {
			return;
		}
		e.preventDefault();
		if (e.dataTransfer) {
			e.dataTransfer.dropEffect = 'move';
		}
		if (dragOverGroupId !== targetId) {
			dragOverGroupId = targetId;
		}
	}

	function handleGroupDragLeave(e: DragEvent, targetId: string): void {
		const related = e.relatedTarget;
		if (
			related instanceof Node &&
			e.currentTarget instanceof Node &&
			e.currentTarget.contains(related)
		) {
			return;
		}
		if (dragOverGroupId === targetId) {
			dragOverGroupId = null;
		}
		if (dragOverGroupDrop?.id === targetId) {
			dragOverGroupDrop = null;
		}
	}

	function handleGroupDrop(e: DragEvent, targetId: string): void {
		stopDragAutoScroll();
		if (isGroupDragEvent(e)) {
			if (targetId !== UNGROUPED_DROP_ID) {
				handleGroupHeaderDrop(e, targetId);
			}
			return;
		}
		e.preventDefault();
		const keys = droppedThreadKeys(e);
		draggingThreadKeys = [];
		dragOverGroupId = null;
		threadDrop = null;
		if (keys.length === 0) return;
		const fromSelection = bulk.active && keys.every((k) => bulk.isSelected(k));
		if (fromSelection && bulk.busy) return;

		const current = freshOrg();
		if (targetId === UNGROUPED_DROP_ID) {
			const grouped = keys.filter((k) => Boolean(findGroupForThread(current.groups, k)));
			if (grouped.length === 0) return;
			let next = current;
			for (const k of grouped) next = assignThreadToGroup(next, k, null);
			if (next === current) return;
			commitOrg(next);
			markGroupLanded(UNGROUPED_DROP_ID);
			toast(
				grouped.length === 1 ? 'Removed from group' : `Removed ${grouped.length} threads from groups`
			);
			if (fromSelection) bulk.exit();
			return;
		}

		const targetGroup = current.groups.find((g) => g.id === targetId);
		if (!targetGroup) return;
		const incoming = keys.filter((k) => !targetGroup.threadKeys.includes(k));
		if (incoming.length === 0) return;
		let next = current;
		for (const k of incoming) next = assignThreadToGroup(next, k, targetId);
		if (next === current) {
			toast.error(`${targetGroup.name} is full`);
			return;
		}
		const members = next.groups.find((g) => g.id === targetId)?.threadKeys ?? [];
		const moved = incoming.filter((k) => members.includes(k)).length;
		const left = incoming.length - moved;
		if (targetGroup.collapsed) next = setGroupCollapsed(next, targetId, false);
		commitOrg(next);
		markGroupLanded(targetId);
		if (left > 0) {
			toast.error(
				`${targetGroup.name} is full. ${left === 1 ? '1 thread' : `${left} threads`} stayed where ${left === 1 ? 'it was' : 'they were'}.`
			);
		} else {
			toast(
				moved === 1 ? `Moved to ${targetGroup.name}` : `Moved ${moved} threads to ${targetGroup.name}`
			);
		}
		if (fromSelection) bulk.exit();
	}

	function handleMoveThreadToGroup(threadKey: string, targetGroupId: string | null): void {
		const current = freshOrg();
		const currentGroup = findGroupForThread(current.groups, threadKey);
		const next = assignThreadToGroup(current, threadKey, targetGroupId);
		closeMenus();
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

	function clearHoverCard(): void {
		if (hoverTimer) {
			clearTimeout(hoverTimer);
			hoverTimer = null;
		}
		hoveredThreadKey = null;
		hoveredAnchorRect = null;
	}

	function scheduleHoverCard(thread: ThreadSummary, node: HTMLElement): void {
		if (openThreadMenu || openMachineMenu || openGroupMenu || optionsMenuOpen) return;
		if (typeof window !== 'undefined' && window.matchMedia('(hover: none)').matches) return;
		if (hoverTimer) clearTimeout(hoverTimer);
		const key = threadKeyOf(thread);
		const rect = node.getBoundingClientRect();
		const snapshot = {
			top: rect.top,
			left: rect.left,
			right: rect.right,
			bottom: rect.bottom,
			height: rect.height
		};
		hoverTimer = setTimeout(() => {
			hoverTimer = null;
			hoveredThreadKey = key;
			hoveredAnchorRect = snapshot;
		}, HOVER_OPEN_DELAY_MS);
	}

	let hoveredThreadStatus = $derived(
		hoveredThread ? resolveThreadStatus(hoveredThread, statusCtx) : undefined
	);
	let hoveredThreadMachine = $derived(
		hoveredThread ? machineBySlug(hoveredThread.machine) : undefined
	);
	let hoveredThreadGroup = $derived(
		hoveredThread ? findGroupForThread(orgState.groups, threadKeyOf(hoveredThread))?.name ?? '' : ''
	);
	let hoveredThreadTerminals = $derived(
		hoveredThread && hoveredThread.machine === workspaceStore.activeMachineSlug
			? workspaceStore.terminals.length
			: 0
	);
	let hoveredParentTitle = $derived.by(() => {
		if (!hoveredThread?.is_subagent || !hoveredThread.parent_thread_id) return '';
		const p = threadByKey.get(makeThreadKey(hoveredThread.machine, hoveredThread.parent_thread_id));
		return p?.title || 'Parent thread';
	});
	let hoveredSubagentSummary = $derived.by(() => {
		if (!hoveredThread || hoveredThread.is_subagent) return '';
		const subs = childrenByParent[threadKeyOf(hoveredThread)] ?? [];
		if (subs.length === 0) return '';
		const working = subs.filter((s) => s.status === 'working' || s.bucket === 'active').length;
		const base = `${subs.length} ${subs.length === 1 ? 'subagent' : 'subagents'}`;
		return working > 0 ? `${base} · ${working} working` : base;
	});

	function cycleTheme(): void {
		const order: readonly ThemeChoice[] = ['system', 'light', 'dark'];
		const next = order[(order.indexOf(theme.choice) + 1) % order.length];
		setTheme(next);
	}

	function closeMenus(): void {
		optionsMenuOpen = false;
		openMachineMenu = null;
		openThreadMenu = null;
		openGroupMenu = null;
	}

	function handleWindowPointerDown(e: PointerEvent): void {
		if (railBodyEl && e.target instanceof Node && !railBodyEl.contains(e.target)) {
			railHasFocus = false;
		}
	}

	function handleWindowClick(e: MouseEvent): void {
		clearHoverCard();
		if (!optionsMenuOpen && !openMachineMenu && !openThreadMenu && !openGroupMenu) return;
		if (!(e.target instanceof Element)) {
			closeMenus();
			return;
		}
		if (
			e.target.closest('.rail-menu-anchor') ||
			e.target.closest('.rail-options-anchor') ||
			e.target.closest('.rail-pop')
		) {
			return;
		}
		closeMenus();
	}

	$effect(() => {
		if (typeof window === 'undefined') return;
		const hasActiveOverlay = Boolean(
			renamingThreadKey ||
				renamingGroupId ||
				creatingGroup ||
				optionsMenuOpen ||
				openMachineMenu ||
				openThreadMenu ||
				openGroupMenu ||
				showSearchBar ||
				bulk.active
		);
		if (!hasActiveOverlay) return;
		const onCaptureEscape = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			clearHoverCard();
			if (renamingThreadKey) {
				e.preventDefault();
				e.stopImmediatePropagation();
				renamingThreadKey = null;
				return;
			}
			if (renamingGroupId) {
				e.preventDefault();
				e.stopImmediatePropagation();
				renamingGroupId = null;
				return;
			}
			if (creatingGroup) {
				e.preventDefault();
				e.stopImmediatePropagation();
				creatingGroup = false;
				newGroupDraft = '';
				return;
			}
			if (optionsMenuOpen || openMachineMenu || openThreadMenu || openGroupMenu) {
				e.preventDefault();
				e.stopImmediatePropagation();
				closeMenus();
				return;
			}
			// Select mode ends on Escape, after anything open above it: a dialog or the
			// command palette keeps the key, and the filter field clears itself first.
			if (bulk.active && e.target !== searchInputEl) {
				if (workspaceStore.paletteOpen || document.querySelector('dialog[open]')) return;
				if (bulk.handleEscape()) {
					e.preventDefault();
					e.stopImmediatePropagation();
				}
				return;
			}
			if (showSearchBar && railEl && e.target instanceof Node && railEl.contains(e.target)) {
				e.preventDefault();
				e.stopImmediatePropagation();
				searchQuery = '';
				searchOpen = false;
				requestAnimationFrame(() => {
					filterToggleBtnEl?.focus({ preventScroll: true });
				});
			}
		};
		window.addEventListener('keydown', onCaptureEscape, true);
		return () => {
			window.removeEventListener('keydown', onCaptureEscape, true);
		};
	});

	function setOrgMode(mode: RailGroupMode): void {
		closeMenus();
		clearHoverCard();
		workspaceStore.railGroupMode = mode;
	}

	function startCreateGroup(): void {
		closeMenus();
		clearHoverCard();
		workspaceStore.railGroupMode = 'groups';
		creatingGroup = true;
		newGroupDraft = '';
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

	function beginRenameGroup(group: ThreadGroup): void {
		closeMenus();
		clearHoverCard();
		renamingGroupId = group.id;
		const goal = goalForGroup(group, workspaceStore.goals);
		renameDraft = goal ? workspaceStore.goalNameOf(goal) : group.name;
	}

	function commitRenameGroup(group: ThreadGroup): void {
		const trimmed = renameDraft.trim();
		renamingGroupId = null;
		if (!trimmed) return;
		// A goal has one name: its group and its lead's thread take it together.
		const goal = goalForGroup(group, workspaceStore.goals);
		if (goal) {
			if (trimmed === workspaceStore.goalNameOf(goal) && trimmed === group.name) return;
			void workspaceStore
				.renameGoal(goal.lead_thread_id, trimmed, { machine: goal.machine })
				.catch((err) => toast.error(formatWorkspaceError(err, 'The goal was not renamed. Try again.')));
			return;
		}
		if (trimmed === group.name) return;
		const current = freshOrg();
		const next = renameGroup(current, group.id, trimmed);
		if (next !== current) commitOrg(next);
	}

	async function settleGroupThreads(group: ThreadGroup): Promise<void> {
		closeMenus();
		clearHoverCard();
		const members = allOpenThreads.filter(
			(t) => group.threadKeys.includes(threadKeyOf(t)) && !workspaceStore.isThreadCachedResting(t)
		);
		await settleThreadsInBulk(members.map((t) => ({ machine: t.machine, id: t.id })));
	}

	function handleUngroup(group: ThreadGroup): void {
		closeMenus();
		const current = freshOrg();
		const next = ungroupGroup(current, group.id);
		if (next !== current) commitOrg(next);
	}

	function handleCreateGroupWithThread(thread: ThreadSummary): void {
		closeMenus();
		const baseName = thread.branch && thread.branch !== 'main' && thread.branch !== 'master'
			? thread.branch
			: thread.machine;
		const current = freshOrg();
		const res = createGroup(current, baseName, [threadKeyOf(thread)]);
		if (!res.group) {
			toast.error('Group limit reached');
			return;
		}
		commitOrg(res.state);
		workspaceStore.railGroupMode = 'groups';
		beginRenameGroup(res.group);
	}

	function anchorRowAfterUpdate(navId: string): void {
		const body = railBodyEl;
		if (!body) return;
		const escaped =
			typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
				? CSS.escape(navId)
				: navId.replace(/"/g, '\\"');
		const rowEl = body.querySelector<HTMLElement>(`[data-nav-id="${escaped}"]`);
		if (!rowEl) return;
		const beforeTop = rowEl.getBoundingClientRect().top;
		void tick().then(() => {
			if (!railBodyEl) return;
			const afterEl = railBodyEl.querySelector<HTMLElement>(`[data-nav-id="${escaped}"]`);
			if (!afterEl) return;
			const delta = afterEl.getBoundingClientRect().top - beforeTop;
			if (Math.abs(delta) > 1) {
				railBodyEl.scrollTop = Math.max(0, railBodyEl.scrollTop + delta);
			}
		});
	}

	// A pointer that rests on a row is likely to click it.
	let prefetchTimer: ReturnType<typeof setTimeout> | undefined;
	function schedulePrefetch(thread: ThreadSummary): void {
		clearTimeout(prefetchTimer);
		prefetchTimer = setTimeout(() => workspaceStore.prefetchThread(thread.machine, thread.id), 65);
	}

	function handleSelectThread(thread: ThreadSummary): void {
		if (renamingThreadKey === threadKeyOf(thread)) return;
		closeMenus();
		clearHoverCard();
		const current = freshOrg();
		const key = threadKeyOf(thread);
		anchorRowAfterUpdate(`thread:${key}`);
		const nowMs = Date.now();
		const prevVisited = current.visitedAt[key];
		const updatedMs = thread.updated_at ? Date.parse(thread.updated_at) : NaN;
		const subs = childrenByParent[key];
		const hasUnseenSub = Boolean(
			subs?.some((sub) => {
				if (workspaceStore.isThreadCachedResting(sub)) return false;
				if (sub.status === 'working' || sub.status === 'needs_you' || sub.bucket === 'needs_you') {
					return false;
				}
				const subKey = threadKeyOf(sub);
				const subVisited = current.visitedAt[subKey];
				const subUpdated = sub.updated_at ? Date.parse(sub.updated_at) : NaN;
				return (
					subKey in current.completedUnseenAt ||
					subVisited === undefined ||
					(Number.isFinite(subUpdated) && subUpdated > subVisited)
				);
			})
		);
		const needsRemoteSync =
			key in current.completedUnseenAt ||
			hasUnseenSub ||
			prevVisited === undefined ||
			(Number.isFinite(updatedMs) && updatedMs > prevVisited);
		let next = markThreadVisited(current, key, nowMs, thread.updated_at);
		next = syncVisitedSubagentsForParent(next, key, subs, nowMs, (t) =>
			workspaceStore.isThreadCachedResting(t)
		);
		if (next !== current) {
			commitOrg(next, needsRemoteSync ? 'passive' : 'local_only');
		}
		if (subthreadFoldOverride[key] === 'collapsed') {
			const nextOv = { ...subthreadFoldOverride };
			delete nextOv[key];
			subthreadFoldOverride = nextOv;
		}
		void workspaceStore.selectThread(thread.machine, thread.id);
		onSelect?.();
	}

	function handleNewThread(machineSlug?: string): void {
		closeMenus();
		clearHoverCard();
		if (machineSlug) {
			workspaceStore.setMachineCollapsed(machineSlug, false);
		}
		workspaceStore.startDraftThread(machineSlug);
		onSelect?.();
	}

	function handleNewThreadInGroup(group: ThreadGroup, groupThreads: ThreadSummary[]): void {
		closeMenus();
		clearHoverCard();
		if (group.collapsed) {
			const current = freshOrg();
			const next = setGroupCollapsed(current, group.id, false);
			if (next !== current) commitOrg(next);
		}
		const targetMachine =
			groupThreads.find((t) => workspaceStore.machines.some((m) => m.slug === t.machine))?.machine ||
			workspaceStore.activeMachineSlug ||
			workspaceStore.machines[0]?.slug;
		if (targetMachine) {
			workspaceStore.setMachineCollapsed(targetMachine, false);
		}
		workspaceStore.startDraftThread(targetMachine, { groupId: group.id });
		onSelect?.();
	}

	function handleInspectMachine(slug: string): void {
		closeMenus();
		void workspaceStore.selectMachine(slug).then(() => {
			workspaceStore.machineInspectorTab = 'overview';
			workspaceStore.openInspector('machine');
		});
		onSelect?.();
	}

	function handleOpenPreview(slug: string): void {
		closeMenus();
		void workspaceStore.selectMachine(slug).then(() => {
			workspaceStore.openInspector('preview');
		});
		onSelect?.();
	}

	function handleCopySsh(slug: string): void {
		closeMenus();
		if (typeof navigator === 'undefined' || !navigator.clipboard || !slug) return;
		void navigator.clipboard.writeText(`repose ssh ${slug}`).then(() => {
			toast('SSH command copied');
		});
	}

	function handleOpenApproval(apr: PendingApproval): void {
		closeMenus();
		void workspaceStore.openMachineAccess(apr.machine);
		onSelect?.();
	}

	function handleMachineHeaderClick(machine: Machine, threadCount: number): void {
		clearHoverCard();
		if (threadCount === 0) {
			closeMenus();
			void workspaceStore.selectMachine(machine.slug);
			onSelect?.();
			return;
		}
		workspaceStore.toggleMachineCollapsed(machine.slug);
	}

	async function handleMachineLifecycle(m: Machine, action: LifecycleAction): Promise<void> {
		closeMenus();
		const words = machineWakeWords(m);
		try {
			await workspaceStore.runLifecycle(m.slug, action);
			const verb =
				action === 'wake'
					? words.done
					: action === 'start'
						? 'Started'
						: action === 'pause'
							? 'Paused'
							: action === 'stop'
								? 'Shut down'
								: 'Frozen';
			toast(`${m.slug}: ${verb}`);
		} catch (err) {
			toast.error(formatWorkspaceError(err, `Could not update ${m.slug}`));
		}
	}

	function requestShutdownMachine(m: Machine): void {
		closeMenus();
		clearHoverCard();
		pendingShutdownMachine = m;
	}

	async function executeShutdownMachine(): Promise<void> {
		const target = pendingShutdownMachine;
		if (!target || busyShutdown) return;
		busyShutdown = true;
		try {
			await handleMachineLifecycle(target, 'stop');
		} finally {
			busyShutdown = false;
			pendingShutdownMachine = null;
		}
	}

	function beginRename(thread: ThreadSummary): void {
		closeMenus();
		clearHoverCard();
		renamingThreadKey = threadKeyOf(thread);
		renameDraft = thread.title || '';
	}

	async function commitRename(thread: ThreadSummary): Promise<void> {
		const trimmed = renameDraft.trim();
		renamingThreadKey = null;
		if (!trimmed || trimmed === thread.title) return;
		try {
			await workspaceStore.renameThread(trimmed, thread.machine, thread.id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Rename failed');
		}
	}

	async function regenerateTitle(thread: ThreadSummary): Promise<void> {
		closeMenus();
		try {
			await workspaceStore.regenerateThreadTitle(thread.machine, thread.id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not regenerate title');
		}
	}

	function toggleSubscribed(thread: ThreadSummary): void {
		closeMenus();
		clearHoverCard();
		void workspaceStore.toggleThreadSubscribed(thread);
	}

	function togglePin(thread: ThreadSummary): void {
		closeMenus();
		clearHoverCard();
		void workspaceStore.updateThreadSettings(
			{ pinned: !thread.pinned },
			thread.machine,
			thread.id
		);
	}

	function toggleSettle(thread: ThreadSummary): void {
		closeMenus();
		clearHoverCard();
		void workspaceStore.settleThread(thread.machine, thread.id, !thread.settled);
	}

	function requestDeleteThread(thread: ThreadSummary): void {
		closeMenus();
		clearHoverCard();
		pendingDeleteThread = thread;
	}

	async function executeDeleteThread(): Promise<void> {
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

	function toggleShowMore(slug: string): void {
		showMoreMachines = { ...showMoreMachines, [slug]: !showMoreMachines[slug] };
	}

	function autofocusInput(node: HTMLInputElement): void {
		requestAnimationFrame(() => {
			node.focus();
			node.select();
		});
	}
	// Right-click menus (contextMenu.svelte.ts). A builder runs at the click,
	// closes the rail's own "..." menus first, and calls the handlers above, so a
	// row here does what the same row of the "..." menu does.

	function moveToGroupRows(
		currentGroupId: string | undefined,
		onMove: (groupId: string | null) => void,
		onNew: () => void,
		showRemove: boolean,
		disabled = false
	): ContextMenuInput {
		return {
			type: 'submenu',
			id: 'move-to-group',
			label: 'Move to group',
			icon: 'folder-input',
			disabled,
			items: [
				...menuGroups.map(
					(grp): ContextMenuInput => ({
						type: 'item',
						id: `group-${grp.id}`,
						label: groupDisplayName(grp),
						checked: currentGroupId === grp.id,
						run: () => onMove(grp.id)
					})
				),
				SEPARATOR,
				// The groups are checked rows, so no row here has an icon: one column, one meaning.
				showRemove && {
					type: 'item',
					id: 'remove-from-group',
					label: 'Remove from group',
					run: () => onMove(null)
				},
				{ type: 'item', id: 'new-group', label: 'New group', run: onNew }
			]
		};
	}

	/** Select mode: the menu acts on the checked rows. A right-click on an unchecked row checks it first. */
	function bulkContextMenu(key: string): ContextMenuInput[] | null {
		const selectable = bulkSelectable.some((t) => threadKeyOf(t) === key);
		if (selectable && !bulk.isSelected(key)) bulk.toggle(key);
		const count = bulk.count;
		if (count === 0) return null;
		const busy = bulk.busy !== null;
		const reopen = bulk.settleAction === 'reopen';
		return [
			{ type: 'header', label: `${count} selected` },
			{
				type: 'item',
				id: 'bulk-settle',
				label: reopen ? 'Reopen' : 'Mark done',
				icon: reopen ? 'undo' : 'check',
				disabled: busy,
				run: () => bulk.settleSelected()
			},
			moveToGroupRows(
				undefined,
				(groupId) => bulk.moveToGroup(groupId),
				() => bulk.createGroupFromSelection(),
				bulk.anyGrouped,
				busy
			),
			SEPARATOR,
			{
				type: 'item',
				id: 'bulk-deselect',
				label: 'Deselect',
				icon: 'minus',
				disabled: busy,
				run: () => bulk.clear()
			},
			{
				type: 'item',
				id: 'bulk-cancel',
				label: 'Cancel',
				icon: 'x',
				disabled: busy,
				run: () => bulk.exit()
			},
			{
				type: 'item',
				id: 'bulk-delete',
				label: 'Delete',
				icon: 'trash',
				danger: true,
				disabled: busy,
				run: () => bulk.requestDelete()
			}
		];
	}

	function threadContextMenu(
		thread: ThreadSummary,
		opts: { nested?: boolean }
	): ContextMenuInput[] | 'native' | null {
		closeMenus();
		clearHoverCard();
		const key = threadKeyOf(thread);
		// The rename field keeps the browser's menu; the rest of the row has none while it shows.
		if (renamingThreadKey === key) return null;
		const nested = Boolean(opts.nested);
		const resting = workspaceStore.isThreadCachedResting(thread);
		// A bulk action is running: every row of the selection's menu is off, and the rail's own
		// menu must not answer in its place (New thread, Group by) while the rows hold still.
		if (bulk.active && bulk.busy) return 'native';
		if (bulk.active) return resting ? null : bulkContextMenu(key);

		const currentGroup = findGroupForThread(orgState.groups, key);
		const moveToGroup =
			!nested &&
			moveToGroupRows(
				currentGroup?.id,
				(groupId) => handleMoveThreadToGroup(key, groupId),
				() => handleCreateGroupWithThread(thread),
				Boolean(currentGroup)
			);
		const openParent: ContextMenuInput = nested &&
			Boolean(thread.parent_thread_id) && {
				type: 'item',
				id: 'open-parent',
				label: 'Open parent thread',
				icon: 'arrow-up',
				run: () => openParentOfSubagent(thread)
			};

		if (resting) {
			return menuOrNull([
				{
					type: 'item',
					id: 'wake-open',
					label: `${machineWakeWords(machineBySlug(thread.machine)).verb} & open`,
					icon: 'play',
					run: () => handleSelectThread(thread)
				},
				openParent,
				moveToGroup
			]);
		}

		const isCentre =
			thread.machine === workspaceStore.activeMachineSlug &&
			thread.id === workspaceStore.activeThreadId;
		const regenerating = workspaceStore.isRegeneratingTitle(thread.machine, thread.id);
		const idleChildCount = nested ? 0 : idleSubagentsOf(key).length;
		const threadGoal = workspaceStore.goalFor(thread.id);
		return [
			isWorkspaceFeatureEnabled('nestedThreadSplit') &&
				!isCentre && {
					type: 'item',
					id: 'open-split',
					label: 'Open in split',
					icon: 'thread-side',
					run: () => workspaceStore.openSideThread(thread.machine, thread.id, { pin: true })
				},
			openParent,
			!nested && {
				type: 'item',
				id: 'select',
				label: 'Select',
				icon: 'check-square',
				run: () => bulk.enter(key)
			},
			SEPARATOR,
			{
				type: 'item',
				id: 'rename',
				label: 'Rename',
				icon: 'rename',
				shortcut: 'F2',
				run: () => beginRename(thread)
			},
			(thread.turn_count ?? 0) > 0 && {
				type: 'item',
				id: 'retitle',
				label: 'Regenerate title',
				icon: 'refresh',
				disabled: regenerating,
				run: () => regenerateTitle(thread)
			},
			!nested && {
				type: 'item',
				id: 'pin',
				label: thread.pinned ? 'Unpin' : 'Pin',
				icon: 'pin',
				run: () => togglePin(thread)
			},
			{
				type: 'item',
				id: 'subscribe',
				label: thread.subscribed ? 'Unsubscribe' : 'Subscribe',
				icon: thread.subscribed ? 'bell-off' : 'bell',
				run: () => toggleSubscribed(thread)
			},
			{
				type: 'item',
				id: 'settle',
				label: thread.settled ? 'Reopen' : 'Mark done',
				icon: thread.settled ? 'undo' : 'check',
				run: () => toggleSettle(thread)
			},
			idleChildCount > 0 && {
				type: 'item',
				id: 'clear-subagents',
				label: 'Clear finished subagents',
				icon: 'check-check',
				detail: String(idleChildCount),
				run: () => clearFinishedSubagents(thread)
			},
			SEPARATOR,
			threadGoal
				? {
						type: 'item',
						id: 'open-goal',
						label: 'Open goal',
						icon: 'flag',
						run: () => openGoal(threadGoal)
					}
				: !nested &&
					!thread.settled &&
					workspaceStore.goalsSupportedOn(thread.machine) && {
						type: 'item',
						id: 'start-goal',
						label: 'Give it a goal',
						icon: 'flag',
						run: () => startGoal({ thread })
					},
			moveToGroup,
			{
				type: 'item',
				id: 'delete',
				label: 'Delete',
				icon: 'trash',
				danger: true,
				run: () => requestDeleteThread(thread)
			}
		];
	}

	function commitGroupChange(change: (state: SidebarOrgState) => SidebarOrgState): void {
		const current = freshOrg();
		const next = change(current);
		if (next !== current) commitOrg(next);
	}

	/** A plain group's header. A group that carries a goal gets the goal's menu. */
	function groupContextMenu(group: ThreadGroup, threads: ThreadSummary[]): ContextMenuInput[] | null {
		closeMenus();
		clearHoverCard();
		if (renamingGroupId === group.id) return null;
		return [
			{
				type: 'item',
				id: 'new-thread',
				label: 'New thread',
				icon: 'square-pen',
				run: () => handleNewThreadInGroup(group, threads)
			},
			canStartGoal && {
				type: 'item',
				id: 'start-goal',
				label: 'Give it a goal',
				icon: 'flag',
				run: () => startGoal({ groupId: group.id })
			},
			SEPARATOR,
			{
				type: 'item',
				id: 'rename',
				label: 'Rename',
				icon: 'rename',
				shortcut: 'F2',
				run: () => beginRenameGroup(group)
			},
			{
				type: 'item',
				id: 'pin',
				label: group.pinned ? 'Unpin' : 'Pin',
				icon: 'pin',
				run: () => commitGroupChange((state) => toggleGroupPinned(state, group.id))
			},
			{
				type: 'item',
				id: 'move-up',
				label: 'Move up',
				icon: 'arrow-up',
				disabled: !canMoveGroup(group.id, -1),
				run: () => commitGroupChange((state) => moveGroupByStep(state, group.id, -1))
			},
			{
				type: 'item',
				id: 'move-down',
				label: 'Move down',
				icon: 'arrow-down',
				disabled: !canMoveGroup(group.id, 1),
				run: () => commitGroupChange((state) => moveGroupByStep(state, group.id, 1))
			},
			threads.length > 0 && {
				type: 'item',
				id: 'settle-all',
				label: 'Mark all done',
				icon: 'check-check',
				run: () => settleGroupThreads(group)
			},
			{
				type: 'item',
				id: 'ungroup',
				label: 'Ungroup',
				icon: 'x',
				danger: true,
				run: () => handleUngroup(group)
			}
		];
	}

	function goalContextMenu(
		goal: Goal,
		group: ThreadGroup | undefined,
		isOpen: boolean
	): ContextMenuInput[] | null {
		closeMenus();
		clearHoverCard();
		if (group && renamingGroupId === group.id) return null;
		return goalMenuRows(goal, {
			omitOpen: isOpen,
			onRename: group ? () => beginRenameGroup(group) : undefined
		});
	}

	function machineContextMenu(machine: Machine): ContextMenuInput[] {
		closeMenus();
		clearHoverCard();
		const frozen = isMachineFrozen(machine);
		const paused = isMachinePaused(machine);
		const awake = machine.state === 'running' && !frozen && !paused;
		const powered = awake && !machine.is_local;
		return [
			{
				type: 'item',
				id: 'new-thread',
				label: 'New thread',
				icon: 'square-pen',
				run: () => handleNewThread(machine.slug)
			},
			canStartGoalOnMachine(machine.slug) && {
				type: 'item',
				id: 'new-goal',
				label: 'New goal',
				icon: 'flag',
				run: () => startGoal({ machine: machine.slug })
			},
			awake && {
				type: 'item',
				id: 'open-preview',
				label: 'Open preview',
				icon: 'globe',
				run: () => handleOpenPreview(machine.slug)
			},
			{
				type: 'item',
				id: 'inspect',
				label: 'Inspect machine',
				icon: 'cpu',
				run: () => handleInspectMachine(machine.slug)
			},
			{
				type: 'item',
				id: 'copy-ssh',
				label: 'Copy SSH command',
				icon: 'copy',
				run: () => handleCopySsh(machine.slug)
			},
			SEPARATOR,
			(frozen || paused) && {
				type: 'item',
				id: 'wake',
				label: machineWakeWords(machine).verb,
				icon: 'play',
				run: () => handleMachineLifecycle(machine, 'wake')
			},
			isMachineStopped(machine) && {
				type: 'item',
				id: 'start',
				label: 'Start',
				icon: 'play',
				run: () => handleMachineLifecycle(machine, 'start')
			},
			powered && {
				type: 'item',
				id: 'pause',
				label: 'Pause',
				icon: 'pause',
				run: () => handleMachineLifecycle(machine, 'pause')
			},
			powered && {
				type: 'item',
				id: 'freeze',
				label: 'Freeze',
				icon: 'snowflake',
				run: () => handleMachineLifecycle(machine, 'freeze')
			},
			canChangeSize(machine) && {
				type: 'item',
				id: 'change-size',
				label: 'Change size…',
				icon: 'sliders',
				run: () => changeSize.open(machine.slug)
			},
			powered && {
				type: 'item',
				id: 'shutdown',
				label: 'Shut down',
				icon: 'power',
				danger: true,
				run: () => requestShutdownMachine(machine)
			}
		];
	}

	/** Blank rail space, and every rail row with no menu of its own. */
	function sidebarContextMenu(): ContextMenuInput[] {
		closeMenus();
		clearHoverCard();
		const mode = workspaceStore.railGroupMode;
		const groupBy = (id: RailGroupMode, label: string): ContextMenuInput => ({
			type: 'item',
			id: `group-by-${id}`,
			label,
			checked: mode === id,
			run: () => setOrgMode(id)
		});
		return [
			{
				type: 'item',
				id: 'new-thread',
				label: 'New thread',
				icon: 'square-pen',
				shortcut: '⌥⇧N',
				run: () => handleNewThread()
			},
			{
				type: 'item',
				id: 'new-group',
				label: 'New group',
				icon: 'folder-plus',
				run: () => startCreateGroup()
			},
			canStartGoal && {
				type: 'item',
				id: 'new-goal',
				label: 'New goal',
				icon: 'flag',
				run: () => startGoal()
			},
			{
				type: 'item',
				id: 'new-machine',
				label: 'New machine',
				icon: 'server',
				run: () => {
					workspaceStore.newMachineModalOpen = true;
				}
			},
			SEPARATOR,
			{
				type: 'submenu',
				id: 'group-by',
				label: 'Group by',
				icon: 'layers',
				items: [
					groupBy('machine', 'Machine'),
					groupBy('groups', 'Groups'),
					groupBy('recent', 'Recent')
				]
			},
			// In Select mode the same row leaves it, and says so.
			bulk.active
				? {
						type: 'item',
						id: 'select-threads',
						label: 'Cancel selection',
						icon: 'x',
						disabled: bulk.busy !== null,
						run: () => toggleSelectMode()
					}
				: {
						type: 'item',
						id: 'select-threads',
						label: 'Select threads',
						icon: 'check-square',
						run: () => toggleSelectMode()
					},
			{
				type: 'item',
				id: 'refresh',
				label: 'Refresh',
				icon: 'refresh',
				disabled: workspaceStore.refreshing,
				run: () => workspaceStore.refreshAll(true)
			}
		];
	}
</script>

<svelte:window
	onpointerdown={handleWindowPointerDown}
	onclick={handleWindowClick}
	ondragover={handleWindowDragOver}
	ondrop={stopDragAutoScroll}
	ondragend={stopDragAutoScroll}
	onblur={stopDragAutoScroll}
	onclickcapture={handleRailClickCapture}
	ondblclickcapture={handleRailDblClickCapture}
	ononline={() => {
		browserOffline = false;
	}}
	onoffline={() => {
		browserOffline = true;
	}}
/>

{#snippet collapsedAttentionDot(attention: CollapsedAttention)}
	{#if attention.kind === 'working'}
		<span class="rail-hidden-attn" role="img" title={attention.label} aria-label={attention.label}>
			<WorkMark thread />
		</span>
	{:else}
		<span
			class="rail-hidden-attn ws-status-dot ws-status-dot--{attention.kind}"
			title={attention.label}
			aria-label={attention.label}
		></span>
	{/if}
{/snippet}

<!-- A goal's one state, as the marks its group row carries. The words are the mark's name.
     Amber is for whatever needs the person: a question, a stall, a blocked step with nothing
     running. A paused goal that also waits shows both. The rows under it carry neither the
     working mark nor the amber dot: one mark for a goal, and words below it. -->
{#snippet goalStateMark(state: GoalState, collapsed: boolean, hasRows = true)}
	{@const mark = goalMark(state)}
	{#if state.paused && mark !== 'paused'}
		<span class="rail-goal-state" aria-hidden="true"><Icons name="pause" size={11} /></span>
	{/if}
	{#if mark === 'waiting' && !collapsed && hasRows && state.kind === 'waiting'}
		<!-- The row that asks says so right below. -->
	{:else if mark === 'waiting'}
		<span class="rail-goal-state" role="img" title={state.label} aria-label={state.label}>
			<span class="ws-status-dot ws-status-dot--approval"></span>
		</span>
	{:else if mark === 'failed'}
		<span class="rail-goal-state" role="img" title={state.label} aria-label={state.label}>
			<span class="ws-status-dot ws-status-dot--failed"></span>
		</span>
	{:else if mark === 'paused'}
		<span class="rail-goal-state" role="img" title={state.label} aria-label={state.label}>
			<Icons name="pause" size={11} />
		</span>
	{:else if mark === 'held'}
		<span class="rail-goal-state" role="img" title={state.label} aria-label={state.label}>
			<Icons name="clock" size={11} />
		</span>
	{:else if mark === 'finished'}
		<span class="rail-goal-state" role="img" title={state.label} aria-label={state.label}>
			<Icons name="check" size={11} />
		</span>
	{:else if mark === 'working'}
		<span class="rail-goal-state" role="img" title={state.label} aria-label={state.label}>
			<WorkMark thread />
		</span>
	{/if}
{/snippet}

{#snippet threadRow(
	thread: ThreadSummary,
	opts: {
		indented?: boolean;
		treeChild?: boolean;
		showMachineTag?: boolean;
		/** The list this row sits in; set where the owner can drag rows to reorder. */
		list?: ThreadSummary[];
		/** Under its goal's own group header, which already carries the mark and the name. */
		underGoal?: boolean;
		/** Under its parent thread: it has no group, pin or order of its own. */
		nested?: boolean;
		/** In the flat list of a filter, where no section says that it is Done or its machine rests. */
		flat?: boolean;
		/** The file that made it match, when nothing on the row shows why. */
		fileHint?: string;
	}
)}
	{@const key = threadKeyOf(thread)}
	{@const navId = `thread:${key}`}
	{@const active = activeThreadKey === key}
	{@const isRestingThread = workspaceStore.isThreadCachedResting(thread)}
	{@const status = resolveThreadStatus(thread, statusCtx)}
	{@const workingChildCount = workingSubagentsByParent[key] ?? 0}
	{@const subChildren = opts.nested ? [] : (childrenByParent[key] ?? [])}
	{@const subCount = subChildren.length}
	{@const subPartition = subCount > 0 ? subthreadPartitionFor(key) : null}
	{@const subCollapsed = Boolean(subPartition?.collapsed)}
	{@const subShowTray = Boolean(subPartition?.showTray)}
	{@const collapsedSubAttn = subCollapsed && subPartition ? resolveCollapsedAttention(subPartition.folded, statusCtx) : null}
	{@const idleChildCount = subCount > 0 ? idleSubagentsOf(key).length : 0}
	{@const isMenuOpen = openThreadMenu === key}
	{@const isRenaming = renamingThreadKey === key}
	{@const currentGroup = findGroupForThread(orgState.groups, key)}
	{@const selecting = bulk.active}
	{@const bulkSelected = selecting && bulk.isSelected(key)}
	{@const bulkReason = selecting && !isRestingThread ? bulk.reasonFor(key) : undefined}
	{@const sideOpen =
		workspaceStore.inspectorMode === 'thread' &&
		workspaceStore.sideThread?.machine === thread.machine &&
		workspaceStore.sideThread?.threadId === thread.id}
	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<div
		class="rail-thread ws-interactive"
		class:is-indented={opts.indented}
		class:is-tree-child={opts.treeChild}
		class:is-nested={opts.nested}
		class:has-subthreads={subShowTray}
		class:is-active={active || sideOpen}
		class:is-settled={thread.settled}
		class:is-resting={isRestingThread}
		class:is-dragging={draggingThreadKeys.includes(key)}
		class:is-drop-before={threadDrop?.key === key && threadDrop.where === 'before'}
		class:is-drop-after={threadDrop?.key === key && threadDrop.where === 'after'}
		class:is-recede-subtle={status.recede === 'subtle' && !active}
		class:is-recede-muted={status.recede === 'muted' && !active}
		class:is-attention={status.recede === 'none'}
		class:has-menu-open={isMenuOpen}
		class:is-selecting={selecting}
		class:is-bulk-selected={bulkSelected}
		class:is-unselectable={selecting && isRestingThread}
		class:has-reason={Boolean(bulkReason)}
		data-nav-id={navId}
		data-status={status.kind}
		draggable={!isRenaming && !opts.nested && !(selecting && (isRestingThread || thread.settled))}
		role="button"
		tabindex="0"
		aria-pressed={selecting && !isRestingThread ? bulkSelected : undefined}
		aria-disabled={selecting && isRestingThread ? true : undefined}
		use:contextMenuTarget={{
			label: 'Thread actions',
			build: () => threadContextMenu(thread, { nested: opts.nested })
		}}
		title={selecting && isRestingThread ? `${machineWakeWords(machineBySlug(thread.machine)).verb} the machine to manage its threads` : undefined}
		onfocus={() => {
			railHasFocus = true;
			lastFocusedNavId = navId;
		}}
		onpointerdown={() => workspaceStore.prefetchThread(thread.machine, thread.id)}
		onmouseenter={(e) => {
			schedulePrefetch(thread);
			if (!isRenaming && !selecting && draggingThreadKeys.length === 0 && !draggingGroupId)
				scheduleHoverCard(thread, e.currentTarget);
		}}
		onmouseleave={() => {
			clearTimeout(prefetchTimer);
			clearHoverCard();
		}}
		ondragstart={(e) => {
			if (isRenaming || (selecting && (isRestingThread || thread.settled || bulk.busy))) {
				e.preventDefault();
				return;
			}
			handleThreadDragStart(e, key);
		}}
		ondragend={handleThreadDragEnd}
		ondragover={(e) => handleThreadRowDragOver(e, key, opts.list)}
		ondragleave={(e) => handleThreadRowDragLeave(e, key)}
		ondrop={(e) => handleThreadRowDrop(e, key, opts.list)}
		onclick={(e) =>
			handleThreadRowClick(e, thread, !isRestingThread, Boolean(opts.underGoal), Boolean(opts.nested))}
		ondblclick={() => handleThreadRowDblClick(thread, Boolean(opts.underGoal), Boolean(opts.nested))}
	>
		<span
			class="rail-glyph"
			class:rail-trig={status.kind === 'idle' && workingChildCount === 0 && Boolean(thread.trigger_origin)}
			title={status.kind !== 'idle' || status.held
				? status.label
				: workingChildCount > 0
					? `${workingChildCount} ${workingChildCount === 1 ? 'subagent' : 'subagents'} working`
					: undefined}
			aria-hidden="true"
		>
			{#if status.held}
				<!-- Only a thread that waits for the person is marked; one that goes on
				     by itself needs just its time. -->
				{#if status.held.needsPerson}
					<Icons name="pause" size={12} />
				{/if}
			{:else if opts.underGoal && status.kind !== 'failed' && status.kind !== 'unread_done' && status.kind !== 'idle'}
				<!-- The goal's row above has the mark; this row says it in its slot. -->
			{:else if status.kind === 'approval'}
				<span class="ws-status-dot ws-status-dot--approval"></span>
			{:else if status.kind === 'input'}
				<span class="ws-status-dot ws-status-dot--input"></span>
			{:else if status.kind === 'failed'}
				<span class="ws-status-dot ws-status-dot--failed"></span>
			{:else if status.kind === 'working' && !opts.underGoal}
				<WorkMark thread size={opts.nested ? 11 : 13} />
			{:else if workingChildCount > 0}
				<!-- It waits for its subagents. Their rows carry the mark when expanded; when collapsed or hidden, this row does. -->
				{#if (!childrenByParent[key] || subCollapsed) && !opts.underGoal}
					<WorkMark thread />
				{/if}
			{:else if collapsedSubAttn && !opts.underGoal}
				{#if collapsedSubAttn.kind === 'working'}
					<WorkMark thread />
				{:else if collapsedSubAttn.kind === 'unread_done'}
					<span class="ws-status-check"><Icons name="check" size={11} /></span>
				{:else}
					<span class="ws-status-dot ws-status-dot--{collapsedSubAttn.kind}"></span>
				{/if}
			{:else if status.kind === 'unread_done'}
				<span class="ws-status-check"><Icons name="check" size={11} /></span>
			{:else if opts.nested}
				{#if (thread.turn_count ?? 0) > 0}
					<span class="rail-sub-done-mark"><Icons name="check" size={10} /></span>
				{:else}
					<span class="rail-sub-fork-mark"><Icons name="fork" size={10} /></span>
				{/if}
			{:else if thread.is_subagent}
				<span class="rail-sub-fork-mark"><Icons name="fork" size={11} /></span>
			{:else if thread.trigger_origin}
				<Icons name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'} size={12} />
			{/if}
		</span>

		{#if isRenaming}
			<input
				type="text"
				class="rail-rename-input"
				use:autofocusInput
				bind:value={renameDraft}
				aria-label="Rename thread"
				onclick={(e) => e.stopPropagation()}
				onkeydown={(e) => {
					e.stopPropagation();
					if (e.key === 'Enter') {
						e.preventDefault();
						void commitRename(thread);
					} else if (e.key === 'Escape') {
						e.preventDefault();
						renamingThreadKey = null;
					}
				}}
				onblur={() => void commitRename(thread)}
			/>
		{:else}
			{@const leadGoal = goalByLeadKey.get(key)}
			{@const titleText = leadGoal ? workspaceStore.goalNameOf(leadGoal) : thread.title || 'Untitled thread'}
			{#if bulkReason}
				<span class="rail-thread-stack">
					<span class="rail-thread-title">{titleText}</span>
					<span class="ws-bulk-reason" title={bulkReason} data-testid="ws-bulk-reason">{bulkReason}</span>
				</span>
			{:else}
				<span class="rail-thread-title">{titleText}</span>
			{/if}

			<span class="rail-meta-slot">
				{#if opts.fileHint}
					<span class="rail-inline-machine ws-mono" title={opts.fileHint}>{opts.fileHint}</span>
				{:else if opts.showMachineTag && hasMultipleMachines && thread.machine !== workspaceStore.activeMachineSlug}
					<span class="rail-inline-machine ws-mono">{thread.machine}</span>
				{/if}

				{#if goalLeadKeys.has(key) && !opts.underGoal}
					<span class="rail-pin-mark" role="img" title="Has a goal" aria-label="Has a goal">
						<Icons name="flag" size={10} />
					</span>
				{/if}

				{#if (thread.pinned && status.kind !== 'working') || thread.subscribed}
					<span class="rail-pin-mark">
						<ThreadMarks
							pinned={thread.pinned && status.kind !== 'working'}
							subscribed={thread.subscribed}
						/>
					</span>
				{/if}

				{#if opts.flat}
					{@render searchStateMark(thread, restingLabelOf(thread))}
				{/if}

				{#if status.compacting}
					<span class="rail-elapsed">Compacting</span>
				{:else if opts.underGoal && (status.kind === 'approval' || status.kind === 'input')}
					<span class="rail-slot-asks" title={status.label}>Needs you</span>
				{:else if status.kind === 'working' && status.elapsedLabel}
					<span class="rail-elapsed ws-tabular">{status.elapsedLabel}</span>
				{:else}
					{#if status.held}
						<!-- The slot shows only a time or a word; a screen reader hears the whole line. -->
						<span class="rail-time ws-tabular" title={status.held.line}>
							<span aria-hidden="true">{status.held.short}</span>
							<span class="rail-sr">{status.held.line}</span>
						</span>
					{:else}
						<span class="rail-time ws-tabular">{status.relativeLabel}</span>
					{/if}
				{/if}
			</span>

			{#if !selecting}
			<span class="rail-row-actions">
				{#if !isRestingThread}
					{#if !opts.nested}
						<button
							type="button"
							class="rail-micro-btn ws-interactive"
							class:is-pinned={thread.pinned}
							title={thread.pinned ? 'Unpin thread' : 'Pin thread'}
							aria-label={thread.pinned ? 'Unpin thread' : 'Pin thread'}
							onclick={(e) => {
								e.stopPropagation();
								togglePin(thread);
							}}
						>
							<Icons name="pin" size={11} />
						</button>
					{/if}
					<button
						type="button"
						class="rail-micro-btn ws-interactive"
						title={thread.settled ? 'Reopen thread' : opts.nested ? 'Clear subagent' : 'Mark done'}
						aria-label={thread.settled ? 'Reopen thread' : opts.nested ? 'Clear subagent' : 'Mark done'}
						onclick={(e) => {
							e.stopPropagation();
							toggleSettle(thread);
						}}
					>
						<Icons name={thread.settled ? 'refresh' : opts.nested ? 'archive' : 'check'} size={11} />
					</button>
				{/if}
				<button
					type="button"
					class="rail-micro-btn ws-interactive"
					title="Thread actions"
					aria-label="Thread actions"
					aria-haspopup="menu"
					aria-expanded={isMenuOpen}
					onclick={(e) => {
						e.stopPropagation();
						clearHoverCard();
						optionsMenuOpen = false;
						openMachineMenu = null;
						openGroupMenu = null;
						openThreadMenu = isMenuOpen ? null : key;
					}}
				>
					<Icons name="more" size={13} />
				</button>

				{#if isMenuOpen}
					<div
						class="rail-pop"
						role="menu"
						tabindex="-1"
						onclick={(e) => e.stopPropagation()}
						onkeydown={(e) => e.stopPropagation()}
					>
						{#if isRestingThread}
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => handleSelectThread(thread)}
							>
								<Icons name="play" size={12} />
								<span>{machineWakeWords(machineBySlug(thread.machine)).verb} &amp; open</span>
							</button>
							{#if opts.nested && thread.parent_thread_id}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => openParentOfSubagent(thread)}
								>
									<Icons name="arrow-left" size={12} />
									<span>Open parent thread</span>
								</button>
							{/if}
							{#if !opts.nested}
								<div class="rail-pop-div"></div>
								<div class="rail-pop-heading">Move to group</div>
								{#each menuGroups as grp (grp.id)}
									{@const inGroup = currentGroup?.id === grp.id}
									{@const grpName = groupDisplayName(grp)}
									<button
										type="button"
										role="menuitemradio"
										aria-checked={inGroup}
										class="rail-pop-item ws-interactive"
										title={grpName}
										onclick={() => handleMoveThreadToGroup(key, inGroup ? null : grp.id)}
									>
										<Icons name="layers" size={12} />
										<span class="rail-pop-ellipsis">{grpName}</span>
										{#if inGroup}
											<span class="rail-pop-check"><Icons name="check" size={12} /></span>
										{/if}
									</button>
								{/each}
								{#if currentGroup}
									<button
										type="button"
										role="menuitem"
										class="rail-pop-item ws-interactive"
										onclick={() => handleMoveThreadToGroup(key, null)}
									>
										<Icons name="x" size={12} />
										<span>Remove from group</span>
									</button>
								{/if}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => handleCreateGroupWithThread(thread)}
								>
									<Icons name="plus" size={12} />
									<span>New group…</span>
								</button>
							{/if}
						{:else}
							{#if opts.nested && thread.parent_thread_id}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => openParentOfSubagent(thread)}
								>
									<Icons name="arrow-left" size={12} />
									<span>Open parent thread</span>
								</button>
							{/if}
							{#if isWorkspaceFeatureEnabled('nestedThreadSplit') && !(thread.machine === workspaceStore.activeMachineSlug && thread.id === workspaceStore.activeThreadId)}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									data-testid="rail-open-in-split"
									onclick={() => {
										closeMenus();
										clearHoverCard();
										workspaceStore.openSideThread(thread.machine, thread.id, { pin: true });
									}}
								>
									<Icons name="thread-side" size={12} />
									<span>Open in split</span>
									<kbd class="rail-pop-kbd">{formatShortcut('⌥')} click</kbd>
								</button>
							{/if}
							{#if !opts.nested}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => bulk.enter(key)}
								>
									<Icons name="check-square" size={12} />
									<span>Select</span>
								</button>
							{/if}
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => beginRename(thread)}
							>
								<Icons name="edit" size={12} />
								<span>Rename</span>
							</button>
							{#if (thread.turn_count ?? 0) > 0}
								{@const regenerating = workspaceStore.isRegeneratingTitle(thread.machine, thread.id)}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									disabled={regenerating}
									onclick={() => void regenerateTitle(thread)}
								>
									<Icons name="refresh" size={12} />
									<span>{regenerating ? 'Regenerating title…' : 'Regenerate title'}</span>
								</button>
							{/if}
							{#if !opts.nested}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => togglePin(thread)}
								>
									<Icons name="pin" size={12} />
									<span>{thread.pinned ? 'Unpin' : 'Pin'}</span>
								</button>
							{/if}
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => toggleSubscribed(thread)}
							>
								<Icons name="bell" size={12} />
								<span>{thread.subscribed ? 'Unsubscribe' : 'Subscribe'}</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => toggleSettle(thread)}
							>
								<Icons name="check" size={12} />
								<span>{thread.settled ? 'Reopen' : 'Mark done'}</span>
							</button>
							{#if !opts.nested && idleChildCount > 0}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									data-testid="rail-clear-subagents"
									onclick={() => void clearFinishedSubagents(thread)}
								>
									<Icons name="check-square" size={12} />
									<span>
										Clear {idleChildCount === 1 ? 'finished subagent' : `${idleChildCount} finished subagents`}
									</span>
								</button>
							{/if}
							{@const threadGoal = workspaceStore.goalFor(thread.id)}
							{#if threadGoal}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => openGoal(threadGoal)}
								>
									<Icons name="flag" size={12} />
									<span>Open goal</span>
								</button>
							{:else if !opts.nested && !thread.settled && workspaceStore.goalsSupportedOn(thread.machine)}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => startGoal({ thread })}
								>
									<Icons name="flag" size={12} />
									<span>Give it a goal</span>
								</button>
							{/if}

							{#if !opts.nested}
								<div class="rail-pop-div"></div>
								<div class="rail-pop-heading">Move to group</div>
								{#each menuGroups as grp (grp.id)}
									{@const inGroup = currentGroup?.id === grp.id}
									{@const grpName = groupDisplayName(grp)}
									<button
										type="button"
										role="menuitemradio"
										aria-checked={inGroup}
										class="rail-pop-item ws-interactive"
										title={grpName}
										onclick={() => handleMoveThreadToGroup(key, inGroup ? null : grp.id)}
									>
										<Icons name="layers" size={12} />
										<span class="rail-pop-ellipsis">{grpName}</span>
										{#if inGroup}
											<span class="rail-pop-check"><Icons name="check" size={12} /></span>
										{/if}
									</button>
								{/each}
								{#if currentGroup}
									<button
										type="button"
										role="menuitem"
										class="rail-pop-item ws-interactive"
										onclick={() => handleMoveThreadToGroup(key, null)}
									>
										<Icons name="x" size={12} />
										<span>Remove from group</span>
									</button>
								{/if}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => handleCreateGroupWithThread(thread)}
								>
									<Icons name="plus" size={12} />
									<span>New group…</span>
								</button>
							{/if}

							<div class="rail-pop-div"></div>
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item rail-pop-item--danger ws-interactive"
								onclick={() => requestDeleteThread(thread)}
							>
								<Icons name="trash" size={12} />
								<span>Delete</span>
							</button>
						{/if}
					</div>
				{/if}
			</span>
			{/if}
		{/if}
	</div>
{/snippet}

<!-- Done, and the state of a machine that is not running, in the row's quiet type. -->
{#snippet searchStateMark(thread: ThreadSummary, resting: RestingHitLabel | null)}
	{#if thread.settled || thread.bucket === 'settled'}
		<span class="rail-time">Done</span>
	{/if}
	{#if resting}
		<span class="rail-search-state">
			{#if resting === 'Frozen'}
				<span class="rail-ice"><Snowflake size={11} /></span>
			{/if}
			{resting}
		</span>
	{/if}
{/snippet}

<!-- A thread the filter found outside the list: in a conversation, on a stopped machine, or
     by its description. It has no menu, because the sidebar may not hold the thread itself. -->
{#snippet searchHitRow(
	found: ThreadSummary,
	opts: { navId: string; resting: RestingHitLabel | null; opening?: string; onopen: () => void }
)}
	{@const key = threadKeyOf(found)}
	{@const thread = threadByKey.get(key) ?? found}
	{@const status = resolveThreadStatus(thread, statusCtx)}
	<button
		type="button"
		class="rail-thread rail-hit-row ws-interactive"
		class:has-opening={Boolean(opts.opening)}
		class:is-active={activeThreadKey === key}
		class:is-settled={thread.settled}
		class:is-resting={opts.resting !== null}
		class:is-recede-muted={status.recede === 'muted' && activeThreadKey !== key}
		data-nav-id={opts.navId}
		data-testid="rail-hit-row"
		onfocus={() => {
			railHasFocus = true;
			lastFocusedNavId = opts.navId;
		}}
		onclick={opts.onopen}
	>
		<span class="rail-glyph" title={status.kind !== 'idle' ? status.label : undefined} aria-hidden="true">
			{#if opts.resting}
				<!-- The word at the end of the row says it. -->
			{:else if status.kind === 'working'}
				<WorkMark thread size={13} />
			{:else if status.kind === 'unread_done'}
				<span class="ws-status-check"><Icons name="check" size={11} /></span>
			{:else if status.kind === 'approval' || status.kind === 'input' || status.kind === 'failed'}
				<span class="ws-status-dot ws-status-dot--{status.kind}"></span>
			{:else if thread.is_subagent}
				<span class="rail-sub-fork-mark"><Icons name="fork" size={11} /></span>
			{/if}
		</span>
		<span class="rail-hit-text">
			<span class="rail-thread-title">{thread.title || 'Untitled thread'}</span>
			{#if opts.opening}
				<span class="rail-hit-opening">{opts.opening}</span>
			{/if}
		</span>
		<span class="rail-meta-slot">
			{#if hasMultipleMachines && thread.machine !== workspaceStore.activeMachineSlug}
				<span class="rail-inline-machine ws-mono">{thread.machine}</span>
			{/if}
			{@render searchStateMark(thread, opts.resting)}
			<span class="rail-time ws-tabular">
				{formatRelativeShort(thread.updated_at, workspaceStore.nowMs)}
			</span>
		</span>
	</button>
{/snippet}

{#snippet finderRows(run: FinderRun)}
	{#if run.looking}
		<div class="rail-finder-looking" role="status">
			<WorkMark />
			<span>Looking…</span>
		</div>
		{#each { length: FINDER_ROWS }, i (i)}
			<div class="rail-finder-blank" data-testid="rail-finder-blank" aria-hidden="true">
				<span></span>
				<span></span>
			</div>
		{/each}
	{:else}
		{#each run.found as row (threadKeyOf(row.thread))}
			{@render searchHitRow(row.thread, {
				navId: `found:${threadKeyOf(row.thread)}`,
				resting: restingLabelOf(row.thread),
				opening: row.opening,
				onopen: () => openSearchHit(row.thread, null)
			})}
		{/each}
	{/if}
{/snippet}

{#snippet filteredList()}
	{#if finderRun && finderRowsShown}
		{@render finderRows(finderRun)}
	{:else}
		{#if finderRun}
			<p class="rail-finder-none" role="status">No thread fits that description.</p>
		{:else if noSearchHits}
			<div class="rail-empty">
				<p>No matching threads</p>
			</div>
		{/if}
		{#each visibleTitleHits as hit (hit.key)}
			{@render threadRows(hit.thread, {
				indented: false,
				showMachineTag: true,
				flat: true,
				fileHint: hit.fileHint
			})}
		{/each}
		{#if visibleTitleHits.length < flatTitleHits.length}
			<button
				type="button"
				class="rail-show-more ws-interactive"
				onclick={() => (allTitleHitsFor = trimmedQuery)}
			>
				Show {flatTitleHits.length - visibleTitleHits.length} more
			</button>
		{/if}
		{#if visibleContentHits.length > 0}
			{#if flatTitleHits.length > 0}
				<div class="rail-search-hairline" role="separator"></div>
			{/if}
			{#each visibleContentHits as hit (threadKeyOf(hit.thread))}
				{@render searchHitRow(hit.thread, {
					navId: `hit:${threadKeyOf(hit.thread)}`,
					resting: hit.resting,
					onopen: () => openSearchHit(hit.thread, hit.match)
				})}
			{/each}
			{#if visibleContentHits.length < quietContentHits.length}
				<button
					type="button"
					class="rail-show-more ws-interactive"
					onclick={() => (allContentHitsFor = trimmedQuery)}
				>
					Show {quietContentHits.length - visibleContentHits.length} more
				</button>
			{/if}
		{/if}
		{#if contentNote}
			<p class="rail-search-note" role="status">{contentNote}</p>
		{/if}
	{/if}
{/snippet}

{#snippet childItems(
	parentKey: string,
	underGoal: boolean,
	allowChipCollapse = true
)}
	{@const part = subthreadPartitionFor(parentKey, allowChipCollapse)}
	{#each part.visible as sub, idx (threadKeyOf(sub))}
		<div class="rail-sub-item" class:is-last={idx === part.visible.length - 1}>
			{@render threadRow(sub, { treeChild: true, nested: true, underGoal })}
		</div>
	{/each}
	{#if part.folded.length > 0 && part.foldLabel}
		<button
			type="button"
			class="rail-sub-fold ws-interactive"
			data-testid="rail-sub-fold"
			aria-expanded="false"
			onclick={(e) => {
				e.stopPropagation();
				revealFoldedSubthreads(parentKey);
			}}
		>
			<span class="rail-sub-fold-chev" aria-hidden="true">
				<Icons name="chevron-right" size={10} />
			</span>
			<span class="ws-tabular">{part.foldLabel}</span>
		</button>
	{/if}
{/snippet}

<!-- A thread's row, and under it any live or active-parent subagents (with folded done/older rows behind one trigger). -->
{#snippet threadRows(thread: ThreadSummary, opts: Parameters<typeof threadRow>[1])}
	{@const parentKey = threadKeyOf(thread)}
	{@const part = subthreadPartitionFor(parentKey)}
	{@render threadRow(thread, opts)}
	{#if part.showTray}
		<div
			class="rail-subthreads"
			class:rail-subthreads--indented={opts.indented}
			class:rail-subthreads--in-tree={opts.treeChild}
			role="group"
			aria-label="Subagents"
			data-testid="rail-subagents"
		>
			{@render childItems(parentKey, Boolean(opts.underGoal))}
		</div>
	{/if}
{/snippet}

{#snippet approvalRows()}
	{#if orphanApprovals.length > 0}
		<section class="rail-section rail-section--needs">
			{#each orphanApprovals as apr (apr.id)}
				{@const active =
					apr.machine === workspaceStore.activeMachineSlug &&
					workspaceStore.inspectorMode === 'machine' &&
					workspaceStore.machineInspectorTab === 'access'}
				{@const title = approvalRowTitle(apr)}
				{@const navId = `approval:${apr.id}`}
				<!-- svelte-ignore a11y_click_events_have_key_events -->
				<div
					class="rail-needs-row ws-interactive"
					class:is-active={active}
					data-nav-id={navId}
					role="button"
					tabindex="0"
					onfocus={() => {
						railHasFocus = true;
						lastFocusedNavId = navId;
					}}
					onclick={() => handleOpenApproval(apr)}
				>
					<div class="rail-needs-top">
						<span class="ws-status-dot ws-status-dot--approval" aria-hidden="true"></span>
						<span class="rail-needs-title" title={title}>{title}</span>
						<span class="rail-time ws-tabular">
							{formatRelativeShort(apr.created_at, workspaceStore.nowMs)}
						</span>
					</div>
					<div class="rail-needs-sub">
						<span class="ws-mono">{apr.machine}</span>
						{#if apr.reason && apr.reason !== title}
							<span aria-hidden="true">·</span>
							<span class="rail-needs-action">{apr.reason}</span>
						{/if}
					</div>
				</div>
			{/each}
		</section>
	{/if}
{/snippet}

{#snippet goalRailRow(item: RailGoalItem)}
	{@const goal = item.goal}
	{@const foldOpen = goalUiState.getGoalFoldOpen(item.foldKey)}
	{@const rowCount = item.rows.length + item.folded.length}
	{@const isMenuOpen = openGroupMenu === item.menuId}
	{@const navId = `goal:${item.leadKey}`}
	<section class="rail-group-block" data-goal-lead={goal.lead_thread_id}>
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<div
			class="rail-group-head ws-interactive"
			class:has-menu-open={isMenuOpen}
			class:is-open-goal={item.isOpen}
			aria-current={item.isOpen ? 'page' : undefined}
			data-nav-id={navId}
			data-testid="rail-goal-row"
			use:contextMenuTarget={{
				label: 'Goal actions',
				build: () => goalContextMenu(goal, item.group, item.isOpen)
			}}
			role="button"
			tabindex="0"
			aria-expanded={item.hasRows ? !item.collapsed : undefined}
			onfocus={() => {
				railHasFocus = true;
				lastFocusedNavId = navId;
			}}
			onclick={() => openGoal(goal)}
		>
			{#if item.hasRows}
				<button
					type="button"
					class="rail-goal-fold-btn ws-interactive"
					data-testid="rail-goal-fold-btn"
					aria-label={item.collapsed ? `Expand ${item.name}` : `Collapse ${item.name}`}
					aria-expanded={!item.collapsed}
					onclick={(e) => {
						e.stopPropagation();
						toggleGoalCollapsed(item.group?.id, item.leadKey);
					}}
					onkeydown={(e) => {
						if (e.key === 'Enter' || e.key === ' ') e.stopPropagation();
					}}
				>
					<Icons name={item.collapsed ? 'chevron-right' : 'chevron-down'} size={12} />
				</button>
			{:else}
				<span class="rail-group-glyph" aria-hidden="true">
					<Icons name="flag" size={12} />
				</span>
			{/if}

			<span class="rail-group-name" title={item.name}>{item.name}</span>

			<span class="rail-header-trail">
				{@render goalStateMark(item.state, item.collapsed, item.hasRows)}
				{#if item.progress.label}
					<span
						class="rail-machine-count ws-tabular"
						data-testid="rail-goal-progress"
						title={item.progress.spoken}
					>
						<span aria-hidden="true">{item.progress.label}</span>
						<span class="rail-sr">{item.progress.spoken}</span>
					</span>
				{:else if rowCount > 0}
					<span class="rail-machine-count ws-tabular">{rowCount}</span>
				{/if}
			</span>

			<span class="rail-machine-actions">
				<GoalMenu
					{goal}
					label={`${item.name} actions`}
					bind:open={
						() => isMenuOpen,
						(v) => {
							if (v) {
								clearHoverCard();
								optionsMenuOpen = false;
								openMachineMenu = null;
								openThreadMenu = null;
							}
							openGroupMenu = v ? item.menuId : isMenuOpen ? null : openGroupMenu;
						}
					}
					onRename={item.group ? () => beginRenameGroup(item.group!) : undefined}
				/>
			</span>
		</div>

		{#if !item.collapsed && item.hasRows}
			<div class="rail-tree-list">
				{@render childItems(item.leadKey, true, false)}
				{#each item.rows as thread (threadKeyOf(thread))}
					<div class="rail-tree-item">
						{@render threadRows(thread, {
							indented: false,
							treeChild: true,
							showMachineTag: true,
							list: item.rows,
							underGoal: true
						})}
					</div>
				{/each}
				{#if item.folded.length > 0}
					<div class="rail-tree-item">
						<button
							type="button"
							class="rail-goal-fold ws-interactive"
							data-testid="rail-goal-fold"
							aria-expanded={foldOpen}
							onclick={() => {
								goalUiState.setGoalFoldOpen(item.foldKey, !foldOpen);
							}}
						>
							<span class="rail-glyph rail-chev" aria-hidden="true">
								<Icons name={foldOpen ? 'chevron-down' : 'chevron-right'} size={11} />
							</span>
							<span class="ws-tabular">{item.folded.length} more</span>
						</button>
					</div>
					{#if foldOpen}
						{#each item.folded as thread (threadKeyOf(thread))}
							<div class="rail-tree-item">
								{@render threadRows(thread, {
									indented: false,
									treeChild: true,
									showMachineTag: true,
									list: item.folded,
									underGoal: true
								})}
							</div>
						{/each}
					{/if}
				{/if}
			</div>
		{/if}
	</section>
{/snippet}

{#snippet machineGroup(machine: Machine)}
	{@const frozen = isMachineFrozen(machine)}
	{@const paused = isMachinePaused(machine)}
	{@const stopped = isMachineStopped(machine)}
	{@const stateTag = nonRunningLabel(machine)}
	{@const collapsed = workspaceStore.isMachineCollapsed(machine.slug)}
	{@const mSlice = visibleThreadsForMachine(machine.slug)}
	{@const isMenuOpen = openMachineMenu === machine.slug}
	{@const extraPending = orphanApprovals.filter(
		(a) => a.machine === machine.slug && a.status === 'pending'
	).length}
	{@const collapsedAttn = collapsed
		? resolveCollapsedAttention(mSlice.all, statusCtx, extraPending)
		: null}
	{@const repoPath = resolveMachinePath(machine, mSlice.all)}
	{@const isAwakeRunning = machine.state === 'running' && !frozen && !paused}
	{@const hasLifecycleMenu =
		frozen || paused || stopped || (isAwakeRunning && !machine.is_local)}
	{@const navId = `machine:${machine.slug}`}
	<section class="rail-machine-group">
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<div
			class="rail-machine-head ws-interactive"
			class:has-menu-open={isMenuOpen}
			class:is-stopped={stopped}
			data-nav-id={navId}
			use:contextMenuTarget={{
				label: 'Machine actions',
				build: () => machineContextMenu(machine)
			}}
			role="button"
			tabindex="0"
			aria-expanded={mSlice.totalCount > 0 ? !collapsed : undefined}
			title={repoPath ? `${machine.slug} · ${repoPath}` : machine.slug}
			onfocus={() => {
				railHasFocus = true;
				lastFocusedNavId = navId;
			}}
			onclick={() => handleMachineHeaderClick(machine, mSlice.totalCount)}
		>
			<MachineStatusGlyph
				{machine}
				snowflakeSize={12}
				override={stateTag === 'Thawing' ? 'frozen' : stateTag === 'Resuming' ? 'paused' : undefined}
				iceClass="rail-ice"
				class="rail-machine-glyph"
			/>

			<span class="rail-machine-name" class:is-muted={frozen || paused || stopped}>
				{machine.slug}
			</span>

			{#if collapsedAttn}
				{@render collapsedAttentionDot(collapsedAttn)}
			{/if}

			{#if stateTag}
				<span
					class="rail-machine-state"
					class:is-err={machine.state === 'error'}
					class:is-resting-tag={paused || frozen || stateTag === 'Resuming' || stateTag === 'Thawing'}
				>
					<span class:ws-text-shimmer={isTransitionalStateLabel(stateTag)}>
						{stateTag}
					</span>
				</span>
			{/if}

			{#if mSlice.totalCount > 0}
				<span class="rail-header-trail">
					{#if collapsed}
						<span class="rail-machine-count ws-tabular">{mSlice.totalCount}</span>
					{/if}
					<span class="rail-chev" aria-hidden="true">
						<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
					</span>
				</span>
			{/if}

			<span class="rail-machine-actions">
				<button
					type="button"
					class="rail-micro-btn ws-interactive"
					title={`New thread in ${machine.slug}`}
					aria-label={`New thread in ${machine.slug}`}
					onclick={(e) => {
						e.stopPropagation();
						handleNewThread(machine.slug);
					}}
				>
					<Icons name="plus" size={12} />
				</button>
				<button
					type="button"
					class="rail-micro-btn ws-interactive"
					title={`${machine.slug} actions`}
					aria-label={`${machine.slug} actions`}
					aria-haspopup="menu"
					aria-expanded={isMenuOpen}
					onclick={(e) => {
						e.stopPropagation();
						clearHoverCard();
						optionsMenuOpen = false;
						openThreadMenu = null;
						openGroupMenu = null;
						openMachineMenu = isMenuOpen ? null : machine.slug;
					}}
				>
					<Icons name="more" size={13} />
				</button>

				{#if isMenuOpen}
					<div
						class="rail-pop"
						role="menu"
						tabindex="-1"
						onclick={(e) => e.stopPropagation()}
						onkeydown={(e) => e.stopPropagation()}
					>
						{#if repoPath}
							<div class="rail-pop-path ws-mono" title={repoPath}>{repoPath}</div>
							<div class="rail-pop-div"></div>
						{/if}
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							onclick={() => handleNewThread(machine.slug)}
						>
							<Icons name="plus" size={12} />
							<span>New thread</span>
						</button>
						{#if isAwakeRunning}
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => handleOpenPreview(machine.slug)}
							>
								<Icons name="globe" size={12} />
								<span>Open preview</span>
							</button>
						{/if}
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							onclick={() => handleInspectMachine(machine.slug)}
						>
							<Icons name="cpu" size={12} />
							<span>Inspect machine</span>
						</button>
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							onclick={() => handleCopySsh(machine.slug)}
						>
							<Icons name="copy" size={12} />
							<span>Copy SSH command</span>
						</button>
						{#if hasLifecycleMenu}
							<div class="rail-pop-div"></div>
							{#if frozen || paused}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => void handleMachineLifecycle(machine, 'wake')}
								>
									<Icons name="play" size={12} />
									<span>{machineWakeWords(machine).verb}</span>
								</button>
							{:else if stopped}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => void handleMachineLifecycle(machine, 'start')}
								>
									<Icons name="play" size={12} />
									<span>Start</span>
								</button>
							{:else if isAwakeRunning && !machine.is_local}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => void handleMachineLifecycle(machine, 'pause')}
								>
									<Icons name="pause" size={12} />
									<span>Pause</span>
								</button>
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => void handleMachineLifecycle(machine, 'freeze')}
								>
									<Icons name="snowflake" size={12} />
									<span>Freeze</span>
								</button>
							{/if}
							{#if canChangeSize(machine)}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item ws-interactive"
									onclick={() => {
										closeMenus();
										changeSize.open(machine.slug);
									}}
								>
									<Icons name="sliders" size={12} />
									<span>Change size…</span>
								</button>
							{/if}
							{#if isAwakeRunning && !machine.is_local}
								<button
									type="button"
									role="menuitem"
									class="rail-pop-item rail-pop-item--danger ws-interactive"
									onclick={() => requestShutdownMachine(machine)}
								>
									<Icons name="power" size={12} />
									<span>Shut down</span>
								</button>
							{/if}
						{/if}
					</div>
				{/if}
			</span>
		</div>

		{#if !collapsed && mSlice.totalCount > 0}
			<div class="rail-machine-threads">
				{#each mSlice.visible as thread (thread.id)}
					{@render threadRows(thread, {
						indented: true,
						showMachineTag: false,
						list: mSlice.visible
					})}
				{/each}
				{#if mSlice.hiddenCount > 0 || (showMoreMachines[machine.slug] && mSlice.totalCount > MACHINE_THREAD_CAP)}
					<button
						type="button"
						class="rail-show-more rail-show-more--indented ws-interactive"
						onclick={() => toggleShowMore(machine.slug)}
					>
						{showMoreMachines[machine.slug]
							? 'Show fewer'
							: `Show ${mSlice.hiddenCount} more`}
					</button>
				{/if}
			</div>
		{/if}
	</section>
{/snippet}

<aside
	class="rail"
	bind:this={railEl}
	aria-label="Workspace navigation"
	ondragover={handleRailDragOver}
>
	<div class="rail-brand">
		<!-- eslint-disable svelte/no-navigation-without-resolve -- both branches call resolve() -->
		<a
			href={workspaceMode.isHosted && workspaceHost.kind !== 'desktop'
				? resolve('/projects')
				: resolve('/(workspace)/workspace')}
			class="rail-logo-link"
			title={workspaceMode.isHosted && workspaceHost.kind !== 'desktop'
				? 'Back to dashboard'
				: 'Workspace'}
			aria-label={workspaceMode.isHosted && workspaceHost.kind !== 'desktop'
				? 'Back to dashboard'
				: 'Repose workspace home'}
		>
			<Logo size="sm" mark word={false} />
			<span class="rail-brand-title">Workspace</span>
			{#if !onClose}
				<span class="rail-beta" aria-hidden="true">Beta</span>
			{/if}
		</a>
		<!-- eslint-enable svelte/no-navigation-without-resolve -->
		<div class="rail-brand-actions">
			{#if !signedOut}
			<button
				bind:this={filterToggleBtnEl}
				type="button"
				class="rail-hdr-btn ws-interactive"
				class:is-active={showSearchBar}
				title={showSearchBar ? 'Hide thread filter' : 'Filter threads'}
				aria-label={showSearchBar ? 'Hide thread filter' : 'Filter threads'}
				aria-pressed={showSearchBar}
				onclick={toggleSearch}
			>
				<Icons name="search" size={14} />
			</button>
			<button
				type="button"
				class="rail-hdr-btn ws-interactive"
				title={`New thread (${formatShortcut('⌥⇧N')})`}
				aria-label="New thread"
				onclick={() => handleNewThread()}
			>
				<Icons name="square-pen" size={14} />
			</button>
			<div class="rail-options-anchor">
				<button
					type="button"
					class="rail-hdr-btn ws-interactive"
					class:is-active={optionsMenuOpen}
					aria-haspopup="menu"
					aria-expanded={optionsMenuOpen}
					aria-label="View options"
					title="View options"
					onclick={() => {
						clearHoverCard();
						openMachineMenu = null;
						openThreadMenu = null;
						openGroupMenu = null;
						optionsMenuOpen = !optionsMenuOpen;
					}}
				>
					<Icons name="more" size={14} />
				</button>

				{#if optionsMenuOpen}
					<div class="rail-pop rail-pop--right" role="menu" aria-label="View options">
						<div class="rail-pop-heading">Group by</div>
						<button
							type="button"
							role="menuitemradio"
							aria-checked={workspaceStore.railGroupMode === 'machine'}
							class="rail-pop-item ws-interactive"
							onclick={() => setOrgMode('machine')}
						>
							<span>Machine</span>
							{#if workspaceStore.railGroupMode === 'machine'}
								<span class="rail-pop-check"><Icons name="check" size={12} /></span>
							{/if}
						</button>
						<button
							type="button"
							role="menuitemradio"
							aria-checked={workspaceStore.railGroupMode === 'groups'}
							class="rail-pop-item ws-interactive"
							onclick={() => setOrgMode('groups')}
						>
							<span>Groups</span>
							{#if workspaceStore.railGroupMode === 'groups'}
								<span class="rail-pop-check"><Icons name="check" size={12} /></span>
							{/if}
						</button>
						<button
							type="button"
							role="menuitemradio"
							aria-checked={workspaceStore.railGroupMode === 'recent'}
							class="rail-pop-item ws-interactive"
							onclick={() => setOrgMode('recent')}
						>
							<span>Recent</span>
							{#if workspaceStore.railGroupMode === 'recent'}
								<span class="rail-pop-check"><Icons name="check" size={12} /></span>
							{/if}
						</button>

						<div class="rail-pop-div"></div>
						<button
							type="button"
							role="menuitemcheckbox"
							aria-checked={bulk.active}
							class="rail-pop-item ws-interactive"
							onclick={toggleSelectMode}
						>
							<span>Select threads</span>
							{#if bulk.active}
								<span class="rail-pop-check"><Icons name="check" size={12} /></span>
							{/if}
						</button>
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							onclick={startCreateGroup}
						>
							<Icons name="plus" size={12} />
							<span>New group</span>
						</button>
						{#if canStartGoal}
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => startGoal()}
							>
								<Icons name="flag" size={12} />
								<span>New goal</span>
							</button>
						{/if}
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							disabled={workspaceStore.refreshing}
							onclick={() => {
								closeMenus();
								void workspaceStore.refreshAll(true);
							}}
						>
							<span class="rail-hdr-icon">
								<Icons name="refresh" size={12} />
							</span>
							<span>Refresh</span>
						</button>
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							onclick={() => {
								closeMenus();
								workspaceStore.paletteOpen = true;
							}}
						>
							<Icons name="search" size={12} />
							<span>Command palette</span>
							<kbd class="rail-pop-kbd">{shortcutPrefs.formatPrimary('palette')}</kbd>
						</button>
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							aria-label={terminalPanel.runningCount > 0
								? `Terminal (${terminalPanel.runningCount} running)`
								: 'Terminal'}
							onclick={() => {
								closeMenus();
								terminalPanel.toggle();
							}}
						>
							<Icons name="terminal" size={12} />
							<span>Terminal</span>
							{#if terminalPanel.runningCount > 0}
								<span class="rail-pop-count ws-tabular">{terminalPanel.runningCount}</span>
							{/if}
							<kbd class="rail-pop-kbd">{shortcutPrefs.formatPrimary('terminal')}</kbd>
						</button>
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							onclick={() => {
								closeMenus();
								shortcutsDialog.show();
							}}
						>
							<Icons name="keyboard" size={12} />
							<span>Keyboard shortcuts</span>
							<kbd class="rail-pop-kbd">{shortcutPrefs.formatPrimary('shortcuts') || '?'}</kbd>
						</button>
						<button
							type="button"
							role="menuitem"
							class="rail-pop-item ws-interactive"
							data-testid="rail-open-settings"
							onclick={() => {
								closeMenus();
								workspaceStore.openSettings();
								onSelect?.();
							}}
						>
							<Icons name="sliders" size={12} />
							<span>Workspace settings</span>
							{#if shortcutPrefs.formatPrimary('open-settings')}
								<kbd class="rail-pop-kbd">{shortcutPrefs.formatPrimary('open-settings')}</kbd>
							{/if}
						</button>
					</div>
				{/if}
			</div>
			{/if}
			{#if onClose}
				<button
					type="button"
					class="rail-hdr-btn ws-interactive"
					title="Close sidebar (Esc)"
					aria-label="Close sidebar"
					onclick={onClose}
				>
					<Icons name="x" size={14} />
				</button>
			{:else}
				<!-- The rail's own toggle sits in the rail; the thread header shows it only while the rail is hidden. -->
				<button
					type="button"
					class="rail-hdr-btn ws-interactive"
					title={shortcutPrefs.formatPrimary('sidebar')
						? `Hide sidebar (${shortcutPrefs.formatPrimary('sidebar')})`
						: 'Hide sidebar'}
					aria-label="Hide sidebar"
					data-testid="hide-sidebar"
					onclick={() => {
						closeMenus();
						workspaceStore.railOpen = false;
					}}
				>
					<Icons name="sidebar" size={14} />
				</button>
			{/if}
		</div>
	</div>

	{#if showSearchBar}
		<div class="rail-search-bar">
			<div class="rail-filter-wrap">
				<span class="rail-filter-icon" aria-hidden="true">
					<Icons name="search" size={12} />
				</span>
				<textarea
					bind:this={searchInputEl}
					rows="1"
					class="rail-filter-input ws-scroll"
					placeholder="Filter or describe a thread…"
					aria-label="Filter threads"
					autocomplete="off"
					spellcheck="false"
					enterkeyhint="search"
					bind:value={searchQuery}
					onkeydown={handleSearchKeyDown}
				></textarea>
				<button
					type="button"
					class="rail-filter-clear ws-interactive"
					aria-label={searchQuery ? 'Clear filter' : 'Close filter'}
					title={searchQuery ? 'Clear filter' : 'Close filter'}
					onclick={() => {
						if (searchQuery) {
							searchQuery = '';
							searchInputEl?.focus();
						} else {
							searchOpen = false;
						}
					}}
				>
					<Icons name="x" size={11} />
				</button>
			</div>
		</div>
	{/if}

	{#if bulk.active}
		<div class="rail-bulk-strip" bind:this={bulkStripWrapEl}>
			<BulkSelectStrip {bulk} />
		</div>
	{/if}

	<div class="rail-body-wrap">
		{#if dragScrollDir === 'up'}
			<div
				class="rail-drag-scroll-cue rail-drag-scroll-cue--top"
				aria-hidden="true"
				data-testid="rail-drag-scroll-up"
			>
				<Icons name="chevron-up" size={12} />
			</div>
		{/if}
		<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
		<div
			class="rail-body ws-scroll"
			class:has-bulk-bar={bulk.active && bulk.count > 0}
			bind:this={railBodyEl}
		role="region"
		aria-label="Threads"
		use:contextMenuTarget={{ label: 'Sidebar', build: sidebarContextMenu }}
		onscroll={clearHoverCard}
		onfocusin={(e) => {
			railHasFocus = true;
			if (e.target instanceof HTMLElement) {
				const navEl = e.target.closest<HTMLElement>('[data-nav-id]');
				if (navEl?.dataset.navId) {
					lastFocusedNavId = navEl.dataset.navId;
				}
			}
		}}
		onfocusout={(e) => {
			if (
				railBodyEl &&
				e.relatedTarget instanceof Node &&
				!railBodyEl.contains(e.relatedTarget)
			) {
				railHasFocus = false;
			}
		}}
		onkeydown={handleRailBodyKeyDown}
	>
		{#if signedOut}
			<!-- Signed out on Desktop: keep the rail body empty so local groups never leak across accounts. -->
		{:else if trimmedQuery}
			{@render filteredList()}
			<!-- Below the results, so a question that comes in moves none of them. -->
			{@render approvalRows()}
		{:else}
		{@render approvalRows()}

		{#if showGoalsBar}
			<section class="rail-section rail-section--goals" aria-label="Goals">
				<div class="rail-goals-bar" class:is-active={workspaceStore.goalListOpen}>
					<button
						type="button"
						class="rail-goals-entry ws-interactive"
						data-nav-id="goals:all"
						data-testid="rail-goals-entry"
						aria-current={workspaceStore.goalListOpen ? 'page' : undefined}
						onfocus={() => {
							railHasFocus = true;
							lastFocusedNavId = 'goals:all';
						}}
						onclick={() => {
							closeMenus();
							clearHoverCard();
							workspaceStore.openGoalList();
							onSelect?.();
						}}
					>
						<span class="rail-group-glyph" aria-hidden="true">
							<Icons name="flag" size={12} />
						</span>
						<span class="rail-goals-label">Goals</span>
						{#if activeGoalCount > 0}
							<span class="rail-sec-count ws-tabular">{activeGoalCount}</span>
						{/if}
					</button>
					{#if canStartGoal}
						<button
							type="button"
							class="rail-micro-btn rail-goals-add ws-interactive"
							data-testid="rail-new-goal"
							title="New goal"
							aria-label="New goal"
							onclick={(e) => {
								e.stopPropagation();
								startGoal();
							}}
						>
							<Icons name="plus" size={12} />
						</button>
					{/if}
				</div>

				{#if workspaceStore.railGroupMode !== 'groups' && activeRailGoals.length > 0}
					<div class="rail-groups rail-goals-list">
						{#each activeRailGoals as item (item.leadKey)}
							{@render goalRailRow(item)}
						{/each}
					</div>
				{/if}
			</section>
		{/if}

		{#if workspaceStore.railGroupMode === 'machine'}
			{#if activeMachines.length > 0}
				<div class="rail-machines">
					{#each activeMachines as machine (machine.slug)}
						{@render machineGroup(machine)}
					{/each}
				</div>
			{:else if stoppedMachines.length === 0 && !signedOut}
				<div class="rail-empty">
					<p>No machines</p>
				</div>
			{/if}

			{#if stoppedMachines.length > 0}
				<section class="rail-section rail-section--done rail-section--stopped">
					<button
						type="button"
						class="rail-done-toggle ws-interactive"
						data-nav-id="shelf:stopped"
						aria-expanded={stoppedOpen}
						onfocus={() => {
							lastFocusedNavId = 'shelf:stopped';
						}}
						onclick={() => {
							stoppedExpanded = !stoppedExpanded;
						}}
					>
						<span class="rail-chev" aria-hidden="true">
							<Icons name={stoppedOpen ? 'chevron-down' : 'chevron-right'} size={11} />
						</span>
						<span>Stopped</span>
						<span class="rail-sec-count ws-tabular">{stoppedMachines.length}</span>
					</button>
					{#if stoppedOpen}
						<div class="rail-machines rail-machines--stopped">
							{#each stoppedMachines as machine (machine.slug)}
								{@render machineGroup(machine)}
							{/each}
						</div>
					{/if}
				</section>
			{/if}
		{:else if workspaceStore.railGroupMode === 'groups'}
			{#if creatingGroup}
				<form
					class="rail-group-create-form"
					onsubmit={(e) => {
						e.preventDefault();
						commitCreateGroup();
					}}
				>
					<input
						type="text"
						class="rail-rename-input"
						placeholder="Group name…"
						aria-label="New group name"
						use:autofocusInput
						bind:value={newGroupDraft}
						onblur={commitCreateGroup}
					/>
				</form>
			{/if}

			{#if goalSections.length > 0}
				<div class="rail-groups">
					{#each goalSections as sec (sec.group.id)}
						{@const goal = sec.goal}
						{@const progress = goal ? goalProgress(goal) : undefined}
						{@const foldOpen = goalUiState.getGoalFoldOpen(sec.group.id)}
						{@const rowCount = sec.rows.length + sec.folded.length}
						{@const hasRows = rowCount + sec.leadChildren > 0}
						{@const collapsed = sec.group.collapsed}
						{@const isMenuOpen = openGroupMenu === sec.group.id}
						{@const isRenaming = renamingGroupId === sec.group.id}
						{@const navId = `group:${sec.group.id}`}
						{@const canMoveUp = canMoveGroup(sec.group.id, -1)}
						{@const canMoveDown = canMoveGroup(sec.group.id, 1)}
						{@const bundleOver =
							dragOverGroupId === sec.group.id && draggingThreadKeys.length > 1}
						<!-- svelte-ignore a11y_no_static_element_interactions -->
						<section
							class="rail-group-block"
							class:is-drop-target={dragOverGroupId === sec.group.id}
							class:is-landed={recentlyLandedGroupId === sec.group.id}
							class:is-dragging={draggingGroupId === sec.group.id}
							class:is-group-drop-before={dragOverGroupDrop?.id === sec.group.id &&
								dragOverGroupDrop.position === 'before'}
							class:is-group-drop-after={dragOverGroupDrop?.id === sec.group.id &&
								dragOverGroupDrop.position === 'after'}
							data-group-id={sec.group.id}
							data-goal-lead={goal?.lead_thread_id}
							ondragover={(e) => handleGroupDragOver(e, sec.group.id)}
							ondragleave={(e) => handleGroupDragLeave(e, sec.group.id)}
							ondrop={(e) => handleGroupDrop(e, sec.group.id)}
						>
							<!-- svelte-ignore a11y_click_events_have_key_events -->
							<div
								class="rail-group-head ws-interactive"
								class:has-menu-open={isMenuOpen}
								class:is-open-goal={sec.isOpen}
								aria-current={sec.isOpen ? 'page' : undefined}
								data-nav-id={navId}
								data-testid={goal ? 'rail-goal-row' : undefined}
								use:contextMenuTarget={{
									label: goal ? 'Goal actions' : 'Group actions',
									build: () =>
										goal
											? goalContextMenu(goal, sec.group, sec.isOpen)
											: groupContextMenu(sec.group, sec.threads)
								}}
								draggable={!isRenaming && !isMenuOpen && !bulk.active}
								role="button"
								tabindex="0"
								aria-expanded={hasRows ? !collapsed : undefined}
								onfocus={() => {
									railHasFocus = true;
									lastFocusedNavId = navId;
								}}
								ondragstart={(e) => {
									if (!isRenaming && !isMenuOpen) handleGroupHeaderDragStart(e, sec.group.id);
								}}
								ondragend={handleGroupHeaderDragEnd}
								onclick={() => {
									if (isRenaming) return;
									// Whole-row click opens a goal; the dedicated fold chevron folds its workers (UX-13).
									if (goal) {
										openGoal(goal);
										return;
									}
									const current = freshOrg();
									const next = toggleGroupCollapsed(current, sec.group.id);
									if (next !== current) commitOrg(next);
								}}
								ondblclick={(e) => {
									if (goal) return;
									e.stopPropagation();
									beginRenameGroup(sec.group);
								}}
							>
								{#if goal && hasRows}
									<button
										type="button"
										class="rail-goal-fold-btn ws-interactive"
										data-testid="rail-goal-fold-btn"
										aria-label={collapsed ? `Expand ${sec.displayName}` : `Collapse ${sec.displayName}`}
										aria-expanded={!collapsed}
										onclick={(e) => {
											e.stopPropagation();
											const current = freshOrg();
											const next = toggleGroupCollapsed(current, sec.group.id);
											if (next !== current) commitOrg(next);
										}}
										onkeydown={(e) => {
											if (e.key === 'Enter' || e.key === ' ') e.stopPropagation();
										}}
									>
										<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={12} />
									</button>
								{:else}
									<span class="rail-group-glyph" aria-hidden="true">
										<Icons name={goal ? 'flag' : 'layers'} size={12} />
									</span>
								{/if}

								{#if isRenaming}
									<input
										type="text"
										class="rail-rename-input"
										use:autofocusInput
										bind:value={renameDraft}
										aria-label="Rename group"
										onclick={(e) => e.stopPropagation()}
										onkeydown={(e) => {
											e.stopPropagation();
											if (e.key === 'Enter') {
												e.preventDefault();
												commitRenameGroup(sec.group);
											} else if (e.key === 'Escape') {
												e.preventDefault();
												renamingGroupId = null;
											}
										}}
										onblur={() => commitRenameGroup(sec.group)}
									/>
								{:else}
									<span class="rail-group-name" title={sec.displayName}>{sec.displayName}</span>

									{#if sec.group.pinned}
										<span class="rail-pin-mark" title="Pinned group" aria-label="Pinned group">
											<Icons name="pin" size={10} />
										</span>
									{/if}

									{#if !sec.state && collapsed && sec.attention}
										{@render collapsedAttentionDot(sec.attention)}
									{/if}

									<span class="rail-header-trail">
										{#if sec.state}
											{@render goalStateMark(sec.state, collapsed, hasRows)}
										{/if}
										{#if bundleOver}
											<span class="ws-bulk-drop-badge ws-tabular" data-testid="ws-bulk-drop-badge">
												+{draggingThreadKeys.length}
											</span>
										{:else if progress?.label}
											<span
												class="rail-machine-count ws-tabular"
												data-testid="rail-goal-progress"
												title={progress.spoken}
											>
												<span aria-hidden="true">{progress.label}</span>
												<span class="rail-sr">{progress.spoken}</span>
											</span>
										{:else if !goal}
											<span class="rail-machine-count ws-tabular">{sec.threads.length}</span>
										{:else if rowCount > 0}
											<!-- A goal with no steps yet counts its workers: the lead is the row itself. -->
											<span class="rail-machine-count ws-tabular">{rowCount}</span>
										{/if}
										{#if !goal && rowCount > 0}
											<span class="rail-chev" aria-hidden="true">
												<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
											</span>
										{/if}
									</span>

									{#if goal}
										<span class="rail-machine-actions">
											<GoalMenu
												{goal}
												label={`${sec.displayName} actions`}
												bind:open={
													() => isMenuOpen,
													(v) => {
														if (v) {
															clearHoverCard();
															optionsMenuOpen = false;
															openMachineMenu = null;
															openThreadMenu = null;
														}
														openGroupMenu = v ? sec.group.id : isMenuOpen ? null : openGroupMenu;
													}
												}
												onRename={() => beginRenameGroup(sec.group)}
											/>
										</span>
									{:else}
									<span class="rail-machine-actions">
										<button
											type="button"
											class="rail-micro-btn ws-interactive"
											title={`New thread in ${sec.group.name}`}
											aria-label={`New thread in ${sec.group.name}`}
											onclick={(e) => {
												e.stopPropagation();
												handleNewThreadInGroup(sec.group, sec.threads);
											}}
										>
											<Icons name="plus" size={12} />
										</button>
										<button
											type="button"
											class="rail-micro-btn ws-interactive"
											title={`${sec.group.name} actions`}
											aria-label={`${sec.group.name} actions`}
											aria-haspopup="menu"
											aria-expanded={isMenuOpen}
											onclick={(e) => {
												e.stopPropagation();
												clearHoverCard();
												optionsMenuOpen = false;
												openMachineMenu = null;
												openThreadMenu = null;
												openGroupMenu = isMenuOpen ? null : sec.group.id;
											}}
										>
											<Icons name="more" size={13} />
										</button>

										{#if isMenuOpen}
											<div
												class="rail-pop"
												role="menu"
												tabindex="-1"
												onclick={(e) => e.stopPropagation()}
												onkeydown={(e) => e.stopPropagation()}
											>
												{#if canStartGoal}
													<button
														type="button"
														role="menuitem"
														class="rail-pop-item ws-interactive"
														onclick={() => startGoal({ groupId: sec.group.id })}
													>
														<Icons name="flag" size={12} />
														<span>Give this group a goal</span>
													</button>
													<div class="rail-pop-div"></div>
												{/if}
												<button
													type="button"
													role="menuitem"
													class="rail-pop-item ws-interactive"
													onclick={() => handleNewThreadInGroup(sec.group, sec.threads)}
												>
													<Icons name="plus" size={12} />
													<span>New thread</span>
												</button>
												<button
													type="button"
													role="menuitem"
													class="rail-pop-item ws-interactive"
													onclick={() => beginRenameGroup(sec.group)}
												>
													<Icons name="edit" size={12} />
													<span>Rename group</span>
												</button>
												<button
													type="button"
													role="menuitem"
													class="rail-pop-item ws-interactive"
													onclick={() => {
														const current = freshOrg();
														const next = toggleGroupPinned(current, sec.group.id);
														if (next !== current) commitOrg(next);
														closeMenus();
													}}
												>
													<Icons name="pin" size={12} />
													<span>{sec.group.pinned ? 'Unpin group' : 'Pin group'}</span>
												</button>
												{#if canMoveUp}
													<button
														type="button"
														role="menuitem"
														class="rail-pop-item ws-interactive"
														onclick={() => {
															const current = freshOrg();
															const next = moveGroupByStep(current, sec.group.id, -1);
															if (next !== current) commitOrg(next);
															closeMenus();
														}}
													>
														<Icons name="arrow-up" size={12} />
														<span>Move up</span>
													</button>
												{/if}
												{#if canMoveDown}
													<button
														type="button"
														role="menuitem"
														class="rail-pop-item ws-interactive"
														onclick={() => {
															const current = freshOrg();
															const next = moveGroupByStep(current, sec.group.id, 1);
															if (next !== current) commitOrg(next);
															closeMenus();
														}}
													>
														<Icons name="arrow-down" size={12} />
														<span>Move down</span>
													</button>
												{/if}
												{#if sec.threads.length > 0}
													<button
														type="button"
														role="menuitem"
														class="rail-pop-item ws-interactive"
														onclick={() => void settleGroupThreads(sec.group)}
													>
														<Icons name="check" size={12} />
														<span>Mark all done</span>
													</button>
												{/if}
												<div class="rail-pop-div"></div>
												<button
													type="button"
													role="menuitem"
													class="rail-pop-item rail-pop-item--danger ws-interactive"
													onclick={() => handleUngroup(sec.group)}
												>
													<Icons name="trash" size={12} />
													<span>Ungroup</span>
												</button>
											</div>
										{/if}
									</span>
									{/if}
								{/if}
							</div>

							{#if !collapsed && hasRows}
								<div class="rail-tree-list">
									{#if sec.leadKey}{@render childItems(sec.leadKey, true, false)}{/if}
									{#each sec.rows as thread (threadKeyOf(thread))}
										<div class="rail-tree-item">
											{@render threadRows(thread, {
												indented: false,
												treeChild: true,
												showMachineTag: true,
												list: sec.rows,
												underGoal: Boolean(goal)
											})}
										</div>
									{/each}
									{#if sec.folded.length > 0}
										<div class="rail-tree-item">
											<button
												type="button"
												class="rail-goal-fold ws-interactive"
												data-testid="rail-goal-fold"
												aria-expanded={foldOpen}
												onclick={() => {
													goalUiState.setGoalFoldOpen(sec.group.id, !foldOpen);
												}}
											>
												<span class="rail-glyph rail-chev" aria-hidden="true">
													<Icons name={foldOpen ? 'chevron-down' : 'chevron-right'} size={11} />
												</span>
												<span class="ws-tabular">{sec.folded.length} more</span>
											</button>
										</div>
										{#if foldOpen}
											{#each sec.folded as thread (threadKeyOf(thread))}
												<div class="rail-tree-item">
													{@render threadRows(thread, {
														indented: false,
														treeChild: true,
														showMachineTag: true,
														list: sec.folded
													})}
												</div>
											{/each}
										{/if}
									{/if}
								</div>
							{:else if !collapsed && !hasRows && (!goal || draggingThreadKey)}
								<div class="rail-group-empty">
									{draggingThreadKeys.length > 1
										? `Drop ${draggingThreadKeys.length} threads here`
										: draggingThreadKeys.length === 1
											? 'Drop thread here'
											: 'No open threads'}
								</div>
							{/if}
						</section>
					{/each}
				</div>
			{/if}

			{#if groupsView.ungrouped.length > 0 || draggingThreadKeys.some((k) => Boolean(findGroupForThread(orgState.groups, k)))}
				<!-- svelte-ignore a11y_no_static_element_interactions -->
				<section
					class="rail-section rail-section--ungrouped"
					class:is-drop-target={dragOverGroupId === UNGROUPED_DROP_ID}
					class:is-landed={recentlyLandedGroupId === UNGROUPED_DROP_ID}
					ondragover={(e) => handleGroupDragOver(e, UNGROUPED_DROP_ID)}
					ondragleave={(e) => handleGroupDragLeave(e, UNGROUPED_DROP_ID)}
					ondrop={(e) => handleGroupDrop(e, UNGROUPED_DROP_ID)}
				>
					<div class="rail-sec-head">
						<span class="rail-sec-label">Ungrouped</span>
						<span class="rail-sec-count ws-tabular">{groupsView.ungrouped.length}</span>
					</div>
					{#if groupsView.ungrouped.length > 0}
						{#each groupsView.ungrouped as thread (threadKeyOf(thread))}
							{@render threadRows(thread, { indented: false, showMachineTag: true, list: groupsView.ungrouped })}
						{/each}
					{:else}
						<div class="rail-group-empty">Drop to remove from group</div>
					{/if}
				</section>
			{:else if groupsView.sections.length === 0}
				<div class="rail-empty">
					<p>No active threads</p>
				</div>
			{/if}
		{:else}
			<!-- Most recent (flat triage/inbox shelves) -->
			{#if recentOpenShelves.pinned.length > 0}
				<section class="rail-section">
					<div class="rail-sec-head">
						<span class="rail-sec-label">Pinned</span>
						<span class="rail-sec-count ws-tabular">{recentOpenShelves.pinned.length}</span>
					</div>
					{#each recentOpenShelves.pinned as thread (threadKeyOf(thread))}
						{@render threadRows(thread, { indented: false, showMachineTag: true, list: recentOpenShelves.pinned })}
					{/each}
				</section>
			{/if}

			{#if recentOpenShelves.active.length > 0}
				<section class="rail-section">
					<div class="rail-sec-head">
						<span class="rail-sec-label">Active</span>
						<span class="rail-sec-count ws-tabular">{recentOpenShelves.active.length}</span>
					</div>
					{#each recentOpenShelves.active as thread (threadKeyOf(thread))}
						{@render threadRows(thread, { indented: false, showMachineTag: true, list: recentOpenShelves.active })}
					{/each}
				</section>
			{/if}

			{#if !signedOut && recentOpenShelves.pinned.length === 0 && recentOpenShelves.active.length === 0 && activeRailGoals.length === 0 && orphanApprovals.length === 0}
				<div class="rail-empty">
					<p>No active threads</p>
				</div>
			{/if}
		{/if}

		{#if recentShelves.settled.length > 0}
			<section class="rail-section rail-section--done">
				<button
					type="button"
					class="rail-done-toggle ws-interactive"
					data-nav-id="shelf:settled"
					aria-expanded={settledExpanded}
					onfocus={() => {
						lastFocusedNavId = 'shelf:settled';
					}}
					onclick={() => {
						settledExpanded = !settledExpanded;
					}}
				>
					<span class="rail-chev" aria-hidden="true">
						<Icons name={settledExpanded ? 'chevron-down' : 'chevron-right'} size={11} />
					</span>
					<span>Done</span>
					<span class="rail-sec-count ws-tabular">{recentShelves.settled.length}</span>
				</button>
				{#if settledExpanded}
					<div class="rail-shelf-rows">
						{#each settledPage.visible as thread (threadKeyOf(thread))}
							{@render threadRows(thread, { indented: false, showMachineTag: true })}
						{/each}
						{#if settledPage.remaining > 0}
							<button
								type="button"
								class="rail-show-more ws-interactive"
								onclick={() => {
									settledLimit += SETTLED_PAGE_STEP;
								}}
							>
								Show {settledPage.nextIncrement} more
							</button>
						{/if}
					</div>
				{:else if activeSettledThread}
					<div class="rail-shelf-rows">
						{@render threadRows(activeSettledThread, { indented: false, showMachineTag: true })}
					</div>
				{/if}
			</section>
		{/if}
		{/if}
	</div>
		{#if dragScrollDir === 'down'}
			<div
				class="rail-drag-scroll-cue rail-drag-scroll-cue--bottom"
				class:has-bulk-bar={bulk.active && bulk.count > 0}
				aria-hidden="true"
				data-testid="rail-drag-scroll-down"
			>
				<Icons name="chevron-down" size={12} />
			</div>
		{/if}
	</div>

	{#if searchFoot}
		<div class="rail-search-foot">
			{#if searchFoot === 'find'}
				<button type="button" class="rail-search-act is-primary ws-interactive" onclick={findByDescription}>
					<span>Find by description</span>
					<kbd class="ws-kbd">{formatShortcut('↵')}</kbd>
				</button>
			{:else if searchFoot === 'search'}
				<button type="button" class="rail-search-act is-primary ws-interactive" onclick={searchMessages}>
					<span>Search messages</span>
					<kbd class="ws-kbd">{formatShortcut('↵')}</kbd>
				</button>
				<button type="button" class="rail-search-act ws-interactive" onclick={findByDescription}>
					<span>Find by description</span>
					<kbd class="ws-kbd">{formatShortcut('⌘↵')}</kbd>
				</button>
			{:else}
				<button type="button" class="rail-search-act ws-interactive" onclick={searchMessages}>
					<span>Search messages</span>
					<kbd class="ws-kbd">{formatShortcut('⌘⇧F')}</kbd>
				</button>
			{/if}
		</div>
	{/if}

	<BulkActionBar {bulk} groups={bulkMenuGroups} />

	<DesktopUpdateTrigger part="row" />

	<div
		class="rail-footer"
		class:is-hosted={workspaceMode.isHosted && workspaceHost.kind !== 'desktop'}
	>
		{#if !signedOut}
			<button
				type="button"
				class="rail-new-machine ws-interactive"
				onclick={() => {
					closeMenus();
					workspaceStore.newMachineModalOpen = true;
				}}
			>
				<Icons name="plus" size={13} />
				<span>New machine</span>
			</button>
		{/if}

		<div class="rail-foot-right">
			{#if showOfflineBadge}
				<span
					class="rail-offline"
					role="status"
					title="Offline — waiting for network connection"
				>
					<span class="ws-dot-err" aria-hidden="true"></span>
					<span>Offline</span>
				</span>
			{/if}

			<button
				type="button"
				class="rail-foot-icon ws-interactive"
				title={`Theme: ${themeLabel}`}
				aria-label={`Switch theme, current ${themeLabel}`}
				onclick={cycleTheme}
			>
				<Icons
					name={theme.choice === 'light' ? 'sun' : theme.choice === 'dark' ? 'moon' : 'monitor'}
					size={14}
				/>
			</button>

			<DesktopUpdateTrigger part="icon" />

			{#if workspaceMode.isHosted && workspaceHost.kind !== 'desktop'}
				<a
					href={resolve('/download')}
					class="rail-foot-icon ws-interactive"
					title="Download Repose Desktop"
					aria-label="Download Repose Desktop"
					data-testid="rail-download-desktop"
				>
					<Icons name="download" size={14} />
				</a>
				<a
					href={resolve('/projects')}
					class="rail-account-link ws-interactive"
					title="Projects"
				>
					<Icons name="grid" size={13} />
					<span>Projects</span>
				</a>
			{:else}
				<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
				<a
					href={hostedDashboardUrl('/projects')}
					target="_blank"
					rel="noopener noreferrer"
					class="rail-account-link ws-interactive"
					title="Account & Billing"
					onclick={(e) => {
						e.preventDefault();
						void workspaceHost.openExternal(hostedDashboardUrl('/projects'));
					}}
				>
					<span>Account</span>
					<Icons name="external" size={11} />
				</a>
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			{/if}
		</div>
	</div>

	<ThreadHoverCard
		thread={hoveredThread}
		machine={hoveredThreadMachine}
		status={hoveredThreadStatus}
		anchorRect={hoveredAnchorRect}
		terminalCount={hoveredThreadTerminals}
		approvalSummary={hoveredThread ? approvalSummaryForThread(hoveredThread) : ''}
		groupName={hoveredThreadGroup}
		parentTitle={hoveredParentTitle}
		subagentSummary={hoveredSubagentSummary}
	/>

	<ConfirmDialog
		open={pendingShutdownMachine !== null}
		title={pendingShutdownMachine ? `Shut down ${pendingShutdownMachine.slug}?` : 'Shut down machine?'}
		description={pendingShutdownMachine
			? shutdownMachineDescription(
					pendingShutdownMachine.slug,
					countActiveThreadsForMachine(workspaceStore.threads, pendingShutdownMachine.slug)
				)
			: undefined}
		confirmLabel="Shut down"
		busyLabel="Shutting down…"
		tone="danger"
		busy={busyShutdown}
		testid="ws-confirm-shutdown-machine"
		onconfirm={() => void executeShutdownMachine()}
		onclose={() => {
			if (!busyShutdown) pendingShutdownMachine = null;
		}}
	/>

	<ConfirmDialog
		open={pendingDeleteThread !== null}
		title="Delete thread?"
		description={pendingDeleteThread ? deleteThreadDescription(pendingDeleteThread.title) : undefined}
		confirmLabel="Delete"
		busyLabel="Deleting…"
		tone="danger"
		busy={busyDeleteThread}
		testid="ws-confirm-delete-thread"
		onconfirm={() => void executeDeleteThread()}
		onclose={() => {
			if (!busyDeleteThread) pendingDeleteThread = null;
		}}
	/>
</aside>

<style>
	.rail-sr {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
	.rail {
		display: flex;
		flex-direction: column;
		height: 100%;
		width: 100%;
		container-type: inline-size;
		container-name: rail;
		background: var(--ws-rail-bg);
		color: var(--ws-ink);
		user-select: none;
		overflow: hidden;
	}

	/* 48px aligned header */
	.rail-brand {
		position: relative;
		z-index: 40;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		padding: 0 8px 0 12px;
		border-bottom: 1px solid var(--ws-border-strong);
		flex: none;
	}

	.rail-logo-link {
		display: inline-flex;
		align-items: center;
		flex: 0 1 auto;
		gap: 6px;
		min-width: 0;
		text-decoration: none;
		color: var(--ws-ink);
	}

	.rail-brand-title {
		font-size: 13.5px;
		font-weight: 600;
		letter-spacing: -0.015em;
		line-height: 1;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.rail-beta {
		display: inline-flex;
		align-items: center;
		height: 17px;
		padding: 0 5px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 999px;
		font-size: 10px;
		font-weight: 500;
		line-height: 1;
		letter-spacing: 0.01em;
		color: var(--ws-ink-3);
		white-space: nowrap;
		user-select: none;
	}

	@container rail (max-width: 259px) {
		.rail-beta {
			display: none;
		}
	}

	@container rail (max-width: 224px) {
		.rail-brand-title {
			display: none;
		}
	}

	.rail-brand-actions {
		display: inline-flex;
		align-items: center;
		gap: 1px;
		flex: none;
	}

	.rail-hdr-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-hdr-btn:hover:not(:disabled) {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
	}
	.rail-hdr-btn.is-active {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}
	.rail-hdr-btn:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.rail-hdr-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.rail-options-anchor {
		position: relative;
		flex: none;
	}

	/* On-demand inline filter bar (shown only when Search is toggled or query is non-empty) */
	.rail-search-bar {
		display: flex;
		align-items: center;
		padding: 8px 8px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.rail-filter-wrap {
		position: relative;
		display: flex;
		align-items: flex-start;
		flex: 1;
		min-width: 0;
		min-height: 30px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
	}
	.rail-filter-wrap:focus-within {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.rail-filter-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 28px;
		padding-left: 8px;
		color: var(--ws-ink-3);
		pointer-events: none;
		flex: none;
	}

	.rail-filter-input {
		flex: 1;
		min-width: 0;
		box-sizing: border-box;
		height: 18px;
		/* A margin, not padding: scrolled text would show through padding as half a line. */
		margin: 5px 0;
		padding: 0 6px;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		overflow-wrap: anywhere;
		resize: none;
		outline: none;
	}
	.rail-filter-input::placeholder {
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.rail-filter-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		margin: 3px 3px 0 0;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-filter-clear:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
	}

	/* Scroll body */
	.rail-body-wrap {
		position: relative;
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}

	.rail-body {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
		padding: 8px 8px 16px;
	}

	.rail-drag-scroll-cue {
		position: absolute;
		left: 50%;
		transform: translateX(-50%);
		z-index: 25;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 18px;
		border-radius: var(--ws-radius-pill);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-pop-bg);
		color: var(--ws-ink-2);
		box-shadow: var(--ws-pop-shadow);
		pointer-events: none;
	}

	.rail-drag-scroll-cue--top {
		top: 6px;
	}

	.rail-drag-scroll-cue--bottom {
		bottom: 8px;
	}

	.rail-drag-scroll-cue--bottom.has-bulk-bar {
		bottom: 58px;
	}

	.rail-section {
		margin-bottom: 12px;
	}

	.rail-section--needs {
		margin-bottom: 14px;
	}

	.rail-section--ungrouped {
		margin-top: 10px;
	}

	.rail-section--done {
		margin-top: 12px;
		margin-bottom: 0;
	}

	.rail-sec-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 2px 8px 5px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		letter-spacing: 0.01em;
		color: var(--ws-ink-3);
	}

	.rail-sec-label {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.rail-sec-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	/* Unattached cross-machine Needs You rows */
	.rail-needs-row {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 7px 9px;
		margin-bottom: 3px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-needs-row:hover {
			background: var(--ws-hover-rail);
		}
	}
	.rail-needs-row.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
	}

	/* What a filter finds outside the list of titles, as rows of the same height. */
	.rail-hit-row {
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
	}
	.rail-hit-row.has-opening {
		height: 46px;
	}
	.rail-hit-text {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.rail-hit-text .rail-thread-title {
		flex: none;
	}
	.rail-hit-opening {
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.rail-search-state {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--ws-ink-3);
	}
	.rail-search-hairline {
		height: 1px;
		margin: 6px 8px;
		background: var(--ws-border-soft);
	}
	.rail-search-note {
		margin: 8px 9px 2px;
		font-size: var(--ws-text-xs);
		line-height: 15px;
		color: var(--ws-ink-3);
	}
	.rail-finder-looking,
	.rail-finder-none {
		display: flex;
		align-items: center;
		gap: 6px;
		min-height: 28px;
		margin: 0;
		padding: 0 8px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
	}
	.rail-finder-blank {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 7px;
		height: 46px;
		box-sizing: border-box;
		padding: 0 10px 0 28px;
	}
	.rail-finder-blank > span {
		height: 7px;
		width: 72%;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-hover-rail);
	}
	.rail-finder-blank > span + span {
		width: 48%;
	}
	/* Outside the scrolling list: it takes room from the end of the list and moves no row. */
	.rail-search-foot {
		display: flex;
		flex-direction: column;
		flex: none;
		padding: 4px 8px;
		border-top: 1px solid var(--ws-border-soft);
	}
	.rail-search-act {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	.rail-search-act.is-primary {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.rail-search-act:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-search-act:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
	}

	.rail-needs-top {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
	}

	.rail-needs-title {
		flex: 1;
		min-width: 0;
		font-size: var(--ws-text-sm);
		line-height: 17px;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.rail-needs-sub {
		display: flex;
		align-items: center;
		gap: 5px;
		padding-left: 13px;
		min-width: 0;
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-2);
	}

	.rail-needs-action {
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* Collapsible Machine & Group Headers (32px / h-8, zero-shift swap) */
	.rail-machines,
	.rail-groups {
		display: flex;
		flex-direction: column;
		gap: 4px;
	}

	.rail-machines--stopped {
		gap: 2px;
		margin-top: 2px;
	}

	.rail-section--stopped {
		margin-top: 10px;
	}

	.rail-machine-group,
	.rail-group-block {
		position: relative;
		display: flex;
		flex-direction: column;
	}
	.rail-machine-group:has(.has-menu-open),
	.rail-group-block:has(.has-menu-open),
	.rail-tree-item:has(.has-menu-open),
	.rail-sub-item:has(.has-menu-open),
	.rail-subthreads:has(.has-menu-open) {
		z-index: 50;
	}

	.rail-machine-head,
	.rail-group-head {
		position: relative;
		display: flex;
		align-items: center;
		gap: 7px;
		width: 100%;
		box-sizing: border-box;
		height: 32px;
		padding: 0 10px 0 8px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}
	.rail-machine-head.has-menu-open,
	.rail-group-head.has-menu-open {
		background: var(--ws-hover-rail);
		z-index: 50;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-machine-head:hover,
		.rail-group-head:hover {
			background: var(--ws-hover-rail);
		}
	}

	.rail-machine-head:focus-visible,
	.rail-group-head:focus-visible,
	.rail-thread:focus-visible,
	.rail-needs-row:focus-visible,
	.rail-done-toggle:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}

	.rail-machine-glyph,
	.rail-group-glyph,
	.rail-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 14px;
		flex: none;
	}

	.rail-group-glyph {
		color: var(--ws-ink-3);
	}

	.rail-ice {
		display: inline-flex;
		color: var(--hk-ice-ink);
	}

	.rail-trig {
		color: var(--ws-ink-3);
	}

	.rail-machine-name,
	.rail-group-name {
		flex: 1;
		min-width: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.rail-machine-name.is-muted,
	.rail-machine-head.is-stopped .rail-machine-name {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-machine-head:hover .rail-machine-name.is-muted,
		.rail-machine-head.is-stopped:hover .rail-machine-name {
			color: var(--ws-ink);
		}
	}

	.rail-hidden-attn {
		display: inline-flex;
		flex: none;
	}

	.rail-machine-state {
		flex: none;
		margin-left: auto;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}
	.rail-machine-state.is-err {
		color: var(--hk-err);
	}

	/* Flush-right trailing indicators; hover actions overlay cleanly with zero idle space reserved */
	.rail-header-trail {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		margin-left: auto;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}
	.rail-machine-state + .rail-header-trail {
		margin-left: 0;
	}

	.rail-machine-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.rail-machine-actions {
		position: absolute;
		right: 6px;
		top: 50%;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		gap: 1px;
		padding-left: 10px;
		border-radius: var(--ws-radius-sm);
		background: linear-gradient(90deg, transparent 0%, var(--ws-rail-action-bg) 20%);
		opacity: 0;
		pointer-events: none;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}

	.rail-machine-head:focus-visible .rail-machine-state,
	.rail-machine-head:has(:focus-visible) .rail-machine-state,
	.rail-machine-head.has-menu-open .rail-machine-state,
	.rail-machine-head:focus-visible .rail-header-trail,
	.rail-machine-head:has(:focus-visible) .rail-header-trail,
	.rail-machine-head.has-menu-open .rail-header-trail,
	.rail-group-head:focus-visible .rail-header-trail,
	.rail-group-head:has(:focus-visible) .rail-header-trail,
	.rail-group-head.has-menu-open .rail-header-trail {
		opacity: 0;
	}

	.rail-machine-head:focus-visible .rail-machine-actions,
	.rail-machine-head:has(:focus-visible) .rail-machine-actions,
	.rail-machine-head.has-menu-open .rail-machine-actions,
	.rail-group-head:focus-visible .rail-machine-actions,
	.rail-group-head:has(:focus-visible) .rail-machine-actions,
	.rail-group-head.has-menu-open .rail-machine-actions {
		opacity: 1;
		pointer-events: auto;
	}

	@media (hover: hover) and (pointer: fine) {
		.rail-machine-head:hover .rail-machine-state,
		.rail-machine-head:hover .rail-header-trail,
		.rail-group-head:hover .rail-header-trail {
			opacity: 0;
		}
		.rail-machine-head:hover .rail-machine-actions,
		.rail-group-head:hover .rail-machine-actions {
			opacity: 1;
			pointer-events: auto;
		}
	}

	.rail-machine-head.has-menu-open .rail-machine-actions,
	.rail-group-head.has-menu-open .rail-machine-actions {
		z-index: 50;
	}

	@media (hover: none) {
		.rail-machine-actions {
			display: none;
		}
	}

	.rail-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		min-width: 14px;
		height: 14px;
		color: var(--ws-ink-muted);
		flex: none;
	}

	.rail-machine-threads,
	.rail-shelf-rows {
		display: flex;
		flex-direction: column;
		gap: 1px;
		margin-top: 2px;
	}

	/* 1px tree connector rail + rounded elbow for Groups member rows */
	.rail-tree-list {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 1px;
		margin-top: 2px;
		padding-left: 14px;
	}

	/* A machine's rows start further in, and so does the spine under one. */
	.rail-tree-list--indented {
		margin-left: 6px;
	}

	.rail-tree-item {
		position: relative;
		padding-left: 9px;
	}

	/* Vertical spine running down to next sibling */
	.rail-tree-item::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: -1px;
		width: 1px;
		background: var(--ws-tree-rail);
	}

	/* Last child relies on ::after elbow alone so no spine tail protrudes below curve */
	.rail-tree-item:last-child::before {
		display: none;
	}

	/* Rounded L-elbow connecting rail to member row */
	.rail-tree-item::after {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		width: 8px;
		height: 15px;
		border-left: 1px solid var(--ws-tree-rail);
		border-bottom: 1px solid var(--ws-tree-rail);
		border-bottom-left-radius: 6px;
		box-sizing: border-box;
		pointer-events: none;
	}

	/* Nested subthreads: plain tree indentation with a clean single-stroke spine (no box fill or border) */
	.rail-subthreads {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 1px;
		margin: 1px 0 3px 14px;
		padding: 0;
	}
	.rail-subthreads--indented {
		margin-left: 20px;
	}
	.rail-subthreads--in-tree {
		margin-left: 10px;
	}
	.rail-sub-item {
		position: relative;
		padding-left: 9px;
	}
	/* Vertical continuation starts at y=8px (where the 5px radius leaves x=0) so it never double-draws over ::after. */
	.rail-sub-item::before {
		content: '';
		position: absolute;
		left: 0;
		top: 8px;
		bottom: -1px;
		width: 1.5px;
		background: var(--ws-subthread-rail);
	}
	.rail-sub-item.is-last::before,
	.rail-sub-item:last-of-type::before {
		display: none;
	}
	.rail-sub-item::after {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		width: 8px;
		height: 13px;
		border-left: 1.5px solid var(--ws-subthread-rail);
		border-bottom: 1.5px solid var(--ws-subthread-rail);
		border-bottom-left-radius: 5px;
		box-sizing: border-box;
		pointer-events: none;
	}
	/* Give the first child stem clean top breathing room inside the tray border. */
	.rail-subthreads > .rail-sub-item:first-child::after {
		top: 4px;
		height: 9px;
	}
	/* Inside a goal's .rail-tree-list (lead's direct subagents), keep spacing aligned. */
	.rail-tree-list > .rail-sub-item {
		padding-left: 9px;
	}

	/* Persistent top Goals entry and dedicated goal worker fold control (UX-13, UX-14, UX-16). */
	.rail-section--goals {
		margin-bottom: 6px;
	}
	.rail-goals-bar {
		display: flex;
		align-items: center;
		gap: 2px;
		height: 30px;
		padding-right: 4px;
		border-radius: var(--ws-radius-sm);
	}
	.rail-goals-bar.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
	}
	.rail-goals-entry {
		flex: 1;
		min-width: 0;
		height: 30px;
		padding: 0 6px 0 8px;
		display: flex;
		align-items: center;
		gap: 7px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}
	.rail-goals-bar.is-active .rail-goals-entry {
		color: var(--ws-ink);
	}
	.rail-goals-entry:focus-visible,
	.rail-goal-fold-btn:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}
	.rail-goals-label {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.rail-goals-list {
		margin-top: 2px;
	}
	.rail-goal-fold-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		margin-left: -4px;
		padding: 0;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-goals-bar:hover:not(.is-active) {
			background: var(--ws-hover-rail);
		}
		.rail-goals-bar:hover .rail-goals-entry {
			color: var(--ws-ink);
		}
		.rail-goal-fold-btn:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
	}

	.rail-goal-state,
	.rail-goal-paused {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
	}

	/* The workers of a goal with nothing going on, behind one row. */
	.rail-goal-fold {
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		box-sizing: border-box;
		height: 28px;
		padding: 0 10px 0 6px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		text-align: left;
		cursor: pointer;
	}
	.rail-goal-fold:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-goal-fold:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink-2);
		}
	}

	.rail-slot-asks {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-status-input);
	}

	.rail-group-create-form {
		padding: 2px 2px 4px;
	}

	.rail-group-empty {
		padding: 4px 8px 6px 26px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	/* Single-line 30px Thread Rows: 100% width with fixed status gutter, flush-right timestamp & zero-shift hover overlay */
	.rail-thread {
		position: relative;
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		box-sizing: border-box;
		height: 30px;
		padding: 0 10px 0 8px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}
	.rail-thread.is-indented {
		padding-left: 14px;
		padding-right: 10px;
	}
	.rail-thread.is-tree-child {
		padding-left: 6px;
		padding-right: 10px;
	}
	.rail-thread.is-nested {
		height: 26px;
		gap: 5px;
		padding: 0 7px 0 5px;
		border-radius: 5px;
	}
	.rail-thread.is-nested .rail-glyph {
		width: 12px;
		min-width: 12px;
		height: 12px;
	}
	.rail-thread.is-nested .rail-thread-title {
		font-size: var(--ws-text-xs);
		line-height: 15px;
	}
	.rail-thread.is-nested .rail-meta-slot {
		gap: 4px;
		padding-left: 4px;
	}
	.rail-thread.is-nested:focus-visible .rail-thread-title,
	.rail-thread.is-nested:has(:focus-visible) .rail-thread-title,
	.rail-thread.is-nested.has-menu-open .rail-thread-title {
		padding-right: 52px;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread.is-nested:hover .rail-thread-title {
			padding-right: 52px;
		}
	}
	.rail-sub-done-mark,
	.rail-sub-fork-mark {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		opacity: 0.75;
	}
	.rail-thread.is-active .rail-sub-done-mark,
	.rail-thread.is-active .rail-sub-fork-mark {
		color: var(--ws-ink-2);
		opacity: 1;
	}
	.rail-sub-fold {
		display: flex;
		align-items: center;
		gap: 5px;
		width: 100%;
		box-sizing: border-box;
		height: 22px;
		padding: 0 7px 0 14px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		text-align: left;
		cursor: pointer;
	}
	.rail-sub-fold-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 12px;
		height: 12px;
		color: var(--ws-ink-muted);
		flex: none;
	}
	.rail-sub-fold:focus-visible {
		outline: 2px solid var(--ws-accent);
		outline-offset: -2px;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-sub-fold:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink-2);
		}
	}
	.rail-thread.has-menu-open {
		background: var(--ws-hover-rail);
		z-index: 50;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread:hover {
			background: var(--ws-hover-rail);
		}
	}
	.rail-thread.is-active,
	.rail-group-head.is-open-goal {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
	}
	.rail-thread.is-settled {
		opacity: 0.72;
	}
	.rail-thread.is-settled.has-menu-open {
		opacity: 1;
	}
	/* Every row in the drag lifts together, one row or a whole selection. */
	.rail-thread.is-dragging,
	.rail-thread.is-selecting.is-dragging {
		opacity: 0.36;
		transform: scale(0.985);
	}

	/* Select mode: the row is the toggle, so hover reveals no actions and hides no meta.
	   A selected row takes the neutral fill, an ink bar on its left edge and full-ink text. */
	.rail-bulk-strip {
		flex: none;
	}
	.rail-body.has-bulk-bar {
		padding-bottom: 64px;
	}
	.rail-thread.is-selecting {
		transition:
			background-color 120ms var(--ws-ease-crisp),
			box-shadow 120ms var(--ws-ease-crisp),
			opacity 140ms var(--ws-ease-crisp),
			transform 140ms var(--ws-ease-crisp);
	}
	.rail-thread.is-selecting .rail-thread-title,
	.rail-thread.is-selecting .rail-time {
		transition: color 120ms var(--ws-ease-crisp);
	}
	.rail-thread.has-reason {
		height: auto;
		min-height: 30px;
		padding-top: 6px;
		padding-bottom: 6px;
	}
	.rail-thread-stack {
		display: flex;
		flex: 1;
		flex-direction: column;
		gap: 1px;
		min-width: 0;
	}
	.rail-thread.is-selecting.is-bulk-selected,
	.rail-thread.is-selecting.is-bulk-selected.is-active {
		background: var(--ws-bulk-row-bg);
	}
	.rail-thread.is-selecting.is-bulk-selected .rail-thread-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.rail-thread.is-selecting.is-active:not(.is-bulk-selected) {
		background: transparent;
		box-shadow: none;
	}
	.rail-thread.is-selecting.is-settled {
		opacity: 1;
	}
	.rail-thread.is-selecting.is-unselectable {
		opacity: 0.45;
		cursor: not-allowed;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread.is-selecting.is-active:not(.is-bulk-selected):hover {
			background: var(--ws-hover-rail);
		}
		.rail-thread.is-selecting.is-unselectable:hover {
			background: transparent;
		}
	}

	/* A group that will take the drop: one fill step and a hairline edge, both neutral. */
	.rail-group-block,
	.rail-section--ungrouped {
		border-radius: 8px;
		transition:
			background-color 140ms var(--ws-ease-crisp),
			box-shadow 140ms var(--ws-ease-crisp);
	}
	.rail-group-block.is-drop-target,
	.rail-section--ungrouped.is-drop-target {
		box-shadow: inset 0 0 0 1px var(--ws-drop-target-edge);
		background: var(--ws-drop-target-bg);
	}
	.rail-group-block.is-landed,
	.rail-section--ungrouped.is-landed {
		animation: rail-group-landed 450ms var(--ws-ease-crisp) both;
	}
	@keyframes rail-group-landed {
		from {
			background: var(--ws-drop-target-bg);
			box-shadow: inset 0 0 0 1px var(--ws-drop-target-edge);
		}
		to {
			background: transparent;
			box-shadow: inset 0 0 0 1px transparent;
		}
	}
	/* The count pill needs the trail, so a drop target shows it over the hover actions. */
	.rail-group-block.is-drop-target .rail-group-head .rail-header-trail {
		opacity: 1;
	}
	.rail-group-block.is-drop-target .rail-group-head .rail-machine-actions {
		opacity: 0;
		pointer-events: none;
	}
	@media (prefers-reduced-motion: reduce) {
		.rail-thread.is-selecting,
		.rail-thread.is-selecting .rail-thread-title,
		.rail-thread.is-selecting .rail-time,
		.rail-group-block,
		.rail-section--ungrouped {
			transition: none;
		}
		.rail-thread.is-dragging {
			transform: none;
		}
		.rail-group-block.is-landed,
		.rail-section--ungrouped.is-landed {
			animation: none;
		}
	}

	.rail-group-block.is-dragging {
		opacity: 0.45;
	}

	.rail-thread.is-drop-before::before,
	.rail-thread.is-drop-after::after {
		content: '';
		position: absolute;
		left: 4px;
		right: 4px;
		height: 2px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink);
		pointer-events: none;
		z-index: 20;
	}

	.rail-thread.is-drop-before::before {
		top: -1px;
	}

	.rail-thread.is-drop-after::after {
		bottom: -1px;
	}

	.rail-group-block.is-group-drop-before::before,
	.rail-group-block.is-group-drop-after::after {
		content: '';
		position: absolute;
		left: 4px;
		right: 4px;
		height: 2px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink);
		pointer-events: none;
		z-index: 20;
	}

	.rail-group-block.is-group-drop-before::before {
		top: -3px;
	}

	.rail-group-block.is-group-drop-after::after {
		bottom: -3px;
	}

	/* Keep actively working threads at primary ink and full WCAG AA contrast */
	.rail-thread.is-recede-subtle {
		opacity: 1;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread.is-settled:hover {
			opacity: 1;
		}
	}

	.rail-thread-title {
		flex: 1;
		min-width: 0;
		font-size: var(--ws-text-sm);
		line-height: 17px;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* Idle / read threads recede to normal weight + muted ink */
	.rail-thread.is-recede-muted .rail-thread-title {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.rail-thread.is-resting .rail-thread-title {
		color: var(--ws-ink-2);
	}
	.rail-thread.is-active .rail-thread-title {
		color: var(--ws-ink);
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread:hover .rail-thread-title {
			color: var(--ws-ink);
		}
	}
	.rail-thread.is-active .rail-thread-title,
	.rail-thread.is-attention .rail-thread-title {
		font-weight: 500;
	}

	.rail-meta-slot {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding-left: 6px;
		flex: none;
		margin-left: auto;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}

	.rail-inline-machine {
		flex: none;
		max-width: 66px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.rail-pin-mark {
		flex: none;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		opacity: 0.78;
	}
	.rail-thread.is-active .rail-pin-mark {
		color: var(--ws-ink-2);
		opacity: 1;
	}

	.rail-time,
	.rail-elapsed {
		flex: none;
		font-size: var(--ws-text-xs);
		line-height: 14px;
		font-weight: 400;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.rail-thread.is-active .rail-time,
	.rail-thread.is-active .rail-elapsed {
		color: var(--ws-ink-2);
	}

	/* Zero-shift overlay action slot with opaque backing & title clearance */
	.rail-row-actions {
		position: absolute;
		right: 6px;
		top: 50%;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		gap: 1px;
		padding-left: 20px;
		border-radius: var(--ws-radius-sm);
		background: linear-gradient(
			90deg,
			transparent 0px,
			var(--ws-rail-action-bg) 18px,
			var(--ws-rail-action-bg) 100%
		);
		opacity: 0;
		pointer-events: none;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}

	.rail-thread.is-active .rail-row-actions {
		background: linear-gradient(
			90deg,
			transparent 0px,
			var(--ws-rail-action-active-bg) 18px,
			var(--ws-rail-action-active-bg) 100%
		);
	}

	.rail-thread:focus-visible .rail-meta-slot,
	.rail-thread:has(:focus-visible) .rail-meta-slot,
	.rail-thread.has-menu-open .rail-meta-slot {
		opacity: 0;
	}

	.rail-thread:focus-visible .rail-thread-title,
	.rail-thread:has(:focus-visible) .rail-thread-title,
	.rail-thread.has-menu-open .rail-thread-title {
		padding-right: 74px;
	}

	.rail-thread:focus-visible .rail-row-actions,
	.rail-thread:has(:focus-visible) .rail-row-actions,
	.rail-thread.has-menu-open .rail-row-actions {
		opacity: 1;
		pointer-events: auto;
	}

	@media (hover: hover) and (pointer: fine) {
		.rail-thread:hover .rail-meta-slot {
			opacity: 0;
		}
		.rail-thread:hover .rail-thread-title {
			padding-right: 74px;
		}
		.rail-thread:hover .rail-row-actions {
			opacity: 1;
			pointer-events: auto;
		}
	}

	.rail-thread.has-menu-open .rail-row-actions {
		z-index: 50;
	}

	.rail-thread.is-selecting .rail-meta-slot,
	.rail-thread.is-selecting:focus-visible .rail-meta-slot,
	.rail-thread.is-selecting:has(:focus-visible) .rail-meta-slot {
		opacity: 1;
	}
	.rail-thread.is-selecting .rail-thread-title,
	.rail-thread.is-selecting:focus-visible .rail-thread-title,
	.rail-thread.is-selecting:has(:focus-visible) .rail-thread-title {
		padding-right: 0;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread.is-selecting:hover .rail-meta-slot {
			opacity: 1;
		}
		.rail-thread.is-selecting:hover .rail-thread-title {
			padding-right: 0;
		}
	}

	@media (hover: none) {
		.rail-row-actions {
			display: none;
		}
	}

	.rail-rename-input {
		flex: 1;
		min-width: 0;
		width: 100%;
		height: 24px;
		padding: 0 6px;
		border: 1px solid var(--ws-accent);
		border-radius: 4px;
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.rail-micro-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-micro-btn:hover {
			background: var(--hk-active);
			color: var(--ws-ink);
		}
	}
	.rail-micro-btn.is-pinned {
		color: var(--ws-accent);
	}

	.rail-pop {
		position: absolute;
		top: calc(100% + 4px);
		right: 0;
		width: max-content;
		min-width: 184px;
		max-width: min(232px, calc(var(--ws-rail-w, 264px) - 24px), calc(100vw - 16px));
		max-height: 320px;
		overflow-x: hidden;
		overflow-y: auto;
		box-sizing: border-box;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 60;
	}

	.rail-pop--right {
		min-width: 212px;
		max-height: min(480px, calc(100dvh - 64px));
	}

	.rail-pop-kbd {
		margin-left: auto;
		font-family: var(--hk-font-mono);
		font-size: 11px;
		color: var(--ws-ink-3);
	}

	.rail-pop-count {
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.rail-pop-heading {
		padding: 4px 8px 3px;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
	}

	.rail-pop-path {
		padding: 4px 8px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		max-width: 210px;
	}

	.rail-pop-item {
		display: flex;
		align-items: center;
		gap: 8px;
		box-sizing: border-box;
		width: 100%;
		min-width: 0;
		max-width: 100%;
		height: 30px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		text-align: left;
		white-space: nowrap;
		overflow: hidden;
	}
	.rail-pop-item :global(svg),
	.rail-pop-check,
	.rail-pop-kbd,
	.rail-hdr-icon {
		flex: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-pop-item:hover {
			background: var(--ws-hover-canvas);
		}
		.rail-pop-item--danger:hover {
			background: var(--hk-err-wash);
		}
	}
	.rail-pop-item--danger {
		color: var(--hk-err);
	}

	.rail-pop-ellipsis {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.rail-pop-check {
		flex: none;
		margin-left: auto;
		display: inline-flex;
		color: var(--ws-accent);
	}

	.rail-pop-div {
		height: 1px;
		margin: 4px 0;
		background: var(--ws-border-soft);
	}

	.rail-show-more {
		display: block;
		width: 100%;
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		text-align: left;
		cursor: pointer;
	}
	.rail-show-more--indented {
		padding-left: 34px;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-show-more:hover {
			color: var(--ws-ink);
			background: var(--ws-hover-rail);
		}
	}

	.rail-done-toggle {
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		box-sizing: border-box;
		height: 28px;
		padding: 0 10px 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
		cursor: pointer;
		text-align: left;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-done-toggle:hover {
			color: var(--ws-ink-2);
			background: var(--ws-hover-rail);
		}
	}
	.rail-done-toggle .rail-sec-count {
		margin-left: auto;
	}

	.rail-empty {
		padding: 24px 12px;
		text-align: center;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}
	.rail-empty p {
		margin: 0;
	}

	/* Pinned 44px Footer */
	.rail-footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 4px;
		height: 44px;
		padding: 0 6px;
		border-top: 1px solid var(--ws-border-soft);
		flex: none;
		container-type: inline-size;
	}
	/* Beta is the first thing to go on a narrow rail: nothing in the footer truncates for it. */
	@container (max-width: 249px) {
		.rail-beta {
			display: none;
		}
	}
	@container (max-width: 289px) {
		.rail-footer.is-hosted .rail-beta {
			display: none;
		}
	}

	.rail-new-machine {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-width: 0;
		height: 28px;
		padding: 0 5px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.rail-new-machine > span {
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.rail-foot-right {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
		/* Stays on the right edge when New machine is not shown (signed out). */
		margin-left: auto;
	}

	.rail-offline {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 22px;
		padding: 0 7px;
		border-radius: 9999px;
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: 11px;
		font-weight: 500;
		line-height: 1;
	}

	.rail-foot-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		box-sizing: border-box;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		text-decoration: none;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-new-machine:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.rail-foot-icon:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.rail-account-link:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
	}

	.rail-account-link {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 28px;
		padding: 0 4px;
		border-radius: var(--ws-radius-sm);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
</style>
