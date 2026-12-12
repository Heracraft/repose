<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ApprovalDecision, PendingApproval } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		approval,
		showShortcuts = true
	}: {
		approval: PendingApproval;
		showShortcuts?: boolean;
	} = $props();

	const DURATIONS = [
		{ label: '1h', seconds: 3600 },
		{ label: '4h', seconds: 14400 },
		{ label: '8h', seconds: 28800 }
	] as const;

	let selectedDuration = $state<number>(14400);
	let busy = $state<ApprovalDecision | null>(null);

	$effect(() => {
		if (approval.duration_s && approval.duration_s > 0) {
			selectedDuration = approval.duration_s;
		}
	});

	function formatDuration(sec?: number): string {
		if (!sec || sec <= 0) return '4h';
		const h = Math.round(sec / 3600);
		if (h >= 1) return `${h}h`;
		return `${Math.max(1, Math.round(sec / 60))}m`;
	}

	async function decide(decision: ApprovalDecision): Promise<void> {
		if (busy || approval.status !== 'pending') return;
		busy = decision;
		try {
			await workspaceStore.decideApproval(
				approval.machine,
				approval.id,
				decision,
				approval.kind === 'connector_grant' ? selectedDuration : undefined,
				approval.scope
			);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Approval request failed');
		} finally {
			busy = null;
		}
	}

	let title = $derived.by(() => {
		if (approval.kind === 'connector_grant') {
			return approval.connector ? `Allow ${approval.connector}` : 'Access requested';
		}
		if (approval.kind === 'secret') {
			return approval.connector ? `Secret ${approval.connector}` : 'Secret requested';
		}
		const tn = (approval.tool_name ?? '').toLowerCase();
		if (tn === 'edit' || tn === 'write' || tn === 'multiedit' || tn === 'notebookedit') {
			return 'Allow file edit';
		}
		if (!tn || tn === 'bash' || tn === 'exec' || tn === 'shell' || tn === 'command') {
			return 'Allow command';
		}
		return 'Allow tool';
	});

	let scopeChip = $derived(
		approval.scope || (approval.kind === 'tool_exec' ? approval.tool_pattern || approval.tool_name : '')
	);

	let sessionRuleTitle = $derived(
		approval.tool_pattern
			? `Allow ${approval.tool_pattern} in this thread`
			: approval.tool_name
				? `Allow ${approval.tool_name} in this thread`
				: 'Allow matching commands in this thread'
	);

	function normalizeCompareText(s?: string): string {
		return (s ?? '')
			.trim()
			.replace(/^(?:run|execute|allow|command)\s+/i, '')
			.replace(/^`+|`+$/g, '')
			.trim()
			.toLowerCase();
	}

	let showScopeDescription = $derived.by(() => {
		const desc = (approval.scope_description ?? '').trim();
		if (!desc) return false;
		if (approval.kind === 'tool_exec' && approval.command) {
			if (normalizeCompareText(desc) === normalizeCompareText(approval.command)) {
				return false;
			}
		}
		return true;
	});

	let showReason = $derived.by(() => {
		const r = (approval.reason ?? '').trim();
		if (!r) return false;
		if (approval.kind === 'tool_exec' && approval.command) {
			const nr = normalizeCompareText(r);
			const nc = normalizeCompareText(approval.command);
			if (nr === nc || nr === `run ${nc}` || nr === `allow ${nc}`) {
				return false;
			}
		}
		if (
			showScopeDescription &&
			normalizeCompareText(r) === normalizeCompareText(approval.scope_description)
		) {
			return false;
		}
		return true;
	});
</script>

{#if approval.status !== 'pending'}
	<div
		class="approval-settled"
		class:is-granted={approval.status === 'granted'}
		class:is-denied={approval.status === 'denied'}
	>
		<Icons name={approval.status === 'granted' ? 'check' : 'x'} size={13} />
		<span class="settled-label">
			{#if approval.status === 'granted'}
				{#if approval.kind === 'tool_exec'}
					{approval.decision_scope === 'session' ? 'Allowed for session' : 'Allowed once'}
				{:else}
					Allowed
				{/if}
			{:else}
				Denied
			{/if}
			{#if approval.connector}
				<span class="ws-mono settled-name">{approval.connector}</span>
			{:else if approval.command}
				<span aria-hidden="true">·</span>
				<code class="ws-mono settled-cmd">{approval.command}</code>
			{:else if approval.tool_name}
				<span aria-hidden="true">·</span>
				<span class="ws-mono settled-name">{approval.tool_name}</span>
			{/if}
			{#if approval.scope && approval.kind !== 'tool_exec'}
				<span>({approval.scope}{approval.status === 'granted' && approval.kind === 'connector_grant' ? ` · ${formatDuration(selectedDuration)}` : ''})</span>
			{:else if approval.status === 'granted' && approval.kind === 'connector_grant'}
				<span>({formatDuration(selectedDuration)})</span>
			{/if}
		</span>
	</div>
{:else}
	<section class="approval-card" aria-label={title}>
		<div class="approval-body">
			<div class="approval-head">
				<span class="approval-badge">
					<Icons name={approval.kind === 'tool_exec' ? 'terminal' : 'key'} size={14} />
					<span>{title}</span>
				</span>
				{#if scopeChip}
					<span class="approval-scope ws-mono">{scopeChip}</span>
				{/if}
				{#if approval.confirm_web_only}
					<span class="approval-note">Web confirmation required</span>
				{/if}
			</div>

			{#if showScopeDescription && approval.scope_description}
				<p class="approval-desc">{approval.scope_description}</p>
			{/if}

			{#if approval.command}
				<pre class="approval-cmd ws-mono ws-scroll">{approval.command}</pre>
			{/if}

			{#if showReason && approval.reason}
				<p class="approval-reason">{approval.reason}</p>
			{/if}
		</div>

		<div class="approval-actions">
			{#if approval.kind === 'connector_grant'}
				<div class="dur-seg" role="group" aria-label="Access duration">
					{#each DURATIONS as d (d.seconds)}
						<button
							type="button"
							class="dur-btn ws-interactive"
							class:is-selected={selectedDuration === d.seconds}
							aria-pressed={selectedDuration === d.seconds}
							disabled={busy !== null}
							onclick={() => {
								selectedDuration = d.seconds;
							}}
						>
							{d.label}
						</button>
					{/each}
				</div>
			{/if}

			<div class="action-btns" class:is-tool-exec={approval.kind === 'tool_exec'}>
				<button
					type="button"
					class="act-btn act-btn--secondary ws-interactive"
					disabled={busy !== null}
					aria-busy={busy === 'deny'}
					onclick={() => void decide('deny')}
				>
					<span>{busy === 'deny' ? 'Denying…' : 'Deny'}</span>
					{#if showShortcuts}
						<kbd class="ws-kbd">⌥N</kbd>
					{/if}
				</button>
				{#if approval.kind === 'tool_exec'}
					<button
						type="button"
						class="act-btn act-btn--primary ws-interactive"
						disabled={busy !== null}
						aria-busy={busy === 'allow_once'}
						onclick={() => void decide('allow_once')}
					>
						<span>{busy === 'allow_once' ? 'Allowing…' : 'Allow once'}</span>
						{#if showShortcuts}
							<kbd class="ws-kbd kbd-invert">⌥Y</kbd>
						{/if}
					</button>
					<button
						type="button"
						class="act-btn act-btn--outline act-btn--session ws-interactive"
						disabled={busy !== null}
						aria-busy={busy === 'allow_session'}
						title={sessionRuleTitle}
						onclick={() => void decide('allow_session')}
					>
						<span>{busy === 'allow_session' ? 'Allowing…' : 'Allow session'}</span>
					</button>
				{:else if approval.kind === 'secret'}
					<a
						href={resolve('/questions')}
						class="act-btn act-btn--primary act-btn--link ws-interactive"
					>
						<span>Enter secret in dashboard</span>
						<span aria-hidden="true">↗</span>
					</a>
				{:else}
					<button
						type="button"
						class="act-btn act-btn--primary ws-interactive"
						disabled={busy !== null}
						aria-busy={busy === 'grant'}
						onclick={() => void decide('grant')}
					>
						<span>
							{#if busy === 'grant'}
								Allowing…
							{:else if approval.kind === 'connector_grant'}
								Allow {formatDuration(selectedDuration)}
							{:else}
								Approve
							{/if}
						</span>
						{#if showShortcuts}
							<kbd class="ws-kbd kbd-invert">⌥Y</kbd>
						{/if}
					</button>
				{/if}
			</div>
		</div>
	</section>
{/if}

<style>
	.approval-card {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding: 14px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
	}
	.approval-body {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 7px;
		padding-left: 10px;
	}
	.approval-body::before {
		content: '';
		position: absolute;
		left: 0;
		top: 2px;
		bottom: 2px;
		width: 2px;
		border-radius: 999px;
		background: var(--hk-warn-dot);
	}

	.approval-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
	}

	.approval-badge {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.approval-scope {
		display: inline-flex;
		align-items: center;
		height: 22px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.approval-note {
		margin-left: auto;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.approval-desc {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
	}

	.approval-cmd {
		margin: 0;
		padding: 10px 12px;
		max-height: 160px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		line-height: 18px;
		overflow: auto;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.approval-reason {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		line-height: 19px;
		color: var(--ws-ink);
	}

	.approval-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding-top: 4px;
	}

	.dur-seg {
		display: inline-flex;
		padding: 2px;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-seg-track-bg);
	}

	.dur-btn {
		height: 28px;
		padding: 0 10px;
		border: 0;
		border-radius: calc(var(--ws-radius-sm) - 1px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.dur-btn:hover {
		color: var(--ws-ink);
	}
	.dur-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.action-btns {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		margin-left: auto;
	}

	.act-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 8px;
		height: 32px;
		padding: 0 12px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-md);
		font-weight: 500;
		cursor: pointer;
	}
	.act-btn:disabled {
		opacity: 0.6;
		cursor: progress;
	}

	.act-btn--secondary {
		border: 1px solid transparent;
		background: transparent;
		color: var(--ws-ink-2);
	}
	.act-btn--secondary:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.act-btn--primary {
		border: 1px solid transparent;
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}
	.act-btn--primary:hover:not(:disabled) {
		opacity: 0.9;
	}

	.act-btn--link {
		text-decoration: none;
	}

	.act-btn--outline {
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
	}
	.act-btn--outline:hover:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-hover-canvas);
	}

	.settled-cmd {
		max-width: 320px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
	}

	.kbd-invert {
		border: 0;
		border-radius: 4px;
		padding: 0 5px;
		background: color-mix(in srgb, var(--hk-invert-text) 14%, transparent);
		color: var(--hk-invert-text);
	}

	/* Compact inline status chip for resolved approvals */
	.approval-settled {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--hk-text-3);
		align-self: flex-start;
	}
	.approval-settled.is-granted {
		color: var(--ws-ink);
	}
	.approval-settled.is-denied {
		color: var(--hk-text-3);
	}

	.settled-label {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 4px;
		color: var(--hk-text-2);
	}
	.settled-name {
		font-weight: 500;
		color: var(--hk-text);
	}

	@media (max-width: 767.98px) {
		.approval-actions {
			flex-direction: column;
			align-items: stretch;
			gap: 10px;
		}
		.dur-seg {
			display: grid;
			grid-template-columns: repeat(3, minmax(0, 1fr));
			width: 100%;
		}
		.dur-btn {
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			padding: 0 12px;
		}
		.action-btns {
			display: grid;
			grid-template-columns: 1fr 1fr;
			width: 100%;
			margin-left: 0;
		}
		.action-btns.is-tool-exec .act-btn--session {
			grid-column: 1 / -1;
		}
		.act-btn {
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			padding: 0 16px;
		}
	}
</style>
