<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { preloadNoVNC } from '$lib/workspace/api';
	import { deleteThreadDescription } from '$lib/workspace/confirmCopy';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import {
		inboxScope,
		resolveInboxScope,
		startThreadInScope
	} from '$lib/workspace/inboxScope.svelte';
	import { inboxBulkSelect } from '$lib/workspace/bulkSelect.svelte';
	import { wakeWords } from '$lib/frozen';
	import { machineStateLabel } from '$lib/workspace/machineState';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import {
		countRunningApps,
		filterPreviewablePorts,
		portName,
		workspaceSelfPort
	} from '$lib/workspace/ports';
	import { shortcutsDialog } from '$lib/workspace/shortcutsDialog.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { workspaceHost } from '$lib/workspace/host';
	import { hostAuth } from '$lib/workspace/hostAuth.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { surfaceCommands } from '$lib/workspace/surfaceCommands.svelte';
	import { formatRepoBreadcrumb } from '$lib/workspace/sidebarOrg';
	import { threadBranch } from '$lib/workspace/threadBranch';
	import { threadHistory } from '$lib/workspace/threadHistory.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import {
		SEPARATOR,
		contextMenuTarget,
		normalizeContextMenu,
		type ContextMenuInput
	} from '$lib/workspace/contextMenu.svelte';
	import { copyToClipboard } from '$lib/workspace/contextMenuRows';
	import { goalMenuRows } from '$lib/workspace/goalMenuRows';
	import BottomSheet from './BottomSheet.svelte';
	import BranchCue from './BranchCue.svelte';
	import Icons, { type IconName } from './Icons.svelte';
	import MachineStatusGlyph from './MachineStatusGlyph.svelte';
	import ProjectSwitcher from './ProjectSwitcher.svelte';

	let { compact = false }: { compact?: boolean } = $props();

	let switcherOpen = $state(false);
	let menuOpen = $state(false);
	// The inbox title names what it lists. The nonce makes the group name reactive.
	// The phone inbox's Select mode, present while the inbox is mounted.
	let inboxSelect = $derived(inboxBulkSelect.current);

	let inboxScopeTitle = $derived.by(() => {
		void workspaceStore.sidebarOrgNonce;
		const groups = workspaceStore.readSidebarOrg().groups;
		const scope = resolveInboxScope(
			inboxScope.scope,
			groups,
			workspaceStore.machines.map((m) => m.slug)
		);
		if (scope.kind === 'group') return groups.find((g) => g.id === scope.id)?.name ?? 'All threads';
		if (scope.kind === 'machine') return scope.slug;
		return scope.kind === 'ungrouped' ? 'Ungrouped' : 'All threads';
	});
	let renaming = $state(false);
	let renameDraft = $state('');
	let pendingDeleteThread = $state<{ machine: string; id: string; title: string } | null>(null);
	let busyDeleteThread = $state(false);
	let switcherEl = $state<HTMLDivElement | null>(null);
	let switcherBtnEl = $state<HTMLButtonElement | null>(null);
	let menuEl = $state<HTMLDivElement | null>(null);
	let menuBtnEl = $state<HTMLButtonElement | null>(null);
	let portSheetOpen = $state(false);

	let machine = $derived(workspaceStore.activeMachine);
	let thread = $derived(workspaceStore.activeThread);
	let threadSummary = $derived(workspaceStore.activeThreadSummary);
	let isWakingActive = $derived(
		Boolean(machine && workspaceStore.isMachineWaking(machine.slug))
	);
	let hasThreadTarget = $derived(
		Boolean(!workspaceStore.draftNewThread && (thread || workspaceStore.activeThreadId))
	);
	let isDraft = $derived(workspaceStore.draftNewThread || !hasThreadTarget);

	type MobileView = 'inbox' | 'chat' | 'preview' | 'project';
	/** The phone's Panels sheet. */
	let panelsOpen = $state(false);
	let mobileView = $derived<MobileView>(
		workspaceStore.mobileTab === 'inbox'
			? 'inbox'
			: workspaceStore.mobileTab === 'preview'
				? 'preview'
				: workspaceStore.mobileTab === 'project'
					? 'project'
					: 'chat'
	);

	function setMobileView(view: 'inbox' | 'chat' | 'preview' | 'project'): void {
		menuOpen = false;
		workspaceStore.projectSwitcherOpen = false;
		if (view === 'inbox' || view === 'chat') {
			workspaceStore.inspectorMode = null;
			workspaceStore.mobileTab = view;
		} else {
			workspaceStore.mobileTab = view;
		}
	}

	let isFrozen = $derived(
		Boolean(machine && machine.state === 'running' && machine.resting?.tier === 'frozen')
	);
	let isPaused = $derived(
		Boolean(machine && machine.state === 'running' && machine.resting?.tier === 'paused')
	);
	let isStopped = $derived(
		Boolean(machine && (machine.state === 'stopped' || machine.state === 'destroyed'))
	);
	let isError = $derived(Boolean(machine && machine.state === 'error'));
	let isPreUpdate = $derived(
		Boolean(
			workspaceStore.workspaceUnavailable &&
				machine &&
				workspaceStore.workspaceUnavailable.slug === machine.slug &&
				machine.state === 'running' &&
				!machine.resting
		)
	);

	let portsCount = $derived(
		isFrozen || isPaused || isStopped
			? 0
			: countRunningApps(workspaceStore.ports, workspaceSelfPort())
	);
	let hasBrokenConnector = $derived(workspaceStore.brokenConnectorsCount > 0);

	// Repose Desktop before sign-in, or an account with no machine: the header
	// has nothing to name and no control that would work.
	let signedOut = $derived(hostAuth.needsSignIn);
	let noMachines = $derived(
		signedOut || (workspaceStore.initialized && workspaceStore.machines.length === 0)
	);

	let headerTitle = $derived.by(() => {
		if (isPreUpdate) return '';
		if (!workspaceStore.initialized && !hasThreadTarget) return '';
		if (settingsOpen) return 'Workspace settings';
		if (goalsOpen) return 'Goals';
		// With no machine there is no thread to start: the start screen says what to do.
		if (isDraft) return noMachines ? '' : 'New thread';
		// A goal's page carries the goal's one name, which its lead's thread follows.
		if (leadGoal) return workspaceStore.goalNameOf(leadGoal);
		return (
			thread?.title ||
			threadSummary?.title ||
			workspaceStore.wakingState?.threadTitle ||
			workspaceStore.wakeError?.threadTitle ||
			(isWakingActive
				? `${wakeWords(workspaceStore.wakingState?.tier).doing}…`
				: workspaceStore.loadingThread
					? 'Loading…'
					: 'Untitled thread')
		);
	});

	$effect(() => {
		void thread?.id;
		renaming = false;
		if (!untrack(() => busyDeleteThread)) {
			pendingDeleteThread = null;
		}
	});

	$effect(() => {
		if (!pendingDeleteThread) return;
		return transientOverlayRegistry.register(() => {
			if (!busyDeleteThread) pendingDeleteThread = null;
		});
	});

	function closeMenu(): void {
		menuOpen = false;
	}

	function handleWindowClick(e: MouseEvent): void {
		if (!(e.target instanceof Node)) return;
		const path = e.composedPath();
		if (menuOpen && menuEl && !menuEl.contains(e.target) && !path.includes(menuEl)) {
			closeMenu();
		}
		if (
			switcherOpen &&
			!compact &&
			switcherEl &&
			!switcherEl.contains(e.target) &&
			!path.includes(switcherEl)
		) {
			switcherOpen = false;
		}
	}

	$effect(() => {
		if (typeof window === 'undefined') return;
		if (!renaming && !menuOpen && !switcherOpen && !workspaceStore.projectSwitcherOpen) return;
		const onCaptureEscape = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			if (renaming) {
				e.preventDefault();
				e.stopImmediatePropagation();
				renaming = false;
				return;
			}
			if (menuOpen) {
				e.preventDefault();
				e.stopImmediatePropagation();
				closeMenu();
				menuBtnEl?.focus({ preventScroll: true });
				return;
			}
			if (switcherOpen) {
				e.preventDefault();
				e.stopImmediatePropagation();
				switcherOpen = false;
				switcherBtnEl?.focus({ preventScroll: true });
				return;
			}
			if (workspaceStore.projectSwitcherOpen) {
				e.preventDefault();
				e.stopImmediatePropagation();
				workspaceStore.projectSwitcherOpen = false;
			}
		};
		window.addEventListener('keydown', onCaptureEscape, true);
		return () => {
			window.removeEventListener('keydown', onCaptureEscape, true);
		};
	});

	function startRename(): void {
		if (!thread) return;
		renameDraft = thread.title || '';
		renaming = true;
		if (!compact) {
			closeMenu();
		}
	}

	async function commitRename(): Promise<void> {
		if (!thread || !renaming) return;
		const trimmed = renameDraft.trim();
		renaming = false;
		closeMenu();
		if (!trimmed || trimmed === thread.title) return;
		try {
			await workspaceStore.renameThread(trimmed, thread.machine, thread.id);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Rename failed'));
		}
	}

	async function handleRegenerateTitle(): Promise<void> {
		if (!thread) return;
		const targetMachine = thread.machine;
		const targetId = thread.id;
		closeMenu();
		try {
			await workspaceStore.regenerateThreadTitle(targetMachine, targetId);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Could not regenerate title'));
		}
	}

	function openFind(): void {
		closeMenu();
		if (compact) {
			workspaceStore.mobileTab = 'chat';
		}
		workspaceStore.openFindInThread();
	}

	function toggleSubscribed(): void {
		if (!thread) return;
		closeMenu();
		void workspaceStore.toggleThreadSubscribed(thread);
	}

	function togglePin(): void {
		if (!thread) return;
		closeMenu();
		void workspaceStore.updateThreadSettings({ pinned: !thread.pinned });
	}

	function handleMarkDone(): void {
		if (!thread) return;
		closeMenu();
		void workspaceStore.settleThread(thread.machine, thread.id, !thread.settled);
	}

	function requestDeleteThread(): void {
		if (!thread) return;
		pendingDeleteThread = {
			machine: thread.machine,
			id: thread.id,
			title: thread.title || ''
		};
		closeMenu();
	}

	async function handleDeleteThread(): Promise<void> {
		const target = pendingDeleteThread;
		if (!target || busyDeleteThread) return;
		busyDeleteThread = true;
		try {
			await workspaceStore.deleteThread(target.machine, target.id);
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Delete failed'));
		} finally {
			busyDeleteThread = false;
			pendingDeleteThread = null;
		}
	}

	function copyLink(): void {
		closeMenu();
		if (typeof window === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(window.location.href).then(() => {
			toast.success('Link copied');
		});
	}

	let mobilePreviewMode = $derived<'preview' | 'browser'>(
		workspaceStore.inspectorMode === 'browser' ? 'browser' : 'preview'
	);

	// On mobile, preload the @novnc/novnc chunk as soon as the user opens the
	// Preview surface (where the App | Browser switcher lives) so tapping Browser
	// skips the cold JS fetch on cellular connections with zero API/mint cost.
	$effect(() => {
		if (mobileView === 'preview') {
			void preloadNoVNC().catch(() => {});
		}
	});

	// A thread in a goal opens it; any other open thread can lead one, on a daemon that has goals.
	let threadGoal = $derived(thread ? workspaceStore.goalFor(thread.id) : undefined);
	// The open thread leads a goal: the centre is that goal's page, and this header is the goal's.
	let leadGoal = $derived(
		threadGoal && thread && threadGoal.lead_thread_id === thread.id && !isDraft ? threadGoal : undefined
	);
	// The centre shows the list of all goals in the thread's place.
	let goalsOpen = $derived(workspaceStore.goalListOpen);
	// Workspace settings take the centre the same way (DECISIONS I-2815).
	let settingsOpen = $derived(workspaceStore.settingsOpen);
	// Either one stands in the thread's place: the header drops the thread's own controls.
	let pageOpen = $derived(goalsOpen || settingsOpen);
	let canLeadGoal = $derived(
		Boolean(thread) &&
			!thread?.settled &&
			!(thread?.is_subagent && thread?.parent_thread_id) &&
			!threadGoal &&
			workspaceStore.goalsSupportedOn(thread?.machine)
	);
	let isActiveSubagent = $derived(
		Boolean(thread?.is_subagent && thread?.parent_thread_id)
	);

	function openThreadGoal(): void {
		closeMenu();
		if (threadGoal) {
			workspaceStore.openGoal(threadGoal.lead_thread_id, { machine: threadGoal.machine });
		} else if (thread) {
			workspaceStore.openStartGoalDialog({ threadId: thread.id, machine: thread.machine });
		}
	}

	function openFindInGoalLog(): void {
		closeMenu();
		if (compact) {
			workspaceStore.mobileTab = 'chat';
		}
		workspaceStore.setGoalLog(true);
		workspaceStore.openFindInThread({ mode: 'thread' });
	}

	/** The centre shows the lead's own thread. Before the lead has written steps it does so by itself. */
	let logShown = $derived(Boolean(leadGoal) && (workspaceStore.goalLogOpen || workspaceStore.findInThreadOpen));

	// On a phone the way back from the log is the goal, then the inbox.
	// A delegated subagent sits under the thread that started it. The summary answers while the thread loads.
	let parentThread = $derived.by(() => {
		const t = thread ?? threadSummary;
		if (isDraft || pageOpen || !t?.is_subagent || !t.parent_thread_id) return undefined;
		const id = t.parent_thread_id;
		const parent = workspaceStore.threads.find((p) => p.machine === t.machine && p.id === id);
		return { machine: t.machine, id, title: parent?.title || 'Parent thread' };
	});

	function openParentThread(): void {
		if (parentThread) void workspaceStore.selectThread(parentThread.machine, parentThread.id);
	}

	let backToGoal = $derived(mobileView === 'chat' && logShown && (leadGoal?.steps.length ?? 0) > 0);

	function closeGoalLog(): void {
		workspaceStore.findInThreadOpen = false;
		workspaceStore.setGoalLog(false);
	}

	function openAllGoals(): void {
		closeMenu();
		workspaceStore.openGoalList();
	}

	// A commit's diff shows in the pane the Machine panel uses on a phone.
	let isCommitPane = $derived(mobileView === 'project' && workspaceStore.inspectorMode === 'commit');

	let isSecondaryMachineTab = $derived(
		mobileView === 'project' &&
			!isCommitPane &&
			(workspaceStore.machineInspectorTab === 'snapshots' ||
				workspaceStore.machineInspectorTab === 'automations')
	);

	let secondaryMachineTitle = $derived(
		workspaceStore.machineInspectorTab === 'snapshots'
			? 'Snapshots'
			: workspaceStore.machineInspectorTab === 'automations'
				? 'Automations'
				: 'Machine'
	);

	let mobileDetailTitle = $derived(
		mobileView === 'preview'
				? mobilePreviewMode === 'browser'
					? 'Browser'
					: 'Preview'
				: mobileView === 'project'
					? isCommitPane
						? workspaceStore.commitProof?.goalLead ? 'All changes' : `Commit ${workspaceStore.commitProof?.sha.slice(0, 7) ?? ''}`
						: isSecondaryMachineTab
							? secondaryMachineTitle
							: 'Machine'
					: headerTitle || machine?.slug || 'Workspace'
	);

	// With a thread held beside the centre, the pane the keyboard is in reads in full ink.
	let splitHasFocus = $derived(
		workspaceStore.inspectorMode === 'thread' && workspaceStore.focusedPane === 'split'
	);

	// ---- The phone's header: what each view is called, its context line, and the panels ----

	let previewPorts = $derived(
		isFrozen || isPaused || isStopped
			? []
			: filterPreviewablePorts(workspaceStore.ports, workspaceSelfPort()).filter((p) => p.http_ok)
	);
	let activePort = $derived(
		workspaceStore.previewTarget.kind === 'port' ? workspaceStore.previewTarget.port : null
	);
	let fileCount = $derived(workspaceStore.openFileTabs.length);
	let terminalsRunning = $derived(
		isFrozen || isPaused || isStopped ? 0 : terminalPanel.runningCount
	);
	let machineStateWord = $derived(
		machine
			? machineStateLabel(machine, isWakingActive ? workspaceStore.wakingState?.tier : null, {
					includeRunning: true
				})
			: ''
	);
	let machineAlert = $derived(hasBrokenConnector || isError);
	let heldThread = $derived.by(() => {
		if (!workspaceStore.sideThread) return null;
		const summary = workspaceStore.splitThreadSummary;
		const status = workspaceStore.splitThread?.status ?? summary?.status;
		return {
			title: workspaceStore.splitThread?.title || summary?.title || 'Thread',
			waiting: status === 'needs_you' || summary?.bucket === 'needs_you',
			working: status === 'working'
		};
	});
	let panelsLive = $derived(portsCount > 0 || terminalsRunning > 0);

	let canStartGoalHere = $derived(
		!isPreUpdate &&
			(workspaceStore.goalsSupported ||
				workspaceStore.goalsSupportedOn(workspaceStore.activeMachineSlug))
	);
	let hasGoalList = $derived(
		!isPreUpdate && (workspaceStore.goalsSupported || workspaceStore.goals.length > 0)
	);
	let hasChatMenu = $derived(
		Boolean(thread && !isDraft && !pageOpen) || canStartGoalHere || (hasGoalList && !goalsOpen)
	);

	// Back returns to the parent only when you came from it; the context line is the way there otherwise.
	let cameFromParent = $derived.by(() => {
		const prev = threadHistory.previous;
		return Boolean(
			parentThread && prev && prev.machine === parentThread.machine && prev.threadId === parentThread.id
		);
	});

	let mobileBackLabel = $derived(
		isSecondaryMachineTab
				? 'Back to Machine overview'
				: backToGoal || (isCommitPane && leadGoal)
					? 'Back to the goal'
					: mobileView === 'chat'
						? parentThread && cameFromParent
							? `Back to ${parentThread.title}`
							: 'Back to Workspace inbox'
						: 'Back to the thread'
	);

	interface MobileSub {
		text: string;
		aria?: string;
		run?: () => void;
		/** Opens a sheet or a menu: the line carries a chevron. */
		popup?: boolean;
		glyph?: boolean;
		mono?: boolean;
	}

	function toggleMachineSwitcher(): void {
		menuOpen = false;
		workspaceStore.projectSwitcherOpen = !workspaceStore.projectSwitcherOpen;
	}

	let mobileSub = $derived.by((): MobileSub | null => {
		if (mobileView === 'chat') {
			if (settingsOpen) return null;
			if (parentThread) {
				return {
					text: `in ${parentThread.title}`,
					aria: `Open the parent thread, ${parentThread.title}`,
					run: openParentThread
				};
			}
			// A goal's worker sits under its goal, as a subagent sits under its parent.
			if (threadGoal && !leadGoal && !isDraft && !pageOpen) {
				const name = workspaceStore.goalNameOf(threadGoal);
				return { text: `in ${name}`, aria: `Open the goal, ${name}`, run: openThreadGoal };
			}
			if (!machine) return null;
			return {
				text: machine.slug,
				aria: `Switch machine (${machine.slug})`,
				run: toggleMachineSwitcher,
				popup: true,
				glyph: true,
				mono: true
			};
		}
		if (mobileView === 'preview') {
			if (mobilePreviewMode === 'browser') {
				return machine ? { text: machine.slug, mono: true } : null;
			}
			if (previewPorts.length === 0) return machine ? { text: machine.slug, mono: true } : null;
			const current = previewPorts.find((p) => p.port === activePort);
			const name = current ? portName(current) : '';
			return {
				text: current ? (name ? `:${current.port} · ${name}` : `:${current.port}`) : 'Choose a port',
				aria: 'Choose a port',
				run: () => {
					portSheetOpen = true;
					void workspaceStore.refreshPorts({ fresh: true });
				},
				popup: true
			};
		}
		if (mobileView === 'project') {
			if (isCommitPane || !machine) return null;
			if (isSecondaryMachineTab) return { text: machine.slug, mono: true };
			return {
				text: machine.slug,
				aria: `Switch machine (${machine.slug})`,
				run: toggleMachineSwitcher,
				popup: true,
				glyph: true,
				mono: true
			};
		}
		return null;
	});

	type PanelTarget = 'chat' | 'terminal' | 'preview' | 'browser' | 'machine' | 'files' | 'held';

	function goSurface(target: PanelTarget): void {
		panelsOpen = false;
		menuOpen = false;
		if (target === 'terminal') {
			// The terminal covers the screen on a phone and closes back to where you were.
			terminalPanel.show();
			return;
		}
		if (target === 'chat') {
			setMobileView('chat');
		} else if (target === 'preview') {
			workspaceStore.openInspector('preview');
			setMobileView('preview');
		} else if (target === 'browser') {
			void preloadNoVNC().catch(() => {});
			workspaceStore.openBrowser();
			setMobileView('preview');
		} else if (target === 'machine') {
			workspaceStore.openInspector('machine');
			setMobileView('project');
		} else if (target === 'files') {
				const id = workspaceStore.activeFileTabId ?? workspaceStore.openFileTabs[0]?.id;
			if (id) workspaceStore.selectFileTab(id);
			else workspaceStore.openFile('', { pin: true });
		} else if (target === 'held') {
				const held = workspaceStore.sideThread;
			if (held) void workspaceStore.selectThread(held.machine, held.threadId);
		}
	}

	function handleMobileBack(): void {
		if (settingsOpen && mobileView === 'chat') {
			workspaceStore.closeSettings();
			setMobileView('inbox');
			return;
		}
		if (goalsOpen && mobileView === 'chat') {
			workspaceStore.closeGoalList();
			setMobileView('inbox');
			return;
		}
		if (backToGoal) {
			closeGoalLog();
			return;
		}
		if (mobileView === 'chat' && parentThread && cameFromParent) {
			openParentThread();
			return;
		}
		if (isSecondaryMachineTab) {
			workspaceStore.machineInspectorTab = 'overview';
			workspaceStore.openInspector('machine');
			return;
		}
		setMobileView(mobileView === 'chat' ? 'inbox' : 'chat');
	}

	let activeCheckoutPath = $derived(
		thread?.worktree ||
			workspaceStore.activeWorktreePath ||
			workspaceStore.gitBranches?.worktree ||
			workspaceStore.gitState?.active_worktree ||
			''
	);

	let branchPlace = $derived(
		threadBranch(thread, {
			machine: workspaceStore.activeMachineSlug,
			branches: workspaceStore.gitBranches,
			worktrees: workspaceStore.gitState?.worktrees
		})
	);

	// The phone's sheet lists the pull request, so opening it reads Git again.
	$effect(() => {
		if (!compact || !menuOpen || mobileView !== 'chat' || !hasThreadTarget) return;
		untrack(() => void workspaceStore.refreshGitBranches(thread?.worktree));
	});

	function copyCheckoutPath(): void {
		const path = activeCheckoutPath;
		closeMenu();
		if (!path || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(path).then(
			() => toast.success('Checkout path copied'),
			() => toast.error('Could not copy path')
		);
	}

	function openSearch(): void {
		closeMenu();
		workspaceStore.paletteOpen = true;
	}

	function autofocusInput(node: HTMLInputElement): void {
		requestAnimationFrame(() => {
			node.focus();
			node.select();
		});
	}

	/**
	 * The goal's rows on its own page: the shared list (goalMenuRows.ts) without
	 * "Open", and Copy link before the row that removes. The "..." menu adds what
	 * the thread had before it led a goal, and the list of shortcuts.
	 */
	function goalHeaderRows(overflow: boolean): ContextMenuInput[] {
		const goal = leadGoal;
		const t = thread;
		if (!goal || !t) return [];
		const rows = goalMenuRows(goal, { omitOpen: true }).map((row) =>
			row && row.type === 'item' && row.id === 'find' ? { ...row, run: openFindInGoalLog } : row
		);
		const extra: ContextMenuInput[] = [
			{ type: 'item', id: 'copy-link', label: 'Copy link', icon: 'link', run: copyLink },
			overflow &&
				t.subscribed && {
					type: 'item',
					id: 'subscribe',
					label: 'Unsubscribe',
					icon: 'bell-off',
					run: toggleSubscribed
				},
			overflow &&
				t.pinned && { type: 'item', id: 'pin', label: 'Unpin', icon: 'pin', run: togglePin },
			overflow &&
				!compact && {
					type: 'item',
					id: 'shortcuts',
					label: 'Keyboard shortcuts',
					icon: 'keyboard',
					shortcut: '?',
					run: () => shortcutsDialog.show()
				}
		];
		const red = rows.findIndex((row) => row && row.type === 'item' && row.danger);
		return red < 0 ? [...rows, ...extra] : [...rows.slice(0, red), ...extra, ...rows.slice(red)];
	}

	/** A right-click on the title and its crumbs: the rows of the "..." menu. */
	function titleContextMenu(): ContextMenuInput[] | null {
		closeMenu();
		switcherOpen = false;
		const t = thread;
		if (!t || isDraft || pageOpen || renaming) return null;
		if (leadGoal) return goalHeaderRows(false);
		const regenerating = workspaceStore.isRegeneratingTitle(t.machine, t.id);
		return [
			{ type: 'item', id: 'rename', label: 'Rename', icon: 'rename', run: startRename },
			(t.turn_count ?? 0) > 0 && {
				type: 'item',
				id: 'retitle',
				label: 'Regenerate title',
				icon: 'refresh',
				disabled: regenerating,
				run: handleRegenerateTitle
			},
			!isActiveSubagent && {
				type: 'item',
				id: 'pin',
				label: t.pinned ? 'Unpin' : 'Pin',
				icon: 'pin',
				run: togglePin
			},
			{
				type: 'item',
				id: 'subscribe',
				label: t.subscribed ? 'Unsubscribe' : 'Subscribe',
				icon: t.subscribed ? 'bell-off' : 'bell',
				run: toggleSubscribed
			},
			{
				type: 'item',
				id: 'settle',
				label: t.settled ? 'Reopen' : 'Mark done',
				icon: t.settled ? 'undo' : 'check',
				run: handleMarkDone
			},
			SEPARATOR,
			(threadGoal || canLeadGoal) && {
				type: 'item',
				id: threadGoal ? 'open-goal' : 'start-goal',
				label: threadGoal ? 'Open goal' : 'Give it a goal',
				icon: 'flag',
				run: openThreadGoal
			},
			{
				type: 'item',
				id: 'find',
				label: 'Find in thread',
				icon: 'search',
				shortcut: '⌘F',
				run: openFind
			},
			{ type: 'item', id: 'copy-link', label: 'Copy link', icon: 'link', run: copyLink },
			{
				type: 'item',
				id: 'delete',
				label: 'Delete',
				icon: 'trash',
				danger: true,
				run: requestDeleteThread
			}
		];
	}
</script>

<svelte:window onclick={handleWindowClick} />

{#snippet menuRow(icon: IconName, label: string, run: () => void, opts: { danger?: boolean; disabled?: boolean; testid?: string; keys?: string } = {})}
	<button
		type="button"
		role="menuitem"
		class="ws-interactive {compact ? 'mob-sheet-item' : 'menu-item'}"
		class:menu-item--danger={opts.danger && !compact}
		class:mob-sheet-item--danger={opts.danger && compact}
		disabled={opts.disabled}
		data-testid={opts.testid}
		onclick={run}
	>
		<Icons name={icon} size={compact ? 16 : 13} />
		<span>{label}</span>
		{#if opts.keys && !compact}<kbd class="menu-keys">{opts.keys}</kbd>{/if}
	</button>
{/snippet}

<!-- The list of shortcuts, over the row that deletes. A phone has no keyboard to list. -->
{#snippet shortcutsRow()}
	{#if !compact}
		{@render menuRow(
			'keyboard',
			'Keyboard shortcuts',
			() => {
				closeMenu();
				shortcutsDialog.show();
			},
			{ keys: '?' }
		)}
	{/if}
{/snippet}

{#snippet menuRule()}
	<div class={compact ? 'mob-sheet-div' : 'menu-div'} role="separator"></div>
{/snippet}

<!-- A goal's one menu, the same on a phone: its words, how it was done, its end. -->
{#snippet goalMenu()}
	{#if thread && leadGoal}
		{#each normalizeContextMenu(goalHeaderRows(true)) as row, i (i)}
			{#if row.type === 'item'}
				{@render menuRow(
					row.icon ?? 'flag',
					row.label,
					() => {
						closeMenu();
						void row.run();
					},
					{
						danger: row.danger,
						disabled: row.disabled,
						keys: row.shortcut,
						testid: row.id === 'changes' ? 'goal-changes' : undefined
					}
				)}
			{:else if row.type === 'separator'}
				{@render menuRule()}
			{/if}
		{/each}
	{/if}
{/snippet}

{#snippet sheetRow(icon: IconName, label: string, run: () => void, opts: { detail?: string; wrap?: boolean; current?: boolean; disabled?: boolean; testid?: string } = {})}
	<button
		type="button"
		role="menuitem"
		class="mob-sheet-item ws-interactive"
		class:is-current={opts.current}
		aria-current={opts.current ? 'true' : undefined}
		disabled={opts.disabled}
		data-testid={opts.testid}
		onclick={run}
	>
		<Icons name={icon} size={16} />
		<span class="mob-sheet-label">{label}</span>
		{#if opts.detail}
			<span class="mob-sheet-detail" class:is-wrap={opts.wrap}>{opts.detail}</span>
		{/if}
		{#if opts.current}
			<span class="mob-sheet-check" aria-hidden="true"><Icons name="check" size={14} /></span>
		{/if}
	</button>
{/snippet}

<!-- The phone's head has no room for the branch icon, so the thread's sheet names the branch. -->
{#snippet branchRows()}
	{#if branchPlace?.branch}
		{@const branch = branchPlace.branch}
		{@render sheetRow(
			'git-branch',
			'Copy branch',
			() => {
				closeMenu();
				copyToClipboard(branch, 'Branch name copied');
			},
			{ detail: branch, wrap: true, testid: 'mob-branch' }
		)}
	{/if}
	{#if branchPlace?.pr}
		{@const pr = branchPlace.pr}
		{@render sheetRow(
			'git-pr',
			`Open PR #${pr.number}`,
			() => {
				closeMenu();
				void workspaceHost.openExternal(pr.url);
			},
			{ detail: pr.state, testid: 'mob-branch-pr' }
		)}
	{/if}
{/snippet}

{#if compact}
	{#if signedOut}
		<!-- Signed out: no inbox to go back to and no panel to open. The bar stays as the place to drag the window. -->
		<header class="mob-header mob-header--bare" data-testid="mob-header-bare"></header>
	{:else if mobileView === 'inbox'}
		<header class="mob-header mob-header--inbox">
			<h1 class="mob-inbox-title">
				<button
					type="button"
					class="mob-view-btn ws-interactive"
					aria-haspopup="dialog"
					aria-expanded={inboxScope.menuOpen}
					aria-label={`Showing ${inboxScopeTitle}. Choose what the inbox lists`}
					onclick={() => {
						workspaceStore.projectSwitcherOpen = false;
						closeMenu();
						inboxScope.menuOpen = true;
					}}
				>
					<span class="mob-view-label">{inboxScopeTitle}</span>
					<Icons name="chevron-down" size={13} />
				</button>
			</h1>

			<div class="mob-right">
				{#if inboxSelect?.active}
					<button
						type="button"
						class="mob-text-btn ws-interactive"
						disabled={inboxSelect.busy !== null}
						onclick={() => inboxSelect.exit()}
					>
						Cancel
					</button>
				{:else}
					<button
						type="button"
						class="mob-icon-btn ws-interactive"
						aria-label="Search workspace"
						title="Search"
						onclick={openSearch}
					>
						<Icons name="search" size={17} />
					</button>

					{#if !isPreUpdate}
						<button
							type="button"
							class="mob-icon-btn ws-interactive"
							aria-label="New thread"
							onclick={() => {
								menuOpen = false;
								workspaceStore.projectSwitcherOpen = false;
								startThreadInScope();
							}}
						>
							<Icons name="square-pen" size={17} />
						</button>
					{/if}
				{/if}
			</div>
		</header>
	{:else}
		<!-- One skeleton on every phone view: back, what you are looking at, its one action, the panels. -->
		<header class="mob-header mob-header--detail" data-mobile-view={mobileView}>
			<button
				type="button"
				class="mob-back-btn ws-interactive"
				aria-label={mobileBackLabel}
				onclick={handleMobileBack}
			>
				<Icons name="chevron-left" size={18} />
			</button>

			<div class="mob-detail-center">
				<h1 class="mob-detail-title" title={mobileDetailTitle}>{mobileDetailTitle}</h1>
				{#if mobileSub}
					{#if mobileSub.run}
						<button
							type="button"
							class="mob-sub mob-sub--btn ws-interactive"
							class:is-frozen={mobileSub.glyph && isFrozen}
							aria-label={mobileSub.aria}
							aria-haspopup={mobileSub.popup ? 'dialog' : undefined}
							data-testid="mob-header-sub"
							onclick={mobileSub.run}
						>
							{#if mobileSub.glyph && machine}
								<MachineStatusGlyph {machine} snowflakeSize={10} />
							{/if}
							<span class="mob-sub-text" class:ws-mono={mobileSub.mono}>{mobileSub.text}</span>
							{#if mobileSub.popup}
								<span class="mob-sub-chev" aria-hidden="true">
									<Icons name="chevron-down" size={10} />
								</span>
							{/if}
						</button>
					{:else}
						<span class="mob-sub" data-testid="mob-header-sub">
							<span class="mob-sub-text" class:ws-mono={mobileSub.mono}>{mobileSub.text}</span>
						</span>
					{/if}
				{/if}
			</div>

			<div class="mob-right">
				{#if mobileView === 'chat' && hasChatMenu}
					<button
						bind:this={menuBtnEl}
						type="button"
						class="mob-icon-btn ws-interactive"
						aria-label={leadGoal ? 'Goal actions' : 'Thread actions'}
						aria-haspopup="menu"
						aria-expanded={menuOpen}
						onclick={() => {
							workspaceStore.projectSwitcherOpen = false;
							menuOpen = !menuOpen;
						}}
					>
						<Icons name="more" size={17} />
					</button>
				{:else if mobileView === 'preview'}
					<button
						type="button"
						class="mob-icon-btn ws-interactive"
						aria-label="Reload"
						onclick={() => surfaceCommands.reload()}
					>
						<Icons name="refresh" size={16} />
					</button>
				{/if}

				{#if !noMachines}
				<button
					type="button"
					class="mob-icon-btn ws-interactive"
					aria-label="Panels"
					aria-haspopup="dialog"
					aria-expanded={panelsOpen}
					data-testid="mob-panels"
					onclick={() => {
						menuOpen = false;
						workspaceStore.projectSwitcherOpen = false;
						panelsOpen = true;
					}}
				>
					<Icons name="panels" size={17} />
					{#if machineAlert}
						<span class="mob-icon-dot mob-icon-dot--err" aria-hidden="true"></span>
					{:else if panelsLive}
						<span class="mob-icon-dot mob-icon-dot--live" aria-hidden="true"></span>
					{/if}
				</button>
				{/if}
			</div>
		</header>
	{/if}

	<!-- Panels: every surface beside the thread, each with what is live in it. -->
	<BottomSheet
		open={panelsOpen}
		role="menu"
		ariaLabel="Panels"
		closeStyle="none"
		onClose={() => (panelsOpen = false)}
	>
		<div class="mob-sheet-list" data-testid="mob-panels-sheet">
			{@render sheetRow('message', 'Thread', () => goSurface('chat'), {
				detail: goalsOpen ? 'Goals' : headerTitle || undefined,
				current: mobileView === 'chat',
				testid: 'panel-thread'
			})}
			{@render sheetRow('terminal', 'Terminal', () => goSurface('terminal'), {
				detail: terminalsRunning > 0 ? `${terminalsRunning} running` : undefined,
				testid: 'panel-terminal'
			})}
			{@render sheetRow('globe', 'Preview', () => goSurface('preview'), {
				detail: portsCount > 0 ? `${portsCount} ${portsCount === 1 ? 'port' : 'ports'}` : undefined,
				current: mobileView === 'preview' && mobilePreviewMode === 'preview',
				testid: 'panel-preview'
			})}
			{@render sheetRow('compass', 'Browser', () => goSurface('browser'), {
				current: mobileView === 'preview' && mobilePreviewMode === 'browser',
				testid: 'panel-browser'
			})}
			{@render sheetRow('cpu', 'Machine', () => goSurface('machine'), {
				detail: machineStateWord || undefined,
				current: mobileView === 'project' && !isCommitPane,
				testid: 'panel-machine'
			})}
			{@render sheetRow('folder', 'Files', () => goSurface('files'), {
				detail: fileCount > 0 ? `${fileCount} open` : 'Browse',
				testid: 'panel-files'
			})}
			{#if heldThread}
				{@render sheetRow('thread-side', heldThread.title, () => goSurface('held'), {
					detail: heldThread.waiting ? 'Needs you' : heldThread.working ? 'Working' : undefined,
					testid: 'panel-held-thread'
				})}
			{/if}
		</div>
	</BottomSheet>

	<BottomSheet
		open={portSheetOpen}
		role="menu"
		title="Ports"
		onClose={() => (portSheetOpen = false)}
	>
		<div class="mob-sheet-list">
			{#each previewPorts as p (p.port)}
				<button
					type="button"
					role="menuitemradio"
					aria-checked={p.port === activePort}
					class="mob-sheet-item ws-interactive"
					class:is-current={p.port === activePort}
					onclick={() => {
						portSheetOpen = false;
						workspaceStore.openPortPreview(p.port, { userPicked: true });
					}}
				>
					<span class="mob-sheet-port ws-mono ws-tabular">:{p.port}</span>
					<span class="mob-sheet-label">{portName(p)}</span>
					{#if p.port === activePort}
						<span class="mob-sheet-check" aria-hidden="true"><Icons name="check" size={14} /></span>
					{/if}
				</button>
			{/each}
		</div>
	</BottomSheet>

	<!-- The thread's own actions, and nothing else: no panel, theme or account rows. -->
	<BottomSheet
		open={menuOpen && mobileView === 'chat'}
		role="menu"
		ariaLabel={leadGoal ? 'Goal actions' : 'Thread actions'}
		closeStyle="none"
		onClose={closeMenu}
	>
		<div class="mob-sheet-list" data-testid="mob-thread-sheet">
			{#if renaming && thread}
				<form
					class="mob-rename-form"
					onsubmit={(e) => {
						e.preventDefault();
						void commitRename();
					}}
				>
					<input
						type="text"
						class="mob-rename-input"
						use:autofocusInput
						bind:value={renameDraft}
						aria-label="Thread title"
					/>
					<button type="submit" class="mob-rename-save ws-interactive">Save</button>
				</form>
				{#if (thread.turn_count ?? 0) > 0}
					{@const regenerating = workspaceStore.isRegeneratingTitle(thread.machine, thread.id)}
					{@render menuRow(
						'refresh',
						regenerating ? 'Regenerating title…' : 'Regenerate title',
						() => {
							renaming = false;
							void handleRegenerateTitle();
						},
						{ disabled: regenerating }
					)}
				{/if}
			{:else if leadGoal && !pageOpen}
				{@render goalMenu()}
				{@render menuRule()}
				{@render branchRows()}
				{@render menuRow('flag', 'All goals', openAllGoals)}
			{:else if thread && !isDraft && !pageOpen}
				{@render menuRow('search', 'Find in thread', openFind)}
				{@render menuRow('edit', 'Rename', startRename)}
				{#if !isActiveSubagent}
					{@render menuRow('pin', thread.pinned ? 'Unpin' : 'Pin', togglePin)}
				{/if}
				{@render menuRow('bell', thread.subscribed ? 'Unsubscribe' : 'Subscribe', toggleSubscribed)}
				{@render menuRow('check', thread.settled ? 'Reopen' : 'Mark done', handleMarkDone)}
				{#if threadGoal || canLeadGoal}
					{@render menuRow('flag', threadGoal ? 'Open goal' : 'Give it a goal', openThreadGoal)}
				{/if}
				{@render menuRow('link', 'Copy link', copyLink)}
				{@render branchRows()}
				{#if activeCheckoutPath}
					{@render sheetRow('folder', 'Copy checkout path', copyCheckoutPath, {
						detail: formatRepoBreadcrumb(activeCheckoutPath),
						wrap: true,
						testid: 'mob-checkout'
					})}
				{/if}
				{@render menuRule()}
				{@render menuRow('trash', 'Delete', requestDeleteThread, { danger: true })}
			{:else}
				{#if canStartGoalHere}
					{@render menuRow('flag', 'New goal', () => {
						closeMenu();
						workspaceStore.openStartGoalDialog();
					}, { testid: 'mob-new-goal' })}
				{/if}
				{#if hasGoalList && !goalsOpen}
					{@render menuRow('flag', 'All goals', openAllGoals)}
				{/if}
			{/if}
		</div>
	</BottomSheet>
{:else}
	<header class="top-header" class:is-bare={noMachines}>
		<div class="top-left">
			{#if !workspaceStore.railOpen}
				<button
					type="button"
					class="ws-head-btn ws-interactive"
					title={`Show sidebar (${formatShortcut('⌘\\')})`}
					aria-label="Show sidebar"
					data-testid="show-sidebar"
					onclick={() => {
						workspaceStore.railOpen = true;
					}}
				>
					<Icons name="sidebar" size={15} />
				</button>
			{/if}

			{#if machine}
				<div class="switcher-anchor" bind:this={switcherEl}>
					<button
						bind:this={switcherBtnEl}
						type="button"
						class="machine-pill ws-interactive"
						class:is-frozen={isFrozen}
						aria-haspopup="menu"
						aria-expanded={switcherOpen}
						title="Switch machine"
						onclick={() => {
							menuOpen = false;
							switcherOpen = !switcherOpen;
						}}
					>
						<MachineStatusGlyph {machine} snowflakeSize={12} />
						<span class="machine-slug ws-mono">{machine.slug}</span>
						<span class="pill-chev"><Icons name="chevron-down" size={12} /></span>
					</button>
					<ProjectSwitcher
						open={switcherOpen}
						mode="popover"
						preserveDraft={workspaceStore.draftNewThread}
						onClose={() => {
							switcherOpen = false;
						}}
					/>
				</div>
			{/if}

			{#if !isPreUpdate && (renaming || headerTitle)}
				<span class="slash" aria-hidden="true">/</span>

				<!-- The crumbs and the title answer a right-click together. No box of its own. -->
				<div
					class="title-block"
					use:contextMenuTarget={{
						label: leadGoal ? 'Goal actions' : 'Thread actions',
						build: titleContextMenu
					}}
				>
				{#if parentThread}
					<button
						type="button"
						class="crumb-btn crumb-btn--thread ws-interactive"
						data-testid="parent-crumb"
						title={parentThread.title}
						onclick={openParentThread}
					>
						{parentThread.title}
					</button>
					<span class="slash" aria-hidden="true">/</span>
				{/if}

				{#if leadGoal && !pageOpen}
					<!-- A goal's page sits under the list of all goals. -->
					<button type="button" class="crumb-btn ws-interactive" data-testid="goals-crumb" onclick={openAllGoals}>
						Goals
					</button>
					<span class="slash" aria-hidden="true">/</span>
				{/if}

				{#if renaming && thread}
					<input
						type="text"
						class="header-rename-input"
						use:autofocusInput
						bind:value={renameDraft}
						aria-label="Rename thread"
						onkeydown={(e) => {
							if (e.key === 'Enter') {
								e.preventDefault();
								void commitRename();
							} else if (e.key === 'Escape') {
								e.preventDefault();
								renaming = false;
							}
						}}
						onblur={() => void commitRename()}
					/>
				{:else}
					<h1 class="thread-title" class:is-unfocused={splitHasFocus} title={headerTitle}>
						{headerTitle}
					</h1>
				{/if}
				</div>
			{/if}
		</div>

		{#if thread && !isDraft && !pageOpen}
			<div class="top-right">
				<BranchCue {thread} />
				<button
					type="button"
					class="ws-head-btn ws-interactive"
					title={`${leadGoal ? 'Find in log' : 'Find in thread'} (${formatShortcut('⌘F')})`}
					aria-label={leadGoal ? 'Find in log' : 'Find in thread'}
					data-testid="thread-find"
					onclick={leadGoal ? openFindInGoalLog : openFind}
				>
					<Icons name="search" size={14} />
				</button>
				<div class="overflow-wrap" bind:this={menuEl}>
					<button
						bind:this={menuBtnEl}
						type="button"
						class="ws-head-btn ws-interactive"
						class:is-on={menuOpen}
						aria-label={leadGoal ? 'Goal actions' : 'Thread actions'}
						title={leadGoal ? 'Goal actions' : 'Thread actions'}
						aria-haspopup="menu"
						aria-expanded={menuOpen}
						onclick={() => {
							switcherOpen = false;
							menuOpen = !menuOpen;
						}}
					>
						<Icons name="more" size={15} />
					</button>
					{#if menuOpen}
						<div class="overflow-menu" role="menu">
							{#if leadGoal}
								{@render goalMenu()}
							{:else}
								{@render menuRow('edit', 'Rename', startRename)}
								{#if (thread.turn_count ?? 0) > 0}
									{@const regenerating = workspaceStore.isRegeneratingTitle(thread.machine, thread.id)}
									{@render menuRow(
										'refresh',
										regenerating ? 'Regenerating title…' : 'Regenerate title',
										() => void handleRegenerateTitle(),
										{ disabled: regenerating }
									)}
								{/if}
								{#if !isActiveSubagent}
									{@render menuRow('pin', thread.pinned ? 'Unpin' : 'Pin', togglePin)}
								{/if}
								{@render menuRow('bell', thread.subscribed ? 'Unsubscribe' : 'Subscribe', toggleSubscribed)}
								{@render menuRow('check', thread.settled ? 'Reopen' : 'Mark done', handleMarkDone)}
								{#if threadGoal || canLeadGoal}
									{@render menuRow('flag', threadGoal ? 'Open goal' : 'Give it a goal', openThreadGoal)}
								{/if}
								{@render menuRow('link', 'Copy link', copyLink)}
								{@render shortcutsRow()}
								{@render menuRule()}
								{@render menuRow('trash', 'Delete', requestDeleteThread, { danger: true })}
							{/if}
						</div>
					{/if}
				</div>
			</div>
		{/if}
	</header>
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
	onconfirm={() => void handleDeleteThread()}
	onclose={() => {
		if (!busyDeleteThread) pendingDeleteThread = null;
	}}
/>

<style>
	/* ---------- Desktop Top Header (48px, uniform 28px controls) ---------- */

	.top-header {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		padding: 0 12px;
		border-bottom: 1px solid var(--ws-hairline, var(--ws-border-soft));
		background: var(--ws-canvas-bg);
		flex: none;
		min-width: 0;
		z-index: 25;
	}
	/* Nothing to name: no rule under an empty bar, so the start screen is one surface. */
	.top-header.is-bare {
		border-bottom-color: transparent;
	}
	.title-block {
		display: contents;
	}

	.top-left {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 112px;
		flex: 1 1 auto;
		overflow: visible;
	}

	.top-right {
		display: flex;
		align-items: center;
		gap: 2px;
		flex-shrink: 0;
	}

	.switcher-anchor {
		position: relative;
		flex: none;
	}

	.machine-pill {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 28px;
		box-sizing: border-box;
		padding: 0 8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 13px;
		cursor: pointer;
		max-width: 180px;
		flex-shrink: 0;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.machine-pill:hover {
			background: var(--hk-hover);
		}
	}
	.machine-pill:active {
		transform: scale(0.97);
	}
	.machine-pill.is-frozen {
		color: var(--ws-ink-2);
	}

	.pill-chev {
		display: inline-flex;
		color: var(--hk-text-3);
		flex: none;
	}

	.machine-slug {
		font-weight: 500;
		font-size: 13px;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.slash {
		color: var(--ws-ink-3);
		font-size: 13px;
		flex: none;
	}

	/* A crumb above the title: the list the open page belongs to. */
	.crumb-btn {
		flex: none;
		height: 24px;
		margin: 0 -4px;
		padding: 0 4px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 13.5px;
		font-weight: 500;
		cursor: pointer;
	}
	/* A thread's title as a crumb gives way before the open thread's own. */
	.crumb-btn--thread {
		flex: 0 4 auto;
		min-width: 48px;
		max-width: 260px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.crumb-btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.crumb-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.thread-title {
		margin: 0;
		min-width: 40px;
		flex: 1 1 40px;
		font-size: 13.5px;
		line-height: 19px;
		font-weight: 600;
		letter-spacing: -0.015em;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.thread-title.is-unfocused {
		color: var(--ws-ink-2);
	}

	.header-rename-input {
		flex: 1 1 0;
		min-width: 120px;
		max-width: 380px;
		height: 28px;
		padding: 0 8px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-base);
		font-weight: 500;
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.overflow-wrap {
		position: relative;
	}

	.overflow-menu {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		min-width: 212px;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 60;
	}

	.menu-item {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		height: 32px;
		padding: 0 10px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-md);
		text-decoration: none;
		cursor: pointer;
		text-align: left;
	}
	@media (hover: hover) and (pointer: fine) {
		.menu-item:hover {
			background: var(--hk-hover);
		}
		.menu-item--danger:hover {
			background: var(--hk-err-wash);
		}
	}
	.menu-item--danger {
		color: var(--hk-err);
	}
	.menu-keys {
		flex: none;
		margin-left: auto;
		font-family: var(--hk-font-mono);
		font-size: 11px;
		color: var(--ws-ink-3);
	}
	.menu-div {
		height: 1px;
		margin: 4px 6px;
		background: var(--ws-border-soft);
	}

	.mob-sheet-item.mob-sheet-item--danger {
		color: var(--hk-err);
	}

	.mob-rename-form {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 8px 4px;
	}
	.mob-rename-input {
		flex: 1;
		height: 40px;
		padding: 0 10px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 16px;
		outline: none;
	}
	.mob-rename-save {
		height: 40px;
		min-width: 44px;
		padding: 0 14px;
		border: 0;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}

	/* ---------- Mobile Top Header (Single-row 48px Translucent Glass) ---------- */

	.mob-header {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		height: var(--ws-mobile-header-h, 48px);
		box-sizing: border-box;
		padding: 0 10px 0 16px;
		padding-top: env(safe-area-inset-top, 0px);
		background: var(--ws-header-glass-bg, var(--ws-glass-bg));
		backdrop-filter: var(--ws-glass-blur, blur(16px) saturate(160%));
		-webkit-backdrop-filter: var(--ws-glass-blur, blur(16px) saturate(160%));
		border-bottom: 1px solid var(--ws-hairline, var(--ws-border-soft));
		flex: none;
		z-index: 25;
	}

	.mob-header--inbox {
		padding: 0 10px 0 16px;
	}

	.mob-header--bare {
		border-bottom-color: transparent;
		background: var(--ws-canvas-bg);
		backdrop-filter: none;
		-webkit-backdrop-filter: none;
	}

	.mob-inbox-title {
		min-width: 0;
		margin: 0;
		font-size: 15px;
		line-height: 20px;
		font-weight: 600;
		letter-spacing: -0.015em;
		color: var(--ws-ink);
	}

	.mob-view-label {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mob-view-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
		max-width: 100%;
		margin: 0;
		padding: 0;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		letter-spacing: inherit;
		cursor: pointer;
	}
	/* 44px touch target around a 20px line of text */
	.mob-view-btn::after {
		content: '';
		position: absolute;
		inset: -12px -8px;
	}

	.mob-header--detail {
		gap: 4px;
		padding: 0 8px 0 6px;
	}

	/* The context line under the title: the parent thread, the machine, the port. */
	.mob-sub {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		max-width: 100%;
		min-width: 0;
		padding: 0;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 11.5px;
		line-height: 14px;
		text-align: left;
	}
	.mob-sub--btn {
		cursor: pointer;
	}
	/* A 14px line with a 40px touch area that stops short of the title above it. */
	.mob-sub--btn::after {
		content: '';
		position: absolute;
		inset: -4px -8px -14px;
	}
	.mob-sub--btn:active {
		color: var(--ws-ink);
	}
	.mob-sub--btn:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.mob-sub.is-frozen {
		color: var(--ws-ink-3);
	}
	.mob-sub-text {
		flex: 0 1 auto;
		min-width: 0;
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mob-sub-chev {
		display: inline-flex;
		align-items: center;
		flex: none;
		color: var(--ws-ink-3);
	}

	.mob-back-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 34px;
		height: 34px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink);
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-back-btn::after {
		content: '';
		position: absolute;
		inset: -5px;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-back-btn:hover {
			background: var(--hk-hover);
		}
	}
	.mob-back-btn:active {
		background: var(--hk-hover);
		transform: scale(0.97);
	}

	.mob-detail-center {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		justify-content: center;
		flex: 1 1 auto;
		min-width: 0;
		padding-left: 2px;
		gap: 1px;
	}
	.mob-detail-title {
		margin: 0;
		max-width: 100%;
		font-size: 14px;
		line-height: 17px;
		font-weight: 600;
		letter-spacing: -0.015em;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-right {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		flex: none;
	}

	.mob-icon-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-text-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		height: 34px;
		padding: 0 9px;
		border: 0;
		border-radius: var(--ws-radius-btn-md, 7px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 14px;
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}
	.mob-text-btn::after {
		content: '';
		position: absolute;
		inset: -5px 0;
	}
	.mob-text-btn:disabled {
		opacity: 0.35;
		cursor: default;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-text-btn:hover:not(:disabled) {
			background: var(--hk-hover);
			color: var(--ws-ink);
		}
	}
	.mob-text-btn:active:not(:disabled) {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}

	/* 36px drawn, 44px to touch; the 8px gap keeps neighbours' areas apart. */
	.mob-icon-btn::after {
		content: '';
		position: absolute;
		inset: -4px;
	}
	.mob-icon-btn:disabled {
		opacity: 0.35;
		cursor: default;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-icon-btn:hover:not(:disabled) {
			background: var(--hk-hover);
			color: var(--ws-ink);
		}
	}
	.mob-icon-btn:active:not(:disabled) {
		background: var(--hk-hover);
		color: var(--ws-ink);
		transform: scale(0.97);
	}

	.mob-icon-dot {
		position: absolute;
		top: 6px;
		right: 5px;
		width: 6px;
		height: 6px;
		border-radius: 999px;
		pointer-events: none;
	}
	.mob-icon-dot--live {
		background: var(--ws-ink-3);
	}
	.mob-icon-dot--err {
		background: var(--hk-err-dot);
	}

	.mob-sheet-list {
		display: flex;
		flex-direction: column;
		padding: 2px 10px max(14px, env(safe-area-inset-bottom));
	}
	.mob-sheet-label {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mob-sheet-detail {
		flex: 0 1 auto;
		min-width: 0;
		max-width: 55%;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-md);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	/* The whole name is the point of the row, so a long one takes more lines. */
	.mob-sheet-detail.is-wrap {
		overflow-wrap: anywhere;
		text-align: right;
		white-space: normal;
	}
	.mob-sheet-check {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-2);
	}
	.mob-sheet-port {
		flex: none;
		min-width: 52px;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-2);
	}
	.mob-sheet-item.is-current {
		background: var(--ws-selected-row-bg);
	}
	.mob-sheet-item:disabled {
		opacity: 0.45;
		cursor: default;
	}

	.mob-sheet-item {
		display: flex;
		align-items: center;
		gap: 12px;
		flex: none;
		width: 100%;
		min-height: 46px;
		padding: 0 12px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-base);
		text-decoration: none;
		cursor: pointer;
		text-align: left;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-sheet-item:hover {
			background: var(--hk-hover);
		}
	}

	.mob-sheet-div {
		flex: none;
		height: 1px;
		margin: 6px 4px;
		background: var(--ws-border-soft);
	}

</style>
