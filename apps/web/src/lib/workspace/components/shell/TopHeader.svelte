<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';
	import { preloadNoVNC } from '$lib/workspace/api';
	import { deleteThreadDescription } from '$lib/workspace/confirmCopy';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { hostedDashboardUrl, workspaceHost } from '$lib/workspace/host';
	import {
		inboxScope,
		resolveInboxScope,
		startThreadInScope
	} from '$lib/workspace/inboxScope.svelte';
	import { inboxBulkSelect } from '$lib/workspace/bulkSelect.svelte';
	import { wakeWords } from '$lib/frozen';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import { countRunningApps, workspaceSelfPort } from '$lib/workspace/ports';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import Icons, { type IconName } from './Icons.svelte';
	import MachineStatusGlyph from './MachineStatusGlyph.svelte';
	import ProjectSwitcher from './ProjectSwitcher.svelte';
	import SegmentedControl from './SegmentedControl.svelte';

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
	let headerWidth = $state(0);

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
	let isUntouchedDraft = $derived(
		workspaceStore.mobileTab === 'chat' && isDraft && !workspaceStore.composerDraft.trim()
	);
	let collapseInactivePills = $derived(
		!compact &&
			workspaceStore.inspectorMode !== null &&
			(headerWidth === 0 || headerWidth < 680)
	);
	let hideThreadTitle = $derived(!compact && !renaming && headerWidth > 0 && headerWidth < 460);
	let previewCompact = $derived(collapseInactivePills);
	let browserCompact = $derived(collapseInactivePills);
	let machineCompact = $derived(collapseInactivePills);

	let mobileView = $derived<'inbox' | 'chat' | 'preview' | 'project'>(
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
	let pendingMachineCount = $derived(
		workspaceStore.governance?.pending_approvals.filter((a) => a.status === 'pending').length ??
			machine?.pending_approvals ??
			0
	);
	let hasBrokenConnector = $derived(workspaceStore.brokenConnectorsCount > 0);

	let headerTitle = $derived.by(() => {
		if (isPreUpdate) return '';
		if (!workspaceStore.initialized && !hasThreadTarget) return '';
		if (goalsOpen) return 'Goals';
		if (isDraft) return 'New thread';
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

	let themeLabel = $derived(
		theme.choice === 'light' ? 'Light' : theme.choice === 'dark' ? 'Dark' : 'System'
	);

	function cycleTheme(): void {
		const order: readonly ThemeChoice[] = ['system', 'light', 'dark'];
		const next = order[(order.indexOf(theme.choice) + 1) % order.length];
		setTheme(next);
	}

	$effect(() => {
		if (!compact || !menuOpen) return;
		return transientOverlayRegistry.register(closeMenu);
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

	function setMobilePreviewMode(mode: 'preview' | 'browser'): void {
		if (mode === 'browser') {
			void preloadNoVNC().catch(() => {});
			workspaceStore.openBrowser();
		} else {
			workspaceStore.openInspector('preview');
		}
	}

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

	function goalAction(kind: 'edit' | 'done' | 'rename' | 'remove'): void {
		closeMenu();
		if (leadGoal) workspaceStore.openGoalAction(kind, leadGoal);
	}

	async function setGoalPaused(paused: boolean): Promise<void> {
		closeMenu();
		if (!leadGoal) return;
		try {
			if (paused) await workspaceStore.pauseGoal(leadGoal.lead_thread_id, { machine: leadGoal.machine });
			else await workspaceStore.resumeGoal(leadGoal.lead_thread_id, { machine: leadGoal.machine });
		} catch (err) {
			toast.error(
				formatWorkspaceError(err, paused ? 'The goal did not pause.' : 'The goal did not resume.')
			);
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

	/** Everything the goal committed, in the right pane. Only here: nobody has to read it (DECISIONS I-2653). */
	function openGoalChanges(): void {
		closeMenu();
		if (!leadGoal) return;
		workspaceStore.openGoalChanges(leadGoal);
	}

	/** The centre shows the lead's own thread. Before the lead has written steps it does so by itself. */
	let logShown = $derived(Boolean(leadGoal) && (workspaceStore.goalLogOpen || workspaceStore.findInThreadOpen));

	// On a phone the way back from the log is the goal, then the inbox.
	// A delegated subagent sits under the thread that started it. The summary answers while the thread loads.
	let parentThread = $derived.by(() => {
		const t = thread ?? threadSummary;
		if (isDraft || goalsOpen || !t?.is_subagent || !t.parent_thread_id) return undefined;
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
			? 'Preview'
			: mobileView === 'project'
				? isCommitPane
					? workspaceStore.commitProof?.goalLead ? 'All changes' : `Commit ${workspaceStore.commitProof?.sha.slice(0, 7) ?? ''}`
					: isSecondaryMachineTab
						? secondaryMachineTitle
						: 'Machine'
				: headerTitle || machine?.slug || 'Workspace'
	);

	function handleMobileBack(): void {
		if (goalsOpen && mobileView === 'chat') {
			workspaceStore.closeGoalList();
			setMobileView('inbox');
			return;
		}
		if (backToGoal) {
			closeGoalLog();
			return;
		}
		if (mobileView === 'chat' && parentThread) {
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

	function copyCheckoutPath(): void {
		const path = activeCheckoutPath;
		closeMenu();
		if (!path || typeof navigator === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(path).then(
			() => toast.success('Checkout path copied'),
			() => toast.error('Could not copy path')
		);
	}

	function toggleBrowserSurface(): void {
		if (workspaceStore.inspectorMode === 'browser') {
			workspaceStore.inspectorMode = null;
		} else {
			workspaceStore.openBrowser();
		}
	}

	function openSearch(): void {
		closeMenu();
		workspaceStore.paletteOpen = true;
	}

	function handleRefresh(): void {
		closeMenu();
		void workspaceStore.refreshAll(true);
	}

	function autofocusInput(node: HTMLInputElement): void {
		requestAnimationFrame(() => {
			node.focus();
			node.select();
		});
	}
</script>

<svelte:window onclick={handleWindowClick} />

{#snippet menuRow(icon: IconName, label: string, run: () => void, opts: { danger?: boolean; disabled?: boolean; testid?: string } = {})}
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
	</button>
{/snippet}

{#snippet menuRule()}
	<div class={compact ? 'mob-sheet-div' : 'menu-div'} role="separator"></div>
{/snippet}

<!-- A goal's one menu, the same on a phone: its words, how it was done, its end. -->
{#snippet goalMenu()}
	{#if thread && leadGoal}
		{@render menuRow('edit', 'Edit goal', () => goalAction('edit'))}
		{#if !leadGoal.finished_at}
			{#if leadGoal.paused_at}
				{@render menuRow('play', 'Resume', () => void setGoalPaused(false))}
			{:else}
				{@render menuRow('pause', 'Pause', () => void setGoalPaused(true))}
			{/if}
		{/if}
		{@render menuRow('square-pen', 'Rename', () => goalAction('rename'))}
		{@render menuRow('link', 'Copy link', copyLink)}
		<!-- A goal alerts by itself and has its place in the rail. What the thread had before it led one can be taken off. -->
		{#if thread.subscribed}{@render menuRow('bell', 'Unsubscribe', toggleSubscribed)}{/if}
		{#if thread.pinned}{@render menuRow('pin', 'Unpin', togglePin)}{/if}
		{@render menuRule()}
		{@render menuRow('search', 'Find in log', openFindInGoalLog)}
		{@render menuRow('diff', 'All changes', openGoalChanges, { testid: 'goal-changes' })}
		{@render menuRule()}
		{@render menuRow('check', thread.settled ? 'Reopen' : 'Mark all done', () => {
			if (thread.settled) {
				closeMenu();
				void workspaceStore.reopenGoalThread(leadGoal);
			} else {
				goalAction('done');
			}
		})}
		{@render menuRow('trash', 'Remove goal', () => goalAction('remove'), { danger: true })}
	{/if}
{/snippet}

{#if compact}
	{#if mobileView === 'inbox'}
		<header class="mob-header mob-header--inbox">
			<div class="mob-inbox-brand">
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
				<span class="mob-beta-pill" aria-hidden="true">Beta</span>
			</div>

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
				{#if inboxSelect && workspaceStore.threads.length > 0}
					<button
						type="button"
						class="mob-text-btn ws-interactive"
						onclick={() => {
							menuOpen = false;
							workspaceStore.projectSwitcherOpen = false;
							inboxSelect.enter();
						}}
					>
						Select
					</button>
				{/if}
				<button
					type="button"
					class="mob-icon-btn ws-interactive"
					aria-label="Search workspace"
					title="Search"
					onclick={openSearch}
				>
					<Icons name="search" size={16} />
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
						<Icons name="square-pen" size={16} />
					</button>
				{/if}

				<button
					type="button"
					class="mob-icon-btn ws-interactive"
					aria-label="More actions"
					aria-haspopup="menu"
					aria-expanded={menuOpen}
					onclick={() => {
						workspaceStore.projectSwitcherOpen = false;
						menuOpen = !menuOpen;
					}}
				>
					<Icons name="more" size={16} />
				</button>
				{/if}
			</div>
		</header>
	{:else}
		<header class="mob-header mob-header--detail">
			<button
				type="button"
				class="mob-back-btn ws-interactive"
				aria-label={isSecondaryMachineTab
					? 'Back to Machine overview'
					: backToGoal || (isCommitPane && leadGoal)
						? 'Back to the goal'
						: mobileView === 'chat'
							? parentThread
								? `Back to ${parentThread.title}`
								: 'Back to Workspace inbox'
							: 'Back to chat'}
				onclick={handleMobileBack}
			>
				<Icons name="chevron-left" size={18} />
			</button>

			{#if mobileView === 'preview'}
				<div class="mob-detail-center mob-detail-center--seg">
					<SegmentedControl
						options={[
							{ value: 'preview', label: 'App', badge: portsCount > 0 ? portsCount : null },
							{ value: 'browser', label: 'Browser' }
						]}
						value={mobilePreviewMode}
						ariaLabel="Preview mode"
						role="tablist"
						size="sm"
						equalWidth={true}
						onchange={(mode) => setMobilePreviewMode(mode)}
					/>
				</div>
			{:else if mobileView === 'project' && !isSecondaryMachineTab && !isCommitPane}
				<div class="mob-detail-center mob-detail-center--seg">
					<SegmentedControl
						options={[
							{ value: 'overview', label: 'Overview' },
							{
								value: 'access',
								label: 'Access',
								badge: pendingMachineCount > 0 ? pendingMachineCount : null
							}
						]}
						value={workspaceStore.machineInspectorTab === 'access' ? 'access' : 'overview'}
						ariaLabel="Machine sections"
						role="tablist"
						size="sm"
						equalWidth={true}
						onchange={(tab) => {
							workspaceStore.machineInspectorTab = tab;
							workspaceStore.openInspector('machine');
						}}
					/>
				</div>
			{:else}
				<div class="mob-detail-center">
					<h1 class="mob-detail-title" title={mobileDetailTitle}>{mobileDetailTitle}</h1>
					{#if machine && !isCommitPane}
						<button
							type="button"
							class="mob-machine-trigger ws-interactive"
							class:is-frozen={isFrozen}
							aria-haspopup="menu"
							aria-expanded={workspaceStore.projectSwitcherOpen}
							aria-label={`Switch machine (${machine.slug})`}
							onclick={() => {
								menuOpen = false;
								workspaceStore.projectSwitcherOpen = !workspaceStore.projectSwitcherOpen;
							}}
						>
							<MachineStatusGlyph {machine} snowflakeSize={10} />
							<span class="mob-machine-slug ws-mono">{machine.slug}</span>
							<span class="mob-machine-chev" aria-hidden="true">
								<Icons name="chevron-down" size={10} />
							</span>
						</button>
					{/if}
				</div>
			{/if}

			<div class="mob-right">
				{#if mobileView === 'chat' || (mobileView === 'project' && !isCommitPane)}
					<button
						type="button"
						class="mob-icon-btn ws-interactive"
						aria-label={portsCount > 0 ? `Open preview (${portsCount})` : 'Open preview'}
						title="Preview"
						onclick={() => {
							workspaceStore.openInspector('preview');
							setMobileView('preview');
						}}
					>
						<Icons name="globe" size={16} />
						{#if portsCount > 0}
							<span class="mob-icon-dot mob-icon-dot--ok" aria-hidden="true"></span>
						{/if}
					</button>

					<button
						type="button"
						class="mob-icon-btn ws-interactive"
						aria-label="Open browser"
						title="Browser"
						onclick={() => {
							workspaceStore.openBrowser();
							setMobileView('preview');
						}}
					>
						<Icons name="compass" size={16} />
					</button>
				{/if}

				{#if mobileView === 'chat' || mobileView === 'preview'}
					<button
						type="button"
						class="mob-icon-btn ws-interactive"
						aria-label={pendingMachineCount > 0
							? `Open machine (${pendingMachineCount} pending)`
							: 'Open machine'}
						title="Machine"
						onclick={() => {
							workspaceStore.openInspector('machine');
							setMobileView('project');
						}}
					>
						<Icons name="cpu" size={16} />
						{#if hasBrokenConnector || isError}
							<span class="mob-icon-dot mob-icon-dot--err" aria-hidden="true"></span>
						{/if}
					</button>
				{/if}

				<button
					bind:this={menuBtnEl}
					type="button"
					class="mob-icon-btn ws-interactive"
					aria-label="More actions"
					aria-haspopup="menu"
					aria-expanded={menuOpen}
					onclick={() => {
						workspaceStore.projectSwitcherOpen = false;
						menuOpen = !menuOpen;
					}}
				>
					<Icons name="more" size={16} />
				</button>
			</div>
		</header>
	{/if}

	{#if menuOpen}
		<button
			type="button"
			class="mob-sheet-scrim"
			aria-label="Close actions"
			onclick={closeMenu}
		></button>
		<div class="mob-action-sheet" role="menu" aria-label="Workspace actions">
			<div class="mob-sheet-handle" aria-hidden="true"></div>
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
			{:else}
				{#if leadGoal && mobileView !== 'inbox' && !goalsOpen}
					<!-- The goal's own rows first, in the desktop menu's order; the app's follow. -->
					{@render goalMenu()}
					{@render menuRule()}
					{@render menuRow('flag', 'All goals', openAllGoals)}
				{/if}
				{#if !isPreUpdate && (workspaceStore.goalsSupported || workspaceStore.goalsSupportedOn(workspaceStore.activeMachineSlug)) && (mobileView === 'inbox' || isDraft || goalsOpen)}
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						data-testid="mob-new-goal"
						onclick={() => {
							closeMenu();
							workspaceStore.openStartGoalDialog();
						}}
					>
						<Icons name="flag" size={16} />
						<span>New goal</span>
					</button>
				{/if}
				{#if !isPreUpdate && mobileView === 'inbox' && (workspaceStore.goalsSupported || workspaceStore.goals.length > 0)}
					{@render menuRow('flag', 'All goals', openAllGoals)}
				{/if}
				{#if !isPreUpdate && mobileView !== 'inbox'}
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						disabled={isUntouchedDraft}
						onclick={() => {
							closeMenu();
							if (workspaceStore.inspectorMode === 'diff') {
								workspaceStore.inspectorMode = null;
							}
							workspaceStore.startDraftThread();
							workspaceStore.mobileTab = 'chat';
						}}
					>
						<Icons name="plus" size={16} />
						<span>New thread</span>
					</button>
				{/if}
				<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={handleRefresh}>
					<Icons name="refresh" size={16} />
					<span>Refresh</span>
				</button>
				{#if thread && !leadGoal && !isDraft && mobileView !== 'inbox' && !goalsOpen}
					<div class="mob-sheet-div"></div>
					<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={openFind}>
						<Icons name="search" size={16} />
						<span>Find in thread</span>
					</button>
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						onclick={startRename}
					>
						<Icons name="edit" size={16} />
						<span>Rename</span>
					</button>
					{#if (thread.turn_count ?? 0) > 0}
						{@const regenerating = workspaceStore.isRegeneratingTitle(thread.machine, thread.id)}
						<button
							type="button"
							role="menuitem"
							class="mob-sheet-item ws-interactive"
							disabled={regenerating}
							onclick={() => void handleRegenerateTitle()}
						>
							<Icons name="refresh" size={16} />
							<span>{regenerating ? 'Regenerating title…' : 'Regenerate title'}</span>
						</button>
					{/if}
					{#if !isActiveSubagent}
						<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={togglePin}>
							<Icons name="pin" size={16} />
							<span>{thread.pinned ? 'Unpin' : 'Pin'}</span>
						</button>
					{/if}
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						onclick={toggleSubscribed}
					>
						<Icons name="bell" size={16} />
						<span>{thread.subscribed ? 'Unsubscribe' : 'Subscribe'}</span>
					</button>
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						onclick={handleMarkDone}
					>
						<Icons name="check" size={16} />
						<span>{thread.settled ? 'Reopen' : 'Mark done'}</span>
					</button>
					{#if threadGoal || canLeadGoal}
						<button
							type="button"
							role="menuitem"
							class="mob-sheet-item ws-interactive"
							onclick={openThreadGoal}
						>
							<Icons name="flag" size={16} />
							<span>{threadGoal ? 'Open goal' : 'Give it a goal'}</span>
						</button>
					{/if}
					<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={copyLink}>
						<Icons name="link" size={16} />
						<span>Copy link</span>
					</button>
					{#if activeCheckoutPath}
						<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={copyCheckoutPath}>
							<Icons name="copy" size={16} />
							<span>Copy checkout path</span>
						</button>
					{/if}
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item mob-sheet-item--danger ws-interactive"
						onclick={requestDeleteThread}
					>
						<Icons name="trash" size={16} />
						<span>Delete</span>
					</button>
				{/if}
				<div class="mob-sheet-div"></div>
				<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={cycleTheme}>
					<Icons
						name={theme.choice === 'light' ? 'sun' : theme.choice === 'dark' ? 'moon' : 'monitor'}
						size={16}
					/>
					<span>Theme: {themeLabel}</span>
				</button>
				{#if workspaceMode.isHosted && workspaceHost.kind !== 'desktop'}
					<a
						href={resolve('/download')}
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						onclick={closeMenu}
					>
						<Icons name="download" size={16} />
						<span>Desktop app</span>
					</a>
					<a
						href={resolve('/projects')}
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						onclick={closeMenu}
					>
						<Icons name="grid" size={16} />
						<span>Projects</span>
					</a>
				{:else}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- external hosted dashboard URL -->
					<a
						href={hostedDashboardUrl('/projects')}
						target="_blank"
						rel="noopener noreferrer"
						role="menuitem"
						class="mob-sheet-item ws-interactive"
						onclick={(e) => {
							e.preventDefault();
							closeMenu();
							void workspaceHost.openExternal(hostedDashboardUrl('/projects'));
						}}
					>
						<Icons name="external" size={16} />
						<span>Account &amp; Billing</span>
					</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
			{/if}
		</div>
	{/if}
{:else}
	<header
		class="top-header"
		class:is-narrow={collapseInactivePills}
		bind:clientWidth={headerWidth}
	>
		<div class="top-left">
			<button
				type="button"
				class="icon-btn ws-interactive"
				title={workspaceStore.railOpen
					? `Hide sidebar (${formatShortcut('⌘\\')})`
					: `Show sidebar (${formatShortcut('⌘\\')})`}
				aria-label={workspaceStore.railOpen ? 'Hide sidebar' : 'Show sidebar'}
				aria-pressed={workspaceStore.railOpen}
				onclick={() => {
					workspaceStore.railOpen = !workspaceStore.railOpen;
				}}
			>
				<Icons name="sidebar" size={15} />
			</button>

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

			{#if !isPreUpdate && (renaming || (!hideThreadTitle && headerTitle))}
				<span class="slash" aria-hidden="true">/</span>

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

				{#if leadGoal && !goalsOpen}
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
					<h1 class="thread-title" title={headerTitle}>
						{headerTitle}
					</h1>
				{/if}
			{/if}
		</div>

		<div class="top-right">
			<div class="inspector-seg" role="group" aria-label="Workspace panels">
				<button
					type="button"
					class="seg-item ws-interactive"
					class:is-active={workspaceStore.inspectorMode === 'preview'}
					class:is-compact={previewCompact}
					aria-pressed={workspaceStore.inspectorMode === 'preview'}
					aria-label={portsCount > 0 ? `Preview (${portsCount})` : 'Preview'}
					title={`App preview (${formatShortcut('⌘⇧B')})`}
					onclick={() => workspaceStore.toggleInspector('preview')}
				>
					<Icons name="globe" size={13} />
					{#if !previewCompact}
						<span>Preview</span>
					{/if}
					{#if portsCount > 0}
						<span class="seg-badge ws-tabular">{portsCount}</span>
					{/if}
				</button>

				<button
					type="button"
					class="seg-item ws-interactive"
					class:is-active={workspaceStore.inspectorMode === 'browser'}
					class:is-compact={browserCompact}
					aria-pressed={workspaceStore.inspectorMode === 'browser'}
					aria-label="Browser"
					title="Machine browser"
					onpointerenter={() => void preloadNoVNC().catch(() => {})}
					onpointerdown={() => void preloadNoVNC().catch(() => {})}
					onclick={toggleBrowserSurface}
				>
					<Icons name="compass" size={13} />
					{#if !browserCompact}
						<span>Browser</span>
					{/if}
				</button>

				<button
					type="button"
					class="seg-item ws-interactive"
					class:is-active={workspaceStore.inspectorMode === 'machine'}
					class:is-compact={machineCompact}
					aria-pressed={workspaceStore.inspectorMode === 'machine'}
					aria-label="Machine"
					title={`Machine controls and access (${formatShortcut('⌘⇧I')})`}
					onclick={() => workspaceStore.toggleInspector('machine')}
				>
					<Icons name="cpu" size={13} />
					{#if !machineCompact}
						<span>Machine</span>
					{/if}
					{#if hasBrokenConnector || isError}
						<span class="ws-dot-err" aria-hidden="true"></span>
					{/if}
				</button>
			</div>

			{#if thread && !isDraft && !goalsOpen}
				<div class="overflow-wrap" bind:this={menuEl}>
					<button
						bind:this={menuBtnEl}
						type="button"
						class="icon-btn ws-interactive"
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
							<button
								type="button"
								role="menuitem"
								class="menu-item ws-interactive"
								onclick={openFind}
							>
								<Icons name="search" size={13} />
								<span>Find in thread</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="menu-item ws-interactive"
								onclick={startRename}
							>
								<Icons name="edit" size={13} />
								<span>Rename</span>
							</button>
							{#if (thread.turn_count ?? 0) > 0}
								{@const regenerating = workspaceStore.isRegeneratingTitle(thread.machine, thread.id)}
								<button
									type="button"
									role="menuitem"
									class="menu-item ws-interactive"
									disabled={regenerating}
									onclick={() => void handleRegenerateTitle()}
								>
									<Icons name="refresh" size={13} />
									<span>{regenerating ? 'Regenerating title…' : 'Regenerate title'}</span>
								</button>
							{/if}
							{#if !isActiveSubagent}
								<button
									type="button"
									role="menuitem"
									class="menu-item ws-interactive"
									onclick={togglePin}
								>
									<Icons name="pin" size={13} />
									<span>{thread.pinned ? 'Unpin' : 'Pin'}</span>
								</button>
							{/if}
							<button
								type="button"
								role="menuitem"
								class="menu-item ws-interactive"
								onclick={toggleSubscribed}
							>
								<Icons name="bell" size={13} />
								<span>{thread.subscribed ? 'Unsubscribe' : 'Subscribe'}</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="menu-item ws-interactive"
								onclick={handleMarkDone}
							>
								<Icons name="check" size={13} />
								<span>{thread.settled ? 'Reopen' : 'Mark done'}</span>
							</button>
							{#if threadGoal || canLeadGoal}
								<button
									type="button"
									role="menuitem"
									class="menu-item ws-interactive"
									onclick={openThreadGoal}
								>
									<Icons name="flag" size={13} />
									<span>{threadGoal ? 'Open goal' : 'Give it a goal'}</span>
								</button>
							{/if}
							<button
								type="button"
								role="menuitem"
								class="menu-item ws-interactive"
								onclick={copyLink}
							>
								<Icons name="link" size={13} />
								<span>Copy link</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="menu-item menu-item--danger ws-interactive"
								onclick={requestDeleteThread}
							>
								<Icons name="trash" size={13} />
								<span>Delete</span>
							</button>
							{/if}
						</div>
					{/if}
				</div>
			{/if}
		</div>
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
	.top-header.is-narrow {
		gap: 6px;
		padding: 0 12px;
	}
	.top-header.is-narrow .top-left {
		gap: 4px;
	}
	.top-header.is-narrow .top-right {
		gap: 6px;
	}
	.top-header.is-narrow .machine-pill {
		padding: 0 6px;
		gap: 5px;
		max-width: 140px;
	}
	.top-header.is-narrow .seg-item {
		padding: 0 7px;
		gap: 4px;
	}
	.top-header.is-narrow .seg-item.is-compact {
		min-width: 28px;
		padding: 0 6px;
	}
	.top-header.is-narrow .seg-badge {
		min-width: 16px;
		padding: 0 4px;
	}
	.top-header.is-narrow .slash {
		margin: 0 -1px;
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
		gap: 6px;
		flex-shrink: 0;
	}

	.switcher-anchor {
		position: relative;
		flex: none;
	}

	.icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		box-sizing: border-box;
		padding: 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.icon-btn:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}
	.icon-btn:active {
		transform: scale(0.97);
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

	.inspector-seg {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		padding-left: 6px;
		border-left: 1px solid var(--ws-border-soft);
	}

	.seg-item {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		box-sizing: border-box;
		padding: 0 9px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.seg-item:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}
	.seg-item:active {
		transform: scale(0.97);
	}
	.seg-item.is-active {
		background: var(--ws-surface-muted);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.seg-item.is-compact {
		min-width: 28px;
		justify-content: center;
		padding: 0 7px;
	}

	.seg-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 18px;
		height: 18px;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-badge-count-bg, var(--ws-surface-muted));
		color: var(--hk-text-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	.overflow-wrap {
		position: relative;
	}

	.overflow-menu {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		min-width: 184px;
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

	.mob-inbox-brand {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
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

	.mob-beta-pill {
		display: inline-flex;
		align-items: center;
		padding: 2px 6px;
		border-radius: 9999px;
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: 10.5px;
		font-weight: 500;
		line-height: 1;
		letter-spacing: 0.01em;
	}

	.mob-header--detail {
		gap: 4px;
		padding: 0 10px 0 6px;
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
	.mob-detail-center--seg {
		align-items: center;
		padding-left: 0;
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

	.mob-machine-trigger {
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
		cursor: pointer;
		overflow: hidden;
		transition:
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-machine-trigger:active {
		transform: scale(0.97);
	}
	.mob-machine-trigger.is-frozen {
		color: var(--ws-ink-3);
	}
	.mob-machine-slug {
		flex: 0 1 auto;
		min-width: 0;
		font-size: 11.5px;
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mob-machine-chev {
		display: inline-flex;
		align-items: center;
		flex: none;
		color: var(--ws-ink-3);
	}

	.mob-right {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.mob-icon-btn {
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

	.mob-icon-btn::after {
		content: '';
		position: absolute;
		inset: -5px;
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
		right: 6px;
		width: 5px;
		height: 5px;
		border-radius: 999px;
		pointer-events: none;
	}
	.mob-icon-dot--ok {
		background: var(--ws-accent);
	}
	.mob-icon-dot--err {
		background: var(--hk-err-dot);
	}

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
		z-index: 75;
		display: flex;
		flex-direction: column;
		max-height: calc(100dvh - 48px);
		overflow-y: auto;
		padding: 6px 10px max(14px, env(safe-area-inset-bottom));
		border-top: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-lg) var(--ws-radius-lg) 0 0;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		overscroll-behavior: contain;
	}

	.mob-sheet-handle {
		width: 36px;
		height: 4px;
		margin: 4px auto 8px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-sheet-handle-bg, var(--hk-border-strong));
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
