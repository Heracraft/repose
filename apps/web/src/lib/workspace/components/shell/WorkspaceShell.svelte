<script lang="ts">
	import { onMount, type Snippet } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { resolve } from '$app/paths';
	import { billingStore } from '$lib/billing.svelte';
	import { trialOffer } from '$lib/components/projects/startOptions';
	import OnboardingOverlay from '$lib/components/project/OnboardingOverlay.svelte';
	import {
		browserStorage,
		dismissed,
		readSeen,
		workspaceAutoOpen,
		writeSeen
	} from '$lib/components/project/onboarding';
	import { goalUiState } from '$lib/workspace/goalUiState.svelte';
	import { workspaceHost } from '$lib/workspace/host';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import LeftRail from './LeftRail.svelte';
	import TopHeader from './TopHeader.svelte';
	import DesktopUpdatesDialog from './DesktopUpdatesDialog.svelte';
	import DiagramLightbox from './DiagramLightbox.svelte';
	import MarkdownImageLightbox from './MarkdownImageLightbox.svelte';
	import MobileNav from './MobileNav.svelte';
	import MobileInboxView from './MobileInboxView.svelte';
	import NewMachineModal from './NewMachineModal.svelte';
	import StartGoalDialog from './StartGoalDialog.svelte';
	import GoalDialogs from './GoalDialogs.svelte';
	import ProjectSwitcher from './ProjectSwitcher.svelte';
	import AgentCanvas from '../canvas/AgentCanvas.svelte';
	import GoalsPage from '../goal/GoalsPage.svelte';
	import GoalBeside from '../goal/GoalBeside.svelte';
	import FileInspector from '../inspector/FileInspector.svelte';
	import RightInspector from '../inspector/RightInspector.svelte';
	import CommandPalette from '../palette/CommandPalette.svelte';
	import AgentLoginDialog from '../logins/AgentLoginDialog.svelte';

	let { children }: { children?: Snippet } = $props();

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
	let hasBesideRoom = $derived.by(() => {
		if (isMobile || workspaceStore.goalListOpen || workspaceStore.inspectorMode !== null) {
			return false;
		}
		if (workspaceAreaWidth > 0) {
			return workspaceAreaWidth >= 960;
		}
		if (typeof window !== 'undefined') {
			const railW = workspaceStore.railOpen && !isDrawerRail ? workspaceStore.railWidthPx : 0;
			return window.innerWidth - railW >= 960;
		}
		return true;
	});
	let showGoalBeside = $derived(hasBesideRoom && !goalUiState.besideCollapsed);

	let workspaceGuideOpen = $state(false);
	let workspaceGuideChecked = false;

	$effect(() => {
		if (!workspaceMode.isHosted || !workspaceStore.initialized) return;
		if (workspaceStore.machines.length > 0) {
			workspaceGuideOpen = false;
			workspaceGuideChecked = true;
			return;
		}
		if (workspaceGuideChecked) return;
		workspaceGuideChecked = true;
		if (workspaceAutoOpen(workspaceStore.machines.length, readSeen(browserStorage()))) {
			workspaceGuideOpen = true;
		}
	});

	const guideGithubTrialHref = $derived.by(() => {
		if (!workspaceMode.isHosted) return undefined;
		const ct = billingStore.info?.cloud_trial ?? billingStore.me?.billing?.cloud_trial;
		if (trialOffer(ct) !== 'github') return undefined;
		return `${resolve('/connectors/connect/[kind]', { kind: 'github' })}?return=/workspace`;
	});

	function closeWorkspaceGuide(): void {
		workspaceGuideOpen = false;
		const storage = browserStorage();
		writeSeen(storage, dismissed(readSeen(storage), 'workspace-first'));
	}

	function openWorkspaceGuide(): void {
		workspaceGuideOpen = true;
	}

	onMount(() => {
		if (workspaceMode.isHosted) {
			void billingStore.refresh({ maxAge: 30_000 }).catch(() => {});
		}
	});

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

<!-- The centre: the list of all goals, or the open thread, under its goal's strip when it works for one. -->
{#snippet centre()}
	{#if workspaceStore.goalListOpen}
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

	<div
		class="ws-workspace-area"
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

			{#if isMobile}
				<div class="ws-mob-body">
					{#if workspaceStore.mobileFileOpen}
						<div class="ws-mob-pane">
							<FileInspector
								isMobile={true}
								onClose={() => workspaceStore.closeFileViewer()}
							/>
						</div>
					{:else if mobileView === 'inbox'}
						<MobileInboxView />
					{:else if mobileView === 'chat'}
						{@render centre()}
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

				{#if !workspaceStore.mobileFileOpen && mobileView === 'inbox' && workspaceMode.isHosted && workspaceHost.kind !== 'desktop'}
					<MobileNav />
				{/if}
			{:else}
				{@render centre()}
			{/if}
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
	</div>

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
	<StartGoalDialog />
	<GoalDialogs />
	<AgentLoginDialog />
	<DesktopUpdatesDialog />
	<DiagramLightbox />
	<MarkdownImageLightbox />
	<OnboardingOverlay
		bind:open={workspaceGuideOpen}
		mode="workspace-first"
		primaryLabel="Done"
		secondaryLabel={guideGithubTrialHref ? 'Connect GitHub for a free trial' : undefined}
		secondaryHref={guideGithubTrialHref}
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

	.ws-workspace-area {
		position: relative;
		display: flex;
		flex: 1;
		min-width: 0;
		height: 100%;
		overflow: hidden;
	}

	.ws-main-col {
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
