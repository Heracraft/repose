<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import Snowflake from '$lib/components/Snowflake.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Machine, PendingApproval, ThreadSummary } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let busyApprovalId = $state<string | null>(null);
	let doneExpanded = $state(false);
	let recentExpanded = $state(false);

	const RECENT_CAP = 12;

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

	function approvalForThread(thread: ThreadSummary): PendingApproval | undefined {
		return pendingApprovals.find((a) => a.thread_id === thread.id && a.status === 'pending');
	}

	function machineBySlug(slug: string): Machine | undefined {
		return workspaceStore.machines.find((m) => m.slug === slug);
	}

	function isFrozen(m?: Machine): boolean {
		return Boolean(m && m.state === 'running' && m.resting?.tier === 'frozen');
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

	function openThread(thread: ThreadSummary): void {
		void workspaceStore.selectThread(thread.machine, thread.id);
		workspaceStore.mobileTab = 'chat';
	}

	function startNewTask(): void {
		workspaceStore.startDraftThread();
		workspaceStore.mobileTab = 'chat';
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

	// Approvals that don't have a matching thread in needsYouThreads
	let orphanApprovals = $derived(workspaceStore.orphanApprovals);
</script>

<section class="mob-inbox ws-scroll" aria-label="Inbox">
	<div class="mob-inbox-inner">
		<div class="mob-inbox-top">
			<button
				type="button"
				class="mob-refresh-btn ws-interactive"
				disabled={workspaceStore.refreshing}
				onclick={() => void workspaceStore.refreshAll(true)}
			>
				<span class:ws-spin={workspaceStore.refreshing} class="mob-refresh-icon">
					<Icons name="refresh" size={14} />
				</span>
				<span>{workspaceStore.refreshing ? 'Refreshing…' : 'Refresh'}</span>
			</button>
		</div>

		{#if needsYouThreads.length > 0 || orphanApprovals.length > 0}
			<section class="mob-section">
				<div class="mob-sec-head">
					<span class="mob-sec-label">
						<span class="ws-dot-warn" aria-hidden="true"></span>
						<span>Needs you</span>
					</span>
					<span class="mob-sec-count ws-tabular">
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
								<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
								<span class="mob-card-age ws-tabular">
									{formatRelative(thread.updated_at, workspaceStore.nowMs)}
								</span>
							</div>
							<div class="mob-card-sub">
								<span class="ws-mono">{thread.machine}</span>
								{#if apr}
									<span>·</span>
									<span class="mob-card-reason">
										{apr.connector
											? `Allow ${apr.connector}${apr.scope ? ` (${apr.scope})` : ''}`
											: apr.reason}
									</span>
								{:else if thread.status_line}
									<span>·</span>
									<span>{thread.status_line}</span>
								{/if}
							</div>
							{#if apr}
								<div class="mob-approve-bar">
									<button
										type="button"
										class="mob-act-btn mob-act-btn--secondary ws-interactive"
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
								<span class="mob-card-title">
									{apr.kind === 'secret'
										? apr.connector
											? `Secret ${apr.connector}`
											: 'Secret requested'
										: apr.connector
											? `Allow ${apr.connector}`
											: 'Approval needed'}
								</span>
								<span class="mob-card-age ws-mono">{apr.machine}</span>
							</div>
							{#if apr.reason}
								<div class="mob-card-sub">
									<span>{apr.reason}</span>
								</div>
							{/if}
							<div class="mob-approve-bar">
								<button
									type="button"
									class="mob-act-btn mob-act-btn--secondary ws-interactive"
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

		{#if activeThreads.length > 0}
			<section class="mob-section">
				<div class="mob-sec-head">
					<span class="mob-sec-label">
						<span class="ws-dot-active" aria-hidden="true"></span>
						<span>Active</span>
					</span>
					<span class="mob-sec-count ws-tabular">{activeThreads.length}</span>
				</div>
				<div class="mob-list">
					{#each activeThreads as thread (thread.machine + ':' + thread.id)}
						{@const isSelected = thread.id === workspaceStore.activeThreadId && !workspaceStore.draftNewThread}
						<button
							type="button"
							class="mob-row ws-interactive"
							class:is-selected={isSelected}
							onclick={() => openThread(thread)}
						>
							<div class="mob-card-row">
								<span class="mob-row-title-wrap">
									<span class="ws-dot-active" aria-hidden="true"></span>
									<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
								</span>
								<span class="mob-card-age ws-tabular">
									{formatRelative(thread.updated_at, workspaceStore.nowMs)}
								</span>
							</div>
							<div class="mob-card-sub">
								<span class="ws-mono">{thread.machine}</span>
								<span>·</span>
								<span>Working</span>
							</div>
						</button>
					{/each}
				</div>
			</section>
		{/if}

		{#if recentThreads.length > 0}
			<section class="mob-section">
				<div class="mob-sec-head">
					<span class="mob-sec-label">Recent</span>
				</div>
				<div class="mob-list">
					{#each visibleRecent as thread (thread.machine + ':' + thread.id)}
						{@const m = machineBySlug(thread.machine)}
						{@const frozen = isFrozen(m)}
						{@const isSelected = thread.id === workspaceStore.activeThreadId && !workspaceStore.draftNewThread}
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
											<Icons name={thread.trigger_origin.kind === 'webhook' ? 'bolt' : 'clock'} size={13} />
										</span>
									{/if}
									<span class="mob-card-title">{thread.title || 'Untitled thread'}</span>
								</span>
								<span class="mob-card-age ws-tabular">
									{formatRelative(thread.updated_at, workspaceStore.nowMs)}
								</span>
							</div>
							<div class="mob-card-sub">
								<span class="ws-mono">{thread.machine}</span>
								{#if frozen}
									<span>·</span>
									<span class="mob-asleep">
										<Snowflake size={11} />
										<span>Frozen</span>
									</span>
								{:else if thread.branch && thread.branch !== 'main' && thread.branch !== 'master'}
									<span>·</span>
									<span class="ws-mono">{thread.branch}</span>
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

		{#if doneThreads.length > 0}
			<section class="mob-section">
				<button
					type="button"
					class="mob-done-toggle ws-interactive"
					aria-expanded={doneExpanded}
					onclick={() => {
						doneExpanded = !doneExpanded;
					}}
				>
					<Icons name={doneExpanded ? 'chevron-down' : 'chevron-right'} size={14} />
					<span>Done</span>
					<span class="mob-sec-count ws-tabular">{doneThreads.length}</span>
				</button>
				{#if doneExpanded}
					<div class="mob-list">
						{#each doneThreads as thread (thread.machine + ':' + thread.id)}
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
									<span class="ws-mono">{thread.machine}</span>
								</div>
							</button>
						{/each}
					</div>
				{/if}
			</section>
		{/if}
	</div>
</section>

<style>
	.mob-inbox {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		background: var(--ws-canvas-bg);
	}

	.mob-inbox-inner {
		display: flex;
		flex-direction: column;
		gap: 18px;
		padding: 12px 14px 24px;
	}

	.mob-inbox-top {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		margin-bottom: -8px;
	}

	.mob-refresh-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		min-height: 44px;
		min-width: 44px;
		height: 44px;
		padding: 0 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.mob-refresh-btn:hover:not(:disabled) {
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}
	.mob-refresh-icon {
		display: inline-flex;
	}

	.mob-new-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 44px;
		padding: 0 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-elevated-shadow);
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}
	.mob-new-btn:hover {
		border-color: var(--hk-border-strong);
	}

	.mob-section {
		display: flex;
		flex-direction: column;
		gap: 8px;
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

	.mob-sec-label {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.mob-sec-count {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.mob-cards,
	.mob-list {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.mob-card {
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
		border-color: var(--ws-warn-border);
		background: var(--ws-warn-bg);
	}

	.mob-row {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 4px;
		width: 100%;
		min-height: 58px;
		padding: 10px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		color: var(--hk-text);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-row.is-selected {
		border-color: var(--hk-border-strong);
		background: color-mix(in srgb, var(--hk-text) 4%, var(--ws-elevated-bg));
	}
	.mob-row--done {
		opacity: 0.72;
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
		color: var(--hk-text-3);
		flex: none;
	}

	.mob-card-title {
		font-size: var(--ws-text-base);
		line-height: 1.35;
		font-weight: 500;
		color: var(--hk-text);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-card-age {
		font-size: var(--ws-text-sm);
		color: var(--hk-text-3);
		flex: none;
	}

	.mob-card-sub {
		display: flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-sm);
		color: var(--hk-text-3);
		min-width: 0;
	}

	.mob-card-reason {
		color: var(--hk-text-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.mob-asleep {
		display: inline-flex;
		align-items: center;
		gap: 4px;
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

	.mob-act-btn--secondary {
		border: 1px solid var(--ws-border-soft);
		background: transparent;
		color: var(--hk-text);
	}

	.mob-act-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-text);
		color: var(--ws-canvas-bg);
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
		height: 44px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-3);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
		text-align: left;
	}

	.mob-empty {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 12px;
		padding: 40px 16px;
		color: var(--hk-text-3);
		font-size: var(--ws-text-base);
	}
	.mob-empty p {
		margin: 0;
	}
</style>
