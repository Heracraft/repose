<script lang="ts">
	import { isWorkspaceFeatureEnabled } from '$lib/workspace/featureFlags';
	import { renderMarkdown } from '$lib/workspace/markdown';
	import { parsePeerSendStep, relayStatusLabel } from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ToolStep } from '$lib/workspace/types';
	import PeerDisclosure from './PeerDisclosure.svelte';

	let {
		step,
		machine
	}: {
		step: ToolStep;
		machine?: string;
	} = $props();

	let parsed = $derived(
		parsePeerSendStep(
			step,
			workspaceStore.relayData?.messages,
			workspaceStore.relayData?.peers
		)
	);

	let targetMachine = $derived(machine || workspaceStore.activeMachineSlug);

	let statusText = $derived.by(() => {
		if (step.status === 'running') return parsed?.isSpawn ? 'Delegating' : 'Sending';
		if (!parsed) return 'Sent';
		return parsed.statusLabel;
	});

	let isError = $derived(step.status === 'error' || parsed?.status === 'failed');

	let renderedBody = $derived.by(() => {
		const body = parsed?.body?.trim() ?? '';
		if (!body) return '';
		return renderMarkdown(body);
	});

	let hasBody = $derived(
		Boolean(parsed && (renderedBody || parsed.errorMsg || parsed.recipients.length > 0))
	);

	function openRecipientThread(threadId?: string): void {
		if (!threadId || !targetMachine) return;
		if (
			isWorkspaceFeatureEnabled('nestedThreadSplit') &&
			typeof workspaceStore.openSideThread === 'function'
		) {
			workspaceStore.openSideThread(targetMachine, threadId);
		} else {
			void workspaceStore.selectThread(targetMachine, threadId);
		}
	}

	function openRecipientThreadFull(threadId?: string): void {
		if (!threadId || !targetMachine) return;
		void workspaceStore.selectThread(targetMachine, threadId);
	}
</script>

{#if parsed}
	{@const verb = parsed.isSpawn ? 'Delegated to' : parsed.isBroadcast ? 'Broadcast to' : 'Sent to'}
	<PeerDisclosure
		icon="arrow-right"
		{verb}
		peerName={parsed.targetName}
		peerThreadId={!parsed.isBroadcast ? parsed.targetThreadId : ''}
		{machine}
		meta={statusText}
		metaError={isError}
		expandable={hasBody}
		testId="peer-send-card"
		dataId={parsed.msgId || step.id}
		ariaLabel={`${verb} ${parsed.targetName} · ${statusText}`}
	>
		<div class="peer-send-prose">
			{#if renderedBody}
				<div class="peer-send-md ws-md">
					<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML -->
					{@html renderedBody}
				</div>
			{/if}

			{#if parsed.errorMsg}
				<p class="peer-send-error">{parsed.errorMsg}</p>
			{/if}

			{#if parsed.recipients.length > 0}
				<p class="peer-send-recipients" aria-label="Broadcast recipients">
					<span class="peer-send-rec-label">Recipients:</span>
					{#each parsed.recipients as rec, idx (rec.id || `${rec.name}-${idx}`)}
						{#if idx > 0}<span class="peer-send-sep">, </span>{/if}
						<span class="peer-send-rec-item">
							{#if rec.thread_id && targetMachine}
								<button
									type="button"
									class="peer-send-rec-link ws-interactive"
									title={`Open ${rec.name || rec.id} thread`}
									onclick={() => openRecipientThread(rec.thread_id)}
									ondblclick={() => openRecipientThreadFull(rec.thread_id)}
								>
									{rec.name || rec.id}
								</button>
							{:else}
								<span class="peer-send-rec-name">{rec.name || rec.id}</span>
							{/if}
							<span class="peer-send-rec-status" class:is-error={rec.status === 'failed'}>
								({relayStatusLabel(rec.status).toLowerCase()})
							</span>
						</span>
					{/each}
				</p>
			{/if}
		</div>
	</PeerDisclosure>
{/if}

<style>
	.peer-send-prose {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.peer-send-error {
		margin: 0;
		color: var(--hk-err);
		white-space: pre-wrap;
	}

	.peer-send-recipients {
		margin: 0;
		font-size: var(--ws-text-xs);
		line-height: 1.5;
		color: var(--ws-ink-3);
	}

	.peer-send-rec-label {
		margin-right: 4px;
		color: var(--ws-ink-3);
	}

	.peer-send-rec-item {
		display: inline;
	}

	.peer-send-rec-name {
		color: var(--ws-ink-2);
		font-weight: 500;
	}

	.peer-send-rec-link {
		border: 0;
		padding: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-weight: 500;
		cursor: pointer;
	}

	.peer-send-rec-link:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
		border-radius: var(--ws-radius-sm);
	}

	.peer-send-rec-status {
		color: var(--ws-ink-3);
	}

	.peer-send-rec-status.is-error {
		color: var(--hk-err);
	}

	@media (hover: hover) and (pointer: fine) {
		.peer-send-rec-link:hover {
			color: var(--ws-ink);
			text-decoration: underline;
			text-underline-offset: 2px;
		}
	}
</style>
