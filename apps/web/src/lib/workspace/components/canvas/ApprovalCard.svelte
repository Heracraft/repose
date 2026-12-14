<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { resolve } from '$app/paths';
	import {
		buildGrantDurationOptions,
		formatApprovalDuration,
		formatApprovalScopeInline,
		parseApprovalScopes
	} from '$lib/workspace/approvalFormat';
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

	let selectedDuration = $state<number>(14400);
	let busy = $state<ApprovalDecision | null>(null);

	$effect(() => {
		if (approval.duration_s && approval.duration_s > 0) {
			selectedDuration = approval.duration_s;
		}
	});

	let durationOptions = $derived(
		approval.kind === 'connector_grant' ? buildGrantDurationOptions(approval.duration_s) : []
	);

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
	let scopes = $derived(parseApprovalScopes(scopeChip, approval.kind));
	let inlineSingleScope = $derived(scopes.length === 1 && scopes[0].length <= 24);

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
				<span>({formatApprovalScopeInline(approval.scope, approval.kind)}{approval.status === 'granted' && approval.kind === 'connector_grant' ? ` · ${formatApprovalDuration(selectedDuration)}` : ''})</span>
			{:else if approval.status === 'granted' && approval.kind === 'connector_grant'}
				<span>({formatApprovalDuration(selectedDuration)})</span>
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
				{#if inlineSingleScope}
					<span class="approval-scope ws-mono">{scopes[0]}</span>
				{/if}
				{#if approval.confirm_web_only}
					<span class="approval-note">Web confirmation required</span>
				{/if}
			</div>

			{#if scopes.length > 0 && !inlineSingleScope}
				<div class="approval-scope-list">
					{#each scopes as scopeItem (scopeItem)}
						<span class="approval-scope ws-mono">{scopeItem}</span>
					{/each}
				</div>
			{/if}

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
			{#if approval.kind === 'connector_grant' && !approval.fixed_duration}
				<div class="dur-seg" role="group" aria-label="Access duration">
					{#each durationOptions as d (d.seconds)}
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
								Allow {formatApprovalDuration(selectedDuration)}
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
		gap: 8px;
		min-width: 0;
	}

	.approval-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px 8px;
		min-width: 0;
	}

	.approval-badge {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}
	.approval-badge :global(svg) {
		color: var(--ws-ink-2);
		flex: none;
	}

	.approval-scope-list {
		display: flex;
		flex-wrap: wrap;
		gap: 5px;
		min-width: 0;
		max-width: 100%;
	}

	.approval-scope {
		display: inline-flex;
		align-items: center;
		min-height: 22px;
		max-width: 100%;
		padding: 3px 7px;
		border: 1px solid var(--ws-approval-chip-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-chip-bg);
		color: var(--ws-approval-chip-ink);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1.35;
		overflow-wrap: anywhere;
		word-break: break-word;
		box-sizing: border-box;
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
		overflow-wrap: anywhere;
	}

	.approval-cmd {
		margin: 0;
		padding: 10px 12px;
		max-height: 160px;
		border: 1px solid var(--ws-approval-seg-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-seg-bg);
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
		overflow-wrap: anywhere;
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
		align-items: center;
		padding: 2px;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-seg-bg);
		box-shadow: inset 0 0 0 1px var(--ws-approval-seg-border);
	}

	.dur-btn {
		height: 28px;
		padding: 0 9px;
		border: 0;
		border-radius: calc(var(--ws-radius-sm) - 1px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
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
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		height: 28px;
		padding: 0 11px;
		border-radius: var(--ws-radius-sm);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
	}
	.act-btn:disabled {
		opacity: 0.6;
		cursor: progress;
	}

	.act-btn--secondary {
		border: 1px solid var(--ws-approval-secondary-border);
		background: var(--ws-approval-secondary-bg);
		color: var(--ws-approval-secondary-ink);
	}
	.act-btn--secondary:hover:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-approval-secondary-bg-hover);
		color: var(--ws-ink);
	}

	.act-btn--primary {
		border: 1px solid var(--ws-approval-primary-border);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
	}
	.act-btn--primary:hover:not(:disabled) {
		background: var(--ws-approval-primary-bg-hover);
	}

	.act-btn--link {
		text-decoration: none;
	}

	.act-btn--outline {
		border: 1px solid var(--ws-approval-secondary-border);
		background: var(--ws-approval-secondary-bg);
		color: var(--ws-ink);
	}
	.act-btn--outline:hover:not(:disabled) {
		border-color: var(--ws-border-hover);
		background: var(--ws-approval-secondary-bg-hover);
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
		background: var(--ws-approval-kbd-bg);
		color: var(--ws-approval-kbd-ink);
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
			grid-auto-flow: column;
			grid-auto-columns: minmax(0, 1fr);
			width: 100%;
		}
		.dur-btn {
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			padding: 0 12px;
		}
		.action-btns {
			display: flex;
			flex-wrap: wrap;
			justify-content: flex-end;
			width: 100%;
			margin-left: 0;
			gap: 8px;
		}
		.act-btn {
			min-height: 32px;
			height: 32px;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
		.act-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}
		.act-btn :global(.ws-kbd) {
			display: none;
		}
	}
</style>
