<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { setTheme, theme, type ThemeChoice } from '$lib/theme.svelte';
	import { isMachineTransitional } from '$lib/workspace/machineState';
	import { workspaceMode } from '$lib/workspace/mode.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import GitShipControl from './GitShipControl.svelte';
	import Icons from './Icons.svelte';
	import ProjectSwitcher from './ProjectSwitcher.svelte';

	let { compact = false }: { compact?: boolean } = $props();

	let switcherOpen = $state(false);
	let menuOpen = $state(false);
	let renaming = $state(false);
	let renameDraft = $state('');
	let confirmDelete = $state(false);
	let switcherEl = $state<HTMLDivElement | null>(null);
	let menuEl = $state<HTMLDivElement | null>(null);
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
	let previewCompact = $derived(collapseInactivePills && workspaceStore.inspectorMode !== 'preview');
	let browserCompact = $derived(collapseInactivePills && workspaceStore.inspectorMode !== 'browser');
	let machineCompact = $derived(collapseInactivePills && workspaceStore.inspectorMode !== 'machine');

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

	// Exclude well-known non-HTTP database/broker/platform ports from the App Preview badge
	const NON_HTTP_PREVIEW_PORTS = new Set([5432, 3306, 6379, 27017, 5672, 9227]);
	let selfPort = $derived(
		typeof window !== 'undefined' && window.location.port ? Number(window.location.port) : 0
	);
	let portsCount = $derived(
		workspaceStore.ports.filter(
			(p) => !NON_HTTP_PREVIEW_PORTS.has(p.port) && (!selfPort || p.port !== selfPort)
		).length
	);
	let pendingMachineCount = $derived(
		workspaceStore.governance?.pending_approvals.filter((a) => a.status === 'pending').length ??
			machine?.pending_approvals ??
			0
	);
	let hasBrokenConnector = $derived(workspaceStore.brokenConnectorsCount > 0);

	let headerTitle = $derived.by(() => {
		if (compact) {
			if (workspaceStore.mobileTab === 'inbox') return 'Inbox';
			if (workspaceStore.mobileTab === 'preview') {
				return workspaceStore.inspectorMode === 'browser' ? 'Browser' : 'Preview';
			}
			if (workspaceStore.mobileTab === 'project') return 'Machine';
			if (isPreUpdate) return '';
		}
		if (isPreUpdate) return '';
		if (!workspaceStore.initialized && !hasThreadTarget) return '';
		if (isDraft) return 'New thread';
		return (
			thread?.title ||
			threadSummary?.title ||
			workspaceStore.wakingState?.threadTitle ||
			workspaceStore.wakeError?.threadTitle ||
			(isWakingActive
				? workspaceStore.wakingState?.tier === 'frozen'
					? 'Thawing…'
					: 'Waking…'
				: workspaceStore.loadingThread
					? 'Loading…'
					: 'Untitled thread')
		);
	});

	$effect(() => {
		void thread?.id;
		renaming = false;
		confirmDelete = false;
	});

	let themeLabel = $derived(
		theme.choice === 'light' ? 'Light' : theme.choice === 'dark' ? 'Dark' : 'System'
	);

	function cycleTheme(): void {
		const order: readonly ThemeChoice[] = ['system', 'light', 'dark'];
		const next = order[(order.indexOf(theme.choice) + 1) % order.length];
		setTheme(next);
	}

	function closeMenu(): void {
		menuOpen = false;
		confirmDelete = false;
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

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key !== 'Escape') return;
		if (renaming) {
			e.preventDefault();
			renaming = false;
			return;
		}
		if (menuOpen) {
			e.preventDefault();
			closeMenu();
			return;
		}
		if (switcherOpen) {
			e.preventDefault();
			switcherOpen = false;
		}
		if (workspaceStore.projectSwitcherOpen) {
			e.preventDefault();
			workspaceStore.projectSwitcherOpen = false;
		}
	}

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
			toast.error(err instanceof Error ? err.message : 'Rename failed');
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
			toast.error(err instanceof Error ? err.message : 'Could not regenerate title');
		}
	}

	function openFind(): void {
		closeMenu();
		if (compact) {
			workspaceStore.mobileTab = 'chat';
		}
		workspaceStore.openFindInThread();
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

	async function handleDeleteThread(): Promise<void> {
		if (!thread) return;
		closeMenu();
		try {
			await workspaceStore.deleteThread(thread.machine, thread.id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Delete failed');
		}
	}

	function copyLink(): void {
		closeMenu();
		if (typeof window === 'undefined' || !navigator.clipboard) return;
		void navigator.clipboard.writeText(window.location.href).then(() => {
			toast.success('Link copied');
		});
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

<svelte:window onclick={handleWindowClick} onkeydown={handleWindowKey} />

{#if compact}
	<header class="mob-header">
		<div class="mob-left">
			<button
				type="button"
				class="mob-project-btn ws-interactive"
				class:is-frozen={isFrozen}
				aria-haspopup="menu"
				aria-expanded={workspaceStore.projectSwitcherOpen}
				aria-label="Switch machine"
				onclick={() => {
					menuOpen = false;
					workspaceStore.projectSwitcherOpen = !workspaceStore.projectSwitcherOpen;
				}}
			>
				<span class="mob-project-pill">
					{#if isFrozen}
						<span class="pill-ice"><Snowflake size={12} /></span>
					{:else if isPaused}
						<span class="ws-dot-paused"></span>
					{:else if isStopped}
						<span class="ws-dot-stopped"></span>
					{:else if isError}
						<span class="ws-dot-err"></span>
					{:else if machine?.state === 'running'}
						<span class="ws-dot-ok"></span>
					{/if}
					<span class="machine-slug ws-mono">{machine?.slug || 'Machine'}</span>
					<Icons name="chevron-down" size={12} />
				</span>
			</button>
		</div>

		<h1 class="mob-title" title={headerTitle}>{headerTitle}</h1>

		<div class="mob-right">
			{#if !isPreUpdate}
				<button
					type="button"
					class="mob-icon-btn ws-interactive"
					aria-label="New thread"
					disabled={isUntouchedDraft}
					onclick={() => {
						menuOpen = false;
						workspaceStore.projectSwitcherOpen = false;
						workspaceStore.startDraftThread();
					}}
				>
					<span class="mob-icon-inner"><Icons name="plus" size={18} /></span>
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
				<span class="mob-icon-inner"><Icons name="more" size={18} /></span>
			</button>
		</div>
	</header>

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
			{:else if confirmDelete && thread}
				<div class="mob-confirm-del">
					<p>Delete this thread?</p>
					<div class="mob-confirm-btns">
						<button
							type="button"
							class="mob-confirm-btn ws-interactive"
							onclick={() => {
								confirmDelete = false;
							}}
						>
							Cancel
						</button>
						<button
							type="button"
							class="mob-confirm-btn mob-confirm-btn--danger ws-interactive"
							onclick={() => void handleDeleteThread()}
						>
							Delete
						</button>
					</div>
				</div>
			{:else}
				<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={openSearch}>
					<Icons name="search" size={16} />
					<span>Search workspace</span>
				</button>
				<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={handleRefresh}>
					<Icons name="refresh" size={16} />
					<span>Refresh</span>
				</button>
				{#if thread && !isDraft}
					<div class="mob-sheet-div"></div>
					<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={openFind}>
						<Icons name="search" size={16} />
						<span>Find in thread</span>
					</button>
					<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={startRename}>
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
					<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={togglePin}>
						<Icons name="pin" size={16} />
						<span>{thread.pinned ? 'Unpin' : 'Pin'}</span>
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
					<button type="button" role="menuitem" class="mob-sheet-item ws-interactive" onclick={copyLink}>
						<Icons name="link" size={16} />
						<span>Copy link</span>
					</button>
					<button
						type="button"
						role="menuitem"
						class="mob-sheet-item mob-sheet-item--danger ws-interactive"
						onclick={(e) => {
							e.stopPropagation();
							confirmDelete = true;
						}}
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
				<a
					href={resolve('/projects')}
					role="menuitem"
					class="mob-sheet-item ws-interactive"
					onclick={closeMenu}
				>
					<Icons name="external" size={16} />
					<span>{workspaceMode.isHosted ? 'Projects' : 'Account & Billing'}</span>
				</a>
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
				title={workspaceStore.railOpen ? 'Hide sidebar (⌘\\)' : 'Show sidebar (⌘\\)'}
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
						{#if isFrozen}
							<span class="pill-ice"><Snowflake size={12} /></span>
						{:else if isPaused}
							<span class="ws-dot-paused"></span>
						{:else if isStopped}
							<span class="ws-dot-stopped"></span>
						{:else if isError}
							<span class="ws-dot-err"></span>
						{:else if machine.state === 'running'}
							<span class="ws-dot-ok"></span>
						{:else if isMachineTransitional(machine)}
							<span class="ws-arc-spinner"></span>
						{/if}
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

			{#if !isPreUpdate}
				<span class="slash" aria-hidden="true">/</span>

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
			{#if !workspaceStore.railOpen && workspaceStore.needsYouCount > 0}
				<button
					type="button"
					class="needs-pill ws-interactive"
					title="Jump to next item needing approval (⌥↓)"
					aria-label={`${workspaceStore.needsYouCount} items need you`}
					onclick={() => void workspaceStore.selectNextPendingApproval()}
				>
					<span class="ws-dot-warn"></span>
					<span>Needs you</span>
					<span class="needs-sep" aria-hidden="true">·</span>
					<span class="needs-count ws-tabular">{workspaceStore.needsYouCount}</span>
				</button>
			{/if}

			{#if !isPreUpdate}
				<GitShipControl compact={collapseInactivePills} />
			{/if}

			<div class="inspector-seg" role="group" aria-label="Workspace panels">
				<button
					type="button"
					class="seg-item ws-interactive"
					class:is-active={workspaceStore.inspectorMode === 'preview'}
					class:is-compact={previewCompact}
					aria-pressed={workspaceStore.inspectorMode === 'preview'}
					aria-label={portsCount > 0 ? `Preview (${portsCount})` : 'Preview'}
					title="App preview (⌘⇧B)"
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
					title="Machine controls and access (⌘⇧I)"
					onclick={() => workspaceStore.toggleInspector('machine')}
				>
					<Icons name="cpu" size={13} />
					{#if !machineCompact}
						<span>Machine</span>
					{/if}
					{#if pendingMachineCount > 0}
						<span class="ws-dot-warn" aria-hidden="true"></span>
					{:else if hasBrokenConnector || isError}
						<span class="ws-dot-err" aria-hidden="true"></span>
					{/if}
				</button>
			</div>

			<div class="overflow-wrap" bind:this={menuEl}>
				<button
					type="button"
					class="icon-btn ws-interactive"
					aria-label="Thread actions"
					aria-haspopup="menu"
					aria-expanded={menuOpen}
					onclick={() => {
						switcherOpen = false;
						confirmDelete = false;
						menuOpen = !menuOpen;
					}}
				>
					<Icons name="more" size={15} />
				</button>
				{#if menuOpen}
					<div class="overflow-menu" role="menu">
						{#if confirmDelete && thread}
							<div class="menu-confirm">
								<p>Delete this thread?</p>
								<div class="menu-confirm-btns">
									<button
										type="button"
										class="menu-confirm-btn ws-interactive"
										onclick={(e) => {
											e.stopPropagation();
											confirmDelete = false;
										}}
									>
										Cancel
									</button>
									<button
										type="button"
										class="menu-confirm-btn menu-confirm-btn--danger ws-interactive"
										onclick={() => void handleDeleteThread()}
									>
										Delete
									</button>
								</div>
							</div>
						{:else}
							{#if thread && !isDraft}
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
								<button
									type="button"
									role="menuitem"
									class="menu-item ws-interactive"
									onclick={togglePin}
								>
									<Icons name="pin" size={13} />
									<span>{thread.pinned ? 'Unpin' : 'Pin'}</span>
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
									onclick={(e) => {
										e.stopPropagation();
										confirmDelete = true;
									}}
								>
									<Icons name="trash" size={13} />
									<span>Delete</span>
								</button>
								<div class="menu-divider"></div>
							{/if}
							<a href={resolve('/projects')} role="menuitem" class="menu-item ws-interactive">
								<Icons name="external" size={13} />
								<span>{workspaceMode.isHosted ? 'Projects' : 'Account & Billing'}</span>
							</a>
						{/if}
					</div>
				{/if}
			</div>
		</div>
	</header>
{/if}

<style>
	/* ---------- Desktop Top Header (48px, 30px controls) ---------- */

	.top-header {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		height: var(--ws-header-h, 48px);
		box-sizing: border-box;
		padding: 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		flex: none;
		min-width: 0;
		z-index: 25;
	}
	.top-header.is-narrow {
		gap: 6px;
		padding: 0 12px 0 10px;
	}
	.top-header.is-narrow .top-left {
		gap: 4px;
	}
	.top-header.is-narrow .top-right {
		gap: 4px;
	}
	.top-header.is-narrow .icon-btn {
		width: 28px;
		height: 28px;
	}
	.top-header.is-narrow .machine-pill {
		padding: 0 5px;
		gap: 5px;
		max-width: 116px;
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
		gap: 8px;
		min-width: 0;
		flex: 1 1 0;
	}

	.top-right {
		display: flex;
		align-items: center;
		gap: 8px;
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
		width: 30px;
		height: 30px;
		padding: 0;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		cursor: pointer;
		flex: none;
	}
	.icon-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.machine-pill {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 30px;
		padding: 0 8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		cursor: pointer;
		max-width: 190px;
	}
	.machine-pill:hover {
		background: var(--hk-hover);
	}
	.machine-pill.is-frozen {
		color: var(--ws-ink-2);
	}

	.pill-ice {
		display: inline-flex;
		flex: none;
		color: var(--ws-ink-2);
	}

	.pill-chev {
		display: inline-flex;
		color: var(--hk-text-3);
		flex: none;
	}

	.machine-slug {
		font-weight: 500;
		font-size: var(--ws-text-md);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.slash {
		color: var(--hk-text-4);
		font-size: var(--ws-text-md);
		flex: none;
	}

	.thread-title {
		margin: 0;
		min-width: 0;
		flex: 1 1 0;
		font-size: var(--ws-text-base);
		line-height: 20px;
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
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-base);
		font-weight: 500;
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}

	.needs-pill {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 26px;
		padding: 0 9px;
		border: 1px solid var(--ws-warn-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-warn-bg);
		color: var(--hk-warn);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.needs-pill:hover {
		border-color: var(--hk-warn-dot);
	}

	.needs-sep {
		opacity: 0.6;
	}

	.needs-count {
		font-weight: 600;
	}

	.inspector-seg {
		display: inline-flex;
		align-items: center;
		gap: 2px;
	}

	.seg-item {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 30px;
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
	}
	.seg-item:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}
	.seg-item.is-active {
		background: var(--ws-surface-muted);
		border-color: var(--ws-border-soft);
		color: var(--ws-ink);
	}
	.seg-item.is-compact {
		min-width: 30px;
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
		background: color-mix(in srgb, var(--hk-text) 8%, transparent);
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
	.menu-item:hover {
		background: var(--hk-hover);
	}
	.menu-item--danger {
		color: var(--hk-err);
	}
	.menu-item--danger:hover {
		background: var(--hk-err-wash);
	}

	.menu-confirm {
		padding: 8px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.menu-confirm p {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
	}
	.menu-confirm-btns {
		display: flex;
		justify-content: flex-end;
		gap: 6px;
	}
	.menu-confirm-btn {
		height: 26px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.menu-confirm-btn--danger {
		border-color: transparent;
		background: var(--hk-err);
		color: var(--hk-on-err);
	}

	.menu-divider {
		height: 1px;
		margin: 4px 0;
		background: var(--ws-border-soft);
	}

	.mob-sheet-item--danger {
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
		height: 44px;
		padding: 0 10px;
		border: 1px solid var(--ws-accent);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: 16px;
		outline: none;
	}
	.mob-rename-save {
		height: 44px;
		min-width: 44px;
		padding: 0 14px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}

	.mob-confirm-del {
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding: 10px 6px;
	}
	.mob-confirm-del p {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 500;
		color: var(--ws-ink);
	}
	.mob-confirm-btns {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 8px;
	}
	.mob-confirm-btn {
		height: 44px;
		min-width: 44px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}
	.mob-confirm-btn--danger {
		border-color: transparent;
		background: var(--hk-err);
		color: var(--hk-on-err);
	}

	/* ---------- Mobile Top Header (52px, >=44x44px touch targets) ---------- */

	.mob-header {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr) auto;
		align-items: center;
		gap: 6px;
		height: var(--ws-mobile-header-h, 52px);
		padding: 0 6px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		flex: none;
		z-index: 25;
	}

	.mob-left {
		display: flex;
		align-items: center;
		min-width: 0;
	}

	.mob-project-btn {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		min-width: 44px;
		padding: 0 2px;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		cursor: pointer;
	}

	.mob-project-pill {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-height: 44px;
		height: 44px;
		max-width: 152px;
		padding: 0 10px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		box-sizing: border-box;
	}

	.mob-project-btn.is-frozen .mob-project-pill {
		color: var(--ws-ink-2);
	}

	.mob-title {
		margin: 0;
		text-align: center;
		font-size: var(--ws-text-base);
		line-height: 20px;
		font-weight: 600;
		color: var(--hk-text);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		padding: 0 2px;
	}

	.mob-right {
		display: inline-flex;
		align-items: center;
	}

	.mob-icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 44px;
		height: 44px;
		min-width: 44px;
		min-height: 44px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		cursor: pointer;
		flex: none;
	}
	.mob-icon-btn:disabled {
		opacity: 0.35;
		cursor: default;
	}
	.mob-icon-inner {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 44px;
		height: 44px;
		border-radius: var(--ws-radius-sm);
		transition:
			background-color var(--ws-dur-hover) var(--ws-ease),
			color var(--ws-dur-hover) var(--ws-ease);
	}
	@media (hover: hover) {
		.mob-icon-btn:hover:not(:disabled) .mob-icon-inner {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}
	.mob-icon-btn:active:not(:disabled) .mob-icon-inner {
		background: var(--hk-hover);
		color: var(--hk-text);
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
		padding: 6px 10px max(14px, env(safe-area-inset-bottom));
		border-top: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-lg) var(--ws-radius-lg) 0 0;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
	}

	.mob-sheet-handle {
		width: 36px;
		height: 4px;
		margin: 4px auto 8px;
		border-radius: var(--ws-radius-pill);
		background: var(--hk-border-strong);
	}

	.mob-sheet-item {
		display: flex;
		align-items: center;
		gap: 12px;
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
	.mob-sheet-item:hover {
		background: var(--hk-hover);
	}

	.mob-sheet-div {
		height: 1px;
		margin: 6px 4px;
		background: var(--ws-border-soft);
	}
</style>
