<script lang="ts">
	import { onMount, untrack, type Snippet } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { resolve } from '$app/paths';
	import { billingStore } from '$lib/billing.svelte';
	import type { DesktopOs } from '$lib/desktopDownload';
	import { trialOffer } from '$lib/components/projects/startOptions';
	import OnboardingOverlay from '$lib/components/project/OnboardingOverlay.svelte';
	import { goalUiState } from '$lib/workspace/goalUiState.svelte';
	import { subscribeWorkspaceHost, workspaceHost } from '$lib/workspace/host';
	import { hostAuth } from '$lib/workspace/hostAuth.svelte';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { railChildThreads } from '$lib/workspace/relayUi';
	import {
		loadSidebarOrgState,
		makeThreadKey,
		syncActiveThreadVisited,
		syncThreadStatusMemory,
		syncVisitedSubagentsForParent,
		threadKeyOf
	} from '$lib/workspace/sidebarOrg';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import DesktopNudge from './DesktopNudge.svelte';
	import SurfaceRail from './SurfaceRail.svelte';
	import LeftRail from './LeftRail.svelte';
	import TopHeader from './TopHeader.svelte';
	import DesktopUpdatesDialog from './DesktopUpdatesDialog.svelte';
	import DiagramLightbox from './DiagramLightbox.svelte';
	import MarkdownImageLightbox from './MarkdownImageLightbox.svelte';
	import MobileNav from './MobileNav.svelte';
	import MobileInboxView from './MobileInboxView.svelte';
	import ChangeSizeDialog from './ChangeSizeDialog.svelte';
	import NewMachineModal from './NewMachineModal.svelte';
	import StartGoalDialog from './StartGoalDialog.svelte';
	import GoalDialogs from './GoalDialogs.svelte';
	import ProjectSwitcher from './ProjectSwitcher.svelte';
	import AgentCanvas from '../canvas/AgentCanvas.svelte';
	import WorkspaceSettings from '../settings/WorkspaceSettings.svelte';
	import GoalsPage from '../goal/GoalsPage.svelte';
	import GoalBeside from '../goal/GoalBeside.svelte';
	import FileInspector from '../inspector/FileInspector.svelte';
	import RightInspector from '../inspector/RightInspector.svelte';
	import CommandPalette from '../palette/CommandPalette.svelte';
	import AgentLoginDialog from '../logins/AgentLoginDialog.svelte';
	import TerminalPanel from '../terminal/TerminalPanel.svelte';
	import ShortcutsDialog from './ShortcutsDialog.svelte';
	import ContextMenu from './ContextMenu.svelte';
	import { terminalPanel } from '$lib/workspace/terminalPanel.svelte';
	import { getDesk, putAttention, putDesk } from '$lib/workspace/api';
	import { deskSession } from '$lib/workspace/deskSession.svelte';
	import { DESK_TAB_DRAG_TYPE, deskTabs } from '$lib/workspace/deskTabs.svelte';
	import Icons from './Icons.svelte';

	let {
		children,
		desktopNudgePreviewOpen,
		desktopNudgeOs,
		onDesktopNudgeDismiss
	}: {
		children?: Snippet;
		desktopNudgePreviewOpen?: boolean;
		desktopNudgeOs?: DesktopOs;
		onDesktopNudgeDismiss?: () => void;
	} = $props();

	let hostTick = $state(0);
	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostTick += 1;
		});
	});
	let hostKind = $derived.by(() => {
		void hostTick;
		return workspaceHost.kind;
	});

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const tabletQuery = new MediaQuery('max-width: 1023.98px');
	let isMobile = $derived(mobileQuery.current);
	let isDrawerRail = $derived(!mobileQuery.current && tabletQuery.current);

	// Auto-collapse the sidebar when crossing below 1024px so an overlay drawer
	// never buries the header, chat canvas, or expanded inspector on compact desktop.
	let prevIsDrawerRail: boolean | null = null;
	$effect(() => {
		const drawer = isDrawerRail;
		if (prevIsDrawerRail === null) {
			prevIsDrawerRail = drawer;
			if (drawer && workspaceStore.railOpen) {
				workspaceStore.railOpen = false;
			}
			return;
		}
		if (!prevIsDrawerRail && drawer && workspaceStore.railOpen) {
			workspaceStore.railOpen = false;
		}
		prevIsDrawerRail = drawer;
	});

	// Keep desktop inspectorMode and narrow (<768px) mobileTab synchronized in both
	// directions across the 768px breakpoint so open inspectors stay open and
	// dismissed inspectors never resurrect after resizing.
	let prevIsMobile: boolean | null = null;
	$effect(() => {
		const mob = isMobile;
		if (prevIsMobile === null) {
			prevIsMobile = mob;
			return;
		}
		if (!prevIsMobile && mob) {
			const mode = workspaceStore.inspectorMode;
			if (mode === 'machine' || mode === 'commit') {
				workspaceStore.mobileTab = 'project';
			} else if (mode === 'preview' || mode === 'browser') {
				workspaceStore.mobileTab = 'preview';
			} else if (mode === 'file' && workspaceStore.activeFileTabId) {
				workspaceStore.selectFileTab(workspaceStore.activeFileTabId);
			} else if (
				workspaceStore.mobileTab === 'project' ||
				workspaceStore.mobileTab === 'preview'
			) {
				workspaceStore.mobileTab = 'chat';
			}
		} else if (prevIsMobile && !mob) {
			if (workspaceStore.mobileTab === 'project') {
				if (workspaceStore.inspectorMode !== 'machine' && workspaceStore.inspectorMode !== 'commit') {
					workspaceStore.openInspector('machine');
				}
			} else if (workspaceStore.mobileTab === 'preview') {
				if (
					workspaceStore.inspectorMode !== 'preview' &&
					workspaceStore.inspectorMode !== 'browser'
				) {
					workspaceStore.openInspector('preview');
				}
			} else if (!workspaceStore.mobileFileOpen && workspaceStore.inspectorMode !== null) {
				workspaceStore.inspectorMode = null;
			}
		}
		prevIsMobile = mob;
	});

	let workspaceAreaEl = $state<HTMLDivElement | null>(null);
	let workspaceAreaWidth = $state(0);
	let draggingRail = $state(false);
	let draggingInspector = $state(false);

	let isInspectorFull = $derived(
		!isMobile && workspaceStore.inspectorMode !== null && workspaceStore.inspectorFullWidth
	);
	let isMachineInspector = $derived(workspaceStore.inspectorMode === 'machine');
	// The goal column stands beside a thread when the width allows it, whatever the dock shows:
	// opening Machine on a wide window no longer drops the goal (DECISIONS I-2759).
	let hasBesideRoom = $derived.by(() => {
		if (isMobile || workspaceStore.goalListOpen || workspaceStore.settingsOpen || isInspectorFull) {
			return false;
		}
		let area = workspaceAreaWidth;
		if (area <= 0) {
			if (typeof window === 'undefined') return true;
			const railW = workspaceStore.railOpen && !isDrawerRail ? workspaceStore.railWidthPx : 0;
			area = window.innerWidth - railW - 44;
		}
		const mode = workspaceStore.inspectorMode;
		if (mode === null) return area >= 960;
		const dock =
			mode === 'machine'
				? workspaceStore.machineInspectorWidthPx
				: Math.max(340, (area * workspaceStore.inspectorWidthPct) / 100);
		return area - dock - 264 >= 480;
	});
	let showGoalBeside = $derived(hasBesideRoom && !goalUiState.besideCollapsed);

	// Repose Desktop before sign-in: the window is the sign-in screen, with no
	// control that needs an account or a machine.
	let signedOut = $derived(hostAuth.needsSignIn);
	// No machine to preview, browse or open a terminal on: the surface rail has nothing to open.
	let noMachines = $derived(
		signedOut || (workspaceStore.initialized && workspaceStore.machines.length === 0)
	);

	// The CLI walkthrough opens only from the start screen's "Show walkthrough"
	// (StartMachineView). It never opens by itself: the start screen leads with
	// New machine, and a dialog of commands over it was the first thing a new
	// person met (owner, 2026-12-31).
	let workspaceGuideOpen = $state(false);

	$effect(() => {
		if (signedOut || workspaceStore.machines.length > 0) workspaceGuideOpen = false;
	});

	const guideGithubTrialHref = $derived.by(() => {
		if (!workspaceMode.isHosted) return undefined;
		const ct = billingStore.info?.cloud_trial ?? billingStore.me?.billing?.cloud_trial;
		if (trialOffer(ct) !== 'github') return undefined;
		return `${resolve('/connectors/connect/[kind]', { kind: 'github' })}?return=/workspace`;
	});

	function closeWorkspaceGuide(): void {
		workspaceGuideOpen = false;
	}

	function openWorkspaceGuide(): void {
		workspaceGuideOpen = true;
	}

	// Billing says what the start screen and the New machine dialog offer (a free
	// trial, a plan). The hosted app has an account at once; Repose Desktop has
	// one from sign-in on, so this reads again when that changes.
	let hasAccount = $derived(workspaceMode.isHosted || hostAuth.hasAccount);
	$effect(() => {
		if (hasAccount) void billingStore.refresh({ maxAge: 30_000 }).catch(() => {});
	});

	// Desk tabs: each tab's surroundings, and what the daemon may tell an agent about them.
	onMount(() =>
		deskSession.bind({ terminal: terminalPanel, api: { putAttention, getDesk, putDesk } })
	);

	// A tab dragged off the strip lands on the dock's side to stand beside the centre.
	let besideOver = $state(false);
	let besideTarget = $derived.by(() => {
		const drag = deskTabs.dragging;
		if (!drag || isMobile) return null;
		const shown =
			drag.machine === workspaceStore.activeMachineSlug &&
			drag.threadId === workspaceStore.activeThreadId &&
			!workspaceStore.draftNewThread;
		return shown ? null : drag;
	});
	$effect(() => {
		if (!besideTarget) besideOver = false;
	});

	function dropBeside(e: DragEvent): void {
		const target = besideTarget;
		if (!target || !e.dataTransfer?.types.includes(DESK_TAB_DRAG_TYPE)) return;
		e.preventDefault();
		deskTabs.dragging = null;
		deskSession.openInSplit(target);
	}

	const trialBanner = $derived.by(() => {
		if (!workspaceMode.isHosted) return null;
		if (billingStore.info?.subscription || billingStore.me?.billing?.plan) return null;
		const pass = billingStore.info?.pass ?? billingStore.me?.billing?.pass;
		if (!pass || pass.kind !== 'cloud_trial') return null;
		const endMs = new Date(pass.ends_at).getTime();
		const day = new Date(pass.ends_at).toLocaleDateString('en-GB', {
			day: 'numeric',
			month: 'long',
			timeZone: 'UTC'
		});
		const remMs = endMs - Date.now();
		if (!pass.active || remMs <= 0) {
			return {
				tone: 'ended' as const,
				text: `Your Solo free trial ended on ${day}. Snapshots stay 30 days.`,
				action: 'Choose a plan'
			};
		}
		if (remMs <= 48 * 3_600_000) {
			const hours = Math.max(1, Math.floor(remMs / 3_600_000));
			return {
				tone: 'warn' as const,
				text: `Solo free trial ends on ${day} (${hours}h left). Choose Solo to keep running.`,
				action: 'Billing'
			};
		}
		return null;
	});

	let mobileView = $derived<'inbox' | 'chat' | 'preview' | 'project'>(
		workspaceStore.mobileTab === 'inbox'
			? 'inbox'
			: workspaceStore.mobileTab === 'preview'
				? 'preview'
				: workspaceStore.mobileTab === 'project'
					? 'project'
					: 'chat'
	);

	// One pane fills the workspace area at a time: the one filled last wins, the other restores.
	let wasTerminalMax = false;
	$effect(() => {
		const max = terminalPanel.open && terminalPanel.maximized;
		const full = workspaceStore.inspectorFullWidth;
		if (max && full) {
			if (wasTerminalMax) terminalPanel.maximized = false;
			else workspaceStore.inspectorFullWidth = false;
		}
		wasTerminalMax = terminalPanel.open && terminalPanel.maximized;
	});
	let terminalFills = $derived(!isMobile && terminalPanel.open && terminalPanel.maximized);

	let goalBesideVisible = $derived.by(() => {
		if (!showGoalBeside || workspaceStore.draftNewThread) return false;
		const thread = workspaceStore.activeThread;
		if (!thread) return false;
		const goal = workspaceStore.goalFor(thread.id);
		return Boolean(goal && goal.machine === thread.machine && goal.lead_thread_id !== thread.id);
	});

	let desktopNudgeVisible = $state(false);
	let desktopNudgePaused = $derived(
		workspaceGuideOpen ||
			workspaceStore.inspectorMode !== null ||
			terminalPanel.open ||
			goalBesideVisible ||
			workspaceStore.paletteOpen ||
			workspaceStore.newMachineModalOpen ||
			workspaceStore.projectSwitcherOpen ||
			workspaceStore.findInThreadOpen ||
			workspaceStore.startGoalDialog !== null ||
			workspaceStore.goalAction !== null ||
			(isDrawerRail && workspaceStore.railOpen) ||
			(isMobile && (workspaceStore.mobileFileOpen || mobileView !== 'chat'))
	);

	// Keep working-since, unread-completion, and visited tracking running even when
	// LeftRail and MobileInboxView are unmounted (hidden sidebar, closed drawer, or mobile chat).
	let prevBgActiveKey: string | undefined = undefined;
	let prevBgSideKey: string | undefined = undefined;
	$effect(() => {
		const listViewMounted =
			(!isMobile && workspaceStore.railOpen) ||
			(isMobile && !workspaceStore.mobileFileOpen && mobileView === 'inbox');
		const activeKey =
			workspaceStore.draftNewThread || !workspaceStore.activeThreadId || !workspaceStore.activeMachineSlug
				? undefined
				: makeThreadKey(workspaceStore.activeMachineSlug, workspaceStore.activeThreadId);
		const sideKey =
			workspaceStore.inspectorMode === 'thread' && workspaceStore.sideThread
				? makeThreadKey(workspaceStore.sideThread.machine, workspaceStore.sideThread.threadId)
				: undefined;
		if (listViewMounted) {
			prevBgActiveKey = activeKey;
			prevBgSideKey = sideKey;
			return;
		}
		const threads = workspaceStore.threads;
		const activeKeyChanged = activeKey !== prevBgActiveKey;
		prevBgActiveKey = activeKey;
		const sideKeyChanged = sideKey !== prevBgSideKey;
		prevBgSideKey = sideKey;
		const nowMs = Date.now();
		const current = untrack(() => workspaceStore.readSidebarOrg(loadSidebarOrgState()));
		let next = syncThreadStatusMemory(current, threads, nowMs, activeKey, (t) =>
			workspaceStore.isThreadCachedResting(t)
		);
		const childrenByParent = railChildThreads(threads, makeThreadKey, activeKey, sideKey);
		const activeSummary = activeKey
			? threads.find((t) => threadKeyOf(t) === activeKey)
			: undefined;
		next = syncActiveThreadVisited(next, activeKey, activeSummary?.updated_at, activeKeyChanged, nowMs);
		if (activeKey) {
			next = syncVisitedSubagentsForParent(next, activeKey, childrenByParent[activeKey], nowMs, (t) =>
				workspaceStore.isThreadCachedResting(t)
			);
		}
		const sideSummary = sideKey ? threads.find((t) => threadKeyOf(t) === sideKey) : undefined;
		if (sideKey) {
			next = syncActiveThreadVisited(next, sideKey, sideSummary?.updated_at, sideKeyChanged, nowMs);
			next = syncVisitedSubagentsForParent(next, sideKey, childrenByParent[sideKey], nowMs, (t) =>
				workspaceStore.isThreadCachedResting(t)
			);
		}
		if (next !== current) {
			const unseenChanged = next.completedUnseenAt !== current.completedUnseenAt;
			const visitedChanged = next.visitedAt !== current.visitedAt;
			const activeStreaming =
				Boolean(activeSummary) &&
				!activeKeyChanged &&
				!sideKeyChanged &&
				activeSummary!.status === 'working' &&
				!workspaceStore.isThreadCachedResting(activeSummary!);
			const shouldSync = unseenChanged || (visitedChanged && !activeStreaming);
			workspaceStore.commitSidebarOrg(next, shouldSync ? 'passive' : 'local_only');
		}
	});

	let inspectorWidthStyle = $derived.by(() => {
		if (isInspectorFull) return undefined;
		if (isMachineInspector) return `${workspaceStore.machineInspectorWidthPx}px`;
		const pct = workspaceStore.inspectorWidthPct;
		if (workspaceStore.inspectorMode === 'thread') {
			// Balanced VS Code-style center split: equal 50/50 by default while remaining resizable.
			const threadPct = pct < 42 ? 50 : pct;
			return `min(${threadPct}%, calc(100% - 440px))`;
		}
		// Size relative to .ws-workspace-area (%) rather than viewport (vw) so GoalPanel keeps >= 480px on 1280/1440px screens (UX-10).
		if (workspaceStore.inspectorMode === 'commit' && pct <= 40) {
			return `min(${pct}%, 620px, calc(100% - 480px))`;
		}
		return `min(${pct}%, calc(100% - 480px))`;
	});

	function startRailResize(e: PointerEvent): void {
		e.preventDefault();
		draggingRail = true;
		const startX = e.clientX;
		const startW = workspaceStore.railWidthPx;

		const onMove = (ev: PointerEvent) => {
			workspaceStore.railWidthPx = startW + (ev.clientX - startX);
		};
		const onUp = () => {
			draggingRail = false;
			window.removeEventListener('pointermove', onMove);
			window.removeEventListener('pointerup', onUp);
		};
		window.addEventListener('pointermove', onMove);
		window.addEventListener('pointerup', onUp);
	}

	function startInspectorResize(e: PointerEvent): void {
		if (!workspaceAreaEl) return;
		e.preventDefault();
		draggingInspector = true;
		const rect = workspaceAreaEl.getBoundingClientRect();
		const machineMode = workspaceStore.inspectorMode === 'machine';

		const onMove = (ev: PointerEvent) => {
			if (rect.width <= 0) return;
			const fromRight = rect.right - ev.clientX;
			if (machineMode) {
				workspaceStore.machineInspectorWidthPx = fromRight;
			} else {
				const pct = (fromRight / rect.width) * 100;
				workspaceStore.inspectorWidthPct = Math.min(60, Math.max(28, pct));
			}
		};
		const onUp = () => {
			draggingInspector = false;
			window.removeEventListener('pointermove', onMove);
			window.removeEventListener('pointerup', onUp);
		};
		window.addEventListener('pointermove', onMove);
		window.addEventListener('pointerup', onUp);
	}
</script>

<!-- The centre: Workspace settings, the list of all goals, or the open thread, under its goal's strip when it works for one. -->
{#snippet centre()}
	{#if workspaceStore.settingsOpen}
		<section class="ws-canvas-slot" aria-label="Settings">
			<WorkspaceSettings />
		</section>
	{:else if workspaceStore.goalListOpen}
		<section class="ws-canvas-slot" aria-label="Goals">
			<GoalsPage />
		</section>
	{:else}
		<div class="ws-centre">
			<div class="ws-centre-main">
				<section class="ws-canvas-slot" aria-label="Agent conversation">
					<AgentCanvas onOpenSetupGuide={openWorkspaceGuide} />
				</section>
			</div>
		</div>
	{/if}
{/snippet}

<div class="ws-shell" class:is-dragging={draggingRail || draggingInspector}>
	{#if !isMobile && workspaceStore.railOpen && !isDrawerRail}
		<div class="ws-rail-slot" style:width="{workspaceStore.railWidthPx}px">
			<LeftRail />
		</div>
		<div
			class="ws-resize-x"
			role="separator"
			aria-orientation="vertical"
			aria-label="Resize sidebar"
			data-dragging={draggingRail}
			onpointerdown={startRailResize}
		></div>
	{/if}

	{#if isDrawerRail && workspaceStore.railOpen}
		<button
			type="button"
			class="ws-scrim"
			aria-label="Close sidebar"
			onclick={() => {
				workspaceStore.railOpen = false;
			}}
		></button>
		<div class="ws-rail-drawer">
			<LeftRail
				onSelect={() => {
					workspaceStore.railOpen = false;
				}}
				onClose={() => {
					workspaceStore.railOpen = false;
				}}
			/>
		</div>
	{/if}

	<div class="ws-stage">
	<div
		class="ws-workspace-area"
		class:is-hidden={terminalFills}
		bind:this={workspaceAreaEl}
		bind:clientWidth={workspaceAreaWidth}
	>
		<div
			class="ws-main-col"
			class:is-hidden={isInspectorFull}
			aria-hidden={isInspectorFull || undefined}
		>
			{#if !(isMobile && workspaceStore.mobileFileOpen)}
				<TopHeader compact={isMobile} />
				{#if trialBanner}
					<div
						class="ws-trial-strip"
						class:is-ended={trialBanner.tone === 'ended'}
						role="status"
						data-testid="ws-trial-banner"
					>
						<span class="ws-trial-strip-text">{trialBanner.text}</span>
						<a href={resolve('/billing')} class="ws-trial-strip-link">{trialBanner.action}</a>
					</div>
				{/if}
			{/if}

			<div
				class="ws-main-body"
				class:has-desktop-nudge={desktopNudgeVisible}
				class:is-draft-nudge={workspaceStore.draftNewThread}
				data-testid="ws-main-body"
			>
				<DesktopNudge
					bind:visible={desktopNudgeVisible}
					previewOpen={desktopNudgePreviewOpen}
					isHosted={workspaceMode.isHosted}
					initialized={workspaceStore.initialized}
					machineCount={workspaceStore.machines.length}
					desktopOs={desktopNudgeOs}
					paused={desktopNudgePaused}
					machineSlug={workspaceStore.activeMachineSlug}
					onDismiss={onDesktopNudgeDismiss}
				/>

				{#if isMobile}
					<div class="ws-mob-body">
						{#if workspaceStore.mobileFileOpen}
							<div class="ws-mob-pane">
								<FileInspector
									isMobile={true}
									onClose={() => workspaceStore.closeFileViewer()}
								/>
							</div>
						{:else if signedOut || mobileView === 'chat'}
							{@render centre()}
						{:else if mobileView === 'inbox'}
							<MobileInboxView />
						{:else if mobileView === 'preview'}
							<div class="ws-mob-pane">
								<div class="ws-slot-fill">
									<RightInspector showClose={false} />
								</div>
							</div>
						{:else if mobileView === 'project'}
							<div class="ws-mob-pane">
								<div class="ws-slot-fill">
									<RightInspector showClose={false} />
								</div>
							</div>
						{/if}
					</div>

					{#if !signedOut && !workspaceStore.mobileFileOpen && mobileView === 'inbox' && workspaceMode.isHosted && hostKind !== 'desktop'}
						<MobileNav />
					{/if}
				{:else}
					{@render centre()}
				{/if}
			</div>
		</div>

		{#if showGoalBeside}
			<GoalBeside />
		{/if}

		{#if !isMobile && workspaceStore.inspectorMode !== null}
			{#if !isInspectorFull}
				<div
					class="ws-resize-x ws-resize-x--inspector"
					role="separator"
					aria-orientation="vertical"
					aria-label="Resize inspector"
					data-dragging={draggingInspector}
					onpointerdown={startInspectorResize}
				></div>
			{/if}
			<aside
				class="ws-inspector-slot"
				class:is-full={isInspectorFull}
				class:is-machine={isMachineInspector}
				style:width={inspectorWidthStyle}
				aria-label="Inspector"
			>
				<div class="ws-slot-fill">
					<RightInspector showClose={true} />
				</div>
			</aside>
		{/if}

		{#if besideTarget}
			<div
				class="ws-beside-drop"
				class:is-over={besideOver}
				role="region"
				aria-label="Open in split"
				data-testid="desk-beside-drop"
				ondragenter={() => (besideOver = true)}
				ondragleave={() => (besideOver = false)}
				ondragover={(e) => {
					if (e.dataTransfer?.types.includes(DESK_TAB_DRAG_TYPE)) {
						e.preventDefault();
						e.dataTransfer.dropEffect = 'move';
						besideOver = true;
					}
				}}
				ondrop={dropBeside}
			>
				<Icons name="thread-side" size={20} />
			</div>
		{/if}
	</div>

	<!-- The terminal sits under the thread and the dock, the full width of both. -->
	<TerminalPanel mobile={isMobile} />
	</div>

	{#if !isMobile && !noMachines}
		<SurfaceRail />
	{/if}

	{#if isMobile}
		<ProjectSwitcher
			open={workspaceStore.projectSwitcherOpen}
			mode="sheet"
			preserveDraft={workspaceStore.draftNewThread}
			onClose={() => {
				workspaceStore.projectSwitcherOpen = false;
			}}
		/>
	{/if}

	<CommandPalette />
	<NewMachineModal />
	<ChangeSizeDialog />
	<StartGoalDialog />
	<GoalDialogs />
	<AgentLoginDialog />
	<DesktopUpdatesDialog />
	<ShortcutsDialog />
	<DiagramLightbox />
	<MarkdownImageLightbox />
	<ContextMenu />
	<OnboardingOverlay
		bind:open={workspaceGuideOpen}
		mode="workspace-first"
		primaryLabel="Done"
		secondaryLabel={guideGithubTrialHref ? 'Connect GitHub for a free trial' : undefined}
		secondaryHref={guideGithubTrialHref}
		signedInCli={hostKind === 'desktop'}
		onquickstart={() => (workspaceStore.newMachineModalOpen = true)}
		onclose={closeWorkspaceGuide}
	/>

	{#if children}
		<div class="ws-route-sync" hidden>
			{@render children()}
		</div>
	{/if}
</div>

<style>
	.ws-shell {
		position: relative;
		display: flex;
		width: 100%;
		height: 100%;
		overflow: hidden;
		overscroll-behavior: none;
		background: var(--ws-rail-bg);
	}

	.ws-shell.is-dragging {
		cursor: col-resize;
		user-select: none;
	}

	.ws-rail-slot {
		flex: none;
		height: 100%;
		min-width: 232px;
		max-width: 320px;
		overflow: hidden;
	}

	.ws-scrim {
		position: fixed;
		inset: 0;
		z-index: 40;
		border: 0;
		background: var(--ws-modal-scrim);
		cursor: default;
	}

	.ws-rail-drawer {
		position: fixed;
		top: 0;
		bottom: 0;
		left: 0;
		width: 280px;
		max-width: 86vw;
		z-index: 50;
		overscroll-behavior: contain;
		border-right: 1px solid var(--ws-border-soft);
		box-shadow: var(--ws-pop-shadow);
	}

	/* The stage: the pane row (thread, goal column, dock) over the terminal drawer. */
	.ws-stage {
		display: flex;
		flex-direction: column;
		flex: 1;
		min-width: 0;
		height: 100%;
		overflow: hidden;
	}

	.ws-workspace-area {
		position: relative;
		display: flex;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		overflow: hidden;
	}

	.ws-workspace-area.is-hidden {
		display: none;
	}

	/* Where a dragged tab lands to stand beside the centre: the dock's place, under the header. */
	.ws-beside-drop {
		position: absolute;
		top: calc(var(--ws-header-h, 48px) + 8px);
		right: 8px;
		bottom: 8px;
		z-index: 45;
		display: flex;
		align-items: center;
		justify-content: center;
		width: min(40%, 520px);
		border: 1px dashed var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-3);
		opacity: 0.92;
	}
	.ws-beside-drop.is-over {
		border-style: solid;
		background: var(--ws-selected-row-bg);
		color: var(--ws-ink);
		opacity: 1;
	}

	.ws-main-col {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-width: 0;
		height: 100%;
		overflow: hidden;
	}

	.ws-main-col.is-hidden {
		display: none;
	}

	.ws-main-body {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	@media (min-width: 1180px) {
		.ws-main-body.has-desktop-nudge:not(.is-draft-nudge) :global(.timeline-inner) {
			max-width: min(var(--ws-prose-max, 720px), calc(100cqi - 344px));
			margin-left: max(14px, min(calc((100cqi - 720px) / 2), calc(100cqi - 720px - 330px)));
			margin-right: auto;
		}
		.ws-main-body.has-desktop-nudge:not(.is-draft-nudge) :global(.dock-inner) {
			max-width: min(var(--ws-prose-max, 720px), calc(100cqi - 344px));
			margin-left: max(-10px, min(calc((100cqi - 768px) / 2), calc(100cqi - 720px - 354px)));
			margin-right: auto;
		}
		.ws-main-body.has-desktop-nudge:not(.is-draft-nudge) :global(.dock-inner > .composer-wrap) {
			max-width: min(calc(var(--ws-prose-max, 720px) - 20px), calc(100% - 20px));
		}
	}

	@media (min-width: 1180px) and (max-height: 779.98px) {
		.ws-main-body.has-desktop-nudge.is-draft-nudge :global(.start-center),
		.ws-main-body.has-desktop-nudge :global(.start-center) {
			max-width: min(660px, calc(100cqi - 352px));
			margin-left: max(4px, min(calc((100cqi - 700px) / 2), calc(100cqi - 660px - 348px)));
			margin-right: auto;
		}
	}

	@media (max-width: 1179.98px) {
		.ws-main-body.has-desktop-nudge :global(.timeline-top-fade) {
			height: 12px;
		}
		.ws-main-body.has-desktop-nudge
			:global(.timeline-inner:not(.has-rest-banner):not(.has-find)) {
			padding-top: 12px;
			padding-bottom: 12px;
			gap: 14px;
		}
	}

	.ws-trial-strip {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 7px 14px;
		font-size: 12.5px;
		line-height: 1.35;
		color: var(--ws-status-approval);
		background: var(--ws-status-approval-wash);
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.ws-trial-strip.is-ended {
		color: var(--hk-err);
		background: var(--ws-elevated-bg);
	}

	.ws-trial-strip-text {
		min-width: 0;
	}

	.ws-trial-strip-link {
		flex: none;
		font-weight: 500;
		color: inherit;
		text-decoration: underline;
		text-underline-offset: 2px;
	}

	/* The centre measures itself: what stands beside a thread depends on its width, not the window's. */
	.ws-centre {
		display: flex;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		container-type: inline-size;
		container-name: centre;
	}
	.ws-centre-main {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
	}
	.ws-canvas-slot {
		display: flex;
		flex-direction: column;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		background: var(--ws-canvas-bg);
		overflow: hidden;
	}

	/* Overlap resize handle cleanly onto RightInspector's 1px left hairline */
	.ws-resize-x--inspector {
		width: 0;
		background: transparent;
		z-index: 30;
	}
	@media (hover: hover) and (pointer: fine) {
		.ws-resize-x--inspector:hover {
			background: transparent;
		}
	}
	.ws-resize-x--inspector[data-dragging='true'] {
		background: transparent;
	}

	.ws-inspector-slot {
		display: flex;
		flex-direction: column;
		flex: none;
		min-width: 340px;
		max-width: calc(100% - 420px);
		height: 100%;
		background: var(--ws-canvas-bg);
		overflow: hidden;
	}

	.ws-inspector-slot.is-machine {
		min-width: 340px;
		max-width: 460px;
	}

	.ws-inspector-slot.is-full {
		flex: 1 1 100%;
		width: 100%;
		min-width: 0;
		max-width: none;
	}

	/* ---------- Mobile Layout ---------- */

	.ws-mob-body {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	.ws-mob-pane {
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		min-width: 0;
		overflow: hidden;
	}

	.ws-slot-fill {
		flex: 1;
		min-height: 0;
		min-width: 0;
		display: flex;
		flex-direction: column;
		overflow: hidden;
	}
</style>
