<script lang="ts">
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
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type {
		LifecycleAction,
		Machine,
		PendingApproval,
		ThreadSummary
	} from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let { onSelect }: { onSelect?: () => void } = $props();

	const RECENT_CAP = 10;
	const MACHINE_THREAD_CAP = 5;

	let settledExpanded = $state(false);
	let stoppedExpanded = $state(false);
	let recentExpanded = $state(false);
	let showMoreMachines = $state<Record<string, boolean>>({});
	let groupMenuOpen = $state(false);
	let openMachineMenu = $state<string | null>(null);
	let openThreadMenu = $state<string | null>(null);
	let renamingThreadKey = $state<string | null>(null);
	let renameDraft = $state('');
	let confirmDeleteKey = $state<string | null>(null);
	let railEl = $state<HTMLElement | null>(null);

	let needsYouThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket === 'needs_you')
	);
	let orphanApprovals = $derived(workspaceStore.orphanApprovals);
	let needsYouTotal = $derived(needsYouThreads.length + orphanApprovals.length);
	let nonNeedsOpenThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket !== 'needs_you')
	);
	let visibleRecentThreads = $derived.by(() => {
		if (recentExpanded || nonNeedsOpenThreads.length <= RECENT_CAP) {
			return nonNeedsOpenThreads;
		}
		const top = nonNeedsOpenThreads.slice(0, RECENT_CAP);
		const activeId = workspaceStore.draftNewThread ? undefined : workspaceStore.activeThreadId;
		if (activeId) {
			const activeIdx = nonNeedsOpenThreads.findIndex((t) => t.id === activeId);
			if (activeIdx >= RECENT_CAP) {
				return [...top, nonNeedsOpenThreads[activeIdx]];
			}
		}
		return top;
	});
	let hiddenRecentCount = $derived(
		recentExpanded ? 0 : Math.max(0, nonNeedsOpenThreads.length - visibleRecentThreads.length)
	);
	let settledThreads = $derived(
		workspaceStore.threads.filter((t) => t.settled || t.bucket === 'settled')
	);
	let hasMultipleMachines = $derived(workspaceStore.machines.length > 1);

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

	let splitMachines = $derived.by(() => {
		const active: Machine[] = [];
		const stopped: Machine[] = [];
		for (const m of workspaceStore.machines) {
			const isSelected = m.slug === workspaceStore.activeMachineSlug;
			const hasOpenThreads = threadsForMachine(m.slug).length > 0;
			if (!isMachineStopped(m) || isSelected || machineHasPendingApproval(m) || hasOpenThreads) {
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
		return apr.command || apr.reason || 'Approval needed';
	}

	function machineHasPendingApproval(m: Machine): boolean {
		return (
			m.pending_approvals > 0 ||
			orphanApprovals.some((a) => a.machine === m.slug && a.status === 'pending')
		);
	}

	function machineSurfacedInNeedsYou(slug: string): boolean {
		return (
			needsYouThreads.some((t) => t.machine === slug) ||
			orphanApprovals.some((a) => a.machine === slug)
		);
	}

	function threadKey(t: ThreadSummary): string {
		return `${t.machine}:${t.id}`;
	}

	function approvalSummaryForThread(t: ThreadSummary): string {
		const apr = workspaceStore.allPendingApprovals.find(
			(a) => a.thread_id === t.id && a.status === 'pending'
		);
		if (apr?.connector) {
			return apr.scope ? `Allow ${apr.connector} (${apr.scope})` : `Allow ${apr.connector}`;
		}
		if (apr?.reason) return apr.reason;
		if (t.status_line) {
			if (/^waiting for\s+/i.test(t.status_line)) {
				const clean = t.status_line
					.replace(/^waiting for\s+/i, '')
					.replace(/\s+(?:approval|access|grant)\.?$/i, '')
					.trim();
				if (clean) return `Allow ${clean}`;
			}
			return t.status_line;
		}
		return 'Needs approval';
	}

	function formatRelative(iso: string, nowMs: number): string {
		const ts = Date.parse(iso);
		if (!Number.isFinite(ts)) return '';
		const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
		if (diffSec < 45) return 'now';
		const mins = Math.floor(diffSec / 60);
		if (mins < 60) return `${mins}m`;
		const hrs = Math.floor(mins / 60);
		if (hrs < 24) return `${hrs}h`;
		const days = Math.floor(hrs / 24);
		return `${days}d`;
	}

	function cycleTheme(): void {
		const order: readonly ThemeChoice[] = ['system', 'light', 'dark'];
		const next = order[(order.indexOf(theme.choice) + 1) % order.length];
		setTheme(next);
	}

	function closeMenus(): void {
		groupMenuOpen = false;
		openMachineMenu = null;
		openThreadMenu = null;
		confirmDeleteKey = null;
	}

	function handleWindowClick(e: MouseEvent): void {
		if (!groupMenuOpen && !openMachineMenu && !openThreadMenu) return;
		if (!(e.target instanceof Element)) {
			closeMenus();
			return;
		}
		if (
			e.target.closest('.rail-menu-anchor') ||
			e.target.closest('.rail-group-anchor') ||
			e.target.closest('.rail-pop')
		) {
			return;
		}
		closeMenus();
	}

	function handleWindowKey(e: KeyboardEvent): void {
		if (e.key === 'Escape') {
			if (renamingThreadKey) {
				e.preventDefault();
				renamingThreadKey = null;
				return;
			}
			if (groupMenuOpen || openMachineMenu || openThreadMenu) {
				e.preventDefault();
				closeMenus();
			}
		}
	}

	function handleSelectThread(thread: ThreadSummary): void {
		if (renamingThreadKey === threadKey(thread)) return;
		closeMenus();
		if (showMoreMachines[thread.machine]) {
			showMoreMachines = { ...showMoreMachines, [thread.machine]: false };
		}
		if (recentExpanded) {
			recentExpanded = false;
		}
		void workspaceStore.selectThread(thread.machine, thread.id);
		onSelect?.();
	}

	function handleNewThread(machineSlug?: string): void {
		closeMenus();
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
		renamingThreadKey = threadKey(thread);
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
		void workspaceStore.updateThreadSettings(
			{ pinned: !thread.pinned },
			thread.machine,
			thread.id
		);
	}

	function toggleSettle(thread: ThreadSummary): void {
		closeMenus();
		void workspaceStore.settleThread(thread.machine, thread.id, !thread.settled);
	}

	async function confirmDeleteThread(thread: ThreadSummary): Promise<void> {
		closeMenus();
		try {
			await workspaceStore.deleteThread(thread.machine, thread.id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Delete failed');
		}
	}

	function threadsForMachine(slug: string): ThreadSummary[] {
		return workspaceStore.threads.filter(
			(t) => t.machine === slug && !t.settled && t.bucket !== 'needs_you'
		);
	}

	function visibleThreadsForMachine(slug: string): {
		visible: ThreadSummary[];
		hiddenCount: number;
		totalCount: number;
	} {
		const all = threadsForMachine(slug);
		if (showMoreMachines[slug] || all.length <= MACHINE_THREAD_CAP) {
			return { visible: all, hiddenCount: 0, totalCount: all.length };
		}
		const top = all.slice(0, MACHINE_THREAD_CAP);
		const activeId = workspaceStore.draftNewThread ? undefined : workspaceStore.activeThreadId;
		if (activeId) {
			const activeIdx = all.findIndex((t) => t.id === activeId);
			if (activeIdx >= MACHINE_THREAD_CAP) {
				const visible = [...top, all[activeIdx]];
				return {
					visible,
					hiddenCount: all.length - visible.length,
					totalCount: all.length
				};
			}
		}
		return {
			visible: top,
			hiddenCount: all.length - top.length,
			totalCount: all.length
		};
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

<svelte:window onclick={handleWindowClick} onkeydown={handleWindowKey} />

{#snippet threadRow(thread: ThreadSummary, opts: { indented?: boolean; showMachineTag?: boolean })}
	{@const key = threadKey(thread)}
	{@const active =
		thread.id === workspaceStore.activeThreadId &&
		thread.machine === workspaceStore.activeMachineSlug &&
		!workspaceStore.draftNewThread}
	{@const isRestingThread = workspaceStore.isThreadCachedResting(thread)}
	{@const isWakingThread =
		workspaceStore.wakingState?.slug === thread.machine &&
		workspaceStore.wakingState?.threadId === thread.id}
	{@const isWorking = !isRestingThread && !thread.settled && thread.status === 'working'}
	{@const isNeedsYou =
		!isRestingThread &&
		!thread.settled &&
		!isWorking &&
		(thread.status === 'needs_you' ||
			thread.bucket === 'needs_you' ||
			workspaceStore.allPendingApprovals.some(
				(a) => a.thread_id === thread.id && a.status === 'pending'
			))}
	{@const isMenuOpen = openThreadMenu === key}
	{@const isRenaming = renamingThreadKey === key}
	<div
		class="rail-thread ws-interactive"
		class:is-indented={opts.indented}
		class:is-active={active}
		class:is-settled={thread.settled}
		class:is-resting={isRestingThread}
		class:has-menu-open={isMenuOpen}
		role="button"
		tabindex="0"
		onclick={() => handleSelectThread(thread)}
		onkeydown={(e) => {
			if (isRenaming) return;
			if (e.key === 'Enter' || e.key === ' ') {
				e.preventDefault();
				handleSelectThread(thread);
			}
		}}
	>
		{#if isWakingThread}
			<span class="rail-glyph" aria-hidden="true"><span class="ws-arc-spinner"></span></span>
		{:else if isNeedsYou}
			<span class="rail-glyph" aria-hidden="true"><span class="rail-dot-needs"></span></span>
		{:else if isWorking}
			<span class="rail-glyph" aria-hidden="true"><span class="ws-arc-spinner"></span></span>
		{:else if thread.status === 'error'}
			<span class="rail-glyph" aria-hidden="true"><span class="ws-dot-err"></span></span>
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
			<span class="rail-thread-title" title={thread.title}>
				{thread.title || 'Untitled thread'}
			</span>

			{#if opts.showMachineTag && hasMultipleMachines && thread.machine !== workspaceStore.activeMachineSlug}
				<span class="rail-inline-machine ws-mono">{thread.machine}</span>
			{/if}

			{#if thread.pinned && !isWorking}
				<span class="rail-pin-mark" title="Pinned" aria-label="Pinned">
					<Icons name="pin" size={11} />
				</span>
			{/if}

			<span class="rail-time ws-tabular">
				{formatRelative(thread.updated_at, workspaceStore.nowMs)}
			</span>

			<span class="rail-row-actions rail-menu-anchor">
				<button
					type="button"
					class="rail-micro-btn ws-interactive"
					title="Thread actions"
					aria-label="Thread actions"
					aria-haspopup="menu"
					aria-expanded={isMenuOpen}
					onclick={(e) => {
						e.stopPropagation();
						groupMenuOpen = false;
						openMachineMenu = null;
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
								<span>{thread.settled ? 'Reopen' : 'Mark done'}</span>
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
				title="Refresh machines & threads"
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
				title="Search workspace (⌘K)"
				aria-label="Search workspace"
				onclick={() => {
					workspaceStore.paletteOpen = true;
				}}
			>
				<Icons name="search" size={13} />
				<span class="rail-search-kbd">⌘K</span>
			</button>
		</div>
	</div>

	<div class="rail-utility">
		<button
			type="button"
			class="rail-new-thread ws-interactive"
			title="New thread (⌥⇧N)"
			onclick={() => handleNewThread()}
		>
			<Icons name="plus" size={13} />
			<span>New thread</span>
		</button>

		<div class="rail-group-anchor">
			<button
				type="button"
				class="rail-group-btn ws-interactive"
				aria-haspopup="menu"
				aria-expanded={groupMenuOpen}
				title="Change grouping"
				onclick={() => {
					openMachineMenu = null;
					openThreadMenu = null;
					groupMenuOpen = !groupMenuOpen;
				}}
			>
				<span>{workspaceStore.railGroupMode === 'machine' ? 'By machine' : 'Recent'}</span>
				<Icons name="chevron-down" size={11} />
			</button>

			{#if groupMenuOpen}
				<div class="rail-pop rail-pop--right" role="menu" aria-label="Group threads">
					<button
						type="button"
						role="menuitemradio"
						aria-checked={workspaceStore.railGroupMode === 'machine'}
						class="rail-pop-item ws-interactive"
						onclick={() => {
							workspaceStore.railGroupMode = 'machine';
							groupMenuOpen = false;
						}}
					>
						<span>By machine</span>
						{#if workspaceStore.railGroupMode === 'machine'}
							<span class="rail-pop-check"><Icons name="check" size={12} /></span>
						{/if}
					</button>
					<button
						type="button"
						role="menuitemradio"
						aria-checked={workspaceStore.railGroupMode === 'recent'}
						class="rail-pop-item ws-interactive"
						onclick={() => {
							workspaceStore.railGroupMode = 'recent';
							groupMenuOpen = false;
						}}
					>
						<span>Recent</span>
						{#if workspaceStore.railGroupMode === 'recent'}
							<span class="rail-pop-check"><Icons name="check" size={12} /></span>
						{/if}
					</button>
				</div>
			{/if}
		</div>
	</div>

	<div class="rail-body ws-scroll">
		{#if needsYouTotal > 0}
			<section class="rail-section rail-section--needs">
				<div class="rail-sec-head">
					<span class="rail-sec-label">
						<span>Needs you</span>
					</span>
					<span class="rail-sec-count rail-sec-count--warn ws-tabular">
						{needsYouTotal}
					</span>
				</div>
				{#each needsYouThreads as thread (thread.machine + ':' + thread.id)}
					{@const active =
						thread.id === workspaceStore.activeThreadId && !workspaceStore.draftNewThread}
					<div
						class="rail-needs-row ws-interactive"
						class:is-active={active}
						role="button"
						tabindex="0"
						onclick={() => handleSelectThread(thread)}
						onkeydown={(e) => {
							if (e.key === 'Enter' || e.key === ' ') {
								e.preventDefault();
								handleSelectThread(thread);
							}
						}}
					>
						<div class="rail-needs-top">
							<span class="ws-dot-warn" aria-hidden="true"></span>
							<span class="rail-needs-title" title={thread.title}>
								{thread.title || 'Untitled thread'}
							</span>
							<span class="rail-time ws-tabular">
								{formatRelative(thread.updated_at, workspaceStore.nowMs)}
							</span>
						</div>
						<div class="rail-needs-sub">
							<span class="ws-mono">{thread.machine}</span>
							<span aria-hidden="true">·</span>
							<span class="rail-needs-action">{approvalSummaryForThread(thread)}</span>
						</div>
					</div>
				{/each}
				{#each orphanApprovals as apr (apr.id)}
					{@const active =
						apr.machine === workspaceStore.activeMachineSlug &&
						workspaceStore.inspectorMode === 'machine' &&
						workspaceStore.machineInspectorTab === 'access'}
					{@const title = approvalRowTitle(apr)}
					<div
						class="rail-needs-row ws-interactive"
						class:is-active={active}
						role="button"
						tabindex="0"
						onclick={() => handleOpenApproval(apr)}
						onkeydown={(e) => {
							if (e.key === 'Enter' || e.key === ' ') {
								e.preventDefault();
								handleOpenApproval(apr);
							}
						}}
					>
						<div class="rail-needs-top">
							<span class="ws-dot-warn" aria-hidden="true"></span>
							<span class="rail-needs-title" title={title}>{title}</span>
							<span class="rail-time ws-tabular">
								{formatRelative(apr.created_at, workspaceStore.nowMs)}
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

{#snippet machineGroup(machine: Machine)}
	{@const frozen = isMachineFrozen(machine)}
	{@const paused = isMachinePaused(machine)}
	{@const stopped = isMachineStopped(machine)}
	{@const stateTag = nonRunningLabel(machine)}
	{@const collapsed = workspaceStore.isMachineCollapsed(machine.slug)}
	{@const mSlice = visibleThreadsForMachine(machine.slug)}
	{@const isMenuOpen = openMachineMenu === machine.slug}
	{@const hasPending = machineHasPendingApproval(machine)}
	{@const showMachinePendingDot = hasPending && collapsed && !machineSurfacedInNeedsYou(machine.slug)}
	{@const isAwakeRunning = machine.state === 'running' && !frozen && !paused}
	{@const hasLifecycleMenu =
		frozen || paused || stopped || (isAwakeRunning && !machine.is_local)}
	<section class="rail-machine-group">
		<div
			class="rail-machine-head ws-interactive"
			class:has-menu-open={isMenuOpen}
			class:is-stopped={stopped}
			role="button"
			tabindex="0"
			aria-expanded={mSlice.totalCount > 0 ? !collapsed : undefined}
			onclick={() => handleMachineHeaderClick(machine, mSlice.totalCount)}
			onkeydown={(e) => {
				if (e.key === 'Enter' || e.key === ' ') {
					e.preventDefault();
					handleMachineHeaderClick(machine, mSlice.totalCount);
				}
			}}
		>
			<span class="rail-chev" aria-hidden="true">
				{#if mSlice.totalCount > 0}
					<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
				{/if}
			</span>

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

			{#if frozen}
				<span class="rail-machine-name is-muted">{machine.slug}</span>
			{:else}
				<span class="rail-machine-name" class:is-muted={paused || stopped}>{machine.slug}</span>
			{/if}

			{#if showMachinePendingDot}
				<span
					class="rail-dot-needs rail-machine-needs"
					title="Needs approval"
					aria-hidden="true"
				></span>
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
						groupMenuOpen = false;
						openThreadMenu = null;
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
		</div>

		{#if !collapsed && mSlice.totalCount > 0}
			<div class="rail-machine-threads">
				{#each mSlice.visible as thread (thread.id)}
					{@render threadRow(thread, { indented: true, showMachineTag: false })}
				{/each}
				{#if mSlice.hiddenCount > 0 || showMoreMachines[machine.slug]}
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

		{#if workspaceStore.railGroupMode === 'machine'}
			{#if activeMachines.length > 0}
				<div class="rail-machines">
					{#each activeMachines as machine (machine.slug)}
						{@render machineGroup(machine)}
					{/each}
				</div>
			{/if}

			{#if stoppedMachines.length > 0}
				<section class="rail-section rail-section--done rail-section--stopped">
					<button
						type="button"
						class="rail-done-toggle ws-interactive"
						aria-expanded={stoppedOpen}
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
		{:else}
			{#if nonNeedsOpenThreads.length > 0}
				<section class="rail-section">
					<div class="rail-sec-head">
						<span class="rail-sec-label">Recent</span>
					</div>
					{#each visibleRecentThreads as thread (thread.machine + ':' + thread.id)}
						{@render threadRow(thread, { indented: false, showMachineTag: true })}
					{/each}
					{#if hiddenRecentCount > 0 || recentExpanded}
						<button
							type="button"
							class="rail-show-more ws-interactive"
							onclick={() => {
								recentExpanded = !recentExpanded;
							}}
						>
							{recentExpanded ? 'Show fewer' : `Show ${hiddenRecentCount} more`}
						</button>
					{/if}
				</section>
			{:else if needsYouTotal === 0}
				<div class="rail-empty">
					<p>No active threads</p>
				</div>
			{/if}
		{/if}

		{#if settledThreads.length > 0}
			<section class="rail-section rail-section--done">
				<button
					type="button"
					class="rail-done-toggle ws-interactive"
					aria-expanded={settledExpanded}
					onclick={() => {
						settledExpanded = !settledExpanded;
					}}
				>
					<span class="rail-chev" aria-hidden="true">
						<Icons name={settledExpanded ? 'chevron-down' : 'chevron-right'} size={11} />
					</span>
					<span>Done</span>
					<span class="rail-sec-count ws-tabular">{settledThreads.length}</span>
				</button>
				{#if settledExpanded}
					{#each settledThreads as thread (thread.machine + ':' + thread.id)}
						{@render threadRow(thread, { indented: false, showMachineTag: true })}
					{/each}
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
		color: var(--ws-ink-quiet);
		opacity: 0.62;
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

	/* 40px utility row */
	.rail-utility {
		display: flex;
		align-items: center;
		gap: 6px;
		height: 44px;
		padding: 4px 10px 0;
		flex: none;
	}

	.rail-new-thread {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		flex: 1;
		min-width: 0;
		height: 30px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.rail-new-thread:hover {
		border-color: var(--ws-border-hover);
	}

	.rail-group-anchor {
		position: relative;
		flex: none;
	}

	.rail-group-btn {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 30px;
		padding: 0 8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.rail-group-btn:hover {
		background: var(--ws-hover-rail);
		color: var(--ws-ink);
	}

	/* Scroll body */
	.rail-body {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		overflow-x: hidden;
		padding: 8px 8px 16px;
	}

	.rail-section {
		margin-bottom: 16px;
	}

	.rail-section--needs {
		margin-bottom: 18px;
	}

	.rail-section--done {
		margin-top: 14px;
		margin-bottom: 0;
	}

	.rail-sec-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 2px 8px 6px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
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

	/* Pinned 2-line Needs You rows */
	.rail-needs-row {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 8px 10px;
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
		padding-left: 14px;
		min-width: 0;
		font-size: var(--ws-text-sm);
		line-height: 16px;
		color: var(--ws-ink-2);
	}

	.rail-needs-action {
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* Collapsible Machine Groups */
	.rail-machines {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.rail-machines--stopped {
		gap: 2px;
		margin-top: 2px;
	}

	.rail-section--stopped {
		margin-top: 12px;
	}

	.rail-machine-group {
		display: flex;
		flex-direction: column;
	}

	.rail-machine-head {
		position: relative;
		display: flex;
		align-items: center;
		gap: 6px;
		height: 30px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		cursor: pointer;
	}
	.rail-machine-head:hover,
	.rail-machine-head.has-menu-open {
		background: var(--ws-hover-rail);
	}

	.rail-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 12px;
		min-width: 12px;
		height: 12px;
		color: var(--ws-ink-muted);
		flex: none;
	}

	.rail-machine-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 12px;
		height: 12px;
		flex: none;
	}

	.rail-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 12px;
		height: 12px;
		flex: none;
	}

	.rail-dot-needs {
		display: inline-block;
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--hk-warn-dot);
		flex: none;
	}

	.rail-ice {
		display: inline-flex;
		color: var(--ws-ink-2);
	}

	.rail-trig {
		color: var(--ws-ink-3);
	}

	.rail-machine-name {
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

	.rail-machine-count {
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		padding: 0 2px;
	}

	.rail-machine-actions {
		display: none;
		align-items: center;
		gap: 1px;
		flex: none;
	}

	.rail-machine-head:hover .rail-machine-state:not(.is-resting-tag),
	.rail-machine-head:hover .rail-machine-count,
	.rail-machine-head:hover .rail-machine-needs,
	.rail-machine-head:focus-within .rail-machine-state:not(.is-resting-tag),
	.rail-machine-head:focus-within .rail-machine-count,
	.rail-machine-head:focus-within .rail-machine-needs,
	.rail-machine-head.has-menu-open .rail-machine-state:not(.is-resting-tag),
	.rail-machine-head.has-menu-open .rail-machine-count,
	.rail-machine-head.has-menu-open .rail-machine-needs {
		display: none;
	}

	.rail-thread.is-resting .rail-thread-title {
		color: var(--ws-ink-2);
	}
	.rail-thread.is-resting:hover .rail-thread-title,
	.rail-thread.is-resting.is-active .rail-thread-title {
		color: var(--ws-ink);
	}

	.rail-machine-head:hover .rail-machine-actions,
	.rail-machine-head:focus-within .rail-machine-actions,
	.rail-machine-head.has-menu-open .rail-machine-actions {
		display: inline-flex;
	}

	.rail-machine-threads {
		display: flex;
		flex-direction: column;
		gap: 1px;
		margin-top: 2px;
	}

	/* Single-line 30px Thread Rows */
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
		padding-left: 24px;
	}
	.rail-thread:hover,
	.rail-thread.has-menu-open {
		background: var(--ws-hover-rail);
	}
	.rail-thread.is-active {
		background: var(--ws-selected-rail-bg);
		box-shadow: var(--ws-selected-rail-shadow);
	}
	.rail-thread.is-settled {
		opacity: 0.68;
	}

	.rail-thread-title {
		flex: 1;
		min-width: 0;
		font-size: var(--ws-text-sm);
		line-height: 17px;
		font-weight: 400;
		color: var(--ws-ink-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.rail-thread:hover .rail-thread-title,
	.rail-thread.is-active .rail-thread-title {
		color: var(--ws-ink);
	}
	.rail-thread.is-active .rail-thread-title {
		font-weight: 500;
	}

	.rail-inline-machine {
		flex: none;
		max-width: 72px;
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
		margin-left: 2px;
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--ws-ink-3);
	}

	.rail-row-actions {
		display: none;
		align-items: center;
		flex: none;
	}

	.rail-thread:hover .rail-time,
	.rail-thread:hover .rail-pin-mark,
	.rail-thread:hover .rail-inline-machine,
	.rail-thread:focus-within .rail-time,
	.rail-thread:focus-within .rail-pin-mark,
	.rail-thread:focus-within .rail-inline-machine,
	.rail-thread.has-menu-open .rail-time,
	.rail-thread.has-menu-open .rail-pin-mark,
	.rail-thread.has-menu-open .rail-inline-machine {
		display: none;
	}
	.rail-thread:hover .rail-row-actions,
	.rail-thread:focus-within .rail-row-actions,
	.rail-thread.has-menu-open .rail-row-actions {
		display: inline-flex;
	}

	.rail-rename-input {
		flex: 1;
		min-width: 0;
		height: 24px;
		padding: 0 6px;
		border: 1px solid var(--ws-accent);
		border-radius: 4px;
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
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

	.rail-menu-anchor {
		position: relative;
	}

	.rail-pop {
		position: absolute;
		top: calc(100% + 4px);
		right: 0;
		min-width: 176px;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 60;
	}

	.rail-pop--right {
		min-width: 140px;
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
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}
	.rail-show-more--indented {
		padding-left: 24px;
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
		font-size: var(--ws-text-sm);
		font-weight: 500;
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
