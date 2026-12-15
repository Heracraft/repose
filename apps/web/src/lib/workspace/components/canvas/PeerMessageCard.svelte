<script lang="ts">
	import { renderMarkdown } from '$lib/workspace/markdown';
	import { type ParsedPeerTurnMessage } from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Turn } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		turn,
		peer,
		machine
	}: {
		turn: Turn;
		peer: ParsedPeerTurnMessage;
		machine?: string;
	} = $props();

	let expanded = $state(false);
	let origin = $derived(peer.origin);

	let matchedPeer = $derived.by(() => {
		const peers = workspaceStore.relayData?.peers ?? [];
		if (origin.from_id) {
			const byId = peers.find((p) => p.id === origin.from_id);
			if (byId) return byId;
		}
		if (origin.from_thread_id) {
			const byThread = peers.find((p) => p.thread_id === origin.from_thread_id);
			if (byThread) return byThread;
		}
		if (origin.from_name) {
			const byName = peers.find((p) => p.name === origin.from_name);
			if (byName) return byName;
		}
		return undefined;
	});

	let senderAgent = $derived(origin.from_agent || matchedPeer?.agent || '');
	let senderName = $derived(
		origin.from_name || matchedPeer?.name || origin.from_id || 'Peer agent'
	);
	let senderBranch = $derived(origin.from_branch || matchedPeer?.branch || '');
	let senderThreadId = $derived(origin.from_thread_id || matchedPeer?.thread_id || '');
	let targetMachine = $derived(machine || workspaceStore.activeMachineSlug);

	let isLong = $derived.by(() => {
		const text = peer.body || '';
		if (text.length > 420) return true;
		return text.split('\n').length > 8;
	});

	let renderedBody = $derived.by(() => {
		const body = peer.body?.trim() ?? '';
		if (!body) return '';
		return renderMarkdown(body);
	});

	function formatTime(iso?: string): string {
		if (!iso) return '';
		const d = new Date(iso);
		if (Number.isNaN(d.getTime())) return '';
		return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
	}

	function openSenderThread(): void {
		if (!senderThreadId || !targetMachine) return;
		void workspaceStore.selectThread(targetMachine, senderThreadId);
	}

	function openInComms(): void {
		workspaceStore.openComms({
			channel: origin.is_broadcast ? 'broadcast' : 'all',
			peerId: origin.from_id || matchedPeer?.id || undefined
		});
	}
</script>

<article
	class="peer-msg-card"
	data-testid="peer-message-card"
	data-peer-message-id={origin.msg_id || undefined}
	aria-label={`Message from ${senderName}`}
>
	<header class="peer-msg-head">
		<div class="peer-msg-sender">
			<span class="peer-msg-icon" aria-hidden="true">
				{#if senderAgent}
					<AgentBrandIcon kind={senderAgent} size={14} />
				{:else}
					<Icons name="message" size={13} />
				{/if}
			</span>
			<span class="peer-msg-label">From</span>
			<span class="peer-msg-name">{senderName}</span>
			{#if senderBranch}
				<span class="peer-msg-chip ws-mono">
					<Icons name="git-branch" size={11} />
					<span>{senderBranch}</span>
				</span>
			{/if}
			{#if origin.is_broadcast}
				<span class="peer-msg-tag">Broadcast</span>
			{/if}
			{#if origin.is_wake}
				<span class="peer-msg-tag">Wake</span>
			{/if}
			{#if origin.reply_to}
				<span class="peer-msg-tag ws-mono">Reply</span>
			{/if}
		</div>

		<div class="peer-msg-actions">
			{#if formatTime(origin.received_at || turn.created_at)}
				<span class="peer-msg-time ws-tabular">
					{formatTime(origin.received_at || turn.created_at)}
				</span>
			{/if}
			{#if senderThreadId}
				<button
					type="button"
					class="peer-msg-btn ws-interactive"
					onclick={openSenderThread}
				>
					<span>Open thread</span>
					<Icons name="arrow-right" size={11} />
				</button>
			{/if}
			<button
				type="button"
				class="peer-msg-btn peer-msg-btn--subtle ws-interactive"
				aria-label="Open Agent Comms"
				onclick={openInComms}
			>
				<span>Comms</span>
			</button>
		</div>
	</header>

	{#if renderedBody}
		<div class="peer-msg-body ws-md" class:is-clamped={isLong && !expanded}>
			<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML -->
			{@html renderedBody}
		</div>
		{#if isLong}
			<div class="peer-msg-foot">
				<button
					type="button"
					class="peer-msg-expand ws-interactive"
					onclick={() => {
						expanded = !expanded;
					}}
				>
					{expanded ? 'Show less' : 'Show full message'}
				</button>
			</div>
		{/if}
	{/if}
</article>

<style>
	.peer-msg-card {
		position: relative;
		overflow: hidden;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 14px 12px 16px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.peer-msg-card::before {
		content: '';
		position: absolute;
		top: 0;
		bottom: 0;
		left: 0;
		width: 2px;
		background: var(--ws-accent);
	}

	.peer-msg-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
	}

	.peer-msg-sender {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		flex-wrap: wrap;
	}

	.peer-msg-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 18px;
		height: 18px;
		color: var(--hk-text-2);
		flex: none;
	}

	.peer-msg-label {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.peer-msg-name {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--hk-text);
	}

	.peer-msg-chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 20px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
		color: var(--hk-text-2);
		font-size: 11px;
		max-width: 180px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.peer-msg-tag {
		display: inline-flex;
		align-items: center;
		height: 20px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
		font-size: 11px;
		font-weight: 500;
	}

	.peer-msg-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		margin-left: auto;
	}

	.peer-msg-time {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.peer-msg-btn {
		display: inline-flex;
		align-items: center;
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

	.peer-msg-btn--subtle {
		border-color: transparent;
		background: transparent;
	}

	@media (hover: hover) and (pointer: fine) {
		.peer-msg-btn:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
			border-color: var(--ws-border-hover);
		}
	}

	.peer-msg-body {
		font-size: var(--ws-chat-font-size, 14px);
		line-height: 1.55;
		color: var(--hk-text);
	}

	.peer-msg-body :global(p:first-child) {
		margin-top: 0;
	}

	.peer-msg-body :global(p:last-child) {
		margin-bottom: 0;
	}

	.peer-msg-body.is-clamped {
		max-height: 168px;
		overflow: hidden;
		mask-image: linear-gradient(to bottom, var(--hk-text) 72%, transparent 100%);
	}

	.peer-msg-foot {
		display: flex;
		align-items: center;
	}

	.peer-msg-expand {
		border: 0;
		background: transparent;
		padding: 2px 0;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.peer-msg-expand:hover {
		color: var(--hk-text);
	}

	@media (max-width: 959.98px) {
		.peer-msg-btn,
		.peer-msg-expand {
			min-height: 44px;
			height: 44px;
		}
	}
</style>
