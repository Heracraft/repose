<script lang="ts">
	import {
		extractTurnSubagents,
		formatSubagentDuration,
		formatSubagentSummaryLabel
	} from '$lib/workspace/relayUi';
	import type { Turn } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		turn,
		active = false
	}: {
		turn: Turn;
		active?: boolean;
	} = $props();

	let manualOpen = $state<boolean | null>(null);
	let openRowIds = $state<Record<string, boolean>>({});

	const summary = $derived(extractTurnSubagents(turn));
	const hasSubagents = $derived(summary.items.length > 0);
	const isRunning = $derived(summary.runningCount > 0 || (active && summary.items.some((i) => i.status === 'running')));
	const isOpen = $derived(manualOpen !== null ? manualOpen : isRunning);
	const headingLabel = $derived(formatSubagentSummaryLabel(summary));

	function toggleDrawer(): void {
		manualOpen = !isOpen;
	}

	function toggleRow(id: string): void {
		openRowIds = { ...openRowIds, [id]: !openRowIds[id] };
	}
</script>

{#if hasSubagents}
	<div class="sa-strip" class:is-running={isRunning} data-testid="subagent-activity-strip">
		<button
			type="button"
			class="sa-pill ws-interactive"
			aria-expanded={isOpen}
			onclick={toggleDrawer}
		>
			<span class="sa-pill-left">
				{#if isRunning}
					<span class="sa-spinner" aria-hidden="true"></span>
				{:else}
					<Icons name="layers" size={13} />
				{/if}
				<span class="sa-pill-label">{headingLabel}</span>
				{#if summary.messageCount > 0}
					<span class="sa-msg-chip ws-tabular">
						{summary.messageCount} {summary.messageCount === 1 ? 'message' : 'messages'}
					</span>
				{/if}
			</span>
			<span class="sa-pill-roles">
				{#each summary.items.slice(0, 3) as item (item.stepId)}
					<span
						class="sa-role-dot"
						class:is-running={item.status === 'running'}
						class:is-err={item.status === 'error'}
					>
						{item.role}
					</span>
				{/each}
				{#if summary.items.length > 3}
					<span class="sa-more ws-tabular">+{summary.items.length - 3}</span>
				{/if}
				<Icons name={isOpen ? 'chevron-down' : 'chevron-right'} size={12} />
			</span>
		</button>

		{#if isOpen}
			<ul class="sa-drawer" aria-label="Subagent activity">
				{#each summary.items as item (item.stepId)}
					{@const rowOpen = Boolean(openRowIds[item.stepId])}
					{@const canExpand = Boolean(item.substeps.length > 0 || item.output || item.errorMsg)}
					<li class="sa-row" class:is-err={item.status === 'error'}>
						{#if canExpand}
							<button
								type="button"
								class="sa-row-btn ws-interactive"
								aria-expanded={rowOpen}
								onclick={() => toggleRow(item.stepId)}
							>
								<span
									class="sa-status"
									class:is-running={item.status === 'running'}
									class:is-err={item.status === 'error'}
									aria-hidden="true"
								>
									{#if item.status === 'running'}
										<span class="sa-spinner"></span>
									{:else if item.status === 'error'}
										<Icons name="alert" size={12} />
									{:else}
										<Icons name="check" size={12} />
									{/if}
								</span>
								<span class="sa-role">{item.role}</span>
								<span class="sa-desc">{item.label}</span>
								<span class="sa-meta ws-tabular">
									{#if item.stepCount > 0}
										<span>{item.stepCount} {item.stepCount === 1 ? 'step' : 'steps'}</span>
									{/if}
									{#if item.durationMs}
										<span>{formatSubagentDuration(item.durationMs)}</span>
									{/if}
								</span>
								<span class="sa-chev" aria-hidden="true">
									<Icons name={rowOpen ? 'chevron-down' : 'chevron-right'} size={11} />
								</span>
							</button>
						{:else}
							<div class="sa-row-static">
								<span
									class="sa-status"
									class:is-running={item.status === 'running'}
									class:is-err={item.status === 'error'}
									aria-hidden="true"
								>
									{#if item.status === 'running'}
										<span class="sa-spinner"></span>
									{:else if item.status === 'error'}
										<Icons name="alert" size={12} />
									{:else}
										<Icons name="check" size={12} />
									{/if}
								</span>
								<span class="sa-role">{item.role}</span>
								<span class="sa-desc">{item.label}</span>
								<span class="sa-meta ws-tabular">
									{#if item.durationMs}
										<span>{formatSubagentDuration(item.durationMs)}</span>
									{/if}
								</span>
							</div>
						{/if}

						{#if rowOpen && canExpand}
							<div class="sa-detail">
								{#if item.errorMsg}
									<p class="sa-detail-err">{item.errorMsg}</p>
								{/if}
								{#if item.substeps.length > 0}
									<ul class="sa-substeps">
										{#each item.substeps.slice(-4) as sub (sub.id)}
											<li class="sa-substep">
												<span class="sa-substep-dot" class:is-err={sub.status === 'error'}></span>
												<span class="sa-substep-label">{sub.label}</span>
											</li>
										{/each}
									</ul>
								{/if}
								{#if item.output}
									<p class="sa-detail-out">{item.output}</p>
								{/if}
							</div>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
	</div>
{/if}

<style>
	.sa-strip {
		display: flex;
		flex-direction: column;
		margin: 4px 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-subtle);
		overflow: hidden;
	}
	.sa-strip.is-running {
		border-color: var(--ws-border-strong);
	}

	.sa-pill {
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
	.sa-pill:hover {
		background: var(--ws-hover-canvas);
	}

	.sa-pill-left {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.sa-pill-label {
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
	}

	.sa-msg-chip {
		display: inline-flex;
		align-items: center;
		padding: 0 6px;
		height: 18px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-canvas-bg);
		border: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
	}

	.sa-pill-roles {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-width: 0;
		color: var(--ws-ink-3);
	}

	.sa-role-dot {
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
	.sa-role-dot.is-running {
		color: var(--ws-ink);
		border-color: var(--ws-border-strong);
	}
	.sa-role-dot.is-err {
		color: var(--hk-err);
		background: var(--hk-err-wash);
	}

	.sa-more {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.sa-drawer {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 4px;
		list-style: none;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
		gap: 2px;
	}

	.sa-row {
		border-radius: var(--ws-radius-sm);
	}

	.sa-row-btn,
	.sa-row-static {
		display: flex;
		align-items: center;
		gap: 7px;
		width: 100%;
		min-height: 28px;
		padding: 4px 8px;
		box-sizing: border-box;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
	}
	.sa-row-btn {
		cursor: pointer;
	}
	.sa-row-btn:hover {
		background: var(--ws-hover-canvas);
	}

	.sa-status {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 14px;
		flex: none;
		color: var(--ws-ink-2);
	}
	.sa-status.is-err {
		color: var(--hk-err);
	}

	.sa-spinner {
		display: inline-block;
		width: 11px;
		height: 11px;
		flex: none;
		border: 1.5px solid var(--ws-border-strong);
		border-top-color: var(--ws-ink);
		border-radius: var(--ws-radius-pill);
		animation: sa-spin 0.8s linear infinite;
	}

	@keyframes sa-spin {
		to {
			transform: rotate(360deg);
		}
	}

	.sa-role {
		flex: none;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	.sa-desc {
		flex: 1 1 auto;
		min-width: 0;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.sa-meta {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.sa-chev {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		flex: none;
	}

	.sa-detail {
		display: flex;
		flex-direction: column;
		gap: 4px;
		margin: 2px 8px 6px 28px;
		padding: 6px 8px;
		border-left: 2px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-2);
	}

	.sa-detail-err {
		margin: 0;
		color: var(--hk-err);
	}

	.sa-substeps {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.sa-substep {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.sa-substep-dot {
		width: 4px;
		height: 4px;
		flex: none;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink-muted);
	}
	.sa-substep-dot.is-err {
		background: var(--hk-err-dot);
	}

	.sa-substep-label {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.sa-detail-out {
		margin: 0;
		color: var(--ws-ink-2);
		display: -webkit-box;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		-webkit-box-orient: vertical;
		overflow: hidden;
		white-space: pre-wrap;
		word-break: break-word;
	}

	@media (max-width: 767.98px) {
		.sa-pill,
		.sa-row-btn {
			min-height: 44px;
		}
		.sa-role-dot {
			display: none;
		}
	}
</style>
