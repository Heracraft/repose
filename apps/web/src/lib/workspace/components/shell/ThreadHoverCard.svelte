<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import type { ResolvedThreadStatus } from '$lib/workspace/sidebarOrg';
	import { formatRepoBreadcrumb } from '$lib/workspace/sidebarOrg';
	import type { Machine, ThreadSummary } from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	let {
		thread,
		machine,
		status,
		anchorRect,
		terminalCount = 0,
		approvalSummary = '',
		groupName = '',
		parentTitle = '',
		subagentSummary = '',
		placement = 'side'
	}: {
		thread: ThreadSummary | null;
		machine?: Machine;
		status?: ResolvedThreadStatus;
		anchorRect: { top: number; left: number; right: number; bottom: number; height: number } | null;
		terminalCount?: number;
		approvalSummary?: string;
		groupName?: string;
		parentTitle?: string;
		subagentSummary?: string;
		/** `side`: beside a rail row. `below`: under a tab in the header. */
		placement?: 'side' | 'below';
	} = $props();

	const CARD_WIDTH = 288;
	const CARD_FALLBACK_HEIGHT = 210;
	const MARGIN = 10;

	let cardHeight = $state(0);

	let position = $derived.by(() => {
		if (!anchorRect || typeof window === 'undefined') {
			return { top: 0, left: 0 };
		}
		const vw = window.innerWidth;
		const vh = window.innerHeight;
		if (placement === 'below') {
			return {
				top: anchorRect.bottom + 6,
				left: Math.max(MARGIN, Math.min(anchorRect.left, vw - CARD_WIDTH - MARGIN))
			};
		}
		let left = anchorRect.right + 8;
		if (left + CARD_WIDTH + MARGIN > vw) {
			left = Math.max(MARGIN, anchorRect.left - CARD_WIDTH - 8);
		}
		const measuredHeight = cardHeight > 0 ? cardHeight : CARD_FALLBACK_HEIGHT;
		const maxTop = Math.max(MARGIN, vh - measuredHeight - MARGIN);
		const top = Math.min(maxTop, Math.max(MARGIN, anchorRect.top - 6));
		return { top, left };
	});

	let repoPath = $derived(
		formatRepoBreadcrumb(thread?.worktree || machine?.default_repo || '')
	);

	let errorSummary = $derived.by(() => {
		if (!thread) return '';
		if (thread.last_error) return thread.last_error;
		if (thread.status === 'error' && thread.status_line) return thread.status_line;
		return '';
	});

	// Where the thread stands, in one line: the agent's own, or the end of its last reply.
	let standing = $derived.by(() => {
		if (!thread?.handoff?.line) return '';
		if (thread.status === 'working') return '';
		return thread.handoff.line;
	});
	let lastFailed = $derived(
		Boolean(thread && thread.outcome === 'failed' && thread.status !== 'working' && thread.status !== 'error')
	);

	let prLabel = $derived.by(() => {
		if (!thread) return '';
		if (thread.pr_number) return `PR #${thread.pr_number}`;
		if (thread.pr_url) {
			const match = thread.pr_url.match(/\/pull\/(\d+)/);
			if (match) return `PR #${match[1]}`;
			return 'Linked PR';
		}
		return '';
	});
</script>

{#if thread && anchorRect}
	<div
		class="ws-hover-card"
		role="tooltip"
		bind:offsetHeight={cardHeight}
		style:top="{position.top}px"
		style:left="{position.left}px"
		style:width="{CARD_WIDTH}px"
	>
		<div class="hc-head">
			<span class="hc-title">{thread.title || 'Untitled thread'}</span>
			{#if lastFailed && (!status || status.kind === 'idle' || status.kind === 'unread_done')}
				<span class="hc-status hc-status--quiet" data-testid="hover-last-failed">Last command failed</span>
			{:else if status && status.kind !== 'idle'}
				<span class="hc-status hc-status--{status.kind}">
					{#if status.kind === 'working'}
						<WorkMark thread size={11} />
						<span class="ws-tabular">{status.elapsedLabel ? `Working · ${status.elapsedLabel}` : 'Working'}</span>
					{:else if status.kind === 'unread_done'}
						<span class="ws-status-dot ws-status-dot--unread_done" aria-hidden="true"></span>
						<span>Completed</span>
					{:else}
						<span class="ws-status-dot ws-status-dot--{status.kind}" aria-hidden="true"></span>
						<span>{status.label}</span>
					{/if}
				</span>
			{/if}
		</div>

		<div class="hc-breadcrumb">
			<span class="hc-machine ws-mono">{thread.machine}</span>
			{#if repoPath}
				<span class="hc-sep" aria-hidden="true">/</span>
				<span class="hc-path ws-mono">{repoPath}</span>
			{/if}
		</div>

		<div class="hc-meta">
			{#if parentTitle}
				<span class="hc-chip">
					<Icons name="fork" size={11} />
					<span class="hc-chip-text">Subagent of {parentTitle}</span>
				</span>
			{/if}

			{#if thread.subagent_role}
				<span class="hc-chip ws-mono">
					<span class="hc-chip-text">{thread.subagent_role}</span>
				</span>
			{/if}

			{#if subagentSummary}
				<span class="hc-chip ws-tabular">
					<Icons name="fork" size={11} />
					<span class="hc-chip-text">{subagentSummary}</span>
				</span>
			{/if}

			{#if thread.branch}
				<span class="hc-chip ws-mono">
					<Icons name="git-branch" size={11} />
					<span class="hc-chip-text">{thread.branch}</span>
				</span>
			{/if}

			{#if thread.agent || thread.model}
				<span class="hc-chip ws-mono">
					<span class="hc-chip-text">
						{thread.agent}{thread.model ? ` · ${thread.model}` : ''}
					</span>
				</span>
			{/if}

			{#if terminalCount > 0}
				<span class="hc-chip ws-tabular">
					<Icons name="terminal" size={11} />
					<span>{terminalCount} {terminalCount === 1 ? 'terminal' : 'terminals'}</span>
				</span>
			{/if}

			{#if prLabel}
				<span class="hc-chip hc-chip--pr ws-mono">
					<Icons name="git-pr" size={11} />
					<span>{prLabel}{thread.pr_state ? ` · ${thread.pr_state}` : ''}</span>
				</span>
			{/if}

			{#if groupName}
				<span class="hc-chip">
					<Icons name="layers" size={11} />
					<span class="hc-chip-text">{groupName}</span>
				</span>
			{/if}
		</div>

		{#if approvalSummary && (status?.kind === 'approval' || status?.kind === 'input')}
			<div class="hc-note hc-note--{status.kind}">
				{approvalSummary}
			</div>
		{:else if errorSummary}
			<div class="hc-note hc-note--error">
				{errorSummary}
			</div>
		{:else if standing}
			<div class="hc-line" data-testid="hover-standing">
				{standing}
			</div>
		{/if}

		{#if thread.diff_additions > 0 || thread.diff_deletions > 0 || (thread.turn_count ?? 0) > 0}
			<div class="hc-foot ws-tabular">
				{#if (thread.turn_count ?? 0) > 0}
					<span>{thread.turn_count} {thread.turn_count === 1 ? 'turn' : 'turns'}</span>
				{/if}
				{#if thread.diff_additions > 0 || thread.diff_deletions > 0}
					<span class="hc-diff ws-mono">
						<span class="hc-diff-add">+{thread.diff_additions}</span>
						<span class="hc-diff-del">-{thread.diff_deletions}</span>
					</span>
				{/if}
				{#if status?.relativeLabel}
					<span class="hc-age">{status.relativeLabel}</span>
				{/if}
			</div>
		{/if}
	</div>
{/if}

<style>
	.ws-hover-card {
		position: fixed;
		z-index: 90;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 12px;
		border: 1px solid var(--ws-glass-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-glass-bg);
		backdrop-filter: blur(14px);
		-webkit-backdrop-filter: blur(14px);
		box-shadow: var(--ws-glass-shadow);
		color: var(--ws-ink);
		pointer-events: none;
		user-select: none;
	}

	.hc-head {
		display: flex;
		flex-direction: column;
		gap: 5px;
	}

	.hc-title {
		font-size: var(--ws-text-md);
		font-weight: 500;
		line-height: 1.35;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
		display: -webkit-box;
		line-clamp: 3;
		-webkit-line-clamp: 3;
		-webkit-box-orient: vertical;
		overflow: hidden;
	}

	.hc-status {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		align-self: flex-start;
		padding: 2px 6px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 14px;
	}

	.hc-status--approval {
		background: var(--ws-status-approval-wash);
		color: var(--ws-status-approval);
	}
	.hc-status--input {
		background: var(--ws-status-input-wash);
		color: var(--ws-status-input);
	}
	.hc-status--failed {
		background: var(--ws-status-failed-wash);
		color: var(--ws-status-failed);
	}
	.hc-status--working {
		background: var(--ws-status-working-wash);
		color: var(--ws-status-working);
	}
	.hc-status--unread_done {
		background: var(--ws-status-done-wash);
		color: var(--ws-status-done);
	}
	/* How the last turn ended, in words and no colour. */
	.hc-status--quiet {
		padding-left: 0;
		padding-right: 0;
		color: var(--ws-ink-2);
	}

	.hc-breadcrumb {
		display: flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
		font-size: var(--ws-text-xs);
		line-height: 15px;
		color: var(--ws-ink-2);
	}

	.hc-machine {
		flex: none;
		color: var(--ws-ink);
		font-weight: 500;
	}

	.hc-sep {
		color: var(--ws-ink-muted);
		flex: none;
	}

	.hc-path {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink-3);
	}

	.hc-meta {
		display: flex;
		flex-wrap: wrap;
		gap: 4px;
	}

	.hc-chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		max-width: 100%;
		padding: 2px 6px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		line-height: 15px;
	}

	.hc-chip--pr {
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}

	.hc-chip-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.hc-note {
		padding: 6px 8px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-xs);
		line-height: 1.4;
		overflow-wrap: anywhere;
		display: -webkit-box;
		line-clamp: 3;
		-webkit-line-clamp: 3;
		-webkit-box-orient: vertical;
		overflow: hidden;
	}

	/* The thread's own line on where it stands. Ink, not a wash: it is a sentence, not a state. */
	.hc-line {
		font-size: var(--ws-text-sm, 12.5px);
		line-height: 1.45;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
		display: -webkit-box;
		line-clamp: 4;
		-webkit-line-clamp: 4;
		-webkit-box-orient: vertical;
		overflow: hidden;
	}

	.hc-note--approval {
		background: var(--ws-status-approval-wash);
		color: var(--hk-warn);
	}
	.hc-note--input {
		background: var(--ws-status-input-wash);
		color: var(--ws-status-input);
	}
	.hc-note--error {
		background: var(--ws-status-failed-wash);
		color: var(--ws-status-failed);
	}

	.hc-foot {
		display: flex;
		align-items: center;
		gap: 8px;
		padding-top: 6px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.hc-diff {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}
	.hc-diff-add {
		color: var(--ws-diff-add-ink);
	}
	.hc-diff-del {
		color: var(--ws-diff-del-ink);
	}

	.hc-age {
		margin-left: auto;
	}
</style>
