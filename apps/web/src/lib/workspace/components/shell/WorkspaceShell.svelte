<script lang="ts">
	import type { Snippet } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { MachineInspectorTab } from '$lib/workspace/types';
	import LeftRail from './LeftRail.svelte';
	import TopHeader from './TopHeader.svelte';
	import MobileNav from './MobileNav.svelte';
	import MobileInboxView from './MobileInboxView.svelte';
	import NewMachineModal from './NewMachineModal.svelte';
	import ProjectSwitcher from './ProjectSwitcher.svelte';
	import AgentCanvas from '../canvas/AgentCanvas.svelte';
	import FileInspector from '../inspector/FileInspector.svelte';
	import RightInspector from '../inspector/RightInspector.svelte';
	import CommandPalette from '../palette/CommandPalette.svelte';

	let { children }: { children?: Snippet } = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	const tabletQuery = new MediaQuery('max-width: 1023.98px');
	let isMobile = $derived(mobileQuery.current);
	let isDrawerRail = $derived(!mobileQuery.current && tabletQuery.current);

	let workspaceAreaEl = $state<HTMLDivElement | null>(null);
	let mobTabsEl = $state<HTMLDivElement | null>(null);
	let mobTabsFadeLeft = $state(false);
	let mobTabsFadeRight = $state(false);
	let draggingRail = $state(false);
	let draggingInspector = $state(false);

	let isInspectorFull = $derived(
		!isMobile && workspaceStore.inspectorMode !== null && workspaceStore.inspectorFullWidth
	);
	let isMachineInspector = $derived(workspaceStore.inspectorMode === 'machine');

	let mobileView = $derived<'inbox' | 'chat' | 'preview' | 'project'>(
		workspaceStore.mobileTab === 'inbox'
			? 'inbox'
			: workspaceStore.mobileTab === 'preview'
				? 'preview'
				: workspaceStore.mobileTab === 'project'
					? 'project'
					: 'chat'
	);

	function updateMobTabsFade(): void {
		const el = mobTabsEl;
		if (!el) {
			mobTabsFadeLeft = false;
			mobTabsFadeRight = false;
			return;
		}
		const maxScroll = el.scrollWidth - el.clientWidth;
		mobTabsFadeLeft = maxScroll > 2 && el.scrollLeft > 2;
		mobTabsFadeRight = maxScroll > 2 && el.scrollLeft < maxScroll - 2;
	}

	$effect(() => {
		if (!isMobile || mobileView !== 'project') {
			mobTabsFadeLeft = false;
			mobTabsFadeRight = false;
			return;
		}
		const el = mobTabsEl;
		if (!el) return;
		const raf = requestAnimationFrame(updateMobTabsFade);
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(updateMobTabsFade);
		ro.observe(el);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	let inspectorWidthStyle = $derived.by(() => {
		if (isInspectorFull) return undefined;
		if (isMachineInspector) return `${workspaceStore.machineInspectorWidthPx}px`;
		return `min(${workspaceStore.inspectorWidthPct}vw, calc(100% - 360px))`;
	});

	// Mobile sub-tab helpers for Preview (App Preview | Browser) and Machine (4-tab underline bar)
	let mobilePreviewMode = $derived<'preview' | 'browser'>(
		workspaceStore.inspectorMode === 'browser' ? 'browser' : 'preview'
	);

	// Exclude well-known non-HTTP database/broker/platform ports from the App Preview count badge
	const NON_HTTP_PREVIEW_PORTS = new Set([5432, 3306, 6379, 27017, 5672, 9227]);
	let selfPort = $derived(
		typeof window !== 'undefined' && window.location.port ? Number(window.location.port) : 0
	);
	let mobilePreviewPortCount = $derived(
		workspaceStore.ports.filter(
			(p) => !NON_HTTP_PREVIEW_PORTS.has(p.port) && (!selfPort || p.port !== selfPort)
		).length
	);

	let pendingAccessCount = $derived(
		workspaceStore.governance?.pending_approvals.filter((a) => a.status === 'pending').length ??
			workspaceStore.activeMachine?.pending_approvals ??
			0
	);

	const MACHINE_TABS: readonly { id: MachineInspectorTab; label: string }[] = [
		{ id: 'overview', label: 'Overview' },
		{ id: 'access', label: 'Access' }
	];
	let isSecondaryMachineTab = $derived(
		workspaceStore.machineInspectorTab === 'snapshots' ||
			workspaceStore.machineInspectorTab === 'automations' ||
			workspaceStore.machineInspectorTab === 'agents'
	);

	function setMobilePreview(kind: 'preview' | 'browser'): void {
		if (kind === 'browser') {
			workspaceStore.openBrowser();
		} else {
			workspaceStore.openInspector('preview');
		}
	}

	function setMobileMachineTab(tab: MachineInspectorTab): void {
		workspaceStore.machineInspectorTab = tab;
		workspaceStore.openInspector('machine');
	}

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
				const basis = window.innerWidth || rect.width;
				const pct = (fromRight / basis) * 100;
				workspaceStore.inspectorWidthPct = Math.min(65, Math.max(30, pct));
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
			/>
		</div>
	{/if}

	<div class="ws-workspace-area" bind:this={workspaceAreaEl}>
		<div
			class="ws-main-col"
			class:is-hidden={isInspectorFull}
			aria-hidden={isInspectorFull || undefined}
		>
			<TopHeader compact={isMobile} />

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
						<section class="ws-canvas-slot" aria-label="Agent conversation">
							<AgentCanvas />
						</section>
					{:else if mobileView === 'preview'}
						<div class="ws-mob-pane">
							<div class="ws-mob-subbar-wrap">
								<div class="ws-mob-subbar" role="tablist" aria-label="Preview mode">
									<button
										type="button"
										role="tab"
										aria-selected={mobilePreviewMode === 'preview'}
										class="ws-mob-subbtn ws-interactive"
										class:is-active={mobilePreviewMode === 'preview'}
										onclick={() => setMobilePreview('preview')}
									>
										<span>App Preview</span>
										{#if mobilePreviewPortCount > 0}
											<span class="ws-mob-subbadge ws-tabular">{mobilePreviewPortCount}</span>
										{/if}
									</button>
									<button
										type="button"
										role="tab"
										aria-selected={mobilePreviewMode === 'browser'}
										class="ws-mob-subbtn ws-interactive"
										class:is-active={mobilePreviewMode === 'browser'}
										onclick={() => setMobilePreview('browser')}
									>
										<span>Browser</span>
									</button>
								</div>
							</div>
							<div class="ws-slot-fill">
								<RightInspector showClose={false} />
							</div>
						</div>
					{:else if mobileView === 'project'}
						<div class="ws-mob-pane">
							{#if !isSecondaryMachineTab}
								<div
									bind:this={mobTabsEl}
									class="ws-mob-tabs"
									class:has-fade-left={mobTabsFadeLeft}
									class:has-fade-right={mobTabsFadeRight}
									role="tablist"
									aria-label="Machine sections"
									onscroll={updateMobTabsFade}
								>
									{#each MACHINE_TABS as tab (tab.id)}
										{@const active = workspaceStore.machineInspectorTab === tab.id}
										<button
											type="button"
											role="tab"
											aria-selected={active}
											class="ws-mob-tab ws-interactive"
											class:is-active={active}
											onclick={() => setMobileMachineTab(tab.id)}
										>
											<span>{tab.label}</span>
											{#if tab.id === 'access' && pendingAccessCount > 0}
												<span class="ws-mob-tab-badge ws-tabular">{pendingAccessCount}</span>
											{/if}
										</button>
									{/each}
								</div>
							{/if}
							<div class="ws-slot-fill">
								<RightInspector showClose={false} />
							</div>
						</div>
					{/if}
				</div>

				{#if !workspaceStore.mobileFileOpen && mobileView === 'inbox'}
					<MobileNav />
				{/if}
			{:else}
				<section class="ws-canvas-slot" aria-label="Agent conversation">
					<AgentCanvas />
				</section>
			{/if}
		</div>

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
		width: var(--ws-rail-w, 264px);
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
		min-width: 380px;
		max-width: calc(100% - 360px);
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

	.ws-mob-subbar-wrap {
		padding: 0 16px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		flex: none;
	}

	.ws-mob-subbar {
		display: flex;
		align-items: stretch;
		gap: 18px;
	}

	.ws-mob-subbtn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		height: 36px;
		padding: 0 2px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
		transition:
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.ws-mob-subbtn:active {
		transform: scale(0.97);
	}
	.ws-mob-subbtn::before {
		content: '';
		position: absolute;
		inset: -4px -6px;
	}

	.ws-mob-subbtn.is-active {
		color: var(--ws-ink);
		font-weight: 600;
	}
	.ws-mob-subbtn.is-active::after {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 2px;
		border-radius: 2px 2px 0 0;
		background: var(--ws-tab-active-underline, var(--ws-ink));
	}

	.ws-mob-subbadge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 17px;
		height: 17px;
		padding: 0 5px;
		border-radius: var(--ws-radius-pill);
		background: color-mix(in srgb, var(--hk-text) 10%, transparent);
		color: var(--hk-text-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	/* Mobile 2-Tab Underline Bar for Machine Inspector (Overview | Access) */
	.ws-mob-tabs {
		display: flex;
		align-items: stretch;
		justify-content: flex-start;
		gap: 20px;
		padding: 0 16px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		overflow-x: auto;
		overscroll-behavior-x: contain;
		scrollbar-width: none;
		-webkit-overflow-scrolling: touch;
		flex: none;
	}
	.ws-mob-tabs::-webkit-scrollbar {
		display: none;
	}
	.ws-mob-tabs.has-fade-right {
		mask-image: linear-gradient(to right, #000 calc(100% - 28px), transparent 100%);
		-webkit-mask-image: linear-gradient(to right, #000 calc(100% - 28px), transparent 100%);
	}
	.ws-mob-tabs.has-fade-left {
		mask-image: linear-gradient(to right, transparent 0, #000 28px);
		-webkit-mask-image: linear-gradient(to right, transparent 0, #000 28px);
	}
	.ws-mob-tabs.has-fade-left.has-fade-right {
		mask-image: linear-gradient(
			to right,
			transparent 0,
			#000 28px,
			#000 calc(100% - 28px),
			transparent 100%
		);
		-webkit-mask-image: linear-gradient(
			to right,
			transparent 0,
			#000 28px,
			#000 calc(100% - 28px),
			transparent 100%
		);
	}

	.ws-mob-tab {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 4px;
		flex: none;
		min-height: 44px;
		min-width: 0;
		padding: 0 2px;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
		transition:
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.ws-mob-tab:active {
		transform: scale(0.97);
	}

	.ws-mob-tab.is-active {
		color: var(--ws-ink);
		font-weight: 600;
	}

	.ws-mob-tab.is-active::after {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 2px;
		border-radius: 2px 2px 0 0;
		background: var(--ws-tab-active-underline, var(--ws-ink));
	}

	.ws-mob-tab-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 17px;
		height: 17px;
		padding: 0 5px;
		border: 1px solid var(--ws-warn-border);
		border-radius: var(--ws-radius-pill);
		background: var(--ws-warn-bg);
		color: var(--hk-warn);
		font-size: var(--ws-text-xs);
		font-weight: 600;
		line-height: 1;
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
