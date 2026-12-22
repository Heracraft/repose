<!--
  A turn that a usage limit ended: which limit and what comes next, in place
  of the agent's raw error (docs/interfaces/workspace-usage-limits.md). Only
  the thread's last turn carries the ways on; `holdView` in usageLimits.ts
  decides the sentence and the actions. A thread that goes on by itself shows
  no amber and no primary button: nothing waits for the person. An older turn
  keeps one quiet line.
-->
<script lang="ts">
	import ActionMenu from '$lib/components/ActionMenu.svelte';
	import type { HoldAction, HoldView } from '$lib/workspace/usageLimits';
	import type { AgentKind } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';

	let {
		view,
		agent,
		last = false,
		busy = false,
		onAction,
		onShowUsage
	}: {
		view: HoldView;
		/** Whose limit it is: the mark beside the sentence. */
		agent: AgentKind;
		/** This is the thread's last turn: it carries the actions. */
		last?: boolean;
		/** One of the actions runs; none can start. */
		busy?: boolean;
		onAction: (action: HoldAction) => void;
		/** Opens the place that lists what each account has left. */
		onShowUsage?: () => void;
	} = $props();

	let waitsForPerson = $derived(view.state !== 'continues');
	let menuItems = $derived(view.menu.map((a) => ({ label: a.label, onclick: () => onAction(a) })));
</script>

{#if !last}
	<p class="ulc-past" data-testid="usage-limit-card" data-state="past">
		<AgentBrandIcon kind={agent} size={14} />
		<span>{view.say}</span>
	</p>
{:else}
	<div
		class="ulc"
		class:ulc--menu-only={view.inline.length === 0}
		data-testid="usage-limit-card"
		data-state={view.state}
	>
		<span class="ulc-lead">
			{#if onShowUsage}
				<!-- The mark opens the list of what each account has left: no new label. -->
				<button
					type="button"
					class="ulc-mark ws-interactive"
					aria-label="Show usage limits"
					title="Show usage limits"
					onclick={onShowUsage}
				>
					<AgentBrandIcon kind={agent} size={15} />
				</button>
			{:else}
				<AgentBrandIcon kind={agent} size={15} />
			{/if}
			<span class="ulc-say" role="status">
				{#if waitsForPerson}
					<span class="ulc-dot" aria-hidden="true"></span>
				{/if}
				<span class="ws-tabular">{view.say}</span>
			</span>
		</span>
		{#if view.inline.length > 0 || view.menu.length > 0}
			<span class="ulc-actions">
				{#each view.inline as action (action.id + (action.agent ?? ''))}
					<button
						type="button"
						class="ulc-btn ws-interactive"
						class:ulc-btn--quiet={!action.primary}
						data-action={action.id}
						disabled={busy}
						aria-busy={busy ? 'true' : undefined}
						onclick={() => onAction(action)}>{action.label}</button
					>
				{/each}
				{#if menuItems.length > 0}
					<span class="ulc-more" class:is-busy={busy}>
						<ActionMenu label="More ways to continue" items={menuItems} />
					</span>
				{/if}
			</span>
		{/if}
	</div>
{/if}

<style>
	.ulc {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px 12px;
		padding: 10px 12px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		min-width: 0;
	}
	/* With only the menu left, it stays beside the sentence: no row of its own. */
	.ulc--menu-only {
		flex-wrap: nowrap;
		align-items: flex-start;
	}
	.ulc--menu-only .ulc-actions {
		flex: none;
	}
	/* The sentence's line is 20px and the menu 30px: one line sits level with
	   the menu, and a wrapped sentence keeps its first line there. */
	.ulc--menu-only .ulc-lead {
		padding-block: 5px;
	}
	.ulc-mark {
		position: relative;
		display: inline-flex;
		flex: none;
		margin: 0;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
	.ulc-mark::after {
		content: '';
		position: absolute;
		inset: -8px;
	}
	.ulc-past {
		display: flex;
		align-items: center;
		gap: 8px;
		margin: 0;
		font-size: var(--ws-text-md);
		color: var(--ws-ink-3);
	}
	.ulc-lead {
		display: inline-flex;
		align-items: flex-start;
		gap: 8px;
		min-width: 0;
		color: var(--ws-ink);
	}
	.ulc-lead :global(svg) {
		flex: none;
		margin-top: 2.5px;
	}
	.ulc-say {
		display: inline-flex;
		align-items: baseline;
		gap: 6px;
		min-width: 0;
		font-size: var(--ws-text-md);
		line-height: 20px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.ulc-dot {
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
		transform: translateY(-2px);
	}
	.ulc-actions {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: 6px;
		margin-left: auto;
		min-width: 0;
	}
	.ulc-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		max-width: 100%;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 11px;
		border: 1px solid var(--ws-approval-primary-border);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		cursor: pointer;
	}
	.ulc-btn--quiet {
		border-color: var(--ws-approval-border);
		background: transparent;
		box-shadow: none;
		color: var(--ws-ink-2);
	}
	.ulc-btn:disabled {
		opacity: 0.55;
		cursor: progress;
	}
	.ulc-more.is-busy {
		opacity: 0.55;
		pointer-events: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.ulc-btn:hover:not(:disabled) {
			background: var(--ws-approval-primary-bg-hover);
		}
		.ulc-btn--quiet:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	@media (pointer: coarse) {
		.ulc-btn::after {
			content: '';
			position: absolute;
			inset: -8px -4px;
		}
	}
</style>
