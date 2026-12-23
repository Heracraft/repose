<script lang="ts">
	import { renderMarkdown } from '$lib/workspace/markdown';
	import { type ParsedPeerTurnMessage } from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { Turn } from '$lib/workspace/types';
	import PeerDisclosure from './PeerDisclosure.svelte';

	let {
		turn,
		peer,
		machine
	}: {
		turn: Turn;
		peer: ParsedPeerTurnMessage;
		machine?: string;
	} = $props();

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

	let senderBranch = $derived(origin.from_branch || matchedPeer?.branch || '');
	let senderThreadId = $derived(origin.from_thread_id || matchedPeer?.thread_id || '');
	// A thread is called by its title, as in the rail; the relay's name is a cut slug of it.
	let senderTitle = $derived(
		senderThreadId
			? workspaceStore.threads.find((t) => t.id === senderThreadId && (!machine || t.machine === machine))
					?.title
			: undefined
	);
	let senderName = $derived(
		senderTitle || origin.from_name || matchedPeer?.name || origin.from_id || 'Peer agent'
	);

	let verb = $derived(
		origin.is_spawn
			? 'Delegated by'
			: origin.is_broadcast
				? 'Broadcast from'
				: origin.reply_to
					? 'Reply from'
					: 'Message from'
	);

	let renderedBody = $derived.by(() => {
		const body = peer.body?.trim() ?? '';
		if (!body) return '';
		return renderMarkdown(body);
	});

	let meta = $derived.by(() => {
		if (senderBranch) return senderBranch;
		const iso = origin.received_at || turn.created_at;
		if (!iso) return '';
		const d = new Date(iso);
		if (Number.isNaN(d.getTime())) return '';
		return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
	});
</script>

<PeerDisclosure
	icon="message"
	{verb}
	peerName={senderName}
	peerThreadId={senderThreadId}
	{machine}
	{meta}
	expandable={Boolean(renderedBody)}
	testId="peer-message-card"
	dataId={origin.msg_id || turn.id}
	ariaLabel={`${verb} ${senderName}`}
>
	{#if renderedBody}
		<div class="peer-msg-prose ws-md">
			<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML -->
			{@html renderedBody}
		</div>
	{/if}
</PeerDisclosure>

<style>
	.peer-msg-prose {
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
	}

	.peer-msg-prose :global(p) {
		margin: 0 0 6px;
		font-size: inherit;
		line-height: inherit;
		color: inherit;
	}

	.peer-msg-prose :global(p:last-child) {
		margin-bottom: 0;
	}

	.peer-msg-prose :global(code) {
		font-size: var(--ws-text-xs);
	}
</style>
