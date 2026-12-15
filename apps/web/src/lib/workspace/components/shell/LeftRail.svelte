<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import Logo from '$lib/components/Logo.svelte';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';
	import {
		isTransitionalStateLabel,
		machineStateLabel
	} from '$lib/workspace/machineState';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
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
		paginateThreads,
		pruneStaleThreadKeys,
		renameGroup,
		resolveCollapsedAttention,
		resolveFocusRecovery,
		resolveMachinePath,
		resolveSidebarKeyAction,
		resolveThreadStatus,
		saveSidebarOrgState,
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
		type CollapsedAttention,
		type SidebarNavNode,
		type SidebarOrgState,
		type StatusContext,
		type ThreadGroup
	} from '$lib/workspace/sidebarOrg';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type {
		LifecycleAction,
		Machine,
		PendingApproval,
		RailGroupMode,
		RailSortMode,
		ThreadSummary
	} from '$lib/workspace/types';
	import Icons from './Icons.svelte';
	import ThreadHoverCard from './ThreadHoverCard.svelte';

	let { onSelect }: { onSelect?: () => void } = $props();

	const MACHINE_THREAD_CAP = 6;
	const HOVER_OPEN_DELAY_MS = 320;

	let orgState = $state<SidebarOrgState>(loadSidebarOrgState());
	let searchQuery = $state('');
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
	let confirmDeleteKey = $state<string | null>(null);
	let railEl = $state<HTMLElement | null>(null);
	let railBodyEl = $state<HTMLElement | null>(null);
	let searchInputEl = $state<HTMLInputElement | null>(null);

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

	function commitOrg(next: SidebarOrgState): void {
		if (next === orgState) return;
		orgState = next;
		saveSidebarOrgState(next);
	}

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
		const current = untrack(() => orgState);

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
			commitOrg(next);
		}
	});

	// Prune stale thread keys ONLY for machines whose live /threads fetch actually succeeded.
	$effect(() => {
		if (!workspaceStore.initialized) return;
		const queried = workspaceStore.queriedMachines;
		if (queried.length === 0) return;
		const threads = workspaceStore.threads;
		const loadedMachines = new Set(queried);
		const liveKeys = new Set(threads.map(threadKeyOf));
		const current = untrack(() => orgState);
		const pruned = pruneStaleThreadKeys(current, liveKeys, loadedMachines);
		if (pruned !== current) {
			commitOrg(pruned);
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

	let themeLabel = $derived(
		theme.choice === 'light' ? 'Light' : theme.choice === 'dark' ? 'Dark' : 'System'
	);

	let activeMachineIntentionallyOffline = $derived.by(() => {
		const m = workspaceStore.activeMachine;
		if (!m) return false;
		if (isMachineStopped(m) || isMachinePaused(m) || isMachineFrozen(m)) return true;
		if (m.state !== 'running') return true;
		if (workspaceStore.workspaceUnavailable?.slug === m.slug) return true;
		return false;
	});

	let showSseStatusDot = $derived(
		workspaceStore.initialized &&
			workspaceStore.sseStatus !== 'connected' &&
			!activeMachineIntentionallyOffline
	);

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
		if (apr.kind === 'question') {
			if (apr.agent) {
				return apr.window && apr.window !== apr.agent
					? `${apr.agent} asks · ${apr.window}`
					: `${apr.agent} asks`;
			}
			return 'Question';
		}
		return apr.command || apr.reason || 'Approval needed';
	}

	function approvalSummaryForThread(t: ThreadSummary): string {
		const apr = workspaceStore.allPendingApprovals.find(
			(a) => a.thread_id === t.id && a.machine === t.machine && a.status === 'pending'
		);
		if (apr?.kind === 'question') {
			return apr.reason || (apr.agent ? `${apr.agent} asks` : 'Question');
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
		return sortThreadsForMode(raw, orgState.sortMode);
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
		buildGroupsView(orgState.groups, allOpenThreads, orgState.sortMode, searchQuery, statusCtx)
	);

	// Shelves for Most recent mode (also provides filtered Settled list across modes)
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
			if (renamingThreadKey || renamingGroupId || creatingGroup) return;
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
		if (renamingThreadKey || renamingGroupId || creatingGroup) return;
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
				commitOrg(setGroupCollapsed(orgState, gid, !expand));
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
				commitOrg(toggleGroupCollapsed(orgState, gid));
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

	function handleSearchKeyDown(e: KeyboardEvent): void {
		if (e.key === 'ArrowDown' && navNodes.length > 0) {
			e.preventDefault();
			focusNavNode(navNodes[0].id);
		} else if (e.key === 'Escape') {
			e.preventDefault();
			if (searchQuery) {
				searchQuery = '';
			} else {
				searchInputEl?.blur();
			}
		}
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
		confirmDeleteKey = null;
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

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			clearHoverCard();
			if (renamingThreadKey) {
				e.preventDefault();
				renamingThreadKey = null;
				return;
			}
			if (renamingGroupId) {
				e.preventDefault();
				renamingGroupId = null;
				return;
			}
			if (creatingGroup) {
				e.preventDefault();
				creatingGroup = false;
				newGroupDraft = '';
				return;
			}
			if (optionsMenuOpen || openMachineMenu || openThreadMenu || openGroupMenu) {
				e.preventDefault();
				closeMenus();
			}
		}
	}

	function setOrgMode(mode: RailGroupMode): void {
		closeMenus();
		clearHoverCard();
		workspaceStore.railGroupMode = mode;
	}

	function setSortMode(mode: RailSortMode): void {
		commitOrg({ ...orgState, sortMode: mode });
		optionsMenuOpen = false;
	}

	function toggleWorkingShelf(): void {
		commitOrg({ ...orgState, showWorkingShelf: !orgState.showWorkingShelf });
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
		const res = createGroup(orgState, trimmed);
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
		commitOrg(renameGroup(orgState, group.id, trimmed));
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
			toast(`Settled ${settledCount} ${settledCount === 1 ? 'thread' : 'threads'}`);
		} else if (settledCount > 0 && failedCount > 0) {
			toast.error(`Settled ${settledCount}; ${failedCount} failed`);
		} else if (failedCount > 0) {
			toast.error('Could not settle group threads');
		}
	}

	function handleUngroup(group: ThreadGroup): void {
		closeMenus();
		commitOrg(ungroupGroup(orgState, group.id));
	}

	function handleCreateGroupWithThread(thread: ThreadSummary): void {
		closeMenus();
		const baseName = thread.branch && thread.branch !== 'main' && thread.branch !== 'master'
			? thread.branch
			: thread.machine;
		const res = createGroup(orgState, baseName, [threadKeyOf(thread)]);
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
		commitOrg(
			markThreadVisited(orgState, threadKeyOf(thread), workspaceStore.nowMs, thread.updated_at)
		);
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
			toast.error(err instanceof Error ? err.message : `Could not update ${m.slug}`);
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

	async function confirmDeleteThread(thread: ThreadSummary): Promise<void> {
		closeMenus();
		clearHoverCard();
		try {
			await workspaceStore.deleteThread(thread.machine, thread.id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Delete failed');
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
	onkeydown={handleWindowKey}
/>

{#snippet workingSpinner()}
	<span class="ws-working-spinner" aria-hidden="true">
		<svg viewBox="0 0 14 14" width="12" height="12" fill="none">
			<circle
				cx="7"
				cy="7"
				r="5"
				stroke="currentColor"
				stroke-width="1.6"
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
	opts: { indented?: boolean; treeChild?: boolean; showMachineTag?: boolean }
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
		class:is-recede-subtle={status.recede === 'subtle' && !active}
		class:is-recede-muted={status.recede === 'muted' && !active}
		class:is-attention={status.recede === 'none'}
		class:has-menu-open={isMenuOpen}
		data-nav-id={navId}
		data-status={status.kind}
		role="button"
		tabindex="0"
		onfocus={() => {
			railHasFocus = true;
			lastFocusedNavId = navId;
		}}
		onmouseenter={(e) => {
			if (!isRenaming) scheduleHoverCard(thread, e.currentTarget);
		}}
		onmouseleave={clearHoverCard}
		onclick={() => handleSelectThread(thread)}
	>
		{#if status.kind === 'approval'}
			<span class="rail-glyph" title={status.label} aria-hidden="true">
				<span class="ws-status-dot ws-status-dot--approval"></span>
			</span>
		{:else if status.kind === 'input'}
			<span class="rail-glyph" title={status.label} aria-hidden="true">
				<span class="ws-status-dot ws-status-dot--input"></span>
			</span>
		{:else if status.kind === 'failed'}
			<span class="rail-glyph" title={status.label} aria-hidden="true">
				<span class="ws-status-dot ws-status-dot--failed"></span>
			</span>
		{:else if status.kind === 'working'}
			<span class="rail-glyph" title={status.label} aria-hidden="true">
				{@render workingSpinner()}
			</span>
		{:else if status.kind === 'unread_done'}
			<span class="rail-glyph" title={status.label} aria-hidden="true">
				<span class="ws-status-check"><Icons name="check" size={11} /></span>
			</span>
		{:else if thread.trigger_origin}
			<span class="rail-glyph rail-trig" aria-hidden="true">
				<Icons name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'} size={12} />
			</span>
		{/if}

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

				{#if thread.pinned && status.kind !== 'working'}
					<span class="rail-pin-mark" title="Pinned" aria-label="Pinned">
						<Icons name="pin" size={10} />
					</span>
				{/if}

				{#if status.kind === 'working' && status.elapsedLabel}
					<span class="rail-elapsed ws-tabular">{status.elapsedLabel}</span>
				{:else}
					<span class="rail-time ws-tabular">{status.relativeLabel}</span>
				{/if}
			</span>

			<span class="rail-row-actions rail-menu-anchor">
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
						title={thread.settled ? 'Reopen thread' : 'Mark settled'}
						aria-label={thread.settled ? 'Reopen thread' : 'Mark settled'}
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
						confirmDeleteKey = null;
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
						{#if confirmDeleteKey === key}
							<div class="rail-pop-confirm">
								<span>Delete thread?</span>
								<div class="rail-pop-confirm-btns">
									<button
										type="button"
										class="rail-pop-small ws-interactive"
										onclick={() => {
											confirmDeleteKey = null;
										}}
									>
										Cancel
									</button>
									<button
										type="button"
										class="rail-pop-small rail-pop-small--danger ws-interactive"
										onclick={() => void confirmDeleteThread(thread)}
									>
										Delete
									</button>
								</div>
							</div>
						{:else if isRestingThread}
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item ws-interactive"
								onclick={() => handleSelectThread(thread)}
							>
								<Icons name="play" size={12} />
								<span>Wake &amp; open</span>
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
								onclick={() => toggleSettle(thread)}
							>
								<Icons name="check" size={12} />
								<span>{thread.settled ? 'Reopen' : 'Mark settled'}</span>
							</button>

							<div class="rail-pop-div"></div>
							<div class="rail-pop-heading">Group</div>
							{#each orgState.groups as grp (grp.id)}
								{@const inGroup = currentGroup?.id === grp.id}
								<button
									type="button"
									role="menuitemradio"
									aria-checked={inGroup}
									class="rail-pop-item ws-interactive"
									onclick={() => {
										commitOrg(assignThreadToGroup(orgState, key, inGroup ? null : grp.id));
										closeMenus();
									}}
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
									onclick={() => {
										commitOrg(assignThreadToGroup(orgState, key, null));
										closeMenus();
									}}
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
								<span>New group with thread</span>
							</button>

							<div class="rail-pop-div"></div>
							<button
								type="button"
								role="menuitem"
								class="rail-pop-item rail-pop-item--danger ws-interactive"
								onclick={() => {
									confirmDeleteKey = key;
								}}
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
			<span class="rail-machine-glyph" aria-hidden="true">
				{#if frozen || stateTag === 'Thawing'}
					<span class="rail-ice"><Snowflake size={12} /></span>
				{:else if paused || stateTag === 'Waking'}
					<span class="ws-dot-paused"></span>
				{:else if stopped}
					<span class="ws-dot-stopped"></span>
				{:else if machine.state === 'error'}
					<span class="ws-dot-err"></span>
				{:else if machine.state === 'running'}
					<span class="ws-dot-ok"></span>
				{:else}
					<span class="ws-arc-spinner"></span>
				{/if}
			</span>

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

			<span class="rail-header-trail">
				<span class="rail-header-slot">
					{#if collapsed && mSlice.totalCount > 0}
						<span class="rail-machine-count ws-tabular">{mSlice.totalCount}</span>
					{/if}
					<span class="rail-machine-actions rail-menu-anchor">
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
											onclick={() => void handleMachineLifecycle(machine, 'stop')}
										>
											<Icons name="power" size={12} />
											<span>Shut down</span>
										</button>
									{/if}
								{/if}
							</div>
						{/if}
					</span>
				</span>

				<span class="rail-chev" aria-hidden="true">
					{#if mSlice.totalCount > 0}
						<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
					{/if}
				</span>
			</span>
		</div>

		{#if !collapsed && mSlice.totalCount > 0}
			<div class="rail-machine-threads">
				{#each mSlice.visible as thread (thread.id)}
					{@render threadRow(thread, { indented: true, showMachineTag: false })}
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
		<a
			href={resolve('/(workspace)/workspace')}
			class="rail-logo-link"
			aria-label="Repose workspace home"
		>
			<Logo size="sm" mark word={false} />
			<span class="rail-beta" aria-hidden="true">beta</span>
		</a>
		<div class="rail-brand-actions">
			<button
				type="button"
				class="rail-hdr-btn ws-interactive"
				title="Refresh machines and threads"
				aria-label="Refresh machines and threads"
				disabled={workspaceStore.refreshing}
				onclick={() => void workspaceStore.refreshAll(true)}
			>
				<span class:ws-spin={workspaceStore.refreshing} class="rail-hdr-icon">
					<Icons name="refresh" size={14} />
				</span>
			</button>
			<button
				type="button"
				class="rail-search-pill ws-interactive"
				title="Command palette (⌘K)"
				aria-label="Command palette"
				onclick={() => {
					workspaceStore.paletteOpen = true;
				}}
			>
				<Icons name="search" size={13} />
				<span class="rail-search-kbd">⌘K</span>
			</button>
		</div>
	</div>

	<div class="rail-controls">
		<div class="rail-search-row">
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
				{#if searchQuery}
					<button
						type="button"
						class="rail-filter-clear ws-interactive"
						aria-label="Clear filter"
						title="Clear filter"
						onclick={() => {
							searchQuery = '';
							searchInputEl?.focus();
						}}
					>
						<Icons name="x" size={11} />
					</button>
				{/if}
			</div>

			<button
				type="button"
				class="rail-new-btn ws-interactive"
				title="New thread (⌥⇧N)"
				aria-label="New thread"
				onclick={() => handleNewThread()}
			>
				<Icons name="plus" size={14} />
			</button>
		</div>

		<div class="rail-org-row">
			<div class="rail-mode-seg" role="group" aria-label="Organize threads">
				<button
					type="button"
					class="rail-mode-btn ws-interactive"
					class:is-active={workspaceStore.railGroupMode === 'machine'}
					aria-pressed={workspaceStore.railGroupMode === 'machine'}
					onclick={() => setOrgMode('machine')}
				>
					By machine
				</button>
				<button
					type="button"
					class="rail-mode-btn ws-interactive"
					class:is-active={workspaceStore.railGroupMode === 'groups'}
					aria-pressed={workspaceStore.railGroupMode === 'groups'}
					onclick={() => setOrgMode('groups')}
				>
					Groups
				</button>
				<button
					type="button"
					class="rail-mode-btn ws-interactive"
					class:is-active={workspaceStore.railGroupMode === 'recent'}
					aria-pressed={workspaceStore.railGroupMode === 'recent'}
					onclick={() => setOrgMode('recent')}
				>
					Most recent
				</button>
			</div>

			<div class="rail-options-anchor">
				<button
					type="button"
					class="rail-sort-btn ws-interactive"
					class:is-open={optionsMenuOpen}
					aria-haspopup="menu"
					aria-expanded={optionsMenuOpen}
					aria-label="Sort and view options"
					title="Sort and view options"
					onclick={() => {
						clearHoverCard();
						openMachineMenu = null;
						openThreadMenu = null;
						openGroupMenu = null;
						optionsMenuOpen = !optionsMenuOpen;
					}}
				>
					<Icons name="sliders" size={12} />
				</button>

				{#if optionsMenuOpen}
					<div class="rail-pop rail-pop--right" role="menu" aria-label="Sort and view options">
						<div class="rail-pop-heading">Sort by</div>
						<button
							type="button"
							role="menuitemradio"
							aria-checked={orgState.sortMode === 'updated_at'}
							class="rail-pop-item ws-interactive"
							onclick={() => setSortMode('updated_at')}
						>
							<span>Latest activity</span>
							{#if orgState.sortMode === 'updated_at'}
								<span class="rail-pop-check"><Icons name="check" size={12} /></span>
							{/if}
						</button>
						<button
							type="button"
							role="menuitemradio"
							aria-checked={orgState.sortMode === 'created_at'}
							class="rail-pop-item ws-interactive"
							onclick={() => setSortMode('created_at')}
						>
							<span>Date created</span>
							{#if orgState.sortMode === 'created_at'}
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
					</div>
				{/if}
			</div>
		</div>
	</div>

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
				<div class="rail-sec-head">
					<span class="rail-sec-label">Needs you</span>
					<span class="rail-sec-count rail-sec-count--warn ws-tabular">
						{orphanApprovals.length}
					</span>
				</div>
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

		{#if workspaceStore.railGroupMode === 'machine'}
			{#if activeMachines.length > 0}
				<div class="rail-machines">
					{#each activeMachines as machine (machine.slug)}
						{@render machineGroup(machine)}
					{/each}
				</div>
			{:else if stoppedMachines.length === 0}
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
						<section class="rail-group-block">
							<!-- svelte-ignore a11y_click_events_have_key_events -->
							<div
								class="rail-group-head ws-interactive"
								class:has-menu-open={isMenuOpen}
								data-nav-id={navId}
								role="button"
								tabindex="0"
								aria-expanded={sec.threads.length > 0 ? !collapsed : undefined}
								onfocus={() => {
									railHasFocus = true;
									lastFocusedNavId = navId;
								}}
								onclick={() => {
									if (isRenaming) return;
									commitOrg(toggleGroupCollapsed(orgState, sec.group.id));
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
										<span class="rail-header-slot">
											<span class="rail-machine-count ws-tabular">{sec.threads.length}</span>
											<span class="rail-machine-actions rail-menu-anchor">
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
																commitOrg(toggleGroupPinned(orgState, sec.group.id));
																closeMenus();
															}}
														>
															<Icons name="pin" size={12} />
															<span>{sec.group.pinned ? 'Unpin group' : 'Pin group'}</span>
														</button>
														{#if sec.threads.length > 0}
															<button
																type="button"
																role="menuitem"
																class="rail-pop-item ws-interactive"
																onclick={() => void settleGroupThreads(sec.group)}
															>
																<Icons name="check" size={12} />
																<span>Mark all settled</span>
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
										</span>

										<span class="rail-chev" aria-hidden="true">
											{#if sec.threads.length > 0}
												<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
											{/if}
										</span>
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
												showMachineTag: true
											})}
										</div>
									{/each}
								</div>
							{:else if !collapsed && sec.threads.length === 0}
								<div class="rail-group-empty">No open threads</div>
							{/if}
						</section>
					{/each}
				</div>
			{/if}

			{#if groupsView.ungrouped.length > 0}
				<section class="rail-section rail-section--ungrouped">
					<div class="rail-sec-head">
						<span class="rail-sec-label">Ungrouped</span>
						<span class="rail-sec-count ws-tabular">{groupsView.ungrouped.length}</span>
					</div>
					{#each groupsView.ungrouped as thread (threadKeyOf(thread))}
						{@render threadRow(thread, { indented: false, showMachineTag: true })}
					{/each}
				</section>
			{:else if groupsView.sections.length === 0}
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
						{@render threadRow(thread, { indented: false, showMachineTag: true })}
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
						{@render threadRow(thread, { indented: false, showMachineTag: true })}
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
								{@render threadRow(thread, { indented: false, showMachineTag: true })}
							{/each}
						</div>
					{/if}
				</section>
			{/if}

			{#if recentShelves.pinned.length === 0 && recentShelves.active.length === 0 && recentShelves.working.length === 0 && orphanApprovals.length === 0}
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
					<span>Settled</span>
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
			{#if showSseStatusDot}
				<span
					class="rail-offline"
					title={`Connection: ${workspaceStore.sseStatus}`}
					aria-label={`Connection ${workspaceStore.sseStatus}`}
				>
					<span
						class={workspaceStore.sseStatus === 'offline' ? 'ws-dot-err' : 'ws-arc-spinner'}
					></span>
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

			<a
				href={resolve('/projects')}
				class="rail-account-link ws-interactive"
				title={workspaceMode.isHosted ? 'Projects' : 'Account & Billing'}
			>
				<span>{workspaceMode.isHosted ? 'Projects' : 'Account'}</span>
				<Icons name="external" size={11} />
			</a>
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
		display: flex;
		align-items: center;
		justify-content: space-between;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		padding: 0 10px 0 14px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.rail-logo-link {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		text-decoration: none;
		color: var(--ws-ink);
	}

	.rail-beta {
		font-size: 10px;
		font-weight: 500;
		line-height: 1;
		letter-spacing: 0.04em;
		color: var(--ws-ink-3);
		opacity: 0.65;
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
		gap: 4px;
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
	.rail-hdr-btn:hover:not(:disabled) {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}
	.rail-hdr-btn:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.rail-search-pill {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font: inherit;
		cursor: pointer;
	}
	.rail-search-pill:hover {
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}

	.rail-search-kbd {
		font-family: var(--hk-font-mono);
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--ws-ink-3);
	}

	.rail-hdr-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	/* Compact search, action & organization header */
	.rail-controls {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 8px 8px 6px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.rail-search-row {
		display: flex;
		align-items: center;
		gap: 5px;
	}

	.rail-filter-wrap {
		position: relative;
		display: flex;
		align-items: center;
		flex: 1;
		min-width: 0;
		height: 30px;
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
	.rail-filter-clear:hover {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}

	.rail-new-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink);
		cursor: pointer;
		flex: none;
	}
	.rail-new-btn:hover {
		border-color: var(--ws-border-hover);
		background: var(--ws-surface-subtle);
	}

	.rail-org-row {
		display: flex;
		align-items: center;
		gap: 5px;
	}

	.rail-mode-seg {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 1fr));
		gap: 2px;
		flex: 1;
		min-width: 0;
		padding: 2px;
		border-radius: 7px;
		background: var(--ws-seg-track-bg);
		box-shadow: inset 0 0 0 1px var(--ws-border-soft);
	}

	.rail-mode-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 24px;
		padding: 0 4px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.rail-mode-btn:hover:not(.is-active) {
		color: var(--ws-ink);
	}
	.rail-mode-btn.is-active {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.rail-options-anchor {
		position: relative;
		flex: none;
	}

	.rail-sort-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	.rail-sort-btn:hover,
	.rail-sort-btn.is-open {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}

	/* Scroll body */
	.rail-body {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		padding: 6px 8px 16px;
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

	.rail-sec-count--warn {
		color: var(--hk-warn);
		font-weight: 600;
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
	.rail-needs-row:hover {
		background: var(--ws-hover-rail);
	}
	.rail-needs-row.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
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
		height: 32px;
		padding: 0 6px 0 8px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}
	.rail-machine-head:hover,
	.rail-machine-head.has-menu-open,
	.rail-group-head:hover,
	.rail-group-head.has-menu-open {
		background: var(--ws-hover-rail);
	}
	.rail-machine-head.has-menu-open,
	.rail-group-head.has-menu-open {
		z-index: 50;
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
		width: 13px;
		height: 13px;
		flex: none;
	}

	.rail-group-glyph {
		color: var(--ws-ink-3);
	}

	.rail-ice {
		display: inline-flex;
		color: var(--ws-ink-2);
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
	.rail-machine-head:hover .rail-machine-name.is-muted,
	.rail-machine-head.is-stopped:hover .rail-machine-name {
		color: var(--ws-ink);
	}

	.rail-hidden-attn {
		flex: none;
	}

	.rail-machine-state {
		flex: none;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.rail-machine-state.is-err {
		color: var(--hk-err);
	}

	/* Fixed-geometry trailing slot so titles never jump on hover/focus/touch */
	.rail-header-trail {
		display: inline-flex;
		align-items: center;
		gap: 3px;
		flex: none;
	}

	.rail-header-slot {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: flex-end;
		min-width: 18px;
		height: 22px;
	}

	.rail-machine-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		padding: 0 2px;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}

	.rail-machine-actions {
		position: absolute;
		right: 0;
		top: 50%;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		gap: 1px;
		padding-left: 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-rail-action-bg);
		opacity: 0;
		pointer-events: none;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}

	.rail-machine-head:hover .rail-machine-count,
	.rail-machine-head:focus-visible .rail-machine-count,
	.rail-machine-head:has(:focus-visible) .rail-machine-count,
	.rail-machine-head.has-menu-open .rail-machine-count,
	.rail-group-head:hover .rail-machine-count,
	.rail-group-head:focus-visible .rail-machine-count,
	.rail-group-head:has(:focus-visible) .rail-machine-count,
	.rail-group-head.has-menu-open .rail-machine-count {
		opacity: 0;
	}

	.rail-machine-head:hover .rail-machine-actions,
	.rail-machine-head:focus-visible .rail-machine-actions,
	.rail-machine-head:has(:focus-visible) .rail-machine-actions,
	.rail-machine-head.has-menu-open .rail-machine-actions,
	.rail-group-head:hover .rail-machine-actions,
	.rail-group-head:focus-visible .rail-machine-actions,
	.rail-group-head:has(:focus-visible) .rail-machine-actions,
	.rail-group-head.has-menu-open .rail-machine-actions {
		opacity: 1;
		pointer-events: auto;
	}

	.rail-machine-head.has-menu-open .rail-machine-actions,
	.rail-group-head.has-menu-open .rail-machine-actions {
		z-index: 50;
	}

	@media (hover: none) {
		.rail-machine-count {
			display: none;
		}
		.rail-machine-actions {
			position: static;
			transform: none;
			opacity: 1;
			pointer-events: auto;
			padding-left: 0;
			background: transparent;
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
	.rail-group-add-btn:hover {
		border-color: var(--ws-border-hover);
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}

	.rail-group-empty {
		padding: 4px 8px 6px 26px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	/* Single-line 30px Thread Rows with visual receding & zero-shift hover swap */
	.rail-thread {
		position: relative;
		display: flex;
		align-items: center;
		gap: 7px;
		height: 30px;
		padding: 0 8px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}
	.rail-thread.is-indented {
		padding-left: 22px;
	}
	.rail-thread.is-tree-child {
		padding-left: 7px;
	}
	.rail-thread:hover,
	.rail-thread.has-menu-open {
		background: var(--ws-hover-rail);
	}
	.rail-thread.has-menu-open {
		z-index: 50;
	}
	.rail-thread.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
	}
	.rail-thread.is-settled {
		opacity: 0.68;
	}
	.rail-thread.is-settled:hover,
	.rail-thread.is-settled.has-menu-open {
		opacity: 1;
	}

	/* Working subtle recede (0.75, full on hover/focus-visible/active) */
	.rail-thread.is-recede-subtle {
		opacity: 0.75;
	}
	.rail-thread.is-recede-subtle:hover,
	.rail-thread.is-recede-subtle:focus-visible,
	.rail-thread.is-recede-subtle:has(:focus-visible),
	.rail-thread.is-recede-subtle.has-menu-open {
		opacity: 1;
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
	.rail-thread:hover .rail-thread-title,
	.rail-thread.is-active .rail-thread-title {
		color: var(--ws-ink);
	}
	.rail-thread.is-active .rail-thread-title,
	.rail-thread.is-attention .rail-thread-title {
		font-weight: 500;
	}

	.rail-meta-slot {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: none;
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
		opacity: 0.92;
	}

	.rail-time {
		flex: none;
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--ws-ink-3);
	}

	.rail-elapsed {
		flex: none;
		font-size: var(--ws-text-xs);
		line-height: 14px;
		font-weight: 500;
		color: var(--ws-status-working);
	}

	/* Zero-shift overlay action slot: NEVER triggers on mouse-click :focus-within */
	.rail-row-actions {
		position: absolute;
		right: 4px;
		top: 50%;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		gap: 1px;
		padding-left: 10px;
		border-radius: var(--ws-radius-sm);
		background: linear-gradient(90deg, transparent 0%, var(--ws-rail-action-bg) 16%);
		opacity: 0;
		pointer-events: none;
		transition: opacity var(--ws-dur-hover) var(--ws-ease);
	}

	.rail-thread.is-active .rail-row-actions {
		background: linear-gradient(90deg, transparent 0%, var(--ws-rail-action-active-bg) 16%);
	}

	.rail-thread:hover .rail-meta-slot,
	.rail-thread:focus-visible .rail-meta-slot,
	.rail-thread:has(:focus-visible) .rail-meta-slot,
	.rail-thread.has-menu-open .rail-meta-slot {
		opacity: 0;
	}

	.rail-thread:hover .rail-row-actions,
	.rail-thread:focus-visible .rail-row-actions,
	.rail-thread:has(:focus-visible) .rail-row-actions,
	.rail-thread.has-menu-open .rail-row-actions {
		opacity: 1;
		pointer-events: auto;
	}
	.rail-thread.has-menu-open .rail-row-actions {
		z-index: 50;
	}

	@media (hover: none) {
		.rail-row-actions {
			position: static;
			transform: none;
			opacity: 1;
			pointer-events: auto;
			padding-left: 0;
			background: transparent;
		}
		.rail-thread.is-active .rail-row-actions {
			background: transparent;
		}
		.rail-row-actions > .rail-micro-btn:not([aria-haspopup='menu']) {
			display: none;
		}
		.rail-thread:hover .rail-meta-slot {
			opacity: 1;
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
	.rail-micro-btn:hover {
		background: var(--hk-active);
		color: var(--ws-ink);
	}
	.rail-micro-btn.is-pinned {
		color: var(--ws-accent);
	}

	.rail-menu-anchor {
		position: relative;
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
		min-width: 170px;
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
	.rail-pop-item:hover {
		background: var(--ws-hover-canvas);
	}
	.rail-pop-item--danger {
		color: var(--hk-err);
	}
	.rail-pop-item--danger:hover {
		background: var(--hk-err-wash);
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

	.rail-pop-confirm {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 6px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
	}

	.rail-pop-confirm-btns {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 4px;
	}

	.rail-pop-small {
		height: 24px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-strong);
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.rail-pop-small:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.rail-pop-small--danger {
		border-color: transparent;
		background: var(--hk-err);
		color: var(--hk-on-err);
	}
	.rail-pop-small--danger:hover {
		opacity: 0.9;
		background: var(--hk-err);
		color: var(--hk-on-err);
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
		padding-left: 22px;
	}
	.rail-show-more:hover {
		color: var(--ws-ink);
		background: var(--ws-hover-rail);
	}

	.rail-done-toggle {
		display: flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		height: 28px;
		padding: 0 6px;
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
	.rail-done-toggle:hover {
		color: var(--ws-ink-2);
		background: var(--ws-hover-rail);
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
	.rail-new-machine:hover {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}

	.rail-foot-right {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.rail-offline {
		display: inline-flex;
		align-items: center;
		padding: 0 2px;
	}

	.rail-foot-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 28px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}
	.rail-foot-icon:hover {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}

	.rail-account-link {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 28px;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		text-decoration: none;
		white-space: nowrap;
	}
	.rail-account-link:hover {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}
</style>
