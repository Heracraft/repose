<script lang="ts">
	import { parsePeerSendStep, relayStatusLabel } from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ToolStep } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		step,
		machine
	}: {
		step: ToolStep;
		machine?: string;
	} = $props();

	let expanded = $state(false);

	let parsed = $derived(
		parsePeerSendStep(
			step,
			workspaceStore.relayData?.messages,
			workspaceStore.relayData?.peers
		)
	);

	let targetMachine = $derived(machine || workspaceStore.activeMachineSlug);

	let statusText = $derived.by(() => {
		if (step.status === 'running') return 'Sending';
		if (!parsed) return 'Sent';
		return parsed.statusLabel;
	});

	let statusTone = $derived.by<'ok' | 'pending' | 'error'>(() => {
		if (step.status === 'error' || parsed?.status === 'failed') return 'error';
		if (
			step.status === 'running' ||
			parsed?.status === 'queued' ||
			parsed?.status === 'waiting'
		) {
			return 'pending';
		}
		return 'ok';
	});

	let previewText = $derived.by(() => {
		const raw = (parsed?.body || '').trim();
		if (!raw) return '';
		const single = raw.replace(/\s+/g, ' ');
		return single.length > 160 ? `${single.slice(0, 159)}…` : single;
	});

	let canExpand = $derived(
		Boolean(
			parsed &&
				(parsed.body.length > 56 ||
					parsed.body.includes('\n') ||
					parsed.recipients.length > 0 ||
					parsed.errorMsg)
		)
	);

	function openTargetThread(): void {
		if (!parsed?.targetThreadId || !targetMachine) return;
		void workspaceStore.selectThread(targetMachine, parsed.targetThreadId);
	}

	function openComms(): void {
		workspaceStore.openComms({
			channel: parsed?.isBroadcast ? 'broadcast' : 'all',
			peerId: parsed && !parsed.isBroadcast ? parsed.target : undefined
		});
	}
</script>

{#if parsed}
	<article
		class="peer-send-card"
		data-testid="peer-send-card"
		data-peer-send-id={parsed.msgId || step.id}
		aria-label={`Sent message to ${parsed.targetName}`}
	>
		<div class="peer-send-head">
			<div class="peer-send-left">
				<span class="peer-send-icon" aria-hidden="true">
					<Icons name="arrow-right" size={12} />
				</span>
				<span class="peer-send-verb">{parsed.isBroadcast ? 'Broadcast to' : 'Sent to'}</span>
				{#if parsed.targetAgent && !parsed.isBroadcast}
					<span class="peer-send-brand" aria-hidden="true">
						<AgentBrandIcon kind={parsed.targetAgent} size={13} />
					</span>
				{/if}
				<span class="peer-send-target">{parsed.targetName}</span>
				{#if parsed.targetBranch && !parsed.isBroadcast}
					<span class="peer-send-branch ws-mono">
						<Icons name="git-branch" size={10} />
						<span>{parsed.targetBranch}</span>
					</span>
				{/if}
			</div>

			<div class="peer-send-right">
				<span
					class="peer-send-status"
					class:is-ok={statusTone === 'ok'}
					class:is-pending={statusTone === 'pending'}
					class:is-error={statusTone === 'error'}
				>
					<span class="peer-send-dot" aria-hidden="true"></span>
					<span>{statusText}</span>
				</span>

				{#if parsed.targetThreadId && !parsed.isBroadcast}
					<button
						type="button"
						class="peer-send-btn ws-interactive"
						onclick={openTargetThread}
					>
						<span>Open thread</span>
						<Icons name="arrow-right" size={11} />
					</button>
				{:else}
					<button
						type="button"
						class="peer-send-btn ws-interactive"
						onclick={openComms}
					>
						<span>Comms</span>
					</button>
				{/if}

				{#if canExpand}
					<button
						type="button"
						class="peer-send-toggle ws-interactive"
						aria-expanded={expanded}
						aria-label={expanded ? 'Collapse message details' : 'Expand message details'}
						onclick={() => {
							expanded = !expanded;
						}}
					>
						<Icons name={expanded ? 'chevron-down' : 'chevron-right'} size={12} />
					</button>
				{/if}
			</div>
		</div>

		{#if !expanded && previewText}
			<p class="peer-send-preview">{previewText}</p>
		{/if}

		{#if expanded}
			<div class="peer-send-details">
				{#if parsed.body}
					<pre class="peer-send-body">{parsed.body}</pre>
				{/if}

				{#if parsed.errorMsg}
					<p class="peer-send-error">{parsed.errorMsg}</p>
				{/if}

				{#if parsed.recipients.length > 0}
					<div class="peer-send-recipients" aria-label="Broadcast recipients">
						{#each parsed.recipients as rec (rec.id)}
							<span class="peer-rec-chip">
								<span class="peer-rec-name">{rec.name || rec.id}</span>
								<span class="peer-rec-status">{relayStatusLabel(rec.status)}</span>
							</span>
						{/each}
					</div>
				{/if}
			</div>
		{/if}
	</article>
{/if}

<style>
	.peer-send-card {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 8px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.peer-send-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		flex-wrap: wrap;
	}

	.peer-send-left {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		flex-wrap: wrap;
	}

	.peer-send-icon,
	.peer-send-brand {
		display: inline-flex;
		align-items: center;
		color: var(--hk-text-3);
		flex: none;
	}

	.peer-send-verb {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.peer-send-target {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--hk-text);
	}

	.peer-send-branch {
		display: inline-flex;
		align-items: center;
		gap: 3px;
		height: 19px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
		color: var(--hk-text-2);
		font-size: 11px;
		max-width: 150px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.peer-send-right {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		margin-left: auto;
	}

	.peer-send-status {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 22px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
		font-size: 11px;
		font-weight: 500;
	}

	.peer-send-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--hk-text-3);
	}

	.peer-send-status.is-ok .peer-send-dot {
		background: var(--hk-ok-dot, var(--hk-ok));
	}

	.peer-send-status.is-pending .peer-send-dot {
		background: var(--hk-warn-dot, var(--hk-warn));
	}

	.peer-send-status.is-error {
		color: var(--hk-err);
	}

	.peer-send-status.is-error .peer-send-dot {
		background: var(--hk-err);
	}

	.peer-send-btn,
	.peer-send-toggle {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 4px;
		height: 24px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-panel-bg);
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.peer-send-toggle {
		width: 24px;
		padding: 0;
	}

	@media (hover: hover) and (pointer: fine) {
		.peer-send-btn:hover,
		.peer-send-toggle:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
			border-color: var(--ws-border-hover);
		}
	}

	.peer-send-preview {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--hk-text-2);
		display: -webkit-box;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		-webkit-box-orient: vertical;
		overflow: hidden;
		word-break: break-word;
	}

	@media (max-width: 959.98px) {
		.peer-send-btn,
		.peer-send-toggle {
			min-height: 44px;
			height: 44px;
		}
		.peer-send-toggle {
			min-width: 44px;
			width: 44px;
		}
	}

	.peer-send-details {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding-top: 8px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.peer-send-body {
		margin: 0;
		font-family: inherit;
		font-size: var(--ws-text-sm);
		line-height: 1.5;
		color: var(--hk-text);
		white-space: pre-wrap;
		word-break: break-word;
	}

	.peer-send-error {
		margin: 0;
		font-size: var(--ws-text-xs);
		color: var(--hk-err);
	}

	.peer-send-recipients {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}

	.peer-rec-chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 2px 7px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
		font-size: 11px;
	}

	.peer-rec-name {
		color: var(--hk-text);
		font-weight: 500;
	}

	.peer-rec-status {
		color: var(--hk-text-3);
	}
</style>
