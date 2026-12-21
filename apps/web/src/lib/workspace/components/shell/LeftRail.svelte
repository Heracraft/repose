<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Logo from '$lib/components/Logo.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';
	import {
		countActiveThreadsForMachine,
		deleteThreadDescription,
		shutdownMachineDescription
	} from '$lib/workspace/confirmCopy';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { hostedDashboardUrl, workspaceHost } from '$lib/workspace/host';
	import {
		isTransitionalStateLabel,
		machineStateLabel
	} from '$lib/workspace/machineState';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { formatShortcut } from '$lib/workspace/shortcuts';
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
		pruneStaleThreadKeys,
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
		restingHitLabel,
		searchAllThreads,
		type RestingHitLabel
	} from '$lib/workspace/crossThreadSearch';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { compactSnippetSegments } from '$lib/workspace/threadSearch';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type {
		LifecycleAction,
		Machine,
		PendingApproval,
		RailGroupMode,
		ThreadSearchMatch,
		ThreadSummary
	} from '$lib/workspace/types';
	import Icons from './Icons.svelte';
	import ThreadMarks from './ThreadMarks.svelte';
	import DesktopUpdateTrigger from './DesktopUpdateTrigger.svelte';
	import ThreadHoverCard from './ThreadHoverCard.svelte';

	let { onSelect, onClose }: { onSelect?: () => void; onClose?: () => void } = $props();

	const MACHINE_THREAD_CAP = 6;
	const HOVER_OPEN_DELAY_MS = 320;
	const UNGROUPED_DROP_ID = '__ungrouped__';
	const GROUP_DRAG_MIME = 'application/x-repose-group-id';

	let orgState = $state<SidebarOrgState>(loadSidebarOrgState());
	let searchQuery = $state('');
	let searchOpen = $state(false);
	let showSearchBar = $derived(searchOpen || searchQuery.length > 0);
	let draggingThreadKey = $state<string | null>(null);
	let threadDrop = $state<{ key: string; where: 'before' | 'after' } | null>(null);
	let dragOverGroupId = $state<string | null>(null);
	let draggingGroupId = $state<string | null>(null);
	let dragOverGroupDrop = $state<{ id: string; position: 'before' | 'after' } | null>(null);
	let settledExpanded = $state(false);
	let settledLimit = $state(SETTLED_INITIAL_PAGE);
	let workingShelfExpanded = $state(true);
	let stoppedExpanded = $state(false);
	let showMoreMachines = $state<Record<string, boolean>>({});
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
	let searchInputEl = $state<HTMLInputElement | null>(null);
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
	let prevActiveThreadKey: string | undefined = undefined;

	onDestroy(() => {
		if (hoverTimer) clearTimeout(hoverTimer);
	});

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
			// Do not trigger remote PUTs on streaming ticks while the active thread
			// is actively working; visitedAt stays current locally and syncs once
			// the thread settles, another thread finishes, or the user switches away.
			const activeStreaming =
				Boolean(activeSummary) &&
				!activeKeyChanged &&
				activeSummary!.status === 'working' &&
				!workspaceStore.isThreadCachedResting(activeSummary!);
			const shouldSync = unseenChanged || (visitedChanged && !activeStreaming);
			commitOrg(next, shouldSync ? 'passive' : 'local_only');
		}
	});

	// Prune stale thread keys ONLY for machines that are currently awake (running && !resting)
	// AND whose latest live /threads fetch actually succeeded.
	$effect(() => {
		if (!workspaceStore.initialized) return;
		const loadedMachines = resolvePrunableMachines(
			workspaceStore.queriedMachines,
			workspaceStore.machines
		);
		if (loadedMachines.size === 0) return;
		const threads = workspaceStore.threads;
		const liveKeys = new Set(threads.map(threadKeyOf));
		const current = untrack(() => freshOrg());
		const pruned = pruneStaleThreadKeys(current, liveKeys, loadedMachines);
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
		pendingApprovals: workspaceStore.allPendingApprovals,
		isThreadResting: (t) => workspaceStore.isThreadCachedResting(t),
		visitedAt: orgState.visitedAt,
		workingSince: orgState.workingSince,
		completedUnseenAt: orgState.completedUnseenAt
	});

	let orphanApprovals = $derived(workspaceStore.orphanApprovals);
	let hasMultipleMachines = $derived(workspaceStore.machines.length > 1);
	let trimmedQuery = $derived(searchQuery.trim().toLowerCase());

	// Threads whose messages contain the filter text, found by what was said in them.
	interface MessageHit {
		thread: ThreadSummary;
		match: ThreadSearchMatch;
		/** Set when the hit came from this device's cache of a machine that is not running. */
		resting: RestingHitLabel | null;
	}
	let messageHits = $state.raw<MessageHit[]>([]);
	let hasMessageHits = $derived(messageHits.length > 0);

	$effect(() => {
		const q = searchQuery.trim();
		if (q.length < 2) {
			messageHits = [];
			return;
		}
		const controller = new AbortController();
		const timer = setTimeout(() => {
			searchAllThreads({ q, limit: 12 }, controller.signal)
				.then((res) => {
					if (controller.signal.aborted) return;
					const hits: MessageHit[] = [];
					for (const result of res.results) {
						const match = result.matches.find((m) => m.source !== 'title');
						if (match) {
							hits.push({ thread: result.thread, match, resting: restingHitLabel(result) });
						}
					}
					messageHits = hits;
				})
				.catch(() => {
					if (!controller.signal.aborted) messageHits = [];
				});
		}, 200);
		return () => {
			clearTimeout(timer);
			controller.abort();
		};
	});

	function handleOpenMessageHit(thread: ThreadSummary, match: ThreadSearchMatch): void {
		closeMenus();
		clearHoverCard();
		void workspaceStore.jumpToThreadSearchMatch(thread.machine, thread.id, {
			query: searchQuery.trim(),
			turnId: match.turn_id,
			stepId: match.step_id
		});
		onSelect?.();
	}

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

	function openThreadsForMachine(slug: string): ThreadSummary[] {
		const raw = workspaceStore.threads.filter((t) => {
			if (t.machine !== slug || t.settled || t.bucket === 'settled') return false;
			if (!trimmedQuery) return true;
			const hay = [t.title, t.machine, t.branch, t.worktree, t.agent, t.model, t.status_line]
				.filter(Boolean)
				.join(' ')
				.toLowerCase();
			return hay.includes(trimmedQuery);
		});
		return sortThreadsForRail(raw);
	}

	let splitMachines = $derived.by(() => {
		const active: Machine[] = [];
		const stopped: Machine[] = [];
		for (const m of workspaceStore.machines) {
			const mThreads = openThreadsForMachine(m.slug);
			if (trimmedQuery) {
				const machineMatches =
					m.slug.toLowerCase().includes(trimmedQuery) ||
					(m.default_repo || '').toLowerCase().includes(trimmedQuery);
				if (mThreads.length === 0 && !machineMatches) continue;
			}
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
	let stoppedOpen = $derived(stoppedExpanded || activeMachines.length === 0 || Boolean(trimmedQuery));

	function visibleThreadsForMachine(slug: string): {
		all: ThreadSummary[];
		visible: ThreadSummary[];
		hiddenCount: number;
		totalCount: number;
	} {
		const all = openThreadsForMachine(slug);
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

	// Open threads for Groups mode
	let allOpenThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket !== 'settled')
	);

	let groupsView = $derived(
		buildGroupsView(orgState.groups, allOpenThreads, searchQuery, statusCtx)
	);

	let menuGroups = $derived(orderedGroups(orgState.groups));

	function canMoveGroup(groupId: string, delta: -1 | 1): boolean {
		const idx = menuGroups.findIndex((g) => g.id === groupId);
		if (idx < 0) return false;
		const targetIdx = idx + delta;
		if (targetIdx < 0 || targetIdx >= menuGroups.length) return false;
		return menuGroups[targetIdx].pinned === menuGroups[idx].pinned;
	}

	// Shelves for Most recent mode (also provides filtered Settled list across modes)
	let recentShelves = $derived(
		buildRecentShelves(
			workspaceStore.threads,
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

	// Ordered list of navigable tree nodes for keyboard traversal & focus recovery
	let navNodes = $derived.by<SidebarNavNode[]>(() => {
		const nodes: SidebarNavNode[] = [];
		for (const apr of orphanApprovals) {
			nodes.push({ id: `approval:${apr.id}`, kind: 'approval' });
		}

		if (workspaceStore.railGroupMode === 'machine') {
			for (const m of activeMachines) {
				const slice = visibleThreadsForMachine(m.slug);
				const collapsed = trimmedQuery ? false : workspaceStore.isMachineCollapsed(m.slug);
				const headerId = `machine:${m.slug}`;
				nodes.push({
					id: headerId,
					kind: 'machine-header',
					expandable: slice.totalCount > 0,
					expanded: !collapsed
				});
				if (!collapsed && slice.totalCount > 0) {
					for (const t of slice.visible) {
						nodes.push({
							id: `thread:${threadKeyOf(t)}`,
							kind: 'thread',
							parentId: headerId,
							threadKey: threadKeyOf(t)
						});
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
			for (const sec of groupsView.sections) {
				const collapsed = trimmedQuery ? false : sec.group.collapsed;
				const headerId = `group:${sec.group.id}`;
				nodes.push({
					id: headerId,
					kind: 'group-header',
					expandable: sec.threads.length > 0,
					expanded: !collapsed,
					groupId: sec.group.id
				});
				if (!collapsed) {
					for (const t of sec.threads) {
						nodes.push({
							id: `thread:${threadKeyOf(t)}`,
							kind: 'thread',
							parentId: headerId,
							threadKey: threadKeyOf(t)
						});
					}
				}
			}
			for (const t of groupsView.ungrouped) {
				nodes.push({
					id: `thread:${threadKeyOf(t)}`,
					kind: 'thread',
					threadKey: threadKeyOf(t)
				});
			}
		} else {
			for (const t of recentShelves.pinned) {
				nodes.push({
					id: `thread:${threadKeyOf(t)}`,
					kind: 'thread',
					threadKey: threadKeyOf(t)
				});
			}
			for (const t of recentShelves.active) {
				nodes.push({
					id: `thread:${threadKeyOf(t)}`,
					kind: 'thread',
					threadKey: threadKeyOf(t)
				});
			}
			if (orgState.showWorkingShelf && recentShelves.working.length > 0) {
				nodes.push({
					id: 'shelf:working',
					kind: 'shelf-header',
					expandable: true,
					expanded: workingShelfExpanded
				});
				if (workingShelfExpanded) {
					for (const t of recentShelves.working) {
						nodes.push({
							id: `thread:${threadKeyOf(t)}`,
							kind: 'thread',
							parentId: 'shelf:working',
							threadKey: threadKeyOf(t)
						});
					}
				}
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
					nodes.push({
						id: `thread:${threadKeyOf(t)}`,
						kind: 'thread',
						parentId: 'shelf:settled',
						threadKey: threadKeyOf(t)
					});
				}
			} else if (activeSettledThread) {
				nodes.push({
					id: `thread:${threadKeyOf(activeSettledThread)}`,
					kind: 'thread',
					parentId: 'shelf:settled',
					threadKey: threadKeyOf(activeSettledThread)
				});
			}
		}
		return nodes;
	});

	// Keep previous/current nav node snapshots fresh for focus recovery.
	$effect(() => {
		const nextNodes = navNodes;
		prevNavNodesSnapshot = currentNavNodesSnapshot;
		currentNavNodesSnapshot = nextNodes;
	});

	// Single MutationObserver keyed only on railBodyEl; only recovers when the rail explicitly holds focus.
	$effect(() => {
		const container = railBodyEl;
		if (!container || typeof MutationObserver === 'undefined') return;
		let pendingRaf: number | null = null;

		const recoverIfNeeded = () => {
			pendingRaf = null;
			if (!railHasFocus || !lastFocusedNavId || !container) return;
			if (
				renamingThreadKey ||
				renamingGroupId ||
				creatingGroup ||
				pendingShutdownMachine ||
				pendingDeleteThread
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
				prevNavNodesSnapshot,
				currentNavNodesSnapshot,
				lastFocusedNavId
			);
			if (targetId) {
				focusNavNode(targetId);
			} else {
				railHasFocus = false;
			}
		};

		const observer = new MutationObserver(() => {
			if (!railHasFocus) return;
			if (pendingRaf !== null) cancelAnimationFrame(pendingRaf);
			pendingRaf = requestAnimationFrame(recoverIfNeeded);
		});
		observer.observe(container, { childList: true, subtree: true });
		return () => {
			observer.disconnect();
			if (pendingRaf !== null) cancelAnimationFrame(pendingRaf);
		};
	});

	function focusNavNode(nodeId: string): void {
		if (!railBodyEl) return;
		const escaped =
			typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
				? CSS.escape(nodeId)
				: nodeId.replace(/"/g, '\\"');
		const target = railBodyEl.querySelector<HTMLElement>(`[data-nav-id="${escaped}"]`);
		if (target) {
			railHasFocus = true;
			lastFocusedNavId = nodeId;
			target.focus();
		}
	}

	function handleRailBodyKeyDown(e: KeyboardEvent): void {
		if (e.altKey || e.ctrlKey || e.metaKey) return;
		if (
			renamingThreadKey ||
			renamingGroupId ||
			creatingGroup ||
			pendingShutdownMachine ||
			pendingDeleteThread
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
			} else if (action.nodeId.startsWith('group:')) {
				const gid = action.nodeId.slice('group:'.length);
				const current = freshOrg();
				const next = setGroupCollapsed(current, gid, !expand);
				if (next !== current) commitOrg(next);
			} else if (action.nodeId === 'shelf:settled') {
				settledExpanded = expand;
			} else if (action.nodeId === 'shelf:working') {
				workingShelfExpanded = expand;
			} else if (action.nodeId === 'shelf:stopped') {
				stoppedExpanded = expand;
			}
			return;
		}
		if (action.type === 'open') {
			if (action.nodeId.startsWith('thread:')) {
				const key = action.nodeId.slice('thread:'.length);
				const t = workspaceStore.threads.find((item) => threadKeyOf(item) === key);
				if (t) handleSelectThread(t);
			} else if (action.nodeId.startsWith('machine:')) {
				const slug = action.nodeId.slice('machine:'.length);
				const m = machineBySlug(slug);
				if (m) handleMachineHeaderClick(m, visibleThreadsForMachine(slug).totalCount);
			} else if (action.nodeId.startsWith('group:')) {
				const gid = action.nodeId.slice('group:'.length);
				const current = freshOrg();
				const next = toggleGroupCollapsed(current, gid);
				if (next !== current) commitOrg(next);
			} else if (action.nodeId === 'shelf:settled') {
				settledExpanded = !settledExpanded;
			} else if (action.nodeId === 'shelf:working') {
				workingShelfExpanded = !workingShelfExpanded;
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
		if (e.key === 'ArrowDown' && navNodes.length > 0) {
			e.preventDefault();
			focusNavNode(navNodes[0].id);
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
		draggingThreadKey = key;
		dragOverGroupId = null;
		if (e.dataTransfer) {
			e.dataTransfer.effectAllowed = 'move';
			e.dataTransfer.setData('text/plain', key);
		}
	}

	function handleThreadDragEnd(): void {
		draggingThreadKey = null;
		dragOverGroupId = null;
		threadDrop = null;
	}

	/** A row accepts a dropped thread when they share a list, or when the drop also moves it into a group. */
	function acceptsThreadDrop(list: ThreadSummary[] | undefined, targetKey: string): boolean {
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
		draggingThreadKey = null;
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
	}

	function handleGroupHeaderDrop(e: DragEvent, targetId: string): void {
		e.preventDefault();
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
		if (!draggingThreadKey && !e.dataTransfer?.types.includes('text/plain')) return;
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
		if (isGroupDragEvent(e)) {
			if (targetId !== UNGROUPED_DROP_ID) {
				handleGroupHeaderDrop(e, targetId);
			}
			return;
		}
		e.preventDefault();
		const droppedKey =
			draggingThreadKey || e.dataTransfer?.getData('text/plain')?.trim() || '';
		draggingThreadKey = null;
		dragOverGroupId = null;
		if (!droppedKey || !droppedKey.includes(':')) return;

		const current = freshOrg();
		const currentGroup = findGroupForThread(current.groups, droppedKey);
		if (targetId === UNGROUPED_DROP_ID) {
			if (!currentGroup) return;
			const next = assignThreadToGroup(current, droppedKey, null);
			if (next !== current) {
				commitOrg(next);
				toast('Removed from group');
			}
			return;
		}

		if (currentGroup?.id === targetId) return;
		const targetGroup = current.groups.find((g) => g.id === targetId);
		if (!targetGroup) return;
		let next = assignThreadToGroup(current, droppedKey, targetId);
		if (next !== current) {
			if (targetGroup.collapsed) {
				next = setGroupCollapsed(next, targetId, false);
			}
			commitOrg(next);
			toast(`Moved to ${targetGroup.name}`);
		}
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
				showSearchBar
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

	function toggleWorkingShelf(): void {
		const current = freshOrg();
		commitOrg({ ...current, showWorkingShelf: !current.showWorkingShelf });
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
		renameDraft = group.name;
	}

	function commitRenameGroup(group: ThreadGroup): void {
		const trimmed = renameDraft.trim();
		renamingGroupId = null;
		if (!trimmed || trimmed === group.name) return;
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

	function handleSelectThread(thread: ThreadSummary): void {
		if (renamingThreadKey === threadKeyOf(thread)) return;
		closeMenus();
		clearHoverCard();
		const current = freshOrg();
		const key = threadKeyOf(thread);
		const prevVisited = current.visitedAt[key];
		const updatedMs = thread.updated_at ? Date.parse(thread.updated_at) : NaN;
		const needsRemoteSync =
			key in current.completedUnseenAt ||
			prevVisited === undefined ||
			(Number.isFinite(updatedMs) && updatedMs > prevVisited);
		const next = markThreadVisited(current, key, workspaceStore.nowMs, thread.updated_at);
		if (next !== current) {
			commitOrg(next, needsRemoteSync ? 'passive' : 'local_only');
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
		try {
			await workspaceStore.runLifecycle(m.slug, action);
			const verb =
				action === 'wake'
					? 'Awake'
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
</script>

<svelte:window
	onpointerdown={handleWindowPointerDown}
	onclick={handleWindowClick}
	ononline={() => {
		browserOffline = false;
	}}
	onoffline={() => {
		browserOffline = true;
	}}
/>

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

{#snippet collapsedAttentionDot(attention: CollapsedAttention)}
	<span
		class="rail-hidden-attn ws-status-dot ws-status-dot--{attention.kind}"
		title={attention.label}
		aria-label={attention.label}
	></span>
{/snippet}

{#snippet threadRow(
	thread: ThreadSummary,
	opts: {
		indented?: boolean;
		treeChild?: boolean;
		showMachineTag?: boolean;
		/** The list this row sits in; set where the owner can drag rows to reorder. */
		list?: ThreadSummary[];
	}
)}
	{@const key = threadKeyOf(thread)}
	{@const navId = `thread:${key}`}
	{@const active = activeThreadKey === key}
	{@const isRestingThread = workspaceStore.isThreadCachedResting(thread)}
	{@const status = resolveThreadStatus(thread, statusCtx)}
	{@const isMenuOpen = openThreadMenu === key}
	{@const isRenaming = renamingThreadKey === key}
	{@const currentGroup = findGroupForThread(orgState.groups, key)}
	<!-- svelte-ignore a11y_click_events_have_key_events -->
	<div
		class="rail-thread ws-interactive"
		class:is-indented={opts.indented}
		class:is-tree-child={opts.treeChild}
		class:is-active={active}
		class:is-settled={thread.settled}
		class:is-resting={isRestingThread}
		class:is-dragging={draggingThreadKey === key}
		class:is-drop-before={threadDrop?.key === key && threadDrop.where === 'before'}
		class:is-drop-after={threadDrop?.key === key && threadDrop.where === 'after'}
		class:is-recede-subtle={status.recede === 'subtle' && !active}
		class:is-recede-muted={status.recede === 'muted' && !active}
		class:is-attention={status.recede === 'none'}
		class:has-menu-open={isMenuOpen}
		data-nav-id={navId}
		data-status={status.kind}
		draggable={!isRenaming}
		role="button"
		tabindex="0"
		onfocus={() => {
			railHasFocus = true;
			lastFocusedNavId = navId;
		}}
		onmouseenter={(e) => {
			if (!isRenaming && !draggingThreadKey && !draggingGroupId)
				scheduleHoverCard(thread, e.currentTarget);
		}}
		onmouseleave={clearHoverCard}
		ondragstart={(e) => {
			if (!isRenaming) handleThreadDragStart(e, key);
		}}
		ondragend={handleThreadDragEnd}
		ondragover={(e) => handleThreadRowDragOver(e, key, opts.list)}
		ondragleave={(e) => handleThreadRowDragLeave(e, key)}
		ondrop={(e) => handleThreadRowDrop(e, key, opts.list)}
		onclick={() => handleSelectThread(thread)}
	>
		<span
			class="rail-glyph"
			class:rail-trig={status.kind === 'idle' && Boolean(thread.trigger_origin)}
			title={status.kind !== 'idle' ? status.label : undefined}
			aria-hidden="true"
		>
			{#if status.kind === 'approval'}
				<span class="ws-status-dot ws-status-dot--approval"></span>
			{:else if status.kind === 'input'}
				<span class="ws-status-dot ws-status-dot--input"></span>
			{:else if status.kind === 'failed'}
				<span class="ws-status-dot ws-status-dot--failed"></span>
			{:else if status.kind === 'working'}
				{@render workingSpinner()}
			{:else if status.kind === 'unread_done'}
				<span class="ws-status-check"><Icons name="check" size={11} /></span>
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
			<span class="rail-thread-title">
				{thread.title || 'Untitled thread'}
			</span>

			<span class="rail-meta-slot">
				{#if opts.showMachineTag && hasMultipleMachines && thread.machine !== workspaceStore.activeMachineSlug}
					<span class="rail-inline-machine ws-mono">{thread.machine}</span>
				{/if}

				{#if (thread.pinned && status.kind !== 'working') || thread.subscribed}
					<span class="rail-pin-mark">
						<ThreadMarks
							pinned={thread.pinned && status.kind !== 'working'}
							subscribed={thread.subscribed}
						/>
					</span>
				{/if}

				{#if status.kind === 'working' && status.elapsedLabel}
					<span class="rail-elapsed ws-tabular">{status.elapsedLabel}</span>
				{:else}
					<span class="rail-time ws-tabular">{status.relativeLabel}</span>
				{/if}
			</span>

			<span class="rail-row-actions">
				{#if !isRestingThread}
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
					<button
						type="button"
						class="rail-micro-btn ws-interactive"
						title={thread.settled ? 'Reopen thread' : 'Mark done'}
						aria-label={thread.settled ? 'Reopen thread' : 'Mark done'}
						onclick={(e) => {
							e.stopPropagation();
							toggleSettle(thread);
						}}
					>
						<Icons name={thread.settled ? 'refresh' : 'check'} size={11} />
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
								<span>Wake &amp; open</span>
							</button>
							<div class="rail-pop-div"></div>
							<div class="rail-pop-heading">Move to group</div>
							{#each menuGroups as grp (grp.id)}
								{@const inGroup = currentGroup?.id === grp.id}
								<button
									type="button"
									role="menuitemradio"
									aria-checked={inGroup}
									class="rail-pop-item ws-interactive"
									onclick={() => handleMoveThreadToGroup(key, inGroup ? null : grp.id)}
								>
									<Icons name="layers" size={12} />
									<span class="rail-pop-ellipsis">{grp.name}</span>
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
						{:else}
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
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => togglePin(thread)}
							>
								<Icons name="pin" size={12} />
								<span>{thread.pinned ? 'Unpin' : 'Pin'}</span>
							</button>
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

							<div class="rail-pop-div"></div>
							<div class="rail-pop-heading">Move to group</div>
							{#each menuGroups as grp (grp.id)}
								{@const inGroup = currentGroup?.id === grp.id}
								<button
									type="button"
									role="menuitemradio"
									aria-checked={inGroup}
									class="rail-pop-item ws-interactive"
									onclick={() => handleMoveThreadToGroup(key, inGroup ? null : grp.id)}
								>
									<Icons name="layers" size={12} />
									<span class="rail-pop-ellipsis">{grp.name}</span>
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
	</div>
{/snippet}

{#snippet machineGroup(machine: Machine)}
	{@const frozen = isMachineFrozen(machine)}
	{@const paused = isMachinePaused(machine)}
	{@const stopped = isMachineStopped(machine)}
	{@const stateTag = nonRunningLabel(machine)}
	{@const collapsed = trimmedQuery ? false : workspaceStore.isMachineCollapsed(machine.slug)}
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
			{#if frozen || stateTag === 'Thawing' || paused || stateTag === 'Waking' || stopped || machine.state === 'error' || machine.state !== 'running'}
				<span class="rail-machine-glyph" aria-hidden="true">
					{#if frozen || stateTag === 'Thawing'}
						<span class="rail-ice"><Snowflake size={12} /></span>
					{:else if paused || stateTag === 'Waking'}
						<span class="ws-dot-paused"></span>
					{:else if stopped}
						<span class="ws-dot-stopped"></span>
					{:else if machine.state === 'error'}
						<span class="ws-dot-err"></span>
					{:else}
						<span class="ws-arc-spinner"></span>
					{/if}
				</span>
			{/if}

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
					class:is-resting-tag={paused || frozen || stateTag === 'Waking' || stateTag === 'Thawing'}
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
									<span>Wake</span>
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
					{@render threadRow(thread, {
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

<aside class="rail" bind:this={railEl} aria-label="Workspace navigation">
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
							aria-checked={orgState.showWorkingShelf}
							class="rail-pop-item ws-interactive"
							onclick={toggleWorkingShelf}
						>
							<span>Working shelf</span>
							{#if orgState.showWorkingShelf}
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
							<span class:ws-spin={workspaceStore.refreshing} class="rail-hdr-icon">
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
							<kbd class="rail-pop-kbd">{formatShortcut('⌘K')}</kbd>
						</button>
					</div>
				{/if}
			</div>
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
			{/if}
		</div>
	</div>

	{#if showSearchBar}
		<div class="rail-search-bar">
			<div class="rail-filter-wrap">
				<span class="rail-filter-icon" aria-hidden="true">
					<Icons name="search" size={12} />
				</span>
				<input
					bind:this={searchInputEl}
					type="search"
					class="rail-filter-input"
					placeholder="Filter threads…"
					aria-label="Filter threads"
					bind:value={searchQuery}
					onkeydown={handleSearchKeyDown}
				/>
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

	<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
	<div
		class="rail-body ws-scroll"
		bind:this={railBodyEl}
		role="region"
		aria-label="Threads"
		onscroll={clearHoverCard}
		onfocusin={() => {
			railHasFocus = true;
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

		{#if hasMessageHits}
			<section class="rail-section">
				<div class="rail-sec-head">
					<span class="rail-sec-label">In messages</span>
				</div>
				{#each messageHits as hit (threadKeyOf(hit.thread))}
					<button
						type="button"
						class="rail-msg-row ws-interactive"
						onclick={() => handleOpenMessageHit(hit.thread, hit.match)}
					>
						<span class="rail-msg-top">
							<span class="rail-msg-title">{hit.thread.title || 'Untitled thread'}</span>
							{#if hit.resting}
								<span class="rail-msg-state">
									{#if hit.resting === 'Frozen'}
										<span class="rail-ice"><Snowflake size={11} /></span>
									{/if}
									{hit.resting}
								</span>
							{/if}
						</span>
						<span class="rail-msg-snippet">
							{#each compactSnippetSegments(hit.match.snippet, hit.match.match_start, hit.match.match_end, 14) as part, i (i)}
								{#if part.match}<mark class="ws-find-mark">{part.text}</mark>{:else}{part.text}{/if}
							{/each}
						</span>
					</button>
				{/each}
			</section>
		{/if}

		{#if workspaceStore.railGroupMode === 'machine'}
			{#if activeMachines.length > 0}
				<div class="rail-machines">
					{#each activeMachines as machine (machine.slug)}
						{@render machineGroup(machine)}
					{/each}
				</div>
			{:else if stoppedMachines.length === 0 && !hasMessageHits}
				<div class="rail-empty">
					<p>{trimmedQuery ? 'No matching threads' : 'No machines'}</p>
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
			<div class="rail-groups-toolbar">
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
				{:else}
					<button
						type="button"
						class="rail-group-add-btn ws-interactive"
						onclick={startCreateGroup}
					>
						<Icons name="plus" size={12} />
						<span>New group</span>
					</button>
				{/if}
			</div>

			{#if groupsView.sections.length > 0}
				<div class="rail-groups">
					{#each groupsView.sections as sec (sec.group.id)}
						{@const collapsed = trimmedQuery ? false : sec.group.collapsed}
						{@const isMenuOpen = openGroupMenu === sec.group.id}
						{@const isRenaming = renamingGroupId === sec.group.id}
						{@const navId = `group:${sec.group.id}`}
						{@const canMoveUp = canMoveGroup(sec.group.id, -1)}
						{@const canMoveDown = canMoveGroup(sec.group.id, 1)}
						<!-- svelte-ignore a11y_no_static_element_interactions -->
						<section
							class="rail-group-block"
							class:is-drop-target={dragOverGroupId === sec.group.id}
							class:is-dragging={draggingGroupId === sec.group.id}
							class:is-group-drop-before={dragOverGroupDrop?.id === sec.group.id &&
								dragOverGroupDrop.position === 'before'}
							class:is-group-drop-after={dragOverGroupDrop?.id === sec.group.id &&
								dragOverGroupDrop.position === 'after'}
							data-group-id={sec.group.id}
							ondragover={(e) => handleGroupDragOver(e, sec.group.id)}
							ondragleave={(e) => handleGroupDragLeave(e, sec.group.id)}
							ondrop={(e) => handleGroupDrop(e, sec.group.id)}
						>
							<!-- svelte-ignore a11y_click_events_have_key_events -->
							<div
								class="rail-group-head ws-interactive"
								class:has-menu-open={isMenuOpen}
								data-nav-id={navId}
								draggable={!isRenaming && !isMenuOpen}
								role="button"
								tabindex="0"
								aria-expanded={sec.threads.length > 0 ? !collapsed : undefined}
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
									const current = freshOrg();
									const next = toggleGroupCollapsed(current, sec.group.id);
									if (next !== current) commitOrg(next);
								}}
								ondblclick={(e) => {
									e.stopPropagation();
									beginRenameGroup(sec.group);
								}}
							>
								<span class="rail-group-glyph" aria-hidden="true">
									<Icons name="layers" size={12} />
								</span>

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
									<span class="rail-group-name">{sec.group.name}</span>

									{#if sec.group.pinned}
										<span class="rail-pin-mark" title="Pinned group" aria-label="Pinned group">
											<Icons name="pin" size={10} />
										</span>
									{/if}

									{#if collapsed && sec.attention}
										{@render collapsedAttentionDot(sec.attention)}
									{/if}

									<span class="rail-header-trail">
										<span class="rail-machine-count ws-tabular">{sec.threads.length}</span>
										{#if sec.threads.length > 0}
											<span class="rail-chev" aria-hidden="true">
												<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
											</span>
										{/if}
									</span>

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
							</div>

							{#if !collapsed && sec.threads.length > 0}
								<div class="rail-tree-list">
									{#each sec.threads as thread (threadKeyOf(thread))}
										<div class="rail-tree-item">
											{@render threadRow(thread, {
												indented: false,
												treeChild: true,
												showMachineTag: true,
												list: sec.threads
											})}
										</div>
									{/each}
								</div>
							{:else if !collapsed && sec.threads.length === 0}
								<div class="rail-group-empty">
									{draggingThreadKey ? 'Drop thread here' : 'No open threads'}
								</div>
							{/if}
						</section>
					{/each}
				</div>
			{/if}

			{#if groupsView.ungrouped.length > 0 || (draggingThreadKey && Boolean(findGroupForThread(orgState.groups, draggingThreadKey)))}
				<!-- svelte-ignore a11y_no_static_element_interactions -->
				<section
					class="rail-section rail-section--ungrouped"
					class:is-drop-target={dragOverGroupId === UNGROUPED_DROP_ID}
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
							{@render threadRow(thread, { indented: false, showMachineTag: true, list: groupsView.ungrouped })}
						{/each}
					{:else}
						<div class="rail-group-empty">Drop to remove from group</div>
					{/if}
				</section>
			{:else if groupsView.sections.length === 0 && !hasMessageHits}
				<div class="rail-empty">
					<p>{trimmedQuery ? 'No matching threads' : 'No active threads'}</p>
				</div>
			{/if}
		{:else}
			<!-- Most recent (flat triage/inbox shelves) -->
			{#if recentShelves.pinned.length > 0}
				<section class="rail-section">
					<div class="rail-sec-head">
						<span class="rail-sec-label">Pinned</span>
						<span class="rail-sec-count ws-tabular">{recentShelves.pinned.length}</span>
					</div>
					{#each recentShelves.pinned as thread (threadKeyOf(thread))}
						{@render threadRow(thread, { indented: false, showMachineTag: true, list: recentShelves.pinned })}
					{/each}
				</section>
			{/if}

			{#if recentShelves.active.length > 0}
				<section class="rail-section">
					<div class="rail-sec-head">
						<span class="rail-sec-label">Active</span>
						<span class="rail-sec-count ws-tabular">{recentShelves.active.length}</span>
					</div>
					{#each recentShelves.active as thread (threadKeyOf(thread))}
						{@render threadRow(thread, { indented: false, showMachineTag: true, list: recentShelves.active })}
					{/each}
				</section>
			{/if}

			{#if orgState.showWorkingShelf && recentShelves.working.length > 0}
				<section class="rail-section">
					<button
						type="button"
						class="rail-done-toggle ws-interactive"
						data-nav-id="shelf:working"
						aria-expanded={workingShelfExpanded}
						onfocus={() => {
							lastFocusedNavId = 'shelf:working';
						}}
						onclick={() => {
							workingShelfExpanded = !workingShelfExpanded;
						}}
					>
						<span class="rail-chev" aria-hidden="true">
							<Icons name={workingShelfExpanded ? 'chevron-down' : 'chevron-right'} size={11} />
						</span>
						{@render workingSpinner()}
						<span>Working</span>
						<span class="rail-sec-count ws-tabular">{recentShelves.working.length}</span>
					</button>
					{#if workingShelfExpanded}
						<div class="rail-shelf-rows">
							{#each recentShelves.working as thread (threadKeyOf(thread))}
								{@render threadRow(thread, { indented: false, showMachineTag: true, list: recentShelves.working })}
							{/each}
						</div>
					{/if}
				</section>
			{/if}

			{#if recentShelves.pinned.length === 0 && recentShelves.active.length === 0 && recentShelves.working.length === 0 && orphanApprovals.length === 0 && !hasMessageHits}
				<div class="rail-empty">
					<p>{trimmedQuery ? 'No matching threads' : 'No active threads'}</p>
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
							{@render threadRow(thread, { indented: false, showMachineTag: true })}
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
						{@render threadRow(activeSettledThread, { indented: false, showMachineTag: true })}
					</div>
				{/if}
			</section>
		{/if}
	</div>

	<DesktopUpdateTrigger part="row" />

	<div class="rail-footer">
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
	.rail {
		display: flex;
		flex-direction: column;
		height: 100%;
		width: 100%;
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
		gap: 6px;
		min-width: 0;
		text-decoration: none;
		color: var(--ws-ink);
	}

	.rail-brand-title {
		font-size: var(--ws-text-md);
		font-weight: 600;
		line-height: 18px;
		letter-spacing: -0.01em;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.rail-beta {
		display: inline-flex;
		align-items: center;
		padding: 2px 6px;
		border-radius: 9999px;
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-surface-muted);
		font-size: 11px;
		font-weight: 500;
		line-height: 1;
		letter-spacing: 0.01em;
		color: var(--ws-ink-2);
		user-select: none;
		pointer-events: none;
	}

	@media (max-width: 767.98px) {
		.rail-beta {
			display: none;
		}
	}

	.rail-brand-actions {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
	}

	.rail-hdr-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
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
		align-items: center;
		flex: 1;
		min-width: 0;
		height: 30px;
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
		padding-left: 8px;
		color: var(--ws-ink-3);
		pointer-events: none;
		flex: none;
	}

	.rail-filter-input {
		flex: 1;
		min-width: 0;
		height: 100%;
		padding: 0 6px;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		outline: none;
	}
	.rail-filter-input::placeholder {
		color: var(--ws-ink-3);
	}
	.rail-filter-input::-webkit-search-cancel-button {
		display: none;
	}

	.rail-filter-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		margin-right: 3px;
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
	.rail-body {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		overscroll-behavior: contain;
		padding: 8px 8px 16px;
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

	/* Threads matched by message content: title, then the matching line */
	.rail-msg-row {
		display: flex;
		flex-direction: column;
		gap: 1px;
		width: 100%;
		padding: 6px 9px;
		margin-bottom: 2px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-msg-row:hover {
			background: var(--ws-hover-rail);
		}
	}
	.rail-msg-title,
	.rail-msg-snippet {
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.rail-msg-top {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}
	.rail-msg-state {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		margin-left: auto;
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-3);
	}
	.rail-msg-title {
		flex: 1 1 auto;
		font-size: var(--ws-text-sm);
		line-height: 17px;
		font-weight: 500;
		color: var(--ws-ink);
	}
	.rail-msg-snippet {
		font-size: var(--ws-text-xs);
		line-height: 16px;
		color: var(--ws-ink-2);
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
	.rail-tree-item:has(.has-menu-open) {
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
	.rail-msg-row:focus-visible,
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

	.rail-groups-toolbar {
		margin-bottom: 6px;
	}

	.rail-group-create-form {
		padding: 2px 2px 4px;
	}

	.rail-group-add-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		width: 100%;
		height: 28px;
		padding: 0 8px;
		border: 1px dashed var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-group-add-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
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
	.rail-thread.has-menu-open {
		background: var(--ws-hover-rail);
		z-index: 50;
	}
	@media (hover: hover) and (pointer: fine) {
		.rail-thread:hover {
			background: var(--ws-hover-rail);
		}
	}
	.rail-thread.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
	}
	.rail-thread.is-settled {
		opacity: 0.72;
	}
	.rail-thread.is-settled.has-menu-open {
		opacity: 1;
	}
	.rail-thread.is-dragging {
		opacity: 0.45;
	}

	.rail-group-block.is-drop-target,
	.rail-section--ungrouped.is-drop-target {
		box-shadow: inset 0 0 0 1.5px var(--ws-accent);
		background: var(--ws-accent-wash);
		border-radius: 8px;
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
		background: var(--ws-canvas-bg);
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
		min-width: 184px;
		max-height: 320px;
		overflow-y: auto;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 60;
	}

	.rail-pop--right {
		min-width: 184px;
		max-height: 400px;
	}

	.rail-pop-kbd {
		margin-left: auto;
		font-family: var(--hk-font-mono);
		font-size: 11px;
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
		width: 100%;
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
		padding: 0 8px;
		border-top: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.rail-new-machine {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 6px;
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

	.rail-foot-right {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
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
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
</style>
