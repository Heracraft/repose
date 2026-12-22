<script lang="ts">
	import * as api from '$lib/workspace/api';
	import {
		formatDelegatedSubagentsHeading,
		formatPeerAgentKind,
		selectDelegatedSubagents
	} from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ThreadSummary } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let manualOpen = $state<boolean | null>(null);
	let stoppingIds = $state<Record<string, boolean>>({});
	let dismissingIds = $state<Record<string, boolean>>({});

	const activeThread = $derived(workspaceStore.activeThread);
	const children = $derived(
		activeThread
			? selectDelegatedSubagents(workspaceStore.threads, activeThread.machine, activeThread.id)
			: []
	);
	const hasRunningOrNeedsYou = $derived(
		children.some(
			(c) =>
				c.status === 'working' ||
				c.bucket === 'active' ||
				c.status === 'needs_you' ||
				c.bucket === 'needs_you'
		)
	);
	const isOpen = $derived(manualOpen !== null ? manualOpen : hasRunningOrNeedsYou);
	const heading = $derived(formatDelegatedSubagentsHeading(children));

	function toggle(): void {
		manualOpen = !isOpen;
	}

	function openChild(child: ThreadSummary): void {
		void workspaceStore.selectThread(child.machine, child.id);
	}

	async function stopChild(e: MouseEvent, child: ThreadSummary): Promise<void> {
		e.stopPropagation();
		if (stoppingIds[child.id]) return;
		stoppingIds = { ...stoppingIds, [child.id]: true };
		try {
			await api.cancelTurn(child.machine, child.id);
		} catch {
			// SSE / next poll reconciles state.
		} finally {
			const next = { ...stoppingIds };
			delete next[child.id];
			stoppingIds = next;
		}
	}

	async function dismissChild(e: MouseEvent, child: ThreadSummary): Promise<void> {
		e.stopPropagation();
		if (dismissingIds[child.id]) return;
		dismissingIds = { ...dismissingIds, [child.id]: true };
		try {
			await workspaceStore.settleThread(child.machine, child.id, true);
		} catch {
			// Store surfaces errors cleanly.
		} finally {
			const next = { ...dismissingIds };
			delete next[child.id];
			dismissingIds = next;
		}
	}
</script>

{#if children.length > 0}
	<div
		class="dsb-wrap"
		class:is-active={hasRunningOrNeedsYou}
		data-testid="delegated-subagents-bar"
	>
		<button
			type="button"
			class="dsb-pill ws-interactive"
			aria-expanded={isOpen}
			onclick={toggle}
		>
			<span class="dsb-pill-left">
				{#if hasRunningOrNeedsYou}
					<span class="dsb-spinner" aria-hidden="true"></span>
				{:else}
					<Icons name="layers" size={13} />
				{/if}
				<span class="dsb-heading">{heading}</span>
			</span>
			<span class="dsb-pill-right">
				{#each children.slice(0, 3) as child (child.id)}
					<span
						class="dsb-role-chip"
						class:is-working={child.status === 'working' || child.bucket === 'active'}
						class:is-approval={child.status === 'needs_you' || child.bucket === 'needs_you'}
						class:is-err={child.status === 'error'}
					>
						{child.subagent_role || 'subagent'}
					</span>
				{/each}
				{#if children.length > 3}
					<span class="dsb-more ws-tabular">+{children.length - 3}</span>
				{/if}
				<Icons name={isOpen ? 'chevron-down' : 'chevron-right'} size={12} />
			</span>
		</button>

		{#if isOpen}
			<ul class="dsb-list" aria-label="Delegated subagents">
				{#each children as child (child.id)}
					{@const isWorking = child.status === 'working' || child.bucket === 'active'}
					{@const needsYou = child.status === 'needs_you' || child.bucket === 'needs_you'}
					{@const isErr = child.status === 'error'}
					<li class="dsb-row">
						<button
							type="button"
							class="dsb-row-main ws-interactive"
							onclick={() => openChild(child)}
							title="Open subagent thread"
						>
							<span
								class="dsb-status"
								class:is-err={isErr}
								aria-hidden="true"
							>
								{#if needsYou}
									<span class="dsb-dot-approval"></span>
								{:else if isWorking}
									<span class="dsb-spinner"></span>
								{:else if isErr}
									<Icons name="alert" size={12} />
								{:else}
									<Icons name="check" size={12} />
								{/if}
							</span>
							<span class="dsb-role">{child.subagent_role || 'subagent'}</span>
							<span class="dsb-title">{child.title || 'Untitled subagent'}</span>
							{#if isWorking && child.status_line}
								<span class="dsb-status-line">{child.status_line}</span>
							{/if}
							<span class="dsb-agent">{formatPeerAgentKind(child.agent)}</span>
						</button>

						{#if isWorking}
							<button
								type="button"
								class="dsb-act ws-interactive"
								disabled={Boolean(stoppingIds[child.id])}
								onclick={(e) => void stopChild(e, child)}
								title="Stop subagent"
								aria-label={`Stop ${child.title || 'subagent'}`}
							>
								<Icons name="stop" size={11} />
								<span>Stop</span>
							</button>
						{:else if !needsYou}
							<button
								type="button"
								class="dsb-act dsb-act--icon ws-interactive"
								disabled={Boolean(dismissingIds[child.id])}
								onclick={(e) => void dismissChild(e, child)}
								title="Dismiss finished subagent"
								aria-label={`Dismiss ${child.title || 'subagent'}`}
							>
								<Icons name="x" size={11} />
							</button>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
	</div>
{/if}

<style>
	.dsb-wrap {
		display: flex;
		flex-direction: column;
		margin: 0 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-subtle);
		overflow: hidden;
	}
	.dsb-wrap.is-active {
		border-color: var(--ws-border-strong);
	}

	.dsb-pill {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		width: 100%;
		min-height: 32px;
		padding: 5px 10px;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
		text-align: left;
	}

	.dsb-pill-left {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.dsb-heading {
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.dsb-pill-right {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-width: 0;
		color: var(--ws-ink-3);
	}

	.dsb-role-chip {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		border: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		max-width: 96px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.dsb-role-chip.is-working {
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}
	.dsb-role-chip.is-approval {
		color: var(--ws-status-approval);
		border-color: var(--ws-border-strong);
	}
	.dsb-role-chip.is-err {
		color: var(--hk-err);
		background: var(--hk-err-wash);
	}

	.dsb-more {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.dsb-list {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin: 0;
		padding: 4px;
		list-style: none;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		max-height: 168px;
		overflow-y: auto;
	}

	.dsb-row {
		display: flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
		border-radius: var(--ws-radius-sm);
	}

	.dsb-row-main {
		display: flex;
		align-items: center;
		gap: 7px;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 28px;
		padding: 4px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}

	.dsb-status {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 14px;
		flex: none;
		color: var(--ws-ink-2);
	}
	.dsb-status.is-err {
		color: var(--hk-err);
	}

	.dsb-dot-approval {
		display: inline-block;
		width: 7px;
		height: 7px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
	}

	.dsb-spinner {
		display: inline-block;
		width: 11px;
		height: 11px;
		flex: none;
		border: 1.5px solid var(--ws-border-strong);
		border-top-color: var(--ws-ink);
		border-radius: var(--ws-radius-pill);
		animation: dsb-spin 0.8s linear infinite;
	}

	@keyframes dsb-spin {
		to {
			transform: rotate(360deg);
		}
	}

	.dsb-role {
		flex: none;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	.dsb-title {
		flex: 1 1 auto;
		min-width: 0;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.dsb-status-line {
		flex: 0 1 180px;
		min-width: 0;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.dsb-agent {
		flex: none;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
	}

	.dsb-act {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		height: 24px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		cursor: pointer;
	}
	.dsb-act--icon {
		width: 24px;
		padding: 0;
		justify-content: center;
		border-color: transparent;
	}
	.dsb-act:disabled {
		opacity: 0.45;
		cursor: default;
	}

	@media (hover: hover) and (pointer: fine) {
		.dsb-pill:hover,
		.dsb-row-main:hover,
		.dsb-act:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	@media (max-width: 767.98px) {
		.dsb-pill,
		.dsb-row-main {
			min-height: 44px;
		}
		.dsb-role-chip,
		.dsb-status-line {
			display: none;
		}
	}
</style>
