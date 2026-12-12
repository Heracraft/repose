<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Machine, PendingApproval, ThreadSummary } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let busyApprovalId = $state<string | null>(null);
	let startingSlug = $state<string | null>(null);
	let doneExpanded = $state(false);
	let stoppedExpanded = $state(false);
	let recentExpanded = $state(false);
	let showMoreMachines = $state<Record<string, boolean>>({});
	let scrollEl = $state<HTMLElement | null>(null);
	let hasBottomOverflow = $state(false);

	const RECENT_CAP = 12;
	const MACHINE_THREAD_CAP = 2;

	function syncOverflow(): void {
		const el = scrollEl;
		if (!el) {
			hasBottomOverflow = false;
			return;
		}
		hasBottomOverflow = el.scrollHeight - el.clientHeight - el.scrollTop > 4;
	}

	let needsYouThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket === 'needs_you')
	);
	let activeThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket === 'active')
	);
	let recentThreads = $derived(
		workspaceStore.threads.filter((t) => !t.settled && t.bucket === 'ready')
	);
	let visibleRecent = $derived(
		recentExpanded ? recentThreads : recentThreads.slice(0, RECENT_CAP)
	);
	let hiddenRecentCount = $derived(Math.max(0, recentThreads.length - RECENT_CAP));
	let doneThreads = $derived(
		workspaceStore.threads.filter((t) => t.settled || t.bucket === 'settled')
	);

	let pendingApprovals = $derived(workspaceStore.allPendingApprovals);
	let orphanApprovals = $derived(workspaceStore.orphanApprovals);

	function approvalForThread(thread: ThreadSummary): PendingApproval | undefined {
		return pendingApprovals.find((a) => a.thread_id === thread.id && a.status === 'pending');
	}

	function machineBySlug(slug: string): Machine | undefined {
		return workspaceStore.machines.find((m) => m.slug === slug);
	}

	function isFrozen(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'frozen');
	}

	function isPaused(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'paused');
	}

	function isStopped(m?: Machine): boolean {
		return Boolean(m && (m.state === 'stopped' || m.state === 'destroyed'));
	}

	function machineSortRank(m: Machine): number {
		if (m.state === 'running' && !m.resting) return 0;
		if (m.state === 'error') return 1;
		if (!isStopped(m) && !isPaused(m) && !isFrozen(m)) return 2;
		if (isPaused(m) || isFrozen(m)) return 3;
		return 4;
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

	function machineHasPendingApproval(m: Machine): boolean {
		return (
			m.pending_approvals > 0 ||
			orphanApprovals.some((a) => a.machine === m.slug && a.status === 'pending')
		);
	}

	let splitMachines = $derived.by(() => {
		const active: Machine[] = [];
		const stopped: Machine[] = [];
		for (const m of workspaceStore.machines) {
			const isSelected = m.slug === workspaceStore.activeMachineSlug;
			const hasOpenThreads = threadsForMachine(m.slug).length > 0;
			if (!isStopped(m) || isSelected || machineHasPendingApproval(m) || hasOpenThreads) {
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

	function machineStateLabel(m: Machine): string {
		const wakingTier = workspaceStore.wakingTierFor(m.slug);
		if (wakingTier === 'frozen') return 'Thawing';
		if (wakingTier === 'paused') return 'Waking';
		if (wakingTier === 'stopped') return 'Starting';
		if (isFrozen(m)) return 'Frozen';
		if (isPaused(m)) return 'Paused';
		if (m.state === 'error') return 'Error';
		if (isStopped(m)) return 'Stopped';
		if (m.state !== 'running') return 'Starting';
		return '';
	}

	function startNewTaskForMachine(e: MouseEvent, slug: string): void {
		e.stopPropagation();
		workspaceStore.setMachineCollapsed(slug, false);
		workspaceStore.startDraftThread(slug);
		workspaceStore.mobileTab = 'chat';
	}

	function handleMachineHeaderTap(m: Machine, threadCount: number): void {
		if (threadCount === 0) {
			openMachine(m.slug);
			return;
		}
		workspaceStore.toggleMachineCollapsed(m.slug);
	}

	$effect(() => {
		const el = scrollEl;
		const _mode = workspaceStore.railGroupMode;
		const _len = workspaceStore.threads.length + workspaceStore.machines.length;
		const _stopped = stoppedExpanded;
		const _done = doneExpanded;
		void _mode;
		void _len;
		void _stopped;
		void _done;
		if (!el) return;
		requestAnimationFrame(syncOverflow);
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(syncOverflow);
		ro.observe(el);
		return () => ro.disconnect();
	});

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

	function openThread(thread: ThreadSummary): void {
		void workspaceStore.selectThread(thread.machine, thread.id);
		workspaceStore.mobileTab = 'chat';
	}

	function openMachine(slug: string): void {
		void workspaceStore.selectMachine(slug);
		workspaceStore.mobileTab = 'chat';
	}

	function startNewTask(): void {
		workspaceStore.startDraftThread();
		workspaceStore.mobileTab = 'chat';
	}

	function openNewMachine(): void {
		workspaceStore.newMachineModalOpen = true;
	}

	async function startStoppedMachine(e: MouseEvent, m: Machine): Promise<void> {
		e.stopPropagation();
		if (startingSlug) return;
		startingSlug = m.slug;
		try {
			await workspaceStore.runLifecycle(m.slug, 'start');
			toast.success(`${m.slug} started`);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : `Could not start ${m.slug}`);
		} finally {
			startingSlug = null;
		}
	}

	function formatDuration(sec?: number): string {
		if (!sec || sec <= 0) return '4h';
		const h = Math.round(sec / 3600);
		if (h >= 1) return `${h}h`;
		return `${Math.max(1, Math.round(sec / 60))}m`;
	}

	async function quickDecide(
		e: MouseEvent,
		approval: PendingApproval,
		decision: 'grant' | 'deny'
	): Promise<void> {
		e.stopPropagation();
		if (busyApprovalId) return;
		busyApprovalId = approval.id;
		try {
			await workspaceStore.decideApproval(
				approval.machine,
				approval.id,
				decision,
				approval.kind === 'connector_grant' ? (approval.duration_s ?? 14400) : undefined,
				approval.scope
			);
			toast.success(decision === 'grant' ? 'Allowed' : 'Denied');
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Approval request failed');
		} finally {
			busyApprovalId = null;
		}
	}
</script>

{#snippet machineGlyph(m?: Machine)}
	<span class="mob-m-glyph" aria-hidden="true">
		{#if isFrozen(m)}
			<span class="mob-m-ice"><Snowflake size={11} /></span>
		{:else if isPaused(m)}
			<span class="ws-dot-paused"></span>
		{:else if isStopped(m)}
			<span class="ws-dot-stopped"></span>
		{:else if m?.state === 'error'}
			<span class="ws-dot-err"></span>
		{:else}
			<span class="ws-dot-ok"></span>
		{/if}
	</span>
{/snippet}

<div class="mob-inbox-wrap" class:has-bottom-overflow={hasBottomOverflow}>
	<section
		class="mob-inbox ws-scroll"
		aria-label="Inbox"
		bind:this={scrollEl}
		onscroll={syncOverflow}
	>
		<div class="mob-inbox-bar">
			<button type="button" class="mob-new-machine ws-interactive" onclick={openNewMachine}>
				<span class="mob-new-machine-pill">
					<Icons name="plus" size={13} />
					<span>New machine</span>
				</span>
			</button>

			<div class="mob-bar-right">
				<div class="mob-group-seg" role="group" aria-label="Group threads">
					<button
						type="button"
						class="mob-seg-hit"
						aria-pressed={workspaceStore.railGroupMode === 'machine'}
						onclick={() => {
							workspaceStore.railGroupMode = 'machine';
						}}
					>
						<span
							class="mob-seg-pill ws-interactive"
							class:is-selected={workspaceStore.railGroupMode === 'machine'}
						>
							By machine
						</span>
					</button>
					<button
						type="button"
						class="mob-seg-hit"
						aria-pressed={workspaceStore.railGroupMode === 'recent'}
						onclick={() => {
							workspaceStore.railGroupMode = 'recent';
						}}
					>
						<span
							class="mob-seg-pill ws-interactive"
							class:is-selected={workspaceStore.railGroupMode === 'recent'}
						>
							Recent
						</span>
					</button>
				</div>

				<button
					type="button"
					class="mob-refresh-icon-btn ws-interactive"
					aria-label="Refresh machines and threads"
					title="Refresh"
					disabled={workspaceStore.refreshing}
					onclick={() => void workspaceStore.refreshAll(true)}
				>
					<span class:ws-spin={workspaceStore.refreshing} class="mob-refresh-icon">
						<Icons name="refresh" size={16} />
					</span>
				</button>
			</div>
		</div>

		<div class="mob-inbox-body">
			{#if needsYouThreads.length > 0 || orphanApprovals.length > 0}
				<section class="mob-section mob-section--inset">
					<div class="mob-sec-head">
						<span class="mob-sec-label">Needs you</span>
						<span class="mob-sec-count mob-sec-count--warn ws-tabular">
							{needsYouThreads.length + orphanApprovals.length}
						</span>
					</div>

					<div class="mob-cards">
						{#each needsYouThreads as thread (thread.machine + ':' + thread.id)}
							{@const apr = approvalForThread(thread)}
							<div
								class="mob-card mob-card--warn ws-interactive"
								role="button"
								tabindex="0"
								onclick={() => openThread(thread)}
								onkeydown={(e) => {
									if (e.key === 'Enter' || e.key === ' ') {
										e.preventDefault();
										openThread(thread);
									}
								}}
							>
								<div class="mob-card-row">
									<span class="mob-row-title-wrap">
										<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
									</span>
									<span class="mob-card-age ws-tabular">
										{formatRelative(thread.updated_at, workspaceStore.nowMs)}
									</span>
								</div>
								<div class="mob-card-sub">
									<span class="ws-mono mob-needs-slug">{thread.machine}</span>
									{#if apr}
										<span aria-hidden="true">·</span>
										<span class="mob-card-reason">
											{apr.connector
												? `Allow ${apr.connector}${apr.scope ? ` (${apr.scope})` : ''}`
												: apr.reason}
										</span>
									{:else if thread.status_line}
										<span aria-hidden="true">·</span>
										<span>{thread.status_line}</span>
									{/if}
								</div>
								{#if apr}
									<div class="mob-approve-bar">
										<button
											type="button"
											class="mob-act-btn mob-act-btn--ghost ws-interactive"
											disabled={busyApprovalId === apr.id}
											onclick={(e) => void quickDecide(e, apr, 'deny')}
										>
											Deny
										</button>
										{#if apr.kind === 'secret'}
											<a
												href={resolve('/questions')}
												class="mob-act-btn mob-act-btn--primary mob-act-link ws-interactive"
												onclick={(e) => e.stopPropagation()}
											>
												Enter secret ↗
											</a>
										{:else}
											<button
												type="button"
												class="mob-act-btn mob-act-btn--primary ws-interactive"
												disabled={busyApprovalId === apr.id}
												onclick={(e) => void quickDecide(e, apr, 'grant')}
											>
												{busyApprovalId === apr.id
													? 'Allowing…'
													: apr.kind === 'connector_grant'
														? `Allow ${formatDuration(apr.duration_s)}`
														: 'Approve'}
											</button>
										{/if}
									</div>
								{/if}
							</div>
						{/each}

						{#each orphanApprovals as apr (apr.id)}
							<div class="mob-card mob-card--warn">
								<div class="mob-card-row">
									<span class="mob-row-title-wrap">
										<span class="mob-card-title">
											{apr.kind === 'secret'
												? apr.connector
													? `Secret ${apr.connector}`
													: 'Secret requested'
												: apr.connector
													? `Allow ${apr.connector}`
													: 'Approval needed'}
										</span>
									</span>
									<span class="ws-mono mob-card-age">{apr.machine}</span>
								</div>
								{#if apr.reason}
									<div class="mob-card-sub">
										<span>{apr.reason}</span>
									</div>
								{/if}
								<div class="mob-approve-bar">
									<button
										type="button"
										class="mob-act-btn mob-act-btn--ghost ws-interactive"
										disabled={busyApprovalId === apr.id}
										onclick={(e) => void quickDecide(e, apr, 'deny')}
									>
										Deny
									</button>
									{#if apr.kind === 'secret'}
										<a
											href={resolve('/questions')}
											class="mob-act-btn mob-act-btn--primary mob-act-link ws-interactive"
										>
											Enter secret ↗
										</a>
									{:else}
										<button
											type="button"
											class="mob-act-btn mob-act-btn--primary ws-interactive"
											disabled={busyApprovalId === apr.id}
											onclick={(e) => void quickDecide(e, apr, 'grant')}
										>
											{busyApprovalId === apr.id
												? 'Allowing…'
												: apr.kind === 'connector_grant'
													? `Allow ${formatDuration(apr.duration_s)}`
													: 'Approve'}
										</button>
									{/if}
								</div>
							</div>
						{/each}
					</div>
				</section>
			{/if}

			{#if workspaceStore.railGroupMode === 'machine'}
				{#if activeMachines.length > 0}
					<section class="mob-section mob-section--machines">
						{#each activeMachines as m (m.slug)}
							{@const collapsed = workspaceStore.isMachineCollapsed(m.slug)}
							{@const mSlice = visibleThreadsForMachine(m.slug)}
							{@const stateLabel = machineStateLabel(m)}
							{@const muted = isFrozen(m) || isPaused(m) || isStopped(m)}
							<div class="mob-machine-group">
								<div class="mob-machine-head">
									<button
										type="button"
										class="mob-machine-head-btn ws-interactive"
										aria-expanded={mSlice.totalCount > 0 ? !collapsed : undefined}
										onclick={() => handleMachineHeaderTap(m, mSlice.totalCount)}
									>
										<span class="mob-m-chev" aria-hidden="true">
											{#if mSlice.totalCount > 0}
												<Icons name={collapsed ? 'chevron-right' : 'chevron-down'} size={12} />
											{/if}
										</span>
										{@render machineGlyph(m)}
										<span class="mob-machine-slug ws-mono" class:is-muted={muted}>{m.slug}</span>
										{#if stateLabel}
											<span class="mob-machine-state" class:is-err={m.state === 'error'}>
												{stateLabel}
											</span>
										{/if}
										{#if collapsed && mSlice.totalCount > 0}
											<span class="mob-sec-count ws-tabular">{mSlice.totalCount}</span>
										{/if}
									</button>
									<button
										type="button"
										class="mob-machine-add ws-interactive"
										aria-label={`New thread in ${m.slug}`}
										title={`New thread in ${m.slug}`}
										onclick={(e) => startNewTaskForMachine(e, m.slug)}
									>
										<Icons name="plus" size={15} />
									</button>
								</div>

								{#if !collapsed && mSlice.totalCount > 0}
									<div class="mob-machine-threads">
										{#each mSlice.visible as thread (thread.id)}
											{@const isSelected =
												thread.id === workspaceStore.activeThreadId &&
												thread.machine === workspaceStore.activeMachineSlug &&
												!workspaceStore.draftNewThread}
											{@const isResting = workspaceStore.isThreadCachedResting(thread)}
											{@const isWorking = !isResting && !thread.settled && thread.status === 'working'}
											<button
												type="button"
												class="mob-row mob-row--compact ws-interactive"
												class:is-selected={isSelected}
												class:is-resting={isResting}
												onclick={() => openThread(thread)}
											>
												<span class="mob-row-title-wrap">
													{#if isWorking}
														<span class="ws-arc-spinner" aria-hidden="true"></span>
													{:else if thread.trigger_origin}
														<span class="mob-trig-icon" aria-hidden="true">
															<Icons
																name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'}
																size={13}
															/>
														</span>
													{/if}
													<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
												</span>
												<span class="mob-card-age ws-tabular">
													{formatRelative(thread.updated_at, workspaceStore.nowMs)}
												</span>
											</button>
										{/each}
										{#if mSlice.hiddenCount > 0 || showMoreMachines[m.slug]}
											<button
												type="button"
												class="mob-more mob-more--indented ws-interactive"
												onclick={() => {
													showMoreMachines = {
														...showMoreMachines,
														[m.slug]: !showMoreMachines[m.slug]
													};
												}}
											>
												{showMoreMachines[m.slug]
													? 'Show fewer'
													: `Show ${mSlice.hiddenCount} more`}
											</button>
										{/if}
									</div>
								{/if}
							</div>
						{/each}
					</section>
				{:else if needsYouThreads.length === 0 && orphanApprovals.length === 0}
					<div class="mob-empty">
						<p>Nothing waiting on you.</p>
						<button type="button" class="mob-new-btn ws-interactive" onclick={startNewTask}>
							<Icons name="plus" size={15} />
							<span>New thread</span>
						</button>
					</div>
				{/if}
			{:else}
				{#if activeThreads.length > 0}
					<section class="mob-section">
						<div class="mob-sec-head mob-sec-head--flush">
							<span class="mob-sec-label">Active</span>
							<span class="mob-sec-count ws-tabular">{activeThreads.length}</span>
						</div>
						<div class="mob-list">
							{#each activeThreads as thread (thread.machine + ':' + thread.id)}
								{@const m = machineBySlug(thread.machine)}
								{@const isSelected =
									thread.id === workspaceStore.activeThreadId && !workspaceStore.draftNewThread}
								<button
									type="button"
									class="mob-row ws-interactive"
									class:is-selected={isSelected}
									onclick={() => openThread(thread)}
								>
									<div class="mob-card-row">
										<span class="mob-row-title-wrap">
											<span class="ws-arc-spinner" aria-hidden="true"></span>
											<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
										</span>
										<span class="mob-card-age ws-tabular">
											{formatRelative(thread.updated_at, workspaceStore.nowMs)}
										</span>
									</div>
									<div class="mob-card-sub">
										<span class="mob-machine-tag">
											{@render machineGlyph(m)}
											<span class="ws-mono">{thread.machine}</span>
										</span>
										<span aria-hidden="true">·</span>
										<span>Working</span>
									</div>
								</button>
							{/each}
						</div>
					</section>
				{/if}

				{#if recentThreads.length > 0}
					<section class="mob-section">
						<div class="mob-sec-head mob-sec-head--flush">
							<span class="mob-sec-label">Recent</span>
						</div>
						<div class="mob-list">
							{#each visibleRecent as thread (thread.machine + ':' + thread.id)}
								{@const m = machineBySlug(thread.machine)}
								{@const frozen = isFrozen(m)}
								{@const paused = isPaused(m)}
								{@const isSelected =
									thread.id === workspaceStore.activeThreadId &&
									thread.machine === workspaceStore.activeMachineSlug &&
									!workspaceStore.draftNewThread}
								<button
									type="button"
									class="mob-row ws-interactive"
									class:is-selected={isSelected}
									onclick={() => openThread(thread)}
								>
									<div class="mob-card-row">
										<span class="mob-row-title-wrap">
											{#if thread.trigger_origin}
												<span class="mob-trig-icon" aria-hidden="true">
													<Icons
														name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'}
														size={13}
													/>
												</span>
											{/if}
											<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
										</span>
										<span class="mob-card-age ws-tabular">
											{formatRelative(thread.updated_at, workspaceStore.nowMs)}
										</span>
									</div>
									<div class="mob-card-sub">
										<span class="mob-machine-tag">
											{@render machineGlyph(m)}
											<span class="ws-mono">{thread.machine}</span>
										</span>
										{#if frozen}
											<span aria-hidden="true">·</span>
											<span class="mob-asleep">Frozen</span>
										{:else if paused}
											<span aria-hidden="true">·</span>
											<span class="mob-asleep">Paused</span>
										{:else if thread.branch && thread.branch !== 'main' && thread.branch !== 'master'}
											<span aria-hidden="true">·</span>
											<span class="mob-branch ws-mono">{thread.branch}</span>
										{/if}
									</div>
								</button>
							{/each}
						</div>
						{#if hiddenRecentCount > 0}
							<button
								type="button"
								class="mob-more ws-interactive"
								onclick={() => {
									recentExpanded = !recentExpanded;
								}}
							>
								{recentExpanded ? 'Show fewer' : `Show ${hiddenRecentCount} more`}
							</button>
						{/if}
					</section>
				{/if}

				{#if needsYouThreads.length === 0 && activeThreads.length === 0 && recentThreads.length === 0}
					<div class="mob-empty">
						<p>Nothing waiting on you.</p>
						<button type="button" class="mob-new-btn ws-interactive" onclick={startNewTask}>
							<Icons name="plus" size={15} />
							<span>New thread</span>
						</button>
					</div>
				{/if}
			{/if}

			{#if stoppedMachines.length > 0}
				<section class="mob-section mob-section--disclosure">
					<button
						type="button"
						class="mob-done-toggle ws-interactive"
						aria-expanded={stoppedExpanded}
						onclick={() => {
							stoppedExpanded = !stoppedExpanded;
						}}
					>
						<span class="mob-m-chev" aria-hidden="true">
							<Icons name={stoppedExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
						</span>
						<span>Stopped</span>
						<span class="mob-sec-count ws-tabular">{stoppedMachines.length}</span>
					</button>
					{#if stoppedExpanded}
						<div class="mob-list">
							{#each stoppedMachines as m (m.slug)}
								<div
									class="mob-row mob-row--machine ws-interactive"
									role="button"
									tabindex="0"
									onclick={() => openMachine(m.slug)}
									onkeydown={(e) => {
										if (e.key === 'Enter' || e.key === ' ') {
											e.preventDefault();
											openMachine(m.slug);
										}
									}}
								>
									<div class="mob-machine-left">
										<div class="mob-machine-head-row">
											{@render machineGlyph(m)}
											<span class="mob-card-title ws-mono">{m.slug}</span>
										</div>
										<div class="mob-card-sub">
											<span>Stopped</span>
											{#if m.size}
												<span aria-hidden="true">·</span>
												<span class="ws-mono">{m.size}</span>
											{/if}
										</div>
									</div>
									<button
										type="button"
										class="mob-start-btn ws-interactive"
										disabled={startingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)}
										onclick={(e) => void startStoppedMachine(e, m)}
									>
										<span class="mob-start-pill">
											{startingSlug === m.slug || workspaceStore.isMachineWaking(m.slug)
												? 'Starting…'
												: 'Start'}
										</span>
									</button>
								</div>
							{/each}
						</div>
					{/if}
				</section>
			{/if}

			{#if doneThreads.length > 0}
				<section class="mob-section mob-section--disclosure">
					<button
						type="button"
						class="mob-done-toggle ws-interactive"
						aria-expanded={doneExpanded}
						onclick={() => {
							doneExpanded = !doneExpanded;
						}}
					>
						<span class="mob-m-chev" aria-hidden="true">
							<Icons name={doneExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
						</span>
						<span>Done</span>
						<span class="mob-sec-count ws-tabular">{doneThreads.length}</span>
					</button>
					{#if doneExpanded}
						<div class="mob-list">
							{#each doneThreads as thread (thread.machine + ':' + thread.id)}
								{@const m = machineBySlug(thread.machine)}
								<button
									type="button"
									class="mob-row mob-row--done ws-interactive"
									onclick={() => openThread(thread)}
								>
									<div class="mob-card-row">
										<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
										<span class="mob-card-age ws-tabular">
											{formatRelative(thread.updated_at, workspaceStore.nowMs)}
										</span>
									</div>
									<div class="mob-card-sub">
										<span class="mob-machine-tag">
											{@render machineGlyph(m)}
											<span class="ws-mono">{thread.machine}</span>
										</span>
									</div>
								</button>
							{/each}
						</div>
					{/if}
				</section>
			{/if}
		</div>
	</section>
</div>

<style>
	.mob-inbox-wrap {
		position: relative;
		display: flex;
		flex-direction: column;
		flex: 1;
		min-height: 0;
		overflow: hidden;
		background: var(--ws-canvas-bg);
	}

	.mob-inbox-wrap.has-bottom-overflow::after {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 16px;
		pointer-events: none;
		background: linear-gradient(to top, var(--ws-canvas-bg), transparent);
		z-index: 4;
	}

	.mob-inbox {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		background: var(--ws-canvas-bg);
	}

	.mob-inbox-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		height: 44px;
		padding: 0 4px 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.mob-bar-right {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		flex: none;
	}

	.mob-new-machine {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		height: 44px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		cursor: pointer;
		flex: none;
	}

	.mob-new-machine-pill {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 30px;
		padding: 0 9px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		transition: background-color var(--ws-dur-hover) var(--ws-ease);
	}
	.mob-new-machine:active .mob-new-machine-pill,
	.mob-new-machine:hover .mob-new-machine-pill {
		background: var(--ws-hover-canvas);
	}

	/* Compact By machine | Recent segmented toggle with 44px touch height & 30px visual pill */
	.mob-group-seg {
		position: relative;
		display: inline-flex;
		align-items: center;
		height: 44px;
		padding: 0 2px;
		flex: none;
	}
	.mob-group-seg::before {
		content: '';
		position: absolute;
		left: 0;
		right: 0;
		top: 7px;
		bottom: 7px;
		border-radius: 7px;
		background: var(--ws-seg-track-bg);
		box-shadow: inset 0 0 0 1px var(--ws-border-soft);
		pointer-events: none;
	}

	.mob-seg-hit {
		position: relative;
		z-index: 1;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		height: 44px;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		cursor: pointer;
	}

	.mob-seg-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 8px;
		border-radius: 5px;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
	}
	.mob-seg-pill.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		font-weight: 600;
		box-shadow: var(--ws-seg-shadow);
	}

	.mob-refresh-icon-btn {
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
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}
	.mob-refresh-icon-btn:hover:not(:disabled),
	.mob-refresh-icon-btn:active:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.mob-refresh-icon-btn:disabled {
		opacity: 0.55;
		cursor: default;
	}
	.mob-refresh-icon {
		display: inline-flex;
	}

	.mob-inbox-body {
		display: flex;
		flex-direction: column;
		gap: 14px;
		padding: 12px 0 28px;
	}

	.mob-section {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.mob-section--inset {
		padding: 0 14px;
	}

	.mob-section--machines {
		gap: 0;
		border-top: 1px solid var(--ws-border-soft);
	}

	.mob-section--disclosure {
		gap: 4px;
	}

	.mob-machine-group {
		display: flex;
		flex-direction: column;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.mob-machine-head {
		display: flex;
		align-items: center;
		min-height: 44px;
		padding: 0 4px 0 12px;
		background: var(--ws-canvas-bg);
	}

	.mob-machine-head-btn {
		display: flex;
		align-items: center;
		gap: 7px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 44px;
		padding: 0 4px;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}

	.mob-m-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 12px;
		min-width: 12px;
		color: var(--ws-ink-muted);
		flex: none;
	}

	.mob-machine-slug {
		flex: 1 1 auto;
		min-width: 0;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.mob-machine-slug.is-muted {
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.mob-machine-state {
		flex: none;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}
	.mob-machine-state.is-err {
		color: var(--hk-err);
	}

	.mob-machine-add {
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
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	.mob-machine-add:hover,
	.mob-machine-add:active {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.mob-machine-threads {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--ws-border-soft);
	}

	.mob-sec-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 0 2px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.mob-sec-head--flush {
		padding: 0 16px;
	}

	.mob-sec-label {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.mob-sec-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	.mob-sec-count--warn {
		color: var(--hk-warn);
		font-weight: 600;
	}

	.mob-cards {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	/* Single-surface hairline list */
	.mob-list {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--ws-border-soft);
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.mob-card {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 12px 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		cursor: pointer;
	}

	.mob-card--warn {
		padding: 12px 14px 12px 18px;
		border-color: var(--ws-approval-border);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
	}
	.mob-card--warn::before {
		content: '';
		position: absolute;
		left: 6px;
		top: 10px;
		bottom: 10px;
		width: 2px;
		border-radius: 2px;
		background: var(--hk-warn-dot);
	}

	.mob-needs-slug {
		color: var(--ws-ink-2);
		flex: none;
	}

	.mob-row {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 4px;
		width: 100%;
		min-height: 58px;
		padding: 12px 16px;
		border: 0;
		border-bottom: 1px solid var(--ws-border-soft);
		border-radius: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-row--compact {
		flex-direction: row;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-height: 44px;
		padding: 0 16px 0 35px;
	}
	.mob-row--compact .mob-card-title {
		font-size: var(--ws-text-md);
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.mob-row--compact.is-selected .mob-card-title,
	.mob-row--compact:active .mob-card-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.mob-row--compact.is-resting .mob-card-title {
		color: var(--ws-ink-2);
	}
	.mob-row:last-child {
		border-bottom: 0;
	}
	.mob-row:active,
	.mob-row:hover {
		background: var(--ws-hover-canvas);
	}
	.mob-row.is-selected {
		background: var(--ws-hover-canvas);
	}
	.mob-row--done {
		opacity: 0.72;
	}

	.mob-row--machine {
		flex-direction: row;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
	}

	.mob-machine-left {
		display: flex;
		flex-direction: column;
		gap: 3px;
		min-width: 0;
		flex: 1;
	}

	.mob-machine-head-row {
		display: flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
	}

	.mob-start-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		min-width: 44px;
		padding: 0;
		border: 0;
		background: transparent;
		font: inherit;
		cursor: pointer;
		flex: none;
	}
	.mob-start-btn:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.mob-start-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
	}

	.mob-card-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-width: 0;
	}

	.mob-row-title-wrap {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		flex: 1;
	}

	.mob-trig-icon {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}

	.mob-card-title {
		font-size: var(--ws-text-base);
		line-height: 1.35;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-card-age {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		flex: none;
	}

	.mob-card-sub {
		display: flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		min-width: 0;
	}

	.mob-machine-tag {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		flex: none;
	}

	.mob-m-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 11px;
		height: 11px;
		flex: none;
	}

	.mob-m-ice {
		display: inline-flex;
		color: var(--ws-ink-2);
	}

	.mob-branch {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mob-card-reason {
		color: var(--ws-ink-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-asleep {
		color: var(--ws-ink-3);
	}

	.mob-approve-bar {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 8px;
		padding-top: 4px;
	}

	.mob-act-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		min-width: 44px;
		height: 44px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 600;
		cursor: pointer;
	}

	.mob-act-btn--ghost {
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink-2);
		font-weight: 500;
	}
	.mob-act-btn--ghost:hover:not(:disabled),
	.mob-act-btn--ghost:active:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.mob-act-btn--primary {
		border: 1px solid transparent;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.mob-act-link {
		text-decoration: none;
	}
	.mob-act-btn:disabled {
		opacity: 0.6;
		cursor: progress;
	}

	.mob-more,
	.mob-done-toggle {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		width: 100%;
		min-height: 44px;
		height: 44px;
		padding: 0 16px;
		border: 0;
		border-radius: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		text-align: left;
	}
	.mob-more--indented {
		padding-left: 35px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-sm);
	}
	.mob-done-toggle .mob-sec-count {
		margin-left: auto;
	}

	.mob-new-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 44px;
		padding: 0 14px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}

	.mob-empty {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 12px;
		padding: 40px 16px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-base);
	}
	.mob-empty p {
		margin: 0;
	}
</style>
